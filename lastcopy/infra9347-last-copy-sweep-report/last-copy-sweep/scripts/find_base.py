"""Find the origin commit nearest to an orphan tree, and write blobcheck rows.

Usage: find_base.py SCRATCH LABEL IN_TSV MAIN_SHA SINCE OUT_ROWS OUT_JSON [EXTRA_COMMIT ...]

IN_TSV rows: label <TAB> repo path <TAB> disk path or "blob:<oid>" (rows of other
labels are skipped). When rows are read from disk, it also lists the symlinks
under that tree that git would not ignore (their blob is the link text).

It builds a git tree T of those files in a private object dir (SCRATCH/objects,
with the legion clone as an alternate) and a private index, so nothing is
written to the shared clone. Then it counts, for each candidate commit C, the
paths of T that are new or differ in C (`git diff-tree --diff-filter=AMT C T`).
Candidates: every 16th commit of the first-parent history of MAIN_SHA since SINCE,
then every commit within 16 of the three best, and each EXTRA_COMMIT; all are
scored by one `git diff-tree --stdin` process per round. The best C becomes
blobcheck's MAIN_REV, so blobcheck walks history only for the paths that differ from C.

The choice of C decides no verdict: blobcheck reports a file as MAIN only when
it equals C at that path, and every candidate is on origin. A poor C only makes
the history walk larger.

OUT_ROWS: one "label <TAB> path <TAB> blob:<oid>" row per file and symlink.
"""
import json
import os
import stat
import subprocess
import sys

REPO = "/work/src/legion"
GITDIR = REPO + "/.git"
EXCL = "/work/infra9347/last-copy-sweep/out/main.gitignore"

scratch, label, in_tsv, main_sha, since, out_rows, out_json = sys.argv[1:8]
extras = sys.argv[8:]
objdir = os.path.join(scratch, "objects")
os.makedirs(objdir, exist_ok=True)
index = os.path.join(scratch, f"index-{label}")
if os.path.exists(index):
    os.unlink(index)
BASE_ENV = dict(os.environ, GIT_OPTIONAL_LOCKS="0", GIT_NO_LAZY_FETCH="1")
for k in ("GIT_INDEX_FILE", "GIT_DIR", "GIT_WORK_TREE", "GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES"):
    BASE_ENV.pop(k, None)
PRIV = dict(BASE_ENV, GIT_DIR=GITDIR, GIT_INDEX_FILE=index, GIT_OBJECT_DIRECTORY=objdir,
            GIT_ALTERNATE_OBJECT_DIRECTORIES=os.path.join(GITDIR, "objects"))


def git(args, env=PRIV, input=None):
    r = subprocess.run(["git", *args], input=input, capture_output=True, env=env, timeout=7200)
    if r.returncode != 0:
        raise RuntimeError(f"git {args[:3]}: exit {r.returncode}: {r.stderr.decode(errors='replace')[:300]}")
    return r.stdout.decode(errors="replace")


rows = [l.rstrip("\n").split("\t") for l in open(in_tsv) if l.startswith(label + "\t")]
if not rows:
    raise SystemExit(f"no rows for {label}")
entries = []  # (mode, blob, path)
disk = [r for r in rows if not r[2].startswith("blob:")]
for r in rows:
    if r[2].startswith("blob:"):
        entries.append((r[3] if len(r) > 3 else "100644", r[2][5:], r[1]))
