#!/bin/bash
# usage: join-after-squash.sh <bare git store> <head of the branch> <branch> <head of the pull request below that has landed> <its landed commit> <main commit> [push]
set -euo pipefail
G=$1 N=$2 BR=$3 BELOW=$4 LANDED=$5 M=$6 PUSH=${7:-}
g(){ git -C "$G" "$@"; }
lines(){ g diff -U0 "$1" "$2" | grep -E '^[+-]' | grep -vE '^(\+\+\+|---)' | sort | sha256sum; }
g merge-base --is-ancestor "$BELOW" "$N" || { echo "the head does not contain the pull request below"; exit 1; }
g merge-base --is-ancestor "$LANDED" "$M" || { echo "the landed commit is not on that main"; exit 1; }
[ "$(lines "$(g merge-base "$LANDED^" "$BELOW")" "$BELOW")" = "$(lines "$LANDED^" "$LANDED")" ] || echo "note: what landed differs in its lines from the head below; the trees decide"
P=$(g merge-base "$N" "$M")
BT=$(g merge-tree --write-tree "$BELOW" "$P") || { echo "the pull request below does not merge with the main that the head holds"; exit 1; }
B=$(g commit-tree "$BT" -p "$BELOW" -p "$P" -m base)
T=$(g merge-tree --write-tree --merge-base="$B" "$N" "$M") || { echo "a line must be decided by hand"; echo "$T"; exit 1; }
WANT=$(g merge-tree --write-tree "$LANDED^" "$N") || WANT=none
AT=$(g merge-tree --write-tree --merge-base="$B" "$N" "$LANDED") || AT=conflict
echo "tree at the landing: $AT; the head straight on the main before it: $WANT"
[ "$AT" = "$WANT" ] || { echo "the trees differ"; exit 1; }
C=$(g commit-tree "$T" -p "$N" -p "$M" -m "chore: merge main with the landed pull request below into $BR (INFRA-9352)" -m "$(printf 'Dispatch: INFRA-9352\nLegion-Role: merger\nOmp-Session: 01a297bf-ff93-7ef3-a490-ecbfc4213b26')")
[ "$(g merge-tree --write-tree "$M" "$C")" = "$T" ] || { echo "the joined head does not merge cleanly"; exit 1; }
echo "joined head $C, tree $T"
[ "$PUSH" = push ] && g push origin "$C:refs/heads/$BR"
exit 0
