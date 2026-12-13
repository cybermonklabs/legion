#!/usr/bin/env bash
# Drives the delete of an uploaded file, of an image and of one earlier version of a file end to
# end against a running server, as an agent and a person meet them: `DELETE /api/v1/artifacts/{id}`,
# `DELETE /api/v1/artifacts/{id}/versions/{number}`, `dispatch artifact-delete` with and without
# `--version`, and what every other route keyed by the file answers once it is deleted. Its rows
# are:
#
#   agent-deletes      the agent's bearer deletes a file, an image and a file of a closed issue,
#                      each answering 204 and then 410 ARTIFACT_DELETED naming the agent.
#   route-walk         every route GET /api/v1 lists whose path holds /artifacts/{id},
#                      /artifacts/{slug} or /me/documents/{id} (less /_test/ and /api/v1/agents/),
#                      sent for a deleted file and a live file of one owner, an issue's and a
#                      project's, once with the agent's bearer and once with alice's cookie: where
#                      the live file gets a success the deleted one gets 410 ARTIFACT_DELETED with
#                      the actor and the time, but for the GET routes of events, comments, asks and
#                      references, which answer as for the live file; where the live file gets a
#                      refusal the deleted one gets the same; the two delete routes go to the
#                      deleted file alone and answer 204 with no new event; and the count of routes
#                      whose deleted file's answer came back equals the count listed, which is not
#                      zero.
#   version            `dispatch artifact-delete --version 1` of a file of two versions: its lines,
#                      version 1 then 410 by id and by slug and version 2 200 with its bytes; the
#                      latest version refused 409 ARTIFACT_VERSION_LATEST by the route and by the
#                      command; a second delete of the version 204 with no event, and the command's
#                      "already deleted" with exit 0; the restore of the file refused 400
#                      ARTIFACT_KIND_MISMATCH, version 1 still 410 and version 2 still 200.
#   whole              the same file deleted whole by the command: `dispatch read --issue`'s history
#                      holds both deletes, the version in the first, and its Documents leave the
#                      file out; GET /api/v1/references?to=<the issue> keeps the attached_to edge and
#                      marks the file with who and when; reference-targets reads it gone with the
#                      actor; the 410's body names who and when and no restore; the restore refused
#                      400 ARTIFACT_KIND_MISMATCH with the file still 410; a second delete 204 with
#                      no event, and the command's "already deleted" with exit 0.
#   document           a document's version refused 409 ARTIFACT_VERSION_DOCUMENT by the route and
#                      the command; the agent's delete of the document 204, then 410
#                      ARTIFACT_DELETED, then a second delete 204 with no new event.
#   project-file       a project file deleted with `--project`: the artifact.removed in its own
#                      events; `dispatch read --ref` of it prints who deleted it and when and exits
#                      non-zero; a comment and an ask on it refused 410 ARTIFACT_DELETED.
#   upload-under-name  `dispatch artifact` under the name of a deleted issue file and of a deleted
#                      project file makes the next version and a live file, whose deleted versions
#                      still answer 410.
#   links-stay         an image of an issue that a comment, an ask, a message and a document link
#                      to, whose approved version links to it too, and that a check result names as
#                      its screenshot: the command's lines list the comment, the message and the
#                      result, and each of those bodies reads the same before and after the delete.
#
# Inputs: DISPATCH_E2E_PORT (the port of the harness's Dispatch server, which with-harness.sh
# exports; the run speaks to http://127.0.0.1:<port> and to no other server), FAKE_ENVOY_PORT (the
# port of the harness's fake Envoy listener, which with-harness.sh exports too: the walk seeds the
# writer's subscription to the live file there, subscribe_writer) and
# FILE_DELETE_CLI_ENTRY (the `dispatch` entry the rows run, by default this checkout's
# packages/envoy-client/bin/dispatch.ts). The bearer is e2e-token, the shared token the harness
# pins, which acts for nobody and proves no session: each write it makes names the writer
# ses-other in its body. DISPATCH_URL, DISPATCH_TOKEN and DISPATCH_TOKEN_FILE are not read, as
# document-delete.sh reads none of them: a shell that runs this beside its own Dispatch credential
# would otherwise send every write of the run there. The server must serve the dev sign-in: the
# person alice uploads each file and image (an upload's multipart form is a person's here), reviews
# a document, records a result and walks the routes with her cookie, which this script keeps from
# its own sign-in. FILE_DELETE_ROWS, optional, names the rows to run, space-separated; unset, every
# row runs.
#
# Each row runs in a subshell with a fixture of its own: a project of its own and an issue in it.
# A step of a fixture prints `SETUP: <row> <what>`, an assertion `PASS: <row> <what>`, and a failed
# one `FAIL: <row> <what>: <what was wanted and what came>` on stderr. A failed fixture step counts
# as a failed assertion of its row and ends the row, and so does a failed assertion the row's later
# ones stand on; the assertions of the route walk run each in a subshell of its own, so one that
# fails hides none of the others. The last lines name every failed assertion again and count them,
# `file-delete: <n> assertions, <m> failed`; the run exits 1 when any failed and 2 when it could not
# start.
#
# Every check is `cmd || fail …`, and the script sets no -e: a row's failure is its subshell's
# exit, which the row runner reads.

# shellcheck disable=SC2016 # the single-quoted jq filters name jq variables, not shell ones
set -uo pipefail
set +x

usage() {
  cat >&2 <<'USAGE'
Usage, from packages/dispatch:
  DATABASE_URL=<a database of this run> bash e2e/acceptance/with-harness.sh bash -c \
    'curl -sS -o /dev/null "http://127.0.0.1:$DISPATCH_E2E_PORT/auth/_dev/signin?login=alice" &&
     DISPATCH_URL=http://127.0.0.1:$DISPATCH_E2E_PORT DISPATCH_TOKEN=e2e-token \
     DISPATCH_DEFAULT_ASSIGNEE=alice bash e2e/acceptance/file-delete.sh'
       (FILE_DELETE_CLI_ENTRY names another `dispatch` entry, such as a base build's, and
       FILE_DELETE_ROWS the rows to run, space-separated)
USAGE
}

# shellcheck source-path=SCRIPTDIR source=lib.sh
. "$(dirname "${BASH_SOURCE[0]}")/lib.sh"

