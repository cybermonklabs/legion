#!/usr/bin/env bash
set -euo pipefail

options=()
if [[ ${1:-} == arbitrary-user ]]; then
  options=(--user 32123:32123 --tmpfs '/var/lib/postgresql:uid=32123,gid=32123,mode=0700'
    --tmpfs '/run/postgresql:uid=32123,gid=32123,mode=0775')
fi
id=$(docker run --pull=never -d --network none --cpus 1 --memory 256m --shm-size 64m \
  "${options[@]}" -e POSTGRES_USER=fixture -e POSTGRES_PASSWORD=fixture -e POSTGRES_DB=dispatch \
  -e POSTGRES_INITDB_ARGS='--no-sync --auth-host=scram-sha-256' \
  "${POSTGRES_FIXTURE_IMAGE:?}" -c shared_buffers=32MB)
cleanup() {
  status=$?
  if ((status != 0)); then docker logs "$id" >&2 || true; fi
  docker rm -fv "$id" >/dev/null
}
trap cleanup EXIT

# A socket answers during initialization, before the entrypoint starts the TCP server.
ready_by=$((SECONDS + 30))
while ((SECONDS < ready_by)); do
  if docker exec "$id" pg_isready -q -h 127.0.0.1 -U fixture -d dispatch; then break; fi
  [[ $(docker inspect -f '{{.State.Running}}' "$id") == true ]] || exit 1
  sleep 0.1
done
docker exec "$id" pg_isready -q -h 127.0.0.1 -U fixture -d dispatch

if wrong=$(docker exec -e PGPASSWORD=wrong "$id" psql -Xw -h 127.0.0.1 -U fixture -d dispatch -c 'SELECT 1' 2>&1); then
  echo 'PostgreSQL accepted the wrong password' >&2
  exit 1
fi
[[ $wrong == *'password authentication failed'* ]] || { printf '%s\n' "$wrong" >&2; exit 1; }

psql=(docker exec -i -e PGPASSWORD=fixture "$id" psql -XwAt -v ON_ERROR_STOP=1 -U fixture -d dispatch)
"${psql[@]}" -h 127.0.0.1 <<'SQL'
CREATE EXTENSION vector;
CREATE EXTENSION pg_textsearch;
CREATE TABLE documents (title text, embedding vector(3));
CREATE INDEX documents_title_search ON documents USING bm25 (title) WITH (text_config='english');
INSERT INTO documents VALUES ('tested', '[1,2,3]'), ('unrelated', '[3,2,1]');
SQL

actual=$("${psql[@]}" -c "
  SELECT (title = 'tested' AND embedding <-> '[1,2,3]' = 0
          AND current_setting('server_version_num')::int / 10000 = 18)
    FROM documents ORDER BY title <@> to_bm25query('tested', 'documents_title_search') LIMIT 1")
[[ "$actual" == t ]] || { printf 'PostgreSQL fixture returned %s for the indexed document\n' "$actual" >&2; exit 1; }
