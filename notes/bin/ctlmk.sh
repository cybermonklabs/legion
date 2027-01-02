#!/usr/bin/env bash
# usage: ctlmk.sh <proof commit> <old release commit> <branch>; the proof with that release in the place of the rollback floor
set -euo pipefail
unset GIT_DIR GIT_INDEX_FILE
D=/legion/scratch/tmp/fd; G=/legion/repos/github.com/cybermonklabs/legion/.git; P=$1; R=$2; B=$3
W=$(mktemp -d $D/ctl.XXXX); : > $W/edits.tsv; n=0
for f in packages/envoy/scripts/dispatch-build-pins.txt packages/envoy/cmd/dispatch/twobuild_step_test.go; do
  git --git-dir=$G show "$P:$f" > $W/f$n; grep -c 8651a9fd6b8ba39c8c5bde552dbc90fc5be9337a $W/f$n | grep -qx 1
  sed -i "s/8651a9fd6b8ba39c8c5bde552dbc90fc5be9337a/$R/" $W/f$n; printf '%s\t%s\n' "$f" "$W/f$n" >> $W/edits.tsv; n=$((n+1))
done
printf 'test(dispatch): scratch control for INFRA-10507, not for merge\n' > $W/msg
c=$(bash $D/bin/mk.sh "$P" $W/edits.tsv $W/msg "$P"); git --git-dir=$G push -q origin "$c:refs/heads/$B" >&2; echo "$c"
