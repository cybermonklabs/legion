#!/usr/bin/env bash
# The two ways the scripts beside this file, and the workflow steps that source it, make a GitHub
# call with the run's token: gh_wait_reset, which every call goes through, and gh_read, a retry
# ladder over it for transient failures.
#
# Sourced, never run: `source "$(dirname "${BASH_SOURCE[0]}")/gh-read.sh"`.
#
# gh_wait_reset [--once] [--stderr <file>] <command>...: runs the command once. When it fails on
# one of GitHub's rate limits, it works out when GitHub will answer again and, when that falls
# before the job's limit (or the step's, below) by at least GH_WAIT_MARGIN seconds, logs one
# ::warning:: line naming the wait and the limit, sleeps until then and runs the command once
# more; when that time has passed by the moment it would sleep (a slow host), it runs the command
# once more at once and logs no wait. When that time falls past the limit, or no limit can be
# read, it runs nothing more and fails by name at once. Any other failure keeps the command's
# status and stderr, not its stdout: a failed call can print an error body or only the first pages
# of a list. The helper returns the final run's status, the copy's status if the saved stdout
# cannot be read, or 75 if the helper cannot wait for the rate limit or the retry hits it again.
# Its own lines go to stderr. It copies stdout only after a successful run.
#
# --stderr <file> writes the stderr of the run it ended on to <file> instead of stderr, for a
# caller that reads gh's words (a 404 told apart from a refusal); an earlier run's stderr, and
# every line of the helper's own, still reach stderr, where the job log holds them.
#
# --once runs the command once and marks a refused answer (below) with no wait, no read of GitHub's
# rate_limit route and no second run: a caller that made one plain call before it marked makes one
# call still. It returns the command's status, or 74 where a mark could not be kept.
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
#     which gh_read's ladder, or the caller, answers. gh_read reads the response message only
#     to retain retries for a headerless secondary limit, never to choose a rate-limit wait.
# Any other answer, a 504 whatever its message says, is the command's own failure. The headers
# alone decide the wait. A 403 whose words are a documented answer other than a rate limit
# ("Resource not accessible by integration", "Must have admin rights") is no rate limit whatever
# its headers say, so it is not marked (_gh_read_class), but its retry-after or
# x-ratelimit-remaining: 0 is waited for as any 403's is.
#
# Each refused answer the helper meets is marked for Dispatch's job-log reader, waited for or not
# (_gh_read_mark), under the class that reader's one rule gives it (_gh_read_class).
#
# Where the answer comes from. While the command runs, the first gh on PATH is the helper's own, a
# script in its work directory that runs the real gh (_gh_read_gh), with that directory taken off
# PATH again first: a gh that checks it is the first gh on PATH, as a Legion pane's `legion gh`
# does, still finds itself. So a command that runs gh by name through any wrapper (bash -c, or a
# shell function that runs it under timeout) hands the helper the answer of the last gh it ran. gh
# prints no header of an answer but under GH_DEBUG=api, which logs each request and its answer,
# body and all, from a `* Request at` line to a `* Request took` line, so the helper's gh runs
# `gh api` under GH_DEBUG=api, keeps the answer's status and headers, and hands on gh's stderr
# without the log. Under gh_read it traces `gh run list` too. A paginated or run-list command
# keeps its unread-budget representation for rate decisions. Its final response can separately
# establish a permanent refusal, before any budget probe. Failed multi-request traces need
# Python 3.9 or later and the SDK's validated body framing (_gh_read_json_pages).
# Only a captured empty intermediate redirect is followed. Unsupported framing stays unknown.
# gh release calls remain untraced: their concurrent requests can contain a draft's body before
# release-push.sh's leak guard. Standalone non-api gh_wait_reset keeps its existing unread path.
# When an unread command fails with gh's status 1, GET /rate_limit reports the budget it spends:
# graphql for `gh api graphql`, core for other api routes and gh run/cache, and either for
# commands that can use both. An unclassified refusal while that budget is at 0 can still wait.
# A command that ran no gh by name (git, say) spends no budget, and its failure is its own.
# The refusal's mark of an unread command that fails (gh's status 1) and whose budget is not at 0
# reads gh's own line of the failed answer (a paginated read's failed page), its status and message
# (_gh_read_said_status), by the one rule with no headers (_gh_read_class). Where that line names
# neither a status nor a limit, or names a 422 and no limit (a 422 is a refusal by its headers,
# x-ratelimit-remaining: 0 or a retry-after, and gh-read.sh read none of this answer's), whether
# GitHub refused it is unknown: the helper writes the loss token lost=unread
# (_gh_read_unread_token), so the job's receipt says lost and its log is read.
# GET /rate_limit's own answer, wherever the helper asks the route (after an unread command's
# status 1, or for a spent budget above), is one more answer the job met: gh-read.sh reads its
# status, gh's words for it and the body gh printed by the same rule with no headers, marks it
# where GitHub refused it, and writes the loss token where it cannot be read (_gh_read_rate_mark).
# That adds no request, and the route's answer decides any wait as before.
#
# Where the limit comes from. GitHub enforces a job's timeout-minutes from the job's start, and
# a step's from the step's, and the runner exposes neither the limit nor the start to a step.
# Pass both limits explicitly: JOB_TIMEOUT_MINUTES from the job and, for a step with a
# separate timeout, STEP_TIMEOUT_MINUTES from the step:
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
# gh_read <command>...: makes up to three attempts through gh_wait_reset for transient failures.
# A 401, 404 or 410 is permanent. So is a traced 403 whose headers and response message name no
# rate limit, or a GraphQL 200 whose nonempty errors array contains only NOT_FOUND.
# A 5xx, 408, 429, failed connection or unread 403 retains the ladder, with GH_RETRY_SECONDS
# (10 by default) and twice that delay. Existing job/step bounds and rate waits do not change.
# Results: 0 for complete-command success, including an explicitly handled internal gh failure;
# 77 for a failed command whose final gh established a permanent refusal; 75 for the existing
# terminal rate-limit/deadline failure; 1 for unknown failure or an exhausted transient ladder.
# Failed stdout is suppressed. Every attempt keeps gh's own stderr, without a classifier line.
# Retrying callers consume 77 at their retry boundary, not by parsing HTTP diagnostics again.
# Except dispatch-worker-image.sh's first reads of a run it just dispatched, and of its jobs: they
# retry gh's "(HTTP 404)", GitHub's lag, alone; 77's 401, 410, 403 and NOT_FOUND stay one request.
# GH_READ_PERMANENT names a private marker throughout the wrapped command, including a nested
# wait if used. Completed gh calls own it sequentially: each clears it, then a permanent answer
# writes one fixed word. The last completed gh decides it. Current callers neither background
# gh nor use a nested wait. Traced run-list stderr is buffered until gh ends.
#
# What it reports, and when it warns. The answer of each call gh_wait_reset reads as one status
# and its headers (a traced `gh api` call without --paginate; not gh run list, not an answer split
# over several requests: those stay unread here as for the rate decisions above) carries GitHub's
# X-RateLimit-Resource, -Limit, -Remaining, -Used and -Reset headers. The helper keeps them with
# the answer's time (its Date, else this host's clock) and the budget the call spent, and sends no
# request to learn them. The budget:
#   app-installation-<id>  the App installation a job names, for a call whose token (GH_TOKEN,
#                          else GITHUB_TOKEN) equals the one it names:
#                            GH_READ_APP_INSTALLATION  the installation's id;
#                            GH_READ_APP_TOKEN         its token, compared in memory and written
#                                                      nowhere;
#   actions-token          the repository's Actions token: the token of a call in a job of GitHub
#                          Actions (GITHUB_ACTIONS=true) that names no App, since a job that gives
#                          gh another token names it;
#   UNKNOWN                any other call: no token, no Actions job, or a token other than the
#                          App's a job names. Never the Actions token.
# A call whose Remaining is below the threshold writes one line, once per budget, resource and
# reset in a job (marked under RUNNER_TEMP; outside a job, once in a script run):
#   gh-read.sh: rate warning: budget=<b> resource=<r> remaining=<n> limit=<n> used=<n>
#     threshold=<n> reset=<UTC> at=<UTC>
# The threshold is 20% of the limit, rounded up, or GH_READ_WARN_PERCENT per cent of it where a
# job sets that higher (a whole number; above 100 counts as 100, anything else as unset): a lower
# setting still warns below 20%. Each script run keeps its answers under RUNNER_TEMP (TMPDIR
# outside a job) and, when it ends, writes one line for each budget, resource and UTC hour of
# their time: the answer with the lowest Remaining.
#   gh-read.sh: rate report: budget=<b> resource=<r> hour=<UTC hour> lowest_remaining=<n>
#     limit=<n> used=<n> threshold=<n> reset=<UTC> at=<UTC>
# Both lines, one line each, go to the stderr the script run had when it sourced this file, so
# no caller's stdout or exit status changes, and a caller that reads gh's stderr does not read
# them. The script run is the shell that first sources this file: its subshells and command
# substitutions add their answers to its own, another source in it changes nothing, and the gh
# the helper puts first on PATH reports nothing. Its EXIT trap writes the report, and callers set
# or replace an EXIT trap after sourcing this file, so the file defines `trap`: it passes every
# call to the builtin, and then, in the script run's shell alone, puts the report back in front of
# the EXIT command the call left, which runs after it with the $? the shell exits with. An EXIT
# trap set before sourcing is kept the same way, a subshell's own among them. A script run that
# ends in exec, or first sources this file inside its EXIT trap, writes no report.

