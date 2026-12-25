#!/usr/bin/env bash
# ctl.sh <timeout> <case> scaled|record <control>...: for each control, applies
# packages/envoy/internal/fanout/controls/<control>.patch at the repository root, shows the applied
# diff, runs TestMarksV<case> once under it, and reverses the patch, each step on its own lines.
set -u
timeout=$1 case=$2 mode=$3
shift 3
tags=natslive
[[ $mode == scaled ]] && tags=natslive,markcheck_scaled
for control in "$@"; do
  patch=packages/envoy/internal/fanout/controls/$control.patch
  echo "CONTROL $control: git apply -v $patch"
  if ! git apply -v "$patch"; then
    echo "CONTROL $control: does not apply"
    continue
  fi
  echo "CONTROL $control: git diff --stat"
  git diff --stat
  echo "CONTROL $control: go test -tags $tags -run ^TestMarksV${case}\$ -timeout $timeout"
  (cd packages/envoy && go test -tags "$tags" -p 1 -parallel 1 -count=1 -v -timeout "$timeout" -run "^TestMarksV${case}\$" ./internal/fanout/markcheck)
  echo "CONTROL $control: git apply -R -v $patch"
  git apply -R -v "$patch" || { echo "CONTROL $control: does not reverse"; exit 1; }
done
