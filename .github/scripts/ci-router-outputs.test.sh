#!/usr/bin/env bash
# Tests for `.github/workflows/ci.yaml#changes` expressions through ci_router_outputs.py,
# evaluated over the supplied select-step answer. Production policy and concrete PR admission
# are proved by the temporary verification driver, not by a second policy model in this CLI.
# It holds a dispatched run's selection and the workflow's cancel key the same way, through the
# changes job's own steps and the workflow's own `concurrency:`
# (.github/ci-notes/ci.md#what-a-dispatched-run-of-a-branch-selects-and-when-to-ask-for-every-job):
# a dispatch of main selects every job whatever the tool answers, a dispatch of a branch selects
# what a merge group with the same answer selects, the plan step measures a branch's dispatch
# against its merge base with main as it measures a merge group against main's commit under it,
# never the event's base_sha, the head of the group ahead, and is handed
# that base only because the base step runs before it (the runner evaluates a step's env when the
# step starts), a dispatch of a branch that names migration-base hands that commit to the base
# step, which measures the dispatch against it, `every-job` selects every job on a branch, and a
# newer dispatch of a branch cancels that branch's older one while a dispatch of main is never
# cancelled. A dispatch that names
# two-builds-previous selects the two-build job and its Go step alone, at a tag or a branch, and
# is refused on main and beside every-job
# (.github/ci-notes/ci.md#a-dispatch-that-names-a-previous-build-runs-the-two-build-job-alone).
# A scheduled run selects every job whatever the tool answers, is a group of its own, keyed on its
# run id, never cancelled
# (.github/ci-notes/ci.md#the-daily-run-every-job-a-merge-group-can-run-at-mains-tip), and runs
# no Bazel step, nor does any run that selects every job or the two-build job alone, whatever the
# plan step wrote. What the select step answers on each of those runs is
# bazel/bazel-select.test.sh's, which runs that step's script.
#
#
# It also holds the two step gates, go_notices and dispatch_two_builds_go, through the called
# workflows' steps, and the merge-group fail-open terms of daemon-go and text-checks.
# Copies with one term broken show each case fails on what it guards. copy_with refuses
# a replacement whose original text is not present exactly once.
#
# It holds the worker-image job across the events ci.yaml runs on and the tool's answers for its
# unit. On a merge group the workflow it calls runs its build and its report step, not its attest,
# and its Bazel steps only where the answer lists the job's unit. Each row is one run: the tool's
# answer for worker_image, the output the changes job computes from it, whether the job's own if:
# runs it (ci_router_outputs.py --ci-jobs), and
# ci-ok.sh's verdict over that run as the ci-ok job reaches it: the EVENT ci.yaml's verdict step
# hands it, the classes ci-ok-classes.sh reads off ci.yaml, under the names the verdict step hands
# them by, changes' outputs as computed, worker-image's result as its if: gave it, and success for
# every other job ci-ok needs, so the verdict turns on worker-image alone. A merge group whose
# change reaches the image's target and the daily schedule run the job, and ci-ok fails a skip or
# failure there. A pull request or dispatch skips it. One case holds that the job's if: skips it
# on a merge group's second attempt, and one
# reads ci.yaml for the job's needs: changes alone, and no job but ci-ok needing it.
#
# The browser and pgvector-textsearch image jobs are native whole-job checks instead: their
# policy-only outputs admit both on a merge group even when no target was reached or the
# selector failed, and ci-ok refuses a skip, failure or cancellation of either admitted job.
# Both specialized alone dispatches exclude the images, and ci-ok accepts those policy skips.
#
# Run from anywhere: .github/scripts/ci-router-outputs.test.sh
# CI runs it in ci.yaml's test job.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
repo=$(cd "$script_dir/../.." && pwd)

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# outputs_of <workflow> <argument>...: every output as `name=value`, sorted, for one event;
# outputs <argument>... reads this repository's own ci.yaml.
outputs_of() {
  local workflow=$1
  shift
  "$script_dir/ci_router_outputs.py" "$workflow" "$@" | sort
}
outputs() { outputs_of "$repo/.github/workflows/ci.yaml" "$@"; }
# Complete-value readers need the producer's record order, before scalar comparisons sort it.
raw_outputs() { "$script_dir/ci_router_outputs.py" "$repo/.github/workflows/ci.yaml" "$@"; }
# value <outputs text> <name>: one output's value.
value() { sed -n "s/^$2=//p" <<<"$1"; }
# others_equal <outputs> <baseline> <name>...: true when every output but those named reads as
# in the baseline.
others_equal() {
  local got=$1 base=$2
  shift 2
  local pattern
  pattern=$(printf '^%s=|' "$@")
  pattern=${pattern%|}
  [ "$(grep -Ev "$pattern" <<<"$got")" = "$(grep -Ev "$pattern" <<<"$base")" ] && echo true || echo false
}
native_outputs=(test envoy_go envoy_go_race_docs)
selected_by=$("$script_dir/ci-ok-classes.sh" "$repo/.github/workflows/ci.yaml" | jq -c .selected_by)

echo "case: an answer for an output the select step does not write is refused"
for name in no_such_output test browser_image pgvector_textsearch_image; do
  set +e
  err=$("$script_dir/ci_router_outputs.py" "$repo/.github/workflows/ci.yaml" \
    --event pull_request --verdict "$name=false" 2>&1 >/dev/null)
  status=$?
  set -e
  check "$name: exits 2" "$(is "$status" 2)"
  check "names the answer" \
    "$(contains "$err" "--verdict $name=false names no output the changes job reads from its select step\$")"
done

echo "case: bazel_units and selector_failed are the select step's own, on every event"
for event in pull_request merge_group schedule; do
  got=$(outputs --event "$event" --verdict 'bazel_units={"test":{"test":[1]}}' --verdict selector_failed=true)
  check "$event: bazel_units passes through" "$(is "$(value "$got" bazel_units)" '{"test":{"test":[1]}}')"
  check "$event: selector_failed passes through" "$(is "$(value "$got" selector_failed)" true)"
done
got=$(outputs --event merge_group)
check "by default bazel_units is {} and selector_failed false" \
  "$(is "$(value "$got" bazel_units)/$(value "$got" selector_failed)" "{}/false")"

# copy_with <dir> <file> <text> <replacement> [<text> <replacement>]...: a copy of this repository's
# ci.yaml, the two workflows whose steps the step gates gate (ci-job-lint.yaml,
# ci-job-dispatch-two-builds.yaml) and the two whose sub-jobs carry the fail-open term
# (ci-job-daemon-go.yaml, ci-job-text-checks.yaml) under <dir>, the one named <file> with each
# <text> replaced by its <replacement>, in order; echoes the copy's ci.yaml. It is the one way a
# case here changes a workflow. A <text> that the file does not hold exactly once, after the pairs
# before it, a replacement that is its own text, and a <file> that is none of the five stop the
# harness, naming the file and the text, since a case run over an unchanged copy would test
# ci.yaml as it is.
copy_with() {
  local dir=$1 file=$2
  shift 2
  mkdir -p "$dir/.github/workflows"
  cp "$repo/.github/workflows/ci.yaml" "$repo/.github/workflows/ci-job-lint.yaml" \
    "$repo/.github/workflows/ci-job-dispatch-two-builds.yaml" "$repo/.github/workflows/ci-job-daemon-go.yaml" \
    "$repo/.github/workflows/ci-job-text-checks.yaml" "$dir/.github/workflows/"
  if [ ! -f "$dir/.github/workflows/$file" ]; then
    echo "copy_with: $file is none of ci.yaml, ci-job-lint.yaml, ci-job-dispatch-two-builds.yaml, ci-job-daemon-go.yaml and ci-job-text-checks.yaml, so there is nothing to change" >&2
    return 1
  fi
  python3 - "$dir/.github/workflows/$file" "$@" <<'PY'
import sys
path, pairs = sys.argv[1], sys.argv[2:]
if not pairs or len(pairs) % 2:
    sys.exit(f"copy_with: {path}: give <text> <replacement> pairs, not {len(pairs)} argument(s)")
body = open(path).read()
for text, replacement in zip(pairs[::2], pairs[1::2]):
    if body.count(text) != 1:
        sys.exit(f"copy_with: {path} holds {text!r} {body.count(text)} times, not once")
    if replacement == text:
        sys.exit(f"copy_with: {path}: {text!r} is replaced by itself, which changes nothing")
    body = body.replace(text, replacement)
open(path, "w").write(body)
PY
  echo "$dir/.github/workflows/ci.yaml"
}

