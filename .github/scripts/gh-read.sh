#!/usr/bin/env bash
# The two ways the scripts beside this file, and the workflow steps that source it, make a GitHub
# call with the run's token, or a git read of a remote: gh_wait_reset, which every call goes
# through, and gh_read, a retry ladder over it for the calls a single refusal must decide nothing
# for, and for every git network read (`git fetch`, `git clone`, `git ls-remote`) of CI.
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
# the helper cannot wait for the rate limit or the retry hits it again. Its own lines go to
# stderr. It copies stdout only after a successful run.
#
# --stderr <file> writes the stderr of the run it ended on to <file> instead of stderr, for a
# caller that reads gh's words (a 404 told apart from a refusal); an earlier run's stderr, and
# every line of the helper's own, still reach stderr, where the job log holds them.
#
# Two options are gh_read's own: --bound <seconds> runs the command under `timeout`, which kills it
# GH_READ_KILL_GRACE seconds after its signal, the first run for <seconds> and the run after a
# rate-limit wait for what is left of them (a command that is a file on PATH; a shell function runs
# unbounded), and --verdict <file> writes into <file>, after a failure that is not the helper's own
# 75, what gh_read's ladder decides on: `<class> <kind>` (_gh_read_verdict).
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
# of it; a redirect gh follows puts the next request's log after the redirect's body, likewise.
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
# down is the step's. The earlier of the two limits set is the deadline. With neither set, with
# no Runner.Worker among the parents (a container job, whose steps run in another process
# namespace, or a run outside Actions), the helper has no deadline and does not wait.
#
# gh_read <command>...: runs the command through gh_wait_reset, and runs it again after a failure
# a retry can change. It prints the stdout of the attempt that succeeded and nothing else; every
# attempt's stderr goes to the caller's stderr, where the job log holds it. What follows a failed
# attempt is decided by the command's class and by what that attempt was answered.
#
# The class, a read or a write, is told from the words of the command that runs (gh_read_class).
# A gh the command runs by name, through any bash -c or timeout, is classed by the helper's own
# gh (_gh_read_gh_class), which writes the class into the answer. `gh api` with --method (-X)
# other than GET, or with -f, -F, --field, --raw-field or --input and no --method GET, on a route
# other than graphql, is a write; `gh api graphql` is a write when its query (-f query=…, or the
# query of its --input file) starts with `mutation`, and a read otherwise, a query it cannot read
# (on stdin, say) included; another gh command is a read when it views, lists, checks, diffs,
# downloads, watches, gets or clones (`gh run list`, `gh pr view`, `gh auth status`, `gh search`),
# and a write when it does anything else (creates, edits, deletes, closes, merges, comments,
# uploads, dispatches, cancels). A git command, which runs no gh, is classed by its own words
# after `timeout …` and git's global options (-C <dir>, -c <name>=<value>, --<option>[=<value>]):
# push is a write, and ls-remote, fetch and clone are reads. Any other command is a read.
#
# The answer of a failed attempt (_gh_read_verdict): a `gh api` without --paginate gives its
# status in the answer the helper reads, as above. A paginated `gh api` and every other gh
# command give it in gh's stderr, which is gh's text and not the server's, in one of two shapes:
# a last `(HTTP <code>)` line, or gh's HTTP error, `HTTP <code>: <message> (<url>)` (or `HTTP
# <code> (<url>)` for an answer with no message: go-gh's pkg/api/errors.go), at the start of a
# line, as `gh run list` prints a workflow it does not find
# (testdata/gh-read/gh-run-list-404.stderr, with its command in that directory's README.md), or
# after the command's own words and `: `, as `gh run list` prints a refusal of its runs route
# once the workflow lookup has succeeded (`failed to get runs: HTTP 403: Forbidden (…)`, which gh
# 2.98.0 printed against gh-read-stand-in.py for a 401, a 403 and a 404 of that route alike;
# pkg/cmd/run/list/list.go wraps the error so). A git command gives it in git's stderr
# (gh_read_git_answer). An attempt that a timeout ended (124 or 137), or that got no HTTP answer
# (a connection refused, reset or dropped, a host that does not resolve), met a fault of the
# network.
#   * A 4xx that is no rate limit (429 and the rate-limit 403 are gh_wait_reset's), or git's
#     words for one, is permanent: no further request, and gh_read returns 1. So is GraphQL's 200
#     whose errors name a type a retry cannot change (_gh_read_graphql_kind): a query of a
#     repository, an issue or a user that does not exist, or that the token may not read.
#   * A rate limit takes gh_wait_reset's path whole: its wait, and 75 at once where a deadline is
#     known. With no limit set (JOB_TIMEOUT_MINUTES and STEP_TIMEOUT_MINUTES unset, or no
#     Runner.Worker to measure from), or for a 429 gh_wait_reset could not read as one, the
#     command makes three attempts in all, GH_RETRY_SECONDS (10 by default) and then twice as many
#     seconds apart, as the ladder made them before the wait existed: one may land after a short
#     reset.
#   * A write that met a 5xx, a 408, a timeout or a dropped connection keeps those three attempts,
#     10 and 20 s apart: a write GitHub received can land twice.
#   * A read that met one, or failed any other way that names no 4xx (a 2xx gh refused, a
#     command that printed no status), is made again with growing waits, GH_READ_WAITS (5, 10, 20
#     and 40 s, then 40 s again), until GH_READ_WINDOW (120 s) have passed since its first attempt.
#     The window counts each wait as its ladder seconds and each attempt's time by the clock, so a
#     5xx that never ends makes 6 attempts (the next would start past 120 s) whatever `sleep` a
#     harness puts in its place, and an outage of 60 s is outlasted by the fifth, at 75 s.
# GH_RETRY_SECONDS scales the waits the ladder sleeps and never their count: each is slept as its
# seconds × GH_RETRY_SECONDS / 10, so the default 10 sleeps them whole, 1 a tenth of each and 0
# none; the tests set 0 or 1.
# A read's attempt runs under `timeout` to GH_READ_BOUND seconds, so a connection that stalls once
# is cut while the window still has room for the next attempt. A write's attempt has no such
# bound: a write a timeout cuts may have landed all the same, and the ladder makes it again. The
# class the bound follows is the one the ladder decided on the last attempt's answer, and before
# the first attempt the one the command's words give (gh_read_class), so a gh write that runs only
# inside a wrapper (bash -c) takes a read's bound on its first attempt.
# Under a known deadline (_gh_read_deadline's, less GH_WAIT_MARGIN) the ladder starts no wait that
# would end past it and no attempt after it, and no attempt, a write's included, runs past the
# seconds left: `timeout` cuts it there, so a stalled connection is cut and the step fails by the
# helper's own return within its limit, not at it. A call whose deadline has passed before its
# first attempt is still made, once: an `if: always()` step runs after its job's limit has cut the
# job, and ci-ok-report.sh's must post there all the same. gh_read names the limit and makes that
# one attempt under `timeout` to GH_WAIT_MARGIN seconds (to its bound, where fewer), and none after
# it, for a read or a write, whatever it was answered.
# Under a deadline with seconds left, a read's first attempt on GH_READ_BOUND runs to no more than
# half of them once the ladder's first wait (as GH_RETRY_SECONDS sleeps it) and `timeout`'s
# GH_READ_KILL_GRACE are set aside: an attempt cut at the seconds left leaves no second attempt, as
# in a one-minute step, whose 30 s are fewer than GH_READ_BOUND, and a stall cut at that half leaves
# a second attempt about as long. Where the seconds left hold no two attempts of a second each
# beside that wait and grace, the first attempt runs to the seconds left, as every later attempt
# does. A caller's --bound, measured for its read, and a write's attempt are not halved.
# Two options, before the command, size one call's ladder: `gh_read --window <seconds>` starts no
# new attempt past that many seconds, for a step whose limit leaves no room for the whole window
# (a whole number from 30 to GH_READ_WINDOW, in place of GH_READ_WINDOW), and `gh_read --bound
# <seconds>` runs each attempt, a write's too, under `timeout` to that many seconds in place of
# GH_READ_BOUND, for a call whose attempt needs more time or less, or to the seconds the deadline
# leaves where they are fewer. registry_read passes both on. A value of either that is no whole
# number in its range makes no request: gh_read names it and returns 1.
# `.github/scripts/step_limits_bounds.py#registry_reads` sizes a step from the windows its reads name.
#
# A `git clone` goes through it as one command that empties its target first (`gh_read bash -c
# 'rm -rf -- "$1" && git clone … "$1"' _ <dir>`), so an attempt a timeout cut leaves nothing the
# next one trips on.
#
# It returns 0 for the attempt that succeeded, 75 when gh_wait_reset failed by name on the attempt
# it stopped at (past a limit, another attempt within seconds cannot find a limit that lifts
# later), and 1 when the ladder ended otherwise, which is the caller's to answer: a refused jobs
# list leaves ci-ok-report.sh with no result to name for the jobs that have not ended, a refused
# post leaves no ci-ok at all, and a refused PATCH leaves a stale ci-ok on the head. Its callers:
#   reads: the jobs list and the queue branch's tip of ci-ok-report.sh; the `git ls-remote` ref
#     reads and the run's creation read of ci-ok-hold.sh; the check-run list of
#     ci-ok-reconcile.sh; the check-run and annotation reads of runner-shutdown.sh; the jobs read
#     of dispatch-browser-run-reads.sh, which bounds each attempt with `timeout 30`; the run lists,
#     the `git ls-remote` ref reads and the compare reads of cancel-started-act.sh; the pull
#     request and run reads of large-pr-lanes.sh; the label query (`gh api graphql --input`), the
#     `git fetch` and the `git ls-remote` that priority-conflicts.sh makes; the base branch's clone and
#     its tag and pull request reads of check-pr-text.sh; the tag and branch fetches of
#     release-push.sh and its `git-fetch` command, which release-envoy-listener.yaml's "Determine
#     latest" runs; fetch-depth-if-shallow.sh's fetch; fetch-main-history.sh's fetch, which the
#     history steps of ci-job-dispatch-two-builds.yaml and dispatch-browser.yaml's multiprocess job
#     run; and the history fetches of the workflow steps that stamp the contract order
#     (ci-job-daemon-go.yaml, worker-image.yaml) and of lint's shell-file list step (its base);
#   writes: the check-run post of post-check-run.sh, each PATCH of ci-ok-reconcile.sh, and the
#     label post and delete of large-pr-lanes.sh.
#
# registry_read [--after-write] <command>...: gh_read for a container-registry read (crane, docker
# buildx imagetools inspect): the same read ladder, bound and deadline, with gh_read_registry_answer
# reading the failed command's stderr. A registry can answer `manifest unknown` or `not found`
# for a manifest its own write acknowledged a moment before (skopeo does, as
# .github/ci-notes/release-envoy-listener.md#why-the-image-is-pushed-by-a-job-of-its-own-and-only-on-main
# says), so a read that follows a write of the same step names --after-write, and reads again on
# those answers within the window; a name the registry does not know, a denial, an unauthorized
# answer (each by its code or by that code's default message, as gh_read_registry_answer lists
# them) and a digest that does not match still stop it at once. A read before any write reads
# manifest unknown and not found as permanent too. Its callers:
# browser-image.yaml's decide step and its record step (after its `crane tag`, --after-write),
# mirror-ci-images.sh's crane config and digest reads (the digest read after its `crane copy`,
# --after-write), and release-push.sh's registry-read command (release-envoy-listener.yaml's
# Determine latest, and release.yaml's worker_image_release tag step after its
# `imagetools create`, --after-write).
# GitHub refuses a call now and then (a 502), and ci-ok, the check main's ruleset requires, is
# posted from what one call answered.

