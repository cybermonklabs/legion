"""Copy the authored text files of a scratch dir into a workspace subdirectory.

Usage: copy_notes.py SRC_DIR DEST_DIR [EXCLUDE_SUBDIR ...]
Copies every regular file of at most 1 MiB that holds no NUL byte (text), keeping
relative paths, skipping EXCLUDE_SUBDIRs (relative to SRC_DIR) and any `.git`.
Prints what it copied and what it skipped (binary or large), so the skip list
is visible.
"""
import os
import shutil
import sys

src, dest = sys.argv[1], sys.argv[2]
exclude = set(sys.argv[3:])
copied, skipped = [], []
for dp, dn, fn in os.walk(src):
    rel_dp = os.path.relpath(dp, src)
    dn[:] = [d for d in dn if d != ".git" and os.path.normpath(os.path.join(rel_dp, d)) not in exclude]
    for f in fn:
        p = os.path.join(dp, f)
        rel = os.path.normpath(os.path.join(rel_dp, f))
        if os.path.islink(p) or not os.path.isfile(p):
            skipped.append((rel, "not a regular file"))
            continue
        size = os.path.getsize(p)
        if size > 1 << 20:
            skipped.append((rel, f"{size} bytes"))
            continue
        with open(p, "rb") as fh:
            data = fh.read()
        if b"\0" in data:
            skipped.append((rel, "binary"))
            continue
        out = os.path.join(dest, rel)
        os.makedirs(os.path.dirname(out), exist_ok=True)
        shutil.copy2(p, out)
        copied.append((rel, size))
print(f"copied {len(copied)} files, {sum(s for _, s in copied)} bytes; skipped {len(skipped)}")
for rel, why in skipped:
    print(f"  skipped {rel}: {why}")
