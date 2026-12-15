#!/usr/bin/env bash
# Drives the removal of a document and the refused restore end to end against a running server, as
# an agent and a person meet them: `DELETE /api/v1/artifacts/{id}` and `DELETE /api/v2/artifacts/{id}`,
# `POST /api/v1/artifacts/{id}/restores` and its /api/v2 row, `dispatch artifact-delete` and
# `dispatch artifact-restore`, and what the reads of a removed document answer. This Dispatch
# removes a document for good, and only an untouched one: a document of an open issue, made by its
# title and never written in, that nothing points at, removed by a person. It refuses every other
# delete with the code the release before the delete mark answered, and every restore. It has two
# sections, each the rows of one check:
#
#   (none)  c-delete: who may remove (a credential holding the person scope: alice's cookie, and a
#           session the broker proves acting for her; the shared bearer, the command run as a
#           session and a read-only token are refused), what is refused (a closed
#           issue's document 409 ISSUE_CLOSED; the primary document, a role document, a document
#           with text, one written in, one another document links to and one a person has read
#           409 ARTIFACT_NOT_UNTOUCHED; a project's document 400 ARTIFACT_PROJECT_DOCUMENT), what a
#           removal leaves (every read by id answers 404, the text read 404
#           ARTIFACT_TEXT_NOT_FOUND with its sentence, one artifact.removed, no mark, and the name
#           free for a new document), a document a database holds marked deleted (its delete
#           answers 204 and changes nothing, its reads 410 naming no restore), and the restores
#           (409 RESTORE_NOT_AVAILABLE through both routes and the command, for a live document and
#           a marked one, writing nothing; 404 for a removed one).
#   asks    c-asks: a document holding an open block ask and an untouched one an approval request
#           asks about are refused 409 ARTIFACT_NOT_UNTOUCHED, and each ask stays open.
#
# Inputs: DISPATCH_E2E_PORT (the port of the harness's Dispatch server, which with-harness.sh
# exports; the run speaks to http://127.0.0.1:<port> and to no other server), DATABASE_URL (that
# server's own database, which with-harness.sh exports too, on a loopback address: the run reads
# there what no route answers - whether a row of the document or of its mark is stored - and writes
# there a mark of a deleted document as a build that marked deletes left one, which no route of
# this Dispatch writes), and DOCUMENT_DELETE_CLI_ENTRY (the `dispatch` entry the rows run, by
# default this checkout's packages/envoy-client/bin/dispatch.ts; a base run names the base's). The
# bearer is e2e-token, the shared token the harness pins, which acts for nobody and proves no
# session. DISPATCH_URL, DISPATCH_TOKEN and DISPATCH_TOKEN_FILE are not read: a shell that runs
# this beside its own Dispatch credential, an agent's pod among them, would otherwise send every
# write of the run to that Dispatch under that credential. The server must serve the dev sign-in
# (the person alice removes, reads, reviews and mints a read-only token with her cookie) and the
# harness's fake broker (a session the broker proves, through broker-session.ts).
# DOCUMENT_DELETE_ROWS, optional, names the rows of the section to run, space-separated, by the
# names the `rows` lists at the end of this file give them; unset, every row runs.
#
# Each row runs in a subshell with a fixture of its own: a project of its own and an issue of it
# that holds the row's documents. The writer is the session ses-other: the shared bearer names it
# in each body, and `dispatch` runs as it. A step of a fixture prints `SETUP: <row> <what>`, an
# assertion `PASS: <row> <what>`, and a failed one `FAIL: <row> <what>: <what was wanted and what
# came>` on stderr. A failed fixture step counts as a failed assertion of its row and ends the
# row, and so does a failed assertion that the row's later ones stand on, such as the removal. The
# next row runs either way. The last lines name every failed assertion again and count them,
# `document-delete: <n> assertions, <m> failed`; the run exits 1 when any failed and 2 when it
# could not start.
#
# Every check is `cmd || fail …`, and the script sets no -e: a row's failure is its subshell's
# exit, which the row runner reads.

# shellcheck disable=SC2016 # the single-quoted jq filters name jq variables, not shell ones
set -uo pipefail
set +x

usage() {
  cat >&2 <<'USAGE'
Usage, from packages/dispatch:
  DATABASE_URL=<a database of this run> \
    bash e2e/acceptance/with-harness.sh bash e2e/acceptance/document-delete.sh
  DATABASE_URL=<a database of this run> \
    bash e2e/acceptance/with-harness.sh bash e2e/acceptance/document-delete.sh asks
       (no argument runs the rows of c-delete, `asks` the rows of c-asks;
       DOCUMENT_DELETE_CLI_ENTRY names another `dispatch` entry, such as a base build's, and
       DOCUMENT_DELETE_ROWS the rows to run, space-separated)
USAGE
}

