#!/usr/bin/env bash
# Tests for `.github/scripts/ci-replacement.sh`, the selector of the merge queue's replacement run
# (plan of INFRA-7843, task `#replacement`, Decisions 35, 40 and 42): it accepts only the dispatch
# that INFRA-7845's producer makes for a merge-group run that lost one unit of its work, and hands
# the planner that unit and the base the group's own run measured against.
#
# The interface these cases fix, which `#replacement` builds to:
#   Run:          from the checkout's root: .github/scripts/ci-replacement.sh, as ci-request.sh hands
#                 it every workflow_dispatch that names replaces-run or attempt, or reconcile=true
#                 (ci-request.test.sh holds that hand-off), with the same environment.
#   Environment:  JOB (the unit), REPLACES_RUN, ATTEMPT, RECONCILE (`true` or `false`) and
#                 MIGRATION_BASE, the dispatch's inputs; PULL_REQUEST, HEAD_SHA, ISSUE, CHECK,
#                 TWO_BUILDS_PREVIOUS and FORMAL_MODELS_DEEP, which a replacement leaves empty (or
#                 `false`); GH_TOKEN and STEP_TIMEOUT_MINUTES, for gh-read.sh; and the runner's
#                 GITHUB_EVENT_NAME, GITHUB_ACTOR, GITHUB_TRIGGERING_ACTOR, GITHUB_REF, GITHUB_SHA,
#                 GITHUB_REPOSITORY, GITHUB_OUTPUT and RUNNER_TEMP.
#   Reads:        through gh-read.sh's gh_read: the replaced run (`repos/<repo>/actions/runs/<id>`),
#                 its latest jobs and its artifacts, each list `gh api --paginate -X GET` with
#                 `per_page=100`, and the zips of its unexpired `merge-group-work` and `shard-plan`
#                 artifacts (their archive_download_url); the checked-out commit; and, for a record
#                 whose base_source is none alone, main as the checkout's origin holds it, once.
#   The record:   merge-group-work.json in the artifact `merge-group-work`, in the format of
#                 INFRA-7845's spec v28: {"base_sha": <40 hex or null>, "base_source": "shard-plan" |
#                 "changes-base" | "none", "event_base_sha": <40 hex>, "head_sha": <40 hex>,
#                 "changes": {"result": <the replaced run's changes result>}}.
#   The unit:     JOB is `shard:<entry>`, `browser:<entry>` or `lint:<entry>` (the jobs API names
#                 their jobs `shard (<entry>)`, `browser (<entry>)` and, on a merge group, `lint`),
#                 `browser-report`, `priority-conflicts`, or `changes`; pr-title is never replaced.
#                 The replaced run's latest jobs must show that unit's job lost: completed, and
#                 neither success nor skipped.
#   Outputs:      $GITHUB_OUTPUT, each in the delimiter form. Accepted:
#                   dispatch_mode   replacement
#                   requested_job   the unit, as JOB names it (the planner's --requested-job)
#                   replaces_run    the replaced run's id
#                   base_sha        the base the replacement's base step and base-reading targets
#                                   read: the record's base_sha, or the fresh choice of a record
#                                   whose base_source is none
#                   event_base_sha  the record's event_base_sha; with replaces_run and base_sha, the
#                                   group's identity, which priority-conflicts reads
#                   replaces_plan   for every unit but changes: the path of the replaced run's
#                                   shard-plan.json, unchanged, with its label directory beside it
#                                   (the planner's --replaces-plan)
#                   main_sha        for the fresh choice alone: the main commit its base was found
#                                   from
#                 and, for the fresh choice, $RUNNER_TEMP/ci-replacement-choice.json, {"base_sha",
#                 "main_sha", "head_sha", "replaces_run"}, written before any output. Refused:
#                 dispatch_mode=refused and a refusal naming the cause, and no other output.
#   Exit status:  0 for an acceptance and for a refusal; a missing, unknown or inconsistent record
#                 and a failed read are refusals.
#
# The data: the captures of edbe0750:tests/ci/ci-ok-replace/ that the cases read are copied
# unchanged into testdata/ci-replacement/ with their README; DERIVED.md there names every file the
# harness derives from them, here or there. Every record is derived from spec v28's format, never
# captured: no run holds a merge-group-work artifact before INFRA-7800's producer side pull request
# merges (Decision 42, option A). So is every shard plan, from the planner's schema
# (tools/bazelci/cmd/bazel-shards's package doc).
#
# Each case runs the selector once in a fixture root of its own: a clone of a repository this
# harness builds, standing in for GitHub's, whose main is M1 or, once main moved, G; the checkout at
# H, the group's head, whose parents are G, the head of the group ahead, then M1. The record's base
# is B = M1, its event base E = G. The root holds .github/scripts as a directory of links to this
# directory's files, and testdata/ci-replacement/gh first on PATH, which answers the replaced run,
# its jobs, its artifacts and their zips from the case's directory.
#
# The selector does not exist when these cases are written, so each case is one check, failing by
# its own line until it exists. A case's control is a broken copy of the step under
# $work/controls: the selector run after a wrapper that gives it what the test the case guards
# would refuse, or followed by a snippet that changes what it wrote as a selector without that
# test would write it. A case passes only when it holds on the selector and fails on that copy.
#
# Run from anywhere: .github/scripts/ci-replacement.test.sh
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
fixtures=$script_dir/testdata/ci-replacement

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

present=''
if [ -f "$script_dir/ci-replacement.sh" ]; then
  present=yes
else
  echo "ci-replacement.sh is absent beside this harness, so every case below fails, one line each"
fi

bot='github-actions[bot]'
replaced=47251097814
queue_branch=$(jq -r .head_branch "$fixtures/run-$replaced.json")

# The history: M0 and M1 on main, G (the group ahead's head) on M1, H (this group's head) on G.
# origin-main holds main at M1, the main the group's run measured against; origin-moved holds main
# at G, as once the group ahead merged.
git_() {
  GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 GIT_AUTHOR_NAME=ci GIT_AUTHOR_EMAIL=ci@example.invalid \
    GIT_COMMITTER_NAME=ci GIT_COMMITTER_EMAIL=ci@example.invalid git "$@"
}
git_ init -q -b main "$work/history"
for name in M0 M1; do git_ -C "$work/history" commit -q --allow-empty -m "$name"; done
M1=$(git_ -C "$work/history" rev-parse HEAD)
git_ -C "$work/history" checkout -q -b group-ahead
git_ -C "$work/history" commit -q --allow-empty -m G
G=$(git_ -C "$work/history" rev-parse HEAD)
git_ -C "$work/history" checkout -q -b group
git_ -C "$work/history" commit -q --allow-empty -m H
H=$(git_ -C "$work/history" rev-parse HEAD)
for origin in main moved; do
  git_ clone -q --bare "$work/history" "$work/origin-$origin"
  git_ -C "$work/origin-$origin" update-ref "refs/heads/$queue_branch" "$H"
  git_ -C "$work/origin-$origin" config uploadpack.allowAnySHA1InWant true
done
git_ -C "$work/origin-main" update-ref refs/heads/main "$M1"
git_ -C "$work/origin-moved" update-ref refs/heads/main "$G"
B=$M1
E=$G

