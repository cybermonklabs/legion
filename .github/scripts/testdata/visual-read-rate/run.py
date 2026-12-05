#!/usr/bin/env python3
"""TEMPORARY. Run TestTheVisualShotReadsWriteOnlyTheirCaches fifty times under the race detector
at one exact commit, each time in a `go test` invocation of its own, and record every outcome.

ci.yaml on a disposable branch runs this once per arm, each arm on its own runner:

- `old` is the source whose planted room edit closes the socket straight after the keystroke
  (`page.appendParagraph`, then `page.closeAndWait`);
- `fixed` is the source that waits for the room to hold the keystroke first (`page.barrier`
  between the two), as storable_text_test.go's browser edit does.

Usage, from the directory that holds both checkouts:

    OLD_SOURCE_SHA=<40 hex> FIXED_SOURCE_SHA=<40 hex> \\
        run.py --arm old|fixed --source <checkout of that arm's commit> --out <new directory>

Each trial is the same command, run from <source>/packages/envoy (COMMAND below):
`go test -race -count=1 -run '^TestTheVisualShotReadsWriteOnlyTheirCaches$' -json -timeout 5m
./internal/dispatch/api`. A separate invocation gives each trial a fresh test binary and a fresh
deadline, so a trial whose frame was lost fails at its own deadline and no other trial's clock
runs short. The test takes about 3 s (.github/go-legs/packages/envoy/internal/dispatch/api.yaml);
testwait's waits give up 30 s before the binary's deadline, so a lost frame fails by name about
4.5 minutes into its trial. That deadline is go's own, inside the test binary. A guard of
GUARD_SECONDS around the whole invocation, its compile included, ends one that runs past it:
SIGQUIT to the process group, so each Go process in it prints its goroutines where its output
still reaches a file, and SIGKILL QUIT_GRACE_SECONDS later. Such a trial is recorded as it ended.
No trial is retried.

What it writes in <out>:

- facts.json: the two input commits, the commit the checkout holds, the planted edit's lines in
  that commit, `go version`, go's GOOS, GOARCH, GOHOSTOS, GOHOSTARCH, CGO_ENABLED, GOTOOLCHAIN and
  GOFLAGS, the host, the command and the bounds, and every problem that stopped the run before
  its first trial;
- trial-NN.jsonl and trial-NN.stderr.txt: each invocation's whole standard output (go test's
  -json events, byte for byte) and standard error;
- trials.jsonl: one record per trial, appended and flushed as each trial ends, so a step stopped
  part-way keeps every trial it finished. Each record carries the arm, the ordinal, the commit,
  the go version, GOOS/GOARCH, the exact command, the exit status, the named outcome, the
  package's own results and output, the build's output and the tail of standard error;
- summary.json: the counts, the ordinals of each failed and invalid trial, the verdict and the
  rule it was judged by. The same counts go to the step summary.

How a trial is read. Only the named test's own events count: those whose Test is exactly
TestTheVisualShotReadsWriteOnlyTheirCaches. A trial is
- `pass` when that test started, ended with exactly one `pass`, the package ended with `pass`, go
  test exited 0, and neither the guard nor a stop ended the invocation;
- `fail` when that test started and ended with exactly one `fail`;
- `invalid` otherwise: the test never started (a compile failure, a package that failed before it,
  a source without it), started and reported no outcome (go's own -timeout alarm, a crash, the
  guard, a stop), reported more than one, skipped, or passed while the package failed or go test
  exited nonzero. An invalid trial is never a pass and never a failure of the test.

The verdict, the exit status of this script:
- a sample is complete when it holds all TRIALS trials and none is invalid; a stop of the step
  (SIGINT or SIGTERM, as the runner sends at the step's budget or a cancel) leaves it incomplete;
- `old` passes on a complete sample, whatever its failures: they are what it measures;
- `fixed` passes only when all TRIALS trials are `pass`.
Exit 0 when the arm passes, 1 when it does not, after summary.json is written either way.
"""

import argparse
import datetime
import hashlib
import json
import os
import platform
import re
import shlex
import signal
import subprocess
import sys
import time
from pathlib import Path

