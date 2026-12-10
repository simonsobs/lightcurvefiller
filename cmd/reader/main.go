package main

import (
	"flag"
	"fmt"
	"log"
	"os"

	lc "joshborrow.com/lightcurvefiller/pkg"
)

func main() {
	lightcurveFile := flag.String("lightcurve", "", "Flux measurement Parquet file to upload")
	cutoutFile := flag.String("cutout", "", "Cutout Parquet file to upload")
	sourceFile := flag.String("source", "", "Source Parquet file to upload")
	createInstruments := flag.Bool("instruments", false, "Register instruments present in uploaded flux rows")
	telescope := flag.String("telescope", "ACT", "Telescope name for instrument registration")
	resume := flag.Bool("resume", false, "Resume uploading the same observation files using their existing IDs")
	socatDestination := flag.String("download-socat", "", "Download the remote SOCat SQLite catalog to this file")
	mapManifest := flag.String("map-manifest", "", "Register the depth-one maps in this JSON file")
	mapCoverage := flag.String("map-coverage", "", "Register the sky coverage tiles in this JSON file after the map manifest")
	flag.Parse()

	upload := *lightcurveFile != "" || *cutoutFile != "" || *sourceFile != ""
	modes := 0
	for _, selected := range []bool{upload, *socatDestination != "", *mapManifest != ""} {
		if selected {
			modes++
		}
	}
	if modes != 1 || flag.NArg() != 0 || (!upload && (*createInstruments || *resume)) ||
		(*mapCoverage != "" && *mapManifest == "") {
		flag.Usage()
		os.Exit(2)
	}

	if *socatDestination != "" {
		if err := lc.ReadReaderConfigurationFromEnvironment().ReadSOCat(*socatDestination); err != nil {
			log.Fatal(err)
		}
		return
	}
	config := lc.ReadLightserveConfigFromEnvironment()
	var reader lc.ReaderConfiguration
	if *mapManifest != "" || *resume {
		reader = lc.ReadReaderConfigurationFromEnvironment()
	}
	if *mapManifest != "" {
		if err := config.UploadMapManifest(*mapManifest, reader); err != nil {
			log.Fatal(err)
		}
		if *mapCoverage != "" {
			if err := config.UploadMapCoverage(*mapCoverage, reader); err != nil {
				log.Fatal(err)
			}
		}
		return
	}

	var sources []lc.SourceUpload
	var measurements []lc.LightcurveDatapoint
	var cutouts []lc.Cutout
	if *sourceFile != "" {
		sources = lc.ReadSourceFromParquet(*sourceFile)
	}
	if *lightcurveFile != "" {
		measurements = lc.ReadLightcurveFromParquet(*lightcurveFile)
	}
	if *cutoutFile != "" {
		cutouts = lc.ReadCutoutFromParquet(*cutoutFile)
	}

	if *createInstruments {
		type band struct {
			frequency int
			module    string
		}
		seen := make(map[band]bool)
		var instruments []lc.InstrumentUpload
		for _, row := range measurements {
			key := band{row.Frequency, row.Module}
			if seen[key] {
				continue
			}
			seen[key] = true
			instruments = append(instruments, lc.InstrumentUpload{
				Frequency:  row.Frequency,
				Module:     row.Module,
				Telescope:  *telescope,
				Instrument: fmt.Sprintf("%s-%s", *telescope, row.Module),
			})
		}
		if err := config.UploadInstrumentRecords(instruments, *resume); err != nil {
			if *resume {
				log.Fatal(err)
			}
			log.Println(err)
		}
	}
	config.UploadSourcesWithReader(lc.SourcesForUpload(sources, measurements), reader)
	config.UploadObservationBatches(measurements, cutouts, *resume)
}
