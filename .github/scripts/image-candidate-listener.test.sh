#!/usr/bin/env bash
# Tests for the `Fetch the run's archives` step of image-candidate.yaml's listener job: its `run:`
# text, read from the workflow with yq, run as the runner runs a step (`bash -e`), each GitHub
# request through the step's one request function, which prints an `api-inline: ` line for the
# request's start before it is sent and one for its response after its body ends, with the time
# its headers came, each line the RFC 8785 JSON of one of contract v8's logical observations, and
# the job's close from the EXIT trap.
#
# Every case runs the real gh and curl against a stand-in GitHub, a local HTTP server written
# below, reached as gh-read.test.sh reaches its one: gh as GitHub's local host
# (GH_HOST=github.localhost, which gh calls over plain http at api.github.localhost) and curl at
# GITHUB_API_URL=http://api.github.localhost, both through HTTP_PROXY. The stand-in serves the
# run's artifact list a page of 100 at a time, answers each archive's API address with a 302 to a
# blob address on another host name (blobs.localhost) that serves the archive's zip, and can
# answer a route's first request with a 500 or no answer at all, or send each API answer's headers
# and hold its body 2 s. It logs each request it answers with the token it was sent (none, gh's
# `token`, curl's `Bearer`) and how many start and response lines the step's output held when the
# request came, and when it held a body, how many response lines the output held as the body
# went. Each list body, 500 body, blob address and extra header holds a sentinel no line may hold.
#
# Most cases run the step under a stand-in Runner.Worker (bash under that name, as
# gh-read.test.sh makes one), which the step must not read: the listener has no clock anchor, so
# its offsets and its job start stay null wherever it runs. The cases at the line limit run it
# with none and send its output through a SOCK_SEQPACKET socket, which keeps each write a message
# of its own, so a line of 4,095 bytes is seen to reach the output in one write.
#
# The digest case reads the contract's fixed vectors from
# .github/actions/api-record/testdata/canonical: each `*.input.json` array whose values lie in
# the step's range (printable ASCII but DEL, null, booleans and integers; written_at is left out,
# as logical content leaves it out) must give the vector's `.sha256` through the step's own
# digest (API_INLINE_DIGEST_OF), and one such vector at least must be there.
#
# Run from anywhere: .github/scripts/image-candidate-listener.test.sh
# It needs gh, curl, jq, yq, unzip and python3 on PATH; gh must be GitHub's own, not a wrapper
# that refuses GH_HOST. CI runs it in ci.yaml's test job.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repo_root=$(cd "$script_dir/../.." && pwd)
workflow="$repo_root/.github/workflows/image-candidate.yaml"
vectors="$repo_root/.github/actions/api-record/testdata/canonical"
work=$(mktemp -d)
server=""
trap '[ -z "$server" ] || kill "$server" 2>/dev/null || true; rm -rf "$work"' EXIT

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

for tool in gh curl jq yq unzip python3; do
  if ! command -v "$tool" > /dev/null; then
    echo "image-candidate-listener.test.sh needs $tool on PATH" >&2
    exit 1
  fi
done

TOKEN=ghs_listenertesttoken0123456789
# Contract v8's fields but written_at, in the contract's order.
COLUMNS='schema_version observation_id kind repository repository_id workflow_path workflow_revision
event_name run_id run_attempt run_attempt_started_at job_instance_id job_key job_name matrix
runner_name job_started_at step_key client request_seq method api_host route request_started_at
request_offset_ns response_at response_offset_ns status budget_owner_kind budget_owner_id
rate_resource rate_limit rate_remaining rate_used rate_reset graphql_cost charge_class
charged_units charge_upper_bound charge_basis content_creation summary'
INT64='schema_version run_attempt request_seq request_offset_ns response_offset_ns status rate_limit
rate_remaining rate_used rate_reset graphql_cost charged_units charge_upper_bound'
LIST_ROUTE='/repos/{owner}/{repo}/actions/runs/{run_id}/artifacts'
ZIP_ROUTE='/repos/{owner}/{repo}/actions/artifacts/{artifact_id}/zip'

yq '.jobs.listener.steps[] | select(.name == "Fetch the run'"'"'s archives") | .run' "$workflow" > "$work/step.sh"
if ! grep -q 'marker=api-inline' "$work/step.sh"; then
  echo "image-candidate.yaml's listener has no step named Fetch the run's archives with its lines" >&2
  exit 1
