#!/usr/bin/env bash
# Sourced by gh-read.test.sh for its response cases, in their original order.
# The harness owns work, its stand-in servers, drive helpers and test-lib.sh's counters.
# These cases read the harness's status, out and err and leave fixture state for later cases.
#
# Not executable: the harness sources it after its own set -euo pipefail and test-lib.sh.
# shellcheck disable=SC2034,SC2154 # work, script_dir and results belong to the harness; case variables are shared

# The original eight permanent cases retain gh's diagnostics and their resource counts.
echo "case: gh_read makes one request for a paginated read that gh answers (HTTP 404)"
github never 404
drive_recording_sleep JOB_TIMEOUT_MINUTES=5 -- 'gh_read gh api --paginate repos/o/r/pulls/1'
one_request /repos/o/r/pulls/1
check "gh's words reach stderr" "$(contains "$err" '^gh: Not Found (HTTP 404)$')"

echo "case: gh_read makes one request for a gh run list that gh answers \`failed to get runs: HTTP 404\`"
github never
touch "$work/state/workflow"
reply 404 "Not Found"
echo /repos/o/r/actions/workflows/7/runs > "$work/state/reply-path"
drive_recording_sleep JOB_TIMEOUT_MINUTES=5 -- \
  'gh_read gh run list --repo o/r --workflow ci.yaml --event merge_group --limit 100 --json databaseId,headBranch,status,createdAt'
one_request /repos/o/r/actions/workflows/7/runs
check "one successful workflow lookup" "$(is "$(calls /repos/o/r/actions/workflows/ci.yaml)" 1)"
check "gh's first line opens with that prefix" "$(contains "$err" '^failed to get runs: HTTP 404: ')"

echo "case: gh_read makes one run list for a gh run list that gh answers \`HTTP 404: …\`"
# Verbatim gh 2.98.0 stderr, exit 1, from:
# gh run list --repo cybermonklabs/legion --workflow 999999999999999 --limit 1
mkdir -p "$work/run-list-bin"
cat > "$work/run-list-bin/gh" <<SH
#!/usr/bin/env bash
echo "\$*" >> "$work/run-list.count"
cat "$script_dir/testdata/gh-read/gh-run-list-404.stderr" >&2
exit 1
SH
chmod +x "$work/run-list-bin/gh"
: > "$work/run-list.count"
github never
sleep_stand_in
drive JOB_TIMEOUT_MINUTES=5 PATH="$work/sleepbin:$work/run-list-bin:$PATH" -- \
  'gh_read gh run list --workflow 999999999999999 --limit 1'
check "returns the helper's permanent status" "$(is "$status" 77)"
check "one run list and no auxiliary subcommand" "$(is "$(wc -l < "$work/run-list.count")" 1)"
check "sleeping none of the ladder's pauses" "$(is "$(slept)" '')"
check "no failed stdout" "$(is "$out" '')"
check "gh's line reaches stderr" "$(contains "$err" '^HTTP 404: workflow 999999999999999 not found on the default branch ')"
rm -rf "$work/run-list-bin" "$work/run-list.count"

# gh 2.98.0's captured stdout for:
# gh api graphql -f 'query=query{repository(owner:"cybermonklabs",name:"legion")'\
# '{pullRequest(number:999999999){number baseRefOid headRefOid}}}'
not_found='{"data":{"repository":{"pullRequest":null}},"errors":[{"type":"NOT_FOUND","path":["repository","pullRequest"],"locations":[{"line":1,"column":55}],"message":"Could not resolve to a PullRequest with the number of 999999999."}]}'
not_found_and_internal='{"data":{"repository":{"pullRequest":null}},"errors":[{"type":"NOT_FOUND","path":["repository","pullRequest"],"locations":[{"line":1,"column":55}],"message":"Could not resolve to a PullRequest with the number of 999999999."},{"type":"INTERNAL","message":"another error"}]}'
echo "case: gh_read makes one request for a GraphQL 200 whose errors are all NOT_FOUND"
github never
printf '%s\n' "$not_found" > "$work/state/body"
drive_recording_sleep JOB_TIMEOUT_MINUTES=5 -- 'gh_read gh api graphql -f query="{viewer{login}}"'
one_request /graphql
check "gh's words reach stderr" "$(contains "$err" '^gh: Could not resolve to a PullRequest with the number of 999999999\.$')"

