#!/usr/bin/env bash
# The family read of a replacement run (Decision 36): the runs whose results a job of that run
# reads besides its own, browser-report's shard and browser results, and the shard job's row lists
# (shard-owed.sh rows). A replacement runs again the one unit its replaced merge_group run lost, so
# the work the group owes is spread over the replaced run and every validated replacement of it,
# at its head. This script finds those runs, takes each as a source only once it has validated it,
# and downloads each source's artifacts that the job reads (by default bazel-results-shard-* and
# bazel-results-browser-*) into a directory of that run's own, apart from every other run's, so no
# artifact name of one run is ever read as another's.
#
#   .github/scripts/ci-replacement-family.sh <out> <plan> [<artifacts>]
#
# <plan> is this run's shard-plan.json, the replay of the replaced run's plan that its changes job
# wrote. <out> must not exist yet. <artifacts> is the names of the artifacts to download, a jq
# regular expression, `^bazel-results-(shard|browser)-` where it is not given. The script writes
# <out>/<run id>/ for each source, each artifact in a directory of its name, and <out>/sources, one
# `<run id>=<out>/<run id>` a line, the replaced run first: each line is one `--source` of
# `bazel-shards report-skips` and of //packages/dispatch:e2e_report_merge. This run's own results
# are not among them; the job downloads those itself.
#
# The sources:
#   - the replaced run, REPLACES_RUN: a merge_group run of .github/workflows/ci.yaml on this run's
#     queue branch at GITHUB_SHA, as changes' selector (ci-replacement.sh) found it;
#   - each other replacement of it: the runs of ci.yaml listed for this head, branch and event
#     workflow_dispatch whose name (ci.yaml's run-name) is `CI replacement: run <REPLACES_RUN>,
#     work <work>, attempt <n>, head <GITHUB_SHA>`, the word reconcile after it where that input
#     was true. <work> is the exact unit and may hold a colon. A name only finds a candidate. A
#     candidate is a source only where its own run object shows a workflow_dispatch of ci.yaml on
#     this branch at this head by github-actions[bot] as both actor and triggering actor, and its
#     own record holds: it lists exactly one unexpired shard-plan, which only a replacement that
#     changes' selector accepted uploads, of this head, and of the base and registry mode of <plan>,
#     as a replay of the replaced run's plan is. Every other candidate is passed over, named in a
#     notice, and read no further; this run (GITHUB_RUN_ID) is never a source of its own.
# A run that has not ended is still a source: report-skips and the report merge read an
# invocation it has not finished as incomplete evidence, never as a pass.
#
# Every read goes through gh-read.sh's gh_read, each list an explicit GET of every page, 100 a
# page, and the runs list through gh-runs-list.sh's gh_runs_list, which reads it whole: GitHub lists
# at most 1000 runs for one filtered query, though its total_count counts them all, so a list cut
# there would hide an older validated replacement. A read refused at every attempt, a list or zip
# that cannot be read (a runs list that cannot be read whole among them), and a replaced run that
# is not the group's fail the step (exit 1, an ::error:: line naming it), since a family read in
# part could pass on evidence it never saw. A usage error exits 2.
#
# Its environment: REPLACES_RUN, the run this one replaces (changes' output replaces_run);
# GH_TOKEN, with actions: read; and the runner's GITHUB_REPOSITORY, GITHUB_REF, GITHUB_SHA and
# GITHUB_RUN_ID.
# Its tests are in ci-replacement-family.test.sh.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/gh-read.sh
source "$script_dir/gh-read.sh"
# shellcheck source=.github/scripts/gh-runs-list.sh
source "$script_dir/gh-runs-list.sh"

if [ "$#" -lt 2 ] || [ "$#" -gt 3 ] || [ -e "$1" ] || [ ! -f "$2" ]; then
  echo "::error::usage: ci-replacement-family.sh <out, which must not exist> <this run's shard-plan.json> [<artifact names, a jq regular expression>]" >&2
  exit 2
