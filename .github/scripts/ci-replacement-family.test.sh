#!/usr/bin/env bash
# Tests for `.github/scripts/ci-replacement-family.sh`, the family read of a replacement run
# (plan of INFRA-7843, #replacement, Decision 36): it takes as sources the replaced run and each
# validated replacement of it, and downloads each one's results artifacts, or the artifacts its
# third argument names, into a directory of its own.
#
# The data: every run object is the captured run 47251097814
# (testdata/ci-replacement/run-47251097814.json), with the fields a case gives changed, at the
# harness's head H; every artifacts list, shard plan and results artifact is derived here, at run
# time, from the planner's schema and the artifacts API's shape
# (testdata/ci-replacement-family/DERIVED.md). The stand-in gh of testdata/ci-replacement-family
# answers from the case's directory; its header gives each route.
#
# The family: the replaced run R0 (47251097814), a merge group; R2, the replacement of
# shard:x86-64-2; R3, a reconcile replacement of browser-report; and this run, 47600000300. Beside
# them, runs named as replacements of R0 that are not: X1, dispatched by an App; X2, which lists no
# shard plan, as a refused replacement does not; X3, whose plan is of another base; X4, named as a
# replacement of another run. R0 and R2 both upload bazel-results-shard-x86-64-2-1, as the lost
# entry and its replacement do, and each its browser row lists, browser-rows-<entry>-1, which the
# shard job's row comparison reads through the third argument.
#
# Each case is one check that holds on the script and fails on its control, a broken copy of the
# script under $work/controls (or the script behind a gh that drops --paginate). The
# history-completeness cases, which run first and alone with the argument history-completeness,
# hide R2 and R3 behind 1000 later dispatches, or serve a list that counts more runs than it lists
# distinct, or 1000 in one second; the short and exact-second cases' control is the script beside
# a copy of gh-runs-list.sh that ignores total_count.
#
# Run from anywhere: .github/scripts/ci-replacement-family.test.sh [history-completeness]
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
captured=$script_dir/testdata/ci-replacement/run-47251097814.json
# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"
# shellcheck source=.github/scripts/ci-step-test-lib.sh
source "$script_dir/ci-step-test-lib.sh"

case ${1:-} in
  "" | history-completeness) ;;
  *) echo "usage: $0 [history-completeness]" >&2; exit 2 ;;
esac

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

H=$(printf 'a%.0s' {1..40})
B=$(printf 'b%.0s' {1..40})
R0=47251097814 R2=47600000212 R3=47600000213 SELF=47600000300
X1=47600000221 X2=47600000222 X3=47600000223 X4=47600000224
bot='github-actions[bot]'
branch=$(jq -r .head_branch "$captured")

# The case directory the stand-in reads: $work/gh.
gh_dir=$work/gh
mkdir -p "$gh_dir"
# run <id> <event> <actor> <name>: run-<id>.json, the captured run with those fields, at H.
run() {
  jq --argjson id "$1" --arg event "$2" --arg actor "$3" --arg name "$4" --arg head "$H" \
    '.id = $id | .event = $event | .head_sha = $head | .head_commit.id = $head | .display_title = $name
     | .actor.login = $actor | .triggering_actor.login = $actor' "$captured" > "$gh_dir/run-$1.json"
}
# artifact <run> <artifact id> <name> <file> <content>: one artifact of the run, whose zip holds the
# file.
artifact() {
  mkdir -p "$gh_dir/zip-$2/$(dirname "$4")"
  printf '%s\n' "$5" > "$gh_dir/zip-$2/$4"
  [ -f "$gh_dir/artifacts-$1.json" ] || echo '[]' > "$gh_dir/artifacts-$1.json"
  jq --argjson id "$2" --arg name "$3" \
    '. + [{id: $id, name: $name, expired: false, archive_download_url: "https://api.github.com/repos/cybermonklabs/legion/actions/artifacts/\($id)/zip"}]' \
    "$gh_dir/artifacts-$1.json" > "$gh_dir/a.json" && mv "$gh_dir/a.json" "$gh_dir/artifacts-$1.json"
}
plan_of() { jq -cn --arg head "$H" --arg base "$1" '{head: $head, ci_base_sha: $base, registry_mode: "head", shard: [], browser: [], lint: []}'; }
named() { printf 'CI replacement: run %s, work %s, attempt 1, head %s%s' "$1" "$2" "$H" "${3:-}"; }

