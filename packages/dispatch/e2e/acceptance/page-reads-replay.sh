#!/usr/bin/env bash
set -euo pipefail
set +x
# shellcheck source-path=SCRIPTDIR source=lib.sh
. "$(dirname "${BASH_SOURCE[0]}")/lib.sh"
usage() {
  printf 'usage: ISSUE=KEY PROJECT=KEY READS_DIR=DIR [DISPATCH_URL=URL DISPATCH_TOKEN_FILE=FILE] %s [--shape]\n' \
    "$(basename "$0")" >&2
}
require_env ISSUE PROJECT READS_DIR
require_commands curl jq
shape=false
[[ "${1:-}" == "--shape" ]] && shape=true
BOUND=2000000
readonly max_time_s=60
work_dir
trap 'rm -rf "$work"' EXIT
if [[ -z "${DISPATCH_PROXY_SOCKET:-}" ]]; then
  require_env DISPATCH_URL
  read_bearer
  printf 'Authorization: Bearer %s\n' "$token" >"$work/auth"
  unset token
fi

replay_get() {
  local -a headers=()
  [[ "$3" == false ]] || headers=(-H 'Dispatch-Trees: 1')
  if [[ -n "${DISPATCH_PROXY_SOCKET:-}" ]]; then
    fetch "$2" "http://dispatch$1" --unix-socket "$DISPATCH_PROXY_SOCKET" "${headers[@]}"
  else
    # shellcheck disable=SC2031 # DISPATCH_URL is the caller's; lib.sh's `cli` changes it in its own subshell
    fetch "$2" "${DISPATCH_URL%/}$1" -H "@$work/auth" "${headers[@]}"
  fi
}

# shellcheck disable=SC2153 # ISSUE is the caller's input, which require_env checked above
replay_get "/api/v1/issues/$ISSUE" "$work/issue.json" true
[[ "$code" == 200 ]] || cannot_measure "page-reads-replay UNKNOWN: the issue read of $ISSUE answered $code"
jq -r '(.artifacts // [])[] | "\(.slug)\t\(.id)"' "$work/issue.json" >"$work/artifacts.tsv"

TEXT_KEYS='["body","text","question","label","description","run","negative_control","reading","title","markdown"]'
read_total=0
failed=false
unknown_view=false
shopt -s nullglob
for list in "$READS_DIR"/*.json; do
  view=$(basename "$list" .json)
  total=0
  unknown=false
  requests=()
  if ! jq -r 'if type == "array" then .[] | [.method // "GET", .path // "",
      (if .trees == false then "false" else "true" end)] | @tsv
    else error("not a JSON array") end' "$list" >"$work/requests.tsv" 2>"$work/list.err"; then
    echo "UNKNOWN view=$view: the list cannot be read: $(head -c 200 "$work/list.err")"
    unknown=true
  else
    mapfile -t requests <"$work/requests.tsv"
    if ((${#requests[@]} == 0)); then
      echo "UNKNOWN view=$view: the list names no request"
      unknown=true
    fi
  fi
  index=0
  for request in "${requests[@]}"; do
    index=$((index + 1))
    IFS=$'\t' read -r method path trees <<<"$request"
    path=${path//\{key\}/$ISSUE}
    path=${path//\{project\}/$PROJECT}
    if [[ ! "$path" =~ ^/(api|auth)/ || "$path" == *..* || "$path" == *@* ]]; then
      echo "UNKNOWN $path refused: not a path under /api/ or /auth/"
      unknown=true
      continue
    fi
    seed_id=false
    [[ "$path" =~ [0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12} ]] && seed_id=true
    while [[ "$path" =~ \{artifact:([^}]+)\} ]]; do
      slug=${BASH_REMATCH[1]}
      id=$(awk -F'\t' -v slug="$slug" '$1 == slug { print $2; exit }' "$work/artifacts.tsv")
      [[ -n "$id" ]] || id="missing-$slug"
      path=${path//\{artifact:$slug\}/$id}
    done
    if [[ "$method" != GET || "$seed_id" == true || "$path" == *missing-* ]]; then
      echo "UNKNOWN $path"
      unknown=true
      continue
    fi
    out="$work/$view-$index.json"
    replay_get "$path" "$out" "$trees"
    status=$code
    bytes=$(wc -c <"$out" 2>/dev/null | tr -d ' ')
    bytes=${bytes:-0}
    if [[ "$status" != 200 ]]; then
      echo "UNKNOWN $path status=$status"
      unknown=true
      continue
    fi
    total=$((total + bytes))
    read_total=$((read_total + 1))
    line="page-reads-replay view=$view read=$path bytes=$bytes"
    if $shape; then
      items=$(jq 'if type == "array" then length elif (.items | type) == "array" then (.items | length) else 1 end' "$out")
      text=$(jq --argjson keys "$TEXT_KEYS" '[.. | objects | to_entries[] | select(.key as $k | $keys | index($k)) | .value | strings | utf8bytelength] | add // 0' "$out")
      line+=" items=$items text_bytes=$text"
    fi
    echo "$line"
  done
  verdict=PASS
  if ((total > BOUND)); then
    verdict=FAIL
    failed=true
  elif $unknown; then
    verdict=UNKNOWN
    unknown_view=true
  fi
  echo "page-reads-replay view=$view total=$total verdict=$verdict"
done
if ((read_total == 0)); then
  echo "page-reads-replay UNKNOWN: nothing was read (no request list in $READS_DIR, or no answer)"
  exit 2
fi
if $failed; then exit 1; fi
if $unknown_view; then exit 3; fi
exit 0
