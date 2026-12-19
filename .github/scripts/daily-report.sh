#!/usr/bin/env bash
# daily-report.sh <selection.json> <legs> <out>: names each target whose result from nothing
# differs from its cached result, over every leg's daily pair.
# why: .github/ci-notes/ci-caches.md#the-daily-run-with-no-cache
# Exit codes: 0 a pass, 1 a difference, a failure on both sides or an UNKNOWN, 2 a usage error.
#
# Both inputs are downloads (ci-job-daily-report.yaml: the ci-targets artifact and each leg's
# bazel-bep artifact), so jq's own errors over them, which quote their text, run inside a
# stop-commands block (ci-log-guard.sh), and each value an ::error:: line quotes is put on one line.
set -euo pipefail
shopt -s inherit_errexit
# shellcheck source=.github/scripts/ci-log-guard.sh
. "$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/ci-log-guard.sh"

usage="usage: daily-report.sh <selection.json> <directory of the legs' bazel-bep-<job>-<leg> artifacts> <out directory>"
if [ "$#" -ne 3 ]; then
  echo "::error::$usage" >&2
  exit 2
fi
selection=$1 legs=$2 out=$3
mkdir -p "$out"
records=$out/legs.jsonl
: > "$records"

record() { printf '%s\n' "$1" >> "$records"; }