# shellcheck source-path=SCRIPTDIR source=lib.sh
. "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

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
require_commands bun curl jq psql sleep
# The harness's shared bearer. It is never read from the environment, and no child process
# inherits it from here: curl reads it from a header file, and the CLI gets it in an environment
# lib.sh's cli builds.
token=e2e-token

readonly base="http://127.0.0.1:$DISPATCH_E2E_PORT"
# The dashboard's origin, the scheme and host of the server: a write the person's cookie
# authenticates must name it (enforceCookieOrigin).
base_host="${base#*://}"
readonly origin="${base%%://*}://${base_host%%/*}"
readonly database_url="$DATABASE_URL"
script_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
readonly script_dir
cli_entry="${DOCUMENT_DELETE_CLI_ENTRY:-$script_dir/../../../envoy-client/bin/dispatch.ts}"
[[ "$cli_entry" == /* ]] || cli_entry="$PWD/$cli_entry"
[[ -f "$cli_entry" ]] || {
  printf 'DOCUMENT_DELETE_CLI_ENTRY names %s, which is no file\n' "$cli_entry" >&2
  exit 2
}
readonly cli_entry
# The helper that mints a token of the harness's fake broker and signs each of its requests.
readonly broker_session="$script_dir/broker-session.ts"
# The writer, a session; the person, who alone removes a document.
readonly session=ses-other person=alice
# What makes this run's project keys its own: a project key is a capital and one to nine capitals
# or digits, so each row's is D, these four hexadecimal digits and the row's number.
stamp="$(printf '%04X' "$(($(date +%s) % 65536))")"
readonly stamp

# The sentence the by-id text read answers a removed document with: it tells a tab of the release
# before the delete mark, whose page deletes its saved edits on 404 ARTIFACT_NOT_FOUND alone, that
# they are kept.
readonly removed_text="This document was removed. Edits saved in this browser are kept: reload, then open the Inbox to copy or discard them."
# The end of every sentence that refuses a restore or reads a marked document.
readonly no_restore="this Dispatch does not restore documents yet"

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
# failed assertion of its row. It ends the subshell it runs in: the row.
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

# run_row NAME: runs the function row_NAME, dashes read as underscores, in a subshell of its own,
# with a scratch directory of its own, $rowdir. A subshell that ends non-zero has counted a failed
# assertion first, since `fail` is how a step ends one; one that ends with none counted, as bash
# ends it on an unset variable or a command it cannot run, would end with no line and no count, so
# it is counted here as a failed assertion of the row.
run_row() {
  local before code
  number=$((number + 1))
  printf -- '--- %s\n' "$1"
  before="$(wc -l <"$work/failed")"
  (in_row "$1")
  code=$?
  if ((code != 0)) && (($(wc -l <"$work/failed") == before)); then
    (
      phase=check
      fail "$1" "the row" "it ended with exit $code and no verdict, a fault of this driver: its error is on stderr above"
    )
  fi
  return 0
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
# $rowdir/NAME.token and whose every request broker-session.ts signs a proof of its own for, since
# a DPoP proof is spent by the request it is presented with.
request() {
  local -a auth data=()
  case "$1" in
    person) auth=(-b "$work/jar" -H "Origin: $origin") ;;
    bearer:*) auth=(-H "@${1#bearer:}") ;;
    broker:*)
      status="$("$bun_bin" "$broker_session" send "$rowdir/${1#broker:}.key" "$rowdir/${1#broker:}.token" \
        "$2" "$base$3" "$work/body" ${4+"$4"} 2>"$work/curl")" ||
        status="broker-session.ts failed: $(<"$work/curl")"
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

# writer: the actor a body names, the writer's session.
writer() { jq -cn --arg s "$session" '{kind: "session", id: $s}'; }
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

# wait_until WHAT SECONDS COMMAND [ARGUMENT…]: runs COMMAND every half second until it succeeds,
# and fails once SECONDS have passed. The reference index and an ask's index write after the
# request that caused them has answered.
wait_until() {
  local what="$1" seconds="$2" deadline=$((SECONDS + $2))
  shift 2
  until "$@"; do
    ((SECONDS < deadline)) || fail "$row" "$what" "not so after $seconds s: HTTP $status: $(body)"
    sleep 0.5
  done
  pass "$row" "$what"
}

# --- the fixture -----------------------------------------------------------------------------------

# make_project KEY: creates the project KEY, whose unowned work lands on alice.
make_project() {
  send POST "/api/v1/projects" "$(jq -cn --arg k "$1" --arg a "$person" --argjson w "$(writer)" \
    '{key: $k, name: ("Document delete " + $k), default_assignee: $a, actor: $w}')"
  want_status 201 "$row" "create the project $1"
  pass "$row" "created the project $1"
}

# tree: the row's own project and an issue of it that holds the row's documents. Sets project and
# key (the issue).
tree() {
  project="D${stamp}$(printf '%02d' "$number")"
  make_project "$project"
  send POST "/api/v1/issues" "$(jq -cn --arg t "Document delete: $row" --arg p "$project" \
    --argjson w "$(writer)" '{project: $p, title: $t, spec: ("The spec of " + $t + ".\n"), force: true, actor: $w}')"
  want_status 201 "$row" "create the issue of $row"
  key="$(jq -er '.key' "$work/body")" || fail "$row" "create the issue of $row" "no key: $(body)"
  pass "$row" "created $key in $project"
}

# set_status STATUS WHAT: alice moves the row's issue to STATUS.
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

# upload OWNER NAME [TEXT]: uploads TEXT as the document NAME of OWNER, or makes an untouched
# document under NAME, one made by its title alone, where no TEXT is given; sets doc_id, doc_slug
# and doc_ref.
upload() {
  local text ref_key
  if [[ $# -ge 3 ]]; then
    text="$(jq -cn --arg n "$2" --arg c "$3" --argjson w "$(writer)" '{name: $n, content: $c, actor: $w}')"
  else
    text="$(jq -cn --arg n "$2" --argjson w "$(writer)" '{name: $n, actor: $w}')"
  fi
  send POST "$(owner_path "$1")/artifacts" "$text"
  want_status 201 "$row" "upload $2 to ${1#*:}"
  doc_id="$(jq -er '.artifact.id' "$work/body")" || fail "$row" "upload $2" "no id: $(body)"
  doc_slug="$(jq -er '.artifact.slug' "$work/body")" || fail "$row" "upload $2" "no slug: $(body)"
  ref_key="$(jq -er '.artifact.ref_key' "$work/body")" || fail "$row" "upload $2" "no ref_key: $(body)"
  doc_ref="dispatch://${ref_key%%/*}/artifact/${ref_key#*/}"
  pass "$row" "uploaded $2 to ${1#*:} ($doc_ref, version $(jq -r '.version.number // "none"' "$work/body"))"
}

