#!/usr/bin/env bash
set -euo pipefail

script_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
BEP_DIR=${BEP_DIR:-${RUNNER_TEMP:?}/bazel-bep}
state=$RUNNER_TEMP/ci-build-and-test

run_bazel() {
  local command=$1 status=0
  printf '%s\n' "$command" > "$state/command"
  bazel "$@" || status=$?
  printf '%s\n' "$status" > "$state/$command.exit"
  return "$status"
}

build_and_test() {
  # A remote cache lookup holds a job slot without reserving local execution resources.
  local bazel_flags=(--config=ci --remote_download_minimal --skip_incompatible_explicit_targets
    "--repo_env=LEGION_BASE_SHA=$LEGION_BASE_SHA"
    "--repo_env=LEGION_BASE_KIND=$LEGION_BASE_KIND"
    "--repo_env=REGISTRY_MODE=$REGISTRY_MODE"
    "--repo_env=REGISTRY_BASE_SHA=$REGISTRY_BASE_SHA"
    "--repo_env=REGISTRY_HEAD_SHA=$REGISTRY_HEAD_SHA"
    "--build_metadata=COMMIT_SHA=$TESTED_SHA"
    --build_metadata=REPO_URL=https://github.com/cybermonklabs/legion
    --jobs=64)
  local selected=$RUNNER_TEMP/affected-targets.txt status=0
  # An incomplete selection could return "no eligible tests" while silently missing tests.
  if [[ "${LEGION_SELECTION_COMPLETE:-}" != "$TESTED_SHA" || ! -f "$selected" ]]; then
    echo '::warning::No complete selection of affected targets for this head; test every target.'
    printf '//...\n' > "$selected"
  fi
  local patterns=--target_pattern_file=$selected
  # Affected labels can name manual fixtures or native Arm tests this runner cannot execute.
  run_bazel build "${bazel_flags[@]}" "$patterns" --build_tag_filters=-manual \
    --build_event_json_file="$BEP_DIR/build.json" \
    --execution_log_compact_file="$BEP_DIR/build-exec.binpb.zst"
  run_bazel test "${bazel_flags[@]}" "$patterns" --build_tests_only \
    --test_tag_filters=-manual --test_size_filters=small --test_timeout=60,300,900,4200 \
    --build_event_json_file="$BEP_DIR/bep.json" \
    --execution_log_compact_file="$BEP_DIR/test-exec.binpb.zst" || status=$?
  # Bazel exits 4 if the complete selection contains no eligible tests.
  if [[ $status != 0 && $status != 4 ]]; then exit "$status"; fi
}

record() {
  local termination=not_started bep=$BEP_DIR/bep.json command='' status=''
  local args=(--producer "$1" --run-id "$2" --head-sha "${TESTED_SHA:-${CI_TEST_HEAD:?}}")
  if [[ -s "$state/command" ]]; then
    command=$(<"$state/command")
    args+=(--command "$command")
    if [[ $command == build ]]; then bep=$BEP_DIR/build.json; fi
    termination=interrupted
    if [[ -s "$state/$command.exit" ]]; then
      status=$(<"$state/$command.exit")
      # Code 8 is Bazel's interrupted, not an orderly result.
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
  # Historical BEP consumers take the final invocation from this path, including build failures.
  if [[ ! -f "$BEP_DIR/bep.json" && -f "$BEP_DIR/build.json" ]]; then
    mv -- "$BEP_DIR/build.json" "$BEP_DIR/bep.json"
  fi
  return "$record_status"
}

case "${1:-}:$#" in
  run:2)
    mkdir -p "$BEP_DIR" "$state"
    "$script_dir/ci-oom-kills.sh" > "$RUNNER_TEMP/oom-kills-before"
    status=0
    timeout --kill-after=5s "$2" bash "$script_dir/ci-build-and-test.sh" bazel || status=$?
    # 124 is the deadline, not a Bazel result. A killed monitor cannot vouch for an exit.
    if [[ $status == 124 ]]; then printf '%s\n' "$status" > "$state/deadline-exit"; fi
    exit "$status"
    ;;
  bazel:1) build_and_test ;;
  record:3) record "$2" "$3" ;;
  *) echo 'usage: ci-build-and-test.sh run <deadline> | record <producer> <run-id>' >&2; exit 2 ;;
esac
