#!/usr/bin/env bash
# The three ways the scripts beside this file, and the workflow steps that source it, make a GitHub
# call with the run's token: gh_wait_reset, which every gh call goes through, gh_read, a retry
# ladder over it for the calls a single refusal must decide nothing for, and gh_read_conditional,
# one conditional request with no retry and no wait, for a poll.
#
# Sourced, never run: `source "$(dirname "${BASH_SOURCE[0]}")/gh-read.sh"`.
#
# gh_wait_reset [--stderr <file>] <command>...: runs the command once. When it fails on one of
# GitHub's rate limits, it works out when GitHub will answer again and, when that falls before the
# job's limit (or the step's, below) by at least GH_WAIT_MARGIN seconds, logs one ::warning:: line
# naming the wait and the limit, sleeps until then and runs the command once more; when that time
# has passed by the moment it would sleep (a slow host), it runs the command once more at once and
# logs no wait. When that time falls past the limit, or no limit can be read, it runs nothing more
# and fails by name at once. Any other failure keeps the command's status and stderr, not its
# stdout: a failed call can print an error body or only the first pages of a list. The helper
# returns the final run's status, the copy's status if the saved stdout cannot be read, or 75 if
# the helper cannot wait for the rate limit or the retry hits it again, and GH_READ_DEADLINE_STATUS
# (79) where GH_READ_DEADLINE (below) refused or cut it. Its own lines go to stderr. It copies
# stdout only after a successful run.
# Under GH_READ_DEADLINE it runs the command under `timeout --foreground --kill-after=1` of the
# time left to it, and runs nothing once none is left.
#
# --stderr <file> writes the stderr of the run it ended on to <file> instead of stderr, for a
# caller that reads gh's words (a 404 told apart from a refusal); an earlier run's stderr, and
# every line of the helper's own, still reach stderr, where the job log holds them.
#
# The two limits, told apart by the answer alone, its status and its headers, as GitHub's
# documentation defines each (REST API, "Rate limits for the REST API", and GraphQL API, "Rate
# limits and query limits for the GraphQL API", each under "Exceeding the rate limit"); never by
# its message, which is the server's text: a gateway's 504 can say "API rate limit exceeded" as
# well as GitHub's own refusal does.
#   * The hourly budget: a 403 or a 429, or the 200 GraphQL answers its errors with, carrying
#     x-ratelimit-remaining: 0. The helper reads the reset off GET /rate_limit, which GitHub
#     serves free of the budget it reports ("Accessing this endpoint does not count against your
#     REST API rate limit", docs.github.com, REST API, "Rate limit"). The core and graphql budgets
#     are read, the two the callers spend, and the latest reset of those at 0 is waited for;
#     neither at 0 means the window turned over since the refusal, and the command runs once more
#     at once.
#   * A secondary rate limit, which spends no budget: a 403, a 429 or that 200 carrying a
#     retry-after header, whose seconds are waited. GitHub asks for at least a minute where a
#     secondary limit's answer names no retry-after, but such an answer differs from any other 403
#     by its message alone, so the helper does not wait for one: it is the command's own failure,
#     which gh_read's ladder, or the caller, answers.
# Any other answer, a 504 whatever its message says, is the command's own failure.
#
# Where the answer comes from. While the command runs, the first gh on PATH is the helper's own, a
# script in its work directory that runs the real gh (_gh_read_gh), with that directory taken off
# PATH again first: a gh that checks it is the first gh on PATH, as a Legion pane's `legion gh`
# does, still finds itself. So a command that runs gh by name through any wrapper (bash -c, or a
# shell function that runs it under timeout) hands the helper the answer of the last gh it ran. gh
# prints no header of an answer but under GH_DEBUG=api, which logs each request and its answer,
# body and all, from a `* Request at` line to a `* Request took` line, so the helper's gh runs
# `gh api` under GH_DEBUG=api, keeps the answer's status and headers, and hands on gh's stderr
# without the log. Only a `gh api` without --paginate: one request, whose log ends at the last
# `took` line, which a line of the body cannot move. gh release view, edit and upload send a
# GraphQL lookup and a REST request together, and a paginated read sends one per page, so a log of
# theirs holds more than one answer's body (a draft release's name and body, ahead of
# release-push.sh's leak guard, or a raw page) and no one answer's headers that could be picked out
# of it; a redirect gh follows puts the next request's log after the redirect's body, likewise (a
# 304, the answer to a request that carried If-None-Match, is no redirect: its answer is read).
# Those, gh's other commands, and a gh api whose log holds no answer (a failed connection, or a
# stand-in gh that logs nothing) leave an answer unread. When such a command fails with 1, gh's
# status for an answer it refuses, the helper asks GET /rate_limit about the budget that command
# spends: graphql for `gh api graphql`; core for any other `gh api` route, and for `gh run`, `gh
# workflow` and `gh cache`, which call REST routes alone; and either for gh's other commands (`gh
# release`, `gh pr`), which may send both, and for a `gh workflow run` that names no --ref, whose
# default-branch lookup is GraphQL (gh 2.98.0, pkg/cmd/workflow/run/run.go). That budget at 0 is
# the hourly budget's refusal; their secondary limit is the command's own failure. One false wait
# remains: such a command that fails for its own reason (a 404, say) while its budget is at 0, as
# when its own call spent the last unit, or, for those that may send both, while the other budget
# is. A command that ran no gh by name (git, say) spends no budget, and its failure is its own.
#
# Where the limit comes from. GitHub enforces a job's timeout-minutes from the job's start, and
# a step's from the step's, and the runner exposes neither the limit nor the start to a step.
# So both limits are passed in: the job's env sets JOB_TIMEOUT_MINUTES, and a step that carries a
# timeout-minutes of its own sets STEP_TIMEOUT_MINUTES, each the number it stands for, which
# .github/scripts/check-workflow-files.sh holds equal (and it refuses a step with a limit of its
# own that reaches this file and passes none):
#   JOB_TIMEOUT_MINUTES   the job's timeout-minutes, measured from the job's start;
#   STEP_TIMEOUT_MINUTES  optional: the step's own timeout-minutes, measured from the step's.
# and both starts are read off the process tree: GitHub's runner starts one Runner.Worker process
# for each job (actions/runner src/Runner.Listener/JobDispatcher.cs, the worker it spawns per job
# request), before the job's first step, and each step's shell is that process's child. The
# nearest Runner.Worker among this shell's parents is the job's start, and its child on the way
# down is the step's. A third limit, GH_READ_DEADLINE (below), is a time and needs no start. The
# earliest of the limits set is the deadline, and a wait refused past it names it: this job's,
# this step's or this run's limit. With none set, or with either of the first two set and no
# Runner.Worker among the parents (a container job, whose steps run in another process
# namespace, or a run outside Actions), the helper has no deadline and does not wait.
#
# The run's deadline. A caller whose reads must all end by one time, whatever the job's and the
# step's limits allow, sets
#   GH_READ_DEADLINE      optional: that time, in whole epoch seconds.
# ci-ok-merge-group.sh, the merge-group verdict, sets it to 170 minutes after its run's creation
# for each read of its steps after the first, the scripts those steps run included (its hold
# excepted); no other caller sets it. Set, it bounds every read here but gh_read_conditional's,
# whose caller bounds that one (below), and each read it refuses or cuts fails by name with
# GH_READ_DEADLINE_STATUS, 79, a status of its own:
#   * it is a limit of the wait above, as the job's and the step's are, so a spent budget whose
#     reset falls after it (or a secondary limit's retry-after that does) fails by name at once;
#   * gh_wait_reset runs its command under `timeout --foreground --kill-after=1` of the time left
#     to it, as gh_read_left prints it, never rounded up, so a request still in flight then is cut
#     there. The command is then a program (gh, git, bash, timeout), not a shell function, which
#     timeout cannot run. A run cut there (timeout's 124, or its 137 for a command still running a
#     second after the TERM), or not made because no time was left, fails by name, and no rate
#     limit is read for it;
#   * gh_read sleeps no retry pause that would end at or after it, and fails by name instead;
#   * the rate_limit read (_gh_read_reset) is bounded by the lesser of its 30 s and the time
#     left, and is not made once none is left; a spent budget whose rate_limit read it cut, or did
#     not let start, fails by name.
# 75 stays the status of a wait past the job's or the step's limit, and of a spent budget under
# GH_READ_NO_BUDGET_WAIT (below), so a caller tells a read the run's deadline ended from those by
# its status alone, never by the words of its error.
#
# The process group. Each `timeout` the helper runs, the rate_limit read's 30 s with no deadline
# set too, is `timeout --foreground --kill-after=1`, which stays in its caller's process group. So
# a caller that cuts its whole process group, as ci-ok-merge-group.sh's plain `timeout` of its call
# of ci-ok-replace.sh does at the run's deadline, ends the helper's runs and reads with it and
# leaves no gh behind; a `timeout` without --foreground leads a group of its own, which the
# caller's cut misses, and its gh would hold its request open for the rest of its own bound. In
# this mode `timeout` signals its command alone, not the command's children: gh ends on the TERM,
# but a shell that runs gh among other commands (`bash -c 'gh ...; ...'`) ends without it, and
# that gh runs on to its own end or to the end of the caller's group. So a shell under gh_read
# runs such a child through _gh_read_forward <command>..., which passes TERM, INT and HUP on to it
# and returns its status once it has been reaped: the helper's gh runs the real one so
# (_gh_read_gh), and so does ci-ok-merge-group.sh's artifact attempt with its gh
# (changes_artifact). A command still running a second after the TERM is killed, and the cut's
# status is then 137 rather than 124.
#
# A read that waits for no spent budget. With GH_READ_NO_BUDGET_WAIT=1 the helper reads GitHub's
# rate_limit route at neither place it reads it: a spent-budget answer fails by name with 75 at
# once, as one past every limit does, and an unread answer of a command that exited 1 is the
# command's own failure; the pauses of gh_read's ladder stay. ci-ok-merge-group.sh sets it for its
# first read alone, of its run's creation, which waits for no spent budget and bounds each of its
# attempts with a `timeout 30` that the rate_limit read, bounded by 30 s of its own, would outlive.
#
# gh_read <command>...: runs the command through gh_wait_reset, and on any failure but a rate
# limit it could not wait for within a limit runs it again twice, GH_RETRY_SECONDS (10 by
# default; the tests set 0) and then twice as many seconds apart. A rate limit met with no limit
# set (none of the three, or no Runner.Worker to measure the job's and the step's from) keeps
# those two later attempts, as the ladder made them before the wait existed: one may land after a
# short reset. Under GH_READ_DEADLINE it sleeps no pause that would end at or after that time. It
# prints the stdout of the attempt that succeeded and nothing else; every attempt's stderr goes to
# the caller's stderr, where the job log holds it. It returns 0 for the attempt that succeeded,
# GH_READ_DEADLINE_STATUS (79) where GH_READ_DEADLINE refused or cut the attempt it stopped at or
# would end its next pause (above), 75 when gh_wait_reset failed by name otherwise on the attempt
# it stopped at (past a limit, another attempt within seconds cannot find a limit that lifts
# later), and 1 when all three were refused otherwise, which is the caller's to answer: a refused
# jobs list leaves ci-ok-report.sh with no result to name for the jobs that have not ended, a
# refused post leaves no ci-ok at all, and a refused PATCH leaves a stale ci-ok on the head. Its
# callers: the jobs list and the queue branch's tip of ci-ok-report.sh, the `git ls-remote` ref
# reads of ci-ok-hold.sh, the check-run post of post-check-run.sh, the check-run list and each
# PATCH of ci-ok-reconcile.sh, the check-run and annotation reads of runner-shutdown.sh, the jobs
# read of dispatch-browser-run-reads.sh, which bounds each attempt with `timeout 30`, and
# ci-ok-merge-group.sh's reads of its run, its jobs and the artifact it judges from. GitHub
# refuses a call now and then (a 502), and ci-ok, the check main's ruleset requires, is posted
# from what one call answered.
#
# gh_read_conditional <state dir> <route>: one GET of the REST route (as gh api names it:
# repos/<owner>/<repo>/..., its query included), for a poll that must send no more requests than
# it is given. It is one curl request, `curl -sS --max-redirs 0 -D <headers> -H @- [-H
# "If-None-Match: <ETag>"] $GITHUB_API_URL/<route>`, never gh api, which follows a redirect with a
# second request. <state dir> keeps the last 200 answer of each route in one file named by the
# route's sha256, its ETag on the first line and its body after it, so polling two routes keeps
# two; each call snapshots the whole file before its request and carries that snapshot's ETag as
# If-None-Match. A 200 replaces the route's file and prints its body; a 304 prints the snapshot's
# body, after keeping the ETag the 304 carried, if any, with that same body; both return 0. A 304
# with no snapshot is refused even if another call has since kept an answer. GitHub spends no
# rate-limit budget on a 304 (REST API, "Best practices for using the REST API", "Use conditional
# requests if appropriate"). Any other answer
# (a 3xx, which it does not follow, a 4xx, a 5xx, a rate limit) and a request that got no answer
# (a refused or dropped connection) leave the kept file as it was, write one line naming it to
# stderr and return non-zero: curl's own status where curl got no answer, 1 otherwise, and 2
# where no request was made (other arguments, no GH_TOKEN, or a snapshot that could not be read).
# It reads no rate_limit route,
# waits for no rate limit and sleeps nothing, so polling two routes sends two requests a poll,
# refusals included. The token, GH_TOKEN, reaches curl on its standard input (-H @-), written by
# printf, a shell builtin: never on the command line, which every process of the runner can read
# in /proc, and in no file, which a call killed with SIGKILL, whose traps cannot run, would leave
# behind; GITHUB_API_URL, which the runner sets for every step, is the API's base
# (https://api.github.com where it is not set). A caller bounds the request by running it under
# `timeout`, as ci-ok-merge-group.sh's poll does with the time left to its next full read or to
# the run's deadline. A route's file is replaced with one rename of a file the call made for
# itself, and its snapshot reads that file through one open, so concurrent calls cannot pair an
# ETag with another answer's body, even when one replaces the cache while another awaits a 304.
# No lock holds up another call's request.
#
# The helpers a caller that keeps time by the same clock, or reads the same headers, calls, as
# ci-ok-merge-group.sh does:
#   gh_read_now_ms [--up]  the clock in epoch milliseconds, read off `date +%s.%N`: rounded down,
#                          or up with --up, so that a time left from it is never rounded up. Fails,
#                          naming what date printed, on any other answer.
#   gh_read_left <deadline>  the time left to <deadline> (whole epoch seconds) in seconds with
#                          three decimals, the form timeout and sleep take, never rounded up:
#                          `0.200` at 0.8 s past the second before it. Fails, printing nothing,
#                          where less than a millisecond is left, so it never prints 0.000, which
#                          GNU timeout reads as no limit at all.
#   gh_read_utc <epoch>    that time in UTC, as `2026-12-06T00:00:00Z`.
#   gh_read_secs <ms>      <ms> milliseconds as seconds with three decimals, the form timeout and
#                          sleep take: `1.005` for 1005.
#   gh_read_header <name> <file>  the value of the header of that name (in lowercase) in a file
#                          of `Name: value` lines, the last answer's where the file holds several,
#                          each from its `HTTP/` status line on (curl -D's file): the value after
#                          the line's first `:`, so a value that holds one (a URL) is read whole.
#                          gh_wait_reset's answer file, and the headers of a `gh api -i`, are read
#                          alike. Empty where the header or the file is missing.

