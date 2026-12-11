#!/usr/bin/env bash
# Sourced by gh-read.test.sh for the composed form's answer, trace and wait cases,
# `gh_wait_reset retry_fetch "<what>" <bound> -- <command>`, and the attempt bound its attempts run
# on; gh-read-response-cases.sh holds that form's page and response cases. Each function below is
# one run of these cases, called where that run falls among the harness's, so the order holds.
# The harness owns work, its stand-in servers, drive helpers and test-lib.sh's counters, and
# LADDER, ladder_slept, sleeps, bare_errors, composed and one_request, which drive and read the
# composed form. These cases read the harness's status, out and err and leave fixture state for
# later cases.
#
# Not executable: the harness sources it after its own set -euo pipefail and test-lib.sh.
# shellcheck disable=SC2034,SC2154 # work, script_dir and results belong to the harness; case variables are shared

# composed_answer_cases: AN ANSWER NO RETRY CHANGES, composed (gh-read.sh's header): a 401, a
# 404, a 410, or a 403 that is no rate limit by its headers or its message ends the ladder at the
# attempt that got it, one request, the failure names the status, and the call returns 77, the
# composed form's result for such an answer; a 403 whose message names a
# secondary rate limit, a 503 that clears and a 503 that lasts keep the ladder. The trace reader's
# and the attempt bound's cases follow. These cases come first among the harness's and run with no
# stand-in Runner.Worker, since none of them meets a limit to wait within.
composed_answer_cases() {
  echo "case: composed, a 404 is one request, the failure names the status, and the call returns 77"
  github never 404
  rm -f "$work/sleeps"
  drive --no-worker -- "$LADDER"'gh_wait_reset retry_fetch "the pull request" 5 -- gh api repos/o/r/pulls/1'
  check "returns the composed form's permanent status" "$(is "$status" 77)"
  check "after one request" "$(is "$(calls /repos/o/r/pulls/1)" 1)"
  check "having slept nothing" "$(is "$(sleeps)" '')"
  check "naming the status in the ladder's ::error::" \
    "$(contains "$err" '^::error::the pull request failed on attempt 1 of 5 with an answer no retry changes (exit 1): GitHub answered HTTP 404 to .*/repos/o/r/pulls/1$')"
  check "and read no rate limit" "$(is "$(calls /rate_limit)" 0)"

  echo "case: composed, a 401 is one request, and the call returns 77"
  github never
  echo '401 Bad credentials' > "$work/state/reply"
  rm -f "$work/sleeps"
  drive --no-worker -- "$LADDER"'gh_wait_reset retry_fetch "the pull request" 5 -- gh api repos/o/r/pulls/1'
  check "returns the composed form's permanent status" "$(is "$status" 77)"
  check "after one request" "$(is "$(calls /repos/o/r/pulls/1)" 1)"
  check "naming the status" "$(contains "$err" 'with an answer no retry changes (exit 1): GitHub answered HTTP 401 to ')"

  echo "case: composed, a 403 whose headers and message name no rate limit is one request, and the call returns 77"
  github never
  echo '403 Resource not accessible by integration' > "$work/state/reply"
  rm -f "$work/sleeps"
  drive --no-worker -- "$LADDER"'gh_wait_reset retry_fetch "the pull request" 5 -- gh api repos/o/r/pulls/1'
  check "returns the composed form's permanent status" "$(is "$status" 77)"
  check "after one request" "$(is "$(calls /repos/o/r/pulls/1)" 1)"
  check "naming the status" \
    "$(contains "$err" 'GitHub answered HTTP 403 to .*/repos/o/r/pulls/1, and neither its headers nor its message name a rate limit$')"

  echo "case: composed, a traced 403 without gh's own (HTTP 403) line keeps the ladder"
  # The same answer as the case above, whose status, headers and body name no rate limit; but the
  # word also needs gh's own `gh: <message> (HTTP 403)` line, and without it the message is not known
  # to name no secondary limit. The gh first on PATH runs the real one and drops that line alone from
  # its stderr, so the request trace reaches the helper whole.
  mkdir -p "$work/no403line-bin"
  {
    printf '#!/usr/bin/env bash\nreal_gh=%q\nwords=%q\n' "$(command -v gh)" "$work/no403line-words"
    cat <<'SH'
status=0
"$real_gh" "$@" 2> "$words" || status=$?
grep -v '^gh: .* (HTTP 403)$' "$words" >&2
exit "$status"
SH
  } > "$work/no403line-bin/gh"
  chmod +x "$work/no403line-bin/gh"
  github never
  echo '403 Resource not accessible by integration' > "$work/state/reply"
  rm -f "$work/sleeps" "$work/attempts"
  drive --no-worker PATH="$work/no403line-bin:$PATH" CI_RETRY_ATTEMPT_LOG="$work/attempts" -- \
    "$LADDER"'gh_wait_reset retry_fetch "the pull request" 5 -- gh api repos/o/r/pulls/1'
  check "the ladder's result after five attempts, five requests and its four waits" \
    "$(is "$status|$(wc -l < "$work/attempts")|$(calls /repos/o/r/pulls/1)|$(sleeps)" "1|5|5|$ladder_slept")"
  check "naming no answer no retry changes, with gh's own 403 line withheld" \
    "$(is "$(contains "$err" 'with an answer no retry changes')|$(contains "$err" '^gh: .* (HTTP 403)$')" 'false|false')"
  rm -rf "$work/no403line-bin" "$work/no403line-words"

  echo "case: composed, a 403 that names GitHub's secondary rate limit with no header is retried, not one request"
  # GitHub answers a secondary limit with a 403 that may carry neither retry-after nor
  # x-ratelimit-remaining: 0 and asks for a wait of at least a minute. Its message names the limit,
  # and the ladder retries it; after the ladder the helper reads no rate limit off its headers and
  # hands the ladder's failure through.
  github never
  echo '403 none' > "$work/state/secondary"
  touch "$work/state/secondary-always"
  rm -f "$work/sleeps"
  drive --no-worker -- "$LADDER"'gh_wait_reset retry_fetch "the pull request" 5 -- gh api repos/o/r/pulls/1'
  check "fails as gh does" "$(is "$status" 1)"
  check "after five requests, each refused for the secondary limit" \
    "$(is "$(calls /repos/o/r/pulls/1)|$(refusals)" '5|5')"
  check "having slept the ladder's four waits" "$(is "$(sleeps)" "$ladder_slept")"
  check "and ends on the ladder's ::error:: of exhaustion" \
    "$(contains "$err" '::error::the pull request failed to download after 5 attempts (last exit 1)')"

  echo "case: composed, a 503 twice and then the answer is three requests"
  github never
  echo '503 Service Unavailable' > "$work/state/reply"
  echo 2 > "$work/state/reply-calls"
  rm -f "$work/sleeps"
  drive --no-worker -- "$LADDER"'gh_wait_reset retry_fetch "the pull request" 5 -- gh api repos/o/r/pulls/1'
  check "exits 0" "$(is "$status" 0)"
  check "prints the answer" "$(is "$out" '{"title":"t"}')"
  check "after three requests" "$(is "$(calls /repos/o/r/pulls/1)" 3)"
  check "having slept the ladder's first two waits" "$(is "$(sleeps)" $'retry_fetch 10\nretry_fetch 20')"

  echo "case: composed, a 503 on every request is five requests, and still fails"
  github never
  echo '503 Service Unavailable' > "$work/state/reply"
  rm -f "$work/sleeps"
  drive --no-worker -- "$LADDER"'gh_wait_reset retry_fetch "the pull request" 5 -- gh api repos/o/r/pulls/1'
  check "fails as gh does" "$(is "$status" 1)"
  check "after five requests" "$(is "$(calls /repos/o/r/pulls/1)" 5)"
  check "having slept the ladder's four waits" "$(is "$(sleeps)" "$ladder_slept")"

  echo "case: composed, a gh run list answered \`HTTP 404: …\` makes one request, and the call returns 77"
  # gh run list runs traced where a word is wanted, but a gh that logs no request leaves no answer in
  # the trace, so its answer is read off the first line gh wrote, its own `HTTP <code>: <message>
  # (<url>)` (testdata/gh-read/gh-run-list-404.stderr, gh 2.98.0). A stand-in gh first on PATH
  # prints that line and counts the gh calls it is asked for other than `gh api` (a rate_limit read).
  mkdir -p "$work/run-list-bin"
  cat > "$work/run-list-bin/gh" <<SH
#!/usr/bin/env bash
[ "\$1" = api ] || echo list >> "$work/run-list.count"
cat "$script_dir/testdata/gh-read/gh-run-list-404.stderr" >&2
exit 1
SH
  chmod +x "$work/run-list-bin/gh"
  : > "$work/run-list.count"
  rm -f "$work/sleeps"
  drive --no-worker PATH="$work/run-list-bin:$PATH" -- "$LADDER"'gh_wait_reset retry_fetch "the run list" 5 -- gh run list --workflow 999999999999999 --limit 1'
  check "returns the composed form's permanent status" "$(is "$status" 77)"
  check "after one run list" "$(is "$(grep -c . "$work/run-list.count")" 1)"
  check "naming the status" \
    "$(contains "$err" 'with an answer no retry changes (exit 1): GitHub answered HTTP 404, as the first line gh wrote says$')"

  echo "case: composed, an untraced gh whose stderr is a pipe still names the status, and its words reach the log"
  # The helper's gh writes an unread command's stderr straight to the caller's where that is a
  # regular file, as the attempt's stderr is, and reads the first line gh wrote back from there. A
  # pipe cannot be read back, so there gh's stderr goes to a file of the helper's, which it reads
  # that first line from and copies to the pipe once gh ends. The attempt here hands gh a pipe for
  # its stderr alone, to a `cat` that puts it on the attempt's stderr. gh cache list stays untraced,
  # and the stand-in gh above prints the same line for it.
  : > "$work/run-list.count"
  rm -f "$work/sleeps"
  drive --no-worker PATH="$work/run-list-bin:$PATH" -- "$LADDER"'gh_wait_reset retry_fetch "the cache list" 5 -- bash -c "set -o pipefail; gh cache list --repo o/r --limit 1 2>&1 > /dev/null | cat >&2"'
  check "returns the composed form's permanent status" "$(is "$status" 77)"
  check "after one gh call" "$(is "$(grep -c . "$work/run-list.count")" 1)"
  check "naming the status" \
    "$(contains "$err" 'with an answer no retry changes (exit 1): GitHub answered HTTP 404, as the first line gh wrote says$')"
  check "and gh's own line reaches the log through the pipe" \
    "$(contains "$err" '^HTTP 404: workflow 999999999999999 not found on the default branch ')"

  # The drive found these permanent answers still climbing the ladder. Run the real gh,
  # including its prefixes, against the same stand-in as the cases above.
  for flags in '--paginate' '--paginate --slurp'; do
    echo "case: composed, gh api $flags stops at its first page's 404"
    github never 404
    rm -f "$work/sleeps"
    drive --no-worker -- "$LADDER"'gh_wait_reset retry_fetch "the pages" 5 -- gh api '"$flags"' repos/o/r/pulls/1'
    check "paginated 404: one request, no waits, HTTP 404 named, 77" \
      "$(is "$status|$(calls /repos/o/r/pulls/1)|$(sleeps)|$(contains "$err" 'GitHub answered HTTP 404 to ')" '77|1||true')"

    for reply in '503 Gateway failed
gh: Not Found (HTTP 404)' '429 Too Many Requests' '408 Request Timeout' \
      '403 You have exceeded a secondary rate limit.'; do
      echo "case: composed, gh api $flags keeps the ladder for ${reply%% *}"
      github never
      printf '%s\n' "$reply" > "$work/state/reply"
      rm -f "$work/sleeps"
      drive --no-worker -- "$LADDER"'gh_wait_reset retry_fetch "the pages" 5 -- gh api '"$flags"' repos/o/r/pulls/1'
      check "paginated transient: five requests and four waits" \
        "$(is "$(calls /repos/o/r/pulls/1)|$(sleeps)" "5|$ladder_slept")"
    done
  done

  for command in \
    'gh run list --repo o/r --workflow ci.yaml --event merge_group --limit 100 --json databaseId,headBranch,status,createdAt' \
    'gh cache list --repo o/r --key x --json id,key,ref' \
    'gh cache delete 123 --repo o/r' \
    'gh workflow run ci.yaml --repo o/r --ref main -f migration-base=abc'; do
    echo "case: composed, a prefixed 404 from $command is one attempt"
    github never 404
    touch "$work/state/workflow"
    rm -f "$work/sleeps" "$work/attempts"
    drive --no-worker CI_RETRY_ATTEMPT_LOG="$work/attempts" -- \
      "$LADDER"'gh_wait_reset retry_fetch "the prefixed answer" 5 -- '"$command"
    # gh run list runs traced where a word is wanted: its runs read's 404 is read off the trace.
    stop='GitHub answered HTTP 404, as the first line gh wrote says'
    [[ $command != 'gh run list '* ]] || stop='GitHub answered HTTP 404 to .*/repos/o/r/actions/workflows/7/runs'
    check "prefixed 404: one attempt, no waits, HTTP 404 named, 77" \
      "$(is "$status|$(wc -l < "$work/attempts")|$(sleeps)|$(contains "$err" "$stop")" '77|1||true')"
    for reply in '503 Service Unavailable' '429 Too Many Requests' \
      '403 You have exceeded a secondary rate limit.'; do
      echo "case: composed, $command keeps the ladder for ${reply%% *}"
      github never
      printf '%s\n' "$reply" > "$work/state/reply"
      rm -f "$work/sleeps" "$work/attempts"
      drive --no-worker CI_RETRY_ATTEMPT_LOG="$work/attempts" -- \
        "$LADDER"'gh_wait_reset retry_fetch "the prefixed answer" 5 -- '"$command"
      check "prefixed transient: five attempts and four waits" \
        "$(is "$(wc -l < "$work/attempts")|$(sleeps)" "5|$ladder_slept")"
    done
  done

  for answer in pull repository; do
    echo "case: composed, GraphQL 200 with only NOT_FOUND errors ($answer) is one request"
    github never
    cp "$script_dir/testdata/permanent-answers/gh/gh-api-graphql-$answer-not-found.permanent.stderr.stdout" "$work/state/body"
    rm -f "$work/sleeps"
    drive --no-worker -- "$LADDER"'gh_wait_reset retry_fetch "the GraphQL answer" 5 -- gh api graphql -f query="{viewer{login}}"'
    check "GraphQL NOT_FOUND: one request, no waits, NOT_FOUND named, 77" \
      "$(is "$status|$(calls /graphql)|$(sleeps)|$(contains "$err" '200 with every error NOT_FOUND')" '77|1||true')"
  done
  for type in RATE_LIMITED INTERNAL null; do
    echo "case: composed, GraphQL NOT_FOUND mixed with $type is not permanent"
    github never
    jq --arg type "$type" '.errors += [{type: (if $type == "null" then null else $type end), message: "another error"}]' \
      "$script_dir/testdata/permanent-answers/gh/gh-api-graphql-pull-not-found.permanent.stderr.stdout" > "$work/state/body"
    rm -f "$work/sleeps"
    drive --no-worker -- "$LADDER"'gh_wait_reset retry_fetch "the GraphQL answer" 5 -- gh api graphql -f query="{viewer{login}}"'
    check "mixed GraphQL errors: five requests and four waits" \
      "$(is "$(calls /graphql)|$(sleeps)" "5|$ladder_slept")"
  done

  echo "case: composed, a malformed GraphQL errors object does not stop a failed wrapper"
  # gh treats this malformed object as a 200 success, so the wrapper supplies the failure.
  github never
  jq '.errors = {bad: .errors[0]}' \
    "$script_dir/testdata/permanent-answers/gh/gh-api-graphql-pull-not-found.permanent.stderr.stdout" > "$work/state/body"
  rm -f "$work/sleeps"
  drive --no-worker -- "$LADDER"'gh_wait_reset retry_fetch "the GraphQL answer" 5 -- bash -c "gh api graphql -f query={viewer{login}} > /dev/null; exit 1"'
  check "a malformed errors value keeps five requests and four waits" \
    "$(is "$status|$(calls /graphql)|$(sleeps)" "1|5|$ladder_slept")"

  for reply in '503 Service Unavailable' '429 Too Many Requests' \
    '403 You have exceeded a secondary rate limit.'; do
    echo "case: composed, GraphQL ${reply%% *} is retried"
    github never
    printf '%s\n' "$reply" > "$work/state/reply"
    rm -f "$work/sleeps"
    drive --no-worker -- "$LADDER"'gh_wait_reset retry_fetch "the GraphQL answer" 5 -- gh api graphql -f query="{viewer{login}}"'
    check "GraphQL transient: five requests and four waits" \
      "$(is "$(calls /graphql)|$(sleeps)" "5|$ladder_slept")"
  done

  # EVERY CAPTURE UNDER testdata/permanent-answers/gh/, whose README gives each one's command, answer,
  # gh and capture time, is read here, one iteration a capture: the answer it records ends the ladder
  # at the one attempt that got it and names the status, and a 502 sample of the same command keeps
  # all five attempts and the ladder's four waits. A capture of a command the helper does not trace
  # (gh run list, gh cache, gh workflow run) is the first line gh wrote, the line the helper reads
  # the status off: a stand-in gh first on PATH writes the capture, and for the sample the same line
  # with its status turned into a 502, or, for gh cache delete, whose 404 line names no status, the
  # line gh 2.98.0 writes when that DELETE answers a 502. A capture of `gh api` is gh's own words for
  # an answer whose status the helper reads off gh's request trace, never off those words: the real
  # gh gets that answer from the stand-in GitHub, a 404, or a 200 whose body is the capture's
  # .stdout, and must write the captured words; its sample is the same message under a 502. A
  # capture with no row below fails the case, so one added to the directory is read too.
  echo "case: composed, each capture under testdata/permanent-answers/gh/ is one attempt, and its 502 sample is five"
  captures="$script_dir/testdata/permanent-answers/gh"
  zero=0000000000000000000000000000000000000000
  mkdir -p "$work/capture-bin"
  cat > "$work/capture-bin/gh" <<SH
#!/usr/bin/env bash
cat "$work/capture-words" >&2
exit 1
SH
  chmod +x "$work/capture-bin/gh"
  for capture in "$captures"/*.permanent.stderr; do
    name=${capture##*/}
    words=$(<"$capture")
    transient=${words/HTTP 404: /HTTP 502: }
    bin=$work/capture-bin answer=200
    stop='GitHub answered HTTP 404, as the first line gh wrote says$'
    case $name in
      gh-run-list-404.permanent.stderr)
        command='gh run list --repo cybermonklabs/no-such-repository-acme --limit 1 --json databaseId' ;;
      gh-cache-list-404.permanent.stderr)
        command='gh cache list --repo cybermonklabs/no-such-repository-acme --key x --json id,key,ref' ;;
      gh-workflow-dispatch-404.permanent.stderr)
        command='gh workflow run ci.yaml --repo o/r --ref main -f migration-base=0000000000000000000000000000000000000001' ;;
      gh-cache-delete-404.permanent.stderr)
        command='gh cache delete 123 --repo o/r'
        transient='X Failed to delete cache: HTTP 502: Bad Gateway (http://api.github.localhost/repos/o/r/actions/caches/123)'
        ;;
      gh-api-paginate-404.permanent.stderr)
        command="gh api --paginate repos/o/r/commits/$zero/check-runs"
        bin='' answer=404 stop="GitHub answered HTTP 404 to .*/repos/o/r/commits/$zero/check-runs?per_page=100$"
        ;;
      gh-api-graphql-pull-not-found.permanent.stderr | gh-api-graphql-repository-not-found.permanent.stderr)
        command='gh api graphql -f query="{viewer{login}}"'
        bin='' stop='GitHub GraphQL API answered 200 with every error NOT_FOUND to .*/graphql$'
        ;;
      *)
        check "$name has a row in this case" false
        continue
        ;;
    esac
    # The traced sample's message: gh writes `gh: <message> (HTTP <status>)` for a REST refusal, and
    # `gh: <message>` for each GraphQL error.
    message=${words#gh: }
    message=${message% (HTTP 404)}
    [ -n "$bin" ] || transient="gh: $message (HTTP 502)"
    capture_env=(CI_RETRY_ATTEMPT_LOG="$work/attempts")
    [ -z "$bin" ] || capture_env+=(PATH="$bin:$PATH")

    github never "$answer"
    [ ! -f "$capture.stdout" ] || cp "$capture.stdout" "$work/state/body"
    cp "$capture" "$work/capture-words"
    rm -f "$work/sleeps" "$work/attempts"
    drive --no-worker "${capture_env[@]}" -- "$LADDER"'gh_wait_reset retry_fetch "the captured answer" 5 -- '"$command"
    check "$name: one attempt, no waits, the status named, 77" \
      "$(is "$status|$(wc -l < "$work/attempts")|$(sleeps)|$(contains "$err" "with an answer no retry changes (exit 1): $stop")" '77|1||true')"
    check "$name:   gh's own line is the capture's" "$(grep -Fxq -- "$words" <<<"$err" && echo true || echo false)"

    github never
    [ -n "$bin" ] || printf '502 %s\n' "$message" > "$work/state/reply"
    printf '%s\n' "$transient" > "$work/capture-words"
    rm -f "$work/sleeps" "$work/attempts"
    drive --no-worker "${capture_env[@]}" -- "$LADDER"'gh_wait_reset retry_fetch "the captured answer" 5 -- '"$command"
    check "$name: its 502 sample keeps five attempts and the ladder's four waits" \
      "$(is "$status|$(wc -l < "$work/attempts")|$(sleeps)|$(contains "$err" 'with an answer no retry changes')" "1|5|$ladder_slept|false")"
    check "$name:   gh's own line is the sample's" "$(grep -Fxq -- "$transient" <<<"$err" && echo true || echo false)"
  done

  echo "case: composed, a later JSON page's budget refusal is not the first page's 200"
  github 3600
  echo '200 first page' > "$work/state/reply"
  echo 1 > "$work/state/reply-calls"
  echo 'Link: <http://api.github.localhost/repos/o/r/pulls/2>; rel="next"' > "$work/state/reply-headers"
  rm -f "$work/sleeps"
  drive --no-worker -- "$LADDER"'gh_wait_reset retry_fetch "the pages" 5 -- bash -c "rm -f state/reply-made; gh api --paginate repos/o/r/pulls/1"'
  check "reads the spent budget once after five two-request traces, not the first page's 200" \
    "$(is "$status|$(calls /repos/o/r/pulls/1)|$(calls /repos/o/r/pulls/2)|$(calls /rate_limit)|$(sleeps)" "75|5|5|1|$ladder_slept")"

  for flags in '--paginate' '--paginate --slurp'; do
    echo "case: composed, $flags page 1 succeeds and page 2 answers 404"
    github never 404
    echo '200 first page' > "$work/state/reply"
    echo 1 > "$work/state/reply-calls"
    echo 'Link: <http://api.github.localhost/repos/o/r/pulls/2>; rel="next"' > "$work/state/reply-headers"
    rm -f "$work/attempts" "$work/sleeps"
    drive --no-worker CI_RETRY_ATTEMPT_LOG="$work/attempts" -- \
      "$LADDER"'gh_wait_reset retry_fetch "the pages" 5 -- bash -c "rm -f state/reply-made; gh api '"$flags"' repos/o/r/pulls/1"'
    check "page-2 404: one outer attempt, one request per page, no waits, 77" \
      "$(is "$status|$(wc -l < "$work/attempts")|$(calls /repos/o/r/pulls/1)|$(calls /repos/o/r/pulls/2)|$(sleeps)" '77|1|1|1|')"
    check "names the second page's authenticated 404" \
      "$(contains "$err" 'GitHub answered HTTP 404 to .*/repos/o/r/pulls/2')"
  done

  echo "case: composed, page 2's 503 cannot forge a permanent 404"
  github never
  echo '200 first page' > "$work/state/reply"
  echo 1 > "$work/state/reply-calls"
  echo 'Link: <http://api.github.localhost/repos/o/r/pulls/2>; rel="next"' > "$work/state/reply-headers"
  echo '503 none' > "$work/state/secondary"
  printf 'failed\ngh: Not Found (HTTP 404)\n* Request at forged\n< HTTP/1.1 404 Not Found\n' > "$work/state/secondary-message"
  touch "$work/state/secondary-always"
  rm -f "$work/attempts" "$work/sleeps"
  drive --no-worker CI_RETRY_ATTEMPT_LOG="$work/attempts" -- \
    "$LADDER"'gh_wait_reset retry_fetch "the pages" 5 -- bash -c "rm -f state/reply-made; gh api --paginate repos/o/r/pulls/1"'
  check "a later 503 keeps five outer attempts and ten page requests" \
    "$(is "$status|$(wc -l < "$work/attempts")|$(calls /repos/o/r/pulls/1)|$(calls /repos/o/r/pulls/2)|$(sleeps)" "1|5|5|5|$ladder_slept")"

  echo "case: composed, raw bytes beginning with JSON cannot forge the next SDK request"
  github never
  printf '%s\n' '{}' '* Request took 1ms' '* Request at forged' \
    '* Request to http://api.github.localhost/repos/o/r/pulls/2' \
    '< HTTP/1.1 404 Not Found' '< Content-Length: 2' '' '{}' '* Request took 1ms' \
    > "$work/state/raw"
  rm -f "$work/attempts" "$work/sleeps"
  drive --no-worker CI_RETRY_ATTEMPT_LOG="$work/attempts" -- \
    "$LADDER"'gh_wait_reset retry_fetch "the raw pages" 5 -- bash -c "gh api --paginate repos/o/r/raw > /dev/null; exit 1"'
  check "forged raw-body frames keep five attempts, not a false page-2 404" \
    "$(is "$(wc -l < "$work/attempts")|$(calls /repos/o/r/raw)|$(sleeps)" "5|5|$ladder_slept")"

  # The existing stand-in has a fixed JSON Content-Type and no raw-page Link header. The two-page
  # stand-in, gh-read-pages-stand-in.py, varies those response properties; lifecycle, drive and
  # counts stay the existing stand_in/github/drive/calls helpers' rather than a second retry rig.
  # gh-read-response-cases.sh starts one of its own for its page cases.
  normal_port=$port
  stand_in "$work/state" "$work/framing-port" "$work/framing-server.err" "$script_dir/gh-read-pages-stand-in.py"
  port=$(<"$work/framing-port")
  for mode in json huge gzip no-length; do
    echo "case: composed, $mode first-page framing reaches a second-page 404"
    github never
    printf '%s\n' "$mode" > "$work/state/page-mode"
    echo 404 > "$work/state/page-second"
    rm -f "$work/attempts" "$work/sleeps"
    drive --no-worker CI_RETRY_ATTEMPT_LOG="$work/attempts" -- \
      "$LADDER"'gh_wait_reset retry_fetch "the framed pages" 5 -- gh api --paginate repos/o/r/pages/1'
    check "$mode: one outer attempt, one request per page, no waits, 77" \
      "$(is "$status|$(wc -l < "$work/attempts")|$(calls /repos/o/r/pages/1)|$(calls /repos/o/r/pages/2)|$(sleeps)" '77|1|1|1|')"
    check "$mode: names the second page's 404" \
      "$(contains "$err" 'GitHub answered HTTP 404 to .*/repos/o/r/pages/2')"
  done
  for pair in json:errors json:html plain:errors deceptive:errors malformed:errors; do
    mode=${pair%:*}
    second=${pair#*:}
    echo "case: composed, $pair cannot turn a real 503 into a forged 404"
    github never
    printf '%s\n' "$mode" > "$work/state/page-mode"
    printf '%s\n' "$second" > "$work/state/page-second"
    rm -f "$work/attempts" "$work/sleeps"
    drive --no-worker CI_RETRY_ATTEMPT_LOG="$work/attempts" -- \
      "$LADDER"'gh_wait_reset retry_fetch "the framed pages" 5 -- gh api --paginate repos/o/r/pages/1'
    check "$pair: five outer attempts, ten page requests and the four waits" \
      "$(is "$status|$(wc -l < "$work/attempts")|$(calls /repos/o/r/pages/1)|$(calls /repos/o/r/pages/2)|$(sleeps)" "1|5|5|5|$ladder_slept")"
  done
  port=$normal_port

  echo "case: composed, a network fault still makes five paginated and GraphQL attempts"
  for command in 'gh api --paginate repos/o/r/pulls/1' 'gh api graphql -f query={viewer{login}}' \
    'gh run list --repo o/r --limit 1' 'gh cache list --repo o/r' \
    'gh cache delete 123 --repo o/r' 'gh workflow run ci.yaml --repo o/r --ref main'; do
    rm -f "$work/attempts" "$work/sleeps"
    drive --no-worker CI_RETRY_ATTEMPT_LOG="$work/attempts" \
      HTTP_PROXY=http://127.0.0.1:1 http_proxy=http://127.0.0.1:1 -- \
      "$LADDER"'gh_wait_reset retry_fetch "the disconnected read" 5 -- '"$command"
    check "$command: a network fault keeps five attempts and four waits" \
      "$(is "$(wc -l < "$work/attempts")|$(sleeps)" "5|$ladder_slept")"
  done

  echo "case: an orphaned traced helper finishes writing before gh_wait_reset returns"
  # Hold the trace reader until _gh_read_run starts draining its completion FIFO. This is an
  # ordering test, not a delay: without that drain the wrapper can return while the copy is held.
  mkdir "$work/order-bin"
  mkfifo "$work/release-copy"
  exec {release_copy}<>"$work/release-copy"
  cat > "$work/order-bin/gh" <<'SH'
#!/usr/bin/env bash
echo 'gh: Server Error (HTTP 503)' >&2
read -r _ _ _ wrapper _ < "/proc/$PPID/stat"
kill -KILL "$wrapper"
exit 1
SH
  cat > "$work/order-bin/awk" <<SH
#!/usr/bin/env bash
if [[ \${2:-} == answer=* ]]; then
  read -r _ < "$work/release-copy"
fi
exec $(type -P awk) "\$@"
SH
  cat > "$work/order-bin/cat" <<SH
#!/usr/bin/env bash
if [ "\$#" -eq 0 ] && [ -p /dev/fd/0 ]; then
  echo copy > "$work/release-copy"
fi
exec $(type -P cat) "\$@"
SH
  chmod +x "$work/order-bin/"*
  drive --no-worker PATH="$work/order-bin:$PATH" -- \
    'gh_wait_reset --stderr "$PWD/orphan-words" timeout 5 bash -c "gh api --paginate repos/o/r/pulls/1; exit \$?"; rc=$?; printf "%s|%s" "$rc" "$(<orphan-words)"'
  # Release a held copy even when the implementation under test omitted the drain.
  echo copy >&"$release_copy"
  exec {release_copy}>&-
  check "the killed wrapper's helper has handed on its line before the caller reads the file" \
    "$(is "$out" '137|gh: Server Error (HTTP 503)')"

  echo "case: a traced stalled request keeps each attempt's bound and releases the completion FIFO"
  github never
  echo 30 > "$work/state/route-delay"
  rm -f "$work/attempts" "$work/sleeps"
  drive --no-worker CI_RETRY_ATTEMPT_LOG="$work/attempts" -- \
    "$LADDER"'gh_wait_reset retry_fetch "the stalled pages" 2 -- gh api --paginate repos/o/r/pulls/1'
  check "returns the bound's 124 after all five attempts" \
    "$(is "$status|$(wc -l < "$work/attempts")|$(sleeps)" "124|5|$ladder_slept")"
  check "each stalled attempt names the bound that ended it" \
    "$(is "$(grep -c '^the stalled pages: attempt [1-5] of 5 reached its 2s bound (exit 124)' <<<"$err")" 5)"

  echo "case: the validated attempt bound reaches only the buffered or unbuffered command"
  for pattern in '^unused$' ''; do
    github never
    drive --no-worker CI_RETRY_PERMANENT_ERROR="$pattern" -- \
      "$LADDER"'unset CI_RETRY_ATTEMPT_BOUND; gh_wait_reset retry_fetch "the bound scope" 2 -- printenv CI_RETRY_ATTEMPT_BOUND; printf "outside=%s" "${CI_RETRY_ATTEMPT_BOUND-unset}"'
    check "the command gets 2, while the calling shell keeps the variable unset" \
      "$(is "$status|$out" $'0|2\noutside=unset')"
  done

  echo "case: a killed wrapper cannot orphan a stalled traced gh past its inherited bound"
  github never
  echo 30 > "$work/state/route-delay"
  mkdir "$work/killhangbin"
  cat > "$work/killhangbin/gh" <<'SH'
#!/usr/bin/env bash
kill -KILL "$GH_READ_TEST_WRAPPER"
exec "$GH_READ_TEST_REAL_GH" "$@"
SH
  chmod +x "$work/killhangbin/gh"
  killhang_wrapper='export GH_READ_TEST_WRAPPER=$$; gh api --paginate repos/o/r/pulls/1; rc=$?; exit "$rc"'
  killhang_run='source "$GH_READ";'"$LADDER"'gh_wait_reset retry_fetch "the orphaned pages" 2 -- bash -c "$GH_READ_TEST_WRAPPER_CODE"'
  rm -f "$work/wrapper-attempts" "$work/sleeps"
  # The 15s test guard is longer than all five 2s attempt bounds with the waits stubbed,
  # but shorter than the server's 30s hold. A missing owned deadline therefore fails as 124.
  drive --no-worker PATH="$work/killhangbin:$PATH" GH_READ_TEST_REAL_GH="$(command -v gh)" \
    GH_READ_TEST_WRAPPER_CODE="$killhang_wrapper" GH_READ_TEST_RUN="$killhang_run" \
    CI_RETRY_ATTEMPT_LOG="$work/wrapper-attempts" -- 'timeout 15 bash -c "$GH_READ_TEST_RUN"'
  check "returns the killed wrapper's 137, not the test guard, after five attempts" \
    "$(is "$status|$(wc -l < "$work/wrapper-attempts")|$(sleeps)" "137|5|$ladder_slept")"
  check "a real request reached the stalled server" "$(at_least "$(calls /repos/o/r/pulls/1)" 1)"
  printf 'orphaned pages: exit %s, %s attempts, %s stalled requests\n' "$status" \
    "$(wc -l < "$work/wrapper-attempts")" "$(calls /repos/o/r/pulls/1)"
}

# composed_wait_cases: gh_wait_reset in front of the ladder, which it runs again after a wait only
# when the wait, one more ladder and GH_WAIT_MARGIN end before the nearer limit; what it does with
# the ladder's answer and the caller's stdout; and composed's plain 404.
composed_wait_cases() {
  echo "case: composed, a spent budget whose wait and one more ladder fit the limit is waited out"
  # 60 s: the ladder's five refused attempts and the rate_limit read land before the reset on any
  # host, and the wait costs a second on the stand-in clock. Bound 5 s: the wait, about 61 s, plus
  # 5 x (5 + 5) + 150 = 200 s and 30 s, about 291 s, fits 5 minutes.
  github 60
  rm -f "$work/sleeps"
  drive_on_clock JOB_TIMEOUT_MINUTES=5 -- "$LADDER"'gh_wait_reset retry_fetch "the pull request" 5 -- gh api repos/o/r/pulls/1'
  reset=$(spent_until)
  check "exits 0" "$(is "$status" 0)"
  check "prints the answer of the ladder run after the wait" "$(is "$out" '{"title":"t"}')"
  check "calls the route six times: the ladder's five, refused, then one after the wait" \
    "$(is "$(calls /repos/o/r/pulls/1)" 6)"
  check "the sixth no sooner than the reset" "$(at_least "$(nth_at /repos/o/r/pulls/1 6)" "$reset")"
  check "the ladder's four sleeps, then one wait of gh_wait_reset's own" \
    "$(is "$(sed '$d' <<<"$(sleeps)")|$(tail -n 1 <<<"$(sleeps)" | cut -d' ' -f1)" "$ladder_slept|gh_wait_reset")"
  check "logs one wait, naming the reset, the ladder it runs again and the job's limit" \
    "$(is "$(grep -c "^::warning::the API budget is spent until $(utc "$reset"); waiting [0-9]* s for it, then one more run of its ladder, 5 x (5 + 5) + 150 = 200 s, and 30 s after it, within this job's limit at " <<<"$err")" 1)"
  check "and no ::error:: of its own: the one is the first ladder's exhaustion" \
    "$(is "$(errors)|$(contains "$err" '^::error::the pull request failed to download after 5 attempts')" '1|true')"
  check "which stays inside the refused run's stop-commands block: no ::error:: outside a block annotates the step" \
    "$(is "$(bare_errors)" 0)"

  echo "case: composed, a wait that does not fit with one more ladder fails by name at once"
  # Bound 30 s: the ladder alone, 5 x (30 + 5) + 150 = 325 s, and 30 s fit a 6-minute job, and the
  # 60 s wait on top of them does not. A margin that left the ladder out would wait the 60 s.
  github 60
  rm -f "$work/sleeps"
  drive JOB_TIMEOUT_MINUTES=6 -- "$LADDER"'gh_wait_reset retry_fetch "the pull request" 30 -- gh api repos/o/r/pulls/1'
  check "fails by name" "$(is "$status" 75)"
  check "at once: no wait of gh_wait_reset's own, nothing slept but the ladder's own four waits" \
    "$(is "$(sleeps)" "$ladder_slept")"
  check "after one ladder, five calls" "$(is "$(calls /repos/o/r/pulls/1)" 5)"
  check "naming the reset, the ladder it would run again and the job's limit" \
    "$(contains "$err" "^::error::the API budget is spent until $(utc "$(spent_until)"), and that time with one more run of its ladder, 5 x (30 + 5) + 150 = 325 s, and 30 s after it ends at [0-9TZ:-]*, past this job's limit at ")"
  check "and nothing on stdout" "$(is "$out" '')"

  echo "case: composed, a step limit nearer than the job's is the one the wait and the ladder are held to"
  # Bound 5 s: 5 x (5 + 5) + 150 = 200 s and 30 s fit the step's 4 minutes alone, and the 40 s wait on
  # top of them does not; all three fit the job's 10 minutes, so a helper that read the job's limit
  # alone would wait the 40 s.
  github 40
  rm -f "$work/sleeps"
  drive JOB_TIMEOUT_MINUTES=10 STEP_TIMEOUT_MINUTES=4 -- "$LADDER"'gh_wait_reset retry_fetch "the pull request" 5 -- gh api repos/o/r/pulls/1'
  check "fails by name" "$(is "$status" 75)"
  check "at once: no wait of gh_wait_reset's own, nothing slept but the ladder's own four waits" \
    "$(is "$(sleeps)" "$ladder_slept")"
  check "naming the step's limit, not the job's" \
    "$(contains "$err" "^::error::the API budget is spent until .*, past this step's limit at ")"

  echo "case: composed, stdout the caller sends to stderr is written inside a stop-commands block"
  # retry_fetch, run with its stdout in the helper's file, cannot see the caller's `>&2`, so the
  # helper puts the answer inside a block of its own (ci-log-guard.sh) rather than after the
  # ladder's last block closed, where the runner would act on a workflow command in it.
  github never
  drive JOB_TIMEOUT_MINUTES=5 -- "$LADDER"'gh_wait_reset retry_fetch "the pull request" 5 -- gh api repos/o/r/pulls/1 >&2'
  check "exits 0" "$(is "$status" 0)"
  check "nothing on stdout" "$(is "$out" '')"
  check "the answer is on stderr inside a block that opens before it and closes after it" \
    "$(awk -v want='{"title":"t"}' '
        /^::stop-commands::/ { open = substr($0, 18); next }
        open != "" && $0 == "::" open "::" { open = ""; next }
        $0 == want { print (open != "" ? "inside" : "outside"); exit }' <<<"$err" | grep -qx inside &&
      echo true || echo false)"

  echo "case: composed, an answer the caller's stdout cannot take fails the call"
  # The answer is written last, from the helper's file to the caller's stdout, which here is
  # /dev/full: every write to it fails. A caller that writes the answer to a file inside an `if`
  # (ci-ok-reconcile.sh's runs, ci-ok-report.sh's jobs, post-check-run.sh's posted) must see that,
  # as a bare retry_fetch shows it (ci-retry.sh writes `cat … || status=$?`). With the helper's
  # final `cat` bare it would return 0.
  github never
  drive JOB_TIMEOUT_MINUTES=5 -- "$LADDER"'gh_wait_reset retry_fetch "the pull request" 5 -- gh api repos/o/r/pulls/1 > /dev/full'
  check "exits with the failed write's status" "$(is "$status" 1)"
  check "the write's own error reaches stderr" "$(contains "$err" 'write error')"
  check "after one call, which the host answered" "$(is "$(calls /repos/o/r/pulls/1)" 1)"

  echo "case: composed, any other refusal climbs the whole ladder and is the ladder's"
  # A gateway's 502 is no rate limit and no answer that names one: the helper hands the ladder's
  # own result through, after its five attempts, and reads no rate limit. (A 404 is one request and
  # 77, the case "composed, a 404 is one request, the failure names the status, and the call
  # returns 77" above.)
  github never
  echo '502 Bad Gateway' > "$work/state/reply"
  rm -f "$work/sleeps"
  drive JOB_TIMEOUT_MINUTES=5 -- "$LADDER"'gh_wait_reset retry_fetch "the pull request" 5 -- gh api repos/o/r/pulls/1'
  check "fails as gh does" "$(is "$status" 1)"
  check "after five attempts" "$(is "$(calls /repos/o/r/pulls/1)" 5)"
  check "having slept nothing but the ladder's own four waits" "$(is "$(sleeps)" "$ladder_slept")"
  check "and read no rate limit" "$(is "$(calls /rate_limit)" 0)"

  # GraphQL answers a spent budget with HTTP 200, an error of type RATE_LIMITED and
  # x-ratelimit-remaining: 0, and gh fails on it. Composed, the helper reads that answer through
  # retry_fetch: each attempt runs gh by name under timeout, so the gh it runs is the helper's own,
  # and the answer the helper reads is the last attempt's.
  echo "case: composed, GraphQL's refusal for its budget, a 200 with x-ratelimit-remaining: 0, is waited out"
  github 60
  touch "$work/state/graphql-200"
  rm -f "$work/sleeps"
  drive_on_clock JOB_TIMEOUT_MINUTES=5 -- "$LADDER"'gh_wait_reset retry_fetch "the viewer" 5 -- gh api graphql -f query="{viewer{login}}"'
  reset=$(spent_until)
  check "exits 0" "$(is "$status" 0)"
  check "prints the answer of the ladder run after the wait" "$(is "$out" '{"title":"t"}')"
  check "calls GraphQL six times: the ladder's five, refused, then one after the wait" \
    "$(is "$(calls /graphql)" 6)"
  check "reads the reset from the rate_limit route once" "$(is "$(calls /rate_limit)" 1)"
  check "the sixth no sooner than the reset" "$(at_least "$(nth_at /graphql 6)" "$reset")"
  check "the ladder's four sleeps, then one wait of gh_wait_reset's own" \
    "$(is "$(sed '$d' <<<"$(sleeps)")|$(tail -n 1 <<<"$(sleeps)" | cut -d' ' -f1)" "$ladder_slept|gh_wait_reset")"
  check "and no ::error:: outside a block annotates the step" "$(is "$(bare_errors)" 0)"

  echo "case: composed, a paginated first-page budget refusal is decided after the ladder"
  # A first-page refusal is a one-request trace. Its headers name the spent budget, so the
  # helper reads its reset once, after the ladder, even when the message names no rate limit.
  github 60
  echo "Forbidden" > "$work/state/spent-message"
  rm -f "$work/sleeps"
  drive_on_clock JOB_TIMEOUT_MINUTES=5 -- "$LADDER"'gh_wait_reset retry_fetch "the pull request" 5 -- gh api --paginate repos/o/r/pulls/1'
  reset=$(spent_until)
  check "exits 0 with the answer of the ladder run after the wait" "$(is "$status|$out" '0|{"title":"t"}')"
  check "calls the route six times, the sixth no sooner than the reset" \
    "$(is "$(calls /repos/o/r/pulls/1)|$(at_least "$(nth_at /repos/o/r/pulls/1 6)" "$reset")" '6|true')"
  check "reads the rate_limit route once, after the ladder" "$(is "$(calls /rate_limit)" 1)"

  echo "case: composed makes one request for a plain 404, an answer no retry changes, and returns 77"
  github never 404
  drive_recording_sleep JOB_TIMEOUT_MINUTES=5 -- "$(composed 'gh api repos/o/r/pulls/1')"
  one_request /repos/o/r/pulls/1
  check "gh's words reach stderr" "$(contains "$err" '^gh: Not Found (HTTP 404)$')"
}

