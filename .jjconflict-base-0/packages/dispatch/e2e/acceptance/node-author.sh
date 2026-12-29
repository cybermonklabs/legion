#!/usr/bin/env bash

# shellcheck disable=SC2016 # the single-quoted jq filters name jq variables, not shell ones
set -euo pipefail
set +x

usage() {
  cat >&2 <<'USAGE'
Usage: DISPATCH_URL=http://127.0.0.1:8777 DISPATCH_TOKEN=e2e-token PROJECT=CORE \
         DEV_SIGNIN_LOGIN=alice node-author.sh
       (DISPATCH_TOKEN_FILE=<file holding the bearer> in place of DISPATCH_TOKEN; the bearer is
       the deployment's shared agent bearer, and the server must mount its dev sign-in route, as
       `bun run dispatch:local` does, for DEV_SIGNIN_LOGIN and for bob)
USAGE
}

# shellcheck source-path=SCRIPTDIR source=lib.sh
. "$(dirname "${BASH_SOURCE[0]}")/lib.sh"
require_env DISPATCH_URL PROJECT DEV_SIGNIN_LOGIN
require_commands cmp curl jq sed
read_bearer

readonly driver=node-author.sh
# shellcheck disable=SC2031 # the DISPATCH_URL lib.sh's `cli` exports is its own; this one is the caller's
readonly base="${DISPATCH_URL%/}"
# shellcheck disable=SC2153 # PROJECT is the caller's input, checked by name above
readonly project="$PROJECT"
readonly first="$DEV_SIGNIN_LOGIN" second=bob
[[ "$first" != "$second" ]] || {
  printf 'DEV_SIGNIN_LOGIN is %s, the second person this driver signs in; name another login\n' "$second" >&2
  usage
  exit 2
}
stamp="$(date +%s)-$$"
readonly stamp
readonly session="node-author-$stamp"
readonly missing="00000000-0000-4000-8000-000000000000"

work_dir
printf 'Authorization: Bearer %s\n' "$token" >"$work/auth"

key=""
cleanup() {
  local code=$?
  revoke_tokens
  [[ -z "$key" ]] || close_issue "$key"
  rm -rf "$work"
  exit "$code"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

lens_write() {
  jq -cn --arg on "$spec" --arg v "$1" --arg a "${2:-}" \
    '{on: $on, kind: "pre-mortem", visibility: $v} + (if $a == "" then {} else {actor: ($a | fromjson)} end)'
}

lenses_on() { request "$1" GET "/api/v1/lenses?on=$(q "$2")"; }

spec_lenses() {
  lenses_on "$3" "$spec"
  want_status 200 "$1" "$2"
  jq -c '[.lenses[].address]' "$work/body" >"$4" || fail "$1" "$2" "unreadable: $(body)"
}

read_back() {
  lenses_on "$3" "$4"
  want_status 200 "$1" "$2"
  expect "$1" "$2: it answers at its address, reserved for its author, $5" \
    "$(jq -cnS --arg a "$4" --arg l "$5" '{address: $a, author: {id: $l, kind: "person"}, visibility: "author"}')" \
    '.lens | {address, author, visibility}'
}

nobody_holds() {
  lenses_on "$2" "dispatch://lens/$missing"
  printf '%s' "$status" >"$work/nobody.status"
  cp "$work/body" "$work/nobody.body"
  [[ "$status" != 200 ]] ||
    fail "$1" "an address nobody holds answers $3 otherwise than a lens it reads" "HTTP 200: $(body)"
  pass "$1" "an address nobody holds, dispatch://lens/$missing, answers $3 HTTP $status: $(body)"
}

as_nobody() {
  lenses_on "$1" "$2"
  sed "s/${2#dispatch://lens/}/$missing/g" "$work/body" >"$work/substituted.body"
  [[ "$status" == "$(<"$work/nobody.status")" ]] || return 1
  cmp -s "$work/substituted.body" "$work/nobody.body"
}


seeded_catalogue


sign_in setup "$first"
sign_in setup "$second"

request agent POST /api/v1/issues "$(jq -cn --arg p "$project" --argjson a "$(actor)" \
  '{project: $p, title: "Node author check", force: true, actor: $a,
    spec: "The spec each lens of this run is written on.\n\nIt holds one more paragraph."}')"
want_status 201 setup "create the issue"
key="$(jq -er '.key' "$work/body")" || fail setup "create the issue" "no key: $(body)"
readonly spec="dispatch://$key/spec"
pass setup "created $key in $project, whose spec is $spec"

mint_token "$first"
mint_token "$second"


invoke B1 "the shared bearer writes a pre-mortem on the spec, asking for no visibility" agent \
  "$(jq -cn --arg on "$spec" --argjson a "$(actor)" '{on: $on, kind: "pre-mortem", actor: $a}')"
readonly bearer_lens="$lens"
cp "$work/invoked" "$work/body"
expect B1 "the write answers $bearer_lens at project, written by the session $session its body names" \
  "$(jq -cnS --arg s "$session" '{author: {kind: "session", id: $s}, visibility: "project"}')" \
  '{author, visibility}'
lenses_on agent "$bearer_lens"
want_status 200 B1 "the shared bearer reads $bearer_lens at its address"
expect B1 "$bearer_lens reads back at project, written by the session $session its body names" \
  "$(jq -cnS --arg a "$bearer_lens" --arg s "$session" '{address: $a, author: {kind: "session", id: $s}, visibility: "project"}')" \
  '.lens | {address, author, visibility}'


