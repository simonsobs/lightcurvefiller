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

`NUMBER_OF_OBJECTS` sets the number of catalog sources observed throughout
the campaign. `NUMBER_OF_CANDIDATES` adds that many new pre-crossmatch sources
per observing interval (default 0). Each gets a fresh UUID shared by its
fluxes and cutouts across all modules and bands in that interval. Their
photometry has `assignment=1` (pending). Catalog photometry uses 0 (forced).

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
LIGHTSERVE_SOAUTH_TOKEN_TAG=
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
NUMBER_OF_CANDIDATES=0
PRINT_CONFIG=yes
LOG_FILE=
READER_HOST=http://localhost:80/egress
READER_USE_BEARER=no
READER_BEARER_TOKEN=
READER_SOAUTH_TOKEN_TAG=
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

SOAuth
------

Set `READER_SOAUTH_TOKEN_TAG` to a cached SOAuth tag with `lcs:read` access to
LightServe. Set `LIGHTSERVE_SOAUTH_TOKEN_TAG` to a tag with `lcs:create`
access to LightGest.

```sh
export READER_SOAUTH_TOKEN_TAG=lightserve-read
export LIGHTSERVE_SOAUTH_TOKEN_TAG=lightgest-write
```

The tag selects `~/.config/soauth/<token_tag>`, the cache used by Python's
`soauth.toolkit.client.SOAuth`. An access token with less than five minutes
remaining is refreshed through the SOAuth identity server. The refreshed
access and refresh tokens are saved to the same file. Set
`SOAUTH_IDENTITY_SERVER` to the base URL of a custom identity server.

For a new tag, initialize the cache once with Python using the SOAuth API key
for that tag. Run this under the same account as LightCurveFiller.

```python
import os
from getpass import getpass

from soauth.toolkit.client import SOAuth

auth = SOAuth(
    "lightserve-read",
    api_key=getpass("SOAuth API key: "),
    identity_server=os.getenv("SOAUTH_IDENTITY_SERVER") or None,
)
_ = auth.sync_get_token()
```

Initialize the write tag with its API key in the same way. LightCurveFiller
and Python can reuse the same tag when each client exits before the next one
starts. Python keeps tokens in memory, so use separate tags and API keys for
overlapping processes.

If LightCurveFiller refreshes credentials but cannot replace the cache file,
the error gives the path to a private recovery file. Fix the filesystem issue
and move that file to the tag's cache path before using the tag again.

An endpoint's SOAuth tag takes precedence over its static bearer settings.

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

Flux and cutout files store `flags` and `flag_overrides` as unsigned
32-bit integer columns. Use zero for a clear mask.
Each override bit clears the corresponding flag for that row when determining
whether it is flagged.

For pending detections, supply a lightcurve file containing `assignment=1`,
the source and measurement UUIDs, sky position in degrees and observation
time. SOTRPLib's optional noise detections use `assignment=3`. A matching
cutout uses the same identifiers and assignment. Files without an assignment
column default to forced photometry.

The optional `-source` file supplies the same columns for every source.
`ra` and `dec` give its position and can be null for moving objects.
Each measurement carries its observed position. The required `source_id` is
the UUID shared by LightcurveDB, SOCat, flux measurements and cutouts. Use
`extra` for source metadata such as flags, reference names and cross-matches.
A reviewed source can also carry its observation span,
status, version, reviewer, decision time and `review_metadata`.
The reader rejects source files with separate `candidate_ra`, `candidate_dec`
or `candidate_extra` columns.

For sources missing from that file,
the reader takes the source UUID and position from its earliest measurement
in the map. The reader sends all sources to `PUT /sources/batch` before
uploading observations and reuses existing UUIDs across maps. Assignment
and observation time travel with the observations. In a standalone source
import, an existing UUID must match the entire stored record. Map measurements
can reuse existing catalog UUIDs. If the map also supplies a review, the catalog
data and review must match the stored record. A difference stops the upload with
a conflict.

When a lightcurve file includes map provenance, the reader preserves `map_id`,
`map_type`, `mapcat_catalog`, and `photometry_product`. Cutouts share the flux
measurement UUID. With `-instruments`, the reader registers each distinct
module and frequency from the observations under the telescope named by
`-telescope` (default `ACT`). Use `-resume` with the same Parquet files after
an interrupted upload. The server reuses existing measurement and cutout IDs.

The simulator's `LIGHTSERVE_UPLOAD_PARQUET=yes` mode requires
`PARQUET_ENABLE=yes`. It sends fluxes as Parquet, then sends enabled cutouts
through the observation batch endpoint.

Moving Catalogs Between Hosts
-----------------------------

The same reader binary can download SOCat from LightServe and register local
depth-one map records with LightGest.

```shell
go build -o lightcurvefiller-reader ./cmd/reader
./lightcurvefiller-reader -download-socat ./socat.sqlite
./lightcurvefiller-reader -map-manifest ./depth-one-maps.json -map-coverage ./sky-coverage.json
```

Configure the LightServe URL with `READER_HOST` and the LightGest URL with
`LIGHTSERVE_HOST`. For static tokens, set `READER_USE_BEARER=yes` with
`READER_BEARER_TOKEN` and `LIGHTSERVE_USE_BEARER=yes` with
`LIGHTSERVE_BEARER_TOKEN`. The reader also uses the LightServe credentials to
check conflicting source uploads. Set `READER_ALLOW_SELF_SIGNED=no` to verify
the LightServe TLS certificate with your system trust store. [SOAuth setup](#soauth)

The manifest is a JSON array of LightcurveDB `DepthOneMap` records with
explicit `map_id` values and RFC 3339 observation times. When a UUID already
exists, LightServe confirms its name, tube slot, frequency, and observation
interval before the reader reuses it. Existing paths on the server are
preserved.

The optional `-map-coverage` file is a JSON array of `SkyCoverage` records with
`map_id`, `x` (0–35), and `y` (0–17). The reader registers maps first, then adds
their tiles for position-based lookup. It verifies existing tiles by their full
key when rerunning the upload.
