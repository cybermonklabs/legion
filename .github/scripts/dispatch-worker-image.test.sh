#!/usr/bin/env bash
# Tests for `dispatch-worker-image.sh`, the head-worker-image step of e2e.yaml.
# It builds the branch head's worker image before a kind proof reads it.
# The script validates worker-image.yaml's dispatched runs of SHA before it selects a reusable build.
# It refuses incomplete, capped or otherwise invalid history before it can dispatch a moved REF.
# It reuses a successful run, else the oldest queued or in-progress run, including one on a later page.
# Otherwise, it dispatches worker-image.yaml on REF. It refuses a run at another commit.
# It waits for the run's build job, or another listed build after cancellation or while queued,
# and passes only on a build job's success whose Record digest step succeeded too. A reused run
# that succeeded without publishing, or skipped its build, is passed over and selection starts
# again; a publishing run dispatched by the script that records no digest fails the wait.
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
# call, proves that the script sends both fields. The stand-in answers the reads of
# worker-image.yaml's runs, `repos/cybermonklabs/legion/actions/workflows/worker-image.yaml/runs`,
# with the lists the case gives, the n-th read the n-th and the last one every read after it
# (runs-list-none.json, the empty list, where it gives none), and only to a read whose query names
# the case's SHA as head_sha, since GitHub lists only that commit's runs then; a read of another
# head, or of every head, is refused and recorded. The stand-in also answers the read of the run
# that dispatch or list named, `repos/cybermonklabs/legion/actions/runs/47550988866`: the n-th read
# gets the n-th run answer the case gives, and the last one answers every read after it. It
# answers the read of that run's jobs, `repos/cybermonklabs/legion/actions/runs/47550988866/jobs`,
# the same way from the jobs answers the case gives, and refuses and records such a read in a case
# that gives none. It answers the read of any other run a list of the case names, which the script
# waits on after a cancelled build job, with run-in-progress.json, and the reads of that run's jobs,
# which it also reads as the holder's jobs while its own build job has not started, the
# same way from the case's other jobs answers. A read of a run no list names is GitHub's 404,
# and any other call is refused and recorded, so a case can say the script made none.
# The run-list read passes no --jq. Under --paginate, the stand-in returns every raw run-list page.
# Without --paginate, it returns only page one. Other reads apply --jq through jq, as gh does.
# A refused dispatch prints gh's captured error body on stdout, words on stderr, and exit status.
# `gh api rate_limit`, which gh-read.sh asks after a refusal, gets a separate answer with no budget at 0.
# The stand-in records that route in its own file. A refused dispatch through gh_wait_reset shows
# one such read. One through gh_read's ladder would show three dispatches.
# Every call but that question is also recorded, in order, in one file, so a case can count the
# reads of each round of the wait.
#
# The cases:
#   1. no run of SHA listed, and a dispatched run whose jobs list no build job while the run is
#      queued, then a build job that goes from queued through in_progress to completed/success
#      while the attest job is queued: exit 0, the dispatched run's id, its html_url and the
#      build job's printed, one dispatch, the list read at first and in the round the build job
#      was listed queued, the run read at first and once while its jobs listed no build job, and
#      the jobs read until the build job succeeded and not after;
#   2. a first read of the list, of the run and of its jobs, each refused with a 502, are read
#      again (each read goes through gh_read); a list whose every read is refused: exit 1 naming
#      it, and no dispatch; the same refusals after each read printed a staged list (one with a
#      successful run of SHA, or an empty one) on stdout: exit 1 with the transport cause, no
#      reuse and no dispatch; jobs whose every read is refused: exit 1 naming the run;
#   3. a listed run of SHA in progress: no dispatch, the reuse printed with the run's id, and
#      its jobs read until the build job succeeded: exit 0;
#   4. a listed run of SHA whose build job published: no dispatch, its jobs read once, exit 0;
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
#  11. an answer with no workflow_run_id (an empty answer, or one without the key): exit 1;
#  12. a dispatched run whose first read GitHub answers 404 (testdata/gh-read/api-404.stderr) and
#      the next one 200, or whose first read of its jobs it answers so: exit 0, after one pause;
#      one whose first read it answers 404 three times and 200 at the fourth, the last read the
#      bound allows: exit 0, after three pauses;
#  13. a dispatched run whose first read, or first read of its jobs, GitHub answers 404 four
#      times: exit 1, one ::error:: line naming the run and the 404, four reads of it with three
#      pauses between them, no other read of it, and one dispatch;
#  14. a 404 on a reused run's read or on its first read of its jobs, or on a read of a
#      dispatched run's jobs after one succeeded: exit 1 at that read, with no pause;
#  15. a dispatched run whose build job is cancelled while the list read again names a newer run
#      of SHA in progress, whose build job then succeeds: exit 0, both runs named, one dispatch,
#      and no read of the cancelled run's jobs after the cancellation;
#  16. a cancelled build job whose list, read again MOVE_READS times, names no run of SHA but that
#      one: exit 1, the build job's ::error:: line, each read's runs printed, and the reads
#      WAIT_SECONDS apart;
#  17. the build jobs of the dispatched run and of the MOVES_MAX runs it then waits on, each
#      cancelled: exit 1, one ::error:: line naming each run in turn, oldest first, and no list
#      read after the last cancellation;
#  18. a cancelled build job whose list read again names no run to wait on until the last read
#      MOVE_READS allows, which names a newer run in progress: exit 0 on that run's build job,
#      the reads WAIT_SECONDS apart, each read's runs printed;
#  19. a cancelled build job whose list read again holds an older run in progress and a newer one
#      queued: it waits on the older one; one that also holds, between them, a run whose build job
#      published: exit 0, naming it, with one read of its jobs and no other run read;
#  20. a queued build job while the list names another run of SHA whose build job published: exit
#      0, naming that run, with no pause; jobs that list no build job, then a queued one: the run,
#      not the list, read in the first round, and that run ending the wait in the next, with two
#      reads in the first round and three in the second;
#  21. a build job in progress while the list names such a run: no list read, and exit 0 on its
#      own build job's success;
#  22. a queued build job while the list names another run of SHA in progress, whose build job
#      then succeeds while its attest job is queued: exit 0 in the next round, naming that run and
#      its build job, with two reads in each round: its jobs and the list, then its jobs and that
#      run's jobs;
#  23. the same, with that run's build job in progress at first: the wait goes on, with a pause,
#      and ends in the round that build job has succeeded;
#  24. the same, with that run's build job failing: the next round reads the list again, and the
#      wait goes on to its own build job's success;
#  25. an incomplete or invalid history: exit 1 with its cause, without a dispatch or a head-mismatch error;
#  26. a complete two-page history: reuse the run on page two whose build job published, without
#      a dispatch;
#  27. a listed run of SHA that completed with success but whose build job published nothing (its
#      Record digest step skipped, or the build job itself skipped): passed over, one dispatch, and
#      exit 0 on the dispatched run's build job;
#  28. a self-dispatched build job that succeeds while its Record digest step skipped: exit 1
#      naming it, without a second dispatch or list read;
#  29. a holder whose build job succeeds without publishing: passed over, never read again, and the
#      wait goes on to its own build job's success;
#  30. a reused live run whose build succeeds without publishing or skips: passed over, then an
#      existing publishing run is reused and no build is dispatched;
#  31. the same, with no eligible existing run: one publishing build is dispatched and succeeds;
#  32. that replacement dispatch's head differs from SHA: failure before reading its jobs;
#  33. an incomplete list after passing over a reused live run: failure without a dispatch;
#  34. a self-dispatched run is cancelled, then a reused run skips: no second dispatch.
# WAIT_SECONDS and GH_RETRY_SECONDS are 0 in every case, and NEW_RUN_WAIT_SECONDS is 7, so a case
# can tell a pause after a 404 from the others in what the stand-in sleep records (it waits none).
# Every case runs under `timeout`, so a script that waits for ever fails its case rather than
# hanging the job.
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
# must name. <work>/stage/list lists the answers to the reads of <work>/stage/sha's runs, one
# fixture a line, the n-th read getting the n-th and the last one every read after it, and
# <work>/stage/refuse-list is how many of the first such reads it refuses with GitHub's 502 first.
# <work>/stage/runs lists the run answers the same way, and <work>/stage/refuse is how many of the
# first reads of the run it refuses with GitHub's 502 first. <work>/stage/jobs lists the answers
# to the reads of the run's jobs the same way, and is empty where the case expects no such read;
# <work>/stage/refuse-jobs is how many of the first such reads it refuses with a 502. Each other
# run a staged list names it answers with run-in-progress.json, and the reads of that run's jobs
# from <work>/stage/other-jobs, each run's n-th read getting the n-th line, recording both kinds
# of read in <work>/other-calls. It records every call but the rate_limit question, in order, in
# <work>/calls.
# Where <work>/stage/partial-list-stdout reads true, each refused read of the list prints the
# first staged list on stdout before its 502.
set -euo pipefail
if [ "\${1:-}" = api ] && [ "\${2:-}" = rate_limit ]; then
  printf '%s\n' "\$*" >> "$work/rate-calls"
  echo 0
  exit 0
