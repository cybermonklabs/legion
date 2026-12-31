#!/usr/bin/env bash
# Scratch only (INFRA-10310, #19092 round 2): green at the stack tip, red at each test commit before
# its fix, and each fault at the tip (fault B, M1, M2, fault N), in one Job.
# The script copies itself out of the tree first, because it checks out other commits.
set -uo pipefail
if [[ -z ${STACK_RUNS_COPY:-} ]]; then
  copy=$RUNNER_TEMP/stack-runs
  mkdir -p "$copy"
  cp .scratch-infra-10310/*.sh .scratch-infra-10310/*.patch "$copy/"
  STACK_RUNS_COPY=$copy exec bash "$copy/stack-runs.sh" "$@"
fi
here=$STACK_RUNS_COPY
unit=//packages/daemon/cmd/migration-rollback-check:migration-rollback-check_test
tip=baa8a375dac6b50f9667394168b9fea68f8199d5
bindir=$RUNNER_TEMP/scratch-bin
mkdir -p "$bindir"
# shellcheck source=/dev/null
source .github/scripts/ci-tools.sh
ci_tools_fetch bazel "$bindir/bazel" || exit 70
chmod 755 "$bindir/bazel"
export PATH=$bindir:$PATH
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts || exit 70
echo "SCRATCH head=$(git rev-parse HEAD) parent=$(git rev-parse HEAD^)"

cases() {
  python3 -I - "$1" <<'PY'
import sys, xml.etree.ElementTree as ET
path = sys.argv[1]
try:
    root = ET.parse(path).getroot()
except Exception as error:
    print(f"CASES UNKNOWN: {path}: {error}")
    raise SystemExit(0)
cases = list(root.iter("testcase"))
failed = [c.get("name") for c in cases if c.find("failure") is not None or c.find("error") is not None]
print(f"CASES {len(cases)} cases, {len(failed)} failed")
for name in failed:
    print(f"CASE FAILED {name}")
PY
}

testlogs() {
  printf '%s/packages/daemon/cmd/migration-rollback-check/migration-rollback-check_test/test.xml' "$(bazel info bazel-testlogs 2>/dev/null)"
}

phase() {
  local name=$1 commit=$2
  shift 2
  git checkout -q --detach "$commit" || { echo "PHASE $name: cannot check out $commit"; exit 1; }
  echo "PHASE $name begin $(date -u +%FT%TZ) at $(git rev-parse HEAD)"
  bazel test --config=ci --nocache_test_results --test_output=errors "--build_metadata=COMMIT_SHA=$commit" "$@"
  local status=$?
  echo "PHASE $name end $(date -u +%FT%TZ) exit=$status"
  cases "$(testlogs)"
  eval "status_$name=$status"
}

phase green "$tip" "$unit" //:release_check_daemon_rollback_test //scripts:bun_test_semantic_line_breaks_guides //:gazelle_test
phase f2 195be889836923bdf1d2edaa021f7337cb87047c "$unit"
phase red_zero fd27d6abd98ea0d15b1c2eaa68545254a40e0bf3 "$unit"
phase red_quote 64c74d0b003ac3a40c98ad57d62f3b0429a1f533 "$unit"
phase red_names 76c8468b368fae44882a0736332abf4c4f0db74f "$unit"
phase red_runner 0321ee095faaf7203b79f611a6d73e8d798aeeba "$unit"

fault() {
  local name=$1 patch=$2
  git checkout -q --detach "$tip"
  git apply "$here/$patch" || { echo "PHASE $name: the patch did not apply"; exit 1; }
  echo "PHASE $name applied:"
  git diff -- packages
  echo "PHASE $name begin $(date -u +%FT%TZ)"
  bazel test --config=ci --nocache_test_results --test_output=errors "--build_metadata=COMMIT_SHA=$tip" "$unit"
  local status=$?
  echo "PHASE $name end $(date -u +%FT%TZ) exit=$status"
  cases "$(testlogs)"
  git checkout -- packages
  if git diff --quiet -- packages; then
    echo "PHASE $name reset: the tree matches $tip"
  else
    echo "PHASE $name reset: the tree still differs"
    exit 1
  fi
  eval "status_$name=$status"
}

fault faultb faultb.patch
fault m1 m1.patch
fault m2 m2.patch
fault faultn faultn.patch

echo "VERDICT green=$status_green f2=$status_f2 red_zero=$status_red_zero red_quote=$status_red_quote red_names=$status_red_names red_runner=$status_red_runner faultb=$status_faultb m1=$status_m1 m2=$status_m2 faultn=$status_faultn (want 0 0 3 3 3 3 3 3 3 3)"
[[ $status_green == 0 && $status_f2 == 0 && $status_red_zero == 3 && $status_red_quote == 3 && $status_red_names == 3 && $status_red_runner == 3 &&
  $status_faultb == 3 && $status_m1 == 3 && $status_m2 == 3 && $status_faultn == 3 ]]
