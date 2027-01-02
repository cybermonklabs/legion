#!/usr/bin/env bash
set -euo pipefail

if [[ $# -lt 3 || $2 != -test.run || -z $3 ]]; then
  printf 'readback required cases: %s: the part gives no test selector\n' "${TEST_TARGET:-this test}" >&2
  exit 2
fi

exec "${TEST_SRCDIR:?Bazel sets TEST_SRCDIR for a test}/_main/packages/daemon/internal/daemon/readback_required_cases.sh" "$1" "${@:4}"
