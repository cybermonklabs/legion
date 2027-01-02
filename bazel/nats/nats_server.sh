#!/usr/bin/env bash
set -euo pipefail

: "${NATS_SERVER:?nats_server.sh: NATS_SERVER names no runfiles path of nats-server}"
runfiles=${RUNFILES_DIR:-${TEST_SRCDIR:-}}
if [ -z "$runfiles" ]; then
  echo "nats_server.sh: neither RUNFILES_DIR nor TEST_SRCDIR is set, so nats-server is not found" >&2
  exit 2
fi
if [ "${NATS_JETSTREAM:-}" = 1 ]; then
  : "${TEST_TMPDIR:?nats_server.sh: TEST_TMPDIR is unset (svcinit and bazel test set it)}"
  store=$(mktemp -d "$TEST_TMPDIR/nats-jetstream.XXXXXX")
  set -- -js -sd "$store" "$@"
elif [ "${NATS_JETSTREAM:-}" = event-store ]; then
  : "${TEST_TMPDIR:?nats_server.sh: TEST_TMPDIR is unset (svcinit and bazel test set it)}"
  store=$(mktemp -d "$TEST_TMPDIR/nats-jetstream.XXXXXX")
  # testnats.LargeFileStoreLimit: the event store holds ENVOY_CI_EVENTS at its row's limit.
  printf 'jetstream { max_file_store: 1PB }\n' >"$store/nats.conf"
  set -- -js -sd "$store" -c "$store/nats.conf" "$@"
fi
exec "$runfiles/$NATS_SERVER" -a 127.0.0.1 "$@"
