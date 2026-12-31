#!/usr/bin/env bash

# shellcheck disable=SC2016 # the single-quoted jq filters name jq variables, not shell ones
set -euo pipefail
set +x

usage() {
  cat >&2 <<'USAGE'
Usage: DISPATCH_URL=http://127.0.0.1:8777 DISPATCH_TOKEN=e2e-token PROJECT=CORE \
         DEV_SIGNIN_LOGIN=alice STORE_DSN=postgres://…/node_states?sslmode=disable node-state-values.sh
       (DISPATCH_TOKEN_FILE=<file holding the bearer> in place of DISPATCH_TOKEN; the server must
       mount its dev sign-in route, as `bun run dispatch:local` does, and STORE_DSN must name the
       database that server serves)
USAGE
}

# shellcheck source-path=SCRIPTDIR source=lib.sh
. "$(dirname "${BASH_SOURCE[0]}")/lib.sh"
require_env DISPATCH_URL PROJECT DEV_SIGNIN_LOGIN STORE_DSN
require_commands curl jq psql
read_bearer

readonly driver=node-state-values.sh
# shellcheck disable=SC2031 # the DISPATCH_URL lib.sh's `cli` exports is its own; this one is the caller's
readonly base="${DISPATCH_URL%/}"
# shellcheck disable=SC2153 # PROJECT is the caller's input, checked by name above
readonly project="$PROJECT"
readonly login="$DEV_SIGNIN_LOGIN"
readonly database_url="$STORE_DSN"
stamp="$(date +%s)-$$"
readonly stamp
readonly session="node-state-values-$stamp"
readonly misspelled=propsed
readonly finding_words="The cache answers a read past its minute." risk_words="A stale read reaches a writer"

work_dir
printf 'Authorization: Bearer %s\n' "$token" >"$work/auth"

