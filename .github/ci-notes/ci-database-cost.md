# What each Go job of a Postgres-backed package measures

This note holds the derivations of the database cost measurement that every job running a database-using Go package shares: the `go-cpu-exec.py` wrapper and its `pg-counters` readings of each test binary, and the two readings of each job's own Postgres service around its tests.
Each wrapped job's `# why:` lines point here, and `.github/scripts/database_cost.py` reads what these steps write.

## The CPU time of each envoy-go test binary

Every CI job that runs a database-using Go package (`envoy-go`, `envoy-go-race`, `envoy-go-race-api`, `envoy-go-race-docs`, `envoy-go-claim-model`, `broker-multiprocess`, `dispatch-memory`, `dispatch-multiprocess`, `dispatch-two-builds`, `daemon-go`, `step-models-chain` and `pi-legion`) runs its Go test binaries through `.github/scripts/go-cpu-exec.py`.
The wrapper writes one JSON row for each binary: its package's directory, its pid, its wall seconds, its user and system CPU seconds and, for a test binary whose environment names a Postgres server, that server's checkpoint counters before and after the binary.

`envoy-go`'s unit legs and `envoy-go-race-docs` run native `go test`, whose `GOFLAGS=-exec=...` entry sends each test binary through the wrapper (below); a step that runs its tests under `bazel test`, not `go test`, sends none through that entry.
Each `.github/actions/bazel-test` step of such a job names `.github/scripts/go-cpu-exec.py` in its `go-cpu-exec` input, and Bazel runs every test of that step under it (`--run_under=<wrapper> --bazel`).
In that form the wrapper writes a row for each `rules_go` test executable alone, naming the package of the target Bazel runs as its cwd and `go test`'s name for that package's binary, so the readers read a Bazel run's rows as they read `go test`'s; a harness or a Bun test runs with no row.
The rows go to `$RUNNER_TEMP/go-test-events/cpu/<id>.json` through `GO_CPU_DIR`.
Before Bazel starts, the action prepares and resolves the pinned Go's standard converter with `go tool -n test2json`, then passes its absolute executable path as `GO_CPU_TEST2JSON`, a Bazel test-environment input.
The wrapper simultaneously feeds the binary's `-test.v=test2json` stdout/stderr stream to that executable with `-t -p <import path>` and forwards each channel's original bytes on that channel.
It never invokes the Go driver inside the sandbox, whose build cache is read-only.
It waits for the converter's initial `start` event before starting the binary, outside the binary's measured wall window.
The live output is `$RUNNER_TEMP/go-test-events/live/<id>.jsonl`, where `<id>` is the CPU row id and the binary's `GO_CPU_PARENT`.
Each line is a standard Go event, including native per-test RFC 3339 nanosecond `Time`, `Action`, `Package`, `Test`, `Elapsed` and `Output` where test2json emits them.
The CPU row's `live` is `live/<id>.jsonl`, relative to `go-test-events/`.
When capture fails it is null and `live_unread` is one of `no package import path`, `cannot start test2json`, `cannot write live events`, `live stream failed` or `test2json failed`.
A partial capture is not advertised as a timeline.
After a successful capture finishes, the Bazel row also records `capture_end`, the raw wall clock rounded up to a microsecond.
It is null for no capture or a failed capture, and native rows gain no field.
The testdbcost spans stay in `database-cost/<id>-<pid>.jsonl`, and counter before/after readings stay in the row's `postgres`.
testdbcost records a span only where `DATABASE_COST_DIR` names a directory, and the action sets it to that `database-cost/` directory beside `go-cpu-exec`.
The action makes `cpu/`, `live/` and `database-cost/` sandbox-writable and passes the read-only counter helper as `GO_CPU_PG_COUNTERS=$RUNNER_TEMP/pg-counters`.
It passes `GITHUB_WORKSPACE` for nearest-`go.mod` import resolution, including nested modules, and `GO_CPU_UNIT` and `GO_CPU_LEG` for invocation identity.
"Upload the go test events" carries the whole `go-test-events/` directory, including these files and `pg-service/before.json` and `pg-service/after.json`.

Bazel rows also keep `target` from `TEST_TARGET`, `package_dir` (the workspace-relative target package), `import_path` (or null when unresolved), `shard` and `shards` (integer `TEST_SHARD_INDEX` and `TEST_TOTAL_SHARDS`, or null when absent).
`run` is integer `TEST_RUN_NUMBER`, or null when absent.
`unit` and `leg` are the action's strings; `test_xml` is Bazel's original `XML_OUTPUT_FILE`, with its configuration/run/shard path.
Bazel 8.9.0 exposes no retry-attempt environment variable, so `attempt` is null with `attempt_unread: "Bazel does not expose the test attempt"`.
`TEST_RUN_NUMBER` is not an attempt number.
A reader joins an attempt through unambiguous BEP evidence and leaves an ambiguous join as a gap.
The unique row id prevents live files and spans of targets in one Go package, shards, runs or attempts from overwriting one another.

