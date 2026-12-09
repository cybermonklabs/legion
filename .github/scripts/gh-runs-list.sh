#!/usr/bin/env bash
# gh_runs_list, the whole list of the workflow runs that a filtered query of GitHub's runs list
# selects, or a refusal: for the scripts beside this file that decide from what such a list leaves
# out (ci-pull-request-runs.sh and ci-replacement-family.sh).
#
# GitHub lists at most 1000 runs for one query that filters a workflow's runs by actor, branch,
# check_suite_id, created, event, head_sha or status (REST API, "List workflow runs for a
# workflow"). Past them its pages are empty, while each page's total_count still counts every run
# the query selects. A list read page by page alone can then lack an older run and still look
# whole, so every page's total_count is read here, and a list counts as whole only when its pages
# agree on one total_count, that count is below 1000, and they list that many distinct runs.
#
# Sourced after gh-read.sh, never run: every query goes through its gh_read, and its times are
# written with its _gh_read_utc.
#
# gh_runs_list [--since <time>] [--jq <filter>] <route> [<gh api argument>]...: prints each run
# that the runs route <route> (its query string, or the -f fields among the arguments, holding the
# filters and per_page) selects, through the jq <filter> (`.`, the whole run, where none is given),
# one compact JSON value a line, each run once, newest window first. --since <time>, an RFC 3339
# UTC time, keeps the runs created at or after it. The route must hold no `created` filter of its
# own: this helper sets created on every query but the first, where no --since is given. Each query
# is `gh api --paginate -X GET <route> <argument>... [-f created=<window>]`.
#
# The first query is the caller's own, so a list below 1000 runs costs the one read it always did.
# Where a query counts 1000 runs or more, the runs it lists are its newest, and their oldest and
# newest creation times split it:
#   - the runs created from the oldest of them to the end of the query's window (the newest of them
#     where the window has no end), a window bisected again while it counts 1000 or more and spans
#     more than one second;
#   - and the runs created before the oldest of them, from the window's start, read the same way.
# A window of one second that counts 1000 or more, and a query whose 1000 newest runs share one
# second, can never be listed whole, so the list is refused. So is a first query with no end whose
# windows together list fewer distinct runs than it counted: a run newer than those it listed.
# Each refusal prints one `gh-runs-list.sh:` line on stderr, naming the query and why.
#
# It returns 0 with the list printed; gh_read's status where GitHub refused a read at every
# attempt (1, or 75 past a time limit); 1 where a list cannot be read whole; 2 on a usage error.
# Nothing is printed on stdout but a whole list.

# The most runs GitHub lists for one filtered query.
_GH_RUNS_CAP=1000

gh_runs_list() {
  local since='' filter=. dir status=0
  while [ "$#" -ge 2 ] && { [ "$1" = --since ] || [ "$1" = --jq ]; }; do
    if [ "$1" = --since ]; then since=$2; else filter=$2; fi
    shift 2
  done
  if [ "$#" -lt 1 ] || [ "$1" = --since ] || [ "$1" = --jq ] || [ -z "$filter" ]; then
    echo "gh-runs-list.sh: usage: gh_runs_list [--since <time>] [--jq <filter>] <route> [<gh api argument>]..." >&2
    return 2
  fi
  if [ -n "$since" ] && ! since=$(jq -rn --arg time "$since" '$time | fromdateiso8601 | floor'); then
    echo "gh-runs-list.sh: --since takes an RFC 3339 UTC time, as 2026-12-05T20:02:49Z" >&2
    return 2
  fi
  dir=$(mktemp -d) || return 1
  : > "$dir/rows"
  _gh_runs_span "$dir" "$filter" "$since" '' "$@" || status=$?
  if [ "$status" -eq 0 ]; then
    jq -c -n 'reduce inputs as $run ({seen: {}, rows: []};
        ($run.id | tostring) as $id | if .seen[$id] then . else .seen[$id] = true | .rows += [$run.row] end)
      | .rows[]' "$dir/rows" || status=1
  fi
  rm -rf "$dir"
  return "$status"
}

