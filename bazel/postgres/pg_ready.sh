#!/bin/sh
# shellcheck shell=bash
legion_runfiles=${RUNFILES_DIR:-${TEST_SRCDIR:-$0.runfiles}}
if [ -n "${TEST_SRCDIR:-}${RUNFILES_DIR:-}${TEST_TARGET:-}${RUNFILES_MANIFEST_FILE:-}" ] || [ -d "$legion_runfiles" ]; then
  # shellcheck source=/dev/null
  . "$legion_runfiles/_main/bazel/sh/runtime.sh" || exit
  legion_bash_bootstrap "$@"
elif [ -z "${BASH_VERSION:-}" ] || [ "${BASH##*/}" = sh ]; then
  exec bash "$0" "$@"
fi
set -euo pipefail

if [ "$#" -ne 2 ]; then
  echo "usage: pg_ready.sh <port> <runfiles path of pg_isready>" >&2
  exit 2
fi
port=$1
runfiles=${RUNFILES_DIR:-${TEST_SRCDIR:-}}
if [ -z "$runfiles" ]; then
  echo "pg_ready.sh: neither RUNFILES_DIR nor TEST_SRCDIR is set, so pg_isready is not found" >&2
  exit 2
fi

"$runfiles/$2" -h 127.0.0.1 -p "$port" -U postgres
now=$EPOCHREALTIME

[ -n "${TEST_UNDECLARED_OUTPUTS_DIR:-}" ] || exit 0
cluster=${TEST_TMPDIR:?pg_ready.sh: TEST_TMPDIR is unset (svcinit and bazel test set it)}/pg-$port
if ! read -r server started <"$cluster.started"; then
  echo "pg_ready.sh: a server answers on port $port, and pg_server.sh wrote no $cluster.started" >&2
  exit 1
fi
marker=$cluster.timed
if ! (set -o noclobber && : >"$marker") 2>/dev/null; then
  if [ -e "$marker" ]; then
    exit 0
  fi
  echo "pg_ready.sh: cannot create $marker" >&2
  exit 1
fi
us=$((${now/[.,]/} - started))
printf -v seconds '%d.%06d' $((us / 1000000)) $((us % 1000000))
jsonl=$TEST_UNDECLARED_OUTPUTS_DIR/services-start.jsonl
if ! printf '{"service":"postgres","part":"%s","seconds":%s,"pid":%d,"server":"127.0.0.1:%s"}\n' \
  start "$seconds" "$server" "$port" healthy "$seconds" "$server" "$port" >>"$jsonl"; then
  rm -f -- "$marker"
  echo "pg_ready.sh: cannot append the start and healthy lines to $jsonl" >&2
  exit 1
fi
