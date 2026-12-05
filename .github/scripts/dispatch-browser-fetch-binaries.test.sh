#!/usr/bin/env bash
# Tests for `dispatch-browser-fetch-artifact.sh`, the second read of an artifact the browser suite
# downloads from its own run, run for each of the two artifacts it reads: the binaries, four
# files, and the dashboard, a page with its assets under assets/ and its notices. Each case starts
# a stand-in GitHub on 127.0.0.1: the run's artifact list, which holds this caller's binaries and
# dashboard beside the other caller's, as when both the pull-request and references lanes run, and
# answers a `name=` query with the artifacts of that name, as the REST API does; the artifact's
# API address, which redirects to a blob address on another host name (localhost); and the blob,
# which serves a fixture zip and honours a byte range. A case's mode makes the blob stall partway
# through its first answer, or end that answer short of the length it gave; serve bytes whose
# digest is not the artifact's; the list hold only the run's other artifacts, hold the one read
# three times as a re-run does (out of id order, the lower ids serving an older build), hold it
# expired, hold it with no digest, or answer with every artifact of the run whatever the query
# names. The by-id modes hold it three times with run 45306887784's ids and times, where the build
# read is a lower id made after the highest; that build expired, with no digest, or on the list's
# second page. The script runs against it as a step runs it, for the caller dispatch-browser-pr,
# by name as the comparison of the shard legs' row ids runs it and with --id and --producer as the
# legs' reads of a build their wait selected run it, with the low-speed bound shortened to the
# stand-in's scale.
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
# the binaries, four files of random bytes and connections.txt, the connection limit the binaries
# job writes beside them, the older build the same five names with other bytes and another limit;
# and the dashboard, a page, a script and a style sheet under assets/ and the notices file, the
# older build naming its script by another hash, as a build of other source does, so a file of it
# left beside the newer build's shows in the tree.
python3 - "$work" <<'PY'
import os, sys, zipfile
work = sys.argv[1]
def binaries(connections):
    return {"connections.txt": connections,
            **{name: os.urandom(size) for name, size in
               (("broker", 400_000), ("dispatch", 300_000), ("dev-oidc-issuer", 90_000), ("requestseed", 80_000))}}
def dashboard(script, notices):
    return {"index.html": f'<!doctype html><script type="module" src="/assets/{script}"></script>\n'.encode(),
            f"assets/{script}": os.urandom(300_000),
            "assets/index-Cw3k9PzE.css": os.urandom(60_000),
            "THIRD_PARTY_NOTICES.txt": notices * 200}
