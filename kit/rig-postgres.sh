#!/usr/bin/env bash
# Row 113's harness for scripts/e2e/lib/rig-services.sh's start_docker_postgres, the Postgres of
# single-node-acceptance.sh and of tmux-deployment.sh's docker path, which no CI job or Bazel target
# runs. It sources the checkout's lib/rig.sh and lib/rig-services.sh with the names they read,
# starts the run's Postgres with start_docker_postgres, connects once to pg_url as the run's own
# clients do, with Bun's SQL (`select 1`), and removes its container however it ends.
# A start that publishes 5432 on a host port Docker chooses meets the forcing's held ports and is
# refused through Docker's allocator; a start that publishes nothing makes no walk.
# Usage: rig-postgres.sh <checkout>
set -euo pipefail

[ $# = 1 ] || { echo "usage: rig-postgres.sh <checkout>" >&2; exit 2; }
root=$(cd "$1" && pwd)
[ -r "$root/scripts/e2e/lib/rig-services.sh" ] || { echo "rig-postgres.sh: $root holds no scripts/e2e/lib/rig-services.sh" >&2; exit 2; }
command -v bun >/dev/null || { echo "rig-postgres.sh: no bun on PATH to connect with" >&2; exit 2; }

# The names lib/rig.sh and start_docker_postgres read (lib/rig.sh's header): the checkout, a work
# and an evidence directory of the run's own, an empty timeout hook, note and fail; the container's
# name; and the password file the start writes into the container's env file.
work=$(mktemp -d "${RUNNER_TEMP:-${TMPDIR:-/tmp}}/row113-rig-postgres.XXXXXX")
evidence=$work/evidence
pg_container=row113-rig-postgres-$$
# shellcheck disable=SC2034 # lib/rig.sh and start_docker_postgres read and set these
timeout_hook='' rig_postgres_id='' rig_postgres_creating='' pg_url=''
mkdir -p "$evidence/logs"
note() { printf 'rig-postgres: %s\n' "$*"; }
fail() {
  printf 'rig-postgres: FAIL: %s\n' "$*" >&2
  exit 1
}
cleanup() {
  docker rm -f -v "$pg_container" >/dev/null 2>&1 || true
  rm -rf "$work"
}
trap cleanup EXIT

# shellcheck source=/dev/null # the checkout's own copy, which differs by arm
. "$root/scripts/e2e/lib/rig.sh"
# shellcheck source=/dev/null # the checkout's own copy, which differs by arm
. "$root/scripts/e2e/lib/rig-services.sh"

(umask 077 && head -c 24 /dev/urandom | od -An -tx1 | tr -d ' \n' >"$work/postgres-password")
start_docker_postgres
note "Postgres $rig_postgres_id: pg_url names ${pg_url##*@}"
# The DSN, which holds the password, reaches Bun through its environment, not its arguments.
# shellcheck disable=SC2016 # the template literal is JavaScript's
ROW113_PG_DSN="$pg_url/legion?sslmode=disable" timeout 60 bun -e '
const sql = new Bun.SQL(process.env.ROW113_PG_DSN);
try {
  const [row] = await sql`select 1 as one`;
  if (row?.one !== 1) throw new Error(`select 1 answered ${JSON.stringify(row)}`);
} finally {
  await sql.close();
}' || fail "Bun's SQL could not run select 1 on the legion database at ${pg_url##*@}"
note "select 1 on the legion database at ${pg_url##*@} answered 1"
