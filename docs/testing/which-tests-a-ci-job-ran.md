# Which tests a CI job ran

Each Bazel unit run of `ci.yaml` runs through `.github/actions/bazel-test` (`bazel test --config=ci`, which sets `GO_TEST_WRAP_TESTV=1` so `rules_go` runs Go tests with `-test.v=test2json` and writes JUnit `test.xml` for Go and Bun targets alike), and uploads `bazel-bep-<job>-<unit>-<leg>` holding the Build Event Protocol file (`bep.json`) and each target's `testlogs/` (`test.xml`, `test.log`, and undeclared outputs).
The same artifact's `test-results.jsonl` records each BEP result's label, run, shard, attempt, status and `execution`: `executed`, `reused-local` (`cachedLocally`) or `reused-remote` (`executionInfo.cachedRemotely`).
The retained `test.log` and `test.xml` of a reused result describe the earlier execution, not work done by this job.
Only Go results executed in this invocation become test2json `*.jsonl` files under `$RUNNER_TEMP/go-test-events/`, beside `cpu/` in the CPU record jobs.
Each test's `Elapsed` is its own logged duration, while the package terminal's `Elapsed` is that result's BEP `testAttemptDurationMillis` divided by 1000.
Bazel events have no `Time`: the log is converted after execution, so a timestamp would describe conversion, not the test.
The CPU wrapper does not run on a cache hit, so a reused pass contributes no execution events and no CPU seconds to this run.
Where a Go job also uploads `go-test-events-<job id>` (such as `envoy-go`'s CPU record jobs, `envoy-infra-go`, `envoy-infra-build`, `dispatch-memory`, `dispatch-memory-cistore`, and any standalone `go test` script), those files hold one JSON object per line, where `<job id>` is the check run id from the jobs API and the job's URL.

Before Bazel starts, a test leg keeps its selected labels as `go-test-events/bazel/<job>-<unit>-<leg>/targets.txt` and appends one line to `go-test-events/bazel/invocations.jsonl`: the directory's `name`, `job`, `unit`, `leg`, `legs`, `command`, `workflow` (the caller's workflow file), `runtime_id` (`LEGION_TEST_RUNTIME_ID`), `flags` and `startup_flags` (each the list of words Bazel gets), `run_id` and `run_attempt`.
That line is the record that the invocation was expected, even where Bazel writes no complete BEP file.
After Bazel, the leg's directory holds the BEP file as `bep.json`, and `executed.jsonl` holds one `{id, events}` line for each executed Go result: its whole BEP result id, configuration included, and the name of its events file, `bazel-<unit>-<leg>-<package with / as ->-<name>-<run>-<shard>-<attempt>.jsonl`.
That name holds no configuration and spells `/` as `-`, so a result whose name another result already wrote is not converted, rather than written over it.
Nor is a result whose duration is missing or is not a whole non-negative `testAttemptDurationMillis` (or, where that is absent, a proto3 `testAttemptDuration`); the step names each result it does not convert and fails.
A second test step of the same job, unit and leg runs nothing and fails, since it would write over the first one's evidence.
In `envoy-infra-go`, `envoy-infra-build`, `dispatch-memory` and `dispatch-memory-cistore`, the step right before the upload, `.github/actions/go-test-events-check`, runs `.github/scripts/go-test-events-check.sh` over the directory, which holds the ledger.
It refuses, naming the invocation and the result, a missing or cut BEP file, a selected target the BEP does not configure, a missing result of a configured `go_test` target, an invalid duration, a missing, duplicate, misnamed or colliding mapping, a reused result with a mapping, a mapped events file that is missing, keeps `Time`, has no package `pass` or `fail`, or whose package `Elapsed` is not that result's BEP duration, and a BEP whose command, options, run or runtime identity is not the line's.
A failed complete result is evidence, as a passed one is.
An invocation that selected no `go_test` target, or whose Go results were all reused, passes with no events file and claims no execution: its ledger and BEP file are the provenance the upload publishes.
The script prints a `result` line for each Go result, with seconds only where the result's events are complete and bound to its BEP duration, and an `invocation` line for each invocation; its header lists the columns and every refusal.
A directory with no ledger, a native caller's, keeps the existing check: the job fails when it holds no `*.jsonl` file.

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
