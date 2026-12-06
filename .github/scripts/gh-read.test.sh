#!/usr/bin/env bash
# Tests for gh-read.sh: gh_wait_reset, which waits out a spent API budget when its reset falls
# before the job's or the step's limit and fails by name when it does not, and gh_read's ladder,
# which takes each attempt through it and decides from the command's class and each attempt's
# answer whether to make another.
#
# Every case runs the real gh, or the real git, against a stand-in GitHub, a local HTTP server
# (.github/scripts/gh-read-stand-in.py), so the answers the helper reads, their status and
# headers, are the ones gh and git get. gh reaches it as GitHub's local host
# (GH_HOST=github.localhost, which gh calls over plain http at api.github.localhost) through
# HTTP_PROXY, and git through http_proxy, at http://github.localhost/o/r.git, whose smart HTTP the
# stand-in serves with the real `git http-backend`. The server spends the
# repository's budget at the first route a case calls, for as many seconds as the case asks, so
# the refusal does not hang on how fast gh starts on a loaded machine: until then it answers every
# route 403 with x-ratelimit-remaining: 0, x-ratelimit-reset: that epoch and GitHub's own message,
# and its rate_limit route reports the core budget at 0 with that reset; after it, a route answers
# what the case asked for (a body, or a 404), or the answers the case planned for that route, one
# a request. Each count is of the route's requests, the rate_limit reads apart.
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
    GH_READ="$script_dir/gh-read.sh" GH_HOST=github.localhost GH_TOKEN=t \
    GH_CONFIG_DIR="$work/gh-config" GH_NO_UPDATE_NOTIFIER=1 GH_PROMPT_DISABLED=1 \
    HTTP_PROXY="http://127.0.0.1:$port" http_proxy="http://127.0.0.1:$port" NO_PROXY= no_proxy= \
    GIT_TERMINAL_PROMPT=0 GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null \
    GH_RETRY_SECONDS=0 "${assignments[@]}" "${command[@]}" 2> "$work/err")
  status=$?
  set -e
  err=$(<"$work/err")
}

# calls <path>: how many requests the stand-in GitHub answered for that path.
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

