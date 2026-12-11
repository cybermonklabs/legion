# The CPU time of each test binary

Each `.github/actions/bazel-test` step of the CI jobs that run a database-using Go package passes `go-cpu-exec: .github/scripts/go-cpu-exec.py`, so Bazel runs each test binary under `--run_under=<wrapper> --bazel`; a native `go test` or `go run` of such a job runs its binary through the wrapper as go's `-exec`, which the workflow's `GOFLAGS` names.
On a runner, `pi-legion`'s `label-texts.sh` runs each of its test binaries through the wrapper itself.
`.github/ci-notes/ci-database-cost.md`, "The CPU time of each envoy-go test binary", lists the jobs.
The wrapper preserves the binary's arguments, semantic environment values, unrelated inherited descriptors, signal forwarding and exit or signal status.
Before Bazel starts, the action runs `go tool -n test2json` in the normal job context to prepare and resolve the standard converter with the job's pinned Go.
It passes that executable's absolute path as `GO_CPU_TEST2JSON` through `--test_env`, like `GO_CPU_PG_COUNTERS`; Go's tool cache reuses the prepared converter across action invocations, not a build per test binary.
The tool path is a Bazel test-environment input, so a different resolved converter changes the test-result key, alongside the action's existing `LEGION_TEST_RUNTIME_ID` for the calling workflow and central image/tool pins.
The Bazel recording path launches that executable directly with `-t -p <import path>`, without Go tool discovery or compilation inside the sandbox, while forwarding stdout and stderr bytes unchanged on their own channels.
It waits for the converter's initial `start` event before starting the binary, so converter startup does not turn a short test into a replay.
An unset, relative, missing or nonexecutable `GO_CPU_TEST2JSON` leaves `live: null`, `capture_end: null` and `live_unread: "cannot start test2json"`; the wrapper still runs the binary unchanged and never falls back to the go driver or a replay.
The native `-exec` path does not tee the streams: `go test`, or `label-texts.sh`'s own `go tool test2json -t`, supplies timed events upstream.
A non-Go Bazel executable bypasses recording, and without either `GO_CPU_DIR` or `RUNNER_TEMP` the wrapper execs the binary directly and writes nothing.

The job keeps the rows in its artifact `go-test-events-<job id>`, in `cpu/<id>.json`.
Each Bazel Go binary's live events are `live/<id>.jsonl` beside `cpu/`.
The same `<id>` is its `GO_CPU_PARENT`, and its spans are `database-cost/<id>-<pid>.jsonl`.
A binary records spans only where `DATABASE_COST_DIR` names a directory (`packages/envoy/testdbcost`): the action sets it beside `go-cpu-exec`, and the wrapper sets it to `$RUNNER_TEMP/go-test-events/database-cost` for each binary it runs whose environment names none.
The action makes `cpu/`, `live/` and `database-cost/` sandbox-writable and gives the wrapper the job's `GO_CPU_PG_COUNTERS=$RUNNER_TEMP/pg-counters`, its workspace path and its unit and leg.
The counter helper is read-only test input; its before/after readings remain inside the CPU row.
Job service readings remain `pg-service/before.json` and `pg-service/after.json`.
All these paths are relative to the uploaded `go-test-events/` directory.
The Go jobs of `envoy-go` also keep the runner's facts in `cpu/runner/`.
An `envoy-go` job's artifact keeps Postgres timing in `pg/`: `roundtrips-<service>.tsv` has the measurements for one service, `services.tsv` maps invocations that use a service other than `postgres`, and `mode.txt` names the mode.

