#!/usr/bin/env bash
# Sourced by gh-read.test.sh for its rate cases: the warnings and the report gh-read.sh writes
# from the rate headers of the answers it reads (its header, "What it reports, and when it warns").
# The harness owns work, its stand-in servers, drive helpers and test-lib.sh's counters.
#
# A case's expected lines come from the stand-in's own record of the rate headers it served
# (`served`, gh-read-stand-in.py's header), not from what gh-read.sh read, and each case shows the
# stand-in served what it plants. Each case runs as a job of its own: a new RUNNER_TEMP.
#
# Not executable: the harness sources it after its own set -euo pipefail and test-lib.sh.
# shellcheck disable=SC2034,SC2154 # work, script_dir and results belong to the harness; case variables are shared

mkdir -p "$work/ratebin"
# answer-rate <remaining> <limit> <resource> <reset>: the rate headers of the stand-in's next 200s
# (body-headers) and replies (reply-headers), used the limit less the remaining.
{
  printf '#!/usr/bin/env bash\nstate=%q\n' "$work/state"
  cat <<'SH'
printf 'x-ratelimit-limit: %s\nx-ratelimit-remaining: %s\nx-ratelimit-used: %s\nx-ratelimit-reset: %s\nx-ratelimit-resource: %s\n' \
  "$2" "$1" "$(($2 - $1))" "$4" "$3" | tee "$state/reply-headers" > "$state/body-headers"
SH
} > "$work/ratebin/answer-rate"
# clock-at <epoch>: the stand-in's clock, and so its answers' Date, reads <epoch> now.
{
  printf '#!/usr/bin/env bash\nstate=%q\nreal_date=%q\n' "$work/state" "$(command -v date)"
  cat <<'SH'
echo "$(($1 - $("$real_date" +%s)))" > "$state/clock-offset.next"
mv "$state/clock-offset.next" "$state/clock-offset"
SH
} > "$work/ratebin/clock-at"
chmod +x "$work/ratebin/answer-rate" "$work/ratebin/clock-at"

# rate_case <name>: this case's GitHub, whole, answering 200 with {"title": "t"}; a new job's
# RUNNER_TEMP; and the stand-in's clock at the middle of the next UTC hour, so the answers of a
# case that crosses no hour itself share one. Sets `mid` (that time) and `reset` (20 minutes on).
rate_case() {
  echo "case: $1"
  github never
  rm -rf "$work/runner-temp"
  mkdir "$work/runner-temp"
  mid=$((($(date +%s) / 3600 + 1) * 3600 + 1800))
  "$work/ratebin/clock-at" "$mid"
  reset=$((mid + 1200))
}
drive_rate() { drive RUNNER_TEMP="$work/runner-temp" PATH="$work/ratebin:$PATH" "$@"; }

rate_warnings() { grep '^gh-read\.sh: rate warning: ' <<<"$err" || true; }
reports() { grep '^gh-read\.sh: rate report: ' <<<"$err" || true; }
lines() { if [ -z "$1" ]; then echo 0; else wc -l <<<"$1" | tr -d ' '; fi; }
requests() { wc -l < "$work/state/log" | tr -d ' '; }
served() { cat "$work/state/served" 2> /dev/null || true; }
# served_at <n>: the epoch of the Date of the n-th answer the stand-in served with rate headers.
served_at() { awk -v n="$1" 'NR == n { print $1 }' "$work/state/served"; }
hour_of() { date -u -d "@$(($1 - $1 % 3600))" +%Y-%m-%dT%H:00Z; }
# warning <budget> <resource> <remaining> <limit> <threshold> <reset> <at>, and report_line with
# the same arguments: the lines gh-read.sh's header gives.
warning() {
  printf 'gh-read.sh: rate warning: budget=%s resource=%s remaining=%s limit=%s used=%s threshold=%s reset=%s at=%s' \
    "$1" "$2" "$3" "$4" "$(($4 - $3))" "$5" "$(utc "$6")" "$(utc "$7")"
}
report_line() {
  printf 'gh-read.sh: rate report: budget=%s resource=%s hour=%s lowest_remaining=%s limit=%s used=%s threshold=%s reset=%s at=%s' \
    "$1" "$2" "$(hour_of "$7")" "$3" "$4" "$(($4 - $3))" "$5" "$(utc "$6")" "$(utc "$7")"
}
# expected_reports <budget> <percent>: one script run's report lines, from the stand-in's served
# record alone: for each resource and UTC hour of the answers' Date, the first answer of the
# lowest remaining, its threshold <percent> of its limit rounded up. With nothing served it gives a
# line no report matches, so a case that served nothing cannot pass on two empty texts.
expected_reports() {
  local hour resource remaining limit at reset
  if ! [ -s "$work/state/served" ]; then
    echo "the stand-in served no rate headers"
    return 0
  fi
  while read -r hour resource remaining limit reset at; do
    report_line "$1" "$resource" "$remaining" "$limit" "$(((limit * $2 + 99) / 100))" "$reset" "$at"
    echo
  done < <(awk '{
      split("", h)
      for (i = 3; i <= NF; i++) { split($i, kv, "="); h[kv[1]] = kv[2] }
      hour = $1 - $1 % 3600
      key = h["x-ratelimit-resource"] " " hour
      if (!(key in low) || h["x-ratelimit-remaining"] + 0 < low[key]) {
        low[key] = h["x-ratelimit-remaining"] + 0
        row[key] = hour " " h["x-ratelimit-resource"] " " h["x-ratelimit-remaining"] " " h["x-ratelimit-limit"] " " h["x-ratelimit-reset"] " " $1
      }
    }
    END { for (key in row) print row[key] }' "$work/state/served" | sort -k1,1n -k2,2)
}

