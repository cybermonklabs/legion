#!/usr/bin/env python3
"""Run a command and say how much memory the largest process of its tree used, failing when the
peak passes RACE_MEM_LIMIT_KB, also when the command itself passed.

A Go test target that sets race_memory_limit_kb (bazel/go/defs.bzl) runs its test binary under
this script: bazel/tools/with-tools.sh runs it, after the target's tools are resolved and before
the binary, so the tree it watches is the test binary and every process the test starts (a go
build and the binary it builds, say). The servers a target's `services` start are svcinit's
children, outside that tree.

The script samples beside the command rather than reading the peak once it ends, because a run the
kernel's out-of-memory killer takes leaves no number behind: it writes a line every 5 s as the run
goes, naming the tests running at that moment and the largest process of the tree, so the last
lines before a kill name what was running and how big it was. A paused parallel test is not
running, and a line names at most NAMES_BYTES of tests, counting the rest, so every line stays one
a log reader can take.

The number is one process, the largest of the tree, and not a sum over it: one race binary is
what grows, and a total over the test binary, a compiler's children and the binary it builds would
hide which of them it was. The peak is that process's `VmHWM`, the kernel's own high-water mark of
resident memory, because it sees what happens between two samples; the largest sampled `VmRSS` is
the fallback for a kernel that reports no `VmHWM` (gVisor is one), and it can miss a peak that
rose and fell inside one 5-second gap. choose_peak() says which of the two a run used, and so does
the last line of the log. Either number is read from a process that was alive when the walk read
it, so what a test binary grows to in its last seconds is never seen: the next walk finds it gone.

Usage: RACE_MEM_LIMIT_KB=<kB> race_memory.py <command> [args...]

It has no options of its own: everything after the script name is the command. The command's
stdout is read line by line as UTF-8, a byte that is not UTF-8 read as U+FFFD, and every line goes
to this script's stdout as it came; the running tests are read from the test2json framing lines a
rules_go test binary writes (framed_event). The command's stderr is not touched.
"""

import os
import signal
import subprocess
import sys
import threading
import time
from collections.abc import Callable, Iterable, Mapping
from dataclasses import dataclass
from pathlib import Path

SAMPLE_SECONDS = 5.0

PGREP_SECONDS = 5.0

# The framing words, lowered, after which a test is not running: "pass", "fail" and "skip" end it,
# and a parallel test reports "pause" at its t.Parallel call and "cont" when the test binary lets
# it go on, running nothing in between. In a package whose tests are parallel most of them sit
# paused while a few run, so a paused test is not named as running. "Running" is what the lines
# say: a test that started or went on and has not paused or ended since. A parent waiting for its
# parallel subtests stays named, since no line says it waits.
NOT_RUNNING_ACTIONS = frozenset({"pass", "fail", "skip", "pause"})
RUN_ACTIONS = frozenset({"run", "cont"})

# The byte test binaries run with -test.v=test2json put before each framing line ("=== RUN   TestA",
# "--- PASS: TestA (0.00s)"), so that a line of a test's own output is never read as one. rules_go's
# wrapper (bzltestutil.Wrap, under GO_TEST_WRAP_TESTV=1 in .bazelrc's ci config) writes these
# lines to stdout as text; it makes JSON of them only for its own test.xml.
FRAMING = "\x16"

# A line names at most this many bytes of test names, then says how many more run. A log reader
# must be able to take every line: `gh run view --log` and `--log-failed` up to gh 2.105 read the
# log with Go's bufio.Scanner, which stops at the first line over 64 KiB, prints nothing after it
# and exits 0. The document service's race tests never had more than 17 tests running at once,
# 1,201 bytes of names, so the cap drops no name of a run like theirs; what passes the cap is
# counted, not named.
NAMES_BYTES = 2048


