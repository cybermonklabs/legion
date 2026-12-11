# Which tests a CI job ran

Each Bazel unit run of `ci.yaml` runs through `.github/actions/bazel-test` (`bazel test --config=ci`, which sets `GO_TEST_WRAP_TESTV=1` so `rules_go` runs Go tests with `-test.v=test2json` and writes JUnit `test.xml` for Go and Bun targets alike), and uploads `bazel-bep-<job>-<unit>-<leg>` holding the Build Event Protocol file (`bep.json`) and each target's `testlogs/` (`test.xml`, `test.log`, and undeclared outputs).
The same artifact's `test-results.jsonl` records each BEP result's label, run, shard, attempt, status and `execution`: `executed`, `reused-local` (`cachedLocally`) or `reused-remote` (`executionInfo.cachedRemotely`).
The retained `test.log` and `test.xml` of a reused result describe the earlier execution, not work done by this job.
Only Go results executed in this invocation become test2json `*.jsonl` files under `$RUNNER_TEMP/go-test-events/`, beside `cpu/` in the CPU record jobs.
Each test's `Elapsed` is its own logged duration, while the package terminal's `Elapsed` is that result's BEP `testAttemptDurationMillis` divided by 1000.
Bazel events have no `Time`: the log is converted after execution, so a timestamp would describe conversion, not the test.
The CPU wrapper does not run on a cache hit, so a reused pass contributes no execution events and no CPU seconds to this run.
Where a Go job also uploads `go-test-events-<job id>` (such as `envoy-go`'s CPU record jobs, and any standalone `go test` script), those files hold one JSON object per line, where `<job id>` is the check run id from the jobs API and the job's URL.
Without `-v`, a package that passes prints only its `ok` line, so the job's log names no test and gives no test a time;
`test.log`, `test.xml`, and `*.jsonl` events name each test, its result, and its elapsed seconds.

`.github/actions/bazel-test` hashes the calling workflow file, which each caller passes as its `job.workflow_file_path` through the required `workflow` input, plus `.github/ci-images.yaml` and `.github/ci-tools.yaml` into `LEGION_TEST_RUNTIME_ID`.
The action refuses a missing or empty workflow file.
`.bazelrc` passes that identity through `--test_env` in the ci configuration, so it is an input of every test action that configuration runs, and a service image or tool pin change invalidates cached results even when its connection address stays the same.
An edit to another workflow does not change this job's runtime identity; an edit to either central pin file changes every caller's identity.
The identity only invalidates results: it does not make the result of a test of a server the job starts eligible for reuse, and `.github/ci-notes/ci-caches.md`, "Test-result inputs and execution evidence", says which tests carry `external` for that reason and when one may become eligible.

To read one Bazel leg's logs or one job's `go-test-events` artifact:

```sh
gh run download <run id> -R cybermonklabs/legion -n bazel-bep-<job>-<unit>-<leg> -D <directory>
gh run download <run id> -R cybermonklabs/legion -n go-test-events-<job id> -D <directory>
jq -c 'select(.Test == "<TestName>" and (.Action == "pass" or .Action == "fail" or .Action == "skip"))' <directory>/*.jsonl
```

A test ran and passed in this job only where its own `pass` event is in the execution-event files: an event with `"Action": "pass"` and that test's `Package` and `Test`.
A passed BEP result marked `reused-local` or `reused-remote` is a reused pass, not a test that ran in this job.
A `run` event with no later `pass`, `fail` or `skip` for that test means the test did not finish (`go test`'s `-timeout`, a panic, or the end of the job can stop it), and it reads as unknown, never as a pass.
A package's own result is the event with its `Package` and no `Test`.
`gotestsum tool slowest --jsonfile <file> --threshold 1s` lists the tests of one file that took more than one second.

Each job that runs its Go test binaries through `.github/scripts/go-cpu-exec.py` ([the CPU rule](the-cpu-time-of-each-test-binary.md#the-cpu-time-of-each-test-binary)) also keeps the wrapper's rows in the artifact's directory `cpu/`, and the spans of `packages/envoy/testdbcost` in `database-cost/`.
A row's `postgres` holds each server's two readings, each with the server's version text (`server_version`) and when the reading started and ended (`read_start`, `read_end`), and is `[]` for a test binary whose environment names no server; `.github/ci-notes/ci-database-cost.md` says how `database_cost.py` reads each form, and that a cut's times there are diagnostic and fail no check.
A recorded test execution's row also carries `postgres_selector`, observing `DISPATCH_TEST_DATABASE_URL_FROM` from the child launch environment before the binary starts without recording any URL, credential or raw unsupported value; rows without that field remain unrecorded rather than `unset`.
A Go test executable that Bazel ran under the wrapper also has `live/<row id>.jsonl` there, the test2json events with each test's `Time`, taken while the binary ran, and its row names the `target`, `unit`, `leg`, `shard`, `run` and `test_xml` of the BEP result it belongs to.
Its Bazel row also keeps `capture_end`, the wall clock after successful live conversion, rounded up to a microsecond, so the reader can bound the terminal event emitted after the binary exits.
An older Bazel row without this bound is missing timeline evidence, while native historical decoding stays unchanged.
The `bazel-<unit>-<leg>-…jsonl` files converted from `test.log` after the run carry no `Time`: they record what ran, its result and its logged durations, and `database_cost.py` never reads them as a timeline or counts them beside the live events.
The other Go-event readers match each live result to its own BEP replay, retaining unmatched replay coverage and outcomes rather than discarding every replay when one live file exists.
They report the missing timeline or ambiguous configuration/run/shard/attempt identity explicitly.
The Go jobs of `envoy-go` (`.github/workflows/ci-job-envoy-go.yaml`) also run the step "Report the CPU time of each test binary" (`.github/actions/go-cpu-report`), which runs under `if: always()` and saves the record's `cpu/runner/stat-end.txt` whether or not the record's start step ran.
So the upload of such a job can find a file even where no go test kept events.
A job with one leg runs the step "Check the job kept go test events", right before the upload and under the upload's own `if:`, which fails a job that kept no `*.jsonl` file, unless complete BEP evidence under the artifact's `bazel/` shows that Bazel reused every Go result of the job and executed none (`.github/scripts/bazel-go-test-events.py#cache_evidence`).
A job whose legs can take no target (a Bazel unit with fewer targets than legs) runs the step "See whether the leg kept go test events" instead and uploads only a leg that kept some, since a leg that Bazel gives no target keeps none.
The `pi-legion` job runs its check and upload only where `.github/scripts/label-texts-kept.sh` finds a batch that `label-texts.sh` marked in `$RUNNER_TEMP/label-texts-batches`, and the script fails the step, naming the batch, where a batch is marked and `$RUNNER_TEMP/go-test-events` is not there, so a label-texts run whose events were lost never reads as green.

Standalone scripts that invoke `go test` directly (`packages/envoy/scripts/database-skips.sh`, `backend-count.sh` and `forced-order.sh`, and `.github/scripts/race_memory.py`) write each run's events to a file of their own under `$RUNNER_TEMP/go-test-events/` when `RUNNER_TEMP` is set, and to a temporary file that they delete when it is not.
`packages/envoy/infra/scripts/quoted-path-control.sh` runs one head-only sample under each TMPDIR forcing (a space, a single quote and a question mark).
When `RUNNER_TEMP` is set, it keeps each sample's events under `quoted-path-control/samples/` with the rest of its record in the artifact's directory `quoted-path-control/`.
Otherwise it keeps the record in a directory it names at the end.
`.github/scripts/go_cpu_record.py` reads only the artifact's top-level `*.jsonl` files, so it does not count these samples as additional job runs.
`bazel/coverage-list.py` walks subdirectories with `rglob("*.jsonl")`, so `--from-run` sees the samples under `quoted-path-control/samples/`.
Do not flatten these records into the top level: the three forcing samples repeat the job's unit tests, which `.github/scripts/go_cpu_record.py` must not count again.
`.github/scripts/ci_workflow_rules.py` (rule 18 of `check-workflow-files.sh`) checks the `go test` lines of any job that runs the results action.
The `gotestsum` and `gotestsum-aarch64` rows of `.github/ci-tools.yaml` pin gotestsum, installed by `.github/actions/install-gotestsum`, which the tool-fallback jobs run (`.github/workflows/ci-job-tool-fallback.yaml` and `ci-job-tool-fallback-arm.yaml`).
On a Linux workstation, download the release tarball from `primary` in the row for your architecture: `gotestsum` for x86_64 or `gotestsum-aarch64` for arm64.
Run `sha256sum` on the entire tarball and compare its output with the row's `digest`.
Only if the digest matches, extract the `gotestsum` member into a directory on your `PATH`.

Anyone can download this repository's artifacts for 90 days, its default retention, and GitHub's log masking does not reach them:
the test logs and events hold every test's output, the `t.Log` lines of a passing test among them.
So a test target or step gives its tests no secret, whether through the workflow's, the job's or the step's `env`, through `$GITHUB_ENV`, or in a file that an earlier step writes.