rate_case "an answer below 20% of its limit warns once in the job, one at or above it does not, and the script run reports its lowest"
drive_rate GITHUB_ACTIONS=true RESET="$reset" -- '
  for remaining in 4000 3000 2999 120; do
    answer-rate "$remaining" 15000 core "$RESET"
    gh_read gh api repos/o/r/pulls/1
  done'
check "exits 0 with gh's four answers on stdout, and nothing else" \
  "$(is "$status|$out" '0|{"title":"t"}{"title":"t"}{"title":"t"}{"title":"t"}')"
check "the stand-in served the four rate headers" "$(is "$(lines "$(served)")" 4)"
check "one warning, for 2999, the first below 3000; none for 4000 or 3000, and none again for 120 (got $(lines "$(rate_warnings)"))" \
  "$(is "$(rate_warnings)" "$(warning actions-token core 2999 15000 3000 "$reset" "$(served_at 3)")")"
check "one report line for the four requests: the hour's lowest, as the stand-in served it" \
  "$(is "$(reports)" "$(expected_reports actions-token 20)")"
check "which is 120" "$(contains "$(reports)" ' lowest_remaining=120 limit=15000 used=14880 threshold=3000 ')"
check "four requests to GitHub and no other, none to rate_limit (got $(requests))" \
  "$(is "$(requests)|$(calls /repos/o/r/pulls/1)|$(calls /rate_limit)" '4|4|0')"
: > "$work/state/served"
drive_rate GITHUB_ACTIONS=true RESET="$reset" NEXT=$((reset + 3600)) -- '
  answer-rate 100 15000 core "$RESET"; gh_read gh api repos/o/r/pulls/1 > /dev/null
  answer-rate 50 15000 core "$NEXT"; gh_read gh api repos/o/r/pulls/1 > /dev/null'
check "a later script run of the job warns no more for that reset, and once for the next" \
  "$(is "$(rate_warnings)" "$(warning actions-token core 50 15000 3000 "$((reset + 3600))" "$(served_at 2)")")"
check "and writes its own report" "$(is "$(reports)" "$(expected_reports actions-token 20)")"

rate_case "the App installation a job names is the budget of the calls its token makes, and any other call's is UNKNOWN"
canary="ghs_ratecanary$RANDOM$RANDOM"
drive_rate GITHUB_ACTIONS=true GH_TOKEN="$canary" GH_READ_APP_TOKEN="$canary" GH_READ_APP_INSTALLATION=4242 \
  RESET="$reset" -- 'answer-rate 900 5000 graphql "$RESET"; gh_read gh api graphql -f query="{viewer{login}}"'
check "the GraphQL read is answered" "$(is "$status|$out" '0|{"title":"t"}')"
check "an answer below 20% warns, naming the installation and the graphql resource" \
  "$(is "$(rate_warnings)" "$(warning app-installation-4242 graphql 900 5000 1000 "$reset" "$(served_at 1)")")"
check "and the report names them" "$(is "$(reports)" "$(expected_reports app-installation-4242 20)")"
check "the token is in no line and in no file under the job's RUNNER_TEMP" \
  "$(is "$(contains "$out$err" "$canary")|$(grep -rl -- "$canary" "$work/runner-temp" | wc -l | tr -d ' ')" 'false|0')"
