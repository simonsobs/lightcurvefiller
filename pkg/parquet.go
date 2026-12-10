package lightcurvefiller

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path"
	"reflect"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/parquet-go/parquet-go"
)

// Configuration for the parquet output.
type ParquetConfiguration struct {
	enable    bool
	base_path string
	compress  bool
}

// LightcurveDB writes UUIDs as strings; SOTRPLib writes their 16-byte representation.
type parquetUUIDColumn struct{ parquet.Type }

func (t parquetUUIDColumn) AssignValue(dst reflect.Value, value parquet.Value) error {
	return dst.Addr().Interface().(*uuid.UUID).Scan(value.ByteArray())
}

// Read a parquet file. This wrapper is needed to support `any` values in the
// struct that are read from parquet. This is useful for e.g. structs containing
// the `extra` field that are intended to become JSONB columns.
func ReadParquetFile[T any](filename string) ([]T, error) {
	if reflect.TypeFor[T]().Kind() != reflect.Struct {
		return nil, fmt.Errorf("ReadParquetFile: provided a type that is not a struct")
	}

	f, err := os.Open(filename)

	if err != nil {
		return nil, err
	}

	defer f.Close()

	info, err := f.Stat()

	if err != nil {
		return nil, err
	}

	// A pending-only map has zero catalog columns and no pages to index.
	parquet_file, err := parquet.OpenFile(f, info.Size(), parquet.SkipPageIndex(true))
	if err != nil {
		return nil, err
	}
	if parquet_file.NumRows() == 0 {
		return nil, nil
	}
	if reflect.TypeFor[T]() == reflect.TypeFor[Cutout]() {
		// Decode the nested pixel arrays using the Go struct's list schema.
		return parquet.Read[T](f, info.Size())
	}
	if reflect.TypeFor[T]() == reflect.TypeFor[SourceUpload]() {
		if parquet_file.Root().Column("source_id") == nil {
			return nil, fmt.Errorf("source file is missing the source_id column")
		}
		for _, name := range []string{"ra", "dec", "extra"} {
			if parquet_file.Root().Column("candidate_"+name) != nil {
				return nil, fmt.Errorf("source column candidate_%s is unsupported: use %s", name, name)
			}
		}
	}

	target_schema := parquet.SchemaOf(new(T))
	fields := parquet.Group{}
	for _, field := range target_schema.Fields() {
		column := parquet_file.Root().Column(field.Name())
		if column != nil {
			if field.Name() == "frequency" && reflect.TypeFor[T]() == reflect.TypeFor[LightcurveDatapoint]() &&
				column.Type().Kind() != parquet.Int32 && column.Type().Kind() != parquet.Int64 {
				return nil, fmt.Errorf("frequency column must contain integer GHz values, found %s", column.Type())
			}
			var node parquet.Node = column
			if (field.Name() == "source_id" || field.Name() == "measurement_id" || field.Name() == "map_id") &&
				column.Type().Kind() == parquet.ByteArray {
				node = parquet.Leaf(parquetUUIDColumn{column.Type()})
			}
			if (field.Optional() || column.Optional()) && node.Required() {
				node = parquet.Optional(node)
			}
			fields[field.Name()] = node
		}
	}

	if len(fields) == 0 {
		return nil, fmt.Errorf("ReadParquetFile: no matching columns found in file")
	}

	schema := parquet.NewSchema(target_schema.Name(), fields)

	return parquet.Read[T](f, info.Size(), schema)
}

// Write the day's data to a single parquet file.
func (p ParquetConfiguration) WriteData(data []LightcurveDatapoint, date time.Time) (string, error) {
	filename := path.Join(p.base_path, fmt.Sprintf("%s.parquet", date.Format(time.DateOnly)))

	log.Printf("Writing parquet file to %s", filename)

	options := []parquet.WriterOption{}

	if p.compress {
		options = append(options, parquet.Compression(&parquet.Gzip))
	}

	err := parquet.WriteFile(filename, data, options...)

	return filename, err
}

// Read a set of lightcurve data points from a parquet file.
func ReadLightcurveFromParquet(filename string) []LightcurveDatapoint {
	log.Printf("Reading parquet file at %s to extract lightcurve datapoints", filename)

	rows, err := ReadParquetFile[LightcurveDatapoint](filename)

	if err != nil {
		log.Fatalln("Unable to read parquet file at", filename, err)
	}

	for index, row := range rows {
		if row.Ra >= 180 {
			rows[index].Ra -= 360
		}
		if row.MapType == "" && row.MapCatCatalog == "" && row.PhotometryProduct == "" {
			// Older files included a map UUID without the remaining provenance fields.
			rows[index].MapID = nil
		} else if row.MapID == nil || *row.MapID == uuid.Nil || row.MapType == "" ||
			row.MapCatCatalog == "" || row.PhotometryProduct == "" {
			log.Fatalf("Incomplete map provenance in %s at row %d", filename, index+1)
		}
	}

	return rows
}

// Read a set of cutouts from a parquet file
func ReadCutoutFromParquet(filename string) []Cutout {
	log.Printf("Reading parquet file at %s to extract cutouts", filename)

	rows, err := ReadParquetFile[Cutout](filename)

	if err != nil {
		log.Fatalln("Unable to read parquet file at", filename, err)
	}

	return rows
}

// Read a set of sources from a parquet file
func ReadSourceFromParquet(filename string) []SourceUpload {
	log.Printf("Reading parquet file at %s to extract source information", filename)

	rows, err := ReadParquetFile[SourceUpload](filename)

	if err != nil {
		log.Fatalln("Unable to read parquet file at", filename, err)
	}

	for i := range rows {
		source := &rows[i]
		if source.SourceID == uuid.Nil {
			log.Panicf("missing or zero source_id in %s at row %d", filename, i+1)
		}
		if source.Ra != nil && *source.Ra >= 180 {
			*source.Ra -= 360
		}

		// LightcurveDB stores metadata objects as JSON text in sources.parquet.
		for _, field := range []*any{&source.Extra, &source.Properties, &source.ReviewMetadata} {
			if value, ok := (*field).(string); ok {
				if !json.Valid([]byte(value)) {
					log.Panicf("invalid JSON metadata for source %s in %s", source.SourceID, filename)
				}
				decoder := json.NewDecoder(strings.NewReader(value))
				decoder.UseNumber()
				if err := decoder.Decode(field); err != nil {
					log.Panicf("decoding metadata for source %s in %s: %v", source.SourceID, filename, err)
				}
			}
		}
	}

	return rows
}
