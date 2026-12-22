#!/usr/bin/env bash
# Reads the first-load records real people's browsers send to Datadog RUM (`dispatch.first-load`,
# web/src/lib/first-load.ts) and judges them with page-reads-verdict.ts: per view (each tab of
# today's issue page, and the Board with lanes off and on) and per named issue. The verdict names
# the aggregates to ask for, each grouped by one field that every record it reads carries, since
# Datadog leaves out of an aggregate each record that lacks a group-by field. It also prints RUM's
# own interaction to next paint (p90) and layout shift (p75) per route, and each read path's size
# from the fetch resources RUM records, which is the reading of a window before the record went
# live.
#
# Inputs: DISPATCH_RUM_APPLICATION_ID (required: the RUM application id, under the deployment
# setting's own name, which this public repository does
# not hold), FROM (default 7d), TO (default now), ISSUES (comma-separated keys), MIN_VIEWS
# (default 20). Needs `pup` signed in (`pup auth status`), `jq` and `bun`.
#
# Exit 0: every group held its bounds. 1: a group broke one. 2: no record matched. 3: a view or
# issue had no record, or fewer than MIN_VIEWS, so it is UNKNOWN.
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

aggregate() { # query group-by compute out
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
# Paths name ids; RUM's path group writes each id as `?`, one group per route. Dispatch's own
# reads alone: the GitHub proxy's are another page's.
aggregate "@type:resource @resource.type:fetch $app -@resource.url_path_group:*github*" \
  "@resource.url_path_group" \
  "count,median(@resource.size),percentile(@resource.size,90),max(@resource.size)" reads
jq -r '.data.buckets[] | "page-reads-rum read=\(.by["@resource.url_path_group"]) count=\(.computes.c0) size_p50=\(.computes.c1) size_p90=\(.computes.c2) size_max=\(.computes.c3)"' \
  "$work/reads.json"
status=0
bun "$here/page-reads-verdict.ts" judge --answers "$work" --issues "$ISSUES" \
  --min-views "$MIN_VIEWS" || status=$?
exit "$status"
