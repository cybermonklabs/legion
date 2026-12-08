#!/usr/bin/env python3
"""Compare the census of the priority-list corpus that two heads' Go tests logged.

    list_corpus_census.py --before <path> --after <path>

It is C5d of the db-cost plan of #7215 (its S7.5 and its Trace table): C5 builds the corpus
of packages/envoy/internal/dispatch/api/priority_list_corpus_test.go with six side-table
triggers paused, and the corpus the five tests read must be the one the head before it built.
Its tests are in list_corpus_census.test.sh, beside it.

Each path is a file of go test -json events (gotestsum's --jsonfile is one), a go test log, or a
directory, every file under which is read: collect's go-test-events-<job id>/ of
database_cost.py, or the directory of a whole run. A line that parses as a JSON object with an
Action is an event, and the Output of a test's events is joined in their order before it is cut
into lines, since test2json splits a long line over several events; a line that parses as JSON
with no Action (a span line of packages/envoy/testdbcost) is no output; any other line is a
log's own line.

The census is the line each corpus test prints first and every failure of listCorpus.hold ends
with: listCorpus.String's `corpus: <n> issues over <n> projects, ...`. A field is one count
of that line, named as the Go code names it (listCorpusIssues for a constant of the corpus,
census.<field> for what the build read back, done, parented, stating, trees and depth for the
build's own counts, and largestPriority for the largest priority's id): every count of rows that
hold holds and every count the build reports. The comparison leaves out the physical sizes: the
byte widths (the averages and percentiles of a row, of search and of the narrow columns) and the
issues table's heap and TOAST page counts, which hold holds to floors and to a range in each run,
and any time, which the line does not hold. A page count is a size in 8 KiB pages, and it moves
between runs of one build: the build runs with autovacuum on, and an autovacuum that falls inside
it can let later rows reuse space the search update freed, so the TOAST pages that
`vacuum (analyze)` leaves differ by run. On the pod's PostgreSQL 18.7 server C5's
head logged 14704 TOAST pages in one run and 14708 in another, and the head before C5 14708 and,
with C5's census checks added and its triggers still on, 14704. The two page counts are printed
with each side's values as not compared, and fail nothing.

Each side must log one value of each of its fields: two census lines of one side that give a
field two values, or give it in one and not in the other, make it exit 1 naming the field. The
before side must log every field of the census: each field the head before C5 logs, and, where it
logs any count that C5's head added to the line (ADDED), each of those too. A before side that
lacks one, such as a census line cut short, exits 1 naming the first it lacks in the line's
order, since a field it does not log would otherwise go uncompared. A field the before side logs
must have the same value on the after side, and a field the after side does not log fails as much
as a changed one: it exits 1 with one line for each, naming the field and both values. A field
that only the after side logs (a count the after head added to the line) is printed as not
compared and fails nothing. With every field of the census on the before side and each equal on
the after side it exits 0 and says how many it compared. A usage error, a path it cannot read,
and a side that logs no census line exit 2.
"""

from __future__ import annotations

import argparse
import json
import re
import sys
from pathlib import Path

# The start of a census line, which the fields below are read after.
CENSUS = re.compile(r"corpus: \d+ issues over \d+ projects")

# Each field of the census line: its name, and the pattern whose one group is its value.
FIELDS: list[tuple[str, re.Pattern[str]]] = [
    (name, re.compile(pattern))
    for name, pattern in [
        ("listCorpusIssues", r"^corpus: (\d+) issues over"),
        ("listCorpusProjects", r" issues over (\d+) projects,"),
        ("done", r" (\d+) done and "),
        ("parented", r" (\d+) with a parent;"),
        ("listCorpusPriorities", r" (\d+) live priorities and 1 gone;"),
        ("listCorpusAdvancing", r" (\d+) issues advancing a live priority,"),
        ("stating", r" (\d+) of them stating one of their own"),
        ("trees", r" over (\d+) trees "),
        ("depth", r" at most (\d+) levels deep;"),
        ("listCorpusLargest", r" (\d+) under \S+, the largest,"),
        ("largestPriority", r" \d+ under (\S+), the largest,"),
        ("listCorpusLargestOpen", r" the largest, (\d+) of them open;"),
        ("census.primaryArtifacts", r" (\d+) primary artifacts;"),
        ("census.searchOver2000", r" (\d+)/\d+ > 2000 B\)"),
        ("census.issues", r" \d+/(\d+) > 2000 B\)"),
        ("census.issueEmbeddings", r" issue embeddings (\d+)"),
        ("census.issueCoverage", r" issue coverage (\d+)"),
        ("census.issueSearchItems", r" issue search items (\d+)"),
        ("census.issueSearchTerms", r" issue search terms (\d+)"),
        ("census.artifactCoverage", r" artifact coverage (\d+)"),
        ("census.documentSearchItems", r" document search items (\d+)"),
        ("census.emptyTitleLexemes", r" issues with no title_lexemes (\d+)"),
        ("census.searchWithoutA", r" with no A-weight search (\d+)"),
        ("census.staleRefKeys", r" primary artifacts with another ref_key (\d+)"),
        ("census.disabledTriggers", r" triggers disabled (\d+)"),
    ]
]

