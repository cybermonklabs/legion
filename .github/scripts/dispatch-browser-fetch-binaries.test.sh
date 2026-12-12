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
# through its first answer, end that answer short of the length it gave, or stall and then answer
# the resumed read with the whole object, as a host that ignores a range does; serve bytes whose
# digest is not the artifact's; the list hold only the run's other artifacts, hold the one read
# three times as a re-run does (out of id order, the lower ids serving an older build), hold it
# expired, hold it with no digest, or answer with every artifact of the run whatever the query
# names; or the list answer 404, a 403 that names no rate limit, or one of GitHub's rate limits,
# on every read or on its first read alone. The list is read before anything of the artifact's
# kind, so its answers are driven for the binaries alone. The script runs against it as a step
# runs it, for the caller dispatch-browser-pr, with the low-speed bound shortened to the
# stand-in's scale.
#
# The stall case has a control: the same stall with a low-speed bound longer than the case's
# limit never completes, which shows the stand-in really stalls and the bound is what ends it.
#
# The script reads through retry_fetch (.github/scripts/ci-retry.sh), which sleeps 10, 20, 40 and
# 80 seconds between its five attempts. Those waits are ci-retry.test.sh's to prove, by measuring
# them; here they would add up to 150 s to a case. So the script runs with a `sleep` on its PATH
# that writes its argument down and returns at once, and a case reads the waits the ladder asked
# for from what it wrote.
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
zip_reads = 0
list_reads = 0
# The API's refusals a mode can name, by the message each answers with; refuse below sends each,
# as a 403 but for the 429 and the 503.
API_REFUSALS = {
    "apiforbidden": "Resource not accessible by integration",
    "ratelimited": "API rate limit exceeded for installation ID 1.",
    "secondary": "You have exceeded a secondary rate limit.",
    "secondarybare": "You have exceeded a secondary rate limit.",
    "apithrottled": "Too Many Requests",
    "apibusy": "Service Unavailable",
}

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

    # The API's answer for one of API_REFUSALS, with the headers GitHub sends with it: a spent
    # budget's x-ratelimit-remaining of 0, and a secondary limit's retry-after (secondarybare,
    # the same limit with its message alone).
    def refuse(self, api_mode):
        body = json.dumps({"message": API_REFUSALS[api_mode]}).encode()
        self.send_response({"apithrottled": 429, "apibusy": 503}.get(api_mode, 403))
        if api_mode == "ratelimited":
            self.send_header("x-ratelimit-remaining", "0")
        if api_mode == "secondary":
            self.send_header("retry-after", "60")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        return self.wfile.write(body)

    def do_GET(self):
        global blob_reads, zip_reads, list_reads
        port = self.server.server_address[1]
        url = urllib.parse.urlsplit(self.path)
        if url.path == "/repos/o/r/actions/runs/7/artifacts":
            self.note("list")
            asked = urllib.parse.parse_qs(url.query).get("name")
            self.write_log(f"query name={','.join(asked) if asked else 'none'}")
            if self.headers.get("Authorization") != "Bearer test-token":
                return self.send_error(401)
            # list<refusal>: the list answers with that refusal of API_REFUSALS, or listgone with
            # a 404; listsecondaryonce gives its first read the bare secondary limit, and lists
            # the run's artifacts on every read after it.
            list_reads += 1
            list_mode = mode[len("list"):] if mode.startswith("list") else ""
            if list_mode == "secondaryonce":
                list_mode = "secondarybare" if list_reads == 1 else ""
            if list_mode == "gone":
                return self.send_error(404)
            if list_mode in API_REFUSALS:
                return self.refuse(list_mode)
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
        if self.path == "/other-zip":
            self.note("other-zip")
            return self.send_error(404)
        if self.path in ("/zip", "/old-zip"):
            self.note(self.path[1:])
            zip_reads += 1
            if self.headers.get("Authorization") != "Bearer test-token":
                return self.send_error(401)
            api_mode = mode
            if mode in ("resumesecondary", "resumebusy", "resumeplain403"):
                api_mode = {"resumesecondary": "secondarybare", "resumebusy": "apibusy",
                            "resumeplain403": "apiforbidden"}[mode] if zip_reads == 2 else ""
            if api_mode in API_REFUSALS:
                return self.refuse(api_mode)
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
            if mode == "range416" and blob_reads == 2:
                return self.send_error(416)
            # gone: the blob answers 404, an answer no retry changes; busy: 503 every time.
            if mode == "gone":
                return self.send_error(404)
            if mode == "busy":
                return self.send_error(503)
            if mode == "forbidden":
                return self.send_error(403, "Signature did not match.")
            if mode == "gateway":
                return self.send_error(504)
            if mode == "throttled":
                return self.send_error(429)
            if mode == "reset":
                self.close_connection = True
                return
            start = 0
            ranged = self.headers.get("Range", "")
            # norange: a host that ignores a range and answers with the whole object.
            if ranged.startswith("bytes=") and mode != "norange":
                start = int(ranged[len("bytes="):].split("-")[0])
            data = served
            # resumecorrupt: the read that resumes after the stall gets zeros past the stall's
            # byte, so the zip it completes fails the digest; every read after it is whole.
            if mode == "resumecorrupt" and blob_reads == 2:
                data = blob[:STALL_AT] + bytes(len(blob) - STALL_AT)
            body = data[start:]
            self.send_response(206 if start else 200)
            self.send_header("Content-Type", "application/zip")
            self.send_header("Content-Length", str(len(body)))
            if start and not (mode == "missingrange" and blob_reads == 2):
                reported_start = 0 if mode == "wrongrange" and blob_reads == 2 else start
                self.send_header("Content-Range", f"bytes {reported_start}-{len(served) - 1}/{len(served)}")
            self.end_headers()
            if mode in ("stall", "short", "norange", "resumecorrupt", "resumesecondary", "resumebusy", "resumeplain403", "range416", "wrongrange", "missingrange") and blob_reads == 1:
                self.wfile.write(body[:STALL_AT])
                self.wfile.flush()
                if mode in ("stall", "norange", "resumecorrupt"):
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

