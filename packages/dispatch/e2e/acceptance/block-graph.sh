#!/usr/bin/env bash

# shellcheck disable=SC2016 # the single-quoted jq filters name jq variables, not shell ones
set -euo pipefail
set +x

usage() {
  cat >&2 <<'USAGE'
Usage: DISPATCH_URL=http://127.0.0.1:8777 DISPATCH_TOKEN=e2e-token PROJECT=CORE \
         [COMPONENT_SOURCE=fixture FAKE_GITHUB_PORT=9022] [DEV_SIGNIN_LOGIN=alice] block-graph.sh
       (DISPATCH_TOKEN_FILE=<file holding the bearer> in place of DISPATCH_TOKEN;
       COMPONENT_SOURCE=existing reads a component the server holds, COMPONENT_SOURCE=none proves
       it holds none, and neither takes FAKE_GITHUB_PORT; unset, no component node is read;
       DEV_SIGNIN_LOGIN, on a server with dev sign-in alone, runs the A13 and A15 comment edits as
       that person; unset, those two sections are skipped)
USAGE
}

# shellcheck source-path=SCRIPTDIR source=lib.sh
. "$(dirname "${BASH_SOURCE[0]}")/lib.sh"
require_env DISPATCH_URL PROJECT
readonly component_source="${COMPONENT_SOURCE-}"
case "$component_source" in
  fixture)
    require_env FAKE_GITHUB_PORT
    [[ "$FAKE_GITHUB_PORT" =~ ^[0-9]+$ ]] || {
      printf 'FAKE_GITHUB_PORT is %s, not a port number\n' "$FAKE_GITHUB_PORT" >&2
      usage
      exit 2
    }
    ;;
  existing | none | "") ;;
  *)
    printf 'COMPONENT_SOURCE is %s; want fixture, existing or none\n' "$component_source" >&2
    usage
    exit 2
    ;;
esac
readonly dev_login="${DEV_SIGNIN_LOGIN-}"
require_commands base64 bun curl jq sleep
read_bearer

# shellcheck disable=SC2031 # the DISPATCH_URL `cli` exports is its own; this one is the caller's
readonly base="${DISPATCH_URL%/}"
base_host="${base#*://}"
readonly origin="${base%%://*}://${base_host%%/*}"
# shellcheck disable=SC2153 # PROJECT is the caller's input, checked by name above
readonly project="$PROJECT"
script_dir="$(cd -- "$(dirname -- "$0")" && pwd)"
readonly script_dir
readonly cli_entry="$script_dir/../../../envoy-client/bin/dispatch.ts"
session="block-graph-$(date +%s)-$$"
readonly session

work_dir
cli_env
printf 'Authorization: Bearer %s\n' "$token" >"$work/auth"

