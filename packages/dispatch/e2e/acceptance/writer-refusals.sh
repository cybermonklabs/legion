#!/usr/bin/env bash
# Drives Dispatch's writer-refusal requirements (dispatch://INFRA-6654, child of
# dispatch://INFRA-6650) end to end against a real Dispatch stack started by
# `e2e/acceptance/with-harness.sh`, through both the repository's own `dispatch` CLI and raw HTTP
# calls as session `ses-other` on the shared agent bearer `e2e-token`.
#
# Usage (from packages/dispatch, inside with-harness.sh):
#
#   DATABASE_URL=<isolated postgres> bash e2e/acceptance/with-harness.sh \
#     bash e2e/acceptance/writer-refusals.sh <section>
#
# Sections:
#   close       c-close: as `ses-other` on a fresh Legion-labelled tree whose project was marked by
#               role-holder publication (architect `ses-architect`):
#                 v1-patch-close                        PATCH /api/v1/issues/{key} close with reason
#                 v1-patch-reopen                       PATCH /api/v1/issues/{key} reopen
#                 v2-patch-close                        PATCH /api/v2/issues/{key} close with reason
#                 v2-patch-reopen                       PATCH /api/v2/issues/{key} reopen
#                 v1-status-change-include-children     POST /api/v1/issues/{key}/status-change include_children
#                 v1-status-change-include-children-dry-run  same as a dry run
#                 v1-status-change-include-parent       POST /api/v1/issues/{key}/status-change include_parent
#                 cli-issue-update-include-children     dispatch issue-update --status done --include-children
#                 close-rule                            spawns a separate DISPATCH_PARENT_STATUS_RULE=on
#                                                       stack on a fresh database and runs `close-rule`
#   close-rule  c-close's parent-status-rule child section (run on a DISPATCH_PARENT_STATUS_RULE=on
#               stack):
#                 parent-status-conflict                closing a parent with an open child without
#                                                       include_children answers 409 PARENT_STATUS_CONFLICT
#   spec        c-spec: for the child's `spec.md` and `verification.md`, each in its own fixture
#               built before the tree is marked, on /api/v1 and /api/v2:
#                 v1-{spec,verification}-upload                dispatch artifact --force with doc-read token
#                 v1-{spec,verification}-edit                  dispatch doc-edit (POST /api/v1/artifacts/{id}/edits)
#                 v1-{spec,verification}-edit-by-slug          POST /api/v1/issues/{key}/artifacts/{slug}/edits
#                 v1-{spec,verification}-named-version         POST /api/v1/artifacts/{id}/versions
#                 v1-{spec,verification}-named-version-by-slug POST /api/v1/issues/{key}/artifacts/{slug}/versions
#                 v1-{spec,verification}-edit-ask              dispatch edit-ask on ses-other's own block ask
#                 v1-{spec,verification}-resolve-ask           dispatch resolve-ask --kind resolved
#                 v1-{spec,verification}-retract-ask           dispatch resolve-ask --kind retracted
#                 v1-{spec,verification}-accept-suggestion     POST /api/v1/comments/{id}/accept
#                 v1-{spec,verification}-reject-suggestion     POST /api/v1/comments/{id}/reject
#                 v2-{spec,verification}-upload                POST /api/v2/issues/{key}/artifacts
#                 v2-{spec,verification}-edit                  POST /api/v2/artifacts/{id}/edits
#                 v2-{spec,verification}-named-version         POST /api/v2/artifacts/{id}/versions
#                 v2-{spec,verification}-edit-ask              PATCH /api/v2/asks/{id}
#                 v2-{spec,verification}-resolve-ask           PUT /api/v2/asks/{id}/state (resolved)
#                 v2-{spec,verification}-retract-ask           PUT /api/v2/asks/{id}/state (retracted)
#                 v2-{spec,verification}-accept-suggestion     PUT /api/v2/comments/{id}/state (accepted)
#                 v2-{spec,verification}-reject-suggestion     PUT /api/v2/comments/{id}/state (rejected)
#                 spec-inventory                               verifies every route at 51af16d8 naming
#                                                              DOCUMENT_WRITER_NOT_ARCHITECT or
#                                                              specWriterNotArchitectRefusal (plus suggestion
#                                                              accept/reject/state) is driven or excluded, and
#                                                              every spec-driven route passed in this run
#   tree        c-tree: six rows on a fresh labelled tree as `ses-other`:
#                 create-under-root                     POST /api/v1/issues and POST /api/v2/issues under root
#                 move-unlabelled-under-root            PATCH /api/v1/issues/{u} parent -> root
#                 move-child-under-sibling              PATCH /api/v1/issues/{c1} parent -> c2
#                 move-child-to-root                    PATCH /api/v1/issues/{c} parent -> null
#                 remove-legion-label                   PATCH /api/v1/issues/{root} labels -> []
#                 close-root-unlink-children            POST /api/v1/issues/{root}/status-change unlink_children
#   person-scope
#               c-person-scope: each row from its own starting state on a fresh unmarked tree; the
#               shared bearer naming `ses-other` (each read-back records ses-other), and each
#               command in AskGate's literal form (`dispatch <subcommand> <literal words>`):
#                 rename-v1                             PATCH /api/v1/artifacts/{id}
#                 rename-v2                             PATCH /api/v2/artifacts/{id}
#                 rename-cli                            dispatch artifact-rename
#                 accept-v1                             POST /api/v1/comments/{id}/accept
#                 reject-v1                             POST /api/v1/comments/{id}/reject
#                 accept-v2                             PUT /api/v2/comments/{id}/state (accepted)
#                 reject-v2                             PUT /api/v2/comments/{id}/state (rejected)
#                 accept-cli                            dispatch accept-suggestion
#                 reject-cli                            dispatch reject-suggestion
#                 reopen-v1                             POST /api/v1/comments/{id}/reopen of a
#                                                       resolved thread root
#                 reopen-v2                             PUT /api/v2/comments/{id}/state (open)
#                 reopen-cli                            dispatch reopen-comment
#               then alice's personal token holding the person scope, naming no actor (each
#               read-back records alice):
#                 person-token-whoami                   GET /api/v1/whoami answers scopes ["person"]
#                 person-token-{rename,accept,reject,reopen}-{v1,v2}   the raw rows above
#   own-post    c-own-post: under each of three credentials - the shared bearer naming `ses-other`
#               (token); alice's personal tokens, one minted with no scope (personal) and one with
#               the person scope (personal-person); and a broker token of `ses-own-broker` from
#               broker-session.ts (broker) - the session posts with `dispatch comment` or
#               `dispatch message` on a fresh issue and corrects its own post with the command;
#               each exits 0 and the read-back shows the post under its stored author:
#                 {personal,personal-person,broker}-whoami   GET /api/v1/whoami: scopes, owner, session
#                 <credential>-edit-comment             dispatch edit-comment
#                 <credential>-delete-comment           dispatch delete-comment
#                 <credential>-edit-message             dispatch edit-message
#                 <credential>-delete-message           dispatch delete-message
#               then `ses-intruder` on the shared bearer corrects `ses-other`'s post: 403 NOT_AUTHOR
#               whose message names both sessions, and the post reads unchanged:
#                 not-author-{edit,delete}-{comment,message}-v1   PATCH/DELETE /api/v1/{comments,messages}/{id}
#                 not-author-{edit,delete}-{comment,message}-v2   PATCH/DELETE /api/v2/{comments,messages}/{id}
#                 not-author-{edit,delete}-{comment,message}-cli  dispatch {edit,delete}-{comment,message}
#   reads       c-reads: the shared bearer reads what alice's cookie reads, the whole JSON compared:
#                 users-v1, users-v2                    GET /api/v1/users, GET /api/v2/users
#                 known-sessions-v1, known-sessions-v2  GET /api/v1/agents/known, GET /api/v2/known-sessions
#                 issue-subscribers-{v1,v2}             GET /api/{v1,v2}/issues/{key}/subscribers
#                 document-subscribers-{v1,v2}          GET /api/{v1,v2}/artifacts/{id}/subscribers of a
#                                                       project document
#               each subscriber list seeded through the fake Envoy's PUT /__fixture/interests; then
#               `ses-other`, named as actor, removes subscriptions:
#                 unsubscribe-own-{issue,document}-{v1,v2}   its own: 204, and the fake Envoy records
#                                                       the unsubscribe call
#                 unsubscribe-other-issue-{v1,v2}       ses-watcher's: 403 OAUTH_SCOPE_REQUIRED
#                                                       naming the person scope, nothing removed
#                 private-project                       a second project made private (its
#                                                       projects.visibility, which no route writes):
#                                                       alice reads its issue's and document's
#                                                       subscriber lists (200), the shared bearer
#                                                       gets 404 ISSUE_NOT_FOUND/ARTIFACT_NOT_FOUND
#
# Output:
#   PASS: <section>/<row>
#   FAIL: <section>/<row>: <status> <code> <message>
#   <section>: <n> rows, <f> failed
#
# A failed row does not stop the section; exit is 1 when any row failed, 0 when every row passed,
# 2 on bad usage, and 3 on a fixture/setup failure.

