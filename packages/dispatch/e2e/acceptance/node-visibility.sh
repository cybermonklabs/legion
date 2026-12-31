#!/usr/bin/env bash

# shellcheck disable=SC2016 # the single-quoted jq filters name jq variables, not shell ones
set -euo pipefail
set +x

usage() {
  cat >&2 <<'USAGE'
Usage: DISPATCH_URL=http://127.0.0.1:8777 DISPATCH_TOKEN=e2e-token PROJECT=CORE \
         DEV_SIGNIN_LOGIN=alice FAKE_MODEL_PORT=<port> node-visibility.sh
       (DISPATCH_TOKEN_FILE=<file holding the bearer> in place of DISPATCH_TOKEN; the server must
       mount its dev sign-in route, as `bun run dispatch:local` does, for DEV_SIGNIN_LOGIN, for bob
       and for a third login of the run's own, and answer the command bar with the harness's
       stand-in model, as `DISPATCH_E2E_MODELS=fake bun run dispatch:local` does, at
       FAKE_MODEL_PORT: the driver holds its run's model call there, so the run is live while it
       writes under it)
USAGE
}

# shellcheck source-path=SCRIPTDIR source=lib.sh
. "$(dirname "${BASH_SOURCE[0]}")/lib.sh"
require_env DISPATCH_URL PROJECT DEV_SIGNIN_LOGIN FAKE_MODEL_PORT
require_commands cmp curl jq sed tr
read_bearer

readonly driver=node-visibility.sh
# shellcheck disable=SC2031 # the DISPATCH_URL lib.sh's `cli` exports is its own; this one is the caller's
readonly base="${DISPATCH_URL%/}"
readonly model="http://127.0.0.1:$FAKE_MODEL_PORT/__fixture"
# shellcheck disable=SC2153 # PROJECT is the caller's input, checked by name above
readonly project="$PROJECT"
stamp="$(date +%s)-$$"
readonly stamp
readonly first="$DEV_SIGNIN_LOGIN" second=bob third="node-visibility-$stamp"
[[ "$first" != "$second" ]] || {
  printf 'DEV_SIGNIN_LOGIN is %s, the second person this driver signs in; name another login\n' "$second" >&2
  usage
  exit 2
}
readonly nobody_login="nobody-$stamp"
readonly session="node-visibility-$stamp"
letters="$(tr '0-9' 'a-j' <<<"${stamp//-/}")"
readonly letters
readonly hidden_word="veiled$letters" risk_word="shrouded$letters" run_word="unseen$letters" public_word="open$letters"
readonly missing="00000000-0000-4000-8000-000000000000"
readonly lens_kind="dispatch://lens_kind/pre-mortem"
readonly canon='([.. | strings | match("[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}"; "g") | .string]
    | reduce .[] as $u ([]; if any(.[]; . == $u) then . else . + [$u] end)) as $ids
  | walk(if type == "object" then with_entries(
      if (.key | test("_at$|^last_seen$|^source_seq$|^rank$")) and .value != null then .value = "<\(.key)>" else . end)
    else . end)
  | walk(if type == "string" then reduce range($ids | length) as $i (.; gsub($ids[$i]; "<id \($i)>")) | gsub($key + "\\b"; "<key>")
    else . end)'
readonly lens_counts='{lenses: (.lenses | length), chains: [.chains[] | .lenses | length],
  each: [(if .lens then [.lens] else [] end), .lenses | .[]
    | {triggered: (.triggered | length), triggered_by: (.triggered_by | length), findings: (.findings | length), risks: (.risks | length)}]}'
readonly edge_counts='{edges: (.edges | length), kinds: ([.edges[].kind] | sort)}'
readonly issue_counts='{referenced_by_count, last_seq, artifacts: (.artifacts | length), open_asks: (.open_asks | length),
  children: (.children | length)}'

work_dir
printf 'Authorization: Bearer %s\n' "$token" >"$work/auth"

issues=()
model_fixture() {
  curl -sS --max-time 10 -o "$work/model" -w '%{http_code}' -X "$1" -H 'Content-Type: application/json' \
    ${2:+--data-binary "$2"} "$model/$3" 2>"$work/curl"
}

