#!/usr/bin/env bash
set -euo pipefail
set +x

usage() {
  printf '%s\n' 'Usage: DISPATCH_URL=http://127.0.0.1:8777 DISPATCH_TOKEN=e2e-token PROJECT=CORE DEV_SIGNIN_LOGIN=alice bash conversation-nodes.sh' >&2
}

script_dir=$(dirname "${BASH_SOURCE[0]}")
# shellcheck source-path=SCRIPTDIR source=lib.sh
. "$script_dir/lib.sh"
require_env DISPATCH_URL PROJECT DEV_SIGNIN_LOGIN
require_commands bun curl jq
read_bearer

readonly driver=conversation-nodes.sh
# shellcheck disable=SC2031
readonly base="${DISPATCH_URL%/}"
[[ "$base" =~ ^http://(127\.0\.0\.1|localhost)(:[0-9]+)?$ ]] || {
  usage
  exit 2
}
readonly fixture_project="$PROJECT" login="$DEV_SIGNIN_LOGIN"
readonly cli_entry="$script_dir/../../../envoy-client/bin/dispatch.ts"
readonly session="conversation-authoring-$$"
readonly requirement_text='Keep ten rows on reload'
readonly check_text='Count rows after a reload'
readonly negative_control='Seed eleven rows and require the count test to fail'

work_dir
cli_env
printf 'Authorization: Bearer %s\n' "$token" >"$work/auth"
key=""
child=""
cleanup() {
  local script_exit=$?
  if [[ -n "$child" ]] && ! close_issue "$child"; then
    printf '%s: could not close test issue %s\n' "$driver" "$child" >&2
  fi
  if [[ -n "$key" ]] && ! close_issue "$key"; then
    printf '%s: could not close test issue %s\n' "$driver" "$key" >&2
  fi
  revoke_tokens || true
  if ! rm -rf -- "$work"; then
    printf '%s: could not remove test directory %s\n' "$driver" "$work" >&2
  fi
  exit "$script_exit"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
sign_in setup "$login"

send POST /api/v1/issues "$(jq -cn --arg project "$fixture_project" --argjson actor "$(actor)" \
  '{project:$project,title:"Conversation authoring CLI",force:true,actor:$actor}')"
want_status 201 setup 'create the isolated issue'
key=$(jq -er '.key' "$work/body")
[[ "$key" =~ ^[A-Z][A-Z0-9]*-[0-9]+$ ]] || fail setup 'read fixture issue key' "unexpected key $key"

send POST "/api/v1/issues/$key/asks" "$(jq -cn --argjson actor "$(actor)" \
  '{question:"How many rows should be shown?",actor:$actor}')"
want_status 201 setup 'create the source question'
ask=$(jq -er '.id' "$work/body")
source="dispatch://$key/ask/$ask"

if cli requirement --issue "$key" --under "$source" --text "$requirement_text" >"$work/out" 2>&1; then
  fail source 'an unanswered ask cannot license a requirement' "$(<"$work/out")"
fi
grep -qF NODE_NEEDS_SOURCE "$work/out" || fail source 'name the refusal' "$(<"$work/out")"
pass source 'unanswered ask refused as NODE_NEEDS_SOURCE'

person_send POST "/api/v1/asks/$ask/answer" '{"expected_edited_at":null,"selected":[],"text":"Keep ten rows after a reload."}'
want_status 200 setup 'answer the question as a person'
for command in requirement check; do
  for mode in --dry-run ""; do
    invoke_mode=()
    [[ -z "$mode" ]] || invoke_mode+=("$mode")
    if cli "$command" --issue "$key" --under "$source" "${invoke_mode[@]}" >"$work/out" 2>&1; then
      fail "$command" 'refuse a create without text in both modes' "$(<"$work/out")"
    fi
    grep -qF -- '--text must not be blank' "$work/out" ||
      fail "$command" 'name the missing text' "$(<"$work/out")"
    if cli "$command" --issue "$key" --text 'Keep the rows' "${invoke_mode[@]}" >"$work/out" 2>&1; then
      fail "$command" 'refuse a create without a source in both modes' "$(<"$work/out")"
    fi
    grep -qF -- '--under' "$work/out" || fail "$command" 'name the missing source' "$(<"$work/out")"
  done
done
pass source 'both modes reject omitted create text and source'
run requirement 'create requirement through the CLI' requirement --issue "$key" --under "$source" --text "$requirement_text"
requirement=$(awk '/^dispatch:\/\/requirement\// { print; exit }' "$work/out")
[[ "$requirement" =~ ^dispatch://requirement/[a-f0-9-]+$ ]] || fail requirement 'return the requirement address' "$(<"$work/out")"
grep -qF 'State: proposed' "$work/out" || fail requirement 'session starts proposed' "$(<"$work/out")"
grep -Eq '^Revision: [a-f0-9-]+$' "$work/out" || fail requirement 'return a keyed write revision' "$(<"$work/out")"
grep -qFx 'Recipients: nobody.' "$work/out" ||
  fail requirement 'report an empty recipient list from the server' "$(<"$work/out")"
pass requirement 'the real requirement write reported no recipients'
pass requirement 'CLI returned proposed and its committed revision'
requirement_revision=$(awk '/^Revision: / { print $2; exit }' "$work/out")
edited_requirement='Keep the ten rows after reopening the page'
printf '%s\n' "${requirement_revision^^}" >"$work/revision"
printf '%s\n' "$requirement" | run requirement 'dry-run a newline-terminated requirement address' \
  requirement --issue "$key" --node-file - --revision-file "$work/revision" \
  --text "$edited_requirement" --dry-run
jq -e --arg node "$requirement" --arg revision "$requirement_revision" --arg text "$edited_requirement" \
  '.ops == [{op:"text",node:$node,revision:$revision,text:$text}]' "$work/out" >/dev/null ||
  fail requirement 'dry-run printed the canonical operation' "$(<"$work/out")"
printf '%s\n' "$requirement" | run requirement 'edit from a node file and a revision file' \
  requirement --issue "$key" --node-file - --revision-file "$work/revision" --text "$edited_requirement"
grep -qFx "$requirement" "$work/out" || fail requirement 'keep the requirement address' "$(<"$work/out")"
new_requirement_revision=$(awk '/^Revision: / { print $2; exit }' "$work/out")
[[ -n "$new_requirement_revision" && "$new_requirement_revision" != "$requirement_revision" ]] ||
  fail requirement 'return a new revision after editing' "$(<"$work/out")"
printf '%s\n' "${requirement^^}" | run readback 'read a requirement from a newline-terminated native address' \
  read --ref-file -
grep -qFx "Node: $requirement" "$work/out" || fail readback 'name the requirement' "$(<"$work/out")"
grep -qFx "Source: $source" "$work/out" || fail readback 'keep the requirement source' "$(<"$work/out")"
grep -qFx "Text: $edited_requirement" "$work/out" || fail readback 'read the new requirement text' "$(<"$work/out")"
grep -qFx "Revision: $new_requirement_revision" "$work/out" || fail readback 'read its new revision' "$(<"$work/out")"
pass readback 'direct requirement read returned the edit, source, and revision'
pass requirement 'live edit and dry-run accepted the newline-terminated node file'
printf -v encoded_first '%%%02X' "'${ask:0:1}"
encoded_source="dispatch://$key/ask/$encoded_first${ask:1}"
run requirement 'create a second served requirement from an encoded source' requirement --issue "$key" --under "$encoded_source" \
  --text 'Keep the saved filter after reopening'
other_requirement=$(awk '/^dispatch:\/\/requirement\// { print; exit }' "$work/out")
[[ "$other_requirement" =~ ^dispatch://requirement/[a-f0-9-]+$ && "$other_requirement" != "$requirement" ]] ||
  fail requirement 'return a distinct second requirement' "$(<"$work/out")"
run readback 'read the requirement created from an encoded answer address' read --ref "$other_requirement"
grep -qFx "Source: $source" "$work/out" ||
  fail readback 'read the canonical address of the encoded answer' "$(<"$work/out")"
pass readback 'the encoded answer was stored under its canonical address'

send POST /api/v1/issues "$(jq -cn --arg project "$fixture_project" --arg parent "$key" \
  --argjson actor "$(actor)" '{project:$project,parent:$parent,title:"Child authoring CLI",force:true,actor:$actor}')"
want_status 201 setup 'create a child for the requirement relation edit'
child=$(jq -er '.key' "$work/body")
[[ "$child" =~ ^[A-Z][A-Z0-9]*-[0-9]+$ && "$child" != "$key" ]] ||
  fail setup 'read the child issue key' "unexpected key $child"
run requirement 'create a requirement that serves the first ancestor requirement' requirement \
  --issue "$child" --under "$source" --serves "$requirement" --text 'Refine the saved rows requirement'
child_requirement=$(awk '/^dispatch:\/\/requirement\// { print; exit }' "$work/out")
child_revision=$(awk '/^Revision: / { print $2; exit }' "$work/out")
run requirement 'change the requirement serves field' requirement --issue "$child" \
  --node "$child_requirement" --revision "$child_revision" --serves "$other_requirement"
grep -qFx "$child_requirement" "$work/out" || fail requirement 'keep its address' "$(<"$work/out")"
run readback 'read the requirement relation by address' read --ref "$child_requirement"
grep -qFx "Serves: $other_requirement" "$work/out" ||
  fail readback 'read the new served requirement' "$(<"$work/out")"
if grep -qFx "Serves: $requirement" "$work/out"; then
  fail readback 'the replaced requirement no longer appears' "$(<"$work/out")"
fi
pass readback 'read the changed requirement serves field'

printf ':::plan_task{#cli-task}\nKeep the rows visible.\n:::\n' >"$work/authoring-plan.md"
run setup 'upload an ancestor plan task' artifact --issue "$key" --name plan.md --path "$work/authoring-plan.md" --force
task="dispatch://$key/artifact/plan-md#b-cli-task"
raw_task="dispatch://block/$key/plan-md#cli-task"
run requirement 'use a prefixed raw task address and its canonical served alias' requirement \
  --issue "$child" --under "$raw_task" --serves "$task" --text 'Refine one ancestor plan task'
task_requirement=$(awk '/^dispatch:\/\/requirement\// { print; exit }' "$work/out")
[[ "$task_requirement" =~ ^dispatch://requirement/[a-f0-9-]+$ ]] ||
  fail requirement 'return a requirement under the ancestor task' "$(<"$work/out")"
run readback 'read the saved ancestor task relationship by address' read --ref "$task_requirement"
grep -qFx "Serves: $task" "$work/out" || fail readback 'retain the ancestor plan task' "$(<"$work/out")"
pass readback 'the command accepted both supported plan-task addresses'

for command in requirement check; do
  for mode in --dry-run ""; do
    args=()
    [[ -z "$mode" ]] || args+=("$mode")
    if cli "$command" --issue "$key" --delete "${args[@]}" >"$work/out" 2>&1; then
      fail "$command" 'reject a delete without --node' "$(<"$work/out")"
    fi
    grep -qF -- '--delete and --revision require --node' "$work/out" ||
      fail "$command" 'name the missing --node in both modes' "$(<"$work/out")"
    if cli "$command" --issue "$key" --delete --node "dispatch://$command/not-a-uuid" \
      "${args[@]}" >"$work/out" 2>&1; then
      fail "$command" 'reject an invalid node address' "$(<"$work/out")"
    fi
    grep -qF -- "--node must be the address of a $command" "$work/out" ||
      fail "$command" 'name the invalid address in both modes' "$(<"$work/out")"
  done
done
pass check 'live and dry-run deletion require a valid node address'
for mode in --dry-run ""; do
  args=()
  [[ -z "$mode" ]] || args+=("$mode")
  for field in when surface subject procedure; do
    if cli check --issue "$key" --serves "$requirement" --text "$check_text" \
      --negative-control "$negative_control" "--$field" invalid-choice "${args[@]}" >"$work/out" 2>&1; then
      fail check "refuse invalid --$field before accepting an operation" "$(<"$work/out")"
    fi
    grep -qF -- "--$field must be one of" "$work/out" ||
      fail check "name the invalid --$field choice" "$(<"$work/out")"
  done
  if cli requirement --issue "$child" --under "$task" --serves "$task" --serves "$raw_task" \
    --text 'Reject duplicate served tasks' "${args[@]}" >"$work/out" 2>&1; then
    fail requirement 'refuse duplicate spellings of the same served task' "$(<"$work/out")"
  fi
  grep -qF -- '--serves must name at most 100 distinct requirements' "$work/out" ||
    fail requirement 'name the duplicate served task' "$(<"$work/out")"
done
pass check 'dry-run and live refused invalid check choices and duplicate task aliases'
run readback 'read the native address help' read --help
grep -qF 'dispatch://requirement/<uuid>' "$work/out" || fail readback 'help names requirement addresses' "$(<"$work/out")"
grep -qF 'dispatch://check/<uuid>' "$work/out" || fail readback 'help names check addresses' "$(<"$work/out")"

if cli check --issue "$key" --serves "$requirement" --text "$check_text" >"$work/out" 2>&1; then
  fail check 'before-merge check must have a negative control' "$(<"$work/out")"
fi
grep -qF NEGATIVE_CONTROL_REQUIRED "$work/out" || fail check 'name the refusal' "$(<"$work/out")"
pass check 'missing negative control refused as NEGATIVE_CONTROL_REQUIRED'
send POST "/api/v2/issues/$key/node-operations" "$(jq -cn --arg ref "$requirement" --arg text "$check_text" \
  --argjson actor "$(actor)" '{actor:$actor,ops:[{op:"create",kind:"check",serves:[$ref],text:$text}]}')"
want_status 400 check 'the server still refuses a before-merge check without a negative control'
expect check 'the write route enforces the missing control' '"NEGATIVE_CONTROL_REQUIRED"' '.code'

send GET /api/v2/block-schema ""
want_status 200 check 'read which check fields the server can write'
schema_version=$(jq -er '.version | numbers' "$work/body")
procedure_since=$(jq -er '.types[] | select(.name == "check") | .attributes.procedure.creatable_since | numbers' "$work/body")
procedure_flags=()
run check 'dry-run the declared procedure choice' check --issue "$key" \
  --serves "$requirement" --text "$check_text" --negative-control "$negative_control" \
  --procedure program --dry-run
jq -e '.ops[0].fields.procedure == "program"' "$work/out" >/dev/null ||
  fail check 'keep the declared procedure choice in dry-run' "$(<"$work/out")"
if (( schema_version >= procedure_since )); then
  procedure_flags=(--procedure program)
else
  if cli check --issue "$key" --serves "$requirement" --text "$check_text" \
    --negative-control "$negative_control" --procedure program >"$work/out" 2>&1; then
    fail check 'refuse a procedure the running schema cannot write' "$(<"$work/out")"
  fi
  grep -qF 'NODE_OPERATION_INPUT: check field procedure: outside Proof schema' "$work/out" ||
    fail check 'name the procedure schema refusal' "$(<"$work/out")"
fi
pass check 'the procedure choice follows the served schema'

run check 'create check through the CLI' check --issue "$key" \
  --serves "$requirement" --serves "$other_requirement" \
  --when before_merge --surface cli --subject code "${procedure_flags[@]}" \
  --text "$check_text" --negative-control "$negative_control" --branches main
check=$(awk '/^dispatch:\/\/check\// { print; exit }' "$work/out")
[[ "$check" =~ ^dispatch://check/[a-f0-9-]+$ ]] || fail check 'return the check address' "$(<"$work/out")"
grep -qFx 'Recipients: nobody.' "$work/out" ||
  fail check 'report an empty recipient list from the server' "$(<"$work/out")"
pass check 'the real check write reported no recipients'
run readback 'read check by its address' read --ref "$check"
grep -qF "Serves: $requirement" "$work/out" || fail readback 'read the same served requirement' "$(<"$work/out")"
grep -qFx "Serves: $other_requirement" "$work/out" || fail readback 'read the second served requirement' "$(<"$work/out")"
grep -qF "Negative control: $negative_control" "$work/out" || fail readback 'read its negative control' "$(<"$work/out")"
grep -qF "Source: $requirement" "$work/out" || fail readback 'default the source to the served requirement' "$(<"$work/out")"
grep -qFx 'when: before_merge' "$work/out" || fail readback 'read the stored check phase' "$(<"$work/out")"
grep -qFx 'surface: cli' "$work/out" || fail readback 'read the stored surface' "$(<"$work/out")"
grep -qFx 'subject: code' "$work/out" || fail readback 'read the stored subject' "$(<"$work/out")"
if (( schema_version >= procedure_since )); then
  grep -qFx 'procedure: program' "$work/out" || fail readback 'read the stored procedure' "$(<"$work/out")"
fi
pass readback 'the writable check choices were persisted'
grep -Eq '^rank: [^[:space:]]+$' "$work/out" || fail readback 'read the stored rank' "$(<"$work/out")"
pass readback 'the CLI returned the served requirement and the check negative control'
for ref in "$requirement" "$check"; do
  for events in --events --all-events; do
    args=("$events")
    [[ "$events" != --events ]] || args+=(1)
    if cli read --ref "$ref" "${args[@]}" >"$work/out" 2>&1; then
      fail readback 'refuse event flags for native nodes' "$(<"$work/out")"
    fi
    grep -qF -- "drop $events" "$work/out" || fail readback 'explain why the events flag is refused' "$(<"$work/out")"
  done
done
pass readback 'both native address forms refuse issue event flags'

send POST "/api/v1/issues/$key/nodes/$(q "$check")/settle" "$(jq -cn --argjson actor "$(actor)" '{actor:$actor}')"
want_status 403 settle 'a session cannot settle its own check'
expect settle 'read the settlement refusal code' '"SETTLE_NOT_PERMITTED"' '.code'
person_send POST "/api/v1/issues/$key/nodes/$(q "$check")/settle" '{}'
want_status 200 settle 'a person settles the same check'
run readback 'read settled check again as the CLI session' read --ref "$check"
grep -qF 'State: settled' "$work/out" || fail readback 'second reader sees the settled state' "$(<"$work/out")"
pass readback 'CLI session reads the state the person settled'

revision=$(awk '/^Revision: / { print $2; exit }' "$work/out")
edited_check=$'Count saved rows after changing the check\nState: forged body'
multiline_run=$'first step\nState: forged'
printf '%s\n' "$revision" | run check 'dry-run a check edit with a revision on stdin' \
  check --issue "$key" --node "$check" --revision-file - --text "$edited_check" --run "$multiline_run" --dry-run
jq -e --arg node "$check" --arg revision "$revision" \
  '.ops | length == 2 and all(.node == $node and .revision == $revision)' "$work/out" >/dev/null ||
  fail check 'dry-run used the same revision for both edits' "$(<"$work/out")"
printf '%s\n' "$revision" | run check 'edit the settled check with a revision on stdin' \
  check --issue "$key" --node "$check" --revision-file - --text "$edited_check" --run "$multiline_run"
grep -qFx "$check" "$work/out" || fail check 'keep the same address after editing' "$(<"$work/out")"
grep -qFx 'State: proposed' "$work/out" || fail check 'an agent edit reopens the settled check' "$(<"$work/out")"
edited_revision=$(awk '/^Revision: / { print $2; exit }' "$work/out")
[[ -n "$edited_revision" && "$edited_revision" != "$revision" ]] || fail check 'return a new edit revision' "$(<"$work/out")"
printf '%s\n' "$check" | run readback 'read the CLI edit from a newline-terminated reference' read --ref-file -
grep -qFx 'Text: "Count saved rows after changing the check\nState: forged body"' "$work/out" ||
  fail readback 'quote multiline body on one labeled output line' "$(<"$work/out")"
grep -qFx 'run: "first step\nState: forged"' "$work/out" ||
  fail readback 'quote multiline fields on one output line' "$(<"$work/out")"
if grep -qEx 'State: forged( body)?' "$work/out"; then
  fail readback 'never print a field continuation as a node state' "$(<"$work/out")"
fi
pass readback 'the check read quoted its multiline field'

run check 'move the check from the requirement to the source answer' check --issue "$key" \
  --node "$check" --revision "$edited_revision" --under "$source"
grep -qFx "$check" "$work/out" || fail check 'keep the same address after moving' "$(<"$work/out")"
moved_revision=$(awk '/^Revision: / { print $2; exit }' "$work/out")
[[ -n "$moved_revision" && "$moved_revision" != "$edited_revision" ]] || fail check 'return a new move revision' "$(<"$work/out")"
run readback 'read the moved check' read --ref "$check"
grep -qFx "Source: $source" "$work/out" || fail readback 'read the new source answer' "$(<"$work/out")"
grep -qFx "Serves: $requirement" "$work/out" || fail readback 'keep the served requirement on move' "$(<"$work/out")"
grep -qFx "Serves: $other_requirement" "$work/out" ||
  fail readback 'keep the second served requirement on move' "$(<"$work/out")"

if cli check --issue "$key" --node "$check" --revision "$moved_revision" --delete >"$work/out" 2>&1; then
  fail check 'the shared session must not claim deletion authority' "$(<"$work/out")"
fi
grep -qF DELETE_NOT_PERMITTED "$work/out" || fail check 'name the shared session refusal' "$(<"$work/out")"
pass check 'shared session delete refused as DELETE_NOT_PERMITTED'
send GET "/api/v2/issues/$key/conversation-nodes" ""
want_status 200 readback 'read the issue before the person-scope deletion'
expect readback 'the check is visible before the person-scope deletion' "[\"$check\"]" \
  '[.nodes[] | select(.kind == "check") | .ref]'
person_send POST /api/v1/me/agent-tokens '{"name":"Conversation CLI deletion witness","scopes":["person"]}'
want_status 201 setup 'mint an isolated token with person scope'
minted[$login]=$(jq -er '.id' "$work/body")
person_token=$(jq -er '.token | select(type == "string" and . != "")' "$work/body")
: >"$work/body"
(
  token="$person_token"
  run check 'delete the revised proposal with person scope through the CLI' check --issue "$key" \
    --node "$check" --revision "$moved_revision" --delete
)
grep -qFx "$check" "$work/out" || fail check 'name the deleted check' "$(<"$work/out")"
grep -qFx 'State: gone' "$work/out" || fail check 'return the deleted state' "$(<"$work/out")"
send GET "/api/v2/issues/$key/conversation-nodes" ""
want_status 200 readback 'read the issue after deleting the check'
expect readback 'the deleted check is absent but its served requirement remains' \
  'true' '(.nodes | any(.kind == "check") | not) and (.nodes | any(.kind == "requirement"))'

person_send DELETE "/api/v1/me/agent-tokens/$(q "${minted[$login]}")" ""
want_status 204 setup 'revoke the person-scope token'
unset 'minted[$login]'
person_send POST /api/v1/me/agent-tokens '{"name":"Conversation CLI author witness","scopes":[]}'
want_status 201 setup 'mint the isolated author token without person or approve scope'
minted[$login]=$(jq -er '.id' "$work/body")
expect setup 'the author credential holds no scope' '[]' '.scopes'
author_token=$(jq -er '.token | select(type == "string" and . != "")' "$work/body")
: >"$work/body"
(
  token="$author_token"
  run check 'create a proposal with an isolated author token' check --issue "$key" \
    --serves "$requirement" --text 'Prove authors can delete their proposals' \
    --negative-control "$negative_control"
  authored_check=$(awk '/^dispatch:\/\/check\// { print; exit }' "$work/out")
  authored_revision=$(awk '/^Revision: / { print $2; exit }' "$work/out")
  grep -qFx 'State: proposed' "$work/out" || fail check 'the author token proposes' "$(<"$work/out")"
  send GET "/api/v2/issues/$key/conversation-nodes" ""
  want_status 200 readback 'read the issue before the proved author deletes its proposal'
  expect readback 'the exact proposal is visible before the proved author deletes it' \
    "[\"$authored_check\"]" '[.nodes[] | select(.kind == "check") | .ref]'
  printf '%s\n' "$authored_check" | run check 'dry-run a newline-terminated check address' \
    check --issue "$key" --node-file - --revision "$authored_revision" --delete --dry-run
  printf '%s\n' "$authored_check" | run check 'delete the proposal as its proved author' \
    check --issue "$key" --node-file - --revision "$authored_revision" --delete
  grep -qFx "$authored_check" "$work/out" || fail check 'return the proved author proposal address' "$(<"$work/out")"
  grep -qFx 'State: gone' "$work/out" || fail check 'the proved author deleted the proposal' "$(<"$work/out")"
  pass check 'live delete and dry-run accepted the newline-terminated node file'
)
pass check 'the proved author token created and deleted the same proposal'
send GET "/api/v2/issues/$key/conversation-nodes" ""
want_status 200 readback 'read the collection after the proved author deletes its proposal'
expect readback 'the proved author proposal stays absent on fresh read' \
  'true' '(.nodes | any(.kind == "check") | not) and (.nodes | any(.kind == "requirement"))'