leg_record() {
  local job=$1 leg=$2 entry=$3
  local dir=$legs/bazel-bep-$job-$leg base
  base=$(jq -c --arg job "$job" --arg leg "$leg" '{job: $job, leg: $leg, labels: .labels, daily: .daily,
    withheld: (.daily_withheld // {})}' <<< "$entry")
  if [ "$(jq '.labels | length' <<< "$entry")" -eq 0 ]; then
    record "$(jq -c '. + {state: "empty part", reasons: [], targets: []}' <<< "$base")"
    return 0
  fi
  local reasons=()
  if [ ! -d "$dir" ]; then
    reasons+=("no evidence artifact bazel-bep-$job-$leg, so its pair cannot be read")
  elif [ "$(jq '.daily | length' <<< "$entry")" -eq 0 ]; then
    if [ -f "$dir/daily/empty" ]; then
      record "$(jq -c '. + {state: "none owed: its daily set is empty", reasons: [], targets: []}' <<< "$base")"
      return 0
    fi
    reasons+=("its daily set is empty, and the daily step left no record of that (daily/empty)")
  elif [ -f "$dir/daily/empty" ]; then
    reasons+=("the daily step recorded no comparison owed (daily/empty), and the daily set holds $(jq '.daily | length' <<< "$entry") target(s)")
  elif [ ! -f "$dir/daily/set.txt" ]; then
    reasons+=("the daily step left neither daily/empty nor daily/set.txt, so it never ran")
  else
    if [ "$(ci_log_guard_stderr jq -r '.daily[]' <<< "$entry")" != "$(< "$dir/daily/set.txt")" ]; then
      reasons+=("daily/set.txt is not the daily set of the selection")
    fi
    if [ ! -f "$dir/fresh/cache-hits.txt" ]; then
      reasons+=("no record of the caches that served the run from nothing (fresh/cache-hits.txt)")
    else
      local hit
      while IFS= read -r hit; do
        [ -z "$hit" ] || reasons+=("the run from nothing is no run from nothing: $hit")
      done < "$dir/fresh/cache-hits.txt"
    fi
  fi
  local comparisons='[]' files=()
  if [ -d "$dir/daily/$job-$leg" ]; then
    mapfile -t files < <(ci_log_guard_stderr find "$dir/daily/$job-$leg" -type f -name comparison.json | sort)
  fi
  if [ "${#files[@]}" -gt 0 ] && ! comparisons=$(jq -s -c '.' "${files[@]}" 2> /dev/null); then
    comparisons='[]'
    reasons+=("a comparison record under daily/$job-$leg is not JSON")
  fi
  record "$(ci_log_guard_stderr jq -c -n --argjson base "$base" --argjson comparisons "$comparisons" '
    def category:
      if .result == "differs" then "differs"
      elif .result == "same" then
        (if .cachedStatus != "PASSED" or .freshStatus != "PASSED" then "failed"
         elif .cachedOrigin == "cache" then "cached"
         else "executed" end)
      else "unknown" end;
    $ARGS.positional as $reasons
    | ($comparisons | map(select(.target | type == "string") | {key: .target, value: .}) | from_entries) as $by
    | $base + {state: (if $reasons == [] then "compared" else "unknown" end), reasons: $reasons,
        targets: [$base.daily[] as $target | $by[$target] as $c
          | if $c == null then {target: $target, category: "unknown", problems: ["no comparison record"]}
            elif ($c.result | type) != "string" then {target: $target, category: "unknown", problems: ["its comparison record has no result field"]}
            else {target: $target, category: ($c | category), origin: ($c.cachedOrigin // ""),
                  statuses: "\($c.cachedStatus // "") with the cache, \($c.freshStatus // "") from nothing",
                  problems: ($c.problems // [])} end
          | if $reasons != [] and .category != "differs" then .category = "unknown" | .problems = $reasons else . end]}' \
    --args "${reasons[@]}")"
}

run_unknown() {
  record "$(jq -c -n --arg reason "$1" '{job: "", leg: "", labels: [], daily: [], withheld: {}, state: "unknown", targets: [], reasons: [$reason]}')"
}

meta='{}'
if [ ! -f "$selection" ]; then
  run_unknown "no selection manifest at $selection (the artifact ci-targets of the targets job), so which legs owe a pair is unknown"
elif ! jq -e 'type == "object" and .complete == true and (.legs | type) == "object"' "$selection" > /dev/null 2>&1; then
  run_unknown "the selection manifest $selection is not a complete selection (complete true, and its legs)"
elif [ -n "${GITHUB_RUN_ID:-}" ] && [ "$(jq -r '.run_id' "$selection")" != "$GITHUB_RUN_ID" ]; then
  run_unknown "the selection manifest is run $(jq -r '.run_id' "$selection")'s, and this is run $GITHUB_RUN_ID"
else
  meta=$(jq -c '{run_id, run_attempt, head_sha, route}' "$selection")
  # The legs are read whole before the loop: jq in a process substitution would run beside the
  # loop, a leg's block could open inside the one around jq's words, and that one's close would
  # leave the rest of the leg's block unstopped.
  if ! legs_read=$(ci_log_guard_stderr jq -c '.legs | to_entries[] | .key as $job | .value | to_entries[]
    | {job: $job, leg: .key, entry: (.value | {labels, daily, daily_withheld})}' "$selection"); then
    run_unknown "the selection manifest's legs could not be read, each job an object of its legs (jq's words above)"
  fi
  while IFS= read -r line; do
    [ -n "$line" ] || continue
    leg_record "$(jq -r .job <<< "$line")" "$(jq -r .leg <<< "$line")" "$(jq -c .entry <<< "$line")"
  done <<< "$legs_read"
fi

ci_log_guard_stderr jq -s -c --argjson meta "$meta" '
  . as $legs
  | [$legs[] | .targets[] as $t | $t + {leg: "\(.job) leg \(.leg)"}] as $targets
  | def of($c): [$targets[] | select(.category == $c)];
  ([$legs[] | select(.state == "unknown")
      | {leg: (if .job == "" then "the run" else "\(.job) leg \(.leg)" end), target: null,
         reason: ((.reasons | join("; ")) + (if (.targets | length) > 0 then " (\(.targets | map(select(.category == "unknown")) | length) of its targets not compared)" else "" end))}]
   + [$legs[] | select(.state != "unknown") | .job as $job | .leg as $leg
      | .targets[] | select(.category == "unknown") | {leg: "\($job) leg \($leg)", target, reason: (.problems | join("; "))}]) as $unknown
  | [$legs[] | . as $l | .withheld | to_entries[] | {target: .key, leg: "\($l.job) leg \($l.leg)", reason: .value}] as $withheld
  | [$legs[] | . as $l | (.labels - .daily - (.withheld | keys))[] | {target: ., leg: "\($l.job) leg \($l.leg)"}] as $external
  | ([of("cached"), of("executed"), of("failed"), of("differs")] | map(length) | add) as $compared
  | (of("cached") | length) as $served
  | ([$legs[] | select(.job == "")] | length > 0) as $no_selection
  | ($unknown + [$withheld[] | {leg, target, reason: "withheld from the daily set, so never compared: \(.reason)"}]
     + (if $no_selection then []
        elif $compared == 0 then [{leg: "the run", target: null, reason: "it compared no target: no leg of the selection held a test whose result the cache can serve, or none left a comparison"}]
        elif $served == 0 then [{leg: "the run", target: null, reason: "no compared target'"'"'s result with the cache came from the cache (\($compared) compared, every one executed on both sides), so it checked no cached result: a runner image that re-keyed every test, or a remote cache that did not answer"}]
        else [] end)) as $unknown
  | $meta + {
      counts: {
        selected: ([$legs[].labels | length] | add // 0),
        compared: $compared,
        same_cached: $served,
        same_executed: (of("executed") | length),
        failed: (of("failed") | length),
        differ: (of("differs") | length),
        not_compared: (of("unknown") | length),
        unknown: ($unknown | length),
        external: ($external | length),
        withheld: ($withheld | length)
      },
      verdict: (if (of("differs") | length) > 0 or (of("failed") | length) > 0 or ($unknown | length) > 0 then "FAIL" else "PASS" end),
      differ: [of("differs")[] | {target, leg, problems}],
      failed: [of("failed")[] | {target, leg, statuses}],
      executed: [of("executed")[] | {target, leg, origin}],
      unknown: $unknown,
      external: $external,
      withheld: $withheld,
      legs: [$legs[] | del(.targets) + {counts: (.targets | group_by(.category) | map({key: .[0].category, value: length}) | from_entries)}]
    }' "$records" > "$out/report.json"

ci_log_guard_stderr jq -r '
  "## Daily run with no cache: \(.verdict)",
  "",
  "Run \(.run_id // "unknown") attempt \(.run_attempt // "unknown"), head \(.head_sha // "unknown"), route \(.route // "unknown").",
  "Each leg ran its tests with the cache, then ran its daily set again from nothing (its own output base, no remote cache, no cached result), and compared the two results of each test.",
  "",
  "| Tests | Count |",
  "| --- | ---: |",
  "| selected | \(.counts.selected) |",
  "| compared | \(.counts.compared) |",
  "| the same, and the cache served the result with the cache: a cached result checked | \(.counts.same_cached) |",
  "| the same, but both sides executed: no cached result to check (listed below) | \(.counts.same_executed) |",
  "| **failed on both sides** | \(.counts.failed) |",
  "| **differ** | \(.counts.differ) |",
  "| **UNKNOWN**: could not be compared | \(.counts.not_compared) |",
  "| not compared: tagged external, so they execute on every run and the cache holds no result of them | \(.counts.external) |",
  "| not compared: they read an input the leg prepares with the cache | \(.counts.withheld) |",
  "",
  (if .differ == [] then "No target differs." else
    "### Targets whose result differs", "",
    (.differ[] | "- `\(.target)` (\(.leg)): \(.problems | join("; "))") end),
  "",
  (if .failed == [] then empty else
    "### Targets that failed on both sides", "",
    (.failed[] | "- `\(.target)` (\(.leg)): \(.statuses)"), "" end),
  (if .unknown == [] then empty else
    "### UNKNOWN: what could not be compared", "",
    (.unknown[] | "- \(if .target then "`\(.target)` (\(.leg))" else .leg end): \(.reason)"), "" end),
  (if .withheld == [] then empty else
    "### Not compared: they read an input the leg prepares with the cache", "",
    (.withheld[] | "- `\(.target)` (\(.leg)): \(.reason)"), "" end),
  "<details><summary>\(.counts.same_executed) tests the same with both sides executed (no cached result)</summary>", "",
  (.executed[] | "- `\(.target)` (\(.leg))"),
  "", "</details>", "",
  "<details><summary>\(.counts.external) tests tagged external</summary>", "",
  (.external[] | "- `\(.target)` (\(.leg))"),
  "", "</details>"
' "$out/report.json" > "$out/report.md"

if [ -n "${GITHUB_STEP_SUMMARY:-}" ]; then
  cat "$out/report.md" >> "$GITHUB_STEP_SUMMARY"
fi
# Each ::error:: line goes to standard error as jq makes it, outside any block, where the runner
# acts on it, so a jq that fails part way keeps the lines it made. jq's own words, which can quote
# the report's text, are held and printed after it inside a block. Each value an ::error:: line
# quotes has its `\r` and `\n` written as spaces.
annotating=0
{ jq_words=$(jq --unbuffered -r '
  def one: tostring | gsub("[\r\n]"; " ");
  (.differ[] | "::error::daily comparison: \(.target | one) (\(.leg | one)) differs: \(.problems | join("; ") | one)"),
  (.failed[] | "::error::daily comparison: \(.target | one) (\(.leg | one)) failed on both sides: \(.statuses | one)"),
  (.unknown[] | "::error::daily comparison: UNKNOWN \(if .target then "\(.target | one) (\(.leg | one))" else .leg | one end): \(.reason | one)")
' "$out/report.json" 2>&1 1>&3 3>&-) || annotating=$?; } 3>&2
[ -z "$jq_words" ] || ci_log_guard printf '%s\n' "$jq_words"
[ "$annotating" -eq 0 ] || exit "$annotating"
jq -r '"daily-report: \(.verdict): \(.counts.selected) selected, \(.counts.compared) compared (\(.counts.same_cached) the same with the cache serving, \(.counts.same_executed) the same with both sides executed, \(.counts.failed) failed on both sides, \(.counts.differ) differ), \(.counts.not_compared) not compared, \(.counts.unknown) UNKNOWN entries, \(.counts.external) tagged external, \(.counts.withheld) withheld"' "$out/report.json"
[ "$(jq -r .verdict "$out/report.json")" = PASS ]
