#!/usr/bin/env bash
# The browser targets of one configuration of .github/ci/configurations.json, run with that
# configuration's flags, and their test logs kept: what each leg job of
# .github/workflows/dispatch-browser.yaml runs for the nightly, as ci.yaml's shard and browser jobs
# run the same targets with the same flags through `bazel-shards run`.
#
#   .github/scripts/dispatch-browser-run-legs.sh <configuration> <kept> [<label>...]
#
# <configuration> is the configuration's name; the labels are the targets to run, and with none,
# the configuration's own patterns. <kept> is the directory each //packages/dispatch target's
# testlogs directory is copied into, under the target's name, after the run, whether it passed or
# failed: its test.log, test.xml and test.outputs/, where its leg wrote its blob and JSON reports.
# The job uploads <kept> as <job>-kept-<leg>-<attempt>, which the merge job hands to
# //packages/dispatch:e2e_report_merge. It ends with the status of `bazel test`.
#
# Run from the repository root, with Bazel set up: .github/actions/setup-bazel, as the job runs it.
set -euo pipefail

[ "$#" -ge 2 ] || {
  echo "::error::dispatch-browser-run-legs.sh takes a configuration's name, the directory to keep" \
    "the test logs in and the targets: .github/scripts/dispatch-browser-run-legs.sh <configuration>" \
    "<kept> [<label>...]. It was given: $*" >&2
  exit 2
}
configuration=$1
kept=$2
shift 2
configurations=.github/ci/configurations.json
jq -e --arg name "$configuration" 'any(.configurations[]; .name == $name)' "$configurations" > /dev/null || {
  echo "::error::$configurations has no configuration $configuration" >&2
  exit 2
}
text=$(jq -r --arg name "$configuration" '.configurations[] | select(.name == $name) | .flags[]' "$configurations")
flags=()
[ -z "$text" ] || mapfile -t flags <<< "$text"
labels=("$@")
if [ "${#labels[@]}" -eq 0 ]; then
  text=$(jq -r --arg name "$configuration" '[.configurations[] | select(.name == $name) | .pattern_sets[].patterns[]] | unique | .[]' "$configurations")
  [ -z "$text" ] || mapfile -t labels <<< "$text"
fi

status=0
bazel test --config=ci "${flags[@]}" --nozip_undeclared_test_outputs -- "${labels[@]}" || status=$?
testlogs=$(bazel info --config=ci bazel-testlogs)
mkdir -p "$kept"
for label in "${labels[@]}"; do
  case $label in
    //packages/dispatch:*) ;;
    *) continue ;;
  esac
  logs=$testlogs/packages/dispatch/${label#//packages/dispatch:}
  [ ! -d "$logs" ] || cp -RL "$logs" "$kept/"
done
exit "$status"
