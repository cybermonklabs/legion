#!/usr/bin/env bash
# Drives the delete and the restore of a document end to end against a running server, as an
# agent and a person meet them: `DELETE /api/v1/artifacts/{id}` and `DELETE /api/v2/artifacts/{id}`,
# `POST /api/v1/artifacts/{id}/restores` and its /api/v2 row, `dispatch artifact-delete` and
# `dispatch artifact-restore`, and what every other route answers for a document that is deleted.
# It has two sections, each the rows of one check:
#
#   (none)  c-delete: who may delete and restore (any credential that may write the document's
#           owner, recorded as the session the credential proves, the session a body's actor
#           names, or the person whose own credential names no actor; not a read-only token, not
#           a token that does not cover a private project), what is refused (the issue's primary
#           document and a role document, 409 ARTIFACT_NOT_DELETABLE), the answer of every route of
#           the route table (410 ARTIFACT_DELETED naming who and when, or the route's live
#           answer), among them a new lens on the document, a finding and a risk under the
#           pre-mortem lens that stands on it, the state, the settle and a pointer of the
#           document's own node and of that lens, its pre-mortem conversion, the Rewrite of its
#           block ask and an issue ask anchored to it, and a Define of its words and of its block
#           ask's, the lists with and without include_deleted=true, the issue read, the keyword
#           search and the meaning search at a past time, a read at a past time, the reference
#           targets, the events, an upload under the deleted name, a second delete and a second
#           restore, and the restore by the API and by the command, which brings the document back
#           whole.
#   asks    c-asks: what the delete and the restore do to the asks: the delete withdraws the
#           document's open block asks and open approval requests (resolution kind
#           document_deleted) and leaves an answered ask answered; a copy of a block ask in
#           another document is that document's own; an answer to an ask of a deleted document is
#           refused; a restore on an open issue opens exactly what the delete withdrew, and on a
#           closed issue leaves it to the reopen; a close, a delete and a reopen open none of the
#           deleted document's asks; the ask repair opens none either; and a project document's
#           block asks follow the same rows.
#
# Inputs: DISPATCH_E2E_PORT (the port of the harness's Dispatch server, which
# writer-refusals-harness.sh exports; the run speaks to http://127.0.0.1:<port> and to no other
# server), DATABASE_URL (that server's own database, which writer-refusals-harness.sh exports
# too, on a loopback address: the run writes
# it directly for what no route writes, a project made private and then public again
# (other-project) and an ask left withdrawn as an earlier build's close would leave it (repair,
# repair-control), and reads there the versions a document stores, the settlements each document
# owes and the database's clock),
# and DOCUMENT_DELETE_CLI_ENTRY (the `dispatch` entry the rows run, by default this checkout's
# packages/envoy-client/bin/dispatch.ts; a base run names the base's). The bearer is e2e-token, the
# shared token the harness pins, which acts for nobody and proves no session. DISPATCH_URL,
# DISPATCH_TOKEN and DISPATCH_TOKEN_FILE are not read: a shell that runs this beside its own
# Dispatch credential, an agent's pod among them, would otherwise send every write of the run to
# that Dispatch under that credential. The server
# must serve the dev sign-in (the person alice reviews, answers, mints a read-only token and
# deletes with her cookie), the harness's fake broker (a session the broker proves, through
# writer-refusals-session.ts), its test hook POST /api/v1/issues/{key}/_test/ask-repair, and,
# for the meaning rows, an embedder:
# DISPATCH_E2E_EMBEDDER=1 starts the dev embedder (e2e/run-server.sh), and a server with none fails
# those rows rather than skipping them. DOCUMENT_DELETE_ROWS, optional, names the rows of the
# section to run, space-separated, by the names the `rows` lists at the end of this file give them;
# unset, every row runs.
#
# Each row runs in a subshell with a fixture of its own, its tree: a project of its
# own, a root issue labelled legion, a child under it that holds the row's documents, and the
# root's role holders, published as the project's Legion daemon publishes them, naming
# ses-architect its architect. The writer is the session ses-other, which holds no role: the
# shared bearer names it in each body, and `dispatch` runs as it. A step of a fixture prints
# `SETUP: <row> <what>`, an assertion `PASS: <row> <what>`, and a failed one `FAIL: <row> <what>:
# <what was wanted and what came>` on stderr. A failed fixture step counts as a failed assertion
# of its row and ends the row, and so does a failed assertion that the row's later ones stand on,
# such as the delete; the assertions of one walk, a route each, run each in a subshell of its own,
# so one that fails hides none of the others. The next row runs either way. The last lines name
# every failed assertion again and count them, `document-delete: <n> assertions, <m> failed`; the
# run exits 1 when any failed and 2 when it could not start.
#
# Every check is `cmd || fail …`, and the script sets no -e: a row's failure is its subshell's
# exit, which the row runner reads.

# shellcheck disable=SC2016 # the single-quoted jq filters name jq variables, not shell ones
set -uo pipefail
set +x

usage() {
  cat >&2 <<'USAGE'
Usage, from packages/dispatch:
  DATABASE_URL=<a database of this run> DISPATCH_E2E_EMBEDDER=1 \
    bash e2e/writer-refusals-harness.sh bash e2e/document-delete.sh
  DATABASE_URL=<a database of this run> \
    bash e2e/writer-refusals-harness.sh bash e2e/document-delete.sh asks
       (no argument runs the rows of c-delete, `asks` the rows of c-asks;
       DOCUMENT_DELETE_CLI_ENTRY names another `dispatch` entry, such as a base build's, and
       DOCUMENT_DELETE_ROWS the rows to run, space-separated)
USAGE
}

# shellcheck source-path=SCRIPTDIR source=writer-refusals-lib.sh
. "$(dirname "${BASH_SOURCE[0]}")/writer-refusals-lib.sh"
# shellcheck source-path=SCRIPTDIR source=document-delete-lib.sh
. "$(dirname "${BASH_SOURCE[0]}")/document-delete-lib.sh"

[[ $# -le 1 ]] || {
  usage
  exit 2
}
case "${1-}" in
  "") readonly driven=default ;;
  asks) readonly driven=asks ;;
  *)
    printf 'unknown section %s; want none or asks\n' "$1" >&2
    usage
    exit 2
    ;;
esac

require_env DISPATCH_E2E_PORT DATABASE_URL
[[ "$DISPATCH_E2E_PORT" =~ ^[0-9]+$ ]] || {
  printf 'DISPATCH_E2E_PORT is %s, not a port number\n' "$DISPATCH_E2E_PORT" >&2
  exit 2
}
loopback_database_url "$DATABASE_URL" || {
  printf 'DATABASE_URL must name one database on a loopback address, with no host override\n' >&2
  exit 2
}
require_commands base64 bun curl jq psql sleep tr
# The harness's shared bearer. It is never read from the environment, and no child process
# inherits it from here: curl reads it from a header file, and the CLI gets it in an environment
# writer-refusals-lib.sh's cli builds.
token=e2e-token

readonly base="http://127.0.0.1:$DISPATCH_E2E_PORT"
# The dashboard's origin, the scheme and host of the server: a write the person's cookie
# authenticates must name it (enforceCookieOrigin).
base_host="${base#*://}"
readonly origin="${base%%://*}://${base_host%%/*}"
readonly database_url="$DATABASE_URL"
script_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
readonly script_dir
cli_entry="${DOCUMENT_DELETE_CLI_ENTRY:-$script_dir/../../envoy-client/bin/dispatch.ts}"
[[ "$cli_entry" == /* ]] || cli_entry="$PWD/$cli_entry"
[[ -f "$cli_entry" ]] || {
  printf 'DOCUMENT_DELETE_CLI_ENTRY names %s, which is no file\n' "$cli_entry" >&2
  exit 2
}
readonly cli_entry
# The helper that mints a token of the harness's fake broker and signs each of its requests.
readonly broker_session="$script_dir/writer-refusals-session.ts"
# The writer, which holds no role; the architect the root's role holders name; the person.
readonly session=ses-other architect=ses-architect person=alice
# What makes this run's project keys its own: a project key is a capital and one to nine capitals
# or digits, so each row's is D, these four hexadecimal digits and the row's number.
stamp="$(printf '%04X' "$(($(date +%s) % 65536))")"
readonly stamp

work_dir
cli_env
printf 'Authorization: Bearer %s\n' "$token" >"$work/auth"
mkdir "$work/rows"
# One line per assertion run, and one per assertion failed: the counts the last line prints. Rows
# run in subshells, so the counts live in files rather than in variables.
: >"$work/ran"
: >"$work/failed"
cleanup() {
  local code=$?
  rm -rf -- "$work"
  exit "$code"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

# The person every person's write of the run is made by. The cookie is the run's, read by each row.
curl -sS -o /dev/null -c "$work/jar" "$base/auth/_dev/signin?login=$person" 2>"$work/curl" || {
  printf 'could not sign %s in at %s/auth/_dev/signin: %s\n' "$person" "$base" "$(<"$work/curl")" >&2
  exit 2
}
[[ -s "$work/jar" ]] || {
  printf 'the dev sign-in route of %s set no cookie; this driver needs a server with dev sign-in\n' \
    "$base" >&2
  exit 2
}

# --- the counts ------------------------------------------------------------------------------------

# row is the row running and phase its part: setup while its fixture is built, check after `checks`.
row=""
phase=setup
number=0

# pass SECTION WHAT: a step that held. In a fixture it is a SETUP line and counts nothing; after
# `checks` it is an assertion that passed.
pass() {
  if [[ "$phase" == setup ]]; then
    printf 'SETUP: %s %s\n' "$1" "$2"
    return
  fi
  printf '%s %s\n' "$1" "$2" >>"$work/ran"
  printf 'PASS: %s %s\n' "$1" "$2"
}

# fail SECTION WHAT GOT: an assertion that failed, or a fixture step that did, which counts as a
# failed assertion of its row. It ends the subshell it runs in: the row, or the one assertion of a
# walk that `each` runs.
fail() {
  local got="${3//$'\n'/ }" line
  [[ "${#got}" -le 700 ]] || got="${got:0:700}…"
  if [[ "$phase" == setup ]]; then
    line="$1 setup: $2: $got"
  else
    line="$1 $2: $got"
  fi
  printf '%s\n' "$line" >>"$work/ran"
  printf '%s\n' "$line" >>"$work/failed"
  printf 'FAIL: %s\n' "$line" >&2
  exit 1
}

# checks: the fixture is built; every step after it is an assertion of the row.
checks() { phase=check; }

# guarded ROW WHAT COMMAND [ARGUMENT…]: runs COMMAND in a subshell of its own. A subshell that ends
# non-zero has counted a failed assertion first, since `fail` is how a step ends one; one that ends
# with none counted, as bash ends it on an unset variable or a command it cannot run, would end
# with no line and no count, so it is counted here as a failed assertion WHAT of ROW.
guarded() {
  local name="$1" what="$2" before code
  shift 2
  before="$(wc -l <"$work/failed")"
  ("$@")
  code=$?
  if ((code != 0)) && (($(wc -l <"$work/failed") == before)); then
    (
      phase=check
      fail "$name" "$what" "it ended with exit $code and no verdict, a fault of this driver: its error is on stderr above"
    )
  fi
  return 0
}

# each COMMAND [ARGUMENT…]: runs one assertion of a walk in a subshell of its own, so that its
# failure is counted and the walk goes on.
each() {
  local what="$*"
  guarded "$row" "${what:0:200}" "$@"
}

# run_row NAME: runs the function row_NAME, dashes read as underscores, in a subshell of its own,
# with a scratch directory of its own, $rowdir.
run_row() {
  number=$((number + 1))
  printf -- '--- %s\n' "$1"
  guarded "$1" "the row" in_row "$1"
}
in_row() {
  row="$1"
  phase=setup
  rowdir="$work/rows/$number"
  mkdir "$rowdir"
  "row_${1//-/_}"
}

# --- requests --------------------------------------------------------------------------------------

# request AS METHOD PATH [JSON]: sends METHOD PATH as AS, the answer's body to $work/body and its
# HTTP status to $status. AS is `agent`, the shared bearer in $work/auth; `person`, alice's cookie
# with the dashboard's origin, which the server requires of every write a cookie authenticates;
# `bearer:FILE`, the bearer whose Authorization header FILE holds; or `broker:NAME`, the session a
# token of the fake broker proves, whose key and token mint_session left at $rowdir/NAME.key and
# $rowdir/NAME.token and whose every request writer-refusals-session.ts signs a proof of its own
# for, since a DPoP proof is spent by the request it is presented with.
request() {
  local -a auth data=()
  case "$1" in
    person) auth=(-b "$work/jar" -H "Origin: $origin") ;;
    bearer:*) auth=(-H "@${1#bearer:}") ;;
    broker:*)
      status="$("$bun_bin" "$broker_session" send "$rowdir/${1#broker:}.key" "$rowdir/${1#broker:}.token" \
        "$2" "$base$3" "$work/body" ${4+"$4"} 2>"$work/curl")" ||
        status="broker session failed (writer-refusals-session.ts): $(<"$work/curl")"
      return 0
      ;;
    *) auth=(-H "@$work/auth") ;;
  esac
  [[ $# -lt 4 ]] || data=(-H 'Content-Type: application/json' --data-binary "$4")
  status="$(curl -sS -X "$2" -o "$work/body" -w '%{http_code}' "${auth[@]}" "${data[@]}" \
    "$base$3" 2>"$work/curl")" || status="curl failed: $(<"$work/curl")"
}

# send METHOD PATH [JSON]: request as the agent. get PATH: send GET PATH.
send() { request agent "$@"; }
get() { send GET "$1"; }

# writer [SESSION]: the actor a body names, the writer's session unless SESSION is given.
writer() { jq -cn --arg s "${1:-$session}" '{kind: "session", id: $s}'; }
# actor_body: the body {actor} the shared bearer sends on a delete or a restore.
actor_body() { jq -cn --argjson a "$(writer)" '{actor: $a}'; }

# answers STATUS CODE WHAT: the last answer has STATUS and, where CODE is not empty, the code CODE.
answers() {
  want_status "$1" "$row" "$3"
  if [[ -n "$2" ]]; then
    expect "$row" "$3" "\"$2\"" '.code'
  else
    pass "$row" "$3"
  fi
}

# refused_cli WHAT TEXT ARGS...: runs the CLI with ARGS, its output in $work/out; the one assertion
# WHAT holds where it exits non-zero and prints TEXT, Dispatch's code for the refusal. A command
# that does not exist exits non-zero too, so the code is what tells the refusal from its absence.
refused_cli() {
  local what="$1" text="$2"
  shift 2
  if cli "$@" >"$work/out" 2>&1; then
    fail "$row" "$what" "dispatch $1 exited 0, want a non-zero exit naming $text: $(<"$work/out")"
  fi
  grep -qF -- "$text" "$work/out" ||
    fail "$row" "$what" "dispatch $1 exited non-zero without naming $text: $(<"$work/out")"
  pass "$row" "$what"
}

# printed WHAT TEXT: the last CLI output holds TEXT.
printed() {
  grep -qF -- "$2" "$work/out" || fail "$row" "$1" "want \"$2\" in: $(<"$work/out")"
  pass "$row" "$1"
}

# wait_until WHAT SECONDS COMMAND [ARGUMENT…]: runs COMMAND every half second until it succeeds,
# and fails once SECONDS have passed. Settlements, the reference index and the embedding queue
# write after the request that caused them has answered.
wait_until() {
  local what="$1" seconds="$2" deadline=$((SECONDS + $2))
  shift 2
  until "$@"; do
    ((SECONDS < deadline)) || fail "$row" "$what" "not so after $seconds s: HTTP $status: $(body)"
    sleep 0.5
  done
  pass "$row" "$what"
}

# settled DOCUMENT…: waits until each live DOCUMENT owes no settlement, read from
# doc_settlements_pending as the api package's own tests read it (awaitSettled), so a check after it
# reads what the settlements a write marked owed wrote. It never names a deleted document: a
# settlement of a deleted document ends without a word and keeps its pending row for the restore.
# The test hook POST /api/v1/artifacts/_test/quiesce is no such wait: it stops every settlement that
# is armed and has not started, so the settlement a write just owed never runs.
settled() {
  local ids
  ids="$(printf "'%s'," "$@")"
  ids="${ids%,}"
  local deadline=$((SECONDS + 60))
  while :; do
    query "$row" "read the settlements $* owe" \
      "select count(*) from doc_settlements_pending where artifact_id in ($ids)"
    [[ "$answer" == 0 ]] && return 0
    ((SECONDS < deadline)) || fail "$row" "the settlements of $* run" "$answer still pending after 60 s"
    sleep 0.5
  done
}

# clock: sets $cut to the database's clock, the time a read at a past time names.
clock() {
  query "$row" "read the database's clock" "select trim(both '\"' from to_json(clock_timestamp())::text)"
  cut="$answer"
}

# --- the tree and its documents ----------------------------------------------------------------------

# make_project KEY: creates the project KEY, whose unowned work lands on alice.
make_project() {
  send POST "/api/v1/projects" "$(jq -cn --arg k "$1" --arg a "$person" --argjson w "$(writer)" \
    '{key: $k, name: ("Document delete " + $k), default_assignee: $a, actor: $w}')"
  want_status 201 "$row" "create the project $1"
  pass "$row" "created the project $1"
}

# make_issue TITLE PARENT LABELS: creates an issue of $project under PARENT ("" for none) with the
# JSON list LABELS; sets $made to its key.
make_issue() {
  send POST "/api/v1/issues" "$(jq -cn --arg t "$1" --arg p "$project" --arg parent "$2" \
    --argjson l "$3" --argjson w "$(writer)" \
    '{project: $p, title: $t, spec: ("The spec of " + $t + ".\n"), labels: $l, force: true, actor: $w}
     + (if $parent == "" then {} else {parent: $parent} end)')"
  want_status 201 "$row" "create the issue \"$1\""
  made="$(jq -er '.key' "$work/body")" || fail "$row" "create the issue \"$1\"" "no key: $(body)"
  pass "$row" "created $made in $project"
}

# tree: the row's tree: its own project, a root issue labelled legion, a child
# under it that holds the row's documents, and the root's role holders naming ses-architect its
# architect, which marks the project a Legion project. Sets project, root and key (the child).
tree() {
  project="D${stamp}$(printf '%02d' "$number")"
  make_project "$project"
  make_issue "Document delete: $row" "" '["legion"]'
  root="$made"
  make_issue "Document delete: $row, the work" "$root" '[]'
  key="$made"
  hold_roles "$row" "$root" "architect=$architect"
}

# set_status STATUS WHAT: alice moves the row's issue to STATUS. Any credential that may write the
# project closes or reopens an issue Legion runs; the row writes as a person.
set_status() {
  request person PATCH "/api/v1/issues/$key" "$(jq -cn --arg s "$1" '{status: $s}')"
  want_status 200 "$row" "$2"
  pass "$row" "$2"
}

# owner_path OWNER: the path of OWNER, `issue:KEY` or `project:KEY`.
owner_path() {
  case "$1" in
    issue:*) printf '/api/v1/issues/%s' "${1#issue:}" ;;
    project:*) printf '/api/v1/projects/%s' "${1#project:}" ;;
  esac
}

# upload OWNER NAME [TEXT]: uploads TEXT as the document NAME of OWNER, or makes an empty document
# under NAME where no TEXT is given; sets doc_id, doc_slug, doc_name, doc_ref and doc_owner.
upload() {
  local text
  if [[ $# -ge 3 ]]; then
    text="$(jq -cn --arg n "$2" --arg c "$3" --argjson w "$(writer)" '{name: $n, content: $c, actor: $w}')"
  else
    text="$(jq -cn --arg n "$2" --argjson w "$(writer)" '{name: $n, actor: $w}')"
  fi
  send POST "$(owner_path "$1")/artifacts" "$text"
  want_status 201 "$row" "upload $2 to ${1#*:}"
  doc_id="$(jq -er '.artifact.id' "$work/body")" || fail "$row" "upload $2" "no id: $(body)"
  doc_slug="$(jq -er '.artifact.slug' "$work/body")" || fail "$row" "upload $2" "no slug: $(body)"
  local ref_key
  ref_key="$(jq -er '.artifact.ref_key' "$work/body")" || fail "$row" "upload $2" "no ref_key: $(body)"
  doc_ref="dispatch://${ref_key%%/*}/artifact/${ref_key#*/}"
  doc_name="$2"
  doc_owner="$1"
  pass "$row" "uploaded $2 to ${1#*:} ($doc_ref, version $(jq -r '.version.number // "none"' "$work/body"))"
}

