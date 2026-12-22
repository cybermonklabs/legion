# shellcheck shell=bash
# preview_postgres, which serve-pod.sh sources: the serving pod's Postgres, on loopback.
#
# A port-forward reaches each port the pod listens on, loopback ports included, and team accounts
# may port-forward to a serving pod. Postgres's superuser can run a command (COPY ... FROM PROGRAM)
# and read a file (pg_read_file), the tailnet token among them, so a TCP connection needs a
# password made here, which only the exported DATABASE_URL holds. The socket in the work
# directory, which no port reaches, stays trust.
#
# preview_postgres <bin dir> <work dir> <port> <log dir>: initdb in <work dir>/data, start the
# server on 127.0.0.1:<port> with its socket in <work dir>, create the database dispatch_preview,
# and export DATABASE_URL naming it with the password.
preview_postgres() {
  local bin=$1 work=$2 port=$3 logs=$4 password umask_was
  umask_was=$(umask)
  umask 077
  password=$(head -c 32 /dev/urandom | base64 | tr -dc 'A-Za-z0-9')
  printf '%s\n' "$password" > "$work/password"
  "$bin/initdb" -D "$work/data" --username postgres --auth-local=trust --auth-host=scram-sha-256 --pwfile="$work/password" --encoding=UTF8 --no-sync > "$logs/initdb.log"
  rm -f "$work/password"
  umask "$umask_was"
  "$bin/pg_ctl" -D "$work/data" -l "$logs/postgres.log" --wait --timeout 120 -o "-p $port -k $work -c listen_addresses=127.0.0.1 -c fsync=off -c synchronous_commit=off -c full_page_writes=off" start > /dev/null
  psql -X -q -v ON_ERROR_STOP=1 "postgres://postgres:$password@127.0.0.1:$port/postgres?sslmode=disable" -c 'create database dispatch_preview'
  export DATABASE_URL="postgres://postgres:$password@127.0.0.1:$port/dispatch_preview?sslmode=disable"
}