# Seconds the deadline must leave after the reset: the repeated call and what the step does after
# it run in that time. A gh call takes about a second and a paginated read a few.
GH_WAIT_MARGIN=30
# gh_read's waits between the attempts of a read that met a fault of the network, in the ladder's
# own seconds, the last one again after them, until GH_READ_WINDOW seconds have passed since the
# read's first attempt.
GH_READ_WAITS=(5 10 20 40)
GH_READ_WINDOW=120
# The seconds `timeout` gives each attempt of a read that names no --bound: 1.5 times the longest
# attempt measured of such a read, 21.81 s at the most, rounded up to 5 s; a caller whose read takes
# longer names its own (.github/ci-notes/step-limits.md#the-attempt-bound-of-each-read). A stall
# cut at this bound leaves GH_READ_WINDOW room for the attempts after it; under a deadline too near
# for two such attempts beside the first wait and the kill grace, the first runs to half of what
# those leave instead (gh_read's header).
GH_READ_BOUND=35
# The seconds `timeout` waits after it signals an attempt at its bound before it kills it: an
# attempt that does not end on the signal runs that much past its bound.
GH_READ_KILL_GRACE=5
# This file's absolute path, for the gh the helper puts first on PATH, which sources it: a caller
# may change directory after sourcing it by a relative path.
_GH_READ_SOURCE=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/$(basename "${BASH_SOURCE[0]}")

