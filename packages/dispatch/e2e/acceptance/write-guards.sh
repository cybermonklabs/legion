#!/usr/bin/env bash

# shellcheck disable=SC2016 # the single-quoted jq filters name jq variables, not shell ones
set -euo pipefail
set +x

usage() {
  cat >&2 <<'USAGE'
Usage: DISPATCH_URL=http://127.0.0.1:8777 DISPATCH_TOKEN=e2e-token PROJECT=CORE \
         DEV_SIGNIN_LOGIN=alice write-guards.sh
       (DISPATCH_TOKEN_FILE=<file holding the bearer> in place of DISPATCH_TOKEN;
       DEV_SIGNIN_LOGIN is required: the answer this driver needs is a person's write, and only a
       server with dev sign-in mints that person's cookie)
USAGE
}

# shellcheck source-path=SCRIPTDIR source=lib.sh
. "$(dirname "${BASH_SOURCE[0]}")/lib.sh"
require_env DISPATCH_URL PROJECT DEV_SIGNIN_LOGIN
require_commands bun curl jq
read_bearer

readonly base="${DISPATCH_URL%/}"
base_host="${base#*://}"
readonly origin="${base%%://*}://${base_host%%/*}"
server="$base"
# shellcheck disable=SC2153 # PROJECT is the caller's input, checked by name above
readonly project="$PROJECT"
readonly dev_login="$DEV_SIGNIN_LOGIN"
script_dir="$(cd -- "$(dirname -- "$0")" && pwd)"
readonly script_dir
readonly cli_entry="$script_dir/../../../envoy-client/bin/dispatch.ts"
bun_bin="$(command -v bun)"
readonly bun_bin
readonly saved_path="$PATH"
readonly saved_tmpdir="${TMPDIR:-}"
session="write-guards-$(date +%s)-$$"
readonly session

umask 077
work="$(mktemp -d)"
readonly work
mkdir "$work/home" "$work/state"
printf 'Authorization: Bearer %s\n' "$token" >"$work/auth"

written=()
closed=()

close_written() {
  cli issue-update --issue "$1" --status "done" \
    --reason "write-guards.sh stopped before its last check; closing the issue it wrote." \
    >"$work/cleanup" 2>&1 ||
    printf 'write-guards.sh: could not close %s: %s\n' "$1" "$(<"$work/cleanup")" >&2
}
cleanup() {
  local code=$? issue index
  server="$base"
  for index in "${!written[@]}"; do
    issue="${written[$index]}"
    [[ "${closed[$index]}" == 1 ]] || close_written "$issue"
  done
  rm -rf "$work"
  exit "$code"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

pass() { printf 'PASS: %s %s\n' "$1" "$2"; }
fail() {
  printf 'FAIL: %s %s: %s\n' "$1" "$2" "$3" >&2
  exit 1
}
skip() { printf 'SKIP: %s %s\n' "$1" "$2"; }

cli() {
  (
    set +x
    local name
    local -a exported
    mapfile -t exported < <(compgen -e)
    for name in "${exported[@]}"; do
      unset "$name" 2>/dev/null || true
    done
    export PATH="$saved_path" HOME="$work/home" DISPATCH_STATE_DIR="$work/state"
    if [[ -n "$saved_tmpdir" ]]; then
      export TMPDIR="$saved_tmpdir"
    fi
    export DISPATCH_HOST=omp DISPATCH_SESSION_ID="$session" DISPATCH_URL="$server"
    export DISPATCH_TOKEN="$token"
    exec "$bun_bin" "$cli_entry" "$@"
  )
}

run() {
  local section="$1" what="$2"
  shift 2
  cli "$@" >"$work/out" 2>&1 || fail "$section" "$what" "dispatch $1 exited $?: $(<"$work/out")"
}

q() { jq -rn --arg v "$1" '$v|@uri'; }

request() {
  local -a headers=() auth data=()
  while [[ "$1" == -H ]]; do
    headers+=(-H "$2")
    shift 2
  done
  if [[ "$1" == person ]]; then
    auth=(-b "$work/jar" -H "Origin: $origin")
  else
    auth=(-H "@$work/auth")
  fi
  [[ $# -lt 4 ]] || data=(-H 'Content-Type: application/json' --data-binary "$4")
  status="$(curl -sS -X "$2" -o "$work/body" -w '%{http_code}' "${auth[@]}" "${headers[@]}" \
    "${data[@]}" "$server$3" 2>"$work/curl")" || status="curl failed: $(<"$work/curl")"
}

send() { request agent "$@"; }
person_send() { request person "$@"; }

get() { send GET "$1"; }
get_text() { request -H 'Dispatch-Asks: 1' agent GET "$1"; }
body() { head -c 600 "$work/body"; }

want_status() {
  [[ "$status" == "$1" ]] || fail "$2" "$3" "HTTP $status, want $1: $(body)"
}

expect() {
  local section="$1" what="$2" want="$3" got
  shift 3
  got="$(jq -cS "$@" "$work/body" 2>&1)" || fail "$section" "$what" "jq: $got; body: $(body)"
  [[ "$got" == "$want" ]] || fail "$section" "$what" "got $got, want $want"
  pass "$section" "$what"
}

readonly settle_wait=60

wait_until() {
  local section="$1" what="$2" deadline=$((SECONDS + settle_wait))
  shift 2
  until "$@"; do
    ((SECONDS < deadline)) ||
      fail "$section" "$what" "nothing after ${settle_wait}s: $(body)"
    sleep 0.25
  done
}

issue() {
  run "$1" "create \"$2\"" issue --project "$project" --title "$2" --spec-file "$3" --force
  [[ "$(<"$work/out")" =~ Created\ ([A-Z][A-Z0-9]*-[0-9]+): ]] ||
    fail "$1" "create \"$2\"" "no issue key in: $(<"$work/out")"
  key="${BASH_REMATCH[1]}"
  written+=("$key")
  closed+=(0)
  pass "$1" "created $key in $project"
}

close_issue() {
  local index
  run "$1" "close $2" issue-update --issue "$2" --status "done" \
    --reason "The write guards check closes the issue it wrote."
  for index in "${!written[@]}"; do
    [[ "${written[$index]}" != "$2" ]] || closed[index]=1
  done
  pass "$1" "closed $2"
}

upload() {
  if [[ -n "${5:-}" ]]; then
    run "$1" "upload $3 to $2" artifact --issue "$2" --name "$3" --path "$4" --force \
      --precondition-json "$(jq -cn --arg t "$5" '{document: $t}')"
  else
    run "$1" "upload $3 to $2" artifact --issue "$2" --name "$3" --path "$4"
  fi
  pass "$1" "uploaded $3 to $2"
}

read_token() {
  run "$1" "read $2's $3" doc-read --issue "$2" --artifact "$3"
  doc_token="$(sed -n 's/^Document token: //p' "$work/out" | tail -n 1)"
  [[ -n "$doc_token" ]] || fail "$1" "read $2's $3" "no document token in: $(<"$work/out")"
}

document_body() {
  if [[ -n "${4:-}" ]]; then
    jq -cn --arg a "$session" --arg n "$2" --rawfile c "$3" --arg t "$4" \
      '{actor: {kind: "session", id: $a}, name: $n, content: $c, precondition: {document: $t}}'
  else
    jq -cn --arg a "$session" --arg n "$2" --rawfile c "$3" \
      '{actor: {kind: "session", id: $a}, name: $n, content: $c}'
  fi
}

refusal() {
  local message
  message="$(jq -er '.error' "$work/body")" || fail "$1" "$2 names $3" "no error in: $(body)"
  [[ "$message" == *"$3"* ]] || fail "$1" "$2 names $3" "the refusal reads $message"
  pass "$1" "$2 names $3"
}


curl -sS -o /dev/null -c "$work/jar" "$base/auth/_dev/signin?login=$(q "$dev_login")" \
  2>"$work/curl" || fail setup "sign $dev_login in" "$(<"$work/curl")"
[[ -s "$work/jar" ]] || fail setup "sign $dev_login in" "the dev sign-in set no cookie"
pass setup "signed $dev_login in at the dev sign-in route"


ask_settled() {
  get "/api/v1/issues/$1/asks"
  [[ "$status" == 200 ]] || return 1
  [[ "$(jq -c '[.[] | select(.block_id == "transport")] | length' "$work/body")" == 1 ]]
}

block_answered() {
  get_text "/api/v1/issues/$1/artifacts/design-md/text"
  [[ "$status" == 200 ]] || return 1
  jq -e --arg who "$dev_login" \
    '[.asks[]? | select(.block_id == "transport" and .state == "answered" and .answered_by == $who)] | length == 1' \
    "$work/body" >/dev/null
}

carry_decided() {
  block_answered "$1" && return 0
  get "/api/v1/issues/$1/asks"
  [[ "$status" == 200 ]] || return 1
  [[ "$(jq -c 'length' "$work/body")" != 1 ]]
}

cat >"$work/identity-spec.md" <<'SPEC'
The ledger service reaches the gateway over one transport.
SPEC
issue identity "Write guards: an upload leaves an answered question where it is" \
  "$work/identity-spec.md"
carry="$key"
readonly carry

cat >"$work/identity-document.md" <<'DOCUMENT'
Context for the transport choice.

:::ask{#transport urgency="med" multiple="false"}
Which transport should the gateway expose to the ledger service?

- REST: Matches the platform.
- gRPC: Streams.
:::
DOCUMENT
upload identity "$carry" design.md "$work/identity-document.md"
wait_until identity "the document's question becomes an ask" ask_settled "$carry"
answered_ask="$(jq -er '.[] | select(.block_id == "transport") | .id' "$work/body")" ||
  fail identity "read the ask the document's question opened" "$(body)"
readonly answered_ask
edited_at="$(jq -c --arg id "$answered_ask" 'map(select(.id == $id)) | .[0].edited_at' "$work/body")"
pass identity "the document's question opened ask $answered_ask on block transport"

person_send POST "/api/v1/asks/$answered_ask/answer" \
  "$(jq -cn --argjson e "$edited_at" \
    '{selected: ["REST"], text: "REST, to match the platform.", expected_edited_at: $e}')"
want_status 200 identity "$dev_login answers the document's question"
pass identity "$dev_login answered ask $answered_ask with REST"
wait_until identity "the answer is written onto the block" block_answered "$carry"
pass identity "the settlement wrote $dev_login's answer onto block transport"

cat >"$work/identity-composed.md" <<'DOCUMENT'
Context for the transport choice.

:::ask{urgency="med" multiple="false"}
Which transport should the gateway expose to the ledger service?

- REST: Matches the platform.
- gRPC: Streams.
:::
DOCUMENT
read_token identity "$carry" design.md
upload identity "$carry" design.md "$work/identity-composed.md" "$doc_token"
wait_until identity "the upload's question block is decided" carry_decided "$carry"

get "/api/v1/issues/$carry/asks"
want_status 200 identity "the issue's asks after the upload answer"

expect identity "the issue still holds one ask" 1 'length'
expect identity "that ask is the row the person answered" "\"$answered_ask\"" '.[0].id'
expect identity "the row is still on the block it was answered on" '"transport"' '.[0].block_id'
expect identity "the row still asks the question the agent composed again" \
  '"Which transport should the gateway expose to the ledger service?"' '.[0].question'
expect identity "the row still carries the person's answer" \
  "[\"answered\",\"$dev_login\",[\"REST\"]]" '[.[0].state, .[0].answer.user, .[0].answer.selected]'

get_text "/api/v1/issues/$carry/artifacts/design-md/text"
want_status 200 identity "the document after the upload answers"
expect identity "the uploaded block took the id the live block had, and its ask is still the person's answered one" \
  "[\"answered\",\"$dev_login\"]" \
  '[.asks[]? | select(.block_id == "transport") | .state, .answered_by]'


cat >"$work/base-spec.md" <<'SPEC'
The gateway's upload path replaces a document whole.
SPEC
issue base "Write guards: an upload names the token of the version it replaces" "$work/base-spec.md"
guard="$key"
readonly guard

printf 'The first body of the guarded document.\n' >"$work/base-one.md"
printf 'The second body of the guarded document.\n' >"$work/base-two.md"
printf 'The third body, which the stale base must not write.\n' >"$work/base-three.md"
printf 'The fourth body, which names no base.\n' >"$work/base-four.md"
printf 'The fifth body, which names no base either.\n' >"$work/base-five.md"

upload base "$guard" guard.md "$work/base-one.md"
read_token base "$guard" guard.md
stale_base="$doc_token"
readonly stale_base
upload base "$guard" guard.md "$work/base-two.md" "$stale_base"

get "/api/v1/issues/$guard/artifacts/guard-md/text"
want_status 200 base "the guarded document answers"
live_token="$(jq -er '.token' "$work/body")" || fail base "read the live token" "$(body)"
live_version="$(jq -er '.version' "$work/body")" || fail base "read the live version" "$(body)"
readonly live_token live_version
[[ "$live_token" != "$stale_base" ]] ||
  fail base "the second upload moved the document past the base the first read" "$live_token"
pass base "the token read before the second upload is behind the live document"

cli artifact --issue "$guard" --name guard.md --path "$work/base-three.md" --force \
  --precondition-json "$(jq -cn --arg t "$stale_base" '{document: $t}')" >"$work/out" 2>&1 &&
  fail base "an upload naming a token behind the live document is refused" \
    "the command exited 0: $(<"$work/out")"
pass base "the upload naming a token behind the live document exits non-zero"
! grep -qF 'already holds guard.md' "$work/out" ||
  fail base "the refusal is Dispatch's, not the command's refusal of a name that exists" \
    "$(<"$work/out")"
pass base "the refusal is Dispatch's for the token, not the command's for the name"
grep -qF 'dispatch doc-read' "$work/out" ||
  fail base "the refusal says where a base that is not behind comes from" "$(<"$work/out")"
pass base "the refusal tells the reader to read the document with dispatch doc-read"

get "/api/v1/issues/$guard/artifacts/guard-md/text"
want_status 200 base "the guarded document answers after the refusal"
expect base "the refused upload wrote no version" "$live_version" '.version'
expect base "the refused upload left the document's text as it was" "\"$live_token\"" '.token'

send POST "/api/v1/issues/$guard/artifacts" \
  "$(document_body "$guard" guard.md "$work/base-three.md" "$stale_base")"
want_status 409 base "the same upload over the artifacts route"
expect base "it is refused PRECONDITION_FAILED" '"PRECONDITION_FAILED"' '.code'
expect base "the refusal names the live document token" "\"$live_token\"" '.current.document'
expect base "the refusal names the live version" "$live_version" '.current.version'
refusal base "the refusal" 'dispatch doc-read'

read_token base "$guard" guard.md
[[ "$doc_token" == "$live_token" ]] ||
  fail base "dispatch doc-read prints the live token" "$doc_token, want $live_token"
pass base "dispatch doc-read prints the live token the refusal named"
upload base "$guard" guard.md "$work/base-three.md" "$doc_token"


read_token base "$guard" guard.md
before_unguarded="$doc_token"

cli artifact --issue "$guard" --name guard.md --path "$work/base-four.md" >"$work/out" 2>&1 &&
  fail base "an upload over a name the issue holds, with no --force" \
    "the command exited 0: $(<"$work/out")"
pass base "an upload over a name the issue holds, with no --force, exits non-zero"
grep -qF 'already holds guard.md' "$work/out" ||
  fail base "the command refuses the name itself" "$(<"$work/out")"
pass base "the command refuses a name the issue holds before it sends anything"
grep -F 'already holds guard.md' "$work/out" | grep -qF -- '--precondition-json' ||
  fail base "the command's refusal names the token a replacement takes" "$(<"$work/out")"
pass base "the command's refusal names --precondition-json beside --force"

cli artifact --issue "$guard" --name guard.md --path "$work/base-four.md" --force \
  >"$work/out" 2>&1 &&
  fail base "a replacement naming no token" "the command exited 0: $(<"$work/out")"
pass base "a replacement naming no token exits non-zero"
grep -qF 'names no version of it' "$work/out" ||
  fail base "the refusal says the replacement names no version" "$(<"$work/out")"
pass base "the refusal says the replacement names no version"

for version in v1 v2; do
  unversioned=428
  [[ "$version" == v1 ]] && unversioned=400
  send POST "/api/$version/issues/$guard/artifacts" \
    "$(document_body "$guard" guard.md "$work/base-five.md")"
  want_status "$unversioned" base "a replacement naming no token over the $version artifacts route"
  expect base "it is refused PRECONDITION_REQUIRED on $version" '"PRECONDITION_REQUIRED"' '.code'
done

read_token base "$guard" guard.md
[[ "$doc_token" == "$before_unguarded" ]] ||
  fail base "the refused replacements wrote nothing" \
    "the document token moved from $before_unguarded to $doc_token"
pass base "the refused replacements wrote nothing"
before_refusal="$doc_token"


cli artifact --issue "$guard" --name guard.md >"$work/out" 2>&1 &&
  fail base "a write with no content over guard.md" "the command exited 0: $(<"$work/out")"
pass base "a write with no content over a document that exists exits non-zero"
grep -qF 'a write with no content makes no document and writes no version' "$work/out" ||
  fail base "the refusal is the blank write's own" "$(<"$work/out")"
pass base "the refusal is the blank write's own, which names its remedies"
! grep -qF -- '--precondition-json' "$work/out" ||
  fail base "the blank write's refusal names no token" "$(<"$work/out")"
pass base "the blank write's refusal names no token"

send POST "/api/v1/issues/$guard/artifacts" \
  "$(jq -cn --arg a "$session" '{actor: {kind: "session", id: $a}, name: "guard.md"}')"
want_status 400 base "the same blank write over the artifacts route"
expect base "it is refused ARTIFACT_INPUT, not PRECONDITION_REQUIRED" '"ARTIFACT_INPUT"' '.code'
send POST "/api/v1/issues/$guard/artifacts" \
  "$(jq -cn --arg a "$session" --arg t "$before_refusal" \
    '{actor: {kind: "session", id: $a}, name: "guard.md", content: "", precondition: {document: $t}}')"
want_status 400 base "a blank write naming the live token over the artifacts route"
expect base "it is refused ARTIFACT_INPUT too: the token does not make it a write Dispatch takes" \
  '"ARTIFACT_INPUT"' '.code'

read_token base "$guard" guard.md
[[ "$doc_token" == "$before_refusal" ]] ||
  fail base "the refused blank writes wrote nothing" \
    "the document token moved from $before_refusal to $doc_token"
pass base "the refused blank writes wrote nothing"


close_issue close "$carry"
close_issue close "$guard"
