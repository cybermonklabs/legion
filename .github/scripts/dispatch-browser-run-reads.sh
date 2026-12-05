#!/usr/bin/env bash
# The reads of its own run that the browser lane of .github/workflows/dispatch-browser.yaml
# makes, in one file, so that a test can drive them under a stand-in `gh` rather than on a
# runner against GitHub.
#
# Three modes:
#
#   .github/scripts/dispatch-browser-run-reads.sh jobs <out-file> <job>
#   .github/scripts/dispatch-browser-run-reads.sh artifacts <out-file> <job>
#   .github/scripts/dispatch-browser-run-reads.sh blobs-refused
#
# `jobs` reads this run's own attempt's jobs and writes <out-file>: the array of
# {id, name, status, conclusion, started_at, leg} that the report job's readings one and three
# consume - reading one for the legs that owed a blob report, reading three for the legs that did
# not succeed - and that the rows check of dispatch-browser-leg-check.sh reads for the shard legs
# this attempt owes, whether each has started and when. <job> is the id of the job that calls
# dispatch-browser.yaml, the workflow's `${{ inputs.job }}` and the report action's `job` input:
# GitHub names each job of a called workflow `<caller> / <job>`, and `<outer> / <caller> / <job>`
# where ci.yaml is itself called, as `.github/workflows/large-pr-lanes.yaml#approval` calls it;
# one run of a pull request can run several of ci.yaml's three callers of this workflow, so only
# the jobs named under this caller are this lane's.
#
# `artifacts` reads this run's artifacts, every attempt's, and writes <out-file>: the array of
# {id, name, created_at, expired} of this caller's blob report and row lists artifacts, the names
# that start `<job>-blob-` or `<job>-rows-`, which dispatch-browser-leg-check.sh reads - its own
# check for this leg's two artifacts of this attempt, its rows check for each shard leg's row
# lists artifact and when it was made. <job> is the caller's id, as for `jobs`.
#
# `blobs-refused` writes no file and makes no request. It prints the one `::error::` line for a
# blob download `actions/download-artifact` could not complete and exits 0: that step has
# already failed the job, and this one exists only to say what kind of failure it was.
#
# That line names the download step and this run's attempt and nothing else, because this job
# knows nothing else. The download step passes no `github-token`, so the action never reads
# `repos/<owner>/<repo>/actions/runs/<id>/artifacts`: it lists over the internal Twirp
# `ListArtifacts`, asks `GetSignedArtifactURL` for a signed URL and GETs that URL. Job
# 128735037875 of #2983, read 2026-11-08, logs `Redirecting to blob download url:
# https://<storage account>.blob.core.windows.net/actions-results/...` and then `Artifact
# download failed after 5 retries.`, so the list answered and blob storage did not; the same
# step fails with no retry at all when a digest does not match (`Digest validation failed`).
# Which of those it was is in that step's own error line in this job's log, which this mode
# cannot read, so the line names neither a route nor a retry count nor what a re-run would
# find on the run.
#
# Why the jobs route is the attempt endpoint and not `filter=all`. The jobs read once used
# `.../runs/<id>/jobs?filter=all&per_page=100`, which lists every attempt's jobs, so each re-run
# makes the read heavier: measured 2026-11-08 on run 42468236584, `filter=all` answers 276 jobs
# over three pages and GitHub answers HTTP 502 on pages 2 and 3, while
# `.../attempts/<n>/jobs?per_page=100` answers 46 jobs on one page for each of attempts 1 to 6.
# A job of this run reads its own attempt, which is the one it is reporting on, so no read in
# this file uses `filter=all`.
#
# Why thirty jobs to a page. The time GitHub takes to answer a page of this endpoint grows with
# the jobs the page holds, and a page that takes more than about 11 s is often answered HTTP 502.
# Run 46179591750 is a pull request labelled full-ci, with 122 jobs to an attempt. At 100 to a
# page, GitHub refused this read with HTTP 502 on each try of the ladder, in the job that made it
# on each of the run's attempts 2, 3 and 4, although every browser row passed. Read again from a
# pod on 2026-11-28, page 1 at 100 to a page answered HTTP 502 after 11 to 15 s and answered
# once, after 16.2 s; at 50 to a page, each page answered, in 2.6 to 9.0 s, near that limit; at
# 30 to a page, each page answered in 0.9 to 5.5 s, and the five pages together took 19 s, under
# the `timeout 30` that bounds each attempt below. The size of a page changes the time of each
# request, not the time of the whole list: a run with many more jobs takes more than 30 s at any
# size, and the refusal line then says that the attempt stopped at its 30 s bound.
#
# Why no grouping is left. Over `filter=all` the filter ended
# `group_by(.name) | map(max_by(.run_attempt) | …)`, which took the newest attempt of each name
# because the list held several of them. One attempt's snapshot holds one job per name, so there
# is nothing left to group and the pages map straight to the six fields.
#
# Why `--paginate --slurp` and a second `jq` remain. `gh api --paginate --jq` runs the filter
# once per page, and gh refuses `--slurp` beside `--jq` (`the --slurp option is not supported
# with --jq or --template`, gh 2.98.0), so the pages are slurped into one array and the filter
# runs as its own `jq` over that array - which is why the jobs filter opens `.[].jobs[]` and the
# artifacts filter `.[].artifacts[]`. At thirty to a page, an attempt of more than 30 jobs is more
# than one page, and a run's artifacts at a hundred to a page, the most the endpoint gives, are
# more than one page past a hundred: `--paginate` is what follows each of them, so the array holds
# every job of the attempt, or every artifact of the run, and not the first page alone.
#
# Both reads go through gh-read.sh's ladder, in read_pages below, and each attempt is bounded by
# `timeout 30`, which the ladder does not bound: a host that accepts the connection and then
# sends nothing would otherwise hang the step for as long as the job has. A read refused after
# the ladder names the endpoint, which attempt decided the failure - the last one the ladder
# made - and what that attempt did, what each earlier attempt did where it did something else,
# how many attempts that was and the run attempt, and says in those words that it is a failed
# read and not a failed row - the readings and the leg checks name legs, and a reader who meets
# one of these lines must not take it for one. What an attempt did is one of four, read from
# that attempt's own exit status and its own stderr and from no other attempt's: it stopped at
# the 30 s bound, where `timeout` ended it and it exited 124; it answered the HTTP status gh
# printed; it exited some other status, printing no status at all; or it left no exit status on
# record, which is an attempt whose status file was never written.
#
# Everything it reads comes from the process environment - GH_TOKEN, GITHUB_REPOSITORY,
# GITHUB_RUN_ID and GITHUB_RUN_ATTEMPT, as Actions sets them and as each step that runs a read
# sets GH_TOKEN in its `env:`, a key ci_filter_coverage.py's ENV_ALLOWED holds - and never from
# an argument, which every process of the runner can read on the command line.
#
# Run from anywhere: .github/scripts/dispatch-browser-run-reads.sh jobs <out-file> <job>,
# .github/scripts/dispatch-browser-run-reads.sh artifacts <out-file> <job>, or
# .github/scripts/dispatch-browser-run-reads.sh blobs-refused
# CI runs the jobs mode at the step "Read this run's jobs" of each report job (ci.yaml's three and
# the nightly's dispatch-browser-report) and in the rows check of dispatch-browser-leg-check.sh;
# the artifacts mode in both checks of dispatch-browser-leg-check.sh, at the steps
# "Check this leg's own blob report and row lists" and "Compare the shard legs' row ids" of each
# shard and alone leg of dispatch-browser.yaml; the blobs-refused mode at the step
# "Report a refused blob download as a refused read" of the report action,
# .github/actions/dispatch-browser-report/action.yml; and its tests in ci.yaml's test job.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/gh-read.sh
source "$script_dir/gh-read.sh"

