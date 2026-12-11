// Handles reading (and also benchmarking) results from the database once
// it has been filled. Reads entire source lightcurves and binned versions
// so we can understand both internal and external latency.
package lightcurvefiller

import (
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"time"
)

type ReaderConfiguration struct {
	enable            bool      // Whether to attempt reading at all
	host              string    // Hostname (including port) of lightserve server
	use_bearer        bool      // Whether to use the Bearer token
	bearer            string    // Bearer token (only used if use_bearer)
	allow_self_signed bool      // Whether to allow self-signed certificates
	sources_to_read   int       // Total number of sources to read back
	read_frequency    bool      // Whether to read frequency-binned lightcurves
	read_all          bool      // Whether to read the un-binned lightcurve
	read_summary      bool      // Whether to read the source summary
	start_time        time.Time // Start date for querying
	end_time          time.Time // End date for querying

	soauth soauthConfiguration
}

// JSON Response from /sources; only partial information is required
type sourceResponse struct {
	SourceID string         `json:"source_id"` // SourceID
	Name     string         `json:"name"`
	RA       float64        `json:"ra"`
	Dec      float64        `json:"dec"`
	Variable bool           `json:"variable"`
	Extra    map[string]any `json:"extra"`
}

// Read all the SourceIDs from the lightcurve egress server.
func (c ReaderConfiguration) ReadSourceIDs() []sourceResponse {
	url := fmt.Sprintf("%s/sources/", c.host)
	client := c.GetClient()

	response, err := client.Get(url)

	if err != nil {
		log.Panic("Could not get", url)
	}

	var sources []sourceResponse

	err = json.NewDecoder(response.Body).Decode(&sources)

	if err != nil {
		log.Panic(
			"Cound not unmarshal the list of sources with response code ",
			response.StatusCode,
			" from URL ",
			url,
		)
	}

	return sources
}

// Return the time taken (round-trip) to get a response.
func timedHTTPRequest(endpoint string, host string, client *http.Client) time.Duration {
	url := fmt.Sprintf("%s/%s", host, endpoint)

	start := time.Now()
	_, err := client.Get(url)
	end := time.Now()

	if err != nil {
		log.Panic("Could not recieve HTTP GET request at ", url)
	}

	return end.Sub(start)
}

// Read the frequency-binned lightcurves for the number of lightcurves requested.
func (c ReaderConfiguration) readFrequencyBinnedLightcurves(sources []sourceResponse) []time.Duration {
	number_read := 0
	timings := make([]time.Duration, c.sources_to_read)

	// In theory we could allow this to be changed from the default weekly binned case
	parameters := fmt.Sprintf(
		"start_time=%s&end_time=%s&selection_strategy=frequency",
		c.start_time.Format(time.RFC3339),
		c.end_time.Format(time.RFC3339),
	)

	client := c.GetClient()

	for number_read < c.sources_to_read {
		source := sources[RandomIntegerBetween(0, len(sources))]
		endpoint := fmt.Sprintf("lightcurves/%s/binned?%s", source.SourceID, parameters)

		timings[number_read] = timedHTTPRequest(endpoint, c.host, client)

		number_read++
	}

	return timings
}

// Read the unbinned data for the number of lightcurves requested.
func (c ReaderConfiguration) readUnBinnedLightcurves(sources []sourceResponse) []time.Duration {
	number_read := 0
	timings := make([]time.Duration, c.sources_to_read)

	client := c.GetClient()

	for number_read < c.sources_to_read {
		source := sources[RandomIntegerBetween(0, len(sources))]
		endpoint := fmt.Sprintf("lightcurves/%s/unbinned", source.SourceID)

		timings[number_read] = timedHTTPRequest(endpoint, c.host, client)

		number_read++
	}

	return timings
}

// Read the source 'summary' information for the number of lightcurves requestsed
func (c ReaderConfiguration) readSourceSummaries(sources []sourceResponse) []time.Duration {
	number_read := 0
	timings := make([]time.Duration, c.sources_to_read)

	client := c.GetClient()

	for number_read < c.sources_to_read {
		source := sources[RandomIntegerBetween(0, len(sources))]
		endpoint := fmt.Sprintf("sources/%s/summary", source.SourceID)

		timings[number_read] = timedHTTPRequest(endpoint, c.host, client)

		number_read++
	}

	return timings
}

// Perform the 'read' trials and return data
func (c ReaderConfiguration) ReadData(b BenchmarkConfiguration) {
	sources := c.ReadSourceIDs()
	if len(sources) == 0 {
		log.Println("No catalog sources available for read benchmarks")
		return
	}

	if c.read_frequency {
		start := time.Now()
		data := c.readFrequencyBinnedLightcurves(sources)
		total_time := time.Since(start)
		benchmark, _ := b.SaveReadBenchmarkResult(c, data, "read_binned.json", total_time)
		log.Printf("Read frequency binned result: %s\n", benchmark.String())
	}

	if c.read_all {
		start := time.Now()
		data := c.readUnBinnedLightcurves(sources)
		total_time := time.Since(start)
		benchmark, _ := b.SaveReadBenchmarkResult(c, data, "read_unbinned.json", total_time)
		log.Printf("Read unbinned result: %s\n", benchmark.String())
	}

	if c.read_summary {
		start := time.Now()
		data := c.readSourceSummaries(sources)
		total_time := time.Since(start)
		benchmark, _ := b.SaveReadBenchmarkResult(c, data, "read_summaries.json", total_time)
		log.Printf("Read summary result: %s\n", benchmark.String())
	}
}
