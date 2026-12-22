#!/usr/bin/env bash
# Merges sg2's pushed head into the #8271 rehearsal be4e565f on a scratch worktree, reports conflicts,
# and then (with --main) merges main on the base in the group's chain whose tree equals main's.
# Usage: final-merge.sh <sg2-head>          (stops at conflicts for hand resolution)
#        final-merge.sh --main <worktree>   (after the sg2 merge is committed there)
set -uo pipefail
REPO=/legion/workspaces/cybermonklabs/legion/infra-7125
C3=be4e565fb92ebc981149b4ec90d9a310177444a0
if [ "$1" = --main ]; then
  W=$2
  cd "$W"
  git -C $REPO fetch -q origin main
  N=$(git -C $REPO rev-parse origin/main)
  HEAD_=$(git rev-parse HEAD)
  T=$(git rev-parse "$N^{tree}")
  B=$(git log --format='%H %T' "$(git merge-base --octopus 0b42e195a94068fd4143a73b2791b4f1c62e5e51 "$HEAD_")..$HEAD_" | awk -v t="$T" '$2==t{print $1; exit}')
  echo "main=$N tree=$T base-with-main's-tree=${B:-none}"
  [ -n "$B" ] || { echo 'no commit of the branch has main'"'"'s tree: resolve by hand'; exit 1; }
  R=$(git merge-tree --write-tree --merge-base="$B" "$HEAD_" "$N")
  echo "merge-tree exit=$? tree=$(echo "$R" | head -1) head tree=$(git rev-parse HEAD^{tree})"
  exit 0
fi
G=$1
d=$(mktemp -d "$TMPDIR/infra-7125-sg2.XXXXXX")
echo "SCRATCH=$d"
git -C $REPO worktree add --detach -q "$d/tree" $C3
cd "$d/tree"
echo "sg2 contains 6bd9a8b2: $(git merge-base --is-ancestor 6bd9a8b28cc993102bf5847bd5fcd9571d556cd2 "$G" && echo yes || echo no); contains 6e17e16e: $(git merge-base --is-ancestor 6e17e16e3bc7785b4402ff0fae3addaa96b0187d "$G" && echo yes || echo no)"
git -c user.name=x -c user.email=x@example.invalid -c merge.conflictStyle=diff3 merge --no-ff --no-commit "$G" >"$d/merge.out" 2>&1
echo "merge exit=$? unmerged: $(git diff --name-only --diff-filter=U | tr '\n' ' ')"
echo "files sg2 changes past 6bd9a8b2 that #7530 changes: $(comm -12 <(git diff --name-only 6bd9a8b28cc993102bf5847bd5fcd9571d556cd2 "$G" | sort) <(git diff --name-only 0b42e195a94068fd4143a73b2791b4f1c62e5e51 71a77e899a1aeb083ad6ba5059460e8a11233df0 | sort) | tr '\n' ' ')"
