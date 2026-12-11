#!/usr/bin/env python3
"""Run one Go binary for `go test -exec` or `go run -exec`, and record the CPU it took.

go runs `<this> <binary> <args...>` in the package's directory for each test binary it runs
(`go test -exec=<this>`, or GOFLAGS=-exec=<this>) and for the program of `go run -exec`. This
wrapper runs the binary unchanged: its arguments, its environment, its stdin, stdout and stderr,
its directory and the signals its caller left ignored are the binary's own, and SIGINT, SIGTERM,
SIGQUIT and SIGHUP sent to the wrapper are passed on to it. Then it writes one JSON row for the
binary into the record directory: the package's directory, the wall seconds, and the user and
system CPU seconds of the binary and of every descendant it waited for, with the binary's own and
its children's apart, so that a CI job can tell which package its CPU went to. Last it exits as
the binary did.

The record directory is $GO_CPU_DIR, else $RUNNER_TEMP/go-test-events/cpu. With neither set the
wrapper execs the binary in its own process and records nothing, so a run outside CI pays only
for this interpreter's start.

A row is `<dir>/<id>.json`, written whole under a dot name and renamed into place, so a reader
that lists the directory sees only whole rows. Its id is its allocation time, in nanoseconds,
and the wrapper's pid, so two wrappers never share one; the row names the binary's
own pid too, `pid`. A test binary (a basename ending `.test`) is given GO_CPU_PARENT=<id> in its
environment, so a wrapper a test runs below it (a test that runs `go test` or `go run` itself)
names this row as its parent, and the span file packages/envoy/testdbcost writes for it is
<GO_CPU_PARENT>-<pid>.jsonl. testdbcost records only where DATABASE_COST_DIR names a directory, so
each binary the wrapper records, whose environment names RUNNER_TEMP and no DATABASE_COST_DIR or
an empty one, is given DATABASE_COST_DIR=$RUNNER_TEMP/go-test-events/database-cost, where its
spans go beside the rows. A binary the wrapper execs without a record is given neither
GO_CPU_PARENT nor DATABASE_COST_DIR.

A test binary whose environment sets one or more of DISPATCH_TEST_DATABASE_URL,
BROKER_TEST_DATABASE_URL, LEGION_TEST_PG_DSN, DISPATCH_BENCH_DATABASE_URL and
DISPATCH_PG_STAT_DATABASE_URL, the variables that name a Postgres server, and that runs its tests
(no -test.list argument, under which it lists them
and runs none) gets the checkpoint counters of each server they name: the wrapper runs
`pg-counters <VAR>...` (packages/envoy/testdbcost/pgcounters), the names of the variables set and
never their values, once before it starts the binary and, when that run read a server, once after
it reaps it. pg-counters is GO_CPU_PG_COUNTERS, else $RUNNER_TEMP/pg-counters, the first that is
an executable file. It runs with the binary's environment less DATABASE_COST_DIR, with which
testdbcost, which it links, would write a span file of its own, its stderr dropped,
and within 10 s: its own bound of 5 s for each server, and room for its start. A test binary that
runs tests with none configured records `postgres: []`. A non-test binary or a run that only
lists tests gets no reading and no `postgres` key.

The row's `postgres` then holds one entry for each server the reading before the binary named,
and one for each variable it named none for: `var`, its first variable, `vars`, all of them, and
`read_s`, the seconds its two readings took as pg-counters timed them (for a run that gave no line
for it, the seconds the wrapper waited for that run). A server both runs read has `server` (its
system identifier), `instance_id`, `server_version_num` and `source`, and `before` and `after`,
each its line less var, vars, server and read_s, with the wrapper's actual wall-clock `read_start`
and `read_end`. These bracket the reader run, not the binary or the reader's duration. A server
started again between them shows as two instance ids. Any other has `unread`, the first reason either run gave:
`no reader` when there is no pg-counters, it cannot start, exits non-zero, or prints no line for the server or a
line that is not one of its lines; `timeout` when it ran past its 10 s; else the reason its line
gave (`connect failed`, `timeout`, `no pg_stat_checkpointer`). A reading never changes the
binary's run, its exit or its output.

A test binary that runs its tests also gets `postgres_selector`: what DISPATCH_TEST_DATABASE_URL_FROM
holds in the environment the binary is given, read from that environment before the binary starts.
Its value names the variable that names the binary's server in place of DISPATCH_TEST_DATABASE_URL
(storetest's DatabaseURLFromEnv). `state` is `unset` where the environment has no such variable,
`empty` where its value is empty, `named` where its value is one of PG_VARS, and `unsupported` for
any other value, bytes that are no UTF-8 among them. Only `named` also holds `variable`, that
name, and `named_nonempty`, whether that variable's own value in the same environment is not
empty. The row holds no value of either variable. Reading it changes nothing the binary is given,
and a binary the wrapper execs without a record, or that only lists its tests, gets none.

Once the binary has started the wrapper writes nothing to stdout or stderr, because under
`go test -json` both become the test's output events, and a row it cannot write is dropped in
silence, because no test result may depend on the record. A binary that cannot be started at all
is one line on stderr and exit 127, as a shell gives.

Bazel runs it as `bazel test --run_under` (.github/actions/bazel-test's go-cpu-exec input), in
the form `<this> --bazel <test executable> <args...>`, for every test of the command, from the
test's runfiles directory. There a Go test is rules_go's `<package>/<name>_/<name>`, and its row
names the package of the target Bazel runs ($TEST_TARGET, `//<package>:<name>`) as its directory,
from the workspace's root, and `<the package's last element>.test` as its binary, as go test
names them. Any other test (a harness, a Bun run), or one with no TEST_TARGET, is run as with no
record directory.

Only the recording Bazel path also feeds the binary's stdout and stderr live to
`$GO_CPU_TEST2JSON -t -p <import path>`, while forwarding each channel's original bytes on that
channel. GO_CPU_TEST2JSON must name the absolute path of the standard Go test2json executable,
prepared by bazel-test with the job's Go before entering a sandbox; the wrapper never runs the
go driver to find or build it. An unset, relative or unexecutable path gives `cannot start test2json`.
Neither the binary's arguments nor its semantic environment values change. The converter's
output is `<GO_CPU_DIR>/../live/<id>.jsonl`, normally
$RUNNER_TEMP/go-test-events/live/<id>.jsonl. `live` in cpu/<id>.json is its path relative to
go-test-events/, or null with `live_unread`: `no package import path`, `cannot start test2json`,
`cannot write live events`, `live stream failed` or `test2json failed`. Partial captures are not
advertised as live evidence. These are standard test2json events, including native per-test Time;
the post-run bazel-<unit>-<leg>-<package>-<target>.jsonl stays an untimed record of what ran.
A reader uses the live file for the timeline, never timestamps a replay or counts both streams.
`capture_end` is the raw wall clock just after capture.finish() returns, rounded up to a
microsecond, or null when there is no successful live capture.
It bounds the converter's terminal event, which can follow the binary's measured wall window.

Bazel rows also hold `target`, `package_dir`, `import_path` (null when unresolved), `shard` and
`shards` (TEST_SHARD_INDEX and TEST_TOTAL_SHARDS, null when absent), `run` (TEST_RUN_NUMBER),
`unit` and `leg` (GO_CPU_UNIT and GO_CPU_LEG), and `test_xml` (XML_OUTPUT_FILE, including the
configuration/run/shard path). Bazel 8.9.0 exposes no retry-attempt environment variable:
`attempt` is null and `attempt_unread` is `Bazel does not expose the test attempt`.
TEST_RUN_NUMBER is a repeated run, not a retry attempt. Native -exec rows have no live or Bazel
identity fields: go test, or label-texts.sh's own test2json, supplies their timed events upstream.

Standard library only. Linux only: it reads /proc and uses waitid and PR_SET_PDEATHSIG.
"""

