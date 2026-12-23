#!/usr/bin/env bash
set -euo pipefail

: "${DISPATCH_RUM_APPLICATION_ID:?set DISPATCH_RUM_APPLICATION_ID to the RUM application id}"
FROM=${FROM:-7d}
TO=${TO:-now}
MIN_VIEWS=${MIN_VIEWS:-20}
ISSUES=${ISSUES:-}
here=$(cd "$(dirname "$0")" && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

app="@application.id:$DISPATCH_RUM_APPLICATION_ID"

aggregate() {
  pup rum aggregate --no-agent --from "$FROM" --to "$TO" --limit 200 \
    --query "$1" --group-by "$2" --compute "$3" >"$work/$4.json"
}

bun "$here/page-reads-verdict.ts" queries --application "$DISPATCH_RUM_APPLICATION_ID" --issues "$ISSUES" \
  >"$work/queries.tsv"
while IFS=$'\t' read -r name query group_by compute; do
  aggregate "$query" "$group_by" "$compute" "$name"
done <"$work/queries.tsv"

aggregate "@type:view $app" "@view.name" \
  "percentile(@view.interaction_to_next_paint,90),percentile(@view.cumulative_layout_shift,75)" vitals
jq -r '.data.buckets[] | "page-reads-rum route=\(.by["@view.name"]) inp_p90_ns=\(.computes.c0) cls_p75=\(.computes.c1)"' \
  "$work/vitals.json"
aggregate "@type:resource @resource.type:fetch $app -@resource.url_path_group:*github*" \
  "@resource.url_path_group" \
  "count,median(@resource.size),percentile(@resource.size,90),max(@resource.size)" reads
jq -r '.data.buckets[] | "page-reads-rum read=\(.by["@resource.url_path_group"]) count=\(.computes.c0) size_p50=\(.computes.c1) size_p90=\(.computes.c2) size_max=\(.computes.c3)"' \
  "$work/reads.json"
status=0
bun "$here/page-reads-verdict.ts" judge --answers "$work" --issues "$ISSUES" \
  --min-views "$MIN_VIEWS" || status=$?
exit "$status"
