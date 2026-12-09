package lightcurvefiller

import (
	"encoding/json"
	"path/filepath"
	"testing"

	"github.com/parquet-go/parquet-go"
)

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
