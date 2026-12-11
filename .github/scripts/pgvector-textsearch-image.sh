#!/usr/bin/env bash
# Start the locally built candidate and query both extensions, without fetching an image.
set -euo pipefail
if [ "$#" -ne 1 ]; then
  echo 'usage: pgvector-textsearch-image.sh <local-candidate>' >&2
  exit 2
fi
candidate=$1
docker run --rm --pull=never --entrypoint bash "$candidate" -euo pipefail -c '
  scratch=$(mktemp -d)
  trap '\''gosu postgres pg_ctl -D "$scratch/data" -m immediate -w stop >/dev/null 2>&1 || true; rm -rf "$scratch"'\'' EXIT
  chown postgres:postgres "$scratch"
  gosu postgres initdb -D "$scratch/data" --auth=trust
  gosu postgres pg_ctl -D "$scratch/data" -l "$scratch/postgres.log" -o "-c listen_addresses= -k $scratch" -w start \
    || { cat "$scratch/postgres.log"; exit 1; }
  gosu postgres psql -X -v ON_ERROR_STOP=1 -h "$scratch" -d postgres \
    -c "CREATE EXTENSION vector" \
    -c "CREATE EXTENSION pg_textsearch" \
    -c "SELECT '\''[1,2,3]'\''::vector <-> '\''[1,2,4]'\''::vector AS distance" \
    -c "CREATE TABLE probe_documents (id integer PRIMARY KEY, content text)" \
    -c "INSERT INTO probe_documents VALUES (1, '\''PostgreSQL database system'\''), (2, '\''full text search'\'')" \
    -c "CREATE INDEX probe_documents_bm25 ON probe_documents USING bm25 (content) WITH (text_config='\''english'\'')" \
    -c "SELECT id FROM probe_documents ORDER BY content <@> '\''database system'\'' LIMIT 1" \
    -c "SELECT extname, extversion FROM pg_extension ORDER BY extname"
  gosu postgres pg_ctl -D "$scratch/data" -m fast -w stop
'
