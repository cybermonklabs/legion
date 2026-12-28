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
}

ci_bazel_run() {
  local command=${ci_bazel_phase:-$1} status=0 remaining=$((ci_bazel_deadline - SECONDS)) grace=5 timeout_diagnostics=''
  if (( remaining > 0 )); then
    printf '%s\n' "$command" > "$state/command" || return
    local -a bazel_locale=()
    if printenv LC_ALL >/dev/null; then bazel_locale=("LC_ALL=$LC_ALL"); fi
    {
      timeout_diagnostics=$(LC_ALL=C timeout --verbose --kill-after="${grace}s" "${remaining}s" \
        bash -c 'exec env -u LC_ALL "$@" 2>&4 3>&- 4>&-' bash \
        "${bazel_locale[@]}" "$ci_bazel_binary" "$@" 2>&1 1>&3) || status=$?
    } 3>&1 4>&2
    if [[ -n $timeout_diagnostics ]]; then printf '%s\n' "$timeout_diagnostics" >&2 || :; fi
    if [[ $status == 137 && $timeout_diagnostics == *' KILL '* ]] && (( SECONDS >= ci_bazel_deadline + grace )); then
      printf '%s\n' "$status" > "$state/$command.deadline" || return
    fi
    printf '%s\n' "$status" > "$state/$command.exit" || return
  else
    status=124
  fi
  if [[ $command == *build && ( $status == 124 || -s "$state/$command.deadline" ) ]]; then
    local judged=''
    if [[ ! -s "$state/test.exit" ]]; then judged=' with no tests judged'; fi
    printf '::error::Bazel build budget expired%s (budget: %s s, elapsed: %s s).\n' "$judged" \
      "$((ci_bazel_deadline - ci_bazel_started))" "$((SECONDS - ci_bazel_started))" >&2 || :
  fi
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
    if [[ -s "$state/$command.deadline" ]]; then termination=timed_out; fi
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
  # After a build that let no test start, the one record and the one event file are the build's.
  if [[ ! -s "$state/test.exit" && -s "$state/command" && $(<"$state/command") == build ]]; then
    if [[ ! -f "$test_bep" && -f "$build_bep" ]]; then mv -- "$build_bep" "$test_bep"; fi
    record_phase build "$test_bep" "$BEP_DIR/ci-failed-targets.json" "$@"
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
