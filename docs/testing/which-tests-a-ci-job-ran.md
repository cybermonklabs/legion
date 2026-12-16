# Which tests a CI job ran

Each test leg of `ci.yaml` runs its part through `.github/scripts/ci-leg.sh` (`bazel test --config=ci`, which sets `GO_TEST_WRAP_TESTV=1` so `rules_go` runs Go tests with `-test.v=test2json` and writes JUnit `test.xml` for Go and Bun targets alike), and uploads `bazel-bep-<job>-<leg>`, whose `ordinary/` directory holds the Build Event Protocol file (`bep.json`), `test-results.jsonl`, each target's `testlogs/` (`test.xml`, `test.log`, and undeclared outputs) and `go-test-events/`, as `.github/scripts/leg-evidence.sh` keeps them.
The `targets` job uploads `ci-targets`, whose `selection.json` names each leg's labels and whose `parts/<job>-<leg>.txt` lists them, one a line; a leg reads its part from there and runs nothing else.
`ci-ok` judges every job's result, and the browser legs' rows against the expected rows (`.github/scripts/ci-ok-browser-rows.sh`); `.github/ci-notes/ci-job-targets.md#the-intermediate-job-layout`, "The verdict: ci-ok", says how.
The leg artifact's `test-results.jsonl` records each BEP result's label, run, shard, attempt, status and `execution`: `executed`, `reused-local` (`cachedLocally`) or `reused-remote` (`executionInfo.cachedRemotely`).
The retained `test.log` and `test.xml` of a reused result describe the earlier execution, not work done by this job.
Only Go results executed in this invocation get a test2json `*.jsonl` file of their own: the leg's step "Keep the ordinary run's evidence" (`ci-leg.sh evidence`, which runs `leg-evidence.sh`) writes one under `ordinary/go-test-events/` of `bazel-bep-<job>-<leg>` for each executed result of a `go_test`, or of a wrapper whose inner is a `go_test` (the labels of the leg's `go-tests`), named `bazel-<job>-<leg>-<package>-<target>-<run>-<shard>-<attempt>.jsonl` and listed by its BEP id in `bazel/<job>-<leg>/executed.jsonl` beside it.
A Go target that starts its own servers is such a wrapper (a `service_test`, or a `timed_service_test` where it has a deadline, `bazel/go/defs.bzl`); a `service_test` that runs a shell harness is not one.
Each test's `Elapsed` is its own logged duration, while the package terminal's `Elapsed` is that result's BEP `testAttemptDurationMillis` divided by 1000.
Bazel events have no `Time`: the log is converted after execution, so a timestamp would describe conversion, not the test.
The CPU wrapper does not run on a cache hit, so a reused pass contributes no execution events and no CPU seconds to this run.
Where a Go job also uploads `go-test-events-<job id>` (`envoy-go`'s native CPU record jobs, and any standalone `go test` script), those files hold one JSON object per line, where `<job id>` is the check run id from the jobs API and the job's URL.
A test leg of the graph uploads no such artifact: its Go events are in its `bazel-bep-<job>-<leg>`, which `.github/scripts/go_cpu_record.py coverage --run <run id>` reads, the ordinary and the fresh run alike ([the CPU time of each test binary](the-cpu-time-of-each-test-binary.md)).
Without `-v`, a package that passes prints only its `ok` line, so the job's log names no test and gives no test a time;
`test.log`, `test.xml`, and `*.jsonl` events name each test, its result, and its elapsed seconds.

The same step writes the ordinary run's spec report under `$RUNNER_TEMP/spec-report/`, outside the leg's evidence directory, which the leg uploads as `spec-report--<job>--<leg>` (step "Keep this leg's spec report for Dispatch"), a zip of its two files `tree` and `report.jsonl`.
`tree` is the root tree of the commit the leg checked out; Dispatch records the report's results only where that is the run's commit's own tree, so a pull request whose head does not hold its base, whose run tests GitHub's merge of the two, gets no result until the head is up to date.
It holds the test2json events of every result of those Go tests in the ordinary run's BEP, executed or reused, each result's events whole and in BEP order, converted as above: an executed result's events are its `go-test-events/` file byte for byte.
Dispatch reads it for the program checks of the spec files under `.dispatch/spec` (runner `go`, job one of the three test jobs): a reused pass counts as a run at the commit, because Bazel reuses a test result only where the test's inputs are the same.
So `report.jsonl` is no evidence that a test executed in this job; `go-test-events/` is.
A reused result whose `test.log` is not on the runner is left out and named in the step's log, so its check gets no result.
A reused result's package terminal `Elapsed` is its BEP attempt duration where the BEP gives one, and is absent where it gives none.
Every leg whose evidence step ran has the file, empty where the run left no BEP; the daily fresh run writes none.
After the Go results it holds each go test -json report the BEP names in a result's test outputs, every attempt's, executed or reused, in BEP order, whole: the `formal-models.jsonl` that `tests/models/matrix-leg.sh run` writes to a model leg's test outputs (the models command's report, a package `models:<id>` per model), for the checks whose runner is `models`, and the `forced-order-*.jsonl` that `packages/envoy/scripts/forced-order.sh` writes there (the events of the `go test -race -tags odatrace` it runs itself, which no `go_test` runs); one that is not on the runner, or is not JSON lines of objects, is left out and named in the step's log.