def status_field(text: str, field: str) -> str | None:
    r"""The value of one `/proc/<pid>/status` field, or None when the kernel gives no such line.

    Split only at "\n": str.splitlines() also breaks at "\r", "\v", "\f", "\x1c" to "\x1e",
    "\x85", "\u2028" and "\u2029", which may occur unescaped in a process's name. A name such as
    "a\x1eTgid:\t1" must not pass for a `Tgid:` line.

    Linux escapes "\n" and "\\" in names; gVisor does not. Name is the first field and the only
    free-text one, so read it from the front. For every other field, start at the last Tgid:
    line, or at the first line when the text has none. The real Tgid line follows all of Name,
    forged lines included, so a text that has one skips every line forged inside Name even when
    the requested field, such as VmHWM on gVisor, is absent.
    """
    head = field + ":"
    lines = text.split("\n")
    if field != "Name":
        last = max((i for i, line in enumerate(lines) if line.startswith("Tgid:")), default=0)
        lines = lines[last:]
    for line in lines:
        if line.startswith(head):
            return line[len(head) :].strip()
    return None


def status_kb(text: str, field: str) -> int | None:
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


def children_listed(pid: int) -> bool:
    """Whether this kernel lists a process's children (/proc/<pid>/task/<tid>/children), which
    kernel_children reads; a kernel built without CONFIG_PROC_CHILDREN gives no such file."""
    return Path(f"/proc/{pid}/task/{pid}/children").exists()


class ChildrenUnread(Exception):
    """A process's children could not be read, so a walk saw only part of the tree."""


# The errors of a read of /proc/<pid>/... whose process or thread is gone: its files gone before the
# open (FileNotFoundError) or under it (ProcessLookupError). Any other error is a file of a live
# process that could not be read (EACCES, EIO), which ChildrenUnread reports.
GONE = (FileNotFoundError, ProcessLookupError)


def kernel_children(pid: int) -> list[int]:
    """pid's children by the kernel's own lists of each of its threads' children, as
    scripts/e2e/lib/process-tree.sh's proc_children reads them: only pid's own files are read. A
    process or thread that exits between the list and the read has none to give; a list that
    cannot be read otherwise raises ChildrenUnread."""
    try:
        tasks = list(Path(f"/proc/{pid}/task").iterdir())
    except GONE:
        return []
    except OSError as error:
        raise ChildrenUnread(f"/proc/{pid}/task could not be read: {error}") from error
    found: list[int] = []
    for task in tasks:
        try:
            listed = (task / "children").read_text()
        except GONE:
            continue
        except OSError as error:
            raise ChildrenUnread(f"{task}/children could not be read: {error}") from error
        found.extend(int(child) for child in listed.split())
    return found


def pgrep_children(pid: int) -> list[int]:
    """pid's children by `pgrep -P`, for a kernel that lists none (children_listed), as
    process-tree.sh's proc_children asks it there. pgrep reads every process's stat, so it runs
    under PGREP_SECONDS; a pgrep that does not end there, or fails (a status other than 0 or 1,
    including a signal death, where 1 is no child), raises ChildrenUnread, so no walk reads either
    as a process with no children."""
    try:
        done = subprocess.run(
            ["pgrep", "-P", str(pid)], capture_output=True, text=True, timeout=PGREP_SECONDS
        )
    except subprocess.TimeoutExpired as late:
        raise ChildrenUnread(f"pgrep -P {pid} did not end within {PGREP_SECONDS:g} s") from late
    except OSError as error:
        raise ChildrenUnread(f"pgrep -P {pid} could not run: {error}") from error
    if done.returncode not in (0, 1):
        raise ChildrenUnread(f"pgrep -P {pid} exited {done.returncode}: {done.stderr.strip()}")
    return [int(child) for child in done.stdout.split()]


