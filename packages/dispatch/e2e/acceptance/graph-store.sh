#!/usr/bin/env bash

# shellcheck disable=SC2016 # the single-quoted jq filters name jq variables, not shell ones
set -euo pipefail
set +x

usage() {
  cat >&2 <<'USAGE'
Usage: DATABASE_URL=postgres://user@127.0.0.1:5433/db FAKE_ENVOY_PORT=9023 \
         DISPATCH_URL=http://127.0.0.1:8777 DISPATCH_TOKEN=e2e-token PROJECT=CORE \
         [DEV_SIGNIN_LOGIN=alice] graph-store.sh
       (DISPATCH_TOKEN_FILE=<file holding the bearer> in place of DISPATCH_TOKEN; DATABASE_URL
       must name the database that server serves, on this machine, and FAKE_ENVOY_PORT the fake
       Envoy listener it delivers through. The server must have been started with a bus
       (DISPATCH_E2E_NATS_URLS, which e2e/run-server.sh hands the server as its NATS_URLS):
       without one the publisher writes no delivered_to tuple and the delivery checks here
       wait out their poll. The fake Envoy must hold that same bus, which the harness gives it
       from the same variable, to claim a role there, and the server must read the harness's
       fake broker, e2e/fake-broker.ts, to take the token of a session it proves a person's.)
USAGE
}

# shellcheck source-path=SCRIPTDIR source=lib.sh
. "$(dirname "${BASH_SOURCE[0]}")/lib.sh"
require_env DISPATCH_URL PROJECT DATABASE_URL FAKE_ENVOY_PORT
require_commands bun curl jq psql sleep
read_bearer

# shellcheck disable=SC2031 # the DISPATCH_URL lib.sh's `cli` exports is its own subshell's; this one is the caller's
readonly base="${DISPATCH_URL%/}"
base_host="${base#*://}"
readonly origin="${base%%://*}://${base_host%%/*}"
# shellcheck disable=SC2153 # these are the caller's inputs, checked by name above
readonly project="$PROJECT"
# shellcheck disable=SC2153 # DATABASE_URL is the caller's input, checked by name above
readonly database_url="$DATABASE_URL"
readonly envoy="http://127.0.0.1:$FAKE_ENVOY_PORT"
readonly person="${DEV_SIGNIN_LOGIN:-alice}"
twin="${person%?}$(printf '%s' "${person: -1}" | tr 'a-y' 'b-z')"
readonly twin
stamp="$(date +%s)-$$"
readonly stamp
session="graph-store-$stamp"
readonly session
loose_session="019a1c09-0000-7000-8000-$(printf '%012d' "$$")"
holder_session="019a1c09-1111-7000-8000-$(printf '%012d' "$$")"
second_holder_session="019a1c09-1112-7000-8000-$(printf '%012d' "$$")"
mentioned_session="019a1c09-6666-7000-8000-$(printf '%012d' "$$")"
stopped_session="019a1c09-7777-7000-8000-$(printf '%012d' "$$")"
answering_session="019a1c09-aaaa-7000-8000-$(printf '%012d' "$$")"
proved_session="019a1c09-9999-7000-8000-$(printf '%012d' "$$")"
readonly loose_session holder_session second_holder_session mentioned_session stopped_session \
  answering_session proved_session
readonly role="acceptance-$stamp"
readonly message_role="acceptance-message-$stamp"
broker_session="$(dirname "${BASH_SOURCE[0]}")/broker-session.ts"
readonly broker_session

umask 077
work="$(mktemp -d)"
readonly work
printf 'Authorization: Bearer %s\n' "$token" >"$work/auth"

key=""
message_key=""
fixture_saved=0
role_claimed=0
cleanup() {
  local code=$?
  if [[ "$fixture_saved" == 1 ]]; then
    curl -sS -o /dev/null -X PUT -H 'Content-Type: application/json' \
      --data-binary "@$work/sessions.json" "$envoy/__fixture/sessions" ||
      printf 'graph-store.sh: could not put the fake Envoy session fixture back\n' >&2
  fi
  if [[ "$role_claimed" == 1 ]]; then
    curl -sSf -o /dev/null -X DELETE "$envoy/__fixture/role-claims/$(q "$role")" ||
      printf 'graph-store.sh: could not release the claim of %s on the bus\n' "$role" >&2
  fi
  for issue in "$key" "$message_key"; do
    [[ -n "$issue" ]] || continue
    send PATCH "/api/v2/issues/$issue" \
      "$(jq -cn --arg s "$session" '{status: "done", actor: {kind: "session", id: $s}}')"
    [[ "$status" == 200 ]] ||
      printf 'graph-store.sh: could not close %s: HTTP %s\n' "$issue" "$status" >&2
  done
  rm -rf "$work"
  exit "$code"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

request() {
  local -a auth data=()
  case "$1" in
    person:*) auth=(-b "$work/jar.${1#person:}" -H "Origin: $origin") ;;
    token:*)
      printf 'Authorization: Bearer %s\n' "${1#token:}" >"$work/auth.token"
      auth=(-H "@$work/auth.token")
      ;;
    broker)
      status="$(bun "$broker_session" send "$work/broker.key" "$work/broker.token" "$2" "$base$3" \
        "$work/body" ${4+"$4"} 2>"$work/curl")" || status="broker-session.ts failed: $(<"$work/curl")"
      return
      ;;
    *) auth=(-H "@$work/auth") ;;
  esac
  [[ $# -lt 4 ]] || data=(-H 'Content-Type: application/json' --data-binary "$4")
  status="$(curl -sS -X "$2" -o "$work/body" -w '%{http_code}' "${auth[@]}" "${data[@]}" \
    "$base$3" 2>"$work/curl")" || status="curl failed: $(<"$work/curl")"
}

send() { request agent "$@"; }
get() { send GET "$1"; }

want_value() {
  query "$1" "$2" "$4"
  [[ "$answer" == "$3" ]] || fail "$1" "$2" "read '$answer', want '$3' (from: $4)"
  pass "$1" "$2"
}

readonly tuple_writer='coalesce(t.who, public.dispatch_event_actor(t.source_event))'

tuples_carry() {
  query "$1" "$2" "select count(*) || '|' || coalesce(string_agg(tuple || ': ' || concat_ws('; ',
             case when $tuple_writer is distinct from want_who then format('actor %s, want %s', $tuple_writer, want_who) end,
             case when not coalesce(caused, false) then format('event %s, want %s', source_event, cause) end,
             case when not coalesce(timely, false) then format('time %s, want %s', at, when_want) end),
           ' | ' order by tuple)
           filter (where $tuple_writer is distinct from want_who or not coalesce(caused, false)
                         or not coalesce(timely, false)), '')
     from ($3) t"
  [[ -z "${answer#*|}" ]] || fail "$1" "$2" "${answer#*|}"
  [[ "${answer%%|*}" != 0 ]] || fail "$1" "$2" "this run wrote no tuple of the kind it holds"
  pass "$1" "$2 (${answer%%|*} tuple(s))"
}

settles() {
  local section="$1" what="$2" want="$3" sql="$4" hint="${5:-}" waited=0
  while true; do
    query "$section" "$what" "$sql"
    [[ "$answer" != "$want" ]] || break
    [[ "$waited" -lt 60 ]] ||
      fail "$section" "$what" "read '$answer', want '$want' after 30 s (from: $sql)${hint:+. $hint}"
    sleep 0.5
    waited=$((waited + 1))
  done
  pass "$section" "$what"
}

