# What each Go job of a Postgres-backed package measures

This note holds the derivations of the database cost measurement that every job running a database-using Go package shares: the `go-cpu-exec.py` wrapper and its `pg-counters` readings of each test binary, and the two readings of each job's own Postgres service around its tests.
Each wrapped job's `# why:` lines point here, and `.github/scripts/database_cost.py` reads what these steps write.

## The CPU time of each envoy-go test binary

Every CI job that runs a database-using Go package (`envoy-go`, `envoy-go-race`, `envoy-go-race-api`, `envoy-go-race-docs`, `envoy-go-claim-model`, `broker-multiprocess`, `dispatch-memory`, `dispatch-multiprocess`, `dispatch-two-builds`, `daemon-go`, `step-models-chain` and `pi-legion`) runs its Go test binaries through `.github/scripts/go-cpu-exec.py`.
The wrapper writes one JSON row for each binary: its package's directory, its pid, its wall seconds, its user and system CPU seconds and, for a test binary whose environment names a Postgres server, that server's checkpoint counters before and after the binary.

Each job's workflow-level or job-level `env:` sets GOFLAGS to `-exec=${{ github.workspace }}/.github/scripts/go-cpu-exec.py`.
`pi-legion` sets no GOFLAGS: where `LABEL_TEXTS_EVENTS` is set, `packages/pi-legion/scripts/skill-scenarios/label-texts.sh#run_test` runs each daemon test binary through `go tool test2json` and the wrapper itself, and `packages/pi-legion/scripts/skill-scenarios/rig.sh#label_texts` sets that variable on a runner.
`label-texts.sh` writes a batch's name to `$RUNNER_TEMP/label-texts-batches`, one line per batch, before each test binary it runs for that batch with `LABEL_TEXTS_EVENTS` set.
The `pi-legion` job's step "See whether a label-texts run kept go test events" runs `.github/scripts/label-texts-kept.sh`, which decides from those markers alone whether the job checks and uploads the events.
With no batch marked it gives `kept=false`, and the job keeps nothing.
With a batch marked and no `$RUNNER_TEMP/go-test-events` directory it fails the step, naming each marked batch, since that batch meant to keep events and the job lost them.
With a batch marked and the directory there it gives `kept=true`, and the job's check and upload run.
go applies a GOFLAGS entry only to a command that takes the flag: `go test` and `go run` take `-exec` and run each binary through the wrapper, and `go vet`, `go list`, `go build` and `go env` ignore it (go-cpu.test.sh's W12 holds this of go test, go run, go vet and go list).
So that one line reaches every go test of those jobs, among them those the skip counter runs (`packages/envoy/scripts/database-skips.sh`), those the store-form count runs (`packages/envoy/scripts/backend-count.sh`) and those the skip counter's own test runs (`packages/envoy/scripts/database-skips.test.sh`), and no go test line changes: the pins of `.github/ci-gates/envoy-go.py` and the hashes `.github/scripts/audited_scripts.py` keeps of the audited scripts stay as they are.
The wrapper runs the binary unchanged, writes one JSON row for it into `$RUNNER_TEMP/go-test-events/cpu/`, then exits as the binary did.
Its header says what it passes on and what a row holds.

Each job builds `pg-counters` from `packages/envoy/testdbcost/pgcounters` into `$RUNNER_TEMP/pg-counters` before its tests, in its step `Build pg-counters for <job>`.
The wrapper runs the first of `$GO_CPU_PG_COUNTERS` and `$RUNNER_TEMP/pg-counters` that is an executable file.
`database-skips.test.sh` sets `GO_CPU_PG_COUNTERS` to the job's copy where it is unset, because it hands each case a `RUNNER_TEMP` of its own.
The wrapper reads a binary's servers only for a `.test` binary that runs its tests (its arguments hold no `-test.list`) and whose environment sets one or more of `DISPATCH_TEST_DATABASE_URL`, `BROKER_TEST_DATABASE_URL`, `LEGION_TEST_PG_DSN` and `DISPATCH_BENCH_DATABASE_URL`.
It gives `pg-counters` the names of the variables that are set, never their values.
It reads once before it starts the binary and, where that reading read a server, once more after it reaps the binary.
The row's `postgres` then holds, for each server, the counters, the server's version text (`server_version`, which names its build) and the WAL insertion position (`wal_insert_lsn`) of both readings, the counters from `pg_stat_checkpointer` on PostgreSQL 17 and later or from the checkpoint columns of `pg_stat_bgwriter` on PostgreSQL 16, or the fixed reason a reading was not taken (`unread`).
Each reading also holds when it started and ended (`read_start`, `read_end`, in Unix seconds), since a reading lies outside the binary's window, and `database_cost.py` shows them in the counter columns beside that window; a row from before the wrapper wrote them reads `not read` for them.
A `.test` binary that runs its tests and whose environment names none of the four variables gets `postgres: []`, which the reader reads as observed with no server; a row with a `pid` and no `postgres` key reads `not read: no reading recorded`.
A reading never changes the binary's run, its exit or its output.

Each reading also holds `read_start` and `read_end`, the wrapper's wall-clock times around the reader invocation.
They are separate from the binary's `start`/`wall_s` and from the duration `read_s`.
All servers read by one invocation share that invocation's window.
An invocation that failed still has its attempted window; an after invocation that did not run has none.
A test binary that runs with none of the four database variables configured records `postgres: []`.
A row that omits `postgres` is an unknown observation, not evidence of no server.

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

`database-skips.test.sh` sets GOFLAGS itself at its call sites, each replacing the job's, so it puts the job's `-exec=` entry first in each of them and keeps `GO_CPU_DIR` at the job's directory.
It writes each control case's events and `testdbcost` spans under `$RUNNER_TEMP/go-test-events/controls/database-skips.test.sh/<case>/`.

The CI filter engine refuses an env name outside `ENV_ALLOWED` around a go command it reduces or a step an exact entry pins, GOFLAGS among them, since most of its values change what go compiles or which tests run.
It takes this one value (`.github/scripts/ci_filter_coverage.py#GO_CPU_GOFLAGS`): with `-exec` go compiles the same files, and the wrapper hands the test binary its arguments unchanged, so the same tests run, which `.github/scripts/go-cpu.test.sh` holds the wrapper to.
It takes the value only whole, and only in a workflow's or a job's `env:`.
It takes it only for the steps of a ci.yaml job whose gate reads the wrapper, so that a change to the wrapper selects the job it runs in.
Each wrapped job's gate in `.github/ci-gates/` reads the wrapper and `pg-counters`, so a change to either selects the jobs that run it.
The grant is the job's, not the file's.
`.github/workflows/ci.yaml` holds each job beside every other job, and a file that two jobs call runs its steps for each of them.
In such a file, the value is refused for the steps of each job whose gate does not read the wrapper.
Another `-exec`, the value beside another entry and the value in a step's `env:` are refused.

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

- "Report the CPU time of each test binary" (`.github/actions/go-cpu-report`), two steps before the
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
  The step between the report and the upload, "Check the job kept go test events" (`.github/actions/go-test-events-check`), fails such a job (docs/testing/which-tests-a-ci-job-ran.md#which-tests-a-ci-job-ran).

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
That directory is the readings' own, so no reader takes them for go test events (`*.jsonl` at the artifact's top), a wrapper row (`cpu/*.json`) or a span file (`database-cost/*.jsonl`), and "Check the job kept go test events" still fails a job that kept no `*.jsonl`.
Each such job's gate reads the script (`.github/scripts/ci_job_reads.py#service_readings`), so a change to it selects the jobs that run it.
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

## Statement outcomes and phase domains

`database_cost.py` consumes the recorder's ordered `attrs.statements` array.
Each physical CREATE or DROP attempt has its own outcome and interval, independent of the enclosing helper's error.
An empty array with `statement: "not run"` records no attempt.
The helper's `attempts` attribute supplies no missing statements.
A successful CREATE opens a lifetime even when a later migration or JIT statement fails.
Renames and drops follow that lifetime only on its established server.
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

Other binaries' logical requests use finite L–U bounds on each server and union window.
An operation wholly inside contributes to both bounds; one that straddles an edge contributes only to U.
Each statement counts once across the union, and equal bounds are labelled exact.
No counter records the internal request instant.

The first phase row reads API race leg 3 alone, from its first parallel `cont` to its last matching terminal event.
The seed row uses the union of the matching seed envelopes.
The migration row uses complete matching test intervals with attributed setup, CREATE and cleanup DROP envelopes.
The phase tables list each server, each window part, work outside the phase, and the raw untrimmed server counter envelopes separately.
Phase database wall shares are capped per test and use union wall time.
Package and S6 cost shares retain serial work plus parallel work scaled by `min(1, phase wall / parallel elapsed)`.
They include attributed setup and cleanup outside a test's elapsed interval, rather than clipping that work a second time.

`report` keeps historical incomplete records readable and labels their gaps.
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
