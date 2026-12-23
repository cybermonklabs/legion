#!/usr/bin/env bash
# The NATS server of //bazel/nats:server and :server_jetstream (itest_service), on 127.0.0.1 alone,
# with the client port and the HTTP monitoring port svcinit assigned and no users:
# - :server, nats-server 2.15.4 with no JetStream, as CI's jobs run their NATS service for the Bun
#   suites that read LEGION_TEST_NATS_URL, and as that image's default configuration has it. Its
#   cluster port, which that configuration also opens, is left off: no test routes to it.
# - :server_jetstream, nats-server 2.15.4 with JetStream (NATS_JETSTREAM=1), its store a new
#   directory in $TEST_TMPDIR: the pool of the daemon's NATS fixture for a target that names it
#   (packages/daemon/internal/testnats, which empties it for each test).
# - :server_event_store uses the same JetStream binary with a 1 TiB file store limit, for
#   the event store's CI stream's 101,265 MiB reservation.
#
# Usage: NATS_SERVER=<runfiles path> [NATS_JETSTREAM=1] nats_server.sh -p <client port> -m <monitor port>
#   The itest_service passes the two ports svcinit assigned. The runfiles are $RUNFILES_DIR's,
#   which svcinit sets, else $TEST_SRCDIR's. The server logs to its standard error, which svcinit
#   keeps with the test's log.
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
  printf 'jetstream { max_file_store: 1TB }\n' >"$store/nats.conf"
  set -- -js -sd "$store" -c "$store/nats.conf" "$@"
fi
exec "$runfiles/$NATS_SERVER" -a 127.0.0.1 "$@"
