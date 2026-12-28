"""blobcheck rows for the uncommitted content of legion checkouts.

Usage: legion_dirty_input.py CHECKOUTS_JSONL OUT_TSV [SKIP_PATH ...]
For each legion checkout that git can open, rows for every working file that is
tracked and modified/added, or untracked and not ignored (`git status
--porcelain=v1 -z --untracked-files=all`, no --ignored). Deleted paths carry no
content and are skipped. Label: checkout path|xy.
"""
import json
import os
import subprocess
import sys

ENV = dict(os.environ, GIT_OPTIONAL_LOCKS="0", GIT_NO_LAZY_FETCH="1")
skip = set(sys.argv[3:])
out = open(sys.argv[2], "w")
n = 0
for line in open(sys.argv[1]):
    r = json.loads(line)
    if not r.get("git_ok") or not r.get("is_legion") or r["path"] in skip:
        continue
    d = r["path"]
    st = subprocess.run(["git", "-C", d, "status", "--porcelain=v1", "-z", "--untracked-files=all"],
                        capture_output=True, env=ENV)
    if st.returncode != 0:
        print("STATUS FAILED", d, st.stderr.decode()[:200])
        continue
    ents = st.stdout.decode(errors="replace").split("\0")
    i = 0
    k = 0
    while i < len(ents):
        e = ents[i]
        i += 1
        if not e:
            continue
        xy, path = e[:2], e[3:]
        if xy[0] in "RC":
            i += 1
        if "D" in xy and xy not in ("AD",):
            continue
        p = os.path.join(d, path)
        if os.path.isfile(p) and not os.path.islink(p):
            out.write(f"{d}|{xy}\t{path}\t{p}\n")
            n += 1
            k += 1
    print(d, k)
print(f"{n} rows")