run "$R0" merge_group "$bot" CI
artifact "$R0" 101 shard-plan shard-plan.json "$(plan_of "$B")"
artifact "$R0" 102 bazel-results-shard-x86-64-1-1 shard-x86-64-0000/manifest.json 'R0 x86-64-1'
artifact "$R0" 103 bazel-results-shard-x86-64-2-1 shard-x86-64-0000/manifest.json 'R0 x86-64-2, lost'
artifact "$R0" 104 merge-group-work merge-group-work.json '{}'
artifact "$R0" 105 browser-rows-x86-64-1-1 d000001/test.outputs/rows/shard-1.ran.jsonl 'R0 shard-1'
run "$R2" workflow_dispatch "$bot" "$(named "$R0" shard:x86-64-2)"
artifact "$R2" 201 shard-plan shard-plan.json "$(plan_of "$B")"
artifact "$R2" 202 bazel-results-shard-x86-64-2-1 shard-x86-64-0000/manifest.json 'R2 x86-64-2'
artifact "$R2" 203 browser-rows-x86-64-2-1 shard-3.ran.jsonl 'R2 shard-3'
run "$R3" workflow_dispatch "$bot" "$(named "$R0" browser-report ' reconcile')"
artifact "$R3" 301 shard-plan shard-plan.json "$(plan_of "$B")"
artifact "$R3" 302 bazel-results-browser-alone-1 alone-0000/manifest.json 'R3 alone'
run "$SELF" workflow_dispatch "$bot" "$(named "$R0" shard:x86-64-1)"
run "$X1" workflow_dispatch 'legion-implementer[bot]' "$(named "$R0" shard:x86-64-2)"
artifact "$X1" 401 shard-plan shard-plan.json "$(plan_of "$B")"
artifact "$X1" 402 bazel-results-shard-x86-64-2-1 shard-x86-64-0000/manifest.json 'X1'
artifact "$X1" 403 browser-rows-x86-64-2-1 shard-3.ran.jsonl 'X1 shard-3'
run "$X2" workflow_dispatch "$bot" "$(named "$R0" shard:x86-64-2)"
artifact "$X2" 501 bazel-results-shard-x86-64-2-1 shard-x86-64-0000/manifest.json 'X2'
run "$X3" workflow_dispatch "$bot" "$(named "$R0" shard:x86-64-2)"
artifact "$X3" 601 shard-plan shard-plan.json "$(plan_of "$(printf 'c%.0s' {1..40})")"
artifact "$X3" 602 bazel-results-shard-x86-64-2-1 shard-x86-64-0000/manifest.json 'X3'
run "$X4" workflow_dispatch "$bot" "$(named 47251097999 shard:x86-64-2)"
artifact "$X4" 701 shard-plan shard-plan.json "$(plan_of "$B")"
for id in "$R2" "$R3" "$SELF" "$X1" "$X2" "$X3" "$X4"; do cat "$gh_dir/run-$id.json"; done | jq -s . > "$gh_dir/runs.json"
plan_of "$B" > "$work/plan.json"

# The controls: copies of the script beside gh-read.sh and gh-runs-list.sh, each with one test
# taken out.
mkdir -p "$work/controls"
cp "$script_dir/gh-read.sh" "$script_dir/gh-runs-list.sh" "$work/controls/"
# control <name> <sed program>: the copy $work/controls/<name>.sh.
control() {
  sed "$2" "$script_dir/ci-replacement-family.sh" > "$work/controls/$1.sh"
  chmod +x "$work/controls/$1.sh"
  if cmp -s "$script_dir/ci-replacement-family.sh" "$work/controls/$1.sh"; then check "the control $1 changes the script" false; fi
  bash -n "$work/controls/$1.sh" || check "the control $1 is a script bash reads" false
}
# name-only reads a candidate on through its run object's mismatch; no-plan-check reads one on
# through a missing shard plan or a plan that is no replay; one-directory downloads every run into
# one directory; list-as-empty takes a refused runs list for an empty one; any-replaced takes any
# run as the replaced one; no-names downloads the default artifacts whatever the third argument
# names; any-default downloads every artifact where no third argument is given.
control name-only '/not a replacement.s: not a source"$/{n;s/^    continue$/    :/}'
control no-plan-check '/lists no one unexpired shard-plan, which/{n;s/^    continue$/    :/}; /is no replay of the plan of run/{n;s/^    continue$/    :/}'
control one-directory 's/^  dir=\$out\/\$id$/  dir=$out\/all/'
control list-as-empty 's/^  fail "the read of the workflow_dispatch runs of ci.yaml on \$branch at \$head failed"$/  : > "$work\/runs.lines"/'
control any-replaced 's/^  fail "run \$replaced, which this run replaces, is a .*$/  true/'
control zip-skipped 's/^      fail "the read of run \$id.s artifact \$artifact failed"$/      continue/'
control no-names 's/^artifacts=\${3:-\(.*\)}$/artifacts="\1"/'
control any-default 's/^artifacts=\${3:-.*}$/artifacts=${3:-.}/'
drop_paginate_shim "$work/shims/drop-paginate" "$script_dir/testdata/ci-replacement-family/gh"
mkdir -p "$work/bin"
ln -s "$script_dir/testdata/ci-replacement-family/gh" "$work/bin/gh"