# design ASK QUESTION: the second version of a document of this row: a paragraph and a block ask
# whose block id is ASK, asking QUESTION with the options Postgres and Files.
design() {
  printf '# The design of %s\n\nThe second version of the design, which the review reads.\n\n:::ask{#%s urgency="med" multiple="false"}\n%s\n\n- Postgres: The store Dispatch runs on.\n- Files: A directory beside it.\n:::\n' \
    "$row" "$1" "$2"
}

# ask_block ASK QUESTION: one block ask, for a document holding several.
ask_block() {
  printf ':::ask{#%s urgency="med" multiple="false"}\n%s\n\n- Postgres: The store Dispatch runs on.\n- Files: A directory beside it.\n:::\n' \
    "$1" "$2"
}

# asks_path OWNER DOCUMENT: where the asks of DOCUMENT of OWNER are listed: the issue's asks, or a
# project document's own.
asks_path() {
  case "$1" in
    issue:*) printf '/api/v1/issues/%s/asks' "${1#issue:}" ;;
    project:*) printf '/api/v1/artifacts/%s/asks' "$2" ;;
  esac
}

# indexed OWNER DOCUMENT BLOCK: whether an ask of OWNER indexes BLOCK of DOCUMENT; sets $ask to it.
indexed() {
  get "$(asks_path "$1" "$2")"
  [[ "$status" == 200 ]] || return 1
  ask="$(jq -r --arg d "$2" --arg b "$3" \
    'first(.[] | select(.block_id == $b and .block_artifact.id == $d) | .id) // ""' "$work/body")"
  [[ -n "$ask" ]]
}

# ask_of OWNER DOCUMENT BLOCK: waits for the settlement to make BLOCK of DOCUMENT an ask; sets $ask.
ask_of() {
  wait_until "block $3 of ${1#*:}'s document becomes an ask" 60 indexed "$1" "$2" "$3"
}

# ask_reads ASK WANT WHAT: GET /api/v1/asks/ASK reads [state, resolution kind] as WANT.
ask_reads() {
  get "/api/v1/asks/$1"
  want_status 200 "$row" "$3"
  expect "$row" "$3" "$2" '[.ask.state, .ask.resolution.kind]'
}

# answer ASK OPTION: alice answers ASK with OPTION.
answer() {
  local edited
  get "/api/v1/asks/$1"
  want_status 200 "$row" "read ask $1"
  edited="$(jq -c '.ask.edited_at' "$work/body")"
  request person POST "/api/v1/asks/$1/answer" "$(jq -cn --arg o "$2" --argjson e "$edited" \
    '{selected: [$o], text: ("We keep " + $o + "."), expected_edited_at: $e}')"
  want_status 200 "$row" "$person answers ask $1 with $2"
  pass "$row" "$person answered ask $1 with $2"
}

# approval_request DOCUMENT: opens an approval request of DOCUMENT; sets $ask to its ask.
approval_request() {
  send POST "/api/v1/artifacts/$1/approval-requests" "$(jq -cn --argjson w "$(writer)" \
    '{actor: $w, summary: "Approve the design."}')"
  want_status 201 "$row" "open an approval request of $1"
  ask="$(jq -er '.ask.id' "$work/body")" || fail "$row" "open an approval request of $1" "no ask: $(body)"
  pass "$row" "opened approval request $ask of $1"
}

# text_holds OWNER SLUG PATTERN: whether the markdown of OWNER's document SLUG matches the jq regex
# PATTERN.
text_holds() {
  get "$(owner_path "$1")/artifacts/$2/text"
  [[ "$status" == 200 ]] || return 1
  jq -e --arg p "$3" '.markdown | test($p)' "$work/body" >/dev/null
}

# comment_on OWNER DOCUMENT SLUG: a comment on DOCUMENT, anchored to its words "second version" on
# an issue; sets $comment.
comment_on() {
  case "$1" in
    issue:*)
      send POST "/api/v1/issues/${1#issue:}/comments" "$(jq -cn --arg s "$3" --argjson w "$(writer)" \
        '{body: "The second version reads well.", anchor: {artifact: $s, quote: "second version"}, actor: $w}')"
      ;;
    project:*)
      send POST "/api/v1/artifacts/$2/comments" "$(jq -cn --argjson w "$(writer)" \
        '{body: "The second version reads well.", actor: $w}')"
      ;;
  esac
  want_status 201 "$row" "comment on $3"
  comment="$(jq -er '.id' "$work/body")" || fail "$row" "comment on $3" "no id: $(body)"
  pass "$row" "commented on $3 ($comment)"
}

# linked: whether GET /api/v1/references?to=$target_ref lists the mention from $link_ref.
linked() {
  get "/api/v1/references?to=$(q "$target_ref")"
  [[ "$status" == 200 ]] || return 1
  jq -e --arg l "$link_ref" 'any(.edges[]?; .kind == "mentions" and .node.document == $l)' \
    "$work/body" >/dev/null
}

# document OWNER NAME ASK: the document c-delete deletes: two versions, the second holding the block
# ask ASK, a comment, an open block ask, a person's review and a link from another document of
# OWNER, links-<NAME>. Sets the doc_* of the document, doc_ask (its ask), comment, review,
# link_id and link_ref.
document() {
  local owner="$1" name="$2" block="$3" id slug ref
  upload "$owner" "$name" "$(printf '# The design of %s\n\nThe first version of the design.\n' "$row")"
  upload "$owner" "$name" "$(design "$block" "Which store keeps the records of $name in $row?")"
  id="$doc_id" slug="$doc_slug" ref="$doc_ref"
  ask_of "$owner" "$id" "$block"
  doc_ask="$ask"
  comment_on "$owner" "$id" "$slug"
  request person POST "/api/v1/artifacts/$id/reviews" '{"state": "approved", "reason": "It reads well."}'
  want_status 201 "$row" "$person reviews $name"
  review="$(jq -er '.id' "$work/body")" || fail "$row" "$person reviews $name" "no id: $(body)"
  pass "$row" "$person approved $name ($review)"
  upload "$owner" "links-$name" "The design lives at $ref."
  link_id="$doc_id" link_ref="$doc_ref" target_ref="$ref"
  wait_until "the reference index holds the link from links-$name to $name" 60 linked
  doc_id="$id" doc_slug="$slug" doc_ref="$ref" doc_name="$name" doc_owner="$owner"
}

# written OWNER NAME: a document of two versions and nothing else; sets the doc_*.
written() {
  upload "$1" "$2" "$(printf '# %s\n\nThe first version of %s in %s.\n' "$2" "$2" "$row")"
  upload "$1" "$2" "$(printf '# %s\n\nThe second version of %s in %s.\n' "$2" "$2" "$row")"
}

# --- the delete, the restore and what they leave --------------------------------------------------

# delete_doc VERSION AS ID WHAT: DELETE /api/VERSION/artifacts/ID as AS answers 204 and no body. The
# shared bearer names the writer in the body; a person's cookie and a broker's session send none.
delete_doc() {
  if [[ "$2" == agent ]]; then
    request agent DELETE "/api/$1/artifacts/$3" "$(actor_body)"
  else
    request "$2" DELETE "/api/$1/artifacts/$3"
  fi
  want_status 204 "$row" "DELETE /api/$1/artifacts/{id} deletes $4"
  [[ ! -s "$work/body" ]] || fail "$row" "DELETE /api/$1/artifacts/{id} deletes $4" "a 204 with a body: $(body)"
  pass "$row" "DELETE /api/$1/artifacts/{id} deletes $4: 204, no body"
}

# restore_doc VERSION AS ID WHAT: POST /api/VERSION/artifacts/ID/restores as AS answers 200 with
# the artifact, live.
restore_doc() {
  if [[ "$2" == agent ]]; then
    request agent POST "/api/$1/artifacts/$3/restores" "$(actor_body)"
  else
    request "$2" POST "/api/$1/artifacts/$3/restores"
  fi
  want_status 200 "$row" "POST /api/$1/artifacts/{id}/restores restores $4"
  expect "$row" "POST /api/$1/artifacts/{id}/restores answers $4, live" \
    "$(jq -cn --arg i "$3" '[$i, null, null]')" '[.id, .deleted_at, .deleted_by]'
}

# by_kind and by_id are the actor the row's 410s and lists must name: the writer unless the row
# deletes as someone else.
by_kind=session
by_id="$session"

# deleted_answer WHAT: the last answer is 410 ARTIFACT_DELETED, naming who deleted the document
# ($by_kind, $by_id), when (an RFC 3339 time) and the command that brings it back.
deleted_answer() {
  want_status 410 "$row" "$1 answers 410"
  expect "$row" "$1 answers 410 ARTIFACT_DELETED naming $by_id, the time and dispatch artifact-restore" \
    "$(jq -cn --arg k "$by_kind" --arg i "$by_id" '["ARTIFACT_DELETED", $k, $i, true, true]')" \
    '[.code, .deleted_by.kind, .deleted_by.id,
      (.deleted_at | type == "string" and test("^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}")),
      (.error | type == "string" and contains("dispatch artifact-restore"))]'
}

# reads_gone ID WHAT: GET /api/v1/artifacts/ID and GET /api/v2/artifacts/ID answer the deleted
# document's 410.
reads_gone() {
  get "/api/v1/artifacts/$1"
  deleted_answer "GET /api/v1/artifacts/{id} of $2"
  get "/api/v2/artifacts/$1"
  deleted_answer "GET /api/v2/artifacts/{id} of $2"
}

# reads_live ID WHAT: GET /api/v1/artifacts/ID answers the document, live.
reads_live() {
  get "/api/v1/artifacts/$1"
  want_status 200 "$row" "GET /api/v1/artifacts/{id} reads $2"
  expect "$row" "GET /api/v1/artifacts/{id} reads $2, live" \
    "$(jq -cn --arg i "$1" '[$i, null]')" '[.id, .deleted_at]'
}

# listed OWNER ID WANT WHAT: OWNER's default list of documents lists ID (WANT true) or not (false).
listed() {
  get "$(owner_path "$1")/artifacts"
  want_status 200 "$row" "$4"
  expect "$row" "$4" "$3" --arg d "$2" 'any(.[]; .id == $d)'
}

# listed_deleted OWNER ID WHAT: OWNER's include_deleted=true list lists ID with who deleted it
# ($by_kind, $by_id), when, and no text.
listed_deleted() {
  get "$(owner_path "$1")/artifacts?include_deleted=true"
  want_status 200 "$row" "$3"
  expect "$row" "$3" "$(jq -cn --arg k "$by_kind" --arg i "$by_id" '[[$k, $i, "string", false]]')" \
    --arg d "$2" '[.[] | select(.id == $d) | [.deleted_by.kind, .deleted_by.id, (.deleted_at | type), has("markdown")]]'
}

# events_path OWNER ID: the events a delete and a restore of document ID of OWNER are appended to,
# newest first: the issue's history, or a project document's own events.
events_path() {
  case "$1" in
    issue:*) printf '/api/v1/issues/%s/events?order=desc&limit=200' "${1#issue:}" ;;
    project:*) printf '/api/v1/artifacts/%s/events?order=desc&limit=200' "$2" ;;
  esac
}

# events_name TYPE OWNER ID WANT WHAT: the actors of the TYPE events of document ID are WANT, a
# JSON list of [kind, id].
events_name() {
  get "$(events_path "$2" "$3")"
  want_status 200 "$row" "$5"
  expect "$row" "$5" "$4" --arg t "$1" --arg d "$3" \
    '[.[] | select(.type == $t and .payload.artifact.id == $d) | [.actor.kind, .actor.id]]'
}

