#!/usr/bin/env python3
"""Check that an integration merge does not restore paths main deleted."""
import subprocess
import sys

repo, base, main, merged = sys.argv[1:]
def names(*args):
    return set(subprocess.check_output(["git", "-C", repo, "diff", "--name-only", *args], text=True).splitlines())

deleted = names("--diff-filter=D", base, main)
added = names("--diff-filter=A", main, merged)
known = ".github/scripts/ci-router-outputs.test.sh"
if not deleted or not added or known not in deleted:
    raise SystemExit(f"UNKNOWN: could not enumerate the expected sets: deleted={len(deleted)}, added={len(added)}, known={known in deleted}")
if known not in deleted & (added | {known}):
    raise SystemExit("UNKNOWN: planted restoration was not detected")
restored = deleted & added
print(f"CONTROL: planted restoration detected. READ: {len(deleted)} main deletions, {len(added)} merge additions, {len(restored)} restored")
for name in sorted(restored):
    print(name)
sys.exit(1 if restored else 0)
