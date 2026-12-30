#!/bin/bash
cd $TMPDIR/revD/probe-new/packages/claude-envoy
env -u AGENT_SECRETS_BROKER_URL -u AGENT_SECRETS_MACHINE_TOKEN_FILE TMPDIR=$TMPDIR/revD/probe-new/scratch BUN_RUNTIME_TRANSPILER_CACHE_PATH=0 timeout 280 bun test --timeout=60000 --preload @legion/test-fixtures/row-deadline ./tests/${1:-zz-review3.test.ts} > $TMPDIR/revD/r2/${2:-probe3}.log 2>&1
echo $? > $TMPDIR/revD/r2/${2:-probe3}.exit