cleanup() {
  local code=$? issue
  if [[ "${model_held:-}" == 1 ]]; then
    model_fixture PUT "" release >/dev/null || printf '%s: could not let the held model call go\n' "$driver" >&2
    model_fixture PUT '[]' rules >/dev/null || printf '%s: could not clear the stand-in model'"'"'s rules\n' "$driver" >&2
  fi
  revoke_tokens
  for issue in "${issues[@]}"; do
    close_issue "$issue"
  done
  rm -rf "$work"
  exit "$code"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

keep() {
  cp "$work/body" "$work/$1.json"
  printf '%s %s' "$status" "$content_type" >"$work/$1.head"
}

lens_body() {
  jq -cn --arg on "$spec" --arg k "$1" --arg v "$2" --arg f "$3" --arg t "${4:-}" --arg vis "${5:-}" \
    '{on: $on, kind: $k, verdict: $v, findings: [$f]}
     + (if $t == "" then {} else {triggered_by: $t} end) + (if $vis == "" then {} else {visibility: $vis} end)'
}

seed() {
  local section="setup:$1" document trigger="" read
  request agent POST /api/v1/issues "$(jq -cn --arg p "$project" --arg s "$spec_text" --argjson a "$(actor)" \
    '{project: $p, title: "Node visibility check", force: true, actor: $a, spec: $s}')"
  want_status 201 "$section" "create the issue"
  key="$(jq -er '.key' "$work/body")" || fail "$section" "create the issue" "no key: $(body)"
  issues+=("$key")
  spec="dispatch://$key/spec"
  document="$(printf ':::check{#c1}\nThe check of %s that prevents the risk.\n:::\n' "$project")"
  request agent POST "/api/v1/issues/$key/artifacts" "$(jq -cn --arg c "$document" --argjson a "$(actor)" \
    '{name: "verification.md", content: $c, actor: $a}')"
  want_status 201 "$section" "write the verification document of $key"
  check="dispatch://$key/artifact/verification-md#b-c1"
  pass "$section" "created $key in $project, whose spec is $spec and whose verification document holds the check $check"

  invoke "$section" "$first invokes a public trade-off analysis on the spec" "cookie:$first" \
    "$(lens_body trade-off 'The verdict of the public trade-off analysis.' 'A finding of the public trade-off analysis.')"
  tradeoff="$lens"

  if [[ "$1" == hidden ]]; then
    request "cookie:$second" GET "/api/v1/lenses?on=$(q "$tradeoff")"
    want_status 200 "$section" "$second reads the trade-off analysis before the pre-mortem is written"
    keep before.lenses
    request "cookie:$second" GET "/api/v1/references?to=$(q "$tradeoff")&kind=triggered_by"
    want_status 200 "$section" "$second reads the triggered_by tuples into the trade-off analysis before the pre-mortem is written"
    keep before.triggered
    for read in to from; do
      request "cookie:$second" GET "/api/v1/references?$read=$(q "$lens_kind")"
      want_status 200 "$section" "$second reads the tuples $read $lens_kind before the pre-mortem is written"
      keep "before.kind.$read"
    done
    pass "$section" "before the pre-mortem is written, the trade-off analysis counts $(jq -r '.lens.triggered | length' "$work/before.lenses.json") lenses it triggered and $(jq -r '.edges | length' "$work/before.triggered.json") triggered_by tuples into it, read as $second"

    invoke "$section" "$first invokes the pre-mortem reserved for her, triggered by the trade-off analysis" "cookie:$first" \
      "$(lens_body pre-mortem "The verdict only the hidden lens carries: $hidden_word." \
        "A finding of the hidden lens: $hidden_word." "$tradeoff" author)"
    premortem="$lens"
    cp "$work/invoked" "$work/body"
    expect "$section" "the pre-mortem is reserved for $first, triggered by the trade-off analysis" \
      "$(jq -cnS --arg t "$tradeoff" --arg l "$first" \
        '{author: {id: $l, kind: "person"}, finding: "author", triggered_by: $t, visibility: "author"}')" \
      '{author, visibility, triggered_by, finding: .findings[0].visibility}'
    finding="$(jq -er '.findings[0].address' "$work/invoked")" || fail "$section" "read the pre-mortem's finding" "$(body)"
  fi

  [[ "$1" != hidden ]] || trigger="$premortem"
  invoke "$section" "$first invokes a public inversion on the spec${trigger:+, triggered by the pre-mortem}" "cookie:$first" \
    "$(lens_body inversion 'The verdict of the public inversion.' 'A finding of the public inversion.' "$trigger")"
  inversion="$lens"

  if [[ "$1" == hidden ]]; then
    request "cookie:$first" POST "/api/v1/issues/$key/risks" "$(jq -cn --arg l "$premortem" --arg c "$check" --arg w "$risk_word" \
      '{lens: $l, heading: "A risk only its author reads: \($w)", early_warning: "The first sign of \($w)",
        prevention: "What keeps \($w) from happening", prevented_by: $c}')"
    want_status 201 "$section" "$first writes a risk with no visibility under the pre-mortem, prevented by the check"
    risk="$(jq -er '.address' "$work/body")" || fail "$section" "write the risk" "no address: $(body)"
    expect "$section" "the risk $risk, written with no visibility, stands under the pre-mortem and is prevented by the public check $check" \
      "$(jq -cnS --arg p "$premortem" --arg c "$check" '{lens: $p, prevented_by: [$c]}')" \
      '{lens, prevented_by}'

    code="$(model_fixture PUT "$(jq -cn --arg w "$run_word" '[{contains: $w, reply: {held: true, text: "Held."}}]')" rules)" ||
      fail "$section" "hold the model call of the run at the stand-in model" "$(<"$work/curl")"
    [[ "$code" == 2?? ]] || fail "$section" "hold the model call of the run at the stand-in model" "HTTP $code: $(head -c 300 "$work/model")"
    model_held=1
    request "cookie:$first" POST /api/v2/going-requests "$(jq -cn --arg p "$project" --arg w "$run_word" \
      '{words: "Which run changed the comment, \($w)?", project: $p}')"
    want_status 201 "$section" "$first asks the command bar one question"
    run_id="$(jq -er '.id' "$work/body")" || fail "$section" "ask the command bar" "no id: $(body)"
    for _ in $(seq 1 100); do
      code="$(model_fixture GET "" requests)" || fail "$section" "read the stand-in model's requests" "$(<"$work/curl")"
      jq -e --arg w "$run_word" 'any(.requests[]; (.text | contains($w)) and .releasedAt == null)' "$work/model" >/dev/null && break
      sleep 0.1
    done
    jq -e --arg w "$run_word" 'any(.requests[]; (.text | contains($w)) and .releasedAt == null)' "$work/model" >/dev/null ||
      fail "$section" "the stand-in model holds the model call of run $run_id" "$(head -c 600 "$work/model")"
    pass "$section" "$first's run $run_id works, its model call held, so it is live, its lease until $(jq -r '.ends_at' "$work/body")"
    request "cookie:$first" POST "/api/v1/issues/$key/comments" "$comment_body" "$run_id"
    want_status 201 "$section" "$first writes a public comment on $key under her live run, named in the Dispatch-Going-Run header"
    code="$(model_fixture PUT "" release)" || fail "$section" "let the held model call go" "$(<"$work/curl")"
    model_fixture PUT '[]' rules >/dev/null || fail "$section" "clear the stand-in model's rules" "$(<"$work/curl")"
    model_held=
  else
    request "cookie:$first" POST "/api/v1/issues/$key/comments" "$comment_body"
    want_status 201 "$section" "$first writes the same public comment on $key under no run"
  fi
  comment_id="$(jq -er '.id' "$work/body")" || fail "$section" "write the comment" "no id: $(body)"
  pass "$section" "the comment is dispatch://$key/comment/$comment_id"
}

