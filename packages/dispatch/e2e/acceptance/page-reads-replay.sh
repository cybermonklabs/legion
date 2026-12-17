#!/usr/bin/env bash
# Replays each view's first-load reads against a running Dispatch, production included, with GET
# only and the `Dispatch-Trees: 1` header the web app sends, one request at a time, and prints the
# decoded bytes of each read and of each view: a view's total sums every answer, a repeated path
# each time, as the page's first-load record does (web/src/lib/first-load.ts).
#
# READS_DIR holds one request list per view, `<view>.json`: a JSON array of
# `{ "method": "GET", "path": ... }`, each path naming the issue as `{key}`, its project as
# `{project}` and a document of the issue as `{artifact:<slug>}`, which this reads from the issue
# read of ISSUE. The lab's page-load rows (INFRA-5939's task `t-measure-lab`) write these lists.
# Only a path under `/api/` or `/auth/` is sent: any other is refused before the request, since it
# names nothing of Dispatch's and could move the request, and its bearer, to another host.
#
# Inputs: ISSUE, PROJECT and READS_DIR (required). DISPATCH_PROXY_SOCKET, which `dispatch proxy
# --socket <path> -- <this script>` sets, or DISPATCH_URL with DISPATCH_TOKEN_FILE (the bearer is
# read from the file and never printed). `--shape` also prints each read's item count and the
# UTF-8 bytes of its text fields. `--har <file>` also writes every answer it read, as it was
# answered, into a HAR at <file>, which the production render serves: name a file under the run's
# own TMPDIR, and delete it when the run ends. The other answers stay in a temporary directory
# deleted on exit.
#
# A view is FAIL once the answers it read pass 2,000,000 bytes, else UNKNOWN when its list is
# empty or not a JSON array, a request was refused, or an answer was not 200, else PASS.
# Exit 0: every view PASS. 1: a view FAIL. 2: nothing was read. 3: a view UNKNOWN.
set -euo pipefail

: "${ISSUE:?set ISSUE to the issue key}"
: "${PROJECT:?set PROJECT to the project key}"
: "${READS_DIR:?set READS_DIR to the directory of the request lists}"
shape=false
har=""
while (($# > 0)); do
  case "$1" in
    --shape) shape=true ;;
    --har)
      har=${2:?--har names the file to write}
      shift
      ;;
    *)
      echo "page-reads-replay: unknown option $1" >&2
      exit 64
      ;;
  esac
  shift
done
BOUND=2000000
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

fetch() { # path out -> prints the HTTP status
  if [[ -n "${DISPATCH_PROXY_SOCKET:-}" ]]; then
    curl -sS --compressed --unix-socket "$DISPATCH_PROXY_SOCKET" -H 'Dispatch-Trees: 1' \
      -o "$2" -w '%{http_code}' "http://dispatch$1"
  else
    : "${DISPATCH_URL:?set DISPATCH_URL, or run under dispatch proxy}"
    : "${DISPATCH_TOKEN_FILE:?set DISPATCH_TOKEN_FILE to the file of the bearer}"
    curl -sS --compressed -H 'Dispatch-Trees: 1' \
      -H @<(printf 'Authorization: Bearer %s' "$(<"$DISPATCH_TOKEN_FILE")") \
      -o "$2" -w '%{http_code}' "${DISPATCH_URL%/}$1"
  fi
}

# The issue's documents by slug, for `{artifact:<slug>}`.
[[ "$(fetch "/api/v1/issues/$ISSUE" "$work/issue.json")" == 200 ]] || {
  echo "page-reads-replay UNKNOWN: the issue read of $ISSUE did not answer 200"
  exit 2
}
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
  if ! jq -c 'if type == "array" then .[] else error("not a JSON array") end' "$list" \
    >"$work/requests.jsonl" 2>"$work/list.err"; then
    echo "UNKNOWN view=$view: the list cannot be read: $(head -c 200 "$work/list.err")"
    unknown=true
  else
    mapfile -t requests <"$work/requests.jsonl"
    if ((${#requests[@]} == 0)); then
      echo "UNKNOWN view=$view: the list names no request"
      unknown=true
    fi
  fi
  index=0
  for request in "${requests[@]}"; do
    index=$((index + 1))
    method=$(jq -r '.method // "GET"' <<<"$request")
    path=$(jq -r '.path // ""' <<<"$request")
    path=${path//\{key\}/$ISSUE}
    path=${path//\{project\}/$PROJECT}
    if [[ ! "$path" =~ ^/(api|auth)/ ]]; then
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
    status=$(fetch "$path" "$out")
    bytes=$(wc -c <"$out" | tr -d ' ')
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
    if [[ -n "$har" ]]; then
      jq -n -c --arg path "$path" --rawfile body "$out" --argjson bytes "$bytes" '{
        startedDateTime: (now | todate), time: 0, cache: {}, timings: {send: 0, wait: 0, receive: 0},
        request: {method: "GET", url: ("http://dispatch" + $path), httpVersion: "HTTP/1.1",
          headers: [], queryString: [], cookies: [], headersSize: -1, bodySize: 0},
        response: {status: 200, statusText: "OK", httpVersion: "HTTP/1.1",
          headers: [{name: "Content-Type", value: "application/json"}], cookies: [],
          content: {size: $bytes, mimeType: "application/json", text: $body},
          redirectURL: "", headersSize: -1, bodySize: $bytes}}' >>"$work/har.jsonl"
    fi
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
if [[ -n "$har" && -s "$work/har.jsonl" ]]; then
  jq -s '{log: {version: "1.2", creator: {name: "page-reads-replay", version: "1"}, entries: .}}' \
    "$work/har.jsonl" >"$har"
fi
if ((read_total == 0)); then
  echo "page-reads-replay UNKNOWN: nothing was read (no request list in $READS_DIR, or no answer)"
  exit 2
fi
if $failed; then exit 1; fi
if $unknown_view; then exit 3; fi
exit 0
