#!/usr/bin/env bash
# svcinit starts the test only after this check accepts TCP connections, verifies the live
# process identity and reads back the required database settings and archive extensions.
# Existing services-start.jsonl timing rows stay unchanged; services-lifecycle.jsonl also
# records settings and readiness, including when only TEST_TMPDIR is available.
#
# Usage: pg_ready.sh <port> <runfiles path of the archive's bin/pg_isready>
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
# shellcheck source=scripts/e2e/lib/process-tree.sh
source "$runfiles/_main/scripts/e2e/lib/process-tree.sh"

"$runfiles/$2" -h 127.0.0.1 -p "$port" -U postgres
now=$EPOCHREALTIME

cluster=${TEST_TMPDIR:?pg_ready.sh: TEST_TMPDIR is unset (svcinit and bazel test set it)}/pg-$port
if ! read -r server started <"$cluster.started"; then
  echo "pg_ready.sh: a server answers on port $port, and pg_server.sh wrote no $cluster.started" >&2
  exit 1
fi
receipt=$cluster.receipt.json
incarnation=$(jq -er .incarnation "$receipt")
incarnation_pid "$incarnation" >/dev/null
bin=$(dirname "$runfiles/$2")
# -X refuses user psql startup files. Explicit hostaddr/password/SSL settings keep caller
# libpq defaults from redirecting this readiness connection to another server.
settings=$(PGHOSTADDR=127.0.0.1 PGPASSWORD=ci PGCONNECT_TIMEOUT=2 PGSSLMODE=disable PGOPTIONS= \
  "$bin/psql" -X -w -h 127.0.0.1 -p "$port" -U postgres -d postgres -At -v ON_ERROR_STOP=1 -c "
SELECT json_build_object(
  'encoding', current_setting('server_encoding'),
  'collation', d.datcollate,
  'ctype', d.datctype,
  'max_connections', current_setting('max_connections')::integer,
  'shared_preload_libraries', current_setting('shared_preload_libraries'),
  'pg_textsearch_compress_segments', current_setting('pg_textsearch.compress_segments'),
  'icu_available', EXISTS (SELECT FROM pg_collation WHERE collprovider = 'i'),
  'extensions', (SELECT json_object_agg(name, default_version)
                 FROM pg_available_extensions WHERE name IN ('vector', 'pg_textsearch')))
FROM pg_database AS d WHERE d.datname = current_database();")
if ! jq -e --slurpfile expected "$cluster.expected.json" '
  def libraries: split(",") | map(gsub("[[:space:]]"; "")) | sort;
  .encoding == "UTF8" and .collation == "en_US.utf8" and .ctype == "en_US.utf8"
  and .max_connections == $expected[0].max_connections
  and ((.shared_preload_libraries | libraries) == ($expected[0].shared_preload_libraries | libraries))
  and .pg_textsearch_compress_segments == $expected[0].pg_textsearch_compress_segments
  and .icu_available == true
  and (.extensions.vector | type == "string")
  and (.extensions.pg_textsearch | type == "string")
' <<<"$settings" >/dev/null; then
  echo "pg_ready.sh: owned PostgreSQL settings differ from the required setup: $settings" >&2
  exit 1
fi
# Only the first pass writes: svcinit's control API can run the check again later. A pass that
# cannot write the lines gives the claim back and fails, so the next pass, svcinit's first success,
# writes them.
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
receipt_dir=${TEST_UNDECLARED_OUTPUTS_DIR:-$TEST_TMPDIR}
if ! jq -c --argjson settings "$settings" \
  '. + {part:"healthy",readiness:"passed",settings:$settings}' "$receipt" \
  >>"$receipt_dir/services-lifecycle.jsonl"; then
  rm -f -- "$marker"
  echo "pg_ready.sh: cannot append the settings/readiness receipt" >&2
  exit 1
fi
if [ -n "${TEST_UNDECLARED_OUTPUTS_DIR:-}" ]; then
  jsonl=$TEST_UNDECLARED_OUTPUTS_DIR/services-start.jsonl
  if ! printf '{"service":"postgres","part":"%s","seconds":%s,"pid":%d,"server":"127.0.0.1:%s"}\n' \
    start "$seconds" "$server" "$port" healthy "$seconds" "$server" "$port" >>"$jsonl"; then
    rm -f -- "$marker"
    echo "pg_ready.sh: cannot append the start and healthy lines to $jsonl" >&2
    exit 1
  fi
fi
