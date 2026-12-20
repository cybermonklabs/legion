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
#           answers 204 and changes nothing; every route of the route table answers it 410 naming
#           who marked it and no restore, its Live reads answer as before the mark, the issue's
#           read, the keyword search, the search at a past time and a read at a past time after
#           the mark leave it out, its reference reads and reference targets mark it, and once the
#           mark is cleared, as a restore of an older build leaves it, both searches find it again), and
#           the restores (409 RESTORE_NOT_AVAILABLE through both routes and the command, for a live
#           document and a marked one, writing nothing; 404 for a removed one).
#   asks    c-asks: a document holding an open block ask and an untouched one an approval request
#           asks about are refused 409 ARTIFACT_NOT_UNTOUCHED, and each ask stays open.
#
# Inputs: DISPATCH_E2E_PORT (the port of the harness's Dispatch server, which with-harness.sh
# exports; the run speaks to http://127.0.0.1:<port> and to no other server), DATABASE_URL (that
# server's own database, which with-harness.sh exports too, on a loopback address: the run reads
# there what no route answers - whether a row of the document or of its mark is stored - and writes
# there the mark of a deleted document, and the clear of one, each with the event beside it, as a
# build that marked deletes left them, which no route of this Dispatch writes), and
# DOCUMENT_DELETE_CLI_ENTRY (the `dispatch` entry the rows run, by
# default this checkout's packages/envoy-client/bin/dispatch.ts; a base run names the base's). The
# bearer is e2e-token, the shared token the harness pins, which acts for nobody and proves no
# session. DISPATCH_URL, DISPATCH_TOKEN and DISPATCH_TOKEN_FILE are not read: a shell that runs
# this beside its own Dispatch credential, an agent's pod among them, would otherwise send every
# write of the run to that Dispatch under that credential. The server must serve the dev sign-in
# (the person alice removes, reads, reviews and mints a read-only token with her cookie), the
# harness's fake broker (a session the broker proves, through broker-session.ts) and, for the
# search rows, an embedder: DISPATCH_E2E_EMBEDDER=1 starts the dev embedder (e2e/run-server.sh),
# and a server with none fails those rows rather than skipping them, since its searches answer
# degraded.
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
  DATABASE_URL=<a database of this run> DISPATCH_E2E_EMBEDDER=1 \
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

# design ASK QUESTION: the second version of a document of this row: a paragraph and a block ask
# whose block id is ASK, asking QUESTION with the options Postgres and Files.
design() {
  printf '# The design of %s\n\nThe second version of the design, which the review reads.\n\n:::ask{#%s urgency="med" multiple="false"}\n%s\n\n- Postgres: The store Dispatch runs on.\n- Files: A directory beside it.\n:::\n' \
    "$row" "$1" "$2"
}