# Every status is taken with `|| status=$?` and every test sits in an `if`, so a caller under
# `set -e` (and inherit_errexit) reaches the decision below rather than leaving at the first
# refused run.
gh_wait_reset() {
  local into='' verdict='' bound='' dir status=0 kind reset=0 seconds until wake now pause limit deadline why failure=''
  local bound_end='' left
  local -a first again
  while [ "$#" -ge 2 ]; do
    case $1 in
      --stderr) into=$2 ;;
      --verdict) verdict=$2 ;;
      --bound) bound=$2 ;;
      *) break ;;
    esac
    shift 2
  done
  dir=$(mktemp -d) || return 1
  _gh_read_shim "$dir"
  first=("$@")
  if [ -n "$bound" ] && [ "$(type -t "$1")" = file ]; then
    first=(timeout -k "$GH_READ_KILL_GRACE" "$bound" "$@")
    bound_end=$(($(date +%s) + bound))
  fi
  _gh_read_run "$dir" "${first[@]}" || status=$?
  kind=$(_gh_read_refusal "$status" "$dir")
  if [ -n "$kind" ]; then
    case $kind in
      budget)
        if ! reset=$(_gh_read_reset 2> "$dir/probe"); then
          failure="GitHub refused this call for its API rate limit, and its rate_limit route did not say when the budget resets ($(head -n 1 "$dir/probe"))"
          reset=0
        fi
        ;;
      budget\ *) reset=${kind#budget } kind=budget ;;
      secondary\ *) seconds=${kind#secondary } kind=secondary ;;
    esac
    # Read after the rate_limit read, which can take its whole 30 s bound: a clock from before it
    # would sleep that long past the reset, into the margin the deadline check left.
    now=$(date +%s)
    wake=$now
    if [ "$kind" = budget ] && [ "$reset" -gt 0 ]; then
      wake=$((reset + 1 > now ? reset + 1 : now))
      until="the API budget is spent until $(_gh_read_utc "$reset")"
    elif [ "$kind" = secondary ]; then
      # A second past it, as for a reset: `now` is whole seconds, up to one behind the clock, so
      # now + seconds can fall up to a second short of the wait GitHub asked for.
      wake=$((now + seconds + 1))
      until="GitHub's secondary rate limit asks this call to wait $seconds s (its retry-after), until $(_gh_read_utc "$wake")"
    fi
    if [ -z "$failure" ] && [ "$wake" -gt "$now" ]; then
      if ! limit=$(_gh_read_deadline); then
        failure="$until, and $limit, so this step does not wait for it; re-run the job after that time"
      else
        deadline=${limit%% *} why=${limit#* }
        if [ $((wake + GH_WAIT_MARGIN)) -gt "$deadline" ]; then
          failure="$until, past this $why's limit at $(_gh_read_utc "$deadline"); re-run the job after that time"
        fi
      fi
    fi
    if [ -z "$failure" ]; then
      # The refused run's words stay in the log; the run below is the one the caller gets.
      cat "$dir/err" >&2
      now=$(date +%s)
      pause=$((wake > now ? wake - now : 0))
      if [ "$pause" -gt 0 ]; then
        echo "::warning::$until; waiting $pause s for it, within this $why's limit at $(_gh_read_utc "$deadline"), then calling once more" >&2
        sleep "$pause"
      fi
      status=0
      # The bound's end, not its length again: the wait spent part of what the deadline left.
      again=("$@")
      if [ -n "$bound_end" ]; then
        left=$((bound_end - $(date +%s)))
        again=(timeout -k "$GH_READ_KILL_GRACE" "$((left > 0 ? left : 1))" "$@")
      fi
      _gh_read_run "$dir" "${again[@]}" || status=$?
      if [ -n "$(_gh_read_refusal "$status" "$dir")" ]; then
        if [ "$kind" = budget ] && [ "$reset" -gt 0 ]; then
          failure="the API budget is still spent after the wait for its reset at $(_gh_read_utc "$reset"); re-run the job once GitHub's rate_limit route shows it back"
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
    status=75
  elif [ "$status" -eq 0 ]; then
    # A caller that checks the status in a condition disables errexit here.
    cat "$dir/out" || {
      status=$?
      printf 'gh-read.sh: could not read the saved output of %s (exit %s)\n' "${1##*/}" "$status" >&2
    }
  elif [ ! -s "$dir/err" ]; then
    printf 'gh-read.sh: %s exited %s without writing to stderr. Its stdout is not passed on.\n' "${1##*/}" "$status" >&2
  fi
  if [ -n "$verdict" ] && [ "$status" -ne 0 ] && [ "$status" -ne 75 ]; then
    _gh_read_verdict "$status" "$dir" "$@" > "$verdict"
  fi
  rm -rf "$dir"
  return "$status"
}

gh_read() {
  local attempt=0 status=0 output verdict class kind limit deadline='' left most spare wait reads=0
  local scale started credit=0 before window=$GH_READ_WINDOW own_bound='' late=''
  local -a bound
  while [ "$#" -ge 2 ]; do
    case $1 in
      --window) window=$2 ;;
      --bound) own_bound=$2 ;;
      *) break ;;
    esac
    shift 2
  done
  if ! [[ $window =~ ^[1-9][0-9]*$ ]] || [ "$window" -lt 30 ] || [ "$window" -gt "$GH_READ_WINDOW" ]; then
    echo "::error::gh-read.sh: gh_read --window '$window': the window a read may start a new attempt in is a whole number of seconds from 30 to $GH_READ_WINDOW, so no request was made" >&2
    return 1
  fi
  if [ -n "$own_bound" ] && ! [[ $own_bound =~ ^[1-9][0-9]*$ ]]; then
    echo "::error::gh-read.sh: gh_read --bound '$own_bound': the bound of one attempt is a whole number of seconds above 0, so no request was made" >&2
    return 1
  fi
  scale=${GH_RETRY_SECONDS:-10}
  [[ $scale =~ ^[0-9]+$ ]] || scale=10
  verdict=$(mktemp) || return 1
  if limit=$(_gh_read_deadline); then
    deadline=$((${limit%% *} - GH_WAIT_MARGIN))
  fi
  class=$(gh_read_class "$@")
  started=$(_gh_read_micros)
  while :; do
    attempt=$((attempt + 1))
    bound=()
    if [ -n "$own_bound" ]; then
      bound=(--bound "$own_bound")
    elif [ "$class" = read ]; then
      bound=(--bound "$GH_READ_BOUND")
    fi
    if [ -n "$deadline" ]; then
      left=$((deadline - $(date +%s)))
      if [ "$left" -gt 0 ]; then
        most=$left
        # A first attempt on GH_READ_BOUND cut at the seconds left would leave no second attempt
        # (the header says why): it runs to half of what the first wait and the kill grace leave,
        # where that holds two attempts of a second each.
        if [ "$attempt" -eq 1 ] && [ -z "$own_bound" ] && [ "$class" = read ]; then
          spare=$((left - $(_gh_read_pause_seconds "${GH_READ_WAITS[0]}" "$scale") - GH_READ_KILL_GRACE))
          [ "$spare" -lt 2 ] || most=$((spare / 2))
        fi
        [ "${#bound[@]}" -gt 0 ] && [ "${bound[1]}" -lt "$most" ] || bound=(--bound "$most")
      elif [ "$attempt" -gt 1 ]; then
        break
      else
        # The margin is spent before the first attempt, as in an `if: always()` step after its
        # job's limit: the call is made once all the same, under the margin's seconds at most.
        late=1
        [ "${#bound[@]}" -gt 0 ] && [ "${bound[1]}" -lt "$GH_WAIT_MARGIN" ] || bound=(--bound "$GH_WAIT_MARGIN")
        echo "::warning::gh-read.sh: this ${limit#* }'s limit, at $(_gh_read_utc "${limit%% *}"), leaves less than the $GH_WAIT_MARGIN s a read keeps before it, so the call is made once, under a bound of ${bound[1]} s, and not again" >&2
      fi
    fi
    : > "$verdict"
    status=0
    output=$(gh_wait_reset --verdict "$verdict" "${bound[@]}" "$@") || status=$?
    if [ "$status" -eq 0 ]; then
      rm -f "$verdict"
      printf '%s' "$output"
      return 0
    fi
    # The one attempt a spent margin allows ends the call with its status.
    [ -z "$late" ] || break
    # Past a limit, later attempts within seconds meet the same refusal; with no limit set, the
    # ladder's later attempts are the only retry there is, and one may land after a short reset.
    if [ "$status" -eq 75 ]; then
      [ -z "$deadline" ] || break
      kind='rate'
    elif ! read -r class kind < "$verdict"; then
      class='read' kind='network'
    fi
    [ "$kind" != permanent ] || break
    if [ "$kind" = rate ] || [ "$class" = write ]; then
      wait=$((attempt * 10))
      [ "$attempt" -lt 3 ] || break
    else
      wait=${GH_READ_WAITS[reads]:-${GH_READ_WAITS[-1]}}
      reads=$((reads + 1))
      if [ $(($(_gh_read_micros) - started + credit + wait * 1000000)) -ge $((window * 1000000)) ]; then
        break
      fi
    fi
    if [ -n "$deadline" ] && [ $(($(date +%s) + $(_gh_read_pause_seconds "$wait" "$scale"))) -ge "$deadline" ]; then
      break
    fi
    # The wait counts as its ladder seconds, whatever its sleep took.
    before=$(_gh_read_micros)
    _gh_read_pause $((wait * scale))
    credit=$((credit + wait * 1000000 - ($(_gh_read_micros) - before)))
  done
  rm -f "$verdict"
  [ "$status" -ne 75 ] || return 75
  return 1
}
# registry_read [--after-write] [--bound <seconds>] [--window <seconds>] <command>...: gh_read for a
# container-registry read (crane, docker buildx imagetools inspect), on the read ladder and deadline
# with gh_read_registry_answer, which reads `manifest unknown` and `not found` as a fault of the
# network after --after-write (the header says why). --bound and --window go to gh_read as they are.
registry_read() {
  local _GH_READ_REGISTRY=read
  local -a own=()
  while [ "$#" -gt 0 ]; do
    case $1 in
      --after-write)
        _GH_READ_REGISTRY=written
        shift
        ;;
      --bound | --window)
        [ "$#" -ge 2 ] || break
        own+=("$1" "$2")
        shift 2
        ;;
      *) break ;;
    esac
  done
  gh_read ${own[@]+"${own[@]}"} "$@"
}