The same action still reads the `test.log` of each Go test result Bazel executed in this invocation post-run with `go tool test2json -t -p`, dropping each conversion-time `Time`, and none of a result it reused (.github/ci-notes/ci-caches.md#test-result-inputs-and-execution-evidence).
For an unsharded, single-run, single-attempt target in one configuration, it writes `bazel-<unit>-<leg>-<package>-<target>.jsonl` at the top of `go-test-events/`, with package slashes replaced by hyphens, whether or not `go-cpu-exec` is set.
`.github/scripts/bazel-go-test-events.py` reads every BEP-named result log and keeps it with its sibling outputs under `testlogs/<configuration>/<original path below testlogs/>` in `bazel-bep-<job>-<unit>-<leg>`.
For shards, runs, retries or multiple configurations, its untimed event filename appends `--<configuration>`, the on-disk `run_*` and `shard_*` directory names in order, and `--attempt_<k>` for a retried target's BEP attempt.
`docs/testing/the-cpu-time-of-each-test-binary.md` gives the exact layout and the helper's filename routine.
This is an untimed record of what ran, not a live timeline: it has no `Time`, each test keeps the `Elapsed` of its own result line, and the package terminal's `Elapsed` is the result's BEP attempt time.
The leg's `go-test-events/bazel/<job>-<unit>-<leg>/executed.jsonl` names each such file by its BEP result id, beside the leg's `targets.txt` and `bep.json`.
Timeline readers follow the CPU row's `live` file, never timestamp a replay, infer missing times or count both files' events twice.
A leg whose share of a unit holds no Go test target keeps no test events.
A Bazel test that runs `go test` itself gets no `GOFLAGS` from the job, so the binaries it runs write no nested row.
`packages/envoy/scripts/forced-order.sh` is the one such test that wraps its own binaries: where `GO_CPU_DIR` and `DATABASE_COST_DIR` are the `cpu/` and `database-cost/` directories of `$RUNNER_TEMP/go-test-events`, it passes `-exec <repository>/.github/scripts/go-cpu-exec.py` to its `go test -list` and to its test run.
`envoy-go-race (forced-order share)`'s step passes `--test_env=RUNNER_TEMP` beside its `go-cpu-exec` input, so the script keeps its `forced-order-*.jsonl` events at the top of the artifact, and each binary of `internal/dispatch/legion` and `cmd/listener` writes a native row (no `target`, no `parent`) in `cpu/` and its spans in `database-cost/`.
The reader pairs each such row with its package's execution in those events, as it pairs a native leg's row.
daemon-go's `legs` step runs `forced_order_daemon_test` and `forced_order_daemon_v2_15_3_test` under its `go-cpu-exec` input but passes no `RUNNER_TEMP`, so those runs keep no events and run no wrapper; `packages/daemon/internal/testnats` is not on `database-users.sh`'s list.
With `-exec`, go caches no `go test -list` result either, so `forced-order.sh`'s list run executes each binary on every call; its row holds `-test.list`, which the reader pairs with no execution.
`envoy-go-race (forced-order share)` reads its service before and after its one Bazel step, as the other jobs of its workflow do.
The native jobs, `envoy-go`'s legs and `envoy-go-race-docs`, set GOFLAGS to `-exec=${{ github.workspace }}/.github/scripts/go-cpu-exec.py` in the workflow-level `env:`.
`pi-legion` sets no GOFLAGS: where `LABEL_TEXTS_EVENTS` is set, `packages/pi-legion/scripts/skill-scenarios/label-texts.sh#run_test` runs each daemon test binary through `go tool test2json` and the wrapper itself, and `packages/pi-legion/scripts/skill-scenarios/rig.sh#label_texts` sets that variable on a runner.
`label-texts.sh` writes a batch's name to `$RUNNER_TEMP/label-texts-batches`, one line per batch, before each test binary it runs for that batch with `LABEL_TEXTS_EVENTS` set.
The `pi-legion` job's step "See whether a label-texts run kept go test events" runs `.github/scripts/label-texts-kept.sh`, which decides from those markers alone whether the job checks and uploads the events.
With no batch marked it gives `kept=false`, and the job keeps nothing.
With a batch marked and no `$RUNNER_TEMP/go-test-events` directory it fails the step, naming each marked batch, since that batch meant to keep events and the job lost them.
With a batch marked and the directory there it gives `kept=true`, and the job's check and upload run.
go applies a GOFLAGS entry only to a command that takes the flag: `go test` and `go run` take `-exec` and run each binary through the wrapper, and `go vet`, `go list`, `go build` and `go env` ignore it.
So that one line reaches every go test of a native job, including those the skip counter runs (`packages/envoy/scripts/database-skips.sh`), without changing their go test lines.
The native path runs the binary unchanged, writes one JSON row for it into `$RUNNER_TEMP/go-test-events/cpu/`, then exits as the binary did.
It gains no `live` or Bazel identity fields; its timed events still come from native `go test` or `label-texts.sh`'s converter.
Where the binary's environment names no `DATABASE_COST_DIR`, the wrapper sets it to `$RUNNER_TEMP/go-test-events/database-cost` for that binary, so its spans go to `database-cost/` beside the rows, as a Bazel run's do.
With neither `GO_CPU_DIR` nor `RUNNER_TEMP`, recording is off and the wrapper execs directly.
The Bazel non-Go bypass, the tested program's arguments and semantic environment values, unrelated inherited descriptors, child ownership, signal forwarding and exit or signal status are unchanged.
Its header says what it passes on and what a row holds.

Each job builds `pg-counters` from `packages/envoy/testdbcost/pgcounters` into `$RUNNER_TEMP/pg-counters` before its tests, in its step `Build pg-counters for <job>`.
The wrapper runs the first of `$GO_CPU_PG_COUNTERS` and `$RUNNER_TEMP/pg-counters` that is an executable file.
The wrapper reads a binary's servers only for a `.test` binary that runs its tests (its arguments hold no `-test.list`) and whose environment sets one or more of `DISPATCH_TEST_DATABASE_URL`, `BROKER_TEST_DATABASE_URL`, `LEGION_TEST_PG_DSN`, `DISPATCH_BENCH_DATABASE_URL` and `DISPATCH_PG_STAT_DATABASE_URL`.
`pg-service-readings.py` imports this same variable list, so both readers include the API pg-stat server.
`api_pg_stat_test` selects that variable through its `DISPATCH_TEST_DATABASE_URL_FROM` target environment attribute; the wrapper preserves the attribute and reads the configured servers without replacing their URLs.
It gives `pg-counters` the names of the variables that are set, never their values.
It reads once before it starts the binary and, where that reading read a server, once more after it reaps the binary.
The row's `postgres` then holds, for each server, the counters, the server's version text (`server_version`, which names its build) and the WAL insertion position (`wal_insert_lsn`) of both readings, the counters from `pg_stat_checkpointer` on PostgreSQL 17 and later or from the checkpoint columns of `pg_stat_bgwriter` on PostgreSQL 16, or the fixed reason a reading was not taken (`unread`).
Each reading holds the wrapper's wall-clock times around the reader invocation (`read_start`, `read_end`, in Unix seconds).
These times are separate from the binary's `start`/`wall_s` and the duration `read_s`, since a reading lies outside the binary's window.
`database_cost.py` shows them in the counter columns beside that window.
A row from before the wrapper wrote them reads `not read` for them.
All servers read by one invocation share that invocation's window.
A failed invocation still has its attempted window, but an after invocation that did not run has none.

A `.test` binary that runs its tests and whose environment names none of those variables gets `postgres: []`.
The reader reads this as observed with no server.
A row that omits `postgres` is an unknown observation, not evidence of no server.
A row with a `pid` and no `postgres` key reads `not read: no reading recorded`.
A reading never changes the binary's run, its exit or its output.

A `.test` binary that runs its tests also gets `postgres_selector`, which the wrapper reads from the environment it gives the binary, before the binary starts (`.github/scripts/go-cpu-exec.py#postgres_selector`).
It says what `DISPATCH_TEST_DATABASE_URL_FROM`, storetest's selector of the variable that names the server, held there.
Its `state` is `unset` where the environment has no such variable, `empty` where the value is empty, `named` where the value is one of the variables above (`.github/scripts/go-cpu-exec.py#PG_VARS`), and `unsupported` for any other value, bytes that are no UTF-8 among them.
Only `named` also holds `variable`, that name, and `named_nonempty`, whether that variable's own value is not empty.
The row holds no value of either variable, and the record changes nothing the binary is given.
A row that omits `postgres_selector` is unrecorded, never `unset`: rows from before the wrapper recorded it are not filled in.
The direct exec without a record and a run that only lists its tests record none.

The reader refuses counter subtraction across different `instance_id` values, a changed or missing `stats_reset`, a regressing counter, or an invalid/non-finite number.
PostgreSQL 16 and 17 have no `num_done`; that column stays explicitly unknown.
That unavailable counter alone does not refuse otherwise valid PostgreSQL 16/17 evidence.
A real counter refusal takes precedence over version unavailability in a package total.
Package totals add a server's counter observations only when their actual counter windows are disjoint.
They never add overlapping observations, even when the binaries themselves did not overlap.

The counters and the log belong to the server, and every binary that runs on that server at the same time moves them.
The counter envelope starts before the binary and ends after it.
Its figures describe the whole server between those readings, not the work one binary owns.
`.github/scripts/database_cost.py` lists the actual windows beside the binary window and the count of other binaries on each server separately.
It does not derive logical request counts by subtracting those coalesced counters.
A statement with an unknown server remains a request-attribution gap, not an extra counter observation.

The router selects a job by the inputs of the Bazel targets its `BAZEL_TARGETS` name, and `//.github/ci/jobs:<job>_steps` lists the files the job's steps read.
Each wrapped job's list holds the wrapper, `pg-counters`' source, `pg-service-readings.py` and the two go-test-events actions, so a change to one of them runs the jobs that use it; `//packages/pi-legion:bun_test` holds the wrapper beside the suite's other data, since `label-texts.sh` runs it from the label's checkout.

In the Go jobs of `.github/workflows/ci-job-envoy-go.yaml`, two steps around the tests print what the rows add up to.
The other jobs that run the wrapper run neither, so their `cpu/` holds the rows alone:

- "Record the runner's facts and start its CPU sample" (`.github/actions/go-cpu-start`), right after
  the cache restore, runs `go-cpu-runner.py start`.
  It prints one `go-cpu runner:` line (the CPU
  parts and their counts, the CPUs the job may use, the memory, the kernel, a fixed SHA-256 probe on
  one CPU and on all of them, the Go build cache's entries, GOFLAGS and the CPU model) and the raw
  lscpu and /proc/cpuinfo in a collapsed group, keeps the same under
  `$RUNNER_TEMP/go-test-events/cpu/runner/` with /proc/stat as the job's start, and leaves a sampler
  appending /proc/stat's cpu line there every 2 s.
  envoy-go-alone starts no sampler
  (`sampler: "false"`): its rows measure time on a runner nothing else loads, and the sampler would
  be one more process there.

- "Report the CPU time of each test binary" (`.github/actions/go-cpu-report`), the step before the
  job's "Upload the go test events", runs `go-cpu-runner.py report`.
  It stops the sampler, keeps
  /proc/stat as the job's end, and prints the `go-cpu job:` line, the rows summed by class, and the
  `go-cpu usage:` line, the CPU the whole machine used between the two steps, with the build cache
  entries the job added and the CPU of the job's Postgres containers (the service, and
  pg-stat-statements in envoy-go-race-impossible).
  The upload then carries the rows and the
  runner's files in `cpu/` of the artifact `go-test-events-<job id>`, beside the `*.jsonl` events,
  so a reader of the events reads only `*.jsonl` and a reader of the record only `cpu/`.
  "Report the CPU time of each test binary" saves `cpu/runner/stat-end.txt` whether or not the start step ran, so `cpu/` holds a file in every job that reaches it, and the upload, which fails only on a directory with no file, would pass a job that kept no `*.jsonl`.
  The native `envoy-go` legs' step between the report and the upload, "Check the job kept go test events" (`.github/actions/go-test-events-check`), fails such a job (docs/testing/which-tests-a-ci-job-ran.md#which-tests-a-ci-job-ran); the Bazel jobs' `*.jsonl` are the ones `bazel-test` writes for each Go result it executed, and their same check passes a job with none only where complete BEP evidence under `bazel/` shows Bazel reused every Go result (`.github/scripts/bazel-go-test-events.py#cache_evidence`).

The report only measures: it runs under `if: always()`, so a failed or cancelled job is measured
too, with `continue-on-error: true`, so it fails neither the job nor its ci-ok report, and with
`timeout-minutes: 2`.
The start's `timeout-minutes: 1` bounds its probe, which hashes 256 MiB once
and once on each CPU, and its `continue-on-error: true` keeps a start that runs past that minute
from failing the job or its tests, since no test result may depend on the record.
Each job's
`timeout-minutes` and `JOB_TIMEOUT_MINUTES` include those 3.
envoy-go-checks, which runs no go
test, runs the same two steps, its report printing the usage line alone (`rows: "false"`, with no
Postgres and no upload).

With `-exec` go caches no test result, so a go test that `-count=1` did not already keep from the
cache runs its binary every time: the `go test -list .` that `database-skips.sh` runs under a
`-run`, to hold its expected-skip table to the package's tests, now runs the binary on each call.

## Each job's own service over its tests

Each wrapped job with a Postgres service, every job of the list above but `pi-legion`, whose one service is NATS, reads that service twice.
"Read the service's counters before the tests" runs right before the job's first test step, and "Read the service's counters after the tests" right after its last, under `if: always()`, so a failed or cancelled job is read too.
Both run `.github/scripts/pg-service-readings.py`, which reads the servers the job's variables name with the wrapper's own reader and the job's `pg-counters`, and writes each reading whole to `$RUNNER_TEMP/go-test-events/pg-service/before.json` or `after.json`.
That directory is the readings' own, so no reader takes them for go test events (`*.jsonl` at the artifact's top), a wrapper row (`cpu/*.json`) or a span file (`database-cost/*.jsonl`), and "Check the job kept go test events" still fails a job that kept no `*.jsonl` and reused no Go result.
Each such job's `_steps` target lists the script (`//.github/ci/jobs:<job>_steps`), so a change to it selects the jobs that run it.
Variables that name one server give one line, and a server a test starts itself is named by no variable of the job, so neither reading holds it.
In dispatch-memory the two steps name the service at the address its tests reach it at (`.github/scripts/postgres-service-address.sh`); in dispatch-two-builds they run only where the Go step runs and bound it alone, since the browser steps run on the harness's own Postgres.
In envoy-go-race-impossible they read both Postgres servers the job's tests run on.
They name the service through `BROKER_TEST_DATABASE_URL`, and the server that preloads `pg_stat_statements` through `DISPATCH_TEST_DATABASE_URL`, set from the job's `PG_STAT_STATEMENTS_URL`.
That variable is the one place the server's address is written, and the step's priorities tests take it from there too.
So the job's figure has one line per server, and the two are never added together.

