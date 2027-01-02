#!/usr/bin/env bash
set -euo pipefail
root=${TEST_SRCDIR:?}/${TEST_WORKSPACE:?}
exec python3 -B "$root/scripts/proof_selection_report.py" wrapper_test bash "$root/bazel/go/wrapper.test.sh"