TEST = "TestTheVisualShotReadsWriteOnlyTheirCaches"
PACKAGE = "./internal/dispatch/api"
TRIALS = 50
TEST_TIMEOUT = "5m"
# The compile of the race test binary, its link and the test's own 5 minutes, with room: a hang
# guard only, which decides no outcome but `invalid`.
GUARD_SECONDS = 15 * 60
QUIT_GRACE_SECONDS = 30
COMMAND = ["go", "test", "-race", "-count=1", "-run", f"^{TEST}$", "-json", "-timeout", TEST_TIMEOUT, PACKAGE]
MODULE_DIR = Path("packages/envoy")
TEST_FILE = Path("packages/envoy/internal/dispatch/api/visual_shot_reads_test.go")
PLANTED_EDIT = 'page.appendParagraph(t, "A keystroke the visual guard would have stopped.")'
# The lines after the planted edit each arm's source must hold: the arm names the source.
ARM_LINES = {
    "old": ["page.closeAndWait(t)"],
    "fixed": ["page.barrier(t)", "page.closeAndWait(t)"],
}
ARM_SHA_VARIABLES = {"old": "OLD_SOURCE_SHA", "fixed": "FIXED_SOURCE_SHA"}
DATABASE_VARIABLES = ("DISPATCH_TEST_DATABASE_URL", "BROKER_TEST_DATABASE_URL")
GO_ENV = ("GOVERSION", "GOOS", "GOARCH", "GOHOSTOS", "GOHOSTARCH", "CGO_ENABLED", "GOTOOLCHAIN", "GOFLAGS")
SHA = re.compile(r"[0-9a-f]{40}")
TERMINAL = ("pass", "fail", "skip")
# The most lines of the package's output, the build's output, the named test's output and
# standard error a record keeps; the raw files keep every line.
KEPT_LINES = 200

# The signal that stopped the step, once one has, and the invocation running then.
stopped_by = None
running = None


def now():
    return datetime.datetime.now(datetime.timezone.utc).isoformat(timespec="milliseconds")


def write_json(path, value):
    path.write_text(json.dumps(value, indent=2) + "\n", encoding="utf-8")


def command_output(argv, cwd):
    try:
        done = subprocess.run(argv, cwd=cwd, capture_output=True, text=True, check=False)
    except OSError as error:
        return 127, "", f"{argv[0]} could not start in {cwd}: {error}"
    return done.returncode, done.stdout.strip(), done.stderr.strip()


def tail(lines, keep=KEPT_LINES):
    """The last keep lines, and how many before them were dropped."""
    return lines[-keep:], max(0, len(lines) - keep)


def signal_group(child, signum):
    """Send signum to child's process group, which run_trial starts as a session of its own."""
    try:
        os.killpg(child.pid, signum)
    except ProcessLookupError:
        pass


def on_stop(signum, _frame):
    global stopped_by
    if stopped_by is None:
        stopped_by = signal.Signals(signum).name
    if running is not None:
        signal_group(running, signal.SIGKILL)


def planted_edit(source, arm):
    """The planted edit's line and the two after it in the checkout, and a problem when they are
    not the shape the arm names."""
    path = source / TEST_FILE
    try:
        text = path.read_text(encoding="utf-8")
    except OSError as error:
        return {"file": str(TEST_FILE)}, f"cannot read {TEST_FILE}: {error}"
    lines = text.splitlines()
    at = [index for index, line in enumerate(lines) if line.strip() == PLANTED_EDIT]
    facts = {"file": str(TEST_FILE), "file_sha256": hashlib.sha256(text.encode("utf-8")).hexdigest()}
    if len(at) != 1:
        return facts, f"{TEST_FILE} holds {len(at)} lines `{PLANTED_EDIT}`, not one"
    index = at[0]
    facts["line"] = index + 1
    facts["lines"] = lines[index:index + 3]
    want = ARM_LINES[arm]
    got = [line.strip() for line in lines[index + 1:index + 1 + len(want)]]
    if got != want:
        return facts, (f"the {arm} arm's source must follow the planted edit with {want}, and "
                       f"{TEST_FILE}:{index + 1} is followed by {got}")
    return facts, None