# Seconds the deadline must leave after the reset: the repeated call and what the step does after
# it run in that time. A gh call takes about a second and a paginated read a few.
GH_WAIT_MARGIN=30
# This file's absolute path, for the gh the helper puts first on PATH, which sources it: a caller
# may change directory after sourcing it by a relative path.
_GH_READ_SOURCE=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)/$(basename "${BASH_SOURCE[0]}")

# _gh_read_mark <class> <dir>: marks one refused answer gh_wait_reset met, before it waits it out
# or gives up, for Dispatch's job-log reader (packages/envoy/internal/dispatch/joblogrefusals,
# mark.go), as one line:
#   github-rate-refusal class=<class> credential=<credential> [request=<id>] answer=<n> [words=<words>]
# request= is GitHub's X-GitHub-Request-Id of the answer, whole, where the helper read its headers;
# answer= the answer's number within the job (the marks the job kept before it, plus one); words=
# the line of gh's words for it (_gh_read_said), the rest of the line, as the log shows them. The
# class is _gh_read_class's; the credential the budget's token (_gh_read_budget), in the reader's
# words. The line goes to stderr, a copy where the refusal is met, and in a job to
# $RUNNER_TEMP/github-rate-refusals, which the job's refusal receipt counts and prints (its step
# `Count the GitHub rate refusals this job's scripts marked`): the reader downloads the log of a
# job whose receipt counts a refusal, and every failed job's. A mark the file cannot keep is said
# on stderr and, where it can be written, in $RUNNER_TEMP/github-rate-refusals.lost:
#   github-rate-refusal lost=marks answer=<n>
# and flagged for the job's later steps, GITHUB_RATE_REFUSAL_MARKS_LOST=<n> in $GITHUB_ENV, so the
# receipt says lost though the loss file cannot be kept either, whatever the caller makes of the
# step's exit. It returns 1, for gh_wait_reset to fail the step.
_gh_read_mark() {
  local class=$1 credential request words limit line marks='' n=1 kept lost
  credential=$(_gh_read_budget)
  case $credential in
    app-installation-*) credential=installation:${credential#app-installation-} ;;
    actions-token) credential=actions-job-token ;;
    *) credential=unknown ;;
  esac
  request=$(_gh_read_header x-github-request-id "$2/answer")
  words=$(_gh_read_said "$2/err")
  # A 403 whose own message is one of the six is a refusal only where its answer names a limit:
  # the mark quotes the limit's words, which gh does not print beside a message, so the reader's
  # rule (A) over the mark's words= reads the refusal gh-read.sh read.
  if _gh_read_own_permission "$2" && limit=$(grep -h -m 1 -E "$_GH_READ_SECONDARY|$_GH_READ_PRIMARY|$_GH_READ_RATE_LIMITED" "$2/err" "$2/out" 2> /dev/null); then
    limit=${limit%%$'\n'*}
    limit=${limit%$'\r'}
    words=${limit#"${limit%%[![:space:]]*}"}
  fi
  if [ -n "${RUNNER_TEMP:-}" ]; then
    marks=$RUNNER_TEMP/github-rate-refusals
    if [ -f "$marks" ] && kept=$(wc -l < "$marks" 2> /dev/null) && [[ ${kept//[[:space:]]/} =~ ^[0-9]+$ ]]; then
      n=$((${kept//[[:space:]]/} + 1))
    fi
  fi
  line="github-rate-refusal class=$class credential=$credential${request:+ request=$request} answer=$n${words:+ words=$words}"
  printf '%s\n' "$line" >&2
  if [ -n "$marks" ] && ! { printf '%s\n' "$line" >> "$marks"; } 2> /dev/null; then
    lost="github-rate-refusal lost=marks answer=$n"
    printf '%s\n' "$lost" >&2
    { printf '%s\n' "$lost" >> "$marks.lost"; } 2> /dev/null || :
    [ -z "${GITHUB_ENV:-}" ] || { printf 'GITHUB_RATE_REFUSAL_MARKS_LOST=%s\n' "$n" >> "$GITHUB_ENV"; } 2> /dev/null || :
    return 1
  fi
}

# _gh_read_unread_token: says, for the job's refusal receipt, that a failed command's answer, or
# the rate_limit route's, is unknown (_gh_read_unread), as one line:
#   github-rate-refusal lost=unread answer=<n>
# on stderr and, in a job, in $RUNNER_TEMP/github-rate-refusals.lost. A lost receipt makes the
# collector read the job's log. Its hourly report keeps the records in job_log_scans, counts them
# in job_log_scan_refusals and counts the incomplete scan in job_log_scans_unavailable, so the
# hour's observed_result is UNKNOWN unless a refusal was observed. answer= gives the number the
# mark would have had. If the loss file write fails, GITHUB_RATE_REFUSAL_MARKS_LOST in $GITHUB_ENV
# carries the loss. If both writes fail, this returns 1 so gh_wait_reset fails the step.
_gh_read_unread_token() {
  local marks n=1 kept line
  line="github-rate-refusal lost=unread"
  if [ -z "${RUNNER_TEMP:-}" ]; then
    printf '%s\n' "$line" >&2
    return 0
  fi
  marks=$RUNNER_TEMP/github-rate-refusals
  if [ -f "$marks" ] && kept=$(wc -l < "$marks" 2> /dev/null) && [[ ${kept//[[:space:]]/} =~ ^[0-9]+$ ]]; then
    n=$((${kept//[[:space:]]/} + 1))
  fi
  line="$line answer=$n"
  printf '%s\n' "$line" >&2
  if { printf '%s\n' "$line" >> "$marks.lost"; } 2> /dev/null; then return 0; fi
  if [ -n "${GITHUB_ENV:-}" ] && { printf 'GITHUB_RATE_REFUSAL_MARKS_LOST=%s\n' "$n" >> "$GITHUB_ENV"; } 2> /dev/null; then
    return 0
  fi
  return 1
}

# _gh_read_rate_mark <dir>: GET /rate_limit's own answer, kept where gh_wait_reset asked the route
# (<dir>/rate_limit, _gh_read_reset), read as any failed run's unread answer: marked under the
# class the one rule gives it where GitHub refused it (_gh_read_class: gh's own line, its status
# and words, and the body gh printed; gh-read.sh reads no header of it), or its loss token written
# where whether GitHub refused it is unknown (_gh_read_unread). The kept answer is then removed, so
# a later read starts with none. Returns 1 where the mark or the token cannot be kept, as for any.
_gh_read_rate_mark() {
  local rate=$1/rate_limit status class failed=0
  [ -f "$rate/status" ] || return 0
  status=$(< "$rate/status")
  class=$(_gh_read_class "$status" "$rate")
  if [ -n "$class" ]; then
    _gh_read_mark "$class" "$rate" || failed=1
  elif _gh_read_unread "$status" "$rate"; then
    _gh_read_unread_token || failed=1
  fi
  rm -rf "$rate"
  return "$failed"
}

# _gh_read_said <err>: the line of gh's words for a refused answer that shows why (its status, a
# limit's words, a documented message), else its first line that is not blank, with no carriage
# return; nothing where gh wrote nothing.
_gh_read_said() {
  local said
  said=$(grep -m 1 -E '\(HTTP [0-9]{3}\)|rate limit|abuse detection|Too Many Requests|RATE_LIMITED|Forbidden|Resource not accessible|Must have admin rights' "$1" 2> /dev/null) ||
    said=$(grep -m 1 -E '[^[:space:]]' "$1" 2> /dev/null) || said=''
  printf '%s' "${said%$'\r'}"
}

# Every status is taken with `|| status=$?` and every test sits in an `if`, so a caller under
# `set -e` (and inherit_errexit) reaches the decision below rather than leaving at the first
# refused run.
gh_wait_reset() {
  local into='' once='' dir status=0 kind again class lost='' reset=0 seconds until wake now pause limit deadline why failure=''
  while :; do
    case ${1:-} in
      --once)
        once=yes
        shift
        ;;
      --stderr)
        into=$2
        shift 2
        ;;
      *) break ;;
    esac
  done
  dir=$(mktemp -d) || return 1
  _gh_read_shim "$dir"
  _gh_read_run "$dir" "$@" || status=$?
  _gh_read_note "$dir" || :
  # What to wait for (kind) and the refusal's class (the mark) are read apart: a refusal the reader
  # counts may name no wait (a 403 whose words alone tell it), and a wait follows GitHub's own
  # order (retry-after first) where the class follows the reader's (remaining 0 first). --once
  # reads no kind: it asks the rate_limit route nothing and waits for nothing.
  [ -n "$once" ] || kind=$(_gh_read_refusal "$status" "$dir")
  class=$(_gh_read_class "$status" "$dir" "$kind")
  if [ -n "$class" ]; then
    _gh_read_mark "$class" "$dir" || lost=yes
  elif _gh_read_unread "$status" "$dir" "$kind"; then
    _gh_read_unread_token || lost=yes
  fi
  # The rate_limit route's answer, where _gh_read_refusal asked it, came after the command's.
  _gh_read_rate_mark "$dir" || lost=yes
  if [ -n "$kind" ]; then
    case $kind in
      budget)
        if ! reset=$(_gh_read_reset "$dir/rate_limit" 2> "$dir/probe"); then
          failure="GitHub refused this call for its API rate limit, and its rate_limit route did not say when the budget resets ($(head -n 1 "$dir/probe"))"
          reset=0
        fi
        _gh_read_rate_mark "$dir" || lost=yes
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
      _gh_read_run "$dir" "$@" || status=$?
      _gh_read_note "$dir" || :
      again=$(_gh_read_refusal "$status" "$dir")
      # The refused second run is an answer of its own, and is marked as one.
      class=$(_gh_read_class "$status" "$dir" "$again")
      if [ -n "$class" ]; then
        _gh_read_mark "$class" "$dir" || lost=yes
      elif _gh_read_unread "$status" "$dir" "$again"; then
        _gh_read_unread_token || lost=yes
      fi
      _gh_read_rate_mark "$dir" || lost=yes
      if [ -n "$again" ]; then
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
  if [ -n "$lost" ]; then
    # The step fails, so the reader downloads the job's log, which holds the copy and the loss.
    echo "::error::GitHub refused a call for its rate limit, or a call failed on an answer gh-read.sh could not read, and the mark of it could not be kept in $RUNNER_TEMP/github-rate-refusals for the job's refusal receipt; the job fails so that Dispatch's job-log reader reads its log" >&2
    status=74
  fi
  rm -rf "$dir"
  return "$status"
}

gh_read() {
  local attempt output status permanent
  permanent=$(mktemp) || return 1
  for attempt in 1 2 3; do
    if output=$(GH_READ_PERMANENT=$permanent gh_wait_reset "$@"); then
      printf '%s' "$output"
      status=0
      break
    else
      status=$?
    fi
    if [ -s "$permanent" ]; then
      status=77
      break
    fi
    # A mark that could not be kept fails the step as it is: another attempt would only ask again.
    [ "$status" -ne 74 ] || break
    [ "$status" -eq 75 ] || status=1
    # Past a limit, later attempts meet the same refusal. Without a deadline the old ladder
    # still retries: one of those attempts may follow a short reset.
    if [ "$status" -eq 75 ] && _gh_read_deadline > /dev/null; then
      break
    fi
    [ "$attempt" -eq 3 ] || sleep $((attempt * ${GH_RETRY_SECONDS:-10}))
  done
  rm -f "$permanent"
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
  printf '#!/usr/bin/env bash\n_GH_READ_SHIM=yes\nsource %q && _gh_read_gh %q "$@"\n' "$_GH_READ_SOURCE" "$1/answer" > "$1/bin/gh"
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
# answer file gets an answer (_gh_read_answer), or `unread <budget>...`, the budgets the command
# can spend (_gh_read_budgets), where no answer can be read. Standalone gh_wait_reset traces
# single-request api calls only. With GH_READ_PERMANENT active, api and run-list calls are
# traced, including pagination. The permanent classifier sees parsed response evidence, while
# paginated/run-list and multi-request rate decisions retain the original unread representation.
# An untraced gh clears the marker, so an unclassified last gh leaves the answer unknown.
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
  local answer=$1 status=0 arg traced='' opaque='' classify='' trace pid='' pending='' stdin='' budgets parsed=0
  shift
  PATH=${PATH#"${answer%/answer}/bin:"}
  budgets=$(_gh_read_budgets "$@")
  if [ "${1:-}" = api ]; then
    traced=yes
    for arg in "$@"; do
      case $arg in --paginate | --paginate=*) opaque=yes ;; esac
    done
  elif [ "${1:-} ${2:-}" = "run list" ] && [ -n "${GH_READ_PERMANENT:-}" ]; then
    traced=yes
    opaque=yes
  fi
  if [ -z "$traced" ] || { [ -n "$opaque" ] && [ -z "${GH_READ_PERMANENT:-}" ]; } ||
    ! trace=$(mktemp "$answer.trace.XXXXXX"); then
    echo "unread $budgets" > "$answer"
    [ -z "${GH_READ_PERMANENT:-}" ] || : > "$GH_READ_PERMANENT"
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
  if [ "$status" -ne 0 ] && [ -n "${GH_READ_PERMANENT:-}" ]; then
    classify=yes
  fi
  _gh_read_answer "$trace" "$answer" "$budgets" "$classify" >&2 || parsed=$?
  if [ "$parsed" -eq 3 ] && [ -n "$classify" ]; then
    _gh_read_json_pages "$trace" "$answer" "$budgets"
  fi
  _gh_read_permanent "$answer" "$trace" "$status"
  if [ -n "$opaque" ] || [ "$parsed" -eq 3 ]; then
    echo "unread $budgets" > "$answer"
  fi
  _gh_read_observe "$answer"
  rm -f "$trace" "$answer.body" "$answer.evidence"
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
# body to <answer>.body. Python 3.9 or later is required.
# Earlier bodies must have the SDK formatter boundary.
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
PY
}

# Each completed gh clears the command-scoped marker once, and only that failed gh can
# then set it.
# Without an SDK trace, the fallback accepts gh's own plain/run-list first line for an unread
# 401/404/410, but an unread 403 stays unknown and does not exclude a secondary limit.
_gh_read_permanent() {
  local into=${GH_READ_PERMANENT:-} code url first
  [ -n "$into" ] || return 0
  : > "$into"
  [ "$3" -ne 0 ] || return 0
  code=$(sed -n 1p "$1")
  url=$(sed -n 2p "$1")
  case $code in
    401 | 404 | 410) ;;
    403)
      [ -s "$1.evidence" ] || return 0
      # A missing response message is unknown. SDK omission notes and a bare HTTP 403
      # diagnostic do not establish that the response excluded a headerless secondary limit.
      grep -qE '^gh: .+ \(HTTP 403\)$|^(failed to get runs: )?HTTP 403: .+ ' \
        "$1.evidence" || return 0
      [ -z "$(_gh_read_limit "$1")" ] || return 0
      if grep -qiE 'secondary rate limit|rate limit exceeded' "$1.evidence"; then return 0; fi
      ;;
    200)
      [[ $url =~ ^https?://[^/]+(/api)?/graphql$ ]] || return 0
      jq -e '.errors | type == "array" and length > 0 and all(.[]; .type == "NOT_FOUND")' \
        "$1.body" > /dev/null 2>&1 || return 0
      ;;
    unread\ *)
      if grep -q '^\* Request at ' "$2"; then return 0; fi
      first=$(head -n 1 "$1.evidence" 2> /dev/null) || first=''
      [[ $first =~ ^(failed\ to\ get\ runs:\ )?HTTP\ (401|404|410):\  ]] || return 0
      ;;
    *) return 0 ;;
  esac
  printf 'permanent\n' > "$into"
}

# _gh_read_refusal <status> <dir>: what a failed run's answer (<dir>/answer) asks the helper to
# wait for, by its status and headers (the header above): `secondary <seconds>` for a 403 or a
# 429, or a 200 from GraphQL (the path /graphql, or GitHub Enterprise Server's /api/graphql; a REST
# route such as repos/o/graphql only ends in it), with a retry-after in seconds; `budget` for one
# with x-ratelimit-remaining: 0; nothing for any other answer (a REST 200 that spent the last unit
# before gh failed on its own, say), or where no gh ran by name (an empty answer). A 403 whose own
# message is a documented answer other than a rate limit is waited for by its headers as any 403
# is: _gh_read_class leaves it unmarked. A 422, or a Retry-After given as a date, asks for no wait:
# _gh_read_class marks it for the job's receipt, and the helper sends no second call for it. An
# unread answer is decided by GitHub's rate_limit route: `budget <reset>` when it shows a budget the
# command spends at 0, nothing when it shows none or does not answer. It is asked only when the
# command exited 1, which is how gh exits on an answer it refuses: a command its caller's timeout
# ended (124) or a signal killed was answered nothing, and the read would add its 30 s bound to
# every such attempt of an outage that holds connections open. The route's own answer is kept in
# <dir>/rate_limit (_gh_read_reset) for gh_wait_reset to mark (_gh_read_rate_mark): this function
# runs in a command substitution, whose marks the caller could not tell were kept.
_gh_read_refusal() {
  local code url path reset
  [ "$1" -ne 0 ] || return 0
  [ ! -s "${GH_READ_PERMANENT:-/dev/null}" ] || return 0
  code=$(sed -n 1p "$2/answer")
  url=$(sed -n 2p "$2/answer")
  path=${url#*://}
  path=/${path#*/}
  path=${path%%\?*}
  case $code in
    unread\ *)
      # The budgets are words, unquoted on purpose.
      # shellcheck disable=SC2086
      if [ "$1" -eq 1 ] && reset=$(_gh_read_reset "$2/rate_limit" ${code#unread } 2> /dev/null) && [ "$reset" -gt 0 ]; then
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

# The words of a refused answer, as Dispatch's job-log reader reads them (table.go): GitHub's six
# documented answers other than a rate limit (githubrate's permissionMessages), a secondary limit's
# words (a 422's "was submitted too quickly", GitHub's content creation limit, among them), the
# limit's sentence ("API rate limit exceeded", or GraphQL's "API rate limit already exceeded"; "API
# rate limit" alone names none), and GraphQL's error type RATE_LIMITED as its JSON and gh print it.
_GH_READ_PERMISSION='Resource not accessible by (integration|personal access token)|Must have admin rights|Resource protected by organization SAML enforcement|Although you appear to have the correct authorization credentials|This installation has been suspended'
_GH_READ_SECONDARY='exceeded a secondary rate limit|triggered an abuse detection mechanism|SecondaryRateLimit|was submitted too quickly'
_GH_READ_PRIMARY='API rate limit (already )?exceeded'
_GH_READ_RATE_LIMITED='"type":[[:space:]]*"RATE_LIMITED"|\(RATE_LIMITED\)'

# _gh_read_class <status> <dir> <kind>: the class of a failed run's refused answer, by the one rule
# of Dispatch's job-log reader (packages/envoy/internal/dispatch/joblogrefusals/table.go, decide;
# its testdata/refusal-cases.tsv is this function's table, column producer_class), as githubrate's
# ruleKind reads an answer, from its status and headers, gh's words for it (<dir>/err) and the
# answer gh printed (<dir>/out), in this order:
#   1. a documented answer other than a rate limit as a 403's own message is no refusal where its
#      answer names no limit (_gh_read_names_limit), whatever its headers (_gh_read_own_permission);
#      a GraphQL answer has no message of its own: gh's words for it are its errors' messages, of
#      which a permission entry decides nothing;
#   2. a 429 or a 403 is a refusal; a 422 only with x-ratelimit-remaining: 0, a retry-after or a
#      limit's words; a GraphQL 200 only where its errors name a limit; any other status never;
#   3. x-ratelimit-remaining: 0 is primary;
#   4. a retry-after is secondary;
#   5. a secondary limit's words are secondary, the limit's sentence primary;
#   6. any other refusal (a 403, a 429, a RATE_LIMITED error) is unclassified: a refusal whose
#      class the answer does not tell, never none.
# Nothing means no refusal. An unread answer is primary where the rate_limit route showed the budget
# the command spends at 0 (<kind> `budget <reset>`); else gh's own line of the failed answer (a
# paginated read's failed page) gives its status and message (_gh_read_said_status), which the rule
# reads with no headers, and a line with no status is a refusal where its words name a limit (a
# GraphQL answer's errors, as gh api prints them). _gh_read_unread names an answer none of this
# tells, a 422 whose words name no limit among them.
_gh_read_class() {
  local code url path refusal=''
  [ "$1" -ne 0 ] || return 0
  [ ! -s "${GH_READ_PERMANENT:-/dev/null}" ] || return 0
  code=$(sed -n 1p "$2/answer")
  case $code in
    unread\ *)
      case ${3:-} in
        budget*)
          echo primary
          return 0
          ;;
      esac
      if ! code=$(_gh_read_said_status "$2"); then
        _gh_read_names_limit "$2" || return 0
        code=said
      fi
      ;;
  esac
  case $code in
    said) refusal=yes ;;
    403) if ! _gh_read_own_permission "$2" || _gh_read_names_limit "$2"; then refusal=yes; fi ;;
    429) refusal=yes ;;
    422)
      if [ "$(_gh_read_header x-ratelimit-remaining "$2/answer")" = 0 ] || _gh_read_retry_after "$2/answer" > /dev/null ||
        grep -qE "$_GH_READ_SECONDARY|$_GH_READ_PRIMARY" "$2/err" "$2/out" 2> /dev/null; then
        refusal=yes
      fi
      ;;
    200)
      url=$(sed -n 2p "$2/answer")
      path=${url#*://}
      path=/${path#*/}
      path=${path%%\?*}
      [ "$path" = /graphql ] || [ "$path" = /api/graphql ] || return 0
      if _gh_read_names_limit "$2"; then refusal=yes; fi
      ;;
    *) return 0 ;;
  esac
  if [ -z "$refusal" ]; then
    return 0
  elif [ "$(_gh_read_header x-ratelimit-remaining "$2/answer")" = 0 ]; then
    echo primary
  elif _gh_read_retry_after "$2/answer" > /dev/null; then
    echo secondary
  elif grep -qE "$_GH_READ_SECONDARY" "$2/err" "$2/out" 2> /dev/null; then
    echo secondary
  elif grep -qE "$_GH_READ_PRIMARY" "$2/err" "$2/out" 2> /dev/null; then
    echo primary
  else
    echo unclassified
  fi
}

# _gh_read_names_limit <dir>: whether gh's words for a failed run's answer or the answer gh printed
# (<dir>/err, <dir>/out) name a rate limit: a limit's words or GraphQL's RATE_LIMITED error, as
# githubrate's rule reads an answer's messages (body.said).
_gh_read_names_limit() {
  grep -qE "$_GH_READ_SECONDARY|$_GH_READ_PRIMARY|$_GH_READ_RATE_LIMITED" "$1/err" "$1/out" 2> /dev/null
}

# _gh_read_said_status <dir>: the status gh's own line of a failed answer (<dir>/err) names: gh api's
# "gh: <message> (HTTP nnn)" or "gh: HTTP nnn", gh's other commands' "HTTP nnn: <message> (<url>)",
# after any words of the command's own ("failed to get runs: "). It fails where no line names one:
# gh met no answer, or printed a GraphQL answer's errors, which gh prints with no status.
_gh_read_said_status() {
  local said
  said=$(grep -m 1 -oE '\(HTTP [0-9]{3}\)|^gh: HTTP [0-9]{3}|(^|: )HTTP [0-9]{3}: ' "$1/err" 2> /dev/null) || return 1
  [[ $said =~ ([0-9]{3}) ]] || return 1
  echo "${BASH_REMATCH[1]}"
}

# _gh_read_unread <status> <dir> <kind>: whether a failed command's answer is unknown to the job's
# refusal receipt: gh failed (status 1) on an answer gh-read.sh read none of (unread), that no
# permanent refusal explains, the rate_limit route showed no budget the command spends at 0 (no
# kind), and _gh_read_class gave it no class from gh's own line: a line that names neither a status
# nor a limit (gh met no answer, or printed it in a form this helper does not read), or one that
# names a 422 and no limit. A 422 is a refusal by x-ratelimit-remaining: 0 or a retry-after as well
# as by a limit's words (the reader's table, the 422 rows), and gh prints neither header: whether
# GitHub refused it is unknown.
_gh_read_unread() {
  [ "$1" -eq 1 ] || return 1
  [ ! -s "${GH_READ_PERMANENT:-/dev/null}" ] || return 1
  case $(sed -n 1p "$2/answer") in
    unread\ *) ;;
    *) return 1 ;;
  esac
  [ -z "${3:-}" ] || return 1
  ! _gh_read_names_limit "$2" || return 1
  case $(_gh_read_said_status "$2") in
    '' | 422) ;;
    *) return 1 ;;
  esac
}