# composed_secondary_case: a secondary rate limit the ladder outlasts takes no wait of the helper's.
composed_secondary_case() {
  echo "case: composed, a secondary rate limit the ladder outlasts takes no wait"
  # The stand-in refuses the route's first call for a secondary limit, its retry-after 2 s, and
  # answers the next: the ladder's second attempt is answered, so the helper meets no refusal and
  # sleeps nothing of its own.
  github never
  secondary 403 2
  rm -f "$work/sleeps"
  drive_on_clock JOB_TIMEOUT_MINUTES=5 -- "$LADDER"'gh_wait_reset retry_fetch "the pull request" 5 -- gh api repos/o/r/pulls/1'
  check "exits 0" "$(is "$status" 0)"
  check "calls the route twice" "$(is "$(calls /repos/o/r/pulls/1)" 2)"
  check "the ladder's first sleep alone, none of gh_wait_reset's own" "$(is "$(sleeps)" 'retry_fetch 10')"
  check "and logs no wait" "$(is "$(warnings)" 0)"
}

# composed_budget_message_case: a 504 whose message names the API budget climbs the ladder.
composed_budget_message_case() {
  echo "case: composed, the ladder climbs for a 504 whose message names the API budget, and the helper names no rate limit"
  github never
  reply 504 "API rate limit exceeded for installation ID 1."
  rm -f "$work/sleeps"
  drive_recording_sleep JOB_TIMEOUT_MINUTES=5 -- "$LADDER"'gh_wait_reset retry_fetch "the pull request" 5 -- gh api repos/o/r/pulls/1'
  check "fails as gh does" "$(is "$status" 1)"
  check "after five attempts, one call each" "$(is "$(calls /repos/o/r/pulls/1)" 5)"
  check "sleeping only the ladder's own four waits" "$(is "$(sleeps)|$(slept)" "$ladder_slept|")"
  check "reading no rate limit" "$(is "$(calls /rate_limit)" 0)"
  check "and naming none: the one ::error:: is the ladder's exhaustion" \
    "$(is "$(warnings)|$(errors)|$(contains "$err" '^::error::the pull request failed to download after 5 attempts')" '0|1|true')"
}