fi

# A variant of the step that takes each response's time when its call returns, after the body,
# as a late-sampling recorder would: the held-body case must fail it.
sed 's|--arg t "$(if \[ -s "$dir/at" \]; then utc "$(<"$dir/at")"; fi)"|--arg t "$(utc "$(us)")"|' "$work/step.sh" > "$work/late-step.sh"
if cmp -s "$work/step.sh" "$work/late-step.sh"; then
  echo "the late-sampling variant of the step changed nothing; its header-time source moved" >&2
  exit 1
fi
cat > "$work/stand-in.py" <<'PY'
# The stand-in GitHub: python3 stand-in.py <state dir> <port file>. Each request reads, from the
# state dir: token (the step's token), out (the file the step's output goes to), artifacts.json
# (the run's artifacts, in list order), blobs/<id>.zip, resource (the x-ratelimit-resource value of
# a list answer, `core` where absent; other answers send `core`), fail-first-<list|zip> (`500`
# or `drop`: that route's first request is answered 500, or closed with no answer) and hold-body
# (seconds: each list and archive answer's headers go at once, its body that long after, and a
# line `<kind> responses_before_body=<n>` goes to held as the body goes). It appends one
# line a request to log:
# `<epoch> <list|zip|blob|other> <path> auth=<none|token|bearer|other> starts=<n> responses=<n>`.
import http.server, json, os, re, sys, threading, time, urllib.parse
state, port_file = sys.argv[1:3]
lock = threading.Lock()

def read(name, default=None):
    try:
        with open(os.path.join(state, name)) as f:
            return f.read().strip()
    except FileNotFoundError:
        return default