sign_in() {
  curl -sS -o /dev/null -c "$work/jar.$1" "$base/auth/_dev/signin?login=$(q "$1")" 2>"$work/curl" ||
    fail setup "sign $1 in" "curl: $(<"$work/curl")"
  [[ -s "$work/jar.$1" ]] ||
    fail setup "sign $1 in" "the dev sign-in route left no cookie; this driver needs two people"
  pass setup "signed $1 in"
}

comment() {
  local section="$1" what="$2" as="$3" text="$4" mention="${5-}" payload
  if [[ "$as" == agent ]]; then
    payload="$(jq -cn --arg b "$text" --arg s "$session" --arg m "$mention" \
      '{body: $b, actor: {kind: "session", id: $s}}
       + (if $m == "" then {} else {mentions: [{target: $m}]} end)')"
  else
    payload="$(jq -cn --arg b "$text" --arg m "$mention" \
      '{body: $b} + (if $m == "" then {} else {mentions: [{target: $m}]} end)')"
  fi
  request "$as" POST "/api/v1/issues/$key/comments" "$payload"
  want_status 201 "$section" "$what"
  comment="$(jq -er '.id' "$work/body")" || fail "$section" "$what" "no comment id: $(body)"
  comment_at="$(jq -er '.created_at' "$work/body")" || fail "$section" "$what" "no created_at: $(body)"
  pass "$section" "$what ($comment)"
}

token_comment() {
  request "token:$3" POST "/api/v1/issues/$key/comments" \
    "$(jq -cn --arg b "$5" --arg s "$4" '{body: $b, actor: {kind: "session", id: $s}}')"
  want_status 201 "$1" "$2"
  comment="$(jq -er '.id' "$work/body")" || fail "$1" "$2" "no comment id: $(body)"
  pass "$1" "$2 ($comment)"
}

claim_role() {
  local code
  code="$(curl -sS -o "$work/claim.json" -w '%{http_code}' -X PUT \
    "$envoy/__fixture/role-claims/$(q "$role")" 2>"$work/curl")" ||
    fail "$1" "claim $role for $2 on the bus" "curl: $(<"$work/curl")"
  if [[ "$code" == 200 ]]; then role_claimed=1; fi
  jq -e --arg h "$2" --arg p "$3" '.holder == $h and .previous == $p' "$work/claim.json" >/dev/null ||
    fail "$1" "claim $role for $2 on the bus" "HTTP $code: $(head -c 300 "$work/claim.json")"
  pass "$1" "the fake Envoy claims $role for $2 on the bus${3:+, in place of $3}"
}

identities=(
  "$person|$person"
  "$(printf '%s' "$person" | tr '[:lower:]' '[:upper:]')|$person"
  "  $person  |$person"
  "$twin|$twin"
)
readonly identities
readonly proved_identity="$proved_session|$person"

loopback_database_url "$database_url" ||
  fail setup "DATABASE_URL names this machine" "the URL must name one loopback host with no connection override; this driver reads this pod's own test database, never a deployment's"
pass setup "DATABASE_URL names this machine"
[[ "$twin" != "$person" ]] ||
  fail setup "two logins differing by one character" "$person and $twin are one login"
sign_in "$person"
sign_in "$twin"

curl -sS -o "$work/sessions.json" "$envoy/v1/sessions" 2>"$work/curl" ||
  fail setup "read the listener's sessions" "curl: $(<"$work/curl")"
jq -e 'type == "array"' "$work/sessions.json" >/dev/null ||
  fail setup "read the listener's sessions" "$(head -c 300 "$work/sessions.json")"
fixture_saved=1
jq -c --arg loose "$loose_session" --arg mentioned "$mentioned_session" \
  --arg stopped "$stopped_session" --arg answering "$answering_session" \
  --arg holder "$holder_session" --arg second "$second_holder_session" --arg role "$role" \
  '[.[] | {session_id, title, dir, machine_id, host, roles, capabilities}]
   + [{session_id: $loose, title: "Acceptance loose", machine_id: "acceptance", roles: [],
       capabilities: ["aside", "btw", "steer"]},
      {session_id: $mentioned, title: "Acceptance mentioned", machine_id: "acceptance", roles: [],
       capabilities: ["aside", "btw", "steer"]},
      {session_id: $stopped, title: "Acceptance stopped", machine_id: "acceptance", roles: [],
       capabilities: ["aside", "btw", "steer"]},
      {session_id: $answering, title: "Acceptance answering", machine_id: "acceptance", roles: [],
       capabilities: ["aside", "btw", "steer"]},
      {session_id: $holder, title: "Acceptance holder", machine_id: "acceptance", roles: [$role],
       capabilities: ["aside", "btw", "steer"]},
      {session_id: $second, title: "Acceptance second holder", machine_id: "acceptance",
       roles: [$role], capabilities: ["aside", "btw", "steer"]}]' \
  "$work/sessions.json" >"$work/fixture.json" ||
  fail setup "build the session fixture" "$(head -c 300 "$work/sessions.json")"
curl -sS -o /dev/null -X PUT -H 'Content-Type: application/json' \
  --data-binary "@$work/fixture.json" "$envoy/__fixture/sessions" 2>"$work/curl" ||
  fail setup "seed the session fixture" "curl: $(<"$work/curl")"
curl -sS -o "$work/stopped.json" -X PATCH -H 'Content-Type: application/json' \
  --data-binary '{"stopped": true}' "$envoy/__fixture/sessions/$stopped_session" 2>"$work/curl" ||
  fail setup "stop $stopped_session in the session fixture" "curl: $(<"$work/curl")"
jq -e '.stopped == true and .live == false' "$work/stopped.json" >/dev/null ||
  fail setup "stop $stopped_session in the session fixture" "$(head -c 300 "$work/stopped.json")"
curl -sS -o "$work/answering.json" -X PATCH -H 'Content-Type: application/json' \
  --data-binary '{"send_status": 404}' "$envoy/__fixture/sessions/$answering_session" 2>"$work/curl" ||
  fail setup "refuse every send to $answering_session" "curl: $(<"$work/curl")"
jq -e '.send_status == 404 and .live == true' "$work/answering.json" >/dev/null ||
  fail setup "refuse every send to $answering_session" "$(head -c 300 "$work/answering.json")"
pass setup "the listener holds $loose_session and $mentioned_session (no role), $stopped_session (no role, stopped), $answering_session (no role, every send refused), and $holder_session and $second_holder_session (role $role)"

send POST "/api/v2/issues" "$(jq -cn --arg p "$project" --arg s "$session" \
  '{project: $p, title: "Person and agent graph check", spec: "What the store holds of people and agents.", actor: {kind: "session", id: $s}}')"
want_status 201 setup "create the issue"
key="$(jq -er '.key' "$work/body")" || fail setup "create the issue" "no key: $(body)"
pass setup "created $key in $project"

comment G1 "$person writes a comment" "person:$person" "A note $person wrote in $key."
readonly person_comment="$comment"
readonly person_comment_at="$comment_at"
request "person:$person" GET "/api/v2/nodes?person=$(q "$person")"
want_status 200 G1 "read $person's page"
expect G1 "the page holds the comment $person wrote" \
  "[{\"id\":\"$person_comment\",\"kind\":\"comment\",\"relations\":[\"authored_by\"]}]" \
  --arg id "$person_comment" '[.items[] | select(.id == $id) | {id, kind, relations}]'
