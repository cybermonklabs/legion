#!/bin/sh
# The placement of an artifact a job of .github/workflows/dispatch-browser.yaml reads from its own
# run in up to two attempts: actions/download-artifact's first read, into a directory ending -1,
# and .github/scripts/dispatch-browser-fetch-artifact.sh's second, into its sibling ending -2, run
# only when the first did not succeed. This step takes the directory of the attempt that completed,
# and only that one, to where the job reads it.
#
# Who runs it, and what it takes:
#
#   .github/scripts/dispatch-browser-place-artifact.sh binaries|dashboard <first-read-outcome>
#
# <first-read-outcome> is the first read's step outcome, `${{ steps.<id>.outcome }}`: `success`
# takes attempt 1's directory, any other value attempt 2's.
#
#   binaries   copies the files of packages/envoy/out/dispatch-e2e-binaries-<attempt> into
#              packages/envoy/out/dispatch-e2e-broker, which run-broker.sh serves from, making it
#              first (.github/ci-notes/dispatch-browser.md#shard-binaries says why each attempt
#              has a directory of its own).
#   dashboard  moves packages/dispatch/out/dispatch-e2e-dashboard-<attempt> whole to
#              packages/dispatch/web/dist, which run-server.sh serves, and refuses, before it moves
#              anything, a web/dist that is there already
#              (.github/ci-notes/dispatch-browser.md#dashboard-downloads).
#
# It is POSIX sh: the shard and alone jobs run their own steps with `sh -e`
# (.github/ci-notes/dispatch-browser.md#the-shard-jobs-shell-rule-its-measured-steps-and-its-budget).
#
# Run from the repository's root:
#   .github/scripts/dispatch-browser-place-artifact.sh <artifact> <first-read-outcome>
# CI runs it in dispatch-browser.yaml at the step "Place the binaries of the attempt that completed"
# of the shard and alone jobs, and at the step "Place the dashboard of the attempt that completed" of
# each job that serves the dashboard, whose working directory is the repository's root.
set -eu

if [ "$#" -ne 2 ]; then
  echo "::error::dispatch-browser-place-artifact.sh takes the artifact, binaries or dashboard, and its" \
    "first read's outcome, and was given $# argument(s):" \
    ".github/scripts/dispatch-browser-place-artifact.sh <artifact> <first-read-outcome>"
  exit 1
fi
attempt=1
[ "$2" = success ] || attempt=2
case $1 in
  binaries)
    mkdir -p packages/envoy/out/dispatch-e2e-broker
    cp -R "packages/envoy/out/dispatch-e2e-binaries-$attempt/." packages/envoy/out/dispatch-e2e-broker/
    ;;
  dashboard)
    from=packages/dispatch/out/dispatch-e2e-dashboard-$attempt
    if [ -e packages/dispatch/web/dist ]; then
      echo "::error::packages/dispatch/web/dist exists before $from is placed there"
      exit 1
    fi
    mv "$from" packages/dispatch/web/dist
    ;;
  *)
    echo "::error::dispatch-browser-place-artifact.sh places the binaries or the dashboard, and was given '$1'"
    exit 1
    ;;
esac