# one_event TYPE OWNER ID WHAT: one TYPE event of document ID, naming $by_kind and $by_id.
one_event() {
  events_name "$1" "$2" "$3" "$(jq -cn --arg k "$by_kind" --arg i "$by_id" '[[$k, $i]]')" "$4"
}

# gone_whole OWNER ID NAME: what a delete leaves: the 410 at both versions, out of the default
# list, in the include_deleted list naming who and when, and one artifact.removed naming them.
gone_whole() {
  reads_gone "$2" "$3"
  listed "$1" "$2" false "the default list of ${1#*:} leaves $3 out"
  listed_deleted "$1" "$2" "the include_deleted=true list of ${1#*:} lists $3 with who deleted it, when, and no text"
  one_event artifact.removed "$1" "$2" "one artifact.removed of $3 names $by_id"
}

# --- the walk of the route table -------------------------------------------------------------------

# A walk sends every route that is keyed by a document, or that writes
# or reads a document its request names, for one document. Walked over a live twin of the document
# (walking=live) it is part of the fixture: each request reaches its route and is answered as a live
# document is, which shows the request the deleted document is then sent is one the route takes.
# Walked over the deleted document (walking=deleted), each answer is the 410, each in a subshell of
# its own. The twin answers a write as a live document does, so it is a document of its own and
# never the one deleted.
walking=live

# route LABEL AS METHOD PATH [JSON]: one route of the walk.
route() {
  local label="$1"
  shift
  if [[ "$walking" == live ]]; then
    request "$@"
    live_answer "$label"
  else
    each route_gone "$label" "$@"
  fi
}
route_gone() {
  local label="$1"
  shift
  request "$@"
  deleted_answer "$label"
}

# live_answer LABEL: the live twin's answer reached the route (not "no route") and is not the
# deleted answer, a server error or no answer. The harness's server holds a Rewrite and Define
# model (the stand-in run-server.sh names with FAKE_MODEL_PORT), so the twin's Rewrite of an ask is
# answered 202 like any other write that reaches its route, and its Define 201, the stand-in's
# answer to a Define no row scripts being the definition's failure.
live_answer() {
  local code
  code="$(jq -r '.code? // ""' "$work/body" 2>/dev/null)"
  case "$status" in
    410 | 5?? | 000 | curl* | broker*) fail "$row" "the live twin answers $1" "HTTP $status: $(body)" ;;
  esac
  if [[ "$status" == 404 ]] && jq -e '.error | startswith("no route")' "$work/body" >/dev/null 2>&1; then
    fail "$row" "the live twin answers $1" "no such route: $(body)"
  fi
  pass "$row" "the live twin answers $1: HTTP $status${code:+ $code}"
}

# latest_of ID: keeps the number of the latest version of the document ID at $rowdir/latest-ID, the
# version a review of a version names.
latest_of() {
  get "/api/v1/artifacts/$1"
  want_status 200 "$row" "read the latest version of $1"
  jq -er '[.versions[].number] | max' "$work/body" >"$rowdir/latest-$1" ||
    fail "$row" "read the latest version of $1" "no version: $(body)"
}

# walk ID SLUG NAME OWNER BLOCK: the routes keyed by a document, for the document ID
# (slug SLUG, file name NAME) of OWNER, whose block BLOCK is an ask block. A live twin's latest
# version is read as its walk starts; a deleted document's, before the delete (walk_fixture).
walk() {
  local id="$1" slug="$2" name="$3" owner="$4" block="$5" by_slug latest
  [[ "$walking" != live ]] || latest_of "$id"
  latest="$(<"$rowdir/latest-$id")"
  local w comment_body ask_body edit_body version_body review='{"state": "approved", "reason": "Approved."}'
  w="$(writer)"
  comment_body="$(jq -cn --argjson w "$w" '{body: "A comment the walk writes.", actor: $w}')"
  ask_body="$(jq -cn --argjson w "$w" \
    '{question: "Which day does the walk end?", options: [{label: "Monday"}, {label: "Friday"}], actor: $w}')"
  edit_body="$(jq -cn --argjson w "$w" '{ops: [{op: "insert", after: "end", markdown: "A line the walk adds."}], actor: $w}')"
  version_body="$(jq -cn --argjson w "$w" '{summary: "Named by the walk.", actor: $w}')"
  by_slug="$(owner_path "$owner")/artifacts"
  # 3.3, by slug or file name: first, while the live twin still holds its name.
  route "GET $by_slug/{slug}" agent GET "$by_slug/$slug"
  route "GET $by_slug/{file name}" agent GET "$by_slug/$(q "$name")"
  route "GET $by_slug/{slug}/blocks" agent GET "$by_slug/$slug/blocks"
  route "GET $by_slug/{slug}/text" agent GET "$by_slug/$slug/text"
  route "GET $by_slug/{slug}/versions/{number}" agent GET "$by_slug/$slug/versions/1"
  if [[ "$owner" == project:* ]]; then
    route "GET $by_slug/{slug}/summary" agent GET "$by_slug/$slug/summary"
  fi
  route "POST $by_slug/{slug}/edits" agent POST "$by_slug/$slug/edits" "$edit_body"
  route "POST $by_slug/{slug}/versions" agent POST "$by_slug/$slug/versions" "$version_body"
  # 3.1, by id at /api/v1.
  route "GET /api/v1/artifacts/{id}" agent GET "/api/v1/artifacts/$id"
  route "POST /api/v1/artifacts/{id}/approval-requests" agent POST "/api/v1/artifacts/$id/approval-requests" \
    "$(jq -cn --argjson w "$w" '{actor: $w, summary: "Approve the walk."}')"
  route "POST /api/v1/artifacts/{id}/asks" agent POST "/api/v1/artifacts/$id/asks" "$ask_body"
  route "GET /api/v1/artifacts/{id}/blocks" agent GET "/api/v1/artifacts/$id/blocks"
  route "GET /api/v1/artifacts/{id}/blocks/{block_id}" agent GET "/api/v1/artifacts/$id/blocks/$block"
  route "POST /api/v1/artifacts/{id}/blocks/{block_id}/keep" person POST "/api/v1/artifacts/$id/blocks/$block/keep" \
    '{"text_sha256": "0000000000000000000000000000000000000000000000000000000000000000"}'
  route "GET /api/v1/artifacts/{id}/changes" agent GET "/api/v1/artifacts/$id/changes?from=1&to=2"
  route "POST /api/v1/artifacts/{id}/comments" agent POST "/api/v1/artifacts/$id/comments" "$comment_body"
  route "POST /api/v1/artifacts/{id}/edits" agent POST "/api/v1/artifacts/$id/edits" "$edit_body"
  route "POST /api/v1/artifacts/{id}/plan-reviews" agent POST "/api/v1/artifacts/$id/plan-reviews" \
    "$(jq -cn --argjson w "$w" '{actor: $w, version: 1}')"
  route "POST /api/v1/artifacts/{id}/rebuild" person POST "/api/v1/artifacts/$id/rebuild" '{}'
  route "POST /api/v1/artifacts/{id}/reviews" person POST "/api/v1/artifacts/$id/reviews" "$review"
  route "GET /api/v1/artifacts/{id}/spec-form" agent GET "/api/v1/artifacts/$id/spec-form"
  route "GET /api/v1/artifacts/{id}/subscribers" person GET "/api/v1/artifacts/$id/subscribers"
  route "DELETE /api/v1/artifacts/{id}/subscribers/{session_id}" person DELETE \
    "/api/v1/artifacts/$id/subscribers/$session"
  route "GET /api/v1/artifacts/{id}/text" agent GET "/api/v1/artifacts/$id/text"
  route "POST /api/v1/artifacts/{id}/versions" agent POST "/api/v1/artifacts/$id/versions" "$version_body"
  route "GET /api/v1/artifacts/{id}/versions/{number}" agent GET "/api/v1/artifacts/$id/versions/1"
  # The deleted document's latest version, which no write of this walk moves. The twin's writes
  # above may have moved its own latest past the one read as its walk started; its answer reaches
  # the route either way.
  route "POST /api/v1/artifacts/{id}/versions/{number}/reviews" person POST \
    "/api/v1/artifacts/$id/versions/$latest/reviews" "$review"
  # 3.2, by id at /api/v2.
  route "GET /api/v2/artifacts/{id}" agent GET "/api/v2/artifacts/$id"
  route "POST /api/v2/artifacts/{id}/asks" agent POST "/api/v2/artifacts/$id/asks" "$ask_body"
  route "POST /api/v2/artifacts/{id}/comments" agent POST "/api/v2/artifacts/$id/comments" "$comment_body"
  route "POST /api/v2/artifacts/{id}/reviews" person POST "/api/v2/artifacts/$id/reviews" "$review"
  route "POST /api/v2/artifacts/{id}/edits" agent POST "/api/v2/artifacts/$id/edits" "$edit_body"
  route "POST /api/v2/artifacts/{id}/versions" agent POST "/api/v2/artifacts/$id/versions" "$version_body"
  route "POST /api/v2/artifacts/{id}/approval-requests" agent POST "/api/v2/artifacts/$id/approval-requests" \
    "$(jq -cn --argjson w "$w" '{actor: $w, summary: "Approve the walk."}')"
  route "POST /api/v2/artifacts/{id}/plan-reviews" agent POST "/api/v2/artifacts/$id/plan-reviews" \
    "$(jq -cn --argjson w "$w" '{actor: $w, version: 1}')"
  route "POST /api/v2/artifacts/{id}/rebuilds" person POST "/api/v2/artifacts/$id/rebuilds" '{}'
  route "GET /api/v2/artifacts/{id}/blocks/{block_id}" agent GET "/api/v2/artifacts/$id/blocks/$block"
  route "GET /api/v2/artifacts/{id}/changes" agent GET "/api/v2/artifacts/$id/changes?version_from=1&version_to=2"
  route "GET /api/v2/artifacts/{id}/versions" agent GET "/api/v2/artifacts/$id/versions"
  route "GET /api/v2/artifacts/{id}/versions/{number}" agent GET "/api/v2/artifacts/$id/versions/1"
  route "GET /api/v2/artifacts/{id}/subscribers" person GET "/api/v2/artifacts/$id/subscribers"
  route "DELETE /api/v2/artifacts/{id}/subscribers/{session_id}" person DELETE \
    "/api/v2/artifacts/$id/subscribers/$session"
  # The renames last, so every read by file name above found the name the document holds.
  route "PATCH /api/v1/artifacts/{id}" person PATCH "/api/v1/artifacts/$id" \
    "$(jq -cn --arg n "renamed-$name" '{name: $n}')"
  route "PATCH /api/v2/artifacts/{id}" person PATCH "/api/v2/artifacts/$id" \
    "$(jq -cn --arg n "renamed-again-$name" '{name: $n}')"
}

# walk_reaching KEY ID SLUG BLOCK ASK SUGGESTION LENS ANCHORED_ASK: the routes that are
# keyed by something else and reach the document ID of issue KEY: a suggestion's accept and reject
# (SUGGESTION, a suggestion comment on it), a comment anchored to it, the reword, the Rewrite and
# the Define of its ask ASK (of block BLOCK), the Rewrite of ANCHORED_ASK, an issue ask anchored to
# it, a Define of its words, the reader's own marks of it, the reference reads of its text and
# blocks, a new lens on it, a finding and a risk under LENS (a
# pre-mortem lens on it, which walk_fixture invoked), the state, the settle and a pointer of its
# own node and of LENS, and its pre-mortem conversion.
walk_reaching() {
  local key="$1" id="$2" slug="$3" block="$4" ask="$5" suggestion="$6" lens="$7" anchored_ask="$8" w ref block_ref node version
  w="$(writer)"
  ref="dispatch://$key/artifact/$slug"
  # A block id's `_` is written %5F in a reference.
  block_ref="$ref#b-${block//_/%5F}"
  route "POST /api/v1/comments/{id}/accept" person POST "/api/v1/comments/$suggestion/accept" '{}'
  route "POST /api/v1/comments/{id}/reject" person POST "/api/v1/comments/$suggestion/reject" '{}'
  route "PUT /api/v2/comments/{id}/state accepted" person PUT "/api/v2/comments/$suggestion/state" \
    '{"state": "accepted"}'
  route "PUT /api/v2/comments/{id}/state rejected" person PUT "/api/v2/comments/$suggestion/state" \
    '{"state": "rejected"}'
  # Anchored to words the suggestion does not replace: the twin's accept above replaced its own.
  route "POST /api/v1/issues/{key}/comments anchored to the document" agent POST "/api/v1/issues/$key/comments" \
    "$(jq -cn --arg s "$slug" --argjson w "$w" \
      '{body: "A comment the walk anchors.", anchor: {artifact: $s, quote: "which the review reads"}, actor: $w}')"
  route "PATCH /api/v1/asks/{id} of its block ask" agent PATCH "/api/v1/asks/$ask" \
    "$(jq -cn --argjson w "$w" '{question: "Which store keeps the walk'"'"'s records, reworded?", actor: $w}')"
  # The Rewrite is a person's: the shared bearer proves none (actingPerson).
  route "POST /api/v1/asks/{id}/rewrites of its block ask" person POST "/api/v1/asks/$ask/rewrites"
  route "POST /api/v2/asks/{id}/rewrites of its block ask" person POST "/api/v2/asks/$ask/rewrites"
  route "POST /api/v1/asks/{id}/rewrites of an issue ask anchored to the document" person POST \
    "/api/v1/asks/$anchored_ask/rewrites"
  route "POST /api/v2/asks/{id}/rewrites of an issue ask anchored to the document" person POST \
    "/api/v2/asks/$anchored_ask/rewrites"
  # A Define is a person's, as the Rewrite is.
  for version in v1 v2; do
    route "POST /api/$version/definitions of its words" person POST "/api/$version/definitions" \
      "$(jq -cn --arg d "$id" '{document: $d, words: ["design"]}')"
    route "POST /api/$version/definitions of its block ask" person POST "/api/$version/definitions" \
      "$(jq -cn --arg a "$ask" '{ask_id: $a, words: ["store"]}')"
  done
  route "GET /api/v1/me/documents/{id}/read" person GET "/api/v1/me/documents/$id/read"
  route "PUT /api/v1/me/documents/{id}/read" person PUT "/api/v1/me/documents/$id/read" '{"version": 1}'
  route "GET /api/v2/me/marks/document/{id}" person GET "/api/v2/me/marks/document/$id"
  route "PATCH /api/v2/me/marks/document/{id}" person PATCH "/api/v2/me/marks/document/$id" '{"read_version": 1}'
  route "PATCH /api/v2/me/marks naming it" person PATCH "/api/v2/me/marks" \
    "$(jq -cn --arg i "$id" '{items: [{kind: "document", id: $i, read_version: 1}]}')"
  route "GET /api/v1/references/questions?kind=artifact" agent GET "/api/v1/references/questions?kind=artifact&id=$id"
  route "GET /api/v1/references?to={block}" agent GET "/api/v1/references?to=$(q "$block_ref")"
  route "GET /api/v1/references?to={block}@v2" agent GET "/api/v1/references?to=$(q "$block_ref@v2")"
  route "GET /api/v2/references?to={block}" agent GET "/api/v2/references?to=$(q "$block_ref")"
  route "GET /api/v2/references?to={block}@v2" agent GET "/api/v2/references?to=$(q "$block_ref@v2")"
  route "POST /api/v1/issues/{key}/lenses on the document" agent POST "/api/v1/issues/$key/lenses" \
    "$(jq -cn --arg o "$ref" --argjson w "$w" '{on: $o, kind: "trade-off", actor: $w}')"
  route "POST /api/v2/issues/{key}/lenses on the document" agent POST "/api/v2/issues/$key/lenses" \
    "$(jq -cn --arg o "$ref" --argjson w "$w" '{on: $o, kind: "trade-off", actor: $w}')"
  # The lens's address is one percent-encoded path segment of the finding's route.
  route "POST /api/v1/issues/{key}/nodes/{id}/findings under its lens" agent POST \
    "/api/v1/issues/$key/nodes/$(q "$lens")/findings" \
    "$(jq -cn --argjson w "$w" '{text: "A finding the walk adds.", actor: $w}')"
  route "POST /api/v1/issues/{key}/risks under its lens" agent POST "/api/v1/issues/$key/risks" \
    "$(jq -cn --arg l "$lens" --argjson w "$w" \
      '{lens: $l, heading: "The walk stalls.", early_warning: "Rows stop.", prevention: "Batch it.", actor: $w}')"
  # The state, the settle and a pointer of the document's own node and of LENS, each address one
  # percent-encoded path segment. The state route moves the twin's nodes to overtaken, so its
  # settles reach the route's 409 NODE_NOT_PROPOSED; no pointer goes out of a document, so the
  # twin's own node answers the store's 400 INVALID_POINTER, and a pre-mortem keeps its kind, so
  # the twin's lens answers 409 POINTER_ALREADY_ASSERTED.
  for node in "own node|$ref" "lens|$lens"; do
    route "POST /api/v1/issues/{key}/nodes/{id}/state on its ${node%%|*}" agent POST \
      "/api/v1/issues/$key/nodes/$(q "${node#*|}")/state" "$(jq -cn --argjson w "$w" '{state: "overtaken", actor: $w}')"
    route "POST /api/v1/issues/{key}/nodes/{id}/settle on its ${node%%|*}" person POST \
      "/api/v1/issues/$key/nodes/$(q "${node#*|}")/settle" '{}'
  done
  route "POST /api/v1/issues/{key}/nodes/{id}/pointers on its own node" agent POST \
    "/api/v1/issues/$key/nodes/$(q "$ref")/pointers" \
    "$(jq -cn --argjson w "$w" '{kind: "has_kind", action: "append", to: "trade-off", actor: $w}')"
  route "POST /api/v1/issues/{key}/nodes/{id}/pointers on its lens" agent POST \
    "/api/v1/issues/$key/nodes/$(q "$lens")/pointers" \
    "$(jq -cn --argjson w "$w" '{kind: "has_kind", action: "retarget", from: "pre-mortem", to: "trade-off", actor: $w}')"
  # A dry run, which writes nothing should the conversion take the document; neither the twin nor
  # design.md is a pre-mortem document, and the deleted document's refusal comes before its text
  # is read.
  route "POST /api/v1/issues/{key}/artifacts/{slug}/premortem-convert, a dry run" agent POST \
    "/api/v1/issues/$key/artifacts/$slug/premortem-convert" \
    "$(jq -cn --argjson w "$w" '{prevented_by: [], dry_run: true, actor: $w}')"
}

# suggest KEY SLUG: a suggestion comment on the words "second version" of issue KEY's document SLUG;
# sets $suggestion.
suggest() {
  send POST "/api/v1/issues/$1/comments" "$(jq -cn --arg s "$2" --argjson w "$(writer)" \
    '{body: "Say it plainly.", anchor: {artifact: $s, quote: "second version"},
      suggestion: {replace_with: "next version"}, actor: $w}')"
  want_status 201 "$row" "suggest a change to $2"
  suggestion="$(jq -er '.id' "$work/body")" || fail "$row" "suggest a change to $2" "no id: $(body)"
  pass "$row" "suggested a change to $2 ($suggestion)"
}

