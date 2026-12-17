#!/usr/bin/env bash
# Reads the first-load records real people's browsers send to Datadog RUM (`dispatch.first-load`,
# web/src/lib/first-load.ts) and judges them with page-reads-verdict.ts: per view (issue tab, or
# the Board with lanes off or on) and per named issue. It also prints RUM's own interaction to next
# paint (p90) and layout shift (p75) per route, and each read path's size from the fetch resources
# RUM records, which is the reading of a window before the record went live.
#
# Inputs: RUM_APPLICATION (required: the RUM application id, which this public repository does
# not hold), FROM (default 7d), TO (default now), ISSUES (comma-separated keys), MIN_VIEWS
# (default 20). Needs `pup` signed in (`pup auth status`), `jq` and `bun`.
#
# Exit 0: every group held its bounds. 1: a group broke one. 2: no record matched.
set -euo pipefail

: "${RUM_APPLICATION:?set RUM_APPLICATION to the RUM application id}"
FROM=${FROM:-7d}
TO=${TO:-now}
MIN_VIEWS=${MIN_VIEWS:-20}
ISSUES=${ISSUES:-}
here=$(cd "$(dirname "$0")" && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

app="@application.id:$RUM_APPLICATION"
records="@type:action @action.target.name:dispatch.first-load $app"
# Datadog's percentiles are 75, 90, 95, 98 and 99; `median` is the 50th.
stats="count,median(@context.total_bytes),percentile(@context.total_bytes,90)"
stats+=",percentile(@context.total_bytes,99),max(@context.total_bytes),sum(@context.total_bytes)"
stats+=",sum(@context.refetch_bytes),percentile(@context.first_screen_ms,75)"
stats+=",percentile(@context.first_screen_ms,90),percentile(@context.first_screen_ms,99)"
over="@context.total_bytes:>2000000"
not_drawn="(@context.first_screen_missing:true OR @context.first_screen_ms:>15000)"

# Datadog builds at most 10,000 groups across a query's facets: three facets of at most 20 values
# each stay under it, and a query of one facet takes 200.
aggregate() { # query group-by compute out [limit]
  pup rum aggregate --no-agent --from "$FROM" --to "$TO" --limit "${5:-200}" \
    --query "$1" --group-by "$2" --compute "$3" >"$work/$4.json"
}

views_by="@context.view,@context.tab,@context.lanes"
aggregate "$records" "$views_by" "$stats" views 20
aggregate "$records $over" "$views_by" count views-over 20
aggregate "$records $not_drawn" "$views_by" count views-not-drawn 20
issue_terms=$(tr ',' '\n' <<<"$ISSUES" | sed '/^$/d' | paste -sd ' ' - | sed 's/ / OR /g')
if [[ -n "$issue_terms" ]]; then
  issue_scope="@context.view:issue @context.issue_key:($issue_terms)"
  aggregate "$records $issue_scope" "@context.issue_key" "$stats" issues
  aggregate "$records $issue_scope $over" "@context.issue_key" count issues-over
  aggregate "$records $issue_scope $not_drawn" "@context.issue_key" count issues-not-drawn
else
  for name in issues issues-over issues-not-drawn; do echo '{"data":{"buckets":[]}}' >"$work/$name.json"; done
fi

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
# Each group as page-reads-verdict.ts reads it: the stats of its bucket, its two counts, and a
# group of no views for each named issue RUM holds no record of.
jq -n \
  --slurpfile views "$work/views.json" --slurpfile views_over "$work/views-over.json" \
  --slurpfile views_not "$work/views-not-drawn.json" --slurpfile issues "$work/issues.json" \
  --slurpfile issues_over "$work/issues-over.json" --slurpfile issues_not "$work/issues-not-drawn.json" \
  --arg named "$ISSUES" '
  def key: [.by[]] | map(tostring) | join("|");
  def counts($answer): $answer[0].data.buckets | map({(key): .computes.c0}) | add // {};
  def group($bucket; $over; $not; $kind; $label): {
    group: $label, kind: $kind, views: $bucket.computes.c0,
    total_p50: $bucket.computes.c1, total_p90: $bucket.computes.c2,
    total_p99: $bucket.computes.c3, total_max: $bucket.computes.c4,
    total_sum: $bucket.computes.c5, refetch_sum: $bucket.computes.c6,
    first_screen_p75: $bucket.computes.c7, first_screen_p90: $bucket.computes.c8,
    first_screen_p99: $bucket.computes.c9,
    over: ($over[$bucket | key] // 0), not_drawn: ($not[$bucket | key] // 0)
  };
  (counts($views_over)) as $vo | (counts($views_not)) as $vn |
  (counts($issues_over)) as $io | (counts($issues_not)) as $in |
  [ $views[0].data.buckets[] |
      if .by["@context.view"] == "board"
      then group(.; $vo; $vn; "board"; "view=board lanes=\(.by["@context.lanes"])")
      else group(.; $vo; $vn; "issue-tab"; "view=issue tab=\(.by["@context.tab"])") end ]
  + [ $issues[0].data.buckets[] | group(.; $io; $in; "issue"; "issue=\(.by["@context.issue_key"])") ]
  + [ $named | split(",")[] | select(. != "") as $issue
      | select([$issues[0].data.buckets[] | .by["@context.issue_key"]] | index($issue) | not)
      | { group: "issue=\($issue)", kind: "issue", views: 0, total_p50: 0, total_p90: 0,
          total_p99: 0, total_max: 0, total_sum: 0, refetch_sum: 0, over: 0, not_drawn: 0,
          first_screen_p75: null, first_screen_p90: null, first_screen_p99: null } ]
  ' >"$work/groups.json"

status=0
bun "$here/page-reads-verdict.ts" --min-views "$MIN_VIEWS" <"$work/groups.json" || status=$?
exit "$status"