def tree_statuses(
    root_pid: int, children: Callable[[int], list[int]] = kernel_children
) -> list[str]:
    r"""The `/proc/<pid>/status` text of the command's own process and of every descendant of it.

    The tree is walked from root_pid depth first, each process's children by `children`: the
    kernel's own lists (kernel_children) by default, so only the files of the command's own
    processes are read. Unrelated processes' files can block indefinitely. Where the kernel lists
    no children (children_listed), run passes pgrep_children instead, propagating ChildrenUnread.
    A process that exits between the list and the read is skipped (GONE), which is the common case
    while a test builds: a compiler's children come and go while the sampler walks. A live
    process's status file that cannot be read (any other OSError) raises ChildrenUnread, as an
    unread list of children does.

    A process's name is whatever bytes it gave itself (prctl(PR_SET_NAME), /proc/self/comm, its
    executable's file name).
    Decode invalid UTF-8 bytes as U+FFFD so a process's name cannot stop the walk.
    """
    found: list[str] = []
    seen: set[int] = set()
    stack = [root_pid]
    while stack:
        pid = stack.pop()
        if pid in seen:
            continue
        seen.add(pid)
        try:
            raw = Path(f"/proc/{pid}/status").read_bytes()
        except GONE:
            continue
        except OSError as error:
            raise ChildrenUnread(f"/proc/{pid}/status could not be read: {error}") from error
        text = raw.decode("utf-8", errors="replace")
        # On gVisor, /proc/<pid>/task/<tid>/children also lists thread IDs. Skipping non-leaders
        # avoids O(T^2) duplicate walks and a thread's Name replacing the process's comm;
        # this is a no-op on Linux.
        tgid = status_field(text, "Tgid")
        if tgid is not None and tgid != str(pid):
            continue
        found.append(text)
        stack.extend(children(pid))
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
        sizes = f"VmRSS {self.rss_kb} kB in {printable(self.comm)}"
        if self.hwm_kb is not None:
            sizes += f", VmHWM {self.hwm_kb} kB"
        return f"race memory: at {self.seconds:.1f} s, {sizes}; tests running: {self.tests}"


def printable(name: str) -> str:
    """Escape nonprintable name characters for the log."""
    return "".join(c if c.isprintable() else repr(c)[1:-1] for c in name)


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
    """The tests the framing lines say are running, kept by the thread reading the command's
    stdout and read by the thread sampling memory."""

    def __init__(self) -> None:
        self._lock = threading.Lock()
        self._running: set[str] = set()

    def record(self, event: dict) -> None:
        """Fold in one event, an action and the test it names."""
        name = event.get("Test")
        if not name:
            return
        action = event.get("Action")
        with self._lock:
            if action in RUN_ACTIONS:
                self._running.add(name)
            elif action in NOT_RUNNING_ACTIONS:
                self._running.discard(name)

    def names(self) -> str:
        """The running tests, sorted, as named() writes them."""
        with self._lock:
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

    A line of the script's own starts a line of the log: the command's output can end a write
    mid-line (a print with no newline), and a sample written straight after it would make one line
    of both, as long as the two together.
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


def framed_event(line: str) -> dict | None:
    """The event a test2json framing line stands for, or None for any other line.

    `=== RUN   TestA`, `=== PAUSE`, `=== CONT`, `=== NAME`, and the `--- PASS: TestA (0.00s)`,
    `--- FAIL` and `--- SKIP` reports (indented four spaces a level where no FRAMING leads them),
    with the FRAMING byte stripped where it leads, as cmd/test2json reads them: the action is the
    word lowered and the test the name after it.
    """
    text = line.removeprefix(FRAMING).rstrip("\r\n")
    report = text.lstrip(" ")
    if text.startswith("=== "):
        action, _, name = text[len("=== "):].partition(" ")
    elif report.startswith("--- "):
        action, _, name = report[len("--- "):].partition(": ")
        name = name.rsplit(" (", 1)[0]
    else:
        return None
    name = name.strip()
    if not name:
        return None
    return {"Action": action.lower(), "Test": name}


def pump(stream: Iterable[str], tests: RunningTests, log: Log) -> None:
    """Pass the command's stdout through, each line whole, telling `tests` what its framing lines
    say. Once a line led by FRAMING has come, as cmd/test2json reads a stream, only such lines are
    framing, so a test's own `--- FAIL:` text is not."""
    framing = False
    for line in stream:
        log.write(line)
        framing = framing or line.startswith(FRAMING)
        if not framing or line.startswith(FRAMING):
            framed = framed_event(line)
            if framed is not None:
                tests.record(framed)


