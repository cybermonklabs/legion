#!/usr/bin/env bash
set -euo pipefail

script_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
BEP_DIR=${BEP_DIR:-${RUNNER_TEMP:?}/bazel-bep}
state=$RUNNER_TEMP/ci-build-and-test

ci_bazel_prepare() {
  local deadline_seconds=$1
  ci_bazel_binary=$(type -P bazel)
  mkdir -p "$BEP_DIR" "$state"
  "$script_dir/ci-oom-kills.sh" > "$RUNNER_TEMP/oom-kills-before"
  ci_bazel_started=$SECONDS
  ci_bazel_deadline=$((ci_bazel_started + deadline_seconds))
  ci_bazel_expired='' ci_bazel_outside=''
}

ci_bazel_said() {
  local said
  said=$(cat)
  if [[ -n $said ]]; then printf '%s\n' "$said" >&2 || :; fi
  [[ $said != *' KILL '* ]]
}

ci_bazel_run() {
  local - command=${ci_bazel_phase:-$1} status=0 remaining=$((ci_bazel_deadline - SECONDS)) grace=5 expired='' judged unwritten=''
  set -o pipefail
  if (( remaining > 0 )); then
    printf '%s\n' "$command" > "$state/command" || return
    : > "$state/$command.timeout" || return
    local -a bazel_locale=() ended=(0 0)
    if printenv LC_ALL > /dev/null; then bazel_locale=("LC_ALL=$LC_ALL"); fi
    # Only timeout's own messages go through the pipe, so no text that Bazel prints can pass for one. They
    # are read in the C locale, and Bazel keeps the job's.
    { LC_ALL=C timeout --verbose --kill-after="${grace}s" "${remaining}s" \
      bash -c 'exec env -u LC_ALL "$@" 2>&3 3>&-' bash \
      "${bazel_locale[@]}" "$ci_bazel_binary" "$@" 3>&2 2>&1 >&4 4>&- | ci_bazel_said || ended=("${PIPESTATUS[@]}"); } 4>&1 || ended=(1 0)
    status=${ended[0]}
    printf '%s\n' "$status" > "$state/$command.exit" || unwritten=1
    # 137 is also the status of a client that something else killed.
    if [[ $status == 124 ]] ||
      { [[ $status == 137 && ${ended[1]} != 0 ]] && (( SECONDS >= ci_bazel_deadline + grace )); }; then
      expired=1
      # The step still exits 124, and record_phase reads a 124 as an expiry, when this marker cannot be written.
      : > "$state/$command.expired" || :
    fi
  else
    status=124 expired=1
  fi
  if [[ -n $expired ]]; then ci_bazel_expired=1; fi
  case $status in 3[2346789] | 45) ci_bazel_outside=1 ;; esac
  # A command that the budget gave no time also gets this line, so a budget line follows all of Bazel's in every expiry.
  if [[ -n $expired ]] && { [[ $command != test ]] || (( remaining <= 0 )); }; then
    judged='with no tests judged'
    if [[ -e "$state/test.exit" ]]; then judged='after the tests had ended'; fi
    printf '::error::Bazel build budget expired %s (budget: %s s, elapsed: %s s).\n' \
      "$judged" "$((ci_bazel_deadline - ci_bazel_started))" "$((SECONDS - ci_bazel_started))" >&2 || :
  fi
  if [[ -n $unwritten ]] && (( status == 0 || status == 4 )); then return 1; fi
  return "$status"
}

# ci_bazel_exit ends the step with 124 when the budget ended a Bazel command or left one no time, since
# ci-rerun-gate.py stops a re-run of a step that exits 124. When a command ended with one of Bazel's codes for a
# failure outside the build (the infrastructure failures of its ExitCode.java), or the budget did not end, the step keeps
# the status given, and a re-run builds. It reads what ci_bazel_run noted in this shell, not a file that can be lost.
ci_bazel_exit() {
  if [[ -n $ci_bazel_expired && -z $ci_bazel_outside ]]; then exit 124; fi
  exit "$1"
}

phase_started() { [[ -e "$state/$1.timeout" || -e "$state/$1.exit" ]]; }