ci="$repo/.github/workflows/ci.yaml"
# selecting <outputs>: the outputs that select a job or gate a step, as `name=value`, one per line:
# every output but the select step's machinery, ref_is_main,
# and pull_request and base, which say how the run selects and against what.
selecting() { grep -E '^[a-z0-9_]+=' <<<"$1" | grep -Ev '^(bazel_units|selector_failed|held_back|pull_request_legs|held_names|ref_is_main|pull_request|base)=' || true; }
# on_of / off_of <outputs>: the selecting outputs that are 'true' / not 'true', space-separated.
on_of() { selecting "$1" | sed -n 's/=true$//p' | tr '\n' ' '; }
off_of() { selecting "$1" | grep -v '=true$' | cut -d= -f1 | tr '\n' ' ' || true; }
# The outputs the select step answers, one per line, read from the file's expressions.
mapfile -t names < <(python3 -c '
import re, sys, yaml
outputs = yaml.safe_load(open(sys.argv[1]))["jobs"]["changes"]["outputs"]
seen = []
for expression in outputs.values():
    for name in re.findall(r"\bsteps\.select\.outputs\.([A-Za-z0-9_-]+)", str(expression)):
        if name not in seen and name not in ("bazel_units", "selector_failed", "held_back", "pull_request_legs", "held_names"):
            seen.append(name)
print("\n".join(seen))' "$ci")
# With no graph reach, native outputs still follow event policy. Comparisons below keep that
# baseline instead of treating the selector's empty answer as an instruction to skip native work.
native_baseline=$(outputs --event merge_group --verdicts false)
old=1111111111111111111111111111111111111111
new=2222222222222222222222222222222222222222

echo "case: a dispatch of main selects every job, whatever the tool answers"
got=$(outputs --event workflow_dispatch --ref refs/heads/main --verdicts false)
check "every one of them is true" "$(is "$(off_of "$got")" "")"
check "ref_is_main is true" "$(is "$(value "$got" ref_is_main)" true)"

echo "case: a scheduled run selects every job, whatever the tool answers"
# GitHub starts it at main's tip with no input
# (.github/ci-notes/ci.md#the-daily-run-every-job-a-merge-group-can-run-at-mains-tip).
got=$(outputs --event schedule --verdicts false)
check "every one of them is true" "$(is "$(off_of "$got")" "")"
check "ref_is_main is true" "$(is "$(value "$got" ref_is_main)" true)"

echo "case: a dispatch of a branch with no graph reach retains native policy"
got=$(outputs --event workflow_dispatch --ref refs/heads/feature --verdicts false)
check "it selects the same native work as a merge group with no graph reach" \
  "$(is "$(selecting "$got")" "$(selecting "$native_baseline")")"

echo "case: a dispatch of a branch selects what a merge group with the same answer selects"
for parity in 0 1 all none; do
  args=(--verdicts false)
  case $parity in
    all) args=(--verdicts true) ;;
    none) ;;
    *) for i in "${!names[@]}"; do [ $((i % 2)) -ne "$parity" ] || args+=(--verdict "${names[$i]}=true"); done ;;
  esac
  dispatched=$(outputs --event workflow_dispatch --ref refs/heads/feature "${args[@]}")
  queued=$(outputs --event merge_group "${args[@]}")
  check "answer $parity: the same outputs, value for value" "$(is "$(selecting "$dispatched")" "$(selecting "$queued")")"
  case $parity in
    0 | 1) check "answer $parity: some jobs selected and some left off" \
      "$(is "$([ -n "$(on_of "$dispatched")" ] && [ -n "$(off_of "$dispatched")" ] && echo both)" both)" ;;
    # Equality alone would pass an output that lost its answer on both events at once.
    all) check "answer all: every output that selects a job is true on the branch" "$(is "$(off_of "$dispatched")" "")" ;;
  esac
done

echo "case: a round-trips mode changes no router output"
declare -A default_outputs=()
for verdicts in true false; do
  # As in the comparison below, use stdout and leave stderr visible even if outputs fails.
  printf -v "default_outputs[$verdicts]" '%s' \
    "$(outputs --event workflow_dispatch --ref refs/heads/feature --verdicts "$verdicts")"
done
for mode in default plain delay-0.5ms delay-1ms sample-alone; do
  for verdicts in true false; do
    args=(--event workflow_dispatch --ref refs/heads/feature --verdicts "$verdicts")
    check "$mode with filters $verdicts keeps the default outputs" \
      "$(is "$(outputs "${args[@]}" --input round-trips="$mode")" "${default_outputs[$verdicts]}")"
  done
done

echo "case: every-job selects every job on a branch"
got=$(outputs --event workflow_dispatch --ref refs/heads/feature --input every-job=true --verdicts false)
check "every one of them is true" "$(is "$(off_of "$got")" "")"
check "ref_is_main stays false" "$(is "$(value "$got" ref_is_main)" false)"
got=$(outputs --event workflow_dispatch --ref refs/heads/feature --input every-job=false --verdicts false)
check "every-job=false retains the graph answer and native policy" \
  "$(is "$(selecting "$got")" "$(selecting "$native_baseline")")"

echo "case: a dispatch of a ref that is no branch selects every job"
got=$(outputs --event workflow_dispatch --ref refs/tags/main --verdicts false)
check "a tag named main: every one of them is true" "$(is "$(off_of "$got")" "")"
check "  and ref_is_main is false" "$(is "$(value "$got" ref_is_main)" false)"
got=$(outputs --event workflow_dispatch --ref refs/tags/v1 --verdicts false)
check "another tag: every one of them is true" "$(is "$(off_of "$got")" "")"

# step_runs <workflow> <step name> <argument>...: `runs` when that step of the changes job runs on
# that run, `skipped` when it does not (ci_router_outputs.py --step-env refuses a skipped step).
step_runs() {
  local workflow=$1 step=$2 err
  shift 2
  if err=$("$script_dir/ci_router_outputs.py" "$workflow" --step-env "$step" "$@" 2>&1 >/dev/null); then
    echo runs
  elif grep -q 'is skipped, so it is handed no env' <<<"$err"; then
    echo skipped
  else
    echo "refused: $err"
  fi
}
# A plan step that planned the query, so each Bazel step's `if:` reads the scope step's terms
# alone.
printf 'mode=query\nquery=true\n' > "$work/plan-query.out"
query_step="Ask bazel-diff which tests the change reaches"
echo "case: no Bazel step runs on a run that selects every job, the two-build job or the formal-models job alone, whatever the plan says"
check "$query_step: runs on a merge group the plan queries" \
  "$(is "$(step_runs "$ci" "$query_step" --event merge_group --step-outputs plan="$work/plan-query.out")" runs)"
check "$query_step: skipped on a scheduled run" \
  "$(is "$(step_runs "$ci" "$query_step" --event schedule --step-outputs plan="$work/plan-query.out")" skipped)"
check "$query_step: skipped on a dispatch of main" \
  "$(is "$(step_runs "$ci" "$query_step" --event workflow_dispatch --ref refs/heads/main --step-outputs plan="$work/plan-query.out")" skipped)"
check "$query_step: skipped on a two-build dispatch" \
  "$(is "$(step_runs "$ci" "$query_step" --event workflow_dispatch --ref refs/tags/v1 --input two-builds-previous="$old" --step-outputs plan="$work/plan-query.out")" skipped)"
check "$query_step: skipped on a formal-models-deep dispatch" \
  "$(is "$(step_runs "$ci" "$query_step" --event workflow_dispatch --ref refs/heads/feature --input formal-models-deep=true --step-outputs plan="$work/plan-query.out")" skipped)"
check "and the query is skipped where the plan does not query" \
  "$(is "$(step_runs "$ci" "$query_step" --event merge_group)" skipped)"
