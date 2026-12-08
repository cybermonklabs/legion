#!/usr/bin/env bash
# The harness every driver of the pull request #7766 proof sources. The proof is ephemeral: its
# commit adds .github/workflows/zz-prove-pr7766.yaml and this directory to a draft pull request,
# never to the delivery's branch, and every job of it tests the delivery's head H, never this
# commit. The workflow checks out this directory and H separately.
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

