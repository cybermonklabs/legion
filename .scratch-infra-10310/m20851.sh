#!/usr/bin/env bash
# Scratch only (INFRA-10310). legion #20851's merge of main bfcd6182, 75c8aae0: the rollback check's
# own tests with cgo (the Bazel go_test; without cgo the package has no test files) and the daemon's
# vets that CI requires (.github/scripts/ci-required.py:32). Nothing more.
set -uo pipefail
if [[ -z ${M20851_COPY:-} ]]; then
  copy=$RUNNER_TEMP/m20851
  mkdir -p "$copy"
  cp .scratch-infra-10310/m20851.sh "$copy/"
  M20851_COPY=$copy exec bash "$copy/m20851.sh" "$@"
fi
unit=//packages/daemon/cmd/migration-rollback-check:migration-rollback-check_test
vets=(//packages/daemon:go_vet_darwin //packages/daemon:go_vet_darwin_tag_sets //packages/daemon:go_vet_e2e)
head=75c8aae04ef7f89404472b3b82c516ed5071b534
bindir=$RUNNER_TEMP/scratch-bin
mkdir -p "$bindir"
export PATH=$bindir:$PATH
# shellcheck source=/dev/null
source .github/scripts/ci-tools.sh
ci_tools_fetch bazel "$bindir/bazel" || exit 70
chmod 755 "$bindir/bazel"
echo "SCRATCH head=$(git rev-parse HEAD) parents=$(git log -1 --format=%P)"
echo "PREDICTION m (#20851 merge $head): exit 0 for the unit test and the three vets; the unit test lists more than 0 testcases and none failed"
git checkout -q --force --detach "$head" || { echo "PHASE m: cannot check out $head"; exit 1; }
echo "PHASE m begin $(date -u +%FT%TZ) at $(git rev-parse HEAD) parents=$(git log -1 --format=%P) dirty=$(git status --porcelain --untracked-files=no | wc -l)"
bazel test --config=ci --nocache_test_results --test_output=errors "--build_metadata=COMMIT_SHA=$head" "$unit" "${vets[@]}"
status=$?
echo "PHASE m end $(date -u +%FT%TZ) exit=$status"
xml="$(bazel info bazel-testlogs 2>/dev/null)/packages/daemon/cmd/migration-rollback-check/migration-rollback-check_test/test.xml"
python3 -I - "$xml" <<'PY'
import sys, xml.etree.ElementTree as ET
try:
    root = ET.parse(sys.argv[1]).getroot()
except Exception as error:
    print(f"CASES m UNKNOWN: {sys.argv[1]}: {error}")
    raise SystemExit(0)
cases = list(root.iter("testcase"))
failed = sorted(c.get("name") for c in cases if c.find("failure") is not None or c.find("error") is not None)
print(f"CASES m {len(cases)} cases, {len(failed)} failed")
for case in failed:
    print(f"CASE m FAILED {case}")
if not cases:
    print("CASES m UNKNOWN: test.xml lists no testcase")
elif not failed:
    print(f"CASES m MATCH the prediction (0 failed of {len(cases)})")
else:
    print(f"CASES m MISMATCH: {len(failed)} failed")
PY
for target in "$unit" "${vets[@]}"; do
  rel=${target#//}
  echo "TARGET $target log $(bazel info bazel-testlogs 2>/dev/null)/${rel/://}/test.log"
done
bazel shutdown
echo "VERDICT m = $status (want 0; read the CASES line)"
[[ $status == 0 ]]
