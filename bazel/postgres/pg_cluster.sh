#!/usr/bin/env bash
set -euo pipefail

if [ "$#" -ne 7 ]; then
  echo "usage: pg_cluster.sh <out archive> <pg_server> <runfiles path of bin/postgres> <runfiles path of C.utf8/LC_CTYPE> <url variable> <writer> <tar>" >&2
  exit 2
fi
out=$1
pg_server=$2
postgres=$3
locale_ctype=$4
url_variable=$5
writer=$6
tar=$7
runfiles=$PWD/$pg_server.runfiles
bin=$(dirname "$runfiles/$postgres")
port=5432

work=$(mktemp -d /tmp/pg-cluster.XXXXXX)
server=
cleanup() {
  if [ -n "$server" ]; then
    kill -KILL "$server" 2>/dev/null || true
  fi
  rm -rf -- "$work"
}
trap cleanup EXIT

TEST_TMPDIR=$work PORT=$port POSTGRES=$postgres LOCALE_CTYPE=$locale_ctype RUNFILES_DIR=$runfiles \
  "$pg_server" -c listen_addresses= -c "unix_socket_directories=$work" 2>"$work/server.log" &
server=$!
until "$bin/pg_isready" -q -h "$work" -p "$port" -U postgres; do
  if ! kill -0 "$server" 2>/dev/null; then
    server=
    echo "pg_cluster.sh: the server stopped before it answered; its output:" >&2
    cat -- "$work/server.log" >&2
    exit 1
  fi
  sleep 0.1
done

if ! env TMPDIR="$work" "$url_variable=postgres://postgres@localhost:1/postgres?host=$work&port=$port" "$writer"; then
  echo "pg_cluster.sh: the writer $writer failed; the server's output:" >&2
  cat -- "$work/server.log" >&2
  exit 1
fi

psql=("$bin/psql" -X -q -v ON_ERROR_STOP=1 -h "$work" -p "$port" -U postgres -d postgres)
check=$("${psql[@]}" -At -c "select count(*),
  count(*) filter (where datconnlimit = -2 or datallowconn),
  coalesce(string_agg(datname, ' ' order by datname), 'none')
  from pg_database where datname not in ('postgres', 'template0', 'template1')")
IFS='|' read -r written unfinished names <<<"$check"
if [ "$written" = 0 ] || [ "$unfinished" != 0 ]; then
  echo "pg_cluster.sh: the writer $writer exited 0, but the cluster needs at least one database the writer made, each valid and closed to connections, and holds: $names ($unfinished of them invalid or open); the server's output:" >&2
  cat -- "$work/server.log" >&2
  exit 1
fi

"${psql[@]}" -At -c "select format('alter system set %s = %L;', name, setting) from pg_settings
  where source = 'command line' and name not in ('port', 'listen_addresses', 'unix_socket_directories')" |
  "${psql[@]}" -f -

kill -INT "$server"
wait "$server"
server=
"$tar" -cf - -C "$work/pg-$port" . >"$out"
