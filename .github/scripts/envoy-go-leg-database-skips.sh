#!/usr/bin/env bash
# Count the database skips of one envoy-go leg's targets in the default table of
# packages/envoy/scripts/database-skips.sh. The step "Count database skips of this leg" of
# .github/workflows/ci-job-envoy-go.yaml runs it after the leg's unit step.
#
# Usage: envoy-go-leg-database-skips.sh <out>
#   out  the leg's directory of .github/actions/bazel-test,
#        $RUNNER_TEMP/bazel-test/envoy-go-legs-<leg>, which holds targets.txt and testlogs/
#
# It keeps each of the leg's targets, read from targets.txt, whose package is one of the default
# table's packages, which `database-skips.sh --table-packages` prints. Each kept target must have
# left its test.log, and packages/envoy/scripts/database-skips-targets.py reads each kept
# package's test logs, each target's with its own -test.run and -test.skip.
# A missing targets.txt, a failed --table-packages and a kept target with no test.log each fail
# it, so none of them reads as database_skips=NONE. A leg with no target of the table, an empty
# targets.txt included, prints database_skips=NONE and passes.
# Run from the repository root, as the step does.
set -euo pipefail

out=${1:?the bazel-test directory of the leg}
if [ ! -f "$out/targets.txt" ]; then
  echo "::error::database-skips: missing targets.txt at $out/targets.txt" >&2
  exit 1
fi
table=$(packages/envoy/scripts/database-skips.sh --table-packages) || exit 1
declare -A table_packages=()
while IFS= read -r pkg; do
  table_packages["$pkg"]=1
done <<< "$table"
status=0
packages=()
while IFS= read -r label || [ -n "$label" ]; do
  case "$label" in
    //packages/envoy/*:*) ;;
    *) continue ;;
  esac
  rest=${label#//packages/envoy/}
  pkg=${rest%%:*}
  name=${rest#*:}
  [ -n "${table_packages[$pkg]:-}" ] || continue
  packages+=("$pkg")
  if [ ! -f "$out/testlogs/packages/envoy/$pkg/$name/test.log" ]; then
    echo "::error::database-skips: missing test.log for //packages/envoy/$pkg:$name" >&2
    status=1
  fi
done < "$out/targets.txt"
if [ "${#packages[@]}" -eq 0 ]; then
  echo "database_skips=NONE"
  exit 0
fi
mapfile -t unique < <(printf '%s\n' "${packages[@]}" | LC_ALL=C sort -u)
for pkg in "${unique[@]}"; do
  packages/envoy/scripts/database-skips-targets.py "$out" "$pkg" || status=1
done
exit "$status"
