#!/usr/bin/env bash
# usage: readiness-case.sh <checkout> <smoke-binary> <image> <out-dir> <min-seconds> <max-seconds> <limit> [<pattern>]
# Runs TestSmoke against an image whose listener never becomes ready, and holds the time it takes to give up.
# The case must fail, at the readiness wait, after at least <min-seconds> and at most <max-seconds>.
set -Eeuo pipefail
src=$1 binary=$2 image=$3 out=$4 min=$5 max=$6 limit=$7 pattern=${8:-}
mkdir -p "$out"
started=$(date +%s%3N) status=0
(cd "$src/packages/envoy/internal/smoke" && env -u HTTP_PROXY -u http_proxy -u TEST_SRCDIR TESTCONTAINERS_RYUK_DISABLED=true ENVOY_SMOKE_IMAGE="$image" \
  "$binary" -test.v -test.count=1 -test.timeout="$limit" -test.run='^TestSmoke$') >"$out/test.log" 2>&1 || status=$?
took=$(( ($(date +%s%3N) - started) / 1000 ))
printf 'image=%s exit=%s seconds=%s want=%s..%s limit=%s\n' "$image" "$status" "$took" "$min" "$max" "$limit" | tee "$out/result.txt"
grep -E '^ *[a-z_]+_test\.go:[0-9]+:|^panic: test timed out' "$out/test.log" | cut -c1-400 | head -n 4 || :
grep -qE '^=== RUN +TestSmoke$' "$out/test.log" || { echo 'FAIL TestSmoke did not run'; exit 1; }
[ "$status" != 0 ] || { echo 'FAIL TestSmoke passed against a listener that never becomes ready'; exit 1; }
! grep -qE '^=== RUN +TestSmoke/' "$out/test.log" || { echo 'FAIL the readiness wait let TestSmoke go on'; exit 1; }
grep -qE 'gave up waiting for the listener at|_test\.go:[0-9]+: .*(the listener at|listener container|start listener|healthz)' "$out/test.log" || { echo 'FAIL it did not fail at the readiness wait, so this shows nothing'; exit 1; }
! grep -qE '^panic: test timed out' "$out/test.log" || { echo 'FAIL the test binary ran out of time, not the readiness wait'; exit 1; }
[ "$took" -ge "$min" ] && [ "$took" -le "$max" ] || { echo "FAIL it gave up after $took s, not within $min to $max s"; exit 1; }
[ -z "$pattern" ] || grep -qiE "$pattern" "$out/test.log" || { echo "FAIL its output does not say: $pattern"; exit 1; }
echo PASS