# ask_block ASK QUESTION: one block ask whose block id is ASK, asking QUESTION.
ask_block() {
  printf ':::ask{#%s urgency="med" multiple="false"}\n%s\n\n- Postgres: The store Dispatch runs on.\n- Files: A directory beside it.\n:::\n' \
    "$1" "$2"
}

# indexed DOCUMENT BLOCK: whether an ask of the row's issue indexes BLOCK of DOCUMENT; sets $ask.
indexed() {
  get "/api/v1/issues/$key/asks"
  [[ "$status" == 200 ]] || return 1
  ask="$(jq -r --arg d "$1" --arg b "$2" \
    'first(.[] | select(.block_id == $b and .block_artifact.id == $d) | .id) // ""' "$work/body")"
  [[ -n "$ask" ]]
}

# ask_reads ASK WANT WHAT: GET /api/v1/asks/ASK reads [state, resolution kind] as WANT.
ask_reads() {
  get "/api/v1/asks/$1"
  want_status 200 "$row" "$3"
  expect "$row" "$3" "$2" '[.ask.state, .ask.resolution.kind]'
}

# linked: whether GET /api/v1/references?to=$target_ref lists the mention from $link_ref.
linked() {
  get "/api/v1/references?to=$(q "$target_ref")"
  [[ "$status" == 200 ]] || return 1
  jq -e --arg l "$link_ref" 'any(.edges[]?; .kind == "mentions" and .node.document == $l)' \
    "$work/body" >/dev/null
}

# mint_session NAME SESSION: a token of the fake broker naming SESSION, acting for alice, bound to a
# key of its own, at $rowdir/NAME.key and $rowdir/NAME.token.
mint_session() {
  "$bun_bin" "$broker_session" mint "$rowdir/$1.key" "$2" "$person" "$project" \
    >"$rowdir/$1.token" 2>"$work/curl" || fail "$row" "mint a token of the fake broker for $2" "$(<"$work/curl")"
  pass "$row" "minted a token of the fake broker naming $2"
}

# mark ID: the mark of a delete on the document ID, as a build that marked deletes left it: deleted
# by bob, at the database's clock, the document's first delete. No route of this Dispatch writes it.
mark() {
  query "$row" "mark $1 deleted" "insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count)
    values ('$1', now(), '{\"kind\": \"user\", \"id\": \"bob\"}'::jsonb, 1) returning artifact_id"
  [[ "$answer" == "$1" ]] || fail "$row" "mark $1 deleted" "inserted '$answer'"
  pass "$row" "marked $1 deleted, as a build that marked deletes left it"
}

