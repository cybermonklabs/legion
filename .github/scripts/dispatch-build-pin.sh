#!/usr/bin/env bash
# dispatch-build-pin.sh <NAME> [<KEY>]: prints `<KEY>=<commit>` (KEY defaults to NAME), the commit
# that ci-job-dispatch-two-builds.yaml's dispatch-two-builds job sets as NAME in its env, and refuses
# a value that is not a full commit sha. ci-caches.yaml's dispatch-builds appends the line to
# $GITHUB_OUTPUT or $GITHUB_ENV, so the key it fills holds the commit that job restores. `set -e` is
# the shell GitHub ran the two inline bodies in; the error goes to stderr, since stdout is the line.
set -e

name=$1
key=${2:-$1}
workflow=.github/workflows/ci-job-dispatch-two-builds.yaml
commit=$(yq -r ".jobs[\"dispatch-two-builds\"].env.$name" "$workflow")
if ! [[ $commit =~ ^[0-9a-f]{40}$ ]]; then
  echo "::error::$workflow's dispatch-two-builds job sets $name to '$commit', not a full commit sha" >&2
  exit 1
fi
echo "$key=$commit"