usage() {
  echo "::error::dispatch-browser-run-reads.sh takes a mode and its arguments:" \
    ".github/scripts/dispatch-browser-run-reads.sh jobs <out-file> <job>, which writes this" \
    "run's attempt's jobs under the caller <job>, .github/scripts/dispatch-browser-run-reads.sh" \
    "artifacts <out-file> <job>, which writes this run's blob report and row lists artifacts of" \
    "the caller <job>, or .github/scripts/dispatch-browser-run-reads.sh blobs-refused, which" \
    "prints the line for a blob download that could not be completed. It was given: $*"
  exit 1
}

# need <variable>...: refuses, naming the one that is empty or unset. A read made without one of
# these is a 404 or a 401 whose message names neither the run nor the variable that was missing.
need() {
  local input
  for input in "$@"; do
    if [ -z "${!input:-}" ]; then
      echo "::error::dispatch-browser-run-reads.sh needs $input in its environment"
      exit 1
    fi
  done
}

# describe_attempt <attempt directory> <attempt>: what one attempt of the ladder did, in the
# words the refusal line uses, read from that attempt's own exit status and its own stderr and
# from no other attempt's, in four branches and holding no ` and ` of its own: the line joins
# one attempt's clause to the next with ` and `, so a clause holding one of its own reads as
# two attempts. Exit status 124 is `timeout` having ended that attempt at the 30 s bound.
# Otherwise the last `HTTP <n>` gh printed on that attempt's stderr is what that attempt was
# answered. Otherwise the exit status that was recorded is named as it was recorded, rather
# than the attempt being called refused: gh exits 1 where it was refused with no status of its
# own - a resolution failure, a connection refused - but `timeout` exits 127 where it could not
# run gh at all (`timeout: failed to run command 'gh'`) and the attempt exits 137 for a gh that
# was killed, and nothing refused anything in either of those. Otherwise `status.<n>` holds
# nothing, and the words state only what the two files do not hold: no exit status on record,
# which is `status.<n>` unwritten, and no HTTP status printed, which is `stderr.<n>` holding
# none. They name neither file, and they do not say the attempt did not exit: an attempt that
# reaches this branch may well have exited. Measured 2026-11-08, with the wrapper of the third
# of three attempts killed, that wrapper exited 137 and 137 is the status the ladder's attempt
# saw, while nothing had written `status.3`.
#
# What keeps a missing `status.<n>` from ending this read is the `|| true` on the `cat`, not
# the `2>/dev/null` beside it, which only keeps `cat: <dir>/status.3: No such file or
# directory` out of the job log. The `|| true` on the `grep` covers something else: under
# `pipefail` a `grep` that matches nothing exits 1, which is any attempt whose stderr holds no
# `HTTP` status. Measured 2026-11-08 against the test file beside this one: the `cat`'s
# `|| true` taken off alone fails 8 checks, four in each of the two cases that stage a killed
# wrapper; the `grep`'s taken off alone fails 12, eight of them in three cases where every
# file exists; and both `2>/dev/null` taken off fail none, where a by-hand drive of a killed
# wrapper against that last copy prints that one line beside the refusal line and the suite
# prints neither.
#
# Two shapes reach the fourth branch. One is a wrapper killed during an attempt: the
# redirection has made `stderr.<n>` and nothing has written `status.<n>`, and where gh had
# printed a status on that stderr before the wrapper died, the attempt is described from it
# rather than by these words. The test file's case "a killed wrapper whose gh had printed a
# status before it died" is what holds that order: a copy asking whether the status file is
# missing before it greps the stderr fails 2 checks, both in that case, measured 2026-11-08. The
# other shape is a wrapper that never ran at all - driven 2026-11-08 with gh_read given a
# command that does not exist, the line read `attempt 0, which decided the failure, left no
# exit status on record, printing no HTTP status; the ladder made 0 attempts`, `attempts`
# still holding the 0 it was initialised to.
#
# A wrapper killed before it counts its attempt is described by no branch of its own, and it
# misnumbers the attempts that follow it as well as shortening the count: driven 2026-11-08
# with the second of three wrappers killed before its count, the attempt that decided the
# failure - the ladder's third - was described from its own files under the number 2, in a
# line reading `the ladder made 2 attempts`.
describe_attempt() {
  local dir=$1 attempt=$2 attempt_status http
  attempt_status=$(cat "$dir/status.$attempt" 2>/dev/null || true)
  if [ "$attempt_status" = 124 ]; then
    echo "stopped at its 30 s bound"
    return
  fi
  http=$(grep -o 'HTTP [0-9][0-9][0-9]' "$dir/stderr.$attempt" 2>/dev/null | tail -n 1 || true)
  if [ -n "$http" ]; then
    echo "answered $http"
  elif [ -n "$attempt_status" ]; then
    echo "exited $attempt_status, printing no HTTP status"
  else
    echo "left no exit status on record, printing no HTTP status"
  fi
}

