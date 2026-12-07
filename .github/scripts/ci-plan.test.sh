#!/usr/bin/env bash
# Tests for ci-plan.sh, the plan step of ci.yaml's changes job: which mode, job and plan of the
# request step reach the planner, and that a workflow_dispatch never reaches it with no mode. The
# audit dispatch (ci.yaml's input audit, the scheduled audit's manual form) is read the way the
# changes job reads it: the real request step, ci-request.sh, decides its mode from its ref and its
# job, and the real plan step hands that mode to the planner, with --config=audit.
#
# Each case runs the scripts in a fixture root of its own: a configuration file with one source
# job, test, and a stand-in `bazel` first on PATH that records each argument of its call, one a
# line, and exits 0. ci-request.sh reads GitHub through the stand-in gh of testdata/ci-request,
# whose lists answer [] by default: no open pull request has the branch or the commit as its head.
#
# Run from anywhere: .github/scripts/ci-plan.test.sh
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
head=0123456789abcdef0123456789abcdef01234567

# The step under test: the real script, or a control's copy (control below).
plan_script=$script_dir/ci-plan.sh

# fixture: a fresh root, echoed: the configuration file, the stand-in bazel and gh, and the
# runner's files.
fixture() {
  local root
  root=$(mktemp -d "$work/root.XXXXXX")
  mkdir -p "$root/.github/ci" "$root/bin" "$root/temp"
  printf '{"configurations": [{"name": "x86-64", "pattern_sets": [{"from": "test/test", "patterns": ["//..."]}]}]}\n' \
    > "$root/.github/ci/configurations.json"
  cat > "$root/bin/bazel" <<'SH'
#!/usr/bin/env bash
printf '%s\n' "$@" > "$BAZEL_LOG"
SH
  chmod +x "$root/bin/bazel"
  ln -s "$script_dir/testdata/ci-request/gh" "$root/bin/gh"
  : > "$root/output"
  echo "$root"
}

# request <root> <ref> [NAME=value]...: the request step, ci-request.sh, as the changes job runs it
# on a workflow_dispatch of <ref> at $head with no input but those given; sets mode, job and refusal
# from the outputs it wrote.
request() {
  local root=$1 ref=$2
  shift 2
  (cd "$root" && env PATH="$root/bin:$PATH" GITHUB_EVENT_NAME=workflow_dispatch GITHUB_REF="$ref" \
    GITHUB_SHA="$head" GITHUB_REPOSITORY=cybermonklabs/legion GITHUB_REPOSITORY_OWNER=cybermonklabs \
    GITHUB_OUTPUT="$root/output" RUNNER_TEMP="$root/temp" JOB='' PULL_REQUEST='' HEAD_SHA='' ISSUE='' \
    CHECK='' TWO_BUILDS_PREVIOUS='' REPLACES_RUN='' ATTEMPT='' RECONCILE=false FORMAL_MODELS_DEEP=false \
    MIGRATION_BASE='' GH_TOKEN=stand-in STEP_TIMEOUT_MINUTES=5 GH_RETRY_SECONDS=0 "$@" \
    "$script_dir/ci-request.sh") > "$root/request.log" 2>&1
  mode=$(output "$root/output" dispatch_mode)
  job=$(output "$root/output" requested_job)
  refusal=$(output "$root/output" refusal)
}

# output <file> <name>: the value of one record of a GITHUB_OUTPUT file, `name=value` or the
# delimiter form, as the runner reads it; empty when the file holds none.
output() {
  awk -v name="$2" '
    delimiter != "" { if ($0 == delimiter) delimiter = ""; else if (mine) { value = value sep $0; sep = "\n" }; next }
    match($0, /^[A-Za-z_][A-Za-z0-9_-]*<</) {
      mine = substr($0, 1, RLENGTH - 2) == name; delimiter = substr($0, RLENGTH + 1)
      if (mine) { value = ""; sep = "" }
      next
    }
    index($0, name "=") == 1 { value = substr($0, length(name) + 2) }
    END { print value }' "$1"
}

