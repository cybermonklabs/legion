#!/usr/bin/env bash
# Tests for gh-read.sh: gh_wait_reset, which waits out a spent API budget when its reset falls
# before the job's or the step's limit and fails by name when it does not, gh_read's ladder,
# which takes each attempt through it, the run's deadline (GH_READ_DEADLINE) and the read that
# waits for no spent budget (GH_READ_NO_BUDGET_WAIT), which bound both, and gh_read_conditional,
# the one conditional request of a poll.
#
# Every case runs the real gh against a stand-in GitHub, a local HTTP server
# (.github/scripts/gh-read-stand-in.py), so the answers the helper reads, their status and
# headers, are the ones gh gets. gh reaches it as GitHub's local host (GH_HOST=github.localhost,
# which gh calls over plain http at api.github.localhost) through HTTP_PROXY, and
# gh_read_conditional's curl reaches the same server as GITHUB_API_URL=http://api.github.localhost
# through http_proxy, so the stand-in's log counts the requests of both. The server spends the
# repository's budget at the first route a case calls, for as many seconds as the case asks, so
# the refusal does not hang on how fast gh starts on a loaded machine: until then it answers every
# route 403 with x-ratelimit-remaining: 0, x-ratelimit-reset: that epoch and GitHub's own message,
# and its rate_limit route reports the core budget at 0 with that reset; after it, a route answers
# what the case asked for (a body, or a 404).
#
# The helper reads the job's start and the step's start off the process tree, as the Runner.Worker
# process GitHub's runner starts for each job and that process's child, the step's shell. A case
# runs the helper in a bash under a stand-in Runner.Worker (bash under that name), so the job
# starts when the case does. The last case reads the real one, on a GitHub runner only.
#
# Run from anywhere: .github/scripts/gh-read.test.sh
# CI runs it in ci.yaml's test job.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
work=$(mktemp -d)
servers=()
# `|| true`: a stand-in already gone makes kill fail, and under set -e the trap would stop there,
# leave $work behind and exit 1.
trap '[ ${#servers[@]} -eq 0 ] || kill "${servers[@]}" 2>/dev/null || true; rm -rf "$work"' EXIT

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

if ! command -v gh > /dev/null; then
  echo "gh-read.test.sh needs gh on PATH: every case runs the real gh against the stand-in GitHub" >&2
  exit 1
fi

# The stand-in GitHub is .github/scripts/gh-read-stand-in.py: its header names the files a case
# writes to its state directory ($work/state here) and what each makes it answer.

stand_in() {
  if [ -n "${3:-}" ]; then
    python3 "$script_dir/gh-read-stand-in.py" "$1" "$2" 2> "$3" &
  else
    python3 "$script_dir/gh-read-stand-in.py" "$1" "$2" &
  fi
  servers+=("$!")
  for _ in $(seq 50); do
    [ -s "$2" ] && return
    sleep 0.1
  done
  echo "the stand-in GitHub wrote no port" >&2
  exit 1
}

mkdir -p "$work/state" "$work/bin" "$work/gh-config"
stand_in "$work/state" "$work/port"
port=$(<"$work/port")

# The stand-in runner process: bash under the name GitHub's runner starts each job as.
ln -s "$(command -v bash)" "$work/bin/Runner.Worker"

# github <spend for seconds|never> [<answer>]: this case's GitHub. `never` leaves the budget
# whole; a number spends it, at the case's first route request, until that many seconds after it.
# The answer once the budget is back is a 200 with {"title": "t"} unless the case names 404. The
# log starts empty.
github() {
  rm -f "$work/state"/*
  [ "$1" = never ] || echo "$1" > "$work/state/spend-for"
  echo "${2:-200}" > "$work/state/answer"
  echo '{"title": "t"}' > "$work/state/body"
  : > "$work/state/log"
}

drive() {
  local worker=yes
  local -a assignments=()
  if [ "$1" = --no-worker ]; then
    worker=''
    shift
  fi
  while [ "$1" != -- ]; do
    assignments+=("$1")
    shift
  done
  shift
  local -a command=(bash -c "source \"\$GH_READ\"; $1")
  # `; exit` keeps the stand-in worker a process of its own: a `-c` holding one command alone
  # would exec it, and the worker would be gone from the tree the helper reads.
  [ -z "$worker" ] || command=("$work/bin/Runner.Worker" -c '"$@"; exit $?' worker "${command[@]}")
  set +e
  out=$(cd "$work" && env -u JOB_TIMEOUT_MINUTES -u STEP_TIMEOUT_MINUTES -u GITHUB_TOKEN \
    -u GH_READ_DEADLINE -u GH_READ_NO_BUDGET_WAIT \
    GH_READ="$script_dir/gh-read.sh" GH_HOST=github.localhost GH_TOKEN=t \
    GITHUB_API_URL=http://api.github.localhost \
    GH_CONFIG_DIR="$work/gh-config" GH_NO_UPDATE_NOTIFIER=1 GH_PROMPT_DISABLED=1 \
    HTTP_PROXY="http://127.0.0.1:$port" http_proxy="http://127.0.0.1:$port" NO_PROXY= no_proxy= \
    GH_RETRY_SECONDS=0 "${assignments[@]}" "${command[@]}" 2> "$work/err")
  status=$?
  set -e
  err=$(<"$work/err")
}

# calls <path>: how many requests the stand-in GitHub read for that path.
calls() { awk -v path="$1" '$3 == path' "$work/state/log" | wc -l | tr -d ' '; }
# nth_at <path> <n>: the epoch (whole seconds) of the n-th request for that path.
nth_at() { awk -v path="$1" -v n="$2" '$3 == path && ++seen == n { split($1, t, "."); print t[1] }' "$work/state/log"; }
spent_until() { cat "$work/state/spent-until"; }
utc() { date -u -d "@$1" +%Y-%m-%dT%H:%M:%SZ; }
errors() { grep -c '^::error::' <<<"$err" || true; }
warnings() { grep -c '^::warning::' <<<"$err" || true; }
at_least() { [ "$1" -ge "$2" ] && echo true || echo false; }
below() { [ "$1" -lt "$2" ] && echo true || echo false; }
# refusals: how many requests the stand-in refused for the secondary limit.
refusals() { [ -f "$work/state/refused" ] && wc -l < "$work/state/refused" | tr -d ' ' || echo 0; }
# gap_at_least <path> <seconds>: whether the second request for that path came at least that many
# seconds after the first, by the stand-in's own clock.
gap_at_least() {
  awk -v path="$1" -v want="$2" '$3 == path { t[++n] = $1 } END { print (n >= 2 && t[2] - t[1] >= want) ? "true" : "false" }' \
    "$work/state/log"
}
# logged_wait_names <pattern>: whether the helper logged no wait (a host slower than the wait has
# none left to sleep and logs none, gh-read.sh's header) or exactly one, matching the pattern.
logged_wait_names() {
  { [ "$(warnings)" -eq 0 ] || { [ "$(warnings)" -eq 1 ] && grep -q -e "$1" <<<"$err"; }; } && echo true || echo false
}

mkdir -p "$work/clockbin"
{
  printf '#!/usr/bin/env bash\nset -euo pipefail\nstate=%q\nreal_sleep=%q\n' "$work/state" "$(command -v sleep)"
  cat <<'SH'
if ! [[ $# -eq 1 && $1 =~ ^[0-9]+$ ]]; then
  echo "the stand-in clock's sleep takes whole seconds, not '$*'" >&2
  exit 2
fi
# A second of real time before the clock moves: a helper that did not wait for its sleep (one
# that sent it to the background) makes its next call inside that second, before the clock has
# moved, and the stand-in refuses it as a real GitHub would.
"$real_sleep" 1
offset=$(cat "$state/clock-offset" 2>/dev/null || echo 0)
echo "$((offset + $1))" > "$state/clock-offset.next"
mv "$state/clock-offset.next" "$state/clock-offset"
SH
} > "$work/clockbin/sleep"
{
  printf '#!/usr/bin/env bash\nstate=%q\nreal_date=%q\n' "$work/state" "$(command -v date)"
  cat <<'SH'
offset=$(cat "$state/clock-offset" 2>/dev/null || echo 0)
case "$*" in
  +%s) echo "$(($("$real_date" +%s) + offset))" ;;
  +%s.%N)
    now=$("$real_date" +%s.%N)
    echo "$((${now%.*} + offset)).${now#*.}"
    ;;
  *) exec "$real_date" "$@" ;;
esac
SH
} > "$work/clockbin/date"
chmod +x "$work/clockbin/sleep" "$work/clockbin/date"
# drive_on_clock <as for drive>: drive with the stand-in clock's sleep and date first on PATH, so a
# wait the helper sleeps takes a second and a call it makes after the wait reaches the stand-in that
# many seconds later by the stand-in's clock. The case's `github` starts the clock at the real time.
drive_on_clock() { drive PATH="$work/clockbin:$PATH" "$@"; }

echo "case: a spent budget whose reset falls before the job's limit is waited out"
# The wait's line is logged when the helper sleeps; a host slower than the 10 s window has nothing
# left to sleep and logs none (gh-read.sh's header). So these rows, and the like rows below, read the
# wait off the stand-in's clock (the second call comes no sooner than the reset) and read the line
# only when one was logged.
github 10
drive_on_clock JOB_TIMEOUT_MINUTES=5 -- 'gh_wait_reset gh api repos/o/r/pulls/1'
reset=$(spent_until)
check "exits 0" "$(is "$status" 0)"
check "prints the answer of the call it made after the wait" "$(is "$out" '{"title":"t"}')"
check "calls the route twice: refused, then answered" "$(is "$(calls /repos/o/r/pulls/1)" 2)"
check "reads the reset from the rate_limit route once" "$(is "$(calls /rate_limit)" 1)"
check "makes the second call no sooner than the reset" "$(at_least "$(nth_at /repos/o/r/pulls/1 2)" "$reset")"
check "logs at most one line about the wait, naming the reset and the job's limit" \
  "$(logged_wait_names "^::warning::the API budget is spent until $(utc "$reset"); waiting [0-9]* s for it, within this job's limit at ")"
check "and fails nothing" "$(is "$(errors)" 0)"
check "gh's own words for the refusal stay in the log, once: the answered call printed none" \
  "$(is "$(grep -c 'API rate limit exceeded for installation ID 1' <<<"$err")" 1)"

# The rows above read the wait's line only when one was logged, since a slow host may have no wait
# left to sleep. These two hold a wait the helper sleeps to its line: the wait is an hour off under a
# two-hour limit, so the helper sleeps on any host, and a stand-in sleep first on PATH records the
# seconds and returns at once. The seconds are the hour less the time the helper took to decide, so
# the rows hold them to the hour less ten minutes, which no host takes.
# sleep_stand_in: a sleep for the next drive that records its arguments in $work/sleepbin/slept.
sleep_stand_in() {
  rm -rf "$work/sleepbin"
  mkdir -p "$work/sleepbin"
  printf '%s\n' '#!/usr/bin/env bash' 'printf "%s\n" "$*" >> "$(dirname "$0")/slept"' > "$work/sleepbin/sleep"
  chmod +x "$work/sleepbin/sleep"
}
slept() { cat "$work/sleepbin/slept" 2>/dev/null; }
# drive_recording_sleep <as for drive>: drive with that stand-in sleep first on PATH, so a case that
# must not sleep reads whether the helper slept from the record, not from the time it took.
drive_recording_sleep() {
  sleep_stand_in
  if [ "$1" = --no-worker ]; then
    shift
    drive --no-worker PATH="$work/sleepbin:$PATH" "$@"
  else
    drive PATH="$work/sleepbin:$PATH" "$@"
  fi
}

echo "case: a wait the helper sleeps is logged, naming the reset and the seconds it sleeps"
github 3600
sleep_stand_in
drive JOB_TIMEOUT_MINUTES=120 PATH="$work/sleepbin:$PATH" -- 'gh_wait_reset gh api repos/o/r/pulls/1'
check "the helper slept once, for the hour to the reset" \
  "$([[ $(slept) =~ ^[0-9]+$ ]] && [ "$(slept)" -ge 3000 ] && echo true || echo false)"
check "and logged that wait, once, naming the reset, the seconds and the job's limit" \
  "$(is "$(grep -c "^::warning::the API budget is spent until $(utc "$(spent_until)"); waiting $(slept) s for it, within this job's limit at " <<<"$err")|$(warnings)" '1|1')"
check "then failed by name, the budget still spent after the wait" \
  "$(is "$status|$(contains "$err" '^::error::the API budget is still spent after the wait')" '75|true')"

echo "case: a secondary wait the helper sleeps is logged, naming the retry-after and the seconds it sleeps"
github never
echo "403 3600" > "$work/state/secondary"
sleep_stand_in
drive JOB_TIMEOUT_MINUTES=120 PATH="$work/sleepbin:$PATH" -- 'gh_wait_reset gh api repos/o/r/pulls/1'
check "the helper slept once, for the hour GitHub asked for" \
  "$([[ $(slept) =~ ^[0-9]+$ ]] && [ "$(slept)" -ge 3000 ] && echo true || echo false)"
check "and logged that wait, once, naming the retry-after, the seconds and the job's limit" \
  "$(is "$(grep -c "^::warning::GitHub's secondary rate limit asks this call to wait 3600 s (its retry-after), until .*; waiting $(slept) s for it, within this job's limit at " <<<"$err")|$(warnings)" '1|1')"
check "then answered the call after it" "$(is "$status|$out" '0|{"title":"t"}')"
rm -rf "$work/sleepbin"

# A case that must not wait spends the budget for a minute or more, so a wait would take that
# long, and reads from a stand-in sleep's record that the helper never slept.
echo "case: a spent budget whose reset falls past the job's limit fails by name at once"
github 3600
drive_recording_sleep JOB_TIMEOUT_MINUTES=1 -- 'gh_wait_reset gh api repos/o/r/pulls/1'
check "fails" "$(is "$status" 75)"
check "with no sleep" "$(is "$(slept)" '')"
check "calls the route once" "$(is "$(calls /repos/o/r/pulls/1)" 1)"
check "prints exactly one error" "$(is "$(errors)" 1)"
check "naming the reset and the limit" \
  "$(contains "$err" "^::error::the API budget is spent until $(utc "$(spent_until)"), past this job's limit at ")"
check "and nothing on stdout" "$(is "$out" '')"

echo "case: a reset before the limit but inside the margin is not waited for"
# The margin is the time the call and the rest of the step still need after the wait: a reset 40 s
# away under a one-minute limit leaves less than the 30 s margin. With no margin this case sleeps
# 40 s.
github 40
drive_recording_sleep JOB_TIMEOUT_MINUTES=1 -- 'gh_wait_reset gh api repos/o/r/pulls/1'
check "fails" "$(is "$status" 75)"
check "with no sleep" "$(is "$(slept)" '')"
check "naming the limit it would outlive" "$(contains "$err" "past this job's limit at ")"

echo "case: a limit that has already passed is not waited for"
github 60
drive_recording_sleep JOB_TIMEOUT_MINUTES=0 -- 'gh_wait_reset gh api repos/o/r/pulls/1'
check "fails" "$(is "$status" 75)"
check "with no sleep" "$(is "$(slept)" '')"
check "naming the limit" "$(contains "$err" "past this job's limit at ")"

echo "case: a step limit tighter than the job's binds"
github 60
drive_recording_sleep JOB_TIMEOUT_MINUTES=10 STEP_TIMEOUT_MINUTES=0 -- 'gh_wait_reset gh api repos/o/r/pulls/1'
check "fails" "$(is "$status" 75)"
check "with no sleep" "$(is "$(slept)" '')"
check "naming the step's limit" "$(contains "$err" "past this step's limit at ")"

echo "case: a step limit alone is a limit"
github 10
drive_on_clock STEP_TIMEOUT_MINUTES=5 -- 'gh_wait_reset gh api repos/o/r/pulls/1'
check "waits and passes" "$(is "$status|$out" '0|{"title":"t"}')"
check "any wait it logs is held to the step's limit" "$(logged_wait_names "within this step's limit at ")"
github 60
drive STEP_TIMEOUT_MINUTES=0 -- 'gh_wait_reset gh api repos/o/r/pulls/1'
check "and binds: a reset past it fails by name, naming the step's limit" \
  "$(is "$status|$(contains "$err" "past this step's limit at ")" '75|true')"

echo "case: a plain 404 fails as it did before"
github never 404
drive JOB_TIMEOUT_MINUTES=5 -- 'gh_wait_reset gh api repos/o/r/pulls/1'
check "exits as gh does" "$(is "$status" 1)"
check "gh's words reach stderr" "$(contains "$err" '^gh: Not Found (HTTP 404)$')"
check "withholds the error body from stdout" "$(is "$out" '')"
check "reads no rate limit" "$(is "$(calls /rate_limit)" 0)"
check "calls once" "$(is "$(calls /repos/o/r/pulls/1)" 1)"
check "logs nothing of its own" "$(is "$(warnings)|$(errors)" '0|0')"

echo "case: a failed gh read whose partial stdout looks like an empty list"
mkdir "$work/fail-bin"
printf '#!/usr/bin/env bash\nprintf "[]\\n"\nexit 42\n' > "$work/fail-bin/gh"
chmod +x "$work/fail-bin/gh"
drive PATH="$work/fail-bin:$PATH" -- 'gh_wait_reset gh api --paginate repos/o/r/pulls'
check "exits as gh does and withholds the partial list (got $status|$out)" "$(is "$status|$out" '42|')"
check "names the command that could not provide a complete response" \
  "$(contains "$err" 'gh-read.sh: gh exited 42 without writing to stderr')"
rm "$work/fail-bin/gh"

echo "case: a call that succeeds passes through untouched"
github never
drive JOB_TIMEOUT_MINUTES=5 -- 'gh_wait_reset gh api repos/o/r/pulls/1'
check "exits 0" "$(is "$status" 0)"
check "prints gh's stdout" "$(is "$out" '{"title":"t"}')"
check "and no stderr" "$(is "$err" '')"
check "reads no rate limit" "$(is "$(calls /rate_limit)" 0)"

echo "case: a successful GitHub response whose saved output cannot be read"
printf '%s\n' '#!/usr/bin/env bash' 'case "$1" in */out) exit 42 ;; esac' \
  "exec $(type -P cat) \"\$@\"" > "$work/fail-bin/cat"