# read_pages <dir> <route> <what could not be read> <API>: GET <route>, every page, slurped into
# one array at <dir>/pages, through gh-read.sh's ladder with each attempt bounded by `timeout 30`.
# <dir> is the caller's own scratch directory, which also keeps each attempt's stderr and exit
# status. A read the ladder ends refused prints the one refusal line - <what could not be read>,
# what the attempts did, and that it is a failed read of the <API> API - and exits 1, so the jobs
# read and the artifacts read are refused in the same words, from the same descriptions.
read_pages() {
  local dir=$1 route=$2 unread=$3 api=$4 read_status attempts deciding earlier what n
  # One stderr file and one exit status per attempt, and a count of the attempts the ladder
  # made. gh_read runs its attempts itself and sends every attempt's stderr straight
  # to this script's, with nothing between them, so one capture file cannot be taken apart
  # again afterwards: this wrapper is what keeps the attempts apart. It counts the attempt,
  # gives gh that attempt's own stderr file, writes that attempt's exit status beside it and
  # then puts the stderr file back on stderr, so the job log still holds every attempt's
  # words in order, as the inline read's did, and each attempt is still bounded by
  # `timeout 30`, which the ladder itself does not bound. The status is kept because the
  # bound firing leaves no word of its own in gh's stderr - the attempt exits 124 - and the
  # refusal line below has no other way to tell that case from a refusal gh printed no
  # status for.
  printf '0' > "$dir/attempts"
  set +e
  gh_read bash -c '
    attempt=$(( $(cat "$1/attempts") + 1 ))
    printf "%s" "$attempt" > "$1/attempts"
    timeout 30 gh api --paginate --slurp "$2" 2> "$1/stderr.$attempt"
    status=$?
    printf "%s" "$status" > "$1/status.$attempt"
    cat "$1/stderr.$attempt" >&2
    exit "$status"
  ' bash "$dir" "$route" > "$dir/pages"
  read_status=$?
  set -e
  [ "$read_status" -ne 0 ] || return 0
  attempts=$(cat "$dir/attempts")

  # Every attempt is described from its own two files, and the line attributes each
  # description to the attempt it was read from. Two rounds of this lane's own fault are
  # why. Until 2026-11-08 one file held every attempt's stderr and the last match in it
  # won, which is an earlier attempt's status the moment two attempts are refused for
  # different reasons: an attempt answering `gh: Server Error (HTTP 502)` followed by two
  # answering `error connecting to api.github.com`, which carries no status, produced a
  # line naming HTTP 502 - a status that decided nothing and that sends a reader to
  # GitHub's API health. The repair of that, read on 2026-11-08, then said "no answer
  # within the 30 s bound on each attempt" from the deciding attempt's exit status alone,
  # which is the same fault with a bound in place of a status: two attempts refused with
  # a 502 and a third ended by the bound were all reported as having hit the bound.
  #
  # So the line names the attempt that decided the failure - the last one the ladder made
  # - and what that attempt did, and names an earlier attempt only where that attempt did
  # something else, each with its own number. Where every attempt ended the same way the
  # earlier ones are left unsaid: the deciding attempt's words already cover them, and a
  # list of three identical clauses tells a reader nothing the count does not.
  #
  # Within one attempt the exit status is read before the stderr, and the one shape that
  # tells this order from the other is an attempt that printed a status and then hung:
  # this order reports the 30 s bound, which is what ended that attempt, where reading the
  # stderr first would report the status the attempt had printed before it stopped
  # answering. An attempt that hung without printing anything reads as the bound in either
  # order, its stderr holding no status to find, so the order is not what keeps a silent
  # hang out of the third branch: the 124 check is, wherever it sits.
  #
  # With the command this script runs, an attempt that printed a status and then hung is
  # not a shape the lane has seen: `gh api --paginate` stops at the first page it is
  # refused on, so a page that printed a status ends the call rather than being followed
  # by a page that can hang, and the refusals measured 2026-11-08 on run 42468236584 -
  # HTTP 502 on pages 2 and 3 of the three-page `filter=all` read - were answered by
  # GitHub rather than left hanging. Not seen is not impossible, and nothing here rules it
  # out: such an attempt is reported as the bound and its status is not reported at all.
  # No test fixes this order either - measured 2026-11-08, a copy reading the stderr first
  # and the 124 second fails no check - so what holds it is this paragraph.
  deciding=$(describe_attempt "$dir" "$attempts")
  earlier=""
  for ((n = 1; n < attempts; n++)); do
    what=$(describe_attempt "$dir" "$n")
    if [ "$what" != "$deciding" ]; then
      if [ -z "$earlier" ]; then
        earlier="where attempt $n $what"
      else
        earlier="$earlier and attempt $n $what"
      fi
    fi
  done
  [ -z "$earlier" ] || earlier=", $earlier"
  echo "::error::$unread: of GET $route, attempt $attempts, which decided the failure," \
    "$deciding$earlier; the ladder made $attempts attempts, all on run attempt" \
    "$GITHUB_RUN_ATTEMPT. This error is a failed read of the $api API, not a failed browser" \
    "row. Re-running this job reads the list again."
  exit 1
}

