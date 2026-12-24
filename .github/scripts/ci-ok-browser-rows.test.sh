#!/usr/bin/env bash
# Tests for ci-ok-browser-rows.sh, ci-ok's browser row accounting step. Each case writes the
# run's artifacts as directories, and runs the real script with a stand-in `gh` first on PATH,
# which lists them and downloads one by name, and a stand-in reader (BUN), which records the
# arguments it was called with and the artifact directories it was handed, and exits as the case
# asks.
#
# The cases: the reader gets browser-expected.json and the test-browser legs' artifacts and no
# other leg's; its failure is the step's; a browser-expected.json that leaves out a target the
# test-browser legs selected, or names one they did not, fails before the reader runs, naming the
# label; so do a selection.json of another run and a ci-targets artifact with no
# browser-expected.json; and a run whose browser legs selected nothing hands the reader an empty
# records directory.
#
# Run from anywhere: .github/scripts/ci-ok-browser-rows.test.sh
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

mkdir "$work/bin"
cat > "$work/bin/gh" <<GH
#!/usr/bin/env bash
set -euo pipefail
echo "\$*" >> "$work/calls"
case "\$*" in
  "api --paginate repos/o/r/actions/runs/41/artifacts?per_page=100 "*)
    find "$work/artifacts" -mindepth 1 -maxdepth 1 -type d -printf '%f\n' | sort ;;
  "run download 41 --repo o/r --name "*)
    name=\$7
    dir=\$9
    [ -d "$work/artifacts/\$name" ] || { echo "no artifact \$name" >&2; exit 1; }
    cp -R "$work/artifacts/\$name/." "\$dir/" ;;
  *) echo "unexpected gh \$*" >&2; exit 2 ;;
esac
GH
chmod +x "$work/bin/gh"

cat > "$work/reader" <<READER
#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "\$@" > "$work/reader-args"
records=\$5
find "\$records" -mindepth 1 -maxdepth 1 -type d -printf '%f\n' | sort > "$work/reader-records"
exit "\${READER_STATUS:-0}"
READER
chmod +x "$work/reader"

# targets <selection run id> <browser labels JSON array> <expected labels JSON array> [no-expected]:
# a fresh set of artifacts: ci-targets, one arm64 leg and two browser legs.
targets() {
  rm -rf "$work/artifacts" "$work/calls" "$work/reader-args" "$work/reader-records" "$work/runner"
  mkdir -p "$work/artifacts/ci-targets" "$work/runner"
  jq -n --arg run "$1" --argjson browser "$2" '{run_id: $run, run_attempt: "1", head_sha: "abc", route: "pull_request", complete: true,
    legs: {"test-arm64": {"1": {labels: ["//a:arm_test"]}}, "test-browser": {"1": {labels: $browser[0:1]}, "2": {labels: $browser[1:]}}}}' \
    > "$work/artifacts/ci-targets/selection.json"
  if [ "${4:-}" != no-expected ]; then
    jq -n --argjson labels "$3" '{targets: [$labels[] | {label: ., lane: "full", shard: 1}]}' > "$work/artifacts/ci-targets/browser-expected.json"
  fi
  mkdir -p "$work/artifacts/bazel-bep-test-arm64-1/ordinary"
  echo '{"id":{"label":"//a:arm_test"}}' > "$work/artifacts/bazel-bep-test-arm64-1/ordinary/test-results.jsonl"
  for leg in 1 2; do
    mkdir -p "$work/artifacts/bazel-bep-test-browser-$leg/ordinary"
    : > "$work/artifacts/bazel-bep-test-browser-$leg/ordinary/test-results.jsonl"
  done
}

# rows [Bun]: runs the script for run 41; sets out and status.
rows() {
  set +e
  out=$(PATH="$work/bin:$PATH" GH_TOKEN=t GITHUB_REPOSITORY=o/r GITHUB_RUN_ID=41 GH_RETRY_SECONDS=0 \
    RUNNER_TEMP="$work/runner" BUN="${1:-$work/reader}" "$script_dir/ci-ok-browser-rows.sh" 2>&1)
  status=$?
  set -e
}

reader_ran() { [ -e "$work/reader-args" ] && echo true || echo false; }

