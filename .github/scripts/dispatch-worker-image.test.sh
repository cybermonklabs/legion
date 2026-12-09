#!/usr/bin/env bash
# Tests for `dispatch-worker-image.sh`, the head-worker-image step of e2e.yaml.
# It builds the branch head's worker image before a kind proof reads it.
# The script validates worker-image.yaml's dispatched runs of SHA before it selects a reusable build.
# It refuses incomplete, capped or otherwise invalid history before it can dispatch a moved REF.
# It reuses a queued, in-progress or successful run, including one on a later page.
# Otherwise, it dispatches worker-image.yaml on REF. It refuses a run at another commit.
# It waits for the run's build job and passes only on success.
#
# Each case runs the script with a stand-in `gh` first on PATH.
# The stand-in uses captured answers from testdata/dispatch-worker-image or synthetic run-list envelopes.
# The fixture README gives each capture command and the fields kept.
# The stand-in answers the dispatch of worker-image.yaml as GitHub
# does, by the fields the call carries (gh's `-f` or `-F`, then key=value as one word): a dispatch
# of the case's ref with return_run_details=true gets the case's answer, one of that ref without
# return_run_details=true gets GitHub's 204 (exit 0 and no output), and one of any other ref is
# refused and recorded as a call the case did not expect. A case whose dispatch answer is refused
# or empty gets it whatever the fields. So the success case, which exits 0 and makes no other
# call, proves that the script sends both fields. The stand-in answers the read of
# worker-image.yaml's runs, `repos/cybermonklabs/legion/actions/workflows/worker-image.yaml/runs`,
# with the list the case gives (runs-list-none.json, the empty list, where it gives none), and
# only to a read whose query names the case's SHA as head_sha, since GitHub lists only that
# commit's runs then; a read of another head, or of every head, is refused and recorded. The
# stand-in also answers the read of the run that dispatch or list named,
# `repos/cybermonklabs/legion/actions/runs/47550988866`: the n-th read gets the n-th run answer
# the case gives, and the last one answers every read after it. It answers the read of that run's
# jobs, `repos/cybermonklabs/legion/actions/runs/47550988866/jobs`, the same way from the jobs
# answers the case gives, and refuses and records such a read in a case that gives none.
# A read of any other run is GitHub's 404, and any other call is refused and recorded, so a case
# can say the script made none. The run-list read passes no --jq.
# Under --paginate, the stand-in returns every raw run-list page. Without it, it returns only page one.
# Other reads apply --jq through jq, as gh does.
# A refused dispatch prints gh's captured error body on stdout, words on stderr, and exit status.
# `gh api rate_limit`, which gh-read.sh asks after a refusal, gets a separate answer with no budget at 0.
# The stand-in records that route in its own file.
# A refused dispatch through gh_wait_reset shows one such read. One through gh_read's ladder would show three dispatches.
#
# The cases:
#   1. no run of SHA listed, and a dispatched run whose jobs list no build job while the run is
#      queued, then a build job that goes from queued through in_progress to completed/success
#      while the attest job is queued: exit 0, the dispatched run's id, its html_url and the
#      build job's printed, one list read, one dispatch, the run read at first and once while its
#      jobs listed no build job, and the jobs read until the build job succeeded and not after;
#   2. a first read of the list, of the run and of its jobs, each refused with a 502, are read
#      again (each read goes through gh_read); a list whose every read is refused: exit 1 naming
#      it, and no dispatch; the same refusals after each read printed a staged list (one with a
#      successful run of SHA, or an empty one) on stdout: exit 1 with the transport cause, no
#      reuse and no dispatch; jobs whose every read is refused: exit 1 naming the run;
#   3. a listed run of SHA in progress: no dispatch, the reuse printed with the run's id, and
#      its jobs read until the build job succeeded: exit 0;
#   4. a listed run of SHA that succeeded: no dispatch, exit 0;
#   5. a listed run of SHA that failed: one dispatch, exit 0 on the success of the dispatched
#      run's build job;
#   6. a run whose head_sha is not SHA: exit 1 naming both, at the first read, without waiting
#      and without reading its jobs;
#   7. a build job that succeeded while the attest job is still queued: exit 0, the run's
#      html_url printed, and no read after the success;
#   8. a build job that failed: exit 1, one ::error:: line naming failure and the job's html_url,
#      and no read after it;
#   9. a run that completed with failure or cancelled while its jobs list no build job: exit 1
#      naming the run and its conclusion;
#  10. a dispatch GitHub refuses with HTTP 422: exit 1 naming it, one attempt, and no run read;
#  11. an answer with no workflow_run_id (an empty answer, or one without the key): exit 1.
#  12. an incomplete or invalid history: exit 1 with its cause, without a dispatch or a head-mismatch error.
#  13. a complete two-page history: reuse the successful run on page two, without a dispatch.
# WAIT_SECONDS is 0 and GH_RETRY_SECONDS is 0 in every case, and every case runs under
# `timeout`, so a script that waits for ever fails its case rather than hanging the job.
#
# NO CASE REACHES THE NETWORK: each uses captured or synthetic answers, the stand-in gh and the script.
#
# Run from anywhere: .github/scripts/dispatch-worker-image.test.sh
# Set DISPATCH_WORKER_IMAGE_SCRIPT to test a copy instead of the script beside this file.
# The copy must sit beside gh-read.sh and workflow-run-pages.jq.
# CI runs it in ci.yaml's test job.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
dispatch_script=${DISPATCH_WORKER_IMAGE_SCRIPT:-"$script_dir/dispatch-worker-image.sh"}
fixtures="$script_dir/testdata/dispatch-worker-image"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