[[ $# -eq 0 ]] || {
  usage
  exit 2
}
require_env DISPATCH_E2E_PORT FAKE_ENVOY_PORT
[[ "$DISPATCH_E2E_PORT" =~ ^[0-9]+$ ]] || {
  printf 'DISPATCH_E2E_PORT is %s, not a port number\n' "$DISPATCH_E2E_PORT" >&2
  exit 2
}
require_commands base64 bun curl jq sleep tr
# The harness's shared bearer. It is never read from the environment, and no child process
# inherits it from here: curl reads it from a header file, and the CLI gets it in an environment
# lib.sh's cli builds.
token=e2e-token

readonly base="http://127.0.0.1:$DISPATCH_E2E_PORT"
# The dashboard's origin, the scheme and host of the server: a write the person's cookie
# authenticates must name it (enforceCookieOrigin).
base_host="${base#*://}"
readonly origin="${base%%://*}://${base_host%%/*}"
script_dir="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
readonly script_dir
cli_entry="${FILE_DELETE_CLI_ENTRY:-$script_dir/../../../envoy-client/bin/dispatch.ts}"
[[ "$cli_entry" == /* ]] || cli_entry="$PWD/$cli_entry"
[[ -f "$cli_entry" ]] || {
  printf 'FILE_DELETE_CLI_ENTRY names %s, which is no file\n' "$cli_entry" >&2
  exit 2
}
readonly cli_entry
# The writer, which holds no role, and the person.
readonly session=ses-other person=alice
# What makes this run's project keys its own: a project key is a capital and one to nine capitals
# or digits, so each row's is F, these four hexadecimal digits and the row's number.
stamp="$(printf '%04X' "$(($(date +%s) % 65536))")"
readonly stamp
# The 1x1 PNG the browser suite sends as a picture (e2e/one-pixel-png.ts).
readonly one_pixel_png='iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg=='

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

# The person every person's write of the run is made by. The cookie is the run's, read by each row:
# the sign-in the check's command makes first keeps no cookie, so this one keeps its own.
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
# HTTP status to $status. AS is `agent`, the shared bearer in $work/auth, or `person`, alice's
# cookie with the dashboard's origin, which the server requires of every write a cookie
# authenticates.
request() {
  local -a auth data=()
  case "$1" in
    person) auth=(-b "$work/jar" -H "Origin: $origin") ;;
    *) auth=(-H "@$work/auth") ;;
  esac
  [[ $# -lt 4 ]] || data=(-H 'Content-Type: application/json' --data-binary "$4")
  status="$(curl -sS -X "$2" -o "$work/body" -w '%{http_code}' "${auth[@]}" "${data[@]}" \
    "$base$3" 2>"$work/curl")" || status="curl failed: $(<"$work/curl")"
}

# send METHOD PATH [JSON]: request as the agent. get PATH: send GET PATH.
send() { request agent "$@"; }
get() { send GET "$1"; }

# writer: the actor a body of the shared bearer names, the writer's session.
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

# printed WHAT TEXT: the last CLI output holds TEXT. printed_line WHAT LINE: it holds LINE as one
# whole line, as the spec's Design words the command's lines.
printed() {
  grep -qF -- "$2" "$work/out" || fail "$row" "$1" "want \"$2\" in: $(<"$work/out")"
  pass "$row" "$1"
}
printed_line() {
  grep -qxF -- "$2" "$work/out" || fail "$row" "$1" "want the line \"$2\" in: $(<"$work/out")"
  pass "$row" "$1"
}

# wait_until WHAT SECONDS COMMAND [ARGUMENT…]: runs COMMAND every half second until it succeeds,
# and fails once SECONDS have passed. The reference index writes after the request that caused it
# has answered.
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

# tree: the row's own project and an issue in it. Sets project and key.
tree() {
  project="F${stamp}$(printf '%02d' "$number")"
  send POST "/api/v1/projects" "$(jq -cn --arg k "$project" --arg a "$person" --argjson w "$(writer)" \
    '{key: $k, name: ("File delete " + $k), default_assignee: $a, actor: $w}')"
  want_status 201 "$row" "create the project $project"
  pass "$row" "created the project $project"
  make_issue "File delete: $row"
  key="$made"
}

# make_issue TITLE: creates an issue of $project; sets $made to its key.
make_issue() {
  send POST "/api/v1/issues" "$(jq -cn --arg t "$1" --arg p "$project" --argjson w "$(writer)" \
    '{project: $p, title: $t, spec: ("The spec of " + $t + ".\n"), force: true, actor: $w}')"
  want_status 201 "$row" "create the issue \"$1\""
  made="$(jq -er '.key' "$work/body")" || fail "$row" "create the issue \"$1\"" "no key: $(body)"
  pass "$row" "created $made in $project"
}

# owner_path OWNER: the path of OWNER, `issue:KEY` or `project:KEY`.
owner_path() {
  case "$1" in
    issue:*) printf '/api/v1/issues/%s' "${1#issue:}" ;;
    project:*) printf '/api/v1/projects/%s' "${1#project:}" ;;
  esac
}

# pdf_bytes NAME TEXT: writes, at $rowdir/NAME, bytes the server stores as a file and not a
# picture (`%PDF-` is no picture's signature), holding TEXT, and prints the path.
pdf_bytes() {
  printf '%%PDF-1.4\n%% %s\n' "$2" >"$rowdir/$1"
  printf '%s' "$rowdir/$1"
}

# upload OWNER NAME TYPE PATH: alice uploads the bytes at PATH as NAME of OWNER through the
# multipart form the dashboard's file picker posts: a new file, or the next version of the file the
# name finds. Sets file_id, file_slug, file_ref and file_version.
upload() {
  status="$(curl -sS -X POST -o "$work/body" -w '%{http_code}' -b "$work/jar" -H "Origin: $origin" \
    -F "name=$2" -F "file=@$4;type=$3;filename=$2" "$base$(owner_path "$1")/artifacts" 2>"$work/curl")" ||
    status="curl failed: $(<"$work/curl")"
  want_status 201 "$row" "upload $2 to ${1#*:}"
  file_id="$(jq -er '.artifact.id' "$work/body")" || fail "$row" "upload $2" "no id: $(body)"
  file_slug="$(jq -er '.artifact.slug' "$work/body")" || fail "$row" "upload $2" "no slug: $(body)"
  file_version="$(jq -er '.version.number' "$work/body")" || fail "$row" "upload $2" "no version: $(body)"
  file_ref="dispatch://${1#*:}/artifact/$file_slug"
  pass "$row" "uploaded $2 to ${1#*:} ($file_ref, version $file_version, kind $(jq -r '.artifact.kind' "$work/body"))"
}

# upload_pdf OWNER NAME TEXT: upload of a PDF holding TEXT. upload_png OWNER NAME: of the 1x1 PNG.
upload_pdf() { upload "$1" "$2" application/pdf "$(pdf_bytes "$2.$RANDOM" "$3")"; }
upload_png() {
  base64 -d <<<"$one_pixel_png" >"$rowdir/$2"
  upload "$1" "$2" image/png "$rowdir/$2"
}

# document OWNER NAME TEXT: the agent writes TEXT as the document NAME of OWNER; sets doc_id and
# doc_version.
document() {
  send POST "$(owner_path "$1")/artifacts" "$(jq -cn --arg n "$2" --arg c "$3" --argjson w "$(writer)" \
    '{name: $n, content: $c, actor: $w}')"
  want_status 201 "$row" "write the document $2 of ${1#*:}"
  doc_id="$(jq -er '.artifact.id' "$work/body")" || fail "$row" "write $2" "no id: $(body)"
  doc_version="$(jq -er '.version.number' "$work/body")" || fail "$row" "write $2" "no version: $(body)"
  pass "$row" "wrote the document $2 of ${1#*:} (version $doc_version)"
}

# close_issue: alice moves the row's issue to done.
close_issue() {
  request person PATCH "/api/v1/issues/$key" '{"status": "done"}'
  want_status 200 "$row" "close $key"
  pass "$row" "closed $key"
}

# --- the delete and what it leaves ----------------------------------------------------------------

# delete_file ID WHAT: the shared bearer, naming the writer, deletes the file ID whole: 204, no body.
delete_file() {
  send DELETE "/api/v1/artifacts/$1" "$(actor_body)"
  want_status 204 "$row" "DELETE /api/v1/artifacts/{id} deletes $2"
  [[ ! -s "$work/body" ]] || fail "$row" "DELETE /api/v1/artifacts/{id} deletes $2" "a 204 with a body: $(body)"
  pass "$row" "DELETE /api/v1/artifacts/{id} deletes $2: 204, no body"
}

# deleted_answer WHAT: the last answer is 410 ARTIFACT_DELETED, naming the writer, who deleted the
# file, an RFC 3339 time and no restore: a file's delete cannot be undone.
deleted_answer() {
  want_status 410 "$row" "$1 answers 410"
  expect "$row" "$1 answers 410 ARTIFACT_DELETED naming $session and the time, and no restore" \
    "$(jq -cn --arg i "$session" '["ARTIFACT_DELETED", "session", $i, true, true, false]')" \
    '[.code, .deleted_by.kind, .deleted_by.id,
      (.deleted_at | type == "string" and test("^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}")),
      (.error | type == "string" and test(" was deleted by ")),
      (.error | test("restore"; "i"))]'
}

# gone PATH WHAT: GET PATH answers the deleted file's 410.
gone() {
  get "$1"
  deleted_answer "$2"
}

# serves PATH TEXT WHAT: GET PATH answers 200 with bytes that hold TEXT.
serves() {
  get "$1"
  want_status 200 "$row" "$3"
  grep -qF -- "$2" "$work/body" || fail "$row" "$3" "the bytes hold no \"$2\": $(body)"
  pass "$row" "$3"
}

# events_path OWNER ID: where the file ID's artifact.removed is appended, newest first: the issue's
# history, or a project file's own events.
events_path() {
  case "$1" in
    issue:*) printf '/api/v1/issues/%s/events?order=desc&limit=200' "${1#issue:}" ;;
    project:*) printf '/api/v1/artifacts/%s/events?order=desc&limit=200' "$2" ;;
  esac
}

# removals OWNER ID: sets $removed to the artifact.removed events of the file ID, a JSON list of
# [actor kind, actor id, version] oldest first, the version null for a whole delete.
removals() {
  get "$(events_path "$1" "$2")"
  want_status 200 "$row" "read the events of $2"
  removed="$(jq -c --arg d "$2" \
    '[.[] | select(.type == "artifact.removed" and .payload.artifact.id == $d)
      | [.actor.kind, .actor.id, (.payload.version // null)]] | reverse' "$work/body")" ||
    fail "$row" "read the events of $2" "$(body)"
}

# removals_are OWNER ID WANT WHAT: the artifact.removed events of the file ID are WANT.
removals_are() {
  removals "$1" "$2"
  [[ "$removed" == "$3" ]] || fail "$row" "$4" "artifact.removed events $removed, want $3"
  pass "$row" "$4"
}

# --- the route walk -------------------------------------------------------------------------------

# The walk sends each route GET /api/v1 lists whose path holds /artifacts/{id}, /artifacts/{slug} or
# /me/documents/{id}, less the test hooks (/_test/) and a conversation's routes (/api/v1/agents/,
# whose file is never deleted), for a deleted file and a live file of one owner. routes_listed
# reads that list into $rowdir/routes, one `METHOD path` a line.
routes_listed() {
  get "/api/v1"
  want_status 200 "$row" "read GET /api/v1"
  jq -r '.routes[] | select(.path | test("/artifacts/\\{id\\}|/artifacts/\\{slug\\}|/me/documents/\\{id\\}"))
    | select(.path | contains("/_test/") | not) | select(.path | startswith("/api/v1/agents/") | not)
    | "\(.method) \(.path)"' "$work/body" >"$rowdir/routes" || fail "$row" "read GET /api/v1's routes" "$(body)"
  [[ -s "$rowdir/routes" ]] || fail "$row" "GET /api/v1 lists the routes keyed by a file" "it lists none: $(body)"
  pass "$row" "GET /api/v1 lists $(wc -l <"$rowdir/routes") routes keyed by a file"
}

# route_body METHOD PATH AS: the body the walk sends METHOD PATH as AS with, or `-` for none. A body
# of the shared bearer names the writer; a person's names no actor. It fails for a listed route
# this table does not name, so a route added to the server is walked with a body chosen for it.
route_body() {
  local a='{}'
  [[ "$3" != agent ]] || a="$(jq -cn --argjson w "$(writer)" '{actor: $w}')"
  case "$1 $2" in
    "GET "* | "DELETE /api/v1/artifacts/{id}/subscribers/{session_id}") printf -- '-' ;;
    "DELETE /api/v1/artifacts/{id}" | "DELETE /api/v1/artifacts/{id}/versions/{number}" | \
      "POST /api/v1/artifacts/{id}/restores")
      printf '%s' "$a"
      ;;
    "PATCH /api/v1/artifacts/{id}") jq -cn --argjson a "$a" '{name: "renamed by the walk.pdf"} + $a' ;;
    "POST /api/v1/artifacts/{id}/approval-requests") jq -cn --argjson a "$a" '{summary: "Approve the walk."} + $a' ;;
    "POST /api/v1/artifacts/{id}/asks")
      jq -cn --argjson a "$a" '{question: "Which day does the walk end?", options: [{label: "Monday"}, {label: "Friday"}]} + $a'
      ;;
    "POST /api/v1/artifacts/{id}/blocks/{block_id}/keep")
      printf '{"text_sha256": "0000000000000000000000000000000000000000000000000000000000000000"}'
      ;;
    "POST /api/v1/artifacts/{id}/comments") jq -cn --argjson a "$a" '{body: "A comment the walk writes."} + $a' ;;
    "POST /api/v1/artifacts/{id}/edits" | "POST /api/v1/issues/{key}/artifacts/{slug}/edits" | \
      "POST /api/v1/projects/{key}/artifacts/{slug}/edits")
      jq -cn --argjson a "$a" '{ops: [{op: "insert", after: "end", markdown: "A line the walk adds."}]} + $a'
      ;;
    "POST /api/v1/artifacts/{id}/plan-reviews") jq -cn --argjson a "$a" '{version: 1} + $a' ;;
    "POST /api/v1/artifacts/{id}/rebuild") printf '{}' ;;
    "POST /api/v1/artifacts/{id}/reviews" | "POST /api/v1/artifacts/{id}/versions/{number}/reviews")
      jq -cn --argjson a "$a" '{state: "approved", reason: "Approved by the walk."} + $a'
      ;;
    "POST /api/v1/artifacts/{id}/versions" | "POST /api/v1/issues/{key}/artifacts/{slug}/versions" | \
      "POST /api/v1/projects/{key}/artifacts/{slug}/versions")
      jq -cn --argjson a "$a" '{summary: "Named by the walk."} + $a'
      ;;
    "POST /api/v1/issues/{key}/artifacts/{slug}/premortem-convert") jq -cn --argjson a "$a" '{prevented_by: []} + $a' ;;
    "PUT /api/v1/me/documents/{id}/read") printf '{"version": 1}' ;;
    *) return 1 ;;
  esac
}

# route_path PATH ID SLUG: PATH with each parameter of the walk filled in for the file ID (slug
# SLUG): the row's issue under /issues/{key}, its project under /projects/{key}, version 1, a
# block id no file holds, and the writer's session.
route_path() {
  local path="$1"
  path="${path//\{id\}/$2}"
  path="${path//\{slug\}/$3}"
  path="${path//\/issues\/\{key\}//issues/$key}"
  path="${path//\/projects\/\{key\}//projects/$project}"
  path="${path//\{number\}/1}"
  path="${path//\{block_id\}/b1}"
  path="${path//\{session_id\}/$session}"
  printf '%s' "$path"
}

# send_route AS METHOD PATH ID SLUG: sends METHOD PATH for the file ID as AS, with route_body's
# body.
send_route() {
  local data
  data="$(route_body "$2" "$3" "$1")" || fail "$row" "$2 $3 has a body in route_body" \
    "GET /api/v1 lists $2 $3, which route_body names no body for: name one"
  if [[ "$data" == - ]]; then
    request "$1" "$2" "$(route_path "$3" "$4" "$5")"
  else
    request "$1" "$2" "$(route_path "$3" "$4" "$5")" "$data"
  fi
}

# answer_code: the code of the last answer, empty where it carries none.
answer_code() { jq -r '.code? // ""' "$work/body" 2>/dev/null || true; }

# subscribe_writer SLUG: the harness's fake Envoy listener holds the writer's subscription to the
# topics of the project's file SLUG, as a listener does once a session subscribed to it, so an
# unsubscribe of the writer from the live file is one the route takes (204) rather than one it
# refuses for holding no such subscription (404 SUBSCRIBER_NOT_FOUND). The listener's interests are
# the fixture's own: PUT /__fixture/interests replaces them (e2e/fake-envoy.ts).
subscribe_writer() {
  local answer
  answer="$(curl -sS -o /dev/null -w '%{http_code}' -X PUT -H 'Content-Type: application/json' \
    --data-binary "$(jq -cn --arg s "$session" --arg t "notifications.dispatch.document.$project.$1.>" \
      '[{session_id: $s, topics: [$t]}]')" \
    "http://127.0.0.1:$FAKE_ENVOY_PORT/__fixture/interests" 2>"$work/curl")" || answer="curl failed: $(<"$work/curl")"
  [[ "$answer" == 2?? ]] || fail "$row" "the fake Envoy listener holds the writer's subscription to $1" "HTTP $answer"
}

# walk_route AS OWNER METHOD PATH: one route of the walk for the deleted file ($gone_id, slug
# $gone_slug) and the live one ($live_id, $live_slug) of OWNER, as AS, under the check's rule. Each
# route whose deleted file's answer came back adds a line to $rowdir/sent-AS-OWNER (answered), so a
# route the walk could not send, or did not reach, is missing from the count walk makes.
walk_route() {
  local as="$1" owner="$2" method="$3" path="$4" label live_status live_code got_code before
  label="$method $path of ${owner%%:*} file as $as"
  case "$method $path" in
    "DELETE /api/v1/artifacts/{id}" | "DELETE /api/v1/artifacts/{id}/versions/{number}")
      removals "$owner" "$gone_id"
      before="$removed"
      send_route "$as" "$method" "$path" "$gone_id" "$gone_slug"
      answered "$as" "$owner" "$method" "$path"
      want_status 204 "$row" "$label answers 204 for the deleted file"
      removals_are "$owner" "$gone_id" "$before" "$label appends no event"
      return
      ;;
  esac
  [[ "$method $path" != "DELETE /api/v1/artifacts/{id}/subscribers/{session_id}" ]] || subscribe_writer "$live_slug"
  send_route "$as" "$method" "$path" "$live_id" "$live_slug"
  live_status="$status" live_code="$(answer_code)"
  case "$live_status" in
    410 | 5?? | 000 | curl*) fail "$row" "$label: the live file's answer" "HTTP $live_status: $(body)" ;;
  esac
  if [[ "$live_status" == 404 ]] && jq -e '.error | startswith("no route")' "$work/body" >/dev/null 2>&1; then
    fail "$row" "$label: the live file's answer" "no such route: $(body)"
  fi
  send_route "$as" "$method" "$path" "$gone_id" "$gone_slug"
  answered "$as" "$owner" "$method" "$path"
  got_code="$(answer_code)"
  if [[ "$live_status" != 2?? ]]; then
    [[ "$status" == "$live_status" && "$got_code" == "$live_code" ]] ||
      fail "$row" "$label is refused as the live file is" \
        "HTTP $status $got_code, want the live file's HTTP $live_status $live_code: $(body)"
    pass "$row" "$label is refused as the live file is: HTTP $status $got_code"
    return
  fi
  case "$method $path" in
    "GET "*/events | "GET "*/comments | "GET "*/asks | "GET "*/references)
      [[ "$status" == "$live_status" ]] ||
        fail "$row" "$label answers as for the live file" "HTTP $status, want $live_status: $(body)"
      pass "$row" "$label answers as for the live file: HTTP $status"
      ;;
    *) deleted_answer "$label (the live file: HTTP $live_status)" ;;
  esac
}