The action's post-run `go tool test2json -t -p` conversion, which drops each conversion-time `Time`, writes `bazel-<unit>-<leg>-<package>-<target>.jsonl` at the artifact's top level for each Go result Bazel executed in this invocation; for an unsharded, single-run, single-attempt target in one configuration that is the whole name, with slashes in `<package>` replaced by hyphens.
`.github/scripts/bazel-go-test-events.py` reads the BEP `testResult` entries, not a guessed list of `test.log` paths.
The `bazel-bep-<job>-<unit>-<leg>` artifact keeps each log at `testlogs/<configuration>/<original path below testlogs/>`, with its sibling test.xml and undeclared outputs.
`<configuration>` is the actual directory between `bazel-out/` and `/testlogs/`.
For a result with run/shard directories, a retried target or a target in multiple configurations, the event filename appends `--<configuration>` and each on-disk `run_*` or `shard_*` directory in order.
A retried target also appends `--attempt_<k>` from that result's BEP attempt number, including the final attempt whose on-disk log is `test.log`.
For example, a shard retry writes `bazel-<unit>-<leg>-<package>-<target>--<configuration>--shard_1_of_2--attempt_2.jsonl`.
Bazel's `test_attempts/attempt_1.log`, `attempt_1.xml` and `attempt_1.outputs/` stay at those original relative paths under `testlogs/<configuration>/`.
The filename contract is `.github/scripts/bazel-go-test-events.py#event_filename`; its results reader returns the BEP identities and original, relative and copied paths.
It has no `Time`: it records what ran, not when it ran.
Each test keeps the `Elapsed` of its own result line, and the package terminal's `Elapsed` is that result's BEP `testAttemptDurationMillis` divided by 1000.
Database-cost timeline readers follow the CPU row's `live` path and never count both event files or timestamp a replay.
The invocation, kept-test and bar readers download the job's BEP artifacts to resolve the same full result identities.
A matched live file replaces only that result's replay.
An unmatched replay still proves coverage and outcomes, but supplies no timeline; missing live captures and ambiguous result identities remain explicit gaps.
No reader derives a Bazel invocation's identity or time window from a package or test selector.
Bazel cache hits do not start the wrapper and contribute no execution events, live files or CPU rows, and the invocation readers name no missing timeline for them.
Each invocation's raw BEP file, its selected `targets.txt` and the pre-execution invocation ledger are kept under `bazel/` beside `cpu/`, with each invocation's `executed.jsonl`, which names the events file of each result that invocation executed by the result's BEP id.
`go-test-events-check` and the CPU `cpu` and `coverage` commands read only the top-level `*.jsonl` files for test events; CPU records are in `cpu/`.
They accept zero new events and rows only when complete BEP evidence accounts for every selected target and proves every Go result was reused (`.github/scripts/bazel-go-test-events.py#cache_evidence`).
They report those results as reused, not as binaries that ran with zero CPU.

