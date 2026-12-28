import re
import subprocess
import sys
from pathlib import Path

old_base, old_head, new_base, new_head, destination = sys.argv[1:]
old_range = f"{old_base}..{old_head}"
new_range = f"{new_base}..{new_head}"

def git(*args):
    return subprocess.check_output(["git", *args], text=True)

counts = tuple(int(git("rev-list", "--count", interval)) for interval in (old_range, new_range))
text = git("range-diff", "--no-color", old_range, new_range)
result = f"Old: {old_range}\nNew: {new_range}\n\n{text}"
Path(destination).write_text(result)
print(result, end="")
rows = re.findall(r"^\s*(\d+|-):\s+[\da-f-]+\s+([=<>!])\s+(\d+|-):\s+[\da-f-]+(?:\s|$)", text, re.MULTILINE)
expected = [(str(n), "=", str(n)) for n in range(1, counts[0] + 1)]
if not counts[0] or counts[0] != counts[1] or rows != expected:
    sys.exit(f"Range comparison failed: commits {counts}, relations {rows}")
print(f"All {counts[0]} commits match in order.")
