"""Record the full content state of nested git checkouts, without writing to them.

Usage: nested_state.py SCRATCH OUT_JSONL CHECKOUT ...

For each checkout it records:
  head, root commits, commits (sha, author email, subject), remotes;
  head_entries:  `git ls-tree -r HEAD` as [mode, blob, path];
  index_entries: `git ls-files -s` as [mode, blob, path];
  work_tree / work_entries: the work tree as `git add -A` would stage it
    (tracked edits and untracked files that are not ignored; ignored files are
    left out), built in a private copy of the index with a private object
    directory, so the checkout's own .git is not written;
  status: `git status --porcelain --ignored=no` lines.
Objects of work_entries that the checkout lacks are in SCRATCH/objects-<n>.
"""
import json
import os
import shutil
import subprocess
import sys

scratch, out_path = sys.argv[1], sys.argv[2]
BASE = dict(os.environ, GIT_OPTIONAL_LOCKS="0", GIT_NO_LAZY_FETCH="1")
for k in ("GIT_INDEX_FILE", "GIT_DIR", "GIT_WORK_TREE", "GIT_OBJECT_DIRECTORY", "GIT_ALTERNATE_OBJECT_DIRECTORIES"):
    BASE.pop(k, None)


def git(d, args, env=BASE, input=None):
    r = subprocess.run(["git", "-C", d, *args], capture_output=True, env=env, input=input, timeout=3600)
    return r.returncode, r.stdout.decode(errors="replace"), r.stderr.decode(errors="replace")


def entries(text, kind):
    out = []
    for ent in text.split("\0"):
        if not ent:
            continue
        meta, path = ent.split("\t", 1)
        f = meta.split()
        if kind == "tree":
            mode, typ, oid = f
            if typ != "blob":
                continue
        else:
            mode, oid, stage = f
        out.append([mode, oid, path])
    return out


with open(out_path, "a") as out:
    for n, d in enumerate(sys.argv[3:]):
        rec = {"path": d}
        if not os.path.exists(d):
            rec["error"] = "gone"
            out.write(json.dumps(rec) + "\n")
            continue
        rc, gd, err = git(d, ["rev-parse", "--absolute-git-dir"])
        if rc:
            rec["error"] = "no git: " + err.strip()[:200]
            out.write(json.dumps(rec) + "\n")
            continue
        gd = gd.strip()
        rec["git_dir"] = gd
        rc, head, _ = git(d, ["rev-parse", "--verify", "-q", "HEAD"])
        rec["head"] = head.strip() if rc == 0 else None
        rec["remotes"] = git(d, ["remote", "-v"])[1].splitlines()
        if rec["head"]:
            rec["roots"] = git(d, ["rev-list", "--max-parents=0", "HEAD"])[1].split()
            log = git(d, ["log", "--format=%H%x09%ae%x09%s", "HEAD"])[1].splitlines()
            rec["commits"] = [l.split("\t", 2) for l in log]
            rec["head_entries"] = entries(git(d, ["ls-tree", "-r", "-z", "HEAD"])[1], "tree")
        rec["index_entries"] = entries(git(d, ["ls-files", "-s", "-z"])[1], "index")
        rec["status"] = git(d, ["status", "--porcelain", "--ignored=no"])[1].splitlines()
        priv_idx = os.path.join(scratch, f"index-{n}")
        priv_obj = os.path.join(scratch, f"objects-{n}")
        os.makedirs(priv_obj, exist_ok=True)
        if os.path.exists(os.path.join(gd, "index")):
            shutil.copyfile(os.path.join(gd, "index"), priv_idx)
        elif os.path.exists(priv_idx):
            os.unlink(priv_idx)
        env = dict(BASE, GIT_INDEX_FILE=priv_idx, GIT_OBJECT_DIRECTORY=priv_obj,
                   GIT_ALTERNATE_OBJECT_DIRECTORIES=os.path.join(gd, "objects"))
        rc, _, err = git(d, ["add", "-A"], env=env)
        if rc:
            rec["work_error"] = err.strip()[:300]
        else:
            rc, wt, err = git(d, ["write-tree"], env=env)
            rec["work_tree"] = wt.strip() if rc == 0 else None
            if rc == 0:
                rec["work_entries"] = entries(git(d, ["ls-tree", "-r", "-z", rec["work_tree"]], env=env)[1], "tree")
            else:
                rec["work_error"] = err.strip()[:300]
        rec["objects_dir"] = priv_obj
        out.write(json.dumps(rec) + "\n")
        out.flush()
        print(d, rec.get("head", "")[:8] if rec.get("head") else "-", len(rec.get("head_entries", [])),
              len(rec["index_entries"]), len(rec.get("work_entries", [])), rec.get("work_error", ""))