# The replaced run, derived at run time from the captured run-47251097814.json: its head_sha (and
# head_commit.id) set to H, the commit of this harness's history its queue branch names. And one
# variant for each field a case changes, each made from that one.
run_like() {
  jq --arg head "$H" ".head_sha = \$head | .head_commit.id = \$head | $2" "$fixtures/run-$replaced.json" > "$work/run-$1.json"
  echo "$work/run-$1.json"
}
run_ok=$(run_like ok .)
run_path=$(run_like path '.path = ".github/workflows/ci-results.yaml"')
run_event=$(run_like event '.event = "pull_request"')
run_branch=$(run_like branch '.head_branch = "gh-readonly-queue/main/pr-6862-6fe28d84be4f4a4ccd6f4fb80383bc728cd6e6c1"')
run_head=$(run_like head ".head_sha = \"$G\"")

# The replaced run's jobs: jobs-47251097814-entries.json (DERIVED.md), its jobs under the names of
# the configured graph's ci.yaml, with every job but ci-ok ended success and the named ones lost,
# each with the status, conclusion and steps of the captured `test / test` job of that run, which
# ended cancelled. jobs_losing <name>...: such a file, echoes its path.
lost_job=$(jq -c '.[] | select(.name == "test / test")' "$fixtures/jobs-$replaced.json")
jobs_losing() {
  local file
  file=$work/jobs-$(printf '%s' "$*" | tr -c 'A-Za-z0-9' '-').json
  jq --argjson lost "$lost_job" --args '$ARGS.positional as $names
    | map(.name as $name | if $name == "ci-ok" then . elif any($names[]; . == $name) then
        .status = $lost.status | .conclusion = $lost.conclusion | .steps = $lost.steps
        | .started_at = $lost.started_at | .completed_at = $lost.completed_at
      else .conclusion = "success" end)' "$@" < "$fixtures/jobs-$replaced-entries.json" > "$file"
  echo "$file"
}

# A shard plan of the replaced run, derived from the planner's schema: head H, ci_base_sha B, the
# entries x86-64-1, x86-64-2 and arm64-1 of shard, alone and embedder of browser, and lint of lint,
# each with one group and its label file. write_plan <dir> [<jq update>] writes shard-plan.json and
# shard-plan-labels/ into <dir>.
write_plan() {
  local dir=$1 entry
  mkdir -p "$dir"
  jq -n --arg head "$H" --arg base "$B" '
    def group($entry; $configuration; $count): {configuration: $configuration, command: "test", startup_flags: [],
      flags: [], labels_file: "shard-plan-labels/\($entry)/\($configuration).txt", count: $count};
    def entry($name; $arch; $configuration; $count):
      {entry: $name, architecture: $arch, runs_on: (if $arch == "x86-64" then "ubuntu-24.04" else "ubuntu-24.04-arm" end),
       groups: [group($name; $configuration; $count)]};
    {head: $head, ci_base_sha: $base, registry_mode: "head", query_seconds: 1,
     shard: [entry("x86-64-1"; "x86-64"; "x86-64"; 2), entry("x86-64-2"; "x86-64"; "x86-64"; 2), entry("arm64-1"; "arm64"; "arm64-envoy"; 1)],
     browser: [entry("alone"; "x86-64"; "browser-alone"; 1), entry("embedder"; "x86-64"; "browser-embedder"; 1)],
     lint: [entry("lint"; "arm64"; "lint"; 1)]}' | jq "${2:-.}" > "$dir/shard-plan.json"
  for entry in x86-64-1/x86-64:'//docs:docs_test //pi-envoy:test' x86-64-2/x86-64:'//tools/fallback:test //x86/two:test' \
    arm64-1/arm64-envoy:'//packages/envoy/internal/cipher:cipher_test' alone/browser-alone:'//packages/dispatch:e2e_chromium_alone' \
    embedder/browser-embedder:'//packages/dispatch:e2e_embedder' lint/lint:'//.github/ci/jobs:lint_steps'; do
    mkdir -p "$dir/shard-plan-labels/${entry%%/*}"
    tr ' ' '\n' <<<"${entry#*:}" > "$dir/shard-plan-labels/${entry%%:*}.txt"
  done
}
# The plan a fresh split would give: the same entries, with x86-64-1's labels split otherwise.
write_plan "$work/resplit"
printf '//docs:docs_test\n' > "$work/resplit/shard-plan-labels/x86-64-1/x86-64.txt"
printf '//pi-envoy:test\n//tools/fallback:test\n//x86/two:test\n' > "$work/resplit/shard-plan-labels/x86-64-2/x86-64.txt"
jq '.shard[0].groups[0].count = 1 | .shard[1].groups[0].count = 3' "$work/resplit/shard-plan.json" > "$work/resplit/p.json"
mv "$work/resplit/p.json" "$work/resplit/shard-plan.json"

# A case's directory: the artifacts list (artifacts-47251097814-replacement.json, DERIVED.md:
# shard-plan, id 15801827088, and merge-group-work, id 15801827089) and a zip-<id>/ directory for
# each, which the stand-in gh zips when asked for that artifact's zip. new_case <name> [<record jq
# update>]: a directory with the plan above and the record, a recorded base from shard-plan, the
# replaced run's changes succeeded, and the record's fields updated by the jq given; echoes it.
plan_id=15801827088
record_id=15801827089
new_case() {
  local dir=$work/cases/$1
  rm -rf "$dir"
  mkdir -p "$dir/zip-$record_id"
  cp "$fixtures/artifacts-$replaced-replacement.json" "$dir/artifacts.json"
  write_plan "$dir/zip-$plan_id"
  jq -n --arg base "$B" --arg event "$E" --arg head "$H" \
    '{base_sha: $base, base_source: "shard-plan", event_base_sha: $event, head_sha: $head, changes: {result: "success"}}' |
    jq "${2:-.}" > "$dir/zip-$record_id/merge-group-work.json"
  echo "$dir"
}
# listing <case> <jq update>: the case's artifacts list updated.
listing() { jq "$2" "$1/artifacts.json" > "$1/a.json" && mv "$1/a.json" "$1/artifacts.json"; }
# The records of a lost changes: changes-base, the base committed before the plan; shard-plan, the
# plan uploaded before changes was lost; none, no base committed.
lost_changes_base='.base_source = "changes-base" | .changes.result = "cancelled"'
lost_changes_plan='.changes.result = "cancelled"'
lost_changes_none='.base_sha = null | .base_source = "none" | .changes.result = "cancelled"'

RUN=.github/scripts/ci-replacement.sh
QUIET=''

