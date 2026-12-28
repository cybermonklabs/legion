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
  ci_bazel_deadline=$((SECONDS + deadline_seconds))
}

ci_bazel_run() {
  local command=${ci_bazel_phase:-$1} status=0 remaining=$((ci_bazel_deadline - SECONDS))
  if (( remaining > 0 )); then
    printf '%s\n' "$command" > "$state/command" || return
    timeout --kill-after=5s "${remaining}s" "$ci_bazel_binary" "$@" || status=$?
    printf '%s\n' "$status" > "$state/$command.exit" || return
  else
    status=124
  fi
  return "$status"
}

# record_phase writes the record of one Bazel command from its event file and its state.
record_phase() {
  local phase=$1 bep=$2 output=$3 producer=$4 run_id=$5 termination=not_started status='' events=$1
  local args=(--producer "$producer" --run-id "$run_id" --head-sha "${TESTED_SHA:-${CI_TEST_HEAD:?}}")
  if [[ -s "$state/$phase.exit" ]]; then
    status=$(<"$state/$phase.exit")
    args+=(--exit-code "$status")
    case $status in
      124) termination=timed_out ;;
      8 | 12[5-9] | 1[3-9]? | 2??) termination=interrupted ;;
      *) termination=exited ;;
    esac
  elif [[ -s "$state/command" && $(<"$state/command") == "$phase" ]]; then
    termination=interrupted
  fi
  if [[ $termination != not_started ]]; then args+=(--command "${phase#test-}" --phase "$phase"); fi
  if [[ $phase == test ]]; then events=bep; fi
  if [[ $termination == timed_out || $termination == interrupted ]] && [[ -s "$state/$events.size" ]]; then
    args+=(--stopped-at "$(<"$state/$events.size")")
  fi
  if [[ -n ${LEGION_BASE_SHA:-} ]]; then args+=(--base-sha "$LEGION_BASE_SHA"); fi
  if [[ $phase == test && -f "$BEP_DIR/test-xml-index.json" ]]; then args+=(--xml-index "$BEP_DIR/test-xml-index.json"); fi
  if [[ $phase == test && -f "$BEP_DIR/ci-failed-targets-test-build.json" ]]; then
    args+=(--earlier "$BEP_DIR/ci-failed-targets-test-build.json")
  fi
  local record_status=0
  python3 "$script_dir/ci-failed-targets.py" "$bep" "$output" --termination "$termination" "${args[@]}" || record_status=$?
  if (( record_status != 0 )); then
    echo "::error::${output##*/} could not be written (exit $record_status)" >&2
  fi
  return "$record_status"
}

record() {
  local build_bep=$BEP_DIR/build.json test_bep=$BEP_DIR/bep.json status=0
  local test_record=$BEP_DIR/ci-failed-targets.json
  mkdir -p "$BEP_DIR"
  # On build-first runs, if no test started, the one record and the one event file are the build's.
  if [[ ${GITHUB_EVENT_NAME:-} != pull_request && ! -s "$state/test.exit" &&
        -s "$state/command" && $(<"$state/command") == build ]]; then
    if [[ ! -f "$test_bep" && -f "$build_bep" ]]; then mv -- "$build_bep" "$test_bep"; fi
    record_phase build "$test_bep" "$test_record" "$@"
    return
  fi
  if [[ -f "$BEP_DIR/test-build.json" || $(cat "$state/test-build.exit" 2> /dev/null || echo 0) != 0 ]]; then
    record_phase test-build "$BEP_DIR/test-build.json" "$BEP_DIR/ci-failed-targets-test-build.json" "$@" || status=$?
  fi
  # Keep the record saved before the build when the test event file or exit status is missing.
  if [[ ${GITHUB_EVENT_NAME:-} != pull_request || ( -s "$test_bep" && -s "$state/test.exit" ) || ! -s "$test_record" ]]; then
    record_phase test "$test_bep" "$test_record" "$@" || status=$?
  fi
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
