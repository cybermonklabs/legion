#!/usr/bin/env bash
set -euo pipefail

runfiles=${RUNFILES_DIR:-${TEST_SRCDIR:?}}
launcher="$runfiles/${TIMELINE_CLICKHOUSE_LAUNCHER:?}"
shm=/dev/shm
minimum_bytes=$((256 * 1024 * 1024))
tmpdir=

stop() {
    trap '' HUP INT TERM
    local pid=${!:-}
    [[ -n $pid ]] || exit "$1"
    kill -TERM "$pid" 2>/dev/null || true
    wait "$pid"
    exit
}

trap '[[ -z $tmpdir ]] || rm -rf -- "$tmpdir"' EXIT
trap 'stop 129' HUP
trap 'stop 130' INT
trap 'stop 143' TERM

reason=
if info=$(stat -f -c '%T %a %S' -- "$shm" 2>/dev/null); then
    read -r filesystem blocks block_size <<< "$info"
    available_bytes=$((blocks * block_size))
    if [[ $filesystem != tmpfs ]]; then
        reason="$shm is not tmpfs"
    elif ((available_bytes < minimum_bytes)); then
        reason="$shm has $available_bytes bytes free; need $minimum_bytes"
    elif ! tmpdir=$(mktemp -d "$shm/legion-timeline-clickhouse.XXXXXXXX" 2>/dev/null); then
        reason="cannot create a private directory in $shm"
    fi
else
    reason="cannot inspect $shm"
fi

if [[ -n $reason ]]; then
    printf 'Timeline ClickHouse: using disk: %s\n' "$reason" >&2
    exec "$launcher"
fi

printf 'Timeline ClickHouse: using tmpfs: %s (%s bytes free)\n' "$tmpdir" "$available_bytes" >&2
CLICKHOUSE_RUNTIME_DIR="$tmpdir" "$launcher" &
wait "$!"