# The stand-in clock (the stand-in GitHub's header says what it is). $work/clockbin holds a sleep
# that waits one real second, then adds its whole seconds less that one to the stand-in's
# clock-offset, so the clock moves by the seconds it was asked for, and a date whose `+%s` (and
# `+%s%N`, gh_read's window) answers the real time plus that offset, every other form of it being
# the real date's.
#
# A case that counts a ladder's attempts freezes the clock (freeze_clock): it then stands still
# but for the sleeps, for the helper and the stand-in GitHub alike, so an attempt takes no time on
# it however slow the machine, and the count is the ladder's alone. The sleep then waits no real
# time, takes a fraction too (GH_RETRY_SECONDS=1 sleeps 0.5 s), adds its whole seconds to the
# offset, and records what it was asked for in the state's `pauses`.
mkdir -p "$work/clockbin"
{
  printf '#!/usr/bin/env bash\nset -euo pipefail\nstate=%q\nreal_sleep=%q\n' "$work/state" "$(command -v sleep)"
  cat <<'SH'
offset=$(cat "$state/clock-offset" 2>/dev/null || echo 0)
if [ -f "$state/clock-frozen" ]; then
  if ! [[ $# -eq 1 && $1 =~ ^[0-9]+(\.[0-9]+)?$ ]]; then
    echo "the frozen stand-in clock's sleep takes seconds, not '$*'" >&2
    exit 2
  fi
  echo "$1" >> "$state/pauses"
  echo "$((offset + ${1%%.*}))" > "$state/clock-offset.next"
  mv "$state/clock-offset.next" "$state/clock-offset"
  exit 0
fi
if ! [[ $# -eq 1 && $1 =~ ^[0-9]+$ ]]; then
  echo "the stand-in clock's sleep takes whole seconds, not '$*'" >&2
  exit 2
fi
# A second of real time before the clock moves: a helper that did not wait for its sleep (one
# that sent it to the background) makes its next call inside that second, before the clock has
# moved, and the stand-in refuses it as a real GitHub would.
"$real_sleep" 1
echo "$((offset + $1 - 1))" > "$state/clock-offset.next"
mv "$state/clock-offset.next" "$state/clock-offset"
SH
} > "$work/clockbin/sleep"
{
  printf '#!/usr/bin/env bash\nstate=%q\nreal_date=%q\n' "$work/state" "$(command -v date)"
  cat <<'SH'
if [ "$*" = +%s ] || [ "$*" = +%s%N ]; then
  if [ -f "$state/clock-frozen" ]; then
    now=$(cat "$state/clock-frozen")
  else
    now=$("$real_date" +%s)
  fi
  now=$((now + $(cat "$state/clock-offset" 2>/dev/null || echo 0)))
  if [ "$*" = +%s ]; then echo "$now"; else echo "${now}000000000"; fi
else
  exec "$real_date" "$@"
fi
SH
} > "$work/clockbin/date"
chmod +x "$work/clockbin/sleep" "$work/clockbin/date"
# drive_on_clock <as for drive>: drive with the stand-in clock's sleep and date first on PATH, so a
# wait the helper sleeps takes a second and a call it makes after the wait reaches the stand-in that
# many seconds later by the stand-in's clock. The case's `github` starts the clock at the real time.
drive_on_clock() { drive PATH="$work/clockbin:$PATH" "$@"; }
# freeze_clock: this case's stand-in clock stands still at the real time but for the sleeps.
freeze_clock() { date +%s > "$work/state/clock-frozen"; }
# pauses: the seconds the helper slept on the frozen clock, in order, each with a space after it.
pauses() { [ ! -f "$work/state/pauses" ] || tr '\n' ' ' < "$work/state/pauses"; }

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
# must not sleep reads whether the helper slept from the record, not from the time it took. It
# passes GH_RETRY_SECONDS=10, which a case's own assignment overrides: under drive's 0 the ladder
# sleeps none of its waits, so a wait it wrongly made would never reach the record.
drive_recording_sleep() {
  sleep_stand_in
  if [ "$1" = --no-worker ]; then
    shift
    drive --no-worker PATH="$work/sleepbin:$PATH" GH_RETRY_SECONDS=10 "$@"
  else
    drive PATH="$work/sleepbin:$PATH" GH_RETRY_SECONDS=10 "$@"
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

echo "case: gh_read makes one request on a permanent 404"
# A 404 is an answer a retry cannot change, so the ladder makes no further request.
github never 404
drive_recording_sleep JOB_TIMEOUT_MINUTES=5 -- 'gh_read gh api repos/o/r/pulls/1'
check "fails" "$(is "$status" 1)"
check "after one request (made $(calls /repos/o/r/pulls/1))" "$(is "$(calls /repos/o/r/pulls/1)" 1)"
check "with no sleep" "$(is "$(slept)" '')"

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
# A 504 is a fault of the network to the read ladder, whatever its message says: six attempts in
# its two minutes, with GH_RETRY_SECONDS=10 here so the pauses it sleeps are the ladder's own, on
# the frozen clock, so the count does not hang on how fast the attempts run.
github never
freeze_clock
reply 504 "API rate limit exceeded for installation ID 1."
drive_on_clock JOB_TIMEOUT_MINUTES=5 GH_RETRY_SECONDS=10 -- 'gh_read gh api repos/o/r/pulls/1'
check "fails as gh does" "$(is "$status" 1)"
check "after six attempts, one call each" "$(is "$(calls /repos/o/r/pulls/1)" 6)"
check "sleeping only the ladder's pauses" "$(is "$(pauses)" '5 10 20 40 40 ')"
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
# from a subshell, whose exec does not ignore them. The gh first on PATH here records how it was
# started to treat INT and QUIT, then runs the real gh; the helper takes it for the real gh.
# It records them through a python3 child, which starts with that gh's dispositions (a signal
# ignored stays ignored across fork and exec, and one at its default stays at its default), and not
# through /proc, whose status holds no SigIgn mask under some kernels (gVisor's). Python's signal
# module reads each disposition when it starts: getsignal answers SIG_IGN for a signal ignored on
# entry, else default_int_handler for INT, which Python installs only over a default INT, and
# SIG_DFL for QUIT. Any other answer, or none, fails the check.
rm -rf "$work/maskbin"
mkdir -p "$work/maskbin"
cat > "$work/dispositions.py" <<'PY'
import signal


def disposition(signum, default):
    handler = signal.getsignal(signum)
    if handler == signal.SIG_IGN:
        return "ignored"
    return "default" if handler == default else "unknown"


print(f"INT={disposition(signal.SIGINT, signal.default_int_handler)}"
      f" QUIT={disposition(signal.SIGQUIT, signal.SIG_DFL)}")
PY
printf '%s\n' '#!/usr/bin/env bash' \
  "\"$(command -v python3)\" \"$work/dispositions.py\" > \"$work/dispositions\"" \
  "exec $(command -v gh) \"\$@\"" > "$work/maskbin/gh"
chmod +x "$work/maskbin/gh"
github never
drive JOB_TIMEOUT_MINUTES=5 PATH="$work/maskbin:$PATH" -- 'gh_wait_reset gh api repos/o/r/pulls/1'
dispositions=$(cat "$work/dispositions" 2> /dev/null || true)
check "the call was answered through the recording gh" "$(is "$status|$out" '0|{"title":"t"}')"
check "with neither INT nor QUIT ignored (read: ${dispositions:-nothing})" \
  "$(is "$dispositions" 'INT=default QUIT=default')"
rm -rf "$work/maskbin" "$work/dispositions.py" "$work/dispositions"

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

# gh_read's ladder by answer (gh-read.sh's header): a permanent 4xx is one request, a read that
# met a fault of the network is made again for two minutes, and a write keeps three attempts.
# plan <route> <answer>...: this case's GitHub answers that route's requests in turn, the last
# answer again for every later one (the stand-in GitHub's `answers`).
plan() { echo "$*" >> "$work/state/answers"; }
# requests_between <path> <first> <last>: the stand-in seconds from that path's first-th request to
# its last-th.
requests_between() { echo $(($(nth_at "$1" "$3") - $(nth_at "$1" "$2"))); }

echo "case: a 401 makes one request"
github never
plan /repos/o/r/pulls/1 401
drive_recording_sleep JOB_TIMEOUT_MINUTES=5 -- 'gh_read gh api repos/o/r/pulls/1'
check "fails after one request, with no sleep" "$(is "$status|$(calls /repos/o/r/pulls/1)|$(slept)" '1|1|')"
check "gh's words reach stderr" "$(contains "$err" '^gh: Unauthorized (HTTP 401)$')"

echo "case: a 403 that is no rate limit makes one request"
github never
plan /repos/o/r/pulls/1 403
drive_recording_sleep JOB_TIMEOUT_MINUTES=5 -- 'gh_read gh api repos/o/r/pulls/1'
check "fails after one request, with no sleep" "$(is "$status|$(calls /repos/o/r/pulls/1)|$(slept)" '1|1|')"
check "and reads no rate limit" "$(is "$(calls /rate_limit)" 0)"

# The cases below that count a read's attempts run on the frozen stand-in clock: an attempt takes
# no time on it, so each count is the ladder's own and no slow machine shortens it.
echo "case: a 502 three times and then a 200 succeeds"
github never
freeze_clock
plan /repos/o/r/pulls/1 502 502 502 200
drive_on_clock JOB_TIMEOUT_MINUTES=5 GH_RETRY_SECONDS=10 -- 'gh_read gh api repos/o/r/pulls/1'
check "prints the answer" "$(is "$status|$out" '0|{"title":"t"}')"
check "of its fourth request" "$(is "$(calls /repos/o/r/pulls/1)" 4)"
check "after waits of 5, 10 and 20 s" "$(is "$(pauses)" '5 10 20 ')"

echo "case: a 502 for 60 stand-in seconds and then a 200 succeeds"
# The 60-s outage: on the stand-in clock the attempts come at 0, 5, 15, 35 and 75 s, and the fifth
# is the first past it.
github never
freeze_clock
echo "60 502" > "$work/state/outage"
drive_on_clock GH_RETRY_SECONDS=10 -- 'gh_read gh api repos/o/r/pulls/1'
check "prints the answer" "$(is "$status|$out" '0|{"title":"t"}')"
check "of its fifth request" "$(is "$(calls /repos/o/r/pulls/1)" 5)"
check "which came at 75 s, past the outage's 60 ($(requests_between /repos/o/r/pulls/1 1 5) s after the first)" \
  "$(is "$(requests_between /repos/o/r/pulls/1 1 5)" 75)"

echo "case: a 5xx that never ends makes 6 attempts with GH_RETRY_SECONDS=0, 1 and 10"
# GH_RETRY_SECONDS scales what the ladder sleeps, never how many attempts it makes: the frozen
# clock's sleep records each pause and returns at once.
for scale in 0 1 10; do
  github never
  freeze_clock
  plan /repos/o/r/pulls/1 503
  drive_on_clock GH_RETRY_SECONDS=$scale -- 'gh_read gh api repos/o/r/pulls/1'
  case $scale in
    0) want='' ;;
    1) want='0.5 1 2 4 4 ' ;;
    10) want='5 10 20 40 40 ' ;;
  esac
  check "GH_RETRY_SECONDS=$scale: fails after 6 requests (made $(calls /repos/o/r/pulls/1)), sleeping '$want'" \
    "$(is "$status|$(calls /repos/o/r/pulls/1)|$(pauses)" "1|6|$want")"
done

echo "case: gh_read --window 40 makes the attempts of a 503 that never ends that start within 40 s"
# The waits 5, 10 and 20 s start attempts at 5, 15 and 35 s; the next, after 40 s, would start
# past the window. registry_read passes the option on as it is.
for reader in gh_read registry_read; do
  github never
  freeze_clock
  plan /repos/o/r/pulls/1 503
  drive_on_clock GH_RETRY_SECONDS=10 -- "$reader --window 40 --bound 20 gh api repos/o/r/pulls/1"
  check "$reader: fails after 4 requests (made $(calls /repos/o/r/pulls/1)), sleeping '5 10 20 '" \
    "$(is "$status|$(calls /repos/o/r/pulls/1)|$(pauses)" "1|4|5 10 20 ")"
done

echo "case: a --window or --bound gh_read cannot take is refused by name and makes no request"
for option in '--window 29' '--window 121' '--window 4m' '--bound 0' '--bound 2s'; do
  github never
  plan /repos/o/r/pulls/1 503
  drive -- "gh_read $option gh api repos/o/r/pulls/1"
  check "$option: exits 1 having made no request" "$(is "$status|$(calls /repos/o/r/pulls/1)" "1|0")"
  check "$option: names the option and the value" \
    "$(contains "$err" "^::error::gh-read.sh: gh_read ${option%% *} '${option#* }': ")"
done

echo "case: a 502 that never ends stops within 2 stand-in minutes"
github never
freeze_clock
plan /repos/o/r/pulls/1 502
drive_on_clock GH_RETRY_SECONDS=10 -- 'gh_read gh api repos/o/r/pulls/1'
check "fails after 6 requests" "$(is "$status|$(calls /repos/o/r/pulls/1)" '1|6')"
check "the last of them started at 115 s, before 120 stand-in seconds had passed ($(requests_between /repos/o/r/pulls/1 1 6) s)" \
  "$(is "$(requests_between /repos/o/r/pulls/1 1 6)" 115)"

echo "case: a 502 that never ends stops within a shorter step limit"
# STEP_TIMEOUT_MINUTES=1 under the stand-in Runner.Worker: the step's 60 s less the 30 s margin
# leave 30, so the attempts come at 0, 5 and 15 s, and the 20-s wait after the third would end past
# them.
github never
freeze_clock
plan /repos/o/r/pulls/1 502
drive_on_clock STEP_TIMEOUT_MINUTES=1 GH_RETRY_SECONDS=10 -- 'gh_read gh api repos/o/r/pulls/1'
check "fails after 3 requests" "$(is "$status|$(calls /repos/o/r/pulls/1)" '1|3')"
check "the last of them within the 30 s the step's limit leaves ($(requests_between /repos/o/r/pulls/1 1 3) s)" \
  "$(below "$(requests_between /repos/o/r/pulls/1 1 3)" 30)"

echo "case: a dropped connection is tried again"
github never
plan /repos/o/r/pulls/1 drop 200
drive JOB_TIMEOUT_MINUTES=5 -- 'gh_read gh api repos/o/r/pulls/1'
check "prints the answer of the second request" "$(is "$status|$out|$(calls /repos/o/r/pulls/1)" '0|{"title":"t"}|2')"
check "after gh's words for the dropped one" "$(contains "$err" ': EOF$')"

echo "case: a stalled connection is cut at the time left"
# JOB_TIMEOUT_MINUTES=1, with the stand-in clock 25 s ahead of the job's start: of the job's 60 s,
# less the 30 s margin, about 5 are left (the start is read in whole seconds), so the attempt
# runs under timeout to them, the request the stand-in holds is cut there, and no wait fits after
# it.
github never
plan /repos/o/r/pulls/1 stall
echo 25 > "$work/state/clock-offset"
began=$(date +%s)
drive_on_clock JOB_TIMEOUT_MINUTES=1 -- 'gh_read gh api repos/o/r/pulls/1'
took=$(($(date +%s) - began))
check "fails after one request" "$(is "$status|$(calls /repos/o/r/pulls/1)" '1|1')"
check "cut at the seconds left, not held to the stand-in's 300 ($took s)" \
  "$([ "$took" -ge 3 ] && [ "$took" -lt 20 ] && echo true || echo false)"

echo "case: a read that names no --bound and stalls once is cut at its default bound and tried again"
# The job's limit leaves minutes, so the bound that cuts the request the stand-in holds is the
# read's own, GH_READ_BOUND, set to 3 s after sourcing to keep the case short; the second request
# is answered.
github never
plan /repos/o/r/pulls/1 stall 200
began=$(date +%s)
drive JOB_TIMEOUT_MINUTES=5 -- 'GH_READ_BOUND=3; gh_read gh api repos/o/r/pulls/1'
took=$(($(date +%s) - began))
check "prints the answer of the second request" \
  "$(is "$status|$out|$(calls /repos/o/r/pulls/1)" '0|{"title":"t"}|2')"
check "the first cut at the 3-s bound, not held to the stand-in's 300 s or the job's limit ($took s)" \
  "$([ "$took" -ge 3 ] && [ "$took" -lt 30 ] && echo true || echo false)"

echo "case: a read that names no --bound and stalls once in a one-minute step is tried again within it"
# STEP_TIMEOUT_MINUTES=1 under the stand-in Runner.Worker: the step's 60 s less the 30 s margin
# leave about 30, fewer than GH_READ_BOUND's 35, so a first attempt cut at the seconds left would
# leave no second. The first runs to half of what is left once the ladder's first wait (none at
# drive's GH_RETRY_SECONDS=0) and timeout's 5-s kill grace are set aside, about 12 s, and the second
# request is answered before the deadline.
github never
plan /repos/o/r/pulls/1 stall 200
began=$(date +%s)
drive STEP_TIMEOUT_MINUTES=1 -- 'gh_read gh api repos/o/r/pulls/1'
took=$(($(date +%s) - began))
check "prints the answer of the second request" \
  "$(is "$status|$out|$(calls /repos/o/r/pulls/1)" '0|{"title":"t"}|2')"
check "within the 30 s the step's limit leaves before its margin ($took s)" "$(below "$took" 30)"

echo "case: a write that stalls is not cut at a read's default bound"
# JOB_TIMEOUT_MINUTES=1, with the stand-in clock 15 s ahead of the job's start: of the job's 60 s,
# less the 30 s margin, about 15 are left, so the POST's attempt runs to them, past the 3-s bound a
# read takes here, and no wait fits after it.
github never
plan /repos/o/r/check-runs stall 200
echo 15 > "$work/state/clock-offset"
began=$(date +%s)
drive_on_clock JOB_TIMEOUT_MINUTES=1 -- \
  'GH_READ_BOUND=3; gh_read gh api --method POST repos/o/r/check-runs -f name=ci-ok'
took=$(($(date +%s) - began))
check "fails after one request" "$(is "$status|$(calls /repos/o/r/check-runs)" '1|1')"
check "cut at the seconds left, not at the read's bound ($took s)" \
  "$([ "$took" -ge 10 ] && [ "$took" -lt 30 ] && echo true || echo false)"

echo "case: a read whose deadline margin is spent makes one bounded attempt and no retry"
# A step can start past its limit's margin: a job's `if: always()` report step runs after its
# job's timeout-minutes has cut the job, and ci-ok-report.sh must still post there. So the read is
# made once, and the attempt has a bound: a stalled answer does not hold it until the stand-in's
# 300 s, and no second request follows.
github never
echo 35 > "$work/state/clock-offset"
drive_on_clock STEP_TIMEOUT_MINUTES=1 JOB_TIMEOUT_MINUTES=360 -- 'gh_read gh api repos/o/r/pulls/1'
check "an answered read past the margin succeeds with one request" \
  "$(is "$status|$(calls /repos/o/r/pulls/1)|$out" '0|1|{"title":"t"}')"
github never
plan /repos/o/r/pulls/1 stall
echo 35 > "$work/state/clock-offset"
began=$(date +%s)
drive_on_clock STEP_TIMEOUT_MINUTES=1 JOB_TIMEOUT_MINUTES=360 -- 'gh_read gh api repos/o/r/pulls/1'
took=$(($(date +%s) - began))
check "a stalled read past the margin fails after one request" \
  "$(is "$status|$(calls /repos/o/r/pulls/1)" '1|1')"
check "within a bound, not held to the stand-in's 300 s ($took s)" \
  "$([ "$took" -lt 60 ] && echo true || echo false)"

echo "case: a paginated read whose second page answers 404 makes no further request"
github never
echo "/repos/o/r/pulls 2" > "$work/state/pages"
plan '/repos/o/r/pulls?page=2' 404
drive_recording_sleep JOB_TIMEOUT_MINUTES=5 -- 'gh_read gh api --paginate repos/o/r/pulls'
check "fails after its two pages' requests" "$(is "$status|$(calls /repos/o/r/pulls)" '1|2')"
check "with no sleep and nothing on stdout" "$(is "$(slept)|$out" '|')"
check "gh's words for the 404 reach stderr" "$(contains "$err" '^gh: Not Found (HTTP 404)$')"

echo "case: a paginated read whose second page answers 502 twice is read whole on the third attempt, with no part of a failed attempt printed"
github never
echo "/repos/o/r/pulls 2" > "$work/state/pages"
plan '/repos/o/r/pulls?page=2' 502 502 200
drive JOB_TIMEOUT_MINUTES=5 -- 'gh_read gh api --paginate repos/o/r/pulls'
check "exits 0 after three attempts of two pages each" "$(is "$status|$(calls /repos/o/r/pulls)" '0|6')"
check "and prints the third's two pages alone" "$(is "$out" '[{"page":1},{"page":2}]')"

echo "case: a POST answered 404 makes one request"
github never
plan /repos/o/r/check-runs 404
drive_recording_sleep JOB_TIMEOUT_MINUTES=5 -- 'gh_read gh api --method POST repos/o/r/check-runs -f name=ci-ok'
check "fails after one request, with no sleep" "$(is "$status|$(calls /repos/o/r/check-runs)|$(slept)" '1|1|')"

echo "case: a POST answered 502 makes three"
github never
plan /repos/o/r/check-runs 502
drive_recording_sleep JOB_TIMEOUT_MINUTES=5 -- 'gh_read gh api --method POST repos/o/r/check-runs -f name=ci-ok'
check "fails after three requests" "$(is "$status|$(calls /repos/o/r/check-runs)" '1|3')"
check "10 and 20 s apart" "$(is "$(slept | tr '\n' ' ')" '10 20 ')"

echo "case: a PATCH answered 502 makes three"
github never
plan /repos/o/r/check-runs/5 502
echo '{"conclusion":"success"}' > "$work/patch.json"
drive_recording_sleep JOB_TIMEOUT_MINUTES=5 -- 'gh_read gh api --silent --method PATCH repos/o/r/check-runs/5 --input "$PWD/patch.json"'
check "fails after three requests, 10 and 20 s apart" \
  "$(is "$status|$(calls /repos/o/r/check-runs/5)|$(slept | tr '\n' ' ')" '1|3|10 20 ')"

echo "case: a DELETE answered 404 makes one"
github never
plan /repos/o/r/issues/7/labels/large 404
drive_recording_sleep JOB_TIMEOUT_MINUTES=5 -- 'gh_read gh api --method DELETE repos/o/r/issues/7/labels/large --silent'
check "fails after one request, with no sleep" "$(is "$status|$(calls /repos/o/r/issues/7/labels/large)|$(slept)" '1|1|')"

echo "case: a POST that the stand-in records and then drops makes at most three"
# GitHub may have taken a write whose answer never came, so it is made no more than a 5xx's three
# times.
github never
plan /repos/o/r/check-runs drop
drive JOB_TIMEOUT_MINUTES=5 -- 'gh_read gh api --method POST repos/o/r/check-runs -f name=ci-ok'
posts="$status|$(calls /repos/o/r/check-runs)|$(grep -c '"name":"ci-ok"' "$work/state/bodies" || true)"
check "fails after three requests, each one's body recorded ($posts)" "$(is "$posts" '1|3|3')"

echo "case: a graphql query through --input takes the read ladder"
github never
freeze_clock
plan /graphql 502
echo '{"query":"  query { repository(owner: \"o\", name: \"r\") { id } }"}' > "$work/query.json"
drive_on_clock JOB_TIMEOUT_MINUTES=5 -- 'gh_read gh api graphql --input "$PWD/query.json"'
check "fails after six requests" "$(is "$status|$(calls /graphql)" '1|6')"
github never
plan /graphql 502
echo '{"query":"mutation { addStar(input: {starrableId: \"x\"}) { clientMutationId } }"}' > "$work/query.json"
drive JOB_TIMEOUT_MINUTES=5 -- 'gh_read gh api graphql --input "$PWD/query.json"'
check "and a mutation through --input the write ladder: three" "$(is "$status|$(calls /graphql)" '1|3')"
rm -f "$work/query.json" "$work/patch.json"

echo "case: a GraphQL NOT_FOUND answer makes one request"
github never
echo '{"data":{"repository":null},"errors":[{"type":"NOT_FOUND","path":["repository"],"message":"Could not resolve to a Repository with the name '\''o/missing'\''."}]}' > "$work/state/body"
drive_recording_sleep JOB_TIMEOUT_MINUTES=5 -- \
  'gh_read gh api graphql -f query='\''query { repository(owner: "o", name: "missing") { id } }'\'''
check "HTTP 200 with NOT_FOUND is permanent, without a wait" \
  "$(is "$status|$(calls /graphql)|$(slept)" '1|1|')"

echo "case: GraphQL permission types are permanent but rate and unknown types keep their ladders"
for error_type in FORBIDDEN INSUFFICIENT_SCOPES RATE_LIMITED INTERNAL UNKNOWN; do
  github never
  freeze_clock
  printf '{"data":{"repository":null},"errors":[{"type":"%s","message":"refused"}]}\n' \
    "$error_type" > "$work/state/body"
  case $error_type in
    FORBIDDEN | INSUFFICIENT_SCOPES) want=1 ;;
    RATE_LIMITED) want=3 ;;
    *) want=6 ;;
  esac
  drive_on_clock JOB_TIMEOUT_MINUTES=5 -- \
    'gh_read gh api graphql -f query='\''query { repository(owner: "o", name: "r") { id } }'\'''
  check "$error_type makes $want request(s)" "$(is "$status|$(calls /graphql)" "1|$want")"