# _gh_read_own_permission <dir>: whether gh's words for a failed run's answer (<dir>/err) are the
# answer's own message and one of the six documented answers other than a rate limit. gh prints an
# answer's own message as "gh: <message> (HTTP nnn)" (gh api) or "HTTP nnn: <message> (<url>)" (its
# other commands), and a GraphQL answer's errors, which are no message of the answer's, as "gh: "
# and the first error's message with no status, one message a line after it (gh api; cli/cli
# pkg/cmd/api, parseErrorResponse), or as "GraphQL: " and the messages (its other commands). The
# reader reads a log the same way (joblogrefusals/scan.go, ghEntries).
_gh_read_own_permission() {
  awk '{ sub(/\r$/, "") }
    /^GraphQL: / || /^gh: / && !/ \(HTTP [0-9][0-9][0-9]\)$/ && !/^gh: HTTP [0-9][0-9][0-9]$/ { entries = 1 }
    END { exit entries }' "$1/err" 2> /dev/null || return 1
  grep -qE "$_GH_READ_PERMISSION" "$1/err" 2> /dev/null
}

# Header-only calculation shared by rate recovery and permanent classification. No network. A
# Retry-After given as a date asks for no wait here; _gh_read_class still reads it.
_gh_read_limit() {
  local retry
  retry=$(_gh_read_header retry-after "$1")
  if [[ $retry =~ ^[0-9]+$ ]]; then
    echo "secondary $retry"
  elif [ "$(_gh_read_header x-ratelimit-remaining "$1")" = 0 ]; then
    echo budget
  fi
}

