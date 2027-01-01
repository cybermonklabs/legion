#!/usr/bin/env bash
set -euo pipefail

: "${PORT:?pg_server.sh: PORT names no port (the itest_service passes the one svcinit assigned)}"
: "${POSTGRES:?pg_server.sh: POSTGRES names no runfiles path of the archive bin/postgres}"
: "${LOCALE_CTYPE:?pg_server.sh: LOCALE_CTYPE names no compiled locale input}"
: "${TEST_TMPDIR:?pg_server.sh: TEST_TMPDIR is unset (svcinit and bazel test set it)}"
case $PORT in
  "" | *[!0-9]*) echo "pg_server.sh: PORT=$PORT is no port number" >&2; exit 2 ;;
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
# initdb asks for the locales from inside its data directory, so a relative directory would give the machine's.
locale_bin=$(cd -- "$(dirname -- "$0")" && pwd)/bin
if [ ! -x "$locale_bin/locale" ]; then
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
began=$(now_us)
if [ -n "${PG_SNAPSHOT_ARCHIVE:-}" ]; then
  archive=$runfiles/$PG_SNAPSHOT_ARCHIVE
  if [[ -d $archive ]]; then
    digest=$(cat -- "$archive/archive.sha256")
    if [[ ! $digest =~ ^[a-f0-9]{64}$ ]]; then
      echo "pg_server.sh: invalid snapshot digest in $archive/archive.sha256" >&2
      exit 1
    fi
    mapfile -t fixture_digests <"$archive/fixture.sha256"
    if ((${#fixture_digests[@]} != 2)) ||
       [[ ! ${fixture_digests[0]} =~ ^[a-f0-9]{64}$ || ! ${fixture_digests[1]} =~ ^[a-f0-9]{64}$ ]]; then
      echo "pg_server.sh: invalid fresh fixture digests in $archive/fixture.sha256" >&2
      exit 1
    fi
    set -- -c "legion_test.snapshot_fixture_digests=${fixture_digests[0]},${fixture_digests[1]}" "$@"
    archive=$archive/$digest.tar.zst
    actual=$(sha256sum -- "$archive")
    if [[ ${actual%% *} != "$digest" ]]; then
      echo "pg_server.sh: archive bytes do not match sha256:$digest" >&2
      exit 1
    fi
    printf 'pg_server.sh: restoring verified archive sha256:%s\n' "$digest"
  fi
  mkdir -m 0700 -- "$data"
  "$runfiles/${PG_SNAPSHOT_TAR:?pg_server.sh: PG_SNAPSHOT_TAR is unset}" -xf "$archive" \
    --no-same-owner -C "$data"
  timing snapshot_restore "$began"
  # PostgreSQL would start, and then refuse each clone of the template.
  made_with=$(cat -- "$data/made-with-libc")
  here=$(LC_ALL=C getconf GNU_LIBC_VERSION)
  if [ "$made_with" != "$here" ]; then
    echo "pg_server.sh: the prepared database was made with $made_with, but this machine has $here, so PostgreSQL refuses to clone it: build the archive and run its tests on machines with one version (bazel/remote/README.md)" >&2
    exit 1
  fi
  # Every copy has the archive's system identifier, so testdb's connection slots go by the directory too.
  set -- -c "legion_test.snapshot_data_directory=$data" "$@"
else
  printf 'ci\n' >"$data.pwfile"
  if ! "$bin/initdb" -D "$data" -U postgres --pwfile="$data.pwfile" --auth-local=trust \
    --auth-host=scram-sha-256 -c dynamic_shared_memory_type=mmap \
    -E UTF8 --locale=en_US.utf8 --no-sync --no-instructions >>"$log" 2>&1; then
    echo "pg_server.sh: initdb failed; its output is above, or in ${log##*/}" >&2
    if [ "$log" != /dev/stderr ]; then
      tail -n 20 -- "$log" >&2
    fi
    exit 1
  fi
  timing initdb "$began"
fi

if [ -n "${INIT_SQL:-}" ]; then
  if ! "$bin/postgres" --single -D "$data" -c exit_on_error=on -c fsync=off template1 \
    <"$runfiles/$INIT_SQL" >>"$log" 2>&1; then
    echo "pg_server.sh: a statement of $INIT_SQL failed; its output is above, or in ${log##*/}" >&2
    if [ "$log" != /dev/stderr ]; then
      tail -n 20 -- "$log" >&2
    fi
    exit 1
  fi
fi

started=$(now_us)
printf '%s %s\n' "$server" "$started" >"$data.started"

exec "$bin/postgres" -D "$data" -p "$PORT" \
  -c listen_addresses=127.0.0.1 -c unix_socket_directories= \
  -c fsync=off -c full_page_writes=off -c synchronous_commit=off \
  -c max_connections=1255 -c max_prepared_transactions=10 -c shared_preload_libraries=pg_textsearch \
  -c pg_textsearch.compress_segments=off \
  -c backtrace_functions=ResourceOwnerEnlarge -c log_error_verbosity=verbose \
  "$@" >>"$log" 2>&1