# Seconds the deadline must leave after the reset: the repeated call and what the step does after
# it run in that time. A gh call takes about a second and a paginated read a few.
GH_WAIT_MARGIN=30
# The status of a read GH_READ_DEADLINE refused or cut (the header's "The run's deadline"), its
# own: none of gh's (1, 2, 4, 8), timeout's (124 to 127, 137) or this helper's other failures (1,
# 75).
GH_READ_DEADLINE_STATUS=79
# This file's absolute path, for the gh the helper puts first on PATH, which sources it: a caller
# may change directory after sourcing it by a relative path.
_GH_READ_SOURCE=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/$(basename "${BASH_SOURCE[0]}")

# Every status is taken with `|| status=$?` and every test sits in an `if`, so a caller under
# `set -e` (and inherit_errexit) reaches the decision below rather than leaving at the first
# refused run.
gh_wait_reset() {
  local into='' dir status=0 kind='' reset=0 seconds until wake now pause limit deadline why failure=''
  local code=75 probe
  if [ "${1:-}" = --stderr ]; then
    into=$2
    shift 2
  fi
  dir=$(mktemp -d) || return 1
  _gh_read_shim "$dir"
  _gh_read_run "$dir" "$@" || status=$?
  # A run GH_READ_DEADLINE cut, or did not let start, has no answer to read.
  failure=$(<"$dir/past")
  if [ -n "$failure" ]; then
    code=$GH_READ_DEADLINE_STATUS
  else
    kind=$(_gh_read_refusal "$status" "$dir")
  fi
  if [ -n "$kind" ]; then
    case $kind in
      budget)
        probe=0
        reset=$(_gh_read_reset 2> "$dir/probe") || probe=$?
        if [ "$probe" -ne 0 ]; then
          failure="GitHub refused this call for its API rate limit, and its rate_limit route did not say when the budget resets ($(head -n 1 "$dir/probe"))"
          reset=0
          # GH_READ_DEADLINE cut that read, or did not let it start.
          [ "$probe" -ne "$GH_READ_DEADLINE_STATUS" ] || code=$probe
        fi
        ;;
      budget\ *) reset=${kind#budget } kind=budget ;;
      secondary\ *) seconds=${kind#secondary } kind=secondary ;;
    esac
    # Read after the rate_limit read, which can take its whole bound (30 s, or the time left to
    # GH_READ_DEADLINE): a clock from before it would sleep that long past the reset, into the
    # margin the deadline check left.
    now=$(date +%s)
    wake=$now
    if [ "$kind" = budget ] && [ "$reset" -gt 0 ]; then
      wake=$((reset + 1 > now ? reset + 1 : now))
      until="the API budget is spent until $(gh_read_utc "$reset")"
    elif [ "$kind" = secondary ]; then
      # A second past it, as for a reset: `now` is whole seconds, up to one behind the clock, so
      # now + seconds can fall up to a second short of the wait GitHub asked for.
      wake=$((now + seconds + 1))
      until="GitHub's secondary rate limit asks this call to wait $seconds s (its retry-after), until $(gh_read_utc "$wake")"
    fi
    if [ -z "$failure" ] && [ "$wake" -gt "$now" ]; then
      if ! limit=$(_gh_read_deadline); then
        failure="$until, and $limit, so this step does not wait for it; re-run the job after that time"
      else
        deadline=${limit%% *} why=${limit#* }
        if [ $((wake + GH_WAIT_MARGIN)) -gt "$deadline" ]; then
          failure="$until, past this $why's limit at $(gh_read_utc "$deadline"); re-run the job after that time"
          [ "$why" != run ] || code=$GH_READ_DEADLINE_STATUS
        fi
      fi
    fi
    if [ -z "$failure" ]; then
      # The refused run's words stay in the log; the run below is the one the caller gets.
      cat "$dir/err" >&2
      now=$(date +%s)
      pause=$((wake > now ? wake - now : 0))
      if [ "$pause" -gt 0 ]; then
        echo "::warning::$until; waiting $pause s for it, within this $why's limit at $(gh_read_utc "$deadline"), then calling once more" >&2
        sleep "$pause"
      fi
      status=0
      _gh_read_run "$dir" "$@" || status=$?
      failure=$(<"$dir/past")
      if [ -n "$failure" ]; then
        code=$GH_READ_DEADLINE_STATUS
      elif [ -n "$(_gh_read_refusal "$status" "$dir")" ]; then
        if [ "$kind" = budget ] && [ "$reset" -gt 0 ]; then
          failure="the API budget is still spent after the wait for its reset at $(gh_read_utc "$reset"); re-run the job once GitHub's rate_limit route shows it back"
        elif [ "$kind" = secondary ]; then
          failure="GitHub refused this call for its rate limit again after the wait ($until); re-run the job"
        else
          failure="GitHub refused this call for its API rate limit twice, and its rate_limit route showed neither the core nor the graphql budget at 0 between the two; re-run the job"
        fi
      fi
    fi
  fi
  if [ -n "$into" ]; then
    cat "$dir/err" > "$into"
  else
    cat "$dir/err" >&2
  fi
  if [ -n "$failure" ]; then
    echo "::error::$failure" >&2
    status=$code
  elif [ "$status" -eq 0 ]; then
    # A caller that checks the status in a condition disables errexit here.
    cat "$dir/out" || {
      status=$?
      printf 'gh-read.sh: could not read the saved output of %s (exit %s)\n' "${1##*/}" "$status" >&2
    }
  elif [ ! -s "$dir/err" ]; then
    printf 'gh-read.sh: %s exited %s without writing to stderr. Its stdout is not passed on.\n' "${1##*/}" "$status" >&2
  fi
  rm -rf "$dir"
  return "$status"
}

gh_read() {
  local attempt output status pause
  for attempt in 1 2 3; do
    if output=$(gh_wait_reset "$@"); then
      printf '%s' "$output"
      return 0
    else
      status=$?
    fi
    # GH_READ_DEADLINE refused or cut the attempt: none can be made after it.
    if [ "$status" -eq "$GH_READ_DEADLINE_STATUS" ] && [ -n "${GH_READ_DEADLINE:-}" ]; then
      return "$status"
    fi
    # Past a limit, later attempts within seconds meet the same refusal; with no limit set, the
    # ladder's later attempts are the only retry there is, and one may land after a short reset.
    if [ "$status" -eq 75 ] && _gh_read_deadline > /dev/null; then
      return 75
    fi
    [ "$attempt" -lt 3 ] || break
    pause=$((attempt * ${GH_RETRY_SECONDS:-10}))
    _gh_read_pause_fits "$pause" || return "$GH_READ_DEADLINE_STATUS"
    sleep "$pause"
  done
  [ "$status" -ne 75 ] || return 75
  return 1
}

gh_read_conditional() {
  if [ "$#" -ne 2 ]; then
    echo "gh-read.sh: gh_read_conditional takes <state dir> <route>, and was given $# argument(s)" >&2
    return 2
  fi
  if [ -z "${GH_TOKEN:-}" ]; then
    echo "gh-read.sh: gh_read_conditional reads GitHub with GH_TOKEN, which is not set, so it makes no request" >&2
    return 2
  fi
  # A subshell, so the traps that remove its scratch files, on a signal too, are its own.
  (
    state=$1 route=${2#/} status=0 etag='' new='' api=${GITHUB_API_URL:-https://api.github.com}
    key=$(printf '%s' "$route" | sha256sum) || exit 2
    kept=$state/${key%% *}
    mkdir -p "$state" || exit 2
    work=$(mktemp -d) || exit 2
    # new: the file this call writes the route's next kept answer to, made only where it keeps
    # one, so no other call of the route writes into it or removes it.
    trap 'rm -rf "$work" "$new"' EXIT
    trap 'exit 129' HUP
    trap 'exit 130' INT
    trap 'exit 143' TERM
    # One open of the atomically replaced file keeps this request's ETag and body together.
    if [ -f "$kept" ]; then
      if ! cat "$kept" > "$work/snapshot"; then
        echo "gh-read.sh: the conditional read of $route could not snapshot the kept answer in $state, so it makes no request" >&2
        exit 2
      fi
      etag=$(head -n 1 "$work/snapshot")
    fi
    if_none_match=()
    [ -z "$etag" ] || if_none_match=(-H "If-None-Match: $etag")
    # curl writes no file for an answer with no body (a 304).
    : > "$work/body"
    # The token goes to curl on its stdin, which nothing else of this request reads.
    code=$(printf 'Authorization: Bearer %s\n' "$GH_TOKEN" |
      curl -sS --max-redirs 0 -D "$work/headers" -o "$work/body" -w '%{http_code}' \
        -H @- -H 'Accept: application/vnd.github+json' "${if_none_match[@]}" \
        "${api%/}/$route" 2> "$work/curl") || status=$?
    if [ "$status" -ne 0 ]; then
      echo "gh-read.sh: the conditional read of $route got no answer: curl exited $status ($(head -n 1 "$work/curl")); the kept answer stays as it was, and the read is not retried" >&2
      exit "$status"
    fi
    case $code in
      200)
        etag=$(gh_read_header etag "$work/headers")
        if ! new=$(mktemp "$kept.XXXXXX") || ! { printf '%s\n' "$etag" && cat "$work/body"; } > "$new" ||
          ! mv "$new" "$kept"; then
          echo "gh-read.sh: the conditional read of $route was answered 200, and its answer could not be kept in $state" >&2
          exit 1
        fi
        cat "$work/body"
        ;;
      304)
        if [ ! -f "$work/snapshot" ]; then
          echo "gh-read.sh: the conditional read of $route was answered 304 Not Modified, and $state keeps no answer of it to print" >&2
          exit 1
        fi
        fresh=$(gh_read_header etag "$work/headers")
        if [ -n "$fresh" ] && [ "$fresh" != "$etag" ]; then
          if ! new=$(mktemp "$kept.XXXXXX") || ! { printf '%s\n' "$fresh" && tail -n +2 "$work/snapshot"; } > "$new" ||
            ! mv "$new" "$kept"; then
            echo "gh-read.sh: the conditional read of $route was answered 304 Not Modified with a new ETag, which could not be kept in $state" >&2
            exit 1
          fi
        fi
        tail -n +2 "$work/snapshot"
        ;;
      3*)
        echo "gh-read.sh: the conditional read of $route was answered HTTP $code, a redirect to $(gh_read_header location "$work/headers"), which it does not follow; the kept answer stays as it was, and the read is not retried" >&2
        exit 1
        ;;
      *)
        echo "gh-read.sh: the conditional read of $route was answered HTTP $code ($(head -c 300 "$work/body" | tr '\n' ' ')); the kept answer stays as it was, and the read is not retried" >&2
        exit 1
        ;;
    esac
  )
}

