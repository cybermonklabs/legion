#!/bin/bash
"$LEGION_REMOTE_TEST" --ref "$1" --bazel //packages/daemon/internal/daemon:daemon_joined_checks_first_test --out "$TMPDIR/$2.log" > "$TMPDIR/$2.out" 2>&1
echo "$2 exit $? $(grep -ohE '[0-9]{8}T[0-9]{6}Z-[0-9a-f]{12}-[0-9a-f]{4}' "$TMPDIR/$2.out" | head -1) $(grep -ohE 'on node [^ ]+' "$TMPDIR/$2.out" | head -1)"; grep -hE '^//.*(PASSED|FAILED|TIMEOUT)' "$TMPDIR/$2.log" | sort -u | cut -c1-200
