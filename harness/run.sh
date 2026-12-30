#!/usr/bin/env bash
# run.sh <file of test names>: each daemon test in a process of its own, 8 at a time; each slot has 4 NATS servers of its own. Prints RESULT and WHY lines.
set -uo pipefail
here=$(cd "$(dirname "$0")" && pwd); cd "$here/../packages/daemon"
go build -o /tmp/nats-server github.com/nats-io/nats-server/v2 || { cp go.mod /tmp/own.mod; cp go.sum /tmp/own.sum; go build -mod=mod -modfile=/tmp/own.mod -o /tmp/nats-server github.com/nats-io/nats-server/v2; } || exit 8
go test -c -o /tmp/d.test ./internal/daemon || exit 9
mkdir -p /tmp/o
for slot in 0 1 2 3 4 5 6 7; do
  urls= mons=
  for k in 0 1 2 3; do
    p=$((14000 + slot * 10 + k)); m=$((15000 + slot * 10 + k)); d=$(mktemp -d)
    /tmp/nats-server -js -a 127.0.0.1 -p $p -m $m -sd "$d" > /tmp/nats-$p.log 2>&1 &
    urls+=,nats://127.0.0.1:$p mons+=,http://127.0.0.1:$m
  done
  echo "export LEGION_TEST_NATS_URLS=${urls#,} LEGION_TEST_NATS_MONITOR_URLS=${mons#,}" > /tmp/slot-$slot
done
for slot in 0 1 2 3 4 5 6 7; do for k in 0 1 2 3; do for _ in $(seq 60); do curl -fsS -o /dev/null http://127.0.0.1:$((15000 + slot * 10 + k))/healthz && break; sleep 1; done; done; done
cat > /tmp/one.sh <<'S'
. /tmp/slot-$SLOT; unset LEGION_TEST_NATS_URL LEGION_TEST_NATS_MONITOR_URL
/tmp/d.test -test.run "^$1\$" -test.count=1 -test.timeout 300s > /tmp/o/$1.log 2>&1; s=$?
grep -q 'no tests to run' /tmp/o/$1.log && s=none
{ echo "RESULT $1 $s"
[ $s = 0 ] || grep -a '_test.go:[0-9]*:\|^panic\|timed out' /tmp/o/$1.log | grep -av 'testnats: waiting\|answered /healthz\|the daemon.s log:' | cut -c1-420 | sort -u | head -12 | sed "s/^ */WHY $1 /"; } > /tmp/o/$1.out
cat /tmp/o/$1.out
S
cd internal/daemon
grep '^Test' "$here/${1:-names}" | sort -u | xargs -P 8 -I{} --process-slot-var=SLOT bash /tmp/one.sh {}
echo RESULTS_END
pkill nats-server || true
exit 0
