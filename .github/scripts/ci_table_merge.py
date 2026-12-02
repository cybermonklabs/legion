"""The two text steps both carries of an old table of .github/scripts/ci_job_reads.py take
(ci-reads-convert.py, which moves GATES, RULES and EXCLUDED, and ci-router-carry, which moves TAG_RUNS
and SHARED_FILE): the module's text without the old tables, and a merge of the branch's text with
main's over the merge base's, through `git merge-file`.
"""

import ast
import re
import subprocess
import tempfile
from pathlib import Path


def strip_assignments(text: str, names) -> str:
    """The module's text without each top-level statement that assigns one of `names`, and the
    comment block right above each; a run of blank lines that leaves longer than two is cut to
    two."""
    tree = ast.parse(text)
    lines = text.split("\n")
    drop = set()
    for node in tree.body:
        if isinstance(node, ast.Assign) and any(getattr(t, "id", None) in names for t in node.targets):
            first = node.lineno - 1
            while first > 0 and lines[first - 1].strip().startswith("#"):
                first -= 1
            drop.update(range(first, node.end_lineno))
    kept = [line for i, line in enumerate(lines) if i not in drop]
    return re.sub(r"\n{4,}", "\n\n\n", "\n".join(kept))


def merge_file(branch: str, base: str, main: str, labels: tuple) -> tuple:
    """`git merge-file` of the branch's text and main's over the merge base's: (the number of
    conflicts it left, the merged text), each conflict marked with the branch's side first, as git
    marks a merge's own side (HEAD, the index's stage 2) first. `labels` name the branch's side,
    the merge base and main's side in the markers. A merge-file that fails, rather than leaving
    conflicts, ends the run naming git's error."""
    with tempfile.TemporaryDirectory(prefix="ci-table-merge.") as scratch:
        paths = []
        for name, text in (("branch", branch), ("base", base), ("main", main)):
            path = Path(scratch) / name
            path.write_text(text)
            paths.append(str(path))
        done = subprocess.run(["git", "merge-file", "-p", "-L", labels[0], "-L", labels[1], "-L", labels[2], *paths],
                              capture_output=True, text=True)
    # git merge-file exits with the number of conflicts, at most 127, and -1 (255) on an error.
    if not 0 <= done.returncode <= 127:
        raise SystemExit(f"git merge-file of {labels[0]}, {labels[1]} and {labels[2]}: {done.stderr.strip()}")
    return done.returncode, done.stdout
