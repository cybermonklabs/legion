#!/bin/bash
[ "$1" = xx ] && exit 0
# bz.sh <name> <sha> <label>...
n=$1 r=$2; shift 2; a=(); for l in "$@"; do a+=(--bazel "$l"); done
cd /legion/workspaces/cybermonklabs/legion/infra-10519.record-code
"$LEGION_REMOTE_TEST" --ref $r --out $TMPDIR/rec/$n.log "${a[@]}" > $TMPDIR/rec/$n.out 2>&1; echo "$n exit $?"
grep -aE "PASSED in|FAILED in|TIMEOUT in|FLAKY|NO STATUS|--- FAIL|ERROR|Executed" $TMPDIR/rec/$n.log | grep -v "^\[" | cut -c1-260 | sort -u | tail -90
