package lightcurvefiller

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const defaultSOAuthIdentityServer = "https://ingress.simonsobs-identity.production.svc.spin.nersc.org"

// Serialize reads and refresh exchanges across clients using the same on-disk cache.
var soauthCacheMutex sync.Mutex

var soauthIdentityClient = http.Client{
	Timeout: 5 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

type soauthConfiguration struct {
	tokenTag       string
	identityServer string
}

type soauthTokens struct {
	AccessToken         string     `json:"access_token"`
	RefreshToken        string     `json:"refresh_token"`
	AccessTokenExpires  *time.Time `json:"access_token_expires"`
	RefreshTokenExpires *string    `json:"refresh_token_expires"`
}

type soauthTransport struct {
	soauthConfiguration
	base http.RoundTripper
}

func (c soauthConfiguration) Client(bearer string, useBearer, allowSelfSigned bool) *http.Client {
	client := NewClient(bearer, useBearer && c.tokenTag == "", allowSelfSigned)
	if c.tokenTag != "" {
		client.Transport = &soauthTransport{soauthConfiguration: c, base: client.Transport}
	}
	return client
}

func (t *soauthTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	token, err := t.AccessToken(request.Context())
	if err != nil {
		if request.Body != nil {
			request.Body.Close()
		}
		return nil, fmt.Errorf("SOAuth token tag %q: %w", t.tokenTag, err)
	}

	request = request.Clone(request.Context())
	request.Header.Set("Authorization", "Bearer "+token)
	return t.base.RoundTrip(request)
}

func (c soauthConfiguration) AccessToken(ctx context.Context) (string, error) {
	if c.tokenTag == "." || !filepath.IsLocal(c.tokenTag) || filepath.Base(c.tokenTag) != c.tokenTag {
		return "", fmt.Errorf("token tag must be a filename")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("locating the SOAuth token cache: %w", err)
	}
	filename := filepath.Join(home, ".config", "soauth", c.tokenTag)

	soauthCacheMutex.Lock()
	defer soauthCacheMutex.Unlock()

	contents, err := os.ReadFile(filename)
	if err != nil {
		return "", fmt.Errorf("reading the SOAuth token cache: %w", err)
	}
	var tokens soauthTokens
	if err := json.Unmarshal(contents, &tokens); err != nil {
		return "", fmt.Errorf("decoding the SOAuth token cache %q: %w", filename, err)
	}
	if tokens.AccessToken != "" && tokens.AccessTokenExpires != nil && time.Until(*tokens.AccessTokenExpires) >= 5*time.Minute {
		return tokens.AccessToken, nil
	}
	if tokens.RefreshToken == "" {
		return "", fmt.Errorf("missing refresh token in %q", filename)
	}

	// Prepare the new cache file before exchanging a refresh token that may rotate.
	file, err := os.CreateTemp(filepath.Dir(filename), ".soauth-*")
	if err != nil {
		return "", fmt.Errorf("preparing the SOAuth token cache: %w", err)
	}
	complete := false
	defer func() {
		if !complete {
			file.Close()
			os.Remove(file.Name())
		}
	}()

	refreshed, err := c.Exchange(ctx, tokens.RefreshToken)
	if err != nil {
		return "", err
	}
	if err := json.NewEncoder(file).Encode(refreshed); err != nil {
		return "", fmt.Errorf("writing the SOAuth token cache: %w", err)
	}
	if err := file.Close(); err != nil {
		return "", fmt.Errorf("closing the SOAuth token cache: %w", err)
	}
	complete = true
	if err := os.Rename(file.Name(), filename); err != nil {
		return "", fmt.Errorf("replacing the SOAuth token cache (refreshed credentials saved in %q): %w", file.Name(), err)
	}
	return refreshed.AccessToken, nil
}

func (c soauthConfiguration) Exchange(ctx context.Context, refreshToken string) (soauthTokens, error) {
	var tokens soauthTokens
	body, err := json.Marshal(map[string]string{"refresh_token": refreshToken})
	if err != nil {
		return tokens, err
	}
	url := strings.TrimRight(c.identityServer, "/") + "/exchange"
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return tokens, fmt.Errorf("creating SOAuth token exchange request: %w", err)
	}
	request.Header.Set("Content-Type", "application/json")
	response, err := soauthIdentityClient.Do(request)
	if err != nil {
		return tokens, fmt.Errorf("exchanging SOAuth refresh token: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return tokens, fmt.Errorf("SOAuth token exchange returned HTTP %d", response.StatusCode)
	}
	if err := json.NewDecoder(response.Body).Decode(&tokens); err != nil {
		return tokens, fmt.Errorf("decoding SOAuth token exchange response: %w", err)
	}
	if tokens.AccessToken == "" || tokens.RefreshToken == "" || tokens.AccessTokenExpires == nil || time.Until(*tokens.AccessTokenExpires) <= 0 {
		return tokens, fmt.Errorf("SOAuth token exchange returned incomplete or expired credentials")
	}
	return tokens, nil
}
