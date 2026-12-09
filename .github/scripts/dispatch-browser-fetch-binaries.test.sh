#!/usr/bin/env bash
# Tests that dispatch-browser-fetch-artifact.sh sends the bearer token to the API host alone.
# Each artifact's API address redirects to a different host name on the same local server.
# No request reaches the network outside this process's loopback listener.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"
fetch="$script_dir/dispatch-browser-fetch-artifact.sh"
work=$(mktemp -d)
server=""
trap '[ -z "$server" ] || kill "$server" 2>/dev/null || true; rm -rf "$work"' EXIT

python3 - "$work" <<'PY'
import os, sys, zipfile
work = sys.argv[1]
def binaries():
    return {name: os.urandom(size) for name, size in
            (("broker", 400_000), ("dispatch", 300_000), ("dev-oidc-issuer", 90_000), ("requestseed", 80_000))}
def dashboard(script, notices):
    return {"index.html": f'<!doctype html><script type="module" src="/assets/{script}"></script>\n'.encode(),
            f"assets/{script}": os.urandom(300_000),
            "assets/index-Cw3k9PzE.css": os.urandom(60_000),
            "THIRD_PARTY_NOTICES.txt": notices * 200}
builds = {"binaries": binaries(),
          "dashboard": dashboard("index-Bq7x2LmA.js", b"third-party notices\n")}
for kind, files in builds.items():
    root = f"{work}/{kind}/new"
    for path, data in files.items():
        os.makedirs(os.path.dirname(f"{root}/{path}"), exist_ok=True)
        with open(f"{root}/{path}", "wb") as f:
            f.write(data)
    with zipfile.ZipFile(f"{work}/{kind}/new.zip", "w", zipfile.ZIP_DEFLATED) as z:
        for path in sorted(files):
            z.write(f"{root}/{path}", path)
PY

cat > "$work/server.py" <<'PY'
# The API and blob use different host names so a forwarded bearer token appears in the log.
import hashlib, http.server, json, sys, urllib.parse
kind, fixtures, port_file, log_path = sys.argv[1:5]
name = f"dispatch-browser-pr-{kind}"
other_kind = "dashboard" if kind == "binaries" else "binaries"
blob = open(f"{fixtures}/{kind}/new.zip", "rb").read()
digest = "sha256:" + hashlib.sha256(blob).hexdigest()

class Handler(http.server.BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def write_log(self, line):
        with open(log_path, "a") as log:
            log.write(line + "\n")

    def note(self, what):
        auth = "yes" if self.headers.get("Authorization") == "Bearer test-token" else (
            "other" if self.headers.get("Authorization") else "no")
        self.write_log(f"{what} auth={auth} range={self.headers.get('Range', 'none')}")

    def do_GET(self):
        port = self.server.server_address[1]
        url = urllib.parse.urlsplit(self.path)
        if url.path == "/repos/o/r/actions/runs/7/artifacts":
            self.note("list")
            asked = urllib.parse.parse_qs(url.query).get("name")
            self.write_log(f"query name={','.join(asked) if asked else 'none'}")
            if self.headers.get("Authorization") != "Bearer test-token":
                return self.send_error(401)
            held = [{"id": id_, "name": other, "expired": False, "size_in_bytes": 4,
                     "created_at": "2026-11-24T02:00:00Z",
                     "digest": "sha256:" + hashlib.sha256(b"none").hexdigest(),
                     "archive_download_url": f"http://127.0.0.1:{port}/other-zip"}
                    for id_, other in ((2001, "dispatch-browser-binaries"), (2002, "dispatch-browser-dashboard"),
                                       (2003, f"dispatch-browser-pr-{other_kind}"))]
            held.append({"id": 1001, "name": name, "expired": False,
                         "created_at": "2026-11-24T01:47:58Z", "size_in_bytes": len(blob),
                         "digest": digest, "archive_download_url": f"http://127.0.0.1:{port}/zip"})
            artifacts = [a for a in held if asked is None or a["name"] in asked]
            body = json.dumps({"total_count": len(artifacts), "artifacts": artifacts}).encode()
            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            return self.wfile.write(body)
        if self.path == "/other-zip":
            self.note("other-zip")
            return self.send_error(404)
        if self.path == "/zip":
            self.note("zip")
            if self.headers.get("Authorization") != "Bearer test-token":
                return self.send_error(401)
            self.send_response(302)
            self.send_header("Location", f"http://localhost:{port}/blob")
            self.send_header("Content-Length", "0")
            return self.end_headers()
        if self.path == "/blob":
            self.note("blob")
            self.send_response(200)
            self.send_header("Content-Type", "application/zip")
            self.send_header("Content-Length", str(len(blob)))
            self.end_headers()
            return self.wfile.write(blob)
        self.send_error(404)

httpd = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Handler)
httpd.daemon_threads = True
with open(port_file + ".tmp", "w") as f:
    f.write(str(httpd.server_address[1]))
import os
os.rename(port_file + ".tmp", port_file)
httpd.serve_forever()
PY

start() {
  local case_dir
  case_dir=$(mktemp -d "$work/case.XXXXXX")
  log="$case_dir/requests.log"
  out="$case_dir/out"
  : > "$log"
  python3 "$work/server.py" "$1" "$work" "$case_dir/port" "$log" &
  server=$!
  for _ in $(seq 1 100); do
    [ -f "$case_dir/port" ] && break
    sleep 0.05
  done
  port=$(cat "$case_dir/port")
}

stop() {
  kill "$server" 2>/dev/null || true
  wait "$server" 2>/dev/null || true
  server=""
}

fetch_as_step() {
  local limit=$1
  shift
  status=0
  output=$(env GITHUB_API_URL="http://127.0.0.1:$port" GITHUB_REPOSITORY=o/r GITHUB_RUN_ID=7 \
    GH_TOKEN=test-token DISPATCH_BROWSER_FETCH_SPEED_LIMIT=1000 DISPATCH_BROWSER_FETCH_SPEED_TIME=1 \
    "$@" timeout "$limit" "$fetch" "$out" "$artifact" 2>&1) || status=$?
}

same_tree() { diff -r "$work/$kind/new" "$out" > /dev/null 2>&1 && echo true || echo false; }

cases() {
  kind=$1
  artifact=dispatch-browser-pr-$kind

  echo "The $kind: a read that completes: one attempt, this caller's artifact, the token kept to the API's host"
  start "$kind"
  fetch_as_step 30
  check "exits 0 ($status)" "$(is "$status" 0)"
  check "unzips its own caller's artifact, byte for byte, and nothing beside it" "$(same_tree)"
  check "reads in one attempt" "$(is "$(grep -c '^attempt ' <<<"$output")" 1)"
  check "asks the run's artifact list for this artifact's exact name" \
    "$(is "$(grep '^query' "$log")" "query name=$artifact")"
  check "sends the token to the artifact list and to the artifact's API address" \
    "$(is "$(grep -c '^\(list\|zip\) auth=yes' "$log")" 2)"
  check "sends no token to the blob's host" "$(contains "$(grep '^blob' "$log")" '^blob auth=no range=none$')"
  check "reads no other artifact's address" "$(is "$(grep -c '^\(other-zip\|old-zip\)' "$log")" 0)"
  stop
}

cases binaries
cases dashboard

summary "dispatch-browser-fetch-artifact.sh"