# premortem KEY SLUG: the writer invokes a lens of kind pre-mortem on issue KEY's document SLUG;
# sets $lens to its address, which the walk's finding and risk are written under.
premortem() {
  send POST "/api/v1/issues/$1/lenses" "$(jq -cn --arg o "dispatch://$1/artifact/$2" --argjson w "$(writer)" \
    '{on: $o, kind: "pre-mortem", actor: $w}')"
  want_status 201 "$row" "invoke a pre-mortem on $2"
  lens="$(jq -er '.address' "$work/body")" || fail "$row" "invoke a pre-mortem on $2" "no address: $(body)"
  pass "$row" "invoked a pre-mortem on $2 ($lens)"
}

# The live reads: they answer for the deleted document as they answered before the
# delete. snapshot keeps what one answers, and same_as_before compares the answer after the delete
# with it: its status, and the ids it holds (uuids anywhere in the body, so a list and a page
# compare alike), all of them (same) or each of those read before (kept, for an event log, which
# the delete appends to).
ids_filter='[.. | strings | select(test("^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$"))] | unique'

# snapshot NAME AS PATH: keeps the status and the ids of GET PATH as AS under NAME, a read that
# answers 200 before the delete, so the compare after it holds the document's own answer.
snapshot() {
  request "$2" GET "$3"
  want_status 200 "$row" "read $3 before the delete"
  printf '%s\n' "$status" >"$rowdir/$1.status"
  jq -c "$ids_filter" "$work/body" >"$rowdir/$1.ids" 2>/dev/null || printf '[]\n' >"$rowdir/$1.ids"
  pass "$row" "read $3 before the delete: HTTP $status, $(jq length "$rowdir/$1.ids") id(s)"
}

# same_as_before MODE NAME AS PATH LABEL: GET PATH as AS answers as it did before the delete.
same_as_before() {
  local ids
  request "$3" GET "$4"
  want_status "$(<"$rowdir/$2.status")" "$row" "$5 answers as before the delete"
  ids="$(jq -c "$ids_filter" "$work/body" 2>/dev/null || printf '[]')"
  if [[ "$1" == same ]]; then
    [[ "$ids" == "$(<"$rowdir/$2.ids")" ]] ||
      fail "$row" "$5 reads what it read before the delete" "ids $ids, want $(<"$rowdir/$2.ids")"
  else
    jq -en --argjson b "$(<"$rowdir/$2.ids")" --argjson a "$ids" '($b - $a) == []' >/dev/null ||
      fail "$row" "$5 still reads what it read before the delete" "ids $ids, want each of $(<"$rowdir/$2.ids")"
  fi
  pass "$row" "$5 answers as before the delete (HTTP $status)"
}

# live_lenses MODE REF LENS: the lens invoked before the delete stays readable, with all its data.
live_lenses() {
  get "/api/v2/lenses?on=$(q "$2")"
  want_status 200 "$row" "GET /api/v2/lenses reads the document's retained lens"
  expect "$row" "GET /api/v2/lenses lists the pre-delete lens on its document" true --arg o "$2" --arg l "$3" \
    '.on.address == $o and any(.lenses[]; .address == $l and .kind.id == "pre-mortem" and .on == $o and .state == "live")'
  if [[ "$1" == snapshot ]]; then
    jq -cS . "$work/body" >"$rowdir/lenses.before"
  else
    expect "$row" "GET /api/v2/lenses keeps all the pre-delete lens's data" "$(<"$rowdir/lenses.before")" '.'
  fi
}

# live_reads MODE ID OWNER KEY: the Live rows of the route table for the document ID of OWNER,
# MODE `snapshot` before the delete and `compare` after it. The /artifacts/{id} reads of its asks,
# comments and events are a project document's: an issue document's answer 400 ARTIFACT_LINKED,
# before the delete and after it, and its issue's own reads below stand for them.
live_reads() {
  local id="$2" owner="$3" key="$4" name label mode as path
  local -a reads
  reads=(
    "reviews|same|agent|/api/v1/artifacts/$id/reviews"
    "v2-reviews|same|agent|/api/v2/artifacts/$id/reviews"
  )
  if [[ "$owner" == project:* ]]; then
    reads+=(
      "asks|same|agent|/api/v1/artifacts/$id/asks"
      "comments|same|agent|/api/v1/artifacts/$id/comments"
      "events|kept|agent|/api/v1/artifacts/$id/events?limit=200"
      "v2-asks|same|agent|/api/v2/artifacts/$id/asks"
      "v2-comments|same|agent|/api/v2/artifacts/$id/comments"
      "v2-events|kept|agent|/api/v2/artifacts/$id/events"
    )
  fi
  if [[ "$owner" == issue:* ]]; then
    each live_lenses "$1" "$doc_ref" "$doc_lens"
    reads+=(
      "issue-comments|same|agent|/api/v1/issues/$key/comments"
      "issue-asks|same|agent|/api/v1/issues/$key/asks"
      "issue-results|same|agent|/api/v1/issues/$key/results"
      "v2-issue-comments|same|agent|/api/v2/issues/$key/comments"
      "v2-issue-asks|same|agent|/api/v2/issues/$key/asks"
      "v2-issue-checks|same|agent|/api/v2/issues/$key/checks"
      "issue-references|kept|agent|/api/v1/issues/$key/references"
      "v2-issue-references|kept|agent|/api/v2/issues/$key/references"
      "comment|same|agent|/api/v1/comments/$comment"
      "v2-comment|same|agent|/api/v2/comments/$comment"
      "people-nodes|kept|person|/api/v1/people/$person/nodes"
      "v2-nodes|kept|person|/api/v2/nodes?person=$person"
    )
  fi
  for name in "${reads[@]}"; do
    IFS='|' read -r label mode as path <<<"$name"
    if [[ "$1" == snapshot ]]; then
      snapshot "${owner%%:*}-$label" "$as" "$path"
    else
      each same_as_before "$mode" "${owner%%:*}-$label" "$as" "$path" "GET ${path%%\?*} of the deleted document (Live)"
    fi
  done
}

# references_mark ID REF: the reference reads answer the deleted document as live, its node marked
# with who deleted it and when, the link to it still read.
references_mark() {
  local v
  for v in v1 v2; do
    get "/api/$v/references?to=$(q "$2")"
    want_status 200 "$row" "GET /api/$v/references?to= the deleted document answers"
    expect "$row" "GET /api/$v/references?to= marks the deleted document and keeps the link to it" \
      "$(jq -cn --arg k "$by_kind" --arg i "$by_id" '[$k, $i, "string", true]')" --arg l "$link_ref" \
      '[(.node // .items[0].node // {}) as $n | $n.deleted_by.kind, $n.deleted_by.id, ($n.deleted_at | type),
        ([.. | objects | .document? | strings] | any(. == $l))]'
    get "/api/$v/block-links?from=$(q "$link_ref")&to=$(q "$2")"
    want_status 200 "$row" "GET /api/$v/block-links from the link to the deleted document answers (Live)"
    pass "$row" "GET /api/$v/block-links from the link to the deleted document answers 200 (Live)"
  done
}

# marks_leave_out ID: alice's marks of kind document leave the deleted document out.
marks_leave_out() {
  request person GET "/api/v2/me/marks?kind=document"
  want_status 200 "$row" "GET /api/v2/me/marks?kind=document answers"
  expect "$row" "GET /api/v2/me/marks?kind=document leaves the deleted document out" false \
    --arg d "$1" 'any(.items[]; .id == $d)'
}

# anchor_ask KEY SLUG: opens an issue ask anchored to words the suggestion does not replace.
# Sets anchored_ask to its id.
anchor_ask() {
  send POST "/api/v1/issues/$1/asks" "$(jq -cn --arg s "$2" --argjson w "$(writer)" \
    '{question: "Which store keeps the records?", anchor: {artifact: $s, quote: "which the review reads"}, actor: $w}')"
  want_status 201 "$row" "ask anchored to $2"
  anchored_ask="$(jq -er '.id' "$work/body")" || fail "$row" "ask anchored to $2" "no id: $(body)"
  pass "$row" "opened ask anchored to $2 ($anchored_ask)"
}

# walk_fixture: the documents a whole walk reads: the issue's document (`document`), a live twin of
# it with a suggestion, a pre-mortem lens and an anchored issue ask of its own, and a project
# document with its own twin, each with what the Live rows read. design.md holds a suggestion,
# a pre-mortem lens and an anchored issue ask too. Sets doc_*, pdoc_*, the twins' ids and the
# anchored asks' ids.
walk_fixture() {
  document "issue:$key" twin.md twin_ask
  twin_id="$doc_id" twin_slug="$doc_slug" twin_ask_id="$doc_ask"
  suggest "$key" "$twin_slug"
  twin_suggestion="$suggestion"
  premortem "$key" "$twin_slug"
  twin_lens="$lens"
  anchor_ask "$key" "$twin_slug"
  twin_anchored_ask="$anchored_ask"
  document "project:$project" project-twin.md project_twin_ask
  ptwin_id="$doc_id" ptwin_slug="$doc_slug"
  document "project:$project" project-design.md project_ask
  pdoc_id="$doc_id" pdoc_slug="$doc_slug" pdoc_ref="$doc_ref" pdoc_link_ref="$link_ref"
  document "issue:$key" design.md design_ask
  suggest "$key" "$doc_slug"
  doc_suggestion="$suggestion" doc_link_ref="$link_ref"
  premortem "$key" "$doc_slug"
  doc_lens="$lens"
  anchor_ask "$key" "$doc_slug"
  doc_anchored_ask="$anchored_ask"
  # alice's mark of the document, which the marks list then lists and must leave out once deleted.
  request person PATCH "/api/v2/me/marks/document/$doc_id" '{"read_version": 1}'
  want_status 200 "$row" "mark $doc_name read for $person"
  request person GET "/api/v2/me/marks?kind=document"
  want_status 200 "$row" "read $person's marks of documents"
  jq -e --arg d "$doc_id" 'any(.items[]; .id == $d)' "$work/body" >/dev/null ||
    fail "$row" "$person's marks list the document marked read" "$(body)"
  pass "$row" "$person's marks of documents list $doc_name"
  walking=live
  walk "$twin_id" "$twin_slug" twin.md "issue:$key" twin_ask
  walk_reaching "$key" "$twin_id" "$twin_slug" twin_ask "$twin_ask_id" "$twin_suggestion" "$twin_lens" "$twin_anchored_ask"
  walk "$ptwin_id" "$ptwin_slug" project-twin.md "project:$project" project_twin_ask
  live_reads snapshot "$doc_id" "issue:$key" "$key"
  live_reads snapshot "$pdoc_id" "project:$project" "$key"
  latest_of "$doc_id"
  latest_of "$pdoc_id"
  pass "$row" "design.md stands at version $(<"$rowdir/latest-$doc_id"), project-design.md at $(<"$rowdir/latest-$pdoc_id")"
}

# walk_deleted: the walk over the deleted documents walk_fixture made, and the Live rows.
walk_deleted() {
  walking=deleted
  walk "$doc_id" "$doc_slug" design.md "issue:$key" design_ask
  walk_reaching "$key" "$doc_id" "$doc_slug" design_ask "$doc_ask" "$doc_suggestion" "$doc_lens" "$doc_anchored_ask"
  walk "$pdoc_id" "$pdoc_slug" project-design.md "project:$project" project_ask
  live_reads compare "$doc_id" "issue:$key" "$key"
  live_reads compare "$pdoc_id" "project:$project" "$key"
  link_ref="$doc_link_ref" each references_mark "$doc_id" "$doc_ref"
  link_ref="$pdoc_link_ref" each references_mark "$pdoc_id" "$pdoc_ref"
  each marks_leave_out "$doc_id"
}

# walk_row DELETER: the c-delete walk, both documents deleted by DELETER and then restored: DELETE
# /api/v1/artifacts/{id} and `dispatch artifact-restore` naming each by its slug (v1), DELETE and
# POST …/restores at /api/v2 (v2), or `dispatch artifact-delete` and `dispatch artifact-restore`
# naming each by its file name (cli), where `dispatch doc-read` of the deleted document, before
# its restore, exits non-zero naming ARTIFACT_DELETED. Each restored document reads live again.
walk_row() {
  tree
  walk_fixture
  checks
  case "$1" in
    v1 | v2)
      delete_doc "$1" agent "$doc_id" design.md
      delete_doc "$1" agent "$pdoc_id" project-design.md
      ;;
    cli)
      run "$row" "dispatch artifact-delete --issue $key --artifact design.md" \
        artifact-delete --issue "$key" --artifact design.md
      pass "$row" "dispatch artifact-delete --issue $key --artifact design.md exits 0"
      run "$row" "dispatch artifact-delete --project $project --artifact project-design.md" \
        artifact-delete --project "$project" --artifact project-design.md
      pass "$row" "dispatch artifact-delete --project $project --artifact project-design.md exits 0"
      ;;
  esac
  walk_deleted
  if [[ "$1" == cli ]]; then
    refused_cli "dispatch doc-read of the deleted document exits non-zero naming ARTIFACT_DELETED" \
      ARTIFACT_DELETED doc-read --issue "$key" --artifact design-md
  fi
  case "$1" in
    v1)
      cli_restored "--issue $key" "$doc_slug"
      cli_restored "--project $project" "$pdoc_slug"
      ;;
    v2)
      restore_doc v2 agent "$doc_id" design.md
      restore_doc v2 agent "$pdoc_id" project-design.md
      ;;
    cli)
      cli_restored "--issue $key" design.md
      cli_restored "--project $project" project-design.md
      ;;
  esac
  reads_live "$doc_id" "design.md, restored"
  reads_live "$pdoc_id" "project-design.md, restored"
}

