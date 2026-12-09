#!/usr/bin/env bash
# Runs inside a builds Job only, from packages/dispatch after lockfile installation.
set -uo pipefail
OUT=/work/results
mkdir -p "$OUT" /work/probe
: "${FOUNDATION_RESULT_BUCKET:?Set FOUNDATION_RESULT_BUCKET}"
: "${FOUNDATION_RESULT_PREFIX:?Set FOUNDATION_RESULT_PREFIX}"
PREFIX="${FOUNDATION_RESULT_PREFIX%/}/$COMMIT/$POD_NAME"
HERE=web/foundation-probe
failed=0
run() {
  local name=$1
  shift
  printf 'FOUNDATION_STEP %s START %s\n' "$name" "$(date -u +%FT%TZ)"
  "$@" 2>&1 | tee "$OUT/$name.log"
  local status=${PIPESTATUS[0]}
  printf 'FOUNDATION_STEP %s EXIT %s %s\n' "$name" "$status" "$(date -u +%FT%TZ)"
  node "$HERE/upload.mjs" "$OUT/$name.log" "$PREFIX/$name.log" || return 1
  return "$status"
}
run census bun "$HERE/census.ts" "$OUT/census.json" || exit 1
node "$HERE/upload.mjs" "$OUT/census.json" "$PREFIX/census.json" || exit 1
for variant in today radix base-ui react-aria mantine; do
  if run "build-$variant" env VITE_FOUNDATION="$variant" DISPATCH_BUILD="$COMMIT" bun run build:web --manifest; then
    run "assets-$variant" bun run check:asset-sizes || failed=1
    if run "measure-$variant" bun "$HERE/measure.ts" web/dist "$variant" "$OUT/$variant.json"; then
      node "$HERE/upload.mjs" "$OUT/$variant.json" "$PREFIX/$variant.json" || exit 1
      cp web/dist/.vite/manifest.json "$OUT/$variant.manifest.json"
      node "$HERE/upload.mjs" "$OUT/$variant.manifest.json" "$PREFIX/$variant.manifest.json" || exit 1
    else
      failed=1
    fi
  else
    failed=1
  fi
  if run "probe-build-$variant" env VITE_FOUNDATION="$variant" FOUNDATION_PROBE_OUT="/work/probe/$variant" bunx vite build --config "$HERE/vite.config.ts"; then
    run "probe-$variant" node "$HERE/probe.mjs" "/work/probe/$variant" "$OUT/$variant.probe.json" "$variant" || failed=1
    if [ -s "$OUT/$variant.probe.json" ]; then
      node "$HERE/upload.mjs" "$OUT/$variant.probe.json" "$PREFIX/$variant.probe.json" || exit 1
    fi
  else
    failed=1
  fi
  du -sh /work
  df -h /work
  printf 'FOUNDATION_RESOURCE memory.peak='; cat /sys/fs/cgroup/memory.peak || true
  printf 'FOUNDATION_RESOURCE cpu.stat='; cat /sys/fs/cgroup/cpu.stat || true
done
run aggregate bun "$HERE/summary.ts" "$OUT" "$PREFIX" "$failed" || exit 1
node "$HERE/upload.mjs" "$OUT/measurement.json" "$PREFIX/measurement.json" || exit 1
printf 'FOUNDATION_EXIT status=%s\n' "$failed"
exit "$failed"
