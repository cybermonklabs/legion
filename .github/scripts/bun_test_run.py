#!/usr/bin/env python3
"""Run one bun test command of a CI step, and leave the record bun_test_record.py describes: bun's
JUnit report where the job's upload looks for it, a marker of the run's start and, once bun has
ended, its exit status and its count of errors beside it.

    bun_test_run.py <name> bun test [ARGS...]
    bun_test_run.py <name> bun run <script> [ARGS...]

It runs the command with `--reporter=junit --reporter-outfile=<report>` added at its end.
The report is `$RUNNER_TEMP/bun-test-reports/<the working directory, from
GITHUB_WORKSPACE>/<name>.xml`. Before bun starts it writes `<report>.run` and, for a -t
(--test-name-pattern) pattern on the command line or in the script `bun run` runs, `<report>.t`;
once bun has ended, or could not start, it writes `<report>.exit`. bun's standard output reaches
the step as bun writes it. The wrapper's copier copies bun's standard error byte for byte.
The copier may walk a summary block before the wrapper reaps bun. At exit status 0 the wrapper
records zero errors regardless of what the copier found: bun 1.4.4 exits non-zero whenever its
summary counts an error. Each `Ran N tests across M files.` line may end a summary block. The
copier walks back over the preceding lines, split only at line feeds, ignoring ANSI codes.
A whole block starts at ` N pass` and may include `snapshots: ` and other count lines. Counts
must have 1 to 19 ASCII digits. A whole block sets the count to its ` N error` count, or zero
if it has none. If the walk encounters a line that is not a summary line, it leaves the count
unchanged. If it reaches the start of the trimmed 64 KiB buffer, it sets the count to null
even after an earlier whole block. At a non-zero status the count can also be null if bun
printed no whole block or the step's log reader stalled past DRAIN_SECONDS before the wrapper
reached it.
bun's report leaves out a file that did not load and an error between tests. When bun has ended,
the copy goes on for at most DRAIN_SECONDS more, for a process that still holds bun's standard
error.

When bun exits 0 and its run breaks a clause of bun_test_record.py's rule (bun 1.4.4 exits 0 and
writes no report when it cannot write its outfile, and when a test calls process.exit), the
wrapper exits 1 and names each clause. This fails the step for a plain run. For a run
`.github/scripts/harness-pool.sh` starts, the step that queues it passes. The pool's wait step
reports the wrapper's verdict, names the suite, and fails if the wrapper exits 1.
When bun exits non-zero, the wrapper exits with bun's status, and the record says why.

A SIGINT or SIGTERM sent to this script is passed to bun, and bun's exit status is still written.
On a cancel or a step's timeout-minutes the runner signals the step's shell alone, not this
script, so this script and bun run on until the job ends, and an upload before then finds the
run's marker with no `.exit`: clause 1 makes that run unknown.

Exit status: bun's, 1 as above, 127 when bun could not start, or 2, before bun starts, when this
was called wrongly: a name NAME does not match; a command that is not `bun test` or `bun run`;
a command, or the script it runs, that names its own reporter or gives two -t patterns; a -t
pattern that is not a literal name, whether the pattern is attached to the flag or given as the
next word (bun_test_record.literal_fault); a name another run of the job took; a `bun run` from a
directory with no package.json (bun would run at the package's root, so each test's file would
be read from the wrong directory); a `bun run` that names no script; a package.json that does
not parse; a script name the package.json does not have; or a script with a line break or any
other form that is not one `bun test` command (bun gives the reporter flags to a script's last
command alone). It takes one prefix off a script: that of its package's test scripts, which
write the generated contract files first (CONTRACTS_PREFIX), or, for packages/dispatch's
test:harness alone, the build of contracts' dist/ that its Playwright listings read
(BUILD_PREFIX). It runs the `bun test` after the prefix alone, since the job wrote those files,
or made that build, in a step before. The wrapper also refuses to run outside a runner (no
RUNNER_TEMP or GITHUB_WORKSPACE, or a working directory outside GITHUB_WORKSPACE).
.github/scripts/check-workflow-files.sh's rule 10 (bun_test_steps.py) holds every bun test step of
ci.yaml's run to this script; its tests are in bun_test_reports.test.sh, which runs it with the
real bun.
"""
import json
import os
import re
import shlex
import signal
import subprocess
import sys
import threading
from pathlib import Path

sys.dont_write_bytecode = True
sys.path.insert(0, str(Path(__file__).resolve().parent))
from bun_test_record import (  # noqa: E402
    EXIT, MARKER, NAME, PATTERN, REPORTS_DIR, beside, literal_fault, read_run, report_of, write_exit)