# _gh_read_retry_after <answer>: whether the answer has a Retry-After, given as seconds or as an
# HTTP date (RFC 9110's IMF-fixdate, "Mon, 28 Dec 2026 03:01:00 GMT"). The reader reads both as
# rule 4's Retry-After (table.go, retryAfterHeader).
_gh_read_retry_after() {
  local retry
  retry=$(_gh_read_header retry-after "$1")
  [[ $retry =~ ^[0-9]+$ ]] ||
    [[ $retry =~ ^(Mon|Tue|Wed|Thu|Fri|Sat|Sun),\ [0-9]{2}\ (Jan|Feb|Mar|Apr|May|Jun|Jul|Aug|Sep|Oct|Nov|Dec)\ [0-9]{4}\ [0-9]{2}:[0-9]{2}:[0-9]{2}\ GMT$ ]]
}

# _gh_read_header <name> <answer>: the value of the last header <name> of the answer, the rest of
# its line after the first colon, whole (an X-GitHub-Request-Id holds colons).
_gh_read_header() {
  local value
  value=$(awk -v name="$1" 'NR > 2 && (i = index($0, ":")) > 0 && tolower(substr($0, 1, i - 1)) == name {
    value = substr($0, i + 1); sub(/^ +/, "", value) } END { print value }' "$2")
  echo "${value%$'\r'}"
}

