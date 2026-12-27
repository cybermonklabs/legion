#!/usr/bin/env bash
set -euo pipefail

: "${PORT:?pg_server.sh: PORT names no port (the itest_service passes the one svcinit assigned)}"
: "${POSTGRES:?pg_server.sh: POSTGRES names no runfiles path of the archive bin/postgres}"
: "${LOCALE_CTYPE:?pg_server.sh: LOCALE_CTYPE names no compiled locale input}"
: "${PG_START:?pg_server.sh: PG_START names no runfiles path of bazel/postgres/pg_start.sh}"
: "${TEST_TMPDIR:?pg_server.sh: TEST_TMPDIR is unset (svcinit and bazel test set it)}"
case $PORT in
  "" | *[!0-9]*) echo "pg_server.sh: PORT=$PORT is no port number" >&2; exit 2 ;;
esac
scram_iterations=${SCRAM_ITERATIONS:-1}
case $scram_iterations in
  "" | *[!0-9]*) echo "pg_server.sh: SCRAM_ITERATIONS=$scram_iterations is no count of iterations" >&2; exit 2 ;;
esac
runfiles=${RUNFILES_DIR:-${TEST_SRCDIR:-}}
if [ -z "$runfiles" ]; then
  echo "pg_server.sh: neither RUNFILES_DIR nor TEST_SRCDIR is set, so the archive is not found" >&2
  exit 2
fi
bin=$(dirname "$runfiles/$POSTGRES")
case $LOCALE_CTYPE in
  */C.utf8/LC_CTYPE) locales="$runfiles/${LOCALE_CTYPE%/C.utf8/LC_CTYPE}" ;;
  *) echo "pg_server.sh: LOCALE_CTYPE does not name C.utf8/LC_CTYPE" >&2; exit 2 ;;
esac
# shellcheck source=bazel/postgres/pg_start.sh
source "$runfiles/$PG_START"
pg_pin_locales_and_timezone pg_server.sh "$bin" "$locales" "$TEST_TMPDIR/pg-$PORT-locale-bin"
data=$TEST_TMPDIR/pg-$PORT
server=$$

if [ -n "${TEST_UNDECLARED_OUTPUTS_DIR:-}" ]; then
  log=$TEST_UNDECLARED_OUTPUTS_DIR/postgres-$PORT.log
else
  log=/dev/stderr
fi

now_us() {
  local now=$EPOCHREALTIME
  echo "${now/[.,]/}"
}

timing() {
  [ -n "${TEST_UNDECLARED_OUTPUTS_DIR:-}" ] || return 0
  local us=$(($(now_us) - $2))
  printf '{"service":"postgres","part":"%s","seconds":%d.%06d,"pid":%d,"server":"127.0.0.1:%s"}\n' \
    "$1" $((us / 1000000)) $((us % 1000000)) "$server" "$PORT" \
    >>"$TEST_UNDECLARED_OUTPUTS_DIR/services-start.jsonl"
}

rm -rf -- "$data" "$data.started" "$data.timed"
printf 'ci\n' >"$data.pwfile"
began=$(now_us)
if ! pg_initdb "$bin" "$data" --pwfile="$data.pwfile" --auth-host=scram-sha-256 \
  -c scram_iterations="$scram_iterations" >>"$log" 2>&1; then
  echo "pg_server.sh: initdb failed; its output is above, or in $log" >&2
  if [ "$log" != /dev/stderr ]; then
    tail -n 20 -- "$log" >&2
  fi
  exit 1
fi
timing initdb "$began"

if [ -n "${INIT_SQL:-}" ]; then
  if ! "$bin/postgres" --single -D "$data" -c exit_on_error=on -c fsync=off template1 \
    <"$runfiles/$INIT_SQL" >>"$log" 2>&1; then
    echo "pg_server.sh: a statement of $INIT_SQL failed; its output is above, or in $log" >&2
    if [ "$log" != /dev/stderr ]; then
      tail -n 20 -- "$log" >&2
    fi
    exit 1
  fi
fi

started=$(now_us)
printf '%s %s\n' "$server" "$started" >"$data.started"

pg_exec_server "$bin" "$data" 127.0.0.1 "" -p "$PORT" "$@" >>"$log" 2>&1
