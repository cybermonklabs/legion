#!/usr/bin/env bash
# group-entries.sh: merge-bot-check entries over this failed merge-group run (ci.yaml's job
# group-entries, which runs once ci-ok has posted on a run where a job failed). It writes to the
# step summary, for each failed target, the entries of the group whose change reaches it and the
# earliest group ahead on the queue's chain whose run failed it, and keeps its reading as
# $RUNNER_TEMP/group-entries/record.json. It decides nothing, so it exits 0 whatever it finds; a
# reading it could not make is UNKNOWN in the summary.
#
# Env beside what Actions sets (the job needs actions: read): CHECK_RUN_ID, this job's own
# job.check_run_id; JOB_TIMEOUT_MINUTES, for gh-read.sh; MERGE_BOT_CHECK, optional, the command that
# runs merge-bot-check.
set -uo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
cd "$script_dir/../.." || exit 1
# shellcheck source=.github/scripts/gh-read.sh
source "$script_dir/gh-read.sh"

work=$RUNNER_TEMP/group-entries
rm -rf "$work"
mkdir -p "$work"

note() {
  echo "$*"
  if [ -n "${GITHUB_STEP_SUMMARY:-}" ]; then echo "$*" >> "$GITHUB_STEP_SUMMARY"; fi
}

note "### The entries behind each failed target"
note ""
for input in GH_TOKEN GITHUB_REPOSITORY GITHUB_RUN_ID CHECK_RUN_ID; do
  [ -n "${!input:-}" ] || { note "UNKNOWN: it needs $input in its environment"; exit 0; }
done

download() {
  rm -rf "$work/targets"
  mkdir -p "$work/targets"
  gh run download "$GITHUB_RUN_ID" --repo "$GITHUB_REPOSITORY" --name ci-targets --dir "$work/targets"
}
if ! gh_read download; then
  note "UNKNOWN: the ci-targets artifact of run $GITHUB_RUN_ID could not be downloaded"
  exit 0
fi
base=$(cat "$work/targets/base.txt" 2> /dev/null || true)
if ! [[ $base =~ ^[0-9a-f]{40}$ ]]; then
  note "UNKNOWN: ci-targets' base.txt holds \"$base\", not a commit id"
  exit 0
fi
# The entries are the commits from the base to the group's head, one for each pull request of the
# group. The job's step "Fetch HEAD's and main's history, without their files"
# (fetch-main-history.sh) put HEAD's whole history in the checkout before this, so they are read
# from it and nothing is fetched here: git runs with lazy fetching off, so a base off that history
# leaves the entries UNKNOWN rather than being fetched and read.
head=$(git rev-parse HEAD)
export GIT_NO_LAZY_FETCH=1
shallow=$(git rev-parse --is-shallow-repository)
if [ "$shallow" != false ]; then
  note "UNKNOWN: this checkout is shallow (git rev-parse --is-shallow-repository printed \"$shallow\"), so the entries from $base to $head cannot be read: the job's step that runs .github/scripts/fetch-main-history.sh did not run"
fi

read -r -a check <<< "${MERGE_BOT_CHECK:-bazel run --config=ci --ui_event_filters=-info --noshow_progress //packages/envoy/cmd/merge-bot-check --}"
status=0
"${check[@]}" entries --repo "$GITHUB_REPOSITORY" --run "$GITHUB_RUN_ID" --self "$CHECK_RUN_ID" \
  --base "$base" --head "$head" --record "$work/record.json" > "$work/output.txt" 2>&1 || status=$?
note "$(grep -vx 'PASS: entries' "$work/output.txt")"
if [ "$status" != 0 ]; then
  note ""
  note "merge-bot-check entries exited $status."
fi
exit 0
