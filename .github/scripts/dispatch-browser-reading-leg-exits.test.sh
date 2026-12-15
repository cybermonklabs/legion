#!/usr/bin/env bash
# Exercise the per-leg report intake without a Playwright installation.
set -euo pipefail
script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
source "$script_dir/test-lib.sh"
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
mkdir -p "$work/temp/selected-blobs/blob-report" "$work/temp/selected-blobs/rows" "$work/workspace/packages/dispatch" "$work/bin"
cat > "$work/bin/bunx" <<'BUNX'
#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$4"/*.zip > "$RUNNER_TEMP/seen"
jq -s '{stats:{unexpected: (map(.stats.unexpected) | add)}}' "$4"/*.zip > "$PLAYWRIGHT_JSON_OUTPUT_NAME"
BUNX
chmod +x "$work/bin/bunx"
printf '%s\n' '[{"id":1,"name":"lane / shard (1)","conclusion":"failure","leg":"shard-1"}]' > "$work/temp/jobs.json"
printf '%s\n' '{"stats":{"unexpected":1}}' > "$work/temp/selected-blobs/blob-report/report-shard-1.zip"
: > "$work/summary"
PATH="$work/bin:$PATH" RUNNER_TEMP="$work/temp" GITHUB_WORKSPACE="$work/workspace" GITHUB_STEP_SUMMARY="$work/summary" bash "$script_dir/dispatch-browser-reading-leg-exits.sh"
check 'legacy leg reports its failed row' "$(contains "$(cat "$work/summary")" '1 failed rows')"
rm "$work/temp/selected-blobs/blob-report/report-shard-1.zip"
printf '%s\n' target-alpha-shard-1 target-beta-shard-1 > "$work/temp/selected-blobs/rows/shard-1.targets"
printf '%s\n' '{"stats":{"unexpected":2}}' > "$work/temp/selected-blobs/blob-report/report-target-alpha-shard-1.zip"
printf '%s\n' '{"stats":{"unexpected":0}}' > "$work/temp/selected-blobs/blob-report/report-target-beta-shard-1.zip"
: > "$work/summary"
PATH="$work/bin:$PATH" RUNNER_TEMP="$work/temp" GITHUB_WORKSPACE="$work/workspace" GITHUB_STEP_SUMMARY="$work/summary" bash "$script_dir/dispatch-browser-reading-leg-exits.sh"
check 'all target blobs are presented for the failed leg' "$(is "$(wc -l < "$work/temp/seen" | tr -d ' ')" 2)"
check 'target failures are counted together' "$(contains "$(cat "$work/summary")" '2 failed rows')"
rm "$work/temp/selected-blobs/blob-report/report-target-beta-shard-1.zip"
: > "$work/summary"
PATH="$work/bin:$PATH" RUNNER_TEMP="$work/temp" GITHUB_WORKSPACE="$work/workspace" GITHUB_STEP_SUMMARY="$work/summary" bash "$script_dir/dispatch-browser-reading-leg-exits.sh"
check 'a missing target blob makes the leg unknown' "$(contains "$(cat "$work/summary")" 'could not be read')"
summary 'dispatch-browser-reading-leg-exits.sh'