PATTERN_FLAGS = ("-t", "--test-name-pattern")
ONE_BUN_TEST = re.compile(r"bun[ \t]+test(?:[ \t]+[^\s;&|<>()`$'\"\\]+)*")
# What a package's test script runs before its one `bun test` (docs/contracts.md): the command that
# writes the generated contract files, at the repository root, whose bunfig.toml and each
# package's name a preload that refuses missing or stale files. Keyed by how deep below
# GITHUB_WORKSPACE the script's package is: the root's runs it there, a package's two levels
# down runs it there by --cwd. Every job that wraps such a script writes those files in a step
# before it, so the wrapper runs the `bun test` after the prefix alone.
CONTRACTS_PREFIX = {0: "bun run contracts && ", 2: "bun run --cwd ../.. contracts && "}
# The one other preparation a wrapped script may run before its `bun test`, keyed by the script's
# package (its directory from GITHUB_WORKSPACE) and the script's name. packages/dispatch's
# test:harness runs build:contracts, which writes the generated contract files and then
# contracts' dist/: rows of its lane start Playwright under Node to list the browser suite, and
# Node reads @legion/contracts from dist/. The job that wraps it makes that build in a step before
# (ci-job-dispatch-ui.yaml's "Build contracts for the suites that spawn Playwright"), so the
# wrapper runs the `bun test` after the prefix alone. Another package, another script, a directory
# at another depth and any other text before the `bun test` are refused.
BUILD_PREFIX = {("packages/dispatch", "test:harness"): "bun run build:contracts && "}
SUMMARY_LINE = re.compile(r"\s*[0-9]{1,19} \S.*|snapshots: .*")
SUMMARY_START = re.compile(r"\s*[0-9]{1,19} pass\s*")
ERRORS = re.compile(r"\s*([0-9]{1,19}) errors?\s*")
ANSI = re.compile(r"\x1b\[[0-9;]*[A-Za-z]")
SUMMARY_END_BYTES = re.compile(
    rb"^(?:" + ANSI.pattern.encode() + rb")*Ran [0-9]{1,19} tests? across [0-9]{1,19} files?\.",
    re.MULTILINE,
)
NULL = None
NOT_A_BLOCK = object()
TAIL_BYTES = 64 * 1024
DRAIN_SECONDS = 5


def refuse(message: str) -> int:
    print(f"::error::bun_test_run.py: {message}", file=sys.stderr)
    return 2


def patterns_of(command: list) -> list:
    found = []
    for at, word in enumerate(command):
        if word in PATTERN_FLAGS and at + 1 < len(command):
            found.append(command[at + 1])
        elif word.startswith("-t") and len(word) > 2:
            found.append(word[2:].removeprefix("="))
        elif word.startswith("--test-name-pattern="):
            found.append(word.split("=", 1)[1])
    return found


def workspace_path():
    """The working directory relative to GITHUB_WORKSPACE, or None where that variable is unset."""
    workspace = os.environ.get("GITHUB_WORKSPACE")
    if not workspace:
        return None
    return os.path.relpath(os.path.realpath(os.getcwd()), os.path.realpath(workspace))


def bun_words(command: list):
    """What bun runs, and the command that starts it, or a fault. A script that starts with a
    prefix its package and name allow (CONTRACTS_PREFIX, BUILD_PREFIX) starts as
    `bun run bun test …`, the `bun test` after the prefix: bun runs a package binary in the
    environment it gives a script (the package's node_modules/.bin directories on PATH, and its
    npm_ variables)."""
    if command[1] != "run":
        return command, command, None
    manifest = Path("package.json")
    if not manifest.is_file():
        return None, None, (f"`bun run` from {os.getcwd()}, which holds no package.json: bun runs the script "
                            "at the package's root, so each test's file would be read from the wrong directory")
    if len(command) < 3:
        return None, None, "`bun run` names no script"
    try:
        script = (json.loads(manifest.read_text()).get("scripts") or {}).get(command[2])
    except ValueError as error:
        return None, None, f"package.json does not parse: {error}"
    if not isinstance(script, str):
        return None, None, f"package.json has no script {command[2]!r}"
    test = script.strip(" \t")
    where = workspace_path()
    depth = None
    if where is not None and where != ".." and not where.startswith("../"):
        depth = 0 if where == "." else len(Path(where).parts)
    allowed = [prefix for prefix in (CONTRACTS_PREFIX.get(depth), BUILD_PREFIX.get((where, command[2])))
               if prefix is not None]
    prefix = next((prefix for prefix in allowed if test.startswith(prefix)), None)
    if prefix is not None:
        test = test[len(prefix):]
    if not ONE_BUN_TEST.fullmatch(test):
        after = " or ".join(repr(each.strip()) for each in allowed)
        wanted = "one `bun test` command" + (f", alone or after {after}" if allowed else "")
        return None, None, (f"the script {command[2]!r} is {script!r}, not {wanted}: bun gives the reporter "
                            "flags to a script's last command alone")
    words = shlex.split(test) + command[3:]
    return words, (["bun", "run", *words] if prefix is not None else command), None