Each line holds the server's WAL insertion position, `wal_insert_lsn`, the logical end of the log, which `pg-counters` reads with `pg_current_wal_insert_lsn()` ([PostgreSQL's "Backup Control Functions"](https://www.postgresql.org/docs/18/functions-admin.html#FUNCTIONS-ADMIN-BACKUP)).
The difference of the two positions of one run of the server is the bytes of log the whole server wrote over the job's tests: the job's own service log, which `database_cost.py` lists for each job with a Postgres service.
It overlaps every binary window of the job, so the reader adds it to none of them, and adds no two windows together.
A reading with no position (a run from before the readers took it), a null position (a server in recovery), two readings of different runs of the server and a position that went back are each `not read`, never 0.
A cut that `database_cost.py report --wal-trial <cut>` names is a WAL trial: the document lists, for each run of each side, the cut job's own service log where its workflow gives it a Postgres service, and each binary window of the cut's package.
For a job whose resolved workflow and job definition give it no Postgres service, the job totals table instead names `not applicable` and the workflow file and job that give that result in its server cell, leaving its service WAL value blank.
This uses the same service-key-or-image rule as the table of each job's own service; it does not make the job database-free.
An unresolved workflow or job does not establish inapplicability, so its missing service readings still fail `check`.
Every binary window still needs its server's WAL readings, including windows on the per-batch Postgres servers in `pi-legion`, and `check` fails a run that lacks an applicable service log or a binary window's server log.

The two steps only measure: each runs with `continue-on-error: true` and `timeout-minutes: 1`, `pg-counters` has its own bound of 10 s, and the script exits 0 whatever it read.
Each job's `timeout-minutes` and `JOB_TIMEOUT_MINUTES` include their two minutes.
They change no test, no test's selection and no server setting.

## Which jobs qualify for a cut

`database_cost.py report --cut` and `check --cut` require every selected job to have status `completed` and conclusion `success`.
This applies to every attempt on both sides, including a report that previews one run per side.
The reader refuses any other or missing value before it reports a cut measurement.
The error names the cut, side, run, attempt, job, status and conclusion.
A failed workflow or unrelated job does not disqualify a successful selected job.
Collection and diagnostic reports without cuts still retain failed and unfinished jobs.

## Each job's cache restores

`.github/scripts/database_cost.py#restore_steps` lists restores in the job and its local composite actions from the pinned source.
`.github/scripts/database_cost.py#restore_rows` reads their groups in the job log for an exact hit, a fallback hit, a miss, a failed miss or a lookup that restored nothing.
A job step the jobs page shows skipped reads `did not run`.
The jobs page lists a composite action as one step, not its sub-steps.
The runner logs each sub-step between `##[start-action display=<display>;id=<scope>.<step>]` and `##[end-action id=<the same>;outcome=<outcome>;…]`.
The display is the sub-step's name, else `Run <uses>`, and the two records share an id.
For a skipped sub-step, the outcome is `skipped` and there is no group between them.
For example, when disk caching is enabled, `.github/actions/setup-bazel/action.yml` chooses between its two disk-cache steps by event; the runner records the other step skipped.
`.github/scripts/database_cost.py#log_groups` pairs these records and retains the enclosing local-action group and the sub-step's own group.
`.github/scripts/database_cost.py#local_step_records` matches local-action invocations and their restore sub-steps in source and log order.
The invocation counts and the restore record counts and displays must agree; a missing record must not shift a later skipped record onto an earlier step with the same display.
A record with outcome `skipped` and no group reads `did not run`.
A record of a step that ran is read from the group inside it, and one with no such group reads `not read: the job's log holds no group of the step`, as a step with neither a record nor a group does.
A record with outcome `skipped` that holds a group reads `not read`, since the two disagree.
A step of the job itself gets no record, and a log with no records is read from its groups alone.

## The expected workload and live evidence of a current run

A run of the merged tree is read from its own source.
`database_cost.py` exports the workflows, actions, scripts, Bazel metadata and `.github/go-legs.yaml` of the run's `head_sha` from the original Git checkout `--repo` names, and reads them there, never the files of that checkout's own head.
A `--repo` tree with no `bazel/bazel-select.sh`, such as a retained tree of a frozen pre-cutover pair, is read as it stands by the native decoder.
Each job's `head_sha` must equal the run's.
Snapshots and their source models are cached by exact head within the reader process.
They share the original checkout as their Git object source, so a comparison can pin another head from a snapshot.
Temporary exports use Python's normal temporary-directory selection, which honors `TMPDIR`, and omit the script and Bazel testdata trees.
A source pin that cannot be read is a named refusal, including during collection, never permission to use today's source.
Only the pre-K10 format established by the verified Git archive retains the frozen four-variable metadata contract when its wrapper predates `PG_VARS`.
A K10 source missing that field, or an incomplete extraction of a K10 snapshot, is refused rather than read with legacy variables.

What the run was to execute comes from records that no terminal test event decides:

- `bazel/bazel-select.sh units`, run in that source: each unit, its legs, its patterns and each concrete runner that runs it, with the command, flags and leg of its `bazel-test` steps.

- The run's `bazel-reached` artifact: each leg's selection, either its labels or `whole` and the unit's patterns, which must equal the source's.

- The leg's `bazel-bep-<job>-<unit>-<leg>` artifact: the saved `targets.txt`, the `listed.txt` and `whole.txt` records where they exist, and the Build Event Protocol file `bep.json`.

- For `envoy-go-legs` and `envoy-go-race-docs-legs`, which still run `go test`, `.github/go-legs.yaml` read with the placement functions of `go_legs.py`.

`collect` downloads `bazel-reached` and each leg artifact that the source's units and the run's concrete jobs name.
A job whose calls the source refuses keeps that refusal in `collected.json`'s `bazel-refused`, by job id, and `collect` goes on with the other jobs; `report` reads the same refusal as that job's lack.
The reader writes no unit, matrix or pattern model of its own: the selector's `units` verb, `bazel/bazel_patterns.py`, the Go mode and BEP readers of `bazel/coverage-list.py` and the matrix and expression readers of `ci_router_outputs.py` give them.
For a pin whose `coverage-list.py` has no `canonical_go_mode`, which read a canonical tags list (`[memory]`) as one tag with its brackets, the reader's own `coverage-list.py` reads the Go mode of the leg's BEP and of the pin's unit flags, which the pin's `.bazelrc` still expands (`.github/scripts/database_cost_bazel.py#Source`).
The reader matches concrete job names by evaluating the pinned workflow's name expression over the selector's canonical matrix records and unit leg bounds.
It evaluates a job's name only where a unit run of that job has a `bazel-test` step: a job with none, such as one whose unit is a step gate, uploads no leg artifact and gives no call.
A dynamic share name that cannot be matched is a named gap, never an empty call list.
A call's leg is its step's `leg:` as the units verb evaluated it under the run's concrete matrix; a `leg:` that reads a runtime-selected axis is evaluated under the matrix row the job's name matched.
A step with no `leg:`, and every step where the source's units verb records no leg, takes that row's `leg` axis, or 1 for a unit of one leg.
A leg that none of these resolves is a named gap of that job.
A target's package is the import path of its package directory under the nearest `go.mod`, the nested `packages/envoy/infra` module included.
A leg whose saved expansion names no target is an empty leg, and a unit whose command is `build` is build-only.
Both are complete records, and each differs from a leg with no selection, no expansion or no `bep.json`, which reads `not read: <reason>`.

Each planned Go target needs a `targetConfigured` event and, for a test unit, results that the BEP file itself names:

- each result has a configuration, run, shard and attempt, a `testSummary` whose counts agree with the results, and a `test.log` in the leg's `testlogs/<configuration>/…` copy;

- the canonical command line keeps the unit's Go tags and race setting; `--config=ci` reuses a test result whose action inputs match, so each result's own provenance, below, says whether it ran;

- a result with `cachedLocally`, a remote-cached execution or a summary with `totalNumCached` above 0 is cache-served, and a cached result is no fresh database measurement; the wrapper does not run on a cache hit and the action converts no reused log, so the reader names no missing CPU row, live timeline or post-converted file for it;

- a duplicate or conflicting BEP record, a result with no completion event, and an incomplete shard or attempt sequence are each a named gap.

Bazel 8.9.0's canonical command line writes each Starlark setting that differs from its default once, at its final value, as `--<canonical label>=<String.valueOf(value)>`: a tags list as Java writes a list (`--@@rules_go+//go/config:tags=[memory]`, `[a, b]` for two), and race as `true`.
`bazel/coverage-list.py#canonical_go_mode` reads that form, and `bazel/coverage-list.py#go_mode` reads the unit's flags, expanded through `.bazelrc`, as Bazel's parser reads them: a tags value split on commas, Bazel's boolean words for race, `--no` before race, and the last option of a setting winning.
Both drop empty tags and compare tags without regard to their order, so `[memory]` and `--@rules_go//go/config:tags=memory` are one mode, and a different tag or race setting is still a gap.
A BEP file with no canonical command line, a setting listed twice there, or a value in no form Bazel writes or reads is a named gap, never the default mode.

The wrapper writes each Go test executable's row `cpu/<row id>.json` and its live events `live/<row id>.jsonl`, which test2json timed while the binary ran.
The reader joins them by the row id, then to one BEP result by unit, leg, target, `test_xml`, run, shard, attempt and the result's execution interval.
A row's `attempt` is null with its reason where the test environment gives none, and only a unique BEP result resolves it.
Bazel samples an attempt's start before spawn setup, but its duration is the later process-tree lifetime truncated to milliseconds.
When proto3 JSON omits the deprecated millisecond field, the reader takes the duration string, including `0s`, at the same integer-millisecond precision.
Their sum is not a wall-clock end and supplies no timeline bound.
The reader requires the binary's start at or after the attempt's start, its wall duration at most the BEP duration plus one millisecond, and its end strictly before both the next retry's start plus one millisecond and the invocation's actual finish plus one millisecond.
Missing start, duration or build-finish evidence prevents a match.
The one-millisecond allowance is only the source duration and finish precision, not a widened event tolerance.
Failed-attempt XML is matched through Bazel's documented relocation to its numbered attempt file; sequential attempt windows distinguish it from the final attempt's original XML path.
For live events, the first event must lie between the attempt's start and the binary's start plus one microsecond.
The terminal event must lie between the binary's end minus the existing `EPS` and `capture_end` plus one microsecond.
Missing, non-finite or regressing capture bounds are gaps, including in older Bazel rows; no bound is reconstructed for them.
A live event with no `Time`, a duplicated live record, a row with no live file, a live file with no row, a row that matches no BEP result or several, and live events outside the binary's window are each a named gap.
The post-converted `bazel-<unit>-<leg>-<package>-<target>.jsonl` files carry no `Time`, and the reader takes no test or package time from their `Elapsed`.
The reader names each through `.github/scripts/bazel-go-test-events.py#event_filename`, checks its package, its one terminal result against the BEP status and its test results against the live ones, and never reads it as a timeline or adds its events to the live counts.
An unreached target, a cache-served one, a missing live Time, CPU row, counter reading, span or upload is a gap and never a zero or an empty package population.
The invocation, kept-test and bar readers also use the producer's result identities and filename contract.
They download the job's BEP artifacts beside its events and resolve live files by configuration, run, shard and attempt, never by package or test selector.
Each matched live result replaces only its own replay; unmatched replays still supply coverage and outcomes, with missing timelines and ambiguous identities reported explicitly.
Conditional uploads keep retained files, including service readings, even when no terminal test events exist.
Current reports count retained Go-run artifacts.
Service-only artifacts supply no test timeline.
An absent or file-empty directory skips upload, but never proves that a planned leg was empty.

The `pi-legion` completeness reader first retains its historical `bun-test-reports-<job id>` route.
Without that artifact, it reads only the rig's Bun target in the job's own source-bound Bazel leg.
The source export includes `packages/pi-legion/BUILD.bazel` and `package.json`.
A narrow declaration reader recognizes direct, unaliased `bun_test` calls with literal lane options and literal test files or the package's all-test glob with literal exclusions.
It reads defaults from the pinned macro and requires the pinned `bazel/bun/defs.bzl` and `runner.sh` to match the canonical versions the reader understands.
`bazel/coverage-list.py#bun_words` and `bazel/coverage-list.py#bun_tests` interpret the manifest command and its filters, so the main lane that selects `rig.test.ts`, not the score or skills-guard lane, supplies the report.
Unsupported or ambiguous source declarations remain gaps; no BUILD code or Bazel query runs.

That lane must have one fresh, unsharded, single-run, single-attempt result, with complete BEP selection, configuration, completion and summary provenance.
Its job source and attempt must match the run, and its attempt start and invocation finish must lie in the job's recorded work window.
The reader resolves the exact `test.xml` URI through the producer's testlogs-path reader and the leg's retained-output mapping, and checks the URI's target and configuration against the result and its sibling log.
It never searches other jobs or output directories for replacement XML and requires no rig report from build-only targets.
Missing or malformed XML, missing or duplicate source rig rows, mismatched outcomes, stale or ambiguous execution identities and cache-served results remain named gaps.
The existing package checks still require each daemon package, and the existing `rig_rows_ran` interpretation requires every package of each positive and control batch whose testcase was not skipped.
A genuinely skipped rig testcase imposes no batch it did not run.

This is the retained-artifact trust model, not a byte-authentication claim.
Where BEP supplies no report digest or length and the XML supplies no execution identity, the reader cannot independently detect arbitrary substituted XML bytes at the same legitimate retained path.

Pack workflows check the output helper's exit before reading its result.
Only a saved selection that did not reach the pack target permits no output.
A selected target with no result, a missing output directory or a result with no tarball fails the step.
The shared helper stages every result's tarballs below its configuration and original run/shard/attempt path, without flattening basenames.
The Claude job passes every staged directory to the private-names action, which requires one Claude tarball per directory and scans each tarball in its own extraction root before upload.

## Statement outcomes and phase domains

`database_cost.py` consumes the recorder's ordered `attrs.statements` array.
Each physical CREATE or DROP attempt has its own outcome and interval, independent of the enclosing helper's error.
An empty array with `statement: "not run"` records no attempt.
The helper's `attempts` attribute supplies no missing statements.
A successful CREATE opens a lifetime even when a later migration or JIT statement fails.
A CREATE span of a retained pre-cutover run with no `strategy` attribute is a file copy.
One of a current-source run records the strategy of the SQL its emitter ran, and with none its requests read `not read`.
Renames and drops follow that lifetime only on its established server.
A successful DROP of a named database with no current established lifetime in the job, on its established server, requests 0 or 1, since `dropdb`'s one return before its `RequestCheckpoint` is `IF EXISTS` of a database that does not exist.
It reads `0–1 (bound: a successful drop of a name with no lifetime in the job)`.
Here no lifetime means no current established lifetime on that server, not that no CREATE was attempted; an earlier unknown-outcome operation keeps its own gap.
A successful DROP ends any lifetime of its name and establishes no absence, since SQL that no span records may create the name again, so a later successful DROP of it with no recorded CREATE between reads the bound again.
A DROP after a CREATE of its name refused at the verified source site `createdb-55006-source-in-use` counts 0, since `createdb` raises `55006` only after its duplicate-name check passed; that is the one absence the reader keeps, and the next successful DROP of the name ends it.
A CREATE refused at the verified source site `createdb-42P04-database-exists` shows the name existed, so it clears that absence and a later successful DROP of the name reads the bound.
A live lifetime stays live through that refusal, and its DROP counts 1.
A `55006` or `42P04` SQLSTATE without its verified site is a gap, as every unverified failure is.
A count or sum that holds a bound reads as its labelled range, each reason named once, and a gap in it still makes it a gap.
A DROP with no established server or an unknown outcome stays a gap.
An unnamed span on two services is ambiguous, never attributed to the first service.

The source-bound refusal table is `.github/scripts/database_cost_pg_sites.json`.
It retains all 44 established sites from the companion source table, with source binding separate from runtime observations.
It admits only the exact supported server build or an explicitly mapped pinned image, plus SQLSTATE, file, routine and the ereport start line.
Mapped admission reads the actual resolved job service, its recorded variable coverage and unambiguous configured endpoint, then checks the exact digest against `.github/ci-images.yaml` and the source-bound table.
No reader-produced `service_image` field is assumed.
Multiple Postgres services, conflicting endpoints, unpinned images or a mismatched version number supply no package-source binding.
An errcode line or the end of the statement is not an alternative.
The full PostgreSQL 18.6 build spelling is inferred, not a runtime observation.
The two pinned images map to the verified 18.6 package source.
The exact 18.7 package source supports all 44 sites, but only the three listed refusals were observed at runtime.
The unverified 18.7 bookworm package and the later snapshot remain excluded.
Every unknown build, location, outcome or strategy remains a labelled gap.

The source-bound no-server table is `.github/scripts/database_cost_no_server.json`, reviewed with the refusal table.
It gives five more exact readings, each only at a pin its entry names and only where every hash it binds holds there.
First, a binary with no request evidence reads 0 requests when its entry shows three things at the run's pin: its test binary links no `testdbcost`; its test files hold no connection call (no `Connect`, `sql.Open`, pgx or pool call, and no call into a linked package beyond constants and types), with two allowances whose entry binds each named function by hash at the pin — a parse-only pgx function from the closed list `pgx.ParseConfig`, `pgxpool.ParseConfig` and `pgconn.ParseConfig`, and a call into a function of a linked package whose transitive reach, read and listed, holds no connection call, no statement and no pool or connection constructor; and neither a package-level variable initializer nor an `init` function of any package it links, with their transitive work, opens a connection or sends a statement (initialization whose reach is unresolved keeps the entry a gap).
The entry binds each of its test files by SHA-256 and gives the reason in words (`.github/scripts/database_cost.py#binary_holds`).
Those files must be the package's every `_test.go` file, so an added test file gives nothing too.
Every entry must also bind every non-test `.go` file of each linked repository package (`linked`), every reachable function body (`reach`), and any called parse-only function by its module's `go.sum` content line (`parsers`), and the reader refuses any connecting call, statement, pool or connection constructor, or unresolved initialization reach, and any blank or dot import in a test file or a linked file, even one with no work the reading reaches (`.github/scripts/database_cost.py#links_hold`).
Missing linked source bindings give nothing; a reason in words is no substitute.
The reader checks package-level variable initializers and `init` functions in test files too, and follows reached initialization functions under the same initialization rules rather than treating their unresolved calls as ordinary test work.
The binary still needs its wrapper observation and must have recorded no span.
Other binaries' requests on each of its servers then read `<requests>, with row <id> at 0 (exact: database_cost_no_server.json <entry>, no server)` (`.github/scripts/database_cost.py#no_server_binary`).
Second, a drop span reads as work on no server, with no request and no failed outcome, when its entry shows two things.
The first is that the span is tied to a named fake: by its own `writes` diagnostic naming a fake `Execer` type, at a pin whose recorder writes it, or by a real (not a `synctest` bubble's virtual) time inside a named test's run window in the binary's go test events while no other test of the binary ran.
The second is that the type is declared in a `_test.go` file and makes no network call.
The entry binds the type's body and the body of each test that uses it by hash (`.github/scripts/database_cost.py#fake_holds`).
Every declaration of the package's test files that names the type is bound, and one of them is a test that constructs it; a type that no test constructs gives nothing.
A construction is a composite literal whose own type is the type, `T{...}` or `&T{...}`; a slice, array, map or pointer-slice literal of it (`[]T{`, `[]*T{`, `map[K]T{`) is none (`.github/scripts/database_cost.py#constructs`).
Beside the type's declaration, its methods and what they reach, the entry binds each package-level const or var those bodies read, wherever the pin declares it, such as `objectInUse` and `heldBackend`.
An entry ties by `writes` only where it binds the recorder's code that writes the diagnostic.
It ties by `window` reading every occurrence of every test from the binary's go test events, each from its run event to its result, paused or not: a test with an occurrence that has no start, or whose occurrences overlap, makes no tie (`.github/scripts/database_cost.py#alone_in_test`).
A span that names its server, or a statement of which names a PostgreSQL source file that a verified site names, is tied by no entry and reads under the rules above.
Each statement of a tied span reads the server `no server: database_cost_no_server.json <entry>` and 0 requests, and moves no lifetime (`.github/scripts/database_cost.py#no_server_spans`); its seconds stay drop seconds.
Third, a span that names no server, in a row of two or more service entries, where it would read `not read: ambiguous server`, is on the service entry that a named environment variable gives ("server by variable"), when its entry shows three things at the run's pin.
The first is that the helper that recorded the span takes its server from that variable alone (`.github/scripts/database_cost.py#variable_holds`).
The entry binds by hash each body that starts a span of a key it names (the key is a string literal of that body), the function that reads the variable, the constant that names it, and each function on the path from that read to the connection the span's statement runs on.
None of those bodies may read any other environment variable: a `Getenv` or `LookupEnv` of anything but the variable or its constant, or any `Environ`, gives nothing (`.github/scripts/database_cost.py#variable_reads`).
The second is that the reader's own search of every `.go` file of the repository at the pin finds no in-process setter of the variable in a package the binary links (`.github/scripts/database_cost.py#setter_hits`).
It looks for a `Setenv(` or `Unsetenv(` on a line that names the variable or its constant, any `Clearenv(`, and a line that names either with the word `Env`, a child's environment, and its hits must be exactly the ones the entry rules out for that pin, each with its reason: a hit is matched by its file and its line's text, not by a line number, and a line found twice must be listed twice.
The third is that the row's environment names the variable: exactly one of its `postgres` entries lists it in its `vars`, on an established instance (`.github/scripts/database_cost.py#variable_service`).
The entry names the test binaries it reads, and each span of its keys then reads that entry's server, `service:<instance>`, as a span of a row with one service entry does (`.github/scripts/database_cost.py#variable_servers`).
A span that names its server or lies in an own-server window keeps that server, and every other case stays ambiguous.
For a selector-dependent key, valid `postgres_selector` metadata is necessary but does not establish the span's connection.
Even when its effective variable names the row's sole service, the key stays `not read: ambiguous server` without an admitted selector source entry for that key, pin and test binary (`.github/scripts/database_cost.py#selector_servers`).
Missing metadata is unrecorded, never observed `unset`.
Malformed, unsupported, contradicted or unmatched metadata supplies no selector reading (`.github/scripts/database_cost.py#selector_choice`).
A `named` record with `named_nonempty=false` contradicts a row whose `postgres` entries list that variable and cannot fall back to the default.
Unset, empty and non-contradicted named-empty records select the default variable; named-nonempty selects the named variable, with no fallback on URL parse failure and exactly one established same-execution service required (`.github/scripts/database_cost.py#variable_service`).
Explicit server identity and established own-server windows keep precedence, and the unchanged legacy direct-variable proofs retain their reading.
Selector-dependence discovery is separate from source admission; this proof validator establishes no complete helper-chain discovery or independence by absence.
Positive selector attribution requires the exact hash-bound chooser, reader, constants, connection path, producer, joins, consumer and helper package files (`.github/scripts/database_cost.py#selector_holds`).
The entry's `test_binaries` directories, resolved at its pin, define the binary roots rather than the execution package (`.github/scripts/database_cost.py#selector_context`).
Bindings include root source and test files and all non-test files of bound directories.
Compiled-context import, reference, chooser/reader-mention and connection-field-write scans include root tests but exclude dependency-only tests.
Existing bindings and the whole-pin key-site and setter searches keep their scope.
Missing roots, unreadable source and unresolved imports refuse the proof.
Caller containment has only chooser-package declarations as roots, not foreign generic helpers whose bodies happen to be bound (`.github/scripts/database_cost.py#selector_held`).
Those foreign bodies still have exact read checks and connection-field-write coverage.
Within the chooser package, bare-name references must be bound except callers of individually proven origins.
Outside it, package-function references require exported identifiers and a resolved qualified chooser import; exported methods are handled conservatively, while unrelated lowercase methods are not matched.
Dot imports of bound packages and `//go:linkname` refuse in the compiled scope; the pin-wide non-test scan is a conservative superset when build tags are unresolved.
Bound directories and selector-mention files retain every blank/dot-import refusal except `_ "embed"`, the exact standard-library import that embeds files and runs no code.
Each pin's `origins` enumerates exactly the exported package-level chooser functions found by recomputing the actual reverse reference closure, including wrappers above other origins (`.github/scripts/database_cost.py#selector_origins`).
Each is individually bound, with a reviewed account of why its callers cannot select or replace the operation's connection.
Complete signatures are parsed, including grouped, variadic, function and generic forms and resolved aliases (`.github/scripts/database_cost.py#go_origin_signature`).
Nested connection-supplying or unresolved types refuse, including relevant local type declarations; callback inputs go out to the callback, while callback results come into the chain (`.github/scripts/database_cost.py#GoOriginTypes`).
An origin's own result is not an incoming connection, so returning a Store does not reject the helper.
Outside the fixed `testing.TB`, `*testing.T`, `*testing.B`, `*testing.F`, `*testing.M` and `context.Context` plumbing set, every parameter is listed in signature order with its parsed name and type.
Its source-bound account explains the chain's use of the input, why it cannot become or select the server URL, and why it supplies no operation connection.
Changed inputs, types, bodies or origin sets invalidate the entry; a name or hash alone gives no origin credit.
Every key's `operations` evidence names its bound span-start body and explains why all its statements use the connection the chain opened (`.github/scripts/database_cost.py#selector_operations`).
Callback accounts explicitly cover the bound URL supplied to `OpenFrom`'s migrate callback and the separate keys of its own work.
They do not admit connection replacement through setters or connection-field writes.
Connection fields must be unexported, and unresolved flow, mutable escape, aliases, getters, constructors and cached connection history remain gaps.
The repository-wide setter search still covers the default variable, selector, admitted selected variables and unresolved setters/function values.
For selector and caller proofs, `source_setter_hits` checks each conservative raw candidate against its complete pinned Go file, excluding comments and literal contents without hiding executable setters on the same line.
Multiline block comments and raw strings retain their full lexical context; unreadable source or incomplete lexical context refuses the proof.
The raw `setter_hits` search and legacy direct-variable predicates are unchanged.
Only source validity facts are cached, never an execution's selector choice or service.

The third reading also has a separate caller-scoped variant; it does not change the legacy predicates or their entries (`.github/scripts/database_cost.py#caller_variable_holds`).
The table's caller entries name the independent caller, emitter and constant packages, the exact variable, constant, key, kinds, binary roots and recorded database identities.
The qualifier must resolve through the caller file's actual import to the bound constant declaration and value, not merely have the expected spelling or package basename.
Whole-file bindings freeze the compiled context, while individual bound declarations and reviewed flow accounts prove URL transformations, pool choice, aliases, the captured cleanup connection, recorder identities and database-name construction.
Every bound declaration has an exact environment-read list, and a selector-reading path cannot pass as independent.
The reader also checks the repository-wide direct, computed and function-value setter search.
Unknown callbacks, injected connections, foreign caches, unbound competing callers and unresolved connection history supply no proof.

The compiled-context classifier reads the binary root's source and test files and transitive repository dependencies' non-test source (`.github/scripts/database_cost.py#span_caller_supplied`).
Dependency-only tests are excluded, and unknown roots, unreadable source or malformed imports fail closed.
It discovers every recorder call and recorder function value, including closures, local inputs and package initializers, from pinned code rather than a key allowlist, table membership or a selector import (`.github/scripts/database_cost.py#caller_emitter_sites`).
Key and kind alternatives must be complete before a path can be excluded (`.github/scripts/database_cost.py#caller_emitter_values`).
An unresolved key, kind, field, call result, closure input, alias or function-value path remains a possible matching emitter and refuses both caller-proof modes unless source proves its key or kind disjoint (`.github/scripts/database_cost.py#caller_matching_sites`).
A partial literal resolution, shadowed import qualifier or missing `caller_emitters` result is not proof of independence.
Where the timed work takes its URL, connection, pool, store, receiver or callback from a caller, an unresolved occurrence cannot take the sole-service shortcut.
An unresolved classification also remains a gap.
Exact legacy direct-variable entries still apply first.
Spans that are neither selector-dependent nor caller-supplied or unresolved retain their existing service reading.

Caller matching is per occurrence, never a key-wide exemption (`.github/scripts/database_cost.py#caller_variable_server`).
The recorded package, non-empty execution-row id, integer PID, kind, key and complete source-proven database identity must match this execution.
Per-test mode additionally selects by the exact full test name; its input restrictions and cache rejection are unchanged.
A source-bound literal database name or a bound constructor's full prefix-and-random-suffix structure may distinguish paths inside the same test.
A bare test prefix, key, target or timing window cannot.
In per-test mode every compiled competing root-test call site and wrapper must be body-bound and accounted for; indistinguishable paths stay ambiguous.
Repeated `init` functions and blank-variable initializers are checked individually rather than overwriting earlier declarations.
Create and cleanup drop are checked independently.
Only this occurrence's own row can supply the variable's uniquely established service, and conflicting matching proofs give none (`.github/scripts/database_cost.py#variable_service`).
Only pinned source facts are cached, never an occurrence match or selected service.
These accounts are reviewed source evidence tied to exact bound declarations, not flow facts inferred from prose.

An entry with `mode: "closed-wrapper"` uses a separate all-path origin proof instead of per-test and per-call-site origin selectors (`.github/scripts/database_cost.py#caller_closed_holds`).
Its `match` items have database identity and bound `evidence`, but no `test`, `file` or `name` selector.
Each pin's `closed` object maps every listed binary-root directory to its own certificate.
The certificate's `files` is the exact sorted compiled-file membership, checked alongside the ordinary file hashes.
An added root test, helper, import or other compiled file invalidates an incomplete binding.
Dependency-only test files remain excluded, while root initialization and repeated `init` or blank-variable declarations remain in discovery.
No package name, import, wrapper list or whole-file hash establishes exclusivity.

Each certificate has `wrappers`, `connections`, `operations` and `pools`, plus optional `fields`, `carriers`, `carrier_operations` and `unreachable` accounts.
Every protected `wrappers` item names its bound `file` and `name`, gives `connection`, `no_redirect` and declaration `evidence`, and accounts for its complete non-plumbing `parameters`.
Each parameter account has its exact parsed `name` and `type`, `scope` (`operation-independent` or `returned-dsn-only`), `use`, `not_connection`, `no_redirect` and bound `evidence`.
Connection-supplying or unresolved types and callbacks refuse.
No caller input may influence the proved operation's connection expressions.
The reader derives reverse references from every matching emitter and stops only at these individually proved functions.
A direct bypass, alternate emitter or unresolved reference must independently prove the same origin or refuse; a root-test name cannot bypass this walk.
An `unreachable` account names an individually bound free function with no incoming call or function-value reference in the complete compiled context (`.github/scripts/database_cost.py#caller_unreachable`).
It must be encountered by reverse traversal, and cannot be an emitter, method, initializer, `main`, `init`, test, benchmark, fuzz target or example.
Cgo, unsafe, native C/header/assembly/object/SWIG files, export directives or incomplete source membership prevent this exclusion.
A new caller or function value invalidates the account; an unrelated unused declaration cannot be listed.

The `connections` array is a source-positioned value graph, not a package-to-variable map (`.github/scripts/database_cost.py#caller_closed_connections`).
Each node has a unique `id`, bound `file` and `name`, actual `value`, exact `expression`, source-character `offset`, `role`, upstream `inputs`, `no_redirect` and declaration `evidence`.
A value is an assigned name, `return` for a returned expression, or the exact inline expression.
The supported roles are `variable`, `parameter`, `derive`, `connection`, `capture`, `call` and `once`.
A `variable` root must actually read the resolved environment variable through the standard-library `os` import.
Every other node must use its upstream values or a bound factory's actual return; every repository factory and transformation needs that return path.
A `parameter` node's `bindings` enumerate every actual reference in its scope as `file`, `name`, source-character `offset` and upstream `input`.
The actual argument or receiver must equal that upstream value in its own caller.
Missing arguments, function-value escape, cycles, unaccounted writes and address-taking refuse.
An accompanying variable-derived URL cannot establish the origin of an unrelated pool.
A forward transformation may give its nodes an `at` coordinate naming the exact consuming factory call.
That scope must lead to a returned value consumed at that same edge; unused or mismatched scopes refuse.
Forward coordinates cannot narrow the independently derived emitter/reference closure or hide another reverse origin.
Call edges use source positions, including when two calls have identical arguments (`.github/scripts/database_cost.py#caller_calls`).
Nested returned expressions discharge only their exact source intervals; their own factory returns and actual arguments remain checked.
Factory connection formals come from bound source, so a diagnostic database name does not become a server input.
Established graph values discharge their local aliases; every residual unbound alias or input still keeps its conservative taint.

Optional `fields` accounts name the bound carrier type by `file` and `name`, its `field`, permitted returned-construction `initializers` by graph node id, and bound `evidence`.
They exactly cover dotted connection values and every field of a separately accounted carrier.
The declaring package's compiled field writes, composite initializers and address-taking must be inside those returned constructions.
Ownership comes from resolved imports, signatures and local or package-variable constructions, not field spelling.
An unrelated source-resolved type's same-named field is not a write to this carrier; unknown ownership refuses.
Exported fields, including an embedded connection, require an unexported, non-exposed carrier type with its own account.
Each `carriers` item names that structure, its exact returned `constructors` and bound declaration evidence (`.github/scripts/database_cost.py#caller_carriers`).
Connection nodes carrying that structure name it with `carrier: {file, name}`.
Every compiled type occurrence and carrier-valued local must remain in the bound signatures, constructions, field reads, method calls and actual arguments.
Foreign, keyless, zero or `new` constructions, type aliases, aggregate or exported-signature exposure, conversions, mutable captures and escapes refuse.
Optional `carrier_operations` can prove nonselected carrier-field arguments, using the same bound recorder sites, actual connections, call closure, nonescape and capture checks as selected operations.
Each auxiliary account must have a nonselected kind and supply a needed field-argument use not already proved by graph bindings or selected operations.
Mismatched, duplicate or unused accounts and foreign or mutable carriers refuse.
Auxiliary receiver coverage is discarded: it grants no selected key, kind, statement coverage, occurrence attribution or source admission.
This lets a single-kind entry account for the other kind's actual carrier uses without selecting that work.
The shared `go_field_writes` reader uses balanced tokens to distinguish call-argument and return-value reads from tuple-assignment targets.
Indexed and nested targets, compound assignments and address-taking still refuse; an enclosing call cannot hide a write inside a nested function literal.
An unresolved comma context is not a read proof.
Explicit and newline-inserted semicolons separate statements, so an earlier assignment cannot establish a current right-hand-side read.
Each `pools` item names its `once` graph `node` and gives bound `evidence` and `lifetime`, `captured` and `no_escape` accounts.
Only a private package variable actually initialized with the resolved `sync.OnceValues` zero-argument closure can use this lifetime proof.
Every returned construction alternative must lead to the proved variable, and every compiled reference must invoke that same private closure directly from bound source.
Aliases, assignments, configurators, function-value escapes and foreign actual pool origins refuse.
The complete setter search still applies throughout the process.
Cache presence alone grants nothing and does not relax per-test cache rejection.

Each `operations` item has bound `file` and `name`, recorder source-character `offset`, exact `kind`, a `connection` graph node, statement-receiver `uses`, boolean `ownerless`, `statements`, `cleanup`, `no_redirect` and declaration `evidence`.
A use is an exact receiver offset, or `{node, offset}` for a source-bound graph ancestor.
An operation may delegate work through nested `delegates`, each naming the bound callee, exact call offset, formal-to-input `bindings`, optional `span` formal, its own `uses` and `delegates`, and evidence (`.github/scripts/database_cost.py#caller_operation_work`).
Arguments must be the actual connection values and span, or `nil` for unrecorded work still inside the interval.
Delegated formals cannot be reassigned, shadowed, addressed or captured by an escaping closure.
Every other interval call needs a complete bound statement-free helper closure; an arbitrary external import, receiver, shadowed builtin or type name, function value or unfamiliar method name supplies no such proof.
Resolved nonstatement APIs and resolved standard-library `testing`/`context` plumbing calls are permitted without a direct repository callee body only when their implicit dispatch paths are also proved: formatting and `errors` calls (`fmt`, plumbing formatters, `errors.Is`, `errors.As`, `errors.Unwrap`, `builtin.Error`), `context.With*` wrappers and dynamic interface receivers (`testing.TB`, `context.Context`) require every reachable compiled repository method to be bound and statement-free unless every formatting operand is provably a literal or basic non-error builtin value.
Plumbing callback arguments (`Cleanup`, `Run`, `RunParallel`, `Fuzz`) must be function literals, with synchronous callback bodies kept inside the interval; `pgx` `Close` requires a concrete declared `pgx.Conn` receiver, and `pgx` `Scan` accepts only `&x` destinations of provably basic non-error builtin types.
External callback-taking APIs such as `strings.TrimLeftFunc` still require their actual resolved callback.
The list covers every matching recorder site and kind, and all actual statement/acquisition receivers in each emitter and carried helper, with nonempty covered work per operation.
Registered cleanup bodies are later operations and cannot supply a create's covered work.
Create and captured cleanup DROP need their own operation accounts.
Closed mode derives `proof.cleanup.captured` from source: `same-connection` for an immutable captured connection, `reacquired-same-origin` for an independent acquisition from immutable captured inputs, or `operation-local` for a drop outside registered cleanup (`.github/scripts/database_cost.py#caller_closed_cleanup`).
Both captured forms reject writes or shadows after cleanup registration, including single-kind entries.
A create-only certificate keeps the `same-connection` marker without claiming a drop; per-test mode still requires that unchanged marker.
Returned-DSN options may be harmless for these admin operations only when the bound connection graph and operation order establish that fact.
They grant no attribution to later store or migration work on the returned DSN.
An empty recorded test is permitted only where every possible operation of that kind has a legitimately absent owner, proved by a literal `nil` through all actual arguments (`.github/scripts/database_cost.py#caller_ownerless`).
A nonempty test retains its full recorded value without selecting a root-test origin.
The ordinary execution, package, PID, `exec_row`, database-identity, request and lifetime rules still apply.
The reader resolves `variable_service` on that occurrence's own row only; conflicting or unestablished matching proofs stay ambiguous.
Explicit and established own-server identities retain precedence.
The schema admits no source entry, zero or measuring-tool self-test, and the table's caller array remains empty.

Fourth, a Go target of a listed package that a job runs with no test database and no wrapper, in a job that keeps no go test events, reads its package's row of that job from its Bazel result's `test.xml` ("unset job"), when an `unset_jobs` entry naming the job and the target shows three things at the run's pin.
The job's workflow sets none of the variables of the pinned wrapper's list (`.github/scripts/go-cpu-exec.py#PG_VARS`), the binary's database helpers skip without them, and the binary starts no PostgreSQL of its own.
The entry names the job as the jobs API names it, the Bazel target and the package directory, gives each reading in words, and binds by SHA-256, for each pin, the job's workflow file and each test file (`files`) and helper body (`bodies`) a reading cites (`.github/scripts/database_cost.py#unset_differs`).
The reader checks the first reading itself too, from the job's plan at the run's pin: a job whose workflow's env, job or step (its env, `run` or `with`, a Bazel step's flags among them) names one of those variables, or that has a Postgres service, refuses the entry, and a lack names the variable or the service (`.github/scripts/database_cost.py#unset_refusal`).
Where the entry holds, each Bazel result of the target that is no cache hit gives the row its figures from its `test.xml` (`.github/scripts/database_cost.py#xml_figures`).
Its tests passed, failed and skipped are the top-level cases by outcome, a `<failure>` or `<error>` child a failure and a `<skipped>` child a skip, and its subtests are the cases whose name holds a `/`, each name counted once.
Its elapsed s is the BEP result's own attempt duration, or, only where the result gives none, the span of the suites of its `test.xml`, from the earliest suite's timestamp to the latest suite's end.
Every clone, template, seed, migration, drop and checkpoint figure, the servers, the database wall seconds, the other binaries and their requests and the counter read windows are 0, and the server deltas are what a binary with no server gives.
A cache hit, and a `test.xml` that is missing, does not parse, holds a suite whose counts are not its cases, or whose failed cases disagree with the result's status, read `not read: <reason>`, never 0.
The row is given only where an entry names a target of the package in that job (`.github/scripts/database_cost.py#unset_reads`).
Each other target of the package there reads `not read`, naming why: no entry names the job and target, its plan refuses the entry, the entry names no pin of the run, or the hash of a path it binds differs.
A job's missing go-test-events artifact is no lack where every result of every Go target of a listed package it ran is read so (`.github/scripts/database_cost_bazel.py#job_gaps`).
Those source-proved zero rows consume no peer timeline or request evidence; this is not a general exemption for unlisted binaries.
An unlisted peer still needs every observation that a listed package's overlap or checkpoint-request figure reads.
The method names each job whose rows come from a `test.xml`, and whether its missing artifact stays a lack.
Fifth, a create span that names no server, of a build that a rename turns into a final name, is on the server of the test that owns that final name ("build owner"), when a `build_owners` entry shows three things at the run's pin.
The helper that made the build renames it to that final name, with its bodies bound by hash and holding the create and rename keys as string literals (`.github/scripts/database_cost.py#build_holds`).
In the same binary, a test-owned span of that final name after the build's create establishes its server.
No other server holds a database of that final name within the binary's run window: every observation of that final name in the window, and any prior un-dropped lifetime of it in the job, must lie on that same server (`.github/scripts/database_cost.py#holds_final_in_window`).
Only a drop statement that the reader reads as successful, with no gap in its outcome or interval (`.github/scripts/database_cost.py#statement_operations`), ends such a prior lifetime: an inconsistent, malformed or missing outcome or interval leaves it possibly held, and the create stays a gap.
The build create and its successful rename both receive that server so the build's lifetime moves to the final name (`.github/scripts/database_cost.py#build_owner_servers`).
Otherwise the create stays a gap.
For a serverless renamed-build create, the single-service fallback applies only when complete own-server coverage and timing prove that no own server could host the create throughout its possible operation interval (`.github/scripts/database_cost.py#server_of_spans`).
An entry names each pin it holds at with the hashes derived from that pin's own Git objects, and a run, by its jobs' `head_sha`, is checked only against its own pin's.
Its bound files, and the search, are read at that pin alone (`.github/scripts/database_cost.py#pin_source`): the pin's Git objects where the git repository at `--repo` holds that commit, else the plain tree at `--repo` only where every run the invocation reads (`--into`, `--second`, each `--before` and `--after`) has that one `head_sha`.
So a caller passes as `--repo` a git repository that holds each pin's commit, or, for an invocation whose runs are all of one pin, that pin's own tree.
An invocation that reads runs of two pins with a plain tree gets no reading from the table: the T1 whole-trial command, which reads `b78cebbc` and `181946b2` with one `--repo`, needs a git repository holding both commits.
The reader reads a pin's Git objects through one `git cat-file --batch` that it keeps open for that repository and exact commit until it exits, and a path that one line of that batch cannot carry through a `git cat-file blob` of its own (`.github/scripts/database_cost.py#pin_blob`).
It keeps no byte of a plain tree: each read reads the tree again.
An entry whose bound hash differs at the run's pin gives nothing, and every case it does not name stays a gap.
The historical entries cover the T1 pins, `b78cebbc` before and `181946b2` after: the `explaintest` binary; the fakes `statementOutcomeAdmin` and `heldDropAdmin`, each tied by its `writes` diagnostic; `storetest`'s server by `DISPATCH_TEST_DATABASE_URL`, for the spans of `storetest.serverTemplate`, `storetest.makeTemplate`, `storetest.clone`, `storetest.invalidTemplate` and `storetest.dropThenForce` in `internal/dispatch/api`'s test binary; and cipher `storetest`'s template build owner, for `cipher.storetest.template` builds renamed by `cipher.storetest.rename` in `internal/cipher/store/storetest`.
The `explaintest` binary entry also covers `83323c43`, where its complete test files, linked source and reachable bodies remain unchanged and satisfy the same no-connection predicate.
Its wrapper row remains part of the job's peer cohort, and the bound reading supplies its zero checkpoint requests (`.github/scripts/database_cost.py#no_server_binary`).
At that pin `testpool` has a separate binary entry: its tests and initialization reach only the bound configuration parsers and sizing helpers, not `NewPool` (`packages/envoy/testpool/testpool_test.go#TestParseConfigParsesWithPgx`).
Its two pgx parser calls use the existing closed parse-only allowance and bind the pin's module-content line in `go.sum`.
The entry does not exempt any connected peer or replace missing request observations elsewhere.
`fixtureenv` has no admitted no-request entry at either pin.
Its `TestIsolatedReachesNoNetworkRemoteWhateverTheRepositoryAllows` starts `httptest.NewServer`, then deliberately removes `GIT_ALLOW_PROTOCOL=file` for a `jj git push` that must reach that server (`packages/daemon/internal/fixtureenv/fixtureenv_test.go#TestIsolatedReachesNoNetworkRemoteWhateverTheRepositoryAllows` at either pin).
Its `TestMain` also reaches external programs through `MustGuard`, `Guard`, `realTools`, `runningBinary` and `runningBinaryContext`; those programs' work is not a source-bound no-connection closure (`packages/daemon/internal/fixtureenv/fixtureenv.go#realTools` at either pin).
Linked initialization includes `testwait`'s `started = time.Now()`, whose call is outside the reader's permitted initialization calls (`packages/daemon/internal/testwait/testwait.go#started` at either pin).
The linked `ompsessions.LeftSettings` initializer also reaches helper functions, including `setLocal`, `leftBy`, `toDefault`, `setConfig`, `byBegin`, `noLonger`, `exempt`, `exemptBetween`, `LeftSetting.on` and `temporary`; a proof must bind that work even though the tests use only the package's constants (`packages/daemon/internal/ompsessions/leftsettings.go#LeftSettings` at either pin).
These are source-proof gaps, not evidence of PostgreSQL requests or of their absence.
The unadmitted `fixtureenv` data is absent from the active table; historical source and diagnostic reports remain separate records, not a compatibility exception.
The daemon's `testdb.go` is another blob at each of those pins, while every body the fake entries bind in it is the same at both.
So are storetest.go, server_template.go and envoy's testdb.go.
Every body the `storetest` entry binds in them is the same at both pins but `createTestDatabase`, `makeTemplate` and `templateConn.makeBuild`, whose create spans name `strategy=wal_log` on the after side, and the entry binds each pin's own hash of those three.
At both pins the search finds the same four setters, each in a `_test.go` file of another package: `os.Clearenv` twice in the daemon's `launcher`, a `Setenv` in `tools/models/internal/runner`, and a child's environment in `storetest`'s own tests.
`api.test` links `storetest`, but a `_test.go` file is compiled only into its own package's test binary, so `api.test` links none of these four files.
At both pins `explaintest` binds its four test files, its two non-test files (`explaintest.go` and `batch.go`) and its 17 reachable JSON-parsing helpers, with identical hashes at both pins; `testpool` holds no entry because its `copy_policy_test.go` reaches `pgxpool.NewWithConfig`, a pool constructor.
At both pins cipher `storetest`'s build-owner entry binds `makeTemplateOn` (same hash at both pins) and `makeBuild` (each pin's own hash, since `181946b2` names `strategy=wal_log`).
No entry names the head of #7215, which holds neither fake.
The table holds no `unset_jobs` entry.
The table holds no `selector_servers` entry, so every span that depends on the selector stays a gap.
The table holds no caller-scoped variable entry, so caller-supplied and unresolved spans without an exact legacy proof remain gaps even on one-service rows.

