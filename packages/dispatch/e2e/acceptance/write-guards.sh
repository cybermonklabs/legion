#!/usr/bin/env bash

# shellcheck disable=SC2016 # the single-quoted jq filters name jq variables, not shell ones
set -euo pipefail
set +x

usage() {
  cat >&2 <<'USAGE'
Usage: DISPATCH_URL=http://127.0.0.1:8777 DISPATCH_TOKEN=e2e-token PROJECT=CORE \
         DEV_SIGNIN_LOGIN=alice write-guards.sh [kept-file]
       (no argument runs every section, `kept-file` only the save of a file that the agent keeps;
       DISPATCH_TOKEN_FILE=<file holding the bearer> in place of DISPATCH_TOKEN;
       DEV_SIGNIN_LOGIN is required: this driver needs a person's writes, and only a server with
       dev sign-in mints that person's cookie;
       WRITE_GUARDS_CLI_ENTRY names another `dispatch` entry, such as a base build's)
USAGE
}

# shellcheck source-path=SCRIPTDIR source=lib.sh
. "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

[[ $# -le 1 ]] || {
  usage
  exit 2
}
case "${1-}" in
  "") readonly driven=all ;;
  kept-file) readonly driven=kept-file ;;
  *)
    printf 'unknown section %s; want none or kept-file\n' "$1" >&2
    usage
    exit 2
    ;;
