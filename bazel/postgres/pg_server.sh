#!/usr/bin/env bash
# The PostgreSQL 18 server of //bazel/postgres:server, :server_pg_stat and :server_bun (itest_service): a new
# cluster copied from a Bazel-built archive into $TEST_TMPDIR, serving the port svcinit assigned
# on 127.0.0.1 alone. Direct callers without an archive initialize their own cluster.
#
# Its settings match CI's job services (.github/scripts/postgres-service-settings.sh) and their
# image's defaults, except that the locale data comes from pinned runfiles: superuser postgres with
# the password ci, scram-sha-256 over TCP, UTF8 with en_US.utf8, no fsync, full-page writes or
# synchronous commit, 1255 connections, 10 prepared transactions, pg_textsearch preloaded and
# pg_textsearch.compress_segments=off. The default template stores a one-iteration SCRAM verifier
# for the test password, so clients still authenticate by SCRAM but spend less CPU deriving the
# key when running under the race detector. The Bun template uses 4096 iterations because Bun's SQL
# client refuses fewer. The compression setting is also a production Cloud SQL flag:
# pg_textsearch 1.5.1, the archive's, cannot read a compressed posting block near a segment's end,
# and an index holding one refuses every read until REINDEX (timescale/pg_textsearch#584, fixed in
# 1.6.0). The server listens on no Unix socket: a socket's path must fit in 108 bytes, and Bazel's
# $TEST_TMPDIR is longer than that inside a sandbox.
#
# The cluster keeps its dynamic shared memory, the segments of parallel workers among them, in files
# of its own directory (dynamic_shared_memory_type=mmap) rather than in /dev/shm (the default,
# posix): initdb runs with the setting and writes it into postgresql.conf, which the server reads,
# though initdb's log still names the posix it would have chosen. /dev/shm is the host's, and a
# Kubernetes container's is 64 MiB: a parallel HNSW build at the default maintenance_work_mem asks
# for one segment of 61 MiB, which fits beside an idle server's own segments (1.2 MiB) with 1.5 MiB
# to spare, and fails with "could not resize shared memory segment" (SQLSTATE 53100) once the
# server holds more there. CI's services keep posix, with a 1 GiB /dev/shm
# (postgres-service-settings.sh).
#
# Usage: PORT=<port> POSTGRES=<runfiles path> LOCALE_CTYPE=<runfiles path> pg_server.sh [option...]
#   PG_CLUSTER_TEMPLATE, when set, names a runfiles archive to copy. Otherwise SCRAM_ITERATIONS
#   (default 1) sets the verifier cost for a fresh initdb.
#   Each option goes on postgres' command line after the settings above, and a later -c wins
#   (server_pg_stat's -c shared_preload_libraries=pg_stat_statements,pg_textsearch -c max_connections=200).
#   initdb and pg_isready are the files beside bin/postgres. The runfiles are $RUNFILES_DIR's, which
#   svcinit sets, else $TEST_SRCDIR's.
#
# The log of initdb and of the server is $TEST_UNDECLARED_OUTPUTS_DIR/postgres-<port>.log when Bazel
# sets that directory, so the job's bazel-bep-* artifact keeps it, and this script's stderr
# otherwise. When the directory is set, this script appends a `copy` or `initdb` line to its
# services-start.jsonl, one JSON object {"service", "part", "seconds", "pid", "server"} with the
# setup time and server 127.0.0.1:<port>. pid is this script's, taken over at exec.
# pg_ready.sh writes the `start` and `healthy` lines of the same server, from the time of the exec
# that this script leaves in pg-<port>.started beside the cluster.
set -euo pipefail

configure_environment() {
  local locale_ctype=$1 locale category
  case $locale_ctype in
    */C.utf8/LC_CTYPE) export LOCPATH="${locale_ctype%/C.utf8/LC_CTYPE}" ;;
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
  # A valid TZ prevents initdb from discovering the runner's /etc/localtime.
  if [ ! -r "$bin/../share/timezone/UTC" ]; then
    echo "pg_server.sh: the pinned server has no UTC timezone" >&2
    exit 1
  fi
  export TZ=UTC
}

initialize_cluster() (
  local data=$1 iterations=$2 work
  work=$(mktemp -d -- "$data.initdb.XXXXXX") || exit
  trap 'rm -rf -- "$work"' EXIT
  # initdb imports `locale -a` into pg_collation. glibc's locale command otherwise enumerates
  # the runner's locale archive even with LOCPATH set.
  # shellcheck disable=SC2016 # The generated script reads its own arguments.
  printf '%s\n' '#!/bin/sh' \
    '[ "$#" -eq 1 ] && [ "$1" = "-a" ] || exit 2' \
    "printf '%s\\n' C C.utf8 en_US.utf8 POSIX" >"$work/locale" || exit
  chmod 0555 "$work/locale" || exit
  if [[ "$("$work/locale" -a)" != $'C\nC.utf8\nen_US.utf8\nPOSIX' ]]; then
    echo "pg_server.sh: cannot enumerate the pinned locales" >&2
    exit 1
  fi
  printf 'ci\n' >"$work/password" || exit
  PATH="$work:$PATH" "$bin/initdb" -D "$data" -U postgres --pwfile="$work/password" \
    --auth-local=trust --auth-host=scram-sha-256 -c scram_iterations="$iterations" \
    -c dynamic_shared_memory_type=mmap -E UTF8 --locale=en_US.utf8 --no-sync --no-instructions
)

