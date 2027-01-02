#!/usr/bin/env bash
set -euo pipefail
set +x

usage() {
  cat >&2 <<'USAGE'
Usage: DISPATCH_URL=http://127.0.0.1:8777 DISPATCH_TOKEN=e2e-token [PROJECT=CORE] block-coverage.sh
       (DISPATCH_TOKEN_FILE=<file holding the bearer> in place of DISPATCH_TOKEN)
USAGE
}

# shellcheck source-path=SCRIPTDIR source=lib.sh
. "$(dirname "${BASH_SOURCE[0]}")/lib.sh"
require_env DISPATCH_URL
require_commands curl jq
read_bearer

# shellcheck disable=SC2031 # the DISPATCH_URL `cli` exports is its own; this one is the caller's
readonly base="${DISPATCH_URL%/}"

work_dir
trap 'rm -rf "$work"' EXIT

q() { jq -rn --arg v "$1" '$v|@uri'; }

get() {
  local status
  status="$(curl -sS -o "$2" -w '%{http_code}' -H @- "$base$1" 2>"$work/curl" < <(bearer))" ||
    status="curl failed: $(<"$work/curl")"
  if [[ "$status" != 200 ]]; then
    printf 'GET %s: HTTP %s: %s\n' "$1" "$status" "$(head -c 600 "$2" 2>/dev/null)" >&2
    exit 1
  fi
}

documents_of() {
  jq -r '.[] | select(.kind == "doc") |
    "\(.id) " + (if .issue_key != null and .primary then "dispatch://\(.issue_key)/spec"
      elif .issue_key != null then "dispatch://\(.issue_key)/artifact/\(.slug)"
      elif .project != null then "dispatch://\(.project)/artifact/\(.slug)"
      else "dispatch://agent/\(.session_id)/artifact/\(.slug)" end)' "$1" >>"$work/documents"
}

: >"$work/documents"
if [[ -n "${PROJECT:-}" ]]; then
  printf '%s\n' "$PROJECT" >"$work/projects"
else
  : >"$work/projects"
  while
    get "/api/v2/projects?limit=200&offset=$(wc -l <"$work/projects")" "$work/body"
    jq -r '.items[].key' "$work/body" >>"$work/projects"
    jq -e --argjson rows "$(wc -l <"$work/projects")" '(.items | length) > 0 and $rows < .total' \
      "$work/body" >/dev/null
  do :; done
  jq -e --argjson rows "$(wc -l <"$work/projects")" '.total == $rows' "$work/body" >/dev/null || {
    printf 'GET /api/v2/projects: its pages do not hold every project\n' >&2
    exit 1
  }
fi
while read -r project; do
  get "/api/v1/projects/$(q "$project")/artifacts" "$work/body"
  documents_of "$work/body"
  get "/api/v1/issues?project=$(q "$project")" "$work/body"
  jq -r '.[].key' "$work/body" >"$work/issues"
  while read -r issue; do
    get "/api/v1/issues/$(q "$issue")/artifacts" "$work/body"
    documents_of "$work/body"
  done <"$work/issues"
done <"$work/projects"

sort -u "$work/documents" -o "$work/documents"
documents=0
not_indexed=()
while read -r id ref; do
  documents=$((documents + 1))
  get "/api/v1/artifacts/$id/blocks" "$work/body"
  blocks="$(jq 'length' "$work/body")"
  get "/api/v1/references?to=$(q "$ref")&kind=part_of" "$work/body"
  parts="$(jq '[.edges[] | select(.kind == "part_of")] | length' "$work/body")"
  if ((blocks > 0 && parts == 0)); then
    not_indexed+=("$ref")
  fi
done <"$work/documents"

printf 'documents=%d indexed=%d not_indexed=%d\n' \
  "$documents" "$((documents - ${#not_indexed[@]}))" "${#not_indexed[@]}"
if ((${#not_indexed[@]} > 0)); then
  printf '%s\n' "${not_indexed[@]}"
fi
