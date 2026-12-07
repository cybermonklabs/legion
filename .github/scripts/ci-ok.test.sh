#!/usr/bin/env bash
# Tests for `ci-ok.sh`: ci-ok passes only when every job the always-run list names succeeded,
# since every job of ci.yaml runs on every run, and a matrix job only when its entries did, each
# judged at its own conclusion.
#
# Every input of ci-ok.sh but the one GitHub read below comes from its environment, so each case
# hands it the NEEDS ci.yaml's ci-ok job builds with `toJSON(needs)`, which ci-ok-report.sh builds
# for its early post too, and the ALWAYS_RUN ci-ok-classes.sh reads off ci.yaml's jobs, shrunk to
# changes, shard and lint, and a fourth job, smoke-gate, for the cases that prove the list is read
# rather than hard-coded. Some cases pass merge_group rather than pull_request, which changes the
# remedy a runner shutdown's error names; the script takes the event as a string and knows no
# workflow's triggers. Some cases read the real ci.yaml's jobs through ci-ok-classes.sh.
#
# A job that did not succeed is asked about: ci-ok.sh reads this run's jobs, to judge a matrix job
# by its entries (`shard (<entry>)`, `browser (<entry>)`, `lint (<entry>)`), and their
# annotations and logs, to tell an entry or a job whose runner was lost from one the change broke
# (runner-shutdown.sh). So each case runs with a stand-in `gh` first on PATH, which answers those
# reads from files the case writes. The cases of a lost runner's three forms serve jobs as GitHub
# recorded them, from tests/ci/ci-ok-replace: job 143030674554 (form 2), job 140956701409 (form 3,
# whose log answered 404) and job 131016374047 (a job whose steps were allowed to fail). Those
# jobs ran on the router before this one, under the names of its called workflows' jobs; each case
# names its job as an entry of a matrix job of this router, a stated mutation, and names every
# other change it makes to them the same way; no fixture file is edited.
#
# On a merge-group run, ci.yaml's ci-ok job reads where each replaced job stands from two files
# ci-ok-replace.sh's last `wait` leaves under RUNNER_TEMP: REPLACEMENTS, its `verdict` lines, and
# REPLACED_CHANGES, the replaced `changes`' result and outputs. Every run of ci-ok.sh here gets a
# RUNNER_TEMP of this harness's own, never the RUNNER_TEMP of the job running it (harnesses run
# side by side there), and the two files exist only for the one run a case writes them for: each
# run removes them, so every other case is judged with neither file, as a run with no replacement
# is. The replacement cases write the lines ci-ok-replace.sh writes for each state of
# .github/ci-notes/ci-job-ci-ok.md#the-work-and-its-states, on the jobs of this router: a lost
# entry of shard or browser where the case is about a job a replacement replaces, and
# browser-report, which needs shard and browser, where it is about a job its work owes through its
# needs:. Each asserts whether ci-ok.sh passes, the result it prints for the job or entry, and its
# error.
#
# Run from anywhere: .github/scripts/ci-ok.test.sh
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# The stand-in GitHub, which answers runner-shutdown.sh's three reads as gh prints them and logs
# each call: this run's jobs (`jobs`, one JSON array of job objects, each printed as `--jq
# '.jobs[]'` prints it), the annotations of a job's check run (`annotations.<id>`, an array as
# GitHub answers it, each printed as `--jq '.[]'` prints it; with no file, none), and a job's log
# (`log.<id>`; else `log.<id>.answer`, the HTTP answer GitHub gave in place of a log, as job
# 140956701409's 404 is stored, which gh prints as `gh: HTTP <status>`; else a 404). A missing
# jobs file is the route refusing the read, and so is a `log.<id>.refused` for that log.
fixtures="$script_dir/../../tests/ci/ci-ok-replace"
mkdir "$work/bin"
cat > "$work/bin/gh" <<GH
#!/usr/bin/env bash
set -euo pipefail
echo "\$*" >> "$work/calls"
id=
for arg in "\$@"; do
  case \$arg in
    *"/check-runs/"*"/annotations"*) id=\${arg#*/check-runs/} id=\${id%%/*} ;;
    *"/actions/jobs/"*"/logs") id=\${arg#*/actions/jobs/} id=\${id%%/*} ;;
  esac
done
case "\$*" in
  *"repos/o/r/actions/runs/41/jobs?filter=latest&per_page=30"*)
    if [ ! -e "$work/jobs" ]; then echo "gh: Server Error (HTTP 502)" >&2; exit 1; fi
    jq -c '.[]' "$work/jobs" ;;
  *"repos/o/r/check-runs/"*"/annotations"*)
    if [ -e "$work/annotations.\$id" ]; then jq -r "\${!#}" "$work/annotations.\$id"; fi ;;
  *"repos/o/r/actions/jobs/"*"/logs"*)
    case " \$* " in
      *" --allow-escape-sequences "*) ;;
      *) echo "the response contains terminal escape sequences; pass --allow-escape-sequences to output it anyway" >&2; exit 1 ;;
    esac
    if [ -e "$work/log.\$id.refused" ]; then echo "gh: Server Error (HTTP 502)" >&2; exit 1; fi
    if [ -e "$work/log.\$id" ]; then cat "$work/log.\$id"; exit 0; fi
    if [ -e "$work/log.\$id.answer" ]; then
      echo "gh: HTTP \$(sed -n '1s|^HTTP/[0-9.]* \([0-9]*\).*|\1|p' "$work/log.\$id.answer")" >&2
      exit 1
    fi
    echo "gh: Not Found (HTTP 404)" >&2
    exit 1 ;;
  *) echo "unexpected gh \$*" >&2; exit 2 ;;
esac
GH
chmod +x "$work/bin/gh"

# calls <pattern>: how many of the GitHub calls since the last jobs_list or fixture_job carried
# the pattern.
calls() {
  if [ ! -e "$work/calls" ]; then echo 0; return; fi
  grep -c -F -- "$1" "$work/calls" || true
}

# step <number> <name> <conclusion> <start> <end>: one step object of a job's record, run from
# 10:00:<start> to 10:00:<end>.
step() {
  jq -nc --argjson number "$1" --arg name "$2" --arg conclusion "$3" --arg start "$4" --arg end "$5" \
    '{number: $number, name: $name, status: "completed", conclusion: $conclusion,
      started_at: "2026-12-04T10:00:\($start)Z", completed_at: "2026-12-04T10:00:\($end)Z"}'
}

# jobs_list <job>[=<conclusion>]...: this run's jobs as the jobs route lists them, the n-th given
# id n, each completed at its conclusion (`failure` unless one is given) with its step "Run the
# tests" at that conclusion. It clears every job's annotations and log, so a job that failed is
# read as a failure until a case gives it the record of a lost runner.
jobs_list() {
  local spec name conclusion n=0
  rm -f "$work/calls" "$work"/annotations.* "$work"/log.*
  for spec in "$@"; do
    name=${spec%%=*}
    conclusion=${spec#*=}
    [ "$conclusion" != "$spec" ] || conclusion=failure
    jq -nc --argjson id "$n" --arg name "$name" --arg conclusion "$conclusion" \
      --argjson steps "[$(step 1 'Set up job' success 00 01),$(step 2 'Run the tests' "$conclusion" 01 05),$(step 3 'Complete job' success 08 09)]" \
      '{id: $id, run_id: 41, name: $name, status: "completed", conclusion: $conclusion,
        started_at: "2026-12-04T10:00:00Z", completed_at: "2026-12-04T10:00:09Z", steps: $steps}'
    n=$((n + 1))
  done | jq -s . > "$work/jobs"
}