# answered AS OWNER METHOD PATH: where the last request, the deleted file's, got an HTTP answer,
# adds METHOD PATH to $rowdir/sent-AS-OWNER, the routes walk counts as sent; a request curl could
# not make, or one no answer came back to (status 000), adds nothing.
answered() {
  [[ "$status" =~ ^[0-9]{3}$ && "$status" != 000 ]] || return 0
  printf '%s %s\n' "$3" "$4" >>"$rowdir/sent-$1-${2%%:*}"
}

# walk AS OWNER: the whole walk as AS over OWNER's two files, then the count of the routes whose
# deleted file's answer came back against the count listed.
walk() {
  local method path sent listed
  : >"$rowdir/sent-$1-${2%%:*}"
  while read -r method path; do
    each walk_route "$1" "$2" "$method" "$path"
  done <"$rowdir/routes"
  sent="$(wc -l <"$rowdir/sent-$1-${2%%:*}")"
  listed="$(wc -l <"$rowdir/routes")"
  ((sent == listed && sent > 0)) ||
    fail "$row" "the walk as $1 over the ${2%%:*} files sends each route GET /api/v1 lists" "sent $sent, listed $listed"
  pass "$row" "the walk as $1 over the ${2%%:*} files sent $sent routes, the $listed GET /api/v1 lists"
}

