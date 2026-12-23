#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
program=${CI_SIZE_REAL_TREE_TEST_PROGRAM:?the ci_size_real_tree_test target names the built ci-size}
cd "$root"
"./$program" --report
"./$program" --report --conditions