echo "case: gh_read climbs its ladder for a GraphQL 200 with a NOT_FOUND error and an INTERNAL one"
github never
printf '%s\n' "$not_found_and_internal" > "$work/state/body"
drive_recording_sleep JOB_TIMEOUT_MINUTES=5 -- 'gh_read gh api graphql -f query="{viewer{login}}"'
check "unknown result, three requests and two pauses" \
  "$(is "$status|$(calls /graphql)|$(slept | tr '\n' ' ')" '1|3|0 0 ')"
for errors_json in '{}' '[]'; do
  echo "case: malformed or empty GraphQL errors cannot classify a failed wrapper: $errors_json"
  github never
  printf '{"data":null,"errors":%s}\n' "$errors_json" > "$work/state/body"
  drive_recording_sleep JOB_TIMEOUT_MINUTES=5 -- 'gh_read bash -c '\''gh api graphql -f query="{viewer{login}}"; exit 1'\'''
  check "keeps unknown result and three requests" "$(is "$status|$(calls /graphql)" '1|3')"
done

echo "case: gh_read makes one request for a 401"
github never
reply 401 "Bad credentials"
drive_recording_sleep JOB_TIMEOUT_MINUTES=5 -- 'gh_read gh api repos/o/r/pulls/1'
one_request /repos/o/r/pulls/1
echo "case: gh_read makes one request for a 410"
github never
reply 410 "Gone"
drive_recording_sleep JOB_TIMEOUT_MINUTES=5 -- 'gh_read gh api repos/o/r/pulls/1'
one_request /repos/o/r/pulls/1
echo "case: gh_read makes one request for a 403 whose headers and message name no rate limit"
github never
reply 403 "Resource not accessible by integration"
drive_recording_sleep JOB_TIMEOUT_MINUTES=5 -- 'gh_read gh api repos/o/r/pulls/1'
one_request /repos/o/r/pulls/1
check "no helper warning or error" "$(is "$(warnings)|$(errors)" '0|0')"

echo "case: gh_read climbs its ladder for a 403 that names a secondary rate limit with no header"
github never
secondary 403 none always
drive_recording_sleep JOB_TIMEOUT_MINUTES=5 -- 'gh_read gh api repos/o/r/pulls/1'
check "unknown result, three secondary refusals and two pauses" \
  "$(is "$status|$(calls /repos/o/r/pulls/1)|$(refusals)|$(slept | tr '\n' ' ')" '1|3|3|0 0 ')"
check "reading no rate limit, and naming none" "$(is "$(calls /rate_limit)|$(warnings)|$(errors)" '0|0|0')"

echo "case: gh_read outlasts a 502 answered twice: its third attempt is answered"
github never
reply 502 "Server Error"
echo 2 > "$work/state/reply-calls"
drive_recording_sleep JOB_TIMEOUT_MINUTES=5 -- 'gh_read gh api repos/o/r/pulls/1'
check "third request succeeds with its output" "$(is "$status|$out|$(calls /repos/o/r/pulls/1)" '0|{"title":"t"}|3')"
check "two ladder pauses" "$(is "$(slept | tr '\n' ' ')" '0 0 ')"

echo "case: gh_read stops on GraphQL NOT_FOUND after that answer spent the last budget unit"
github never
printf '%s\n' "$not_found" > "$work/state/body"
printf 'x-ratelimit-remaining: 0\nx-ratelimit-reset: 4102444800\n' > "$work/state/body-headers"
drive_recording_sleep JOB_TIMEOUT_MINUTES=5 -- 'gh_read gh api graphql -f query="{viewer{login}}"'
one_request /graphql
check "no helper warning or error" "$(is "$(warnings)|$(errors)" '0|0')"