# walk_files OWNER: the two files of OWNER a walk reads, live.pdf and gone.pdf, the second deleted
# by the writer; sets live_id, live_slug, gone_id and gone_slug.
walk_files() {
  upload_pdf "$1" live.pdf "The file the walk keeps."
  live_id="$file_id" live_slug="$file_slug"
  upload_pdf "$1" gone.pdf "The file the walk deletes."
  gone_id="$file_id" gone_slug="$file_slug"
  delete_file "$gone_id" "gone.pdf of ${1#*:}"
}

# --- the rows --------------------------------------------------------------------------------------

# agent-deletes: the agent's bearer deletes a file, an image and a file of a closed issue.
row_agent_deletes() {
  tree
  upload_pdf "issue:$key" report.pdf "The report the agent deletes."
  local report="$file_id"
  upload_png "issue:$key" shot.png
  local shot="$file_id"
  make_issue "File delete: a closed issue"
  local closed="$made" open="$key"
  key="$closed"
  upload_pdf "issue:$closed" bundle.pdf "The bundle of the closed issue."
  local bundle="$file_id"
  close_issue
  key="$open"
  checks
  delete_file "$report" "the file report.pdf"
  gone "/api/v1/artifacts/$report" "GET /api/v1/artifacts/{id} of the deleted report.pdf"
  delete_file "$shot" "the image shot.png"
  gone "/api/v1/artifacts/$shot" "GET /api/v1/artifacts/{id} of the deleted shot.png"
  gone "/api/v1/artifacts/$shot/versions/1" "GET /api/v1/artifacts/{id}/versions/1 of the deleted shot.png"
  delete_file "$bundle" "bundle.pdf of the closed $closed"
  gone "/api/v1/artifacts/$bundle" "GET /api/v1/artifacts/{id} of the deleted bundle.pdf of the closed $closed"
}

