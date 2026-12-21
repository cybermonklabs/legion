#!/usr/bin/env bash
# Uploads each file of e2e/fixtures/file-kinds/ to a new issue of a running Dispatch, as an agent,
# under the type types.tsv declares for it, reads each one back through its version address byte
# for byte, and prints the address of each file's page, so a person opens on that server each view
# of an uploaded file (INFRA-3895).
#
# Inputs: DISPATCH_URL (the server), DISPATCH_TOKEN or DISPATCH_TOKEN_FILE (an agent bearer, read
# here and never printed), PROJECT (an existing project key), and optionally KEEP and RECORDER.
# The script writes one issue in PROJECT, `File views acceptance <UTC minute>`, and closes it on
# exit, also when a check fails, unless KEEP=1, which leaves it open for a person to read its pages.
# RECORDER is the address written in place of `__RECORDER__` in a fixture that holds it; such a
# fixture with RECORDER unset is a FAIL.
# Each passing check prints `PASS: <check> <what>` and each uploaded file `PAGE <name> <address>`;
# the first failing check prints `FAIL: <check> <what>: <observed>` and the script exits 1. The
# check is the id of INFRA-3895's verification.md that types.tsv names for the file.
#
# Every check is `cmd || fail …`, never part of an `&&` list: under `set -e` a failing command
# anywhere but last in such a list does not stop the script.

# shellcheck disable=SC2016 # the single-quoted jq filters name jq variables, not shell ones
set -euo pipefail
set +x

usage() {
  cat >&2 <<'USAGE'
Usage: DISPATCH_URL=http://127.0.0.1:8777 DISPATCH_TOKEN=e2e-token PROJECT=CORE [KEEP=1] \
         [RECORDER=http://127.0.0.1:<port>] file-views.sh
       (DISPATCH_TOKEN_FILE=<file holding the bearer> in place of DISPATCH_TOKEN)
USAGE
}

# shellcheck source-path=SCRIPTDIR source=lib.sh
. "$(dirname "${BASH_SOURCE[0]}")/lib.sh"
require_env DISPATCH_URL PROJECT
require_commands cmp curl date jq sed
read_bearer

# shellcheck disable=SC2034 # lib.sh's close_issue names the driver in its refusal line
readonly driver=file-views.sh
readonly base="${DISPATCH_URL%/}"
# shellcheck disable=SC2153 # PROJECT is the caller's input, checked by name above
readonly project="$PROJECT"
readonly keep="${KEEP:-0}"
readonly recorder="${RECORDER-}"
session="file-views-$(date +%s)-$$"
readonly session
fixtures="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../fixtures/file-kinds" && pwd)"
readonly fixtures

work_dir
printf 'Authorization: Bearer %s\n' "$token" >"$work/auth"

key=""
cleanup() {
  local code=$?
  if [[ -n "$key" && "$keep" != 1 ]]; then
    close_issue "$key"
  fi
  rm -rf "$work"
  exit "$code"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

title="File views acceptance $(date -u +%Y-%m-%dT%H:%MZ)"
send POST /api/v1/issues \
  "$(jq -cn --arg p "$project" --arg t "$title" --argjson a "$(actor)" '{project: $p, title: $t, actor: $a}')"
[[ "$status" == 2?? ]] || fail setup "create the issue" "HTTP $status: $(body)"
key="$(jq -er .key "$work/body")" || fail setup "create the issue" "no key in: $(body)"
pass setup "created $key in $project"

# Each line of types.tsv is `<name>\t<declared type>\t<check id>`.
while IFS=$'\t' read -r name type check <&3; do
  [[ -n "$name" ]] || continue
  upload="$fixtures/$name"
  if grep -q __RECORDER__ "$upload"; then
    [[ -n "$recorder" ]] || fail "$check" "upload $name" "it holds __RECORDER__ and RECORDER is unset"
    upload="$work/$name"
    sed "s|__RECORDER__|$recorder|g" "$fixtures/$name" >"$upload"
  fi

  status="$(curl -sS -X POST -o "$work/body" -w '%{http_code}' -H "@$work/auth" \
    -F "name=$name" -F "actor=$(actor)" -F "file=@$upload;type=$type" \
    "$base/api/v1/issues/$key/artifacts" 2>"$work/curl")" || status="curl failed: $(<"$work/curl")"
  want_status 201 "$check" "upload $name as $type"
  id="$(jq -er .artifact.id "$work/body")" || fail "$check" "upload $name" "no artifact id in: $(body)"
  slug="$(jq -er .artifact.slug "$work/body")" || fail "$check" "upload $name" "no slug in: $(body)"
  pass "$check" "uploaded $name as $type"

  status="$(curl -sS -o "$work/read" -w '%{http_code}' -H "@$work/auth" \
    "$base/api/v1/artifacts/$(q "$id")/versions/1" 2>"$work/curl")" || status="curl failed: $(<"$work/curl")"
  want_status 200 "$check" "read $name back"
  cmp -s "$upload" "$work/read" || fail "$check" "read $name back" "its bytes differ from the upload's"
  pass "$check" "read $name back byte for byte"
  printf 'PAGE %s %s/issues/%s/artifacts/%s\n' "$name" "$base" "$key" "$slug"
done 3<"$fixtures/types.tsv"

if [[ "$keep" == 1 ]]; then
  printf 'KEPT %s: KEEP=1 leaves it open; close it when its pages are read\n' "$key"
fi
