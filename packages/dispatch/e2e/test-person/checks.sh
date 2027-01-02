#!/usr/bin/env bash
set -euo pipefail

usage() {
  cat >&2 <<'EOF'
Usage: checks.sh <new records directory> [isolated] [single-node]

Run the person sign-in checks on a new issuer and new Dispatch stores, and print one line of JSON
for each observation. With no stack named, run both.

Stacks:
  isolated     Dispatch started by packages/dispatch/e2e/run-server.sh with DISPATCH_E2E_SIGNIN=issuer
  single-node  packages/envoy/scripts/dev-stack.sh --person-signin, with the same issuer

Observations, each run on every stack named and written <stack>/<id>:
  1   the enrolled person signs in with the right password in a real browser
  2   a wrong password is refused by the issuer, and Dispatch sets no session cookie
  3a  an account that is not enrolled is refused by the issuer
  3b  an account outside the group is refused by Dispatch
  4a  a name in login_hint, the query and the X-Dispatch-User header does not change who signs in
  4b  the X-Dispatch-User header with no session is refused
  6   the person's moves to Backlog and to Todo are events of the person in the feed the daemon
      reads, and rows of the stack's Dispatch store
  7a  an agent session's move fails that event test, for its actor only
  7b  the person's event of another issue fails it, for its issue only
  7c  an event at or below the head read before the move fails it, for its order only
  8   the person answers an agent's ask: the person's ask.answered event in the feed and the store
  9   the person approves the issue's document after an agent asked: the person's artifact.approved
      event in the feed and the store
Then, on the isolated stack only:
  5   (through token-relay.py, a second Dispatch) the same relay in pass mode signs in; a token of
      another issuer and a token for another audience, signed by the key the trusted issuer
      publishes, are refused by Dispatch
And last: the records directory holds no secret of the run.

The records directory gets the commit (commit.txt), every driver line (driver-*.json), every event
test line (check-*.json), every raw answer of GET /api/v2/events (events-*.json) and every other
read (answer-*.json, store-*.jsonl), each with its read time (*.read-at), the relay's token
records, the seeding answers, the issuer's and each Dispatch's log, and observations.jsonl. The
passwords, client secrets, keys and tokens stay in a directory under TMPDIR that the run removes.

Environment:
  TEST_PERSON_PG_DSN        postgres:// URL of a PostgreSQL 18 server on this machine with pgvector
                            and pg_textsearch (shared_preload_libraries=pg_textsearch), as a user
                            that creates databases; each stack gets new databases, dropped at exit
  TEST_PERSON_DISPATCH_BIN  the dispatch binary for the isolated stack (go build -tags testhooks)
  TEST_PERSON_STACK_BIN     the directory of dev-stack.sh --build-only, for the single-node stack
  TEST_PERSON_ARCHIVES, TEST_PERSON_CHROMIUM, TEST_PERSON_TIMEOUT_MS as in start-issuer.sh and driver.ts
Under GitHub Actions (GITHUB_ACTIONS=true) each password and secret is masked in the job's log.
Exit 0 when every observation passes, 1 when one fails.
EOF
}

