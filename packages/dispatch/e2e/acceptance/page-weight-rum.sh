#!/usr/bin/env bash
# Reads in production on which pages people's browsers fetched a named JavaScript file
# (dispatch://INFRA-5939, `t-page-weight`): after a change that stops a page fetching a file, this
# shows that real loads of that page stopped fetching it.
#
# It reads Dispatch's browser RUM with `pup rum aggregate`: the views of each view path group of
# VIEWS (`@view.url_path_group`, such as `/settings` or `/issues/?/spec`), and the JavaScript
# resource events of those views whose file name (the last part of `@resource.url_path`) matches
# the regular expression FILES, over FROM to TO.
#
# Inputs: DISPATCH_RUM_APPLICATION_ID (required, the deployment's own setting), FILES (required),
# VIEWS (required, a comma list), FROM (default 1d) and TO (default now), as `pup` reads them, and
# MIN_VIEWS (default 20). `--expect-none` asks that no matching event exist. FIXTURE, where set,
# names a directory whose saved answers the script reads in place of the network: `views.json`,
# and for the n-th group of VIEWS `resources-<n>.json` and, where a file matched, `matched-<n>.json`,
# each a `pup rum aggregate` answer. A file it lacks is a read that failed.
#
# Output: for each view group one line,
#   page-weight-rum view=<group> views=<n> events=<n> bytes=<sum> p90=<bytes> files=<name,...>
# where events, bytes and p90 are of the matching resource events, and files names each matching
# file with its hash. A group with fewer than MIN_VIEWS views prints `UNKNOWN <group>: <n> views`.
#
# Exit codes: 0 the read holds; 1 under --expect-none, a matching event exists; 2 the script cannot
# measure, printing UNKNOWN and why: an input unset, a read that failed or came back cut short (it
# warns, or holds as many groups as the read's limit, since RUM drops the rarest groups first and
# those are the stale files --expect-none looks for), no view in any group, or, under
# --expect-none, a group with fewer than MIN_VIEWS views, since a group the read barely saw cannot
# show that a file is gone. Exit 1 comes before exit 2.

set -euo pipefail
set +x

usage() {
  cat >&2 <<'USAGE'
Usage: DISPATCH_RUM_APPLICATION_ID=<id> FILES=<regular expression> VIEWS=<group[,...]> \
         [FROM=1d] [TO=now] [MIN_VIEWS=20] [FIXTURE=<dir>] page-weight-rum.sh [--expect-none]
USAGE
}

# unknown WHY: the script cannot measure (exit 2).
unknown() {
  printf 'UNKNOWN: %s\n' "$1"
  exit 2
}

expect_none=0
for arg in "$@"; do
  case "$arg" in
    --expect-none) expect_none=1 ;;
    *)
      usage
      unknown "the argument $arg is not one this script takes"
      ;;
  esac
done

app="${DISPATCH_RUM_APPLICATION_ID:-}"
files="${FILES:-}"
views="${VIEWS:-}"
from="${FROM:-1d}"
to="${TO:-now}"
min_views="${MIN_VIEWS:-20}"
[[ -n $app ]] || { usage; unknown "DISPATCH_RUM_APPLICATION_ID is unset"; }
[[ -n $files ]] || { usage; unknown "FILES is unset"; }
[[ -n $views ]] || { usage; unknown "VIEWS is unset"; }
[[ $min_views =~ ^[0-9]+$ ]] || unknown "MIN_VIEWS is not a count: $min_views"
jq -n --arg re "$files" '"" | test($re)' >/dev/null 2>&1 || unknown "FILES is not a regular expression jq reads: $files"

work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

# The view groups as a RUM query term: @view.url_path_group:("/a" OR "/b").
groups_json="$(jq -cn --arg v "$views" '$v | split(",") | map(select(. != ""))')"
group_term="@view.url_path_group:($(jq -rn --argjson g "$groups_json" '$g | map("\"" + . + "\"") | join(" OR ")'))"

# read_rum NAME QUERY GROUP_BY COMPUTE: one `pup rum aggregate` answer into $work/NAME.json, or
# exit 2 when the read failed or its answer was cut short.
read_rum() {
  local answer="$work/$1.json"
  if [[ -n ${FIXTURE:-} ]]; then
    cp "$FIXTURE/$1.json" "$answer" 2>/dev/null || unknown "the read $1: no $FIXTURE/$1.json"
  else
    pup rum aggregate --no-agent --output json --from "$from" --to "$to" --limit 10000 \
      --query "$2" --group-by "$3" --compute "$4" >"$answer" 2>"$work/pup" ||
      unknown "the read $1: pup rum aggregate failed: $(head -c 600 "$work/pup" | tr '\n' ' ')"
  fi
  jq -e '.meta.status == "done" and (.meta.page.after // null) == null and ((.meta.warnings // []) | length) == 0 and (.data.buckets | type) == "array" and (.data.buckets | length) < 10000' \
    "$answer" >/dev/null ||
    unknown "the read $1 came back unfinished or cut short"
}

# The views, by group, in one read: VIEWS names few groups.
read_rum views "@type:view @application.id:$app $group_term" "@view.url_path_group" count

total_views=0 events_seen=0 thin=0 index=0
while IFS= read -r group; do
  index=$((index + 1))
  n="$(jq -r --arg g "$group" '[.data.buckets[] | select(.by["@view.url_path_group"] == $g) | .computes.c0] | add // 0' "$work/views.json")"
  total_views=$((total_views + n))
  if ((n < min_views)); then
    printf 'UNKNOWN %s: %s views\n' "$group" "$n"
    thin=1
  fi
  # The group's JavaScript files, one read a group: RUM refuses an answer of more than 10,000
  # groups across its dimensions, and each deploy gives every file a new name.
  one_group="@view.url_path_group:\"$group\""
  read_rum "resources-$index" "@type:resource @resource.type:js @application.id:$app $one_group" \
    "@resource.url_path" count
  jq -r --arg re "$files" '.data.buckets[].by["@resource.url_path"] | select((split("/") | last) | test($re))' \
    "$work/resources-$index.json" | sort -u >"$work/matched-$index"
  events=0 bytes=0 p90=0 names=""
  if [[ -s $work/matched-$index ]]; then
    path_term="@resource.url_path:($(jq -Rrs 'split("\n") | map(select(. != "") | "\"" + . + "\"") | join(" OR ")' "$work/matched-$index"))"
    read_rum "matched-$index" "@type:resource @resource.type:js @application.id:$app $one_group $path_term" \
      "@view.url_path_group" "count,sum(@resource.size),percentile(@resource.size, 90)"
    read -r events bytes p90 < <(jq -r '
      if (.data.buckets | length) == 0 then "0 0 0"
      else .data.buckets[0].computes | "\(.c0) \(.c1 // 0 | floor) \(.c2 // 0 | floor)" end' "$work/matched-$index.json")
    names="$(sed 's#.*/##' "$work/matched-$index" | paste -sd, -)"
  fi
  events_seen=$((events_seen + events))
  printf 'page-weight-rum view=%s views=%s events=%s bytes=%s p90=%s files=%s\n' \
    "$group" "$n" "$events" "$bytes" "$p90" "${names:--}"
done < <(jq -r '.[]' <<<"$groups_json")

((expect_none && events_seen > 0)) && exit 1
((total_views > 0)) || unknown "no view of $views between $from and $to"
((expect_none && thin)) && unknown "a group has fewer than $min_views views, so it cannot show that no load fetched $files"
exit 0
