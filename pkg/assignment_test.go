package lightcurvefiller

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/parquet-go/parquet-go"
)

func TestRejectedUploadsPanic(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "rejected", http.StatusConflict)
	}))
	defer server.Close()

	config := LightServeConfiguration{host: server.URL, batch_size: 100}
	rows := []LightcurveDatapoint{{
		SourceID: uuid.New(), MeasurementID: uuid.New(), Time: time.Now(), Assignment: PendingAssignment,
	}}
	filename := filepath.Join(t.TempDir(), "flux.parquet")
	if err := parquet.WriteFile(filename, rows); err != nil {
		t.Fatal(err)
	}

	for name, upload := range map[string]func(){
		"source":  func() { config.UploadSources(SourcesForUpload(nil, rows)) },
		"parquet": func() { config.UploadParquet(filename) },
	} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if failure := recover(); !strings.Contains(fmt.Sprint(failure), "409") {
					t.Fatalf("expected upload rejection, got %v", failure)
				}
			}()
			upload()
		})
	}
}

func TestSourceBatchRetriesMissingIdentities(t *testing.T) {
	known, fresh := uuid.New(), uuid.New()
	var batches [][]SourceUpload
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case "/sources/batch":
			var batch []SourceUpload
			if err := json.NewDecoder(req.Body).Decode(&batch); err != nil {
				t.Error(err)
			}
			batches = append(batches, batch)
			if len(batches) == 1 {
				w.WriteHeader(http.StatusConflict)
			}
		case "/sources/":
			json.NewEncoder(w).Encode([]SourceUpload{{SourceID: known}})
		default:
			t.Errorf("unexpected endpoint %s", req.URL.Path)
		}
	}))
	defer server.Close()

	config := LightServeConfiguration{host: server.URL, batch_size: 3}
	name := "new source"
	config.UploadSources([]SourceUpload{{SourceID: known}, {SourceID: fresh, Name: &name}})
	if len(batches) != 2 || len(batches[0]) != 2 || len(batches[1]) != 1 {
		t.Fatalf("unexpected source batches: %v", batches)
	}
	retry := batches[1]
	if retry[0].SourceID != fresh || retry[0].Name == nil || *retry[0].Name != name {
		t.Errorf("expected new source with its name, got %v", retry)
	}
}

func TestSourceBatchChecksConflictsWithReadCredentials(t *testing.T) {
	known, fresh := uuid.New(), uuid.New()
	var batches [][]SourceUpload
	write := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut || r.URL.Path != "/sources/batch" || r.Header.Get("Authorization") != "Bearer catalog-write" {
			t.Errorf("unexpected source write: %s %s", r.Method, r.URL.Path)
			http.Error(w, "unexpected source write", http.StatusForbidden)
			return
		}
		var batch []SourceUpload
		if err := json.NewDecoder(r.Body).Decode(&batch); err != nil {
			t.Error(err)
		}
		batches = append(batches, batch)
		if len(batches) == 1 {
			w.WriteHeader(http.StatusConflict)
		}
	}))
	defer write.Close()

	read := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.Header.Get("Authorization") != "Bearer catalog-read" {
			t.Errorf("unexpected source lookup: %s %s", r.Method, r.URL.Path)
			http.Error(w, "unexpected source lookup", http.StatusForbidden)
			return
		}
		switch r.URL.Path {
		case "/sources/" + known.String():
			json.NewEncoder(w).Encode(SourceUpload{SourceID: known})
		case "/sources/" + fresh.String():
			http.NotFound(w, r)
		default:
			t.Errorf("unexpected source endpoint: %s", r.URL.Path)
		}
	}))
	defer read.Close()

	writer := LightServeConfiguration{host: write.URL + "/", use_bearer: true, bearer: "catalog-write", batch_size: 3}
	reader := ReaderConfiguration{host: read.URL + "/", use_bearer: true, bearer: "catalog-read"}
	writer.UploadSourcesWithReader([]SourceUpload{{SourceID: known}, {SourceID: fresh}}, reader)
	if len(batches) != 2 || len(batches[1]) != 1 || batches[1][0].SourceID != fresh {
		t.Fatalf("expected retry to contain only the missing source, got %+v", batches)
	}
}