expect G1 "the row carries the time the record holds" "\"$person_comment_at\"" \
  --arg id "$person_comment" '.items[] | select(.id == $id) | .created_at'
expect G1 "the row opens the comment in its thread" "\"/issues/$key/comments/$person_comment\"" \
  --arg id "$person_comment" '.items[] | select(.id == $id) | .href'

want_value G1 "the authored_by tuple carries the record's time, actor and causing write" "true|true|true" \
  "select (t.at = c.created_at)::text || '|' || ($tuple_writer = c.author)::text || '|'
          || (t.source_event = e.id)::text
   from graph_tuples t
   join comments c on c.id::text = t.from_id
   join events e on e.type = 'comment.created' and e.payload->>'id' = c.id::text
   where t.from_kind = 'comment' and t.from_id = '$person_comment' and t.kind = 'authored_by'"
want_value G1 "the author is the person node, not a session" "person|$person" \
  "select to_kind || '|' || to_id from graph_tuples
   where from_kind = 'comment' and from_id = '$person_comment' and kind = 'authored_by'"

comment G2 "a session writes a comment" agent "A note the $session session wrote."
readonly session_comment="$comment"
want_value G2 "the session's comment is authored by its session node" "session|$session" \
  "select to_kind || '|' || to_id from graph_tuples
   where from_kind = 'comment' and from_id = '$session_comment' and kind = 'authored_by'"
request "person:$person" GET "/api/v2/nodes?person=$(q "$person")"
want_status 200 G2 "read $person's page again"
expect G2 "the session's comment is on no person's page" "0" \
  --arg id "$session_comment" '[.items[] | select(.id == $id)] | length'

comment G3 "$twin writes a comment" "person:$twin" "A note $twin wrote in $key."
readonly twin_comment_own="$comment"
for row in "${identities[@]}"; do
  spelling="${row%%|*}"
  expected="${row##*|}"
  request "person:$person" GET "/api/v2/nodes?person=$(q "$spelling")"
  want_status 200 G3 "read the page of '$spelling'"
  expected_comment="$person_comment"
  [[ "$expected" == "$person" ]] || expected_comment="$twin_comment_own"
  expect G3 "'$spelling' resolves to $expected" "[\"$expected_comment\"]" \
    --arg a "$person_comment" --arg b "$twin_comment_own" '[.items[].id | select(. == $a or . == $b)]'
done
want_value G3 "one person node answers every spelling of $person" 1 \
  "select count(*) from graph_nodes where kind = 'person' and id = '$person'"
want_value G3 "two logins differing by one character are two person nodes" 2 \
  "select count(*) from graph_nodes where kind = 'person' and id in ('$person', '$twin')"
request "person:$person" GET "/api/v2/nodes?person=$(q "$twin")"
want_status 200 G3 "read $twin's page"
expect G3 "what $person wrote is on no page of $twin's" "0" \
  --arg id "$person_comment" '[.items[] | select(.id == $id)] | length'
expect G3 "$twin's page holds what $twin wrote" "1" \
  --arg id "$twin_comment_own" '[.items[] | select(.id == $id)] | length'
request "person:$person" GET "/api/v2/nodes?person=$(q "$person")"
want_status 200 G3 "read $person's page beside it"
expect G3 "what $twin wrote is on no page of $person's" "0" \
  --arg id "$twin_comment_own" '[.items[] | select(.id == $id)] | length'
request "person:$person" GET "/api/v2/nodes?person=$(q "nobody-$stamp")"
want_status 200 G3 "read the page of a login the store holds no person node for"
expect G3 "a login the store holds no person node for answers an empty page" '{"items":[],"total":0}' \
  '{items, total}'

query G4 "read the actor id the record stored" \
  "select author->>'id' from comments where id = '$person_comment'"
readonly raw_actor="$answer"
[[ -n "$raw_actor" ]] || fail G4 "read the actor id the record stored" "the record names no actor"
request "person:$person" GET "/api/v2/nodes?person=$(q "$raw_actor")"
want_status 200 G4 "read the page of the raw actor id '$raw_actor'"
expect G4 "the raw actor id '$raw_actor' resolves to $person" "[\"$person_comment\"]" \
  --arg a "$person_comment" --arg b "$twin_comment_own" '[.items[].id | select(. == $a or . == $b)]'

comment G5 "a comment that reaches nobody" agent "A note nobody is told about."
readonly quiet_comment="$comment"

request "person:$person" PATCH "/api/v2/issues/$key" \
  "$(jq -cn --arg r "session:$loose_session" '{route: $r}')"
want_status 200 G5 "route the issue to the session that claims no role"
comment G5 "a comment on the routed issue" "person:$person" \
  "A note for whoever holds this issue's route."
readonly loose_comment="$comment"
settles G5 "the store holds one delivered_to tuple of it" 1 \
  "select count(*) from graph_tuples where from_kind = 'comment' and from_id = '$loose_comment'
     and kind = 'delivered_to' and to_kind = 'session' and to_id = '$loose_session' and asserted" \
  "A zero here is the bus before it is the store: the publisher writes this tuple only for a
     batch it delivered. Read the server's log for 'no NATS client' or 'jetstream not enabled',
     and start the server with DISPATCH_E2E_NATS_URLS naming a bus that holds ENVOY_NOTIFICATIONS:
     natsd -envoy-stream once it logs that it provisioned the stream, or a shared listener's bus
     once that listener's /readyz answers 200"
want_value G5 "the comment that reached nobody has no delivered_to tuple" 0 \
  "select count(*) from graph_tuples where from_kind = 'comment' and from_id = '$quiet_comment'
     and kind = 'delivered_to'"
want_value G5 "the delivery reached that session alone" 1 \
  "select count(*) from graph_tuples where from_kind = 'comment' and from_id = '$loose_comment'
     and kind = 'delivered_to'"
want_value G5 "the tuple's time and causing write are the record's" "true|true" \
  "select (t.at >= c.created_at)::text || '|' || (t.source_event = e.id)::text
   from graph_tuples t
   join comments c on c.id::text = t.from_id
   join events e on e.type = 'comment.created' and e.payload->>'id' = c.id::text
   where t.from_kind = 'comment' and t.from_id = '$loose_comment' and t.kind = 'delivered_to'"

comment G5 "a comment mentioning a session that claimed no role" agent \
  "A mention for a session with no role." "session:$mentioned_session"
readonly mention_comment="$comment"
settles G5 "the mention's attempt settles sent" "sent" \
  "select coalesce(max(state), 'none') from comment_deliveries where comment_id = '$mention_comment'"
settles G5 "the session that claimed no role carries its own page" 1 \
  "select count(*) from graph_nodes where kind = 'page' and id = 'session/$mentioned_session' and state = 'live'"
want_value G5 "the mentioned session is a node" 1 \
  "select count(*) from graph_nodes where kind = 'session' and id = '$mentioned_session' and state = 'live'"
want_value G5 "its page hangs under the session" 1 \
  "select count(*) from graph_tuples where from_kind = 'page' and from_id = 'session/$mentioned_session'
     and kind = 'part_of' and to_kind = 'session' and to_id = '$mentioned_session' and asserted"
want_value G5 "a session that claimed no role is part_of no role" 0 \
  "select count(*) from graph_tuples where from_kind = 'session' and from_id = '$mentioned_session'
     and kind = 'part_of'"
want_value G5 "the mention's delivery is a delivered_to tuple into that session" 1 \
  "select count(*) from graph_tuples where from_kind = 'comment' and from_id = '$mention_comment'
     and kind = 'delivered_to' and to_kind = 'session' and to_id = '$mentioned_session' and asserted"

