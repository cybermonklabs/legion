#!/usr/bin/env bash
set -euo pipefail
(( $# > 1 ))
report=$1
shift
for file; do
  [[ -f $file ]]
done
cat "$report"
exit 1
