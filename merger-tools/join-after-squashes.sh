#!/bin/bash
# usage: join-after-squashes.sh <bare git store> <head of the branch> <branch> <main commit> <print|push> <head below>:<its landed commit> ...
set -euo pipefail
G=$1 N=$2 BR=$3 M=$4 MODE=$5; shift 5
[ $# -ge 1 ] || { echo "name each pull request below as <head>:<landed commit>"; exit 1; }
g(){ git -C "$G" "$@"; }
lines(){ g diff -U0 "$1" "$2" | grep -E '^[+-]' | grep -vE '^(\+\+\+|---) ' | sort; }
P=$(g merge-base "$N" "$M")
B=$P
for pair in "$@"; do
  BELOW=${pair%%:*} LANDED=${pair##*:}
  g merge-base --is-ancestor "$BELOW" "$N" || { echo "the head does not contain ${BELOW:0:12}"; exit 1; }
  g merge-base --is-ancestor "$LANDED" "$M" || { echo "${LANDED:0:12} is not on that main"; exit 1; }
  ! g merge-base --is-ancestor "$LANDED" "$N" || { echo "the head holds the landed commit ${LANDED:0:12} already"; exit 1; }
  cmp -s <(lines "$(g merge-base "$LANDED^" "$BELOW")" "$BELOW") <(lines "$LANDED^" "$LANDED") || echo "note: what landed as ${LANDED:0:12} differs in its lines from ${BELOW:0:12}"
  BT=$(g merge-tree --write-tree "$B" "$BELOW") || { echo "${BELOW:0:12} does not merge into the base"; echo "$BT"; exit 1; }
  B=$(g commit-tree "$BT" -p "$B" -p "$BELOW" -m base)
done
T=$(g merge-tree --write-tree --merge-base="$B" "$N" "$M") || { echo "a line must be decided by hand"; echo "$T"; exit 1; }
diff <(lines "$B" "$N") <(lines "$M" "$T") || { echo "the branch's own lines change with the join"; exit 1; }
C=$(g commit-tree "$T" -p "$N" -p "$M" -m "chore: merge main with the landed pull requests below into $BR (INFRA-9352)" -m "$(printf 'Dispatch: INFRA-9352\nLegion-Role: merger\nOmp-Session: 01a297bf-ff93-7ef3-a490-ecbfc4213b26')")
[ "$(g merge-tree --write-tree "$M" "$C")" = "$T" ] || { echo "the joined head does not merge cleanly"; exit 1; }
echo "own lines: $(lines "$M" "$T" | wc -l); joined head $C, tree $T"
if [ "$MODE" = push ]; then g push origin "$C:refs/heads/$BR"; fi