comment G5 "a comment mentioning a session the listener holds stopped" "person:$person" \
  "A mention for a session that is not running." "session:$stopped_session"
readonly queued_comment="$comment"
settles G5 "the mention's attempt settles queued against the stopped session" "queued|$stopped_session" \
  "select coalesce(max(state || '|' || coalesce(session_id, '')), 'none') from comment_deliveries
   where comment_id = '$queued_comment'"
settles G5 "the comment states one delivered_to tuple into the stopped session" 1 \
  "select count(*) from graph_tuples where from_kind = 'comment' and from_id = '$queued_comment'
     and kind = 'delivered_to' and to_kind = 'session' and to_id = '$stopped_session' and asserted"
want_value G5 "the stopped session is a node" 1 \
  "select count(*) from graph_nodes where kind = 'session' and id = '$stopped_session' and state = 'live'"
request "person:$person" GET "/api/v2/nodes?person=$(q "$person")"
want_status 200 G5 "read $person's page after the queued delivery"
expect G5 "a delivery to a session no credential proved is on no person's page as received" \
  '["authored_by"]' --arg id "$queued_comment" '.items[] | select(.id == $id) | .relations'

query G5 "count this run's sent and queued attempts" \
  "select count(*) filter (where d.state = 'sent') || '|' || count(*) filter (where d.state = 'queued')
   from comment_deliveries d join comments c on c.id = d.comment_id
   where c.issue_key = '$key'"
sent_here="${answer%|*}"
queued_here="${answer#*|}"
[[ "$sent_here" -ge 1 && "$queued_here" -ge 1 ]] ||
  fail G5 "this run's issue holds a sent attempt and a queued one" \
    "read $sent_here sent and $queued_here queued attempt(s) on $key"
query G5 "count the sessions a sent or queued attempt reached" \
  "select count(distinct session_id) from comment_deliveries
   where state in ('sent', 'queued') and coalesce(session_id, '') <> ''"
taken_sessions="$answer"
want_value G5 "every session a sent or queued attempt reached is a node ($taken_sessions session(s); $sent_here sent and $queued_here queued attempt(s) on $key)" 0 \
  "select count(distinct d.session_id) from comment_deliveries d
   where d.state in ('sent', 'queued') and coalesce(d.session_id, '') <> ''
     and not exists (select 1 from graph_nodes n
                     where n.kind = 'session' and n.id = d.session_id and n.state = 'live')"
want_value G5 "a session no projected row names is no node of this writer's" 0 \
  "select count(*) from graph_nodes where kind = 'session' and id = '$loose_session'"

request "person:$person" POST "/api/v2/me/agent-tokens" \
  "$(jq -cn --arg n "graph-store $stamp" '{name: $n}')"
want_status 201 G6 "mint a personal token for $person"
person_token="$(jq -er '.token' "$work/body")" || fail G6 "mint a personal token" "no token: $(body)"
claimed_session="019a1c09-2222-7000-8000-$(printf '%012d' "$$")"
readonly claimed_session
token_comment G6 "a personal token writes, naming a session it claims" \
  "$person_token" "$claimed_session" "A note a personal token wrote for $person."
readonly claimed_comment="$comment"
want_value G6 "the claimed session is the author" "session|$claimed_session" \
  "select to_kind || '|' || to_id from graph_tuples
   where from_kind = 'comment' and from_id = '$claimed_comment' and kind = 'authored_by'"
want_value G6 "a session an actor merely claims is nobody's" 0 \
  "select count(*) from graph_tuples where from_kind = 'session' and from_id = '$claimed_session'
     and kind = 'alias_of'"
request "person:$person" GET "/api/v2/nodes?person=$(q "$person")"
want_status 200 G6 "read $person's page after the token's write"
expect G6 "what that token wrote is on no person's page" "0" \
  --arg id "$claimed_comment" '[.items[] | select(.id == $id)] | length'

request "person:$twin" POST "/api/v2/me/agent-tokens" \
  "$(jq -cn --arg n "graph-store twin $stamp" '{name: $n}')"
want_status 201 G7 "mint a personal token for $twin"
twin_token="$(jq -er '.token' "$work/body")" || fail G7 "mint a personal token" "no token: $(body)"
twin_session="019a1c09-3333-7000-8000-$(printf '%012d' "$$")"
readonly twin_session
token_comment G7 "$twin's token writes" "$twin_token" "$twin_session" \
  "A note $twin's own token wrote."
readonly twin_comment="$comment"
want_value G7 "the two tokens' writes are two sessions, not one" 2 \
  "select count(distinct t.to_id) from graph_tuples t
   where t.kind = 'authored_by' and t.from_kind = 'comment'
     and t.from_id in ('$claimed_comment', '$twin_comment')"
want_value G7 "the owner of each token is on neither write's authored_by tuple" 0 \
  "select count(*) from graph_tuples where kind = 'authored_by' and to_kind = 'person'
     and from_id in ('$claimed_comment', '$twin_comment')"
request "person:$twin" GET "/api/v2/nodes?person=$(q "$twin")"
want_status 200 G7 "read $twin's page"
expect G7 "what $person's token wrote reaches no page of $twin's" "0" \
  --arg id "$claimed_comment" '[.items[] | select(.id == $id)] | length'
for row in "$person_token|$person|$claimed_comment" "$twin_token|$twin|$twin_comment"; do
  held_token="${row%%|*}"
  written="${row##*|}"
  expected="${row#*|}"
  expected="${expected%|*}"
  request "token:$held_token" GET "/api/v1/whoami"
  want_status 200 G7 "read who the server takes $expected's token for"
  expect G7 "$expected's token resolves to $expected" "\"$expected\"" '.owner'
  want_value G7 "the write $expected's token made records $expected as its owner" "$expected|$expected" \
    "select ($tuple_writer->>'owner') || '|' || (c.author->>'owner') from graph_tuples t
     join comments c on c.id::text = t.from_id
     where t.from_kind = 'comment' and t.from_id = '$written' and t.kind = 'authored_by'"
done
want_value G7 "the two tokens answer two people, and each is a person node" "2|2" \
  "select count(distinct $tuple_writer->>'owner') || '|' || count(distinct n.id) from graph_tuples t
   left join graph_nodes n on n.kind = 'person' and n.id = $tuple_writer->>'owner'
   where t.kind = 'authored_by' and t.from_kind = 'comment'
     and t.from_id in ('$claimed_comment', '$twin_comment')"

dead_session="019a1c09-4444-7000-8000-$(printf '%012d' "$$")"
readonly dead_session
comment G8 "a comment mentioning a session the listener does not hold" agent \
  "A mention nobody can take." "session:$dead_session"
readonly failed_comment="$comment"
settles G8 "the attempt settles failed" "failed" \
  "select coalesce(max(state), 'none') from comment_deliveries where comment_id = '$failed_comment'"
want_value G8 "a failed attempt earns no tuple" 0 \
  "select count(*) from graph_tuples where from_kind = 'comment' and from_id = '$failed_comment'
     and kind = 'delivered_to' and to_id = '$dead_session'"
want_value G8 "no delivered_to tuple stands on an attempt the listener did not take" 0 \
  "select count(*) from graph_tuples t
   where t.kind = 'delivered_to' and t.to_kind = 'session'
     and exists (select 1 from comment_deliveries d
                 where d.comment_id::text = t.from_id and d.session_id = t.to_id)
     and not exists (select 1 from comment_deliveries d
                     where d.comment_id::text = t.from_id and d.session_id = t.to_id
                       and d.state in ('sent', 'queued'))"