# written OWNER NAME: a document of two versions and nothing else; sets the doc_*.
written() {
  upload "$1" "$2" "$(printf '# %s\n\nThe first version of %s in %s.\n' "$2" "$2" "$row")"
  upload "$1" "$2" "$(printf '# %s\n\nThe second version of %s in %s.\n' "$2" "$2" "$row")"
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

# linked: whether GET /api/v1/references?to=$target_ref lists the mention from $link_ref.
linked() {
  get "/api/v1/references?to=$(q "$target_ref")"
  [[ "$status" == 200 ]] || return 1
  jq -e --arg l "$link_ref" 'any(.edges[]?; .kind == "mentions" and .node.document == $l)' \
    "$work/body" >/dev/null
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

# document OWNER NAME ASK: a document someone worked on: two versions, the second holding the block
# ask ASK, a comment, an open block ask, a person's review and a link from another document of
# OWNER, links-<NAME>. Sets the doc_* of the document, doc_ask (its ask), comment, review and
# link_ref.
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
  link_ref="$doc_ref" target_ref="$ref"
  wait_until "the reference index holds the link from links-$name to $name" 60 linked
  doc_id="$id" doc_slug="$slug" doc_ref="$ref"
}

# mint_session NAME SESSION: a token of the fake broker naming SESSION, acting for alice, bound to a
# key of its own, at $rowdir/NAME.key and $rowdir/NAME.token.
mint_session() {
  "$bun_bin" "$broker_session" mint "$rowdir/$1.key" "$2" "$person" "$project" \
    >"$rowdir/$1.token" 2>"$work/curl" || fail "$row" "mint a token of the fake broker for $2" "$(<"$work/curl")"
  pass "$row" "minted a token of the fake broker naming $2"
}

# history WRITE TYPE ID WHAT: what a build that marked deletes wrote for the document ID in one
# transaction: WRITE, a data-modifying member named `mark` that returns the document's id, and the
# event TYPE (artifact.removed or artifact.restored) it appended beside it, by bob, at the same
# time, to the document's owner's events under the owner's next number (issues.last_seq, or a
# project document's own artifacts.last_seq), carrying the document as that build's event did. A
# read at a past time reads the mark from those events (the artifact_deletions shadow), and the
# reads of the present from the row. No route of this Dispatch writes either.
history() {
  query "$row" "$4" "with doc as (
      select id, issue_key, kind, name, slug, is_primary, project_key, ref_key, created_at, created_by, session_id
      from artifacts where id = '$3'),
    issue_seq as (update issues i set last_seq = i.last_seq + 1 from doc where i.key = doc.issue_key
      returning i.last_seq),
    doc_seq as (update artifacts a set last_seq = a.last_seq + 1 from doc where a.id = doc.id and doc.issue_key is null
      returning a.last_seq),
    $1,
    event as (insert into events (issue_key, artifact_id, seq, type, actor, payload, notify, created_at)
      select doc.issue_key, case when doc.issue_key is null then doc.id end,
        coalesce((select last_seq from issue_seq), (select last_seq from doc_seq)), '$2',
        jsonb_build_object('kind', 'user', 'id', 'bob'),
        jsonb_build_object('artifact', jsonb_build_object('id', doc.id, 'kind', doc.kind, 'name', doc.name,
          'slug', doc.slug, 'primary', doc.is_primary, 'project', doc.project_key, 'ref_key', doc.ref_key,
          'versions', null, 'issue_key', doc.issue_key, 'created_at', doc.created_at,
          'created_by', doc.created_by, 'session_id', doc.session_id)),
        false, now()
      from doc returning id)
    select (select artifact_id::text from mark) || ' ' || (select count(*) from event)"
  [[ "$answer" == "$3 1" ]] || fail "$row" "$4" "wrote '$answer'"
}

# mark ID: the mark of a delete on the document ID, as a build that marked deletes left it: deleted
# by bob, at the database's clock, the document's first delete, with its artifact.removed.
mark() {
  history "mark as (insert into artifact_deletions (artifact_id, deleted_at, deleted_by, delete_count)
      select id, now(), jsonb_build_object('kind', 'user', 'id', 'bob'), 1 from doc returning artifact_id)" \
    artifact.removed "$1" "mark $1 deleted"
  pass "$row" "marked $1 deleted, as a build that marked deletes left it"
}

# unmark ID: the mark of the document ID cleared, as a restore of a build that marked deletes left
# it: no deleted_at and no deleted_by, the count kept, with its artifact.restored.
unmark() {
  history "mark as (update artifact_deletions d set deleted_at = null, deleted_by = null from doc
      where d.artifact_id = doc.id returning d.artifact_id)" \
    artifact.restored "$1" "clear the mark of $1"
  pass "$row" "cleared the mark of $1, as a restore of a build that marked deletes left it"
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
# versions, and the one artifact.removed the mark came with; its reads answer 410 ARTIFACT_DELETED
# naming who and when, and no restore.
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
  [[ "$answer" == '[["user","bob"]]' ]] ||
    fail "$row" "the history holds only the artifact.removed the mark came with" "it holds $answer"
  pass "$row" "the history holds only the artifact.removed the mark came with, naming bob"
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