done

echo "case: a paginated read inside bash -c and timeout takes the read ladder"
# The helper's gh classes the gh the wrapper runs; the command's own words name no gh.
github never
freeze_clock
plan /repos/o/r/pulls 502
drive_on_clock JOB_TIMEOUT_MINUTES=5 -- 'gh_read bash -c "timeout 30 gh api --paginate repos/o/r/pulls"'
check "fails after six requests" "$(is "$status|$(calls /repos/o/r/pulls)" '1|6')"

echo 'case: a gh run list answered `HTTP 404: …` makes one request'
# gh prints this shape on its stderr for a workflow it does not find, and no answer the helper
# reads: a stand-in gh first on PATH prints the captured words for `gh run list`
# (testdata/gh-read/gh-run-list-404.stderr), and the real gh prints its own against a 404.
rm -rf "$work/runbin"
mkdir -p "$work/runbin"
printf '%s\n' '#!/usr/bin/env bash' \
  "if [ \"\${1:-} \${2:-}\" = 'run list' ]; then echo run >> $(printf %q "$work/runbin/calls"); cat $(printf %q "$script_dir/testdata/gh-read/gh-run-list-404.stderr") >&2; exit 1; fi" \
  "exec $(printf %q "$(command -v gh)") \"\$@\"" > "$work/runbin/gh"