func TestSourcesForUploadKeepsCatalogMetadata(t *testing.T) {
	named, inferred := uuid.New(), uuid.New()
	now := time.Now()
	name := "reference"
	catalog := SourceUpload{SourceID: named, Name: &name, Monitored: true}
	measurements := []LightcurveDatapoint{
		{SourceID: named, MeasurementID: uuid.New(), Time: now, Assignment: PendingAssignment},
		{SourceID: inferred, MeasurementID: uuid.New(), Time: now, Ra: 22, Assignment: NoiseAssignment},
		{SourceID: inferred, MeasurementID: uuid.New(), Time: now.Add(-time.Hour), Ra: 11},
	}
	rows := SourcesForUpload([]SourceUpload{catalog}, measurements)
	if len(rows) != 2 || rows[0].SourceID != named || rows[0].Name != &name || !rows[0].Monitored ||
		rows[1].SourceID != inferred || rows[1].Ra == nil || *rows[1].Ra != 11 {
		t.Fatalf("unexpected sources: %+v", rows)
	}
}

func TestExistingCatalogSource(t *testing.T) {
	id := uuid.New()
	storedName, otherName := "catalog name", "map name"
	stored := SourceUpload{SourceID: id, Name: &storedName}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodGet {
			json.NewEncoder(w).Encode([]SourceUpload{stored})
			return
		}
		http.Error(w, "duplicate source", http.StatusConflict)
	}))
	defer server.Close()
	config := LightServeConfiguration{host: server.URL, batch_size: 1}
	config.UploadSources(SourcesForUpload([]SourceUpload{stored}, nil))

	catalog := []SourceUpload{{SourceID: id, Name: &otherName}}
	observations := []LightcurveDatapoint{{SourceID: id}}
	config.UploadSources(SourcesForUpload(catalog, observations))
	config.UploadSources(SourcesForUpload(nil, observations))

	defer func() {
		if failure := recover(); !strings.Contains(fmt.Sprint(failure), "409") {
			t.Fatalf("expected a standalone source conflict, got %v", failure)
		}
	}()
	config.UploadSources(SourcesForUpload(catalog, nil))
}

func TestSourceParquetPreservesCatalogFields(t *testing.T) {
	sourceID := uuid.New()
	filename := filepath.Join(t.TempDir(), "sources.parquet")
	type properties struct {
		Catalog string `parquet:"catalog"`
	}
	rows := []struct {
		SourceID   uuid.UUID  `parquet:"source_id"`
		FluxMjy    float64    `parquet:"flux_mjy"`
		Pointing   bool       `parquet:"pointing"`
		Properties properties `parquet:"properties"`
	}{{sourceID, 3.5, true, properties{Catalog: "test"}}}
	if err := parquet.WriteFile(filename, rows); err != nil {
		t.Fatal(err)
	}
	sources := ReadSourceFromParquet(filename)
	if len(sources) != 1 {
		t.Fatalf("expected one source, got %v", sources)
	}
	source := sources[0]
	if source.SourceID != sourceID || source.Ra != nil || source.Dec != nil ||
		source.FluxMjy == nil || *source.FluxMjy != 3.5 || !source.Pointing {
		t.Errorf("incorrect catalog fields: %+v", source)
	}
	props, err := json.Marshal(source.Properties)
	if err != nil || string(props) != `{"catalog":"test"}` {
		t.Errorf("incorrect source properties: %s (%v)", props, err)
	}
}