import contextlib
import ctypes
import json
import math
import os
import select
import signal
import subprocess
import sys
import time
import threading

# The signals passed on to the binary. go sends a test binary SIGQUIT at its -timeout plus one
# minute and SIGKILL 5 s later, and the binary must get the SIGQUIT to print its goroutine dump;
# SIGINT, SIGTERM and SIGHUP are how a terminal or a runner stops a job.
FORWARDED = (signal.SIGINT, signal.SIGTERM, signal.SIGQUIT, signal.SIGHUP)

# Python ignores these at its start, and an exec keeps an ignored signal ignored, so the exec
# without a record puts them back to their default, where the binary would have them without this
# wrapper. subprocess does the same for the child it starts.
IGNORED_BY_PYTHON = (signal.SIGPIPE, signal.SIGXFSZ)

# prctl(2)'s option that has the kernel send the calling process a signal when its parent dies.
PR_SET_PDEATHSIG = 1

# The variables that name a Postgres server a test binary uses, in the order pg-counters is given
# them.
PG_VARS = (
    "DISPATCH_TEST_DATABASE_URL",
    "BROKER_TEST_DATABASE_URL",
    "LEGION_TEST_PG_DSN",
    "DISPATCH_BENCH_DATABASE_URL",
    "DISPATCH_PG_STAT_DATABASE_URL",
)

