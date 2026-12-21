#!/usr/bin/env bash
# Store the throwaway CI Postgres login's password with one SCRAM iteration to speed up
# new connections. The API race legs, envoy-go-alone, envoy-go-race-impossible and
# envoy-go-claim-model run this after their servers are ready.
# why: .github/ci-notes/ci-job-envoy-go-race-api.md#why-the-test-login-uses-one-scram-iteration
set -euo pipefail

if [[ $# != 1 || -z $1 || $1 == -* ]]; then
  echo '::error::Usage: postgres-scram-one-iteration.sh <container id or name>' >&2
  exit 1
fi
container=$1

# SET must share a session with ALTER ROLE. It does not change the default for other sessions.
if ! stored=$(docker exec "$container" psql -U postgres -XqAt -w -v ON_ERROR_STOP=1 \
  -c 'set scram_iterations = 1' \
  -c "alter role postgres password 'ci'" \
  -c "select rolpassword like 'SCRAM-SHA-256\$1:%' from pg_authid where rolname = 'postgres'"); then
  echo "::error::$container: could not set and verify the postgres role's CI password" >&2
  exit 1
fi
if [[ $stored != t ]]; then
  echo "::error::$container: expected a one-iteration SCRAM-SHA-256 password for the postgres role (expected t, got ${stored:-no answer})" >&2
  exit 1
fi
printf '%s: postgres role has a one-iteration SCRAM-SHA-256 password: %s\n' "$container" "$stored"
