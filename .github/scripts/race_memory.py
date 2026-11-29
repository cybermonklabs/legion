#!/usr/bin/env python3
"""Run a command and say how much memory the largest process of its tree used, failing when the
peak passes a limit. It exists for envoy-go-race-docs (dispatch://INFRA-1085), the job that
race-tests the document service alone: the runner killed it three times for memory, and a job
the kernel's out-of-memory killer takes leaves no number behind to argue with.

The sampler runs beside the command rather than `/usr/bin/time -v` around it because a killed
run must still say something. `go test` buffers a package's output until the package ends, and
`/usr/bin/time -v` prints its peak only after the command returns, so a run the runner kills has
neither: the log stops mid-step with no output at all, which is how this job failed. This script
writes a line every 5 s as the run goes, naming the tests running at that moment and the largest
process of the tree, so the last lines before a kill name what was running and how big it was.
A paused parallel test is not running, and a line names at most NAMES_BYTES of tests, counting
the rest, so every line stays one a log reader can take.

The number is one process, the largest of the tree, and not a sum over it: one race binary is
what grows, and a total over gotestsum, `go test`, the compiler's children and that binary would
hide which of them it was. The peak is that process's `VmHWM`, the kernel's own high-water mark
of resident memory, because it sees what happens between two samples; the largest sampled
`VmRSS` is the fallback for a kernel that reports no `VmHWM` (gVisor is one), and it can miss a
peak that rose and fell inside one 5-second gap. choose_peak() says which of the two a run used,
and so does the last line of the log. Either number is read from a process that was alive when
the walk read it, so what a test binary grows to in its last seconds is never seen: the next walk
finds it gone.

Usage: race_memory.py <command> [args...], where the command is gotestsum (or anything else) given
a `--jsonfile <path>` of its own, as .github/scripts/go-test.sh runs it with --race-memory:

    .github/scripts/race_memory.py gotestsum --format standard-verbose --jsonfile <path> \\
        --packages ./internal/dispatch/docs/ -- -race -count=1 -timeout 60m

It has no options of its own: everything after the script name is the command. RACE_MEM_LIMIT_KB
sets the limit in kB, 8388608 (8 GiB) when it is unset or empty. The tests running at each sample
are read from the file the command's `--jsonfile` names, as that file grows, since gotestsum's
standard output carries its own format and no `go test -json` stream: a command without one is
refused. The command's stdout is passed through line by line, between the sample lines, and its
stderr is not touched and goes straight to this script's. The exit is the command's own where
that failed, else 1 where the peak passed the limit although every test passed, else 0.
The command's jsonfile is the run's test2json events: go-test.sh names it in
$RUNNER_TEMP/go-test-events for the job's artifact, and this script only reads it, keeping no
copy of its own, so each event is in the artifact once.
"""

import json
import os
import subprocess
import sys
import threading
import time
from collections.abc import Iterable, Mapping
from dataclasses import dataclass
from pathlib import Path

# Half of a 16 GiB runner, so a run that grows past it but still fits on the runner turns the
# step red after it ends, with the peak and the tests named, rather than passing unnoticed.
DEFAULT_LIMIT_KB = 8388608

SAMPLE_SECONDS = 5.0

# The -json actions after which a test is not running: "pass", "fail" and "skip" end it, and a
# parallel test reports "pause" at its t.Parallel call and "cont" when go test lets it go on, running
# nothing in between. In a package whose tests are parallel most of them sit paused while a few
# run, so a paused test is not named as running. "output" carries the text and changes nothing.
# "Running" is what the events say: a test that started or went on and has not paused or ended
# since. A parent waiting for its parallel subtests stays named, since no event says it waits.
NOT_RUNNING_ACTIONS = frozenset({"pass", "fail", "skip", "pause"})
RUN_ACTIONS = frozenset({"run", "cont"})

# A line names at most this many bytes of test names, then says how many more run. A log reader
# must be able to take every line: `gh run view --log` and `--log-failed` up to gh 2.105 read the
# log with Go's bufio.Scanner, which stops at the first line over 64 KiB, prints nothing after it
# and exits 0. A sample that named every paused test of envoy-go-race-docs grew to 193,662 bytes
# and hid the rest of that job's log, its failing test and the step's own end, from such a reader
# (job 140239891619). That job's own events, replayed with paused tests left out, never had more
# than 17 tests running at once, 1,201 bytes of names, so the cap drops no name of a run like it;
# what passes the cap is counted, not named.
NAMES_BYTES = 2048