# --- what a delete and a restore answer and leave -----------------------------------------------

# remove VERSION ID WHAT: alice's DELETE /api/VERSION/artifacts/ID answers 204 and no body.
remove() {
  request person DELETE "/api/$1/artifacts/$2"
  want_status 204 "$row" "DELETE /api/$1/artifacts/{id} removes $3"
  [[ ! -s "$work/body" ]] || fail "$row" "DELETE /api/$1/artifacts/{id} removes $3" "a 204 with a body: $(body)"
  pass "$row" "DELETE /api/$1/artifacts/{id} removes $3: 204, no body"
}

# refused AS VERSION ID STATUS CODE WHAT: DELETE /api/VERSION/artifacts/ID as AS answers STATUS
# CODE. The shared bearer names the writer in its body.
refused() {
  if [[ "$1" == agent ]]; then
    request agent DELETE "/api/$2/artifacts/$3" "$(actor_body)"
  else
    request "$1" DELETE "/api/$2/artifacts/$3"
  fi
  answers "$4" "$5" "DELETE /api/$2/artifacts/{id} $6 is refused $4${5:+ $5}"
}

# stored ID: how many rows of the document ID the database holds: its own and its versions.
stored() {
  query "$row" "read the rows of $1" "select (select count(*) from artifacts where id = '$1')
    + (select count(*) from artifact_versions where artifact_id = '$1')"
}

# marks ID: the mark the database holds of the document ID, as `deleted_at|kind:id|count`, or
# nothing.
marks() {
  query "$row" "read the mark of $1" "select coalesce(to_json(deleted_at)::text, 'null') || '|'
      || coalesce(deleted_by->>'kind', '') || ':' || coalesce(deleted_by->>'id', '') || '|' || delete_count
    from artifact_deletions where artifact_id = '$1'"
}

# stays ID WHAT: the document ID stands as it stood: GET /api/v1/artifacts/ID reads it live, the
# database holds its row and its versions (`stored` reads $want_stored, the count before), and no
# mark.
stays() {
  get "/api/v1/artifacts/$1"
  want_status 200 "$row" "GET /api/v1/artifacts/{id} reads $2"
  expect "$row" "GET /api/v1/artifacts/{id} reads $2, live" "$(jq -cn --arg i "$1" '[$i, null]')" \
    '[.id, .deleted_at]'
  stored "$1"
  [[ "$answer" == "$want_stored" ]] ||
    fail "$row" "the database holds $2 as it did" "$answer rows of it and its versions, want $want_stored"
  pass "$row" "the database holds $2 as it did: $answer rows of it and its versions"
  marks "$1"
  [[ -z "$answer" ]] || fail "$row" "$2 holds no mark of a delete" "it holds $answer"
  pass "$row" "$2 holds no mark of a delete"
}

# before ID: keeps how many rows of the document ID the database holds, for `stays`.
before() {
  stored "$1"
  want_stored="$answer"
}

# events_of TYPE ID: the actors of the TYPE events of the document ID in the issue's history, as a
# JSON list of [kind, id], into $answer.
events_of() {
  get "/api/v1/issues/$key/events?order=desc&limit=200"
  want_status 200 "$row" "read the history of $key"
  answer="$(jq -c --arg t "$1" --arg d "$2" \
    '[.[] | select(.type == $t and .payload.artifact.id == $d) | [.actor.kind, .actor.id]]' "$work/body")"
}