A row holds the job's id (`job`) and the step's (`step`), the binary's directory (`cwd`, relative to the workspace), its base name and arguments (`binary`, `args`), its wall seconds, and its user and system CPU seconds (`user_s`, `sys_s`).
Those CPU seconds are the binary's own and those of every process it started and waited for: the `go build` that a test runs, a database it starts, a `go run` it makes.
`self_user_s` and `self_sys_s` hold the binary's own CPU alone, and `children_user_s` and `children_sys_s` that of its children.
`go_pid` names the `go` process that started the wrapper, so the rows of one `go test` call share it.
A test binary's environment carries `GO_CPU_PARENT`, so a wrapper that a test starts below it writes `parent`, the id of the row above it.
A row also holds the binary's own pid (`pid`), so a test binary's span file is `database-cost/<id>-<pid>.jsonl`: the wrapper gives a test binary its row's `id` as `GO_CPU_PARENT`.
A test binary that runs its tests and whose environment names a Postgres server also gets `postgres`: for each server, its checkpoint counters before and after the binary, or the reason they were not read (the wrapper's header).

Only Bazel rows also hold:

- `live`: `live/<id>.jsonl`, or null with a fixed `live_unread` reason.
  Its lines are exactly the live converter's JSON events, with `Action`, `Package`, `Test`, RFC 3339 nanosecond `Time`, `Elapsed` and `Output` where standard test2json emits them.
  A failed or partial capture has `live: null`, never a complete timeline.

- `capture_end`: the raw wall clock after the live converter finishes, rounded up to a microsecond.
  It is null for a missing or failed capture.
  A live timeline needs this bound: its terminal event may follow the binary's measured wall window.

- `target`: Bazel's `TEST_TARGET`; `package_dir`: its workspace-relative package directory; `import_path`: the package's import path from the nearest `go.mod`, or null when unresolved.
  A nested module uses its own `go.mod`, not the outer module's path.

- `shard` and `shards`: integer `TEST_SHARD_INDEX` and `TEST_TOTAL_SHARDS`, or null when Bazel omits them.
  The shard index is zero-based.

- `run`: integer `TEST_RUN_NUMBER`, or null when absent; `attempt`: null with `attempt_unread: "Bazel does not expose the test attempt"`.
  Bazel 8.9.0 exposes repeated runs but no retry-attempt environment variable.
  A reader resolves an attempt only through unambiguous BEP execution evidence, not by treating a run as an attempt.

- `unit` and `leg`: the action's strings from `GO_CPU_UNIT` and `GO_CPU_LEG`; `test_xml`: the original `XML_OUTPUT_FILE` path, which retains Bazel's configuration/run/shard directory identity.
  The unique row id keeps different targets, shards, repeated runs and attempts from overwriting each other's live files or spans.

The wrapper's header lists the fixed `live_unread` reasons.
Missing live events, an unresolved import path or an ambiguous BEP identity is missing evidence, not zero database work.
For a BEP attempt, its start precedes spawn setup, but its duration measures the later process tree.
Adding that duration to its start does not give a wall-clock finish.
The reader instead requires the binary to start at or after the attempt's start, fit within the process duration plus its integer-millisecond truncation, and end before the next retry starts and before the invocation's actual finish.
The two end bounds allow only that same one-millisecond source precision.
The first live event must fall between the attempt's start and the binary's start plus one microsecond.
The terminal event must fall between the binary's end minus the reader's existing `EPS` and `capture_end` plus one microsecond.
Missing or invalid capture bounds, including older Bazel rows without the field, are named gaps.
Native historical rows require no capture bound.

A row is in one class, tested in this order:

- `nested`: it has a `parent`; its CPU is already in its parent's;

- `outside`: its `cwd` is outside the workspace;

- `list`: its arguments hold `-test.list`;

- `run`: its binary does not end in `.test`: a program that `go run` started;

- `test`: every other row.

A package's CPU seconds in a job are the sum of its `test` rows.
The job's CPU seconds are the sum over its `test`, `list` and `outside` rows; a `run` row is not in it, since a launcher's row would count its test binaries twice.
The job's log prints that sum on its `go-cpu job:` line, with the runner's facts on `go-cpu runner:` and the whole machine's CPU between the two steps on `go-cpu usage:`.
The whole machine's CPU holds the compiles too, which no row counts.

To read one run:

```sh
python3 .github/scripts/go_cpu_record.py cpu --run <run id>
python3 .github/scripts/go_cpu_record.py coverage --run <run id>
```

`cpu` prints each package's CPU seconds, its own and its children's apart, and each job's total, and fails when a job's total differs from its log's `go-cpu job:` line or its artifact holds no row without complete all-reused Bazel evidence.
`coverage` fails, naming the job and the package, when the events show a package that ran a test binary and the rows hold none for it.
Missing or partial Bazel evidence, a missing execution-events file for an executed Go result, and native jobs with no events or rows remain failures.
`python3 .github/scripts/go_cpu_record.py spread --runs <id> <id> <id> <id> <id>` gives each job's minimum, median and maximum wall time over five or more runs of one commit, and `factors --runs` gives the factors weighed against it.
`python3 .github/scripts/go_cpu_record.py roundtrips --runs <id>` reads the nine `envoy-go` jobs with a Postgres service and reports idle and loaded round trips by service and test invocation.
The docstring in [`.github/scripts/go_cpu_record.py`](../../.github/scripts/go_cpu_record.py) describes how `roundtrips` selects job executions, measures binding and checks the controls.

The CPU rows hold each binary's arguments, directory, times and exit status, and not its output; Bazel's live event files hold the converter's output separately.
The shared row fields take `job` from `GITHUB_JOB`, `step` from `GITHUB_ACTION` (the step's `id`, or a name such as `__run_2` for a step with none) and `parent` from `GO_CPU_PARENT`.
Bazel rows also keep the identity fields above.
`postgres` names the variables that name each server, never their values: `DISPATCH_TEST_DATABASE_URL`, `BROKER_TEST_DATABASE_URL`, `LEGION_TEST_PG_DSN`, `DISPATCH_BENCH_DATABASE_URL` and `DISPATCH_PG_STAT_DATABASE_URL`.
The last variable includes the API pg-stat server selected through a target's `DISPATCH_TEST_DATABASE_URL_FROM` environment attribute, without changing that attribute or its URL.
A test binary that runs its tests also gets `postgres_selector`, read from the environment the wrapper gives the binary, before the binary starts: what `DISPATCH_TEST_DATABASE_URL_FROM` held there.
Its `state` is `unset` where the binary's environment has no such variable, `empty` where its value is empty, `named` where its value is one of those five variables, and `unsupported` for any other value, bytes that are no UTF-8 among them.
Only `named` also holds `variable`, that name, and `named_nonempty`, whether that variable's own value is not empty.
The row holds no value of either variable.
A row without the field is unrecorded, never `unset`; `.github/ci-notes/ci-database-cost.md` says how `database_cost.py` reads it.
The artifact keeps each binary's whole argument list, anyone can download it for 90 days, and GitHub's log masking does not reach it, so a secret given to a binary as an argument would be published.
So no binary of these jobs takes a secret in its arguments.
No workflow file of these jobs uses a `secrets.` context.