# _gh_runs_span <dir> <filter> <lower> <upper> <route> [<gh api argument>]...: appends to
# <dir>/rows, one {id, row} a line, every run created in [<lower>, <upper>) (epoch seconds; an
# empty bound leaves that side open) that the route selects, or fails, saying why.
_gh_runs_span() {
  local dir=$1 filter=$2 lower=$3 upper=$4 route=$5 created='' query pages facts kind total distinct oldest newest top mid
  shift 5
  local args=("$@")
  if [ -n "$lower" ] && [ -n "$upper" ]; then
    created="$(_gh_read_utc "$lower")..$(_gh_read_utc $((upper - 1)))"
  elif [ -n "$lower" ]; then
    created=">=$(_gh_read_utc "$lower")"
  elif [ -n "$upper" ]; then
    created="<=$(_gh_read_utc $((upper - 1)))"
  fi
  [ -z "$created" ] || args+=(-f "created=$created")
  query="$route${created:+ created $created}"
  pages=$(gh_read gh api --paginate -X GET "$route" "${args[@]}" \
    --jq "{total_count, workflow_runs: [.workflow_runs[] | {id, created_at, row: ($filter)}]}") || return
  # One line: listed <count> <distinct>; capped <count> <distinct> <oldest> <newest>, the creation
  # times in epoch seconds; or why the pages cannot be read.
  if ! facts=$(jq -rs --argjson cap "$_GH_RUNS_CAP" '
      def whole: type == "number" and . >= 0 and . == floor;
      if length == 0 or any(.[]; (.total_count | whole | not) or (.workflow_runs | type) != "array") then "unreadable"
      elif any(.[].workflow_runs[]; .id | type != "number") then "unreadable"
      elif (map(.total_count) | unique | length) != 1 then "disagree"
      else .[0].total_count as $total | ([.[].workflow_runs[].id] | unique | length) as $distinct
        | if $total < $cap then "listed\t\($total)\t\($distinct)"
          else (try [.[].workflow_runs[].created_at | fromdateiso8601 | floor] catch []) as $times
            | if $times == [] then "untimed\t\($total)"
              else "capped\t\($total)\t\($distinct)\t\($times | min)\t\($times | max)" end
          end
      end' <<<"$pages"); then
    facts=unreadable
  fi
  IFS=$'\t' read -r kind total distinct oldest newest <<<"$facts"
  case $kind in
    listed)
      if [ "$distinct" -ne "$total" ]; then
        echo "gh-runs-list.sh: GitHub counts $total runs for $query, and its pages list $distinct distinct runs, so the list is not whole" >&2
        return 1
      fi
      jq -c '.workflow_runs[] | {id, row}' <<<"$pages" >> "$dir/rows" || return 1
      return 0
      ;;
    capped) ;;
    disagree)
      echo "gh-runs-list.sh: the pages of $query disagree on total_count, so the list is not whole" >&2
      return 1
      ;;
    untimed)
      echo "gh-runs-list.sh: GitHub counts $total runs for $query, at least the $_GH_RUNS_CAP it lists for one query, and the runs it listed carry no creation time to split it by" >&2
      return 1
      ;;
    *)
      echo "gh-runs-list.sh: the answer to $query is no list of runs with a total_count, so the list is not whole" >&2
      return 1
      ;;
  esac
  if { [ -n "$lower" ] && [ "$oldest" -lt "$lower" ]; } || { [ -n "$upper" ] && [ "$newest" -ge "$upper" ]; }; then
    echo "gh-runs-list.sh: GitHub lists for $query a run created outside that window, so the list is not whole" >&2
    return 1
  fi
  if [ "$oldest" -eq "$newest" ]; then
    echo "gh-runs-list.sh: GitHub counts $total runs for $query, and the newest it lists were all created at $(_gh_read_utc "$oldest"): one second holds more runs than one query lists, so the list cannot be read whole" >&2
    return 1
  fi
  if [ -n "$lower" ] && [ -n "$upper" ]; then
    if [ $((upper - lower)) -le 1 ]; then
      echo "gh-runs-list.sh: GitHub counts $total runs for $query, created in one second, and lists at most $_GH_RUNS_CAP for one query, so the list cannot be read whole" >&2
      return 1
    fi
    mid=$((lower + (upper - lower) / 2))
    _gh_runs_span "$dir" "$filter" "$mid" "$upper" "$route" "$@" || return
    _gh_runs_span "$dir" "$filter" "$lower" "$mid" "$route" "$@" || return
    return 0
  fi
  top=${upper:-$((newest + 1))}
  _gh_runs_span "$dir" "$filter" "$oldest" "$top" "$route" "$@" || return
  if [ -z "$lower" ] || [ "$lower" -lt "$oldest" ]; then
    _gh_runs_span "$dir" "$filter" "$lower" "$oldest" "$route" "$@" || return
  fi
  if [ -z "$upper" ]; then
    distinct=$(jq -n '[inputs | .id] | unique | length' "$dir/rows") || return 1
    if [ "$distinct" -lt "$total" ]; then
      echo "gh-runs-list.sh: GitHub counts $total runs for $query, and its windows up to $(_gh_read_utc "$newest") list $distinct distinct runs, so a run newer than those it listed is missing" >&2
      return 1
    fi
  fi
}