[ "$#" -ge 1 ] || usage "$@"
mode=$1

case "$mode" in
  jobs)
    [ "$#" -eq 3 ] && [ -n "$3" ] || usage "$@"
    out_file=$2
    caller=$3
    need GH_TOKEN GITHUB_REPOSITORY GITHUB_RUN_ID GITHUB_RUN_ATTEMPT

    # This run's own attempt, which is the attempt the job that reads it reports on or checks.
    route="repos/$GITHUB_REPOSITORY/actions/runs/$GITHUB_RUN_ID"
    route="$route/attempts/$GITHUB_RUN_ATTEMPT/jobs?per_page=30"
    scratch=$(mktemp -d)
    trap 'rm -rf "$scratch"' EXIT
    read_pages "$scratch" "$route" \
      "this run's jobs could not be read, so the legs this lane owed are unknown" jobs

    # Each job's leg name is derived here, once, beside the fields it travels with, so the
    # readings and the rows check take it rather than each parsing the job name again.
    #
    # Only the jobs named under this caller are this lane's: `<caller> / <job>`, or
    # `<outer> / <caller> / <job>` where ci.yaml is itself a called workflow.
    # `.github/workflows/large-pr-lanes.yaml#approval` calls ci.yaml, so the legs of an
    # approval-time run are named `approval / dispatch-browser / shard (1)` and the like, and a
    # filter that held the name to start with `<caller> / ` would keep none of them: reading one
    # would find no shard or alone leg and fail ci-ok. So the caller is read as a segment of the
    # name, the text between two ` / `: the name's first segment, or its second under one outer
    # job's name, and it must equal <job> whole. A name holding the caller deeper than that is not
    # this lane's.
    #
    # The jobs API lists every job of the run, including other callers of this workflow, such as
    # dispatch-references beside dispatch-browser-pr when a pull request changes the reference
    # rows' inputs. Their legs have the same names after their own caller segment
    # (`dispatch-references / shard (1)` and `dispatch-browser-pr / shard (1)`, under an outer
    # job's name or not). Without that segment, a read could attribute another caller's red legs
    # to this lane or count rows no blob of this lane holds. A segment that merely starts with
    # the caller's id is another caller's,
    # `dispatch-browser-pr` being no `dispatch-browser`. After the caller's segment, the rest of the
    # name must be one of this workflow's seven jobs, with a matrix leg in brackets after it, and
    # the leg is read from that rest, so it is the same in both forms. ci.yaml's report job,
    # `dispatch-browser-report`, which makes this read, is no job of this workflow, and neither is
    # any other name under the caller's segment.
    #
    # `shard (3)` becomes `shard-3` and `alone (webkit-alone)` becomes `alone-webkit-alone`.
    # `binaries`, `dashboard`, `multiprocess`, `embedder` and `visual` are this workflow's other
    # five jobs: they pass the name filter and get a null leg, so reading one passes them over
    # and reading three names them as holding no row. `binaries` and `dashboard` are in that
    # filter because a build that failed in either leaves the jobs that run rows skipped and no
    # blob report anywhere, so a run read without them is reported as legs that uploaded nothing
    # rather than as the build that handed them nothing. `visual` is in it because a run whose
    # only red job is that one must not read "every leg of this workflow concluded success": the
    # red job fails ci-ok either way, so the gate holds, but the summary a person reads would be
    # wrong. `embedder` is there for the same reason. ci.yaml's own jobs do not get a null leg -
    # the caller's segment drops them first, which is what keeps them out of reading three, since
    # that reading selects on conclusion alone: `dispatch-multiprocess` and
    # `broker-multiprocess` are named under no caller, and under an outer job's name their second
    # segment is their own id, as in `approval / dispatch-multiprocess / dispatch-multiprocess`.
    #
    # `status` and `started_at` travel as the attempt endpoint answers them: by them the rows
    # check tells a leg that has started from one still queued, and a leg carried forward from an
    # earlier attempt, which keeps that attempt's `started_at`, from one this attempt ran again.
    #
    # The project part takes any name that holds no `)`, and the readings take one leg per
    # line, so a project named with a space, a digit or a capital is one leg here rather than
    # two or none. The rest is joined again at ` / ` after the split, so a project holding one is
    # one leg too.
    jq --arg caller "$caller" '
      def after_caller: split(" / ") as $segments | (0, 1) as $at
        | select($segments[$at] == $caller) | $segments[$at + 1:] | join(" / ");
      [.[].jobs[]
        | first(.name | after_caller
            | select(test("^(binaries|dashboard|shard|alone|multiprocess|embedder|visual)( \\(|$)")))
          as $job
        | {id, name, status, conclusion, started_at,
            leg: (($job | capture("^shard \\((?<n>[0-9]+)\\)$") | "shard-\(.n)")
              // ($job | capture("^alone \\((?<p>[^)]*)\\)$") | "alone-\(.p)")
              // null)}]' "$scratch/pages" > "$out_file"
    ;;
  artifacts)
    [ "$#" -eq 3 ] && [ -n "$3" ] || usage "$@"
    out_file=$2
    caller=$3
    need GH_TOKEN GITHUB_REPOSITORY GITHUB_RUN_ID GITHUB_RUN_ATTEMPT

    # The run's artifacts, every attempt's: the route has no attempt of its own, and the rows
    # check reads an earlier attempt's row lists of a leg this attempt carried forward.
    route="repos/$GITHUB_REPOSITORY/actions/runs/$GITHUB_RUN_ID/artifacts?per_page=100"
    scratch=$(mktemp -d)
    trap 'rm -rf "$scratch"' EXIT
    read_pages "$scratch" "$route" "this run's artifacts could not be read" artifacts

    # Only this caller's blob report and row lists artifacts, `<caller>-blob-<leg>-<attempt>` and
    # `<caller>-rows-<leg>-<attempt>`: the hyphen after the caller's id keeps another caller's
    # out, `dispatch-browser-pr-blob-shard-1-1` being no artifact of `dispatch-browser`, and the
    # kind after it keeps out this caller's other uploads (its binaries, its dashboard, a leg's
    # record and test results, the visual job's and the report). An expired artifact is kept
    # with `expired` true, for the leg check to pass over.
    jq --arg caller "$caller" '[.[].artifacts[]
      | select(.name | startswith($caller + "-blob-") or startswith($caller + "-rows-"))
      | {id, name, created_at, expired}]' "$scratch/pages" > "$out_file"
    ;;
  blobs-refused)
    [ "$#" -eq 1 ] || usage "$@"
    # No GH_TOKEN, no repository and no run id: this mode makes no request at all and names no
    # route, so the only thing it has to say is which step failed and on which attempt. What
    # the download action did - which call it made, whether anything was retried - is in that
    # step's own error line, which this process cannot read; the head says the rest.
    need GITHUB_RUN_ATTEMPT
    echo "::error::the legs' blob report artifacts could not be downloaded: the step" \
      "\"Download every leg's blob report\" failed on run attempt $GITHUB_RUN_ATTEMPT, and" \
      "that step's own error line in this job's log says why. This error is a failed read of the" \
      "run's artifacts, not a failed browser row."
    ;;
  *)
    usage "$@"
    ;;
esac
