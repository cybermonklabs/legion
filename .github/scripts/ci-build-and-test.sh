#!/usr/bin/env bash
set -euo pipefail

script_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
BEP_DIR=${BEP_DIR:-${RUNNER_TEMP:?}/bazel-bep}
state=$RUNNER_TEMP/ci-build-and-test
# shellcheck source=.github/scripts/ci-build-selection.sh
source "$script_dir/ci-build-selection.sh"

ci_bazel_prepare() {
  local deadline_seconds=$1
  ci_bazel_binary=$(type -P bazel)
  mkdir -p "$BEP_DIR" "$state"
  "$script_dir/ci-oom-kills.sh" > "$RUNNER_TEMP/oom-kills-before"
  ci_bazel_deadline=$((SECONDS + deadline_seconds))
}

ci_bazel_run() {
  local command=$1 status=0 remaining=$((ci_bazel_deadline - SECONDS))
  if (( remaining > 0 )); then
    rm -f -- "$state/$command.exit" || return
    printf '%s\n' "$command" > "$state/command" || return
    timeout --kill-after=5s "${remaining}s" "$ci_bazel_binary" "$@" || status=$?
  else
    status=124
  fi
  printf '%s\n' "$status" > "$state/$command.exit" || return
  return "$status"
}

# record_phase writes the record of one Bazel command from its event file and its state.
record_phase() {
  local command=$1 bep=$2 output=$3 producer=$4 run_id=$5 termination=not_started status=''
  local args=(--producer "$producer" --run-id "$run_id" --head-sha "${TESTED_SHA:-${CI_TEST_HEAD:?}}")
  if [[ -s "$state/$command.exit" ]]; then
    status=$(<"$state/$command.exit")
    args+=(--exit-code "$status")
    case $status in
      124) termination=timed_out ;;
      8 | 12[5-9] | 1[3-9]? | 2??) termination=interrupted ;;
      *) termination=exited ;;
    esac
  elif [[ -s "$state/command" && $(<"$state/command") == "$command" ]]; then
    termination=interrupted
  fi
  if [[ $termination != not_started ]]; then args+=(--command "$command"); fi
  if [[ -n ${LEGION_BASE_SHA:-} ]]; then args+=(--base-sha "$LEGION_BASE_SHA"); fi
  if [[ $command == test && -f "$BEP_DIR/test-xml-index.json" ]]; then args+=(--xml-index "$BEP_DIR/test-xml-index.json"); fi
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
  if [[ ! -f "$test_bep" && -f "$build_bep" ]]; then
    mv -- "$build_bep" "$test_bep"
    build_bep=$BEP_DIR/bep.json
    test_bep=$BEP_DIR/build.json
  fi
  # After a build that let no test start, the one record is the build's.
  if [[ ! -s "$state/test.exit" && -s "$state/command" && $(<"$state/command") == build ]]; then
    record_phase build "$build_bep" "$BEP_DIR/ci-failed-targets.json" "$@"
    return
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
