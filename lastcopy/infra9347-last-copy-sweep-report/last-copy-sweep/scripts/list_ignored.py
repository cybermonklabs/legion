"""List the files of a tree that orphan_input.py left out as ignored.

Usage: list_ignored.py LABEL=DIR ...
Same walk and same ignore rules as orphan_input.py (origin/main's root .gitignore
as core.excludesFile plus the tree's own .gitignore files); prints each ignored
file with its size.
"""
import os
import subprocess
import sys

GITDIR = "/work/src/legion/.git"
EXCL = "/work/infra9347/last-copy-sweep/out/main.gitignore"
ENV = dict(os.environ, GIT_OPTIONAL_LOCKS="0", GIT_NO_LAZY_FETCH="1")
for spec in sys.argv[1:]:
    label, d = spec.split("=", 1)
    files = []
    for dp, dn, fn in os.walk(d):
        if dp == d and ".git" in dn:
            dn.remove(".git")
        for f in fn:
            p = os.path.join(dp, f)
            if os.path.isfile(p) and not os.path.islink(p):
                files.append(os.path.relpath(p, d))
    r = subprocess.run(["git", "-c", f"core.excludesFile={EXCL}", f"--git-dir={GITDIR}", f"--work-tree={d}",
                        "check-ignore", "--no-index", "--stdin", "-z"],
                       input=("\0".join(files) + "\0").encode(), capture_output=True, env=ENV)
    ignored = [x for x in r.stdout.decode().split("\0") if x]
    print(label, len(files), "files,", len(ignored), "ignored:", flush=True)
    for x in ignored:
        print("   ", x, os.path.getsize(os.path.join(d, x)), flush=True)
