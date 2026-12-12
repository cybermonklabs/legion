# The CPU time of each test binary

Each `.github/actions/bazel-test` step of the Go jobs of `envoy-go` (`.github/workflows/ci-job-envoy-go.yaml`) passes `go-cpu-exec: .github/scripts/go-cpu-exec.py`, so Bazel runs each test binary under `--run_under=<wrapper> --bazel` (with `GO_CPU_DIR` writable through `--sandbox_writable_path`).
The wrapper runs the command unchanged and exits as it did, and writes one JSON row for each `rules_go` test executable or verified Go `with_tools_test`.
For the latter, the executable must resolve to the declared `with-tools.sh`, `GO_TEST_RUN_FROM_BAZEL` must be `1`, and `LEGION_WRAPPED_TEST` must name the same package's `<target>_inner_/<target>_inner` runfile.
The CPU recorder starts that public wrapper command, so its declared tools are still activated before it execs the Go binary.
Shell harnesses wrapped with tools are not single-package Go binaries and produce no parent Go-test row.
The job keeps the rows in its artifact `go-test-events-<job id>`, in the directory `cpu/`, and the runner's facts in `cpu/runner/`.
The artifact also keeps Postgres timing in `pg/`: `roundtrips-<service>.tsv` has the measurements for one service, `services.tsv` maps invocations that use a service other than `postgres`, and `mode.txt` names the mode.
The `coverage` command reads only the top-level `*.jsonl` files for test events; CPU records are in `cpu/`.
Bazel events carry each test's own `Elapsed` and the package terminal's `Elapsed` from that result's BEP `testAttemptDurationMillis` divided by 1000.
They carry no `Time`, so `bazel_window` still uses the binary's CPU rows for invocation windows.
`InvocationRow.wall_s` for a Bazel invocation is that result's BEP test time.
Bazel cache hits do not start the wrapper and contribute no execution events or CPU rows.
Their raw BEP files and pre-execution invocation ledger are kept under `bazel/` beside `cpu/`, with each invocation's `executed.jsonl`, which names the events file of each result that invocation executed by the result's BEP id.
New invocations declare `test_rules: 1` in the pre-execution ledger and must keep `test-rules.json`: version `1` and a `rules` map of the configured shell rules and their wrapped tests, read from Bazel's query metadata.
The event producer and CPU reader share the check: the shell rule's sole source is `//bazel/tools:with-tools.sh`, its `LEGION_WRAPPED_TEST` names a direct `data` entry, and that entry is a Go test in the same package.
Those Go events and their execution/reuse accounting belong to the outer result label and its own result-bound log and full BEP id, not the manual inner target.
Older artifacts whose ledger has no `test_rules` field and no `test-rules.json` retain their original `go_test rule` interpretation.
`executed.jsonl` keeps its existing `{id, events}` records.
The reader accepts zero new events and rows only when complete BEP evidence accounts for every selected target and proves every Go result was reused.
It reports those results as reused, not as binaries that ran with zero CPU.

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

`cpu` prints each package's CPU seconds, its own and its children's apart, and each job's total, and fails when a job's total differs from its log's `go-cpu job:` line or its artifact holds no row without complete all-reused Bazel evidence.
`coverage` fails, naming the job and the package, when the events show a package that ran a test binary and the rows hold none for it.
Missing or partial Bazel evidence, a missing execution-events file for an executed Go result, and native jobs with no events or rows remain failures.
`python3 .github/scripts/go_cpu_record.py spread --runs <id> <id> <id> <id> <id>` gives each job's minimum, median and maximum wall time over five or more runs of one commit, and `factors --runs` gives the factors weighed against it.
`python3 .github/scripts/go_cpu_record.py roundtrips --runs <id>` reads the nine `envoy-go` jobs with a Postgres service and reports idle and loaded round trips by service and test invocation.
The docstring in [`.github/scripts/go_cpu_record.py`](../../.github/scripts/go_cpu_record.py) describes how `roundtrips` selects job executions, measures binding and checks the controls.

The rows hold each binary's arguments, directory, times and exit status, and not its output.
Of the environment, a row holds three values: `job` from `GITHUB_JOB`, `step` from `GITHUB_ACTION` (the step's `id`, or a name such as `__run_2` for a step with none) and `parent` from `GO_CPU_PARENT`.
The artifact keeps each binary's whole argument list, anyone can download it for 90 days, and GitHub's log masking does not reach it, so a secret given to a binary as an argument would be published.
So no binary of these jobs takes a secret in its arguments.
`.github/workflows/ci-job-envoy-go.yaml` uses no `secrets.` context.
