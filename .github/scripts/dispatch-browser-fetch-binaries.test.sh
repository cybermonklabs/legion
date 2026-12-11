#!/usr/bin/env bash
# Tests for `dispatch-browser-fetch-artifact.sh`, the second read of an artifact the browser suite
# downloads from its own run, run for each of the two artifacts it reads: the binaries, four
# files, and the dashboard, a page with its assets under assets/ and its notices. Each case starts
# a stand-in GitHub on 127.0.0.1: the run's artifact list, which holds this caller's binaries and
# dashboard beside another caller's, which no run of ci.yaml holds (its two callers run one at a
# time), so the case shows the read takes this caller's artifacts by name alone, and
# answers a `name=` query with the artifacts of that name, as the REST API does; the artifact's
# API address, which redirects to a blob address on another host name (localhost); and the blob,
# which serves a fixture zip and honours a byte range. A case's mode makes the blob stall partway
# through its first answer, or end that answer short of the length it gave; serve bytes whose
# digest is not the artifact's; the list hold only the run's other artifacts, hold the one read
# three times as a re-run does (out of id order, the lower ids serving an older build), hold it
# expired, hold it with no digest, or answer with every artifact of the run whatever the query
# names. The script runs against it as a step runs it, for the caller dispatch-browser-pr, with the
# low-speed bound shortened to the stand-in's scale.
#
# The stall case has a control: the same stall with a low-speed bound longer than the case's
# limit never completes, which shows the stand-in really stalls and the bound is what ends it.
#
# Run from anywhere: .github/scripts/dispatch-browser-fetch-binaries.test.sh
# CI runs it in ci.yaml's test job.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"
fetch="$script_dir/dispatch-browser-fetch-artifact.sh"
work=$(mktemp -d)
server=""
trap '[ -z "$server" ] || kill "$server" 2>/dev/null || true; rm -rf "$work"' EXIT

# The fixtures, each zipped as upload-artifact zips the directory it is given (deflate, paths
# relative to it), with an older build of each, which a re-run case's lower-id artifacts serve:
# the binaries, four files of random bytes, the older build the same four names with other bytes;
# and the dashboard, a page, a script and a style sheet under assets/ and the notices file, the
# older build naming its script by another hash, as a build of other source does, so a file of it
# left beside the newer build's shows in the tree.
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
builds = {("binaries", "new"): binaries(), ("binaries", "old"): binaries(),
          ("dashboard", "new"): dashboard("index-Bq7x2LmA.js", b"third-party notices\n"),
          ("dashboard", "old"): dashboard("index-Dt5m1QrN.js", b"an older build's third-party notices\n")}
for (kind, build), files in builds.items():
    root = f"{work}/{kind}/{build}"
    for path, data in files.items():
        os.makedirs(os.path.dirname(f"{root}/{path}"), exist_ok=True)
        with open(f"{root}/{path}", "wb") as f:
            f.write(data)
    with zipfile.ZipFile(f"{work}/{kind}/{build}.zip", "w", zipfile.ZIP_DEFLATED) as z:
        for path in sorted(files):
            z.write(f"{root}/{path}", path)
PY

