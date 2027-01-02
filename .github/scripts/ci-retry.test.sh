#!/usr/bin/env bash
set -uo pipefail

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repository=$(cd "$script_dir/../.." && pwd)
# shellcheck source=bazel/sh/test-lib.sh
source "$repository/bazel/sh/test-lib.sh"

helper="$script_dir/ci-retry.sh"
fetch_url=$(sh -c '. "$1"; printf %s "$fetch_url"' sh "$helper")
work=$(mktemp -d)
mkdir "$work/bin"
real_sleep=$(type -P sleep)
cat > "$work/bin/sleep" <<EOF
#!/bin/sh
printf '%s ' "\$1" >> "\$SLEEPS"
exec "$real_sleep" "\$(awk -v s="\$1" -v scale="\${SLEEP_SCALE:-1000}" 'BEGIN { printf "%.3f", s / scale }')"
EOF
chmod +x "$work/bin/sleep"
export SLEEPS="$work/sleeps"

cat > "$work/attempt" <<'EOF'
#!/bin/sh
date +%s.%N >> "$ATTEMPTS"
n=$(wc -l < "$ATTEMPTS")
case $1 in
  fail) printf '%s\n' "$3" >&2; exit "$2" ;;
  flaky) if [ "$n" -le "$2" ]; then echo "curl: (22) The requested URL returned error: 503" >&2; exit 22; fi; echo done ;;
  stall) printf '%s\n' "$2" >&2; exec "$REAL_SLEEP" 30 ;;
esac
EOF
chmod +x "$work/attempt"
export ATTEMPTS="$work/attempts" REAL_SLEEP="$real_sleep"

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
            return self.answer(int(value.split("/")[0]))
        if kind in ("ratelimit", "remaining", "dated"):
            if hits[self.path] <= 1:
                self.send_response(403)
                if kind == "ratelimit":
                    self.send_header("Retry-After", "1")
                elif kind == "dated":
                    self.send_header("Retry-After", "Fri, 01 Jan 2100 00:00:00 GMT")
                else:
                    self.send_header("X-RateLimit-Remaining", "0")
                self.send_header("Content-Length", "0")
                self.end_headers()
                return
            return self.answer(200, b"file\n")
        if kind == "redirect":
            self.send_response(302)
            self.send_header("X-RateLimit-Remaining", "0")
            self.send_header("Location", "/status/" + value + "/redirected")
            self.send_header("Content-Length", "0")
            self.end_headers()
            return
        if kind == "stall":
            time.sleep(30)
        return self.answer(404)

    def do_CONNECT(self):
        hits["CONNECT " + self.path] += 1
        self.send_response(int(self.path.split(".")[0].split("-")[-1]))
        self.send_header("Content-Length", "0")
        self.end_headers()
        self.close_connection = True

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
  echo "ci-retry.test.sh: the loopback origin printed no port" >&2
  exit 1
}
base="http://127.0.0.1:$port"

hits() {
  curl -fsS "$base/hits" | python3 -c 'import json, sys; print(json.load(sys.stdin).get(sys.argv[1], 0))' "$1"
}

curl_permanent='^curl: \(22\) The requested URL returned error: (401|403|404|410)([^0-9]|$)|^sha256sum: WARNING: .*computed checksum.* did NOT match$|URI%20Failure.*FailReason:%20HttpError(401|403|404|410)(%0a|$)'
apt_permanent='URI%20Failure.*FailReason:%20HttpError(401|403|404|410)(%0a|$)'
apk_permanent='^(WARNING: fetching [^ ]+|ERROR: [^ ]+): HTTP (401|403|404|410): '

run() {
  local permanent=$1
  shift
  : > "$SLEEPS"
  : > "$ATTEMPTS"
  status=0
  PATH="$work/bin:$PATH" permanent="$permanent" sh -c '. "$1"; shift; retry "$@"' sh "$helper" "$@" \
    > "$work/out" 2> "$work/err" || status=$?
  waits=$(sed 's/ $//' "$SLEEPS")
  attempts=$(wc -l < "$ATTEMPTS")
}