# family [<script>] [NAME=value]...: runs the script (or a control) once into a fresh <out>, with
# $artifact_names as its third argument where that is set; sets status, out, err and calls.
artifact_names=
runs=0
family() {
  local script=$script_dir/ci-replacement-family.sh path=$work/bin
  case ${1:-} in
    *.sh) script=$1; shift ;;
    shim) path=$work/shims/drop-paginate:$work/bin; shift ;;
  esac
  runs=$((runs + 1))
  out=$work/out-$runs
  : > "$work/gh.log"
  status=0
  env PATH="$path:$PATH" CI_FAMILY_GH_DIR="$gh_dir" CI_FAMILY_GH_LOG="$work/gh.log" GH_RETRY_SECONDS=0 \
    GH_TOKEN=stand-in GITHUB_REPOSITORY=cybermonklabs/legion GITHUB_REF="refs/heads/$branch" GITHUB_SHA="$H" \
    GITHUB_RUN_ID=$SELF REPLACES_RUN=$R0 "$@" timeout 120 "$script" "$out" "$work/plan.json" ${artifact_names:+"$artifact_names"} \
    > "$work/stdout" 2> "$work/err" || status=$?
  err=$(<"$work/err")
  calls=$(<"$work/gh.log")
}
# the_family: the sources file names R0, R2 and R3, each in its own directory under <out>, the
# replaced run first, and each directory holds that run's results artifacts alone, each in a
# directory of its name: R0's and R2's x86-64-2 apart, and no other run's.
the_family() {
  [ "$status" -eq 0 ] &&
    [ "$(cat "$out/sources" 2> /dev/null)" = "$R0=$out/$R0"$'\n'"$R2=$out/$R2"$'\n'"$R3=$out/$R3" ] &&
    [ "$(cat "$out/$R0/bazel-results-shard-x86-64-2-1/shard-x86-64-0000/manifest.json" 2> /dev/null)" = 'R0 x86-64-2, lost' ] &&
    [ "$(cat "$out/$R2/bazel-results-shard-x86-64-2-1/shard-x86-64-0000/manifest.json" 2> /dev/null)" = 'R2 x86-64-2' ] &&
    [ "$(cat "$out/$R3/bazel-results-browser-alone-1/alone-0000/manifest.json" 2> /dev/null)" = 'R3 alone' ] &&
    [ "$(cd "$out" && find . -mindepth 2 -maxdepth 2 | LC_ALL=C sort | tr '\n' ' ')" = \
      "./$R0/bazel-results-shard-x86-64-1-1 ./$R0/bazel-results-shard-x86-64-2-1 ./$R2/bazel-results-shard-x86-64-2-1 ./$R3/bazel-results-browser-alone-1 " ] &&
    echo true || echo false
}
# the_rows_family: with the third argument ^browser-rows-, the same sources, each directory holding
# that run's browser row lists alone, as each run uploaded them: no results artifact, and nothing
# of X1, whose App dispatch is no source.
the_rows_family() {
  [ "$status" -eq 0 ] &&
    [ "$(cat "$out/sources" 2> /dev/null)" = "$R0=$out/$R0"$'\n'"$R2=$out/$R2"$'\n'"$R3=$out/$R3" ] &&
    [ "$(cat "$out/$R0/browser-rows-x86-64-1-1/d000001/test.outputs/rows/shard-1.ran.jsonl" 2> /dev/null)" = 'R0 shard-1' ] &&
    [ "$(cat "$out/$R2/browser-rows-x86-64-2-1/shard-3.ran.jsonl" 2> /dev/null)" = 'R2 shard-3' ] &&
    [ "$(cd "$out" && find . -mindepth 2 -maxdepth 2 | LC_ALL=C sort | tr '\n' ' ')" = \
      "./$R0/browser-rows-x86-64-1-1 ./$R2/browser-rows-x86-64-2-1 " ] &&
    echo true || echo false
}
# row <description> <control> <predicate> [<family argument>]...: the predicate holds over the
# script's run and fails over the control's.
row() {
  local description=$1 control=$2 predicate=$3 result
  shift 3
  family "$@"
  result=$("$predicate")
  if [ "$result" = true ]; then
    if [ "$control" = shim ]; then family shim "$@"; else family "$work/controls/$control.sh" "$@"; fi
    if [ "$("$predicate")" = true ]; then
      echo "    negative control $control: the case holds over it too" >&2
      result=false
    fi
  fi
  check "$description [control: $control]" "$result"
}

