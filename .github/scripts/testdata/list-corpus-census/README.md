# The fixtures of list_corpus_census.py

These files are the inputs of `.github/scripts/list_corpus_census.test.sh`, the harness of C5d of the db-cost plan of #7215 (its S7.5 and its Trace table), which `.github/scripts/database_cost.test.sh` runs as its row C5d.
They were captured in the pod on 2026-12-05, on its PostgreSQL 18.7 server (`LEGION_TEST_PG_DSN`), and cut from those captures.
Each section below names a file, where it came from, the exact command that made it, and what was cut or changed.
The last section lists every file.

## Comparing these captures

By default, every census record on both sides must contain all 25 comparison fields, even if all ten C5-added fields are absent.
The reader checks each record before aggregation; another record cannot supply a field it lacks.
The historical `before.jsonl` is admitted only by explicitly selecting the reader's fixed, reviewed declaration:

```sh
python3 .github/scripts/list_corpus_census.py \
  --before .github/scripts/testdata/list-corpus-census/before.jsonl \
  --before-admission pre-c5-9da42eed \
  --after .github/scripts/testdata/list-corpus-census/after.jsonl
```

That declaration binds the exact 1271 stored bytes of `before.jsonl`, including the trimming and JSON filename-colon escape below, to SHA-256 `fca3a20b469972b4a0830eb88f03b430c7b969b5e3c0babc198e9077f60f77e3` and documented producer `9da42eedda2cb3226218071ddb4382da51a31e6f`.
The reader hashes and parses the same bytes, not a normalized census payload, and the filename grants no admission.
The admission requires one file, not a directory.
Other captures, including genuine historical captures and transformed representations of this one, need their own reviewed byte/source binding.
With this admission, the comparison covers the historical producer's 15 fields and labels the ten after-only additions as not compared, without inventing zeros or claiming equality for them.
The after side still needs all 25 fields in every record; widths and page counts remain outside comparison.

## What differs from the sources

- Cut: each file keeps three events of its capture, all of TestNoListingRequestReadsMoreOnTheGenericPlan: its run event, the output event that holds the list corpus's census (the line listCorpus.String gives, which the test logs first), and its pass event. The package's start and pass events, the subtests' events and every other output event are dropped: list_corpus_census.py reads only output events, and of them only a census line. Each kept line is the captured line byte for byte but for the escape below. The census line fits in one output event in both captures.
- Escaped: in each file, the colon between the test file's name and the line number that go test prints before a log line is written `\u003a`, as in the fixtures of database_cost.py (the database-cost directory's README, "What differs from the sources"): one colon in each file. It stands inside a JSON string, where the escape is the same character, so a JSON reader reads the same event. The escape is there because `.github/scripts/ci_citations.py` refuses the name of a tracked file followed by a colon and a number. The `\u003e` before ` 2000 B` is not an escape of this cut: Go's JSON encoder writes `>` so, and the capture holds it.
- Not compared: the issues table's heap and TOAST page counts are physical sizes that list_corpus_census.py prints and does not compare. Both files log 3461 heap pages and 14708 TOAST pages, but the TOAST count moves between runs of one build: the build runs with autovacuum on, and an autovacuum that falls inside it can let later rows reuse space the search update freed, so the TOAST pages that the build's `vacuum (analyze)` leaves differ by run. In the pod the same day, an earlier run of the same test at C5's head logged 14704, and so did a run of TestAPriorityListAnswersAsTheMergeBaseAnswers at the head before C5 with C5's census checks added and its six triggers still on. `hold` holds every run to its heap page range and its TOAST page floor.

## before.jsonl

TestNoListingRequestReadsMoreOnTheGenericPlan at the head before C5, commit 9da42eedda2cb3226218071ddb4382da51a31e6f, whose census line holds 17 fields: the 15 that list_corpus_census.py compares and the two page counts.
It ran in a scratch copy of that commit, made with `git -C <repository> archive 9da42eed | tar -x -C <dir>` in a `mktemp -d` directory under the pod's TMPDIR, from `<dir>/packages/envoy`:

```sh
GOGC=20 GOMAXPROCS=2 DISPATCH_TEST_DATABASE_URL="$LEGION_TEST_PG_DSN" \
  go test -p 1 -json -run '^TestNoListingRequestReadsMoreOnTheGenericPlan$' -count=1 ./internal/dispatch/api/ > before.json
```

It exited 0 after 318 s, of which the test took 81.03 s and the build of the package's test binary most of the rest; before.json held 124 events.
This is documented provenance: the producer Git object is absent locally, so this admission does not claim that the historical source was restored or executed in this workspace.

## after.jsonl

The same test at C5's head, whose census line holds 27 fields: the 15 of the head before, the 10 counts C5 adds (C5a, C5b and C5c of the plan), and the two page counts.
It ran in a scratch copy of C5's working copy, made from the repository root with `git -C <repository> ls-files -co --exclude-standard -z | tar --null -T - -cf - | tar -xf - -C <dir>` in a `mktemp -d` directory under the pod's TMPDIR, from `<dir>/packages/envoy`, with the command above writing after.json in place of before.json.
It exited 0 after 219 s, of which the test took 41.69 s; after.json held 124 events.
The working copy then differed from C5's head only in the census query, which C5 later made read the five widths of search as 0 where no issue holds a search, and in a comment: neither changes the line a corpus whose issues all hold a search logs.

## The cut

Each file is `python3 cut.py <capture> TestNoListingRequestReadsMoreOnTheGenericPlan <file>`, run once for each, with cut.py:

```python
"""cut.py <go test -json events> <test> <out>

Keeps, of the events of one go test -json run, the named test's run event, each of its output
events that holds the list corpus's census, and its pass or fail event, each line as captured but
for the escape of database-cost/README.md: a colon between a file name's extension and a number is
written \\u003a, and a hash between an extension and a name \\u0023."""
import json
import re
import sys

source, test, out = sys.argv[1:4]
CENSUS = re.compile(r"corpus: \d+ issues over \d+ projects")
ESCAPE = re.compile(rb"(\.[A-Za-z][A-Za-z0-9]*)(:)(\d)|(\.[A-Za-z][A-Za-z0-9]*)(#)([A-Za-z_])")
escapes = 0


def escaped(line: bytes) -> bytes:
    def one(found):
        global escapes
        escapes += 1
        if found.group(2):
            return found.group(1) + rb"\u003a" + found.group(3)
        return found.group(4) + rb"\u0023" + found.group(6)
    return ESCAPE.sub(one, line)


kept = []
with open(source, "rb") as events:
    for raw in events:
        event = json.loads(raw)
        if event.get("Test") != test:
            continue
        action = event.get("Action")
        if action in ("run", "pass", "fail") or (action == "output" and CENSUS.search(event.get("Output", ""))):
            kept.append(escaped(raw.rstrip(b"\n")) + b"\n")
with open(out, "wb") as into:
    into.writelines(kept)
print(f"{out}: {len(kept)} events, escapes: {escapes}")
```

For each capture it printed `3 events, escapes: 1` after the path it wrote.

## Every file

The size of each file in bytes.

- after.jsonl (1550)
- before.jsonl (1271)
