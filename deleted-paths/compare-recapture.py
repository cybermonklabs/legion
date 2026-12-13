#!/usr/bin/env python3
"""Compare the rows a recapture of testdata/attribute-encodings.json wrote with main's committed rows.

Usage: compare-recapture.py <committed.json> <rows> <dir>
  <committed.json>  main's attribute-encodings.json
  <rows>            the recapture command's PMDOC_CAPTURE_ROWS, comma-separated
  <dir>             holds one <route>.json per route that wrote an output, and <route>.run.txt

For each route it prints whether the run wrote an output (and the run's last lines where it did
not), and for each named row whether it equals main's committed row, field by field.
"""
import json
import os
import sys


def rows(capture):
    return {(row.get("source"), row.get("name")): row for row in capture["inputs"]}


def main():
    committed, names, directory = sys.argv[1], sys.argv[2].split(","), sys.argv[3]
    want = rows(json.load(open(committed)))
    keys = sorted(k for k in want if k[1] in names)
    print(f"{len(keys)} committed rows named by the command ({len(names)} names)")
    for route in sorted(f[: -len(".run.txt")] for f in os.listdir(directory) if f.endswith(".run.txt")):
        output = os.path.join(directory, route + ".json")
        if not os.path.exists(output):
            run = open(os.path.join(directory, route + ".run.txt"), errors="replace").read().strip().splitlines()
            print(f"{route}: no output; last lines: {' | '.join(run[-4:])}")
            continue
        got = rows(json.load(open(output)))
        equal = [k for k in keys if got.get(k) == want[k]]
        print(f"{route}: {len(equal)} of {len(keys)} named rows equal main's committed rows")
        for k in keys:
            if got.get(k) != want[k]:
                differs = sorted(f for f in set(want[k]) | set(got.get(k, {})) if want[k].get(f) != got.get(k, {}).get(f))
                print(f"  {k[0]} {k[1]}: differs in {differs}")


if __name__ == "__main__":
    main()