key=""
cleanup() {
  local code=$?
  [[ -z "$key" ]] || close_issue "$key"
  rm -rf "$work"
  exit "$code"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

write_state() {
  local path
  path="/api/v1/issues/$key/nodes/$(q "$1")/state"
  if [[ "${3:-}" == agent ]]; then
    send POST "$path" "$(jq -cn --arg s "$2" --argjson a "$(actor)" '{state: $s, actor: $a}')"
  else
    person_send POST "$path" "$(jq -cn --arg s "$2" '{state: $s}')"
  fi
}

held() {
  local section="$1" what="$2" address="$3" kind="$4" id="$5" want="$6" read_state=""
  if [[ "$want" != gone ]]; then
    person_send GET "/api/v1/references?from=$(q "$address")"
    if [[ "$status" == 200 ]]; then
      read_state="$(jq -r '.node.state' "$work/body")"
    else
      read_state="HTTP $status $(body)"
    fi
  fi
  query "$section" "$what" \
    "select coalesce((select state from graph_nodes where kind = '$kind' and id = '$id'), '(no row)')"
  stored_state="$answer"
  if [[ "$want" == gone ]]; then
    seen="its row holds $stored_state, and no read is asked of it, since a gone node is in none"
  else
    seen="the node read answers $read_state and its row holds $stored_state"
  fi
  [[ "$stored_state" == "$want" ]] || return 1
  [[ "$want" == gone || "$read_state" == "$want" ]]
}

reads() {
  held "$1" "read $2 back" "$2" "$3" "$4" "$5" || fail "$1" "$2 reads back $5" "$seen"
  pass "$1" "$2 reads back $5: $seen"
}

moves() {
  write_state "$2" "$7"
  want_status 200 "$1" "write $7 on $3"
  expect "$1" "the write of $7 on $3 answers it moved from $6 to $7" \
    "$(jq -cnS --arg a "$3" --arg f "$6" --arg t "$7" '{address: $a, previous: $f, state: $t}')" \
    '{address: .node.address, previous, state: .node.state}'
  reads "$1" "$3" "$4" "$5" "$7"
}

refused() {
  write_state "$2" "$6" "${10:-}"
  cp "$work/body" "$work/refusal.json"
  refused_status="$status"
  held "$1" "read $3 back after a write of $6" "$3" "$4" "$5" "$7" ||
    fail "$1" "a write of $6 on $3 is refused, and the node stays $7" \
      "the value $6 was stored on $3: the write answered HTTP $refused_status $(<"$work/refusal.json"), and $seen; want HTTP $8 $9 and the node at $7"
  pass "$1" "$3 still reads $7 after a write of $6: $seen"
  cp "$work/refusal.json" "$work/body"
  status="$refused_status"
  want_status "$8" "$1" "a write of $6 on $3 is refused with HTTP $8"
  pass "$1" "a write of $6 on $3 is refused with HTTP $8"
  expect "$1" "the refusal of $6 on $3 is $9" "\"$9\"" '.code'
}

names() {
  expect "$1" "$2" true --arg id "$3" '.error | contains($id)'
}

answers() {
  person_send GET "/api/v1/references?to=$(q "$2")"
  want_status 200 "$1" "read $2 by its own address"
  expect "$1" "$2 reads live by its own address" '"live"' '.node.state'
  person_send GET "/api/v1/reference-targets?ref=$(q "$2")"
  want_status 200 "$1" "read $2 as a reference target"
  expect "$1" "$2 is a reference target that is not gone, named by its words" true \
    --arg w "$3" '.targets | length == 1 and (.[0].gone | not) and (.[0].name | contains($w))'
}

gone_by_address() {
  local section="$1" address="$2" kind="$3" id="$4" words="$5" read
  person_send GET "/api/v1/references?to=$(q "$address")"
  if [[ "$status" == 200 ]]; then
    read="HTTP 200 with the node at state $(jq -r '.node.state' "$work/body")"
  else
    read="HTTP $status $(body)"
  fi
  [[ "$status" == 404 ]] ||
    fail "$section" "$address reads gone by its own address once its lens is gone" \
      "GET /api/v1/references?to= answers $read; want HTTP 404, as an address nobody holds"
  ! grep -qF "$words" "$work/body" ||
    fail "$section" "GET /api/v1/references?to=$address answers none of its words" "it answers: $(body)"
  pass "$section" "$address reads gone by its own address: GET /api/v1/references?to= answers $read, none of its words"
  person_send GET "/api/v1/reference-targets?ref=$(q "$address")"
  want_status 200 "$section" "read $address as a reference target"
  ! grep -qF "$words" "$work/body" ||
    fail "$section" "GET /api/v1/reference-targets answers none of the words of $address" "it answers: $(body)"
  expect "$section" "$address is a reference target that is gone and names nothing" '{"gone":true,"name":""}' \
    '.targets[0] | {gone, name: (.name // "")}'
  reads "$section" "$address" "$kind" "$id" gone
}


seeded_catalogue


sign_in setup "$login"

cat >"$work/spec.md" <<'SPEC'
The spec whose requirement and pre-mortem this run writes the state of.

:::requirement{#r1}
A node's state is one of the five values it takes.
:::
SPEC
send POST /api/v1/issues "$(jq -cn --arg p "$project" --rawfile s "$work/spec.md" --arg sn "$session" \
  '{project: $p, title: "Node state values check", spec: $s, force: true, actor: {kind: "session", id: $sn}}')"
want_status 201 setup "create the issue"
key="$(jq -er '.key' "$work/body")" || fail setup "create the issue" "no key: $(body)"
[[ "$key" =~ ^[A-Z][A-Z0-9]*-[0-9]+$ ]] || fail setup "create the issue" "the key $key is no issue key"
readonly spec="dispatch://$key/spec"
readonly requirement="$spec#b-r1" requirement_node="$key/spec#r1"
pass setup "created $key in $project, whose spec holds the requirement $requirement"
send GET "/api/v2/issues/$key/artifacts?slug=spec&include=blocks"
only_document setup "read the spec's blocks" spec .blocks
expect setup "the spec's block r1 is a requirement" '["requirement"]' '[.[] | select(.id == "r1") | .type]'

person_send POST "/api/v2/issues/$key/lenses" \
  "$(jq -cn --arg on "$spec" --arg f "$finding_words" '{on: $on, kind: "pre-mortem", findings: [$f]}')"
want_status 201 setup "invoke a pre-mortem on the spec, holding a finding"
lens_id="$(jq -er '.id' "$work/body")" || fail setup "invoke a pre-mortem on the spec" "no id: $(body)"
[[ "$lens_id" =~ ^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$ ]] ||
  fail setup "invoke a pre-mortem on the spec" "the lens id $lens_id is no uuid"
readonly lens_id lens="dispatch://lens/$lens_id" lens_node="lens/$lens_id"
finding="$(jq -er '.findings[0].address' "$work/body")" || fail setup "invoke a pre-mortem on the spec" "no finding: $(body)"
finding_node="$(jq -er '.findings[0].id' "$work/body")" || fail setup "invoke a pre-mortem on the spec" "no finding id: $(body)"
[[ "$finding_node" =~ ^lens/$lens_id#[A-Za-z0-9_-]+$ ]] ||
  fail setup "invoke a pre-mortem on the spec" "the finding id $finding_node is no block id of the lens"
readonly finding finding_node
pass setup "invoked the pre-mortem $lens on the spec, holding the finding $finding"
person_send POST "/api/v1/issues/$key/risks" "$(jq -cn --arg l "$lens" --arg h "$risk_words" \
  '{lens: $l, heading: $h, early_warning: "A writer reads a value older than a minute", prevention: "Each write evicts what it changed"}')"
want_status 201 setup "write a risk under the pre-mortem"
risk_id="$(jq -er '.id' "$work/body")" || fail setup "write a risk under the pre-mortem" "no id: $(body)"
[[ "$risk_id" =~ ^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$ ]] ||
  fail setup "write a risk under the pre-mortem" "the risk id $risk_id is no uuid"
readonly risk_id risk="dispatch://risk/$risk_id"
pass setup "wrote the risk $risk under $lens"

reads setup "$requirement" block "$requirement_node" live
reads setup "$lens" lens "$lens_id" live
reads setup "$finding" block "$finding_node" live
reads setup "$risk" risk "$risk_id" live
answers setup "$finding" "$finding_words"
answers setup "$risk" "$risk_words"


moves L1 "$lens_node" "$lens" lens "$lens_id" live proposed
moves L1 "$lens_node" "$lens" lens "$lens_id" proposed overtaken
moves L1 "$lens_node" "$lens" lens "$lens_id" overtaken live


refused B1 "$lens_node" "$lens" lens "$lens_id" gone live 403 STATE_NOT_PERMITTED agent
names B1 "the refusal of the bearer's gone names the lens $lens_id" "$lens_id"
reads B1 "$finding" block "$finding_node" live
reads B1 "$risk" risk "$risk_id" live


moves G1 "$lens_node" "$lens" lens "$lens_id" live gone
gone_by_address G1 "$finding" block "$finding_node" "$finding_words"
gone_by_address G1 "$risk" risk "$risk_id" "$risk_words"


for asked in live proposed overtaken; do
  refused L2 "$lens_node" "$lens" lens "$lens_id" "$asked" gone 409 NODE_GONE
  names L2 "the refusal of $asked on the gone lens names the lens $lens_id" "$lens_id"
done


moves R1 "$requirement_node" "$requirement" block "$requirement_node" live proposed
moves R1 "$requirement_node" "$requirement" block "$requirement_node" proposed overtaken
moves R1 "$requirement_node" "$requirement" block "$requirement_node" overtaken live


refused R2 "$requirement_node" "$requirement" block "$requirement_node" gone live 409 NODE_STATE_NOT_WRITABLE


moves S1 "$requirement_node" "$requirement" block "$requirement_node" live proposed
refused S1 "$requirement_node" "$requirement" block "$requirement_node" settled proposed 409 NODE_STATE_NOT_WRITABLE
person_send POST "/api/v1/issues/$key/nodes/$(q "$requirement_node")/settle"
want_status 200 S1 "$login settles $requirement through /settle"
expect S1 "the settle answers $requirement moved from proposed to settled" \
  "$(jq -cnS --arg a "$requirement" '{address: $a, previous: "proposed", state: "settled"}')" \
  '{address: .node.address, previous, state: .node.state}'
reads S1 "$requirement" block "$requirement_node" settled


refused V1 "$requirement_node" "$requirement" block "$requirement_node" "$misspelled" settled 400 INVALID_ATTRIBUTE_VALUE
expect V1 "the refusal names the attribute state and the value $misspelled" true \
  --arg w "$misspelled" '.error | test("\\bstate\\b") and contains($w)'
pass V1 "the refusal reads: $(jq -r '.error' "$work/body")"


query T1 "read the tuples whose far end is $misspelled or overtaken" \
  "select coalesce(string_agg(to_id || ' ' || kind || ' ' || from_kind || ' ' || from_id, E'\n' order by seq), '')
     from graph_tuples where to_id in ('$misspelled', 'overtaken')"
tuples="$answer"
stored=""
while IFS= read -r tuple; do
  [[ "$tuple" != "$misspelled "* ]] || stored+="${stored:+; }$tuple"
done <<<"$tuples"
for written in "state block $requirement_node" "state lens $lens_id"; do
  grep -qxF "overtaken $written" <<<"$tuples" ||
    fail T1 "the read finds the state tuple this run wrote at overtaken, $written" \
      "the read of the far ends $misspelled and overtaken found: ${tuples:-no tuple}"
  pass T1 "the read finds the tuple whose far end is overtaken, $written"
done
[[ -z "$stored" ]] || fail T1 "no tuple of the store has the far end $misspelled" "the same read found: $stored"
pass T1 "the same read finds no tuple whose far end is $misspelled"

pass "$driver" complete