# The variable whose value names the variable of PG_VARS that names a test binary's server in place
# of DISPATCH_TEST_DATABASE_URL: storetest's DatabaseURLFromEnv, which a Bazel target's env sets.
SELECTOR = b"DISPATCH_TEST_DATABASE_URL_FROM"

# How long one run of pg-counters may take: its own bound of 5 s for each server, which it reads at
# once, and room for its start on a loaded runner.
PG_COUNTERS_BOUND_S = 10

# What pg-counters' environment leaves out of the binary's: with it set, testdbcost, which it
# links, writes a span file of its own beside the binary's.
NOT_FOR_PG_COUNTERS = (b"DATABASE_COST_DIR",)

# The fields of a pg-counters line that are not the reading a row keeps as before and after.
LINE_ONLY = ("var", "vars", "server", "read_s")

# What identifies a server, in the line of a server pg-counters read.
SERVER_FIELDS = ("server", "instance_id", "server_version_num", "source")

# The reasons a reading was not taken that the wrapper gives itself; pg-counters' lines give theirs.
NO_READER = "no reader"
TIMEOUT = "timeout"

# The binary's pid once it has started; None before, and 0 once it has been reaped, after which
# its pid may be another process's. A signal that comes before it started waits in _early.
_child: int | None = None
_early: list[int] = []


def forward(number: int, frame: object) -> None:
    """The handler of each FORWARDED signal: pass it on to the binary."""
    if _child is None:
        _early.append(number)
    elif _child:
        # The binary may have ended in the meantime, and the wrapper must not fail for that.
        with contextlib.suppress(OSError):
            os.kill(_child, number)


def record_directory() -> str | None:
    """Where the row goes, or None when nothing is to be recorded."""
    directory = os.environ.get("GO_CPU_DIR")
    if directory:
        return directory
    runner_temp = os.environ.get("RUNNER_TEMP")
    if runner_temp:
        return os.path.join(runner_temp, "go-test-events", "cpu")
    return None


def exec_environment() -> dict[bytes, bytes]:
    """The environment this process was started with, as its exec gave it, in its order. It is
    not os.environ: when the locale is C, Python sets LC_CTYPE in its own environment at its start
    (PEP 538), and a binary started with os.environ would inherit that."""
    try:
        with open("/proc/self/environ", "rb") as f:
            block = f.read()
    except OSError:
        return dict(os.environb)
    environment = {}
    for entry in block.split(b"\0"):
        name, equals, value = entry.partition(b"=")
        # An entry with no name or no `=` is none that an exec can be given back.
        if name and equals:
            environment[name] = value
    return environment


def cannot_start(error: Exception) -> None:
    """The binary could not be started: say why in one line and exit 127, as a shell does."""
    sys.stderr.write(f"go-cpu-exec: {error}\n")
    sys.stderr.flush()
    os._exit(127)


def become(argv: list[str]) -> None:
    """Exec the binary in this process: the path taken when nothing is to be recorded."""
    environment = exec_environment()
    for number in IGNORED_BY_PYTHON:
        signal.signal(number, signal.SIG_DFL)
    try:
        os.execvpe(argv[0], argv, environment)
    except OSError as error:
        cannot_start(error)


def proc_times(pid: int) -> tuple[float | None, ...]:
    """utime, stime, cutime and cstime of /proc/<pid>/stat, in seconds: the CPU of the process
    itself and of the children it waited for. It is read while the process is a zombie, after it
    has ended and before it is reaped. Each is None when the file cannot be read."""
    try:
        with open(f"/proc/{pid}/stat", "rb") as f:
            stat = f.read()
        # The comm field is in parentheses and may hold any byte, `)` too, so the fields after it
        # are those after its last `)`. The first of them is field 3, the state, so utime, field
        # 14, is the twelfth, and cstime, field 17, the fifteenth.
        fields = stat[stat.rindex(b")") + 1 :].split()
        tick = os.sysconf("SC_CLK_TCK")
        return tuple(int(fields[i]) / tick for i in range(11, 15))
    except (OSError, ValueError, IndexError):
        return (None, None, None, None)


