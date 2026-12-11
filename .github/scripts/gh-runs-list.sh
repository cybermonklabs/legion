#!/usr/bin/env bash
# Source after gh-read.sh. A filtered Actions query lists at most 1000 runs even when
# total_count is larger. Split capped queries into creation-time windows, or refuse an
# incomplete list. Print nothing until every window is complete.
# gh_runs_list [--since <RFC3339 UTC>] [--jq <filter>] <route> [<gh api argument>...]
_GH_RUNS_CAP=1000

gh_runs_list() {
  local since='' filter=. dir status=0
  while [ "$#" -ge 2 ] && { [ "$1" = --since ] || [ "$1" = --jq ]; }; do
    if [ "$1" = --since ]; then since=$2; else filter=$2; fi
    shift 2
  done
  if [ "$#" -lt 1 ] || [ "$1" = --since ] || [ "$1" = --jq ] || [ -z "$filter" ]; then
    echo 'gh-runs-list.sh: usage: gh_runs_list [--since <time>] [--jq <filter>] <route> [<gh api argument>...]' >&2
    return 2
  fi
  if [ -n "$since" ] && ! since=$(jq -rn --arg time "$since" '$time | fromdateiso8601 | floor'); then
    echo 'gh-runs-list.sh: --since takes an RFC 3339 UTC time' >&2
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

# Append {id,row} records for [lower,upper), epoch seconds; an empty bound is open.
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
  if ! facts=$(jq -rs --argjson cap "$_GH_RUNS_CAP" '
      def whole: type == "number" and . >= 0 and . == floor;
      if length == 0 or any(.[]; (.total_count | whole | not) or (.workflow_runs | type) != "array") then "unreadable"
      elif any(.[].workflow_runs[]; (.id | type) != "number") then "unreadable"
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
      echo "gh-runs-list.sh: GitHub counts $total runs for $query but its capped list has no usable creation times" >&2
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
    echo "gh-runs-list.sh: GitHub counts $total runs for $query, and the newest it lists share one second, so the list cannot be read whole" >&2
    return 1
  fi
  if [ -n "$lower" ] && [ -n "$upper" ]; then
    if [ $((upper - lower)) -le 1 ]; then
      echo "gh-runs-list.sh: one second of $query holds $total runs, so the list cannot be read whole" >&2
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
      echo "gh-runs-list.sh: GitHub counts $total runs for $query, and its windows list $distinct, so a newer run is missing" >&2
      return 1
    fi
  fi
}
