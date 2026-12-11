# Notes for the envoy-go-build job's steps

Derivations of `.github/workflows/ci-job-envoy-go-build.yaml`.
The citations that point here name the sections below.
The harness pool itself, its wait and its record, is .github/ci-notes/ci.md#the-harness-pool.

## One build for the paired Dispatch checks

Before either check runs, setup-go installs the release that `packages/envoy/go.mod` names with its cache disabled.
The job then restores `go-envoy` into `~/go/pkg/mod` and `~/.cache/go-build`, before any build can write those paths.
`.github/scripts/build-envoy-command.sh` builds `./cmd/architecture-check ./cmd/spec-check` in one ordinary `go build -buildvcs=false -o <directory>/` invocation, using those restored stores.
Go reuses valid cached inputs and compiles shared dependencies once on a miss.
The binaries are under `$RUNNER_TEMP/dispatch-checks/bin`.
The job restores `go-envoy` only once and saves no entry.
The helper uses the same environment isolation as the standalone actions: `GOWORK=off`, `GOTOOLCHAIN=local`, empty `GOFLAGS`, `GOENV=off`, unset `GOOS` and `GOARCH`, and explicit `GOMODCACHE` and `GOCACHE`.

The `envoy` job of `.github/workflows/ci-caches.yaml` fills `go-envoy` on main, with the module-mode checker inputs that its workspace build of the listener and natsd does not warm (.github/ci-notes/ci-caches.md#what-the-go-envoy-fill-builds-and-why-it-runs-no-vet).
Go checks its own input hashes on every build; a cache miss still runs the same paired build.
No workflow step reuses a check's verdict.

The workflow passes each composite action its own executable through `binary`.
The early setup-go registers the `go` problem matcher, which each action removes before it prints its check's lines; the later setup-go registers it again for the job's other steps.

The standalone actions that other repositories call without `binary` keep their own stores and cache families; ci-caches.yaml fills neither.

## Which steps run in the pool, and in what order

The job's tests, its service and helper builds and its darwin vet are the targets of its three Bazel units (`envoy-go-build`, `services` and `vet-darwin`).
The foreground test and build steps share one Bazel server and run one after another.
Four native commands run in the harness pool beside that chain: the pack of the release's listener archives, the format check, the pmdoc differential and the migration lint.
Packing and formatting run once, only in the pool; the OpenAPI check and spec-file guard still have both native steps and Bazel targets, [below](#the-bazel-targets-of-two-native-steps).
A native pool entry whose script is more than one command runs an exported shell function, `pooled_<entry>`, through `bash -e -c` (.github/ci-notes/ci.md#the-harness-pool says why).
The pack and the format check are queued after the remaining go-envoy-darwin-vet and go-envoy-linux-vet cache steps, longest first.
The pack builds `./cmd/listener` for each release architecture with the host go, which reads the go-envoy entry restored before the paired checks.
No pooled command may write a path a later restore extracts into.
The operating-limits link gate, `.github/scripts/check-operating-limits-linked.sh`, runs next as a plain step.
It compares the tracked operating-limit declarations with the packages envoy-dispatch imports, as the host go lists them.
The plain step that runs `.github/scripts/edited-migrations-base.sh` and writes its `base` output follows it.
That step is the job's one fetch with a depth, and a pooled command cannot write `GITHUB_OUTPUT`.
The link gate, a plain step, finishes before the Bazel steps start, so its refusal stops them.
The pmdoc differential (`--minutes 3`) and the migration lint (`--minutes 3`), which take the same `base` output, are queued right after the base step.
The README guard is not this job's: it runs in the file's second job, `readme-guard`, on a runner of its own (.github/ci-notes/ci.md#why-a-job-of-its-own-guards-the-dispatch-server-readme).
Right after "Set up Bazel", the darwin vet's `.github/actions/bazel-test` step queues its reached targets with `mode: start`, before the foreground test/build chain starts.
It keeps its unit's selection condition, flags and GOCACHE, and queues the same Bazel command a synchronous run would run.
The vet's Bazel uses `--batch` and an output base of its own (`$RUNNER_TEMP/bazel-vet-darwin`), so it neither waits on the foreground server's output-base lock nor leaves a server behind.
Its JVM heap is capped at 1 GiB on the 16 GiB runner.
The vet shares the pool's unchanged processor-count slot limit with the four native commands, and has no pool `--minutes` bound: its Bazel test timeout and the job's 15-minute ceiling bound it.
The OpenAPI check, spec-check guard and edited-migrations check stay in the foreground Bazel chain, sharing its server.
The setup, cache-restore and base steps stay plain steps too: each pooled command takes the PATH and caches left before it.
After that chain, "Wait for the script harnesses and judge them" judges the four native commands and the started vet.
A `mode: collect` step for the vet follows the wait and the cancelled-job report, under `always() && steps.vet-darwin-start.outcome == 'success'`: a start that succeeded is collected after a later failure or cancellation, and a vet never started is not.
Collection runs no Bazel command; it keeps that execution's evidence and uploads the same `bazel-bep-<job>-<unit>-<leg>` artifact, then fails unless the pool entry exited 0.
Before reading the BEP file, collection writes schema-1 `bazel-leg` provenance with the job, unit, leg, actual pull-request head (otherwise `github.sha`), run and attempt, even when execution failed or was cancelled before producing a BEP file.
Each evidence pass and the pool-entry judgement run despite an earlier failure, retaining the first error.
On cancellation the wait names a still-running vet unfinished, and its collect step fails it unfinished while keeping partial evidence, a partial BEP file included.
The runner cleans up leftover processes at the job's end.
The wait and collection come before the `legion-envoy-binaries-pr` upload, since the pack writes those archives in the pool.
They also precede the harness case-times upload and ci-ok report.

## The Bazel targets of two native steps

Two of the job's native steps also have a Bazel target each, which the `envoy-go-build` unit runs beside its tests:

- `//packages/envoy/cmd/dispatch:openapi_check` is "Check the OpenAPI document is generated from the route table": the dispatch binary's `openapi --check`, run over the committed entries of both documents.
- `//packages/envoy/cmd/spec-check:guard_repository` is "Check that no CI file of this repository compares the spec files": `spec-check guard --root` over a copy of `.github/workflows`, `.github/actions`, `.github/scripts` and `scripts`.

Both run sandboxed in a copy of their runfiles (`//bazel/sh:harness.sh`), so a run whose inputs did not change reuses their result.
The steps stay until the job's checks run as Bazel targets alone.
