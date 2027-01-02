#!/usr/bin/env bash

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
send POST /api/v2/issues \
  "$(jq -cn --arg p "$project" --arg t "$title" --argjson a "$(actor)" '{project: $p, title: $t, actor: $a}')"
[[ "$status" == 2?? ]] || fail setup "create the issue" "HTTP $status: $(body)"
key="$(jq -er .key "$work/body")" || fail setup "create the issue" "no key in: $(body)"
pass setup "created $key in $project"

while IFS=$'\t' read -r name type check <&3; do
  [[ -n "$name" ]] || continue
  upload="$fixtures/$name"
  if grep -q __RECORDER__ "$upload"; then
    [[ -n "$recorder" ]] || fail "$check" "upload $name" "it holds __RECORDER__ and RECORDER is unset"
    upload="$work/$name"
    sed "s|__RECORDER__|$recorder|g" "$fixtures/$name" >"$upload"
  fi

  status="$(curl -sS -X POST -o "$work/body" -w '%{http_code}' -H 'X-Dispatch-Test-Call: 1' -H @- \
    -F "name=$name" -F "actor=$(actor)" -F "file=@$upload;type=$type" \
    "$base/api/v1/issues/$key/artifacts" 2>"$work/curl" < <(bearer))" || status="curl failed: $(<"$work/curl")"
  want_status 201 "$check" "upload $name as $type"
  id="$(jq -er .artifact.id "$work/body")" || fail "$check" "upload $name" "no artifact id in: $(body)"
  slug="$(jq -er .artifact.slug "$work/body")" || fail "$check" "upload $name" "no slug in: $(body)"
  pass "$check" "uploaded $name as $type"

  status="$(curl -sS -o "$work/read" -w '%{http_code}' -H 'X-Dispatch-Test-Call: 1' -H @- \
    "$base/api/v2/artifacts/$(q "$id")/versions/1" 2>"$work/curl" < <(bearer))" || status="curl failed: $(<"$work/curl")"
  want_status 200 "$check" "read $name back"
  cmp -s "$upload" "$work/read" || fail "$check" "read $name back" "its bytes differ from the upload's"
  pass "$check" "read $name back byte for byte"
  printf 'PAGE %s %s/issues/%s/artifacts/%s\n' "$name" "$base" "$key" "$slug"
done 3<"$fixtures/types.tsv"

if [[ "$keep" == 1 ]]; then
  printf 'KEPT %s: KEEP=1 leaves it open; close it when its pages are read\n' "$key"
fi