# cli_restored "--issue KEY"|"--project KEY" ARTIFACT: `dispatch artifact-restore` of ARTIFACT of
# that owner exits 0.
cli_restored() {
  local -a owner
  read -r -a owner <<<"$1"
  run "$row" "dispatch artifact-restore $1 --artifact $2" artifact-restore "${owner[@]}" --artifact "$2"
  pass "$row" "dispatch artifact-restore $1 --artifact $2 exits 0"
}

# --- the rows of c-delete --------------------------------------------------------------------------

# delete-v1: the shared bearer, naming the writer, deletes a written document of an open issue with
# DELETE /api/v1/artifacts/{id}; the document reads 410 at both versions, leaves the default list,
# is listed with include_deleted=true naming who and when, and the issue's history holds one
# artifact.removed naming the writer.
row_delete_v1() {
  tree
  document "issue:$key" design.md design_ask
  checks
  delete_doc v1 agent "$doc_id" design.md
  gone_whole "issue:$key" "$doc_id" design.md
}

# delete-v2: the same delete through DELETE /api/v2/artifacts/{id}, then the whole walk.
row_delete_v2() { walk_row v2; }

# delete-cli-filename: the same delete through `dispatch artifact-delete` naming the document by its
# file name, then the whole walk, `dispatch doc-read` of the deleted document among it (walk_row).
row_delete_cli_filename() { walk_row cli; }

# closed-issue: a document of a closed issue is deleted, and restored by its slug.
row_closed_issue() {
  tree
  written "issue:$key" design.md
  set_status done "close $key"
  checks
  delete_doc v1 agent "$doc_id" "design.md of the closed $key"
  gone_whole "issue:$key" "$doc_id" design.md
  run "$row" "dispatch artifact-restore --artifact $doc_slug" artifact-restore --issue "$key" --artifact "$doc_slug"
  pass "$row" "dispatch artifact-restore --issue $key --artifact $doc_slug exits 0"
  reads_live "$doc_id" "design.md of the closed $key, restored"
  get "/api/v1/issues/$key"
  want_status 200 "$row" "read $key"
  expect "$row" "$key is still closed" '"done"' '.status'
}

# project-written: a project's document that holds two versions is deleted, its events hold the
# artifact.removed, and it is restored by its slug.
row_project_written() {
  tree
  written "project:$project" notes.md
  checks
  delete_doc v1 agent "$doc_id" "$project's notes.md"
  gone_whole "project:$project" "$doc_id" notes.md
  run "$row" "dispatch artifact-restore --project $project --artifact $doc_slug" \
    artifact-restore --project "$project" --artifact "$doc_slug"
  pass "$row" "dispatch artifact-restore --project $project --artifact $doc_slug exits 0"
  reads_live "$doc_id" "$project's notes.md, restored"
  listed "project:$project" "$doc_id" true "the default list of $project lists notes.md again"
}

# project-untouched: a project's document made from its name alone, never written in, is deleted
# the same way, and restored by its slug.
row_project_untouched() {
  tree
  upload "project:$project" "Untouched notes"
  checks
  delete_doc v1 agent "$doc_id" "$project's untouched document"
  gone_whole "project:$project" "$doc_id" "Untouched notes"
  run "$row" "dispatch artifact-restore --project $project --artifact $doc_slug" \
    artifact-restore --project "$project" --artifact "$doc_slug"
  pass "$row" "dispatch artifact-restore --project $project --artifact $doc_slug exits 0"
  reads_live "$doc_id" "$project's untouched document, restored"
}

# read-only-token: a read-only token alice mints is refused 403 READ_ONLY_TOKEN by the command, both
# deletes and both restores, and the document stays as it was each time.
row_read_only_token() {
  tree
  written "issue:$key" design.md
  request person POST "/api/v1/me/agent-tokens" "$(jq -cn --arg n "document-delete $row $stamp" '{name: $n, scopes: ["read"]}')"
  want_status 201 "$row" "$person mints a read-only token"
  jq -er '.token' "$work/body" >"$rowdir/read-only" || fail "$row" "$person mints a read-only token" "$(body)"
  printf 'Authorization: Bearer %s\n' "$(<"$rowdir/read-only")" >"$rowdir/read-only.auth"
  pass "$row" "$person minted a read-only token"
  checks
  (
    token="$(<"$rowdir/read-only")"
    refused_cli "dispatch artifact-delete with a read-only token exits non-zero naming READ_ONLY_TOKEN" \
      READ_ONLY_TOKEN artifact-delete --issue "$key" --artifact design.md
  ) || exit 1
  request "bearer:$rowdir/read-only.auth" DELETE "/api/v1/artifacts/$doc_id"
  answers 403 READ_ONLY_TOKEN "DELETE /api/v1/artifacts/{id} with a read-only token is refused READ_ONLY_TOKEN"
  request "bearer:$rowdir/read-only.auth" DELETE "/api/v2/artifacts/$doc_id"
  answers 403 READ_ONLY_TOKEN "DELETE /api/v2/artifacts/{id} with a read-only token is refused READ_ONLY_TOKEN"
  reads_live "$doc_id" "design.md after the refused deletes"
  delete_doc v1 agent "$doc_id" "design.md, by the writer"
  request "bearer:$rowdir/read-only.auth" POST "/api/v1/artifacts/$doc_id/restores"
  answers 403 READ_ONLY_TOKEN "POST /api/v1/artifacts/{id}/restores with a read-only token is refused READ_ONLY_TOKEN"
  request "bearer:$rowdir/read-only.auth" POST "/api/v2/artifacts/$doc_id/restores"
  answers 403 READ_ONLY_TOKEN "POST /api/v2/artifacts/{id}/restores with a read-only token is refused READ_ONLY_TOKEN"
  get "/api/v1/artifacts/$doc_id"
  deleted_answer "GET /api/v1/artifacts/{id} after the refused restores"
}

# mint_session NAME SESSION [PROJECT]: a token of the fake broker naming SESSION, acting for alice,
# bound to a key of its own, at $rowdir/NAME.key and $rowdir/NAME.token. With PROJECT, the token is
# a named token of that one project (project scope named), the kind an operator's entry or a job's
# entry mints for one project; without it, a token acting as its person (project scope person).
# writer-refusals-session.ts mints the second kind alone, so the first is that token with its
# answer, the base64url JSON after the fake's prefix, rewritten to name the project.
mint_session() {
  "$bun_bin" "$broker_session" mint "$rowdir/$1.key" "$2" "$person" "${3:-$project}" \
    >"$rowdir/$1.token" 2>"$work/curl" || fail "$row" "mint a token of the fake broker for $2" "$(<"$work/curl")"
  if [[ -n "${3:-}" ]]; then
    local minted answer padded
    minted="$(<"$rowdir/$1.token")"
    answer="$(printf '%s' "${minted#fake-broker-token.}" | tr '_-' '/+')"
    padded="$answer$(printf '%*s' $(((4 - ${#answer} % 4) % 4)) '' | tr ' ' '=')"
    answer="$(printf '%s' "$padded" | base64 -d | jq -c --arg p "$3" '.project_scope = "named" | .projects = [$p]')" ||
      fail "$row" "rewrite the broker token to name $3" "the minted token does not decode"
    printf 'fake-broker-token.%s' "$(printf '%s' "$answer" | base64 -w0 | tr '+/' '-_' | tr -d '=')" >"$rowdir/$1.token"
  fi
  pass "$row" "minted a token of the fake broker naming $2${3:+, of project $3 alone}"
}

# public_again: $project public again, as other-project leaves it however it ends: while any
# project is private, GET /api/v1/search/coverage answers 404 to every caller that may not read
# every project, the shared bearer among them, and the meaning rows after other-project read it.
public_again() {
  query "$row" "make $project public again" "update projects set visibility = 'public' where key = '$project' returning key"
  [[ "$answer" == "$project" ]] || fail "$row" "make $project public again" "updated '$answer'"
}

# other-project: on a public project, a token of another project deletes and restores a document
# at both /api/v1 and /api/v2; once the project is private, that same token is refused 403
# PROJECT_SCOPE by both deletes and both restores and the document stays live, while the same kind
# of token naming the document's own project deletes it. The project is public again when the row
# ends (public_again).
row_other_project() {
  tree
  written "issue:$key" design.md
  local other="O${stamp}$(printf '%02d' "$number")"
  make_project "$other"
  mint_session other "019a1c09-0e0e-7000-8000-$(printf '%012d' "$number")" "$other"
  mint_session own "019a1c09-0f0f-7000-8000-$(printf '%012d' "$number")" "$project"
  checks
  delete_doc v1 broker:other "$doc_id" "design.md on a public project, by a token of $other"
  restore_doc v1 broker:other "$doc_id" "design.md on a public project, by a token of $other"
  delete_doc v2 broker:other "$doc_id" "design.md on a public project, by a token of $other"
  restore_doc v2 broker:other "$doc_id" "design.md on a public project, by a token of $other"
  # The row runs in a subshell of its own (run_row), so this trap makes the project public again
  # when a failed check ends the row before its last step does.
  trap public_again EXIT
  query "$row" "make $project private" "update projects set visibility = 'private' where key = '$project' returning key"
  [[ "$answer" == "$project" ]] || fail "$row" "make $project private" "updated '$answer'"
  pass "$row" "made $project private, as no route does"
  request broker:other DELETE "/api/v1/artifacts/$doc_id"
  answers 403 PROJECT_SCOPE "DELETE /api/v1/artifacts/{id} with a token of $other is refused PROJECT_SCOPE on a private project"
  request broker:other DELETE "/api/v2/artifacts/$doc_id"
  answers 403 PROJECT_SCOPE "DELETE /api/v2/artifacts/{id} with a token of $other is refused PROJECT_SCOPE on a private project"
  request broker:other POST "/api/v1/artifacts/$doc_id/restores"
  answers 403 PROJECT_SCOPE "POST /api/v1/artifacts/{id}/restores with a token of $other is refused PROJECT_SCOPE on a private project"
  request broker:other POST "/api/v2/artifacts/$doc_id/restores"
  answers 403 PROJECT_SCOPE "POST /api/v2/artifacts/{id}/restores with a token of $other is refused PROJECT_SCOPE on a private project"
  query "$row" "read the mark of design.md" "select d.deleted_at is null from artifacts a left join artifact_deletions d on d.artifact_id = a.id where a.id = '$doc_id'"
  [[ "$answer" == t ]] || fail "$row" "the refused deletes left design.md live" "artifact_deletions.deleted_at is null reads '$answer'"
  pass "$row" "the refused deletes left design.md live"
  delete_doc v1 broker:own "$doc_id" "design.md, by a token of $project"
  trap - EXIT
  public_again
  pass "$row" "made $project public again"
}

# include-deleted: both include_deleted=true lists at /api/v1 and /api/v2 list the deleted document
# with its metadata, who deleted it and when, and no text, while a live document of the same list
# carries its text where the list is asked for text; include_deleted=1, a blank value and a
# repeated value are each refused 400 INVALID_QUERY on the issue's and the project's lists at both
# versions; the rows stay: both versions are still stored.
row_include_deleted() {
  tree
  written "issue:$key" kept.md
  local kept="$doc_id"
  written "issue:$key" design.md
  checks
  delete_doc v1 agent "$doc_id" design.md
  listed_deleted "issue:$key" "$doc_id" "GET /api/v1/issues/{key}/artifacts?include_deleted=true lists design.md, who, when and no text"
  expect "$row" "the /api/v1 list holds the deleted document's metadata" \
    "$(jq -cn --arg s "$doc_slug" '[[$s, "design.md", "doc", false]]')" --arg d "$doc_id" \
    '[.[] | select(.id == $d) | [.slug, .name, .kind, .primary]]'
  get "/api/v2/issues/$key/artifacts?include_deleted=true&include=text"
  want_status 200 "$row" "GET /api/v2/issues/{key}/artifacts?include_deleted=true&include=text answers"
  expect "$row" "the /api/v2 list holds design.md with who, when and no text, and kept.md with its text" \
    "$(jq -cn --arg k "$by_kind" --arg i "$by_id" '[[$k, $i, "string", false], [true]]')" \
    --arg d "$doc_id" --arg l "$kept" \
    '[(.items[] | select(.id == $d) | [.deleted_by.kind, .deleted_by.id, (.deleted_at | type), has("markdown")]),
      (.items[] | select(.id == $l) | [.markdown | type == "string"])]'
  local list bad
  for list in "v1/issues/$key" "v1/projects/$project" "v2/issues/$key" "v2/projects/$project"; do
    for bad in "include_deleted=1" "include_deleted=" "include_deleted=true&include_deleted=x"; do
      get "/api/$list/artifacts?$bad"
      answers 400 INVALID_QUERY "GET /api/${list%/*}/{key}/artifacts?$bad answers 400 INVALID_QUERY"
    done
  done
  query "$row" "count design.md's stored versions" "select count(*) from artifact_versions where artifact_id = '$doc_id'"
  [[ "$answer" == 2 ]] || fail "$row" "the deleted document's rows stay: both versions" "read $answer version(s)"
  pass "$row" "the deleted document's rows stay: both versions are stored"
}

# actor_row AS KIND ID: deletes and restores as AS, and every record of the two names KIND ID: the
# include_deleted=true list, the 410, artifact.removed and artifact.restored.
actor_row() {
  local as="$1"
  by_kind="$2" by_id="$3"
  checks
  delete_doc v1 "$as" "$doc_id" "design.md, as $3"
  listed_deleted "issue:$key" "$doc_id" "the include_deleted=true list names $3"
  get "/api/v1/artifacts/$doc_id"
  deleted_answer "GET /api/v1/artifacts/{id}"
  one_event artifact.removed "issue:$key" "$doc_id" "artifact.removed names $3"
  restore_doc v1 "$as" "$doc_id" "design.md, as $3"
  one_event artifact.restored "issue:$key" "$doc_id" "artifact.restored names $3"
}

# actor-broker-session: a session the broker proves, presenting its token with no body, is the
# actor of the delete and of the restore.
row_actor_broker_session() {
  tree
  written "issue:$key" design.md
  local proved
  proved="019a1c09-0d0d-7000-8000-$(printf '%012d' "$number")"
  mint_session proved "$proved"
  actor_row broker:proved session "$proved"
}

# actor-body: the shared bearer with the body {"actor": {"kind": "session", "id": "ses-other"}} is
# recorded as ses-other; so is `dispatch artifact-delete` and `dispatch artifact-restore` run as it.
row_actor_body() {
  tree
  written "issue:$key" cli.md
  local cli_doc="$doc_id" cli_slug="$doc_slug"
  written "issue:$key" design.md
  actor_row agent session "$session"
  run "$row" "dispatch artifact-delete --artifact $cli_slug" artifact-delete --issue "$key" --artifact "$cli_slug"
  pass "$row" "dispatch artifact-delete --issue $key --artifact $cli_slug exits 0"
  listed_deleted "issue:$key" "$cli_doc" "the include_deleted=true list names $session for the command's delete"
  one_event artifact.removed "issue:$key" "$cli_doc" "the command's artifact.removed names $session"
  run "$row" "dispatch artifact-restore --artifact $cli_slug" artifact-restore --issue "$key" --artifact "$cli_slug"
  pass "$row" "dispatch artifact-restore --issue $key --artifact $cli_slug exits 0"
  one_event artifact.restored "issue:$key" "$cli_doc" "the command's artifact.restored names $session"
}

# actor-person: alice's own cookie, with no body, is the actor of the delete and of the restore.
row_actor_person() {
  tree
  written "issue:$key" design.md
  actor_row person user "$person"
}

