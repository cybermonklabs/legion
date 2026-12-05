#!/usr/bin/env bash
# Places the binaries a shard or alone leg of .github/workflows/dispatch-browser.yaml runs, from
# the read of the binaries artifact that completed, and reads the stacks' connection limit the
# binaries job packaged with them.
#
# Who runs it, and what it takes:
#
#   .github/scripts/dispatch-browser-place-binaries.sh <first read's outcome> <artifact id>
#
# <first read's outcome> is `success` where a first read of the artifact (the read by its id, or
# actions/download-artifact's) completed into packages/envoy/out/dispatch-e2e-binaries-1, and
# anything else where the second read wrote packages/envoy/out/dispatch-e2e-binaries-2.
# <artifact id> is the id of the artifact the leg's wait step selected (wait-in-place.sh), which
# every read of it took; the log names it beside the limit.
#
# The directory is copied into packages/envoy/out/dispatch-e2e-broker, where the leg's stacks
# start the binaries, less connections.txt: that file is no binary but the binaries job's reading
# of `go run ./internal/dispatch/store/cmd/connections`, a whole number above 0, and the step
# after this one makes every file of that directory executable. The number goes to $GITHUB_OUTPUT
# as `connections`, which the leg's browser step hands e2e/harness-postgres.ts
# (DISPATCH_E2E_PG_CONNECTIONS). Read from the artifact, it is the reading of the attempt whose
# binaries the leg runs; a job output of the binaries job would be the last attempt's.
#
# Run from the repository root, with $GITHUB_OUTPUT set:
#   .github/scripts/dispatch-browser-place-binaries.sh <first read's outcome> <artifact id>
# CI runs it in dispatch-browser.yaml's shard and alone jobs, at the step "Place the binaries of
# the attempt that completed", and .github/scripts/wait-in-place-workflow.test.py runs that step.
set -euo pipefail

if [ "$#" -ne 2 ]; then
  echo "::error::dispatch-browser-place-binaries.sh takes the first read's outcome and the artifact's" \
    "id, and was given $# argument(s)"
  exit 1
fi
first=$1
id=$2
output=${GITHUB_OUTPUT:?GITHUB_OUTPUT must name the output file of the step}
# An id as GitHub writes it: a whole number above 0, with no leading 0.
if ! (LC_ALL=C && [[ $id =~ ^[1-9][0-9]*$ ]]); then
  echo "::error::dispatch-browser-place-binaries.sh takes as the artifact's id a whole number above 0," \
    "and was given $(printf '%q' "$id")"
  exit 1
fi

attempt=1
[ "$first" = success ] || attempt=2
from=packages/envoy/out/dispatch-e2e-binaries-$attempt
to=packages/envoy/out/dispatch-e2e-broker
if [ ! -f "$from/connections.txt" ]; then
  echo "::error::$from holds no connections.txt, so artifact $id carries no connection limit for" \
    "the leg's stacks"
  exit 1
fi
connections=$(<"$from/connections.txt")
if ! (LC_ALL=C && [[ $connections =~ ^[1-9][0-9]*$ ]]); then
  echo "::error::$from/connections.txt of artifact $id holds $(printf '%q' "$connections"), not a" \
    "whole number above 0"
  exit 1
fi

mkdir -p "$to"
cp -R "$from/." "$to/"
rm "$to/connections.txt"
echo "connections=$connections" >> "$output"
echo "placed connection limit $connections from artifact $id"