builds = {("binaries", "new"): binaries(b"100\n"), ("binaries", "old"): binaries(b"80\n"),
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
            elif mode.startswith("by-id"):
                # Run 45306887784's three artifacts of this caller's name, with the ids and the
                # created_at GitHub lists for them: the build read is the lower id made last, below
                # the highest id, made earlier; the two others serve an older build. by-id-expired
                # lists the build read expired, by-id-nodigest with no digest, and by-id-paged
                # behind 100 expired artifacts of the name, on the list's second page of 100. These
                # ids are above the other artifacts' (2001 to 2003), which the name query leaves out.
                listed = {"binaries": ((14880784069, "01:47:58"), (14883160012, "02:03:33"),
                                       (14882677836, "02:14:39")),
                          "dashboard": ((14881607650, "01:48:00"), (14882786456, "02:03:36"),
                                        (14882642873, "02:14:40"))}[kind]
                if mode == "by-id-paged":
                    held.extend(this(14870000000 + n, "2026-11-23T01:00:00Z", "/old-zip", expired=True)
                                for n in range(100))
                for (id_, at), path in zip(listed, ("/old-zip", "/old-zip", "/zip")):
                    artifact = this(id_, f"2026-11-24T{at}Z", path, expired=mode == "by-id-expired" and path == "/zip")
                    if mode == "by-id-nodigest" and path == "/zip":
                        del artifact["digest"]
                    held.append(artifact)
            elif mode != "missing":
                held.append(this(1001, "2026-11-24T01:47:58Z", "/zip", expired=mode == "expired"))
            artifacts = [a for a in held if mode == "unfiltered" or asked is None or a["name"] in asked]
            # One page of the answer, as the REST API pages it (per_page, then page from 1); a query
            # that names its page is logged, so a case counts the pages read.
            query = urllib.parse.parse_qs(url.query)
            per_page, page = int(query.get("per_page", ["30"])[0]), int(query.get("page", ["1"])[0])
            if "page" in query:
                self.write_log(f"page {page}")
            body = json.dumps({"total_count": len(artifacts),
                               "artifacts": artifacts[(page - 1) * per_page:page * per_page]}).encode()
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

# fetch_as_step <timeout> [env...] [-- <option>...]: runs the script as a step of the caller
# dispatch-browser-pr runs it, for the artifact named $artifact, against this case's stand-in, with
# each <option> (--id, --producer) before the out-dir and the name; sets $output and $status.
fetch_as_step() {
  local limit=$1 vars=()
  shift
  while [ "$#" -gt 0 ] && [ "$1" != -- ]; do
    vars+=("$1")
    shift
  done
  [ "$#" -eq 0 ] || shift
  status=0
  output=$(env GITHUB_API_URL="http://127.0.0.1:$port" GITHUB_REPOSITORY=o/r GITHUB_RUN_ID=7 \
    GH_TOKEN=test-token DISPATCH_BROWSER_FETCH_SPEED_LIMIT=1000 DISPATCH_BROWSER_FETCH_SPEED_TIME=1 \
    "${vars[@]}" timeout "$limit" "$fetch" "$@" "$out" "$artifact" 2>&1) || status=$?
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

  # With --id, the read takes the artifact of that id under its name, and no other: run
  # 45306887784's three artifacts of the name, the build read being a lower id made after the
  # highest, as the by-id modes list them.
  local newest newest_at highest held_ids producer="dispatch-browser-pr / $kind"
  case $kind in
    binaries)
      newest=14882677836 newest_at=2026-11-24T02:14:39Z highest=14883160012
      held_ids="14880784069, 14883160012, 14882677836" ;;
    dashboard)
      newest=14882642873 newest_at=2026-11-24T02:14:40Z highest=14882786456
      held_ids="14881607650, 14882786456, 14882642873" ;;
  esac

  echo "The $kind: --id of a re-run's lower id, made after the highest: that id is read, never the highest"
  start "$kind" by-id
  fetch_as_step 30 -- --id "$newest" --producer "$producer"
  check "exits 0 ($status)" "$(is "$status" 0)"
  check "unzips that id's files, byte for byte, and no older build's beside them" "$(same_tree)"
  check "says which artifact it read, and when it was made" \
    "$(contains "$output" "^artifact $artifact, id $newest, created_at $newest_at: [0-9]* bytes, digest sha256:[0-9a-f]\{64\}$")"
  check "reads the run's artifact list once, for this artifact's exact name" \
    "$(is "$(grep -c '^list ' "$log"):$(grep '^query' "$log")" "1:query name=$artifact")"
  check "reads that id's address alone, never the highest id's or another older one's" \
    "$(is "$(grep -c '^zip auth=yes' "$log"):$(grep -c '^old-zip' "$log")" '1:0')"
  check "reads in one attempt, held to that artifact's own size and digest" "$(is "$(grep -c '^attempt ' <<<"$output")" 1)"
  if [ "$kind" = binaries ]; then
    check "unzips connections.txt beside the binaries, holding that build's connection limit" \
      "$(is "$(cat "$out/connections.txt" 2>/dev/null || true)" 100)"
  fi
  stop

  echo "The $kind: control: the same list read by name alone takes the highest id, whose build is the older one"
  start "$kind" by-id
  fetch_as_step 30
  check "exits 0 ($status)" "$(is "$status" 0)"
  check "takes the highest id, as actions/download-artifact does" \
    "$(contains "$output" "^artifact $artifact, id $highest, the highest of the 3 the run holds under that name")"
  check "whose files are not the build at the lower id" "$(is "$(same_tree)" false)"
  stop

  echo "The $kind: an --id the run does not hold under this name: refused, naming the ids it holds, and nothing read in its place"
  start "$kind" by-id
  fetch_as_step 30 -- --id "$((newest + 1))" --producer "$producer"
  check "exits 1 ($status)" "$(is "$status" 1)"
  check "names the id, its producer, and the ids the run holds under the name" \
    "$(contains "$output" "^::error::run 7 holds no artifact named $artifact with id $((newest + 1)) (producer $producer), so nothing is read; the ids it holds under that name: $held_ids$")"
  check "reads no artifact's address" "$(is "$(grep -c '^\(zip\|old-zip\|other-zip\|blob\|old-blob\)' "$log")" 0)"
  check "unzips nothing" "$(is "$(find "$out" -type f | wc -l)" 0)"
  stop

  echo "The $kind: an --id the list holds under another name, in a list that holds every artifact of the run: refused"
  start "$kind" unfiltered
  fetch_as_step 30 -- --id 2003 --producer "$producer"
  check "exits 1 ($status)" "$(is "$status" 1)"
  check "names the id, and the one id the run holds under this name" \
    "$(contains "$output" "^::error::run 7 holds no artifact named $artifact with id 2003 (producer $producer), so nothing is read; the ids it holds under that name: 1001$")"
  check "reads no artifact's address" "$(is "$(grep -c '^\(zip\|other-zip\|blob\)' "$log")" 0)"
  stop

  echo "The $kind: an --id whose artifact has expired: refused, and no other id read in its place"
  start "$kind" by-id-expired
  fetch_as_step 30 -- --id "$newest" --producer "$producer"
  check "exits 1 ($status)" "$(is "$status" 1)"
  check "names the expired artifact by its id" "$(contains "$output" "^::error::the artifact named $artifact in run 7, id $newest, has expired")"
  check "reads no artifact's address" "$(is "$(grep -c '^\(zip\|old-zip\|blob\|old-blob\)' "$log")" 0)"
  stop

  echo "The $kind: an --id whose artifact carries no digest: refused, and no other id read in its place"
  start "$kind" by-id-nodigest
  fetch_as_step 30 -- --id "$newest" --producer "$producer"
  check "exits 1 ($status)" "$(is "$status" 1)"
  check "says the artifact carries no sha256 digest" \
    "$(contains "$output" "^::error::the artifact named $artifact in run 7, id $newest, carries no sha256 digest")"
  check "reads no artifact's address" "$(is "$(grep -c '^\(zip\|old-zip\|blob\|old-blob\)' "$log")" 0)"
  stop

  echo "The $kind: an --id on the second page of a list of 103: each page is read, and that id is read"
  start "$kind" by-id-paged
  fetch_as_step 30 -- --id "$newest" --producer "$producer"
  check "exits 0 ($status)" "$(is "$status" 0)"
  check "unzips that id's files, byte for byte, and nothing beside them" "$(same_tree)"
  check "reads the list twice, the second time its page 2" \
    "$(is "$(grep -c '^list ' "$log"):$(grep '^page' "$log")" '2:page 2')"
  check "reads that id's address alone" "$(is "$(grep -c '^zip auth=yes' "$log"):$(grep -c '^old-zip' "$log")" '1:0')"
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