def block_errors(buffer: bytes | bytearray, end: int, trimmed: bool):
    errors = None
    while end:
        line_end = end - 1  # Skip the line feed immediately before end.
        start = buffer.rfind(b"\n", 0, line_end) + 1
        if start == 0 and trimmed:
            return NULL
        line = ANSI.sub("", buffer[start:line_end].decode(errors="replace"))
        if SUMMARY_START.fullmatch(line):
            return 0 if errors is None else errors
        if not SUMMARY_LINE.fullmatch(line):
            return NOT_A_BLOCK
        if errors is None and (counted := ERRORS.fullmatch(line)):
            errors = int(counted.group(1))
        end = start
    return NULL if trimmed else NOT_A_BLOCK


def main(argv: list) -> int:
    if len(argv) < 3 or not NAME.fullmatch(argv[0]) or argv[1] != "bun" or argv[2] not in ("test", "run"):
        return refuse("give a report name, then the command, which is `bun test …` or `bun run <script> …`; "
                      f"got {shlex.join(argv)!r}")
    name, command = argv[0], argv[1:]
    words, start, fault = bun_words(command)
    if fault:
        return refuse(fault)
    shown = shlex.join(words) + (f" (`{shlex.join(command)}`)" if command[1] == "run" else "")
    if any(word.startswith("--reporter") for word in words):
        return refuse(f"the command names a reporter of its own, and this one adds bun's JUnit reporter: {shown}")
    patterns = patterns_of(words)
    if len(patterns) > 1:
        return refuse(f"the command gives {len(patterns)} -t patterns, and its report keeps one: {shown}")
    if patterns:
        fault = literal_fault(patterns[0])
        if fault:
            return refuse(f"the -t pattern {patterns[0]!r} is not a literal name: {fault}")
    temp, workspace = os.environ.get("RUNNER_TEMP"), os.environ.get("GITHUB_WORKSPACE")
    if not temp or not workspace:
        return refuse("RUNNER_TEMP and GITHUB_WORKSPACE name where the report goes; this runs under a runner")
    where = workspace_path()
    if where == ".." or where.startswith("../"):
        return refuse(f"the working directory {os.getcwd()} is outside GITHUB_WORKSPACE {workspace}")
    directory = Path(temp) / REPORTS_DIR / ("" if where == "." else where)
    report = report_of(directory, name)
    marker, ended, selection = (beside(report, suffix) for suffix in (MARKER, EXIT, PATTERN))
    directory.mkdir(parents=True, exist_ok=True)
    try:
        with marker.open("x") as file:
            file.write(shlex.join(command) + "\n")
    except FileExistsError:
        return refuse(f"another run of this job already wrote {marker}: give this run a name of its own")
    if patterns:
        selection.write_text(patterns[0])

    try:
        bun = subprocess.Popen([*start, "--reporter=junit", f"--reporter-outfile={report}"], stderr=subprocess.PIPE)
    except OSError as error:
        write_exit(ended, 127, None, start=str(error))
        print(f"::error::bun_test_run.py: bun could not start: {error}", file=sys.stderr)
        return 127
    last_errors = None

    def copy() -> None:
        nonlocal last_errors
        tail = bytearray()
        trimmed = False
        while chunk := os.read(bun.stderr.fileno(), 65536):
            sys.stderr.buffer.write(chunk)
            sys.stderr.buffer.flush()
            if bun.returncode == 0:
                continue
            old_end = len(tail)
            tail.extend(chunk)
            # Start at the last existing line so a trigger may span two reads.
            start = tail.rfind(b"\n", 0, old_end) + 1
            for match in SUMMARY_END_BYTES.finditer(tail, start):
                if match.end() > old_end:
                    errors = block_errors(tail, match.start(), trimmed)
                    if errors is not NOT_A_BLOCK:
                        last_errors = errors
            if len(tail) > TAIL_BYTES:
                del tail[:-TAIL_BYTES]
                trimmed = True

    copier = threading.Thread(target=copy, daemon=True)
    copier.start()

    def forward(signum, _frame):
        bun.send_signal(signum)

    for signum in (signal.SIGINT, signal.SIGTERM):
        signal.signal(signum, forward)
    status = bun.wait()
    copier.join(DRAIN_SECONDS)
    status = 128 - status if status < 0 else status
    write_exit(ended, status, 0 if status == 0 else last_errors)
    if status == 0:
        _, reasons = read_run(report, report.name)
        for reason in reasons:
            print(f"::error::bun exited 0 and its run {report} breaks {reason}", file=sys.stderr)
        if reasons:
            return 1
    return status


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