def seconds(value: float | None) -> float | None:
    return None if value is None else round(value, 6)


def cwd_field() -> str:
    """The directory the binary ran in: relative to GITHUB_WORKSPACE when it is inside it, so rows
    of different runners compare, else absolute. The kernel names the directory by its physical
    path, so GITHUB_WORKSPACE is compared by its physical path too."""
    here = os.getcwd()
    workspace = os.environ.get("GITHUB_WORKSPACE")
    if workspace:
        root = os.path.realpath(workspace)
        if here == root or here.startswith(root.rstrip(os.sep) + os.sep):
            return os.path.relpath(here, root)
    return here


def write_row(directory: str, row_id: str, row: dict) -> None:
    """Write the row whole into <directory>/<row_id>.json: into a dot file beside it first, then
    renamed over it, so a reader never sees part of one. Raises OSError when it cannot, leaving no
    dot file behind."""
    os.makedirs(directory, exist_ok=True)
    temporary = os.path.join(directory, f".{row_id}.json.tmp")
    try:
        with open(temporary, "w", encoding="utf-8") as f:
            f.write(json.dumps(row) + "\n")
        os.rename(temporary, os.path.join(directory, f"{row_id}.json"))
    except BaseException:
        with contextlib.suppress(OSError):
            os.unlink(temporary)
        raise


def runs_tests(argv: list[str], binary: str) -> bool:
    """Whether this .test binary runs tests rather than only listing them. binary is the name its
    row gives it: the executable's own basename for go test, the target's package for Bazel."""
    return binary.endswith(".test") and not any(
        arg.lstrip("-").partition("=")[0] == "test.list" for arg in argv[1:] if arg.startswith("-"))


def postgres_names(argv: list[str], binary: str, environment: dict[bytes, bytes]) -> list[str]:
    """The configured PG_VARS for a test run; [] for a non-test binary or a -test.list invocation."""
    if not runs_tests(argv, binary):
        return []
    return [name for name in PG_VARS if environment.get(name.encode())]


def postgres_selector(environment: dict[bytes, bytes]) -> dict:
    """The row's postgres_selector: what SELECTOR holds in environment, the one the binary is given, as
    its state, and for a value that is one of PG_VARS that name and whether its own value is not
    empty. It compares bytes alone, so a value that is no UTF-8 is `unsupported`, and it keeps no
    value of either variable."""
    value = environment.get(SELECTOR)
    if value is None:
        return {"state": "unset"}
    if not value:
        return {"state": "empty"}
    for name in PG_VARS:
        if value == name.encode():
            return {"state": "named", "variable": name, "named_nonempty": bool(environment.get(value))}
    return {"state": "unsupported"}


def pg_counters() -> str | None:
    """The pg-counters to read with: GO_CPU_PG_COUNTERS, else $RUNNER_TEMP/pg-counters, the first
    that is an executable file; None when neither is."""
    runner_temp = os.environ.get("RUNNER_TEMP")
    in_runner_temp = runner_temp and os.path.join(runner_temp, "pg-counters")
    for path in (os.environ.get("GO_CPU_PG_COUNTERS"), in_runner_temp):
        if path and os.path.isfile(path) and os.access(path, os.X_OK):
            return path
    return None


def counters_lines(out: bytes) -> list[dict] | None:
    """pg-counters' lines, or None when one is no such line: a JSON object whose vars are names,
    its var the first of them, with read_s seconds and either unread or what names its server."""
    lines = []
    seen = set()
    for text in out.splitlines():
        try:
            line = json.loads(text)
        except ValueError:
            return None
        if not (
            isinstance(line, dict)
            and isinstance(line.get("vars"), list)
            and line["vars"]
            and all(isinstance(name, str) for name in line["vars"])
            and line.get("var") == line["vars"][0]
            and isinstance(line.get("read_s"), (int, float))
            and not isinstance(line["read_s"], bool)
            and math.isfinite(line["read_s"]) and line["read_s"] >= 0
            and (isinstance(line.get("unread"), str) or all(f in line for f in SERVER_FIELDS))
        ):
            return None
        if len(set(line["vars"])) != len(line["vars"]) or seen.intersection(line["vars"]):
            return None
        seen.update(line["vars"])
        lines.append(line)
    return lines


