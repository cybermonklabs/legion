#!/usr/bin/env bash
# Scratch only (INFRA-10310). A probe on main: does a CHECK after a DO block, in an ALTER TABLE that
# classifyStatement refuses for another reason (ENABLE ROW LEVEL SECURITY), pass under a record of
# each finding that the refusal prints? The probe test is appended to rollback_test.go at main.
set -uo pipefail
if [[ -z ${GAP_COPY:-} ]]; then
  copy=$RUNNER_TEMP/gap
  mkdir -p "$copy"
  cp .scratch-infra-10310/gap.sh .scratch-infra-10310/gap-probe.go.txt "$copy/"
  GAP_COPY=$copy exec bash "$copy/gap.sh" "$@"
fi
unit=//packages/daemon/cmd/migration-rollback-check:migration-rollback-check_test
dir=packages/daemon/cmd/migration-rollback-check
base=$(git rev-parse HEAD~1)
bindir=$RUNNER_TEMP/scratch-bin
mkdir -p "$bindir"
export PATH=$bindir:$PATH
# shellcheck source=/dev/null
source .github/scripts/ci-tools.sh
ci_tools_fetch bazel "$bindir/bazel" || exit 70
chmod 755 "$bindir/bazel"
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts || exit 70
echo "SCRATCH head=$(git rev-parse HEAD) parents=$(git log -1 --format=%P)"
P=TestProbeGapACheckAfterADoBlockInAStatementRefusedForAnotherReason
echo "HYPOTHESIS (not a prediction the verdict checks): the two cases refused for another reason fail, the two controls pass"
git checkout -q --force --detach "$base" || { echo "PHASE probe: cannot check out $base"; exit 1; }
if grep -q "func $P(" "$dir/rollback_test.go"; then
  echo "PHASE probe: $P is already in $base"
  exit 1
fi
{ echo; cat "$GAP_COPY/gap-probe.go.txt"; } >> "$dir/rollback_test.go"
xml="$(bazel info bazel-testlogs 2>/dev/null)/$dir/migration-rollback-check_test/test.xml"
rm -f "$xml"
echo "PHASE probe begin $(date -u +%FT%TZ) at $(git rev-parse HEAD) dirty=$(git status --porcelain --untracked-files=no | wc -l)"
bazel test --config=ci --nocache_test_results --test_output=all "--test_filter=^$P\$" "--build_metadata=COMMIT_SHA=$base" "$unit"
status=$?
echo "PHASE probe end $(date -u +%FT%TZ) exit=$status"
python3 -I - "$xml" "$P" <<'PY'
import sys, xml.etree.ElementTree as ET
path, probe = sys.argv[1], sys.argv[2]
try:
    root = ET.parse(path).getroot()
except Exception as error:
    print(f"CASES probe UNKNOWN: {path}: {error}")
    raise SystemExit(0)
cases = [c for c in root.iter("testcase") if c.get("name", "") == probe or c.get("name", "").startswith(probe + "/")]
print(f"CASES probe ran {len(cases)} testcases of {probe} (want 5)")
if len(cases) != 5:
    print("CASES probe UNKNOWN: the probe did not run its 4 cases")
for c in cases:
    failed = c.find("failure") is not None or c.find("error") is not None
    print(f"CASE probe {'FAILED' if failed else 'PASSED'} {c.get('name')}")
PY
bazel shutdown
echo "VERDICT probe exit=$status (read the CASE lines and the PROBE lines of the test log)"
