#!/usr/bin/env python3
"""List the paths each side changed from a named merge base."""
import subprocess
import sys

repo, base, left, right = sys.argv[1:]
def paths(to):
    data = subprocess.check_output(["jj", "-R", repo, "diff", "--name-only", "--from", base, "--to", to], text=True)
    result = set(data.splitlines())
    if not result:
        raise SystemExit(f"UNKNOWN: no changed paths were enumerated for {to}")
    return result

ours, theirs = paths(left), paths(right)
if "packages/daemon/internal/store/claims.go" not in ours:
    raise SystemExit("UNKNOWN: the known changed claim scanner was not enumerated")
print(f"READ: {len(ours)} branch paths, {len(theirs)} main paths")
for name in sorted(ours & theirs):
    print(name)