want_value G8 "a failed attempt earns no node" 0 \
  "select count(*) from graph_nodes where kind = 'session' and id = '$dead_session'"

claim_role G9 "$holder_session" ""
request "person:$person" PATCH "/api/v2/issues/$key" \
  "$(jq -cn --arg r "role:$role" '{route: $r}')"
want_status 200 G9 "route the issue to the role"
query G9 "read the event that routed $key to the role" \
  "select coalesce(max(id), 0) from events where issue_key = '$key' and type = 'issue.updated'
     and payload->>'route' = 'role:$role'"
readonly role_route_event="$answer"
[[ "$role_route_event" != 0 ]] ||
  fail G9 "read the event that routed $key to the role" "no issue.updated event routes it to role:$role"
comment G9 "a comment on the issue the role holds" "person:$person" \
  "A note for whoever holds $role."
readonly role_comment="$comment"
settles G9 "the delivery ends at the role node" "role|$role" \
  "select coalesce(max(to_kind || '|' || to_id), 'none') from graph_tuples
   where from_kind = 'comment' and from_id = '$role_comment' and kind = 'delivered_to'"
want_value G9 "the delivery reached no person and no session" 1 \
  "select count(*) from graph_tuples where from_kind = 'comment' and from_id = '$role_comment'
     and kind = 'delivered_to'"
want_value G9 "the role is held by the session the claim names, from the write that routed the issue" \
  "true|session|$holder_session|$role_route_event" \
  "select string_agg(asserted || '|' || to_kind || '|' || to_id || '|' || source_event, ' ' order by seq)
   from graph_tuples where from_kind = 'role' and from_id = '$role' and kind = 'held_by'"
want_value G9 "the holder is part_of the role it claimed, from that same write" \
  "true|$role_route_event" \
  "select string_agg(asserted || '|' || source_event, ' ' order by seq) from graph_tuples
   where from_kind = 'session' and from_id = '$holder_session' and kind = 'part_of'
     and to_kind = 'role' and to_id = '$role'"
want_value G9 "a session holding a role is no node and carries no page of its own" 0 \
  "select count(*) from graph_nodes
   where (kind = 'session' and id = '$holder_session') or (kind = 'page' and id = 'session/$holder_session')"
want_value G9 "the role's page hangs under the role" 1 \
  "select count(*) from graph_tuples where from_kind = 'page' and from_id = 'role/$role'
     and kind = 'part_of' and to_kind = 'role' and to_id = '$role' and asserted"
want_value G9 "the role and its page are nodes" 2 \
  "select count(*) from graph_nodes
   where (kind = 'role' and id = '$role') or (kind = 'page' and id = 'role/$role')"
request "person:$person" GET "/api/v2/nodes?person=$(q "$person")"
want_status 200 G9 "read $person's page after the role delivery"
expect G9 "a delivery to a role is on no person's page as received" '["authored_by"]' \
  --arg id "$role_comment" '.items[] | select(.id == $id) | .relations'

curl -sS -o "$work/first-holder.json" -X PATCH -H 'Content-Type: application/json' \
  --data-binary '{"live": false}' "$envoy/__fixture/sessions/$holder_session" 2>"$work/curl" ||
  fail G9 "take $holder_session off the listener's live sessions" "curl: $(<"$work/curl")"
jq -e '.live == false' "$work/first-holder.json" >/dev/null ||
  fail G9 "take $holder_session off the listener's live sessions" "$(head -c 300 "$work/first-holder.json")"
claim_role G9 "$second_holder_session" "$holder_session"
comment G9 "a comment the role's second holder is forwarded" "person:$person" \
  "Another note for whoever holds $role."
readonly second_role_comment="$comment"
settles G9 "the second delivery ends at the role node" "role|$role" \
  "select coalesce(max(to_kind || '|' || to_id), 'none') from graph_tuples
   where from_kind = 'comment' and from_id = '$second_role_comment' and kind = 'delivered_to'"
query G9 "read the second comment's event" \
  "select coalesce(max(id), 0) from events where type = 'comment.created' and payload->>'id' = '$second_role_comment'"
readonly second_role_event="$answer"
want_value G9 "the first claim, its retraction and the second claim stand in the history, in that order" \
  "true|session|$holder_session|$role_route_event false|session|$holder_session|$second_role_event true|session|$second_holder_session|$second_role_event" \
  "select string_agg(asserted || '|' || to_kind || '|' || to_id || '|' || source_event, ' ' order by seq)
   from graph_tuples where from_kind = 'role' and from_id = '$role' and kind = 'held_by'"
want_value G9 "the role's current holder is the second" "$second_holder_session" \
  "select coalesce(string_agg(to_id, ' '), '') from (
     select distinct on (to_kind, to_id) to_id, asserted from graph_tuples
     where from_kind = 'role' and from_id = '$role' and kind = 'held_by'
     order by to_kind, to_id, seq desc) latest
   where asserted"
want_value G9 "the second holder is part_of the role, from the forward that resolved it" \
  "true|$second_role_event" \
  "select string_agg(asserted || '|' || source_event, ' ' order by seq) from graph_tuples
   where from_kind = 'session' and from_id = '$second_holder_session' and kind = 'part_of'
     and to_kind = 'role' and to_id = '$role'"
want_value G9 "the first holder's part_of stands after its claim ended" "true|$role_route_event" \
  "select string_agg(asserted || '|' || source_event, ' ' order by seq) from graph_tuples
   where from_kind = 'session' and from_id = '$holder_session' and kind = 'part_of'
     and to_kind = 'role' and to_id = '$role'"

send POST "/api/v2/issues" "$(jq -cn --arg p "$project" --arg s "$session" \
  '{project: $p, title: "A message on a role-routed issue", spec: "What a message earns in the store.", actor: {kind: "session", id: $s}}')"
want_status 201 G10 "create the issue the message is posted on"
message_key="$(jq -er '.key' "$work/body")" || fail G10 "create the issue the message is posted on" "no key: $(body)"
send PATCH "/api/v2/issues/$message_key" \
  "$(jq -cn --arg r "role:$message_role" --arg s "$session" '{route: $r, actor: {kind: "session", id: $s}}')"
want_status 200 G10 "route $message_key to a role only the message reaches"
query G10 "read the event that routed $message_key" \
  "select coalesce(max(id), 0) from events where issue_key = '$message_key' and type = 'issue.updated'
     and payload->>'route' = 'role:$message_role'"
readonly route_event="$answer"
[[ "$route_event" != 0 ]] || fail G10 "read the event that routed $message_key" "no issue.updated event routes it to role:$message_role"
request "person:$person" POST "/api/v1/issues/$message_key/messages" \
  "$(jq -cn --arg b "A message for whoever holds $message_role." '{body: $b}')"
want_status 201 G10 "post a message on $message_key"
message="$(jq -er '.id' "$work/body")" || fail G10 "post a message on $message_key" "no message id: $(body)"
readonly message
query G10 "read the message's event" \
  "select coalesce(max(id), 0) from events where type = 'comment.created' and payload->>'id' = '$message'"
