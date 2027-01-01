#!/usr/bin/env bash
# Usage: scripts/test-clickhouse.sh COMMAND [ARG...]
#
# Runs COMMAND in packages/activity against a private ClickHouse server, then stops the server and
# removes its data. The server takes the repository's test server config (bazel/clickhouse/config.xml
# and users.xml, the files //bazel/clickhouse:server starts from), so a local run and a Bazel run read
# one config. That config sets memory_worker_use_cgroup to 0: without it the server counts the
# memory of its whole cgroup, which in a shared container holds every other process, against its
# own limit, and refuses each query with code 241 (MEMORY_LIMIT_EXCEEDED).
# COMMAND sees ACTIVITY_TEST_CLICKHOUSE_URL and ACTIVITY_TEST_STORE_URL set to the server's HTTP URL,
# with the `transcripts` database the store-fixture cases need. CLICKHOUSE names the clickhouse binary
# (the one on PATH by default); CLICKHOUSE_MEMORY is the server's limit in bytes (4 GB by default).
# Example: scripts/test-clickhouse.sh bun test server/surfaces/experiment/grades.clickhouse.test.ts
set -euo pipefail
if (($# == 0)); then
  echo "usage: $0 COMMAND [ARG...]" >&2
  exit 2
fi
package=$(cd -- "$(dirname -- "$0")/.." && pwd)
config=$package/../../bazel/clickhouse
clickhouse=${CLICKHOUSE:-$(command -v clickhouse || true)}
if [[ -z $clickhouse ]]; then
  echo "$0: no clickhouse on PATH: put it there, or set CLICKHOUSE to its path" >&2
  exit 2
fi
if [[ ! -x $clickhouse ]]; then
  echo "$0: $clickhouse (CLICKHOUSE or PATH) is not an executable file" >&2
  exit 2
fi
dir=$(mktemp -d "${TMPDIR:-/tmp}/activity-clickhouse.XXXXXX")
server=
stop() {
  if [[ -n $server ]]; then
    kill "$server" 2>/dev/null || true
    wait "$server" 2>/dev/null || true
  fi
  rm -rf -- "$dir"
}
trap stop EXIT
# Ports the kernel has just given out and taken back, so another server is unlikely to hold them.
read -r http native interserver < <(python3 -c '
import socket
held = [socket.socket() for _ in range(3)]
for s in held:
    s.bind(("127.0.0.1", 0))
print(*(s.getsockname()[1] for s in held))')
export CLICKHOUSE_HTTP_PORT=$http CLICKHOUSE_NATIVE_PORT=$native CLICKHOUSE_INTERSERVER_PORT=$interserver
export CLICKHOUSE_DATA=$dir/data/ CLICKHOUSE_WATCHDOG_ENABLE=0
cp -- "$config/config.xml" "$config/users.xml" "$dir/"
mkdir -p "$dir/config.d"
cat > "$dir/config.d/local.xml" <<XML
<clickhouse>
    <max_server_memory_usage>${CLICKHOUSE_MEMORY:-4000000000}</max_server_memory_usage>
    <logger>
        <level>warning</level>
        <console>false</console>
        <log>$dir/server.log</log>
        <errorlog>$dir/server.err</errorlog>
    </logger>
</clickhouse>
XML
(cd "$dir" && exec "$clickhouse" server --config-file=config.xml) &
server=$!
url=http://127.0.0.1:$http/
ready=
for _ in $(seq 600); do
  if curl -fsS "${url}ping" > /dev/null 2>&1; then
    ready=1
    break
  fi
  if ! kill -0 "$server" 2>/dev/null; then
    break
  fi
  sleep 0.1
done
if [[ -z $ready ]]; then
  echo "$0: the ClickHouse server did not answer at $url:" >&2
  cat -- "$dir/server.err" >&2 || true
  exit 1
fi
if ! created=$(curl -sS --fail-with-body "$url" --data-binary 'CREATE DATABASE IF NOT EXISTS transcripts' 2>&1); then
  echo "$0: the ClickHouse server refused to create the transcripts database: $created" >&2
  exit 1
fi
cd -- "$package"
ACTIVITY_TEST_CLICKHOUSE_URL=$url ACTIVITY_TEST_STORE_URL=$url "$@"