# The read a leg runs for a producer the run skipped, for which its wait step (wait-in-place.sh)
# writes an empty id, as the caller dispatch-browser's leg runs it.
echo "An empty --id, a producer the run skipped: refused, naming that producer, before any request"
kind=binaries
artifact=dispatch-browser-binaries
start binaries clean
fetch_as_step 30 -- --id '' --producer 'dispatch-browser / binaries'
check "exits 1 ($status)" "$(is "$status" 1)"
check "says the producer was skipped, so the leg has no build to test" \
  "$(contains "$output" '^::error::no artifact id for dispatch-browser-binaries: its producer dispatch-browser / binaries was skipped, so this leg has no build to test$')"
check "makes no request" "$(is "$(wc -l < "$log")" 0)"
check "makes no out-dir" "$(is "$([ -e "$out" ] && echo made || echo none)" none)"
fetch_as_step 30 -- --id ''
check "without --producer: exits 1 ($status)" "$(is "$status" 1)"
check "without --producer: names the artifact" \
  "$(contains "$output" '^::error::no artifact id for dispatch-browser-binaries: its producer was skipped, so this leg has no build to test$')"
check "without --producer: makes no request" "$(is "$(wc -l < "$log")" 0)"
stop

echo "An --id that is not a whole number above 0, with no leading 0: refused before any request"
artifact=dispatch-browser-pr-binaries
start binaries by-id
for id in abc 0 00 007 -1 +5 1e3 0x10 1.5 ' 14882677836' '14882677836 ' 14882677836abc $'14882677836\n'; do
  fetch_as_step 30 -- --id "$id" --producer 'dispatch-browser-pr / binaries'
  check "refuses $(printf '%q' "$id") (exit 1, was $status)" "$(is "$status" 1)"
  check "and says what an id it reads is" \
    "$(contains "$output" "takes as --id an artifact's id, a whole number above 0 with no leading 0")"
done
check "makes no request for any of them" "$(is "$(wc -l < "$log")" 0)"
check "makes no out-dir for any of them" "$(is "$([ -e "$out" ] && echo made || echo none)" none)"
stop

echo "--producer without --id, or before it: refused before any request"
start binaries by-id
fetch_as_step 30 -- --producer 'dispatch-browser-pr / binaries'
check "without --id: exits 1 ($status)" "$(is "$status" 1)"
fetch_as_step 30 -- --producer 'dispatch-browser-pr / binaries' --id 14882677836
check "before --id: exits 1 ($status)" "$(is "$status" 1)"
check "makes no request" "$(is "$(wc -l < "$log")" 0)"
stop

echo "Called without the artifact's name: refused"
status=0
output=$("$fetch" "$work/unused" 2>&1) || status=$?
check "exits 1 ($status)" "$(is "$status" 1)"
check "says what it takes" "$(contains "$output" "takes the directory to unzip into and the artifact's exact name")"

summary "dispatch-browser-fetch-artifact.sh"