broken=$(copy_with "$work/bazel-step-no-scope" ci.yaml \
  "id: affected
        if: \${{ !steps.scope.outputs.every_job && !steps.scope.outputs.two_builds_alone && !steps.scope.outputs.formal_models_deep && steps.plan.outputs.query == 'true' }}" \
  "id: affected
        if: \${{ steps.plan.outputs.query == 'true' }}")
check "a query step without the scope terms runs on a scheduled run the plan said to query" \
  "$(is "$(step_runs "$broken" "$query_step" --event schedule --step-outputs plan="$work/plan-query.out")" runs)"

echo "case: the answer step is told how each step it reads ended"
got=$("$script_dir/ci_router_outputs.py" "$ci" --event merge_group --step-outputs plan="$work/plan-query.out" \
  --step-env "Answer which jobs and units run, and on which targets")
check "on a merge group the plan queries: every step it reads ran" \
  "$(is "$got" '{"EVENT_FIELDS": "/home/runner/work/_temp/event-fields/event-fields.json", "OUTCOMES": "plan=success setup=success affected=success"}')"
got=$("$script_dir/ci_router_outputs.py" "$ci" --event schedule \
  --step-env "Answer which jobs and units run, and on which targets")
check "on a scheduled run: the plan ran and every Bazel step was skipped" \
  "$(is "$got" '{"EVENT_FIELDS": "/home/runner/work/_temp/event-fields/event-fields.json", "OUTCOMES": "plan=success setup=skipped affected=skipped"}')"

# A dispatch that names two-builds-previous runs the two-build job alone
# (.github/ci-notes/ci.md#a-dispatch-that-names-a-previous-build-runs-the-two-build-job-alone):
# release-envoy-listener.yaml's at a release's tag, which selects every job without the input, and
# one of a branch. The scope step refuses it beside a dispatch of main or every-job. What the select
# step answers there is bazel-select.test.sh's two-build row (the two-build job alone, whole), so
# these cases hand it an answer that reached nothing.
echo "case: a dispatch that names two-builds-previous selects the two-build job and its Go step alone"
for ref in refs/tags/legion-envoy-v1.2.3 refs/heads/feature; do
  got=$(outputs --event workflow_dispatch --ref "$ref" --input two-builds-previous="$old" --verdicts false)
  check "$ref: exactly the two" "$(is "$(on_of "$got")" "dispatch_two_builds dispatch_two_builds_go ")"
done
got=$(outputs --event workflow_dispatch --ref refs/heads/feature --input two-builds-previous= --verdicts false)
check "an empty two-builds-previous retains the graph answer and native policy" \
  "$(is "$(selecting "$got")" "$(selecting "$native_baseline")")"
got=$(outputs --event workflow_dispatch --ref refs/tags/v1 --input two-builds-previous= --verdicts false)
check "  and a tag then still selects every job" "$(is "$(off_of "$got")" "")"
for refused in "--ref refs/heads/main" "--ref refs/heads/feature --input every-job=true"; do
  status=0
  # shellcheck disable=SC2086 # $refused is the argument list, split on purpose
  said=$("$script_dir/ci_router_outputs.py" "$ci" --event workflow_dispatch $refused \
    --input two-builds-previous="$old" 2>&1) || status=$?
  check "$refused: refused" "$(is "$status" 2)"
  check "$refused: naming why" "$(contains "$said" 'step scope exited 1: ::error::two-builds-previous runs the two-build job alone')"
done

echo "case: a two-build output without its term, or a scope step that selects every job beside it, fails the two-build case"
broken=$(copy_with "$work/two-builds-no-go-term" ci.yaml \
  "steps.scope.outputs.two_builds_alone && 'true' || steps.select.outputs.dispatch_two_builds_go" \
  "steps.select.outputs.dispatch_two_builds_go")
got=$(outputs_of "$broken" --event workflow_dispatch --ref refs/tags/legion-envoy-v1.2.3 --input two-builds-previous="$old" --verdicts false)
check "no term on the Go output: the Go step's output is off" "$(is "$(on_of "$got")" "dispatch_two_builds ")"
broken=$(copy_with "$work/two-builds-every-job" ci.yaml '[ -z "$t" ] && [ -z "$d" ] && [ "$GITHUB_EVENT_NAME"' '[ "$GITHUB_EVENT_NAME"')
got=$(outputs_of "$broken" --event workflow_dispatch --ref refs/tags/legion-envoy-v1.2.3 --input two-builds-previous="$old" --verdicts false)
check "a scope step that selects every job beside it: a release's tag then selects every job" "$(is "$(off_of "$got")" "")"

# A dispatch that sets formal-models-deep runs the formal-models job alone
# (.github/ci-notes/ci.md#a-dispatch-can-run-the-formal-models-at-deep-depth), of a branch or of
# main. The scope step refuses it on a tag and beside every-job or two-builds-previous. What the
# select step answers there is bazel-select.test.sh's formal-models row (that job alone, whole),
# so these cases hand it an answer that reached nothing.
echo "case: a dispatch that sets formal-models-deep selects the formal-models job alone"
for branch in feature main; do
  got=$(outputs --event workflow_dispatch --ref "refs/heads/$branch" --input formal-models-deep=true --verdicts false)
  check "$branch: only formal_models" "$(is "$(on_of "$got")" "formal_models ")"
done
for refused in "--ref refs/tags/v1" \
  "--ref refs/heads/feature --input every-job=true" "--ref refs/heads/feature --input two-builds-previous=$old"; do
  status=0
  # shellcheck disable=SC2086 # $refused is the argument list, split on purpose
  said=$("$script_dir/ci_router_outputs.py" "$ci" --event workflow_dispatch $refused \
    --input formal-models-deep=true 2>&1) || status=$?
  check "$refused: refused" "$(is "$status" 2)"
  check "$refused: naming why" "$(contains "$said" 'step scope exited 1: ::error::formal-models-deep runs alone')"
done

# plan_base_of <workflow> <argument>...: the BASE the plan step is handed, its env as the runner
# evaluates it when that step starts.
plan_base_of() {
  local workflow=$1
  shift
  "$script_dir/ci_router_outputs.py" "$workflow" --step-env "Decide how this run answers" "$@" |
    python3 -c 'import json, sys; print("base=" + json.load(sys.stdin).get("BASE", ""))'
}
merge_base=3333333333333333333333333333333333333333
# A pull request event's own base.sha, older than the merge commit's first parent once main has moved.
event_base=4444444444444444444444444444444444444444
# A merge group event's own base_sha: the head of the group ahead of it, for any group behind the
# queue's front (.github/ci-notes/ci.md#the-commit-a-change-is-measured-against).
group_ahead=6666666666666666666666666666666666666666
echo "case: the plan step measures a change against the commit it lands onto"
# The query compares the head with the base it is handed: a branch's dispatch handed none
# could not ask, where its merge group does. A pull request's base is the first parent of its merge
# commit, which the base step finds, and never the event's base.sha; a merge group's is main's
# commit under it, which the base step finds too, and never the event's base_sha, the head of the
# group ahead (.github/ci-notes/ci.md#the-commit-a-change-is-measured-against).
check "a dispatch of a branch: the merge base the base step finds" \
  "$(is "$(plan_base_of "$ci" --event workflow_dispatch --ref refs/heads/feature --base "$merge_base")" "base=$merge_base")"
check "a merge group: main's commit under it, which the base step finds, not the event's base_sha, the head of the group ahead" \
  "$(is "$(plan_base_of "$ci" --event merge_group --base "$merge_base" --group-base "$group_ahead")" "base=$merge_base")"
check "a pull request: the first parent the base step finds, not the event's own base" \
  "$(is "$(plan_base_of "$ci" --event pull_request --base "$merge_base" --pull-base "$event_base")" "base=$merge_base")"
check "a dispatch of main: none, since it selects every job" \
  "$(is "$(plan_base_of "$ci" --event workflow_dispatch --ref refs/heads/main --base "$merge_base")" "base=")"
check "a deep dispatch of main or of a branch: none, since it runs the formal-models job alone" \
  "$(is "$(plan_base_of "$ci" --event workflow_dispatch --ref refs/heads/main --input formal-models-deep=true --base "$merge_base")$(plan_base_of "$ci" --event workflow_dispatch --ref refs/heads/feature --input formal-models-deep=true --base "$merge_base")" "base=base=")"
check "every-job: none" \
  "$(is "$(plan_base_of "$ci" --event workflow_dispatch --ref refs/heads/feature --input every-job=true --base "$merge_base")" "base=")"
check "a dispatch of a tag: none" \
  "$(is "$(plan_base_of "$ci" --event workflow_dispatch --ref refs/tags/main --base "$merge_base")" "base=")"

# base_env_of <workflow> <argument>...: the MIGRATION_BASE the base step hands
# edited-migrations-base.sh, its env as the runner evaluates it when that step starts (<unset> when
# the step's env holds no such name).
base_env_of() {
  local workflow=$1
  shift
  "$script_dir/ci_router_outputs.py" "$workflow" --step-env "Find the commit this run's change is measured against" "$@" |
    python3 -c 'import json, sys; print("MIGRATION_BASE=" + json.load(sys.stdin).get("MIGRATION_BASE", "<unset>"))'
}
named_base=5555555555555555555555555555555555555555
echo "case: a dispatch of a branch that names migration-base is measured against that commit"
# This reads the base step's env as ci.yaml writes it. edited-migrations-base.sh reads the input
# from MIGRATION_BASE alone and then prints that commit (edited-migrations-base.test.sh, "a
# migration-base named on a branch's dispatch is the base, over the merge base"), and the plan step
# is handed what the base step prints (the case above). Without the variable, a dispatch that names
# a base is measured against the merge base with main, whose diff holds every file the branch
# changed.
check "a dispatch of a branch that names migration-base hands the base step that commit" \
  "$(is "$(base_env_of "$ci" --event workflow_dispatch --ref refs/heads/feature --input migration-base="$named_base")" "MIGRATION_BASE=$named_base")"
check "  one that names none hands it nothing, so the script takes the merge base with main" \
  "$(is "$(base_env_of "$ci" --event workflow_dispatch --ref refs/heads/feature)" "MIGRATION_BASE=")"
check "  a pull request hands it nothing, so the script takes the merge commit's first parent" \
  "$(is "$(base_env_of "$ci" --event pull_request)" "MIGRATION_BASE=")"
broken=$(copy_with "$work/base-no-migration-base" ci.yaml \
  $'        env:\n          MIGRATION_BASE: ${{ inputs.migration-base }}\n        run: |\n          sha=$(.github/scripts/edited-migrations-base.sh)' \
  $'        run: |\n          sha=$(.github/scripts/edited-migrations-base.sh)')
check "a base step that passes no MIGRATION_BASE fails it: the named commit never reaches the script" \
  "$(is "$(base_env_of "$broken" --event workflow_dispatch --ref refs/heads/feature --input migration-base="$named_base")" "MIGRATION_BASE=<unset>")"

# concurrency_of <workflow> <argument>...: the run's concurrency group and cancel-in-progress.
concurrency_of() {
  local workflow=$1
  shift
  "$script_dir/ci_router_outputs.py" "$workflow" --concurrency "$@" | tr '\n' ' '
}
echo "case: a newer dispatch of a branch cancels the older one; a dispatch of main never is"
check "a pull request keys on its number and cancels" \
  "$(is "$(concurrency_of "$ci" --event pull_request)" "group=ci-1 cancel-in-progress=true ")"
check "a merge group keys on its commit and is never cancelled" \
  "$(is "$(concurrency_of "$ci" --event merge_group --sha "$old")" "group=ci-$old cancel-in-progress=false ")"
check "a dispatch of main keys on its commit and is never cancelled" \
  "$(is "$(concurrency_of "$ci" --event workflow_dispatch --ref refs/heads/main --sha "$old")" "group=ci-$old cancel-in-progress=false ")"
check "  so a second dispatch of main at another commit is a group of its own" \
  "$(is "$(concurrency_of "$ci" --event workflow_dispatch --ref refs/heads/main --sha "$new")" "group=ci-$new cancel-in-progress=false ")"
check "a dispatch of a branch keys on the branch and cancels" \
  "$(is "$(concurrency_of "$ci" --event workflow_dispatch --ref refs/heads/feature --sha "$old")" "group=ci-refs/heads/feature cancel-in-progress=true ")"
check "  and a newer dispatch of it at another commit joins that group" \
  "$(is "$(concurrency_of "$ci" --event workflow_dispatch --ref refs/heads/feature --sha "$new")" "group=ci-refs/heads/feature cancel-in-progress=true ")"
check "  while another branch is another group" \
  "$(is "$(concurrency_of "$ci" --event workflow_dispatch --ref refs/heads/other)" "group=ci-refs/heads/other cancel-in-progress=true ")"
check "a branch spelled Main keys on its commit, since the expression ignores case, and is never cancelled" \
  "$(is "$(concurrency_of "$ci" --event workflow_dispatch --ref refs/heads/Main --sha "$old")" "group=ci-$old cancel-in-progress=false ")"
check "a branch's deep dispatch does not cancel and has its own run-level group" \
  "$(is "$(concurrency_of "$ci" --event workflow_dispatch --ref refs/heads/feature --sha "$old" --run-id 7654321 --input formal-models-deep=true)" \
    "group=ci-formal-models-deep-7654321 cancel-in-progress=false ")"

echo "case: a scheduled run is a group of its own, keyed on its run id, and is never cancelled"
check "a scheduled run keys on its run id" \
  "$(is "$(concurrency_of "$ci" --event schedule --sha "$old" --run-id 46000000001)" "group=ci-schedule-46000000001 cancel-in-progress=false ")"
check "  so a second scheduled run at the same commit is another group" \
  "$(is "$(concurrency_of "$ci" --event schedule --sha "$old" --run-id 46000000002)" "group=ci-schedule-46000000002 cancel-in-progress=false ")"

echo "case: two-build dispatches share a group only with the same ref and previous build"
for ref in refs/tags/legion-envoy-v1.2.3 refs/heads/feature; do
  check "$ref without a previous build keeps its group" \
    "$(is "$(concurrency_of "$ci" --event workflow_dispatch --ref "$ref" --sha "$old")" "group=ci-$ref cancel-in-progress=true ")"
  check "$ref with an empty previous build keeps its group" \
    "$(is "$(concurrency_of "$ci" --event workflow_dispatch --ref "$ref" --input two-builds-previous=)" "group=ci-$ref cancel-in-progress=true ")"
  for sha in "$old" "$new"; do
    check "$ref with previous $old at $sha uses the same separate group" \
      "$(is "$(concurrency_of "$ci" --event workflow_dispatch --ref "$ref" --sha "$sha" --input two-builds-previous="$old")" "group=ci-$ref-$old cancel-in-progress=true ")"
  done
  check "$ref with another previous build uses another group" \
    "$(is "$(concurrency_of "$ci" --event workflow_dispatch --ref "$ref" --input two-builds-previous="$new")" "group=ci-$ref-$new cancel-in-progress=true ")"
done
check "a dispatch of main that names a previous build, which the scope step refuses, is a group of its own at its commit, never cancelled" \
  "$(is "$(concurrency_of "$ci" --event workflow_dispatch --ref refs/heads/main --sha "$old" --input two-builds-previous="$new")" "group=ci-$old-$new cancel-in-progress=false ")"
broken=$(copy_with "$work/concurrency-no-previous" ci.yaml "}}\${{ inputs.two-builds-previous && '-' || '' }}\${{ inputs.two-builds-previous }}" '}}')
check "a group that reads no previous build fails it: a tag's two-build run and one beside another release then share the tag's group" \
  "$(is "$(concurrency_of "$broken" --event workflow_dispatch --ref refs/tags/legion-envoy-v1.2.3 --input two-builds-previous="$new")" "group=ci-refs/tags/legion-envoy-v1.2.3 cancel-in-progress=true ")"

echo "case: a scope step that reads no main fails the dispatch-of-main case"
broken=$(copy_with "$work/scope-no-main" ci.yaml '[ "$IS_MAIN" = true ] || ' '')
got=$(outputs_of "$broken" --event workflow_dispatch --ref refs/heads/main --verdicts false)
check "a dispatch of main then selects only its native baseline" \
  "$(is "$(selecting "$got")" "$(selecting "$native_baseline")")"

echo "case: a scope step without its schedule arm fails the scheduled-run case"
broken=$(copy_with "$work/scope-no-schedule" ci.yaml $'\n          [ "$GITHUB_EVENT_NAME" != schedule ] || v=true' '')
got=$(outputs_of "$broken" --event schedule --verdicts false)
check "a scheduled run then selects only its native baseline" \
  "$(is "$(selecting "$got")" "$(selecting "$native_baseline")")"

echo "case: a scope step that reads no branch test fails the tag case"
broken=$(copy_with "$work/scope-no-branch" ci.yaml ' || [[ $GITHUB_REF != refs/heads/* ]]' '')
got=$(outputs_of "$broken" --event workflow_dispatch --ref refs/tags/main --verdicts false)
check "a dispatch of a tag named main then selects only its native baseline" \
  "$(is "$(selecting "$got")" "$(selecting "$native_baseline")")"

echo "case: a scope step that writes every_job=false fails the branch case"
# 'false' is a non-empty string, which an expression reads as true, so every output would turn on.
broken=$(copy_with "$work/scope-writes-false" ci.yaml '&& v=true || v=' '&& v=true || v=false')
got=$(outputs_of "$broken" --event workflow_dispatch --ref refs/heads/feature --verdicts false)
check "a dispatch of a branch then selects every job" "$(is "$(off_of "$got")" "")"
got=$(outputs_of "$broken" --event pull_request --verdicts false)
check "  and so does a pull request the tool reached nothing of" "$(is "$(on_of "$got" | grep -c typecheck)" 1)"

echo "case: an output that lost its answer fails the all-answers case, which equality alone misses"
broken=$(copy_with "$work/output-no-answer" ci.yaml "typecheck: \${{ steps.scope.outputs.every_job && 'true' || steps.select.outputs.typecheck }}" "typecheck: \${{ steps.scope.outputs.every_job }}")
dispatched=$(outputs_of "$broken" --event workflow_dispatch --ref refs/heads/feature --verdicts true)
check "every answer true: the branch then leaves exactly typecheck off" "$(is "$(off_of "$dispatched")" "typecheck ")"
check "  while a merge group leaves it off too, so the two still agree" \
  "$(is "$(selecting "$dispatched")" "$(selecting "$(outputs_of "$broken" --event merge_group --verdicts true)")")"

echo "case: an output still forced on every dispatch fails the branch case"
broken=$(copy_with "$work/output-every-dispatch" ci.yaml "typecheck: \${{ steps.scope.outputs.every_job" "typecheck: \${{ github.event_name == 'workflow_dispatch'")
got=$(outputs_of "$broken" --event workflow_dispatch --ref refs/heads/feature --verdicts false)
check "a dispatch of a branch then selects typecheck despite no graph reach" "$(is "$(value "$got" typecheck)" true)"
check "  and leaves every unrelated output at its native baseline" \
  "$(others_equal "$(selecting "$got")" "$(selecting "$native_baseline")" typecheck)"
check "  while a merge group with the same answer keeps its native baseline" \
  "$(is "$(selecting "$(outputs_of "$broken" --event merge_group --verdicts false)")" "$(selecting "$native_baseline")")"

echo "case: a cancel key without the dispatch arm fails the branch case"
broken=$(copy_with "$work/no-dispatch-key" ci.yaml "github.event_name == 'workflow_dispatch' && github.ref != 'refs/heads/main' && github.ref || " "")
check "a dispatch of a branch then keys on its commit" \
  "$(contains "$(concurrency_of "$broken" --event workflow_dispatch --ref refs/heads/feature --sha "$old")" "^group=ci-$old ")"

echo "case: a cancel key without the schedule arm fails the scheduled-run case"
broken=$(copy_with "$work/no-schedule-key" ci.yaml "github.event_name == 'schedule' && format('schedule-{0}', github.run_id) || " "")
check "a scheduled run then keys on its commit, the group a dispatch of main at that commit joins" \
  "$(is "$(concurrency_of "$broken" --event schedule --sha "$old" --run-id 46000000001)" "group=ci-$old cancel-in-progress=false ")"

echo "case: a plan step handed no merge base fails the branch, pull-request and merge-group cases"
# The copy is a plan step that reads the merge group event's own base_sha and no step's commit.
broken=$(copy_with "$work/no-merge-base" ci.yaml \
  'BASE: ${{ steps.base.outputs.sha }}' \
  'BASE: ${{ github.event.merge_group.base_sha }}')
check "a dispatch of a branch then hands the plan no base" \
  "$(is "$(plan_base_of "$broken" --event workflow_dispatch --ref refs/heads/feature --base "$merge_base")" "base=")"
check "  nor does a pull request" \
  "$(is "$(plan_base_of "$broken" --event pull_request --base "$merge_base" --pull-base "$event_base")" "base=")"
check "  and a merge group hands it the head of the group ahead" \
  "$(is "$(plan_base_of "$broken" --event merge_group --base "$merge_base" --group-base "$group_ahead")" "base=$group_ahead")"

echo "case: a plan step that reads the merge group event's base first fails the merge-group case"
# The copy is a plan step that reads the merge group event's own base_sha first.
broken=$(copy_with "$work/group-event-base" ci.yaml \
  'BASE: ${{ steps.base.outputs.sha }}' \
  'BASE: ${{ github.event.merge_group.base_sha || steps.base.outputs.sha }}')
check "a merge group then hands the plan the head of the group ahead" \
  "$(is "$(plan_base_of "$broken" --event merge_group --base "$merge_base" --group-base "$group_ahead")" "base=$group_ahead")"
check "  while a dispatch of a branch still hands the merge base" \
  "$(is "$(plan_base_of "$broken" --event workflow_dispatch --ref refs/heads/feature --base "$merge_base")" "base=$merge_base")"

echo "case: a plan step that reads the pull request event's base fails the pull-request case"
broken=$(copy_with "$work/event-base" ci.yaml \
  'BASE: ${{ steps.base.outputs.sha }}' \
  'BASE: ${{ github.event.pull_request.base.sha || steps.base.outputs.sha }}')
check "a pull request then hands the plan the event's older base" \
  "$(is "$(plan_base_of "$broken" --event pull_request --base "$merge_base" --pull-base "$event_base")" "base=$event_base")"

# The base step's condition as the workflow holds it, which the copies below change.
base_if="if: \${{ github.event_name == 'pull_request' || github.event_name == 'merge_group' || (github.event_name == 'workflow_dispatch' && !steps.scope.outputs.every_job && !steps.scope.outputs.formal_models_deep) }}"
echo "case: a base step that runs on no pull request fails the pull-request case"
broken=$(copy_with "$work/base-no-pull-request" ci.yaml "$base_if" "${base_if/"github.event_name == 'pull_request' || "/}")
check "a pull request then hands the plan no base" \
  "$(is "$(plan_base_of "$broken" --event pull_request --base "$merge_base" --pull-base "$event_base")" "base=")"

echo "case: a base step that runs on no merge group fails the merge-group case"
broken=$(copy_with "$work/base-no-merge-group" ci.yaml "$base_if" "${base_if/"github.event_name == 'merge_group' || "/}")
check "a merge group then hands the plan no base" \
  "$(is "$(plan_base_of "$broken" --event merge_group --base "$merge_base" --group-base "$group_ahead")" "base=")"

echo "case: a base step that runs on every dispatch fails the dispatch-of-main case"
# edited-migrations-base.sh exits 2 on a dispatch of main that names no migration-base, which would
# fail the changes job of every bypass check.
broken=$(copy_with "$work/base-every-dispatch" ci.yaml "github.event_name == 'workflow_dispatch' && !steps.scope.outputs.every_job" \
  "github.event_name == 'workflow_dispatch'")
check "a dispatch of main then runs the base step" \
  "$(is "$(plan_base_of "$broken" --event workflow_dispatch --ref refs/heads/main --base "$merge_base")" "base=$merge_base")"

echo "case: a plan step that starts before the base step is handed no merge base"
# The runner evaluates a step's env: when that step starts, over the outputs of the steps before it
# alone. In this copy the base step comes after the plan step, so on a dispatch of a branch and on a
# merge group the plan starts while steps.base.outputs.sha is still unwritten, and is handed no
# base, though the base step runs later. A reader that evaluated the env after every step had run
# would hand it the merge base here as in ci.yaml's own order; this case fails that reader.
base_step=$(cat <<YAML
      # why: .github/ci-notes/ci.md#the-commit-a-change-is-measured-against
      - name: Find the commit this run's change is measured against
        id: base
        $base_if
        timeout-minutes: 3
        env:
          MIGRATION_BASE: \${{ inputs.migration-base }}
        run: |
          sha=\$(.github/scripts/edited-migrations-base.sh)
          echo "sha=\$sha" >> "\$GITHUB_OUTPUT"
YAML
)
plan_run='        run: bazel/bazel-select.sh plan'
broken=$(copy_with "$work/base-after-plan" ci.yaml "$base_step"$'\n' "" \
  "$plan_run"$'\n' "$plan_run"$'\n'"$base_step"$'\n')
check "ci.yaml's order: a dispatch of a branch hands the plan the merge base" \
  "$(is "$(plan_base_of "$ci" --event workflow_dispatch --ref refs/heads/feature --base "$merge_base")" "base=$merge_base")"
check "the base step after the plan: a dispatch of a branch hands it no base" \
  "$(is "$(plan_base_of "$broken" --event workflow_dispatch --ref refs/heads/feature --base "$merge_base")" "base=")"
check "  nor does a merge group" \
  "$(is "$(plan_base_of "$broken" --event merge_group --base "$merge_base" --group-base "$group_ahead")" "base=")"

echo "case: an expression this reader does not model is refused, never read as false"
mkdir -p "$work/.github/workflows"
cat > "$work/.github/workflows/ci.yaml" <<'YAML'
jobs:
  changes:
    outputs:
      x: ${{ github.actor == 'someone' && 'true' || 'false' }}
YAML
set +e
err=$("$script_dir/ci_router_outputs.py" "$work/.github/workflows/ci.yaml" --event pull_request 2>&1 >/dev/null)
status=$?
set -e
check "exits 2" "$(is "$status" 2)"
check "names the output and the context" "$(contains "$err" 'output x: context github.actor is outside the modelled contexts')"

echo "case: interpolation keeps whole-expression types and joins embedded expressions as text"
interpolated=$(PYTHONDONTWRITEBYTECODE=1 python3 - "$script_dir" "$repo/.github/actions/bazel-test/action.yml" <<'PY'
import json
from pathlib import Path
import sys
import yaml
sys.path.insert(0, sys.argv[1])
from ci_router_outputs import Evaluator, Refused, evaluated_env, interpolate

evaluator = Evaluator({
    "runner": {"temp": "/runner/temp"},
    "inputs": {"job": "daemon-go", "unit": "legs", "leg": "2"},
})
action = yaml.safe_load(Path(sys.argv[2]).read_text())
step = next(step for step in action["runs"]["steps"]
            if step.get("name") == "Keep each Go test target's test2json events")
values = {
    "env": evaluated_env(step, evaluator),
    "adjacent": interpolate("${{ false }}${{ 0 }}${{ null }}", evaluator),
    "mixed": interpolate("before-${{ 'a}}''b' }}-${{ true }}-after", evaluator),
    "literal": interpolate("literal }} text", evaluator),
}
for name, expression in {
    "boolean": "${{ false }}",
    "number": "${{ 2.5 }}",
    "null": "${{ null }}",
    "array": "${{ fromJSON('[1,2]') }}",
    "object": """${{ fromJSON('{"legs":[1,2]}') }}""",
    "quoted": "${{ 'left}}''${{right' }}",
    "format": "${{ format('{{{0}}}', 'item') }}",
}.items():
    values[name] = interpolate(expression, evaluator)
try:
    interpolate("prefix-${{ 'not closed }}", evaluator)
    values["malformed_refused"] = False
except Refused:
    values["malformed_refused"] = True
for name, result in values.items():
    print(name + "=" + json.dumps(result, separators=(",", ":"), sort_keys=True))
PY
)
check "the real Go-event step receives its complete OUT, UNIT and LEG" \
  "$(is "$(value "$interpolated" env)" '{"LEG":"2","OUT":"/runner/temp/bazel-test/daemon-go-legs-2","UNIT":"legs"}')"
check "adjacent expressions use GitHub's boolean, number and null text" "$(is "$(value "$interpolated" adjacent)" '"false0"')"
check "mixed text preserves quoted closing delimiters and doubled quotes" "$(is "$(value "$interpolated" mixed)" "\"before-a}}'b-true-after\"")"
check "literal closing braces stay literal" "$(is "$(value "$interpolated" literal)" '"literal }} text"')"
check "a whole boolean stays a boolean" "$(is "$(value "$interpolated" boolean)" false)"
check "a whole number stays a number" "$(is "$(value "$interpolated" number)" 2.5)"
check "a whole null stays null" "$(is "$(value "$interpolated" null)" null)"
check "a whole array stays an array" "$(is "$(value "$interpolated" array)" '[1,2]')"
check "a whole object stays an object" "$(is "$(value "$interpolated" object)" '{"legs":[1,2]}')"
check "quoted delimiters and expression openers stay inside one expression" "$(is "$(value "$interpolated" quoted)" "\"left}}'\${{right\"")"
check "format still reads quoted doubled braces" "$(is "$(value "$interpolated" format)" '"{item}"')"
check "a malformed embedded expression is refused, not left as literal text" "$(is "$(value "$interpolated" malformed_refused)" true)"

