# Notes for the envoy-go-race-docs job's steps

The derivations and the history of `.github/workflows/ci-job-envoy-go-race-docs.yaml`, which points
into this file. Each `# why:` line of that workflow names the section below that holds the
derivation or the record its job or step rests on. A value's own arithmetic stays beside the value.

## Why the document service's tests run in three legs

`internal/dispatch/docs` is one package, and it is this lane's whole step: 1,430.0 s in the
throwaway run [45669988563](https://github.com/cybermonklabs/legion/actions/runs/45669988563)
(branch ci/envoy-race-split-measure, deleted after it), job 139402324250, on `ubuntu-24.04-arm`
with this job's Postgres service, its memory sampler, its cleanup detector and its command, with
`/proc/stat` every 5 s:

- **The step is not CPU-bound**: the four vCPUs were 52.8% busy, the 5-second intervals a median
  of 50.9% and a 90th percentile of 91.1%, 35 of 285 above 90%. `MemAvailable` never fell below
  8.97 GiB, and the sampler's own peak reading was 5,264,676 kB of the 8,388,608 kB limit.
- **The 1,121 tests' own times sum to 3,831 s** over that 1,430 s, so about 2.7 running at once:
  more slots means more runners.
- **The two longest tests are 491.6 s and 321.8 s**
  (`TestAMarginWriteMatchesTheWholeDocumentWrite` and
  `TestACaptureNeverReusesARenderingTheForkHasMovedPast`), so no split takes this lane below about
  500 s until those two are shorter.

Three legs, from the measured times: each models 444 s, and the longest test's 491.6 s is the
floor of the leg that holds it. A fourth leg would move nothing.

The native groups are `.github/go-legs/packages/envoy/internal/dispatch/docs.yaml`.
Each admitted leg asks `.github/scripts/go_legs.py` for its group's test arguments.
Prepared `test_groups.bzl` and Bazel targets remain available, but do not select or execute this job.

Each leg pipes those arguments through `xargs -r` to `.github/scripts/race_memory.py go test -json -race -count=1 -timeout 60m`.
`set -o pipefail` preserves a failed listing, `GODEBUG=checkfinalizers=1` enables the cleanup detector,
and `RACE_MEM_LIMIT_KB=8388608` gives the sampler its 8 GiB bound.
The native JSON events are uploaded even on failure.
The caller, `.github/workflows/ci.yaml#envoy-go-race-docs`, runs on every route that starts every job and on a dispatch that names it, with no graph-reach prerequisite.
Leg 3 is the file's job `envoy-go-race-docs-leg-3`, which every admitted call runs; legs 1 and 2 are its job `envoy-go-race-docs-legs`, whose `if:` reads the event alone and leaves out a pull request, so a pull request runs leg 3 and every other admitted run all three.

## How the native test groups are validated

`.github/scripts/go_legs.py` validates the module's [package assignments](ci-job-envoy-go.md#how-the-native-package-assignments-are-validated) before selecting a document-service group.
The group file must name exactly the native job's legs.
Each group runs the package alone, with an anchored `-run=^(<name>|...)$` pattern that includes each selected top-level test's subtests.
The helper lists the current package's tests with `go test -list . -race`, using the run's own build flags, and includes tests, fuzz tests and examples, but not benchmarks.

A test no group names is a warning, not an error.
Every leg uses the name's CRC32 modulo the group count as an index into the sorted group keys.
That group's leg runs it, so a newly added test still runs once without an assignment edit.
A listed name the package no longer declares is also a warning and is left out of the pattern.
Remove or rename that entry in the same change as the test.
Use `.github/scripts/go_legs_groups.py` with measurements from the legs' runner to rebalance the groups.

Duplicate membership, a group with no current test after automatic assignment, a pattern above the helper's 100,000-character limit, or a mismatch between the manifest's groups and the group file is an error.
The helper prints no test arguments on an error.
The caller's `pipefail` and `xargs -r` then fail the leg without running a partial group or passing an empty test run.

## What the race step leaves out

The race step's `-skip` takes the tests of `skip_counted`, which `go_legs.py --counted` prints from the `counted.bzl` of each package the leg runs: `TestBlockPathVisitsInProportionToItsPath`, of `internal/dispatch/docs`.
That test counts BlockPath's visits in a second build of the package's tests with coverage counters, and CI builds that binary only in a Bazel action (`docs_counted_test_binary`, `bazel/go/cover_test_binary.bzl`), never with the host go when a test runs.
The plain Bazel part `docs_counted_test` runs it from that binary, so a run here would compile the binary again with the host go; the part's `-test.run` loads the same `COUNTED`, and rule 5 of `.github/scripts/go_name_lists.py` holds the part to exactly that list.
The group file lists it in group 2, where the name's CRC32 already placed it, so the helper warns of no unlisted test.
In a GitHub Actions job a plain `go test` of it fails rather than builds (`countedtest.Declared`), so a counted test the list lacks fails here by name.

## Why this package keeps the race and cleanup detectors

A read that walks a live document without its lock races the room's peers, which an ordinary build cannot show.
The retained native run therefore uses `-race` and `GODEBUG=checkfinalizers=1` in one process.
The cleanup detector catches a closure or argument that reaches the object the cleanup belongs to and keeps it alive.
The package's TestMain also fails if services remain alive.
Tests the race build cannot run, or runs at a reduced size, remain separate plain Bazel targets under the cleanup detector.
Go test-name-list validation holds those declarations to the source.
