# What each Go job of a Postgres-backed package measures

This note holds the derivations of the database cost measurement that every job running a database-using Go package shares: the `go-cpu-exec.py` wrapper and its `pg-counters` readings of each test binary, and the two readings of each job's own Postgres service around its tests.
Each wrapped job's `# why:` lines point here, and `.github/scripts/database_cost.py` reads what these steps write.

## The CPU time of each envoy-go test binary

Every CI job that runs a database-using Go package (`envoy-go`, `envoy-go-race`, `envoy-go-race-api`, `envoy-go-race-docs`, `envoy-go-claim-model`, `broker-multiprocess`, `dispatch-memory`, `dispatch-multiprocess`, `dispatch-two-builds`, `daemon-go`, `step-models-chain` and `pi-legion`) runs its Go test binaries through `.github/scripts/go-cpu-exec.py`.
The wrapper writes one JSON row for each binary: its package's directory, its pid, its wall seconds, its user and system CPU seconds and, for a test binary whose environment names a Postgres server, that server's checkpoint counters before and after the binary.

Under Bazel each job's tests run under `bazel test`, not `go test`, so a `GOFLAGS=-exec=...` entry reaches no test binary of theirs.
Each `.github/actions/bazel-test` step of such a job names `.github/scripts/go-cpu-exec.py` in its `go-cpu-exec` input, and Bazel runs every test of that step under it (`--run_under=<wrapper> --bazel`).
In that form the wrapper writes a row for each `rules_go` test executable alone, naming the package of the target Bazel runs as its cwd and `go test`'s name for that package's binary, so the readers read a Bazel run's rows as they read `go test`'s; a harness or a Bun test runs with no row.
The rows go to `$RUNNER_TEMP/go-test-events/cpu/` through `GO_CPU_DIR`, which a sandboxed test may write (`--sandbox_writable_path`), and "Upload the go test events" carries them.
The same action reads each Go test target's `test.log`, written under `-test.v=test2json`, with `go tool test2json`, and writes one `*.jsonl` per target under `$RUNNER_TEMP/go-test-events/`, whether or not `go-cpu-exec` is set.
With `go-cpu-exec` set the action also gives each test `GO_CPU_PG_COUNTERS=$RUNNER_TEMP/pg-counters`, since the test's own environment holds no `RUNNER_TEMP` for the wrapper to find it by.
A leg whose share of a unit holds no Go test target keeps no `*.jsonl`, and its job uploads nothing.
A Bazel test that runs `go test` itself gets no `GOFLAGS` from the job, so the binaries it runs write no nested row.
The native jobs, `envoy-go`'s legs and `envoy-go-race-docs`, set GOFLAGS to `-exec=${{ github.workspace }}/.github/scripts/go-cpu-exec.py` in the workflow-level `env:`.
`pi-legion` sets no GOFLAGS: where `LABEL_TEXTS_EVENTS` is set, `packages/pi-legion/scripts/skill-scenarios/label-texts.sh#run_test` runs each daemon test binary through `go tool test2json` and the wrapper itself, and `packages/pi-legion/scripts/skill-scenarios/rig.sh#label_texts` sets that variable on a runner.
`label-texts.sh` writes a batch's name to `$RUNNER_TEMP/label-texts-batches`, one line per batch, before each test binary it runs for that batch with `LABEL_TEXTS_EVENTS` set.
The `pi-legion` job's step "See whether a label-texts run kept go test events" runs `.github/scripts/label-texts-kept.sh`, which decides from those markers alone whether the job checks and uploads the events.
With no batch marked it gives `kept=false`, and the job keeps nothing.
With a batch marked and no `$RUNNER_TEMP/go-test-events` directory it fails the step, naming each marked batch, since that batch meant to keep events and the job lost them.
With a batch marked and the directory there it gives `kept=true`, and the job's check and upload run.
go applies a GOFLAGS entry only to a command that takes the flag: `go test` and `go run` take `-exec` and run each binary through the wrapper, and `go vet`, `go list`, `go build` and `go env` ignore it.
So that one line reaches every go test of a native job, including those the skip counter runs (`packages/envoy/scripts/database-skips.sh`), without changing their go test lines.
The wrapper runs the binary unchanged, writes one JSON row for it into `$RUNNER_TEMP/go-test-events/cpu/`, then exits as the binary did.
Its header says what it passes on and what a row holds.

Each job builds `pg-counters` from `packages/envoy/testdbcost/pgcounters` into `$RUNNER_TEMP/pg-counters` before its tests, in its step `Build pg-counters for <job>`.
The wrapper runs the first of `$GO_CPU_PG_COUNTERS` and `$RUNNER_TEMP/pg-counters` that is an executable file.
The wrapper reads a binary's servers only for a `.test` binary that runs its tests (its arguments hold no `-test.list`) and whose environment sets one or more of `DISPATCH_TEST_DATABASE_URL`, `BROKER_TEST_DATABASE_URL`, `LEGION_TEST_PG_DSN` and `DISPATCH_BENCH_DATABASE_URL`.
It gives `pg-counters` the names of the variables that are set, never their values.
It reads once before it starts the binary and, where that reading read a server, once more after it reaps the binary.
The row's `postgres` then holds, for each server, the counters, the server's version text (`server_version`, which names its build) and the WAL insertion position (`wal_insert_lsn`) of both readings, the counters from `pg_stat_checkpointer` on PostgreSQL 17 and later or from the checkpoint columns of `pg_stat_bgwriter` on PostgreSQL 16, or the fixed reason a reading was not taken (`unread`).
Each reading holds the wrapper's wall-clock times around the reader invocation (`read_start`, `read_end`, in Unix seconds).
These times are separate from the binary's `start`/`wall_s` and the duration `read_s`, since a reading lies outside the binary's window.
`database_cost.py` shows them in the counter columns beside that window.
A row from before the wrapper wrote them reads `not read` for them.
All servers read by one invocation share that invocation's window.
A failed invocation still has its attempted window, but an after invocation that did not run has none.

A `.test` binary that runs its tests and whose environment names none of the four variables gets `postgres: []`.
The reader reads this as observed with no server.
A row that omits `postgres` is an unknown observation, not evidence of no server.
A row with a `pid` and no `postgres` key reads `not read: no reading recorded`.
A reading never changes the binary's run, its exit or its output.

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
  The native `envoy-go` legs' step between the report and the upload, "Check the job kept go test events" (`.github/actions/go-test-events-check`), fails such a job (docs/testing/which-tests-a-ci-job-ran.md#which-tests-a-ci-job-ran); the Bazel jobs' `*.jsonl` are the ones `bazel-test` writes for each target that ran.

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
#     for INFRA-5794's six runs 46040397906, 46040403701, 46040410283, 46040421210, 46040426159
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
#     INFRA-6313's run 46131305951, whose jobs ran the same packages:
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
# and its artifacts as their own; INFRA-5794's runs have none.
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

