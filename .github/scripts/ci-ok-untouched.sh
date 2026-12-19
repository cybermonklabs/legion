#!/usr/bin/env bash
# ci-ok-untouched.sh: merge-bot-check untouched over ci-ok's own run
# (.github/actions/untouched-failures). It writes verdict=pass|fail|unknown to $GITHUB_OUTPUT and
# exits 0 whatever it finds: an error here is unknown, and ci-ok-judge.sh admits a failed test job
# only on pass.
#
# Env beside what Actions sets (the job needs actions: read): CHECK_RUN_ID, ci-ok's own
# job.check_run_id; STAGING, true on the merge bot's staging push; JOB_TIMEOUT_MINUTES, for
# gh-read.sh; MERGE_BOT_CHECK, optional, the command that runs merge-bot-check.
set -uo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
cd "$script_dir/../.." || exit 1
# shellcheck source=.github/scripts/gh-read.sh
source "$script_dir/gh-read.sh"
# shellcheck source=.github/scripts/ci-log-guard.sh
source "$script_dir/ci-log-guard.sh"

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
# To stderr: gh_read puts gh's output inside a stop-commands block only where stdout is stderr.
if ! gh_read download >&2; then
  note "ci-ok untouched: UNKNOWN: the ci-targets artifact of run $GITHUB_RUN_ID could not be downloaded"
  finish
fi
base=$(cat "$work/targets/base.txt" 2> /dev/null || true)
if ! [[ $base =~ ^[0-9a-f]{40}$ ]]; then
  ci_log_guard note "ci-ok untouched: UNKNOWN: ci-targets' base.txt holds \"$base\", not a commit id"
  finish
fi
if ! git cat-file -e "$base^{commit}" 2> /dev/null && ! ci_log_guard git fetch --no-tags --depth=1 origin "$base"; then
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
# merge-bot-check's lines carry GitHub's and Bazel's text, so the log's copy sits inside a block.
ci_log_guard cat "$work/output.txt"
if [ -n "${GITHUB_STEP_SUMMARY:-}" ]; then
  cat "$work/output.txt" >> "$GITHUB_STEP_SUMMARY"
  # The closing fence needs a line of its own, and merge-bot-check's last line may have no line feed.
  [ -z "$(tail -c 1 "$work/output.txt")" ] || echo >> "$GITHUB_STEP_SUMMARY"
fi
note '```'
finish