chmod +x "$work/fail-bin/cat"
github never
drive PATH="$work/fail-bin:$PATH" -- 'if response=$(gh_wait_reset gh api repos/o/r/pulls/1); then rc=0; else rc=$?; fi; printf "%s|%s" "$rc" "$response"'
check "the conditional caller gets a failure, not a clean empty read (got $out)" "$(is "$out" '42|')"
check "names the saved GitHub response" "$(contains "$err" 'gh-read.sh: could not read the saved output of gh (exit 42)')"

echo "case: the caller's stdin reaches gh, as with a bare gh (gh api --input -)"
github never
drive JOB_TIMEOUT_MINUTES=5 -- 'printf "%s" "{\"title\":\"from stdin\"}" | gh_wait_reset gh api --method PATCH repos/o/r/pulls/1 --input -'
check "exits 0" "$(is "$status" 0)"
check "the stand-in got the body from stdin" "$(contains "$(cat "$work/state/bodies" 2> /dev/null)" '"title":"from stdin"')"
github never
drive JOB_TIMEOUT_MINUTES=5 -- 'gh_wait_reset gh api repos/o/r/pulls/1 <&-'
check "and a caller that closed stdin still gets its answer, and no word on stderr" \
  "$(is "$status|$out|$(calls /repos/o/r/pulls/1)|$err" '0|{"title":"t"}|1|')"

echo "case: a step that names no limit does not wait"
github 60
drive_recording_sleep -- 'gh_wait_reset gh api repos/o/r/pulls/1'
check "fails" "$(is "$status" 75)"
check "with no sleep" "$(is "$(slept)" '')"
check "naming the reset and the variable it lacks" \
  "$(contains "$err" "^::error::the API budget is spent until $(utc "$(spent_until)"), and this step names no time limit to wait within (JOB_TIMEOUT_MINUTES is not set)")"

echo "case: a limit that is no whole number of minutes does not wait"
github 60
drive_recording_sleep JOB_TIMEOUT_MINUTES=ten -- 'gh_wait_reset gh api repos/o/r/pulls/1'
check "fails" "$(is "$status" 75)"
check "with no sleep" "$(is "$(slept)" '')"
check "naming the value" "$(contains "$err" "JOB_TIMEOUT_MINUTES is 'ten', not a whole number of minutes")"

echo "case: no Runner.Worker among the step's parents, so no start to measure from"
if [ "${GITHUB_ACTIONS:-}" = true ]; then
  # On a runner the real Runner.Worker is an ancestor of every process this harness starts.
  echo "  SKIP: on a GitHub runner every process of this harness runs under its job's Runner.Worker"
else
  github 60
  drive_recording_sleep --no-worker JOB_TIMEOUT_MINUTES=5 -- 'gh_wait_reset gh api repos/o/r/pulls/1'
  check "fails" "$(is "$status" 75)"
  check "with no sleep" "$(is "$(slept)" '')"
  check "naming why" "$(contains "$err" 'no Runner.Worker process is among its parents')"
fi

# Every script that calls the helper runs under set -euo pipefail, most with inherit_errexit: a
# refused run inside the helper must not end the caller before the helper decides.
strict='set -euo pipefail; shopt -s inherit_errexit;'
echo "case: a caller under set -e still gets the wait"
github 3
drive_on_clock JOB_TIMEOUT_MINUTES=5 -- "$strict"' gh_wait_reset gh api repos/o/r/pulls/1 > answer; cat answer'
check "exits 0" "$(is "$status" 0)"
check "with the answer after the wait" "$(is "$out" '{"title":"t"}')"
check "having called the route twice" "$(is "$(calls /repos/o/r/pulls/1)" 2)"

echo "case: a caller under set -e gets gh's own status for a 404, and stops there"
github never 404
drive JOB_TIMEOUT_MINUTES=5 -- "$strict"' gh_wait_reset gh api repos/o/r/pulls/1 > answer; echo reached'
check "exits as gh does" "$(is "$status" 1)"
check "and runs nothing after the call" "$(is "$(contains "$out" reached)" false)"

echo "case: a caller under set -e stops at a budget spent past the limit, named"
github 3600
drive JOB_TIMEOUT_MINUTES=1 -- "$strict"' x=$(gh_wait_reset gh api repos/o/r/pulls/1); echo reached'
check "exits with the helper's status" "$(is "$status" 75)"
check "naming it" "$(contains "$err" '^::error::the API budget is spent until ')"
check "and runs nothing after the call" "$(is "$(contains "$out" reached)" false)"

echo "case: the budget is spent again when the wait ends"
github 2
touch "$work/state/always-spent"
drive_on_clock JOB_TIMEOUT_MINUTES=5 -- 'gh_wait_reset gh api repos/o/r/pulls/1'
check "fails" "$(is "$status" 75)"
check "after waiting once" "$(is "$(calls /repos/o/r/pulls/1)" 2)"
check "naming it" "$(contains "$err" "^::error::the API budget is still spent after the wait for its reset at $(utc "$(spent_until)")")"

echo "case: --stderr keeps the deciding call's words in a file and the helper's own lines in the log"
github 10 404
drive_on_clock JOB_TIMEOUT_MINUTES=5 -- 'gh_wait_reset --stderr "$PWD/words" gh api repos/o/r/pulls/1 > body; echo "status=$?"; cat words'
check "the call after the wait decides" "$(contains "$out" '^status=1$')"
check "the file holds that call's words" "$(contains "$out" '^gh: Not Found (HTTP 404)$')"
check "and not the refusal's" "$(is "$(contains "$out" 'rate limit exceeded')" false)"
check "the call after the wait came no sooner than the reset" "$(at_least "$(nth_at /repos/o/r/pulls/1 2)" "$(spent_until)")"
check "and any wait it logged reached the log" "$(logged_wait_names '^::warning::the API budget is spent until ')"
rm -f "$work/words"

echo "case: gh_read takes its attempt through the wait"
github 3
drive_on_clock JOB_TIMEOUT_MINUTES=5 -- 'gh_read gh api repos/o/r/pulls/1'
check "exits 0" "$(is "$status" 0)"
check "prints the answer" "$(is "$out" '{"title":"t"}')"
check "calls the route twice" "$(is "$(calls /repos/o/r/pulls/1)" 2)"

echo "case: gh_read stops its ladder on a budget it cannot wait for"
github 3600
drive JOB_TIMEOUT_MINUTES=1 -- 'gh_read gh api repos/o/r/pulls/1'
check "fails with the helper's status" "$(is "$status" 75)"
check "calls the route once, not three times" "$(is "$(calls /repos/o/r/pulls/1)" 1)"

echo "case: gh_read still climbs its ladder on any other refusal"
github never 404
drive JOB_TIMEOUT_MINUTES=5 -- 'gh_read gh api repos/o/r/pulls/1'
check "fails" "$(is "$status" 1)"
check "after three attempts" "$(is "$(calls /repos/o/r/pulls/1)" 3)"

# A secondary rate limit spends no budget: GitHub's answer names how long to wait in a retry-after
# header. Its documentation asks for at least a minute where the answer names none, but such an
# answer is told apart from any other 403 by its message alone, which the helper does not read
# (the case below).
# secondary <status> <retry-after|none> [always]: this case's GitHub refuses the first route call
# (every route call, with `always`) for a secondary rate limit.
secondary() {
  echo "$1 $2" > "$work/state/secondary"
  [ "${3:-}" != always ] || touch "$work/state/secondary-always"
}
reply() {
  echo "$1 $2" > "$work/state/reply"
  [ "${3:-}" != spent ] ||
    printf 'x-ratelimit-remaining: 0\nx-ratelimit-reset: %s\n' "$(($(date +%s) + 3600))" > "$work/state/reply-headers"
}
own_failure() {
  check "exits as gh does" "$(is "$status" 1)"
  check "with no sleep" "$(is "$(slept)" '')"
  check "calls once" "$(is "$(calls "$1")" 1)"
  check "reads no rate limit" "$(is "$(calls /rate_limit)" 0)"
  check "gh's words reach stderr" "$(contains "$err" "$2")"
  check "and the helper logs nothing of its own" "$(is "$(warnings)|$(errors)" '0|0')"
}