esac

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
cli_entry="${WRITE_GUARDS_CLI_ENTRY:-$script_dir/../../../envoy-client/bin/dispatch.ts}"
[[ "$cli_entry" == /* ]] || cli_entry="$PWD/$cli_entry"
[[ -f "$cli_entry" ]] || {
  printf 'WRITE_GUARDS_CLI_ENTRY names %s, which is no file\n' "$cli_entry" >&2
  exit 2
}
readonly cli_entry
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
relay=""

stop_relay() {
  [[ -n "$relay" ]] || return 0
  kill "$relay" 2>/dev/null || true
  wait "$relay" 2>/dev/null || true
  relay=""
}

close_written() {
  cli issue-update --issue "$1" --status "done" \
    --reason "write-guards.sh stopped before its last check; closing the issue it wrote." \
    >"$work/cleanup" 2>&1 ||
    printf 'write-guards.sh: could not close %s: %s\n' "$1" "$(<"$work/cleanup")" >&2
}
cleanup() {
  local code=$? issue index
  server="$base"
  stop_relay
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
    run "$1" "upload $3 to $2" artifact --issue "$2" --name "$3" --path "$4" \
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

cat >"$work/kept-spec.md" <<'SPEC'
The agent keeps plan.md on its own disk and saves it whole.
SPEC
issue kept-file "Write guards: a save of a kept file names the token of its version" \
  "$work/kept-spec.md"
kept="$key"
readonly kept

readonly first='The first step reads the list of open invoices.'
readonly second='The second step sorts the invoices by due date.'
readonly third='The third step drops each invoice that is paid.'
readonly fourth='The fourth step groups the rest by customer.'
readonly fifth='The fifth step writes one reminder for each customer.'
readonly sixth='The sixth step shows the reminders to a person.'
readonly seventh='The seventh step sends the approved reminders.'
readonly eighth='The eighth step records the day of each reminder.'
readonly added='A reminder that nobody approves stays a draft.'
readonly persons='A customer who asked for silence gets no reminder.'

cat >"$work/plan-0.md" <<PLAN
# Send the invoice reminders

$first

$second

$third

$fourth

- Reminders go out on weekdays.
- Reminders stop at the third one.

$fifth

$sixth

| Overdue | Tone |
| --- | --- |
| One week | Polite |
| One month | Firm |

$seventh

$eighth
PLAN

rewrite_plan() {
  local text
  text="$(<"$work/plan-$1.md")"
  [[ "$text" == *"$3"* ]] || fail kept-file "write plan-$2.md" "plan-$1.md holds no \"$3\""
  printf '%s\n' "${text/"$3"/"$4"}" >"$work/plan-$2.md"
}

rewrite_plan 0 added "$sixth" "$sixth"$'\n\n'"$added"
rewrite_plan added 1 "$fifth" "${fifth/one reminder/one short reminder}"
rewrite_plan 1 2 "$eighth" "${eighth/the day/the day and the hour}"
rewrite_plan 2 3 "$first" "${first/reads/downloads}"
rewrite_plan 3 4 "$third" "${third/drops/removes}"
rewrite_plan 4 5 "$sixth" "${sixth/a person/the account owner}"

readonly plan_versions='[([.[].name] | sort), (.[] | select(.name == "plan.md") | [.versions[].number] | max)]'
readonly plan_blocks='(.markdown as $text | [.blocks[] | {key: (.type + ": " + $text[.from:.to]), value: [.id, (.table.rows[]? | .id, .cells[].id)]}] | from_entries)'
readonly plan_comments='([.[] | [.anchor.quote, .id, .anchor.block_id, .anchor.orphaned]] | sort)'

read_plan() {
  get "/api/v1/issues/$kept/artifacts/plan-md/text?blocks=true"
  want_status 200 kept-file "plan.md and its blocks"
}

plan_settled() {
  get "/api/v1/issues/$kept/artifacts/plan-md/text"
  [[ "$status" == 200 ]] || return 1
  jq -e '.unsettled == false' "$work/body" >/dev/null
}

want_version() {
  get "/api/v1/issues/$kept/artifacts"
  want_status 200 kept-file "the issue's documents"
  expect kept-file "$1" "[[\"plan.md\",\"spec.md\"],$kept_version]" "$plan_versions"
}

want_changed_blocks() {
  local what="$1" before="$2" changed
  shift 2
  changed="$(jq -cn '$ARGS.positional | map("paragraph: " + .) | sort' --args "$@")"
  read_plan
  expect kept-file "$what" "$changed" --slurpfile before "$before" \
    "$plan_blocks as \$now | [\$before[0] | to_entries[] | select(\$now[.key] != .value) | .key] | sort"
}

want_comments() {
  get "/api/v1/issues/$kept/comments?artifact=$plan_id"
  want_status 200 kept-file "the comments of plan.md"
  expect kept-file "$1" "$kept_comments" "$plan_comments"
}

want_unwritten() {
  want_version "$1 wrote no version and made no document"
  read_plan
  expect kept-file "$1 left the text of plan.md as it was" "\"$live_plan_token\"" '.token'
}

save_plan() {
  upload kept-file "$kept" plan.md "$work/plan-$1.md" "$2"
  ((kept_version += 1))
  grep -qF "Uploaded plan.md as version $kept_version," "$work/out" ||
    fail kept-file "the save of plan-$1.md is version $kept_version" "$(<"$work/out")"
  pass kept-file "the save of plan-$1.md is version $kept_version"
  live_plan_token="$(sed -n 's/^Document token: //p' "$work/out")"
  [[ -n "$live_plan_token" ]] ||
    fail kept-file "the save of plan-$1.md prints the token of its version" "$(<"$work/out")"
  pass kept-file "the save of plan-$1.md prints the token of its version"
}

want_refused() {
  local what="$1" want="$2" words="$3" code=0
  shift 3
  cli artifact --issue "$kept" "$@" >"$work/out" 2>&1 || code=$?
  [[ "$code" == "$want" ]] ||
    fail kept-file "$what is refused" "the command exited $code, want $want: $(<"$work/out")"
  grep -qF -- "$words" "$work/out" ||
    fail kept-file "the refusal of $what holds \"$words\"" "$(<"$work/out")"
  pass kept-file "$what is refused: $words"
}

base_token() { jq -cn --arg t "$1" '{document: $t}'; }

upload kept-file "$kept" plan.md "$work/plan-0.md"
for quote in "$second" "$fourth" "$seventh"; do
  run kept-file "comment on \"$quote\"" comment --issue "$kept" --artifact plan-md \
    --quote "$quote" --body "Who does this step?"
done
wait_until kept-file "plan.md is stored with its comments" plan_settled

read_plan
kept_version="$(jq -er '.version' "$work/body")" ||
  fail kept-file "read the version of plan.md" "$(body)"
jq -e "(.blocks | length) as \$count | $plan_blocks | select(length == \$count)" "$work/body" \
  >"$work/blocks-0" || fail kept-file "each block of plan.md has text of its own" "$(body)"

get "/api/v1/issues/$kept/artifacts"
want_status 200 kept-file "the issue's documents"
plan_id="$(jq -er '.[] | select(.name == "plan.md") | .id' "$work/body")" ||
  fail kept-file "read the id of plan.md" "$(body)"
readonly plan_id

get "/api/v1/issues/$kept/comments?artifact=$plan_id"
want_status 200 kept-file "the comments of plan.md"
expect kept-file "each of the three comments stands on its paragraph" true \
  --slurpfile blocks "$work/blocks-0" \
  'length == 3 and all(.[]; .anchor.orphaned == false and .anchor.block_id == $blocks[0]["paragraph: " + .anchor.quote][0])'
kept_comments="$(jq -cS "$plan_comments" "$work/body")"
readonly kept_comments

read_token kept-file "$kept" plan.md
first_plan_token="$doc_token"
readonly first_plan_token
save_plan 1 "$first_plan_token"
want_version "the save with the token alone wrote the next version"
want_changed_blocks "the save kept the id of each block that it did not change" \
  "$work/blocks-0" "$fifth"
expect kept-file "the save wrote the new paragraph" true --arg words "$added" \
  '.markdown | contains($words)'
jq "$plan_blocks" "$work/body" >"$work/blocks-1"
want_comments "the three comments stand on their paragraphs after the save"

save_plan 2 "$live_plan_token"
save_plan 3 "$live_plan_token"
want_version "each save with the token that the save before it printed wrote the next version"
want_changed_blocks "those saves kept the id of each block that they did not change" \
  "$work/blocks-1" "$first" "$eighth"
want_comments "the three comments stand on their paragraphs after those saves"

want_refused "a save with the first token" 1 PRECONDITION_FAILED --name plan.md \
  --path "$work/plan-4.md" --precondition-json "$(base_token "$first_plan_token")"
want_unwritten "the save with the first token"

want_refused "a save under a name that the issue does not hold" 2 '"plna.md"' --name plna.md \
  --path "$work/plan-4.md" --precondition-json "$(base_token "$live_plan_token")"
want_unwritten "the save under a name that the issue does not hold"

env -i PATH="$saved_path" UPSTREAM="$origin" PORT_FILE="$work/relay-port" HELD_FILE="$work/held" \
  RELEASE_FILE="$work/release" "$bun_bin" -e '
const { forwardedHeaders, relayHttp, requestBody, upstreamUrl } = await import(process.argv.at(-1));
const { HELD_FILE, PORT_FILE, RELEASE_FILE, UPSTREAM } = process.env;
const server = Bun.serve({
  hostname: "127.0.0.1",
  idleTimeout: 0,
  port: 0,
  async fetch(request) {
    const answer = await relayHttp(
      request,
      upstreamUrl(request, UPSTREAM, false),
      forwardedHeaders(request.headers, false),
      await requestBody(request)
    );
    if (request.method === "POST" && new URL(request.url).pathname.endsWith("/artifacts")) {
      await Bun.write(HELD_FILE, String(answer.status));
      while (!(await Bun.file(RELEASE_FILE).exists())) await Bun.sleep(20);
    }
    return answer;
  },
});
await Bun.write(PORT_FILE, String(server.port));
' "$script_dir/../http-relay.ts" >"$work/relay-log" 2>&1 &
relay=$!

relay_answers() { [[ -s "$work/relay-port" ]] || ! kill -0 "$relay" 2>/dev/null; }
wait_until kept-file "the relay listens" relay_answers
[[ -s "$work/relay-port" ]] || fail kept-file "the relay listens" "$(<"$work/relay-log")"

server="http://127.0.0.1:$(<"$work/relay-port")${base#"$origin"}"
cli artifact --issue "$kept" --name plan.md --path "$work/plan-4.md" \
  --precondition-json "$(base_token "$live_plan_token")" >"$work/held-out" 2>&1 &
save=$!
server="$base"
save_held() { [[ -s "$work/held" ]] || ! kill -0 "$save" 2>/dev/null; }
wait_until kept-file "Dispatch answers the save" save_held
[[ -s "$work/held" && "$(<"$work/held")" == 201 ]] ||
  fail kept-file "Dispatch takes the save" "$(<"$work/held-out") $(<"$work/relay-log")"
((kept_version += 1))
person_send POST "/api/v1/issues/$kept/artifacts/plan-md/edits" \
  "$(jq -cn --arg text "$persons" '{ops: [{op: "insert", after: "end", markdown: $text}]}')"
want_status 200 kept-file "$dev_login writes in plan.md before the save gets its answer"
: >"$work/release"
wait "$save" || fail kept-file "the save exits 0" "$(<"$work/held-out") $(<"$work/relay-log")"
stop_relay
grep -qF "Uploaded plan.md as version $kept_version," "$work/held-out" ||
  fail kept-file "the save says which version it wrote" "$(<"$work/held-out")"
! grep -q '^Document token:' "$work/held-out" ||
  fail kept-file "the save that $dev_login wrote after prints no token" "$(<"$work/held-out")"
pass kept-file "the save that $dev_login wrote after prints its version and no token"

older_token="$live_plan_token"
readonly older_token
wait_until kept-file "$dev_login's words are stored" plan_settled
live_plan_token="$(jq -er '.token' "$work/body")" ||
  fail kept-file "read the token of plan.md" "$(body)"
kept_version="$(jq -er '.version' "$work/body")" ||
  fail kept-file "read the version of plan.md" "$(body)"
want_refused "the next save, with the older token," 1 PRECONDITION_FAILED --name plan.md \
  --path "$work/plan-5.md" --precondition-json "$(base_token "$older_token")"
want_unwritten "the save with the older token"
expect kept-file "$dev_login's words stay" true --arg words "$persons" '.markdown | contains($words)'

want_refused "a save with neither a token nor --force" 2 --precondition-json --name plan.md \
  --path "$work/plan-5.md"
refused_words="$(<"$work/out")"
before_token="${refused_words%%--precondition-json*}"
[[ "$before_token" != *"dispatch doc-edit"* && "$before_token" != *--force* ]] ||
  fail kept-file "the refusal names the token first" "$refused_words"
[[ "${refused_words#*--precondition-json}" == *"dispatch doc-edit"* ]] ||
  fail kept-file "the refusal names dispatch doc-edit after the token" "$refused_words"
pass kept-file "the refusal names the token first, then dispatch doc-edit"
want_unwritten "the save with neither a token nor --force"

run kept-file "save with --force alone" artifact --issue "$kept" --name plan.md \
  --path "$work/plan-5.md" --force
((kept_version += 1))
forced_token="$(sed -n 's/^Document token: //p' "$work/out")"
readonly forced_token
want_version "the save with --force alone wrote the next version"
want_comments "the three comments stand on their paragraphs after the save with --force"

run kept-file "comment on plan.md after the save" comment --issue "$kept" --artifact plan-md \
  --quote "Reminders stop at the third one." --body "Is the third one the last?"
want_refused "a save with the token from before a comment" 1 PRECONDITION_FAILED --name plan.md \
  --path "$work/plan-3.md" --precondition-json "$(base_token "$forced_token")"
want_version "the save with the token from before a comment wrote no version"
read_token kept-file "$kept" plan.md
save_plan 3 "$doc_token"
want_version "the same file with the token of a new read wrote the next version"

close_issue kept-file "$kept"
[[ "$driven" == all ]] || exit 0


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
pass base "the command's refusal names --precondition-json"

cli artifact --issue "$guard" --name guard.md --path "$work/base-four.md" --force \
  >"$work/out" 2>&1 ||
  fail base "a replacement naming no token" "the command exited non-zero: $(<"$work/out")"
pass base "a replacement naming no token exits 0"
read_token base "$guard" guard.md
[[ "$doc_token" != "$before_unguarded" ]] ||
  fail base "the replacement naming no token wrote its version" "the document token stayed $doc_token"
pass base "the replacement naming no token wrote its version"

send POST "/api/v1/issues/$guard/artifacts" \
  "$(document_body "$guard" guard.md "$work/base-five.md")"
want_status 201 base "the same replacement over the artifacts route"
pass base "the same replacement over the artifacts route is taken, 201"

read_token base "$guard" guard.md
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
