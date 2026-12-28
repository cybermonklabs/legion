#!/usr/bin/env bash
set -euo pipefail

runfiles=${RUNFILES_DIR:-${TEST_SRCDIR:?}}
launcher="$runfiles/${CLICKHOUSE_LAUNCHER:?}"
room=${CLICKHOUSE_SHM_MIB:?}
shm=${CLICKHOUSE_SHM:-/dev/shm}
servers="$shm/legion-test-servers-$UID"
memory=
reason=
server=

free_mib() { echo $(($(stat -f -c '%a * %S' -- "$shm") / 1048576)); }

take_memory() {
  local entry name gate lock taken=0 free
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
    name=${entry##*/}
    [[ $name =~ ^[0-9]+\. ]] || continue
    { exec {lock}<"$entry"; } 2>/dev/null || continue
    if flock -n "$lock"; then
      rm -rf -- "$entry"
    else
      taken=$((taken + 10#${name%%.*}))
    fi
    exec {lock}<&-
  done
  free=$(free_mib)
  if ((taken + room > free)); then
    reason="$shm has $free MiB free, the servers that run there may use $taken MiB, and this one needs $room MiB"
  elif memory=$(mktemp -d "$servers/$room.XXXXXXXX" 2>/dev/null); then
    exec {held}<"$memory"
    flock -n "$held"
  else
    reason="cannot create a private directory in $servers"
  fi
  exec {gate}<&-
}

finish() {
  local free
  [[ -n $memory ]] || return 0
  free=$(free_mib)
  if ((free < 4)); then
    printf 'ClickHouse: %s is full: %d MiB free, and this server used %s of its %d MiB; a statement that found no space failed for that\n' \
      "$shm" "$free" "$(du -sm -- "$memory" 2>/dev/null | cut -f1)" "$room" >&2
  fi
  rm -rf -- "$memory"
}

stop() {
  trap '' HUP INT TERM
  [[ -n $server ]] || exit "$1"
  kill -TERM "$server" 2>/dev/null || true
  wait "$server"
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
server=$!
wait "$server"
