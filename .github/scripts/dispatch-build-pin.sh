#!/usr/bin/env bash
# dispatch-build-pin.sh <NAME> [<KEY>]: prints `<KEY>=<commit>` (KEY defaults to NAME), the commit
# packages/envoy/scripts/dispatch-build-pins.txt pins as NAME, which the two-build targets prepare
# their earlier builds from (packages/envoy/scripts/dispatch-build-prepare.sh), and refuses a value
# that is not a full commit sha. ci-caches.yaml's dispatch-builds appends the line to
# $GITHUB_OUTPUT or $GITHUB_ENV, so the key it fills holds the commit those targets look for.
# While ci-job-dispatch-two-builds.yaml still sets NAME in its dispatch-two-builds job's env, the
# pin there must be the same commit, since that job restores the entry keyed on its own copy.
# The error goes to stderr, since stdout is the line.
set -e

name=$1
key=${2:-$1}
pins=packages/envoy/scripts/dispatch-build-pins.txt
commit=$(sed -n "s/^$name=//p" "$pins")
if ! [[ $commit =~ ^[0-9a-f]{40}$ ]]; then
  echo "::error::$pins sets $name to '$commit', not a full commit sha" >&2
  exit 1
fi
workflow=.github/workflows/ci-job-dispatch-two-builds.yaml
if [[ -f $workflow ]]; then
  theirs=$(yq -r ".jobs[\"dispatch-two-builds\"].env.$name" "$workflow")
  if [[ $theirs != "$commit" ]]; then
    echo "::error::$pins sets $name to $commit, and $workflow's dispatch-two-builds job sets it to '$theirs'. Give both the same commit." >&2
    exit 1
  fi
fi
echo "$key=$commit"
