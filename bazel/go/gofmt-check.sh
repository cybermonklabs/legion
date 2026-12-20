#!/usr/bin/env bash
# gofmt-check.sh <module directory>: `gofmt -l` of one Go module, run by its gofmt target
# (//packages/envoy:gofmt, //packages/envoy/infra/scripts:gofmt) under with-tools.sh, with the
# gofmt tool (the SDK's gofmt) and source_tree: it lists the files gofmt would change in the tree of
# the target's declared files (LEGION_TEST_CHECKOUT), and fails naming them.
# Bazel runs this script through a link in each gofmt target's own package, whose depth differs
# from bazel/go's, so the helper is found from the runfiles root there.
helpers=$(dirname "${BASH_SOURCE[0]}")/../../.github/scripts
[ -z "${TEST_SRCDIR-}" ] || helpers=$TEST_SRCDIR/_main/.github/scripts
. "$helpers/ci-log-command.sh" || exit "$?"
set -euo pipefail

module=${1:?usage: gofmt-check.sh <module directory>}
tree=${LEGION_TEST_CHECKOUT:?gofmt-check.sh runs under with-tools.sh with the source_tree tool}
cd "$tree/$module"
unformatted=$(gofmt -l .)
if [ -n "$unformatted" ]; then
  { printf '%s' "gofmt -l lists files of $module that are not gofmt-formatted; run gofmt -w on them:" | ci_log_command error || exit "$?"; }
  echo "$unformatted"
  exit 1
fi
echo "gofmt-check.sh: every Go file of $module is gofmt-formatted"
