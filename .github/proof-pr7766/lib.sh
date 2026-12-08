#!/usr/bin/env bash
# The harness every driver of the pull request #7766 proof sources. The proof is ephemeral: its
# commit adds .github/workflows/zz-prove-pr7766.yaml and this directory to a draft pull request,
# never to the delivery's branch, and every job of it tests the delivery's head H, never this
# commit. Linux jobs copy the drivers out before checking out H; the image job keeps separate
# proof-driver and delivery checkouts.
#
# Each case keeps its raw output under $PROOF_OUT/cases/<case>/ (command.txt, output.raw.log,
# output.log with terminal escapes stripped, exit, assertions.jsonl) and adds one line to
# $PROOF_OUT/results.jsonl: the command, the exit it observed, the exit and diagnostics it
# expected, and each assertion with its verdict.
# A failing assertion fails the job at its end, after every case ran.
#
# A preparation is any command outside `observe`: the driver runs under `set -eEuo pipefail`
# with an ERR trap, so a preparation that fails records a `preparation-failed` result and ends
# the job there. A broken preparation is never read as a passing negative control.
#
# Bash 3.2 (macOS's /bin/bash) runs this file too: no associative array, no mapfile, no ${x,,}.

set -eEuo pipefail

# strip_ansi: one text view for assertions; the caller keeps the unmodified bytes separately.
strip_ansi() {
  python3 "$(dirname "${BASH_SOURCE[0]}")/ansi.py"
}

# print_file <file>: the file on this job's standard output. A child that shares that pipe can
# leave it non-blocking, and cat's write to a full pipe then fails with EAGAIN (`Resource
# temporarily unavailable`); blocking mode is put back on the descriptor first, and cat's own
# failure stays a failure.
print_file() {
  python3 -c 'import os, sys; os.set_blocking(1, True); os.execvp("cat", ["cat", "--", sys.argv[1]])' "$1"
}

proof_init() { # proof_init <job name>
  PROOF_JOB=$1
  PROOF_OUT=${PROOF_OUT_ROOT:?PROOF_OUT_ROOT names where the raw output goes}/$PROOF_JOB
  mkdir -p "$PROOF_OUT/cases"
  : >"$PROOF_OUT/results.jsonl"
  PROOF_FAILED=0
  PROOF_CASES=0
  CASE_ID=""
  trap 'proof_prep_failed "$LINENO" "$BASH_COMMAND"' ERR
  echo "pr7766 proof: job $PROOF_JOB, raw output in $PROOF_OUT"
}

# The ERR trap: a preparation failed, so the job ends here as a failure. In a subshell (a command
# substitution) it only ends that subshell, and the shell that started it decides: a failed
# substitution in a preparation command fails that command, and so reaches this trap there.
proof_prep_failed() {
  local line=$1 command=$2
  [ "${BASH_SUBSHELL:-0}" -eq 0 ] || exit 1
  trap - ERR
  jq -cn --arg job "$PROOF_JOB" --arg case "${CASE_ID:-}" --arg line "$line" --arg command "$command" \
    '{job: $job, case: ("preparation" + (if $case == "" then "" else " of " + $case end)), verdict: "preparation-failed", line: ($line | tonumber), command: $command}' \
    >>"$PROOF_OUT/results.jsonl" || true
  echo "::error::pr7766 proof: preparation failed at line $line: $command${CASE_ID:+ (case $CASE_ID)}; no case after it ran"
  exit 1
}

# case_begin <id> <verification check> <what the case shows>
case_begin() {
  [ -z "$CASE_ID" ] || { echo "::error::case $CASE_ID was not ended before $1 began"; exit 1; }
  CASE_ID=$1
  CASE_CHECK=$2
  CASE_WHAT=$3
  CASE_DIR=$PROOF_OUT/cases/$CASE_ID
  [ ! -e "$CASE_DIR" ] || { echo "::error::case id $CASE_ID is used twice"; exit 1; }
  mkdir -p "$CASE_DIR"
  : >"$CASE_DIR/assertions.jsonl"
  CASE_LOG=$CASE_DIR/output.log
  CASE_COMMAND=""
  OBSERVED_EXIT=""
  EXPECTED_EXIT=""
  PROOF_CASES=$((PROOF_CASES + 1))
  echo "::group::case $CASE_ID ($CASE_CHECK): $CASE_WHAT"
}

