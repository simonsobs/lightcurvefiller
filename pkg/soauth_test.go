package lightcurvefiller

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestSOAuthReadAndUpload(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	cache := filepath.Join(home, ".config", "soauth")
	if err := os.MkdirAll(cache, 0700); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	accessExpiry := now.Add(time.Hour).Format(time.RFC3339)
	refreshExpiry := now.Add(24 * time.Hour).Format("2006-01-02T15:04:05")
	readTokens := fmt.Sprintf(`{"access_token":"reader-access","refresh_token":"reader-refresh","access_token_expires":%q,"refresh_token_expires":null}`, accessExpiry)
	writeTokens := fmt.Sprintf(`{"access_token":"old-access","refresh_token":"writer-refresh","access_token_expires":%q,"refresh_token_expires":null}`, now.Add(time.Minute).Format(time.RFC3339))
	readCache, writeCache := filepath.Join(cache, "read"), filepath.Join(cache, "write")
	for filename, contents := range map[string]string{readCache: readTokens, writeCache: writeTokens} {
		if err := os.WriteFile(filename, []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
	}

	var exchanges atomic.Int32
	identity := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		exchanges.Add(1)
		var body map[string]string
		err := json.NewDecoder(r.Body).Decode(&body)
		if r.Method != http.MethodPost || r.URL.Path != "/exchange" || r.Header.Get("Content-Type") != "application/json" ||
			err != nil || body["refresh_token"] != "writer-refresh" {
			t.Error("invalid SOAuth exchange request")
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		fmt.Fprintf(w, `{"access_token":"new-access","refresh_token":"new-refresh","access_token_expires":%q,"refresh_token_expires":%q}`, accessExpiry, refreshExpiry)
	}))
	defer identity.Close()

	const snapshot = "SQLite format 3\x00snapshot"
	data := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/socat.sqlite" && r.Header.Get("Authorization") == "Bearer reader-access":
			io.WriteString(w, snapshot)
		case r.Method == http.MethodPut && r.URL.Path == "/instruments/" && r.Header.Get("Authorization") == "Bearer new-access":
			w.WriteHeader(http.StatusOK)
		default:
			t.Errorf("unexpected authenticated request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusUnauthorized)
		}
	}))
	defer data.Close()

	t.Setenv("SOAUTH_IDENTITY_SERVER", identity.URL+"/")
	t.Setenv("READER_HOST", data.URL)
	t.Setenv("READER_SOAUTH_TOKEN_TAG", "read")
	t.Setenv("LIGHTSERVE_HOST", data.URL)
	t.Setenv("LIGHTSERVE_SOAUTH_TOKEN_TAG", "write")
	t.Setenv("LIGHTSERVE_USE_BEARER", "yes")
	t.Setenv("LIGHTSERVE_BEARER_TOKEN", "static-access")
	reader := ReadReaderConfigurationFromEnvironment()
	writer := ReadLightserveConfigFromEnvironment()

	destination := filepath.Join(t.TempDir(), "socat.sqlite")
	if err := reader.ReadSOCat(destination); err != nil {
		t.Fatal(err)
	}
	if contents, err := os.ReadFile(destination); err != nil || string(contents) != snapshot {
		t.Fatalf("unexpected catalog download: %q, %v", contents, err)
	}

	instruments := []InstrumentUpload{{Frequency: 90, Module: "pa5", Telescope: "ACT", Instrument: "ACT-pa5"}}
	var uploads sync.WaitGroup
	for range 4 {
		uploads.Go(func() {
			if err := writer.UploadInstrumentRecords(instruments, false); err != nil {
				t.Error(err)
			}
		})
	}
	uploads.Wait()
	if exchanges.Load() != 1 {
		t.Fatalf("got %d token exchanges, want 1", exchanges.Load())
	}

	contents, err := os.ReadFile(writeCache)
	if err != nil {
		t.Fatal(err)
	}
	var saved map[string]string
	if err := json.Unmarshal(contents, &saved); err != nil {
		t.Fatal(err)
	}
	if saved["access_token"] != "new-access" || saved["refresh_token"] != "new-refresh" ||
		saved["access_token_expires"] != accessExpiry || saved["refresh_token_expires"] != refreshExpiry {
		t.Fatal("rotated credentials were not saved in the SOAuth cache format")
	}
	if info, err := os.Stat(writeCache); err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("expected a private token cache: %v, %v", info, err)
	}
}