readonly message_event="$answer"
[[ "$message_event" != 0 ]] || fail G10 "read the message's event" "no comment.created event names $message"
pass G10 "posted message $message (event $message_event) on $message_key, routed by event $route_event"
role_reached() {
  printf '%s' "($1 && array['notifications.role.' || $2, 'notifications.role._.' || $2])"
}
settles G10 "the outbox delivered the message to the role" "true" \
  "select coalesce((select (published_at is not null
                            and $(role_reached published_destinations "'$message_role'"))::text
                     from event_delivery where id = $message_event), 'none')"
want_value G10 "the role and its page are nodes, made by the write that routed the issue" 2 \
  "select count(*) from graph_nodes
   where ((kind = 'role' and id = '$message_role') or (kind = 'page' and id = 'role/$message_role'))
     and state = 'live' and source_event = $route_event"
want_value G10 "the role's page hangs under the role" 1 \
  "select count(*) from graph_tuples where from_kind = 'page' and from_id = 'role/$message_role'
     and kind = 'part_of' and to_kind = 'role' and to_id = '$message_role' and asserted
     and source_event = $route_event"
query G10 "count the tuples the route's event caused" \
  "select count(*) from graph_tuples where source_event = $route_event"
[[ "$answer" -gt 0 ]] ||
  fail G10 "the route's event caused the role's tuples" "no tuple names event $route_event as its cause"
route_caused="$answer"
want_value G10 "the message is one node, a comment of $project, live, made by its own write" \
  "comment|$project|-|live|$message_event" \
  "select string_agg(concat_ws('|', kind, project_key, coalesce(array_to_string(parties, ' '), '-'), state, source_event), ' ')
   from graph_nodes where id = '$message'"
want_value G10 "the message's event caused its node, the node's visibility, state and project, its author and its delivery, and nothing else (the route's caused $route_caused tuple(s))" \
  "1|0|authored_by person:$person delivered_to role:$message_role project value:$project state value:live visibility value:project" \
  "select (select count(*) from graph_nodes where source_event = $message_event) || '|'
          || (select count(*) from graph_tuples where source_event = $message_event
                and not (from_kind = 'comment' and from_id = '$message' and asserted)) || '|'
          || (select coalesce(string_agg(kind || ' ' || to_kind || ':' || to_id, ' ' order by kind, to_kind, to_id), 'none')
              from graph_tuples where source_event = $message_event
                and from_kind = 'comment' and from_id = '$message' and asserted)"
query G10 "read the tuples that stand on the comment G9 delivered" \
  "select coalesce(string_agg(from_kind || ' ' || kind || ' ' || to_kind, ', ' order by from_kind, kind, to_kind), '')
   from graph_tuples where from_id = '$role_comment' or to_id = '$role_comment'"
[[ -n "$answer" ]] ||
  fail G10 "the comment G9 delivered stands in tuples" "no tuple names $role_comment"
comment_tuples="$answer"
want_value G10 "the message stands in the tuples the comment G9 delivered stands in, and in no other" "$comment_tuples" \
  "select coalesce(string_agg(from_kind || ' ' || kind || ' ' || to_kind, ', ' order by from_kind, kind, to_kind), '')
   from graph_tuples where from_id = '$message' or to_id = '$message'"

send POST "/api/v1/issues/$key/asks" "$(jq -cn --arg s "$session" \
  '{question: "Which sessions does the store hold?", actor: {kind: "session", id: $s}}')"
want_status 201 G11 "open an ask"
ask="$(jq -er '.id' "$work/body")" || fail G11 "open an ask" "no ask id: $(body)"
followed_session="019a1c09-8888-7000-8000-$(printf '%012d' "$$")"
unseen_session="019a1c09-5555-7000-8000-$(printf '%012d' "$$")"
readonly followed_session unseen_session
for follower in "$session" "$followed_session"; do
  request "person:$person" PUT "/api/v1/asks/$ask/followers/$follower"
  [[ "$status" == 200 || "$status" == 201 || "$status" == 204 ]] ||
    fail G11 "follow the ask as $follower" "HTTP $status: $(body)"
done
pass G11 "both sessions follow the ask"
want_value G11 "the store holds a node of the session that wrote" 1 \
  "select count(*) from graph_nodes where kind = 'session' and id = '$session'"
want_value G11 "the store holds a node of the session that only follows" 1 \
  "select count(*) from graph_nodes where kind = 'session' and id = '$followed_session'"
query G11 "write a follower row as the release before the store writes one" \
  "insert into ask_followers (ask_id, session_id) values ('$ask', '$unseen_session')"
want_value G11 "the store holds no node of the session it never recorded" 0 \
  "select count(*) from graph_nodes where kind = 'session' and id = '$unseen_session'"
get "/api/v1/references?from=$(q "dispatch://$key/ask/$ask")&kind=followed_by"
want_status 200 G11 "read the ask's followers through the graph"
for recorded in "$session" "$followed_session"; do
  expect G11 "the recorded session $recorded answers a node" "[\"$recorded\"]" \
    --arg id "$recorded" '[.edges[] | select(.node.id == $id) | .node.id]'
done
expect G11 "a session the store never recorded answers no node at all" "[]" \
  --arg id "$unseen_session" '[.edges[] | select(.node.id == $id) | .node.id]'
want_value G11 "the read wrote no node" 0 \
  "select count(*) from graph_nodes where kind = 'session' and id = '$unseen_session'"
query G11 "remove the row written as the release before the store writes one" \
  "delete from ask_followers where ask_id = '$ask' and session_id = '$unseen_session'"
want_value G11 "the row the release before the store wrote is gone" 0 \
  "select count(*) from ask_followers where ask_id = '$ask' and session_id = '$unseen_session'"

comment G12 "a comment mentioning a session whose every send the listener refuses" agent \
  "A mention the listener will not carry." "session:$answering_session"
readonly unanswered_comment="$comment"
settles G12 "the mention's attempt settles failed against that session" "failed|$answering_session" \
  "select coalesce(max(state || '|' || coalesce(session_id, '')), 'none') from comment_deliveries
   where comment_id = '$unanswered_comment'"
want_value G12 "the failed attempt earns its session no node before the answer" 0 \
  "select count(*) from graph_nodes where kind = 'session' and id = '$answering_session'"
query G12 "read the failed attempt's number" \
  "select max(attempt) from comment_deliveries where comment_id = '$unanswered_comment'"
readonly answered_attempt="$answer"
want_value G12 "the failed attempt earns no tuple" 0 \
  "select count(*) from graph_tuples where from_kind = 'comment' and from_id = '$unanswered_comment'
     and kind = 'delivered_to'"
send POST "/api/v1/comments/$unanswered_comment/reply" \
  "$(jq -cn --arg s "$answering_session" --argjson a "$answered_attempt" \
    '{body: "The answer to a mention the listener never carried.", attempt: $a, actor: {kind: "session", id: $s}}')"
want_status 201 G12 "the session answers the attempt the listener had not taken"
reply="$(jq -er '.id' "$work/body")" || fail G12 "the session answers the attempt" "no reply id: $(body)"
readonly reply
pass G12 "$answering_session answers attempt $answered_attempt with the reply $reply"
want_value G12 "the answer reads the attempt sent, answered by the reply" "sent|$reply" \
  "select state || '|' || coalesce(reply_id::text, '') from comment_deliveries
   where comment_id = '$unanswered_comment' and attempt = $answered_attempt"
query G12 "read the reply's event" \
  "select coalesce(max(id), 0) from events where type = 'comment.answered' and payload->>'id' = '$reply'"
