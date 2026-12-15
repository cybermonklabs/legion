#!/usr/bin/env bash
# The NATS server of //bazel/nats:server (itest_service): nats-server 2.15.1, the release of the
# NATS service CI's jobs ran for the Bun suites that read LEGION_TEST_NATS_URL, on 127.0.0.1 alone,
# with that service's settings: the client port and the HTTP monitoring port, no JetStream and no
# users, as the image's default configuration has them. Its cluster port, which that configuration
# also opens, is left off: no test routes to it.
#
# Usage: NATS_SERVER=<runfiles path> nats_server.sh -p <client port> -m <monitor port>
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
exec "$runfiles/$NATS_SERVER" -a 127.0.0.1 "$@"
