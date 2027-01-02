#!/usr/bin/env bash
# down.sh <name>: stop one harness that up.sh started
S=$TMPDIR/impl10588.n5Bp; pid=$(cat $S/proof/$1.pid) || exit 0
kill -INT "$pid" 2>/dev/null; for _ in $(seq 1 20); do kill -0 "$pid" 2>/dev/null || break; sleep 0.5; done
kill -TERM -- "-$pid" 2>/dev/null; sleep 0.5; kill -KILL -- "-$pid" 2>/dev/null; true
