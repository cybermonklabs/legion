#!/usr/bin/env bash
# Replays each view's first-load reads against a running Dispatch, production included, with GET
# only and the `Dispatch-Trees: 1` header the web app sends, one request at a time, and prints the
# decoded bytes of each read and of each view: a view's total sums every answer, a repeated path
# each time, as the page's first-load record does (web/src/lib/first-load.ts).
#
# READS_DIR holds one request list per view, `<view>.json`: a JSON array of
# `{ "method": "GET", "path": ..., "trees": false? }`, each path naming the issue as `{key}`, its
# project as `{project}` and a document of the issue as `{artifact:<slug>}`, which this reads from
# the issue read of ISSUE; a read with `"trees": false` is sent without `Dispatch-Trees`, as the
# page sends it. The lab's page-load rows (INFRA-5939's task `t-measure-lab`) write these lists.
# Only a path under `/api/` or `/auth/` with no `..` or `@` is sent: any other is refused before
# the request, since it names nothing of Dispatch's and could move the request, and its bearer,
# to another host.
#
# Inputs: ISSUE, PROJECT and READS_DIR (required). DISPATCH_PROXY_SOCKET, which `dispatch proxy
# --socket <path> -- <this script>` sets, or DISPATCH_URL with DISPATCH_TOKEN_FILE or
# DISPATCH_TOKEN (the bearer is never printed). `--shape` also prints each read's item count and
# the UTF-8 bytes of its text fields. Answers stay in a temporary directory deleted on exit. Each
# request gives up after 60 s.
#
# A view is FAIL once the answers it read pass 2,000,000 bytes, else UNKNOWN when its list is
# empty or not a JSON array, a request was refused, or an answer was not 200, else PASS.
# Exit 0: every view PASS. 1: a view FAIL. 2: nothing was read, or an input is missing (lib.sh).
# 3: a view UNKNOWN.
set -euo pipefail
# The bearer goes into a header file under the run's own directory and is never printed.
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

# replay_get PATH OUT TREES: one GET of PATH into OUT, with `Dispatch-Trees: 1` unless TREES is
# false; sets `code` (lib.sh's `fetch`).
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

# The issue's documents by slug, for `{artifact:<slug>}`.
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
  # One line per request: its method, its path, and whether it asks for display trees.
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
    # A path that still names one of the seed's ids, before the issue's own documents are put in,
    # or that names a document the issue lacks, reads nothing that this Dispatch holds.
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
  # What a view read already over the bound fails it, whatever it could not read.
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
