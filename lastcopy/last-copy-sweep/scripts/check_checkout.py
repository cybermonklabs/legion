"""Check git checkouts for work that exists only locally.

Usage: check_checkout.py LIVE_TIPS_FILE OUT_JSONL DIR...

LIVE_TIPS_FILE: one commit id per line, the live origin branch tips (from
`git ls-remote origin refs/heads/*`) that exist in the canonical object store.

For each DIR (a directory that holds a `.git` path) it records:
- the kind of `.git` (file, dir, empty-dir, missing) and the admin dir it names
- whether git can open the checkout (exit code and stderr if not)
- HEAD, branch, remotes
- `git status --porcelain=v1 -z --ignored` split into tracked changes,
  untracked (??) and ignored (!!)
- stash entries
- for HEAD and each local branch tip: the number of commits not reachable
  from any live origin branch tip (0 = pushed). For a checkout of another
  repository (remote is not cybermonklabs/legion) it compares with that
  checkout's own remote-tracking refs and reports the remote URLs.
Every git call is read-only and runs with GIT_OPTIONAL_LOCKS=0, so `git status`
does not refresh the index.
"""
import json
import os
import subprocess
import sys

ENV = dict(os.environ, GIT_OPTIONAL_LOCKS="0", GIT_TERMINAL_PROMPT="0", GIT_NO_LAZY_FETCH="1")
LEGION_URLS = ("https://github.com/cybermonklabs/legion", "https://github.com/cybermonklabs/legion.git",
               "git@github.com:cybermonklabs/legion.git")


def git(d, *args, input=None, check=False):
    r = subprocess.run(["git", "-C", d, *args], capture_output=True, env=ENV, input=input, timeout=900)
    if check and r.returncode != 0:
        raise RuntimeError(f"git {' '.join(args)} in {d}: exit {r.returncode}: {r.stderr.decode(errors='replace')[:300]}")
    return r


def git_kind(d):
    p = os.path.join(d, ".git")
    if os.path.islink(p):
        return "symlink", os.readlink(p)
    if os.path.isfile(p):
        try:
            return "file", open(p).read().strip()
        except OSError as e:
            return "file-unreadable", repr(e)
    if os.path.isdir(p):
        try:
            return ("dir" if os.listdir(p) else "empty-dir"), ""
        except OSError as e:
            return "dir-unreadable", repr(e)
    return "missing", ""


def unpushed(d, commit, neg_input):
    """Commits reachable from `commit` but from no live tip. None if unknown."""
    r = git(d, "rev-list", "--count", commit, "--stdin", input=neg_input)
    if r.returncode != 0:
        return None, r.stderr.decode(errors="replace").strip()[:300]
    return int(r.stdout.decode().strip()), ""


def check(d, live_neg):
    rec = {"path": d}
    kind, detail = git_kind(d)
    rec["git_kind"], rec["git_detail"] = kind, detail
    if kind in ("file",) and detail.startswith("gitdir:"):
        admin = detail.split(":", 1)[1].strip()
        rec["admin_dir"] = admin
        rec["admin_exists"] = os.path.isdir(admin)
    r = git(d, "rev-parse", "--absolute-git-dir", "--git-common-dir", "--show-toplevel")
    if r.returncode != 0:
        rec["git_ok"] = False
        rec["git_error"] = r.stderr.decode(errors="replace").strip()[:400]
        return rec
    gd, common, top = r.stdout.decode().split("\n")[:3]
    rec["git_ok"] = True
    rec["git_dir"], rec["common_dir"], rec["toplevel"] = gd, os.path.normpath(os.path.join(d, common)), top
    if os.path.realpath(top) != os.path.realpath(d):
        rec["note"] = f"toplevel is {top}, not this dir"
    head = git(d, "rev-parse", "--verify", "-q", "HEAD")
    rec["head"] = head.stdout.decode().strip() if head.returncode == 0 else None
    br = git(d, "symbolic-ref", "-q", "--short", "HEAD")
    rec["branch"] = br.stdout.decode().strip() if br.returncode == 0 else None
    rem = git(d, "remote", "-v")
    remotes = sorted(set(rem.stdout.decode().split()))
    rec["remotes"] = rem.stdout.decode().strip().splitlines()
    is_legion = any(u in remotes for u in LEGION_URLS)
    rec["is_legion"] = is_legion

    st = git(d, "status", "--porcelain=v1", "-z", "--ignored", "--untracked-files=all")
    rec["status_exit"] = st.returncode
    if st.returncode != 0:
        rec["status_error"] = st.stderr.decode(errors="replace").strip()[:400]
    else:
        entries = st.stdout.decode(errors="replace").split("\0")
        tracked, untracked, ignored = [], [], []
        i = 0
        while i < len(entries):
            e = entries[i]
            i += 1
            if not e:
                continue
            xy, path = e[:2], e[3:]
            if xy[0] in "RC":
                i += 1  # skip the source path of a rename/copy
            if xy == "??":
                untracked.append(path)
            elif xy == "!!":
                ignored.append(path)
            else:
                tracked.append(f"{xy} {path}")
        rec["tracked_changes"] = tracked
        rec["n_untracked"], rec["n_ignored"] = len(untracked), len(ignored)
        rec["untracked_sample"] = untracked[:40]
        rec["ignored_sample"] = ignored[:10]
    sl = git(d, "stash", "list", "--format=%H %gd %s")
    rec["stash_exit"] = sl.returncode
    rec["stash"] = sl.stdout.decode().strip().splitlines()

    if is_legion:
        neg = live_neg
    else:
        refs = git(d, "for-each-ref", "--format=%(objectname)", "refs/remotes")
        neg = "".join(f"^{x}\n" for x in refs.stdout.decode().split()).encode()
        rec["own_remote_refs"] = len(refs.stdout.decode().split())
    tips = {}
    if rec["head"]:
        tips["HEAD"] = rec["head"]
    heads = git(d, "for-each-ref", "--format=%(objectname) %(refname:short)", "refs/heads")
    is_linked = rec["git_dir"] != os.path.realpath(rec["common_dir"])
    rec["linked_worktree"] = is_linked
    if not is_linked:
        for line in heads.stdout.decode().splitlines():
            oid, name = line.split(" ", 1)
            tips[f"refs/heads/{name}"] = oid
    res = {}
    for name, oid in tips.items():
        n, err = unpushed(d, oid, neg)
        res[name] = {"oid": oid, "unpushed": n, **({"error": err} if err else {})}
    rec["tips"] = res
    return rec


def main():
    tips_file, out = sys.argv[1], sys.argv[2]
    live = [x.strip() for x in open(tips_file) if x.strip()]
    live_neg = "".join(f"^{x}\n" for x in live).encode()
    with open(out, "a") as f:
        for d in sys.argv[3:]:
            try:
                rec = check(d, live_neg)
            except Exception as e:  # record, never skip silently
                rec = {"path": d, "error": repr(e)}
            f.write(json.dumps(rec) + "\n")
            f.flush()
            t = rec.get("tips", {})
            up = {k: v.get("unpushed") for k, v in t.items() if v.get("unpushed") != 0}
            print(d, "git_ok=", rec.get("git_ok"), "tracked=", len(rec.get("tracked_changes", []) or []),
                  "stash=", len(rec.get("stash", []) or []), "unpushed=", up if up else ("{}" if t else "NO TIPS"))


if __name__ == "__main__":
    main()