chmod +x "$work/runbin/gh"
github never
drive JOB_TIMEOUT_MINUTES=5 PATH="$work/runbin:$PATH" -- 'gh_read gh run list --repo cybermonklabs/legion --workflow 999999999999999 --limit 1'
check "the captured words: fails after one run of gh run list" "$(is "$status|$(wc -l < "$work/runbin/calls" | tr -d ' ')" '1|1')"
check "whose words reach stderr" "$(contains "$err" '^HTTP 404: workflow 999999999999999 not found on the default branch ')"
rm -rf "$work/runbin"
github never
plan /repos/o/r/actions/workflows/999999999999999 404
drive JOB_TIMEOUT_MINUTES=5 -- 'gh_read gh run list --repo o/r --workflow 999999999999999 --limit 1'
check "the real gh's: the same shape, after one request" \
  "$(is "$status|$(calls /repos/o/r/actions/workflows/999999999999999)|$(contains "$err" '^HTTP 404: workflow 999999999999999 not found')" '1|1|true')"

echo 'case: a gh run list answered `HTTP 502: …` is tried again'
github never
touch "$work/state/workflow"
echo '{"total_count":0,"workflow_runs":[]}' > "$work/state/body"
plan /repos/o/r/actions/workflows/ci.yaml 502 200
drive JOB_TIMEOUT_MINUTES=5 -- 'gh_read gh run list --repo o/r --workflow ci.yaml --limit 1 --json databaseId'
check "exits 0 with the second attempt's list" "$(is "$status|$out|$(calls /repos/o/r/actions/workflows/ci.yaml)" '0|[]|2')"
check "after gh's HTTP 502: line for the first" "$(contains "$err" '^HTTP 502: Bad Gateway ')"