# gh_read_header <name> <file>: the header's. It reads every file of headers here: the -D file of
# gh_read_conditional's curl, gh_wait_reset's answer file (_gh_read_refusal), and a caller's `gh
# api -i` headers.
gh_read_header() {
  [ -f "$2" ] || return 0
  awk -v name="$1" '
    { sub(/\r$/, "") }
    /^HTTP\// { value = "" }
    { i = index($0, ":") }
    i && tolower(substr($0, 1, i - 1)) == name { value = substr($0, i + 1); sub(/^[ \t]+/, "", value) }
    END { print value }
  ' "$2"
}

# _gh_read_pause_fits <seconds>: whether a pause of gh_read's ladder that long ends before
# GH_READ_DEADLINE, which it always does when that is unset; where it would end at or after it,
# logs an ::error:: naming the deadline and fails.
_gh_read_pause_fits() {
  local left
  [ -n "${GH_READ_DEADLINE:-}" ] || return 0
  if left=$(_gh_read_ms_left "$GH_READ_DEADLINE") && [ "$left" -gt $(($1 * 1000)) ]; then
    return 0
  fi
  echo "::error::gh_read's next attempt would come after a pause of $1 s, at or after the run's deadline at $(gh_read_utc "$GH_READ_DEADLINE") (GH_READ_DEADLINE), so the read is refused without it" >&2
  return 1
}