echo "case: the reader gets browser-expected.json and the browser legs' artifacts alone"
targets 41 '["//p:e2e_full_shard_1", "//p:e2e_full_shard_2"]' '["//p:e2e_full_shard_2", "//p:e2e_full_shard_1"]'
rows
check "exits 0" "$(is "$status" 0)"
check "runs the reader on the step-1 reader's file" \
  "$(is "$(sed -n 1p "$work/reader-args")" packages/dispatch/e2e/tools/dispatch-browser-target-rows.ts)"
check "hands it browser-expected.json" \
  "$(is "$(sed -n 2,3p "$work/reader-args" | paste -sd ' ' -)" "--expected $work/runner/browser-rows/targets/browser-expected.json")"
check "hands it the records directory" \
  "$(is "$(sed -n 4,5p "$work/reader-args" | paste -sd ' ' -)" "--records $work/runner/browser-rows/records")"
check "whose artifacts are the two browser legs' and no other" \
  "$(is "$(paste -sd ' ' - < "$work/reader-records")" "bazel-bep-test-browser-1 bazel-bep-test-browser-2")"
check "downloads no other leg's artifact" "$(is "$(grep -c 'bazel-bep-test-arm64' "$work/calls" || true)" 0)"

echo "case: the reader's failure is the step's"
targets 41 '["//p:e2e_full_shard_1", "//p:e2e_full_shard_2"]' '["//p:e2e_full_shard_1", "//p:e2e_full_shard_2"]'
set +e
out=$(PATH="$work/bin:$PATH" GH_TOKEN=t GITHUB_REPOSITORY=o/r GITHUB_RUN_ID=41 GH_RETRY_SECONDS=0 \
  RUNNER_TEMP="$work/runner" BUN="$work/reader" READER_STATUS=1 "$script_dir/ci-ok-browser-rows.sh" 2>&1)
status=$?
set -e
check "exits 1" "$(is "$status" 1)"
check "after the reader ran" "$(reader_ran)"

echo "case: refused: browser-expected.json leaves out a selected browser target"
targets 41 '["//p:e2e_full_shard_1", "//p:e2e_full_shard_2"]' '["//p:e2e_full_shard_1"]'
rows
check "exits 1" "$(is "$status" 1)"
check "names the label" "$(contains "$out" 'selected, not expected: //p:e2e_full_shard_2; expected, not selected: none')"
check "runs no reader" "$(is "$(reader_ran)" false)"

echo "case: refused: browser-expected.json names a target no browser leg selected"
targets 41 '["//p:e2e_full_shard_1"]' '["//p:e2e_full_shard_1", "//p:e2e_chromium_bus"]'
rows
check "exits 1" "$(is "$status" 1)"
check "names the label" "$(contains "$out" 'expected, not selected: //p:e2e_chromium_bus')"
check "runs no reader" "$(is "$(reader_ran)" false)"

echo "case: refused: the selection is another run's"
targets 40 '["//p:e2e_full_shard_1"]' '["//p:e2e_full_shard_1"]'
rows
check "exits 1" "$(is "$status" 1)"
check "names both runs" "$(contains "$out" 'selection.json names run 40, not run 41')"
check "runs no reader" "$(is "$(reader_ran)" false)"

echo "case: refused: ci-targets holds no browser-expected.json"
targets 41 '["//p:e2e_full_shard_1"]' '[]' no-expected
rows
check "exits 1" "$(is "$status" 1)"
check "says so" "$(contains "$out" 'the ci-targets artifact holds no browser-expected.json')"
check "runs no reader" "$(is "$(reader_ran)" false)"

echo "case: browser legs that selected nothing hand the reader empty records"
targets 41 '[]' '[]'
rm -rf "$work/artifacts"/bazel-bep-test-browser-*
rows
check "exits 0" "$(is "$status" 0)"
check "runs the reader" "$(reader_ran)"
check "with no artifact directory" "$(is "$(wc -l < "$work/reader-records" | tr -d ' ')" 0)"

echo "case: the real reader accepts the browser leg's recovered artifacts"
targets 41 '[]' '[]'
bash "$script_dir/ci-leg.test.sh" --browser-cache-artifacts "$work/artifacts"
jq '.run_id = "41"' "$work/artifacts/ci-targets/selection.json" > "$work/selection.json"
mv "$work/selection.json" "$work/artifacts/ci-targets/selection.json"
rows "$(command -v bun)"
printf '%s\n' "$out"
check "the real reader exits 0" "$(is "$status" 0)"
check "the reader accounts for both targets" "$(contains "$out" 'the 2 browser targets each left one record')"

summary "ci-ok-browser-rows.sh"