def gather_facts(arm, source):
    """Everything the trials run under, and each problem that must stop the run before them."""
    problems = []
    inputs = {name: os.environ.get(name, "") for name in ARM_SHA_VARIABLES.values()}
    for name, value in inputs.items():
        if not SHA.fullmatch(value):
            problems.append(f"{name} is {value!r}, not a full 40-hex commit id")
    if inputs["OLD_SOURCE_SHA"] and inputs["OLD_SOURCE_SHA"] == inputs["FIXED_SOURCE_SHA"]:
        problems.append("OLD_SOURCE_SHA and FIXED_SOURCE_SHA name the same commit")
    expected = inputs[ARM_SHA_VARIABLES[arm]]

    status, actual, error = command_output(["git", "rev-parse", "HEAD"], source)
    if status != 0:
        problems.append(f"git rev-parse HEAD in {source} exited {status}: {error}")
        actual = None
    elif actual != expected:
        problems.append(f"the checkout holds {actual}, not {ARM_SHA_VARIABLES[arm]} {expected}")
    _, commit, _ = command_output(["git", "log", "-1", "--format=%H%n%cI%n%s"], source)

    edit, problem = planted_edit(source, arm)
    if problem:
        problems.append(problem)

    module = source / MODULE_DIR
    status, go_version, error = command_output(["go", "version"], module)
    if status != 0:
        problems.append(f"go version exited {status}: {error}")
    status, go_env_text, error = command_output(["go", "env", "-json", *GO_ENV], module)
    go_env = {}
    if status != 0:
        problems.append(f"go env exited {status}: {error}")
    else:
        try:
            go_env = json.loads(go_env_text)
        except ValueError as parse_error:
            problems.append(f"go env -json printed no JSON object ({parse_error}): {go_env_text!r}")
    host = {
        "system": platform.system(),
        "machine": platform.machine(),
        "cpus": os.cpu_count(),
        "python": platform.python_version(),
        "runner": {name: os.environ.get(name) for name in ("RUNNER_OS", "RUNNER_ARCH", "ImageOS", "ImageVersion")},
    }
    if (host["system"], host["machine"]) != ("Linux", "aarch64"):
        problems.append(f"the host is {host['system']}/{host['machine']}, not Linux/aarch64")
    target = (go_env.get("GOOS"), go_env.get("GOARCH"), go_env.get("GOHOSTOS"), go_env.get("GOHOSTARCH"))
    if target != ("linux", "arm64", "linux", "arm64"):
        problems.append(f"go's target and host are {target}, not linux/arm64 for both")
    databases = {name: bool(os.environ.get(name)) for name in DATABASE_VARIABLES}
    for name, present in databases.items():
        if not present:
            problems.append(f"{name} is unset or empty, so the test would skip")

    return {
        "arm": arm,
        "inputs": inputs,
        "expected_sha": expected,
        "actual_sha": actual,
        "commit": commit.splitlines(),
        "planted_edit": edit,
        "go_version": go_version,
        "go_env": go_env,
        "host": host,
        "database_variables_set": databases,
        "command": shlex.join(COMMAND),
        "argv": COMMAND,
        "cwd": str(MODULE_DIR),
        "test": TEST,
        "trials": TRIALS,
        "test_timeout": TEST_TIMEOUT,
        "guard_seconds": GUARD_SECONDS,
        "quit_grace_seconds": QUIT_GRACE_SECONDS,
        "problems": problems,
    }


def read_events(path):
    """The JSON objects of a trial's standard output, and how many lines were none."""
    events, other = [], 0
    for raw in path.read_bytes().splitlines():
        try:
            event = json.loads(raw)
        except ValueError:
            other += 1
            continue
        if isinstance(event, dict):
            events.append(event)
        else:
            other += 1
    return events, other


def judge(events, status, guard, stop):
    """The trial's outcome and the reason for it, from the named test's events and the command."""
    named = [event for event in events if event.get("Test") == TEST]
    started = any(event.get("Action") == "run" for event in named)
    ends = [event.get("Action") for event in named if event.get("Action") in TERMINAL]
    package_ends = [event.get("Action") for event in events
                    if "Test" not in event and event.get("Package") and event.get("Action") in TERMINAL]
    built = not any(event.get("Action") == "build-fail" or event.get("FailedBuild") for event in events)
    ended_by = [f"the guard sent {guard}"] if guard else []
    ended_by += [f"the step was stopped by {stop}"] if stop else []
    context = f"; go test exited {status}, the package reported {package_ends or 'nothing'}"
    context += "".join(f"; {why}" for why in ended_by)
    if not started:
        why = "the named test never started" + ("" if built else ": the build failed")
        return "invalid", why + context
    if not ends:
        return "invalid", "the named test started and reported no outcome" + context
    if len(ends) > 1:
        return "invalid", f"the named test reported {len(ends)} outcomes {ends}" + context
    if ends[0] == "skip":
        return "invalid", "the named test skipped" + context
    if ends[0] == "fail":
        return "fail", "the named test failed" + context
    if status == 0 and package_ends == ["pass"] and not ended_by:
        return "pass", "the named test passed" + context
    return "invalid", "the named test passed, but the invocation did not" + context