func TestSourceParquetPreservesReview(t *testing.T) {
	filename := filepath.Join(t.TempDir(), "sources.parquet")
	first := time.Date(2026, 1, 2, 3, 4, 5, 123456000, time.UTC)
	last := first.Add(time.Hour)
	reviewed := last.Add(time.Minute)
	type evidence struct {
		Identifier string `parquet:"identifier"`
	}
	rows := []struct {
		SourceID       string    `parquet:"source_id"`
		Ra             float64   `parquet:"ra"`
		Dec            float64   `parquet:"dec"`
		FirstSeen      time.Time `parquet:"first_seen,timestamp(microsecond)"`
		LastSeen       time.Time `parquet:"last_seen,timestamp(microsecond)"`
		ReviewedAt     time.Time `parquet:"reviewed_at,timestamp(microsecond)"`
		ReviewedBy     string    `parquet:"reviewed_by"`
		Status         string    `parquet:"status"`
		Version        int64     `parquet:"version"`
		Extra          string    `parquet:"extra"`
		ReviewMetadata evidence  `parquet:"review_metadata"`
	}{{uuid.NewString(), 357, 21, first, last, reviewed, "observer", "external_match", 7,
		`{"flags":["blind"],"origin":"catalog","simulation_seed":9223372036854775806}`, evidence{"ACT J0000"}}}

	if err := parquet.WriteFile(filename, rows); err != nil {
		t.Fatal(err)
	}
	source := ReadSourceFromParquet(filename)[0]
	payload, err := json.Marshal(source)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(payload, &fields); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"source_id": `"` + rows[0].SourceID + `"`,
		"ra":        "-3", "dec": "21",
		"first_seen": `"2026-01-02T03:04:05.123456Z"`, "last_seen": `"2026-01-02T04:04:05.123456Z"`,
		"reviewed_at": `"2026-01-02T04:05:05.123456Z"`, "reviewed_by": `"observer"`,
		"status": `"external_match"`, "version": "7",
		"extra": rows[0].Extra, "review_metadata": `{"identifier":"ACT J0000"}`,
	}
	for name, value := range want {
		if string(fields[name]) != value {
			t.Errorf("%s: got %s, want %s", name, fields[name], value)
		}
	}
}

func TestSourceParquetRejectsDuplicateMetadata(t *testing.T) {
	filename := filepath.Join(t.TempDir(), "sources.parquet")
	rows := []struct {
		SourceID       uuid.UUID `parquet:"source_id"`
		Extra          string    `parquet:"extra"`
		CandidateExtra string    `parquet:"candidate_extra"`
	}{{uuid.New(), `{"flags":["a"]}`, `{"flags":["b"]}`}}
	if err := parquet.WriteFile(filename, rows); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadParquetFile[SourceUpload](filename); err == nil || !strings.Contains(err.Error(), "candidate_extra") {
		t.Fatalf("expected conflicting source columns to be identified, got %v", err)
	}
}

