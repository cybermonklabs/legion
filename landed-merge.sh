#!/usr/bin/env bash
# Builds #7530's next head: the merge of main (once sg2 has landed) into c7ebaf4d, resolved as the
# scratch a0d395dc. With sg1's 6e17e16e as the explicit base, main (whose tree must equal sg2's
# 96102b63) merges with c7ebaf4d exactly as 96102b63 did, so the result must be a0d395dc's tree.
# Usage: landed-merge.sh <main-commit>   prints the checks; commits nothing unless all hold.
set -uo pipefail
REPO=/legion/workspaces/cybermonklabs/legion/infra-7125
N=$1
C2=c7ebaf4d20f28bd5855a27dbc14e13857572e9b1
S=a0d395dc7a425088d2c496e674e8a13a8279f126
G=96102b63263934e7c9237308c0d01c78363ce3e7
F=6e17e16e3bc7785b4402ff0fae3addaa96b0187d
cd $REPO
tn=$(git rev-parse "$N^{tree}")
tg=$(git rev-parse "$G^{tree}")
echo "main $N tree $tn; sg2 tree $tg; equal: $([ "$tn" = "$tg" ] && echo yes || echo no)"
if [ "$tn" != "$tg" ]; then
  echo "main differs from sg2 in: $(git diff --name-only $G $N | head -20 | tr '\n' ' ')"
  exit 1
fi
out=$(git merge-tree --write-tree --name-only --merge-base=$F $C2 $N)
echo "merge-tree on base 6e17e16e: conflicts: $(echo "$out" | sed -n '2,/^$/p' | grep . | tr '\n' ' ')"
T=$(echo "$out" | head -1)
# Every path where the merge-tree result differs from a0d395dc must be one of the three resolved files.
bad=$(git diff --name-only "$T" "$S" | grep -v -x -e packages/envoy/cmd/listener/relay_socket_test.go -e packages/envoy/internal/cipher/oauth/grant_refusal_test.go -e packages/envoy/internal/cipher/proxyrules/BUILD.bazel)
echo "paths differing from a0d395dc outside the three resolved files: ${bad:-none}"
[ -z "$bad" ] || exit 1
echo "ready: commit-tree $(git rev-parse "$S^{tree}") -p $C2 -p $N"