# route-walk: the walk over an issue's two files and a project's, as the agent and as alice.
row_route_walk() {
  tree
  routes_listed
  local owner
  for owner in "issue:$key" "project:$project"; do
    (
      walk_files "$owner"
      checks
      walk agent "$owner"
      walk person "$owner"
    ) || exit 1
  done
}

# version: `dispatch artifact-delete --version 1` of a file of two versions, the refusal of the
# latest, a second delete of the version and the restore of the file.
row_version() {
  tree
  upload_pdf "issue:$key" report.pdf "The first draft of the report."
  upload_pdf "issue:$key" report.pdf "The second draft of the report."
  local id="$file_id" slug="$file_slug"
  [[ "$file_version" == 2 ]] || fail "$row" "upload two versions of report.pdf" "the second is version $file_version"
  checks
  run "$row" "dispatch artifact-delete --version 1" artifact-delete --issue "$key" --artifact report.pdf --version 1
  printed_line "the command says what it deleted" "Deleted version 1 of report.pdf (dispatch://$key/artifact/$slug)."
  printed_line "the command says nothing links to the file" "Nothing links to this file."
  gone "/api/v1/artifacts/$id/versions/1" "version 1 by id"
  gone "/api/v1/issues/$key/artifacts/$slug/versions/1" "version 1 by slug"
  expect "$row" "version 1's 410 names its number and says Version 1 of report.pdf" '[1,true]' \
    '[.version, (.error | startswith("Version 1 of report.pdf was deleted by "))]'
  serves "/api/v1/artifacts/$id/versions/2" "The second draft of the report." "version 2 by id serves its bytes"
  serves "/api/v1/issues/$key/artifacts/$slug/versions/2" "The second draft of the report." "version 2 by slug serves its bytes"
  removals_are "issue:$key" "$id" '[["session","ses-other",1]]' "the issue's history holds one artifact.removed of version 1 naming the writer"

  send DELETE "/api/v1/artifacts/$id/versions/2" "$(actor_body)"
  answers 409 ARTIFACT_VERSION_LATEST "DELETE …/versions/2, the latest live version, is refused ARTIFACT_VERSION_LATEST"
  refused_cli "dispatch artifact-delete --version 2 exits non-zero naming ARTIFACT_VERSION_LATEST" \
    ARTIFACT_VERSION_LATEST artifact-delete --issue "$key" --artifact report.pdf --version 2
  serves "/api/v1/artifacts/$id/versions/2" "The second draft of the report." "version 2 still serves after the refusals"

  send DELETE "/api/v1/artifacts/$id/versions/1" "$(actor_body)"
  answers 204 "" "a second DELETE …/versions/1 answers 204"
  run "$row" "dispatch artifact-delete --version 1 a second time" artifact-delete --issue "$key" --artifact report.pdf --version 1
  pass "$row" "a second dispatch artifact-delete --version 1 exits 0"
  printed "the command says version 1 was already deleted, by the writer" "Version 1 of report.pdf was already deleted by "
  printed "the command's second delete names the writer" "$session"
  removals_are "issue:$key" "$id" '[["session","ses-other",1]]' "the second deletes appended no artifact.removed"

  send POST "/api/v1/artifacts/$id/restores" "$(actor_body)"
  answers 400 ARTIFACT_KIND_MISMATCH "the restore of the file whose version 1 is deleted is refused ARTIFACT_KIND_MISMATCH"
  gone "/api/v1/artifacts/$id/versions/1" "version 1 after the refused restore"
  serves "/api/v1/artifacts/$id/versions/2" "The second draft of the report." "version 2 after the refused restore"
}