# run_selector [NAME=value]...: runs RUN once, as the step runs it, in a fresh fixture root. Each
# NAME=value sets one variable over the defaults below: the producer's replacement of the lost
# shard (x86-64-1) of run 47251097814, by github-actions[bot] on its queue branch at H, attempt 1,
# with migration-base the record's base, over the case new_case gives. CASE=<dir> names the case's
# directory (default: a fresh new_case), ORIGIN=main|moved the stand-in origin (default main),
# CHECKOUT=<sha> the checked-out commit (default GITHUB_SHA) and CHOICE_BLOCKED=1 makes RUNNER_TEMP
# a file, in which no choice file can be written. Sets status, said, err, outputs, forms, calls,
# root, served (the case's directory) and temp (RUNNER_TEMP).
runs=0
run_selector() {
  local arg name origin=main checkout='' blocked=''
  served=''
  local -A env=(
    [GITHUB_EVENT_NAME]=workflow_dispatch [GITHUB_REF]="refs/heads/$queue_branch" [GITHUB_SHA]=$H
    [GITHUB_ACTOR]=$bot [GITHUB_TRIGGERING_ACTOR]=$bot [GITHUB_REPOSITORY]=cybermonklabs/legion
    [GITHUB_REPOSITORY_OWNER]=cybermonklabs [GITHUB_RUN_ID]=47600000200 [GITHUB_RUN_ATTEMPT]=1
    [JOB]=shard:x86-64-1 [REPLACES_RUN]=$replaced [ATTEMPT]=1 [RECONCILE]=false [MIGRATION_BASE]=$B
    [PULL_REQUEST]='' [HEAD_SHA]='' [ISSUE]='' [CHECK]='' [TWO_BUILDS_PREVIOUS]='' [FORMAL_MODELS_DEEP]=false
    [GH_TOKEN]=stand-in-token [STEP_TIMEOUT_MINUTES]=5 [GH_RETRY_SECONDS]=0
    [CI_REPLACEMENT_GH_RUN]=$run_ok [CI_REPLACEMENT_GH_JOBS]=$jobs_shard
  )
  for arg in "$@"; do
    name=${arg%%=*}
    case $name in
      CASE) served=${arg#*=} ;;
      ORIGIN) origin=${arg#*=} ;;
      CHECKOUT) checkout=${arg#*=} ;;
      CHOICE_BLOCKED) blocked=yes ;;
      *) env[$name]=${arg#*=} ;;
    esac
  done
  runs=$((runs + 1))
  [ -n "$served" ] || served=$(new_case "default-$runs-$BASHPID")
  env[CI_REPLACEMENT_GH_ARTIFACTS]=$served/artifacts.json
  root=$(mktemp -d "$work/root.XXXXXX")
  git_ clone -q --no-checkout "$work/origin-$origin" "$root"
  git_ -C "$root" checkout -q --detach "${checkout:-${env[GITHUB_SHA]}}"
  mkdir -p "$root/.github" "$root/_bin" "$root/_tmp"
  ln -s "$script_dir" "$root/.github/scripts"
  ln -s "$fixtures/gh" "$root/_bin/gh"
  temp=$root/_temp
  if [ -n "$blocked" ]; then : > "$temp"; else mkdir -p "$temp"; fi
  : > "$root/output"
  : > "$root/gh.log"
  if [ -f "$served/zip-$record_id/merge-group-work.json" ]; then
    sha256sum "$served/zip-$record_id/merge-group-work.json" > "$root/record.sum"
  else
    : > "$root/record.sum"
  fi
  env[GITHUB_OUTPUT]=$root/output
  env[RUNNER_TEMP]=$temp
  env[CI_REPLACEMENT_GH_LOG]=$root/gh.log
  local vars=(PATH="$root/_bin:$PATH" HOME="$root" TMPDIR="$root/_tmp" GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1)
  for name in "${!env[@]}"; do vars+=("$name=${env[$name]}"); done
  status=0
  (cd "$root" && env -i "${vars[@]}" timeout 120 bash -e -c "$RUN") > "$root/stdout" 2> "$root/stderr" || status=$?
  said=$(<"$root/stdout")
  err=$(<"$root/stderr")
  local read
  read=$(records "$root/output")
  outputs=$(jq -c .outputs <<<"$read")
  forms=$(jq -c .forms <<<"$read")
  every=$(jq -c .every <<<"$read")
  calls=$(<"$root/gh.log")
}
jobs_shard=$(jobs_losing 'shard (x86-64-1)')

# records <file>: the step outputs a GITHUB_OUTPUT file holds, as the runner reads them (a later
# record of a name replaces an earlier one), with the form of each, and every record in the order
# written: one JSON object, {"outputs", "forms", "every"}; a line no record reads goes under
# outputs' key "!unread".
records() {
  python3 - "$1" <<'PY'
import json
import os
import sys

outputs, forms, every = {}, {}, []
if os.path.isfile(sys.argv[1]):
    lines = open(sys.argv[1], encoding="utf-8", newline="").read().split("\n")
    if lines and lines[-1] == "":
        lines.pop()
    at = 0
    while at < len(lines):
        line = lines[at]
        at += 1
        if not line:
            continue
        equals, opens = line.find("="), line.find("<<")
        if opens != -1 and (equals == -1 or opens < equals):
            name, delimiter, value = line[:opens], line[opens + 2:], []
            while at < len(lines) and lines[at] != delimiter:
                value.append(lines[at])
                at += 1
            if at == len(lines):
                outputs.setdefault("!unread", []).append(line)
                break
            at += 1
            outputs[name], forms[name] = "\n".join(value), "delimiter"
            every.append([name, outputs[name]])
        elif equals != -1:
            outputs[line[:equals]], forms[line[:equals]] = line[equals + 1:], "line"
            every.append([line[:equals], line[equals + 1:]])
        else:
            outputs.setdefault("!unread", []).append(line)
print(json.dumps({"outputs": outputs, "forms": forms, "every": every}, sort_keys=True))
PY
}

out() { jq -r --arg name "$1" '.[$name] // empty' <<<"$outputs"; }
holds() { grep -qF -- "$2" <<<"$1" && echo true || echo false; }
all_true() {
  local value
  for value in "$@"; do
    [ "$value" = true ] || { echo false; return 0; }
  done
  echo true
}
explain() {
  [ -z "$QUIET" ] && [ -n "$present" ] || return 0
  {
    echo "    exit $status; outputs $outputs"
    [ -z "$said" ] || tail -n 6 <<<"$said" | sed 's/^/    stdout: /'
    [ -z "$err" ] || tail -n 6 <<<"$err" | sed 's/^/    stderr: /'
  } >&2
}
verdict() {
  if [ "$(all_true "$@")" = true ]; then
    echo true
  else
    explain
    echo false
  fi
}
delimited() { jq -e 'all(.[]; . == "delimiter")' <<<"$forms" > /dev/null && echo true || echo false; }
written() { jq -r 'keys[]' <<<"$outputs" | sort | tr '\n' ' '; }
# annotated <text>: a workflow command on stdout carries <text>, its message read as GitHub reads it.
annotated() {
  python3 - "$root/stdout" "$1" <<'PY'
import re
import sys

text, found = sys.argv[2], False
for line in open(sys.argv[1], encoding="utf-8", errors="replace", newline="").read().split("\n"):
    match = re.match(r"::(notice|warning|error)( [^:]*)?::(.*)", line, re.S)
    if match:
        message = re.sub("%(25|0D|0A)", lambda m: {"25": "%", "0D": "\r", "0A": "\n"}[m.group(1)], match.group(3))
        found = found or text in message
print("true" if found else "false")
PY
}
# record_kept: the served record's bytes are those the case wrote, or, where the case wrote none,
# there is still none: the selector rewrote nothing.
record_kept() {
  if [ -s "$root/record.sum" ]; then
    (cd / && sha256sum --status -c "$root/record.sum" 2> /dev/null) && echo true || echo false
  else
    [ ! -e "$served/zip-$record_id/merge-group-work.json" ] && echo true || echo false
  fi
}
# plan_replayed: replaces_plan names a file whose bytes are the replaced run's shard-plan.json, with
# a label directory beside it holding the replaced run's label files, byte for byte.
plan_replayed() {
  local plan
  plan=$(out replaces_plan)
  [ -n "$plan" ] && [ -f "$plan" ] && cmp -s "$plan" "$served/zip-$plan_id/shard-plan.json" &&
    diff -r -q "$(dirname "$plan")/shard-plan-labels" "$served/zip-$plan_id/shard-plan-labels" > /dev/null 2>&1 &&
    echo true || echo false
}
# choice_absent_or <base>: no choice file, or one whose base_sha is <base>.
choice_absent_or() {
  [ ! -e "$temp/ci-replacement-choice.json" ] ||
    jq -e --arg base "$1" '.base_sha == $base' "$temp/ci-replacement-choice.json" > /dev/null 2>&1 &&
    echo true || echo false
}