echo "case: gh_read stops after a real rate wait is followed by a permanent answer"
github 3 404
drive_on_clock JOB_TIMEOUT_MINUTES=5 -- 'gh_read gh api --paginate repos/o/r/pulls/1'
check "permanent after the genuine wait, one probe only" \
  "$(is "$status|$(calls /repos/o/r/pulls/1)|$(calls /rate_limit)|$out" '77|2|1|')"
check "the permanent request follows the reset" "$(at_least "$(nth_at /repos/o/r/pulls/1 2)" "$(spent_until)")"
check "gh's final diagnostic remains last" "$(is "$(tail -n 1 <<<"$err")" 'gh: Not Found (HTTP 404)')"

for phrase in body header; do
  echo "case: gh_read classifies the response, not an outgoing rate-limit phrase ($phrase)"
  # Actual gh 2.98.0 captures establish both outgoing phrases in GH_DEBUG=api.
  github never
  reply 403 "Resource not accessible by integration"
  if [ "$phrase" = body ]; then
    drive_recording_sleep JOB_TIMEOUT_MINUTES=5 -- \
      'printf "%s" "{\"name\":\"secondary rate limit\"}" | gh_read gh api --method POST repos/o/r/pulls/1 --input -'
  else
    drive_recording_sleep JOB_TIMEOUT_MINUTES=5 -- \
      'gh_read gh api repos/o/r/pulls/1 -H "X-Fixture: secondary rate limit"'
  fi
  one_request /repos/o/r/pulls/1
  check "no outgoing bytes" "$(is "$(contains "$err" '^> ')" false)"
  check "gh's permission diagnostic survives" "$(contains "$err" '^gh: Resource not accessible by integration (HTTP 403)$')"
done

echo "case: gh_read retains a headerless secondary limit under --silent"
github never
secondary 403 none always
drive_recording_sleep JOB_TIMEOUT_MINUTES=5 -- 'gh_read gh api --silent repos/o/r/pulls/1'
check "three refusals, unknown result, no stdout and two pauses" \
  "$(is "$status|$(calls /repos/o/r/pulls/1)|$out|$(slept | tr '\n' ' ')" '1|3||0 0 ')"
check "preserves gh's actual secondary diagnostic" "$(contains "$err" '^gh: You have exceeded a secondary rate limit.* (HTTP 403)$')"

echo "case: a newly traced run-list retains its real rate wait before a permanent answer"
github 3 404
touch "$work/state/workflow"
drive_on_clock JOB_TIMEOUT_MINUTES=5 -- 'gh_read gh run list --repo o/r --workflow ci.yaml --limit 1'
check "waits once, then stops after the refused runs request" \
  "$(is "$status|$(calls /repos/o/r/actions/workflows/ci.yaml)|$(calls /repos/o/r/actions/workflows/7/runs)|$(calls /rate_limit)|$out" '77|2|1|1|')"
check "no second probe after the permanent response" "$(is "$(errors)" 0)"

echo "case: gh_read classifies a run-list permission refusal from its trace"
github never
touch "$work/state/workflow"
reply 403 "Resource not accessible by integration"
echo /repos/o/r/actions/workflows/7/runs > "$work/state/reply-path"
drive_recording_sleep JOB_TIMEOUT_MINUTES=5 -- 'gh_read gh run list --repo o/r --workflow ci.yaml --limit 1'
one_request /repos/o/r/actions/workflows/7/runs
check "one lookup" "$(is "$(calls /repos/o/r/actions/workflows/ci.yaml)" 1)"
check "preserves the run-list permission diagnostic" "$(contains "$err" '^failed to get runs: HTTP 403: Resource not accessible by integration ')"

echo "case: the last completed gh of an attempt decides its permanent marker"
github never
reply 502 "Bad Gateway"
# Variant of the API 404 capture: its route is replayed by a separate gh first on PATH.
mkdir -p "$work/two-bin"
cat > "$work/two-bin/gh" <<SH
#!/usr/bin/env bash
if [ "\${2:-}" = first ]; then
  echo first >> "$work/two-count"
  cat "$script_dir/testdata/gh-read/api-404.stderr" >&2
  exit 1
