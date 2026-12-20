#!/usr/bin/env python3
"""timeout_regen.py --runs <dir>... [--head <file>] [--root <dir>] [--write]: set each test's Bazel
timeout from the attempts CI's runs measured, by the rule bazel/timeouts.bzl states.

Each <dir> holds one ci.yaml run's build-event files, as `gh run download <id> -p 'bazel-bep-*' -D
<dir>` writes them, and is named for its run id; a file that copies another of its run byte for byte
(a leg's go-test-events copy of its bep.json) is read once. A test's longest attempt is its longest
testAttemptDurationMillis, of any status, in any of the runs, rounded up to a tenth of a second (the
time its line cites); a cache-served attempt reports the time of the execution that stored it. The
head's tests, and the line that sets each one's timeout, come from `bazel query 'tests(//...)'` with
instantiation stacks, found as timeout_raises.py finds them (--head reads a saved answer instead).

A line that sets a timeout, `timeout = "<category>",`, and cites a time (its comment starts
`longest ...: <seconds> s`) takes the shortest category whose seconds, less the 30 s a Go test's
testwait gives up before the test binary's deadline (MARGIN), hold twice the longest time it covers,
with a comment that names that time and the runs:
`timeout = "long",  # longest CI run: 205.1 s (runs <ids>)`. A line that a loop or a macro shares
covers each test it sets, and its comment names the slowest. The time a line cites is a floor:
`# longest CI run: <s> s (earlier runs; <s> s in runs <ids>)`; delete the comment to drop it.

These are only raised, never lowered: a line that cites no time (bare, or with a reason of its own,
which a raise keeps first: `# keep; longest CI run: ...`), a line under a comment line, and a line
shared with a test that is not manual and that no run measured. A call that gives no timeout gets
one after its `name =` line where the query's timeout for it is not the rule's; a call that a loop
or a macro shares gets none. A timeout set by an expression is left as it is and reported, with
whether its seconds, less MARGIN, hold twice its tests' longest attempts.

Writes nothing without --write. Prints a row for each measured test (its longest attempt in each run,
the longest, its timeout before and after, and what was done), then the tests it could not set, and
a summary on stderr. Exits 0, or 2 on a usage error or input it cannot read.
"""

import argparse
import collections
import hashlib
import io
import json
import math
import re
import sys
import tokenize
from pathlib import Path

import timeout_raises as raises

SECONDS = {"short": 60, "moderate": 300, "long": 900, "eternal": 4200}
# The seconds a Go test's testwait gives up before the test binary's deadline (Margin of
# packages/daemon/internal/testwait, margin of packages/envoy/internal/testwait; the test holds the
# three equal): the time a test can use is its timeout's seconds less this.
MARGIN = 30
RUN_ID = re.compile(r"^[1-9][0-9]*$")
LITERAL = re.compile(r'^(?P<indent>\s*)timeout = "(?P<category>short|moderate|long|eternal)",[ \t]*(?:#(?P<comment>.*))?$')
# A comment that cites a time starts with it; one that starts with a reason of its own may end with
# the time a raise added (`# keep; longest CI run: ...`), which ANOTHER_RAISE drops before the next.
CITED = re.compile(r"^longest\b[^#]*?: (?P<seconds>[0-9]+(?:\.[0-9]+)?) s\b")
ANOTHER_RAISE = re.compile(r";\s*longest CI run: .*$")
ACTIONS = ["set", "raised", "inserted", "kept", "unreachable"]


def need(seconds):
    """The shortest category whose seconds, less MARGIN, hold twice `seconds`, or eternal."""
    return next((category for category in raises.ORDER if SECONDS[category] - MARGIN >= 2 * seconds), "eternal")


def tenths_up(seconds):
    """`seconds`, taken to whole milliseconds and rounded up to a tenth of a second: the time a line
    cites and the rule judges, which is never less than the attempt it stands for."""
    return math.ceil(round(seconds * 1000) / 100) / 10


def attempt_seconds(result):
    if "testAttemptDurationMillis" in result:
        return int(result["testAttemptDurationMillis"]) / 1000
    if "testAttemptDuration" in result:
        return float(str(result["testAttemptDuration"]).rstrip("s"))
    return None


def measure(directories):
    """({label: {run: its longest attempt}}, attempts read, lines that are no JSON, files skipped
    because they copy another of their run byte for byte, as a leg's go-test-events copy of its
    bep.json does)."""
    times = collections.defaultdict(dict)
    attempts = skipped = copies = 0
    for directory in directories:
        run = Path(directory).name
        if not RUN_ID.match(run):
            raise raises.Unreadable(f"{directory} is not named for its run id")
        files = sorted(Path(directory).glob("bazel-bep-*/**/bep.json"))
        if not files:
            raise raises.Unreadable(f"UNKNOWN: {directory} holds no bazel-bep-*/**/bep.json")
        seen = set()
        for path in files:
            content = path.read_bytes()
            digest = hashlib.sha256(content).digest()
            if digest in seen:
                copies += 1
                continue
            seen.add(digest)
            for line in content.decode(errors="replace").splitlines():
                if not line.strip():
                    continue
                try:
                    event = json.loads(line)
                except json.JSONDecodeError:
                    skipped += 1
                    continue
                result = event.get("testResult")
                seconds = attempt_seconds(result) if isinstance(result, dict) else None
                if seconds is None:
                    continue
                label = event["id"]["testResult"]["label"]
                attempts += 1
                times[label][run] = max(times[label].get(run, 0.0), seconds)
    return times, attempts, skipped, copies


