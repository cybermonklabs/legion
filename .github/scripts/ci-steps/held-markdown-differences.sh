#!/usr/bin/env bash
set -euo pipefail
[[ -s "$RUNNER_TEMP/testlogs-path" ]] || exit 0
log=$(<"$RUNNER_TEMP/testlogs-path")/packages/envoy/internal/dispatch/pmdoc/gen/differential_against_base/test.log
[[ -f "$log" ]] || exit 0
while IFS= read -r line; do
  line=${line//%/%25}
  printf '::warning title=The server and the editor read a text in two ways::%s\n' "${line//$'\r'/%0D}"
done < <(grep '^HELD ' "$log")