fi
printf '%s\n' "\$*" >> "$work/calls"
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
# Route-pairing variant: captured SDK bytes are unchanged while the consumer route is counted here.
replay() {
  if [ "\${GH_DEBUG:-}" = api ]; then cat "$script_dir/testdata/gh-read/api-\$1.stderr" >&2
  else tail -n 1 "$script_dir/testdata/gh-read/api-\$1.stderr" >&2; fi
  exit 1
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
        answer "\$(sed -n '1p' "$work/stage/list")"
        echo "HTTP 502 after partial workflow-run stdout" >&2
      fi
      replay 502
    fi
    printf '%s\n' "\$*" >> "$work/list-calls"
    n=\$(wc -l < "$work/list-calls")
    file=\$(sed -n "\${n}p" "$work/stage/list")
    [ -n "\$file" ] || file=\$(tail -n 1 "$work/stage/list")
    paginate=false
    case " \$* " in *" --paginate "*) paginate=true ;; esac
    if \$paginate; then
      answer "\$file"
    else
      jq -cs '.[0]' "\$file" | jq -r "\${filter:-.}"
    fi
    ;;
  repos/$repo/actions/runs/$run_id)
    refused=\$(wc -l < "$work/refused-run-calls")
    if [ "\$refused" -lt "\$(cat "$work/stage/refuse")" ]; then
      printf '%s\n' "\$*" >> "$work/refused-run-calls"
      replay 502
    fi
    if [ "\$(cat "$work/stage/permanent-run")" != 0 ] &&
      [ "\$refused" -lt "\$(cat "$work/stage/permanent-run-reads")" ]; then
      printf '%s\n' "\$*" >> "$work/refused-run-calls"
      replay "\$(cat "$work/stage/permanent-run")"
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
      replay 502
    fi
    if [ "\$(cat "$work/stage/permanent-jobs")" != 0 ]; then
      at=\$(cat "$work/stage/permanent-jobs-at")
      nth=\$((\$(wc -l < "$work/jobs-calls") + \$(wc -l < "$work/refused-jobs-calls") + 1))
      if [ "\$nth" -ge "\$at" ] &&
        [ "\$nth" -lt "\$((at + \$(cat "$work/stage/permanent-jobs-reads")))" ]; then
        printf '%s\n' "\$*" >> "$work/refused-jobs-calls"
        replay "\$(cat "$work/stage/permanent-jobs")"
      fi
    fi
    printf '%s\n' "\$*" >> "$work/jobs-calls"
    n=\$(wc -l < "$work/jobs-calls")
    file=\$(sed -n "\${n}p" "$work/stage/jobs")
    [ -n "\$file" ] || file=\$(tail -n 1 "$work/stage/jobs")
    answer "$fixtures/\$file"
    ;;
  repos/$repo/actions/runs/*)
    # A run of the case's SHA other than the dispatched one, which a staged list names: the script
    # may wait on it after the build job of the run it waited on was cancelled.
    id=\${route#repos/$repo/actions/runs/}
    id=\${id%/jobs}
    if grep -qx -- "\$id" <<<"\$(cd "$fixtures" && jq -r '.workflow_runs[].id' \$(cat "$work/stage/list"))"; then
      printf '%s\n' "\$*" >> "$work/other-calls"
      if [ "\$route" = "repos/$repo/actions/runs/\$id" ]; then
        answer "$fixtures/run-in-progress.json"
        exit 0
      fi
      [ -s "$work/stage/other-jobs" ] || refuse "\$@"
      n=\$(grep -c -- "/runs/\$id/jobs" "$work/other-calls")
      file=\$(sed -n "\${n}p" "$work/stage/other-jobs")
      [ -n "\$file" ] || file=\$(tail -n 1 "$work/stage/other-jobs")
      answer "$fixtures/\$file"
      exit 0
    fi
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
cat > "$work/bin/sleep" <<SH
#!/usr/bin/env bash
printf '%s\n' "\$*" >> "$work/sleeps"
SH
chmod +x "$work/bin/sleep"

# drive <ref> <sha> <dispatch answer> <run answer>...: stages the answers and runs the script
# with the stand-in first on PATH, using e2e.yaml's head-worker-image limits for gh-read.sh.
# RUNS_LIST names run-list fixtures or absolute paths, separated by spaces, in read order.
# It defaults to runs-list-none.json. The last list answers every later read.
# JOBS and OTHER_JOBS list job fixtures in read order for the dispatched run and each other run.
# Both default to no answers.
# REFUSE_LIST_READS, REFUSE_READS and REFUSE_JOBS_READS count each route's initial 502 refusals.
# They default to 0. With PARTIAL_LIST_STDOUT=true, each refused list read prints the first
# staged list before its transport error.
# PERMANENT_RUN_STATUS, 0 (none) unless set, refuses the first PERMANENT_RUN_READS run reads
# with that HTTP status (1 read unless set). PERMANENT_JOBS_STATUS refuses PERMANENT_JOBS_READS
# jobs reads (1 unless set) from PERMANENT_JOBS_AT (1 unless set) the same way.
# Sets out and status.
drive() {
  local ref=$1 sha=$2 list
  local -a jobs lists other_jobs
  printf '%s\n' "$ref" > "$work/stage/ref"
  printf '%s\n' "$sha" > "$work/stage/sha"
  printf '%s\n' "$3" > "$work/stage/dispatch"
  shift 3
  printf '%s\n' "$@" > "$work/stage/runs"
  read -ra jobs <<<"${JOBS:-}"
  : > "$work/stage/jobs"
  [ "${#jobs[@]}" -eq 0 ] || printf '%s\n' "${jobs[@]}" > "$work/stage/jobs"
  read -ra lists <<<"${RUNS_LIST:-runs-list-none.json}"
  : > "$work/stage/list"
  for list in "${lists[@]}"; do
    case $list in /*) ;; *) list="$fixtures/$list" ;; esac
    printf '%s\n' "$list" >> "$work/stage/list"
  done
  read -ra other_jobs <<<"${OTHER_JOBS:-}"
  : > "$work/stage/other-jobs"
  [ "${#other_jobs[@]}" -eq 0 ] || printf '%s\n' "${other_jobs[@]}" > "$work/stage/other-jobs"
  echo "${REFUSE_LIST_READS:-0}" > "$work/stage/refuse-list"
  echo "${PARTIAL_LIST_STDOUT:-false}" > "$work/stage/partial-list-stdout"
  echo "${REFUSE_READS:-0}" > "$work/stage/refuse"
  echo "${REFUSE_JOBS_READS:-0}" > "$work/stage/refuse-jobs"
  : > "$work/list-calls"
  : > "$work/refused-list-calls"
  echo "${PERMANENT_RUN_STATUS:-0}" > "$work/stage/permanent-run"
  echo "${PERMANENT_RUN_READS:-1}" > "$work/stage/permanent-run-reads"
  echo "${PERMANENT_JOBS_STATUS:-0}" > "$work/stage/permanent-jobs"
  echo "${PERMANENT_JOBS_AT:-1}" > "$work/stage/permanent-jobs-at"
  echo "${PERMANENT_JOBS_READS:-1}" > "$work/stage/permanent-jobs-reads"
  : > "$work/sleeps"
  : > "$work/dispatch-calls"
  : > "$work/run-calls"
  : > "$work/refused-run-calls"
  : > "$work/jobs-calls"
  : > "$work/refused-jobs-calls"
  : > "$work/rate-calls"
  : > "$work/unexpected"
  : > "$work/other-calls"
  : > "$work/calls"
  set +e
  out=$(PATH="$work/bin:$PATH" GH_TOKEN=t GITHUB_REPOSITORY="$repo" REF="$ref" SHA="$sha" \
    WAIT_SECONDS=0 NEW_RUN_WAIT_SECONDS=7 GH_RETRY_SECONDS=0 \
    JOB_TIMEOUT_MINUTES=45 STEP_TIMEOUT_MINUTES=42 \
    timeout 60 "$dispatch_script" 2>&1)
  status=$?
  set -e
}

# count <file>: how many calls the drive recorded there.
count() {
  wc -l < "$work/$1" | tr -d ' '
}

# calls_of <run id> <run|jobs>: how many reads of that other run, or of its jobs, the drive
# recorded.
calls_of() {
  local route="repos/$repo/actions/runs/$1"
  [ "$2" = run ] || route="$route/jobs"
  grep -c -- "^api ${route}[? ]" "$work/other-calls" || true
}

# reads_per_round: how many calls the drive made in each round of the wait, as counts separated by
# spaces: a round is a read of run $run_id's jobs and each call after it up to the next such read.
# The calls before the first round (the list, the dispatch and the first read of the run) count in
# none.
reads_per_round() {
  local call counts='' n=0
  while IFS= read -r call; do
    if [[ $call == "api repos/$repo/actions/runs/$run_id/jobs"* ]]; then
      [ "$n" -eq 0 ] || counts+="$n "
      n=1
    elif [ "$n" -gt 0 ]; then
      n=$((n + 1))
    fi
  done < "$work/calls"
  echo "$counts$n"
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
check "reads the list of SHA's runs at first and in the round its build job was listed queued, not while none was listed" "$(is "$(count list-calls)" 2)"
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
RUNS_LIST="$work/history.json" JOBS="jobs-47589722506-published.hand-made.json" \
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

echo "case: a listed run of SHA whose build job published is taken, and nothing is dispatched"
RUNS_LIST=runs-list-success.json JOBS="jobs-47589722506-published.hand-made.json" drive legion/INFRA-7989 "$head_sha" accepted run-success.json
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

for code in 401 403 410; do
  echo "case: a fresh dispatch first run read permanently refuses HTTP $code"
  PERMANENT_RUN_STATUS=$code JOBS=jobs-47589722506.json \
    drive fixture-branch "$head_sha" accepted run-success.json
  check "fails with status 1 after one refused metadata read, no queued success answer or redispatch" \
    "$(is "$status|$(count refused-run-calls)|$(count run-calls)|$(count dispatch-calls)|$(count jobs-calls)" '1|1|0|1|0')"
  check "no budget probe" "$(is "$(count rate-calls)" 0)"
done

echo "case: successful empty jobs keep post-dispatch polling"
JOBS="jobs-none.hand-made.json jobs-47589722506-published.hand-made.json" \
  drive fixture-branch "$head_sha" accepted run-in-progress.json
check "success after two jobs reads and one dispatch" "$(is "$status|$(count jobs-calls)|$(count dispatch-calls)" '0|2|1')"

echo "case: a transient run 502 recovers without redispatch"
REFUSE_READS=1 JOBS=jobs-47589722506-published.hand-made.json drive fixture-branch "$head_sha" accepted run-success.json
check "one refused and one successful run read" "$(is "$status|$(count refused-run-calls)|$(count run-calls)|$(count dispatch-calls)" '0|1|1|1')"

echo "case: transient run 502 exhaustion preserves all three attempts"
REFUSE_READS=3 JOBS=jobs-47589722506.json drive fixture-branch "$head_sha" accepted run-success.json
check "three refusals, failure with status 1, no jobs or redispatch" \
  "$(is "$status|$(count refused-run-calls)|$(count jobs-calls)|$(count dispatch-calls)" '1|3|0|1')"
check "two unchanged transient pauses" "$(is "$(tr '\n' ' ' < "$work/sleeps")" '0 0 ')"

# A run GitHub has just created can answer 404 for a second or so: the first read of the run the
# script dispatched, and the first read of its jobs, each wait through a 404 for four reads.
echo "case: the dispatched run's first read answered 404, and the next 200"
PERMANENT_RUN_STATUS=404 JOBS=jobs-47589722506-published.hand-made.json \
  drive fixture-branch "$head_sha" accepted run-success.json
check "exits 0, on the success of its build job" "$(is "$status" 0)"
check "prints no ::error:: line" "$(is "$(contains "$out" '^::error::')" false)"
check "reads the run twice: the 404, then the run" "$(is "$(count refused-run-calls)|$(count run-calls)" '1|1')"
check "  with one pause of NEW_RUN_WAIT_SECONDS between the two" "$(is "$(tr '\n' ' ' < "$work/sleeps")" '7 ')"
check "reads the jobs once, and dispatches once" "$(is "$(count jobs-calls)|$(count dispatch-calls)" '1|1')"
check "makes no other call" "$(is "$(cat "$work/unexpected")" "")"
PERMANENT_JOBS_STATUS=404 JOBS=jobs-47589722506-published.hand-made.json \
  drive fixture-branch "$head_sha" accepted run-success.json
check "its first read of the jobs answered 404, and the next 200, exits 0" "$(is "$status" 0)"
check "  printing no ::error:: line" "$(is "$(contains "$out" '^::error::')" false)"
check "  reading the jobs twice: the 404, then the jobs" "$(is "$(count refused-jobs-calls)|$(count jobs-calls)" '1|1')"
check "  with one pause of NEW_RUN_WAIT_SECONDS between the two" "$(is "$(tr '\n' ' ' < "$work/sleeps")" '7 ')"
check "  reading the run once, and dispatching once" "$(is "$(count run-calls)|$(count dispatch-calls)" '1|1')"
check "  and making no other call" "$(is "$(cat "$work/unexpected")" "")"

echo "case: the dispatched run's first read answered 404 three times, and 200 at the fourth, the last read the bound allows"
PERMANENT_RUN_STATUS=404 PERMANENT_RUN_READS=3 JOBS=jobs-47589722506-published.hand-made.json \
  drive fixture-branch "$head_sha" accepted run-success.json
check "exits 0, on the success of its build job" "$(is "$status" 0)"
check "reads the run four times: three 404s, then the run" "$(is "$(count refused-run-calls)|$(count run-calls)" '3|1')"
check "  with three pauses of NEW_RUN_WAIT_SECONDS between them" "$(is "$(tr '\n' ' ' < "$work/sleeps")" '7 7 7 ')"
check "prints no ::error:: line, and dispatches once" "$(is "$(contains "$out" '^::error::')|$(count dispatch-calls)" 'false|1')"

echo "case: the dispatched run's first read answered 404 at each of the four reads"
PERMANENT_RUN_STATUS=404 PERMANENT_RUN_READS=99 JOBS=jobs-47589722506.json \
  drive fixture-branch "$head_sha" accepted run-success.json
check "exits 1" "$(is "$status" 1)"
check "prints one ::error:: line" "$(is "$(error_count)" 1)"
check "  naming the run and the 404" "$(error_names "worker-image.yaml run $run_id" 404)"
check "  over 21 s, its three pauses of NEW_RUN_WAIT_SECONDS" "$(error_names "worker-image.yaml run $run_id" 'over 21 s')"
check "reads the run four times, each answered 404, and no more" "$(is "$(count refused-run-calls)|$(count run-calls)" '4|0')"
check "  with three pauses of NEW_RUN_WAIT_SECONDS between them" "$(is "$(tr '\n' ' ' < "$work/sleeps")" '7 7 7 ')"
check "reads no jobs, lists once, dispatches once" "$(is "$(count jobs-calls)|$(count list-calls)|$(count dispatch-calls)" '0|1|1')"
check "asks no rate limit, and makes no other call" "$(is "$(count rate-calls)|$(cat "$work/unexpected")" '0|')"
PERMANENT_JOBS_STATUS=404 PERMANENT_JOBS_READS=99 JOBS=jobs-47589722506.json \
  drive fixture-branch "$head_sha" accepted run-success.json
check "its first read of the jobs answered 404 at each of the four reads exits 1" "$(is "$status" 1)"
check "  printing one ::error:: line" "$(is "$(error_count)" 1)"
check "  naming the run's jobs and the 404" "$(error_names "jobs of worker-image.yaml run $run_id" 404)"
check "  over 21 s, its three pauses of NEW_RUN_WAIT_SECONDS" "$(error_names "jobs of worker-image.yaml run $run_id" 'over 21 s')"
check "  reading the jobs four times, each answered 404, and no more" "$(is "$(count refused-jobs-calls)|$(count jobs-calls)" '4|0')"
check "  with three pauses of NEW_RUN_WAIT_SECONDS between them" "$(is "$(tr '\n' ' ' < "$work/sleeps")" '7 7 7 ')"
check "  reading the run once, and dispatching once" "$(is "$(count run-calls)|$(count dispatch-calls)" '1|1')"
check "  asking no rate limit, and making no other call" "$(is "$(count rate-calls)|$(cat "$work/unexpected")" '0|')"

echo "case: a 404 on a reused run's reads, or on a read of the jobs after one succeeded, ends the script at once"
PERMANENT_RUN_STATUS=404 PERMANENT_RUN_READS=99 RUNS_LIST=runs-list-success.json JOBS=jobs-47589722506-published.hand-made.json \
  drive fixture-branch "$head_sha" accepted run-success.json
check "a reused run whose read is answered 404 exits 1" "$(is "$status" 1)"
check "  printing one ::error:: line, naming the run" "$(is "$(error_count)|$(error_names "worker-image.yaml run $run_id" 'refused every read')" '1|true')"
check "  after that one read, with no pause and no dispatch" \
  "$(is "$(count refused-run-calls)|$(count run-calls)|$(count sleeps)|$(count dispatch-calls)" '1|0|0|0')"
PERMANENT_JOBS_STATUS=404 PERMANENT_JOBS_READS=99 RUNS_LIST=runs-list-success.json JOBS=jobs-47589722506-published.hand-made.json \
  drive fixture-branch "$head_sha" accepted run-success.json
check "a reused run whose first read of its jobs is answered 404 exits 1" "$(is "$status" 1)"
check "  after that one read, with no pause and no dispatch" \
  "$(is "$(count refused-jobs-calls)|$(count jobs-calls)|$(count sleeps)|$(count dispatch-calls)" '1|0|0|0')"
PERMANENT_JOBS_STATUS=404 PERMANENT_JOBS_AT=2 PERMANENT_JOBS_READS=99 \
  JOBS="jobs-build-in-progress.hand-made.json jobs-47589722506.json" \
  drive fixture-branch "$head_sha" accepted run-in-progress.json
check "the dispatched run, whose second read of its jobs is answered 404, exits 1" "$(is "$status" 1)"
check "  after that one read" "$(is "$(count jobs-calls)|$(count refused-jobs-calls)|$(count dispatch-calls)" '1|1|1')"
check "  with no pause but the WAIT_SECONDS one between the two reads of the jobs" "$(is "$(count sleeps)" 1)"
check "  and asking no rate limit" "$(is "$(count rate-calls)" 0)"

# GitHub keeps one running and one pending build of a commit, and cancels the pending one 2-3 s
# after a newer run of the commit is created, when that run queues its build. The script then reads
# the list again and waits on the oldest run there it has not waited on yet; the lists read again
# name newer runs of SHA in progress.
newer_run_id=48520315144
echo "case: the build job of the run it waits on is cancelled while a newer run of SHA runs, whose build job then succeeds"
RUNS_LIST="runs-list-none.json runs-list-newer-in-progress.hand-made.json" \
  JOBS="jobs-build-queued.hand-made.json jobs-build-cancelled.hand-made.json jobs-47589722506.json" \
  OTHER_JOBS="jobs-build-in-progress.hand-made.json jobs-build-success-attest-queued.hand-made.json" \
  drive fixture-branch "$head_sha" accepted run-queued.json
check "exits 0, on the success of the newer run's build job" "$(is "$status" 0)"
check "prints no ::error:: line" "$(is "$(contains "$out" '^::error::')" false)"
check "names both runs: the one whose build job was cancelled, and the one it waits on instead" \
  "$(contains "$out" "^the build job of worker-image.yaml run $run_id .*cancelled.* worker-image.yaml run $newer_run_id")"
check "  with the newer run's html_url" "$(contains "$out" "https://github.com/$repo/actions/runs/$newer_run_id")"
check "says the newer run's build job built the image" "$(contains "$out" "^worker-image.yaml run $newer_run_id's build job built")"
check "dispatches once, and reads the list three times: at first, while its build job was queued, and after the cancellation" \
  "$(is "$(count dispatch-calls)|$(count list-calls)" '1|3')"
check "reads the cancelled run's jobs no more after the cancellation" "$(is "$(count jobs-calls)" 2)"
check "reads the newer run once, and its jobs until its build job succeeded" \
  "$(is "$(calls_of "$newer_run_id" run)|$(calls_of "$newer_run_id" jobs)" '1|2')"
check "makes no other call" "$(is "$(cat "$work/unexpected")" "")"

# runs-list-in-progress.json names only the dispatched run, still in progress: a script that did not
# leave out the runs it waited on would wait on it again, and read its jobs' later success.
# MOVE_READS is 7: the list is read at first, and 7 times after the cancellation with 6 pauses
# between them.
echo "case: the build job of the run it waits on is cancelled, and none of the MOVE_READS reads of the list after it names another run of SHA"
RUNS_LIST="runs-list-none.json runs-list-in-progress.json" \
  JOBS="jobs-build-cancelled.hand-made.json jobs-47589722506.json" \
  drive fixture-branch "$head_sha" accepted run-queued.json
check "exits 1" "$(is "$status" 1)"
check "prints one ::error:: line" "$(is "$(error_count)" 1)"
check "  the build job's, naming the run and its conclusion, cancelled" \
  "$(error_names "build job of worker-image.yaml run $run_id of $head_sha" "completed with conclusion cancelled, not success")"
check "reads the list at first and seven times after the cancellation, and waits on no run after it" \
  "$(is "$(count list-calls)|$(count jobs-calls)|$(count run-calls)" '8|1|1')"
check "  with six pauses of WAIT_SECONDS between those seven reads, and one dispatch" \
  "$(is "$(tr '\n' ' ' < "$work/sleeps")|$(count dispatch-calls)" '0 0 0 0 0 0 |1')"
check "  printing the runs each of the seven reads listed" \
  "$(is "$(grep -c "^worker-image.yaml's dispatched runs of $head_sha (read [1-7] of 7 after the cancellation), newest first: $run_id (in_progress, null)\$" <<<"$out" || true)" 7)"
check "makes no other call" "$(is "$(cat "$work/unexpected")" "")"

# MOVES_MAX is 3: the dispatched run and the three newer runs the list read again names are each
# cancelled, and the script waits on each of the newer ones in turn, the oldest first.
echo "case: the build jobs of the run it waits on and of the MOVES_MAX runs it then waits on are each cancelled"
RUNS_LIST="runs-list-none.json runs-list-three-newer-in-progress.hand-made.json" \
  JOBS="jobs-build-cancelled.hand-made.json" OTHER_JOBS="jobs-build-cancelled.hand-made.json" \
  drive fixture-branch "$head_sha" accepted run-queued.json
check "exits 1" "$(is "$status" 1)"
check "prints one ::error:: line" "$(is "$(error_count)" 1)"
check "  naming each run it waited on, in turn, the oldest listed first" \
  "$(contains "$out" "^::error::.* runs $run_id, 48520149222, 48520251307, 48520315144 of $head_sha")"
check "names each of the MOVES_MAX moves" \
  "$(is "$(grep -c "^the build job of worker-image.yaml run .*cancelled.* waiting instead on" <<<"$out" || true)" 3)"
check "reads the list at first and after each of the first three cancellations, not after the fourth" \
  "$(is "$(count list-calls)" 4)"
check "reads each newer run once, and its jobs once" \
  "$(is "$(calls_of 48520315144 run)$(calls_of 48520315144 jobs)$(calls_of 48520251307 run)$(calls_of 48520251307 jobs)$(calls_of 48520149222 run)$(calls_of 48520149222 jobs)" 111111)"
check "dispatches once, and makes no other call" "$(is "$(count dispatch-calls)|$(cat "$work/unexpected")" '1|')"

# The list read again names no run to wait on at the first six reads after the cancellation (none,
# or only the run it waited on), and a newer run of SHA in progress at the seventh, the last read
# MOVE_READS allows.
echo "case: the build job of the run it waits on is cancelled, and a newer run of SHA is listed only at the last read MOVE_READS allows"
RUNS_LIST="runs-list-none.json runs-list-none.json runs-list-in-progress.json runs-list-none.json runs-list-in-progress.json runs-list-none.json runs-list-in-progress.json runs-list-newer-in-progress.hand-made.json" \
  JOBS="jobs-build-cancelled.hand-made.json jobs-47589722506.json" OTHER_JOBS="jobs-47589722506-published.hand-made.json" \
  drive fixture-branch "$head_sha" accepted run-queued.json
check "exits 0, on the success of the newer run's build job" "$(is "$status" 0)"
check "prints no ::error:: line" "$(is "$(contains "$out" '^::error::')" false)"
check "names both runs: the one whose build job was cancelled, and the one it waits on instead" \
  "$(contains "$out" "^the build job of worker-image.yaml run $run_id .*cancelled.* worker-image.yaml run $newer_run_id")"
check "reads the list at first and seven times after the cancellation" "$(is "$(count list-calls)" 8)"
check "  with six pauses of WAIT_SECONDS between those seven reads, and no other pause" \
  "$(is "$(tr '\n' ' ' < "$work/sleeps")" '0 0 0 0 0 0 ')"
check "  printing each read's runs: none at the first" \
  "$(contains "$out" "^worker-image.yaml's dispatched runs of $head_sha (read 1 of 7 after the cancellation), newest first: none\$")"
check "  only the run it waited on at the second" \
  "$(contains "$out" "^worker-image.yaml's dispatched runs of $head_sha (read 2 of 7 after the cancellation), newest first: $run_id (in_progress, null)\$")"
check "  and the newer run and that one at the seventh" \
  "$(contains "$out" "^worker-image.yaml's dispatched runs of $head_sha (read 7 of 7 after the cancellation), newest first: $newer_run_id (in_progress, null), $run_id (in_progress, null)\$")"
check "reads the newer run and its jobs once each, the cancelled run's jobs no more, and dispatches once" \
  "$(is "$(calls_of "$newer_run_id" run)|$(calls_of "$newer_run_id" jobs)|$(count jobs-calls)|$(count dispatch-calls)" '1|1|1|1')"
check "makes no other call" "$(is "$(cat "$work/unexpected")" "")"

# After a cancellation the list can hold the run that holds the commit's group, in progress, and a
# newer one pending behind it, queued, which a still newer run can cancel in turn: the script waits
# on the older one.
echo "case: the list read again after a cancellation holds an older run in progress and a newer one queued"
RUNS_LIST="runs-list-none.json runs-list-queued-in-progress.hand-made.json" \
  JOBS="jobs-build-cancelled.hand-made.json" OTHER_JOBS="jobs-47589722506-published.hand-made.json" \
  drive fixture-branch "$head_sha" accepted run-queued.json
check "exits 0, on the success of the older run's build job" "$(is "$status" 0)"
check "waits instead on 48520251307, the older run, in progress" \
  "$(contains "$out" "^the build job of worker-image.yaml run $run_id .*cancelled.* waiting instead on worker-image.yaml run 48520251307")"
check "reads that run and its jobs once each, and neither of 48520315144, the newer one, queued" \
  "$(is "$(calls_of 48520251307 run)|$(calls_of 48520251307 jobs)|$(calls_of 48520315144 run)|$(calls_of 48520315144 jobs)" '1|1|0|0')"
check "makes no other call" "$(is "$(cat "$work/unexpected")" "")"

# A run of SHA whose build job published built or kept its image: the script ends the wait at it,
# after one read of its jobs, and waits on neither the older run in progress nor the newer one
# queued, whose reads the case counts.
echo "case: the list read again after a cancellation holds a published run, an older run in progress and a newer one queued"
RUNS_LIST="runs-list-none.json runs-list-queued-success-in-progress.hand-made.json" \
  JOBS="jobs-build-cancelled.hand-made.json" OTHER_JOBS="jobs-build-success-attest-queued.hand-made.json" \
  drive fixture-branch "$head_sha" accepted run-queued.json
check "exits 0" "$(is "$status" 0)"
check "names 48520251307 as a successful build of SHA in another run" \
  "$(contains "$out" "^worker-image.yaml run 48520251307 is a successful build of $head_sha in another run")"
check "prints no ::error:: line" "$(is "$(contains "$out" '^::error::')" false)"
check "reads the list twice and that run's jobs once, and neither other run nor its jobs" \
  "$(is "$(count list-calls)|$(calls_of 48520251307 jobs)|$(calls_of 48520251307 run)|$(calls_of 48520149222 run)$(calls_of 48520149222 jobs)$(calls_of 48520315144 run)$(calls_of 48520315144 jobs)" '2|1|0|0000')"
check "makes no other call" "$(is "$(cat "$work/unexpected")" "")"

# GitHub runs one build of a commit at a time, so a build job that has not started can wait behind
# another run's build of SHA, which can succeed first. A script that kept waiting would read its own
# build job's failure next.
echo "case: a build job that has not started while another run of SHA the list names has published"
RUNS_LIST="runs-list-none.json runs-list-newer-success.hand-made.json" \
  JOBS="jobs-build-queued.hand-made.json jobs-46778929729.json" \
  OTHER_JOBS="jobs-build-success-attest-queued.hand-made.json" \
  drive fixture-branch "$head_sha" accepted run-queued.json
check "a queued build job exits 0" "$(is "$status" 0)"
check "  naming 48520315144 as a successful build of SHA in another run" \
  "$(contains "$out" "^worker-image.yaml run 48520315144 is a successful build of $head_sha in another run")"
check "  printing no ::error:: line" "$(is "$(contains "$out" '^::error::')" false)"
check "  after one read of its jobs and one more of the list, with no pause" \
  "$(is "$(count jobs-calls)|$(count list-calls)|$(count sleeps)" '1|2|0')"
check "  reading that run's jobs once and that run never, dispatching once, and making no other call" \
  "$(is "$(calls_of 48520315144 jobs)|$(calls_of 48520315144 run)|$(count dispatch-calls)|$(cat "$work/unexpected")" '1|0|1|')"
# A run whose jobs list no build job yet has no build waiting in the commit's group, so that round
# reads the run alone, to tell whether it ended, and the list is read from the round that lists a
# build job that has not started.
RUNS_LIST="runs-list-none.json runs-list-newer-success.hand-made.json" \
  JOBS="jobs-none.hand-made.json jobs-build-queued.hand-made.json jobs-46778929729.json" \
  OTHER_JOBS="jobs-build-success-attest-queued.hand-made.json" \
  drive fixture-branch "$head_sha" accepted run-queued.json
check "jobs that list no build job yet, then a queued one, exit 0" "$(is "$status" 0)"
check "  naming 48520315144 as a successful build of SHA in another run" \
  "$(contains "$out" "^worker-image.yaml run 48520315144 is a successful build of $head_sha in another run")"
check "  making two reads in the first round, its jobs and the run, and three in the next: its jobs, the list and that run's jobs" \
  "$(is "$(reads_per_round)" '2 3')"
check "  so its jobs twice, the run and the list each at first and once in a round, with one pause" \
  "$(is "$(count jobs-calls)|$(count run-calls)|$(count list-calls)|$(count sleeps)" '2|2|2|1')"
check "  making no other call" "$(is "$(cat "$work/unexpected")" "")"

# Once its build job has started, the script reads no list and waits on that build job alone.
echo "case: a build job in progress while another run of SHA the list names has completed with success"
RUNS_LIST="runs-list-none.json runs-list-newer-success.hand-made.json" \
  JOBS="jobs-build-in-progress.hand-made.json jobs-47589722506-published.hand-made.json" \
  drive fixture-branch "$head_sha" accepted run-queued.json
check "exits 0, on its own build job's success" "$(is "$status" 0)"
check "  printing that build job's success" "$(contains "$out" "^worker-image.yaml run $run_id's build job built")"
check "  and no other run's" "$(is "$(contains "$out" 'is a successful build of')" false)"
check "reads the list once, at first, and the jobs twice, with one pause" \
  "$(is "$(count list-calls)|$(count jobs-calls)|$(count sleeps)" '1|2|1')"
check "makes no other call" "$(is "$(cat "$work/unexpected")" "")"

# While its build job has not started, the script waits on the holder too: the oldest other run of
# SHA queued or in progress that it has not waited on, since a successful build job of SHA built
# or kept its image, and the holder completes only after its attest job. The list read in the
# round the build job is queued names that run, 48520315144, in progress, and the later rounds
# read that run's jobs instead of the list. A script that kept waiting would read its own build
# job's failure.
holder_id=48520315144
holder_url="https://github.com/$repo/actions/runs/$holder_id"
echo "case: a build job queued behind another run of SHA in progress, whose build job succeeds while its attest job is queued"
RUNS_LIST="runs-list-none.json runs-list-newer-in-progress.hand-made.json" \
  JOBS="jobs-build-queued.hand-made.json jobs-build-queued.hand-made.json jobs-46778929729.json" \
  OTHER_JOBS="jobs-build-success-attest-queued.hand-made.json" \
  drive fixture-branch "$head_sha" accepted run-queued.json
check "exits 0, on that run's build job's success, though the run is in progress" "$(is "$status" 0)"
check "prints the holder run ID, build job ID and build job URL on one line" \
  "$(contains "$(grep -F -- "$holder_id" <<<"$out" | grep -F -- "$build_job_url" || true)" \
    '[[:space:]]145892998128[[:space:]]')"
check "  and that run's html_url" \
  "$(contains "$out" "^run $holder_id is a run of $head_sha whose build job succeeded, so this job waits no more on run $run_id.*; the run: $holder_url\$")"
check "  printing no ::error:: line" "$(is "$(contains "$out" '^::error::')" false)"
check "names that run as the oldest other run of SHA queued or in progress, once the list names it" \
  "$(contains "$out" "^worker-image.yaml run $holder_id is the oldest dispatched build of $head_sha listed that is queued or in progress and that this job has not waited on, while run $run_id's build job has not started;.*: $holder_url\$")"
check "makes two reads in each round: its jobs and the list, then its jobs and that run's jobs" \
  "$(is "$(reads_per_round)" '2 2')"
check "  so the list twice, that run's jobs once and that run never, with one pause" \
  "$(is "$(count list-calls)|$(calls_of "$holder_id" jobs)|$(calls_of "$holder_id" run)|$(count sleeps)" '2|1|0|1')"
check "dispatches once, and makes no other call" "$(is "$(count dispatch-calls)|$(cat "$work/unexpected")" '1|')"

echo "case: a build job queued behind another run of SHA whose build job is in progress, then succeeds"
RUNS_LIST="runs-list-none.json runs-list-newer-in-progress.hand-made.json" \
  JOBS="jobs-build-queued.hand-made.json jobs-build-queued.hand-made.json jobs-build-queued.hand-made.json jobs-46778929729.json" \
  OTHER_JOBS="jobs-build-in-progress.hand-made.json jobs-build-success-attest-queued.hand-made.json" \
  drive fixture-branch "$head_sha" accepted run-queued.json
check "goes on waiting while that run's build job is in progress, printing it" \
  "$(contains "$out" "^run $run_id's build job is queued, and run $holder_id's build job 145892998128 is in_progress: $build_job_url; reading")"
check "  with a pause after each round before that build job's success" "$(is "$(tr '\n' ' ' < "$work/sleeps")" '0 0 ')"
check "exits 0 in the round that build job has succeeded" "$(is "$status" 0)"
check "makes two reads in each round: its jobs and the list, then twice its jobs and that run's jobs" \
  "$(is "$(reads_per_round)" '2 2 2')"
check "  so the list twice, that run's jobs twice and that run never" \
  "$(is "$(count list-calls)|$(calls_of "$holder_id" jobs)|$(calls_of "$holder_id" run)" '2|2|0')"
check "prints no ::error:: line, dispatches once, and makes no other call" \
  "$(is "$(contains "$out" '^::error::')|$(count dispatch-calls)|$(cat "$work/unexpected")" 'false|1|')"

# That run's build job fails, so the next round reads the list again, which then names that run
# completed with failure and no other run queued or in progress; the build job starts and succeeds.
echo "case: a build job queued behind another run of SHA whose build job fails: the list is read again"
RUNS_LIST="runs-list-none.json runs-list-newer-in-progress.hand-made.json runs-list-newer-failure.hand-made.json" \
  JOBS="jobs-build-queued.hand-made.json jobs-build-queued.hand-made.json jobs-build-queued.hand-made.json jobs-build-in-progress.hand-made.json jobs-47589722506-published.hand-made.json" \
  OTHER_JOBS="jobs-46778929729.json" \
  drive fixture-branch "$head_sha" accepted run-queued.json
check "prints that run's build job's failure, and that the next round reads the list again" \
  "$(contains "$out" "^the build job 143111673261 of worker-image.yaml run $holder_id completed with conclusion failure, not success: $failed_build_job_url; this job reads the list of runs of $head_sha again in the next round\$")"
check "reads that run's jobs once and that run never, and the list three times: at first, before and after that failure" \
  "$(is "$(calls_of "$holder_id" jobs)|$(calls_of "$holder_id" run)|$(count list-calls)" '1|0|3')"
check "makes two reads in each round while its build job is queued, and one once it is in progress" \
  "$(is "$(reads_per_round)" '2 2 2 1 1')"
check "exits 0 on its own build job's success" "$(is "$status" 0)"
check "  printing that build job's success" "$(contains "$out" "^worker-image.yaml run $run_id's build job built")"
check "  after a pause in each of the four rounds before it" "$(is "$(tr '\n' ' ' < "$work/sleeps")" '0 0 0 0 ')"
check "prints no ::error:: line, dispatches once, and makes no other call" \
  "$(is "$(contains "$out" '^::error::')|$(count dispatch-calls)|$(cat "$work/unexpected")" 'false|1|')"

echo "case: a listed run of SHA that succeeded without publishing is passed over, and a build is dispatched"
# jobs-build-success-unpublished.hand-made.json is a dispatch with publish false, whose Record digest
# step skipped, and jobs-build-skipped-source.hand-made.json one with nats_source_candidate, whose
# build job skipped. dispatch.json names the same run id as the listed one, so the list read in the
# round the dispatched build is queued names it again, passed over and waited on.
for passed in jobs-build-success-unpublished.hand-made.json jobs-build-skipped-source.hand-made.json; do
  RUNS_LIST=runs-list-success.json \
    JOBS="$passed jobs-build-queued.hand-made.json jobs-build-success-attest-queued.hand-made.json" \
    drive legion/INFRA-7989 "$head_sha" accepted run-queued.json
  check "$passed: exits 0, on the dispatched run's build job" "$(is "$status" 0)"
  check "$passed: passes the listed run over" \
    "$(contains "$out" "^worker-image.yaml run $run_id of $head_sha completed with success, but its build job, .*, published no image of $head_sha")"
  check "$passed: reuses nothing, and dispatches once" \
    "$(is "$(contains "$out" '^reusing worker-image.yaml run ')|$(count dispatch-calls)" 'false|1')"
  check "$passed: reads the listed run's jobs once, then the dispatched run's to its build job's success" \
    "$(is "$(count jobs-calls)|$(count list-calls)" '3|2')"
  check "$passed: makes no other call" "$(is "$(cat "$work/unexpected")" "")"
done

echo "case: a self-dispatched build succeeds while its Record digest step skipped"
RUNS_LIST=runs-list-none.json \
  JOBS="jobs-build-success-unpublished.hand-made.json jobs-47589722506-published.hand-made.json" \
  drive legion/INFRA-7989 "$head_sha" accepted run-in-progress.json
check "exits 1" "$(is "$status" 1)"
check "prints one ::error:: line" "$(is "$(error_count)" 1)"
check "  naming the run and its Record digest step" \
  "$(error_names "worker-image.yaml run $run_id of $head_sha" "Record digest step did not")"
check "reads the jobs and list once, and dispatches only once" \
  "$(is "$(count jobs-calls)|$(count list-calls)|$(count dispatch-calls)" '1|1|1')"
check "makes no other call" "$(is "$(cat "$work/unexpected")" "")"

# The holder's build job succeeds while its Record digest step skipped, so it is passed over: the
# later lists still name it in progress, and the script reads its jobs no more.
echo "case: a holder whose build job succeeds without publishing is passed over"
RUNS_LIST="runs-list-none.json runs-list-newer-in-progress.hand-made.json" \
  JOBS="jobs-build-queued.hand-made.json jobs-build-queued.hand-made.json jobs-build-queued.hand-made.json jobs-build-queued.hand-made.json jobs-build-success-attest-queued.hand-made.json" \
  OTHER_JOBS="jobs-build-success-unpublished.hand-made.json" \
  drive fixture-branch "$head_sha" accepted run-queued.json
check "exits 0, on its own build job's success" "$(is "$status" 0)"
check "  printing that build job's success" "$(contains "$out" "^worker-image.yaml run $run_id's build job built")"
check "prints that the holder recorded no digest and is passed over" \
  "$(contains "$out" "^the build job 145892998128 of worker-image.yaml run $holder_id completed with conclusion success and recorded no digest")"
check "reads the holder's jobs once and the holder never, and the list four times" \
  "$(is "$(calls_of "$holder_id" jobs)|$(calls_of "$holder_id" run)|$(count list-calls)" '1|0|4')"
check "makes two reads in each round but the last" "$(is "$(reads_per_round)" '2 2 2 2 1')"
check "prints no ::error:: line, dispatches once, and makes no other call" \
  "$(is "$(contains "$out" '^::error::')|$(count dispatch-calls)|$(cat "$work/unexpected")" 'false|1|')"

echo "case: a reused live nonpublishing run is passed over for an existing publishing run"
for ineligible in jobs-build-success-unpublished.hand-made.json jobs-build-skipped-source.hand-made.json; do
  RUNS_LIST=runs-list-newer-in-progress.hand-made.json JOBS="$ineligible" \
    OTHER_JOBS="jobs-build-success-attest-queued.hand-made.json jobs-build-success-unpublished.hand-made.json" \
    drive fixture-branch "$head_sha" accepted run-in-progress.json
  check "$ineligible: exits 0 on the other run's published build" "$(is "$status" 0)"
  check "$ineligible: passes over the reused run" \
    "$(contains "$out" "^worker-image.yaml run $run_id of $head_sha was reused, but its build job completed .* without publishing:")"
  check "$ineligible: selects the other run without dispatching" \
    "$(is "$(calls_of "$holder_id" run)|$(calls_of "$holder_id" jobs)|$(count dispatch-calls)" '1|1|0')"
  check "$ineligible: reads each run's head and jobs once, and the list twice" \
    "$(is "$(count run-calls)|$(count jobs-calls)|$(count list-calls)" '1|1|2')"
  check "$ineligible: no error or unexpected call" \
    "$(is "$(error_count)|$(cat "$work/unexpected")" '0|')"
done

# Only the older manual run is listed. Its id differs from the run the dispatch answer names,
# so a second read of that manual run cannot masquerade as the replacement's publishing build.
jq --argjson id "$holder_id" \
  '.workflow_runs |= map(select(.id == $id)) | .total_count = 1' \
  "$fixtures/runs-list-newer-in-progress.hand-made.json" > "$work/reused-live-only.json"
echo "case: a reused live nonpublishing run is passed over and a publishing build is dispatched"
for ineligible in jobs-build-success-unpublished.hand-made.json jobs-build-skipped-source.hand-made.json; do
  RUNS_LIST="$work/reused-live-only.json" OTHER_JOBS="$ineligible" \
    JOBS="jobs-build-success-attest-queued.hand-made.json jobs-build-success-unpublished.hand-made.json" \
    drive fixture-branch "$head_sha" accepted run-in-progress.json
  check "$ineligible: exits 0 on the replacement's published build" "$(is "$status" 0)"
  check "$ineligible: the old run's head and jobs are read once" \
    "$(is "$(calls_of "$holder_id" run)|$(calls_of "$holder_id" jobs)" '1|1')"
  check "$ineligible: dispatches once after two complete list reads" \
    "$(is "$(count dispatch-calls)|$(count list-calls)" '1|2')"
  check "$ineligible: checks the replacement head and its own publishing job" \
    "$(is "$(count run-calls)|$(count jobs-calls)" '1|1')"
  check "$ineligible: names the replacement's publishing success" \
    "$(contains "$out" "^worker-image.yaml run $run_id's build job built")"
  check "$ineligible: no error or unexpected call" \
    "$(is "$(error_count)|$(cat "$work/unexpected")" '0|')"
done

echo "case: a replacement dispatch after an ineligible reused run builds a moved ref"
RUNS_LIST="$work/reused-live-only.json" OTHER_JOBS=jobs-build-skipped-source.hand-made.json \
  JOBS=jobs-build-success-attest-queued.hand-made.json \
  drive fixture-branch "$head_sha" accepted run-success-other-sha.json
check "fails on the two distinct heads" \
  "$(is "$status|$(error_names "$head_sha" "$other_sha")" '1|true')"
check "one dispatch, and no read of its jobs after the head mismatch" \
  "$(is "$(count dispatch-calls)|$(count run-calls)|$(count jobs-calls)" '1|1|0')"
check "no unexpected call" "$(is "$(cat "$work/unexpected")" "")"

echo "case: the list after an ineligible reused run is incomplete"
printf '%s\n' '{"total_count":1,"workflow_runs":[]}' > "$work/reselection-incomplete.json"
RUNS_LIST="$work/reused-live-only.json $work/reselection-incomplete.json" \
  OTHER_JOBS=jobs-build-success-unpublished.hand-made.json \
  drive fixture-branch "$head_sha" accepted run-in-progress.json
check "fails with the completeness cause" \
  "$(is "$status|$(contains "$out" 'incomplete workflow-run list')" '1|true')"
check "reads the list twice, with no dispatch" \
  "$(is "$(count list-calls)|$(count dispatch-calls)" '2|0')"
check "the reused run's jobs are read only once" "$(is "$(calls_of "$holder_id" jobs)" 1)"
check "no unexpected call" "$(is "$(cat "$work/unexpected")" "")"

echo "case: reselection never sends a second dispatch after its publishing run was cancelled"
RUNS_LIST="runs-list-none.json runs-list-newer-in-progress.hand-made.json" \
  JOBS=jobs-build-cancelled.hand-made.json OTHER_JOBS=jobs-build-skipped-source.hand-made.json \
  drive fixture-branch "$head_sha" accepted run-in-progress.json
check "fails instead of redispatching" \
  "$(is "$status|$(error_names "$head_sha" 'already dispatched')" '1|true')"
check "one dispatch and three list reads" "$(is "$(count dispatch-calls)|$(count list-calls)" '1|3')"
check "the reused skipped run's head and jobs are each read once" \
  "$(is "$(calls_of "$holder_id" run)|$(calls_of "$holder_id" jobs)" '1|1')"
check "no unexpected call" "$(is "$(cat "$work/unexpected")" "")"

summary "dispatch-worker-image.sh"