func TestSourceParquetRequiresSourceID(t *testing.T) {
	filename := filepath.Join(t.TempDir(), "sources.parquet")
	if err := parquet.WriteFile(filename, []struct {
		Name string `parquet:"name"`
	}{{"calibrator"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadParquetFile[SourceUpload](filename); err == nil || !strings.Contains(err.Error(), "source_id") {
		t.Fatalf("expected missing source_id to be reported, got %v", err)
	}

	if err := parquet.WriteFile(filename, []struct {
		SourceID uuid.UUID `parquet:"source_id"`
	}{{uuid.Nil}}); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if failure := recover(); !strings.Contains(fmt.Sprint(failure), "zero source_id") {
			t.Fatalf("expected zero source_id to be reported, got %v", failure)
		}
	}()
	ReadSourceFromParquet(filename)
}

func TestExistingSourceWithReview(t *testing.T) {
	id := uuid.New()
	now := time.Now().UTC()
	status, reviewer := "noise", "observer"
	version := int64(3)
	ra, dec := 0.0, 0.0
	stored := SourceUpload{SourceID: id, Status: &status, Version: &version, FirstSeen: &now, LastSeen: &now,
		ReviewedAt: &now, ReviewedBy: &reviewer, ReviewMetadata: map[string]any{"label": "stored"}}
	signedRA, unsignedRA := -3.0, 357.0
	stored.Ra, stored.Dec = &signedRA, &dec
	stored.Extra = map[string]any{
		"cross_matches": []string{}, "catalog": "A", "custom": "preserved",
		"flags": []string{}, "simulation_seed": nil, "simulation_scenario": nil, "reference_name": nil,
	}
	stored.Properties = map[string]any{"median_flux": map[string]any{"i1_90": json.Number("2.0")}}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodGet {
			json.NewEncoder(w).Encode([]SourceUpload{stored})
			return
		}
		http.Error(w, "duplicate source", http.StatusConflict)
	}))
	defer server.Close()
	config := LightServeConfiguration{host: server.URL, batch_size: 1}
	original := stored
	original.Ra = &unsignedRA
	local := now.In(time.FixedZone("offset", -5*60*60))
	original.ReviewedAt = &local
	original.Extra = map[string]any{"catalog": "A", "custom": "preserved"}
	original.Properties = map[string]any{"median_flux": map[string]int{"i1_90": 2}}
	config.UploadSources([]SourceUpload{original})

	for name, change := range map[string]func(*SourceUpload){
		"name":     func(s *SourceUpload) { s.Name = &reviewer },
		"coords":   func(s *SourceUpload) { s.Ra = &ra },
		"catalog":  func(s *SourceUpload) { s.Extra = map[string]any{"catalog": "B", "custom": "preserved"} },
		"property": func(s *SourceUpload) { s.Properties = map[string]any{"alert": true} },
		"evidence": func(s *SourceUpload) { s.ReviewMetadata = map[string]any{"label": "revised"} },
		"custom":   func(s *SourceUpload) { s.Extra = map[string]any{"catalog": "A", "custom": nil} },
		"flags": func(s *SourceUpload) {
			s.Extra = map[string]any{"catalog": "A", "custom": "preserved", "flags": []string{"flag"}}
		},
	} {
		t.Run(name, func(t *testing.T) {
			changed := original
			change(&changed)
			defer func() {
				if failure := recover(); !strings.Contains(fmt.Sprint(failure), "409") {
					t.Fatalf("expected conflicting source data to fail, got %v", failure)
				}
			}()
			config.UploadSources(SourcesForUpload([]SourceUpload{changed}, []LightcurveDatapoint{{SourceID: id}}))
		})
	}
}

func TestSimulatedCandidateCampaign(t *testing.T) {
	sources := map[uuid.UUID]bool{}
	fluxes := map[uuid.UUID]LightcurveDatapoint{}
	cutouts := map[uuid.UUID]Cutout{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		decoder := json.NewDecoder(req.Body)
		switch req.URL.Path {
		case "/sources/batch":
			var rows []SourceUpload
			if err := decoder.Decode(&rows); err != nil {
				t.Error(err)
			}
			for _, source := range rows {
				if sources[source.SourceID] {
					t.Errorf("duplicate source %s", source.SourceID)
				}
				sources[source.SourceID] = true
			}
		case "/observations/batch":
			var batch DataUpload
			if err := decoder.Decode(&batch); err != nil {
				t.Error(err)
			}
			for _, row := range batch.FluxMeasurements {
				if !sources[row.SourceID] {
					t.Errorf("unregistered source %s", row.SourceID)
				}
				fluxes[row.MeasurementID] = row
			}
			for _, row := range batch.Cutouts {
				cutouts[row.MeasurementID] = row
			}
		default:
			t.Errorf("unexpected endpoint %s", req.URL.Path)
		}
	}))
	defer server.Close()

	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	config := LightcurveFillerConfig{
		NumberOfObjects: 1, CandidateCount: 1, Lightcurve: ReadLightcurveConfigFromEnvironment(),
		Lightserve: LightServeConfiguration{enable: true, host: server.URL, batch_size: 100, number_of_workers: 1},
		Cutout:     CutoutConfiguration{enabled: true, pixel_size: 0.01, beam_size: CreateLATBeams()},
		Campaign: ObservingCampaign{
			Start: start, End: start.Add(48 * time.Hour), Interval: 24 * time.Hour,
			Telescope: Telescope{Modules: []Module{{Identifier: "i1", Frequencies: [2]int{90, 150}}}},
		},
	}
	config.Run()

	if len(sources) != 3 || len(fluxes) != 8 || len(cutouts) != 8 {
		t.Fatalf("got %d sources, %d fluxes, %d cutouts", len(sources), len(fluxes), len(cutouts))
	}
	assignments := map[int64]map[uuid.UUID]bool{0: {}, PendingAssignment: {}}
	for id, flux := range fluxes {
		if assignments[flux.Assignment] == nil {
			t.Fatalf("unexpected assignment %d", flux.Assignment)
		}
		assignments[flux.Assignment][flux.SourceID] = true
		if cutouts[id].Assignment != flux.Assignment || cutouts[id].SourceID != flux.SourceID {
			t.Errorf("incorrect assignment or source for measurement %s", id)
		}
	}
	if len(assignments[0]) != 1 || len(assignments[PendingAssignment]) != 2 {
		t.Errorf("unexpected source assignments: %v", assignments)
	}
}