# --- a document an older build marked deleted ------------------------------------------------------
#
# This Dispatch writes no mark of a delete, and keeps the code that reads one, for a database a
# build of the marked delete served: every read of a marked document answers 410 ARTIFACT_DELETED,
# and every list and search leaves it out. The rows below mark a document in the database
# (`mark`) where the marked delete's own rows deleted it, and read what this Dispatch answers.

# by_kind and by_id are the actor every 410 and every mark must name: `mark` writes bob.
by_kind=user
by_id=bob

# deleted_answer WHAT: the last answer is 410 ARTIFACT_DELETED, naming who marked the document
# ($by_kind, $by_id) and when (an RFC 3339 time), saying this Dispatch does not restore documents
# yet, and naming no command that would restore it.
deleted_answer() {
  want_status 410 "$row" "$1 answers 410"
  expect "$row" "$1 answers 410 ARTIFACT_DELETED naming $by_id and the time, and no restore" \
    "$(jq -cn --arg k "$by_kind" --arg i "$by_id" '["ARTIFACT_DELETED", $k, $i, true, true, false]')" \
    --arg n "$no_restore" \
    '[.code, .deleted_by.kind, .deleted_by.id,
      (.deleted_at | type == "string" and test("^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}")),
      (.error | type == "string" and endswith($n)), (.error | contains("artifact-restore"))]'
}

# clock: sets $cut to the database's clock, the time a read at a past time names.
clock() {
  query "$row" "read the database's clock" "select trim(both '\"' from to_json(clock_timestamp())::text)"
  cut="$answer"
}

# at_cut ID CUT WANT WHAT: the reads of the document ID as of CUT answer it live (WANT live) or as
# marked (WANT marked).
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
  expect "$row" "GET /api/v1/issues/{key}/artifacts?as_of= $4 $([[ "$3" == true ]] && printf lists || printf 'leaves out') the document" \
    "$3" --arg d "$1" 'any(.[]; .id == $d)'
}

# The words a search row's document holds, which no other document of the run holds: the keyword
# search finds it by the first, and the search at a past time (below) by the passage's words, since
# a search at a past time finds a document by its words alone.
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

# The search at a past time is read at a cut taken after the row's last write: after the upload's
# windows are embedded, after the mark, and after the mark is cleared. It finds a document by its
# words alone and names no block of it (docs/site/src/content/docs/dispatch/server/search.md, "A
# search at a past time finds comments and documents by their words alone"), and its document
# keyword leg reads the mark at the cut. /api/v1 alone searches at a cut: /api/v2 declares no
# as_of, so its search is read at the present.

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

# cut_finds QUERY ID CUT: the search for QUERY in the row's project at the cut CUT finds the document
# ID by its words, undegraded. A search at a past time finds a document by its words alone, so its
# hit names no block (block_id null). The search names no kind, so it runs the meaning statement at
# the cut, whose document keyword leg finds the document.
cut_finds() {
  search_at "$1" "$3"
  [[ "$status" == 200 ]] || return 1
  jq -e --arg d "$2" '((.degraded // "") == "") and
    any(.results[]; .kind == "document" and .id == $d and .block_id == null)' "$work/body" >/dev/null
}

# cut_leaves_out QUERY ID CUT: the search for QUERY at /api/v1 at the cut CUT, and at /api/v2 at
# the present, holds no hit of ID.
cut_leaves_out() {
  search_at "$1" "$3"
  want_status 200 "$row" "search at a cut after the mark"
  expect "$row" "the search at a cut after the mark leaves the marked document out" false \
    --arg d "$2" 'any(.results[]; .kind == "document" and .id == $d)'
  get "/api/v2/search-results?q=$(q "$1")&project=$project"
  want_status 200 "$row" "search /api/v2 at the present after the mark"
  expect "$row" "the /api/v2 search at the present leaves the marked document out" false \
    --arg d "$2" 'any(.items[]; .kind == "document" and .id == $d)'
}