# whole: the file of two versions, version 1 deleted, then deleted whole by the command, and what
# the reads then answer.
row_whole() {
  tree
  upload_pdf "issue:$key" report.pdf "The first draft of the report."
  upload_pdf "issue:$key" report.pdf "The second draft of the report."
  local id="$file_id" slug="$file_slug" ref="$file_ref"
  run "$row" "dispatch artifact-delete --version 1" artifact-delete --issue "$key" --artifact report.pdf --version 1
  pass "$row" "deleted version 1 of report.pdf"
  checks
  # The Documents section the read after the delete is held to lists the file before it, so its
  # leaving the file out below is the delete's.
  run "$row" "dispatch read --issue before the delete" read --issue "$key"
  sed -n '/^Documents:$/,/^Open asks:$/p' "$work/out" | grep -qF report.pdf ||
    fail "$row" "dispatch read --issue's Documents list report.pdf before the delete" "$(<"$work/out")"
  pass "$row" "dispatch read --issue's Documents list report.pdf before the delete"
  run "$row" "dispatch artifact-delete" artifact-delete --issue "$key" --artifact report.pdf
  printed_line "the command says what it deleted" "Deleted report.pdf (dispatch://$key/artifact/$slug)."
  gone "/api/v1/artifacts/$id" "GET /api/v1/artifacts/{id} of the deleted report.pdf"
  expect "$row" "the 410 says report.pdf was deleted by the writer at its time" true \
    '.error | test("^report\\.pdf was deleted by .*ses-other.* at [0-9]{4}-[0-9]{2}-[0-9]{2}T")'
  gone "/api/v1/artifacts/$id/versions/2" "version 2 of the deleted report.pdf"
  removals_are "issue:$key" "$id" '[["session","ses-other",1],["session","ses-other",null]]' \
    "the issue's history holds the version's artifact.removed and then the file's"

  run "$row" "dispatch read --issue" read --issue "$key"
  sed -n '/^Events:$/,/^[A-Z][A-Za-z ]*:$/p' "$work/out" | grep 'artifact\.removed' >"$rowdir/removed-lines" || true
  grep -q 'artifact\.removed.*ses-other.*report\.pdf v1$' "$rowdir/removed-lines" ||
    fail "$row" "dispatch read --issue's history shows the version's delete with the version" "$(<"$work/out")"
  pass "$row" "dispatch read --issue's history shows the version's delete with the version"
  grep -q 'artifact\.removed.*ses-other.*report\.pdf$' "$rowdir/removed-lines" ||
    fail "$row" "dispatch read --issue's history shows the file's delete with its name" "$(<"$work/out")"
  pass "$row" "dispatch read --issue's history shows the file's delete with its name"
  if sed -n '/^Documents:$/,/^Open asks:$/p' "$work/out" | grep -qF report.pdf; then
    fail "$row" "dispatch read --issue's Documents leave the deleted file out" "$(<"$work/out")"
  fi
  pass "$row" "dispatch read --issue's Documents leave the deleted file out"

  get "/api/v1/references?to=$(q "dispatch://$key")"
  want_status 200 "$row" "GET /api/v1/references?to=<the issue> answers"
  expect "$row" "GET /api/v1/references?to=<the issue> keeps the attached_to edge and marks the file with who and when" \
    '[["session","ses-other","string"]]' --arg d "$id" \
    '[.edges[] | select(.kind == "attached_to" and .node.id == $d) | .node | [.deleted_by.kind, .deleted_by.id, (.deleted_at | type)]]'
  get "/api/v1/reference-targets?ref=$(q "$ref")"
  want_status 200 "$row" "GET /api/v1/reference-targets answers"
  expect "$row" "reference-targets reads the deleted file gone with the actor and the time" \
    '[true,"session","ses-other","string"]' '.targets[0] | [.gone, .deleted_by.kind, .deleted_by.id, (.deleted_at | type)]'

  send POST "/api/v1/artifacts/$id/restores" "$(actor_body)"
  answers 400 ARTIFACT_KIND_MISMATCH "the restore of the deleted file is refused ARTIFACT_KIND_MISMATCH"
  gone "/api/v1/artifacts/$id" "the deleted file after the refused restore"

  delete_file "$id" "the deleted report.pdf a second time"
  run "$row" "dispatch artifact-delete a second time" artifact-delete --issue "$key" --artifact report.pdf
  pass "$row" "a second dispatch artifact-delete exits 0"
  printed "the command says the file was already deleted" "report.pdf was already deleted by "
  printed "the command's second delete names the writer" "$session"
  removals_are "issue:$key" "$id" '[["session","ses-other",1],["session","ses-other",null]]' \
    "the second deletes appended no artifact.removed"
}