span() {
  awk 'NR == 1 { first = $1 } { last = $1 } END { printf "%d\n", (last - first) * 100 }' "$ATTEMPTS"
}

echo "a fault that never clears"
SLEEP_SCALE=100 run "$curl_permanent" 5 "probe" "$work/attempt" fail 22 "curl: (22) The requested URL returned error: 503"
check "it fails with the last attempt's status" "$(is "$status" 22)"
check "it makes five attempts" "$(is "$attempts" 5)"
check "it waits 10, 20, 40 and 80 s between them" "$(is "$waits" "10 20 40 80")"
check "the fifth attempt starts at least 150 scaled seconds after the first" "$(is "$(($(span) >= 150))" 1)"
check "it names the download and the attempts" "$(contains "$(cat "$work/err")" "probe failed after 5 attempts (last exit 22)")"
check "it passes on the command's standard error" "$(is "$(grep -c 'returned error: 503' "$work/err")" 5)"

echo "a fault that clears on the third attempt"
run "$curl_permanent" 5 "probe" "$work/attempt" flaky 2
check "it succeeds" "$(is "$status" 0)"
check "it makes three attempts" "$(is "$attempts" 3)"
check "it waits 10 s, then 20 s" "$(is "$waits" "10 20")"
check "the command's standard output reaches the caller" "$(is "$(cat "$work/out")" "done")"

for code in 401 403 404 410; do
  echo "curl's answer $code"
  run "$curl_permanent" 5 "probe" "$work/attempt" fail 22 "curl: (22) The requested URL returned error: $code"
  check "it fails" "$(is "$status" 22)"
  check "it makes one attempt" "$(is "$attempts" 1)"
  check "it waits for nothing" "$(is "$waits" "")"
  check "it says no retry changes the answer" "$(contains "$(cat "$work/err")" "attempt 1 of 5 failed with an answer no retry changes")"
done

echo "curl's answer 4040 is no 404"
run "$curl_permanent" 5 "probe" "$work/attempt" fail 22 "curl: (22) The requested URL returned error: 4040"
check "it makes five attempts" "$(is "$attempts" 5)"

echo "a file of another sha256"
run "$curl_permanent" 5 "probe" "$work/attempt" fail 1 "sha256sum: WARNING: 1 computed checksum did NOT match"
check "it makes one attempt" "$(is "$attempts" 1)"

echo "apt's 404 for each failed URI"
run "$apt_permanent" 5 "apt-get update" "$work/attempt" fail 100 "0% [Working] <- http:400%20URI%20Failure%0aURI:%20http://deb.example/InRelease%0aFailReason:%20HttpError404%0a"
check "it makes one attempt" "$(is "$attempts" 1)"

echo "apt's 404 that apt marks transient"
run "$apt_permanent" 5 "apt-get update" "$work/attempt" fail 100 "<- http:400%20URI%20Failure%0aFailReason:%20HttpError404%0aTransient-Failure:%20true%0a"
check "it makes five attempts" "$(is "$attempts" 5)"

echo "apt's 404 beside an error no refusal prints"
printf '%s\n' "<- http:400%20URI%20Failure%0aFailReason:%20HttpError404%0a" "E: Method http has died unexpectedly!" > "$work/apt-died"
run "$apt_permanent" 5 "apt-get update" sh -c 'cat "$1" >&2; date +%s.%N >> "$ATTEMPTS"; exit 100' sh "$work/apt-died"
check "it makes five attempts" "$(is "$attempts" 5)"

echo "apt's plain 403, with apt's http debug lines"
printf '%s\n' "Answer for: http://deb.example/InRelease" "HTTP/1.1 403 Forbidden" "Content-Length: 0" "<- http:400%20URI%20Failure%0aFailReason:%20HttpError403%0a" > "$work/apt-403"
run "$apt_permanent" 5 "apt-get update" sh -c 'cat "$1" >&2; date +%s.%N >> "$ATTEMPTS"; exit 100' sh "$work/apt-403"
check "it makes one attempt" "$(is "$attempts" 1)"

