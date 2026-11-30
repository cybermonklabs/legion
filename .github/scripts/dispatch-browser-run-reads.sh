#!/usr/bin/env bash
# The two reads of its own run that the merge job of .github/workflows/dispatch-browser.yaml
# makes, in one file, so that a test can drive them under a stand-in `gh` rather than on a
# runner against GitHub.
#
# Two modes, after dispatch-browser-samples.sh's two:
#
#   .github/scripts/dispatch-browser-run-reads.sh jobs <out-file> <job>
#   .github/scripts/dispatch-browser-run-reads.sh blobs-refused
#
# `jobs` reads this run's own attempt's jobs and writes <out-file>: the array of
# {id, name, conclusion, leg} that the merge job's two readings consume - reading one for the
# legs that owed a blob report, reading three for the legs that did not succeed. <job> is the id
# of the job that calls dispatch-browser.yaml, the merge job's `${{ inputs.job }}`: GitHub names
# each job of a called workflow `<caller> / <job>`, and `<outer> / <caller> / <job>` where ci.yaml
# is itself called, as `.github/workflows/large-pr-lanes.yaml#approval` calls it; one run of a pull
# request can run several of ci.yaml's three callers of this workflow, so only the jobs named under
# this caller are this lane's.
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
# Why the route is the attempt endpoint and not `filter=all`. The merge job read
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
# page, GitHub refused this read with HTTP 502 on each try of the ladder, in the merge jobs of its
# attempts 2, 3 and 4, although every browser row passed. Read again from a pod on 2026-11-28,
# page 1 at 100 to a page answered HTTP 502 after 11 to 15 s and answered once, after 16.2 s; at
# 50 to a page, each page answered, in 2.6 to 9.0 s, near that limit; at 30 to a page, each page
# answered in 0.9 to 5.5 s, and the five pages together took 19 s, under the 30 s bound of each
# attempt below. The size of a page changes the time of each request, not the time of the whole
# list: a run with many more jobs takes more than 30 s at any size, and the refusal line then says
# that the attempt stopped at its 30 s bound.
#
# Why no grouping is left. Over `filter=all` the filter ended
# `group_by(.name) | map(max_by(.run_attempt) | …)`, which took the newest attempt of each name
# because the list held several of them. One attempt's snapshot holds one job per name, so there
# is nothing left to group and the pages map straight to the four fields.
#
# Why `--paginate --slurp` and a second `jq` remain. `gh api --paginate --jq` runs the filter
# once per page, and gh refuses `--slurp` beside `--jq` (`the --slurp option is not supported
# with --jq or --template`, gh 2.98.0), so the pages are slurped into one array and the filter
# runs as its own `jq` over that array - which is why the filter opens `.[].jobs[]`. At thirty to
# a page, an attempt of more than 30 jobs is more than one page, and `--paginate` is what follows
# each of them, so the array holds every job of the attempt and not the first page alone.
#
# The read goes through the one retry ladder this repository's CI has,
# `.github/scripts/ci-retry.sh#retry_fetch`, which the inline read had none of: five attempts,
# with waits of 10, 20, 40 and 80 s between them, each attempt run under a 30 s bound, because a
# host that accepts the connection and then sends nothing would otherwise hang the step for as
# long as the job has. The helper keeps each attempt's stderr and exit status in a directory
# this call names (the comment at the call says how they are read). The ladder runs through
# gh-read.sh's gh_wait_reset, which waits out a spent API budget only when the wait and one more
# ladder fit within the step's STEP_TIMEOUT_MINUTES and the job's JOB_TIMEOUT_MINUTES, then runs
# the ladder once more, and otherwise fails by name at once: a rate limit lasts longer than the
# ladder's 150 s. A paginated read leaves it no answer to read, so it reads the spent budget off
# GitHub's rate_limit route, and a secondary rate limit, whose retry-after is in that unread
# answer, is one of the ladder's failed attempts.
# A read refused after the ladder names the endpoint, which attempt decided the failure - the
# last one the ladder made - and what that attempt did, what each earlier attempt did where it
# did something else, how many attempts that was and the run attempt, and says in those words
# that it is a failed read and not a failed row - the merge job's readings name legs, and a
# reader who meets one of these lines must not take it for one. What an attempt did is one of
# four, read from that attempt's own exit status and its own stderr and from no other attempt's:
# it stopped at the 30 s bound, where `timeout` ended it and it exited 124; it answered the HTTP
# status gh printed; it exited some other status, printing no status at all; or it left no exit
# status on record, which is attempt 0 of a ladder the helper refused before its first attempt,
# the one ladder that leaves no file.
#
# Everything it reads comes from the process environment - GH_TOKEN, GITHUB_REPOSITORY,
# GITHUB_RUN_ID and GITHUB_RUN_ATTEMPT, as Actions sets them and as the step "Reading one, the
# rows" sets GH_TOKEN in its `env:`, a key ci_filter_coverage.py's ENV_ALLOWED holds - and never
# from an argument, which every process of the runner can read on the command line.
#
# Run from anywhere: .github/scripts/dispatch-browser-run-reads.sh jobs <out-file> <job>, or
# .github/scripts/dispatch-browser-run-reads.sh blobs-refused
# CI runs it in dispatch-browser.yaml's merge job, at the step "Reading one, the rows" for the
# `jobs` mode and at the step "Report a refused blob download as a refused read" for
# `blobs-refused`, and its tests in ci.yaml's test job.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=.github/scripts/ci-retry.sh
source "$script_dir/ci-retry.sh"
# shellcheck source=.github/scripts/gh-read.sh
source "$script_dir/gh-read.sh"