echo "case: matrix properties and composite cache switches use the shared evaluator's native values"
switches=$(PYTHONDONTWRITEBYTECODE=1 python3 - "$script_dir" <<'PY'
import json, sys
sys.path.insert(0, sys.argv[1])
from ci_router_outputs import Evaluator, input_enabled, interpolate
print("matrix=" + interpolate("${{ matrix.job }}-${{ matrix.leg }}", Evaluator({"matrix": {"job": "lint", "leg": 2}})))
print("switches=" + json.dumps([input_enabled(value) for value in
                               (False, "false", "FALSE", True, "true", "", None, " false ")],
                              separators=(",", ":")))
print("default=" + str(input_enabled()).lower())
PY
)
check "matrix properties share interpolation and scalar conversion" "$(is "$(value "$switches" matrix)" lint-2)"
check "only false, in either scalar spelling, disables a composite cache switch" \
  "$(is "$(value "$switches" switches)" '[false,false,false,true,true,true,true,true]')"
check "an omitted switch is enabled" "$(is "$(value "$switches" default)" true)"

echo "case: format() writes its values in, reads a doubled brace as one, and refuses a brace it cannot read"
mkdir -p "$work/format/.github/workflows" "$work/format-brace/.github/workflows"
cat > "$work/format/.github/workflows/ci.yaml" <<'YAML'
jobs:
  changes:
    outputs:
      x: ${{ format('{{{0}}}-{1}-{0}', github.event_name, 2) }}