echo "case: a secondary rate limit's retry-after is waited out"
github never
secondary 429 3
drive_on_clock JOB_TIMEOUT_MINUTES=5 -- 'gh_wait_reset gh api repos/o/r/pulls/1'
check "exits 0" "$(is "$status" 0)"
check "prints the answer of the call after the wait" "$(is "$out" '{"title":"t"}')"
check "calls the route twice" "$(is "$(calls /repos/o/r/pulls/1)" 2)"
check "reads no rate limit, since no budget is spent" "$(is "$(calls /rate_limit)" 0)"
check "waits the 3 s GitHub asked for, not a minute" \
  "$(is "$(gap_at_least /repos/o/r/pulls/1 3)|$(gap_at_least /repos/o/r/pulls/1 60)" 'true|false')"
check "logs at most one line about the wait, naming the retry-after and the job's limit" \
  "$(logged_wait_names "^::warning::GitHub's secondary rate limit asks this call to wait 3 s (its retry-after), until .*, within this job's limit at ")"
check "gh's own words for the refusal stay in the log, once" \
  "$(is "$(grep -c 'secondary rate limit.* (HTTP 429)$' <<<"$err")" 1)"
check "and none of gh's request trace does" "$(is "$(contains "$err" '^\* Request\|^< \|^> ')" false)"

echo "case: a 403 that names a secondary rate limit, with no retry-after and the budget whole, is gh's own failure"
# Its status and headers are a plain 403's, and the helper decides a rate limit from those alone:
# the message is the server's text. The ladder (gh_read), or the caller, decides what comes next.
github never
secondary 403 none
drive_recording_sleep JOB_TIMEOUT_MINUTES=5 -- 'gh_wait_reset gh api repos/o/r/pulls/1'
own_failure /repos/o/r/pulls/1 '^gh: You have exceeded a secondary rate limit.* (HTTP 403)$'

echo "case: a secondary rate limit whose retry-after falls past the limit fails by name at once"
github never
secondary 403 3600
drive_recording_sleep JOB_TIMEOUT_MINUTES=1 -- 'gh_wait_reset gh api repos/o/r/pulls/1'
check "fails" "$(is "$status" 75)"
check "with no sleep" "$(is "$(slept)" '')"
check "calls once" "$(is "$(calls /repos/o/r/pulls/1)" 1)"
check "naming the retry-after and the limit" \
  "$(contains "$err" "^::error::GitHub's secondary rate limit asks this call to wait 3600 s (its retry-after), until .*, past this job's limit at ")"

echo "case: a secondary rate limit that refuses again after the wait fails by name"
github never
secondary 403 2 always
drive_on_clock JOB_TIMEOUT_MINUTES=5 -- 'gh_wait_reset gh api repos/o/r/pulls/1'
check "fails" "$(is "$status" 75)"
check "after waiting once" "$(is "$(calls /repos/o/r/pulls/1)" 2)"
check "naming it" "$(contains "$err" "^::error::GitHub refused this call for its rate limit again after the wait")"

echo "case: a wrapped command's answer is read through the wrapper"
# The gh on PATH while the command runs is the helper's own (gh-read.sh's header), so a wrapper
# that runs gh by name hands the helper the answer of the last gh it ran: the browser lane's bash
# wrapper, and a shell function that runs the command under timeout, as `wrap` here does.
wrap='wrap() { timeout 30 "$@"; };'
github never
secondary 403 3
drive_on_clock JOB_TIMEOUT_MINUTES=5 -- 'gh_wait_reset bash -c "gh api repos/o/r/pulls/1"'
check "a retry-after through bash -c is waited out, not a minute" \
  "$(is "$status|$out|$(gap_at_least /repos/o/r/pulls/1 3)|$(gap_at_least /repos/o/r/pulls/1 60)" '0|{"title":"t"}|true|false')"
github 3
drive_on_clock JOB_TIMEOUT_MINUTES=5 -- "$wrap"' gh_wait_reset wrap gh api repos/o/r/pulls/1'
check "a spent budget through a function that runs gh under timeout is waited for" \
  "$(is "$status|$out|$(at_least "$(nth_at /repos/o/r/pulls/1 2)" "$(spent_until)")" '0|{"title":"t"}|true')"
github never
reply 504 "API rate limit exceeded for installation ID 1."
drive_recording_sleep JOB_TIMEOUT_MINUTES=5 -- "$wrap"' gh_wait_reset wrap gh api repos/o/r/pulls/1'
check "a 504 naming the budget through the function is gh's own failure, with no sleep" \
  "$(is "$status|$(slept)|$(calls /repos/o/r/pulls/1)|$(calls /rate_limit)" '1||1|0')"
check "and gh's words through the function reach stderr" \
  "$(contains "$err" '^gh: API rate limit exceeded for installation ID 1\. (HTTP 504)$')"

echo "case: gh_read takes a secondary rate limit through the wait too"
github never
secondary 403 2
drive_on_clock JOB_TIMEOUT_MINUTES=5 -- 'gh_read gh api repos/o/r/pulls/1'
check "exits 0" "$(is "$status" 0)"
check "calls the route twice" "$(is "$(calls /repos/o/r/pulls/1)" 2)"
check "the second call came the 2 s retry-after after the first: the helper waited, the ladder would not" \
  "$(gap_at_least /repos/o/r/pulls/1 2)"

# Only the answer decides a rate limit: its status, and its x-ratelimit-remaining and retry-after
# headers, as GitHub's documentation defines each limit. The message is the server's text, which
# a gateway's 504 can carry as well as GitHub's own refusal.

echo "case: a 504 whose message names the API budget is gh's own failure"
github never
reply 504 "API rate limit exceeded for installation ID 1."
drive_recording_sleep JOB_TIMEOUT_MINUTES=5 -- 'gh_wait_reset gh api repos/o/r/pulls/1'
own_failure /repos/o/r/pulls/1 '^gh: API rate limit exceeded for installation ID 1\. (HTTP 504)$'

echo "case: a 404 that spent the last of the budget is gh's own failure"
# The call that spends the budget's last unit carries x-ratelimit-remaining: 0 with its own
# answer; only a 403, a 429 or GraphQL's 200 is a refusal.
github never
reply 404 "Not Found" spent
drive_recording_sleep JOB_TIMEOUT_MINUTES=5 -- 'gh_wait_reset gh api repos/o/r/pulls/1'
own_failure /repos/o/r/pulls/1 '^gh: Not Found (HTTP 404)$'

echo "case: a 504 whose message names a secondary rate limit is gh's own failure"
github never
reply 504 "You have exceeded a secondary rate limit. Please wait a few minutes before you try again."
drive_recording_sleep JOB_TIMEOUT_MINUTES=5 -- 'gh_wait_reset gh api repos/o/r/pulls/1'
own_failure /repos/o/r/pulls/1 '^gh: You have exceeded a secondary rate limit.* (HTTP 504)$'

echo "case: gh_read climbs its ladder for a 504 whose message names the API budget"
github never
reply 504 "API rate limit exceeded for installation ID 1."
drive_recording_sleep JOB_TIMEOUT_MINUTES=5 -- 'gh_read gh api repos/o/r/pulls/1'
check "fails as gh does" "$(is "$status" 1)"
check "after three attempts, one call each" "$(is "$(calls /repos/o/r/pulls/1)" 3)"
check "sleeping only the ladder's pauses (0 s here)" "$(is "$(slept | tr '\n' ' ')" '0 0 ')"
check "and naming no rate limit" "$(is "$(warnings)|$(errors)" '0|0')"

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

echo "case: in a Legion pane, whose gh refuses unless it is the first gh on PATH, the call goes through"
# A pane's gh (`legion gh`) exits 2 when the first gh on PATH is not its own wrapper. The helper's
# gh takes its own directory off PATH before it runs the real one; the gh first on PATH here does
# what the pane's does.
rm -rf "$work/panebin"
mkdir -p "$work/panebin"
printf '%s\n' '#!/usr/bin/env bash' \
  '[ "$(type -P gh)" = "$0" ] || { echo "the pane gh: the first gh on PATH is $(type -P gh), not this wrapper" >&2; exit 2; }' \
  "exec $(command -v gh) \"\$@\"" > "$work/panebin/gh"
chmod +x "$work/panebin/gh"
github never
drive JOB_TIMEOUT_MINUTES=5 PATH="$work/panebin:$PATH" -- 'gh_wait_reset gh api repos/o/r/pulls/1'
check "a call through the pane's gh is answered" "$(is "$status|$out|$err" '0|{"title":"t"}|')"
github never
drive JOB_TIMEOUT_MINUTES=5 PATH="$work/panebin:$PATH" -- 'gh_wait_reset bash -c "gh api --paginate repos/o/r/pulls/1"'
check "and so is one through bash -c, gh's answer unread" "$(is "$status|$out|$err" '0|{"title":"t"}|')"
rm -rf "$work/panebin"

# left_of <token>: the processes still running whose command line carries the token. It reads
# /proc with builtins alone: a `tr` forked per process took 120 s over this dev box's 22,000
# processes, longer than the 30 s hold an orphaned gh outlives the helper by, so the scan missed
# it; this one takes about half a second there.
left_of() {
  local proc left='' args=()
  for proc in /proc/[0-9]*; do
    mapfile -d '' args 2> /dev/null < "$proc/cmdline" || continue
    [[ " ${args[*]} " != *"$1"* ]] || left+="${proc#/proc/} "
  done
  echo "$left"
}

echo "case: a TERM, an INT or a HUP sent to the helper's gh alone (timeout --foreground) reaches the real gh"
# The helper's gh runs the real one as a child for `gh api`, so it passes the signal on and waits.
# The route holds its answer 30 s, and the stand-in logs the request before that hold, so one call
# logged shows the real gh had started and sent it before the signal came, 5 s in: the trap's
# forwarding is then the only thing that ends it before the hold does. The case names its request
# with a header no other process carries, and looks for it among the processes left once the
# helper has returned; -k 10 makes a helper's gh that does not end on the signal a KILL's 137.
for signal in TERM INT HUP; do
  github never
  echo 30 > "$work/state/route-delay"
  token="case-$(date +%s%N)"
  drive JOB_TIMEOUT_MINUTES=5 -- "gh_wait_reset timeout --foreground -s $signal -k 10 5 gh api repos/o/r/pulls/1 -H 'X-Case: $token'"
  check "$signal sent: the real gh had sent its request, the call exits 124 (not the KILL's 137), and no process of it is left" \
    "$(is "$(calls /repos/o/r/pulls/1)|$status|$(left_of "$token")" '1|124|')"
done

echo "case: the real gh starts with INT and QUIT at their default, not ignored"
# A background simple command starts with both ignored, and gh keeps an ignored INT until it
# installs a handler of its own, so an INT that comes first would be lost; the helper's gh starts gh
# from a subshell, whose exec does not ignore them. The gh first on PATH here records the signals it
# was started with ignored, as a process's SigIgn mask, which an exec keeps, and then runs the real
# gh; the helper takes it for the real gh.
rm -rf "$work/maskbin"
mkdir -p "$work/maskbin"
printf '%s\n' '#!/usr/bin/env bash' "awk '/^SigIgn:/ { print \$2 }' /proc/self/status > \"$work/sigign\"" \
  "exec $(command -v gh) \"\$@\"" > "$work/maskbin/gh"
chmod +x "$work/maskbin/gh"
github never
drive JOB_TIMEOUT_MINUTES=5 PATH="$work/maskbin:$PATH" -- 'gh_wait_reset gh api repos/o/r/pulls/1'
sigign=$(cat "$work/sigign" 2> /dev/null)
check "the call was answered through the recording gh" "$(is "$status|$out" '0|{"title":"t"}')"
check "and its mask was read" "$([[ $sigign =~ ^[0-9a-f]+$ ]] && echo true || echo false)"
check "with neither INT (bit 2) nor QUIT (bit 3) ignored" \
  "$([[ $sigign =~ ^[0-9a-f]+$ ]] && (( (16#$sigign & 0x6) == 0 )) && echo true || echo false)"
rm -rf "$work/maskbin" "$work/sigign"

echo "case: a KILL that ends the command leaves nothing of the helper's in TMPDIR"
github never
echo 30 > "$work/state/route-delay"
rm -rf "$work/tmpcase"
mkdir "$work/tmpcase"
drive JOB_TIMEOUT_MINUTES=5 TMPDIR="$work/tmpcase" -- 'gh_wait_reset timeout -s KILL 1 gh api repos/o/r/pulls/1'
check "exits 137, timeout's status for a KILL" "$(is "$status" 137)"
check "and TMPDIR is empty" "$(is "$(ls -A "$work/tmpcase")" '')"
rm -rf "$work/tmpcase"