readonly reply_event="$answer"
[[ "$reply_event" != 0 ]] || fail G12 "read the reply's event" "no comment.answered event names $reply"
want_value G12 "the reply is authored by the answering session, under the comment.answered event that stored it" \
  "session|$answering_session|$reply_event" \
  "select string_agg(to_kind || '|' || to_id || '|' || source_event, ' ') from graph_tuples
   where from_kind = 'comment' and from_id = '$reply' and kind = 'authored_by'"
want_value G12 "the answer states the comment delivered to the answering session, by that session under its comment.answered event" \
  "session|$answering_session|$reply_event" \
  "select string_agg(($tuple_writer->>'kind') || '|' || ($tuple_writer->>'id') || '|' || source_event, ' ') from graph_tuples t
   where from_kind = 'comment' and from_id = '$unanswered_comment' and kind = 'delivered_to'
     and to_kind = 'session' and to_id = '$answering_session' and asserted"

bun "$broker_session" mint "$work/broker.key" "$proved_session" "$person" "$project" \
  >"$work/broker.token" 2>"$work/curl" ||
  fail G13 "mint a token of the fake broker for $proved_session" "$(<"$work/curl")"
pass G13 "minted a token of the fake broker naming $proved_session, acting for $person"
proved_spelling="${proved_identity%%|*}"
proved_person="${proved_identity##*|}"
request broker GET "/api/v1/whoami"
want_status 200 G13 "read who the server takes the proved session's credential for"
expect G13 "the credential is the session '$proved_spelling', acting for $proved_person" \
  "{\"owner\":\"$proved_person\",\"session\":\"$proved_spelling\"}" '{owner, session}'
comment G13 "the proved session writes a comment" broker "A note the session the broker proved wrote."
readonly proved_comment="$comment"
want_value G13 "the comment is authored by the proved session, not by its person" "session|$proved_spelling" \
  "select string_agg(to_kind || '|' || to_id, ' ') from graph_tuples
   where from_kind = 'comment' and from_id = '$proved_comment' and kind = 'authored_by'"
want_value G13 "'$proved_spelling' is an alias of $proved_person" "person|$proved_person" \
  "select string_agg(to_kind || '|' || to_id, ' ') from graph_tuples
   where from_kind = 'session' and from_id = '$proved_spelling' and kind = 'alias_of' and asserted"
want_value G13 "one person node answers the person the alias names" 1 \
  "select count(*) from graph_nodes where kind = 'person' and id = '$proved_person'"
request "person:$person" GET "/api/v2/nodes?person=$(q "$person")"
want_status 200 G13 "read $person's page after the proved session's write"
expect G13 "what the proved session wrote stays that session's and is on no person's page" "0" \
  --arg id "$proved_comment" '[.items[] | select(.id == $id)] | length'

readonly outbox_writer='{"kind": "system", "id": "dispatch-outbox"}'
run_sessions=("$session" "$loose_session" "$holder_session" "$second_holder_session"
  "$mentioned_session" "$stopped_session" "$answering_session" "$proved_session"
  "$claimed_session" "$twin_session" "$dead_session" "$followed_session" "$unseen_session")
sessions_sql="$(printf "'%s'," "${run_sessions[@]}")"
readonly sessions_sql="${sessions_sql%,}"
roles_sql="$(printf "'%s'," "$role" "$message_role")"
readonly roles_sql="${roles_sql%,}"
pages_sql="$(printf "'session/%s'," "${run_sessions[@]}")$(printf "'role/%s'," "$role" "$message_role")"
readonly pages_sql="${pages_sql%,}"
readonly persons_sql="'$person', '$twin'"
readonly issues_sql="'$key', '$message_key'"
readonly run_nodes="((t.from_kind = 'comment'
      and t.from_id in (select id::text from comments where issue_key in ($issues_sql)))
   or (t.from_kind = 'person' and t.from_id in ($persons_sql))
   or (t.from_kind = 'session' and t.from_id in ($sessions_sql))
   or (t.from_kind = 'role' and t.from_id in ($roles_sql))
   or (t.from_kind = 'page' and t.from_id in ($pages_sql)))"

first_naming() {
  printf '%s' "(select min(n.id) from event_delivery n
     where $(role_reached n.published_destinations "$1")
        or (n.type in ('issue.created', 'issue.updated', 'issue.closed')
            and n.payload->>'route' = 'role:' || $1)
        or (n.type = 'comment.created'
            and n.payload->'mentions' @> jsonb_build_array(jsonb_build_object('target', 'role:' || $1))))"
}
first_routed() {
  printf '%s' "($(role_reached "$1.published_destinations" "$2")
     and not exists (select 1 from event_delivery n
                     where n.id < $1.id and n.published_at = $1.published_at
                       and $(role_reached n.published_destinations "$2")))"
}
session_reached() {
  printf '%s' "(('notifications.agent.' || $2) = any($1.published_destinations)
     or exists (select 1 from unnest($1.published_destinations) reached (topic)
                where topic like 'notifications.dispatch.agent.%' and split_part(topic, '.', 5) = $2))"
}

taken_receipt() {
  printf '%s' "($1.type = 'comment.delivery' and btrim($1.payload->>'session_id') = $2
     and $1.payload->>'state' in ('sent', 'queued'))"
}

tuples_carry G14 "every authored_by tuple of this run carries its comment's author, the event that stored it and its time" \
  "select format('comment:%s authored_by %s:%s', t.from_id, t.to_kind, t.to_id) as tuple,
          t.who, t.source_event, t.at, c.author as want_who,
          e.id is not null as caused, 'the ' || stored.kind || ' event of the comment, by its author' as cause,
          t.at = c.created_at as timely, c.created_at::text || ', the time of the comment' as when_want
   from graph_tuples t
   join comments c on c.id::text = t.from_id
   cross join lateral (select case when exists (select 1 from comment_deliveries d where d.reply_id = c.id)
                                   then 'comment.answered' else 'comment.created' end as kind) stored
   left join events e on e.id = t.source_event and e.type = stored.kind
     and e.payload->>'id' = t.from_id and e.actor = c.author
   where t.kind = 'authored_by' and $run_nodes"
tuples_carry G14 "every delivered_to tuple of this run carries the outbox's writer or the answering session, and the event that delivered it" \
  "select format('comment:%s delivered_to %s:%s', t.from_id, t.to_kind, t.to_id) as tuple,
          t.who, t.source_event, t.at,
          case when pair.answer then e.actor else '$outbox_writer'::jsonb end as want_who,
          coalesce(pair.outbox or pair.answer, false) as caused,
          'a comment.* event of the comment published to that ' || t.to_kind
            || ', the receipt of an attempt the listener took against that session, or the'
            || ' comment.answered event of an answer to an attempt of that session it had not taken' as cause,
          t.at >= greatest(c.created_at, e.created_at) as timely,
          'no earlier than ' || greatest(c.created_at, e.created_at)::text as when_want
   from graph_tuples t
   join comments c on c.id::text = t.from_id
   left join event_delivery e on e.id = t.source_event
   cross join lateral (select
     (e.type like 'comment.%' and e.payload->>'id' = t.from_id
      and case t.to_kind when 'session' then $(session_reached e t.to_id)
          when 'role' then $(role_reached e.published_destinations t.to_id) end)
     or (t.to_kind = 'session' and e.payload->>'comment_id' = t.from_id and $(taken_receipt e t.to_id))
       as outbox,
     e.type = 'comment.answered' and t.to_kind = 'session' and e.actor->>'kind' = 'session'
       and exists (select 1 from comment_deliveries d
                   where d.comment_id::text = t.from_id and d.reply_id::text = e.payload->>'id'
                     and d.session_id = e.actor->>'id' and btrim(d.session_id) = t.to_id
                     and not exists (select 1 from events r
                                     where r.type = 'comment.delivery' and r.id < e.id
                                       and r.payload->>'comment_id' = t.from_id
                                       and r.payload->>'target' = d.target
                                       and r.payload->>'attempt' = d.attempt::text
                                       and r.payload->>'state' in ('sent', 'queued')))
       as answer) pair
   where t.kind = 'delivered_to' and $run_nodes"