Other binaries' logical requests use finite L–U bounds on each server and union window.
An operation wholly inside contributes to both bounds; one that straddles an edge contributes only to U.
Each statement counts once across the union, and equal bounds are labelled exact.
No counter records the internal request instant.

The first rows read each execution of `internal/dispatch/api` in `envoy-go-race-api` separately, labelled by Bazel target then share, from its first parallel `cont` to its last matching terminal event.
No row sums them: they run at the same time on separate runners.
The phase details list the API targets the run reached from each share's saved workload.
A target not reached has no phase row.
A reached target with no completed, binary-running execution is `not read: <reason>`.
A share execution whose Bazel target is not read is a gap, never assigned a target.
A run before the Bazel cutover keeps its single API race leg-3 row.
The seed row uses the union of the matching seed envelopes.
The migration row uses complete matching test intervals with attributed setup, CREATE and cleanup DROP envelopes.
The phase tables list each server, each window part, work outside the phase, and the raw untrimmed server counter envelopes separately.
Phase database wall shares are capped per test and use union wall time.
Package and S6 cost shares retain serial work plus parallel work scaled by `min(1, phase wall / parallel elapsed)`.
They include attributed setup and cleanup outside a test's elapsed interval, rather than clipping that work a second time.

`report` keeps historical incomplete records readable and labels their gaps.
In a `Database costs on <job>` table, the row of a job whose run holds no go test events reads `not read: the run holds no go test events of this job` in both its package and its S6 outcome.
The row of a package whose figures in that job are not read gives the reason in its cost cell and keeps the bare S6 outcome `not read`.
`check`, and any comparison that claims measured figures, refuse missing required request, counter or phase evidence.
The cut and whole-suite tables report diagnostic before/after numbers and exact population/source evidence.
They contain no keep/not-kept saving verdict, positive-saving gate or new-crossing gate.

