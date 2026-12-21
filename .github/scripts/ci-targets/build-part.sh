#!/usr/bin/env bash
set -euo pipefail

leg=$1
list=$RUNNER_TEMP/ci-targets/build-parts/$leg.txt
[ -f "$list" ] || { echo "::error::the selection holds no $list, so what the change reaches is unknown"; exit 1; }
if [ ! -s "$list" ]; then echo "build: leg $leg holds no target to build"; exit 0; fi
echo "build: leg $leg, $(wc -l < "$list") target(s) from the selection"
# Name every broken target but skip targets this runner cannot build, such as x86-only images on Arm.
exec bazel build --config=ci --keep_going --skip_incompatible_explicit_targets --target_pattern_file="$list"