leaks() {
  jq -c --slurpfile hidden "$work/hidden.json" \
    '[.. | strings | select(. as $s | any($hidden[0][]; . as $h | $s | contains($h)))] | unique' "$1"
}

no_leak() {
  local got
  got="$(leaks "$3")" || fail "$1" "$2" "unreadable: $(head -c 600 "$3")"
  [[ "$got" == "[]" ]] || fail "$1" "$2" "the answer holds $got: $(head -c 1200 "$3")"
  pass "$1" "$2"
}

differ_at() {
  jq -cn --argjson a "$1" --argjson b "$2" --arg na "$3" --arg nb "$4" \
    '[($a | paths(scalars)), ($b | paths(scalars))] | unique
     | map(select(($a | getpath(.)) != ($b | getpath(.)))) | .[:5]
     | map({at: ., ($na): ($a | getpath(.)), ($nb): ($b | getpath(.))})'
}

twin() {
  local section="$1" what="$2" counts="$3" keep_filter="${6:-.}" got want
  request "cookie:$second" GET "$4"
  want_status 200 "$section" "$second reads $what on $key"
  cp "$work/body" "$work/bob.json"
  request "cookie:$second" GET "$5"
  want_status 200 "$section" "$second reads $what on the twin $twin_key"
  cp "$work/body" "$work/bob.twin.json"
  no_leak "$section" "$second's read of $what on $key names no hidden node and carries none of their words, in no excerpt either" \
    "$work/bob.json"
  got="$(jq -cS "$counts" "$work/bob.json")" || fail "$section" "count $what on $key" "unreadable: $(head -c 600 "$work/bob.json")"
  want="$(jq -cS "$counts" "$work/bob.twin.json")" || fail "$section" "count $what on $twin_key" "unreadable: $(head -c 600 "$work/bob.twin.json")"
  [[ "$got" == "$want" ]] ||
    fail "$section" "each count $second reads in $what on $key is the count on $twin_key, which holds no hidden node" \
      "on $key he reads $got, on $twin_key $want"
  pass "$section" "each count $second reads in $what on $key is the count on $twin_key, which holds no hidden node: $got"
  got="$(jq -cS --arg key "$key" "$keep_filter | $canon" "$work/bob.json")" ||
    fail "$section" "put $second's read of $what on $key in canonical form" "unreadable: $(head -c 600 "$work/bob.json")"
  want="$(jq -cS --arg key "$twin_key" "$keep_filter | $canon" "$work/bob.twin.json")" ||
    fail "$section" "put $second's read of $what on $twin_key in canonical form" "unreadable: $(head -c 600 "$work/bob.twin.json")"
  [[ "$got" == "$want" ]] ||
    fail "$section" "$second's read of $what on $key is the read on $twin_key whole, once each id, time, seq and rank is replaced by its place" \
      "the two differ at $(differ_at "$got" "$want" on_issue on_twin); on $key he reads $got"
  pass "$section" "$second's read of $what on $key is the read on $twin_key whole, once each id, time, seq and rank is replaced by its place"
}

as_first() {
  request "cookie:$first" GET "$3"
  want_status 200 "$1" "$2"
}

address_read() {
  case "$2" in
    on) printf '/api/v1/lenses?on=%s' "$(q "$1")" ;;
    *) printf '/api/v1/references?%s=%s' "$2" "$(q "$1")" ;;
  esac
}

same_answer() {
  sed "s/$2/${3:-$missing}/g" "$work/body" >"$work/substituted.json"
  [[ "$status $content_type" == "$(<"$work/$1.head")" ]] || return 1
  cmp -s "$work/substituted.json" "$work/$1.json"
}


seeded_catalogue


sign_in setup "$first"
sign_in setup "$second"
mint_token "$first"
mint_token "$second"

spec_text="$(printf 'The spec every person of %s reads.\n\nIt holds one more paragraph.\n' "$project")"
comment_body="$(jq -cn --arg w "$public_word" '{body: "A public comment of the issue: \($w)."}')"
readonly spec_text comment_body
premortem=""

seed twin
# shellcheck disable=SC2034
readonly twin_key="$key" twin_spec="$spec" twin_check="$check" twin_tradeoff="$tradeoff" twin_inversion="$inversion"
# shellcheck disable=SC2034
readonly twin_comment="dispatch://$key/comment/$comment_id" twin_comment_id="$comment_id"
seed hidden
readonly key spec check tradeoff inversion premortem finding risk run_id
readonly comment="dispatch://$key/comment/$comment_id" comment_id interaction="dispatch://interaction/$run_id"
readonly premortem_id="${premortem#dispatch://lens/}" risk_id="${risk#dispatch://risk/}"
readonly finding_id="${finding##*#b-}"
pass setup "$key holds the hidden pre-mortem $premortem, its finding $finding, the risk $risk and the interaction $interaction; $twin_key holds none of them"

