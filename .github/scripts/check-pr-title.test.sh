#!/usr/bin/env bash
set -euo pipefail

repo=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=bazel/sh/test-lib.sh
source "$repo/bazel/sh/test-lib.sh"

step=$(python3 -c '
import sys
import yaml

with open(sys.argv[1]) as f:
    jobs = yaml.safe_load(f)["jobs"]
command, = (step["run"] for job in jobs.values() for step in job["steps"] if "run" in step)
print(command)
' "$repo/.github/workflows/pull-request-title.yaml")

run_title() {
  status=0
  out=$(cd "$repo" && PR_TITLE="$1" RUNNER_TEMP="$work" bash -e -c "$step" 2>&1) || status=$?
}

run_title 'fix(dispatch): keep the inbox order'
check 'a conventional title passes' "$(is "$status" 0)"

run_title 'Keep the inbox order'
check 'a title that is no conventional commit subject fails' "$(is "$status" 1)"
check 'says the title must be one' \
  "$(contains "$out" '^::error::PR title must be a conventional commit subject (type(scope): summary)')"
check 'does not print the title' "$(is "$(contains "$out" 'Keep the inbox order')" false)"

run_title 'feat!: keep the inbox order'
check 'a breaking change with no scope passes' "$(is "$status" 0)"

for marker in '[skip ci]' '[CI Skip]' '[no ci]' '[skip actions]' '[actions skip]'; do
  run_title "fix(dispatch): keep the inbox order $marker"
  check "a title holding $marker fails" "$(is "$status" 1)"
  check 'and says GitHub starts no push run of it' \
    "$(contains "$out" '^::error::PR title holds a CI skip marker')"
done

run_title 'fix(dispatch): skip ci in the inbox order'
check 'a title that names skipping without a marker passes' "$(is "$status" 0)"

run_title "fix: keep \"double quotes\", 'single quotes', and \$(touch '$work/executed') as text"
check 'a conventional title containing shell syntax passes' "$(is "$status" 0)"
check 'shell syntax creates no file' "$(test ! -e "$work/executed" && echo true || echo false)"

summary 'check-pr-title.sh'
