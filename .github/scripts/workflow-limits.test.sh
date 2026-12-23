#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
program=${WORKFLOW_LIMITS_TEST_PROGRAM:?the workflow_limits_test target names the built workflow-limits}
exec "$root/$program" "$root/.github/workflows"