def innermost(root, frames):
    """(path from the root, line number) of the innermost call outside the macros under bazel/: the
    call that creates the test, where a timeout would go."""
    for frame in reversed(frames):
        site = raises.frame_site(root, frame)
        if site is not None and not raises.passes_on(site[0], site[1]):
            return str(site[1]), site[2]
    return None


def name_row(lines, start):
    """The index of the line that holds the `name =` argument of the call that opens on lines[start],
    or None where that is the call's first line or the call gives none."""
    source = io.StringIO("\n".join(lines[start:]) + "\n")
    depth = 0
    pending = None
    try:
        for kind, text, (row, _), _, _ in tokenize.generate_tokens(source.readline):
            if kind in (tokenize.COMMENT, tokenize.NL, tokenize.NEWLINE, tokenize.INDENT, tokenize.DEDENT):
                continue
            if pending is not None:
                if kind == tokenize.OP and text == "=":
                    return None if pending == 1 else start + pending - 1
                pending = None
            if kind == tokenize.OP and text in "([{":
                depth += 1
            elif kind == tokenize.OP and text in ")]}":
                depth -= 1
                if depth == 0:
                    return None
            elif depth == 1 and kind == tokenize.NAME and text == "name":
                pending = row
    except (tokenize.TokenError, IndentationError, SyntaxError):
        return None
    return None


def reason(longest, measured, runs, slowest):
    where = "runs " + " ".join(runs) + (f", {slowest}" if slowest else "")
    if longest > measured:
        return f"longest CI run: {longest:.1f} s (earlier runs; {measured:.1f} s in {where})"
    return f"longest CI run: {longest:.1f} s ({where})"


class Plan:
    """The edits to each file and the decision for each measured test."""

    def __init__(self, root, runs, head, times):
        self.root, self.runs, self.head, self.times = root, runs, head, times
        self.texts = {}
        self.edits = collections.defaultdict(list)
        self.decisions = {}
        self.unreachable = []

    def lines(self, relative):
        if relative not in self.texts:
            self.texts[relative] = (self.root / relative).read_text().split("\n")
        return self.texts[relative]

    def decide(self, labels, before, after, action):
        for label in labels:
            self.decisions[label] = (before, after, action)
        if action.startswith("unreachable"):
            self.unreachable.extend(labels)

    def public(self, members):
        """The tests among `members` that no tag manual takes out of CI: a wrapper's manual inner,
        which its macro declares at the same call, shares no timeout line with it."""
        return [label for label in members if not self.head[label][1]]

    def line(self, relative, number, members, measured, longest_of):
        lines = self.lines(relative)
        match = LITERAL.match(lines[number - 1])
        if not match:
            self.decide(measured, None, None, f"unreachable: its timeout is no literal category ({relative}:{number})")
            return
        category, comment = match["category"], (match["comment"] or "").strip()
        under_comment = number >= 2 and lines[number - 2].lstrip().startswith("#")
        cited = None if under_comment else CITED.match(comment)
        slowest = max(measured, key=longest_of.get)
        took = longest_of[slowest]
        longest = max(float(cited["seconds"]) if cited else 0.0, took)
        want = need(longest)
        unmeasured = [label for label in members if label not in self.times and not self.head[label][1]]
        shared = len(self.public(members)) > 1
        why = reason(longest, took, self.runs, slowest.split(":", 1)[1] if shared else None)
        if cited and not unmeasured:
            action = "set"
        elif raises.ORDER.index(want) > raises.ORDER.index(category):
            action = "raised"
            if comment and not CITED.match(comment):
                why = f"{ANOTHER_RAISE.sub('', comment)}; {why}"
        else:
            if cited:
                more = f" (and {len(unmeasured) - 1} more)" if len(unmeasured) > 1 else ""
                kept = f"{unmeasured[0]} shares its line and no run measured it{more}"
            else:
                kept = "a comment line above it" if under_comment else "no cited time"
            self.decide(measured, category, category, f"kept: {kept}")
            return
        text = f'{match["indent"]}timeout = "{want}",  # {why}'
        if text != lines[number - 1]:
            self.edits[relative].append((number - 1, "replace", text))
        self.decide(measured, category, want, action)

    def call(self, relative, number, members, measured, longest_of):
        public = self.public(members)
        if len(public) > 1:
            self.decide(measured, None, None,
                        f"unreachable: a call that {len(public)} tests share gives no timeout ({relative}:{number})")
            return
        label = public[0] if public and public[0] in self.times else measured[0]
        current, took = self.head[label][0], longest_of[label]
        want = need(took)
        if want == current:
            self.decide(measured, current, current, "kept: no line needed")
            return
        row = name_row(self.lines(relative), number - 1)
        if row is None:
            self.decide(measured, None, None,
                        f"unreachable: its call gives no `name =` line of its own ({relative}:{number})")
            return
        name = self.lines(relative)[row]
        indent = name[:len(name) - len(name.lstrip())]
        self.edits[relative].append((row, "insert", f'{indent}timeout = "{want}",  # {reason(took, took, self.runs, None)}'))
        self.decide(measured, current, want, "inserted")

    def write(self):
        for relative, edits in self.edits.items():
            lines = self.lines(relative)
            for index, kind, text in sorted(edits, reverse=True):
                if kind == "replace":
                    lines[index] = text
                else:
                    lines.insert(index + 1, text)
            (self.root / relative).write_text("\n".join(lines))


