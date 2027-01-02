#!/usr/bin/env bash
# stack.sh up <before|after> [database] | down: one harness, its ports in current.env
set -euo pipefail
P=/work/tmp/p
if [ "$1" = down ]; then
  pid=$(cat $P/stack.pid 2>/dev/null) || exit 0
  kill -INT "$pid" 2>/dev/null || true; for _ in $(seq 1 20); do kill -0 "$pid" 2>/dev/null || break; sleep 0.5; done
  kill -KILL -- "-$pid" 2>/dev/null || true; rm -f $P/stack.pid; exit 0
fi
name=$2; db=${3:-proof_$name}
case $name in before) tree=$RT_SECOND_ROOT bin=before dist=$RT_SECOND_ROOT/packages/dispatch/web/dist ;; after) tree=$LEGION_TREE bin=after dist=$LEGION_TREE/packages/dispatch/web/dist ;; *) tree=$LEGION_TREE bin=after dist=$P/dist-$name ;; esac
url=$(printf '%s' "$LEGION_TEST_PG_DSN" | sed -E "s#/[^/?]*(\?|\$)#/$db\1#")
if [ $db != proof_seed ]; then
  psql "$LEGION_TEST_PG_DSN" -qc "drop database if exists $db with (force)" -c "create database $db template proof_seed"
  psql "$url" -qc 'vacuum analyze' -c checkpoint
fi
: > $P/current.env
(cd "$tree/packages/dispatch"; unset NATS_URLS ENVOY_URL DISPATCH_URL DISPATCH_TOKEN
 export DISPATCH_E2E_SERVER_BIN=$P/bin/dispatch-$bin DATABASE_URL=$url DISPATCH_E2E_WEB_DIST=$dist DISPATCH_E2E_REAL_BROKER=0
 exec setsid bun e2e/harness-up.ts > $P/current.env 2> $P/stack.err < /dev/null) & echo $! > $P/stack.pid
for _ in $(seq 1 240); do grep -q REUSE_SERVERS $P/current.env && exit 0; sleep 0.5; done; tail -20 $P/stack.err; exit 1