# replaced <unit> [<base>]: an accepted replacement of <unit> over a recorded base (default B):
# exit 0, the outputs dispatch_mode=replacement, requested_job=<unit>, replaces_run, base_sha,
# event_base_sha and, but for changes, replaces_plan, and no other, in the delimiter form; the plan
# replayed unchanged; no fresh choice; and the record unchanged.
replaced() {
  local base=${2:-$B} want="base_sha dispatch_mode event_base_sha replaces_plan replaces_run requested_job "
  [ "$1" != changes ] || want="base_sha dispatch_mode event_base_sha replaces_run requested_job "
  verdict "$(is "$status" 0)" "$(is "$(written)" "$want")" "$(is "$(out dispatch_mode)" replacement)" \
    "$(is "$(out requested_job)" "$1")" "$(is "$(out replaces_run)" "$replaced")" "$(is "$(out base_sha)" "$base")" \
    "$(is "$(out event_base_sha)" "$E")" "$(delimited)" "$(record_kept)" "$(choice_absent_or "$base")" \
    "$([ "$1" = changes ] && echo true || plan_replayed)" "$([ -n "$present" ] && echo true || echo false)"
}
# fresh <main>: an accepted replacement of the lost changes of a record whose base_source is none:
# exit 0, the outputs of a replacement of changes and main_sha=<main>, base_sha the merge base of H
# with <main>, the choice file holding those four values, written, and the record unchanged.
fresh() {
  local base choice=$temp/ci-replacement-choice.json
  base=$(git_ -C "$work/history" merge-base "$H" "$1")
  verdict "$(is "$status" 0)" "$(is "$(written)" "base_sha dispatch_mode event_base_sha main_sha replaces_run requested_job ")" \
    "$(is "$(out dispatch_mode)" replacement)" "$(is "$(out requested_job)" changes)" "$(is "$(out base_sha)" "$base")" \
    "$(is "$(out main_sha)" "$1")" "$(is "$(out event_base_sha)" "$E")" "$(is "$(out replaces_run)" "$replaced")" \
    "$(delimited)" "$(record_kept)" \
    "$(jq -e --arg base "$base" --arg main "$1" --arg head "$H" --arg run "$replaced" \
      '.base_sha == $base and .main_sha == $main and .head_sha == $head and (.replaces_run | tostring) == $run' \
      "$choice" > /dev/null 2>&1 && echo true || echo false)"
}
# refused_for <cause>...: a refusal: exit 0, dispatch_mode=refused and a refusal holding each
# <cause> and no other output, in the delimiter form, an annotation carrying the reason, no fresh
# choice, and the record unchanged.
refused_for() {
  local results=() cause reason
  reason=$(out refusal)
  results+=("$(is "$status" 0)" "$(is "$(written)" "dispatch_mode refusal ")" "$(is "$(out dispatch_mode)" refused)")
  results+=("$([ -n "$reason" ] && echo true || echo false)" "$(delimited)" "$(record_kept)")
  results+=("$([ ! -e "$temp/ci-replacement-choice.json" ] && echo true || echo false)")
  for cause in "$@"; do results+=("$(holds "$reason" "$cause")"); done
  [ -z "$reason" ] || results+=("$(annotated "$reason")")
  verdict "${results[@]}"
}
# unmarked: no record the run wrote, at any point, names a replacement or its work: no
# dispatch_mode=replacement, and no base_sha, main_sha, replaces_plan or replaces_run, whatever the
# exit status.
unmarked() {
  verdict "$(jq -e 'any(.[]; (.[0] == "dispatch_mode" and .[1] == "replacement")
      or (.[0] | IN("base_sha", "main_sha", "replaces_plan", "replaces_run"))) | not' <<<"$every" > /dev/null &&
    echo true || echo false)" "$([ -n "$present" ] && echo true || echo false)"
}
# list_reads: the run's jobs and artifacts were each read as a whole list: --paginate, an explicit
# GET, 100 a page.
list_reads() {
  local route line found results=()
  for route in jobs artifacts; do
    found=false
    while IFS= read -r line; do
      grep -Eq -- "repos/cybermonklabs/legion/actions/runs/$replaced/$route( |\?|$)" <<<"$line" || continue
      grep -Eq -- '(^| )--paginate( |$)' <<<"$line" || continue
      grep -Eq -- '(^| )(-X GET|--method GET|--method=GET)( |$)' <<<"$line" || continue
      grep -Eq -- 'per_page=100( |&|$)' <<<"$line" || continue
      found=true
    done <<<"$calls"
    results+=("$found")
  done
  all_true "${results[@]}"
}

