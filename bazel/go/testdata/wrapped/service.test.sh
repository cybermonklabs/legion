#!/usr/bin/env bash
set -euo pipefail

[ "${SERVICE_TEST_USER_ENV:-}" = kept ]
[ -n "${LEGION_DEADLINE_END:-}" ]
[ "${1:-}" = forwarded ]
dsn=${LEGION_TEST_PG_DSN:?service URL missing}
port=${dsn#*127.0.0.1:}
port=${port%%/*}
[[ $port =~ ^[0-9]+$ ]]
exec 3<>"/dev/tcp/127.0.0.1/$port"