echo "case: a gh run list whose runs route refuses access makes one request"
for code in 401 403 404; do
  github never
  touch "$work/state/workflow"
  plan /repos/o/r/actions/workflows/7/runs "$code"
  drive_recording_sleep JOB_TIMEOUT_MINUTES=5 -- \
    'gh_read gh run list --repo o/r --workflow ci.yaml --event merge_group --limit 100 --json databaseId,headBranch,status,createdAt'
  check "HTTP $code from the runs route is permanent, without a wait" \
    "$(is "$status|$(calls /repos/o/r/actions/workflows/7/runs)|$(slept)" '1|1|')"
done

# The git cases run the real git against the stand-in's smart HTTP: a bare repository of one
# commit at $work/git-root/o/r.git, served at $remote, and a clone of it whose origin is $remote.
remote=http://github.localhost/o/r.git
git_setup() {
  env GIT_CONFIG_NOSYSTEM=1 GIT_CONFIG_GLOBAL=/dev/null GIT_AUTHOR_NAME=gh-read GIT_AUTHOR_EMAIL=gh-read@example.invalid \
    GIT_COMMITTER_NAME=gh-read GIT_COMMITTER_EMAIL=gh-read@example.invalid git "$@"
}
mkdir -p "$work/git-root/o"
git_setup init -q -b main "$work/src"
echo one > "$work/src/file"
git_setup -C "$work/src" add file
git_setup -C "$work/src" commit -q -m one
head_sha=$(git_setup -C "$work/src" rev-parse HEAD)
git_setup clone -q --bare "$work/src" "$work/git-root/o/r.git"
git_setup -C "$work/git-root/o/r.git" config uploadpack.allowFilter true
git_setup clone -q "$work/src" "$work/clone"
git_setup -C "$work/clone" remote set-url origin "$remote"
# git_github: this case's GitHub, serving the repository at $remote.
git_github() {
  github never
  echo "$work/git-root" > "$work/state/git-root"
}
refs=/o/r.git/info/refs

echo "case: git ls-remote answered 404 makes one request"
git_github
plan "$refs" 404
drive_recording_sleep JOB_TIMEOUT_MINUTES=5 -- "gh_read git ls-remote $remote"
check "fails after one request, with no sleep" "$(is "$status|$(calls "$refs")|$(slept)" '1|1|')"
check "git's words reach stderr" "$(contains "$err" "^fatal: repository '$remote/' not found$")"

echo "case: git ls-remote answered 500 is tried again"
git_github
plan "$refs" 500 serve
drive JOB_TIMEOUT_MINUTES=5 -- "gh_read git ls-remote $remote"
check "lists the refs of the second request" "$(is "$status|$(calls "$refs")|$(contains "$out" "^$head_sha	refs/heads/main$")" '0|2|true')"

echo "case: git ls-remote cut by its timeout is tried again"
git_github
plan "$refs" stall serve
drive JOB_TIMEOUT_MINUTES=5 -- "gh_read timeout 3 git ls-remote $remote"
check "lists the refs of the second request" "$(is "$status|$(calls "$refs")|$(contains "$out" "^$head_sha	refs/heads/main$")" '0|2|true')"

