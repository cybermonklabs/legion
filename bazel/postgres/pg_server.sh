#!/usr/bin/env bash
# The PostgreSQL 18 server of //bazel/postgres:server, :server_pg_stat, :server_bun and :server_counted (itest_service): a new
# cluster in $TEST_TMPDIR, serving the port svcinit assigned on 127.0.0.1 alone.
#
# Its settings match CI's job services (.github/scripts/postgres-service-settings.sh) and their
# image's defaults, except that the locale data comes from pinned runfiles: superuser postgres with
# the password ci, scram-sha-256 over TCP, UTF8 with en_US.utf8, no fsync, full-page writes or
# synchronous commit, 1055 connections, 10 prepared transactions, pg_textsearch preloaded and
# pg_textsearch.compress_segments=off. One more differs: initdb stores the password's SCRAM
# verifier at SCRAM_ITERATIONS iterations, one unless the service sets it (the default is 4096), so
# every connection still authenticates by SCRAM, and a wrong password is still refused, but a
# client's key derivation is one HMAC rather than 4096: under the race detector those cost a test
# package's connections about 40 s of CPU (server-auth.test.sh holds all three). Bun 1.4.4's SQL
# client refuses a verifier of fewer than 4,096 iterations (src/sql_jsc/postgres/PostgresSQLConnection.rs
# at bun-v1.4.4), so the service of a target whose tests hand its URL to Bun's SQL client, such as
# the pinned Oh My Pi, //bazel/postgres:server_bun, sets 4096. The last
# setting above is production's Cloud SQL flag too:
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
# (postgres-service-settings.sh). server-dsm.test.sh holds the setting and such a build.
#
# Usage: PORT=<port> POSTGRES=<runfiles path of bin/postgres> LOCALE_CTYPE=<runfiles path> [SCRAM_ITERATIONS=<n>]
#        [COUNTER_QEMU=<runfiles path of the counter's qemu-user> COUNTER_PLUGIN=<runfiles path of libinsnproc.so>] pg_server.sh [option...]
#   Each option goes on postgres' command line after the settings above, and a later -c wins
#   (server_pg_stat's -c shared_preload_libraries=pg_stat_statements,pg_textsearch -c max_connections=200).
#   initdb and pg_isready are the files beside bin/postgres. The runfiles are $RUNFILES_DIR's, which
#   svcinit sets, else $TEST_SRCDIR's.
#
# The log of initdb and of the server is $TEST_UNDECLARED_OUTPUTS_DIR/postgres-<port>.log when Bazel
# sets that directory, so the job's bazel-bep-* artifact keeps it, and this script's stderr
# otherwise. When the directory is set, this script appends the `initdb` line to its
# services-start.jsonl, one JSON object {"service", "part", "seconds", "pid", "server"} with the
# seconds initdb took and server 127.0.0.1:<port>. pid is this script's, taken over at exec.
# pg_ready.sh writes the `start` and `healthy` lines of the same server, from the time of the exec
# that this script leaves in pg-<port>.started beside the cluster.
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
# initdb imports `locale -a` into pg_collation. List only the locales this service declares:
# glibc's locale command otherwise enumerates the runner's locale archive even with LOCPATH set.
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
# A valid TZ prevents initdb from discovering the runner's /etc/localtime.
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

# A cluster of an earlier start on this port (svcinit restarts a service under ibazel) is replaced:
# initdb refuses a directory that is not empty. Its pg-<port>.started and pg_ready.sh's marker
# pg-<port>.timed go with it, so the new server's first passing check writes its own lines.
rm -rf -- "$data" "$data.started" "$data.timed" "$TEST_TMPDIR/postgres-server-counts"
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

# A counted server (COUNTER_QEMU and COUNTER_PLUGIN, //bazel/postgres:server_counted) runs under the
# counter's qemu-user with the insnproc plugin, which keeps each server process's instructions in
# $TEST_TMPDIR/postgres-server-counts, the file the test reads (LEGION_TEST_SERVER_COUNTS). Nothing
# in the background may add to a backend's work while a test counts it, so autovacuum is off, the
# writers sleep their longest, each backend does its own I/O (io_method=sync) and no query is
# compiled (jit=off). On x86_64 the server runs natively and keeps no counts: qemu-x86_64 7.2 kills
# PostgreSQL's backends with SIGSEGV at commit, and a test that reads the counts then fails, naming
# them not known.
run=("$bin/postgres")
counted=()
if [ -n "${COUNTER_QEMU:-}" ]; then
  if [ "$(uname -m)" = aarch64 ]; then
    run=("$runfiles/$COUNTER_QEMU" -U LD_LIBRARY_PATH -seed 1 -cpu max
      -plugin "$runfiles/$COUNTER_PLUGIN,counts=$TEST_TMPDIR/postgres-server-counts" -d plugin -D "$data.counter.log"
      "$bin/postgres")
    counted=(-c autovacuum=off -c io_method=sync -c bgwriter_delay=10000 -c bgwriter_lru_maxpages=0
      -c wal_writer_delay=10000 -c checkpoint_timeout=1d -c max_wal_size=64GB -c jit=off)
  else
    echo "pg_server.sh: on $(uname -m) the counted server runs natively and keeps no counts" >>"$log"
  fi
fi

started=$(now_us)
printf '%s %s\n' "$server" "$started" >"$data.started"

exec "${run[@]}" -D "$data" -p "$PORT" \
  -c listen_addresses=127.0.0.1 -c unix_socket_directories= \
  -c fsync=off -c full_page_writes=off -c synchronous_commit=off \
  -c max_connections=1055 -c max_prepared_transactions=10 -c shared_preload_libraries=pg_textsearch \
  -c pg_textsearch.compress_segments=off "${counted[@]}" \
  "$@" >>"$log" 2>&1
