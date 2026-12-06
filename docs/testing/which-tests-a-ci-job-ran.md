# Which tests a CI job ran

Each `go test` run of ci.yaml's run keeps go's test2json events, one JSON object per line, in a file of its own, and each job uploads its files as the artifact `go-test-events-<job id>`, where the id is the check run id that the jobs API and the job's URL give.
The job's log names each test and its result, but the events are what a reader can query: they name each test, its result and its `Elapsed` seconds, and each package's own result.

To read one job's events:

```sh
gh run download <run id> -R cybermonklabs/legion -n go-test-events-<job id> -D <directory>
jq -c 'select(.Test == "<TestName>" and (.Action == "pass" or .Action == "fail" or .Action == "skip"))' <directory>/*.jsonl
```

A test passed only where its own `pass` event is in the files: an event with `"Action": "pass"` and that test's `Package` and `Test`.
A `run` event with no later `pass`, `fail` or `skip` for that test means the test did not finish (`go test`'s `-timeout`, a panic, or the end of the job can stop it), and it reads as unknown, never as a pass.
A package's own result is the event with its `Package` and no `Test`.
`gotestsum tool slowest --jsonfile <file> --threshold 1s` lists the tests of one file that took more than one second.

A step runs its go test as `.github/scripts/go-test.sh go test <its arguments>` (`../../.github/scripts/go-test.sh` from a module's directory), and so do the scripts that run go test themselves: `packages/envoy/scripts/database-skips.sh`, `backend-count.sh` and `forced-order.sh`, and `packages/envoy/infra/scripts/race-unit.sh` and `natslive.sh`.
go-test.sh runs the command under gotestsum (gotest.tools/gotestsum) with `--format standard-verbose --jsonfile <file>`, and gotestsum runs `go test -json` with the same packages and flags, writes each event to the file as it reads it, and prints each test's `=== RUN` line and its `--- PASS`, `--- FAIL` or `--- SKIP` line, then a summary (go-test.sh's header says what else it reads and when it fails the step).
The file is `$RUNNER_TEMP/go-test-events/<name>.jsonl`: go-test.sh's own `<job>-<n>.jsonl`, n the next number free there, or the harness pool entry's name, `<entry>.jsonl`, where `.github/scripts/harness-pool.sh` started the go test, or the name a script gives it through `GO_TEST_JSONFILE` (`database-skips-*.jsonl`, `natslive-<package>-*.jsonl`, and so on), so no two go test runs of a job share a file.
gotestsum runs go test once on every event, so the file holds one run of each package, and a test that fails fails its step, in a merge group as on a pull request.
Where a script names the file it reads afterwards, it keeps it in that directory when `RUNNER_TEMP` is set, or in the directory the next paragraph names for a run the tracer does not see, and in a temporary file that it deletes when it is not.
`.github/scripts/ci_filter_coverage.py`'s `reduce_line` and `.github/scripts/go_test_steps.py`'s `GO_WRAPPERS` read a step's `go-test.sh go test <its arguments>` as `go test <its arguments>` for every CI tool that reads a step's go test.
The job's step "Upload the go test events" (`.github/actions/go-test-events-upload`) runs after its last go test step, under `if: always()`, or under `always() &&` the conditions of its go test steps where each of them has one, so a failed, timed-out or cancelled job keeps the events written before it ended.
A job whose go test ran and that kept no file, or whose upload failed, fails at that step, so a run whose record was lost never reads as green.
The Go jobs of `envoy-go` (`.github/workflows/ci-job-envoy-go.yaml`) also keep their CPU record in the artifact's directory `cpu/` ([the next section](the-cpu-time-of-each-test-binary.md#the-cpu-time-of-each-test-binary)), so their upload finds a file in every job that reaches their step "Report the CPU time of each test binary" (`.github/actions/go-cpu-report`), which runs under `if: always()` and saves the record's `cpu/runner/stat-end.txt` whether or not the record's start step ran.
In those jobs the step "Check the job kept go test events", right before the upload and under the upload's own `if:`, is the one that fails a job that kept no `*.jsonl` file.

Three scripts run tests that go-test.sh's tracer does not see, and keep those runs' events in `$RUNNER_TEMP/untraced-test-events/` instead, with the same file names: `packages/envoy/internal/dispatch/pmdoc/gen/differential.sh` (envoy-go-build) and `packages/proof-editor/scripts/parity-fuzz.ts` (envoy-go-checks), which each run a test binary they built themselves, and `packages/envoy/scripts/airlock-mutants.sh` (airlock-lean), which runs each mutant's tests, and the unmutated baseline's, in a copy of the tree, its comparison under go-test.sh with the trace off.
They are kept apart because the go test events' upload step holds that directory to what the tracer saw: its reads-check fails each package that ran tests there with no record of its trace.
Each of those jobs uploads the directory in its step "Upload the untraced test events", under `always()` once the script's step ran, as the artifact `untraced-test-events-<job id>`.
An upload that finds no file fails the job, except the parity fuzz's: the fuzz runs pmdoc's test binary only when its bound changed how a document reads, and a run of it that fails, or whose events it cannot write, fails the fuzz's own check.
So a reader of which tests such a job ran reads both artifacts, which `gh` puts in a directory of each one's name:

```sh
gh run download <run id> -R cybermonklabs/legion -n go-test-events-<job id> -n untraced-test-events-<job id> -D <directory>
jq -c 'select(.Test == "<TestName>" and (.Action == "pass" or .Action == "fail" or .Action == "skip"))' <directory>/*/*.jsonl
```

A new `go test` step of ci.yaml's run keeps its events in the same way: it runs its go test under go-test.sh, and its job has the install step (`.github/actions/install-gotestsum`) before it and the upload step after it.
No check refuses a step that does not; the reviewer of the pull request holds that line.

The `gotestsum` and `gotestsum-aarch64` rows of `.github/ci-tools.yaml` pin gotestsum.
`.github/actions/install-gotestsum` installs it in CI.
On a Linux workstation, download the release tarball from `primary` in the row for your architecture: `gotestsum` for x86_64 or `gotestsum-aarch64` for arm64.
Run `sha256sum` on the entire tarball and compare its output with the row's `digest`.
Only if the digest matches, extract the `gotestsum` member into a directory on your `PATH`.

Anyone can download this repository's artifacts for 90 days, its default retention, and GitHub's log masking does not reach them: the events hold every test's output, the `t.Log` lines of a passing test among them.
So a `go test` step gives its tests no secret, whether through the workflow's, the job's or the step's `env`, through `$GITHUB_ENV`, or in a file that an earlier step writes.
