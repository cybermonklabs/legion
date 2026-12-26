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
cleanup() {
  local script_exit=$?
  if [[ -n "$key" ]] && ! close_issue "$key"; then
    printf '%s: could not close test issue %s\n' "$driver" "$key" >&2
  fi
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
run requirement 'create requirement through the CLI' requirement --issue "$key" --under "$source" --text "$requirement_text"
requirement=$(awk '/^dispatch:\/\/requirement\// { print; exit }' "$work/out")
[[ "$requirement" =~ ^dispatch://requirement/[a-f0-9-]+$ ]] || fail requirement 'return the requirement address' "$(<"$work/out")"
grep -qF 'State: proposed' "$work/out" || fail requirement 'session starts proposed' "$(<"$work/out")"
grep -Eq '^Revision: [a-f0-9-]+$' "$work/out" || fail requirement 'return a keyed write revision' "$(<"$work/out")"
pass requirement 'CLI returned proposed and its committed revision'

if cli check --issue "$key" --serves "$requirement" --text "$check_text" >"$work/out" 2>&1; then
  fail check 'before-merge check must have a negative control' "$(<"$work/out")"
fi
grep -qF NEGATIVE_CONTROL_REQUIRED "$work/out" || fail check 'name the refusal' "$(<"$work/out")"
pass check 'missing negative control refused as NEGATIVE_CONTROL_REQUIRED'

run check 'create check through the CLI' check --issue "$key" --serves "$requirement" \
  --text "$check_text" --negative-control "$negative_control" --branches main
check=$(awk '/^dispatch:\/\/check\// { print; exit }' "$work/out")
[[ "$check" =~ ^dispatch://check/[a-f0-9-]+$ ]] || fail check 'return the check address' "$(<"$work/out")"
run readback 'read check by its address' read --ref "$check"
grep -qF "Serves: $requirement" "$work/out" || fail readback 'read the same served requirement' "$(<"$work/out")"
grep -qF "Negative control: $negative_control" "$work/out" || fail readback 'read its negative control' "$(<"$work/out")"
grep -qF "Source: $requirement" "$work/out" || fail readback 'default the source to the served requirement' "$(<"$work/out")"
grep -qFx 'when: before_merge' "$work/out" || fail readback 'read the stored check phase' "$(<"$work/out")"
grep -Eq '^rank: [^[:space:]]+$' "$work/out" || fail readback 'read the stored rank' "$(<"$work/out")"
pass readback 'the CLI returned the served requirement and the check negative control'

send POST "/api/v1/issues/$key/nodes/$(q "$check")/settle" "$(jq -cn --argjson actor "$(actor)" '{actor:$actor}')"
want_status 403 settle 'a session cannot settle its own check'
expect settle 'read the settlement refusal code' '"SETTLE_NOT_PERMITTED"' '.code'
person_send POST "/api/v1/issues/$key/nodes/$(q "$check")/settle" '{}'
want_status 200 settle 'a person settles the same check'
run readback 'read settled check again as the CLI session' read --ref "$check"
grep -qF 'State: settled' "$work/out" || fail readback 'second reader sees the settled state' "$(<"$work/out")"
pass readback 'CLI session reads the state the person settled'
