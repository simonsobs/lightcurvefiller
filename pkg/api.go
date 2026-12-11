package lightcurvefiller

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"mime/multipart"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
)

// Configuration for API connections to the Lightgest server
type LightServeConfiguration struct {
	host               string // Hostname (including port) of lightgest server
	batch_size         int    // Size of batches to upload data in
	use_bearer         bool   // Whether to use the Bearer token
	bearer             string // Bearer token (only used if use_bearer)
	upload_parquet     bool   // Whether to upload using parquet
	allow_self_signed  bool   // Whether to allow self-signed certificates
	enable             bool   // Whether to actually upload things to lightserve
	upload_instruments bool   // Whether to upload telescope/instrument metadata
	number_of_workers  int    // Number of upload workers for 'actual' data

	soauth soauthConfiguration
}

type InstrumentUploadDetails struct {
	Detail string `json:"detail"`
}

// SourceUpload holds a catalog source and its optional candidate review.
type SourceUpload struct {
	SourceID       uuid.UUID  `json:"source_id" parquet:"source_id"`
	Name           *string    `json:"name" parquet:"name,optional"`
	Ra             *float64   `json:"ra" parquet:"ra,optional"`
	Dec            *float64   `json:"dec" parquet:"dec,optional"`
	FluxMjy        *float64   `json:"flux_mjy,omitempty" parquet:"flux_mjy,optional"`
	Monitored      bool       `json:"monitored" parquet:"monitored"`
	Pointing       bool       `json:"pointing" parquet:"pointing"`
	Variable       bool       `json:"variable" parquet:"variable"`
	Extra          any        `json:"extra" parquet:"extra,variant"`
	Properties     any        `json:"properties,omitempty" parquet:"properties,variant"`
	FirstSeen      *time.Time `json:"first_seen,omitempty" parquet:"first_seen,optional"`
	LastSeen       *time.Time `json:"last_seen,omitempty" parquet:"last_seen,optional"`
	Status         *string    `json:"status,omitempty" parquet:"status,optional"`
	Version        *int64     `json:"version,omitempty" parquet:"version,optional"`
	ReviewedBy     *string    `json:"reviewed_by,omitempty" parquet:"reviewed_by,optional"`
	ReviewedAt     *time.Time `json:"reviewed_at,omitempty" parquet:"reviewed_at,optional"`
	ReviewMetadata any        `json:"review_metadata,omitempty" parquet:"review_metadata,variant"`
	mapReference   bool       // Measurements can refer to a catalog source created by an earlier map.
}