# observe [--cwd <dir>] [--log <name>] -- <command...>: keeps the command's standard output and
# error unchanged in <name>.raw.log and writes the text without terminal escapes to <name>.log,
# CASE_LOG, which every assertion reads. OBSERVED_EXIT is the command's own status; its failure
# is an observation, not a preparation failure.
observe() {
  local cwd=. name=output
  while [ "$1" != -- ]; do
    case $1 in
      --cwd) cwd=$2; shift 2 ;;
      --log) name=$2; shift 2 ;;
      *) echo "::error::observe: unknown option $1"; exit 1 ;;
    esac
  done
  shift
  CASE_LOG=$CASE_DIR/$name.log
  CASE_COMMAND=$(printf '%q ' "$@")
  printf 'cwd: %s\ncommand: %s\n' "$cwd" "$CASE_COMMAND" >>"$CASE_DIR/command.txt"
  trap - ERR
  set +e
  (cd "$cwd" && "$@") >"$CASE_DIR/$name.raw.log" 2>&1 </dev/null
  OBSERVED_EXIT=$?
  set -e
  trap 'proof_prep_failed "$LINENO" "$BASH_COMMAND"' ERR
  strip_ansi <"$CASE_DIR/$name.raw.log" >"$CASE_LOG"
  printf '%s\n' "$OBSERVED_EXIT" >"$CASE_DIR/$name.exit"
  echo "--- $name.log (exit $OBSERVED_EXIT) of: $CASE_COMMAND"
  print_file "$CASE_LOG"
  echo "--- end of $name.log"
}

# assertion <ok:true|false> <what was asserted>
assertion() {
  jq -cn --argjson ok "$1" --arg what "$2" '{ok: $ok, assertion: $what}' >>"$CASE_DIR/assertions.jsonl"
  if [ "$1" = true ]; then echo "  PASS: $2"; else echo "  FAIL: $2"; fi
}

expect_exit() { # expect_exit <status>
  EXPECTED_EXIT=$1
  if [ "$OBSERVED_EXIT" = "$1" ]; then assertion true "exit $1"; else assertion false "exit $1 (observed $OBSERVED_EXIT)"; fi
}

expect_line() { # expect_line <fixed text>: a line of the log holds it
  if grep -F -q -- "$1" "$CASE_LOG"; then assertion true "a line holds: $1"; else assertion false "a line holds: $1"; fi
}

expect_regex() { # expect_regex <ERE>: a line of the log matches it
  if grep -E -q -- "$1" "$CASE_LOG"; then assertion true "a line matches /$1/"; else assertion false "a line matches /$1/"; fi
}

expect_absent() { # expect_absent <ERE>: no line of the log matches it
  if grep -E -q -- "$1" "$CASE_LOG"; then
    assertion false "no line matches /$1/ (found: $(grep -E -m 1 -- "$1" "$CASE_LOG"))"
  else
    assertion true "no line matches /$1/"
  fi
}

expect_line_all() { # expect_line_all <text...>: one line holds every text
  local line found=false text all
  while IFS= read -r line; do
    all=true
    for text in "$@"; do
      case $line in *"$text"*) ;; *) all=false; break ;; esac
    done
    if [ "$all" = true ]; then found=true; break; fi
  done <"$CASE_LOG"
  assertion "$found" "one line holds each of: $*"
}

expect_true() { # expect_true <what> <command...>: a check of state, which must exit 0
  local what=$1
  shift
  trap - ERR
  if "$@" >>"$CASE_DIR/checks.log" 2>&1; then assertion true "$what"; else assertion false "$what"; fi
  trap 'proof_prep_failed "$LINENO" "$BASH_COMMAND"' ERR
}

expect_task_ran() { # expect_task_ran <task>: mise printed the task's own command line
  expect_line "[$1] \$ "
}

# expect_failed_tests <names file>: conftest's fully qualified data.main.test_* names in CASE_LOG
# become bare test_* names, exactly the file's names, each failing once. The difference
# is kept in failed-tests.diff.
expect_failed_tests() {
  local want=$1 got=$CASE_DIR/failed-tests.txt n
  n=$(grep -c . "$want")
  sed -n -E 's/^FAIL - .* - data\.main\.(test_[A-Za-z0-9_]+)$/\1/p' "$CASE_LOG" | LC_ALL=C sort >"$got"
  if LC_ALL=C sort "$want" | diff - "$got" >"$CASE_DIR/failed-tests.diff"; then
    assertion true "the failed tests are exactly the $n of $(basename "$want")"
  else
    assertion false "the failed tests are exactly the $n of $(basename "$want") (see failed-tests.diff)"
  fi
}