# record_phase writes the record of one Bazel command from its event file and its state.
record_phase() {
  local phase=$1 bep=$2 output=$3 producer=$4 run_id=$5 termination=not_started status='' events=$1 command=${1#test-}
  local args=(--producer "$producer" --run-id "$run_id" --head-sha "${TESTED_SHA:-${CI_TEST_HEAD:?}}")
  case $phase in
    test) events=bep ;;
    guard) events=go-work-sum-bep command=test ;;
  esac
  if [[ -s "$state/$phase.exit" ]]; then
    status=$(<"$state/$phase.exit")
    args+=(--exit-code "$status")
    case $status in
      8 | 12[4-9] | 1[3-9]? | 2??) termination=interrupted ;;
      *) termination=exited ;;
    esac
  elif phase_started "$phase" || [[ -s "$state/command" && $(<"$state/command") == "$phase" ]]; then
    termination=interrupted
  fi
  if [[ -e "$state/$phase.expired" || $status == 124 ]]; then termination=timed_out; fi
  if [[ $termination != not_started ]]; then args+=(--command "$command" --phase "$phase"); fi
  if [[ $termination == timed_out || $termination == interrupted ]] && [[ -s "$state/$events.size" ]]; then
    args+=(--stopped-at "$(<"$state/$events.size")")
  fi
  if [[ -n ${LEGION_BASE_SHA:-} ]]; then args+=(--base-sha "$LEGION_BASE_SHA"); fi
  if [[ $phase == test && -f "$BEP_DIR/test-xml-index.json" ]]; then args+=(--xml-index "$BEP_DIR/test-xml-index.json"); fi
  if [[ $phase == test && -f "$BEP_DIR/ci-failed-targets-test-build.json" ]]; then
    args+=(--earlier "$BEP_DIR/ci-failed-targets-test-build.json")
  fi
  if [[ $phase == test && -f "$BEP_DIR/ci-failed-targets-guard.json" ]]; then
    args+=(--later "$BEP_DIR/ci-failed-targets-guard.json")
  fi
  if [[ -f $output ]]; then args+=(--saved "$output"); fi
  local record_status=0
  python3 "$script_dir/ci-failed-targets.py" "$bep" "$output" --termination "$termination" "${args[@]}" || record_status=$?
  if (( record_status != 0 )); then
    echo "::error::${output##*/} could not be written (exit $record_status)" >&2
  fi
  return "$record_status"
}

record() {
  local build_bep=$BEP_DIR/build.json test_bep=$BEP_DIR/bep.json status=0
  mkdir -p "$BEP_DIR"
  # After a build that let no test start, the one record and the one event file are the build's.
  if ! phase_started test && ! phase_started test-build && [[ -s "$state/command" && $(<"$state/command") == build ]]; then
    if [[ ! -f "$test_bep" && -f "$build_bep" ]]; then mv -- "$build_bep" "$test_bep"; fi
    record_phase build "$test_bep" "$BEP_DIR/ci-failed-targets.json" "$@"
    return
  fi
  if [[ -f "$BEP_DIR/test-build.json" || $(cat "$state/test-build.exit" 2> /dev/null || echo 0) != 0 ]]; then
    record_phase test-build "$BEP_DIR/test-build.json" "$BEP_DIR/ci-failed-targets-test-build.json" "$@" || status=$?
  fi
  if phase_started guard; then
    record_phase guard "$BEP_DIR/go-work-sum-bep.json" "$BEP_DIR/ci-failed-targets-guard.json" "$@" || status=$?
  fi
  record_phase test "$test_bep" "$BEP_DIR/ci-failed-targets.json" "$@" || status=$?
  record_phase build "$build_bep" "$BEP_DIR/ci-failed-targets-build.json" "$@" || status=$?
  return "$status"
}

if [[ ${BASH_SOURCE[0]} == "$0" ]]; then
  if [[ $# == 3 && $1 == record ]]; then
    record "$2" "$3"
  else
    echo 'usage: ci-build-and-test.sh record <producer> <run-id>' >&2
    exit 2
  fi
fi