def run_counters(
    reader: str | None, names: list[str], environment: dict[bytes, bytes]
) -> tuple[list[dict], str | None]:
    """Run reader over names, given environment: its lines, or none and why there are none."""
    if reader is None:
        return [], NO_READER
    try:
        done = subprocess.run(
            [reader, *names],
            env=environment,
            stdin=subprocess.DEVNULL,
            stdout=subprocess.PIPE,
            stderr=subprocess.DEVNULL,
            timeout=PG_COUNTERS_BOUND_S,
            check=False,
        )
    except subprocess.TimeoutExpired:
        # run has killed and reaped it.
        return [], TIMEOUT
    lines = counters_lines(done.stdout) if done.returncode == 0 else None
    return (lines, None) if lines else ([], NO_READER)


def read_counters(reader: str | None, names: list[str], environment: dict[bytes, bytes]) -> dict:
    """One reading of the servers names name: pg-counters' `lines`, `unread`, the reason the run
    gave none or None, `seconds`, its duration, and the actual wall-clock read_start/read_end.
    The times bracket the whole invocation, including a failed reader."""
    read_start = time.time()
    started = time.monotonic()
    try:
        lines, unread = run_counters(reader, names, environment)
    except Exception:
        # A reader that cannot start, or fails in any other way, is no reading, and no reading may
        # stop the binary's run.
        lines, unread = [], NO_READER
    return {"lines": lines, "unread": unread, "seconds": time.monotonic() - started,
            "read_start": read_start, "read_end": time.time()}


def postgres_field(names: list[str], before: dict, after: dict) -> list[dict]:
    """The row's postgres: an entry for each server of the reading before the binary, then for each
    variable of names that reading named in no line, each joined to the reading after the binary
    through its first variable."""

    def by_name(reading: dict) -> dict[str, dict]:
        found: dict[str, dict] = {}
        for line in reading["lines"]:
            for name in line["vars"]:
                found.setdefault(name, line)
        return found

    def unread(reading: dict, line: dict | None) -> str | None:
        return reading["unread"] or (NO_READER if line is None else line.get("unread"))

    def read_s(reading: dict, line: dict | None) -> float:
        return reading["seconds"] if line is None else line["read_s"]

    before_of, after_of = by_name(before), by_name(after)
    groups = [line["vars"] for line in before["lines"]]
    groups += [[name] for name in names if name not in before_of]
    covered = {name for group in groups for name in group}
    groups += [[name] for name in after_of if name not in covered]
    entries = []
    for group in groups:
        first, then = before_of.get(group[0]), after_of.get(group[0])
        entry = {"var": group[0], "vars": group}
        # Keep both windows even for an unread server. No timestamp is invented for a reader
        # invocation that did not happen.
        for phase, reading, line in (("before", before, first), ("after", after, then)):
            entry[phase] = {k: v for k, v in (line or {}).items() if k not in LINE_ONLY}
            for key in ("read_start", "read_end"):
                if key in reading:
                    entry[phase][key] = reading[key]
        reason = unread(before, first) or unread(after, then)
        if not reason and set(first["vars"]) != set(then["vars"]):
            reason = "server variable groups changed"
        if reason:
            entry["unread"] = reason
        else:
            entry.update({field: first[field] for field in SERVER_FIELDS})
        entry["read_s"] = round(read_s(before, first) + read_s(after, then), 6)
        entries.append(entry)
    return entries


def end_as(status: int) -> None:
    """Exit as the binary did: with its exit status, or by the signal that ended it, which the
    wrapper's caller then sees as it would have seen the binary's."""
    if os.WIFSIGNALED(status):
        number = os.WTERMSIG(status)
        # SIGKILL and SIGSTOP take no handler, so there is none to reset.
        with contextlib.suppress(OSError, ValueError):
            signal.signal(number, signal.SIG_DFL)
        signal.pthread_sigmask(signal.SIG_UNBLOCK, [number])
        os.kill(os.getpid(), number)
        # Only a signal whose default is not to end the process gets here.
        os._exit(128 + number)
    os._exit(os.WEXITSTATUS(status))


