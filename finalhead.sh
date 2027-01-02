#!/bin/bash
# usage: finalhead.sh <40-hex commit> <name> : the shards of close_scratch_dispatch_test.go and of the three repaired tests
D=//packages/daemon/internal/daemon; A=()
for n in 2 3 4 5 6 7 8 9 10 11 12 13 82 83 91; do A+=(--bazel $D:daemon_test_shard_$n); done
"$LEGION_REMOTE_TEST" --ref "$1" "${A[@]}" --out "$TMPDIR/$2.log" > "$TMPDIR/$2.out" 2>&1
echo "$2 exit $? $(grep -ohE '[0-9]{8}T[0-9]{6}Z-[0-9a-f]{12}-[0-9a-f]{4}' "$TMPDIR/$2.out" | head -1)"; python3 -I $TMPDIR/bin/fails.py "$TMPDIR/$2.log" | grep '^##'; grep -hE '^//.*(PASSED|FAILED|TIMEOUT)|Executed [0-9]+ out' "$TMPDIR/$2.log" | sort -u | cut -c1-120
