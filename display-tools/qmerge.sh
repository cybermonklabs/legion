#!/usr/bin/env bash
# qmerge.sh <new commit> : moves the small checkout from HEAD to <new commit>, whose ancestor HEAD is, touching only changed paths
set -euo pipefail
cd "$TMPDIR/disp/edit"; new=$1; old=$(git rev-parse HEAD)
git diff-tree -r --no-renames --raw "$old" "$new" > "$TMPDIR/disp/qm.raw"
python3 -I - "$TMPDIR/disp/qm.raw" > "$TMPDIR/disp/qm.info" <<'PY'
import sys
for l in open(sys.argv[1]):
    meta,path=l.rstrip("\n").split("\t",1); a,b,x,y,s=meta[1:].split()
    print(f"{b} {y}\t{path}" if s!="D" else f"0 {'0'*40}\t{path}")
PY
cut -f2 "$TMPDIR/disp/qm.raw" > "$TMPDIR/disp/qm.paths"
git update-index --index-info < "$TMPDIR/disp/qm.info"
git -c core.sparseCheckout=true ls-files -- >/dev/null 2>&1 || true
: > "$TMPDIR/disp/qm.in"; : > "$TMPDIR/disp/qm.out_"
git check-ignore --version >/dev/null 2>&1 || true
# a path is inside when its directory is checked out
while IFS= read -r p; do if [ -d "$(dirname "$p")" ]; then echo "$p" >> "$TMPDIR/disp/qm.in"; else echo "$p" >> "$TMPDIR/disp/qm.out_"; fi; done < "$TMPDIR/disp/qm.paths"
grep -F -x -f "$TMPDIR/disp/qm.in" <(grep $'D\t' "$TMPDIR/disp/qm.raw" | cut -f2) | xargs -r rm -f || true
git ls-tree -r --name-only "$new" -- $(cat "$TMPDIR/disp/qm.in") | git checkout-index -f --stdin
[ -s "$TMPDIR/disp/qm.out_" ] && git update-index --skip-worktree --stdin < <(git ls-tree -r --name-only "$new" -- $(cat "$TMPDIR/disp/qm.out_")) || true
git update-ref --no-deref HEAD "$new"
echo "inside $(wc -l < "$TMPDIR/disp/qm.in"), outside $(wc -l < "$TMPDIR/disp/qm.out_")"
