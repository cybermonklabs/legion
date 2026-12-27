#!/usr/bin/env bash
set -euo pipefail

: "${PORT:?pg_server_in_memory.sh: PORT names no port (the itest_service passes the one svcinit assigned)}"
: "${PG_SHM_MIB:?pg_server_in_memory.sh: PG_SHM_MIB names no room for a server, in MiB}"
: "${TEST_TMPDIR:?pg_server_in_memory.sh: TEST_TMPDIR is unset (svcinit and bazel test set it)}"
launcher="${RUNFILES_DIR:-${TEST_SRCDIR:?}}/${PG_SERVER:?}"
shm=/dev/shm
servers="$shm/legion-postgres-$UID"
memory=
reason=
server=

take_memory() {
  local running=0 entry gate lock blocks free_blocks block_size total free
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
      running=$((running + 1))
    fi
    exec {lock}<&-
  done
  read -r blocks free_blocks block_size < <(stat -f -c '%b %a %S' -- "$shm")
  total=$((blocks * block_size / 1048576)) free=$((free_blocks * block_size / 1048576))
  if (((running + 1) * PG_SHM_MIB > total || PG_SHM_MIB > free)); then
    reason="$shm has $free of $total MiB free and $running servers in it; each server needs $PG_SHM_MIB MiB"
  elif memory=$(mktemp -d "$servers/XXXXXXXX" 2>/dev/null); then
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

if [[ ${TEST_SIZE:-} != small ]]; then
  reason="TEST_SIZE is '${TEST_SIZE:-}', not small"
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
  exec setpriv --pdeathsig KILL -- bash -c '((PPID == $1)) || exit 1; exec "${@:2}"' _ "$$" "$launcher" "$@"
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
  while sleep 1 2>/dev/null >&2 && kill -0 "$server" 2>/dev/null; do
    used=$(du -sm -- "$memory" 2>/dev/null | cut -f 1) || true
    if ((used > PG_SHM_MIB)); then
      say "stopped: its files take $used MiB of $shm, over the $PG_SHM_MIB MiB of room for one server (_SHM_MIB in bazel/postgres/defs.bzl)"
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

rm -rf -- "$memory" || true
trap - EXIT HUP INT QUIT TERM
((status <= 128)) || kill -s "$((status - 128))" "$$"
exit "$status"
