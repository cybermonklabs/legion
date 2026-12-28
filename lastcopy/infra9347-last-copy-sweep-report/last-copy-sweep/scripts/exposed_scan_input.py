"""Write the content that pushed commits newly exposed, for a scan.

Usage: exposed_scan_input.py NEG OUT_DIR TIP [TIP ...]
NEG is either REV:<sha> (exclude everything reachable from that one commit,
e.g. origin/main; gives a superset of the newly exposed commits) or a file of
shas (one per line; the given TIPs are removed from it).

For each commit reachable from the TIPs and not from NEG:
  commits/<sha>.txt   the raw commit object (author, committer, message)
  files/<sha12>/<path> each blob the commit introduces:
      - non-merge: added or changed against its parent (root: every file);
      - merge: changed against EVERY parent (`diff-tree -c`), so a blob that a
        parent brought in is not repeated here (that parent is on main, or is
        itself in the commit set and dumped there).
A blob already written for an earlier commit is not written again; INDEX.tsv
lists every (commit, path, blob, saved-as) so a scan hit maps back to all
commits that hold it. One `git cat-file --batch` process reads all blobs.
Reads local objects only (GIT_NO_LAZY_FETCH=1); a blob that is not local is
listed as MISSING in INDEX.tsv and counted, never skipped silently.
"""
import os
import subprocess
import sys

REPO = "/work/src/legion"
ENV = dict(os.environ, GIT_OPTIONAL_LOCKS="0", GIT_NO_LAZY_FETCH="1")
EMPTY_TREE = "4b825dc642cb6eb9a060e54bf8d69288fbee4904"


def git(args, input=None):
    r = subprocess.run(["git", "-C", REPO, *args], input=input, capture_output=True, env=ENV)
    if r.returncode != 0:
        raise RuntimeError(f"git {args[:3]} exit {r.returncode}: {r.stderr.decode(errors='replace')[:300]}")
    return r.stdout


neg, out, tips = sys.argv[1], sys.argv[2], sys.argv[3:]
if neg.startswith("REV:"):
    others = {neg[4:]}
else:
    others = {l.split()[0] for l in open(neg) if l.strip()} - set(tips)
stdin = "\n".join(tips) + "\n--not\n" + "\n".join(sorted(others)) + "\n"
commits = git(["rev-list", "--stdin", "--parents"], input=stdin.encode()).decode().splitlines()
print("tips", len(tips), "negative revs", len(others), "commits", len(commits), flush=True)
os.makedirs(os.path.join(out, "commits"), exist_ok=True)

wanted = []  # (commit, path, blob)
nmerge = 0
for line in commits:
    c, *parents = line.split()
    open(os.path.join(out, "commits", c + ".txt"), "wb").write(git(["cat-file", "commit", c]))
    if len(parents) > 1:
        nmerge += 1
        raw = git(["diff-tree", "-r", "-z", "-c", "--no-abbrev", c]).split(b"\0")
        # -c raw with -z: first field is the commit id, then pairs "::m1 m2 mR s1 s2 sR ST", path
        items = raw[1:]
        for i in range(0, len(items) - 1, 2):
            meta = items[i].decode()
            path = items[i + 1].decode(errors="surrogateescape")
            f = meta.lstrip(":").split()
            n = len(parents)
            mode_r, sha_r = f[n], f[2 * n + 1]
            if mode_r in ("000000", "160000") or sha_r == "0" * 40:
                continue
            wanted.append((c, path, sha_r))
    else:
        base = parents[0] if parents else EMPTY_TREE
        raw = git(["diff-tree", "-r", "-z", "--no-renames", "--diff-filter=AMT", "--no-abbrev", base, c]).split(b"\0")
        for i in range(0, len(raw) - 1, 2):
            f = raw[i].decode().split()
            path = raw[i + 1].decode(errors="surrogateescape")
            if f[1] == "160000":
                continue
            wanted.append((c, path, f[3]))
print("merges", nmerge, "introduced (commit, path, blob)", len(wanted), flush=True)

saved = {}
missing = 0
cat = subprocess.Popen(["git", "-C", REPO, "cat-file", "--batch"], stdin=subprocess.PIPE,
                       stdout=subprocess.PIPE, env=ENV)
with open(os.path.join(out, "INDEX.tsv"), "w") as idx:
    idx.write("commit\tpath\tblob\tsaved_as\n")
    for c, path, blob in wanted:
        if blob in saved:
            idx.write(f"{c}\t{path}\t{blob}\t{saved[blob]}\n")
            continue
        cat.stdin.write((blob + "\n").encode())
        cat.stdin.flush()
        header = cat.stdout.readline().decode().split()
        if len(header) < 3 or header[1] != "blob":
            missing += 1
            idx.write(f"{c}\t{path}\t{blob}\tMISSING {' '.join(header)}\n")
            continue
        size = int(header[2])
        data = cat.stdout.read(size)
        cat.stdout.read(1)
        rel = os.path.join("files", c[:12], path)
        p = os.path.join(out, rel)
        os.makedirs(os.path.dirname(p), exist_ok=True)
        with open(p, "wb") as fh:
            fh.write(data)
        saved[blob] = rel
        idx.write(f"{c}\t{path}\t{blob}\t{rel}\n")
cat.stdin.close()
cat.wait()
print("unique blobs written", len(saved), "missing", missing, flush=True)
