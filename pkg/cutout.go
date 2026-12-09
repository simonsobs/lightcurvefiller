package lightcurvefiller

import (
	"log"
	"math"
	"time"

	"github.com/google/uuid"
)

const CUTOUT_SIZE int = 32

type CutoutConfiguration struct {
	enabled    bool            // Whether to generate cutouts or not
	size       int             // Size in pixels (not actually dynamically configurable)
	pixel_size float64         // The size of each pixel (degrees)
	beam_size  map[int]float64 // Beam size mapping frequency -> degrees
	units      string          // Units that the cutouts are in
}

type Cutout struct {
	MeasurementID uuid.UUID   `json:"measurement_id" parquet:"measurement_id"`
	Data          [][]float64 `json:"data" parquet:"data,list"`
	Time          time.Time   `json:"time" parquet:"time"`
	Units         string      `json:"units" parquet:"units"`
	Frequency     int         `json:"frequency" parquet:"frequency"`
	Module        string      `json:"module" parquet:"module"`
	SourceID      uuid.UUID   `json:"source_id" parquet:"source_id"`
	Flags         uint32      `json:"flags" parquet:"flags"`
	FlagOverrides uint32      `json:"flag_overrides" parquet:"flag_overrides"`
	Assignment    int64       `json:"assignment" parquet:"assignment"`
}

// Generate sample beams for the LAT
func CreateLATBeams() map[int]float64 {
	return map[int]float64{
		30:  5.0 / 60.0,
		40:  4.0 / 60.0,
		90:  2.2 / 60.0,
		150: 1.5 / 60.0,
		220: 1.0 / 60.0,
		280: 0.8 / 60.0,
	}
}

// Generate a matching cut-out for an indiivdual measurement
func (c CutoutConfiguration) GenerateCutout(measurement LightcurveDatapoint) Cutout {
	if !c.enabled {
		log.Fatalln("Attempting to generate a cut-out, but the config says this feature is disabled.")
	}

	beam := c.beam_size[measurement.Frequency]
	beam_square := beam * beam
	output := make([][]float64, CUTOUT_SIZE)
	for i := range output {
		output[i] = make([]float64, CUTOUT_SIZE)
	}

	for x := range CUTOUT_SIZE {
		x_pixel := float64(x-CUTOUT_SIZE/2)*c.pixel_size + RandomSign()*measurement.RaUncertainty
		for y := range CUTOUT_SIZE {
			y_pixel := float64(y-CUTOUT_SIZE/2)*c.pixel_size + RandomSign()*measurement.DecUncertainty

			base := RandomFloatBetween(0.5*measurement.FluxErr, measurement.FluxErr)
			exponent := (x_pixel*x_pixel + y_pixel*y_pixel) / beam_square

			output[y][x] = measurement.Flux*math.Exp(-exponent) + base
		}
	}

	return Cutout{
		MeasurementID: measurement.MeasurementID,
		Data:          output,
		Time:          measurement.Time,
		Units:         c.units,
		Frequency:     measurement.Frequency,
		Module:        measurement.Module,
		SourceID:      measurement.SourceID,
		Flags:         measurement.Flags,
		FlagOverrides: measurement.FlagOverrides,
		Assignment:    measurement.Assignment,
	}
}
