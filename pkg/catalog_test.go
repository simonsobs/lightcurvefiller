package lightcurvefiller

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/parquet-go/parquet-go"
)

func TestReadSOCatKeepsPreviousFileOnFailure(t *testing.T) {
	body := "SQLite format 3\x00snapshot"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/socat.sqlite" || r.Header.Get("Authorization") != "Bearer catalog-read" {
			t.Errorf("unexpected catalog request: %s", r.URL.Path)
		}
		io.WriteString(w, body)
	}))
	defer server.Close()

	config := ReaderConfiguration{host: server.URL + "/", use_bearer: true, bearer: "catalog-read"}
	destination := filepath.Join(t.TempDir(), "socat.sqlite")
	if err := config.ReadSOCat(destination); err != nil {
		t.Fatal(err)
	}
	old := body
	body = "an HTML error page is not SQLite"
	if err := config.ReadSOCat(destination); err == nil {
		t.Fatal("invalid download succeeded")
	}
	contents, err := os.ReadFile(destination)
	if err != nil || string(contents) != old {
		t.Fatalf("previous download changed: %q, %v", contents, err)
	}
}

func TestUploadMapManifestChecksConflictsWithReadCredentials(t *testing.T) {
	mapID := uuid.New()
	start := time.Date(2019, 6, 10, 4, 0, 0, 0, time.UTC)
	row := DepthOneMapIdentity{MapID: mapID, MapName: "act", TubeSlot: "pa5", Frequency: "f090", Start: start, Stop: start.Add(time.Hour)}
	manifest, err := json.Marshal([]DepthOneMapIdentity{row})
	if err != nil {
		t.Fatal(err)
	}
	filename := filepath.Join(t.TempDir(), "maps.json")
	if err := os.WriteFile(filename, manifest, 0600); err != nil {
		t.Fatal(err)
	}

	write := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut || r.URL.Path != "/maps/" || r.Header.Get("Authorization") != "Bearer catalog-write" {
			t.Errorf("unexpected map registration: %s %s", r.Method, r.URL.Path)
		}
		var submitted DepthOneMapIdentity
		if err := json.NewDecoder(r.Body).Decode(&submitted); err != nil || submitted.MapID != mapID {
			t.Errorf("incorrect map registration: %+v, %v", submitted, err)
		}
		w.WriteHeader(http.StatusConflict)
	}))
	defer write.Close()

	stored := row
	stored.Start = start.In(time.FixedZone("ACT", -4*3600))
	read := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/maps/"+mapID.String() || r.Header.Get("Authorization") != "Bearer catalog-read" {
			t.Errorf("unexpected map lookup: %s %s", r.Method, r.URL.Path)
		}
		json.NewEncoder(w).Encode(stored)
	}))
	defer read.Close()

	writer := LightServeConfiguration{host: write.URL, use_bearer: true, bearer: "catalog-write"}
	reader := ReaderConfiguration{host: read.URL, use_bearer: true, bearer: "catalog-read"}
	if err := writer.UploadMapManifest(filename, reader); err != nil {
		t.Fatal(err)
	}
	stored.TubeSlot = "pa6"
	if err := writer.UploadMapManifest(filename, reader); err == nil || !strings.Contains(err.Error(), "identity differs") {
		t.Fatalf("mismatched map was accepted: %v", err)
	}
}