def main(argv):
    parser = argparse.ArgumentParser(description=__doc__.split("\n", 1)[0])
    parser.add_argument("--runs", nargs="+", required=True, help="one directory of build-event files per run")
    parser.add_argument("--head", help="a saved answer of the head's tests, with instantiation stacks")
    parser.add_argument("--root", default=".", help="the head's checkout (default: the working directory)")
    parser.add_argument("--write", action="store_true", help="write the timeouts (default: print them only)")
    args = parser.parse_args(argv)
    root = Path(args.root)
    runs = [Path(directory).name for directory in args.runs]
    try:
        times, attempts, skipped, copies = measure(args.runs)
        head = raises.tests(raises.head_answer(root, args.head))
    except (raises.Unreadable, OSError, ValueError, KeyError) as failure:
        print(f"::error::timeout_regen.py: {failure}", file=sys.stderr)
        return 2
    lines_word = "line that is" if skipped == 1 else "lines that are"
    copies_word = "file that copies" if copies == 1 else "files that copy"
    print(f"timeout_regen.py: {len(runs)} runs, {attempts} attempts of {len(times)} tests ({skipped} {lines_word} "
          f"no JSON skipped, {copies} {copies_word} another skipped)", file=sys.stderr)
    if not any(label in times for label in head):
        print("::error::timeout_regen.py: UNKNOWN: the head's answer holds no test the runs measured", file=sys.stderr)
        return 2

    plan = Plan(root, runs, head, times)
    groups = collections.defaultdict(list)
    for label, (_, _, frames) in head.items():
        found = raises.setter(root, frames)
        if found:
            site = ("line", found[0], found[1])
        else:
            call = innermost(root, frames)
            site = ("call", *call) if call else None
        if site is None:
            if label in times:
                plan.decide([label], None, None, "unreachable: no frame of its call is in the checkout")
            continue
        groups[site].append(label)
    for (kind, relative, number), members in groups.items():
        measured = [label for label in members if label in times]
        if not measured:
            continue
        longest_of = {label: tenths_up(max(times[label].values())) for label in measured}
        (plan.line if kind == "line" else plan.call)(relative, number, members, measured, longest_of)

    print("# label\t" + "\t".join(runs) + "\tlongest\tbefore\tafter\twhat")
    absent = sorted(label for label in times if label not in head)
    for label in sorted(plan.decisions):
        before, after, action = plan.decisions[label]
        before = before or head[label][0]
        after = after or head[label][0]
        took = "\t".join(f"{tenths_up(times[label][run]):.1f}" if run in times[label] else "" for run in runs)
        print(f"{label}\t{took}\t{tenths_up(max(times[label].values())):.1f}\t{before}\t{after}\t{action}")
    for label in absent:
        print(f"{label}\t\t\t\t\tnot a test at the head")
    for label in sorted(plan.unreachable):
        current, took = head[label][0], tenths_up(max(times[label].values()))
        holds = "holds" if SECONDS[current] - MARGIN >= 2 * took else "does not hold"
        print(f"timeout_regen.py: {label}: {current} ({SECONDS[current]} s) {holds} {MARGIN} s plus twice {took:.1f} s")

    counts = collections.Counter(action.split(":", 1)[0] for _, _, action in plan.decisions.values())
    summary = ", ".join(f"{counts[action]} {action}" for action in ACTIONS)
    tail = f"; {len(absent)} measured tests are not at the head" if absent else ""
    print(f"timeout_regen.py: {len(plan.decisions)} measured tests at the head: {summary}{tail}", file=sys.stderr)
    changed = sum(len(edits) for edits in plan.edits.values())
    if args.write:
        plan.write()
        print(f"timeout_regen.py: wrote {changed} lines in {len(plan.edits)} files", file=sys.stderr)
    else:
        print(f"timeout_regen.py: {changed} lines in {len(plan.edits)} files would change (--write writes them)",
              file=sys.stderr)
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
