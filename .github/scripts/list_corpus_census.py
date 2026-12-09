#!/usr/bin/env python3
"""Compare the census of the priority-list corpus that two heads' Go tests logged.

    list_corpus_census.py --before <path> --after <path> [--before-admission pre-c5-9da42eed | --c5-restored]

It is C5d of the db-cost plan of #7215 (its S7.5 and its Trace table): C5 builds the corpus
of packages/envoy/internal/dispatch/api/priority_list_corpus_test.go with six side-table
triggers paused, and the corpus the seven native tests read must be the one the head before it built.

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

Every census line on both sides must contain all 25 comparison fields by default. A missing
field exits 1 naming the first field that line lacks; another line cannot supply it. Two lines
of one side that give a field different values, including a value in one and none in another,
also exit 1. By default, compared fields must have the same values on both sides.

The one historical 15-field capture is admitted only with --before-admission pre-c5-9da42eed.
HISTORICAL_BEFORE below binds its exact stored bytes to the producer documented in the fixture
README; the historical source is not restored or executed here. The selector requires a single
file with that SHA-256, not a directory or a normalized census payload. Those same bytes are
parsed. Other captures or transformed forms need their own reviewed binding. This admission
compares only the producer's 15 fields and prints the ten after-only additions as not compared,
without supplying zeros; every after line still needs all 25 fields. Physical sizes stay outside
comparison. With complete records and equal compared fields it exits 0 and says how many it
compared. A usage error, an invalid admission binding, a path it cannot read, and a side that logs
no census line exit 2.

--c5-restored compares a C5 pair: a before head that builds the corpus with the six side-table
triggers on and an after head that restores C5's pause of them, both logged in the current format.
Select it only for such a pair whose before and after head SHAs are recorded, with source evidence
at those exact heads that the product SQL the list tests run, with every view and function it
reaches, and every listCorpus.hold assertion read none of the tables the six counts count. C5_EFFECT
below fixes those six counts, and no argument names another field: for each, a line prints both
values and the difference, and an after value above the before value exits 1. Every other field
must be equal, the computed-column and disabled-trigger counts included, and every record of both
sides still needs all 25 fields. The flag beside --before-admission is a usage error, so no
historical capture or missing field selects the mode or exempts a field. With complete records,
equal other fields and no rise it exits 0 and says how many fields were equal and how many of the
six counts fell.
"""

from __future__ import annotations

import argparse
import hashlib
import json
import re
import sys
from dataclasses import dataclass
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


@dataclass(frozen=True)
class HistoricalAdmission:
    selector: str
    sha256: str
    producer: str
    fields: tuple[str, ...]


# Reviewed interpretation of the stored, trimmed and filename-colon-escaped before.jsonl.
# testdata/list-corpus-census/README.md documents this producer's
# TestNoListingRequestReadsMoreOnTheGenericPlan capture: 124 events cut to three.
# The producer object is absent locally; this binds documented provenance, not re-executed source.
HISTORICAL_BEFORE = HistoricalAdmission(
    selector="pre-c5-9da42eed",
    sha256="fca3a20b469972b4a0830eb88f03b430c7b969b5e3c0babc198e9077f60f77e3",
    producer="9da42eedda2cb3226218071ddb4382da51a31e6f",
    fields=(
        "listCorpusIssues",
        "listCorpusProjects",
        "done",
        "parented",
        "listCorpusPriorities",
        "listCorpusAdvancing",
        "stating",
        "trees",
        "depth",
        "listCorpusLargest",
        "largestPriority",
        "listCorpusLargestOpen",
        "census.primaryArtifacts",
        "census.searchOver2000",
        "census.issues",
    ),
)

# The six counts of the rows that the six side-table triggers C5 pauses write: C5's effect, which
# --c5-restored lets fall and never rise. No argument names another field.
C5_EFFECT = (
    "census.issueEmbeddings",
    "census.issueCoverage",
    "census.issueSearchItems",
    "census.issueSearchTerms",
    "census.artifactCoverage",
    "census.documentSearchItems",
)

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


def lines_of(path: Path, admission: HistoricalAdmission | None = None) -> list[str]:
    """The output lines of one file: each test's event Output joined in order and cut into lines,
    and each line that is no JSON as it stands. Hash and parse the same stored bytes."""
    try:
        raw = path.read_bytes()
    except OSError as error:
        raise Failure(f"cannot read {path}: {error.strerror}") from error
    if admission is not None:
        digest = hashlib.sha256(raw).hexdigest()
        if digest != admission.sha256:
            raise Failure(f"{path} has SHA-256 {digest}; admission {admission.selector} binds "
                          f"{admission.sha256} from documented producer {admission.producer}")
    text = raw.decode("utf-8", errors="replace")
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


