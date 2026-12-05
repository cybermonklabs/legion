#!/usr/bin/env bash
# Helper for the ci-ok-merge-group verdict job of ci.yaml: reads the declared set of jobs the
# merge-group verdict judges, decides by one rule whether every judged job has ended, builds
# the `NEEDS` JSON input that `ci-ok.sh` reads, and holds the logic of each step of that job,
# one subcommand a step, so the job's steps in ci.yaml hold only what GitHub reads.
#
# Subcommands implemented here:
#   judged <workflows dir>
#     Reads `<dir>/ci.yaml` and every local workflow file `./.github/workflows/<f>` called by a
#     judged job, runs `ci-ok-judged.jq`, and writes the declared set (one JSON array) to stdout.
#
#   ended <declared file> <jobs file> [<replace lines file>]
#     Runs `ci-ok-ended.jq` over one full read: `<declared file>` (JSON array from `judged`),
#     `<jobs file>` (JSON array of job objects, or a `{jobs: [...]}` jobs-route page), and
#     optional `<replace lines file>` (tab-separated stdout from `ci-ok-replace.sh`, which belongs
#     to the work that runs a cancelled job again; omitted means no lines).
#     Writes one JSON object `{state, upload_dir, failed, jobs}` to stdout.
#
#   needs <ended file> [<changes outputs json file>]
#     Builds the one-line `toJSON(needs)` JSON object for `ci-ok.sh` from `<ended file>` (stdout
#     of `ended`) and optional `<changes outputs json file>` (`changes-outputs.json`, a JSON
#     object of string values). Each top-level judged job carries `result` and `outputs` (`{}`
#     for every job other than a succeeded `changes`). `replaced <conclusion> <run id>` and
#     `no-replacement <cause>` results that `ended` applied are written directly into `NEEDS`.
#
#   wait
#     The wait step of the ci-ok-merge-group job: waits in place until every judged job of this
#     merge-group run has ended by the rule above, and leaves what the verdict step reads in its
#     state directory, $RUNNER_TEMP/ci-ok-merge-group, which is also the CI_OK_REPLACE_STATE of
#     ci-ok-replace.sh: `needs` (one line, the NEEDS of ci-ok.sh), `refused` (the read, or the
#     run's bound, that leaves the verdict unable to pass, where there is one), `deadline` (the
#     run's bound, in epoch seconds), `classes` (ci-ok-classes.sh --outputs of ci.yaml),
#     `declared.json`, `created_at`, `check_suite_id`, `t0`, `jobs.json` and `ended.json` (the
#     last whole full read and the rule's answer on it), `changes-outputs.json` and
#     `changes-outputs.run` (the outputs of the changes job NEEDS takes, and the run they came
#     from), `changes-outputs-<run>.json` (the outputs of each run's changes read so far, or its
#     `.none` where a replacement run's read ahead found none), `poll/` (the kept answer of each
#     poll route), `upload_dir` (where the upload of merge-group-work was asked for),
#     `replacements.json` and `replacement-<id>.json` (the group's replacement runs, and the
#     attempt 1 of each, step 3), `lines-seen` and `nori` (the lines of ci-ok-replace.sh read so
#     far, and the jobs whose replacement was dispatched with no run id), `calls.ndjson` and
#     `reads.ndjson` (each call of ci-ok-replace.sh with its full read, its times and its lines,
#     and each full read's start and end, which the log of each replacement run reads),
#     `poll-sets.json` (what the next poll counts, step 4) and `full-reads`. It exits 0
#     whatever it found, so the verdict step always runs and fails on `refused`, or on a NEEDS that
#     is not green; it exits non-zero, writing no `needs`, only when an input below is missing or
#     ci.yaml cannot be read.
#
#     1. The run's own read, once: actions/runs/$GITHUB_RUN_ID through gh_read, each attempt cut
#        at 30 s, with no job or step limit and GH_READ_NO_BUDGET_WAIT=1, so it waits for no spent
#        API budget; it gives created_at, from which the run's bound is created_at +
#        CI_OK_WAIT_AGE_SECONDS (10,200 s, 170 minutes), and check_suite_id. Refused at every
#        attempt, the wait has no bound to wait within and no fallback: it ends at once.
#        GH_READ_DEADLINE is that bound for every later read (gh-read.sh's header), the reads of
#        ci-ok-replace.sh among them, and the wait checks the time left (_gh_read_left) before
#        each read: with none left it makes no read, and a read in flight at the bound is cut
#        there.
#     2. Its cadence, on a grid anchored at t0, the whole second the first full read starts in:
#        a full read at t0 + 60k s and a poll at t0 + 30 + 60k s. It sleeps to the earlier of the
#        next time on the grid and the run's bound, so the time a read takes moves no time of the
#        grid. A full read still running when the next falls due delays that one: it starts at
#        once when the running one ends, the log names how late, and the grid holds after it. A
#        sleep that ends a few milliseconds past its time, as a runner's does, is no such delay,
#        and the log names none. A poll that fell due during a full read runs when that read ends,
#        unless the next full read is due by then.
#     3. A full read: every jobs page of the run (actions/runs/<id>/jobs?filter=latest, 30 a
#        page) through gh_read, joined into one JSON array (`jobs.json`), then one call of
#        replace_states over it, then the rule. A read that is not whole calls neither. The
#        script's stdout holds one line for each job whose state is not its own listed
#        conclusion: `upload <dir>`, `replacing <run id|pending>`, `replaced <conclusion> <run id>`
#        or `no-replacement <cause>`, which the rule reads; its stderr, a class line for each ended
#        job, goes to the log as it is. A `no-replacement` line ends the wait on that read, before
#        any other read. An `upload` line ends `wait` with the ask for the upload (below). While a
#        line says `replacing`, the read goes on to the group's replacement runs: every page of
#        actions/workflows/ci.yaml/runs?event=workflow_dispatch&branch=<the branch's short name,
#        which GitHub's filter matches>, each page its own read, keeping each run of
#        github-actions[bot] at HEAD_SHA whose title is the replacement title of this run and
#        head (`CI replacement: run <id>, work <job>, attempt <n>, head <sha>`), and each run id a
#        line names, so a replacement no line names is kept too; then, for each kept run whose
#        attempt 1 has not been seen completed, actions/runs/<id>/attempts/1 and every page of its
#        attempts/1/jobs, never the latest attempt's. Where no line says `replacing` but a
#        `replaced` line names a run, each such run not seen completed is read so, with no list:
#        its completion and attempt-1 jobs, for the log and for changes' outputs (step 5).
#     3b. The calls on one full read. The script answers from reads of its own, which GitHub can
#        answer behind the wait's. So the wait calls it again on the same full read, with no
#        sleep, each call when the one before returns: while a run a `replacing <id>` line names
#        has completed at its attempt 1 on the wait's own read, so has each other kept
#        replacement run of the works that run covers (its title's work and the works of the jobs
#        whose lines name it), no line of those works says `replacing pending`, and every job of
#        those works in this run has ended (by the rule over this run's listing alone): the
#        script's `replacing` is then a stale read; and once on a full read, where a run of a work
#        whose lines say `replacing pending` has completed on the wait's own reads and no line
#        names it. No call comes without a sleep past two bounds: at most two calls after the
#        first on one full read, and at most one while a line says `replacing pending` or once
#        that one call for a work dispatched with no run id was made. Past them, a work the
#        script still calls `replacing` waits for the next 30-second read of the cadence (step 2):
#        the full read due, or a poll, which starts a full read at once where it finds no judged
#        job still unfinished (step 4). So a call that decides the work dispatched with no run id
#        does so on a later full read than the one its run was missing from, and a run that never
#        shows costs at most two calls a 30-second read. Otherwise the full read ends there.
#     4. A poll: one conditional request (gh_read_conditional, no retry, no wait) to each of
#        commits/$HEAD_SHA/check-runs?status=queued and ?status=in_progress, each under `timeout`
#        of the time left to the next full read or to the bound, whichever is less. A check run
#        whose id is counted means a judged job is still unfinished: the wait sleeps to the next
#        full read. Counted are the ids of the judged jobs the last full read found unfinished
#        and not under replacement, and, while a line says `replacing`, the ids of the jobs of this
#        run under replacement that have not ended and of the unfinished judged jobs of the
#        attempt 1 of each kept replacement run. So does a poll that was refused, cut, or not made.
#        Otherwise, a check run of a suite the wait knows (this run's, or that of a kept
#        replacement run whose attempt 1 has not completed) named as a judged job that suite's
#        last read did not list, a page of 100 check runs none of which counts (a later page could
#        hold one, and no later page is read), or no counted check run at all, starts a full read
#        at once. A check run of any other suite, of a job the verdict does not judge, or of a job
#        already ended, a re-run attempt's new id among them, is left out. While every unfinished
#        judged job waits for a replacement dispatched with no run id (its line, or its caller's,
#        said `replacing pending`, and has said `replacing` since), each poll, refused or not,
#        starts a full read at once, which alone, through the script's lines, decides.
#     5. `changes`' outputs, from the run whose `changes` result NEEDS takes: this run's, or the
#        replacement run that a `changes` line `replaced success <id>` names, never another run's.
#        At the first full read that finds this run's `changes` ended `success`, and at the first
#        that finds the attempt 1 of a kept replacement run of the work `changes` (by its title)
#        listing `changes` ended `success`, it lists that run's `changes-outputs` artifacts one
#        page at a time, following each page's Link header, stops at the first page that holds one
#        created while that `changes` ran (from its started_at to its completed_at, at the run's
#        attempt 1), downloads that one by its id, and keeps its `changes-outputs.json`, which must
#        be a JSON object of strings with every output ci-ok's SELECTED_BY names. A replacement
#        run's outputs read ahead that are missing or not so are kept as missing, which fails the
#        verdict only where `replaced` names that run. No later read reads a run's outputs again.
#        On `replaced success <id>` with no outputs of that run kept, it reads them on that full
#        read, from that run's attempt-1 jobs as step 3 read them, and logs that read as one not
#        made ahead.
#     At its end it logs one line for each replacement run it knows: its work and attempt, whether
#     its dispatch returned its id (the first line of its work after the run's creation names the
#     run, or says `pending`), its completion as GitHub gives it, the first full read whose own
#     reads showed it completed, the first full read and call whose line named it, the first whose
#     answer for its work became `replaced` or `no-replacement`, the end of its work's jobs in this
#     run, and its end for the 30-second bound: its completion where its dispatch returned its
#     id; else the range from the first full read that ended after its completion on which a line
#     named it or its work was decided (any full read that ended after it, where no line named
#     it) to the read that decided its work, since no line tells which read of that range first
#     showed the script the run completed.
#     Each read the verdict decides from (a page, the run, the artifact, a poll, a call of
#     ci-ok-replace.sh) is timed: one ::warning:: for each full read, poll or run read names each
#     of its reads that took more than 5 s or ran more than once (a retry, or a wait for a spent
#     budget), with its time, and each jobs page past the fourth.
#     It ends, writing `needs` (and in `wait`, on an ask for the upload, writing none):
#       - when ci-ok-replace.sh asks for the upload of merge-group-work (an `upload` line): `wait`
#         writes upload_dir=<dir> to $GITHUB_OUTPUT, keeps t0 and `upload_dir`, and exits 0 with
#         no `needs`, so the job runs its one upload step and the verdict step resumes the wait;
#       - when every judged job has ended, with NEEDS from the last full read and the kept
#         outputs;
#       - when ci-ok-replace.sh answers `no-replacement` for a job, at once on that read, the job
#         failed with its cause, which an ::error:: names;
#       - when a read the verdict decides from is refused at every attempt of gh_read (or the
#         script exits non-zero): each job it could not judge is `unread`, an ::error:: names the
#         read, and `refused` holds it;
#       - when `changes` succeeded and its outputs are missing or not as above: `changes` is a
#         failure, an ::error:: names the artifact, and `refused` holds it;
#       - at the run's bound, or when a read is refused because it would run past it: each
#         unfinished job keeps its live status, an ::error:: names the bound, and `refused` holds
#         the bound and the read it cut or the jobs still unfinished.
#     Its inputs: GH_TOKEN, GITHUB_REPOSITORY, GITHUB_RUN_ID, RUNNER_TEMP and GITHUB_EVENT_PATH,
#     whose .merge_group gives BASE_SHA, BASE_REF, HEAD_SHA and HEAD_REF, which it exports for
#     ci-ok-replace.sh, and GITHUB_OUTPUT for an ask for the upload. Its knobs, which only the
#     tests set: CI_OK_WORKFLOW (the ci.yaml whose directory holds the files it calls; default
#     .github/workflows/ci.yaml of this checkout), CI_OK_REPLACE_SCRIPT (default ci-ok-replace.sh
#     beside this file), CI_OK_WAIT_AGE_SECONDS, CI_OK_WAIT_FULL_SECONDS (60) and
#     CI_OK_WAIT_POLL_SECONDS (30), and gh-read.sh's GH_RETRY_SECONDS.
#
#   refuse
#     The step that refuses a re-run attempt of a merge-group run, which ci.yaml runs on an
#     attempt other than the first: prints its refusal, naming $GITHUB_RUN_ATTEMPT, as an
#     ::error::, and exits 1.
#
#   verdict
#     The verdict step. On an attempt other than the first ($GITHUB_RUN_ATTEMPT) it fails at once
#     and reads nothing: the refusal step decided that attempt. Where the wait asked for the
#     upload of merge-group-work (`upload_dir`, and neither `needs` nor `refused`), it first
#     resumes the wait from what `wait` kept (the resumed wait): MERGE_GROUP_WORK_UPLOAD the
#     upload step's outcome, a full read at once, then the cadence on the same t0 grid within the
#     same bound, leaving `needs` and `refused` as `wait` does. Where the state directory holds
#     `refused`, it fails naming it before ci-ok.sh runs: a wait that could not see the run
#     through gives no pass, whatever the jobs it read did. Otherwise it runs ci-ok.sh as the
#     ci-ok job's verdict step runs it, with no `timeout` around it: NEEDS from `needs`,
#     SELECTED_BY, PULL_REQUEST_ONLY and ALWAYS_RUN from `classes`, EVENT=$GITHUB_EVENT_NAME,
#     HEAD_SHA=$GITHUB_SHA, and GH_READ_DEADLINE from `deadline`. The bound is on reads, never on
#     judging what was read: ci-ok.sh reads GitHub only through runner-shutdown.sh, for a job that
#     failed, and gh-read.sh holds each of those reads to the run's bound, where a refused read
#     leaves the failure standing. A wait that failed leaves no `needs`, and ci-ok.sh fails on it.
#
#   hold
#     The step that holds a failing verdict until the group is the front of the queue: exports
#     the hold's env, BASE_SHA, BASE_REF, HEAD_SHA and HEAD_REF from .merge_group of
#     $GITHUB_EVENT_PATH, CI_OK_HOLD_AGE_SECONDS=10200 (RUN_AGE_SECONDS) and
#     CI_OK_HOLD_RUN_SECONDS=3330, sets no GH_READ_DEADLINE, and runs ci-ok-hold.sh in its place:
#     its own age bound is the same instant, from the run's creation, and its reads wait within
#     no limit.
#
#   reconcile
#     The step that sets every other ci-ok on the head to the job's conclusion: exports
#     GH_READ_DEADLINE from `deadline` where the wait wrote one (none on a re-run attempt, or
#     after a wait that ended before its run's read), runs ci-ok-reconcile.sh with no `timeout`
#     around it, and exits with its status. Its reads go through gh_read, which holds each to the
#     run's bound, so a read cut there takes that script's own path for a refused read: a warning,
#     and the verdict as it stands. When the step took more than 5 s, it prints one ::warning::
#     naming its time.
#
# Reads: <dir>/ci.yaml, called workflow files, ci-ok-judged.jq, ci-ok-ended.jq, and the
# files passed on the command line; `wait` also sources gh-read.sh and runs ci-ok-classes.sh and
# ci-ok-replace.sh, as `verdict` runs ci-ok-replace.sh when it resumes the wait; `verdict`, `hold`
# and `reconcile` run ci-ok.sh, ci-ok-hold.sh and ci-ok-reconcile.sh. Needs jq (1.7), mikefarah's
# yq v4, gh, curl and unzip.
# Tested by `.github/scripts/ci-ok-merge-group.test.sh`.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)

