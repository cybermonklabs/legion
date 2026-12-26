#!/usr/bin/env bash
# run.sh <timeout> scaled|record <case>...: runs each TestMarksV<case> once at the repository root,
# under its own -timeout, so a case whose wait never ends gives up with its last read within it.
set -u
timeout=$1 mode=$2
shift 2
tags=natslive
[[ $mode == scaled ]] && tags=natslive,markcheck_scaled
for c in "$@"; do
  echo "CASE $c: go test -tags $tags -run ^TestMarksV${c}\$ -timeout $timeout"
  (cd packages/envoy && go test -tags "$tags" -p 1 -parallel 1 -count=1 -v -timeout "$timeout" -run "^TestMarksV${c}\$" ./internal/fanout/markcheck)
done
