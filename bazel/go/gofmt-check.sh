#!/usr/bin/env bash
set -euo pipefail

module=${1:?usage: gofmt-check.sh <module directory>}
tree=${LEGION_TEST_CHECKOUT:?gofmt-check.sh runs under with-tools.sh with the source_tree tool}
cd "$tree/$module"
unformatted=$(gofmt -l .)
if [ -n "$unformatted" ]; then
  echo "::error::gofmt -l lists files of $module that are not gofmt-formatted; run gofmt -w on them:"
  echo "$unformatted"
  exit 1
fi
echo "gofmt-check.sh: every Go file of $module is gofmt-formatted"