# The repository, the run and the commits of the captures.
repo=cybermonklabs/legion
run_id=47550988866
run_url="https://github.com/$repo/actions/runs/$run_id"
# The commit the dispatched run built (the head of legion/INFRA-7989 when it was dispatched).
head_sha=a0cbcf0fde5ac203a00f6d768b640f6591987774
# Another commit: the head_sha of the newest successful run of worker-image.yaml when the captures
# were made (run-success-other-sha.json carries it).
other_sha=3bd4f67cdafc5f2aff8bb1653f43216b72524756
# The build jobs of the two captured lists of jobs: run 47589722506's, which succeeded, and run
# 46778929729's, which failed. The stand-in answers either list as the jobs of run $run_id.
build_job_url="https://github.com/$repo/actions/runs/47589722506/job/145892998128"
failed_build_job_url="https://github.com/$repo/actions/runs/46778929729/job/143111673261"

mkdir -p "$work/bin" "$work/stage"
cat > "$work/bin/gh" <<GH
#!/usr/bin/env bash
# The stand-in GitHub. <work>/stage/dispatch says how it answers the dispatch: accepted
# (dispatch.json), no-run-id (dispatch-no-run-id.hand-made.json), empty (no answer at all) or
# refused (dispatch-refused.*), and <work>/stage/ref is the ref an accepted or no-run-id dispatch
# must name. <work>/stage/list is the list of runs it answers a read of <work>/stage/sha's runs
# with, and <work>/stage/refuse-list how many of the first such reads it refuses with GitHub's 502
# first. <work>/stage/runs lists the run answers, one fixture a line, and <work>/stage/refuse how
# many of the first reads of the run it refuses with GitHub's 502 first. <work>/stage/jobs lists
# the answers to the reads of the run's jobs the same way, and is empty where the case expects no
# such read; <work>/stage/refuse-jobs is how many of the first such reads it refuses with a 502.
# Where <work>/stage/partial-list-stdout reads true, each refused read of the list prints that
# list on stdout before its 502.
set -euo pipefail
if [ "\${1:-}" = api ] && [ "\${2:-}" = rate_limit ]; then
  printf '%s\n' "\$*" >> "$work/rate-calls"
  echo 0
  exit 0