check "and no Authorization header reaches the log" "$(is "$(contains "$err" '[Aa]uthorization')" false)"
: > "$work/state/served"
drive_rate GITHUB_ACTIONS=true GH_TOKEN=ghs_another GH_READ_APP_TOKEN="$canary" GH_READ_APP_INSTALLATION=4242 \
  RESET="$reset" -- 'answer-rate 800 5000 graphql "$RESET"; gh_read gh api graphql -f query="{viewer{login}}" > /dev/null'
check "in that job, a call with another token is UNKNOWN, not the Actions token" \
  "$(is "$status|$(lines "$(served)")|$(reports)" "0|1|$(expected_reports UNKNOWN 20)")"
check "and warns apart from the installation" \
  "$(is "$(rate_warnings)" "$(warning UNKNOWN graphql 800 5000 1000 "$reset" "$(served_at 1)")")"
: > "$work/state/served"
drive_rate RESET="$reset" -- 'answer-rate 4000 15000 core "$RESET"; gh_read gh api repos/o/r/pulls/1 > /dev/null'
check "outside GitHub Actions, with no App named, a call is UNKNOWN" \
  "$(is "$status|$(lines "$(served)")|$(reports)" "0|1|$(expected_reports UNKNOWN 20)")"
: > "$work/state/served"
drive_rate GITHUB_ACTIONS=true RESET="$reset" -- 'answer-rate 4000 15000 core "$RESET"; gh_read gh api repos/o/r/pulls/1 > /dev/null'
check "and in a job that names no App, the Actions token" \
  "$(is "$status|$(lines "$(served)")|$(reports)" "0|1|$(expected_reports actions-token 20)")"

rate_case "a script run whose answers cross a UTC hour reports each hour's own lowest"
boundary=$((mid + 1800))
"$work/ratebin/clock-at" $((boundary - 60))
drive_rate GITHUB_ACTIONS=true RESET="$reset" AFTER=$((boundary + 60)) -- '
  answer-rate 9000 15000 core "$RESET"; gh_read gh api repos/o/r/pulls/1 > /dev/null
  answer-rate 8000 15000 core "$RESET"; gh_read gh api repos/o/r/pulls/1 > /dev/null
  clock-at "$AFTER"
  answer-rate 7000 15000 core "$RESET"; gh_read gh api repos/o/r/pulls/1 > /dev/null
  answer-rate 7500 15000 core "$RESET"; gh_read gh api repos/o/r/pulls/1 > /dev/null'
check "the stand-in served two answers on each side of the hour" \
  "$(is "$(awk -v b="$boundary" '{ print ($1 < b ? "before" : "after") }' "$work/state/served" | tr '\n' ' ')" 'before before after after ')"
check "two report lines, one for each hour, as the stand-in served them" \
  "$(is "$(reports)" "$(expected_reports actions-token 20)")"
check "the first hour's lowest is 8000 and the second's 7000" \
  "$(is "$(reports | sed -E 's/.* hour=([^ ]*) lowest_remaining=([0-9]*) .*/\1 \2/' | tr '\n' ' ')" \
    "$(hour_of $((boundary - 60))) 8000 $(hour_of $((boundary + 60))) 7000 ")"
check "and nothing above 20% warns" "$(is "$(lines "$(rate_warnings)")" 0)"

for percent in 50 0050; do
  rate_case "a job that sets a higher threshold ($percent) warns below it"
  drive_rate GITHUB_ACTIONS=true GH_READ_WARN_PERCENT="$percent" RESET="$reset" -- '
    for remaining in 7500 7499; do
      answer-rate "$remaining" 15000 core "$RESET"; gh_read gh api repos/o/r/pulls/1 > /dev/null
    done'
  check "one warning, for 7499, below 50% (7500); none at it" \
    "$(is "$(rate_warnings)" "$(warning actions-token core 7499 15000 7500 "$reset" "$(served_at 2)")")"
  check "and the report gives that threshold" "$(is "$(reports)" "$(expected_reports actions-token 50)")"
done

for percent in 5 lots; do
  rate_case "a job that sets a lower threshold ($percent) still warns below 20%"
  drive_rate GITHUB_ACTIONS=true GH_READ_WARN_PERCENT="$percent" RESET="$reset" -- '
    for remaining in 3000 2999; do
      answer-rate "$remaining" 15000 core "$RESET"; gh_read gh api repos/o/r/pulls/1 > /dev/null
    done'
  check "one warning, for 2999, below 20% (3000); none at it" \
    "$(is "$(rate_warnings)" "$(warning actions-token core 2999 15000 3000 "$reset" "$(served_at 2)")")"
  check "and the report gives 20%'s threshold" "$(is "$(reports)" "$(expected_reports actions-token 20)")"