# not_deletable ID WHY WHAT: both deletes of ID are refused 409 ARTIFACT_NOT_DELETABLE naming WHY,
# and the document still reads.
not_deletable() {
  local v
  for v in v1 v2; do
    request agent DELETE "/api/$v/artifacts/$1" "$(actor_body)"
    answers 409 ARTIFACT_NOT_DELETABLE "DELETE /api/$v/artifacts/{id} of $3 is refused ARTIFACT_NOT_DELETABLE"
    expect "$row" "the refusal of $3 says why: $2" true --arg w "$2" '.error | contains($w)'
  done
  get "/api/v1/artifacts/$1"
  want_status 200 "$row" "$3 still reads after the refusals"
  pass "$row" "$3 still reads after the refusals"
}

# primary: the issue's primary document is refused, by both deletes and by the command.
row_primary() {
  tree
  get "/api/v1/issues/$key/artifacts"
  want_status 200 "$row" "read $key's documents"
  local spec
  spec="$(jq -er 'first(.[] | select(.primary) | .id)' "$work/body")" || fail "$row" "find $key's spec" "$(body)"
  pass "$row" "found $key's spec ($spec)"
  checks
  not_deletable "$spec" "primary document" "$key's spec"
  refused_cli "dispatch artifact-delete of the spec exits non-zero naming ARTIFACT_NOT_DELETABLE" \
    ARTIFACT_NOT_DELETABLE artifact-delete --issue "$key" --artifact spec.md
}

# plan-md: a document that plays a role, the issue's plan.md, is refused.
row_plan_md() {
  tree
  upload "issue:$key" plan.md "$(printf '# The plan of %s\n\nBuild it.\n' "$row")"
  checks
  not_deletable "$doc_id" "plan role" "$key's plan.md"
}

# lists: every default list of the documents leaves the deleted ones out, an issue's and a
# project's, at /api/v1 and /api/v2; include_deleted=true lists them; unlinked=true with
# include_deleted=true lists the project's own alone.
row_lists() {
  tree
  written "issue:$key" design.md
  local issue_doc="$doc_id"
  written "project:$project" notes.md
  local project_doc="$doc_id" path present
  for path in "/api/v1/issues/$key/artifacts|.[]|$issue_doc" "/api/v2/issues/$key/artifacts|.items[]|$issue_doc" \
    "/api/v1/projects/$project/artifacts|.[]|$issue_doc $project_doc" \
    "/api/v2/projects/$project/artifacts|.items[]|$issue_doc $project_doc"; do
    IFS='|' read -r url items present <<<"$path"
    get "$url"
    want_status 200 "$row" "read $url"
    jq -e --arg ids "$present" "[$items | .id] as \$l | (\$ids | split(\" \")) | all(. as \$i | \$l | index(\$i))" \
      "$work/body" >/dev/null || fail "$row" "$url lists the documents before the delete" "$(body)"
    pass "$row" "$url lists the documents before the delete"
  done
  checks
  delete_doc v1 agent "$issue_doc" "$key's design.md"
  delete_doc v1 agent "$project_doc" "$project's notes.md"
  for path in "/api/v1/issues/$key/artifacts|.[]|$issue_doc" "/api/v2/issues/$key/artifacts|.items[]|$issue_doc" \
    "/api/v1/projects/$project/artifacts|.[]|$issue_doc $project_doc" \
    "/api/v2/projects/$project/artifacts|.items[]|$issue_doc $project_doc"; do
    IFS='|' read -r url items present <<<"$path"
    each lists_without "$url" "$items" "$present"
    each lists_with "$url?include_deleted=true" "$items" "$present"
  done
  each lists_with "/api/v1/projects/$project/artifacts?include_deleted=true&unlinked=true" '.[]' "$project_doc"
  each lists_with "/api/v2/projects/$project/artifacts?include_deleted=true&issue=none" '.items[]' "$project_doc"
}
lists_without() {
  get "$1"
  want_status 200 "$row" "read $1"
  expect "$row" "$1 leaves the deleted documents out" true --arg ids "$3" \
    "[$2 | .id] as \$l | (\$ids | split(\" \")) | all(. as \$i | \$l | index(\$i) | not)"
}
lists_with() {
  get "$1"
  want_status 200 "$row" "read $1"
  expect "$row" "$1 lists the deleted documents, marked" true --arg ids "$3" \
    "[$2 | select(.deleted_at != null) | .id] as \$l | (\$ids | split(\" \")) | all(. as \$i | \$l | index(\$i))"
}

# issue-read: the issue's own read at /api/v1 and /api/v2 and `dispatch read --issue` leave the
# deleted document out.
row_issue_read() {
  tree
  written "issue:$key" design.md
  local v
  for v in v1 v2; do
    get "/api/$v/issues/$key"
    want_status 200 "$row" "read $key at /api/$v"
    jq -e --arg d "$doc_id" 'any(.artifacts[]; .id == $d)' "$work/body" >/dev/null ||
      fail "$row" "GET /api/$v/issues/{key} lists design.md before the delete" "$(body)"
    pass "$row" "GET /api/$v/issues/{key} lists design.md before the delete"
  done
  run "$row" "dispatch read --issue $key" read --issue "$key"
  grep -qF -- "- $doc_slug (design.md, doc)" "$work/out" ||
    fail "$row" "dispatch read --issue lists design.md before the delete" "$(<"$work/out")"
  pass "$row" "dispatch read --issue lists design.md before the delete"
  checks
  delete_doc v1 agent "$doc_id" design.md
  for v in v1 v2; do
    get "/api/$v/issues/$key"
    want_status 200 "$row" "GET /api/$v/issues/{key} answers"
    expect "$row" "GET /api/$v/issues/{key} leaves design.md out of its artifacts" false \
      --arg d "$doc_id" 'any(.artifacts[]; .id == $d)'
  done
  run "$row" "dispatch read --issue $key" read --issue "$key"
  if grep -qF -- "- $doc_slug (design.md, doc)" "$work/out"; then
    fail "$row" "dispatch read --issue leaves design.md out" "$(<"$work/out")"
  fi
  pass "$row" "dispatch read --issue leaves design.md out"
}

# The words a search row's document holds, which no other document of the run holds: the keyword
# search finds it by the first, and the meaning search at a past time (below) by the passage, whose
# words the dev embedder hashes (packages/envoy/internal/dispatch/embed/dev.go), so a query of them
# reaches its window.
search_text() {
  printf '# Field notes of %s\n\nThe %s survey counted marbled quoll burrows beside the saltbush %s ridge, where the fennel lanterns hum.\n' \
    "$row" "$1" "$1"
}
search_query() { printf 'marbled quoll burrows saltbush %s ridge fennel lanterns' "$1"; }

# keyword_finds WORD ID WANT: the keyword search for WORD in the row's project, at /api/v1 and
# /api/v2, finds the document ID (WANT true) or does not (false).
keyword_finds() {
  get "/api/v1/search/results?q=$(q "$1")&project=$project&keywords_only=true"
  [[ "$status" == 200 ]] || return 1
  [[ "$(jq -r --arg d "$2" 'any(.results[]; .kind == "document" and .id == $d)' "$work/body")" == "$3" ]] || return 1
  get "/api/v2/search-results?q=$(q "$1")&project=$project&keywords_only=true"
  [[ "$status" == 200 ]] || return 1
  [[ "$(jq -r --arg d "$2" 'any(.items[]; .kind == "document" and .id == $d)' "$work/body")" == "$3" ]]
}

# The search by meaning is a search at a past time, at a cut taken after the row's last write: after
# the upload's windows are embedded, after the delete, and after the restore.
# "Meaning search of the present reads no comment or document window"
# (packages/envoy/cmd/dispatch/README.md): every meaning statement of the present leaves the
# document arm out, and finds a document by its words alone. "A search at a past time (`as_of`)
# still reads comment and document windows by meaning", so only a search at a cut can find the
# document by meaning or leave it out: at a cut after the delete it reads the delete's mark, and at
# one after the restore it reads none. /api/v1 alone searches at a cut: /api/v2 declares no as_of
# (400 QUERY_KEY_UNKNOWN), so its search is read at the present.

# search_at QUERY CUT: the search for QUERY in the row's project at the cut CUT, at /api/v1. A
# search at a cut that the keyword fill has not reached answers 409 AS_OF_SEARCH_NOT_FILLED, and the
# fill's reach stays 1 s behind the database's clock, so the search is sent again every half second,
# for up to 30 s, while it answers that; the caller reads the last answer.
search_at() {
  local deadline=$((SECONDS + 30))
  while :; do
    get "/api/v1/search?q=$(q "$1")&project=$project&as_of=$(q "$2")"
    [[ "$status" == 409 && "$(jq -r '.code // ""' "$work/body" 2>/dev/null)" == AS_OF_SEARCH_NOT_FILLED ]] || return 0
    ((SECONDS < deadline)) || return 0
    sleep 0.5
  done
}

# meaning_finds QUERY ID CUT: the search for QUERY in the row's project at the cut CUT finds a
# block of the document ID by meaning: block_id is what the meaning list sets on a document's hit,
# and the keyword list sets none.
meaning_finds() {
  search_at "$1" "$3"
  [[ "$status" == 200 ]] || return 1
  jq -e --arg d "$2" 'any(.results[]; .kind == "document" and .id == $d and .block_id != null)' \
    "$work/body" >/dev/null
}

# meaning_leaves_out QUERY ID CUT: the search for QUERY at /api/v1 at the cut CUT, and at /api/v2 at
# the present, holds no hit of ID.
meaning_leaves_out() {
  search_at "$1" "$3"
  want_status 200 "$row" "search by meaning at a cut after the delete"
  expect "$row" "the search by meaning at a cut after the delete leaves the deleted document out" false \
    --arg d "$2" 'any(.results[]; .kind == "document" and .id == $d)'
  get "/api/v2/search-results?q=$(q "$1")&project=$project"
  want_status 200 "$row" "search /api/v2 at the present after the delete"
  expect "$row" "the /api/v2 search at the present leaves the deleted document out" false \
    --arg d "$2" 'any(.items[]; .kind == "document" and .id == $d)'
}

# coverage_filled: the server has filled its coverage counts (GET /api/v1/search/coverage answers
# 503 SEARCH_COVERAGE_NOT_FILLED until then).
coverage_filled() {
  get "/api/v1/search/coverage"
  [[ "$status" != 503 || "$(jq -r '.code // ""' "$work/body" 2>/dev/null)" != SEARCH_COVERAGE_NOT_FILLED ]]
}

# embedder: the server embeds; a server with no embedder fails the row here, since no window of
# the document can be found by meaning there, and the row must not pass by skipping.
embedder() {
  wait_until "the server's search coverage is filled" 120 coverage_filled
  want_status 200 "$row" "read the search coverage"
  [[ -n "$(jq -r '.identity // ""' "$work/body")" ]] ||
    fail "$row" "the server has an embedder" "GET /api/v1/search/coverage answers identity null: run with DISPATCH_E2E_EMBEDDER=1"
  pass "$row" "the server embeds with $(jq -r '.identity' "$work/body")"
}

# blocks_embedded ID: every block of the document ID that holds words carries a vector of its text.
blocks_embedded() {
  get "/api/v1/artifacts/$1/blocks"
  [[ "$status" == 200 ]] || return 1
  jq -e 'any(.[]; .type == "paragraph") and all(.[]; .type != "paragraph" or .embedding == "embedded")' \
    "$work/body" >/dev/null
}

# keyword-search: the keyword search leaves the deleted document out.
row_keyword_search() {
  tree
  local word="tarnwick${number}"
  upload "issue:$key" field-notes.md "$(search_text "$word")"
  wait_until "the keyword search finds field-notes.md" 60 keyword_finds "$word" "$doc_id" true
  checks
  delete_doc v1 agent "$doc_id" field-notes.md
  wait_until "the keyword search at /api/v1 and /api/v2 leaves field-notes.md out" 5 keyword_finds "$word" "$doc_id" false
}

# meaning-search: the meaning search, at a past time after the delete, leaves the deleted document
# out; the same search at a cut after the upload's windows were embedded finds it.
row_meaning_search() {
  tree
  embedder
  local word="tarnwick${number}"
  upload "issue:$key" field-notes.md "$(search_text "$word")"
  wait_until "every block of field-notes.md is embedded" 180 blocks_embedded "$doc_id"
  clock
  wait_until "the search by meaning finds a block of field-notes.md" 30 meaning_finds "$(search_query "$word")" "$doc_id" "$cut"
  checks
  delete_doc v1 agent "$doc_id" field-notes.md
  clock
  meaning_leaves_out "$(search_query "$word")" "$doc_id" "$cut"
}

# route-table: DELETE /api/v1/artifacts/{id} deletes the document of c-delete, and a project's
# document, and the walk reads every route of the route table for both.
row_route_table() { walk_row v1; }

# second-delete: a second delete of a deleted document answers 204, at both versions and by the
# command, and appends no event; the command says who deleted it and when.
row_second_delete() {
  tree
  written "issue:$key" design.md
  checks
  delete_doc v1 agent "$doc_id" design.md
  delete_doc v1 agent "$doc_id" "design.md a second time"
  delete_doc v2 agent "$doc_id" "design.md a third time"
  one_event artifact.removed "issue:$key" "$doc_id" "the issue's history holds one artifact.removed of design.md"
  get "/api/v1/issues/$key/artifacts?include_deleted=true"
  want_status 200 "$row" "read when design.md was deleted"
  local deleted_at
  deleted_at="$(jq -er --arg d "$doc_id" 'first(.[] | select(.id == $d) | .deleted_at)' "$work/body")" ||
    fail "$row" "the include_deleted=true list says when design.md was deleted" "$(body)"
  run "$row" "dispatch artifact-delete of the deleted design.md" artifact-delete --issue "$key" --artifact design.md
  pass "$row" "dispatch artifact-delete of the deleted design.md exits 0"
  printed "the command names who deleted design.md" "$session"
  printed "the command names the day design.md was deleted" "${deleted_at:0:10}"
  one_event artifact.removed "issue:$key" "$doc_id" "the command's second delete appended no artifact.removed"
}

# at_cut ID CUT WANT WHAT: the reads of the document ID as of CUT answer it live (WANT live) or as
# deleted (WANT deleted).
at_cut() {
  get "/api/v1/artifacts/$1?as_of=$(q "$2")"
  if [[ "$3" == live ]]; then
    want_status 200 "$row" "GET /api/v1/artifacts/{id}?as_of= $4"
    expect "$row" "GET /api/v1/artifacts/{id}?as_of= $4 reads both versions" '[2,null]' '[(.versions | length), .deleted_at]'
    get "/api/v1/artifacts/$1/text?as_of=$(q "$2")"
    want_status 200 "$row" "GET /api/v1/artifacts/{id}/text?as_of= $4"
    expect "$row" "GET /api/v1/artifacts/{id}/text?as_of= $4 reads the second version" true '.markdown | contains("The second version")'
    listed_at "$1" "$2" true "$4"
  else
    deleted_answer "GET /api/v1/artifacts/{id}?as_of= $4"
    listed_at "$1" "$2" false "$4"
  fi
}
listed_at() {
  get "/api/v1/issues/$key/artifacts?as_of=$(q "$2")"
  want_status 200 "$row" "GET /api/v1/issues/{key}/artifacts?as_of= $4"
  expect "$row" "GET /api/v1/issues/{key}/artifacts?as_of= $4 $([[ "$3" == true ]] && printf lists || printf 'leaves out') design.md" \
    "$3" --arg d "$1" 'any(.[]; .id == $d)'
}

# as-of: a read at a past time before the delete answers the document as it stood; one between the
# delete and the restore answers 410; one after the restore answers it live again.
row_as_of() {
  tree
  written "issue:$key" design.md
  clock
  local before="$cut" between after
  sleep 1
  checks
  delete_doc v1 agent "$doc_id" design.md
  clock
  between="$cut"
  at_cut "$doc_id" "$before" live "before the delete"
  at_cut "$doc_id" "$between" deleted "between the delete and the restore"
  sleep 1
  restore_doc v1 agent "$doc_id" design.md
  clock
  after="$cut"
  at_cut "$doc_id" "$after" live "after the restore"
}

