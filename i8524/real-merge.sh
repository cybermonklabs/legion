#!/usr/bin/env bash
# usage: real-merge.sh <main commit that holds #22220>; makes the merge commit of PR A in the trial worktree and prints it
set -eu
M=$1 H=f3e9b19615dd051b0a3a0e0674a9a20d16ab6657
A=49dbaab531b742a5450086ec37ab3450c6f53322 T=2dcb0b0425aa0555d71ddc436de1570713861472
cd /legion/scratch/tmp/i8524/trial
git log --format=%s "$M" -400 | grep -q '(#22220)$' || { echo "#22220 is not in $M"; exit 1; }
if ! r=$(git merge-tree --write-tree --merge-base=$A "$M" $T); then grep CONFLICT <<<"$r"; exit 1; fi
W=$(head -1 <<<"$r")
if git grep -nE '^(<<<<<<<|>>>>>>>)' "$W" -- packages docs; then exit 1; fi
a=$(git diff $A $T | git patch-id --stable | cut -d' ' -f1) b=$(git diff "$M" "$W" | git patch-id --stable | cut -d' ' -f1)
[ "$a" = "$b" ] && echo "same change as the trial" || echo "differs from the trial: read git diff $M $W"
C=$(git commit-tree "$W" -p $H -p "$M" -F - <<'M'
merge main: the daemon's rights to its two lanes (INFRA-8524)

Two files conflicted. The claim of an outbox row writes no first attempt,
as on main, and keeps its publish nonce. The text on the publish package
keeps the daemon's rights from main and says that it stores both lanes.

The table of the daemon's grant and the page on Envoy no longer say that
the lanes go by the listener's route.

Legion-Role: implementer
Omp-Session: 01a2cfa5-5c04-77fb-ae87-dc136f374629
M
)
git checkout -q --detach "$C"; echo "merge $C"