# _gh_read_reset <answer directory> [<budget>...]: prints the latest reset (epoch seconds) of the
# named budgets (core and graphql when none is named) that GET /rate_limit reports at 0, or 0 when
# none is. Fails with gh's words on stderr when the route does not answer, bounded like every read
# the ladder makes. The route's answer is one more answer the job met, so this read keeps it in the
# answer directory as a run's own is kept, for _gh_read_rate_mark to read by the one rule: the
# status gh ended on (status), gh's words for it (err), what gh printed (out: on a failed answer,
# its body, which gh api prints in place of the --jq filter's output) and `unread core` (answer):
# gh prints no header of it here.
_gh_read_reset() {
  local dir=$1 reset budget picks='' status=0
  shift
  [ "$#" -gt 0 ] || set -- core graphql
  for budget in "$@"; do
    picks+="${picks:+, }.resources.$budget"
  done
  mkdir -p "$dir" || return 1
  echo 'unread core' > "$dir/answer"
  reset=$(timeout 30 gh api rate_limit \
    --jq "[$picks | select(. != null and .remaining == 0) | .reset] | max // 0" 2> "$dir/err") ||
    status=$?
  printf '%s\n' "$reset" > "$dir/out"
  echo "$status" > "$dir/status"
  if [ "$status" -ne 0 ]; then
    cat "$dir/err" >&2
    return 1
  fi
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

# _gh_read_observe <answer file>: in the helper's gh, once the answer is decided. An answer read
# as one status and its headers, with the five rate headers whole, adds a line to rate beside the
# answer file: its time (Date, else this host's clock), its budget, its resource, limit,
# remaining, used and reset, and the threshold in force (the header).
_gh_read_observe() {
  local answer=$1 code='' line name value limit='' remaining='' used='' reset='' resource=''
  local date='' at='' percent=${GH_READ_WARN_PERCENT:-}
  [ -s "$answer" ] || return 0
  {
    IFS= read -r code
    IFS= read -r line
    while IFS= read -r line; do
      name=${line%%:*}
      value=${line#*:}
      value=${value%$'\r'}
      value=${value#"${value%%[! ]*}"}
      case ${name,,} in
        x-ratelimit-limit) limit=$value ;;
        x-ratelimit-remaining) remaining=$value ;;
        x-ratelimit-used) used=$value ;;
        x-ratelimit-reset) reset=$value ;;
        x-ratelimit-resource) resource=$value ;;
        date) date=$value ;;
      esac
    done
  } < "$answer" || return 0
  [[ $code =~ ^[0-9]{3}$ && $limit =~ ^[1-9][0-9]{0,8}$ && $remaining =~ ^(0|[1-9][0-9]{0,8})$ &&
    $used =~ ^(0|[1-9][0-9]{0,8})$ && $reset =~ ^[1-9][0-9]{0,11}$ && $resource =~ ^[A-Za-z0-9_]+$ ]] ||
    return 0
  if [ -z "$date" ] || ! at=$(date -u -d "$date" +%s 2> /dev/null) || ! [[ $at =~ ^[0-9]+$ ]]; then
    at=$(date +%s)
  fi
  while [[ $percent == 0?* ]]; do percent=${percent#0}; done
  if ! [[ $percent =~ ^[0-9]+$ ]]; then
    percent=20
  elif [ "${#percent}" -gt 3 ] || [ "$percent" -gt 100 ]; then
    percent=100
  elif [ "$percent" -lt 20 ]; then
    percent=20
  fi
  printf '%s %s %s %s %s %s %s %s\n' "$at" "$(_gh_read_budget)" "$resource" "$limit" "$remaining" \
    "$used" "$reset" "$(((limit * percent + 99) / 100))" >> "${answer%/answer}/rate"
}

