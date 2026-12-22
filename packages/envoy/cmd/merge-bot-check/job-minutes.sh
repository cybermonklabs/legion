#!/usr/bin/env bash
# Writes goal's job-minutes file (merge-bot-check goal --job-minutes-file) for --from and --days:
# for the window [from, from + days*24h) and the week before it [from - 7d, from), the distinct
# ci.yaml runs of cybermonklabs/legion and the minutes their jobs ran, from the spend dataset's job
# table (ci_job_times), and every UTC day each window touches, with whether the dataset loaded that
# day whole (ci_time_loads). Jobs a re-run copied (copy) and jobs that never ran (ran false) count
# nothing. goal reads only its own two windows, and a day that is missing or not loaded whole makes
# that week UNKNOWN; this script lists the days itself, so a day the load table has no row for
# reads "no load recorded".
#
# usage: job-minutes.sh --dataset <project>.<dataset> --from <RFC 3339 time> --days <n> > job-minutes.json
#
# --dataset names the spend dataset, which the deployment's spend README gives. It needs bq, jq and
# GNU date, and an identity that may read that dataset. One run scans about 869 MB for two weeks
# of cybermonklabs/legion. It exits non-zero and writes nothing when an argument cannot be read or
# a query fails.
set -euo pipefail

readonly owner=cybermonklabs repo=legion workflow=.github/workflows/ci.yaml

usage() {
	echo "usage: job-minutes.sh --dataset <project>.<dataset> --from <RFC 3339 time> --days <n>" >&2
	exit 2
}

dataset=
from=
days=
while [ $# -gt 0 ]; do
	case $1 in
	--dataset | --from | --days)
		[ $# -ge 2 ] || usage
		case $1 in
		--dataset) dataset=$2 ;;
		--from) from=$2 ;;
		--days) days=$2 ;;
		esac
		shift 2
		;;
	*) usage ;;
	esac
done
[[ $dataset =~ ^[a-z][a-z0-9-]*\.[A-Za-z0-9_]+$ ]] || usage
[[ $from =~ ^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(Z|[+-][0-9]{2}:[0-9]{2})$ ]] || usage
[[ $days =~ ^[1-9][0-9]*$ ]] || usage
jobs_table=$dataset.ci_job_times
loads_table=$dataset.ci_time_loads
from_s=$(date -u -d "$from" +%s) || usage
to_s=$((from_s + days * 86400))
before_s=$((from_s - 7 * 86400))

stamp() { date -u -d "@$1" +%Y-%m-%dT%H:%M:%SZ; }
before=$(stamp "$before_s")
start=$(stamp "$from_s")
end=$(stamp "$to_s")

# days_of FROM TO: each UTC day the seconds [FROM, TO) touch, as a JSON array of dates.
days_of() {
	local day=$(($1 / 86400 * 86400))
	while [ "$day" -lt "$2" ]; do
		date -u -d "@$day" +%Y-%m-%d
		day=$((day + 86400))
	done | jq -R . | jq -cs .
}

query() {
	bq --quiet query --use_legacy_sql=false --format=json --max_rows=1000 \
		--parameter="owner::$owner" --parameter="repo::$repo" --parameter="workflow::$workflow" \
		--parameter="before:TIMESTAMP:$before" --parameter="from:TIMESTAMP:$start" --parameter="to:TIMESTAMP:$end" \
		"$1"
}

# One scan for both windows: a run belongs to the window its creation falls in.
jobs=$(query "SELECT name, COUNT(DISTINCT run_id) AS runs,
  CAST(ROUND(SUM(TIMESTAMP_DIFF(completed_at, started_at, SECOND)) / 60) AS INT64) AS job_minutes
FROM (
  SELECT IF(run_created_at < @from, 'the week before', 'the window') AS name, run_id, started_at, completed_at
  FROM \`$jobs_table\`
  WHERE owner = @owner AND repo = @repo
    AND workflow_path = @workflow
    AND day BETWEEN DATE(@before) AND DATE(@to)
    AND run_created_at >= @before AND run_created_at < @to
    AND ran AND NOT copy
)
GROUP BY name")

loads=$(query "SELECT CAST(day AS STRING) AS day, complete, reason
FROM \`$loads_table\`
WHERE owner = @owner AND repo = @repo
  AND day BETWEEN DATE(@before) AND DATE(TIMESTAMP_SUB(@to, INTERVAL 1 SECOND))
QUALIFY ROW_NUMBER() OVER (PARTITION BY day ORDER BY fetched_at DESC) = 1")

before_days=$(days_of "$before_s" "$from_s")
window_days=$(days_of "$from_s" "$to_s")

jq -n --argjson jobs "$jobs" --argjson loads "$loads" --arg repo "$owner/$repo" \
	--arg before "$before" --arg from "$start" --arg to "$end" \
	--argjson before_days "$before_days" --argjson window_days "$window_days" '
  def figure($name; $field): ([$jobs[] | select(.name == $name)][0][$field] // "0") | tonumber;
  def day($d): [$loads[] | select(.day == $d)][0] as $row
    | if $row == null then {day: $d, complete: false, reason: "no load recorded"}
      elif $row.complete == "true" then {day: $d, complete: true, reason: ($row.reason // "")}
      else {day: $d, complete: false, reason: (($row.reason // "") | if . == "" then "the load is not complete" else . end)}
      end;
  def window($name; $from; $to; $days):
    {name: $name, from: $from, to: $to, runs: figure($name; "runs"), job_minutes: figure($name; "job_minutes"),
     days: [$days[] | day(.)]};
  {repo: $repo, windows: [window("the week before"; $before; $from; $before_days), window("the window"; $from; $to; $window_days)]}'