# The controls: control <name> <snippet>: a copy that runs the snippet, then the selector; after
# <name> <snippet>: one that runs the selector, then the snippet.
mkdir -p "$work/controls"
control() {
  printf '#!/usr/bin/env bash\nset -e\n%s\nexec .github/scripts/ci-replacement.sh\n' "$2" > "$work/controls/$1"
  chmod +x "$work/controls/$1"
}
after() {
  printf '#!/usr/bin/env bash\nstatus=0\n.github/scripts/ci-replacement.sh || status=$?\n%s\nexit "$status"\n' "$2" > "$work/controls/$1"
  chmod +x "$work/controls/$1"
}
# put_output <name> <value>: a snippet's record, in the delimiter form, replacing the selector's.
put_output='put_output() { printf "%s<<CONTROL\n%s\nCONTROL\n" "$1" "$2" >> "$GITHUB_OUTPUT"; }'
against() {
  local name=$1 predicate=() result
  shift
  while [ "$1" != -- ]; do predicate+=("$1"); shift; done
  shift
  RUN=$work/controls/$name QUIET=yes run_selector "$@"
  result=$(QUIET=yes "${predicate[@]}")
  echo "$result"
}
# row <description> <control or -> <predicate> [<argument>]... -- [NAME=value]...: one case, one
# check: the predicate holds over the selector's run and fails over its control's copy. A case
# that names a CASE runs both over a copy of it, so a control that changes the case's files changes
# only its own.
row() {
  local description=$1 control=$2 predicate=() result args=() arg
  shift 2
  while [ "$1" != -- ]; do predicate+=("$1"); shift; done
  shift
  args=("$@")
  run_selector "${args[@]}"
  result=$("${predicate[@]}")
  if [ "$result" = true ] && [ "$control" != - ]; then
    for ((at = 0; at < ${#args[@]}; at++)); do
      arg=${args[at]}
      if [[ $arg == CASE=* ]]; then
        rm -rf "${arg#CASE=}.control"
        cp -r "${arg#CASE=}" "${arg#CASE=}.control"
        args[at]="CASE=${arg#CASE=}.control"
      fi
    done
    if [ "$(against "$control" "${predicate[@]}" -- "${args[@]}")" != false ]; then
      echo "    negative control $control: the case holds over its copy too" >&2
      result=false
    fi
  fi
  check "$description" "$result"
}

# The base changed, as a selector that rewrote the record's base fields would hand it on.
after changed-base "$put_output
put_output base_sha $G"
# A fresh merge base with the main the origin holds now, as a selector that took one for a record
# with a recorded base would hand it on.
after fresh-base "$put_output
git fetch -q origin +refs/heads/main:refs/remotes/origin/main
put_output base_sha \"\$(git merge-base HEAD refs/remotes/origin/main)\""
# A plan split anew, not the replaced run's.
after re-split "$put_output
put_output replaces_plan $work/resplit/shard-plan.json"
# Work the lost unit does not name: the whole group's.
after unrelated-work "$put_output
put_output requested_job changes"
# The group's identity left out of what priority-conflicts reads.
after group-identity-omitted "$put_output
put_output event_base_sha ''
put_output replaces_run ''"
# The fresh choice not kept, or kept with another main snapshot than the one it was found from.
after choice-removed 'rm -f "$RUNNER_TEMP/ci-replacement-choice.json"'
after snapshot-changed "$put_output
put_output main_sha $H"
# A replacement marker published before the choice was written.
control marker-first "printf 'dispatch_mode<<CONTROL\nreplacement\nCONTROL\n' >> \"\$GITHUB_OUTPUT\""
# reconcile planned otherwise than as a lost browser-report.
after reconcile-planned-otherwise "$put_output
[ \"\$RECONCILE\" != true ] || put_output requested_job 'browser-report reconcile'"
# A listed record ignored where the ci-ok job's upload step concluded anything but success, as a
# selector that read the step's outcome would ignore it.
control ignore-unacknowledged "if jq -e 'any(.[] | select(.name == \"ci-ok\") | .steps[]?; (.name | startswith(\"Upload the record\")) and .conclusion != \"success\")' \"\$CI_REPLACEMENT_GH_JOBS\" > /dev/null; then
  list=\$(dirname \"\$CI_REPLACEMENT_GH_ARTIFACTS\")/artifacts-unacknowledged.json
  jq '.artifacts |= map(select(.name != \"merge-group-work\")) | .total_count = (.artifacts | length)' \"\$CI_REPLACEMENT_GH_ARTIFACTS\" > \"\$list\"
  export CI_REPLACEMENT_GH_ARTIFACTS=\$list
fi"
# A record the run does not list, read as one that shows changes lost before it recorded a base.
control missing-record-as-none "dir=\$(dirname \"\$CI_REPLACEMENT_GH_ARTIFACTS\")
if ! jq -e 'any(.artifacts[]; .name == \"merge-group-work\" and (.expired | not))' \"\$CI_REPLACEMENT_GH_ARTIFACTS\" > /dev/null; then
  jq --slurpfile list $fixtures/artifacts-$replaced-replacement.json '.artifacts = [.artifacts[] | select(.name != \"merge-group-work\")] + [\$list[0].artifacts[] | select(.name == \"merge-group-work\")] | .total_count = (.artifacts | length)' \"\$CI_REPLACEMENT_GH_ARTIFACTS\" > \"\$dir/artifacts-none.json\"
  mkdir -p \"\$dir/zip-$record_id\"
  jq -n --arg event $E --arg head $H '{base_sha: null, base_source: \"none\", event_base_sha: \$event, head_sha: \$head, changes: {result: \"cancelled\"}}' > \"\$dir/zip-$record_id/merge-group-work.json\"
  export CI_REPLACEMENT_GH_ARTIFACTS=\$dir/artifacts-none.json
fi"
# The identity's tests passed by: the actors, the ref, the replaced run's id, the attempt, the run
# itself, the checkout, the request inputs.
control bot-actors "export GITHUB_ACTOR='$bot' GITHUB_TRIGGERING_ACTOR='$bot'"
control queue-ref "export GITHUB_REF='refs/heads/$queue_branch'"
control run-id "export REPLACES_RUN=$replaced"
control attempt-1 'export ATTEMPT=1'
control run-right "unset CI_REPLACEMENT_GH_RUN_FAIL
export CI_REPLACEMENT_GH_RUN=$run_ok"
control checkout-right 'git checkout -q --detach "$GITHUB_SHA"'
control inputs-cleared 'export PULL_REQUEST= HEAD_SHA= ISSUE= CHECK= TWO_BUILDS_PREVIOUS= FORMAL_MODELS_DEEP=false'
control migration-right "case \$(jq -r .base_source \"\$(dirname \"\$CI_REPLACEMENT_GH_ARTIFACTS\")/zip-$record_id/merge-group-work.json\") in
  none) export MIGRATION_BASE= ;;
  *) export MIGRATION_BASE=$B ;;
esac"
# The reads answered, as a selector that took a failed read for its answer would read them.
control jobs-answered 'unset CI_REPLACEMENT_GH_JOBS_FAIL'
control list-answered 'unset CI_REPLACEMENT_GH_ARTIFACTS_FAIL'
control zip-answered 'rm -f "$(dirname "$CI_REPLACEMENT_GH_ARTIFACTS")"/zip-*.refused'
# The record or the plan as the default case holds them, as a selector that read none of their
# fields would take them: for job=changes a record of changes lost with its base committed and no
# plan listed, for every other unit the default record.
control record-unread "dir=\$(dirname \"\$CI_REPLACEMENT_GH_ARTIFACTS\")
mkdir -p \"\$dir/zip-$record_id\"
if [ \"\$JOB\" = changes ]; then
  jq '.artifacts |= map(select(.name != \"shard-plan\")) | .total_count = (.artifacts | length)' $fixtures/artifacts-$replaced-replacement.json > \"\$dir/artifacts-default.json\"
  jq -n --arg base $B --arg event $E --arg head $H '{base_sha: \$base, base_source: \"changes-base\", event_base_sha: \$event, head_sha: \$head, changes: {result: \"cancelled\"}}' > \"\$dir/zip-$record_id/merge-group-work.json\"
else
  cp $fixtures/artifacts-$replaced-replacement.json \"\$dir/artifacts-default.json\"
  jq -n --arg base $B --arg event $E --arg head $H '{base_sha: \$base, base_source: \"shard-plan\", event_base_sha: \$event, head_sha: \$head, changes: {result: \"success\"}}' > \"\$dir/zip-$record_id/merge-group-work.json\"
fi
export CI_REPLACEMENT_GH_ARTIFACTS=\$dir/artifacts-default.json"
control plan-unread "dir=\$(dirname \"\$CI_REPLACEMENT_GH_ARTIFACTS\")
rm -rf \"\$dir/zip-$plan_id\"
cp -r $work/plan-default \"\$dir/zip-$plan_id\"
cp $fixtures/artifacts-$replaced-replacement.json \"\$dir/artifacts-default.json\"
export CI_REPLACEMENT_GH_ARTIFACTS=\$dir/artifacts-default.json"
# The unit read as the lost shard entry, or as the lost browser-report; or the jobs read as having
# lost the unit the dispatch names.
control unit-shard 'export JOB=shard:x86-64-1'
control unit-browser-report "export JOB=browser-report CI_REPLACEMENT_GH_JOBS=$work/jobs-browser-report-lost.json"
control unit-lost "case \$JOB in
  *:*) job=\${JOB%%:*}; entry=\${JOB#*:}; name=\"\$job (\$entry)\"; [ \"\$JOB\" != lint:lint ] || name=lint ;;
  *) name=\$JOB ;;
esac
file=\$(mktemp)
jq --arg name \"\$name\" --slurpfile lost $work/lost-job.json 'map(if .name == \$name then .status = \$lost[0].status | .conclusion = \$lost[0].conclusion else . end)
  + (if any(.[]; .name == \$name) then [] else [\$lost[0] | .name = \$name] end)' \"\$CI_REPLACEMENT_GH_JOBS\" > \"\$file\"
export CI_REPLACEMENT_GH_JOBS=\$file"
control replaces-named "export REPLACES_RUN=$replaced"
control reconcile-off 'export RECONCILE=false'
# Every list read with no --paginate, through a gh first on PATH that drops it before the stand-in,
# as a selector that read the first page alone would call.
mkdir -p "$work/shims/drop-paginate"
printf '#!/usr/bin/env bash\nargs=()\nfor arg in "$@"; do [ "$arg" = --paginate ] || args+=("$arg"); done\nexec %q "${args[@]}"\n' \
  "$fixtures/gh" > "$work/shims/drop-paginate/gh"
chmod +x "$work/shims/drop-paginate/gh"
control drop-paginate "export PATH=$work/shims/drop-paginate:\$PATH"
printf '%s\n' "$lost_job" > "$work/lost-job.json"
write_plan "$work/plan-default"
jq --argjson lost "$lost_job" 'map(if .name == "browser-report" then .status = $lost.status | .conclusion = "failure" else . end)' \
  "$jobs_shard" > "$work/jobs-browser-report-lost.json"

echo "case: the stand-in gh answers a list only to an explicit, paginated GET"
stand_in() {
  CI_REPLACEMENT_GH_RUN=$run_ok CI_REPLACEMENT_GH_JOBS=$jobs_shard "$fixtures/gh" "$@" > /dev/null 2>&1 && echo 0 || echo $?
}
check "a jobs read with --paginate -X GET is answered, one without --paginate or without -X GET refused" \
  "$(is "$(stand_in api --paginate -X GET "repos/cybermonklabs/legion/actions/runs/$replaced/jobs" -f per_page=100)|$(
    stand_in api -X GET "repos/cybermonklabs/legion/actions/runs/$replaced/jobs" -f per_page=100)|$(
    stand_in api --paginate "repos/cybermonklabs/legion/actions/runs/$replaced/jobs" -f per_page=100)" "0|2|2")"

echo "case: a recorded base, the lost unit in each of its forms, with matching run, ref, head and checkout, before and after main moved"
for unit in 'shard:x86-64-1|shard (x86-64-1)' 'browser:alone|browser (alone)' 'lint:lint|lint' \
  'priority-conflicts|priority-conflicts' 'browser-report|browser-report'; do
  job=${unit#*|}
  unit=${unit%%|*}
  jobs=$(jobs_losing "$job")
  row "$unit, $job lost: accepted, the unit alone, base B, event base E, the replaced plan unchanged [control: the base changed]" \
    changed-base replaced "$unit" -- JOB="$unit" CI_REPLACEMENT_GH_JOBS="$jobs"
  row "$unit, $job lost, main moved to G: the same, base B still [control: a fresh base taken against main]" \
    fresh-base replaced "$unit" -- JOB="$unit" CI_REPLACEMENT_GH_JOBS="$jobs" ORIGIN=moved
done
row "shard:x86-64-1: the entry's labels are the replaced plan's [control: a plan split anew]" re-split \
  replaced shard:x86-64-1 --
row "browser-report: no work but the lost unit [control: the whole group's work requested]" unrelated-work \
  replaced browser-report -- JOB=browser-report CI_REPLACEMENT_GH_JOBS="$(jobs_losing browser-report)"
group_identity() { all_true "$(replaced priority-conflicts)" "$(is "$(out replaces_run)|$(out event_base_sha)|$(out base_sha)" "$replaced|$E|$B")"; }
row "priority-conflicts: the group's identity, its replaced run, base B and event base E, handed on [control: the identity left out]" \
  group-identity-omitted group_identity -- JOB=priority-conflicts CI_REPLACEMENT_GH_JOBS="$(jobs_losing priority-conflicts)"
reads_whole() { all_true "$(replaced shard:x86-64-1)" "$(list_reads)"; }
row "the run's jobs and artifacts read whole, as explicit GETs, 100 a page [control: a copy that reads each list without --paginate]" \
  drop-paginate reads_whole --
jobs_changes=$(jobs_losing changes)
# lost_changes_case <name> [<jq update>]: a case of changes lost with its base committed before its
# plan (base_source changes-base, no shard-plan listed), its record updated by the jq given.
lost_changes_case() {
  local dir
  dir=$(new_case "$1" "$lost_changes_base | ${2:-.}")
  listing "$dir" '.artifacts |= map(select(.name != "shard-plan")) | .total_count = (.artifacts | length)'
  echo "$dir"
}
for kind in changes-base shard-plan; do
  if [ "$kind" = changes-base ]; then
    case_dir=$(lost_changes_case changes-base)
    when="before its plan, its base committed"
  else
    case_dir=$(new_case changes-shard-plan "$lost_changes_plan")
    when="after its plan upload"
  fi
  row "changes lost $when (base_source $kind): accepted, the whole work on base B [control: the base changed]" \
    changed-base replaced changes -- JOB=changes CI_REPLACEMENT_GH_JOBS="$jobs_changes" CASE="$case_dir"
  row "changes lost $when (base_source $kind), main moved to G: base B still [control: a fresh base taken against main]" \
    fresh-base replaced changes -- JOB=changes CI_REPLACEMENT_GH_JOBS="$jobs_changes" CASE="$case_dir" ORIGIN=moved
done

echo "case: a record that shows changes lost before it recorded a base: one base from one main snapshot, kept before any output"
none_case=$(new_case none "$lost_changes_none")
listing "$none_case" '.artifacts |= map(select(.name != "shard-plan")) | .total_count = (.artifacts | length)'
none=(JOB=changes CI_REPLACEMENT_GH_JOBS="$jobs_changes" CASE="$none_case" MIGRATION_BASE=)
row "main at M1: base M1, main_sha M1, the choice file written, the record unchanged [control: the choice file removed]" \
  choice-removed fresh "$M1" -- "${none[@]}"
row "main moved to G: base G, the merge base with that snapshot, main_sha G [control: another main snapshot named]" \
  snapshot-changed fresh "$G" -- "${none[@]}" ORIGIN=moved
row "the choice file cannot be written: no replacement marker and no base is published [control: the marker published first]" \
  marker-first unmarked -- "${none[@]}" CHOICE_BLOCKED=1
row "migration-base beside a record with no base: refused [control: migration-base as the record gives it]" migration-right \
  refused_for migration-base -- JOB=changes CI_REPLACEMENT_GH_JOBS="$jobs_changes" CASE="$none_case" MIGRATION_BASE=$B
row "the no-base record, actor legion-implementer[bot]: refused [control: both actors github-actions[bot]]" bot-actors \
  refused_for 'legion-implementer[bot]' -- "${none[@]}" 'GITHUB_ACTOR=legion-implementer[bot]' 'GITHUB_TRIGGERING_ACTOR=legion-implementer[bot]'
row "the no-base record, ref refs/heads/feature: refused [control: the queue ref]" queue-ref \
  refused_for refs/heads/feature -- "${none[@]}" GITHUB_REF=refs/heads/feature
row "the no-base record, the replaced run at another head: refused [control: the run at this head]" run-right \
  refused_for "$G" -- "${none[@]}" CI_REPLACEMENT_GH_RUN="$run_head"
row "the no-base record, a checkout other than GITHUB_SHA: refused [control: the checkout at GITHUB_SHA]" checkout-right \
  refused_for "$G" -- "${none[@]}" CHECKOUT="$G"

echo "case: a record the replaced run lists while the ci-ok job's upload step concluded cancelled"
# The step's outcome is no input: the selector reads the run's list of unexpired artifacts.
jobs_unacknowledged=$work/jobs-unacknowledged.json
jq '(.[] | select(.name == "ci-ok") | .steps) += [{name: "Upload the record of this group'"'"'s work", status: "completed", conclusion: "cancelled", number: 3}]' \
  "$jobs_shard" > "$jobs_unacknowledged"
row "shard:x86-64-1: accepted with the recorded base B [control: a copy that ignores a record whose upload step lacked success]" \
  ignore-unacknowledged replaced shard:x86-64-1 -- CI_REPLACEMENT_GH_JOBS="$jobs_unacknowledged"

echo "case: a failed list, an exhausted download, a missing payload, a malformed SHA and a missing record are unknown: refused, never none"
# unknown_case <name> <job> [<jq update>]: the case of a replacement of <job> over a recorded base,
# for changes the record of a lost changes, its record updated by the jq given.
unknown_case() {
  if [ "$2" = changes ]; then lost_changes_case "$1" "${3:-.}"; else new_case "$1" "${3:-.}"; fi
}
for job in shard:x86-64-1 changes; do
  jobs=$jobs_shard
  [ "$job" != changes ] || jobs=$jobs_changes
  row "$job: the artifacts list refused at every attempt: refused [control: the list answered]" list-answered \
    refused_for "$replaced" -- JOB=$job CI_REPLACEMENT_GH_JOBS="$jobs" CI_REPLACEMENT_GH_ARTIFACTS_FAIL=1 \
    CASE="$(unknown_case "list-$job" "$job")"
  case_dir=$(unknown_case "exhausted-$job" "$job")
  : > "$case_dir/zip-$record_id.refused"
  row "$job: the record's download refused at every attempt: refused [control: the download answered]" zip-answered \
    refused_for merge-group-work -- JOB=$job CI_REPLACEMENT_GH_JOBS="$jobs" CASE="$case_dir"
  case_dir=$(unknown_case "payload-$job" "$job")
  mv "$case_dir/zip-$record_id/merge-group-work.json" "$case_dir/zip-$record_id/other.json"
  row "$job: the record's zip holds no merge-group-work.json: refused [control: the record read as the default]" record-unread \
    refused_for merge-group-work.json -- JOB=$job CI_REPLACEMENT_GH_JOBS="$jobs" CASE="$case_dir"
  row "$job: a record whose base_sha is not 40 lower-case hexadecimal characters: refused [control: the record read as the default]" \
    record-unread refused_for base_sha -- JOB=$job CI_REPLACEMENT_GH_JOBS="$jobs" \
    CASE="$(unknown_case "sha-$job" "$job" ".base_sha = \"${B^^}\"")"
done
case_dir=$(new_case no-record)
listing "$case_dir" '.artifacts |= map(select(.name != "merge-group-work")) | .total_count = (.artifacts | length)'
row "changes: no merge-group-work listed: refused, no work planned [control: a missing record read as none]" missing-record-as-none \
  refused_for merge-group-work -- JOB=changes CI_REPLACEMENT_GH_JOBS="$jobs_changes" CASE="$case_dir" MIGRATION_BASE=
case_dir=$(new_case expired)
listing "$case_dir" '(.artifacts[] | select(.name == "merge-group-work") | .expired) = true'
row "an expired merge-group-work: refused [control: the record read as the default]" record-unread \
  refused_for merge-group-work -- CASE="$case_dir"
case_dir=$(new_case two-records)
listing "$case_dir" '.artifacts += [.artifacts[] | select(.name == "merge-group-work") | .id = 15801827090] | .total_count = (.artifacts | length)'
row "two merge-group-work artifacts: refused [control: the record read as the default]" record-unread \
  refused_for merge-group-work -- CASE="$case_dir"
case_dir=$(new_case no-json)
printf 'not json {\n' > "$case_dir/zip-$record_id/merge-group-work.json"
row "a record that is no JSON: refused [control: the record read as the default]" record-unread \
  refused_for merge-group-work.json -- CASE="$case_dir"

echo "case: a record whose fields disagree is refused"
row "base_source changes-outputs, which spec v28 does not give: refused [control: the record read as the default]" \
  record-unread refused_for base_source -- CASE="$(new_case unknown-source '.base_source = "changes-outputs"')"
row "base_source none beside a base_sha: refused [control: the record read as the default]" record-unread \
  refused_for base_source -- CASE="$(new_case none-with-base '.base_source = "none" | .changes.result = "cancelled"')"
row "base_source changes-base beside a changes that succeeded: refused [control: the record read as the default]" \
  record-unread refused_for base_source -- CASE="$(new_case base-and-success '.base_source = "changes-base"')"
row "a record whose head_sha is another commit: refused [control: the record read as the default]" record-unread \
  refused_for "$G" -- CASE="$(new_case other-head ".head_sha = \"$G\"")"
row "a record whose event_base_sha is no commit sha: refused [control: the record read as the default]" record-unread \
  refused_for event_base_sha -- CASE="$(new_case event-base '.event_base_sha = "main"')"
row "shard:x86-64-1 over a record whose changes was lost: refused, as only changes replaces that work [control: the record read as the default]" \
  record-unread refused_for changes -- CASE="$(new_case changes-lost-entry "$lost_changes_plan")"
row "shard:x86-64-1 over the no-base record: refused [control: the record read as the default]" record-unread \
  refused_for none -- CASE="$(new_case none-entry "$lost_changes_none")" MIGRATION_BASE=
row "changes over a record whose changes succeeded: refused, as no changes was lost [control: the record read as one of changes lost]" \
  record-unread refused_for changes -- JOB=changes CI_REPLACEMENT_GH_JOBS="$jobs_changes"
case_dir=$(new_case plan-base)
write_plan "$case_dir/zip-$plan_id" ".ci_base_sha = \"$G\""
row "a recorded base other than the replaced plan's ci_base_sha: refused [control: the plan read as the default]" plan-unread \
  refused_for ci_base_sha -- CASE="$case_dir"
case_dir=$(new_case plan-head)
write_plan "$case_dir/zip-$plan_id" ".head = \"$G\""
row "a replaced plan of another head: refused [control: the plan read as the default]" plan-unread \
  refused_for "$G" -- CASE="$case_dir"
case_dir=$(new_case no-plan)
listing "$case_dir" '.artifacts |= map(select(.name != "shard-plan")) | .total_count = (.artifacts | length)'
row "shard:x86-64-1 with no shard-plan listed: refused [control: the plan read as the default]" plan-unread \
  refused_for shard-plan -- CASE="$case_dir"
jq --argjson lost "$lost_job" '. + [$lost | .name = "shard (x86-64-9)"]' "$jobs_shard" > "$work/jobs-x86-64-9.json"
row "shard:x86-64-9, lost in the run, which the replaced plan does not hold: refused [control: the unit read as shard:x86-64-1]" \
  unit-shard refused_for x86-64-9 -- JOB=shard:x86-64-9 CI_REPLACEMENT_GH_JOBS="$work/jobs-x86-64-9.json"
row "migration-base other than the recorded base: refused [control: migration-base as the record gives it]" migration-right \
  refused_for migration-base -- MIGRATION_BASE=$G

echo "case: only github-actions[bot], on the group's queue branch, naming that group's merge_group run of ci.yaml, at its head, replaces"
row "actor and triggering actor legion-implementer[bot], as a live implement-App dispatch: refused [control: both actors github-actions[bot]]" \
  bot-actors refused_for 'legion-implementer[bot]' -- 'GITHUB_ACTOR=legion-implementer[bot]' 'GITHUB_TRIGGERING_ACTOR=legion-implementer[bot]'
row "a person's re-run: triggering actor a person, actor the bot: refused [control: both actors github-actions[bot]]" bot-actors \
  refused_for JasonGross -- GITHUB_TRIGGERING_ACTOR=JasonGross
row "a bot's re-run of a person's dispatch: actor a person, triggering actor the bot: refused [control: both actors github-actions[bot]]" \
  bot-actors refused_for JasonGross -- GITHUB_ACTOR=JasonGross
for ref in refs/heads/feature refs/heads/gh-readonly-queue-x "refs/tags/$queue_branch" refs/heads/main; do
  row "ref $ref: refused [control: the queue ref]" queue-ref refused_for "$ref" -- GITHUB_REF="$ref"
done
for value in abc 0 -1 ''; do
  row "replaces-run '$value': refused [control: replaces-run $replaced]" run-id refused_for replaces-run -- REPLACES_RUN="$value"
done
for value in 0 3 '' abc; do
  row "attempt '$value': refused [control: attempt 1]" attempt-1 refused_for attempt -- ATTEMPT="$value"
done
row "attempt 2, the work's second replacement: accepted [control: the base changed]" changed-base \
  replaced shard:x86-64-1 -- ATTEMPT=2
row "a run of another workflow: refused [control: the replaced run as captured]" run-right \
  refused_for .github/workflows/ci-results.yaml -- CI_REPLACEMENT_GH_RUN="$run_path"
row "a pull_request run: refused [control: the replaced run as captured]" run-right refused_for pull_request -- \
  CI_REPLACEMENT_GH_RUN="$run_event"
row "a run of another queue branch: refused [control: the replaced run as captured]" run-right refused_for pr-6862 -- \
  CI_REPLACEMENT_GH_RUN="$run_branch"
row "a run at another commit: refused [control: the replaced run as captured]" run-right refused_for "$G" -- \
  CI_REPLACEMENT_GH_RUN="$run_head"
row "a run GitHub answers 404 for: refused [control: replaces-run $replaced]" run-id refused_for 47251097815 -- \
  REPLACES_RUN=47251097815
row "the run's read refused at every attempt: refused [control: the read answered]" run-right refused_for "$replaced" -- \
  CI_REPLACEMENT_GH_RUN_FAIL=1
row "the run's jobs read refused at every attempt: refused [control: the read answered]" jobs-answered refused_for "$replaced" -- \
  CI_REPLACEMENT_GH_JOBS_FAIL=1
row "a checkout other than GITHUB_SHA: refused [control: the checkout at GITHUB_SHA]" checkout-right refused_for "$G" -- \
  CHECKOUT="$G"
for input in PULL_REQUEST=7154 HEAD_SHA=$H ISSUE=INFRA-7843 CHECK=c-replacement TWO_BUILDS_PREVIOUS=legion-envoy-v1.2.2 \
  FORMAL_MODELS_DEEP=true; do
  name=${input%%=*}
  name=${name,,}
  name=${name//_/-}
  row "$name beside replaces-run: refused [control: the request inputs cleared]" inputs-cleared refused_for "$name" -- "$input"
done

echo "case: the unit is one of three forms and one the replaced run lost"
row "no job: refused [control: the unit read as shard:x86-64-1]" unit-shard refused_for job -- JOB=
for job in pr-title text-checks ci-ok shard shard: test:x86-64-1 'shard x86-64-1'; do
  row "job '$job': refused [control: the unit read as shard:x86-64-1]" unit-shard refused_for "$job" -- JOB="$job" \
    CI_REPLACEMENT_GH_JOBS="$(jobs_losing 'shard (x86-64-1)' pr-title ci-ok)"
done
row "lint:lint, whose job lint ended success: refused [control: the jobs read as having lost it]" unit-lost \
  refused_for lint -- JOB=lint:lint
row "browser:embedder, whose job ended success: refused [control: the jobs read as having lost it]" unit-lost \
  refused_for embedder -- JOB=browser:embedder
jq 'map(select(.name != "shard (arm64-1)"))' "$jobs_shard" > "$work/jobs-without-arm64-1.json"
row "shard:arm64-1, an entry of the replaced plan of which the run lists no job: refused [control: the jobs read as having lost it]" \
  unit-lost refused_for arm64-1 -- JOB=shard:arm64-1 CI_REPLACEMENT_GH_JOBS="$work/jobs-without-arm64-1.json"

echo "case: reconcile=true is admitted only on a validated replacement with job=browser-report (Decision 40)"
reconcile=(JOB=browser-report RECONCILE=true CI_REPLACEMENT_GH_JOBS="$work/jobs-browser-report-lost.json")
row "a validated replacement of the lost browser-report: accepted, planned as a lost browser-report [control: reconcile planned otherwise]" \
  reconcile-planned-otherwise replaced browser-report -- "${reconcile[@]}"
row "no replaces-run: refused [control: replaces-run named]" replaces-named refused_for replaces-run -- "${reconcile[@]}" \
  REPLACES_RUN= ATTEMPT=
row "another job, shard:x86-64-1: refused [control: reconcile off]" reconcile-off refused_for reconcile -- \
  "${reconcile[@]}" JOB=shard:x86-64-1 CI_REPLACEMENT_GH_JOBS="$jobs_shard"
row "an unvalidated replacement, actor legion-implementer[bot]: refused [control: both actors github-actions[bot]]" bot-actors \
  refused_for 'legion-implementer[bot]' -- "${reconcile[@]}" 'GITHUB_ACTOR=legion-implementer[bot]' 'GITHUB_TRIGGERING_ACTOR=legion-implementer[bot]'
row "a source job, text-checks: refused [control: the unit read as browser-report]" unit-browser-report \
  refused_for text-checks -- "${reconcile[@]}" JOB=text-checks
row "refs/heads/main: refused [control: the queue ref]" queue-ref refused_for refs/heads/main -- "${reconcile[@]}" \
  GITHUB_REF=refs/heads/main
row "beside two-builds-previous, as a release comparison: refused [control: the request inputs cleared]" inputs-cleared \
  refused_for two-builds-previous -- "${reconcile[@]}" TWO_BUILDS_PREVIOUS=legion-envoy-v1.2.2
row "beside formal-models-deep, as a deep run: refused [control: the request inputs cleared]" inputs-cleared \
  refused_for formal-models-deep -- "${reconcile[@]}" FORMAL_MODELS_DEEP=true

summary "ci-replacement.sh accepts the queue's replacement alone and hands on exactly the lost unit and its recorded base"
