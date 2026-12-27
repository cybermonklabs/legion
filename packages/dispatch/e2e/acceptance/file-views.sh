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
require_commands cmp curl cut date grep jq sed tr
read_bearer

# shellcheck disable=SC2034 # lib.sh's close_issue names the driver in its refusal line
readonly driver=file-views.sh
readonly base="${DISPATCH_URL%/}"
# shellcheck disable=SC2153 # PROJECT is the caller's input, checked by name above
readonly project="$PROJECT"
readonly keep="${KEEP:-0}"
readonly recorder="${RECORDER:-http://127.0.0.2:9}"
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
  "$(jq -cn --arg p "$project" --arg t "$title" --argjson a "$(actor)" \
    '{project: $p, title: $t, spec: "# File views acceptance\n", actor: $a}')"
[[ "$status" == 2?? ]] || fail setup "create the issue" "HTTP $status: $(body)"
key="$(jq -er .key "$work/body")" || fail setup "create the issue" "no key in: $(body)"
spec_id="$(jq -er .primary_artifact_id "$work/body")" || fail setup "create the issue" "no spec id in: $(body)"
pass setup "created $key in $project"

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
  if [[ "$name" == dashboard.html ]]; then page_id="$id"; fi
  pass "$check" "uploaded $name as $type"

  status="$(curl -sS -o "$work/read" -w '%{http_code}' -H "@$work/auth" \
    "$base/api/v1/artifacts/$(q "$id")/versions/1" 2>"$work/curl")" || status="curl failed: $(<"$work/curl")"
  want_status 200 "$check" "read $name back"
  cmp -s "$upload" "$work/read" || fail "$check" "read $name back" "its bytes differ from the upload's"
  pass "$check" "read $name back byte for byte"
  printf 'PAGE %s %s/issues/%s/artifacts/%s\n' "$name" "$base" "$key" "$slug"
done 3<"$fixtures/types.tsv"

[[ -n "${page_id:-}" ]] || fail c-page-headers "frame answer" "types.tsv has no dashboard.html"
page_address="$base/api/v2/artifacts/$(q "$page_id")/versions/1/page"
status="$(curl -sS -D "$work/headers" -o "$work/page" -w '%{http_code}' -H "@$work/auth" \
  -H 'Sec-Fetch-Dest: iframe' "$page_address" 2>"$work/curl")" ||
  fail c-page-headers "frame answer" "curl: $(<"$work/curl")"
[[ "$status" == 200 ]] || fail c-page-headers "frame answer" "HTTP $status"
tr -d '\r' <"$work/headers" >"$work/headers-clean"
grep -Eiq '^content-disposition:[[:space:]]*inline[[:space:]]*$' "$work/headers-clean" ||
  fail c-page-headers "frame answer" "Content-Disposition is not inline"
policy="$(grep -Ei '^content-security-policy:' "$work/headers-clean" | cut -d: -f2-)" ||
  fail c-page-headers "frame answer" "Content-Security-Policy is missing"
printf '%s\n' "$policy" | tr ';' '\n' | sed -E 's/^[[:space:]]+//; s/[[:space:]]+$//' >"$work/policy"
[[ "$(grep -Eic '^sandbox([[:space:]]|$)' "$work/policy")" == 1 ]] &&
  grep -Eiq '^sandbox[[:space:]]+allow-scripts$' "$work/policy" ||
  fail c-page-headers "frame answer" "sandbox is not allow-scripts alone"
[[ "$(grep -Eic '^frame-ancestors([[:space:]]|$)' "$work/policy")" == 1 ]] &&
  grep -Eiq "^frame-ancestors[[:space:]]+'self'$" "$work/policy" ||
  fail c-page-headers "frame answer" "frame-ancestors is not 'self'"
pass c-page-headers "frame answer"

status="$(curl -sS -D "$work/headers" -o "$work/page" -w '%{http_code}' -H "@$work/auth" \
  "$page_address" 2>"$work/curl")" || fail c-page-headers "tab answer" "curl: $(<"$work/curl")"
[[ "$status" == 200 ]] || fail c-page-headers "tab answer" "HTTP $status"
tr -d '\r' <"$work/headers" >"$work/headers-clean"
grep -Eiq '^content-disposition:[[:space:]]*attachment;' "$work/headers-clean" ||
  fail c-page-headers "tab answer" "Content-Disposition is not attachment"
pass c-page-headers "tab answer"

status="$(curl -sS -o "$work/body" -w '%{http_code}' -H "@$work/auth" \
  -H 'Sec-Fetch-Dest: iframe' \
  "$base/api/v2/artifacts/$(q "$spec_id")/versions/1/page" 2>"$work/curl")" ||
  fail c-page-headers "document refused" "curl: $(<"$work/curl")"
[[ "$status" == 415 ]] && jq -e '.code == "NOT_A_PAGE"' "$work/body" >/dev/null ||
  fail c-page-headers "document refused" "HTTP $status: $(body)"
pass c-page-headers "document refused"

if [[ "$keep" == 1 ]]; then
  printf 'KEPT %s: KEEP=1 leaves it open; close it when its pages are read\n' "$key"
fi