echo "case: gh_read_git_answer reads a 404, a 401, a missing ref and a missing branch as permanent, and a 500, a reset and a timeout as network"
# Each stderr is the real git's against the stand-in. A 401 is read in both of git's words: with
# no credential to offer (a job's token in an extraheader, no terminal) and with one refused; a
# missing ref in both: a ref by its name, and a commit by its id; and a branch a clone asks for
# that the remote does not hold (`fatal: Remote branch nowhere not found in upstream origin`).
git_answer() {
  git_github
  [ "$1" = - ] || plan "$refs" "$1"
  shift
  drive -- "$* 2> \"\$PWD/git-error\"; gh_read_git_answer \"\$PWD/git-error\""
  echo "$out"
}
answers=$(
  git_answer 404 git ls-remote "$remote"
  git_answer 401 git ls-remote "$remote"
  git_answer 401 git ls-remote "http://x:y@github.localhost/o/r.git"
  git_answer - git -C "$work/clone" fetch -q origin refs/heads/nowhere
  git_answer - git -C "$work/clone" fetch -q origin 0123456789012345678901234567890123456789
  git_answer - git clone -q --branch nowhere "$remote" "$work/clone-nowhere"
  git_answer 500 git ls-remote "$remote"
  git_answer reset git ls-remote "$remote"
  git_answer stall timeout 2 git ls-remote "$remote"
)
answers=${answers//$'\n'/ }
check "permanent six times, then network three times ($answers)" \
  "$(is "$answers" 'permanent permanent permanent permanent permanent permanent network network network')"
rm -rf "$work/git-error" "$work/clone-nowhere"

echo "case: git fetch answered 404 makes one request"
git_github
plan "$refs" 404
drive_recording_sleep JOB_TIMEOUT_MINUTES=5 -- "gh_read git -C \"$work/clone\" fetch -q origin"
check "fails after one request, with no sleep" "$(is "$status|$(calls "$refs")|$(slept)" '1|1|')"

echo "case: git fetch answered 401 makes one request"
git_github
plan "$refs" 401
drive_recording_sleep JOB_TIMEOUT_MINUTES=5 -- "gh_read git -C \"$work/clone\" fetch -q origin"
check "fails after one request, with no sleep" "$(is "$status|$(calls "$refs")|$(slept)" '1|1|')"

echo "case: git fetch of a missing ref makes one request"
git_github
drive_recording_sleep JOB_TIMEOUT_MINUTES=5 -- "gh_read git -C \"$work/clone\" fetch -q origin refs/heads/nowhere"
check "fails after one request, with no sleep" "$(is "$status|$(calls "$refs")|$(slept)" '1|1|')"
check "git's words reach stderr" "$(contains "$err" "couldn't find remote ref refs/heads/nowhere")"

echo "case: git fetch answered 500 is tried again"
git_github
plan "$refs" 500 serve
drive JOB_TIMEOUT_MINUTES=5 -- "gh_read git -C \"$work/clone\" fetch -q origin main:refs/remotes/origin/fetched && git -C \"$work/clone\" rev-parse refs/remotes/origin/fetched"
check "fetches on the second request" "$(is "$status|$(calls "$refs")|$out" "0|2|$head_sha")"

echo "case: a dropped git connection is tried again"
git_github
plan "$refs" drop serve
drive JOB_TIMEOUT_MINUTES=5 -- "gh_read git -C \"$work/clone\" fetch -q origin"
check "fetches on the second request" "$(is "$status|$(calls "$refs")" '0|2')"
check "after git's words for the dropped one" "$(contains "$err" 'Empty reply from server')"

echo "case: git fetch cut by its timeout is tried again"
git_github
plan "$refs" stall serve
drive JOB_TIMEOUT_MINUTES=5 -- "gh_read timeout 3 git -C \"$work/clone\" fetch -q origin"
check "fetches on the second request" "$(is "$status|$(calls "$refs")" '0|2')"

echo "case: a git fetch answered 500 for 60 stand-in seconds and then served succeeds"
git_github
freeze_clock
echo "60 500" > "$work/state/outage"
drive_on_clock GH_RETRY_SECONDS=10 -- "gh_read git -C \"$work/clone\" fetch -q origin main:refs/remotes/origin/late && git -C \"$work/clone\" rev-parse refs/remotes/origin/late"
check "fetches on the fifth request" "$(is "$status|$(calls "$refs")|$out" "0|5|$head_sha")"
check "which came at 75 s, past the outage's 60 ($(requests_between "$refs" 1 5) s after the first)" \
  "$(is "$(requests_between "$refs" 1 5)" 75)"

echo "case: git clone after a cut attempt starts from an empty target"
# The first clone's pack request stalls and its timeout KILLs it, as a step's limit or a lost
# process does, so git leaves its half-made target; the second attempt empties it first, as
# gh_read's header says a clone must. The same clone that does not empty it fails on what the cut
# attempt left.
git_github
plan /o/r.git/git-upload-pack stall serve
drive JOB_TIMEOUT_MINUTES=5 -- "gh_read bash -c 'rm -rf -- \"\$1\" && timeout -s KILL 3 git clone -q \"\$2\" \"\$1\"' _ \"\$PWD/target\" $remote && git -C target rev-parse HEAD"
check "the second attempt clones the commit" "$(is "$status|$(calls "$refs")|$out" "0|2|$head_sha")"
git_github
plan /o/r.git/git-upload-pack stall serve
drive JOB_TIMEOUT_MINUTES=5 -- "gh_read bash -c 'timeout -s KILL 3 git clone -q \"\$2\" \"\$1\"' _ \"\$PWD/target-kept\" $remote"
check "and a clone that keeps the target fails on it" \
  "$(is "$status|$(contains "$err" "destination path '.*target-kept' already exists and is not an empty directory")" '1|true')"
rm -rf "$work/target" "$work/target-kept"

echo 'case: a remote that does not appear to be a git repository makes one request'
# No server answers a file:// remote; a git first on PATH counts the runs of git.
rm -rf "$work/gitbin"
mkdir -p "$work/gitbin"
printf '%s\n' '#!/usr/bin/env bash' "echo \"\$*\" >> $(printf %q "$work/gitbin/calls")" \
  "exec $(printf %q "$(command -v git)") \"\$@\"" > "$work/gitbin/git"
chmod +x "$work/gitbin/git"
github never
drive_recording_sleep JOB_TIMEOUT_MINUTES=5 PATH="$work/gitbin:$work/sleepbin:$PATH" -- 'gh_read git ls-remote "file://$PWD/nowhere"'
check "fails after one run of git, with no sleep" "$(is "$status|$(wc -l < "$work/gitbin/calls" | tr -d ' ')|$(slept)" '1|1|')"
check "whose words name the remote" "$(contains "$err" "does not appear to be a git repository")"
rm -rf "$work/gitbin"

echo "case: git -C <dir> fetch is a read"
git_github
freeze_clock
plan "$refs" 500
drive_on_clock JOB_TIMEOUT_MINUTES=5 -- "gh_read git -C \"$work/clone\" fetch -q origin; echo \"\$?\"; gh_read_class git -C \"$work/clone\" fetch -q origin"
check "the read ladder: six requests" "$(is "$(calls "$refs")|$out" '6|1
read')"

echo "case: git -c <name>=<value> ls-remote is a read"
git_github
freeze_clock
plan "$refs" 500
drive_on_clock JOB_TIMEOUT_MINUTES=5 -- "gh_read git -c protocol.version=2 ls-remote $remote; echo \"\$?\"; gh_read_class git -c protocol.version=2 ls-remote $remote"
check "the read ladder: six requests" "$(is "$(calls "$refs")|$out" '6|1
read')"

echo "case: git -C <dir> push is a write"
git_github
plan "$refs" 500
drive JOB_TIMEOUT_MINUTES=5 -- "gh_read git -C \"$work/clone\" push -q origin HEAD:refs/heads/pushed; echo \"\$?\"; gh_read_class git -C \"$work/clone\" push -q origin HEAD:refs/heads/pushed"
check "the write ladder: three requests" "$(is "$(calls "$refs")|$out" '3|1
write')"

echo "case: every gh_read caller's command is classed as its file needs"
# Each gh_read call of the scripts beside this file (test files and gh-read.sh aside), its words as
# bash splits them, the variables left as they are written, and each call of a function that hands
# gh_read its own arguments, after the ones it shifts off (cancel-started-act.sh's report_read),
# run through gh_read_class. The writes are the four the header names, by their routes: the
# check-run post of post-check-run.sh, the PATCH of ci-ok-reconcile.sh, and the label post and
# delete of large-pr-lanes.sh. Every other call is a read.
classed=$(python3 - "$script_dir" <<'PY'
import pathlib
import re
import shlex
import subprocess
import sys

scripts = pathlib.Path(sys.argv[1])
WRITES = {
    ("post-check-run.sh", "repos/$GITHUB_REPOSITORY/check-runs"),
    ("ci-ok-reconcile.sh", "repos/$GITHUB_REPOSITORY/check-runs/$id"),
    ("large-pr-lanes.sh", "repos/$GITHUB_REPOSITORY/issues/$number/labels"),
    ("large-pr-lanes.sh", "repos/$GITHUB_REPOSITORY/issues/$number/labels/$LABEL"),
}


def words_at(lines, index, start):
    """The words of the command that starts at lines[index][start:], to its first operator."""
    text = lines[index][start:]
    while True:
        lexer = shlex.shlex(text, posix=True, punctuation_chars=";&|()<>")
        lexer.whitespace_split = True
        lexer.commenters = ""
        try:
            tokens = list(lexer)
        except ValueError:  # a quote the next line closes
            tokens = None
        if tokens is not None and not text.rstrip().endswith("\\"):
            break
        index += 1
        text += "\n" + lines[index]
    words = []
    for token in tokens:
        if token and set(token) <= set(";&|()<>"):
            if words and words[-1].isdigit():
                words.pop()
            break
        words.append(token)
    return [word for word in words if word != "\\\n" and word != "\n"]


calls = []
for path in sorted(scripts.glob("*.sh")):
    if path.name.endswith(".test.sh") or path.name in ("gh-read.sh", "test-lib.sh"):
        continue
    lines = path.read_text().splitlines()
    forwarders = {}
    function, shifted = None, 0
    for number, line in enumerate(lines):
        found = re.match(r"^\s*([A-Za-z_]\w*)\(\)\s*\{", line)
        if found:
            function, shifted = found.group(1), 0
        found = re.match(r"^\s*shift\s+(\d+)", line)
        if found:
            shifted = int(found.group(1))
        if line.lstrip().startswith("#"):
            continue
        for found in re.finditer(r"(?<![\w-])gh_read\s", line):
            words = words_at(lines, number, found.end())
            if words[:1] == ["$@"]:
                forwarders[function] = shifted
            else:
                calls.append((path.name, number + 1, words))
    for name, skip in forwarders.items():
        for number, line in enumerate(lines):
            if line.lstrip().startswith("#") or re.match(rf"^\s*{name}\(\)", line):
                continue
            for found in re.finditer(rf"(?<![\w-]){name}\s", line):
                calls.append((path.name, number + 1, words_at(lines, number, found.end())[skip:]))

wrong = 0
writes = 0
for name, number, words in calls:
    got = subprocess.run(["bash", "-c", 'source "$1"; shift; gh_read_class "$@"', "_", str(scripts / "gh-read.sh"), *words],
                         capture_output=True, text=True).stdout.strip()
    want = "write" if any((name, word) in WRITES for word in words) else "read"
    writes += want == "write"
    if got != want:
        wrong += 1
        print(f"{name}:{number}: {got}, not {want}: {shlex.join(words)}")
print(f"{len(calls)} calls, {writes} writes, {wrong} classed wrong")
PY
)
echo "$classed" | sed 's/^/  /'
check "finds the four writes among the calls, and classes every call as its file needs" \
  "$(contains "$classed" '^[0-9][0-9]* calls, 4 writes, 0 classed wrong$')"

# registry_read and gh_read_registry_answer: stand-in crane and docker that replay the real
# captured stderr fixtures under testdata/setup-fetch/ and log every call against the clock.
reg_fixtures="$script_dir/testdata/setup-fetch"
mkdir -p "$work/regbin" "$work/regstate"
{
  printf '#!/usr/bin/env bash\nset -euo pipefail\nstate=%q\ntool=$(basename "$0")\n' "$work/regstate"
  cat <<'SH'
now=$(date +%s)
printf '%s %s %s\n' "$now" "$tool" "$*" >> "$state/log"
line=$(head -n 1 "$state/plan")
if [ "$(wc -l < "$state/plan")" -gt 1 ]; then
  tail -n +2 "$state/plan" > "$state/plan.next"
  mv "$state/plan.next" "$state/plan"
fi
case $line in
  ok\ *) printf '%s\n' "${line#ok }" ;;
  err\ *) cat "${line#err }" >&2; exit 1 ;;
  outage\ *)
    read -r _ secs fixture rest <<<"$line"
    if [ ! -f "$state/outage-from" ]; then echo "$now" > "$state/outage-from"; fi
    first=$(<"$state/outage-from")
    if [ $((now - first)) -lt "$secs" ]; then
      cat "$fixture" >&2
      exit 1
    fi
    printf '%s\n' "$rest"
    ;;
  *) echo "bad registry plan: $line" >&2; exit 2 ;;