tuples_carry G14 "every part_of tuple of this run's sessions and pages carries the outbox's writer and the event that recorded it" \
  "select format('%s:%s part_of %s:%s%s', t.from_kind, t.from_id, t.to_kind, t.to_id,
                 case when t.asserted then '' else ' (retracted)' end) as tuple,
          t.who, t.source_event, t.at, '$outbox_writer'::jsonb as want_who,
          coalesce(case
            when t.from_kind = 'page' and t.to_kind = 'session' and t.from_id = 'session/' || t.to_id
              then $(taken_receipt e t.to_id)
            when t.from_kind = 'page' and t.to_kind = 'role' and t.from_id = 'role/' || t.to_id
              then e.id = $(first_naming t.to_id)
            when t.from_kind = 'session' and t.to_kind = 'role' then $(first_routed e t.to_id)
          end, false) as caused,
          case when t.from_kind = 'session' then 'the first event of its record published to the role'
               when t.to_kind = 'role' then 'the event that first named the role'
               else 'the receipt of an attempt the listener took against the session' end as cause,
          t.at >= e.created_at as timely,
          'no earlier than ' || coalesce(e.created_at::text, 'its event') as when_want
   from graph_tuples t
   left join event_delivery e on e.id = t.source_event
   where t.kind = 'part_of' and $run_nodes"
tuples_carry G14 "every held_by tuple of this run's roles, asserted or retracted, carries the outbox's writer and the event that resolved it" \
  "select format('role:%s held_by %s:%s%s', t.from_id, t.to_kind, t.to_id,
                 case when t.asserted then '' else ' (retracted)' end) as tuple,
          t.who, t.source_event, t.at, '$outbox_writer'::jsonb as want_who,
          coalesce($(first_routed e t.from_id), false) as caused,
          'the first event of its record published to the role' as cause,
          t.at >= e.created_at as timely,
          'no earlier than ' || coalesce(e.created_at::text, 'its event') as when_want
   from graph_tuples t
   left join event_delivery e on e.id = t.source_event
   where t.kind = 'held_by' and $run_nodes"
tuples_carry G14 "every alias_of tuple of this run's sessions carries the actor and the event of the write that proved it" \
  "select format('session:%s alias_of %s:%s', t.from_id, t.to_kind, t.to_id) as tuple,
          t.who, t.source_event, t.at, e.actor as want_who,
          c.id is not null as caused,
          'the event that stored a comment whose credential proved the session' as cause,
          t.at >= c.created_at as timely,
          'no earlier than ' || coalesce(c.created_at::text, 'the comment') as when_want
   from graph_tuples t
   left join events e on e.id = t.source_event and e.type in ('comment.created', 'comment.answered')
   left join comments c on c.id::text = e.payload->>'id' and c.author = e.actor
     and t.from_id in (c.author->>'id', c.author->'act'->>'session')
   where t.kind = 'alias_of' and $run_nodes"
for attribute in visibility state project; do
  tuples_carry G14 "every $attribute tuple of this run's nodes carries the writer, the event and the time of the write that made or moved it" \
    "select format('%s:%s %s %s', t.from_kind, t.from_id, t.kind, t.to_id) as tuple,
            t.who, t.source_event, t.at,
            case when w.write in ('outbox', 'copy') then '$outbox_writer'::jsonb else e.actor end as want_who,
            w.write is not null as caused,
            case t.from_kind
              when 'comment' then 'the event that stored the comment, by its author'
              when 'person' then 'the event of a comment its author wrote as that person'
              when 'session' then 'the event of a comment the session wrote or answered, a receipt of an'
                || ' attempt the listener took against it, a follow of it, or a copy of a comment published to it'
              when 'role' then 'the event that first named the role'
              else 'the event that first named its role, or the receipt of an attempt the listener took'
                || ' against its session' end as cause,
            case w.write
              when 'comment' then t.at = own.created_at
              when 'author' then t.at = stored.created_at
              when 'answer' then t.at = e.created_at
              when 'settle' then t.at = attempt.created_at
              else t.at >= e.created_at end as timely,
            case w.write
              when 'comment' then own.created_at::text || ', the time of the comment'
              when 'author' then stored.created_at::text || ', the time of the comment'
              when 'answer' then e.created_at::text || ', the time of the answer'
              when 'settle' then attempt.created_at::text || ', the time of the attempt'
              else 'no earlier than ' || coalesce(e.created_at::text, 'its event') end as when_want
     from graph_tuples t
     left join event_delivery e on e.id = t.source_event
     left join comments own on t.from_kind = 'comment' and own.id::text = t.from_id
     left join comments stored on e.type in ('comment.created', 'comment.answered')
       and stored.id::text = e.payload->>'id'
     left join comment_deliveries attempt on e.type = 'comment.delivery'
       and attempt.comment_id::text = e.payload->>'comment_id' and attempt.target = e.payload->>'target'
       and attempt.attempt::text = e.payload->>'attempt'
     cross join lateral (select case
       when t.from_kind = 'comment' then
         case when e.payload->>'id' = t.from_id and stored.author = e.actor then 'comment' end
       when t.from_kind = 'person' then
         case when stored.author = e.actor and t.from_id in (
                case when e.actor->>'kind' = 'user' then lower(btrim(e.actor->>'id')) end,
                lower(btrim(e.actor->>'owner'))) then 'author' end
       when t.from_kind = 'session' then
         case
           when stored.author = e.actor and e.actor->>'kind' = 'session' and e.actor->>'id' = t.from_id
             then 'author'
           when e.type = 'comment.answered' and exists (select 1 from comment_deliveries d
                                                        where d.reply_id = stored.id
                                                          and btrim(d.session_id) = t.from_id)
             then 'answer'
           when $(taken_receipt e t.from_id) then 'settle'
           when e.type = 'ask.follower_added' and e.payload->>'session_id' = t.from_id then 'follow'
           when e.type like 'comment.%' and $(session_reached e t.from_id)
             then 'copy'
         end
       when t.from_kind = 'role' then case when e.id = $(first_naming t.from_id) then 'outbox' end
       when t.from_kind = 'page' and t.from_id like 'role/%' then
         case when e.id = $(first_naming "substr(t.from_id, 6)") then 'outbox' end
       when t.from_kind = 'page' then
         case when $(taken_receipt e "substr(t.from_id, 9)") then 'outbox' end
     end as write) w
     where t.kind = '$attribute' and t.to_kind = 'value' and $run_nodes"
done
want_value G14 "no tuple of a kind this driver holds no rule for stands on this run's comments, sessions, roles and pages" 0 \
  "select count(*) || coalesce(': ' || string_agg(distinct t.from_kind || ' ' || t.kind, ', '), '')
   from graph_tuples t
   where $run_nodes and t.from_kind <> 'person'
     and t.kind not in ('authored_by', 'delivered_to', 'part_of', 'held_by', 'alias_of', 'visibility', 'state', 'project')"

printf 'graph-store.sh: every check passed\n'
