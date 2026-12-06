# Notes for the envoy-smoke job's steps

[References in passages copied from ci.md: “this file” / “this workflow” → ci.yaml](ci.md#notes-for-the-ci-router-and-its-filters)

The derivations and the history of the `envoy-smoke` job in `.github/workflows/ci.yaml` are recorded here.
Each `# why:` line that points here names the section explaining its job or step.
A value's own arithmetic stays beside the value.

## The envoy-smoke family

go-envoy-smoke holds what ci.yaml's envoy-smoke compiles, and no more: the smoke test
(`go test -tags smoke ./internal/smoke/`) in packages/envoy's own workspace, and envoy-infra's host
live tests (`go test -tags pulumilive ./host/`) and plugin
(`go build ./cmd/pulumi-resource-envoy-infra`) in
the infra module's go.work. Before it the job restored no build cache and compiled all three from
nothing on every run. Over the 99 green merge-group
jobs of 2026-11-26T12:00Z to 2026-11-27T07:30Z the job took 689 s at the median; in 20 of their
logs the live step spent 182 s from its last `go: downloading` line to its first `=== RUN`, and
the smoke step 34 s. That compile is CPU-bound on the job's runner (ubuntu-24.04, 4 CPUs): in the
8 jobs of scratch run 45994580307, each of which built the host test binary from empty caches
after its own work, that build took 180 to 272 s at 340 to 355% CPU and wrote 2,959 MB of build
cache. The three jobs that had restored nothing read 211 to 216 s of that spread; the spread
itself is the runner's, and nothing of the arm the job ran.

Why a family of its own. No other family holds the build of these three packages. go-notices
builds in both workspaces too (ci-caches.yaml's notices job: "that step also builds the envoy and
infra modules' commands"), but what it holds is the release commands' objects, not these. What
decides it is the measurement. go-envoy-test restored in
14 to 22 s and took the smoke step's compile to 1 s, but left the live step's at 174 and 228 s: when
that was measured, before packages/envoy/go.mod took golang.org/x/sys v0.50.0, the infra workspace
chose other versions of the modules the two share (golang.org/x/sys 0.49 there, 0.50 in the root
workspace), and it holds the Pulumi SDKs, which no envoy job builds. go-envoy-infra's
x86_64 entry holds the infra build, and took the live compile to 12 s, but restored in 32 to 56 s:
its 1,114 MB unpack to 1,565 MB of modules and 6,938 MB of build cache, since its fill also builds
the darwin vets and the natslive test binaries (ci-caches.yaml's envoy-infra job), and this job reads
about 3 GB of it. The restore's time is the unpacking: 42 of its 49 s in job 140490649374, the
download 7. Two
restores into one module cache do not both land
(.github/ci-notes/ci.md#a-cache-restore-comes-before-every-step-that-can-write-a-path-it-names).
The job's own entry, built from nothing with its three go commands, is 592 MB: 1,095 MB of modules
and 3,088 MB of build cache.

Measured on CI's runner, ubuntu-24.04, in scratch runs 45994580307 and 45998597537 (branch
probe/envoy-smoke-time, never merged). Each job ran envoy-smoke's own steps with one restore step
or none, and its time below leaves out the probe's own steps:

| restored | jobs | job, s | restore, s | live step, s (compile) | smoke step, s (compile) |
| --- | --- | --- | --- | --- | --- |
| nothing | 6 | 681.5 | - | 324.2 (191.6) | 112.8 (35.5) |
| go-envoy-test | 2 | 681.5 | 18.0 | 333.0 (200.8) | 76.5 (0.9) |
| go-envoy-infra | 6 | 522.7 | 49.3 | 138.2 (12.1) | 90.2 (13.7) |
| the job's own entry | 3 | 479.0 | 24.3 | 132.3 (6.0) | 76.7 (0.8) |

Run 45998597537 ran the first, third and fourth at once: 702.3, 526.3 and 479.0 s. Before the go
steps, `go list -deps -test -f '{{.Stale}}'` read 480 of the smoke test's 482 packages, 1,004 of
the live test's 1,005 and 947 of the plugin's 948 stale with nothing restored, and 1 of each on the
job's own entry. The tests themselves took the same time in every row (the live package 126 to
132 s, the smoke package 76 to 78 s), and all 17 jobs passed the same 8 smoke and 58 live tests
and subtests, none failed or skipped: the entry removes compile, not test. What the job has left
is mostly waits: once compiled, the live package ran at 19 to 25% of the VM's CPU.

The fill is go-envoy-test's: it restores the newest entry, marks it unused, builds and starts the
two test binaries as the job's go test does (`-run '^$'`, so no image or Docker is needed) and
builds the plugin, deletes what those builds did not use and the module zips, and saves under the
readers' key and the commit; refill-superseded deletes the entry it replaced. It runs on
ubuntu-24.04 alone, envoy-smoke's runner. Its key holds no module-file hash, as go-envoy-test's
holds none: the fill runs on every push, and Go's build cache is content-addressed. The scratch
fill built the two test binaries with `go test -c`, which leaves out the compile of each test main
([the section below](ci-caches.md#why-the-go-envoy-test-fill-starts-each-test-binary)): the one stale package of each test on that entry was its test main
(`internal/smoke.test` and `host.test`, `build ID mismatch`, read again with `go list -f
'{{.StaleReason}}'` on a cache built the same way), and the fill's `-run '^$'` start compiles it
too. The plugin's one stale package is the command itself, which no build installs. The entry holds no test result for a job to report as cached:
the fill's `-count=1` records none, and no run of ci.yaml saves a cache.

## envoy_smoke: Every file packages/envoy/docker/Dockerfile builds from

Every file packages/envoy/docker/Dockerfile builds from, so envoy-smoke runs whenever
the image it smokes changes, every file the held-port image built on top of it reads
(packages/envoy/infra/host/heldportwrapper/Dockerfile and its .dockerignore), and what
the job's tests compile: TestSmoke in packages/envoy's own workspace, and envoy-infra's
host live tests and plugin in the infra one.
.github/scripts/check-image-trigger-paths.sh fails the build when this list misses a
file the image build reads; it reads this filter only as a flat list, so the one
anchor it names is ci_router, which stands for a single glob and leaves the list
flat. check-ci-filters.sh holds it to the rest: the job's go commands and its other
steps' reads.

## envoy_smoke: The job's steps, which build the image and smoke it

The job's steps, which build the image and smoke it: check-image-trigger-paths.sh
counts the workflow file holding a build step among the image's inputs, so a
change to it must start the build.

## envoy_smoke: The Envoy module, which the image's Go stage copies whole

The Envoy module, which the image's Go stage copies whole, and the envoy-infra
module under it, which the held-port image's build copies whole with it
(packages/envoy/infra/host/heldportwrapper/Dockerfile and its .dockerignore) and
envoy-infra's host live tests and plugin build compile in packages/envoy/infra's own
workspace. The envoy_smoke filter's two hand-written `!` patterns, `'!packages/envoy/deploy/**'` and `'!packages/envoy/.changes/**'`, leave out deploy and the changelog fragments,
which neither .dockerignore lets in; the generated block leaves out the test files
(internal/integration holds nothing else).

## Why the container smoke test is a job of its own

The container smoke test, the envoy-infra plugin's live tests, and the image both run. Its own
job, gated on envoy_smoke: the image is built from the Dispatch SPA and the Bun workspace as
well as the Go sources, so a Dispatch-only change changes the image and must smoke it, without
running envoy-go's whole Go suite. When the smoke lived in envoy-go, PR #1562 (packages/dispatch
only) skipped envoy-go and never smoked the image it changed (run 36494702052).
.github/scripts/check-image-trigger-paths.sh fails the build when envoy_smoke misses a file the
build reads.