usage() {
  echo "::error::dispatch-browser-run-reads.sh takes a mode and its arguments:" \
    ".github/scripts/dispatch-browser-run-reads.sh jobs <out-file> <job>, which writes this" \
    "run's attempt's jobs under the caller <job>, or .github/scripts/dispatch-browser-run-reads.sh" \
    "blobs-refused, which prints the line for a blob download that could not be completed. It" \
    "was given: $*"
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

# last_attempt <attempt directory>: the highest <n> among the stderr.<n> and status.<n> retry_fetch
# wrote there, which is the last attempt the ladder made, or 0 where it wrote none.
# Its scan mirrors retry_fetch's own numbering in .github/scripts/ci-retry.sh (the names
# stderr.<n> and status.<n>, a suffix with a leading zero or a non-digit skipped), so a change of
# that rule changes each copy, this one and those in check-pr-text.sh, cancel-started-act.sh
# (attempt_words) and dispatch-browser-fetch-binaries.sh; ci-retry.sh may define no second
# function (its header, which ci-retry.test.sh holds it to), which is why each script carries its
# own copy.
last_attempt() {
  local entry n=0
  for entry in "$1"/stderr.* "$1"/status.*; do
    entry=${entry##*.}
    case $entry in '' | 0* | *[!0-9]*) continue ;; esac
    [ "$entry" -le "$n" ] || n=$entry
  done
  echo "$n"
}

# describe_attempt <attempt directory> <attempt>: what one attempt of the ladder did, in the
# words the refusal line uses, read from that attempt's own exit status and its own stderr and
# from no other attempt's, in four branches and holding no ` and ` of its own: the line joins
# one attempt's clause to the next with ` and `, so a clause holding one of its own reads as
# two attempts. The directory is the one the call names in CI_RETRY_ATTEMPT_DIR, where
# retry_fetch writes `status.<n>`, attempt <n>'s exit status, and `stderr.<n>`, what the attempt's
# command wrote on stderr and nothing else (ci-retry.sh's header). Exit status 124 is `timeout`
# having ended that attempt at the helper's 30 s bound, which the helper records as the 124 its
# `timeout` returned. Otherwise the last `HTTP <n>` gh printed on that attempt's stderr is what
# that attempt was answered. Otherwise the exit status that was recorded is named as it was
# recorded, rather than the attempt being called refused: gh exits 1 where it was refused with no
# status of its own - a resolution failure, a connection refused - but `timeout` exits 127 where
# it could not run gh at all (`timeout: failed to run command 'gh'`) and 137 for a gh that was
# killed, and nothing refused anything in either of those. Otherwise `status.<n>` holds nothing,
# and the words state only what the two files do not hold: no exit status on record, which is
# `status.<n>` unwritten, and no HTTP status printed, which is `stderr.<n>` holding none. They
# name neither file, and they do not say the attempt did not exit.
#
# The helper writes both files for every attempt it makes, so what reaches the fourth branch is a
# ladder it refused before its first attempt, over a fifo, a buffer or a token it could not make,
# which leaves no file at all: the highest number is then 0, and the line reads `attempt 0, which
# decided the failure, left no exit status on record, printing no HTTP status; the ladder made 0
# attempts`. The test file's case "the ladder made no attempt, so no attempt left a status on
# record" drives it. What keeps the missing `status.0` from ending this read is the `|| true` on
# the `cat`, and the `2>/dev/null` beside it keeps `cat: <dir>/status.0: No such file or
# directory` out of the job log. The `|| true` on the `grep` covers something else: under
# `pipefail` a `grep` that matches nothing exits 1, which is any attempt whose stderr holds no
# `HTTP` status.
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

[ "$#" -ge 1 ] || usage "$@"
mode=$1

case "$mode" in
  jobs)
    [ "$#" -eq 3 ] && [ -n "$3" ] || usage "$@"
    out_file=$2
    caller=$3
    need GH_TOKEN GITHUB_REPOSITORY GITHUB_RUN_ID GITHUB_RUN_ATTEMPT

    # This run's own attempt, which is the attempt this job is reporting on.
    route="repos/$GITHUB_REPOSITORY/actions/runs/$GITHUB_RUN_ID"
    route="$route/attempts/$GITHUB_RUN_ATTEMPT/jobs?per_page=30"

    pages=$(mktemp)
    # One stderr file and one exit status per attempt, and the number of the last attempt the
    # ladder made, all of them retry_fetch's: it writes `stderr.<n>` and `status.<n>` for attempt
    # <n> in the directory this call names in CI_RETRY_ATTEMPT_DIR (ci-retry.sh's header), while
    # every attempt's words still reach this script's stderr in order, as the inline read's did.
    # Until dispatch://INFRA-2037 a wrapper of this script's own kept those files, because the
    # helper sent every attempt's stderr straight on and one capture of it cannot be taken apart
    # again. The status is kept because the bound firing leaves no word of its own in gh's stderr
    # - the attempt exits 124 - and the refusal line below has no other way to tell that case from
    # a refusal gh printed no status for. The helper records the 124 its own `timeout` returns, so
    # its one bound of 30 s is the bound the refusal line names, and the helper's own line for such
    # an attempt reads `this run's attempt's jobs: attempt 5 of 5 reached its 30s bound (exit
    # 124)`. That line names neither the route nor the run attempt; the refusal line below does,
    # and is the one the merge job's readers are sent to. The test file holds both lines.
    #
    # gh_wait_reset runs the ladder a second time after a wait for a spent budget, and the helper
    # numbers that run's attempts after the first run's in the same directory, 6 to 10, so the
    # refusal line counts the attempts of both runs and names the last of them as the one that
    # decided the failure.
    work=$(mktemp -d)
    trap 'rm -rf "$pages" "$work"' EXIT
    mkdir "$work/jobs-read"
    # The redirection is this shell's own and is applied once: retry_fetch buffers every
    # attempt's output and prints the successful attempt's alone, so no refused attempt's body
    # sits in front of the array in $pages. Every line the ladder writes of its own goes to
    # standard error, where the step log holds it beside gh's: one line for each failed
    # attempt, and an `::error::` line of its own once the fifth is refused. A refused read
    # therefore annotates the step twice, and the line below is the one that names the route,
    # the attempt that decided the failure and the run attempt.
    if ! CI_RETRY_ATTEMPT_DIR="$work/jobs-read" gh_wait_reset retry_fetch "this run's attempt's jobs" 30 -- \
      gh api --paginate --slurp "$route" > "$pages"; then
      attempts=$(last_attempt "$work/jobs-read")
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
      # list of four identical clauses tells a reader nothing the count does not.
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
      deciding=$(describe_attempt "$work/jobs-read" "$attempts")
      earlier=""
      for ((n = 1; n < attempts; n++)); do
        what=$(describe_attempt "$work/jobs-read" "$n")
        if [ "$what" != "$deciding" ]; then
          if [ -z "$earlier" ]; then
            earlier="where attempt $n $what"
          else
            earlier="$earlier and attempt $n $what"
          fi
        fi
      done
      [ -z "$earlier" ] || earlier=", $earlier"
      echo "::error::this run's jobs could not be read, so the legs this lane owed are" \
        "unknown: of GET $route, attempt $attempts, which decided the failure," \
        "$deciding$earlier; the ladder made $attempts attempts, all on run attempt" \
        "$GITHUB_RUN_ATTEMPT. This error is a failed read of the jobs API, not a failed browser" \
        "row. Re-running this job reads the list again." >&2
      exit 1
    fi

    # Each job's leg name is derived here, once, beside the fields it travels with, so the two
    # readings take it rather than each parsing the job name again.
    #
    # Only the jobs named under this caller are this lane's: `<caller> / <job>`, or
    # `<outer> / <caller> / <job>` where ci.yaml is itself a called workflow.
    # `.github/workflows/large-pr-lanes.yaml#approval` calls ci.yaml, so the legs of an
    # approval-time run are named `approval / dispatch-browser / shard (1)` and the like, and a
    # filter that held the name to start with `<caller> / ` would keep none of them: the merge job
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
    # the leg is read from that rest, so it is the same in both forms.
    #
    # `shard (3)` becomes `shard-3` and `alone (webkit-alone)` becomes `alone-webkit-alone`.
    # `binaries`, `merge`, `multiprocess`, `embedder` and `visual` are this workflow's other
    # five jobs: they pass the name filter and get a null leg, so reading one passes them over
    # and reading three names them as holding no row. `binaries` is in that filter because a
    # build that failed leaves the shard and alone jobs skipped and no blob report anywhere, so a
    # run read without it is reported as legs that uploaded nothing rather than as the build that
    # handed them nothing. `visual` is in it because a run whose only red job is that one must
    # not read "every leg of this workflow concluded success": the verdict step fails ci-ok
    # either way, so the gate held, but the summary a person reads was wrong. `embedder` is there
    # for the same reason. ci.yaml's own jobs do not get a null leg - the caller's segment drops
    # them first, which is what keeps them out of reading three, since that reading selects on
    # conclusion alone: `dispatch-multiprocess` and `broker-multiprocess` are named under no
    # caller, and under an outer job's name their second segment is their own id, as in
    # `approval / dispatch-multiprocess / dispatch-multiprocess`.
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
            | select(test("^(binaries|shard|alone|multiprocess|embedder|visual|merge)( \\(|$)")))
          as $job
        | {id, name, conclusion,
            leg: (($job | capture("^shard \\((?<n>[0-9]+)\\)$") | "shard-\(.n)")
              // ($job | capture("^alone \\((?<p>[^)]*)\\)$") | "alone-\(.p)")
              // null)}]' "$pages" > "$out_file"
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