jq -cn --args '$ARGS.positional' "$premortem_id" "$finding_id" "$risk_id" "$run_id" \
  "$hidden_word" "$risk_word" "$run_word" >"$work/hidden.json"


twin C1 "the lenses on the spec" "$lens_counts" "/api/v1/lenses?on=$(q "$spec")" "/api/v1/lenses?on=$(q "$twin_spec")"
cp "$work/bob.json" "$work/body"
chains="$(jq -c '[.chains[] | {lenses: [.lenses[].address], stopped_at}]' "$work/body")" ||
  fail C1 "read the chains of the spec" "unreadable: $(body)"
got="$(jq -c --arg p "$premortem" '[.chains[].lenses[] | select(.address == $p) | .address]' "$work/body")" ||
  fail C1 "read the lenses of the chains of the spec" "unreadable: $(body)"
[[ "$got" == "[]" ]] ||
  fail C1 "no chain $second reads under the public spec $spec passes through $premortem, the lens reserved for $first" \
    "the chain read of $spec, read as $second, holds $premortem: chains $chains"
pass C1 "no chain $second reads under the public spec $spec passes through $premortem, the lens reserved for $first: chains $chains"
expect C1 "$second's read of the spec lists the two public lenses, each joined to no lens he may see, and no chain" \
  "$(jq -cnS --arg a "$tradeoff" --arg b "$inversion" \
    '{chains: [], lenses: [{address: $a, triggered: [], triggered_by: []}, {address: $b, triggered: [], triggered_by: []}]}')" \
  '{chains, lenses: [.lenses[] | {address, triggered, triggered_by}]}'

as_first C1 "$first reads the lenses on the spec $spec" "/api/v1/lenses?on=$(q "$spec")"
expect C1 "$first's read of the spec walks the chain of three through her pre-mortem" \
  "$(jq -cnS --arg a "$tradeoff" --arg b "$premortem" --arg c "$inversion" '[{lenses: [$a, $b, $c], stopped_at: null}]')" \
  '[.chains[] | {lenses: [.lenses[].address], stopped_at}]'
expect C1 "$first's read of the spec lists the pre-mortem between the public lenses, joined to each" \
  "$(jq -cnS --arg a "$tradeoff" --arg b "$premortem" --arg c "$inversion" \
    '[{address: $a, triggered: [$b], triggered_by: [], visibility: "project"},
      {address: $b, triggered: [$c], triggered_by: [$a], visibility: "author"},
      {address: $c, triggered: [], triggered_by: [$b], visibility: "project"}]')" \
  '[.lenses[] | {address, triggered, triggered_by, visibility}]'


readonly page_rows='[.rows[] | select(.href == "/issues/\($k)" or (.href | startswith("/issues/\($k)/"))
  or (.href == "" and .kind == "interaction" and (.id as $id | any($runs[]; . == $id))))]'
request "cookie:$second" GET "/api/v1/people/$(q "$first")/nodes?limit=200"
want_status 200 C2 "$second reads $first's page"
cp "$work/body" "$work/bob.page.json"
expect C2 "$second's read of $first's page lists no risk of $key: her risk $risk, written with no visibility under $premortem, the pre-mortem reserved for her, takes its visibility" \
  '[]' --arg k "$key" --argjson runs '[]' "$page_rows | [.[] | select(.kind == \"risk\") | .id]"
no_leak C2 "$second's read of $first's page lists no hidden node and carries none of their words" "$work/bob.page.json"
got="$(jq -cS --arg k "$key" --argjson runs "[\"$run_id\"]" "$page_rows | [.[].kind] | sort" "$work/bob.page.json")" ||
  fail C2 "count the rows of $first's page on $key" "unreadable: $(head -c 600 "$work/bob.page.json")"
want="$(jq -cS --arg k "$twin_key" --argjson runs '[]' "$page_rows | [.[].kind] | sort" "$work/bob.page.json")" ||
  fail C2 "count the rows of $first's page on $twin_key" "unreadable: $(head -c 600 "$work/bob.page.json")"
[[ "$got" == "$want" ]] ||
  fail C2 "$second's read of $first's page counts of each kind on $key what it counts on $twin_key" \
    "on $key it lists $got, on $twin_key $want"
pass C2 "$second's read of $first's page counts of each kind on $key what it counts on $twin_key, which holds no hidden node: $got"
expect C2 "$second's read of $first's page lists no run of the command bar, her run $run_id among them: a run is listed to the credential that asked it alone" \
  '[]' '[.rows[] | select(.kind == "interaction") | .id]'
as_first C2 "$first reads the lenses on the spec $spec" "/api/v1/lenses?on=$(q "$spec")"
expect C2 "$first's lens read of the spec lists her risk under the pre-mortem at author, its lens's visibility, though it was written with none, prevented by the public check" \
  "$(jq -cnS --arg r "$risk" --arg c "$check" '[{address: $r, prevented_by: [$c], visibility: "author"}]')" \
  --arg p "$premortem" '[.lenses[] | select(.address == $p) | .risks[] | {address, prevented_by, visibility}]'
expect C2 "$first's lens read of the spec lists the pre-mortem's finding, reserved for her" \
  "$(jq -cnS --arg f "$finding" '[{address: $f, visibility: "author"}]')" \
  --arg p "$premortem" '[.lenses[] | select(.address == $p) | .findings[] | {address, visibility}]'
