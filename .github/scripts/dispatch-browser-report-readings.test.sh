#!/usr/bin/env bash
# Tests for the report job's reads of its own run: the step "Read this run's jobs" of ci.yaml's
# dispatch-browser-report job writes $RUNNER_TEMP/jobs.json, readings one and three of the report
# action read that list and no other copy of it, and readings two and four read the merged report
# alone. Each case is one row of INFRA-7837's plan:
#
#   R1  the first step writes the list, readings one and three read it, and neither writes it;
#   R2  reading one stops at its usage check before it writes anything: reading three still names
#       the leg that ended red;
#   R2b reading one fails after it wrote its table (the blob download failed): reading three still
#       names that leg;
#   R3  the first step refused: reading one fails naming the step "Read this run's jobs", and
#       reading three warns naming it;
#   R4  reading one makes no call to dispatch-browser-run-reads.sh and needs no GH_TOKEN;
#   R5  a red binaries job is named as no leg, and the report job's own row is not in the list;
#   R6  reading two over the merged report alone prints the flake rate and the flaky row;
#   R7  reading four over the same report alone prints the rows of each class.
#
# The fixtures are answers of the real system, kept under
# .github/scripts/testdata/dispatch-browser-leg-check/, whose harness
# (dispatch-browser-leg-check.test.sh) gives the command that read each:
# - F1, jobs-46179591750-attempt-1.json: run 46179591750's attempt 1, every page of the attempt's
#   jobs at thirty to a page, which ran dispatch-browser and dispatch-browser-pr together; there
#   the full lane's shard (4) ended failure.
# - F4, report-shard-1.zip (one row that passed, one skipped, one that passed on its retry) and
#   report-shard-1-failed.zip (three rows, one failed on each attempt): Playwright 1.64.1 blob
#   reports.
#
# Every step is run through its own run: line, as GitHub runs a step that names shell: bash: the
# step "Read this run's jobs" as ci.yaml's dispatch-browser-report job writes it, and each reading
# as the report action (.github/actions/dispatch-browser-report/action.yml) writes it, with the
# download's conclusion, the selection's conclusion and the action's job input replaced by the
# case's values. A tree whose ci.yaml holds no such job or step, or which holds no such action or
# reading, stops before its first case and says on stderr what it lacks.
#
# Each case stages a root of its own: .github/scripts holding copies of
# dispatch-browser-run-reads.sh, gh-read.sh and the four readings from this tree; bin/ with a
# stand-in gh, which answers F1's jobs at the page size the route asks for (or refuses each attempt
# of the ladder) and records each call, and a stand-in bun, which records a call of leg-rows.ts and
# runs the real bun for anything else; and the step's $RUNNER_TEMP. Reading three's per-leg
# merge-reports and the merged report of R6 and R7 are the real bunx playwright merge-reports, run
# from this tree's packages/dispatch. NO CASE REACHES THE NETWORK.
#
# Run from anywhere: .github/scripts/dispatch-browser-report-readings.test.sh
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repo=$(cd "$script_dir/../.." && pwd)
data="$script_dir/testdata/dispatch-browser-leg-check"
ci="$repo/.github/workflows/ci.yaml"
action="$repo/.github/actions/dispatch-browser-report/action.yml"
f1="$data/jobs-46179591750-attempt-1.json"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

me=dispatch-browser-report-readings.test.sh
type -P yq > /dev/null || { echo "$me needs yq on PATH" >&2; exit 1; }
real_bun=$(type -P bun) || { echo "$me needs bun on PATH" >&2; exit 1; }
type -P bunx > /dev/null || { echo "$me needs bunx on PATH" >&2; exit 1; }