# shellcheck source=.github/scripts/gh-read.sh
source "$script_dir/gh-read.sh"

usage() {
  cat >&2 <<'EOF'
usage:
  ci-ok-merge-group.sh judged <workflows dir>
  ci-ok-merge-group.sh ended <declared file> <jobs file> [<replace lines file>]
  ci-ok-merge-group.sh needs <ended file> [<changes outputs json file>]
  ci-ok-merge-group.sh wait
  ci-ok-merge-group.sh refuse
  ci-ok-merge-group.sh verdict
  ci-ok-merge-group.sh hold
  ci-ok-merge-group.sh reconcile
EOF
}

cmd_judged() {
  if [ $# -ne 1 ]; then
    usage
    exit 2
  fi
  local dir=$1 tmp f
  local -a called=()
  if [ ! -f "$dir/ci.yaml" ]; then
    echo "ci-ok-merge-group.sh judged: missing $dir/ci.yaml" >&2
    exit 1
  fi
  tmp=$(mktemp -d)
  # shellcheck disable=SC2064
  trap "rm -rf -- $(printf '%q' "$tmp")" RETURN

  yq -o=json '.' "$dir/ci.yaml" > "$tmp/ci.json"
  while IFS= read -r f; do
    [ ! -f "$dir/$f" ] || called+=("$dir/$f")
  done < <(jq -r '
    ((.env.CI_OK_EXEMPT // "[]") | if type == "string" then fromjson else . end) as $x
    | [(.jobs // {}) | to_entries[]
       | select(.key as $id | $x | any(. == $id) | not)
       | .value.uses // empty
       | select(type == "string" and startswith("./.github/workflows/"))
       | ltrimstr("./.github/workflows/")]
    | unique[]' "$tmp/ci.json")
  # One yq over every called file, each as {"<its name>": <it>}: one process, not one a file.
  : > "$tmp/files.ndjson"
  [ "${#called[@]}" -eq 0 ] || yq ea -o=json -I0 '{(filename | sub(".*/"; "")): .}' "${called[@]}" > "$tmp/files.ndjson"

  jq -n --slurpfile ci "$tmp/ci.json" --slurpfile files "$tmp/files.ndjson" \
    '{ci: $ci[0], files: ($files | add // {})}' \
    | jq -f "$script_dir/ci-ok-judged.jq"
}

cmd_ended() {
  if [ $# -lt 2 ] || [ $# -gt 3 ]; then
    usage
    exit 2
  fi
  local declared_file=$1 jobs_file=$2 lines_file=${3:-/dev/null}
  if [ ! -f "$declared_file" ]; then
    echo "ci-ok-merge-group.sh ended: missing declared file: $declared_file" >&2
    exit 1
  fi
  if [ ! -f "$jobs_file" ]; then
    echo "ci-ok-merge-group.sh ended: missing jobs file: $jobs_file" >&2
    exit 1
  fi
  if [ "$lines_file" != /dev/null ] && [ ! -f "$lines_file" ]; then
    echo "ci-ok-merge-group.sh ended: missing replace lines file: $lines_file" >&2
    exit 1
  fi
  jq -n -f "$script_dir/ci-ok-ended.jq" \
    --slurpfile declared "$declared_file" \
    --slurpfile jobs "$jobs_file" \
    --rawfile lines "$lines_file"
}

cmd_needs() {
  if [ $# -lt 1 ] || [ $# -gt 2 ]; then
    usage
    exit 2
  fi
  local ended_file=$1 outputs_file=${2:-} outputs_json='{}'
  if [ ! -f "$ended_file" ]; then
    echo "ci-ok-merge-group.sh needs: missing ended file: $ended_file" >&2
    exit 1
  fi
  if [ -n "$outputs_file" ]; then
    if [ ! -f "$outputs_file" ]; then
      echo "ci-ok-merge-group.sh needs: missing changes outputs file: $outputs_file" >&2
      exit 1
    fi
    if ! outputs_json=$(jq -c 'if type == "object" and all(.[]; type == "string") then . else error("changes outputs must be a JSON object of strings") end' "$outputs_file"); then
      echo "ci-ok-merge-group.sh needs: invalid changes outputs file: $outputs_file" >&2
      exit 1
    fi
  fi
  jq -c --argjson outputs "$outputs_json" '
    if type != "object" or (.jobs | type) != "array" then
      error("ended input must be a JSON object with a jobs array")
    else
      [.jobs[]
       | (if .state == "ended" then .result
          elif .state == "failed" then "failure"
          else (.live // "unlisted") end) as $result
       | {key: .id,
          value: {
            outputs: (if .id == "changes" and $result == "success" then $outputs else {} end),
            result: $result
          }}]
      | from_entries
    end' "$ended_file"
}

# ---- wait (the header's `wait`) ----

# A read longer than this, in milliseconds, is named in the wait's ::warning::.
SLOW_MS=5000
# The run's age, from its creation, at which the wait's bound falls (CI_OK_WAIT_AGE_SECONDS where a
# test sets it) and past which the hold waits no more (CI_OK_HOLD_AGE_SECONDS): the same instant.
RUN_AGE_SECONDS=10200
# A command prefix that counts the runs of the command after it, one byte a run, in the file named
# first: a read gh_read ran more than once was retried or waited for a spent budget.
counted=(bash -c 'printf . >> "$0" && exec "$@"')

# mg_now_ms: the clock in epoch milliseconds, read off `date +%s.%N` as _gh_read_left reads it.
mg_now_ms() {
  local now
  now=$(date +%s.%N)
  if ! [[ $now =~ ^([0-9]+)\.([0-9]{9})$ ]]; then
    echo "ci-ok-merge-group.sh: date +%s.%N printed '$now', not a time" >&2
    return 1
  fi
  echo $((10#${BASH_REMATCH[1]} * 1000 + 10#${BASH_REMATCH[2]} / 1000000))
}

# mg_secs <ms>: milliseconds as seconds with three decimals, the form timeout and sleep take.
mg_secs() { printf '%d.%03d' "$(($1 / 1000))" "$(($1 % 1000))"; }

# mg_ms <seconds>: seconds with three decimals (as mg_secs and _gh_read_left print them) as
# milliseconds.
mg_ms() { echo $((10#${1%.*} * 1000 + 10#${1#*.})); }

# mg_left: the time left to the run's bound, as _gh_read_left prints it; fails when none is left.
mg_left() { _gh_read_left "$deadline"; }

# mg_left_to <ms>: the time left to that time, as mg_secs prints it; fails when less than a
# millisecond is left, so it never gives timeout the 0 that means no limit.
mg_left_to() {
  local left
  left=$(($1 - $(mg_now_ms)))
  [ "$left" -ge 1 ] || return 1
  mg_secs "$left"
}

# mg_log <text>: one line of the wait's log, with the time as an offset from t0.
mg_log() {
  local now
  now=$(mg_now_ms)
  if [ -n "${t0_ms:-}" ]; then
    echo "ci-ok-merge-group: [t0+$(mg_secs $((now - t0_ms))) s] $1"
  else
    echo "ci-ok-merge-group: [$(_gh_read_utc $((now / 1000)))] $1"
  fi
}

# mg_note <what> <ms> <runs> [past]: keeps a note of a read for the ::warning:: of the full read,
# poll or run read it belongs to, when it took more than SLOW_MS, ran more than once, or is a page
# past the fourth (`past`).
mg_note() {
  local note
  note="$1 took $(mg_secs "$2") s"
  [ "$3" -le 1 ] || note+=" in $3 runs, retried or after a wait for a spent API budget"
  if [ "$2" -gt "$SLOW_MS" ] || [ "$3" -gt 1 ] || [ -n "${4:-}" ]; then
    notes+=("$note")
  fi
}

# mg_warn: the one ::warning:: of the read the notes belong to (notes_for: the run read, a full
# read or a poll), naming each note kept for it, and nothing where none was kept.
mg_warn() {
  local joined
  if [ "${#notes[@]}" -gt 0 ]; then
    joined=$(printf '%s; ' "${notes[@]}")
    echo "::warning::$notes_for: ${joined%; }"
  fi
  notes=()
}

# mg_read [--past] [--for <job>] <what> <out> <command>...: one read the verdict decides from,
# through gh_read under the run's bound, its stdout in <out>. It notes the read's time and runs
# (mg_note). Refused at every attempt, the wait ends (wait_end_refused), the job --for names
# unread, or else each job still unfinished; cut at the bound, refused because a wait or a pause
# would run past it, or not made because none was left, the wait ends on the bound
# (wait_end_bound).
mg_read() {
  local past='' job='' what out start status=0
  while :; do
    case $1 in
      --past) past=yes; shift ;;
      --for) job=$2; shift 2 ;;
      *) break ;;
    esac
  done
  what=$1 out=$2
  shift 2
  mg_left > /dev/null || wait_end_bound "$what was not made: no time was left"
  : > "$tmp/runs"
  start=$(mg_now_ms)
  gh_read "${counted[@]}" "$tmp/runs" "$@" > "$out" 2> "$tmp/err" || status=$?
  cat "$tmp/err" >&2
  mg_note "$what" $(($(mg_now_ms) - start)) "$(wc -c < "$tmp/runs")" "$past"
  if [ "$status" -ne 0 ]; then
    if ! mg_left > /dev/null || grep -q -e GH_READ_DEADLINE -e "this run's limit" "$tmp/err"; then
      wait_end_bound "$what was cut, or refused, at it"
    fi
    wait_end_refused "$what" "$job"
  fi
}

# wait_env <upload outcome>: the inputs both waits share (the header's `wait`, and the resumed wait
# of `verdict`), its knobs, its state directory and the event's four fields; <upload outcome> is
# MERGE_GROUP_WORK_UPLOAD, empty in `wait`.
wait_env() {
  local input
  for input in GH_TOKEN GITHUB_REPOSITORY GITHUB_RUN_ID RUNNER_TEMP GITHUB_EVENT_PATH; do
    if [ -z "${!input:-}" ]; then
      echo "::error::ci-ok-merge-group.sh's wait needs $input in its environment; it writes no needs, so the verdict fails"
      exit 1
    fi
  done
  upload_outcome=$1
  full_ms=$((${CI_OK_WAIT_FULL_SECONDS:-60} * 1000))
  poll_ms=$((${CI_OK_WAIT_POLL_SECONDS:-30} * 1000))
  age=${CI_OK_WAIT_AGE_SECONDS:-$RUN_AGE_SECONDS}
  workflow=${CI_OK_WORKFLOW:-$script_dir/../workflows/ci.yaml}
  replace_script=${CI_OK_REPLACE_SCRIPT:-$script_dir/ci-ok-replace.sh}
  state=$RUNNER_TEMP/ci-ok-merge-group
  mkdir -p "$state/poll"
  tmp=$(mktemp -d)
  # shellcheck disable=SC2064
  trap "rm -rf -- $(printf '%q' "$tmp")" EXIT

  merge_group_fields
  for input in BASE_SHA BASE_REF HEAD_SHA HEAD_REF; do
    if [ -z "${!input}" ]; then
      echo "::error::ci-ok-merge-group.sh's wait reads $input from .merge_group of $GITHUB_EVENT_PATH, which holds none; it writes no needs, so the verdict fails"
      exit 1
    fi
  done
  export BASE_SHA BASE_REF HEAD_SHA HEAD_REF
  notes=()
}

# wait_inputs: the header's `wait`: a state directory with nothing of an earlier attempt's wait in it,
# ci-ok's classes and the declared set.
wait_inputs() {
  wait_env ''
  rm -rf "$state/needs" "$state/refused" "$state/ended.json" "$state/changes-outputs.json" "$state/changes-outputs.run" \
    "$state/changes-outputs-"* "$state/upload_dir" "$state/replacements.json" "$state/replacement-"*.json \
    "$state/lines-seen" "$state/nori" "$state/calls.ndjson" "$state/reads.ndjson" "$state/poll-sets.json" "$state/full-reads"
  if ! "$script_dir/ci-ok-classes.sh" "$workflow" --outputs > "$state/classes" \
    || ! (cmd_judged "$(dirname "$workflow")") > "$state/declared.json"; then
    echo "::error::ci-ok-merge-group.sh wait cannot read ci-ok's classes or the jobs it judges off $workflow; it writes no needs, so the verdict fails"
    exit 1
  fi
  selected_outputs=$(sed -n 's/^selected_by=//p' "$state/classes" | jq -c '[.[]] | unique')
  top=$(declared_top)
  read_n=0
}

# declared_top: the job of ci.yaml each name the declared set holds is under, one JSON object of
# name to job id, which the wait's jq programs take as $top (and its keys as every judged name).
declared_top() {
  jq -c '[.[] | .id as $id | (.legs[]?, .whole[], ((.jobs // [])[] | .legs[], .whole[])) | {key: ., value: $id}] | from_entries' \
    "$state/declared.json"
}

# read_event <jq path>: that field of the event, empty where it has none.
read_event() { jq -r "$1 // empty" "${GITHUB_EVENT_PATH:-}" 2> /dev/null || true; }

# merge_group_fields: sets BASE_SHA, BASE_REF, HEAD_SHA and HEAD_REF to .merge_group.base_sha,
# .base_ref, .head_sha and .head_ref of the event, the fields a workflow reads as
# `github.event.merge_group.*`, each empty where the event holds none.
merge_group_fields() {
  BASE_SHA=$(read_event .merge_group.base_sha)
  BASE_REF=$(read_event .merge_group.base_ref)
  HEAD_SHA=$(read_event .merge_group.head_sha)
  HEAD_REF=$(read_event .merge_group.head_ref)
}

# wait_run: the run's own read (the header's step 1), which sets the run's bound.
wait_run() {
  local start status=0 created
  notes_for="the read of run $GITHUB_RUN_ID"
  mg_log "reads run $GITHUB_RUN_ID"
  : > "$tmp/runs"
  start=$(mg_now_ms)
  (unset JOB_TIMEOUT_MINUTES STEP_TIMEOUT_MINUTES; GH_READ_NO_BUDGET_WAIT=1 gh_read "${counted[@]}" "$tmp/runs" timeout 30 gh api "repos/$GITHUB_REPOSITORY/actions/runs/$GITHUB_RUN_ID") > "$tmp/run.json" || status=$?
  mg_note "the read of run $GITHUB_RUN_ID" $(($(mg_now_ms) - start)) "$(wc -c < "$tmp/runs")"
  if [ "$status" -ne 0 ] || ! created=$(jq -r '.created_at | fromdate' "$tmp/run.json" 2> /dev/null) \
    || ! suite=$(jq -er '.check_suite_id | numbers' "$tmp/run.json" 2> /dev/null); then
    deadline=''
    wait_end_refused "actions/runs/$GITHUB_RUN_ID, the read of this run that gives its creation time, so the wait has no bound to wait within"
  fi
  mg_warn
  jq -r .created_at "$tmp/run.json" > "$state/created_at"
  echo "$suite" > "$state/check_suite_id"
  echo $((created + age)) > "$state/deadline"
  wait_bound
  mg_log "run $GITHUB_RUN_ID was created at $(<"$state/created_at"), so the wait ends at the latest at $(_gh_read_utc "$deadline"), when it is $age s old"
  t0_ms=$(($(mg_now_ms) / 1000 * 1000))
  echo $((t0_ms / 1000)) > "$state/t0"
}

# wait_bound: the run's bound, from `deadline` of the state directory, for this wait and for every
# read it makes, the reads of ci-ok-replace.sh among them (gh-read.sh's GH_READ_DEADLINE).
wait_bound() {
  deadline=$(<"$state/deadline")
  deadline_ms=$((deadline * 1000))
  export GH_READ_DEADLINE="$deadline"
}

# wait_resume: the resumed wait of the header's `verdict`: the wait again after the upload of
# merge-group-work, from what `wait` kept (the run's creation, check suite and bound, t0, the
# classes and the declared set), with MERGE_GROUP_WORK_UPLOAD the upload step's outcome. Its first
# full read starts at once, and the reads after it keep t0's grid and the run's bound.
wait_resume() {
  local created
  wait_env "${MERGE_GROUP_WORK_UPLOAD:-}"
  if ! created=$(date -u -d "$(cat "$state/created_at" 2> /dev/null)" +%s 2> /dev/null) \
    || ! suite=$(cat "$state/check_suite_id" 2> /dev/null) || [ ! -s "$state/deadline" ] || [ ! -s "$state/t0" ] \
    || [ ! -s "$state/declared.json" ] || ! top=$(declared_top 2> /dev/null) || [ ! -s "$state/classes" ]; then
    echo "::error::ci-ok-merge-group.sh verdict resumes the wait from its state directory, $state, which lacks what the wait kept; it writes no needs, so the verdict fails"
    exit 1
  fi
  selected_outputs=$(sed -n 's/^selected_by=//p' "$state/classes" | jq -c '[.[]] | unique')
  read_n=$(cat "$state/full-reads" 2> /dev/null || echo 0)
  wait_bound
  age=$((deadline - created))
  t0_ms=$(($(<"$state/t0") * 1000))
  mg_log "the wait resumes after the upload of merge-group-work, whose step ended ${upload_outcome:-with no outcome}"
  wait_loop "the first after the upload"
}

# replace_states <jobs file> <lines file>: the one adapter of ci-ok-replace.sh: one call of
# `ci-ok-replace.sh verdict <jobs file>` with CI_OK_REPLACE_STATE and MERGE_GROUP_WORK_UPLOAD, its
# stdout in <lines file>, one line a job whose state is not its own listed conclusion, in one of
# the four states the rule reads (`upload`, `replacing`, `replaced`, `no-replacement`), its stderr
# (a class line a job) passed to the log as it is. A status other than 0 means the script could not
# read and class every ended job: the wait ends on it (wait_end_refused). It logs each `replacing`
# and `replaced` line once, the first time it reads it, and keeps in `nori` the jobs whose
# replacement was dispatched with no run id: a job whose line says `replacing pending`, until its
# line is no longer `replacing`.
replace_states() {
  local left start status=0
  left=$(mg_left) || wait_end_bound "the call of ci-ok-replace.sh verdict was not made: no time was left"
  start=$(mg_now_ms)
  CI_OK_REPLACE_STATE=$state MERGE_GROUP_WORK_UPLOAD=$upload_outcome \
    timeout "$left" "$replace_script" verdict "$1" > "$2" || status=$?
  mg_note "the call of ci-ok-replace.sh verdict" $(($(mg_now_ms) - start)) 1
  if [ "$status" -ne 0 ]; then
    mg_left > /dev/null || wait_end_bound "the call of ci-ok-replace.sh verdict was cut at it"
    wait_end_refused "the call of ci-ok-replace.sh verdict, which exited $status"
  fi
  touch "$state/lines-seen" "$state/nori"
  jq -R -s -r --rawfile seen "$state/lines-seen" '
    ($seen | split("\n")) as $s
    | [split("\n")[] | select(. != "" and (. as $l | $s | index([$l]) | not)) | split("\t")
       | select(.[1] == "replacing" or .[1] == "replaced")]
    | group_by(.[1:]) | .[] | "ci-ok-replace.sh says \(.[0][1:] | join(" ")) for: \(map(.[0]) | join(", "))"' "$2" \
    | while IFS= read -r line; do mg_log "$line"; done
  sort -u "$state/lines-seen" "$2" > "$tmp/seen" && mv "$tmp/seen" "$state/lines-seen"
  jq -R -s -r --rawfile nori "$state/nori" '
    [split("\n")[] | split("\t") | select(length >= 3)] as $l
    | ([$l[] | select(.[1] == "replacing") | .[0]]) as $replacing
    | ([$nori | split("\n")[] | select(. != "")] | map(select(. as $j | $replacing | index([$j]))))
      + [$l[] | select(.[1] == "replacing" and .[2] == "pending") | .[0]]
    | unique[]' "$2" > "$tmp/nori"
  mv "$tmp/nori" "$state/nori"
  jq -R -s -c --argjson read "$read_n" --argjson read_start "$read_start_ms" --argjson at "$start" --argjson end "$(mg_now_ms)" \
    '{read: $read, read_start: $read_start, at: $at, end: $end, lines: [split("\n")[] | select(. != "")]}' "$2" >> "$state/calls.ndjson"
}

# full_read <why>: the header's step 3: the run's jobs, every page, the adapter's call and what it
# leads to (call_end).
full_read() {
  local page=1 past='' total
  read_n=$((read_n + 1))
  read_start_ms=$(mg_now_ms)
  echo "$read_n" > "$state/full-reads"
  notes_for="full read $read_n"
  mg_log "full read $read_n ($1) starts"
  : > "$tmp/jobs.ndjson"
  rm -f "$tmp/raw.json"
  while :; do
    [ "$page" -le 4 ] || past=--past
    mg_read $past "jobs page $page of run $GITHUB_RUN_ID" "$tmp/page.json" \
      gh api "repos/$GITHUB_REPOSITORY/actions/runs/$GITHUB_RUN_ID/jobs?filter=latest&per_page=30&page=$page"
    if ! jq -c '.jobs[]' "$tmp/page.json" >> "$tmp/jobs.ndjson" 2> /dev/null \
      || ! total=$(jq -er '.total_count | numbers' "$tmp/page.json" 2> /dev/null); then
      wait_end_refused "jobs page $page of run $GITHUB_RUN_ID, which GitHub answered with no jobs listing"
    fi
    [ "$(jq '.jobs | length' "$tmp/page.json")" -ge 30 ] && [ $((page * 30)) -lt "$total" ] || break
    page=$((page + 1))
  done
  jq -s . "$tmp/jobs.ndjson" > "$state/jobs.json"
  replace_states "$state/jobs.json" "$tmp/lines"
  call_end
}

# rule: the rule over the last whole full read and the adapter's lines, its answer in ended.json.
rule() {
  if ! (cmd_ended "$state/declared.json" "$state/jobs.json" "$tmp/lines") > "$tmp/ended.json"; then
    wait_end_refused "the lines ci-ok-replace.sh verdict printed, which the rule could not read"
  fi
  mv "$tmp/ended.json" "$state/ended.json"
  read_state=$(jq -r .state "$state/ended.json")
  mg_log "full read $read_n ends: $(jq -r '[.jobs[] | select(.state != "ended") | "\(.id) \(.why // .state)"] | if length == 0 then "every judged job has ended" else "still open: " + join(", ") end' "$state/ended.json")"
}

# call_end: what a call of ci-ok-replace.sh on a full read leads to: the rule over its lines; the
# wait's end on a `no-replacement` line, before any other read (exit case 3); its pause for the
# upload of merge-group-work on an `upload` line (exit case 1); and the reads of the group's
# replacement runs (step 3), while a line says `replacing` or names a run not read yet.
call_end() {
  rule
  if [ "$read_state" = failed ]; then
    wait_end_failed
  fi
  if [ "$(jq -r '.upload_dir // empty' "$state/ended.json")" != "" ]; then
    wait_end_upload
  fi
  if grep -q -e $'\treplacing\t' -e $'\treplaced\t' "$tmp/lines"; then
    replacements_read
  fi
}

# read_calls: the header's step 3b, the calls after the first on one full read, each as the
# stopping rule asks (calls_more), and the full read's end in reads.ndjson. more_calls counts the
# calls after the first made on it.
read_calls() {
  local extra='' more more_calls=0
  while grep -q $'\treplacing\t' "$tmp/lines"; do
    more=$(calls_more "$extra" "$more_calls")
    case $more in
      extra:* | again:*)
        [ "${more%%:*}" = again ] || extra=yes
        more_calls=$((more_calls + 1))
        mg_log "full read $read_n calls ci-ok-replace.sh again, with no sleep: ${more#*: }"
        call_again
        ;;
      bound:*) mg_log "full read $read_n calls ci-ok-replace.sh no more: ${more#*: }"; break ;;
      *) break ;;
    esac
  done
  read_done
}

# call_again: one more call of ci-ok-replace.sh over this full read's listing, and what it leads to.
call_again() { replace_states "$state/jobs.json" "$tmp/lines"; call_end; }

# read_done: the full read's start and end, in reads.ndjson.
read_done() {
  jq -n -c --argjson read "$read_n" --argjson start "$read_start_ms" --argjson end "$(mg_now_ms)" \
    '{read: $read, start: $start, end: $end}' >> "$state/reads.ndjson"
}

# calls_more <extra> <calls>: the stopping rule of the header's step 3b over the last call's lines
# and the wait's own reads of the replacement runs on this full read; <extra> is `yes` once the one
# call for a work dispatched with no run id was made on it, and <calls> counts the calls after the
# first made on it. Prints `extra: <why>` (that one call), `again: <why>` (a call on this full
# read: a `replacing` the wait's reads show stale), `bound: <why>` (no such call, past the bounds
# of step 3b: the work waits for the next 30-second read) or `stop`. $top: the job of ci.yaml each
# name the declared set holds is under (declared_top); $raw: the rule over this run's listing
# alone, with no line.
calls_more() {
  kept_runs "$tmp/runs.json"
  [ -f "$tmp/raw.json" ] || (cmd_ended "$state/declared.json" "$state/jobs.json") > "$tmp/raw.json"
  jq -n -r --rawfile lines "$tmp/lines" --rawfile nori "$state/nori" --slurpfile kept "$state/replacements.json" \
    --slurpfile runs "$tmp/runs.json" --argjson top "$top" --slurpfile raw "$tmp/raw.json" --arg extra "$1" \
    --argjson calls "$2" '
    ($nori | split("\n") | map(select(. != ""))) as $nori
    | ($kept[0] // {}) as $k
    | ($runs[0] | map({key: (.id | tostring), value: .}) | from_entries) as $r
    | def done($i): $r[$i].status == "completed";
      [$lines | split("\n")[] | split("\t") | select(.[1] == "replacing")
       | {job: .[0], run: .[2], top: $top[.[0]]}] as $rep
    | ([$rep[] | select(.run != "pending") | .run] | unique) as $named
    | ([$rep[] | select(.run == "pending") | .top] | unique) as $pending
    | [$raw[0].jobs[] | select(.state != "unfinished") | .id] as $ended
    | [$named[] as $n
       | ([$rep[] | select(.run == $n) | .top] + [$k[$n].work // empty] | unique) as $works
       | select(done($n))
       | select(all($k[] | select(.id != $n and (.work as $w | $works | index([$w]))); done(.id)))
       | select(all($works[]; . as $w | $ended | index([$w]) != null))
       | select(all($pending[]; . as $p | $works | index([$p]) | not))
       | $n] as $stale
    | [$k[] | select(done(.id) and (.id as $i | $named | index([$i]) | not) and (.work as $w | $pending | index([$w])))
       | "replacement run \(.id) of work \(.work), which its lines say is pending"] as $behind
    | ($stale | map("replacement run \(.) has completed on the wait'\''s own read, with every other run and job of its work") | join("; ")) as $why
    | if ($behind | length) + ($stale | length) == 0 then "stop"
      elif $calls >= 2 or ($calls >= 1 and ($extra != "" or ($pending | length) > 0)) then
        "bound: \(if $calls >= 2 then "two calls after the first were made on this full read"
                  elif $extra != "" then "the one call for a work dispatched with no run id was made on this full read"
                  else "a call after the first was made on this full read, and a work dispatched with no run id is still pending" end),"
        + " so a work ci-ok-replace.sh still calls replacing waits for the next 30-second read"
      elif ($behind | length) > 0 and $extra == "" then "extra: \($behind | join("; ")) has completed on the wait'\''s own read"
      elif ($stale | length) > 0 then "again: \($why), so the line replacing is a stale read"
      else "stop" end'
}

# judge <why>: a full read, the calls after its first (read_calls), and what the wait does on it:
# keeps `changes`' outputs (step 5), ends once every judged job has ended, and else keeps what the
# next poll counts.
judge() {
  full_read "$1"
  read_calls
  changes_keep
  mg_warn
  if [ "$read_state" = ended ]; then
    mg_log "every judged job has ended"
    wait_end "$state/ended.json" ''
  fi
  poll_sets
}

# The title GitHub gives a replacement run of this group: its run-name in ci.yaml, read as the
# replacement script reads it off its run list, where it finds the run of a dispatch that returned
# no run id.
title_re='^CI replacement: run (?<run>[0-9]+), work (?<work>[a-z0-9_-]+), attempt (?<attempt>[12]), head (?<head>[0-9a-f]{40})$'

# replacements_read: the header's step 3. While a line says `replacing`, every page of the
# group's list of dispatched runs of ci.yaml on its branch (the short name, which GitHub's
# `branch` filter matches), keeping each run of github-actions[bot] at HEAD_SHA whose title names
# this run and head, beside each run id a line names: `replacements.json`, by run id, with its
# work and attempt (off its title), whether a line named it, and the full read that first showed
# it completed. Then, for each kept run whose attempt 1 has not been seen completed (a completed
# attempt is never read again), or, where no line says `replacing`, only for each such run a line
# names, its attempt 1 (`actions/runs/<id>/attempts/1`) and every page of its jobs
# (`attempts/1/jobs`, never the latest attempt's): `replacement-<id>.json`.
replacements_read() {
  local id list=false
  [ -f "$state/replacements.json" ] || echo '{}' > "$state/replacements.json"
  : > "$tmp/listed.ndjson"
  if grep -q $'\treplacing\t' "$tmp/lines"; then
    list=true
    mg_pages "the list of this group's replacement runs" \
      "repos/$GITHUB_REPOSITORY/actions/workflows/ci.yaml/runs?event=workflow_dispatch&branch=${HEAD_REF#refs/heads/}&per_page=100" \
      '.workflow_runs[]' "$tmp/listed.ndjson"
  fi
  jq -s . "$tmp/listed.ndjson" > "$tmp/listed.json"
  jq -n -c --slurpfile kept "$state/replacements.json" --slurpfile listed "$tmp/listed.json" --rawfile lines "$tmp/lines" \
    --arg run "$GITHUB_RUN_ID" --arg head "$HEAD_SHA" --arg re "$title_re" '
    def title: (.display_title // "") | capture($re);
    ([$lines | split("\n")[] | split("\t") | if .[1] == "replacing" then .[2] elif .[1] == "replaced" then .[3] else empty end
      | select(test("^[0-9]+$"))] | unique) as $named
    | [$listed[0][] | select(.actor.login == "github-actions[bot]" and .head_sha == $head) | (title // empty) as $t | select($t.run == $run and $t.head == $head)
       | {id: (.id | tostring), work: $t.work, attempt: ($t.attempt | if . == null then null else tonumber end)}] as $found
    | reduce $found[] as $f ($kept[0]; .[$f.id] = ((.[$f.id] // {id: $f.id, named: false}) + {work: $f.work, attempt: $f.attempt}))
    | reduce $named[] as $n (.; .[$n] = ((.[$n] // {id: $n}) + {named: true}))' > "$tmp/kept.json"
  jq -r -n --slurpfile old "$state/replacements.json" --slurpfile new "$tmp/kept.json" '
    $new[0][] | . as $r | ($old[0][$r.id] // null) as $o
    | if $o == null then "keeps replacement run \(.id) (work \(.work // "not read yet"), attempt \(.attempt // "not read yet")), which \(if .named then "a line names" else "no line names: the list of this group'\''s runs shows it" end)"
      elif .named and ($o.named | not) then "a line now names replacement run \(.id)"
      else empty end' | while IFS= read -r line; do mg_log "$line"; done
  mv "$tmp/kept.json" "$state/replacements.json"
  for id in $(jq -r --argjson list "$list" '.[] | select(.done != true and ($list or .named)) | .id' "$state/replacements.json"); do
    mg_read "the attempt 1 of replacement run $id" "$tmp/attempt.json" gh api "repos/$GITHUB_REPOSITORY/actions/runs/$id/attempts/1"
    mg_pages "the jobs of replacement run $id's attempt 1" \
      "repos/$GITHUB_REPOSITORY/actions/runs/$id/attempts/1/jobs?per_page=100" '.jobs[]' "$tmp/attempt-jobs.ndjson"
    jq -s . "$tmp/attempt-jobs.ndjson" > "$tmp/attempt-jobs.json"
    jq -n --slurpfile a "$tmp/attempt.json" --slurpfile j "$tmp/attempt-jobs.json" '
      $a[0] | {id, status, conclusion, suite: .check_suite_id, display_title, created_at, updated_at,
               jobs: [$j[0][] | {id, name, status, conclusion, started_at, completed_at}]}' > "$state/replacement-$id.json"
    jq -c --arg id "$id" --slurpfile a "$state/replacement-$id.json" --arg re "$title_re" \
      --argjson read "$read_n" --argjson read_start "$read_start_ms" '
      ([$a[0].display_title // "" | capture($re)] | first // {}) as $t
      | .[$id] += {done: ($a[0].status == "completed"), work: (.[$id].work // $t.work), read: $read,
                   attempt: (.[$id].attempt // ($t.attempt | if . == null then null else tonumber end))}
      | if .[$id].done and .[$id].shown == null then .[$id].shown = {read: $read, start: $read_start} else . end' \
      "$state/replacements.json" > "$tmp/kept.json"
    mv "$tmp/kept.json" "$state/replacements.json"
  done
}

# poll_sets: what the poll counts after this full read (the header's step 4), in poll-sets.json:
# `ids`, the check runs whose id means a judged job still unfinished: each unfinished judged job
# not under replacement, by its id in this run; while a line says `replacing`, each job of this
# run under replacement that has not ended, and each unfinished judged job of the attempt 1 of each
# kept replacement run; `names`, by check suite, the names of judged jobs a full read has not listed
# yet (this run's, and those of each kept replacement run whose attempt 1 has not completed);
# `judged`, every name the declared set holds; and `nori_only`, whether every unfinished judged job
# waits for a replacement dispatched with no run id (`nori`, by the job's name or its caller's).
poll_sets() {
  local -a kept=()
  if grep -q $'\treplacing\t' "$tmp/lines"; then
    mapfile -t kept < <(jq -r --arg d "$state" '.[] | "\($d)/replacement-\(.id).json"' "$state/replacements.json")
  fi
  jq -s '.' "${kept[@]}" < /dev/null > "$tmp/kept-runs.json" 2> /dev/null || echo '[]' > "$tmp/kept-runs.json"
  jq -n -c --slurpfile e "$state/ended.json" --slurpfile j "$state/jobs.json" --slurpfile d "$state/declared.json" \
    --argjson top "$top" --slurpfile r "$tmp/kept-runs.json" --rawfile nori "$state/nori" --argjson suite "$suite" '
    ($top | keys) as $judged
    | ([$d[0][] | select(has("jobs")) | {key: .id, value: .whole[0]}] | from_entries) as $caller
    | ($j[0] | map({key: .name, value: .}) | from_entries) as $listed
    | ($nori | split("\n") | map(select(. != ""))) as $n
    | [$e[0].jobs[] | .id as $id | ((.legs // [])[] | {leg: ., caller: null}), ((.jobs // [])[] | .legs[] | {leg: ., caller: $caller[$id]})
       | select(.leg.state == "unfinished")] as $open
    | {ids: ([$open[].leg | select(.id != null)
              | if .why == "replacing" or .why == "upload" then select($listed[.name].status != "completed") else . end | .id]
             + [$r[0][] | .jobs[] | select(.status != "completed" and (.name as $x | $judged | index([$x]))) | .id]),
       names: ({($suite | tostring): [$open[].leg | select(.id == null) | .name]}
               + ([$r[0][] | select(.status != "completed") | {key: (.suite | tostring), value: ($judged - [.jobs[].name])}] | from_entries)),
       judged: $judged,
       nori_only: (($open | length) > 0
                   and all($open[]; (.leg.name as $x | $n | index([$x])) or (.caller != null and (.caller as $c | $n | index([$c])))))}' \
    > "$state/poll-sets.json"
}

# mg_http <file>: splits the answer of a `gh api -i` (the status line, the headers, a blank line and
# the body) into <file>.headers and <file>.body.
mg_http() {
  : > "$1.headers"
  : > "$1.body"
  awk 'NR == 1 { next } !body && /^\r?$/ { body = 1; next } { print > (body ? B : H) }' H="$1.headers" B="$1.body" "$1"
}

# mg_next <headers file>: the page number of the Link header's rel="next" page; nothing on the last.
mg_next() {
  _gh_read_curl_header link "$1" | tr ',' '\n' | sed -n 's/.*[?&]page=\([0-9][0-9]*\)[^>]*>; rel="next".*/\1/p'
}

# mg_pages <what> <route> <jq filter> <out>: every page of a listing, each page its own read
# (mg_read of `gh api -i`, so a page refused at every attempt is named), following each answer's
# Link header to its rel="next" page; the filter's values of each page, one a line, in <out>.
mg_pages() {
  local what=$1 route=$2 filter=$3 out=$4 page=1
  : > "$out"
  while [ -n "$page" ]; do
    mg_read "$what, page $page" "$tmp/pages" gh api -i "$route&page=$page"
    mg_http "$tmp/pages"
    if ! jq -c "$filter" "$tmp/pages.body" >> "$out" 2> /dev/null; then
      wait_end_refused "$what, page $page, which GitHub answered with no listing"
    fi
    page=$(mg_next "$tmp/pages.headers")
  done
}

# wait_end_upload: ci-ok-replace.sh asks for the upload of merge-group-work (exit case 1): `wait`
# writes upload_dir=<dir> to $GITHUB_OUTPUT and to the state directory, and no needs, and exits 0,
# so the job runs its upload step and the verdict step resumes the wait. The job runs that step
# once, so in the resumed wait the ask fails the verdict.
wait_end_upload() {
  local dir
  dir=$(jq -r .upload_dir "$state/ended.json")
  if [ -n "$upload_outcome" ]; then
    wait_end_refused "the lines of ci-ok-replace.sh verdict, which ask for a second upload of merge-group-work after the one this job ran"
  fi
  if [ -z "${GITHUB_OUTPUT:-}" ]; then
    echo "::error::ci-ok-replace.sh asks for the upload of merge-group-work, and ci-ok-merge-group.sh wait has no GITHUB_OUTPUT to ask the job for it; it writes no needs, so the verdict fails"
    exit 1
  fi
  mg_warn
  echo "upload_dir=$dir" >> "$GITHUB_OUTPUT"
  echo "$dir" > "$state/upload_dir"
  mg_log "ci-ok-replace.sh asks for the upload of merge-group-work from $dir: the wait pauses for the job's upload step, and the verdict step resumes it"
  exit 0
}

# changes_keep: the header's step 5, at each full read: once the changes job NEEDS takes has ended
# `success`, the outputs of its run (this run's, or the replacement run its `replaced` line names);
# until then, those of each kept replacement run of the work changes whose attempt 1 lists changes
# ended `success`, read ahead.
changes_keep() {
  local changes id job
  changes=$(jq -c '.jobs[] | select(.id == "changes")' "$state/ended.json")
  [ -n "$changes" ] || return 0
  if [ "$(jq -r '.state + " " + (.result // "")' <<<"$changes")" = "ended success" ]; then
    changes_authoritative "$(jq -r --arg own "$GITHUB_RUN_ID" '.run_id // $own' <<<"$changes")"
    return 0
  fi
  [ -f "$state/replacements.json" ] || return 0
  for id in $(jq -r '.[] | select(.work == "changes") | .id' "$state/replacements.json"); do
    [ ! -e "$state/changes-outputs-$id.json" ] && [ ! -e "$state/changes-outputs-$id.none" ] || continue
    job=$(changes_job "$state/replacement-$id.json")
    [ -z "$job" ] || changes_outputs "$id" "$job" ahead
  done
}

# changes_job <file>: the changes job of a listing (a JSON array of jobs, or an object with a jobs
# array) where it has ended `success`, as one line of JSON; nothing otherwise.
changes_job() {
  jq -c 'first((if type == "array" then .[] else .jobs[] end) | select(.name == "changes" and .status == "completed" and .conclusion == "success")) // empty' \
    "$1" 2> /dev/null || true
}

# changes_authoritative <run id>: the outputs of that run's changes, which ended `success`, as
# changes-outputs.json, read now where no read ahead kept them: for a replacement run, from the
# changes of its attempt 1, as this full read's read of the run that its `replaced` line names
# (replacements_read) lists it.
changes_authoritative() {
  local run=$1 job start
  if [ ! -e "$state/changes-outputs-$run.json" ]; then
    if [ -e "$state/changes-outputs-$run.none" ]; then
      wait_end_outputs "$(<"$state/changes-outputs-$run.none")"
    fi
    if [ "$run" = "$GITHUB_RUN_ID" ]; then
      changes_outputs "$run" "$(changes_job "$state/jobs.json")"
    else
      start=$(mg_now_ms)
      job=$(changes_job "$state/replacement-$run.json")
      [ -n "$job" ] || wait_end_outputs "the attempt 1 of replacement run $run, which replaced changes, lists no changes job that ended success"
      changes_outputs "$run" "$job"
      mg_log "the outputs of changes of replacement run $run, which replaced changes, were not read ahead: full read $read_n read them in $(mg_secs $(($(mg_now_ms) - start))) s"
    fi
  fi
  if [ "$(cat "$state/changes-outputs.run" 2> /dev/null)" != "$run" ]; then
    cp "$state/changes-outputs-$run.json" "$state/changes-outputs.json"
    echo "$run" > "$state/changes-outputs.run"
  fi
}

# changes_outputs <run id> <changes job> [ahead]: the `changes-outputs` artifact of that run created
# while its changes job (one line of JSON) ran, kept as changes-outputs-<run id>.json (the header's
# step 5). Read ahead, outputs missing or not as step 5 says are kept as missing (outputs_missing).
# A read of it refused at every attempt leaves changes unread.
changes_outputs() {
  local run=$1 ahead=${3:-} from to page=1 id='' dir missing
  from=$(jq -r .started_at <<<"$2")
  to=$(jq -r .completed_at <<<"$2")
  while :; do
    mg_read --for changes "the changes-outputs artifact list of run $run, page $page" "$tmp/artifacts" \
      gh api -i "repos/$GITHUB_REPOSITORY/actions/runs/$run/artifacts?name=changes-outputs&per_page=100&page=$page"
    mg_http "$tmp/artifacts"
    if ! id=$(jq -r --arg from "$from" --arg to "$to" \
      'first(.artifacts[] | select(.name == "changes-outputs" and .created_at >= $from and .created_at <= $to) | .id) // empty' \
      "$tmp/artifacts.body" 2> /dev/null); then
      wait_end_refused "the changes-outputs artifact list of run $run, page $page, which GitHub answered with no artifact list" changes
    fi
    [ -z "$id" ] || break
    page=$(mg_next "$tmp/artifacts.headers")
    if [ -z "$page" ]; then
      outputs_missing "$ahead" "$run" "no changes-outputs artifact of run $run was created while its changes job ran, from $from to $to" || return 0
    fi
  done
  dir=$tmp/changes-outputs-$run
  mg_read --for changes "the changes-outputs artifact $id of run $run" /dev/null \
    bash -c 'rm -rf "$1" && mkdir "$1" && gh api "repos/$GITHUB_REPOSITORY/actions/artifacts/$2/zip" > "$1/a.zip" && unzip -q "$1/a.zip" -d "$1"' \
    _ "$dir" "$id"
  if [ ! -f "$dir/changes-outputs.json" ]; then
    outputs_missing "$ahead" "$run" "the changes-outputs artifact $id of run $run holds no changes-outputs.json" || return 0
  elif ! jq -e 'type == "object" and all(.[]; type == "string")' "$dir/changes-outputs.json" > /dev/null 2>&1; then
    outputs_missing "$ahead" "$run" "changes-outputs.json of the changes-outputs artifact $id of run $run is not a JSON object of strings" || return 0
  else
    missing=$(jq -r --argjson keys "$selected_outputs" '. as $o | [$keys[] | select(. as $k | $o | has($k) | not)] | join(", ")' "$dir/changes-outputs.json")
    if [ -n "$missing" ]; then
      outputs_missing "$ahead" "$run" "changes-outputs.json of the changes-outputs artifact $id of run $run lacks the outputs $missing, which ci-ok's SELECTED_BY reads" || return 0
    fi
  fi
  cp "$dir/changes-outputs.json" "$state/changes-outputs-$run.json"
  mg_log "kept the outputs of changes from the changes-outputs artifact $id of run $run${ahead:+, read ahead}"
}

# outputs_missing <ahead> <run id> <why>: outputs of that run that cannot be kept. Read ahead (<ahead>
# not empty), they are kept as missing, in changes-outputs-<run id>.none, and it returns 1;
# otherwise changes, which succeeded, is a failure (wait_end_outputs).
outputs_missing() {
  if [ -n "$1" ]; then
    printf '%s\n' "$3" > "$state/changes-outputs-$2.none"
    mg_log "kept no outputs of changes of replacement run $2, read ahead: $3"
    return 1
  fi
  wait_end_outputs "$3"
}

# poll: the header's step 4. Sets `decision`: `unfinished: <why>` (sleep to the next full read) or
# `full: <why>` (a full read at once).
poll() {
  local status route left_dl left_full bound start code refused=''
  notes_for="the poll at t0+$(mg_secs $(($(mg_now_ms) - t0_ms))) s"
  for status in queued in_progress; do
    route="repos/$GITHUB_REPOSITORY/commits/$HEAD_SHA/check-runs?status=$status&filter=all&per_page=100"
    left_dl=$(mg_left) || wait_end_bound "the $status poll was not made: no time was left"
    if ! left_full=$(mg_left_to "$due_full_ms"); then
      notes+=("the $status poll was not made: the next full read is due")
      refused=yes
      break
    fi
    bound=$left_full
    [ "$(mg_ms "$left_dl")" -ge "$(mg_ms "$left_full")" ] || bound=$left_dl
    start=$(mg_now_ms)
    code=0
    timeout "$bound" bash -c 'source "$0" && gh_read_conditional "$1" "$2"' "$script_dir/gh-read.sh" "$state/poll" "$route" \
      > "$tmp/poll-$status.json" || code=$?
    if [ "$code" -ne 0 ]; then
      mg_left > /dev/null || wait_end_bound "the $status poll was cut at it"
      notes+=("the $status poll was refused or cut after $(mg_secs $(($(mg_now_ms) - start))) s (status $code)")
      refused=yes
    else
      mg_note "the $status poll" $(($(mg_now_ms) - start)) 1
    fi
  done
  if [ -n "$refused" ]; then
    if [ "$(jq -r .nori_only "$state/poll-sets.json")" = true ]; then
      notes+=("and a work waits for a replacement dispatched with no run id, with no other judged job unfinished, so the full read starts at once")
      decision="full: the poll was refused, cut or not made, and a work waits for a replacement dispatched with no run id"
    else
      notes+=("so the poll reads as a judged job still unfinished, and the next full read comes at its time")
      decision="unfinished: the poll was refused, cut or not made"
    fi
    mg_warn
    return 0
  fi
  mg_warn
  if ! decision=$(jq -n -r --slurpfile q "$tmp/poll-queued.json" --slurpfile p "$tmp/poll-in_progress.json" \
    --slurpfile s "$state/poll-sets.json" '
    $s[0] as $sets
    | [$q[0].check_runs[], $p[0].check_runs[]] as $runs
    | [$runs[] | select(.id as $i | $sets.ids | index([$i]))] as $counted
    | [$runs[] | select(.name as $n | ($sets.names[.check_suite.id | tostring] // []) | index([$n]))] as $named
    | if $sets.nori_only then
        "full: a work waits for a replacement dispatched with no run id, and no other judged job is unfinished"
      elif ($counted | length) > 0 then
        "unfinished: \($counted | map("\(.name) \(.status)") | unique | join(", "))"
      elif ($named | length) > 0 then
        "full: \($named | map(.name) | unique | join(", ")), not listed by the last full read"
      elif any($q[0], $p[0]; (.check_runs | length) >= 100) then
        "full: a page of 100 check runs holds no judged job still unfinished, and no later page is read"
      else
        "full: no judged job queued or in progress"
      end' 2> "$tmp/err"); then
    echo "::warning::the poll's answers could not be read ($(head -n 1 "$tmp/err")), so the poll reads as a judged job still unfinished"
    decision="unfinished: the poll's answers could not be read"
  fi
}

# sleep_until <ms>: sleeps to that time, or to the run's bound where that comes first, and ends the
# wait on the bound once it is reached.
sleep_until() {
  local target=$1 now
  [ "$target" -le "$deadline_ms" ] || target=$deadline_ms
  now=$(mg_now_ms)
  if [ "$target" -gt "$now" ]; then
    sleep "$(mg_secs $((target - now)))"
  fi
  mg_left > /dev/null || wait_end_bound "the wait reached it with a judged job still unfinished"
}

# wait_loop <why>: the cadence of the header's step 2, from a first full read that starts at once.
# A poll due by the time that read starts is left to it; one that falls due while it runs comes
# when it ends. A full read is late only where the read before it ended past its due time; a
# sleep that ends a few milliseconds past its time, as a runner's does, is no delay, and the log
# names none.
wait_loop() {
  local k poll_k now late start read_end
  start=$(mg_now_ms)
  judge "$1"
  k=$(((start - t0_ms) / full_ms))
  poll_k=$((start >= t0_ms + k * full_ms + poll_ms ? k : k - 1))
  while :; do
    due_full_ms=$((t0_ms + (k + 1) * full_ms))
    if [ "$poll_k" -lt "$k" ]; then
      poll_k=$k
      sleep_until $((t0_ms + k * full_ms + poll_ms))
      [ "$(mg_now_ms)" -lt "$due_full_ms" ] || continue
      poll
      mg_log "poll: ${decision}"
      case $decision in
        full:*) judge "started by the poll" ;;
      esac
      continue
    fi
    read_end=$(mg_now_ms)
    sleep_until "$due_full_ms"
    now=$(mg_now_ms)
    late=$((now - due_full_ms))
    k=$(((now - t0_ms) / full_ms))
    if [ "$read_end" -gt "$due_full_ms" ]; then
      mg_log "the full read due at t0+$(mg_secs $((due_full_ms - t0_ms))) s starts $(mg_secs "$late") s late, when the read before it has ended"
    fi
    judge "due at t0+$(mg_secs $((due_full_ms - t0_ms))) s"
  done
}

# last_ended: the file of the rule's answer on the last whole full read, or, before one, on no
# listing, where every judged job is unfinished and not listed.
last_ended() {
  if [ ! -f "$state/ended.json" ]; then
    echo '[]' > "$tmp/none.json"
    (cmd_ended "$state/declared.json" "$tmp/none.json") > "$tmp/ended-none.json"
    echo "$tmp/ended-none.json"
  else
    echo "$state/ended.json"
  fi
}

# replacements_log: the header's log of each replacement run, at the wait's end, one line a run the
# wait kept or a line named, read off calls.ndjson, reads.ndjson (the full read in progress, where
# the wait ends inside it, ending now), the kept runs and the last full read's listing. Where no
# call printed a `replacing` or `replaced` line, there is no such run (the wait keeps one only
# after such a line), and it logs nothing.
replacements_log() {
  local kept=$state/replacements.json
  grep -q -F -e '\treplacing\t' -e '\treplaced\t' "$state/calls.ndjson" 2> /dev/null || return 0
  if [ ! -f "$kept" ]; then
    kept=$tmp/kept-none.json
    echo '{}' > "$kept"
  fi
  kept_runs "$tmp/runs.json"
  jq -s . "$state/reads.ndjson" > "$tmp/reads.json" 2> /dev/null || echo '[]' > "$tmp/reads.json"
  if ! jq -n -r --slurpfile calls "$state/calls.ndjson" --slurpfile reads "$tmp/reads.json" --slurpfile runs "$tmp/runs.json" \
    --slurpfile kept "$kept" \
    --slurpfile j "$state/jobs.json" --argjson top "$top" --argjson t0 "$t0_ms" --argjson now "$(mg_now_ms)" \
    --argjson cur "${read_n:-0}" --argjson cur_start "${read_start_ms:-0}" '
    def secs($ms): ($ms | floor) as $a | "\($a / 1000 | floor).\(($a % 1000) + 1000 | tostring | .[1:])";
    def off($ms): ($ms - $t0) as $d | if $d < 0 then "t0-\(secs(- $d)) s" else "t0+\(secs($d)) s" end;
    def ms: fromdate * 1000;
    ($kept[0] // {}) as $k
    | ($runs[0] | map({key: (.id | tostring), value: .}) | from_entries) as $r
    | [$calls[] | .lines |= map(split("\t") | {job: .[0], state: .[1], detail: .[2], top: $top[.[0]],
        run: (if .[1] == "replacing" then .[2] elif .[1] == "replaced" then .[3] else null end)})] as $cs
    | ($reads[0] + (if any($reads[0][]; .read == $cur) then [] else [{read: $cur, start: $cur_start, end: $now}] end)) as $rd
    | ([$k | keys[]] + [$cs[].lines[] | .run // empty | select(test("^[0-9]+$"))] | unique) as $ids
    | $ids[] as $id
    | ($k[$id] // {}) as $kr
    | ($r[$id] // {}) as $run
    | [$cs[] | select(any(.lines[]; .run == $id))] as $namedc
    | ($namedc[0] // null) as $named
    | ([$kr.work // empty] + [$cs[].lines[] | select(.run == $id) | .top // empty] | unique) as $works
    | def of_work: .top as $t | $works | index([$t]) != null;
      (first($cs[] | select(any(.lines[]; (.state == "replaced" or .state == "no-replacement") and of_work))) // null) as $decided
    | (if $run.created_at then ($run.created_at | ms) else null end) as $created
    | any($cs[]; ($created == null or .at >= $created) and ($named == null or .read <= $named.read)
          and any(.lines[]; .state == "replacing" and .detail == "pending" and of_work)) as $pending
    | (if $run.status == "completed" and $run.updated_at then ($run.updated_at | ms) else null end) as $completed
    | (if $named != null and ($pending | not) then "its dispatch returned its id"
       elif $pending then "its dispatch returned no run id" else "its dispatch is not known" end) as $dispatch
    | ([$namedc[].read] + [$decided.read // empty]) as $marked
    | (if $completed == null then null
       else [$rd[] | select(.end > $completed)] as $after
         | first($after[] | select(.read as $x | $marked | index([$x]))) // (if $named == null then first($after[]) else null end) // null
       end) as $lower
    | (if $decided == null then null else first($decided.lines[] | select((.state == "replaced" or .state == "no-replacement") and of_work)) end) as $answer
    | [$j[0][] | select(.name as $n | $top[$n] as $t | $t != null and ($works | index([$t])))] as $orig
    | "replacement run \($id) (work \($kr.work // "not known"), attempt \($kr.attempt // "not known")): \($dispatch); "
      + (if $completed then "completed at \($run.updated_at) (\(off($completed)))" else "not seen completed" end)
      + (if $kr.shown then "; first shown completed by full read \($kr.shown.read) (\(off($kr.shown.start)))" else "" end)
      + "; " + (if $named then "first named by a line on full read \($named.read) (\(off($named.read_start))), by the call at \(off($named.at))"
                else "no line named it" end)
      + "; " + (if $answer then "its work'\''s answer became \(if $answer.state == "replaced" then "replaced \($answer.detail) by run \($answer.run)" else "no-replacement, \($answer.detail)" end) on full read \($decided.read) (\(off($decided.read_start))), by the call at \(off($decided.at))"
                else "its work'\''s answer was not decided" end)
      + "; " + (if $completed == null then "its end for the 30-second bound is not known"
                elif $named != null and ($pending | not) then "its end for the 30-second bound is its completion, \(off($completed))"
                elif $lower == null then "its end for the 30-second bound is on no full read yet"
                else "its end for the 30-second bound lies from full read \($lower.read) (\(off($lower.start))) to \(if $decided then "full read \($decided.read) (\(off($decided.read_start)))" else "a full read not made" end)" end)
      + "; " + (if ($orig | length) > 0 and all($orig[]; .status == "completed") then "the jobs of its work in this run ended by \(off([$orig[].completed_at | ms] | max))"
                else "a job of its work in this run has not ended" end)' > "$tmp/replacements-log" 2> "$tmp/err"; then
    echo "::warning::the wait could not log its replacement runs: $(head -n 1 "$tmp/err")"
    return 0
  fi
  while IFS= read -r line; do mg_log "$line"; done < "$tmp/replacements-log"
}

# kept_runs <out>: the reads of the kept replacement runs' attempt 1 (replacement-<id>.json) that a
# read has written, one JSON array, at <out>: a read refused partway writes none for its run.
kept_runs() {
  local id
  local -a files=()
  if [ -f "$state/replacements.json" ]; then
    for id in $(jq -r '.[].id' "$state/replacements.json"); do
      [ ! -f "$state/replacement-$id.json" ] || files+=("$state/replacement-$id.json")
    done
  fi
  jq -s '.' "${files[@]}" < /dev/null > "$1"
}

# wait_end <ended file> <refused>: writes `needs` from that answer and the kept outputs, and
# `refused` where it is given, and exits 0.
wait_end() {
  local outputs=()
  mg_warn
  replacements_log
  [ ! -f "$state/changes-outputs.json" ] || outputs=("$state/changes-outputs.json")
  if ! (cmd_needs "$1" "${outputs[@]}") > "$tmp/needs"; then
    echo "::error::ci-ok-merge-group.sh wait could not build NEEDS; it writes none, so the verdict fails"
    exit 1
  fi
  mv "$tmp/needs" "$state/needs"
  [ -z "$2" ] || printf '%s\n' "$2" > "$state/refused"
  exit 0
}

# wait_end_failed: ci-ok-replace.sh answered `no-replacement` on this read.
wait_end_failed() {
  jq -r '.failed[] | "::error::\(.name) is a failure of this group: \(.cause)"' "$state/ended.json"
  wait_end "$state/ended.json" ''
}

# wait_end_refused <read> [<job id>]: a read refused at every attempt: the job named (by default
# each job still unfinished) is `unread`.
wait_end_refused() {
  local ended
  ended=$(last_ended)
  echo "::error::this wait could not read $1, so this verdict cannot judge ${2:-the judged jobs still unfinished}, and it fails"
  jq --arg job "${2:-}" '.jobs |= map(if ($job == "" and .state == "unfinished") or .id == $job then .state = "unfinished" | .live = "unread" else . end)' \
    "$ended" > "$tmp/ended-refused.json"
  wait_end "$tmp/ended-refused.json" "$1"
}

# wait_end_outputs <why>: `changes` succeeded and its outputs cannot be read: it is a failure.
wait_end_outputs() {
  echo "::error::$1, so changes, which succeeded, is a failure: this verdict cannot read which jobs it selected"
  jq '.jobs |= map(if .id == "changes" then .state = "failed" | .result = "failure" else . end)' \
    "$state/ended.json" > "$tmp/ended-outputs.json"
  wait_end "$tmp/ended-outputs.json" "the changes-outputs artifact: $1"
}

# wait_end_bound <what>: the run's bound: each unfinished job keeps its live status.
wait_end_bound() {
  local ended bound
  ended=$(last_ended)
  bound="the run's 170-minute bound, $(_gh_read_utc "$deadline") ($age s after its creation at $(<"$state/created_at")): $1; still unfinished: $(jq -r '[.jobs[] | select(.state == "unfinished") | .id] | join(", ") | if . == "" then "none" else . end' "$ended")"
  echo "::error::this verdict reached $bound, and it fails"
  wait_end "$ended" "$bound"
}

cmd_wait() {
  if [ $# -ne 0 ]; then
    usage
    exit 2
  fi
  wait_inputs
  wait_run
  wait_loop "the first"
}

# ---- refuse, verdict, hold and reconcile (the header's) ----

# state_read <name>: that file of the wait's state directory, $RUNNER_TEMP/ci-ok-merge-group,
# printed; nothing where the wait wrote none.
state_read() { [ -z "${RUNNER_TEMP:-}" ] || cat -- "$RUNNER_TEMP/ci-ok-merge-group/$1" 2> /dev/null || true; }

cmd_refuse() {
  if [ $# -ne 0 ]; then
    usage
    exit 2
  fi
  echo "::error::ci-ok is failure on attempt ${GITHUB_RUN_ATTEMPT:-} of this merge-group run, whatever the jobs of it did: a merge group is tested once, the queue builds a new group rather than re-running one, and this attempt judges a tree the queue is no longer waiting on."
  exit 1
}

cmd_verdict() {
  local refused classes bound
  if [ $# -ne 0 ]; then
    usage
    exit 2
  fi
  if [ "${GITHUB_RUN_ATTEMPT:-}" != 1 ]; then
    echo "::error::this is attempt ${GITHUB_RUN_ATTEMPT:-(not named)} of this merge-group run, not its first, which the step that refuses a re-run attempt decided: this verdict reads nothing and fails"
    exit 1
  fi
  # The resumed wait: the wait asked for the upload of merge-group-work, which the step before ran;
  # it resumes here, and leaves needs and refused as `wait` does. One that exits non-zero leaves no
  # needs. (Its subshell sits in no || list, which would turn errexit off inside it.)
  if [ -n "$(state_read upload_dir)" ] && [ -z "$(state_read needs)" ] && [ -z "$(state_read refused)" ]; then
    set +e
    (set -e; wait_resume)
    set -e
  fi
  refused=$(state_read refused)
  if [ -n "$refused" ]; then
    echo "::error::this verdict fails without judging the jobs, because the wait did not see this run through: $refused"
    exit 1
  fi
  classes=$(state_read classes)
  NEEDS=$(state_read needs)
  SELECTED_BY=$(sed -n 's/^selected_by=//p' <<<"$classes")
  PULL_REQUEST_ONLY=$(sed -n 's/^pull_request_only=//p' <<<"$classes")
  ALWAYS_RUN=$(sed -n 's/^always_run=//p' <<<"$classes")
  EVENT=${GITHUB_EVENT_NAME:-}
  HEAD_SHA=${GITHUB_SHA:-}
  export NEEDS SELECTED_BY PULL_REQUEST_ONLY ALWAYS_RUN EVENT HEAD_SHA
  # The run's bound, for ci-ok.sh's reads (runner-shutdown.sh's, for a job that failed).
  unset GH_READ_DEADLINE
  bound=$(state_read deadline)
  [ -z "$bound" ] || export GH_READ_DEADLINE="$bound"
  exec "$script_dir/ci-ok.sh"
}

cmd_hold() {
  if [ $# -ne 0 ]; then
    usage
    exit 2
  fi
  merge_group_fields
  export BASE_SHA BASE_REF HEAD_SHA HEAD_REF
  # The hold's bounds: the age past which it waits no more, the same instant as the wait's bound,
  # and the longest run, taken off it when the run's creation is unread.
  export CI_OK_HOLD_AGE_SECONDS=$RUN_AGE_SECONDS CI_OK_HOLD_RUN_SECONDS=3330
  unset GH_READ_DEADLINE
  exec "$script_dir/ci-ok-hold.sh"
}

cmd_reconcile() {
  local bound start took status=0
  if [ $# -ne 0 ]; then
    usage
    exit 2
  fi
  unset GH_READ_DEADLINE
  bound=$(state_read deadline)
  if [ -n "$bound" ]; then
    export GH_READ_DEADLINE="$bound"
  fi
  start=$(mg_now_ms)
  "$script_dir/ci-ok-reconcile.sh" || status=$?
  took=$(($(mg_now_ms) - start))
  if [ "$took" -gt "$SLOW_MS" ]; then
    echo "::warning::the reconcile step took $(mg_secs "$took") s, more than $((SLOW_MS / 1000)) s: its reads of this head's ci-ok check runs were slow, retried or waited for a spent API budget"
  fi
  exit "$status"
}

if [ $# -lt 1 ]; then
  usage
  exit 2
fi
subcmd=$1
shift
case $subcmd in
  judged) cmd_judged "$@" ;;
  ended) cmd_ended "$@" ;;
  needs) cmd_needs "$@" ;;
  wait) cmd_wait "$@" ;;
  refuse) cmd_refuse "$@" ;;
  verdict) cmd_verdict "$@" ;;
  hold) cmd_hold "$@" ;;
  reconcile) cmd_reconcile "$@" ;;
  *)
    echo "ci-ok-merge-group.sh: unknown subcommand: $subcmd" >&2
    usage
    exit 2
    ;;
esac