# gh_read_class <command>...: `read` or `write`, the class gh_read's ladder gives the command, from
# its words alone (gh_read's header): through `timeout …`, a gh command's class, a git command's,
# and `read` for any other command, whose gh, if it runs one by name, the helper's own gh classes
# when it runs.
gh_read_class() {
  _gh_read_named_class "$@" || echo read
}

# gh_read_git_answer <stderr file>: `permanent` or `network`, what a failed git command's stderr
# says of its remote's answer. `The requested URL returned error: <code>` is that code, permanent
# for a 4xx but a 408 or a 429; `remote: Repository not found.` and `fatal: repository '…' not
# found` are a 404, `fatal: '…' does not appear to be a git repository` a 404 of the remote,
# `couldn't find remote ref` a 404 of the ref, `fatal: Remote branch <b> not found in upstream
# <remote>` one of the branch a `git clone --branch` asks for, and `upload-pack: not our ref` one
# of a commit asked for by its id; `Authentication failed for` is a 401, and so is `could not
# read Username for`, which git prints when a 401 meets no credential it may offer (a job's token
# in an extraheader, no terminal to ask). Any other failure, `Could not resolve host`, `Empty
# reply from server`, a reset or a timeout's silence, is a fault of the network.
gh_read_git_answer() {
  local code
  code=$(sed -n 's/.*The requested URL returned error: \([0-9][0-9][0-9]\).*/\1/p' "$1" 2> /dev/null | tail -n 1)
  if [ -n "$code" ]; then
    if [ "$(_gh_read_code_kind "$code")" = permanent ]; then echo permanent; else echo network; fi
  elif grep -q -E -e "^remote: Repository not found\.|^fatal: repository '.*' not found$|^fatal: '.*' does not appear to be a git repository$|couldn't find remote ref |^fatal: Remote branch .* not found in upstream |upload-pack: not our ref |Authentication failed for |could not read (Username|Password) for " -- "$1" 2> /dev/null; then
    echo permanent
  else
    echo network
  fi
}
# gh_read_registry_answer <stderr file> [read|written]: `permanent` or `network`, what a failed
# registry read's stderr (crane, docker buildx imagetools inspect, skopeo) says of the registry's
# answer. Name or blob unknown, denied, unauthorized, a 400/401/403 status, or a digest that does
# not match (captured from real tools in testdata/setup-fetch/) are permanent. So are the default
# messages of NAME_UNKNOWN, UNAUTHORIZED and DENIED, which skopeo 1.13.3 prints alone, with no
# code, where the registry's message is that default (containers/image v5.26.2's
# registryHTTPResponseToError writes such an answer as its message alone):
# `repository name not known to registry`, `authentication required` and
# `requested access to the resource is denied` (testdata/setup-fetch/written-skopeo-*.stderr).
# A 5xx, a 408, a 429, a connection reset, an EOF or a timeout is a fault of the network. Manifest
# unknown, not found and a 404 status are permanent for a read (`read`, the default) and a fault of
# the network for a read after this run's own write (`written`, registry_read's --after-write).
# buildx prints `<reference>: not found` for a login the registry refused as well
# (testdata/setup-fetch/buildx-badlogin.stderr), so after a write that refusal is read again until
# the window ends.
gh_read_registry_answer() {
  local -a permanent=(
    -e 'NAME_UNKNOWN|BLOB_UNKNOWN|name unknown|blob unknown|: denied("|$)|DENIED:|unauthorized'
    -e 'repository name not known to registry|authentication required|requested access to the resource is denied'
    -e 'invalid status code from registry 40[013]|unexpected status (code |from [A-Z]+ request to .*: )40[013]\b'
    -e 'does not match requested digest|verification failed for digest'
  )
  if [ "${2:-read}" != written ]; then
    permanent+=(-e 'MANIFEST_UNKNOWN|manifest unknown|: not found("|$)'
      -e 'invalid status code from registry 404|unexpected status (code |from [A-Z]+ request to .*: )404\b')
  fi
  if grep -q -i -E "${permanent[@]}" -- "$1" 2> /dev/null; then
    echo permanent
  else
    echo network
  fi
}