fi
exec $(type -P gh) "\$@"
SH
chmod +x "$work/two-bin/gh"
: > "$work/two-count"
sleep_stand_in
drive JOB_TIMEOUT_MINUTES=5 PATH="$work/sleepbin:$work/two-bin:$PATH" -- \
  'gh_read bash -c '\''gh api first || :; gh api repos/o/r/pulls/1'\'''
check "the final 502 keeps all three attempts" "$(is "$status|$(wc -l < "$work/two-count")|$(calls /repos/o/r/pulls/1)" '1|3|3')"
check "and both pauses" "$(is "$(slept | tr '\n' ' ')" '0 0 ')"

echo "case: an untraced last gh clears an earlier permanent marker"
github never
reply 502 "Bad Gateway"
# The two-bin gh above replays the API 404 capture first. gh cache list then runs untraced.
: > "$work/two-count"
sleep_stand_in
drive JOB_TIMEOUT_MINUTES=5 PATH="$work/sleepbin:$work/two-bin:$PATH" -- \
  'gh_read bash -c '\''gh api first || :; gh cache list --repo o/r --limit 1'\'''
check "the untraced final 502 keeps all three attempts" \
  "$(is "$status|$(wc -l < "$work/two-count")|$(calls /repos/o/r/actions/caches)" '1|3|3')"
check "and both pauses" "$(is "$(slept | tr '\n' ' ')" '0 0 ')"

echo "case: gh_read does not promote an unclassified exit 77"
github never
drive_recording_sleep JOB_TIMEOUT_MINUTES=5 -- 'gh_read bash -c '\''echo run >> raw77.count; exit 77'\'''
check "three wrapped invocations, normalized failure and two pauses" \
  "$(is "$status|$(wc -l < "$work/raw77.count")|$(slept | tr '\n' ' ')|$(calls /rate_limit)" '1|3|0 0 |0')"

echo "case: gh_read retains the ladder for an unreadable 403"
mkdir -p "$work/unread-bin"
cat > "$work/unread-bin/gh" <<SH
#!/usr/bin/env bash
if [ "\${2:-}" = rate_limit ]; then
  echo probe >> "$work/unread-probes"
  echo 0
else
  echo target >> "$work/unread-count"
  echo "HTTP 403: unread response" >&2
  exit 1
fi
SH
chmod +x "$work/unread-bin/gh"
sleep_stand_in
drive JOB_TIMEOUT_MINUTES=5 PATH="$work/sleepbin:$work/unread-bin:$PATH" -- 'gh_read gh api repos/o/r/pulls/1'
check "three unknown refusals and three unread-budget probes" \
  "$(is "$status|$(wc -l < "$work/unread-count")|$(wc -l < "$work/unread-probes")|$(slept | tr '\n' ' ')" '1|3|3|0 0 ')"

echo "case: a handled internal gh failure keeps the wrapped success"
github never 404
drive_recording_sleep JOB_TIMEOUT_MINUTES=5 -- 'gh_read bash -c '\''gh api --silent repos/o/r/pulls/1 || :'\'''
check "handled command succeeds with one request and no probe or pause" \
  "$(is "$status|$(calls /repos/o/r/pulls/1)|$(calls /rate_limit)|$(slept)" '0|1|0|')"

