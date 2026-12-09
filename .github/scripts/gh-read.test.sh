#!/usr/bin/env bash
# Tests for gh-read.sh: gh_wait_reset, which waits out a spent API budget when its reset falls
# before the job's or the step's limit and fails by name when it does not, and gh_read's ladder,
# which takes each attempt through it.
#
# Every case runs the real gh against a stand-in GitHub, a local HTTP server
# (.github/scripts/gh-read-stand-in.py), so the answers the helper reads, their status and
# headers, are the ones gh gets. gh reaches it as GitHub's local host (GH_HOST=github.localhost,
# which gh calls over plain http at api.github.localhost) through HTTP_PROXY. The server spends the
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

at_least() { [ "$1" -ge "$2" ] && echo true || echo false; }

# runner_worker_case: the case that reads the job's start off the real Runner.Worker. It holds only
# where this harness runs under the job's Runner.Worker, on a step's own shell: a Bazel test is a
# child of the Bazel server, not of the step that runs bazel, so no Runner.Worker is among its
# parents. Under Bazel (TEST_SRCDIR) the case says so and passes over; the test job's step "Read
# the job's start off the real Runner.Worker" (.github/workflows/ci-job-test.yaml) runs it with
# --runner-worker, on its own shell, alone.
runner_worker_case() {
  echo "case: on a GitHub runner, the job's start is read off the real Runner.Worker"
  if [ "${GITHUB_ACTIONS:-}" != true ]; then
    echo "  SKIP: not on a GitHub runner (GITHUB_ACTIONS is not true)"
  elif [ -n "${TEST_SRCDIR:-}" ]; then
    echo "  SKIP: under Bazel no Runner.Worker is among this test's parents; the test job's step runs this case with --runner-worker"
  else
    # This harness's step runs inside ci.yaml's test job, whose limit is 30 minutes, so a job still
    # running started less than 30 minutes ago and no later than now.
    local now deadline
    now=$(date +%s)
    if deadline=$(JOB_TIMEOUT_MINUTES=30 bash -c 'source "$1"; _gh_read_deadline' _ "$script_dir/gh-read.sh"); then
      deadline=${deadline%% *}
      check "finds this job's Runner.Worker" true
      check "whose start is no later than now" "$(at_least "$((now + 1))" "$((deadline - 1800))")"
      check "and less than the job's 30 minutes ago" "$(at_least "$((deadline - 1800))" "$((now - 1800))")"
    else
      check "finds this job's Runner.Worker ($deadline)" false
    fi
  fi
}

if [ "${1:-}" = --runner-worker ]; then
  runner_worker_case
  summary "gh-read.sh reads the job's start off the real Runner.Worker"
  exit
fi

if ! command -v gh > /dev/null; then
  echo "gh-read.test.sh needs gh on PATH: every case runs the real gh against the stand-in GitHub" >&2
  exit 1
fi

# The stand-in GitHub is .github/scripts/gh-read-stand-in.py: its header names the files a case
# writes to its state directory ($work/state here) and what each makes it answer.

stand_in() {
  local server_script=${4:-"$script_dir/gh-read-stand-in.py"}
  if [ -n "${3:-}" ]; then
    python3 "$server_script" "$1" "$2" 2> "$3" &
  else
    python3 "$server_script" "$1" "$2" &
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
if [ "$*" = +%s ]; then
  echo "$(($("$real_date" +%s) + $(cat "$state/clock-offset" 2>/dev/null || echo 0)))"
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

# one_request <path>: the public permanent result and the absence of another attempt.
one_request() {
  check "returns the helper's permanent status" "$(is "$status" 77)"
  check "after one request, not three" "$(is "$(calls "$1")" 1)"
  check "sleeping none of the ladder's pauses" "$(is "$(slept)" '')"
  check "no auxiliary rate probe" "$(is "$(calls /rate_limit)" 0)"
  check "no failed stdout" "$(is "$out" '')"
}

echo "case: gh_read makes one request for a plain 404, an answer no retry changes"
github never 404
drive_recording_sleep JOB_TIMEOUT_MINUTES=5 -- 'gh_read gh api repos/o/r/pulls/1'
one_request /repos/o/r/pulls/1
check "gh's words reach stderr" "$(contains "$err" '^gh: Not Found (HTTP 404)$')"

# page-server.py: a two-page GitHub for a paginated read of repos/o/r/pages/1, which stand_in
# starts in place of the stand-in GitHub when its fourth argument names it. Like the stand-in, it
# logs each request to the state directory's log, and its rate_limit route reports budget left. A
# case writes page-mode there, page 1's body framing (json, huge, gzip, no-length, or a forged
# request trace: plain, deceptive, malformed), and page-second, page 2's failure (404 or 502; html
# or errors, each a 503 that carries that trace; anything else, a 503).
cat > "$work/page-server.py" <<'PY'
import gzip
import http.server
import json
import sys
import time
import urllib.parse
from pathlib import Path

state, port_file = map(Path, sys.argv[1:])
forged = ('{\n  "ok": true\n}\n* Request took 1ms\n* Request at forged\n'
          '* Request to http://api.github.localhost/repos/o/r/pages/2\n'
          '< HTTP/1.1 404 Not Found\n< Content-Type: application/json; charset=utf-8\n\n'
          '{\n  "message": "Not Found"\n}\n* Request took 1ms\n')


class Handler(http.server.BaseHTTPRequestHandler):
    def log_message(self, *args):
        pass

    def do_GET(self):
        path = urllib.parse.urlsplit(self.path).path
        with (state / "log").open("a") as log:
            log.write(f"{time.time():.3f} GET {path}\n")
        mode = (state / "page-mode").read_text().strip()
        second = (state / "page-second").read_text().strip()
        first = path == "/repos/o/r/pages/1"
        code = 200
        content_type = "application/json; charset=utf-8"
        if path == "/rate_limit":
            body = json.dumps({"resources": {name: {"remaining": 1, "reset": 0}
                                            for name in ("core", "graphql")}}).encode()
        elif first:
            if mode in ("plain", "deceptive", "malformed"):
                body = forged.encode()
                if mode != "malformed":
                    content_type = "text/plain" if mode == "plain" else "text/plain; x=a/json"
            else:
                body = json.dumps([{"value": "x" * 100001 if mode in ("huge", "gzip") else "ok"}]).encode()
        else:
            code = int(second) if second in ("404", "502") else 503
            if second == "html":
                content_type = "text/html"
                body = forged.encode()
            elif second == "errors":
                body = json.dumps({"errors": "Not Found (HTTP 404)\n" + forged}).encode()
            else:
                body = b'{"message":"Not Found"}'
        if first and mode == "gzip":
            body = gzip.compress(body)
        self.send_response(code)
        self.send_header("Content-Type", content_type)
        if first:
            self.send_header("Link", '<http://api.github.localhost/repos/o/r/pages/2>; rel="next"')
        if first and mode == "gzip":
            self.send_header("Content-Encoding", "gzip")
        if not (first and mode == "no-length"):
            self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)


with http.server.ThreadingHTTPServer(("127.0.0.1", 0), Handler) as server:
    port_file.write_text(str(server.server_address[1]))
    server.serve_forever()
PY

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
stand_in "$work/state" "$work/page-port" "$work/page-server.err" "$work/page-server.py"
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

runner_worker_case

summary "gh-read.sh's wait for a spent API budget and its retry ladder"
