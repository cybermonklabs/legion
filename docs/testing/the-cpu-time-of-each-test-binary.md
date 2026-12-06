# The CPU time of each test binary

Each `go test` and `go run` of the Go jobs of `envoy-go` (`.github/workflows/ci-job-envoy-go.yaml`) runs its binary through `.github/scripts/go-cpu-exec.py`, which the workflow's `GOFLAGS` names as go's `-exec`.
A `go test` that `.github/scripts/go-test.sh` runs on a runner also runs each test binary under the trace ([.github/ci-notes/ci.md#the-trace-of-each-go-test-binary](../../.github/ci-notes/ci.md#the-trace-of-each-go-test-binary)).
Since go takes a command-line `-exec` over GOFLAGS', go-test.sh combines the trace wrapper with GOFLAGS' value.
It also preserves this repository's recorder after an explicit `-exec` value: with the cleanup detector the order is `go-test-trace.sh`, `env GODEBUG=checkfinalizers=1`, `go-cpu-exec.py`, then the test binary, all in the binary's cgroup.
The recorder sees the `.test` binary, not env, so its row remains class `test` below.
`GO_TEST_TRACE=off` removes only the tracer; the detector and CPU recorder still run in that order.
Only GOFLAGS naming the recorder beside go-test.sh, as a bare or quoted path with no arguments, is preserved beside an explicit executor; other inherited executors keep go's command-line override rule.
go-cpu-exec.py runs the binary unchanged, writes one JSON row for it, then exits as the binary did.
The job keeps the rows in its artifact `go-test-events-<job id>`, in the directory `cpu/`, and the runner's facts in `cpu/runner/`.
The artifact also keeps Postgres timing in `pg/`: `roundtrips-<service>.tsv` has the measurements for one service, `services.tsv` maps invocations that use a service other than `postgres`, and `mode.txt` names the mode.
`go-test-events-check` and the `coverage` command read only the top-level `*.jsonl` files for test events; CPU records are in `cpu/`.

A row holds the job's id (`job`) and the step's (`step`), the binary's directory (`cwd`, relative to the workspace), its base name and arguments (`binary`, `args`), its wall seconds, and its user and system CPU seconds (`user_s`, `sys_s`).
Those CPU seconds are the binary's own and those of every process it started and waited for: the `go build` that a test runs, a database it starts, a `go run` it makes.
`self_user_s` and `self_sys_s` hold the binary's own CPU alone, and `children_user_s` and `children_sys_s` that of its children.
`go_pid` names the process that started the wrapper: the `go` process, so the rows of one `go test` call share it, or, under the trace, the `go-test-trace.sh` that runs that one binary.
A test binary's environment carries `GO_CPU_PARENT`, so a wrapper that a test starts below it writes `parent`, the id of the row above it.

A row is in one class, tested in this order:

- `nested`: it has a `parent`; its CPU is already in its parent's;

- `outside`: its `cwd` is outside the workspace, such as the temporary checkout of `packages/envoy/scripts/database-skips.test.sh`;

- `list`: its arguments hold `-test.list`, the listing `packages/envoy/scripts/database-skips.sh` makes;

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

`cpu` prints each package's CPU seconds, its own and its children's apart, and each job's total, and fails when a job's total differs from its log's `go-cpu job:` line or its artifact holds no row.
`coverage` fails, naming the job and the package, when the events show a package that ran a test binary and the rows hold none for it.
`python3 .github/scripts/go_cpu_record.py spread --runs <id> <id> <id> <id> <id>` gives each job's minimum, median and maximum wall time over five or more runs of one commit, and `factors --runs` gives the factors weighed against it.
`python3 .github/scripts/go_cpu_record.py roundtrips --runs <id>` reads every `envoy-go` job with a Postgres service and reports idle and loaded round trips by service and test invocation.
The docstring in [`.github/scripts/go_cpu_record.py`](../../.github/scripts/go_cpu_record.py) describes how `roundtrips` selects job executions, measures binding and checks the controls.

The rows hold each binary's arguments, directory, times and exit status, and not its output.
Of the environment, a row holds three values: `job` from `GITHUB_JOB`, `step` from `GITHUB_ACTION` (the step's `id`, or a name such as `__run_2` for a step with none) and `parent` from `GO_CPU_PARENT`.
The artifact keeps each binary's whole argument list, anyone can download it for 90 days, and GitHub's log masking does not reach it, so a secret given to a binary as an argument would be published.
So no binary of these jobs takes a secret in its arguments.
`.github/workflows/ci-job-envoy-go.yaml` uses no `secrets.` context.
