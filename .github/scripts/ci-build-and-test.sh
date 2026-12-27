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
  local command=$1 status=0 deadline=false remaining=$((ci_bazel_deadline - SECONDS))
  local signals=$state/deadline-signals
  if (( remaining > 0 )); then
    printf '%s\n' "$command" > "$state/command" || return
    # shellcheck disable=SC2016 # the child shell expands its own arguments
    timeout --verbose --kill-after=5s "${remaining}s" \
      bash -c 'exec "$0" "$@" 2>&3 3>&-' "$ci_bazel_binary" "$@" 3>&2 2> "$signals" || status=$?
    cat -- "$signals" >&2
    case $status in
      124) if (( SECONDS >= ci_bazel_deadline )) && grep -q 'sending signal TERM' "$signals"; then deadline=true; fi ;;
      137) if (( SECONDS >= ci_bazel_deadline + 5 )) && grep -q 'sending signal KILL' "$signals"; then deadline=true; fi ;;
    esac
  else
    status=124
    deadline=true
  fi
  if [[ $deadline == true ]]; then
    printf '%s\n' "$status" > "$state/deadline-exit" || return
  else
    printf '%s\n' "$status" > "$state/$command.exit" || return
  fi
  return "$status"
}

record() {
  local build_bep=$BEP_DIR/build.json test_bep=$BEP_DIR/bep.json
  if [[ ! -f "$test_bep" && -f "$build_bep" ]]; then
    mv -- "$build_bep" "$test_bep"
    build_bep=$BEP_DIR/bep.json
    test_bep=$BEP_DIR/build.json
  fi
  local termination=not_started bep=$test_bep command='' status=''
  local args=(--producer "$1" --run-id "$2" --head-sha "${TESTED_SHA:-${CI_TEST_HEAD:?}}")
  if [[ -s "$state/command" ]]; then
    command=$(<"$state/command")
    args+=(--command "$command")
    if [[ $command == build ]]; then bep=$build_bep; fi
    termination=interrupted
    if [[ -s "$state/$command.exit" ]]; then
      status=$(<"$state/$command.exit")
      if (( status != 8 && status < 124 )); then termination=exited; fi
    fi
  fi
  if [[ -s "$state/deadline-exit" ]]; then
    termination=timed_out
    status=$(<"$state/deadline-exit")
  fi
  if [[ -n $status ]]; then args+=(--exit-code "$status"); fi
  if [[ -n ${LEGION_BASE_SHA:-} ]]; then args+=(--base-sha "$LEGION_BASE_SHA"); fi
  if [[ -f "$BEP_DIR/test-xml-index.json" ]]; then args+=(--xml-index "$BEP_DIR/test-xml-index.json"); fi
  mkdir -p "$BEP_DIR"
  local record_status=0
  python3 "$script_dir/ci-failed-targets.py" "$bep" "$BEP_DIR/ci-failed-targets.json" \
    --termination "$termination" "${args[@]}" || record_status=$?
  if (( record_status != 0 )); then
    echo "::error::ci-failed-targets.json could not be written (exit $record_status)" >&2
  fi
  return "$record_status"
}

if [[ ${BASH_SOURCE[0]} == "$0" ]]; then
  if [[ $# == 3 && $1 == record ]]; then
    record "$2" "$3"
  else
    echo 'usage: ci-build-and-test.sh record <producer> <run-id>' >&2
    exit 2
  fi
fi
