#!/usr/bin/env bash
# move.sh <worktree> <mirror that has the new base> <new base> <name>: keeps the worktree's files as the tree refs/tmp/<name>-tree, puts the worktree on the new base and applies them there, three-way. Nothing is committed.
set -euo pipefail
TMPDIR=/legion/scratch/tmp; W=$1; G=$2; M=$3; N=$4; L=$TMPDIR/comment-list-work/files-now.txt; P=$TMPDIR/comment-list-work/$N.patch
B=$(git -C "$W" rev-parse HEAD); echo "from $B to $M"
if ! GIT_NO_LAZY_FETCH=1 git -C "$W" cat-file -e "$M^{commit}" 2>/dev/null; then
  K=$(mktemp -p $TMPDIR mv-pack.XXXXXX)
  printf '%s\n^%s\n' "$M" "$B" | git -C "$G" pack-objects --revs --stdout --filter=blob:none --missing=allow-any -q > "$K"
  echo "pack $(stat -c %s "$K") bytes"; git -C "$W" index-pack --stdin --promisor < "$K"; rm -f "$K"
fi
bash $TMPDIR/comment-list-work/make-tree.sh "$W" "$N"
T=$(git -C "$W" rev-parse "refs/tmp/$N-tree"); git -C "$W" diff --binary --full-index "$B" "$T" > "$P"; echo "patch $(stat -c %s "$P") bytes, $(grep -c '^diff --git' "$P") files"
cd "$W"
git diff-tree -r --name-status --no-renames "$B" "$T" > "$P.names"
git reset -q
grep -P '^A\t' "$P.names" | cut -f2 | xargs -r rm -f --
grep -vP '^A\t' "$P.names" | cut -f2 | xargs -r git checkout -q "$B" --
echo "left over before the move: [$(git status --porcelain --untracked-files=no | head -5)]"
git checkout -q --detach "$M"; echo "on $(git rev-parse HEAD)"
git apply --3way "$P" || echo "CONFLICTS: $(git diff --name-only --diff-filter=U | tr '\n' ' ')"
git reset -q 2>/dev/null || true
grep -ln '^<<<<<<< ' $(cut -f2 "$P.names") 2>/dev/null || echo "no conflict marks"
echo "done; restore with: git checkout --detach $B, then the tree $T"