# expect_report <report file> <task> <status> [<exit code>]: the task's entry of a mise
# --report-file document.
expect_report() {
  local file=$1 task=$2 status=$3 code=${4:-} got
  got=$(jq -r --arg t "$task" '[.tasks[] | select(.name == $t)] | if length == 1 then "\(.[0].status) \(.[0].exit_code)" else "entries=\(length)" end' "$file" 2>&1) || got="unreadable: $got"
  if [ -n "$code" ]; then
    if [ "$got" = "$status $code" ]; then assertion true "$task is $status with exit $code in $(basename "$file")"; else assertion false "$task is $status with exit $code in $(basename "$file") (observed $got)"; fi
  else
    case $got in
      "$status "*) assertion true "$task is $status in $(basename "$file")" ;;
      *) assertion false "$task is $status in $(basename "$file") (observed $got)" ;;
    esac
  fi
}

expect_report_absent() { # expect_report_absent <report file> <task>
  if [ "$(jq --arg t "$2" '[.tasks[] | select(.name == $t)] | length' "$1")" = 0 ]; then
    assertion true "$2 did not run, by $(basename "$1")"
  else
    assertion false "$2 did not run, by $(basename "$1")"
  fi
}

case_end() {
  local verdict=pass
  if jq -e -s 'any(.[]; .ok == false) or length == 0' "$CASE_DIR/assertions.jsonl" >/dev/null; then
    verdict=fail
    PROOF_FAILED=$((PROOF_FAILED + 1))
  fi
  jq -cn --arg job "$PROOF_JOB" --arg case "$CASE_ID" --arg check "$CASE_CHECK" --arg what "$CASE_WHAT" \
    --arg command "$CASE_COMMAND" --arg expected "$EXPECTED_EXIT" --arg observed "$OBSERVED_EXIT" \
    --arg verdict "$verdict" --slurpfile assertions "$CASE_DIR/assertions.jsonl" \
    '{job: $job, case: $case, check: $check, what: $what, command: $command, expected_exit: $expected,
      observed_exit: $observed, verdict: $verdict, assertions: $assertions}' >>"$PROOF_OUT/results.jsonl"
  echo "case $CASE_ID: $verdict"
  echo "::endgroup::"
  [ "$verdict" = pass ] || echo "::error::pr7766 proof: case $CASE_ID ($CASE_CHECK) failed; its raw output is $CASE_DIR"
  CASE_ID=""
}

# record <key> <value>: a reading kept beside the cases (versions, hosts, times), not a verdict.
record() {
  jq -cn --arg job "$PROOF_JOB" --arg key "$1" --arg value "$2" '{job: $job, record: $key, value: $value}' \
    >>"$PROOF_OUT/records.jsonl"
  printf 'record %s: %s\n' "$1" "$2"
}

proof_finish() {
  trap - ERR
  echo "pr7766 proof: job $PROOF_JOB ran $PROOF_CASES case(s), $PROOF_FAILED failed"
  jq -r '"\(.verdict)\t\(.case)\t\(.check // "")\t\(.what // .command)"' "$PROOF_OUT/results.jsonl" | tee "$PROOF_OUT/summary.tsv"
  [ "$PROOF_FAILED" -eq 0 ]
}

# The scratch commits' author: a neutral fixture identity, and no hook runs.
gcommit() {
  git -c user.name='pr7766 proof' -c user.email=proof@example.invalid -c commit.gpgsign=false commit -q --no-verify "$@"
}

