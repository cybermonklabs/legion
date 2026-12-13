#!/usr/bin/env python3
"""Print each group of standins-all.py's builds.tsv as the version interval of each package.

Usage: intervals.py <builds.tsv> <kind>    (kind: asks, askgate or sources)

One line per group, oldest first: its key, how many builds share it, the first and last publish
time, and for each package the first and last version and the count. It exits 1 when a group is
not one interval of a package's builds in publish order (a key that comes back after another),
since then a version range would not name the group.
"""
import csv
import sys


def main(path, kind):
    rows = sorted(csv.DictReader(open(path), delimiter="\t"), key=lambda row: row["published"])
    groups, recurs = {}, False
    for package in sorted({row["build"].split("@")[0] for row in rows}):
        sequence = [row[kind] for row in rows if row["build"].startswith(package + "@")]
        changes = sum(1 for a, b in zip(sequence, sequence[1:]) if a != b)
        recurs |= changes != len(set(sequence)) - 1
    for row in rows:
        groups.setdefault(row[kind], []).append(row)
    print("key\tbuilds\tfirst published\tlast published\tversions")
    for key, members in sorted(groups.items(), key=lambda item: item[1][0]["published"]):
        packages = {}
        for row in members:
            package, version = row["build"].split("@", 1)
            packages.setdefault(package, []).append(version)
        versions = "; ".join(f"{p} {v[0]}..{v[-1]} ({len(v)})" for p, v in sorted(packages.items()))
        print(f"{key}\t{len(members)}\t{members[0]['published']}\t{members[-1]['published']}\t{versions}")
    return 1 if recurs else 0


if __name__ == "__main__":
    if len(sys.argv) != 3:
        sys.exit(__doc__)
    sys.exit(main(sys.argv[1], sys.argv[2]))