# _gh_read_verdict <status> <dir> <command>...: `<class> <kind>` of a failed run, for gh_read's
# ladder. The class is the command's own words' (_gh_read_named_class), else the class the
# helper's gh wrote into the answer for the last gh the command ran by name, else `read`. The
# kind: `network` for a run a timeout ended (124, or 137 for its KILL); else, for a registry read
# (registry_read, which sets _GH_READ_REGISTRY to `read` or `written`), what its stderr says
# (gh_read_registry_answer); else, for GraphQL's 200, the types its errors name
# (_gh_read_graphql_kind); else, from the status the answer holds, or gh's stderr where the
# answer was unread (_gh_read_stderr_code), that status's kind (_gh_read_code_kind); else, where
# no gh status was printed, what git's stderr says (gh_read_git_answer), which reads any other
# failure as a fault of the network.
_gh_read_verdict() {
  local status=$1 dir=$2 class code
  shift 2
  if ! class=$(_gh_read_named_class "$@"); then
    class=$(sed -n 1p "$dir/answer")
    [ -n "$class" ] || class='read'
  fi
  if [ "$status" -eq 124 ] || [ "$status" -eq 137 ]; then
    echo "$class network"
    return
  fi
  if [ -n "${_GH_READ_REGISTRY:-}" ]; then
    echo "$class $(gh_read_registry_answer "$dir/err" "$_GH_READ_REGISTRY")"
    return
  fi
  code=$(sed -n 2p "$dir/answer")
  if [ "$code" = 200 ] && [ -f "$dir/answer.graphql" ]; then
    echo "$class $(_gh_read_graphql_kind "$dir/answer.graphql")"
    return
  fi
  [[ $code =~ ^[0-9][0-9][0-9]$ ]] || code=$(_gh_read_stderr_code "$dir/err")
  if [ -n "$code" ]; then
    echo "$class $(_gh_read_code_kind "$code")"
  else
    echo "$class $(gh_read_git_answer "$dir/err")"
  fi
}

