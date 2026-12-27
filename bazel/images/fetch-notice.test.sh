#!/usr/bin/env bash
set -uo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repository=$(cd "$script_dir/../.." && pwd)
# shellcheck source=bazel/sh/test-lib.sh
source "$repository/bazel/sh/test-lib.sh"

fetch="$script_dir/fetch-notice.sh"
retry="$repository/.github/scripts/ci-retry.sh"
work=$(mktemp -d)

# The waits are recorded instead of slept, so the ladder's schedule is read in milliseconds.
mkdir "$work/bin"
cat > "$work/bin/sleep" <<'EOF'
#!/bin/sh
printf '%s ' "$1" >> "$SLEEPS"
EOF
chmod +x "$work/bin/sleep"
export SLEEPS="$work/sleeps"

cat > "$work/origin.py" <<'PY'
import collections
import http.server
import json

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
            return self.answer(int(value))
        if kind == "flaky":
            if hits[self.path] <= int(value):
                return self.answer(503)
            return self.answer(200, b"NOTICE\n")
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
  sleep 0.1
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
  : > "$SLEEPS"
  rm -f "$work/out"
  status=0
  PATH="$work/bin:$PATH" bash "$fetch" "$retry" probe "$1" "$work/out" > "$work/log" 2>&1 || status=$?
  waits=$(sed 's/ $//' "$SLEEPS")
}

for code in 401 403 404 410; do
  echo "an answer no retry changes: $code"
  fetch_from "$base/status/$code"
  check "it fails" "$(is "$((status != 0))" 1)"
  check "it asks once" "$(is "$(hits "/status/$code")" 1)"
  check "it waits for nothing" "$(is "$waits" "")"
done

echo "a sustained 503"
fetch_from "$base/status/503"
check "it fails" "$(is "$((status != 0))" 1)"
check "it asks five times" "$(is "$(hits /status/503)" 5)"
check "the fifth ask is 150 s of waits after the first" "$(is "$waits" "10 20 40 80")"

echo "a 429 rate limit"
fetch_from "$base/status/429"
check "it asks five times" "$(is "$(hits /status/429)" 5)"

echo "two 503s, then the file"
fetch_from "$base/flaky/2"
check "it succeeds" "$(is "$status" 0)"
check "it asks three times" "$(is "$(hits /flaky/2)" 3)"
check "it waits 10 s, then 20 s" "$(is "$waits" "10 20")"
check "it writes the file" "$(is "$(cat "$work/out")" "NOTICE")"

echo "a host that refuses the connection"
dead=$(python3 -c 'import socket; s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1]); s.close()')
fetch_from "http://127.0.0.1:$dead/LICENSE"
check "it fails" "$(is "$((status != 0))" 1)"
check "it retries on the same ladder" "$(is "$waits" "10 20 40 80")"

summary "fetch-notice.sh"
