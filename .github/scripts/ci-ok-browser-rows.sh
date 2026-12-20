#!/usr/bin/env bash
# ci-ok's browser row accounting: the first step of the ci-ok job of ci.yaml. It downloads this run's
# `ci-targets` artifact, whose browser-expected.json names each browser target the `targets` job
# selected with its lane and shard or its project, and every `bazel-bep-test-browser-<leg>`
# artifact, the records each test-browser leg uploaded, and hands both to the reader,
# packages/dispatch/e2e/tools/dispatch-browser-target-rows.ts. The reader maps each expected label
# to its record and fails by name on an expected label with no record, a label with more than one,
# a record of a label nobody expected, or a missing blob or row list a target owes, then holds each
# lane's rows to legRowFaults. Its exit status is this script's.
#
# Only the test-browser legs' artifacts are handed on: every record in them must be an expected
# label, so a leg of another job would read as unexpected records. Before the reader runs, the
# script holds browser-expected.json's labels to the test-browser legs' label lists in the same
# artifact's selection.json, the lists the legs ran: a selected browser target that
# browser-expected.json left out would otherwise be owed no record, and its rows would be read by
# nobody. A selection.json of another run fails too.
#
# Its inputs, from the step's env:
#   GH_TOKEN, GITHUB_REPOSITORY, GITHUB_RUN_ID   as Actions sets them; the job needs actions: read.
#   RUNNER_TEMP                                  where the downloads go (browser-rows/ under it).
#   JOB_TIMEOUT_MINUTES                          for gh-read.sh's wait, as the job's env sets it.
#   BUN                                          optional: the bun to run the reader with (bun).
# It runs from the checkout's root, whatever the working directory.
#
# Its test is ci-ok-browser-rows.test.sh beside it.
. "$(dirname "${BASH_SOURCE[0]}")/ci-log-command.sh" || exit "$?"
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
root=$(cd "$script_dir/../.." && pwd)
# shellcheck source=.github/scripts/gh-read.sh
source "$script_dir/gh-read.sh"
# shellcheck source=.github/scripts/ci-log-guard.sh
source "$script_dir/ci-log-guard.sh"

fail() {
  { printf '%s' "ci-ok browser rows: $1" | ci_log_command error || exit "$?"; }
  if [ -n "${GITHUB_STEP_SUMMARY:-}" ]; then echo "ci-ok browser rows: $1" >> "$GITHUB_STEP_SUMMARY"; fi
  exit 1
}

for input in GH_TOKEN GITHUB_REPOSITORY GITHUB_RUN_ID RUNNER_TEMP; do
  [ -n "${!input:-}" ] || fail "it needs $input in its environment"
done

work="$RUNNER_TEMP/browser-rows"
rm -rf "$work"
mkdir -p "$work/records"

# download <artifact> <directory>: one artifact of this run into a directory of its own, emptied
# first, so a retry of gh_read's ladder never finds the files an attempt before it left.
download() {
  rm -rf "$2"
  mkdir -p "$2"
  gh run download "$GITHUB_RUN_ID" --repo "$GITHUB_REPOSITORY" --name "$1" --dir "$2"
}

# To stderr: gh_read puts gh's output inside a stop-commands block only where stdout is stderr.
gh_read download ci-targets "$work/targets" >&2 ||
  fail "the ci-targets artifact of run $GITHUB_RUN_ID could not be downloaded"
expected="$work/targets/browser-expected.json"
selection="$work/targets/selection.json"
[ -f "$expected" ] || fail "the ci-targets artifact holds no browser-expected.json"
[ -f "$selection" ] || fail "the ci-targets artifact holds no selection.json"

if ! selected=$(jq -r --arg run "$GITHUB_RUN_ID" '
  if (.run_id | tostring) != $run then error("selection.json names run \(.run_id), not run \($run)")
  elif .complete != true then error("selection.json does not say its selection is complete")
  else [.legs["test-browser"] // {} | .[] | .labels // [] | .[]] | sort | .[] end' "$selection" 2> "$work/jq.err"); then
  fail "$(tail -n 1 "$work/jq.err" | ci_log_first_line)"
fi
if ! listed=$(jq -r '[.targets[] | .label] | sort | .[]' "$expected" 2> "$work/jq.err"); then
  fail "browser-expected.json is not a list of targets: $(tail -n 1 "$work/jq.err" | ci_log_first_line)"
fi
if [ "$selected" != "$listed" ]; then
  missing=$(comm -23 <(printf '%s\n' "$selected" | sed '/^$/d') <(printf '%s\n' "$listed" | sed '/^$/d') | paste -sd ' ' -)
  extra=$(comm -13 <(printf '%s\n' "$selected" | sed '/^$/d') <(printf '%s\n' "$listed" | sed '/^$/d') | paste -sd ' ' -)
  fail "browser-expected.json and the test-browser legs of selection.json name different targets (selected, not expected: $(ci_log_first_line <<< "${missing:-none}"); expected, not selected: $(ci_log_first_line <<< "${extra:-none}"))"
fi

names=$(gh_read gh api --paginate "repos/$GITHUB_REPOSITORY/actions/runs/$GITHUB_RUN_ID/artifacts?per_page=100" \
  --jq '.artifacts[] | select(.expired | not) | .name') ||
  fail "the artifacts of run $GITHUB_RUN_ID could not be listed"
count=0
while IFS= read -r name; do
  [[ $name == bazel-bep-test-browser-* ]] || continue
  gh_read download "$name" "$work/records/$name" >&2 ||
    fail "the artifact $(ci_log_first_line <<< "$name") of run $GITHUB_RUN_ID could not be downloaded"
  count=$((count + 1))
done <<< "$names"
echo "ci-ok browser rows: $(printf '%s\n' "$listed" | sed '/^$/d' | wc -l | tr -d ' ') expected targets, $count test-browser leg artifacts"

cd "$root"
exec "${BUN:-bun}" packages/dispatch/e2e/tools/dispatch-browser-target-rows.ts --expected "$expected" --records "$work/records"
