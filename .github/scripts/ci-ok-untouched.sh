#!/usr/bin/env bash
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
depth=()
[ "$(git rev-parse --is-shallow-repository 2> /dev/null)" != true ] || depth=(--depth=1)
if ! git cat-file -e "$base^{commit}" 2> /dev/null && ! git fetch --no-tags "${depth[@]}" origin "$base"; then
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
