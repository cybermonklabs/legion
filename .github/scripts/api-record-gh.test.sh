#!/usr/bin/env bash
# The recorder's Node checks and the runner's plain gh against gh-read-stand-in.py, never GitHub.
# Each case opens its own log-mode recorder under a scratch RUNNER_TEMP. API_RECORD_TEST=1
# prevents the test from finding the real Runner.Worker channel; API_RECORD_TEST_UPSTREAM
# sends the forwarder's upstream leg to the local stand-in with the API Host kept.
# The pod's PATH gh is Legion's wrapper, not the runner's gh. CI's test job runs this harness;
# cite that job's run at the tested head for runner-gh evidence, not the captured wire fixtures.
# Run: bash .github/scripts/api-record-gh.test.sh
set -euo pipefail
script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
action_dir=$script_dir/../actions/api-record
work=$(mktemp -d)
server=''
killed=''
proxy_pid=''
trap '[ -z "$server" ] || kill "$server" 2>/dev/null || true; [ -z "$killed" ] || kill -KILL -- "-$killed" 2>/dev/null || true; [ -z "$proxy_pid" ] || kill "$proxy_pid" 2>/dev/null || true; rm -rf "$work"' EXIT
# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"
# shellcheck source=.github/scripts/gh-read.sh
source "$script_dir/gh-read.sh"