# plan <root> <event> [NAME=value]...: the plan step, as the changes job runs it after the base
# step, with the given env; sets status and args (the stand-in bazel's arguments, one a line, empty
# when bazel never ran).
plan() {
  local root=$1 event=$2
  shift 2
  rm -f "$root/bazel.log"
  status=0
  (cd "$root" && env PATH="$root/bin:$PATH" BAZEL_LOG="$root/bazel.log" GITHUB_EVENT_NAME="$event" \
    GITHUB_EVENT_PATH="$root/event.json" GITHUB_OUTPUT="$root/output" GITHUB_STEP_SUMMARY="$root/summary" \
    RUNNER_TEMP="$root/temp" CI_BASE_SHA="$head" REGISTRY_MODE=head TWO_BUILDS_PREVIOUS='' AUDIT='' \
    DISPATCH_MODE='' REQUESTED_JOB='' REPLACES_PLAN='' "$@" "$plan_script") > "$root/plan.log" 2>&1 || status=$?
  args=$(cat "$root/bazel.log" 2>/dev/null || true)
}

# passes <flag> <value>: true when the planner's arguments hold <flag> followed by <value>.
passes() { grep -A1 -x -F -- "$1" <<<"$args" | sed -n 2p | grep -qx -F -- "$2" && echo true || echo false; }
# names <flag>: true when the planner's arguments hold <flag>.
names() { grep -qx -F -- "$1" <<<"$args" && echo true || echo false; }

# audit_main: the audit dispatch of exactly refs/heads/main, request step and plan step; sets
# audit_main_held, which the control below reads.
audit_main() {
  local root
  root=$(fixture)
  request "$root" refs/heads/main
  plan "$root" workflow_dispatch AUDIT=true DISPATCH_MODE="$mode" REQUESTED_JOB="$job"
  audit_main_held=$([ "$mode" = all ] && [ "$status" -eq 0 ] && [ "$(names --config=audit)" = true ] &&
    [ "$(passes --dispatch-mode all)" = true ] && [ "$(names --requested-job)" = false ] && echo true || echo false)
}

echo "case: an audit dispatch of exactly refs/heads/main is mode all, planned under --config=audit"
# Negative control: a copy of the plan step that passes no mode to the planner.
audit_main
check "the request step writes mode all" "$(is "$mode" all)"
check "the plan step hands the planner mode all and --config=audit, and no job" "$audit_main_held"
held=$audit_main_held
control() { # control <name> <python re.sub pattern> <replacement>: plan_script becomes a copy so changed
  mkdir -p "$work/$1"
  python3 - "$script_dir/ci-plan.sh" "$work/$1/ci-plan.sh" "$2" "$3" <<'PY'
import re
import sys

text = open(sys.argv[1], encoding="utf-8").read()
changed, n = re.subn(sys.argv[3], sys.argv[4], text)
if n == 0:
    sys.exit(f"control: ci-plan.sh holds nothing that matches {sys.argv[3]!r}")
open(sys.argv[2], "w", encoding="utf-8").write(changed)
PY
  chmod +x "$work/$1/ci-plan.sh"
  plan_script=$work/$1/ci-plan.sh
}
control no-mode ' *\$\{DISPATCH_MODE:\+--dispatch-mode "\$DISPATCH_MODE"\}' ''
audit_main
plan_script=$script_dir/ci-plan.sh
check "negative control: a plan step that passes no mode fails the case" \
  "$([ "$held" = true ] && [ "$audit_main_held" = false ] && echo true || echo false)"

echo "case: an audit dispatch of another ref that names no job is refused, and its plan step refuses no mode"
# The changes job runs no plan step after a refusal; a plan step that ran anyway with no mode is
# refused before Bazel runs. Negative control: a copy of the plan step with no such refusal, which
# runs the planner.
root=$(fixture)
request "$root" refs/heads/feature/audit
check "the request step writes mode refused" "$(is "$mode" refused)"
check "  naming the job it lacks" "$(contains "$refusal" 'no job is named')"
plan "$root" workflow_dispatch AUDIT=true DISPATCH_MODE='' REQUESTED_JOB=''
refused=$([ "$status" -eq 1 ] && [ -z "$args" ] && [ "$(contains "$(<"$root/plan.log")" 'reached the plan with no mode')" = true ] &&
  echo true || echo false)