# The `sleep` retry_fetch finds on the script's PATH: it writes its argument to $work/sleeps,
# which each case starts empty, and returns at once.
mkdir "$work/bin"
cat > "$work/bin/sleep" <<SH
#!/usr/bin/env bash
echo "\$*" >> "$work/sleeps"
SH
chmod +x "$work/bin/sleep"
sleeps() { paste -sd ' ' "$work/sleeps"; }

# start <kind> <mode>: starts the stand-in for one case of the artifact <kind>, and sets $port,
# $server, $log, $out and $output_file, and empties $work/sleeps.
start() {
  local case_dir
  case_dir=$(mktemp -d "$work/case.XXXXXX")
  log="$case_dir/requests.log"
  out="$case_dir/out"
  output_file="$case_dir/output"
  : > "$log"
  : > "$work/sleeps"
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
# runs it, for the artifact named $artifact, against this case's stand-in, with the `sleep` above
# on its PATH; sets $output to what it printed and $status. Its output goes to a file and not to a
# capture. Where the case's limit ends the script, the attempt retry_fetch was running goes on,
# since `timeout` runs it in a process group of its own, and a capture would wait for that attempt
# to close its standard error.
fetch_as_step() {
  local limit=$1
  shift
  status=0
  env GITHUB_API_URL="http://127.0.0.1:$port" GITHUB_REPOSITORY=o/r GITHUB_RUN_ID=7 \
    GH_TOKEN=test-token DISPATCH_BROWSER_FETCH_SPEED_LIMIT=1000 DISPATCH_BROWSER_FETCH_SPEED_TIME=1 \
    PATH="$work/bin:$PATH" "$@" timeout "$limit" "$fetch" "$out" "$artifact" \
    > "$output_file" 2>&1 || status=$?
  output=$(cat "$output_file")
}

# same_tree: true when the case's out-dir holds the newer build of $kind's files, byte for byte,
# and no file beside them.
same_tree() { diff -r "$work/$kind/new" "$out" > /dev/null 2>&1 && echo true || echo false; }

# attempts: how many attempt lines the script printed, one for each run of its curl.
attempts() { grep -c '^attempt [0-9]*: curl exit' <<<"$output" || true; }

# cases <kind>: every case of a read of this caller's artifact dispatch-browser-pr-<kind>.
cases() {
  kind=$1
  artifact=dispatch-browser-pr-$kind

  echo "The $kind: a read that completes: one attempt, this caller's artifact, the token kept to the API's host"
  start "$kind" clean
  fetch_as_step 30
  check "exits 0 ($status)" "$(is "$status" 0)"
  check "unzips its own caller's artifact, byte for byte, and nothing beside it" "$(same_tree)"
  check "reads in one attempt" "$(is "$(attempts)" 1)"
  check "waits for nothing, since retry_fetch sleeps only after a failed attempt" \
    "$(is "$(sleeps)" '')"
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
  check "reads in two attempts" "$(is "$(attempts)" 2)"
  check "the first attempt says where it stopped, on the standard error retry_fetch passes on" \
    "$(contains "$output" '^attempt 1: curl exit 28, HTTP 200, 65536 bytes')"
  check "retry_fetch waits its first 10 s before the attempt that resumes" "$(is "$(sleeps)" 10)"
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
  check "reads in two attempts" "$(is "$(attempts)" 2)"
  check "the first attempt says the answer ended short, and where" \
    "$(contains "$output" '^attempt 1: curl exit 18, HTTP 200, 65536 bytes')"
  check "retry_fetch waits its first 10 s before the attempt that resumes" "$(is "$(sleeps)" 10)"
  check "the second attempt asks for the bytes after those" \
    "$(is "$(grep '^blob' "$log" | sed -n 2p)" 'blob auth=no range=bytes=65536-')"
  stop

  echo "The $kind: a blob host that answers the resumed read with the whole object: that attempt" \
    "cannot be continued, and the next reads from byte 0"
  start "$kind" norange
  fetch_as_step 30
  check "exits 0 ($status)" "$(is "$status" 0)"
  check "unzips the artifact, byte for byte, and nothing beside it" "$(same_tree)"
  check "reads in three attempts" "$(is "$(attempts)" 3)"
  check "the second answer is the whole object, and none was appended to the 65536-byte prefix" \
    "$(contains "$output" '^attempt 2: curl exit [0-9]*, HTTP 200, .* 65536 of [0-9]* bytes on disk')"
  check "and says the next attempt starts again from byte 0" \
    "$(contains "$output" \
      '^attempt 2 cannot be continued from byte 65536; the next attempt starts again from byte 0$')"
  check "the second attempt asks for the bytes after the stall, and the third for no range" \
    "$(is "$(grep '^blob' "$log" | sed -n 2,3p | paste -sd ' ')" \
      'blob auth=no range=bytes=65536- blob auth=no range=none')"
  check "retry_fetch waits 10 s before the second attempt and 20 s before the third" \
    "$(is "$(sleeps)" '10 20')"
  stop

  for mode in range416 wrongrange missingrange; do
    echo "The $kind: $mode resets a refused or invalid resumed range"
    start "$kind" "$mode"
    fetch_as_step 30
    check "$mode: recovers in three attempts with the first two waits" \
      "$(is "$status|$(attempts)|$(sleeps)" '0|3|10 20')"
    check "$mode: recovers the exact artifact and no error-body bytes" "$(same_tree)"
    check "$mode: requests byte 0, then the partial offset, then byte 0" \
      "$(is "$(grep '^blob' "$log" | paste -sd ' ')" \
        'blob auth=no range=none blob auth=no range=bytes=65536- blob auth=no range=none')"
    check "$mode: explicitly reports resetting the refused range to byte 0" \
      "$(contains "$output" '^attempt 2 cannot be continued from byte 65536; the next attempt starts again from byte 0$')"
    stop
  done

  echo "The $kind: a blob whose bytes, read whole from byte 0, are not the artifact's digest: refused after one download"
  start "$kind" corrupt
  fetch_as_step 30
  check "exits 1 ($status)" "$(is "$status" 1)"
  check "says the sha256 is not the one the artifact names, read from byte 0, and that no attempt follows" \
    "$(contains "$output" 'read all [0-9]* bytes from byte 0, and their sha256 is not the one the artifact names, .*: the artifact serves other bytes, so no attempt follows$')"
  check "says retry_fetch's ladder ended at an answer no retry changes" \
    "$(contains "$output" "^::error::the $artifact artifact failed on attempt 1 of 5 with an answer no retry changes (exit 1): attempt 1 read all ")"
  check "and that the artifact was not read whole in one attempt, and that no row failed" \
    "$(contains "$output" 'was not read whole in 1 attempts.*not a failed browser row')"
  check "reads the blob once" "$(is "$(grep -c '^blob' "$log")" 1)"
  check "waits for nothing" "$(is "$(sleeps)" '')"
  check "unzips nothing" "$(is "$(find "$out" -type f | wc -l)" 0)"
  stop

  echo "The $kind: a resumed read whose zip is not the artifact's digest: read again from byte 0"
  start "$kind" resumecorrupt
  fetch_as_step 30
  check "exits 0 ($status)" "$(is "$status" 0)"
  check "unzips the artifact, byte for byte, and nothing beside it" "$(same_tree)"
  check "reads in three attempts" "$(is "$(attempts)" 3)"
  check "the second attempt says the next starts again from byte 0" \
    "$(contains "$output" '^attempt 2 read all [0-9]* bytes, and their sha256 is not the one the artifact names, .*; the next attempt starts again from byte 0$')"
  check "the third attempt asks for no range" "$(is "$(grep '^blob' "$log" | sed -n 3p)" 'blob auth=no range=none')"
  check "retry_fetch waits 10 s before the second attempt and 20 s before the third" "$(is "$(sleeps)" '10 20')"
  stop

  echo "The $kind: a blob that answers 404: one request, refused naming the status"
  start "$kind" gone
  fetch_as_step 30
  check "exits 1 ($status)" "$(is "$status" 1)"
  check "reads the blob once" "$(is "$(grep -c '^blob' "$log")" 1)"
  check "its attempt line names the 404" "$(contains "$output" '^attempt 1: curl exit 22, HTTP 404, ')"
  check "says retry_fetch's ladder ended at an answer no retry changes" \
    "$(contains "$output" "^::error::the $artifact artifact failed on attempt 1 of 5 with an answer no retry changes (exit 22): attempt 1: curl exit 22, HTTP 404, ")"
  check "waits for nothing" "$(is "$(sleeps)" '')"
  check "unzips nothing" "$(is "$(find "$out" -type f | wc -l)" 0)"
  stop

  for mode in forbidden apiforbidden; do
    echo "The $kind: $mode answers 403 with no rate limit: one request"
    start "$kind" "$mode"
    fetch_as_step 30
    check "$mode: exits 1, reads the zip once and waits for nothing" \
      "$(is "$status|$(grep -c '^zip' "$log")|$(attempts)|$(sleeps)" '1|1|1|')"
    check "$mode: names the permanent answer using the shared rate-limit test" \
      "$(contains "$output" "^::error::the $artifact artifact failed on attempt 1 of 5 with an answer no retry changes (exit 22): attempt 1: HTTP 403, and neither its headers nor its message name a rate limit$")"
    check "logs no error body" "$(is "$(contains "$output" 'Signature did not match\|Resource not accessible')" false)"
    check "unzips nothing" "$(is "$(find "$out" -type f | wc -l)" 0)"
    stop
  done

  for mode in ratelimited secondary secondarybare apithrottled gateway throttled reset; do
    echo "The $kind: $mode keeps all five zip attempts"
    start "$kind" "$mode"
    fetch_as_step 30
    check "$mode: fails after five zip requests and four waits" \
      "$(is "$status|$(grep -c '^zip' "$log")|$(attempts)|$(sleeps)" '1|5|5|10 20 40 80')"
    check "$mode: no permanent 403 answer" \
      "$(is "$(contains "$output" 'neither its headers nor its message name a rate limit')" false)"
    check "unzips nothing" "$(is "$(find "$out" -type f | wc -l)" 0)"
    stop
  done

  for mode in resumesecondary resumebusy; do
    echo "The $kind: $mode keeps the partial archive, not the error body"
    start "$kind" "$mode"
    fetch_as_step 30
    check "$mode: passes after the short read, error answer and resumed read" \
      "$(is "$status|$(attempts)|$(sleeps)" '0|3|10 20')"
    check "the resumed archive is byte for byte the artifact" "$(same_tree)"
    check "the error body did not move the resume offset" \
      "$(is "$(grep '^blob' "$log" | sed -n 2p)" 'blob auth=no range=bytes=65536-')"
    check "logs no error body" "$(is "$(contains "$output" 'You have exceeded\|Service Unavailable')" false)"
    stop
  done

  echo "The $kind: an API 403 after a short read is permanent and keeps the partial bytes"
  start "$kind" resumeplain403
  fetch_as_step 30
  check "a resumed plain 403 stops on its first answer" \
    "$(is "$status|$(attempts)|$(sleeps)" '1|2|10')"
  check "the partial archive is still 65536 bytes, with no error body appended" \
    "$(contains "$output" '^attempt 2: curl exit 22, HTTP 403, .* 65536 of [0-9]* bytes on disk')"
  check "unzips nothing" "$(is "$(find "$out" -type f | wc -l)" 0)"
  stop

  echo "The $kind: a blob that answers 503 on every request: five attempts, then refused"
  start "$kind" busy
  fetch_as_step 30
  check "exits 1 ($status)" "$(is "$status" 1)"
  check "reads the blob five times" "$(is "$(grep -c '^blob' "$log")" 5)"
  check "each attempt line names the 503" "$(is "$(grep -c '^attempt [1-5]: curl exit 22, HTTP 503, ' <<<"$output")" 5)"
  check "retry_fetch waits 10, 20, 40 and 80 s between the five attempts" "$(is "$(sleeps)" '10 20 40 80')"
  check "says the artifact was not read whole in retry_fetch's five attempts" \
    "$(contains "$output" 'was not read whole in 5 attempts.*not a failed browser row')"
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
  check "reads in one attempt, held to that artifact's own size and digest" "$(is "$(attempts)" 1)"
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

# The run's artifact list, read before anything of the artifact's kind: for the binaries alone.
kind=binaries
artifact=dispatch-browser-pr-binaries
# What the stand-in's error bodies say, none of which reaches the log.
list_bodies='Resource not accessible\|Error response\|API rate limit exceeded\|You have exceeded'

for answer in listgone:404 listapiforbidden:403; do
  mode=${answer%:*}
  code=${answer#*:}
  echo "The list: $mode answers $code, an answer no retry changes: one request, and no archive is read"
  start "$kind" "$mode"
  fetch_as_step 30
  check "$mode: exits 22, reads the list once and waits for nothing" \
    "$(is "$status|$(grep -c '^list' "$log")|$(sleeps)" '22|1|')"
  check "$mode: names the $code as an answer no retry changes, on its first attempt" \
    "$(names_at "$output" "::error::run 7's list of artifacts named $artifact " \
      'attempt 1 of 5' 'answer no retry changes' "$code")"
  check "$mode: reads no artifact's address" \
    "$(is "$(grep -c '^\(zip\|old-zip\|other-zip\|blob\)' "$log")" 0)"
  check "$mode: logs no error body" "$(is "$(contains "$output" "$list_bodies")" false)"
  check "$mode: unzips nothing" "$(is "$(find "$out" -type f | wc -l)" 0)"
  stop
done

for mode in listratelimited listsecondary listsecondarybare; do
  echo "The list: $mode answers a rate-limit 403: all five attempts, and no archive is read"
  start "$kind" "$mode"
  fetch_as_step 30
  check "$mode: exits 22 after five list requests and four waits" \
    "$(is "$status|$(grep -c '^list' "$log")|$(sleeps)" '22|5|10 20 40 80')"
  check "$mode: no permanent answer" \
    "$(is "$(contains "$output" 'answer no retry changes')" false)"
  check "$mode: reads no artifact's address" \
    "$(is "$(grep -c '^\(zip\|old-zip\|other-zip\|blob\)' "$log")" 0)"
  check "$mode: logs no error body" "$(is "$(contains "$output" "$list_bodies")" false)"
  stop
done

echo "The list: a secondary rate limit on its first read alone: the next read's list is the one read"
start "$kind" listsecondaryonce
fetch_as_step 30
check "exits 0 after two list requests and one wait ($status)" \
  "$(is "$status|$(grep -c '^list' "$log")|$(sleeps)" '0|2|10')"
check "unzips its own caller's artifact, byte for byte, and nothing beside it" "$(same_tree)"
check "reads that artifact's address once, and no other's" \
  "$(is "$(grep -c '^zip auth=yes' "$log"):$(grep -c '^\(other-zip\|old-zip\)' "$log")" '1:0')"
check "logs no error body" "$(is "$(contains "$output" "$list_bodies")" false)"
stop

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

summary "dispatch-browser-fetch-artifact.sh"