def bazel_go_test(executable: str) -> str | None:
    """The package of the rules_go test executable Bazel runs, from the workspace's root, or None
    when the executable is none (its directory is not `<name>_`) or TEST_TARGET names no package."""
    directory, name = os.path.split(executable)
    if os.path.basename(directory) != name + "_":
        return None
    package, colon, _ = os.environ.get("TEST_TARGET", "").lstrip("@").partition(":")
    if not colon or not package.startswith("//"):
        return None
    return package[2:]


def bazel_import_path(package: str) -> str | None:
    """Resolve a target's package with its nearest go.mod, as bazel-test's post-run converter does."""
    workspace = os.environ.get("GITHUB_WORKSPACE")
    if not workspace:
        return None
    directory = package
    while True:
        try:
            with open(os.path.join(workspace, directory, "go.mod"), encoding="utf-8") as module:
                for line in module:
                    words = line.split()
                    if len(words) >= 2 and words[0] == "module":
                        path = words[1].strip('"')
                        suffix = os.path.relpath(package or ".", directory or ".")
                        return path + ("/" + suffix if suffix != "." else "")
                return None
        except FileNotFoundError:
            if not directory:
                return None
            directory = os.path.dirname(directory)
        except OSError:
            return None


def bazel_number(name: str) -> int | None:
    value = os.environ.get(name, "")
    return int(value) if value.isascii() and value.isdecimal() else None


def write_bytes(descriptor: int, block: bytes) -> None:
    """Write every byte, including after a short write."""
    remaining = memoryview(block)
    while remaining:
        remaining = remaining[os.write(descriptor, remaining):]


class LiveEvents:
    """Tee the two channels without giving test2json ownership of the tested process.

    Only the main thread waits for and signals the binary. The pump starts after its fork, and
    a wake pipe ends it after reaping: a descendant that kept an output open cannot keep the
    wrapper waiting for EOF. Drain bytes already available, without waiting for that descendant.
    """

    def __init__(self, directory: str, row_id: str, package: str | None, clean_env: dict[bytes, bytes], in_child) -> None:
        self.path = os.path.join(os.path.dirname(os.path.abspath(directory)), "live", row_id + ".jsonl")
        self.relative = "live/" + row_id + ".jsonl"
        self.unread = None
        self.converter = None
        self.pump = None
        self.wake = None
        self.output = None
        self.output_pump = None
        if package is None:
            self.unread = "no package import path"
            return
        converter = os.environ.get("GO_CPU_TEST2JSON")
        if not converter or not os.path.isabs(converter):
            self.unread = "cannot start test2json"
            return
        try:
            os.makedirs(os.path.dirname(self.path), exist_ok=True)
            self.output = open(self.path, "xb", buffering=0)
        except OSError:
            self.unread = "cannot write live events"
            return
        try:
            # The converter inherits no unrelated descriptors and no database recording context.
            # Its process and CPU are separate from wait4(binary), including on a failed test.
            self.converter = subprocess.Popen(
                [converter, "-t", "-p", package],
                stdin=subprocess.PIPE, stdout=subprocess.PIPE, stderr=subprocess.DEVNULL,
                env=clean_env,
                preexec_fn=in_child,
            )
        except (OSError, subprocess.SubprocessError):
            self.unread = "cannot start test2json"
            self._abort_init()
            return
        # NewConverter emits its start event before it reads input. Wait for that real event
        # before starting the binary: converter startup must not timestamp buffered tests.
        first = self.converter.stdout.readline()
        if not first:
            self.unread = "test2json failed"
            self._abort_init()
            return
        try:
            write_bytes(self.output.fileno(), first)
        except OSError:
            self.unread = "cannot write live events"
            self._abort_init()

    def _abort_init(self) -> None:
        if self.converter is not None:
            with contextlib.suppress(OSError):
                self.converter.stdin.close()
            self.converter.wait()
            self.converter.stdout.close()
            self.converter = None
        if self.output is not None:
            self.output.close()
            self.output = None
        with contextlib.suppress(OSError):
            os.unlink(self.path)

    def start(self, process: subprocess.Popen) -> None:
        self.wake = os.pipe()

        def output_pump() -> None:
            for block in iter(lambda: os.read(self.converter.stdout.fileno(), 65536), b""):
                try:
                    write_bytes(self.output.fileno(), block)
                except OSError:
                    self.unread = "cannot write live events"
            self.converter.stdout.close()

        self.output_pump = threading.Thread(target=output_pump)
        self.output_pump.start()

        def pump() -> None:
            channels = {process.stdout.fileno(): 1, process.stderr.fileno(): 2}
            for descriptor in channels:
                os.set_blocking(descriptor, False)
            stopping = False
            while channels:
                ready, _, _ = select.select([*channels, self.wake[0]], [], [], 0 if stopping else None)
                if self.wake[0] in ready:
                    stopping = True
                    ready.remove(self.wake[0])
                if stopping and not ready:
                    break
                for descriptor in ready:
                    try:
                        block = os.read(descriptor, 65536)
                    except BlockingIOError:
                        continue
                    if not block:
                        del channels[descriptor]
                        continue
                    try:
                        write_bytes(channels[descriptor], block)
                    except OSError:
                        # A closed destination must not leave the binary blocked on our pipe.
                        (process.stdout if channels[descriptor] == 1 else process.stderr).close()
                        del channels[descriptor]
                    if self.unread is None:
                        try:
                            write_bytes(self.converter.stdin.fileno(), block)
                        except OSError:
                            self.unread = "live stream failed"
            process.stdout.close()
            process.stderr.close()

        self.pump = threading.Thread(target=pump)
        self.pump.start()

    def finish(self) -> dict:
        if self.pump is not None:
            os.write(self.wake[1], b"x")
            self.pump.join()
            for descriptor in self.wake:
                os.close(descriptor)
        if self.converter is not None:
            with contextlib.suppress(OSError):
                self.converter.stdin.close()
            if self.output_pump is not None:
                self.output_pump.join()
            else:
                self.converter.stdout.close()
            if self.converter.wait() and self.unread is None:
                self.unread = "test2json failed"
        if self.output is not None:
            self.output.close()
        if self.unread is not None:
            with contextlib.suppress(OSError):
                os.unlink(self.path)
            return {"live": None, "live_unread": self.unread}
        return {"live": self.relative}