def run_trial(ordinal, facts, source, out):
    global running
    stem = f"trial-{ordinal:02d}"
    stdout_path, stderr_path = out / f"{stem}.jsonl", out / f"{stem}.stderr.txt"
    guard = None
    started_at, clock = now(), time.monotonic()
    with stdout_path.open("wb") as stdout, stderr_path.open("wb") as stderr:
        child = subprocess.Popen(COMMAND, cwd=source / MODULE_DIR, stdin=subprocess.DEVNULL, stdout=stdout,
                                 stderr=stderr, start_new_session=True)
        running = child
        if stopped_by is not None:
            signal_group(child, signal.SIGKILL)
        try:
            child.wait(timeout=GUARD_SECONDS)
        except subprocess.TimeoutExpired:
            guard = "SIGQUIT"
            signal_group(child, signal.SIGQUIT)
            try:
                child.wait(timeout=QUIT_GRACE_SECONDS)
            except subprocess.TimeoutExpired:
                guard = "SIGQUIT, then SIGKILL"
                signal_group(child, signal.SIGKILL)
                child.wait()
        finally:
            running = None
    wall = time.monotonic() - clock
    ended_at, status, stop = now(), child.returncode, stopped_by

    events, other = read_events(stdout_path)
    outcome, reason = judge(events, status, guard, stop)
    named = [event for event in events if event.get("Test") == TEST]
    ends = [event for event in named if event.get("Action") in TERMINAL]
    package_output, package_dropped = tail([event.get("Output", "") for event in events
                                            if "Test" not in event and event.get("Action") == "output"])
    build_output, build_dropped = tail([event.get("Output", "") for event in events
                                        if event.get("Action") == "build-output"])
    named_output, named_dropped = tail([event.get("Output", "") for event in named
                                        if event.get("Action") == "output"])
    stderr_lines, stderr_dropped = tail(stderr_path.read_bytes().decode("utf-8", "replace").splitlines())
    return {
        "arm": facts["arm"],
        "ordinal": ordinal,
        "sha": facts["actual_sha"],
        "go_version": facts["go_version"],
        "goos": facts["go_env"].get("GOOS"),
        "goarch": facts["go_env"].get("GOARCH"),
        "command": facts["command"],
        "cwd": facts["cwd"],
        "started_at": started_at,
        "ended_at": ended_at,
        "wall_seconds": round(wall, 3),
        "exit_status": status,
        "guard": guard,
        "stopped_by": stop,
        "outcome": outcome,
        "reason": reason,
        "named_actions": [event.get("Action") for event in named if event.get("Action") != "output"],
        "named_elapsed_seconds": ends[0].get("Elapsed") if len(ends) == 1 else None,
        "package_actions": [event.get("Action") for event in events
                            if "Test" not in event and event.get("Package") and event.get("Action") != "output"],
        "failed_build": sorted({event["FailedBuild"] for event in events if event.get("FailedBuild")}),
        "package_output": package_output,
        "package_output_dropped": package_dropped,
        "build_output": build_output,
        "build_output_dropped": build_dropped,
        "named_output": named_output if outcome != "pass" else [],
        "named_output_dropped": named_dropped if outcome != "pass" else 0,
        "stderr_tail": stderr_lines,
        "stderr_dropped": stderr_dropped,
        "non_json_stdout_lines": other,
        "stdout_file": stdout_path.name,
        "stderr_file": stderr_path.name,
    }