func TestSOAuthFailedRefreshKeepsCache(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	cache := filepath.Join(home, ".config", "soauth", "test")
	if err := os.MkdirAll(filepath.Dir(cache), 0700); err != nil {
		t.Fatal(err)
	}
	const previous = `{"access_token":null,"refresh_token":"test-refresh","access_token_expires":null,"refresh_token_expires":null}`
	if err := os.WriteFile(cache, []byte(previous), 0600); err != nil {
		t.Fatal(err)
	}

	data := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("failed token exchange allowed a downstream request")
	}))
	defer data.Close()
	identity := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, data.URL, http.StatusTemporaryRedirect)
	}))
	defer identity.Close()

	t.Setenv("SOAUTH_IDENTITY_SERVER", identity.URL)
	t.Setenv("READER_HOST", data.URL)
	t.Setenv("READER_SOAUTH_TOKEN_TAG", "test")
	reader := ReadReaderConfigurationFromEnvironment()
	err := reader.ReadSOCat(filepath.Join(t.TempDir(), "socat.sqlite"))
	if err == nil || !strings.Contains(err.Error(), "token exchange returned HTTP 307") {
		t.Fatalf("expected a token exchange error, got %v", err)
	}
	if contents, err := os.ReadFile(cache); err != nil || string(contents) != previous {
		t.Fatal("failed refresh changed the SOAuth cache")
	}
}

func TestSOAuthFailedCacheReplacementKeepsRefreshedTokens(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	directory := filepath.Join(home, ".config", "soauth")
	cache := filepath.Join(directory, "test")
	if err := os.MkdirAll(directory, 0700); err != nil {
		t.Fatal(err)
	}
	const previous = `{"access_token":null,"refresh_token":"test-refresh","access_token_expires":null,"refresh_token_expires":null}`
	if err := os.WriteFile(cache, []byte(previous), 0600); err != nil {
		t.Fatal(err)
	}

	accessExpiry := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	identity := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := os.Remove(cache); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		if err := os.Mkdir(cache, 0700); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		fmt.Fprintf(w, `{"access_token":"new-access","refresh_token":"new-refresh","access_token_expires":%q,"refresh_token_expires":null}`, accessExpiry)
	}))
	defer identity.Close()

	config := soauthConfiguration{tokenTag: "test", identityServer: identity.URL}
	_, err := config.AccessToken(context.Background())
	if err == nil || !strings.Contains(err.Error(), "replacing the SOAuth token cache") {
		t.Fatalf("expected a cache replacement error, got %v", err)
	}
	if strings.Contains(err.Error(), "new-access") || strings.Contains(err.Error(), "new-refresh") {
		t.Fatal("cache replacement error disclosed credentials")
	}
	files, globErr := filepath.Glob(filepath.Join(directory, ".soauth-*"))
	if globErr != nil || len(files) != 1 {
		t.Fatalf("expected one recovery file, got %v, %v", files, globErr)
	}
	recovery := files[0]
	if !strings.Contains(err.Error(), recovery) {
		t.Fatal("cache replacement error omitted the recovery path")
	}
	if info, err := os.Stat(recovery); err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("expected a private recovery file: %v, %v", info, err)
	}

	contents, err := os.ReadFile(recovery)
	if err != nil {
		t.Fatal(err)
	}
	var saved map[string]string
	if err := json.Unmarshal(contents, &saved); err != nil {
		t.Fatal(err)
	}
	if saved["access_token"] != "new-access" || saved["refresh_token"] != "new-refresh" ||
		saved["access_token_expires"] != accessExpiry {
		t.Fatal("recovery file did not contain the refreshed credentials")
	}
}
