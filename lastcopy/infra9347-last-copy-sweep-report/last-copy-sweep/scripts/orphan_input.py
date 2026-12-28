"""Build blobcheck input for trees whose git admin dir is gone (or that have no .git).

Usage: orphan_input.py OUT_TSV OUT_IGNORED_COUNTS LABEL=DIR ...
Lists every regular file under DIR (not following symlinks, skipping only a
top-level `.git` file/dir), splits out the files git would ignore (origin/main's
root .gitignore as core.excludesFile plus the tree's own .gitignore files, via
`git check-ignore --no-index`), and writes the rest as blobcheck rows.
Symlinks are listed separately (their target text is the content).
"""
import os
import subprocess
import sys

GITDIR = "/work/src/legion/.git"
EXCL = "/work/infra9347/last-copy-sweep/out/main.gitignore"
ENV = dict(os.environ, GIT_OPTIONAL_LOCKS="0", GIT_NO_LAZY_FETCH="1")

out = open(sys.argv[1], "w")
counts = open(sys.argv[2], "w")
for spec in sys.argv[3:]:
    label, d = spec.split("=", 1)
    files, links, unreadable = [], [], []
    for dp, dn, fn in os.walk(d, onerror=lambda e: unreadable.append(repr(e))):
        if dp == d and ".git" in dn:
            dn.remove(".git")
        for f in fn:
            p = os.path.join(dp, f)
            rel = os.path.relpath(p, d)
            if rel == ".git":
                continue
            if os.path.islink(p):
                links.append(rel)
            elif os.path.isfile(p):
                files.append(rel)
    r = subprocess.run(["git", "-c", f"core.excludesFile={EXCL}", f"--git-dir={GITDIR}", f"--work-tree={d}",
                        "check-ignore", "--no-index", "--stdin", "-z"],
                       input=("\0".join(files) + "\0").encode(), capture_output=True, env=ENV)
    if r.returncode not in (0, 1):
        raise SystemExit(f"check-ignore failed in {d}: {r.stderr.decode()[:300]}")
    ignored = set(x for x in r.stdout.decode().split("\0") if x)
    kept = [f for f in files if f not in ignored]
    for f in kept:
        out.write(f"{label}\t{f}\t{os.path.join(d, f)}\n")
    counts.write(f"{label}\t{d}\tfiles={len(files)}\tignored={len(ignored)}\tchecked={len(kept)}\tsymlinks={len(links)}\tunreadable={len(unreadable)}\t{';'.join(unreadable)[:300]}\n")
    print(label, len(files), "files,", len(ignored), "ignored,", len(kept), "to check,", len(links), "symlinks,", len(unreadable), "unreadable")
