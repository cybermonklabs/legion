#!/usr/bin/env bash
set -euo pipefail

work=$(mktemp -d "${TEST_TMPDIR:-/tmp}/ci-fault-proxy.XXXXXX")
python3 bazel/bun/ci-fault-proxy.py --mode fail --port 0 --port-file "$work/port" </dev/null >/dev/null 2>"$work/log" &
pid=$!
trap 'kill -CONT "$pid" 2>/dev/null; kill "$pid" 2>/dev/null; wait "$pid" 2>/dev/null || true' EXIT
for _ in $(seq 1 100); do
  [ -s "$work/port" ] && break
  kill -0 "$pid" 2>/dev/null || break
  sleep 0.1
done
if [ ! -s "$work/port" ]; then
  echo "the proxy wrote no port file" >&2
  cat "$work/log" >&2
  exit 1
fi

kill -STOP "$pid"
state=
for _ in $(seq 1 50); do
  state=$(sed 's/^.*) //' "/proc/$pid/stat" | cut -d' ' -f1)
  [ "$state" = T ] && break
  sleep 0.1
done
if [ "$state" != T ]; then
  echo "the proxy did not stop (state ${state:-unknown}), so the connections would not wait in its backlog" >&2
  exit 1
fi
python3 - "$(cat "$work/port")" 64 <<'PY'
import socket
import sys

port, want = int(sys.argv[1]), int(sys.argv[2])
connections: list[socket.socket] = []
for _ in range(want):
    try:
        connections.append(socket.create_connection(("127.0.0.1", port), timeout=3))
    except TimeoutError:
        print(f"{len(connections)} of {want} connections completed while the proxy accepted none: "
              "its listen backlog is too short, and a client waits on each dropped handshake", file=sys.stderr)
        sys.exit(1)
    except OSError as error:
        sys.exit(f"a connection to the proxy failed before its handshake: {error}")
print(f"{want} of {want} connections completed while the proxy accepted none")
PY
