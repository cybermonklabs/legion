#!/usr/bin/env bash
set -uo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repository=$(cd "$script_dir/../.." && pwd)
# shellcheck source=bazel/sh/test-lib.sh
source "$repository/bazel/sh/test-lib.sh"

fetch="$script_dir/fetch-notice.sh"
work=$(mktemp -d)
mkdir "$work/bin"
real_sleep=$(type -P sleep)
cat > "$work/bin/sleep" <<EOF
#!/bin/sh
printf '%s ' "\$1" >> "\$SLEEPS"
exec "$real_sleep" "\$(awk -v s="\$1" 'BEGIN { printf "%.3f", s / 1000 }')"
EOF
chmod +x "$work/bin/sleep"
export SLEEPS="$work/sleeps"

cat > "$work/origin.py" <<'PY'
import collections
import http.server
import json
import time

hits = collections.Counter()


class Origin(http.server.BaseHTTPRequestHandler):
    def answer(self, status, body=b""):
        self.send_response(status)
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def do_GET(self):
        if self.path == "/hits":
            return self.answer(200, json.dumps(hits).encode())
        hits[self.path] += 1
        kind, _, value = self.path.strip("/").partition("/")
        if kind == "status":
            return self.answer(int(value.partition("/")[0]))
        if kind == "ok":
            return self.answer(200, b"NOTICE\n")
        if kind == "flaky":
            if hits[self.path] <= int(value):
                return self.answer(503)
            return self.answer(200, b"NOTICE\n")
        if kind == "stall":
            time.sleep(30)
        return self.answer(404)

    def log_message(self, *args):
        pass


class Server(http.server.ThreadingHTTPServer):
    daemon_threads = True


server = Server(("127.0.0.1", 0), Origin)
print(server.server_port, flush=True)
server.serve_forever()
PY
python3 "$work/origin.py" > "$work/port" &
origin=$!
trap 'kill "$origin" 2>/dev/null; rm -rf "$work"' EXIT
port=''
for _ in $(seq 1 100); do
  port=$(cat "$work/port")
  [ -n "$port" ] && break
  "$real_sleep" 0.1
done
[ -n "$port" ] || {
  echo "fetch-notice.test.sh: the loopback origin printed no port" >&2
  exit 1
}
base="http://127.0.0.1:$port"

hits() {
  curl -fsS "$base/hits" | python3 -c 'import json, sys; print(json.load(sys.stdin).get(sys.argv[1], 0))' "$1"
}

fetch_from() {
  local max=$1
  shift
  : > "$SLEEPS"
  rm -f "$work/out"
  status=0
  PATH="$work/bin:$PATH" sh "$fetch" "$max" "$work/out" probe "$@" > "$work/log" 2>&1 || status=$?
  waits=$(sed 's/ $//' "$SLEEPS")
}

for code in 401 403 404 410; do
  echo "the one address answers $code"
  fetch_from 5 "$base/status/$code"
  check "it fails" "$(is "$((status != 0))" 1)"
  check "it asks once" "$(is "$(hits "/status/$code")" 1)"
  check "it waits for nothing" "$(is "$waits" "")"
done

echo "both addresses answer 404"
fetch_from 5 "$base/status/404/primary" "$base/status/404/mirror"
check "it fails" "$(is "$((status != 0))" 1)"
check "it asks each address once" "$(is "$(hits /status/404/primary) $(hits /status/404/mirror)" "1 1")"
check "it waits for nothing" "$(is "$waits" "")"
check "it says every address gave an answer no retry changes" "$(contains "$(cat "$work/log")" "notice: probe: every address gave an answer no retry changes")"

echo "the address answers 503 every time"
fetch_from 5 "$base/status/503"
check "it fails" "$(is "$((status != 0))" 1)"
check "it asks five times" "$(is "$(hits /status/503)" 5)"
check "it waits 10, 20, 40 and 80 s between the asks" "$(is "$waits" "10 20 40 80")"
check "it names the download and the attempts" "$(contains "$(cat "$work/log")" "the worker notice source probe failed after 5 attempts")"

echo "the address answers 404 and the mirror 503"
fetch_from 5 "$base/status/404/next" "$base/status/503/next"
check "it fails" "$(is "$((status != 0))" 1)"
check "it asks each address five times" "$(is "$(hits /status/404/next) $(hits /status/503/next)" "5 5")"
check "it waits 10, 20, 40 and 80 s between the sweeps" "$(is "$waits" "10 20 40 80")"

echo "the address answers 503 and the mirror has the file"
fetch_from 5 "$base/status/503/fallback" "$base/ok/fallback"
check "it succeeds" "$(is "$status" 0)"
check "it asks each address once" "$(is "$(hits /status/503/fallback) $(hits /ok/fallback)" "1 1")"
check "it waits for nothing" "$(is "$waits" "")"
check "it writes the mirror's file" "$(is "$(cat "$work/out")" "NOTICE")"

echo "the address answers 503 twice, then the file"
fetch_from 5 "$base/flaky/2"
check "it succeeds" "$(is "$status" 0)"
check "it asks three times" "$(is "$(hits /flaky/2)" 3)"
check "it waits 10 s, then 20 s" "$(is "$waits" "10 20")"
check "it writes the file" "$(is "$(cat "$work/out")" "NOTICE")"

echo "the address accepts the connection and sends nothing"
fetch_from 1 "$base/stall"
check "it fails" "$(is "$((status != 0))" 1)"
check "curl's bound ends each ask and the next starts" "$(is "$(hits /stall)" 5)"
check "it waits 10, 20, 40 and 80 s between the asks" "$(is "$waits" "10 20 40 80")"

echo "the address refuses the connection"
dead=$(python3 -c 'import socket; s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1]); s.close()')
fetch_from 5 "http://127.0.0.1:$dead/LICENSE"
check "it fails" "$(is "$((status != 0))" 1)"
check "it waits 10, 20, 40 and 80 s between five asks" "$(is "$waits" "10 20 40 80")"

summary "fetch-notice.sh"
