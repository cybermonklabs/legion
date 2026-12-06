#!/usr/bin/env bash
# Tests for `ci-ok-report.sh`, the `post-check-run.sh` it posts with, and `ci-ok-hold.sh`, which
# holds the ci-ok job's failing verdict of a group behind the front: the failing ci-ok of a
# merge-group run goes up from the job whose own result decides it, the moment that job ends,
# naming that job in the title and every other job at the result the jobs route shows; every
# other run posts nothing, because ci.yaml's ci-ok job carries the verdict there; a `changes` that
# failed only on a runner shutdown posts nothing either, since the platform killed it and decided
# nothing of the group, while the reporting job's own failure posts and none of its own
# annotations or log is read; a group behind the front of the queue, whose base is not the tip
# of the queue's branch, posts nothing and leaves its failing verdict to the ci-ok job, since the
# queue cannot take it out before the groups in front of it end; a jobs list GitHub refuses still
# posts the verdict, where a refused post fails the step; and the ci-ok job's hold lets a failing
# verdict go up the moment the group is the front and not before, waits through the tips of the
# groups in front of it, lets it go up once the queue no longer holds the group, never lets a
# group built on a broken entry conclude while the queue holds it behind the front, and lets the
# verdict go up at once on every refusal. A job cancelled from outside its run, a lost `changes`
# and a consumer that ended on its wait's marker for a producer cancelled from outside post nothing
# (the `report:` cases), while a failure of the change beside any
# of them posts as it posts with none of them; and a no-replacement verdict goes up through the
# hold as any failing verdict does.
#
# Each case writes the run's jobs as the jobs route lists them and the `changes` and `job.status`
# the reporting job saw, and runs the real scripts with a stand-in `gh` first on PATH: it answers
# the jobs read and the read of the queue branch's tip (one tip, or a sequence of them, one per
# read), records each check run posted, and logs every call it gets, so a case can count the
# GitHub calls a run makes. A stand-in `git` answers the hold's ref reads the same way. The jobs
# are ci-ok.test.sh's five and two of ci.yaml's always-run ones, changes and lint, in a ci.yaml of
# the case's own (CI_OK_WORKFLOW), whose `if:`s ci-ok-classes.sh reads each job's class off; one
# case reads the real ci.yaml, and one reads the hold step out of it. The `report:` cases take
# captured jobs from tests/ci/ci-ok-replace (its README.md gives each capture command), as the
# jobs route shows them while the reporting job's report step runs, with each change of a
# capture stated beside it; they read the real ci.yaml and the files it calls, where
# ci-ok-replace.sh reads each job's limit and definition, and a stand-in `date` gives the clock.
# Every case runs with a RUNNER_TEMP, a RUNNER_NAME and an UPSTREAM of its own, never the
# runner's, since harnesses run beside each other in one job.
#
# Run from anywhere: .github/scripts/ci-ok-report.test.sh
# CI runs it in ci.yaml's test job.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

