#!/usr/bin/env bash
set -euo pipefail

: "${MOTO_RUNTIME:?moto_server.sh: MOTO_RUNTIME names no runfiles path of the moto runtime}"
: "${MOTO_PYTHON:?moto_server.sh: MOTO_PYTHON names no interpreter of the moto runtime}"
runfiles=${RUNFILES_DIR:-${TEST_SRCDIR:-}}
if [ -z "$runfiles" ]; then
  echo "moto_server.sh: neither RUNFILES_DIR nor TEST_SRCDIR is set, so the moto runtime is not found" >&2
  exit 2
fi
exec "$runfiles/$MOTO_RUNTIME/bin/$MOTO_PYTHON" -I -B -m moto.server "$@"