// CanonicalJSON encodes the complete source as returned by LightGest for upload retries.
func (s SourceUpload) CanonicalJSON() []byte {
	if s.Ra != nil && *s.Ra >= 180 {
		signed := *s.Ra - 360
		s.Ra = &signed
	}
	for _, field := range []**time.Time{&s.FirstSeen, &s.LastSeen, &s.ReviewedAt} {
		if *field != nil {
			utc := (*field).UTC()
			*field = &utc
		}
	}

	data, err := json.Marshal(s)
	if err != nil {
		log.Panicf("encoding source %s: %v", s.SourceID, err)
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.UseNumber()
	var fields map[string]any
	if err := decoder.Decode(&fields); err != nil {
		log.Panicf("decoding source %s: %v", s.SourceID, err)
	}

	// LightGest fills omitted keys in these metadata objects on creation.
	for field, defaults := range map[string]map[string]any{
		"extra": {
			"cross_matches": []string{}, "flags": []string{}, "simulation_scenario": nil,
			"reference_name": nil, "simulation_seed": nil,
		},
		"properties": {"median_flux": map[string]float64{}},
	} {
		if metadata, ok := fields[field].(map[string]any); ok {
			for key, value := range defaults {
				if _, supplied := metadata[key]; !supplied {
					metadata[key] = value
				}
			}
		}
	}
	// LightGest stores median flux values as floats, including integer inputs.
	properties, _ := fields["properties"].(map[string]any)
	fluxes, _ := properties["median_flux"].(map[string]any)
	for band, value := range fluxes {
		if number, ok := value.(json.Number); ok {
			flux, err := number.Float64()
			if err != nil {
				log.Panicf("decoding median flux for source %s: %v", s.SourceID, err)
			}
			fluxes[band] = flux
		}
	}
	data, err = json.Marshal(fields)
	if err != nil {
		log.Panicf("encoding source %s: %v", s.SourceID, err)
	}
	return data
}

// Helper type for uploading modules as 'instruments'
type InstrumentUpload struct {
	Frequency  int                     `json:"frequency"`
	Module     string                  `json:"module"`
	Telescope  string                  `json:"telescope"`
	Instrument string                  `json:"instrument"`
	Details    InstrumentUploadDetails `json:"details"`
}

// Helper type for batched uploads of lightcurve data
type DataUpload struct {
	FluxMeasurements []LightcurveDatapoint `json:"flux_measurements"`
	Cutouts          []Cutout              `json:"cutouts"`
}

const (
	PendingAssignment int64 = 1
	NoiseAssignment   int64 = 3
)

// SourcesForUpload fills in missing source positions from their earliest flux in the file.
func SourcesForUpload(sources []SourceUpload, data []LightcurveDatapoint) []SourceUpload {
	sources = slices.Clone(sources)
	known := make(map[uuid.UUID]int, len(sources))
	for i, source := range sources {
		if _, found := known[source.SourceID]; found {
			log.Panicf("Duplicate source UUID in source file: %s", source.SourceID)
		}
		sources[i].mapReference = false
		known[source.SourceID] = i
	}

	earliest := make(map[uuid.UUID]LightcurveDatapoint)
	for _, row := range data {
		if index, found := known[row.SourceID]; found {
			sources[index].mapReference = true
			continue
		}
		if row.SourceID == uuid.Nil {
			log.Panic("Cannot create a source from a flux row without a source UUID")
		}

		if first, found := earliest[row.SourceID]; !found || row.Time.Before(first.Time) {
			earliest[row.SourceID] = row
		}
	}

	for _, row := range earliest {
		sources = append(sources, SourceUpload{SourceID: row.SourceID, Ra: &row.Ra, Dec: &row.Dec, mapReference: true})
	}
	return sources
}

// UploadSources creates sources in batches and reuses previously uploaded UUIDs.
func (c LightServeConfiguration) UploadSources(sources []SourceUpload) {
	c.UploadSourcesWithReader(sources, ReaderConfiguration{})
}

// UploadSourcesWithReader uses the egress API to check source conflicts when configured.
func (c LightServeConfiguration) UploadSourcesWithReader(sources []SourceUpload, reader ReaderConfiguration) {
	writeHost := strings.TrimRight(c.host, "/")
	readHost := strings.TrimRight(reader.host, "/")
	url := writeHost + "/sources/batch"
	client := c.GetClient()
	defer client.CloseIdleConnections()
	if c.batch_size <= 0 {
		log.Panic("Source upload batch size must be positive")
	}

	for batch := range slices.Chunk(sources, c.batch_size) {
		json_content, err := json.Marshal(batch)

		if err != nil {
			log.Panic("Could not marshal source batch to JSON")
		}

		request, err := http.NewRequest(
			http.MethodPut,
			url,
			bytes.NewBuffer(json_content),
		)

		if err != nil {
			log.Panic("Error creating HTTP request")
		}

		res, err := client.Do(request)

		if err != nil {
			log.Panic(err)
		}
		res.Body.Close()
		if res.StatusCode == http.StatusConflict {
			// Successive maps may contain both known and new source UUIDs.
			records := make(map[uuid.UUID]SourceUpload)
			if readHost == "" {
				known, err := client.Get(writeHost + "/sources/")
				if err != nil {
					log.Panic(err)
				}
				var registered []SourceUpload
				decoder := json.NewDecoder(known.Body)
				decoder.UseNumber()
				err = decoder.Decode(&registered)
				known.Body.Close()
				if known.StatusCode != http.StatusOK || err != nil {
					log.Panicf("listing catalog sources: %s (%v)", known.Status, err)
				}
				for _, source := range registered {
					records[source.SourceID] = source
				}
			} else {
				readClient := reader.GetClient()
				for _, source := range batch {
					known, err := readClient.Get(readHost + "/sources/" + source.SourceID.String())
					if err != nil {
						log.Panicf("checking existing source %s: %v", source.SourceID, err)
					}
					if known.StatusCode == http.StatusNotFound {
						known.Body.Close()
						continue
					}
					if known.StatusCode != http.StatusOK {
						err := HTTPStatusError(known)
						known.Body.Close()
						log.Panicf("checking existing source %s: %v", source.SourceID, err)
					}
					var stored SourceUpload
					decoder := json.NewDecoder(known.Body)
					decoder.UseNumber()
					err = decoder.Decode(&stored)
					known.Body.Close()
					if err != nil {
						log.Panicf("decoding existing source %s: %v", source.SourceID, err)
					}
					if stored.SourceID != source.SourceID {
						log.Panicf("remote source identity differs for %s", source.SourceID)
					}
					records[stored.SourceID] = stored
				}
				readClient.CloseIdleConnections()
			}
			var missing []SourceUpload
			for _, source := range batch {
				stored, found := records[source.SourceID]
				if !found {
					missing = append(missing, source)
					continue
				}
				if source.mapReference && source.Status == nil {
					log.Printf("Map measurements reference existing source %s. Keeping its stored catalog fields.", source.SourceID)
					continue
				}
				if !bytes.Equal(source.CanonicalJSON(), stored.CanonicalJSON()) {
					log.Panicf("source %s already exists with different source data: %s", source.SourceID, res.Status)
				}
			}
			if len(missing) < len(batch) {
				c.UploadSourcesWithReader(missing, reader)
				continue
			}
		}
		if res.StatusCode != http.StatusOK {
			log.Panicf("registering sources: %s", res.Status)
		}
	}
}

// Upload instrument information to the Lightgest API, stored internally
// here as 'Module' information.
func (c LightServeConfiguration) UploadInstruments(telescope Telescope) {
	instruments := make([]InstrumentUpload, len(telescope.Modules)*2)

	for index, module := range telescope.Modules {
		instruments[index*2] = InstrumentUpload{
			Frequency:  module.Frequencies[0],
			Module:     module.Identifier,
			Telescope:  telescope.Name,
			Instrument: fmt.Sprintf("%s-%s", telescope.Name, module.Identifier),
			Details:    InstrumentUploadDetails{Detail: "test"},
		}
		instruments[index*2+1] = InstrumentUpload{
			Frequency:  module.Frequencies[1],
			Module:     module.Identifier,
			Telescope:  telescope.Name,
			Instrument: fmt.Sprintf("%s-%s", telescope.Name, module.Identifier),
			Details:    InstrumentUploadDetails{Detail: "test"},
		}
	}

	if err := c.UploadInstrumentRecords(instruments, false); err != nil {
		log.Println(err)
	}
}

// UploadInstrumentRecords registers the distinct bands measured by the reader.
func (c LightServeConfiguration) UploadInstrumentRecords(instruments []InstrumentUpload, resume bool) error {
	url := strings.TrimRight(c.host, "/") + "/instruments/"
	if resume {
		url += "?resume=true"
	}
	client := c.GetClient()
	var failures error
	for _, instrument := range instruments {
		body, err := json.Marshal(instrument)
		if err != nil {
			return err
		}
		request, err := http.NewRequest(http.MethodPut, url, bytes.NewReader(body))
		if err != nil {
			return err
		}
		response, err := client.Do(request)
		if err == nil {
			if response.StatusCode != http.StatusOK {
				err = HTTPStatusError(response)
			} else {
				_, err = io.Copy(io.Discard, response.Body)
			}
			response.Body.Close()
		}
		if err != nil {
			failures = errors.Join(failures, fmt.Errorf("registering %s at %d GHz: %w", instrument.Module, instrument.Frequency, err))
		}
	}
	return failures
}

// UploadData uploads new flux measurements followed by their cutouts.
func (c LightServeConfiguration) UploadData(data []LightcurveDatapoint, cutouts []Cutout) (time.Duration, []time.Duration) {
	return c.UploadObservationBatches(data, cutouts, false)
}

// UploadObservationBatches uploads observations, optionally reusing previously uploaded IDs.
func (c LightServeConfiguration) UploadObservationBatches(data []LightcurveDatapoint, cutouts []Cutout, resume bool) (time.Duration, []time.Duration) {
	if c.batch_size <= 0 || c.number_of_workers <= 0 {
		log.Panic("Observation upload batch size and worker count must be positive")
	}
	url := strings.TrimRight(c.host, "/") + "/observations/batch"
	if resume {
		url += "?resume=true"
	}
	client := c.GetClient()
	defer client.CloseIdleConnections()

	var fluxBatches, cutoutBatches []DataUpload
	for batch := range slices.Chunk(data, c.batch_size) {
		fluxBatches = append(fluxBatches, DataUpload{FluxMeasurements: batch})
	}
	for batch := range slices.Chunk(cutouts, c.batch_size) {
		cutoutBatches = append(cutoutBatches, DataUpload{Cutouts: batch})
	}
	log.Printf("Uploading using %d batches", len(fluxBatches)+len(cutoutBatches))

	type batchResult struct {
		duration time.Duration
		err      error
	}
	var timings []time.Duration
	start := time.Now()
	// All fluxes must finish before uploading any of their cutouts.
	for _, batches := range [][]DataUpload{fluxBatches, cutoutBatches} {
		pending := make(chan DataUpload, len(batches))
		completed := make(chan batchResult, len(batches))
		for _, batch := range batches {
			pending <- batch
		}
		close(pending)
		for range min(c.number_of_workers, len(batches)) {
			go func() {
				for batch := range pending {
					duration, err := SendObservationBatch(client, url, batch)
					completed <- batchResult{duration, err}
				}
			}()
		}
		var failures error
		for range batches {
			result := <-completed
			timings = append(timings, result.duration)
			failures = errors.Join(failures, result.err)
		}
		if failures != nil {
			log.Panicf("uploading observations: %v", failures)
		}
	}
	return time.Since(start), timings
}

// SendObservationBatch submits a batch and retries transient HTTP failures.
func SendObservationBatch(client *http.Client, url string, batch DataUpload) (time.Duration, error) {
	body, err := json.Marshal(batch)
	if err != nil {
		return 0, err
	}
	for attempt := 0; ; attempt++ {
		request, err := http.NewRequest(http.MethodPut, url, bytes.NewReader(body))
		if err != nil {
			return 0, err
		}
		start := time.Now()
		response, err := client.Do(request)
		duration := time.Since(start)
		if err == nil {
			if response.StatusCode == http.StatusOK {
				_, err = io.Copy(io.Discard, response.Body)
				response.Body.Close()
				return duration, err
			}
			err = HTTPStatusError(response)
			response.Body.Close()
			if response.StatusCode < 500 && response.StatusCode != http.StatusTooManyRequests &&
				response.StatusCode != http.StatusRequestTimeout {
				return duration, err
			}
		}
		if attempt == 5 {
			return duration, err
		}
		log.Printf("Retrying observation batch after %v", err)
		time.Sleep(time.Duration(attempt*5) * time.Second)
	}
}

// UploadParquet uploads a flux measurement file and panics if the upload fails.
func (c LightServeConfiguration) UploadParquet(filename string) {
	url := fmt.Sprintf("%s/observations/parquet", c.host)
	client := c.GetClient()

	log.Printf("Attempting to upload parquet file %s to %s", filename, url)

	contents, err := os.ReadFile(filename)
	if err != nil {
		log.Panicf("Unable to read %s: %v", filename, err)
	}

	var buf bytes.Buffer
	writer := multipart.NewWriter(&buf)
	part, err := writer.CreateFormFile("file", "upload.parquet")

	if err != nil {
		log.Panicf("Error creating multipart upload for %s: %v", filename, err)
	}

	if _, err := part.Write(contents); err != nil {
		log.Panicf("Error writing multipart upload for %s: %v", filename, err)
	}

	if err := writer.Close(); err != nil {
		log.Panicf("Error closing multipart upload for %s: %v", filename, err)
	}

	request, err := http.NewRequest(
		http.MethodPost,
		url,
		&buf,
	)
	if err != nil {
		log.Panicf("Error creating upload request for %s: %v", filename, err)
	}
	request.Header.Set("Content-Type", writer.FormDataContentType())

	log.Printf("Header Content-Type: %s", request.Header.Get("Content-Type"))
	res, err := client.Do(request)

	if err != nil {
		log.Panicf("Error uploading %s: %v", filename, err)
	}
	defer res.Body.Close()

	if res.StatusCode != http.StatusOK {
		body, err := io.ReadAll(res.Body)
		if err != nil {
			log.Panicf("Error uploading %s: %s (reading response: %v)", filename, res.Status, err)
		}
		log.Panicf("Error uploading %s: %s: %s", filename, res.Status, body)
	}
}