An ordinary diagnostic cut may supply one valid before/after attempt.
Missing second attempts leave blank cells and do not fail `check`.
Record a cut with no timing run in prose as unmeasured, without `--cut`/`--before`/`--after` or invented timing cells.
No run is started only to make such a figure.
Every supplied figure still requires exact heads, runs, attempts, a common main tip, successful complete jobs and preserved test occurrences.
The two-attempt R2 work-selection evidence and matched design-trial records remain required where their rules apply.
In particular, `--trial` and `--wal-trial` retain their two-attempt requirements.

### Candidate evidence and measured trial jobs

`.github/scripts/database_cost.py#trial_jobs` distinguishes jobs that actually ran a listed package from jobs whose evidence a candidate may need.
Every job in the first set stays measured, without a bar filter.
That set includes source-bound `test.xml` readings admitted by `.github/scripts/database_cost.py#unset_reads`, not just executions in go-test-events.
The reader keeps each admitted result's XML cases, elapsed time and unit/leg/target/configuration/run/shard/attempt identity; its occurrence comparisons do not invent events or collapse results.
An unadmitted, cached, incomplete or unread XML result keeps its refusal.
The source-admission table and its zero rules do not change.

Required candidate evidence does not by itself put a no-listed job in the trial's timing sum.
The candidate projection reads the pinned source's native assignments and their resolution failures, canonical saved selection and BEP command identities, and the source-selected Bun rig's Go packages (`.github/scripts/database_cost_bazel.py#trial_candidate`).
A missing events artifact and a configured unlisted Go target establish no listed-package execution.
Unknown selection remains required and refused.
The indirect Go rig keeps its actual Bazel JUnit evidence, every package requirement and every batch requirement.
A canonical empty leg with no server, native run step, recorded execution, row or span need not invent CPU, live or database records.
Neither a build label, a list command nor an absent workflow service proves that no database startup work occurred.