for header in "Retry-After: 1" "X-RateLimit-Remaining: 0"; do
  echo "apt's 403 with $header, a rate limit"
  printf '%s\n' "Answer for: http://deb.example/InRelease" "HTTP/1.1 403 Forbidden" "$header" "<- http:400%20URI%20Failure%0aFailReason:%20HttpError403%0a" > "$work/apt-403"
  run "$apt_permanent" 5 "apt-get update" sh -c 'cat "$1" >&2; date +%s.%N >> "$ATTEMPTS"; exit 100' sh "$work/apt-403"
  check "it makes five attempts" "$(is "$attempts" 5)"
done

for code in 404 410; do
  echo "apk's $code"
  run "$apk_permanent" 5 "apk add" "$work/attempt" fail 1 "ERROR: git-2.49.1-r0: HTTP $code: Not Found"
  check "it makes one attempt" "$(is "$attempts" 1)"
done

echo "apk's 404 for one index beside a 503 for another"
printf '%s\n' "WARNING: fetching https://dl.example/community/APKINDEX.tar.gz: HTTP 404: Not Found" "WARNING: fetching https://dl.example/main/APKINDEX.tar.gz: HTTP 503: Service Unavailable" > "$work/apk-mixed"
run "$apk_permanent" 5 "apk add" sh -c 'cat "$1" >&2; date +%s.%N >> "$ATTEMPTS"; exit 1' sh "$work/apk-mixed"
check "it makes five attempts" "$(is "$attempts" 5)"

echo "an attempt that outlives its bound"
run "$curl_permanent" 0.5 "probe" "$work/attempt" stall "curl: (22) The requested URL returned error: 404"
check "it fails with timeout's status" "$(is "$status" 124)"
check "each attempt ends at its bound and the next starts" "$(is "$attempts" 5)"
check "it waits 10, 20, 40 and 80 s between them" "$(is "$waits" "10 20 40 80")"

echo "fetch_url against an origin that answers 503"
run "$curl_permanent" 5 "probe" sh -c "$fetch_url" sh 2 "$work/file" "$base/status/503"
check "it fails" "$(is "$status" 22)"
check "it asks five times" "$(is "$(hits /status/503)" 5)"
check "it waits 10, 20, 40 and 80 s between them" "$(is "$waits" "10 20 40 80")"

echo "fetch_url against an origin that answers 429"
run "$curl_permanent" 5 "probe" sh -c "$fetch_url" sh 2 "$work/file" "$base/status/429"
check "it asks five times" "$(is "$(hits /status/429)" 5)"

echo "fetch_url against an origin that answers 404"
run "$curl_permanent" 5 "probe" sh -c "$fetch_url" sh 2 "$work/file" "$base/status/404"
check "it fails" "$(is "$status" 22)"
check "it asks once" "$(is "$(hits /status/404)" 1)"
check "it waits for nothing" "$(is "$waits" "")"

echo "fetch_url against an origin that accepts the connection and sends nothing"
run "$curl_permanent" 5 "probe" sh -c "$fetch_url" sh 0.5 "$work/file" "$base/stall"
check "it fails with curl's timeout" "$(is "$status" 28)"
check "it asks five times" "$(is "$(hits /stall)" 5)"

echo "fetch_url against a port that refuses the connection"
dead=$(python3 -c 'import socket; s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1]); s.close()')
run "$curl_permanent" 5 "probe" sh -c "$fetch_url" sh 2 "$work/file" "http://127.0.0.1:$dead/file"
check "it fails" "$(is "$((status != 0))" 1)"
check "it waits 10, 20, 40 and 80 s between five attempts" "$(is "$waits" "10 20 40 80")"