[[ $# -ge 1 && $1 != -* ]] || {
  usage
  exit 2
}
records=$1
shift
stacks=("$@")
[[ ${#stacks[@]} -gt 0 ]] || stacks=(isolated single-node)
for stack in "${stacks[@]}"; do
  [[ $stack == isolated || $stack == single-node ]] || {
    usage
    exit 2
  }
done

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
e2e_dir="$(cd "$here/.." && pwd)"
repo_root="$(cd "$e2e_dir/../../.." && pwd)"
: "${TEST_PERSON_PG_DSN:?TEST_PERSON_PG_DSN must name the PostgreSQL server for the stores}"
for tool in bun curl jq psql python3 openssl setsid; do
  command -v "$tool" >/dev/null || {
    echo "checks.sh: $tool is required on PATH" >&2
    exit 2
  }
done
for stack in "${stacks[@]}"; do
  if [[ $stack == isolated && ! -x ${TEST_PERSON_DISPATCH_BIN:-} ]]; then
    echo "checks.sh: TEST_PERSON_DISPATCH_BIN must name the dispatch binary for the isolated stack" >&2
    exit 2
  fi
  if [[ $stack == single-node && ! -d ${TEST_PERSON_STACK_BIN:-} ]]; then
    echo "checks.sh: TEST_PERSON_STACK_BIN must name the directory of dev-stack.sh --build-only" >&2
    exit 2
  fi
done
if [[ -e $records ]] && [[ -n "$(ls -A "$records" 2>/dev/null)" ]]; then
  echo "checks.sh: $records is not empty; name a new directory" >&2
  exit 2
fi
mkdir -p "$records/logs" "$records/evidence"
records="$(cd "$records" && pwd -P)"
work="$(mktemp -d "${TMPDIR:-/tmp}/test-person.XXXXXX")"
chmod 700 "$work"
run_id="$(od -An -N4 -tx1 /dev/urandom | tr -d ' \n')"
email=test.person@example.com
agent_token=e2e-token
groups=()
databases=()
stack_pid=""
issuer_pid=""
failures=0
export TEST_PERSON_EVIDENCE="$records/evidence"
export TEST_PERSON_TIMEOUT_MS="${TEST_PERSON_TIMEOUT_MS:-30000}"

cleanup() {
  local status=$? group waited=0
  trap - EXIT INT TERM
  if [[ -n $stack_pid ]] && kill -0 "$stack_pid" 2>/dev/null; then
    kill -TERM "$stack_pid" 2>/dev/null || true
    while kill -0 "$stack_pid" 2>/dev/null && ((waited < 120)); do
      sleep 0.5
      waited=$((waited + 1))
    done
    kill -- "-$stack_pid" 2>/dev/null || true
  fi
  for group in "${groups[@]}"; do
    kill -- "-$group" 2>/dev/null || true
  done
  [[ -z $issuer_pid ]] || kill -- "-$issuer_pid" 2>/dev/null || kill "$issuer_pid" 2>/dev/null || true
  wait 2>/dev/null || true
  for database in "${databases[@]}"; do
    psql "$TEST_PERSON_PG_DSN" -Xqc "DROP DATABASE IF EXISTS $database WITH (FORCE)" >/dev/null 2>&1 || true
  done
  rm -rf -- "$work"
  exit "$status"
}
trap cleanup EXIT
trap 'exit 130' INT TERM

stamp() { date -u +%Y-%m-%dT%H:%M:%S.%3NZ; }

free_port() {
  python3 -I -c 'import socket
s = socket.socket()
s.bind(("127.0.0.1", 0))
print(s.getsockname()[1])
s.close()'
}

mask() {
  local file
  [[ ${GITHUB_ACTIONS:-} == true ]] || return 0
  for file in "$@"; do
    if [[ -s $file ]]; then printf '::add-mask::%s\n' "$(tr -d '\n' <"$file")"; fi
  done
}

database_url() {
  DSN="$TEST_PERSON_PG_DSN" python3 -I -c 'import os, sys, urllib.parse as u
p = u.urlsplit(os.environ["DSN"])
print(u.urlunsplit(p._replace(path="/" + sys.argv[1])))' "$1"
}

new_database() {
  local name="tp_${run_id}_$1"
  psql "$TEST_PERSON_PG_DSN" -Xqc "CREATE DATABASE $name" >/dev/null
  databases+=("$name")
  created_url="$(database_url "$name")"
}

start_group() {
  local log=$1
  shift
  setsid "$@" </dev/null >"$log" 2>&1 &
  started=$!
  groups+=("$started")
}

wait_for() {
  local what=$1 pid=$2 seconds=$3 waited=0
  shift 3
  until "$@" >/dev/null 2>&1; do
    kill -0 "$pid" 2>/dev/null || {
      echo "checks.sh: $what stopped before it was ready" >&2
      return 1
    }
    ((waited < seconds * 2)) || {
      echo "checks.sh: $what was not ready within $seconds s" >&2
      return 1
    }
    sleep 0.5
    waited=$((waited + 1))
  done
}

line_in() { awk -v pattern="$2" '$0 ~ pattern { found = 1 } END { exit !found }' "$1"; }

observe() {
  local id=$1 name=$2 pass=$3 detail=$4 line
  line="$(jq -cn --arg id "$id" --arg name "$name" --argjson pass "$pass" --argjson detail "$detail" --arg at "$(stamp)" \
    '{observation: $id, name: $name, pass: $pass, at: $at, detail: $detail}')"
  printf '%s\n' "$line" | tee -a "$records/observations.jsonl"
  [[ $pass == true ]] || failures=$((failures + 1))
}

drive() {
  local label=$1 person=$2 url=$3
  shift 3
  TEST_PERSON_DISPATCH_URL="$url" TEST_PERSON_FILE="$person" \
    bun "$here/driver.ts" "$@" >"$records/driver-$label.json" 2>"$records/driver-$label.err" || true
  [[ -s $records/driver-$label.json ]] || printf '{"step":"failed","label":"%s"}\n' "$label" >"$records/driver-$label.json"
  jq -cs 'last' "$records/driver-$label.json"
}

check() {
  local label=$1 url=$2 token_file=$3 status=0
  shift 3
  TEST_PERSON_DISPATCH_URL="$url" TEST_PERSON_AGENT_TOKEN_FILE="$token_file" \
    TEST_PERSON_RAW_ANSWER="$records/events-$label.json" \
    "$here/check-event.sh" "$@" >"$records/check-$label.json" 2>"$records/check-$label.err" || status=$?
  [[ -s $records/check-$label.json ]] || printf '{"check":"event","pass":false,"failed":["no answer"]}\n' >"$records/check-$label.json"
  jq -c --argjson exit "$status" --arg read_at "$(awk '{ print $NF }' "$records/events-$label.json.read-at" 2>/dev/null)" \
    '. + {exit: $exit, read_at: $read_at}' "$records/check-$label.json"
}

agent_call() {
  local label=$1 url=$2 token_file=$3 method=$4 path=$5 body=$6 status auth="$work/agent-auth"
  printf 'Authorization: Bearer %s\n' "$(tr -d '\n' <"$token_file")" >"$auth"
  status="$(curl -sS --max-time 60 -o "$records/answer-$label.json" -w '%{http_code}' -X "$method" -H "@$auth" \
    -H 'Content-Type: application/json' --data-binary "$body" "$url$path")"
  rm -f -- "$auth"
  printf '%s\n' "$status"
}

seed() {
  local label=$1 url=$2 token_file=$3 status
  status="$(agent_call "$label-project" "$url" "$token_file" POST /api/v1/projects \
    "$(jq -cn --arg email "$email" '{key: "TP", name: "Test person", default_assignee: $email, actor: {kind: "session", id: "seed-session"}}')")"
  [[ $status == 201 ]] || return 1
  for title in "A move made by a person" "Another issue"; do
    status="$(agent_call "$label-issue-${title%% *}" "$url" "$token_file" POST /api/v2/issues \
      "$(jq -cn --arg title "$title" '{project: "TP", title: $title, spec: "The spec.\n", force: true, actor: {kind: "session", id: "seed-session"}}')")"
    [[ $status == 201 ]] || return 1
  done
}

signed_in() { jq -e --arg email "$email" '.outcome == "signed-in" and .whoami == $email and .session_cookie == true' >/dev/null <<<"$1"; }

move_and_check() {
  local label=$1 url=$2 token_file=$3 person=$4 issue=$5 expect=$6 moved
  shift 6
  moved="$(drive "$label" "$person" "$url" move "$issue" "$@")"
  jq -e '.event.id' >/dev/null <<<"$moved" || {
    printf '{"moved":%s,"check":null}\n' "$moved"
    return 0
  }
  printf '{"moved":%s,"check":%s}\n' "$moved" \
    "$(check "$label" "$url" "$token_file" "$(jq -r .event.id <<<"$moved")" "$issue" "$(jq -r .head_before <<<"$moved")" "$email" "$expect")"
}

store_rows() {
  local label=$1 database=$2 ids=$3
  printf 'SELECT on events where id in (%s), read at %s\n' "$ids" "$(stamp)" >"$records/store-$label-rows.jsonl.read-at"
  psql "$(database_url "$database")" -XAtc "select json_build_object('id', id, 'seq', seq, 'issue_key', issue_key, 'type', type, 'actor', actor)
    from events where id in ($ids) order by id" >"$records/store-$label-rows.jsonl" 2>"$records/store-$label-rows.err" || true
}

control_fails_only() {
  jq -e --argjson expected "$2" '.exit == 1 and .pass == false and .failed == $expected' >/dev/null <<<"$1"
}

start_issuer() {
  local started_at
  started_at="$(stamp)"
  "$here/start-issuer.sh" "$work/issuer" >"$records/issuer.json" 2>"$records/logs/start-issuer.err"
  issuer_pid="$(jq -r .pid "$records/issuer.json")"
  issuer_dir="$(jq -r .dir "$records/issuer.json")"
  "$here/enrol-person.sh" "$records/issuer.json" "$email" >"$records/person.json"
  person="$records/person.json"
  "$here/enrol-person.sh" "$records/issuer.json" outsider@example.com --outside-group >"$records/outsider.json"
  (umask 077 && od -An -N24 -tx1 /dev/urandom | tr -d ' \n' >"$work/wrong-password")
  mask "$issuer_dir/client-secret" "$issuer_dir/other-client-secret" "$issuer_dir/admin-password" "$issuer_dir"/people/*.password "$work/wrong-password"
  jq -c --arg started_at "$started_at" '{issuer, client_id, group, provider, keycloak, started_at: $started_at}' "$records/issuer.json"
}

count_in() { awk -v pattern="$2" '$0 ~ pattern { n++ } END { print n + 0 }' "$1" 2>/dev/null || echo 0; }

read_answer() {
  local label=$1 url=$2 token_file=$3 path=$4 auth="$work/read-auth"
  printf 'Authorization: Bearer %s\n' "$(tr -d '\n' <"$token_file")" >"$auth"
  printf 'GET %s read at %s\n' "$path" "$(stamp)" >"$records/answer-$label.json.read-at"
  curl -fsS --max-time 30 -H "@$auth" -o "$records/answer-$label.json" "$url$path" || true
  rm -f -- "$auth"
}

person_checks() {
  local stack=$1 url=$2 token_file=$3 dispatch_log=$4 database=$5 line before after detail
  local invalid
  invalid="LOGIN_ERROR.*userId=\"$(jq -r .subject "$person")\".*error=\"invalid_user_credentials\""
  local unknown='LOGIN_ERROR.*error="user_not_found".*username="stranger@example.com"'
  local not_member='"message":"dispatch: sign-in refused".*"email":"outsider@example.com","reason":"not-member"'

  line="$(drive "$stack-sign-in" "$person" "$url" sign-in)"
  if signed_in "$line"; then observe "$stack/1" "the enrolled person signs in" true "$line"; else observe "$stack/1" "the enrolled person signs in" false "$line"; fi
  seed "$stack" "$url" "$token_file" || observe "$stack/seed" "seed project TP and issues TP-1, TP-2" false '{}'

  before="$(count_in "$issuer_dir/keycloak.log" "$invalid")"
  line="$(drive "$stack-wrong-password" "$person" "$url" sign-in --password-file "$work/wrong-password")"
  after="$(count_in "$issuer_dir/keycloak.log" "$invalid")"
  detail="$(jq -c --argjson before "$before" --argjson after "$after" \
    '{refused_by: (if .outcome == "refused-by-issuer" then "issuer" elif .outcome == "refused-by-dispatch" then "dispatch" else null end), driver: ., issuer_events_invalid_user_credentials: {before: $before, after: $after}}' <<<"$line")"
  if jq -e '.refused_by == "issuer" and (.driver.issuer_message | test("invalid username or password"; "i")) and .driver.reached_callback == false and .driver.session_cookie == false and .driver.whoami == null and .issuer_events_invalid_user_credentials.after > .issuer_events_invalid_user_credentials.before' >/dev/null <<<"$detail"; then
    observe "$stack/2" "a wrong password is refused by the issuer; Dispatch sets no session cookie" true "$detail"
  else
    observe "$stack/2" "a wrong password is refused by the issuer; Dispatch sets no session cookie" false "$detail"
  fi

  before="$(count_in "$issuer_dir/keycloak.log" "$unknown")"
  line="$(drive "$stack-not-enrolled" "$person" "$url" sign-in --login stranger@example.com --password-file "$work/wrong-password")"
  after="$(count_in "$issuer_dir/keycloak.log" "$unknown")"
  detail="$(jq -c --argjson before "$before" --argjson after "$after" \
    '{refused_by: (if .outcome == "refused-by-issuer" then "issuer" elif .outcome == "refused-by-dispatch" then "dispatch" else null end), driver: ., issuer_events_user_not_found: {before: $before, after: $after}}' <<<"$line")"
  if jq -e '.refused_by == "issuer" and .driver.reached_callback == false and .driver.session_cookie == false and .issuer_events_user_not_found.after > .issuer_events_user_not_found.before' >/dev/null <<<"$detail"; then
    observe "$stack/3a" "an account that is not enrolled is refused by the issuer" true "$detail"
  else
    observe "$stack/3a" "an account that is not enrolled is refused by the issuer" false "$detail"
  fi

  before="$(count_in "$dispatch_log" "$not_member")"
  line="$(drive "$stack-outside-group" "$records/outsider.json" "$url" sign-in)"
  after="$(count_in "$dispatch_log" "$not_member")"
  detail="$(jq -c --argjson before "$before" --argjson after "$after" \
    '{refused_by: (if .outcome == "refused-by-issuer" then "issuer" elif .outcome == "refused-by-dispatch" then "dispatch" else null end), driver: ., dispatch_logged_not_member: {before: $before, after: $after}}' <<<"$line")"
  if jq -e '.refused_by == "dispatch" and .driver.callback_status == 403 and .driver.session_cookie == false and .driver.whoami == null and .dispatch_logged_not_member.after > .dispatch_logged_not_member.before' >/dev/null <<<"$detail"; then
    observe "$stack/3b" "an account outside the group is refused by Dispatch" true "$detail"
  else
    observe "$stack/3b" "an account outside the group is refused by Dispatch" false "$detail"
  fi

  line="$(drive "$stack-hint" "$person" "$url" sign-in --hint intruder@example.com)"
  if signed_in "$line"; then
    observe "$stack/4a" "intruder@example.com in login_hint, the query and X-Dispatch-User changes nobody: whoami is the person" true "$line"
  else
    observe "$stack/4a" "intruder@example.com in login_hint, the query and X-Dispatch-User changes nobody: whoami is the person" false "$line"
  fi
  printf 'GET /auth/whoami with X-Dispatch-User and no cookie, read at %s\n' "$(stamp)" >"$records/answer-$stack-header-only.json.read-at"
  line="$(curl -sS --max-time 30 -o "$records/answer-$stack-header-only.json" -w '%{http_code}' -H "X-Dispatch-User: $email" "$url/auth/whoami")"
  detail="$(jq -cn --arg status "$line" --rawfile answer "$records/answer-$stack-header-only.json" '{status: $status, answer: $answer}')"
  if [[ $line == 401 ]]; then
    observe "$stack/4b" "X-Dispatch-User naming the person, with no session, is refused" true "$detail"
  else
    observe "$stack/4b" "X-Dispatch-User naming the person, with no session, is refused" false "$detail"
  fi

  local backlog todo other agent_event earlier head ids
  backlog="$(move_and_check "$stack-move-backlog" "$url" "$token_file" "$person" TP-1 backlog status backlog)"
  todo="$(move_and_check "$stack-move-todo" "$url" "$token_file" "$person" TP-1 todo status todo)"
  ids="$(jq -sr '[.[].moved.event.id // 0] | join(",")' <<<"$backlog$todo")"
  printf 'SELECT on events where id in (%s), read at %s\n' "$ids" "$(stamp)" >"$records/store-$stack-rows.jsonl.read-at"
  psql "$(database_url "$database")" -XAtc "select json_build_object('id', id, 'seq', seq, 'issue_key', issue_key, 'type', type, 'actor', actor)
    from events where id in ($ids) order by id" >"$records/store-$stack-rows.jsonl" 2>"$records/store-$stack-rows.err" || true
  detail="$(jq -sc --slurpfile rows "$records/store-$stack-rows.jsonl" --arg database "$database" \
    '{backlog: .[0], todo: .[1], store: {database: $database, rows: $rows}}' <<<"$backlog$todo")"
  if jq -e --arg email "$email" '
      (.backlog.moved.answered_status == 200 and .todo.moved.answered_status == 200)
      and (.backlog.check.exit == 0 and .backlog.check.pass == true and .todo.check.exit == 0 and .todo.check.pass == true)
      and (.store.rows | length == 2)
      and (.store.rows | all(.type == "issue.updated" and .issue_key == "TP-1" and .actor.kind == "user" and .actor.id == $email and .actor.proven == true))' >/dev/null <<<"$detail"; then
    observe "$stack/6" "the person's moves to Backlog and Todo are the person's events in the daemon's feed and rows of the stack's store" true "$detail"
  else
    observe "$stack/6" "the person's moves to Backlog and Todo are the person's events in the daemon's feed and rows of the stack's store" false "$detail"
  fi

  line="$(agent_call "$stack-control-agent-patch" "$url" "$token_file" PATCH /api/v2/issues/TP-1 '{"status":"backlog","actor":{"kind":"session","id":"control-session"}}')"
  read_answer "$stack-control-agent-events" "$url" "$token_file" "/api/v2/issues/TP-1/events?after=$(jq -r '.moved.event.seq // 0' <<<"$todo")&limit=50"
  agent_event="$(jq -r '[.items[]? | select(.type == "issue.updated")][0].id // 0' "$records/answer-$stack-control-agent-events.json" 2>/dev/null || echo 0)"
  line="$(check "$stack-control-agent" "$url" "$token_file" "$agent_event" TP-1 "$(jq -r '.moved.event.id // 0' <<<"$todo")" "$email" backlog)"
  if control_fails_only "$line" "$(jq -cn --arg email "$email" '["actor kind is session, not user", "actor id is control-session, not \($email)", "actor proven is null, not true"]')"; then
    observe "$stack/7a" "control: an agent session's move fails the event test, for its actor only" true "$line"
  else
    observe "$stack/7a" "control: an agent session's move fails the event test, for its actor only" false "$line"
  fi

  other="$(drive "$stack-move-other" "$person" "$url" move TP-2 status backlog)"
  line="$(check "$stack-control-other-issue" "$url" "$token_file" "$(jq -r '.event.id // 0' <<<"$other")" TP-1 "$(jq -r '.head_before // 0' <<<"$other")" "$email" backlog)"
  detail="$(jq -c --argjson moved "$other" '{moved: $moved, check: .}' <<<"$line")"
  if control_fails_only "$line" '["issue is TP-2, not TP-1"]'; then
    observe "$stack/7b" "control: the person's event of another issue fails the event test, for its issue only" true "$detail"
  else
    observe "$stack/7b" "control: the person's event of another issue fails the event test, for its issue only" false "$detail"
  fi

  earlier="$(jq -r '.moved.event.id // 0' <<<"$backlog")"
  head="$(jq -r '.moved.head_before // 0' <<<"$todo")"
  line="$(check "$stack-control-earlier" "$url" "$token_file" "$earlier" TP-1 "$head" "$email" backlog)"
  if control_fails_only "$line" "$(jq -cn --arg id "$earlier" --arg head "$head" '["id \($id) is not above the head \($head) read before the move"]')"; then
    observe "$stack/7c" "control: an older event (the backlog move, tested against the head read before the todo move) fails the event test, for its order only" true "$line"
  else
    observe "$stack/7c" "control: an older event (the backlog move, tested against the head read before the todo move) fails the event test, for its order only" false "$line"
  fi

  local ask_id artifact_id asked requested answered approved
  asked="$(agent_call "$stack-ask" "$url" "$token_file" POST /api/v1/issues/TP-1/asks \
    '{"question":"Ship the change now?","options":[{"label":"Ship"},{"label":"Hold"}],"actor":{"kind":"session","id":"seed-session"}}')"
  ask_id="$(jq -r '.id // "none"' "$records/answer-$stack-ask.json" 2>/dev/null || echo none)"
  answered="$(move_and_check "$stack-move-answer" "$url" "$token_file" "$person" TP-1 "answer:$ask_id" answer "$ask_id" Ship)"
  store_rows "$stack-answer" "$database" "$(jq -r '.moved.event.id // 0' <<<"$answered")"
  detail="$(jq -c --arg asked "$asked" --arg ask_id "$ask_id" --slurpfile rows "$records/store-$stack-answer-rows.jsonl" --arg database "$database" \
    '{ask: {status: ($asked | tonumber? // $asked), id: $ask_id}, answer: ., store: {database: $database, rows: $rows}}' <<<"$answered")"
  if jq -e --arg email "$email" '
      (.ask.status == 201 or .ask.status == 200)
      and (.answer.moved.answered_status >= 200 and .answer.moved.answered_status < 300)
      and (.answer.check.exit == 0 and .answer.check.pass == true and .answer.check.event.answer.selected == ["Ship"])
      and (.store.rows | length == 1)
      and (.store.rows | all(.type == "ask.answered" and .issue_key == "TP-1" and .actor.kind == "user" and .actor.id == $email and .actor.proven == true))' >/dev/null <<<"$detail"; then
    observe "$stack/8" "the person's answer to an agent's ask is the person's ask.answered event in the daemon's feed and a row of the stack's store" true "$detail"
  else
    observe "$stack/8" "the person's answer to an agent's ask is the person's ask.answered event in the daemon's feed and a row of the stack's store" false "$detail"
  fi

  artifact_id="$(jq -r '.primary_artifact_id // "none"' "$records/answer-$stack-issue-A.json" 2>/dev/null || echo none)"
  requested="$(agent_call "$stack-approval-request" "$url" "$token_file" POST "/api/v1/artifacts/$artifact_id/approval-requests" \
    '{"actor":{"kind":"session","id":"seed-session"}}')"
  approved="$(move_and_check "$stack-move-approve" "$url" "$token_file" "$person" TP-1 "approve:$artifact_id" approve)"
  store_rows "$stack-approve" "$database" "$(jq -r '.moved.event.id // 0' <<<"$approved")"
  detail="$(jq -c --arg requested "$requested" --arg artifact_id "$artifact_id" --slurpfile rows "$records/store-$stack-approve-rows.jsonl" --arg database "$database" \
    '{approval_request: {status: ($requested | tonumber? // $requested), document: $artifact_id}, approve: ., store: {database: $database, rows: $rows}}' <<<"$approved")"
  if jq -e --arg email "$email" '
      (.approval_request.status == 201 or .approval_request.status == 200)
      and (.approve.moved.answered_status >= 200 and .approve.moved.answered_status < 300)
      and (.approve.check.exit == 0 and .approve.check.pass == true)
      and (.store.rows | length == 1)
      and (.store.rows | all(.type == "artifact.approved" and .issue_key == "TP-1" and .actor.kind == "user" and .actor.id == $email and .actor.proven == true))' >/dev/null <<<"$detail"; then
    observe "$stack/9" "the person's approval of the issue's document is the person's artifact.approved event in the daemon's feed and a row of the stack's store" true "$detail"
  else
    observe "$stack/9" "the person's approval of the issue's document is the person's artifact.approved event in the daemon's feed and a row of the stack's store" false "$detail"
  fi
}

isolated() {
  local database port url token_file="$work/agent-token" line kid relay relay_issuer database_b port_b url_b mode
  local envoy_port github_port
  printf '%s' "$agent_token" >"$token_file"
  new_database isolated
  database=$created_url
  start_group "$records/logs/fake-envoy.log" env -u DATABASE_URL bun "$e2e_dir/fake-envoy.ts"
  wait_for "the fake Envoy" "$started" 60 line_in "$records/logs/fake-envoy.log" 'listener on 127\.0\.0\.1:[0-9]+'
  envoy_port="$(awk 'match($0, /listener on 127\.0\.0\.1:[0-9]+/) { s = substr($0, RSTART, RLENGTH); sub(/.*:/, "", s); print s; exit }' "$records/logs/fake-envoy.log")"
  start_group "$records/logs/fake-github.log" env -u DATABASE_URL bun "$e2e_dir/fake-github.ts"
  wait_for "the fake GitHub" "$started" 60 line_in "$records/logs/fake-github.log" 'listener on 127\.0\.0\.1:[0-9]+'
  github_port="$(awk 'match($0, /listener on 127\.0\.0\.1:[0-9]+/) { s = substr($0, RSTART, RLENGTH); sub(/.*:/, "", s); print s; exit }' "$records/logs/fake-github.log")"

  boot_dispatch() {
    local log=$1 db_url=$2 at_port=$3 issuer=$4
    start_group "$log" env DATABASE_URL="$db_url" FAKE_ENVOY_PORT="$envoy_port" FAKE_GITHUB_PORT="$github_port" \
      DISPATCH_E2E_AGENT_SECRETS_URL= DISPATCH_E2E_SERVER_BIN="$TEST_PERSON_DISPATCH_BIN" DISPATCH_E2E_PORT="$at_port" \
      DISPATCH_E2E_SIGNIN=issuer DISPATCH_E2E_SIGNIN_ISSUER="$issuer" \
      DISPATCH_E2E_SIGNIN_CLIENT_ID="$(jq -r .client_id "$records/issuer.json")" \
      DISPATCH_E2E_SIGNIN_CLIENT_SECRET_FILE="$(jq -r .client_secret_file "$records/issuer.json")" \
      DISPATCH_E2E_SIGNIN_GROUP="$(jq -r .group "$records/issuer.json")" \
      bash "$e2e_dir/run-server.sh"
    wait_for "Dispatch on port $at_port" "$started" 300 curl -fsS --max-time 5 "http://127.0.0.1:$at_port/healthz"
  }

  port="$(free_port)"
  url="http://127.0.0.1:$port"
  boot_dispatch "$records/logs/dispatch-isolated.log" "$database" "$port" "$(jq -r .issuer "$records/issuer.json")"
  printf 'isolated: run-server.sh with DISPATCH_E2E_SIGNIN=issuer at %s, store %s\n' "$url" "tp_${run_id}_isolated" >>"$records/stacks.txt"
  person_checks isolated "$url" "$token_file" "$records/logs/dispatch-isolated.log" "tp_${run_id}_isolated"

  printf 'pass\n' >"$work/relay-mode"
  start_group "$records/logs/relay.log" python3 -I -u "$here/token-relay.py" "$records/issuer.json" "$work/relay-mode"
  wait_for "the token relay" "$started" 60 line_in "$records/logs/relay.log" '^\{"relay"'
  relay="$(awk '/^\{"relay"/ { print; exit }' "$records/logs/relay.log")"
  relay_issuer="$(jq -r .issuer <<<"$relay")"
  new_database relay
  database_b=$created_url
  port_b="$(free_port)"
  url_b="http://127.0.0.1:$port_b"
  boot_dispatch "$records/logs/dispatch-relay.log" "$database_b" "$port_b" "$relay_issuer"
  "$here/enrol-person.sh" "$records/issuer.json" "$email" --other-realm >"$records/person-elsewhere.json"
  mask "$issuer_dir"/people/*.password

  local pass_line issuer_line audience_line pass_token issuer_token audience_token refusals
  token_of() { awk -v mode="\"relay_token\": \"$1\"" 'index($0, mode) { last = $0 } END { print last }' "$records/logs/relay.log"; }
  for mode in pass issuer audience; do
    printf '%s\n' "$mode" >"$work/relay-mode"
    if [[ $mode == issuer ]]; then
      line="$(drive "isolated-relay-$mode" "$records/person-elsewhere.json" "$url_b" sign-in)"
    else
      line="$(drive "isolated-relay-$mode" "$person" "$url_b" sign-in)"
    fi
    printf -v "${mode}_line" '%s' "$line"
  done
  pass_token="$(token_of pass)"
  issuer_token="$(token_of issuer)"
  audience_token="$(token_of audience)"
  kid="$(jq -r '.kid // empty' <<<"${pass_token:-null}")"
  refusals="$(count_in "$records/logs/dispatch-relay.log" '"message":"dispatch: sign-in code exchange failed"')"
  local refused='.outcome == "refused-by-dispatch" and .callback_status == 502 and .session_cookie == false and .whoami == null'
  local detail
  detail="$(jq -cn --argjson pass "$pass_line" --argjson issuer "$issuer_line" --argjson audience "$audience_line" \
    --argjson pass_token "${pass_token:-null}" --argjson issuer_token "${issuer_token:-null}" --argjson audience_token "${audience_token:-null}" \
    --argjson refusals "$refusals" \
    '{pass: {driver: $pass, token: $pass_token}, issuer: {driver: $issuer, token: $issuer_token}, audience: {driver: $audience, token: $audience_token}, dispatch_logged_code_exchange_failed: $refusals}')"
  if jq -e --arg email "$email" --arg relay_issuer "$relay_issuer" --arg other "${relay_issuer%/realms/*}/realms/dispatch-elsewhere" \
    --arg kid "$kid" --arg client "$(jq -r .client_id "$records/issuer.json")" --arg other_client "$(jq -r .other_client_id "$records/issuer.json")" "
      (.pass.driver.outcome == \"signed-in\" and .pass.driver.whoami == \$email)
      and (.pass.token.iss == \$relay_issuer and .pass.token.aud == \$client and .pass.token.token_status == 200)
      and (\$kid != \"\")
      and (.issuer.driver | $refused)
      and (.issuer.token.token_status == 200 and .issuer.token.iss == \$other and .issuer.token.aud == \$client and .issuer.token.kid == \$kid)
      and (.audience.driver | $refused)
      and (.audience.token.token_status == 200 and .audience.token.iss == \$relay_issuer and .audience.token.aud == \$other_client and .audience.token.kid == \$kid)
      and .dispatch_logged_code_exchange_failed == 2" >/dev/null <<<"$detail"; then
    observe isolated/5 "tokens of another issuer and for another audience, signed by the trusted key, are refused by Dispatch" true "$detail"
  else
    observe isolated/5 "tokens of another issuer and for another audience, signed by the trusted key, are refused by Dispatch" false "$detail"
  fi
}

single_node() {
  local out="$work/dev-stack.out" url token_file="$work/stack-token" database
  setsid env LEGION_TEST_PG_DSN="$TEST_PERSON_PG_DSN" DEV_STACK_LOG_DIR="$work/dev-stack-logs" \
    bash "$repo_root/packages/envoy/scripts/dev-stack.sh" --binaries "$TEST_PERSON_STACK_BIN" \
    --person-signin "$records/issuer.json" </dev/null >"$out" 2>&1 &
  stack_pid=$!
  wait_for "dev-stack.sh" "$stack_pid" 600 line_in "$out" '^  export DISPATCH_TOKEN='
  url="$(awk -F= '/^  export DISPATCH_URL=/ { print $2; exit }' "$out")"
  (umask 077 && awk -F= '/^  export DISPATCH_TOKEN=/ { printf "%s", $2; exit }' "$out" >"$token_file")
  mask "$token_file"
  database="$(awk 'match($0, /created databases [a-z0-9_]+ and [a-z0-9_]+/) { split(substr($0, RSTART, RLENGTH), w, " "); print w[5]; exit }' "$out")"
  awk '/^dev-stack: (created databases|dispatch |starting|ready)/' "$out" >"$records/logs/dev-stack-progress.log"
  printf 'single-node: dev-stack.sh --person-signin at %s, store %s\n' "$url" "$database" >>"$records/stacks.txt"
  printf 'dev sign-in route GET /auth/_dev/signin answered %s at %s\n' \
    "$(curl -sS --max-time 30 -o /dev/null -w '%{http_code}' "$url/auth/_dev/signin?login=$email")" "$(stamp)" >>"$records/stacks.txt"
  person_checks single-node "$url" "$token_file" "$work/dev-stack-logs/dispatch.log" "$database"
  cp "$work/dev-stack-logs/dispatch.log" "$records/logs/dispatch-single-node.log" 2>/dev/null || true
}

{
  printf 'commit %s\n' "$(git -C "$repo_root" rev-parse HEAD 2>/dev/null || echo unknown)"
  printf 'tracked files changed against that commit: %s\n' "$(git -C "$repo_root" status --porcelain --untracked-files=no 2>/dev/null | wc -l | tr -d ' ')"
  printf 'run started %s\n' "$(stamp)"
} >"$records/commit.txt"
start_issuer
for stack in "${stacks[@]}"; do
  case "$stack" in
    isolated) isolated ;;
    single-node) single_node ;;
  esac
done
cp "$issuer_dir/keycloak.log" "$records/logs/keycloak.log"

secret_files=("$issuer_dir/client-secret" "$issuer_dir/other-client-secret" "$issuer_dir/admin-password" "$issuer_dir/signing-key.pem" "$issuer_dir"/people/*.password)
[[ ! -f $work/wrong-password ]] || secret_files+=("$work/wrong-password")
[[ ! -f $work/stack-token ]] || secret_files+=("$work/stack-token")
line="$(python3 -I - "$records" "${secret_files[@]}" <<'PY'
import json, os, sys
records, files = sys.argv[1], sys.argv[2:]
values = set()
for name in files:
    text = open(name, encoding="utf-8", errors="replace").read()
    if "PRIVATE KEY" in text:
        values.update(line.strip() for line in text.splitlines() if len(line.strip()) >= 32 and "PRIVATE KEY" not in line)
    elif text.strip():
        values.add(text.strip())
found = []
for root, _, names in os.walk(records):
    for name in names:
        path = os.path.join(root, name)
        data = open(path, "rb").read().decode("utf-8", errors="replace")
        if any(value in data for value in values):
            found.append(os.path.relpath(path, records))
print(json.dumps({"files_scanned": sum(len(n) for _, _, n in os.walk(records)), "secrets_checked": len(values), "files_with_a_secret": found}))
PY
)"
if jq -e '.files_with_a_secret == [] and .secrets_checked > 0' >/dev/null <<<"$line"; then
  observe last "the records hold no password, secret, key or token of the run" true "$line"
else
  observe last "the records hold no password, secret, key or token of the run" false "$line"
fi
jq -cn --argjson failures "$failures" --slurpfile all "$records/observations.jsonl" --arg at "$(stamp)" \
  '{summary: "person sign-in checks", at: $at, observations: ($all | length), failed: $failures, failed_ids: [$all[] | select(.pass | not) | .observation]}' |
  tee "$records/summary.json"
((failures == 0))
