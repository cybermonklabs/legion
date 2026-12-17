#!/usr/bin/env bash
# Replays each view's first-load reads against a running Dispatch, production included, with GET
# only and the `Dispatch-Trees: 1` header the web app sends, one request at a time, and prints the
# decoded bytes of each read and of each view: a view's total sums every answer, a repeated path
# each time, as the page's first-load record does (web/src/lib/first-load.ts).
#
# The request lists are the lab's (`test-results/page-reads/<view>.json`, e2e/page-reads.ts): a
# JSON array of `{ "method": "GET", "path": ... }`, each path naming the seed's issue as `{key}`,
# its project as `{project}` and a document of the issue as `{artifact:<slug>}`, which this reads
# from the issue read of ISSUE.
#
# Inputs: ISSUE, PROJECT and READS_DIR (required). DISPATCH_PROXY_SOCKET, which `dispatch proxy
# --socket <path> -- <this script>` sets, or DISPATCH_URL with DISPATCH_TOKEN_FILE (the bearer is
# read from the file and never printed). `--shape` also prints each read's item count and the
# UTF-8 bytes of its text fields. Answers stay in a temporary directory deleted on exit.
#
# Exit 0: every view at most 2,000,000 bytes. 1: a view over it. 2: nothing was read.
set -euo pipefail

: "${ISSUE:?set ISSUE to the issue key}"
: "${PROJECT:?set PROJECT to the project key}"
: "${READS_DIR:?set READS_DIR to the directory of the lab request lists}"
shape=false
[[ "${1:-}" == "--shape" ]] && shape=true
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
exit_status=0
shopt -s nullglob
for list in "$READS_DIR"/*.json; do
  view=$(basename "$list" .json)
  total=0
  unknown=0
  index=0
  while IFS= read -r request; do
    index=$((index + 1))
    method=$(jq -r '.method // "GET"' <<<"$request")
    path=$(jq -r '.path' <<<"$request")
    path=${path//\{key\}/$ISSUE}
    path=${path//\{project\}/$PROJECT}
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
      unknown=1
      continue
    fi
    out="$work/$view-$index.json"
    status=$(fetch "$path" "$out")
    bytes=$(wc -c <"$out" | tr -d ' ')
    if [[ "$status" != 200 ]]; then
      echo "UNKNOWN $path status=$status"
      unknown=1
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
  done < <(jq -c '.[]' "$list")
  verdict=PASS
  if ((unknown == 1)); then
    verdict=UNKNOWN
  elif ((total > BOUND)); then
    verdict=FAIL
    exit_status=1
  fi
  echo "page-reads-replay view=$view total=$total verdict=$verdict"
done
if ((read_total == 0)); then
  echo "page-reads-replay UNKNOWN: nothing was read (no request list in $READS_DIR, or no answer)"
  exit 2
fi
exit "$exit_status"
