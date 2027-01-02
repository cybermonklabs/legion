set -x
. .github/scripts/ci-tools.sh
mkdir -p /work/tmp/bin && ci_tools_fetch bazel /work/tmp/bin/bazel && chmod +x /work/tmp/bin/bazel || exit 90
export PATH=/work/tmp/bin:$PATH BAZEL=/work/tmp/bin/bazel LEGION_BASE_SHA=a81f3478b34d4d3633df8fcad93d7294aec41c52
git cat-file -e "$LEGION_BASE_SHA^{tree}" || git fetch -q --depth 1 origin "$LEGION_BASE_SHA" || git fetch -q --depth 1 https://github.com/cybermonklabs/legion "$LEGION_BASE_SHA" || exit 91
set +x
bash bazel/test-inventory.sh > /work/tmp/inv.out 2>&1; s=$?
grep -vE '^(Loading|Analyzing|INFO|\[)' /work/tmp/inv.out | tail -60
echo "INVENTORY_EXIT=$s"; exit $s
