#!/usr/bin/env bash
# Run the given Go executable and test flags. Under Bazel, keep Go's complete event stream,
# including package and subtest names, and print its output in the human test log.
# The caller sets pipefail so an error keeping or rendering the report also fails the target.
go_test_report() {
  local go_bin=$1 status
  shift
  if [ -z "${TEST_UNDECLARED_OUTPUTS_DIR:-}" ]; then
    "$go_bin" test -v "$@"
    return
  fi

  mkdir -p "$TEST_UNDECLARED_OUTPUTS_DIR" || return
  "$go_bin" test -json "$@" |
    tee -- "$TEST_UNDECLARED_OUTPUTS_DIR/go-test.jsonl" |
    jq --unbuffered -j '.Output // empty' && return 0
  # Prefer the Go exit status when both the test and the report pipeline fail.
  for status in "${PIPESTATUS[@]}"; do
    if [ "$status" -ne 0 ]; then return "$status"; fi
  done
}
