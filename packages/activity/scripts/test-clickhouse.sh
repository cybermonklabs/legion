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
# with the `transcripts` database the store-fixture cases need. CLICKHOUSE names the clickhouse binary:
# a path, or a name the script looks up on PATH (`clickhouse` by default). CLICKHOUSE_MEMORY is the
# server's limit in bytes (4 GB by default). The server runs in a session of its own, so the
# terminal's Ctrl-C reaches this script and COMMAND and not the server. A keeper process starts the
# server and stays its parent: when this script ends by any signal, SIGKILL too, the keeper kills the
# server and removes its directory, and a keeper whose script has already ended starts no server
# (setpriv from util-linux, on PATH). Only a SIGKILL before the script starts the keeper leaves the
# directory, with no server in it. While the script stops a server that ignores SIGTERM, its next
# SIGTERM, SIGINT or SIGHUP kills the server.
# Example: scripts/test-clickhouse.sh bun test server/surfaces/experiment/grades.clickhouse.test.ts
set -euo pipefail
if (($# == 0)); then
  echo "usage: $0 COMMAND [ARG...]" >&2
  exit 2
fi
package=$(cd -- "$(dirname -- "$0")/.." && pwd)
config=$package/../../bazel/clickhouse
clickhouse=${CLICKHOUSE:-clickhouse}
# A name without a slash is looked up on PATH, as a shell runs it; a path is taken as it is.
if [[ $clickhouse != */* ]]; then
  found=$(type -P -- "$clickhouse" || true)
  if [[ -z $found ]]; then
    echo "$0: no $clickhouse on PATH: put it there, or set CLICKHOUSE to its path" >&2
    exit 2
  fi
  clickhouse=$found
fi
if [[ ! -x $clickhouse || -d $clickhouse ]]; then
  echo "$0: $clickhouse (CLICKHOUSE or PATH) is not an executable file" >&2
  exit 2
fi
if ! type -P setpriv >/dev/null; then
  echo "$0: no setpriv on PATH: it comes with util-linux" >&2
  exit 2
fi
# The server starts in its own directory, so a relative path is taken from here first.
[[ $clickhouse == /* ]] || clickhouse=$PWD/$clickhouse
dir=$(mktemp -d "${TMPDIR:-/tmp}/activity-clickhouse.XXXXXX")
keeper=
# The EXIT trap runs stop; ShellCheck 0.11 does not see that call when the script ends in exit.
# shellcheck disable=SC2329
stop() {
  if [[ -n $keeper ]]; then
    # A server that ignores SIGTERM keeps the wait below going. The next SIGTERM, SIGINT or SIGHUP to
    # this script kills the keeper, and the kernel then kills the server.
    trap 'kill -KILL "$keeper" 2>/dev/null || true' TERM INT HUP
    kill "$keeper" 2>/dev/null || true
    while kill -0 "$keeper" 2>/dev/null; do wait "$keeper" 2>/dev/null || true; done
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
# The keeper's arguments are this script's pid, the server's directory and then the server's
# command. The kernel sends the server SIGKILL when the keeper ends (setpriv). On SIGTERM, which stop
# sends, the keeper passes SIGTERM on; on SIGWINCH, which the kernel sends it when this script's
# shell ends, however it ends, it kills the server. Once the server has exited on either, the keeper
# removes the directory; a server that exits on its own leaves it, and its error log, to this script.
# The keeper exits with the server's status.
read -r -d '' keeper_code <<'SH' || true
script=$1
dir=$2
shift 2
asked=
server=
ask() {
  asked=$1
  [[ -z $server ]] || kill "-$1" "$server" 2>/dev/null || true
}
trap 'ask TERM' TERM
trap 'ask KILL' WINCH
# The script may have ended before setpriv set the keeper's SIGWINCH, and then the kernel never sends
# it, or before the trap above, and then the keeper ignored it (SIGWINCH's default). Either way the
# keeper's parent is no longer the script, so the keeper removes the directory and starts no server.
read -r stat <"/proc/$$/stat"
stat=${stat##*) }
read -r _ parent _ <<<"$stat"
[[ $parent == "$script" ]] || asked=KILL
if [[ -n $asked ]]; then
  rm -rf -- "$dir"
  exit 0
fi
setpriv --pdeathsig KILL -- "$@" &
server=$!
# A signal that came before the line above set $server reaches the server here.
[[ -z $asked ]] || kill "-$asked" "$server" 2>/dev/null || true
while kill -0 "$server" 2>/dev/null; do wait "$server" || true; done
status=0
wait "$server" || status=$?
[[ -z $asked ]] || rm -rf -- "$dir"
exit "$status"
SH
# setsid makes the keeper the leader of a new session and process group, which the server joins. It
# does not fork here: a background job of a script without job control is in the script's group, and
# not its leader. No kill to the script's group reaches a process in another group, so setpriv has the
# kernel send the keeper SIGWINCH when this script's shell ends.
(cd "$dir" && exec setsid -- setpriv --pdeathsig WINCH -- bash -c "$keeper_code" keeper "$$" "$dir" \
  "$clickhouse" server --config-file=config.xml) &
keeper=$!
url=http://127.0.0.1:$http/
# The last lines of the server's error log, or a note that it wrote none.
log_tail() {
  if [[ -s $dir/server.err ]]; then
    echo "the last lines of its error log, $dir/server.err:" >&2
    tail -n 20 -- "$dir/server.err" >&2
  else
    echo "it wrote no error log." >&2
  fi
}
# The wait ends when the server answers, or at once when its process exits. The 60 s deadline is
# only a backstop for a server that hangs without answering; each try waits at most 2 s.
deadline=$((SECONDS + 60))
ready=
while ((SECONDS < deadline)); do
  if curl -fsS --max-time 2 "${url}ping" > /dev/null 2>&1; then
    ready=1
    break
  fi
  if ! kill -0 "$keeper" 2>/dev/null; then
    status=0
    wait "$keeper" || status=$?
    keeper=
    echo "$0: the ClickHouse server exited with status $status before it answered at $url;" >&2
    log_tail
    exit 1
  fi
  sleep 0.1
done
if [[ -z $ready ]]; then
  echo "$0: the ClickHouse server did not answer at $url within 60 s;" >&2
  log_tail
  exit 1
fi
if ! created=$(curl -sS --max-time 30 --fail-with-body "$url" --data-binary 'CREATE DATABASE IF NOT EXISTS transcripts' 2>&1); then
  echo "$0: the ClickHouse server refused to create the transcripts database: $created" >&2
  exit 1
fi
cd -- "$package"
# COMMAND runs in the background so that a signal to this script reaches it too: the script passes
# SIGTERM, SIGINT or SIGHUP on as SIGTERM, waits for COMMAND to end, and only then stops the server.
ACTIVITY_TEST_CLICKHOUSE_URL=$url ACTIVITY_TEST_STORE_URL=$url "$@" <&0 &
command=$!
trap 'kill -TERM "$command" 2>/dev/null || true' TERM INT HUP
status=0
while :; do
  wait "$command" && status=0 || status=$?
  kill -0 "$command" 2>/dev/null || break
done
# A signal can end the wait above after COMMAND exits and before the loop sees it gone. Bash keeps
# COMMAND's status, so this wait gives it in place of the signal's.
wait "$command" && status=0 || status=$?
exit "$status"