done
for percent in 150 1000; do
  rate_case "a job's threshold above 100% ($percent) is the whole limit"
  drive_rate GITHUB_ACTIONS=true GH_READ_WARN_PERCENT="$percent" RESET="$reset" -- '
    for remaining in 15000 14999; do
      answer-rate "$remaining" 15000 core "$RESET"; gh_read gh api repos/o/r/pulls/1 > /dev/null
    done'
  check "one warning, for 14999, below the limit; none for a whole budget" \
    "$(is "$(rate_warnings)" "$(warning actions-token core 14999 15000 15000 "$reset" "$(served_at 2)")")"
  check "and the report gives the limit as its threshold" "$(is "$(reports)" "$(expected_reports actions-token 100)")"
done

# Callers can replace their EXIT trap without losing the rate report.
cat > "$work/later-trap.sh" <<'SH'
set -euo pipefail
shopt -s inherit_errexit
source "$GH_READ"
text=$(mktemp -d)
work=$(mktemp -d)
echo "$text $work" > "$RUNNER_TEMP/dirs"
trap 'rm -rf "$text" "$work"; echo "the first EXIT trap ran" >&2' EXIT
answer-rate 5000 15000 core "$RESET"
gh_read gh api repos/o/r/pulls/1 > /dev/null
keyed=$(mktemp -d)
trap 'status=$?; rm -rf "$text" "$work" "$keyed"; echo "the second EXIT trap ran, seeing $status" >&2' EXIT
answer-rate 4000 15000 core "$RESET"
gh_read gh api repos/o/r/pulls/1 > /dev/null
echo "the script's stdout"
exit 3
SH
rate_case "a caller that sets and then replaces its EXIT trap after sourcing still reports, once, and keeps its trap and its status"
drive_rate GITHUB_ACTIONS=true RESET="$reset" -- 'bash "$PWD/later-trap.sh"'
check "exits 3 with its own stdout" "$(is "$status|$out" "3|the script's stdout")"
check "one report line, the run's lowest, as the stand-in served it" \
  "$(is "$(reports)" "$(expected_reports actions-token 20)")"
check "its second trap ran, seeing the status it exits with, and its first did not" \
  "$(is "$(contains "$err" '^the second EXIT trap ran, seeing 3$')|$(contains "$err" 'the first EXIT trap ran')" 'true|false')"
check "the report came before the caller's trap" \
  "$(is "$(grep -n -e '^gh-read\.sh: rate report: ' -e '^the second EXIT trap' <<<"$err" | cut -d: -f2 | tr '\n' '|')" \
    'gh-read.sh|the second EXIT trap ran, seeing 3|')"
read -r text_dir work_dir < "$work/runner-temp/dirs"
check "and the directories its trap removes are gone" "$(is "$([ -e "$text_dir" ] || [ -e "$work_dir" ] && echo left || echo gone)" gone)"
cat > "$work/earlier-trap.sh" <<'SH'
set -euo pipefail
trap 'echo "the EXIT trap set before sourcing ran, seeing $?" >&2' EXIT
source "$GH_READ"
answer-rate 6000 15000 core "$RESET"
gh_read gh api repos/o/r/pulls/1 > /dev/null
false
SH
: > "$work/state/served"
drive_rate GITHUB_ACTIONS=true RESET="$reset" -- 'bash "$PWD/earlier-trap.sh"'
check "a trap set before sourcing still runs after the report, seeing the status of the failed command" \
  "$(is "$status|$(lines "$(reports)")|$(contains "$err" '^the EXIT trap set before sourcing ran, seeing 1$')" '1|1|true')"
cat > "$work/reset-trap.sh" <<'SH'
set -euo pipefail
source "$GH_READ"
trap 'echo "the EXIT and TERM trap ran" >&2' EXIT TERM
trap - EXIT
answer-rate 6500 15000 core "$RESET"
gh_read gh api repos/o/r/pulls/1 > /dev/null
trap -p TERM >&2
SH
: > "$work/state/served"
drive_rate GITHUB_ACTIONS=true RESET="$reset" -- 'bash "$PWD/reset-trap.sh"'
check "a trap set for EXIT and TERM at once, then reset for EXIT, keeps its TERM trap" \
  "$(is "$status|$(contains "$err" "^trap -- 'echo \"the EXIT and TERM trap ran\" >&2' SIGTERM$")" '0|true')"