def summarize(facts, records):
    arm = facts["arm"]
    passed = [record["ordinal"] for record in records if record["outcome"] == "pass"]
    failed = [record["ordinal"] for record in records if record["outcome"] == "fail"]
    invalid = [{"ordinal": record["ordinal"], "reason": record["reason"]}
               for record in records if record["outcome"] == "invalid"]
    reasons = [f"refused before the first trial: {problem}" for problem in facts["problems"]]
    if stopped_by is not None:
        reasons.append(f"the step was stopped by {stopped_by} after {len(records)} trials")
    if len(records) != TRIALS:
        reasons.append(f"{len(records)} of {TRIALS} trials were recorded")
    if invalid:
        reasons.append(f"{len(invalid)} trials are invalid: {[entry['ordinal'] for entry in invalid]}")
    if arm == "fixed" and failed:
        reasons.append(f"{len(failed)} trials failed: {failed}")
    rule = {
        "old": f"all {TRIALS} trials recorded, each a named pass or a named fail; failures are counted, not failed on",
        "fixed": f"all {TRIALS} trials recorded, each a named pass",
    }[arm]
    return {
        "arm": arm,
        "expected_sha": facts["expected_sha"],
        "actual_sha": facts["actual_sha"],
        "go_version": facts["go_version"],
        "goos": facts["go_env"].get("GOOS"),
        "goarch": facts["go_env"].get("GOARCH"),
        "command": facts["command"],
        "cwd": facts["cwd"],
        "trials_required": TRIALS,
        "trials_recorded": len(records),
        "passed": len(passed),
        "failed": len(failed),
        "invalid": len(invalid),
        "failed_ordinals": failed,
        "invalid_trials": invalid,
        "stopped_by": stopped_by,
        "rule": rule,
        "verdict": "fail" if reasons else "pass",
        "verdict_reasons": reasons,
    }


def report(summary):
    line = (f"{summary['arm']} arm at {summary['actual_sha']}: {summary['trials_recorded']} of "
            f"{summary['trials_required']} trials recorded, {summary['passed']} passed, {summary['failed']} "
            f"failed, {summary['invalid']} invalid; verdict {summary['verdict']}")
    print(f"::notice::{line}")
    for reason in summary["verdict_reasons"]:
        print(f"::error::{summary['arm']} arm: {reason}")
    path = os.environ.get("GITHUB_STEP_SUMMARY")
    if not path:
        return
    rows = [
        f"### {TEST}, {summary['arm']} arm",
        "",
        f"- commit: `{summary['actual_sha']}` (input `{summary['expected_sha']}`)",
        f"- go: `{summary['go_version']}`, {summary['goos']}/{summary['goarch']}",
        f"- command, from `{summary['cwd']}`: `{summary['command']}`",
        f"- trials: {summary['trials_recorded']} of {summary['trials_required']} recorded; "
        f"**{summary['passed']} passed, {summary['failed']} failed, {summary['invalid']} invalid**",
        f"- failed trials: {summary['failed_ordinals'] or 'none'}",
        f"- invalid trials: {[entry['ordinal'] for entry in summary['invalid_trials']] or 'none'}",
        f"- rule: {summary['rule']}",
        f"- verdict: **{summary['verdict']}**",
    ]
    rows += [f"  - {reason}" for reason in summary["verdict_reasons"]]
    with open(path, "a", encoding="utf-8") as handle:
        handle.write("\n".join(rows) + "\n\n")


def main():
    parser = argparse.ArgumentParser(description=__doc__.split("\n\n", 1)[0])
    parser.add_argument("--arm", required=True, choices=sorted(ARM_LINES))
    parser.add_argument("--source", required=True, type=Path, help="the checkout of the arm's commit")
    parser.add_argument("--out", required=True, type=Path, help="a directory that does not exist yet")
    args = parser.parse_args()
    out = args.out
    out.mkdir(parents=True)
    source = args.source.resolve()
    signal.signal(signal.SIGINT, on_stop)
    signal.signal(signal.SIGTERM, on_stop)

    facts = gather_facts(args.arm, source)
    write_json(out / "facts.json", facts)
    print(json.dumps(facts, indent=2), flush=True)

    records = []
    if not facts["problems"]:
        with (out / "trials.jsonl").open("a", encoding="utf-8") as trials:
            for ordinal in range(1, TRIALS + 1):
                if stopped_by is not None:
                    break
                record = run_trial(ordinal, facts, source, out)
                records.append(record)
                trials.write(json.dumps(record) + "\n")
                trials.flush()
                os.fsync(trials.fileno())
                elapsed = record["named_elapsed_seconds"]
                named = "no named outcome" if elapsed is None else f"the named test {elapsed} s"
                print(f"trial {ordinal:02d}/{TRIALS}: {record['outcome']} in {record['wall_seconds']} s "
                      f"({named}), go test exited {record['exit_status']}: {record['reason']}", flush=True)

    summary = summarize(facts, records)
    write_json(out / "summary.json", summary)
    report(summary)
    return 0 if summary["verdict"] == "pass" else 1


if __name__ == "__main__":
    sys.exit(main())
