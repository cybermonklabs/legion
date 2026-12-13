# Which tests a CI job ran

Each Bazel unit run of `ci.yaml` runs through `.github/actions/bazel-test` (`bazel test --config=ci`, which sets `GO_TEST_WRAP_TESTV=1` so `rules_go` runs Go tests with `-test.v=test2json` and writes JUnit `test.xml` for Go and Bun targets alike), and uploads `bazel-bep-<job>-<unit>-<leg>` holding the Build Event Protocol file (`bep.json`) and each target's `testlogs/` (`test.xml`, `test.log`, and undeclared outputs).
The producer uploads `configured-plan`: `configured-plan.json` plus each group's immutable label file and digest.
The work artifact also keeps `targets.txt`, `invocation.json` (head, run, attempt, entry and configuration) and the existing native verdict reader's `verdict.json`.
The `head` of `configured-plan.json` and of `invocation.json` is `GITHUB_SHA`, which on a pull-request run is GitHub's test merge of the pull request's head into its base, not the head.
Stable proofs compare the requested groups with their own terminal native evidence, never with whichever artifacts happened to finish.
Missing groups, labels, terminal results or run/head identity refuse the proof; reused passes remain distinct from execution in this job.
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

The writer-hold proofs run in the single `envoy-infra-hold` reusable-workflow call.
Its literal matrix has five writer-hold legs, a `runtime-exclusion` leg and a `forced-order` leg, each on its own runner and Postgres service under the same 32-minute limit.
The configured planner divides the full sorted writer-hold target population into contiguous shares before graph reach; a coordinate with no planned work sets up no Go, cache, service read-back or Bazel and runs no proof step.
Runtime exclusion uses unit leg 1 on its separate runner.
Forced order runs only when writer-hold is planned and keeps all three concurrent server profiles and their receipts.
Each matrix leg counts as a physical job; this route makes no claim about an aggregate job-count bound or measured timing.

`.github/scripts/writer_hold_proofs.py` reads `writer-hold`, `runtime-exclusion` or `streams-operator-made` with `--head <40hex>` and optional `--run <id>` and `--evidence <new-directory>`.
Retained evidence contains `run.json`, the latest jobs API array in `jobs.json`, `artifacts.json`, `merge-commit.json` (GitHub's record of the run's test merge commit), `configured-plan/`, every selected unit-leg's `bazel-bep-envoy-infra-hold-<unit>-<leg>/` and the forced-order producer's `go-test-events-<check-run-id>/` where required.
The reader resolves each selected entry's matrix coordinate to its own successful producer, requires the artifact creation and native Bazel execution inside that producer's interval and matches its invocation attempt exactly.
It binds the configured plan and each leg's `invocation.json` to the run's test merge commit once it proves that commit: online mode keeps GitHub's record of the commit (`repos/<repo>/commits/<sha>`) in `merge-commit.json`, and that record must name the plan's `head` with exactly two parents, the plan's `ci_base_sha` and then the run's `head_sha`.
The run, its jobs, its artifacts and the forced-order manifest, whose step records the pull request's head, bind to the run's `head_sha`.
Every producer job of a proof belongs to the run's current attempt; only `changes`, whose configured plan a later attempt of the same run reuses, may belong to an earlier one, so a rerun of failed jobs gives no proof while any producer of that proof stays at an earlier attempt.
Every selected leg is evaluated; missing, repeated, skipped, cached or wrong-producer hold evidence refuses the proof.
`--offline <retained-directory>` runs only the parser and never establishes live CI proof.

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
