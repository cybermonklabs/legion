#!/usr/bin/env bash
# run-control.sh <control commit> <log>: the two-build test at the control commit
set -uo pipefail
cd "$LEGION_WORKSPACE"
"$LEGION_REMOTE_TEST" --ref "$1" --bazel //packages/envoy/cmd/dispatch:dispatch_twobuild_previous_test --two-builds-previous legion-envoy-v105.0.0 --cpus 16 --request-limits --no-timing --mem 48Gi --work-disk 96Gi --out "$2.full" > "$2" 2>&1
echo "exit $?"; tail -20 "$2" | cut -c1-250