as_first C2 "$first reads her own page" "/api/v1/people/$(q "$first")/nodes?limit=200"
expect C2 "$first's own page lists her pre-mortem, its finding, her risk and her run on $key, each reserved for her" \
  "$(jq -cnS --arg p "$premortem_id" --arg f "lens/$premortem_id#$finding_id" --arg r "$risk_id" --arg i "$run_id" \
    '[["interaction", $i, "author"], ["lens", $p, "author"], ["lens_block", $f, "author"], ["risk", $r, "author"]] | sort')" \
  --arg k "$key" --argjson runs "[\"$run_id\"]" "$page_rows | [.[] | select(.visibility == \"author\") | [.kind, .id, .visibility]] | sort"
expect C2 "$first's own page lists her run $run_id, which she wrote, titled by its words and opening nothing" \
  "$(jq -cnS --arg w "$run_word" '[{href: "", relations: ["authored_by"], title: "Which run changed the comment, \($w)?"}]')" \
  --arg i "$run_id" '[.rows[] | select(.kind == "interaction" and .id == $i) | {href, relations, title}]'


finds() {
  case "$4" in
    on) expect "$1" "$2's read GET $3 answers $5, reserved for her" \
      "$(jq -cnS --arg a "$5" '{address: $a, visibility: "author"}')" '.on | {address, visibility}' ;;
    *) expect "$1" "$2's read GET $3 answers $5, reserved for her" \
      "$(jq -cnS --arg a "$5" '{ref: $a, visibility: "author"}')" '.node | {ref, visibility}' ;;
  esac
}

for name in premortem risk interaction; do
  address="${!name}"
  form="${address%/*}"
  id="${address##*/}"
  for read in to from on; do
    nobody_path="$(address_read "$form/$missing" "$read")"
    path="$(address_read "$address" "$read")"
    refused=false
    [[ "$name" != interaction || "$read" != on ]] || refused=true
    readers=("cookie:$second" "token:$second")
    [[ "$name" != interaction ]] || readers+=("token:$first")
    [[ "$refused" == false ]] || readers+=("cookie:$first")
    for reader in "${readers[@]}"; do
      case "$reader" in
        "cookie:$second") who="$second" label=bob ;;
        "token:$second") who="$second's personal token" label=bob-token ;;
        "cookie:$first") who="$first" label=first ;;
        *) who="$first's personal token" label=first-token ;;
      esac
      request "$reader" GET "$nobody_path"
      keep "nobody.$label.$name.$read"
      [[ "$status" != 200 ]] ||
        fail C3 "an address nobody wrote, $form/$missing, answers $who otherwise than a node it reads" "HTTP 200: $(body)"
      request "$reader" GET "$path"
      keep "$label.$name.$read"
      same_answer "nobody.$label.$name.$read" "$id" ||
        fail C3 "$who's read GET $path answers what the address nobody wrote, $form/$missing, answers" \
          "HTTP $status, Content-Type $content_type: $(body); the address nobody wrote answers $(<"$work/nobody.$label.$name.$read.head"): $(<"$work/nobody.$label.$name.$read.json")"
      pass C3 "$who's read GET $path answers HTTP $status, Content-Type $content_type and the body bytes of $form/$missing, once the id is substituted: $(body)"
    done
    [[ "$refused" == false ]] || continue
    as_first C3 "$first reads GET $path" "$path"
    finds C3 "$first" "$path" "$read" "$address"
    if [[ "$name" != interaction ]]; then
      request "token:$first" GET "$path"
      want_status 200 C3 "$first's personal token reads GET $path"
      finds C3 "$first's personal token" "$path" "$read" "$address"
    fi
  done
done


for name in issue spec tradeoff inversion check comment; do
  case "$name" in
    issue) address="dispatch://$key" twin_address="dispatch://$twin_key" ;;
    *)
      address="${!name}"
      twin_name="twin_$name"
      twin_address="${!twin_name}"
      ;;
  esac
  for read in to from; do
    twin C4 "the tuples $read $address" "$edge_counts" \
      "/api/v1/references?$read=$(q "$address")" "/api/v1/references?$read=$(q "$twin_address")"
  done
done
twin C4 "the part_of tuples to $spec" "$edge_counts" \
  "/api/v1/references?to=$(q "$spec")&kind=part_of" "/api/v1/references?to=$(q "$twin_spec")&kind=part_of" \
  '.edges |= sort_by([.kind, .node.kind, (.excerpt.text // "")])'
twin C4 "the issue, with its backlink count" "$issue_counts" "/api/v1/issues/$key" "/api/v1/issues/$twin_key" 'del(.number)'
twin C4 "the lens read of the public inversion $inversion" "$lens_counts" \
  "/api/v1/lenses?on=$(q "$inversion")" "/api/v1/lenses?on=$(q "$twin_inversion")"
for read in to from; do
  request "cookie:$second" GET "/api/v1/references?$read=$(q "$lens_kind")"
  want_status 200 C4 "$second reads the tuples $read $lens_kind"
  cp "$work/body" "$work/bob.json"
  no_leak C4 "$second's read of the tuples $read $lens_kind names no hidden node and carries none of their words, in no excerpt either" \
    "$work/bob.json"
  got="$(jq -cS "$edge_counts" "$work/bob.json")" ||
    fail C4 "count the tuples $read $lens_kind" "unreadable: $(head -c 600 "$work/bob.json")"
  want="$(jq -cS "$edge_counts" "$work/before.kind.$read.json")" ||
    fail C4 "count the tuples $read $lens_kind before the pre-mortem was written" "unreadable: $(head -c 600 "$work/before.kind.$read.json")"
  [[ "$got" == "$want" ]] ||
    fail C4 "each count $second reads in the tuples $read $lens_kind is the count he read before the pre-mortem was written" \
      "now he reads $got, before $want"
  pass C4 "each count $second reads in the tuples $read $lens_kind is the count he read before the pre-mortem was written: $got"
  got="$(jq -cS . "$work/bob.json")" || fail C4 "read the tuples $read $lens_kind" "unreadable: $(head -c 600 "$work/bob.json")"
  want="$(jq -cS . "$work/before.kind.$read.json")" ||
    fail C4 "read the tuples $read $lens_kind before the pre-mortem was written" "unreadable: $(head -c 600 "$work/before.kind.$read.json")"
  [[ "$got" == "$want" ]] ||
    fail C4 "$second's read of the tuples $read $lens_kind is, whole, the read he made before the pre-mortem was written" \
      "the two differ at $(differ_at "$got" "$want" now before); now he reads $got"
  pass C4 "$second's read of the tuples $read $lens_kind is, whole, the read he made before the pre-mortem was written"
