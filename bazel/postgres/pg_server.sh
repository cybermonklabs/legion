#!/usr/bin/env bash
set -euo pipefail

: "${PORT:?pg_server.sh: PORT names no port (the itest_service passes the one svcinit assigned)}"
: "${POSTGRES:?pg_server.sh: POSTGRES names no runfiles path of the archive bin/postgres}"
: "${LOCALE_CTYPE:?pg_server.sh: LOCALE_CTYPE names no compiled locale input}"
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
  */C.utf8/LC_CTYPE) export LOCPATH="$runfiles/${LOCALE_CTYPE%/C.utf8/LC_CTYPE}" ;;
  *) echo "pg_server.sh: LOCALE_CTYPE does not name C.utf8/LC_CTYPE" >&2; exit 2 ;;
esac
for locale in en_US.utf8 en_US.UTF8 en_US.UTF-8 C.utf8 C.UTF8 C.UTF-8; do
  for category in LC_ADDRESS LC_COLLATE LC_CTYPE LC_IDENTIFICATION LC_MEASUREMENT \
    LC_MESSAGES/SYS_LC_MESSAGES LC_MONETARY LC_NAME LC_NUMERIC LC_PAPER LC_TELEPHONE LC_TIME; do
    if [ ! -r "$LOCPATH/$locale/$category" ]; then
      echo "pg_server.sh: pinned locale file $locale/$category is unavailable" >&2
      exit 1
    fi
  done
done
data=$TEST_TMPDIR/pg-$PORT
locale_bin="$TEST_TMPDIR/pg-$PORT-locale-bin"
mkdir -p "$locale_bin"
rm -f -- "$locale_bin/locale"
printf '%s\n' '#!/bin/sh' \
  '[ "$#" -eq 1 ] && [ "$1" = "-a" ] || exit 2' \
  "printf '%s\\n' C C.utf8 en_US.utf8 POSIX" >"$locale_bin/locale"
chmod 0555 "$locale_bin/locale"
if [ "$("$locale_bin/locale" -a)" != "$(printf '%s\n' C C.utf8 en_US.utf8 POSIX)" ]; then
  echo "pg_server.sh: cannot enumerate the pinned locales" >&2
  exit 1
fi
export PATH="$locale_bin:$PATH"
if [ ! -r "$bin/../share/timezone/UTC" ]; then
  echo "pg_server.sh: the pinned server has no UTC timezone" >&2
  exit 1
fi
export TZ=UTC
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
if ! "$bin/initdb" -D "$data" -U postgres --pwfile="$data.pwfile" --auth-local=trust \
  --auth-host=scram-sha-256 -c scram_iterations="$scram_iterations" -c dynamic_shared_memory_type=mmap \
  -E UTF8 --locale=en_US.utf8 --no-sync --no-instructions >>"$log" 2>&1; then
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

disk_load=0
[ ! -r /work/in/disk-load ] || disk_load=$(</work/in/disk-load)
outputs=${TEST_UNDECLARED_OUTPUTS_DIR:-$TEST_TMPDIR}
{
  df -h "$TEST_TMPDIR"
  find "$data" -type f | wc -l
  du -sb "$data"
} >"$outputs/disk-$PORT.log" 2>&1 || true
(
  while :; do
    printf '%s ' "$EPOCHREALTIME"
    for file in /proc/pressure/io /sys/fs/cgroup/io.pressure; do
      [ ! -r "$file" ] || tr '\n' ' ' <"$file"
    done
    grep -E '^(Dirty|Writeback):' /proc/meminfo | tr -s ' \n' ' '
    echo
    sleep 1
  done
) </dev/null >>"$outputs/disk-$PORT.log" 2>&1 &
if ((disk_load > 0)); then
  mkdir -p "$TEST_TMPDIR/disk-load"
  for ((writer = 0; writer < disk_load; writer++)); do
    (
      while :; do
        dd if=/dev/zero of="$TEST_TMPDIR/disk-load/$writer" bs=1M count=1024 conv=fdatasync 2>&1 | tail -n 1
      done
    ) </dev/null >>"$outputs/disk-load-$PORT-$writer.log" 2>&1 &
  done
fi

exec "$bin/postgres" -D "$data" -p "$PORT" \
  -c listen_addresses=127.0.0.1 -c unix_socket_directories= \
  -c fsync=off -c full_page_writes=off -c synchronous_commit=off \
  -c max_connections=1255 -c max_prepared_transactions=10 -c shared_preload_libraries=pg_textsearch \
  -c pg_textsearch.compress_segments=off \
  -c backtrace_functions=ResourceOwnerEnlarge -c log_error_verbosity=verbose \
  "$@" >>"$log" 2>&1