root = None
n_links = 0
if disk:
    first = disk[0]
    assert first[2].endswith("/" + first[1]), first
    root = first[2][: len(first[2]) - len(first[1]) - 1]
    for k in range(0, len(disk), 2000):
        chunk = disk[k:k + 2000]
        hashed = git(["hash-object", "--no-filters", "--stdin-paths"], env=BASE_ENV,
                     input=("\n".join(r[2] for r in chunk) + "\n").encode()).split()
        assert len(hashed) == len(chunk), (len(hashed), len(chunk))
        for r, h in zip(chunk, hashed):
            st = os.lstat(r[2])
            entries.append(("100755" if st.st_mode & stat.S_IXUSR else "100644", h, r[1]))
    # symlinks: os.walk lists a link to a dir under dirnames, a link to a file under filenames
    links = []
    for dp, dn, fn in os.walk(root):
        if dp == root and ".git" in dn:
            dn.remove(".git")
        for f in list(dn) + fn:
            p = os.path.join(dp, f)
            if os.path.islink(p):
                links.append(os.path.relpath(p, root))
    if links:
        ig = subprocess.run(["git", "-c", f"core.excludesFile={EXCL}", f"--git-dir={GITDIR}", f"--work-tree={root}",
                             "check-ignore", "--no-index", "--stdin", "-z"],
                            input=("\0".join(links) + "\0").encode(), capture_output=True, env=BASE_ENV)
        if ig.returncode not in (0, 1):
            raise SystemExit(f"check-ignore failed: {ig.stderr.decode()[:300]}")
        ignored = set(x for x in ig.stdout.decode().split("\0") if x)
        for rel in links:
            if rel in ignored:
                continue
            target = os.readlink(os.path.join(root, rel)).encode()
            h = git(["hash-object", "--stdin"], env=BASE_ENV, input=target).strip()
            entries.append(("120000", h, rel))
            n_links += 1

info = "".join(f"{m} {b}\t{p}\0" for m, b, p in entries).encode()
git(["update-index", "--add", "-z", "--index-info"], input=info)
tree = git(["write-tree", "--missing-ok"]).strip()


def ndiff_many(commits):
    """commit -> number of paths of T that are new or differ in that commit, from one
    `git diff-tree --stdin` process (it echoes each "<tree> <tree>" input line before
    that pair's paths)."""
    trees = {}
    for line in git(["log", "--no-walk=unsorted", "--format=%H %T", *commits]).splitlines():
        c, t = line.split()
        trees[c] = t
    pairs = [(c, trees[c]) for c in commits]
    out = git(["diff-tree", "--stdin", "-r", "--no-renames", "--diff-filter=AMT", "--name-only"],
              input="".join(f"{t} {tree}\n" for _, t in pairs).encode())
    counts, cur = [], None
    for line in out.splitlines():
        parts = line.split(" ")
        if len(parts) == 2 and parts[1] == tree and len(parts[0]) == 40:
            counts.append(0)
        elif line:
            counts[-1] += 1
    assert len(counts) == len(pairs), (len(counts), len(pairs))
    return {c: n for (c, _), n in zip(pairs, counts)}


fp = git(["rev-list", "--first-parent", f"--since={since}", main_sha]).split()
STEP = 16
coarse = sorted(set(range(0, len(fp), STEP)) | {len(fp) - 1})
scores = ndiff_many([fp[i] for i in coarse] + [c for c in extras if c not in fp])
best3 = sorted(coarse, key=lambda i: scores[fp[i]])[:3]
fine = sorted(set(j for i in best3 for j in range(max(0, i - STEP), min(len(fp), i + STEP + 1))) - set(coarse))
if fine:
    scores.update(ndiff_many([fp[j] for j in fine]))
cands = sorted((scores[c], -i, c, f"main first-parent #{i}") for i, c in enumerate(fp) if c in scores)[:1]
cands = [(n, c, why) for n, _, c, why in cands]
for c in extras:
    cands.append((scores[c], c, "extra"))
cands.sort()
n, base, why = cands[0]
with open(out_rows, "w") as o:
    for m, b, p in entries:
        o.write(f"{label}\t{p}\tblob:{b}\n")
res = dict(label=label, root=root, tree=tree, files=len(entries), symlinks=n_links, base=base, base_why=why,
           base_diff=n, first_parent_scanned=len(scores), first_parent_len=len(fp), candidates=[list(c) for c in cands])
json.dump(res, open(out_json, "w"), indent=1)
print(json.dumps({k: res[k] for k in ("label", "tree", "files", "symlinks", "base", "base_why", "base_diff",
                                     "first_parent_scanned", "first_parent_len")}))
