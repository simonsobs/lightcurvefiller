package lightcurvefiller

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math"
	"mime/multipart"
	"net/http"
	"os"
	"slices"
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
	url := fmt.Sprintf("%s/sources/batch", c.host)
	client := c.GetClient()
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
			known, err := client.Get(c.host + "/sources/")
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
			records := make(map[uuid.UUID]SourceUpload, len(registered))
			for _, source := range registered {
				records[source.SourceID] = source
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
				c.UploadSources(missing)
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

	url := fmt.Sprintf("%s/instruments/", c.host)
	client := c.GetClient()

	for _, instrument := range instruments {
		json_content, err := json.Marshal(instrument)

		if err != nil {
			log.Panic("Could not marshal instrument to JSON ", instrument)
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

		if err != nil || res.StatusCode != 200 {
			log.Println("Failed to send data to /instruments/ endpoint ", res, err)
		}
	}
}

func uploadDataBatch(
	data *[]LightcurveDatapoint,
	batch_size int,
	url string,
	client *http.Client,
	batch_id <-chan int,
	timing chan<- time.Duration,
) {
	for batch := range batch_id {
		start_batch := batch * batch_size
		end_batch := min((batch+1)*batch_size, len(*data))

		data_upload := DataUpload{
			FluxMeasurements: (*data)[start_batch:end_batch],
		}

		json_batch, err := json.Marshal(data_upload)

		if err != nil {
			log.Panic("Could not marshal lightcurve data to JSON")
		}

		status_code := 999
		failures := 0
		time_to_send := time.Duration(-1000)

		for status_code != 200 {
			start := time.Now()
			request, err := http.NewRequest(
				http.MethodPut,
				url,
				bytes.NewBuffer(json_batch),
			)

			if err != nil {
				log.Panic("Error creating HTTP request")
			}

			res, err := client.Do(request)

			if err != nil {
				log.Println("Failed to send data to /observations/batch endpoint ", res)
			}

			status_code = res.StatusCode
			time_to_send = time.Since(start)

			if status_code != 200 {
				log.Printf("Error uploading data: %d", status_code)
				time.Sleep(time.Duration(failures*5) * time.Second)
				failures += 1
			}

			if failures > 5 {
				log.Panic("Failed over 5 times to send data to API endpoint")
			}
		}

		timing <- time_to_send
	}
}

func uploadCutoutBatch(
	data *[]Cutout,
	batch_size int,
	url string,
	client *http.Client,
	batch_id <-chan int,
	timing chan<- time.Duration,
) {
	for batch := range batch_id {
		start_batch := batch * batch_size
		end_batch := min((batch+1)*batch_size, len(*data))

		data_upload := DataUpload{
			Cutouts: (*data)[start_batch:end_batch],
		}

		json_batch, err := json.Marshal(data_upload)

		if err != nil {
			log.Panic("Could not marshal lightcurve data to JSON")
		}

		status_code := 999
		failures := 0
		time_to_send := time.Duration(-1000)

		for status_code != 200 {
			start := time.Now()
			request, err := http.NewRequest(
				http.MethodPut,
				url,
				bytes.NewBuffer(json_batch),
			)

			if err != nil {
				log.Panic("Error creating HTTP request")
			}

			res, err := client.Do(request)

			if err != nil {
				body, readErr := io.ReadAll(res.Body)
				res.Body.Close()
				log.Println("Failed to send data to /observations/batch endpoint", res, body, readErr)
			}

			status_code = res.StatusCode
			time_to_send = time.Since(start)

			if status_code != 200 {
				log.Printf("Error uploading data: %d", status_code)
				time.Sleep(time.Duration(failures*5) * time.Second)
				failures += 1
			}

			if failures > 5 {
				log.Panic("Failed over 5 times to send data to API endpoint")
			}
		}

		timing <- time_to_send
	}
}

// Upload data to the Lightgest API in batches.
// We always use the batch endpoint, it is much faster.
// We upload data using goroutines in parallel.
func (c LightServeConfiguration) UploadData(data []LightcurveDatapoint, cutouts []Cutout) (time.Duration, []time.Duration) {
	number_of_data_batches := int(math.Ceil(float64(len(data)) / float64(c.batch_size)))
	number_of_cutout_batches := int(math.Ceil(float64(len(cutouts)) / float64(c.batch_size)))
	total_batches := number_of_cutout_batches + number_of_data_batches
	log.Printf("Uploading using %d batches\n", total_batches)
	url := fmt.Sprintf("%s/observations/batch", c.host)
	client := c.GetClient()

	data_batch_ids := make(chan int, number_of_data_batches)
	data_timing_channel := make(chan time.Duration, number_of_data_batches)
	var timings []time.Duration

	start := time.Now()

	// Upload all data before any cutouts because we rely on foreign key constraints
	if data != nil {
		for w := 1; w <= c.number_of_workers; w++ {
			go uploadDataBatch(&data, c.batch_size, url, client, data_batch_ids, data_timing_channel)
		}

		for batch := range number_of_data_batches {
			data_batch_ids <- batch
		}

		close(data_batch_ids)

		for range number_of_data_batches {
			timings = append(timings, <-data_timing_channel)
		}
	}

	// Now we can upload the cutouts as we have confirmed we have all the flux measurements.
	if cutouts != nil {
		cutout_batch_ids := make(chan int, number_of_cutout_batches)
		cutout_timing_channel := make(chan time.Duration, number_of_cutout_batches)

		for w := 1; w <= c.number_of_workers; w++ {
			go uploadCutoutBatch(&cutouts, c.batch_size, url, client, cutout_batch_ids, cutout_timing_channel)
		}

		for batch := range number_of_cutout_batches {
			cutout_batch_ids <- batch
		}

		close(cutout_batch_ids)

		for range number_of_cutout_batches {
			timings = append(timings, <-cutout_timing_channel)
		}
	}

	total_time := time.Since(start)

	return total_time, timings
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