check "and the report, once, and not the caller's EXIT command" \
  "$(is "$(reports)|$(contains "$err" '^the EXIT and TERM trap ran$')" "$(expected_reports actions-token 20)|false")"
cat > "$work/trap-forms.sh" <<'SH'
set -euo pipefail
source "$GH_READ"
answer-rate 6500 15000 core "$RESET"
gh_read gh api repos/o/r/pulls/1 > /dev/null
trap 'echo "the first EXIT trap ran, seeing $?" >&2' EXIT
saved=$(trap -p EXIT)
echo "saved ${#saved} bytes" >&2
# trap -p in a here-string runs in grep's own process, which holds no trap: read it here first.
trap 'echo "the trap set for signal 00 ran" >&2' 00
held=$(trap -p EXIT)
if grep -q 'signal 00' <<<"$held"; then echo "signal 00 set the EXIT trap" >&2; fi
for _ in 1 2 3 4 5; do
  eval "$saved"
  saved=$(trap -p EXIT)
done
echo "saved again ${#saved} bytes" >&2
exit 4
SH
: > "$work/state/served"
drive_rate GITHUB_ACTIONS=true RESET="$reset" -- 'bash "$PWD/trap-forms.sh"'
check "the builtin reads a signal named 00 as EXIT" \
  "$(is "$status|$(contains "$err" '^signal 00 set the EXIT trap$')" '4|true')"
first_size=$(sed -n 's/^saved \([0-9]*\) bytes$/\1/p' <<<"$err")
check "a trap saved with trap -p and set again five times stays the size it was (${first_size:-no} bytes)" \
  "$(is "${first_size:+read}|$(sed -n 's/^saved again \([0-9]*\) bytes$/\1/p' <<<"$err")" "read|$first_size")"
check "and the trap it saved, set again, runs once after the report, seeing the exit status" \
  "$(is "$(reports)|$(grep -c '^the first EXIT trap ran, seeing 4$' <<<"$err")|$(contains "$err" 'signal 00 ran')" \
    "$(expected_reports actions-token 20)|1|false")"
cat > "$work/trap-zero.sh" <<'SH'
set -euo pipefail
source "$GH_READ"
answer-rate 6500 15000 core "$RESET"
gh_read gh api repos/o/r/pulls/1 > /dev/null
trap 'echo "the EXIT trap ran" >&2' EXIT
trap 0 EXIT
exit 7
SH
: > "$work/state/served"
drive_rate GITHUB_ACTIONS=true RESET="$reset" -- 'bash "$PWD/trap-zero.sh"'
check "trap 0 EXIT resets EXIT, as the builtin reads it: the script exits 7 with its report alone" \
  "$(is "$status|$(reports)|$(contains "$err" 'EXIT trap ran\|not found')" "7|$(expected_reports actions-token 20)|false")"
cat > "$work/subshell-traps.sh" <<'SH'
set -euo pipefail
trap 'echo "the script EXIT trap ran" >&2' EXIT
answer=$(source "$GH_READ"; answer-rate 6000 15000 core "$RESET"; gh_read gh api repos/o/r/pulls/1)
echo "the substitution took $answer" >&2
status=0
(
  trap 'echo "the subshell EXIT trap ran, seeing $?" >&2' EXIT
  source "$GH_READ"
  answer-rate 5000 15000 core "$RESET"
  gh_read gh api repos/o/r/pulls/1 > /dev/null
  exit 7
) || status=$?
echo "the subshell exited $status" >&2
SH
: > "$work/state/served"
drive_rate GITHUB_ACTIONS=true RESET="$reset" -- 'bash "$PWD/subshell-traps.sh"'
check "a command substitution that sources gh-read.sh runs not the script's EXIT trap, which runs once at the end" \
  "$(is "$status|$(grep -c '^the script EXIT trap ran$' <<<"$err")|$(tail -n 1 <<<"$err")" '0|1|the script EXIT trap ran')"
check "a subshell's own EXIT trap, set before it sources gh-read.sh, runs after its report with its status" \
  "$(is "$(grep -A1 'lowest_remaining=5000' <<<"$err" | tail -n 1)|$(contains "$err" '^the subshell exited 7$')" \
    'the subshell EXIT trap ran, seeing 7|true')"
check "each wrote its own report" \
  "$(is "$(reports)" "$(report_line actions-token core 6000 15000 3000 "$reset" "$(served_at 1)")
$(report_line actions-token core 5000 15000 3000 "$reset" "$(served_at 2)")")"