# fill <run line> <download conclusion> <selection conclusion>: the line with the three expressions
# the cases set replaced; a line holding any other expression is refused rather than run with the
# expression's text as an argument.
fill() {
  local cmd=$1
  cmd=${cmd//'${{ steps.download-blobs.conclusion }}'/$2}
  cmd=${cmd//'${{ steps.select-blobs.conclusion }}'/$3}
  cmd=${cmd//'${{ inputs.job }}'/dispatch-browser}
  case $cmd in
    *'${{'*)
      echo "the run: line holds an expression this harness does not fill: $cmd" >&2
      return 1
      ;;
  esac
  printf '%s' "$cmd"
}

# action_run <script>: the run: of the report action's one step whose command is
# .github/scripts/<script>, or nothing when no step, or more than one, runs it.
action_run() {
  CMD=".github/scripts/$1" yq -r '[.runs.steps[]?
    | select(((.run // "") | sub("\n$"; "") | split(" ") | .[0]) == strenv(CMD)) | .run]
    | select(length == 1) | .[0]' "$action" 2> /dev/null || true
}

# The run: lines the cases drive, each read once here. What the tree lacks is said before any case.
lacks=()
jobs_run=$(NAME="Read this run's jobs" yq -r '[.jobs."dispatch-browser-report".steps[]?
  | select(.name == strenv(NAME)) | .run // ""] | select(length == 1) | .[0]' "$ci" 2> /dev/null || true)
if [ -z "$jobs_run" ] || [[ $jobs_run == *$'\n'* ]]; then
  lacks+=("$ci holds no job dispatch-browser-report with one step \"Read this run's jobs\" whose run: is one line to drive")
fi
run_rows="" run_flake_rate="" run_leg_exits="" run_row_durations=""
if [ ! -f "$action" ]; then
  lacks+=("the report action $action does not exist, so readings one to four have no run: line to drive")
else
  run_rows=$(action_run dispatch-browser-reading-rows.sh)
  run_flake_rate=$(action_run dispatch-browser-reading-flake-rate.sh)
  run_leg_exits=$(action_run dispatch-browser-reading-leg-exits.sh)
  run_row_durations=$(action_run dispatch-browser-reading-row-durations.sh)
  for pair in "rows:$run_rows" "flake-rate:$run_flake_rate" "leg-exits:$run_leg_exits" \
    "row-durations:$run_row_durations"; do
    if [ -z "${pair#*:}" ] || [[ ${pair#*:} == *$'\n'* ]]; then
      lacks+=("$action holds no one step whose run: is one line running .github/scripts/dispatch-browser-reading-${pair%%:*}.sh")
    fi
  done
fi
if [ "${#lacks[@]}" -eq 0 ]; then
  for line in "$jobs_run" "$run_rows" "$run_flake_rate" "$run_leg_exits" "$run_row_durations"; do
    fill "$line" success success > /dev/null 2>&1 ||
      lacks+=("a run: line holds an expression this harness does not fill: $line")
  done
fi
if [ "${#lacks[@]}" -gt 0 ]; then
  printf "$me: %s\n" "${lacks[@]}" >&2
  exit 1
fi

# The stand-in gh: the rate_limit read of gh-read.sh (answered 0, no budget spent), and the jobs
# route, answered from gh/jobs.json at the route's per_page, the pages slurped into one array under
# --paginate --slurp as gh gives them. gh/refuse makes it refuse each attempt with a 502. Each call
# but the rate_limit read is recorded in gh/calls.
cat > "$work/gh" <<'GH'
#!/usr/bin/env bash
set -euo pipefail
fx=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
if [ "${1:-}" = api ] && [ "${2:-}" = rate_limit ]; then
  echo 0
  exit 0
fi
printf '%s\n' "$*" >> "$fx/gh/calls"
route=${*: -1}
case $route in
  */jobs\?*) ;;
  *)
    echo "stand-in gh: no answer for $*" >&2
    exit 1
    ;;
esac
if [ -f "$fx/gh/refuse" ]; then
  echo "gh: Server Error (HTTP 502)" >&2
  exit 1
fi
paginate=false
slurp=false
for a in "$@"; do
  case $a in --paginate) paginate=true ;; --slurp) slurp=true ;; esac
done
per=$(sed -n 's/.*[?&]per_page=\([0-9][0-9]*\).*/\1/p' <<<"$route")
jq -c --argjson per "${per:-30}" --argjson all "$paginate" --argjson slurp "$slurp" '[.[].jobs[]] | length as $t
  | [range(0; [$t, 1] | max; $per) as $at | {total_count: $t, jobs: .[$at:$at + $per]}]
  | if $all then . else .[:1] end | if $slurp then . else .[] end' "$fx/gh/jobs.json"
GH

# The stand-in bun: reading one's call of leg-rows.ts is recorded in bun-calls and answers 0, since
# the shard legs' lists are leg-rows.test.ts's subject and not this harness's; anything else is the
# real bun.
cat > "$work/bun" <<'BUN'
#!/usr/bin/env bash
set -euo pipefail
fx=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
if [ "${1:-}" = packages/dispatch/e2e/tools/leg-rows.ts ]; then
  printf '%s\n' "$*" >> "$fx/bun-calls"
  exit 0
fi
exec "$(cat "$fx/real-bun")" "$@"
BUN
chmod +x "$work/gh" "$work/bun"

# new_root: a fresh root in $root, answering F1 until the case says else.
new_root() {
  root=$(mktemp -d "$work/root.XXXXXX")
  mkdir -p "$root/.github/scripts" "$root/bin" "$root/gh" "$root/temp" "$root/tmp"
  cp "$script_dir/dispatch-browser-run-reads.sh" "$script_dir/gh-read.sh" \
    "$script_dir/dispatch-browser-reading-rows.sh" "$script_dir/dispatch-browser-reading-flake-rate.sh" \
    "$script_dir/dispatch-browser-reading-leg-exits.sh" "$script_dir/dispatch-browser-reading-row-durations.sh" \
    "$root/.github/scripts/"
  cp "$work/gh" "$work/bun" "$root/bin/"
  printf '%s\n' "$real_bun" > "$root/real-bun"
  cp "$f1" "$root/gh/jobs.json"
  : > "$root/gh/calls"
  : > "$root/summary.md"
}

# step <command> [NAME=value...]: one step's run: line, run from the root as shell: bash runs it,
# with the variables the runner sets for every step, the names given and no GH_TOKEN of the host's.
# Sets out and status. Not a subshell, so both survive the call.
step() {
  local cmd=$1
  shift
  set +e
  out=$(cd "$root" && env -u GH_TOKEN -u JOB_TIMEOUT_MINUTES -u STEP_TIMEOUT_MINUTES \
    PATH="$root/bin:$PATH" TMPDIR="$root/tmp" RUNNER_TEMP="$root/temp" GITHUB_STEP_SUMMARY="$root/summary.md" \
    GITHUB_WORKSPACE="$repo" GITHUB_REPOSITORY=cybermonklabs/legion GITHUB_RUN_ID=46179591750 \
    GITHUB_RUN_ATTEMPT=1 GH_RETRY_SECONDS=0 "$@" bash --noprofile --norc -eo pipefail -c "$cmd" 2>&1)
  status=$?
  set -e
}

# The step "Read this run's jobs", given the run's token as its env: gives it.
read_jobs() { step "$jobs_run" GH_TOKEN=t; }
# reading_one <download conclusion> <selection conclusion>; reading_three; reading_two; reading_four.
reading_one() { step "$(fill "$run_rows" "$1" "$2")"; }
reading_three() { step "$(fill "$run_leg_exits" success success)"; }
reading_two() { step "$(fill "$run_flake_rate" success success)"; }
reading_four() { step "$(fill "$run_row_durations" success success)"; }

# The legs of F1's full lane whose jobs did not skip, which owe a blob report: as reading one sorts
# them.
f1_legs=(alone-chromium-alone alone-firefox-alone alone-webkit-alone shard-1 shard-2 shard-3 shard-4 shard-5 shard-6)

# stage_legs: every one of those legs' blob and count of 3 rows, as the selection leaves them, and a
# merged report of their 27 rows. A line of text stands in for each blob, which reading one tests
# for and does not read, but shard-4's, which reading three reads: F4's blob with a failed row.
stage_legs() {
  local leg
  mkdir -p "$root/temp/selected-blobs/blob-report" "$root/temp/selected-blobs/rows"
  for leg in "${f1_legs[@]}"; do
    printf '%s\n' "$leg" > "$root/temp/selected-blobs/blob-report/report-$leg.zip"
    echo 3 > "$root/temp/selected-blobs/rows/$leg.txt"
  done
  cp "$data/report-shard-1-failed.zip" "$root/temp/selected-blobs/blob-report/report-shard-4.zip"
  jq -n '{stats: {expected: 24, unexpected: 1, flaky: 0, skipped: 2}}' > "$root/temp/report.json"
}

# set_job <job name> <jq update>: changes one job of the answer the stand-in gives.
set_job() {
  jq --arg n "$1" "map(.jobs |= map(if .name == \$n then $2 else . end))" "$root/gh/jobs.json" > "$root/gh/jobs.new"
  mv "$root/gh/jobs.new" "$root/gh/jobs.json"
}

errors() { grep -c '::error::' <<<"$out" || true; }
error_line() { grep '::error::' <<<"$out" || true; }
exit_notices() { grep -c '^::notice title=dispatch-browser leg exits::' <<<"$out" || true; }
line_is() { grep -Fxq -- "$2" <<<"$1" && echo true || echo false; }
jobs_sum() {
  if [ -f "$root/temp/jobs.json" ]; then sha256sum < "$root/temp/jobs.json"; else echo absent; fi
}
temp_listing() { (cd "$root/temp" && find . -type f -exec sha256sum {} + | sort); }
shard4="job 141088309661 (dispatch-browser / shard (4)) ended failure"
route="repos/cybermonklabs/legion/actions/runs/46179591750/attempts/1/jobs?per_page=30"

echo "case: R1 the first step writes the list, readings one and three read it, and neither writes it"
new_root
read_jobs
check "the step \"Read this run's jobs\" exits 0" "$(is "$status" 0)"
check "reading this run's attempt's jobs, every page of them" \
  "$(line_is "$(cat "$root/gh/calls")" "api --paginate --slurp $route")"
check "and writes the list" "$(is "$([ -f "$root/temp/jobs.json" ] && echo written || echo absent)" written)"
before=$(jobs_sum)
stage_legs
reading_one success success
check "reading one exits 0" "$(is "$status" 0)"
check "printing no ::error:: line" "$(is "$(errors)" 0)"
check "holding the counts of the nine legs that list owes against the merged report" \
  "$(contains "$out" '^::notice title=dispatch-browser rows::the merged report holds 27 rows, against 27 printed by the legs (alone-chromium-alone 3, alone-firefox-alone 3, alone-webkit-alone 3, shard-1 3, shard-2 3, shard-3 3, shard-4 3, shard-5 3, shard-6 3)$')"
check "and reading the row lists of the list's six shard legs" \
  "$(is "$(cat "$root/bun-calls" 2> /dev/null)" "packages/dispatch/e2e/tools/leg-rows.ts $root/temp/selected-blobs/rows shard-1 shard-2 shard-3 shard-4 shard-5 shard-6")"
check "the list is as the first step wrote it" "$(is "$(jobs_sum)" "$before")"
reading_three
check "reading three exits 0" "$(is "$status" 0)"
check "naming the leg the list says ended red, with the failed row its blob holds" \
  "$(contains "$out" "^::notice title=dispatch-browser leg exits::$shard4 with 1 failed rows in the merged report$")"
check "and no other job" "$(is "$(exit_notices)" 1)"
check "the list is still as the first step wrote it" "$(is "$(jobs_sum)" "$before")"

echo "case: R2 reading one stops at its entry and reading three still names the red leg"
new_root
read_jobs
check "the step \"Read this run's jobs\" exits 0" "$(is "$status" 0)"
check "and its list holds shard (4), ended failure" \
  "$(is "$(jq -r '.[] | select(.name == "dispatch-browser / shard (4)") | .conclusion' "$root/temp/jobs.json" 2> /dev/null)" failure)"
before=$(temp_listing)
step "${run_rows%% *} success"
check "reading one, its run: line given one argument where it takes two, exits 1" "$(is "$status" 1)"
check "with its usage line" "$(is "$(errors)" 1)"
check "having written no summary" "$(is "$(wc -c < "$root/summary.md")" 0)"
check "and no file of \$RUNNER_TEMP" "$(is "$(temp_listing)" "$before")"
reading_three
check "reading three exits 0" "$(is "$status" 0)"
check "and still names that leg" \
  "$(contains "$out" "^::notice title=dispatch-browser leg exits::$shard4 and uploaded no blob report")"

echo "case: R2b reading one fails after its table and reading three still names the red leg"
new_root
read_jobs
check "the step \"Read this run's jobs\" exits 0" "$(is "$status" 0)"
reading_one failure skipped
check "reading one, after a blob download that failed, exits 1" "$(is "$status" 1)"
check "naming the download" "$(contains "$(error_line)" "the download of the legs' blob reports failed")"
check "having written its table of the list's legs" \
  "$(contains "$(cat "$root/summary.md")" '^| shard-4 | not read | not read |$')"
reading_three
check "reading three exits 0" "$(is "$status" 0)"
check "and still names that leg" \
  "$(contains "$out" "^::notice title=dispatch-browser leg exits::$shard4 and uploaded no blob report")"

echo "case: R3 the first step refused: readings one and three name it"
new_root
touch "$root/gh/refuse"
read_jobs
check "the step \"Read this run's jobs\" exits 1" "$(is "$status" 1)"
check "and writes no list" "$(is "$(jobs_sum)" absent)"
stage_legs
reading_one success success
check "reading one, its blobs, counts and merged report all in place, exits 1" "$(is "$status" 1)"
check "with one ::error:: line, naming the list and the step that did not write it" \
  "$(is "$(error_line)" "::error::no jobs list at $root/temp/jobs.json: the step \"Read this run's jobs\" did not write one")"
reading_three
check "reading three exits 0" "$(is "$status" 0)"
check "warning that it names no leg exits, and naming the step" \
  "$(line_is "$out" "::warning::no jobs list, so no leg exits; the step \"Read this run's jobs\" above says why")"

echo "case: R4 reading one makes no call to dispatch-browser-run-reads.sh and needs no GH_TOKEN"
new_root
read_jobs
check "the step \"Read this run's jobs\" exits 0" "$(is "$status" 0)"
stage_legs
# After the first step, the run reads script is a stand-in that records any call and fails it.
cat > "$root/.github/scripts/dispatch-browser-run-reads.sh" <<'STANDIN'
#!/usr/bin/env bash
printf '%s\n' "$*" >> "$(dirname "$0")/run-reads.calls"
echo "stand-in run-reads: called with: $*" >&2
exit 1
STANDIN
chmod +x "$root/.github/scripts/dispatch-browser-run-reads.sh"
: > "$root/gh/calls"
reading_one success success
check "reading one, with no GH_TOKEN in its environment, exits 0" "$(is "$status" 0)"
check "printing no ::error:: line" "$(is "$(errors)" 0)"
check "making no call to dispatch-browser-run-reads.sh" \
  "$(is "$(cat "$root/.github/scripts/run-reads.calls" 2> /dev/null)" "")"
check "and running no gh" "$(is "$(cat "$root/gh/calls")" "")"
check "and naming no GH_TOKEN" "$(is "$(contains "$out" GH_TOKEN)" false)"

echo "case: R5 a red binaries job is named as no leg, and the report job is not in the list"
new_root
set_job "dispatch-browser / binaries" '.conclusion = "failure"'
set_job "dispatch-browser / shard (4)" '.conclusion = "success"'
jq '.[-1].jobs += [{id: 141093077100, name: "dispatch-browser-report", status: "in_progress", conclusion: null,
  started_at: "2026-11-28T19:38:30Z", completed_at: null, created_at: "2026-11-28T19:38:20Z", run_attempt: 1}]
  | .[].total_count += 1' "$root/gh/jobs.json" > "$root/gh/jobs.new"
mv "$root/gh/jobs.new" "$root/gh/jobs.json"
read_jobs
check "the step \"Read this run's jobs\" exits 0" "$(is "$status" 0)"
check "its list holds the binaries job" \
  "$(is "$(jq -r '.[] | select(.name == "dispatch-browser / binaries") | .conclusion' "$root/temp/jobs.json" 2> /dev/null)" failure)"
check "and not the report job's own row" \
  "$(is "$(jq '[.[] | select(.name | test("dispatch-browser-report"))] | length' "$root/temp/jobs.json" 2> /dev/null)" 0)"
reading_three
check "reading three exits 0" "$(is "$status" 0)"
check "naming binaries as a job that is no leg" \
  "$(contains "$out" '^::notice title=dispatch-browser leg exits::job 141086657473 (dispatch-browser / binaries) ended failure; it is no shard, so the merged report holds no row of it$')"
check "and no other job" "$(is "$(exit_notices)" 1)"
check "the report job among them" "$(is "$(contains "$out" 'dispatch-browser-report')" false)"

# R6 and R7: the merged report that bunx playwright merge-reports writes over F4's
# report-shard-1.zip alone, run from packages/dispatch, as the merge step runs it. Playwright 1.64.1
# refuses to merge blobs recorded from two test roots, and F4's other blobs have roots of their own.
mkdir -p "$work/merge-in"
cp "$data/report-shard-1.zip" "$work/merge-in/"
(cd "$repo/packages/dispatch" &&
  PLAYWRIGHT_JSON_OUTPUT_NAME="$work/merged-report.json" bunx playwright merge-reports --reporter=json "$work/merge-in" \
    > /dev/null 2> "$work/merge.err") || true
[ -s "$work/merged-report.json" ] || echo "  note: merge-reports wrote no report: $(head -c 400 "$work/merge.err")"

# report_root: a root whose $RUNNER_TEMP holds that merged report and nothing else.
report_root() {
  new_root
  cp "$work/merged-report.json" "$root/temp/report.json" 2> /dev/null || true
}

echo "case: R6 reading two over the merged report alone prints the flake rate and names the flaky row"
report_root
check "the root holds the merged report alone" "$(is "$(ls "$root/temp")" report.json)"
reading_two
check "reading two exits 0" "$(is "$status" 0)"
check "printing one flaky row of three" \
  "$(line_is "$out" '::notice title=dispatch-browser flake rate::1 flaky rows of 3, 33.33 per cent')"
check "and naming it" \
  "$(line_is "$out" '::notice title=dispatch-browser flaky row::rows.spec.ts:9 [] a row that fails, then passes on its retry')"
check "with no warning or error" "$(is "$(grep -c -E '::(warning|error)::' <<<"$out" || true)" 0)"

echo "case: R7 reading four over the merged report alone prints the rows of each class"
report_root
check "the root holds the merged report alone" "$(is "$(ls "$root/temp")" report.json)"
reading_four
check "reading four exits 0" "$(is "$status" 0)"
check "counting the row that passed and the row that passed on its retry as real-stack rows" \
  "$(contains "$out" '^::notice title=dispatch-browser row durations::real-stack: 2 rows, ')"
check "and no stubbed row" "$(contains "$out" '^::notice title=dispatch-browser row durations::stubbed: 0 rows, ')"
check "with no warning or error" "$(is "$(grep -c -E '::(warning|error)::' <<<"$out" || true)" 0)"

summary "the report job reads its run's jobs once, and each reading reads what it needs alone"
