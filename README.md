LightCurveFiller
================

This is a data simulation tool designed to produce fake lightcurves with
a similar sampling strategy to the real SO pipeline. The lightcurve data is
then uploaded to the `lightgest` server.

The default simulation includes active, overridden, and clear observations.
For each source, one in every eight consecutive module and frequency samples
sets bit 0, and the next sample sets and overrides that bit. The selection
rotates by source and observing day. A simulated cutout carries the same masks
as its measurement.

Requirements
------------

- `go > 1.25.0`
- `github.com/google/uuid v1.6.0`

Building
--------

The application can be built using the `golang` toolchain:
```shell
go build cmd/main.go
```
This produces a binary, `main`. You can invoke this with `./main`

Configuration
-------------

All relevant parameters can be configured using environment
variables. By default, `main` will print the list of used parameters
to the console. They are (note that dates default to the current date
as 'end' and now minus one year for start):
```shell
LIGHTCURVE_EARLIEST_PEAK_TIME=2025-05-20
LIGHTCURVE_LATEST_PEAK_TIME=2026-05-20
LIGHTCURVE_SHORTEST_WIDTH=24h0m0s
LIGHTCURVE_LONGEST_WIDTH=512h0m0s
LIGHTCURVE_LOWEST_BASE=50.000000
LIGHTCURVE_HIGHEST_BASE=500.000000
LIGHTCURVE_LOWEST_FLARE=200.000000
LIGHTCURVE_HIGHEST_FLARE=3000.000000
LIGHTCURVE_LOWEST_SCATTER=25.000000
LIGHTCURVE_HIGHEST_SCATTER=200.000000
LIGHTCURVE_LOWEST_SPECTRAL_INDEX=-1.000000
LIGHTCURVE_HIGHEST_SPECTRAL_INDEX=2.000000
LIGHTCURVE_LOWEST_RA=-180.000000
LIGHTCURVE_HIGHEST_RA=180.000000
LIGHTCURVE_LOWEST_DEC=-70.000000
LIGHTCURVE_HIGHEST_DEC=25.000000
LIGHTCURVE_POINTING=0.016667
CUTOUT_ENABLE=yes
CUTOUT_PIXEL_SIZE=0.008333
CUTOUT_UNITS=mJy
LIGHTSERVE_HOST=http://localhost:8001
LIGHTSERVE_BATCH_SIZE=2048
LIGHTSERVE_UPLOAD_INSTRUMENTS=yes
OBSERVATION_START=2025-03-13
OBSERVATION_END=2026-03-13
LIGHTSERVE_UPLOAD_PARQUET=no
LIGHTSERVE_USE_BEARER=no
LIGHTSERVE_BEARER_TOKEN=
LIGHTSERVE_ALLOW_SELF_SIGNED=no
LIGHTSERVE_ENABLE=yes
LIGHTSERVE_NUMBER_OF_WORKERS=1
OBSERVATION_START=2025-05-20
OBSERVATION_END=2026-05-20
OBSERVATION_INTERVAL=24h0m0s
OBSERVATION_JITTER=15m0s
TELESCOPE=LAT
PARQUET_ENABLE=no
PARQUET_BASE_PATH=.
PARQUET_COMPRESS=yes
NUMBER_OF_OBJECTS=100
PRINT_CONFIG=yes
LOG_FILE=
READER_HOST=http://localhost:80/egress
READER_USE_BEARER=no
READER_BEARER_TOKEN=
READER_ALLOW_SELF_SIGNED=yes
READER_SOURCES_TO_READ=2048
READER_READ_FREQUENCY=yes
READER_READ_ALL=yes
READER_READ_SUMMARY=yes
READER_START=2025-01-01
READER_END=2025-01-01
BENCHMARK_SAVE=yes
BENCHMARK_DIRECTRORY=benchmark
```

Plotting benchmark results
--------------------------

`plot_benchmarks.py` treats every directory below the input root that contains
benchmark JSON files as a separate use-case. It creates latency overview,
empirical-CDF, request-order, and upload-trend plots for each use-case, plus
cross-use-case distribution, percentile, wall-clock, and trend comparisons.
It also writes file-level and aggregated CSV summaries. All calculations use
the complete sample set; only dense request-order scatter plots are
downsampled for rendering.

With `uv`, the script's inline metadata installs an appropriate Python and its
plotting dependencies automatically:

```shell
uv run plot_benchmarks.py sample_data --output benchmark_plots
```

For a conventional Python 3.10-or-newer environment, install
`requirements-plotting.txt` and invoke the script with `python` instead.

PNG output is the default. PDF and SVG can be emitted at the same time, and a
named use-case can be used as a latency-ratio baseline:

```shell
uv run plot_benchmarks.py benchmark --formats png pdf svg \
  --baseline postgres-json
```

Use `uv run plot_benchmarks.py --help` for resolution, validation, and large
dataset rendering options.

Uploading Existing Data
-----------------------

Data that has been written to parquet format can be uploaded to the main API
using this tool. The `cmd/reader/main.go` has the tooling to do this:

```
go build cmd/reader/main.go
./main -lightcurve flux_measurements.parquet -source sources.parquet -instruments -cutout cutouts.parquet
```

Flux and cutout files must contain `flags` and `flag_overrides` as unsigned
32-bit integer columns with a value on every row. Use zero for a clear mask.
Each override bit clears the corresponding flag for that row when determining
whether it is flagged.