done

as_first C4 "$first reads the part_of tuples to the spec" "/api/v1/references?to=$(q "$spec")&kind=part_of"
expect C4 "the part_of tuples to the spec hold the pre-mortem's for $first, its excerpt carrying the pre-mortem's words" \
  true --arg p "$premortem" --arg w "$hidden_word" \
  '[.edges[] | select(.kind == "part_of" and .node.ref == $p and (.excerpt.text | contains($w)))] | length == 1'
as_first C4 "$first reads the tuples to the trade-off analysis" "/api/v1/references?to=$(q "$tradeoff")"
expect C4 "the tuples to the trade-off analysis hold the pre-mortem's triggered_by tuple for $first, its excerpt carrying the pre-mortem's words" \
  true --arg p "$premortem" --arg w "$hidden_word" \
  '[.edges[] | select(.kind == "triggered_by" and .node.ref == $p and (.excerpt.text | contains($w)))] | length == 1'
as_first C4 "$first reads the tuples from the inversion" "/api/v1/references?from=$(q "$inversion")"
expect C4 "the tuples from the inversion hold its triggered_by tuple to the pre-mortem for $first, its excerpt carrying the pre-mortem's words" \
  true --arg p "$premortem" --arg w "$hidden_word" \
  '[.edges[] | select(.kind == "triggered_by" and .node.ref == $p and (.excerpt.text | contains($w)))] | length == 1'
as_first C4 "$first reads the tuples to the check" "/api/v1/references?to=$(q "$check")"
expect C4 "the tuples to the check hold the risk's prevented_by tuple for $first, its excerpt carrying the risk's words" \
  true --arg r "$risk" --arg w "$risk_word" \
  '[.edges[] | select(.kind == "prevented_by" and .node.ref == $r and (.excerpt.text | contains($w)))] | length == 1'
as_first C4 "$first reads the tuples from the comment" "/api/v1/references?from=$(q "$comment")"
expect C4 "the tuples from the comment hold one changed_by_run tuple, to her interaction, its excerpt carrying the run's words" \
  "$(jq -cn --arg i "$interaction" --arg w "$run_word" '[["changed_by_run", $i, "interaction", true]]')" \
  --arg w "$run_word" '[.edges[] | [.kind, .node.ref, .node.kind, (.excerpt.text | contains($w))]]'
as_first C4 "$first reads the lens read of the trade-off analysis" "/api/v1/lenses?on=$(q "$tradeoff")"
expect C4 "the trade-off analysis answers $first the pre-mortem among the lenses it triggered, in a chain of three" \
  "$(jq -cnS --arg a "$tradeoff" --arg b "$premortem" --arg c "$inversion" '{chains: [[$a, $b, $c]], triggered: [$b]}')" \
  '{triggered: .lens.triggered, chains: [.chains[] | [.lenses[].address]]}'
as_first C4 "$first reads the tuples to $lens_kind" "/api/v1/references?to=$(q "$lens_kind")"
expect C4 "the tuples to $lens_kind hold the pre-mortem's has_kind tuple for $first, its excerpt carrying the pre-mortem's words" \
  true --arg p "$premortem" --arg w "$hidden_word" \
  '[.edges[] | select(.kind == "has_kind" and .node.ref == $p and (.excerpt.text | contains($w)))] | length == 1'


path="$(address_read "$premortem" from)"
request "cookie:$second" GET "$path"
same_answer nobody.bob.premortem.from "$premortem_id" ||
  fail C5 "the near end: $second's read of the tuples out of $premortem answers what an address nobody wrote answers" \
    "HTTP $status, Content-Type $content_type: $(body)"
pass C5 "the near end: $second's read of the tuples out of $premortem answers what an address nobody wrote answers, so the tuple is in none"
twin C5 "the triggered_by tuples into the trade-off analysis" "$edge_counts" \
  "/api/v1/references?to=$(q "$tradeoff")&kind=triggered_by" "/api/v1/references?to=$(q "$twin_tradeoff")&kind=triggered_by"
cp "$work/bob.json" "$work/body"
got="$(jq -c '[.edges[] | {kind, from: .node.ref}]' "$work/body")" || fail C5 "read the triggered_by tuples into the trade-off analysis" "unreadable: $(body)"
[[ "$got" == "[]" ]] ||
  fail C5 "the far end: the triggered_by tuples $second reads into the trade-off analysis hold no tuple from $premortem" \
    "they hold $got"
pass C5 "the far end: the triggered_by tuples $second reads into the trade-off analysis hold no tuple from $premortem"
got="$(jq -r '.edges | length' "$work/body")" || fail C5 "count the triggered_by tuples into the trade-off analysis" "unreadable: $(body)"
want="$(jq -r '.edges | length' "$work/before.triggered.json")" ||
  fail C5 "count the triggered_by tuples into the trade-off analysis before the pre-mortem was written" "unreadable: $(<"$work/before.triggered.json")"
