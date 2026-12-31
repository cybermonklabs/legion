#!/usr/bin/env bash
# Scratch only (INFRA-10310, #18606): green at the fix commit, then the same unit target with
# replayLostReplies's U formula missing its watched-aborted term, then a reset.
set -uo pipefail
here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
unit=//packages/daemon/cmd/migration-rollback-check:migration-rollback-check_test
bindir=$RUNNER_TEMP/scratch-bin
mkdir -p "$bindir"
# shellcheck source=/dev/null
source .github/scripts/ci-tools.sh
ci_tools_fetch bazel "$bindir/bazel" || exit 70
chmod 755 "$bindir/bazel"
export PATH=$bindir:$PATH
head=$(git rev-parse HEAD)
echo "SCRATCH head=$head parent=$(git rev-parse HEAD^)"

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
print(f"CASES {path}: {len(cases)} cases, {len(failed)} failed")
for name in failed:
    print(f"CASE FAILED {name}")
PY
}

xml=$(bazel info bazel-testlogs 2>/dev/null)/packages/daemon/cmd/migration-rollback-check/migration-rollback-check_test/test.xml

echo "PHASE green begin $(date -u +%FT%TZ)"
bazel test --config=ci --nocache_test_results --test_output=errors \
  "--build_metadata=COMMIT_SHA=$head" \
  "$unit" //:release_check_daemon_rollback_test //:gazelle_test
green=$?
echo "PHASE green end $(date -u +%FT%TZ) exit=$green"
cases "$xml"

git apply "$here/mutant.patch" || { echo "PHASE mutant: the patch did not apply"; exit 1; }
echo "PHASE mutant applied:"
git diff -- packages/daemon/cmd/migration-rollback-check/replay.go
echo "PHASE mutant begin $(date -u +%FT%TZ)"
bazel test --config=ci --nocache_test_results --test_output=errors \
  "--build_metadata=COMMIT_SHA=$head" "$unit"
mutant=$?
echo "PHASE mutant end $(date -u +%FT%TZ) exit=$mutant"
cases "$xml"

git checkout -- packages/daemon/cmd/migration-rollback-check/replay.go
if git diff --quiet -- packages; then
  echo "PHASE reset: the tree matches $head"
else
  echo "PHASE reset: the tree still differs"
  exit 1
fi

echo "VERDICT green=$green mutant=$mutant (want 0 and 3)"
[[ $green == 0 && $mutant == 3 ]]
