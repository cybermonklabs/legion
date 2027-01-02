#!/usr/bin/env bash
# with-lock.sh <log> <command...>: runs the command under the pod's launch lock; never renews it, and frees only a lock that it made itself
set -uo pipefail
K=/legion/scratch/tmp/launching-10507; log=$1; shift
until mkdir "$K" 2>/dev/null; do find "$K" -maxdepth 0 -mmin +6 -exec rmdir {} \; ; sleep 15; done
own=$(stat -c '%i %W' "$K"); echo "lock taken $(date -u +%H:%M:%SZ)"
free() { [ -n "$own" ] && [ "$(stat -c '%i %W' "$K" 2>/dev/null)" = "$own" ] && rmdir "$K" && echo "lock freed $(date -u +%H:%M:%SZ)"; own=; }; trap free EXIT
: > "$log"; "$@" & pid=$!
while kill -0 "$pid" 2>/dev/null && ! grep -qE 'job builds/legion-rt-' "$log" 2>/dev/null; do sleep 10; done
free; wait "$pid"