[[ "$got" == "$want" ]] ||
  fail C5 "$second counts the triggered_by tuples into the trade-off analysis he counted before the pre-mortem was written" \
    "he counts $got, and counted $want before"
pass C5 "$second counts $got triggered_by tuples into the trade-off analysis, the $want he counted before the pre-mortem was written"
twin C5 "the lens read of the trade-off analysis" "$lens_counts" \
  "/api/v1/lenses?on=$(q "$tradeoff")" "/api/v1/lenses?on=$(q "$twin_tradeoff")"
cp "$work/bob.json" "$work/body"
got="$(jq -r '.lens.triggered | length' "$work/body")" || fail C5 "count the lenses the trade-off analysis triggered" "unreadable: $(body)"
want="$(jq -r '.lens.triggered | length' "$work/before.lenses.json")" ||
  fail C5 "count the lenses the trade-off analysis triggered before the pre-mortem was written" "unreadable: $(<"$work/before.lenses.json")"
[[ "$got" == "$want" ]] ||
  fail C5 "the count of triggered lenses $second reads on the trade-off analysis is the count before the pre-mortem was written" \
    "he reads $got ($(jq -c '.lens.triggered' "$work/body")), and read $want before"
pass C5 "the count of triggered lenses $second reads on the trade-off analysis is $got, the count before the pre-mortem was written"
as_first C5 "$first reads the triggered_by tuples into the trade-off analysis" \
  "/api/v1/references?to=$(q "$tradeoff")&kind=triggered_by"
expect C5 "the same read finds the pre-mortem's triggered_by tuple for $first" "[\"$premortem\"]" '[.edges[] | .node.ref]'
as_first C5 "$first reads the tuples out of the pre-mortem" "$path"
expect C5 "the tuples out of the pre-mortem hold its triggered_by tuple to the trade-off analysis for $first" "[\"$tradeoff\"]" \
  '[.edges[] | select(.kind == "triggered_by") | .node.ref]'


request "cookie:$second" GET "/api/v1/issues/$key/events"
want_status 200 C6 "$second reads the event list of $key"
cp "$work/body" "$work/bob.events.json"
no_leak C6 "$second's event list of $key holds neither the address nor the text of any hidden node" "$work/bob.events.json"
expect C6 "the same read holds the public comment, by its id and its words" true \
  --arg c "$comment_id" --arg w "$public_word" '[.. | strings] | (any(contains($c)) and any(contains($w)))'
request "cookie:$second" GET "/api/v1/issues/$twin_key/events"
want_status 200 C6 "$second reads the event list of $twin_key"
after="$(jq -er '[.[].id] | min - 1' "$work/body")" || fail C6 "read the first event of $twin_key" "$(body)"
printf '[]' >"$work/bob.log.json"
while true; do
  request "cookie:$second" GET "/api/v1/events/log?after=$after&limit=1000"
  want_status 200 C6 "$second reads the event log after the event $after"
  jq -c --slurpfile page "$work/body" '. + $page[0]' "$work/bob.log.json" >"$work/log.next" ||
    fail C6 "gather the event log after the event $after" "unreadable: $(body)"
  mv "$work/log.next" "$work/bob.log.json"
  [[ "$(jq -r 'length' "$work/body")" == 1000 ]] || break
  after="$(jq -er '.[-1].id' "$work/body")" || fail C6 "read the last event of the page after $after" "$(body)"
done
no_leak C6 "$second's read of the event log, $(jq -r 'length' "$work/bob.log.json") events since $twin_key was created, holds neither the address nor the text of any hidden node" \
  "$work/bob.log.json"
cp "$work/bob.log.json" "$work/body"
expect C6 "the same read holds the public comments of both issues, by their ids and their words" true \
  --arg c "$comment_id" --arg t "$twin_comment_id" --arg w "$public_word" \
  '[.. | strings] | (any(contains($c)) and any(contains($t)) and any(contains($w)))'


for login in "$second" "$first"; do
  for word in "$hidden_word" "$risk_word" "$run_word"; do
    request "cookie:$login" GET "/api/v1/search?q=$(q "$word")"
    want_status 200 C7 "$login searches for $word"
    expect C7 "$login's search for $word, which only a hidden node carries, answers no hit and a total of zero" \
      '{"hits":[],"total":0}' '{hits: .results, total}'
  done
  request "cookie:$login" GET "/api/v1/search?q=$(q "$public_word")"
  want_status 200 C7 "$login searches for $public_word"
  expect C7 "$login's search for $public_word, which the public comments carry, finds both comments" \
    "$(jq -cnS --arg a "$comment_id" --arg b "$twin_comment_id" '{hits: ([$a, $b] | sort), total: 2}')" \
    '{hits: ([.results[].id] | sort), total}'
done


sign_in setup "$third"
request "cookie:$second" GET "/api/v1/people/$(q "$nobody_login")/nodes"
keep nobody.page
[[ "$status" != 200 ]] ||
  fail C8 "the page of $nobody_login, a login nobody holds, answers $second otherwise than a page he reads" "HTTP 200: $(body)"
pass C8 "the page of $nobody_login, a login nobody holds, answers $second HTTP $status, Content-Type $content_type: $(body)"
request "cookie:$second" GET "/api/v1/people/$(q "$third")/nodes"
same_answer nobody.page "$third" "$nobody_login" ||
  fail C8 "before $third writes, $second's read of $third's page answers what a login nobody holds answers" \
    "HTTP $status, Content-Type $content_type: $(body)"
