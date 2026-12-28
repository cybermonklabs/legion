"""List the files of a scratch dir that sit outside nested git checkouts.

Usage: authored_census.py MAIN_BLOBS_FILE OUT_JSONL DIR ...

For each DIR it walks every subdirectory and prunes, with the reason recorded:
  - a nested git checkout (a dir holding `.git` as a file or a dir),
  - a Bazel output base (holds `execroot` or `install` + `external`),
  - a PostgreSQL data dir (holds `PG_VERSION`),
  - `node_modules`, `__pycache__`, and Go build caches (holds `trim.txt` or `testexpire.txt`).
Every other regular file gets one row: dir, relpath, size, kind, blob, in_main.
kind: "text" (at most 1 MiB and no NUL byte), "large" (over 1 MiB) or "binary".
in_main: the blob is somewhere in origin/main's tree (MAIN_BLOBS_FILE lists those blobs),
so the file is a copy of repository content. Symlinks get kind "symlink".
Unreadable dirs and files are recorded as kind "UNKNOWN" with the error.
"""
import json
import os
import subprocess
import sys

main_blobs = set(x.strip() for x in open(sys.argv[1]) if x.strip())
out = open(sys.argv[2], "a")
ENV = dict(os.environ, GIT_OPTIONAL_LOCKS="0", GIT_NO_LAZY_FETCH="1")


def emit(**kw):
    out.write(json.dumps(kw) + "\n")


for root in sys.argv[3:]:
    texts = []
    errors = []
    for dp, dn, fn in os.walk(root, onerror=lambda e: errors.append(e)):
        names = set(dn) | set(fn)
        rel_dp = os.path.relpath(dp, root)
        why = None
        if dp != root and ".git" in names:
            why = "nested checkout"
        elif "execroot" in names or ("install" in names and "external" in names):
            why = "bazel output base"
        elif "PG_VERSION" in names:
            why = "postgres data dir"
        elif os.path.basename(dp) in ("node_modules", "__pycache__"):
            why = os.path.basename(dp)
        elif "trim.txt" in names or "testexpire.txt" in names:
            why = "go build cache"
        if why:
            emit(dir=root, rel=rel_dp, kind="pruned", why=why)
            dn[:] = []
            continue
        if dp == root and ".git" in dn:
            dn.remove(".git")
        for f in fn + [d for d in dn if os.path.islink(os.path.join(dp, d))]:
            p = os.path.join(dp, f)
            rel = os.path.normpath(os.path.join(rel_dp, f))
            try:
                if os.path.islink(p):
                    emit(dir=root, rel=rel, kind="symlink", target=os.readlink(p))
                    continue
                if not os.path.isfile(p):
                    emit(dir=root, rel=rel, kind="special")
                    continue
                size = os.path.getsize(p)
                if size > 1 << 20:
                    emit(dir=root, rel=rel, kind="large", size=size)
                    continue
                with open(p, "rb") as fh:
                    data = fh.read()
                if b"\0" in data:
                    emit(dir=root, rel=rel, kind="binary", size=size)
                    continue
                texts.append((rel, size, p))
            except OSError as e:
                emit(dir=root, rel=rel, kind="UNKNOWN", error=str(e))
    for e in errors:
        emit(dir=root, rel=str(getattr(e, "filename", "")), kind="UNKNOWN", error=str(e))
    for k in range(0, len(texts), 2000):
        chunk = texts[k:k + 2000]
        h = subprocess.run(["git", "hash-object", "--no-filters", "--stdin-paths"],
                           input=("\n".join(p for _, _, p in chunk) + "\n").encode(), capture_output=True, env=ENV)
        oids = h.stdout.decode().split()
        assert len(oids) == len(chunk), (root, len(oids), len(chunk), h.stderr[:200])
        for (rel, size, p), oid in zip(chunk, oids):
            emit(dir=root, rel=rel, kind="text", size=size, blob=oid, in_main=oid in main_blobs)
    out.flush()
    print(root, len(texts), "text files", len(errors), "errors")
