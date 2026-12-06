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
trap '[ -z "$server" ] || kill "$server" 2>/dev/null || true; [ -z "$killed" ] || kill -KILL -- "-$killed" 2>/dev/null || true; rm -rf "$work"' EXIT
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
pagination_status=0
GITHUB_ACTION=pagination GITHUB_REPOSITORY=o/r node "$script_dir/api-record-proof.cjs" evidence pagination || pagination_status=$?
check 'exactly three tap witnesses agree with recognized starts and responses' "$(is "$pagination_status" 0)"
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

echo 'case: events mode survives self-cancel helper child spawns'
# Temporary: removed with api-record-proof.cjs. After one known answer, its cancel helper starts
# a held POST and the own-run force-cancel through bin/gh, both with the events echo the helper
# sets over its caller's mode 1. The stand-in's 200 stands in for GitHub's force-cancel answer;
# the helper then waits to be cancelled, so the case ends the helper's own process group.
fresh cancel-helper
: > "$RUNNER_TEMP/api-record/trace-on"
API_TRACE_ECHO=events recorded api repos/o/r > /dev/null 2> "$RUNNER_TEMP/known.log"
cancelled=$'\tPOST\t/repos/o/r/actions/runs/123/force-cancel\t200\t'
API_TRACE_ECHO=1 GITHUB_REPOSITORY=o/r setsid node "$script_dir/api-record-proof.cjs" cancel > "$RUNNER_TEMP/cancel.log" 2>&1 &
killed=$!
for _ in $(seq 200); do
  ! grep -qF "$cancelled" "$RUNNER_TEMP/cancel.log" || break
  kill -0 "$killed" 2>/dev/null || break
  sleep 0.05
done
check 'the helper stays alive after the local force-cancel answer' "$(kill -0 "$killed" 2>/dev/null && echo true || echo false)"
check 'the held POST child wrote its early head before the cancel, the force-cancel child its head and then its terminal echo' \
  "$(python3 - "$RUNNER_TEMP/cancel.log" <<'PY'
import sys
lines = open(sys.argv[1]).read().splitlines()
def at(test):
    found = [index for index, line in enumerate(lines) if test(line)]
    assert len(found) == 1, (found, lines)
    return found[0]
cancel = '\tPOST\t/repos/o/r/actions/runs/123/force-cancel\t'
held = at(lambda line: line.startswith('api-trace-start: ') and '\tPOST\t/markdown\t' in line)
saved = at(lambda line: line == 'proof-cancel: known response saved; held start saved; cancelling only proof run 123')
early = at(lambda line: line.startswith('api-trace-start: ') and cancel in line)
terminal = at(lambda line: not line.startswith('api-trace-start: ') and cancel + '200\t' in line)
assert held < saved < early < terminal, (held, saved, early, terminal)
assert not any('\tPOST\t/markdown\t' in line and not line.startswith('api-trace-start: ') for line in lines), lines
print('true')
PY
)"
check 'the held POST is still unanswered' "$(! grep -q ' POST /markdown$' "$work/state/log" && echo true || echo false)"
kill -TERM -- "-$killed" 2>/dev/null || true
for _ in $(seq 100); do kill -0 -- "-$killed" 2>/dev/null || break; sleep 0.05; done
kill -KILL -- "-$killed" 2>/dev/null || true
wait "$killed" 2>/dev/null || true
killed=''
finish
check 'no credential in either step log' "$(! grep -F -e "$GH_TOKEN" "$RUNNER_TEMP/known.log" "$RUNNER_TEMP/cancel.log" && echo true || echo false)"
trace_status=0
trace_out=$(node "$script_dir/api-record-proof.cjs" cancel-trace "$RUNNER_TEMP/known.log" "$RUNNER_TEMP/cancel.log" "$RUNNER_TEMP/printed.log" 2>&1) ||
  trace_status=$?
printf '%s\n' "$trace_out"
check "cancel-trace matches the three record starts to the steps' own independent requests" \
  "$(is "$trace_status|$(grep -c '3 record starts match 3 independent requests' <<<"$trace_out")" '0|1')"

echo 'case: real gh draft creation sends the authorized main target and stays unpublished'
# The proof's own draft case, run as its job runs it, through gh-read.sh's recorded gh. The
# stand-in keeps the draft as GitHub does: no tag, so gh release view finds it through the
# GraphQL lookup and reads it by id. A stand-in leak engine passes the section write.
fresh draft-payload
: > "$work/state/draft"
main_commit=1111111111111111111111111111111111111111
mkdir -m 700 "$RUNNER_TEMP/api-record-proof"
echo "$main_commit" > "$RUNNER_TEMP/api-record-proof/draft-target"
printf '#!/bin/sh\ncat > /dev/null\n' > "$work/leak-engine"
chmod +x "$work/leak-engine"
draft_status=0
GITHUB_WORKSPACE=${script_dir%/.github/scripts} GITHUB_REPOSITORY=o/r GITHUB_SHA=2222222222222222222222222222222222222222 \
  RELEASE_PUSH_LEAK_ENGINE="$work/leak-engine" bash "$script_dir/api-record-proof.sh" draft \
  > "$RUNNER_TEMP/out" 2> "$RUNNER_TEMP/err" || draft_status=$?
check 'the draft case reads its draft through gh release view and completes' "$(is "$draft_status" 0)"
check 'it prints the release id that view read and the main target' \
  "$(is "$(grep '^proof-draft-created: ' "$RUNNER_TEMP/out")" "proof-draft-created: name=api-record-proof-123 release_id=2 target=$main_commit unpublished=true")"
check 'the independent peer received one unpublished draft payload, a lookup by GraphQL and id, and no tag request' \
  "$(python3 - "$work/state" "$RUNNER_TEMP/api-record/journal.jsonl" "$main_commit" <<'PY'
import json, pathlib, sys
state, journal, main = pathlib.Path(sys.argv[1]), sys.argv[2], sys.argv[3]
log = [line.split()[1:] for line in (state / 'log').read_text().splitlines()]
# The create, then gh release view's lookup: the tags route and the GraphQL lookup sent together,
# then the release by the id the lookup found.
assert log[0] == ['POST', '/repos/o/r/releases'], log
assert sorted(map(tuple, log[1:3])) == [('GET', '/repos/o/r/releases/tags/api-record-proof-123'), ('POST', '/graphql')], log
assert log[3] == ['GET', '/repos/o/r/releases/2'], log
assert not any('/git/' in path for _, path in log), log
created = json.loads((state / 'bodies').read_text().splitlines()[0])
assert created['draft'] is True and created['target_commitish'] == main
assert created['tag_name'] == created['name'] == 'api-record-proof-123'
assert created['body'].startswith('API_RECORD_PROOF_BODY_ZEBRACLOUD\n')
release = json.loads((state / 'draft-release').read_text())
assert release['draft'] is True and release['target_commitish'] == main
rows = [json.loads(line) for line in open(journal)]
status = {row['request_seq']: row['status'] for row in rows if row['kind'] == 'response'}
tags = [status[row['request_seq']] for row in rows
        if row['kind'] == 'request_start' and row['route'] == '/repos/{owner}/{repo}/releases/tags/{tag}']
assert tags and set(tags) == {'404'}, tags
print('true')
PY
)"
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