# The build action passes execroot-relative paths into the same initializer used by direct
# callers. Archive the contents of PGDATA, including its empty directories and its modes.
if [[ "${1:-}" == --prepare-template ]]; then
  bin="$PWD/${2%/*}"
  configure_environment "$PWD/$3"
  # initdb starts a backend in PGDATA; its locale helper needs an absolute PATH entry.
  output="$PWD/$4"
  work=$(mktemp -d -- "$output.tmp.XXXXXX")
  trap 'rm -rf -- "$work"' EXIT
  initialize_cluster "$work/pgdata" "$5"
  settings="$work/pgdata/postgresql.conf"
  profile=other
  if grep -Eq '^max_connections = 100[[:space:]]' "$settings" &&
    grep -Eq '^autovacuum_worker_slots = 16[[:space:]]' "$settings" &&
    grep -Eq '^shared_buffers = 128MB[[:space:]]' "$settings"; then
    profile=default
  fi
  printf 'v1\n%s\n%s\n' "$(getconf GNU_LIBC_VERSION)" "$profile" >"$work/template.meta"
  TAR_OPTIONS='' tar --owner=0 --group=0 --numeric-owner -cf "$output" \
    -C "$work" template.meta -C "$work/pgdata" .
  exit
fi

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
bin="$runfiles/${POSTGRES%/*}"
configure_environment "$runfiles/$LOCALE_CTYPE"
data=$TEST_TMPDIR/pg-$PORT
server=$$

if [ -n "${TEST_UNDECLARED_OUTPUTS_DIR:-}" ]; then
  log=$TEST_UNDECLARED_OUTPUTS_DIR/postgres-$PORT.log
else
  log=/dev/stderr
fi

# The wall clock in microseconds.
now_us() {
  local now=$EPOCHREALTIME
  echo "${now/[.,]/}"
}

# timing <part> <start in microseconds>: the line of one part, from its start to now.
timing() {
  [ -n "${TEST_UNDECLARED_OUTPUTS_DIR:-}" ] || return 0
  local us=$(($(now_us) - $2))
  printf '{"service":"postgres","part":"%s","seconds":%d.%06d,"pid":%d,"server":"127.0.0.1:%s"}\n' \
    "$1" $((us / 1000000)) $((us % 1000000)) "$server" "$PORT" \
    >>"$TEST_UNDECLARED_OUTPUTS_DIR/services-start.jsonl"
}

template_matches() (
  local archive=$1 metadata libc
  metadata=$(TAR_OPTIONS='' tar -xOf "$archive" --occurrence=1 template.meta) || exit
  libc=$(getconf GNU_LIBC_VERSION) || exit
  [[ -n "$libc" && "$metadata" == $'v1\n'"$libc"$'\ndefault' ]] || exit 1
)

# Run the two highest sizing attempts from PostgreSQL 18 initdb's test_config_settings.
# The check expects PostgreSQL's subdirectories but does not start a server.
template_fits() {
  local buffers
  for buffers in 1000 16384; do
    "$bin/postgres" --check -D "$data" -F -c log_checkpoints=false \
      -c max_connections=100 -c autovacuum_worker_slots=16 -c shared_buffers="$buffers" \
      -c dynamic_shared_memory_type=mmap -c scram_iterations="$scram_iterations" || return
  done
}

# On restart the new server needs a fresh cluster and fresh timing markers.
rm -rf -- "$data" "$data.started" "$data.timed"
began=$(now_us)
archive="$runfiles/${PG_CLUSTER_TEMPLATE:-}"
copied=false
if [ -n "${PG_CLUSTER_TEMPLATE:-}" ] && template_matches "$archive" >>"$log" 2>&1; then
  mkdir -m 0700 -- "$data"
  # Never start postgres on a runfiles symlink or share writable files between tests.
  if ! TAR_OPTIONS='' tar -xf "$archive" --exclude=template.meta --no-same-owner --same-permissions -C "$data" >>"$log" 2>&1; then
    echo "pg_server.sh: could not extract $archive into $data; see $log" >&2
    exit 1
  fi
  if template_fits >>"$log" 2>&1; then
    timing copy "$began"
    copied=true
  else
    rm -rf -- "$data"
  fi
fi
if ! "$copied"; then
  if [ -n "${PG_CLUSTER_TEMPLATE:-}" ]; then
    echo "pg_server.sh: cluster template is not compatible with this worker; running initdb" >>"$log"
  fi
  if ! initialize_cluster "$data" "$scram_iterations" >>"$log" 2>&1; then
    echo "pg_server.sh: initdb failed; its output is above, or in $log" >&2
    if [ "$log" != /dev/stderr ]; then
      tail -n 20 -- "$log" >&2
    fi
    exit 1
  fi
  timing initdb "$began"
fi

started=$(now_us)
printf '%s %s\n' "$server" "$started" >"$data.started"

exec "$bin/postgres" -D "$data" -p "$PORT" \
  -c listen_addresses=127.0.0.1 -c unix_socket_directories= \
  -c fsync=off -c full_page_writes=off -c synchronous_commit=off \
  -c max_connections=1255 -c max_prepared_transactions=10 -c shared_preload_libraries=pg_textsearch \
  -c pg_textsearch.compress_segments=off \
  "$@" >>"$log" 2>&1