YAML
check "each value written in, each doubled brace one brace" \
  "$(is "$("$script_dir/ci_router_outputs.py" "$work/format/.github/workflows/ci.yaml" --event schedule)" "x={schedule}-2-schedule")"
cat > "$work/format-brace/.github/workflows/ci.yaml" <<'YAML'
jobs:
  changes:
    outputs:
      x: ${{ format('{0}-{1}', github.event_name) }}
YAML
set +e
err=$("$script_dir/ci_router_outputs.py" "$work/format-brace/.github/workflows/ci.yaml" --event schedule 2>&1 >/dev/null)
status=$?
set -e
check "a number past the values given exits 2" "$(is "$status" 2)"
check "  naming the output and the brace" "$(contains "$err" "output x: format of '{0}-{1}' holds '{1}'")"

# steps_of <workflow> <job> <argument>...: each step of the workflow that job calls whose `if:`
# reads an input the job fills from the changes job, as `step=true|false`, sorted
# (ci_router_outputs.py --steps).
steps_of() {
  local workflow=$1 job=$2
  shift 2
  "$script_dir/ci_router_outputs.py" "$workflow" --steps "$job" "$@" | sort
}
# running <steps text>: the steps that run, one per line.
running() { sed -n 's/=true$//p' <<<"$1"; }
# notices_of <steps text>: the lines of the steps go_notices gates inside lint's merge-group
# and daily job.
mapfile -t notice_steps < <(python3 -c '
import sys, yaml
for job in (yaml.safe_load(open(sys.argv[1]))["jobs"] or {}).values():
    for step in (job or {}).get("steps") or []:
        if "inputs.go_notices" in str(step.get("if", "")):
            print(str(step.get("name") or step.get("id") or step.get("run") or step.get("uses") or "").strip())
' "$repo/.github/workflows/ci-job-lint.yaml")
notices_of() {
  local line name
  while IFS= read -r line; do
    for name in "${notice_steps[@]}"; do
      if [ "${line%=*}" = "$name" ]; then echo "$line"; fi
    done
  done <<<"$1"
}
echo "case: the two step gates run their steps on the tool's answer for the unit each names"
# go_notices gates the notices steps of the lint job (.github/workflows/ci-job-lint.yaml), and
# dispatch_two_builds_go the Go step of the two-build job; each is the select step's answer for
# the unit named after it (bazel/bazel-select.sh), held to the steps it gates here.
notices=$(notices_of "$(steps_of "$ci" lint --event merge_group --verdicts false --verdict go_notices=true)")
check "go_notices true: the lint job's notices steps run" "$(is "$(running "$notices" | grep -c . || true)" "$(grep -c . <<<"$notices")")"
check "  and there are some to run" "$(is "$([ "$(grep -c . <<<"$notices")" -gt 0 ] && echo yes)" yes)"
check "  all ${#notice_steps[@]} of them" "$(is "$(grep -c . <<<"$notices")" "${#notice_steps[@]}")"
check "go_notices false: none of them runs" \
  "$(is "$(running "$(notices_of "$(steps_of "$ci" lint --event merge_group --verdicts false)")")" "")"
check "a scheduled run runs them whatever the tool answers" \
  "$(is "$(running "$(notices_of "$(steps_of "$ci" lint --event schedule --verdicts false)")" | grep -c . || true)" "$(grep -c . <<<"$notices")")"
two=$(steps_of "$ci" dispatch-two-builds --event merge_group --verdicts false --verdict dispatch_two_builds=true --verdict dispatch_two_builds_go=true)
check "dispatch_two_builds_go true: the two-build job's Go test step runs" \
  "$(is "$(running "$two" | grep -c '^Two-build tests of the Dispatch server$' || true)" 1)"
check "dispatch_two_builds_go false: it does not" \
  "$(is "$(running "$(steps_of "$ci" dispatch-two-builds --event merge_group --verdicts false --verdict dispatch_two_builds=true)" | grep -c '^Two-build tests of the Dispatch server$' || true)" 0)"
check "a two-build dispatch runs it, whatever the tool answers" \
  "$(is "$(running "$(steps_of "$ci" dispatch-two-builds --event workflow_dispatch --ref refs/tags/v1 --input two-builds-previous="$old" --verdicts false)" | grep -c '^Two-build tests of the Dispatch server$' || true)" 1)"
broken=$(copy_with "$work/gate-negated" ci-job-dispatch-two-builds.yaml \
  "      - name: Two-build tests of the Dispatch server"$'\n'"        if: inputs.dispatch_two_builds_go == 'true'" \
  "      - name: Two-build tests of the Dispatch server"$'\n'"        if: inputs.dispatch_two_builds_go != 'true'")
check "a step whose gate is turned around runs where the gate is false" \
  "$(is "$(running "$(steps_of "$broken" dispatch-two-builds --event merge_group --verdicts false --verdict dispatch_two_builds=true)" | grep -c '^Two-build tests of the Dispatch server$' || true)" 1)"

# jobs_of <workflow> <job> <argument>...: each job of the workflow that job calls, as
# `job=true|false`, and for each that runs, `job.matrix.<key>=<JSON>` of each matrix key an
# expression gives (ci_router_outputs.py --jobs).
jobs_of() {
  local workflow=$1 job=$2
  shift 2
  "$script_dir/ci_router_outputs.py" "$workflow" --jobs "$job" "$@"
}
# sub_jobs <jobs text>: its job lines, without the matrices.
sub_jobs() { grep -v '\.matrix\.' <<<"$1" || true; }
# unit_legs <file> <sub-job>: the legs that sub-job's BAZEL_UNIT names, as a matrix lists them.
unit_legs() {
  python3 - "$repo/.github/workflows/$1" "$2" <<'PY'
import json, re, sys, yaml
unit = str(yaml.safe_load(open(sys.argv[1]))["jobs"][sys.argv[2]]["env"]["BAZEL_UNIT"])
legs = re.fullmatch(r"[^/]+/[^\[]+(?:\[([0-9]+)\])?", unit).group(1)
print(json.dumps(list(range(1, int(legs or 1) + 1)), separators=(",", ":")))
PY
}
echo "case: when changes did not succeed, the fail-open jobs' sub-jobs run, on every leg"
# .github/ci-notes/ci.md#the-fail-open-jobs-and-what-they-buy-while-changes-is-broken: ci.yaml
# starts daemon-go and text-checks when changes did not succeed, and each of their sub-jobs and
# gated steps tests its unit in bazel_units, which such a changes did not write; so each carries
# the same term, and .github/actions/bazel-test then runs the unit whole (bazel/bazel-select.test.sh).
failed=$(jobs_of "$ci" daemon-go --event merge_group --verdicts false --changes-result failure)
check "daemon-go: all three of its sub-jobs run" \
  "$(is "$(sub_jobs "$failed" | tr '\n' ' ')" "daemon-go-legs=true daemon-go-race-legs=true daemon-go-race-rest=true ")"
for sub in daemon-go-legs daemon-go-race-legs; do
  check "  $sub's matrix lists every leg its BAZEL_UNIT names" \
    "$(is "$(value "$failed" "$sub.matrix.leg")" "$(unit_legs ci-job-daemon-go.yaml "$sub")")"
done
gated=$(steps_of "$ci" daemon-go --event merge_group --verdicts false --changes-result failure)
check "  every step its units gate runs" "$(is "$(grep -cv '=true$' <<<"$gated" || true)" 0)"
check "  and there are some to run" "$(is "$(($(running "$gated" | grep -c . || true) > 0))" 1)"
check "text-checks: its sub-job runs" \
  "$(is "$(jobs_of "$ci" text-checks --event merge_group --verdicts false --changes-result failure)" text-checks=true)"
check "with changes succeeded and no unit of theirs in bazel_units, no sub-job of either runs" \
  "$(is "$( { sub_jobs "$(jobs_of "$ci" daemon-go --event merge_group --verdicts false)"; jobs_of "$ci" text-checks --event merge_group --verdicts false; } | grep -c '=true$' || true)" 0)"
broken=$(copy_with "$work/no-fail-open" ci-job-text-checks.yaml \
  "    if: fromJSON(inputs.ci-ok-changes || '{}').result != 'success' || fromJSON(" "    if: fromJSON(")
check "a sub-job whose term is gone skips when changes failed" \
  "$(is "$(jobs_of "$broken" text-checks --event merge_group --verdicts false --changes-result failure)" text-checks=false)"
broken=$(copy_with "$work/no-fail-open-legs" ci-job-daemon-go.yaml \
  "fromJSON(inputs.ci-ok-changes || '{}').result != 'success' && fromJSON('[1, 2, 3]') || fromJSON(fromJSON(inputs.ci-ok-changes || '{}').outputs.bazel_units || '{}')['daemon-go']['legs']" \
  "fromJSON(fromJSON(inputs.ci-ok-changes || '{}').outputs.bazel_units || '{}')['daemon-go']['legs']")
check "a legs matrix whose term is gone lists no leg when changes failed" \
  "$(is "$(value "$(jobs_of "$broken" daemon-go --event merge_group --verdicts false --changes-result failure)" daemon-go-legs.matrix.leg)" null)"

# The worker-image job across events and the tool's answers, through the job's own if: and ci-ok's
# verdict.
# outputs_json <workflow> <raw outputs text>: the complete strings that
# toJSON(needs.changes.outputs) carries, framed by that workflow's declared output names.
outputs_json() {
  PYTHONDONTWRITEBYTECODE=1 PYTHONPATH="$script_dir" python3 -c '
import json, sys
from ci_router_outputs_test_lib import declared_outputs, read_outputs
print(json.dumps(read_outputs(sys.argv[2], declared_outputs(sys.argv[1]))))
' "$1" "$2"
}

echo "case: the changes-output reader retains complete raw records and their declared order"
reader_units=$'{\n  "worker-image": {\n    "worker-image": [1]\n  }\n}'
reader_raw=$(raw_outputs --event merge_group --ref refs/heads/gh-read-reader-fixture \
  --base 3333333333333333333333333333333333333333 \
  --verdicts false --verdict "bazel_units=$reader_units")
reader_rows=$(PYTHONDONTWRITEBYTECODE=1 PYTHONPATH="$script_dir" \
  python3 "$script_dir/ci_router_outputs_test_lib.py" reader "$ci" "$reader_raw")
while IFS=$'\t' read -r description result; do
  check "$description" "$result"
done <<<"$reader_rows"
# verdict_needs <outputs JSON> <image result> [job]: the NEEDS the ci-ok job hands ci-ok.sh with
# toJSON(needs), over the jobs its needs: names (ci_ok_needs, read below): changes succeeded with
# those outputs, the named job (worker-image by default) ended with the result given, and every
# other job succeeded, so the verdict turns on that image job alone.
verdict_needs() {
  jq -cn --argjson needs "$ci_ok_needs" --argjson outputs "$1" --arg image "$2" --arg job "${3:-worker-image}" '
    {changes: {result: "success", outputs: $outputs}}
    + ([$needs[] | select(. != "changes")
        | {key: ., value: {result: (if . == $job then $image else "success" end), outputs: {}}}]
       | from_entries)'
}
# The classes ci-ok-classes.sh reads off ci.yaml, as its --outputs lines, each handed to ci-ok.sh
# under the name ci.yaml's verdict step gives the step output that carries it, one NAME=value
# element each: a class that step hands on under no name reaches no verdict here either.
ci_classes=$("$script_dir/ci-ok-classes.sh" "$ci" --outputs)
mapfile -t verdict_env < <(python3 -c '
import re, sys, yaml
classes = dict(line.split("=", 1) for line in sys.argv[2].splitlines() if "=" in line)
steps = yaml.safe_load(open(sys.argv[1]))["jobs"]["ci-ok"]["steps"]
verdict = [step for step in steps if str(step.get("run", "")).strip() == ".github/scripts/ci-ok.sh"]
if len(verdict) != 1:
    sys.exit(f"the ci-ok job holds {len(verdict)} steps that run .github/scripts/ci-ok.sh, not one")
for name, value in (verdict[0].get("env") or {}).items():
    read = re.fullmatch(r"\$\{\{\s*steps\.classes\.outputs\.([A-Za-z0-9_]+)\s*\}\}", str(value).strip())
    if read:
        value = classes.get(read.group(1), "")
        print(f"{name}={value}")
' "$ci" "$ci_classes")
# ci-ok's needs:, read off ci.yaml once, as a JSON array.
ci_ok_needs=$(python3 -c '
import json, sys, yaml
print(json.dumps(yaml.safe_load(open(sys.argv[1]))["jobs"]["ci-ok"]["needs"]))
' "$ci")
# verdict_event <event> <outputs JSON>: the EVENT ci.yaml's verdict step hands ci-ok.sh on a run of
# that event whose changes job wrote those outputs, its expression read off ci.yaml and
# evaluated as the runner evaluates it (ci_router_outputs.py --verdict-event): pull_request where
# the run selects as a pull request, the event's own name otherwise.
verdict_event() {
  "$script_dir/ci_router_outputs.py" "$ci" --event "$1" --changes-outputs "$2" --verdict-event
}
# The stand-in GitHub of the verdict runs: the head carries no check run, so a failure is read as
# a failure and never as a runner shutdown (runner-shutdown.sh), and any other call is refused.
mkdir "$work/verdict-bin"
cat > "$work/verdict-bin/gh" <<'GH'
#!/usr/bin/env bash
case "$*" in
  *"/commits/abc123/check-runs"*) ;;
  *) echo "unexpected gh $*" >&2; exit 2 ;;
esac
GH
chmod +x "$work/verdict-bin/gh"
# image_verdict <EVENT> <outputs JSON> <image result> [job]: ci-ok.sh run as ci.yaml's verdict
# step runs it with that EVENT (verdict_event's for the run), over verdict_needs; sets verdict_out
# and verdict_status. The job defaults to worker-image.
image_verdict() {
  local needs_json
  needs_json=$(verdict_needs "$2" "$3" "${4:-worker-image}")
  : > "$work/verdict-summary"
  set +e
  verdict_out=$(env "${verdict_env[@]}" PATH="$work/verdict-bin:$PATH" NEEDS="$needs_json" \
    EVENT="$1" GH_TOKEN=t GITHUB_REPOSITORY=o/r GITHUB_RUN_ID=41 GH_RETRY_SECONDS=0 \
    HEAD_SHA=abc123 GITHUB_STEP_SUMMARY="$work/verdict-summary" "$script_dir/ci-ok.sh" 2>&1)
  verdict_status=$?
  set -e
}

echo "case: on a merge group, worker-image's build and report step run, and its Bazel steps where the answer lists its unit"
check "on a merge group, worker-image's build runs and its attest does not" \
  "$(is "$(jobs_of "$ci" worker-image --event merge_group | tr '\n' ' ')" "build=true attest=false ")"
check "  its report step runs" \
  "$(is "$(running "$(steps_of "$ci" worker-image --event merge_group)" | grep -c '^Report ci-ok when this job decides a merge-group run$' || true)" 1)"
image_unit='bazel_units={"worker-image": {"worker-image": [1]}}'
check "  and its Bazel steps run where the answer lists its unit, and on no other" \
  "$(is "$(running "$(steps_of "$ci" worker-image --event merge_group --verdict "$image_unit")" | grep -c -e '^Set up Bazel$' -e '^Build the image target with Bazel$' || true)/$(running "$(steps_of "$ci" worker-image --event merge_group)" | grep -c -e '^Set up Bazel$' -e '^Build the image target with Bazel$' || true)" 2/0)"

echo "case: worker-image needs changes alone, and no job but ci-ok needs it"
# The image job stands beside the suites: it waits for nothing but changes, and no work job waits
# for it, so the build adds nothing to the time before the verdict but its own.
needs_facts=$(python3 -c '
import sys, yaml
jobs = yaml.safe_load(open(sys.argv[1]))["jobs"]
def needs(job):
    value = (jobs[job] or {}).get("needs") or []
    return [value] if isinstance(value, str) else [str(need) for need in value]
print(" ".join(needs("worker-image")) + "|" + " ".join(sorted(job for job in jobs if "worker-image" in needs(job))))
' "$ci")
check "worker-image needs changes alone" "$(is "${needs_facts%%|*}" changes)"
check "no job but ci-ok needs worker-image" "$(is "${needs_facts#*|}" ci-ok)"

echo "case: the worker-image job runs on a reached merge group and the daily schedule, and ci-ok holds it to success"
# <event>|<ref, or - for the event's own>|<an input, or ->|<the tool's answer for worker_image, or -
# where every job is selected>|<worker_image's output>|<whether the job's if: runs it>|<the results
# of worker-image ci-ok must fail, beside the one the if: gives>
image_rows=(
  "merge_group|-|-|true|true|true|skipped failure"
  "merge_group|-|-|false|false|false|"
  "pull_request|-|-|true|true|false|"
  "pull_request|-|-|false|false|false|"
  "schedule|-|-|-|true|true|skipped failure"
  "workflow_dispatch|refs/heads/main|-|-|true|false|"
  "workflow_dispatch|refs/heads/feature|-|true|true|false|"
)
for row in "${image_rows[@]}"; do
  IFS='|' read -r event ref input row_answer want_output want_runs fails <<<"$row"
  args=(--event "$event" --verdicts false)
  label=$event
  if [ "$ref" != - ]; then
    args+=(--ref "$ref")
    label+=" of $ref"
  fi
  if [ "$input" != - ]; then
    args+=(--input "$input")
    label+=" naming $input"
  fi
  if [ "$row_answer" != - ]; then
    args+=(--verdict "worker_image=$row_answer")
    label+=" (the tool's answer $row_answer)"
  else
    label+=", every job selected"
  fi
  got=$("$script_dir/ci_router_outputs.py" "$ci" "${args[@]}")
  got_json=$(outputs_json "$ci" "$got")
  check "$label: worker_image's output is $want_output" "$(is "$(value "$got" worker_image)" "$want_output")"
  image_runs=$(value "$("$script_dir/ci_router_outputs.py" "$ci" "${args[@]}" --ci-jobs)" worker-image)
  check "$label: the job's if: $([ "$want_runs" = true ] && echo runs it || echo skips it)" \
    "$(is "$image_runs" "$want_runs")"
  row_event=$(verdict_event "$event" "$got_json")
  image_result=skipped
  [ "$image_runs" != true ] || image_result=success
  image_verdict "$row_event" "$got_json" "$image_result"
  check "$label: ci-ok passes with worker-image $image_result" "$(is "$verdict_status" 0)"
  check "$label:   with no ::error:: line" "$(is "$(contains "$verdict_out" '^::error::')" false)"
  check "$label:   and no job named as not run at this head" "$(is "$(contains "$verdict_out" 'not run at this head')" false)"
  read -r -a fail_results <<<"$fails"
  for image_result in "${fail_results[@]}"; do
    image_verdict "$row_event" "$got_json" "$image_result"
    check "$label: ci-ok fails with worker-image $image_result" "$(is "$verdict_status" 1)"
    check "$label:   its ::error:: naming worker-image $image_result, which changes selected" \
      "$(contains "$verdict_out" "^::error::worker-image ended $image_result, but changes selected it")"
    check "$label:   and no ::error:: line naming another job beside worker-image $image_result" \
      "$(is "$(grep '^::error::' <<<"$verdict_out" | grep -vc '^::error::worker-image ' || true)" 0)"
  done
done

echo "case: the worker-image job does not run on a merge group's second attempt"
# A re-run attempt hands the job changes' outputs again, so the job's run_attempt term alone holds
# it back there; the first attempt above runs it.
check "a second attempt of a merge group whose change reaches the image's target skips it" \
  "$(is "$(value "$("$script_dir/ci_router_outputs.py" "$ci" --event merge_group --verdicts false \
    --verdict worker_image=true --run-attempt 2 --ci-jobs)" worker-image)" false)"

echo "case: native CI image jobs run whole on admitted events and ci-ok requires their success"
native_image_jobs=(browser-image pgvector-textsearch-image)
for failed in false true; do
  args=(--event merge_group --verdicts false --verdict "selector_failed=$failed")
  got=$(outputs "${args[@]}")
  native_jobs=$(outputs "${args[@]}" --ci-jobs)
  check "selector_failed=$failed: no graph unit is selected" "$(is "$(value "$got" bazel_units)" "{}")"
  check "  both native image policy outputs are true" \
    "$(is "$(value "$got" browser_image)/$(value "$got" pgvector_textsearch_image)" "true/true")"
  for job in "${native_image_jobs[@]}"; do
    check "  $job still runs" "$(is "$(value "$native_jobs" "$job")" true)"
  done
done
got_json=$(outputs_json "$ci" "$(raw_outputs --event merge_group --verdicts false)")
for job in "${native_image_jobs[@]}"; do
  image_verdict merge_group "$got_json" success "$job"
  check "$job: ci-ok passes with no graph unit and a successful native job" "$(is "$verdict_status" 0)"
  for result in skipped failure cancelled; do
    image_verdict merge_group "$got_json" "$result" "$job"
    check "$job: ci-ok fails with the native job $result" "$(is "$verdict_status" 1)"
  done
done

echo "case: complete native fallbacks are admitted independently of graph reach"
for output in "${native_outputs[@]}"; do
  job=$(jq -r --arg output "$output" 'to_entries[] | select(.value == $output) | .key' <<<"$selected_by")
  for reach in false true; do
    got=$(outputs --event merge_group --verdicts "$reach")
    check "$job runs on a merge group with graph answer $reach" \
      "$(is "$(value "$(outputs --event merge_group --verdicts "$reach" --ci-jobs)" "$job")" true)"
    check "$output preserves native admission" "$(is "$(value "$got" "$output")" true)"
  done
  got_json=$(outputs_json "$ci" "$(raw_outputs --event merge_group --verdicts false)")
  image_verdict merge_group "$got_json" success "$job"
  check "$job: success satisfies ci-ok without any graph unit" "$(is "$verdict_status" 0)"
  for result in skipped failure cancelled absent; do
    image_verdict merge_group "$got_json" "$result" "$job"
    check "$job: $result cannot satisfy ci-ok" "$(is "$verdict_status" 1)"
  done
  got=$(outputs --event pull_request --verdicts false)
  check "$job retains native PR admission" "$(is "$(value "$got" "$output")" true)"
  image_verdict pull_request "$(outputs_json "$ci" "$(raw_outputs --event pull_request --verdicts false)")" skipped "$job"
  check "$job's selected skip fails ci-ok" "$(is "$verdict_status" 1)"
done

echo "case: native ask-card keeps the PR lane's event policy without its graph gate"
check "an unrelated PR starts the caller" \
  "$(is "$(value "$(outputs --event pull_request --verdicts false --ci-jobs)" dispatch-browser-pr)" true)"
check "a merge group does not start the PR-only caller" \
  "$(is "$(value "$(outputs --event merge_group --verdicts false --ci-jobs)" dispatch-browser-pr)" false)"
check "the native ask-card job runs on that PR" \
  "$(is "$(value "$(jobs_of "$ci" dispatch-browser-pr --event pull_request --verdicts false)" ask-card)" true)"
got_json=$(outputs_json "$ci" "$(raw_outputs --event pull_request --verdicts false)")
for result in skipped failure cancelled absent; do
  image_verdict pull_request "$got_json" "$result" dispatch-browser-pr
  check "the required native caller cannot be $result" "$(is "$verdict_status" 1)"
done
image_verdict merge_group "$(outputs_json "$ci" "$(raw_outputs --event merge_group --verdicts false)")" skipped dispatch-browser-pr
check "ci-ok accepts its non-PR event skip" "$(is "$verdict_status" 0)"

summary "ci.yaml preserves dispatch selection, diff bases, cancellation, step gates and merge-group fail-open work; ci-ok requires selected image and native callers to succeed, including the daily worker-image job"
