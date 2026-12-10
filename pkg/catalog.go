package lightcurvefiller

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/google/uuid"
)

// ReadSOCat downloads a SQLite catalog and atomically replaces the destination.
func (c ReaderConfiguration) ReadSOCat(destination string) error {
	url := strings.TrimRight(c.host, "/") + "/socat.sqlite"
	response, err := c.GetClient().Get(url)
	if err != nil {
		return fmt.Errorf("downloading SOCat: %w", err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("downloading SOCat: %w", HTTPStatusError(response))
	}

	const sqliteHeader = "SQLite format 3\x00"
	header := make([]byte, len(sqliteHeader))
	if _, err := io.ReadFull(response.Body, header); err != nil {
		return fmt.Errorf("reading SOCat SQLite header: %w", err)
	}
	if string(header) != sqliteHeader {
		return fmt.Errorf("SOCat download did not contain a SQLite database")
	}

	file, err := os.CreateTemp(filepath.Dir(destination), ".socat-*.sqlite")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	defer file.Close()
	if _, err := io.Copy(file, io.MultiReader(bytes.NewReader(header), response.Body)); err != nil {
		return fmt.Errorf("saving SOCat: %w", err)
	}
	if err := file.Close(); err != nil {
		return err
	}
	return os.Rename(file.Name(), destination)
}

// DepthOneMapIdentity identifies the observation independently of its product paths.
type DepthOneMapIdentity struct {
	MapID     uuid.UUID `json:"map_id"`
	MapName   string    `json:"map_name"`
	TubeSlot  string    `json:"tube_slot"`
	Frequency string    `json:"frequency"`
	Start     time.Time `json:"start_time"`
	Stop      time.Time `json:"stop_time"`
}

// UploadMapManifest registers a JSON array of DepthOneMap records with their local UUIDs.
// On retry, an existing matching map keeps its remote product paths.
func (c LightServeConfiguration) UploadMapManifest(filename string, reader ReaderConfiguration) error {
	contents, err := os.ReadFile(filename)
	if err != nil {
		return err
	}
	var records []json.RawMessage
	if err := json.Unmarshal(contents, &records); err != nil {
		return fmt.Errorf("reading map manifest: %w", err)
	}
	if records == nil {
		return fmt.Errorf("map manifest must contain an array of depth-one maps")
	}

	maps := make([]DepthOneMapIdentity, len(records))
	seen := make(map[uuid.UUID]bool, len(records))
	for index, record := range records {
		row := &maps[index]
		if err := json.Unmarshal(record, row); err != nil {
			return fmt.Errorf("map manifest row %d: %w", index+1, err)
		}
		if row.MapID == uuid.Nil || row.MapName == "" || row.TubeSlot == "" || row.Frequency == "" ||
			row.Start.IsZero() || row.Stop.IsZero() || row.Stop.Before(row.Start) {
			return fmt.Errorf("missing or invalid map identity in manifest row %d", index+1)
		}
		if seen[row.MapID] {
			return fmt.Errorf("duplicate map UUID %s in manifest", row.MapID)
		}
		seen[row.MapID] = true
	}

	writeClient, readClient := c.GetClient(), reader.GetClient()
	collection := strings.TrimRight(c.host, "/") + "/maps/"
	for index, row := range maps {
		request, err := http.NewRequest(http.MethodPut, collection, bytes.NewReader(records[index]))
		if err != nil {
			return err
		}
		response, err := writeClient.Do(request)
		if err != nil {
			return fmt.Errorf("registering map %s: %w", row.MapID, err)
		}
		if response.StatusCode == http.StatusConflict {
			response.Body.Close()
			item := strings.TrimRight(reader.host, "/") + "/maps/" + row.MapID.String()
			response, err = readClient.Get(item)
			if err != nil {
				return fmt.Errorf("checking existing map %s: %w", row.MapID, err)
			}
		}
		if response.StatusCode != http.StatusOK {
			err := HTTPStatusError(response)
			response.Body.Close()
			return fmt.Errorf("registering or checking map %s: %w", row.MapID, err)
		}

		var stored DepthOneMapIdentity
		err = json.NewDecoder(response.Body).Decode(&stored)
		response.Body.Close()
		if err != nil {
			return fmt.Errorf("decoding registered map %s: %w", row.MapID, err)
		}
		if stored.MapID != row.MapID || stored.MapName != row.MapName || stored.TubeSlot != row.TubeSlot ||
			stored.Frequency != row.Frequency || !stored.Start.Equal(row.Start) || !stored.Stop.Equal(row.Stop) {
			return fmt.Errorf("remote map identity differs for %s", row.MapID)
		}
	}
	return nil
}

// HTTPStatusError reads a bounded diagnostic from an unsuccessful API response.
func HTTPStatusError(response *http.Response) error {
	body, err := io.ReadAll(io.LimitReader(response.Body, 8192))
	if err != nil {
		return fmt.Errorf("%s (reading response: %w)", response.Status, err)
	}
	return fmt.Errorf("%s: %s", response.Status, strings.TrimSpace(string(body)))
}