def censuses(path: str, admission: HistoricalAdmission | None = None) -> list[dict[str, str]]:
    """Each census line under path, as its fields."""
    if admission is not None and Path(path).is_dir():
        raise Failure(f"admission {admission.selector} binds one file's stored bytes, not a directory: {path}")
    found = []
    for file in files(path):
        for line in lines_of(file, admission):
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


def one_census(
    side: str, path: str, admission: HistoricalAdmission | None = None,
) -> tuple[dict[str, str], list[str], int, dict[str, str]]:
    """The side's field values, completeness failures and disagreements, number of census lines,
    and each page count's values, smallest first. Validate each record before aggregation."""
    found = censuses(path, admission)
    required = admission.fields if admission is not None else tuple(name for name, _ in FIELDS)
    problems = []
    for index, fields in enumerate(found, 1):
        missing = next((name for name in required if name not in fields), None)
        if missing is not None:
            label = f"the {side} side" if len(found) == 1 else f"census line {index} of the {side} side"
            problems.append(f"{label} logs no {missing}, the first field of the census it lacks")
    names = [name for name, _ in FIELDS if any(name in fields for fields in found)]
    values: dict[str, str] = {}
    for name in names:
        seen = sorted({fields.get(name, "none") for fields in found})
        if len(seen) > 1:
            problems.append(f"the {side} side's census lines give {name} {len(seen)} values: {', '.join(seen)}")
        else:
            values[name] = seen[0]
    pages: dict[str, str] = {}
    for name, _ in PAGES:
        seen = sorted({int(fields[name]) for fields in found if name in fields})
        pages[name] = "/".join(str(value) for value in seen) or "none"
    return values, problems, len(found), pages


def parse(argv: list[str]) -> argparse.Namespace:
    parser = argparse.ArgumentParser(
        prog="list_corpus_census.py",
        description="Compare the list corpus's census that two heads' Go tests logged.")
    parser.add_argument("--before", required=True, help="the before head's go test events, log, or a directory of them")
    parser.add_argument("--after", required=True, help="the after head's go test events, log, or a directory of them")
    # The two choices exclude each other: the C5 pair compares two current-format sides, so no
    # historical admission's absent fields can be read as C5's effect.
    mode = parser.add_mutually_exclusive_group()
    mode.add_argument("--before-admission", choices=(HISTORICAL_BEFORE.selector,),
                      help="read the before file through this reviewed, exact-byte historical admission")
    mode.add_argument("--c5-restored", action="store_true",
                      help="compare a C5 pair: the six counts C5 pauses may fall and may not rise, "
                           "and every other field must be equal")
    return parser.parse_args(argv)


def main(argv: list[str]) -> int:
    args = parse(argv)
    admission = HISTORICAL_BEFORE if args.before_admission is not None else None
    try:
        before, before_split, before_lines, before_pages = one_census("before", args.before, admission)
        after, after_split, after_lines, after_pages = one_census("after", args.after)
    except Failure as error:
        print(f"list_corpus_census: {error}", file=sys.stderr)
        return 2
    differences = before_split + after_split
    if admission is not None:
        print(f"list_corpus_census: admitted before {admission.selector}, SHA-256 {admission.sha256}, "
              f"documented producer {admission.producer}")
    fell = unchanged = 0
    for name, value in before.items():
        if name not in after:
            differences.append(f"{name} differs: before {value}, after none")
        elif args.c5_restored and name in C5_EFFECT:
            change = int(after[name]) - int(value)
            print(f"list_corpus_census: C5's effect, which may fall and may not rise: {name} before {value}, "
                  f"after {after[name]}, difference {change:+d}")
            if change > 0:
                differences.append(f"{name} rose: before {value}, after {after[name]}, difference {change:+d}; "
                                   f"the after side, which restores C5's pause of the trigger that writes these rows, "
                                   f"may not hold more of them")
            elif change < 0:
                fell += 1
            else:
                unchanged += 1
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
    if args.c5_restored:
        equal = sum(name not in C5_EFFECT for name in before)
        print(f"list_corpus_census: with --c5-restored, the {equal} fields other than C5's effect are equal at both "
              f"heads, and of C5's {len(C5_EFFECT)} effect counts {fell} fell, {unchanged} are unchanged and none rose "
              f"({before_lines} census lines before, {after_lines} after)")
        return 0
    print(f"list_corpus_census: the {len(before)} fields the before side logs are equal at both heads "
          f"({before_lines} census lines before, {after_lines} after)")
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
