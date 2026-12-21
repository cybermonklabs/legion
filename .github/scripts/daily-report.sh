#!/usr/bin/env bash
# daily-report.sh <selection.json> <legs> <out>: names each target whose result from nothing
# differs from its cached result, over every leg's daily pair.
# The cache serves a stored result whenever a target's declared inputs match, so a target that
# reads an input it does not declare can be served a stale pass; the run from nothing finds it.
# Exit codes: 0 a pass, 1 a difference, a failure on both sides or an UNKNOWN, 2 a usage error.
set -euo pipefail
shopt -s inherit_errexit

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
  [ "bazel-bep-$job-$leg" != "$lone" ] || dir=$legs
  base=$(jq -c --arg job "$job" --arg leg "$leg" '{job: $job, leg: $leg, labels: .labels, daily: .daily,
    withheld: (.daily_withheld // {})}' <<< "$entry")
  if [ "$(jq '.labels | length' <<< "$entry")" -eq 0 ]; then
    record "$(jq -c '. + {state: "empty part", reasons: [], targets: []}' <<< "$base")"
    return 0
  fi
  local reasons=()
  if [ ! -d "$dir" ]; then
    # short and stray are set only where one leg has labels, and only a leg with labels gets here.
    if [ -n "$short" ]; then
      reasons+=("the one artifact downloaded is this leg's, but its ordinary results name $short label(s) and no other (a build that stopped before its tests), so its pair is not read")
    elif [ -n "$stray" ]; then
      reasons+=("the one artifact downloaded is not read as this leg's: its ordinary results name $stray (another leg's artifact), so its pair cannot be read")
    else
      reasons+=("no evidence artifact bazel-bep-$job-$leg, so its pair cannot be read")
    fi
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
    if [ "$(jq -r '.daily[]' <<< "$entry")" != "$(< "$dir/daily/set.txt")" ]; then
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
    mapfile -t files < <(find "$dir/daily/$job-$leg" -type f -name comparison.json | sort)
  fi
  if [ "${#files[@]}" -gt 0 ] && ! comparisons=$(jq -s -c '.' "${files[@]}" 2> /dev/null); then
    comparisons='[]'
    reasons+=("a comparison record under daily/$job-$leg is not JSON")
  fi
  record "$(jq -c -n --argjson base "$base" --argjson comparisons "$comparisons" '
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
  # actions/download-artifact extracts a pattern's lone match into its path, with no directory of
  # the artifact's name. With one leg owed, an artifact there and no named one is read as that
  # leg's only where the labels its ordinary run's test results name are that leg's labels. An
  # empty leg's artifact, which ran no test, holds no such results. Results that name some of the
  # leg's labels and no other are its own, short (a build that stopped before its tests); results
  # that name another label are another leg's. Each is named as such, not as no artifact.
  # The BEP can spell a label of the main repository @@//pkg:t where the manifest writes //pkg:t, so
  # both are read without the @@, as .github/scripts/leg_selection.py's canonical_label reads them.
  canonical='def canonical: if startswith("@@//") then .[2:] else . end;'
  lone='' short='' stray=''
  owed=$(jq -c "$canonical"'[.legs | to_entries[] | .key as $job | .value | to_entries[] | select(.value.labels | length > 0)
    | {artifact: "bazel-bep-\($job)-\(.key)", labels: (.value.labels | map(canonical) | unique)}]' "$selection")
  if [ "$(jq length <<< "$owed")" -eq 1 ] && [ -f "$legs/ordinary/test-results.jsonl" ] \
    && ! compgen -G "$legs/bazel-bep-*" > /dev/null; then
    counts=$(jq -r -R -s --argjson owed "$owed" "$canonical"'
      [split("\n")[] | fromjson? | .id.label | strings | canonical] | unique as $found | $owed[0].labels as $l
      | "\([$found[] | select(IN($l[]))] | length) \($l | length) \($found - $l | length)"' "$legs/ordinary/test-results.jsonl")
    read -r mine all other <<< "$counts"
    if [ "$other" -gt 0 ]; then
      stray="$mine of its $all label(s) and $other other label(s)"
    elif [ "$mine" -lt "$all" ]; then
      short="$mine of its $all"
    else
      lone=$(jq -r '.[0].artifact' <<< "$owed")
    fi
  fi
  while IFS= read -r line; do
    leg_record "$(jq -r .job <<< "$line")" "$(jq -r .leg <<< "$line")" "$(jq -c .entry <<< "$line")"
  done < <(jq -c '.legs | to_entries[] | .key as $job | .value | to_entries[]
    | {job: $job, leg: .key, entry: (.value | {labels, daily, daily_withheld})}' "$selection")
fi

jq -s -c --argjson meta "$meta" '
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

jq -r '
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
jq -r '
  (.differ[] | "::error::daily comparison: \(.target) (\(.leg)) differs: \(.problems | join("; "))"),
  (.failed[] | "::error::daily comparison: \(.target) (\(.leg)) failed on both sides: \(.statuses)"),
  (.unknown[] | "::error::daily comparison: UNKNOWN \(if .target then "\(.target) (\(.leg))" else .leg end): \(.reason)")
' "$out/report.json" >&2
jq -r '"daily-report: \(.verdict): \(.counts.selected) selected, \(.counts.compared) compared (\(.counts.same_cached) the same with the cache serving, \(.counts.same_executed) the same with both sides executed, \(.counts.failed) failed on both sides, \(.counts.differ) differ), \(.counts.not_compared) not compared, \(.counts.unknown) UNKNOWN entries, \(.counts.external) tagged external, \(.counts.withheld) withheld"' "$out/report.json"
[ "$(jq -r .verdict "$out/report.json")" = PASS ]
