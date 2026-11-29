#!/usr/bin/env bash
# The merge-group runs the queue no longer needs, force-cancelled, in one of two acts. Each reads
# the run list of ci.yaml's merge_group runs, hands it to .github/scripts/merge-group-cancels.sh,
# which decides and prints one `cancel <run id>` line per run in the order to act on them, and
# makes one force-cancel call per line.
#
# Who runs it:
#   * the second of the two steps of .github/workflows/ci.yaml's cancel-started job, after its
#     checkout: the started act, over the groups the queue has replaced. The job's `# why:` line
#     names the notes section that says what that act is for and the rules the job follows;
#   * the one step of .github/workflows/merge-group-removed.yaml after its checkout, with
#     REMOVED_REF set: the removal act, over the runs of the group whose branch the queue deleted.
#     .github/ci-notes/merge-group-removed.md says why it runs on the `delete` event;
#   * a person, for a dry run of the removal act (DRY_RUN=1, which makes no write).
# Both workflows check out with `sparse-checkout: .github`, so this script and the ones it runs
# are in the checkout when the step runs.
#
# The started act takes no argument and reads three variables its step's own `env:` map sets:
# GH_TOKEN, the run's own token, for `gh`; and HEAD_BRANCH and RUN_ID, this run's queue branch and
# id, which merge-group-cancels.sh reads beside the RUNS this script exports. A cancel that fails
# leaves a warning and not a red job: the run it names may have completed between the list and the
# call.
#
# The removal act reads GH_TOKEN and REMOVED_REF, the deleted branch with no refs/heads/, and
# DRY_RUN. It lists that branch's merge-group runs; with none unfinished it says so and makes no
# other call. Otherwise it reads the branch and its base (`git ls-remote` of
# $GITHUB_SERVER_URL/$GITHUB_REPOSITORY.git) twice, 10 seconds apart, counts an unfinished run
# merged when the base's tip at the second read contains its head (the compare API answers
# `identical` or `ahead`), and hands the list, both reads and the merged heads to
# merge-group-cancels.sh's removal mode. Before each force-cancel it writes `cancel <run id>` on a
# line of its own, and after GitHub accepted it `cancelled <run id>`, which is how
# `.github/scripts/cancel-started-act.sh report` tells this act's cancels from other ones; DRY_RUN=1
# prints `would cancel <run id>` instead and makes no write. A
# list or a read GitHub still refuses after the ladder ends the job red with
# `::error::UNKNOWN: read refused: <the read>` and cancels nothing, and so does a read that lists
# no base branch. A force-cancel answered 409 warns (the run completed between the list and the
# call); any other refusal, a 403 for a missing scope above all, fails the job naming the run.
#
# The runner sets $GITHUB_REPOSITORY, which every `gh` call names, and $GITHUB_SERVER_URL, for
# every step. The list and each read go through gh-read.sh's gh_read, its three-attempt ladder over
# gh_wait_reset, so one refusal GitHub lifts by itself is read again rather than failing the merge
# group: merge-group run 45467602844 (pull request #5331's second group) went red whole when the
# list answered HTTP 500 once, in job 138706588845. Each cancel goes through gh_wait_reset alone,
# which waits out a spent API budget within the step's JOB_TIMEOUT_MINUTES and fails by name past
# it. Its tests are in cancel-started-act.test.sh, which ci.yaml's test job runs.
#
# `report <since>` is the proof of the removal act, for a person: it counts the merge-queue
# branches deleted since <since>, an RFC3339 UTC time, the canceller runs that acted on them, and
# each cancel's latency. CANCELLER_WORKFLOW names the canceller's workflow file
# (merge-group-removed.yaml when unset). Every `gh` call names the repository. Its reads:
#   read 2  ci.yaml's merge-group runs created since <since>, in --created windows of 12 hours
#           (GitHub returns at most 1,000 runs for a filtered list, so a window that returns 1,000
#           is UNKNOWN); a range includes both its ends, so runs are counted once, by databaseId;
#   read 1  the refs of $GITHUB_SERVER_URL/$GITHUB_REPOSITORY.git: refs/heads/main and every
#           gh-readonly-queue branch. It is made after read 2, so a group the queue built after
#           the run list was read is never counted as deleted; a read that lists no
#           refs/heads/main saw nothing and is UNKNOWN;
#   read 3  the canceller's runs, in the same windows and under the same rules, the last window
#           ending after read 1, so every branch read 1 no longer lists had its deletion's run
#           created inside it; each run is titled with the ref it was started for (its `run-name`);
#   read 4  for each cancelled ci.yaml run whose branch has a canceller run that concluded
#           `success`, and for each canceller run that concluded `failure` on a judged branch: its
#           job and the job's log. A finished job never changes, so each answer gh returned with
#           exit 0 is kept under ${XDG_CACHE_HOME:-$HOME/.cache}/legion/cancel-report/ and read
#           from there first. The first call the store does not answer is made with `gh api -i`,
#           and an X-RateLimit-Remaining below the smaller of 5,000 and half its X-RateLimit-Limit
#           is UNKNOWN: the installation's budget is shared with every other session.
# A read GitHub still refuses after the ladder is UNKNOWN, naming the read and gh's words: a read
# 3 of a workflow that is not on the default branch is GitHub's 404, never a list of no runs.
#
# It prints `deleted <n>` (the queue branches of read 2's runs that read 1 does not list),
# `judged <j>` (those whose runs were last updated 600 s or more before read 3 began), `acted <m>`
# (the judged branches with a canceller run that concluded `success`), a `not acted` line for
# each judged branch whose canceller runs all concluded otherwise, with each conclusion and, for a
# `failure`, the job log's first `##[error]` line (the runner's form of `::error::`), a `missing`
# line for each judged branch with no canceller run, `non-queue deletions: <s> skipped, <o>
# other` over the canceller runs created 600 s or more before read 3 (a newer one may not have
# concluded), with each run of the other kind (the canceller's `if:` must skip a branch that is
# no queue branch), and one row per cancel the act made, found by the act's `cancelled <run id>`
# line in the canceller's log: `<branch> run=<id> acquisition=<s> processing=<s> latency=<s>`
# (acquisition: job started minus canceller run created; processing: the cancelled run's
# updatedAt minus job started). A row whose processing is above 45 s also names its cause, the
# log's first `##[warning]` line (gh-read.sh's wait for a budget) or first line naming a
# timeout, or says NO CAUSE. Then `cancels <k>` and the median latency, the median processing and
# the maximum processing; with no cancel, `UNKNOWN: no removal since <since> cancelled a run`.
# Its exit, the first that applies: 3 when a read is refused, the budget is below its floor, read 1
# lists no refs/heads/main, a window returns 1,000 runs, read 2 is empty, or no deletion can be
# judged yet; 1 when deletions were judged and none has a canceller run (the delete trigger
# starts no run); 2 when a judged branch is not acted or missing, a non-queue deletion's run did
# not conclude `skipped`, or a row says NO CAUSE; 0 otherwise.
#
# Run from the repository root, with $GITHUB_REPOSITORY set and the variables of the act:
#   .github/scripts/cancel-started-act.sh
# or, for the report, with an authenticated gh:
#   GITHUB_REPOSITORY=<owner>/<repo> .github/scripts/cancel-started-act.sh report <since>
set -euo pipefail
# shellcheck source=.github/scripts/gh-read.sh
source "$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/gh-read.sh"

