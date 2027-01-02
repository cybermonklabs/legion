"""pick.py <new base> <commit> <its parent> <solver> <message file> [branch]: the commit's change on the new base, as one commit"""
import os, runpy, subprocess, sys
D = "/tmp/cmdr2.q7Ot/"
env = dict(os.environ)
def git(*a, text=None, ok=(0,)):
    r = subprocess.run(["git", "-C", D + "r.git", *a], capture_output=True, text=True, input=text, env=env)
    if r.returncode not in ok: sys.exit(f"{a[:3]} {r.stderr[:600]}")
    return r.stdout
base, commit, parent, solver, message = sys.argv[1:6]
out = git("merge-tree", "--write-tree", f"--merge-base={parent}", base, commit, ok=(0, 1))
tree = out.split("\n")[0]
M = runpy.run_path(solver) if solver != "-" else {}
SOLVE, AFTER = M.get("SOLVE", {}), M.get("AFTER", {})
conflicts = [l.split(" in ", 1)[1] for l in out.split("\n") if l.startswith("CONFLICT")]
left = [p for p in conflicts if p not in SOLVE]
if left: sys.exit("left:\n" + "\n".join(left) + "\n" + tree)
env["GIT_INDEX_FILE"] = f"{D}idx.{os.getpid()}"
git("read-tree", tree)
rows, texts = [], {}
for p in conflicts: texts[p] = SOLVE[p](git("show", f"{tree}:{p}"), None)
for p, f in AFTER.items(): texts[p] = f(texts[p] if p in texts else git("show", f"{tree}:{p}"))
for p, t in texts.items():
    if any(l.startswith(("<<<<<<< ", ">>>>>>> ")) for l in t.split("\n")): sys.exit("marker left in " + p)
    rows.append(f"100644 {git('hash-object', '-w', '--stdin', text=t).strip()}\t{p}")
if rows: git("update-index", "--add", "--index-info", text="\n".join(rows) + "\n")
new = git("write-tree", "--missing-ok").strip()
os.remove(env["GIT_INDEX_FILE"])
c = git("commit-tree", new, "-p", base, "-F", message).strip()
print(c, "solved", len(conflicts))
if len(sys.argv) > 6:
    git("push", "-q", "-f", "origin", f"{c}:refs/heads/{sys.argv[6]}"); print("pushed", sys.argv[6])
