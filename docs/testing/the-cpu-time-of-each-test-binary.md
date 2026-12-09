# The CPU time of each test binary

Each `.github/actions/bazel-test` step of the Go jobs of `envoy-go` (`.github/workflows/ci-job-envoy-go.yaml`) passes `go-cpu-exec: .github/scripts/go-cpu-exec.py`, so Bazel runs each test binary under `--run_under=<wrapper> --bazel` (with `GO_CPU_DIR` writable through `--sandbox_writable_path`).
The wrapper runs the binary unchanged and exits as it did, and writes one JSON row for each `rules_go` test executable.
The job keeps the rows in its artifact `go-test-events-<job id>`, in the directory `cpu/`, and the runner's facts in `cpu/runner/`.
Only jobs whose recorded steps start a round-trip probe keep Postgres timing in `pg/`: `roundtrips-<service>.tsv` has one service's measurements, `services.tsv` declares invocation-to-service mappings, and `mode.txt` names the mode.
The service TSV must exist, but can be empty.
The `coverage` command reads only the top-level `*.jsonl` files for test events; CPU records are in `cpu/`.

A row holds the job's id (`job`) and the step's (`step`), the binary's directory (`cwd`, relative to the workspace), its base name and arguments (`binary`, `args`), its wall seconds, and its user and system CPU seconds (`user_s`, `sys_s`).
Those CPU seconds are the binary's own and those of every process it started and waited for: the `go build` that a test runs, a database it starts, a `go run` it makes.
`self_user_s` and `self_sys_s` hold the binary's own CPU alone, and `children_user_s` and `children_sys_s` that of its children.
`go_pid` names the `go` process that started the wrapper, so the rows of one `go test` call share it.
A test binary's environment carries `GO_CPU_PARENT`, so a wrapper that a test starts below it writes `parent`, the id of the row above it.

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

`cpu` prints each package's CPU seconds, its own and its children's apart, and each job's total, and fails when a job's total differs from its log's `go-cpu job:` line or its artifact holds no row.
`coverage` fails, naming the job and the package, when the events show a package that ran a test binary and the rows hold none for it.
`python3 .github/scripts/go_cpu_record.py spread --runs <id> <id> <id> <id> <id>` gives each job's minimum, median and maximum wall time over five or more runs of one commit, and `factors --runs` gives the factors weighed against it.
The CPU readers use all nine `envoy-go` jobs in `GO_JOBS`.
`python3 .github/scripts/go_cpu_record.py roundtrips --runs <id>` checks that inventory, then reads only that run's probe jobs.
A probe job has a recorded step whose name starts with `Time round trips to the idle service`.
That step must succeed, and its artifact must contain `pg/`, the mode file, and the service TSV.
Probe jobs can differ from CPU jobs, but must match across runs and comparison arms.

A package's Postgres dependency does not prove that its tests use the job's server.
For an undeclared `bazel-` invocation, the reader joins its events header and filename to the job log's Bazel leg and BEP `targetConfigured` record.
Targets tagged `block-network` or `no-test-services` cannot use that server.
A `service_test` whose events show its own Postgres startup also does not use the job's server.
Those targets contribute no invocation rows to `roundtrips`, but the job's probe still reports its whole-load measurements.
Explicit service declarations must not contradict available target evidence.
The second server, `pg-stat-statements`, requires a declaration and CPU row only when recorded steps or probe declarations identify it.
The docstring in [`.github/scripts/go_cpu_record.py`](../../.github/scripts/go_cpu_record.py) describes how `roundtrips` selects job executions, measures binding and checks the controls.

The rows hold each binary's arguments, directory, times and exit status, and not its output.
Of the environment, a row holds three values: `job` from `GITHUB_JOB`, `step` from `GITHUB_ACTION` (the step's `id`, or a name such as `__run_2` for a step with none) and `parent` from `GO_CPU_PARENT`.
The artifact keeps each binary's whole argument list, anyone can download it for 90 days, and GitHub's log masking does not reach it, so a secret given to a binary as an argument would be published.
So no binary of these jobs takes a secret in its arguments.
`.github/workflows/ci-job-envoy-go.yaml` uses no `secrets.` context.