# _gh_read_budget: the budget this gh's token spends, as the header names it. xtrace is off here,
# so no trace prints a token.
_gh_read_budget() {
  local -
  set +x
  local token=${GH_TOKEN:-${GITHUB_TOKEN:-}}
  if [ -n "${GH_READ_APP_INSTALLATION:-}${GH_READ_APP_TOKEN:-}" ]; then
    if [ -n "$token" ] && [ "$token" = "${GH_READ_APP_TOKEN:-}" ] &&
      [[ ${GH_READ_APP_INSTALLATION:-} =~ ^[0-9]+$ ]]; then
      echo "app-installation-$GH_READ_APP_INSTALLATION"
    else
      echo UNKNOWN
    fi
  elif [ -n "$token" ] && [ "${GITHUB_ACTIONS:-}" = true ]; then
    echo actions-token
  else
    echo UNKNOWN
  fi
}

# _gh_read_note <dir>: after each run of a command: adds the answers its gh calls kept (<dir>/rate)
# to the script run's, and warns for each below its threshold, once per budget, resource and reset
# in the job. A mark that cannot be made never silences a warning: only one that exists does.
_gh_read_note() {
  local rate=$1/rate marks mark at budget resource limit remaining used reset threshold
  [ -s "$rate" ] || return 0
  [ -z "${_GH_READ_RUN:-}" ] || cat "$rate" 2> /dev/null >> "$_GH_READ_RUN/answers"
  marks=${RUNNER_TEMP:+$RUNNER_TEMP/gh-read-warned}
  marks=${marks:-${_GH_READ_RUN:+$_GH_READ_RUN/warned}}
  [ -z "$marks" ] || mkdir -p "$marks" 2> /dev/null
  while read -r at budget resource limit remaining used reset threshold; do
    [ "$remaining" -lt "$threshold" ] || continue
    mark=$marks/$budget.$resource.$reset
    if [ -n "$marks" ] && ! mkdir "$mark" 2> /dev/null && [ -d "$mark" ]; then
      continue
    fi
    printf 'gh-read.sh: rate warning: budget=%s resource=%s remaining=%s limit=%s used=%s threshold=%s reset=%s at=%s\n' \
      "$budget" "$resource" "$remaining" "$limit" "$used" "$threshold" "$(_gh_read_utc "$reset")" \
      "$(_gh_read_utc "$at")" >&"${_GH_READ_LOG:-2}"
  done < "$rate"
  rm -f "$rate"
}

