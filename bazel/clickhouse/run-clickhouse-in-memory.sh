#!/usr/bin/env bash
set -euo pipefail

runfiles=${RUNFILES_DIR:-${TEST_SRCDIR:?}}
launcher="$runfiles/${CLICKHOUSE_LAUNCHER:?}"
shm=/dev/shm
need_mib=${CLICKHOUSE_SHM_MIB:?}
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
reserve() {
    local dir used held reserved=0 info filesystem blocks block_size free
    if ! flock -w 10 9; then
        reason="cannot lock $shm"
        return
    fi
    for dir in "$shm"/legion-clickhouse.[0-9]*.*; do
        used=$(du -sB1 -- "$dir" 2>/dev/null) || true
        used=${used%%[!0-9]*}
        [[ -d $dir ]] || continue
        held=${dir#"$shm"/legion-clickhouse.}
        held=$((${held%%.*} * 1024 * 1024 - ${used:-0}))
        reserved=$((reserved + (held > 0 ? held : 0)))
    done
    if ! info=$(stat -f -c '%T %a %S' -- "$shm" 2>/dev/null); then
        reason="cannot inspect $shm"
        return
    fi
    read -r filesystem blocks block_size <<< "$info"
    free=$((blocks * block_size - reserved))
    if [[ $filesystem != tmpfs ]]; then
        reason="$shm is not tmpfs"
    elif ((free < need_mib * 1024 * 1024)); then
        reason="$shm has $free bytes that no server holds; need $need_mib MiB"
    elif ! tmpdir=$(mktemp -d "$shm/legion-clickhouse.$need_mib.XXXXXXXX" 2>/dev/null); then
        reason="cannot create a private directory in $shm"
    fi
}
{ reserve 9>> "$shm/legion-clickhouse.lock"; } 2>/dev/null || true

if [[ -z $tmpdir ]]; then
    printf 'ClickHouse: using disk: %s\n' "${reason:-cannot lock $shm}" >&2
    exec "$launcher"
fi

printf 'ClickHouse: using tmpfs: %s (%s MiB reserved)\n' "$tmpdir" "$need_mib" >&2
CLICKHOUSE_RUNTIME_DIR="$tmpdir" "$launcher" &
wait "$!"