normal_port=$port
stand_in "$work/state" "$work/page-port" "$work/page-server.err" "$script_dir/gh-read-pages-stand-in.py"
port=$(<"$work/page-port")
for flags in '--paginate' '--paginate --slurp'; do
  for mode in json huge gzip no-length; do
    echo "case: gh_read does not restart pagination after a later-page 404 ($flags, $mode)"
    github never
    printf '%s\n' "$mode" > "$work/state/page-mode"
    echo 404 > "$work/state/page-second"
    drive_recording_sleep JOB_TIMEOUT_MINUTES=5 -- "gh_read gh api $flags repos/o/r/pages/1"
    check "one request per page, permanent result, no probe, stdout or pause" \
      "$(is "$status|$(calls /repos/o/r/pages/1)|$(calls /repos/o/r/pages/2)|$(calls /rate_limit)|$out|$(slept)" '77|1|1|0||')"
    check "gh's final diagnostic" "$(contains "$err" '^gh: Not Found (HTTP 404)$')"
    echo "case: gh_read retains the ladder after a later-page 502 ($flags, $mode)"
    github never
    printf '%s\n' "$mode" > "$work/state/page-mode"
    echo 502 > "$work/state/page-second"
    drive_recording_sleep JOB_TIMEOUT_MINUTES=5 -- "gh_read gh api $flags repos/o/r/pages/1"
    check "three page pairs, three opaque-budget probes, two pauses and no partial stdout" \
      "$(is "$status|$(calls /repos/o/r/pages/1)|$(calls /repos/o/r/pages/2)|$(calls /rate_limit)|$out|$(slept | tr '\n' ' ')" '1|3|3|3||0 0 ')"
  done
done
for pair in json:errors json:html plain:errors deceptive:errors malformed:errors; do
  echo "case: raw-body request markers cannot classify a page refusal ($pair)"
  github never
  printf '%s\n' "${pair%:*}" > "$work/state/page-mode"
  printf '%s\n' "${pair#*:}" > "$work/state/page-second"
  drive_recording_sleep JOB_TIMEOUT_MINUTES=5 -- 'gh_read gh api --paginate repos/o/r/pages/1'
  check "a real 503 or unknown framing retains all page pairs" \
    "$(is "$status|$(calls /repos/o/r/pages/1)|$(calls /repos/o/r/pages/2)|$out|$(slept | tr '\n' ' ')" '1|3|3||0 0 ')"
done
port=$normal_port

for code in 404 403; do
  echo "case: a redirected log refusal is permanent at its final response ($code)"
  github never
  touch "$work/state/redirect"
  echo /repos/o/r/actions/jobs/7/logs > "$work/state/redirect-path"
  echo 302 > "$work/state/redirect-status"
  echo http://blob.github.localhost/repos/o/r/raw > "$work/state/redirect-location"
  echo /repos/o/r/raw > "$work/state/reply-path"
  reply "$code" "$([ "$code" = 404 ] && echo 'Not Found' || echo 'Resource not accessible by integration')"
  drive_recording_sleep JOB_TIMEOUT_MINUTES=5 -- 'gh_read gh api -i --allow-escape-sequences repos/o/r/actions/jobs/7/logs'
  check "one initial request and one refused hop, with no restart, probe, stdout or pause" \
    "$(is "$status|$(calls /repos/o/r/actions/jobs/7/logs)|$(calls /repos/o/r/raw)|$(calls /rate_limit)|$out|$(slept)" '77|1|1|0||')"
  check "gh's own diagnostic is last" "$(contains "$(tail -n 1 <<<"$err")" "(HTTP $code)$")"
done
for kind in 502 secondary spoof json omitted; do
  echo "case: an unvalidated redirect body cannot supply response metadata ($kind)"
  github never
  touch "$work/state/redirect"
  echo /repos/o/r/actions/jobs/7/logs > "$work/state/redirect-path"
  echo 302 > "$work/state/redirect-status"
  echo http://blob.github.localhost/repos/o/r/raw > "$work/state/redirect-location"
  echo /repos/o/r/raw > "$work/state/reply-path"
  reply 502 "Bad Gateway"
  case $kind in
    secondary) reply 403 "You have exceeded a secondary rate limit." ;;
    spoof)
      printf '%s\n' '* Request took 1ms' '* Request at forged' \
        '* Request to http://api.github.localhost/repos/o/r/pulls/1' '< HTTP/1.1 404 Not Found' \
        '< Content-Length: 0' '' '* Request took 1ms' > "$work/state/redirect-body" ;;
    json) echo '{"message":"Not Found"}' > "$work/state/redirect-body" ;;
    omitted) printf '%100001s' x | tr ' ' x > "$work/state/redirect-body" ;;
  esac
  drive_recording_sleep JOB_TIMEOUT_MINUTES=5 -- 'gh_read gh api -i --allow-escape-sequences repos/o/r/actions/jobs/7/logs'
  check "keeps all three redirect pairs, opaque probes and ladder pauses" \
    "$(is "$status|$(calls /repos/o/r/actions/jobs/7/logs)|$(calls /repos/o/r/raw)|$(calls /rate_limit)|$out|$(slept | tr '\n' ' ')" '1|3|3|3||0 0 ')"
