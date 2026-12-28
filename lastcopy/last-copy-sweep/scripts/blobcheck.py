"""Is each (repo path, content) already on origin?

Usage: blobcheck.py LIVE_TIPS_FILE IN_TSV OUT_TSV [MAIN_REV]
IN_TSV rows: label <TAB> repo-relative path <TAB> file path on disk
For each row it hashes the file (`git hash-object --no-filters`) and looks for
that blob at the same path:
  1. at MAIN_REV (default origin/main), read with `git ls-tree` (trees only),
  2. in the history of every live origin branch: one `git log --raw` limited to
     the paths, with merges diffed against their first parent, so every blob
     that any live branch tip holds at that path appears as some commit's new
     blob. This reads only commits and trees, never blob contents, so it works
     in the blob:none partial clone with GIT_NO_LAZY_FETCH=1.
Output rows: label, path, local blob, main blob (or ABSENT), verdict, where.
verdict: MAIN (same as main), ON_REMOTE (some live branch has had it),
NOT_ON_REMOTE.
"""
import os
import subprocess
import sys
from collections import defaultdict

REPO = "/work/src/legion"
ENV = dict(os.environ, GIT_OPTIONAL_LOCKS="0", GIT_NO_LAZY_FETCH="1")


def run(args, input=None):
    r = subprocess.run(["git", "-C", REPO, *args], input=input, capture_output=True, env=ENV, timeout=7200)
    if r.returncode != 0:
        raise RuntimeError(f"git {args[:3]}: exit {r.returncode}: {r.stderr.decode(errors='replace')[:300]}")
    return r.stdout.decode(errors="replace")


def main_blobs(rev, paths):
    """path -> blob at rev (ABSENT if no such path). Uses ls-tree, which reads trees only."""
    out = {p: "ABSENT" for p in paths}
    plist = sorted(paths)
    for i in range(0, len(plist), 500):
        chunk = plist[i:i + 500]
        res = run(["ls-tree", "-r", "-z", "--full-tree", rev, "--", *chunk])
        for ent in res.split("\0"):
            if not ent:
                continue
            meta, path = ent.split("\t", 1)
            mode, typ, oid = meta.split()
            if path in out and typ == "blob":
                out[path] = oid
    return out


def history_hits(tips, need):
    """(path, blob) -> 'history <commit>' for blobs that some live branch has had at that path,
    and the set of paths that any live branch has ever had."""
    found = {}
    known = set()
    plist = sorted(need)
    for i in range(0, len(plist), 400):
        chunk = plist[i:i + 400]
        log = run(["log", "--stdin", "--format=C %H", "--raw", "--no-abbrev", "--no-renames",
                   "--diff-merges=first-parent", "--", *chunk],
                  input="".join(t + "\n" for t in tips).encode())
        cur = None
        for line in log.splitlines():
            if line.startswith("C "):
                cur = line[2:]
            elif line.startswith(":"):
                meta, path = line.split("\t", 1)
                newb = meta.split()[3]
                known.add(path)
                if path in need and newb in need[path] and (path, newb) not in found:
                    found[(path, newb)] = f"history {cur}"
    return found, known


def main():
    tips = [x.strip() for x in open(sys.argv[1]) if x.strip()]
    rows = [l.rstrip("\n").split("\t") for l in open(sys.argv[2]) if l.strip()]
    main_rev = sys.argv[4] if len(sys.argv) > 4 else "origin/main"
    main_rev = run(["rev-parse", "--verify", main_rev + "^{commit}"]).strip()
    blobs = [None] * len(rows)
    to_hash = [i for i, r in enumerate(rows) if not r[2].startswith("blob:")]
    for i, r in enumerate(rows):
        if r[2].startswith("blob:"):
            blobs[i] = r[2][5:]
    for k in range(0, len(to_hash), 2000):
        idx = to_hash[k:k + 2000]
        hashed = run(["hash-object", "--no-filters", "--stdin-paths"],
                     input=("\n".join(rows[i][2] for i in idx) + "\n").encode()).split()
        assert len(hashed) == len(idx), (len(hashed), len(idx))
        for i, h in zip(idx, hashed):
            blobs[i] = h
    assert all(blobs), "unhashed rows"
    mb = main_blobs(main_rev, set(r[1] for r in rows))
    need = defaultdict(set)
    for (label, path, f), b in zip(rows, blobs):
        if mb[path] != b:
            need[path].add(b)
    found, known = history_hits(tips, need) if need else ({}, set())
    n_bad = 0
    with open(sys.argv[3], "w") as out:
        out.write(f"# main {main_rev}\n")
        for (label, path, f), b in zip(rows, blobs):
            if mb[path] == b:
                v, w = "MAIN", main_rev
            elif (path, b) in found:
                v, w = "ON_REMOTE", found[(path, b)]
            else:
                v, w = "NOT_ON_REMOTE", "path on origin" if (path in known or mb[path] != "ABSENT") else "path never on origin"
                n_bad += 1
            out.write("\t".join([label, path, b, mb[path], v, w]) + "\n")
    print(f"{len(rows)} files, {len(need)} paths differ from main {main_rev[:12]}, {n_bad} NOT_ON_REMOTE")


if __name__ == "__main__":
    main()