esac
SH
} > "$work/regbin/crane"
cp "$work/regbin/crane" "$work/regbin/docker"
chmod +x "$work/regbin/crane" "$work/regbin/docker"
reg_reset() { rm -f "$work/regstate"/*; : > "$work/regstate/log"; }
reg_calls() { wc -l < "$work/regstate/log" | tr -d ' '; }
reg_span() { awk 'NR == 1 { a = $1 } { b = $1 } END { print b - a }' "$work/regstate/log"; }

echo "case: a registry read answered manifest unknown makes one request"
reg_reset
printf 'err %s\n' "$reg_fixtures/crane-manifest-unknown.stderr" > "$work/regstate/plan"
drive_recording_sleep PATH="$work/regbin:$work/sleepbin:$PATH" JOB_TIMEOUT_MINUTES=5 -- \
  'registry_read crane manifest ghcr.io/cybermonklabs/legion/ci@sha256:0000'
check "crane manifest unknown fails after one request with no sleep" \
  "$(is "$status|$(reg_calls)|$(slept)" '1|1|')"
reg_reset
printf 'err %s\n' "$reg_fixtures/buildx-manifest-unknown.stderr" > "$work/regstate/plan"
drive_recording_sleep PATH="$work/regbin:$work/sleepbin:$PATH" JOB_TIMEOUT_MINUTES=5 -- \
  'registry_read docker buildx imagetools inspect --raw ghcr.io/cybermonklabs/legion/ci@sha256:0000'
check "buildx manifest unknown fails after one request with no sleep" \
  "$(is "$status|$(reg_calls)|$(slept)" '1|1|')"

echo "case: a registry read answered denied makes one request"
reg_reset
printf 'err %s\n' "$reg_fixtures/crane-manifest-no-package.stderr" > "$work/regstate/plan"
drive_recording_sleep PATH="$work/regbin:$work/sleepbin:$PATH" JOB_TIMEOUT_MINUTES=5 -- \
  'registry_read crane manifest ghcr.io/cybermonklabs/no-such-package@sha256:0000'
check "crane denied fails after one request with no sleep" \
  "$(is "$status|$(reg_calls)|$(slept)" '1|1|')"
reg_reset
printf 'err %s\n' "$reg_fixtures/buildx-no-package.stderr" > "$work/regstate/plan"
drive_recording_sleep PATH="$work/regbin:$work/sleepbin:$PATH" JOB_TIMEOUT_MINUTES=5 -- \
  'registry_read docker buildx imagetools inspect --raw ghcr.io/cybermonklabs/no-such-package@sha256:0000'
check "buildx denied fails after one request with no sleep" \
  "$(is "$status|$(reg_calls)|$(slept)" '1|1|')"

# A read that follows this run's own write of the same image: registry_read --after-write.
echo "case: a registry read after a write answered manifest unknown once reads again, and gets the manifest"
reg_reset
printf 'err %s\nok {"mediaType":"application/vnd.oci.image.manifest.v1+json"}\n' \
  "$reg_fixtures/crane-manifest-unknown.stderr" > "$work/regstate/plan"
drive_recording_sleep PATH="$work/regbin:$work/sleepbin:$PATH" JOB_TIMEOUT_MINUTES=5 -- \
  'registry_read --after-write crane manifest ghcr.io/cybermonklabs/legion/ci@sha256:1111'
check "crane: passes with 2 reads, 5 s apart" \
  "$(is "$status|$(reg_calls)|$(slept)|$out" '0|2|5|{"mediaType":"application/vnd.oci.image.manifest.v1+json"}')"
reg_reset
printf 'err %s\nok sha256:aaaa\n' "$reg_fixtures/buildx-manifest-unknown.stderr" > "$work/regstate/plan"
drive_recording_sleep PATH="$work/regbin:$work/sleepbin:$PATH" JOB_TIMEOUT_MINUTES=5 -- \
  'registry_read --after-write docker buildx imagetools inspect --format {{.Manifest.Digest}} ghcr.io/cybermonklabs/legion/ci:tag'
check "buildx's not found: passes with 2 reads, 5 s apart" "$(is "$status|$(reg_calls)|$(slept)|$out" '0|2|5|sha256:aaaa')"

echo "case: a registry read after a write answered manifest unknown to the end stops when its window is spent"
github never
freeze_clock
reg_reset
printf 'err %s\n' "$reg_fixtures/crane-digest-unknown.stderr" > "$work/regstate/plan"
drive_on_clock PATH="$work/regbin:$work/clockbin:$PATH" GH_RETRY_SECONDS=10 -- \
  'registry_read --after-write crane digest ghcr.io/cybermonklabs/legion/ci:tag'
check "fails after its sixth read, 115 stand-in seconds after its first" \
  "$(is "$status|$(reg_calls)|$(reg_span)" '1|6|115')"

echo "case: a registry read after a write answered a denial makes one request"
for f in crane-manifest-no-package.stderr crane-manifest-badlogin.stderr buildx-no-package.stderr; do
  reg_reset
  printf 'err %s\n' "$reg_fixtures/$f" > "$work/regstate/plan"
  read_command='crane manifest ghcr.io/cybermonklabs/legion/ci@sha256:0000'
  [[ $f != buildx-* ]] || read_command='docker buildx imagetools inspect --raw ghcr.io/cybermonklabs/legion/ci@sha256:0000'
  drive_recording_sleep PATH="$work/regbin:$work/sleepbin:$PATH" JOB_TIMEOUT_MINUTES=5 -- \
    "registry_read --after-write $read_command"
  check "$f: fails after one request with no sleep" "$(is "$status|$(reg_calls)|$(slept)" '1|1|')"
done

echo "case: a registry read that fails with a 502 reads again"
reg_reset
printf 'err %s\nok {"mediaType":"application/vnd.oci.image.manifest.v1+json"}\n' \
  "$reg_fixtures/crane-manifest-502.stderr" > "$work/regstate/plan"
drive PATH="$work/regbin:$PATH" JOB_TIMEOUT_MINUTES=5 -- \
  'registry_read crane manifest ghcr.io/cybermonklabs/legion/ci@sha256:1111'
check "crane succeeds on its second request after a 502" \
  "$(is "$status|$(reg_calls)|$out" '0|2|{"mediaType":"application/vnd.oci.image.manifest.v1+json"}')"
reg_reset
printf 'err %s\nok sha256:aaaa\n' "$reg_fixtures/buildx-502-default.stderr" > "$work/regstate/plan"
drive PATH="$work/regbin:$PATH" JOB_TIMEOUT_MINUTES=5 -- \
  'registry_read docker buildx imagetools inspect --format {{.Manifest.Digest}} ghcr.io/cybermonklabs/legion/ci:latest'
check "buildx succeeds on its second request after a 502" \
  "$(is "$status|$(reg_calls)|$out" '0|2|sha256:aaaa')"

echo "case: a registry read outlasts a 60-s outage"
github never
freeze_clock
reg_reset
printf 'outage 60 %s sha256:bbbb\n' "$reg_fixtures/crane-digest-502.stderr" > "$work/regstate/plan"
drive_on_clock PATH="$work/regbin:$work/clockbin:$PATH" GH_RETRY_SECONDS=10 -- \
  'registry_read crane digest ghcr.io/cybermonklabs/legion/ci:tag'
check "succeeds on its fifth attempt at 75 stand-in seconds" \
  "$(is "$status|$(reg_calls)|$(reg_span)|$out" '0|5|75|sha256:bbbb')"

echo "case: gh_read_registry_answer reads each captured permanent answer as permanent, manifest unknown and not found after a write as network, and a 502, a reset and a timeout as network"
reg_answers=$(
  for f in \
    crane-manifest-unknown.stderr crane-config-unknown.stderr crane-digest-unknown.stderr \
    crane-manifest-no-package.stderr crane-config-no-package.stderr crane-manifest-badlogin.stderr \
    crane-manifest-mismatch.stderr buildx-manifest-unknown.stderr buildx-format-unknown.stderr \
    buildx-no-package.stderr buildx-badlogin.stderr \
    skopeo-manifest-unknown.stderr skopeo-no-package.stderr skopeo-denied-creds.stderr; do
    drive -- "gh_read_registry_answer $(printf '%q' "$reg_fixtures/$f")"
    printf '%s=%s ' "$f" "$out"
  done
)
perm_wrong=$(tr ' ' '\n' <<<"$reg_answers" | grep -v '^$' | grep -v '=permanent$' || true)
check "every captured permanent answer reads permanent" "$(is "$perm_wrong" '')"
written_answers=$(
  for f in \
    crane-manifest-unknown.stderr crane-config-unknown.stderr crane-digest-unknown.stderr \
    buildx-manifest-unknown.stderr buildx-format-unknown.stderr skopeo-manifest-unknown.stderr \
    crane-manifest-no-package.stderr crane-config-no-package.stderr crane-manifest-badlogin.stderr \
    crane-manifest-mismatch.stderr buildx-no-package.stderr skopeo-no-package.stderr \
    skopeo-denied-creds.stderr; do
    drive -- "gh_read_registry_answer $(printf '%q' "$reg_fixtures/$f") written"
    printf '%s ' "$out"
  done
)
check "after a write, the six manifest unknown and not found answers read network and the seven others permanent" \
  "$(is "$written_answers" "$(printf 'network %.0s' 1 2 3 4 5 6)$(printf 'permanent %.0s' 1 2 3 4 5 6 7)")"
printf 'Error: Get "https://ghcr.io/v2/": read tcp 127.0.0.1:43210->140.82.112.34:443: read: connection reset by peer\n' > "$work/reg-reset.stderr"
printf 'Error: Get "https://ghcr.io/v2/": context deadline exceeded (Client.Timeout exceeded while awaiting headers)\n' > "$work/reg-timeout.stderr"
net_answers=$(
  for f in \
    "$reg_fixtures/crane-manifest-502.stderr" "$reg_fixtures/crane-config-502.stderr" \
    "$reg_fixtures/crane-digest-502.stderr" "$reg_fixtures/buildx-502-default.stderr" \
    "$reg_fixtures/buildx-502-insecure.stderr" "$reg_fixtures/skopeo-502.stderr" \
    "$work/reg-reset.stderr" "$work/reg-timeout.stderr"; do
    drive -- "gh_read_registry_answer $(printf '%q' "$f")"
    printf '%s=%s ' "$(basename "$f")" "$out"
  done
)
net_wrong=$(tr ' ' '\n' <<<"$net_answers" | grep -v '^$' | grep -v '=network$' || true)
check "every captured 502, reset and timeout reads network" "$(is "$net_wrong" '')"
rm -f "$work/reg-reset.stderr" "$work/reg-timeout.stderr"

# skopeo 1.13.3 prints NAME_UNKNOWN, UNAUTHORIZED and DENIED whose message is the code's default as
# that message alone, with no code (containers/image v5.26.2's registryHTTPResponseToError). Each
# written-skopeo-* fixture is its line for one of them, an answer a retry cannot change, after a
# write too.
echo "case: gh_read_registry_answer reads skopeo's line for NAME_UNKNOWN, UNAUTHORIZED and DENIED as their default messages alone as permanent, after a write too"
default_answers=$(
  for f in written-skopeo-name-unknown.stderr written-skopeo-unauthorized.stderr written-skopeo-denied.stderr; do
    drive -- "gh_read_registry_answer $(printf '%q' "$reg_fixtures/$f")"
    printf '%s=%s ' "$f" "$out"
    drive -- "gh_read_registry_answer $(printf '%q' "$reg_fixtures/$f") written"
    printf '%s,written=%s ' "$f" "$out"
  done
)
default_wrong=$(tr ' ' '\n' <<<"$default_answers" | grep -v '^$' | grep -v '=permanent$' || true)
check "each of the three reads permanent, plain and with written: six in all" \
  "$(is "$(tr ' ' '\n' <<<"$default_answers" | grep -c '=permanent$' || true)|$default_wrong" '6|')"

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