def status_field(text: str, field: str) -> str | None:
    """The value of one `/proc/<pid>/status` field, or None when the kernel gives no such line."""
    head = field + ":"
    for line in text.splitlines():
        if line.startswith(head):
            return line[len(head) :].strip()
    return None


def status_kb(text: str, field: str) -> int | None:
    """One `/proc/<pid>/status` size in kB, or None when the kernel gives no such line."""
    value = status_field(text, field)
    if value is None:
        return None
    return int(value.split()[0])


def choose_peak(hwm_kb: int | None, rss_kb: int) -> tuple[int, str]:
    """The peak of a run or of one walk, in kB, with the name of the number it comes from.

    It is the `VmHWM` where there is one, because that is the kernel's own high-water mark: it
    holds a peak reached between two samples. gVisor reports no `VmHWM`, so where there is none
    the answer is the `VmRSS` instead, which is only the highest moment this script happened to
    look at and can miss a higher one between samples. A run that saw neither peaks at 0 kB.
    """
    if hwm_kb:
        return hwm_kb, "VmHWM"
    return rss_kb, "VmRSS"


def tree_statuses(root_pid: int) -> list[str]:
    """The `/proc/<pid>/status` text of the command's own process and of every descendant of it.

    One pass over /proc reads each process's status once: the text carries the parent pid the tree
    is built from (`PPid:`) along with the sizes. A process that exits between the walk and the
    read is skipped, which is the common case under `go test`: the compiler's children come and go
    while the sampler walks. The walk reads every process on the machine, and a process's `Name:`
    is whatever bytes it set (prctl PR_SET_NAME), so the text is decoded with replacement: a
    strict decode ended the whole step on another process's name that was no UTF-8.
    """
    texts: dict[int, str] = {}
    children: dict[int, list[int]] = {}
    for entry in Path("/proc").iterdir():
        if not entry.name.isdigit():
            continue
        try:
            text = (entry / "status").read_text(errors="replace")
        except OSError:
            continue
        parent = status_field(text, "PPid")
        if parent is None:
            continue
        pid = int(entry.name)
        texts[pid] = text
        children.setdefault(int(parent), []).append(pid)

    found: list[str] = []
    seen: set[int] = set()
    stack = [root_pid]
    while stack:
        pid = stack.pop()
        if pid in seen:
            continue
        seen.add(pid)
        if pid in texts:
            found.append(texts[pid])
        stack.extend(children.get(pid, ()))
    return found


@dataclass(frozen=True)
class Sample:
    """One walk of the tree: when it was taken, the largest sizes it found, the command name of
    the process holding that largest `VmRSS`, and the tests running at that moment."""

    seconds: float
    rss_kb: int
    hwm_kb: int | None
    comm: str
    tests: str

    def line(self) -> str:
        sizes = f"VmRSS {self.rss_kb} kB in {self.comm}"
        if self.hwm_kb is not None:
            sizes += f", VmHWM {self.hwm_kb} kB"
        return f"race memory: at {self.seconds:.1f} s, {sizes}; tests running: {self.tests}"


def summarize(statuses: list[str], seconds: float, tests: str) -> Sample | None:
    """A Sample over one walk's texts, or None when the tree reported nothing: every process of it
    had exited by the time the sampler read their status."""
    biggest_rss = -1
    comm = "?"
    peak_hwm: int | None = None
    for text in statuses:
        rss = status_kb(text, "VmRSS")
        if rss is not None and rss > biggest_rss:
            biggest_rss = rss
            comm = status_field(text, "Name") or "?"
        hwm = status_kb(text, "VmHWM")
        if hwm is not None:
            peak_hwm = hwm if peak_hwm is None else max(peak_hwm, hwm)
    if biggest_rss < 0:
        return None
    return Sample(seconds=seconds, rss_kb=biggest_rss, hwm_kb=peak_hwm, comm=comm, tests=tests)


class RunningTests:
    """The tests the jsonfile's `go test -json` events say are running, folded in by Jsonfile
    before each sample and read by that sample, both on the main thread, so it takes no lock."""

    def __init__(self) -> None:
        self._running: set[str] = set()

    def record(self, event: dict) -> None:
        """Fold one -json event in. A package-level event carries no `Test` and changes nothing."""
        name = event.get("Test")
        if not name:
            return
        action = event.get("Action")
        if action in RUN_ACTIONS:
            self._running.add(name)
        elif action in NOT_RUNNING_ACTIONS:
            self._running.discard(name)

    def names(self) -> str:
        """The running tests, sorted, as named() writes them."""
        running = sorted(self._running)
        return named(running)