# coverage_filled: the server has filled its coverage counts (GET /api/v1/search/coverage answers
# 503 SEARCH_COVERAGE_NOT_FILLED until then).
coverage_filled() {
  get "/api/v1/search/coverage"
  [[ "$status" != 503 || "$(jq -r '.code // ""' "$work/body" 2>/dev/null)" != SEARCH_COVERAGE_NOT_FILLED ]]
}

# embedder: the server embeds; a server with no embedder fails the row here, since a search with no
# embedder answers degraded, which cut_finds refuses, and the row must not pass by skipping.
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

# --- the walk of the route table, over a marked document ----------------------------------------

# A walk sends every route that is keyed by a document, or that writes or reads a document its
# request names, for one document. Walked over a live twin of the document (walking=live) it is
# part of the fixture: each request reaches its route and is answered as a live document is, which
# shows the request the marked document is then sent is one the route takes. Walked over the marked
# document (walking=marked), each answer is the 410, each in a subshell of its own. The twin answers
# a write as a live document does, so it is a document of its own and never the one marked.
walking=live

# route LABEL AS METHOD PATH [JSON]: one route of the walk.
route() {
  local label="$1"
  shift
  if [[ "$walking" == live ]]; then
    request "$@"
    live_answer "$label"
  else
    each route_marked "$label" "$@"
  fi
}
route_marked() {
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
# version is read as its walk starts; a marked document's, before the mark (walk_fixture).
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
  # The marked document's latest version, which no write of this walk moves. The twin's writes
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
# blocks, a new lens on it, a finding and a risk under LENS (a pre-mortem lens on it, which
# walk_fixture invoked), the state, the settle and a pointer of its own node and of LENS, and its
# pre-mortem conversion.
walk_reaching() {
  local key="$1" id="$2" slug="$3" block="$4" ask="$5" suggestion="$6" lens="$7" anchored_ask="$8" w ref block_ref node version
  w="$(writer)"
  ref="dispatch://$key/artifact/$slug"
  # A block id's `_` is written %5F in a reference (block-graph.sh's block_ref).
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
  for version in v1 v2; do
    route "POST /api/$version/asks/{id}/instructed-rewrites of its block ask" person POST \
      "/api/$version/asks/$ask/instructed-rewrites" '{"instructions": "Make it shorter."}'
    route "POST /api/$version/asks/{id}/instructed-rewrites of an issue ask anchored to the document" person POST \
      "/api/$version/asks/$anchored_ask/instructed-rewrites" '{"instructions": "Make it shorter."}'
  done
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
  # design.md is a pre-mortem document, and the marked document's refusal comes before its text is
  # read.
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

# The live reads: they answer for the marked document as they answered before the mark. snapshot
# keeps what one answers, and same_as_before compares the answer after the mark with it: its
# status, and the ids it holds (uuids anywhere in the body, so a list and a page compare alike), all
# of them (same) or each of those read before (kept, for an event log).
ids_filter='[.. | strings | select(test("^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$"))] | unique'

# snapshot NAME AS PATH: keeps the status and the ids of GET PATH as AS under NAME, a read that
# answers 200 before the mark, so the compare after it holds the document's own answer.
snapshot() {
  request "$2" GET "$3"
  want_status 200 "$row" "read $3 before the mark"
  printf '%s\n' "$status" >"$rowdir/$1.status"
  jq -c "$ids_filter" "$work/body" >"$rowdir/$1.ids" 2>/dev/null || printf '[]\n' >"$rowdir/$1.ids"
  pass "$row" "read $3 before the mark: HTTP $status, $(jq length "$rowdir/$1.ids") id(s)"
}

# same_as_before MODE NAME AS PATH LABEL: GET PATH as AS answers as it did before the mark.
same_as_before() {
  local ids
  request "$3" GET "$4"
  want_status "$(<"$rowdir/$2.status")" "$row" "$5 answers as before the mark"
  ids="$(jq -c "$ids_filter" "$work/body" 2>/dev/null || printf '[]')"
  if [[ "$1" == same ]]; then
    [[ "$ids" == "$(<"$rowdir/$2.ids")" ]] ||
      fail "$row" "$5 reads what it read before the mark" "ids $ids, want $(<"$rowdir/$2.ids")"
  else
    jq -en --argjson b "$(<"$rowdir/$2.ids")" --argjson a "$ids" '($b - $a) == []' >/dev/null ||
      fail "$row" "$5 still reads what it read before the mark" "ids $ids, want each of $(<"$rowdir/$2.ids")"
  fi
  pass "$row" "$5 answers as before the mark (HTTP $status)"
}

# live_lenses MODE REF LENS: the lens invoked before the mark stays readable, with all its data.
live_lenses() {
  get "/api/v2/lenses?on=$(q "$2")"
  want_status 200 "$row" "GET /api/v2/lenses reads the document's retained lens"
  expect "$row" "GET /api/v2/lenses lists the lens invoked before the mark on its document" true --arg o "$2" --arg l "$3" \
    '.on.address == $o and any(.lenses[]; .address == $l and .kind.id == "pre-mortem" and .on == $o and .state == "live")'
  if [[ "$1" == snapshot ]]; then
    jq -cS . "$work/body" >"$rowdir/lenses.before"
  else
    expect "$row" "GET /api/v2/lenses keeps all the data of the lens invoked before the mark" "$(<"$rowdir/lenses.before")" '.'
  fi
}

# live_reads MODE ID OWNER KEY: the Live rows of the route table for the document ID of OWNER,
# MODE `snapshot` before the mark and `compare` after it. The /artifacts/{id} reads of its asks,
# comments and events are a project document's: an issue document's answer 400 ARTIFACT_LINKED,
# before the mark and after it, and its issue's own reads below stand for them.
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
      each same_as_before "$mode" "${owner%%:*}-$label" "$as" "$path" "GET ${path%%\?*} of the marked document (Live)"
    fi
  done
}

# references_mark ID REF: the reference reads answer the marked document as live, its node marked
# with who marked it and when, the link to it still read.
references_mark() {
  local v
  for v in v1 v2; do
    get "/api/$v/references?to=$(q "$2")"
    want_status 200 "$row" "GET /api/$v/references?to= the marked document answers"
    expect "$row" "GET /api/$v/references?to= marks the marked document and keeps the link to it" \
      "$(jq -cn --arg k "$by_kind" --arg i "$by_id" '[$k, $i, "string", true]')" --arg l "$link_ref" \
      '[(.node // .items[0].node // {}) as $n | $n.deleted_by.kind, $n.deleted_by.id, ($n.deleted_at | type),
        ([.. | objects | .document? | strings] | any(. == $l))]'
    get "/api/$v/block-links?from=$(q "$link_ref")&to=$(q "$2")"
    want_status 200 "$row" "GET /api/$v/block-links from the link to the marked document answers (Live)"
    pass "$row" "GET /api/$v/block-links from the link to the marked document answers 200 (Live)"
  done
}