# _gh_read_shim <dir>: writes <dir>/bin/gh, the gh the commands of one gh_wait_reset meet first
# on PATH, and <dir>/gh, the path of the real one (the gh on PATH now, or the real gh an
# enclosing gh_wait_reset named in GH_READ_GH, so a helper run inside another's command does not
# take that one's gh for the real gh). Writes neither when there is no gh on PATH: the command
# then runs as it is and leaves no answer to read.
_gh_read_shim() {
  local real=${GH_READ_GH:-}
  [ -n "$real" ] || real=$(type -P gh) || return 0
  mkdir -p "$1/bin" || return 0
  printf '%s\n' "$real" > "$1/gh"
  printf '#!/usr/bin/env bash\nsource %q && _gh_read_gh %q "$@"\n' "$_GH_READ_SOURCE" "$1/answer" > "$1/bin/gh"
  chmod +x "$1/bin/gh"
}

# _gh_read_run <dir> <command>...: runs the command once, its stdout in <dir>/out and its stderr
# in <dir>/err, with the helper's gh first on PATH where _gh_read_shim wrote one. Under
# GH_READ_DEADLINE it runs it under `timeout --foreground --kill-after=1` of the time left
# (gh_read_left; the header's "The process group" says why), and runs nothing once none is left;
# <dir>/past then holds the error that names the deadline, for a run cut there or not made, and is
# empty otherwise. Returns the command's status (timeout's 124 for a run it cut, or 137 for one it
# had to kill), or GH_READ_DEADLINE_STATUS for a run it did not make.
_gh_read_run() {
  local dir=$1 status=0 left=''
  shift
  : > "$dir/answer"
  : > "$dir/past"
  if [ -n "${GH_READ_DEADLINE:-}" ]; then
    if ! [[ $GH_READ_DEADLINE =~ ^[0-9]+$ ]]; then
      echo "GH_READ_DEADLINE is '$GH_READ_DEADLINE', not a whole number of epoch seconds, so this call is not made" > "$dir/past"
    elif ! left=$(gh_read_left "$GH_READ_DEADLINE"); then
      echo "the run's deadline at $(gh_read_utc "$GH_READ_DEADLINE") (GH_READ_DEADLINE) has passed, so this call is not made" > "$dir/past"
    fi
    if [ -s "$dir/past" ]; then
      : > "$dir/out"
      : > "$dir/err"
      return "$GH_READ_DEADLINE_STATUS"
    fi
    set -- timeout --foreground --kill-after=1 "$left" "$@"
  fi
  if [ -x "$dir/bin/gh" ]; then
    GH_READ_GH=$(<"$dir/gh") PATH="$dir/bin:$PATH" "$@" > "$dir/out" 2> "$dir/err" || status=$?
  else
    "$@" > "$dir/out" 2> "$dir/err" || status=$?
  fi
  # timeout's 124, or its 137 for a command it had to kill, with no time left is the deadline's
  # cut, not the command's own end.
  if [ -n "$left" ] && { [ "$status" -eq 124 ] || [ "$status" -eq 137 ]; } && ! gh_read_left "$GH_READ_DEADLINE" > /dev/null; then
    echo "this call was cut at the run's deadline at $(gh_read_utc "$GH_READ_DEADLINE") (GH_READ_DEADLINE), $left s after it started, before it ended" > "$dir/past"
  fi
  return "$status"
}

