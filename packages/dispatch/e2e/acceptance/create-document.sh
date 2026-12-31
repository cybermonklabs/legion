#!/usr/bin/env bash

# shellcheck disable=SC2016 # the single-quoted jq filters name jq variables, not shell ones
set -euo pipefail
set +x

usage() {
  cat >&2 <<'USAGE'
Usage: DISPATCH_URL=http://127.0.0.1:8777 DISPATCH_TOKEN=e2e-token DISPATCH_DEFAULT_ASSIGNEE=alice create-document.sh
       (DISPATCH_TOKEN_FILE=<file holding the bearer> in place of DISPATCH_TOKEN;
       DISPATCH_DEFAULT_ASSIGNEE names a person who has signed in to that server)
USAGE
}

# shellcheck source-path=SCRIPTDIR source=lib.sh
. "$(dirname "${BASH_SOURCE[0]}")/lib.sh"
require_env DISPATCH_URL DISPATCH_DEFAULT_ASSIGNEE
require_commands bun curl jq
read_bearer

readonly base="${DISPATCH_URL%/}"
readonly project="MAKEDOC"
script_dir="$(cd -- "$(dirname -- "$0")" && pwd)"
readonly script_dir
readonly cli_entry="$script_dir/../../../envoy-client/bin/dispatch.ts"
bun_bin="$(command -v bun)"
readonly bun_bin
readonly saved_path="$PATH"
readonly saved_tmpdir="${TMPDIR:-}"
session="create-document-$(date +%s)-$$"
readonly session

umask 077
work="$(mktemp -d)"
readonly work
mkdir "$work/home" "$work/state"
printf 'Authorization: Bearer %s\n' "$token" >"$work/auth"

