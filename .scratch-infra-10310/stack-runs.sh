#!/usr/bin/env bash
# Scratch only (INFRA-10310, #19092 round 3): green at the stack tip and each fault at the tip, in one
# Job.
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
tip=74fa64d8944aceb00f0df5725b6ba0ae32a369f3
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
fault u3 u3.patch
fault r3 r3.patch
fault q3 q3.patch
fault q4 q4.patch
fault m5 m5.patch
fault m6 m6.patch
fault x x.patch

echo "VERDICT green=$status_green faultb=$status_faultb m1=$status_m1 m2=$status_m2 faultn=$status_faultn u3=$status_u3 r3=$status_r3 q3=$status_q3 q4=$status_q4 m5=$status_m5 m6=$status_m6 x=$status_x (want 0 3 3 3 3 3 3 3 3 3 3 3)"
[[ $status_green == 0 && $status_faultb == 3 && $status_m1 == 3 && $status_m2 == 3 && $status_faultn == 3 && $status_u3 == 3 && $status_r3 == 3 && $status_q3 == 3 && $status_q4 == 3 && $status_m5 == 3 && $status_m6 == 3 && $status_x == 3 ]]