mkdir "$work/bin"
cat > "$work/bin/gh" <<GH
#!/usr/bin/env bash
set -euo pipefail
echo "\$*" >> "$work/calls"
case "\$*" in
  *"repos/o/r/git/ref/heads/main"*)
    # A tips file answers one line per read, its first, and keeps its last line for every read
    # after: the queue's branch moving under a step that reads it more than once.
    if [ -e "$work/tips" ]; then
      head -n 1 "$work/tips"
      if [ "\$(wc -l < "$work/tips")" -gt 1 ]; then
        tail -n +2 "$work/tips" > "$work/tips.next"
        mv "$work/tips.next" "$work/tips"
      fi
      exit 0
    fi
    if [ ! -e "$work/tip" ]; then echo "HTTP 502" >&2; exit 1; fi
    cat "$work/tip" ;;
  *"repos/o/r/git/ref/heads/release"*)
    cat "$work/tip-release" ;;
  *"/actions/runs/41/jobs?per_page="*)
    # The jobs read, answered a page at a time as GitHub answers it: the lines of the jobs file
    # are what gh's --jq prints for each job, so every page under --paginate is every line, and
    # the first page alone is the first per_page lines. A page that would hold more than 50 jobs
    # is refused, as GitHub refused a page of 100 of the 122 jobs of run 46179591750 on each try.
    if [ ! -e "$work/jobs" ]; then echo "HTTP 502" >&2; exit 1; fi
    all="\$*"
    per_page=\${all##*per_page=}
    per_page=\${per_page%% *}
    # A page size this stand-in cannot read as a number fails the read loudly, rather than reading as
    # no page at all: a size read wrongly ("api") let a read at 100 to a page pass before.
    case "\$per_page" in ''|*[!0-9]*) echo "stand-in gh: no page size it can read in: \$*" >&2; exit 2 ;; esac
    if [ "\$per_page" -gt 50 ] && [ "\$(wc -l < "$work/jobs")" -gt 50 ]; then
      echo "gh: Server Error (HTTP 502)" >&2
      exit 1
    fi
    case " \$* " in
      *" --paginate "*) cat "$work/jobs" ;;
      *) head -n "\$per_page" "$work/jobs" ;;
    esac ;;
  *"repos/o/r/actions/runs/41 --jq .created_at"*)
    if [ ! -e "$work/created" ]; then echo "HTTP 502" >&2; exit 1; fi
    cat "$work/created" ;;
  *"/check-runs/"*"/annotations"*)
    id=
    for arg in "\$@"; do
      case \$arg in
        *"/check-runs/"*"/annotations"*)
          id=\${arg#*/check-runs/}
          id=\${id%%/*} ;;
      esac
    done
    if [ -e "$work/annotations.\$id" ]; then
      jq -c '.' "$work/annotations.\$id"
    fi ;;
  *"/actions/jobs/"*"/logs"*)
    id=
    for arg in "\$@"; do
      case \$arg in *"/actions/jobs/"*"/logs") id=\${arg#*/actions/jobs/}; id=\${id%%/*} ;; esac
    done
    if [ -e "$work/log-refused.\$id" ]; then echo "gh: Server Error (HTTP 502)" >&2; exit 1; fi
    if [ -e "$work/log.\$id" ]; then cat "$work/log.\$id"; else echo "gh: Not Found (HTTP 404)" >&2; exit 1; fi ;;
  *"--method POST repos/o/r/check-runs"*)
    # post-check-run.sh sends the body as a file, so that a retried post can send it again.
    n=\$(find "$work" -maxdepth 1 -name 'posted.*.json' | wc -l)
    body=
    while [ \$# -gt 0 ]; do
      case \$1 in --input) body=\$2 ;; esac
      shift
    done
    cp "\$body" "$work/posted.\$n.json"
    if [ -e "$work/post-fails" ]; then echo "HTTP 403" >&2; exit 1; fi
    echo "https://github.com/o/r/runs/\$n" ;;
  *) echo "unexpected gh \$*" >&2; exit 2 ;;
esac
GH
chmod +x "$work/bin/gh"

# The clock the script under test reads: `date -u +%s` answers the second a case set with clock,
# and every other call of date, and every call with no clock set, is the real date's.
mkdir "$work/clock-bin"
cat > "$work/clock-bin/date" <<DATE
#!/usr/bin/env bash
if [ -e "$work/clock" ] && [ "\$*" = "-u +%s" ]; then cat "$work/clock"; exit 0; fi
exec $(command -v date) "\$@"
DATE
chmod +x "$work/clock-bin/date"

# The jobs' `if:`s say each job's class, as ci.yaml's do (ci-ok-classes.jq): typecheck,
# envoy-client and docs by an output of changes each, worker-image by its output on a merge
# group's first attempt, or the queue's replacement of one, only, dispatch-browser-pr by its output
# on a pull request only, changes and lint on every run, and ci-ok outside the accounting. lint and
# typecheck carry ci.yaml's dispatch terms, lint's with its own id, which reads requested_jobs.
cat > "$work/ci.yaml" <<'YAML'
env:
  CI_OK_EXEMPT: '["ci-ok"]'
jobs:
  changes:
    if: ${{ !github.event.pull_request.draft }}
  lint:
    if: ${{ !cancelled() && (github.event_name != 'merge_group' || github.run_attempt == '1') && (github.event_name != 'workflow_dispatch' || needs.changes.result == 'success' && (!needs.changes.outputs.requested_jobs || contains(needs.changes.outputs.requested_jobs, '"lint"'))) }}
  typecheck:
    if: ${{ !cancelled() && (github.event_name != 'workflow_dispatch' || needs.changes.result == 'success') && (needs.changes.result != 'success' || needs.changes.outputs.typecheck == 'true') }}
  envoy-client:
    if: needs.changes.outputs.envoy_client == 'true' && (github.event_name != 'merge_group' || github.run_attempt == '1')
  worker-image:
    if: (github.event_name == 'merge_group' || needs.changes.outputs.merge_group_base != '') && github.run_attempt == '1' && needs.changes.outputs.worker_image == 'true'
  docs:
    if: needs.changes.outputs.docs == 'true'
  dispatch-browser-pr:
    if: github.event_name == 'pull_request' && needs.changes.outputs.dispatch_browser_pr == 'true' && (github.event_name != 'merge_group' || github.run_attempt == '1')
  ci-ok:
    if: ${{ always() }}
YAML

# What `changes` gave the reporting job on a merge group: typecheck and envoy-client selected,
# and worker-image, docs and the pull-request-only dispatch-browser-pr not, their paths unmatched.
selects='{"result": "success", "outputs": {"typecheck": "true", "envoy_client": "true", "worker_image": "false", "docs": "false", "dispatch_browser_pr": "false"}}'
# The same with worker-image's paths matched: the merge group runs it.
image_selects='{"result": "success", "outputs": {"typecheck": "true", "envoy_client": "true", "worker_image": "true", "docs": "false", "dispatch_browser_pr": "false"}}'

# jobs <name>=<status>[/<conclusion>]...: the run's full job objects, one per line as `gh api
# --jq '.jobs[]'` prints them. The first case writes none, which is the route refusing the read.
# A job carries no annotation until a case writes one with annotations. The queue's branch is
# at base123, the base run_report hands the script, until a case calls behind or tip_refused.
# Each case starts with an empty RUNNER_TEMP of its own, no replacements file in it, and no clock.
jobs() {
  local pair n=0
  rm -rf "$work"/posted.*.json "$work/post-fails" "$work/jobs" "$work"/annotations.* \
    "$work"/log.* "$work"/log-refused.* "$work/calls" "$work/tips" "$work/clock" "$work/runner-temp"
  mkdir "$work/runner-temp"
  echo base123 > "$work/tip"
  for pair in "$@"; do
    jq -nc --argjson id "$n" --arg name "${pair%%=*}" --arg status "${pair#*=}" \
      '{id: $id, name: $name, status: ($status | split("/")[0]), conclusion: ($status | split("/")[1]), steps: []}' \
      >> "$work/jobs"
    n=$((n + 1))
  done
}

# behind: the queue's branch is at another commit than the group's base, so a group stands in
# front of this one. tip_refused: GitHub refuses the read of the branch's tip.
behind() { echo other456 > "$work/tip"; }
tip_refused() { rm -f "$work/tip"; }
tips() { printf '%s\n' "$@" > "$work/tips"; }

calls() {
  if [ ! -e "$work/calls" ]; then echo 0; return; fi
  grep -c -- "$1" "$work/calls" || true
}

# id_of <job>: that job's id in the run's jobs.
id_of() { jq -r --arg job "$1" 'select(.name == $job) | .id' "$work/jobs"; }

# annotations <job> <message>...: the failure annotations GitHub filed on that job's check run,
# which is where the runner's shutdown shows (runner-shutdown.sh).
annotations() {
  local id
  id=$(id_of "$1")
  shift
  printf '%s\n' "$@" | jq -R '{annotation_level: "failure", message: .}' > "$work/annotations.$id"
}

# Form 1's two lines, as the runner writes them in the log and GitHub files them as annotations.
shutdown_lines=('The runner has received a shutdown signal. This can happen when the runner service is stopped, or a manually started runner is canceled.'
  'Process completed with exit code 143.')

# shutdown_record <job>: the failed step and log that form 1 reads, in the runner's line shape
# (CL8). The reporting job itself remains in_progress while its report step runs.
shutdown_record() {
  local id
  id=$(id_of "$1")
  mutate "$id" '.steps = [
    {number: 1, name: "Set up job", conclusion: "success",
     started_at: "2026-12-04T10:00:00Z", completed_at: "2026-12-04T10:00:01Z"},
    {number: 2, name: "Run the tests", conclusion: "failure",
     started_at: "2026-12-04T10:00:01Z", completed_at: "2026-12-04T10:00:04Z"}]'
  cat > "$work/log.$id" <<LOG
2026-12-04T10:00:01.0100000Z ##[group]Run bun test
2026-12-04T10:00:01.0101000Z ##[endgroup]
2026-12-04T10:00:04.6000000Z ##[error]${shutdown_lines[0]}
2026-12-04T10:00:04.6007000Z ##[error]${shutdown_lines[1]}
LOG
}

fixtures=$script_dir/../../tests/ci/ci-ok-replace
real_ci=$script_dir/../workflows/ci.yaml

# serve <job id> [<fixture id>]: the stand-in gh answers that job's annotations and log with the
# captured ones of the fixture (the job's own by default); a log GitHub answered 404 for is not
# served, which the stand-in answers 404.
serve() {
  local id=$1 from=${2:-$1}
  jq -c '.[]' "$fixtures/annotations-$from.json" > "$work/annotations.$id"
  if [ -e "$fixtures/job-$from.log" ]; then cp "$fixtures/job-$from.log" "$work/log.$id"; fi
}

# fixture_job <fixture id> [<jq filter>]: adds the captured record of that job to the run's jobs,
# through the filter when given (a stated mutation of each case), and serves its annotations and
# log.
fixture_job() {
  jq -c "${2:-.}" "$fixtures/job-$1.json" >> "$work/jobs"
  serve "$(jq -r .id "$fixtures/job-$1.json")" "$1"
}

# mutate <job id> <jq filter>: a stated mutation of that job's record in the run's jobs. The
# filter may name the report step's name as $report.
report_step='Report ci-ok when this job decides a merge-group run'
mutate() {
  jq -c --argjson id "$1" --arg report "$report_step" "if .id == \$id then $2 else . end" "$work/jobs" > "$work/jobs.next"
  mv "$work/jobs.next" "$work/jobs"
}

# reporting <job id>: that job's record as the jobs route shows it while its report step runs,
# the order in which GitHub writes a record: the job in_progress with no conclusion and no end,
# the report step in_progress, and each step after it (the post steps) queued with no times, every
# step before it as captured. A job with no report step (F-s, a ci-ok job) gets one, put in
# progress before its post steps at the end of its last step, a stated mutation.
reporting() {
  mutate "$1" '
    def post: (.name | startswith("Post ")) or .name == "Complete job" or .name == "Stop containers";
    .status = "in_progress" | .conclusion = null | .completed_at = null
    | if any(.steps[]; .name == $report) then . else
        ([.steps[] | select(post | not)]) as $before
        | .steps = $before
          + [{name: $report, status: "in_progress", conclusion: null, number: ([$before[].number] | max + 1),
              started_at: ([$before[].completed_at] | max), completed_at: null}]
          + [.steps[] | select(post)]
      end
    | ([.steps[] | select(.name == $report) | .number] | first) as $at
    | .steps |= map(
        if .number == $at then .status = "in_progress" | .conclusion = null | .completed_at = null
        elif .number > $at then .status = "queued" | .conclusion = null | .started_at = null | .completed_at = null
        else . end)'
}

# clock <time>: the second `date -u +%s` gives ci-ok-report.sh in this case.
clock() { date -u -d "$1" +%s > "$work/clock"; }

# replacement <field>...: one line of `ci-ok-replace.sh verdict`'s stdout in the file the ci-ok
# job's wait writes for ci-ok.sh, under this case's RUNNER_TEMP.
replacement() {
  mkdir -p "$work/runner-temp/ci-ok-replace"
  (IFS=$'\t'; echo "$*") >> "$work/runner-temp/ci-ok-replace/replacements"
}

# run_report <changes> <event> <job status> [<workflow>]: sets out and status. The group's base is
# base123 on the queue's main, unless the case sets base_sha or base_ref. The reporting job is
# typecheck on no runner, unless the case sets job, runner (its RUNNER_NAME) or upstream (the
# action's input `upstream`).
run_report() {
  set +e
  out=$(PATH="$work/clock-bin:$work/bin:$PATH" GH_TOKEN=t GITHUB_REPOSITORY=o/r GITHUB_RUN_ID=41 \
    GITHUB_SERVER_URL=https://github.com GH_RETRY_SECONDS=0 JOB=${job-typecheck} CHANGES=$1 \
    EVENT=$2 JOB_STATUS=$3 HEAD_SHA=abc123 BASE_SHA=${base_sha-base123} \
    BASE_REF=${base_ref-refs/heads/main} CI_OK_WORKFLOW=${4:-$work/ci.yaml} \
    RUNNER_NAME=${runner-} RUNNER_TEMP="$work/runner-temp" UPSTREAM=${upstream-} \
    "$script_dir/ci-ok-report.sh" 2>&1)
  status=$?
  set -e
}

verdict() {
  local needs classes
  needs=$(jq -nc --argjson changes "$selects" --arg typecheck "$1" \
    '{changes: $changes, lint: {result: "success"}, typecheck: {result: $typecheck},
      "envoy-client": {result: "success"}, "worker-image": {result: "skipped"}, docs: {result: "skipped"},
      "dispatch-browser-pr": {result: "skipped"}}')
  classes=$("$script_dir/ci-ok-classes.sh" "$work/ci.yaml")
  set +e
  PATH="$work/bin:$PATH" GH_TOKEN=t GITHUB_REPOSITORY=o/r GITHUB_RUN_ID=41 GH_RETRY_SECONDS=0 \
    HEAD_SHA=abc123 EVENT=merge_group NEEDS=$needs RUNNER_TEMP="$work/runner-temp" \
    SELECTED_BY="$(jq -c .selected_by <<<"$classes")" \
    PULL_REQUEST_ONLY="$(jq -c .pull_request_only <<<"$classes")" \
    MERGE_GROUP_ONLY="$(jq -c .merge_group_only <<<"$classes")" \
    REQUEST_ONLY="$(jq -c '.request_only // {}' <<<"$classes")" \
    ALWAYS_RUN="$(jq -c .always_run <<<"$classes")" \
    "$script_dir/ci-ok.sh" > "$work/verdict.out" 2>&1
  verdict_status=$?
  set -e
}

posted() { find "$work" -maxdepth 1 -name 'posted.*.json' | wc -l | tr -d ' '; }
field() { jq -r "$1" "$work/posted.0.json"; }

echo "case: a merge_group run whose reporting job failed posts without waiting"
jobs typecheck=in_progress lint=in_progress envoy-client=queued
run_report "$selects" merge_group failure
check "exits 0" "$(is "$status" 0)"
check "posts one check run" "$(is "$(posted)" 1)"
check "named ci-ok" "$(is "$(field .name)" ci-ok)"
check "on the head" "$(is "$(field .head_sha)" abc123)"
check "completed" "$(is "$(field .status)" completed)"
check "failing" "$(is "$(field .conclusion)" failure)"
check "linking the run" "$(is "$(field .details_url)" https://github.com/o/r/actions/runs/41)"
check "marked as a ci-ok a job posted, which ci-ok-reconcile.sh reads" \
  "$(is "$(field .external_id)" ci-ok-post:41)"
check "records the reporting job at its own job.status, not the status the route shows it at" \
  "$(contains "$(field .output.summary)" '^typecheck: failure (selected')"
check "records a running job at its live status" \
  "$(contains "$(field .output.summary)" '^lint: in_progress$')"
check "records a queued job at its live status" \
  "$(contains "$(field .output.summary)" '^envoy-client: queued (selected')"
check "records a job the route does not list as unlisted" \
  "$(contains "$(field .output.summary)" '^docs: unlisted (not selected')"
check "says the failing job decided it" \
  "$(contains "$(field .output.summary)" 'Decided by typecheck, whose failure decides this merge-group run')"
check "says the verdict is not the ci-ok job's" \
  "$(contains "$(field .output.summary)" 'rather than from the ci-ok job at the end of the run')"
check "titles it with the job whose result decided the run" \
  "$(contains "$(field .output.title)" '^typecheck decided this merge-group run: ')"
check "reads the tip of the queue's branch once, which is the group's base: the front" \
  "$(is "$(calls 'repos/o/r/git/ref/heads/main')" 1)"

echo "case: a merge_group run whose merge-group-only job failed posts without waiting"
# worker-image's if: admits only a merge group's first attempt, as ci.yaml's worker-image job's
# does, so a merge group whose change its paths select is the one run that builds it, and its
# failure there decides the group as any selected job's does.
jobs worker-image=in_progress typecheck=completed/success lint=completed/success envoy-client=completed/success
job=worker-image run_report "$image_selects" merge_group failure
check "exits 0" "$(is "$status" 0)"
check "posts one check run" "$(is "$(posted)" 1)"
check "failing" "$(is "$(field .conclusion)" failure)"
check "titled with worker-image's failure, as a job changes selected" \
  "$(contains "$(field .output.title)" '^worker-image decided this merge-group run: worker-image ended failure, but changes selected it')"
check "records worker-image as selected, at its own job.status" \
  "$(contains "$(field .output.summary)" '^worker-image: failure (selected: needs.changes.outputs.worker_image is true')"

echo "case: the same failure in a group behind the front of the queue"
# The queue's branch is at another commit than this group's base, so a group stands in front of
# it. The queue takes a failed entry out only once every group in front of it has ended, and it
# counts a group whose ci-ok failed as no longer building, so an early post here would only make
# it build one more group on this one (on 2026-11-22, 41 groups in 28 minutes behind one broken
# entry). So nothing is posted, the group stays building until its run ends, and the run's
# own ci-ok job posts the failing verdict. Every input but the tip is the first case's, which
# posts: the tip alone makes the difference.
jobs typecheck=in_progress lint=in_progress envoy-client=queued
behind
run_report "$selects" merge_group failure
check "exits 0" "$(is "$status" 0)"
check "posts nothing" "$(is "$(posted)" 0)"
check "says the group stands behind the front, naming its base and the branch's tip" \
  "$(contains "$out" '^typecheck ended failure (changes ended success) on a merge-group run whose group stands behind the front of the queue: its base base123 is not other456, the tip of refs/heads/main')"
check "leaves the verdict to the ci-ok job, which holds it until the group is the front" \
  "$(contains "$out" 'the ci-ok job reaches this run.s verdict at the end of the run and holds a failing one until the group is the front$')"
check "makes one GitHub call, the read of the tip" "$(is "$(calls .)" 1)"
check "reads no job list" "$(is "$(calls 'actions/runs/41/jobs')" 0)"
check "reads no check runs for a runner shutdown" "$(is "$(calls 'check-runs')" 0)"
verdict failure
check "the ci-ok job's verdict at the end of the run still fails the group" \
  "$(is "$verdict_status" 1)"
check "on the failed job" \
  "$(contains "$(cat "$work/verdict.out")" '^::error::typecheck ended failure, but changes selected it')"
verdict success
check "and passes it when that job succeeded (control)" "$(is "$verdict_status" 0)"

echo "case: a cancellation in a group behind the front of the queue"
jobs typecheck=in_progress lint=in_progress envoy-client=queued
behind
run_report "$selects" merge_group cancelled
check "exits 0" "$(is "$status" 0)"
check "posts nothing" "$(is "$(posted)" 0)"
check "says the group stands behind the front" \
  "$(contains "$out" '^typecheck ended cancelled (changes ended success) on a merge-group run whose group stands behind the front')"

echo "case: a failed changes in a group behind the front of the queue"
jobs typecheck=in_progress lint=in_progress
behind
run_report '{"result": "failure", "outputs": {}}' merge_group success
check "exits 0" "$(is "$status" 0)"
check "posts nothing" "$(is "$(posted)" 0)"
check "says the group stands behind the front" \
  "$(contains "$out" '^typecheck ended success (changes ended failure) on a merge-group run whose group stands behind the front')"

echo "case: a changes its time limit cancelled, in a group behind the front of the queue"
jobs typecheck=in_progress lint=in_progress
behind
run_report '{"result": "cancelled", "outputs": {}}' merge_group success
check "exits 0" "$(is "$status" 0)"
check "posts nothing" "$(is "$(posted)" 0)"
check "says the group stands behind the front" \
  "$(contains "$out" '^typecheck ended success (changes ended cancelled) on a merge-group run whose group stands behind the front')"

echo "case: a failure whose group's place in the queue GitHub will not tell"
# The tip is read three times, then the group is treated as the front and the post goes up, as
# every other refusal here prefers the failing verdict: a front group with no early post would
# hold the queue until the end of its run.
jobs typecheck=in_progress lint=in_progress envoy-client=queued
tip_refused
run_report "$selects" merge_group failure
check "exits 0" "$(is "$status" 0)"
check "posts its failing ci-ok" "$(is "$(posted)" 1)"
check "failing" "$(is "$(field .conclusion)" failure)"
check "tried the tip three times" "$(is "$(calls 'repos/o/r/git/ref/heads/main')" 3)"
check "warns why it posted" \
  "$(contains "$out" '::warning::GitHub refused the tip of refs/heads/main three times')"

echo "case: a group of a queue on another branch reads that branch's tip, not main's"
# Main's tip is the group's base here, so a read of main would call the group the front. The
# queue's own branch is elsewhere, so a group stands in front of it and nothing goes up.
jobs typecheck=in_progress lint=in_progress envoy-client=queued
echo other789 > "$work/tip-release"
base_ref=refs/heads/release run_report "$selects" merge_group failure
check "posts nothing" "$(is "$(posted)" 0)"
check "reads the release branch's tip" "$(is "$(calls 'repos/o/r/git/ref/heads/release')" 1)"
check "and not main's" "$(is "$(calls 'repos/o/r/git/ref/heads/main')" 0)"
check "names that branch" "$(contains "$out" 'is not other789, the tip of refs/heads/release')"
jobs typecheck=in_progress lint=in_progress envoy-client=queued
echo base123 > "$work/tip-release"
base_ref=refs/heads/release run_report "$selects" merge_group failure
check "posts at once when that branch is at the group's base (control)" "$(is "$(posted)" 1)"

echo "case: a merge_group run without its group's base"
jobs typecheck=in_progress
base_sha='' run_report "$selects" merge_group failure
check "fails the step" "$(is "$status" 1)"
check "posts nothing" "$(is "$(posted)" 0)"
check "names the input" \
  "$(contains "$out" 'ci-ok-report.sh needs BASE_SHA in its environment on a merge_group run')"

echo "case: a merge_group run whose reporting job's own unfinished record shows a runner shutdown posts its failure"
# The reporting job carries form 1's two annotations and form 1's lines in its log, but its job
# is unfinished while this step runs, so neither is final and neither is read, here or by the
# verdict this step runs; no RUNNER_NAME names its record either. Its failure is a failure, and
# posts as the case above does. A job whose runner was lost does not reach its own report step:
# in the controlled capture of the probe's shutdown, run 47570396746, job 145831658362 (workflow
# at b15caba496d59cb096a0bb1d8e10b151ce4806a4), step 3 `End this runner…` (the probe) concluded
# cancelled, step 4 (default condition) and step 5 `Read this job after the probe under always`
# (`if: always()`) were skipped, the checkout's post step 10 was skipped, and step 11 `Complete
# job` succeeded. The verdict reads such a job once it has ended, as a lost runner (CL8).
jobs typecheck=in_progress lint=in_progress envoy-client=queued
annotations typecheck "${shutdown_lines[@]}"
shutdown_record typecheck
run_report "$selects" merge_group failure
check "exits 0" "$(is "$status" 0)"
check "posts one check run" "$(is "$(posted)" 1)"
check "failing" "$(is "$(field .conclusion)" failure)"
check "titled with typecheck, the job whose failure decided the run" \
  "$(contains "$(field .output.title)" '^typecheck decided this merge-group run: ')"
check "reads no annotation of its own unfinished job" "$(is "$(calls 'check-runs/0/')" 0)"
check "nor its log" "$(is "$(calls 'actions/jobs/0/logs')" 0)"

echo "case: a merge_group run whose changes failed only on a runner shutdown"
# `changes` is the job that reaches this step in practice: the steps after a kill are skipped,
# so the killed job's own report step rarely runs, while the job reporting after it was handed
# that result in `toJSON(needs.changes)`.
jobs typecheck=in_progress lint=in_progress changes=completed/failure
annotations changes "${shutdown_lines[@]}"
shutdown_record changes
run_report '{"result": "failure", "outputs": {}}' merge_group success
check "exits 0" "$(is "$status" 0)"
check "posts nothing" "$(is "$(posted)" 0)"
check "names changes as the job the platform killed" \
  "$(contains "$out" '^changes ended failure on this merge-group run')"

echo "case: a merge_group run whose reporting job its timeout-minutes cancelled"
# `cancelled` is what a job cut off by its `timeout-minutes` reports (measured on probe run
# 41869007039), and it decides the group as a failure does. The queue takes the pull request out
# on the verdict this job posts and merge-group-removed.yaml force-cancels the run, and a
# force-cancel leaves every `if: always()` step skipped, so no later job of the run reports and
# the ci-ok job never runs: this reporting job is the run's last chance to post ci-ok, and a group
# that gets none sits in the queue until GitHub's 180-minute check timeout removes it.
jobs typecheck=in_progress lint=in_progress envoy-client=queued
run_report "$selects" merge_group cancelled
check "exits 0" "$(is "$status" 0)"
check "posts one check run rather than waiting" "$(is "$(posted)" 1)"
check "failing" "$(is "$(field .conclusion)" failure)"
check "says the cancellation decided it" \
  "$(contains "$(field .output.summary)" 'whose cancellation decides this merge-group run')"

echo "case: a merge_group run whose changes failed"
jobs typecheck=in_progress lint=in_progress
run_report '{"result": "failure", "outputs": {}}' merge_group success
check "posts although this job succeeded" "$(is "$(posted)" 1)"
check "failing" "$(is "$(field .conclusion)" failure)"
check "titled with changes, the job whose result decided the run" \
  "$(contains "$(field .output.title)" '^changes decided this merge-group run: ')"
check "titled with changes' failure" "$(contains "$(field .output.title)" 'changes ended failure')"

echo "case: a merge_group run whose changes its own time limit cancelled"
# `changes` carries no report step and reports nothing of its own, and its time limit cuts it off
# as `cancelled`, which decides the group as a failure does.
jobs typecheck=in_progress lint=in_progress
run_report '{"result": "cancelled", "outputs": {}}' merge_group success
check "posts one check run rather than waiting" "$(is "$(posted)" 1)"
check "failing" "$(is "$(field .conclusion)" failure)"
check "says the cancelled changes decided it" \
  "$(contains "$(field .output.summary)" 'reporting after changes was cancelled, which decides this merge-group run')"

echo "case: a merge_group run this job decides nothing of"
jobs typecheck=in_progress lint=in_progress envoy-client=queued
run_report "$selects" merge_group success
check "exits 0" "$(is "$status" 0)"
check "posts nothing" "$(is "$(posted)" 0)"
check "leaves the verdict to the ci-ok job" \
  "$(contains "$out" 'typecheck ended success on a merge_group run, which this job decides nothing of; the ci-ok job posts this run.s verdict')"
check "reads no tip, since nothing is posted whatever the group's place" \
  "$(is "$(calls 'git/ref')" 0)"

echo "case: the same failure on a pull_request run"
# No queue holds a pull request, and its run is cancelled by the next push, so nothing is posted
# early there: the ci-ok job fails on this job's result at the end of the run.
jobs typecheck=in_progress lint=in_progress envoy-client=queued
run_report "$selects" pull_request failure
check "exits 0" "$(is "$status" 0)"
check "posts nothing" "$(is "$(posted)" 0)"
check "reads no job list either" "$(is "$(contains "$out" 'HTTP 502')" false)"
check "makes no GitHub call at all" "$(is "$(calls .)" 0)"

echo "case: the same failure on a dispatched run"
jobs typecheck=in_progress
run_report "$selects" workflow_dispatch failure
check "posts nothing" "$(is "$(posted)" 0)"

echo "case: a decided merge_group run whose reads GitHub refuses posts its verdict all the same"
# The jobs route is read three times before the script gives up. The lost-runner reading shares
# that same read, including its refusal. On a decided merge-group run nothing this job waits for can
# help: the queue takes the pull request out on this verdict and merge-group-removed.yaml
# force-cancels the run, and a force-cancel leaves every `if: always()` step skipped. A run that
# waited for a read it could not make would carry no ci-ok at all and hold the
# queue until GitHub's 180-minute check timeout dropped its pull request. So every other job is
# recorded `unread`, which ci-ok.sh fails on, and the verdict goes up: nothing worse can come of
# posting a failing verdict on a group that is about to be thrown away. A failure this script
# could not read is a failure for the same reason — a read that did not happen is no evidence
# that the platform killed anything.
jobs
run_report "$selects" merge_group failure
check "exits 0" "$(is "$status" 0)"
check "posts its failing ci-ok rather than waiting on a read it cannot make" "$(is "$(posted)" 1)"
check "failing" "$(is "$(field .conclusion)" failure)"
check "records every other job as unread" "$(contains "$(field .output.summary)" '^lint: unread$')"
check "and the reporting job at its own status" \
  "$(contains "$(field .output.summary)" '^typecheck: failure (selected')"
check "warns why it posted on an unread run" \
  "$(contains "$out" "::warning::GitHub refused this run's job list at every attempt gh-read.sh made")"

echo "case: a decided merge_group run of more jobs than a page reads every page, thirty to a page"
# A run of ci.yaml can have more than 100 jobs: run 46179591750, a pull-request run of every job,
# had 122, and GitHub answered its jobs route at 100 to a page with HTTP 502 on each try, which
# would leave every job here `unread`. The stand-in answers 30 jobs to a page and refuses a page
# of more than 50, and lint, of the always-run list, is on the first of the five pages and
# envoy-client, of the map, on the last.
jobs typecheck=in_progress lint=completed/success
jq -nc 'range(1; 120) | {name: "job \(.)", status: "completed", conclusion: "success"}' >> "$work/jobs"
jq -nc '{name: "envoy-client", status: "completed", conclusion: "failure"}' >> "$work/jobs"
run_report "$selects" merge_group failure
check "exits 0" "$(is "$status" 0)"
check "posts one check run" "$(is "$(posted)" 1)"
check "reads the jobs once, at thirty to a page" \
  "$(is "$(calls 'actions/runs/41/jobs'):$(calls 'actions/runs/41/jobs?per_page=30')" 1:1)"
check "records the job on the first page at its conclusion" \
  "$(contains "$(field .output.summary)" '^lint: success')"
check "and the job on the last page" \
  "$(contains "$(field .output.summary)" '^envoy-client: failure (selected')"
check "warns of no refused read" "$(is "$(contains "$out" "refused this run's job list")" false)"

echo "case: GitHub refuses the post"
jobs typecheck=in_progress lint=in_progress envoy-client=queued
touch "$work/post-fails"
run_report "$selects" merge_group failure
check "fails the step" "$(is "$status" 1)"
check "tried three times" "$(is "$(posted)" 3)"
check "says so" "$(contains "$out" 'GitHub refused the ci-ok check run on abc123 at every attempt gh-read.sh made')"

echo "case: CHANGES is not toJSON(needs.changes)"
jobs typecheck=in_progress
run_report '{}' merge_group failure
check "fails" "$(is "$status" 1)"
check "posts nothing" "$(is "$(posted)" 0)"

echo "case: the real ci.yaml's map, with nothing selected"
jobs typecheck=in_progress
run_report '{"result": "success", "outputs": {}}' merge_group failure "$script_dir/../workflows/ci.yaml"
check "reads it and posts" "$(is "$(posted)" 1)"
check "failing on the job that decided the run" "$(is "$(field .conclusion)" failure)"

echo "case: a workflow ci-ok-classes.sh cannot read fails the report, naming the file"
jobs typecheck=in_progress
printf 'jobs: [\n' > "$work/broken.yaml"
run_report "$selects" merge_group failure "$work/broken.yaml"
check "fails" "$(is "$status" 1)"
check "posts nothing" "$(is "$(posted)" 0)"
check "names the file" "$(contains "$out" "could not read ci-ok's classes off $work/broken.yaml")"

echo "case: ci-ok-classes.sh reads each job's class off its if:"
classes=$("$script_dir/ci-ok-classes.sh" "$work/ci.yaml")
check "maps each job one output of changes selects to that output" \
  "$(is "$(jq -c .selected_by <<<"$classes")" '{"typecheck":"typecheck","envoy-client":"envoy_client","worker-image":"worker_image","docs":"docs","dispatch-browser-pr":"dispatch_browser_pr"}')"
check "names the one whose if: admits only pull_request" "$(is "$(jq -c .pull_request_only <<<"$classes")" '["dispatch-browser-pr"]')"
check "names the one whose if: admits only merge_group, and not envoy-client, whose if: names merge_group with !=" \
  "$(is "$(jq -c .merge_group_only <<<"$classes")" '["worker-image"]')"
check "names the merge-group-only job in selected_by and merge_group_only and in no other list" \
  "$(is "$(jq -c '[to_entries[] | select(.value | if type == "object" then has("worker-image") else index("worker-image") != null end) | .key] | sort' <<<"$classes")" \
    '["merge_group_only","selected_by"]')"
check "names the ones no output gates, changes among them" "$(is "$(jq -c .always_run <<<"$classes")" '["changes","lint"]')"
check "leaves the exempt job out of every class" \
  "$(is "$(jq -c '[(.selected_by | keys[]), .always_run[], .pull_request_only[], .merge_group_only[], (.request_only // {} | keys[])] | index("ci-ok")' <<<"$classes")" null)"
check "and names no job it cannot class" "$(is "$(jq -c .unclassified <<<"$classes")" '{}')"
check "and none that starts only on a request naming it" "$(is "$(jq -c .request_only <<<"$classes")" '{}')"

echo "case: a test that an output is not 'true' counts, and the list of matched filters selects no job"
# The shape dispatch-references had until INFRA-7844: its own output selects it, and the browser
# suite's output, tested for not 'true', skips it on a run that selects that output, where ci-ok
# would fail that skip; so the job is in no class, and belongs in CI_OK_EXEMPT. A job whose if: tests one output for not
# 'true' alone is skipped on exactly the runs that output selects, so it is in no class either. The
# list gates steps, and no job is selected by it.
cat > "$work/classes.yaml" <<'YAML'
jobs:
  beside:
    if: needs.changes.outputs.preview == 'true' && needs.changes.outputs.full != 'TRUE'
  alone:
    if: needs.changes.outputs.preview != 'true'
  steps-only:
    if: contains(needs.changes.outputs.matched_filters, 'x')
  two:
    if: needs.changes.outputs.a == 'true' || needs.changes.outputs.b == 'true'
YAML
classes=$("$script_dir/ci-ok-classes.sh" "$work/classes.yaml")
check "no output selects a job whose if: tests a second one, or tests its one for not 'true'" \
  "$(is "$(jq -c .selected_by <<<"$classes")" '{}')"
check "the list selects nothing, so the job runs on every change" "$(is "$(jq -c .always_run <<<"$classes")" '["steps-only"]')"
check "a job two outputs gate, or one tested for not 'true', is in no class, its outputs named" \
  "$(is "$(jq -c .unclassified <<<"$classes")" '{"beside":["full","preview"],"alone":["preview"],"two":["a","b"]}')"

echo "case: the two outputs a request publishes, requested_jobs and refusal, select no job"
# requested_jobs is read by the dispatch term of a job's if:, with the job's own id where a request
# of the job starts it whatever its outputs say (ci.yaml's lint, priority-conflicts and two
# fallbacks), and refusal selects no job either: like the list of matched filters, neither counts.
# So a job that tests no other output runs on every change, a job its own output selects stays
# selected by it, and a test of either for not 'true' leaves a job in its class.
cat > "$work/request-classes.yaml" <<'YAML'
jobs:
  every-change:
    if: ${{ !cancelled() && (github.event_name != 'workflow_dispatch' || needs.changes.result == 'success' && (!needs.changes.outputs.requested_jobs || contains(needs.changes.outputs.requested_jobs, '"every-change"'))) }}
  own-output:
    if: ${{ !cancelled() && needs.changes.outputs.fallback == 'true' && (github.event_name != 'workflow_dispatch' || needs.changes.result == 'success' && (!needs.changes.outputs.requested_jobs || contains(needs.changes.outputs.requested_jobs, '"own-output"'))) }}
  not-refused:
    if: needs.changes.outputs.refusal != 'true' && needs.changes.outputs.requested_jobs != 'TRUE'
YAML
request_always='["every-change","not-refused"]'
request_selected='{"own-output":"fallback"}'
classes=$("$script_dir/ci-ok-classes.sh" "$work/request-classes.yaml")
check "a job that tests no other output runs on every change" "$(is "$(jq -c .always_run <<<"$classes")" "$request_always")"
check "a job its own output selects is selected by that output alone" "$(is "$(jq -c .selected_by <<<"$classes")" "$request_selected")"
check "and no job is in no class" "$(is "$(jq -c .unclassified <<<"$classes")" '{}')"

# classes_copy <name> <text> <replacement>: a copy of ci-ok-classes.sh and ci-ok-classes.jq under
# $work/<name>, the program with <text> replaced by <replacement>; echoes the copy's
# ci-ok-classes.sh, or fails, naming the text, when the program does not hold it exactly once.
classes_copy() {
  mkdir -p "$work/$1"
  cp "$script_dir/ci-ok-classes.sh" "$script_dir/ci-ok-classes.jq" "$work/$1/"
  python3 - "$work/$1/ci-ok-classes.jq" "$2" "$3" <<'PY' || return 1
import sys
path, text, replacement = sys.argv[1:]
body = open(path).read()
if body.count(text) != 1:
    sys.exit(f"classes_copy: {path} holds {text!r} {body.count(text)} times, not once")
open(path, "w").write(body.replace(text, replacement))
PY
  echo "$work/$1/ci-ok-classes.sh"
}

echo "case: control, a copy of ci-ok-classes.jq whose tested outputs count requested_jobs fails that case"
if copy=$(classes_copy counts-requested $'map(select(unclassed | not))\n  | unique;' $'map(select(. == "requested_jobs" or (unclassed | not)))\n  | unique;'); then
  classes=$("$copy" "$work/request-classes.yaml")
  check "takes the job that runs on every change out of always_run" \
    "$(is "$(is "$(jq -c .always_run <<<"$classes")" "$request_always")" false)"
  check "and the job its own output selects out of selected_by" \
    "$(is "$(is "$(jq -c .selected_by <<<"$classes")" "$request_selected")" false)"
else
  check "classes_copy found the text it changes" false
fi

echo "case: control, a copy of ci-ok-classes.jq that counts a test of refusal for not 'true' fails that case"
if copy=$(classes_copy counts-refusal 'map(select(unclassed | not));' 'map(select(. == "refusal" or (unclassed | not)));'); then
  classes=$("$copy" "$work/request-classes.yaml")
  check "puts not-refused in no class" "$(is "$(jq -c '.unclassified | has("not-refused")' <<<"$classes")" true)"
else
  check "classes_copy found the text it changes" false
fi

echo "case: same_head_run, which a skip run's scope step writes, is in no class"
# Plan of INFRA-7844, D2 "Rule 19, rules 2 and 3, and the classes" and the Trace row "R3: the head
# keeps one verdict": lint and priority-conflicts carry `!needs.changes.outputs.same_head_run`
# (every-change below has the shape of ci.yaml's lint with that term), and ci-ok's reconcile step
# too; like requested_jobs, the output selects no job, so the term leaves lint running on every
# change and a job its own output selects selected by that output alone. Negative control: a copy
# of ci-ok-classes.jq whose unclassed outputs leave same_head_run out, which moves every-change out
# of always_run.
cat > "$work/same-head-classes.yaml" <<'YAML'
jobs:
  every-change:
    if: ${{ !cancelled() && !github.event.pull_request.draft && !needs.changes.outputs.same_head_run && (github.event_name != 'merge_group' || github.run_attempt == '1') && (github.event_name != 'workflow_dispatch' || needs.changes.result == 'success' && (!needs.changes.outputs.requested_jobs || contains(needs.changes.outputs.requested_jobs, '"every-change"'))) }}
  own-output:
    if: needs.changes.outputs.fallback == 'true' && !needs.changes.outputs.same_head_run
YAML
# same_head_classed <ci-ok-classes.sh>: whether that program reads every-change as running on every
# change and own-output as selected by fallback alone, with no job in no class.
same_head_classed() {
  local classes
  classes=$("$1" "$work/same-head-classes.yaml") || { echo false; return 0; }
  [ "$(jq -c .always_run <<<"$classes")" = '["every-change"]' ] &&
    [ "$(jq -c .selected_by <<<"$classes")" = '{"own-output":"fallback"}' ] &&
    [ "$(jq -c .unclassified <<<"$classes")" = '{}' ] && echo true || echo false
}
classes=$("$script_dir/ci-ok-classes.sh" "$work/same-head-classes.yaml")
check "a job whose if: tests same_head_run alone runs on every change" "$(is "$(jq -c .always_run <<<"$classes")" '["every-change"]')"
check "a job its own output selects is selected by that output alone" \
  "$(is "$(jq -c .selected_by <<<"$classes")" '{"own-output":"fallback"}')"
check "and no job is in no class" "$(is "$(jq -c .unclassified <<<"$classes")" '{}')"
same_head_holds=$(same_head_classed "$script_dir/ci-ok-classes.sh")
# unclassed_without_same_head <dir>: a copy of ci-ok-classes.sh and ci-ok-classes.jq under <dir>
# whose unclassed outputs leave same_head_run out; echoes the copy's ci-ok-classes.sh, or fails
# when the program's unclassed holds no same_head_run to take out.
unclassed_without_same_head() {
  mkdir -p "$1"
  cp "$script_dir/ci-ok-classes.sh" "$script_dir/ci-ok-classes.jq" "$1/"
  python3 - "$1/ci-ok-classes.jq" <<'PY' || return 1
import re
import sys

path = sys.argv[1]
body = open(path).read()
line = re.search(r"^def unclassed: .*$", body, re.M)
cut, n = re.subn(r',\s*"same_head_run"|"same_head_run"\s*,\s*', "", line.group(0)) if line else ("", 0)
if n != 1:
    sys.exit(f"unclassed_without_same_head: {path}'s def unclassed holds no \"same_head_run\" to take out")
open(path, "w").write(body.replace(line.group(0), cut))
PY
  echo "$1/ci-ok-classes.sh"
}
if copy=$(unclassed_without_same_head "$work/counts-same-head"); then
  check "negative control: a copy whose unclassed outputs leave same_head_run out fails that case" \
    "$( [ "$same_head_holds" = true ] && [ "$(same_head_classed "$copy")" = false ] && echo true || echo false)"
else
  check "unclassed_without_same_head found same_head_run in unclassed" false
fi

echo "case: the real ci.yaml's jobs, each in exactly one class"
classes=$("$script_dir/ci-ok-classes.sh" "$real_ci")
check "names no job it cannot class" "$(is "$(jq -c .unclassified <<<"$classes")" '{}')"
check "runs changes, lint and priority-conflicts on every change, as ci.yaml's dispatch terms leave them" \
  "$(is "$(jq -c '[.always_run[] | select(. == "changes" or . == "lint" or . == "priority-conflicts")]' <<<"$classes")" '["changes","lint","priority-conflicts"]')"
check "and selects both fallbacks by tool_fallback" \
  "$(is "$(jq -c '[.selected_by["tool-fallback"], .selected_by["tool-fallback-arm"]]' <<<"$classes")" '["tool_fallback","tool_fallback"]')"
check "puts every job but the exempt ones in one class, and none in two" \
  "$(is "$(jq -c --argjson exempt "$(yq -o=json '.env.CI_OK_EXEMPT' "$real_ci" | jq -c 'fromjson')" \
    '[(.selected_by | keys[]), .always_run[], (.request_only // {} | keys[] | select(. as $j | $exempt | index($j) | not))] | sort' <<<"$classes")" \
    "$(yq -o=json '.' "$real_ci" | jq -c '(.env.CI_OK_EXEMPT | fromjson) as $exempt | [.jobs | keys[] | select(. as $j | $exempt | index($j) | not)] | sort')")"

# The captured jobs of the report: cases, each with the runner GitHub ran it on (its RUNNER_NAME).
# F-a: test / test of merge-group run 47251097814, cancelled from outside after its tests passed.
fa=144773559520 fa_runner='GitHub Actions 1001825040'
# F-b: dispatch-browser / shard (3) of run 46755306161, a lost runner (form 2).
fb=143030674554
# F-d: daemon-go / daemon-go-race (leg 4) of run 47004148876, cancelled at its own limit.
fd=143906756850 fd_runner='GitHub Actions 1001700023'
# F-h: test / test of merge-group run 46929397036, a test failure.
fh=143634541770 fh_runner='GitHub Actions 1001664433'
# F-s: a job whose step 3 wrote an ::error:: line and exited 1, the shape of a wait's marker.
fs=145045733165 fs_runner='GitHub Actions 1001872581'

echo "case: report: own job cancelled from outside posts nothing"
# F-a in timestamp order: test / test as the jobs route shows it while its report step runs, 30 s
# after its started_at (02:55:25Z): step 74 cancelled at 02:55:53Z, no step failed, the report step
# running. It ran 28 s of the 30 minutes test has (ci-job-test.yaml), so the cancel came from
# outside its run, and its log, which is not final yet, is not read.
jobs
fixture_job "$fa"
reporting "$fa"
clock 2026-12-04T02:55:55Z
job=test runner=$fa_runner run_report "$selects" merge_group cancelled "$real_ci"
check "exits 0" "$(is "$status" 0)"
check "posts nothing" "$(is "$(posted)" 0)"
check "says the cancel came from outside, before the job's limit" \
  "$(contains "$out" '^test / test was cancelled 28 s after it started, before its limit of 30 minutes, and no step of it concluded failure before the cancel: a cancel from outside its run (CL7)')"
check "reads no log of its own job" "$(is "$(calls "actions/jobs/$fa/logs")" 0)"
check "nor its annotations" "$(is "$(calls "check-runs/$fa/")" 0)"

echo "case: report: a cancelled job whose steps hold no failure posts nothing"
# The same job after its tests passed, whatever its log holds: here its log says a test failed
# before the cancel (line 884 made `1 fail`, a stated mutation, as the classifier's CL6c case
# makes it). The log is not final while the report step runs, so the reporter reads only the
# steps, which hold no failure; the verdict reads the whole log once the job has ended.
jobs
fixture_job "$fa"
sed '884s/ 0 fail/ 1 fail/' "$fixtures/job-$fa.log" > "$work/log.$fa"
reporting "$fa"
clock 2026-12-04T02:55:55Z
job=test runner=$fa_runner run_report "$selects" merge_group cancelled "$real_ci"
check "exits 0" "$(is "$status" 0)"
check "posts nothing" "$(is "$(posted)" 0)"
check "reads no log of its own job" "$(is "$(calls "actions/jobs/$fa/logs")" 0)"

echo "case: report: a cancel after a failed step posts as today"
# Step 73 started at 02:55:47Z, before the cancel moment (step 74's end, 02:55:53Z), and concluded
# failure (a stated mutation; F-a's step 73 was skipped): a failure of the entry (CL6c).
jobs
fixture_job "$fa"
mutate "$fa" '(.steps[] | select(.number == 73)).conclusion = "failure"'
reporting "$fa"
clock 2026-12-04T02:55:55Z
job=test runner=$fa_runner run_report "$selects" merge_group cancelled "$real_ci"
check "exits 0" "$(is "$status" 0)"
check "posts one check run" "$(is "$(posted)" 1)"
check "failing" "$(is "$(field .conclusion)" failure)"
check "says the cancellation decided it" \
  "$(contains "$(field .output.summary)" 'Decided by test, whose cancellation decides this merge-group run')"
check "says the failed step made it no outside cancel" \
  "$(contains "$out" '^test / test concluded a step failure before its cancel, a failure of the entry (CL6c)')"

echo "case: report: a step that failed in the second of the cancel posts as today"
# F-s's steps 2 to 4 share the second 12:45:15Z. Its step 3 failed, and its step 8, an always()
# step after it, was cancelled from outside in that same second (a stated mutation), so the cancel
# moment and step 3's start are one whole second. Steps run in the order of their numbers, so step
# 3 failed before the cancel all the same: a failure of the entry (CL6c), with no wait to account
# for it (no upstream).
jobs
fixture_job "$fs" '.name = "tool-fallback / tool-fallback"'
mutate "$fs" '(.steps[] | select(.number == 8)).conclusion = "cancelled"'
reporting "$fs"
clock 2026-12-04T12:45:16Z
job=tool-fallback runner=$fs_runner run_report "$selects" merge_group cancelled "$real_ci"
check "posts one check run" "$(is "$(posted)" 1)"
check "failing" "$(is "$(field .conclusion)" failure)"
check "says the failed step made it no outside cancel" \
  "$(contains "$out" '^tool-fallback / tool-fallback concluded a step failure before its cancel, a failure of the entry (CL6c)')"

echo "case: report: a cleanup step that failed after the cancel posts nothing"
# Step 95 "Keep the bun test reports" ran after the cancel, under always(), and concluded failure
# (a stated mutation): cleanup, whose conclusion counts for nothing.
jobs
fixture_job "$fa"
mutate "$fa" '(.steps[] | select(.number == 95)).conclusion = "failure"'
reporting "$fa"
clock 2026-12-04T02:55:55Z
job=test runner=$fa_runner run_report "$selects" merge_group cancelled "$real_ci"
check "exits 0" "$(is "$status" 0)"
check "posts nothing" "$(is "$(posted)" 0)"
check "says the cancel came from outside" "$(contains "$out" '^test / test was cancelled 28 s after it started')"

echo "case: report: a cancel whose cleanup crosses the limit posts nothing"
# F-a with its started_at made 02:26:00Z (a stated mutation): step 74 was cancelled at 02:55:53Z,
# 29m53s after the start, and the clock reads 02:56:00Z, 30 minutes after it. The run time ends at
# the cancel, not at the cleanup after it, so it is under the 30 minutes of test.
jobs
fixture_job "$fa" '.started_at = "2026-12-04T02:26:00Z"'
reporting "$fa"
clock 2026-12-04T02:56:00Z
job=test runner=$fa_runner run_report "$selects" merge_group cancelled "$real_ci"
check "exits 0" "$(is "$status" 0)"
check "posts nothing" "$(is "$(posted)" 0)"
check "counts the run time to the cancelled step" \
  "$(contains "$out" '^test / test was cancelled 1793 s after it started, before its limit of 30 minutes')"

echo "case: report: a cancel at its own limit with no annotation posts as today"
# The same record with step 74 cancelled at 02:56:00Z, 30 minutes after the start (a stated
# mutation): its own limit (CL6), which the reporter reads off the steps, never off an annotation.
jobs
fixture_job "$fa" '.started_at = "2026-12-04T02:26:00Z" | (.steps[] | select(.number == 74)).completed_at = "2026-12-04T02:56:00Z"'
reporting "$fa"
clock 2026-12-04T02:56:00Z
job=test runner=$fa_runner run_report "$selects" merge_group cancelled "$real_ci"
check "posts one check run" "$(is "$(posted)" 1)"
check "failing" "$(is "$(field .conclusion)" failure)"
check "says it reached its own limit" \
  "$(contains "$out" '^test / test ran 1800 s to its cancel, against a limit of 30 minutes: its own limit (CL6)')"

echo "case: report: own limit posts as today"
# F-d in timestamp order: its step 9 was cancelled 75m12s after the job started, against the 75
# minutes of daemon-go-race (ci-job-daemon-go.yaml).
jobs
fixture_job "$fd"
reporting "$fd"
clock 2026-12-03T02:00:04Z
job=daemon-go runner=$fd_runner run_report "$selects" merge_group cancelled "$real_ci"
check "posts one check run" "$(is "$(posted)" 1)"
check "failing" "$(is "$(field .conclusion)" failure)"
check "says it reached its own limit" \
  "$(contains "$out" '^daemon-go / daemon-go-race (leg 4) ran 4512 s to its cancel, against a limit of 75 minutes: its own limit (CL6)')"

echo "case: report: a failed test posts as today"
# F-h in timestamp order: its step 92 failed, and the report step runs.
jobs
fixture_job "$fh"
reporting "$fh"
job=test runner=$fh_runner run_report "$selects" merge_group failure "$real_ci"
check "posts one check run" "$(is "$(posted)" 1)"
check "failing" "$(is "$(field .conclusion)" failure)"
check "titled with test, the job whose failure decided the run" \
  "$(contains "$(field .output.title)" '^test decided this merge-group run: ')"

# form1_own <job id>: form 1's two annotations on that job's check run, and form 1's lines in its
# log, as a runner shutdown writes them (stated mutations): what the shared reader would read as a
# lost runner, were it to read them.
form1_own() {
  printf '%s\n' "${shutdown_lines[@]}" | jq -cR '{annotation_level: "failure", message: .}' > "$work/annotations.$1"
  cat > "$work/log.$1" <<LOG
2026-12-02T16:55:57.0100000Z ##[group]Run .github/scripts/live-proof-libraries.test.sh
2026-12-02T16:55:57.0101000Z ##[endgroup]
2026-12-02T16:56:43.6000000Z ##[error]${shutdown_lines[0]}
2026-12-02T16:56:43.6007000Z ##[error]${shutdown_lines[1]}
LOG
}

echo "case: report: a failed job beside a completed lost sibling posts at once"
# A leaf of a called workflow that failed on its own, F-h's record as dispatch-browser / shard (1)
# in its report step, whose failed step's annotation has not reached its check run yet (none is
# served), beside its sibling shard (3), F-b, which completed after losing its runner (form 2):
# stated mutations. The leaf's own failure decides the run whatever its sibling shows.
jobs
fixture_job "$fh" '.name = "dispatch-browser / shard (1)"'
rm "$work/annotations.$fh" "$work/log.$fh"
fixture_job "$fb"
reporting "$fh"
job=dispatch-browser runner=$fh_runner run_report "$selects" merge_group failure "$real_ci"
check "posts one check run" "$(is "$(posted)" 1)"
check "failing" "$(is "$(field .conclusion)" failure)"
check "titled with dispatch-browser, the job whose failure decided the run" \
  "$(contains "$(field .output.title)" '^dispatch-browser decided this merge-group run: ')"
check "says the leaf's failure decided it" \
  "$(contains "$(field .output.summary)" 'Decided by dispatch-browser, whose failure decides this merge-group run')"
check "reads no annotation of its own unfinished job" "$(is "$(calls "check-runs/$fh/")" 0)"
check "nor its log" "$(is "$(calls "actions/jobs/$fh/logs")" 0)"

echo "case: report: the report reads no annotation or log of its own unfinished job"
# F-h as test / test in its report step, its check run already carrying form 1's annotations and
# its log form 1's lines. They are not final while the job runs, and neither this script nor the
# verdict it runs reads them: the failure posts as any failure of the job does.
jobs
fixture_job "$fh"
reporting "$fh"
form1_own "$fh"
job=test runner=$fh_runner run_report "$selects" merge_group failure "$real_ci"
check "posts one check run" "$(is "$(posted)" 1)"
check "failing" "$(is "$(field .conclusion)" failure)"
check "titled with test" "$(contains "$(field .output.title)" '^test decided this merge-group run: ')"
check "reads no annotation of its own unfinished job" "$(is "$(calls "check-runs/$fh/")" 0)"
check "nor its log" "$(is "$(calls "actions/jobs/$fh/logs")" 0)"

echo "case: report: changes cancelled from outside posts nothing"
# F-a's record, annotations and log, named changes (a stated mutation): cancelled 28 s after it
# started, of the 40 minutes changes has, with no failure before the cancel (CL7).
jobs typecheck=in_progress
fixture_job "$fa" '.name = "changes"'
run_report '{"result": "cancelled", "outputs": {}}' merge_group success "$real_ci"
check "exits 0" "$(is "$status" 0)"
check "posts nothing" "$(is "$(posted)" 0)"
check "says changes was cancelled from outside" \
  "$(contains "$out" '^changes ended cancelled on this merge-group run, and ci-ok-replace.sh classes it cancelled from outside its run or lost with its runner')"

echo "case: report: changes lost its runner posts nothing"
# F-b's record, annotations and log, named changes (a stated mutation): a lost runner, form 2 (CL8).
jobs typecheck=in_progress
fixture_job "$fb" '.name = "changes"'
run_report '{"result": "failure", "outputs": {}}' merge_group success "$real_ci"
check "exits 0" "$(is "$status" 0)"
check "posts nothing" "$(is "$(posted)" 0)"
check "says changes was lost with its runner" \
  "$(contains "$out" '^changes ended failure on this merge-group run, and ci-ok-replace.sh classes it cancelled from outside its run or lost with its runner')"

echo "case: report: a lost changes whose log GitHub refuses posts as today"
# The same, with the read of changes' log refused at every attempt: no class, so the failure of
# changes stands and decides the run.
jobs typecheck=in_progress
fixture_job "$fb" '.name = "changes"'
touch "$work/log-refused.$fb"
run_report '{"result": "failure", "outputs": {}}' merge_group success "$real_ci"
check "posts one check run" "$(is "$(posted)" 1)"
check "titled with changes" "$(contains "$(field .output.title)" '^changes decided this merge-group run: ')"
check "warns that changes has no class" "$(contains "$out" '::warning::ci-ok-replace.sh gave no class for changes')"

echo "case: report: a lost changes beside a genuine test failure posts at once"
# A front-of-queue group whose changes is F-b's lost runner (form 2) and whose reporting job is
# test / test, F-h in timestamp order with its failed step: the job's own failure decides the run
# before changes is read.
jobs
fixture_job "$fb" '.name = "changes"'
fixture_job "$fh"
reporting "$fh"
job=test runner=$fh_runner run_report '{"result": "failure", "outputs": {}}' merge_group failure "$real_ci"
check "posts one check run" "$(is "$(posted)" 1)"
check "failing" "$(is "$(field .conclusion)" failure)"
check "titled with test, not changes" "$(contains "$(field .output.title)" '^test decided this merge-group run: ')"
check "and never says changes decided nothing" "$(is "$(contains "$out" '^changes ended failure on this merge-group run')" false)"

echo "case: report: a lost changes beside a passing test posts nothing"
# The same, with test / test's step 92 a success (a stated mutation) and its job.status success.
jobs
fixture_job "$fb" '.name = "changes"'
fixture_job "$fh" '(.steps[] | select(.number == 92)).conclusion = "success"'
reporting "$fh"
job=test runner=$fh_runner run_report '{"result": "failure", "outputs": {}}' merge_group success "$real_ci"
check "exits 0" "$(is "$status" 0)"
check "posts nothing" "$(is "$(posted)" 0)"
check "says changes was lost with its runner" \
  "$(contains "$out" '^changes ended failure on this merge-group run, and ci-ok-replace.sh classes it')"

# The group's tree of the consumer cases, which the checkout's files do not hold: a copy of
# the checkout's workflows whose tool-fallback job has a wait step for ci-images, a job of another
# caller that its run: names by its ci.yaml id, and the map of the producers each waiting job of
# ci.yaml waits for, listing ci-images for tool-fallback (stated mutations of the checkout's files,
# as the classifier's CL9 cases make them).
wait_step='Wait for the CI images'
tree=$work/tree
mkdir -p "$tree/.github/workflows"
cp "$script_dir"/../workflows/*.yaml "$tree/.github/workflows/"
WAIT_STEP=$wait_step yq -i '.jobs["tool-fallback"].steps |= ([.[0]] + [{"name": strenv(WAIT_STEP), "run": ".github/scripts/wait-in-place.sh ci-images"}] + .[1:])' \
  "$tree/.github/workflows/ci-job-tool-fallback.yaml"
printf 'tool-fallback:\n  - ci-images\n' > "$tree/.github/wait-in-place-producers.yaml"
tree_ci=$tree/.github/workflows/ci.yaml

# consumer <producer fixture>: F-s's job as the consumer tool-fallback / tool-fallback in its
# report step, its failed step 3 named as the tree's wait step, and that step's annotation made
# the marker for ci-images / ci-images, as the classifier's CL9 cases make them (stated
# mutations). The producer is the fixture's record named ci-images / ci-images in the consumer's
# run 47334333077.
consumer() {
  jobs
  fixture_job "$1" '.name = "ci-images / ci-images" | .run_id = 47334333077'
  fixture_job "$fs" '.name = "tool-fallback / tool-fallback"'
  mutate "$fs" "(.steps[] | select(.number == 3)).name = \"$wait_step\""
  jq -c '.[] | if (.message | startswith("ci-ok is failure because")) then .message = "cancelled from outside, upstream: ci-images / ci-images" else . end' \
    "$fixtures/annotations-$fs.json" > "$work/annotations.$fs"
  reporting "$fs"
}

echo "case: report: a consumer on an accepted marker posts nothing"
# The producer is F-a, cancelled from outside 28 s after it started, of the 25 minutes ci-images
# has (CL7); the consumer's wait gave its name as upstream.
consumer "$fa"
job=tool-fallback runner=$fs_runner upstream='ci-images / ci-images' run_report "$selects" merge_group failure "$tree_ci"
check "exits 0" "$(is "$status" 0)"
check "posts nothing" "$(is "$(posted)" 0)"
check "says the consumer ended on the marker of a producer cancelled from outside" \
  "$(contains "$out" '^tool-fallback / tool-fallback ended failure on its wait.s marker for ci-images / ci-images, which ci-ok-replace.sh classes cancelled from outside its run')"

echo "case: report: a consumer whose one failed step is no wait for its producer posts as today"
# The same consumer and producer, and upstream names the producer, but the step that failed is a
# test of the job's own, "Check the package holds the blob of every mirrored row", which names no
# producer, while the wait step concluded success (stated mutations of F-s's steps 3 and 4): a
# failure of the change, which the marker does not account for.
consumer "$fa"
mutate "$fs" '(.steps[] | select(.number == 3)).name = "Check the package holds the blob of every mirrored row"'
mutate "$fs" "(.steps[] | select(.number == 4)) |= (.name = \"$wait_step\" | .conclusion = \"success\")"
job=tool-fallback runner=$fs_runner upstream='ci-images / ci-images' run_report "$selects" merge_group failure "$tree_ci"
check "posts one check run" "$(is "$(posted)" 1)"
check "failing" "$(is "$(field .conclusion)" failure)"
check "titled with the consumer" "$(contains "$(field .output.title)" '^tool-fallback decided this merge-group run: ')"
check "says the failed step is no wait for the producer" \
  "$(contains "$out" '^tool-fallback / tool-fallback ended on its wait.s marker for ci-images / ci-images, but its failed step "Check the package holds the blob of every mirrored row" is no wait for it')"

echo "case: report: a consumer cancelled in an always() step after its wait wrote the marker posts nothing"
# The same consumer, its always() step 8 then cancelled from outside in the second its wait failed
# (a stated mutation), so its job.status is cancelled. Its failed wait came before the cancel, so
# it is no clean cancel of its own: the marker decides it (CL9).
consumer "$fa"
mutate "$fs" '(.steps[] | select(.number == 8)).conclusion = "cancelled"'
clock 2026-12-04T12:45:16Z
job=tool-fallback runner=$fs_runner upstream='ci-images / ci-images' run_report "$selects" merge_group cancelled "$tree_ci"
check "exits 0" "$(is "$status" 0)"
check "posts nothing" "$(is "$(posted)" 0)"
check "says the consumer ended on the marker of a producer cancelled from outside" \
  "$(contains "$out" '^tool-fallback / tool-fallback ended cancelled on its wait.s marker for ci-images / ci-images, which ci-ok-replace.sh classes cancelled from outside its run')"
check "and not that its own cancel was clean" "$(is "$(contains "$out" 'a cancel from outside its run (CL7)')" false)"

echo "case: report: upstream with a failure producer posts as today"
# The marker names ci-images / ci-images, but the producer is F-h, which failed (CL10).
consumer "$fh"
job=tool-fallback runner=$fs_runner upstream='ci-images / ci-images' run_report "$selects" merge_group failure "$tree_ci"
check "posts one check run" "$(is "$(posted)" 1)"
check "failing" "$(is "$(field .conclusion)" failure)"
check "says the producer is no outside cancel" \
  "$(contains "$out" '^tool-fallback / tool-fallback ended on its wait.s marker for ci-images / ci-images, which ci-ok-replace.sh classes failure')"

echo "case: report: a consumer whose producer's log GitHub refuses posts as today"
# The producer is F-a, as in the accepted marker's case, but the read of its log, where its
# failure markers before the cancel would stand, is refused at every attempt: no class, so the
# consumer's failure stands and decides the run.
consumer "$fa"
touch "$work/log-refused.$fa"
job=tool-fallback runner=$fs_runner upstream='ci-images / ci-images' run_report "$selects" merge_group failure "$tree_ci"
check "posts one check run" "$(is "$(posted)" 1)"
check "titled with the consumer" "$(contains "$(field .output.title)" '^tool-fallback decided this merge-group run: ')"
check "says the producer has no class" \
  "$(contains "$out" '^tool-fallback / tool-fallback ended on its wait.s marker for ci-images / ci-images, which ci-ok-replace.sh could not class')"

echo "case: report: a producer whose build failed posts as today"
# The producer is F-h, which failed, and the consumer gives no upstream: its failure is its own,
# and the producer is never classed, whatever its marker annotation names.
consumer "$fh"
job=tool-fallback runner=$fs_runner run_report "$selects" merge_group failure "$tree_ci"
check "posts one check run" "$(is "$(posted)" 1)"
check "failing" "$(is "$(field .conclusion)" failure)"
check "titled with the consumer" "$(contains "$(field .output.title)" '^tool-fallback decided this merge-group run: ')"
check "and classes no producer" "$(is "$(contains "$out" '^ci-ok-replace: ci-images / ci-images:')" false)"

echo "case: report: a cancelled job whose own record GitHub refuses posts as today"
# The jobs read is refused at every attempt, so the job's own steps cannot be read: its
# cancellation stands and decides the run.
jobs
clock 2026-12-04T02:55:55Z
job=test runner=$fa_runner run_report "$selects" merge_group cancelled "$real_ci"
check "posts one check run" "$(is "$(posted)" 1)"
check "failing" "$(is "$(field .conclusion)" failure)"
check "warns that its own steps cannot be read" \
  "$(contains "$out" "::warning::GitHub refused the jobs of run 41 at every attempt gh-read.sh made, so this job's own steps cannot be read")"

echo "case: report: a cancelled job with no RUNNER_NAME warns and posts as today"
jobs typecheck=in_progress
clock 2026-12-04T02:55:55Z
run_report "$selects" merge_group cancelled
check "exits 0" "$(is "$status" 0)"
check "posts one check run" "$(is "$(posted)" 1)"
check "failing" "$(is "$(field .conclusion)" failure)"
check "warns that it cannot find its own job" "$(contains "$out" '::warning::ci-ok-report.sh has no RUNNER_NAME')"

# R1 of INFRA-7844 (its plan's D1): a job whose `if:` holds the request term with its own id,
# `contains(needs.changes.outputs.requested_jobs, '"<id>"')`, starts only on a request naming it,
# so ci-ok judges it only on a request, through requested_jobs, and never through selected_by.
echo "case: R1, a job whose if: holds the request term with its own id is in the request-only class, mapped to its output, and in no other"
# req-only holds the term with its own id; req-other holds it with another job's id, which starts it
# on no request of its own, so its output selects it as any job's does; id-term holds the dispatch
# term with its own id, `(... || contains(...))`, which every run but a request passes; exempt-req is
# a job CI_OK_EXEMPT names that holds the term, which the class names too, since whether a job
# starts only on a request is read off its if: whatever ci-ok does with its result (lane-verdicts.py
# names each such output's job by it). Negative control: a copy of ci-ok-classes.jq that finds no
# request term.
cat > "$work/request-only-classes.yaml" <<'YAML'
env:
  CI_OK_EXEMPT: '["exempt-req"]'
jobs:
  req-only:
    if: needs.changes.outputs.req_only == 'true' && contains(needs.changes.outputs.requested_jobs, '"req-only"') && (github.event_name != 'merge_group' || github.run_attempt == '1')
  req-other:
    if: needs.changes.outputs.req_other == 'true' && contains(needs.changes.outputs.requested_jobs, '"req-only"')
  id-term:
    if: ${{ !cancelled() && needs.changes.outputs.fallback == 'true' && (github.event_name != 'workflow_dispatch' || needs.changes.result == 'success' && (!needs.changes.outputs.requested_jobs || contains(needs.changes.outputs.requested_jobs, '"id-term"'))) }}
  exempt-req:
    if: needs.changes.outputs.exempt_req == 'true' && contains(needs.changes.outputs.requested_jobs, '"exempt-req"')
YAML
request_only_want='{"req-only":"req_only","exempt-req":"exempt_req"}'
request_selected_want='{"req-other":"req_other","id-term":"fallback"}'
classes=$("$script_dir/ci-ok-classes.sh" "$work/request-only-classes.yaml")
check "req-only and exempt-req are in the request-only class, each with its output" \
  "$(is "$(jq -c '.request_only' <<<"$classes")" "$request_only_want")"
check "req-other and id-term are selected by their outputs, and req-only by none" \
  "$(is "$(jq -c '.selected_by' <<<"$classes")" "$request_selected_want")"
check "and no job runs on every change, runs only on a pull request, or is in no class" \
  "$(is "$(jq -c '[.always_run, .pull_request_only, .unclassified]' <<<"$classes")" '[[],[],{}]')"
if copy=$(classes_copy no-request-term '$at != null and' 'false and'); then
  classes=$("$copy" "$work/request-only-classes.yaml")
  check "negative control: a copy that finds no request term selects req-only by its output" \
    "$(is "$(jq -c '.selected_by["req-only"]' <<<"$classes")" '"req_only"')"
else
  check "classes_copy found the text it changes" false
fi

echo "case: R1, the real ci.yaml's request-only jobs are dispatch-browser-pr and dispatch-references, read off their if:"
# The expected jobs are read here off each if: with yq, never off ci-ok-classes.jq.
r1_read=$(yq -o=json '.jobs' "$real_ci" | jq -c 'to_entries | map(.key as $id
  | select(.value.if // "" | tostring | test("(?<![|][|] )contains[(]needs[.]changes[.]outputs[.]requested_jobs, \u0027\"" + $id + "\"\u0027[)]")) | .key)')
check "read off their if:, they are dispatch-browser-pr and dispatch-references" \
  "$(is "$r1_read" '["dispatch-browser-pr","dispatch-references"]')"
classes=$("$script_dir/ci-ok-classes.sh" "$real_ci")
check "and the request-only class names exactly those, each with its own output" \
  "$(is "$(jq -c '.request_only' <<<"$classes")" '{"dispatch-browser-pr":"dispatch_browser_pr","dispatch-references":"dispatch_references"}')"
check "and neither is selected by its output or read as pull request only" \
  "$(is "$(jq -c '[.selected_by["dispatch-browser-pr"], (.pull_request_only | index("dispatch-browser-pr"))]' <<<"$classes")" '[null,null]')"

# real_verdict <needs> <event> [<classes>]: ci-ok.sh's verdict over the classes ci-ok-classes.sh
# reads off the real ci.yaml (or the classes given), as the ci-ok job hands them; sets out and
# verdict_status.
real_verdict() {
  local classes=${3:-$("$script_dir/ci-ok-classes.sh" "$real_ci")}
  set +e
  out=$(PATH="$work/bin:$PATH" GH_TOKEN=t GITHUB_REPOSITORY=o/r GITHUB_RUN_ID=41 GH_RETRY_SECONDS=0 \
    HEAD_SHA=abc123 EVENT=$2 NEEDS=$1 \
    SELECTED_BY="$(jq -c .selected_by <<<"$classes")" \
    PULL_REQUEST_ONLY="$(jq -c .pull_request_only <<<"$classes")" \
    MERGE_GROUP_ONLY="$(jq -c .merge_group_only <<<"$classes")" \
    REQUEST_ONLY="$(jq -c '.request_only // {}' <<<"$classes")" \
    ALWAYS_RUN="$(jq -c .always_run <<<"$classes")" \
    "$script_dir/ci-ok.sh" 2>&1)
  verdict_status=$?
  set -e
}
# The real ci-ok job's NEEDS: changes at the outputs given, each job given at its result, lint and
# priority-conflicts succeeded, every other job ci-ok needs skipped. r1_needs <outputs> <job>=<result>...
r1_needs() {
  local outputs=$1 pair doc
  shift
  doc=$(yq -o=json '.jobs["ci-ok"].needs' "$real_ci" | jq -c --argjson o "$outputs" \
    'reduce (.[] | select(. != "changes")) as $j ({changes: {result: "success", outputs: $o}}; .[$j] = {result: "skipped", outputs: {}})
     | .lint.result = "success" | .["priority-conflicts"].result = "success"')
  for pair in "$@"; do
    doc=$(jq -c --arg j "${pair%%=*}" --arg r "${pair#*=}" '.[$j] = {result: $r, outputs: {}}' <<<"$doc")
  done
  echo "$doc"
}
# The classes with no request-only class: dispatch-browser-pr judged through selected_by by its
# output, as a program without the class reads a job whose if: tests that output and no event.
r1_without=$("$script_dir/ci-ok-classes.sh" "$real_ci" | jq -c \
  '.selected_by += {"dispatch-browser-pr": "dispatch_browser_pr"} | .pull_request_only -= ["dispatch-browser-pr"] | .request_only = {}')

echo "case: R1, over the real ci.yaml's classes, a merge group, a schedule and a dispatch of main with dispatch_browser_pr true and dispatch-browser-pr skipped pass"
# Negative control: the classes without the request-only class, which fail each on the skip.
for spec in "merge_group|{}" "schedule|{}" "workflow_dispatch|{\"ref_is_main\": \"true\"}"; do
  IFS='|' read -r event extra <<<"$spec"
  needs=$(r1_needs "$(jq -nc --argjson extra "$extra" '{dispatch_browser_pr: "true", dispatch_references: "true"} + $extra')")
  real_verdict "$needs" "$event"
  check "$event: passes" "$(is "$verdict_status" 0)"
  check "$event: names no error of dispatch-browser-pr" "$(is "$(contains "$out" '^::error::dispatch-browser-pr')" false)"
  real_verdict "$needs" "$event" "$r1_without"
  check "$event: negative control, the classes without the request-only class fail it" \
    "$(is "$verdict_status|$(contains "$out" '^::error::dispatch-browser-pr ended skipped, but changes selected it')" "1|true")"
done

echo "case: R1, over the real ci.yaml's classes, a request of dispatch-browser-pr whose job failed fails"
# A request's verdict reads requested_jobs, whatever the job's class; the same request whose job
# succeeded passes, its control.
real_verdict "$(r1_needs '{"requested_jobs": "[\"dispatch-browser-pr\"]", "matched_filters": "all"}' lint=skipped priority-conflicts=skipped dispatch-browser-pr=failure)" workflow_dispatch
check "fails, naming dispatch-browser-pr as requested" \
  "$(is "$verdict_status|$(contains "$out" '^::error::dispatch-browser-pr ended failure, but the request named it')" "1|true")"
real_verdict "$(r1_needs '{"requested_jobs": "[\"dispatch-browser-pr\"]", "matched_filters": "all"}' lint=skipped priority-conflicts=skipped dispatch-browser-pr=success)" workflow_dispatch
check "control: the same request whose job succeeded passes" "$(is "$verdict_status" 0)"

echo "case: R1, a decided merge group whose filter turned dispatch_browser_pr on posts a verdict that names only the job that decided it"
# ci-ok-report.sh over the real ci.yaml: typecheck failed, and dispatch-browser-pr, which the
# group's filter selected, was skipped by its if:. Negative control: a copy whose dispatch-browser-pr
# tests its output alone, which the classes read as selected by it, so the post names its skip too.
jobs typecheck=in_progress dispatch-browser-pr=completed/skipped
r1_changes='{"result": "success", "outputs": {"typecheck": "true", "dispatch_browser_pr": "true", "dispatch_references": "true"}}'
run_report "$r1_changes" merge_group failure "$real_ci"
check "posts a failing ci-ok" "$(is "$(posted)|$(field .conclusion)" "1|failure")"
check "titled with typecheck" "$(contains "$(field .output.title)" '^typecheck decided this merge-group run: ')"
check "naming no error of dispatch-browser-pr" "$(is "$(contains "$(field .output.summary)" 'dispatch-browser-pr ended')" false)"
mkdir -p "$work/r1-selected/.github/workflows"
cp "$real_ci" "$work/r1-selected/.github/workflows/ci.yaml"
R1_IF="needs.changes.outputs.dispatch_browser_pr == 'true' && (github.event_name != 'merge_group' || github.run_attempt == '1')" \
  yq -i '.jobs["dispatch-browser-pr"].if = strenv(R1_IF)' "$work/r1-selected/.github/workflows/ci.yaml"
jobs typecheck=in_progress dispatch-browser-pr=completed/skipped
run_report "$r1_changes" merge_group failure "$work/r1-selected/.github/workflows/ci.yaml"
check "negative control: the copy that selects dispatch-browser-pr by its output names its skip" \
  "$(contains "$(field .output.summary)" 'dispatch-browser-pr ended skipped, but changes selected it')"

echo "case: post-check-run.sh called with no marker"
# The marker's prefix is what tells a posted check run from a job's own check run of the same
# name, whose own external_id is a UUID, and ci-ok-reconcile.sh PATCHes only the check runs
# carrying it, so a post that set none would leave a check run no later attempt could reconcile.
jobs
: > "$work/summary.md"
set +e
out=$(PATH="$work/bin:$PATH" GH_TOKEN=t GITHUB_REPOSITORY=o/r GH_RETRY_SECONDS=0 \
  HEAD_SHA=abc123 CHECK_NAME=pr-title CONCLUSION=success TITLE='the title is conventional' \
  SUMMARY_FILE="$work/summary.md" DETAILS_URL=https://github.com/o/r/actions/runs/41 \
  "$script_dir/post-check-run.sh" 2>&1)
status=$?
set -e
check "fails the step" "$(is "$status" 1)"
check "posts nothing" "$(is "$(posted)" 0)"
check "names the input" \
  "$(contains "$out" 'post-check-run.sh needs EXTERNAL_ID in its environment')"

echo "case: post-check-run.sh posts the marker it was given"
# As ci.yaml's lint job calls it for pr-title, the other check run posted this way.
jobs
: > "$work/summary.md"
set +e
out=$(PATH="$work/bin:$PATH" GH_TOKEN=t GITHUB_REPOSITORY=o/r GH_RETRY_SECONDS=0 \
  HEAD_SHA=abc123 CHECK_NAME=pr-title CONCLUSION=success TITLE='the title is conventional' \
  SUMMARY_FILE="$work/summary.md" DETAILS_URL=https://github.com/o/r/actions/runs/41 \
  EXTERNAL_ID=pr-title:41 "$script_dir/post-check-run.sh" 2>&1)
status=$?
set -e
check "exits 0" "$(is "$status" 0)"
check "posts one check run" "$(is "$(posted)" 1)"
check "carrying that external_id" "$(is "$(field .external_id)" pr-title:41)"

echo "case: post-check-run.sh posts a neutral conclusion"
# As the lint job calls it for quality-report when a tool ran past changed files it could not read:
# that report is neither clean nor failed.
jobs
: > "$work/summary.md"
set +e
out=$(PATH="$work/bin:$PATH" GH_TOKEN=t GITHUB_REPOSITORY=o/r GH_RETRY_SECONDS=0 \
  HEAD_SHA=abc123 CHECK_NAME=quality-report CONCLUSION=neutral TITLE='A tool did not read some changed files' \
  SUMMARY_FILE="$work/summary.md" DETAILS_URL=https://github.com/o/r/actions/runs/41 \
  EXTERNAL_ID=quality-report:41 "$script_dir/post-check-run.sh" 2>&1)
status=$?
set -e
check "exits 0" "$(is "$status" 0)"
check "posts one check run" "$(is "$(posted)" 1)"
check "with the neutral conclusion" "$(is "$(field .conclusion)" neutral)"

cat > "$work/bin/git" <<GIT
#!/usr/bin/env bash
set -euo pipefail
echo "git \$*" >> "$work/calls"
[ "\${1:-}" = ls-remote ] || { echo "unexpected git \$*" >&2; exit 2; }
[ "\$2" = https://github.com/o/r.git ] || { echo "unexpected remote \$2" >&2; exit 2; }
if [ ! -e "$work/remote" ]; then
  echo "fatal: unable to access 'https://github.com/o/r.git/': Could not resolve host: github.com" >&2
  exit 128
fi
read -r main group < "$work/remote"
if [ "\$(wc -l < "$work/remote")" -gt 1 ]; then
  tail -n +2 "$work/remote" > "$work/remote.next"
  mv "$work/remote.next" "$work/remote"
fi
if [ "\$main" != - ]; then printf '%s\t%s\n' "\$main" "\$3"; fi
if [ "\$group" != - ]; then printf '%s\t%s\n' "\$group" "\$4"; fi
GIT
chmod +x "$work/bin/git"

# run_hold [<age>]: sets out and status to what ci-ok-hold.sh, the ci-ok job's hold step, did
# for the group whose base is base123 (or base_sha) on the queue's main and whose head is abc123
# (or head_sha), ending at a group age of <age> seconds (3600 when not given), with `run_s`
# seconds (600 when unset) as the longest run and a pause of `poll` seconds between reads (0 when
# unset). A hold still running after 60 s is killed and its status is timeout's 124, so a hold
# that never ends fails the checks of its case rather than hanging the harness.
run_hold() {
  set +e
  out=$(PATH="$work/bin:$PATH" GH_TOKEN=t GITHUB_SERVER_URL=https://github.com GITHUB_REPOSITORY=o/r \
    GITHUB_RUN_ID=41 GH_RETRY_SECONDS=0 BASE_SHA=${base_sha-base123} BASE_REF=refs/heads/main \
    HEAD_SHA=${head_sha-abc123} HEAD_REF=refs/heads/gh-readonly-queue/main/pr-1-base123 \
    CI_OK_HOLD_AGE_SECONDS=${1:-3600} CI_OK_HOLD_RUN_SECONDS=${run_s-600} \
    CI_OK_HOLD_POLL_SECONDS=${poll-0} timeout 60 "$script_dir/ci-ok-hold.sh" 2>&1)
  status=$?
  set -e
}

remote() {
  printf '%s\n' "${@//:/ }" > "$work/remote"
  rm -f "$work/calls"
  date -u +%FT%TZ > "$work/created"
}
aged() { date -u -d "-$1 seconds" +%FT%TZ > "$work/created"; }
created_refused() { rm -f "$work/created"; }
reads() { calls 'git ls-remote https://github.com/o/r.git refs/heads/main refs/heads/gh-readonly-queue/main/pr-1-base123'; }

# The two ways a hold may end and let the failing verdict go up while the queue builds nothing
# on the group: at the front, and once the queue no longer holds the group.
front_line='^This group is the front of the queue after [0-9]* s: refs/heads/main is at its base'
gone_line='^The queue no longer holds this group after [0-9]* s: refs/heads/gh-readonly-queue/main/pr-1-base123 is '

echo "case: a failing verdict of a group behind the front goes up once the group is the front"
# The group's test job failed while two groups stood in front of it, as #4820's did (run
# 45095618270): the job's report step posts nothing, and the ci-ok job's verdict fails at the end
# of the run. The hold reads main at the tips of the groups in front as they merge, and lets the
# job end, which is when the queue reads its failing ci-ok, at the read that finds main at the
# group's base and not one read sooner.
jobs typecheck=in_progress lint=in_progress envoy-client=queued
behind
run_report "$selects" merge_group failure
check "the failing job's report step posts nothing behind the front" "$(is "$(posted)" 0)"
remote other456:abc123 other456:abc123 other789:abc123 base123:abc123
run_hold
check "exits 0, so the job ends on its failing verdict" "$(is "$status" 0)"
check "read the refs four times: the hold ended at the read that found the group's base" \
  "$(is "$(reads)" 4)"
check "made one REST call, the run's creation, and the rest git reads" \
  "$(is "$(calls .) $(calls 'repos/o/r/actions/runs/41 --jq .created_at')" '5 1')"
check "says when the hold ends at the latest, from the run's creation" \
  "$(contains "$out" '^This run was created at .*, so the hold ends at the latest at .*, when the group is 3600 s old$')"
check "says the group stood behind the first group in front" \
  "$(contains "$out" '^This group stands behind the front of the queue after [0-9]* s: its base base123 is not other456, the tip of refs/heads/main. The failing ci-ok waits')"
check "and behind the next, once the first merged" \
  "$(contains "$out" 'its base base123 is not other789, the tip of refs/heads/main')"
check "says once per tip, not once per read" \
  "$(is "$(grep -c 'stands behind the front' <<<"$out")" 2)"
check "ends on the line that says the group is the front" \
  "$(contains "$(tail -n 1 <<<"$out")" "$front_line")"
check "posts no check run of its own: the job's own check run is the verdict" "$(is "$(posted)" 0)"
check "warns of nothing" "$(is "$(contains "$out" '::warning::')" false)"
remote base123:abc123
run_hold
check "lets the verdict of the front group go up at the first read (control)" "$(is "$(reads)" 1)"
check "saying it is the front" "$(contains "$out" "$front_line")"

echo "case: a group behind the front whose entries ahead fail never lets its verdict go up early"
# A group in front of this one fails: the queue takes it out once it is the front, rebuilds every
# group behind it on a new base, this one's too, and deletes this group's branch. Main never
# reaches this group's base. Until then nothing of this run says failure: a later job's failure
# posts nothing, and the hold waits; once the branch is gone the queue no longer holds the
# group, so its verdict builds nothing and goes up.
jobs typecheck=in_progress lint=in_progress envoy-client=queued
tips other456 other789
run_report "$selects" merge_group failure
check "a failing job posts nothing while a group in front builds" "$(is "$(posted)" 0)"
run_report "$selects" merge_group failure
check "nor once main has moved to a rebuilt group's tip" "$(is "$(posted)" 0)"
check "which is not this group's base" "$(contains "$out" 'its base base123 is not other789')"
remote other456:abc123 other456:abc123 other789:-
run_hold
check "the hold exits 0 at the read that finds the group's branch gone" \
  "$(is "$status $(reads)" '0 3')"
check "saying the queue no longer holds the group" \
  "$(contains "$out" "${gone_line}gone, not its head abc123")"
check "never says the group is the front" "$(is "$(contains "$out" "$front_line")" false)"
check "and warns of nothing" "$(is "$(contains "$out" '::warning::')" false)"
# A branch the queue reused for another group of the same pull request names another head.
remote other456:abc123 other789:def999
run_hold
check "a group branch at another head ends the hold as a gone one does" \
  "$(is "$(reads) $(contains "$out" "${gone_line}def999, not its head abc123")" '2 true')"

echo "case: a hold behind the front ends at the group's age, counted from its run's creation"
# The bound is for a group the queue still holds behind the front close to the queue's own check
# timeout, which counts from the group, not from this step. A run created two hours ago is past
# an age of one hour at the hold's first read, though the hold has just begun.
remote other456:abc123
aged 7200
run_hold 3600
check "exits 0 after one read" "$(is "$status $(reads)" '0 1')"
check "never says the group is the front" "$(is "$(contains "$out" "$front_line")" false)"
check "warns that the deadline, not the front, ended it" \
  "$(contains "$out" '^::warning::This group still stands behind the front of the queue after [0-9]* s, at its deadline ')"
remote other456:abc123 base123:abc123
run_hold 3600
check "a young run's hold waits past that first read, to the front (control)" \
  "$(is "$(reads) $(contains "$out" "$front_line")" '2 true')"
remote other456:abc123
created_refused
run_s=3600 run_hold 3600
check "an unread creation: exits 0 after one read" "$(is "$status $(reads)" '0 1')"
check "and says it counted from its own start" \
  "$(contains "$out" "^::warning::GitHub did not give this run's creation time (refused), so the hold counts from its own start")"
check "having made the creation read with no deadline to wait within: three attempts" \
  "$(is "$(calls 'repos/o/r/actions/runs/41 --jq .created_at')" 3)"

echo "case: one entry that breaks every group built on it builds no group more"
# The 2026-11-22 cascade: #4812's entry broke every group built on it, and each group's failing
# ci-ok made the queue count it as no longer building and build another on it, 41 groups in 28
# minutes. Here g1 carries the broken entry, behind a front group f whose base is f000; g2 is
# built on g1 (base g1head) and g3 on g2 (base g2head); every one of the three fails. The queue
# builds a group whenever one of them concludes failure while it stands behind the front and the
# queue still holds it, so the count of such conclusions is the count of groups built on the
# broken entry. f merges and main reaches g1's base: g1's verdict goes up, the queue takes g1 out,
# rebuilds g2 and g3 and deletes their branches. Each hold runs with a bound of an hour, so one
# that ends any other way than at its front or on its gone branch is a verdict concluded behind
# the front, and is counted.
early=0
for group in g1:base123 g2:g1head g3:g2head; do
  jobs typecheck=in_progress lint=in_progress envoy-client=queued
  echo f000 > "$work/tip"
  base_sha=${group#*:} run_report "$selects" merge_group failure
  early=$((early + $(posted)))
done
check "no group's failing job posts while f builds" "$(is "$early" 0)"
held() { [ "$(contains "$1" "$front_line")" = true ] || [ "$(contains "$1" "$gone_line")" = true ]; }
remote f000:g1head f000:g1head f000:g1head base123:g1head
head_sha=g1head base_sha=base123 run_hold
check "g1's hold ends at the read that finds main at g1's base" \
  "$(is "$(reads) $(contains "$out" "$front_line")" '4 true')"
held "$out" || early=$((early + 1))
for group in g2:g1head:g2head g3:g2head:g3head; do
  IFS=: read -r name base head <<<"$group"
  remote f000:"$head" base123:"$head" base123:-
  head_sha=$head base_sha=$base run_hold
  held "$out" || early=$((early + 1))
  check "$name's hold waits on past main at g1's base, until the queue drops $name" \
    "$(is "$(reads) $(contains "$out" "its base $base is not base123") $(contains "$out" "$gone_line")" '3 true true')"
done
check "no group concluded behind the front, so the queue built none on the broken entry" \
  "$(is "$early" 0)"

echo "case: every refusal of the hold lets the failing verdict go up at once"
# A hold that cannot read where its group stands would otherwise keep a failing group building
# until its bound; the ci-ok steps prefer the failing verdict on every refusal.
rm -f "$work/remote" "$work/calls"
run_hold
check "refs GitHub will not serve: exits 0" "$(is "$status" 0)"
check "after the three attempts gh-read.sh makes" "$(is "$(reads)" 3)"
check "and warns why the verdict went up" \
  "$(contains "$out" '^::warning::GitHub refused the refs refs/heads/main and refs/heads/gh-readonly-queue/main/pr-1-base123 of https://github.com/o/r.git at every attempt gh-read.sh made')"
remote -:abc123
run_hold
check "an answer with no tip for main: exits 0 at the first read" "$(is "$status $(reads)" '0 1')"
check "and warns why" \
  "$(contains "$out" '^::warning::https://github.com/o/r.git answered no tip for refs/heads/main')"
remote other456:abc123
head_sha='' run_hold
check "a missing input: fails the step, which ends the job on its verdict" "$(is "$status" 1)"
check "names the input" \
  "$(contains "$out" 'ci-ok-hold.sh needs HEAD_SHA in its environment; the failing ci-ok goes up now')"
check "and reads nothing" "$(is "$(calls .)" 0)"
run_hold 30m
check "an age that is no number of seconds: fails the step" "$(is "$status" 1)"
check "names it" \
  "$(contains "$out" "ci-ok-hold.sh's CI_OK_HOLD_AGE_SECONDS is not a whole number of seconds: 30m")"

# The cause of the no-replacement cases: GitHub's answer to a dispatch of ci.yaml that declares no
# replaces-run input, as dispatch-answer-422.http captured it (WK9).
refused_dispatch='GitHub refused the dispatch: 422 Unexpected inputs provided: ["replaces-run"]'

echo "case: a no-replacement verdict at the front goes up"
# typecheck was cancelled from outside, and the replacement of its work could not be made: the
# ci-ok job's wait wrote a no-replacement line for it. The verdict fails the group on that line and
# names its cause, and the hold lets it go up at its first read, as any failing verdict of the
# group at the front.
jobs typecheck=completed/cancelled lint=completed/success envoy-client=completed/success
replacement typecheck no-replacement "$refused_dispatch"
verdict cancelled
check "the ci-ok job's verdict fails the group" "$(is "$verdict_status" 1)"
check "on typecheck, naming the cause of its no-replacement line" \
  "$(contains "$(cat "$work/verdict.out")" '^::error::typecheck.*GitHub refused the dispatch: 422 Unexpected inputs provided')"
remote base123:abc123
run_hold
check "the hold exits 0 at its first read" "$(is "$status $(reads)" '0 1')"
check "saying the group is the front" "$(contains "$out" "$front_line")"

echo "case: a no-replacement verdict behind the front is held"
# The same verdict of a group behind another: the hold waits through the tip of the group in front
# and lets it go up at the read that finds main at the group's base, and not one read sooner.
jobs typecheck=completed/cancelled lint=completed/success envoy-client=completed/success
replacement typecheck no-replacement "$refused_dispatch"
verdict cancelled
check "the ci-ok job's verdict fails the group" "$(is "$verdict_status" 1)"
check "on typecheck, naming the cause of its no-replacement line" \
  "$(contains "$(cat "$work/verdict.out")" '^::error::typecheck.*GitHub refused the dispatch: 422 Unexpected inputs provided')"
remote other456:abc123 other456:abc123 base123:abc123
run_hold
check "the hold exits 0 at the third read, the first that finds the group's base" \
  "$(is "$status $(reads)" '0 3')"
check "says the group stood behind the front" \
  "$(contains "$out" '^This group stands behind the front of the queue after [0-9]* s: its base base123 is not other456')"
check "and ends on the line that says the group is the front" \
  "$(contains "$(tail -n 1 <<<"$out")" "$front_line")"

echo "case: the real ci.yaml's ci-ok job holds a failing verdict of a merge group's first attempt"
# The hold is the step right after the verdict and keys on the verdict step's own outcome, so a
# passing verdict never waits, whatever a later step does: had it keyed on failure(), a reconcile
# step that failed after a passing verdict would have started it. On a re-run attempt the refusal
# is the verdict of a tree the queue no longer waits on. The reconcile step is skipped in exactly
# the case the hold runs, so the hold ends the job, whose check run concludes as soon as the hold
# ends. It reads the group's base, head and branches from the merge_group event; its age leaves
# the last pause, the last read's three attempts and the job's end under the queue's 180-minute
# check timeout, and fits in the step's own limit.
ci_ok_job=$(yq -o=json '.jobs["ci-ok"]' "$script_dir/../workflows/ci.yaml")
step_index() { jq --arg name "$1" '[.steps[].name] | index($name)' <<<"$ci_ok_job"; }
hold_at=$(step_index 'Hold a failing verdict until this group is the front of the queue')
hold=$(jq --argjson i "$hold_at" '.steps[$i]' <<<"$ci_ok_job")
verdict_at=$(step_index 'Judge every job of this run')
hold_term="steps.verdict.outcome == 'failure' && github.event_name == 'merge_group' && github.run_attempt == '1'"
check "the verdict step carries the id the hold reads" \
  "$(is "$(jq -r --argjson i "$verdict_at" '.steps[$i].id' <<<"$ci_ok_job")" verdict)"
check "is the step right after the verdict" "$(is "$hold_at" "$((verdict_at + 1))")"
check "runs only on the verdict step's own failure, on a merge group's first attempt" \
  "$(is "$(jq -r .if <<<"$hold")" "\${{ !cancelled() && $hold_term }}")"
check "so no failure() a later step's failure could make true starts it" \
  "$(is "$(contains "$(jq -r .if <<<"$hold")" 'failure()')" false)"
# The hold's term closes the condition of every step after it, or stands right before the reconcile
# step's skip term, which keeps a skip run's reconcile off as well
# (.github/ci-notes/ci-job-ci-ok.md#a-skip-runs-verdict).
check "and every step after it is skipped in exactly that case" \
  "$(is "$(jq -r --argjson i "$hold_at" --arg term "!($hold_term) }}" \
    --arg skip "!($hold_term) && !needs.changes.outputs.same_head_run }}" \
    '[.steps[$i + 1:][] | .if // "" | endswith($term) or endswith($skip)] | all' <<<"$ci_ok_job")" true)"
check "runs ci-ok-hold.sh" "$(is "$(jq -r .run <<<"$hold")" .github/scripts/ci-ok-hold.sh)"
check "with the group's base, head and branches" \
  "$(is "$(jq -r '[.env.BASE_SHA, .env.BASE_REF, .env.HEAD_SHA, .env.HEAD_REF] | join(" ")' <<<"$hold")" \
    "\${{ github.event.merge_group.base_sha }} \${{ github.event.merge_group.base_ref }} \${{ github.event.merge_group.head_sha }} \${{ github.event.merge_group.head_ref }}")"
echo "case: the ci-ok job may dispatch"
check "actions: write covers the hold's read and the replacement dispatch" \
  "$(is "$(jq -r '.permissions.actions' <<<"$ci_ok_job")" write)"
replace_action=$(yq -o=json '.' "$script_dir/../actions/ci-ok-replace/action.yml")
check "both waits use the job's own token" \
  "$(is "$(jq -r '[.runs.steps[] | select(.run != null) | .env.GH_TOKEN] | unique | join(" ")' <<<"$replace_action")" \
    "\${{ github.token }}")"
echo "case: the replace step sits between the classes and the verdict"
classes_at=$(step_index "Read ci-ok's classes off each job's condition")
replace_at=$(jq '[.steps[].uses] | index("./.github/actions/ci-ok-replace")' <<<"$ci_ok_job")
check "classes precede the replacement step, then the verdict" \
  "$(is "$classes_at $replace_at" "$((verdict_at - 2)) $((verdict_at - 1))")"
check "the classes step reads ci-ok's classes off ci.yaml's jobs" \
  "$(is "$(jq -r --argjson i "${classes_at:-0}" '.steps[$i] | "\(.id) \(.run)"' <<<"$ci_ok_job")" \
    "classes .github/scripts/ci-ok-classes.sh .github/workflows/ci.yaml --outputs >> \"\$GITHUB_OUTPUT\"")"
check "only a merge group's first attempt waits for replacements" \
  "$(is "$(jq -r --argjson i "$replace_at" '.steps[$i].if' <<<"$ci_ok_job")" \
    "github.event_name == 'merge_group' && github.run_attempt == '1'")"
check "the replacement step's limit and gh-read budget are 170 minutes" \
  "$(is "$(jq -r --argjson i "$replace_at" '.steps[$i] | "\(.["timeout-minutes"]) \(.env.STEP_TIMEOUT_MINUTES)"' <<<"$ci_ok_job")" "170 170")"
check "the action's two waits share the hold's age and fallback" \
  "$(is "$(jq -r --arg age "$(jq -r .env.CI_OK_HOLD_AGE_SECONDS <<<"$hold")" \
    --arg run "$(jq -r .env.CI_OK_HOLD_RUN_SECONDS <<<"$hold")" \
    '[.runs.steps[] | select(.run != null) | (.env.CI_OK_HOLD_AGE_SECONDS | tostring) == $age and (.env.CI_OK_HOLD_RUN_SECONDS | tostring) == $run] | all' \
    <<<"$replace_action")" true)"
check "and the verdict takes each class from it" \
  "$(is "$(jq -r --argjson i "$verdict_at" '.steps[$i].env | "\(.SELECTED_BY) \(.PULL_REQUEST_ONLY) \(.MERGE_GROUP_ONLY) \(.REQUEST_ONLY) \(.ALWAYS_RUN)"' <<<"$ci_ok_job")" \
    "\${{ steps.classes.outputs.selected_by }} \${{ steps.classes.outputs.pull_request_only }} \${{ steps.classes.outputs.merge_group_only }} \${{ steps.classes.outputs.request_only }} \${{ steps.classes.outputs.always_run }}")"
check "and ci.yaml's env writes no list of them" \
  "$(is "$(yq -o=json '.env | keys' "$script_dir/../workflows/ci.yaml" | jq -c 'map(select(. == "CI_OK_SELECTED_BY" or . == "CI_OK_PULL_REQUEST_ONLY" or . == "CI_OK_ALWAYS_RUN"))')" '[]')"
check "and --outputs writes the five classes and the unclassified jobs as step outputs, one line each" \
  "$(is "$("$script_dir/ci-ok-classes.sh" "$work/ci.yaml" --outputs | cut -d= -f1 | tr '\n' ' ')" 'selected_by pull_request_only merge_group_only request_only always_run unclassified ')"
age=$(jq -r .env.CI_OK_HOLD_AGE_SECONDS <<<"$hold")
# The last pause (30 s), the last read's three 30-second attempts and their pauses (10 s and 20 s)
# and a minute for the job to end, inside the queue's 180-minute check timeout.
check "an age that ends the hold inside the queue's 180-minute check timeout" \
  "$(is "$((age + 30 + 3 * 30 + 30 + 60 <= 180 * 60))" 1)"
check "and a step limit that a hold of a run created moments before it can use whole" \
  "$(is "$((age + 30 + 3 * 30 + 30 < $(jq -r '."timeout-minutes"' <<<"$hold") * 60))" 1)"
remote base123:abc123
run_hold "$age"
check "a hold with that age lets the front group's verdict go up" \
  "$(is "$status $(contains "$out" "$front_line")" '0 true')"

summary "ci-ok-report.sh posts the failing ci-ok of a merge-group run one job's result decided"