spec_lenses B2 "the shared bearer reads the spec's lenses before it asks for author" agent "$work/before.json"
request agent POST "/api/v1/issues/$key/lenses" "$(lens_write author "$(actor)")"
[[ "$status" == 403 ]] ||
  fail B2 "the shared bearer's lens write asking for author is refused 403 AUTHOR_NAMES_NOBODY" \
    "it was answered HTTP $status and stored the lens $(jq -r '.address // "(none named)"' "$work/body" 2>/dev/null): $(body)"
pass B2 "the shared bearer's lens write asking for author is refused HTTP 403"
expect B2 "the refusal is AUTHOR_NAMES_NOBODY" '"AUTHOR_NAMES_NOBODY"' '.code'
expect B2 "its message holds names nobody, the words of graphstore.ErrAuthorNamesNobody" true \
  '.error | contains("names nobody")'
pass B2 "the refusal reads: $(jq -r '.error' "$work/body")"
spec_lenses B2 "the shared bearer reads the spec's lenses after the refusal" agent "$work/after.json"
cmp -s "$work/before.json" "$work/after.json" ||
  fail B2 "the refused write stored no lens on the spec" \
    "the spec held $(<"$work/before.json") and holds $(<"$work/after.json")"
expect B2 "the spec's lenses are the one the shared bearer wrote, and no new lens" \
  "$(jq -cn --arg a "$bearer_lens" '[$a]')" '[.lenses[].address]'


request agent POST /api/v2/going-requests "$(jq -cn --arg p "$project" '{words: "Who wrote the spec?", project: $p}')"
want_status 403 B3 "the going POST refuses the shared bearer as its asker"
expect B3 "the refusal is GOING_ASKER_NAMES_NOBODY" '"GOING_ASKER_NAMES_NOBODY"' '.code'
pass B3 "the going POST and the lens write refuse the one bearer, 403 each: $(jq -r '.error' "$work/body")"


declare -A by_cookie=() by_token=()
for login in "$first" "$second"; do
  invoke P1 "$login's cookie writes a pre-mortem on the spec reserved for its author" "cookie:$login" \
    "$(lens_write author)"
  by_cookie[$login]="$lens"
  cp "$work/invoked" "$work/body"
  expect P1 "the write answers ${by_cookie[$login]} reserved for $login" \
    "$(jq -cnS --arg l "$login" '{author: {id: $l, kind: "person"}, visibility: "author"}')" '{author, visibility}'
  read_back P1 "$login's cookie reads ${by_cookie[$login]} back" "cookie:$login" "${by_cookie[$login]}" "$login"

  invoke P1 "$login's personal token writes a pre-mortem on the spec reserved for its author, naming the session $session" \
    "token:$login" "$(lens_write author "$(actor)")"
  by_token[$login]="$lens"
  cp "$work/invoked" "$work/body"
  expect P1 "the write answers ${by_token[$login]} reserved for $login" \
    "$(jq -cnS --arg l "$login" '{author: {id: $l, kind: "person"}, visibility: "author"}')" '{author, visibility}'
  read_back P1 "$login's personal token reads ${by_token[$login]} back" "token:$login" "${by_token[$login]}" "$login"
done
readonly hidden=("${by_cookie[$first]}" "${by_token[$first]}" "${by_cookie[$second]}" "${by_token[$second]}")


nobody_holds P2 "token:$second" "$second's token"
target="${by_token[$first]}"
as_nobody "token:$second" "$target" ||
  fail P2 "$second's token is refused $target, which $first's token wrote and read back above" \
    "HTTP $status: $(body); an address nobody holds answers HTTP $(<"$work/nobody.status"): $(<"$work/nobody.body")"
pass P2 "$second's token reads $target, which $first's token reads back, as an address nobody holds: HTTP $status, byte for byte once the id is substituted"


nobody_holds N1 agent "the shared bearer"
for address in "${hidden[@]}"; do
  as_nobody agent "$address" ||
    fail N1 "the shared bearer reads $address, which its author reads back above, as an address nobody holds" \
      "HTTP $status: $(body); an address nobody holds answers HTTP $(<"$work/nobody.status"): $(<"$work/nobody.body")"
  pass N1 "the shared bearer reads $address as an address nobody holds: HTTP $status, byte for byte once the id is substituted"
done

for login in "$first" "$second"; do
  spec_lenses N1 "$login's cookie reads the spec's lenses" "cookie:$login" "$work/spec-$login.json"
  expect N1 "$login's read of the spec's lenses holds the shared bearer's lens and both of $login's" true \
    --arg b "$bearer_lens" --arg c "${by_cookie[$login]}" --arg t "${by_token[$login]}" \
    '[.lenses[].address] | index($b) != null and index($c) != null and index($t) != null'
done
spec_lenses N1 "the shared bearer reads the spec's lenses" agent "$work/spec-bearer.json"
hidden_ids="$(jq -cn '$ARGS.positional | map(ltrimstr("dispatch://lens/"))' --args "${hidden[@]}")"
expect N1 "the shared bearer's read of the spec's lenses holds its own lens, and no string naming one of the four" \
  "$(jq -cn --arg a "$bearer_lens" '{held: [], lenses: [$a]}')" --argjson ids "$hidden_ids" \
  '{lenses: [.lenses[].address], held: [.. | strings | select(. as $s | any($ids[]; . as $id | $s | contains($id)))]}'

pass "$driver" complete