fi
filter='' previous='' route='' query='' sent_ref='' run_details=''
for argument in "\$@"; do
  [ "\$previous" != --jq ] || filter=\$argument
  if [ "\$previous" = -f ] || [ "\$previous" = -F ]; then
    case \$argument in
      ref=*) sent_ref=\${argument#ref=} ;;
      return_run_details=*) run_details=\${argument#return_run_details=} ;;
    esac
  fi
  case \$argument in
    repos/*)
      if [ -z "\$route" ]; then
        route=\${argument%%\?*}
        query=\${argument#"\$route"}
      fi
      ;;
  esac
  previous=\$argument
done
answer() {
  if [ -n "\$filter" ]; then
    jq -r "\$filter" "\$1"
  else
    cat "\$1"
  fi
}
# refuse <gh argument>...: records the call as one the case did not expect, and refuses it.
refuse() {
  printf '%s\n' "\$*" >> "$work/unexpected"
  echo "the stand-in gh answers no such call: gh \$*" >&2
  exit 2
}
case \$route in
  repos/$repo/actions/workflows/worker-image.yaml/dispatches)
    printf '%s\n' "\$*" >> "$work/dispatch-calls"
    stage=\$(cat "$work/stage/dispatch")
    # GitHub dispatches the ref the call names, and names the run in its answer only when the call
    # carries return_run_details=true; otherwise it answers 204, with no body.
    case \$stage in
      accepted|no-run-id)
        [ "\$sent_ref" = "\$(cat "$work/stage/ref")" ] || refuse "\$@"
        [ "\$run_details" = true ] || exit 0
        ;;
    esac
    case \$stage in
      accepted) answer "$fixtures/dispatch.json" ;;
      no-run-id) answer "$fixtures/dispatch-no-run-id.hand-made.json" ;;
      empty) ;;
      refused)
        cat "$fixtures/dispatch-refused.json"
        cat "$fixtures/dispatch-refused.stderr" >&2
        exit "\$(cat "$fixtures/dispatch-refused.exit")"
        ;;
    esac
    ;;
  repos/$repo/actions/workflows/worker-image.yaml/runs)
    # GitHub lists the runs of the commit the query names as head_sha; a read of another head, or
    # of every head, would get runs of other commits, which no case stages.
    sha=\$(cat "$work/stage/sha")
    case "\$query&" in
      *"?head_sha=\$sha&"* | *"&head_sha=\$sha&"*) ;;
      *) refuse "\$@" ;;
    esac
    refused=\$(wc -l < "$work/refused-list-calls")
    if [ "\$refused" -lt "\$(cat "$work/stage/refuse-list")" ]; then
      printf '%s\n' "\$*" >> "$work/refused-list-calls"
      if [ "\$(cat "$work/stage/partial-list-stdout")" = true ]; then
        answer "\$(cat "$work/stage/list")"
        echo "HTTP 502 after partial workflow-run stdout" >&2
      fi
      echo "gh: Server Error (HTTP 502)" >&2
      exit 1
    fi
    printf '%s\n' "\$*" >> "$work/list-calls"
    paginate=false
    case " \$* " in *" --paginate "*) paginate=true ;; esac
    if \$paginate; then
      answer "\$(cat "$work/stage/list")"
    else
      jq -cs '.[0]' "\$(cat "$work/stage/list")" | jq -r "\${filter:-.}"
    fi
    ;;
  repos/$repo/actions/runs/$run_id)
    refused=\$(wc -l < "$work/refused-run-calls")
    if [ "\$refused" -lt "\$(cat "$work/stage/refuse")" ]; then
      printf '%s\n' "\$*" >> "$work/refused-run-calls"
      echo "gh: Server Error (HTTP 502)" >&2
      exit 1
    fi
    printf '%s\n' "\$*" >> "$work/run-calls"
    n=\$(wc -l < "$work/run-calls")
    file=\$(sed -n "\${n}p" "$work/stage/runs")
    [ -n "\$file" ] || file=\$(tail -n 1 "$work/stage/runs")
    answer "$fixtures/\$file"
    ;;
  repos/$repo/actions/runs/$run_id/jobs)
    [ -s "$work/stage/jobs" ] || refuse "\$@"
    refused=\$(wc -l < "$work/refused-jobs-calls")
    if [ "\$refused" -lt "\$(cat "$work/stage/refuse-jobs")" ]; then
      printf '%s\n' "\$*" >> "$work/refused-jobs-calls"
      echo "gh: Server Error (HTTP 502)" >&2
      exit 1
    fi
    printf '%s\n' "\$*" >> "$work/jobs-calls"
    n=\$(wc -l < "$work/jobs-calls")
    file=\$(sed -n "\${n}p" "$work/stage/jobs")
    [ -n "\$file" ] || file=\$(tail -n 1 "$work/stage/jobs")
    answer "$fixtures/\$file"
    ;;
  repos/$repo/actions/runs/*)
    printf '%s\n' "\$*" >> "$work/unexpected"
    echo "gh: Not Found (HTTP 404)" >&2
    exit 1
    ;;
  *)
    refuse "\$@"
    ;;
esac
GH
chmod +x "$work/bin/gh"

# drive <ref> <sha> <dispatch answer> <run answer>...: stages the answers and runs the script with the stand-in first on PATH.
# It supplies the environment and gh-read.sh limits of e2e.yaml's head-worker-image step.
# RUNS_LIST names a run-list fixture or an absolute path. It defaults to runs-list-none.json.
# JOBS lists job fixtures in read order, separated by spaces. It defaults to no answers.
# REFUSE_LIST_READS, REFUSE_READS and REFUSE_JOBS_READS count the first reads of each route that GitHub refuses.
# These counts default to 0.
# With PARTIAL_LIST_STDOUT=true, each refused list read prints the staged list on stdout before its transport error.
# Sets out and status.
drive() {
  local ref=$1 sha=$2 list=${RUNS_LIST:-runs-list-none.json}
  local -a jobs
  printf '%s\n' "$ref" > "$work/stage/ref"
  printf '%s\n' "$sha" > "$work/stage/sha"
  printf '%s\n' "$3" > "$work/stage/dispatch"
  shift 3
  printf '%s\n' "$@" > "$work/stage/runs"
  read -ra jobs <<<"${JOBS:-}"
  : > "$work/stage/jobs"
  [ "${#jobs[@]}" -eq 0 ] || printf '%s\n' "${jobs[@]}" > "$work/stage/jobs"
  case $list in /*) ;; *) list="$fixtures/$list" ;; esac
  printf '%s\n' "$list" > "$work/stage/list"
  echo "${REFUSE_LIST_READS:-0}" > "$work/stage/refuse-list"
  echo "${PARTIAL_LIST_STDOUT:-false}" > "$work/stage/partial-list-stdout"
  echo "${REFUSE_READS:-0}" > "$work/stage/refuse"
  echo "${REFUSE_JOBS_READS:-0}" > "$work/stage/refuse-jobs"
  : > "$work/list-calls"
  : > "$work/refused-list-calls"
  : > "$work/dispatch-calls"
  : > "$work/run-calls"
  : > "$work/refused-run-calls"
  : > "$work/jobs-calls"
  : > "$work/refused-jobs-calls"
  : > "$work/rate-calls"
  : > "$work/unexpected"
  set +e
  out=$(PATH="$work/bin:$PATH" GH_TOKEN=t GITHUB_REPOSITORY="$repo" REF="$ref" SHA="$sha" \
    WAIT_SECONDS=0 GH_RETRY_SECONDS=0 JOB_TIMEOUT_MINUTES=45 STEP_TIMEOUT_MINUTES=42 \
    timeout 60 "$dispatch_script" 2>&1)
  status=$?
  set -e
}

# count <file>: how many calls the drive recorded there.
count() {
  wc -l < "$work/$1" | tr -d ' '
}

# error_names <text> <text>: true when one ::error:: line the drive printed holds both texts.
error_names() {
  python3 -c 'import sys
print("true" if any(line.startswith("::error::") and sys.argv[2] in line and sys.argv[3] in line
                    for line in sys.argv[1].splitlines()) else "false")' "$out" "$1" "$2"
}

# error_count: how many ::error:: lines the drive printed.
error_count() {
  grep -c '^::error::' <<<"$out" || true
}

echo "case: no run of SHA listed, and a dispatch whose build job goes from queued through in_progress to success"
JOBS="jobs-none.hand-made.json jobs-build-queued.hand-made.json jobs-build-in-progress.hand-made.json jobs-build-success-attest-queued.hand-made.json jobs-47589722506.json" \
  drive legion/INFRA-7989 "$head_sha" accepted run-queued.json
check "exits 0" "$(is "$status" 0)"
check "prints the run's html_url" "$(contains "$out" "$run_url")"
check "prints the build job's html_url" "$(contains "$out" "$build_job_url")"
check "prints no ::error:: line" "$(is "$(contains "$out" '^::error::')" false)"
check "reads the list of SHA's runs once" "$(is "$(count list-calls)" 1)"
check "dispatches once" "$(is "$(count dispatch-calls)" 1)"
check "prints the dispatched run's id" "$(contains "$out" "^dispatched worker-image.yaml on legion/INFRA-7989: run $run_id")"
check "reads the run twice: at first, and once while its jobs listed no build job" "$(is "$(count run-calls)" 2)"
check "reads the jobs past no build job, queued and in_progress, to the build job's success, and not after it" \
  "$(is "$(count jobs-calls)" 4)"
check "makes no other call" "$(is "$(cat "$work/unexpected")" "")"

echo "case: a read of the list of runs, of the run and of its jobs, each refused once, are read again"
REFUSE_LIST_READS=1 REFUSE_READS=1 REFUSE_JOBS_READS=1 \
  JOBS="jobs-build-in-progress.hand-made.json jobs-build-success-attest-queued.hand-made.json" \
  drive legion/INFRA-7989 "$head_sha" accepted run-in-progress.json
check "exits 0" "$(is "$status" 0)"
check "the refused list read was made" "$(is "$(count refused-list-calls)" 1)"
check "and the list was read again" "$(is "$(count list-calls)" 1)"
check "the refused read of the run was made" "$(is "$(count refused-run-calls)" 1)"
check "and the run was read again" "$(is "$(count run-calls)" 1)"
check "the refused read of the jobs was made" "$(is "$(count refused-jobs-calls)" 1)"
check "and the jobs were read again, to the build job's success" "$(is "$(count jobs-calls)" 2)"
check "  printing the run's html_url" "$(contains "$out" "$run_url")"
check "dispatches once all the same" "$(is "$(count dispatch-calls)" 1)"

echo "case: a list of runs GitHub refuses at every read"
REFUSE_LIST_READS=3 drive legion/INFRA-7989 "$head_sha" accepted run-success.json
check "exits 1" "$(is "$status" 1)"
check "names the list of SHA's runs it could not read" "$(error_names worker-image.yaml "$head_sha")"
check "dispatches nothing, since a build of SHA may already run" "$(is "$(count dispatch-calls)" 0)"
check "reads no run" "$(is "$(count run-calls)" 0)"

echo "case: partial stdout followed by a transport error neither reuses nor dispatches"
for list in runs-list-success.json runs-list-none.json; do
  PARTIAL_LIST_STDOUT=true REFUSE_LIST_READS=3 RUNS_LIST=$list \
    drive feature/partial "$head_sha" accepted run-success.json
  check "$list exits 1" "$(is "$status" 1)"
  check "$list keeps the transport cause" "$(contains "$out" 'HTTP 502 after partial workflow-run stdout')"
  check "$list names the refused history" "$(error_names worker-image.yaml "$head_sha")"
  check "$list reuses nothing" "$(is "$(contains "$out" '^reusing worker-image.yaml run ')" false)"
  check "$list dispatches nothing" "$(is "$(count dispatch-calls)" 0)"
  check "$list reads no run or build jobs" "$(is "$(count run-calls)|$(count jobs-calls)" '0|0')"
  check "$list exhausts only the existing transport attempts" "$(is "$(count refused-list-calls)" 3)"
  check "$list makes no unexpected call" "$(is "$(cat "$work/unexpected")" "")"
done

# The synthetic history omits a reusable build, while the staged dispatch builds a moved REF.
# A count-blind reader dispatches that REF and blames its SHA instead of the incomplete history.
for shape in short duplicates duplicates-complete duplicates-complete-pages disagreeing missing negative fractional string null exactly-1000 capped; do
  echo "case: a $shape history refuses before dispatching a moved REF"
  case $shape in
    missing|negative|fractional|string|null) cause='nonnegative integer total_count' ;;
    disagreeing) cause='disagree on total_count' ;;
    short) cause='incomplete workflow-run list' ;;
    exactly-1000|capped) cause="reaches GitHub's filtered" ;;
    duplicates*) cause='duplicate workflow-run IDs' ;;
  esac
  jq -nc --arg shape "$shape" --arg sha "$head_sha" '
    def run($id): {id: $id, head_sha: $sha, status: "completed", conclusion: "failure",
      html_url: ("https://github.com/example/repo/actions/runs/" + ($id | tostring))};
    def page($total; $runs): {total_count: $total, workflow_runs: $runs};
    if $shape == "short" then page(2; [run(1)])
    elif $shape == "duplicates" then page(2; [run(1), run(1)])
    elif $shape == "duplicates-complete" then page(1; [run(1), run(1)])
    elif $shape == "duplicates-complete-pages" then page(1; [run(1)]), page(1; [run(1)])
    elif $shape == "disagreeing" then page(2; [run(1)]), page(1; [run(2)])
    elif $shape == "missing" then page(2; [run(1)]), (page(2; [run(2)]) | del(.total_count))
    elif $shape == "negative" then page(-1; [])
    elif $shape == "fractional" then page(0.5; [])
    elif $shape == "string" then page("0"; [])
    elif $shape == "null" then page(null; [])
    else
      (if $shape == "exactly-1000" then 1000 else 1001 end) as $total
      | range(0; 1000; 100) as $at
      | page($total; [range($at; $at + 100) | run(. + 1)])
    end' > "$work/history.json"
  RUNS_LIST="$work/history.json" drive feature/moved "$head_sha" accepted run-success-other-sha.json
  check "refuses the history" "$(is "$status" 1)"
  check "prints one error" "$(is "$(error_count)" 1)"
  check "names worker-image.yaml and SHA" "$(error_names worker-image.yaml "$head_sha")"
  check "gives the completeness cause" "$(contains "$out" "$cause")"
  check "dispatches no replacement" "$(is "$(count dispatch-calls)" 0)"
  check "does not reach the moved head check" "$(is "$(count run-calls)|$(count jobs-calls)" '0|0')"
  check "does not blame a head mismatch" "$(is "$(contains "$out" 'moved after this e2e run started')" false)"
  check "reads the incomplete history once" "$(is "$(count list-calls)" 1)"
  check "makes no other call" "$(is "$(cat "$work/unexpected")" "")"
done

echo "case: a complete history reuses the successful run on page two"
jq -nc --slurpfile captured "$fixtures/runs-list-success.json" --arg sha "$head_sha" '
  {total_count: 101, workflow_runs: [range(1; 101) | {id: ., head_sha: $sha,
    status: "completed", conclusion: "failure", html_url: "https://github.com/example/repo/actions/runs/1"}]},
  {total_count: 101, workflow_runs: $captured[0].workflow_runs}' > "$work/history.json"
RUNS_LIST="$work/history.json" JOBS="jobs-47589722506.json" \
  drive feature/complete "$head_sha" accepted run-success.json
check "uses the complete second page" "$(is "$status" 0)"
check "reuses its successful build" "$(contains "$out" "^reusing worker-image.yaml run $run_id")"
check "dispatches nothing" "$(is "$(count dispatch-calls)" 0)"
check "reads the reused build's jobs once" "$(is "$(count jobs-calls)" 1)"

echo "case: a run's jobs GitHub refuses at every read"
REFUSE_JOBS_READS=3 JOBS="jobs-47589722506.json" drive legion/INFRA-7989 "$head_sha" accepted run-in-progress.json
check "exits 1" "$(is "$status" 1)"
check "prints one ::error:: line" "$(is "$(error_count)" 1)"
check "  naming the run whose jobs it could not read" "$(error_names "$run_id" jobs)"
check "the jobs were read three times, each refused" "$(is "$(count refused-jobs-calls)" 3)"
check "makes no other call" "$(is "$(cat "$work/unexpected")" "")"

echo "case: a listed run of SHA in progress is waited on, and nothing is dispatched"
RUNS_LIST=runs-list-in-progress.json \
  JOBS="jobs-build-in-progress.hand-made.json jobs-build-success-attest-queued.hand-made.json" \
  drive legion/INFRA-7989 "$head_sha" accepted run-in-progress.json
check "exits 0" "$(is "$status" 0)"
check "dispatches nothing" "$(is "$(count dispatch-calls)" 0)"
check "prints the reuse, naming the run's id" "$(contains "$out" "^reusing worker-image.yaml run $run_id")"
check "reads the run once" "$(is "$(count run-calls)" 1)"
check "reads its jobs until the build job succeeded" "$(is "$(count jobs-calls)" 2)"
check "makes no other call" "$(is "$(cat "$work/unexpected")" "")"

echo "case: a listed run of SHA that succeeded is taken, and nothing is dispatched"
RUNS_LIST=runs-list-success.json JOBS="jobs-47589722506.json" drive legion/INFRA-7989 "$head_sha" accepted run-success.json
check "exits 0" "$(is "$status" 0)"
check "dispatches nothing" "$(is "$(count dispatch-calls)" 0)"
check "prints the reuse, naming the run's id" "$(contains "$out" "^reusing worker-image.yaml run $run_id")"
check "prints the run's html_url" "$(contains "$out" "$run_url")"
check "reads its jobs once" "$(is "$(count jobs-calls)" 1)"
check "makes no other call" "$(is "$(cat "$work/unexpected")" "")"

# The listed run and the dispatched one carry one id: runs-list-failure.json is the captured list
# with run-failure.json's status and conclusion, and dispatch.json names the same run.
echo "case: a listed run of SHA that failed is not taken: a new build is dispatched"
RUNS_LIST=runs-list-failure.json \
  JOBS="jobs-build-queued.hand-made.json jobs-build-success-attest-queued.hand-made.json" \
  drive legion/INFRA-7989 "$head_sha" accepted run-queued.json
check "exits 0, on the success of the dispatched run's build job" "$(is "$status" 0)"
check "dispatches once" "$(is "$(count dispatch-calls)" 1)"
check "prints the dispatched run's id" "$(contains "$out" "^dispatched worker-image.yaml on legion/INFRA-7989: run $run_id")"
check "reads the dispatched run's jobs until its build job succeeded" "$(is "$(count jobs-calls)" 2)"
check "makes no other call" "$(is "$(cat "$work/unexpected")" "")"

echo "case: a run whose head_sha is not SHA"
JOBS="jobs-47589722506.json" drive legion/INFRA-7989 "$head_sha" accepted run-success-other-sha.json
check "exits 1, though the run succeeded" "$(is "$status" 1)"
check "names both commits" "$(error_names "$head_sha" "$other_sha")"
check "reads none of its jobs" "$(is "$(count jobs-calls)" 0)"
JOBS="jobs-build-queued.hand-made.json jobs-47589722506.json" \
  drive legion/INFRA-7989 "$other_sha" accepted run-queued.json run-in-progress.json run-success.json
check "a run of another commit exits 1" "$(is "$status" 1)"
check "  naming both commits" "$(error_names "$other_sha" "$head_sha")"
check "  at its first read, without waiting for it" "$(is "$(count run-calls)" 1)"
check "  and reads none of its jobs" "$(is "$(count jobs-calls)" 0)"

# The jobs answer after the success is the same run's later one, with the attest job's success
# too: a script that read the jobs again would find it.
echo "case: a build job that succeeded while the run's attest job is still queued"
JOBS="jobs-build-success-attest-queued.hand-made.json jobs-47589722506.json" \
  drive legion/INFRA-7989 "$head_sha" accepted run-in-progress.json
check "exits 0, without waiting for the attest job" "$(is "$status" 0)"
check "prints the run's html_url" "$(contains "$out" "$run_url")"
check "prints the build job's html_url" "$(contains "$out" "$build_job_url")"
check "says the proof does not wait for the run's attest job" "$(contains "$out" "does not wait for the run's attest job")"
check "prints no ::error:: line" "$(is "$(contains "$out" '^::error::')" false)"
check "reads the jobs once: no read after the build job's success" "$(is "$(count jobs-calls)" 1)"
check "reads the run once" "$(is "$(count run-calls)" 1)"
check "makes no other call" "$(is "$(cat "$work/unexpected")" "")"

# run-failure.json and jobs-46778929729.json both come from run 46778929729. The jobs answer after
# the failure is a build job's success: a script that read the jobs again would pass on it.
echo "case: a build job that failed"
JOBS="jobs-46778929729.json jobs-47589722506.json" drive legion/INFRA-7989 "$head_sha" accepted run-failure.json
check "exits 1" "$(is "$status" 1)"
check "prints one ::error:: line" "$(is "$(error_count)" 1)"
check "  naming the build job's conclusion, failure, and its html_url" "$(error_names failure "$failed_build_job_url")"
check "reads the jobs once: no read after the failure" "$(is "$(count jobs-calls)" 1)"
check "reads the run once" "$(is "$(count run-calls)" 1)"
check "makes no other call" "$(is "$(cat "$work/unexpected")" "")"

for conclusion in failure cancelled; do
  echo "case: a run that completed with conclusion $conclusion while its jobs list no build job"
  JOBS="jobs-none.hand-made.json jobs-47589722506.json" \
    drive legion/INFRA-7989 "$head_sha" accepted run-in-progress.json "run-$conclusion.json"
  check "exits 1" "$(is "$status" 1)"
  check "prints one ::error:: line" "$(is "$(error_count)" 1)"
  check "  naming the run and its conclusion" "$(error_names "$run_id" "$conclusion")"
  check "  and that the run ended with no result of its build job" "$(error_names "$run_id" "no result of its build job")"
  check "reads the jobs once" "$(is "$(count jobs-calls)" 1)"
  check "reads the run again, once its jobs listed no build job" "$(is "$(count run-calls)" 2)"
done

echo "case: a dispatch GitHub refuses (HTTP 422)"
drive legion/INFRA-7989-no-such-branch "$head_sha" refused
check "exits 1" "$(is "$status" 1)"
check "passes gh's words on" "$(contains "$out" 'No ref found for: legion/INFRA-7989-no-such-branch (HTTP 422)')"
check "names the refused dispatch" "$(error_names worker-image.yaml legion/INFRA-7989-no-such-branch)"
check "dispatches once: a POST GitHub took is never sent again" "$(is "$(count dispatch-calls)" 1)"
check "through gh_wait_reset, which asks the rate_limit route once about the refusal" "$(is "$(count rate-calls)" 1)"
check "reads no run" "$(is "$(count run-calls)" 0)"

echo "case: an answer with no workflow_run_id"
drive legion/INFRA-7989 "$head_sha" empty
check "an empty answer exits 1" "$(is "$status" 1)"
check "  naming the missing workflow_run_id" "$(error_names '::error::' workflow_run_id)"
check "  and reads no run" "$(is "$(count run-calls)" 0)"
check "  and makes no other call" "$(is "$(cat "$work/unexpected")" "")"
drive legion/INFRA-7989 "$head_sha" no-run-id
check "an answer without the key, whose --jq prints null, exits 1" "$(is "$status" 1)"
check "  naming the missing workflow_run_id" "$(error_names '::error::' workflow_run_id)"
check "  and reads no run" "$(is "$(count run-calls)" 0)"
check "  and makes no other call" "$(is "$(cat "$work/unexpected")" "")"

summary "dispatch-worker-image.sh"
