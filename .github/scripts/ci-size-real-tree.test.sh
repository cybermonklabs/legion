#!/usr/bin/env bash
# ci-size over the workflow files of this tree: each event's job count against 10 with the named
# rig job's and continue-on-error reads, then the traced conditions.
# CI_SIZE_REAL_TREE_TEST_PROGRAM names the built //tools/bazelci/cmd/ci-size from the
# root, the copy of the runfiles' main tree that harness.sh runs this in. That copy is no git work
# tree, so ci-size reads its plain files. --report prints a count above 10, an unresolved count and
# a FAIL without failing on them; a refusal still fails the test.
set -euo pipefail

root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
program=${CI_SIZE_REAL_TREE_TEST_PROGRAM:?the ci_size_real_tree_test target names the built ci-size}
cd "$root"
"./$program" --report
"./$program" --report --conditions