def named(tests: list[str]) -> str:
    """`none`, or the tests in their order, as many as NAMES_BYTES holds, then how many more run.

    The count is whole whatever the cap drops, so a line still says how many tests ran at once.
    """
    if not tests:
        return "none"
    shown: list[str] = []
    size = 0
    for name in tests:
        cost = len(name.encode()) + (2 if shown else 0)
        if size + cost > NAMES_BYTES:
            break
        shown.append(name)
        size += cost
    rest = len(tests) - len(shown)
    if not rest:
        return ", ".join(shown)
    if not shown:
        return f"{rest} running; the first name alone passes the line's {NAMES_BYTES}-byte cap"
    return f"{', '.join(shown)}, and {rest} more ({len(tests)} in all)"


class Log:
    """stdout, written by the reader thread and the sampler both, one whole write at a time.

    A line of the script's own starts a line of the log: the command's last output can end
    mid-line (a print with no newline before it exits), and a line written straight after it
    would make one line of both, as long as the two together.
    """

    def __init__(self) -> None:
        self._lock = threading.Lock()
        self._mid_line = False

    def write(self, text: str) -> None:
        with self._lock:
            self._write(text)

    def line(self, text: str) -> None:
        with self._lock:
            self._write(("\n" if self._mid_line else "") + text + "\n")

    def _write(self, text: str) -> None:
        if not text:
            return
        sys.stdout.write(text)
        sys.stdout.flush()
        self._mid_line = not text.endswith("\n")


def pump(stream: Iterable[str], log: Log) -> None:
    """Pass the command's stdout through, one whole line at a time, so a sample line never lands
    inside one of its lines. gotestsum's standard-verbose format is text, and carries no event the
    sampler could read; the jsonfile does (Jsonfile)."""
    for line in stream:
        log.write(line)


def jsonfile_of(command: list[str]) -> str | None:
    """The path the command's own `--jsonfile` names, written `--jsonfile <path>` or
    `--jsonfile=<path>`, read up to a `--`, after which the words are another program's (go test's,
    under gotestsum); None where it names none."""
    for index, word in enumerate(command[1:], start=1):
        if word == "--":
            return None
        if word == "--jsonfile":
            return command[index + 1] if index + 1 < len(command) else None
        if word.startswith("--jsonfile="):
            return word.split("=", 1)[1]
    return None


class Jsonfile:
    """The command's jsonfile, read as it grows: each whole line a `go test -json` event folded into
    the running tests, and a line still being written kept until its newline arrives. A file that
    is not there yet, before gotestsum creates it, has nothing to fold."""

    def __init__(self, path: str, tests: RunningTests) -> None:
        self._path = path
        self._tests = tests
        self._handle = None
        self._pending = ""

    def catch_up(self) -> None:
        """Fold in every whole line written since the last call."""
        if self._handle is None:
            try:
                self._handle = open(self._path, encoding="utf-8", errors="replace")
            except OSError:
                return
        chunk = self._handle.read()
        if not chunk:
            return
        *lines, self._pending = (self._pending + chunk).split("\n")
        for line in lines:
            try:
                event = json.loads(line)
            except ValueError:
                continue
            if isinstance(event, dict):
                self._tests.record(event)

    def close(self) -> None:
        if self._handle is not None:
            self._handle.close()


def limit_from_env(environ: Mapping[str, str]) -> tuple[int, str]:
    """The limit in kB and where it came from, for the first line of the log.

    A value that is not a number of kB raises ValueError naming that value, at most its first 64
    characters as every line of this script is bounded, which is the message the caller prints.
    """
    raw = environ.get("RACE_MEM_LIMIT_KB", "")
    if not raw.strip():
        return DEFAULT_LIMIT_KB, "the default; RACE_MEM_LIMIT_KB is unset"
    try:
        return int(raw), "RACE_MEM_LIMIT_KB"
    except ValueError:
        shown = repr(raw[:64]) + (f" and {len(raw) - 64} more characters" if len(raw) > 64 else "")
        raise ValueError(f"RACE_MEM_LIMIT_KB is {shown}, not a number of kB") from None