# _gh_read_forward <command>...: runs the command as a child of this shell, and returns its status
# once the child has been reaped: the way a shell under gh_read runs a child that a signal sent to
# that shell alone must reach (the header's "The process group"). A TERM, INT or HUP that comes
# while the command runs is passed on to the child, and one that comes before the child's pid is
# known is passed on once it is. Requires Bash 5.2: `wait -p waited "$pid"` unsets waited on entry
# and sets it to the child's pid only when returning its status, including a cached status for a
# child already reaped. A trapped signal instead ends wait with 128 + its number and leaves waited
# unset, even if the child has just ended. The helper waits again until wait returns 128 or less
# or identifies the child, so a signal's status cannot replace the child's own, even above 128
# (gh-read.test.sh holds it). The child starts from a subshell in the background. A background
# simple command starts with INT and QUIT ignored and stdin at /dev/null; gh keeps an ignored INT
# until it sets a handler. A subshell's exec starts it with the signals this shell started with (measured
# with bash 5.2.21; gh-read.test.sh holds it). The subshell hands the child this shell's stdin
# (`gh api --input -` reads it), or none where the caller closed it. The assignments and
# redirections of the call (`NAME=value _gh_read_forward <command>... 2> <file>`) reach the child.
# The helper prints nothing itself; where a signal it does not trap kills the child (KILL, SEGV or
# ABRT; not PIPE), bash prints its job notice (`<this file>: line <n>: <pid> Killed ( ... )` for
# KILL) to the call's stderr, and so, for _gh_read_gh, into the trace (measured with bash 5.2.37).
# It traps TERM, INT and HUP while the child runs and leaves them at their defaults when it
# returns, so a caller with traps of its own for them does not call it.
_gh_read_forward() {
  local pid='' pending='' stdin='' status=0 waited
  { exec {stdin}<&0; } 2> /dev/null || stdin=''
  trap 'if [ -n "$pid" ]; then kill -s TERM "$pid" 2> /dev/null; else pending=TERM; fi' TERM
  trap 'if [ -n "$pid" ]; then kill -s INT "$pid" 2> /dev/null; else pending=INT; fi' INT
  trap 'if [ -n "$pid" ]; then kill -s HUP "$pid" 2> /dev/null; else pending=HUP; fi' HUP
  (
    if [ -n "$stdin" ]; then
      exec "$@" <&"$stdin" {stdin}<&-
    fi
    exec "$@" <&-
  ) &
  pid=$!
  [ -z "$pending" ] || kill -s "$pending" "$pid" 2> /dev/null
  [ -z "$stdin" ] || exec {stdin}<&-
  while :; do
    status=0
    wait -p waited "$pid" || status=$?
    if [ "$status" -le 128 ] || [ -n "${waited:-}" ]; then
      break
    fi
  done
  trap - TERM INT HUP
  return "$status"
}

