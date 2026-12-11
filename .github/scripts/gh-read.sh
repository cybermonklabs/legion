#!/usr/bin/env bash
# The wait the scripts beside this file, and the workflow steps that source it, put in front of a
# GitHub call made with the run's token: gh_wait_reset. It is no retry ladder. The one ladder of
# this repository's CI is retry_fetch, in .github/scripts/ci-retry.sh,
# and a call that retries runs that ladder through this wait, in one form:
#
#     gh_wait_reset [--stderr <file>] retry_fetch "<what>" <bound> -- gh ...
#
# which has one ladder's arithmetic under .github/ci-budgets.md#the-budgets-note, just like a
# bare retry_fetch, because of the margin below. The two artifact-list reads of
# ci-job-download-retry.yaml are the exception: they drive retry_fetch under a fault, and main
# never ran them through this wait, so they stay bare.
#
# Sourced, never run: `source "$(dirname "${BASH_SOURCE[0]}")/gh-read.sh"`. It sources
# ci-log-guard.sh, the file beside it, as ci-retry.sh does, for the block below.
#
# gh_wait_reset [--stderr <file>] <command>...: runs the command once. When it fails on one of
# GitHub's rate limits, it works out when GitHub will answer again and, when that time plus the
# command's margin (below) falls before the job's limit (or the step's, below), logs one
# ::warning:: line naming the wait and the limit, sleeps until then and runs the command once
# more; when that time has passed by the moment it would sleep (a slow host), it runs the command
# once more at once and logs no wait. When it falls later, or no limit can be read, it runs
# nothing more and fails by name at once, without sleeping. Any other failure keeps the command's
# status and stderr, not its stdout: a failed call can print an error body or only the first
# pages of a list. The helper returns the final run's status, the copy's status if the saved
# stdout cannot be read, or 75 when it failed by name: a wait past the limit, no limit to wait
# within, a reset it could not read, or a refusal again after the wait. Every line of its own
# goes to stderr. It copies stdout only after a successful run, and only that run's, so a run it
# repeats leaves no half page in the caller's hands.
#
# The margin is the time this call may still take after the wait. For `retry_fetch <what> <bound>
# -- ...` it is that ladder's whole run, five attempts of <bound> seconds plus each attempt's
# five-second kill grace and its sleeps of 10, 20, 40 and 80 s, 5 x (<bound> + 5) + 150 s, plus
# GH_WAIT_MARGIN's 30 s; for any other command it is GH_WAIT_MARGIN alone. So the ladder this runs
# again never outlives the nearer of the job's and the step's limit: it runs it again only when
# the wait, the whole ladder and GH_WAIT_MARGIN end before that limit, with no wait (the budget
# back already) as with one.
# A STATED LIMIT: the margin does not cover the later calls of the same step, and each of them is
# a ladder of its own. So a wait followed by 5xx answers on those later calls can run the step to
# its `timeout-minutes`, which the runner reports as the step's timeout, never as a pass. Main put
# no time bound on those calls.
# A STATED LIMIT: in the composed form each attempt's log lines, retry_fetch's blocks and gh's
# words in them, go to this helper's file (_gh_read_run) and reach the log only when that run of
# the ladder has ended, before the wait for a refused run and when gh_wait_reset returns for the
# run it ends on. So a step killed at its key in the middle of a ladder shows none of that
# ladder's lines.
#
# AN ANSWER NO RETRY CHANGES: in the composed form, a 401, a 404, a
# 410, or a 403 that is no rate limit, by its headers (the two limits below) and by its message,
# which names no "secondary rate limit" and no "rate limit exceeded", ends the ladder at the
# attempt that got it and fails naming the status. Such a 403 needs gh's own line that carries its
# message (`gh: <message> (HTTP 403)`, or a run list's `HTTP 403: <message> (<url>)`): without
# it the message is not known to name no secondary limit, and the 403 keeps the ladder, since a
# false word ends a call a retry could still answer. A refusal on page 1 makes one request; a rate
# limit keeps the wait below, and a 403 whose message names one, a 5xx, a 408, a 429 or a failed
# connection keeps the ladder, whose last attempt still fails the call. The helper's gh reads the
# status off its request trace, which no body can write, since gh's own stderr can carry a
# server's message line for line, and leaves its word for retry_fetch in the file
# CI_RETRY_PERMANENT_ANSWER names (_gh_read_permanent says which answers). A command it does not
# trace (below) gives its word by the first line gh wrote, and its gh writes its stderr straight
# to the caller's where that is a regular file, the helper reading that line back from there
# (_gh_read_gh): gh's own words are on the caller's stderr the moment gh writes them, which is
# where an attempt whose wrapper was killed before gh ended is read from.
#
# dispatch-worker-image.sh's first read of a run it dispatched, and first read of that run's
# jobs, set GH_READ_RETRY_404=yes on gh alone. A traced HTTP 404 then leaves no permanent word:
# GitHub may not show a run it just created yet. Those calls keep retry_fetch's five attempts,
# bounds and pauses, without another ladder. A 401, 410, permission 403 or GraphQL NOT_FOUND
# still ends the call at that attempt. Every other read keeps its terminal 404.
#
# THE COMPOSED FORM'S RESULT, so that a caller stops at an answer no retry changes without reading
# gh's words again: 0 for a success; 77 where the call failed and that file, the permanent marker,
# holds a word after the final run of the ladder, which is where the ladder ended on such an
# answer; 75 for the helper's own failure by name (above); and otherwise the failed command's
# status, but for a 77 of the command's own, which the marker did not decide and which is returned
# as 1. The marker alone decides 77: each gh empties it as it ends and only a gh that failed writes
# its word, so the word is the last gh's, and a command that runs no gh by name (git, say) leaves
# it empty. Such an answer also ends the call before any rate_limit read and any wait for a rate
# limit, after a wait as before one. Outside the composed form the helper returns no 77 of its own.
#
# Where the caller sent stdout to stderr (`gh_wait_reset ... >&2`, read as
# `[ /dev/fd/1 -ef /dev/fd/2 ]`), a successful run's stdout is text for the log, and it is written
# inside a stop-commands block of its own (ci-log-guard.sh), as retry_fetch writes such a copy
# inside its attempt's block. retry_fetch cannot do that here: its stdout is this helper's file,
# and it reads that as a caller's capture. Anywhere else stdout is the caller's value, and is
# copied plain.
#
# A run it repeats leaves its stderr in the log inside a stop-commands block of its own, written
# before the wait: that text is the host's, and a ladder's `::error::` of exhaustion in it must not
# annotate a step whose call the run after the wait still answers. The stderr of the run it ends
# on is printed bare, as a bare call's would be, so a refusal it ends on annotates the step.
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
#     which the composed form's ladder retries, since its message names a rate limit (the
#     paragraph on an answer no retry changes above), and the caller answers. The message is read
#     only to keep the ladder for such a limit, never to choose a wait.
# Any other answer, a 504 whatever its message says, is the command's own failure.
#
# Where the answer comes from. While the command runs, the first gh on PATH is the helper's own, a
# script in its work directory that runs the real gh (_gh_read_gh), with that directory taken off
# PATH again first: a gh that checks it is the first gh on PATH, as a Legion pane's `legion gh`
# does, still finds itself. So a command that runs gh by name through any wrapper (bash -c, or a
# shell function that runs it under timeout) hands the helper the answer of the last gh it ran.
# retry_fetch is such a function: in the composed form the answer is the one its last attempt got,
# the attempt whose status retry_fetch returns. gh prints no header of an answer but under
# GH_DEBUG=api, which logs each request and its answer, body and all, from a `* Request at` line
# to a `* Request took` line. The helper keeps the answer's status and headers, and hands on
# gh's stderr without the log. A one-request trace, a paginated call refused on its first page
# among them, is read directly. A later page is read only after each earlier 2xx body has
# the SDK's JSON formatter boundary (_gh_read_json_pages, which needs Python 3.9 or later). A raw
# or unrecognized body can forge request markers, so any other multi-request trace stays unread.
# In an attempt of the composed form's ladder, where retry_fetch reads the word
# (CI_RETRY_ATTEMPT_BOUND set and CI_RETRY_PERMANENT_ANSWER naming a file), `gh run list` runs
# traced too: its workflow lookup and its runs read give their word off the trace, a permission
# 403 among them, while for the two limits its answer stays unread, as it was untraced. Its stderr
# then reaches the caller once gh ends. Outside the ladder, as in a bare gh_wait_reset, it stays
# untraced.
# gh release view, edit and upload send a GraphQL lookup and a REST request
# together, and remain untraced: no release body may reach the log ahead of the leak guard.
# A redirect gh follows likewise leaves its answer unread for the two limits. Only its word is
# read off the final response, and only past a captured empty intermediate redirect
# (Content-Length: 0, then its trailer and the next request): a redirect with a body stays
# unread for the word too. A word reads only the answer's own bytes, gh's own lines and the
# failed response's body, never the headers or body of the request gh sent, which can hold any
# phrase. Those, gh's other commands, and a
# gh api whose log holds no answer (a failed connection, or a stand-in gh that logs nothing)
# leave an answer unread. When such a command fails with 1, gh's
# status for an answer it refuses, the helper asks GET /rate_limit about the budget that command
# spends: graphql for `gh api graphql`; core for any other `gh api` route, and for `gh run`, `gh
# workflow` and `gh cache`, which call REST routes alone; and either for gh's other commands (`gh
# release`, `gh pr`), which may send both, and for a `gh workflow run` that names no --ref, whose
# default-branch lookup is GraphQL (gh 2.98.0, pkg/cmd/workflow/run/run.go). That budget at 0 is
# the hourly budget's refusal; their secondary limit is the command's own failure. One false wait
# remains: such a command that fails for its own reason (a 404, say) while its budget is at 0, as
# when its own call spent the last unit, or, for those that may send both, while the other budget
# is; in the composed form a failure whose word names an answer no retry changes reads no budget.
# A command that ran no gh by name (git, say) spends no budget, and its failure is its own.
# A STATED LIMIT: in the composed form that rate_limit read comes once, after the whole ladder,
# and its 30 s bound is not in the ladder's arithmetic, 5 x (<bound> + 5) + 150 s, under
# .github/ci-budgets.md#the-budgets-note. So a step whose `timeout-minutes` leaves less than
# 30 s over its ladders can reach that limit in the read, after a ladder whose last attempt exited
# 1, before the helper names the failure. The runner reports that as the step's timeout, never as
# a pass. Only the key of dispatch-browser.yaml's "Reading one, the rows" holds those 30 s, by
# hand.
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
# Its callers: every GitHub call of cancel-started-act.sh (its started act, its removal act and its
# report), check-pr-text.sh, find-pr-payload.sh, ci-ok-report.sh, ci-ok-reconcile.sh,
# post-check-run.sh and runner-shutdown.sh, ci-ok-hold.sh's run read and `git ls-remote` ref
# reads, dispatch-browser-run-reads.sh's jobs read, large-pr-lanes.sh's pull request read, label
# writes and reads of the earlier approval-time runs, priority-conflicts.sh's label read, fetch
# and read of the queue's branches, dispatch-worker-image.sh's reads of the runs it waits on, and
# the steps of ci-caches.yaml and main-bypass-check.yaml, each in the form above; and, with no
# ladder, dispatch-worker-image.sh's one dispatch, the release calls of release-push.sh, which stay
# unretried
# in the credentialed publish jobs, and check-daemon-api-contract.sh's reads.

