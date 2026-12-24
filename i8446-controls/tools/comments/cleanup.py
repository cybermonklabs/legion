#!/usr/bin/env python3
"""Comment cleanup for INFRA-8446's final head.

Decisions: dispatch://INFRA-8446/comment/e5d33ac2-0c97-4379-9b97-83b922a135ac,
dispatch://INFRA-8446/comment/bde7e76d-cd89-4d57-b4e7-2cdf7ede8a6a and the architect's correction
of 21:50Z: #10646's diff from main adds no code comment other than //go: lines and //nolint: lines
with their required explanation (.golangci.yml sets nolintlint require-explanation).

Usage: cleanup.py WORKSPACE LANDED_MAIN MERGE UNCOMMENT STRIP [--dry-run]

In WORKSPACE, whose working copy holds MERGE's tree, first puts back as main has it each block of
main's comment lines that MERGE replaced by comment lines of its own. It then runs main's
tools/uncomment (UNCOMMENT) on the Go and Bazel files MERGE changes against LANDED_MAIN, and
removes with STRIP (commentstrip) each comment the tool kept that starts on a line the file adds
against LANDED_MAIN, directives aside. It refuses the result unless:
  - every comment line removed is one MERGE adds against LANDED_MAIN (no comment main has goes);
  - each changed Go file holds the same tokens as before, comments left out (STRIP same);
  - no comment other than a //go: line, or a //nolint: line with its " // " explanation, starts on
    a line the result adds against LANDED_MAIN;
  - gofmt -l lists none of them.
With --dry-run, or on a refusal, it restores every file it read.
"""
import difflib
import pathlib
import subprocess
import sys
import tempfile


def git(repo, *args):
    return subprocess.run(["git", "-C", repo, *args], capture_output=True, text=True, check=True).stdout


def show(repo, rev, path):
    r = subprocess.run(["git", "-C", repo, "show", f"{rev}:{path}"], capture_output=True, text=True)
    return r.stdout if r.returncode == 0 else ""


def is_comment(line):
    return line.strip().startswith(("//", "/*", "*", "#"))


def directive(text):
    return text.startswith(("//go:", "//nolint:", "//nolint "))


def added_lines(old, new):
    """1-based numbers of the lines of new that difflib does not match in old."""
    out = set()
    for tag, _, _, j1, j2 in difflib.SequenceMatcher(None, old, new, autojunk=False).get_opcodes():
        if tag in ("insert", "replace"):
            out.update(range(j1 + 1, j2 + 1))
    return out


def restore_rewritten_comments(main_lines, lines):
    """lines with each block of main's comment lines that the merge replaced by comment lines of
    its own put back as main has it, and the count of blocks put back. A block whose main side holds
    a directive or code, or whose merge side holds code, stays as the merge has it."""
    out, restored = [], 0
    for tag, i1, i2, j1, j2 in difflib.SequenceMatcher(None, main_lines, lines, autojunk=False).get_opcodes():
        old, new = main_lines[i1:i2], lines[j1:j2]
        if (tag == "replace"
                and all(is_comment(l) or not l.strip() for l in old + new)
                and not any(directive(l.strip()) for l in old + new)):
            out.extend(old)
            restored += 1
        else:
            out.extend(new)
    return out, restored