key=""
closed=0
child=""
child_closed=0
ask=""
ask_resolved=0
source_path=""
close_written() {
  cli issue-update --issue "$1" --status "done" \
    --reason "block-graph.sh stopped before its last check; closing the issue it wrote." \
    >"$work/cleanup" 2>&1 ||
    printf 'block-graph.sh: could not close %s: %s\n' "$1" "$(<"$work/cleanup")" >&2
}
cleanup() {
  local code=$?
  if [[ -n "$ask" && "$ask_resolved" == 0 ]]; then
    cli resolve-ask --ask "$ask" --kind resolved \
      --reason "block-graph.sh stopped before its last check; resolving the ask it wrote." \
      >"$work/cleanup" 2>&1 ||
      printf 'block-graph.sh: could not resolve ask %s: %s\n' "$ask" "$(<"$work/cleanup")" >&2
  fi
  if [[ -n "$child" && "$child_closed" == 0 ]]; then
    close_written "$child"
  fi
  if [[ -n "$key" && "$closed" == 0 ]]; then
    close_written "$key"
  fi
  if [[ -n "$source_path" ]]; then
    person_send DELETE "$source_path"
    [[ "$status" == 2?? ]] ||
      printf 'block-graph.sh: could not remove the architecture source %s: HTTP %s: %s\n' \
        "$source_path" "$status" "$(body)" >&2
  fi
  rm -rf "$work"
  exit "$code"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

posted() {
  [[ "$(<"$work/out")" =~ Posted\ $3\ ([0-9a-f-]{36}) ]] ||
    fail "$1" "$2" "no $3 id in: $(<"$work/out")"
  posted="${BASH_REMATCH[1]}"
}

q() { jq -rn --arg v "$1" '$v|@uri'; }

request() {
  local -a auth data=()
  if [[ "$1" == person ]]; then
    auth=(-b "$work/jar" -H "Origin: $origin")
  else
    auth=(-H "@$work/auth")
  fi
  [[ $# -lt 4 ]] || data=(-H 'Content-Type: application/json' --data-binary "$4")
  status="$(curl -sS -X "$2" -o "$work/body" -w '%{http_code}' "${auth[@]}" "${data[@]}" \
    "$base$3" 2>"$work/curl")" || status="curl failed: $(<"$work/curl")"
}

send() { request agent "$@"; }
person_send() { request person "$@"; }

get() { send GET "$1"; }
body() { head -c 600 "$work/body"; }

want_status() {
  [[ "$status" == "$1" ]] || fail "$2" "$3" "HTTP $status, want $1: $(body)"
}

dev_signin() {
  [[ ! -s "$work/jar" ]] || return 0
  status="$(curl -sS -o "$work/body" -w '%{http_code}' -c "$work/jar" \
    "$base/auth/_dev/signin?login=$(q "$dev_login")" 2>"$work/curl")" ||
    status="curl failed: $(<"$work/curl")"
  want_status 302 "$1" "dev sign-in as $dev_login"
  grep -q $'\tdsession\t' "$work/jar" ||
    fail "$1" "dev sign-in as $dev_login" "the answer set no session cookie"
  pass "$1" "signed in as $dev_login"
}

expect() {
  local section="$1" what="$2" want="$3" got
  shift 3
  got="$(jq -cS "$@" "$work/body" 2>&1)" || fail "$section" "$what" "jq: $got; body: $(body)"
  [[ "$got" == "$want" ]] || fail "$section" "$what" "got $got, want $want"
  pass "$section" "$what"
}

block_ref() { printf '%s#b-%s' "$1" "${2//_/%5F}"; }

doc_edit() {
  local document_token
  run "$1" "$2: read the document" doc-read --issue "$key" --artifact "$3"
  document_token="$(sed -n 's/^Document token: //p' "$work/out" | tail -n 1)"
  run "$1" "$2" doc-edit --issue "$key" --artifact "$3" --ops-json "$4" \
    --precondition-json "$(jq -cn --arg t "$document_token" '{document: $t}')"
  [[ "$(<"$work/out")" =~ Applied\ [0-9]+\ ops\ \(version\ ([0-9]+)\) ]] ||
    fail "$1" "$2" "no version in: $(<"$work/out")"
  version="${BASH_REMATCH[1]}"
}

upload() {
  run "$1" "upload $2" artifact --issue "${4:-$key}" --name "$2" --path "$3" --force
  [[ "$(<"$work/out")" =~ (dispatch://[^\);[:space:]]+)\) ]] ||
    fail "$1" "upload $2" "no reference in: $(<"$work/out")"
  doc_ref="${BASH_REMATCH[1]}"
  get "/api/v1/references?to=$(q "$doc_ref")"
  want_status 200 "$1" "read $doc_ref"
  doc_id="$(jq -er '.node.id' "$work/body")" || fail "$1" "read $doc_ref" "no node id: $(body)"
}

block_ids() {
  get "/api/v1/issues/$key/artifacts/$2/text"
  want_status 200 "$1" "read $2's text"
  cp "$work/body" "$work/text.json"
  get "/api/v1/issues/$key/artifacts/$2/blocks"
  want_status 200 "$1" "read $2's blocks"
  jq --slurpfile text "$work/text.json" \
    '$text[0].markdown as $md | map({key: $md[.from:.to], value: .id}) | from_entries' \
    "$work/body" >"$work/ids.json" || fail "$1" "read $2's blocks" "unreadable: $(body)"
}

id_for() {
  block_id="$(jq -r --arg text "$2" '.[$text] // empty' "$work/ids.json")" ||
    fail "$1" "find the block \"$2\"" "unreadable ids"
  [[ -n "$block_id" ]] || fail "$1" "find the block \"$2\"" "blocks are $(<"$work/ids.json")"
}

changed_versions() {
  get "/api/v1/references?to=$(q "$2")&kind=part_of"
  want_status 200 "$1" "read the blocks part of $2"
  jq -cS '[.edges[] | {key: .node.block_id, value: .node.changed_version}] | from_entries' \
    "$work/body" >"$work/versions.json" || fail "$1" "read the blocks part of $2" "$(body)"
  mv "$work/versions.json" "$work/body"
}

callout() { printf ':::callout{#%s kind="note" title=""}\n%s\n:::' "$1" "$2"; }

printf '%s\n\n%s\n\n%s\n' \
  "$(callout ship_it 'Ship the block graph.')" \
  "$(callout hold_line 'Hold the line on the graph.')" \
  "$(callout third_way 'A third way stays open.')" >"$work/spec.md"
run setup "create the issue" issue --project "$project" --title "Block graph check" \
  --spec-file "$work/spec.md" --force
[[ "$(<"$work/out")" =~ Created\ ([A-Z][A-Z0-9]*-[0-9]+): ]] ||
  fail setup "create the issue" "no issue key in: $(<"$work/out")"
key="${BASH_REMATCH[1]}"
pass setup "created $key in $project"
spec="dispatch://$key/spec"
x="$(block_ref "$spec" ship_it)"
[[ "$x" == "dispatch://$key/spec#b-ship%5Fit" ]] || fail setup "X's reference" "got $x"

run A1 "comment citing X" comment --issue "$key" --body "See $x"
[[ "$(<"$work/out")" =~ Posted\ comment\ ([0-9a-f-]{36}) ]] ||
  fail A1 "comment citing X" "no comment id in: $(<"$work/out")"
comment="${BASH_REMATCH[1]}"
comment_ref="dispatch://$key/comment/$comment"
run A1 "comment citing the spec" comment --issue "$key" --body "See $spec"
[[ "$(<"$work/out")" =~ Posted\ comment\ ([0-9a-f-]{36}) ]] ||
  fail A1 "comment citing the spec" "no comment id in: $(<"$work/out")"
spec_comment="${BASH_REMATCH[1]}"

get "/api/v1/references?to=$(q "$x")"
want_status 200 A1 "?to=X answers"
expect A1 "?to=X names block ship_it by its encoded reference" \
  "$(jq -cn --arg r "$x" '["block","ship_it",$r]')" '[.node.kind, .node.block_id, .node.ref]'
expect A1 "?to=X lists block b1 of the comment citing X alone, part of the comment" \
  "$(jq -cn --arg c "$comment" '[["block", "comment/\($c)#b1", $c]]')" \
  '[.edges[] | select(.kind == "mentions") | [.node.kind, .node.id, .node.parent.id]]'

get "/api/v1/references?from=$(q "$comment_ref")"
want_status 200 A1 "?from=<comment> answers"
expect A1 "?from=<comment> has exactly one mentions edge, to block X" \
  "$(jq -cn --arg r "$x" '[["block",$r]]')" \
  '[.edges[] | select(.kind == "mentions") | [.node.kind, .node.ref]]'
expect A1 "?from=<comment> has no edge to the whole document" 0 \
  '[.edges[] | select(.node.kind == "artifact")] | length'

get "/api/v1/references?to=$(q "$spec")"
want_status 200 A1 "?to=<spec> answers"
expect A1 "?to=<spec> lists the comment citing X, from its block b1, with .block.block_id ship_it" \
  '[["block","ship_it"]]' \
  --arg c "$comment" '[.edges[] | select(.node.parent.id == $c) | [.node.kind, .block.block_id]]'
expect A1 "?to=<spec> lists the comment citing the spec, from its block b1, with no block" \
  "$(jq -cn --arg c "$spec_comment" '[["comment/\($c)#b1", null]]')" \
  --arg c "$spec_comment" '[.edges[] | select(.node.parent.id == $c) | [.node.id, .block]]'
spec_id="$(jq -er '.node.id' "$work/body")" || fail A1 "?to=<spec> names the spec" "$(body)"

run A1 "dispatch read --ref X" read --ref "$x"
grep -qF "comment $comment_ref block b1 " "$work/out" ||
  fail A1 "dispatch read --ref X lists block b1 of the comment" "$(<"$work/out")"
pass A1 "dispatch read --ref X lists block b1 of the comment"
grep -q '^Changed in version: [0-9]' "$work/out" ||
  fail A1 "dispatch read --ref X prints Changed in version" "$(<"$work/out")"
pass A1 "dispatch read --ref X prints Changed in version"

printf 'This document cites %s\n' "$x" >"$work/cites.md"
upload A2 cites.md "$work/cites.md"
cites="$doc_ref"
cites_id="$doc_id"
get "/api/v1/block-links?from=$(q "$cites")&to=$(q "$spec")"
want_status 200 A2 "block-links cites.md -> spec answers"
expect A2 "block-links cites.md -> spec holds the link to X" '["ship_it"]' '[.links[].to.block_id]'
x_sources="$(jq -cn --arg c "$comment" --arg d "$cites" '["block comment/\($c)#b1 of \($c)", $d] | sort')"
readonly source_of='.node.document // "\(.node.kind) \(.node.id) of \(.node.parent.id)"'
get "/api/v1/references?to=$(q "$x")"
want_status 200 A2 "?to=X answers"
expect A2 "?to=X lists the comment's block and cites.md's block" "$x_sources" \
  "[.edges[] | select(.kind == \"mentions\") | $source_of] | sort"

doc_edit A2 "delete X" spec '[{"op":"delete","block":"ship_it"}]'
get "/api/v1/references?to=$(q "$x")"
want_status 404 A2 "?to=X of the deleted block"
pass A2 "?to=X of the deleted block is 404"
get "/api/v1/references?from=$(q "$comment_ref")"
want_status 200 A2 "?from=<comment> answers"
expect A2 "?from=<comment> has no edge after the delete" 0 '.edges | length'
get "/api/v1/block-links?from=$(q "$cites")&to=$(q "$spec")"
want_status 200 A2 "block-links answers"
expect A2 "block-links cites.md -> spec has no link after the delete" 0 '.links | length'

doc_edit A2 "restore X with its id" spec \
  "$(jq -cn --arg m "$(callout ship_it 'Ship the block graph.')" \
    '[{op: "insert", before: "block:hold_line", markdown: $m}]')"
get "/api/v1/references?to=$(q "$x")"
want_status 200 A2 "?to=X of the restored block"
expect A2 "?to=X lists the comment's block and cites.md's block again" "$x_sources" \
  "[.edges[] | select(.kind == \"mentions\") | $source_of] | sort"
get "/api/v1/references?from=$(q "$comment_ref")"
want_status 200 A2 "?from=<comment> answers"
expect A2 "?from=<comment> lists its edge to X again" "$(jq -cn --arg r "$x" '[["mentions",$r]]')" \
  '[.edges[] | [.kind, .node.ref]]'
get "/api/v1/block-links?from=$(q "$cites")&to=$(q "$spec")"
want_status 200 A2 "block-links answers"
expect A2 "block-links cites.md -> spec lists the link to X again" '["ship_it"]' \
  '[.links[].to.block_id]'

get "/api/v1/issues/$key/artifacts/spec/text"
want_status 200 A2/A15 "read the spec's version"
pinned_version="$(jq -er '.version' "$work/body")" || fail A2/A15 "read the spec's version" "$(body)"
pin="$x@v$pinned_version"
get "/api/v1/references?to=$(q "$x")"
want_status 200 A2/A15 "?to=X answers"
old_text="$(jq -er '.node.text' "$work/body")" || fail A2/A15 "read X's text" "$(body)"
[[ "$old_text" == *"Ship the block graph."* ]] || fail A2/A15 "read X's text" "got $old_text"
new_text="${old_text/Ship the block graph./Ship the block graph today.}"

doc_edit A2/A15 "reword X" spec \
  '[{"op":"replace","find":"Ship the block graph.","with":"Ship the block graph today."}]'
get "/api/v1/references?to=$(q "$pin")"
want_status 200 A2/A15 "?to=X@vN answers after the reword"
expect A2/A15 "?to=X@vN has pin.state changed at version N" \
  "$(jq -cn --argjson n "$pinned_version" '["changed",$n]')" '[.node.pin.state, .node.pin.version]'
expect A2/A15 "?to=X@vN has pin.text the old text" "$(jq -cn --arg t "$old_text" '$t')" \
  '.node.pin.text'
expect A2/A15 "?to=X@vN has the unpinned text the new text" "$(jq -cn --arg t "$new_text" '$t')" \
  '.node.text'

doc_edit A2/A15 "delete X" spec '[{"op":"delete","block":"ship_it"}]'
removed_in="$version"
get "/api/v1/references?to=$(q "$pin")"
want_status 200 A2/A15 "?to=X@vN answers after the delete"
expect A2/A15 "?to=X@vN has pin.state removed with removed_version $removed_in" \
  "[\"removed\",$removed_in]" '[.node.pin.state, .node.pin.removed_version]'
expect A2/A15 "?to=X@vN lists no edge for the removed block" 0 '.edges | length'
run A2/A15 "dispatch read --ref X@vN exits 0" read --ref "$pin"
pass A2/A15 "dispatch read --ref X@vN exits 0"
grep -q "^Removed in version $removed_in" "$work/out" ||
  fail A2/A15 "dispatch read --ref X@vN prints Removed in version" "$(<"$work/out")"
pass A2/A15 "dispatch read --ref X@vN prints Removed in version $removed_in"

rollout_slug_ref="dispatch://$key/artifact/rollout-md"
printf '%s\n\n%s\n' \
  "$(callout first_call "We hold the line: $(block_ref "$spec" hold_line)")" \
  "$(callout second_call "We take the third way: $(block_ref "$spec" third_way)")" \
  >"$work/rollout.md"
upload A4 rollout.md "$work/rollout.md"
rollout="$doc_ref"
rollout_id="$doc_id"
[[ "$rollout" == "$rollout_slug_ref" ]] || fail A4 "rollout.md's reference" "got $rollout"
doc_edit A4 "cite rollout.md's first block from the spec" spec \
  "$(jq -cn --arg with "A third way stays open: $(block_ref "$rollout" first_call)" \
    '[{op: "replace", find: "A third way stays open.", with: $with}]')"

block_ids A4 rollout-md
id_for A4 "We hold the line: $(block_ref "$spec" hold_line)"
hold_from="$block_id"
id_for A4 "We take the third way: $(block_ref "$spec" third_way)"
third_from="$block_id"
block_ids A4 spec
id_for A4 "A third way stays open: $(block_ref "$rollout" first_call)"
back_from="$block_id"

get "/api/v1/block-links?from=$(q "$rollout")&to=$(q "$spec")"
want_status 200 A4 "block-links rollout.md -> spec answers"
expect A4 "block-links rollout.md -> spec has exactly the two links" \
  "$(jq -cn --arg a "$hold_from" --arg b "$third_from" '[[$a,"hold_line"],[$b,"third_way"]] | sort')" \
  '[.links[] | [.from.block_id, .to.block_id]] | sort'
get "/api/v1/block-links?from=$(q "$spec")&to=$(q "$rollout")"
want_status 200 A4 "block-links spec -> rollout.md answers"
expect A4 "block-links spec -> rollout.md has exactly the one link" \
  "$(jq -cn --arg a "$back_from" '[[$a,"first_call"]]')" \
  '[.links[] | [.from.block_id, .to.block_id]] | sort'

printf '%s\n\nParagraph Q stands alone.\n\nParagraph R stands last.\n' \
  "$(callout callout_p 'Paragraph P sits in the callout.')" >"$work/changes.md"
upload A5 changes.md "$work/changes.md"
changes="$doc_ref"
changes_id="$doc_id"
block_ids A5 changes-md
id_for A5 "Paragraph P sits in the callout."
p="$block_id"
id_for A5 "Paragraph Q stands alone."
q_id="$block_id"
id_for A5 "Paragraph R stands last."
r="$block_id"
get "/api/v1/issues/$key/artifacts/changes-md/text"
want_status 200 A5 "read changes.md's version"
first="$(jq -er '.version' "$work/body")" || fail A5 "read changes.md's version" "$(body)"
versions() {
  jq -cSn --arg p "$p" --arg q "$q_id" --arg r "$r" \
    --argjson c "$1" --argjson pv "$2" --argjson qv "$3" --argjson rv "$4" \
    '{callout_p: $c, ($p): $pv, ($q): $qv, ($r): $rv}'
}
changed_versions A5 "$changes"
expect A5 "every block of the new changes.md is at version $first" \
  "$(versions "$first" "$first" "$first" "$first")" '.'

doc_edit A5 "edit paragraph P" changes.md \
  '[{"op":"replace","find":"P sits in the callout.","with":"P sits in the callout, edited."}]'
p_version="$version"
changed_versions A5 "$changes"
expect A5 "after P's edit P and the callout are at $p_version, Q and R at $first" \
  "$(versions "$p_version" "$p_version" "$first" "$first")" '.'

doc_edit A5 "edit paragraph Q" changes.md \
  '[{"op":"replace","find":"Q stands alone.","with":"Q stands alone, edited."}]'
q_version="$version"
changed_versions A5 "$changes"
expect A5 "after Q's edit Q alone moves to $q_version" \
  "$(versions "$p_version" "$p_version" "$q_version" "$first")" '.'

for document in "spec $spec $spec_id" "cites.md $cites $cites_id" \
  "rollout.md $rollout $rollout_id" "changes.md $changes $changes_id"; do
  read -r name ref id <<<"$document"
  get "/api/v1/artifacts/$id/blocks"
  want_status 200 R6/A10 "read $name's blocks"
  jq -c '[.[].id] | sort' "$work/body" >"$work/listed.json" || fail R6/A10 "read $name's blocks" "$(body)"
  [[ "$(<"$work/listed.json")" != "[]" ]] || fail R6/A10 "$name has blocks" "GET …/blocks is []"
  get "/api/v1/references?to=$(q "$ref")&kind=part_of"
  want_status 200 R6/A10 "?to=$name&kind=part_of answers"
  expect R6/A10 "$name's part_of set equals its /blocks ids" "$(<"$work/listed.json")" \
    '[.edges[] | select(.kind == "part_of") | .node.block_id] | sort'
done

printf -- '- The first item cites nothing.\n- The second item cites %s\n' "$spec" >"$work/list.md"
upload R7 list.md "$work/list.md"
list="$doc_ref"
block_ids R7 list-md
id_for R7 "The second item cites $spec"
item_paragraph="$block_id"
get "/api/v1/issues/$key/artifacts/list-md/blocks"
want_status 200 R7 "read list.md's blocks"
expect R7 "the second item's text is a paragraph block" '["paragraph"]' \
  --arg id "$item_paragraph" '[.[] | select(.id == $id) | .type]'
get "/api/v1/references?from=$(q "$list")"
want_status 200 R7 "?from=list.md answers"
expect R7 "the mention in the second item starts at the item's paragraph" \
  "$(jq -cn --arg id "$item_paragraph" '[$id]')" \
  --arg spec "$spec" '[.edges[] | select(.kind == "mentions" and .node.ref == $spec) | .block.block_id]'

readonly defs='
  def facts: {made_by: [.made_by[] | {kind, id}], made_at: (.made_at != null),
    changed_by: [.changed_by[] | {kind, id}], changed_at: (.changed_at != null),
    parent: (.parent | del(.question_document)), parent_version};
  def same: {kind, id, made_by, made_at, changed_by, changed_at, parent, parent_version};
  def instant: capture("^(?<s>[^.Z+]+)(?<f>\\.[0-9]+)?(?<z>Z|[+-][0-9]{2}:[0-9]{2})$")
    | ((.s + "Z") | fromdateiso8601) + ((.f // "0") | tonumber)
      - (if .z == "Z" then 0
         else (.z[0:1] + "1" | tonumber) * ((.z[1:3] | tonumber) * 3600 + (.z[4:6] | tonumber) * 60)
         end);
'
me="$(jq -cn --arg s "$session" '[{kind: "session", id: $s}]')"

parent_of() {
  jq -cn --arg kind "$1" --arg id "$2" --arg ref "$3" --arg document "${4-}" \
    '{kind: $kind, id: $id, ref: $ref,
      question_document: (if $document == "" then null else $document end)}'
}

wanted() {
  jq -cnS --argjson made "$1" --argjson changed "$2" --argjson parent "$3" --argjson version "$4" \
    '{made_by: $made, made_at: true, changed_by: $changed, changed_at: true, parent: $parent,
      parent_version: $version}'
}

node_facts() {
  local section="${4:-R12}"
  get "/api/v1/references?to=$(q "$2")"
  want_status 200 "$section" "?to=$1 answers"
  expect "$section" "$1 carries its facts" "$3" "$defs .node | facts"
}

changed_later() {
  expect R12 "$1 is later than its making" true \
    "$defs (.node.changed_at | instant) > (.node.made_at | instant)"
}

node_of() {
  get "/api/v1/references?to=$(q "$2")"
  want_status 200 "$1" "?to=$2 answers"
  node="$(jq -cS "$defs .node | same" "$work/body")" || fail "$1" "read ?to=$2's node" "$(body)"
}

node_line() {
  local line
  line="$(grep '^Node: ' "$work/out")" || fail "$1" "$2" "no Node: line in: $(<"$work/out")"
  [[ "$line" != *$'\n'* ]] || fail "$1" "$2" "more than one Node: line in: $(<"$work/out")"
  [[ "$line" == "$3"*"$4"*"$5" ]] || fail "$1" "$2" "got $line"
  pass "$1" "$2"
}

printf 'Child spec paragraph for the facts check.\n\nSecond paragraph.\n' >"$work/child.md"
run R12 "create the child issue" issue --project "$project" --title "Block graph facts check" \
  --parent "$key" --spec-file "$work/child.md" --force
[[ "$(<"$work/out")" =~ Created\ ([A-Z][A-Z0-9]*-[0-9]+): ]] ||
  fail R12 "create the child issue" "no issue key in: $(<"$work/out")"
child="${BASH_REMATCH[1]}"
pass R12 "created $child under $key"
child_ref="dispatch://$child"
child_spec="$child_ref/spec"
run R12 "retitle $child" issue-update --issue "$child" --title "Block graph facts check, retitled"

recommendation="Should it stay open? Recommendation: no, the check resolves it when it ends."
run R12 "ask on $child" ask --issue "$child" \
  --question "The block graph check reads this ask's facts. $recommendation"
[[ "$(<"$work/out")" =~ Asked\ ([0-9a-f-]{36}) ]] ||
  fail R12 "ask on $child" "no ask id in: $(<"$work/out")"
ask="${BASH_REMATCH[1]}"
ask_ref="$child_ref/ask/$ask"
run R12 "reword the ask" edit-ask --ask "$ask" \
  --question "The block graph check reads this ask's facts, reworded. $recommendation"

get "/api/v1/issues/$child/artifacts/spec/text"
want_status 200 R12 "read $child's spec version"
anchored_version="$(jq -er '.version' "$work/body")" ||
  fail R12 "read $child's spec version" "$(body)"
run R12 "comment on a quote of $child's spec" comment --issue "$child" --artifact spec \
  --quote "Child spec paragraph" --body "Why this paragraph?"
[[ "$(<"$work/out")" =~ Posted\ comment\ ([0-9a-f-]{36}) ]] ||
  fail R12 "comment on a quote of $child's spec" "no comment id in: $(<"$work/out")"
head="${BASH_REMATCH[1]}"
head_ref="$child_ref/comment/$head"
run R12 "reply to the comment" comment --issue "$child" --reply-to "$head" \
  --body "Because the check reads it."
[[ "$(<"$work/out")" =~ Posted\ comment\ ([0-9a-f-]{36}) ]] ||
  fail R12 "reply to the comment" "no comment id in: $(<"$work/out")"
reply_ref="$child_ref/comment/${BASH_REMATCH[1]}"

run R12 "message on $child" message --issue "$child" --body "The block graph check posted this."
[[ "$(<"$work/out")" =~ Posted\ message\ ([0-9a-f-]{36}) ]] ||
  fail R12 "message on $child" "no message id in: $(<"$work/out")"
message="${BASH_REMATCH[1]}"
message_ref="$child_ref/message/$message"
run R12 "reply to the message" message --issue "$child" --in-reply-to "$message_ref" \
  --body "The block graph check replied to its own message."
[[ "$(<"$work/out")" =~ Posted\ message\ ([0-9a-f-]{36}) ]] ||
  fail R12 "reply to the message" "no message id in: $(<"$work/out")"
reply_message_ref="$child_ref/message/${BASH_REMATCH[1]}"

printf 'plain notes\n' >"$work/notes.txt"
upload R12 notes.txt "$work/notes.txt" "$child"
file_ref="$doc_ref"
base64 -d >"$work/pixel.png" <<<'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNkYPhfDwAChwGA60e6kgAAAABJRU5ErkJggg=='
upload R12 pixel.png "$work/pixel.png" "$child"
image_ref="$doc_ref"

of_child="$(parent_of issue "$child" "$child_ref")"
node_facts "$child" "$child_ref" \
  "$(wanted "$me" "$me" "$(parent_of issue "$key" "dispatch://$key")" null)"
changed_later "$child's last change, its retitle,"
node_facts "$child's spec" "$child_spec" "$(wanted "$me" "$me" "$of_child" null)"
child_spec_id="$(jq -er '.node.id' "$work/body")" || fail R12 "read $child's spec id" "$(body)"
node_facts "the file" "$file_ref" "$(wanted "$me" "$me" "$of_child" null)"
node_facts "the picture" "$image_ref" "$(wanted "$me" "$me" "$of_child" null)"
node_facts "the ask" "$ask_ref" "$(wanted "$me" "$me" "$of_child" null)"
changed_later "the ask's last change, its rewording,"
node_facts "the anchored comment" "$head_ref" \
  "$(wanted "$me" "$me" "$(parent_of artifact "$child_spec_id" "$child_spec" "$child_spec_id")" "$anchored_version")"
node_facts "the reply" "$reply_ref" \
  "$(wanted "$me" "$me" "$(parent_of comment "$head" "$head_ref" "$child_spec_id")" null)"
node_facts "the message" "$message_ref" "$(wanted "$me" "$me" "$of_child" null)"
node_facts "the reply message" "$reply_message_ref" \
  "$(wanted "$me" "$me" "$(parent_of message "$message" "$message_ref" "$child_spec_id")" null)"

node_facts "paragraph P of changes.md" "$(block_ref "$changes" "$p")" \
  "$(wanted "$me" "$me" "$(parent_of artifact "$changes_id" "$changes" "$changes_id")" "$p_version")"
node_facts "paragraph R of changes.md" "$(block_ref "$changes" "$r")" \
  "$(wanted "$me" "$me" "$(parent_of artifact "$changes_id" "$changes" "$changes_id")" "$first")"
expect R12 "paragraph R, never edited, was last changed when it was made" true \
  '.node.made_at == .node.changed_at'
node_facts "the removed pin $pin" "$pin" \
  "$(wanted "$me" "$me" "$(parent_of artifact "$spec_id" "$spec" "$spec_id")" "$((removed_in - 1))")"

node_of R12 "$head_ref"
get "/api/v1/references?from=$(q "$reply_ref")"
want_status 200 R12 "?from=<reply> answers"
expect R12 "?from=<reply>'s replies_to node is the comment as its own reference reads it" \
  "[$node]" "$defs"'[.edges[] | select(.kind == "replies_to") | .node | same]'
get "/api/v1/references?from=$(q "$ask_ref")&kind=followed_by"
want_status 200 R12 "?from=<ask>&kind=followed_by answers"
expect R12 "the session following the ask carries its store row's facts: made by itself, no parent" \
  "$(jq -cnS --arg s "$session" --argjson facts "$(wanted "$me" "$me" null null)" \
    '[{kind: "session", id: $s} + $facts]')" \
  "$defs"'[.edges[] | select(.kind == "followed_by") | .node | {kind, id} + facts]'
expect R12 "the session following the ask, never changed, was last changed when it was made" true \
  '[.edges[] | select(.kind == "followed_by") | .node | .made_at == .changed_at] == [true]'
node_of R12 "$(block_ref "$list" "$item_paragraph")"
get "/api/v1/references?from=$(q "$list")"
want_status 200 R12 "?from=list.md answers"
expect R12 "R7's mention starts at a block carrying the block's own facts" "[$node]" \
  --arg spec "$spec" \
  "$defs"'[.edges[] | select(.kind == "mentions" and .node.ref == $spec) | .block | same]'
node_of R12 "$rollout"
rollout_node="$node"
node_of R12 "$spec"
spec_node="$node"
node_of R12 "$(block_ref "$spec" hold_line)"
hold_node="$node"
get "/api/v1/block-links?from=$(q "$rollout")&to=$(q "$spec")"
want_status 200 R12 "block-links rollout.md -> spec answers"
expect R12 "block-links' from is rollout.md as its own reference reads it" "$rollout_node" \
  "$defs .from | same"
expect R12 "block-links' to is the spec as its own reference reads it" "$spec_node" \
  "$defs .to | same"
expect R12 "every link's two ends carry all six facts" true \
  '[.links[] | .from, .to | has("made_by") and has("made_at") and has("changed_by")
    and has("changed_at") and has("parent") and has("parent_version")] | length == 4 and all'
expect R12 "the link to hold_line ends at the block as its own reference reads it" "[$hold_node]" \
  "$defs"'[.links[] | select(.to.block_id == "hold_line") | .to | same]'

component_node() {
  local component_ref="dispatch://$component_project/component/$component"
  local component_parent_ref="dispatch://$component_project/component/$component_parent"
  local component_parent_node of_parent
  node_of R12 "$component_parent_ref"
  component_parent_node="$node"
  of_parent="$(parent_of component "$component_project/$component_parent" "$component_parent_ref")"
  get "/api/v1/references?to=$(q "$component_ref")"
  want_status 200 R12 "?to=$component_ref answers"
  if [[ "$1" == recorded ]]; then
    expect R12 "component $component carries its facts, its times recorded at the import" \
      "$(wanted '[]' '[]' "$of_parent" null)" "$defs .node | facts"
  else
    expect R12 "component $component carries its facts" \
      "$(jq -cnS --argjson parent "$of_parent" '{made_by: [], changed_by: [], parent: $parent,
        parent_version: null, times: [true, true]}')" \
      '.node | {made_by, changed_by, parent: (.parent | del(.question_document)),
        parent_version,
        times: [has("made_at"), has("changed_at")]}'
  fi
  get "/api/v1/references?from=$(q "$component_ref")&kind=part_of"
  want_status 200 R12 "?from=$component_ref&kind=part_of answers"
  expect R12 "component $component is part of $component_parent as its own reference reads it" \
    "[$component_parent_node]" "$defs"'[.edges[] | select(.kind == "part_of") | .node | same]'
}

read_source_projects() {
  local listing total sources key
  local -a keys projects=()
  source_projects=()
  while :; do
    get "/api/v2/projects?limit=200&offset=${#projects[@]}"
    want_status 200 R12 "list the projects"
    listing="$(jq -er '"\(.total | numbers) \([.items[].key] | join(" "))"' "$work/body")" ||
      fail R12 "list the projects" "$(body)"
    read -r total listing <<<"$listing"
    read -ra keys <<<"$listing"
    ((${#keys[@]})) || break
    projects+=("${keys[@]}")
    ((${#projects[@]} < total)) || break
  done
  for key in "${projects[@]}"; do
    get "/api/v2/projects/$key/architecture-sources?limit=1"
    want_status 200 R12 "list the architecture sources of $key"
    sources="$(jq -er '.total | numbers' "$work/body")" ||
      fail R12 "list the architecture sources of $key" "$(body)"
    ((sources == 0)) || source_projects+=("$key")
  done
}

case "$component_source" in
  fixture)
    [[ -n "$dev_login" ]] || fail R12 component \
      "COMPONENT_SOURCE=fixture adds an architecture source, a write of a setting, which needs the settings scope: set DEV_SIGNIN_LOGIN, whose person holds it"
    dev_signin R12
    arch_repo="acme/r12-arch"
    jq -cn --arg repo "$arch_repo" '{($repo): {contents: "read", installation_id: 367, files: {
      "platform.md": "---\ntitle: Platform\n---\nEverything that runs.\n",
      "web.md": "---\ntitle: Web\nparent: platform\n---\nThe web front end.\n"}}}' \
      >"$work/repos.json"
    status="$(curl -sS -X PUT -o "$work/body" -w '%{http_code}' \
      -H 'Content-Type: application/json' --data-binary "@$work/repos.json" \
      "http://127.0.0.1:$FAKE_GITHUB_PORT/__fixture/repos" 2>"$work/curl")" ||
      status="curl failed: $(<"$work/curl")"
    want_status 200 R12 "seed the fake GitHub with $arch_repo"
    source_path="/api/v2/projects/$project/architecture-sources/$arch_repo"
    person_send PUT "$source_path" '{"branch": "main"}'
    want_status 200 R12 "add $arch_repo as an architecture source of $project"
    send POST "/api/v2/projects/$project/architecture-syncs" \
      "$(jq -cn --arg repo "$arch_repo" '{repos: [$repo]}')"
    want_status 200 R12 "sync $arch_repo"
    expect R12 "the sync of $arch_repo imports its two components" '[null,2]' \
      '.items[0] | [.last_error, .components]'
    component_project="$project"
    component=web
    component_parent=platform
    component_node recorded
    ;;
  existing)
    read_source_projects
    ((${#source_projects[@]})) || fail R12 component \
      "this server has no architecture source: COMPONENT_SOURCE=existing needs one"
    pick=""
    for component_project in "${source_projects[@]}"; do
      get "/api/v2/projects/$component_project/architecture"
      want_status 200 R12 "read $component_project's architecture"
      pick="$(jq -r '[.components[].id] as $ids
        | first(.components[] | select(.parent != null and (.parent | IN($ids[])))
          | "\(.id) \(.parent)") // empty' "$work/body")" ||
        fail R12 "read $component_project's architecture" "$(body)"
      [[ -z "$pick" ]] || break
    done
    [[ -n "$pick" ]] || fail R12 component "no project with an architecture source has a \
component with a parent: COMPONENT_SOURCE=existing needs one"
    read -r component component_parent <<<"$pick"
    component_node unrecorded
    ;;
  none)
    read_source_projects
    ((${#source_projects[@]} == 0)) || fail R12 component \
      "these projects have architecture sources, so run with COMPONENT_SOURCE=existing: ${source_projects[*]}"
    pass R12 "component: this server has no architecture source, so it holds no component node"
    ;;
  "")
    printf 'SKIP: R12 component: COMPONENT_SOURCE is unset, so no component node is read; set it to fixture (with FAKE_GITHUB_PORT), existing or none to read one\n'
    ;;
esac

run R12 "dispatch read --ref <anchored comment>" read --ref "$head_ref"
node_line R12 "dispatch read --ref <anchored comment> prints its facts" \
  "Node: comment $head_ref · made by session $session" " at " \
  " · part of $child_spec (version $anchored_version)"
run R12 "dispatch read --ref <paragraph P>" read --ref "$(block_ref "$changes" "$p")"
node_line R12 "dispatch read --ref <paragraph P> prints its facts" \
  "Node: block $(block_ref "$changes" "$p") · made by session $session" " at " \
  " · part of $changes (version $p_version)"
run R12 "dispatch read --issue $child" read --issue "$child"
node_line R12 "dispatch read --issue $child prints its facts" \
  "Node: issue $child_ref · made by session $session" " · changed by session $session" \
  " · part of dispatch://$key"

get "/api/v1/artifacts/$spec_id/references"
want_status 200 older-route "GET /artifacts/<spec>/references answers"
expect older-route "referenced_by keeps rollout.md" 1 \
  --arg d "$rollout_id" '[.referenced_by[] | select(.kind == "artifact" and .id == $d)] | length'

agent_actor="$(jq -cn --arg s "$session" '{kind: "session", id: $s}')"
run A7 "comment X of two paragraphs" comment --issue "$key" --body $'Alpha.\n\nBeta.'
posted A7 "comment X of two paragraphs" comment
cx="$posted"
cx_ref="dispatch://$key/comment/$cx"
cx_b2="$cx_ref#b-b2"
run A7 "reply to X's block b2" comment --issue "$key" --reply-to "$cx_b2" --body "On Beta alone."
posted A7 "reply to X's block b2" comment
block_reply="$posted"
block_reply_ref="dispatch://$key/comment/$block_reply"
run A7 "reply to the whole of X" comment --issue "$key" --reply-to "$cx" --body "On all of X."
posted A7 "reply to the whole of X" comment
plain_reply="$posted"
plain_reply_ref="dispatch://$key/comment/$plain_reply"

get "/api/v1/references?to=$(q "$cx_b2")&kind=replies_to"
want_status 200 A7 "?to=X#b-b2&kind=replies_to answers"
expect A7 "?to=X#b-b2&kind=replies_to is the one reply naming b2" "[\"$block_reply\"]" \
  '[.edges[].node.id]'
get "/api/v1/references?to=$(q "$cx_ref")&kind=replies_to"
want_status 200 A7 "?to=X&kind=replies_to answers"
expect A7 "?to=X&kind=replies_to lists the reply naming b2 once, under b2, and the plain reply" \
  "$(jq -cn --arg b "$block_reply" --arg p "$plain_reply" '[[$b, "b2"], [$p, null]] | sort')" \
  '[.edges[] | [.node.id, .block.block_id]] | sort'
get "/api/v1/references?from=$(q "$plain_reply_ref")&kind=replies_to"
want_status 200 A7 "?from=<plain reply>&kind=replies_to answers"
expect A7 "the plain reply's replies_to edge goes to X itself" "[[\"comment\",\"$cx\"]]" \
  '[.edges[] | [.node.kind, .node.id]]'
get "/api/v1/comments/$block_reply"
want_status 200 A7 "read the reply naming b2"
expect A7 "the reply naming b2 carries reply_block b2 with its text" \
  "$(jq -cn --arg r "$cx_b2" '["b2", $r, "Beta.", false]')" \
  '.comment.reply_block | [.block_id, .ref, .text, .removed]'
get "/api/v1/comments/$plain_reply"
want_status 200 A7 "read the plain reply"
expect A7 "the plain reply's reply_block is null" "[\"$cx\",null]" \
  '[.comment.reply_to, .comment.reply_block]'
run A7 "dispatch read --ref <reply naming b2>" read --ref "$block_reply_ref"
grep -qxF 'Re: block b2: Beta.' "$work/out" ||
  fail A7 "dispatch read --ref <reply naming b2> prints Re: block b2: Beta." "$(<"$work/out")"
pass A7 "dispatch read --ref <reply naming b2> prints Re: block b2: Beta."
run A7 "dispatch read --ref <plain reply>" read --ref "$plain_reply_ref"
if grep -q '^Re: block' "$work/out"; then
  fail A7 "dispatch read --ref <plain reply> quotes no block" "$(<"$work/out")"
fi
pass A7 "dispatch read --ref <plain reply> quotes no block"

run A7 "message M of two paragraphs" message --issue "$key" --body $'Gamma.\n\nDelta.'
posted A7 "message M of two paragraphs" message
mx="$posted"
mx_ref="dispatch://$key/message/$mx"
mx_b2="$mx_ref#b-b2"
run A7 "message reply to M's block b2" message --issue "$key" --in-reply-to "$mx_b2" \
  --body "On Delta alone."
posted A7 "message reply to M's block b2" message
message_block_reply="$posted"
message_block_reply_ref="dispatch://$key/message/$message_block_reply"
run A7 "message reply to the whole of M" message --issue "$key" --in-reply-to "$mx_ref" \
  --body "On all of M."
posted A7 "message reply to the whole of M" message
message_plain_reply="$posted"

get "/api/v1/references?to=$(q "$mx_b2")&kind=replies_to"
want_status 200 A7 "?to=M#b-b2&kind=replies_to answers"
expect A7 "?to=M#b-b2&kind=replies_to is the one message reply naming b2" \
  "[\"$message_block_reply\"]" '[.edges[].node.id]'
get "/api/v1/references?to=$(q "$mx_ref")&kind=replies_to"
want_status 200 A7 "?to=M&kind=replies_to answers"
expect A7 "?to=M&kind=replies_to lists the reply naming b2 once, under b2, and the plain reply" \
  "$(jq -cn --arg b "$message_block_reply" --arg p "$message_plain_reply" \
    '[[$b, "b2", "block"], [$p, null, "message"]] | sort')" \
  '[.edges[] | [.node.id, .block.block_id, .node.parent.kind]] | sort'
get "/api/v1/messages/$mx"
want_status 200 A7 "read M's thread"
expect A7 "the message reply naming b2 carries reply_block b2, the plain one none" \
  "$(jq -cn --arg r "$mx_b2" '[["b2", $r, "Delta.", false], null]')" \
  --arg b "$message_block_reply" --arg p "$message_plain_reply" \
  '[(.replies[] | select(.id == $b) | .reply_block | [.block_id, .ref, .text, .removed]),
    (.replies[] | select(.id == $p) | .reply_block)]'
run A7 "dispatch read --ref <message reply naming b2>" read --ref "$message_block_reply_ref"
grep -qxF 'Re: block b2: Delta.' "$work/out" ||
  fail A7 "dispatch read --ref <message reply naming b2> prints Re: block b2: Delta." \
    "$(<"$work/out")"
pass A7 "dispatch read --ref <message reply naming b2> prints Re: block b2: Delta."

send POST "/api/v1/issues/$key/comments" "$(jq -cn --arg x "$cx" --argjson a "$agent_actor" \
  '{body: "On a block X lacks.", reply_to: $x, reply_to_block: "b9", actor: $a}')"
want_status 400 A7 "a reply_to_block of b9"
expect A7 "a reply_to_block of b9 answers 400 INVALID_COMMENT naming b9" true \
  '.code == "INVALID_COMMENT" and (.error | contains("reply_to_block b9 "))'
send POST "/api/v1/issues/$key/messages" "$(jq -cn --arg m "$mx" --argjson a "$agent_actor" \
  '{body: "On a block M lacks.", in_reply_to: $m, in_reply_to_block: "b9", actor: $a}')"
want_status 400 A7 "an in_reply_to_block of b9"
expect A7 "an in_reply_to_block of b9 answers 400 INVALID_MESSAGE naming b9" true \
  '.code == "INVALID_MESSAGE" and (.error | contains("in_reply_to_block b9 "))'

run "A10 comment" "comment citing the spec from its second paragraph" comment --issue "$key" \
  --body "$(printf 'This paragraph cites nothing.\n\nThis one cites %s' "$spec")"
posted "A10 comment" "comment citing the spec from its second paragraph" comment
citing="$posted"
get "/api/v1/references?from=$(q "dispatch://$key/comment/$citing")"
want_status 200 "A10 comment" "?from=<comment> answers"
expect "A10 comment" "?from=<comment> lists its mention of the spec, starting at block b2" \
  "$(jq -cn --arg s "$spec" --arg c "$citing" '[[$s, "b2", $c]]')" \
  '[.edges[] | select(.kind == "mentions") | [.node.ref, .block.block_id, .block.parent.id]]'
get "/api/v1/references?to=$(q "$spec")"
want_status 200 "A10 comment" "?to=<spec> answers"
expect "A10 comment" "?to=<spec> lists block b2 of the comment, part of the comment" \
  "$(jq -cn --arg c "$citing" '[["mentions", "block", "comment/\($c)#b2", "b2"]]')" \
  --arg c "$citing" \
  '[.edges[] | select(.node.parent.id == $c) | [.kind, .node.kind, .node.id, .node.block_id]]'

node_facts "block b2 of comment X" "$cx_b2" \
  "$(wanted "$me" "$me" "$(parent_of comment "$cx" "$cx_ref" "$spec_id")" 1)" A11
expect A11 "block b2 of comment X, never edited, was last changed when it was made" true \
  '.node.made_at == .node.changed_at'
node_facts "block b1 of message M" "$mx_ref#b-b1" \
  "$(wanted "$me" "$me" "$(parent_of message "$mx" "$mx_ref" "$spec_id")" null)" A11
node_facts "the reply naming b2 of X" "$block_reply_ref" \
  "$(wanted "$me" "$me" "$(parent_of block "comment/$cx#b2" "$cx_b2" "$spec_id")" null)" A11
node_facts "the message reply naming b2 of M" "$message_block_reply_ref" \
  "$(wanted "$me" "$me" "$(parent_of block "message/$mx#b2" "$mx_b2" "$spec_id")" null)" A11

node_of A11 "$cx_b2"
get "/api/v1/references?from=$(q "$block_reply_ref")&kind=replies_to"
want_status 200 A11 "?from=<reply naming b2>&kind=replies_to answers"
expect A11 "?from=<reply naming b2>'s block end is b2 as its own reference reads it" "[$node]" \
  "$defs"'[.edges[] | select(.node.kind == "block") | .node | same]'
get "/api/v1/references?to=$(q "$cx_ref")&kind=part_of"
want_status 200 A11 "?to=X&kind=part_of answers"
expect A11 "?to=X&kind=part_of lists b2 as its own reference reads it" "[$node]" \
  "$defs"'[.edges[] | select(.node.block_id == "b2") | .node | same]'
node_of A11 "$mx_ref#b-b1"
get "/api/v1/references?to=$(q "$mx_ref")&kind=part_of"
want_status 200 A11 "?to=M&kind=part_of answers"
expect A11 "?to=M&kind=part_of lists b1 as its own reference reads it" "[$node]" \
  "$defs"'[.edges[] | select(.node.block_id == "b1") | .node | same]'

run A11 "dispatch read --ref <X#b-b2>" read --ref "$cx_b2"
grep -qxF "Block b2 of comment $cx (changed in revision 1):" "$work/out" ||
  fail A11 "dispatch read --ref <X#b-b2> names the block and its comment" "$(<"$work/out")"
pass A11 "dispatch read --ref <X#b-b2> names the block and its comment"
node_line A11 "dispatch read --ref <X#b-b2> prints its facts" \
  "Node: block $cx_b2 · made by session $session" " at " " · part of $cx_ref (revision 1)"
run A11 "dispatch read --ref <M#b-b1>" read --ref "$mx_ref#b-b1"
node_line A11 "dispatch read --ref <M#b-b1> prints its facts" \
  "Node: block $mx_ref#b-b1 · made by session $session" " at " " · part of $mx_ref"

if [[ -n "$dev_login" ]]; then
  dev_signin A13
fi

person_comment() {
  person_send POST "/api/v1/issues/$key/comments" "$(jq -cn --arg b "$3" '{body: $b}')"
  want_status 201 "$1" "$2"
  expect "$1" "$2, as $dev_login" "$(jq -cn --arg l "$dev_login" '["user", $l]')" \
    '[.author.kind, .author.id]'
  posted="$(jq -er '.id' "$work/body")" || fail "$1" "$2" "no comment id: $(body)"
}

edit_comment() {
  get "/api/v1/comments/$3/blocks"
  want_status 200 "$1" "read comment $3's blocks before: $2"
  jq -ce --arg body "$4" --argjson starts "$5" '
    select(.indexed) | (.blocks | map({key: .id, value: .text}) | from_entries) as $texts
    | {body: $body, base_revision: .revision,
       blocks: ([$starts | to_entries[] | (.value // $texts[.key]) as $start
         | {id: .key, from: ($body | index($start))}] | sort_by(.from))}
    | select(all(.blocks[]; .from != null))' "$work/body" >"$work/edit.json" ||
    fail "$1" "$2" "cannot carry $5 into the new body from: $(body)"
  person_send PATCH "/api/v1/comments/$3" "$(<"$work/edit.json")"
  want_status 200 "$1" "$2"
  expect "$1" "$2: the comment holds the new body" "$(jq -cn --arg b "$4" '$b')" '.body'
  get "/api/v1/comments/$3/blocks"
  want_status 200 "$1" "read comment $3's blocks after: $2"
  revision="$(jq -er 'select(.indexed) | .revision' "$work/body")" ||
    fail "$1" "read comment $3's blocks after: $2" "not indexed: $(body)"
}

reply_block_is() {
  get "/api/v1/comments/$a13_reply"
  want_status 200 A13 "read the reply after $1"
  expect A13 "after $1 the reply names b2: \"$2\", removed $3" \
    "$(jq -cn --arg t "$2" --argjson r "$3" '["b2", $t, $r]')" \
    '.comment.reply_block | [.block_id, .text, .removed]'
}

if [[ -z "$dev_login" ]]; then
  printf 'SKIP: A13 PATCH /api/v1/comments/{id} is sent only by the comment author, and the comments A13 edits are ones a person wrote, and this server has no dev sign-in: DEV_SIGNIN_LOGIN is unset; on a server with /auth/_dev/signin, set it to a login to run A13\n'
else
  person_comment A13 "the person writes a comment of three paragraphs" \
    $'First.\n\nSecond.\n\nThird.'
  person_cited="$posted"
  get "/api/v1/comments/$person_cited/blocks"
  want_status 200 A13 "read the comment's blocks"
  expect A13 "GET …/blocks gives revision 1 and each block's id, UTF-16 range and text" \
    '[1,[["b1",0,6,"First."],["b2",8,15,"Second."],["b3",17,23,"Third."]]]' \
    '[.revision, [.blocks[] | [.id, .from, .to, .text]]]'
  send POST "/api/v1/issues/$key/comments" \
    "$(jq -cn --arg c "$person_cited" --argjson a "$agent_actor" \
      '{body: "On the second paragraph.", reply_to: $c, reply_to_block: "b2", actor: $a}')"
  want_status 201 A13 "an agent replies to block b2 of the person's comment"
  a13_reply="$(jq -er '.id' "$work/body")" ||
    fail A13 "an agent replies to block b2 of the person's comment" "no comment id: $(body)"
  reply_block_is "the reply" "Second." false

  edit_comment A13 "move b2 first" "$person_cited" $'Second.\n\nFirst.\n\nThird.' \
    '{"b1": null, "b2": null, "b3": null}'
  expect A13 "the move keeps b2's text and its changed revision 1" '[["b2","Second.",1]]' \
    '[.blocks[] | select(.id == "b2") | [.id, .text, .changed_revision]]'
  reply_block_is "the move" "Second." false

  edit_comment A13 "reword b2" "$person_cited" $'Second, reworded.\n\nFirst.\n\nThird.' \
    '{"b1": null, "b2": "Second, reworded.", "b3": null}'
  expect A13 "the reword changes b2 in revision $revision" "[$revision]" \
    '[.blocks[] | select(.id == "b2") | .changed_revision]'
  reply_block_is "the reword" "Second, reworded." false

  edit_comment A13 "split b2" "$person_cited" $'Second,\n\nreworded.\n\nFirst.\n\nThird.' \
    '{"b1": null, "b2": "Second,", "b3": null}'
  expect A13 "the split keeps b2 on its first part and gives the second a new id" \
    '[["b2","Second,"],["b4","reworded."],["b1","First."],["b3","Third."]]' \
    '[.blocks[] | [.id, .text]]'
  reply_block_is "the split" "Second," false

  edit_comment A13 "delete b2" "$person_cited" $'reworded.\n\nFirst.\n\nThird.' \
    '{"b1": null, "b3": null, "b4": null}'
  expect A13 "the deletion leaves no block b2" '[]' '[.blocks[] | select(.id == "b2")]'
  reply_block_is "the deletion" "Second," true

  edit_comment A13 "write b2's text back" "$person_cited" \
    $'Second,\n\nreworded.\n\nFirst.\n\nThird.' '{"b1": null, "b3": null, "b4": null}'
  expect A13 "writing the text back restores b2" \
    '[["b2","Second,"],["b4","reworded."],["b1","First."],["b3","Third."]]' \
    '[.blocks[] | [.id, .text]]'
  b2_changed="$(jq -er '.blocks[] | select(.id == "b2") | .changed_revision' "$work/body")" ||
    fail A13 "read b2's changed revision" "$(body)"
  reply_block_is "the restore" "Second," false

  html_body=$'Second,\n\nreworded.\n\nFirst.\n\nThird.\n\n<div>\nx\n</div>'
  edit_comment A13 "add block HTML after the last paragraph" "$person_cited" "$html_body" \
    '{"b1": null, "b2": null, "b3": null, "b4": null}'
  expect A13 "block HTML added elsewhere keeps b2's changed revision $b2_changed" \
    "[$b2_changed]" '[.blocks[] | select(.id == "b2") | .changed_revision]'
  get "/api/v1/comments/$person_cited"
  want_status 200 A13 "read the comment holding block HTML"
  expect A13 "the edited body holding block HTML reads back byte for byte" \
    "$(jq -cn --arg b "$html_body" '$b')" '.comment.body'
  reply_block_is "block HTML was added" "Second," false

  html_comment_body=$'Above.\n\n<div>\nx\n</div>\n\nBelow.'
  person_comment A13 "the person writes a comment holding block HTML" "$html_comment_body"
  html_comment="$posted"
  get "/api/v1/comments/$html_comment"
  want_status 200 A13 "read the comment holding block HTML"
  expect A13 "a body holding block HTML reads back byte for byte" \
    "$(jq -cn --arg b "$html_comment_body" '$b')" '.comment.body'
  get "/api/v1/comments/$html_comment/blocks"
  want_status 200 A13 "read the blocks of the comment holding block HTML"
  expect A13 "a body holding block HTML splits at blank lines into text blocks" \
    "$(jq -cn '[["text", "Above."], ["text", "<div>\nx\n</div>"], ["text", "Below."]]')" \
    '[.blocks[] | [.type, .text]]'

  get "/api/v1/comments/$person_cited/blocks"
  want_status 200 A13 "read the comment's revision"
  person_send PATCH "/api/v1/comments/$person_cited" \
    "$(jq -c '{body: "Unknown.", base_revision: .revision, blocks: [{id: "b9", from: 0}]}' \
      "$work/body")"
  want_status 400 A13 "a blocks entry with an unknown id"
  expect A13 "a blocks entry with an unknown id answers 400 INVALID_COMMENT naming b9" true \
    '.code == "INVALID_COMMENT" and (.error | contains("\"b9\""))'
  get "/api/v1/comments/$person_cited"
  want_status 200 A13 "read the comment after the refused edit"
  expect A13 "the refused edit leaves the body" "$(jq -cn --arg b "$html_body" '$b')" \
    '.comment.body'
fi

get "/api/v1/references?to=$(q "$mx_ref#b-b1@v1")"
want_status 400 "A15 comment" "?to=<message block>@v1"
expect "A15 comment" "a pinned message block on ?to= answers 400 INVALID_REFERENCE" \
  '"INVALID_REFERENCE"' '.code'
if [[ -z "$dev_login" ]]; then
  printf 'SKIP: A15 comment PATCH /api/v1/comments/{id} is sent only by the comment author, and the comments A15 edits are ones a person wrote, and this server has no dev sign-in: DEV_SIGNIN_LOGIN is unset; on a server with /auth/_dev/signin, set it to a login to run A15 comment\n'
else
  person_comment "A15 comment" "the person writes comment Y of two paragraphs" $'Alpha.\n\nBeta.'
  y="$posted"
  y_b2="dispatch://$key/comment/$y#b-b2"
  get "/api/v1/comments/$y/blocks"
  want_status 200 "A15 comment" "read Y's revision"
  y_version="$(jq -er '.revision' "$work/body")" || fail "A15 comment" "read Y's revision" "$(body)"
  y_pin="$y_b2@v$y_version"
  run "A15 comment" "an agent's comment links Y's b2 unpinned and pinned" comment --issue "$key" \
    --body "Unpinned $y_b2, pinned $y_pin."
  get "/api/v1/references?to=$(q "$y_pin")"
  want_status 200 "A15 comment" "?to=Y#b-b2@vN answers"
  expect "A15 comment" "?to=Y#b-b2@vN has pin.state unchanged at revision $y_version" \
    "$(jq -cn --argjson n "$y_version" '["unchanged", $n, "Beta."]')" \
    '[.node.pin.state, .node.pin.version, .node.pin.text]'
  expect "A15 comment" "?to=Y#b-b2@vN lists the agent's one mention" 1 \
    '[.edges[] | select(.kind == "mentions")] | length'

  edit_comment "A15 comment" "reword Y's b2" "$y" $'Alpha.\n\nBeta, reworded.' \
    '{"b1": null, "b2": "Beta, reworded."}'
  get "/api/v1/references?to=$(q "$y_pin")"
  want_status 200 "A15 comment" "?to=Y#b-b2@vN answers after the reword"
  expect "A15 comment" "?to=Y#b-b2@vN has pin.state changed with revision $y_version's text" \
    "$(jq -cn --argjson n "$y_version" '["changed", $n, "Beta."]')" \
    '[.node.pin.state, .node.pin.version, .node.pin.text]'
  expect "A15 comment" "?to=Y#b-b2@vN has the unpinned text the new text" '"Beta, reworded."' \
    '.node.text'
  get "/api/v1/references?to=$(q "$y_b2")"
  want_status 200 "A15 comment" "?to=Y#b-b2 answers after the reword"
  expect "A15 comment" "?to=Y#b-b2 reads the new text and no pin" '["Beta, reworded.",null]' \
    '[.node.text, .node.pin]'

  edit_comment "A15 comment" "delete Y's b2" "$y" 'Alpha.' '{"b1": null}'
  y_removed_in="$revision"
  get "/api/v1/references?to=$(q "$y_pin")"
  want_status 200 "A15 comment" "?to=Y#b-b2@vN answers after the deletion"
  expect "A15 comment" "?to=Y#b-b2@vN has pin.state removed with removed_version $y_removed_in" \
    "[\"removed\",$y_removed_in]" '[.node.pin.state, .node.pin.removed_version]'
  run "A15 comment" "dispatch read --ref Y#b-b2@vN" read --ref "$y_pin"
  grep -q "^Removed in revision $y_removed_in\.$" "$work/out" ||
    fail "A15 comment" "dispatch read --ref Y#b-b2@vN prints Removed in revision" \
      "$(<"$work/out")"
  pass "A15 comment" "dispatch read --ref Y#b-b2@vN prints Removed in revision $y_removed_in"
  get "/api/v1/references?to=$(q "$y_b2")"
  want_status 404 "A15 comment" "?to=Y#b-b2 of the deleted block"
  pass "A15 comment" "?to=Y#b-b2 of the deleted block is 404"
fi


ask_parts() {
  local part
  get "/api/v1/asks/$3"
  want_status 200 "$1" "$2"
  parts_revision="$(jq -er '.ask.revision' "$work/body")" ||
    fail "$1" "$2" "no revision of the ask's parts: $(body)"
  mapfile -t option_parts < <(jq -r '.ask.options[] | .id // ""' "$work/body")
  answer_part="$(jq -r '.ask.answer.id // ""' "$work/body")"
  for part in ${option_parts[@]+"${option_parts[@]}"}; do
    [[ -n "$part" ]] || fail "$1" "$2" "an option carries no part id: $(body)"
  done
}

part_node() {
  get "/api/v1/references?to=$(q "$4")"
  want_status 200 "$1" "$2"
  expect "$1" "$2" \
    "$(jq -cn --arg a "$3" --arg b "$5" --arg r "$4" --arg t "$6" --argjson v "$parts_revision" \
      '["block", "ask/\($a)#\($b)", $b, $r, $t, "ask", $a, $v]')" \
    '[.node.kind, .node.id, .node.block_id, .node.ref, .node.text, .node.parent.kind,
      .node.parent.id, .node.changed_version]'
}

run A6 "an ask for three links to name" ask --issue "$key" \
  --question "The block graph check names this ask from the question, an option and the answer of \
another ask, to read that one written link is counted once. $recommendation"
[[ "$(<"$work/out")" =~ Asked\ ([0-9a-f-]{36}) ]] ||
  fail A6 "an ask for three links to name" "no ask id in: $(<"$work/out")"
named_ask="${BASH_REMATCH[1]}"
named_ref="dispatch://$key/ask/$named_ask"

parts_question="Which day does the block graph check ship the ask parts on? Recommendation: Monday, \
so this check reads a part before the week's reviews."
monday="Monday — Ship at the start of the week."
tuesday="Tuesday — Ship once the review lands."
reworded_tuesday="Tuesday — Ship once the review lands and the queue is green."
run A6 "the ask whose parts the check reads" ask --issue "$child" --question "$parts_question" \
  --option "Monday: Ship at the start of the week." \
  --option "Tuesday: Ship once the review lands."
[[ "$(<"$work/out")" =~ Asked\ ([0-9a-f-]{36}) ]] ||
  fail A6 "the ask whose parts the check reads" "no ask id in: $(<"$work/out")"
parts_ask="${BASH_REMATCH[1]}"
parts_ref="$child_ref/ask/$parts_ask"

ask_parts A6 "read the ask's parts" "$parts_ask"
[[ "${#option_parts[@]}" == 2 ]] ||
  fail A6 "the ask's read names each option's part" "its options are ${option_parts[*]-none}"
[[ "$parts_revision" == 1 ]] ||
  fail A6 "the ask's parts are at revision 1" "the read ask's revision is $parts_revision"
monday_part="${option_parts[0]}"
tuesday_part="${option_parts[1]}"
pass A6 "the ask's read names each option's part ($monday_part, $tuesday_part) at revision 1"
monday_ref="$(block_ref "$parts_ref" "$monday_part")"
tuesday_ref="$(block_ref "$parts_ref" "$tuesday_part")"

get "/api/v1/references?to=$(q "$parts_ref")&kind=part_of"
want_status 200 A6 "?to=<ask>&kind=part_of answers"
expect A6 "?to=<ask>&kind=part_of lists its two options and one part more, its question" \
  "$(jq -cnS --arg m "$monday_part" --arg t "$tuesday_part" '{parts: 3, options: [$m, $t] | sort}')" \
  --arg m "$monday_part" --arg t "$tuesday_part" \
  '[.edges[] | select(.kind == "part_of") | .node.block_id] as $ids
   | {parts: ($ids | length), options: ($ids | map(select(. == $m or . == $t)) | sort)}'
question_part="$(jq -er --arg m "$monday_part" --arg t "$tuesday_part" \
  'first(.edges[] | select(.kind == "part_of") | .node.block_id | select(. != $m and . != $t))' \
  "$work/body")" ||
  fail A6 "the question is a part of the ask" "the parts are $(body)"
question_ref="$(block_ref "$parts_ref" "$question_part")"

part_node A6 "the question reads by its own reference" "$parts_ask" "$question_ref" \
  "$question_part" "$parts_question"
part_node A6 "the first option reads by its own reference" "$parts_ask" "$monday_ref" \
  "$monday_part" "$monday"
part_node A6 "the second option reads by its own reference" "$parts_ask" "$tuesday_ref" \
  "$tuesday_part" "$tuesday"

run A6 "a comment citing the first option" comment --issue "$child" \
  --body "We take $monday_ref."
posted A6 "a comment citing the first option" comment
citing="$posted"
citing_ref="$child_ref/comment/$citing"
get "/api/v1/references?to=$(q "$monday_ref")"
want_status 200 A6 "?to=<first option> answers"
expect A6 "?to=<first option> lists the comment's block, part of the comment" \
  "$(jq -cn --arg c "$citing" '[["mentions", "block", "comment/\($c)#b1", $c]]')" \
  '[.edges[] | [.kind, .node.kind, .node.id, .node.parent.id]]'

run A6 "dispatch read --ref <ask>" read --ref "$parts_ref"
grep -qxF -- "- $monday ($monday_ref)" "$work/out" ||
  fail A6 "read shows it on the option" "$(<"$work/out")"
grep -qxF -- "- $tuesday ($tuesday_ref)" "$work/out" ||
  fail A6 "read shows it on the option" "$(<"$work/out")"
pass A6 "read shows it on the option"
mapfile -t under < <(grep -A 2 -xF -- "- $monday ($monday_ref)" "$work/out")
[[ "${#under[@]}" == 3 && "${under[1]}" == "  Referenced by:" &&
  "${under[2]}" == "  - mentions from comment $citing_ref block b1 "* ]] ||
  fail A6 "read lists the comment citing the option under that option" \
    "$(printf '%s\n' "${under[@]-}")"
pass A6 "read lists the comment citing the option under that option"
mapfile -t under < <(grep -A 1 -xF -- "- $tuesday ($tuesday_ref)" "$work/out")
[[ "${under[1]-}" != "  Referenced by:" ]] ||
  fail A6 "the option nothing cites lists no reference of its own" "$(printf '%s\n' "${under[@]}")"
pass A6 "the option nothing cites lists no reference of its own"

run A6 "dispatch read --ref <first option>" read --ref "$monday_ref"
grep -qxF "Option $monday_part of ask $parts_ask (changed in revision 1):" "$work/out" ||
  fail A6 "dispatch read --ref <first option> names it as the ask's option" "$(<"$work/out")"
pass A6 "dispatch read --ref <first option> names it as the ask's option"
node_line A11 "dispatch read --ref <first option> prints its facts" \
  "Node: block $monday_ref · made by session $session" " at " \
  " · part of $parts_ref (revision 1)"
run A6 "dispatch read --ref <question>" read --ref "$question_ref"
grep -qxF "Question $question_part of ask $parts_ask (changed in revision 1):" "$work/out" ||
  fail A6 "dispatch read --ref <question> names it as the ask's question" "$(<"$work/out")"
pass A6 "dispatch read --ref <question> names it as the ask's question"

of_parts_ask="$(parent_of ask "$parts_ask" "$parts_ref" "$child_spec_id")"
asked_facts="$(wanted "$me" "$me" "$of_parts_ask" 1)"
node_facts "the first option" "$monday_ref" "$asked_facts" A11
node_facts "the question" "$question_ref" "$asked_facts" A11
node_of A11 "$monday_ref"
get "/api/v1/references?from=$(q "$citing_ref")&kind=mentions"
want_status 200 A11 "?from=<citing comment>&kind=mentions answers"
expect A11 "the mention's other end is the option as its own reference reads it" "[$node]" \
  "$defs"'[.edges[] | select(.kind == "mentions") | .node | same]'

get "/api/v1/references?to=$(q "$(block_ref "$parts_ref" b9)")"
want_status 404 R10 "?to=<ask>#b-b9"
expect R10 "?to=<ask>#b-b9 is 404 NOT_FOUND naming the part and the ask" true \
  --arg a "$parts_ask" '.code == "NOT_FOUND" and (.error | contains("no part \"b9\" in ask \($a)"))'

run R11 "a reply naming the first option" comment --issue "$child" --reply-to-ask "$monday_ref" \
  --body "Monday works: the check runs at the start of the week."
[[ "$(<"$work/out")" =~ Replied\ on\ ask\ $parts_ask\ \(comment\ ([0-9a-f-]{36}) ]] ||
  fail R11 "a reply naming the first option" "no reply id in: $(<"$work/out")"
part_reply="${BASH_REMATCH[1]}"
get "/api/v1/comments/$part_reply"
want_status 200 R11 "read the reply naming the option"
expect R11 "the reply is under the ask and names the option, with the option's text" \
  "$(jq -cn --arg a "$parts_ask" --arg b "$monday_part" --arg r "$monday_ref" --arg t "$monday" \
    '[$a, $b, $r, $t, false]')" \
  '[.comment.ask_id, .comment.reply_block.block_id, .comment.reply_block.ref,
    .comment.reply_block.text, .comment.reply_block.removed]'
get "/api/v1/references?to=$(q "$monday_ref")&kind=replies_to"
want_status 200 R11 "?to=<first option>&kind=replies_to answers"
expect R11 "?to=<first option>&kind=replies_to is the one reply naming it" \
  "[[\"comment\",\"$part_reply\"]]" '[.edges[] | [.node.kind, .node.id]]'
run R11 "dispatch read --ref <reply naming the option>" read --ref "$child_ref/comment/$part_reply"
grep -qxF "Re: block $monday_part: $monday" "$work/out" ||
  fail R11 "dispatch read --ref <reply> quotes the part it answers" "$(<"$work/out")"
pass R11 "dispatch read --ref <reply> quotes the part it answers"

run "R7 ask" "an ask naming the target from its question and an option" ask --issue "$child" \
  --question "Does $named_ref close before this check ends? Recommendation: it closes with the \
check, which reads how often one link counts." \
  --option "Close with the check: $named_ref closes when the check ends." \
  --option "Leave it open: a reader finds an ask no check owns."
[[ "$(<"$work/out")" =~ Asked\ ([0-9a-f-]{36}) ]] ||
  fail "R7 ask" "an ask naming the target from its question and an option" \
    "no ask id in: $(<"$work/out")"
r7_ask="${BASH_REMATCH[1]}"
r7_ref="$child_ref/ask/$r7_ask"
ask_parts "R7 ask" "read the parts of the ask naming the target" "$r7_ask"
get "/api/v1/references?from=$(q "$r7_ref")&kind=mentions"
want_status 200 "R7 ask" "?from=<ask>&kind=mentions answers"
expect "R7 ask" "the ask's two links start at its question and at the option holding one" \
  "$(jq -cn --arg a "$r7_ask" --arg o "${option_parts[0]}" --arg n "$named_ask" \
    '[["block", "ask/\($a)#b1", "b1", "ask", $n], ["block", "ask/\($a)#\($o)", $o, "ask", $n]]
      | sort')" \
  '[.edges[] | select(.kind == "mentions")
    | [.block.kind, .block.id, .block.block_id, .node.kind, .node.id]] | sort'
get "/api/v1/asks/$named_ask"
want_status 200 "R7 ask" "read the named ask"
expect "R7 ask" "the named ask counts the question's link and the option's once each" 2 \
  '.ask.referenced_by_count'

if [[ -z "$dev_login" ]]; then
  printf 'SKIP: R7 ask POST /api/v1/asks/{id}/answer needs the person scope, which this bearer does not hold, and this server has no dev sign-in: DEV_SIGNIN_LOGIN is unset; on a server with /auth/_dev/signin, set it to a login to read the answer part and the third link\n'
  run "R7 ask" "resolve the unanswered ask naming the target" resolve-ask --ask "$r7_ask" \
    --kind resolved --reason "block-graph.sh read this ask's parts; nothing waits on a person."
else
  answer_text="Close with the check, since $named_ref closes when the check ends."
  person_send POST "/api/v1/asks/$r7_ask/answer" \
    "$(jq -cn --arg t "$answer_text" \
      '{selected: ["Close with the check"], text: $t, expected_edited_at: null}')"
  want_status 200 "R7 ask" "answer the ask as $dev_login"
  ask_parts "R7 ask" "read the answered ask's parts" "$r7_ask"
  [[ -n "$answer_part" ]] ||
    fail "R7 ask" "the answered ask's read names its answer's part" "$(body)"
  pass "R7 ask" "the answered ask's read names its answer's part ($answer_part)"
  part_node A6 "the answer reads by its own reference" "$r7_ask" \
    "$(block_ref "$r7_ref" "$answer_part")" "$answer_part" \
    "Close with the check - $answer_text"
  node_facts "the answer part" "$(block_ref "$r7_ref" "$answer_part")" \
    "$(wanted "$(jq -cn --arg l "$dev_login" '[{kind: "user", id: $l}]')" \
      "$(jq -cn --arg l "$dev_login" '[{kind: "user", id: $l}]')" \
      "$(parent_of ask "$r7_ask" "$r7_ref" "$child_spec_id")" "$parts_revision")" A11
  get "/api/v1/references?from=$(q "$r7_ref")&kind=mentions"
  want_status 200 "R7 ask" "?from=<answered ask>&kind=mentions answers"
  expect "R7 ask" "the three links start at the question, the option and the answer" \
    "$(jq -cn --arg a "$r7_ask" --arg o "${option_parts[0]}" --arg w "$answer_part" --arg n "$named_ask" \
      '[["ask/\($a)#b1", "b1", $n], ["ask/\($a)#\($o)", $o, $n], ["ask/\($a)#\($w)", $w, $n]]
        | sort')" \
    '[.edges[] | select(.kind == "mentions") | [.block.id, .block.block_id, .node.id]] | sort'
  get "/api/v1/asks/$named_ask"
  want_status 200 "R7 ask" "read the named ask after the answer"
  expect "R7 ask" "the named ask counts the three written links once each" 3 \
    '.ask.referenced_by_count'
fi

tuesday_pin="$tuesday_ref@v1"
run "A15 ask" "a comment linking the second option bare and pinned" comment --issue "$child" \
  --body "Unpinned $tuesday_ref, pinned $tuesday_pin."
get "/api/v1/references?to=$(q "$tuesday_pin")"
want_status 200 "A15 ask" "?to=<second option>@v1 answers"
expect "A15 ask" "?to=<second option>@v1 has pin.state unchanged at revision 1 with its text" \
  "$(jq -cn --arg t "$tuesday" '["unchanged", 1, $t]')" \
  '[.node.pin.state, .node.pin.version, .node.pin.text]'
expect "A15 ask" "?to=<second option>@v1 lists the one mention: the two forms are one target" 1 \
  '[.edges[] | select(.kind == "mentions")] | length'

run "A15 ask" "reword the second option" edit-ask --ask "$parts_ask" \
  --option "Monday: Ship at the start of the week." \
  --option "Tuesday: Ship once the review lands and the queue is green."
ask_parts "A15 ask" "read the ask after the reword" "$parts_ask"
[[ "$parts_revision" == 2 ]] ||
  fail "A15 ask" "the reword is a new revision of the parts" "the revision is $parts_revision"
[[ "${option_parts[1]-}" == "$tuesday_part" ]] ||
  fail "A15 ask" "the reworded option keeps its part id" \
    "it is now ${option_parts[1]-none}, was $tuesday_part"
pass "A15 ask" "the reworded option keeps its part id at revision 2"
get "/api/v1/references?to=$(q "$tuesday_ref")"
want_status 200 "A15 ask" "?to=<second option> answers after the reword"
expect "A15 ask" "?to=<second option> reads the new text and no pin" \
  "$(jq -cn --arg t "$reworded_tuesday" '[$t, null]')" '[.node.text, .node.pin]'
get "/api/v1/references?to=$(q "$tuesday_pin")"
want_status 200 "A15 ask" "?to=<second option>@v1 answers after the reword"
expect "A15 ask" "?to=<second option>@v1 has pin.state changed with revision 1's text" \
  "$(jq -cn --arg t "$tuesday" '["changed", 1, $t]')" \
  '[.node.pin.state, .node.pin.version, .node.pin.text]'
expect "A15 ask" "?to=<second option>@v1 has the unpinned text the new text" \
  "$(jq -cn --arg t "$reworded_tuesday" '$t')" '.node.text'

run "A15 ask" "drop the second option" edit-ask --ask "$parts_ask" \
  --option "Monday: Ship at the start of the week."
ask_parts "A15 ask" "read the ask after the drop" "$parts_ask"
dropped_in="$parts_revision"
[[ "${#option_parts[@]}" == 1 && "${option_parts[0]}" == "$monday_part" ]] ||
  fail "A15 ask" "the drop leaves the first option alone" "its options are ${option_parts[*]-none}"
get "/api/v1/references?to=$(q "$tuesday_pin")"
want_status 200 "A15 ask" "?to=<second option>@v1 answers after the drop"
expect "A15 ask" "?to=<second option>@v1 has pin.state removed with removed_version $dropped_in" \
  "[\"removed\",$dropped_in]" '[.node.pin.state, .node.pin.removed_version]'
expect "A15 ask" "?to=<second option>@v1 lists no edge for the dropped part" 0 '.edges | length'
get "/api/v1/references?to=$(q "$tuesday_ref")"
want_status 404 "A15 ask" "?to=<second option> of the dropped option"
pass "A15 ask" "?to=<second option> of the dropped option is 404"
run "A15 ask" "dispatch read --ref <second option>@v1" read --ref "$tuesday_pin"
grep -qxF "Removed in revision $dropped_in." "$work/out" ||
  fail "A15 ask" "dispatch read --ref <second option>@v1 prints Removed in revision" \
    "$(<"$work/out")"
pass "A15 ask" "dispatch read --ref <second option>@v1 prints Removed in revision $dropped_in"
grep -qxF "Part $tuesday_part of ask $parts_ask:" "$work/out" ||
  fail "A15 ask" "dispatch read --ref <second option>@v1 names a part the ask no longer places" \
    "$(<"$work/out")"
pass "A15 ask" "dispatch read --ref <second option>@v1 names a part the ask no longer places"

node_facts "the dropped option" "$tuesday_pin" "$(wanted "$me" "$me" "$of_parts_ask" 2)" A11

printf 'SKIP: A8 the stand-in published for an event NATS refuses is proved by a Go test (TestRunPublishesAStandInForAnEventNATSRefuses in packages/envoy/internal/dispatch/outbox) instead: this harness runs with NATS off (DISPATCH_NATS_DISABLED=1) and its broker has no maximum payload to set, so no write here can make NATS refuse an envelope\n'

a8_paragraph="bodyline "
while ((${#a8_paragraph} < 2998)); do a8_paragraph+="$a8_paragraph"; done
a8_paragraph="${a8_paragraph:0:2998}"
a8_body="${a8_paragraph}xx"
for ((a8_i = 2; a8_i <= 16; a8_i++)); do
  a8_body+=$'\n\n'"$a8_paragraph"
done
[[ "${#a8_body}" == 48000 ]] ||
  fail A8 "the long body is 48,000 characters in sixteen paragraphs" "it is ${#a8_body}"
pass A8 "the long body is 48,000 characters in sixteen paragraphs"
printf '%s' "$a8_body" >"$work/a8-body.md"

run A8 "a comment of 48,000 characters" comment --issue "$key" --body-file "$work/a8-body.md"
posted A8 "a comment of 48,000 characters" comment
a8_comment="$posted"
get "/api/v1/comments/$a8_comment"
want_status 200 A8 "read the 48,000-character comment back"
expect A8 "the comment reads back whole, every one of its 48,000 characters" '[48000,true]' \
  --rawfile want "$work/a8-body.md" '[(.comment.body | length), (.comment.body == $want)]'

run A8 "a message of 48,000 characters" message --issue "$key" --body-file "$work/a8-body.md"
posted A8 "a message of 48,000 characters" message
a8_message="$posted"
get "/api/v1/messages/$a8_message"
want_status 200 A8 "read the 48,000-character message back"
expect A8 "the message reads back whole, every one of its 48,000 characters" '[48000,true]' \
  --rawfile want "$work/a8-body.md" '[(.message.body | length), (.message.body == $want)]'

a8_over="$a8_paragraph"
while ((${#a8_over} < 32001)); do a8_over+="$a8_paragraph"; done
a8_over="${a8_over:0:32001}"
printf '%s' "$a8_over" >"$work/a8-over.md"
if cli comment --issue "$key" --body-file "$work/a8-over.md" >"$work/out" 2>&1; then
  fail A8 "a comment holding a 32,001-character paragraph" \
    "dispatch comment took it: $(<"$work/out")"
fi
grep -qF 'body block 1' "$work/out" ||
  fail A8 "the refusal names the block that passed the bound" "$(<"$work/out")"
grep -qF '(32001/32000)' "$work/out" ||
  fail A8 "the refusal names the block's length and the bound" "$(<"$work/out")"
pass A8 "a 32,001-character paragraph is refused, naming the block and the bound"

run A8 "dispatch limits" limits
grep -qE '^One block of a body[^:]*: [0-9,]+ characters' "$work/out" ||
  fail A8 "dispatch limits prints the block bound" "$(<"$work/out")"
grep -qE '^Blocks in one body: [0-9,]+\.$' "$work/out" ||
  fail A8 "dispatch limits prints how many blocks a body may hold" "$(<"$work/out")"
grep -qE "^An ask's question and its options together: [0-9,]+ characters" "$work/out" ||
  fail A8 "dispatch limits prints the ask bound" "$(<"$work/out")"
pass A8 "dispatch limits prints the bounds the server holds a write to"

wait_until() {
  local section="$1" what="$2" seconds="$3" check="$4" deadline=$((SECONDS + $3))
  until "$check"; do
    ((SECONDS < deadline)) || fail "$section" "$what" "not so after $seconds s: $(body)"
    sleep 2
  done
  pass "$section" "$what"
}

a9_coverage_filled() {
  get "/api/v2/search-coverage"
  [[ "$status" != 503 || "$(jq -r '.code // ""' "$work/body" 2>/dev/null)" != SEARCH_COVERAGE_NOT_FILLED ]]
}
wait_until A9 "the server's coverage counts are filled" 120 a9_coverage_filled
want_status 200 A9 "read meaning search's coverage"
a9_identity="$(jq -r '.identity // ""' "$work/body")"
if [[ -z "$a9_identity" ]]; then
  printf 'SKIP: A9 this server has no embedder (GET /api/v2/search-coverage answers identity null), so no window is embedded and neither the passage at the end of a long block nor an ask option can be found by meaning; run against a server with an embedder configured, or the local harness, which sets DISPATCH_DEV_EMBEDDER=1\n'
else
  a9_filler="The quarry crew logs its shift here: winch cables inspected, ladder bolts torqued, \
drainage sumps pumped, floodlight housings cleaned, radio batteries swapped, haul road graded, \
weighbridge calibrated, blast shelters aired, cabinets restocked, bowsers filled, conveyor \
rollers greased, dust screens rinsed, gates padlocked, visitor badges collected, keys returned. "
  while ((${#a9_filler} < 32400)); do a9_filler+="$a9_filler"; done
  a9_filler="${a9_filler:0:32400}"
  a9_passage="Vermilion kestrel lanterns drift above the winching gantry, where marmalade \
pelicans hum beneath a frosted chapel."
  printf '# Shift notes\n\n%s %s\n' "$a9_filler" "$a9_passage" >"$work/long.md"
  upload A9 long.md "$work/long.md"
  a9_doc_id="$doc_id"
  get "/api/v1/artifacts/$a9_doc_id/blocks"
  want_status 200 A9 "read the long document's blocks"
  a9_block_id="$(jq -er 'max_by(.to - .from) | .id' "$work/body")" ||
    fail A9 "the long document holds one block longer than the rest" "$(body)"
  expect A9 "the document's longest block is longer than 32,000 characters" true \
    --arg b "$a9_block_id" '[.[] | select(.id == $b) | .to - .from][0] > 32000'

  a9_block_embedded() {
    get "/api/v1/artifacts/$a9_doc_id/blocks"
    [[ "$status" == 200 ]] || return 1
    [[ "$(jq -r --arg b "$a9_block_id" '.[] | select(.id == $b) | .embedding // ""' \
      "$work/body")" == embedded ]]
  }
  wait_until A9 "every window covering the long block carries a vector of its current text" \
    180 a9_block_embedded

  a9_query="vermilion kestrel lanterns winching gantry marmalade pelicans hum frosted chapel"
  a9_passage_found() {
    get "/api/v2/search-results?q=$(q "$a9_query")&project=$(q "$project")"
    [[ "$status" == 200 ]] || return 1
    [[ "$(jq -r --arg d "$a9_doc_id" --arg b "$a9_block_id" \
      '[.items[] | select(.kind == "document" and .id == $d and .block_id == $b)] | length' \
      "$work/body")" != 0 ]]
  }
  wait_until A9 "a search by meaning finds the passage at the end of the long block" \
    180 a9_passage_found
  expect A9 "the hit names that block, which only the meaning list sets" \
    "$(jq -cn --arg b "$a9_block_id" '[$b]')" \
    --arg d "$a9_doc_id" '[.items[] | select(.kind == "document" and .id == $d) | .block_id]'

  a9_option="Hoist the beacon over the winching gantry at dawn"
  run A9 "an ask whose option is one line" ask --issue "$child" \
    --question "Which signal ends the quarry crew's shift? Recommendation: the beacon." \
    --option "$a9_option" \
    --option "Sound the horn inside the shed at dusk"
  [[ "$(<"$work/out")" =~ Asked\ ([0-9a-f-]{36}) ]] ||
    fail A9 "an ask whose option is one line" "no ask id in: $(<"$work/out")"
  a9_ask="${BASH_REMATCH[1]}"
  ask_parts A9 "read the parts of the ask the search reads" "$a9_ask"
  a9_option_part="${option_parts[0]}"
  a9_option_found() {
    get "/api/v2/search-results?q=$(q "$a9_option")&project=$(q "$project")"
    [[ "$status" == 200 ]] || return 1
    [[ "$(jq -r --arg a "$a9_ask" --arg b "$a9_option_part" \
      '[.items[] | select(.kind == "ask" and .id == $a and .block_id == $b)] | length' \
      "$work/body")" != 0 ]]
  }
  wait_until A9 "a search for the option's text names that option ($a9_option_part)" \
    180 a9_option_found
  run A9 "resolve the ask the search read" resolve-ask --ask "$a9_ask" --kind resolved \
    --reason "block-graph.sh read this ask by meaning; nothing waits on a person."
fi

a14_head="The quarry crew raises one signal at the end of a shift, and this question carries the \
whole case so a reader decides from it alone. "
a14_tail=" Which day does the crew raise it? Recommendation: Monday, so the week opens with it."
a14_filler="filler words stand here. "
while ((${#a14_filler} < 2001)); do a14_filler+="$a14_filler"; done
a14_question="$a14_head${a14_filler:0:$((2001 - ${#a14_head} - ${#a14_tail}))}$a14_tail"
[[ "${#a14_question}" == 2001 ]] ||
  fail A14 "the question is 2,001 characters" "it is ${#a14_question}"
pass A14 "the question is 2,001 characters"

send POST "/api/v1/issues/$child/asks" \
  "$(jq -cn --arg q "$a14_question" --argjson a "$agent_actor" '{question: $q, actor: $a}')"
want_status 400 A14 "refuse a route question of 2,001 characters"
expect A14 "the refusal tells the caller to shorten the question" '[true,true]' \
  '[.code == "CAP_EXCEEDED", (.error | contains("Shorten the question to 1,000 characters or fewer"))]'

a14_route_question="$a14_head${a14_filler:0:$((1000 - ${#a14_head} - ${#a14_tail}))}$a14_tail"
send POST "/api/v1/issues/$child/asks" \
  "$(jq -cn --arg q "$a14_route_question" --argjson a "$agent_actor" '{question: $q, actor: $a}')"
want_status 201 A14 "open an ask whose question is 1,000 characters"
a14_ask="$(jq -er '.id' "$work/body")" ||
  fail A14 "an ask whose question is 1,000 characters" "no ask id in: $(body)"
get "/api/v1/asks/$a14_ask"
want_status 200 A14 "read the 1,000-character question back"
expect A14 "the ask holds the question whole" '[1000,true]' \
  --arg want "$a14_route_question" '[(.ask.question | length), (.ask.question == $want)]'

doc_edit A14 "a decision block whose question is 2,001 characters" changes.md \
  "$(jq -cn --arg q "$a14_question" \
    '[{op: "insert", after: "end", markdown: (":::ask{#a14-decision urgency=\"med\"}\n" + $q +
      "\n\n- Option one: what it costs.\n- Option two: what it costs.\n:::\n")}]')"
a14_block_ask=""
a14_block_ask_written() {
  get "/api/v1/issues/$key/asks?state=open"
  [[ "$status" == 200 ]] || return 1
  a14_block_ask="$(jq -r --arg q "$a14_question" \
    'first((.asks? // .)[] | select(.question == $q) | .id) // ""' "$work/body")"
  [[ -n "$a14_block_ask" ]]
}
wait_until A14 "the decision block becomes an ask holding the 2,001-character question" \
  60 a14_block_ask_written
run A14 "resolve the decision block's ask" resolve-ask --ask "$a14_block_ask" --kind resolved \
  --reason "block-graph.sh read this question's length; nothing waits on a person."
run A14 "resolve the 1,000-character ask" resolve-ask --ask "$a14_ask" --kind resolved \
  --reason "block-graph.sh read this question's length; nothing waits on a person."

run A6 "resolve the ask whose parts the check read" resolve-ask --ask "$parts_ask" --kind resolved \
  --reason "block-graph.sh read this ask's parts; nothing waits on a person."
run A6 "resolve the ask the parts named" resolve-ask --ask "$named_ask" --kind resolved \
  --reason "block-graph.sh read this ask's parts; nothing waits on a person."

run close "resolve the ask on $child" resolve-ask --ask "$ask" --kind resolved \
  --reason "block-graph.sh read this ask's facts; nothing waits on a person."
ask_resolved=1
run close "close $child" issue-update --issue "$child" --status "done" \
  --reason "block-graph.sh passed every check against this issue."
child_closed=1
pass close "$child is done"
run close "close $key" issue-update --issue "$key" --status "done" \
  --reason "block-graph.sh passed every check against this issue."
closed=1
pass close "$key is done"