# also_listed <job>[=<conclusion>]...: more jobs of this run, after the ones listed, each completed
# at its conclusion (`failure` unless one is given) with no step, and ids from 1000 up.
also_listed() {
  local spec name conclusion
  for spec in "$@"; do
    name=${spec%%=*}
    conclusion=${spec#*=}
    [ "$conclusion" != "$spec" ] || conclusion=failure
    jq --arg name "$name" --arg conclusion "$conclusion" \
      '. + [{id: (1000 + length), run_id: 41, name: $name, status: "completed", conclusion: $conclusion, steps: []}]' \
      "$work/jobs" > "$work/jobs.next"
    mv "$work/jobs.next" "$work/jobs"
  done
}

# id_of <job>: that job's id in this run's jobs.
id_of() { jq -r --arg name "$1" '.[] | select(.name == $name) | .id' "$work/jobs"; }

# steps_of <job> <steps>: gives that job of this run's jobs the steps given, a JSON array.
steps_of() {
  jq --arg name "$1" --argjson steps "$2" 'map(if .name == $name then .steps = $steps else . end)' \
    "$work/jobs" > "$work/jobs.next"
  mv "$work/jobs.next" "$work/jobs"
}

# annotations <job> <message>...: the failure annotations GitHub filed on that job's check run.
annotations() {
  local job=$1
  shift
  printf '%s\n' "$@" | jq -R '{annotation_level: "failure", message: .}' | jq -s . \
    > "$work/annotations.$(id_of "$job")"
}

# Form 1's two lines, as the runner writes them in the log and GitHub files them as annotations.
shutdown_lines=('The runner has received a shutdown signal. This can happen when the runner service is stopped, or a manually started runner is canceled.'
  'Process completed with exit code 143.')

# shutdown_log <job>: that job's log, in the line shape of job 145045733165's: its step "Run the
# tests", from its `##[group]Run` line, ends with form 1's two lines inside that step's seconds,
# as the runner writes them when the shutdown ends the step's shell.
shutdown_log() {
  cat > "$work/log.$(id_of "$1")" <<LOG
2026-12-04T10:00:00.2000000Z Current runner version: '2.338.2'
2026-12-04T10:00:01.0100000Z ##[group]Run bun test
2026-12-04T10:00:01.0100500Z bun test
2026-12-04T10:00:01.0101000Z shell: /usr/bin/bash -e {0}
2026-12-04T10:00:01.0101500Z ##[endgroup]
2026-12-04T10:00:03.0000000Z (pass) the first case
2026-12-04T10:00:04.6000000Z ##[error]${shutdown_lines[0]}
2026-12-04T10:00:04.6007000Z ##[error]${shutdown_lines[1]}
2026-12-04T10:00:08.0200000Z Cleaning up orphan processes
LOG
}

# fixture_job <job id> [<jq program>]: this run's jobs as the one job captured under that id in
# tests/ci/ci-ok-replace, changed by the program where a case gives one (each case names its
# change as a stated mutation), with that job's captured annotations and its captured log or log
# answer.
fixture_job() {
  rm -f "$work/calls" "$work"/annotations.* "$work"/log.*
  jq -c "${2:-.}" "$fixtures/job-$1.json" | jq -s . > "$work/jobs"
  cp "$fixtures/annotations-$1.json" "$work/annotations.$1"
  if [ -e "$fixtures/job-$1.log" ]; then cp "$fixtures/job-$1.log" "$work/log.$1"; fi
  if [ -e "$fixtures/job-$1.log.answer" ]; then cp "$fixtures/job-$1.log.answer" "$work/log.$1.answer"; fi
}

# Every case up to the matrix's cases runs over jobs listed under their own names, no entry among
# them, whose records show no lost runner, so each job is judged by its result in NEEDS and a
# failure is a failure.
jobs_list changes=success shard lint=success smoke-gate=success

always_run='["changes", "shard", "lint"]'
# The same list with a fourth always-run job, which ci-ok.sh must judge as it judges lint.
four_always='["changes", "shard", "lint", "smoke-gate"]'

# needs <job>=<result>...: the NEEDS ci-ok-report.sh hands ci-ok.sh, each job with no outputs.
needs() {
  local pair doc='{}'
  for pair in "$@"; do
    doc=$(jq --arg j "${pair%%=*}" --arg r "${pair#*=}" '.[$j] = {result: $r, outputs: {}}' <<<"$doc")
  done
  echo "$doc"
}

# run_ci_ok <needs> [<event>] [<always run>]: sets out and status. The event defaults to
# pull_request and the always-run list to the three jobs above. The GitHub half of the
# environment is the ci-ok job's own, pointed at the stand-in above: the run whose jobs are read,
# and gh-read.sh's retry delay turned off. RUNNER_TEMP is this harness's own; the replacement
# files a case wrote there for this run are removed after it.
run_ci_ok() {
  set +e
  out=$(PATH="$work/bin:$PATH" GH_TOKEN=t GITHUB_REPOSITORY=o/r GITHUB_RUN_ID=41 \
    GH_RETRY_SECONDS=0 NEEDS=$1 EVENT=${2:-pull_request} RUNNER_TEMP="$work/runner-temp" \
    ALWAYS_RUN=${3:-$always_run} "$script_dir/ci-ok.sh" 2>&1)
  status=$?
  set -e
  rm -rf "$work/runner-temp/ci-ok-replace"
}

# replacements <line>...: REPLACEMENTS for the next run of ci-ok.sh, where ci-ok-replace.sh's last
# `wait` leaves them, one `verdict` line each, its fields given separated by `|` in place of the
# tab.
replacements() {
  mkdir -p "$work/runner-temp/ci-ok-replace"
  printf '%s\n' "$@" | tr '|' '\t' > "$work/runner-temp/ci-ok-replace/replacements"
}

# replaced_changes <result> <outputs>: REPLACED_CHANGES for the next run of ci-ok.sh, the result
# and outputs of the replacement's `changes` as that `wait` writes them.
replaced_changes() {
  mkdir -p "$work/runner-temp/ci-ok-replace"
  jq -n --arg result "$1" --argjson outputs "$2" '{result: $result, outputs: $outputs}' \
    > "$work/runner-temp/ci-ok-replace/replaced-changes.json"
}

# errors_of: the first word of what each ::error:: line of the last run names, one per line, sorted.
errors_of() { sed -n 's/^::error::\([^ ]*\) .*/\1/p' <<<"$out" | sort -u; }

echo "case: every job succeeded"
run_ci_ok "$(needs changes=success shard=success lint=success)"
check "passes" "$(is "$status" 0)"
check "prints every job's result" "$(contains "$out" '^changes: success$')"
check "and shard's" "$(contains "$out" '^shard: success$')"
check "and lint's" "$(contains "$out" '^lint: success$')"
check "says why it passed, naming the jobs it held to success" "$(contains "$out" '^changes, shard and lint succeeded$')"
check "reports no error" "$(is "$(contains "$out" '::error::')" false)"
check "asks GitHub nothing, since every job of NEEDS succeeded" "$(is "$(calls '')" 0)"

echo "case: a job ended skipped"
run_ci_ok "$(needs changes=success shard=skipped lint=success)"
check "fails" "$(is "$status" 1)"
check "names the job, its result and that every job runs on every run" \
  "$(contains "$out" "^::error::shard ended skipped; every job runs on every run, so ci-ok passes only when it succeeded")"
check "says what the skip means" \
  "$(contains "$out" "and a skip here means the job's if: did not admit the run, or a job it needs did not succeed\$")"
check "prints its result" "$(contains "$out" '^shard: skipped$')"

echo "case: a job was cancelled"
# A job reads `cancelled` when its own `timeout-minutes` cut it off, when the run was cancelled,
# or when a force-cancel ended it: none of the three is its `if:`'s doing, so the error sends the
# author to the job's log and its limit.
run_ci_ok "$(needs changes=success shard=cancelled lint=success)"
check "fails" "$(is "$status" 1)"
check "names it" "$(contains "$out" '^::error::shard ended cancelled; every job runs on every run')"
check "says it was cut off, and where to look" \
  "$(contains "$out" "a cancellation here is the job cut off — its own timeout-minutes, a cancelled run or a force-cancel — so the job's log and its timeout-minutes say which\$")"
check "does not call it a skip" "$(is "$(contains "$out" 'did not admit the run')" false)"

echo "case: a job failed"
run_ci_ok "$(needs changes=success shard=failure lint=success)"
check "fails, so the ci-ok job's own check run carries the failure" "$(is "$status" 1)"
check "names the job, its result and why" \
  "$(contains "$out" '^::error::shard ended failure; every job runs on every run, so ci-ok passes only when it succeeded, and this one failed: its log says what broke$')"
check "prints every other job's result" "$(contains "$out" '^lint: success$')"
check "names no job that succeeded" "$(is "$(contains "$out" '::error::lint')" false)"

echo "case: changes failed, which skips every job that needs it"
run_ci_ok "$(needs changes=failure shard=skipped lint=skipped)"
check "fails" "$(is "$status" 1)"
check "names changes' failure" "$(contains "$out" '^::error::changes ended failure; every job runs on every run')"
check "and each skip it caused" "$(is "$(grep -c '^::error::.* ended skipped' <<<"$out")" 2)"

echo "case: a job the always-run list names is absent from NEEDS"
run_ci_ok "$(needs changes=success shard=success)"
check "fails" "$(is "$status" 1)"
check "prints it absent" "$(contains "$out" '^lint: absent$')"
check "names it and who built NEEDS" \
  "$(contains "$out" "^::error::lint ended absent; every job runs on every run, so ci-ok passes only when it succeeded, and the ci-ok job's toJSON(needs) and ci-ok-report.sh both give every job ALWAYS_RUN names a result")"

echo "case: a job the always-run list does not name"
run_ci_ok "$(needs changes=success shard=success lint=success smoke-gate=success)"
check "fails, even though the job succeeded" "$(is "$status" 1)"
check "prints it as no job ci-ok holds to success" "$(contains "$out" '^smoke-gate: success (not a job ci-ok holds to success)$')"
check "names it and the two places it could go" \
  "$(contains "$out" "^::error::smoke-gate ended success, and ci-ok does not know what to make of it; leave every output of changes out of its if:, since every job runs on every run, or name it in CI_OK_EXEMPT when it is outside ci-ok's accounting\$")"

echo "case: a fourth job of the always-run list succeeded"
run_ci_ok "$(needs changes=success shard=success lint=success smoke-gate=success)" pull_request "$four_always"
check "passes" "$(is "$status" 0)"
check "prints its result" "$(contains "$out" '^smoke-gate: success$')"
check "names it in the pass line" "$(contains "$out" '^changes, shard, lint and smoke-gate succeeded$')"

echo "case: a fourth job of the always-run list was skipped"
run_ci_ok "$(needs changes=success shard=success lint=success smoke-gate=skipped)" pull_request "$four_always"
check "fails" "$(is "$status" 1)"
check "names it and why, as it does lint" \
  "$(contains "$out" '^::error::smoke-gate ended skipped; every job runs on every run, so ci-ok passes only when it succeeded')"

echo "case: an always-run list that does not name changes is refused"
run_ci_ok "$(needs changes=success shard=success lint=success)" pull_request '["shard", "lint"]'
check "fails" "$(is "$status" 1)"
check "says why" "$(contains "$out" '^::error::ALWAYS_RUN is not a JSON array of job names naming changes')"

# The matrix cases. GitHub lists each entry of a matrix job as `<job> (<entry>)`, and NEEDS gives
# the job one result for all of them; ci-ok.sh judges each entry at its own conclusion.
entry='shard (x86-64-1)'
sibling='shard (arm64-1)'
failed_shard=$(needs changes=success shard=failure lint=success)

echo "case: a matrix job is judged by each of its entries"
jobs_list changes=success "$entry" "$sibling=success" lint=success
run_ci_ok "$failed_shard"
check "fails" "$(is "$status" 1)"
check "prints each entry at its own conclusion" \
  "$(is "$(contains "$out" '^shard (x86-64-1): failure$') $(contains "$out" '^shard (arm64-1): success$')" 'true true')"
check "and no one result for the matrix" "$(is "$(contains "$out" '^shard: ')" false)"
check "names the entry that failed, its result and why" \
  "$(contains "$out" '^::error::shard (x86-64-1) ended failure; every job runs on every run, so ci-ok passes only when it succeeded, and this one failed: its log says what broke$')"
check "and names no entry that succeeded" "$(is "$(contains "$out" '::error::shard (arm64-1)')" false)"
check "having read this run's jobs once" "$(is "$(calls 'jobs?filter=latest&per_page=30')" 1)"
# browser-report starts with browser but is no entry of it.
jobs_list changes=success 'browser (alone)=success' browser-report
run_ci_ok "$(needs changes=success browser=success browser-report=failure)" pull_request '["changes", "browser", "browser-report"]'
check "a job whose name starts with the matrix's is no entry of it" \
  "$(is "$(contains "$out" '^browser (alone): success$') $(errors_of)" 'true browser-report')"
# lint, whose entries this run's jobs list none of.
jobs_list changes=success "$entry=success" "$sibling=success" lint
run_ci_ok "$(needs changes=success shard=success lint=failure)"
check "a matrix whose entries GitHub lists none of is judged by its result in NEEDS" \
  "$(contains "$out" '^::error::lint ended failure; every job runs on every run')"

echo "case: an entry whose runner was shut down under it"
# GitHub reports such a job `failure`: the shutdown ended its step "Run the tests", which
# concluded `failure`, the runner's two ##[error] lines end that step's log, and they are the
# annotations on its check run (runner-shutdown.sh holds the reading: form 1). ci-ok reads it as
# cancelled: the verdict still fails, since a job that did not succeed fails whichever it is, and
# the error names the shutdown rather than the change or the job's timeout-minutes.
jobs_list changes=success "$entry" "$sibling=success" lint=success
annotations "$entry" "${shutdown_lines[@]}"
shutdown_log "$entry"
run_ci_ok "$failed_shard"
check "fails" "$(is "$status" 1)"
check "reads it as cancelled" "$(contains "$out" '^shard (x86-64-1): cancelled$')"
check "names the entry" "$(contains "$out" '^::error::shard (x86-64-1) ended cancelled; every job runs on every run')"
check "says a runner shutdown cut it off, and what was read" \
  "$(contains "$out" 'a runner shutdown cut this one off: GitHub recorded a lost runner')"
check "blames the platform rather than the change" \
  "$(is "$(contains "$out" 'this one failed: its log says what broke')" false)"
check "does not send the author to the job's timeout-minutes" \
  "$(is "$(contains "$out" 'its own timeout-minutes, a cancelled run or a force-cancel')" false)"
check "tells the author to re-run the job, since a pull request's run can be re-run" \
  "$(contains "$out" 'rather than this change breaking anything, and re-running the job is the whole of the remedy$')"

echo "case: an entry whose runner was shut down, on a merge-group run"
# A re-run is no remedy there: ci.yaml's "Refuse a re-run attempt of a merge-group run" step
# fails ci-ok on every attempt above the first of a merge-group run, so the author adds the pull
# request to the queue again and a new group tests it.
jobs_list changes=success "$entry" "$sibling=success" lint=success
annotations "$entry" "${shutdown_lines[@]}"
shutdown_log "$entry"
run_ci_ok "$failed_shard" merge_group
check "fails" "$(is "$status" 1)"
check "reads it as cancelled" "$(contains "$out" '^shard (x86-64-1): cancelled$')"
check "sends the author to the queue rather than to a re-run" \
  "$(contains "$out" "adding the pull request to the merge queue again is the whole of the remedy: ci.yaml's .Refuse a re-run attempt of a merge-group run. step fails ci-ok on every attempt above the first, so re-running this run cannot pass\$")"
check "does not tell the author to re-run the job" \
  "$(is "$(contains "$out" 're-running the job is the whole of the remedy')" false)"

# kept_a_failure [<record>]: the checks that ci-ok read the entry as a failure of its own and not
# as a runner shutdown, each description ending with the record where a case reads two.
kept_a_failure() {
  check "keeps it a failure${1:+ $1}" "$(contains "$out" '^shard (x86-64-1): failure$')"
  check "says nothing of a runner shutdown${1:+ $1}" "$(is "$(contains "$out" 'runner shutdown')" false)"
}

echo "case: an entry that failed of itself"
jobs_list changes=success "$entry" "$sibling=success" lint=success
annotations "$entry" 'Process completed with exit code 1.'
run_ci_ok "$failed_shard"
check "fails" "$(is "$status" 1)"
kept_a_failure
check "says the entry failed" "$(contains "$out" 'and this one failed: its log says what broke$')"

echo "case: the shutdown annotation with another exit code"
# Both facts are the reading: the message alone is not a platform kill, since a job can log that
# line and still fail of itself.
jobs_list changes=success "$entry" "$sibling=success" lint=success
annotations "$entry" "${shutdown_lines[0]}" 'Process completed with exit code 1.'
run_ci_ok "$failed_shard"
check "fails" "$(is "$status" 1)"
kept_a_failure

echo "case: a failure of the change followed by the shutdown"
# A step failed and GitHub filed `Process completed with exit code 1.`; the job then ran its
# `if: always()` ci-ok-report step, as every job of ci.yaml does, and the runner was taken away
# during that step, so the same check run carries the runner's two lines as well. Both steps
# concluded `failure`, and the first one's segment of the log ends on exit code 1: the shutdown
# did not end that step, which is the change's own fault, and the entry stays a failure.
jobs_list changes=success "$entry" "$sibling=success" lint=success
steps_of "$entry" "[$(step 1 'Set up job' success 00 01),$(step 2 'Run the tests' failure 01 04),$(step 3 'Report ci-ok when this job decides a merge-group run' failure 05 06),$(step 4 'Complete job' success 08 09)]"
annotations "$entry" 'Process completed with exit code 1.' "${shutdown_lines[@]}"
cat > "$work/log.$(id_of "$entry")" <<LOG
2026-12-04T10:00:00.2000000Z Current runner version: '2.338.2'
2026-12-04T10:00:01.0100000Z ##[group]Run bun test
2026-12-04T10:00:01.0100500Z bun test
2026-12-04T10:00:01.0101500Z ##[endgroup]
2026-12-04T10:00:03.0000000Z (fail) the first case
2026-12-04T10:00:04.5000000Z ##[error]Process completed with exit code 1.
2026-12-04T10:00:05.1000000Z ##[group]Run ./.github/actions/ci-ok-report
2026-12-04T10:00:05.1000500Z ##[endgroup]
2026-12-04T10:00:05.1100000Z ##[group]Run "\$GITHUB_ACTION_PATH/../../scripts/ci-ok-report.sh"
2026-12-04T10:00:05.1101500Z ##[endgroup]
2026-12-04T10:00:06.6000000Z ##[error]${shutdown_lines[0]}
2026-12-04T10:00:06.6007000Z ##[error]${shutdown_lines[1]}
LOG
run_ci_ok "$failed_shard"
check "fails" "$(is "$status" 1)"
kept_a_failure
check "says the entry failed" "$(contains "$out" 'and this one failed: its log says what broke$')"

echo "case: a form-1 shutdown beside a step that failed on its own error stays a failure"
# A step failed on an error that names no exit code, an action's own failure, and the shutdown
# then ended a later step of the job: the check run carries the action's error beside form 1's
# two annotations, and both steps concluded `failure`. The later step's seconds hold form 1's two
# lines; the first step's seconds hold its own error line, which no exit-code line closes, and no
# exit-143 line, so the shutdown did not end it, and the entry stays a failure.
jobs_list changes=success "$entry" "$sibling=success" lint=success
annotations "$entry" 'No files were found with the provided path: dist/. No artifacts will be uploaded.' \
  "${shutdown_lines[@]}"
cat > "$work/log.$(id_of "$entry")" <<LOG
2026-12-04T10:00:00.2000000Z Current runner version: '2.338.2'
2026-12-04T10:00:01.0100000Z ##[group]Run actions/upload-artifact@043fb46d1a93c77aae656e7c1c64a875d1fc6a0a
2026-12-04T10:00:01.0100500Z with:
2026-12-04T10:00:01.0101000Z   path: dist/
2026-12-04T10:00:01.0101500Z ##[endgroup]
2026-12-04T10:00:01.9000000Z ##[error]No files were found with the provided path: dist/. No artifacts will be uploaded.
2026-12-04T10:00:03.0100000Z ##[group]Run bun test
2026-12-04T10:00:03.0100500Z bun test
2026-12-04T10:00:03.0101500Z ##[endgroup]
2026-12-04T10:00:04.6000000Z ##[error]${shutdown_lines[0]}
2026-12-04T10:00:04.6007000Z ##[error]${shutdown_lines[1]}
LOG
upload_step=$(step 2 'Run actions/upload-artifact@043fb46d1a93c77aae656e7c1c64a875d1fc6a0a' failure 01 02)
steps_of "$entry" "[$(step 1 'Set up job' success 00 01),$upload_step,$(step 3 'Run bun test' failure 03 05),$(step 4 'Complete job' success 08 09)]"
run_ci_ok "$failed_shard"
check "fails" "$(is "$status" 1)"
kept_a_failure
check "says the entry failed" "$(contains "$out" 'and this one failed: its log says what broke$')"
# Control: the same log and annotations, with the upload step allowed to fail, which GitHub
# concludes `success`: the one step that failed is the one the shutdown ended.
steps_of "$entry" "[$(step 1 'Set up job' success 00 01),$(jq -c '.conclusion = "success"' <<<"$upload_step"),$(step 3 'Run bun test' failure 03 05),$(step 4 'Complete job' success 08 09)]"
run_ci_ok "$failed_shard"
check "with that step allowed to fail, it reads as cancelled (control)" \
  "$(contains "$out" '^shard (x86-64-1): cancelled$')"

# The cases below put a step that failed of itself and the step the shutdown ended in one second,
# where GitHub's whole-second step times cannot say which step wrote a line. runner-shutdown.sh
# reads each `##[error]` line by its own time, counts a line of a shared second against every
# failed step whose seconds hold it, and takes one exit-143 line as the end of one step alone:
# never of a failed step when another failed step, or a step after it that ran, holds the line in
# its seconds too, nor when a step starts after the line within the failed step's seconds.

echo "case: a form-1 shutdown in the last second of an earlier failed step stays a failure"
# The shape of job 145045733165's steps 2 and 3, where checkout ran from 12:45:13 to 12:45:15 and
# the next step ran within 12:45:15: here checkout failed on its own error, which names no exit
# code of the step, and the shutdown then ended the step after it, in the second checkout ended
# in. Both concluded `failure`, and the one exit-143 line lies in the seconds of both. The
# checkout's error line counts against it by its own time, though no exit-code line closes it.
jobs_list changes=success "$entry" "$sibling=success" lint=success
checkout_error="The process '/usr/bin/git' failed with exit code 128"
steps_of "$entry" "[$(step 1 'Set up job' success 00 01),$(step 2 'Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1' failure 01 03),$(step 3 'Report ci-ok when this job decides a merge-group run' failure 03 03),$(step 4 'Complete job' success 08 09)]"
annotations "$entry" "$checkout_error" "${shutdown_lines[@]}"
cat > "$work/log.$(id_of "$entry")" <<LOG
2026-12-04T10:00:00.2000000Z Current runner version: '2.338.2'
2026-12-04T10:00:01.0100000Z ##[group]Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1
2026-12-04T10:00:01.0100500Z with:
2026-12-04T10:00:01.0101500Z ##[endgroup]
2026-12-04T10:00:02.5000000Z ##[error]$checkout_error
2026-12-04T10:00:03.2000000Z ##[group]Run ./.github/actions/ci-ok-report
2026-12-04T10:00:03.2000500Z ##[endgroup]
2026-12-04T10:00:03.2100000Z ##[group]Run "\$GITHUB_ACTION_PATH/../../scripts/ci-ok-report.sh"
2026-12-04T10:00:03.2101500Z ##[endgroup]
2026-12-04T10:00:03.5000000Z ##[error]${shutdown_lines[0]}
2026-12-04T10:00:03.5007000Z ##[error]${shutdown_lines[1]}
LOG
run_ci_ok "$failed_shard"
kept_a_failure
# Stated mutation: the checkout's error line taken out of the log and off the check run. The
# exit-143 line still lies in the seconds of both failed steps, and one shutdown ends one step's
# shell, so that line cannot show that the shutdown ended both: still a failure.
grep -v -F -- "$checkout_error" "$work/log.$(id_of "$entry")" > "$work/log.next"
mv "$work/log.next" "$work/log.$(id_of "$entry")"
annotations "$entry" "${shutdown_lines[@]}"
run_ci_ok "$failed_shard"
kept_a_failure "with the checkout's error line taken out"

echo "case: an action's own failure, then the shutdown of an allowed step in the same second, stays a failure"
# The upload step failed on the action's own error, which names no exit code, and the next step,
# allowed to fail, so that GitHub concludes it `success`, started in the same second, and the
# shutdown ended it there. The exit-143 line lies in the seconds of the one step that failed, and
# so does that step's own error line, which no exit-code line closes: it keeps the entry a failure.
jobs_list changes=success "$entry" "$sibling=success" lint=success
upload_error='No files were found with the provided path: dist/. No artifacts will be uploaded.'
steps_of "$entry" "[$(step 1 'Set up job' success 00 01),$(step 2 'Run actions/upload-artifact@043fb46d1a93c77aae656e7c1c64a875d1fc6a0a' failure 01 01),$(step 3 'Report ci-ok when this job decides a merge-group run' success 01 01),$(step 4 'Complete job' success 08 09)]"
annotations "$entry" "$upload_error" "${shutdown_lines[@]}"
cat > "$work/log.$(id_of "$entry")" <<LOG
2026-12-04T10:00:00.2000000Z Current runner version: '2.338.2'
2026-12-04T10:00:01.0100000Z ##[group]Run actions/upload-artifact@043fb46d1a93c77aae656e7c1c64a875d1fc6a0a
2026-12-04T10:00:01.0100500Z with:
2026-12-04T10:00:01.0101000Z   path: dist/
2026-12-04T10:00:01.0101500Z ##[endgroup]
2026-12-04T10:00:01.3000000Z ##[error]$upload_error
2026-12-04T10:00:01.4000000Z ##[group]Run ./.github/actions/ci-ok-report
2026-12-04T10:00:01.4000500Z ##[endgroup]
2026-12-04T10:00:01.4100000Z ##[group]Run "\$GITHUB_ACTION_PATH/../../scripts/ci-ok-report.sh"
2026-12-04T10:00:01.4101500Z ##[endgroup]
2026-12-04T10:00:01.6000000Z ##[error]${shutdown_lines[0]}
2026-12-04T10:00:01.6007000Z ##[error]${shutdown_lines[1]}
LOG
run_ci_ok "$failed_shard"
kept_a_failure

echo "case: a failure of the change, then the shutdown of an allowed step in the same second, stays a failure"
# The same second, with a test step that failed on its exit code before the allowed step the
# shutdown ended: its exit-code line lies in its seconds and counts against it.
jobs_list changes=success "$entry" "$sibling=success" lint=success
steps_of "$entry" "[$(step 1 'Set up job' success 00 01),$(step 2 'Run the tests' failure 01 01),$(step 3 'Report ci-ok when this job decides a merge-group run' success 01 01),$(step 4 'Complete job' success 08 09)]"
annotations "$entry" 'Process completed with exit code 1.' "${shutdown_lines[@]}"
cat > "$work/log.$(id_of "$entry")" <<LOG
2026-12-04T10:00:00.2000000Z Current runner version: '2.338.2'
2026-12-04T10:00:01.0100000Z ##[group]Run bun test
2026-12-04T10:00:01.0100500Z bun test
2026-12-04T10:00:01.0101500Z ##[endgroup]
2026-12-04T10:00:01.1000000Z (fail) the first case
2026-12-04T10:00:01.2000000Z ##[error]Process completed with exit code 1.
2026-12-04T10:00:01.3000000Z ##[group]Run ./.github/actions/ci-ok-report
2026-12-04T10:00:01.3000500Z ##[endgroup]
2026-12-04T10:00:01.3100000Z ##[group]Run "\$GITHUB_ACTION_PATH/../../scripts/ci-ok-report.sh"
2026-12-04T10:00:01.3101500Z ##[endgroup]
2026-12-04T10:00:01.6000000Z ##[error]${shutdown_lines[0]}
2026-12-04T10:00:01.6007000Z ##[error]${shutdown_lines[1]}
LOG
run_ci_ok "$failed_shard"
kept_a_failure

echo "case: an action that failed with no error line, then the shutdown of an allowed step in the same second, stays a failure"
# A JavaScript action whose process exits nonzero with no error command fails with no `##[error]`
# line: actions/runner v2.338.2 (src/Runner.Worker/Handlers/NodeScriptActionHandler.cs,
# RunAsync) marks the step failed and writes a debug line alone. The next step, a script allowed
# to fail, so that GitHub concludes it `success`, started in the same second, and the shutdown
# ended it there. The record says the action failed, and its seconds hold the exit-143 line that
# the later step, which ran, wrote: that line cannot show that the shutdown ended the action, and
# the entry stays a failure.
jobs_list changes=success "$entry" "$sibling=success" lint=success
steps_of "$entry" "[$(step 1 'Set up job' success 00 01),$(step 2 'Run actions/upload-artifact@043fb46d1a93c77aae656e7c1c64a875d1fc6a0a' failure 01 01),$(step 3 'Run ./report-outcome.sh' success 01 01),$(step 4 'Complete job' success 08 09)]"
annotations "$entry" "${shutdown_lines[@]}"
cat > "$work/log.$(id_of "$entry")" <<LOG
2026-12-04T10:00:00.2000000Z Current runner version: '2.338.2'
2026-12-04T10:00:01.0100000Z ##[group]Run actions/upload-artifact@043fb46d1a93c77aae656e7c1c64a875d1fc6a0a
2026-12-04T10:00:01.0100500Z with:
2026-12-04T10:00:01.0101000Z   path: dist/
2026-12-04T10:00:01.0101500Z ##[endgroup]
2026-12-04T10:00:01.4000000Z ##[group]Run ./report-outcome.sh
2026-12-04T10:00:01.4000500Z ./report-outcome.sh
2026-12-04T10:00:01.4001000Z shell: /usr/bin/bash -e {0}
2026-12-04T10:00:01.4001500Z ##[endgroup]
2026-12-04T10:00:01.6000000Z ##[error]${shutdown_lines[0]}
2026-12-04T10:00:01.6007000Z ##[error]${shutdown_lines[1]}
LOG
run_ci_ok "$failed_shard"
kept_a_failure
# Control: the failed step a script, and the later step `skipped`, as GitHub concludes a step
# that never started, its lines out of the log. No step that ran after the failed one holds the
# exit-143 line in its seconds, so the line is the failed step's own, and the entry reads as
# cancelled.
steps_of "$entry" "[$(step 1 'Set up job' success 00 01),$(step 2 'Run bun test' failure 01 01),$(step 3 'Run ./report-outcome.sh' skipped 01 01),$(step 4 'Complete job' success 08 09)]"
cat > "$work/log.$(id_of "$entry")" <<LOG
2026-12-04T10:00:00.2000000Z Current runner version: '2.338.2'
2026-12-04T10:00:01.0100000Z ##[group]Run bun test
2026-12-04T10:00:01.0100500Z bun test
2026-12-04T10:00:01.0101500Z ##[endgroup]
2026-12-04T10:00:01.6000000Z ##[error]${shutdown_lines[0]}
2026-12-04T10:00:01.6007000Z ##[error]${shutdown_lines[1]}
LOG
run_ci_ok "$failed_shard"
check "with the later step skipped and the failed step a script, it reads as cancelled (control)" \
  "$(contains "$out" '^shard (x86-64-1): cancelled$')"

# The record of the next two cases: an allowed step, then an action that failed with no error
# line, in one second, after which the post step of the checkout ran. Its numbers prove the post
# steps (normal steps 1 to 4, post step 8, "Complete job" 9).
silent_steps="[$(step 1 'Set up job' success 00 00),$(step 2 'Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1' success 00 01),$(step 3 'Run ./tool.sh' success 01 01),$(step 4 'Run actions/upload-artifact@043fb46d1a93c77aae656e7c1c64a875d1fc6a0a' failure 01 01),$(step 8 'Post Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1' success 01 01),$(step 9 'Complete job' success 01 01)]"

echo "case: an allowed step's own exit 143, then an action that failed with no error line, then the shutdown, stays a failure"
# The allowed step ended on exit code 143 of its own, a TERM its own command sent, say, and GitHub
# concluded it `success`; the action after it failed with no `##[error]` line (the runner's
# RunAsync, as above); and the shutdown came during cleanup, after the post step started. The
# exit-143 line lies in the seconds of the failed action and of no other failed or later step,
# but the action's `##[group]Run` line follows it there, and step starts stand between it and the
# shutdown message: nothing shows that the shutdown came before the action failed.
jobs_list changes=success "$entry" "$sibling=success" lint=success
steps_of "$entry" "$silent_steps"
annotations "$entry" "${shutdown_lines[1]}" "${shutdown_lines[0]}"
cat > "$work/log.$(id_of "$entry")" <<LOG
2026-12-04T10:00:00.2000000Z Current runner version: '2.338.2'
2026-12-04T10:00:00.5000000Z ##[group]Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1
2026-12-04T10:00:00.5000500Z ##[endgroup]
2026-12-04T10:00:01.1000000Z ##[group]Run ./tool.sh
2026-12-04T10:00:01.1000500Z ##[endgroup]
2026-12-04T10:00:01.2000000Z ##[error]${shutdown_lines[1]}
2026-12-04T10:00:01.3000000Z ##[group]Run actions/upload-artifact@043fb46d1a93c77aae656e7c1c64a875d1fc6a0a
2026-12-04T10:00:01.3000500Z with:
2026-12-04T10:00:01.3001000Z   path: dist/
2026-12-04T10:00:01.3001500Z ##[endgroup]
2026-12-04T10:00:01.6000000Z Post job cleanup.
2026-12-04T10:00:01.7000000Z ##[error]${shutdown_lines[0]}
2026-12-04T10:00:01.8000000Z Cleaning up orphan processes
LOG
run_ci_ok "$failed_shard"
kept_a_failure

echo "case: a shutdown message beside an allowed step's exit 143, then an action that failed with no error line, stays a failure"
# The same record, the shutdown message now just before the allowed step's exit-143 line, so the
# signal came before the action started. The action failed after the signal with no line of its
# own, and nothing shows that it failed of the signal: its `##[group]Run` line follows the
# exit-143 line within its seconds.
jobs_list changes=success "$entry" "$sibling=success" lint=success
steps_of "$entry" "$silent_steps"
annotations "$entry" "${shutdown_lines[@]}"
cat > "$work/log.$(id_of "$entry")" <<LOG
2026-12-04T10:00:00.2000000Z Current runner version: '2.338.2'
2026-12-04T10:00:00.5000000Z ##[group]Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1
2026-12-04T10:00:00.5000500Z ##[endgroup]
2026-12-04T10:00:01.1000000Z ##[group]Run ./tool.sh
2026-12-04T10:00:01.1000500Z ##[endgroup]
2026-12-04T10:00:01.1500000Z ##[error]${shutdown_lines[0]}
2026-12-04T10:00:01.2000000Z ##[error]${shutdown_lines[1]}
2026-12-04T10:00:01.3000000Z ##[group]Run actions/upload-artifact@043fb46d1a93c77aae656e7c1c64a875d1fc6a0a
2026-12-04T10:00:01.3000500Z with:
2026-12-04T10:00:01.3001000Z   path: dist/
2026-12-04T10:00:01.3001500Z ##[endgroup]
2026-12-04T10:00:01.6000000Z Post job cleanup.
2026-12-04T10:00:01.8000000Z Cleaning up orphan processes
LOG
run_ci_ok "$failed_shard"
kept_a_failure

echo "case: an action that failed with no error line, then a later step with no end time, stays a failure"
# The record lists the step after the failed action `in_progress`, with no `completed_at`, as
# GitHub lists a step it never heard end, and that step's lines hold form 1's two. A step with no
# time of its end is no evidence that it did not write the exit-143 line, so it counts as holding
# it, and the entry stays a failure.
jobs_list changes=success "$entry" "$sibling=success" lint=success
steps_of "$entry" "[$(step 1 'Set up job' success 00 00),$(step 2 'Run actions/upload-artifact@043fb46d1a93c77aae656e7c1c64a875d1fc6a0a' failure 01 01),$(step 3 'Run ./report-outcome.sh' success 01 01 | jq -c '.status = "in_progress" | .conclusion = null | .completed_at = null')]"
annotations "$entry" "${shutdown_lines[@]}"
cat > "$work/log.$(id_of "$entry")" <<LOG
2026-12-04T10:00:00.2000000Z Current runner version: '2.338.2'
2026-12-04T10:00:01.0100000Z ##[group]Run actions/upload-artifact@043fb46d1a93c77aae656e7c1c64a875d1fc6a0a
2026-12-04T10:00:01.0100500Z with:
2026-12-04T10:00:01.0101000Z   path: dist/
2026-12-04T10:00:01.0101500Z ##[endgroup]
2026-12-04T10:00:01.4000000Z ##[group]Run ./report-outcome.sh
2026-12-04T10:00:01.4001500Z ##[endgroup]
2026-12-04T10:00:01.6000000Z ##[error]${shutdown_lines[0]}
2026-12-04T10:00:01.6007000Z ##[error]${shutdown_lines[1]}
LOG
run_ci_ok "$failed_shard"
kept_a_failure

echo "case: a composite step whose own action failed before the shutdown ended its next part stays a failure"
# One step of the record, a composite action, ran an upload that failed on the action's own error
# and then, under `if: always()`, a script the shutdown ended. GitHub records one step, concluded
# `failure`, and its log holds a `##[group]Run` line for the composite and one for each nested
# part, as the ci-ok-report action's log does above. The upload's error line, which no exit-code
# line closes, lies in the step's seconds and keeps the entry a failure.
jobs_list changes=success "$entry" "$sibling=success" lint=success
steps_of "$entry" "[$(step 1 'Set up job' success 00 01),$(step 2 'Run ./.github/actions/upload-and-report' failure 01 03),$(step 3 'Complete job' success 08 09)]"
annotations "$entry" "$upload_error" "${shutdown_lines[@]}"
cat > "$work/log.$(id_of "$entry")" <<LOG
2026-12-04T10:00:00.2000000Z Current runner version: '2.338.2'
2026-12-04T10:00:01.0100000Z ##[group]Run ./.github/actions/upload-and-report
2026-12-04T10:00:01.0100500Z ##[endgroup]
2026-12-04T10:00:01.0200000Z ##[group]Run actions/upload-artifact@043fb46d1a93c77aae656e7c1c64a875d1fc6a0a
2026-12-04T10:00:01.0200500Z with:
2026-12-04T10:00:01.0201000Z   path: dist/
2026-12-04T10:00:01.0201500Z ##[endgroup]
2026-12-04T10:00:01.9000000Z ##[error]$upload_error
2026-12-04T10:00:02.1000000Z ##[group]Run "\$GITHUB_ACTION_PATH/report.sh"
2026-12-04T10:00:02.1001500Z ##[endgroup]
2026-12-04T10:00:02.6000000Z ##[error]${shutdown_lines[0]}
2026-12-04T10:00:02.6007000Z ##[error]${shutdown_lines[1]}
LOG
run_ci_ok "$failed_shard"
kept_a_failure

echo "case: an allowed step's exit code in the one second of the step the shutdown ended stays a failure"
# A step allowed to fail ended on exit code 1, so that GitHub concludes it `success`, and the next
# step started in the same second, and the shutdown ended it there: both steps' times are that
# one second. The exit-code line lies in the seconds of the step that failed and counts against
# it, so the entry stays a failure, though here the shutdown alone failed it. A step that wrote no
# error line, then one composite step whose nested part failed on exit code 1 before the shutdown
# ended its next part, gives the same record and the same lines in the same seconds, and is a
# failure of the change. Whole seconds cannot tell the two apart, so the reading keeps both
# failures (runner-shutdown.sh's header says this cost) and recovers neither as a lost runner.
jobs_list changes=success "$entry" "$sibling=success" lint=success
steps_of "$entry" "[$(step 1 'Set up job' success 00 01),$(step 2 'Install from a corrupted payload' success 01 01),$(step 3 'Run the tests' failure 01 01),$(step 4 'Complete job' success 08 09)]"
annotations "$entry" 'Process completed with exit code 1.' "${shutdown_lines[@]}"
cat > "$work/log.$(id_of "$entry")" <<LOG
2026-12-04T10:00:00.2000000Z Current runner version: '2.338.2'
2026-12-04T10:00:01.1000000Z ##[group]Run ./install.sh --payload corrupted
2026-12-04T10:00:01.1000500Z ##[endgroup]
2026-12-04T10:00:01.2000000Z ##[error]Process completed with exit code 1.
2026-12-04T10:00:01.3000000Z ##[group]Run bun test
2026-12-04T10:00:01.3000500Z ##[endgroup]
2026-12-04T10:00:01.4000000Z ##[error]${shutdown_lines[0]}
2026-12-04T10:00:01.5000000Z ##[error]${shutdown_lines[1]}
LOG
run_ci_ok "$failed_shard"
kept_a_failure
# Control, the genuine failure: the same lines at the same times, with step 2 concluded `failure`.
steps_of "$entry" "[$(step 1 'Set up job' success 00 01),$(step 2 'Install from a corrupted payload' failure 01 01),$(step 3 'Run the tests' failure 01 01),$(step 4 'Complete job' success 08 09)]"
run_ci_ok "$failed_shard"
kept_a_failure "with the earlier step concluded failure (control)"
# Control, the allowed failure clearly earlier: as a stated mutation of its times, step 2 ran in
# the second before, its two lines at 10:00:00.1 and 10:00:00.2. The failed step's second holds
# form 1's two lines alone, and the entry reads as cancelled.
steps_of "$entry" "[$(step 1 'Set up job' success 00 01),$(step 2 'Install from a corrupted payload' success 00 00),$(step 3 'Run the tests' failure 01 01),$(step 4 'Complete job' success 08 09)]"
cat > "$work/log.$(id_of "$entry")" <<LOG
2026-12-04T10:00:00.0500000Z Current runner version: '2.338.2'
2026-12-04T10:00:00.1000000Z ##[group]Run ./install.sh --payload corrupted
2026-12-04T10:00:00.1000500Z ##[endgroup]
2026-12-04T10:00:00.2000000Z ##[error]Process completed with exit code 1.
2026-12-04T10:00:01.3000000Z ##[group]Run bun test
2026-12-04T10:00:01.3000500Z ##[endgroup]
2026-12-04T10:00:01.4000000Z ##[error]${shutdown_lines[0]}
2026-12-04T10:00:01.5000000Z ##[error]${shutdown_lines[1]}
LOG
run_ci_ok "$failed_shard"
check "with the allowed failure a second earlier, it reads as cancelled (control)" \
  "$(contains "$out" '^shard (x86-64-1): cancelled$')"

echo "case: a step time jq cannot read leaves the failure standing, with a warning"
# A record GitHub does not give, as a stated mutation: the shut-down entry of the first form-1
# case above, its failed step's completed_at carrying a fraction of a second, which jq's
# fromdateiso8601 refuses. jq -e answers 1 for a job that is not form 1 and fails with another
# status on a record it cannot read: a reading that did not happen decides nothing, and says so.
jobs_list changes=success "$entry" "$sibling=success" lint=success
steps_of "$entry" "[$(step 1 'Set up job' success 00 01),$(step 2 'Run the tests' failure 01 05.5),$(step 3 'Complete job' success 08 09)]"
annotations "$entry" "${shutdown_lines[@]}"
shutdown_log "$entry"
run_ci_ok "$failed_shard"
kept_a_failure
check "warns that it could not read the job as form 1 needs" \
  "$(contains "$out" "::warning::runner-shutdown.sh could not read the steps and log of job $(id_of "$entry") as form 1 needs")"

echo "case: an entry whose continue-on-error steps failed on purpose, then the shutdown"
# Reading the failed steps, not the exit codes of the annotations, tells this job's shutdown from
# the failures it means.
# The tool-fallback job (.github/workflows/ci-job-tool-fallback.yaml, before its proof became a
# target) drove tool installs against a corrupted payload or a held-down host, and the installs it
# meant to fail carried `continue-on-error: true`, their outcomes read by report steps after them;
# GitHub files `Process completed with exit code 1.` on the check run of such a step and concludes
# the step `success`. This is that job as GitHub recorded it on run 43168566331 (job
# 131016374047: it ended `success` with 50 failure annotations, 23 of them that line, and no step
# `failure`), with these stated mutations: it is named shard (x86-64-1); it and its last run step,
# 99 "Report ci-ok when this job decides a merge-group run", concluded `failure`; form 1's two
# annotations are added to its 50; and form 1's two lines end that step's segment of its log,
# inside that step's second. The shutdown is read as the shutdown it is, so the error names it and
# its remedy rather than sending the author to the job's log.
fixture_job 131016374047 '.name = "shard (x86-64-1)" | .conclusion = "failure"
  | .steps |= map(if .number == 99 then .conclusion = "failure" else . end)'
jq --arg shutdown "${shutdown_lines[0]}" --arg exit "${shutdown_lines[1]}" \
  '. + [{annotation_level: "failure", message: $shutdown}, {annotation_level: "failure", message: $exit}]' \
  "$fixtures/annotations-131016374047.json" > "$work/annotations.131016374047"
last_line=$(grep -n -m 1 -F 'tool-fallback ended success on a pull_request run' "$fixtures/job-131016374047.log" | cut -d: -f1 || true)
awk -v at="$last_line" -v shutdown="${shutdown_lines[0]}" -v exit_line="${shutdown_lines[1]}" \
  '{ print } NR == at { print "2026-11-12T06:35:04.2600000Z ##[error]" shutdown; print "2026-11-12T06:35:04.2601000Z ##[error]" exit_line }' \
  "$fixtures/job-131016374047.log" > "$work/log.131016374047"
run_ci_ok "$failed_shard"
check "the stated mutation found the step's last line" "$(is "$([ -n "$last_line" ] && echo found)" found)"
check "fails" "$(is "$status" 1)"
check "reads it as cancelled" "$(contains "$out" '^shard (x86-64-1): cancelled$')"
check "and does not send the author to the job's log" \
  "$(is "$(contains "$out" 'this one failed: its log says what broke')" false)"
# Stated mutation: the record without its step 199, "Complete job". The step numbers then prove
# no step after step 99 to be a post step, so post steps 193 to 197, which ran in 06:35:04, the
# second of the exit-143 line, count as steps that could have written it: still a failure.
jq 'map(.steps |= map(select(.number != 199)))' "$work/jobs" > "$work/jobs.next"
mv "$work/jobs.next" "$work/jobs"
run_ci_ok "$failed_shard"
kept_a_failure "with step 199 out of the record"

echo "case: ci-ok.sh reads the jobs of the run's latest attempt"
# The jobs route lists the latest attempt's jobs (filter=latest), so a job of the same name that an
# earlier attempt ran is no job of this verdict: the entry failed of itself.
jobs_list changes=success "$entry" "$sibling=success" lint=success
run_ci_ok "$failed_shard"
check "fails" "$(is "$status" 1)"
check "keeps it a failure" "$(contains "$out" '^shard (x86-64-1): failure$')"
check "having read the latest attempt's jobs" "$(is "$(calls 'jobs?filter=latest&per_page=30')" 1)"

echo "case: lost runner form 2 reads as cancelled"
# Job 143030674554, `dispatch-browser / shard (3)` of a merge-group run, whose runner was shut
# down while it started its containers, as GitHub recorded it: conclusion `failure`, step
# "Initialize containers" `cancelled` and no step `failure`; one failure annotation, "The
# operation was canceled."; and a log whose last error lines are the runner's shutdown message
# and that cancel, with no exit-code line. Stated mutation: it is named shard (x86-64-3), an entry
# of shard, which starts its service containers the same way.
fixture_job 143030674554 '.name = "shard (x86-64-3)"'
run_ci_ok "$failed_shard" merge_group
check "fails, since a job that did not succeed fails whichever it is" "$(is "$status" 1)"
check "reads the entry as cancelled" "$(contains "$out" '^shard (x86-64-3): cancelled$')"
check "says a runner shutdown cut it off" "$(contains "$out" 'a runner shutdown cut this one off')"
check "having read the job's log" "$(is "$(calls 'actions/jobs/143030674554/logs')" 1)"
# Stated mutation: step 2, "Initialize containers", concluded `failure`.
fixture_job 143030674554 '.name = "shard (x86-64-3)" | .steps |= map(if .number == 2 then .conclusion = "failure" else . end)'
run_ci_ok "$failed_shard" merge_group
check "with one step failure it stays a failure" "$(contains "$out" '^shard (x86-64-3): failure$')"
# Stated mutation: the shutdown line taken out of the log.
fixture_job 143030674554 '.name = "shard (x86-64-3)"'
grep -v -F 'The runner has received a shutdown signal' "$fixtures/job-143030674554.log" > "$work/log.143030674554"
run_ci_ok "$failed_shard" merge_group
check "with a log that holds no shutdown line it stays a failure" "$(contains "$out" '^shard (x86-64-3): failure$')"
# GitHub refuses the log at every attempt: a read that did not happen is no evidence.
fixture_job 143030674554 '.name = "shard (x86-64-3)"'
touch "$work/log.143030674554.refused"
run_ci_ok "$failed_shard" merge_group
check "with a log GitHub refused at every attempt it stays a failure" "$(contains "$out" '^shard (x86-64-3): failure$')"
check "and warns that the log could not be read" \
  "$(contains "$out" '::warning::GitHub refused the log of job 143030674554 at every attempt gh-read.sh made')"

echo "case: lost runner form 3 reads as cancelled"
# Job 140956701409, `daemon-go / daemon-go-race (leg 4)` of a merge-group run, whose runner the
# service stopped hearing from, as GitHub recorded it: conclusion `failure` and no step listed,
# one failure annotation that starts "The hosted runner lost communication with the server.",
# and a logs read that answered 404 (BlobNotFound). Stated mutation: it is named shard
# (x86-64-4), an entry of shard, which runs the race lane's Go tests now. Form 3 reads no log, so
# the 404 refuses nothing.
fixture_job 140956701409 '.name = "shard (x86-64-4)"'
run_ci_ok "$failed_shard" merge_group
check "fails, since a job that did not succeed fails whichever it is" "$(is "$status" 1)"
check "reads the entry as cancelled" "$(contains "$out" '^shard (x86-64-4): cancelled$')"
check "says a runner shutdown cut it off" "$(contains "$out" 'a runner shutdown cut this one off')"
check "having read no log" "$(is "$(calls '/logs')" 0)"
# Stated mutation: the record lists the step the runner was lost in, `in_progress` with no
# conclusion, as a fresh record shows it (docs/testing.md, "A CI job that failed with no log at
# all").
set_up='{"number": 1, "name": "Set up job", "status": "completed", "conclusion": "success", "started_at": "2026-11-28T11:01:26Z", "completed_at": "2026-11-28T11:01:28Z"}'
fixture_job 140956701409 ".name = \"shard (x86-64-4)\" | .steps = [$set_up, {number: 2, name: \"Run go test -race\", status: \"in_progress\", conclusion: null, started_at: \"2026-11-28T11:01:28Z\", completed_at: null}]"
run_ci_ok "$failed_shard" merge_group
check "with a step in_progress and no conclusion it reads as cancelled too" \
  "$(contains "$out" '^shard (x86-64-4): cancelled$')"
# Stated mutation: the record lists one step that concluded `failure`.
fixture_job 140956701409 ".name = \"shard (x86-64-4)\" | .steps = [$set_up, {number: 2, name: \"Run go test -race\", status: \"completed\", conclusion: \"failure\", started_at: \"2026-11-28T11:01:28Z\", completed_at: \"2026-11-28T11:46:20Z\"}]"
run_ci_ok "$failed_shard" merge_group
check "with one step failure it stays a failure" "$(contains "$out" '^shard (x86-64-4): failure$')"
# Stated mutation: keep the empty steps list, but replace the lost-communication annotation.
fixture_job 140956701409 '.name = "shard (x86-64-4)"'
annotations 'shard (x86-64-4)' 'The operation was canceled.'
run_ci_ok "$failed_shard" merge_group
check "with empty steps and a different annotation it stays a failure" \
  "$(contains "$out" '^shard (x86-64-4): failure$')"

# Each matrix job of the real ci.yaml is judged by its entries. Each case below takes the classes
# ci-ok-classes.sh reads off ci.yaml and one matrix's entries, named as GitHub names their check
# runs (a stated mutation for each entry name, the plan's entries being the run's own).
# run_real_classes <matrix> <its result>: ci-ok.sh over a pull request's NEEDS in which every job
# ci-ok-classes.sh says runs on every change succeeded but the matrix, which ended with the result
# given.
real_classes=$("$script_dir/ci-ok-classes.sh" "$script_dir/../workflows/ci.yaml")
run_real_classes() {
  local needs_json
  needs_json=$(jq -c --arg matrix "$1" --arg result "$2" \
    '[.always_run[] | {key: ., value: {result: (if . == $matrix then $result else "success" end), outputs: {}}}] | from_entries' \
    <<<"$real_classes")
  run_ci_ok "$needs_json" pull_request "$(jq -c .always_run <<<"$real_classes")"
}
# real_jobs <job>[=<conclusion>]...: this run's jobs, every job of ci.yaml's always-run list but the
# matrix's succeeded and listed under its own name, and the entries given.
real_jobs() {
  local matrix=$1
  shift
  # shellcheck disable=SC2046 # one word per job id, none holding a space
  jobs_list $(jq -r --arg matrix "$matrix" '.always_run[] | select(. != $matrix) | "\(.)=success"' <<<"$real_classes") "$@"
}

for spec in 'shard:x86-64-1:arm64-1' 'browser:alone:visual' 'lint:lint:'; do
  IFS=: read -r matrix first second <<<"$spec"
  first="$matrix ($first)"
  others=()
  [ -z "$second" ] || others=("$matrix ($second)=success")
  echo "case: a failing entry of $matrix fails ci-ok, named by its entry"
  real_jobs "$matrix" "$first" "${others[@]}"
  annotations "$first" 'Process completed with exit code 1.'
  run_real_classes "$matrix" failure
  check "fails" "$(is "$status" 1)"
  check "names $first's failure" \
    "$(contains "$out" "^::error::$first ended failure; every job runs on every run, so ci-ok passes only when it succeeded, and this one failed: its log says what broke\$")"
  check "and no other job or entry" "$(is "$(grep -c '^::error::' <<<"$out")" 1)"

  echo "case: an entry of $matrix the platform killed reads as a runner shutdown of that entry"
  real_jobs "$matrix" "$first" "${others[@]}"
  annotations "$first" "${shutdown_lines[@]}"
  shutdown_log "$first"
  run_real_classes "$matrix" failure
  check "fails" "$(is "$status" 1)"
  check "reads $first as cancelled" "$(contains "$out" "^$first: cancelled\$")"
  check "says a runner shutdown cut it off" "$(contains "$out" 'a runner shutdown cut this one off')"

  echo "case: control, every entry of $matrix passed"
  real_jobs "$matrix" "$first=success" "${others[@]}"
  run_real_classes "$matrix" success
  check "passes" "$(is "$status" 0)"
done

# The replacement cases. Each is a merge-group run on which a job was cancelled from outside its
# run, or ended by a lost runner, and the lines are those ci-ok-replace.sh's last `wait` leaves for
# the state the case names (rows WK1 to WK22 of
# .github/ci-notes/ci-job-ci-ok.md#the-work-and-its-states); ids from 4711 up are replacement runs.
# Each case that ran on a selected job of the router before this one runs on an entry of a matrix
# job now, a stated mutation: shard (x86-64-1), cancelled from outside (CL7), beside shard
# (arm64-1), which succeeded.
pass_line='changes, shard and lint succeeded'
lost_shard=$(needs changes=success shard=cancelled lint=success)
lost_entry() { jobs_list changes=success "$entry=cancelled" "$sibling=success" lint=success; }

echo "case: a replaced job takes the replacement's result"
# The entry's replacement run 4711 completed with every owed job ended (WK12): its line says
# `shard (x86-64-1) replaced <conclusion> 4711`.
lost_entry
run_ci_ok "$lost_shard" merge_group
check "with no replacements file it fails" "$(is "$status" 1)"
check "and calls the entry cut off" \
  "$(contains "$out" '^::error::shard (x86-64-1) ended cancelled; every job runs on every run, .*a cancellation here is the job cut off')"
replacements
run_ci_ok "$lost_shard" merge_group
check "with an empty replacements file it fails" "$(is "$status" 1)"
check "and still calls the entry cut off" \
  "$(contains "$out" '^::error::shard (x86-64-1) ended cancelled; every job runs on every run, .*a cancellation here is the job cut off')"
replacements 'shard (x86-64-1)|replaced|success|4711'
run_ci_ok "$lost_shard" merge_group
check "passes on the replacement's success" "$(is "$status" 0)"
check "prints the entry's result as replacement run 4711's" \
  "$(has_line "$out" 'shard (x86-64-1): success (the result of replacement run 4711)')"
check "and its sibling's at its own conclusion" "$(has_line "$out" 'shard (arm64-1): success')"
check "reports no error" "$(is "$(contains "$out" '::error::')" false)"
for conclusion in failure cancelled; do
  replacements "shard (x86-64-1)|replaced|$conclusion|4711"
  run_ci_ok "$lost_shard" merge_group
  check "a replacement whose entry ended $conclusion fails" "$(is "$status" 1)"
  check "and prints the entry $conclusion" \
    "$(has_line "$out" "shard (x86-64-1): $conclusion (the result of replacement run 4711)")"
  check "and names the entry's $conclusion" "$(contains "$out" "^::error::shard (x86-64-1) ended $conclusion; every job runs on every run")"
done

echo "case: a replaced changes takes the replacement's outputs"
# changes was cancelled from outside (WK20): the run before has no outputs of it, and every job
# that needs it skipped, listed under its own name, no entry of shard or lint made. Its
# replacement run 4712 completed, its changes planned the entries of shard and lint
# (REPLACED_CHANGES), and every judged job is owed, so each has a line: shard by the
# replacement's entries, which stand for a matrix the run before listed under its own name (WK12),
# and lint by its own name.
jobs_list changes=cancelled shard=skipped lint=skipped
lost_changes=$(needs changes=cancelled shard=skipped lint=skipped)
plan='{"shard": "[{\"entry\": \"x86-64-1\"}, {\"entry\": \"arm64-1\"}]", "lint": "[{\"entry\": \"lint\"}]"}'
# replaced_lines <shard entries' conclusion>: the line of every judged job, shard's entries ending
# as given.
replaced_lines() {
  replacements 'changes|replaced|success|4712' "shard (x86-64-1)|replaced|$1|4712" "shard (arm64-1)|replaced|$1|4712" \
    'lint|replaced|success|4712'
}
run_ci_ok "$lost_changes" merge_group
check "with no replacement files it fails" "$(is "$status" 1)"
check "and names changes' cancel" "$(contains "$out" '^::error::changes ended cancelled; every job runs on every run')"
replaced_changes success "$plan"
replaced_lines success
run_ci_ok "$lost_changes" merge_group
check "passes on the replacement's results" "$(is "$status" 0)"
check "prints changes' result as replacement run 4712's" "$(has_line "$out" 'changes: success (the result of replacement run 4712)')"
check "judges shard by the replacement's entries" \
  "$(has_line "$out" 'shard: success (the result of replacement run 4712)')"
# On this router every job runs on every run, so a job the replacement skipped fails whatever
# changes' outputs say.
replaced_changes success "$plan"
replaced_lines skipped
run_ci_ok "$lost_changes" merge_group
check "a job whose replacement entries all skipped fails" "$(is "$status" 1)"
check "and is named, every job running on every run" \
  "$(contains "$out" '^::error::shard ended skipped; every job runs on every run')"
# The same lines with no REPLACED_CHANGES: changes' line says replaced, and nothing gives the
# replacement's plan.
replaced_lines success
run_ci_ok "$lost_changes" merge_group
check "with no replaced-changes file, a replaced changes is no pass" "$(is "$status" 1)"
check "and the error says its plan is unknown" \
  "$(has_line "$out" '::error::changes takes its result from replacement run 4712, and no replaced-changes.json gives that run'"'"'s outputs, so the replacement'"'"'s plan is unknown and changes is no pass')"
mkdir -p "$work/runner-temp/ci-ok-replace"
echo '{"result": "success"}' > "$work/runner-temp/ci-ok-replace/replaced-changes.json"
replaced_lines success
run_ci_ok "$lost_changes" merge_group
check "a replaced-changes file with no outputs fails the verdict" "$(is "$status" 1)"
check "and names the file" \
  "$(contains "$out" '^::error::.*/ci-ok-replace/replaced-changes.json is not one JSON object of the replaced changes')"

# The cases of a work of two jobs: shard (x86-64-1) cancelled from outside (CL7), and
# browser-report, which needs shard and ran after it under !cancelled(), failed on the entry it
# lost; the work owes it through its needs:, so it is a lost job of the entry's work (stated
# mutations of the run before the router's wait-in-place producers and consumers ran on).
upstream_always='["changes", "shard", "lint", "browser-report"]'
upstream_jobs() { jobs_list changes=success "$entry=cancelled" "$sibling=success" lint=success browser-report; }
upstream_needs=$(needs changes=success shard=cancelled lint=success browser-report=failure)

echo "case: an upstream outside cancel that recovers"
# The replacement run 4713 ran the entry and browser-report, and each succeeded (WK12).
upstream_jobs
run_ci_ok "$upstream_needs" merge_group "$upstream_always"
check "with no replacements file it fails" "$(is "$status" 1)"
check "and calls the entry cut off" \
  "$(contains "$out" '^::error::shard (x86-64-1) ended cancelled; every job runs on every run, .*a cancellation here is the job cut off')"
check "and keeps browser-report a failure" "$(has_line "$out" 'browser-report: failure')"
replacements 'shard (x86-64-1)|replaced|success|4713' 'browser-report|replaced|success|4713'
run_ci_ok "$upstream_needs" merge_group "$upstream_always"
check "passes on the replacement's results" "$(is "$status" 0)"
check "prints the entry as replacement run 4713's success" \
  "$(has_line "$out" 'shard (x86-64-1): success (the result of replacement run 4713)')"
check "and browser-report" "$(has_line "$out" 'browser-report: success (the result of replacement run 4713)')"
check "reports no error" "$(is "$(contains "$out" '::error::')" false)"

echo "case: two cancels then a success"
# The entry was cancelled from outside in the merge-group run and again in replacement run 4716,
# and both times browser-report failed after it; attempt 2 is run 4717 (WK14). While 4717 runs the
# lines say `replacing 4717`, and once it completed with every job passing, `replaced`.
upstream_jobs
replacements 'shard (x86-64-1)|replacing|4717' 'browser-report|replacing|4717'
run_ci_ok "$upstream_needs" merge_group "$upstream_always"
check "while replacement 2 runs it fails" "$(is "$status" 1)"
check "and names replacement 2 as not completed" \
  "$(has_line "$out" '::error::shard (x86-64-1) had not ended when this verdict was reached: its replacement run 4717 had not completed; a job that did not complete never counts as a pass')"
replacements 'shard (x86-64-1)|replaced|success|4717' 'browser-report|replaced|success|4717'
run_ci_ok "$upstream_needs" merge_group "$upstream_always"
check "passes once replacement 2 succeeded" "$(is "$status" 0)"
check "taking the entry's result from replacement 2" \
  "$(has_line "$out" 'shard (x86-64-1): success (the result of replacement run 4717)')"
check "and browser-report's" "$(has_line "$out" 'browser-report: success (the result of replacement run 4717)')"

echo "case: the third cancel fails and names it"
# The entry was cancelled from outside a third time, in attempt 2 (WK15).
upstream_jobs
third='the third cancel from outside of shard (x86-64-1) in this group'
replacements "shard (x86-64-1)|no-replacement|$third" "browser-report|no-replacement|$third"
run_ci_ok "$upstream_needs" merge_group "$upstream_always"
check "fails" "$(is "$status" 1)"
check "names the third cancel for the entry" \
  "$(has_line "$out" "::error::shard (x86-64-1) is a failure of this group, and no replacement run will judge it: $third")"
check "and for browser-report" \
  "$(has_line "$out" "::error::browser-report is a failure of this group, and no replacement run will judge it: $third")"
check "prints no pass line" "$(is "$(contains "$out" 'succeeded$')" false)"

# The cases of a matrix whose entries a replacement ran: browser (alone) lost its runner (form 2,
# job 143030674554 as GitHub recorded it, named browser (alone), a stated mutation), and its
# siblings succeeded. Replacement run 4714 ran the four entries, every one owed, and the lines name
# each entry by its own name.
browser_always='["changes", "browser", "browser-report"]'
browser_needs=$(needs changes=success browser=failure browser-report=success)
browser_entries=('browser (alone)' 'browser (multiprocess)' 'browser (embedder)' 'browser (visual)')
browser_jobs() {
  fixture_job 143030674554 "${1:-.}"' | .name = "browser (alone)"'
  also_listed changes=success 'browser (multiprocess)=success' 'browser (embedder)=success' \
    'browser (visual)=success' browser-report=success
}
# browser_lines [<entry>=<state and fields>]...: sets entry_lines, a line for each entry,
# `replaced success 4714` unless given, the given one's fields separated by `|`.
browser_lines() {
  local one spec state
  entry_lines=()
  for one in "${browser_entries[@]}"; do
    state='replaced|success|4714'
    for spec in "$@"; do [ "${spec%%=*}" != "$one" ] || state=${spec#*=}; done
    entry_lines+=("$one|$state")
  done
}

echo "case: a replaced matrix judges each entry the replacement ran"
browser_jobs
run_ci_ok "$browser_needs" merge_group "$browser_always"
check "with no replacements file it fails, reading the lost runner" "$(has_line "$out" 'browser (alone): cancelled')"
browser_lines
replacements "${entry_lines[@]}"
run_ci_ok "$browser_needs" merge_group "$browser_always"
check "passes when every entry of the replacement succeeded" "$(is "$status" 0)"
check "prints the lost entry's result as replacement run 4714's" \
  "$(has_line "$out" 'browser (alone): success (the result of replacement run 4714)')"
check "and gives none of its entries' lines to browser-report, whose name starts with the matrix's" \
  "$(has_line "$out" 'browser-report: success')"
browser_lines 'browser (multiprocess)=replaced|skipped|4714'
replacements "${entry_lines[@]}"
run_ci_ok "$browser_needs" merge_group "$browser_always"
check "a skipped entry counts as GitHub counts it" "$(is "$status" 0)"
browser_lines 'browser (embedder)=replaced|failure|4714'
replacements "${entry_lines[@]}"
run_ci_ok "$browser_needs" merge_group "$browser_always"
check "a failed entry fails the matrix" "$(is "$status" 1)"
check "and names the entry's failure" "$(contains "$out" '^::error::browser (embedder) ended failure; every job runs on every run')"
browser_lines 'browser (embedder)=replaced|cancelled|4714'
replacements "${entry_lines[@]}"
run_ci_ok "$browser_needs" merge_group "$browser_always"
check "a cancelled entry fails the matrix as cancelled" \
  "$(has_line "$out" 'browser (embedder): cancelled (the result of replacement run 4714)')"
check "with status 1" "$(is "$status" 1)"
browser_lines 'browser (embedder)=no-replacement|replacement run 4714 did not run browser (embedder)'
replacements "${entry_lines[@]}"
run_ci_ok "$browser_needs" merge_group "$browser_always"
check "an entry the replacement did not run fails the matrix beside three that succeeded" "$(is "$status" 1)"
check "and names it" \
  "$(has_line "$out" '::error::browser (embedder) is a failure of this group, and no replacement run will judge it: replacement run 4714 did not run browser (embedder)')"
browser_lines 'browser (embedder)=replacing|4714'
replacements "${entry_lines[@]}"
run_ci_ok "$browser_needs" merge_group "$browser_always"
check "an entry still replacing beside three replaced entries keeps the matrix unfinished" "$(is "$status" 1)"
check "and names the replacement" \
  "$(contains "$out" '^::error::browser (embedder) had not ended when this verdict was reached: its replacement run 4714 had not completed')"
# The run before listed the matrix under its own name too, skipped (a stated mutation; WK12): one
# more line for it.
browser_jobs
also_listed browser=skipped
browser_lines
replacements 'browser|replaced|success|4714' "${entry_lines[@]}"
run_ci_ok "$browser_needs" merge_group "$browser_always"
check "a line under the matrix's own name is its listing's under that name" \
  "$(is "$status $(has_line "$out" 'browser: success (the result of replacement run 4714)')" '0 true')"
# browser-report starts with browser but is not one of its entries.
browser_jobs
browser_lines
replacements "${entry_lines[@]}" 'browser-report|replaced|failure|4714'
run_ci_ok "$browser_needs" merge_group "$browser_always"
check "a line of browser-report is not browser's" \
  "$(has_line "$out" 'browser (alone): success (the result of replacement run 4714)')"
check "and fails browser-report alone" "$(is "$(errors_of)" browser-report)"

echo "case: a sibling failure after the dispatch fails the group"
# The run before: browser (alone) lost its runner (form 2) and its work was dispatched; the
# replacement passed every entry while browser (visual) still ran, so the lines stayed `replacing`
# (WK12b); then browser (visual) failed on its own (stated mutation: a copy of job 143030674554
# under that name, its step "Initialize containers" `failure`), and on that read every line of an
# ended job became `no-replacement`, "the group fails already: browser (visual) failed" (WK22).
fixture_job 143030674554 '(.name = "browser (alone)"), (.id = 143030674555 | .name = "browser (visual)"
  | .steps |= map(if .number == 2 then .conclusion = "failure" else . end))'
also_listed changes=success 'browser (multiprocess)=success' 'browser (embedder)=success' browser-report=success
run_ci_ok "$browser_needs" merge_group "$browser_always"
check "with no replacements file it fails" "$(is "$status" 1)"
check "and keeps the sibling a failure" "$(has_line "$out" 'browser (visual): failure')"
failed_sibling='the group fails already: browser (visual) failed'
browser_lines
for one in "${!entry_lines[@]}"; do entry_lines[one]="${browser_entries[one]}|no-replacement|$failed_sibling"; done
replacements "${entry_lines[@]}"
run_ci_ok "$browser_needs" merge_group "$browser_always"
check "fails" "$(is "$status" 1)"
check "names the sibling's failure as the cause" \
  "$(has_line "$out" "::error::browser (alone) is a failure of this group, and no replacement run will judge it: $failed_sibling")"
# Stated mix: every entry but browser (visual) keeps its `replaced success` line.
browser_lines "browser (visual)=no-replacement|$failed_sibling"
replacements "${entry_lines[@]}"
run_ci_ok "$browser_needs" merge_group "$browser_always"
check "a no-replacement entry beside three replaced ones still fails the matrix" "$(is "$status" 1)"
check "and names the sibling's failure" \
  "$(has_line "$out" "::error::browser (visual) is a failure of this group, and no replacement run will judge it: $failed_sibling")"

echo "case: a lost entry skipped in the replacement beside a passing sibling fails"
# shard (x86-64-1) was cancelled from outside (CL7) and shard (arm64-1) succeeded. Replacement run
# 4715 lists the lost entry skipped and its sibling success: a lost job a replacement skips did not
# run, so the lost entry's line is `no-replacement` (WK13). The sibling keeps a `replaced success`
# line here (a stated mix: ci-ok-replace.sh makes it `no-replacement` on that read too, WK22), so
# the verdict holds to the `no-replacement` line whatever the other entry's says.
lost_entry
leg_one='replacement run 4715 did not run shard (x86-64-1)'
replacements "shard (x86-64-1)|no-replacement|$leg_one" 'shard (arm64-1)|replaced|success|4715'
run_ci_ok "$lost_shard" merge_group
check "fails" "$(is "$status" 1)"
check "judges the lost entry a failure" \
  "$(has_line "$out" 'shard (x86-64-1): failure (no replacement run gave it a result)')"
check "names the entry the replacement did not run" \
  "$(has_line "$out" "::error::shard (x86-64-1) is a failure of this group, and no replacement run will judge it: $leg_one")"
replacements 'shard (x86-64-1)|replaced|success|4715' 'shard (arm64-1)|replaced|success|4715'
run_ci_ok "$lost_shard" merge_group
check "control: with both entries replaced success it passes" "$(is "$status" 0)"

echo "case: a replacing job is no pass"
# The entry's replacement run 4718 had not completed. That holds as well for an entry that
# succeeded in the run before and is owed (a job the work owes is judged again by the
# replacement), and for a group whose record was never uploaded, so no replacement run of it was
# dispatched.
lost_entry
replacements 'shard (x86-64-1)|replacing|4718'
run_ci_ok "$lost_shard" merge_group
check "fails" "$(is "$status" 1)"
check "judges the entry a failure" \
  "$(has_line "$out" 'shard (x86-64-1): failure (no replacement run gave it a result)')"
check "prints no pass line" "$(is "$(has_line "$out" "$pass_line")" false)"
jobs_list changes=success "$entry=success" "$sibling=success" lint=success
replacements 'shard (x86-64-1)|replacing|4718'
run_ci_ok "$(needs changes=success shard=success lint=success)" merge_group
check "an entry that succeeded in the run before is no pass while its replacement runs" "$(is "$status" 1)"
lost_entry
replacements 'shard (x86-64-1)|upload|/runner/temp/ci-ok-replace-state/merge-group-work'
run_ci_ok "$lost_shard" merge_group
check "an entry whose record was not uploaded fails" "$(is "$status" 1)"
check "and says no replacement run was dispatched" \
  "$(has_line "$out" '::error::shard (x86-64-1) had not ended when this verdict was reached: the record of its group in /runner/temp/ci-ok-replace-state/merge-group-work was not uploaded, so no replacement run of it was dispatched; a job that did not complete never counts as a pass')"

echo "case: a replacement still running at the group's age fails and names it"
# The wait reached the group's age while the entry's replacement run 4719 ran (WK21).
replacements 'shard (x86-64-1)|replacing|4719'
run_ci_ok "$lost_shard" merge_group
check "fails" "$(is "$status" 1)"
check "names replacement run 4719" \
  "$(has_line "$out" '::error::shard (x86-64-1) had not ended when this verdict was reached: its replacement run 4719 had not completed; a job that did not complete never counts as a pass')"

echo "case: a dispatch that no listed run answered fails at the group's age and names it"
# GitHub accepted the entry's dispatch with no run id, and no listed run answered it before the
# group's age ended the wait (WK8, WK21).
replacements 'shard (x86-64-1)|replacing|pending'
run_ci_ok "$lost_shard" merge_group
check "fails" "$(is "$status" 1)"
check "names the dispatch no listed run answered" \
  "$(has_line "$out" '::error::shard (x86-64-1) had not ended when this verdict was reached: GitHub accepted the dispatch of its replacement run, and no listed run answered that dispatch; a job that did not complete never counts as a pass')"

echo "case: a replacement that ran no owed job fails"
# Replacement run 4720 completed without listing the entry (WK13).
replacements 'shard (x86-64-1)|no-replacement|replacement run 4720 did not run shard (x86-64-1)'
run_ci_ok "$lost_shard" merge_group
check "fails" "$(is "$status" 1)"
check "names the job the replacement did not run" \
  "$(has_line "$out" '::error::shard (x86-64-1) is a failure of this group, and no replacement run will judge it: replacement run 4720 did not run shard (x86-64-1)')"

echo "case: a replacement whose changes did not succeed fails the group"
# The lines of WK12c (a skipped changes, and no changes job) and of WK14b (a failed changes).
for cause in 'replacement run 4721: changes ended skipped' 'replacement run 4721 has no changes job' \
  'the group fails already: changes of replacement 4721 ended failure'; do
  replacements "shard (x86-64-1)|no-replacement|$cause"
  run_ci_ok "$lost_shard" merge_group
  check "fails on \"$cause\"" "$(is "$status" 1)"
  check "and names it" \
    "$(has_line "$out" "::error::shard (x86-64-1) is a failure of this group, and no replacement run will judge it: $cause")"
done

# no_replacement_case <cause> <line's cause>: the case of a no-replacement line for that cause, on
# the lost entry.
no_replacement_case() {
  echo "case: no-replacement fails and names the cause: $1"
  replacements "shard (x86-64-1)|no-replacement|$2"
  run_ci_ok "$lost_shard" merge_group
  check "fails" "$(is "$status" 1)"
  check "judges the entry a failure" \
    "$(has_line "$out" 'shard (x86-64-1): failure (no replacement run gave it a result)')"
  check "names the cause" \
    "$(has_line "$out" "::error::shard (x86-64-1) is a failure of this group, and no replacement run will judge it: $2")"
  check "prints no pass line" "$(is "$(has_line "$out" "$pass_line")" false)"
}
no_replacement_case "ci.yaml declares no replaces-run input" \
  "ci.yaml of this group's tree declares no replaces-run, job or attempt input"
no_replacement_case "the upload of merge-group-work failed" 'the upload of merge-group-work failed'
no_replacement_case "GitHub refused the dispatch" \
  'GitHub refused the dispatch: 422 Unexpected inputs provided: ["replaces-run"]'
no_replacement_case "changes succeeded with no changes-outputs artifact" \
  'changes succeeded and run 41 has no changes-outputs artifact'

# WK13b: the run before lost changes, and its replacement's changes succeeded with no
# changes-outputs artifact, so every judged job's line is `no-replacement` and no replaced-changes
# file is written.
jobs_list changes=cancelled shard=skipped lint=skipped
no_artifact='replacement run 4722 has no changes-outputs artifact'
replacements "changes|no-replacement|$no_artifact" "shard|no-replacement|$no_artifact" \
  "lint|no-replacement|$no_artifact"
run_ci_ok "$lost_changes" merge_group
check "a replacement's changes with no changes-outputs artifact fails" "$(is "$status" 1)"
check "and names the artifact for changes" \
  "$(has_line "$out" "::error::changes is a failure of this group, and no replacement run will judge it: $no_artifact")"
check "and passes no job of the work" "$(is "$(contains "$out" 'the result of replacement run')" false)"

echo "case: a group at f3f6e061's ci.yaml fails as today's verdict fails"
# The group's tree holds a ci.yaml that declares no replaces-run, job or attempt input, so
# ci-ok-replace.sh made no dispatch and wrote `no-replacement` naming them for the lost entry
# (WK1). The verdict fails on the entry that it fails on with no replacements file, and ci-ok.sh
# calls GitHub for nothing but what that verdict calls it for, the one read of this run's jobs that
# judges shard by its entries: the stand-in logs every call.
lost_entry
run_ci_ok "$lost_shard" merge_group
unreplaced_status=$status
unreplaced_errors=$(errors_of)
unreplaced_calls=$(calls '')
rm -f "$work/calls"
replacements "shard (x86-64-1)|no-replacement|ci.yaml of this group's tree declares no replaces-run, job or attempt input"
run_ci_ok "$lost_shard" merge_group
check "with no replacements file the verdict fails on the entry" "$(is "$unreplaced_status:$unreplaced_errors" 1:shard)"
check "with the no-replacement line it fails too" "$(is "$status" 1)"
check "on the same job" "$(is "$(errors_of)" "$unreplaced_errors")"
check "names the missing inputs" \
  "$(has_line "$out" "::error::shard (x86-64-1) is a failure of this group, and no replacement run will judge it: ci.yaml of this group's tree declares no replaces-run, job or attempt input")"
check "calls GitHub for nothing but the one read of this run's jobs, as with no replacements file" \
  "$(is "$unreplaced_calls $(calls '') $(calls 'jobs?filter=latest&per_page=30')" '1 1 1')"

echo "case: a line ci-ok.sh cannot read is no pass"
# The entry ended `failure` because its runner was shut down (form 1). A line naming it in none of
# verdict's four shapes, a field of its left empty included, never stands for a replacement's
# success, alone or beside a readable one.
jobs_list changes=success "$entry" "$sibling=success" lint=success
annotations "$entry" "${shutdown_lines[@]}"
shutdown_log "$entry"
for line in 'shard (x86-64-1)|replaced|success' 'shard (x86-64-1)|replaced|success|' 'shard (x86-64-1)|replaced|success|4723|4724' \
  'shard (x86-64-1)|passed|success|4723' 'shard (x86-64-1)|replacing|' 'shard (x86-64-1)'; do
  replacements "$line"
  run_ci_ok "$failed_shard" merge_group
  check "fails on the line $(tr '|' ' ' <<<"$line")" "$(is "$status" 1)"
  check "and calls the entry no pass" \
    "$(contains "$out" "^::error::shard (x86-64-1) has a line of ci-ok-replace.sh's verdict that ci-ok.sh cannot read, .*, so it is no pass\$")"
done
replacements 'shard (x86-64-1)|replaced|success|4723' 'shard (x86-64-1) / extra|replaced'
run_ci_ok "$failed_shard" merge_group
check "an unreadable line under the entry's name beside a replaced success is no pass" "$(is "$status" 1)"
replacements 'shard (x86-64-1)|replaced|success|4723'
run_ci_ok "$failed_shard" merge_group
check "control: the readable line alone passes" "$(is "$status" 0)"

echo "case: GitHub refuses the jobs of this run"
# The read is tried three times and the verdict is reached without it: a read that did not
# happen is no evidence that the platform killed anything, so the failure stands as a failure
# and the warning says why the two could not be told apart, and shard, whose entries cannot be
# listed, is judged by its result in NEEDS.
rm -f "$work/jobs"
run_ci_ok "$failed_shard"
check "fails" "$(is "$status" 1)"
check "keeps it a failure, judged by its result in NEEDS" "$(contains "$out" '^shard: failure$')"
check "warns that it could not tell a shutdown from a failure" \
  "$(contains "$out" '::warning::GitHub refused the jobs of run 41 at every attempt gh-read.sh made')"
check "and that it judges no job by its entries" \
  "$(contains "$out" "::warning::ci-ok.sh could not read this run's jobs, so it judges each job by its result in NEEDS")"
# Lines for entries it cannot list are no pass, whatever they say: they may stand for some of
# the matrix's entries and not the others.
replacements 'shard (x86-64-1)|replaced|success|4711'
run_ci_ok "$lost_shard" merge_group
check "an entry's replaced success is no pass when this run's entries cannot be listed" "$(is "$status" 1)"
check "and says so" \
  "$(has_line "$out" "::error::shard has lines of ci-ok-replace.sh's verdict for its entries, and ci-ok.sh could not read this run's jobs to judge its entries one by one, so it is no pass")"
replacements 'shard (x86-64-1)|replacing|4711'
run_ci_ok "$(needs changes=success shard=success lint=success)" merge_group
check "nor does a matrix that succeeded pass while an entry's replacement runs" "$(is "$status" 1)"

echo "case: the real ci.yaml holds every job ci-ok needs to success"
# ci-ok's needs: and the always-run list ci-ok-classes.sh reads off the jobs' if:s are the same
# jobs, no job's if: tests an output of changes, and the verdict step hands ci-ok.sh the event and
# that list alone.
real_workflow="$script_dir/../workflows/ci.yaml"
real_always=$(jq -c '.always_run | sort' <<<"$real_classes")
check "no job of ci.yaml is unclassified" "$(is "$(jq -c .unclassified <<<"$real_classes")" '{}')"
check "the always-run jobs are ci-ok's needs" \
  "$(is "$real_always" "$(yq -o=json '.jobs["ci-ok"].needs | sort' "$real_workflow" | jq -c .)")"
check "which hold the plan's jobs" \
  "$(is "$real_always" '["browser","browser-report","changes","lint","priority-conflicts","shard"]')"
check "the verdict step hands ci-ok.sh the event and the always-run list, and no other class" \
  "$(is "$(yq -o=json '.jobs["ci-ok"].steps[] | select(.id == "verdict") | .env | [.EVENT, .ALWAYS_RUN, has("SELECTED_BY"), has("PULL_REQUEST_ONLY")]' "$real_workflow" | jq -c .)" \
    '["${{ github.event_name }}","${{ steps.classes.outputs.always_run }}",false,false]')"
jobs_list changes=success shard=success browser lint=success browser-report=success priority-conflicts=success
real_needs=$(jq -c 'map({key: ., value: {result: "success", outputs: {}}}) | from_entries' <<<"$real_always")
run_ci_ok "$real_needs" merge_group "$(jq -c .always_run <<<"$real_classes")"
check "every one of them succeeding passes" "$(is "$status" 0)"
run_ci_ok "$(jq -c '.browser.result = "failure"' <<<"$real_needs")" merge_group "$(jq -c .always_run <<<"$real_classes")"
check "one of them failing fails" "$(is "$status" 1)"
check "  and names it" "$(contains "$out" '^::error::browser ended failure; every job runs on every run')"

summary "ci-ok.sh fails unless every job succeeded"