The service step of `.github/scripts/ci-leg.sh` uses the Go `runtime-inputs services` writer to record the job's own container (a container job's image and options; a host leg records none) in the frozen runtime rc file.
The job's services are no input of it: a test that reads one is `external`, so it executes whatever its key holds.
Both the ordinary and fresh test invocation read its explicit `test:ci --test_env` values; applicable runner bytes, declared payload/data/tool edges and public-test execution options remain inputs too.
No hash of `.github/ci-images.yaml`, `.github/ci-tools.yaml` or `.bazelrc` reaches a test: Bazel keys what an option line changes in a test's action, and a pinned tool reaches only the tests that run it (through a declared tool, the runner's tool hash, or a `LEGION_TEST_*` path, which only its readers inherit).
The caller's whole workflow file is not a runtime identity either, so an unrelated comment or job edit changes no otherwise unchanged test key unless that target reads the file as declared data.
Prove consumed runtime values with the executed test spawn's compact log or the actual test's observed environment, not `bazel aquery`: an analysis query does not expose the executed test environment, and `test:ci` lines do not apply to it.
An identity records inputs but does not make an uncovered server, generated payload or host Docker/kernel dependency cacheable; those targets remain `external`, including retained direct callers whose complete runtime coverage is not yet declared.

To read one Bazel leg's logs or one job's `go-test-events` artifact:

```sh
gh run download <run id> -R cybermonklabs/legion -n bazel-bep-<job>-<leg> -D <directory>
gh run download <run id> -R cybermonklabs/legion -n go-test-events-<job id> -D <directory>
jq -c 'select(.Test == "<TestName>" and (.Action == "pass" or .Action == "fail" or .Action == "skip"))' <directory>/*.jsonl
```

A test ran and passed in this job only where its own `pass` event is in the execution-event files: an event with `"Action": "pass"` and that test's `Package` and `Test`.
A passed BEP result marked `reused-local` or `reused-remote` is a reused pass, not a test that ran in this job.
A `run` event with no later `pass`, `fail` or `skip` for that test means the test did not finish (`go test`'s `-timeout`, a panic, or the end of the job can stop it), and it reads as unknown, never as a pass.
A package's own result is the event with its `Package` and no `Test`.
`gotestsum tool slowest --jsonfile <file> --threshold 1s` lists the tests of one file that took more than one second.

Standalone scripts that invoke `go test` directly (`packages/envoy/scripts/database-skips.sh`, `backend-count.sh` and `forced-order.sh`, and `.github/scripts/race_memory.py`) write each run's events to a file of their own under `$RUNNER_TEMP/go-test-events/` when `RUNNER_TEMP` is set, and to a temporary file that they delete when it is not; `forced-order.sh`, which also runs as a Bazel test, writes them to its test outputs instead when it has those and no `RUNNER_TEMP`, where the leg's spec report holds them.
`.github/scripts/ci_workflow_rules.py` (rule 18 of `check-workflow-files.sh`) checks the `go test` lines of any job that runs the results action.
The `gotestsum` and `gotestsum-aarch64` rows of `.github/ci-tools.yaml` pin gotestsum, installed by `.github/actions/install-gotestsum`, which the tool-fallback jobs run (`.github/workflows/ci-job-tool-fallback.yaml` and `ci-job-tool-fallback-arm.yaml`).
On a Linux workstation, download the release tarball from `primary` in the row for your architecture: `gotestsum` for x86_64 or `gotestsum-aarch64` for arm64.
Run `sha256sum` on the entire tarball and compare its output with the row's `digest`.
Only if the digest matches, extract the `gotestsum` member into a directory on your `PATH`.

Anyone can download this repository's artifacts for 90 days, its default retention, and GitHub's log masking does not reach them:
the test logs and events hold every test's output, the `t.Log` lines of a passing test among them.
So a test target or step gives its tests no secret, whether through the workflow's, the job's or the step's `env`, through `$GITHUB_ENV`, or in a file that an earlier step writes.