# marks_leave_out ID: alice's marks of kind document leave the marked document out.
marks_leave_out() {
  request person GET "/api/v2/me/marks?kind=document"
  want_status 200 "$row" "GET /api/v2/me/marks?kind=document answers"
  expect "$row" "GET /api/v2/me/marks?kind=document leaves the marked document out" false \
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
# document with its own twin, each with what the Live rows read. design.md holds a suggestion, a
# pre-mortem lens and an anchored issue ask too. Sets doc_*, pdoc_*, the twins' ids and the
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
  # alice's mark of the document, which the marks list then lists and must leave out once marked.
  request person PATCH "/api/v2/me/marks/document/$doc_id" '{"read_version": 1}'
  want_status 200 "$row" "mark design.md read for $person"
  request person GET "/api/v2/me/marks?kind=document"
  want_status 200 "$row" "read $person's marks of documents"
  jq -e --arg d "$doc_id" 'any(.items[]; .id == $d)' "$work/body" >/dev/null ||
    fail "$row" "$person's marks list the document marked read" "$(body)"
  pass "$row" "$person's marks of documents list design.md"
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

# --- the rows of a marked document -----------------------------------------------------------------

# route-table: an issue's document and a project's document, each marked, and the walk reads every
# route of the route table for both: each answers 410, the Live rows answer as before the mark, the
# reference reads mark both documents, and alice's marks leave the issue's document out.
row_route_table() {
  tree
  walk_fixture
  checks
  mark "$doc_id"
  mark "$pdoc_id"
  walking=marked
  walk "$doc_id" "$doc_slug" design.md "issue:$key" design_ask
  walk_reaching "$key" "$doc_id" "$doc_slug" design_ask "$doc_ask" "$doc_suggestion" "$doc_lens" "$doc_anchored_ask"
  walk "$pdoc_id" "$pdoc_slug" project-design.md "project:$project" project_ask
  live_reads compare "$doc_id" "issue:$key" "$key"
  live_reads compare "$pdoc_id" "project:$project" "$key"
  link_ref="$doc_link_ref" each references_mark "$doc_id" "$doc_ref"
  link_ref="$pdoc_link_ref" each references_mark "$pdoc_id" "$pdoc_ref"
  each marks_leave_out "$doc_id"
}

# issue-read: the issue's own read at /api/v1 and /api/v2 and `dispatch read --issue` leave the
# marked document out.
row_issue_read() {
  tree
  written "issue:$key" design.md
  local v
  for v in v1 v2; do
    get "/api/$v/issues/$key"
    want_status 200 "$row" "read $key at /api/$v"
    jq -e --arg d "$doc_id" 'any(.artifacts[]; .id == $d)' "$work/body" >/dev/null ||
      fail "$row" "GET /api/$v/issues/{key} lists design.md before the mark" "$(body)"
    pass "$row" "GET /api/$v/issues/{key} lists design.md before the mark"
  done
  run "$row" "dispatch read --issue $key" read --issue "$key"
  grep -qF -- "- $doc_slug (design.md, doc)" "$work/out" ||
    fail "$row" "dispatch read --issue lists design.md before the mark" "$(<"$work/out")"
  pass "$row" "dispatch read --issue lists design.md before the mark"
  checks
  mark "$doc_id"
  for v in v1 v2; do
    get "/api/$v/issues/$key"
    want_status 200 "$row" "GET /api/$v/issues/{key} answers"
    expect "$row" "GET /api/$v/issues/{key} leaves the marked design.md out of its artifacts" false \
      --arg d "$doc_id" 'any(.artifacts[]; .id == $d)'
  done
  run "$row" "dispatch read --issue $key" read --issue "$key"
  if grep -qF -- "- $doc_slug (design.md, doc)" "$work/out"; then
    fail "$row" "dispatch read --issue leaves the marked design.md out" "$(<"$work/out")"
  fi
  pass "$row" "dispatch read --issue leaves the marked design.md out"
}

# keyword-search: the keyword search leaves the marked document out.
row_keyword_search() {
  tree
  local word="tarnwick${number}"
  upload "issue:$key" field-notes.md "$(search_text "$word")"
  wait_until "the keyword search finds field-notes.md" 60 keyword_finds "$word" "$doc_id" true
  checks
  mark "$doc_id"
  wait_until "the keyword search at /api/v1 and /api/v2 leaves the marked field-notes.md out" 5 \
    keyword_finds "$word" "$doc_id" false
}

# meaning-search: the search at a past time, which runs the meaning statement at its cut, leaves the
# marked document out at a cut after the mark; at a cut after the upload's windows were embedded it
# finds the document by its words, with no block, as every search at a past time finds a document.
row_meaning_search() {
  tree
  embedder
  local word="tarnwick${number}"
  upload "issue:$key" field-notes.md "$(search_text "$word")"
  wait_until "every block of field-notes.md is embedded" 180 blocks_embedded "$doc_id"
  clock
  wait_until "the search at the cut finds field-notes.md by its words" 30 cut_finds "$(search_query "$word")" "$doc_id" "$cut"
  checks
  mark "$doc_id"
  clock
  cut_leaves_out "$(search_query "$word")" "$doc_id" "$cut"
}

# as-of: a read at a past time before the mark answers the document as it stood, and one after the
# mark answers 410.
row_as_of() {
  tree
  written "issue:$key" design.md
  clock
  local before="$cut"
  sleep 1
  checks
  mark "$doc_id"
  clock
  at_cut "$doc_id" "$before" live "before the mark"
  at_cut "$doc_id" "$cut" marked "after the mark"
}

# reference-targets: links to the marked document and to its block both read as deleted, not gone,
# with the same actor and time. The document keeps its name; the block gives none of its text.
row_reference_targets() {
  tree
  document "issue:$key" design.md design_ask
  # A block id's `_` is written %5F in a reference (block-graph.sh's block_ref).
  local block_ref="$doc_ref#b-design%5Fask"
  get "/api/v1/reference-targets?ref=$(q "$doc_ref")&ref=$(q "$block_ref")"
  want_status 200 "$row" "read the reference targets before the mark"
  jq -e '[.targets[].gone] == [false, false]' "$work/body" >/dev/null ||
    fail "$row" "both targets read before the mark" "$(body)"
  pass "$row" "both targets read before the mark"
  checks
  mark "$doc_id"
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

# search-again: once a mark is cleared, as a restore of a build that marked deletes left it, the
# keyword search and the search at a past time find the document again, as before the mark: the
# search at a past time at a cut after the clear, as the one before the mark is at a cut after the
# upload's windows were embedded and the one after the mark at a cut after the mark.
row_search_again() {
  tree
  embedder
  local word="tarnwick${number}"
  upload "issue:$key" field-notes.md "$(search_text "$word")"
  wait_until "the keyword search finds field-notes.md" 60 keyword_finds "$word" "$doc_id" true
  wait_until "every block of field-notes.md is embedded" 180 blocks_embedded "$doc_id"
  clock
  wait_until "the search at the cut finds field-notes.md by its words" 30 cut_finds "$(search_query "$word")" "$doc_id" "$cut"
  checks
  mark "$doc_id"
  wait_until "the keyword search leaves the marked field-notes.md out" 5 keyword_finds "$word" "$doc_id" false
  clock
  cut_leaves_out "$(search_query "$word")" "$doc_id" "$cut"
  sleep 1
  unmark "$doc_id"
  wait_until "the keyword search at /api/v1 and /api/v2 finds field-notes.md again" 30 keyword_finds "$word" "$doc_id" true
  clock
  wait_until "the search at the cut finds field-notes.md again" 30 cut_finds "$(search_query "$word")" "$doc_id" "$cut"
}

# --- the rows of c-asks ----------------------------------------------------------------------------

# ask-block: a document holding an open block ask is refused 409 ARTIFACT_NOT_UNTOUCHED, and its
# ask stays open.
row_ask_block() {
  tree
  upload "issue:$key" design.md "$(printf '# The design of %s\n\n%s' "$row" \
    "$(ask_block open_q "Which store keeps the records of $row?")")"
  ask_of "issue:$key" "$doc_id" open_q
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
    written project primary plan-md linked read-mark marked route-table issue-read keyword-search
    meaning-search as-of reference-targets search-again restore-live restore-marked restore-removed)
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