node --test "$action_dir"/test/*.test.cjs
gh --version
mkdir -p "$work/state" "$work/config"
python3 "$script_dir/gh-read-stand-in.py" "$work/state" "$work/port" 2> "$work/server.err" &
server=$!
for _ in $(seq 100); do
  [ ! -s "$work/port" ] || break
  kill -0 "$server" 2>/dev/null || { cat "$work/server.err" >&2; exit 1; }
  sleep 0.05
done
[ -s "$work/port" ] || { echo 'stand-in wrote no port' >&2; exit 1; }
port=$(<"$work/port")
unset GH_HOST GITHUB_TOKEN API_RECORD_REAL_GH GH_DEBUG HTTPS_PROXY HTTP_PROXY https_proxy http_proxy
synthetic_credential=api-record-gh-synthetic-credential
export GH_CONFIG_DIR="$work/config" GH_TOKEN="$synthetic_credential"
export GH_NO_UPDATE_NOTIFIER=1 GH_PROMPT_DISABLED=1 GH_TELEMETRY=false
export API_RECORD_TEST=1 API_RECORD_TEST_CHANNEL_PID='' API_RECORD_TEST_UPSTREAM="127.0.0.1:$port"
export INPUT_MATRIX='{}'
export GITHUB_REPOSITORY=example/project GITHUB_REPOSITORY_ID=42
export GITHUB_WORKFLOW_REF=example/project/.github/workflows/test.yaml@main
export GITHUB_EVENT_NAME=pull_request GITHUB_RUN_ID=123 GITHUB_RUN_ATTEMPT=1 GITHUB_JOB=test
export API_RECORD_JOB_WORKFLOW=.github/workflows/test.yaml GH_RETRY_SECONDS=0

fresh() {
  local name=$1
  rm -rf "$work/state"
  mkdir "$work/state"
  : > "$work/state/recorder"
  : > "$work/state/log"
  export RUNNER_TEMP="$work/$name"
  mkdir "$RUNNER_TEMP"
  node "$action_dir/main.cjs" > "$RUNNER_TEMP/open.log" 2> "$RUNNER_TEMP/open.err"
  [ -f "$RUNNER_TEMP/api-record/ready" ] || { cat "$RUNNER_TEMP/open.err" >&2; exit 1; }
}
recorded() { "$RUNNER_TEMP/api-record/bin/gh" "$@"; }
# Compare the stand-in's own request log with starts/responses, not a gh debug/body trace.
trace_matches() {
  python3 - "$RUNNER_TEMP/api-record/journal.jsonl" "$work/state/log" <<'PY'
import json
import re
import sys
rows = [json.loads(line) for line in open(sys.argv[1])]
starts = [row for row in rows if row['kind'] == 'request_start']
responses = [row for row in rows if row['kind'] == 'response']
def route(value):
    value = value.split('?')[0]
    value = re.sub(r'^/repos/[^/]+/[^/]+', '/repos/{owner}/{repo}', value)
    value = re.sub(r'/releases/tags/[^/]+', '/releases/tags/{tag}', value)
    value = re.sub(r'/workflows/[^/]+', '/workflows/{workflow_id}', value)
    value = re.sub(r'/artifacts/[^/]+/zip$', '/artifacts/{artifact_id}/zip', value)
    return value
expected = sorted((line.split()[1], route(line.split()[2])) for line in open(sys.argv[2]))
actual = sorted((row['method'], row['route']) for row in starts)
assert actual == expected, (actual, expected)
assert len(starts) == len(responses), (len(starts), len(responses))
assert sorted(row['request_seq'] for row in starts) == sorted(row['request_seq'] for row in responses)
assert all(row['budget_owner_kind'] == 'actions_repository' and row['budget_owner_id'] == '42' for row in starts)
print('true')
PY
}
finish() {
  node "$action_dir/post.cjs" > "$RUNNER_TEMP/printed.log" 2> "$RUNNER_TEMP/post.err"
  check 'no credential or body sentinel in the journal or printed log' \
    "$(! grep -F -e "$GH_TOKEN" -e 'the draft' -e 'api-record-body-sentinel' -e 'api-trace-sentinel' "$RUNNER_TEMP/api-record/journal.jsonl" "$RUNNER_TEMP/printed.log" && echo true || echo false)"
  check 'the stand-in printed no traceback' "$(is "$(<"$work/server.err")" '')"
}

echo 'case: a paginated gh api records one start and one response for each page'
fresh pages
echo 3 > "$work/state/pages"
recorded api --paginate repos/o/r/pulls > "$RUNNER_TEMP/out" 2> "$RUNNER_TEMP/err"
check 'all three pages were recorded against the independent stand-in log' "$(trace_matches)"
check 'three starts and three responses' "$(is "$(python3 -c 'import json,sys; r=[json.loads(s) for s in open(sys.argv[1])]; print(sum(x["kind"]=="request_start" for x in r),sum(x["kind"]=="response" for x in r))' "$RUNNER_TEMP/api-record/journal.jsonl")" '3 3')"
finish

echo 'case: real gh follows three artifact pages through the independent tap, including numeric-repository Links'
fresh artifact-pages
echo 3 > "$work/state/artifact-pages"
: > "$RUNNER_TEMP/api-record/trace-on"
GITHUB_ACTION=pagination recorded api --paginate "repos/o/r/actions/runs/123/artifacts?per_page=1" > "$RUNNER_TEMP/out" 2> "$RUNNER_TEMP/err"
check 'the independent peer received all three real-gh requests' "$(is "$(wc -l < "$work/state/log" | tr -d ' ')" 3)"
check 'the real client returned exactly three artifact pages' "$(jq -es '[.[].artifacts[]] | length == 3' "$RUNNER_TEMP/out")"
finish

echo 'case: events echo passes through recorder gh before an answer'
# A real POST whose input the case holds open. The tap writes its api-trace-start head on bin/gh's
# stderr before forwarding the head, while the stand-in, which reads the whole chunked body
# first, can neither answer nor close. The query must reach neither trace line.
fresh events-held
: > "$RUNNER_TEMP/api-record/trace-on"
mkfifo "$RUNNER_TEMP/input"
exec 3<>"$RUNNER_TEMP/input"
API_TRACE_ECHO=events setsid "$RUNNER_TEMP/api-record/bin/gh" api --method POST 'markdown?api-trace-sentinel=1' --input - \
  < "$RUNNER_TEMP/input" > "$RUNNER_TEMP/out" 2> "$RUNNER_TEMP/err" 3>&- &
killed=$!
for _ in $(seq 200); do
  ! grep -q '^api-trace-start: ' "$RUNNER_TEMP/err" || break
  kill -0 "$killed" 2>/dev/null || break
  sleep 0.05
done
check 'the early head witness is on stderr while the POST input is still open' \
  "$(is "$(grep -c '^api-trace-start: ' "$RUNNER_TEMP/err")" 1)"
check 'before any answer or close: gh runs and printed nothing, the stand-in answered nothing, the recorder has no response' \
  "$(kill -0 "$killed" 2>/dev/null && [ ! -s "$RUNNER_TEMP/out" ] && [ ! -s "$work/state/log" ] && [ ! -e "$RUNNER_TEMP/api-trace.tsv" ] &&
    ! grep -q '"kind":"response"' "$RUNNER_TEMP/api-record/journal.jsonl" && echo true || echo false)"
printf '{"text":"api-record-body-sentinel"}' >&3
exec 3>&-
held_status=0
wait "$killed" || held_status=$?
killed=''
check "gh's own output and status pass through unchanged" "$(is "$held_status|$(<"$RUNNER_TEMP/out")" '0|{}')"
check 'one matching terminal echo follows the early head, with the actual status and rate headers' \
  "$(python3 - "$RUNNER_TEMP/err" "$RUNNER_TEMP/api-trace.tsv" <<'PY'
import sys
lines = open(sys.argv[1]).read().splitlines()
trace = open(sys.argv[2]).read().splitlines()
assert len(lines) == 2 and len(trace) == 1 and lines[1] == trace[0], (lines, trace)
assert lines[0].startswith('api-trace-start: '), lines
head, terminal = lines[0][len('api-trace-start: '):].split('\t'), lines[1].split('\t')
assert head[1:] == ['', 'api', 'api.github.com', 'POST', '/markdown', '', '', '', '', '', '', 'request_start'], head
assert terminal[0] == head[0], (head, terminal)
assert terminal[2:12] == ['api', 'api.github.com', 'POST', '/markdown', '200', '15000', '14999', '1', '1800000000', 'core'], terminal
print('true')
PY
)"
check 'no credential, query or body in the trace evidence' \
  "$(! grep -F -e "$GH_TOKEN" -e 'api-trace-sentinel' -e 'api-record-body-sentinel' "$RUNNER_TEMP/err" "$RUNNER_TEMP/api-trace.tsv" && echo true || echo false)"
check 'the recorder kept the one start and its response' "$(trace_matches)"
finish

echo "case: gh_read's three attempts at a refused route are three requests"
fresh retries
echo '404 Not Found' > "$work/state/reply"
if gh_read gh api repos/o/r/pulls > "$RUNNER_TEMP/out" 2> "$RUNNER_TEMP/err"; then rc=0; else rc=$?; fi
check 'the ladder fails after its three refused requests' "$(is "$rc|$(wc -l < "$work/state/log" | tr -d ' ')" '1|3')"
check 'each refused attempt has a start and response' "$(trace_matches)"
finish

echo 'case: gh run list, gh cache list, gh workflow run and gh release view record every request each sends'
for command in run cache workflow release; do
  fresh "$command"
  case "$command" in
    run) echo '{"workflow_runs":[],"total_count":0}' > "$work/state/body"; args=(run list --repo o/r --limit 1) ;;
    cache) echo '{"actions_caches":[],"total_count":0}' > "$work/state/body"; args=(cache list --repo o/r --limit 1) ;;
    workflow) touch "$work/state/workflow"; args=(workflow run ci.yaml --repo o/r --ref main) ;;
    release) touch "$work/state/release"; args=(release view v1 --repo o/r --json 'name,body') ;;
  esac
  if recorded "${args[@]}" > "$RUNNER_TEMP/out" 2> "$RUNNER_TEMP/err"; then rc=0; else rc=$?; fi
  check "$command exits successfully" "$(is "$rc" 0)"
  check "$command records all requests the stand-in received" "$(trace_matches)"
  finish
done

echo "case: gh release view's lookup, with no connection argument, records no cost, a bound of 1 and its basis"
check 'the lookup is bounded, not given a made-up cost' "$(python3 - "$RUNNER_TEMP/api-record/journal.jsonl" <<'PY'
import json
import sys
rows = [json.loads(line) for line in open(sys.argv[1])]
row, = [r for r in rows if r['kind'] == 'response' and r['route'] == '/graphql']
assert row['graphql_cost'] is None and row['charged_units'] is None
assert row['charge_class'] == 'charged_graphql' and row['charge_upper_bound'] == '1'
assert 'minimum one point' in row['charge_basis']
print('true')
PY
)"

echo 'case: a graphql query asking for rateLimit records its cost'
fresh graphql
echo '{"data":{"rateLimit":{"cost":7}},"sentinel":"api-record-body-sentinel"}' > "$work/state/body"
recorded api graphql -f query='query{rateLimit{cost}}' > "$RUNNER_TEMP/out" 2> "$RUNNER_TEMP/err"
check "the cost is exactly the answer's cost" "$(python3 - "$RUNNER_TEMP/api-record/journal.jsonl" <<'PY'
import json
import sys
row, = [r for r in map(json.loads, open(sys.argv[1])) if r['kind'] == 'response']
assert row['graphql_cost'] == '7' and row['charged_units'] == '7'
assert row['rate_resource'] == 'graphql'
print('true')
PY
)"
finish

echo 'case: real gh records a direct API redirect and sends its blob CONNECT through the refusing proxy'
fresh proxy-blob-redirect
touch "$work/state/blob-redirect"
python3 "$script_dir/ci-fault-proxy.py" --mode fail --hosts blob.example.invalid \
  --port 0 --port-file "$RUNNER_TEMP/proxy.port" 2> "$RUNNER_TEMP/proxy.log" &
proxy_pid=$!
for _ in $(seq 100); do
  [ ! -s "$RUNNER_TEMP/proxy.port" ] || break
  kill -0 "$proxy_pid" 2>/dev/null || { cat "$RUNNER_TEMP/proxy.log" >&2; exit 1; }
  sleep 0.05
done
[ -s "$RUNNER_TEMP/proxy.port" ] || { echo 'refusing proxy wrote no port' >&2; exit 1; }
proxy_url="http://127.0.0.1:$(<"$RUNNER_TEMP/proxy.port")"
if HTTP_PROXY="$proxy_url" http_proxy="$proxy_url" HTTPS_PROXY="$proxy_url" https_proxy="$proxy_url" \
  NO_PROXY=api.github.com,uploads.github.com no_proxy=api.github.com,uploads.github.com \
  recorded api repos/o/r/actions/artifacts/1/zip > "$RUNNER_TEMP/out" 2> "$RUNNER_TEMP/err"; then
  rc=0
else
  rc=$?
fi
kill "$proxy_pid"
wait "$proxy_pid" 2>/dev/null || true
proxy_pid=''
check 'real gh fails on the refused redirected transfer' "$([ "$rc" -ne 0 ] && echo true || echo false)"
check 'the recorder matches the direct API request in the independent stand-in log' "$(trace_matches)"
check 'only the direct API request reached the stand-in' "$(python3 - "$work/state/log" <<'PY'
import sys
requests = [line.split()[1:] for line in open(sys.argv[1])]
assert requests == [["GET", "/repos/o/r/actions/artifacts/1/zip"]], requests
print("true")
PY
)"
check 'the blob CONNECT was refused and no API request went through the proxy' "$(python3 - "$RUNNER_TEMP/proxy.log" <<'PY'
import sys
connects = [line.strip() for line in open(sys.argv[1]) if " CONNECT " in line]
assert connects == ["ci-fault-proxy: 504 CONNECT blob.example.invalid:443"], connects
print("true")
PY
)"
check 'the API response is 302 with its own rate headers, never the proxy status' "$(python3 - "$RUNNER_TEMP/api-record/journal.jsonl" <<'PY'
import json
import sys
responses = [row for row in map(json.loads, open(sys.argv[1])) if row["kind"] == "response"]
assert [(row["status"], row["rate_resource"], row["rate_remaining"]) for row in responses] == [("302", "core", "14999")]
print("true")
PY
)"
check 'no credential or body sentinel reaches the proxy evidence' \
  "$(! grep -F -e "$GH_TOKEN" -e 'api-record-body-sentinel' -e 'api-trace-sentinel' \
    "$RUNNER_TEMP/proxy.log" "$RUNNER_TEMP/out" "$RUNNER_TEMP/err" && echo true || echo false)"
finish

echo 'case: gh at GH_HOST=github.localhost through HTTP_PROXY records nothing'
fresh standin
GH_HOST=github.localhost HTTP_PROXY="http://127.0.0.1:$port" http_proxy="http://127.0.0.1:$port" NO_PROXY='' no_proxy='' \
  recorded api repos/o/r/pulls > "$RUNNER_TEMP/out" 2> "$RUNNER_TEMP/err"
check 'the request reached the stand-in but has no start' "$(python3 - "$RUNNER_TEMP/api-record/journal.jsonl" "$work/state/log" <<'PY'
import json
import sys
assert not any(r['kind'] == 'request_start' for r in map(json.loads, open(sys.argv[1])))
assert len(open(sys.argv[2]).readlines()) == 1
print('true')
PY
)"
finish

echo 'case: gh killed mid-request leaves a start and no response'
fresh killed
echo 30 > "$work/state/route-delay"
setsid "$RUNNER_TEMP/api-record/bin/gh" api repos/o/r/pulls > "$RUNNER_TEMP/out" 2> "$RUNNER_TEMP/err" &
killed=$!
for _ in $(seq 200); do
  [ ! -s "$work/state/log" ] || break
  kill -0 "$killed" 2>/dev/null || break
  sleep 0.05
done
check 'the held request reached the upstream' "$(is "$(wc -l < "$work/state/log" | tr -d ' ')" 1)"
kill -KILL -- "-$killed"
wait "$killed" 2>/dev/null || true
killed=''
check 'only the start survives the killed recorder process' "$(python3 - "$RUNNER_TEMP/api-record/journal.jsonl" <<'PY'
import json
import sys
rows = list(map(json.loads, open(sys.argv[1])))
assert sum(r['kind'] == 'request_start' for r in rows) == 1
assert not any(r['kind'] == 'response' for r in rows)
print('true')
PY
)"
finish
summary 'gh records every request through the shared unix-socket forwarder'