# gh release view, edit and upload send a GraphQL lookup and a REST request together, so both are
# open at once. The helper reads gh's request trace (GH_DEBUG=api) for `gh api` alone, which has
# one request open at a time: a trace of two open requests let the second answer's headers and
# body through to the log, a draft release's name and body among them, ahead of release-push.sh's
# leak guard.
echo "case: gh release view through the helper prints the release and nothing on stderr"
github never
touch "$work/state/release"
drive JOB_TIMEOUT_MINUTES=5 -- 'gh_wait_reset gh release view v1 --repo o/r --json name,body -q ".name, .body"'
check "exits 0" "$(is "$status" 0)"
check "prints the name and the body on stdout" "$(is "$out" "the draft's name
the draft's body, before the leak guard")"
check "and nothing on stderr: no answer, no header, no trace" "$(is "$err" '')"
check "both requests were made, the REST answer closing second" \
  "$(is "$(calls /graphql)|$(calls /repos/o/r/releases/tags/v1)" '1|1')"

echo "case: gh release edit through the helper writes nothing on stderr"
github never
touch "$work/state/release"
drive JOB_TIMEOUT_MINUTES=5 -- 'gh_wait_reset gh release edit v1 --repo o/r --draft=false'
check "exits 0" "$(is "$status" 0)"
check "and nothing on stderr" "$(is "$err" '')"
check "it patched the release" "$(is "$(calls /repos/o/r/releases/1)" 1)"

echo "case: gh release view under a spent budget waits, and the log holds no release"
github 10
touch "$work/state/release"
drive_on_clock JOB_TIMEOUT_MINUTES=5 -- 'gh_wait_reset gh release view v1 --repo o/r --json name,body -q ".name, .body"'
check "exits 0" "$(is "$status" 0)"
check "prints the release on stdout" "$(contains "$out" "^the draft's name$")"
check "the second run came no sooner than the reset" "$(at_least "$(nth_at /graphql 2)" "$(spent_until)")"
check "and logged at most the one wait, naming the reset" "$(logged_wait_names "^::warning::the API budget is spent until $(utc "$(spent_until)");")"
check "with nothing of the release on stderr" "$(is "$(contains "$err" "the draft's")" false)"
check "and no line of a trace" "$(is "$(contains "$err" '^\* Request\|^< \|^> \|^{')" false)"

echo "case: gh release view under a secondary rate limit: the stand-in refuses one of its two requests, not both"
# gh sends the GraphQL lookup and the REST read together, so both requests reach the secondary
# step at once. The hold-secondary knob holds the first until the second has made the same check:
# under the lock the second waits, finds the refusal given and is answered; without it both would
# be refused. Which of the two takes the lock first is the threads' race, so what gh then does is
# not this case's to fix: when the GraphQL lookup is refused gh reads the release from the REST
# answer, and when the REST read is refused the helper has no answer of gh release view's to read
# and the rate_limit route finds the budget whole, so gh's failure is the helper's.
github never
touch "$work/state/release"
secondary 403 3
date +%s%N > "$work/state/hold-secondary"
drive JOB_TIMEOUT_MINUTES=1 -- 'gh_wait_reset gh release view v1 --repo o/r --json name,body -q ".name, .body"'
check "the stand-in refused one request for the secondary limit, not both" "$(is "$(refusals)" 1)"
check "both requests reached it" "$(is "$(calls /graphql)|$(calls /repos/o/r/releases/tags/v1)" '1|1')"

# A raw answer is printed into gh's request trace as it came, and a line of it can read like gh's
# own end of a request. The trace of one request runs from its `* Request at` line to its last
# `* Request took` line, so no line of the body can end it early; a paginated read, several
# requests in turn, is not traced at all.
echo "case: a raw answer's line that reads like gh's own end of a request does not end the trace"
github never
printf '%s\n' "a raw file's first line" '* Request took 1.5ms' 'a raw line after the forged end of the request' \
  > "$work/state/raw"
drive JOB_TIMEOUT_MINUTES=5 -- 'gh_wait_reset gh api repos/o/r/raw -H "Accept: application/vnd.github.raw"'
check "exits 0" "$(is "$status" 0)"
check "prints the raw answer on stdout, whole" "$(contains "$out" '^a raw line after the forged end of the request$')"
check "and nothing on stderr" "$(is "$err" '')"

echo "case: a paginated raw read through the helper writes nothing on stderr"
github never
printf '%s\n' "a raw file's first line" '* Request took 1.5ms' 'a raw line after the forged end of the request' \
  > "$work/state/raw"
drive JOB_TIMEOUT_MINUTES=5 -- 'gh_wait_reset gh api --paginate repos/o/r/raw -H "Accept: application/vnd.github.raw"'
check "exits 0" "$(is "$status" 0)"
check "prints the raw answer on stdout, whole" "$(contains "$out" '^a raw line after the forged end of the request$')"
check "and nothing on stderr" "$(is "$err" '')"

echo "case: the wait is measured from after the rate_limit read, not before it"
# The rate_limit route takes 5 s to answer a reset 3 s after the refusal: the budget is back by the
# time the answer arrives, so the call goes again at once and logs no wait. A clock read before the
# probe would see the reset still ahead and sleep for it, logging the wait. The 5 s are real, so the
# helper's own bound on that read (timeout 30) meets a slow answer too.
github 3
echo 5 > "$work/state/rate-limit-delay"
drive JOB_TIMEOUT_MINUTES=5 -- 'gh_wait_reset gh api repos/o/r/pulls/1'
check "exits 0" "$(is "$status" 0)"
check "calls the route twice" "$(is "$(calls /repos/o/r/pulls/1)" 2)"
check "logs no wait: the reset passed while the rate-limit read answered" "$(is "$(warnings)" 0)"

echo "case: gh_read with no limit set keeps its ladder's retries for a rate limit"
# With no limit the helper cannot wait, and says so; the ladder still makes its later attempts, as
# it did before the helper. The stand-in refuses the route's first two calls for the spent budget,
# its reset an hour off, and answers the third: refusals counted, not a reset the attempts must
# straddle, so a slow host changes nothing.
github never
echo 2 > "$work/state/refuse-calls"
drive -- 'gh_read gh api repos/o/r/pulls/1'
check "exits 0" "$(is "$status" 0)"
check "prints the answer" "$(is "$out" '{"title":"t"}')"
check "after three attempts" "$(is "$(calls /repos/o/r/pulls/1)" 3)"
check "the two refused ones each named the missing limit" \
  "$(is "$(grep -c 'names no time limit to wait within' <<<"$err")" 2)"

echo "case: a rate-limit read that overlaps the first spend reads the reset whole"
# The hold-spend-read knob makes a rate_limit read and the first spend's write overlap: the read
# holds until the spend's request has arrived and opened spent-until, and the spend holds the
# opened, empty file until the read is done. Under the lock the read comes before the spend can
# open the file; read outside it, it would find the file empty, raise, and answer nothing (an EOF
# to gh). The case starts the spend once the stand-in has logged the read, not after a pause.
github 10
date +%s%N > "$work/state/hold-spend-read"
cat > "$work/overlap.sh" <<'SH'
gh api rate_limit --jq .resources.core.remaining > limit 2> limit.err &
reader=$!
for _ in $(seq 600); do
  grep -q ' /rate_limit$' state/log && break
  sleep 0.05
done
gh api repos/o/r/pulls/1 > /dev/null 2>&1
echo "spend=$?"
wait "$reader"
echo "read=$? limit=$(cat limit)"
SH
drive -- 'bash "$PWD/overlap.sh"'
check "the rate-limit read is answered" "$(contains "$out" '^read=0 limit=[0-9][0-9]*$')"
check "and the spend's call is refused for the spent budget" "$(contains "$out" '^spend=1$')"
check "both reached the stand-in" "$(is "$(calls /rate_limit)|$(calls /repos/o/r/pulls/1)" '1|1')"
rm -f "$work/overlap.sh" "$work/limit" "$work/limit.err"

# The conditional read, the run's deadline and the read that waits for no spent budget. Each case
# of a row of the merge-group verdict's plan (G1 to G12, R14e) names it. A negative control (NC)
# runs its case on a copy of gh-read.sh with one mutation (mutant, below) and passes only when the
# case fails there; an `unset` row runs the case with the option unset, as every other caller does.
# A read the run's deadline refuses or cuts fails with gh-read.sh's GH_READ_DEADLINE_STATUS, 79,
# never with the 75 of a wait past the job's or the step's limit.
deadline_status=79

# mutant <function> <body>: a copy of gh-read.sh, in a mktemp -d of its own, in which <function> is
# defined again as <body>, which can call the function as gh-read.sh defines it, as
# <function>_original. A case runs the copy with GH_READ=<copy>, which comes after drive's own.
mutant() {
  local dir
  dir=$(mktemp -d "$work/mutant.XXXXXX")
  {
    cat "$script_dir/gh-read.sh"
    printf '\n# The one mutation of a negative control of gh-read.test.sh.\n'
    printf 'eval "%s_original() $(declare -f %s | tail -n +2)"\n' "$1" "$1"
    printf '%s() { %s; }\n' "$1" "$2"
  } > "$dir/gh-read.sh"
  echo "$dir/gh-read.sh"
}
# fails_there <true|false>: an NC's verdict on its row's check, run on the copy: true when it failed.
fails_there() { is "$1" false; }
# inm_of <path> <n>: the If-None-Match the n-th request for that path carried, empty for none.
inm_of() { awk -v path="$1" -v n="$2" '$3 == path && ++seen == n { print $4 }' "$work/state/log"; }
# earlier <a> <b>: whether the time a comes before b, each in epoch seconds, decimals allowed.
earlier() { awk -v a="$1" -v b="$2" 'BEGIN { print (a + 0 < b + 0) ? "true" : "false" }'; }
# A timeout first on PATH that records each call's arguments in $work/timeoutbin/calls and runs
# the real one. bound_of <route> prints the bound a gh api call of that route was given under
# `timeout --foreground --kill-after=1`, and nothing for one it was not, and probe_bound the bound
# of the rate_limit read.
mkdir -p "$work/timeoutbin"
printf '%s\n' '#!/usr/bin/env bash' 'printf "%s\n" "$*" >> "$(dirname "$0")/calls"' \
  "exec $(type -P timeout) \"\$@\"" > "$work/timeoutbin/timeout"
chmod +x "$work/timeoutbin/timeout"
bound_of() {
  awk -v route="$1" '$1 == "--foreground" && $2 == "--kill-after=1" && $4 == "gh" && $5 == "api" && $6 == route { print $3 }' \
    "$work/timeoutbin/calls"
}
probe_bound() { bound_of rate_limit; }

# The two routes a poll reads, which differ by their query alone, and the ETag the stand-in gives a
# route at a version (gh-read-stand-in.py's etag).
queued='repos/o/r/commits/abc/check-runs?status=queued&filter=all&per_page=100'
running='repos/o/r/commits/abc/check-runs?status=in_progress&filter=all&per_page=100'
runs=/repos/o/r/commits/abc/check-runs
tag() {
  local digest
  digest=$(printf '%s@/%s' "$1" "$2" | sha256sum)
  printf '"%s"' "${digest%% *}"
}
# conditional <route> [<assignment>...]: one gh_read_conditional of the route, its ETags and bodies
# kept in $work/etags, each assignment passed to drive.
conditional() { drive ROUTE="$1" "${@:2}" -- 'gh_read_conditional "$PWD/etags" "$ROUTE"'; }