# The fields of FIELDS that C5's head added to the census line: the head before C5 logs none of
# them, and every census line logs every other field.
ADDED = frozenset({
    "census.issueEmbeddings",
    "census.issueCoverage",
    "census.issueSearchItems",
    "census.issueSearchTerms",
    "census.artifactCoverage",
    "census.documentSearchItems",
    "census.emptyTitleLexemes",
    "census.searchWithoutA",
    "census.staleRefKeys",
    "census.disabledTriggers",
})

# The physical sizes the census line holds that are printed and not compared: each side's values.
PAGES: list[tuple[str, re.Pattern[str]]] = [
    ("census.heapPages", re.compile(r" issues (\d+) heap pages ")),
    ("census.toastPages", re.compile(r" (\d+) TOAST pages,")),
]


class Failure(Exception):
    pass


def files(path: str) -> list[Path]:
    root = Path(path)
    if root.is_file():
        return [root]
    if root.is_dir():
        return sorted(p for p in root.rglob("*") if p.is_file())
    raise Failure(f"{path} is no file and no directory")


def lines_of(path: Path) -> list[str]:
    """The output lines of one file: each test's event Output joined in order and cut into lines,
    and each line that is no JSON as it stands."""
    try:
        text = path.read_text(encoding="utf-8", errors="replace")
    except OSError as error:
        raise Failure(f"cannot read {path}: {error.strerror}") from error
    outputs: dict[tuple[str, str], list[str]] = {}
    own: list[str] = []
    for line in text.splitlines():
        try:
            event = json.loads(line)
        except ValueError:
            own.append(line)
            continue
        if not isinstance(event, dict):
            own.append(line)
            continue
        if event.get("Action") == "output":
            key = (str(event.get("Package", "")), str(event.get("Test", "")))
            outputs.setdefault(key, []).append(str(event.get("Output", "")))
    lines = list(own)
    for parts in outputs.values():
        lines.extend("".join(parts).splitlines())
    return lines


def censuses(path: str) -> list[dict[str, str]]:
    """Each census line under path, as its fields."""
    found = []
    for file in files(path):
        for line in lines_of(file):
            start = CENSUS.search(line)
            if start is None:
                continue
            text = line[start.start():]
            fields = {}
            for name, pattern in FIELDS + PAGES:
                match = pattern.search(text)
                if match is not None:
                    fields[name] = match.group(1)
            found.append(fields)
    if not found:
        raise Failure(f"{path} logs no line of the list corpus's census (`corpus: <n> issues over <n> projects, ...`)")
    return found


def one_census(side: str, path: str) -> tuple[dict[str, str], list[str], int, dict[str, str], list[str]]:
    """The side's one value of each field, the lines naming each field its census lines disagree
    on, how many census lines it read, each page count's values, smallest first, and the fields
    any of its census lines logs."""
    found = censuses(path)
    names = [name for name, _ in FIELDS if any(name in fields for fields in found)]
    values: dict[str, str] = {}
    disagreements = []
    for name in names:
        seen = sorted({fields.get(name, "none") for fields in found})
        if len(seen) > 1:
            disagreements.append(f"the {side} side's census lines give {name} {len(seen)} values: {', '.join(seen)}")
        else:
            values[name] = seen[0]
    pages: dict[str, str] = {}
    for name, _ in PAGES:
        seen = sorted({int(fields[name]) for fields in found if name in fields})
        pages[name] = "/".join(str(value) for value in seen) or "none"
    return values, disagreements, len(found), pages, names


def first_unlogged(names: list[str]) -> str | None:
    """The first field of FIELDS, in the census line's order, that a before side logging `names`
    lacks: any field outside ADDED, and a field of ADDED where the side logs another of them."""
    logged = set(names)
    added = not ADDED.isdisjoint(logged)
    for name, _ in FIELDS:
        if name not in logged and (added or name not in ADDED):
            return name
    return None


def parse(argv: list[str]) -> argparse.Namespace:
    parser = argparse.ArgumentParser(
        prog="list_corpus_census.py",
        description="Compare the list corpus's census that two heads' Go tests logged.")
    parser.add_argument("--before", required=True, help="the before head's go test events, log, or a directory of them")
    parser.add_argument("--after", required=True, help="the after head's go test events, log, or a directory of them")
    return parser.parse_args(argv)


def main(argv: list[str]) -> int:
    args = parse(argv)
    try:
        before, before_split, before_lines, before_pages, before_names = one_census("before", args.before)
        after, after_split, after_lines, after_pages, _ = one_census("after", args.after)
    except Failure as error:
        print(f"list_corpus_census: {error}", file=sys.stderr)
        return 2
    differences = before_split + after_split
    unlogged = first_unlogged(before_names)
    if unlogged is not None:
        differences.insert(0, f"the before side logs no {unlogged}, the first field of the census it lacks")
    for name, value in before.items():
        if name not in after:
            differences.append(f"{name} differs: before {value}, after none")
        elif after[name] != value:
            differences.append(f"{name} differs: before {value}, after {after[name]}")
    for name, value in after.items():
        if name not in before:
            print(f"list_corpus_census: not compared, logged by the after side alone: {name} {value}")
    for name, _ in PAGES:
        print(f"list_corpus_census: not compared, a physical size: {name} before {before_pages[name]}, after {after_pages[name]}")
    for line in differences:
        print(f"list_corpus_census: {line}")
    if differences:
        return 1
    print(f"list_corpus_census: the {len(before)} fields the before side logs are equal at both heads "
          f"({before_lines} census lines before, {after_lines} after)")
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