# _gh_read_report: the script run's EXIT trap (the header): its report, once, from its own shell
# alone. Returns the $? it was called with, for the caller's EXIT command after it.
_gh_read_report() {
  local status=$?
  if [ "$BASHPID" = "${_GH_READ_OWNER:-}" ] && [ -z "${_GH_READ_REPORTED:-}" ]; then
    _GH_READ_REPORTED=yes
    _gh_read_report_lines || :
  fi
  return "$status"
}

_gh_read_report_lines() {
  local run=${_GH_READ_RUN:-} hour budget resource remaining limit used threshold reset at
  [ -n "$run" ] || return 0
  if [ -s "$run/answers" ]; then
    # The first answer of the lowest Remaining in each budget, resource and hour.
    while read -r hour budget resource remaining limit used threshold reset at; do
      printf 'gh-read.sh: rate report: budget=%s resource=%s hour=%s lowest_remaining=%s limit=%s used=%s threshold=%s reset=%s at=%s\n' \
        "$budget" "$resource" "$(date -u -d "@$hour" +%Y-%m-%dT%H:00Z)" "$remaining" "$limit" "$used" \
        "$threshold" "$(_gh_read_utc "$reset")" "$(_gh_read_utc "$at")" >&"${_GH_READ_LOG:-2}"
    done < <(awk '{
        hour = int($1 / 3600) * 3600
        key = $2 " " $3 " " hour
        if (!(key in low) || $5 + 0 < low[key]) {
          low[key] = $5 + 0
          row[key] = hour " " $2 " " $3 " " $5 " " $4 " " $6 " " $8 " " $7 " " $1
        }
      }
      END { for (key in row) print row[key] }' "$run/answers" | LC_ALL=C sort -k1,1n -k2,2 -k3,3)
  fi
  rm -rf "$run"
}