cat > "$work/server.py" <<'PY'
# The stand-in GitHub: python3 server.py <mode> <kind> <fixtures> <port-file> <log>. <kind> is the
# artifact read, binaries or dashboard: this caller's is dispatch-browser-pr-<kind>.
import hashlib, http.server, json, sys, time, urllib.parse
mode, kind, fixtures, port_file, log_path = sys.argv[1:6]
name = f"dispatch-browser-pr-{kind}"
other_kind = "dashboard" if kind == "binaries" else "binaries"
blob = open(f"{fixtures}/{kind}/new.zip", "rb").read()
digest = "sha256:" + hashlib.sha256(blob).hexdigest()
old = open(f"{fixtures}/{kind}/old.zip", "rb").read()
old_digest = "sha256:" + hashlib.sha256(old).hexdigest()
served = blob if mode != "corrupt" else blob[:100] + bytes([blob[100] ^ 0xFF]) + blob[101:]
STALL_AT = 65_536
blob_reads = 0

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
        global blob_reads
        port = self.server.server_address[1]
        url = urllib.parse.urlsplit(self.path)
        if url.path == "/repos/o/r/actions/runs/7/artifacts":
            self.note("list")
            asked = urllib.parse.parse_qs(url.query).get("name")
            self.write_log(f"query name={','.join(asked) if asked else 'none'}")
            if self.headers.get("Authorization") != "Bearer test-token":
                return self.send_error(401)
            # The other caller's binaries and dashboard, and this caller's other artifact, whose
            # address serves nothing: a read of them fails. Their ids are above every id of the
            # artifact read, so a read that took the run's highest id under any name would take
            # one of them.
            held = [{"id": id_, "name": other, "expired": False, "size_in_bytes": 4,
                     "created_at": "2026-11-24T02:00:00Z",
                     "digest": "sha256:" + hashlib.sha256(b"none").hexdigest(),
                     "archive_download_url": f"http://127.0.0.1:{port}/other-zip"}
                    for id_, other in ((2001, "dispatch-browser-binaries"), (2002, "dispatch-browser-dashboard"),
                                       (2003, f"dispatch-browser-pr-{other_kind}"))]
            def this(id_, at, path, expired=False):
                artifact = {"id": id_, "name": name, "expired": expired, "created_at": at,
                            "size_in_bytes": len(blob) if path == "/zip" else len(old),
                            "archive_download_url": f"http://127.0.0.1:{port}{path}"}
                if mode != "nodigest":
                    artifact["digest"] = digest if path == "/zip" else old_digest
                return artifact
            if mode == "rerun":
                # A re-run's attempts, each holding this caller's artifact under the same name,
                # listed out of id order. The highest id is the one actions/download-artifact
                # takes, though its created_at is not the newest, as in run 45306887784; the two
                # others serve an older build whose bytes are not the fixture's.
                for id_, at, path in ((1001, "2026-11-24T01:47:58Z", "/old-zip"),
                                      (1003, "2026-11-24T02:03:33Z", "/zip"),
                                      (1002, "2026-11-24T02:14:39Z", "/old-zip")):
                    held.append(this(id_, at, path))
            elif mode != "missing":
                held.append(this(1001, "2026-11-24T01:47:58Z", "/zip", expired=mode == "expired"))
            artifacts = [a for a in held if mode == "unfiltered" or asked is None or a["name"] in asked]
            body = json.dumps({"total_count": len(artifacts), "artifacts": artifacts}).encode()
            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            return self.wfile.write(body)
        if url.path.startswith("/repos/o/r/actions/artifacts/"):
            self.note("by-id")
            if self.headers.get("Authorization") != "Bearer test-token":
                return self.send_error(401)
            wanted = int(url.path.rsplit("/", 1)[1])
            records = {
                1001: {"id": 1001, "name": name, "expired": mode == "expired",
                       "created_at": "2026-11-24T01:47:58Z", "size_in_bytes": len(blob),
                       "archive_download_url": f"http://127.0.0.1:{port}/zip",
                       "workflow_run": {"id": 7},
                       **({} if mode == "nodigest" else {"digest": digest})},
                1002: {"id": 1002, "name": name, "expired": False,
                       "created_at": "2026-11-24T02:14:39Z", "size_in_bytes": len(blob),
                       "archive_download_url": f"http://127.0.0.1:{port}/zip",
                       "workflow_run": {"id": 7}, "digest": digest},
                1003: {"id": 1003, "name": name, "expired": False,
                       "created_at": "2026-11-24T02:03:33Z", "size_in_bytes": len(old),
                       "archive_download_url": f"http://127.0.0.1:{port}/old-zip",
                       "workflow_run": {"id": 7}, "digest": old_digest},
                1004: {"id": 1004, "name": "dispatch-browser-binaries", "expired": False,
                       "created_at": "2026-11-24T02:14:39Z", "size_in_bytes": len(blob),
                       "archive_download_url": f"http://127.0.0.1:{port}/zip",
                       "workflow_run": {"id": 7}, "digest": digest},
                1005: {"id": 1005, "name": name, "expired": False,
                       "created_at": "2026-11-24T02:14:39Z", "size_in_bytes": len(blob),
                       "archive_download_url": f"http://127.0.0.1:{port}/zip",
                       "workflow_run": {"id": 999}, "digest": digest},
            }
            record = records.get(wanted)
            if record is None:
                return self.send_error(404)
            body = json.dumps(record).encode()
            self.send_response(200)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            return self.wfile.write(body)
        if self.path == "/other-zip":
            self.note("other-zip")
            return self.send_error(404)
        if self.path in ("/zip", "/old-zip"):
            self.note(self.path[1:])
            if self.headers.get("Authorization") != "Bearer test-token":
                return self.send_error(401)
            self.send_response(302)
            self.send_header("Location", f"http://localhost:{port}/{'blob' if self.path == '/zip' else 'old-blob'}")
            self.send_header("Content-Length", "0")
            return self.end_headers()
        if self.path == "/old-blob":
            self.note("old-blob")
            self.send_response(200)
            self.send_header("Content-Type", "application/zip")
            self.send_header("Content-Length", str(len(old)))
            self.end_headers()
            return self.wfile.write(old)
        if self.path == "/blob":
            self.note("blob")
            blob_reads += 1
            start = 0
            ranged = self.headers.get("Range", "")
            if ranged.startswith("bytes="):
                start = int(ranged[len("bytes="):].split("-")[0])
            body = served[start:]
            self.send_response(206 if start else 200)
            self.send_header("Content-Type", "application/zip")
            self.send_header("Content-Length", str(len(body)))
            if start:
                self.send_header("Content-Range", f"bytes {start}-{len(served) - 1}/{len(served)}")
            self.end_headers()
            if mode in ("stall", "short") and blob_reads == 1:
                self.wfile.write(body[:STALL_AT])
                self.wfile.flush()
                if mode == "stall":
                    time.sleep(30)  # the stall: the connection stays open and sends nothing
                # short: the answer ends here, below the Content-Length it gave, and the
                # connection closes (an HTTP/1.0 server closes after each answer).
                return
            return self.wfile.write(body)
        self.send_error(404)

