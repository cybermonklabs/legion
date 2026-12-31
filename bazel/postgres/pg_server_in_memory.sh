#!/usr/bin/env bash
set -euo pipefail

: "${PORT:?pg_server_in_memory.sh: PORT names no port (the itest_service passes the one svcinit assigned)}"
: "${PG_SHM:?pg_server_in_memory.sh: PG_SHM names no memory filesystem}"
: "${PG_SHM_MIB:?pg_server_in_memory.sh: PG_SHM_MIB names no memory for a server to reserve, in MiB}"
knob=shm_mib
if [[ ${TEST_SIZE:-} == medium && -n ${PG_SHM_MEDIUM_MIB:-} ]]; then
  PG_SHM_MIB=$PG_SHM_MEDIUM_MIB
  knob=medium_shm_mib
fi
: "${TEST_TMPDIR:?pg_server_in_memory.sh: TEST_TMPDIR is unset (svcinit and bazel test set it)}"
launcher="${RUNFILES_DIR:-${TEST_SRCDIR:?}}/${PG_SERVER:?}"
shm=$PG_SHM
servers="$shm/legion-test-servers-$UID"
memory=
reason=
server=

free_mib() {
  local available
  available=$(stat -f -c '%a * %S' -- "$shm") || return
  echo "$((available / 1048576))"
}

take_memory() {
  local entry gate lock running=() written left unwritten=0 before free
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
    elif [[ ${entry##*/} =~ ^[0-9]+\. ]]; then
      running+=("$entry")
    fi
    exec {lock}<&-
  done
  # The smaller of two readings: servers write and delete files while their directories are read.
  if ! before=$(free_mib); then
    reason="cannot read free space in $shm (stat failed)"
    exec {gate}<&-
    return
  fi
  for entry in "${running[@]}"; do
    written=$(du -sm -- "$entry" 2>/dev/null | cut -f 1) || true
    entry=${entry##*/}
    left=$((10#${entry%%.*} - written))
    unwritten=$((unwritten + (left > 0 ? left : 0)))
  done
  if ! free=$(free_mib); then
    reason="cannot read free space in $shm (stat failed)"
    exec {gate}<&-
    return
  fi
  free=$((free < before ? free : before))
  if ((unwritten + PG_SHM_MIB > free)); then
    reason="$shm has $free MiB free, its servers may still write $unwritten MiB of what they reserved, and this one needs $PG_SHM_MIB MiB"
  elif memory=$(mktemp -d "$servers/$PG_SHM_MIB.XXXXXXXX" 2>/dev/null); then
    exec {held}<"$memory"
    flock -n "$held"
  else
    reason="cannot create a private directory in $servers"
  fi
  exec {gate}<&-
}

forward() {
  signalled=yes
  kill -s "$1" "${server:-$!}" 2>/dev/null || true
}

outputs=${TEST_UNDECLARED_OUTPUTS_DIR:-}
say() {
  printf 'PostgreSQL: %s\n' "$1" | tee -a -- ${outputs:+"$outputs/postgres-$PORT.log"} >&2
}

if [[ ${TEST_SIZE:-} == medium && $knob != medium_shm_mib ]]; then
  reason="TEST_SIZE is 'medium', and the server names no medium_shm_mib (bazel/postgres/defs.bzl)"
elif [[ ${TEST_SIZE:-} != small && ${TEST_SIZE:-} != medium ]]; then
  reason="TEST_SIZE is '${TEST_SIZE:-}', not small or medium"
elif [[ $(stat -f -c %T -- "$TEST_TMPDIR") == tmpfs ]]; then
  reason="it is in memory already"
else
  trap '[[ -z $memory ]] || rm -rf -- "$memory" || true' EXIT
  take_memory
fi
if [[ -n $reason ]]; then
  say "using the test's directory: $reason"
  exec "$launcher" "$@"
fi
say "using memory: $memory"

cluster="$TEST_TMPDIR/pg-$PORT"
rm -rf -- "$cluster"
ln -s -- "$memory/pg-$PORT" "$cluster"
written=()
if [[ -n $outputs ]]; then
  written=("postgres-$PORT.log" services-start.jsonl)
  mkdir -- "$memory/outputs"
  touch -- "${written[@]/#/$memory/outputs/}"
fi

(
  export TEST_TMPDIR=$memory ${outputs:+TEST_UNDECLARED_OUTPUTS_DIR="$memory/outputs"}
  # At PostgreSQL's 1 GB, the write-ahead log can take as much memory as the data.
  exec setpriv --pdeathsig KILL -- bash -c '((PPID == $1)) || exit 1; exec "${@:2}"' _ "$$" "$launcher" -c max_wal_size=128MB "$@"
) &
trap 'forward HUP' HUP
trap 'forward INT' INT
trap 'forward QUIT' QUIT
trap 'forward TERM' TERM
server=$!

copies=()
for file in "${written[@]}"; do
  (
    trap '' HUP INT QUIT TERM
    exec tail -n +1 -f -s 0.1 --pid="$server" -- "$memory/outputs/$file" {held}<&- >>"$outputs/$file"
  ) &
  copies+=("$!")
done
(
  exec {held}<&-
  trap '' HUP INT QUIT TERM
  peak=0 step=0
  while sleep 0.2 2>/dev/null >&2 && kill -0 "$server" 2>/dev/null; do
    used=$(du -sm -- "$memory" 2>/dev/null | cut -f 1) || true
    if ((used > peak)); then
      peak=$used
      printf '%s\n' "$peak" >"$TEST_TMPDIR/shm-peak-$PORT"
      if ((peak / 64 > step)); then
        step=$((peak / 64))
        say "measure: its files take $peak MiB of $shm (new peak)"
      fi
    fi
    if ((used > 2 * PG_SHM_MIB)); then
      say "stopped: its files take $used MiB of $shm, over twice the $PG_SHM_MIB MiB that it reserved ($knob in bazel/postgres/defs.bzl)"
      kill -KILL "$server"
    fi
  done
) &
watch=$!

signalled=yes
while [[ -n $signalled ]]; do
  signalled=
  status=0
  wait "$server" || status=$?
done
if ((${#copies[@]} > 0)); then
  wait "${copies[@]}" || true
fi
kill -KILL "$watch" 2>/dev/null || true
wait "$watch" 2>/dev/null || true
say "measure: peak $(cat -- "$TEST_TMPDIR/shm-peak-$PORT" 2>/dev/null || echo UNKNOWN) MiB of $shm for a reservation of $PG_SHM_MIB MiB, sampled every 0.2 s"

rm -rf -- "$memory" || true
trap - EXIT HUP INT QUIT TERM
((status <= 128)) || kill -s "$((status - 128))" "$$"
exit "$status"
