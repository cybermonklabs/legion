#!/usr/bin/env bash



# shellcheck disable=SC2016 # single-quoted jq filters name jq variables, not shell ones
set -euo pipefail
set +x

usage() {
  cat >&2 <<'USAGE'
usage: writer-refusals.sh <section>

sections:
  close         close/reopen/status-change rows plus the parent-status-rule child run
  close-rule    parent-status-rule refusal check (DISPATCH_PARENT_STATUS_RULE_PROJECTS lists the
                project WRITER_REFUSALS_PROJECT names)
  project       makes the project WRITER_REFUSALS_PROJECT names and runs no row: close's close-rule
                run makes its project before the stack that lists it starts
  spec          spec.md and verification.md writes on /api/v1 and /api/v2 plus spec-inventory
  tree          create, reparent, label removal and unlink_children on a labelled tree
  person-scope  rename, suggestion accept/reject and reopen by the shared token and its
                commands, then by a person's own token
  own-post      own edits and deletes of comments and issue messages under three credentials,
                and NOT_AUTHOR naming both writers
  reads         people, known sessions and subscriber lists, self-unsubscribe, a private project
  kept          the OpenAPI scope comparison and its five controls, then each refusal that stays,
                refused and then admitted
  step-on       self-unsubscribe with the native removal step on, on a stack of its own whose
                database holds the step's turn-on record before its server starts
  step-on-row   step-on's child section, run on that stack
  text          command help and issue-update's close-with-children and cascade validation
USAGE
}

if [[ $# -ne 1 ]]; then
  usage
  exit 2
fi

readonly section="$1"
case "$section" in
  close | close-rule | project | spec | tree | person-scope | own-post | reads | kept | step-on | step-on-row | text) ;;
  *)
    printf 'unknown section: %s\n' "$section" >&2
    usage
    exit 2
    ;;
esac

# shellcheck source-path=SCRIPTDIR source=lib.sh
. "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

require_env DISPATCH_E2E_PORT FAKE_ENVOY_PORT
require_commands bun curl jq git

readonly base="http://127.0.0.1:${DISPATCH_E2E_PORT}"
readonly fake_envoy="http://127.0.0.1:${FAKE_ENVOY_PORT}"
readonly origin="$base"
token="e2e-token"
session="ses-other"
readonly architect_session="ses-architect"
readonly dev_login="alice"
readonly settle_wait=60
readonly database_url="${DATABASE_URL:-}"

script_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
readonly script_dir
readonly dispatch_dir="$script_dir/../.."
repo_root="$(cd -- "$script_dir/../../../.." && pwd)"
readonly repo_root
readonly cli_entry="$script_dir/../../../envoy-client/bin/dispatch.ts"
readonly head_tree="${WRITER_REFUSALS_HEAD_TREE:-$repo_root}"
readonly main_ref="${WRITER_REFUSALS_MAIN_REF:-origin/main}"
readonly base_commit=51af16d8

work_dir
cli_env
printf 'Authorization: Bearer %s\n' "$token" >"$work/auth"

child_db=""
child_db_maint_url=""
child_db_url=""
step_on_boot_pid=""
step_on_nats_pid=""
step_on_child_pid=""