A no-listed job can still matter through package, helper, workflow or service changes.
In a whole-suite trial, `.github/scripts/database_cost.py#measure_cuts` compares pinned service and database settings across the before and after heads (`.github/scripts/database_cost.py#job_service_settings`, `.github/scripts/database_cost.py#service_changed_jobs`) without adding a recording field.
Where relevance is unproved, the candidate retains the same required outcome, source, timing, workload and restore evidence as a concretely service-changed job.
A missing or skipped required candidate on another supplied attempt refuses the comparison; it does not disappear or enter the measured listed-package timing sum.
Only a proved-irrelevant gate can ignore an unrelated red job.
Database and WAL evidence is required where a figure consumes it; a producer step alone establishes no consumer.
The existing global evidence checks remain unchanged.
Candidate evidence retention is separate from the rule that keeps suites affected through workflow or service settings.
The global report and `check` still keep the whole cohort, costs, times and lack reasons, including those no supplied cut reads.
Without cut arguments a diagnostic establishes no completed cut-table comparison.

`database_cost.py report` and `check` read each job log a line at a time, and `report` writes its document and its `--detail` file a line at a time.
Only what a log reader parses stays in memory: `.github/scripts/database_cost.py#log_groups` keeps the log's step groups, `.github/scripts/database_cost.py#parse_case_lines` the skip counter's cases and `.github/scripts/database_cost.py#read_checkout` the checked-out commit and the first merge's target parent.
`report` and `check` still build the lines of every rendered table in memory, and `report` writes them only after the whole document is built.
So neither command holds a whole job log as one string, and `report` never joins the document or the detail file into one string.
This does not cap either command's total memory.
`check` still reads `--doc` and `--detail` whole.
`collect` still fetches each whole job log as one string through `.github/scripts/go_cpu_record.py#read_log` and writes it whole to `job-<id>.log`.

