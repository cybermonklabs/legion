"""Make a commit on BASE that adds the files of SRC_DIR, without touching any checkout.

Usage: build_commit.py WORKSPACE BASE SRC_DIR PREFIX MESSAGE_FILE

Every regular file under SRC_DIR goes into the tree at PREFIX/<relative path>
(PREFIX "" puts it at its relative path, replacing that path of BASE). The
executable bit is kept. It uses a private index file and git plumbing
(read-tree, hash-object -w, update-index, write-tree, commit-tree) run in
WORKSPACE, so neither the workspace's index nor its HEAD changes; the new
objects go to the workspace's object store. Prints the commit sha, then
`git show --stat` of it.
"""
import os
import stat
import subprocess
import sys
import tempfile

ws, base, src, prefix, msg_file = sys.argv[1:6]
env = dict(os.environ, GIT_OPTIONAL_LOCKS="0")
for k in ("GIT_DIR", "GIT_WORK_TREE", "GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES"):
    env.pop(k, None)
fd, idx = tempfile.mkstemp(prefix="salvage-index.", dir=os.path.dirname(os.path.abspath(msg_file)))
os.close(fd)
os.unlink(idx)
env["GIT_INDEX_FILE"] = idx


def git(*args, input=None):
    r = subprocess.run(["git", "-C", ws, *args], input=input, capture_output=True, env=env, timeout=3600)
    if r.returncode:
        raise SystemExit(f"git {args[:2]} exit {r.returncode}: {r.stderr.decode(errors='replace')[:500]}")
    return r.stdout.decode(errors="replace")


files = []
for dp, dn, fn in os.walk(src):
    dn.sort()
    for f in sorted(fn):
        p = os.path.join(dp, f)
        st = os.lstat(p)
        if not stat.S_ISREG(st.st_mode):
            raise SystemExit(f"not a regular file: {p}")
        rel = os.path.relpath(p, src)
        files.append((p, f"{prefix}/{rel}" if prefix else rel, "100755" if st.st_mode & stat.S_IXUSR else "100644"))
if not files:
    raise SystemExit(f"no files under {src}")
git("read-tree", base)
oids = git("hash-object", "-w", "--no-filters", "--stdin-paths",
           input=("\n".join(p for p, _, _ in files) + "\n").encode()).split()
assert len(oids) == len(files)
git("update-index", "--add", "-z", "--index-info",
    input="".join(f"{m} {o}\t{path}\0" for (_, path, m), o in zip(files, oids)).encode())
tree = git("write-tree").strip()
commit = git("commit-tree", tree, "-p", base, "-F", msg_file).strip()
os.unlink(idx)
print(commit)
print(git("show", "--stat", "--format=%H %s", commit))