# _gh_read_graphql_kind <body file>: what GraphQL's 200 answer says by the `type` of its errors,
# as gh 2.98.0's own source reads each: `permanent` where one is a type a retry cannot change,
# `rate` for RATE_LIMITED, and `network` for any other answer. The permanent types:
#   NOT_FOUND            the type GitHub gives a node that does not resolve: gh gives it to a
#                        repository it cannot resolve and passes over it for one it may skip
#                        (api/queries_repo.go), and reads it as an issue that does not exist
#                        (pkg/cmd/issue/shared/lookup.go);
#   FORBIDDEN            a node the token may not read: gh reads it as an authorization error
#                        (pkg/cmd/status/status.go) and drops the nodes it names
#                        (pkg/cmd/issue/shared/lookup.go);
#   INSUFFICIENT_SCOPES  a field the token's scopes do not reach: gh reads the scopes it lacks
#                        off its message (pkg/cmd/project/shared/queries/queries.go).
# Source links for each type are in testdata/gh-read/README.md. RATE_LIMITED takes gh_wait_reset's
# path when its headers give a wait, else the rate ladder; any unknown type or a body that does
# not parse (one gh's log cut, or no jq) stays on the network ladder.
_gh_read_graphql_kind() {
  local types
  types=$(jq -r '.errors[]? | objects | .type // empty' "$1" 2> /dev/null) || types=''
  if grep -q -x 'RATE_LIMITED' <<< "$types"; then
    echo rate
  elif grep -q -x -E 'NOT_FOUND|FORBIDDEN|INSUFFICIENT_SCOPES' <<< "$types"; then
    echo permanent
  else
    echo network
  fi
}

# _gh_read_code_kind <HTTP status>: `permanent` for a 4xx but a 408 (a request timeout) or a 429
# (`rate`: a rate limit gh_wait_reset could not read as one), `network` for any other.
_gh_read_code_kind() {
  case $1 in
    408) echo network ;;
    429) echo rate ;;
    4??) echo permanent ;;
    *) echo network ;;
  esac
}

# _gh_read_stderr_code <stderr file>: the HTTP status gh printed last on that stderr, in either of
# its shapes (gh_read's header): a last `(HTTP <code>)`, or gh's HTTP error at the start of a line
# or after the command's own words and `: `; or nothing.
_gh_read_stderr_code() {
  awk 'match($0, /\(HTTP [0-9][0-9][0-9]\)$/) { code = substr($0, RSTART + 6, 3) }
    /^HTTP [0-9][0-9][0-9](: | \()/ { code = substr($0, 6, 3) }
    match($0, /: HTTP [0-9][0-9][0-9](: | \()/) { code = substr($0, RSTART + 7, 3) }
    END { print code }' "$1" 2> /dev/null
}

# _gh_read_named_class <command>...: the class of a command whose words name gh or git, after
# `timeout` and its options and duration; fails for any other command.
_gh_read_named_class() {
  local -a words=("$@")
  local i=0
  if [ "${words[0]:-}" = timeout ]; then
    i=1
    while [ "$i" -lt "${#words[@]}" ]; do
      case ${words[i]} in
        -k | -s | --kill-after | --signal) i=$((i + 2)) ;;
        -*) i=$((i + 1)) ;;
        *)
          i=$((i + 1))
          break
          ;;
      esac
    done
  fi
  case ${words[i]:-} in
    gh) _gh_read_gh_class "${words[@]:i+1}" ;;
    git)
      i=$((i + 1))
      while [ "$i" -lt "${#words[@]}" ]; do
        case ${words[i]} in
          -C | -c | --git-dir | --work-tree | --namespace | --config-env | --attr-source | --shallow-file) i=$((i + 2)) ;;
          -*) i=$((i + 1)) ;;
          *) break ;;
        esac
      done
      if [ "${words[i]:-}" = push ]; then echo write; else echo read; fi
      ;;
    *) return 1 ;;
  esac
}