# The count is over the whole filtered population, not just candidate names. Later unrelated
# dispatches can hide older validated replacements behind GitHub's 1000-row ceiling.
# history_refused: the family read fails with its existing error for the runs list.
history_refused() {
  [ "$status" -eq 1 ] &&
    [[ $err == *"::error::ci-replacement-family.sh: the read of the workflow_dispatch runs of ci.yaml on "* ]] &&
    echo true || echo false
}
# The short and exact-second cases' control: the script beside gh-read.sh and a copy of
# gh-runs-list.sh that takes every answer as listed whole, its distinct runs as its count, and so
# never reads total_count. A text the helper does not hold exactly once, or a copy equal to the
# helper, leaves no copy of the script, and the control fails.
ignored=$work/ignore-total-count
mkdir -p "$ignored"
cp "$script_dir/gh-read.sh" "$ignored/"
if exact_copy "$script_dir/gh-runs-list.sh" "$ignored/gh-runs-list.sh" \
  '        | if $total < $cap then "listed\t\($total)\t\($distinct)"' \
  '        | if true then "listed\t\($distinct)\t\($distinct)"' 2> "$work/ignore-total-count.why" &&
  ! cmp -s "$script_dir/gh-runs-list.sh" "$ignored/gh-runs-list.sh"; then
  cp "$script_dir/ci-replacement-family.sh" "$ignored/"
else
  echo "    control ignore-total-count has no copy: $(cat "$work/ignore-total-count.why")" >&2
fi
# ignore_total_count_fails: the shape's case fails on that copy.
ignore_total_count_fails() {
  local held_result
  if [ ! -x "$ignored/ci-replacement-family.sh" ]; then
    check "negative control: the copy of gh-runs-list.sh that ignores total_count fails it (no copy)" false
    return
  fi
  family "$ignored/ci-replacement-family.sh"
  held_result=$(held "$result" "$(history_refused)")
  check "negative control: the copy of gh-runs-list.sh that ignores total_count fails it" "$held_result"
}
history_completeness() {
  local shape result
  cp "$gh_dir/runs.json" "$work/family-runs.json"
  for shape in splittable short duplicate exact-second; do
    echo "case: history-completeness replacement family $shape"
    jq --arg shape "$shape" --argjson r2 "$R2" --argjson r3 "$R3" --argjson self "$SELF" '
      map(select(.id == $r2 or .id == $r3)) as $sources
      | $sources[0] as $template
      | (if $shape == "splittable" or $shape == "exact-second" then 1000 else 1 end) as $count
      | [range($count) as $i | $template
          | .id = ($self + 1000 + $i) | .display_title = "CI unrelated dispatch"
          | .created_at = (($template.created_at | fromdateiso8601)
              + (if $shape != "exact-second" and $i < 500 then 600 else 1200 end) | todateiso8601)] as $later
      | {workflow_runs: ((if $shape == "exact-second" then [] else $sources end) + $later),
         history_omit_ids: (if $shape == "short" or $shape == "duplicate" then [$r2] else [] end),
         history_duplicate_ids: (if $shape == "duplicate" then [$later[0].id] else [] end)}' \
      "$work/family-runs.json" > "$gh_dir/runs.json"
    family
    if [ "$shape" = splittable ]; then
      check "the older validated R2 and R3 remain sources behind 1000 later dispatches" "$(the_family)"
    else
      result=$([ "$status" -eq 1 ] &&
        [[ $err == *"::error::ci-replacement-family.sh: the read of the workflow_dispatch runs of ci.yaml on "* ]] &&
        echo true || echo false)
      check "$shape history fails the family read instead of accepting only the visible sources" "$result"
      [ "$shape" = duplicate ] || ignore_total_count_fails
    fi
  done
  cp "$work/family-runs.json" "$gh_dir/runs.json"
}

