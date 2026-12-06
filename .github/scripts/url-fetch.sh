#!/usr/bin/env bash
# The one retry ladder this repository's scripts fetch a URL into a file under: ci_tools_curl for
# a request that carries no credential, and ci_tools__curl_held, the same ladder less `-L`, for
# one that carries a credential. It is a file of its own so that a fix to the ladder lands once,
# and three files source it rather than write a ladder of their own:
#
#   .github/scripts/ci-tools.sh                         at load, so every fetch of a tool
#                                                       .github/ci-tools.yaml names, and every
#                                                       script that sources ci-tools.sh for
#                                                       ci_tools_curl, takes this ladder.
#   .github/scripts/release-push.sh                     in leak_engine_fetch, for the archive of
#                                                       the leak guard's engine.
#   .github/scripts/dispatch-browser-fetch-artifact.sh  in fetch_list, for the run's artifact
#                                                       list, a request that carries the run's
#                                                       token.
#
# THIS FILE IS SOURCED, NEVER EXECUTED. It defines these two functions and nothing else: it sets
# no variable, reads nothing and fetches nothing at load, and it is not executable (0644). It
# carries no `set -euo pipefail`, because that would change the shell of the caller that sourced
# it; each function is safe under a caller that has errexit, nounset and pipefail on, as a GitHub
# `run:` step does, and under one that has none of them.
#
#   source "$(dirname -- "${BASH_SOURCE[0]}")/url-fetch.sh"
#   ci_tools_curl "$archive" 60 "$url"

# ci_tools_curl <file> <max_time> <url> [curl argument…]: the one fetch
# .github/scripts/ci-tools.sh makes of a request that carries no credential, the one
# .github/scripts/mirror-ci-tools.sh makes for the asset it copies, so the bytes a copy is filled
# with are fetched under the ladder an install reads them under, and the one
# .github/scripts/release-push.sh makes for the leak engine's archive. A request that carries one
# goes through ci_tools__curl_held below, this same ladder less `-L`.
#
# No `--fail`: with `--fail --retry-all-errors`, curl repeats a 404 or a 403 too. Without `--fail`,
# `--retry 7 --retry-all-errors --retry-max-time 120` makes curl try again after a drop, a timeout,
# a 408, a 429 or a 500/502/503/504 within the 2-minute window (outlasting a 60-s outage), while a
# 404 or a 403 makes one request and ends with its status in `-w`. After curl ends:
#   * 2xx is success (and 3xx in held mode, which follows no redirect and prints `<code> <url>`).
#   * Any other 5xx (501, 505, ...), which curl does not repeat once it has the whole answer, is
#     tried again here with waits of 5, 10, 20, 40 s while the same 120-s window lasts.
#   * Any other status (4xx other than 408/429, or a 5xx/408/429 once the window is spent) removes
#     what curl wrote, prints the line curl's `--fail` prints for that status, as in
#     `curl: (22) The requested URL returned error: 404`, and returns 22, curl's own status for an
#     HTTP error, so every caller keeps its handling.
#   * Exit 23 (local write error) or any other non-zero exit of curl returns that status as it is.
#
# `--max-time` bounds one attempt, and `--retry-max-time` bounds when curl may still decide on a
# new attempt, not when that attempt ends: against a source that refused at once, curl 8.14.1
# started its last attempt at about 127 s (`.github/scripts/step-limits.py#LADDER_NEW_ATTEMPTS`),
# and that attempt runs to its `--max-time`.
# The window is 120 s unless the step sets CI_TOOLS_RETRY_WINDOW, a whole number of seconds from
# 30 to 120, which a step whose job's limit leaves no room for the whole window sets shorter
# (`.github/ci-notes/step-limits.md#the-reading`); `.github/scripts/step-limits.py#ladder` sizes
# the step from the same window. Any other value makes no request and returns 2, naming it.
ci_tools_curl() {
  local file=$1 max_time=$2 url=$3
  shift 3
  local held=${ci_tools__held:-} body_in=''
  if [ -n "$held" ]; then
    IFS= read -r -d '' body_in || true
  fi
  local window=${CI_TOOLS_RETRY_WINDOW:-120} waits=(5 10 20 40) retry=0 elapsed=0 wait before
  case $window in
    '' | *[!0-9]* | 0*) window=invalid ;;
  esac
  if [ "$window" = invalid ] || [ "$window" -lt 30 ] || [ "$window" -gt 120 ]; then
    echo "ci-tools: CI_TOOLS_RETRY_WINDOW is '${CI_TOOLS_RETRY_WINDOW-}', and the window a ladder may start a new attempt in is a whole number of seconds from 30 to 120, so no request was made" >&2
    return 2
  fi
  local answer status code
  while :; do
    before=$SECONDS
    status=0
    if [ -n "$held" ]; then
      answer=$(curl -q -sS --retry 7 --retry-all-errors --retry-max-time "$((window - elapsed))" \
        --max-time "$max_time" -w '%{http_code} %{redirect_url}' -o "$file" "$@" "$url" <<<"$body_in") ||
        status=$?
    else
      answer=$(curl -sSL --retry 7 --retry-all-errors --retry-max-time "$((window - elapsed))" \
        --max-time "$max_time" -w '%{http_code}' -o "$file" "$@" "$url") || status=$?
    fi
    elapsed=$((elapsed + SECONDS - before))
    if [ "$status" -ne 0 ]; then
      return "$status"
    fi
    code=${answer%% *}
    case $code in
      2??)
        if [ -n "$held" ]; then
          printf '%s' "$answer"
        fi
        return 0
        ;;
      3??)
        if [ -n "$held" ]; then
          printf '%s' "$answer"
          return 0
        fi
        ;;
      408 | 429 | 500 | 502 | 503 | 504) ;;
      5??)
        wait=${waits[retry]:-${waits[-1]}}
        retry=$((retry + 1))
        if [ $((elapsed + wait)) -lt "$window" ]; then
          rm -f -- "$file"
          sleep "$wait"
          elapsed=$((elapsed + wait))
          continue
        fi
        ;;
    esac
    rm -f -- "$file"
    printf 'curl: (22) The requested URL returned error: %s\n' "$code" >&2
    return 22
  done
}