# removed_whole OWNER ID SLUG WHAT: what a removal leaves of the document ID (slug SLUG) of OWNER:
# GET /api/v1 and /api/v2/artifacts/ID answer 404 ARTIFACT_NOT_FOUND; the by-id text read 404
# ARTIFACT_TEXT_NOT_FOUND with its sentence, and the owner/slug text read 404 ARTIFACT_NOT_FOUND,
# the code a page of the release before reads there as no base; the owner's list leaves it out; the
# database holds no row of it, no version and no mark; and the issue's history holds one
# artifact.removed of it, naming alice.
removed_whole() {
  get "/api/v1/artifacts/$2"
  answers 404 ARTIFACT_NOT_FOUND "GET /api/v1/artifacts/{id} of the removed $4"
  get "/api/v2/artifacts/$2"
  answers 404 ARTIFACT_NOT_FOUND "GET /api/v2/artifacts/{id} of the removed $4"
  get "/api/v1/artifacts/$2/text"
  want_status 404 "$row" "GET /api/v1/artifacts/{id}/text of the removed $4 answers 404"
  expect "$row" "GET /api/v1/artifacts/{id}/text of the removed $4 answers 404 ARTIFACT_TEXT_NOT_FOUND with its sentence" \
    "$(jq -cn --arg t "$removed_text" '["ARTIFACT_TEXT_NOT_FOUND", $t]')" '[.code, .error]'
  get "$(owner_path "$1")/artifacts/$3/text"
  answers 404 ARTIFACT_NOT_FOUND "GET the owner's /artifacts/{slug}/text of the removed $4"
  get "$(owner_path "$1")/artifacts"
  want_status 200 "$row" "read the documents of ${1#*:}"
  expect "$row" "the documents of ${1#*:} leave the removed $4 out" false --arg d "$2" 'any(.[]; .id == $d)'
  stored "$2"
  [[ "$answer" == 0 ]] || fail "$row" "the database holds no row of the removed $4" "it holds $answer"
  pass "$row" "the database holds no row and no version of the removed $4"
  marks "$2"
  [[ -z "$answer" ]] || fail "$row" "the removal writes no mark" "the mark reads $answer"
  pass "$row" "the removal writes no mark"
  events_of artifact.removed "$2"
  [[ "$answer" == "[[\"user\",\"$person\"]]" ]] ||
    fail "$row" "one artifact.removed of the removed $4 names $person" "the history holds $answer"
  pass "$row" "one artifact.removed of the removed $4 names $person"
}

# restore_refused AS VERSION ID WHAT: POST /api/VERSION/artifacts/ID/restores as AS answers 409
# RESTORE_NOT_AVAILABLE, saying this Dispatch does not restore documents yet. The shared bearer
# names the writer in its body.
restore_refused() {
  if [[ "$1" == agent ]]; then
    request agent POST "/api/$2/artifacts/$3/restores" "$(actor_body)"
  else
    request "$1" POST "/api/$2/artifacts/$3/restores"
  fi
  want_status 409 "$row" "POST /api/$2/artifacts/{id}/restores of $4 as $1 is refused 409"
  expect "$row" "POST /api/$2/artifacts/{id}/restores of $4 as $1 is refused RESTORE_NOT_AVAILABLE, saying why" \
    '["RESTORE_NOT_AVAILABLE",true]' --arg n "$no_restore" '[.code, (.error | endswith($n))]'
}

# no_restored ID WHAT: the issue's history holds no artifact.restored of the document ID.
no_restored() {
  events_of artifact.restored "$1"
  [[ "$answer" == "[]" ]] || fail "$row" "no artifact.restored of $2" "the history holds $answer"
  pass "$row" "the history holds no artifact.restored of $2"
}

# --- the rows of c-delete --------------------------------------------------------------------------

# delete-v1: alice removes an untouched document of an open issue with DELETE /api/v1, for good.
row_delete_v1() {
  tree
  upload "issue:$key" "Spare notes"
  checks
  remove v1 "$doc_id" "Spare notes"
  removed_whole "issue:$key" "$doc_id" "$doc_slug" "Spare notes"
}

# delete-v2: the same removal through DELETE /api/v2.
row_delete_v2() {
  tree
  upload "issue:$key" "Spare notes"
  checks
  remove v2 "$doc_id" "Spare notes"
  removed_whole "issue:$key" "$doc_id" "$doc_slug" "Spare notes"
}

# delete-again: a second delete of a removed document finds no document at either version, and
# appends no second artifact.removed.
row_delete_again() {
  tree
  upload "issue:$key" "Spare notes"
  checks
  remove v1 "$doc_id" "Spare notes"
  request person DELETE "/api/v1/artifacts/$doc_id"
  answers 404 ARTIFACT_NOT_FOUND "a second DELETE /api/v1/artifacts/{id} of the removed document"
  request person DELETE "/api/v2/artifacts/$doc_id"
  answers 404 ARTIFACT_NOT_FOUND "a second DELETE /api/v2/artifacts/{id} of the removed document"
  events_of artifact.removed "$doc_id"
  [[ "$answer" == "[[\"user\",\"$person\"]]" ]] ||
    fail "$row" "the history still holds one artifact.removed" "it holds $answer"
  pass "$row" "the history still holds one artifact.removed"
}

# name-free: once a document is removed, its name is free: a new document of the issue takes it,
# with a new id and the same slug, and reads live.
row_name_free() {
  tree
  upload "issue:$key" "Spare notes"
  local removed="$doc_id" slug="$doc_slug"
  checks
  remove v1 "$removed" "Spare notes"
  upload "issue:$key" "Spare notes" "$(printf '# Spare notes\n\nWritten after the removal.\n')"
  [[ "$doc_id" != "$removed" && "$doc_slug" == "$slug" ]] ||
    fail "$row" "the new document under the name is a new one at the same slug" "id $doc_id, slug $doc_slug"
  pass "$row" "the new document under the name is a new one at the same slug, $slug"
  get "/api/v1/artifacts/$doc_id"
  answers 200 "" "GET /api/v1/artifacts/{id} reads the new document"
}

