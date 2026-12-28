"""Push local-only commits to new scratch branches, one at a time.

Usage: push_commits.py WORKSPACE IN_TSV OUT_TSV
IN_TSV rows: sha <TAB> slug <TAB> source (where the commit was found)
For each row: push sha to refs/heads/scratch/infra-9347-lastcopy-<slug> with a
create-only lease, then read the remote ref back with ls-remote. Records
pushed sha and remote sha, or the error.
"""
import subprocess
import sys

ws, inp, outp = sys.argv[1:4]
out = open(outp, "a")
for line in open(inp):
    if not line.strip():
        continue
    sha, slug, src = line.rstrip("\n").split("\t")
    ref = f"refs/heads/scratch/infra-9347-lastcopy-{slug}"
    r = subprocess.run(["git", "-C", ws, "push", "-q", f"--force-with-lease={ref}:", "origin", f"{sha}:{ref}"],
                       capture_output=True, text=True, timeout=900)
    ls = subprocess.run(["git", "-C", ws, "ls-remote", "origin", ref], capture_output=True, text=True, timeout=300)
    remote = ls.stdout.split()[0] if ls.stdout.strip() else ""
    status = "PUSHED" if remote == sha else f"FAILED exit {r.returncode}: {r.stderr.strip()[-300:]}"
    out.write("\t".join([sha, ref, remote, status, src]) + "\n")
    out.flush()
    print(status[:80], ref, sha[:12])
