#!/usr/bin/env python3
"""The verdict of one job of the manual filter-controls workflow (.github/workflows/ci.yaml on its
disposable branch), read from what the job's steps kept in its output directory. It writes one
line per control to verdict.txt there, each followed by what it observed, prints them, and exits 1
when any control misses its pass criterion. It runs nothing and writes no other file.

The pass criteria, and only these:
- source/ shows the same git status after the controls as before them (facts.sh, which runs
  before them, holds source/'s commit, the helpers' bytes and the toolchain);
- each outer script (areads-r3.sh, arouter-r6.sh) exits 0, reaches its last line and reports an
  exit status for each of its copies once;
- each positive harness exits 0, and its last Results line counts some cases passed and 0 failed;
- old-whole exits 0 and names no error;
- each other a-reads copy exits 1 and names exactly one CI filter problem, which names the read
  its edit took out (the roles test and that path) or the gate it deleted, and no other copy's path;
- each router copy exits 1 with at least one FAIL line of the output contract its edit breaks
  (a merge group's outputs for the first, the labels its envoy_go term adds for the second), and
  no traceback.

Everything else is an observation, recorded and not judged: every FAIL line, the cases begun,
each harness's last line, each problem's wording, the terms the first router copy changed. A
router copy's harness never reaches its `Results:` line: after its failures, a later case's
copy_with finds the text it copies changed by the copy's own edit and stops the harness. That stop
is the unchanged harness's own and the same on every run, not a timeout, but it is not a whole run
of the harness, and the verdict says so. A person reads each copy's whole log before taking it as
a pass.

Usage: judge.py a-reads|router <out dir>
"""
import re
import sys
from pathlib import Path

ROLES = "packages/daemon/internal/prompts/roles_test.go"
READ_PATHS = ("packages/pi-legion/agents", "skills/legion-worker/references/tools.md", ".github/private-names.toml")
# The six copies in areads-r3.sh's order, each with the names its one problem must hold; None marks
# the positive.
AREADS = (
    ("head-line", (ROLES, READ_PATHS[0])),
    ("old-line-1", (ROLES, READ_PATHS[0])),
    ("old-line-2", (ROLES, READ_PATHS[1])),
    ("old-line-3", (ROLES, READ_PATHS[2])),
    ("gate-deleted", ("tool-fallback-arm", "tool_fallback")),
    ("old-whole", None),
)
COUNT_LINE = re.compile(r"::error::\d+ CI filter problem\(s\)")
POSITIVES = ("check-ci-filters.test", "check-test-reach.test", "ci-router-outputs.test")
# The labels arouter-r6.sh's second copy adds to envoy_go's term, envoy_go's own label aside.
ADDED_LABELS = ("full-ci", "lane:envoy_go_race", "lane:envoy_go_claim_model", "lane:dispatch_memory",
                "lane:dispatch_multiprocess", "lane:dispatch_two_builds", "lane:envoy_smoke")
ROUTER = (
    ("every-output-on-merge-group", "a merge group's outputs",
     lambda fail: "merge group" in fail or "merge_group" in fail),
    ("envoy-go-97c-labels", "the labels it adds",
     lambda fail: any(label in fail for label in ADDED_LABELS)),
)
FAIL_LINE = re.compile(r"^\s*FAIL: (.*)$")
PASS_LINE = re.compile(r"^\s*PASS: ")
RESULTS = re.compile(r"^Results: (\d+) passed, (\d+) failed$")


def lines_of(path):
    """The file's lines, or None when it is missing."""
    try:
        return path.read_text(encoding="utf-8", errors="replace").splitlines()
    except FileNotFoundError:
        return None


def exit_of(path):
    """The exit status a step wrote to <path>, or None when it wrote none."""
    text = lines_of(path)
    return int(text[0]) if text and text[0].strip().isdigit() else None


def last_line(lines):
    return next((line for line in reversed(lines) if line.strip()), "")


def exits_in(stdout, pattern):
    """Each copy's exit statuses as its outer script printed them."""
    exits = {}
    for match in filter(None, map(re.compile(pattern).match, stdout)):
        exits.setdefault(match.group(1), []).append(int(match.group(2)))
    return exits


class Verdict:
    def __init__(self, out):
        self.out = out
        self.lines = []
        self.failed = False

    def record(self, name, problems, observed):
        self.failed = self.failed or bool(problems)
        self.lines.append(f"FAIL {name}: " + "; ".join(problems) if problems else f"PASS {name}")
        self.lines.extend(f"    observed: {line}" for line in observed)

    def finish(self):
        text = "\n".join(self.lines) + "\n"
        (self.out / "verdict.txt").write_text(text, encoding="utf-8")
        sys.stdout.write(text)
        return 1 if self.failed else 0


def unchanged_source(verdict):
    before = lines_of(verdict.out / "source-status-before.txt")
    after = lines_of(verdict.out / "source-status-after.txt")
    if before is None or after is None:
        verdict.record("source/ after the controls", ["no git status of source/ from before or after them"], [])
        return
    moved = sorted(set(before) ^ set(after))
    verdict.record("source/ after the controls", [f"git status names {line!r} on one side alone" for line in moved],
                   [f"{len(after)} lines of git status, as before the controls"])


def outer(verdict, script, stdout, status, copies, exits):
    """An outer script must exit 0, reach its `done` line and report each copy's exit once."""
    if stdout is None:
        verdict.record(script, [f"no output of {script}: its step did not run"], [])
        return
    problems = [] if status == 0 else [f"it exited {status}, not 0"]
    if not any(line.startswith("done ") for line in stdout):
        problems.append("it did not reach its last line")
    problems += [f"it reported {len(exits.get(copy, []))} exits for {copy}, not one" for copy in copies
                 if len(exits.get(copy, [])) != 1]
    verdict.record(script, problems, [])