# session-refused: only a credential that holds the person scope removes a document. The shared
# bearer naming the writer, `dispatch artifact-delete` run as the writer and a read-only token
# alice mints are each refused, the shared bearer 403 OAUTH_SCOPE_REQUIRED at both versions and for
# an id Dispatch does not hold too, and the document stays as it was.
row_session_refused() {
  tree
  upload "issue:$key" "Spare notes"
  request person POST "/api/v1/me/agent-tokens" "$(jq -cn --arg n "document-delete $row $stamp" '{name: $n, scopes: ["read"]}')"
  want_status 201 "$row" "$person mints a read-only token"
  jq -er '.token' "$work/body" >"$rowdir/read-only" || fail "$row" "$person mints a read-only token" "$(body)"
  printf 'Authorization: Bearer %s\n' "$(<"$rowdir/read-only")" >"$rowdir/read-only.auth"
  pass "$row" "$person minted a read-only token"
  before "$doc_id"
  checks
  local version
  for version in v1 v2; do
    refused agent "$version" "$doc_id" 403 OAUTH_SCOPE_REQUIRED "with the shared bearer"
    refused agent "$version" 00000000-0000-4000-8000-000000000000 403 OAUTH_SCOPE_REQUIRED \
      "of an id Dispatch does not hold, with the shared bearer"
    refused "bearer:$rowdir/read-only.auth" "$version" "$doc_id" 403 "" "with a read-only token"
  done
  refused_cli "dispatch artifact-delete as $session exits non-zero naming OAUTH_SCOPE_REQUIRED" \
    OAUTH_SCOPE_REQUIRED artifact-delete --issue "$key" --artifact "$doc_slug"
  stays "$doc_id" "Spare notes after the refused deletes"
}

# delete-broker-session: a session the broker proves, acting for alice with her person scope, removes
# an untouched document as alice removes it, and the removal names alice.
row_delete_broker_session() {
  tree
  upload "issue:$key" "Spare notes"
  mint_session proved ses-proved
  checks
  request broker:proved DELETE "/api/v1/artifacts/$doc_id"
  answers 204 "" "DELETE /api/v1/artifacts/{id} as a session the broker proves for $person removes Spare notes"
  removed_whole "issue:$key" "$doc_id" "$doc_slug" "Spare notes"
}

# closed-issue: an untouched document of a closed issue is refused 409 ISSUE_CLOSED, and stays.
row_closed_issue() {
  tree
  upload "issue:$key" "Spare notes"
  set_status "done" "close $key"
  before "$doc_id"
  checks
  refused person v1 "$doc_id" 409 ISSUE_CLOSED "of the closed $key's untouched document"
  refused person v2 "$doc_id" 409 ISSUE_CLOSED "of the closed $key's untouched document"
  stays "$doc_id" "the closed $key's untouched document"
}

# written: a document made with text, and one made by its title and written in since, are each
# refused 409 ARTIFACT_NOT_UNTOUCHED, and stay.
row_written() {
  tree
  upload "issue:$key" design.md "$(printf '# The design of %s\n\nWritten as it was made.\n' "$row")"
  local made="$doc_id"
  upload "issue:$key" "Later notes"
  upload "issue:$key" "Later notes" "$(printf '# Later notes\n\nWritten after it was made.\n')"
  local later="$doc_id"
  before "$made"
  local made_stored="$want_stored"
  before "$later"
  local later_stored="$want_stored"
  checks
  refused person v1 "$made" 409 ARTIFACT_NOT_UNTOUCHED "of a document made with text"
  refused person v2 "$later" 409 ARTIFACT_NOT_UNTOUCHED "of a document written in after it was made"
  want_stored="$made_stored"
  stays "$made" "the document made with text"
  want_stored="$later_stored"
  stays "$later" "the document written in after it was made"
}

# project: a project's document, untouched or written, is refused 400 ARTIFACT_PROJECT_DOCUMENT at
# both versions, and stays.
row_project() {
  tree
  upload "project:$project" "Untouched notes"
  local untouched="$doc_id"
  upload "project:$project" notes.md "$(printf '# Notes of %s\n\nWritten.\n' "$project")"
  local written="$doc_id"
  before "$untouched"
  local untouched_stored="$want_stored"
  before "$written"
  local written_stored="$want_stored"
  checks
  refused person v1 "$untouched" 400 ARTIFACT_PROJECT_DOCUMENT "of $project's untouched document"
  refused person v2 "$written" 400 ARTIFACT_PROJECT_DOCUMENT "of $project's written document"
  want_stored="$untouched_stored"
  stays "$untouched" "$project's untouched document"
  want_stored="$written_stored"
  stays "$written" "$project's written document"
}