# ci_tools__curl_held <file> <max_time> <url> [curl argument…]: ci_tools_curl for a request that
# carries a credential: the same ladder less `-L`, so curl follows no redirect and the credential
# reaches the origin <url> names and no origin a `Location` names. curl's own rule drops an
# `Authorization` header and a `-u` password on a redirect to another host, port or scheme, but a
# fetch that leans on it still hands the other origin a request, takes that origin's answer as
# the package's, and is only as safe as the curl a runner has.
# It writes `<status> <redirect address>` on standard output, the address empty where the answer
# is no redirect. A 4xx or 5xx deletes <file> and returns 22, so exit 0 is a 2xx or a 3xx, and a
# 3xx is one answer, which no `--retry` repeats. The caller reads that line: ci-tools.sh's token
# request and dispatch-browser-fetch-artifact.sh's list read refuse a redirect, and ci-tools.sh's
# blob request follows it in a request handed no credential.
# For a `Location` that is a path, curl writes the address against the request's own, and with a
# `-u` credential it writes that user and password into it (curl 8.5.0, measured 2026-11-17), so
# the token request's line can hold the push credential. That is no leak: the token request
# refuses every 3xx and prints the address through ci-tools.sh's ci_tools__redirect_target, which
# keeps its scheme, host and port and drops the user part, and the line goes nowhere else. The
# blob request carries its bearer as a header, which no address holds.
# Its standard input (a curl config or a header) is read once and handed to each attempt.
# `-q` comes first because curl reads ~/.curlrc before its command line and `-q` there is the one
# way to read none: a .curlrc that names `location` or `location-trusted` would make this call
# follow the redirect, and location-trusted would send it the credential.
ci_tools__curl_held() {
  local ci_tools__held=1
  ci_tools_curl "$@"
}