# _gh_read_exit <action>: this shell's EXIT trap: the report, then <action> (none when empty) with
# the $? the shell exits with. The condition keeps errexit off the report's status, and each branch
# starts with that status as $?.
_gh_read_exit() {
  if [ -z "$1" ]; then
    builtin trap -- '_gh_read_report || :' EXIT
  else
    builtin trap -- "if _gh_read_report; then
$1
else
$1
fi" EXIT
  fi
}

# _gh_read_held <trap -p output>: sets _GH_READ_ACTION to the EXIT command that output sets, with
# a trap _gh_read_exit set taken back to the command it wrapped, so that a trap saved with
# `trap -p` and set again is wrapped once.
_gh_read_held() {
  local -a words=()
  local head=$'if _gh_read_report; then\n' mid=$'\nelse\n' tail=$'\nfi' action='' inner size
  # trap -p quotes its output to be read back as shell words: `trap -- '<command>' EXIT`.
  [ -z "$1" ] || eval "words=($1)"
  [ "${#words[@]}" -lt 3 ] || action=${words[2]}
  size=$(((${#action} - ${#head} - ${#mid} - ${#tail}) / 2))
  if [ "$action" = '_gh_read_report || :' ]; then
    action=''
  elif [ "$size" -ge 0 ]; then
    inner=${action:${#head}:size}
    [ "$head$inner$mid$inner$tail" != "$action" ] || action=$inner
  fi
  _GH_READ_ACTION=$action
}

# The trap callers set. The builtin reads their words, whatever their form; then, in the script
# run's own shell, the EXIT command they leave gets the report put back in front of it (the header
# says why). A trap already wrapped is wrapped again the same, so the call changes nothing more.
trap() {
  local status=0 held
  # shellcheck disable=SC2064 # the caller's own words, passed on as they came
  builtin trap "$@" || status=$?
  if [ "$BASHPID" = "${_GH_READ_OWNER:-}" ] && [ -z "${_GH_READ_REPORTED:-}" ]; then
    held=$(builtin trap -p EXIT)
    _gh_read_held "$held"
    _gh_read_exit "$_GH_READ_ACTION"
  fi
  return "$status"
}

# _gh_read_begin: makes this shell the script run: its answers' directory, the stderr its lines go
# to, and its EXIT trap, set around the EXIT command this shell already holds. A subshell prints
# its parent's traps, which it does not run, until it changes a trap of its own, so a subshell
# first resets a signal that no trap names: that changes no handler, and what still prints is its
# own. With no such signal left, it keeps none.
_gh_read_begin() {
  local held all probe='' sig
  _GH_READ_OWNER=$BASHPID _GH_READ_SHELL=$$ _GH_READ_REPORTED='' _GH_READ_LOG=''
  _GH_READ_RUN=$(mktemp -d "${RUNNER_TEMP:-${TMPDIR:-/tmp}}/gh-read-run.XXXXXX" 2> /dev/null) ||
    _GH_READ_RUN=''
  exec {_GH_READ_LOG}>&2 || _GH_READ_LOG=''
  held=$(builtin trap -p EXIT)
  if [ -n "$held" ] && [ "$BASHPID" != "$$" ]; then
    all=$'\n'$(builtin trap -p)$'\n'
    for sig in USR2 USR1 SYS; do
      [[ $all == *" SIG$sig"$'\n'* ]] || { probe=$sig; break; }
    done
    if [ -n "$probe" ]; then
      builtin trap - "$probe"
      [ "$(builtin trap -p EXIT)" = "$held" ] || held=''
    else
      held=''
    fi
  fi
  _gh_read_held "$held"
  _gh_read_exit "$_GH_READ_ACTION"
}

if [ -z "${_GH_READ_SHIM:-}" ] && { [ -z "${_GH_READ_OWNER:-}" ] || [ "${_GH_READ_SHELL:-}" != "$$" ]; }; then
  _gh_read_begin
fi
