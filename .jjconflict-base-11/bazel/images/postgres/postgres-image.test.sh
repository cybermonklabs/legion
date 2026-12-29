#!/usr/bin/env bash
set -euo pipefail

layout=${TEST_SRCDIR:?}/$1
blob() {
  [[ $1 =~ ^sha256:[0-9a-f]{64}$ ]] || return 1
  printf '%s/blobs/sha256/%s\n' "$layout" "${1#sha256:}"
}
manifest=$(blob "$(jq -er '.manifests | select(length == 1) | .[0].digest' "$layout/index.json")")
config=$(blob "$(jq -er '.config.digest' "$manifest")")
layer=$(blob "$(jq -er '.layers[-1].digest' "$manifest")")
account=$(blob "$(jq -er '.layers[-2].digest' "$manifest")")
entrypoint=$(jq -er '.config.Entrypoint | select(length == 1) | .[0] | select(startswith("/usr/local/bin/"))' "$config")
command=$(jq -er '.config.Cmd | select(length == 1) | .[0]' "$config")

work=$(mktemp -d "${TEST_TMPDIR:?}/postgres-image.XXXXXXXX")
root=$work/root
mkdir "$root"
tar --no-same-owner -xf "$account" -C "$root"
tar --no-same-owner -xf "$layer" -C "$root"
postgres=$root/opt/legion-postgres
export PATH="$postgres/bin:$PATH" LOCPATH="$postgres/share/locale" LANG=en_US.utf8 TZ=UTC
export POSTGRES_INITDB_ARGS='--no-sync --auth=scram-sha-256'
export PGDATA=$work/data POSTGRES_USER=fixture POSTGRES_PASSWORD=fixture
[[ -x $root$entrypoint && -x $root/usr/local/bin/gosu && -x $postgres/bin/postgres ]]

# Capture the wrapper's real exec arguments without using absolute paths on the host.
bash -c 'exec() { printf "%s\0" "$@"; }; source "$@"' fixture "$root$entrypoint" "$command" > "$work/argv"
mapfile -d '' -t argv < "$work/argv"
[[ ${argv[0]} == /usr/local/bin/docker-entrypoint.sh && ${argv[1]} == postgres ]]
entry=$root${argv[0]}
[[ -x $entry ]]

if [[ ${2:-} == arbitrary-user ]]; then
  [[ $EUID != 0 ]]
  wrappers=("$root"/usr/lib/*/libnss_wrapper.so)
  [[ ${#wrappers[@]} == 1 && -s ${wrappers[0]} ]]
  : > "$work/passwd"
  : > "$work/group"
  export LD_PRELOAD=${wrappers[0]} NSS_WRAPPER_PASSWD=$work/passwd NSS_WRAPPER_GROUP=$work/group
  if getent passwd "$EUID"; then
    echo 'The arbitrary user unexpectedly has a passwd entry' >&2
    exit 1
  fi
  if initdb -D "$work/without-account" --no-sync > "$work/without-account.log" 2>&1; then
    echo 'initdb accepted a user without a passwd entry' >&2
    exit 1
  fi
  grep -F 'could not look up effective user ID' "$work/without-account.log"
  printf 'postgres:x:%s:%s:PostgreSQL:%s:/bin/false\n' "$EUID" "$(id -g)" "$PGDATA" > "$NSS_WRAPPER_PASSWD"
  printf 'postgres:x:%s:\n' "$(id -g)" > "$NSS_WRAPPER_GROUP"
else
  grep -q '^postgres:x:999:999:' "$root/etc/passwd"
  tar --numeric-owner -tvf "$account" | awk '
    $2 == "999/999" && $1 ~ /^drwx/ && $NF ~ /(^|\/)run\/postgresql\/?$/ { socket = 1 }
    $2 == "999/999" && $1 ~ /^drwx/ && $NF ~ /(^|\/)var\/lib\/postgresql\/?$/ { data = 1 }
    END { exit !(socket && data) }
  '
fi

bash -c 'source "$1"; docker_init_database_dir' fixture "$entry"
unset LD_PRELOAD NSS_WRAPPER_PASSWD NSS_WRAPPER_GROUP
# An abstract Unix socket keeps the native probe off TCP and avoids the path length limit.
socket=@legion-pg-$BASHPID-$RANDOM
printf -v options '%q ' "${argv[@]:2}" -c listen_addresses= -c "unix_socket_directories=$socket" -c shared_buffers=32MB
cleanup() {
  status=$?
  if ((status != 0)); then cat "$work/postgres.log" >&2 || true; fi
  if [[ -s $PGDATA/postmaster.pid ]]; then pg_ctl -D "$PGDATA" -m immediate -w stop >/dev/null; fi
}
trap cleanup EXIT
pg_ctl -D "$PGDATA" -l "$work/postgres.log" -o "$options" -w -t 15 start

if wrong=$(PGPASSWORD=wrong psql -Xw -h "$socket" -U fixture -d postgres -c 'SELECT 1' 2>&1); then
  echo 'PostgreSQL accepted the wrong password' >&2
  exit 1
fi
[[ $wrong == *'password authentication failed'* ]] || { printf '%s\n' "$wrong" >&2; exit 1; }
export PGPASSWORD=$POSTGRES_PASSWORD
createdb -w -h "$socket" -U fixture dispatch
psql=(psql -XwAt -v ON_ERROR_STOP=1 -h "$socket" -U fixture -d dispatch)
"${psql[@]}" <<'SQL'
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
[[ $actual == t ]] || { printf 'PostgreSQL fixture returned %s for the indexed document\n' "$actual" >&2; exit 1; }