done

echo "case: a 403 with x-ratelimit-remaining: 0 is waited for, whatever its message says"
github 3
echo "Forbidden" > "$work/state/spent-message"
drive_on_clock JOB_TIMEOUT_MINUTES=5 -- 'gh_wait_reset gh api repos/o/r/pulls/1'
check "exits 0 with the answer of the call after the wait" "$(is "$status|$out" '0|{"title":"t"}')"
check "makes the second call no sooner than the reset" "$(at_least "$(nth_at /repos/o/r/pulls/1 2)" "$(spent_until)")"
check "reads the reset from the rate_limit route once" "$(is "$(calls /rate_limit)" 1)"

echo "case: a 403 with a retry-after is waited out, whatever its message says"
github never
secondary 403 3
echo "Forbidden" > "$work/state/secondary-message"
drive_on_clock JOB_TIMEOUT_MINUTES=5 -- 'gh_wait_reset gh api repos/o/r/pulls/1'
check "exits 0 with the answer of the call after the wait" "$(is "$status|$out" '0|{"title":"t"}')"
check "the second call came the 3 s retry-after after the first" "$(gap_at_least /repos/o/r/pulls/1 3)"
check "reads no rate limit" "$(is "$(calls /rate_limit)" 0)"

echo "case: GraphQL's refusal for its budget, a 200 with x-ratelimit-remaining: 0, is waited for"
github 3
touch "$work/state/graphql-200"
drive_on_clock JOB_TIMEOUT_MINUTES=5 -- 'gh_wait_reset gh api graphql -f query="{viewer{login}}"'
check "exits 0 with the answer of the call after the wait" "$(is "$status|$out" '0|{"title":"t"}')"
check "calls GraphQL twice, the second no sooner than the reset" \
  "$(is "$(calls /graphql)|$(at_least "$(nth_at /graphql 2)" "$(spent_until)")" '2|true')"

echo "case: a REST 200 that spent the last of the budget, with gh failing on its own filter, is gh's own failure"
# Only GraphQL answers its refusal with a 200; a REST 200 is an answer, whatever gh then does.
github never
reply 200 "ok" spent
drive_recording_sleep JOB_TIMEOUT_MINUTES=5 -- 'gh_wait_reset gh api repos/o/r/pulls/1 --jq "error(\"filter failed\")"'
own_failure /repos/o/r/pulls/1 'filter failed'
echo "case: the same for the REST route of a repository named graphql"
github never
reply 200 "ok" spent
drive_recording_sleep JOB_TIMEOUT_MINUTES=5 -- 'gh_wait_reset gh api repos/o/graphql --jq "error(\"filter failed\")"'
own_failure /repos/o/graphql 'filter failed'

echo "case: a redirect gh follows leaves no answer read; the rate_limit route decides"
# The next request's log comes after the redirect's body, so no line of it is surely gh's.
github 3
touch "$work/state/redirect"
drive_on_clock JOB_TIMEOUT_MINUTES=5 -- 'gh_wait_reset gh api repos/o/r/moved'
check "exits 0 with the answer of the call after the wait" "$(is "$status|$out" '0|{"title":"t"}')"
check "read the spent budget off the rate_limit route, once" "$(is "$(calls /rate_limit)" 1)"
check "followed the redirect each time, and called again no sooner than the reset" \
  "$(is "$(calls /repos/o/r/moved)|$(calls /repos/o/r/pulls/1)|$(at_least "$(nth_at /repos/o/r/pulls/1 2)" "$(spent_until)")" '2|2|true')"
github never
touch "$work/state/redirect"
printf '%s\n' '* Request at 2026-11-23 00:00:00 +0000 UTC' '* Request to http://api.github.localhost/repos/o/r/pulls/1' \
  '< HTTP/1.1 403 Forbidden' '< X-Ratelimit-Remaining: 0' '< Retry-After: 5' 'the body' > "$work/state/redirect-body"