rate_case "post-check-run.sh, whose EXIT trap comes after it sources gh-read.sh, reports once with its stdout and status as before"
sha=0000000000000000000000000000000000000000
printf '%s\n' '{"html_url": "https://example.invalid/runs/1"}' > "$work/state/body"
echo "a summary" > "$work/summary.md"
post_env=(GITHUB_ACTIONS=true RESET="$reset" GITHUB_REPOSITORY=o/r HEAD_SHA="$sha" CHECK_NAME=ci-ok
  CONCLUSION=success TITLE=t SUMMARY_FILE="$work/summary.md" DETAILS_URL=https://example.invalid/job
  EXTERNAL_ID=quality-report:1 POST="$script_dir/post-check-run.sh")
drive_rate "${post_env[@]}" -- 'answer-rate 1000 15000 core "$RESET"; "$POST"'
check "exits 0 and prints what it posted" \
  "$(is "$status|$out" "0|posted ci-ok (success) on $sha: https://example.invalid/runs/1")"
check "one warning" "$(is "$(rate_warnings)" "$(warning actions-token core 1000 15000 3000 "$reset" "$(served_at 1)")")"
check "one report line" "$(is "$(reports)" "$(expected_reports actions-token 20)")"
check "and one request, the post (got $(requests))" "$(is "$(requests)|$(calls /repos/o/r/check-runs)" '1|1')"
rate_case "post-check-run.sh refused at every attempt reports once, over its three attempts"
reply 422 "Validation Failed"
drive_rate "${post_env[@]}" -- 'answer-rate 1000 15000 core "$RESET"; "$POST"'
check "exits 1, naming the refusal on stdout as before" \
  "$(is "$status|$out" "1|::error::GitHub refused the ci-ok check run on $sha at every attempt gh-read.sh made")"
check "three posts, each answered with the rate headers" "$(is "$(calls /repos/o/r/check-runs)|$(lines "$(served)")" '3|3')"
check "one warning and one report line" \
  "$(is "$(rate_warnings)|$(reports)" "$(warning actions-token core 1000 15000 3000 "$reset" "$(served_at 1)")|$(expected_reports actions-token 20)")"

# The title checker refuses NOT_FOUND without logging the response or dropping its rate report.
rate_case "a refused title read reports its rate headers once and preserves failure"
printf '%s\n' '{"data":{"repository":{"pullRequest":null}},"errors":[{"type":"NOT_FOUND","path":["repository","pullRequest"],"message":"Could not resolve to a PullRequest with the number of 7."}]}' \
  > "$work/state/body"
printf '%s\n' '{"pull_request":{"number":7}}' \
  > "$work/event.json"
drive_rate GITHUB_ACTIONS=true RESET="$reset" GITHUB_EVENT_PATH="$work/event.json" GITHUB_REPOSITORY=o/r \
  CHECK="$script_dir/check-pr-text.sh" -- 'answer-rate 900 5000 graphql "$RESET"; "$CHECK"'
check "exits 1 with nothing on stdout, after one request" "$(is "$status|$out|$(requests)" '1||1')"
check "one warning" "$(is "$(rate_warnings)" "$(warning actions-token graphql 900 5000 1000 "$reset" "$(served_at 1)")")"
check "one report line" "$(is "$(reports)" "$(expected_reports actions-token 20)")"
check "the error names the pull request without printing the API response" \
  "$(contains "$err" "^::error::GitHub's GraphQL API could not read the title of #7\$")"

echo "case: a title read is retried after GitHub's GraphQL budget resets"
title_env=(GITHUB_EVENT_PATH="$work/event.json" GITHUB_REPOSITORY=o/r CHECK="$script_dir/check-pr-text.sh")
github 60
touch "$work/state/graphql-200"
printf '%s\n' '{"data":{"repository":{"pullRequest":{"title":"fix: keep the inbox order zebracorn-fixture"}}}}' \
  > "$work/state/body"
drive_on_clock JOB_TIMEOUT_MINUTES=5 "${title_env[@]}" -- '"$CHECK"'
check "the title check passes after the retry" "$(is "$status|$out" '0|')"
check "it makes two GraphQL calls, the second no sooner than the reset" \
  "$(is "$(calls /graphql)|$(at_least "$(nth_at /graphql 2)" "$(spent_until)")" '2|true')"
check "it prints no title" "$(is "$(contains "$err" 'zebracorn-fixture')" false)"

