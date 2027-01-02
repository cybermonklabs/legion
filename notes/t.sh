#!/bin/bash
# t.sh <regex> [grep]
export PATH="/usr/lib/postgresql/18/bin:$PATH"
cd $LEGION_WORKSPACE/packages/envoy
DISPATCH_TEST_DATABASE_URL="postgres://dispatch@127.0.0.1:55432/postgres?sslmode=disable" go test -tags testhooks -count=1 -v ./internal/dispatch/store/cmd/baseline -run "$1" > $TMPDIR/t.log 2>&1
grep -aE "^\s*--- (FAIL|PASS|SKIP)|^(ok|FAIL|panic)|^\S+\.go:[0-9]+:[0-9]+|^# " $TMPDIR/t.log | cut -c1-240
grep -aE "_test\.go:[0-9]+: " $TMPDIR/t.log | grep -avE "testLog|baseline cut \"|cut: |the cut" | grep -a "${2:-.}" | cut -c1-${3:-500} | head -${4:-12}
