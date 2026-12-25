#!/usr/bin/env bash
set -euo pipefail

[ "${SERVICE_TEST_USER_ENV:-}" = kept ]
case "${1:-}" in
  timed) [ -n "${LEGION_DEADLINE_END:-}" ] ;;
  untimed) [ -z "${LEGION_DEADLINE_END:-}" ] ;;
  *) exit 2 ;;
esac
[ "${2:-}" = forwarded ]
dsn=${LEGION_TEST_PG_DSN:?service URL missing}
[ "${DISPATCH_TEST_DATABASE_URL:?Dispatch service URL missing}" = "$dsn" ]
[ "${BROKER_TEST_DATABASE_URL:?broker service URL missing}" = "$dsn" ]
port=${dsn#*127.0.0.1:}
port=${port%%/*}
[[ $port =~ ^[0-9]+$ ]]
exec 3<>"/dev/tcp/127.0.0.1/$port"