httpd = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Handler)
httpd.daemon_threads = True
with open(port_file + ".tmp", "w") as f:
    f.write(str(httpd.server_address[1]))
import os
os.rename(port_file + ".tmp", port_file)
httpd.serve_forever()
PY

# start <kind> <mode>: starts the stand-in for one case of the artifact <kind>, and sets $port,
# $server, $log and $out.
start() {
  local case_dir
  case_dir=$(mktemp -d "$work/case.XXXXXX")
  log="$case_dir/requests.log"
  out="$case_dir/out"
  : > "$log"
  python3 "$work/server.py" "$2" "$1" "$work" "$case_dir/port" "$log" &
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

# fetch_as_step [timeout] [env...]: runs the script as a step of the caller dispatch-browser-pr
# runs it, for the artifact named $artifact, against this case's stand-in; prints its output and
# sets $status.
fetch_as_step() {
  local limit=$1
  shift
  status=0
  output=$(env GITHUB_API_URL="http://127.0.0.1:$port" GITHUB_REPOSITORY=o/r GITHUB_RUN_ID=7 \
    GH_TOKEN=test-token DISPATCH_BROWSER_FETCH_SPEED_LIMIT=1000 DISPATCH_BROWSER_FETCH_SPEED_TIME=1 \
    "$@" timeout "$limit" "$fetch" "$out" "$artifact" 2>&1) || status=$?
}

# same_tree: true when the case's out-dir holds the newer build of $kind's files, byte for byte,
# and no file beside them.
same_tree() { diff -r "$work/$kind/new" "$out" > /dev/null 2>&1 && echo true || echo false; }

# cases <kind>: every case of a read of this caller's artifact dispatch-browser-pr-<kind>.
cases() {
  kind=$1
  artifact=dispatch-browser-pr-$kind

  echo "The $kind: a read that completes: one attempt, this caller's artifact, the token kept to the API's host"
  start "$kind" clean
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

  echo "The $kind: a read that stalls partway: the low-speed bound ends it, and the next attempt resumes"
  start "$kind" stall
  fetch_as_step 30
  check "exits 0 ($status)" "$(is "$status" 0)"
  check "unzips the artifact, byte for byte, and nothing beside it" "$(same_tree)"
  check "reads in two attempts" "$(is "$(grep -c '^attempt ' <<<"$output")" 2)"
  check "the first attempt says where it stopped" "$(contains "$output" '^attempt 1: curl exit 28, HTTP 200, 65536 bytes')"
  check "the second attempt asks for the bytes after the stall" \
    "$(is "$(grep '^blob' "$log" | sed -n 2p)" 'blob auth=no range=bytes=65536-')"
  check "each attempt names the TCP segments retransmitted during it" "$(contains "$output" 'TCP segments retransmitted')"
  stop

  echo "The $kind: control: the same stall with a low-speed bound past the case's limit never completes"
  start "$kind" stall
  fetch_as_step 4 DISPATCH_BROWSER_FETCH_SPEED_TIME=60
  check "is ended by the case's limit (status 124, was $status)" "$(is "$status" 124)"
  check "reads the blob once" "$(is "$(grep -c '^blob' "$log")" 1)"
  stop

  echo "The $kind: a first answer that ends short of its length: the next attempt resumes after the bytes it got"
  start "$kind" short
  fetch_as_step 30
  check "exits 0 ($status)" "$(is "$status" 0)"
  check "unzips the artifact, byte for byte, and nothing beside it" "$(same_tree)"
  check "reads in two attempts" "$(is "$(grep -c '^attempt ' <<<"$output")" 2)"
  check "the first attempt says the answer ended short, and where" \
    "$(contains "$output" '^attempt 1: curl exit 18, HTTP 200, 65536 bytes')"
  check "the second attempt asks for the bytes after those" \
    "$(is "$(grep '^blob' "$log" | sed -n 2p)" 'blob auth=no range=bytes=65536-')"
  stop

  echo "The $kind: a blob whose bytes are not the artifact's digest: refused, and read again from byte 0"
  start "$kind" corrupt
  fetch_as_step 30 DISPATCH_BROWSER_FETCH_ATTEMPTS=2
  check "exits 1 ($status)" "$(is "$status" 1)"
  check "says the sha256 is not the artifact's" "$(contains "$output" 'their sha256 is not the artifact')"
  check "says the artifact was not read whole, and that no row failed" \
    "$(contains "$output" 'was not read whole in 2 attempts.*not a failed browser row')"
  check "starts the second attempt from byte 0" "$(is "$(grep '^blob' "$log" | sed -n 2p)" 'blob auth=no range=none')"
  check "unzips nothing" "$(is "$(find "$out" -type f | wc -l)" 0)"
  stop

  echo "The $kind: a run that holds this caller's other artifact and the other caller's, but not this one: refused, naming it"
  start "$kind" missing
  fetch_as_step 30
  check "exits 1 ($status)" "$(is "$status" 1)"
  check "names the artifact it found none of" "$(contains "$output" "holds no artifact named $artifact,")"
  check "reads no artifact's address" "$(is "$(grep -c '^\(zip\|old-zip\|other-zip\|blob\)' "$log")" 0)"
  check "unzips nothing" "$(is "$(find "$out" -type f | wc -l)" 0)"
  stop

  # A re-run uploads the artifact again under the same name. actions/download-artifact, given a
  # name and no run id, takes the highest id of the run's artifacts of that name, so the second
  # read must take that one too, and its address, size and digest from it alone.
  echo "The $kind: a re-run that holds this caller's artifact three times: the highest id is read, as the action reads it"
  start "$kind" rerun
  fetch_as_step 30
  check "exits 0 ($status)" "$(is "$status" 0)"
  check "unzips the highest id's files, byte for byte, and no older build's beside them" "$(same_tree)"
  check "says which of the three it read" \
    "$(contains "$output" "^artifact $artifact, id 1003, the highest of the 3 the run holds under that name")"
  check "reads the highest id's address alone, never an older attempt's" \
    "$(is "$(grep -c '^zip auth=yes' "$log"):$(grep -c '^old-zip' "$log")" '1:0')"
  check "reads in one attempt, held to that artifact's own size and digest" "$(is "$(grep -c '^attempt ' <<<"$output")" 1)"
  stop

  echo "The $kind: a run whose only artifact of the name has expired: refused, naming it"
  start "$kind" expired
  fetch_as_step 30
  check "exits 1 ($status)" "$(is "$status" 1)"
  check "names the expired artifact by its id" "$(contains "$output" "$artifact in run 7, id 1001, has expired")"
  check "reads no blob" "$(is "$(grep -c '^\(zip\|blob\)' "$log")" 0)"
  stop

  echo "The $kind: an artifact whose record carries no digest: refused before any byte of it is read"
  start "$kind" nodigest
  fetch_as_step 30
  check "exits 1 ($status)" "$(is "$status" 1)"
  check "says the artifact carries no sha256 digest" \
    "$(contains "$output" "artifact named $artifact in run 7, id 1001, carries no sha256 digest")"
  check "reads no blob" "$(is "$(grep -c '^\(zip\|blob\)' "$log")" 0)"
  check "unzips nothing" "$(is "$(find "$out" -type f | wc -l)" 0)"
  stop

  echo "The $kind: a list that holds every artifact of the run whatever the query names: this caller's artifact alone is read"
  start "$kind" unfiltered
  fetch_as_step 30
  check "exits 0 ($status)" "$(is "$status" 0)"
  check "unzips this caller's artifact, byte for byte, and nothing beside it" "$(same_tree)"
  check "takes the one artifact of its name, not the higher ids of the others" \
    "$(contains "$output" "^artifact $artifact, id 1001, the highest of the 1 the run holds under that name")"
  check "reads no other artifact's address" "$(is "$(grep -c '^other-zip' "$log")" 0)"
  stop
}

cases binaries
cases dashboard

echo "An out-dir that already holds a file: refused before any request, and left as it was"
kind=dashboard
artifact=dispatch-browser-pr-dashboard
start dashboard clean
mkdir -p "$out"
echo "from another attempt" > "$out/index.html"
fetch_as_step 30
check "exits 1 ($status)" "$(is "$status" 1)"
check "says the directory already holds files" "$(contains "$output" "$out already holds files")"
check "makes no request" "$(is "$(wc -l < "$log")" 0)"
check "leaves the directory's one file as it was" \
  "$(is "$(find "$out" -type f | wc -l):$(cat "$out/index.html")" '1:from another attempt')"
stop

echo "Names that are not a plain artifact name: refused before any request"
start dashboard clean
# The last name spells the o of dashboard as the Cyrillic letter U+043E (UTF-8 d0 be): a letter
# outside ASCII, which a locale's own letter class or range can hold.
for artifact in '' '../dispatch-browser-pr-dashboard' 'dispatch-browser-pr-dashboard/../x' \
  'dispatch-browser-pr-dashboard&name=dispatch-browser-dashboard' 'dispatch-browser-pr-dashboard?' \
  '-dispatch-browser-pr-dashboard' 'dispatch browser-pr-dashboard' $'dispatch-browser-pr-dashboard\n' \
  $'dispatch-browser-pr-dashb\xd0\xbeard'; do
  fetch_as_step 30
  check "refuses $(printf '%q' "$artifact") (exit 1, was $status)" "$(is "$status" 1)"
  check "and says what a name it reads is made of" \
    "$(contains "$output" "reads an artifact whose name is ASCII letters, digits, '_' and '-' and does not start with '-'")"
done
check "makes no request for any of them" "$(is "$(wc -l < "$log")" 0)"
check "makes no out-dir for any of them" "$(is "$([ -e "$out" ] && echo made || echo none)" none)"
stop

echo "Called without the artifact's name: refused"
status=0
output=$("$fetch" "$work/unused" 2>&1) || status=$?
check "exits 1 ($status)" "$(is "$status" 1)"
check "says what it takes" "$(contains "$output" "takes the directory to unzip into and the artifact's exact name")"

echo "Selected artifact id: fetches the exact id even when a higher id exists, and refuses mismatches"
kind=binaries
artifact=dispatch-browser-pr-binaries
start binaries rerun
status=0
output=$(env GITHUB_API_URL="http://127.0.0.1:$port" GITHUB_REPOSITORY=o/r GITHUB_RUN_ID=7 \
  GH_TOKEN=test-token DISPATCH_BROWSER_FETCH_SPEED_LIMIT=1000 DISPATCH_BROWSER_FETCH_SPEED_TIME=1 \
  timeout 30 "$fetch" "$out" "$artifact" 1002 2>&1) || status=$?
check "lower selected id exits 0 ($status)" "$(is "$status" 0)"
check "unzips selected id's bytes" "$(same_tree)"
check "reports selected by the wait" "$(contains "$output" "^artifact $artifact, id 1002, selected by the wait:")"
check "reads the by-id endpoint and never lists" "$(is "$(grep -c '^by-id auth=yes' "$log"):$(grep -c '^list ' "$log")" '1:0')"
rm -rf "$out"
status=0
output=$(env GITHUB_API_URL="http://127.0.0.1:$port" GITHUB_REPOSITORY=o/r GITHUB_RUN_ID=7 \
  GH_TOKEN=test-token timeout 30 "$fetch" "$out" "$artifact" 1004 2>&1) || status=$?
check "mismatched artifact name is refused ($status)" "$(is "$status" 1)"
status=0
output=$(env GITHUB_API_URL="http://127.0.0.1:$port" GITHUB_REPOSITORY=o/r GITHUB_RUN_ID=7 \
  GH_TOKEN=test-token timeout 30 "$fetch" "$out" "$artifact" 1005 2>&1) || status=$?
check "artifact from another run is refused ($status)" "$(is "$status" 1)"
status=0
output=$(env GITHUB_API_URL="http://127.0.0.1:$port" GITHUB_REPOSITORY=o/r GITHUB_RUN_ID=7 \
  GH_TOKEN=test-token timeout 30 "$fetch" "$out" "$artifact" 0123 2>&1) || status=$?
check "invalid artifact id is refused ($status)" "$(is "$status" 1)"
stop

echo "Placement reads connections.txt from the selected successful read only"
for first in success failure; do
  place_root=$(mktemp -d "$work/place.XXXXXX")
  source_dir="$place_root/packages/envoy/out/dispatch-e2e-binaries-1"
  [ "$first" = success ] || source_dir="$place_root/packages/envoy/out/dispatch-e2e-binaries-2"
  mkdir -p "$source_dir"
  printf '200\n' > "$source_dir/connections.txt"
  printf 'selected dispatch\n' > "$source_dir/dispatch"
  status=0
  output=$(cd "$place_root" && GITHUB_OUTPUT="$place_root/output" \
    "$script_dir/dispatch-browser-place-binaries.sh" "$first" 1002 2>&1) || status=$?
  check "$first read: placement succeeds" "$(is "$status" 0)"
  check "$first read: publishes selected artifact's connections" "$(is "$(<"$place_root/output")" connections=200)"
  check "$first read: places its dispatch binary" \
    "$(is "$(<"$place_root/packages/envoy/out/dispatch-e2e-broker/dispatch")" 'selected dispatch')"
  check "$first read: connection text is not placed among executable binaries" \
    "$(is "$([ -e "$place_root/packages/envoy/out/dispatch-e2e-broker/connections.txt" ] && echo yes || echo no)" no)"
done
for count in missing 0 03 3x; do
  place_root=$(mktemp -d "$work/place.XXXXXX")
  source_dir="$place_root/packages/envoy/out/dispatch-e2e-binaries-1"
  mkdir -p "$source_dir"
  [ "$count" = missing ] || printf '%s\n' "$count" > "$source_dir/connections.txt"
  status=0
  output=$(cd "$place_root" && GITHUB_OUTPUT="$place_root/output" \
    "$script_dir/dispatch-browser-place-binaries.sh" success 1002 2>&1) || status=$?
  check "placement refuses $count connection limit" "$(is "$status" 1)"
  check "placement names its selected artifact" "$(contains "$output" 'artifact 1002')"
done

summary "dispatch-browser-fetch-artifact.sh"
