#!/usr/bin/env bash
# workflow-limits over the workflow files of this tree. WORKFLOW_LIMITS_TEST_PROGRAM names the built
# //tools/bazelci/cmd/workflow-limits from the root. The root is the copy of the runfiles' main tree
# that harness.sh runs this in, so a local call ./.github/workflows/x.yaml resolves there, two
# directories above the directory the program reads.
set -euo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
program=${WORKFLOW_LIMITS_TEST_PROGRAM:?the workflow_limits_test target names the built workflow-limits}
exec "$root/$program" "$root/.github/workflows"