func TestAssignmentInParquetUpload(t *testing.T) {
	dir := t.TempDir()
	fluxFile := filepath.Join(dir, "flux.parquet")
	rows := []struct {
		Assignment int64 `parquet:"assignment"`
	}{{3}, {256}, {-254}}
	if err := parquet.WriteFile(fluxFile, rows); err != nil {
		t.Fatal(err)
	}
	fluxes := ReadLightcurveFromParquet(fluxFile)
	config := CutoutConfiguration{enabled: true, size: 1, beam_size: map[int]float64{0: 1}}
	cutouts := make([]Cutout, len(fluxes))
	for i, flux := range fluxes {
		cutouts[i] = config.GenerateCutout(flux)
	}
	cutoutFile := filepath.Join(dir, "cutout.parquet")
	if err := parquet.WriteFile(cutoutFile, cutouts); err != nil {
		t.Fatal(err)
	}
	cutouts = ReadCutoutFromParquet(cutoutFile)
	payload, err := json.Marshal(DataUpload{FluxMeasurements: fluxes, Cutouts: cutouts})
	if err != nil {
		t.Fatal(err)
	}
	var upload map[string][]map[string]any
	if err := json.Unmarshal(payload, &upload); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"flux_measurements", "cutouts"} {
		for i, row := range rows {
			if got := upload[key][i]["assignment"]; got != float64(row.Assignment) {
				t.Errorf("%s[%d] assignment = %v, want %d", key, i, got, row.Assignment)
			}
		}
	}
}

func TestAbsentAssignmentDefaultsToForced(t *testing.T) {
	filename := filepath.Join(t.TempDir(), "forced.parquet")
	rows := []struct {
		Flux float64 `parquet:"flux"`
	}{{Flux: 1.5}}
	if err := parquet.WriteFile(filename, rows); err != nil {
		t.Fatal(err)
	}
	fluxes := ReadLightcurveFromParquet(filename)
	if fluxes[0].Assignment != 0 || fluxes[0].Flux != 1.5 {
		t.Fatalf("unexpected forced measurement: %+v", fluxes[0])
	}
}

func TestCandidateOnlyMapHasNoCatalogRows(t *testing.T) {
	filename := filepath.Join(t.TempDir(), "sources.parquet")
	if err := parquet.WriteFile(filename, []struct{}{}); err != nil {
		t.Fatal(err)
	}
	if sources := ReadSourceFromParquet(filename); len(sources) != 0 {
		t.Fatalf("unexpected catalog sources: %v", sources)
	}
}