# primary: the issue's primary document is refused 409 ARTIFACT_NOT_UNTOUCHED, and stays.
row_primary() {
  tree
  get "/api/v1/issues/$key/artifacts"
  want_status 200 "$row" "read $key's documents"
  doc_id="$(jq -er 'first(.[] | select(.primary) | .id)' "$work/body")" ||
    fail "$row" "read $key's primary document" "none: $(body)"
  before "$doc_id"
  checks
  refused person v1 "$doc_id" 409 ARTIFACT_NOT_UNTOUCHED "of $key's primary document"
  stays "$doc_id" "$key's primary document"
}

# plan-md: a document that plays a role, the issue's plan.md, is refused 409
# ARTIFACT_NOT_UNTOUCHED, and stays.
row_plan_md() {
  tree
  upload "issue:$key" plan.md "$(printf '# The plan of %s\n\nBuild it.\n' "$row")"
  before "$doc_id"
  checks
  refused person v1 "$doc_id" 409 ARTIFACT_NOT_UNTOUCHED "of $key's plan.md"
  stays "$doc_id" "$key's plan.md"
}

# linked: an untouched document another document links to is refused 409 ARTIFACT_NOT_UNTOUCHED,
# saying something links to it, and stays.
row_linked() {
  tree
  upload "issue:$key" "Spare notes"
  local spare="$doc_id"
  target_ref="$doc_ref"
  upload "issue:$key" "Reading list" "$(printf '# Reading list\n\nRead %s first.\n' "$target_ref")"
  link_ref="$doc_ref"
  wait_until "the reference index holds the link from the reading list to Spare notes" 60 linked
  before "$spare"
  checks
  refused person v1 "$spare" 409 ARTIFACT_NOT_UNTOUCHED "of an untouched document another links to"
  expect "$row" "the refusal says something links to it" true \
    '.error | contains("something in Dispatch links to it")'
  stays "$spare" "the untouched document another links to"
}

# read-mark: an untouched document a person has read is refused 409 ARTIFACT_NOT_UNTOUCHED, saying
# so, and stays.
row_read_mark() {
  tree
  upload "issue:$key" "Spare notes"
  request person PUT "/api/v1/me/documents/$doc_id/read" '{"version": 1}'
  want_status 200 "$row" "$person reads Spare notes"
  pass "$row" "$person read Spare notes"
  before "$doc_id"
  checks
  refused person v1 "$doc_id" 409 ARTIFACT_NOT_UNTOUCHED "of an untouched document a person has read"
  expect "$row" "the refusal says a person has read it" true '.error | contains("a person has read it")'
  stays "$doc_id" "the untouched document a person has read"
}

# marked: a document a database holds marked deleted, as a build that marked deletes left it,
# answers alice's delete 204 at both versions and keeps its mark as it stood, its row and its
# versions, and gains no artifact.removed; its reads answer 410 ARTIFACT_DELETED naming who and
# when, and no restore.
row_marked() {
  tree
  upload "issue:$key" design.md "$(printf '# The design of %s\n\nWritten.\n' "$row")"
  mark "$doc_id"
  before "$doc_id"
  marks "$doc_id"
  local mark="$answer"
  checks
  local version
  for version in v1 v2; do
    request person DELETE "/api/$version/artifacts/$doc_id"
    answers 204 "" "DELETE /api/$version/artifacts/{id} of the marked document answers 204"
  done
  marks "$doc_id"
  [[ "$answer" == "$mark" ]] || fail "$row" "the mark stands as it stood" "it reads $answer, was $mark"
  pass "$row" "the mark stands as it stood: $mark"
  stored "$doc_id"
  [[ "$answer" == "$want_stored" ]] ||
    fail "$row" "the database holds the marked document's row and versions" "$answer, want $want_stored"
  pass "$row" "the database holds the marked document's row and versions"
  events_of artifact.removed "$doc_id"
  [[ "$answer" == "[]" ]] || fail "$row" "no artifact.removed of the marked document" "the history holds $answer"
  pass "$row" "the history holds no artifact.removed of the marked document"
  local path
  for path in "/api/v1/artifacts/$doc_id" "/api/v2/artifacts/$doc_id" "/api/v1/artifacts/$doc_id/text"; do
    get "$path"
    want_status 410 "$row" "GET $path of the marked document answers 410"
    expect "$row" "GET $path answers ARTIFACT_DELETED naming bob, saying no restore and naming no command" \
      '["ARTIFACT_DELETED","user","bob",true,false]' --arg n "$no_restore" \
      '[.code, .deleted_by.kind, .deleted_by.id, (.error | endswith($n)), (.error | contains("artifact-restore"))]'
  done
}