# read_refused <the read>: ends the removal act red with nothing cancelled, for a list or a read
# GitHub still refused after gh-read.sh's ladder.
read_refused() {
  echo "::error::UNKNOWN: read refused: $1, at every attempt gh-read.sh made, so no run of $REMOVED_REF is cancelled" >&2
  exit 1
}

# base_tip <read> <base>: the commit a `git ls-remote` read names for refs/heads/<base>, or nothing.
base_tip() {
  local sha ref
  while IFS=$'\t' read -r sha ref; do
    [ "$ref" != "refs/heads/$2" ] || echo "$sha"
  done <<<"$1"
}

removal_act() {
  local runs heads remote base first second tip head answer acts act id words status=0 refused failed=''
  local -a merged=()
  # The `--limit` is 20: one branch names one group, and the queue builds a group again under the
  # same name only after it removed the last one.
  runs=$(gh_read gh run list --repo "$GITHUB_REPOSITORY" --workflow ci.yaml --event merge_group \
    --branch "$REMOVED_REF" --limit 20 --json databaseId,headBranch,headSha,status,createdAt) ||
    read_refused "the list of ci.yaml merge-group runs of $REMOVED_REF"
  heads=$(jq -r '[.[] | select(.status != "completed") | .headSha] | unique | .[]' <<<"$runs")
  if [ -z "$heads" ]; then
    echo "no ci.yaml merge-group run of $REMOVED_REF is still going, so nothing is cancelled"
    return
  fi
  remote=${GITHUB_SERVER_URL:-https://github.com}/$GITHUB_REPOSITORY.git
  base=${REMOVED_REF#gh-readonly-queue/}
  base=${base%/pr-*}
  # `timeout --verbose` writes a line naming the timeout when a read hangs past 30 s, which is the
  # cause the report prints for a slow cancel; a plain `timeout` ends the read with no word at all.
  first=$(gh_read timeout --verbose 30 git ls-remote "$remote" "refs/heads/$REMOVED_REF" "refs/heads/$base") ||
    read_refused "the first read of refs/heads/$REMOVED_REF and refs/heads/$base from $remote"
  # Two reads, so a branch the queue deletes and makes again within seconds is not read as gone.
  sleep 10
  second=$(gh_read timeout --verbose 30 git ls-remote "$remote" "refs/heads/$REMOVED_REF" "refs/heads/$base") ||
    read_refused "the second read of refs/heads/$REMOVED_REF and refs/heads/$base from $remote"
  tip=$(base_tip "$second" "$base")
  # With no base tip there is nothing to compare with: merge-group-cancels.sh says UNKNOWN for it.
  if [ -n "$tip" ]; then
    for head in $heads; do
      answer=$(gh_read gh api "repos/$GITHUB_REPOSITORY/compare/$head...$tip" --jq .status) ||
        read_refused "the comparison of $head with $base's tip $tip"
      case $answer in
        identical | ahead) merged+=("$head") ;;
      esac
    done
  fi
  acts=$(RUNS=$runs READ_FIRST=$first READ_SECOND=$second MERGED="${merged[*]}" \
    .github/scripts/merge-group-cancels.sh) || status=$?
  if [ "$status" = 3 ]; then
    echo "::error::UNKNOWN: a read of the refs listed no refs/heads/$base, so no run of $REMOVED_REF is cancelled" >&2
    exit 1
  elif [ "$status" != 0 ]; then
    exit "$status"
  fi
  words=$(mktemp)
  while read -r act id; do
    [ "$act" = cancel ] || continue
    if [ "${DRY_RUN:-}" = 1 ]; then
      echo "would cancel $id"
      continue
    fi
    # Logged before the call, so the log names every run the act tried to cancel; `cancelled
    # <id>`, after GitHub accepted it, is the line the report attributes this act's cancels by.
    echo "cancel $id"
    refused=0
    gh_wait_reset --stderr "$words" gh api --silent --method POST \
      "repos/$GITHUB_REPOSITORY/actions/runs/$id/force-cancel" < /dev/null || refused=$?
    cat "$words" >&2
    if [ "$refused" = 0 ]; then
      echo "cancelled $id"
      continue
    elif grep -q 'HTTP 409' "$words"; then
      echo "::warning::force-cancel of run $id was answered 409: the run completed between the list and the call"
    else
      echo "::error::force-cancel of run $id failed: $(head -n 1 "$words")" >&2
      failed=1
    fi
  done <<<"$acts"
  rm -f "$words"
  [ -z "$failed" ] || exit 1
}

# utc <epoch>: that second as an RFC3339 UTC time.
utc() { date -u -d "@$1" +%Y-%m-%dT%H:%M:%SZ; }

# report_unknown <why>: ends the report UNKNOWN, with exit 3.
report_unknown() {
  echo "UNKNOWN: $1"
  exit 3
}

# report_read <what it reads> <file> <command>...: the command through gh_read, its stdout in the
# file. A command GitHub still refused after the ladder ends the report UNKNOWN, naming the read
# and gh's last words.
report_read() {
  local what=$1 file=$2 words
  shift 2
  if gh_read "$@" > "$file" 2> "$report_dir/words"; then
    cat "$report_dir/words" >&2
    return 0
  fi
  cat "$report_dir/words" >&2
  words=$(grep -v '^[[:space:]]*$' "$report_dir/words" | tail -n 1) || true
  report_unknown "$what refused: ${words:-gh printed nothing}"
}

# report_keep <answer> <path>: keeps an answer gh returned with exit 0 in the store.
report_keep() {
  cp "$1" "$2.$$"
  mv "$2.$$" "$2"
}

# report_probe <canceller run id>: the first read-4 call the store does not answer, the run's jobs
# with `gh api -i`, whose X-RateLimit-Remaining must reach the smaller of 5,000 and half its
# X-RateLimit-Limit, the calls an hour the shared budget keeps for other sessions. Keeps the jobs answer.
report_probe() {
  local header limit='' remaining='' reset='' floor
  report_read "read 4 (the job of $report_canceller run $1)" "$report_dir/probe" \
    gh api -i "repos/$GITHUB_REPOSITORY/actions/runs/$1/jobs" --jq "$report_job_jq"
  report_probed=1
  {
    while IFS= read -r header; do
      header=${header%$'\r'}
      [ -n "$header" ] || break
      case ${header,,} in
        x-ratelimit-limit:*) limit=${header#*:} ;;
        x-ratelimit-remaining:*) remaining=${header#*:} ;;
        x-ratelimit-reset:*) reset=${header#*:} ;;
      esac
    done
    cat > "$report_dir/job"
  } < "$report_dir/probe"
  limit=${limit// /} remaining=${remaining// /} reset=${reset// /}
  [[ $remaining =~ ^[0-9]+$ && $limit =~ ^[0-9]+$ ]] ||
    report_unknown "read 4's first answer (the job of $report_canceller run $1) carried no X-RateLimit-Limit and X-RateLimit-Remaining, so the API budget is unread"
  # The smaller of 5,000 and half the hour's limit: 5,000 for a 15,000-call installation token,
  # 2,500 for a 5,000-call one.
  floor=$((limit / 2 < 5000 ? limit / 2 : 5000))
  if [ "$remaining" -lt "$floor" ]; then
    [[ $reset =~ ^[0-9]+$ ]] && reset=$(utc "$reset") || reset="its reset"
    report_unknown "GitHub API budget at $remaining of $limit, below $floor; run the report again after $reset"
  fi
  report_keep "$report_dir/job" "$report_store/run-$1.job"
}

# report_job <canceller run id>: sets job_id and job_started from the run's first job, out of the
# store or from GitHub. Returns 1, with both empty, when the run holds no job.
report_job() {
  local stored=$report_store/run-$1.job
  if [ ! -e "$stored" ]; then
    if [ -z "$report_probed" ]; then
      report_probe "$1"
    else
      report_read "read 4 (the job of $report_canceller run $1)" "$report_dir/job" \
        gh api "repos/$GITHUB_REPOSITORY/actions/runs/$1/jobs" --jq "$report_job_jq"
      report_keep "$report_dir/job" "$stored"
    fi
  fi
  IFS=$'\t' read -r job_id job_started < "$stored" || true
  if ! [[ $job_id =~ ^[0-9]+$ && -n $job_started ]]; then
    job_id='' job_started=''
    return 1
  fi
}

# report_log <canceller run id> <job id>: sets log_file to the job's log, out of the store or from
# GitHub. gh refuses to print a job log without --allow-escape-sequences: the runner writes each
# `run:` step's script line in colour.
report_log() {
  log_file=$report_store/job-$2.log
  [ ! -e "$log_file" ] || return 0
  [ -n "$report_probed" ] || report_probe "$1"
  report_read "read 4 (the log of job $2 of $report_canceller run $1)" "$report_dir/log" \
    gh api --allow-escape-sequences "repos/$GITHUB_REPOSITORY/actions/jobs/$2/logs"
  report_keep "$report_dir/log" "$log_file"
}

# first_line <pattern> <log>: the log's first line holding that fixed text, its timestamp off.
first_line() {
  grep -m 1 -F -- "$1" "$2" | sed -E 's/^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9:.]+Z //' || true
}

# median: the median of the numbers on stdin, one a line.
median() { jq -s 'sort | if length % 2 == 1 then .[length / 2 | floor] else (.[length / 2 - 1] + .[length / 2]) / 2 end'; }

# The deletions, the canceller runs and the cancel candidates, from reads 1 to 3.
read -r -d '' report_program <<'JQ' || true
def ts: sub("[.][0-9]+Z$"; "Z") | fromdateiso8601;
def queue: startswith("gh-readonly-queue/");
# A judged branch's canceller acted when one of its runs concluded success: a run whose only job
# was skipped concludes skipped, so a run alone proves nothing.
def acted: any(.runs[]; .conclusion == "success");

($listed | split("\n") | map(select(length > 0))) as $listed
| [$ci[0][] | select(.headBranch | queue)] as $runs
| $cancellers[0] as $cancellers
| ([$runs[].headBranch] | unique | map(select(IN($listed[]) | not))) as $deleted
| [$deleted[] as $branch
   | select(([$runs[] | select(.headBranch == $branch) | .updatedAt | ts] | max) <= $read3 - 600)
   | {branch: $branch,
      runs: [$cancellers[] | select(.displayTitle == $branch) | {id: .databaseId, conclusion: (.conclusion // "none yet")}]}]
  as $judged
| {
    deleted: ($deleted | length),
    judged: ($judged | length),
    acted: [$judged[] | select(acted) | .branch],
    not_acted: [$judged[] | select((.runs | length) > 0 and (acted | not))],
    missing: [$judged[] | select((.runs | length) == 0) | .branch],
    nonqueue: [$cancellers[] | select((.displayTitle | queue | not) and (.createdAt | ts) <= $read3 - 600)
               | {id: .databaseId, conclusion: (.conclusion // "none yet"), title: .displayTitle}],
    candidates: [$runs[] | select(.conclusion == "cancelled") | . as $run
                 | {branch: .headBranch, id: .databaseId, updated: (.updatedAt | ts),
                    cancellers: [$cancellers[]
                                 | select(.displayTitle == $run.headBranch and .conclusion == "success")
                                 | {id: .databaseId, created: (.createdAt | ts)}]}
                 | select((.cancellers | length) > 0)]
  }
JQ

report() {
  local since=${1:-} now start end window n=0 remote summary judged lines line branch runs ids id \
    created started run_id updated row cause acquisition processing read3 no_cause='' exit=0
  local -a windows=() latencies=() processings=()
  if ! [[ $since =~ ^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z$ ]]; then
    echo "usage: $0 report <since>, an RFC3339 UTC time such as 2026-11-29T08:00:00Z" >&2
    exit 64
  fi
  report_canceller=${CANCELLER_WORKFLOW:-merge-group-removed.yaml}
  report_store=${XDG_CACHE_HOME:-$HOME/.cache}/legion/cancel-report
  report_job_jq='.jobs[0] | [.id, .started_at] | @tsv'
  report_probed=''
  mkdir -p "$report_store"
  report_dir=$(mktemp -d)
  trap 'rm -rf "$report_dir"' EXIT
  remote=${GITHUB_SERVER_URL:-https://github.com}/$GITHUB_REPOSITORY.git

  now=$(date -u +%s)
  start=$(date -u -d "$since" +%s)
  while [ "$start" -lt "$now" ]; do
    end=$((start + 43200 < now ? start + 43200 : now))
    windows+=("$(utc "$start")..$(utc "$end")")
    start=$end
  done

  echo '[]' > "$report_dir/ci.0"
  for window in "${windows[@]}"; do
    n=$((n + 1))
    report_read "read 2 (the ci.yaml merge-group runs created $window)" "$report_dir/ci.$n" \
      gh run list --repo "$GITHUB_REPOSITORY" --workflow ci.yaml --event merge_group --created "$window" \
      --limit 1000 --json databaseId,headBranch,status,conclusion,createdAt,updatedAt
    [ "$(jq length "$report_dir/ci.$n")" -lt 1000 ] ||
      report_unknown "read 2 returned 1,000 runs for $window, the most GitHub returns for a filtered run list, so it may hold only part of that window"
  done
  jq -n '[inputs[]] | unique_by(.databaseId)' "$report_dir"/ci.* > "$report_dir/ci.json"
  [ "$(jq length "$report_dir/ci.json")" -gt 0 ] ||
    report_unknown "read 2 holds no ci.yaml merge-group run created since $since, so it names no branch to count"

  report_read "read 1 (the refs of $remote)" "$report_dir/refs" \
    timeout 30 git ls-remote "$remote" refs/heads/main 'refs/heads/gh-readonly-queue/*'
  grep -q $'\trefs/heads/main$' "$report_dir/refs" ||
    report_unknown "read 1 (the refs of $remote) listed no refs/heads/main, so it saw nothing, and every branch the queue holds would count as deleted"
  sed -n 's|^[0-9a-f]*\trefs/heads/||p' "$report_dir/refs" > "$report_dir/listed"

  # Read 3's last window ends now, after read 1, so a branch deleted between read 2 and read 1
  # has its canceller run inside it.
  read3=$(date -u +%s)
  windows[${#windows[@]} - 1]=${windows[-1]%..*}..$(utc "$read3")
  n=0
  echo '[]' > "$report_dir/cancellers.0"
  for window in "${windows[@]}"; do
    n=$((n + 1))
    report_read "read 3 (the $report_canceller runs created $window)" "$report_dir/cancellers.$n" \
      gh run list --repo "$GITHUB_REPOSITORY" --workflow "$report_canceller" --created "$window" \
      --limit 1000 --json databaseId,displayTitle,conclusion,createdAt
    [ "$(jq length "$report_dir/cancellers.$n")" -lt 1000 ] ||
      report_unknown "read 3 returned 1,000 runs for $window, the most GitHub returns for a filtered run list, so it may hold only part of that window"
  done
  jq -n '[inputs[]] | unique_by(.databaseId)' "$report_dir"/cancellers.* > "$report_dir/cancellers.json"

  summary=$(jq -n --slurpfile ci "$report_dir/ci.json" --slurpfile cancellers "$report_dir/cancellers.json" \
    --rawfile listed "$report_dir/listed" --argjson read3 "$read3" "$report_program")
  judged=$(jq .judged <<<"$summary")
  jq -r '"deleted \(.deleted)", "judged \(.judged)", "acted \(.acted | length)"' <<<"$summary"
  [ "$judged" -gt 0 ] ||
    report_unknown "no queue branch deleted since $since has runs last updated 600 s or more before read 3, so none can be judged yet"

  mapfile -t lines < <(jq -r '.not_acted[] | [.branch, ([.runs[] | "run \(.id) \(.conclusion)"] | join(", ")),
    ([.runs[] | select(.conclusion == "failure") | .id] | join(" "))] | @tsv' <<<"$summary")
  for line in "${lines[@]}"; do
    IFS=$'\t' read -r branch runs ids <<<"$line"
    echo "not acted $branch: $runs"
    for id in $ids; do
      if ! report_job "$id"; then
        echo "  run $id failure: its run holds no job"
        continue
      fi
      report_log "$id" "$job_id"
      cause=$(first_line '##[error]' "$log_file")
      echo "  run $id failure: ${cause:-its job log holds no ##[error] line}"
    done
  done
  jq -r '.missing[] | "missing \(.)"' <<<"$summary"
  jq -r '.nonqueue | "non-queue deletions: \([.[] | select(.conclusion == "skipped")] | length) skipped, \([.[] | select(.conclusion != "skipped")] | length) other",
    (.[] | select(.conclusion != "skipped") | "  run \(.id) \(.conclusion): \(.title)")' <<<"$summary"

  mapfile -t lines < <(jq -r '.candidates[] | [.branch, .id, .updated, ([.cancellers[] | "\(.id):\(.created)"] | join(" "))] | @tsv' <<<"$summary")
  for line in "${lines[@]}"; do
    IFS=$'\t' read -r branch run_id updated runs <<<"$line"
    for id in $runs; do
      created=${id#*:} id=${id%%:*}
      report_job "$id" || report_unknown "read 4 (the job of $report_canceller run $id) answered no job for a run that concluded success"
      report_log "$id" "$job_id"
      # No line anchor: each line of a stored log starts with its timestamp.
      grep -q -E "cancelled $run_id([^0-9]|\$)" "$log_file" || continue
      started=$(date -u -d "$job_started" +%s)
      acquisition=$((started - created)) processing=$((updated - started))
      row="$branch run=$run_id acquisition=$acquisition processing=$processing latency=$((acquisition + processing))"
      if [ "$processing" -gt 45 ]; then
        cause=$(first_line '##[warning]' "$log_file")
        [ -n "$cause" ] || cause=$(first_line timeout "$log_file")
        if [ -n "$cause" ]; then
          row+=" cause: $cause"
        else
          row+=" NO CAUSE"
          no_cause=1
        fi
      fi
      echo "$row"
      latencies+=($((acquisition + processing)))
      processings+=("$processing")
      break
    done
  done

  echo "cancels ${#latencies[@]}"
  if [ "${#latencies[@]}" -eq 0 ]; then
    echo "UNKNOWN: no removal since $since cancelled a run"
  else
    echo "median latency $(printf '%s\n' "${latencies[@]}" | median)"
    echo "median processing $(printf '%s\n' "${processings[@]}" | median)"
    echo "max processing $(printf '%s\n' "${processings[@]}" | jq -s max)"
  fi

  if [ "$(jq '.missing | length' <<<"$summary")" = "$judged" ]; then
    echo "the delete trigger starts no run: $judged deletions were judged, and no $report_canceller run is titled with any of them"
    exit 1
  fi
  if [ "$(jq '(.not_acted | length) + (.missing | length) + ([.nonqueue[] | select(.conclusion != "skipped")] | length)' <<<"$summary")" != 0 ] ||
    [ -n "$no_cause" ]; then
    exit=2
  fi
  exit "$exit"
}

if [ "${1:-}" = report ]; then
  report "${2:-}"
fi

if [ -n "${REMOVED_REF:-}" ]; then
  removal_act
  exit 0
fi

# The `--limit` is 100, well above the number of groups main's merge queue builds at once, and
# this pull request's own groups are among those: gh's default of 20 runs could leave an older
# group of it out of the list, and so out of the act.
RUNS=$(gh_read gh run list --repo "$GITHUB_REPOSITORY" --workflow ci.yaml \
  --event merge_group --limit 100 --json databaseId,headBranch,status,createdAt)
export RUNS
acts=$(.github/scripts/merge-group-cancels.sh)
while read -r act id; do
  [ "$act" = cancel ] || continue
  gh_wait_reset gh api --silent --method POST \
    "repos/$GITHUB_REPOSITORY/actions/runs/$id/force-cancel" ||
    echo "::warning::force-cancel of run $id failed; it may have completed already"
done <<<"$acts"