check "a dispatch with no mode fails the plan step before Bazel runs, naming the request step" "$refused"
control no-refusal '\nif \[ "\$GITHUB_EVENT_NAME" = workflow_dispatch \][\s\S]*?\nfi\n' '\n'
plan "$root" workflow_dispatch AUDIT=true DISPATCH_MODE='' REQUESTED_JOB=''
plan_script=$script_dir/ci-plan.sh
check "negative control: a plan step that does not refuse it runs the planner" \
  "$([ "$refused" = true ] && [ -n "$args" ] && echo true || echo false)"

echo "case: an audit dispatch of another ref that names job test is a request of test, planned under --config=audit"
root=$(fixture)
request "$root" refs/heads/feature/audit JOB=test
check "the request step writes mode request and job test" \
  "$([ "$mode" = request ] && [ "$job" = test ] && echo true || echo false)"
plan "$root" workflow_dispatch AUDIT=true DISPATCH_MODE="$mode" REQUESTED_JOB="$job"
check "the plan step hands the planner mode request, job test and --config=audit" \
  "$([ "$status" -eq 0 ] && [ "$(passes --dispatch-mode request)" = true ] && [ "$(passes --requested-job test)" = true ] &&
    [ "$(names --config=audit)" = true ] && echo true || echo false)"

echo "case: each other mode of a dispatch reaches the planner with what goes with it"
root=$(fixture)
plan "$root" workflow_dispatch DISPATCH_MODE=release TWO_BUILDS_PREVIOUS=legion-envoy-v30.12.0
check "the release comparison: mode release and the previous build, and no job" \
  "$([ "$(passes --dispatch-mode release)" = true ] && [ "$(passes --two-builds-previous legion-envoy-v30.12.0)" = true ] &&
    [ "$(names --requested-job)" = false ] && echo true || echo false)"
plan "$root" workflow_dispatch DISPATCH_MODE=replacement REQUESTED_JOB=shard:x86-64-1 REPLACES_PLAN="$root/temp/replaced/shard-plan.json"
check "a replacement: mode replacement, its unit and the replaced run's plan" \
  "$([ "$(passes --dispatch-mode replacement)" = true ] && [ "$(passes --requested-job shard:x86-64-1)" = true ] &&
    [ "$(passes --replaces-plan "$root/temp/replaced/shard-plan.json")" = true ] && echo true || echo false)"
plan "$root" workflow_dispatch DISPATCH_MODE=deep REQUESTED_JOB=formal-models
check "a deep run: mode deep and its job" \
  "$([ "$(passes --dispatch-mode deep)" = true ] && [ "$(passes --requested-job formal-models)" = true ] && echo true || echo false)"
check "and plain runs name no audit" "$(is "$(names --config=audit)" false)"

echo "case: a run of another event names no mode, and the scheduled run is an audit run"
root=$(fixture)
plan "$root" pull_request
check "a pull request's run names no mode, no job and no replaced plan" \
  "$([ "$status" -eq 0 ] && [ "$(names --dispatch-mode)" = false ] && [ "$(names --requested-job)" = false ] &&
    [ "$(names --replaces-plan)" = false ] && echo true || echo false)"
check "  and hands the planner its event, base and output file" \
  "$([ "$(passes --event-name pull_request)" = true ] && [ "$(passes --base "$head")" = true ] &&
    [ "$(passes --github-output "$root/output")" = true ] && echo true || echo false)"
plan "$root" schedule AUDIT=true
check "the scheduled run: --config=audit and no mode" \
  "$([ "$(names --config=audit)" = true ] && [ "$(names --dispatch-mode)" = false ] && echo true || echo false)"

summary "ci-plan.sh hands the planner the request step's mode on every dispatch, an audit dispatch among them"
