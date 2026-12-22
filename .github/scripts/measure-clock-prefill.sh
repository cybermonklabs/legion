#!/usr/bin/env bash
# Measurement branch only: fill a nested Bazel disk cache by building, in the pinned fixture before
# any carry, the clock packages, untouched model and every importer the native clock scenario
# builds, so a later scenario run with that disk cache recompiles only what the carry changed.
# Usage: measure-clock-prefill.sh <disk cache> <evidence dir>
set -euo pipefail
dc=$1
out=$2
mkdir -p "$dc" "$out"
work=$(mktemp -d "$RUNNER_TEMP/prefill.XXXXXX")
git init -q "$work/fixture"
git -C "$work/fixture" fetch -q --depth=1 --no-tags https://github.com/cybermonklabs/legion.git e1d913cca477f8dc94e99aa99fec09691b0d4e78
git -C "$work/fixture" checkout -q FETCH_HEAD
cd "$work/fixture"
rc=$work/policy.bazelrc
printf 'startup --output_user_root=%s\nbuild --local_resources=cpu=%s\nbuild --disk_cache=%s\ncommon --repo_env=GO_REPOSITORY_USE_HOST_MODCACHE=1\n' \
  "$work/bazel" "${CLOCK_CPU:-4}" "$dc" > "$rc"
cp "$rc" "$out/prefill.bazelrc"
old='//packages/envoy/internal/clock:all //packages/envoy/internal/clock/clocktest:all //packages/envoy/internal/testwait:all //packages/envoy/internal/logtest:all //packages/envoy/internal/dispatch/model:all'
start=$(date +%s)
bazel --bazelrc="$rc" query "kind('go_(library|test|binary) rule', rdeps(//..., set($old), 1))" > "$out/prefill-targets.txt"
query_end=$(date +%s)
status=0
# Compile every archive, external ones included, without linking: links of the importers' tests
# change with the carry's output anyway, so only compiles can hit later.
bazel --bazelrc="$rc" build --keep_going --output_groups=compilation_outputs --target_pattern_file="$out/prefill-targets.txt" \
  --build_event_json_file="$out/prefill.bep.json" || status=$?
end=$(date +%s)
bazel --bazelrc="$rc" shutdown || true
{
  echo "targets $(wc -l < "$out/prefill-targets.txt")"
  echo "query_seconds $((query_end - start))"
  echo "build_seconds $((end - query_end))"
  echo "build_exit $status"
  echo "disk_cache_bytes $(du -sb "$dc" | cut -f1)"
  echo "disk_cache_files $(find "$dc" -type f | wc -l)"
} | tee "$out/prefill-summary.txt"
chmod -R u+w "$work"
rm -rf "$work"
exit "$status"
