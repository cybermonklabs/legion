"""res.py <tree> <ours> <theirs> <map> <name> [branch]: a join commit from a conflicted tree with resolved files"""
import os, subprocess, sys
D = "/tmp/cmdr2.q7Ot/"
env = dict(os.environ, GIT_INDEX_FILE=f"{D}idx.{os.getpid()}")
def git(*a, text=None):
    r = subprocess.run(["git", "-C", D + "r.git", *a], capture_output=True, text=True, input=text, env=env)
    if r.returncode: sys.exit(f"{a[:3]} {r.stderr[:600]}")
    return r.stdout
tree, ours, theirs, listed, name = sys.argv[1:6]
git("read-tree", tree)
rows = []
for line in open(listed).read().splitlines():
    path, local = line.split(" ")
    assert "<<<<<<<" not in open(local).read(), path
    rows.append(f"100644 {git('hash-object', '-w', local).strip()}\t{path}")
git("update-index", "--add", "--index-info", text="\n".join(rows) + "\n")
new = git("write-tree", "--missing-ok").strip()
os.remove(env["GIT_INDEX_FILE"])
c = git("commit-tree", new, "-p", ours, "-p", theirs, "-m", f"Merge {name}\n\nOmp-Session: 01a2c9fb-b466-73d9-a41e-8035ff8c9369\nLegion-Role: implementer").strip()
print(c)
if len(sys.argv) > 6:
    git("push", "-q", "-f", "origin", f"{c}:refs/heads/{sys.argv[6]}"); print("pushed")
