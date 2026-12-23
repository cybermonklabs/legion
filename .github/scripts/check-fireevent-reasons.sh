#!/usr/bin/env bash
set -euo pipefail

cd "$(dirname "$0")/../.."

python3 <<'PY'
import re
import sys
from pathlib import Path

ROOT = Path("packages/dispatch/web/src")
CALL = re.compile(r"\bfireEvent\b\s*[.(]")
WINDOW = 5
# A comment line, and the only thing this reads as one: the trimmed text begins a comment. A `//`
# or a `*` anywhere else on a line is code, which is what the two bypasses this closes relied on.
COMMENT = re.compile(r"^\s*(//|/\*|\*|\{/\*)")

sites = 0
bare: list[tuple[Path, int, str]] = []

for path in sorted(ROOT.rglob("*")):
    if path.suffix not in (".ts", ".tsx") or not path.is_file():
        continue
    lines = path.read_text().splitlines()
    for index, line in enumerate(lines):
        if CALL.search(line) is None or COMMENT.match(line):
            continue
        sites += 1
        above = lines[max(0, index - WINDOW) : index]
        if any(COMMENT.match(previous) for previous in above):
            continue
        bare.append((path, index + 1, line.strip()))

if bare:
    print(
        f"{len(bare)} of {sites} fireEvent calls under {ROOT} carry no reason within the "
        f"{WINDOW} lines above them:",
        file=sys.stderr,
    )
    for path, line, text in bare:
        print(f"::error file={path},line={line}::{path}:{line}: {text}")
        print(f"  {path}:{line}", file=sys.stderr)
        print(f"    {text}", file=sys.stderr)
    print(
        "\nEach one is an interaction `@testing-library/user-event` has no form for, or it is not "
        "one. Where user-event has a form, use it: `await user.click(…)`, `await user.type(…)`, "
        "`await user.selectOptions(…)`, with `userEvent.setup()`, or `userOnFakeClock()` from "
        "web/src/__tests__/user.ts under a held clock. Where it has none, write the reason on the "
        "line above the call. A file's `biome-ignore` line is the file's claim and reasons no "
        "single call.",
        file=sys.stderr,
    )
    sys.exit(1)

print(f"every one of the {sites} fireEvent calls under {ROOT} carries a reason")
PY
