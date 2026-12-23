#!/usr/bin/env bash
# gofmt-check.sh <path>...: check Go files and directories relative to the tree of declared files.
# with-tools.sh sets LEGION_TEST_CHECKOUT to that tree and puts the SDK's gofmt first on PATH.
# Exit 1 when gofmt lists files to change, and 2 when a path is missing or none holds a Go file.
set -euo pipefail

[ "$#" -gt 0 ] || { echo "usage: gofmt-check.sh <path>..." >&2; exit 2; }
cd "${LEGION_TEST_CHECKOUT:?gofmt-check.sh runs under with-tools.sh with the source_tree tool}"
command -v gofmt >/dev/null || { echo "::error::gofmt-check: no gofmt on PATH" >&2; exit 2; }
for path in "$@"; do
  [ -e "$path" ] || { echo "::error::gofmt-check: $path does not exist under $PWD" >&2; exit 2; }
done
first_go_file=$(find -L "$@" -type f -name '*.go' -print -quit)
[ -n "$first_go_file" ] || { echo "::error::gofmt-check: $* hold no Go file, so gofmt would read nothing" >&2; exit 2; }

unformatted=$(gofmt -l -- "$@")
if [ -n "$unformatted" ]; then
  echo "::error::gofmt -l lists files that are not gofmt-formatted; run gofmt -w on them:"
  echo "$unformatted"
  exit 1
fi
echo "gofmt-check.sh: every Go file under $* is gofmt-formatted"
