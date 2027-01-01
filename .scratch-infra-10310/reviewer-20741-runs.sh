#!/usr/bin/env bash
# Scratch only (INFRA-10310): Reviewer19552's probes of cybermonklabs/legion#20741 at e06177dc.
# Phase probe: TestReviewer20741Probe5 (its last line fails on purpose; want exit 3, every case MATCH).
# Phase census: TestReviewer20741Census on this repository's daemon source (want exit 0).
# Predictions are in the header comments of reviewer_probe5_test.go, written before this run.
set -uo pipefail
pkg=packages/daemon/cmd/migration-rollback-check
unit=//$pkg:migration-rollback-check_test
bindir=$RUNNER_TEMP/scratch-bin
mkdir -p "$bindir"
# shellcheck source=/dev/null
source .github/scripts/ci-tools.sh
ci_tools_fetch bazel "$bindir/bazel" || exit 70
chmod 755 "$bindir/bazel"
export PATH=$bindir:$PATH
echo "SCRATCH head=$(git rev-parse HEAD) parent=$(git rev-parse HEAD^1)"
awk '/Predictions/,/^func/' "$pkg/reviewer_probe5_test.go" | sed 's/^/PREDICTION /'
echo "PHASE probe begin $(date -u +%FT%TZ)"
bazel test --config=ci --nocache_test_results --test_output=all "--test_filter=^TestReviewer20741Probe5\$" "$unit" 2>&1 | tee "$RUNNER_TEMP/probe.log"
status_probe=${PIPESTATUS[0]}
echo "PHASE probe end $(date -u +%FT%TZ) exit=$status_probe"
echo "PHASE census begin $(date -u +%FT%TZ)"
bazel test --config=ci --nocache_test_results --test_output=all "--test_filter=^TestReviewer20741Census\$" "--test_env=SCRATCH_REPO=$PWD" "$unit" 2>&1 | tee "$RUNNER_TEMP/census.log"
status_census=${PIPESTATUS[0]}
echo "PHASE census end $(date -u +%FT%TZ) exit=$status_census"
matched=$(grep -c 'PROBE side=head MATCH' "$RUNNER_TEMP/probe.log")
mismatched=$(grep -c 'PROBE side=head MISMATCH' "$RUNNER_TEMP/probe.log")
echo "VERDICT probe=$status_probe census=$status_census matched=$matched mismatched=$mismatched (want probe=3 census=0 matched=36 mismatched=0)"
[[ $status_probe == 3 && $status_census == 0 ]]
