#!/usr/bin/env bash
# The smoke job's abort of one backend, with a division error before it (INFRA-7577, T1d).
#
# Usage: smoke-abort.sh <container> <dir>
#
#   container  the service container id (${{ job.services.postgres.id }})
#   dir        where the files go (created when missing)
#
# In one psql session, held open in the container through a coprocess, it sends
#   set backtrace_functions = 'int4div';  select 1/0;  select pg_backend_pid();
# and keeps the pid the last statement printed (<dir>/backend-pid). Then, with the session still open:
#   1. diag-log.sh captures the server log to <dir>/pg-before.log and scans it
#   2. `docker exec <id> sh -c 'kill -ABRT <pid>'` aborts that backend (the image has no kill binary, so sh's kill runs)
#   3. it waits until the server logs `ready to accept connections` again and answers a query
#   4. diag-log.sh captures the server log to <dir>/pg-after.log and scans it
# The kernel writes the backend's core to its working directory, $PGDATA, as core.<pid>.
set -euo pipefail

container=${1:?the service container id}
dir=${2:?the directory for the files}

here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
mkdir -p "$dir"

# How many times the server has logged that it accepts connections.
ready_count() {
  docker logs "$container" 2>&1 | grep -c 'database system is ready to accept connections' || true
}

coproc PSQL { docker exec -i "$container" psql -X -q -At -U postgres -d postgres 2>&1; }
printf '%s\n' "set backtrace_functions = 'int4div';" "select 1/0;" "select pg_backend_pid();" >&"${PSQL[1]}"

pid=
output=
while IFS= read -r -t 60 line <&"${PSQL[0]}"; do
  echo "smoke-abort: psql: ${line}"
  output+=$line$'\n'
  case "$line" in
    '' | *[!0-9]*) ;;
    *)
      pid=$line
      break
      ;;
  esac
done
[ -n "$pid" ] || {
  echo "smoke-abort: the session printed no backend pid" >&2
  exit 1
}
case "$output" in
  *"division by zero"*) ;;
  *)
    echo "smoke-abort: the session did not report the division error" >&2
    exit 1
    ;;
esac
echo "$pid" >"$dir/backend-pid"

"$here/diag-log.sh" "$container" "$dir/pg-before.log"
before=$(ready_count)

echo "smoke-abort: kill -ABRT ${pid}, with the session still open"
docker exec "$container" sh -c 'kill -ABRT "$1"' _ "$pid"

deadline=$((SECONDS + 180))
until [ "$(ready_count)" -gt "$before" ] && docker exec "$container" psql -U postgres -Atc 'select 1' >/dev/null 2>&1; do
  if [ "$SECONDS" -ge "$deadline" ]; then
    echo "smoke-abort: the server did not accept connections again within 180 s" >&2
    exit 1
  fi
  sleep 1
done
echo "smoke-abort: the server accepts connections again"

"$here/diag-log.sh" "$container" "$dir/pg-after.log"

# The aborted backend's session is gone: close the client's input and end the client.
psql_input=${PSQL[1]}
exec {psql_input}>&-
kill "$PSQL_PID" 2>/dev/null || true
wait "$PSQL_PID" 2>/dev/null || true