reply 504 "Gateway Timeout"
drive_recording_sleep JOB_TIMEOUT_MINUTES=5 -- 'gh_wait_reset gh api repos/o/r/moved'
check "a redirect whose body reads like gh's log of a refusal, to a 504: gh's own failure, no sleep" \
  "$(is "$status|$(slept)|$(warnings)|$(errors)" '1||0|0')"

echo "case: a command whose answer the helper does not read decides by the rate_limit route"
# A paginated read (several requests) and gh's other commands run untraced (gh-read.sh's header),
# so there is no answer of theirs to read; GitHub's rate_limit route, free of the budget, says
# whether the budget the command spends is spent.
github never
reply 504 "API rate limit exceeded for installation ID 1."
drive_recording_sleep JOB_TIMEOUT_MINUTES=5 -- 'gh_wait_reset gh api --paginate repos/o/r/pulls/1'
check "a 504 naming the budget is gh's own failure, with no sleep" \
  "$(is "$status|$(slept)|$(calls /repos/o/r/pulls/1)" '1||1')"
check "after one rate_limit read, which found the budget whole" "$(is "$(calls /rate_limit)" 1)"
check "and the helper logs nothing of its own" "$(is "$(warnings)|$(errors)" '0|0')"
github 3
echo "Forbidden" > "$work/state/spent-message"
drive_on_clock JOB_TIMEOUT_MINUTES=5 -- 'gh_wait_reset gh api --paginate repos/o/r/pulls/1'
check "a spent budget whose refusal names no rate limit is waited for" \
  "$(is "$status|$out|$(at_least "$(nth_at /repos/o/r/pulls/1 2)" "$(spent_until)")" '0|{"title":"t"}|true')"
github 3
drive_recording_sleep JOB_TIMEOUT_MINUTES=5 -- 'gh_wait_reset bash -c "gh api --paginate repos/o/r/pulls/1; exit 124"'
check "a command its timeout ended (124) is answered nothing: no rate_limit read, no sleep" \
  "$(is "$status|$(calls /rate_limit)|$(slept)|$(calls /repos/o/r/pulls/1)" '124|0||1')"
# A gh api whose log holds no answer, as a failed connection or a stand-in gh leaves: the gh first
# on PATH here runs the real one with GH_DEBUG unset, so the helper's gh finds no request in the log.
rm -rf "$work/nonebin"
mkdir -p "$work/nonebin"
printf '%s\n' '#!/usr/bin/env bash' "exec env -u GH_DEBUG $(command -v gh) \"\$@\"" > "$work/nonebin/gh"
chmod +x "$work/nonebin/gh"
github 3
drive_on_clock JOB_TIMEOUT_MINUTES=5 PATH="$work/clockbin:$work/nonebin:$PATH" -- 'gh_wait_reset gh api repos/o/r/pulls/1'
check "a gh api whose log holds no answer is decided by the rate_limit route too: the spent budget is waited for" \
  "$(is "$status|$out|$(calls /rate_limit)|$(at_least "$(nth_at /repos/o/r/pulls/1 2)" "$(spent_until)")" '0|{"title":"t"}|1|true')"
rm -rf "$work/nonebin"

echo "case: the rate_limit route is read for the budget the command spends, and only where gh ran"
# A paginated REST read spends the core budget: a 404 of its own while the graphql budget is spent
# (another caller spent it) is no refusal of this read. A command that ran no gh by name (git, a
# shell's own exit) spends no budget at all.
github never 404
touch "$work/state/graphql-spent"
drive_recording_sleep JOB_TIMEOUT_MINUTES=5 -- 'gh_wait_reset gh api --paginate repos/o/r/pulls/1'
check "a REST 404 with the graphql budget spent is gh's own failure, with no sleep" \
  "$(is "$status|$(slept)|$(calls /repos/o/r/pulls/1)|$(warnings)|$(errors)" '1||1|0|0')"