# shellcheck disable=SC2016 # single-quoted jq filters name jq variables, not shell ones
set -euo pipefail
set +x

usage() {
  cat >&2 <<'USAGE'
usage: writer-refusals.sh <section>

sections:
  close         close/reopen/status-change rows plus the parent-status-rule child run
  close-rule    parent-status-rule refusal check (DISPATCH_PARENT_STATUS_RULE=on)
  spec          spec.md and verification.md writes on /api/v1 and /api/v2 plus spec-inventory
  tree          create, reparent, label removal and unlink_children on a labelled tree
  person-scope  rename, suggestion accept/reject and reopen by the shared token and its
                commands, then by a person's own token
  own-post      own edits and deletes of comments and issue messages under three credentials,
                and NOT_AUTHOR naming both writers
  reads         people, known sessions and subscriber lists, self-unsubscribe, a private project
USAGE
}

if [[ $# -ne 1 ]]; then
  usage
  exit 2
fi

readonly section="$1"
case "$section" in
  close | close-rule | spec | tree | person-scope | own-post | reads) ;;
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
# Not readonly: cli_as rebinds both for one command run as another session on another bearer.
token="e2e-token"
session="ses-other"
readonly architect_session="ses-architect"
readonly dev_login="alice"
readonly settle_wait=60
# The stack's database, the one with-harness.sh hands the server. The sections that use it (close
# and reads) require DATABASE_URL themselves.
readonly database_url="${DATABASE_URL:-}"

script_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
readonly script_dir
readonly dispatch_dir="$script_dir/../.."
repo_root="$(cd -- "$script_dir/../../../.." && pwd)"
readonly repo_root
readonly cli_entry="$script_dir/../../../envoy-client/bin/dispatch.ts"
readonly head_tree="${WRITER_REFUSALS_HEAD_TREE:-$repo_root}"

work_dir
cli_env
printf 'Authorization: Bearer %s\n' "$token" >"$work/auth"

# Used by close-rule's child database teardown when set.
child_db=""
child_db_maint_url=""

cleanup() {
  if [[ -n "$child_db" && -n "$child_db_maint_url" ]]; then
    env -u PGHOSTADDR -u PGSERVICE -u PGSERVICEFILE \
      dropdb --if-exists --maintenance-db="$child_db_maint_url" "${child_db}_broker" >/dev/null 2>&1 || true
    env -u PGHOSTADDR -u PGSERVICE -u PGSERVICEFILE \
      dropdb --if-exists --maintenance-db="$child_db_maint_url" "$child_db" >/dev/null 2>&1 || true
  fi
  rm -rf -- "$work"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

# --- accounting ----------------------------------------------------------------------------------

row_total=0
row_failed=0
declare -A row_status=()

sanitize_line() {
  tr '\r\n\t' '   ' | sed 's/  */ /g; s/^ //; s/ $//' | head -c 260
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
  # Extract an uppercase Dispatch error code if the CLI printed one (e.g. DOCUMENT_WRITER_NOT_ARCHITECT).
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

# --- HTTP & CLI helpers --------------------------------------------------------------------------

# request AS METHOD PATH [JSON]: sends METHOD PATH to Dispatch as AS: `agent` (the shared bearer),
# `person` (alice's cookie + Origin), `bearer:<name>` (the personal token mint_personal_token
# minted as <name>), or `broker` (the broker token in $work/broker.token, with a DPoP proof
# broker-session.ts signs for this one request). Writes the body to $work/body, the answer's
# headers to $work/headers (none for `broker`) and the HTTP status to $status.
request() {
  local as="$1" method="$2" path="$3"
  local -a auth data=()
  : >"$work/headers"
  case "$as" in
    person) auth=(-b "$work/jar" -H "Origin: $origin") ;;
    bearer:*) auth=(-H "@$work/auth.${as#bearer:}") ;;
    broker)
      status="$(bun "$script_dir/broker-session.ts" send "$work/broker.key" "$work/broker.token" \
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

# actor_json [SESSION]: JSON object for a session actor (defaults to $session = ses-other).
actor_json() {
  jq -cn --arg id "${1:-$session}" '{kind: "session", id: $id}'
}

# wait_until_fixture WHAT CONDITION ARGS...: polls CONDITION until it succeeds or times out.
wait_until_fixture() {
  local what="$1" deadline=$((SECONDS + settle_wait))
  shift
  until "$@"; do
    ((SECONDS < deadline)) || fixture_fail "$what" "timed out after ${settle_wait}s: $(body)"
    sleep 0.25
  done
}

# send_as_writer AS METHOD PATH JSON: request AS METHOD PATH with JSON as its body. The shared
# bearer names its writer in the body, so for AS `agent` the body also names ses-other as actor. A
# credential that names no actor sends JSON as it is, and no body at all where JSON is {}.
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

# mint_personal_token NAME SCOPES: alice's cookie mints a personal agent token holding the scopes
# the JSON array SCOPES names (POST /api/v1/me/agent-tokens). Its Authorization header goes to
# $work/auth.NAME, for `request bearer:NAME`, and the token alone to $work/token.NAME, for the CLI.
# Neither the token nor the answer that carries it is printed, and the answer is cleared.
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

# check_whoami ROW SCOPES SESSION: the last answer, a GET /api/v1/whoami, takes the credential for
# an agent of alice's holding exactly the scopes the JSON array SCOPES names and proving SESSION
# ("" for none). Returns 0 on match, 1 after recording row_fail.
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

# cli_as SESSION BEARER ARGS...: lib.sh's `cli` as session SESSION on the bearer BEARER.
cli_as() {
  local session="$1" token="$2"
  shift 2
  cli "$@"
}

# cli_broker ARGS...: the real `dispatch` CLI as $broker_session on its broker token, in an
# environment holding only what this driver names, as lib.sh's `cli` runs it: the token and its key
# in the two files the command reads in place of a bearer (DISPATCH_BROKER_TOKEN_FILE and
# DISPATCH_BROKER_DPOP_KEY_FILE), and no DISPATCH_TOKEN, which the command refuses beside them.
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

# cli_literal LINE: runs LINE, one `dispatch <subcommand> <literal words…>` call in AskGate's
# literal form (packages/pi-envoy/README.md, "The form the gate reads"), through `cli`: every word
# is bare (letters, digits and ._/+@%:,=-) or single-quoted, and the CLI is handed the words bash
# reads from LINE. A LINE outside that form is a fixture failure. The output goes to $work/out, and
# the status is the CLI's.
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

# --- per-run sign-in and project setup -----------------------------------------------------------

# Sign in alice via the harness's dev sign-in route.
curl -sS -o /dev/null -c "$work/jar" "${base}/auth/_dev/signin?login=$(q "$dev_login")" \
  2>"$work/curl" || fixture_fail "sign in $dev_login" "$(<"$work/curl")"
[[ -s "$work/jar" ]] || fixture_fail "sign in $dev_login" "dev sign-in set no cookie"

# Create a fresh project key made from the time (valid ^[A-Z][A-Z0-9]{1,9}$).
project="$(printf 'WR%06d%02d' "$(( $(date +%s) % 1000000 ))" "$(( $$ % 100 ))")"
readonly project

person_send POST "/api/v1/projects" "$(jq -cn --arg k "$project" --arg n "Writer refusals $project" --arg d "$dev_login" \
  '{key: $k, name: $n, default_assignee: $d}')"
fixture_want_status 201 "create project $project"

# --- reusable tree & document fixtures -----------------------------------------------------------

tree_seq=0
tree_root=""
tree_child=""
tree_child2=""
tree_child_spec_id=""

# make_unmarked_tree [NUM_CHILDREN]: creates a fresh root (no legion label yet) and NUM_CHILDREN
# (default 1) children under it in $project, as alice. Sets tree_root, tree_child, tree_child2,
# and tree_child_spec_id. Build documents, block asks and suggestions BEFORE calling mark_tree.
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

# mark_tree ROOT_KEY: adds label `legion` to ROOT_KEY and publishes ses-architect as its architect
# via PUT /api/v1/issues/{key}/role-holders as legion-daemon:<project>. At the base commit this
# publication marks the project so base refusals are live.
mark_tree() {
  local root_key="$1"
  person_send PATCH "/api/v1/issues/${root_key}" '{"labels":["legion"]}'
  fixture_want_status 200 "add legion label to ${root_key}"

  send PUT "/api/v1/issues/${root_key}/role-holders" "$(jq -cn \
    --arg d "legion-daemon:${project}" --arg arch "$architect_session" \
    '{actor: {kind: "session", id: $d}, holders: [{role: "architect", session: $arch}]}')"
  fixture_want_status 200 "publish role holders on ${root_key}"
}

# make_tree [NUM_CHILDREN]: creates a fresh labelled, role-holder-published tree.
make_tree() {
  make_unmarked_tree "${1:-1}"
  mark_tree "$tree_root"
}

plain_issue=""

# make_issue [PROJECT]: a fresh issue of PROJECT (default $project), in no tree and with no label,
# as alice. Sets plain_issue.
make_issue() {
  local in="${1:-$project}"
  tree_seq=$((tree_seq + 1))
  person_send POST "/api/v1/issues" "$(jq -cn --arg p "$in" --arg t "WR issue ${tree_seq}" \
    '{project: $p, title: $t, force: true}')"
  fixture_want_status 201 "create issue ${tree_seq} in ${in}"
  plain_issue="$(jq -er '.key' "$work/body")" || fixture_fail "read issue key" "$(body)"
}

# --- read-back assertion helpers -----------------------------------------------------------------

# check_event_actor ROW ISSUE TYPE SUBJECT WANT_ACTOR: the newest TYPE event of ISSUE about SUBJECT
# (its payload's id, the id of the artifact its payload carries, or the session its payload names)
# records WANT_ACTOR (kind/id).
# Returns 0 on match, 1 after recording row_fail on mismatch.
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

# check_issue_status_and_actor ROW ISSUE WANT_STATUS [WANT_ACTOR]: verifies GET /api/v1/issues/ISSUE
# shows WANT_STATUS and the latest issue.updated event records WANT_ACTOR (default $session).
# Returns 0 on match, 1 after recording row_fail on mismatch.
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

  get "/api/v1/issues/${issue}/events?order=desc&limit=20"
  if [[ "$status" != "200" ]]; then
    row_fail_http "$row"
    return 1
  fi
  local got_actor
  got_actor="$(jq -r '[.[] | select(.type == "issue.updated")][0] | "\(.actor.kind // "")/\(.actor.id // "")"' "$work/body")"
  if [[ "$got_actor" != "session/${want_actor}" ]]; then
    row_fail "$row" "$status" "ASSERT_ACTOR" "${issue} latest issue.updated actor=${got_actor}, want session/${want_actor}"
    return 1
  fi
  return 0
}

# check_issue_fields ROW ISSUE WANT_PARENT WANT_LABELS_JSON WANT_STATUS [EVENT_TYPE]: verifies
# parent (empty string means null), labels (compact sorted JSON), status, and latest event actor.
check_issue_fields() {
  local row="$1" issue="$2" want_parent="$3" want_labels="$4" want_status="$5" event_type="${6:-issue.updated}"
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

  get "/api/v1/issues/${issue}/events?order=desc&limit=20"
  if [[ "$status" != "200" ]]; then
    row_fail_http "$row"
    return 1
  fi
  local got_actor
  got_actor="$(jq -r --arg t "$event_type" '[.[] | select(.type == $t)][0] | "\(.actor.kind // "")/\(.actor.id // "")"' "$work/body")"
  if [[ "$got_actor" != "session/${session}" ]]; then
    row_fail "$row" "$status" "ASSERT_ACTOR" "${issue} latest ${event_type} actor=${got_actor}, want session/${session}"
    return 1
  fi
  return 0
}

# --- section: close-rule -------------------------------------------------------------------------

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

# --- section: close ------------------------------------------------------------------------------

run_close() {
  require_env DATABASE_URL
  require_commands createdb dropdb

  # 1. PATCH /api/v1/issues/{key} close of a child as done with a reason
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

  # 2. PATCH /api/v1/issues/{key} reopen of a closed child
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

  # 3. PATCH /api/v2/issues/{key} close of a child as done with a reason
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

  # 4. PATCH /api/v2/issues/{key} reopen of a closed child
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

  # 5. POST /api/v1/issues/{key}/status-change with include_children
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

  # 6. POST /api/v1/issues/{key}/status-change with include_children as a dry run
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

  # 7. POST /api/v1/issues/{key}/status-change with include_parent (reopening done parent + child)
  row="v1-status-change-include-parent"
  make_tree 1
  person_send POST "/api/v1/issues/${tree_root}/status-change" '{"status":"done","include_children":true}'
  fixture_want_status 200 "alice closes ${tree_root} and ${tree_child} for include_parent"
  send POST "/api/v1/issues/${tree_child}/status-change" "$(jq -cn --argjson a "$(actor_json)" \
    '{status: "in_progress", include_parent: true, actor: $a}')"
  if [[ "$status" != "200" ]]; then
    row_fail_http "$row"
  elif check_issue_status_and_actor "$row" "$tree_root" "in_progress" &&
       check_issue_status_and_actor "$row" "$tree_child" "in_progress"; then
    row_pass "$row"
  fi

  # 8. dispatch issue-update --status done --include-children on a root with an open child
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

  # 9. close-rule on a separate stack with DISPATCH_PARENT_STATUS_RULE=on and a new database
  row="close-rule"
  local db_no_query="${database_url%%\?*}"
  local db_query=""
  if [[ "$database_url" == *\?* ]]; then
    db_query="?${database_url#*\?}"
  fi
  local db_prefix="${db_no_query%/*}"
  child_db="e2e_6654_cr_$(date +%s)_$$"
  child_db_maint_url="$database_url"
  local child_db_url="${db_prefix}/${child_db}${db_query}"

  env -u PGHOSTADDR -u PGSERVICE -u PGSERVICEFILE \
    createdb --maintenance-db="$database_url" "$child_db" 2>"$work/createdb" ||
    fixture_fail "createdb ${child_db}" "$(<"$work/createdb")"

  local child_rc=0
  (
    cd -- "$dispatch_dir"
    env \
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
      -u PLAIN_HTTP_PORT \
      -u REAL_BROKER_PORT \
      -u DISPATCH_E2E_SIGNIN_ISSUER_PORT \
      DISPATCH_PARENT_STATUS_RULE=on \
      DATABASE_URL="$child_db_url" \
      bash e2e/acceptance/with-harness.sh bash e2e/acceptance/writer-refusals.sh close-rule
  ) >"$work/close-rule.out" 2>&1 || child_rc=$?

  env -u PGHOSTADDR -u PGSERVICE -u PGSERVICEFILE \
    dropdb --if-exists --maintenance-db="$database_url" "${child_db}_broker" 2>"$work/dropdb" ||
    fixture_fail "dropdb ${child_db}_broker" "$(<"$work/dropdb")"
  env -u PGHOSTADDR -u PGSERVICE -u PGSERVICEFILE \
    dropdb --if-exists --maintenance-db="$database_url" "$child_db" 2>"$work/dropdb" ||
    fixture_fail "dropdb ${child_db}" "$(<"$work/dropdb")"
  child_db=""
  child_db_maint_url=""

  if ((child_rc == 0)) && grep -qxF "PASS: close-rule/parent-status-conflict" "$work/close-rule.out"; then
    row_pass "$row"
  else
    row_fail "$row" "exit=$child_rc" "CLOSE_RULE_FAILED" "$(sanitize_line <"$work/close-rule.out")"
  fi
}

# --- section: spec -------------------------------------------------------------------------------

spec_doc_name=""
spec_doc_id=""
spec_doc_slug=""
spec_version_before=0
spec_ask_id=""
spec_comment_id=""
spec_doc_token=""

# ask_block_settled ISSUE BLOCK_ID: succeeds when ISSUE has an ask row for BLOCK_ID authored by $session.
ask_block_settled() {
  local issue="$1" block_id="$2"
  get "/api/v1/issues/${issue}/asks"
  [[ "$status" == "200" ]] || return 1
  spec_ask_id="$(jq -er --arg b "$block_id" --arg s "$session" \
    'map(select(.block_id == $b and .author.kind == "session" and .author.id == $s)) | .[0].id' \
    "$work/body" 2>/dev/null)" || return 1
  [[ -n "$spec_ask_id" ]]
}

# make_spec_fixture DOC_KEY [WITH_ASK] [WITH_SUGGESTION] [MARK]: builds an unmarked tree, prepares
# spec.md or verification.md, optionally inserts a block ask authored by ses-other (waiting for
# settlement) or creates a suggestion comment, reads version_before, and then marks the tree unless
# MARK is 0.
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

  get "/api/v1/artifacts/${spec_doc_id}"
  fixture_want_status 200 "read version count before mark for ${spec_doc_id}"
  spec_version_before="$(jq -er '(.versions // []) | (if length == 0 then 0 else .[-1].number end)' "$work/body")" ||
    fixture_fail "read version_before" "$(body)"

  if ((mark == 1)); then
    mark_tree "$tree_root"
  fi
}

# read_spec_token ISSUE DOC_NAME: runs `dispatch doc-read` as ses-other and reads Document token.
read_spec_token() {
  local issue="$1" doc_name="$2"
  cli doc-read --issue "$issue" --artifact "$doc_name" >"$work/out" 2>&1 ||
    fixture_fail "doc-read ${issue} ${doc_name}" "$(<"$work/out")"
  spec_doc_token="$(sed -n 's/^Document token: //p' "$work/out" | tail -n 1)"
  [[ -n "$spec_doc_token" ]] || fixture_fail "parse Document token for ${issue} ${doc_name}" "$(<"$work/out")"
}

# check_doc_version_and_text ROW DOC_ID WANT_SUBSTRING [WANT_NAMED_SUMMARY] [WANT_AUTHOR]: checks
# text contains WANT_SUBSTRING, latest version > spec_version_before, and latest version authors
# contains WANT_AUTHOR (kind/id, default session/ses-other).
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

# check_ask_reworded ROW ISSUE DOC_ID ASK_ID WANT_QUESTION: checks ask text/state, document text,
# and ask.edited event actor without requiring a new document version.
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

# check_ask_closed ROW DOC_ID ASK_ID WANT_KIND: checks ask state=resolved, resolution.kind,
# resolution.actor=ses-other, and document block state="resolved".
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

# check_suggestion_decided ROW DOC_ID COMMENT_ID WANT_ACCEPTED [WANT_ACTOR]: verifies comment state
# and writer WANT_ACTOR (kind/id, default session/ses-other), and for accepted suggestions also
# verifies the replacement text and a new document version by that writer.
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

  # --- /api/v1 rows ---

  # 1. v1 upload via CLI with --force and token from dispatch doc-read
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

  # 2. v1 edit via CLI dispatch doc-edit (POST /api/v1/artifacts/{id}/edits)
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

  # 3. v1 edit by slug (POST /api/v1/issues/{key}/artifacts/{slug}/edits)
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

  # 4. v1 named version by id (POST /api/v1/artifacts/{id}/versions)
  row="v1-${doc_key}-named-version"
  make_spec_fixture "$doc_key" 0 0
  send POST "/api/v1/artifacts/${spec_doc_id}/versions" "$(jq -cn --argjson a "$(actor_json)" \
    '{summary: "Named v1 version by ses-other", actor: $a}')"
  if [[ "$status" != "201" ]]; then
    row_fail_http "$row"
  elif check_doc_version_and_text "$row" "$spec_doc_id" "" "Named v1 version by ses-other"; then
    row_pass "$row"
  fi

  # 5. v1 named version by slug (POST /api/v1/issues/{key}/artifacts/{slug}/versions)
  row="v1-${doc_key}-named-version-by-slug"
  make_spec_fixture "$doc_key" 0 0
  send POST "/api/v1/issues/${tree_child}/artifacts/${spec_doc_slug}/versions" "$(jq -cn --argjson a "$(actor_json)" \
    '{summary: "Named v1 slug version by ses-other", actor: $a}')"
  if [[ "$status" != "201" ]]; then
    row_fail_http "$row"
  elif check_doc_version_and_text "$row" "$spec_doc_id" "" "Named v1 slug version by ses-other"; then
    row_pass "$row"
  fi

  # 6. v1 edit-ask via CLI on ses-other's own block ask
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

  # 7. v1 resolve-ask (kind resolved) via CLI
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

  # 8. v1 resolve-ask (kind retracted) via CLI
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

  # 9. v1 accept suggestion
  row="v1-${doc_key}-accept-suggestion"
  make_spec_fixture "$doc_key" 0 1
  send POST "/api/v1/comments/${spec_comment_id}/accept" "$(jq -cn --argjson a "$(actor_json)" '{actor: $a}')"
  if [[ "$status" != "200" ]]; then
    row_fail_http "$row"
  elif check_suggestion_decided "$row" "$spec_doc_id" "$spec_comment_id" "true"; then
    row_pass "$row"
  fi

  # 10. v1 reject suggestion
  row="v1-${doc_key}-reject-suggestion"
  make_spec_fixture "$doc_key" 0 1
  send POST "/api/v1/comments/${spec_comment_id}/reject" "$(jq -cn --argjson a "$(actor_json)" '{actor: $a}')"
  if [[ "$status" != "200" ]]; then
    row_fail_http "$row"
  elif check_suggestion_decided "$row" "$spec_doc_id" "$spec_comment_id" "false"; then
    row_pass "$row"
  fi

  # --- /api/v2 rows (raw calls) ---

  # 11. v2 upload with precondition token from dispatch doc-read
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

  # 12. v2 edit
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

  # 13. v2 named version
  row="v2-${doc_key}-named-version"
  make_spec_fixture "$doc_key" 0 0
  send POST "/api/v2/artifacts/${spec_doc_id}/versions" "$(jq -cn --argjson a "$(actor_json)" \
    '{summary: "Named v2 version by ses-other", actor: $a}')"
  if [[ "$status" != "201" ]]; then
    row_fail_http "$row"
  elif check_doc_version_and_text "$row" "$spec_doc_id" "" "Named v2 version by ses-other"; then
    row_pass "$row"
  fi

  # 14. v2 edit-ask on ses-other's own block ask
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

  # 15. v2 resolve-ask (state resolved)
  row="v2-${doc_key}-resolve-ask"
  make_spec_fixture "$doc_key" 1 0
  send PUT "/api/v2/asks/${spec_ask_id}/state" "$(jq -cn --argjson a "$(actor_json)" \
    '{state: "resolved", reason: "Resolved in v2 test.", actor: $a}')"
  if [[ "$status" != "200" ]]; then
    row_fail_http "$row"
  elif check_ask_closed "$row" "$spec_doc_id" "$spec_ask_id" "resolved"; then
    row_pass "$row"
  fi

  # 16. v2 retract-ask (state retracted)
  row="v2-${doc_key}-retract-ask"
  make_spec_fixture "$doc_key" 1 0
  send PUT "/api/v2/asks/${spec_ask_id}/state" "$(jq -cn --argjson a "$(actor_json)" \
    '{state: "retracted", reason: "Retracted in v2 test.", actor: $a}')"
  if [[ "$status" != "200" ]]; then
    row_fail_http "$row"
  elif check_ask_closed "$row" "$spec_doc_id" "$spec_ask_id" "retracted"; then
    row_pass "$row"
  fi

  # 17. v2 accept suggestion
  row="v2-${doc_key}-accept-suggestion"
  make_spec_fixture "$doc_key" 0 1
  send PUT "/api/v2/comments/${spec_comment_id}/state" "$(jq -cn --argjson a "$(actor_json)" \
    '{state: "accepted", actor: $a}')"
  if [[ "$status" != "200" ]]; then
    row_fail_http "$row"
  elif check_suggestion_decided "$row" "$spec_doc_id" "$spec_comment_id" "true"; then
    row_pass "$row"
  fi

  # 18. v2 reject suggestion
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

  # Routes excluded because their 51af16d8 descriptions only mention the refusal to explain that
  # role-holder publication marks the project; they write no document.
  local -A excluded_routes=(
    ['route_api_v1_issues_{key}_role-holders+put.go']="writes no document"
    ['route_api_v2_issues_{key}_role-holder-set+put.go']="writes no document"
  )

  # Routes driven by the `close` and `tree` sections of this driver.
  local -A other_section_routes=(
    ['route_api_v1_issues+post.go']="tree/create-under-root"
    ['route_api_v2_issues+post.go']="tree/create-under-root"
    ['route_api_v1_issues_{key}+patch.go']="close,tree"
    ['route_api_v2_issues_{key}+patch.go']="close"
    ['route_api_v1_issues_{key}_status-change+post.go']="close,tree"
  )

  # Routes driven by rows of this `spec` section, mapped to space-separated row names.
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

  local -a found_lines=()
  git -C "$head_tree" grep -l -E 'DOCUMENT_WRITER_NOT_ARCHITECT|specWriterNotArchitectRefusal' 51af16d8 \
    -- 'packages/envoy/internal/dispatch/api/route_*.go' >"$work/spec-routes.txt" 2>"$work/spec-routes.err" ||
    fixture_fail "git grep base spec-writer routes in ${head_tree}" "$(<"$work/spec-routes.err")"
  mapfile -t found_lines <"$work/spec-routes.txt"
  ((${#found_lines[@]} > 0)) || fixture_fail "git grep base spec-writer routes" "matched 0 routes"

  local -a inventory=()
  local line route
  for line in "${found_lines[@]}"; do
    inventory+=("${line##*/}")
  done
  # Suggestion accept/reject/state check specWriter inside the handler rather than naming it in the route file.
  inventory+=(
    'route_api_v1_comments_{id}_accept+post.go'
    'route_api_v1_comments_{id}_reject+post.go'
    'route_api_v2_comments_{id}_state+put.go'
  )

  local -a uncovered=()
  local -a failed_routes=()
  local -A seen=()
  for route in "${inventory[@]}"; do
    [[ -z "${seen[$route]:-}" ]] || continue
    seen["$route"]=1
    if [[ -n "${excluded_routes[$route]:-}" ]]; then
      continue
    elif [[ -n "${other_section_routes[$route]:-}" ]]; then
      continue
    elif [[ -n "${spec_routes[$route]:-}" ]]; then
      local rname route_ok=1
      for rname in ${spec_routes[$route]}; do
        if [[ "${row_status[$rname]:-missing}" != "pass" ]]; then
          route_ok=0
          break
        fi
      done
      if ((route_ok == 0)); then
        failed_routes+=("$route")
      fi
    else
      uncovered+=("$route")
    fi
  done

  if ((${#uncovered[@]} > 0)); then
    row_fail "$row" "inventory" "UNCOVERED_ROUTE" "routes neither driven nor excluded: ${uncovered[*]}"
    return
  fi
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

# --- section: tree -------------------------------------------------------------------------------

run_tree() {
  # 1. create an issue under the root (v1 and v2)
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

  # 2. move an unlabelled root of the project under the root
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

  # 3. move a child under another child of the same tree
  row="move-child-under-sibling"
  make_tree 2
  send PATCH "/api/v1/issues/${tree_child}" "$(jq -cn --arg parent "$tree_child2" --argjson a "$(actor_json)" \
    '{parent: $parent, actor: $a}')"
  if [[ "$status" != "200" ]]; then
    row_fail_http "$row"
  elif check_issue_fields "$row" "$tree_child" "$tree_child2" '[]' "triage"; then
    row_pass "$row"
  fi

  # 4. move a child out to no parent
  row="move-child-to-root"
  make_tree 1
  send PATCH "/api/v1/issues/${tree_child}" "$(jq -cn --argjson a "$(actor_json)" \
    '{parent: null, actor: $a}')"
  if [[ "$status" != "200" ]]; then
    row_fail_http "$row"
  elif check_issue_fields "$row" "$tree_child" "" '[]' "triage"; then
    row_pass "$row"
  fi

  # 5. take the label `legion` off the root
  row="remove-legion-label"
  make_tree 1
  send PATCH "/api/v1/issues/${tree_root}" "$(jq -cn --argjson a "$(actor_json)" \
    '{labels: [], actor: $a}')"
  if [[ "$status" != "200" ]]; then
    row_fail_http "$row"
  elif check_issue_fields "$row" "$tree_root" "" '[]' "triage"; then
    row_pass "$row"
  fi

  # 6. close the root with unlink_children, taking its open child out from under it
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

# --- section: person-scope -----------------------------------------------------------------------

rename_doc_id=""
rename_doc_slug=""

# make_rename_fixture: a fresh unmarked tree whose child holds alice's document notes.md, whose
# title a rename corrects. Sets rename_doc_id and rename_doc_slug.
make_rename_fixture() {
  make_unmarked_tree 1
  person_send POST "/api/v1/issues/${tree_child}/artifacts" "$(jq -cn --arg c "Notes of tree ${tree_seq}." \
    '{name: "notes.md", content: $c}')"
  fixture_want_status 201 "upload notes.md on ${tree_child}"
  rename_doc_id="$(jq -er '.artifact.id' "$work/body")" || fixture_fail "read notes.md id" "$(body)"
  rename_doc_slug="$(jq -er '.artifact.slug' "$work/body")" || fixture_fail "read notes.md slug" "$(body)"
}

# make_resolved_thread_fixture: a fresh unmarked tree whose child holds one comment thread root of
# alice's, which alice resolved. Sets spec_comment_id.
make_resolved_thread_fixture() {
  make_unmarked_tree 1
  person_send POST "/api/v1/issues/${tree_child}/comments" \
    "$(jq -cn --arg b "A thread of tree ${tree_seq} to reopen." '{body: $b}')"
  fixture_want_status 201 "create a comment thread on ${tree_child}"
  spec_comment_id="$(jq -er '.id' "$work/body")" || fixture_fail "read the thread's id" "$(body)"
  person_send POST "/api/v1/comments/${spec_comment_id}/resolve" '{}'
  fixture_want_status 200 "alice resolves thread ${spec_comment_id}"
}

# check_renamed ROW WANT_NAME WANT_ACTOR: the rename fixture's document reads WANT_NAME under the
# slug it had, and its newest artifact.renamed event records WANT_ACTOR (kind/id).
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

# check_reopened ROW WANT_ACTOR: the thread fixture reads open with no resolver, and its newest
# comment.reopened event records WANT_ACTOR (kind/id).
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

# person_scope_rename ROW AS VERSION WANT_ACTOR: AS corrects a fresh document's title with PATCH
# /api/VERSION/artifacts/{id} (send_as_writer), and the read-back records WANT_ACTOR.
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

# person_scope_decide ROW AS VERSION ACCEPTED WANT_ACTOR: AS accepts (ACCEPTED true) or rejects
# (false) a fresh undecided suggestion of alice's with POST /api/v1/comments/{id}/accept or /reject,
# or with PUT /api/v2/comments/{id}/state, and the read-back records WANT_ACTOR.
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

# person_scope_decide_cli ROW VERB ACCEPTED: `dispatch VERB-suggestion --comment <id>`, in its
# literal form, accepts (VERB accept, ACCEPTED true) or rejects a fresh undecided suggestion, and the
# read-back records ses-other.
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

# person_scope_reopen ROW AS VERSION WANT_ACTOR: AS reopens a fresh resolved thread root with POST
# /api/v1/comments/{id}/reopen or PUT /api/v2/comments/{id}/state {state: open}, and the read-back
# records WANT_ACTOR.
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

  # The shared bearer naming ses-other: the raw rows and the four commands.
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

  # alice's own personal token, holding the person scope and naming no actor: each raw row again,
  # each recording alice.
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

# --- section: own-post ---------------------------------------------------------------------------

readonly broker_session="ses-own-broker"
readonly intruder_session="ses-intruder"

# The session each credential of own-post writes as.
declare -A own_session=(
  [token]="$session"
  [personal]="ses-own-personal"
  [personal-person]="ses-own-person"
  [broker]="$broker_session"
)

# own_cli CRED ARGS...: the real CLI as CRED's session on CRED's own credential: the shared bearer
# (token), one of alice's personal tokens (personal, personal-person) or the broker token (broker).
own_cli() {
  local cred="$1"
  shift
  case "$cred" in
    token) cli "$@" ;;
    broker) cli_broker "$@" ;;
    *) cli_as "${own_session[$cred]}" "$(<"$work/token.${cred}")" "$@" ;;
  esac
}

# post_path KIND ID: the /api/v1 read of the comment or issue message ID.
post_path() {
  if [[ "$1" == "comment" ]]; then
    printf '/api/v1/comments/%s' "$2"
  else
    printf '/api/v1/messages/%s' "$2"
  fi
}

# check_own_post ROW KIND ID OP CRED CORRECTED: the KIND (comment or message) ID reads edited to
# CORRECTED (OP edit) or deleted by CRED's session (OP delete), under the author Dispatch stored for
# CRED's post: its session, with alice as its owner for every credential but the shared bearer,
# which acts for no person.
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

# own_post_row CRED KIND OP: CRED's session posts a KIND (comment or message) on a fresh issue with
# `dispatch KIND`, then edits it with `dispatch edit-KIND` (OP edit) or deletes it with `dispatch
# delete-KIND` (OP delete), each on CRED's own credential (own_cli). Each command must exit 0, and
# the read-back must show the correction under the stored author (check_own_post).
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

# not_author_row KIND OP VIA: ses-other posts a KIND (comment or message) on a fresh issue on the
# shared bearer; then ses-intruder, on the same bearer, edits it (OP edit) or deletes it (OP delete)
# through VIA: PATCH or DELETE on /api/v1 or /api/v2, or the command (cli). The answer must be 403
# NOT_AUTHOR whose message names both sessions - the recorded author and the compared writer - and
# the post must read as ses-other wrote it.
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

  # The three credentials of alice's beside the shared bearer, each read back through whoami.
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

# --- section: reads ------------------------------------------------------------------------------

readonly watcher_session="ses-watcher"

reads_doc_id=""
reads_doc_slug=""
reads_path=""
reads_base=""

# psql_fixture WHAT SQL: runs SQL on the stack's database, as lib.sh's `query` runs psql: without
# PGHOSTADDR, PGSERVICE and PGSERVICEFILE, so the URL alone names the server.
psql_fixture() {
  env -u PGHOSTADDR -u PGSERVICE -u PGSERVICEFILE psql "$database_url" -v ON_ERROR_STOP=1 -Atqc "$2" \
    >"$work/psql.out" 2>"$work/psql" || fixture_fail "$1" "psql: $(<"$work/psql")"
}

# seed_interests JSON: replaces every persisted interest row the fake Envoy holds with the array
# JSON (PUT /__fixture/interests on e2e/fake-envoy.ts).
seed_interests() {
  local code
  code="$(curl -sS -X PUT -o "$work/envoy" -w '%{http_code}' -H 'Content-Type: application/json' \
    --data-binary "$1" "${fake_envoy}/__fixture/interests" 2>"$work/curl")" || code="curl_error"
  [[ "$code" == "200" ]] ||
    fixture_fail "seed the fake Envoy's interests" "HTTP ${code}: $(head -c 300 "$work/envoy") $(<"$work/curl")"
}

# interests_of BASE...: the interest rows of ses-other and ses-watcher, each following the whole
# family (BASE.>) of every BASE, with an updated_at and a last_seen of their own that no read
# changes, so two reads of one subscriber list answer alike.
interests_of() {
  jq -cn --arg o "$session" --arg w "$watcher_session" \
    '($ARGS.positional | map(. + ".>")) as $topics
     | [{session_id: $o, topics: $topics, updated_at: 1762000000000, last_seen: 1762000000000},
        {session_id: $w, topics: $topics, updated_at: 1762000001000, last_seen: 1762000001000}]' \
    --args "$@"
}

# unsubscribed SESSION TOPIC: the fake Envoy recorded a call that unsubscribes SESSION from TOPIC
# (GET /__fixture/unsubscribe-calls), its answer in $work/envoy.
unsubscribed() {
  curl -sS -o "$work/envoy" "${fake_envoy}/__fixture/unsubscribe-calls" 2>"$work/curl" ||
    fixture_fail "read the fake Envoy's unsubscribe calls" "$(<"$work/curl")"
  jq -e --arg s "$1" --arg t "$2" 'any(.[]; .session_id == $s and (.topics | index($t)))' \
    "$work/envoy" >/dev/null
}

# make_project_document PROJECT: a fresh document of PROJECT's own, linked to no issue, as alice.
# Sets reads_doc_id and reads_doc_slug.
make_project_document() {
  tree_seq=$((tree_seq + 1))
  person_send POST "/api/v1/projects/$1/artifacts" "$(jq -cn --arg n "brief-${tree_seq}.md" \
    --arg c "Brief ${tree_seq} of $1." '{name: $n, content: $c}')"
  fixture_want_status 201 "upload a document to project $1"
  reads_doc_id="$(jq -er '.artifact.id' "$work/body")" || fixture_fail "read the document's id" "$(body)"
  reads_doc_slug="$(jq -er '.artifact.slug' "$work/body")" || fixture_fail "read the document's slug" "$(body)"
}

# reads_owner OWNER [PROJECT]: a fresh owner of a subscriber list in PROJECT (default $project): an
# issue (OWNER issue) or a project document (OWNER document). Sets reads_path, the owner's path
# under /api/<version>, and reads_base, the topic family its subscribers follow
# (issueSubscriberBase and documentSubscriberBase, packages/envoy/internal/dispatch/api/subscribers.go).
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

# check_reads_alike ROW PATH FILTER: GET PATH on the shared bearer answers 200 with the JSON alice's
# cookie reads there, compared whole (jq -S) with nothing ignored, and FILTER holds of it (jq -e,
# with $l alice's login, $o ses-other and $w ses-watcher), so the two answers hold the rows a person
# reads rather than nothing.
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

# reads_known_sessions ROW PATH FILTER: ses-other writes a message on a fresh issue, so Dispatch
# holds a record of it, and check_reads_alike asks PATH about ses-other and a session nobody wrote.
reads_known_sessions() {
  make_issue
  send POST "/api/v1/issues/${plain_issue}/messages" "$(jq -cn --argjson a "$(actor_json)" \
    '{body: "A record of ses-other.", actor: $a}')"
  fixture_want_status 201 "post a message as ${session} on ${plain_issue}"
  check_reads_alike "$1" "$2?id=$(q "$session")&id=ses-never-wrote" "$3"
}

# reads_subscribers ROW VERSION OWNER FILTER: a fresh OWNER (reads_owner) that ses-other and
# ses-watcher follow, and check_reads_alike of GET /api/VERSION/<owner>/subscribers.
reads_subscribers() {
  reads_owner "$3"
  seed_interests "$(interests_of "$reads_base")"
  check_reads_alike "$1" "/api/$2${reads_path}/subscribers" "$4"
}

# unsubscribe_own ROW VERSION OWNER: ses-other, named as actor on the shared bearer, removes its own
# subscription to a fresh OWNER with DELETE /api/VERSION/<owner>/subscribers/ses-other. It must
# answer 204, the fake Envoy must record the unsubscribe of ses-other from the owner's topic, and an
# issue's newest subscription.removed event of ses-other must record ses-other.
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

# unsubscribe_other ROW VERSION: ses-other, named as actor on the shared bearer, removes ses-watcher's
# subscription to a fresh issue with DELETE /api/VERSION/issues/{key}/subscribers/ses-watcher. It
# must answer 403 OAUTH_SCOPE_REQUIRED whose challenge names the person scope, and the fake Envoy
# must record no unsubscribe of ses-watcher from the issue's topic.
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

# reads_private_project: a second project of alice's, made private, whose issue and project document
# ses-watcher follows. alice's cookie reads each subscriber list on both versions with 200, ses-watcher
# listed; the shared bearer, which lists no project, reads each as 404 ISSUE_NOT_FOUND or
# ARTIFACT_NOT_FOUND. No route makes a project private (projects.visibility has no API writer), so
# the driver writes it in the stack's database, as the api package's tests do.
reads_private_project() {
  local row="private-project" hidden="WP${project#WR}" path issue_base issue_path doc_base doc_path
  local -a paths
  local -A not_found
  [[ "$hidden" =~ ^[A-Z][A-Z0-9]{1,9}$ ]] || fixture_fail "name a second project" "${hidden} is no project key"
  person_send POST "/api/v1/projects" "$(jq -cn --arg k "$hidden" --arg n "Writer refusals private $hidden" \
    --arg d "$dev_login" '{key: $k, name: $n, default_assignee: $d}')"
  fixture_want_status 201 "create project ${hidden}"
  reads_owner issue "$hidden"
  issue_base="$reads_base"
  issue_path="$reads_path"
  reads_owner document "$hidden"
  doc_base="$reads_base"
  doc_path="$reads_path"
  seed_interests "$(interests_of "$issue_base" "$doc_base")"
  psql_fixture "make project ${hidden} private" \
    "update projects set owner = '${dev_login}', visibility = 'private' where key = '${hidden}'"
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

  # Last: from here on the deployment holds a private project.
  reads_private_project
}

# --- dispatch ------------------------------------------------------------------------------------

case "$section" in
  close)      run_close ;;
  close-rule) run_close_rule ;;
  spec)       run_spec ;;
  tree)       run_tree ;;
  person-scope) run_person_scope ;;
  own-post)   run_own_post ;;
  reads)      run_reads ;;
esac

printf '%s: %d rows, %d failed\n' "$section" "$row_total" "$row_failed"
((row_failed == 0))