# with_pr_merge <tip> <command...>: runs the command with HEAD at the merge commit GitHub makes for
# a pull request whose head is <tip>, as the lint job's steps run on it: <tip>'s tree, M as its
# first parent and <tip> as its second, so .github/scripts/dispatch-modules-mode.sh reads the
# change from M, the whole pull request, and not <tip>'s last commit alone. GitHub serves that
# commit from origin; here a local bare repository holds it and stands in for origin's URL
# (url.<bare>.insteadOf, for the command alone). A blob:none fetch from this checkout fills the
# bare, so none of M's blobs, which this partial clone lacks, is read or fetched lazily; the
# command's own fetch from origin takes the checkout's blob:none filter, as on GitHub. HEAD is
# <tip> again before this returns, at the same tree, whatever the command's status, which is
# this function's. A step of its own that fails returns 1 before the command runs.
with_pr_merge() {
  local tip merge bare origin_url status=0
  tip=$(git rev-parse --verify "$1^{commit}")
  shift
  merge=$(GIT_AUTHOR_NAME='pr7766 proof' GIT_AUTHOR_EMAIL=proof@example.invalid \
    GIT_COMMITTER_NAME='pr7766 proof' GIT_COMMITTER_EMAIL=proof@example.invalid \
    git commit-tree -p "${PROOF_M:?}" -p "$tip" -m "pr7766 proof: GitHub's merge commit of $tip into $PROOF_M" "$tip^{tree}") || return 1
  bare=${RUNNER_TEMP:?}/pr7766-merge-origin.git
  rm -rf "$bare"
  git init -q --bare "$bare" || return 1
  git -C "$bare" config uploadpack.allowFilter true || return 1
  git -C "$bare" fetch -q --no-tags --depth=2 --filter=blob:none \
    --upload-pack='git -c uploadpack.allowFilter=true -c uploadpack.allowAnySHA1InWant=true upload-pack' \
    "file://$PWD" "$merge:refs/heads/merge" || return 1
  origin_url=$(git config --get remote.origin.url) || return 1
  git checkout -q --detach "$merge" || return 1
  (
    export GIT_CONFIG_COUNT=1 GIT_CONFIG_KEY_0="url.file://$bare.insteadOf" GIT_CONFIG_VALUE_0="$origin_url" \
      GITHUB_EVENT_NAME=pull_request
    "$@"
  ) || status=$?
  git checkout -q --detach "$tip" || return 1
  return "$status"
}

# ci_group_for_task <task>: the lint job's group that owns this check.
ci_group_for_task() {
  case $1 in
    check:golangci-boundaries) printf '%s\n' ci:lint-go ;;
    *) printf '%s\n' ci:lint ;;
  esac
}

# tasks_for_group <group>: the exact graph to expect in task listings and reports.
tasks_for_group() {
  case $1 in
    check:fast) printf '%s\n' "$CHECK_TASKS" ;;
    ci:lint) printf '%s\n' "$CI_LINT_TASKS" ;;
    ci:lint-go) printf '%s\n' check:golangci-boundaries ;;
    *) echo "unknown check group: $1" >&2; return 1 ;;
  esac
}

# take_task_from_ci_group <task>: removes the task from its own group's depends in the work
# tree's mise.toml (no commit, so no ShellCheck sweep trigger), and checks what mise reads.
take_task_from_ci_group() {
  local task=$1 ci_group removed remaining
  ci_group=$(ci_group_for_task "$task")
  remaining=$(tasks_for_group "$ci_group" | wc -w | tr -d ' ')
  remaining=$((remaining - 1))
  python3 - "$ci_group" "$task" <<'PY'
import re, sys, tomllib
group, task = sys.argv[1:]
path = "mise.toml"
text = open(path).read()
assert tomllib.loads(text)["tasks"][group]["depends"].count(task) == 1
section = re.search(r'(?ms)^\[tasks\."' + re.escape(group) + r'"\]\n.*?(?=^\[|\Z)', text)
assert section is not None, group
body, count = re.subn(r'"' + re.escape(task) + r'"\s*,?', "", section[0])
assert count == 1, (group, task, count)
open(path, "w").write(text[:section.start()] + body + text[section.end():])
PY
  removed=$(mise tasks info "$ci_group" --json)
  record "$ci_group depends without $task" "$(jq -c '.depends' <<<"$removed")"
  jq -e --arg t "$task" --argjson n "$remaining" \
    '(.depends | index($t)) == null and (.depends | length) == $n' <<<"$removed" >/dev/null
}

# The eight check tasks, in mise.toml's order, for the drivers that source this file.
# shellcheck disable=SC2034 # read by the drivers that source this file
CHECK_TASKS="check:census check:tool-pins check:shellcheck check:biome check:gofmt check:golangci-boundaries check:actionlint check:guide-line-breaks"
# shellcheck disable=SC2034 # read by the drivers that source this file
CI_LINT_TASKS="check:census check:tool-pins check:shellcheck check:biome check:gofmt check:actionlint check:guide-line-breaks"