if ! command -v ci_log_block_open > /dev/null 2>&1; then
  if [ -r "$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/ci-log-guard.sh" ]; then
    # shellcheck source=.github/scripts/ci-log-guard.sh
    . "$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/ci-log-guard.sh"
  else
    echo "::error::gh-read.sh: ci_log_block_open is not defined and no ci-log-guard.sh can be read beside this file" >&2
    return 2
  fi
fi

# GH_WAIT_MARGIN, the 30 s of the margin above: for a call with a ladder it follows the ladder's
# 5 x (<bound> + 5) + 150 s, so the deadline must leave that whole ladder and these 30 s after the wait;
# for a call with no ladder it is the whole margin, the one run included (the deadline check is
# `wake + margin`), where a gh call takes about a second and a paginated read a few. It covers no
# later call of the same step, each a ladder of its own (the header's stated limit on those calls).
GH_WAIT_MARGIN=30
# This file's absolute path, for the gh the helper puts first on PATH, which sources it: a caller
# may change directory after sourcing it by a relative path.
_GH_READ_SOURCE=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/$(basename "${BASH_SOURCE[0]}")

# Every status is taken with `|| status=$?` and every test sits in an `if`, so a caller under
# `set -e` (and inherit_errexit) reaches the decision below rather than leaving at the first
# refused run.
gh_wait_reset() {
  local into='' dir status=0 kind reset=0 seconds until='' wake now pause limit deadline why
  local failure='' margin=$GH_WAIT_MARGIN ladder='' again token composed=''
  if [ "${1:-}" = --stderr ]; then
    into=$2
    shift 2
  fi
  # The composed form, whose result can be 77 (the header's paragraph on that result).
  [ "${1:-}" != retry_fetch ] || composed=yes
  # The ladder's own arithmetic follows .github/ci-budgets.md#the-budgets-note: the bound is the
  # word after <what>, and `--` the word after that. A bound retry_fetch refuses runs no attempt,
  # so it meets no rate limit and needs no margin.
  if [ "${1:-}" = retry_fetch ] && [ "${4:-}" = -- ] && [[ ${3:-} =~ ^[0-9]+$ ]]; then
    ladder=$((5 * (10#$3 + 5) + 150))
    margin=$((ladder + GH_WAIT_MARGIN))
    again="one more run of its ladder, 5 x ($((10#$3)) + 5) + 150 = $ladder s, and $GH_WAIT_MARGIN s after it"
  fi
  dir=$(mktemp -d) || return 1
  _gh_read_shim "$dir"
  _gh_read_run "$dir" "$@" || status=$?
  kind=$(_gh_read_refusal "$status" "$dir" "$composed")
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
    # A ladder is held to the limit even where there is nothing to wait for: run again at once, it
    # still takes up to its whole margin.
    if [ -z "$failure" ] && { [ "$wake" -gt "$now" ] || [ -n "$ladder" ]; }; then
      [ -n "$until" ] || until="GitHub refused this call for its API rate limit, and its rate_limit route shows the budget back"
      if ! limit=$(_gh_read_deadline); then
        failure="$until, and $limit, so this step does not wait for it; re-run the job after that time"
      else
        deadline=${limit%% *} why=${limit#* }
        if [ $((wake + margin)) -gt "$deadline" ]; then
          if [ -n "$ladder" ]; then
            failure="$until, and that time with $again ends at $(_gh_read_utc $((wake + margin))), past this $why's limit at $(_gh_read_utc "$deadline"); re-run the job after that time"
          else
            failure="$until, past this $why's limit at $(_gh_read_utc "$deadline"); re-run the job after that time"
          fi
        fi
      fi
    fi
    if [ -z "$failure" ]; then
      # The refused run's words stay in the log, inside a stop-commands block of their own: they
      # are the host's text, and where the command is a ladder they hold its `::error::` of
      # exhaustion, which must not annotate a step whose call the run below may still answer.
      # The run below is the one the caller gets, printed as any run this ends on is, so a
      # refusal it ends on still annotates the step.
      token=$(ci_log_token) || token=
      if [ -n "$token" ]; then
        ci_log_block_open "$token"
        cat "$dir/err" >&2 || true
        ci_log_block_close "$token"
      else
        echo "gh-read.sh: no stop-commands token could be made, so the refused run's words are not printed" >&2
      fi
      now=$(date +%s)
      pause=$((wake > now ? wake - now : 0))
      if [ "$pause" -gt 0 ]; then
        if [ -n "$ladder" ]; then
          echo "::warning::$until; waiting $pause s for it, then $again, within this $why's limit at $(_gh_read_utc "$deadline")" >&2
        else
          echo "::warning::$until; waiting $pause s for it, within this $why's limit at $(_gh_read_utc "$deadline"), then calling once more" >&2
        fi
        sleep "$pause"
      fi
      status=0
      _gh_read_run "$dir" "$@" || status=$?
      if [ -n "$(_gh_read_refusal "$status" "$dir" "$composed")" ]; then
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
  elif [ "$status" -ne 0 ]; then
    [ -s "$dir/err" ] ||
      printf 'gh-read.sh: %s exited %s without writing to stderr. Its stdout is not passed on.\n' "${1##*/}" "$status" >&2
    # The composed form's 77 is the final run's marker alone; the command's own 77 is no such word.
    if [ -n "$composed" ] && [ -s "$dir/permanent" ]; then
      status=77
    elif [ -n "$composed" ] && [ "$status" -eq 77 ]; then
      status=1
    fi
  elif [ /dev/fd/1 -ef /dev/fd/2 ] && [ -s "$dir/out" ]; then
    # Text for the log, the host's as much as the command's stderr is: inside a block of its own,
    # whose markers go on stderr with it (the stream they share here). `|| token=` keeps a token
    # that cannot be made from ending a caller under errexit; the output then stays unwritten, and
    # the status says so.
    token=$(ci_log_token) || token=
    if [ -z "$token" ]; then
      echo "::error::gh-read.sh: no stop-commands token could be made, so this call's output is not printed" >&2
      status=2
    else
      ci_log_block_open "$token"
      cat "$dir/out" >&2 || status=$?
      ci_log_block_close "$token"
    fi
  else
    # A caller that checks the status in a condition disables errexit here.
    cat "$dir/out" || {
      status=$?
      printf 'gh-read.sh: could not read the saved output of %s (exit %s)\n' "${1##*/}" "$status" >&2
    }
  fi
  rm -rf "$dir"
  return "$status"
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

# _gh_read_run <dir> <command>...: the command once, its stdout and stderr in <dir>, with the
# helper's gh first on PATH, and CI_RETRY_PERMANENT_ANSWER naming <dir>/permanent, where that gh
# leaves its word on an answer no retry changes (_gh_read_permanent) for the ladder the command
# runs. Both the answer and that marker start empty, so after the run they are this run's alone.
_gh_read_run() {
  local dir=$1 status=0
  shift
  : > "$dir/answer"
  : > "$dir/permanent"
  if [ -x "$dir/bin/gh" ]; then
    # A wrapper can die while its helper gh is still handing the trace's own lines to the
    # caller's stderr. Do not return, read its answer or remove its files before that copy.
    # Only traced helper gh processes hold this FIFO open; gh itself never inherits the fd.
    local writers drain
    mkfifo "$dir/finished" || return 1
    exec {writers}<>"$dir/finished" {drain}<"$dir/finished"
    GH_READ_GH=$(<"$dir/gh") PATH="$dir/bin:$PATH" CI_RETRY_PERMANENT_ANSWER="$dir/permanent" \
      "$@" {writers}>&- {drain}<&- > "$dir/out" 2> "$dir/err" || status=$?
    exec {writers}>&-
    cat <&"$drain" > /dev/null
    exec {drain}<&-
    rm -f "$dir/finished"
  else
    "$@" > "$dir/out" 2> "$dir/err" || status=$?
  fi
  return "$status"
}

# _gh_read_gh <answer file> <gh argument>...: the real gh ($GH_READ_GH) with those arguments, as
# the gh <dir>/bin/gh runs, with <dir>/bin taken off the front of PATH (the header says why). The
# answer file gets an answer (_gh_read_answer), or `unread <budget>...`, the budgets the command
# can spend (_gh_read_budgets), where no answer can be read. `gh api`, paginated or not, and `gh
# run list` in an attempt of retry_fetch that names CI_RETRY_PERMANENT_ANSWER, run under
# GH_DEBUG=api, their stderr in a file of the helper's; every other gh command is unread and runs
# as it is. Then it leaves its word for the ladder (_gh_read_permanent), which for an unread
# command reads the first line gh wrote. A traced gh that failed is read whole: a trace of more
# than one request through _gh_read_json_pages, and the answer's own bytes, gh's own lines and the
# response's body, kept apart from the request gh sent in <answer>.evidence. A run list's answer,
# and an answer a redirect led to, are then written back as unread, so the rate_limit route
# decides the two limits for them as it did before they were traced. A traced gh that succeeded
# leaves no word, and its answer is read no further than the one-request trace.
# An unread command where CI_RETRY_PERMANENT_ANSWER is unset or empty, so that nothing reads a
# word of its (_gh_read_run names that file for every command it runs), or one for which no file
# of the helper's can be made, runs by exec and leaves no word, emptying a file that is named so
# that no earlier gh's word is left as this one's. Any other runs as a child. Where
# the caller's stderr is a regular file that is not also its stdout, gh writes its stderr straight
# to that file as it runs, and the first line gh wrote is read back from the size the file had
# when gh started: gh's own words are on the caller's stderr the moment gh writes them, so an
# attempt whose wrapper is killed before gh ends is still read from them
# (dispatch-browser-run-reads.sh reads each attempt off its own stderr file). Elsewhere gh's
# stderr goes to a file of the helper's, copied to the caller's once gh ends: a pipe or a terminal
# cannot be read back, and in a file stdout shares the first line after that size can be a line
# of stdout.
#
# gh, or its inherited attempt deadline, runs as a child here, so a TERM, INT or HUP sent to
# this process alone (`timeout --foreground`) is passed on, and the helper's file is removed once
# that child ends. The traps are set before it starts, and a signal before its pid is known is
# passed on once it is. gh starts from a subshell in the background: a background simple command
# would start with INT and QUIT ignored and stdin at /dev/null, and gh keeps an ignored INT until
# it sets a handler, while a subshell's exec starts it with the signals this process started with
# (measured with bash 5.2.21; gh-read.test.sh holds it). The subshell hands gh this process's
# stdin (`gh api --input -` reads it), or none where the caller closed it.
_gh_read_gh() {
  local answer=$1 status=0 traced='' opaque='' trace pid='' pending='' stdin='' budgets size='' finished=''
  local classify='' parsed=0
  shift
  PATH=${PATH#"${answer%/answer}/bin:"}
  # Run gh by name, bound to the real gh's file. `hash -p` sets what the name runs without a
  # change to PATH, and comes after the PATH assignment above, which empties the table.
  hash -p "$GH_READ_GH" gh
  budgets=$(_gh_read_budgets "$@")
  if [ "${1:-}" = api ]; then
    traced=yes
  elif [ "${1:-} ${2:-}" = "run list" ] && [ -n "${CI_RETRY_PERMANENT_ANSWER:-}" ] &&
    [ -n "${CI_RETRY_ATTEMPT_BOUND:-}" ]; then
    traced=yes
    opaque=yes
  fi
  if { [ -z "$traced" ] && [ -z "${CI_RETRY_PERMANENT_ANSWER:-}" ]; } ||
    ! trace=$(mktemp "$answer.trace.XXXXXX"); then
    echo "unread $budgets" > "$answer"
    [ -z "${CI_RETRY_PERMANENT_ANSWER:-}" ] || : > "$CI_RETRY_PERMANENT_ANSWER"
    exec gh "$@"
  fi
  if [ -n "$traced" ] && [ -p "${answer%/answer}/finished" ]; then
    exec {finished}<>"${answer%/answer}/finished"
  fi
  # Where an unread gh writes its stderr straight to the caller's (above), the size that file has
  # before gh starts. stat's own stderr is not redirected, since /dev/fd/2 in stat names it; a stat
  # that fails leaves gh's stderr to the helper's file.
  if [ -z "$traced" ] && [ -f /dev/fd/2 ] && ! [ /dev/fd/1 -ef /dev/fd/2 ]; then
    size=$(stat -L -c %s /dev/fd/2) || size=''
  fi
  { exec {stdin}<&0; } 2> /dev/null || stdin=''
  trap 'if [ -n "$pid" ]; then kill -s TERM "$pid" 2> /dev/null; else pending=TERM; fi' TERM
  trap 'if [ -n "$pid" ]; then kill -s INT "$pid" 2> /dev/null; else pending=INT; fi' INT
  trap 'if [ -n "$pid" ]; then kill -s HUP "$pid" 2> /dev/null; else pending=HUP; fi' HUP
  (
    [ -z "$traced" ] || export GH_DEBUG=api
    [ -z "$finished" ] || exec {finished}>&-
    [ -n "$size" ] || exec 2> "$trace" || exit 1
    if [ -n "$traced" ] && [ -n "${CI_RETRY_ATTEMPT_BOUND:-}" ]; then
      # retry_fetch's same validated bound and fixed kill grace, not another retry or a longer
      # budget. GNU timeout can otherwise lose its alarm when a wrapper dies before its gh child;
      # the owned child also needs a forced kill if gh ignores TERM after that death.
      if [ -n "$stdin" ]; then
        exec timeout -k "$CI_RETRY_ATTEMPT_GRACE" "$CI_RETRY_ATTEMPT_BOUND" bash -c \
          'hash -p "$GH_READ_GH" gh; exec gh "$@"' owned-gh "$@" <&"$stdin" {stdin}<&-
      fi
      exec timeout -k "$CI_RETRY_ATTEMPT_GRACE" "$CI_RETRY_ATTEMPT_BOUND" bash -c \
        'hash -p "$GH_READ_GH" gh; exec gh "$@"' owned-gh "$@" <&-
    fi
    if [ -n "$stdin" ]; then
      exec gh "$@" <&"$stdin" {stdin}<&-
    fi
    exec gh "$@" <&-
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
  if [ -n "$traced" ]; then
    (
      # Only the waiting shim holds the writer, never gh or the trace-reading children.
      [ -z "$finished" ] || exec {finished}>&-
      [ "$status" -eq 0 ] || classify=yes
      _gh_read_answer "$trace" "$answer" "$budgets" "$classify" >&2 || parsed=$?
      if [ "$parsed" -eq 3 ] && [ -n "$classify" ]; then
        _gh_read_json_pages "$trace" "$answer" "$budgets" || parsed=$?
      fi
      _gh_read_permanent "$answer" "$trace" "$status"
      if [ -n "$opaque" ] || [ "$parsed" -eq 4 ]; then
        echo "unread $budgets" > "$answer"
      fi
      rm -f "$trace" "$answer.body" "$answer.evidence"
    )
  else
    if [ -n "$size" ]; then
      # The first line gh wrote, for _gh_read_permanent, read from the size the file had before gh
      # started; /dev/fd/2 in tail is the caller's stderr, as in stat above.
      tail -c "+$((size + 1))" /dev/fd/2 | head -n 1 > "$trace"
    else
      cat "$trace" >&2
    fi
    echo "unread $budgets" > "$answer"
    _gh_read_permanent "$answer" "$trace" "$status"
    rm -f "$trace"
  fi
  [ -z "$finished" ] || exec {finished}>&-
  return "$status"
}

# _gh_read_permanent <answer file> <gh's stderr> <gh's status>: the word this gh leaves in the file
# CI_RETRY_PERMANENT_ANSWER names (_gh_read_run names it), which retry_fetch
# (.github/scripts/ci-retry.sh) reads after a failed attempt and empties before each: one line
# where GitHub's answer is one no retry changes, and the file emptied otherwise, so the word is
# the last gh's of the attempt, as the answer is. Each gh empties it as it ends, and only a gh that
# failed writes a word. Such an answer is a 401, a 404 or a 410, or a
# 403 that is no rate limit: its headers
# carry no retry-after and no x-ratelimit-remaining: 0, so _gh_read_refusal would not read it as
# one, and its answer does not name a rate limit in GitHub's words, "secondary rate limit" or
# "rate limit exceeded", case aside. GitHub answers a secondary limit with such a 403 and no
# header ("Rate limits for the REST API", "Exceeding the rate limit": wait at least a minute), so
# that one keeps the ladder. Those words are the server's text, and reading them can only make a
# call retry, never pass. They are read off the answer's own bytes alone (<answer>.evidence, from
# _gh_read_answer and _gh_read_json_pages): the request gh sent is no answer, and a phrase in its
# headers or body says nothing of GitHub's. Those bytes must hold gh's own line that carries the
# message, `gh: <message> (HTTP 403)` or a run list's `HTTP 403: <message> (<url>)`: a 403 whose
# message gh did not print (no body, a body the SDK left out, or a bare `HTTP 403`) is not known
# to name no secondary limit, and gives no word. A GraphQL 200 whose errors are all NOT_FOUND (a
# pull request or a repository that does not exist) is such an answer too. The status of a traced
# answer is the status line of gh's request trace, which no body can write.
# An unread answer gives a 401, 404 or 410 where the first line gh wrote is its own `HTTP <code>:
# <message> (<url>)`, as `gh run list` prints a workflow it does not find
# (.github/scripts/testdata/gh-read/gh-run-list-404.stderr): the server's message can hold
# newlines, but each of its lines comes after that first one. Where gh wrote its stderr straight
# to the caller's, <gh's stderr> is that first line alone, read back from there (_gh_read_gh). A
# trace that holds a request whose answer could not be read gives no word: its first line is no
# line of gh's own. An
# unread 403 leaves no word, since no header says whether it is a rate limit; a 408, a 429, a 5xx,
# any other 4xx (a 422 "No commit found for SHA" that a read just after a push can get, among
# them) and a failed connection leave none either, and the ladder retries them.
_gh_read_permanent() {
  local into=${CI_RETRY_PERMANENT_ANSWER:-} code url first
  [ -n "$into" ] || return 0
  : > "$into"
  [ "$3" -ne 0 ] || return 0
  code=$(sed -n 1p "$1")
  url=$(sed -n 2p "$1")
  if [ "$code" = 404 ] && [ "${GH_READ_RETRY_404:-}" = yes ]; then
    return 0
  fi
  case $code in
    401 | 404 | 410)
      printf 'GitHub answered HTTP %s to %s\n' "$code" "$url" > "$into"
      ;;
    403)
      if grep -qE '^gh: .+ \(HTTP 403\)$|^(failed to get runs: )?HTTP 403: .+ ' "$1.evidence" 2> /dev/null &&
        ! _gh_read_rate_limit "$1" "$1.evidence"; then
        printf 'GitHub answered HTTP 403 to %s, and neither its headers nor its message name a rate limit\n' "$url" > "$into"
      fi
      ;;
    unread\ *)
      if grep -q '^\* Request at ' "$2" 2> /dev/null; then
        return 0
      fi
      first=$(head -n 1 "$2" 2> /dev/null) || first=''
      if [[ $first =~ ^(failed\ to\ get\ runs:\ |X\ Failed\ to\ get\ caches:\ |could\ not\ create\ workflow\ dispatch\ event:\ )?HTTP\ (401|404|410):\  ]]; then
        printf 'GitHub answered HTTP %s, as the first line gh wrote says\n' "${BASH_REMATCH[2]}" > "$into"
      elif [[ $first =~ ^X\ Could\ not\ find\ a\ cache\ matching\ [^\ ]+\ in\ [^\ ]+$ ]]; then
        printf 'GitHub answered HTTP 404, as the first line gh wrote says\n' > "$into"
      fi
      ;;
    200)
      # Only GraphQL's own 200, never a gateway's 5xx, can give a NOT_FOUND answer.
      if [[ $url =~ ^https?://[^/]+(/api)?/graphql$ ]] &&
        jq -e '.errors | type == "array" and length > 0 and all(.[]; .type == "NOT_FOUND")' "$1.body" > /dev/null 2>&1; then
        printf 'GitHub GraphQL API answered 200 with every error NOT_FOUND to %s\n' "$url" > "$into"
      fi
      ;;
  esac
}

# Whether an answer's headers or message name one of GitHub's rate limits. The answer file
# has status and URL on its first two lines, then headers (_gh_read_answer's format); the
# message file holds the answer's own words, never the request's.
# The artifact zip read builds the same format from curl's final response and keeps its
# error body separate from the archive; both readers use these words, not two definitions.
_gh_read_rate_limit() {
  [ -n "$(_gh_read_limit "$1")" ] ||
    grep -qiE 'secondary rate limit|rate limit exceeded' "$2" 2> /dev/null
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

# _gh_read_answer <log> <answer file> <budgets> [<classify>]: removes the first-request/last-trailer
# window from stderr. Bodies can forge inner markers, so only the outer window removes trace bytes.
# A single response supplies metadata directly. A multi-request trace leaves unread budgets
# and returns 3 for the failed-command parser. Response evidence excludes outgoing bytes.
_gh_read_answer() {
  awk -v answer="$2" -v budgets="$3" -v classify="${4:-}" '
    BEGIN {
      if (classify != "") {
        printf "" > (answer ".evidence")
        if (budgets == "graphql") printf "" > (answer ".body")
      }
    }
    NR == FNR {
      if (/^\* Request at /) { if (!first) first = FNR; requests++ }
      if (/^\* Request took /) last = FNR
      next
    }
    !first || FNR < first || (last >= first && FNR > last) {
      print
      if (classify != "") print > (answer ".evidence")
      next
    }
    !code && /^\* Request to / { url = $4; next }
    !code && /^< HTTP\// { code = $3; next }
    code && !body && /^< / { headers = headers substr($0, 3) "\n"; next }
    code {
      body = 1
      if (classify != "" && requests == 1 && FNR < last) {
        print > (answer ".evidence")
        if (code == "200" && budgets == "graphql") print > (answer ".body")
      }
    }
    END {
      if (code == "" || url == "" || code ~ /^3/ || requests > 1) print "unread " budgets > answer
      else printf "%s\n%s\n%s", code, url, headers > answer
      if (requests > 1 && code ~ /^[23]/) exit 3
    }
  ' "$1" "$1"
}

# _gh_read_json_pages <log> <answer> <budgets>: reads a failed multi-request SDK trace.
# Writes validated status, URL and headers to <answer>, or unread budgets if parsing fails.
# Appends failed-response evidence to <answer>.evidence and writes a validated GraphQL 200
# body to <answer>.body. Python 3.9 or later is required. Exits 4 where the answer it wrote
# came through a redirect, which _gh_read_gh then writes back as unread for the two limits.
# The SDK formats exactly this JSON Content-Type, escaping strings and indenting inner lines.
# Other types (even `text/plain; x=a/json`) can be raw, and a formatting failure is prefixed by
# an SDK note. Accept only its known pretty-JSON/omitted-body shapes before a request trailer.
# An intermediate redirect accepts only captured Content-Length: 0 plus its actual trailer
# and next request. Stop at the first nonredirect failure, never scan its body for metadata.
_gh_read_json_pages() {
  python3 - "$1" "$2" "$3" 2> /dev/null <<'PY'
import re
import sys
from pathlib import Path

trace, answer, budgets = sys.argv[1:]
status_line = re.compile(r"< HTTP/\S+ ([0-9]{3})(?: |$)")
trailer = re.compile(r"\* Request took [^\r\n]+")
too_long = re.compile(
    r"\* body is too long, skipping \(contains more than [0-9]+ bytes\)"
    r"|\* body is too long \([0-9]+ bytes\) to print, skipping \(longer than [0-9]+ bytes\)"
)
body = None
evidence = None
redirected = False
try:
    with open(trace, encoding="utf-8") as stream:
        def take():
            line = stream.readline()
            if not line:
                raise ValueError("truncated SDK request")
            return line.rstrip("\r\n")

        line = take()
        while not line.startswith("* Request at "):
            line = take()
        while True:
            url = ""
            while True:
                line = take()
                if line.startswith("* Request to "):
                    url = line.removeprefix("* Request to ")
                status = status_line.match(line)
                if status:
                    code = status[1]
                    break
                if trailer.fullmatch(line):
                    raise ValueError("request got no answer")
            if not url:
                raise ValueError("no URL")
            headers = []
            line = take()
            while line.startswith("< "):
                headers.append(line[2:])
                line = take()
            if line:
                raise ValueError("no header/body separator")
            if code.startswith("3"):
                lengths = [header.split(":", 1)[1].strip() for header in headers
                           if header.split(":", 1)[0].lower() == "content-length"]
                if lengths != ["0"] or not trailer.fullmatch(take()):
                    raise ValueError("not a validated empty redirect")
                line = take()
                if not line.startswith("* Request at "):
                    raise ValueError("redirect has no next request")
                redirected = True
                continue
            if not code.startswith("2"):
                # Everything after this separator belongs to this failed response, until the
                # real final trailer. None of it is read as another request/status/header.
                rest = stream.read().splitlines()
                ends = [i for i, item in enumerate(rest) if trailer.fullmatch(item)]
                if ends:
                    evidence = "\n".join(rest[:ends[-1]]) + "\n"
                break
            content_types = [header.split(":", 1)[1].removeprefix(" ")
                             for header in headers
                             if header.split(":", 1)[0].lower() == "content-type"]
            if content_types != ["application/json; charset=utf-8"]:
                raise ValueError("not the SDK JSON formatter")
            line = take()
            body = [] if budgets == "graphql" else None
            if line in ("{}", "[]", "{", "["):
                opening = line
                if body is not None:
                    body.append(line)
                line = take()
                if opening in ("{", "["):
                    while line.startswith(" "):
                        if body is not None:
                            body.append(line)
                        line = take()
                    if line != ("}" if opening == "{" else "]"):
                        raise ValueError("not SDK pretty-printed JSON")
                    if body is not None:
                        body.append(line)
                    line = take()
            elif too_long.fullmatch(line) or line == "* body contains binary data":
                body = None
                line = take()
            if line == "":
                line = take()
            if not trailer.fullmatch(line):
                raise ValueError("no SDK trailer after a formatted body")
            line = stream.readline().rstrip("\r\n")
            if not line.startswith("* Request at "):
                break
    if evidence is not None:
        with open(answer + ".evidence", "a", encoding="utf-8") as output:
            output.write(evidence)
    if budgets == "graphql" and code == "200":
        Path(answer + ".body").write_text("\n".join(body or []), encoding="utf-8")
    Path(answer).write_text(f"{code}\n{url}\n" + "".join(header + "\n" for header in headers),
                            encoding="utf-8")
except (OSError, ValueError, UnicodeError):
    # A failed write may have truncated metadata. Leave no partial status as evidence.
    try:
        Path(answer).write_text(f"unread {budgets}\n", encoding="utf-8")
    except OSError:
        pass
else:
    sys.exit(4 if redirected else 0)
PY
}

# _gh_read_refusal <status> <dir> [<composed>]: what a failed run's answer (<dir>/answer) says, by
# its status and headers alone (the header above): `secondary <seconds>` for a 403 or a 429, or a
# 200 from GraphQL (the path /graphql, or GitHub Enterprise Server's /api/graphql; a REST route
# such as repos/o/graphql only ends in it), with a retry-after; `budget` for one with
# x-ratelimit-remaining: 0; nothing for any other answer (a REST 200 that spent the last unit
# before gh failed on its own, say), or where no gh ran by name (an empty answer). An unread
# answer is decided by GitHub's rate_limit route: `budget <reset>` when it shows a budget the
# command spends at 0, nothing when it shows none or does not answer. It is asked only when the
# command exited 1, which is how gh exits on an answer it refuses: a command its caller's timeout
# ended (124) or a signal killed was answered nothing, and the read would add its 30 s bound to
# every such attempt of an outage that holds connections open. In the composed form, a failed run
# whose marker (<dir>/permanent) holds a word is nothing too, read before any of that: an answer
# no retry changes ends the call with no rate_limit read and no wait, whatever its headers say.
_gh_read_refusal() {
  local code url path reset
  [ "$1" -ne 0 ] || return 0
  [ -z "${3:-}" ] || [ ! -s "$2/permanent" ] || return 0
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
  _gh_read_limit "$2/answer"
}

# _gh_read_limit <answer file>: the limit an answer's headers name, `secondary <seconds>` for a
# retry-after or `budget` for x-ratelimit-remaining: 0, or nothing. Shared by the rate wait
# (_gh_read_refusal) and the word for an answer no retry changes (_gh_read_rate_limit). No network.
_gh_read_limit() {
  local retry
  retry=$(_gh_read_header retry-after "$1")
  if [[ $retry =~ ^[0-9]+$ ]]; then
    echo "secondary $retry"
  elif [ "$(_gh_read_header x-ratelimit-remaining "$1")" = 0 ]; then
    echo budget
  fi
}

_gh_read_header() {
  local value
  value=$(awk -F': *' -v name="$1" 'NR > 2 && tolower($1) == name { value = $2 } END { print value }' "$2")
  echo "${value%$'\r'}"
}

# _gh_read_reset [<budget>...]: prints the latest reset (epoch seconds) of the named budgets (core
# and graphql when none is named) that GET /rate_limit reports at 0, or 0 when none is. Fails with
# gh's words on stderr when the route does not answer, bounded at the 30 s a `gh api` read of this
# repository's CI carries.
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
