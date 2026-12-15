#!/usr/bin/env bash
# //bazel/postgres:server keeps password authentication over TCP, by SCRAM, with every verifier
# stored at one iteration (pg_server.sh's scram_iterations=1): the host rule's method is
# scram-sha-256, the superuser's stored verifier names one iteration, so does that of a role made
# after initdb (the setting initdb writes into postgresql.conf), the password the service's URL
# names connects, and another is refused as a failed password. So a wrong password still fails,
# and a server that stored the default 4096 iterations, or trusted every host, fails this harness.
# Bun 1.4.4's SQL client refuses a verifier of fewer than 4,096 iterations
# (src/sql_jsc/postgres/PostgresSQLConnection.rs at bun-v1.4.4), so a Bun client of this server
# needs a role whose password was set under scram_iterations of 4,096 or more.
#
# The harness runs psql, the file beside bin/postgres in the runfiles (POSTGRES, as pg_server.sh
# finds initdb), against the service's URL (DISPATCH_TEST_DATABASE_URL).
set -euo pipefail
url=${DISPATCH_TEST_DATABASE_URL:?server-auth.test.sh: the postgres service gives DISPATCH_TEST_DATABASE_URL}
postgres=${POSTGRES:?server-auth.test.sh: POSTGRES names bin/postgres in the runfiles}
psql=
for candidate in "${RUNFILES_DIR:-}/$postgres" "${TEST_SRCDIR:-}/$postgres"; do
  if [ -x "$(dirname -- "$candidate")/psql" ]; then
    psql=$(dirname -- "$candidate")/psql
    break
  fi
done
[ -n "$psql" ] || { echo "server-auth.test.sh: no psql beside $postgres in the runfiles" >&2; exit 1; }

method=$("$psql" "$url" -Atqc "select auth_method from pg_hba_file_rules where type = 'host' order by rule_number limit 1")
if [ "$method" != scram-sha-256 ]; then
  echo "server-auth.test.sh: the first host rule's method is '$method', want scram-sha-256" >&2
  exit 1
fi
echo "the first host rule authenticates by scram-sha-256"

verifier=$("$psql" "$url" -Atqc "select rolpassword from pg_authid where rolname = 'postgres'")
case $verifier in
  'SCRAM-SHA-256$1:'*) echo "the superuser's stored verifier names one iteration" ;;
  *)
    echo "server-auth.test.sh: the superuser's stored verifier begins '${verifier%%:*}:', want 'SCRAM-SHA-256\$1:'" >&2
    exit 1
    ;;
esac

# A role made after initdb takes its verifier's iterations from postgresql.conf, where initdb's -c
# wrote scram_iterations=1.
later=$("$psql" "$url" -Atq -v ON_ERROR_STOP=1 \
  -c "create role server_auth_later login password 'later'" \
  -c "select rolpassword from pg_authid where rolname = 'server_auth_later'" \
  -c "drop role server_auth_later")
case $later in
  'SCRAM-SHA-256$1:'*) echo "a role made after initdb stores a verifier of one iteration" ;;
  *)
    echo "server-auth.test.sh: a role made after initdb stores a verifier beginning '${later%%:*}:', want 'SCRAM-SHA-256\$1:'" >&2
    exit 1
    ;;
esac

wrong=${url/:ci@/:wrong@}
if [ "$wrong" = "$url" ]; then
  echo "server-auth.test.sh: the service's URL names no password ci: $url" >&2
  exit 1
fi
if answer=$("$psql" "$wrong" -Atqc 'select 1' 2>&1); then
  echo "server-auth.test.sh: a wrong password connected and answered '$answer'" >&2
  exit 1
fi
case $answer in
  *'password authentication failed'*) echo "a wrong password is refused: password authentication failed" ;;
  *)
    echo "server-auth.test.sh: a wrong password failed, but not as a failed password: $answer" >&2
    exit 1
    ;;
esac
if [ "$("$psql" "$url" -Atqc 'select 1')" != 1 ]; then
  echo "server-auth.test.sh: the right password did not answer select 1" >&2
  exit 1
fi
echo "the right password connects"
