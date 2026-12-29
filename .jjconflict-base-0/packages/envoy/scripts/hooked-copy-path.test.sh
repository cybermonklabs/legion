#!/usr/bin/env bash
# hooked-copy-path.test.sh <directory of forced-order.sh's test binaries>...
#
# Go writes the path of a module replaced by a directory into every binary. When that path holds the
# build's own temporary directory, each build of one tree gives another binary, and no result of its
# tests can be reused. So each binary must name the hooked nats-server by the one relative path.
set -euo pipefail

[ $# -gt 0 ] || { echo "usage: hooked-copy-path.test.sh <directory of test binaries>..." >&2; exit 2; }
failed=0
for directory; do
  binaries=("$directory"/*.test)
  if [ ! -e "${binaries[0]}" ]; then
    echo "FAIL $directory holds no test binary"
    failed=1
    continue
  fi
  for binary in "${binaries[@]}"; do
    # A replacement by a module version has that version in the fourth field.
    copy="$(go version -m "$binary" | awk -F '\t' '$2 == "=>" && $4 !~ /^v[0-9]/ { print $3 }')"
    if [ "$copy" = ./nats-server ]; then
      echo "ok $binary"
    else
      echo "FAIL $binary names its replaced modules by '$copy', not './nats-server'"
      failed=1
    fi
  done
done
exit "$failed"