key=""
closed=0
count=0
cleanup() {
  local code=$?
  if [[ -n "$key" && "$closed" == 0 ]]; then
    cli issue-update --issue "$key" --status "done" \
      --reason "create-document.sh stopped before its last check; closing the issue it wrote." \
      >"$work/cleanup" 2>&1 ||
      printf 'create-document.sh: could not close %s: %s\n' "$key" "$(<"$work/cleanup")" >&2
  fi
  rm -rf -- "$work"
  exit "$code"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

pass() {
  count=$((count + 1))
  printf 'PASS: %s %s\n' "$1" "$2" >&2
}
fail() {
  printf 'FAIL: %s %s: %s\n' "$1" "$2" "$3" >&2
  exit 1
}

cli() {
  (
    set +x
    local name
    local -a exported
    mapfile -t exported < <(compgen -e)
    for name in "${exported[@]}"; do
      unset "$name" 2>/dev/null || true
    done
    export PATH="$saved_path" HOME="$work/home" DISPATCH_STATE_DIR="$work/state"
    if [[ -n "$saved_tmpdir" ]]; then
      export TMPDIR="$saved_tmpdir"
    fi
    export DISPATCH_HOST=omp DISPATCH_SESSION_ID="$session" DISPATCH_URL="$base"
    export DISPATCH_TOKEN="$token"
    exec "$bun_bin" "$cli_entry" "$@"
  )
}

run() {
  local section="$1" what="$2"
  shift 2
  cli "$@" >"$work/out" 2>&1 || fail "$section" "$what" "dispatch $1 exited $?: $(<"$work/out")"
}

refused() {
  local section="$1" what="$2"
  shift 2
  if cli "$@" >"$work/out" 2>&1; then
    fail "$section" "$what" "dispatch $1 took it: $(<"$work/out")"
  fi
}

q() { jq -rn --arg v "$1" '$v|@uri'; }

send() {
  local -a data=()
  [[ $# -lt 3 ]] || data=(-H 'Content-Type: application/json' --data-binary "$3")
  status="$(curl -sS -X "$1" -o "$work/body" -w '%{http_code}' -H "@$work/auth" "${data[@]}" \
    "$base$2" 2>"$work/curl")" || status="curl failed: $(<"$work/curl")"
}

get() { send GET "$1"; }
body() { head -c 600 "$work/body"; }

want_status() {
  [[ "$status" == "$1" ]] || fail "$2" "$3" "HTTP $status, want $1: $(body)"
}

want_json() {
  local section="$1" what="$2" want="$3" got
  shift 3
  got="$(jq -cS "$@" "$work/body" 2>&1)" || fail "$section" "$what" "jq: $got; body: $(body)"
  [[ "$got" == "$want" ]] || fail "$section" "$what" "got $got, want $want"
}

document_listed() {
  local line listing=0
  while IFS= read -r line; do
    if [[ "$line" == "Documents:" ]]; then
      listing=1
      continue
    fi
    ((listing)) || continue
    [[ "$line" == "- "* ]] || return 1
    [[ "$line" != "$1" ]] || return 0
  done <"$work/out"
  return 1
}

send POST "/api/v1/projects" "$(jq -cn --arg k "$project" --arg s "$session" \
  --arg a "$DISPATCH_DEFAULT_ASSIGNEE" \
  '{key: $k, name: "Documents made from a name", default_assignee: $a, actor: {kind: "session", id: $s}}')"
case "$status" in
  201 | 409) ;;
  *) fail setup "create the project $project" "HTTP $status: $(body)" ;;
esac
printf 'A document made from its name alone is written in afterwards.\n' >"$work/spec.md"
run setup "create the issue" issue --project "$project" --title "Make a document from its name" \
  --spec-file "$work/spec.md" --force
[[ "$(<"$work/out")" =~ Created\ ([A-Z][A-Z0-9]*-[0-9]+): ]] ||
  fail setup "create the issue" "no issue key in: $(<"$work/out")"
key="${BASH_REMATCH[1]}"
printf 'create-document.sh: writing in %s of %s\n' "$key" "$project" >&2

run 1 "dispatch artifact --name \"Launch notes\" with neither flag" \
  artifact --issue "$key" --name "Launch notes"
pass 1 "dispatch artifact --issue $key --name \"Launch notes\" exits zero"

[[ "$(<"$work/out")" =~ (dispatch://[^\);[:space:]]+)\) ]] ||
  fail 2 "the line carries the document's reference" "no reference in: $(<"$work/out")"
made_ref="${BASH_REMATCH[1]}"
[[ "$made_ref" == "dispatch://$key/artifact/launch-notes" ]] ||
  fail 2 "the reference addresses the new document" "got $made_ref"
grep -qF \
  "Made Launch notes as an empty document (artifact slug launch-notes; $made_ref). Write in it with dispatch doc-edit." \
  "$work/out" || fail 2 "the line says the document was made" "$(<"$work/out")"
if grep -qF 'Uploaded Launch notes' "$work/out"; then
  fail 2 "the line says made, not uploaded" "$(<"$work/out")"
fi
pass 2 "the line says Launch notes was made as an empty document, naming $made_ref"

get "/api/v1/references?to=$(q "$made_ref")"
want_status 200 3 "read $made_ref"
doc_id="$(jq -er '.node.id' "$work/body")" || fail 3 "read $made_ref" "no node id: $(body)"
get "/api/v2/artifacts/$doc_id"
want_status 200 3 "read the document"
want_json 3 "the document is a doc holding one version" '["Launch notes","doc",1]' \
  '[.name, .kind, .version_count]'
get "/api/v2/artifacts/$doc_id?include=text"
want_status 200 3 "read the document's text"
want_json 3 "the document's markdown is empty" '""' '.markdown'
pass 3 "$made_ref reads back one version whose markdown is empty"

run 4 "dispatch read --issue $key" read --issue "$key"
document_listed "- launch-notes (Launch notes, doc)" ||
  fail 4 "the read lists the document under Documents:" "$(<"$work/out")"
pass 4 "dispatch read --issue $key lists launch-notes under Documents:"

run 5 "dispatch doc-edit into the empty document" doc-edit --issue "$key" --artifact launch-notes \
  --ops-json '[{"op":"insert","after":"end","markdown":"The first line."}]'
[[ "$(<"$work/out")" =~ Applied\ [0-9]+\ ops\ \(version\ ([0-9]+)\) ]] ||
  fail 5 "the edit reports the version it wrote" "no version in: $(<"$work/out")"
written_version="${BASH_REMATCH[1]}"
pass 5 "dispatch doc-edit wrote a line into launch-notes (version $written_version)"

get "/api/v2/issues/$key/artifacts?slug=launch-notes&include=text"
only_document 6 "read launch-notes after the edit" launch-notes
want_json 6 "the edited document holds the line" '"The first line."' '.markdown | rtrimstr("\n")'
pass 6 "the line written into launch-notes reads back"

refused 7 "a second create under the name Launch notes" artifact --issue "$key" --name "Launch notes"
grep -qF 'names artifact launch-notes (Launch notes), which exists' "$work/out" ||
  fail 7 "the refusal names the document holding the title" "$(<"$work/out")"
get "/api/v2/issues/$key/artifacts?slug=launch-notes&include=text"
only_document 7 "read launch-notes after the refusal" launch-notes
want_json 7 "the refused create wrote nothing" '"The first line."' '.markdown | rtrimstr("\n")'
pass 7 "a second create under Launch notes is refused, naming the document that holds the title"

refused 7b "a forced second create under the name Launch notes" artifact --issue "$key" --name "Launch notes" --force
grep -qF 'a write with no content makes no document and writes no version' "$work/out" ||
  fail 7b "the forced refusal names the create's own rule" "$(<"$work/out")"
get "/api/v2/issues/$key/artifacts?slug=launch-notes&include=text"
only_document 7b "read launch-notes after the forced refusal" launch-notes
want_json 7b "the forced create wrote nothing" '"The first line."' '.markdown | rtrimstr("\n")'
pass 7b "force does not empty a document: a content-free create under a held name is refused with it too"

refused 8 "a create named rows.jsonl with no content" artifact --issue "$key" --name rows.jsonl
grep -qF '"rows.jsonl" is not a Markdown name' "$work/out" ||
  fail 8 "the refusal names the Markdown-name rule" "$(<"$work/out")"
get "/api/v2/issues/$key/artifacts?slug=rows-jsonl"
want_status 200 8 "read rows.jsonl after the refusal"
want_json 8 "the refused create made no rows.jsonl" '[]' '.items'
pass 8 "--name rows.jsonl with no content is refused by the Markdown-name rule, sending nothing"

printf '# From a file\n\nA line stored from a file.\n' >"$work/from-file.md"
run 9 "dispatch artifact --path" artifact --issue "$key" --name "from-file.md" \
  --path "$work/from-file.md"
grep -qF 'Uploaded from-file.md as version 1, a document (kind doc; artifact slug from-file-md;' "$work/out" ||
  fail 9 "the file create reports its version" "$(<"$work/out")"
get "/api/v2/issues/$key/artifacts?slug=from-file-md&include=text"
only_document 9 "read from-file.md" from-file-md
want_json 9 "the file's text is stored" '"# From a file\n\nA line stored from a file."' \
  '.markdown | rtrimstr("\n")'
run 9 "dispatch artifact --content" artifact --issue "$key" --name "inline.md" \
  --content '# Inline

A line stored from the command line.
'
grep -qF 'Uploaded inline.md as version 1, a document (kind doc; artifact slug inline-md;' "$work/out" ||
  fail 9 "the content create reports its version" "$(<"$work/out")"
get "/api/v2/issues/$key/artifacts?slug=inline-md&include=text"
only_document 9 "read inline.md" inline-md
want_json 9 "the inline content is stored" '"# Inline\n\nA line stored from the command line."' \
  '.markdown | rtrimstr("\n")'
pass 9 "--path and --content each still make a document"

run close "close $key" issue-update --issue "$key" --status "done" \
  --reason "create-document.sh passed every check against this issue."
closed=1
printf 'create-document.sh: %s is done\n' "$key" >&2

printf 'all %d assertions passed\n' "$count"
