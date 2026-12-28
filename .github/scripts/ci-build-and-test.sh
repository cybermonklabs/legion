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
  local command=$1 status=0 remaining=$((ci_bazel_deadline - SECONDS))
  if (( remaining > 0 )); then
    printf '%s\n' "$command" > "$state/command" || return
    timeout --kill-after=5s "${remaining}s" "$ci_bazel_binary" "$@" || status=$?
  else
    status=124
  fi
  if [[ $status == 124 ]]; then
    printf '%s\n' "$status" > "$state/deadline-exit" || return
  else
    printf '%s\n' "$status" > "$state/$command.exit" || return
  fi
  return "$status"
}

# What the lint of every package names: //... without the kinds below, which would only be analyzed for
# nothing, and whose downloads would fail the lint where one of them failed. A rule of such a kind returns
# no validation and gives what it holds no configuration of its own, so each package below it is linted as
# a target of //... too. A manual target is none, so a rule that itself holds a manual go_ or lean_ target
# of its own package is named. A new kind is linted until it is named here.
ci_lint_targets="let unlinted = kind('^(filegroup|sh_test|sh_binary|genrule|alias|int_flag|go_srcs|_go_sleep_test|_runfile_kinds|_case_script|_test_inputs|bun_build|bun_output) rule\$', //...) \
in //... except \$unlinted + same_pkg_direct_rdeps(attr(tags, '\bmanual\b', kind('^_?(go|lean)_', //...)))"

# ci_lint_every_package <status> <bazel flag>...: run the validations of every package and the tests that
# read lint findings (the tag lint-findings, bazel/go/vet.bzl), after a build and test that ended with
# <status>, and say how much of the lint ran. Return <status>, or the lint's own exit where <status> is 0.
# An exit of 0 counts only with every target linted, and Bazel exits 4 where no test has the tag.
ci_lint_every_package() {
  local before=$1 lint=0 tests=0 counted=0 every=$state/lint flag
  local -a loading=(--lockfile_mode=error) settings=(--config=test-env)
  # Time to stop Bazel and to count, within the step's limit.
  local ci_bazel_deadline=$((ci_bazel_deadline - 30))
  shift
  # The record describes the lint only where the build and the tests passed.
  if [[ $before != 0 ]]; then every+=-after-failure; fi
  mkdir -p "$every" "$every-targets" "$every-tests"
  # Bazel keeps its analysis only for a build with the test settings of the commands before it.
  while IFS= read -r flag; do settings+=("$flag"); done < <(sed -n 's/^test \(--test_env=LEGION_TEST_SANDBOX=.*\)/\1/p' "$HOME/.bazelrc")
  settings+=(--config=ci-test-env)
  # The settings of the build that loading reads and a query takes, so that Bazel keeps what it loaded. The
  # workspace's lines for --config=ci are for builds, so --lockfile_mode stands above.
  for flag in "$@"; do
    if [[ $flag == --config=* || $flag == --repo_env=* || $flag == --repository_cache=* ]]; then loading+=("$flag"); fi
  done
  state=$every-targets ci_bazel_run query "${loading[@]}" "$ci_lint_targets" \
    > "$RUNNER_TEMP/lint-targets.txt" || lint=$?
  # Two commands: a test command also builds the default outputs of each target it names.
  # A query that was cut off leaves the build no time, and the build's record then says so.
  if [[ $lint == 0 || $lint == 124 ]]; then
    lint=0
    state=$every ci_bazel_run build "$@" "--target_pattern_file=$RUNNER_TEMP/lint-targets.txt" --build_tag_filters=-manual \
      "${settings[@]}" --run_validations --output_groups=_validation \
      --build_event_json_file="$BEP_DIR/lint.json" \
      --execution_log_compact_file="$BEP_DIR/lint-exec.binpb.zst" || lint=$?
  fi
  state=$every-tests ci_bazel_run test "$@" //... --build_tests_only --test_tag_filters=lint-findings \
    --build_event_json_file="$BEP_DIR/lint-tests.json" \
    --execution_log_compact_file="$BEP_DIR/lint-tests-exec.binpb.zst" || tests=$?
  python3 "$script_dir/ci-lint-count.py" "$BEP_DIR/lint.json" "$lint" "$BEP_DIR/lint-tests.json" "$tests" || counted=$?
  # Where the count alone fails, the record gives its exit as the lint's.
  if [[ $counted != 0 && $lint == 0 && $tests == 0 ]]; then printf '%s\n' "$counted" > "$every/build.exit"; fi
  if [[ $before != 0 ]]; then return "$before"; fi
  return "$counted"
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
  # Where the lint of every package failed after tests that passed, bep.json, which the merge bot reads,
  # holds the lint's events and tests.json those of the tests.
  local lint
  for lint in lint lint-tests; do
    if [[ -d "$state/$lint" && $(cat "$state/$lint"/*.exit 2> /dev/null) != 0 ]]; then
      mv -- "$test_bep" "$BEP_DIR/tests.json"
      if [[ -f "$BEP_DIR/$lint.json" ]]; then mv -- "$BEP_DIR/$lint.json" "$test_bep"; fi
      state+=/$lint
      build_bep=$test_bep
      break
    fi
  done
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