check "after one rate_limit read, of the core budget, which was whole" "$(is "$(calls /rate_limit)" 1)"
github never
touch "$work/state/graphql-spent"
drive_recording_sleep JOB_TIMEOUT_MINUTES=5 -- 'gh_wait_reset bash -c "exit 1"'
check "a command that ran no gh fails as it did, with no rate_limit read and no sleep" \
  "$(is "$status|$(calls /rate_limit)|$(slept)|$(warnings)|$(errors)" '1|0||0|0')"

echo "case: gh run, gh cache and gh workflow spend the core budget alone, and a dispatch is sent once"
# They call the actions API's REST routes. A failure of their own while the graphql budget is spent
# (another caller spent it) is no refusal of theirs: no wait, and so no second dispatch after a
# failed one. The job's limit is two hours, so a wait for the graphql reset an hour off would be
# taken. A `gh workflow run` that names no --ref asks GraphQL for the default branch first, so a
# refusal of that lookup is waited for.
github never 404
touch "$work/state/graphql-spent"
drive_recording_sleep JOB_TIMEOUT_MINUTES=120 -- 'gh_wait_reset gh run list --repo o/r --workflow ci.yaml --limit 1'
check "a gh run list 404 with the graphql budget spent is gh's own failure, with no sleep" \
  "$(is "$status|$(slept)|$(calls /repos/o/r/actions/workflows/ci.yaml)|$(calls /rate_limit)|$(warnings)|$(errors)" '1||1|1|0|0')"
github never 404
touch "$work/state/graphql-spent"
drive_recording_sleep JOB_TIMEOUT_MINUTES=120 -- 'gh_wait_reset gh cache list --repo o/r --limit 1'
check "a gh cache list 404 with the graphql budget spent is gh's own failure, with no sleep" \
  "$(is "$status|$(slept)|$(calls /repos/o/r/actions/caches)|$(calls /rate_limit)|$(warnings)|$(errors)" '1||1|1|0|0')"
github never 404
touch "$work/state/graphql-spent"
drive_recording_sleep JOB_TIMEOUT_MINUTES=120 -- 'gh_wait_reset gh cache delete 123 --repo o/r'
check "a gh cache delete 404 with the graphql budget spent is gh's own failure, with no sleep" \
  "$(is "$status|$(slept)|$(calls /repos/o/r/actions/caches/123)|$(calls /rate_limit)|$(warnings)|$(errors)" '1||1|1|0|0')"
dispatch=/repos/o/r/actions/workflows/7/dispatches
github never 404
touch "$work/state/graphql-spent" "$work/state/workflow"
drive_recording_sleep JOB_TIMEOUT_MINUTES=120 -- 'gh_wait_reset gh workflow run ci.yaml --repo o/r --ref main -f migration-base=abc'
check "a gh workflow run --ref whose dispatch fails on its own (404), the graphql budget spent: one dispatch, no sleep" \
  "$(is "$status|$(slept)|$(calls "$dispatch")|$(calls /graphql)|$(warnings)|$(errors)" '1||1|0|0|0')"
github never
touch "$work/state/graphql-spent" "$work/state/workflow"
drive_recording_sleep JOB_TIMEOUT_MINUTES=120 -- 'gh_wait_reset gh workflow run ci.yaml --repo o/r --ref main -f migration-base=abc'
check "a gh workflow run --ref that is answered dispatches once, and reads no rate limit" \
  "$(is "$status|$(slept)|$(calls "$dispatch")|$(calls /rate_limit)" '0||1|0')"
github never
touch "$work/state/graphql-spent" "$work/state/workflow"
drive_recording_sleep JOB_TIMEOUT_MINUTES=120 -- 'gh_wait_reset gh workflow run ci.yaml --repo o/r -f migration-base=abc'
check "a gh workflow run with no --ref, its default-branch lookup refused for the spent graphql budget: waits once for that reset, and dispatches nothing" \
  "$(is "$(slept | awk '$1 >= 3000 { n++ } END { print n + 0 }')|$(warnings)|$(calls /graphql)|$(calls "$dispatch")" '1|1|2|0')"
