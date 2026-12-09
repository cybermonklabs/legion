# Which tests a CI job ran

Each shard, browser and lint job of `ci.yaml` runs `bazel-shards run` over its entry of the shard plan: one `bazel test --config=ci` or `bazel build --config=ci` for each configuration group of the entry (`.github/ci-notes/ci.md#the-shard-browser-and-lint-jobs-run-the-plans-entries`).
`.bazelrc`'s ci configuration sets `GO_TEST_WRAP_TESTV=1`, so `rules_go` runs each Go test with `-test.v=test2json` and writes the target's JUnit `test.xml`.
After each command the job collects the invocation with `bep.Bundle`, and at its end it uploads the artifact `bazel-results-<job>-<attempt>` (`tools/bazelci/bep/artifact.go` gives the layout).
`<job>` is `changes`, `browser-report`, or the matrix job and its entry, as in `shard-arm64-1`, `browser-alone` and `lint-lint`; `<attempt>` is the run's attempt, and a re-run of failed jobs uploads theirs under the next attempt's number.
The artifact holds one directory for each invocation, named for its configuration group and command ordinal, as in `arm64-pg-stat-0000`, and one for each `bazel run` of the job's own: `plan-0000` in `changes`, `driver-0000` in a shard, browser or lint job, and `report-0000` and `skips-0000` in `browser-report`.
Each invocation directory holds:

- `manifest.json`: where the invocation ran (repository, head, run, attempt, job and invocation), and for each `TestResult` of the build events the target's label, run, shard and attempt, with the path from the invocation directory of each report the result names (`test.log`, `test.xml` and each file under `test.outputs/`);

- `bep.json` and `execution-log.binpb.zst`, the Build Event Protocol file and the compact execution log as Bazel wrote them;

- `testlogs/d000001/`, `testlogs/d000002/` and on: a copy of each testlogs directory that holds a report the results name.

The job's log prints a test's log only where the test failed (`--test_output=errors`), so it names no test that passed and gives no test a time;
a Go target's `test.log` and `test.xml`, and the events made from its `test.log`, name each test, its result and its elapsed seconds.

A target whose inputs an earlier run passed is served from the remote cache, and its `test.log` is then the log of the run that wrote the cache entry, not a run of this job.
`bazel-cache ran` prints one state per target, configuration and invocation UUID, in the form `<label> <state> configuration=<id> invocation=<uuid>`, and for a test target one more line for each `TestResult`, with its own state and its `run=`, `shard=` and `attempt=` before `invocation=`.
The states are `failed`, `ran`, `partial` (some of a test target's results executed and others did not), `served` (remote service), `disk`, `local`, `action-free` and `missing`.
Only native result and output references associate execution with a configured target; no spawn is not proof of cache service.
With `--compare`, every result of every listed configured target needs observed execution, with a successful completion; a local result hit, or one executed shard beside a cached one, cannot satisfy the changed-target list.
To list one job's targets with what happened to each, and the `test.log` of each run, shard and attempt of a target, from the repository root:

```sh
gh run download <run id> -R cybermonklabs/legion -n bazel-results-<job>-<attempt> -D <directory>
go run ./tools/bazelci/cmd/bazel-cache ran <directory>
jq -r '.results[] | .result as $r | .reports[] | select(.reference.name == "test.log") | [$r.label, $r.run, $r.shard, $r.attempt, .path] | @tsv' <directory>/<invocation>/manifest.json
```

A Go target's `test.log` becomes `go test -json` events with `go tool test2json -p <import path>`, as `bazel-shards report-skips` makes them (`tools/bazelci/cmd/bazel-shards/report.go`).
The import path is the module path of the package's `go.mod` and the package's directory under it: `github.com/sjawhar/envoy/internal/bus` for `//packages/envoy/internal/bus:bus_test`.
Where a target retried, the result with the highest attempt of its run and shard is the one that counts.

```sh
go tool test2json -p <import path> < <directory>/<invocation>/<path of the test.log> > <events file>
jq -c 'select(.Test == "<TestName>" and (.Action == "pass" or .Action == "fail" or .Action == "skip"))' <events file>
```

A test ran and passed in this job only where its own `pass` event is in the events of a result `bazel-cache ran` reports as `ran`: an event with `"Action": "pass"` and that test's `Package` and `Test`.
A pass in the `test.log` of a result it reports as `served`, `disk` or `local` is a reused pass, the log of the run that wrote the cache entry, not a test that ran in this job.
A `run` event with no later `pass`, `fail` or `skip` for that test means the test did not finish (a timeout, a panic, or the end of the job can stop it), and it reads as unknown, never as a pass.
A package's own result is the event with its `Package` and no `Test`.

The scripts that run `go test -json` themselves (`packages/envoy/scripts/database-skips.sh`, `backend-count.sh` and `forced-order.sh`, and `.github/scripts/race_memory.py`) write each run's events to a file of their own under `$RUNNER_TEMP/go-test-events/` when `RUNNER_TEMP` is set, and to a temporary file that they delete when it is not.
A Bazel test gets no `RUNNER_TEMP` from the job, since neither `.bazelrc` nor a configuration of `.github/ci/configurations.json` passes it, so in a `ci.yaml` job those files are temporary, and the target's `test.log` keeps what the script printed.
`packages/envoy/infra/scripts/quoted-path-control.sh` runs one head-only sample under each TMPDIR forcing (a space, a single quote and a question mark).
Its target, `//packages/envoy/infra/scripts:quoted_path_control_test`, sets `RUNNER_TEMP` to the target's undeclared outputs, so the script keeps its record, each sample's events under `samples/`, in `go-test-events/quoted-path-control/` there, which the invocation directory holds among the target's `test.outputs/` reports.
Run alone, it keeps the record in a directory it names at the end.
The samples repeat the module's named unit tests under the forcings: they are the proof's record, not further runs of the job's tests.
`.github/scripts/ci_workflow_rules.py` (rule 18 of `check-workflow-files.sh`) checks the `go test` lines of any job that runs the results action, `.github/actions/dispatch-results`.

Anyone can download this repository's artifacts for 90 days, the results artifact's retention, and GitHub's log masking does not reach them:
the test logs hold every test's output, the `t.Log` lines of a passing test among them.
So a test target or step gives its tests no secret, whether through the workflow's, the job's or the step's `env`, through `$GITHUB_ENV`, or in a file that an earlier step writes.