def decision_line(peak_kb: int, field: str, limit_kb: int, highest: Sample | None) -> str:
    """The line written when the peak passed the limit: the peak, the limit, and the highest
    sample of the run with the tests it had running.

    The warning about another moment is written only for a `VmHWM` peak, the one number the
    kernel can reach between two samples. A `VmRSS` peak is the highest sample itself, the very
    sample named in this line, so there is no other moment it could have belonged to.
    """
    where = (
        f"the highest sampled VmRSS, {highest.rss_kb} kB at {highest.seconds:.1f} s, "
        f"had these tests running: {highest.tests}"
        if highest is not None
        else "no sample saw the process tree"
    )
    line = f"race memory: the peak of {peak_kb} kB passed the limit of {limit_kb} kB; {where}."
    if field == "VmHWM":
        line += (
            " VmHWM can be reached between two samples, so the peak may belong to another moment."
        )
    return line


def main(argv: list[str]) -> int:
    if not argv:
        print(
            "race memory: give a command to run, for example: race_memory.py gotestsum "
            "--jsonfile <path> --packages ./... -- -race",
            file=sys.stderr,
        )
        return 2
    path = jsonfile_of(argv)
    if path is None:
        print(
            f"race memory: {argv[0]} is given no --jsonfile, and the tests running at each sample "
            "are read from that file as it grows; run it as .github/scripts/go-test.sh "
            "--race-memory does, with gotestsum's --jsonfile",
            file=sys.stderr,
        )
        return 2
    try:
        limit_kb, source = limit_from_env(os.environ)
    except ValueError as problem:
        print(f"race memory: {problem}", file=sys.stderr)
        return 2

    log = Log()
    log.line(f"race memory: the limit is {limit_kb} kB ({source}); the tests running are read from {path}")

    try:
        process = subprocess.Popen(argv, stdout=subprocess.PIPE, text=True, bufsize=1)
    except OSError as error:
        print(f"race memory: cannot run {argv[0]}: {error}", file=sys.stderr)
        return 127

    tests = RunningTests()
    jsonfile = Jsonfile(path, tests)
    reader = threading.Thread(target=pump, args=(process.stdout, log), daemon=True)
    reader.start()

    # The peak and the highest sample are folded in walk by walk rather than kept as every text
    # sampled: a forty-minute package at one walk every five seconds is hundreds of walks of a
    # tree that is itself hundreds of processes while the race binary compiles, and this script
    # runs inside the memory it measures. The Sample already carries both of the walk's numbers,
    # so nothing is read twice.
    peak_hwm_kb = 0
    peak_rss_kb = 0
    highest: Sample | None = None
    started = time.monotonic()
    while True:
        walked = tree_statuses(process.pid)
        jsonfile.catch_up()
        sample = summarize(walked, time.monotonic() - started, tests.names())
        if sample is not None:
            walk_kb, walk_field = choose_peak(sample.hwm_kb, sample.rss_kb)
            if walk_field == "VmHWM":
                peak_hwm_kb = max(peak_hwm_kb, walk_kb)
            else:
                peak_rss_kb = max(peak_rss_kb, walk_kb)
            # Strictly greater, so the first of equally high samples is the one kept.
            if highest is None or sample.rss_kb > highest.rss_kb:
                highest = sample
            log.line(sample.line())
        try:
            process.wait(timeout=SAMPLE_SECONDS)
        except subprocess.TimeoutExpired:
            continue
        break

    reader.join()
    if process.stdout is not None:
        process.stdout.close()
    jsonfile.close()
    status = process.wait()

    peak_kb, field = choose_peak(peak_hwm_kb, peak_rss_kb)
    log.line(f"race memory: the peak was {peak_kb} kB ({field}), the limit {limit_kb} kB")

    if peak_kb > limit_kb:
        log.line(decision_line(peak_kb, field, limit_kb, highest))

    # The exit rule, decided here and not before, because the command has ended by now: a
    # command that failed on its own keeps its status, since the tests' own failure is what the
    # step must report; otherwise a peak past the limit fails the step, the line above naming
    # the tests that were running at the highest sample; otherwise the step passes.
    if status != 0:
        # A signalled command has a negative returncode; report it as a shell does.
        return status if status > 0 else 128 - status
    if peak_kb > limit_kb:
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
