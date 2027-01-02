"""joinsolve.py <base> <ours> <theirs> <solver> <name> [branch]: a join commit, its conflicts solved by the solver's SOLVE"""
import os, runpy, subprocess, sys
D = "/tmp/cmdr2.q7Ot/"
env = dict(os.environ)
def git(*a, text=None, ok=(0,)):
    r = subprocess.run(["git", "-C", D + "r.git", *a], capture_output=True, text=True, input=text, env=env)
    if r.returncode not in ok: sys.exit(f"{a[:3]} {r.stderr[:600]}")
    return r.stdout
base, ours, theirs, solver, name = sys.argv[1:6]
out = git("merge-tree", "--write-tree", f"--merge-base={base}", ours, theirs, ok=(0, 1))
tree = out.split("\n")[0]
SOLVE = runpy.run_path(solver)["SOLVE"] if solver != "-" else {}
conflicts = [l.split(" in ", 1)[1] if " in " in l else l for l in out.split("\n") if l.startswith("CONFLICT")]
left = [p for p in conflicts if p not in SOLVE]
if left: sys.exit("left:\n" + "\n".join(left) + "\n" + tree)
env["GIT_INDEX_FILE"] = f"{D}idx.{os.getpid()}"
git("read-tree", tree)
rows = []
for p in conflicts:
    blob = git("hash-object", "-w", "--stdin", text=SOLVE[p](git("show", f"{tree}:{p}"), None)).strip()
    rows.append(f"100644 {blob}\t{p}")
if rows: git("update-index", "--add", "--index-info", text="\n".join(rows) + "\n")
new = git("write-tree", "--missing-ok").strip()
os.remove(env["GIT_INDEX_FILE"])
c = git("commit-tree", new, "-p", ours, "-p", theirs, "-m", f"Merge {name}\n\nOmp-Session: 01a2c9fb-b466-73d9-a41e-8035ff8c9369\nLegion-Role: implementer").strip()
if len(sys.argv) > 6: git("push", "-q", "-f", "origin", f"{c}:refs/heads/{sys.argv[6]}")
print(c, flush=True); print("solved", len(conflicts), file=sys.stderr)