cleanup() {
  if [[ -n "$step_on_child_pid" ]]; then
    kill "$step_on_child_pid" 2>/dev/null || true
    wait "$step_on_child_pid" 2>/dev/null || true
  fi
  if [[ -n "$step_on_boot_pid" ]]; then
    stop_step_on_boot "$step_on_boot_pid"
  fi
  if [[ -n "$step_on_nats_pid" ]]; then
    kill "$step_on_nats_pid" 2>/dev/null || true
    wait "$step_on_nats_pid" 2>/dev/null || true
  fi
  if [[ -n "$child_db" && -n "$child_db_maint_url" ]]; then
    env -u PGHOSTADDR -u PGSERVICE -u PGSERVICEFILE \
      dropdb --if-exists --force --maintenance-db="$child_db_maint_url" "${child_db}_broker" >/dev/null 2>&1 || true
    env -u PGHOSTADDR -u PGSERVICE -u PGSERVICEFILE \
      dropdb --if-exists --force --maintenance-db="$child_db_maint_url" "$child_db" >/dev/null 2>&1 || true
  fi
  rm -rf -- "$work"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

make_child_db() {
  local db_no_query="${database_url%%\?*}" db_query=""
  if [[ "$database_url" == *\?* ]]; then
    db_query="?${database_url#*\?}"
  fi
  child_db="$1_$(date +%s)_$$"
  child_db_maint_url="$database_url"
  child_db_url="${db_no_query%/*}/${child_db}${db_query}"
  env -u PGHOSTADDR -u PGSERVICE -u PGSERVICEFILE \
    createdb --maintenance-db="$database_url" "$child_db" 2>"$work/createdb" ||
    fixture_fail "createdb ${child_db}" "$(<"$work/createdb")"
}

drop_child_db() {
  env -u PGHOSTADDR -u PGSERVICE -u PGSERVICEFILE \
    dropdb --if-exists --force --maintenance-db="$database_url" "${child_db}_broker" 2>"$work/dropdb" ||
    fixture_fail "dropdb ${child_db}_broker" "$(<"$work/dropdb")"
  env -u PGHOSTADDR -u PGSERVICE -u PGSERVICEFILE \
    dropdb --if-exists --force --maintenance-db="$database_url" "$child_db" 2>"$work/dropdb" ||
    fixture_fail "dropdb ${child_db}" "$(<"$work/dropdb")"
  child_db=""
  child_db_maint_url=""
  child_db_url=""
}


row_total=0
row_failed=0
declare -A row_status=()

sanitize_line() {
  tr '\r\n\t' '   ' | LC_ALL=C sed 's/  */ /g; s/^ //; s/ $//; s/^\(.\{260\}\).*/\1/'
}

row_pass() {
  local row="$1"
  row_total=$((row_total + 1))
  row_status["$row"]="pass"
  printf 'PASS: %s/%s\n' "$section" "$row"
}

row_fail() {
  local row="$1" st="$2" code="$3" msg
  msg="$(printf '%s' "$4" | sanitize_line)"
  row_total=$((row_total + 1))
  row_failed=$((row_failed + 1))
  row_status["$row"]="fail"
  printf 'FAIL: %s/%s: %s %s %s\n' "$section" "$row" "$st" "$code" "$msg"
}

api_code() {
  jq -r '.code // "NO_CODE"' "$work/body" 2>/dev/null || printf 'NON_JSON'
}

api_error() {
  local msg
  msg="$(jq -r '.error // .message // empty' "$work/body" 2>/dev/null || true)"
  if [[ -z "$msg" ]]; then
    head -c 260 "$work/body"
  else
    printf '%s' "$msg"
  fi
}

row_fail_http() {
  local row="$1"
  row_fail "$row" "$status" "$(api_code)" "$(api_error)"
}

row_fail_cli() {
  local row="$1" rc="$2" text code
  text="$(sanitize_line <"$work/out")"
  if [[ "$text" =~ ([A-Z][A-Z0-9_]{3,}) ]]; then
    code="${BASH_REMATCH[1]}"
  else
    code="CLI_REFUSED"
  fi
  row_fail "$row" "exit=$rc" "$code" "$text"
}

fixture_fail() {
  local what="$1" detail
  detail="$(printf '%s' "$2" | sanitize_line)"
  printf 'FIXTURE: %s %s: %s\n' "$section" "$what" "$detail" >&2
  exit 3
}

fixture_want_status() {
  local want="$1" what="$2"
  [[ "$status" == "$want" ]] || fixture_fail "$what" "HTTP $status, want $want: $(body)"
}


request() {
  local as="$1" method="$2" path="$3"
  local -a auth data=()
  : >"$work/headers"
  case "$as" in
    person) auth=(-b "$work/jar" -H "Origin: $origin") ;;
    bearer:*) auth=(-H "@$work/auth.${as#bearer:}") ;;
    broker | broker:*)
      local held="$work/broker"
      if [[ "$as" == broker:* ]]; then
        held="$work/broker.${as#broker:}"
      fi
      status="$(bun "$script_dir/broker-session.ts" send "$held.key" "$held.token" \
        "$method" "${base}${path}" "$work/body" ${4+"$4"} 2>"$work/curl")" || status="broker_send_error"
      return
      ;;
    *) auth=(-H "@$work/auth") ;;
  esac
  if [[ $# -ge 4 ]]; then
    data=(-H 'Content-Type: application/json' --data-binary "$4")
  fi
  status="$(curl -sS -X "$method" -o "$work/body" -D "$work/headers" -w '%{http_code}' "${auth[@]}" \
    "${data[@]}" "${base}${path}" 2>"$work/curl")" || status="curl_error"
}

send() { request agent "$@"; }
person_send() { request person "$@"; }
get() { send GET "$1"; }

actor_json() {
  jq -cn --arg id "${1:-$session}" '{kind: "session", id: $id}'
}

wait_until_fixture() {
  local what="$1" deadline=$((SECONDS + settle_wait))
  shift
  until "$@"; do
    ((SECONDS < deadline)) || fixture_fail "$what" "timed out after ${settle_wait}s: $(body)"
    sleep 0.25
  done
}

send_as_writer() {
  local as="$1" method="$2" path="$3" json="$4"
  if [[ "$as" == "agent" ]]; then
    request "$as" "$method" "$path" "$(jq -cn --argjson b "$json" --argjson a "$(actor_json)" '$b + {actor: $a}')"
  elif [[ "$json" == '{}' ]]; then
    request "$as" "$method" "$path"
  else
    request "$as" "$method" "$path" "$json"
  fi
}

mint_personal_token() {
  local name="$1" scopes="$2" secret
  person_send POST "/api/v1/me/agent-tokens" "$(jq -cn --arg n "writer-refusals ${name} ${project}" \
    --argjson s "$scopes" '{name: $n, scopes: $s}')"
  [[ "$status" == "201" ]] || fixture_fail "mint alice's ${name} token" "HTTP ${status}: $(api_code) $(api_error)"
  secret="$(jq -er '.token' "$work/body")" || fixture_fail "mint alice's ${name} token" "the answer holds no token"
  printf 'Authorization: Bearer %s\n' "$secret" >"$work/auth.${name}"
  printf '%s' "$secret" >"$work/token.${name}"
  : >"$work/body"
}

mint_daemon_token() {
  bun "$script_dir/writer-refusals-broker.ts" "$work/broker.daemon.key" "$1" "$dev_login" \
    >"$work/broker.daemon.token" 2>"$work/curl" || fixture_fail "mint the daemon token of $1" "$(<"$work/curl")"
}

check_whoami() {
  local row="$1" got want
  if [[ "$status" != "200" ]]; then
    row_fail_http "$row"
    return 1
  fi
  got="$(jq -c '{kind, owner, scopes: ((.scopes // []) | sort), session}' "$work/body")"
  want="$(jq -cn --arg o "$dev_login" --argjson s "$2" --arg ses "$3" \
    '{kind: "agent", owner: $o, scopes: ($s | sort), session: (if $ses == "" then null else $ses end)}')"
  if [[ "$got" != "$want" ]]; then
    row_fail "$row" "$status" "ASSERT_WHOAMI" "whoami ${got}, want ${want}"
    return 1
  fi
}

cli_as() {
  local session="$1" token="$2"
  shift 2
  cli "$@"
}

cli_broker() {
  local -a tmpdir=()
  if [[ -n "$saved_tmpdir" ]]; then
    tmpdir=("TMPDIR=$saved_tmpdir")
  fi
  env -i PATH="$saved_path" HOME="$work/home" DISPATCH_STATE_DIR="$work/state" "${tmpdir[@]}" \
    DISPATCH_HOST=omp DISPATCH_SESSION_ID="$broker_session" DISPATCH_URL="$base" \
    DISPATCH_BROKER_TOKEN_FILE="$work/broker.token" DISPATCH_BROKER_DPOP_KEY_FILE="$work/broker.pem" \
    "$bun_bin" "$cli_entry" "$@"
}

cli_literal() {
  local rest="$1"
  local -a words=()
  local quoted="^'([^']*)'( +|\$)" bare='^([A-Za-z0-9._/+@%:,=-]+)( +|$)'
  [[ "$rest" == "dispatch "* ]] || fixture_fail "literal call" "not a dispatch call: $1"
  rest="${rest#dispatch }"
  while [[ -n "$rest" ]]; do
    if [[ "$rest" =~ $quoted || "$rest" =~ $bare ]]; then
      words+=("${BASH_REMATCH[1]}")
      rest="${rest:${#BASH_REMATCH[0]}}"
    else
      fixture_fail "literal call" "not a literal word at: ${rest}"
    fi
  done
  cli "${words[@]}" >"$work/out" 2>&1
}


curl -sS -o /dev/null -c "$work/jar" "${base}/auth/_dev/signin?login=$(q "$dev_login")" \
  2>"$work/curl" || fixture_fail "sign in $dev_login" "$(<"$work/curl")"
[[ -s "$work/jar" ]] || fixture_fail "sign in $dev_login" "dev sign-in set no cookie"

project="${WRITER_REFUSALS_PROJECT:-$(printf 'WR%06d%02d' "$(( $(date +%s) % 1000000 ))" "$(( $$ % 100 ))")}"
readonly project

if [[ -z "${WRITER_REFUSALS_PROJECT_MADE:-}" ]]; then
  person_send POST "/api/v1/projects" "$(jq -cn --arg k "$project" --arg n "Writer refusals $project" --arg d "$dev_login" \
    '{key: $k, name: $n, default_assignee: $d}')"
  fixture_want_status 201 "create project $project"
fi


tree_seq=0
tree_root=""
tree_child=""
tree_child2=""
tree_child_spec_id=""

make_unmarked_tree() {
  local count="${1:-1}"
  tree_seq=$((tree_seq + 1))
  tree_root=""
  tree_child=""
  tree_child2=""
  tree_child_spec_id=""

  local root_spec="Root specification for tree ${tree_seq} in ${project}."
  person_send POST "/api/v1/issues" "$(jq -cn --arg p "$project" --arg t "WR root ${tree_seq}" --arg s "$root_spec" \
    '{project: $p, title: $t, spec: $s, force: true}')"
  fixture_want_status 201 "create unmarked root ${tree_seq}"
  tree_root="$(jq -er '.key' "$work/body")" || fixture_fail "read root key" "$(body)"

  local child_spec="Initial body of spec for tree ${tree_seq}. Alpha marker sentence."
  person_send POST "/api/v1/issues" "$(jq -cn --arg p "$project" --arg t "WR child ${tree_seq}" --arg parent "$tree_root" --arg s "$child_spec" \
    '{project: $p, title: $t, parent: $parent, spec: $s, force: true}')"
  fixture_want_status 201 "create child 1 of ${tree_root}"
  tree_child="$(jq -er '.key' "$work/body")" || fixture_fail "read child key" "$(body)"
  tree_child_spec_id="$(jq -er '.primary_artifact_id' "$work/body")" || fixture_fail "read child spec id" "$(body)"

  if ((count >= 2)); then
    local child2_spec="Initial body of sibling spec for tree ${tree_seq}."
    person_send POST "/api/v1/issues" "$(jq -cn --arg p "$project" --arg t "WR sibling ${tree_seq}" --arg parent "$tree_root" --arg s "$child2_spec" \
      '{project: $p, title: $t, parent: $parent, spec: $s, force: true}')"
    fixture_want_status 201 "create child 2 of ${tree_root}"
    tree_child2="$(jq -er '.key' "$work/body")" || fixture_fail "read child2 key" "$(body)"
  fi
}

mark_tree() {
  local root_key="$1"
  person_send PATCH "/api/v1/issues/${root_key}" '{"labels":["legion"]}'
  fixture_want_status 200 "add legion label to ${root_key}"

  send PUT "/api/v1/issues/${root_key}/role-holders" "$(jq -cn \
    --arg d "legion-daemon:${project}" --arg arch "$architect_session" \
    '{actor: {kind: "session", id: $d}, holders: [{role: "architect", session: $arch}]}')"
  fixture_want_status 200 "publish role holders on ${root_key}"
}

make_tree() {
  make_unmarked_tree "${1:-1}"
  mark_tree "$tree_root"
}

plain_issue=""

make_issue() {
  local in="${1:-$project}"
  tree_seq=$((tree_seq + 1))
  person_send POST "/api/v1/issues" "$(jq -cn --arg p "$in" --arg t "WR issue ${tree_seq}" \
    '{project: $p, title: $t, force: true}')"
  fixture_want_status 201 "create issue ${tree_seq} in ${in}"
  plain_issue="$(jq -er '.key' "$work/body")" || fixture_fail "read issue key" "$(body)"
}

side_project=""

make_project() {
  side_project="W${1}${project#WR}"
  [[ "$side_project" =~ ^[A-Z][A-Z0-9]{1,9}$ ]] || fixture_fail "name a project" "${side_project} is no project key"
  person_send POST "/api/v1/projects" "$(jq -cn --arg k "$side_project" --arg n "Writer refusals $side_project" \
    --arg d "$dev_login" '{key: $k, name: $n, default_assignee: $d}')"
  fixture_want_status 201 "create project ${side_project}"
}

make_private() {
  psql_fixture "make project ${1} private" \
    "update projects set owner = '${dev_login}', visibility = 'private' where key = '${1}'"
}


check_event_actor() {
  local row="$1" issue="$2" type="$3" subject="$4" want="$5" got
  get "/api/v1/issues/${issue}/events?order=desc&limit=50"
  if [[ "$status" != "200" ]]; then
    row_fail_http "$row"
    return 1
  fi
  got="$(jq -r --arg t "$type" --arg id "$subject" \
    '[.[] | select(.type == $t and (.payload.id // .payload.artifact.id // .payload.session_id) == $id)][0]
     | "\(.actor.kind // "")/\(.actor.id // "")"' "$work/body")"
  if [[ "$got" != "$want" ]]; then
    row_fail "$row" "$status" "ASSERT_ACTOR" "${issue} latest ${type} of ${subject} actor=${got}, want ${want}"
    return 1
  fi
}

status_event() {
  if [[ "$1" == "done" ]]; then
    printf 'issue.closed'
  else
    printf 'issue.updated'
  fi
}

check_latest_event_actor() {
  local row="$1" issue="$2" event_type="$3" want_actor="$4" got_actor
  get "/api/v1/issues/${issue}/events?order=desc&limit=20"
  if [[ "$status" != "200" ]]; then
    row_fail_http "$row"
    return 1
  fi
  got_actor="$(jq -r --arg t "$event_type" '[.[] | select(.type == $t)][0] | "\(.actor.kind // "")/\(.actor.id // "")"' "$work/body")"
  if [[ "$got_actor" != "session/${want_actor}" ]]; then
    row_fail "$row" "$status" "ASSERT_ACTOR" "${issue} latest ${event_type} actor=${got_actor}, want session/${want_actor}"
    return 1
  fi
  return 0
}

check_issue_status_and_actor() {
  local row="$1" issue="$2" want_status="$3" want_actor="${4:-$session}"
  get "/api/v1/issues/${issue}"
  if [[ "$status" != "200" ]]; then
    row_fail_http "$row"
    return 1
  fi
  local got_status
  got_status="$(jq -r '.status // ""' "$work/body")"
  if [[ "$got_status" != "$want_status" ]]; then
    row_fail "$row" "$status" "ASSERT_STATUS" "${issue} status=${got_status}, want ${want_status}"
    return 1
  fi
  check_latest_event_actor "$row" "$issue" "$(status_event "$want_status")" "$want_actor"
}

check_issue_fields() {
  local row="$1" issue="$2" want_parent="$3" want_labels="$4" want_status="$5"
  local event_type="${6:-$(status_event "$5")}"
  get "/api/v1/issues/${issue}"
  if [[ "$status" != "200" ]]; then
    row_fail_http "$row"
    return 1
  fi
  local got_parent got_labels got_status
  got_parent="$(jq -r '.parent // ""' "$work/body")"
  got_labels="$(jq -c '(.labels // []) | sort' "$work/body")"
  got_status="$(jq -r '.status // ""' "$work/body")"
  if [[ "$got_parent" != "$want_parent" ]]; then
    row_fail "$row" "$status" "ASSERT_PARENT" "${issue} parent=${got_parent:-null}, want ${want_parent:-null}"
    return 1
  fi
  if [[ "$got_labels" != "$want_labels" ]]; then
    row_fail "$row" "$status" "ASSERT_LABELS" "${issue} labels=${got_labels}, want ${want_labels}"
    return 1
  fi
  if [[ "$got_status" != "$want_status" ]]; then
    row_fail "$row" "$status" "ASSERT_STATUS" "${issue} status=${got_status}, want ${want_status}"
    return 1
  fi
  check_latest_event_actor "$row" "$issue" "$event_type" "$session"
}


run_close_rule() {
  local row="parent-status-conflict"
  make_tree 1
  send PATCH "/api/v1/issues/${tree_root}" "$(jq -cn --argjson a "$(actor_json)" \
    '{status: "done", actor: $a}')"
  if [[ "$status" != "409" ]]; then
    row_fail "$row" "$status" "$(api_code)" "want 409 PARENT_STATUS_CONFLICT, got $(api_error)"
    return
  fi
  local code
  code="$(api_code)"
  if [[ "$code" != "PARENT_STATUS_CONFLICT" ]]; then
    row_fail "$row" "$status" "$code" "want PARENT_STATUS_CONFLICT: $(api_error)"
    return
  fi
  get "/api/v1/issues/${tree_root}"
  if [[ "$status" != "200" ]]; then
    row_fail_http "$row"
    return
  fi
  local got_status
  got_status="$(jq -r '.status // ""' "$work/body")"
  if [[ "$got_status" == "done" ]]; then
    row_fail "$row" "200" "ASSERT_STATUS" "parent ${tree_root} closed despite 409"
    return
  fi
  row_pass "$row"
}


run_close() {
  require_env DATABASE_URL
  require_commands createdb dropdb

  local row="v1-patch-close"
  make_tree 1
  send POST "/api/v1/issues/${tree_child}/messages" "$(jq -cn --argjson a "$(actor_json)" \
    '{body: "Closing child via v1 PATCH.", actor: $a}')"
  fixture_want_status 201 "post closing reason on ${tree_child}"
  send PATCH "/api/v1/issues/${tree_child}" "$(jq -cn --argjson a "$(actor_json)" \
    '{status: "done", actor: $a}')"
  if [[ "$status" != "200" ]]; then
    row_fail_http "$row"
  elif check_issue_status_and_actor "$row" "$tree_child" "done"; then
    row_pass "$row"
  fi

  row="v1-patch-reopen"
  make_tree 1
  person_send PATCH "/api/v1/issues/${tree_child}" '{"status":"done"}'
  fixture_want_status 200 "alice closes ${tree_child} for v1 reopen"
  send PATCH "/api/v1/issues/${tree_child}" "$(jq -cn --argjson a "$(actor_json)" \
    '{status: "in_progress", actor: $a}')"
  if [[ "$status" != "200" ]]; then
    row_fail_http "$row"
  elif check_issue_status_and_actor "$row" "$tree_child" "in_progress"; then
    row_pass "$row"
  fi

  row="v2-patch-close"
  make_tree 1
  send POST "/api/v1/issues/${tree_child}/messages" "$(jq -cn --argjson a "$(actor_json)" \
    '{body: "Closing child via v2 PATCH.", actor: $a}')"
  fixture_want_status 201 "post closing reason on ${tree_child} for v2"
  send PATCH "/api/v2/issues/${tree_child}" "$(jq -cn --argjson a "$(actor_json)" \
    '{status: "done", actor: $a}')"
  if [[ "$status" != "200" ]]; then
    row_fail_http "$row"
  elif check_issue_status_and_actor "$row" "$tree_child" "done"; then
    row_pass "$row"
  fi

  row="v2-patch-reopen"
  make_tree 1
  person_send PATCH "/api/v1/issues/${tree_child}" '{"status":"done"}'
  fixture_want_status 200 "alice closes ${tree_child} for v2 reopen"
  send PATCH "/api/v2/issues/${tree_child}" "$(jq -cn --argjson a "$(actor_json)" \
    '{status: "in_progress", actor: $a}')"
  if [[ "$status" != "200" ]]; then
    row_fail_http "$row"
  elif check_issue_status_and_actor "$row" "$tree_child" "in_progress"; then
    row_pass "$row"
  fi

  row="v2-status-writes-close-reopen"
  make_tree 1
  local next_status sequence write_id status_writes_ok=1
  for next_status in done in_progress; do
    write_id="$(bun -e 'console.log(crypto.randomUUID())')"
    get "/api/v1/issues/${tree_child}"
    fixture_want_status 200 "read ${tree_child} sequence before ${next_status}"
    sequence="$(jq -er '.last_seq | numbers' "$work/body")" ||
      fixture_fail "read ${tree_child} sequence" "$(body)"
    send POST "/api/v2/issues/${tree_child}/status-writes" "$(jq -cn \
      --arg s "$next_status" --argjson seq "$sequence" --arg id "$write_id" \
      --argjson a "$(actor_json)" \
      '{status: $s, expected_sequence: $seq, write_id: $id, actor: $a}')"
    if [[ "$status" != "200" ]]; then
      row_fail_http "$row"
      status_writes_ok=0
      break
    elif ! check_issue_status_and_actor "$row" "$tree_child" "$next_status"; then
      status_writes_ok=0
      break
    fi
  done
  if ((status_writes_ok)); then
    row_pass "$row"
  fi

  row="v1-status-change-include-children"
  make_tree 1
  send POST "/api/v1/issues/${tree_root}/status-change" "$(jq -cn --argjson a "$(actor_json)" \
    '{status: "done", include_children: true, actor: $a}')"
  if [[ "$status" != "200" ]]; then
    row_fail_http "$row"
  elif check_issue_status_and_actor "$row" "$tree_root" "done" &&
       check_issue_status_and_actor "$row" "$tree_child" "done"; then
    row_pass "$row"
  fi

  row="v1-status-change-include-children-dry-run"
  make_tree 1
  send POST "/api/v1/issues/${tree_root}/status-change" "$(jq -cn --argjson a "$(actor_json)" \
    '{status: "done", include_children: true, dry_run: true, actor: $a}')"
  if [[ "$status" != "200" ]]; then
    row_fail_http "$row"
  else
    local planned_keys
    planned_keys="$(jq -c '[.changed[] | select(.status == "done") | .key] | sort' "$work/body")"
    local want_keys
    want_keys="$(jq -cn --arg r "$tree_root" --arg c "$tree_child" '[$r, $c] | sort')"
    if [[ "$planned_keys" != "$want_keys" ]]; then
      row_fail "$row" "$status" "ASSERT_DRY_RUN" "planned=${planned_keys}, want ${want_keys}"
    else
      get "/api/v1/issues/${tree_root}"
      local root_st
      root_st="$(jq -r '.status // ""' "$work/body")"
      get "/api/v1/issues/${tree_child}"
      local child_st
      child_st="$(jq -r '.status // ""' "$work/body")"
      if [[ "$root_st" != "triage" || "$child_st" != "triage" ]]; then
        row_fail "$row" "200" "ASSERT_DRY_RUN" "dry run mutated status: root=${root_st} child=${child_st}"
      else
        row_pass "$row"
      fi
    fi
  fi

  row="v1-status-change-include-parent-ignored"
  make_tree 1
  person_send POST "/api/v1/issues/${tree_root}/status-change" '{"status":"done","include_children":true}'
  fixture_want_status 200 "alice closes ${tree_root} and ${tree_child} before include_parent"
  get "/api/v1/issues/${tree_root}"
  fixture_want_status 200 "read ${tree_root} before the legacy reopen"
  local root_seq
  root_seq="$(jq -er '.last_seq | numbers' "$work/body")" ||
    fixture_fail "read ${tree_root} sequence" "$(body)"
  send POST "/api/v1/issues/${tree_child}/status-change" "$(jq -cn --argjson a "$(actor_json)" \
    '{status: "in_progress", include_parent: true, actor: $a}')"
  if [[ "$status" != "200" ]]; then
    row_fail "$row" "$status" "$(api_code)" "want 200, the call taken without include_parent; got $(api_error)"
  elif check_issue_status_and_actor "$row" "$tree_child" "in_progress"; then
    get "/api/v1/issues/${tree_root}"
    if [[ "$status" != "200" ]]; then
      row_fail_http "$row"
    elif ! jq -e --argjson seq "$((root_seq + 1))" '.status == "done" and .last_seq == $seq' "$work/body" >/dev/null; then
      row_fail "$row" "$status" "ASSERT_STATUS" "${tree_root} must stay done and advance by one event from sequence ${root_seq}: $(body)"
    else
      get "/api/v1/issues/${tree_root}/events?after=${root_seq}&limit=2"
      if [[ "$status" != "200" ]]; then
        row_fail_http "$row"
      elif jq -e --arg child "$tree_child" 'length == 1 and (.[0] |
        .type == "child.status" and .payload == {child_key: $child, from: "done", to: "in_progress"})' "$work/body" >/dev/null; then
        row_pass "$row"
      else
        row_fail "$row" "$status" "ASSERT_CHILD_EVENT" "${tree_root} must record only the reopen of ${tree_child}: $(body)"
      fi
    fi
  fi

  row="cli-issue-update-include-children"
  make_tree 1
  local rc=0
  cli issue-update --issue "$tree_root" --status 'done' --reason "Closing root with children via CLI." \
    --include-children >"$work/out" 2>&1 || rc=$?
  if ((rc != 0)); then
    row_fail_cli "$row" "$rc"
  elif check_issue_status_and_actor "$row" "$tree_root" "done" &&
       check_issue_status_and_actor "$row" "$tree_child" "done"; then
    row_pass "$row"
  fi

  row="close-rule"
  local rule_project
  rule_project="$(printf 'CR%06d%02d' "$(( $(date +%s) % 1000000 ))" "$(( $$ % 100 ))")"
  make_child_db e2e_6654_cr

  local -a fresh_stack=(
    -u DISPATCH_E2E_REUSE_SERVERS -u DISPATCH_E2E_STACKS -u DISPATCH_E2E_STACK_COUNT
    -u DISPATCH_E2E_FILE_STORE_BUCKET -u DISPATCH_E2E_PROCESSES -u PLAYWRIGHT_BASE_URL
    -u DEV_OIDC_ISSUER_PORT -u DISPATCH_E2E_PORT -u DISPATCH_E2E_PORT_A -u DISPATCH_E2E_PORT_B
    -u FAKE_BROKER_PORT -u FAKE_EMBEDDER_PORT -u FAKE_ENVOY_PORT -u FAKE_GITHUB_PORT
    -u FAKE_MODEL_PORT -u PLAIN_HTTP_PORT -u REAL_BROKER_PORT -u DISPATCH_E2E_SIGNIN_ISSUER_PORT
    -u DISPATCH_PARENT_STATUS_RULE_PROJECTS
  )
  local child_rc=0
  (
    cd -- "$dispatch_dir"
    env "${fresh_stack[@]}" WRITER_REFUSALS_PROJECT="$rule_project" DATABASE_URL="$child_db_url" \
      bash e2e/acceptance/with-harness.sh bash e2e/acceptance/writer-refusals.sh project &&
      env "${fresh_stack[@]}" \
        DISPATCH_PARENT_STATUS_RULE_PROJECTS="$rule_project" \
        WRITER_REFUSALS_PROJECT="$rule_project" \
        WRITER_REFUSALS_PROJECT_MADE=1 \
        DATABASE_URL="$child_db_url" \
        bash e2e/acceptance/with-harness.sh bash e2e/acceptance/writer-refusals.sh close-rule
  ) >"$work/close-rule.out" 2>&1 || child_rc=$?

  drop_child_db

  if ((child_rc == 0)) && grep -qxF "PASS: close-rule/parent-status-conflict" "$work/close-rule.out"; then
    row_pass "$row"
  else
    row_fail "$row" "exit=$child_rc" "CLOSE_RULE_FAILED" "$(sanitize_line <"$work/close-rule.out")"
  fi
}


spec_doc_name=""
spec_doc_id=""
spec_doc_slug=""
spec_version_before=0
spec_ask_id=""
spec_comment_id=""
spec_doc_token=""

ask_block_settled() {
  local issue="$1" block_id="$2"
  get "/api/v1/issues/${issue}/asks"
  [[ "$status" == "200" ]] || return 1
  spec_ask_id="$(jq -er --arg b "$block_id" --arg s "$session" \
    'map(select(.block_id == $b and .author.kind == "session" and .author.id == $s)) | .[0].id' \
    "$work/body" 2>/dev/null)" || return 1
  [[ -n "$spec_ask_id" ]]
}

make_spec_fixture() {
  local doc_key="$1" with_ask="${2:-0}" with_suggestion="${3:-0}" mark="${4:-1}"
  make_unmarked_tree 1
  spec_ask_id=""
  spec_comment_id=""
  spec_doc_token=""

  if [[ "$doc_key" == "verification" ]]; then
    spec_doc_name="verification.md"
    local ver_body="Initial body of verification for tree ${tree_seq}. Alpha marker sentence."
    person_send POST "/api/v1/issues/${tree_child}/artifacts" "$(jq -cn --arg n "$spec_doc_name" --arg c "$ver_body" \
      '{name: $n, content: $c}')"
    fixture_want_status 201 "upload initial verification.md on ${tree_child}"
    spec_doc_id="$(jq -er '.artifact.id' "$work/body")" || fixture_fail "read verification.md id" "$(body)"
    spec_doc_slug="$(jq -er '.artifact.slug' "$work/body")" || fixture_fail "read verification.md slug" "$(body)"
  else
    spec_doc_name="spec.md"
    spec_doc_id="$tree_child_spec_id"
    get "/api/v1/artifacts/${spec_doc_id}"
    fixture_want_status 200 "read spec.md metadata on ${tree_child}"
    spec_doc_slug="$(jq -er '.slug' "$work/body")" || fixture_fail "read spec.md slug" "$(body)"
  fi

  if ((with_ask == 1)); then
    local block_id="wr-ask-${doc_key}-${tree_seq}"
    local ask_md
    ask_md="$(printf ':::ask{#%s urgency="med" multiple="false"}\nInitial question for %s tree %s?\n\n- Option A: First choice.\n- Option B: Second choice.\n:::\n' \
      "$block_id" "$doc_key" "$tree_seq")"
    send POST "/api/v1/artifacts/${spec_doc_id}/edits" "$(jq -cn \
      --arg m "$ask_md" --argjson a "$(actor_json)" \
      '{ops: [{op: "insert", after: "end", markdown: $m}], actor: $a}')"
    fixture_want_status 200 "ses-other inserts block ask into ${spec_doc_name} before mark"
    wait_until_fixture "block ask ${block_id} settles on ${tree_child}" ask_block_settled "$tree_child" "$block_id"
  fi

  if ((with_suggestion == 1)); then
    person_send POST "/api/v1/issues/${tree_child}/comments" "$(jq -cn \
      --arg slug "$spec_doc_slug" \
      '{body: "Replace Alpha marker.", anchor: {artifact: $slug, quote: "Alpha marker sentence."}, suggestion: {replace_with: "Beta accepted sentence."}}')"
    fixture_want_status 201 "create suggestion on ${tree_child}'s ${spec_doc_name}"
    spec_comment_id="$(jq -er '.id' "$work/body")" || fixture_fail "read suggestion comment id" "$(body)"
  fi

  if [[ "$doc_key" == "verification" ]] || ((with_ask == 1 || with_suggestion == 1)); then
    get "/api/v1/artifacts/${spec_doc_id}"
    fixture_want_status 200 "read version count before mark for ${spec_doc_id}"
  fi
  spec_version_before="$(jq -er '(.versions // []) | (if length == 0 then 0 else .[-1].number end)' "$work/body")" ||
    fixture_fail "read version_before" "$(body)"

  if ((mark == 1)); then
    mark_tree "$tree_root"
  fi
}

read_spec_token() {
  local issue="$1" doc_name="$2"
  cli doc-read --issue "$issue" --artifact "$doc_name" >"$work/out" 2>&1 ||
    fixture_fail "doc-read ${issue} ${doc_name}" "$(<"$work/out")"
  spec_doc_token="$(sed -n 's/^Document token: //p' "$work/out" | tail -n 1)"
  [[ -n "$spec_doc_token" ]] || fixture_fail "parse Document token for ${issue} ${doc_name}" "$(<"$work/out")"
}

check_doc_version_and_text() {
  local row="$1" doc_id="$2" want_sub="$3" want_summary="${4:-}" want_author="${5:-session/${session}}"
  get "/api/v1/artifacts/${doc_id}/text"
  if [[ "$status" != "200" ]]; then
    row_fail_http "$row"
    return 1
  fi
  if [[ -n "$want_sub" ]]; then
    local md
    md="$(jq -r '.markdown // ""' "$work/body")"
    if [[ "$md" != *"$want_sub"* ]]; then
      row_fail "$row" "$status" "ASSERT_TEXT" "document text lacks ${want_sub}"
      return 1
    fi
  fi

  get "/api/v1/artifacts/${doc_id}"
  if [[ "$status" != "200" ]]; then
    row_fail_http "$row"
    return 1
  fi
  local ver_after has_author named_flag got_summary
  ver_after="$(jq -r '(.versions // []) | (if length == 0 then 0 else .[-1].number end)' "$work/body")"
  if ((ver_after <= spec_version_before)); then
    row_fail "$row" "$status" "ASSERT_VERSION" "version=${ver_after}, want > ${spec_version_before}"
    return 1
  fi
  has_author="$(jq -r --arg k "${want_author%%/*}" --arg i "${want_author#*/}" \
    '(.versions[-1].authors // []) | any(.kind == $k and .id == $i)' "$work/body")"
  if [[ "$has_author" != "true" ]]; then
    row_fail "$row" "$status" "ASSERT_ACTOR" "latest version authors=$(jq -c '.versions[-1].authors // []' "$work/body"), want ${want_author}"
    return 1
  fi
  if [[ -n "$want_summary" ]]; then
    named_flag="$(jq -r '.versions[-1].named // false' "$work/body")"
    got_summary="$(jq -r '.versions[-1].summary // ""' "$work/body")"
    if [[ "$named_flag" != "true" || "$got_summary" != "$want_summary" ]]; then
      row_fail "$row" "$status" "ASSERT_NAMED" "named=${named_flag} summary=${got_summary}, want true/${want_summary}"
      return 1
    fi
  fi
  return 0
}

check_ask_reworded() {
  local row="$1" issue="$2" doc_id="$3" ask_id="$4" want_q="$5"
  get "/api/v1/asks/${ask_id}"
  if [[ "$status" != "200" ]]; then
    row_fail_http "$row"
    return 1
  fi
  local got_q got_state
  got_q="$(jq -r '.ask.question // ""' "$work/body")"
  got_state="$(jq -r '.ask.state // ""' "$work/body")"
  if [[ "$got_q" != "$want_q" || "$got_state" != "open" ]]; then
    row_fail "$row" "$status" "ASSERT_ASK" "question=${got_q} state=${got_state}"
    return 1
  fi
  get "/api/v1/artifacts/${doc_id}/text"
  if [[ "$status" != "200" ]]; then
    row_fail_http "$row"
    return 1
  fi
  local md
  md="$(jq -r '.markdown // ""' "$work/body")"
  if [[ "$md" != *"$want_q"* ]]; then
    row_fail "$row" "$status" "ASSERT_TEXT" "document text lacks reworded question"
    return 1
  fi
  get "/api/v1/issues/${issue}/events?order=desc&limit=20"
  if [[ "$status" != "200" ]]; then
    row_fail_http "$row"
    return 1
  fi
  local got_actor
  got_actor="$(jq -r --arg id "$ask_id" '[.[] | select(.type == "ask.edited" and .payload.id == $id)][0] | "\(.actor.kind // "")/\(.actor.id // "")"' "$work/body")"
  if [[ "$got_actor" != "session/${session}" ]]; then
    row_fail "$row" "$status" "ASSERT_ACTOR" "ask.edited actor=${got_actor}, want session/${session}"
    return 1
  fi
  return 0
}

check_ask_closed() {
  local row="$1" doc_id="$2" ask_id="$3" want_kind="$4"
  get "/api/v1/asks/${ask_id}"
  if [[ "$status" != "200" ]]; then
    row_fail_http "$row"
    return 1
  fi
  local got_state got_kind got_actor
  got_state="$(jq -r '.ask.state // ""' "$work/body")"
  got_kind="$(jq -r '.ask.resolution.kind // ""' "$work/body")"
  got_actor="$(jq -r '"\(.ask.resolution.actor.kind // "")/\(.ask.resolution.actor.id // "")"' "$work/body")"
  if [[ "$got_state" != "resolved" || "$got_kind" != "$want_kind" ]]; then
    row_fail "$row" "$status" "ASSERT_ASK" "state=${got_state} kind=${got_kind}, want resolved/${want_kind}"
    return 1
  fi
  if [[ "$got_actor" != "session/${session}" ]]; then
    row_fail "$row" "$status" "ASSERT_ACTOR" "resolution actor=${got_actor}, want session/${session}"
    return 1
  fi
  get "/api/v1/artifacts/${doc_id}/text"
  if [[ "$status" != "200" ]]; then
    row_fail_http "$row"
    return 1
  fi
  local md
  md="$(jq -r '.markdown // ""' "$work/body")"
  if [[ "$md" != *'state="resolved"'* ]]; then
    row_fail "$row" "$status" "ASSERT_TEXT" "document ask block lacks state=\"resolved\""
    return 1
  fi
  return 0
}

check_suggestion_decided() {
  local row="$1" doc_id="$2" comment_id="$3" want_accepted="$4" want_actor="${5:-session/${session}}"
  get "/api/v1/comments/${comment_id}"
  if [[ "$status" != "200" ]]; then
    row_fail_http "$row"
    return 1
  fi
  local got_resolved got_accepted got_actor
  got_resolved="$(jq -r '.comment.resolved // false' "$work/body")"
  got_accepted="$(jq -r '.comment.suggestion.accepted' "$work/body")"
  got_actor="$(jq -r '"\(.comment.resolved_by.kind // "")/\(.comment.resolved_by.id // "")"' "$work/body")"
  if [[ "$got_resolved" != "true" || "$got_accepted" != "$want_accepted" ]]; then
    row_fail "$row" "$status" "ASSERT_SUGGESTION" "resolved=${got_resolved} accepted=${got_accepted}, want true/${want_accepted}"
    return 1
  fi
  if [[ "$got_actor" != "$want_actor" ]]; then
    row_fail "$row" "$status" "ASSERT_ACTOR" "resolved_by=${got_actor}, want ${want_actor}"
    return 1
  fi
  if [[ "$want_accepted" == "true" ]]; then
    check_doc_version_and_text "$row" "$doc_id" "Beta accepted sentence." "" "$want_actor" || return 1
  else
    get "/api/v1/artifacts/${doc_id}/text"
    if [[ "$status" != "200" ]]; then
      row_fail_http "$row"
      return 1
    fi
    local md
    md="$(jq -r '.markdown // ""' "$work/body")"
    if [[ "$md" != *"Alpha marker sentence."* ]]; then
      row_fail "$row" "$status" "ASSERT_TEXT" "rejected suggestion changed document text"
      return 1
    fi
  fi
  return 0
}

run_spec_for_doc() {
  local doc_key="$1"
  local row rc upload_file new_text new_q


  row="v1-${doc_key}-upload"
  make_spec_fixture "$doc_key" 0 0
  read_spec_token "$tree_child" "$spec_doc_name"
  upload_file="$work/${row}.md"
  new_text="Uploaded v1 body of ${spec_doc_name} by ${session}."
  printf '%s\n' "$new_text" >"$upload_file"
  rc=0
  cli artifact --issue "$tree_child" --name "$spec_doc_name" --path "$upload_file" --force \
    --precondition-json "$(jq -cn --arg t "$spec_doc_token" '{document: $t}')" >"$work/out" 2>&1 || rc=$?
  if ((rc != 0)); then
    row_fail_cli "$row" "$rc"
  elif check_doc_version_and_text "$row" "$spec_doc_id" "$new_text"; then
    row_pass "$row"
  fi

  row="v1-${doc_key}-edit"
  make_spec_fixture "$doc_key" 0 0
  new_text="Edited v1 body of ${spec_doc_name} by ${session}."
  rc=0
  cli doc-edit --issue "$tree_child" --artifact "$spec_doc_slug" \
    --ops-json "$(jq -cn --arg w "$new_text" '[{op: "replace", find: "Alpha marker sentence.", with: $w}]')" \
    >"$work/out" 2>&1 || rc=$?
  if ((rc != 0)); then
    row_fail_cli "$row" "$rc"
  elif check_doc_version_and_text "$row" "$spec_doc_id" "$new_text"; then
    row_pass "$row"
  fi

  row="v1-${doc_key}-edit-by-slug"
  make_spec_fixture "$doc_key" 0 0
  new_text="Edited v1 by slug of ${spec_doc_name} by ${session}."
  send POST "/api/v1/issues/${tree_child}/artifacts/${spec_doc_slug}/edits" "$(jq -cn \
    --arg w "$new_text" --argjson a "$(actor_json)" \
    '{ops: [{op: "replace", find: "Alpha marker sentence.", with: $w}], actor: $a}')"
  if [[ "$status" != "200" ]]; then
    row_fail_http "$row"
  elif check_doc_version_and_text "$row" "$spec_doc_id" "$new_text"; then
    row_pass "$row"
  fi

  row="v1-${doc_key}-named-version"
  make_spec_fixture "$doc_key" 0 0
  send POST "/api/v1/artifacts/${spec_doc_id}/versions" "$(jq -cn --argjson a "$(actor_json)" \
    '{summary: "Named v1 version by ses-other", actor: $a}')"
  if [[ "$status" != "201" ]]; then
    row_fail_http "$row"
  elif check_doc_version_and_text "$row" "$spec_doc_id" "" "Named v1 version by ses-other"; then
    row_pass "$row"
  fi

  row="v1-${doc_key}-named-version-by-slug"
  make_spec_fixture "$doc_key" 0 0
  send POST "/api/v1/issues/${tree_child}/artifacts/${spec_doc_slug}/versions" "$(jq -cn --argjson a "$(actor_json)" \
    '{summary: "Named v1 slug version by ses-other", actor: $a}')"
  if [[ "$status" != "201" ]]; then
    row_fail_http "$row"
  elif check_doc_version_and_text "$row" "$spec_doc_id" "" "Named v1 slug version by ses-other"; then
    row_pass "$row"
  fi

  row="v1-${doc_key}-edit-ask"
  make_spec_fixture "$doc_key" 1 0
  new_q="Reworded v1 question for ${spec_doc_name}?"
  rc=0
  cli edit-ask --ask "$spec_ask_id" --question "$new_q" >"$work/out" 2>&1 || rc=$?
  if ((rc != 0)); then
    row_fail_cli "$row" "$rc"
  elif check_ask_reworded "$row" "$tree_child" "$spec_doc_id" "$spec_ask_id" "$new_q"; then
    row_pass "$row"
  fi

  row="v1-${doc_key}-resolve-ask"
  make_spec_fixture "$doc_key" 1 0
  rc=0
  cli resolve-ask --ask "$spec_ask_id" --kind resolved --reason "Resolved in v1 test." \
    >"$work/out" 2>&1 || rc=$?
  if ((rc != 0)); then
    row_fail_cli "$row" "$rc"
  elif check_ask_closed "$row" "$spec_doc_id" "$spec_ask_id" "resolved"; then
    row_pass "$row"
  fi

  row="v1-${doc_key}-retract-ask"
  make_spec_fixture "$doc_key" 1 0
  rc=0
  cli resolve-ask --ask "$spec_ask_id" --kind retracted --reason "Retracted in v1 test." \
    >"$work/out" 2>&1 || rc=$?
  if ((rc != 0)); then
    row_fail_cli "$row" "$rc"
  elif check_ask_closed "$row" "$spec_doc_id" "$spec_ask_id" "retracted"; then
    row_pass "$row"
  fi

  row="v1-${doc_key}-accept-suggestion"
  make_spec_fixture "$doc_key" 0 1
  send POST "/api/v1/comments/${spec_comment_id}/accept" "$(jq -cn --argjson a "$(actor_json)" '{actor: $a}')"
  if [[ "$status" != "200" ]]; then
    row_fail_http "$row"
  elif check_suggestion_decided "$row" "$spec_doc_id" "$spec_comment_id" "true"; then
    row_pass "$row"
  fi

  row="v1-${doc_key}-reject-suggestion"
  make_spec_fixture "$doc_key" 0 1
  send POST "/api/v1/comments/${spec_comment_id}/reject" "$(jq -cn --argjson a "$(actor_json)" '{actor: $a}')"
  if [[ "$status" != "200" ]]; then
    row_fail_http "$row"
  elif check_suggestion_decided "$row" "$spec_doc_id" "$spec_comment_id" "false"; then
    row_pass "$row"
  fi


  row="v2-${doc_key}-upload"
  make_spec_fixture "$doc_key" 0 0
  read_spec_token "$tree_child" "$spec_doc_name"
  new_text="Uploaded v2 body of ${spec_doc_name} by ${session}."
  send POST "/api/v2/issues/${tree_child}/artifacts" "$(jq -cn \
    --arg n "$spec_doc_name" --arg c "$new_text" --arg t "$spec_doc_token" --argjson a "$(actor_json)" \
    '{name: $n, content: $c, precondition: {document: $t}, actor: $a}')"
  if [[ "$status" != "201" ]]; then
    row_fail_http "$row"
  elif check_doc_version_and_text "$row" "$spec_doc_id" "$new_text"; then
    row_pass "$row"
  fi

  row="v2-${doc_key}-edit"
  make_spec_fixture "$doc_key" 0 0
  new_text="Edited v2 body of ${spec_doc_name} by ${session}."
  send POST "/api/v2/artifacts/${spec_doc_id}/edits" "$(jq -cn \
    --arg w "$new_text" --argjson a "$(actor_json)" \
    '{ops: [{op: "replace", find: "Alpha marker sentence.", with: $w}], actor: $a}')"
  if [[ "$status" != "200" ]]; then
    row_fail_http "$row"
  elif check_doc_version_and_text "$row" "$spec_doc_id" "$new_text"; then
    row_pass "$row"
  fi

  row="v2-${doc_key}-named-version"
  make_spec_fixture "$doc_key" 0 0
  send POST "/api/v2/artifacts/${spec_doc_id}/versions" "$(jq -cn --argjson a "$(actor_json)" \
    '{summary: "Named v2 version by ses-other", actor: $a}')"
  if [[ "$status" != "201" ]]; then
    row_fail_http "$row"
  elif check_doc_version_and_text "$row" "$spec_doc_id" "" "Named v2 version by ses-other"; then
    row_pass "$row"
  fi

  row="v2-${doc_key}-edit-ask"
  make_spec_fixture "$doc_key" 1 0
  new_q="Reworded v2 question for ${spec_doc_name}?"
  send PATCH "/api/v2/asks/${spec_ask_id}" "$(jq -cn --arg q "$new_q" --argjson a "$(actor_json)" \
    '{question: $q, actor: $a}')"
  if [[ "$status" != "200" ]]; then
    row_fail_http "$row"
  elif check_ask_reworded "$row" "$tree_child" "$spec_doc_id" "$spec_ask_id" "$new_q"; then
    row_pass "$row"
  fi

  row="v2-${doc_key}-resolve-ask"
  make_spec_fixture "$doc_key" 1 0
  send PUT "/api/v2/asks/${spec_ask_id}/state" "$(jq -cn --argjson a "$(actor_json)" \
    '{state: "resolved", reason: "Resolved in v2 test.", actor: $a}')"
  if [[ "$status" != "200" ]]; then
    row_fail_http "$row"
  elif check_ask_closed "$row" "$spec_doc_id" "$spec_ask_id" "resolved"; then
    row_pass "$row"
  fi

  row="v2-${doc_key}-retract-ask"
  make_spec_fixture "$doc_key" 1 0
  send PUT "/api/v2/asks/${spec_ask_id}/state" "$(jq -cn --argjson a "$(actor_json)" \
    '{state: "retracted", reason: "Retracted in v2 test.", actor: $a}')"
  if [[ "$status" != "200" ]]; then
    row_fail_http "$row"
  elif check_ask_closed "$row" "$spec_doc_id" "$spec_ask_id" "retracted"; then
    row_pass "$row"
  fi

  row="v2-${doc_key}-accept-suggestion"
  make_spec_fixture "$doc_key" 0 1
  send PUT "/api/v2/comments/${spec_comment_id}/state" "$(jq -cn --argjson a "$(actor_json)" \
    '{state: "accepted", actor: $a}')"
  if [[ "$status" != "200" ]]; then
    row_fail_http "$row"
  elif check_suggestion_decided "$row" "$spec_doc_id" "$spec_comment_id" "true"; then
    row_pass "$row"
  fi

  row="v2-${doc_key}-reject-suggestion"
  make_spec_fixture "$doc_key" 0 1
  send PUT "/api/v2/comments/${spec_comment_id}/state" "$(jq -cn --argjson a "$(actor_json)" \
    '{state: "rejected", actor: $a}')"
  if [[ "$status" != "200" ]]; then
    row_fail_http "$row"
  elif check_suggestion_decided "$row" "$spec_doc_id" "$spec_comment_id" "false"; then
    row_pass "$row"
  fi
}

run_spec_inventory() {
  local row="spec-inventory"

  local -A spec_routes=(
    ['route_api_v1_issues_{key}_artifacts+post.go']="v1-spec-upload v1-verification-upload"
    ['route_api_v1_artifacts_{id}_edits+post.go']="v1-spec-edit v1-verification-edit"
    ['route_api_v1_issues_{key}_artifacts_{slug}_edits+post.go']="v1-spec-edit-by-slug v1-verification-edit-by-slug"
    ['route_api_v1_artifacts_{id}_versions+post.go']="v1-spec-named-version v1-verification-named-version"
    ['route_api_v1_issues_{key}_artifacts_{slug}_versions+post.go']="v1-spec-named-version-by-slug v1-verification-named-version-by-slug"
    ['route_api_v1_asks_{id}+patch.go']="v1-spec-edit-ask v1-verification-edit-ask"
    ['route_api_v1_asks_{id}_resolve+post.go']="v1-spec-resolve-ask v1-spec-retract-ask v1-verification-resolve-ask v1-verification-retract-ask"
    ['route_api_v1_comments_{id}_accept+post.go']="v1-spec-accept-suggestion v1-verification-accept-suggestion"
    ['route_api_v1_comments_{id}_reject+post.go']="v1-spec-reject-suggestion v1-verification-reject-suggestion"
    ['route_api_v2_issues_{key}_artifacts+post.go']="v2-spec-upload v2-verification-upload"
    ['route_api_v2_artifacts_{id}_edits+post.go']="v2-spec-edit v2-verification-edit"
    ['route_api_v2_artifacts_{id}_versions+post.go']="v2-spec-named-version v2-verification-named-version"
    ['route_api_v2_asks_{id}+patch.go']="v2-spec-edit-ask v2-verification-edit-ask"
    ['route_api_v2_asks_{id}_state+put.go']="v2-spec-resolve-ask v2-spec-retract-ask v2-verification-resolve-ask v2-verification-retract-ask"
    ['route_api_v2_comments_{id}_state+put.go']="v2-spec-accept-suggestion v2-spec-reject-suggestion v2-verification-accept-suggestion v2-verification-reject-suggestion"
  )

  local -a failed_routes=()
  local route rname
  for route in "${!spec_routes[@]}"; do
    for rname in ${spec_routes[$route]}; do
      if [[ "${row_status[$rname]:-missing}" != "pass" ]]; then
        failed_routes+=("$route")
        break
      fi
    done
  done

  if ((${#failed_routes[@]} > 0)); then
    row_fail "$row" "inventory" "MEMBER_FAILED" "${#failed_routes[@]} spec-driven routes had failing rows: ${failed_routes[*]}"
    return
  fi
  row_pass "$row"
}

run_spec() {
  run_spec_for_doc "spec"
  run_spec_for_doc "verification"
  run_spec_inventory
}


run_tree() {
  local row="create-under-root"
  make_tree 1
  send POST "/api/v1/issues" "$(jq -cn --arg p "$project" --arg parent "$tree_root" --argjson a "$(actor_json)" \
    '{project: $p, title: "Child created under root (v1)", parent: $parent, force: true, actor: $a}')"
  if [[ "$status" != "201" ]]; then
    row_fail_http "$row"
  else
    local created_v1
    created_v1="$(jq -er '.key' "$work/body")"
    send POST "/api/v2/issues" "$(jq -cn --arg p "$project" --arg parent "$tree_root" --argjson a "$(actor_json)" \
      '{project: $p, title: "Child created under root (v2)", parent: $parent, force: true, actor: $a}')"
    if [[ "$status" != "201" ]]; then
      row_fail_http "$row"
    else
      local created_v2
      created_v2="$(jq -er '.key' "$work/body")"
      if check_issue_fields "$row" "$created_v1" "$tree_root" '[]' "triage" "issue.created" &&
         check_issue_fields "$row" "$created_v2" "$tree_root" '[]' "triage" "issue.created"; then
        row_pass "$row"
      fi
    fi
  fi

  row="move-unlabelled-under-root"
  make_tree 1
  person_send POST "/api/v1/issues" "$(jq -cn --arg p "$project" --arg t "Unlabelled root ${tree_seq}" \
    '{project: $p, title: $t, force: true}')"
  fixture_want_status 201 "create unlabelled root for move-unlabelled-under-root"
  local unlabelled
  unlabelled="$(jq -er '.key' "$work/body")" || fixture_fail "read unlabelled key" "$(body)"
  send PATCH "/api/v1/issues/${unlabelled}" "$(jq -cn --arg parent "$tree_root" --argjson a "$(actor_json)" \
    '{parent: $parent, actor: $a}')"
  if [[ "$status" != "200" ]]; then
    row_fail_http "$row"
  elif check_issue_fields "$row" "$unlabelled" "$tree_root" '[]' "triage"; then
    row_pass "$row"
  fi

  row="move-child-under-sibling"
  make_tree 2
  send PATCH "/api/v1/issues/${tree_child}" "$(jq -cn --arg parent "$tree_child2" --argjson a "$(actor_json)" \
    '{parent: $parent, actor: $a}')"
  if [[ "$status" != "200" ]]; then
    row_fail_http "$row"
  elif check_issue_fields "$row" "$tree_child" "$tree_child2" '[]' "triage"; then
    row_pass "$row"
  fi

  row="move-child-to-root"
  make_tree 1
  send PATCH "/api/v1/issues/${tree_child}" "$(jq -cn --argjson a "$(actor_json)" \
    '{parent: null, actor: $a}')"
  if [[ "$status" != "200" ]]; then
    row_fail_http "$row"
  elif check_issue_fields "$row" "$tree_child" "" '[]' "triage"; then
    row_pass "$row"
  fi

  row="refuse-legion-label-removal"
  make_tree 1
  get "/api/v1/issues/${tree_root}"
  fixture_want_status 200 "read ${tree_root} before label removal"
  local before_seq
  before_seq="$(jq -er '.last_seq | numbers' "$work/body")" ||
    fixture_fail "read ${tree_root} sequence" "$(body)"
  send PATCH "/api/v1/issues/${tree_root}" "$(jq -cn --argjson a "$(actor_json)" \
    '{labels: [], actor: $a}')"
  if [[ "$status" != "403" || "$(api_code)" != "LEGION_LABEL_NOT_PERMITTED" ]]; then
    row_fail "$row" "$status" "$(api_code)" "expected 403 LEGION_LABEL_NOT_PERMITTED: $(api_error)"
  else
    get "/api/v1/issues/${tree_root}"
    if [[ "$status" != "200" ]]; then
      row_fail_http "$row"
    elif jq -e --argjson seq "$before_seq" '(.labels // []) == ["legion"] and .last_seq == $seq' "$work/body" >/dev/null; then
      row_pass "$row"
    else
      row_fail "$row" "$status" "ASSERT_LABELS" "${tree_root} must keep its label and sequence ${before_seq}: $(body)"
    fi
  fi

  row="person-remove-legion-label"
  person_send PATCH "/api/v1/issues/${tree_root}" '{"labels":[]}'
  if [[ "$status" != "200" ]]; then
    row_fail_http "$row"
  else
    get "/api/v1/issues/${tree_root}"
    if [[ "$status" != "200" ]]; then
      row_fail_http "$row"
    elif ! jq -e '(.labels // []) == []' "$work/body" >/dev/null; then
      row_fail "$row" "$status" "ASSERT_LABELS" "${tree_root} must have no labels: $(body)"
    else
      get "/api/v1/issues/${tree_root}/events?after=${before_seq}&limit=20"
      if [[ "$status" != "200" ]]; then
        row_fail_http "$row"
      elif jq -e --arg login "$dev_login" 'any(.[]; .type == "issue.updated" and .actor.kind == "user" and .actor.id == $login)' "$work/body" >/dev/null; then
        row_pass "$row"
      else
        row_fail "$row" "$status" "ASSERT_ACTOR" "${tree_root} must record the owner's label removal: $(body)"
      fi
    fi
  fi

  row="close-root-unlink-children"
  make_tree 1
  send POST "/api/v1/issues/${tree_root}/status-change" "$(jq -cn --argjson a "$(actor_json)" \
    '{status: "done", unlink_children: true, actor: $a}')"
  if [[ "$status" != "200" ]]; then
    row_fail_http "$row"
  elif check_issue_fields "$row" "$tree_root" "" '["legion"]' "done" &&
       check_issue_fields "$row" "$tree_child" "" '[]' "triage"; then
    row_pass "$row"
  fi
}


rename_doc_id=""
rename_doc_slug=""

make_rename_fixture() {
  make_unmarked_tree 1
  person_send POST "/api/v1/issues/${tree_child}/artifacts" "$(jq -cn --arg c "Notes of tree ${tree_seq}." \
    '{name: "notes.md", content: $c}')"
  fixture_want_status 201 "upload notes.md on ${tree_child}"
  rename_doc_id="$(jq -er '.artifact.id' "$work/body")" || fixture_fail "read notes.md id" "$(body)"
  rename_doc_slug="$(jq -er '.artifact.slug' "$work/body")" || fixture_fail "read notes.md slug" "$(body)"
}

make_resolved_thread_fixture() {
  make_unmarked_tree 1
  person_send POST "/api/v1/issues/${tree_child}/comments" \
    "$(jq -cn --arg b "A thread of tree ${tree_seq} to reopen." '{body: $b}')"
  fixture_want_status 201 "create a comment thread on ${tree_child}"
  spec_comment_id="$(jq -er '.id' "$work/body")" || fixture_fail "read the thread's id" "$(body)"
  person_send POST "/api/v1/comments/${spec_comment_id}/resolve" '{}'
  fixture_want_status 200 "alice resolves thread ${spec_comment_id}"
}

check_renamed() {
  local row="$1" want_name="$2" want_actor="$3" got
  get "/api/v1/artifacts/${rename_doc_id}"
  if [[ "$status" != "200" ]]; then
    row_fail_http "$row"
    return 1
  fi
  got="$(jq -r '"\(.name)|\(.slug)"' "$work/body")"
  if [[ "$got" != "${want_name}|${rename_doc_slug}" ]]; then
    row_fail "$row" "$status" "ASSERT_NAME" "name|slug=${got}, want ${want_name}|${rename_doc_slug}"
    return 1
  fi
  check_event_actor "$row" "$tree_child" "artifact.renamed" "$rename_doc_id" "$want_actor"
}

check_reopened() {
  local row="$1" want_actor="$2" got
  get "/api/v1/comments/${spec_comment_id}"
  if [[ "$status" != "200" ]]; then
    row_fail_http "$row"
    return 1
  fi
  got="$(jq -c '{resolved: .comment.resolved, resolved_by: .comment.resolved_by}' "$work/body")"
  if [[ "$got" != '{"resolved":false,"resolved_by":null}' ]]; then
    row_fail "$row" "$status" "ASSERT_REOPENED" "thread ${got}, want open with no resolver"
    return 1
  fi
  check_event_actor "$row" "$tree_child" "comment.reopened" "$spec_comment_id" "$want_actor"
}

person_scope_rename() {
  local row="$1" as="$2" version="$3" want_actor="$4" name
  make_rename_fixture
  name="Renamed notes ${tree_seq}"
  send_as_writer "$as" PATCH "/api/${version}/artifacts/${rename_doc_id}" "$(jq -cn --arg n "$name" '{name: $n}')"
  if [[ "$status" != "200" ]]; then
    row_fail_http "$row"
  elif check_renamed "$row" "$name" "$want_actor"; then
    row_pass "$row"
  fi
}

person_scope_decide() {
  local row="$1" as="$2" version="$3" accepted="$4" want_actor="$5" verb="reject" state="rejected"
  if [[ "$accepted" == "true" ]]; then
    verb="accept"
    state="accepted"
  fi
  make_spec_fixture spec 0 1 0
  if [[ "$version" == "v1" ]]; then
    send_as_writer "$as" POST "/api/v1/comments/${spec_comment_id}/${verb}" '{}'
  else
    send_as_writer "$as" PUT "/api/v2/comments/${spec_comment_id}/state" "$(jq -cn --arg s "$state" '{state: $s}')"
  fi
  if [[ "$status" != "200" ]]; then
    row_fail_http "$row"
  elif check_suggestion_decided "$row" "$spec_doc_id" "$spec_comment_id" "$accepted" "$want_actor"; then
    row_pass "$row"
  fi
}

person_scope_decide_cli() {
  local row="$1" verb="$2" accepted="$3" rc=0
  make_spec_fixture spec 0 1 0
  cli_literal "dispatch ${verb}-suggestion --comment ${spec_comment_id}" || rc=$?
  if ((rc != 0)); then
    row_fail_cli "$row" "$rc"
  elif check_suggestion_decided "$row" "$spec_doc_id" "$spec_comment_id" "$accepted"; then
    row_pass "$row"
  fi
}

person_scope_reopen() {
  local row="$1" as="$2" version="$3" want_actor="$4"
  make_resolved_thread_fixture
  if [[ "$version" == "v1" ]]; then
    send_as_writer "$as" POST "/api/v1/comments/${spec_comment_id}/reopen" '{}'
  else
    send_as_writer "$as" PUT "/api/v2/comments/${spec_comment_id}/state" '{"state":"open"}'
  fi
  if [[ "$status" != "200" ]]; then
    row_fail_http "$row"
  elif check_reopened "$row" "$want_actor"; then
    row_pass "$row"
  fi
}

run_person_scope() {
  local row rc name me="session/${session}" alice_writer="user/${dev_login}"

  person_scope_rename rename-v1 agent v1 "$me"
  person_scope_rename rename-v2 agent v2 "$me"

  row="rename-cli"
  make_rename_fixture
  name="Renamed notes ${tree_seq}"
  rc=0
  cli_literal "dispatch artifact-rename --issue ${tree_child} --artifact ${rename_doc_slug} --name '${name}'" || rc=$?
  if ((rc != 0)); then
    row_fail_cli "$row" "$rc"
  elif check_renamed "$row" "$name" "$me"; then
    row_pass "$row"
  fi

  person_scope_decide accept-v1 agent v1 true "$me"
  person_scope_decide reject-v1 agent v1 false "$me"
  person_scope_decide accept-v2 agent v2 true "$me"
  person_scope_decide reject-v2 agent v2 false "$me"
  person_scope_decide_cli accept-cli accept true
  person_scope_decide_cli reject-cli reject false

  person_scope_reopen reopen-v1 agent v1 "$me"
  person_scope_reopen reopen-v2 agent v2 "$me"

  row="reopen-cli"
  make_resolved_thread_fixture
  rc=0
  cli_literal "dispatch reopen-comment --comment ${spec_comment_id}" || rc=$?
  if ((rc != 0)); then
    row_fail_cli "$row" "$rc"
  elif check_reopened "$row" "$me"; then
    row_pass "$row"
  fi

  mint_personal_token person '["person"]'
  request bearer:person GET "/api/v1/whoami"
  if check_whoami person-token-whoami '["person"]' ""; then
    row_pass person-token-whoami
  fi
  person_scope_rename person-token-rename-v1 bearer:person v1 "$alice_writer"
  person_scope_rename person-token-rename-v2 bearer:person v2 "$alice_writer"
  person_scope_decide person-token-accept-v1 bearer:person v1 true "$alice_writer"
  person_scope_decide person-token-reject-v1 bearer:person v1 false "$alice_writer"
  person_scope_decide person-token-accept-v2 bearer:person v2 true "$alice_writer"
  person_scope_decide person-token-reject-v2 bearer:person v2 false "$alice_writer"
  person_scope_reopen person-token-reopen-v1 bearer:person v1 "$alice_writer"
  person_scope_reopen person-token-reopen-v2 bearer:person v2 "$alice_writer"
}


readonly broker_session="ses-own-broker"
readonly intruder_session="ses-intruder"

declare -A own_session=(
  [token]="$session"
  [personal]="ses-own-personal"
  [personal-person]="ses-own-person"
  [broker]="$broker_session"
)

own_cli() {
  local cred="$1"
  shift
  case "$cred" in
    token) cli "$@" ;;
    broker) cli_broker "$@" ;;
    *) cli_as "${own_session[$cred]}" "$(<"$work/token.${cred}")" "$@" ;;
  esac
}

post_path() {
  if [[ "$1" == "comment" ]]; then
    printf '/api/v1/comments/%s' "$2"
  else
    printf '/api/v1/messages/%s' "$2"
  fi
}

check_own_post() {
  local row="$1" kind="$2" id="$3" op="$4" cred="$5" corrected="$6" owner="null" got want
  [[ "$cred" == "token" ]] || owner="\"${dev_login}\""
  get "$(post_path "$kind" "$id")"
  if [[ "$status" != "200" ]]; then
    row_fail_http "$row"
    return 1
  fi
  got="$(jq -c --arg k "$kind" '.[$k].author | {kind, id, owner}' "$work/body")"
  want="$(jq -cn --arg s "${own_session[$cred]}" --argjson o "$owner" '{kind: "session", id: $s, owner: $o}')"
  if [[ "$got" != "$want" ]]; then
    row_fail "$row" "$status" "ASSERT_AUTHOR" "${kind} ${id} author ${got}, want ${want}"
    return 1
  fi
  if [[ "$op" == "edit" ]]; then
    got="$(jq -c --arg k "$kind" '.[$k] | {body, edited: (.edited_at != null), deleted: (.deleted_at != null)}' "$work/body")"
    want="$(jq -cn --arg b "$corrected" '{body: $b, edited: true, deleted: false}')"
  else
    got="$(jq -c --arg k "$kind" '.[$k] | {deleted: (.deleted_at != null), deleted_by: "\(.deleted_by.kind // "")/\(.deleted_by.id // "")"}' "$work/body")"
    want="$(jq -cn --arg s "session/${own_session[$cred]}" '{deleted: true, deleted_by: $s}')"
  fi
  if [[ "$got" != "$want" ]]; then
    row_fail "$row" "$status" "ASSERT_${op^^}" "${kind} ${id} reads ${got}, want ${want}"
    return 1
  fi
}

own_post_row() {
  local cred="$1" kind="$2" op="$3" row="$1-$3-$2" rc=0 id corrected
  make_issue
  own_cli "$cred" "$kind" --issue "$plain_issue" --body "A ${kind} ${own_session[$cred]} posts." \
    >"$work/out" 2>&1 || rc=$?
  if ((rc != 0)); then
    row_fail_cli "$row" "$rc"
    return
  fi
  id="$(sed -n "s/^Posted ${kind} \([0-9a-f-]*\).*/\1/p" "$work/out")"
  if [[ -z "$id" ]]; then
    row_fail "$row" "exit=0" "ASSERT_POSTED" "dispatch ${kind} printed no id: $(sanitize_line <"$work/out")"
    return
  fi
  corrected="The ${kind} ${own_session[$cred]} corrected."
  if [[ "$op" == "edit" ]]; then
    own_cli "$cred" "edit-${kind}" "--${kind}" "$id" --body "$corrected" >"$work/out" 2>&1 || rc=$?
  else
    own_cli "$cred" "delete-${kind}" "--${kind}" "$id" >"$work/out" 2>&1 || rc=$?
  fi
  if ((rc != 0)); then
    row_fail_cli "$row" "$rc"
  elif check_own_post "$row" "$kind" "$id" "$op" "$cred" "$corrected"; then
    row_pass "$row"
  fi
}

not_author_row() {
  local kind="$1" op="$2" via="$3" row="not-author-$2-$1-$3" rc=0 id text answered original got
  make_issue
  original="A ${kind} ${session} posts."
  send POST "/api/v1/issues/${plain_issue}/${kind}s" "$(jq -cn --arg b "$original" --argjson a "$(actor_json)" \
    '{body: $b, actor: $a}')"
  fixture_want_status 201 "post a ${kind} as ${session} on ${plain_issue}"
  id="$(jq -er '.id' "$work/body")" || fixture_fail "read the ${kind}'s id" "$(body)"

  if [[ "$via" == "cli" ]]; then
    if [[ "$op" == "edit" ]]; then
      cli_as "$intruder_session" "$token" "edit-${kind}" "--${kind}" "$id" --body "Intruded." >"$work/out" 2>&1 || rc=$?
    else
      cli_as "$intruder_session" "$token" "delete-${kind}" "--${kind}" "$id" >"$work/out" 2>&1 || rc=$?
    fi
    text="$(sanitize_line <"$work/out")"
    answered="exit=${rc}"
    if ((rc == 0)) || [[ "$text" != *NOT_AUTHOR* ]]; then
      row_fail_cli "$row" "$rc"
      return
    fi
  else
    if [[ "$op" == "edit" ]]; then
      send PATCH "/api/${via}/${kind}s/${id}" "$(jq -cn --argjson a "$(actor_json "$intruder_session")" \
        '{body: "Intruded.", actor: $a}')"
    else
      send DELETE "/api/${via}/${kind}s/${id}" "$(jq -cn --argjson a "$(actor_json "$intruder_session")" '{actor: $a}')"
    fi
    if [[ "$status" != "403" || "$(api_code)" != "NOT_AUTHOR" ]]; then
      row_fail_http "$row"
      return
    fi
    text="$(api_error)"
    answered="$status"
  fi
  if [[ "$text" != *"$session"* || "$text" != *"$intruder_session"* ]]; then
    row_fail "$row" "$answered" "NOT_AUTHOR" "the message must name the recorded author ${session} and the compared writer ${intruder_session}: ${text}"
    return
  fi

  get "$(post_path "$kind" "$id")"
  if [[ "$status" != "200" ]]; then
    row_fail_http "$row"
    return
  fi
  got="$(jq -c --arg k "$kind" '.[$k] | {body, edited_at, deleted_at}' "$work/body")"
  if [[ "$got" != "$(jq -cn --arg b "$original" '{body: $b, edited_at: null, deleted_at: null}')" ]]; then
    row_fail "$row" "$status" "ASSERT_UNCHANGED" "the refused ${op} changed the ${kind}: ${got}"
    return
  fi
  row_pass "$row"
}

run_own_post() {
  local cred kind op via

  mint_personal_token personal '[]'
  request bearer:personal GET "/api/v1/whoami"
  if check_whoami personal-whoami '[]' ""; then
    row_pass personal-whoami
  fi
  mint_personal_token personal-person '["person"]'
  request bearer:personal-person GET "/api/v1/whoami"
  if check_whoami personal-person-whoami '["person"]' ""; then
    row_pass personal-person-whoami
  fi
  bun "$script_dir/broker-session.ts" mint "$work/broker.key" "$broker_session" "$dev_login" "$project" \
    >"$work/broker.token" 2>"$work/curl" || fixture_fail "mint a broker token of ${broker_session}" "$(<"$work/curl")"
  bun "$script_dir/writer-refusals-dpop-pem.ts" "$work/broker.key" "$work/broker.pem" 2>"$work/curl" ||
    fixture_fail "write the broker token's key as PEM" "$(<"$work/curl")"
  request broker GET "/api/v1/whoami"
  if check_whoami broker-whoami '["person"]' "$broker_session"; then
    row_pass broker-whoami
  fi

  for cred in token personal personal-person broker; do
    for kind in comment message; do
      for op in edit delete; do
        own_post_row "$cred" "$kind" "$op"
      done
    done
  done

  for via in v1 v2 cli; do
    for kind in comment message; do
      for op in edit delete; do
        not_author_row "$kind" "$op" "$via"
      done
    done
  done
}


readonly watcher_session="ses-watcher"

reads_doc_id=""
reads_doc_slug=""
reads_path=""
reads_base=""

psql_fixture() {
  env -u PGHOSTADDR -u PGSERVICE -u PGSERVICEFILE psql "$database_url" -v ON_ERROR_STOP=1 -Atqc "$2" \
    >"$work/psql.out" 2>"$work/psql" || fixture_fail "$1" "psql: $(<"$work/psql")"
}

seed_interests() {
  local code
  code="$(curl -sS -X PUT -o "$work/envoy" -w '%{http_code}' -H 'Content-Type: application/json' \
    --data-binary "$1" "${fake_envoy}/__fixture/interests" 2>"$work/curl")" || code="curl_error"
  [[ "$code" == "200" ]] ||
    fixture_fail "seed the fake Envoy's interests" "HTTP ${code}: $(head -c 300 "$work/envoy") $(<"$work/curl")"
}

interests_of() {
  jq -cn --arg o "$session" --arg w "$watcher_session" \
    '($ARGS.positional | map(. + ".>")) as $topics
     | [{session_id: $o, topics: $topics, updated_at: 1762000000000, last_seen: 1762000000000},
        {session_id: $w, topics: $topics, updated_at: 1762000001000, last_seen: 1762000001000}]' \
    --args "$@"
}

unsubscribe_total=0

read_unsubscribe_calls() {
  curl -fsS -o "$work/envoy" "${fake_envoy}/__fixture/unsubscribe-calls" 2>"$work/curl" ||
    fixture_fail "read the fake Envoy's unsubscribe calls" "$(<"$work/curl")"
}

count_unsubscribes() {
  read_unsubscribe_calls
  unsubscribe_total="$(jq --arg s "$1" --arg t "$2" \
    '[.[] | select(.session_id == $s and (.topics | index($t)))] | length' "$work/envoy")"
}

unsubscribed() {
  count_unsubscribes "$1" "$2"
  ((unsubscribe_total > 0))
}

make_project_document() {
  tree_seq=$((tree_seq + 1))
  person_send POST "/api/v1/projects/$1/artifacts" "$(jq -cn --arg n "brief-${tree_seq}.md" \
    --arg c "Brief ${tree_seq} of $1." '{name: $n, content: $c}')"
  fixture_want_status 201 "upload a document to project $1"
  reads_doc_id="$(jq -er '.artifact.id' "$work/body")" || fixture_fail "read the document's id" "$(body)"
  reads_doc_slug="$(jq -er '.artifact.slug' "$work/body")" || fixture_fail "read the document's slug" "$(body)"
}

reads_owner() {
  local in="${2:-$project}"
  if [[ "$1" == "issue" ]]; then
    make_issue "$in"
    reads_path="/issues/${plain_issue}"
    reads_base="notifications.dispatch.issue.${plain_issue}"
  else
    make_project_document "$in"
    reads_path="/artifacts/${reads_doc_id}"
    reads_base="notifications.dispatch.document.${in}.${reads_doc_slug}"
  fi
}

check_reads_alike() {
  local row="$1" path="$2" filter="$3" bearer_read person_read
  get "$path"
  if [[ "$status" != "200" ]]; then
    row_fail_http "$row"
    return
  fi
  bearer_read="$(jq -cS . "$work/body")"
  person_send GET "$path"
  if [[ "$status" != "200" ]]; then
    row_fail "$row" "$status" "$(api_code)" "alice's read of ${path}: $(api_error)"
    return
  fi
  person_read="$(jq -cS . "$work/body")"
  if [[ "$bearer_read" != "$person_read" ]]; then
    row_fail "$row" "200" "ASSERT_SAME" "the shared bearer read ${bearer_read}; alice read ${person_read}"
    return
  fi
  if ! jq -e --arg l "$dev_login" --arg o "$session" --arg w "$watcher_session" "$filter" "$work/body" >/dev/null; then
    row_fail "$row" "200" "ASSERT_ROWS" "${filter} does not hold of ${person_read}"
    return
  fi
  row_pass "$row"
}

reads_known_sessions() {
  make_issue
  send POST "/api/v1/issues/${plain_issue}/messages" "$(jq -cn --argjson a "$(actor_json)" \
    '{body: "A record of ses-other.", actor: $a}')"
  fixture_want_status 201 "post a message as ${session} on ${plain_issue}"
  check_reads_alike "$1" "$2?id=$(q "$session")&id=ses-never-wrote" "$3"
}

reads_subscribers() {
  reads_owner "$3"
  seed_interests "$(interests_of "$reads_base")"
  check_reads_alike "$1" "/api/$2${reads_path}/subscribers" "$4"
}

unsubscribe_own() {
  local row="$1" version="$2" owner="$3"
  reads_owner "$owner"
  seed_interests "$(interests_of "$reads_base")"
  send DELETE "/api/${version}${reads_path}/subscribers/${session}" "$(jq -cn --argjson a "$(actor_json)" '{actor: $a}')"
  if [[ "$status" != "204" ]]; then
    row_fail_http "$row"
  elif ! unsubscribed "$session" "${reads_base}.>"; then
    row_fail "$row" "204" "ASSERT_UNSUBSCRIBED" "the fake Envoy recorded no unsubscribe of ${session} from ${reads_base}.>"
  elif [[ "$owner" == "document" ]] ||
       check_event_actor "$row" "$plain_issue" "subscription.removed" "$session" "session/${session}"; then
    row_pass "$row"
  fi
}

unsubscribe_other() {
  local row="$1" version="$2"
  reads_owner issue
  seed_interests "$(interests_of "$reads_base")"
  send DELETE "/api/${version}${reads_path}/subscribers/${watcher_session}" "$(jq -cn --argjson a "$(actor_json)" '{actor: $a}')"
  if [[ "$status" != "403" || "$(api_code)" != "OAUTH_SCOPE_REQUIRED" ]]; then
    row_fail_http "$row"
  elif ! grep -qi '^www-authenticate:.*scope="person"' "$work/headers"; then
    row_fail "$row" "$status" "OAUTH_SCOPE_REQUIRED" "its challenge names no person scope: $(api_error)"
  elif unsubscribed "$watcher_session" "${reads_base}.>"; then
    row_fail "$row" "$status" "ASSERT_KEPT" "the fake Envoy recorded an unsubscribe of ${watcher_session} from ${reads_base}.>"
  else
    row_pass "$row"
  fi
}

reads_private_project() {
  local row="private-project" hidden path family issue_base issue_path doc_base doc_path
  local -a paths
  local -A not_found
  make_project P
  hidden="$side_project"
  reads_owner issue "$hidden"
  issue_base="$reads_base"
  issue_path="$reads_path"
  reads_owner document "$hidden"
  doc_base="$reads_base"
  doc_path="$reads_path"
  seed_interests "$(interests_of "$issue_base" "$doc_base")"
  make_private "$hidden"
  paths=("/api/v1${issue_path}/subscribers" "/api/v2${issue_path}/subscribers"
    "/api/v1${doc_path}/subscribers" "/api/v2${doc_path}/subscribers")
  not_found=(["/api/v1${issue_path}/subscribers"]=ISSUE_NOT_FOUND ["/api/v2${issue_path}/subscribers"]=ISSUE_NOT_FOUND
    ["/api/v1${doc_path}/subscribers"]=ARTIFACT_NOT_FOUND ["/api/v2${doc_path}/subscribers"]=ARTIFACT_NOT_FOUND)

  for path in "${paths[@]}"; do
    person_send GET "$path"
    if [[ "$status" != "200" ]]; then
      row_fail "$row" "$status" "$(api_code)" "alice's read of ${path}: $(api_error)"
      return
    fi
    if ! jq -e --arg w "$watcher_session" 'any((.items? // .)[]; .session_id == $w)' "$work/body" >/dev/null; then
      row_fail "$row" "$status" "ASSERT_ROWS" "alice's read of ${path} lists no ${watcher_session}: $(body)"
      return
    fi
  done
  for path in "${paths[@]}"; do
    get "$path"
    if [[ "$status" != "404" || "$(api_code)" != "${not_found[$path]}" ]]; then
      row_fail "$row" "$status" "$(api_code)" "alice's four reads answered 200; the shared bearer's read of ${path} must be 404 ${not_found[$path]}: $(api_error)"
      return
    fi
  done
  for path in "${paths[@]}"; do
    send DELETE "${path}/${session}" "$(jq -cn --argjson a "$(actor_json)" '{actor: $a}')"
    if [[ "$status" != "404" || "$(api_code)" != "${not_found[$path]}" ]]; then
      row_fail "$row" "$status" "$(api_code)" "${session}'s removal of its own subscription, DELETE ${path}/${session}, must be 404 ${not_found[$path]}: $(api_error)"
      return
    fi
  done
  for family in "$issue_base" "$doc_base"; do
    if unsubscribed "$session" "${family}.>"; then
      row_fail "$row" "404" "ASSERT_KEPT" "the fake Envoy recorded an unsubscribe of ${session} from ${family}.>"
      return
    fi
  done
  row_pass "$row"
}

run_reads() {
  require_env DATABASE_URL
  require_commands psql
  loopback_database_url "$database_url" || fixture_fail "read DATABASE_URL" "it names no one loopback PostgreSQL"

  check_reads_alike users-v1 "/api/v1/users" 'any(.users[]; .login == $l)'
  check_reads_alike users-v2 "/api/v2/users" 'any(.items[]; .login == $l)'
  reads_known_sessions known-sessions-v1 "/api/v1/agents/known" '[.sessions[].session_id] == [$o]'
  reads_known_sessions known-sessions-v2 "/api/v2/known-sessions" '[.items[].session_id] == [$o]'
  reads_subscribers issue-subscribers-v1 v1 issue '[.[].session_id] | sort == ([$o, $w] | sort)'
  reads_subscribers issue-subscribers-v2 v2 issue '[.items[].session_id] | sort == ([$o, $w] | sort)'
  reads_subscribers document-subscribers-v1 v1 document '[.[].session_id] | sort == ([$o, $w] | sort)'
  reads_subscribers document-subscribers-v2 v2 document '[.items[].session_id] | sort == ([$o, $w] | sort)'

  unsubscribe_own unsubscribe-own-issue-v1 v1 issue
  unsubscribe_own unsubscribe-own-issue-v2 v2 issue
  unsubscribe_own unsubscribe-own-document-v1 v1 document
  unsubscribe_own unsubscribe-own-document-v2 v2 document
  unsubscribe_other unsubscribe-other-issue-v1 v1
  unsubscribe_other unsubscribe-other-issue-v2 v2

  reads_private_project
}


readonly -a openapi_documents=(
  packages/contracts/schemas/dispatch-openapi.json
  packages/contracts/schemas/dispatch-openapi-v2.json
)

openapi_snapshot() {
  local tree="$1" document="$2" out="$3" commit="${4:-}" listed snapshot
  if [[ -n "$commit" ]]; then
    listed="$(git -C "$tree" ls-tree --name-only "$commit" -- "$document" 2>"$work/openapi-error")" ||
      fixture_fail "find ${document} at ${commit}" "$(<"$work/openapi-error")"
    if [[ -n "$listed" ]]; then
      git -C "$tree" show "${commit}:${document}" >"$out" 2>"$work/openapi-error" ||
        fixture_fail "read ${document} at ${commit}" "$(<"$work/openapi-error")"
      [[ -s "$out" ]] ||
        fixture_fail "read ${document} at ${commit}" "empty snapshot"
      return
    fi
    require_commands tar
    snapshot="$(mktemp -d "$work/openapi-source.XXXXXX")"
    if ! { git -C "$tree" archive "$commit" -- "${document%.json}" | tar -x -C "$snapshot"; } \
      2>"$work/openapi-error"; then
      fixture_fail "read ${document%.json} at ${commit}" "$(<"$work/openapi-error")"
    fi
    tree="$snapshot"
  fi
  if [[ -d "$tree/${document%.json}" ]]; then
    bun -e '
      const { openAPISource } = await import(process.argv[1]);
      process.stdout.write(openAPISource(process.argv[2]));
    ' "$head_tree/packages/contracts/scripts/openapi-files.ts" "$tree/$document" \
      >"$out" 2>"$work/openapi-error" ||
      fixture_fail "assemble ${document} in ${tree}" "$(<"$work/openapi-error")"
  else
    cat "$tree/$document" >"$out" 2>"$work/openapi-error" ||
      fixture_fail "read ${document} in ${tree}" "$(<"$work/openapi-error")"
  fi
  [[ -s "$out" ]] ||
    fixture_fail "read ${document} in ${tree}" "empty snapshot"
}

readonly -a openapi_expected_losers=(
  'PATCH /api/v1/artifacts/{id}'
  'POST /api/v1/comments/{id}/accept'
  'POST /api/v1/comments/{id}/reject'
  'POST /api/v1/comments/{id}/reopen'
  'GET /api/v1/users'
  'GET /api/v1/agents/known'
  'GET /api/v1/issues/{key}/subscribers'
  'GET /api/v1/artifacts/{id}/subscribers'
  'DELETE /api/v1/issues/{key}/subscribers/{session_id}'
  'DELETE /api/v1/artifacts/{id}/subscribers/{session_id}'
  'PATCH /api/v2/artifacts/{id}'
  'PUT /api/v2/comments/{id}/state authority body:state=open'
  'PUT /api/v2/comments/{id}/state authority body:state=accepted'
  'PUT /api/v2/comments/{id}/state authority body:state=rejected'
  'GET /api/v2/users'
  'GET /api/v2/known-sessions'
  'GET /api/v2/issues/{key}/subscribers'
  'GET /api/v2/artifacts/{id}/subscribers'
  'DELETE /api/v2/issues/{key}/subscribers/{session_id}'
  'DELETE /api/v2/artifacts/{id}/subscribers/{session_id}'
)

readonly -a openapi_optional_losers=(
  'DELETE /api/v1/artifacts/{id}'
  'DELETE /api/v2/artifacts/{id}'
)

readonly -a openapi_settings_gains=(
  'settings|PUT /api/v1/projects/{key}/architecture-sources/{owner}/{repo}'
  'settings|DELETE /api/v1/projects/{key}/architecture-sources/{owner}/{repo}'
  'settings|PUT /api/v2/projects/{key}/architecture-sources/{owner}/{repo}'
  'settings|DELETE /api/v2/projects/{key}/architecture-sources/{owner}/{repo}'
  'settings|PUT /api/v1/projects/{key}/legion/daemon'
  'settings|DELETE /api/v1/projects/{key}/legion/daemon'
  'settings|PUT /api/v2/projects/{key}/legion/daemon'
  'settings|DELETE /api/v2/projects/{key}/legion/daemon'
  'settings|PUT /api/v1/projects/{key}/proven-sessions'
  'settings|DELETE /api/v1/projects/{key}/proven-sessions'
  'settings|PUT /api/v1/projects/{key}/default-assignee'
  'settings|PUT /api/v1/projects/{key}/default-repository'
  'settings|PUT /api/v1/settings/delivery'
  'settings|PUT /api/v2/settings/delivery'
  'settings|PATCH /api/v2/projects/{key} authority body:default_assignee=null'
  'settings|PATCH /api/v2/projects/{key} authority body:default_repository=null'
  'settings|PATCH /api/v2/projects/{key} authority body:proven_sessions=null'
)

readonly -a openapi_settings_losses=(
  'person|DELETE /api/v1/projects/{key}/proven-sessions'
  'person|PUT /api/v1/projects/{key}/default-assignee'
  'person|PATCH /api/v2/projects/{key} authority body:default_assignee=null'
  'person|PATCH /api/v2/projects/{key} authority body:proven_sessions=false'
)

readonly openapi_units_filter='[.paths | to_entries[] | .key as $path | .value | to_entries[]
  | select(.key as $m | ["get", "put", "post", "delete", "patch", "head", "options", "trace"] | any(. == $m))
  | "\(.key | ascii_upcase) \($path)" as $op
  | {op: $op, unit: $op, scopes: (.value["x-oauth-scopes"] // [] | unique)},
    (.value["x-authorities"] // [] | .[]
      | {op: $op, unit: "\($op) authority \(.in):\(.name)=\(.value)", scopes: (.scopes // [] | unique)})]'

readonly openapi_compare_filter='
  def byunit: map({key: .unit, value: .scopes}) | from_entries;
  def ops: map({key: .op, value: true}) | from_entries;
  def set: map({key: ., value: true}) | from_entries;
  def listed: map(index("|") as $i | {unit: .[$i + 1:], scope: .[:$i]})
    | group_by(.unit) | map({key: .[0].unit, value: map(.scope)}) | from_entries;
  ($base | add) as $b | ($head | add) as $h | ($main | add | ops) as $mo
  | ($b | byunit) as $bu | ($h | byunit) as $hu | ($b | ops) as $bo | ($h | ops) as $ho
  | ($expected | set) as $want | ($optional | set) as $may
  | ($gains | listed) as $mayGain | ($losses | listed) as $mayLose
  | [($bo | keys[] | select($ho[.] | not)
       | if $mo[.] then {fail: true, text: "only at the base: \(.)"}
         else {fail: false, text: "gone on main at \($main_at), not compared: \(.)"} end),
     ($ho | keys[] | select($bo[.] | not) | {fail: false, text: "only at the head, not compared: \(.)"}),
     ($b[] | select($ho[.op]) | . as $u | ($u.scopes - ($hu[$u.unit] // [])) as $lost | select($lost != [])
       | ($lost - ($mayLose[$u.unit] // [])) as $unlisted
       | {lost: $u.unit, scopes: $lost,
          fail: ((($want[$u.unit] // $may[$u.unit] // false) or ($unlisted == [])) | not),
          text: "lost \($lost | join(",")) at \($u.unit): \(if $want[$u.unit] then "an expected loser"
            elif $may[$u.unit] then "it may lose it or keep it" elif $unlisted == [] then "a listed loss"
            else "not an expected loser" end)"}),
     ($h[] | select($bo[.op]) | . as $u | ($u.scopes - ($bu[$u.unit] // [])) as $gained | select($gained != [])
       | ($gained - ($mayGain[$u.unit] // [])) as $unlisted
       | {gained: $u.unit, scopes: $gained, fail: ($unlisted != []),
          text: "gained \($gained | join(",")) at \($u.unit)\(if $unlisted == [] then ": a listed gain" else "" end)"})]
    as $differences
  | ($differences | map(.lost // empty) | set) as $lost
  | ($differences | map(select(.lost) | {key: .lost, value: .scopes}) | from_entries) as $lostAt
  | ($differences | map(select(.gained) | {key: .gained, value: .scopes}) | from_entries) as $gainedAt
  | $differences
    + [$expected[] | select($lost[.] | not) | {fail: true, text: "kept its scopes at \(.): an expected loser"}]
    + [$mayGain | to_entries[] | .key as $unit | .value[] as $s
       | select(($gainedAt[$unit] // []) | any(.[]; . == $s) | not)
       | {fail: true, text: "did not gain \($s) at \($unit): a listed gain"}]
    + [$mayLose | to_entries[] | .key as $unit | .value[] as $s
       | select(($lostAt[$unit] // []) | any(.[]; . == $s) | not)
       | {fail: true, text: "kept \($s) at \($unit): a listed loss"}]
  | .[] | "\(if .fail then "FAIL" else "ok" end)\t\(.text)"'

openapi_main_commit=""

openapi_units() {
  local out="$1" document
  shift
  : >"$out"
  for document in "$@"; do
    jq -c "$openapi_units_filter" "$document" >>"$out" 2>"$work/jq" ||
      fixture_fail "read the operations of ${document}" "$(<"$work/jq")"
  done
}

openapi_compare() {
  jq -nr --slurpfile base "$work/openapi-base.units" --slurpfile head "$2" \
    --slurpfile main "$work/openapi-main.units" --arg main_at "$openapi_main_commit" \
    --argjson expected "$(jq -cn '$ARGS.positional' --args "${openapi_expected_losers[@]}")" \
    --argjson optional "$(jq -cn '$ARGS.positional' --args "${openapi_optional_losers[@]}")" \
    --argjson gains "$(jq -cn '$ARGS.positional' --args "${openapi_settings_gains[@]}")" \
    --argjson losses "$(jq -cn '$ARGS.positional' --args "${openapi_settings_losses[@]}")" \
    "$openapi_compare_filter" >"$work/openapi-$1.diff" 2>"$work/jq" ||
    fixture_fail "compare the OpenAPI documents (${1})" "$(<"$work/jq")"
  ! grep -q '^FAIL' "$work/openapi-$1.diff"
}

openapi_failures() {
  sed -n 's/^FAIL\t//p' "$work/openapi-$1.diff" | paste -sd ';' | sed 's/;/; /g'
}

openapi_control() {
  local row="$1"
  jq "$2" "$work/head-${openapi_documents[0]##*/}" >"$work/${row}.json" 2>"$work/jq" ||
    fixture_fail "change the head's /api/v1 document for ${row}" "$(<"$work/jq")"
  openapi_units "$work/${row}.units" "$work/${row}.json" "$work/head-${openapi_documents[1]##*/}"
  if openapi_compare "$row" "$work/${row}.units"; then
    row_fail "$row" "openapi" "CONTROL_PASSED" "the comparison took a head document changed by ${2}"
  elif ! grep -qxF "FAIL"$'\t'"$3" "$work/openapi-${row}.diff"; then
    row_fail "$row" "openapi" "CONTROL_MISSED" "the comparison failed without ${3}: $(openapi_failures "$row")"
  else
    row_pass "$row"
  fi
}

kept_openapi() {
  local document verdict text main_commit
  local -a base_documents=() head_documents=() main_documents=()
  main_commit="$(git -C "$head_tree" merge-base HEAD "$main_ref" 2>"$work/git")" ||
    fixture_fail "read the merge base of HEAD and ${main_ref} in ${head_tree} (WRITER_REFUSALS_MAIN_REF sets the ref)" \
      "$(<"$work/git")"
  openapi_main_commit="${main_commit:0:8}"
  for document in "${openapi_documents[@]}"; do
    openapi_snapshot "$head_tree" "$document" "$work/base-${document##*/}" "$base_commit"
    base_documents+=("$work/base-${document##*/}")
    openapi_snapshot "$head_tree" "$document" "$work/main-${document##*/}" "$main_commit"
    main_documents+=("$work/main-${document##*/}")
    openapi_snapshot "$head_tree" "$document" "$work/head-${document##*/}"
    head_documents+=("$work/head-${document##*/}")
  done
  openapi_units "$work/openapi-base.units" "${base_documents[@]}"
  openapi_units "$work/openapi-main.units" "${main_documents[@]}"
  openapi_units "$work/openapi-head.units" "${head_documents[@]}"

  local row="openapi-compare" compared=0
  openapi_compare "$row" "$work/openapi-head.units" || compared=1
  while IFS=$'\t' read -r verdict text; do
    printf 'DIFF: %s/%s: %s %s\n' "$section" "$row" "$verdict" "$text"
  done <"$work/openapi-${row}.diff"
  if ((compared == 0)); then
    row_pass "$row"
  else
    row_fail "$row" "openapi" "SCOPES_DIFFER" "$(openapi_failures "$row")"
  fi

  openapi_control kept-openapi-more '.paths["/api/v1/asks/{id}/answer"].post |= del(.["x-oauth-scopes"])' \
    'lost person at POST /api/v1/asks/{id}/answer: not an expected loser'
  openapi_control kept-openapi-fewer '.paths["/api/v1/artifacts/{id}"].patch["x-oauth-scopes"] = ["person"]' \
    'kept its scopes at PATCH /api/v1/artifacts/{id}: an expected loser'
  openapi_control kept-openapi-gain '.paths["/api/v1/asks/{id}/answer"].post["x-oauth-scopes"] += ["settings"]' \
    'gained settings at POST /api/v1/asks/{id}/answer'
  openapi_control kept-openapi-no-gain '.paths["/api/v1/settings/delivery"].put |= del(.["x-oauth-scopes"])' \
    'did not gain settings at PUT /api/v1/settings/delivery: a listed gain'
  openapi_control kept-openapi-person-kept \
    '.paths["/api/v1/projects/{key}/default-assignee"].put["x-oauth-scopes"] += ["person"]' \
    'kept person at PUT /api/v1/projects/{key}/default-assignee: a listed loss'
}

readonly live_session="ses-live"
readonly kept_broker_session="ses-kept-broker"

kept_refused() {
  local row="$1" code
  code="$(api_code)"
  if [[ "$status" != "$2" || "$code" != "$3" ]]; then
    row_fail "$row" "$status" "$code" "the refused request must answer $2 $3: $(api_error)"
    return 1
  fi
  if [[ $# -ge 4 ]] && ! grep -qi "^www-authenticate:.*scope=\"$4\"" "$work/headers"; then
    row_fail "$row" "$status" "$code" "its challenge names no $4 scope: $(api_error)"
    return 1
  fi
}

kept_admitted() {
  if [[ "$status" != "$2" ]]; then
    row_fail "$1" "$status" "$(api_code)" "the admitted request must answer $2: $(api_error)"
    return 1
  fi
}

kept_holds() {
  local row="$1" path="$2" filter="$3"
  shift 3
  get "$path"
  if [[ "$status" != "200" ]]; then
    row_fail_http "$row"
    return 1
  fi
  if ! jq -e "$@" "$filter" "$work/body" >/dev/null 2>&1; then
    row_fail "$row" "$status" "ASSERT_READ" "${filter} does not hold of GET ${path}: $(body)"
    return 1
  fi
}

role_holders_body() {
  jq -cn --arg s "${1:-}" --arg arch "$architect_session" \
    '{holders: [{role: "architect", session: $arch}]} + (if $s == "" then {} else {actor: {kind: "session", id: $s}} end)'
}

holds_architect() {
  jq -e --arg a "$architect_session" '[.holders[] | {role, session}] == [{role: "architect", session: $a}]' \
    "$work/body" >/dev/null 2>&1
}

seed_sessions() {
  local code
  code="$(curl -sS -X PUT -o "$work/envoy" -w '%{http_code}' -H 'Content-Type: application/json' \
    --data-binary "$(jq -cn '$ARGS.positional | map({session_id: ., title: "Session \(.)"})' --args "$@")" \
    "${fake_envoy}/__fixture/sessions" 2>"$work/curl")" || code="curl_error"
  [[ "$code" == "200" ]] ||
    fixture_fail "seed the fake Envoy's sessions" "HTTP ${code}: $(head -c 300 "$work/envoy") $(<"$work/curl")"
}

kept_post_id=""
kept_post() {
  send POST "/api/v1/issues/$2/$1s" "$(jq -cn --arg b "A $1 ${session} posts." --argjson a "$(actor_json)" \
    '{body: $b, actor: $a}')"
  fixture_want_status 201 "post a $1 as ${session} on $2"
  kept_post_id="$(jq -er '.id' "$work/body")" || fixture_fail "read the $1's id" "$(body)"
}


kept_ask_answer() {
  local row="ask-answer" ask
  make_issue
  send POST "/api/v1/issues/${plain_issue}/asks" "$(jq -cn --arg q "Which way does ${plain_issue} go?" \
    --argjson a "$(actor_json)" '{question: $q, options: [{label: "Left"}, {label: "Right"}], actor: $a}')"
  fixture_want_status 201 "open an ask on ${plain_issue}"
  ask="$(jq -er '.id' "$work/body")" || fixture_fail "read the ask's id" "$(body)"
  send POST "/api/v1/asks/${ask}/answer" "$(jq -cn --argjson a "$(actor_json)" \
    '{selected: ["Left"], expected_edited_at: null, actor: $a}')"
  kept_refused "$row" 403 OAUTH_SCOPE_REQUIRED person || return 0
  kept_holds "$row" "/api/v1/asks/${ask}" '.ask.state == "open"' || return 0
  person_send POST "/api/v1/asks/${ask}/answer" '{"selected":["Left"],"expected_edited_at":null}'
  kept_admitted "$row" 200 || return 0
  kept_holds "$row" "/api/v1/asks/${ask}" \
    '.ask.state == "answered" and .ask.answer.user == $l and .ask.answer.selected == ["Left"]' \
    --arg l "$dev_login" || return 0
  row_pass "$row"
}

kept_proven_sessions_off() {
  local row="proven-sessions-off" listed='any(.[]; .key == $k and .proven_sessions == ($on == "on"))'
  make_project A
  person_send PUT "/api/v1/projects/${side_project}/proven-sessions"
  fixture_want_status 200 "turn proven_sessions on in ${side_project}"
  send DELETE "/api/v1/projects/${side_project}/proven-sessions"
  kept_refused "$row" 403 OAUTH_SCOPE_REQUIRED settings || return 0
  kept_holds "$row" "/api/v1/projects" "$listed" --arg k "$side_project" --arg on on || return 0
  person_send DELETE "/api/v1/projects/${side_project}/proven-sessions"
  kept_admitted "$row" 200 || return 0
  kept_holds "$row" "/api/v1/projects" "$listed" --arg k "$side_project" --arg on off || return 0
  row_pass "$row"
}

kept_rebuild() {
  local row="rebuild" doc
  make_issue
  person_send POST "/api/v1/issues/${plain_issue}/artifacts" "$(jq -cn --arg c "Notes of ${plain_issue}." \
    '{name: "notes.md", content: $c}')"
  fixture_want_status 201 "upload notes.md on ${plain_issue}"
  doc="$(jq -er '.artifact.id' "$work/body")" || fixture_fail "read notes.md id" "$(body)"
  person_send POST "/api/v1/artifacts/_test/quiesce"
  fixture_want_status 200 "close every live document"
  psql_fixture "make notes.md of ${plain_issue} unloadable" \
    "delete from doc_settlements_pending where artifact_id = '${doc}';
     update doc_updates set update = '\\xff'::bytea where artifact_id = '${doc}'"
  send POST "/api/v1/artifacts/${doc}/rebuild" "$(jq -cn --argjson a "$(actor_json)" '{actor: $a}')"
  kept_refused "$row" 403 OAUTH_SCOPE_REQUIRED person || return 0
  person_send POST "/api/v1/artifacts/${doc}/rebuild" '{}'
  kept_admitted "$row" 200 || return 0
  if ! jq -e '.removed_updates > 0 and (.validation_error // "") != ""' "$work/body" >/dev/null 2>&1; then
    row_fail "$row" "$status" "ASSERT_REBUILT" "the rebuild replaced no history that failed to load: $(body)"
    return 0
  fi
  kept_holds "$row" "/api/v1/artifacts/${doc}/text" '.markdown | startswith($m)' \
    --arg m "Notes of ${plain_issue}." || return 0
  row_pass "$row"
}

kept_claim_force() {
  local row="claim-force"
  make_issue
  seed_sessions "$live_session"
  send POST "/api/v1/issues/${plain_issue}/claim" "$(jq -cn --argjson a "$(actor_json "$live_session")" '{actor: $a}')"
  fixture_want_status 200 "${live_session} claims ${plain_issue}"
  send POST "/api/v1/issues/${plain_issue}/claim" "$(jq -cn --argjson a "$(actor_json)" '{force: true, actor: $a}')"
  kept_refused "$row" 403 OAUTH_SCOPE_REQUIRED person || return 0
  kept_holds "$row" "/api/v1/issues/${plain_issue}" '.claim.actor.id == $s' --arg s "$live_session" || return 0
  person_send POST "/api/v1/issues/${plain_issue}/claim" '{"force":true}'
  kept_admitted "$row" 200 || return 0
  kept_holds "$row" "/api/v1/issues/${plain_issue}/events?order=desc&limit=20" \
    '[.[] | select(.type == "issue.claimed")][0]
     | .payload.reason == "forced" and .payload.previous_claim.actor.id == $s
       and .actor.kind == "user" and .actor.id == $l' \
    --arg s "$live_session" --arg l "$dev_login" || return 0
  row_pass "$row"
}

kept_subscription_other() {
  local row="subscription-other" hidden version target path topic_base topic before
  local visible_document visible_base private_issue issue_base private_document private_base
  reads_owner issue
  seed_interests "$(interests_of "$reads_base")"
  send DELETE "/api/v1${reads_path}/subscribers/${watcher_session}" "$(jq -cn --argjson a "$(actor_json)" '{actor: $a}')"
  kept_refused "$row" 403 OAUTH_SCOPE_REQUIRED person || return 0
  if unsubscribed "$watcher_session" "${reads_base}.>"; then
    row_fail "$row" "$status" "ASSERT_KEPT" "the fake Envoy recorded an unsubscribe of ${watcher_session} from ${reads_base}.>"
    return 0
  fi
  person_send DELETE "/api/v1${reads_path}/subscribers/${watcher_session}"
  kept_admitted "$row" 204 || return 0
  if ! unsubscribed "$watcher_session" "${reads_base}.>"; then
    row_fail "$row" "$status" "ASSERT_UNSUBSCRIBED" "the fake Envoy recorded no unsubscribe of ${watcher_session} from ${reads_base}.>"
    return 0
  fi
  mint_personal_token kept-person '["person"]'
  reads_owner document
  visible_document="$reads_path"
  visible_base="$reads_base"
  make_project U
  hidden="$side_project"
  reads_owner issue "$hidden"
  private_issue="$reads_path"
  issue_base="$reads_base"
  reads_owner document "$hidden"
  private_document="$reads_path"
  private_base="$reads_base"
  make_private "$hidden"
  for version in v1 v2; do
    for target in visible-document private-document private-issue; do
      case "$target" in
        visible-document) path="$visible_document"; topic_base="$visible_base" ;;
        private-issue) path="$private_issue"; topic_base="$issue_base" ;;
        private-document) path="$private_document"; topic_base="$private_base" ;;
      esac
      path="/api/${version}${path}/subscribers/${watcher_session}"
      topic="${topic_base}.>"
      seed_interests "$(interests_of "$topic_base")"
      read_unsubscribe_calls
      before="$(jq -er 'length' "$work/envoy")"
      case "$target" in
        visible-document)
          send DELETE "$path" "$(jq -cn --argjson a "$(actor_json)" '{actor: $a}')"
          kept_refused "$row" 403 OAUTH_SCOPE_REQUIRED person || return 0
          ;;
        private-document)
          request bearer:kept-person DELETE "$path"
          kept_refused "$row" 404 ARTIFACT_NOT_FOUND || return 0
          ;;
        private-issue)
          request bearer:kept-person DELETE "$path"
          kept_refused "$row" 404 ISSUE_NOT_FOUND || return 0
          ;;
      esac
      read_unsubscribe_calls
      if ! jq -e --argjson n "$before" 'length == $n' "$work/envoy" >/dev/null; then
        row_fail "$row" "$status" "ASSERT_KEPT" "DELETE ${path}: the refused request reached the fake Envoy's unsubscribe endpoint"
        return 0
      fi
      if [[ "$target" == "visible-document" ]]; then
        request bearer:kept-person DELETE "$path"
      else
        person_send DELETE "$path"
      fi
      kept_admitted "$row" 204 || return 0
      read_unsubscribe_calls
      if ! jq -e --argjson n "$before" --arg s "$watcher_session" --arg t "$topic" \
        '.[$n:] == [{session_id: $s, topics: [$t]}]' "$work/envoy" >/dev/null; then
        row_fail "$row" "$status" "ASSERT_UNSUBSCRIBED" "DELETE ${path}: expected one unsubscribe of ${watcher_session} from ${topic}"
        return 0
      fi
    done
  done
  row_pass "$row"
}


kept_p0_priority() {
  local row="p0-priority"
  make_issue
  send PATCH "/api/v1/issues/${plain_issue}" "$(jq -cn --argjson a "$(actor_json)" '{priority: 0, actor: $a}')"
  kept_refused "$row" 403 OAUTH_SCOPE_REQUIRED p0 || return 0
  kept_holds "$row" "/api/v1/issues/${plain_issue}" '.priority == null' || return 0
  person_send PATCH "/api/v1/issues/${plain_issue}" '{"priority":0}'
  kept_admitted "$row" 200 || return 0
  kept_holds "$row" "/api/v1/issues/${plain_issue}" '.priority == 0' || return 0
  row_pass "$row"
}

kept_p0_child() {
  local row="p0-child" parent child
  make_issue
  parent="$plain_issue"
  person_send PATCH "/api/v1/issues/${parent}" '{"priority":0}'
  fixture_want_status 200 "alice makes ${parent} P0"
  send PUT "/api/v1/issues/${parent}/role-holders" "$(role_holders_body "legion-daemon:${project}")"
  fixture_want_status 200 "publish ${architect_session} as the architect of ${parent}"
  send POST "/api/v1/issues" "$(jq -cn --arg p "$project" --arg parent "$parent" --argjson a "$(actor_json)" \
    '{project: $p, title: "A child of a P0 issue", parent: $parent, force: true, actor: $a}')"
  kept_refused "$row" 403 OAUTH_SCOPE_REQUIRED p0 || return 0
  send POST "/api/v1/issues" "$(jq -cn --arg p "$project" --arg parent "$parent" \
    --argjson a "$(actor_json "$architect_session")" \
    '{project: $p, title: "A child of a P0 issue", parent: $parent, force: true, actor: $a}')"
  kept_admitted "$row" 201 || return 0
  child="$(jq -r '.key' "$work/body")"
  kept_holds "$row" "/api/v1/issues/${child}" '.parent == $p and .priority == null' --arg p "$parent" || return 0
  row_pass "$row"
}

kept_not_author() {
  local kind="$1" row="not-author-$1" corrected="The $1 ${session} corrected."
  make_issue
  kept_post "$kind" "$plain_issue"
  send PATCH "/api/v1/${kind}s/${kept_post_id}" "$(jq -cn --argjson a "$(actor_json "$intruder_session")" \
    '{body: "Intruded.", actor: $a}')"
  kept_refused "$row" 403 NOT_AUTHOR || return 0
  send PATCH "/api/v1/${kind}s/${kept_post_id}" "$(jq -cn --arg b "$corrected" --argjson a "$(actor_json)" \
    '{body: $b, actor: $a}')"
  kept_admitted "$row" 200 || return 0
  kept_holds "$row" "$(post_path "$kind" "$kept_post_id")" '.[$k].body == $b and .[$k].author.id == $s' \
    --arg k "$kind" --arg b "$corrected" --arg s "$session" || return 0
  row_pass "$row"
}

kept_actor_session_mismatch() {
  local row="actor-session-mismatch" post='{body: "A message on a broker token.", actor: $a}'
  make_issue
  bun "$script_dir/broker-session.ts" mint "$work/broker.key" "$kept_broker_session" "$dev_login" "$project" \
    >"$work/broker.token" 2>"$work/curl" || fixture_fail "mint a broker token of ${kept_broker_session}" "$(<"$work/curl")"
  request broker POST "/api/v1/issues/${plain_issue}/messages" "$(jq -cn --argjson a "$(actor_json)" "$post")"
  kept_refused "$row" 403 ACTOR_SESSION_MISMATCH || return 0
  request broker POST "/api/v1/issues/${plain_issue}/messages" \
    "$(jq -cn --argjson a "$(actor_json "$kept_broker_session")" "$post")"
  kept_admitted "$row" 201 || return 0
  kept_holds "$row" "/api/v1/messages/$(jq -r '.id' "$work/body")" '.message.author.id == $s' \
    --arg s "$kept_broker_session" || return 0
  row_pass "$row"
}

kept_read_only_token() {
  local row="read-only-token" post
  make_issue
  mint_personal_token kept-read '["read"]'
  mint_personal_token kept-write '[]'
  post="$(jq -cn --argjson a "$(actor_json)" '{body: "A message on a personal token.", actor: $a}')"
  request bearer:kept-read POST "/api/v1/issues/${plain_issue}/messages" "$post"
  kept_refused "$row" 403 READ_ONLY_TOKEN || return 0
  request bearer:kept-write POST "/api/v1/issues/${plain_issue}/messages" "$post"
  kept_admitted "$row" 201 || return 0
  kept_holds "$row" "/api/v1/messages/$(jq -r '.id' "$work/body")" \
    '.message.author.id == $s and .message.author.owner == $l' --arg s "$session" --arg l "$dev_login" || return 0
  row_pass "$row"
}

kept_role_holder_forbidden() {
  local row="role-holder-forbidden"
  make_issue
  send PUT "/api/v1/issues/${plain_issue}/role-holders" "$(role_holders_body "$session")"
  kept_refused "$row" 403 ROLE_HOLDER_FORBIDDEN || return 0
  kept_holds "$row" "/api/v1/issues/${plain_issue}/role-holders" '.holders == []' || return 0
  send PUT "/api/v1/issues/${plain_issue}/role-holders" "$(role_holders_body "legion-daemon:${project}")"
  kept_admitted "$row" 200 || return 0
  get "/api/v1/issues/${plain_issue}/role-holders"
  if [[ "$status" != "200" ]] || ! holds_architect; then
    row_fail "$row" "$status" "ASSERT_HOLDERS" "the role holders read $(body)"
    return 0
  fi
  row_pass "$row"
}

kept_role_holder_not_proven() {
  local row="role-holder-not-proven"
  make_project B
  make_issue "$side_project"
  person_send PUT "/api/v1/projects/${side_project}/proven-sessions"
  fixture_want_status 200 "turn proven_sessions on in ${side_project}"
  send PUT "/api/v1/issues/${plain_issue}/role-holders" "$(role_holders_body "legion-daemon:${side_project}")"
  kept_refused "$row" 403 ROLE_HOLDER_NOT_PROVEN || return 0
  mint_daemon_token "$side_project"
  request broker:daemon PUT "/api/v1/issues/${plain_issue}/role-holders" "$(role_holders_body)"
  kept_admitted "$row" 200 || return 0
  get "/api/v1/issues/${plain_issue}/role-holders"
  if [[ "$status" != "200" ]] || ! holds_architect; then
    row_fail "$row" "$status" "ASSERT_HOLDERS" "the role holders read $(body)"
    return 0
  fi
  row_pass "$row"
}

kept_project_scope() {
  local row="project-scope" hidden post='{"body":"A message on a project token."}'
  make_project C
  make_issue "$side_project"
  hidden="$plain_issue"
  make_private "$side_project"
  make_issue
  mint_daemon_token "$project"
  request broker:daemon POST "/api/v1/issues/${hidden}/messages" "$post"
  kept_refused "$row" 403 PROJECT_SCOPE || return 0
  request broker:daemon POST "/api/v1/issues/${plain_issue}/messages" "$post"
  kept_admitted "$row" 201 || return 0
  kept_holds "$row" "/api/v1/messages/$(jq -r '.id' "$work/body")" '.message.author.id == $s' \
    --arg s "legion-daemon:${project}" || return 0
  row_pass "$row"
}

run_kept() {
  require_env DATABASE_URL
  require_commands psql paste
  loopback_database_url "$database_url" || fixture_fail "read DATABASE_URL" "it names no one loopback PostgreSQL"

  kept_openapi
  kept_ask_answer
  kept_proven_sessions_off
  kept_p0_priority
  kept_p0_child
  kept_rebuild
  kept_not_author comment
  kept_not_author message
  kept_claim_force
  kept_actor_session_mismatch
  kept_read_only_token
  kept_role_holder_forbidden
  kept_role_holder_not_proven
  kept_subscription_other
  kept_project_scope
}


# The first boot migrates a new database before it listens, and its stop waits out Dispatch's 30 s
# stopGrace (cmd/dispatch/shutdown.go).
readonly step_on_boot_bound_s=600
readonly step_on_stop_bound_s=40
readonly step_on_inbox_prefix="_INBOX_envoy.dispatch.e2e-step-on"
readonly -a step_on_rows=(
  unsubscribe-own-refused-issue-v1
  unsubscribe-own-refused-issue-v2
  unsubscribe-own-refused-document-v1
  unsubscribe-own-refused-document-v2
)

step_on_nats_url=""
step_on_app_pem=""

start_step_on_nats() {
  local line waited=0
  mkdir -p "$work/bin" "$work/nats-store"
  (cd -- "$dispatch_dir/../envoy" && go build -o "$work/bin/natsd" ./internal/testnats/cmd/natsd) >"$work/natsd-build" 2>&1 ||
    fixture_fail "build natsd in ${dispatch_dir}/../envoy" "$(tail -c 600 "$work/natsd-build")"
  "$work/bin/natsd" -envoy-stream -p -1 -store_dir "$work/nats-store" >"$work/nats.log" 2>&1 &
  step_on_nats_pid=$!
  until grep -qF 'natsd: provisioned ENVOY_NOTIFICATIONS' "$work/nats.log"; do
    kill -0 "$step_on_nats_pid" 2>/dev/null || fixture_fail "start natsd" "it exited: $(tail -c 600 "$work/nats.log")"
    ((waited < 300)) || fixture_fail "start natsd" "it provisioned no ENVOY_NOTIFICATIONS within 60 s: $(tail -c 600 "$work/nats.log")"
    sleep 0.2
    waited=$((waited + 1))
  done
  line="$(grep -m 1 -E 'Listening for client connections on [^ ]+:[0-9]+$' "$work/nats.log")" ||
    fixture_fail "start natsd" "it logged no client address: $(tail -c 600 "$work/nats.log")"
  step_on_nats_url="nats://${line##* }"
}

stop_step_on_boot() {
  local pid="$1" waited=0
  kill "$pid" 2>/dev/null || true
  while kill -0 "$pid" 2>/dev/null && ((waited < 50)); do
    sleep 0.2
    waited=$((waited + 1))
  done
  kill -KILL "$pid" 2>/dev/null || true
  wait "$pid" 2>/dev/null || true
}

boot_step_on_database() {
  local log="$work/step-on-boot.log" server_bin="$dispatch_dir/../envoy/dispatch-e2e" started waited=0 setting
  [[ -x "$server_bin" ]] || fixture_fail "find the stack's server build" "${server_bin} is no executable run-server.sh built"
  local -a settings=(
    "DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE=${dispatch_dir}/e2e/fake-broker-account-token"
    "DISPATCH_AGENT_SECRETS_URL=http://127.0.0.1:${FAKE_BROKER_PORT}"
    DISPATCH_DEV_SIGNIN=1
    DISPATCH_AGENT_TOKEN=e2e-token
    DISPATCH_APP_CLIENT_ID=Iv1.e2efake
    "DISPATCH_GITHUB_API_BASE=http://127.0.0.1:${FAKE_GITHUB_PORT}"
    DISPATCH_IDENTITY=cookie
    DISPATCH_INSECURE_COOKIE=1
    DISPATCH_LISTEN_HOST=127.0.0.1
    DISPATCH_NATIVE_REMOVAL_STEP=off
    DISPATCH_NATS_DISABLED=1
    'DISPATCH_PORT={port}'
    'DISPATCH_SERVER_URL=http://127.0.0.1:{port}'
    DISPATCH_SPEC_ROOTS=STE-1
    DISPATCH_TEST_EMBEDDER_OFF=1
    DISPATCH_TEST_HOOKS=1
    DISPATCH_TEST_LISTENER_TAKEOVER_WINDOW=500ms
    DISPATCH_TEST_MARK_WAIT=250ms
    DISPATCH_TEST_ROSTER_UNCACHED=1
    DISPATCH_TEST_SETTLE_DELAY=250ms
    DISPATCH_TEST_UNRECORDED_MARK_TTL=4s
    "DISPATCH_WEB_DIST=${dispatch_dir}/web/dist"
    "ENVOY_URL=${fake_envoy}"
    "ENVOY_ACCOUNT_TOKEN_FILE=${dispatch_dir}/e2e/fake-listener-account-token"
    HOME=/nonexistent
    XDG_CACHE_HOME=/nonexistent
    XDG_CONFIG_HOME=/nonexistent
    XDG_DATA_HOME=/nonexistent
  )
  local -a held=(--fd-env DISPATCH_LISTEN_FD --pass PATH --pass DATABASE_URL --pass DISPATCH_APP_PEM_B64)
  if [[ -n "$saved_tmpdir" ]]; then
    held+=(--pass TMPDIR)
  fi
  for setting in "${settings[@]}"; do
    held+=(--env "$setting")
  done
  (
    export DATABASE_URL="$child_db_url" DISPATCH_APP_PEM_B64="$step_on_app_pem"
    exec python3 "$repo_root/scripts/e2e/lib/held-port.py" exec "${held[@]}" -- "$server_bin"
  ) >"$log" 2>&1 &
  step_on_boot_pid=$!
  started="${EPOCHREALTIME/[.,]/}"
  until grep -qF 'msg="dispatch: listening"' "$log"; do
    kill -0 "$step_on_boot_pid" 2>/dev/null ||
      fixture_fail "boot the step-on database" "the server exited before it listened: $(tail -c 600 "$log")"
    ((${EPOCHREALTIME/[.,]/} - started < step_on_boot_bound_s * 1000000)) ||
      fixture_fail "boot the step-on database" "the server did not listen within ${step_on_boot_bound_s}s: $(tail -c 600 "$log")"
    sleep 0.2
  done
  printf 'step-on: the first boot listened %d ms after it started\n' "$(((${EPOCHREALTIME/[.,]/} - started) / 1000))"
  kill "$step_on_boot_pid"
  while kill -0 "$step_on_boot_pid" 2>/dev/null && ((waited < step_on_stop_bound_s * 5)); do
    sleep 0.2
    waited=$((waited + 1))
  done
  if kill -0 "$step_on_boot_pid" 2>/dev/null; then
    fixture_fail "stop the step-on database's first boot" \
      "it still ran ${step_on_stop_bound_s}s after SIGTERM, and a kill would leave its registry row live: $(tail -c 600 "$log")"
  fi
  wait "$step_on_boot_pid" || true
  step_on_boot_pid=""
}

run_step_on() {
  require_env DATABASE_URL FAKE_GITHUB_PORT FAKE_BROKER_PORT
  require_commands go psql python3 openssl createdb dropdb
  loopback_database_url "$database_url" || fixture_fail "read DATABASE_URL" "it names no one loopback PostgreSQL"
  local row="step-on" child_rc=0 passed=0 step_on_row

  start_step_on_nats
  step_on_app_pem="$(openssl genrsa 2048 2>/dev/null)" || fixture_fail "make the GitHub App key" "openssl genrsa failed"
  make_child_db e2e_9377_on
  boot_step_on_database
  # Not psql_fixture: the turn-on record refuses the reset's delete, and the shared server runs
  # with NATS turned off, which a server beside the record refuses to start with.
  env -u PGHOSTADDR -u PGSERVICE -u PGSERVICEFILE psql "$child_db_url" -v ON_ERROR_STOP=1 -Atqc \
    "insert into native_removal_latch (build_commit, setting_seen) values ('e2e-step-on', 'on')" \
    >"$work/psql.out" 2>"$work/psql" || fixture_fail "write the turn-on record on ${child_db}" "psql: $(<"$work/psql")"

  (
    cd -- "$dispatch_dir"
    exec env \
      -u DISPATCH_E2E_REUSE_SERVERS \
      -u DISPATCH_E2E_STACKS \
      -u DISPATCH_E2E_STACK_COUNT \
      -u DISPATCH_E2E_FILE_STORE_BUCKET \
      -u DISPATCH_E2E_PROCESSES \
      -u PLAYWRIGHT_BASE_URL \
      -u DEV_OIDC_ISSUER_PORT \
      -u DISPATCH_E2E_PORT \
      -u DISPATCH_E2E_PORT_A \
      -u DISPATCH_E2E_PORT_B \
      -u FAKE_BROKER_PORT \
      -u FAKE_EMBEDDER_PORT \
      -u FAKE_ENVOY_PORT \
      -u FAKE_GITHUB_PORT \
      -u FAKE_MODEL_PORT \
      -u PLAIN_HTTP_PORT \
      -u REAL_BROKER_PORT \
      -u DISPATCH_E2E_SIGNIN_ISSUER_PORT \
      DISPATCH_NATIVE_REMOVAL_STEP=on \
      DISPATCH_E2E_NATS_URLS="$step_on_nats_url" \
      DISPATCH_INBOX_PREFIX="$step_on_inbox_prefix" \
      DATABASE_URL="$child_db_url" \
      bash e2e/acceptance/with-harness.sh bash e2e/acceptance/writer-refusals.sh step-on-row
  ) >"$work/step-on-row.out" 2>&1 &
  step_on_child_pid=$!
  wait "$step_on_child_pid" || child_rc=$?
  step_on_child_pid=""

  kill "$step_on_nats_pid" 2>/dev/null || true
  wait "$step_on_nats_pid" 2>/dev/null || true
  step_on_nats_pid=""
  drop_child_db

  for step_on_row in "${step_on_rows[@]}"; do
    if grep -qxF "PASS: step-on-row/${step_on_row}" "$work/step-on-row.out"; then
      passed=$((passed + 1))
    fi
  done
  if ((child_rc == 0 && passed == ${#step_on_rows[@]})); then
    row_pass "$row"
  else
    row_fail "$row" "exit=$child_rc" "STEP_ON_ROW_FAILED" "$(sanitize_line <"$work/step-on-row.out")"
  fi
}

no_removal_of_session() {
  psql_fixture "count ${session}'s removal events of $1" "select count(*) from events
    where issue_key = '$1' and type in ('subscription.remove_requested', 'subscription.removed')
      and payload ->> 'session_id' = '${session}'"
  [[ "$(<"$work/psql.out")" == "0" ]]
}

unsubscribe_own_refused() {
  local row="$1" version="$2" owner="$3"
  reads_owner "$owner"
  seed_interests "$(interests_of "$reads_base")"
  send DELETE "/api/${version}${reads_path}/subscribers/${session}" "$(jq -cn --argjson a "$(actor_json)" '{actor: $a}')"
  if [[ "$status" != "403" || "$(api_code)" != "OAUTH_SCOPE_REQUIRED" ]]; then
    row_fail_http "$row"
  elif unsubscribed "$session" "${reads_base}.>"; then
    row_fail "$row" "$status" "ASSERT_KEPT" "the fake Envoy recorded an unsubscribe of ${session} from ${reads_base}.>"
  elif [[ "$owner" == "issue" ]] && ! no_removal_of_session "$plain_issue"; then
    row_fail "$row" "$status" "ASSERT_NO_REMOVAL" "${plain_issue} holds $(<"$work/psql.out") removal events of ${session}"
  else
    row_pass "$row"
  fi
}

run_step_on_row() {
  require_env DATABASE_URL
  require_commands psql
  loopback_database_url "$database_url" || fixture_fail "read DATABASE_URL" "it names no one loopback PostgreSQL"
  unsubscribe_own_refused unsubscribe-own-refused-issue-v1 v1 issue
  unsubscribe_own_refused unsubscribe-own-refused-issue-v2 v2 issue
  unsubscribe_own_refused unsubscribe-own-refused-document-v1 v1 document
  unsubscribe_own_refused unsubscribe-own-refused-document-v2 v2 document
}


run_text() {
  local rc=0 row="help-issue-update-include-children"
  cli issue-update --help >"$work/out" 2>&1 || rc=$?
  if ((rc != 0)); then
    row_fail_cli "$row" "$rc"
  elif grep -qF -- "with status done, it closes them together with this issue." "$work/out"; then
    row_pass "$row"
  else
    row_fail "$row" "exit=0" "MISSING_HELP" "issue-update help must explain closing open descendants with their parent"
  fi

  local -a new_help_specs=(
    "artifact-rename|--issue --project --artifact --name"
    "accept-suggestion|--comment"
    "reject-suggestion|--comment"
    "reopen-comment|--comment"
  )
  local help_spec new_cmd want_flags_str flag missing_flags
  local -a want_flags=()
  for help_spec in "${new_help_specs[@]}"; do
    IFS='|' read -r new_cmd want_flags_str <<<"$help_spec"
    row="help-${new_cmd}"
    rc=0
    cli "$new_cmd" --help >"$work/out" 2>&1 || rc=$?
    if ((rc != 0)); then
      row_fail_cli "$row" "$rc"
      continue
    fi
    missing_flags=""
    read -ra want_flags <<<"$want_flags_str"
    for flag in "${want_flags[@]}"; do
      if ! grep -qE -- "(^|[[:space:]])${flag}([[:space:]]|\$)" "$work/out"; then
        missing_flags="${missing_flags:+${missing_flags}, }${flag}"
      fi
    done
    if [[ -n "$missing_flags" ]]; then
      row_fail "$row" "exit=0" "MISSING_FLAGS" "help missing ${missing_flags}"
    else
      row_pass "$row"
    fi
  done

  row="cli-close-include-children"
  make_unmarked_tree 1
  rc=0
  cli issue-update --issue "$tree_root" --status 'done' --include-children \
    --reason "Closing issue and child from CLI." >"$work/out" 2>&1 || rc=$?
  if ((rc != 0)); then
    row_fail_cli "$row" "$rc"
  elif check_issue_status_and_actor "$row" "$tree_root" "done" &&
       check_issue_status_and_actor "$row" "$tree_child" "done"; then
    row_pass "$row"
  fi

  local -a cascade_refusals=(
    "cli-refuse-include-and-unlink|include_children does not go with unlink_children|--status|backlog|--include-children|--unlink-children"
    "cli-refuse-cascade-no-status|status is required with include_children|--include-children"
    "cli-refuse-cascade-other-field|With include_children, give status alone|--status|backlog|--include-children|--title|Should not apply"
  )
  local cr_spec cr_row cr_want before_events after_events
  local -a cr_parts=() cr_args=()
  for cr_spec in "${cascade_refusals[@]}"; do
    IFS='|' read -ra cr_parts <<<"$cr_spec"
    cr_row="${cr_parts[0]}"
    cr_want="${cr_parts[1]}"
    cr_args=("${cr_parts[@]:2}")

    make_issue
    get "/api/v1/issues/${plain_issue}/events?limit=200"
    fixture_want_status 200 "read events of ${plain_issue} before ${cr_row}"
    before_events="$(jq -er 'length' "$work/body")" ||
      fixture_fail "count events before ${cr_row}" "$(body)"

    rc=0
    cli issue-update --issue "$plain_issue" "${cr_args[@]}" >"$work/out" 2>&1 || rc=$?

    get "/api/v1/issues/${plain_issue}/events?limit=200"
    if [[ "$status" != "200" ]]; then
      row_fail_http "$cr_row"
      continue
    fi
    after_events="$(jq -er 'length' "$work/body" 2>/dev/null || true)"

    if ((rc == 0)); then
      row_fail "$cr_row" "exit=0" "UNEXPECTED_OK" "command succeeded; want refusal (${cr_want})"
    elif ! grep -qF -- "$cr_want" "$work/out"; then
      row_fail "$cr_row" "exit=$rc" "WRONG_REFUSAL" \
        "output missing '${cr_want}': $(sanitize_line <"$work/out")"
    elif [[ "$after_events" != "$before_events" ]]; then
      row_fail "$cr_row" "exit=$rc" "EVENTS_CHANGED" \
        "${plain_issue} events=${after_events}, want ${before_events}"
    else
      row_pass "$cr_row"
    fi
  done
}


case "$section" in
  close)      run_close ;;
  close-rule) run_close_rule ;;
  project)    ;;
  spec)       run_spec ;;
  tree)       run_tree ;;
  person-scope) run_person_scope ;;
  own-post)   run_own_post ;;
  reads)      run_reads ;;
  step-on)    run_step_on ;;
  step-on-row) run_step_on_row ;;
  kept)       run_kept ;;
  text)       run_text ;;
esac

printf '%s: %d rows, %d failed\n' "$section" "$row_total" "$row_failed"
((row_failed == 0))
