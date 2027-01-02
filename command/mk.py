"""mk.py join <base> <ours> <theirs> <branch> | mk.py commit <parent> <message file> <map> [branch]: commits in the small clone without a checkout"""
import os
import subprocess
import sys

D = "/tmp/cmdr2.q7Ot/"
env = dict(os.environ)
TRAILERS = "\n\nOmp-Session: 01a2c9fb-b466-73d9-a41e-8035ff8c9369\nLegion-Role: implementer"


def git(*args, text=None, ok=(0,)):
    done = subprocess.run(["git", "-C", D + "r.git", *args], capture_output=True, text=True, input=text, env=env)
    if done.returncode not in ok:
        sys.exit(f"git {args[:3]}: {done.stderr[:900]}{done.stdout[:900]}")
    return done.stdout


if sys.argv[1] == "join":
    base, ours, theirs, name = sys.argv[2:6]
    out = git("merge-tree", "--write-tree", f"--merge-base={base}", ours, theirs, ok=(0, 1))
    tree = out.split("\n")[0]
    if "CONFLICT" in out:
        sys.exit(out)
    print(git("commit-tree", tree, "-p", ours, "-p", theirs, "-m", f"Merge {name}{TRAILERS}").strip())
else:
    parent, message, listed = sys.argv[2:5]
    env["GIT_INDEX_FILE"] = f"{D}idx.{os.getpid()}"
    git("read-tree", parent)
    pairs = [line.split(" ") for line in open(listed).read().splitlines()]
    modes = {}
    for line in git("ls-files", "-s", "--", *[path for path, _ in pairs]).splitlines():
        head, path = line.split("\t")
        modes[path] = head.split()[0]
    info = []
    for path, local in pairs:
        if local == "-":
            info.append(f"0 {'0' * 40}\t{path}")
            continue
        blob = git("hash-object", "-w", local).strip()
        info.append(f"{modes.get(path, '100644')} {blob}\t{path}")
    git("update-index", "--add", "--index-info", text="\n".join(info) + "\n")
    tree = git("write-tree", "--missing-ok").strip()
    os.remove(env["GIT_INDEX_FILE"])
    commit = git("commit-tree", tree, "-p", parent, "-F", message).strip()
    print(commit)
    for path, _ in pairs:
        if path not in modes:
            print("new", path)
    if len(sys.argv) > 5:
        git("push", "-q", "-f", "origin", f"{commit}:refs/heads/{sys.argv[5]}")
        print("pushed", sys.argv[5])
