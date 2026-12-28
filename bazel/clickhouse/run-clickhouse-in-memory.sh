#!/usr/bin/env bash
set -euo pipefail

runfiles=${RUNFILES_DIR:-${TEST_SRCDIR:?}}
launcher="$runfiles/${CLICKHOUSE_LAUNCHER:?}"
room=${CLICKHOUSE_SHM_MIB:?}
shm=${CLICKHOUSE_SHM:-/dev/shm}
servers="$shm/legion-test-servers-$UID"
memory=
reason=

free_kib() { echo $(($(stat -f -c '%a * %S' -- "$shm") / 1024)); }
filled_kib() {
  local kib
  kib=$(du -sk -- "$1" 2>/dev/null | cut -f1) || true
  echo "${kib:-0}"
}

take_memory() {
  local entry name gate lock left running=() unfilled=0 before free
  if [[ $(stat -f -c %T -- "$shm" 2>/dev/null) != tmpfs ]]; then
    reason="$shm is not tmpfs"
    return
  fi
  if ! mkdir -p -m 0700 -- "$servers" 2>/dev/null || [[ -L $servers || ! -O $servers ]] ||
    ! { exec {gate}<"$servers"; } 2>/dev/null || ! flock -w 10 "$gate"; then
    reason="cannot lock $servers"
    return
  fi
  for entry in "$servers"/*; do
    [[ ${entry##*/} =~ ^[0-9]+\. ]] || continue
    { exec {lock}<"$entry"; } 2>/dev/null || continue
    if ! flock -n "$lock" || ! rm -rf -- "$entry" 2>/dev/null; then
      running+=("$entry")
    fi
    exec {lock}<&-
  done
  before=$(free_kib) || before=0
  for entry in "${running[@]}"; do
    name=${entry##*/}
    left=$((10#${name%%.*} * 1024 - $(filled_kib "$entry")))
    ((left <= 0)) || unfilled=$((unfilled + left))
  done
  free=$(free_kib) || free=0
  ((free <= before)) || free=$before
  if ((unfilled + room * 1024 > free)); then
    reason="$shm has $((free / 1024)) MiB free, the servers that run there may still fill $((unfilled / 1024)) MiB, and this one needs $room MiB"
  elif memory=$(mktemp -d "$servers/$room.XXXXXXXX" 2>/dev/null); then
    exec {held}<"$memory"
    flock -n "$held"
  else
    reason="cannot create a private directory in $servers"
  fi
  exec {gate}<&-
}

finish() {
  trap '' HUP INT TERM
  local free filled
  [[ -n $memory ]] || return 0
  free=$(free_kib) || free=
  filled=$(filled_kib "$memory")
  rm -rf -- "$memory" || true
  if [[ -n $free ]] && ((free < 4096)); then
    printf "ClickHouse: %s has only %d MiB free at this server's end, which used %d of its %d MiB\n" \
      "$shm" "$((free / 1024))" "$((filled / 1024))" "$room" >&2
  fi
}

stop() {
  trap '' HUP INT TERM
  [[ -n ${!:-} ]] || exit "$1"
  kill -TERM "$!" 2>/dev/null || true
  wait "$!"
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
