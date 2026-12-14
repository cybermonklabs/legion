#!/usr/bin/env python3
"""List overlapping old-line regions in two diffs from the same base."""
import re
import subprocess
import sys

repo, base, left, right = sys.argv[1:]
def regions(revision):
    text = subprocess.check_output(["git", "-C", repo, "diff", "--no-ext-diff", "--no-renames", "--unified=0", base, revision], text=True)
    result = {}
    current = None
    for line in text.splitlines():
        if line.startswith("diff --git a/"):
            current = line.split(" b/", 1)[1]
        elif line.startswith("@@ "):
            m = re.match(r"@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@", line)
            if not m or current is None:
                raise SystemExit(f"UNKNOWN: cannot parse diff hunk {line}")
            start = int(m[1])
            count = int(m[2]) if m[2] is not None else 1
            result.setdefault(current, []).append((start, count))
    if not result:
        raise SystemExit(f"UNKNOWN: no text hunks from {base} to {revision}")
    return result

def overlaps(a, b):
    x, nx = a
    y, ny = b
    if nx == 0 and ny == 0:
        return x == y
    if nx == 0:
        return y - 1 <= x < y + ny
    if ny == 0:
        return x - 1 <= y < x + nx
    return max(x, y) < min(x + nx, y + ny)

if not overlaps((7, 2), (8, 1)) or overlaps((7, 1), (10, 1)):
    raise SystemExit("UNKNOWN: planted overlap/non-overlap control failed")
a, b = regions(left), regions(right)
common = sorted(set(a) & set(b))
if "packages/daemon/internal/store/claims.go" not in common:
    raise SystemExit("UNKNOWN: known common claim scanner was not enumerated")
print(f"CONTROL: planted overlap detected; separated regions stayed quiet. READ: {len(a)} branch files, {len(b)} main files, {len(common)} common text files")
for name in common:
    hits = [(x, y) for x in a[name] for y in b[name] if overlaps(x, y)]
    for x, y in hits:
        print(f"{name}: branch old {x[0]},{x[1]} / main old {y[0]},{y[1]}")