fi
out=$1
plan=$2
artifacts=${3:-^bazel-results-(shard|browser)-}
bot='github-actions[bot]'
repo=${GITHUB_REPOSITORY:?}
head=${GITHUB_SHA:?}
self=${GITHUB_RUN_ID:?}
replaced=${REPLACES_RUN:?}
branch=${GITHUB_REF:?}
branch=${branch#refs/heads/}
[[ $replaced =~ ^[1-9][0-9]*$ ]] || { echo "::error::REPLACES_RUN '$replaced' is no run id" >&2; exit 2; }

# fail <text>: the step fails here, naming why.
fail() {
  echo "::error::ci-replacement-family.sh: $1" >&2
  exit 1
}

base=$(jq -er '.ci_base_sha' "$plan")
registry=$(jq -er '.registry_mode' "$plan")
[ "$(jq -r '.head' "$plan")" = "$head" ] || fail "$plan is of head $(jq -r '.head' "$plan"), not this run's $head"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
mkdir -p "$out"

# run_fields <run object>: path, event, head_branch, head_sha, actor and triggering actor, joined by
# the unit separator.
run_fields() {
  jq -r '[.path, .event, .head_branch, .head_sha, .actor.login, .triggering_actor.login] | map(. // "" | tostring) | join("\u001f")' <<<"$1"
}

# list_artifacts <run id>: every artifact the run lists, one JSON object a line, into
# $work/artifacts-<run id>.lines; fails where the read does.
list_artifacts() {
  gh_read gh api --paginate -X GET "repos/$repo/actions/runs/$1/artifacts" -f per_page=100 \
    --jq '.artifacts[]' > "$work/artifacts-$1.lines"
}

if ! object=$(gh_read gh api "repos/$repo/actions/runs/$replaced"); then
  fail "the read of run $replaced, which this run replaces, failed"
fi
IFS=$'\x1f' read -r path event run_branch run_head _ _ <<<"$(run_fields "$object")"
[ "$path" = .github/workflows/ci.yaml ] && [ "$event" = merge_group ] && [ "$run_branch" = "$branch" ] &&
  [ "$run_head" = "$head" ] ||
  fail "run $replaced, which this run replaces, is a $event run of $path on $run_branch at $run_head, not the merge_group run of .github/workflows/ci.yaml on $branch at $head"
sources=("$replaced")

if ! gh_runs_list --jq '{id, display_title}' "repos/$repo/actions/workflows/ci.yaml/runs" -f event=workflow_dispatch \
  -f branch="$branch" -f head_sha="$head" -f per_page=100 > "$work/runs.lines"; then
  fail "the read of the workflow_dispatch runs of ci.yaml on $branch at $head failed"
fi
name="CI replacement: run $replaced, work "
while IFS=$'\t' read -r id title; do
  [ -n "$id" ] && [ "$id" != "$self" ] && [ "$id" != "$replaced" ] || continue
  [[ $title == "$name"* ]] || continue
  if ! [[ ${title#"$name"} =~ ^.+,\ attempt\ [12],\ head\ ${head}(\ reconcile|,\ reconcile)?$ ]]; then
    echo "::notice title=ci replacement family::run $id is named as a replacement of run $replaced, and its name is no replacement's of this head: not a source"
    continue
  fi
  if ! object=$(gh_read gh api "repos/$repo/actions/runs/$id"); then
    fail "the read of run $id, a candidate replacement of run $replaced, failed"
  fi
  IFS=$'\x1f' read -r path event run_branch run_head actor triggering <<<"$(run_fields "$object")"
  if [ "$path" != .github/workflows/ci.yaml ] || [ "$event" != workflow_dispatch ] || [ "$run_branch" != "$branch" ] ||
    [ "$run_head" != "$head" ] || [ "$actor" != "$bot" ] || [ "$triggering" != "$bot" ]; then
    echo "::notice title=ci replacement family::run $id is a $event run of $path on $run_branch at $run_head by $actor (triggered by $triggering), not a replacement's: not a source"
    continue
  fi
  if ! list_artifacts "$id"; then
    fail "the read of the artifacts of run $id, a candidate replacement of run $replaced, failed"
  fi
  url=$(jq -rs '[.[] | select(.name == "shard-plan" and (.expired | not))] | if length == 1 then .[0].archive_download_url else "" end' \
    "$work/artifacts-$id.lines")
  if [ -z "$url" ]; then
    echo "::notice title=ci replacement family::run $id lists no one unexpired shard-plan, which a replacement that changes accepted uploads: not a source"
    continue
  fi
  if ! gh_read_to "$work/plan-$id.zip" gh api "$url"; then
    fail "the read of run $id's shard-plan failed"
  fi
  if ! record=$(unzip -p "$work/plan-$id.zip" shard-plan.json 2> /dev/null) ||
    ! jq -e --arg head "$head" --arg base "$base" --arg registry "$registry" \
      '.head == $head and .ci_base_sha == $base and .registry_mode == $registry' <<<"$record" > /dev/null 2>&1; then
    echo "::notice title=ci replacement family::run $id's shard-plan is no replay of the plan of run $replaced at $head over base $base: not a source"
    continue
  fi
  sources+=("$id")
done < <(jq -r '[.id, .display_title] | @tsv' "$work/runs.lines")

: > "$out/sources"
for id in "${sources[@]}"; do
  dir=$out/$id
  mkdir -p "$dir"
  if [ ! -f "$work/artifacts-$id.lines" ] && ! list_artifacts "$id"; then
    fail "the read of the artifacts of run $id failed"
  fi
  while IFS=$'\t' read -r artifact url; do
    [ -n "$artifact" ] || continue
    zip=$work/artifact.zip
    if [ "$artifact" = shard-plan ] && [ -f "$work/plan-$id.zip" ]; then
      # A replacement's one unexpired shard-plan is the zip its validation above downloaded.
      zip=$work/plan-$id.zip
    elif ! gh_read_to "$zip" gh api "$url"; then
      fail "the read of run $id's artifact $artifact failed"
    fi
    mkdir "$dir/$artifact"
    unzip -q "$zip" -d "$dir/$artifact" || fail "run $id's artifact $artifact is no zip this step can read"
  done < <(jq -r --arg artifacts "$artifacts" 'select((.expired | not) and (.name | test($artifacts))) | [.name, .archive_download_url] | @tsv' \
    "$work/artifacts-$id.lines")
  printf '%s=%s\n' "$id" "$dir" >> "$out/sources"
done
echo "::notice title=ci replacement family::the sources of this replacement of run $replaced besides this run: ${sources[*]}"
