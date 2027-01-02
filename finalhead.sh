#!/bin/bash
# usage: finalhead.sh <40-hex commit> <name> : the shards of native_root_reopen_live_test.go (40-46), close_scratch_dispatch_test.go (2-13) and the three repaired tests (82, 83, 91)
D=//packages/daemon/internal/daemon; A=()
for n in $(seq 2 13) $(seq 40 46) 82 83 91; do A+=(--bazel $D:daemon_test_shard_$n); done
"$LEGION_REMOTE_TEST" --ref "$1" "${A[@]}" --out "$TMPDIR/$2.log" > "$TMPDIR/$2.out" 2>&1
echo "$2 exit $? $(grep -ohE '[0-9]{8}T[0-9]{6}Z-[0-9a-f]{12}-[0-9a-f]{4}' "$TMPDIR/$2.out" | head -1)"; python3 -I $TMPDIR/bin/fails.py "$TMPDIR/$2.log" | head -40 | cut -c1-300; grep -hE '^//.*(PASSED|FAILED|TIMEOUT)|Executed [0-9]+ out' "$TMPDIR/$2.log" | sort -u | cut -c1-120
