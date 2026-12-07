#!/usr/bin/env bash
# stored-file-versions.sh: each standalone reader of GET /api/v1/artifacts/{id}/versions/{n} that
# decodes a document version's JSON, run as its operator runs it against a real Dispatch built from
# this checkout, refuses a version that Dispatch serves as a stored file's bytes
# (Content-Disposition: attachment), and still reads a real empty version and a Markdown version 2.
#
# The readers, each path from the checkout's root:
#   census    bun scripts/dispatch/display-read-census.ts --fetch-only over the four projects
#             below, then its --check-no-stored-text guard over the JSON file's paragraph
#   replay    loadgen replay-fetch, packages/envoy's ./loadtest built here, once a project with -at
#             between each spec's version 1 and its version 2, and once with -at after version 2
#   approval  replayCase of scripts/approval-eval/replay.ts, which reads each version through
#             readVersion and readJson (stored-file-versions-approval.ts beside this file)
#   export    the markdown function of packages/envoy/scripts/lib/dispatch-export.sh, which both
#             exports read every spec version with, in a shell of its own as
#             packages/envoy/scripts/dispatch-export.test.sh runs it, and
#             packages/envoy/scripts/near-copy-replay.sh
#   count     docs/research/internet-of-cognition/coordination/count.py, a copy of it beside a
#             window.json naming one project of this run, since it reads the window beside it
#
# The server. The run builds ./cmd/dispatch from this checkout's packages/envoy, stamped with the
# commit HEAD names as lib-baseline.sh stamps a build, and boots it through lib-baseline.sh
# (baseline_start, given that binary as BASELINE_BINARY, so no base release is built or booted) on
# a database of its own, which lib-baseline.sh creates on the server LEGION_TEST_PG_DSN names and
# drops on exit, with the dev sign-in and an agent bearer of its own. DATABASE_URL,
# DISPATCH_TOKEN, DISPATCH_TOKEN_FILE and BASELINE_EXTRA_ENV are unset first, so no database,
# bearer or setting of the calling shell reaches it. Every reader runs under `env -i`, in this
# run's directory, with this server's URL, this run's token file and a HOME and TMPDIR of the
# run's own, so none reaches another Dispatch.
#
# The fixture, written through that server's routes but for one write:
#   SFJ-1  a spec whose version 1 holds a JSON file shaped like a version's answer, a paragraph as
#          its `markdown` and that paragraph's sha256, application/json (the case json-file);
#   SFZ-1  a spec whose version 1 holds the JSON file {"markdown":"","number":1,"blocks":[]}
#          (json-empty);
#   SFB-1  a spec whose version 1 holds the first bytes of a PDF, application/pdf (bytes);
#   SFE-1  an issue made with no spec, whose spec's version 1 is a real empty version
#          (empty-markdown), and data.json, a plain file uploaded through the upload route, its
#          bytes again shaped like a version's answer (data-json).
# Each spec then gets a Markdown version 2 through the edit route, after -at (version-2).
#
# A document holds a version that stores a file's bytes once a Markdown upload under a role
# document's name made the file stored there that document (storeArtifact): the file's versions
# stay as they were. Today's routes cannot make that state, since the upload route refuses a file
# under a role document's name, so version 1 of the specs of SFJ-1, SFZ-1 and SFB-1 is the run's
# one direct write: an UPDATE of each row, in this run's own database, gives it the columns a file
# version's insert writes (queueFileVersion, packages/envoy/internal/dispatch/api/artifacts.go): no
# markdown, and the file's content, mime, size and sha256. The output names that write. Before any
# reader runs, the run reads every version back from the server: those three and data.json's
# version 1 must answer the stored bytes under their type as an attachment, and every other version
# must answer JSON with no Content-Disposition.
#
# It prints the fixture's lines, then one line a case, `PASS: <reader> <case>: <what>` or
# `FAIL: <reader> <case>: <what>: <what it found>`, and last
# `stored-file-versions: <n> cases, <m> failed`. It runs every case whatever an earlier one found,
# and exits 0 when every case passes, 1 when one fails or the fixture does not hold, and 2 on a
# missing or bad input. EVIDENCE_DIR, optional, is an empty directory the run keeps its files in:
# what each reader wrote and printed, and the server's log; unset, the run works in a directory of
# its own and removes it on exit.
set -euo pipefail
set +x

