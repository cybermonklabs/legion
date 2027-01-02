#!/bin/bash
# usage: push.sh <parent> <title> <run command>
set -euo pipefail
printf '%s\n\nRun: %s\n' "$2" "$3" > $TMPDIR/c/msg
bash $TMPDIR/c/paths.sh $1 > $TMPDIR/c/changed
WT=$TMPDIR/c bash $TMPDIR/rs/commit_wt.sh $1 $TMPDIR/c/msg infra-8402/scratch-loop $(cat $TMPDIR/c/changed) | tail -3
