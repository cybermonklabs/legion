#!/bin/bash
"$LEGION_REMOTE_TEST" --ref "$1" --bazel //packages/daemon/internal/daemon:daemon_step_models_chain_test --out "$TMPDIR/$2.log" > "$TMPDIR/$2.out" 2>&1
echo "exit $?"; grep -E '^//.*(PASSED|FAILED)|^ *--- FAIL|context deadline|budget' "$TMPDIR/$2.log" | sort -u | cut -c1-260 | head -14