def run_and_record(argv: list[str], directory: str, cwd: str, binary: str, bazel: bool = False) -> None:
    """Run the binary as a child, wait for it, write its row, and exit as it did."""
    global _child
    wrapper_pid = os.getpid()
    go_pid = os.getppid()
    parent = os.environ.get("GO_CPU_PARENT") or None
    environment = exec_environment()
    # testdbcost records only where DATABASE_COST_DIR names a directory: a binary on a runner whose
    # environment names none records its spans beside the rows, as the bazel-test action's do.
    runner_temp = environment.get(b"RUNNER_TEMP")
    if runner_temp and not environment.get(b"DATABASE_COST_DIR"):
        environment[b"DATABASE_COST_DIR"] = os.path.join(runner_temp, b"go-test-events", b"database-cost")
    try:
        prctl = ctypes.CDLL(None, use_errno=True).prctl
    except (OSError, AttributeError):
        prctl = None

    def in_child() -> None:
        # This runs in the child between its fork and its exec. The kernel SIGKILLs the child
        # when the wrapper dies, so a wrapper go SIGKILLs at its timeout leaves no binary running;
        # a wrapper that died before the prctl took hold has already left the child to another
        # parent, and the child ends itself as the kernel would have.
        if prctl is not None:
            prctl(PR_SET_PDEATHSIG, signal.SIGKILL, 0, 0, 0)
        if os.getppid() != wrapper_pid:
            os.kill(os.getpid(), signal.SIGKILL)

    # A signal the caller left ignored stays ignored, in the wrapper and so in the binary, which
    # it would have been without the wrapper too.
    for number in FORWARDED:
        if signal.getsignal(number) != signal.SIG_IGN:
            signal.signal(number, forward)

    # The reading before the binary, outside its wall time. A signal that comes while it runs
    # waits in _early for the binary.
    names = postgres_names(argv, binary, environment)
    clean_env = {k: v for k, v in environment.items() if k not in NOT_FOR_PG_COUNTERS} if (names or bazel) else {}
    if names:
        reader = pg_counters()
        before = read_counters(reader, names, clean_env)

    start_ns = time.time_ns()
    started = time.monotonic_ns()
    row_id = f"{start_ns}-{wrapper_pid}"
    if binary.endswith(".test"):
        environment[b"GO_CPU_PARENT"] = row_id.encode()
    # Read from the environment Popen gives the binary below, after its last change.
    selector = postgres_selector(environment) if runs_tests(argv, binary) else None
    capture = None
    if bazel:
        import_path = bazel_import_path(cwd)
        capture = LiveEvents(directory, row_id, import_path, clean_env, in_child)
    streams = {"stdout": subprocess.PIPE, "stderr": subprocess.PIPE} if capture and capture.unread is None else {}
    if bazel:
        # Converter startup is outside the binary's wall window, like its counter probes.
        start_ns = time.time_ns()
        started = time.monotonic_ns()
    try:
        # close_fds=False: the binary gets every descriptor the wrapper was given, as an exec
        # would give it. The wrapper's own descriptors are close-on-exec, as Python opens them.
        process = subprocess.Popen(argv, env=environment, close_fds=False, preexec_fn=in_child, **streams)
    except (OSError, subprocess.SubprocessError) as error:
        cannot_start(error)
    _child = process.pid
    for number in _early:
        forward(number, None)
    if streams:
        capture.start(process)

    # WNOWAIT leaves the binary a zombie, whose /proc/<pid>/stat still holds its own CPU and its
    # children's apart; the reap after it gives the rusage of the two together. Python retries
    # both waits itself when a forwarded signal interrupts them (PEP 475).
    os.waitid(os.P_PID, _child, os.WEXITED | os.WNOWAIT)
    wall = (time.monotonic_ns() - started) / 1e9
    self_user, self_sys, children_user, children_sys = proc_times(_child)
    # Forwarding stops before the reap, after which the pid may be another process's.
    pid, _child = _child, 0
    _, status, usage = os.wait4(pid, 0)
    live = capture.finish() if capture else None
    capture_end_ns = time.time_ns() if capture else None
    # The reading after the binary, of use only where the one before it read a server.
    if names:
        after = {"lines": [], "unread": NO_READER, "seconds": 0.0}
        if any("unread" not in line for line in before["lines"]):
            after = read_counters(reader, names, clean_env)

    try:
        row = {
            "v": 1,
            "id": row_id,
            "parent": parent,
            "go_pid": go_pid,
            "pid": pid,
            "job": os.environ.get("GITHUB_JOB") or None,
            "step": os.environ.get("GITHUB_ACTION") or None,
            "cwd": cwd,
            "binary": binary,
            "args": argv[1:],
            "start": round(start_ns / 1e9, 6),
            "wall_s": seconds(wall),
            "user_s": seconds(usage.ru_utime),
            "sys_s": seconds(usage.ru_stime),
            "self_user_s": seconds(self_user),
            "self_sys_s": seconds(self_sys),
            "children_user_s": seconds(children_user),
            "children_sys_s": seconds(children_sys),
            "maxrss_kib": usage.ru_maxrss,
            "exit": os.WEXITSTATUS(status) if os.WIFEXITED(status) else None,
            "signal": os.WTERMSIG(status) if os.WIFSIGNALED(status) else None,
        }
        if bazel:
            row.update(
                target=os.environ.get("TEST_TARGET"), package_dir=cwd, import_path=import_path,
                shard=bazel_number("TEST_SHARD_INDEX"), shards=bazel_number("TEST_TOTAL_SHARDS"),
                run=bazel_number("TEST_RUN_NUMBER"), attempt=None,
                attempt_unread="Bazel does not expose the test attempt",
                unit=os.environ.get("GO_CPU_UNIT"), leg=os.environ.get("GO_CPU_LEG"),
                test_xml=os.environ.get("XML_OUTPUT_FILE"),
                capture_end=((capture_end_ns + 999) // 1000) / 1e6 if live.get("live") else None,
                **live,
            )
        if runs_tests(argv, binary):
            row["postgres"] = postgres_field(names, before, after) if names else []
            row["postgres_selector"] = selector
        write_row(directory, row_id, row)
    except Exception:
        # Dropped in silence: no test result may depend on the record.
        pass
    end_as(status)


def main() -> None:
    argv = sys.argv[1:]
    bazel = argv[:1] == ["--bazel"]
    if bazel:
        argv = argv[1:]
    if not argv:
        sys.stderr.write("go-cpu-exec: usage: go-cpu-exec.py [--bazel] <binary> [<argument>...]\n")
        os._exit(2)
    directory = record_directory()
    if directory is None:
        become(argv)
    elif not bazel:
        run_and_record(argv, directory, cwd_field(), os.path.basename(argv[0]))
    elif (package := bazel_go_test(argv[0])) is not None:
        run_and_record(argv, directory, package, os.path.basename(package) + ".test", bazel=True)
    else:
        become(argv)


if __name__ == "__main__":
    main()