# _gh_read_gh <answer file> <gh argument>...: the real gh ($GH_READ_GH) with those arguments, as
# the gh <dir>/bin/gh runs, with <dir>/bin taken off the front of PATH (the header says why). The
# answer file gets an answer (_gh_read_answer), or `unread <budget>...`, the budgets the command
# can spend (_gh_read_budgets), where no answer can be read. `gh api` without --paginate, one
# request, runs under GH_DEBUG=api; every other gh command, a paginated `gh api` among them
# (several requests, each page's body inside the log), is unread and runs as it is, by exec.
#
# The traced gh runs as a child here, through _gh_read_forward, so a TERM, INT or HUP sent to this
# process alone (`timeout --foreground`) is passed on to it, and the log, in the helper's work
# directory, is read and removed once gh has been reaped. GH_DEBUG=api and the log reach gh alone.
_gh_read_gh() {
  local answer=$1 status=0 arg traced='' trace budgets
  shift
  PATH=${PATH#"${answer%/answer}/bin:"}
  budgets=$(_gh_read_budgets "$@")
  if [ "${1:-}" = api ]; then
    traced=yes
    for arg in "$@"; do
      [ "$arg" != --paginate ] || traced=''
    done
  fi
  if [ -z "$traced" ] || ! trace=$(mktemp "$answer.trace.XXXXXX"); then
    echo "unread $budgets" > "$answer"
    exec "$GH_READ_GH" "$@"
  fi
  GH_DEBUG=api _gh_read_forward "$GH_READ_GH" "$@" 2> "$trace" || status=$?
  _gh_read_answer "$trace" "$answer" "$budgets" >&2
  rm -f "$trace"
  return "$status"
}

# _gh_read_budgets <gh argument>...: the budgets a gh command can spend, as GET /rate_limit names
# them: `graphql` for `gh api graphql`, `core` for any other `gh api` route (its first argument
# that is no flag and no flag's value) and for `gh run`, `gh workflow` and `gh cache` (REST
# routes alone: the actions API), and `core graphql` for a `gh workflow run` with no --ref (its
# default-branch lookup is GraphQL) and for gh's other commands.
_gh_read_budgets() {
  local arg skip='' route=''
  case ${1:-} in
    api) ;;
    run | cache)
      echo core
      return
      ;;
    workflow)
      if [ "${2:-}" = run ]; then
        for arg in "$@"; do
          case $arg in
            -r | -r?* | --ref | --ref=*)
              echo core
              return
              ;;
          esac
        done
        echo core graphql
      else
        echo core
      fi
      return
      ;;
    *)
      echo core graphql
      return
      ;;
  esac
  shift
  for arg in "$@"; do
    if [ -n "$skip" ]; then
      skip=''
      continue
    fi
    case $arg in
      -X | --method | -H | --header | -f | --raw-field | -F | --field | --input | -q | --jq | \
        -t | --template | -p | --preview | --hostname | --cache) skip=yes ;;
      -*) ;;
      *)
        route=$arg
        break
        ;;
    esac
  done
  if [ "$route" = graphql ]; then echo graphql; else echo core; fi
}

