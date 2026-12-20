#!/usr/bin/env python3
"""Names the catching test, its failure text and its file on each generated W4 row of the controls
tree's mutation table, by the rule below, and leaves every other row as it is.

usage: fill-mutation-tests.py <controls tree>

Every generated row (move-before, move-after, drop-header, swap-deadline) mutates a size check of
W1's table, so W1's table is its test:
  - swap-deadline: the size verdict read before the window's deadline; the two deadline cells fail
    with "oversized send on a window <state> = ..., want ErrWindowDeadline ...".
  - a move of window.request's check past its reply inbox's subscribe: the request cell's count of
    subscription inserts moves ("refused request subscribed before its size check: ...").
  - every other move and every drop-header: a send the path's own check no longer refuses first
    reaches nats.go under an ended context, a held pending limit or a held handshake, and answers
    another error than the size refusal ("an oversized send answered ..., want ErrTooLarge and
    ErrRefused").
The table is read and written as w4mut's writeRows does (csv, tab-separated), and a table that does
not round-trip byte for byte is refused.
"""
import csv
import io
import sys
from pathlib import Path

COLUMNS = ["id", "kind", "head", "file", "line", "file_sha256", "mutant_sha256", "test", "failure_text",
           "test_file", "test_file_sha256", "outcome", "change"]
TEST = "TestEverySendRefusesAMessagePastTheMaxPayloadBeforeItWaitsOrReadsItsContext"
TEST_FILE = "packages/envoy/internal/bus/every_send_payload_test.go"
DEADLINE = "oversized send on a window %s = %v, want ErrWindowDeadline without ErrTooLarge or ErrRefused"
INSERTS = "refused request subscribed before its size check: account num_inserts = %d, want unchanged %d"
REFUSAL = "an oversized send answered %v, want ErrTooLarge and ErrRefused"
GENERATED = {"move-before", "move-after", "drop-header", "swap-deadline"}


def write(rows):
    out = io.StringIO()
    w = csv.writer(out, delimiter="\t", lineterminator="\n", quoting=csv.QUOTE_MINIMAL)
    for r in rows:
        w.writerow(r)
    return out.getvalue()


def main():
    if len(sys.argv) != 2:
        sys.exit(__doc__)
    table = Path(sys.argv[1]) / "data" / "mutations.tsv"
    text = table.read_text()
    rows = list(csv.reader(io.StringIO(text), delimiter="\t"))
    if rows[0] != COLUMNS:
        sys.exit("not w4mut's thirteen columns")
    if write(rows) != text:
        sys.exit("the table does not round-trip through csv; refusing to rewrite it")
    filled = 0
    for r in rows[1:]:
        if r[1] not in GENERATED:
            continue
        if r[1] == "swap-deadline":
            failure = DEADLINE
        elif r[0].startswith("window-request-move-"):
            failure = INSERTS
        else:
            failure = REFUSAL
        r[7], r[8], r[9] = TEST, failure, TEST_FILE
        filled += 1
    table.write_text(write(rows))
    print(f"named the test of {filled} generated rows")


if __name__ == "__main__":
    main()