# document: a document's version is refused, and the agent's delete takes the document as a
# document's delete does.
row_document() {
  tree
  document "issue:$key" design.md "# Design

The first version of the design.
"
  document "issue:$key" design.md "# Design

The second version of the design.
"
  local id="$doc_id"
  checks
  send DELETE "/api/v1/artifacts/$id/versions/1" "$(actor_body)"
  answers 409 ARTIFACT_VERSION_DOCUMENT "DELETE …/versions/1 of a document is refused ARTIFACT_VERSION_DOCUMENT"
  refused_cli "dispatch artifact-delete --version 1 of a document exits non-zero naming ARTIFACT_VERSION_DOCUMENT" \
    ARTIFACT_VERSION_DOCUMENT artifact-delete --issue "$key" --artifact design.md --version 1
  send DELETE "/api/v1/artifacts/$id" "$(actor_body)"
  answers 204 "" "the agent's DELETE /api/v1/artifacts/{id} of the document answers 204"
  get "/api/v1/artifacts/$id"
  answers 410 ARTIFACT_DELETED "the deleted document reads 410 ARTIFACT_DELETED"
  send DELETE "/api/v1/artifacts/$id" "$(actor_body)"
  answers 204 "" "a second delete of the document answers 204"
  removals_are "issue:$key" "$id" '[["session","ses-other",null]]' "the document's two deletes appended one artifact.removed"
}

# project-file: a project file deleted with --project, its own events, `dispatch read --ref` of it,
# and a comment and an ask on it.
row_project_file() {
  tree
  upload_pdf "project:$project" budget.pdf "The budget for the quarter."
  local id="$file_id" slug="$file_slug" ref="$file_ref"
  checks
  run "$row" "dispatch artifact-delete --project" artifact-delete --project "$project" --artifact budget.pdf
  printed_line "the command says what it deleted" "Deleted budget.pdf (dispatch://$project/artifact/$slug)."
  removals_are "project:$project" "$id" '[["session","ses-other",null]]' "the file's own events hold its artifact.removed naming the writer"
  gone "/api/v1/projects/$project/artifacts/$slug" "GET /api/v1/projects/{key}/artifacts/{slug} of the deleted budget.pdf"
  refused_cli "dispatch read --ref of the deleted project file exits non-zero" "was deleted by" read --ref "$ref"
  printed "dispatch read --ref names who deleted the file" "$session"
  grep -qE '[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}' "$work/out" ||
    fail "$row" "dispatch read --ref names when the file was deleted" "$(<"$work/out")"
  pass "$row" "dispatch read --ref names when the file was deleted"
  send POST "/api/v1/artifacts/$id/comments" "$(jq -cn --argjson w "$(writer)" '{body: "A comment on the budget.", actor: $w}')"
  deleted_answer "a comment on the deleted project file"
  send POST "/api/v1/artifacts/$id/asks" "$(jq -cn --argjson w "$(writer)" \
    '{question: "Is the budget final?", options: [{label: "Yes"}, {label: "No"}], actor: $w}')"
  deleted_answer "an ask on the deleted project file"
}

# uploaded_live OWNER NAME ID PATH: `dispatch artifact` uploads PATH under the deleted file's
# NAME of OWNER as version 3, the file reads live again, and versions 1 and 2 still answer 410.
uploaded_live() {
  local -a owner=(--issue "${1#*:}")
  [[ "$1" != project:* ]] || owner=(--project "${1#*:}")
  run "$row" "dispatch artifact under the deleted $2" artifact "${owner[@]}" --name "$2" --path "$4"
  pass "$row" "dispatch artifact ${owner[*]} --name $2 exits 0"
  get "/api/v1/artifacts/$3"
  want_status 200 "$row" "the uploaded $2 of ${1#*:} reads live"
  expect "$row" "$2 of ${1#*:} is live at version 3, its versions 1 and 2 deleted" \
    '[null,[1,2,3],[true,true,false]]' '[.deleted_at, [.versions[].number], [.versions[] | has("deleted_at")]]'
  serves "/api/v1/artifacts/$3/versions/3" "uploaded again" "version 3 of $2 serves the upload's bytes"
  gone "/api/v1/artifacts/$3/versions/1" "version 1 of $2 after the upload"
  gone "/api/v1/artifacts/$3/versions/2" "version 2 of $2 after the upload"
}

# upload-under-name: `dispatch artifact` under a deleted issue file's name and a deleted project
# file's makes the next version and a live file.
row_upload_under_name() {
  tree
  upload_pdf "issue:$key" report.pdf "The first draft of the report."
  upload_pdf "issue:$key" report.pdf "The second draft of the report."
  local issue_file="$file_id"
  upload_pdf "project:$project" budget.pdf "The first budget."
  upload_pdf "project:$project" budget.pdf "The second budget."
  local project_file="$file_id"
  delete_file "$issue_file" report.pdf
  delete_file "$project_file" budget.pdf
  checks
  uploaded_live "issue:$key" report.pdf "$issue_file" "$(pdf_bytes report.pdf 'The report uploaded again.')"
  uploaded_live "project:$project" budget.pdf "$project_file" "$(pdf_bytes budget.pdf 'The budget uploaded again.')"
}

# snapshot NAME PATH FILTER: keeps what jq FILTER reads of GET PATH under NAME, which must hold the
# image's reference, so the compare after the delete reads a body that links to it.
snapshot() {
  get "$2"
  want_status 200 "$row" "read $1 before the delete"
  jq -cS "$3" "$work/body" >"$rowdir/$1.before" 2>/dev/null || fail "$row" "read $1 before the delete" "$(body)"
  grep -qF -- "$image_ref" "$rowdir/$1.before" ||
    fail "$row" "$1 links to the image before the delete" "it reads $(<"$rowdir/$1.before")"
  pass "$row" "$1 links to the image before the delete"
}

# same_after NAME PATH FILTER: GET PATH reads, through FILTER, what snapshot kept under NAME.
same_after() {
  get "$2"
  want_status 200 "$row" "read $1 after the delete"
  jq -cS "$3" "$work/body" >"$rowdir/$1.after" 2>/dev/null || fail "$row" "read $1 after the delete" "$(body)"
  cmp -s "$rowdir/$1.before" "$rowdir/$1.after" ||
    fail "$row" "$1 reads the same after the delete" "before $(<"$rowdir/$1.before"), after $(<"$rowdir/$1.after")"
  pass "$row" "$1 reads the same after the delete"
}