# _gh_read_answer <log> <answer file> <budgets>: prints the lines of gh's own in a GH_DEBUG=api log
# and writes its answer to the answer file. The log of one request runs from the first `* Request
# at` line to the last `* Request took` line, and is left out whole: the answer's body is printed
# inside it as it came, so a raw body's line can read like any of gh's own markers, and only the
# last `took` is surely gh's (the body precedes it). The answer file gets the status off the first
# `< HTTP/` line, the URL off the `* Request to` line before it, then the headers after the
# status, one `Name: value` a line, to the first line that is no header; the body comes after that
# line, so nothing in it is read as a header. A 3xx other than a 304 is a redirect gh follows, and
# the next request's log comes after the redirect's body, so no line of it is surely gh's; a log
# with no answer (a failed connection) has none to read: both write `unread <budgets>`. A 304, the
# answer to a request that carried If-None-Match, is the one answer gh got, though gh exits 1 on
# it: it is written as an answer, and names no rate limit. Lines before the request and after its
# end are gh's own and are printed as they came (gh closes a request on a failed connection too,
# then prints its error), and a request gh never closed (gh killed mid-request) ends the log with
# nothing of gh's own after it.
_gh_read_answer() {
  awk -v answer="$2" -v budgets="$3" '
    NR == FNR {
      if (!first && /^\* Request at /) first = FNR
      if (/^\* Request took /) last = FNR
      next
    }
    !first || FNR < first || (last >= first && FNR > last) { print; next }
    !code && /^\* Request to / { url = $4; next }
    !code && /^< HTTP\// { code = $3; next }
    code && !body && /^< / { headers = headers substr($0, 3) "\n"; next }
    code { body = 1 }
    END {
      if (code == "" || (code ~ /^3/ && code != "304")) print "unread " budgets > answer
      else printf "%s\n%s\n%s", code, url, headers > answer
    }
  ' "$1" "$1"
}

# _gh_read_refusal <status> <dir>: what a failed run's answer (<dir>/answer) says, by its status
# and headers alone (the header above): `secondary <seconds>` for a 403 or a 429, or a 200 from
# GraphQL (the path /graphql, or GitHub Enterprise Server's /api/graphql; a REST route such as
# repos/o/graphql only ends in it), with a retry-after; `budget` for one with
# x-ratelimit-remaining: 0; nothing for any other answer (a REST 200 that spent the last unit
# before gh failed on its own, say), or where no gh ran by name (an empty answer). An unread
# answer is decided by GitHub's rate_limit route: `budget <reset>` when it shows a budget the
# command spends at 0, nothing when it shows none, does not answer or is not asked
# (_gh_read_reset: GH_READ_NO_BUDGET_WAIT=1, or GH_READ_DEADLINE passed). It is asked only when the
# command exited 1, which is how gh exits on an answer it refuses: a command its caller's timeout
# ended (124) or a signal killed was answered nothing, and the read would add its 30 s bound to
# every such attempt of an outage that holds connections open.
_gh_read_refusal() {
  local code url path retry reset
  [ "$1" -ne 0 ] || return 0
  code=$(sed -n 1p "$2/answer")
  url=$(sed -n 2p "$2/answer")
  path=${url#*://}
  path=/${path#*/}
  path=${path%%\?*}
  case $code in
    unread\ *)
      # The budgets are words, unquoted on purpose.
      # shellcheck disable=SC2086
      if [ "$1" -eq 1 ] && reset=$(_gh_read_reset ${code#unread } 2> /dev/null) && [ "$reset" -gt 0 ]; then
        echo "budget $reset"
      fi
      return 0
      ;;
    403 | 429) ;;
    200) [ "$path" = /graphql ] || [ "$path" = /api/graphql ] || return 0 ;;
    *) return 0 ;;
  esac
  retry=$(gh_read_header retry-after "$2/answer")
  if [[ $retry =~ ^[0-9]+$ ]]; then
    echo "secondary $retry"
  elif [ "$(gh_read_header x-ratelimit-remaining "$2/answer")" = 0 ]; then
    echo budget
  fi
}

