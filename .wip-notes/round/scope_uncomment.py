"""scope_uncomment.py <base> <path>...: after tools/uncomment rewrote <path> in the working tree,
keep its removals only where they touch lines the branch wrote since <base> (the merge base with
main). For each comment group uncomment removes: a group with no line of the branch is put back;
a group whose branch lines were only inserted into a comment the base holds loses those lines alone,
which restores the base's text; and a group the branch edited (a base line replaced) goes whole.
Other hunks (gofmt realigning fields) are put back; run gofmt after. A file the base does not hold
keeps every edit."""
import difflib
import subprocess
import sys


def show(rev, path):
    cp = subprocess.run(["git", "show", f"{rev}:{path}"], capture_output=True, text=True)
    return cp.stdout.splitlines(True) if cp.returncode == 0 else None


def main():
    base, paths = sys.argv[1], sys.argv[2:]
    for path in paths:
        a = show(base, path)
        b = show("HEAD", path)
        if a is None or b is None:
            continue
        u = open(path).read().splitlines(True)
        origin = {}
        for tag, i1, i2, j1, j2 in difflib.SequenceMatcher(None, a, b, autojunk=False).get_opcodes():
            for j in range(j1, j2):
                origin[j] = {"equal": "base", "insert": "insert", "replace": "replace"}[tag]
        out, restored, trimmed, dropped = [], 0, 0, 0
        for tag, i1, i2, j1, j2 in difflib.SequenceMatcher(None, b, u, autojunk=False).get_opcodes():
            if tag == "equal":
                out.extend(b[i1:i2])
                continue
            kinds = {origin[i] for i in range(i1, i2)}
            if tag == "delete" and "replace" in kinds:
                dropped += 1
            elif tag == "delete" and "insert" in kinds:
                out.extend(b[i] for i in range(i1, i2) if origin[i] == "base")
                trimmed += 1
            elif tag == "delete" or "base" in kinds:
                out.extend(b[i1:i2])
                restored += 1
            else:
                out.extend(u[j1:j2])
        open(path, "w").write("".join(out))
        print(f"{path}: {dropped} edited groups dropped, {trimmed} trimmed to the base, {restored} put back")


main()