pass C8 "before $third writes, $second's read of $third's page answers what a login nobody holds answers, byte for byte once the login is substituted"
invoke C8 "$third, who has written nothing, invokes a lens reserved for them on the spec" "cookie:$third" \
  "$(lens_body first-principles 'The verdict of the third person.' 'A finding of the third person.' '' author)"
readonly third_lens="$lens" third_lens_id="$lens_id"
third_finding="$(jq -er '.findings[0].id' "$work/invoked")" || fail C8 "read the finding of $third's lens" "$(<"$work/invoked")"
readonly third_finding
cp "$work/invoked" "$work/body"
expect C8 "$third's lens and its finding are reserved for them" \
  "$(jq -cnS --arg l "$third" '{author: {id: $l, kind: "person"}, finding: "author", visibility: "author"}')" \
  '{author, visibility, finding: .findings[0].visibility}'
request "cookie:$second" GET "/api/v1/people/$(q "$third")/nodes"
same_answer nobody.page "$third" "$nobody_login" ||
  fail C8 "after $third writes $third_lens, $second's read of $third's page answers what a login nobody holds answers" \
    "HTTP $status, Content-Type $content_type: $(body)"
pass C8 "after $third writes $third_lens, $second's read of $third's page answers what a login nobody holds answers, byte for byte once the login is substituted"
request "cookie:$third" GET "/api/v1/people/$(q "$third")/nodes"
want_status 200 C8 "$third reads their own page"
expect C8 "$third finds the lens and its finding on their own page, each reserved for them, and nothing else" \
  "$(jq -cnS --arg i "$third_lens_id" --arg f "$third_finding" '{rows: [["lens", $i, "author"], ["lens_block", $f, "author"]], total: 2}')" \
  '{rows: ([.rows[] | [.kind, .id, .visibility]] | sort), total}'


wider() {
  local drawn
  request "cookie:$first" POST "$2" "$3"
  want_status 400 C9 "$1 is refused"
  expect C9 "$1 is refused with VISIBILITY_WIDER_THAN_PARENT, naming after the node it drew $5, reserved for $first, as the node it would stand under or on" \
    true --arg p "$5" '.code == "VISIBILITY_WIDER_THAN_PARENT" and any(.error | split(" ")[1:][] | rtrimstr(","); . == $p)'
  drawn="$(jq -er --arg d "$4" '.error | split(" ")[0] | select(startswith($d))' "$work/body")" ||
    fail C9 "$1 is refused naming first the node it drew, $4<uuid>" "$(body)"
  request "cookie:$first" GET "/api/v1/references?to=$(q "$drawn")"
  want_status 404 C9 "the node the refused write drew, $drawn, answers $first as no node, since nothing was stored"
  pass C9 "$1 is refused 400 VISIBILITY_WIDER_THAN_PARENT naming $drawn and $5, and $drawn answers $first HTTP 404"
}

wider "$first's second risk, written with visibility project under her pre-mortem $premortem" "/api/v1/issues/$key/risks" \
  "$(jq -cn --arg l "$premortem" '{lens: $l, heading: "A project risk under a hidden lens", early_warning: "A sign of it",
    prevention: "A guard against it", visibility: "project"}')" "dispatch://risk/" "$premortem"
wider "$first's lens written with visibility project on her pre-mortem $premortem" "/api/v1/issues/$key/lenses" \
  "$(jq -cn --arg on "$premortem" '{on: $on, kind: "botec", visibility: "project"}')" "dispatch://lens/" "$premortem"
wider "$first's lens written with visibility project on $finding, the finding of her pre-mortem" "/api/v1/issues/$key/lenses" \
  "$(jq -cn --arg on "$finding" '{on: $on, kind: "botec", visibility: "project"}')" "dispatch://lens/" "$finding"
as_first C9 "$first reads the lenses on the spec $spec" "/api/v1/lenses?on=$(q "$spec")"
expect C9 "the pre-mortem holds her one risk $risk still, so the refused risk was not stored" "[\"$risk\"]" \
  --arg p "$premortem" '[.lenses[] | select(.address == $p) | .risks[].address]'
for on in "$premortem" "$finding"; do
  as_first C9 "$first reads the lenses on $on" "/api/v1/lenses?on=$(q "$on")"
  expect C9 "no lens stands on $on, so the refused lens was not stored" '[]' '[.lenses[].address]'
done


request "cookie:$first" POST "/api/v1/issues/$key/nodes/$(q "lens/$premortem_id")/state" '{"state":"gone"}'
want_status 200 C10 "$first writes gone on $premortem"
expect C10 "the write answers $premortem moved from live to gone" \
  "$(jq -cnS --arg a "$premortem" '{address: $a, previous: "live", state: "gone"}')" \
  '{address: .node.address, previous, state: .node.state}'
for read in to from on; do
  path="$(address_read "$premortem" "$read")"
  request "cookie:$second" GET "$path"
  same_answer "bob.premortem.$read" "$premortem_id" "$premortem_id" ||
    fail C10 "$second's read GET $path after the gone is the one he read before, byte for byte" \
      "HTTP $status, Content-Type $content_type: $(body); before: $(<"$work/bob.premortem.$read.head"): $(<"$work/bob.premortem.$read.json")"
  pass C10 "$second's read GET $path after the gone is the one he read before, byte for byte: HTTP $status, Content-Type $content_type"
  request "cookie:$first" GET "$path"
  [[ "$status" == 404 ]] ||
    fail C10 "$first's read GET $path no longer answers the gone lens" "HTTP $status: $(body)"
  pass C10 "$first's read GET $path, which answered the lens before, answers HTTP 404 now it is gone"
done

pass "$driver" complete