## Full population and reporting cohort

`--users` may be a filtered reporting cohort, so a peer missing from it is not proved database-free.
For each trial pin, the operator can supply `--full-users <source-head-sha> <file>`, using the existing complete `database-users.sh --rule` output.
Repeat the flag for different source heads in a paired record, and give `check` the same inputs.
The reader does not run an inventory generator, Go or a database.
It records each file's computed digest, stated source head and operator-provided completeness.
It does not claim to verify generation, source ancestry or completeness.
Zero-request inference applies only to jobs whose head metadata matches the supplied head, within the existing generator's declared module scope.
A known non-user with a wrapper server observation can contribute zero logical requests without an open span, while still counting as an overlapping binary.
An actual user missing recorder evidence, a missing wrapper row or an omitted `postgres` field remains unknown.
Without a full-population input, the previous conservative behavior remains.

## Captured CPU input provenance

The following header is preserved verbatim from `.github/scripts/go_cpu_record.test.sh` (lines 1–190).
Its case names and commands describe that source's captured and constructed inputs, not current checks or passing evidence.

```bash
#!/usr/bin/env bash
# Tests for `go_cpu_record.py`, the reader of the envoy-go jobs' wall times over several runs of
# one commit and of the factors that may account for their spread. `spread` refuses fewer than
# five runs, runs of more than one commit and a run whose attempt is not 1; otherwise it prints,
# for each counted job, its successful job-runs' n, min, median and max and the spread (max −
# min) ÷ median, with the job ids of its min and its max, then each job-run's id, conclusion and
# wall, `completed_at − started_at`, and exits 1 naming each job with fewer than five successful
# job-runs. `factors` prints one row per job-run with the factors the jobs API, the job's log and
# the CPU rows of its artifact give, UNKNOWN where they give none, and the decision rule's
# statistics and verdict for each branch. `cpu` prints each Go job's CPU seconds by package from
# the rows of its artifact, and holds the job's total to its log's `go-cpu job:` line; `coverage`
# holds each package a Go job's events show running a test binary to having a row. `rule` runs
# the decision rule over a table given as a file, and `postgres-packages` splits the package
# directories under a root into those whose tests use Postgres and the others.
# `cpu --by-invocation` matches each binary's row to its test invocation; `gain` compares
# job and invocation walls with a reference. `roundtrips` matches those invocations to Postgres
# timing and checks the delay controls. `kept` compares Go executions and shell verdicts across
# runs, and `bars` checks the time limits for packages and leaf tests.
#
# The reader reads GitHub only through gh. Here gh is a stand-in on PATH that answers `gh api`
# from fixture files by the URL's path and query, and `gh run download <run> -R
# cybermonklabs/legion -n <name> -D <dir>` by copying the fixture artifact of that name into
# <dir>, and logs each call. A log read without --allow-escape-sequences gets the refusal gh
# itself prints for a job log, and a download of a name no fixture artifact has gets gh's `no
# artifact matches any of the names or patterns provided` and exit 1 (both read from the real gh
# 2.98.0); any call that is not one of the reader's four reads is refused with exit 1 and a
# message, so an unexpected call fails the case that made it. Nothing here reaches the network.
#
# The fixtures under testdata/go-cpu/ were captured from runs of ci.yaml on 2026-11-28:
#
#   run-<id>.json
#       gh api repos/cybermonklabs/legion/actions/runs/<id> | jq -c '{id, name, head_sha,
#       head_branch, event, status, conclusion, run_attempt, created_at, run_started_at,
#       updated_at}'
#     for six same-head runs 46040397906, 46040403701, 46040410283, 46040421210, 46040426159
#     and 46040431439 (head 09bf0bc6aa0a, attempt 1); for run 46084080784, a merge-group run of
#     main's 91e57a4886cb; and for run 46131638614, this pull request's first CI run (head
#     3f0944fad455, attempt 1), whose Go jobs kept the first CPU record.
#   jobs-<id>-p<n>.json
#       gh api 'repos/cybermonklabs/legion/actions/runs/<id>/attempts/1/jobs?per_page=100&page=<n>'
#       | jq -c '{total_count, jobs: [.jobs[] | {id, run_id, run_attempt, name, status,
#       conclusion, created_at, started_at, completed_at, runner_name} + (if (.name |
#       test("^envoy-go / |^envoy-go-checks / ")) then {steps: [.steps[]? | {name, number,
#       status, conclusion, started_at, completed_at}]} else {steps: []} end)]}'
#     For each of the six runs, the fixtures hold 111 jobs: 100 on page 1 and 11 on page 2.
#     Run 46131638614's 68 jobs fit on one captured page.
#     The stand-in serves the captured jobs 30 to a page, as the reader asks: four pages for
#     each of the six runs and three for run 46131638614.
#     The fixtures still hold `envoy-go / envoy-go`; the reader ignores it.
#     Only the envoy-go lane's jobs keep their steps, to keep the fixtures small; every other job
#     has an empty list. Run 46084080784's jobs are not kept: `spread` refuses its set before it
#     reads any run's jobs.
#   log-<job id>.excerpt.txt
#       gh api --allow-escape-sequences repos/cybermonklabs/legion/actions/jobs/<job id>/logs
#       | tr -d '\033' | grep -E '^.{29}(go-cpu |Region: |Worker ID: |Version: |Image: |Cache hit
#       for restore-key: |Cache restored from key: |Cache not found for input keys|Cache Size: )'
#     (the grep's pattern is one line), the lines the reader parses, for job 140647302858, leg 2
#     of run 46040397906 (Region centralus, a restore-key hit of the build cache), and for job
#     140585658657, a probe job of another workflow's run (Region northcentralus), which restores
#     no cache, so its excerpt holds the Set up job lines alone. Neither job printed a `go-cpu`
#     line: both ran before the CPU record. And for six jobs of run 46131638614: leg 5
#     (140938293835), leg 2 (140938293813), the skip counter (140938293829), alone (140938293806),
#     race-impossible (140938293848), which go-cpu.test.sh's R4 reads, and envoy-go-checks
#     (140938293854), which prints a runner and a usage line and no job line. The job line of each
#     of the first four is rewritten by hand to the sums of the rows its artifact below keeps
#     (binaries, nested, runs, user, sys, cpu and wall, added up as go-cpu-runner.py's job line
#     adds them), so that a job's total in its log is that of its cut artifact; their real cpu= are
#     138.39, 270.29, 13.59 and 84.10. Every other line is as captured.
#   log-miss.hand-made.txt
#     written by hand, not captured: the Set up job lines and the line actions/cache prints when
#     it finds no entry for any of its keys, since neither captured job missed.
#   go-test-events-<job id>/
#       gh run download 46131638614 -R cybermonklabs/legion -n go-test-events-<job id> -D <dir>
#     the artifacts of the same four Go jobs of run 46131638614, cut: cpu/runner/ whole but for
#     sampler.pid, which the repository's .gitignore keeps out (*.pid) and nothing here reads, and
#     of the rows in cpu/ those whose ids end in these pids, each class the job holds:
#       leg 5          3113 (run) and the test rows of internal/pgmigrate (3560), loadtest (3620),
#                      internal/pglisten (10448), internal/dispatch/asof (10675) and
#                      internal/testpg/testdb (12085), whose tests use Postgres, and of
#                      internal/testnats (3553), internal/cistore (3629), clitest (5951) and
#                      internal/bus/kvrecords (11099), whose tests do not
#       leg 2          3110 (run), the test row of cmd/cipher (3615) with its two nested rows
#                      (24090 and 24174), the run's only nested rows, and that of
#                      internal/cipher/api (3652)
#       skip counter   9040 (list) and 7905 (outside), both of internal/dispatch/api, 2963 (run),
#                      and the test rows of internal/cipher/api (3135 and 3574), cmd/cipher
#                      (3134), cmd/dispatch-route-adopt (17229) and internal/dispatch/api (4523),
#                      a control run of the database-skips harness, which keeps no events
#       alone          3218 (run) and the test rows of cmd/cipher (3508), internal/cistore (4571),
#                      internal/cipher/natscallout (6072) and internal/dispatch/docs (7153)
#     Run 46131638614 kept no events, so beside cpu/ each holds the events of the same job of
#     run 46131305951, whose jobs ran the same packages:
#       gh run download 46131305951 -R cybermonklabs/legion -n go-test-events-<job id> -D <dir>
#     for leg 5 (140937008585), leg 2 (140937008517), the skip counter (140937008472) and alone
#     (140937008441), each file under its own name, cut to the packages of the rows kept: of each,
#     its package-level events and those of the first two top-level tests it ran, with their
#     subtests, but for the tests' outputs, which say nothing of the package and cite test files
#     by line, which ci_citations.py refuses under .github/; and each build event of the package's
#     test binary (alone's internal/dispatch/docs.test prints one and still runs). Leg 5's keeps
#     internal/testpg, a package with no test files, too. Its hand-made-build-failed.jsonl is
#     written by hand, not captured: internal/webhook failing to build, in the shapes go 1.27.3's
#     `go test -json` printed for a package that failed to build here, since no captured run failed
#     to build one; the file its compiler error names, handmade.go, is no file of the repository.
#   lscpu-140585658657.txt, raw-runner-facts-140938293854.txt, cpu-stat-140938293848/
#     read by go-cpu.test.sh alone, whose header says how each was captured.
#
# The stand-in serves the first excerpt as its own job's log, the second as the log of leg 2 of
# run 46040403701 and the hand-made one as that of leg 2 of run 46040410283, so that one set of
# runs holds all three, and answers every other job's log as gh answers a log GitHub does not
# hold, `gh: Not Found (HTTP 404)`. It serves run 46131638614's excerpts as their own jobs' logs,
# and its artifacts as their own; the six same-head runs have none.
#
# The cases of `cpu` (P1-P4) and `coverage` (C1-C4) read run 46131638614 with its jobs page cut to
# the four Go jobs whose artifacts are kept, so that every Go job it holds has one, and P2 reads
# it whole. F3 and the applied F5 read it as one of five runs of its commit, since `factors`
# refuses fewer: the other four, 9000000001 to 9000000004, are made up here as copies of it, each
# job id raised by 10^12 for each place the run stands after the first, and each serves leg 5's
# artifact as its own. The copy in the second run has the wall_s of its rows of the Postgres
# packages raised by half, by hand and their CPU left as it was, as a wait on Postgres would.
# These cases use a fixture with five Postgres packages and four others in leg 5.
# F5's package check and the roundtrips and invocation CPU cases use a separate fixture below.
#
# The roundtrips cases serve separate jobs pages for `jobs?filter=all&per_page=30&page=<n>`.
# roundtrips-walls.hand-made.tsv supplies the invocation, plain, half-delay and both full-delay
# package walls (s), and plain localhost load (µs) for the constructed leg-2 artifacts.
# The constructed runs use the delay lines from the captured race-impossible logs.
#
# roundtrips-captured.tar.xz holds the nine instrumented runs of 66fc8ed92b9e, all with
# every-job=true (ids and modes in R5). The pages keep every attempt of the nine Go jobs and
# the old aggregator, which the reader ignores, and only the chosen execution's steps.
# From each downloaded go-test-events-<id> artifact, the archive keeps selected test/outside
# CPU rows, their package events, and each invocation's first and last timed event (time and
# action only if the package is not kept); the default skip counter keeps one nested control excerpt.
# The serial, batch, sleep and mixed bursts are whole. Concurrent keeps nearest ranks at 2.5%
# intervals, including p50 and p90. Load keeps every 25th point within 15 s of a kept CPU window,
# both neighbors of an empty window, short windows whole and nearest ranks at 2.5% intervals
# plus ERR in long windows. The default leg 2, race and skip counter keep whole load windows.
# Logs keep only the delay lines; the 500us request's 499us spelling is as captured.
# go-test-events-143392737792 (artifact 15592459726) and go-test-events-143385521417 are from
# runs 46861406433 and 46858948632, respectively, via gh run download by artifact name.
# They predate the probe and are unchanged (the ignored sampler.pid is not tracked).
# jobs-skip-history.excerpt.json keeps the relevant steps' start and end from `gh api
# repos/cybermonklabs/legion/actions/jobs/<job id>` of those two successful jobs.
#
# The K cases use the same whole CPU rows and top-level events of jobs 143392737792 and
# 143385521417. `jobs-46861406433-p1.json` and `jobs-46858948632-p1.json` are the runs' complete
# jobs pages from `jobs?filter=latest&per_page=100&page=1`, trimmed to the fields listed above.
# The fixture run 46936024858's `jobs?filter=latest` returned no jobs while its rerun was queued.
# Its `jobs?filter=all` pages listed exactly one attempt of each captured job, both successful:
# skip counter 143658482325 and race-impossible 143658482553. Its envoy-go excerpt keeps those
# jobs and the skip counter's steps. `gh run download` as above kept skip's CPU rows and
# `controls/database-skips.test.sh/` whole and race's two API CPU rows. Both keep just the first
# and last timed events and package ends of their relevant top-level events files, and no pg/.
# The two historical and two fixture-run log excerpts keep only `go-cpu job:`.
#
# `kept-jobs.excerpt.json`: fields from `gh api --paginate .../jobs?filter=latest&per_page=30`
# and `.../attempts/1/jobs?per_page=30`, selected to the jobs below and their upload/pool steps.
# Each source job and its latest attempt concluded `success`. A failed-jobs rerun reports
# carried-over jobs under new ids without rerunning them; those artifacts keep the original ids.
# `kept-go-test-events-<job>/`: `gh run download` as above, keeping named top-level JSONL files
# and dropping output events and unrelated packages/tests. It reuses 143658482325's whole
# `controls/` from the K fixture above. In both skip counter captures' `controls/` trees, the
# `output` events of a test (a `Test` field) whose text cites a `_test.go` file by a line number
# are dropped: no case reads a test's own output, and ci_citations.py refuses such a citation in
# any text file under .github/.
#   46936024858, attempt 1: leg 2 143658482392 (two proxy tests, both protocols, and a cmd/cipher
#     test); race-api leg 1
#     143658483116 (as-of message test); race-docs leg 1 143658483115 (one test);
#     race leg 6 143658484030 (one test in each of its three forced-order files);
#     skip counter 143658482325 (one backend-count test); natslive 143658482497
#     (internal/testnats); dispatch-memory 143658483479 (a pass and a skip);
#     race-impossible 143658482553 (both API invocations).
#   46936033300, attempt 1: race-docs leg 1 143658822814, race leg 6 143658823241 and skip
#     counter 143658820420, cut like their partners.
#   46936033300, attempt 2: leg 2 143701407113, race-api leg 1 143701409640 and natslive
#     143701406261, cut like their partners. API route cases hold different real message UUIDs.
#   46921923837 and 46937290789, attempt 1: dispatch-two-builds-same 143608306400 and
#     dispatch-two-builds 143670203053, respectively (cmd/dispatch, the same-build pair).
# `log-<job>.kept.excerpt.txt`: `gh api --allow-escape-sequences .../jobs/<job>/logs` as above:
#   both natslive jobs' callout step header and six verdicts; both skip counters' harness and
#   backend-count step headers and verdicts; both race leg 6 jobs' forced-order harness header and
#   verdicts; 46936024858's attempt-2 `test` job 143703254466, only the `go_cpu_record.test.sh`
#   and `ci-router-outputs.test.sh` pool group boundaries, case headings and verdict lines.
#
# `bars` reuses the leg 2 and leg 5 events above (228.322 s package pass and `[no test files]`
# package skip), and the `kept` capture of the as-of message test in job 143658483116.
#
# Everything is written under $TMPDIR (mktemp -d honours it), never /tmp by name.
#
# Run from anywhere: .github/scripts/go_cpu_record.test.sh
```

## Captured inventory input provenance

The 40 files under `bazel/testdata/coverage-list/` remain captured evidence, not current self-tests or passing results.
The capture note is preserved verbatim below; its paths are relative to `bazel/`.

```text
# The fixtures under testdata/coverage-list/ (not testdata/coverage/, a name .gitignore leaves out)
# are captured from the real systems and trimmed (no file over 100 KB; each file's lines are the
# captured ones, a subset):
#   run/  a merge-group run of ci.yaml before Bazel chose the jobs' work:
#         jobs-steps.json   `gh api 'repos/cybermonklabs/legion/actions/runs/46755317678/jobs?
#                           filter=latest&per_page=100' --paginate`, six of its jobs' objects whole,
#                           split over two pages as --paginate writes them;
#         go-test-events-*  `gh run download 46755317678 -p 'go-test-events-*'`: envoy-smoke's
#                           container-smoke.jsonl whole, and envoy-infra-build's race-unit file
#                           cut to the events of two packages;
#         bun-test-reports-*  `-p 'bun-test-reports-*'`: two reports of test / test with their
#                           .run and .exit, and one of envoy-session-stall from a package's
#                           directory;
#         harness-times-*   `-p 'harness-times-*'`: test / test's pool, its .name, .exit, .seconds
#                           and judged;
#         unittest-step.log.txt, lake-step.log.txt  `gh run view --job <id> --log`, the unittest
#                           step of test / test and the lake build step of airlock-lean (record
#                           below names them *.log again, as --from-run reads them).
#   daily/  the first scheduled run of ci.yaml, 47174138196: the records of the tests
#         a run's artifacts alone leave out or mislabel:
#         jobs-steps.json   as run/'s, five jobs' objects whole over two pages;
#         go-test-events-144511173294/forced-order-XzdmfR.jsonl  envoy-go-race (leg 6)'s
#                           forced-order.sh run (-tags odatrace -race), whole;
#         bun-test-reports-144511173324/  envoy-client's reports test.xml (two of its files) and
#                           long.xml (one), with their .run and .exit;
#         step-models-chain.log.txt  its `go test -tags e2e` step, which writes no events file;
#         envoy-client.log.txt  its step of the two bun_test_run.py runs, with the headers of the
#                           reports' files and of transport-input-types.test.ts, which holds no
#                           test case and so no report names;
#         envoy-e2e-local.log.txt, envoy-go-checks.log.txt  steps that run a harness by its path,
#                           and one that only names one, as a harness pool's arguments.
#   bep/  a pull-request run (`gh run download 47158748266 -p 'bazel-bep-text-checks-*'`): the
#         two legs of text-checks, each bep.json cut to its started event, its
#         canonical command line and its testResult events (the text-checks leg's for six of its
#         targets); units.json, text-checks' units as `bazel/bazel-select.sh units` printed them;
#         query.jsonl, `bazel query --output=streamed_jsonproto` of those targets at the head, each
#         rule cut to its name, rule class, srcs, data and args.
```

## Current CI-filter protections

The protection harness runs the real `.github/scripts/check-workflow-files.sh` CLI and `.github/scripts/ci_workflow_rules.py#check`.
Rule 19 checks the results workflow even when the router's changes job is absent.
It holds triggers, caller population, report identity, runner declarations, permissions, secret and ID-token access, private configuration, tailnet actions, cache saves and report-before-save order to their current contracts.
Rule 18 holds reporting jobs to the listed Go-test commands.
The passing workflow and caller controls and each isolated refusal remain in `.github/scripts/ci-workflow-rules.test.sh#results_refused`, `.github/scripts/ci-workflow-rules.test.sh#caller_refused` and `.github/scripts/ci-workflow-rules.test.sh#refused_in`.
The structured duplicate-key diagnostic retains its identical nested filters case in `.github/scripts/check-workflow-files.test.sh#filters-step-repeated`.
The existing Bazel declarations remain `.github/scripts/BUILD.bazel#check_workflow_files_test` and `.github/scripts/BUILD.bazel#ci_workflow_rules_test`.
These describe assertions, not a passing CI execution.