# references_listed: whether the image's references answer lists the comment, the ask, the
# message, the document and the check result.
references_listed() {
  get "/api/v1/artifacts/$image_id/references"
  [[ "$status" == 200 ]] || return 1
  jq -e --arg c "$comment" --arg a "$ask" --arg m "$message" --arg d "$doc" --arg r "$result" \
    '([.referenced_by[]?.id] | index($c) != null and index($a) != null and index($m) != null and index($d) != null)
      and any(.screenshots[]?; .result_id == $r)' \
    "$work/body" >/dev/null
}

# links-stay: an image that a comment, an ask, a message, a document and its approved version link
# to, and that a check result names as its screenshot, is deleted all the same, by the command,
# whose lines list them, and each of those bodies reads the same after it.
row_links_stay() {
  tree
  upload_png "issue:$key" shot.png
  image_id="$file_id" image_ref="$file_ref"
  local w
  w="$(writer)"
  send POST "/api/v1/issues/$key/comments" "$(jq -cn --arg r "$image_ref" --argjson w "$w" '{body: ("The layout breaks: " + $r + "."), actor: $w}')"
  want_status 201 "$row" "comment on the image"
  comment="$(jq -er '.id' "$work/body")" || fail "$row" "comment on the image" "$(body)"
  send POST "/api/v1/issues/$key/asks" "$(jq -cn --arg r "$image_ref" --argjson w "$w" \
    '{question: ("Is " + $r + " the layout we ship?"), options: [{label: "Yes"}, {label: "No"}], actor: $w}')"
  want_status 201 "$row" "ask about the image"
  local ask
  ask="$(jq -er '.id // .ask.id' "$work/body")" || fail "$row" "ask about the image" "$(body)"
  send POST "/api/v1/issues/$key/messages" "$(jq -cn --arg r "$image_ref" --argjson w "$w" '{body: ("The broken layout: " + $r), actor: $w}')"
  want_status 201 "$row" "message about the image"
  message="$(jq -er '.id // .message.id' "$work/body")" || fail "$row" "message about the image" "$(body)"
  document "issue:$key" layout.md "# Layout

The broken layout is $image_ref.
"
  local doc="$doc_id" approved="$doc_version" doc_slug
  doc_slug="$(jq -er '.artifact.slug' "$work/body")" || fail "$row" "read the slug of layout.md" "$(body)"
  request person POST "/api/v1/artifacts/$doc/reviews" '{"state": "approved", "reason": "It shows the break."}'
  want_status 201 "$row" "$person approves layout.md"
  pass "$row" "$person approved version $approved of layout.md"
  document "issue:$key" verification.md ':::check{#k1 surface="cli" run="go test ./..." negative_control="Break it and watch it fail."}
The layout holds.
:::
'
  request person POST "/api/v1/issues/$key/results" "$(jq -cn --arg r "$image_ref" \
    '{check: "k1", verdict: "pass", commit: "0123456789abcdef0123456789abcdef01234567", screenshots: [$r],
      negative_control: "Draw the layout broken again and the check fails."}')"
  want_status 201 "$row" "record a result whose screenshot is the image"
  result="$(jq -er '.result.id' "$work/body")" || fail "$row" "record a result whose screenshot is the image" "$(body)"
  pass "$row" "recorded the result $result"
  wait_until "the image's references list the comment, the ask, the message, the document and the result" 60 references_listed
  local shot_ref
  shot_ref="$(jq -er --arg r "$result" 'first(.screenshots[] | select(.result_id == $r) | .ref)' "$work/body")" ||
    fail "$row" "read the result's reference" "$(body)"
  snapshot comment "/api/v1/comments/$comment" '.comment.body'
  snapshot ask "/api/v1/asks/$ask" '.ask.question'
  snapshot message "/api/v1/messages/$message" '.message.body'
  snapshot document "/api/v1/artifacts/$doc/text" '.markdown'
  snapshot approved "/api/v1/artifacts/$doc/versions/$approved" '.'
  snapshot result "/api/v1/issues/$key/results" "[.. | objects | select(.id? == \"$result\") | .screenshots] | first"
  checks
  run "$row" "dispatch artifact-delete of the image" artifact-delete --issue "$key" --artifact shot.png
  printed_line "the command says what it deleted" "Deleted shot.png ($image_ref)."
  grep -qE '^[0-9]+ items link to this file:$' "$work/out" ||
    fail "$row" "the command counts the items that link to the image" "$(<"$work/out")"
  pass "$row" "the command counts the items that link to the image"
  printed "the command lists the comment" "comment/$comment"
  printed "the command lists the ask" "ask/$ask"
  printed "the command lists the message" "message/$message"
  printed "the command lists the document" "dispatch://$key/artifact/$doc_slug"
  printed_line "the command lists the check result whose screenshot is the image" "$shot_ref"
  gone "/api/v1/artifacts/$image_id" "the deleted image"
  same_after comment "/api/v1/comments/$comment" '.comment.body'
  same_after ask "/api/v1/asks/$ask" '.ask.question'
  same_after message "/api/v1/messages/$message" '.message.body'
  same_after document "/api/v1/artifacts/$doc/text" '.markdown'
  same_after approved "/api/v1/artifacts/$doc/versions/$approved" '.'
  same_after result "/api/v1/issues/$key/results" "[.. | objects | select(.id? == \"$result\") | .screenshots] | first"
}

# --- the run ---------------------------------------------------------------------------------------

rows=(agent-deletes route-walk version whole document project-file upload-under-name links-stay)
# FILE_DELETE_ROWS, where it is set, names the rows to run, space-separated; they run in this order.
if [[ -n "${FILE_DELETE_ROWS:-}" ]]; then
  chosen=()
  for name in $FILE_DELETE_ROWS; do
    [[ " ${rows[*]} " == *" $name "* ]] || {
      printf 'FILE_DELETE_ROWS names %s, which is no row\n' "$name" >&2
      exit 2
    }
  done
  for name in "${rows[@]}"; do
    [[ " $FILE_DELETE_ROWS " != *" $name "* ]] || chosen+=("$name")
  done
  rows=("${chosen[@]}")
fi
printf 'file-delete.sh: %d rows, against %s with %s\n' "${#rows[@]}" "$base" "$cli_entry"
for name in "${rows[@]}"; do
  run_row "$name"
done

ran="$(wc -l <"$work/ran")"
failed="$(wc -l <"$work/failed")"
if ((failed > 0)); then
  printf '\nThe assertions that failed, one a line:\n'
  sed 's/^/  /' "$work/failed"
fi
printf 'file-delete: %d assertions, %d failed\n' "$ran" "$failed"
((failed == 0)) || exit 1