echo "case: a title read whose budget resets past the step limit is refused"
github 600
touch "$work/state/graphql-200"
drive_recording_sleep JOB_TIMEOUT_MINUTES=10 STEP_TIMEOUT_MINUTES=1 "${title_env[@]}" -- '"$CHECK"'
check "it fails after one GraphQL call without sleeping" \
  "$(is "$status|$out|$(calls /graphql)|$(slept)" '1||1|')"
check "the error names the step limit and the pull request" \
  "$(is "$(contains "$err" 'past this step.s limit')|$(contains "$err" 'could not read the title of #7')" 'true|true')"

cat > "$work/double-source.sh" <<'SH'
set -euo pipefail
source "$GH_READ"
source "$GH_READ"
answer-rate 6000 15000 core "$RESET"
gh_read gh api repos/o/r/pulls/1 > /dev/null
(
  trap 'echo "the subshell EXIT trap ran" >&2' EXIT
  source "$GH_READ"
  answer-rate 5000 15000 core "$RESET"
  gh_read gh api repos/o/r/pulls/1 > /dev/null
)
bash -c 'source "$GH_READ"; answer-rate 4000 15000 core "$RESET"; gh_read gh api repos/o/r/pulls/1 > /dev/null'
SH
rate_case "a script that sources gh-read.sh twice, and again in a subshell with an EXIT trap of its own, is one script run; a script it runs is another"
drive_rate GITHUB_ACTIONS=true RESET="$reset" -- 'bash "$PWD/double-source.sh"'
check "exits 0, its subshell's EXIT trap run" "$(is "$status|$(contains "$err" '^the subshell EXIT trap ran$')" '0|true')"
check "two report lines: the child script's at its end, then the script's own, its subshell's answer the lowest" \
  "$(is "$(reports)" "$(report_line actions-token core 4000 15000 3000 "$reset" "$(served_at 3)")
$(report_line actions-token core 5000 15000 3000 "$reset" "$(served_at 2)")")"

rate_case "command substitutions, a subshell and a pipeline add to the script run's one report, and stdout stays the caller's"
drive_rate GITHUB_ACTIONS=true RESET="$reset" -- '
  answer-rate 6000 15000 core "$RESET"; first=$(gh_read gh api repos/o/r/pulls/1)
  answer-rate 5500 15000 core "$RESET"; (gh_read gh api repos/o/r/pulls/1 > /dev/null)
  answer-rate 5000 15000 core "$RESET"; gh_read gh api repos/o/r/pulls/1 | wc -c > /dev/null
  printf "%s|" "$first"'
check "exits 0 with the captured answer alone on stdout" "$(is "$status|$out" '0|{"title":"t"}|')"
check "one report line, the lowest of the three" "$(is "$(reports)" "$(expected_reports actions-token 20)")"
cat > "$work/payload-caller.sh" <<'SH'
set -euo pipefail
source "$GH_READ"
answer-rate 4500 15000 core "$RESET"
gh_read gh api repos/o/r/pulls/1 > /dev/null
echo "$RUNNER_TEMP/pull-request-event-1.json"
SH
: > "$work/state/served"
drive_rate GITHUB_ACTIONS=true RESET="$reset" -- 'payloads=$(bash "$PWD/payload-caller.sh"); printf "%s" "$payloads"'
check "a script whose stdout its caller takes, as pr-title-check.sh takes find-pr-payload.sh's, keeps it" \
  "$(is "$status|$out" "0|$work/runner-temp/pull-request-event-1.json")"
check "and its report reaches the log" "$(is "$(reports)" "$(expected_reports actions-token 20)")"
: > "$work/state/served"
drive_rate GITHUB_ACTIONS=true RESET="$reset" -- \
  'bash -c '\''x=$(source "$GH_READ"; answer-rate 4000 15000 core "$RESET"; gh_read gh api repos/o/r/pulls/1); printf "%s" "$x"'\'''
check "a command substitution that alone sources gh-read.sh is a script run, and reports once" \
  "$(is "$status|$out|$(reports)" "0|{\"title\":\"t\"}|$(expected_reports actions-token 20)")"

for paginate in --paginate --paginate=true; do
  rate_case "a paginated read ($paginate), which gh-read.sh does not read as one answer, warns and reports nothing"
  drive_rate GITHUB_ACTIONS=true RESET="$reset" PAGINATE="$paginate" -- \
    'answer-rate 10 15000 core "$RESET"; gh_read gh api "$PAGINATE" repos/o/r/pulls/1'
  check "it is answered" "$(is "$status|$out" '0|{"title":"t"}')"
  check "the stand-in served it a remaining of 10" "$(contains "$(served)" ' x-ratelimit-remaining=10 ')"
  check "and no warning or report came of it" "$(is "$(rate_warnings)$(reports)" '')"