class Handler(http.server.BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def log_message(self, *args):
        pass

    def printed(self):
        starts = responses = 0
        out = read("out")
        if out and os.path.exists(out):
            with open(out, errors="replace") as f:
                for line in f:
                    if line.startswith("api-inline: "):
                        starts += '"kind":"request_start"' in line
                        responses += '"kind":"response"' in line
        return starts, responses

    def answer(self, status, body=b"", headers=(), kind=None):
        hold = float(read("hold-body", "0")) if kind in ("list", "zip") else 0
        if hold and not body:
            body = b"moved"
        self.send_response(status)
        for name, value in headers:
            self.send_header(name, value)
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        if hold:
            self.wfile.flush()
            time.sleep(hold)
            with lock:
                with open(os.path.join(state, "held"), "a") as f:
                    f.write(f"{kind} responses_before_body={self.printed()[1]}\n")
        self.wfile.write(body)

    def do_GET(self):
        url = urllib.parse.urlsplit(self.path)
        host, path = url.hostname or "", url.path
        token = read("token")
        auth = self.headers.get("Authorization", "")
        who = ("none" if not auth else "token" if auth == f"token {token}"
               else "bearer" if auth == f"Bearer {token}" else "other")
        if host == "blobs.localhost" and path.startswith("/blob/"):
            kind = "blob"
        elif path == "/repos/o/r/actions/runs/7/artifacts":
            kind = "list"
        elif re.fullmatch(r"/repos/o/r/actions/artifacts/\d+/zip", path):
            kind = "zip"
        else:
            kind = "other"
        with lock:
            starts, responses = self.printed()
            log = os.path.join(state, "log")
            earlier = open(log).read().split("\n") if os.path.exists(log) else []
            seen = sum(1 for line in earlier if line.split(" ")[1:2] == [kind])
            used = 1 + sum(1 for line in earlier if line.split(" ")[1:2] in (["list"], ["zip"]))
            with open(log, "a") as f:
                f.write(f"{time.time():.3f} {kind} {self.path} auth={who} starts={starts} responses={responses}\n")
        rate = [("X-RateLimit-Limit", "5000"), ("X-RateLimit-Remaining", str(5000 - used)),
                ("X-RateLimit-Used", str(used)), ("X-RateLimit-Reset", "1800000000"),
                ("X-RateLimit-Resource", read("resource", "core") if kind == "list" else "core"),
                ("X-GitHub-Request-Id", "HEADER-SENTINEL")]
        fail = read(f"fail-first-{kind}") if seen == 0 else None
        if fail == "drop":
            self.close_connection = True
            return
        if fail == "500":
            self.answer(500, b'{"message": "Server Error BODY-SENTINEL"}', rate + [("Content-Type", "application/json")])
            return
        artifacts = json.loads(read("artifacts.json", "[]"))
        if kind == "list":
            query = urllib.parse.parse_qs(url.query)
            page, per_page = int(query["page"][0]), int(query["per_page"][0])
            body = {"total_count": len(artifacts), "artifacts": artifacts[(page - 1) * per_page:page * per_page]}
            self.answer(200, json.dumps(body).encode(), rate + [("Content-Type", "application/json")], kind)
        elif kind == "zip":
            artifact = path.split("/")[-2]
            self.answer(302, b"", rate + [("Location", f"http://blobs.localhost/blob/{artifact}?sig=BLOB-SENTINEL")], kind)
        elif kind == "blob":
            blob = os.path.join(state, "blobs", path.split("/")[-1] + ".zip")
            if os.path.exists(blob):
                self.answer(200, open(blob, "rb").read(), [("Content-Type", "application/zip")])
            else:
                self.answer(404)
        else:
            self.answer(404, b'{"message": "Not Found"}', rate)

server = http.server.ThreadingHTTPServer(("127.0.0.1", 0), Handler)
with open(port_file + ".tmp", "w") as f:
    f.write(str(server.server_address[1]))
os.rename(port_file + ".tmp", port_file)
server.serve_forever()
PY

# The run's artifacts: python3 artifacts.py <state dir> <fillers> <bad name|-> <name>...: <fillers>
# other artifacts, then each name, the first of them after the first 50 fillers so the names fall
# on both pages of a list longer than one; an older artifact of the first name (a lower id, as a
# re-run leaves one) comes first. Each archive is a zip of `image.oci.tar` holding `<name> <id>`;
# the bad name's list digest is not its zip's.
cat > "$work/artifacts.py" <<'PY'
import hashlib, io, json, os, sys, zipfile
state, fillers, bad, names = sys.argv[1], int(sys.argv[2]), sys.argv[3], sys.argv[4:]
order = [f"other-artifact-{n}" for n in range(fillers)]
if names:
    order = [names[0]] + order[:50] + [names[0]] + order[50:] + names[1:]
os.makedirs(os.path.join(state, "blobs"), exist_ok=True)
artifacts = []
for number, name in enumerate(order, start=1000):
    data = io.BytesIO()
    with zipfile.ZipFile(data, "w", zipfile.ZIP_DEFLATED) as z:
        z.writestr("image.oci.tar", f"{name} {number}\n")
    blob = data.getvalue()
    with open(os.path.join(state, "blobs", f"{number}.zip"), "wb") as f:
        f.write(blob)
    digest = hashlib.sha256(blob if name != bad else blob + b"x").hexdigest()
    artifacts.append({"id": number, "name": name, "size_in_bytes": len(blob), "digest": f"sha256:{digest}",
                      "expired": False, "archive_download_url": f"http://api.github.localhost/repos/o/r/actions/artifacts/{number}/zip",
                      "workflow_run": {"id": 7, "head_branch": "BODY-SENTINEL"}})
with open(os.path.join(state, "artifacts.json"), "w") as f:
    json.dump(artifacts, f)
PY

# Sends the step's standard output through a SOCK_SEQPACKET socket, which keeps each write a
# message of its own: python3 capture.py <messages> <out> -- <command>. Each message is a line of
# <messages>, as JSON {"bytes": n, "text": ...}; their bytes in order go to <out>.
cat > "$work/capture.py" <<'PY'
import json, socket, subprocess, sys
messages, out, command = sys.argv[1], sys.argv[2], sys.argv[4:]
reader, writer = socket.socketpair(socket.AF_UNIX, socket.SOCK_SEQPACKET)
child = subprocess.Popen(command, stdout=writer.fileno())
writer.close()
with open(messages, "w") as m, open(out, "wb") as o:
    while data := reader.recv(1 << 20):
        m.write(json.dumps({"bytes": len(data), "text": data.decode()}) + "\n")
        o.write(data)
sys.exit(child.wait())
PY

state="$work/state"
mkdir -p "$state" "$work/bin" "$work/gh-config"
printf '%s\n' "$TOKEN" > "$state/token"
python3 "$work/stand-in.py" "$state" "$work/port" &
server=$!
for _ in $(seq 50); do
  [ -s "$work/port" ] && break
  sleep 0.1
done
if [ ! -s "$work/port" ]; then
  echo "the stand-in GitHub wrote no port" >&2
  exit 1
fi
port=$(<"$work/port")
ln -s "$(command -v bash)" "$work/bin/Runner.Worker"

# github <fillers> <bad name|-> <name>...: this case's run and a fresh log.
github() {
  rm -rf "$state/blobs" "$state/log" "$state"/fail-first-* "$state/resource" "$state/hold-body" "$state/held"
  python3 "$work/artifacts.py" "$state" "$@"
}

# run_step [--no-worker] [--capture] [--late] [NAME=value...]: the step, for the envoy row unless
# the assignments say otherwise, its output in $run/out as it writes it and its errors in $run/err,
# with its status in $status. --capture sends its standard output through capture.py, which
# writes $run/out and $run/messages; --late runs the late-sampling variant of the step.
run_step() {
  local worker=yes capture='' step="$work/step.sh" sink
  while [ "${1:-}" = --no-worker ] || [ "${1:-}" = --capture ] || [ "${1:-}" = --late ]; do
    [ "$1" = --no-worker ] && worker=''
    [ "$1" = --capture ] && capture=yes
    [ "$1" = --late ] && step="$work/late-step.sh"
    shift
  done
  run="$work/run"
  rm -rf "$run"
  mkdir -p "$run/temp" "$run/tmp"
  : > "$run/out"
  : > "$run/github-output"
  : > "$run/summary"
  echo "$run/out" > "$state/out"
  sink="$run/out"
  local -a command=(bash -e "$step")
  [ -z "$worker" ] || command=("$work/bin/Runner.Worker" -c '"$@"; exit $?' worker "${command[@]}")
  if [ -n "$capture" ]; then
    command=(python3 "$work/capture.py" "$run/messages" "$run/out" -- "${command[@]}")
    sink="$run/capture-stdout"
  fi
  set +e
  timeout 120 env -i PATH="$PATH" HOME="$run" TMPDIR="$run/tmp" \
    GITHUB_REPOSITORY=o/r GITHUB_REPOSITORY_ID=42 GITHUB_RUN_ID=99 GITHUB_RUN_ATTEMPT=1 \
    GITHUB_WORKFLOW_REF=o/r/.github/workflows/image-candidate.yaml@refs/heads/main \
    GITHUB_WORKFLOW_SHA=3d3c42e5aac5ba805825da76410c181273ba90b1 GITHUB_EVENT_NAME=workflow_run \
    GITHUB_JOB=listener GITHUB_ACTION=archives RUNNER_NAME='GitHub Actions 1' RUNNER_TEMP="$run/temp" \
    GITHUB_OUTPUT="$run/github-output" GITHUB_STEP_SUMMARY="$run/summary" \
    GITHUB_API_URL=http://api.github.localhost GH_HOST=github.localhost GH_TOKEN="$TOKEN" \
    GH_CONFIG_DIR="$work/gh-config" GH_NO_UPDATE_NOTIFIER=1 GH_PROMPT_DISABLED=1 \
    HTTP_PROXY="http://127.0.0.1:$port" http_proxy="http://127.0.0.1:$port" NO_PROXY= no_proxy= \
    RUN_ID=7 ARTIFACT=envoy-image-oci OPTIONAL= IMAGE=ghcr.io/o/r/envoy LEGS=2 \
    MATRIX='{"artifact": "envoy-image-oci", "image": "envoy", "legs": 2}' \
    HEAD_SHA=1111111111111111111111111111111111111111 "$@" \
    "${command[@]}" >> "$sink" 2> "$run/err"
  status=$?
  set -e
  echo "$run/none" > "$state/out"
}

# lines: the step's observations, one JSON object a line. kinds: each one's kind and number.
lines() { sed -n 's/^api-inline: //p' "$run/out"; }
kinds() { lines | jq -r '"\(.kind) \(.request_seq // "-")"'; }
close_summary() { lines | jq -c 'select(.kind == "job_close") | .summary | del(.observation_digest)'; }
# api_log: each API request the stand-in answered, `<kind> <auth>`.
api_log() { awk '$2 == "list" || $2 == "zip" { print $2, $4 }' "$state/log"; }
expected_close() {
  printf '{"expected_request_count":"%s","last_request_seq":"%s","response_count":"%s","unacknowledged_ids":[]}' "$1" "$1" "$1"
}
# rfc8785_digest: the SHA-256 of the RFC 8785 JSON array of the lines before the close, ordered by
# observation_id, computed apart from the step with Python's json, which writes RFC 8785's bytes
# for these values (ASCII strings, integers, booleans and null).
rfc8785_digest() {
  lines | python3 -c '
import hashlib, json, sys
rows = [json.loads(line) for line in sys.stdin]
prior = sorted((r for r in rows if r["kind"] != "job_close"), key=lambda r: r["observation_id"].encode())
text = json.dumps(prior, sort_keys=True, separators=(",", ":"), ensure_ascii=False)
print(hashlib.sha256(text.encode()).hexdigest())'
}
close_digest() { lines | jq -r 'select(.kind == "job_close") | .summary.observation_digest'; }
# header_times: true when each response's time is less than 1 s after its start, which a held body
# of 2 s tells from its body's end; false otherwise, or with no response.
header_times() {
  lines | jq -s 'def us: (.[0:19] + "Z" | fromdateiso8601) * 1000000 + (.[20:26] | tonumber);
    ([.[] | select(.kind == "request_start") | {key: .request_seq, value: (.request_started_at | us)}] | from_entries) as $s
    | [.[] | select(.kind == "response") | (.response_at | us) - $s[.request_seq]] | length > 0 and all(. >= 0 and . < 1000000)'
}

echo "case: two list pages and two archive reads print four starts and four responses numbered 1 to 4 and a close of 4"
github 130 - envoy-image-oci-amd64 envoy-image-oci-arm64
run_step
check "exits 0" "$(is "$status" 0)"
check "prints the open, a start and a response for each of four requests, and the close, in that order" \
  "$(is "$(kinds | tr '\n' ' ')" 'job_open - request_start 1 response 1 request_start 2 response 2 request_start 3 response 3 request_start 4 response 4 job_close - ')"
check "the close counts four requests, four responses and the last number 4, and lists no line unprinted" \
  "$(is "$(close_summary)" "$(expected_close 4)")"
check "the stand-in answered four API requests: two list pages with gh's token and two archive reads with curl's" \
  "$(is "$(api_log | tr '\n' ' ')" 'list auth=token list auth=token zip auth=bearer zip auth=bearer ')"
check "each response holds its request's client, route and status, and the five rate headers as GitHub sent them" \
  "$(is "$(lines | jq -r 'select(.kind == "response") | [.request_seq, .client, .route, .status, .rate_limit, .rate_remaining, .rate_used, .rate_reset, .rate_resource] | join(" ")' | tr '\n' ';')" \
    "1 gh $LIST_ROUTE 200 5000 4999 1 1800000000 core;2 gh $LIST_ROUTE 200 5000 4998 2 1800000000 core;3 curl $ZIP_ROUTE 302 5000 4997 3 1800000000 core;4 curl $ZIP_ROUTE 302 5000 4996 4 1800000000 core;")"
check "each line is written before the next call: request n reaches the stand-in after n starts and n-1 responses" \
  "$(is "$(awk '$2 == "list" || $2 == "zip" { print $5, $6 }' "$state/log" | tr '\n' ' ')" \
    'starts=1 responses=0 starts=2 responses=1 starts=3 responses=2 starts=4 responses=3 ')"
check "every observation carries each contract v8 field but written_at, and no other" \
  "$(is "$(lines | jq -c 'keys' | sort -u)" "$(tr ' ' '\n' <<<"$COLUMNS" | jq -R . | jq -sc 'sort')")"
check "its INT64 columns are decimal strings and its timestamps UTC with six fractional digits" \
  "$(is "$(lines | jq --arg int "$INT64" '([.[($int | split("\n") | join(" ") | split(" "))[]]] | all(. == null or (type == "string" and test("^-?[0-9]+$"))))
    and ([.run_attempt_started_at, .job_started_at, .request_started_at, .response_at] | all(. == null or test("^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}[.][0-9]{6}Z$")))' | sort -u)" true)"
check "the job's context: its key, workflow, matrix and runner, and no job start, under a Runner.Worker too" \
  "$(is "$(lines | jq -c '[.job_key, .workflow_path, .workflow_revision, .repository, .repository_id, .run_id, .run_attempt, .event_name, .runner_name, .matrix, .job_started_at]' | sort -u)" \
    '[".github/workflows/image-candidate.yaml:listener",".github/workflows/image-candidate.yaml","3d3c42e5aac5ba805825da76410c181273ba90b1","o/r","42","99","1","workflow_run","GitHub Actions 1",{"artifact":"envoy-image-oci","image":"envoy","legs":2},null]')"
check "the job has no clock anchor: its job_open holds no summary and every offset is null" \
  "$(lines | jq -s '([.[] | select(.kind == "job_open") | .summary] == [null]) and ([.[] | .request_offset_ns, .response_offset_ns] | all(. == null))')"
check "each response's time is its headers', at or after its start" \
  "$(lines | jq -s 'def us: (.[0:19] + "Z" | fromdateiso8601) * 1000000 + (.[20:26] | tonumber);
    ([.[] | select(.kind == "request_start") | {key: .request_seq, value: (.request_started_at | us)}] | from_entries) as $s
    | [.[] | select(.kind == "response") | (.response_at | us) >= $s[.request_seq]] | length == 4 and all')"
check "each request is the repository's budget, a GET that creates nothing, charged as unknown with its REST bound" \
  "$(is "$(lines | jq -c 'select(.kind == "response") | [.budget_owner_kind, .budget_owner_id, .method, .api_host, .content_creation, .charge_class, .charge_upper_bound, .step_key]' | sort -u)" \
    '["actions_repository","42","GET","api.github.localhost",false,"unknown","1","archives"]')"
check "the close's digest is the SHA-256 of the prior lines' RFC 8785 array, computed apart with Python's json" \
  "$(is "$(close_digest)" "$(rfc8785_digest)")"
check "every line is printable ASCII, the range in which jq's compact sorted output is RFC 8785" \
  "$(is "$(LC_ALL=C grep -c '[^ -~]' <(lines) || true)" 0)"
check "no line holds the body sentinel or the token, nor the blob's grant or another header, and nothing else the step printed does" \
  "$(is "$(cat "$run/out" "$run/err" | grep -c -e BODY-SENTINEL -e BLOB-SENTINEL -e HEADER-SENTINEL -e "$TOKEN" || true)" 0)"
check "the blob store gets no token" "$(is "$(awk '$2 == "blob" { print $4 }' "$state/log" | tr '\n' ' ')" 'auth=none auth=none ')"
check "it reads the newest artifact of each name and unzips each into \$RUNNER_TEMP/oci/<name>" \
  "$(is "$(cat "$run/temp/oci/envoy-image-oci-amd64/image.oci.tar" "$run/temp/oci/envoy-image-oci-arm64/image.oci.tar" | tr '\n' ' ')" \
    'envoy-image-oci-amd64 1051 envoy-image-oci-arm64 1132 ')"
check "it names no artifact of the run but those it read" "$(is "$(grep -c other-artifact "$run/out" || true)" 0)"
check "it writes no absent output" "$(is "$(cat "$run/github-output")" '')"

echo "case: a 500 then a 200, a case of its own, prints the calls its own trace counts"
github 3 - envoy-image-oci-amd64
echo 500 > "$state/fail-first-list"
run_step
check "exits 0" "$(is "$status" 0)"
check "the stand-in's trace holds three API requests: the list twice and the archive once" \
  "$(is "$(api_log | awk '{ print $1 }' | tr '\n' ' ')" 'list list zip ')"
check "it prints a start and a response for each of them, the first answered 500" \
  "$(is "$(lines | jq -r 'select(.kind == "response") | "\(.request_seq) \(.status) \(.rate_used)"' | tr '\n' ';')" '1 500 1;2 200 2;3 302 3;')"
check "the close counts the three requests its trace holds" "$(is "$(close_summary)" "$(expected_close 3)")"
check "the second try comes a second after the first, the job's first sleep" \
  "$(awk '$2 == "list" { t[++n] = $1 } END { print (t[2] - t[1] >= 1) ? "true" : "false" }' "$state/log")"
check "the 500's body reaches no line" "$(is "$(cat "$run/out" "$run/err" | grep -c BODY-SENTINEL || true)" 0)"
check "the close's digest is the prior lines' RFC 8785 array's" "$(is "$(close_digest)" "$(rfc8785_digest)")"

echo "case: an archive read with no answer prints a response with no status, and is tried again"
github 3 - envoy-image-oci-amd64
echo drop > "$state/fail-first-zip"
run_step
check "exits 0" "$(is "$status" 0)"
check "the stand-in's trace holds the list and the archive twice" "$(is "$(api_log | awk '{ print $1 }' | tr '\n' ' ')" 'list zip zip ')"
check "the unanswered read's response has no status, time, offset, rate header or charge bound" \
  "$(is "$(lines | jq -c 'select(.kind == "response" and .request_seq == "2") | [.status, .response_at, .response_offset_ns, .rate_limit, .rate_resource, .charge_class, .charge_upper_bound, .charge_basis]')" \
    '[null,null,null,null,null,"unknown",null,null]')"
check "the close counts three requests and three responses" "$(is "$(close_summary)" "$(expected_close 3)")"

echo "case: a digest that differs fails the step"
github 3 envoy-image-oci-arm64 envoy-image-oci-amd64 envoy-image-oci-arm64
run_step
check "exits 1" "$(is "$status" 1)"
check "names the archive whose bytes are not its digest" \
  "$(contains "$(cat "$run/out")" "^::error::envoy-image-oci-arm64's archive does not hash to its digest in the list, sha256:")"
check "unzips nothing of it" "$(is "$(test -e "$run/temp/oci/envoy-image-oci-arm64" && echo there || echo absent)" absent)"
check "the close, from the EXIT trap, still counts the requests made" "$(is "$(close_summary)" "$(expected_close 3)")"

echo "case: the optional row with no archive of its artifact writes absent and reads nothing more"
github 3 - envoy-image-oci-amd64
run_step ARTIFACT=loadtest-image-oci OPTIONAL=true \
  MATRIX='{"artifact": "loadtest-image-oci", "image": "loadtest", "legs": 2, "optional": true}'
check "exits 0" "$(is "$status" 0)"
check "writes absent=true" "$(is "$(cat "$run/github-output")" 'absent=true')"
check "says so in the run summary" \
  "$(is "$(cat "$run/summary")" 'The run held no archive of loadtest-image-oci, so ghcr.io/o/r/envoy:1111111111111111111111111111111111111111 is not pushed.')"
check "the close counts its one list request" "$(is "$(close_summary)" "$(expected_close 1)")"

echo "case: a row that is not optional and finds no archive leaves the count to the push step"
github 3 - envoy-image-oci-amd64
run_step ARTIFACT=merge-window-image-oci
check "exits 0" "$(is "$status" 0)"
check "writes no absent output" "$(is "$(cat "$run/github-output")" '')"
check "unzips nothing" "$(is "$(test -e "$run/temp/oci" && echo there || echo absent)" absent)"

echo "case: a line of 4,095 bytes, newline included, is one write; one of 4,096 is a collection_error the close lists"
# The first list response's length, with a resource header of 4 bytes, sets the padding of that
# header (the stand-in sends it on list answers alone) that makes the line 4,095 bytes, and then
# one byte more. Its lines hold no offsets and fixed-width times, so every run's lines are as long.
github 3 - envoy-image-oci-amd64
run_step --no-worker
first=$(grep -m1 '"kind":"response"' "$run/out")
pad=$((4095 - ${#first} - 1))
github 3 - envoy-image-oci-amd64
printf 'core%*s\n' "$pad" '' | tr ' ' x > "$state/resource"
run_step --no-worker --capture
check "exits 0" "$(is "$status" 0)"
check "the response is printed, 4,095 bytes long" \
  "$(is "$(grep '"kind":"response"' "$run/out" | head -1 | wc -c | tr -d ' ')" 4095)"
check "and reached the output whole in one write" \
  "$(is "$(jq -r 'select(.text | startswith("api-inline: ") and contains("\"kind\":\"response\"")) | "\(.bytes) \(.text | endswith("\n"))"' "$run/messages" | head -1)" '4095 true')"
check "the close lists no line unprinted" "$(is "$(close_summary)" "$(expected_close 2)")"
github 3 - envoy-image-oci-amd64
printf 'core%*s\n' "$((pad + 1))" '' | tr ' ' x > "$state/resource"
run_step --no-worker --capture
id=$(lines | jq -r 'select(.kind == "job_open") | .job_instance_id')
check "exits 0" "$(is "$status" 0)"
check "the 4,096-byte response is not printed" \
  "$(is "$(lines | jq -r 'select(.kind == "response") | .request_seq' | tr '\n' ' ')" '2 ')"
check "a collection_error stands in its place, naming it and its length" \
  "$(is "$(lines | jq -c 'select(.kind == "collection_error") | [.observation_id, .summary]')" \
    "[\"$id/error/1\",{\"bytes\":\"4096\",\"observation_id\":\"$id/1/response\",\"reason\":\"record_too_long\"}]")"
check "the close counts both responses and lists the unprinted one" \
  "$(is "$(close_summary)" "{\"expected_request_count\":\"2\",\"last_request_seq\":\"2\",\"response_count\":\"2\",\"unacknowledged_ids\":[\"$id/1/response\"]}")"
check "the close's digest covers the printed lines alone" "$(is "$(close_digest)" "$(rfc8785_digest)")"
check "every write of the step is below 4,096 bytes" "$(is "$(jq -s 'map(.bytes) | max < 4096' "$run/messages")" true)"

echo "case: answers whose bodies come 2 s after their headers: each response's time is its headers', its line follows its body"
github 3 - envoy-image-oci-amd64
echo 2 > "$state/hold-body"
run_step
check "exits 0" "$(is "$status" 0)"
check "the stand-in held two API answers: the list page through gh and the archive's 302 through curl" \
  "$(is "$(api_log | tr '\n' ' ')" 'list auth=token zip auth=bearer ')"
check "each response_at is less than 1 s after its request_started_at: the time its headers came, for both clients" "$(header_times)"
check "no response line is printed before its body has ended" \
  "$(is "$(tr '\n' ' ' < "$state/held")" 'list responses_before_body=0 zip responses_before_body=1 ')"
check "the close counts both requests" "$(is "$(close_summary)" "$(expected_close 2)")"
github 3 - envoy-image-oci-amd64
echo 2 > "$state/hold-body"
run_step --late
check "the late-sampling variant still exits 0" "$(is "$status" 0)"
check "and fails the header-time check: its response times fall after the held bodies" "$(is "$(header_times)" false)"

echo "case: the step's digest of each in-range vector of testdata/canonical is the vector's"
in_range=0
for input in "$vectors"/*.input.json; do
  [ -e "$input" ] || continue
  # An array of rows whose strings and keys are printable ASCII but DEL and whose numbers are
  # integers, written_at left out.
  if [ "$(jq 'type == "array" and ([.. | strings, (objects | keys[])] | all(test("^[ -~]*$")))
      and ([.. | numbers] | all(. == floor and fabs < 9007199254740992))' "$input")" != true ]; then
    continue
  fi
  in_range=$((in_range + 1))
  name=$(basename "$input" .input.json)
  # The rows as a log might give them: last first, each twice, its keys in reverse order. The
  # step's digest orders, deduplicates and sorts them back.
  jq '(reverse + reverse)[] | del(.written_at) | to_entries | reverse | from_entries' "$input" > "$work/rows.json"
  github 3 - envoy-image-oci-amd64
  run_step API_INLINE_DIGEST_OF="$work/rows.json"
  check "$name: exits 0" "$(is "$status" 0)"
  check "$name: prints the vector's SHA-256" "$(is "$(cat "$run/out")" "$(tr -d '[:space:]' < "$vectors/$name.sha256")")"
  check "$name: makes no request and prints no line" "$(is "$(cat "$state/log" 2>/dev/null; lines)" '')"
done
check "one vector of testdata/canonical at least lies in the step's range" "$([ "$in_range" -ge 1 ] && echo true || echo false)"

summary "image-candidate.yaml's listener step"
