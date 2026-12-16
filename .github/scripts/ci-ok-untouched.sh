#!/usr/bin/env bash
# ci-ok-untouched.sh: ci-ok's reading of its own run, on a merge group or the merge bot's staging
# run where a test job failed (.github/actions/untouched-failures, the step before ci-ok's verdict).
# It downloads the run's ci-targets for base.txt, fetches that commit, and runs
# `merge-bot-check untouched` over the run's attempt-1 jobs, each failed leg's failed-target file
# (bazel-failed-<check run id>) and the group's change from base.txt's commit to HEAD. It passes
# only when every failed job is a test leg whose verdict alone failed, whose file is complete, and
# whose failed targets the group's change does not reach (mergebot.FindCause), with no job
# cancelled beside them.
#
# It writes verdict=pass, fail or unknown to $GITHUB_OUTPUT, and merge-bot-check's lines, which name
# each failed target and whether the change reaches it, to the job summary. It exits 0 whatever it
# found: ci-ok-judge.sh admits failed test jobs only on pass, so an error here is unknown and
# admits nothing. The reading is kept as $RUNNER_TEMP/untouched/record.json.
#
# Its inputs, from the step's env:
#   GH_TOKEN, GITHUB_REPOSITORY, GITHUB_RUN_ID, RUNNER_TEMP, GITHUB_OUTPUT, GITHUB_STEP_SUMMARY
#                     as Actions sets them; the job needs actions: read.
#   JOB_TIMEOUT_MINUTES  for gh-read.sh's wait, as the job's env sets it.
#   CHECK_RUN_ID      ci-ok's own job.check_run_id, which merge-bot-check leaves out of the jobs.
#   STAGING           true on the merge bot's staging dispatch.
#   MERGE_BOT_CHECK   optional: the command that runs merge-bot-check (default: bazel run of
#                     packages/envoy/cmd/merge-bot-check from the checkout).
# It runs from the checkout's root, whatever the working directory.
set -uo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
cd "$script_dir/../.." || exit 1
# shellcheck source=.github/scripts/gh-read.sh
source "$script_dir/gh-read.sh"

work=$RUNNER_TEMP/untouched
rm -rf "$work"
mkdir -p "$work"
verdict=unknown

note() {
  echo "$*"
  if [ -n "${GITHUB_STEP_SUMMARY:-}" ]; then echo "$*" >> "$GITHUB_STEP_SUMMARY"; fi
}

finish() {
  echo "verdict=$verdict" >> "${GITHUB_OUTPUT:?ci-ok-untouched writes its verdict to GITHUB_OUTPUT}"
  exit 0
}

for input in GH_TOKEN GITHUB_REPOSITORY GITHUB_RUN_ID CHECK_RUN_ID; do
  [ -n "${!input:-}" ] || { note "ci-ok untouched: UNKNOWN: it needs $input in its environment"; finish; }
done

download() {
  rm -rf "$work/targets"
  mkdir -p "$work/targets"
  gh run download "$GITHUB_RUN_ID" --repo "$GITHUB_REPOSITORY" --name ci-targets --dir "$work/targets"
}
if ! gh_read download; then
  note "ci-ok untouched: UNKNOWN: the ci-targets artifact of run $GITHUB_RUN_ID could not be downloaded"
  finish
fi
base=$(cat "$work/targets/base.txt" 2> /dev/null || true)
if ! [[ $base =~ ^[0-9a-f]{40}$ ]]; then
  note "ci-ok untouched: UNKNOWN: ci-targets' base.txt holds \"$base\", not a commit id"
  finish
fi
if ! git cat-file -e "$base^{commit}" 2> /dev/null && ! git fetch --no-tags --depth=1 origin "$base"; then
  note "ci-ok untouched: UNKNOWN: the base $base could not be fetched"
  finish
fi

staging=()
[ "${STAGING:-}" != true ] || staging=(--staging)
read -r -a check <<< "${MERGE_BOT_CHECK:-bazel run --config=ci --ui_event_filters=-info --noshow_progress //packages/envoy/cmd/merge-bot-check --}"
status=0
"${check[@]}" untouched --repo "$GITHUB_REPOSITORY" --run "$GITHUB_RUN_ID" --self "$CHECK_RUN_ID" \
  --base "$base" --head HEAD "${staging[@]}" --record "$work/record.json" > "$work/output.txt" 2>&1 || status=$?
case "$status" in
  0) verdict=pass ;;
  1) verdict=fail ;;
  *) verdict=unknown ;;
esac
note "### A failure the group did not cause: $verdict"
note ""
note "merge-bot-check untouched over run $GITHUB_RUN_ID, the change from $base to $(git rev-parse HEAD), exited $status:"
note ""
note '```'
note "$(cat "$work/output.txt")"
note '```'
finish
