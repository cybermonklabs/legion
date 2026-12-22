#!/usr/bin/env bash
# Builds #7530's next head once sg4 has landed: the merge of main into c7ebaf4d, resolved as the
# scratch b53e7697 (c7ebaf4d + sg4's pushed head cb34e9bf). With sg1's 6e17e16e as the explicit base,
# a main whose tree equals cb34e9bf's merges with c7ebaf4d exactly as cb34e9bf did, so the result
# must be b53e7697's tree, differing from git's own merge only in the rehearsal's resolved paths.
# Usage: landed-sg4.sh <main-commit>   prints the checks and the commit; pushes nothing.
set -uo pipefail
REPO=/legion/workspaces/cybermonklabs/legion/infra-7125
cd $REPO
N=$(git rev-parse "$1^{commit}") || exit 1
C2=c7ebaf4d20f28bd5855a27dbc14e13857572e9b1
S=b53e769740f87903724cc35ad7e449fc2d14c63f
G=cb34e9bf45dd2a6fb4d6bb46d68dc12399d73932
F=6e17e16e3bc7785b4402ff0fae3addaa96b0187d
tn=$(git rev-parse "$N^{tree}"); tg=$(git rev-parse "$G^{tree}")
echo "main $N tree $tn; sg4 pushed head tree $tg; equal: $([ "$tn" = "$tg" ] && echo yes || echo no)"
if [ "$tn" != "$tg" ]; then
  echo "main differs from cb34e9bf in: $(git diff --name-only $G $N | head -20 | tr '\n' ' ')"
  exit 1
fi
out_n=$(git merge-tree --write-tree --name-only --merge-base=$F $C2 $N)
out_g=$(git merge-tree --write-tree --name-only $C2 $G)
own_n=$(echo "$out_n" | head -1); own_g=$(echo "$out_g" | head -1)
cf_n=$(echo "$out_n" | sed -n '2,/^$/p' | grep . | sort); cf_g=$(echo "$out_g" | sed -n '2,/^$/p' | grep . | sort)
# Conflicted files differ only in their markers' commit labels; every other path must be identical.
outside=$(comm -23 <(git diff --name-only "$own_n" "$own_g" | sort) <(echo "$cf_g"))
echo "same conflicts: $([ "$cf_n" = "$cf_g" ] && echo yes || echo no) ($(echo "$cf_g" | grep -c .)); other paths differing between the two own merges: ${outside:-none}"
[ "$cf_n" = "$cf_g" ] && [ -z "$outside" ] || exit 1
bad=$(comm -23 <(git diff --name-only "$own_n" "$S" | sort) <({ git diff --name-only "$own_g" "$S"; echo "$cf_g"; } | sort -u))
echo "paths differing from b53e7697 beyond its resolved paths: ${bad:-none}"
[ -z "$bad" ] || exit 1
msg=$(git log -1 --format=%B $S | sed "1s/merge sg4 [0-9a-f]* into/merge main ${N:0:8} (sg4) into/")
NM="$(jj -R $REPO config get user.name)"; EM="$(jj -R $REPO config get user.email)"
C=$(git -c user.name="$NM" -c user.email="$EM" commit-tree "$(git rev-parse "$S^{tree}")" -p $C2 -p $N -m "$msg")
echo "commit $C (parents $C2 $N), tree $(git rev-parse "$C^{tree}")"