echo "case G1-G3: gh_read_conditional keeps a route's ETag and body, and a 304 prints the kept body"
github never
echo v1 > "$work/state/etag"
rm -rf "$work/etags"
conditional "$queued"
check "G1: the first read exits 0 and prints the body" "$(is "$status|$out|$err" '0|{"title":"t"}|')"
check "G1: with one request, which carried no If-None-Match" "$(is "$(calls "$runs")|$(inm_of "$runs" 1)" '1|')"
check "G1: and keeps the route's ETag with its body, in one file" \
  "$(is "$(find "$work/etags" -type f | wc -l | tr -d ' ')|$(head -n 1 "$work/etags"/*)|$(tail -n +2 "$work/etags"/*)" "1|$(tag v1 "$queued")|{\"title\":\"t\"}")"
conditional "$queued"
check "G2: the second read sends the kept ETag as If-None-Match, in one request" \
  "$(is "$(calls "$runs")|$(inm_of "$runs" 2)" "2|$(tag v1 "$queued")")"
check "G2: and on the 304 prints the kept body and exits 0, with nothing on stderr" \
  "$(is "$status|$out|$err" '0|{"title":"t"}|')"
check "G2: reading no rate limit" "$(is "$(calls /rate_limit)" 0)"
echo v2 > "$work/state/etag"
echo '{"title": "u"}' > "$work/state/body"
conditional "$queued"
check "G3: once the answer changed, the 200 to the kept ETag prints the new body" \
  "$(is "$status|$out|$(inm_of "$runs" 3)" "0|{\"title\":\"u\"}|$(tag v1 "$queued")")"
conditional "$queued"
check "G3: and replaced the kept pair: the next read sends the new ETag, and its 304 prints the new body" \
  "$(is "$status|$out|$(inm_of "$runs" 4)" "0|{\"title\":\"u\"}|$(tag v2 "$queued")")"

echo "case G4: two routes, which differ by their query alone, keep two ETags"
github never
echo v1 > "$work/state/etag"
rm -rf "$work/etags"
answers=''
for route in "$queued" "$running" "$queued" "$running"; do
  conditional "$route"
  answers+="$status:$out "
done
check "G4: each read exits 0 with the body" "$(is "$answers" '0:{"title":"t"} 0:{"title":"t"} 0:{"title":"t"} 0:{"title":"t"} ')"
check "G4: the second read of each route sends that route's own ETag" \
  "$(is "$(inm_of "$runs" 1)|$(inm_of "$runs" 2)|$(inm_of "$runs" 3)|$(inm_of "$runs" 4)" "||$(tag v1 "$queued")|$(tag v1 "$running")")"
check "G4: kept in two files" "$(is "$(find "$work/etags" -type f | wc -l | tr -d ' ')" 2)"

echo "case: a 304 that carries an ETag of its own replaces the kept ETag, and keeps the body"
github never
echo v1 > "$work/state/etag"
rm -rf "$work/etags"
conditional "$queued"
echo '"renewed"' > "$work/state/etag-on-304"
conditional "$queued"
check "the 304 prints the kept body" "$(is "$status|$out|$(inm_of "$runs" 2)" "0|{\"title\":\"t\"}|$(tag v1 "$queued")")"
rm "$work/state/etag-on-304"
conditional "$queued"
check "and the next read sends the ETag that 304 carried" "$(is "$(inm_of "$runs" 3)" '"renewed"')"

echo "case G5: the same 304 through gh_read, not gh_read_conditional, is tried three times and fails"
# gh api exits 1 on a 304, so gh_read's ladder takes it for a refusal: a poll needs G2's path. The
# 304 is read as the answer it is (_gh_read_answer), so no rate_limit route is asked about it.
github never
echo v1 > "$work/state/etag"
drive_recording_sleep ROUTE="$queued" ETAG="$(tag v1 "$queued")" -- 'gh_read gh api -H "If-None-Match: $ETAG" "$ROUTE"'
check "G5: three requests, each with the If-None-Match, and gh_read fails, printing nothing" \
  "$(is "$status|$out|$(calls "$runs")|$(inm_of "$runs" 3)" "1||3|$(tag v1 "$queued")")"
check "G5: gh named the 304" "$(contains "$err" '^gh: HTTP 304$')"
check "G5: and no rate_limit was read: a 304 is an answer, not an unread one" "$(is "$(calls /rate_limit)" 0)"

echo "case G6: a 502 on a kept ETag is one request, keeps the kept pair, and fails with no retry"
github never
echo v1 > "$work/state/etag"
rm -rf "$work/etags" "$work/etags.before"
conditional "$queued"
cp -a "$work/etags" "$work/etags.before"
reply 502 "Bad Gateway"
drive_recording_sleep ROUTE="$queued" -- 'gh_read_conditional "$PWD/etags" "$ROUTE"'
check "G6: fails, printing nothing, after one request that carried the kept ETag" \
  "$(is "$status|$out|$(calls "$runs")|$(inm_of "$runs" 2)" "1||2|$(tag v1 "$queued")")"
check "G6: naming the 502 on stderr" "$(contains "$err" 'was answered HTTP 502')"
check "G6: with no sleep and no rate_limit read" "$(is "$(slept)|$(calls /rate_limit)" '|0')"
check "G6: and the kept pair as it was" "$(diff -r "$work/etags.before" "$work/etags" > /dev/null && echo true || echo false)"
rm "$work/state/reply"
conditional "$queued"
check "G6: so the next read's 304 prints the kept body" \
  "$(is "$status|$out|$(inm_of "$runs" 3)" "0|{\"title\":\"t\"}|$(tag v1 "$queued")")"
rm -rf "$work/etags.before"

echo "case R14e: a conditional read answered 301 follows no redirect"
r14e() {
  github never
  touch "$work/state/redirect"
  rm -rf "$work/etags"
  drive "$@" -- 'gh_read_conditional "$PWD/etags" repos/o/r/moved'
}
r14e
check "R14e: one request to the route and none to the destination" \
  "$(is "$(calls /repos/o/r/moved)|$(calls /repos/o/r/pulls/1)" '1|0')"
check "R14e: it fails naming the redirect it did not follow, and keeps nothing" \
  "$(is "$status|$(contains "$err" 'answered HTTP 301, a redirect to http://api.github.localhost/repos/o/r/pulls/1, which it does not follow')|$(find "$work/etags" -type f | wc -l | tr -d ' ')" '1|true|0')"
r14e GH_READ="$(mutant gh_read_conditional 'gh api "$2"')"
check "R14e NC: a conditional read through gh api, which follows the redirect, fails R14e: a request to the destination" \
  "$(fails_there "$(is "$(calls /repos/o/r/moved)|$(calls /repos/o/r/pulls/1)" '1|0')")"

echo "case: a conditional read sends its token as the stand-in expects, and one killed with SIGKILL leaves the token in no file"
# A read that a KILL ends runs no trap, so every file it made stays: a caller's `timeout
# --kill-after` sends one once its grace has passed, and a runner sends one to a step it cuts. The
# token reaches curl on its stdin (gh-read.sh's header), in no file. The stand-in answers a request
# whose Authorization header is not `Bearer <token>` 401 (gh-read-stand-in.py's bearer). killed.sh
# runs the read in a process group of its own, with TMPDIR a fresh directory, and once the stand-in
# holds its request (gh-read-stand-in.py's hang) sends KILL to that group.
token=gh-read-test-token-$RANDOM$RANDOM
github never
echo "$token" > "$work/state/bearer"
rm -rf "$work/etags"
conditional "$queued" GH_TOKEN="$token"
check "a read with the token is answered: it sent the Authorization header the stand-in expects" \
  "$(is "$status|$out|$err" '0|{"title":"t"}|')"
rm -rf "$work/etags"
conditional "$queued" GH_TOKEN="$token-other"
check "and one with another token is answered 401: the stand-in reads that header" \
  "$(is "$status|$(contains "$err" 'was answered HTTP 401')" '1|true')"
github never
echo "$runs" > "$work/state/hang"
rm -rf "$work/etags" "$work/killtmp"
mkdir "$work/killtmp"
cat > "$work/killed.sh" <<'SH'
# A background job of this script is no group leader, so setsid runs the read in its own pid,
# which is the group's id.
setsid bash -c 'source "$GH_READ" && gh_read_conditional "$PWD/etags" "$ROUTE"' &
call=$!
for _ in $(seq 600); do
  [ ! -s state/log ] || break
  sleep 0.05
done
kill -KILL -- "-$call"
wait "$call"
echo "killed $?"
# The stand-in's record of the connection's end, so no later case meets the held request.
for _ in $(seq 50); do
  [ ! -s state/hang-ended ] || break
  sleep 0.1
done
SH
drive --no-worker GH_TOKEN="$token" ROUTE="$queued" TMPDIR="$work/killtmp" -- 'bash killed.sh'
check "the read was killed with KILL once the stand-in held its request" \
  "$(is "$(contains "$out" '^killed 137$')|$(calls "$runs")" 'true|1')"
check "it left its scratch under the TMPDIR it was given, as no trap of its ran" \
  "$([ -n "$(find "$work/killtmp" -mindepth 1 -print -quit)" ] && echo true || echo false)"
check "and no file under that TMPDIR holds the token" "$(is "$(grep -rlF -- "$token" "$work/killtmp" || true)" '')"
rm -rf "$work/killed.sh" "$work/killtmp"

echo "case: two conditional reads of one route at once each keep their answer through a file of their own"
# gh_read_conditional takes no lock, so two reads of one route can be out at once: two callers that
# share a state directory, or one that runs its reads in the background. race.sh starts a read the
# stand-in holds (gh-read-stand-in.py's hang), in a process group of its own, then a second read of
# the route, which the stand-in answers 200 with the route's next ETag and body. A mv first on PATH
# holds the second read's rename of its kept answer until race.sh has ended the first read with
# TERM to its group and that read's EXIT trap has run: its bash -c traps TERM, so it waits for the
# read before it ends. The second read still keeps its own ETag with its own body.
mkdir -p "$work/mvbin"
{
  printf '#!/usr/bin/env bash\ndir=%q\nreal=%q\n' "$work/mvbin" "$(command -v mv)"
  cat <<'SH'
touch "$dir/holding"
for _ in $(seq 200); do
  [ ! -e "$dir/go" ] || break
  sleep 0.05
done
exec "$real" "$@"
SH
} > "$work/mvbin/mv"
chmod +x "$work/mvbin/mv"
cat > "$work/race.sh" <<'SH'
setsid bash -c 'trap : TERM; source "$GH_READ" && gh_read_conditional "$PWD/etags" "$ROUTE"' \
  > first.out 2> first.err &
first=$!
for _ in $(seq 600); do
  [ ! -s state/log ] || break
  sleep 0.05
done
rm state/hang
bash -c 'source "$GH_READ" && gh_read_conditional "$PWD/etags" "$ROUTE"' > second.out 2> second.err &
second=$!
for _ in $(seq 600); do
  [ ! -e mvbin/holding ] || break
  sleep 0.05
done
kill -TERM -- "-$first"
wait "$first"
echo "first $?"
touch mvbin/go
wait "$second"
echo "second $?"
for _ in $(seq 50); do
  [ ! -s state/hang-ended ] || break
  sleep 0.1
done
SH
github never
echo v1 > "$work/state/etag"
rm -rf "$work/etags"
conditional "$queued"
echo v2 > "$work/state/etag"
echo '{"title": "u"}' > "$work/state/body"
echo "$runs" > "$work/state/hang"
: > "$work/state/log"
drive --no-worker PATH="$work/mvbin:$PATH" ROUTE="$queued" -- 'bash race.sh'
check "the stand-in took both reads, each carrying the kept ETag" \
  "$(is "$(calls "$runs")|$(inm_of "$runs" 1)|$(inm_of "$runs" 2)" "2|$(tag v1 "$queued")|$(tag v1 "$queued")")"
check "the second read's rename was held while the first ended with TERM" \
  "$(is "$(contains "$out" '^first 143$')|$([ -e "$work/mvbin/holding" ] && echo true || echo false)" 'true|true')"
check "the second read exits 0 and prints its own body" \
  "$(is "$(contains "$out" '^second 0$')|$(<"$work/second.out")" 'true|{"title":"u"}')"
check "and keeps its own ETag with its own body, the one file of the state directory" \
  "$(is "$(find "$work/etags" -type f | wc -l | tr -d ' ')|$(head -n 1 "$work/etags"/*)|$(tail -n +2 "$work/etags"/*)" \
    "1|$(tag v2 "$queued")|{\"title\":\"u\"}")"
rm -rf "$work/mvbin" "$work/race.sh" "$work/first.out" "$work/first.err" "$work/second.out" "$work/second.err"

echo "case: a held 304 uses its request's ETag/body snapshot after another read installs a 200"
# The weak seed and normalized strong 304 exercise the rename path; a repeated or omitted ETag
# exercises the path with no rename. In each case A's 304 is held until B's 200 has been kept.
# A missing snapshot is still a refusal, even though B installs a cache entry before A's answer.
cat > "$work/snapshot-race.sh" <<'SH'
(
  source "$GH_READ"
  code=0
  gh_read_conditional "$PWD/etags" "$ROUTE" > first.out 2> first.err || code=$?
  echo "$code" > first.status
) &
first=$!
for _ in $(seq 600); do
  [ ! -s state/304-held ] || break
  sleep 0.05
done
[ -s state/304-held ] || { kill "$first"; wait "$first"; exit 1; }
echo v2 > state/etag
echo '{"version":2}' > state/body
rm -f state/reply
code=0
bash -c 'source "$GH_READ" && gh_read_conditional "$PWD/etags" "$ROUTE"' > second.out 2> second.err || code=$?
echo "second $code"
if [ ! -e first.status ]; then echo first-held; fi
cat state/hold-304 > state/release-304
wait "$first"
echo "first $(cat first.status)"
SH
for response in normalized unchanged omitted missing; do
  github never
  echo v1 > "$work/state/etag"
  echo '{"version":1}' > "$work/state/body"
  rm -rf "$work/etags"
  key=$(printf '%s' "$queued" | sha256sum)
  kept=$work/etags/${key%% *}
  seed=$(tag v1 "$queued")
  if [ "$response" != missing ]; then
    conditional "$queued"
    if [ "$response" = normalized ]; then
      seed=W/$seed
      printf '%s\n%s\n' "$seed" '{"version":1}' > "$kept"
    fi
  else
    seed=''
    reply 304 "Not Modified"
  fi
  [ "$response" != omitted ] || : > "$work/state/etag-on-304"
  printf '%s\n' "$response-$RANDOM$RANDOM" > "$work/state/hold-304"
  : > "$work/state/log"
  rm -f "$work/first.status"
  drive --no-worker ROUTE="$queued" -- 'timeout --kill-after=1 40 bash snapshot-race.sh'
  check "$response: B finishes its 200 while A's 304 is still held, with no network lock" \
    "$(is "$status|$(contains "$out" '^first-held$')|$(contains "$out" '^second 0$')|$(<"$work/second.out")" '0|true|true|{"version":2}')"
  check "$response: two requests, each with the ETag snapshotted before it, and no rate-limit read" \
    "$(is "$(calls "$runs")|$(inm_of "$runs" 1)|$(inm_of "$runs" 2)|$(calls /rate_limit)" "2|$seed|$seed|0")"
  if [ "$response" = missing ]; then
    check "missing: A refuses its 304 with no snapshot rather than printing B's new body" \
      "$(is "$(contains "$out" '^first 1$')|$(<"$work/first.out")|$(contains "$(<"$work/first.err")" 'keeps no answer of it to print')" 'true||true')"
  else
    check "$response: A returns the version-1 body its If-None-Match validated" \
      "$(is "$(contains "$out" '^first 0$')|$(<"$work/first.out")|$(<"$work/first.err")" 'true|{"version":1}|')"
  fi
  if [ "$response" = normalized ]; then
    version=v1 body='{"version":1}'
  else
    version=v2 body='{"version":2}'
  fi
  check "$response: the cache keeps a whole ETag/body pair, not A's ETag beside B's body" \
    "$(is "$(head -n 1 "$kept")|$(tail -n +2 "$kept")|$(find "$work/etags" -type f | wc -l | tr -d ' ')" "$(tag "$version" "$queued")|$body|1")"
  rm "$work/state/hold-304"
  echo "$version" > "$work/state/etag"
  printf '%s\n' "$body" > "$work/state/body"
  conditional "$queued"
  check "$response: a later valid 304 returns the body belonging to its validator, in one request" \
    "$(is "$status|$out|$(calls "$runs")|$(inm_of "$runs" 3)" "0|$body|3|$(tag "$version" "$queued")")"
done
rm -f "$work/snapshot-race.sh" "$work/first.status" "$work/first.out" "$work/first.err" "$work/second.out" "$work/second.err"

echo "case G7: a GH_READ_DEADLINE earlier than the job's and the step's limits refuses a wait past it at once"
# The budget is spent for 2 minutes, the job's limit is an hour and the step's 30 minutes, which
# would let the helper wait; the run's deadline is a minute off.
g7() {
  github 120
  deadline=$(($(date +%s) + 60))
  drive_recording_sleep JOB_TIMEOUT_MINUTES=60 STEP_TIMEOUT_MINUTES=30 GH_READ_DEADLINE="$deadline" "$@" -- \
    'gh_read gh api repos/o/r/pulls/1'
}
g7
check "G7: gh_read returns 79 (GH_READ_DEADLINE_STATUS, not 75) at once, with no sleep, after one call" \
  "$(is "$status|$(slept)|$(calls /repos/o/r/pulls/1)" "$deadline_status||1")"
check "G7: naming the reset and the run's limit" \
  "$(contains "$err" "^::error::the API budget is spent until $(utc "$(spent_until)"), past this run's limit at $(utc "$deadline");")"
g7 STEP_TIMEOUT_MINUTES=1 GH_READ_DEADLINE=$(($(date +%s) + 3600))
check "G7: the same wait past the step's limit, the run's deadline an hour off, returns 75, naming the step's limit" \
  "$(is "$status|$(slept)|$(contains "$err" "past this step's limit at ")" '75||true')"
g7 GH_READ_DEADLINE=
check "G7 unset: the helper waits for the reset within the step's limit, as before" \
  "$([[ $(slept) =~ ^[0-9]+$ ]] && [ "$(slept)" -ge 60 ] && grep -q "within this step's limit at " <<<"$err" && echo true || echo false)"
g7 GH_READ="$(mutant _gh_read_deadline 'GH_READ_DEADLINE= _gh_read_deadline_original "$@"')"
check "G7 NC: a _gh_read_deadline that takes no GH_READ_DEADLINE fails G7: it sleeps for the reset" \
  "$(fails_there "$(is "$(slept)" '')")"

echo "case G8: with GH_READ_DEADLINE 5 s ahead, a 502 is answered with no 10 s retry pause"
g8() {
  github never
  reply 502 "Bad Gateway"
  deadline=$(($(date +%s) + 5))
  drive_recording_sleep GH_RETRY_SECONDS=10 GH_READ_DEADLINE="$deadline" "$@" -- 'gh_read gh api repos/o/r/pulls/1'
}
g8
check "G8: gh_read returns 79 (GH_READ_DEADLINE_STATUS) at once, with no sleep, after one request" \
  "$(is "$status|$(slept)|$(calls /repos/o/r/pulls/1)" "$deadline_status||1")"
check "G8: naming the pause and the run's deadline" \
  "$(contains "$err" "^::error::gh_read's next attempt would come after a pause of 10 s, at or after the run's deadline at $(utc "$deadline") (GH_READ_DEADLINE)")"
g8 GH_READ_DEADLINE=
check "G8 unset: the pauses of 10 s and 20 s stay, and the three attempts fail as gh does" \
  "$(is "$status|$(slept | tr '\n' ' ')|$(calls /repos/o/r/pulls/1)" '1|10 20 |3')"
g8 GH_READ="$(mutant _gh_read_pause_fits 'return 0')"
check "G8 NC: a gh_read that sleeps its pause whatever the deadline fails G8: it sleeps" \
  "$(fails_there "$(is "$(slept)" '')")"

echo "case G9: with GH_READ_NO_BUDGET_WAIT=1, a spent budget's answer and an answer with no headers read no rate_limit"
# The spent budget's 403 carries x-ratelimit-remaining: 0 and no reset, so the helper would read the
# reset off the rate_limit route; a connection closed with no headers leaves no answer to read, so
# the helper would ask the rate_limit route about it. The job's limit would allow a wait.
g9_spent() {
  github never
  reply 403 "API rate limit exceeded for installation ID 1."
  echo 'x-ratelimit-remaining: 0' > "$work/state/reply-headers"
  drive_recording_sleep JOB_TIMEOUT_MINUTES=5 GH_READ_NO_BUDGET_WAIT=1 "$@" -- 'gh_wait_reset gh api repos/o/r/pulls/1'
}
g9_closed() {
  github never
  touch "$work/state/close"
  drive_recording_sleep JOB_TIMEOUT_MINUTES=5 GH_READ_NO_BUDGET_WAIT=1 "$@" -- 'gh_wait_reset gh api repos/o/r/pulls/1'
}
no_budget_wait_copy=$(mutant _gh_read_reset 'GH_READ_NO_BUDGET_WAIT= _gh_read_reset_original "$@"')
g9_spent
check "G9: the spent budget's answer fails by name with 75 at once, after one call, with no sleep" \
  "$(is "$status|$(calls /repos/o/r/pulls/1)|$(slept)" '75|1|')"
check "G9: and no rate_limit request" "$(is "$(calls /rate_limit)" 0)"
check "G9: naming the option" \
  "$(contains "$err" '^::error::GitHub refused this call for its API rate limit, and its rate_limit route did not say when the budget resets (GH_READ_NO_BUDGET_WAIT is 1')"
g9_spent GH_READ_NO_BUDGET_WAIT=
check "G9 unset: the rate_limit read runs" "$(is "$(calls /rate_limit)" 1)"
g9_spent GH_READ="$no_budget_wait_copy"
check "G9 NC: a _gh_read_reset that reads no GH_READ_NO_BUDGET_WAIT fails G9: a rate_limit request" \
  "$(fails_there "$(is "$(calls /rate_limit)" 0)")"
g9_closed
check "G9: the connection closed with no headers is gh's own failure at once, after one call, with no sleep" \
  "$(is "$status|$(calls /repos/o/r/pulls/1)|$(slept)" '1|1|')"
check "G9: and no rate_limit request" "$(is "$(calls /rate_limit)" 0)"
g9_closed GH_READ_NO_BUDGET_WAIT=
check "G9 unset: the rate_limit read runs" "$(is "$status|$(calls /rate_limit)" '1|1')"
g9_closed GH_READ="$no_budget_wait_copy"
check "G9 NC: a _gh_read_reset that reads no GH_READ_NO_BUDGET_WAIT fails G9: a rate_limit request" \
  "$(fails_there "$(is "$(calls /rate_limit)" 0)")"
github never
reply 403 "API rate limit exceeded for installation ID 1."
echo 'x-ratelimit-remaining: 0' > "$work/state/reply-headers"
drive_recording_sleep GH_RETRY_SECONDS=10 GH_READ_NO_BUDGET_WAIT=1 -- 'gh_read gh api repos/o/r/pulls/1'
check "G9: through gh_read with no limit set, three attempts, no rate_limit read, and the ladder's pauses stay" \
  "$(is "$status|$(calls /repos/o/r/pulls/1)|$(calls /rate_limit)|$(slept | tr '\n' ' ')" '75|3|0|10 20 ')"

echo "case G10: a GH_READ_DEADLINE already passed: gh_read makes no request"
no_deadline_run_copy=$(mutant _gh_read_run 'GH_READ_DEADLINE= _gh_read_run_original "$@"')
g10() {
  github never
  deadline=$(($(date +%s) - 1))
  drive GH_READ_DEADLINE="$deadline" "$@" -- 'gh_read gh api repos/o/r/pulls/1'
}
g10
check "G10: gh_read returns 79 (GH_READ_DEADLINE_STATUS), printing nothing, and the stand-in logs no request" \
  "$(is "$status|$out|$(cat "$work/state/log")" "$deadline_status||")"
check "G10: naming the deadline, once" \
  "$(is "$(contains "$err" "^::error::the run's deadline at $(utc "$deadline") (GH_READ_DEADLINE) has passed, so this call is not made$")|$(errors)" 'true|1')"
g10 GH_READ_DEADLINE=
check "G10 unset: the read runs as before" "$(is "$status|$out|$(calls /repos/o/r/pulls/1)" '0|{"title":"t"}|1')"
g10 GH_READ="$no_deadline_run_copy"
check "G10 NC: a gh_wait_reset whose runs read no GH_READ_DEADLINE fails G10: the request is made" \
  "$(fails_there "$(is "$(calls /repos/o/r/pulls/1)" 0)")"

echo "case G11: a request in flight at GH_READ_DEADLINE is cut there"
# The stand-in holds the route's answer; the deadline is 2 s off at most.
g11() {
  github never
  echo "$1" > "$work/state/route-delay"
  shift
  deadline=$(($(date +%s) + 2))
  drive GH_READ_DEADLINE="$deadline" "$@" -- 'gh_read gh api repos/o/r/pulls/1'
  ended=$(date +%s.%N)
}
g11 6
check "G11: gh_read returns 79 (GH_READ_DEADLINE_STATUS), printing nothing, after the one request" \
  "$(is "$status|$out|$(calls /repos/o/r/pulls/1)" "$deadline_status||1")"
check "G11: naming its cut at the deadline" \
  "$(contains "$err" "^::error::this call was cut at the run's deadline at $(utc "$deadline") (GH_READ_DEADLINE), ")"
check "G11: by the deadline and 2.5 s, not at the answer the stand-in holds 6 s" "$(earlier "$ended" "$((deadline + 2)).5")"
g11 2 GH_READ_DEADLINE=
check "G11 unset: the request the stand-in holds 2 s runs to its answer" "$(is "$status|$out" '0|{"title":"t"}')"
g11 6 GH_READ="$no_deadline_run_copy"
check "G11 NC: a gh_wait_reset whose request has no bound fails G11: it ends at the answer, past the deadline" \
  "$(fails_there "$(earlier "$ended" "$((deadline + 2)).5")")"
# A command that ignores the TERM at the deadline: timeout --kill-after=1 kills it a second later,
# and timeout exits 137 for it, not 124.
github never
deadline=$(($(date +%s) + 2))
drive GH_READ_DEADLINE="$deadline" -- 'gh_read bash -c "trap \"\" TERM; exec sleep 30"'
ended=$(date +%s.%N)
check "G11: a command still running a second after the TERM at the deadline is killed, and its 137 is read as the cut there: 79" \
  "$(is "$status|$(contains "$err" "^::error::this call was cut at the run's deadline at $(utc "$deadline") (GH_READ_DEADLINE), ")" "$deadline_status|true")"
check "G11: by the deadline and 2.5 s, not at the command's own end 30 s on" "$(earlier "$ended" "$((deadline + 2)).5")"

echo "case G11b: gh_read_left prints the time left in milliseconds, never rounded up"
# A date first on PATH answers the time in $work/datebin/now; the deadline is 1000.
mkdir -p "$work/datebin"
{
  printf '#!/usr/bin/env bash\nnow=$(cat %q)\nreal_date=%q\n' "$work/datebin/now" "$(command -v date)"
  cat <<'SH'
case "$*" in
  +%s.%N) echo "$now" ;;
  +%s) echo "${now%.*}" ;;
  *) exec "$real_date" "$@" ;;
esac
SH
} > "$work/datebin/date"
chmod +x "$work/datebin/date"
left_at() {
  echo "$1" > "$work/datebin/now"
  shift
  drive PATH="$work/datebin:$PATH" "$@" -- 'gh_read_left 1000'
}
left_at 999.800000000
check "G11b: 0.8 s past a whole second, the deadline at the next, it prints 0.200" "$(is "$status|$out" '0|0.200')"
left_at 999.999600000
check "G11b: 0.0004 s before the deadline it prints nothing and fails" "$(is "$status|$out" '1|')"
left_at 1000.000000000
check "G11b: at the deadline, likewise" "$(is "$status|$out" '1|')"
left_at 1000.500000000
check "G11b: and past it" "$(is "$status|$out" '1|')"
left_at 999.800000000 GH_READ="$(mutant gh_read_left 'local left=$(($1 - $(date +%s))); [ "$left" -gt 0 ] && echo "$left"')"
check "G11b NC: a helper built on date +%s prints 1 there, failing G11b" "$(is "$out" 1)"

echo "case G12: the rate_limit read for a spent budget is cut at GH_READ_DEADLINE"
# The spent budget's 403 names no reset, so the helper reads the rate_limit route, which the
# stand-in holds 7 s; the deadline is 3 s off at most. The timeout first on PATH records each bound.
g12() {
  github never
  reply 403 "API rate limit exceeded for installation ID 1."
  echo 'x-ratelimit-remaining: 0' > "$work/state/reply-headers"
  echo 7 > "$work/state/rate-limit-delay"
  : > "$work/timeoutbin/calls"
  deadline=$(($(date +%s) + 3))
  drive JOB_TIMEOUT_MINUTES=5 GH_READ_DEADLINE="$deadline" PATH="$work/timeoutbin:$PATH" "$@" -- \
    'gh_read gh api repos/o/r/pulls/1'
  ended=$(date +%s.%N)
}
g12
check "G12: gh_read returns 79 (GH_READ_DEADLINE_STATUS) after the one call and the one rate_limit read" \
  "$(is "$status|$(calls /repos/o/r/pulls/1)|$(calls /rate_limit)" "$deadline_status|1|1")"
check "G12: that read's bound was the time left, below the 3 s to the deadline" \
  "$([[ $(probe_bound) =~ ^[0-2]\.[0-9]{3}$ ]] && echo true || echo false)"
check "G12: and the call itself ran under timeout --foreground --kill-after=1 of the time left" \
  "$([[ $(bound_of repos/o/r/pulls/1) =~ ^[0-2]\.[0-9]{3}$ ]] && echo true || echo false)"
check "G12: naming its cut at the deadline" \
  "$(contains "$err" "its read was cut at the run's deadline at $(utc "$deadline") (GH_READ_DEADLINE)")"
check "G12: by the deadline and 2.5 s, not at the answer the stand-in holds 7 s" "$(earlier "$ended" "$((deadline + 2)).5")"
g12 GH_READ="$(mutant _gh_read_reset 'GH_READ_DEADLINE= _gh_read_reset_original "$@"')"
check "G12 NC: a _gh_read_reset with its fixed timeout 30 fails G12: it holds the read past the deadline" \
  "$(fails_there "$(earlier "$ended" "$((deadline + 2)).5")")"
github never
reply 403 "API rate limit exceeded for installation ID 1."
echo 'x-ratelimit-remaining: 0' > "$work/state/reply-headers"
: > "$work/timeoutbin/calls"
drive JOB_TIMEOUT_MINUTES=5 PATH="$work/timeoutbin:$PATH" -- 'gh_read gh api repos/o/r/pulls/1'
check "G12 unset: the rate_limit read keeps its bound of 30 s" "$(is "$(probe_bound)" 30)"
check "G12 unset: and the call itself runs under no timeout of the helper's" \
  "$(is "$(awk '$0 ~ / repos\/o\/r\/pulls\/1( |$)/' "$work/timeoutbin/calls" | wc -l | tr -d ' ')" 0)"
# The stand-in clock moves 60 s while the call is in flight, past the deadline 30 s off: the call's
# answer comes after the deadline, before the rate_limit read.
github never
reply 403 "API rate limit exceeded for installation ID 1."
echo 'x-ratelimit-remaining: 0' > "$work/state/reply-headers"
deadline=$(($(date +%s) + 30))
drive_on_clock JOB_TIMEOUT_MINUTES=5 GH_READ_DEADLINE="$deadline" -- \
  'gh_read bash -c "gh api repos/o/r/pulls/1; status=\$?; echo 60 > state/clock-offset; exit \$status"'
check "G12: with the deadline passed when the spent budget's answer came, no rate_limit request, and 79" \
  "$(is "$status|$(calls /repos/o/r/pulls/1)|$(calls /rate_limit)" "$deadline_status|1|0")"
check "G12: naming the deadline" "$(contains "$err" "(the run's deadline at $(utc "$deadline") (GH_READ_DEADLINE) had passed: it was not asked)")"
# A rate_limit read that ignores the TERM at the deadline: the gh first on PATH sleeps for it with
# TERM ignored, so timeout --kill-after=1 kills it a second later, and timeout exits 137 for it.
rm -rf "$work/stubbornbin"
mkdir -p "$work/stubbornbin"
printf '%s\n' '#!/usr/bin/env bash' 'if [ "$1 $2" = "api rate_limit" ]; then trap "" TERM; exec sleep 30; fi' \
  "exec $(command -v gh) \"\$@\"" > "$work/stubbornbin/gh"
chmod +x "$work/stubbornbin/gh"
github never
reply 403 "API rate limit exceeded for installation ID 1."
echo 'x-ratelimit-remaining: 0' > "$work/state/reply-headers"
deadline=$(($(date +%s) + 3))
drive JOB_TIMEOUT_MINUTES=5 GH_READ_DEADLINE="$deadline" PATH="$work/stubbornbin:$PATH" -- 'gh_read gh api repos/o/r/pulls/1'
ended=$(date +%s.%N)
check "G12: a rate_limit read still running a second after the TERM at the deadline is killed, and its 137 is read as the cut there: 79" \
  "$(is "$status|$(contains "$err" "its read was cut at the run's deadline at $(utc "$deadline") (GH_READ_DEADLINE)")" "$deadline_status|true")"
check "G12: by the deadline and 2.5 s, not at that read's own end 30 s on" "$(earlier "$ended" "$((deadline + 2)).5")"
rm -rf "$work/stubbornbin"

echo "case: a caller's timeout that signals its whole process group ends the reads gh_read started, and leaves no gh running"
# ci-ok-merge-group.sh runs ci-ok-replace.sh under a `timeout` with no --foreground, which sends its
# TERM to the script's whole process group when the time left to the run's deadline ends, and it
# exports GH_READ_DEADLINE to that script, so each read the script makes through gh_read runs under
# a `timeout` of the helper's inside that group (gh-read.sh's header, "The process group").
# held.sh's waiter is such a caller: it sources gh-read.sh, sets the run's deadline 20 s off and
# runs gh_read under a `timeout 3` with no --foreground, started in the background, so the
# timeout's pid names the caller's process group. The route answers 403 with
# x-ratelimit-remaining: 0 and no reset after 0.4 s, so the helper reads the rate_limit route,
# which the stand-in takes and holds open with no answer (gh-read-stand-in.py's hang); that read's
# own bound is near 20 s. The real gh, resolved from PATH, runs behind a wrapper first on PATH that
# logs each process's pid and arguments before it execs it. Once the caller's timeout has
# returned, the waiter waits up to 1 s for each process of the caller's group to be gone, or a
# zombie (Z in /proc/<pid>/stat) holding no socket, and then reads each logged process the same
# way, with no grace. The stand-in's record of the connection's end, which its own thread writes,
# is read after those readings and changes no verdict. A copy of gh-read.sh whose rate_limit read
# runs under a timeout with no --foreground leads a group of its own, which the caller's TERM
# misses: its gh still runs then, its socket open. The second half holds the route's own request
# open instead, which the run's cut at the deadline (_gh_read_run) bounds, with a copy of its own.
mkdir -p "$work/pidbin"
# The real gh, resolved from PATH before the wrapper goes first on it.
real=$(command -v gh)
{
  printf '#!/usr/bin/env bash\npids=%q\nreal=%q\n' "$work/pidbin/pids" "$real"
  cat <<'SH'
printf '%s %s\n' "$$" "$*" >> "$pids"
exec "$real" "$@"
SH
} > "$work/pidbin/gh"
chmod +x "$work/pidbin/gh"
# The waiter, then at once `pid <pid> <state> <sockets> <arguments>` for each logged process: its
# state the field of /proc/<pid>/stat after the comm, which ends at the line's last `)` (gone where
# there is no such file), and how many of its descriptors are sockets. Then `quiet <complete or
# timed-out> <microseconds>`, `elapsed_us <microseconds>`, `ended` or `open` for the held request,
# read after those lines, and `outer <the timeout's status>`. It kills what a copy left running,
# after those readings, and waits for the stand-in to see that connection end, so no later case
# meets either.
cat > "$work/held.sh" <<'SH'
# group_quiet <group> <deadline in epoch microseconds>: 0 once each process of the group is gone,
# or a zombie holding no socket; 1 while one is not; 2 once that deadline is reached. It reads the
# caller's group alone, so a read that escaped the group stays escaped.
group_quiet() {
  local proc stat state group fd
  for proc in /proc/[0-9]*; do
    [ "${EPOCHREALTIME/./}" -lt "$2" ] || return 2
    read -r stat 2> /dev/null < "$proc/stat" || continue
    read -r state _ group _ <<< "${stat##*) }"
    [ "$group" = "$1" ] || continue
    [ "$state" = Z ] || return 1
    for fd in "$proc/fd/"*; do
      [ ! -S "$fd" ] || return 1
    done
  done
}
# waiter: the caller under its timeout, which signals the caller's group alone; once that timeout
# has returned, it waits within 1 s for that group to be quiet.
waiter() {
  local group status=0 until scan remaining pause
  timeout 3 bash -c 'source "$GH_READ" && export GH_READ_DEADLINE=$1 && gh_read gh api repos/o/r/pulls/1' \
    caller "$DEADLINE" &
  group=$!
  wait "$group" || status=$?
  quiet_started=${EPOCHREALTIME/./}
  until=$((quiet_started + 1000000))
  quiet=timed-out
  while :; do
    scan=0
    group_quiet "$group" "$until" || scan=$?
    if [ "$scan" -eq 0 ]; then
      quiet=complete
      break
    fi
    [ "$scan" -ne 2 ] || break
    remaining=$((until - ${EPOCHREALTIME/./}))
    [ "$remaining" -gt 0 ] || break
    [ "$remaining" -le 10000 ] || remaining=10000
    printf -v pause '0.%06d' "$remaining"
    sleep "$pause"
  done
  quiet_us=$((${EPOCHREALTIME/./} - quiet_started))
  return "$status"
}
outer=0
started=${EPOCHREALTIME/./}
waiter || outer=$?
returned=${EPOCHREALTIME/./}
records=()
while read -r pid arguments; do
  state=gone sockets=0
  if read -r stat 2> /dev/null < "/proc/$pid/stat"; then
    stat=${stat##*) }
    state=${stat%% *}
    for fd in "/proc/$pid/fd/"*; do
      [ ! -S "$fd" ] || sockets=$((sockets + 1))
    done
  fi
  records+=("pid $pid $state $sockets $arguments")
done < pidbin/pids
printf '%s\n' "${records[@]}"
echo "quiet $quiet $quiet_us"
echo "elapsed_us $((returned - started))"
ended() { [ -s state/hang-ended ]; }
for _ in $(seq 20); do
  ! ended || break
  sleep 0.1
done
if ended; then echo ended; else echo open; fi
for record in "${records[@]}"; do
  read -r _ pid state _ <<< "$record"
  [ "$state" = gone ] || [ "$state" = Z ] || kill -KILL "$pid" 2> /dev/null
done
for _ in $(seq 50); do
  ! ended || break
  sleep 0.1
done
echo "outer $outer"
SH
# held <path> [<assignment>...]: held.sh, the stand-in holding the request for <path> open (for
# /rate_limit, after the route's 403 of a spent budget with no reset, 0.4 s in), each assignment
# passed to drive.
held() {
  github never
  echo "$1" > "$work/state/hang"
  if [ "$1" = /rate_limit ]; then
    reply 403 "API rate limit exceeded for installation ID 1."
    echo 'x-ratelimit-remaining: 0' > "$work/state/reply-headers"
    echo 0.4 > "$work/state/route-delay"
  fi
  shift
  : > "$work/pidbin/pids"
  rm -rf "$work/heldtmp"
  mkdir "$work/heldtmp"
  drive --no-worker PATH="$work/pidbin:$PATH" TMPDIR="$work/heldtmp" DEADLINE="$(($(date +%s) + 20))" "$@" -- \
    'bash "$PWD/held.sh"'
}
# logged <route>: how many gh api calls of that route the pid log holds.
logged() { awk -v route="$1" '$2 == "api" && $3 == route' "$work/pidbin/pids" | wc -l | tr -d ' '; }
# breaking: the readings held.sh took once its waiter returned that this case refuses: a logged
# process neither gone nor a zombie, or one holding a socket. read_count: how many it read.
breaking() { awk '$1 == "pid" && (($3 != "gone" && $3 != "Z") || $4 != 0)' <<<"$out"; }
read_count() { awk '$1 == "pid"' <<<"$out" | wc -l | tr -d ' '; }
# quiet_fits: the caller's group was quiet within 1 s of its timeout's return, and the waiter
# returned within the caller's 4 s (3 s for its timeout and that 1 s).
quiet_fits() {
  awk '$1 == "quiet" { complete = ($2 == "complete" && $3 <= 1000000) }
       $1 == "elapsed_us" { elapsed = ($2 <= 4000000) }
       END { print (complete && elapsed) ? "true" : "false" }' <<<"$out"
}
# The copy's timeout: --foreground dropped, so it leads a group of its own.
escaping='timeout() { [ "$1" != --foreground ] || shift; command timeout "$@"; }'
held /rate_limit
check "the caller's timeout ended it, after the stand-in took the call and the rate_limit read" \
  "$(is "$(contains "$out" '^outer 124$')|$(calls /repos/o/r/pulls/1)|$(calls /rate_limit)" 'true|1|1')"
check "the pid log holds the gh of that rate_limit read, and each logged process was read" \
  "$(is "$(logged rate_limit)|$(read_count)" "1|$(wc -l < "$work/pidbin/pids" | tr -d ' ')")"
check "the caller's group was quiet within 1 s of its timeout's return, within the caller's 4 s" "$(quiet_fits)"
check "and then each logged gh was gone or a zombie, holding no socket" "$(is "$(breaking)" '')"
check "and the stand-in saw the rate_limit read's connection end" \
  "$(is "$(contains "$out" '^ended$')|$(awk '{ print $2 }' "$work/state/hang-ended")" 'true|/rate_limit')"
held /rate_limit GH_READ="$(mutant _gh_read_reset "$escaping; _gh_read_reset_original \"\$@\"")"
check "NC: the copy read the rate_limit route too, its gh in the pid log" \
  "$(is "$(calls /rate_limit)|$(logged rate_limit)" '1|1')"
check "NC: the caller's group was quiet within 1 s, the group that escaped it aside" "$(quiet_fits)"
check "NC: a rate_limit read under a timeout with no --foreground fails the case" \
  "$(fails_there "$(is "$(breaking)" '')")"
check "NC: its gh was running and holding a socket when the waiter returned, its connection open" \
  "$(is "$(contains "$out" '^pid [0-9]* [RSD] [1-9][0-9]* api rate_limit ')|$(contains "$out" '^open$')" 'true|true')"
held /repos/o/r/pulls/1
check "the run's cut: the caller's timeout ended it, after the stand-in took the call alone" \
  "$(is "$(contains "$out" '^outer 124$')|$(calls /repos/o/r/pulls/1)|$(calls /rate_limit)" 'true|1|0')"
check "the run's cut: the pid log holds the gh of that call, and each logged process was read" \
  "$(is "$(logged repos/o/r/pulls/1)|$(read_count)" "1|$(wc -l < "$work/pidbin/pids" | tr -d ' ')")"
check "the run's cut: the caller's group was quiet within 1 s of its timeout's return, within the caller's 4 s" "$(quiet_fits)"
check "the run's cut: and then each logged gh was gone or a zombie, holding no socket" "$(is "$(breaking)" '')"
check "the run's cut: and the stand-in saw the call's connection end" \
  "$(is "$(contains "$out" '^ended$')|$(awk '{ print $2 }' "$work/state/hang-ended")" 'true|/repos/o/r/pulls/1')"
held /repos/o/r/pulls/1 GH_READ="$(mutant _gh_read_run "$escaping; _gh_read_run_original \"\$@\"")"
check "the run's cut NC: the copy made the call too, its gh in the pid log" \
  "$(is "$(calls /repos/o/r/pulls/1)|$(logged repos/o/r/pulls/1)" '1|1')"
check "the run's cut NC: the caller's group was quiet within 1 s, the group that escaped it aside" "$(quiet_fits)"
check "the run's cut NC: a run under a timeout with no --foreground fails the case" \
  "$(fails_there "$(is "$(breaking)" '')")"
check "the run's cut NC: its gh was running and holding a socket when the waiter returned, its connection open" \
  "$(is "$(contains "$out" '^pid [0-9]* [RSD] [1-9][0-9]* api repos/o/r/pulls/1')|$(contains "$out" '^open$')" 'true|true')"
rm -rf "$work/pidbin" "$work/held.sh" "$work/heldtmp"

echo "case: a child that outlives a TERM sent to the helper's shell alone gives the helper its own status"
# A trapped signal ends the helper's wait with 128 + its number, 143 for a TERM, and the child can
# end, and the shell reap it, before the helper looks again: the helper must then return the
# child's own status, 0, 17 or one above 128. The child, outlives.sh, ignores TERM, waits until its
# parent, the shell that runs the helper, sleeps in that wait (state S in /proc/<pid>/stat: nothing
# else that shell does sleeps), and sends that shell alone a TERM. The shell's kill, a function the
# helper's trap calls by name, runs the real one and then, for the trap's TERM to the child, lets
# the child exit and returns only once the shell has reaped it (/proc/<pid> gone): the helper looks
# again with its child reaped, as on a loaded host, every time. The NC is the helper as it was,
# which took the 143 for the child's status once kill -0 found the child gone.
mkdir -p "$work/outlives"
cat > "$work/outlives/outlives.sh" <<'SH'
# outlives.sh <directory> <status>: ignores TERM, sends its parent a TERM once the parent sleeps,
# and exits with <status> once <directory>/go exists.
trap '' TERM
parent_state() {
  local line
  read -r line < "/proc/$PPID/stat" || return
  line=${line##*) }
  echo "${line%% *}"
}
for _ in $(seq 1000); do
  [ "$(parent_state)" != S ] || break
  sleep 0.01
done
kill -s TERM "$PPID"
for _ in $(seq 1000); do
  [ ! -e "$1/go" ] || break
  sleep 0.01
done
exit "$2"
SH
outlives_call='kill() {
  builtin kill "$@" || return
  if [ "$1 $2" = "-s TERM" ]; then
    : > "$CASE_DIR/go"
    for _ in $(seq 1000); do
      [ -e "/proc/$3" ] || break
      sleep 0.01
    done
    [ -e "/proc/$3" ] || echo reaped
  fi
}
_gh_read_forward bash "$CASE_DIR/outlives.sh" "$CASE_DIR" "$WANT"
echo "status $?"'
# outlives <status> [<assignment>...]: the helper's run of outlives.sh, which exits with <status>,
# each assignment passed to drive.
outlives() {
  rm -f "$work/outlives/go"
  drive --no-worker CASE_DIR="$work/outlives" WANT="$1" "${@:2}" -- "$outlives_call"
}
# The helper as gh-read.sh held it before it waited again for a child kill -0 finds gone.
forward_before=$(cat <<'SH'
  local pid='' pending='' stdin='' status=0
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
    wait "$pid" || status=$?
    if [ "$status" -le 128 ] || ! kill -0 "$pid" 2> /dev/null; then
      break
    fi
  done
  trap - TERM INT HUP
  return "$status"
SH
)
for want in 0 17 200; do
  outlives "$want"
  check "exit $want: the shell trapped the TERM and reaped the child before the helper looked again, and the helper returns $want" \
    "$(is "$status|$out|$err" "0|reaped
status $want|")"
done
outlives 17 GH_READ="$(mutant _gh_read_forward "$forward_before")"
check "NC: the helper as it was returns the TERM's 143 for the child that exited 17" \
  "$([ "$(fails_there "$(is "$status|$out|$err" "0|reaped
status 17|")")" = true ] && [ "$out" = "reaped
status 143" ] && echo true || echo false)"
rm -rf "$work/outlives"

echo "case: an error of the stand-in's own reaches the log as its traceback"
# The stand-in drops one kind of error alone: a ConnectionError, its write into a socket gh
# closed. Any other error is a fault of its own, and it prints the traceback, so a case the fault
# breaks shows why beside it; a fault that printed nothing left gh's EOF as its only trace (run
# 45066092231: an int('') on a half-written spent-until). A second stand-in, its stderr kept in a
# file, takes a spend that is no number. The server prints an error before it closes the
# connection, so the traceback is in the file by the time the request has ended.
mkdir -p "$work/fault-state"
echo 'not a number' > "$work/fault-state/spend-for"
stand_in "$work/fault-state" "$work/fault-port" "$work/fault-err"
answer=$(python3 - "$(<"$work/fault-port")" <<'PY'
import http.client
import sys

try:
    connection = http.client.HTTPConnection("127.0.0.1", int(sys.argv[1]), timeout=30)
    connection.request("GET", "/repos/o/r/pulls/1")
    print(connection.getresponse().status)
except http.client.RemoteDisconnected:
    print("no answer")
except OSError as error:
    print(f"error: {error}")
PY
)
check "the stand-in answers nothing" "$(is "$answer" 'no answer')"
check "and prints a traceback that names the fault" \
  "$(contains "$(<"$work/fault-err")" "^ValueError: invalid literal for int() with base 10: 'not a number'$")"

echo "case: a socket closed under the stand-in's answer prints nothing"
# gh drops the slower of two requests it raced, and the stand-in's write into that socket raises a
# ConnectionError, which is no fault and prints nothing. A third stand-in, its stderr kept in a
# file, holds a release's answer release-delay seconds. The client resets its connection once the
# stand-in has logged the request, a second before the answer is due, so the answer is written
# into a reset socket. The stand-in's thread count back at idle says the request has ended, and
# with it any traceback the stand-in would print, before the file is read.
mkdir -p "$work/drop-state"
touch "$work/drop-state/release"
echo 1 > "$work/drop-state/release-delay"
: > "$work/drop-state/log"
stand_in "$work/drop-state" "$work/drop-port" "$work/drop-err"
threads() { awk '$1 == "Threads:" { print $2 }' "/proc/${servers[-1]}/status"; }
idle=$(threads)
closed=$(python3 - "$(<"$work/drop-port")" "$work/drop-state/log" <<'PY'
import socket
import struct
import sys
import time

port, log = int(sys.argv[1]), sys.argv[2]
try:
    client = socket.create_connection(("127.0.0.1", port), timeout=30)
    client.sendall(b"GET /repos/o/r/releases/tags/v1 HTTP/1.1\r\nHost: api.github.localhost\r\n\r\n")
    for _ in range(600):
        with open(log) as handle:
            if any(line.split()[2:] == ["/repos/o/r/releases/tags/v1"] for line in handle):
                break
        time.sleep(0.05)
    else:
        sys.exit("the stand-in logged no request")
    client.setsockopt(socket.SOL_SOCKET, socket.SO_LINGER, struct.pack("ii", 1, 0))
    client.close()
    print("reset")
except OSError as error:
    print(f"error: {error}")
PY
) || true
for _ in $(seq 600); do
  [ "$(threads)" -le "$idle" ] && break
  sleep 0.05
done
check "the client resets its request once the stand-in has read it" "$(is "$closed" reset)"
check "the stand-in ends the request" "$(is "$(threads)" "$idle")"
check "and prints nothing for the closed socket" "$(is "$(<"$work/drop-err")" '')"

echo "case: on a GitHub runner, the job's start is read off the real Runner.Worker"
if [ "${GITHUB_ACTIONS:-}" = true ]; then
  # This harness's step runs inside ci.yaml's test job, whose limit is 30 minutes, so a job still
  # running started less than 30 minutes ago and no later than now.
  now=$(date +%s)
  if deadline=$(JOB_TIMEOUT_MINUTES=30 bash -c 'source "$1"; _gh_read_deadline' _ "$script_dir/gh-read.sh"); then
    deadline=${deadline%% *}
    check "finds this job's Runner.Worker" true
    check "whose start is no later than now" "$(at_least "$((now + 1))" "$((deadline - 1800))")"
    check "and less than the job's 30 minutes ago" "$(at_least "$((deadline - 1800))" "$((now - 1800))")"
  else
    check "finds this job's Runner.Worker ($deadline)" false
  fi
else
  echo "  SKIP: not on a GitHub runner (GITHUB_ACTIONS is not true)"
fi

summary "gh-read.sh's wait for a spent API budget and its retry ladder"