# _gh_read_gh_class <gh argument>...: `read` or `write` for a gh command (gh_read's header).
_gh_read_gh_class() {
  local arg value next='' method='' fields='' route='' query='' input=''
  case ${1:-} in
    api) shift ;;
    auth | search | status | version | --version)
      echo read
      return
      ;;
    *)
      case ${2:-} in
        view | list | ls | status | diff | checks | download | watch | get | verify | clone) echo read ;;
        *) echo write ;;
      esac
      return
      ;;
  esac
  for arg in "$@"; do
    if [ -n "$next" ]; then
      case $next in
        method) method=$arg ;;
        field) value=$arg ;;
        input) input=$arg ;;
      esac
      if [ "$next" = field ] && [[ $value == query=* ]]; then query=${value#query=}; fi
      next=''
      continue
    fi
    value=''
    case $arg in
      -X | --method) next=method ;;
      -X?*) method=${arg#-X} ;;
      --method=*) method=${arg#--method=} ;;
      -f | -F | --field | --raw-field) next=field fields=yes ;;
      -f?* | -F?*) value=${arg#-?} fields=yes ;;
      --field=* | --raw-field=*) value=${arg#*=} fields=yes ;;
      --input) next=input fields=yes ;;
      --input=*) input=${arg#--input=} fields=yes ;;
      -H | --header | -q | --jq | -t | --template | -p | --preview | --hostname | --cache) next=skip ;;
      -*) ;;
      *) [ -n "$route" ] || route=$arg ;;
    esac
    if [[ $value == query=* ]]; then query=${value#query=}; fi
  done
  if [ "$route" = graphql ]; then
    if [[ $query == @?* ]] && [ "$query" != @- ] && [ -r "${query#@}" ]; then
      query=$(< "${query#@}")
    elif [ -z "$query" ] && [ -n "$input" ] && [ "$input" != - ] && [ -r "$input" ]; then
      query=$(jq -r '.query // empty' "$input" 2> /dev/null) || query=''
    fi
    query=${query#"${query%%[![:space:]]*}"}
    if [[ $query == mutation* ]]; then echo write; else echo read; fi
  elif [ -n "$method" ]; then
    if [ "${method^^}" = GET ]; then echo read; else echo write; fi
  elif [ -n "$fields" ]; then
    echo write
  else
    echo read
  fi
}

# _gh_read_micros: the clock in microseconds, for the ladder's window, read with `date +%s%N`: the
# form no other line of this file reads, so a harness that puts a `date` first on PATH can give
# the window a clock of its own (one that does not move while an attempt runs, so the count of
# attempts does not hang on how fast a loaded machine runs them) and leave every other form real.
_gh_read_micros() {
  local now
  now=$(date +%s%N)
  echo $((now / 1000))
}

# _gh_read_pause <tenths of a second>: sleeps that long, or not at all for 0.
_gh_read_pause() {
  [ "$1" -gt 0 ] || return 0
  if [ $(($1 % 10)) -eq 0 ]; then
    sleep "$(($1 / 10))"
  else
    sleep "$(($1 / 10)).$(($1 % 10))"
  fi
}

# _gh_read_pause_seconds <ladder seconds> <GH_RETRY_SECONDS>: the whole seconds, rounded up, that
# gh_read's pause for that wait sleeps, which the deadline must leave for it.
_gh_read_pause_seconds() {
  echo $((($1 * $2 + 9) / 10))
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

_gh_read_run() {
  local dir=$1 status=0
  shift
  : > "$dir/answer"
  if [ -x "$dir/bin/gh" ]; then
    GH_READ_GH=$(<"$dir/gh") PATH="$dir/bin:$PATH" "$@" > "$dir/out" 2> "$dir/err" || status=$?
  else
    "$@" > "$dir/out" 2> "$dir/err" || status=$?
  fi
  return "$status"
}

# _gh_read_gh <answer file> <gh argument>...: the real gh ($GH_READ_GH) with those arguments, as
# the gh <dir>/bin/gh runs, with <dir>/bin taken off the front of PATH (the header says why). The
# answer file gets the command's class (_gh_read_gh_class) on its first line, then an answer
# (_gh_read_answer), or `unread <budget>...`, the budgets the command can spend
# (_gh_read_budgets), where no answer can be read. `gh api` without --paginate, one request, runs
# under GH_DEBUG=api; every other gh command, a paginated `gh api` among them (several requests,
# each page's body inside the log), is unread and runs as it is, by exec.
#
# gh runs as a child here, so a TERM, INT or HUP sent to this process alone (`timeout
# --foreground`) is passed on to it, and the log, in the helper's work directory, is removed once
# gh ends. The traps are set before gh starts, and a signal that comes before its pid is known is
# passed on once it is. gh starts from a subshell in the background: a background simple command
# would start with INT and QUIT ignored and stdin at /dev/null, and gh keeps an ignored INT until
# it sets a handler, while a subshell's exec starts it with the signals this process started with
# (measured with bash 5.2.21; gh-read.test.sh holds it). The subshell hands gh this process's
# stdin (`gh api --input -` reads it), or none where the caller closed it.
_gh_read_gh() {
  local answer=$1 status=0 arg traced='' trace pid='' pending='' stdin='' budgets class
  shift
  PATH=${PATH#"${answer%/answer}/bin:"}
  rm -f "$answer.graphql"
  budgets=$(_gh_read_budgets "$@")
  class=$(_gh_read_gh_class "$@")
  if [ "${1:-}" = api ]; then
    traced=yes
    for arg in "$@"; do
      [ "$arg" != --paginate ] || traced=''
    done
  fi
  if [ -z "$traced" ] || ! trace=$(mktemp "$answer.trace.XXXXXX"); then
    printf '%s\nunread %s\n' "$class" "$budgets" > "$answer"
    exec "$GH_READ_GH" "$@"
  fi
  { exec {stdin}<&0; } 2> /dev/null || stdin=''
  trap 'if [ -n "$pid" ]; then kill -s TERM "$pid" 2> /dev/null; else pending=TERM; fi' TERM
  trap 'if [ -n "$pid" ]; then kill -s INT "$pid" 2> /dev/null; else pending=INT; fi' INT
  trap 'if [ -n "$pid" ]; then kill -s HUP "$pid" 2> /dev/null; else pending=HUP; fi' HUP
  (
    export GH_DEBUG=api
    if [ -n "$stdin" ]; then
      exec "$GH_READ_GH" "$@" <&"$stdin" {stdin}<&- 2> "$trace"
    fi
    exec "$GH_READ_GH" "$@" <&- 2> "$trace"
  ) &
  pid=$!
  [ -z "$pending" ] || kill -s "$pending" "$pid" 2> /dev/null
  [ -z "$stdin" ] || exec {stdin}<&-
  # A signal trapped above ends the wait with 128 + its number while gh still runs: wait again.
  while :; do
    status=0
    wait "$pid" || status=$?
    if [ "$status" -le 128 ] || ! kill -0 "$pid" 2> /dev/null; then
      break
    fi
  done
  trap - TERM INT HUP
  _gh_read_answer "$trace" "$answer" "$budgets" "$class" >&2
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

# _gh_read_answer <log> <answer file> <budgets> <class>: prints the lines of gh's own in a
# GH_DEBUG=api log and writes the class and the log's answer to the answer file. The log of one
# request runs from the first `* Request at` line to the last `* Request took` line, and is left
# out whole: the answer's body is printed inside it as it came, so a raw body's line can read like
# any of gh's own markers, and only the last `took` is surely gh's (the body precedes it). The
# answer file gets the class, then the status off the first `< HTTP/` line, the URL off the `*
# Request to` line before it, then the headers after the status, one `Name: value` a line, to the
# first line that is no header; the body comes after that line, so nothing in it is read as a
# header. A 3xx is a redirect gh follows, and the next request's log comes after the redirect's
# body, so no line of it is surely gh's; a log with no answer (a failed connection) has none to
# read: both write `unread <budgets>` after the class. Lines before the request and after its end
# are gh's own and are printed as they came (gh closes a request on a failed connection too, then
# prints its error), and a request gh never closed (gh killed mid-request) ends the log with
# nothing of gh's own after it. GraphQL's 200 (the path /graphql, or GitHub Enterprise Server's
# /api/graphql), known at its status line, also has its body, as the log holds it, written line by
# line to <answer file>.graphql, which _gh_read_verdict reads its errors' types from; it stays in
# the helper's work directory. No other answer's body is kept.
_gh_read_answer() {
  awk -v answer="$2" -v budgets="$3" -v class="$4" '
    NR == FNR {
      if (!first && /^\* Request at /) first = FNR
      if (/^\* Request took /) last = FNR
      next
    }
    !first || FNR < first || (last >= first && FNR > last) { print; next }
    !code && /^\* Request to / { url = $4; next }
    !code && /^< HTTP\// {
      code = $3
      path = url
      sub(/^[a-z]+:\/\/[^\/]*/, "", path)
      sub(/\?.*/, "", path)
      if (code == "200" && (path == "/graphql" || path == "/api/graphql")) graphql = answer ".graphql"
      next
    }
    code && !body && /^< / { headers = headers substr($0, 3) "\n"; next }
    code && FNR != last {
      body = 1
      if (graphql != "") print > graphql
    }
    END {
      if (code == "" || code ~ /^3/) printf "%s\nunread %s\n", class, budgets > answer
      else printf "%s\n%s\n%s\n%s", class, code, url, headers > answer
      if (graphql != "") printf "%s", "" > graphql
    }
  ' "$1" "$1"
}

# _gh_read_refusal <status> <dir>: what a failed run's answer (<dir>/answer, whose status is on the
# line after its class) says, by its status and headers alone (the header above): `secondary
# <seconds>` for a 403 or a 429, or a 200 from GraphQL (the path /graphql, or GitHub Enterprise
# Server's /api/graphql; a REST route such as repos/o/graphql only ends in it), with a
# retry-after; `budget` for one with x-ratelimit-remaining: 0; nothing for any other answer (a
# REST 200 that spent the last unit before gh failed on its own, say), or where no gh ran by name
# (an empty answer). An unread answer is decided by GitHub's rate_limit route: `budget <reset>`
# when it shows a budget the command spends at 0, nothing when it shows none or does not answer.
# It is asked only when the command exited 1, which is how gh exits on an answer it refuses: a
# command its caller's timeout ended (124) or a signal killed was answered nothing, and the read
# would add its 30 s bound to every such attempt of an outage that holds connections open.
_gh_read_refusal() {
  local code url path retry reset
  [ "$1" -ne 0 ] || return 0
  code=$(sed -n 2p "$2/answer")
  url=$(sed -n 3p "$2/answer")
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
  retry=$(_gh_read_header retry-after "$2/answer")
  if [[ $retry =~ ^[0-9]+$ ]]; then
    echo "secondary $retry"
  elif [ "$(_gh_read_header x-ratelimit-remaining "$2/answer")" = 0 ]; then
    echo budget
  fi
}

_gh_read_header() {
  local value
  value=$(awk -F': *' -v name="$1" 'NR > 3 && tolower($1) == name { value = $2 } END { print value }' "$2")
  echo "${value%$'\r'}"
}

# _gh_read_reset [<budget>...]: prints the latest reset (epoch seconds) of the named budgets (core
# and graphql when none is named) that GET /rate_limit reports at 0, or 0 when none is. Fails with
# gh's words on stderr when the route does not answer, bounded like every read the ladder makes.
_gh_read_reset() {
  local reset budget picks=''
  [ "$#" -gt 0 ] || set -- core graphql
  for budget in "$@"; do
    picks+="${picks:+, }.resources.$budget"
  done
  reset=$(timeout 30 gh api rate_limit \
    --jq "[$picks | select(. != null and .remaining == 0) | .reset] | max // 0") ||
    return 1
  if ! [[ $reset =~ ^[0-9]+$ ]]; then
    echo "it answered '$reset', not an epoch" >&2
    return 1
  fi
  echo "$reset"
}

_gh_read_deadline() {
  local job=${JOB_TIMEOUT_MINUTES:-} step=${STEP_TIMEOUT_MINUTES:-} name value
  local pid=$$ child='' line comm worker='' boot ticks job_end step_end
  local -a fields
  if [ -z "$job" ] && [ -z "$step" ]; then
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
    echo "$job_end job"
  else
    echo "$step_end step"
  fi
}

_gh_read_stat_after_comm() {
  local line
  read -r line < "/proc/$1/stat"
  echo "${line##*) }"
}

_gh_read_utc() { date -u -d "@$1" +%Y-%m-%dT%H:%M:%SZ; }