def a_reads(verdict):
    stdout = lines_of(verdict.out / "areads-r3.out")
    exits = exits_in(stdout or [], r"^(\S+) exit=(\d+) \d+s \| ")
    outer(verdict, "areads-r3.sh", stdout, exit_of(verdict.out / "areads-r3.exit"), [c for c, _ in AREADS], exits)
    for copy, names in AREADS:
        name = f"a-reads {copy} ({'positive' if names is None else 'negative'})"
        log = lines_of(verdict.out / "areads" / f"{copy}.log")
        if log is None:
            verdict.record(name, [f"no areads/{copy}.log"], [])
            continue
        status = (exits.get(copy) or [None])[0]
        errors = [line for line in log if line.startswith("::error")]
        found = [line for line in errors if not COUNT_LINE.fullmatch(line)]
        observed = [line[:600] for line in errors] or [last_line(log)[:600]]
        if names is None:
            problems = [] if status == 0 else [f"check-ci-filters.sh exited {status}, not 0"]
            problems += [f"it names an error: {errors[0][:300]!r}"] if errors else []
        else:
            problems = [] if status == 1 else [f"check-ci-filters.sh exited {status}, not 1"]
            others = [path for path in READ_PATHS if path not in names]
            if len(found) != 1:
                problems.append(f"it names {len(found)} problems, not one")
            elif missing := [n for n in names if n not in found[0]]:
                problems.append(f"its one problem does not name {missing}")
            elif named := [path for path in others if path in found[0]]:
                problems.append(f"its one problem names another copy's path {named}")
        verdict.record(name, problems, observed)
    unchanged_source(verdict)


def router(verdict):
    out = verdict.out
    status = exit_of(out / "generate.exit")
    head = (lines_of(out / "ci-filters" / "ci-filters.computed.yaml") or [""])[0]
    problems = [] if status == 0 else [f"ci-filters-generate.sh exited {status}, not 0"]
    if not head:
        problems.append("no ci-filters.computed.yaml")
    elif head.startswith(("# FAIL-OPEN:", "# FORCED:")):
        problems.append(f"its filters fell open: {head!r}")
    verdict.record("the source's generated filters", problems, [])

    strategy = lines_of(out / "strategy.out")
    status = exit_of(out / "strategy.exit")
    verdict.record("STRATEGY.md filter reading (an observation)",
                   [] if status == 0 else [f"aciok-strategy.sh exited {status}, not 0"], strategy or [])

    for name in POSITIVES:
        log = lines_of(out / f"{name}.log")
        if log is None:
            verdict.record(name, [f"no {name}.log: its step did not run"], [])
            continue
        status = exit_of(out / f"{name}.exit")
        results = [line for line in log if line.startswith("Results: ")]
        match = RESULTS.match(results[-1]) if results else None
        problems = [] if status == 0 else [f"it exited {status}, not 0"]
        if not match or int(match.group(1)) == 0 or int(match.group(2)) != 0:
            problems.append(f"its last Results line is {results[-1]!r}" if results else "it printed no Results line")
        verdict.record(name, problems, [results[-1] if results else "no Results line", f"last line: {last_line(log)}"])

    stdout = lines_of(out / "arouter-r6.out")
    exits = exits_in(stdout or [], r"^== (\S+): exit (\d+) in \d+ s: .*; tracebacks \d+$")
    outer(verdict, "arouter-r6.sh", stdout, exit_of(out / "arouter-r6.exit"), [c for c, _, _ in ROUTER], exits)
    terms = [line for line in stdout or [] if line.startswith("every output true on merge_group:")]
    for copy, contract, relevant in ROUTER:
        name = f"router copy {copy} (negative)"
        log = lines_of(out / "arouter" / f"{copy}.out")
        if log is None:
            verdict.record(name, [f"no arouter/{copy}.out"], [])
            continue
        status = (exits.get(copy) or [None])[0]
        fails = [match.group(1) for match in map(FAIL_LINE.match, log) if match]
        tracebacks = sum("Traceback" in line for line in log)
        results = [line for line in log if line.startswith("Results: ")]
        problems = [] if status == 1 else [f"its harness exited {status}, not 1"]
        if not any(map(relevant, fails)):
            problems.append(f"none of its {len(fails)} FAIL lines is of {contract}")
        if tracebacks:
            problems.append(f"it holds {tracebacks} tracebacks")
        begun = sum(line.startswith("case:") for line in log)
        passes = sum(bool(PASS_LINE.match(line)) for line in log)
        observed = (terms if copy == ROUTER[0][0] else []) + [f"FAIL: {fail}" for fail in fails] + [
            f"{begun} cases begun, {passes} PASS lines",
            results[-1] if results else "no Results line: the harness did not run to its end",
            f"last line: {last_line(log)[:600]}"]
        verdict.record(name, problems, observed)
    unchanged_source(verdict)


def main():
    if len(sys.argv) != 3 or sys.argv[1] not in ("a-reads", "router"):
        sys.exit("usage: judge.py a-reads|router <out dir>")
    verdict = Verdict(Path(sys.argv[2]))
    (a_reads if sys.argv[1] == "a-reads" else router)(verdict)
    return verdict.finish()


if __name__ == "__main__":
    sys.exit(main())