done
rate_case "a gh run list refused for good, traced for that alone, warns and reports nothing"
touch "$work/state/workflow"
reply 403 "Resource not accessible by integration"
echo /repos/o/r/actions/workflows/7/runs > "$work/state/reply-path"
drive_rate GITHUB_ACTIONS=true RESET="$reset" -- \
  'answer-rate 5 15000 core "$RESET"; gh_read gh run list --repo o/r --workflow ci.yaml --limit 1'
check "it stops at the permanent refusal, after one runs request" \
  "$(is "$status|$(calls /repos/o/r/actions/workflows/7/runs)" '77|1')"
check "the stand-in served it a remaining of 5" "$(contains "$(served)" ' x-ratelimit-remaining=5 ')"
check "and no warning or report came of it" "$(is "$(rate_warnings)$(reports)" '')"

rate_case "a refusal for a spent budget warns: its remaining is 0"
echo 3600 > "$work/state/spend-for"
drive_rate GITHUB_ACTIONS=true JOB_TIMEOUT_MINUTES=1 -- 'gh_wait_reset gh api repos/o/r/pulls/1'
check "it fails by name, as before" "$(is "$status|$(errors)" '75|1')"
check "one warning, 0 of 15000" "$(is "$(rate_warnings)" "$(warning actions-token core 0 15000 3000 "$(spent_until)" "$(served_at 1)")")"
check "and the report's lowest is 0" "$(is "$(reports)" "$(expected_reports actions-token 20)")"

# The call gh_wait_reset makes once it has waited out a reset is read like any other: its answer
# here names another resource, so it has a warning and a report line of its own.
rate_case "the call made after waiting out a reset is read and reported too"
# The job's limit is read off the real clock, so this case's stand-in clock starts at it.
rm -f "$work/state/clock-offset"
echo 3 > "$work/state/spend-for"
drive_rate GITHUB_ACTIONS=true JOB_TIMEOUT_MINUTES=5 RESET="$reset" PATH="$work/clockbin:$work/ratebin:$PATH" -- \
  'answer-rate 2500 15000 search "$RESET"; gh_wait_reset gh api repos/o/r/pulls/1'
check "it waits, then is answered by its second request" \
  "$(is "$status|$out|$(calls /repos/o/r/pulls/1)|$(lines "$(served)")" '0|{"title":"t"}|2|2')"
check "a warning for the refusal and one for the answer after the wait" \
  "$(is "$(rate_warnings)" "$(warning actions-token core 0 15000 3000 "$(spent_until)" "$(served_at 1)")
$(warning actions-token search 2500 15000 3000 "$reset" "$(served_at 2)")")"
check "and a report line for each" "$(is "$(reports)" "$(expected_reports actions-token 20)")"

rate_case "an answer without a Date is timed by this host's clock"
touch "$work/state/no-date"
before=$(date +%s)
drive_rate GITHUB_ACTIONS=true RESET="$reset" -- 'answer-rate 6000 15000 core "$RESET"; gh_read gh api repos/o/r/pulls/1 > /dev/null'
after=$(date +%s)
at=$(date -u -d "$(reports | sed -E 's/.* at=([^ ]*)$/\1/')" +%s 2> /dev/null || echo 0)
check "one report line, timed within the drive by this host's clock, not the stand-in's an hour on" \
  "$(is "$(lines "$(reports)")|$(at_least "$at" "$before")|$(at_least "$after" "$at")" '1|true|true')"

rate_case "the lines reach the script run's stderr, not the stderr a caller gives one call"
drive_rate GITHUB_ACTIONS=true RESET="$reset" -- '
  answer-rate 100 15000 core "$RESET"
  gh_wait_reset --stderr "$PWD/words" gh api repos/o/r/pulls/1 > /dev/null 2> /dev/null
  printf "%s" "$(cat "$PWD/words")"'
check "the file that holds gh's words for the caller holds none of them" \
  "$(is "$status|$(contains "$out" '^gh-read\.sh:')" '0|false')"
check "the warning and the report still reach the log" \
  "$(is "$(lines "$(rate_warnings)")|$(lines "$(reports)")" '1|1')"
rm -f "$work/words" "$work/summary.md" "$work/event.json" \
  "$work"/{later-trap,earlier-trap,reset-trap,trap-forms,trap-zero,subshell-traps,double-source,payload-caller}.sh
rm -rf "$work/runner-temp"
