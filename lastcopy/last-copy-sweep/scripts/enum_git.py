"""Name-agnostic walk of /work for every `.git` path.

Records each `.git` entry with its kind (file, dir, empty-dir, symlink, other),
and every directory the walk could not read (UNKNOWN). Does not descend into a
`.git` directory. Skips only the two paths the brief forbids touching.
Output: TSV to argv[1].
"""
import os
import sys
import time

ROOT = "/work"
SKIP_PREFIXES = ("/work/.wif-cutover.", "/work/.omp-sessions")
out_path = sys.argv[1]

found = []
unreadable = []
ndirs = 0
t0 = time.time()
stack = [ROOT]
while stack:
    d = stack.pop()
    if d.startswith(SKIP_PREFIXES):
        continue
    try:
        it = os.scandir(d)
    except OSError as e:
        unreadable.append((d, repr(e)))
        continue
    ndirs += 1
    with it:
        for e in it:
            try:
                if e.name == ".git":
                    p = e.path
                    if e.is_symlink():
                        kind = "symlink"
                    elif e.is_file(follow_symlinks=False):
                        kind = "file"
                    elif e.is_dir(follow_symlinks=False):
                        try:
                            kind = "dir" if os.listdir(p) else "empty-dir"
                        except OSError as ex:
                            kind = "dir-unreadable:" + repr(ex)
                    else:
                        kind = "other"
                    found.append((p, kind))
                    continue
                if e.is_dir(follow_symlinks=False):
                    stack.append(e.path)
            except OSError as ex:
                unreadable.append((e.path, repr(ex)))

with open(out_path, "w") as f:
    f.write(f"# walked {ndirs} dirs in {time.time()-t0:.0f}s; unreadable {len(unreadable)}\n")
    for p, k in sorted(found):
        f.write(f"GIT\t{k}\t{p}\n")
    for p, err in sorted(unreadable):
        f.write(f"UNKNOWN\t{err}\t{p}\n")
print(f"walked {ndirs} dirs, {len(found)} .git paths, {len(unreadable)} unreadable, {time.time()-t0:.0f}s")
