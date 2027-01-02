#!/usr/bin/env bash
set -euo pipefail
if [[ ! -f "$RUNNER_TEMP/bazel-bep/bep.json" ]]; then
  echo 'No test phase ran, so this step times no case.'
  exit 0
fi
script=$(git ls-tree "$LEGION_BASE_SHA" -- bazel/slow_tests.py)
if [[ -z "$script" ]]; then
  echo '::notice::The comparison base has no bazel/slow_tests.py, so this step times no case.'
  exit 0
fi
reader=$LEGION_BASE_SHA
if [[ ${GITHUB_EVENT_NAME:-} == push && ${GITHUB_REF:-} == refs/heads/main &&
      ${LEGION_BASE_KIND:-} == merged-range && $reader == 2121ea9672b281b644972373e0ce0eab79e9347c ]]; then
  reviewed=dac2230d587fde04e6ae4fd37dabafde6b841f73
  if git merge-base --is-ancestor "$reviewed" "$TESTED_SHA"; then
    reader=$reviewed
  elif (( $? != 1 )); then
    echo '::error::Could not check the ancestry of the added-shard reader.'
    exit 1
  fi
fi
git show "$reader:bazel/slow_tests.py" > "$RUNNER_TEMP/slow_tests.py"
if [[ $reader != "$LEGION_BASE_SHA" &&
      $(git hash-object "$RUNNER_TEMP/slow_tests.py") != c3d7f4e6760d78cb624de4b614f1db050414f6e7 ]]; then
  echo '::error::The added-shard reader differs from the reviewed file.'
  exit 1
fi
python3 -I "$RUNNER_TEMP/slow_tests.py" cases --bep "$RUNNER_TEMP/bazel-bep/bep.json" \
  --exceptions bazel/slow-tests.tsv "$RUNNER_TEMP/bazel-bep/test-reports" "$RUNNER_TEMP/bazel-bep/failed-tests"
