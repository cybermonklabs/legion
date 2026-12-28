"""Collect the content of git checkouts that are not clones of cybermonklabs/legion.

Usage: nonlegion_input.py CHECKOUTS_JSONL OUT_TSV
For each checkout record with git_ok and not is_legion, list (path, blob) from:
  - the HEAD tree (git ls-tree -r HEAD), source "head"
  - the index (git ls-files -s), source "index"
  - working files that are tracked-and-modified or untracked-not-ignored
    (hash-object), source "work"
Rows: label (checkout path|source), repo path, "blob:<oid>".
blobcheck.py reads "blob:<oid>" rows without hashing a file.
"""
import json
import os
import subprocess
import sys

ENV = dict(os.environ, GIT_OPTIONAL_LOCKS="0", GIT_NO_LAZY_FETCH="1")


def git(d, *a, input=None):
    return subprocess.run(["git", "-C", d, *a], capture_output=True, env=ENV, input=input)


out = open(sys.argv[2], "w")
n = 0
for line in open(sys.argv[1]):
    r = json.loads(line)
    if not r.get("git_ok") or r.get("is_legion"):
        continue
    d = r["path"]
    seen = set()

    def emit(src, path, oid):
        global n
        if (path, oid) in seen:
            return
        seen.add((path, oid))
        out.write(f"{d}|{src}\t{path}\tblob:{oid}\n")
        n += 1

    if r.get("head"):
        t = git(d, "ls-tree", "-r", "-z", r["head"])
        for ent in t.stdout.decode(errors="replace").split("\0"):
            if ent:
                meta, path = ent.split("\t", 1)
                mode, typ, oid = meta.split()
                if typ == "blob":
                    emit("head", path, oid)
    s = git(d, "ls-files", "-s", "-z")
    for ent in s.stdout.decode(errors="replace").split("\0"):
        if ent:
            meta, path = ent.split("\t", 1)
            mode, oid, stage = meta.split()
            emit("index", path, oid)
    m = git(d, "ls-files", "-z", "--modified", "--others", "--exclude-standard")
    files = [f for f in m.stdout.decode(errors="replace").split("\0") if f and os.path.isfile(os.path.join(d, f))]
    if files:
        h = subprocess.run(["git", "hash-object", "--no-filters", "--stdin-paths"],
                           input=("\n".join(os.path.join(d, f) for f in files) + "\n").encode(),
                           capture_output=True, env=ENV)
        for f, oid in zip(files, h.stdout.decode().split()):
            emit("work", f, oid)
print(f"{n} rows")
