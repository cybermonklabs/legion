#!/usr/bin/env bash
# Builds a merge of head G into C2, carrying the resolutions of the rehearsal R, a merge of B into C2
# with any fixes on top. For each path where R differs from git's own merge of C2 and B (the
# conflicts and the edits beyond them), R's version carries only where G's version of that path
# equals B's; any other such path, and any conflict outside that set, is printed for hand
# resolution and nothing is committed.
# Usage: C2=<commit> B=<commit> R=<commit> [RESOLVE=<dir>] carry-merge.sh <G> <message-file>
set -uo pipefail
REPO=/legion/workspaces/cybermonklabs/legion/infra-7125
G=$(git -C $REPO rev-parse "$1^{commit}") || exit 1
: "${C2:?}" "${B:?}" "${R:?}"
G4c=$B
cd $REPO
blob() { git rev-parse -q --verify "$1:$2" 2>/dev/null || echo absent; }
own_c=$(git merge-tree --write-tree --name-only $C2 $G4c | head -1)
mapfile -t carried < <(git diff --name-only "$own_c" $R)
echo "rehearsal paths beyond git's own merge with ${B:0:8}: ${#carried[@]}"
out=$(git merge-tree --write-tree --name-only $C2 $G)
T=$(echo "$out" | head -1)
mapfile -t conflicts < <(echo "$out" | sed -n '2,/^$/p' | grep .)
echo "merge-tree of $G: ${#conflicts[@]} conflicted paths"
hand=()
export GIT_INDEX_FILE=$(mktemp -d)/idx
git read-tree "$T"
for p in "${carried[@]}"; do
  if [ "$(blob $G "$p")" = "$(blob $G4c "$p")" ]; then
    b=$(blob $R "$p")
    if [ "$b" = absent ]; then git update-index --force-remove -- "$p"
    else git update-index --add --cacheinfo "$(git ls-tree $R -- "$p" | awk '{print $1}')","$b","$p"; fi
  else
    hand+=("$p (G changed it since ${B:0:8})")
  fi
done
for p in "${conflicts[@]}"; do
  printf '%s\n' "${carried[@]}" | grep -q -x -F -- "$p" && continue
  # A conflict the rehearsal does not hold takes the resolution written for it under RESOLVE, if any.
  if [ -n "${RESOLVE:-}" ] && [ -f "$RESOLVE/$p" ]; then
    git update-index --add --cacheinfo "$(git ls-tree $G -- "$p" | awk '{print $1}')","$(git hash-object -w "$RESOLVE/$p")","$p"
    echo "resolved by hand: $p"
    continue
  fi
  hand+=("$p (a new conflict)")
done
if [ ${#hand[@]} -gt 0 ]; then
  echo "hand resolution needed:"; printf '  %s\n' "${hand[@]}"; exit 2
fi
M=$(git write-tree)
markers=$(git grep -l -E '^(<<<<<<<|>>>>>>>) ' $M -- packages docs 2>/dev/null | wc -l)
echo "tree $M; conflict markers: $markers"
[ "$markers" = 0 ] || exit 1
# Outside the carried paths, the result must be git's own merge; against the rehearsal it may differ
# only where sg4 changed since e4f304d8.
extra=$(comm -23 <(git diff --name-only $M $R | sort) <(git diff --name-only $G4c $G | sort))
echo "paths differing from ${R:0:8} that G did not change since ${B:0:8}: ${extra:-none}"
[ -z "$extra" ] || exit 1
msg=$(cat "$2")
NM="$(jj -R $REPO config get user.name)"; EM="$(jj -R $REPO config get user.email)"
C=$(git -c user.name="$NM" -c user.email="$EM" commit-tree $M -p $C2 -p $G -m "$msg")
echo "commit $C (parents $C2 $G)"