def limit_from_env(environ: Mapping[str, str]) -> int:
    """The limit in kB, RACE_MEM_LIMIT_KB, a whole number above 0.

    A missing or bad value raises ValueError naming it, at most its first 64 characters as every
    line of this script is bounded, which is the message the caller prints.
    """
    raw = environ.get("RACE_MEM_LIMIT_KB", "")
    shown = repr(raw[:64]) + (f" and {len(raw) - 64} more characters" if len(raw) > 64 else "")
    try:
        limit = int(raw)
    except ValueError:
        raise ValueError(f"RACE_MEM_LIMIT_KB is {shown}, not a number of kB") from None
    if limit <= 0:
        raise ValueError(f"RACE_MEM_LIMIT_KB is {shown}, not a number of kB above 0")
    return limit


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
    # Popen decodes child stdout as UTF-8, replacing invalid bytes with U+FFFD.
    # Python 3.7+ normally enables UTF-8 mode under LC_ALL=C. Set stdout's encoding explicitly
    # for a C/POSIX locale with UTF-8 mode disabled (PYTHONUTF8=0 or -X utf8=0).
    if hasattr(sys.stdout, "reconfigure"):
        sys.stdout.reconfigure(encoding="utf-8", errors="replace")

    if not argv:
        print("race memory: give a command to run", file=sys.stderr)
        return 2
    try:
        limit_kb = limit_from_env(os.environ)
    except ValueError as problem:
        print(f"race memory: {problem}", file=sys.stderr)
        return 2
    return run(argv, limit_kb)


def run(argv: list[str], limit_kb: int) -> int:
    log = Log()
    log.line(f"race memory: the limit is {limit_kb} kB (RACE_MEM_LIMIT_KB)")

    # A deadline's TERM (bazel/sh/deadline.sh) or Bazel's reaches the whole process group. A test
    # binary under a deadline ignores it and writes its own failure, or Go's goroutine dump, a
    # moment later: this script keeps reading so that output reaches the log, and reports when the
    # command ends. A handler, not SIG_IGN, so the command starts with TERM's default action.
    signal.signal(signal.SIGTERM, lambda signum, frame: None)

    try:
        process = subprocess.Popen(
            argv, stdout=subprocess.PIPE, encoding="utf-8", errors="replace", bufsize=1
        )
    except OSError as error:
        print(f"race memory: cannot run {argv[0]}: {error}", file=sys.stderr)
        return 127

    tests = RunningTests()
    reader = threading.Thread(target=pump, args=(process.stdout, tests, log), daemon=True)
    reader.start()

    # The peak and the highest sample are folded in walk by walk rather than kept as every text
    # sampled: a forty-minute package at one walk every five seconds is hundreds of walks of a
    # tree that is itself hundreds of processes while a test builds, and this script runs inside
    # the memory it measures. The Sample already carries both of the walk's numbers, so nothing
    # is read twice.
    peak_hwm_kb = 0
    peak_rss_kb = 0
    highest: Sample | None = None
    started = time.monotonic()
    children = kernel_children
    if not children_listed(process.pid):
        children = pgrep_children
        log.line(
            f"race memory: this kernel lists no process's children (/proc/{process.pid}/task/"
            f"{process.pid}/children), so each walk finds the command's descendants with pgrep -P"
        )
    # Walks that could not read a process's children (ChildrenUnread).
    unread = 0
    while True:
        try:
            walked = tree_statuses(process.pid, children)
        except ChildrenUnread as missed:
            if unread == 0:
                log.line(f"race memory: a walk saw only part of the tree: {missed}")
            unread += 1
            walked = []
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
    status = process.wait()

    peak_kb, field = choose_peak(peak_hwm_kb, peak_rss_kb)
    log.line(f"race memory: the peak was {peak_kb} kB ({field}), the limit {limit_kb} kB")

    if peak_kb > limit_kb:
        log.line(decision_line(peak_kb, field, limit_kb, highest))

    # The exit rule, decided here and not before, because the command has ended by now: a
    # command that failed on its own keeps its status, since the tests' own failure is what the
    # target must report; otherwise a peak past the limit fails it, the line above naming the
    # tests that were running at the highest sample; otherwise a run whose tree the sampler did
    # not read whole, or never read at all, fails it, since its limit was not checked.
    if status != 0:
        # A signalled command has a negative returncode; report it as a shell does.
        return status if status > 0 else 128 - status
    if peak_kb > limit_kb:
        return 1
    if unread > 0:
        walks = "1 walk" if unread == 1 else f"{unread} walks"
        log.line(
            f"race memory: {walks} could not read the command's descendants, so the "
            "limit was not checked against the whole tree"
        )
        return 1
    if highest is None:
        log.line(
            "race memory: no walk read the command's process, so the limit was not checked"
        )
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