# composed_no_limit_case: with no limit set the ladder still makes its retries for a rate limit.
composed_no_limit_case() {
  echo "case: composed, with no limit set the ladder still makes its retries for a rate limit"
  # With no limit the helper cannot wait; the ladder inside it makes its later attempts all the same,
  # so a budget back by the third attempt is read there and the helper meets no refusal. The stand-in
  # refuses the route's first two calls for the spent budget, its reset an hour off, and answers the
  # third: refusals counted, not a reset the attempts must straddle, so a slow host changes nothing.
  github never
  echo 2 > "$work/state/refuse-calls"
  rm -f "$work/sleeps"
  drive -- "$LADDER"'gh_wait_reset retry_fetch "the pull request" 5 -- gh api repos/o/r/pulls/1'
  check "exits 0" "$(is "$status" 0)"
  check "prints the answer" "$(is "$out" '{"title":"t"}')"
  check "after three attempts" "$(is "$(calls /repos/o/r/pulls/1)" 3)"
  check "the ladder's first two sleeps, and none of gh_wait_reset's own" \
    "$(is "$(sleeps)" $'retry_fetch 10\nretry_fetch 20')"
  check "and nothing named the missing limit: the helper met no refusal" \
    "$(is "$(contains "$err" 'names no time limit to wait within')" false)"
}