# _gh_read_reset [<budget>...]: prints the latest reset (epoch seconds) of the named budgets (core
# and graphql when none is named) that GET /rate_limit reports at 0, or 0 when none is. Fails with
# the reason on stderr (gh's words, or the helper's) when the route does not answer within its
# bound: 30 s, like every read the ladder makes, or the time left to GH_READ_DEADLINE where that
# is less, under `timeout --foreground --kill-after=1` (the header's "The process group" says why).
# Asks nothing and fails under GH_READ_NO_BUDGET_WAIT=1. Fails with GH_READ_DEADLINE_STATUS where
# GH_READ_DEADLINE has passed, so it asks nothing, or cut the read.
_gh_read_reset() {
  local reset budget picks='' bound=30 left status=0
  [ "$#" -gt 0 ] || set -- core graphql
  if [ "${GH_READ_NO_BUDGET_WAIT:-}" = 1 ]; then
    echo "GH_READ_NO_BUDGET_WAIT is 1: it was not asked, and this read waits for no reset" >&2
    return 1
  fi
  if [ -n "${GH_READ_DEADLINE:-}" ]; then
    if ! left=$(_gh_read_ms_left "$GH_READ_DEADLINE"); then
      echo "the run's deadline at $(gh_read_utc "$GH_READ_DEADLINE") (GH_READ_DEADLINE) had passed: it was not asked" >&2
      return "$GH_READ_DEADLINE_STATUS"
    fi
    [ "$left" -ge 30000 ] || bound=$(gh_read_secs "$left")
  fi
  for budget in "$@"; do
    picks+="${picks:+, }.resources.$budget"
  done
  reset=$(timeout --foreground --kill-after=1 "$bound" gh api rate_limit \
    --jq "[$picks | select(. != null and .remaining == 0) | .reset] | max // 0") || status=$?
  if [ "$status" -ne 0 ]; then
    if { [ "$status" -eq 124 ] || [ "$status" -eq 137 ]; } && [ "$bound" != 30 ]; then
      echo "its read was cut at the run's deadline at $(gh_read_utc "$GH_READ_DEADLINE") (GH_READ_DEADLINE)" >&2
      return "$GH_READ_DEADLINE_STATUS"
    fi
    return 1
  fi
  if ! [[ $reset =~ ^[0-9]+$ ]]; then
    echo "it answered '$reset', not an epoch" >&2
    return 1
  fi
  echo "$reset"
}

# _gh_read_deadline: prints `<epoch> <job|step|run>`, the earliest of the limits set and which it
# is (the header's "Where the limit comes from"), or fails printing why there is none to wait
# within.
_gh_read_deadline() {
  local job=${JOB_TIMEOUT_MINUTES:-} step=${STEP_TIMEOUT_MINUTES:-} run=${GH_READ_DEADLINE:-} name value
  local pid=$$ child='' line comm worker='' boot ticks job_end step_end
  local -a fields
  if [ -n "$run" ] && ! [[ $run =~ ^[0-9]+$ ]]; then
    echo "GH_READ_DEADLINE is '$run', not a whole number of epoch seconds"
    return 1
  fi
  if [ -z "$job" ] && [ -z "$step" ]; then
    if [ -n "$run" ]; then
      echo "$run run"
      return 0
    fi
    echo "this step names no time limit to wait within (JOB_TIMEOUT_MINUTES is not set)"
    return 1
  fi
  for name in JOB_TIMEOUT_MINUTES STEP_TIMEOUT_MINUTES; do
    value=${!name:-}
    if [ -n "$value" ] && ! [[ $value =~ ^[0-9]+$ ]]; then
      echo "$name is '$value', not a whole number of minutes"
      return 1
    fi
  done
  # /proc/<pid>/stat: `<pid> (<comm>) <state> <ppid> ...`, the start time 20 fields after the
  # comm, in clock ticks since boot. The comm can hold spaces and parentheses, so the fields are
  # read after its last `)`.
  while [ "$pid" -gt 1 ] && read -r line 2> /dev/null < "/proc/$pid/stat"; do
    comm=${line#*\(}
    comm=${comm%)*}
    read -ra fields <<< "${line##*) }"
    if [ "$comm" = Runner.Worker ]; then
      worker=$pid
      break
    fi
    child=$pid
    pid=${fields[1]}
  done
  if [ -z "$worker" ] || [ -z "$child" ]; then
    echo "this step's start cannot be read: no Runner.Worker process is among its parents"
    return 1
  fi
  boot=$(awk '$1 == "btime" { print $2 }' /proc/stat)
  ticks=$(getconf CLK_TCK)
  read -ra fields <<< "$(_gh_read_stat_after_comm "$worker")"
  job_end=$((boot + fields[19] / ticks + ${job:-0} * 60))
  read -ra fields <<< "$(_gh_read_stat_after_comm "$child")"
  step_end=$((boot + fields[19] / ticks + ${step:-0} * 60))
  if [ -n "$job" ] && { [ -z "$step" ] || [ "$job_end" -le "$step_end" ]; }; then
    value="$job_end job"
  else
    value="$step_end step"
  fi
  if [ -n "$run" ] && [ "$run" -lt "${value%% *}" ]; then
    value="$run run"
  fi
  echo "$value"
}

# gh_read_now_ms [--up]: the header's. It reads `date +%s.%N`: `date +%s` is whole seconds, up to
# one behind the clock, and a time left from it would give a call 0.2 s before a deadline a whole
# second.
gh_read_now_ms() {
  local now
  now=$(date +%s.%N) || return 1
  if ! [[ $now =~ ^([0-9]+)\.([0-9]{9})$ ]]; then
    echo "gh-read.sh: date +%s.%N printed '$now', not a time" >&2
    return 1
  fi
  if [ "${1:-}" = --up ]; then
    echo $((10#${BASH_REMATCH[1]} * 1000 + (10#${BASH_REMATCH[2]} + 999999) / 1000000))
  else
    echo $((10#${BASH_REMATCH[1]} * 1000 + 10#${BASH_REMATCH[2]} / 1000000))
  fi
}

# _gh_read_ms_left <deadline>: the whole milliseconds left to <deadline> (whole epoch seconds),
# never rounded up, off the clock rounded up; fails, printing nothing, where less than one is left.
_gh_read_ms_left() {
  local now left
  [[ ${1:-} =~ ^[0-9]+$ ]] || return 1
  now=$(gh_read_now_ms --up) || return 1
  left=$((10#$1 * 1000 - now))
  [ "$left" -ge 1 ] || return 1
  echo "$left"
}

# gh_read_left <deadline>: the header's.
gh_read_left() {
  local left
  left=$(_gh_read_ms_left "${1:-}") || return 1
  gh_read_secs "$left"
}

# gh_read_secs <ms>: the header's.
gh_read_secs() { printf '%d.%03d\n' "$(($1 / 1000))" "$(($1 % 1000))"; }

_gh_read_stat_after_comm() {
  local line
  read -r line < "/proc/$1/stat"
  echo "${line##*) }"
}

# gh_read_utc <epoch>: the header's.
gh_read_utc() { date -u -d "@$1" +%Y-%m-%dT%H:%M:%SZ; }