# removed-event: the delete of an issue's document appends one artifact.removed to the issue's
# history, and the delete of a project's document one to the document's own events, each naming
# the writer and carrying the document.
row_removed_event() {
  tree
  written "issue:$key" design.md
  local issue_doc="$doc_id"
  written "project:$project" notes.md
  local project_doc="$doc_id"
  checks
  delete_doc v1 agent "$issue_doc" "$key's design.md"
  one_event artifact.removed "issue:$key" "$issue_doc" "$key's history holds one artifact.removed of design.md naming $session"
  delete_doc v1 agent "$project_doc" "$project's notes.md"
  one_event artifact.removed "project:$project" "$project_doc" "notes.md's own events hold one artifact.removed naming $session"
}

# reference-targets: links to the deleted document and to its block both read as deleted, not
# gone, with the same actor and time. The document keeps its name; the block gives none of its text.
row_reference_targets() {
  tree
  document "issue:$key" design.md design_ask
  # A block id's `_` is written %5F in a reference.
  local block_ref="$doc_ref#b-design%5Fask"
  get "/api/v1/reference-targets?ref=$(q "$doc_ref")&ref=$(q "$block_ref")"
  want_status 200 "$row" "read the reference targets before the delete"
  jq -e '[.targets[].gone] == [false, false]' "$work/body" >/dev/null ||
    fail "$row" "both targets read before the delete" "$(body)"
  pass "$row" "both targets read before the delete"
  checks
  delete_doc v1 agent "$doc_id" design.md
  local version member want
  want="$(jq -cn --arg k "$by_kind" --arg i "$by_id" \
    '[[false, "design.md", "string", $k, $i], [false, true, true, "", false]]')"
  for version in v1 v2; do
    member=targets
    [[ "$version" == v1 ]] || member=items
    get "/api/$version/reference-targets?ref=$(q "$doc_ref")&ref=$(q "$block_ref")"
    want_status 200 "$row" "GET /api/$version/reference-targets answers"
    expect "$row" "GET /api/$version/reference-targets marks the document and block alike, without block text" "$want" \
      ".$member"' | .[0] as $doc | .[1] as $block |
      [[$doc.gone, $doc.name, ($doc.deleted_at | type), $doc.deleted_by.kind, $doc.deleted_by.id],
       [$block.gone, ($block.deleted_at == $doc.deleted_at), ($block.deleted_by == $doc.deleted_by),
        $block.name, ($block | has("text_tree"))]]'
  done
}

# upload_refused PATH NAME WHAT: an upload under NAME to PATH is refused 410 ARTIFACT_DELETED,
# naming dispatch artifact-restore.
upload_refused() {
  send POST "$1" "$(jq -cn --arg n "$2" --argjson w "$(writer)" '{name: $n, content: "A text under a deleted name.\n", actor: $w}')"
  answers 410 ARTIFACT_DELETED "$3 is refused ARTIFACT_DELETED"
  expect "$row" "$3's refusal names dispatch artifact-restore" true '.error | contains("dispatch artifact-restore")'
}

# upload-under-name: an upload under the name or the slug of a deleted document, to an issue or a
# project, at /api/v1 and /api/v2, is refused 410, and the deleted document keeps its versions.
row_upload_under_name() {
  tree
  written "issue:$key" design.md
  local issue_doc="$doc_id" issue_slug="$doc_slug"
  written "project:$project" notes.md
  local project_doc="$doc_id" project_slug="$doc_slug"
  checks
  delete_doc v1 agent "$issue_doc" "$key's design.md"
  delete_doc v1 agent "$project_doc" "$project's notes.md"
  each upload_refused "/api/v1/issues/$key/artifacts" design.md "POST /api/v1/issues/{key}/artifacts under design.md"
  each upload_refused "/api/v1/issues/$key/artifacts" "$issue_slug" "POST /api/v1/issues/{key}/artifacts under its slug $issue_slug"
  each upload_refused "/api/v2/issues/$key/artifacts" design.md "POST /api/v2/issues/{key}/artifacts under design.md"
  each upload_refused "/api/v1/projects/$project/artifacts" notes.md "POST /api/v1/projects/{key}/artifacts under notes.md"
  each upload_refused "/api/v1/projects/$project/artifacts" "$project_slug" "POST /api/v1/projects/{key}/artifacts under its slug $project_slug"
  each upload_refused "/api/v2/projects/$project/artifacts" notes.md "POST /api/v2/projects/{key}/artifacts under notes.md"
  query "$row" "count the deleted documents' versions" \
    "select count(*) from artifact_versions where artifact_id in ('$issue_doc', '$project_doc')"
  [[ "$answer" == 4 ]] || fail "$row" "the refused uploads wrote no version" "read $answer version(s), want 4"
  pass "$row" "the refused uploads wrote no version"
}

# restored ID WHAT: the restored document reads live and is listed again.
restored() {
  reads_live "$1" "$2"
  listed "issue:$key" "$1" true "the default list of $key lists $2 again"
}

# restore-v1, restore-v2: POST /api/v1 and /api/v2 /artifacts/{id}/restores bring the document back.
row_restore_v1() {
  tree
  written "issue:$key" design.md
  checks
  delete_doc v1 agent "$doc_id" design.md
  restore_doc v1 agent "$doc_id" design.md
  restored "$doc_id" design.md
}
row_restore_v2() {
  tree
  written "issue:$key" design.md
  checks
  delete_doc v1 agent "$doc_id" design.md
  restore_doc v2 agent "$doc_id" design.md
  restored "$doc_id" design.md
}

# cli_restore NAMING: `dispatch artifact-restore` finds the deleted document by NAMING (its slug, its
# file name or its id) and brings it back.
cli_restore() {
  tree
  written "issue:$key" design.md
  local by
  case "$1" in
    slug) by="$doc_slug" ;;
    filename) by=design.md ;;
    id) by="$doc_id" ;;
  esac
  checks
  run "$row" "dispatch artifact-delete --artifact $by" artifact-delete --issue "$key" --artifact "$by"
  pass "$row" "dispatch artifact-delete --issue $key --artifact $by exits 0"
  get "/api/v1/artifacts/$doc_id"
  deleted_answer "GET /api/v1/artifacts/{id} after the command's delete"
  run "$row" "dispatch artifact-restore --artifact $by" artifact-restore --issue "$key" --artifact "$by"
  pass "$row" "dispatch artifact-restore --issue $key --artifact $by exits 0"
  printed "dispatch artifact-restore prints the restored document" design.md
  restored "$doc_id" design.md
}
row_restore_cli_slug() { cli_restore slug; }
row_restore_cli_filename() { cli_restore filename; }
row_restore_cli_id() { cli_restore id; }

# restored-whole: `dispatch artifact-restore`, naming the document by its slug, brings back both
# versions, the comment, the review, the ask and the link, each as it read before the delete.
row_restored_whole() {
  tree
  document "issue:$key" design.md design_ask
  local n
  for n in 1 2; do
    get "/api/v1/artifacts/$doc_id/versions/$n"
    want_status 200 "$row" "read version $n before the delete"
    jq -c '.markdown' "$work/body" >"$rowdir/version-$n"
  done
  snapshot comments agent "/api/v1/issues/$key/comments?artifact=$doc_id"
  snapshot reviews agent "/api/v1/artifacts/$doc_id/reviews"
  checks
  delete_doc v1 agent "$doc_id" design.md
  cli_restored "--issue $key" "$doc_slug"
  for n in 1 2; do
    get "/api/v1/artifacts/$doc_id/versions/$n"
    want_status 200 "$row" "version $n reads after the restore"
    expect "$row" "version $n reads as it did before the delete" "$(<"$rowdir/version-$n")" '.markdown'
  done
  same_as_before same comments agent "/api/v1/issues/$key/comments?artifact=$doc_id" "the comments on design.md"
  expect "$row" "the comment is back" true --arg c "$comment" 'any(.[]; .id == $c)'
  same_as_before same reviews agent "/api/v1/artifacts/$doc_id/reviews" "the reviews of design.md"
  expect "$row" "the review is back" true --arg r "$review" 'any(.[]; .id == $r)'
  ask_reads "$doc_ask" '["open",null]' "design.md's block ask is open again"
  target_ref="$doc_ref"
  linked || fail "$row" "the link from links-design.md reads again" "$(body)"
  pass "$row" "the link from links-design.md reads again"
}

# restored-event: the restore appends one artifact.restored naming the writer, to the issue's
# history for an issue's document and to a project document's own events.
row_restored_event() {
  tree
  written "issue:$key" design.md
  local issue_doc="$doc_id"
  written "project:$project" notes.md
  local project_doc="$doc_id"
  checks
  delete_doc v1 agent "$issue_doc" "$key's design.md"
  restore_doc v1 agent "$issue_doc" "$key's design.md"
  one_event artifact.restored "issue:$key" "$issue_doc" "$key's history holds one artifact.restored of design.md naming $session"
  delete_doc v1 agent "$project_doc" "$project's notes.md"
  restore_doc v1 agent "$project_doc" "$project's notes.md"
  one_event artifact.restored "project:$project" "$project_doc" "notes.md's own events hold one artifact.restored naming $session"
}

# second-restore: a restore of a live document answers 200, changes nothing and appends no event,
# by the API and by the command; so does a second restore of a restored one.
row_second_restore() {
  tree
  written "issue:$key" design.md
  checks
  restore_doc v1 agent "$doc_id" "the live design.md"
  restore_doc v2 agent "$doc_id" "the live design.md at /api/v2"
  run "$row" "dispatch artifact-restore of the live design.md" artifact-restore --issue "$key" --artifact design.md
  pass "$row" "dispatch artifact-restore of the live design.md exits 0"
  events_name artifact.restored "issue:$key" "$doc_id" '[]' "a restore of a live document appends no artifact.restored"
  get "/api/v1/artifacts/$doc_id"
  expect "$row" "the live design.md still holds its two versions" 2 '.versions | length'
  delete_doc v1 agent "$doc_id" design.md
  restore_doc v1 agent "$doc_id" design.md
  restore_doc v1 agent "$doc_id" "design.md a second time"
  one_event artifact.restored "issue:$key" "$doc_id" "the second restore appended no artifact.restored"
}

# search-again: after the restore, the keyword search and the search by meaning find the document
# again, as before the delete; the search by meaning at a past time, a cut after the restore, as
# the one before the delete is at a cut after the upload's windows were embedded and the one after
# the delete at a cut after the delete.
row_search_again() {
  tree
  embedder
  local word="tarnwick${number}"
  upload "issue:$key" field-notes.md "$(search_text "$word")"
  wait_until "the keyword search finds field-notes.md" 60 keyword_finds "$word" "$doc_id" true
  wait_until "every block of field-notes.md is embedded" 180 blocks_embedded "$doc_id"
  clock
  wait_until "the search by meaning finds a block of field-notes.md" 30 meaning_finds "$(search_query "$word")" "$doc_id" "$cut"
  checks
  delete_doc v1 agent "$doc_id" field-notes.md
  wait_until "the keyword search leaves field-notes.md out" 5 keyword_finds "$word" "$doc_id" false
  clock
  meaning_leaves_out "$(search_query "$word")" "$doc_id" "$cut"
  restore_doc v1 agent "$doc_id" field-notes.md
  wait_until "the keyword search at /api/v1 and /api/v2 finds field-notes.md again" 30 keyword_finds "$word" "$doc_id" true
  clock
  wait_until "the search by meaning finds field-notes.md again" 30 meaning_finds "$(search_query "$word")" "$doc_id" "$cut"
}

# --- the rows of c-asks ----------------------------------------------------------------------------

# withdrawn ASK WHAT: ASK is resolved with the delete's kind, document_deleted.
withdrawn() { ask_reads "$1" '["resolved","document_deleted"]' "$2 is resolved document_deleted"; }

# resolved_events OWNER ID WANT WHAT: the ask.resolved events of OWNER, read where the delete of the
# document ID appends them, name the asks WANT (a sorted JSON list of ids), each document_deleted.
resolved_events() {
  get "$(events_path "$1" "$2")"
  want_status 200 "$row" "$4"
  expect "$row" "$4" "$3" \
    '[.[] | select(.type == "ask.resolved" and .payload.resolution.kind == "document_deleted") | .payload.id] | sort'
}

# withdraw: the delete withdraws the document's open block ask and its open approval request, each
# with an ask.resolved, and leaves its answered ask answered.
row_withdraw() {
  tree
  upload "issue:$key" design.md "$(printf '# The design of %s\n\n%s\n\n%s\n' "$row" \
    "$(ask_block open_q "Which store keeps the open records of $row?")" \
    "$(ask_block answered_q "Which store keeps the answered records of $row?")")"
  ask_of "issue:$key" "$doc_id" open_q
  local open="$ask"
  ask_of "issue:$key" "$doc_id" answered_q
  local answered="$ask"
  answer "$answered" Postgres
  approval_request "$doc_id"
  local approval="$ask"
  checks
  delete_doc v1 agent "$doc_id" design.md
  withdrawn "$open" "the open block ask"
  withdrawn "$approval" "the open approval request"
  ask_reads "$answered" '["answered",null]' "the answered block ask stays answered"
  resolved_events "issue:$key" "$doc_id" "$(jq -cn --arg a "$open" --arg b "$approval" '[$a, $b] | sort')" \
    "one ask.resolved for each withdrawn ask, and none for the answered one"
}

# own_ask DOCUMENT BLOCK NOT: the ask that indexes BLOCK of DOCUMENT of the row's issue, open and not
# NOT; sets $own.
own_ask() {
  get "/api/v1/issues/$key/asks"
  [[ "$status" == 200 ]] || return 1
  own="$(jq -r --arg d "$1" --arg b "$2" --arg n "$3" \
    'first(.[] | select(.block_id == $b and .block_artifact.id == $d and .id != $n and .state == "open") | .id) // ""' \
    "$work/body")"
  [[ -n "$own" ]]
}

# copy-open: the deleted document holds an open block ask and another live document a copy of it.
# The document's ask is document_deleted; once the owed settlements have run, the copy's block
# indexes an open ask of its own, which is not the withdrawn one; the restore opens the withdrawn
# ask and leaves the copy its own.
row_copy_open() {
  tree
  local question="Which store keeps the shared records of $row?"
  upload "issue:$key" design.md "$(printf '# The design\n\n%s' "$(ask_block shared_q "$question")")"
  local design="$doc_id"
  ask_of "issue:$key" "$design" shared_q
  local source="$ask"
  upload "issue:$key" notes.md "$(printf '# The notes\n\n%s' "$(ask_block shared_q "$question")")"
  local notes="$doc_id" notes_slug="$doc_slug"
  wait_until "notes.md's block is a copy of design.md's ask" 60 text_holds "issue:$key" "$notes_slug" "copied_from=\"$source\""
  indexed "issue:$key" "$notes" shared_q && fail "$row" "no ask indexes the copy's block" "ask $ask does"
  pass "$row" "no ask indexes the copy's block before the delete"
  checks
  delete_doc v1 agent "$design" design.md
  settled "$notes"
  withdrawn "$source" "design.md's ask"
  own=""
  wait_until "the copy's block indexes an open ask of its own, not the withdrawn one" 60 own_ask "$notes" shared_q "$source"
  local copy_own="$own"
  restore_doc v1 agent "$design" design.md
  settled "$design" "$notes"
  ask_reads "$source" '["open",null]' "the restore opens design.md's ask"
  ask_reads "$copy_own" '["open",null]' "the copy keeps its own ask, open"
  indexed "issue:$key" "$notes" shared_q || fail "$row" "the copy's own ask still indexes its block" "$(body)"
  [[ "$ask" == "$copy_own" ]] || fail "$row" "the copy's own ask still indexes its block" "ask $ask does"
  pass "$row" "the copy's own ask still indexes its block"
}

