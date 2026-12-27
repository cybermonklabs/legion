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

if [[ $(stat -f -c %T -- "$TEST_TMPDIR") == tmpfs ]]; then
  exec "$launcher" "$@"
fi
trap '[[ -z $memory ]] || rm -rf -- "$memory" || true' EXIT
take_memory
if [[ -n $reason ]]; then
  printf 'PostgreSQL: using disk: %s\n' "$reason" >&2
  exec "$launcher" "$@"
fi
printf 'PostgreSQL: using memory: %s\n' "$memory" >&2

cluster="$TEST_TMPDIR/pg-$PORT"
rm -rf -- "$cluster"
ln -s -- "$memory/pg-$PORT" "$cluster"
outputs=${TEST_UNDECLARED_OUTPUTS_DIR:-}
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

signalled=yes
while [[ -n $signalled ]]; do
  signalled=
  status=0
  wait "$server" || status=$?
done
if ((${#copies[@]} > 0)); then
  wait "${copies[@]}" || true
fi

rm -rf -- "$memory" || true
trap - EXIT HUP INT QUIT TERM
((status <= 128)) || kill -s "$((status - 128))" "$$"
exit "$status"
