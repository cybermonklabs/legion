#!/usr/bin/env bash
set -euo pipefail

runfiles=${RUNFILES_DIR:-${TEST_SRCDIR:?}}
launcher="$runfiles/${CLICKHOUSE_LAUNCHER:?}"
room=${CLICKHOUSE_SHM_MIB:?}
shm=${CLICKHOUSE_SHM:-/dev/shm}
servers="$shm/legion-clickhouse-$UID"
memory=
reason=
total=
free=

measure() {
  local blocks free_blocks block_size
  read -r blocks free_blocks block_size < <(stat -f -c '%b %a %S' -- "$shm")
  total=$((blocks * block_size / 1048576)) free=$((free_blocks * block_size / 1048576))
}

take_memory() {
  local entry gate lock taken=0
  if [[ $(stat -f -c %T -- "$shm" 2>/dev/null) != tmpfs ]]; then
    reason="$shm is not tmpfs"
    return
  fi
  if ! mkdir -p -m 0700 -- "$servers" 2>/dev/null || ! { exec {gate}<"$servers"; } 2>/dev/null || ! flock -w 10 "$gate"; then
    reason="cannot lock $servers"
    return
  fi
  for entry in "$servers"/*; do
    { exec {lock}<"$entry"; } 2>/dev/null || continue
    if flock -n "$lock"; then
      rm -rf -- "$entry"
    else
      entry=${entry##*/}
      taken=$((taken + ${entry%%.*}))
    fi
    exec {lock}<&-
  done
  measure
  if ((taken + room > total || room > free)); then
    reason="$shm has $free of $total MiB free, its servers may use $taken MiB, and this one needs $room MiB"
  elif memory=$(mktemp -d "$servers/$room.XXXXXXXX" 2>/dev/null); then
    exec {held}<"$memory"
    flock -n "$held"
  else
    reason="cannot create a private directory in $servers"
  fi
  exec {gate}<&-
}

finish() {
  [[ -n $memory ]] || return 0
  measure
  if ((free < 4)); then
    printf 'ClickHouse: %s is full: %d of %d MiB free, and this server used %s of its %d MiB; a statement that found no space failed for that\n' \
      "$shm" "$free" "$total" "$(du -sm -- "$memory" 2>/dev/null | cut -f1)" "$room" >&2
  fi
  rm -rf -- "$memory"
}

stop() {
  trap '' HUP INT TERM
  local pid=${!:-}
  [[ -n $pid ]] || exit "$1"
  kill -TERM "$pid" 2>/dev/null || true
  wait "$pid"
  exit
}

if [[ $(stat -f -c %T -- "${TEST_TMPDIR:?}") == tmpfs ]]; then
  exec "$launcher"
fi
trap finish EXIT
trap 'stop 129' HUP
trap 'stop 130' INT
trap 'stop 143' TERM
take_memory
if [[ -n $reason ]]; then
  printf 'ClickHouse: using disk: %s\n' "$reason" >&2
  exec "$launcher"
fi
printf 'ClickHouse: using tmpfs: %s\n' "$memory" >&2
CLICKHOUSE_RUNTIME_DIR="$memory" "$launcher" &
wait "$!"