history_completeness
if [ "${1:-}" = history-completeness ]; then
  summary "the replacement family requires a whole count-checked filtered run history"
  exit 0
fi

echo "case: the stand-in gh answers a list only to an explicit, paginated GET"
probe() { CI_FAMILY_GH_DIR=$gh_dir "$script_dir/testdata/ci-replacement-family/gh" "$@" > /dev/null 2>&1 && echo 0 || echo $?; }
check "a runs read with --paginate -X GET is answered, one without either refused" \
  "$(is "$(probe api --paginate -X GET repos/o/r/actions/workflows/ci.yaml/runs -f per_page=100)|$(probe api -X GET repos/o/r/actions/workflows/ci.yaml/runs -f per_page=100)|$(probe api --paginate repos/o/r/actions/workflows/ci.yaml/runs -f per_page=100)" "0|2|2")"

echo "case: the family is the replaced run and each validated replacement, each read into a directory of its own"
row "R0, R2 and the reconcile R3, each downloaded apart; X1's App dispatch is no source" name-only the_family
row "X2, which lists no shard plan, and X3, whose plan is of another base, are no sources" no-plan-check the_family
row "R0's and R2's x86-64-2 kept apart, never one directory" one-directory the_family
row "with no third argument, the results artifacts alone: no row list and no other artifact" any-default the_family
artifact_names='^browser-rows-'
row "the third argument names the artifacts each source's directory holds: the row lists alone" no-names the_rows_family
artifact_names=
# lists_whole: the runs list and each artifacts list were read with --paginate, an explicit GET
# (-X GET, --method GET or --method=GET, as ci-step-test-lib.sh's list check takes it), 100 a page.
lists_whole() {
  local line
  for route in "actions/workflows/ci.yaml/runs" "actions/runs/$R0/artifacts" "actions/runs/$R2/artifacts"; do
    line=$(grep -F -- "$route" <<<"$calls" | head -n 1)
    if [[ " $line " != *" --paginate "* || " $line " != *" per_page=100 "* ]] ||
      ! grep -Eq -- '(^| )(-X GET|--method GET|--method=GET)( |$)' <<<"$line"; then
      echo false
      return
    fi
  done
  the_family
}
row "the runs and artifacts lists are read whole, as explicit GETs, 100 a page" shim lists_whole

echo "case: a read that fails, or a replaced run that is not the group's, fails the step"
refused_step() { [ "$status" -eq 1 ] && [[ $err == *"::error::ci-replacement-family.sh: "* ]] && echo true || echo false; }
row "the runs list refused at every attempt: the step fails" list-as-empty refused_step CI_FAMILY_GH_REFUSE=actions/workflows/ci.yaml/runs
jq '.event = "pull_request"' "$gh_dir/run-$R0.json" > "$work/run-pr.json"
cp "$gh_dir/run-$R0.json" "$work/run-r0.json"
cp "$work/run-pr.json" "$gh_dir/run-$R0.json"
row "a replaced run that is a pull_request run: the step fails" any-replaced refused_step
cp "$work/run-r0.json" "$gh_dir/run-$R0.json"
row "an artifact's zip refused at every attempt: the step fails" zip-skipped refused_step CI_FAMILY_GH_REFUSE=actions/artifacts/202

echo "case: a usage error exits 2"
mkdir -p "$work/taken"
status=0
GITHUB_REPOSITORY=x GITHUB_REF=x GITHUB_SHA=x GITHUB_RUN_ID=1 REPLACES_RUN=1 "$script_dir/ci-replacement-family.sh" "$work/taken" "$work/plan.json" 2> /dev/null || status=$?
check "an <out> that exists already" "$(is "$status" 2)"

summary "ci-replacement-family.sh takes the replaced run and its validated replacements as sources, each read apart"