def main():
    args = [a for a in sys.argv[1:] if a != "--dry-run"]
    dry = "--dry-run" in sys.argv
    ws, landed, merge, uncomment, strip = args
    root = pathlib.Path(ws)
    differs = git(ws, "diff", "--name-only", merge)
    if differs.strip():
        sys.exit(f"working copy differs from the merge:\n{differs}")
    paths = [p for p in git(ws, "diff", "--name-only", landed, merge).splitlines()
             if p.endswith((".go", ".bazel", ".bzl")) and (root / p).exists()]
    before = {p: (root / p).read_text() for p in paths}

    def restore():
        for p, text in before.items():
            (root / p).write_text(text)

    staged, restored = {}, 0
    for p in paths:
        text = before[p]
        if p.endswith(".go"):
            lines, n = restore_rewritten_comments(show(ws, landed, p).splitlines(), text.splitlines())
            if n:
                text = "\n".join(lines) + ("\n" if text.endswith("\n") else "")
                (root / p).write_text(text)
                restored += n
        staged[p] = text

    out = subprocess.run([uncomment, *paths], cwd=ws, capture_output=True, text=True)
    if out.returncode != 0:
        restore()
        sys.exit(f"uncomment exited {out.returncode}: {out.stderr}")
    tool_changed = {l for l in out.stdout.splitlines() if l.strip()}
    for p in paths:
        if not p.endswith(".go"):
            continue
        main_lines = show(ws, landed, p).splitlines()
        lines = added_lines(main_lines, (root / p).read_text().splitlines())
        r = subprocess.run([strip, "strip", str(root / p), ",".join(map(str, sorted(lines)))], capture_output=True, text=True)
        if r.returncode != 0:
            restore()
            sys.exit(f"strip {p}: {r.stderr}")

    problems, changed, removed = [], [], 0
    with tempfile.TemporaryDirectory() as tmp:
        for p in paths:
            new_text = (root / p).read_text()
            if new_text == before[p]:
                continue
            changed.append(p)
            merged = staged[p].splitlines()
            main_lines = show(ws, landed, p).splitlines()
            pr_added = added_lines(main_lines, merged)
            new = new_text.splitlines()
            for tag, i1, i2, _, _ in difflib.SequenceMatcher(None, merged, new, autojunk=False).get_opcodes():
                if tag in ("delete", "replace"):
                    for k in range(i1, i2):
                        if is_comment(merged[k]):
                            removed += 1
                            if k + 1 not in pr_added:
                                problems.append(f"{p}:{k + 1}: removes a comment main has: {merged[k].strip()}")
            if p.endswith(".go"):
                old_copy = pathlib.Path(tmp) / "old.go"
                old_copy.write_text(before[p])
                r = subprocess.run([strip, "same", str(old_copy), str(root / p)], capture_output=True, text=True)
                if r.returncode != 0:
                    problems.append(f"{p}: code changed: {r.stdout.strip()}{r.stderr.strip()}")
        for p in paths:
            if not p.endswith(".go"):
                continue
            result_added = added_lines(show(ws, landed, p).splitlines(), (root / p).read_text().splitlines())
            listing = subprocess.run([strip, "list", str(root / p)], capture_output=True, text=True, check=True).stdout
            for row in listing.splitlines():
                line, _, text = row.partition("\t")
                if int(line) not in result_added:
                    continue
                if not directive(text):
                    problems.append(f"{p}:{line}: keeps an added comment: {text}")
                elif text.startswith("//nolint") and " // " not in text:
                    problems.append(f"{p}:{line}: an added //nolint: line has no explanation: {text}")
    absent = []
    for p in paths:
        if not p.endswith(".go"):
            continue
        main_lines = show(ws, landed, p).splitlines()
        final = (root / p).read_text().splitlines()
        for tag, i1, i2, _, _ in difflib.SequenceMatcher(None, main_lines, final, autojunk=False).get_opcodes():
            if tag in ("delete", "replace"):
                absent += [f"{p}:{k + 1}: {main_lines[k].strip()}" for k in range(i1, i2) if is_comment(main_lines[k])]
    if changed:
        fmt = subprocess.run(["gofmt", "-l", *[p for p in changed if p.endswith(".go")]], cwd=ws, capture_output=True, text=True)
        if fmt.stdout.strip() or fmt.returncode:
            problems.append(f"gofmt -l: {fmt.stdout}{fmt.stderr}".strip())
    if dry or problems:
        restore()
    print(f"files {len(changed)} (tool {len(tool_changed)}) comment lines removed {removed} main comment blocks restored {restored}")
    for line in absent:
        print("MAIN-COMMENT-ABSENT (the merge's own change; listed for the reviewer)", line)
    for line in problems:
        print("PROBLEM", line)
    if problems:
        sys.exit(1)
    print("\n".join(changed))


if __name__ == "__main__":
    main()