usage() {
  cat >&2 <<'USAGE'
Usage: LEGION_TEST_PG_DSN=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
         [EVIDENCE_DIR=<an empty directory>] \
         bash packages/dispatch/e2e/acceptance/stored-file-versions.sh
       (in a checkout with `bun install` run; the run creates a database of its own on the server
       LEGION_TEST_PG_DSN names, and drops it on exit)
USAGE
}

# shellcheck source-path=SCRIPTDIR source=lib.sh
. "$(dirname "${BASH_SOURCE[0]}")/lib.sh"
# shellcheck source-path=SCRIPTDIR source=lib-baseline.sh
. "$(dirname "${BASH_SOURCE[0]}")/lib-baseline.sh"

[[ $# -eq 0 ]] || {
  usage
  exit 2
}
require_env LEGION_TEST_PG_DSN
require_commands bun cmp curl git go jq od openssl psql python3 sha256sum timeout
unset DATABASE_URL DISPATCH_TOKEN DISPATCH_TOKEN_FILE BASELINE_EXTRA_ENV

here="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
tree="$(cd -- "$here/../../../.." && pwd)"
readonly here tree
commit="$(git -C "$tree" rev-parse --verify --quiet 'HEAD^{commit}')" || {
  printf '%s names no commit at HEAD, which the server is stamped with\n' "$tree" >&2
  exit 2
}
readonly commit

if [[ -n "${EVIDENCE_DIR:-}" ]]; then
  mkdir -p -- "$EVIDENCE_DIR"
  [[ -z "$(find "$EVIDENCE_DIR" -mindepth 1 -print -quit)" ]] || {
    printf 'EVIDENCE_DIR %s is not empty\n' "$EVIDENCE_DIR" >&2
    exit 2
  }
  umask 077
  work="$(cd -- "$EVIDENCE_DIR" && pwd)"
  readonly work
else
  work_dir
fi
mkdir -p "$work/bin" "$work/home" "$work/tmp" "$work/files"

cleanup() {
  if [[ -n "${EVIDENCE_DIR:-}" && -n "${baseline_log:-}" && -s "$baseline_log" ]]; then
    cp "$baseline_log" "$work/dispatch.log" || true
  fi
  baseline_stop
  [[ -n "${EVIDENCE_DIR:-}" ]] || rm -rf "$work"
}
trap cleanup EXIT

# --- The server ----------------------------------------------------------------------------------
go -C "$tree/packages/envoy" build -ldflags "-X main.buildCommit=$commit" \
  -o "$work/bin/envoy-dispatch" ./cmd/dispatch ||
  fail build "./cmd/dispatch of $tree" "go build exited non-zero"
go -C "$tree/packages/envoy" build -o "$work/bin/loadgen" ./loadtest ||
  fail build "the loadgen of $tree" "go build exited non-zero"
BASELINE_BINARY="$work/bin/envoy-dispatch" LEGION_WORKSPACE="$tree" baseline_start
printf 'Authorization: Bearer %s\n' "$baseline_token" >"$work/auth"
printf '%s\n' "$baseline_token" >"$work/token"

# api METHOD PATH [BODY]: one request as the agent bearer, its body in $work/body and its status in
# api_status.
api_status=""
api() {
  local method="$1" path="$2"
  shift 2
  local -a data=()
  [[ $# -eq 0 ]] || data=(-H 'Content-Type: application/json' --data-binary "$1")
  api_status="$(curl -sS --max-time 30 -X "$method" -o "$work/body" -w '%{http_code}' \
    -H "@$work/auth" "${data[@]+"${data[@]}"}" "$baseline_url$path")" || api_status="curl failed"
}

# want CODE WHAT: the last answer's status is CODE, or the fixture does not hold.
want() {
  [[ "$api_status" == "$1" ]] ||
    fail fixture "$2" "HTTP $api_status, want $1: $(head -c 600 "$work/body")"
}

# wait_for_version ID N WHAT: version N of ID reads, within 30 s.
wait_for_version() {
  local _
  for _ in $(seq 300); do
    api GET "/api/v1/artifacts/$1/versions/$2"
    [[ "$api_status" != 200 ]] || return 0
    sleep 0.1
  done
  fail fixture "$3" "HTTP $api_status after 30 s: $(head -c 300 "$work/body")"
}

# instant: now, as RFC 3339 with microseconds.
instant() { date -u +%Y-%m-%dT%H:%M:%S.%6NZ; }

# --- The fixture ---------------------------------------------------------------------------------
readonly actor='{"kind":"session","id":"stored-file-versions"}'
readonly file_text="This paragraph is the bytes of a stored JSON file: no version of the document ever held it as Markdown."
readonly data_text="This paragraph is the bytes of data.json, uploaded as a file: no version of a document ever held it."
readonly second_text="Version two: the document's own Markdown, which the version route answers as JSON."
readonly projects=(SFJ SFZ SFB SFE)
readonly stored=(SFJ SFZ SFB)
declare -A case_of=([SFJ]=json-file [SFZ]=json-empty [SFB]=bytes)
declare -A stored_mime=([SFJ]=application/json [SFZ]=application/json [SFB]=application/pdf)
declare -A issue_key spec_id

# shaped TEXT: a JSON file that spells a version's answer holding TEXT, its sha256 TEXT's own.
shaped() {
  jq -cn --arg m "$1" --arg s "$(printf '%s' "$1" | sha256sum | cut -d' ' -f1)" \
    '{markdown: $m, sha256: $s, number: 1, blocks: []}'
}
shaped "$file_text" >"$work/files/SFJ"
printf '%s\n' '{"markdown":"","number":1,"blocks":[]}' >"$work/files/SFZ"
printf '%%PDF-1.4\n%%\342\343\317\323\n1 0 obj\n<< /Type /Catalog >>\nendobj\n' >"$work/files/SFB"
shaped "$data_text" >"$work/files/data.json"

from="$(date -u -d '-1 minute' +%Y-%m-%dT%H:%M:%SZ)"
readonly from
# The projects name alice, whom the dev sign-in records as a person who signed in, as the person
# their unowned work lands on: the bearer acts for no person.
signin="$(curl -sS --max-time 30 -o "$work/body" -w '%{http_code}' -c "$work/jar" \
  "$baseline_url/auth/_dev/signin?login=alice")" || signin="curl failed"
if [[ ! "$signin" =~ ^[23][0-9][0-9]$ ]] || ! grep -q $'\t' "$work/jar"; then
  fail fixture "sign alice in" "HTTP $signin, no cookie"
fi

for project in "${projects[@]}"; do
  api POST /api/v1/projects "$(jq -cn --arg k "$project" --argjson a "$actor" \
    '{key: $k, name: ("Stored file versions " + $k), default_assignee: "alice", actor: $a}')"
  want 201 "create the project $project"
  if [[ "$project" == SFE ]]; then
    body="$(jq -cn --arg p "$project" --argjson a "$actor" \
      '{project: $p, title: "A spec made empty", actor: $a}')"
  else
    body="$(jq -cn --arg p "$project" --argjson a "$actor" \
      --arg s "# Spec of $project"$'\n\n'"Version one, written as Markdown; the run then gives this version a stored file's row."$'\n' \
      '{project: $p, title: ("A spec whose version 1 holds a stored file, " + $p), spec: $s, actor: $a}')"
  fi
  api POST /api/v1/issues "$body"
  want 201 "create the issue of $project"
  issue_key[$project]="$(jq -er .key "$work/body")" ||
    fail fixture "create the issue of $project" "its answer names no key: $(head -c 300 "$work/body")"
  spec_id[$project]="$(jq -er .primary_artifact_id "$work/body")" ||
    fail fixture "create the issue of $project" "its answer names no spec: $(head -c 300 "$work/body")"
  wait_for_version "${spec_id[$project]}" 1 "read version 1 of ${issue_key[$project]}'s spec"
done

api_status="$(curl -sS --max-time 30 -o "$work/body" -w '%{http_code}' -H "@$work/auth" \
  --form-string name=data.json --form "file=@$work/files/data.json;type=application/json" \
  --form-string "actor=$actor" "$baseline_url/api/v1/issues/${issue_key[SFE]}/artifacts")" ||
  api_status="curl failed"
want 201 "upload data.json to ${issue_key[SFE]} through the upload route"
data_id="$(jq -er 'select(.artifact.kind == "file") | .artifact.id' "$work/body")" ||
  fail fixture "upload data.json as a file" "the upload made no file: $(head -c 300 "$work/body")"
readonly data_id

# -at, for replay-fetch, falls between each spec's version 1 and its version 2.
sleep 2
at="$(instant)"
readonly at
sleep 2

for project in "${projects[@]}"; do
  api POST "/api/v1/artifacts/${spec_id[$project]}/edits" "$(jq -cn --arg m "$second_text" \
    --argjson a "$actor" '{ops: [{op: "insert", after: "end", markdown: $m}], actor: $a}')"
  want 200 "write version 2 of ${issue_key[$project]}'s spec through the edit route"
  wait_for_version "${spec_id[$project]}" 2 "read version 2 of ${issue_key[$project]}'s spec"
done

# The one direct write: version 1 of each of the three specs becomes the row a file-to-document
# conversion leaves, the columns a file version's insert writes.
for project in "${stored[@]}"; do
  updated="$(baseline_psql "$baseline_database_url" -At \
    -v id="${spec_id[$project]}" -v mime="${stored_mime[$project]}" \
    -v hex="$(od -An -v -tx1 "$work/files/$project" | tr -d ' \n')" \
    -v size="$(wc -c <"$work/files/$project")" \
    -v sha="$(sha256sum <"$work/files/$project" | cut -d' ' -f1)" <<'SQL'
update artifact_versions
   set markdown = null, content = decode(:'hex', 'hex'), mime = :'mime', size = :'size'::int, sha256 = :'sha'
 where artifact_id = :'id'::uuid and number = 1;
SQL
  )" || fail fixture "write version 1 of ${issue_key[$project]}'s spec as a stored file" "$updated"
  [[ "$updated" == "UPDATE 1" ]] ||
    fail fixture "write version 1 of ${issue_key[$project]}'s spec as a stored file" "$updated"
done
printf "fixture: the one direct write: version 1 of the specs of %s, %s and %s given the row a file-to-document conversion leaves (no markdown; the file's content, mime, size and sha256), by an UPDATE in this run's database %s\n" \
  "${issue_key[SFJ]}" "${issue_key[SFZ]}" "${issue_key[SFB]}" "$baseline_database_url"

sleep 1
window_end="$(instant)"
readonly window_end
sleep 1
later="$(instant)"
readonly later
to="$(date -u -d '+1 minute' +%Y-%m-%dT%H:%M:%SZ)"
readonly to

# read_version ID N: GET the version, its headers in $work/headers and its body in $work/body.
read_version() {
  api_status="$(curl -sS --max-time 30 -H "@$work/auth" -D "$work/headers" -o "$work/body" \
    -w '%{http_code}' "$baseline_url/api/v1/artifacts/$1/versions/$2")" || api_status="curl failed"
}
# header NAME: the last response's NAME line, or nothing.
header() { tr -d '\r' <"$work/headers" | grep -i "^$1:" | tail -n 1 || true; }

# stored_file_answer WHAT MIME FILE: the last read answered FILE's bytes as an attachment of MIME.
stored_file_answer() {
  want 200 "$1"
  local disposition type
  disposition="$(header Content-Disposition)"
  type="$(header Content-Type)"
  if [[ ! "$disposition" =~ ^[Cc]ontent-[Dd]isposition:\ attachment ]] ||
    [[ "$type" != *"$2"* ]] || ! cmp -s "$work/body" "$3"; then
    fail fixture "$1" "want the stored bytes as an attachment of $2: $type, $disposition"
  fi
  printf 'fixture: %s answers %s, %s, the stored bytes\n' "$1" "$type" "$disposition"
}
# document_answer WHAT FILTER: the last read answered JSON holding FILTER, with no
# Content-Disposition.
document_answer() {
  want 200 "$1"
  local disposition
  disposition="$(header Content-Disposition)"
  if [[ -n "$disposition" ]] ||
    ! jq -e --arg second "$second_text" "$2" "$work/body" >/dev/null 2>&1; then
    fail fixture "$1" "want JSON with no Content-Disposition: $disposition $(head -c 300 "$work/body")"
  fi
  printf 'fixture: %s answers %s with no Content-Disposition, its markdown %s\n' "$1" \
    "$(header Content-Type)" "$(jq -c '.markdown | .[0:60]' "$work/body")"
}

printf 'fixture: server %s, database %s\n' "$baseline_url" "$baseline_database_url"
printf 'fixture: -at %s, -until %s; -at %s, -until %s; --from %s --to %s\n' \
  "$at" "$window_end" "$window_end" "$later" "$from" "$to"
for project in "${stored[@]}"; do
  read_version "${spec_id[$project]}" 1
  stored_file_answer "version 1 of ${issue_key[$project]}'s spec ${spec_id[$project]}, the direct write (${case_of[$project]})" \
    "${stored_mime[$project]}" "$work/files/$project"
done
read_version "$data_id" 1
stored_file_answer "version 1 of data.json $data_id, uploaded to ${issue_key[SFE]} as a file (data-json)" \
  application/json "$work/files/data.json"
read_version "${spec_id[SFE]}" 1
document_answer "version 1 of ${issue_key[SFE]}'s spec ${spec_id[SFE]} (empty-markdown)" '.markdown == ""'
for project in "${projects[@]}"; do
  read_version "${spec_id[$project]}" 2
  document_answer "version 2 of ${issue_key[$project]}'s spec ${spec_id[$project]} (version-2)" \
    '.markdown | type == "string" and contains($second)'
  jq -j .markdown "$work/body" >"$work/files/$project-v2.md"
done

# --- The readers ---------------------------------------------------------------------------------
# reader COMMAND...: COMMAND in this run's directory, with nothing of this shell's environment but
# PATH, and this server's URL, this run's token file and a HOME and TMPDIR of the run's own.
reader() {
  (cd "$work" && timeout 300 env -i PATH="$PATH" HOME="$work/home" TMPDIR="$work/tmp" \
    BUN_RUNTIME_TRANSPILER_CACHE_PATH=0 DISPATCH_URL="$baseline_url" \
    DISPATCH_TOKEN_FILE="$work/token" "$@")
}

# run_into DIR COMMAND...: runs COMMAND, its stdout, stderr and exit status into DIR.
run_into() {
  local dir="$1" rc=0
  shift
  mkdir -p "$dir"
  "$@" >"$dir/out" 2>"$dir/err" || rc=$?
  printf '%s\n' "$rc" >"$dir/status"
}

readonly census="$tree/scripts/dispatch/display-read-census.ts"
project_flags=()
for project in "${projects[@]}"; do
  project_flags+=(--project "$project")
done
run_into "$work/census" reader bun "$census" --fetch-only "${project_flags[@]}" \
  --corpus "$work/census/corpus.jsonl" --work "$work/census/work"
printf '%s\n' "$file_text" >"$work/census/file-text.md"
run_into "$work/census/guard" reader bun "$census" --check-no-stored-text "$work/census/file-text.md" \
  --corpus "$work/census/corpus.jsonl" --work "$work/census/work"

for project in "${projects[@]}"; do
  run_into "$work/replay/at-version-1/$project" reader "$work/bin/loadgen" replay-fetch \
    -project "$project" -at "$at" -until "$window_end" -out "$work/replay/at-version-1/$project/bundle"
  run_into "$work/replay/at-version-2/$project" reader "$work/bin/loadgen" replay-fetch \
    -project "$project" -at "$window_end" -until "$later" -out "$work/replay/at-version-2/$project/bundle"
done

approval_reads=()
for project in "${stored[@]}"; do
  approval_reads+=("${case_of[$project]}=${spec_id[$project]}@1")
done
approval_reads+=("data-json=$data_id@1" "empty-markdown=${spec_id[SFE]}@1")
for project in "${projects[@]}"; do
  approval_reads+=("version-2-$project=${spec_id[$project]}@2")
done
run_into "$work/approval" reader bun "$here/stored-file-versions-approval.ts" "${approval_reads[@]}"

cat >"$work/export-read.sh" <<'EXPORT'
# One read of version EXPORT_VERSION of the document EXPORT_ID into EXPORT_FILE, as both exports
# make it: lib/dispatch-export.sh sourced under `set -euo pipefail`, dispatch_export_open called,
# and an issue's summary naming the document as its spec_artifact.
set -euo pipefail
. "$EXPORT_LIB"
dispatch_export_open stored-file-versions
mkdir "$workdir/issues"
jq -n --arg id "$EXPORT_ID" '{spec_artifact: $id}' >"$workdir/issues/KEY-1.json"
markdown KEY-1 "$EXPORT_VERSION" "$EXPORT_FILE"
EXPORT
# export_read NAME ID N: version N of ID through the export's markdown, into
# $work/export/NAME/version, where a stale file waits that a refused read must not leave.
export_read() {
  local dir="$work/export/$1"
  mkdir -p "$dir"
  printf 'A stale file at this path, which a read that refuses must not leave.\n' >"$dir/version"
  run_into "$dir" reader EXPORT_LIB="$tree/packages/envoy/scripts/lib/dispatch-export.sh" \
    EXPORT_ID="$2" EXPORT_VERSION="$3" EXPORT_FILE="$dir/version" bash "$work/export-read.sh"
}
for project in "${stored[@]}"; do
  export_read "${case_of[$project]}" "${spec_id[$project]}" 1
done
export_read data-json "$data_id" 1
export_read empty-markdown "${spec_id[SFE]}" 1
for project in "${projects[@]}"; do
  export_read "version-2-$project" "${spec_id[$project]}" 2
done
for project in SFJ SFE; do
  run_into "$work/export/near-copy-$project" reader bash "$tree/packages/envoy/scripts/near-copy-replay.sh" \
    "$project" "$work/export/near-copy-$project/export.jsonl" --from "$from" --to "$to"
done

for project in "${projects[@]}"; do
  mkdir -p "$work/count/$project"
  cp "$tree/docs/research/internet-of-cognition/coordination/count.py" "$work/count/$project/count.py"
  jq -n --arg from "$from" --arg to "$to" --arg project "$project" \
    '{from: $from, to: $to, project: $project}' >"$work/count/$project/window.json"
  run_into "$work/count/$project" reader python3 "$work/count/$project/count.py"
done

# --- The cases -----------------------------------------------------------------------------------
# found: what the last case's check read, which its FAIL line names.
found=""
cases=0
failed=0
# verdict READER CASE WHAT CHECK...: runs CHECK and prints the case's line.
verdict() {
  local reader_name="$1" case_name="$2" what="$3"
  shift 3
  found=""
  cases=$((cases + 1))
  if "$@"; then
    printf 'PASS: %s %s: %s\n' "$reader_name" "$case_name" "$what"
  else
    failed=$((failed + 1))
    printf 'FAIL: %s %s: %s: %s\n' "$reader_name" "$case_name" "$what" "${found:0:800}"
  fi
}
status_of() { cat "$1/status" 2>/dev/null || printf 'none'; }
# last_lines FILE: FILE's last two lines, on one line.
last_lines() { tail -n 2 "$1" 2>/dev/null | tr '\n' ' '; }

# census_version PROJECT N FILTER: the census ran, and its corpus's last record of version N of
# PROJECT's spec holds FILTER, where $second is that spec's version 2.
census_version() {
  local record
  record="$(jq -cs --arg u "version/${spec_id[$1]}/$2" '[.[] | select(.unit == $u)] | last' \
    "$work/census/corpus.jsonl" 2>/dev/null)" || record=null
  found="--fetch-only exit $(status_of "$work/census"), version $2 of ${issue_key[$1]}'s spec: $record"
  [[ "$(status_of "$work/census")" == 0 ]] &&
    jq -e --rawfile second "$work/files/$1-v2.md" "$3" <<<"$record" >/dev/null 2>&1
}
census_version_2() {
  local project
  for project in "${projects[@]}"; do
    census_version "$project" 2 \
      '.served == "markdown" and .error == null and [.texts[].markdown] == [$second]' || return 1
  done
}
census_guard() {
  local dir="$work/census/guard"
  found="exit $(status_of "$dir"): $(last_lines "$dir/out") $(last_lines "$dir/err")"
  [[ "$(status_of "$dir")" == 0 ]] && grep -q ': no stored text$' "$dir/out"
}

# replay_found DIR PROJECT: what the replay-fetch run in DIR left of PROJECT's spec.
replay_found() {
  local id="${spec_id[$2]}" text=absent cached=absent counts
  [[ ! -e "$1/bundle/docs/$id.md" ]] || text="$(head -c 200 "$1/bundle/docs/$id.md" | jq -Rsc .)"
  [[ ! -e "$1/bundle/raw/versions/$id/1.unreadable" ]] ||
    cached="$(jq -Rsc . "$1/bundle/raw/versions/$id/1.unreadable")"
  counts="$(jq -c '.counts | {docs_unreadable, docs_fell_back}' "$1/bundle/bundle.meta.json" 2>/dev/null)" ||
    counts=none
  found="exit $(status_of "$1"), docs/$id.md $text, raw/versions/$id/1.unreadable $cached, counts $counts, stderr: $(last_lines "$1/err")"
}
replay_stored() {
  local dir="$work/replay/at-version-1/$1" id="${spec_id[$1]}"
  replay_found "$dir" "$1"
  [[ "$(status_of "$dir")" == 0 && ! -e "$dir/bundle/docs/$id.md" ]] &&
    [[ "$(cat "$dir/bundle/raw/versions/$id/1.unreadable" 2>/dev/null)" == attachment ]] &&
    jq -e '.counts.docs_unreadable == 1' "$dir/bundle/bundle.meta.json" >/dev/null 2>&1
}
replay_empty() {
  local dir="$work/replay/at-version-1/SFE" id="${spec_id[SFE]}"
  replay_found "$dir" SFE
  [[ "$(status_of "$dir")" == 0 && -f "$dir/bundle/docs/$id.md" && ! -s "$dir/bundle/docs/$id.md" ]] &&
    jq -e '.counts.docs_unreadable == 0' "$dir/bundle/bundle.meta.json" >/dev/null 2>&1
}
replay_version_2() {
  local project dir
  for project in "${projects[@]}"; do
    dir="$work/replay/at-version-2/$project"
    replay_found "$dir" "$project"
    if [[ "$(status_of "$dir")" != 0 ]] ||
      ! cmp -s "$dir/bundle/docs/${spec_id[$project]}.md" "$work/files/$project-v2.md" ||
      ! jq -e '.counts.docs_unreadable == 0 and .counts.docs_fell_back == 0' \
        "$dir/bundle/bundle.meta.json" >/dev/null 2>&1; then
      return 1
    fi
  done
}

# approval_case NAME FILTER [JQ-OPTION...]: the reader's line for NAME holds FILTER.
approval_case() {
  local name="$1" filter="$2" line
  shift 2
  line="$(jq -c --arg n "$name" 'select(.name == $n)' "$work/approval/out" 2>/dev/null | tail -n 1)" ||
    line=""
  found="exit $(status_of "$work/approval"), ${line:-no line for $name}, stderr: $(last_lines "$work/approval/err")"
  [[ -n "$line" ]] && jq -e "$@" "$filter" <<<"$line" >/dev/null 2>&1
}
approval_stored() {
  approval_case "$1" '.complete == false and .markdown == null and .refusal == $refusal' \
    --arg refusal "GET /api/v1/artifacts/$2/versions/1 answered a stored file's bytes (Content-Disposition: attachment), not a document version"
}
approval_version_2() {
  local project
  for project in "${projects[@]}"; do
    approval_case "version-2-$project" '.complete == true and .markdown == $second and .refusal == null' \
      --rawfile second "$work/files/$project-v2.md" || return 1
  done
}

# export_found DIR FILE: what the export run in DIR left.
export_found() {
  local written=absent
  [[ ! -e "$1/$2" ]] || written="$(head -c 200 "$1/$2" | jq -Rsc .)"
  found="exit $(status_of "$1"), $2 $written, stderr: $(last_lines "$1/err")"
}
# stored_line ID: the line the export stops on for version 1 of ID.
stored_line() {
  printf "GET /artifacts/%s/versions/1 answered 200 with a stored file's bytes (Content-Disposition: attachment), not JSON" "$1"
}
# export_refused DIR FILE ID: the export run in DIR stopped on version 1 of ID naming the stored
# file, and left no FILE.
export_refused() {
  export_found "$1" "$2"
  [[ "$(status_of "$1")" != 0 && ! -e "$1/$2" ]] && grep -qxF -- "$(stored_line "$3")" "$1/err"
}
export_empty() {
  local dir="$work/export/empty-markdown"
  export_found "$dir" version
  [[ "$(status_of "$dir")" == 0 && -f "$dir/version" && ! -s "$dir/version" ]]
}
export_version_2() {
  local project dir
  for project in "${projects[@]}"; do
    dir="$work/export/version-2-$project"
    export_found "$dir" version
    if [[ "$(status_of "$dir")" != 0 ]] || ! cmp -s "$dir/version" "$work/files/$project-v2.md"; then
      return 1
    fi
  done
}
export_near_copy_empty() {
  local dir="$work/export/near-copy-SFE"
  export_found "$dir" export.jsonl
  [[ "$(status_of "$dir")" == 0 ]] &&
    jq -se --rawfile second "$work/files/SFE-v2.md" \
      '[.[] | select(.record == "issue") | .spec_versions | map({number, markdown})]
         == [[{number: 1, markdown: ""}, {number: 2, markdown: $second}]]' \
      "$dir/export.jsonl" >/dev/null 2>&1
}

# count_case PROJECT FILTER: the count over PROJECT's window ended, and its artifact_versions
# holds FILTER.
count_case() {
  local dir="$work/count/$1" line
  line="$(jq -c '.artifact_versions | {document_versions, reads}' "$dir/out" 2>/dev/null)" || line=none
  found="exit $(status_of "$dir"), artifact_versions $line, stderr: $(last_lines "$dir/err")"
  [[ "$(status_of "$dir")" == 0 ]] && jq -e ".artifact_versions | $2" "$dir/out" >/dev/null 2>&1
}

for project in "${stored[@]}"; do
  verdict census "${case_of[$project]}" \
    "version 1 of ${issue_key[$project]}'s spec is recorded as served a file, with no text and no failed read" \
    census_version "$project" 1 '.served == "file" and .texts == [] and .error == null'
done
verdict census empty-markdown \
  "version 1 of ${issue_key[SFE]}'s spec, a real empty version, is read as Markdown and adds no text" \
  census_version SFE 1 '.served == "markdown" and .texts == [] and .error == null'
verdict census version-2 "version 2 of each spec is read as its Markdown" census_version_2
verdict census guard "--check-no-stored-text finds no paragraph of the stored JSON file in the corpus" \
  census_guard

for project in "${stored[@]}"; do
  verdict replay "${case_of[$project]}" \
    "with -at before version 2 the run ends, docs/ holds no text of ${issue_key[$project]}'s spec, version 1 is cached as unreadable for an attachment, and docs_unreadable is 1" \
    replay_stored "$project"
done
verdict replay empty-markdown \
  "with -at before version 2 the run ends and docs/ holds ${issue_key[SFE]}'s spec as an empty text" \
  replay_empty
verdict replay version-2 "with -at after version 2 each run ends and docs/ holds that version's Markdown" \
  replay_version_2

for project in "${stored[@]}"; do
  verdict approval "${case_of[$project]}" \
    "the case of version 1 of ${issue_key[$project]}'s spec is incomplete, with no markdown and the stored file named" \
    approval_stored "${case_of[$project]}" "${spec_id[$project]}"
done
verdict approval data-json \
  "the case of version 1 of data.json is incomplete, with no markdown and the stored file named" \
  approval_stored data-json "$data_id"
verdict approval empty-markdown \
  "the case of version 1 of ${issue_key[SFE]}'s spec is complete, its markdown \"\"" \
  approval_case empty-markdown '.complete == true and .markdown == "" and .refusal == null'
verdict approval version-2 "the case of version 2 of each spec is complete, with that version's Markdown" \
  approval_version_2

for project in "${stored[@]}"; do
  verdict export "${case_of[$project]}" \
    "markdown stops on version 1 of ${issue_key[$project]}'s spec naming the stored file, and leaves no file" \
    export_refused "$work/export/${case_of[$project]}" version "${spec_id[$project]}"
done
verdict export data-json "markdown stops on version 1 of data.json naming the stored file, and leaves no file" \
  export_refused "$work/export/data-json" version "$data_id"
verdict export empty-markdown "markdown writes version 1 of ${issue_key[SFE]}'s spec as an empty file" \
  export_empty
verdict export version-2 "markdown writes version 2 of each spec as its Markdown" export_version_2
verdict export near-copy \
  "near-copy-replay.sh SFJ stops on version 1 of ${issue_key[SFJ]}'s spec naming the stored file, and writes no export" \
  export_refused "$work/export/near-copy-SFJ" export.jsonl "${spec_id[SFJ]}"
verdict export near-copy-empty \
  "near-copy-replay.sh SFE exports ${issue_key[SFE]}'s spec's version 1 as \"\" and its version 2 as its Markdown" \
  export_near_copy_empty

for project in "${stored[@]}"; do
  verdict count "${case_of[$project]}" \
    "the count over $project's window ends, and reads version 2 of ${issue_key[$project]}'s spec beside no previous version: reads holds previous_unreadable and no read_beside_previous" \
    count_case "$project" \
    '.document_versions >= 1 and .reads.read_beside_previous == null and .reads.previous_unreadable >= 1'
done
verdict count empty-markdown \
  "the count over SFE's window ends, and reads version 2 of ${issue_key[SFE]}'s spec beside its empty version 1" \
  count_case SFE \
  '.document_versions >= 1 and .reads.read_beside_previous >= 1 and .reads.previous_unreadable == null and .reads.version_unreadable == null'

printf 'stored-file-versions: %d cases, %d failed\n' "$cases" "$failed"
[[ -z "${EVIDENCE_DIR:-}" ]] || printf 'evidence: %s\n' "$work"
[[ "$failed" == 0 ]] || exit 1