# copy-held: the deleted document holds a copy of another live document's open ask. That ask stays
# open; an answer to it while the copy is deleted shows on the copy once the restore has settled it.
row_copy_held() {
  tree
  local question="Which store keeps the held records of $row?"
  upload "issue:$key" source.md "$(printf '# The source\n\n%s' "$(ask_block held_q "$question")")"
  local source_doc="$doc_id"
  ask_of "issue:$key" "$source_doc" held_q
  local source="$ask"
  upload "issue:$key" design.md "$(printf '# The design\n\n%s' "$(ask_block held_q "$question")")"
  local design="$doc_id" design_slug="$doc_slug"
  wait_until "design.md's block is a copy of source.md's ask" 60 text_holds "issue:$key" "$design_slug" "copied_from=\"$source\""
  checks
  delete_doc v1 agent "$design" design.md
  ask_reads "$source" '["open",null]' "source.md's ask stays open"
  answer "$source" Files
  restore_doc v1 agent "$design" design.md
  settled "$design" "$source_doc"
  # The copy settles again once its source is answered and once the restore settles it, each a
  # moment after the write that owes it.
  wait_until "the restored copy shows source.md's ask as it now stands, answered" 60 text_holds "issue:$key" \
    "$design_slug" "copied_from=\"$source\"[^}]*state=\"answered\"|state=\"answered\"[^}]*copied_from=\"$source\""
}

# copy-answered: the deleted document holds an answered block ask and another document a copy of it.
# After the delete and an edit of the copy's document, which settles it, the ask is still
# answered, the copy still shows the answer, and no ask indexes the copy's block.
row_copy_answered() {
  tree
  local question="Which store keeps the decided records of $row?"
  upload "issue:$key" design.md "$(printf '# The design\n\n%s' "$(ask_block decided_q "$question")")"
  local design="$doc_id" design_slug="$doc_slug"
  ask_of "issue:$key" "$design" decided_q
  local source="$ask"
  answer "$source" Postgres
  wait_until "design.md's block shows the answer" 60 text_holds "issue:$key" "$design_slug" 'state="answered"'
  upload "issue:$key" notes.md "$(printf '# The notes\n\n%s' "$(ask_block decided_q "$question")")"
  local notes="$doc_id" notes_slug="$doc_slug"
  wait_until "notes.md's block is a copy of the answered ask" 60 text_holds "issue:$key" "$notes_slug" \
    "copied_from=\"$source\"[^}]*state=\"answered\"|state=\"answered\"[^}]*copied_from=\"$source\""
  checks
  delete_doc v1 agent "$design" design.md
  send POST "/api/v1/issues/$key/artifacts/$notes_slug/edits" "$(jq -cn --argjson w "$(writer)" \
    '{ops: [{op: "insert", after: "end", markdown: "A line that settles the copy."}], actor: $w}')"
  want_status 200 "$row" "an edit of notes.md, which settles the copy"
  pass "$row" "edited notes.md, which settles the copy"
  settled "$notes"
  ask_reads "$source" '["answered",null]' "design.md's answered ask stays answered"
  text_holds "issue:$key" "$notes_slug" "copied_from=\"$source\"[^}]*state=\"answered\"|state=\"answered\"[^}]*copied_from=\"$source\"" ||
    fail "$row" "the copy still shows the answer" "$(body)"
  pass "$row" "the copy still shows the answer"
  if indexed "issue:$key" "$notes" decided_q; then
    fail "$row" "no ask indexes the copy's block" "ask $ask does"
  fi
  pass "$row" "no ask indexes the copy's block"
}

# answer-refused: an answer to an ask of a deleted document is refused 410, a change of an answer
# and a first answer alike; each ask stays as it was, and the restore leaves the document at the
# version count it had before the delete.
row_answer_refused() {
  tree
  upload "issue:$key" design.md "$(printf '# The design of %s\n\n%s\n\n%s\n' "$row" \
    "$(ask_block kept_q "Which store keeps the kept records of $row?")" \
    "$(ask_block dropped_q "Which store keeps the dropped records of $row?")")"
  ask_of "issue:$key" "$doc_id" kept_q
  local kept="$ask"
  ask_of "issue:$key" "$doc_id" dropped_q
  local dropped="$ask"
  answer "$kept" Postgres
  settled "$doc_id"
  get "/api/v1/artifacts/$doc_id"
  want_status 200 "$row" "count design.md's versions"
  local versions
  versions="$(jq -r '.versions | length' "$work/body")"
  pass "$row" "design.md holds $versions version(s) before the delete"
  get "/api/v1/asks/$kept"
  want_status 200 "$row" "read the answered ask"
  local edited answered_at
  edited="$(jq -c '.ask.edited_at' "$work/body")"
  answered_at="$(jq -c '.ask.answer.at' "$work/body")"
  checks
  delete_doc v1 agent "$doc_id" design.md
  request person POST "/api/v1/asks/$kept/answer" "$(jq -cn --argjson e "$edited" --argjson a "$answered_at" \
    '{selected: ["Files"], text: "We keep files after all.", expected_edited_at: $e, expected_answer_at: $a}')"
  answers 410 ARTIFACT_DELETED "a change of the answered ask's answer is refused ARTIFACT_DELETED"
  get "/api/v1/asks/$dropped"
  local dropped_edited
  dropped_edited="$(jq -c '.ask.edited_at' "$work/body")"
  request person POST "/api/v1/asks/$dropped/answer" "$(jq -cn --argjson e "$dropped_edited" \
    '{selected: ["Files"], text: "We keep files.", expected_edited_at: $e}')"
  answers 410 ARTIFACT_DELETED "an answer to the withdrawn ask is refused ARTIFACT_DELETED"
  get "/api/v1/asks/$kept"
  expect "$row" "the answered ask keeps its answer" '["answered",["Postgres"]]' '[.ask.state, .ask.answer.selected]'
  withdrawn "$dropped" "the withdrawn ask"
  restore_doc v1 agent "$doc_id" design.md
  settled "$doc_id"
  get "/api/v1/artifacts/$doc_id"
  expect "$row" "after the restore design.md holds the $versions version(s) it held before the delete" \
    "$versions" '.versions | length'
}

# restore-open: on an open issue the restore opens exactly the asks the delete withdrew: the open
# block ask and the approval request; an ask resolved before the delete stays resolved.
row_restore_open() {
  tree
  upload "issue:$key" design.md "$(printf '# The design of %s\n\n%s\n\n%s\n' "$row" \
    "$(ask_block reopened_q "Which store keeps the reopened records of $row?")" \
    "$(ask_block settled_q "Which store keeps the settled records of $row?")")"
  ask_of "issue:$key" "$doc_id" reopened_q
  local reopened="$ask"
  ask_of "issue:$key" "$doc_id" settled_q
  local settled="$ask"
  send POST "/api/v1/asks/$settled/resolve" "$(jq -cn --argjson w "$(writer)" \
    '{kind: "resolved", reason: "Settled before the delete.", actor: $w}')"
  want_status 200 "$row" "resolve the settled ask"
  pass "$row" "resolved the settled ask ($settled)"
  approval_request "$doc_id"
  local approval="$ask"
  checks
  delete_doc v1 agent "$doc_id" design.md
  withdrawn "$reopened" "the open block ask"
  withdrawn "$approval" "the approval request"
  restore_doc v1 agent "$doc_id" design.md
  ask_reads "$reopened" '["open",null]' "the restore opens the block ask"
  ask_reads "$approval" '["open",null]' "the restore opens the approval request"
  ask_reads "$settled" '["resolved","resolved"]' "the ask resolved before the delete stays resolved"
}

# restore-closed: on a closed issue the restore leaves the asks the delete withdrew withdrawn, as
# the close leaves them, and the issue's reopen opens them.
row_restore_closed() {
  tree
  upload "issue:$key" design.md "$(printf '# The design of %s\n\n%s' "$row" \
    "$(ask_block waiting_q "Which store keeps the waiting records of $row?")")"
  ask_of "issue:$key" "$doc_id" waiting_q
  local waiting="$ask"
  checks
  delete_doc v1 agent "$doc_id" design.md
  withdrawn "$waiting" "the open block ask"
  set_status done "close $key"
  restore_doc v1 agent "$doc_id" design.md
  ask_reads "$waiting" '["resolved","withdrawn"]' "on the closed issue the restore leaves the ask withdrawn"
  set_status backlog "reopen $key"
  ask_reads "$waiting" '["open",null]' "the reopen opens the ask"
}

# close_then_delete: the fixture of the two close rows: design.md and notes.md, each with an open
# block ask, and the issue closed, which withdraws both. Sets design_ask and notes_ask.
close_then_delete() {
  tree
  upload "issue:$key" notes.md "$(printf '# The notes of %s\n\n%s' "$row" \
    "$(ask_block notes_q "Which store keeps the notes of $row?")")"
  ask_of "issue:$key" "$doc_id" notes_q
  notes_ask="$ask"
  upload "issue:$key" design.md "$(printf '# The design of %s\n\n%s' "$row" \
    "$(ask_block design_q "Which store keeps the design of $row?")")"
  ask_of "issue:$key" "$doc_id" design_q
  design_ask="$ask"
  set_status done "close $key"
  ask_reads "$design_ask" '["resolved","withdrawn"]' "the close withdraws design.md's ask"
  ask_reads "$notes_ask" '["resolved","withdrawn"]' "the close withdraws notes.md's ask"
  checks
  delete_doc v1 agent "$doc_id" "design.md of the closed $key"
  withdrawn "$design_ask" "design.md's ask, which the close withdrew"
  set_status backlog "reopen $key"
  ask_reads "$notes_ask" '["open",null]' "the reopen opens notes.md's ask"
  withdrawn "$design_ask" "after the reopen design.md's ask"
}

# close-delete-reopen: a close, then a delete, then a reopen opens the asks of the other documents
# and none of the deleted document's.
row_close_delete_reopen() { close_then_delete; }

# close-delete-reopen-restore: the same, then the restore on the reopened issue opens the deleted
# document's ask.
row_close_delete_reopen_restore() {
  close_then_delete
  restore_doc v1 agent "$doc_id" design.md
  ask_reads "$design_ask" '["open",null]' "the restore opens design.md's ask"
}

# repair_hook ASK WANT WHAT: the ask repair test hook runs the repair for the row's issue, and its
# answer {opened: [<ask id>…]} names ASK among the asks it opened (WANT true) or does not (false).
repair_hook() {
  send POST "/api/v1/issues/$key/_test/ask-repair"
  want_status 200 "$row" "POST /api/v1/issues/{key}/_test/ask-repair"
  expect "$row" "$3" "[\"array\",$2]" --arg a "$1" '[(.opened | type), ((.opened // []) | index($a) != null)]'
}

# withdraw_by_hand ASK: the ask left withdrawn as an earlier build's close leaves one, by one
# statement, since no route writes that.
withdraw_by_hand() {
  query "$row" "leave ask $1 withdrawn" "update asks set state = 'resolved', resolution = jsonb_build_object(
      'kind', 'withdrawn', 'reason', 'Withdrawn by the close of $key.',
      'actor', jsonb_build_object('kind', 'session', 'id', '$session'), 'at', to_jsonb(now()))
    where id = '$1' returning id"
  [[ "$answer" == "$1" ]] || fail "$row" "leave ask $1 withdrawn" "updated '$answer'"
  pass "$row" "left ask $1 withdrawn, as an earlier build's close leaves one"
}

# reopened_issue: the row's tree, an issue with a reopen event, and design.md with an open block ask;
# sets $ask.
reopened_issue() {
  tree
  set_status done "close $key"
  set_status backlog "reopen $key, which gives it a reopen event"
  upload "issue:$key" design.md "$(printf '# The design of %s\n\n%s' "$row" \
    "$(ask_block repaired_q "Which store keeps the repaired records of $row?")")"
  ask_of "issue:$key" "$doc_id" repaired_q
}

# repair: an ask of a deleted document, left withdrawn on a reopened issue as an earlier build's
# close would leave it, is not opened by the ask repair. That close writes the asks row alone; this
# build reads an ask from its node, which holds the delete's document_deleted until a catch-up
# reads the earlier build's own event, which no row here appends. So the read checks that the ask
# stays closed as its node holds it, and the row that the repair leaves it withdrawn.
row_repair() {
  reopened_issue
  local repaired="$ask"
  checks
  delete_doc v1 agent "$doc_id" design.md
  withdrawn "$repaired" "the deleted document's ask"
  withdraw_by_hand "$repaired"
  repair_hook "$repaired" false "the ask repair opens no ask of the deleted document"
  ask_reads "$repaired" '["resolved","document_deleted"]' "the deleted document's ask stays closed"
  query "$row" "read the row of ask $repaired" "select state || ' ' || (resolution->>'kind') from asks where id = '$repaired'"
  [[ "$answer" == "resolved withdrawn" ]] ||
    fail "$row" "the deleted document's asks row stays withdrawn" "it reads '$answer'"
  pass "$row" "the deleted document's asks row stays withdrawn: the repair wrote nothing to it"
}

# repair-control: the same withdrawn ask on a live document, which the ask repair opens.
row_repair_control() {
  reopened_issue
  local repaired="$ask"
  withdraw_by_hand "$repaired"
  checks
  repair_hook "$repaired" true "the ask repair opens the live document's withdrawn ask"
  ask_reads "$repaired" '["open",null]' "the live document's ask is open"
}

# project: a project document's block asks follow the same rows with no issue: the delete
# withdraws the open one and leaves the answered one answered, and the restore opens the one it
# withdrew.
row_project() {
  tree
  upload "project:$project" design.md "$(printf '# The design of %s\n\n%s\n\n%s\n' "$row" \
    "$(ask_block open_q "Which store keeps the open project records of $row?")" \
    "$(ask_block answered_q "Which store keeps the answered project records of $row?")")"
  ask_of "project:$project" "$doc_id" open_q
  local open="$ask"
  ask_of "project:$project" "$doc_id" answered_q
  local answered="$ask"
  answer "$answered" Files
  checks
  delete_doc v1 agent "$doc_id" "$project's design.md"
  withdrawn "$open" "the project document's open block ask"
  ask_reads "$answered" '["answered",null]' "the project document's answered ask stays answered"
  resolved_events "project:$project" "$doc_id" "$(jq -cn --arg a "$open" '[$a]')" \
    "the document's own events hold one ask.resolved, for the withdrawn ask"
  restore_doc v1 agent "$doc_id" "$project's design.md"
  ask_reads "$open" '["open",null]' "the restore opens the project document's ask"
  ask_reads "$answered" '["answered",null]' "the answered ask is still answered"
}

# --- the run ---------------------------------------------------------------------------------------

if [[ "$driven" == default ]]; then
  rows=(delete-v1 delete-v2 delete-cli-filename closed-issue project-written project-untouched
    read-only-token other-project include-deleted actor-broker-session actor-body actor-person
    primary plan-md lists issue-read keyword-search meaning-search route-table second-delete as-of
    removed-event reference-targets upload-under-name restore-v1 restore-v2 restore-cli-slug
    restore-cli-filename restore-cli-id restored-whole restored-event second-restore search-again)
else
  rows=(withdraw copy-open copy-held copy-answered answer-refused restore-open restore-closed
    close-delete-reopen close-delete-reopen-restore repair repair-control project)
fi
# DOCUMENT_DELETE_ROWS, where it is set, names the rows of the section to run, space-separated;
# they run in the section's order.
if [[ -n "${DOCUMENT_DELETE_ROWS:-}" ]]; then
  chosen=()
  for name in $DOCUMENT_DELETE_ROWS; do
    [[ " ${rows[*]} " == *" $name "* ]] || {
      printf 'DOCUMENT_DELETE_ROWS names %s, which is no row of the section %s\n' "$name" "$driven" >&2
      exit 2
    }
  done
  for name in "${rows[@]}"; do
    [[ " $DOCUMENT_DELETE_ROWS " != *" $name "* ]] || chosen+=("$name")
  done
  rows=("${chosen[@]}")
fi
printf 'document-delete.sh: section %s, %d rows, against %s with %s\n' "$driven" "${#rows[@]}" "$base" "$cli_entry"
for name in "${rows[@]}"; do
  run_row "$name"
done

ran="$(wc -l <"$work/ran")"
failed="$(wc -l <"$work/failed")"
if ((failed > 0)); then
  printf '\nThe assertions that failed, one a line:\n'
  sed 's/^/  /' "$work/failed"
fi
printf 'document-delete: %d assertions, %d failed\n' "$ran" "$failed"
((failed == 0)) || exit 1
