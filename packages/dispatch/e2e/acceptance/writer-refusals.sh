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
  close       close/reopen/status-change rows plus the parent-status-rule child run
  close-rule  parent-status-rule refusal check (DISPATCH_PARENT_STATUS_RULE=on)
  spec        spec.md and verification.md writes on /api/v1 and /api/v2 plus spec-inventory
  tree        create, reparent, label removal and unlink_children on a labelled tree
USAGE
}

if [[ $# -ne 1 ]]; then
  usage
  exit 2
fi

readonly section="$1"
case "$section" in
  close | close-rule | spec | tree) ;;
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
readonly token="e2e-token"
readonly session="ses-other"
readonly architect_session="ses-architect"
readonly dev_login="alice"
readonly settle_wait=60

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

# request AS METHOD PATH [JSON]: sends METHOD PATH to Dispatch as `agent` (shared bearer) or
# `person` (alice's cookie + Origin). Writes body to $work/body and HTTP status to $status.
request() {
  local as="$1" method="$2" path="$3"
  local -a auth data=()
  if [[ "$as" == "person" ]]; then
    auth=(-b "$work/jar" -H "Origin: $origin")
  else
    auth=(-H "@$work/auth")
  fi
  if [[ $# -ge 4 ]]; then
    data=(-H 'Content-Type: application/json' --data-binary "$4")
  fi
  status="$(curl -sS -X "$method" -o "$work/body" -w '%{http_code}' "${auth[@]}" "${data[@]}" \
    "${base}${path}" 2>"$work/curl")" || status="curl_error"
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

# Keep fake_envoy referenced for future sections (reads/kept) and verify reachability is wired.
: "$fake_envoy"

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

# --- read-back assertion helpers -----------------------------------------------------------------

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
  cli issue-update --issue "$tree_root" --status done --reason "Closing root with children via CLI." \
    --include-children >"$work/out" 2>&1 || rc=$?
  if ((rc != 0)); then
    row_fail_cli "$row" "$rc"
  elif check_issue_status_and_actor "$row" "$tree_root" "done" &&
       check_issue_status_and_actor "$row" "$tree_child" "done"; then
    row_pass "$row"
  fi

  # 9. close-rule on a separate stack with DISPATCH_PARENT_STATUS_RULE=on and a new database
  row="close-rule"
  local db_no_query="${DATABASE_URL%%\?*}"
  local db_query=""
  if [[ "$DATABASE_URL" == *\?* ]]; then
    db_query="?${DATABASE_URL#*\?}"
  fi
  local db_prefix="${db_no_query%/*}"
  child_db="e2e_6654_cr_$(date +%s)_$$"
  child_db_maint_url="$DATABASE_URL"
  local child_db_url="${db_prefix}/${child_db}${db_query}"

  env -u PGHOSTADDR -u PGSERVICE -u PGSERVICEFILE \
    createdb --maintenance-db="$DATABASE_URL" "$child_db" 2>"$work/createdb" ||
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
    dropdb --if-exists --maintenance-db="$DATABASE_URL" "${child_db}_broker" 2>"$work/dropdb" ||
    fixture_fail "dropdb ${child_db}_broker" "$(<"$work/dropdb")"
  env -u PGHOSTADDR -u PGSERVICE -u PGSERVICEFILE \
    dropdb --if-exists --maintenance-db="$DATABASE_URL" "$child_db" 2>"$work/dropdb" ||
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

# make_spec_fixture DOC_KEY [WITH_ASK] [WITH_SUGGESTION]: builds an unmarked tree, prepares
# spec.md or verification.md, optionally inserts a block ask authored by ses-other (waiting for
# settlement) or creates a suggestion comment, reads version_before, and then marks the tree.
make_spec_fixture() {
  local doc_key="$1" with_ask="${2:-0}" with_suggestion="${3:-0}"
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

  mark_tree "$tree_root"
}

# read_spec_token ISSUE DOC_NAME: runs `dispatch doc-read` as ses-other and reads Document token.
read_spec_token() {
  local issue="$1" doc_name="$2"
  cli doc-read --issue "$issue" --artifact "$doc_name" >"$work/out" 2>&1 ||
    fixture_fail "doc-read ${issue} ${doc_name}" "$(<"$work/out")"
  spec_doc_token="$(sed -n 's/^Document token: //p' "$work/out" | tail -n 1)"
  [[ -n "$spec_doc_token" ]] || fixture_fail "parse Document token for ${issue} ${doc_name}" "$(<"$work/out")"
}

# check_doc_version_and_text ROW DOC_ID WANT_SUBSTRING [WANT_NAMED_SUMMARY]: checks text contains
# WANT_SUBSTRING, latest version > spec_version_before, and latest version authors contains ses-other.
check_doc_version_and_text() {
  local row="$1" doc_id="$2" want_sub="$3" want_summary="${4:-}"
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
  has_author="$(jq -r --arg s "$session" \
    '(.versions[-1].authors // []) | any(.kind == "session" and .id == $s)' "$work/body")"
  if [[ "$has_author" != "true" ]]; then
    row_fail "$row" "$status" "ASSERT_ACTOR" "latest version authors=$(jq -c '.versions[-1].authors // []' "$work/body"), want session/${session}"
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

# check_suggestion_decided ROW DOC_ID COMMENT_ID WANT_ACCEPTED: verifies comment state and writer,
# and for accepted suggestions also verifies the replacement text and a new document version.
check_suggestion_decided() {
  local row="$1" doc_id="$2" comment_id="$3" want_accepted="$4"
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
  if [[ "$got_actor" != "session/${session}" ]]; then
    row_fail "$row" "$status" "ASSERT_ACTOR" "resolved_by=${got_actor}, want session/${session}"
    return 1
  fi
  if [[ "$want_accepted" == "true" ]]; then
    check_doc_version_and_text "$row" "$doc_id" "Beta accepted sentence." || return 1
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

# --- dispatch ------------------------------------------------------------------------------------

case "$section" in
  close)      run_close ;;
  close-rule) run_close_rule ;;
  spec)       run_spec ;;
  tree)       run_tree ;;
esac

printf '%s: %d rows, %d failed\n' "$section" "$row_total" "$row_failed"
((row_failed == 0))
