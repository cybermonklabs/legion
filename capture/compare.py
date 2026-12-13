#!/usr/bin/env python3
"""Compare two attribute-encoding captures row by row.

Usage: compare.py <expected.json> <actual.json>

Prints the command and base of each, then one line per row whose input digest or fields differ:
its source, its name, the fields that differ and the expected row's captured_at, if any. Rows
present in one capture alone are printed as missing. Exits 0 when no row differs, 1 otherwise.
"""
import json
import sys


def rows(capture):
    return {(row["source"], row["name"]): row for row in capture["inputs"]}


def main(expected_path, actual_path):
    expected = json.load(open(expected_path))
    actual = json.load(open(actual_path))
    for label, capture in (("expected", expected), ("actual", actual)):
        print(f"{label}: base={capture.get('base')} rows={len(capture['inputs'])}")
    print(f"command equal: {expected.get('command') == actual.get('command')}")
    print(f"row order equal: {list(rows(expected)) == list(rows(actual))}")
    want, got = rows(expected), rows(actual)
    differing = 0
    for key in sorted(set(want) | set(got)):
        if key not in got or key not in want:
            differing += 1
            print(f"{key[0]}\t{key[1]}\tmissing from {'actual' if key not in got else 'expected'}")
            continue
        a, b = want[key], got[key]
        fields = sorted(f for f in set(a["fields"]) | set(b["fields"]) if a["fields"].get(f) != b["fields"].get(f))
        digest = a.get("input_sha256") != b.get("input_sha256")
        if fields or digest:
            differing += 1
            note = f"\tcaptured_at={a['captured_at']}" if a.get("captured_at") else ""
            print(f"{key[0]}\t{key[1]}\t{'input_sha256 ' if digest else ''}{','.join(fields)}{note}")
    print(f"rows differing: {differing}")
    return 1 if differing else 0


if __name__ == "__main__":
    if len(sys.argv) != 3:
        sys.exit(__doc__)
    sys.exit(main(sys.argv[1], sys.argv[2]))