# restore-live: a restore of a live document is refused 409 RESTORE_NOT_AVAILABLE through both
# routes, as alice and as the shared bearer, and through `dispatch artifact-restore`; the document
# stays as it was, and the history holds no artifact.restored.
row_restore_live() {
  tree
  upload "issue:$key" design.md "$(printf '# The design of %s\n\nWritten.\n' "$row")"
  before "$doc_id"
  checks
  local version as
  for version in v1 v2; do
    for as in person agent; do
      restore_refused "$as" "$version" "$doc_id" "a live document"
    done
  done
  refused_cli "dispatch artifact-restore of a live document exits non-zero naming RESTORE_NOT_AVAILABLE" \
    RESTORE_NOT_AVAILABLE artifact-restore --issue "$key" --artifact "$doc_slug"
  stays "$doc_id" "the live document after the refused restores"
  no_restored "$doc_id" "the live document"
}

# restore-marked: a restore of a document a database holds marked deleted is refused 409
# RESTORE_NOT_AVAILABLE through both routes and the command; its mark stands as it stood, and the
# history holds no artifact.restored.
row_restore_marked() {
  tree
  upload "issue:$key" design.md "$(printf '# The design of %s\n\nWritten.\n' "$row")"
  mark "$doc_id"
  marks "$doc_id"
  local mark="$answer"
  checks
  local version
  for version in v1 v2; do
    restore_refused person "$version" "$doc_id" "a marked document"
  done
  refused_cli "dispatch artifact-restore of a marked document exits non-zero naming RESTORE_NOT_AVAILABLE" \
    RESTORE_NOT_AVAILABLE artifact-restore --issue "$key" --artifact "$doc_slug"
  marks "$doc_id"
  [[ "$answer" == "$mark" ]] || fail "$row" "the mark stands as it stood" "it reads $answer, was $mark"
  pass "$row" "the mark stands as it stood: $mark"
  no_restored "$doc_id" "the marked document"
}

# restore-removed: a restore of a removed document finds no document at either version.
row_restore_removed() {
  tree
  upload "issue:$key" "Spare notes"
  checks
  remove v1 "$doc_id" "Spare notes"
  local version
  for version in v1 v2; do
    request person POST "/api/$version/artifacts/$doc_id/restores"
    answers 404 ARTIFACT_NOT_FOUND "POST /api/$version/artifacts/{id}/restores of the removed document"
  done
}

# --- the rows of c-asks ----------------------------------------------------------------------------

# ask-block: a document holding an open block ask is refused 409 ARTIFACT_NOT_UNTOUCHED, and its
# ask stays open.
row_ask_block() {
  tree
  upload "issue:$key" design.md "$(printf '# The design of %s\n\n%s' "$row" \
    "$(ask_block open_q "Which store keeps the records of $row?")")"
  wait_until "block open_q of design.md becomes an ask" 60 indexed "$doc_id" open_q
  local open="$ask"
  before "$doc_id"
  checks
  refused person v1 "$doc_id" 409 ARTIFACT_NOT_UNTOUCHED "of a document holding an open block ask"
  ask_reads "$open" '["open",null]' "the document's ask stays open"
  stays "$doc_id" "the document holding an open block ask"
}

# approval: an untouched document an approval request asks about is refused 409
# ARTIFACT_NOT_UNTOUCHED, and the request stays open.
row_approval() {
  tree
  upload "issue:$key" "Spare notes"
  send POST "/api/v1/artifacts/$doc_id/approval-requests" "$(jq -cn --argjson w "$(writer)" \
    '{actor: $w, summary: "Approve the notes."}')"
  want_status 201 "$row" "open an approval request of Spare notes"
  local request_ask
  request_ask="$(jq -er '.ask.id' "$work/body")" || fail "$row" "open an approval request" "no ask: $(body)"
  pass "$row" "opened approval request $request_ask of Spare notes"
  before "$doc_id"
  checks
  refused person v1 "$doc_id" 409 ARTIFACT_NOT_UNTOUCHED "of an untouched document an approval request asks about"
  ask_reads "$request_ask" '["open",null]' "the approval request stays open"
  stays "$doc_id" "the untouched document an approval request asks about"
}

# --- the run ---------------------------------------------------------------------------------------

if [[ "$driven" == default ]]; then
  rows=(delete-v1 delete-v2 delete-again name-free session-refused delete-broker-session closed-issue
    written project primary plan-md linked read-mark marked restore-live restore-marked
    restore-removed)
else
  rows=(ask-block approval)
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