func TestUploadMapCoverageChecksConflictsWithReadCredentials(t *testing.T) {
	mapID := uuid.NewString()
	tile := `{"map_id":"` + mapID + `","x":0,"y":17}`
	filename := filepath.Join(t.TempDir(), "coverage.json")
	if err := os.WriteFile(filename, []byte("["+tile+"]"), 0600); err != nil {
		t.Fatal(err)
	}
	var writes int
	write := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut || r.URL.Path != "/maps/sky-coverage/" || r.Header.Get("Authorization") != "Bearer catalog-write" {
			t.Errorf("unexpected tile registration: %s %s", r.Method, r.URL.Path)
		}
		body, err := io.ReadAll(r.Body)
		if err != nil || string(body) != tile {
			t.Errorf("incorrect tile registration: %s, %v", body, err)
		}
		writes++
		if writes > 1 {
			w.WriteHeader(http.StatusConflict)
			return
		}
		io.WriteString(w, tile)
	}))
	defer write.Close()

	stored := tile
	read := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/maps/sky-coverage/"+mapID+"/0/17" || r.Header.Get("Authorization") != "Bearer catalog-read" {
			t.Errorf("unexpected tile lookup: %s %s", r.Method, r.URL.Path)
		}
		io.WriteString(w, stored)
	}))
	defer read.Close()

	writer := LightServeConfiguration{host: write.URL, use_bearer: true, bearer: "catalog-write"}
	reader := ReaderConfiguration{host: read.URL, use_bearer: true, bearer: "catalog-read"}
	for range 2 {
		if err := writer.UploadMapCoverage(filename, reader); err != nil {
			t.Fatal(err)
		}
	}
	stored = `{"map_id":"` + mapID + `","x":1,"y":17}`
	if err := writer.UploadMapCoverage(filename, reader); err == nil || !strings.Contains(err.Error(), "identity differs") {
		t.Fatalf("mismatched tile was accepted: %v", err)
	}
}

func TestReadLightcurveRejectsFloatingPointFrequency(t *testing.T) {
	filename := filepath.Join(t.TempDir(), "flux.parquet")
	rows := []struct {
		Frequency float64 `parquet:"frequency"`
	}{{90}}
	if err := parquet.WriteFile(filename, rows); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadParquetFile[LightcurveDatapoint](filename); err == nil || !strings.Contains(err.Error(), "frequency column must contain integer GHz values") {
		t.Fatalf("expected a frequency schema error, got %v", err)
	}
}

func TestResumingParquetPreservesMapProvenanceOnUpload(t *testing.T) {
	mapID := uuid.NewString()
	filename := filepath.Join(t.TempDir(), "flux.parquet")
	rows := []struct {
		MeasurementID     string `parquet:"measurement_id"`
		MapID             string `parquet:"map_id"`
		MapType           string `parquet:"map_type"`
		MapCatCatalog     string `parquet:"mapcat_catalog"`
		PhotometryProduct string `parquet:"photometry_product"`
	}{{uuid.NewString(), mapID, "depth1_map", "default", "blind"}}
	if err := parquet.WriteFile(filename, rows); err != nil {
		t.Fatal(err)
	}
	measurements := ReadLightcurveFromParquet(filename)
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if r.Method != http.MethodPut || r.URL.Path != "/observations/batch" || r.URL.Query().Get("resume") != "true" {
			t.Errorf("unexpected observation request: %s %s", r.Method, r.URL)
		}
		var payload DataUpload
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Error(err)
		}
		if calls == 1 {
			if len(payload.FluxMeasurements) != 1 || len(payload.Cutouts) != 0 {
				t.Errorf("expected a flux batch, got %+v", payload)
				return
			}
			row := payload.FluxMeasurements[0]
			if row.MapID == nil || row.MapID.String() != mapID || row.MapType != "depth1_map" ||
				row.MapCatCatalog != "default" || row.PhotometryProduct != "blind" {
				t.Errorf("map provenance changed: %+v", row)
			}
		} else if len(payload.Cutouts) != 1 || payload.Cutouts[0].MeasurementID.String() != rows[0].MeasurementID {
			t.Errorf("unexpected cutout: %+v", payload)
		}
	}))
	defer server.Close()

	config := LightServeConfiguration{host: server.URL, batch_size: 3, number_of_workers: 1}
	config.UploadObservationBatches(measurements, []Cutout{{MeasurementID: measurements[0].MeasurementID}}, true)
	if calls != 2 {
		t.Errorf("expected a batch each for flux and cutouts, got %d", calls)
	}
}
