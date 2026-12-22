#!/usr/bin/env bash
# Merges sg1's pushed group head into #7530's head on a scratch worktree, carrying the nine files
# the reviewed rehearsal resolved where the group head's file equals sg1c2's. Usage: carry-sg1.sh <group-head>
set -uo pipefail
F=$1
H=71a77e899a1aeb083ad6ba5059460e8a11233df0
X=6d7797f354cbf4f071de89fb2c825e3333840d7e
R2=${R2:?the fixed sg1c2 rehearsal commit}
R1=68e824a2453abdbd205205bdef52ea73ec2e21cf
REPO=/legion/workspaces/cybermonklabs/legion/infra-7125
d=$(mktemp -d "$TMPDIR/infra-7125-sg1final.XXXXXX")
echo "SCRATCH=$d"
{ git -C $REPO show --remerge-diff --format= --name-only $R1; printf '%s\n' packages/envoy/internal/cipher/requests/project_repositories_test.go packages/envoy/cmd/cipher/github_session_stock_test.go; } | sort -u | grep . > $d/touched.txt
git -C $REPO worktree add --detach -q $d/tree $H
cd $d/tree
git -c user.name=x -c user.email=x@example.invalid merge --no-ff --no-commit $F > $d/merge.out 2>&1
echo "merge exit=$? unmerged: $(git diff --name-only --diff-filter=U | tr '\n' ' ')"
manual=""
while read -r f; do
  fv=$(git rev-parse -q --verify "$F:$f" 2>/dev/null || echo none)
  xv=$(git rev-parse -q --verify "$X:$f" 2>/dev/null || echo none)
  if [ "$fv" = "$xv" ]; then
    git checkout -q $R2 -- "$f"
  else
    manual="$manual $f"
  fi
done < $d/touched.txt
echo "resolved files whose group-head version differs from sg1c2:${manual:- none}"
echo "unmerged left: $(git diff --name-only --diff-filter=U | tr '\n' ' ')"
echo "markers: $(git grep -l -E '^(<<<<<<<|>>>>>>>) ' -- packages | wc -l)"
git add -A
T=$(git write-tree)
# Every file where the merge differs from the rehearsal must be one where the group head differs from sg1c2.
bad=0
for f in $(git diff --name-only $R2 $T); do
  if [ -z "$(git diff --name-only $X $F -- "$f")" ]; then echo "UNEXPLAINED: $f"; bad=$((bad+1)); fi
done
echo "tree=$T differs from rehearsal in $(git diff --name-only $R2 $T | wc -l) files; group head differs from sg1c2 in $(git diff --name-only $X $F | wc -l); unexplained: $bad"
echo "#7530 files the group head moved past sg1c2: $(comm -12 <(git diff --name-only $X $F | sort) <(git diff --name-only 0b42e195a94068fd4143a73b2791b4f1c62e5e51 $H | sort) | tr '\n' ' ')"