echo "fetch_url against an origin that answers 403 with Retry-After, then the file"
run "$curl_permanent" 5 "probe" sh -c "$fetch_url" sh 2 "$work/file" "$base/ratelimit/a"
check "it succeeds" "$(is "$status" 0)"
check "it asks twice" "$(is "$(hits /ratelimit/a)" 2)"
check "it waits the Retry-After, then 10 s" "$(is "$waits" "1 10")"
check "it names the rate limit" "$(contains "$(cat "$work/err")" "answered HTTP 403, a rate limit (Retry-After: 1)")"
check "it writes the file" "$(is "$(cat "$work/file")" "file")"

echo "fetch_url against an origin that answers 403 with X-RateLimit-Remaining: 0, then the file"
run "$curl_permanent" 5 "probe" sh -c "$fetch_url" sh 2 "$work/file" "$base/remaining/a"
check "it succeeds" "$(is "$status" 0)"
check "it asks twice" "$(is "$(hits /remaining/a)" 2)"

echo "fetch_url against an origin that answers a plain 403"
run "$curl_permanent" 5 "probe" sh -c "$fetch_url" sh 2 "$work/file" "$base/status/403"
check "it fails" "$(is "$status" 22)"
check "it asks once" "$(is "$(hits /status/403)" 1)"
check "it waits for nothing" "$(is "$waits" "")"
check "it leaves no file" "$(is "$([ -e "$work/file" ] && echo yes)" "")"

echo "fetch_url against an origin that answers 403 with a Retry-After date, then the file"
run "$curl_permanent" 5 "probe" sh -c "$fetch_url" sh 2 "$work/file" "$base/dated/a"
check "it succeeds" "$(is "$status" 0)"
check "it asks twice" "$(is "$(hits /dated/a)" 2)"
check "it waits 10 s" "$(is "$waits" "10")"

echo "fetch_url against a redirect that carries X-RateLimit-Remaining: 0 to a plain 403"
run "$curl_permanent" 5 "probe" sh -c "$fetch_url" sh 2 "$work/file" "$base/redirect/403"
check "it fails" "$(is "$status" 22)"
check "it asks once" "$(is "$(hits /redirect/403)" 1)"
check "it follows the redirect once" "$(is "$(hits /status/403/redirected)" 1)"

echo "fetch_url through a proxy that refuses the tunnel with a plain 403"
https_proxy=$base HTTPS_PROXY=$base no_proxy= NO_PROXY= run "$curl_permanent" 5 "probe" sh -c "$fetch_url" sh 2 "$work/file" "https://deny-403.invalid/file"
check "it fails" "$(is "$status" 22)"
check "it asks once" "$(is "$(hits "CONNECT deny-403.invalid:443")" 1)"
check "it names the answer" "$(contains "$(cat "$work/err")" "returned error: 403")"
echo "DIAG status=$status hits=$(hits "CONNECT deny-403.invalid:443") sh=$(readlink -f "$(command -v sh)") curl=$(command -v curl)"
curl --version | sed 's/^/DIAG /'
sed 's/^/DIAG err: /' "$work/err"
env | grep -i proxy | sed 's/^/DIAG env: /'
https_proxy=$base HTTPS_PROXY=$base no_proxy= NO_PROXY= curl -sS -v -L --connect-timeout 15 --max-time 2 -D "$work/h" -w "DIAG w=%{http_code} %{http_connect}\n" -o "$work/o" "https://deny-403.invalid/file" 2>&1 | sed 's/^/DIAG v: /'; echo "DIAG exit=${PIPESTATUS[0]}"
sed 's/^/DIAG hdr: /' "$work/h"

echo "fetch_url through a proxy that answers the tunnel with 504"
https_proxy=$base HTTPS_PROXY=$base no_proxy= NO_PROXY= run "$curl_permanent" 5 "probe" sh -c "$fetch_url" sh 2 "$work/file" "https://busy-504.invalid/file"
check "it asks five times" "$(is "$(hits "CONNECT busy-504.invalid:443")" 5)"

summary "ci-retry.sh"
