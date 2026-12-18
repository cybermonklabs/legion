#!/usr/bin/env bash
# The planted-defect proof of the search oracle, in a builds Job at the checked-out commit (main's
# head; this script comes from the measurement branch through legion-remote-test.sh --second-ref).
# It negates the status test of search_bm25.go, runs TestSearchAnswersMainsRowsOrderTotalAndReachable
# uncached, then puts the file back and runs it again as the control. The run pattern is the
# anchored alternation the target's database-skips check reads. Never merged.
#
# Usage: bash "$RT_SECOND_ROOT/measure/plant.sh" <out dir>
#   Exits 0 when the planted run fails and the control passes.
set -euo pipefail

out=$1
bin=/work/measure-bin
mkdir -p "$bin" "$out"
curl -fsSL --retry 3 -o "$bin/bazel" \
  https://github.com/bazelbuild/bazelisk/releases/download/v1.31.0/bazelisk-linux-amd64
echo "37c6c243a5a0d2cb6a16a74012c108c47ae9eb5c0455251881e66e7f393a4ce1  $bin/bazel" | sha256sum -c -
chmod 755 "$bin/bazel"
export PATH="$bin:$PATH"
bazel=(bazel --output_user_root=/work/bazel-root)
target=//packages/envoy/internal/dispatch/api:api_group2_test
file=packages/envoy/internal/dispatch/api/search_bm25.go
echo "commit $(git rev-parse HEAD)" | tee "$out/plant.txt"

python3 - "$file" << 'PY'
import sys
path = sys.argv[1]
source = open(path).read()
old = "s.issue_key and i.status = $"
assert source.count(old) == 1, f"{old!r} occurs {source.count(old)} times"
open(path, "w").write(source.replace(old, "s.issue_key and i.status <> $"))
PY
git diff -- "$file" > "$out/plant.patch"
echo "patch $(sha256sum "$out/plant.patch" | cut -d' ' -f1)" | tee -a "$out/plant.txt"

# run <name>: the one test, uncached, its exit and test log kept as <name>.*.
run() {
  local status=0
  "${bazel[@]}" test --config=ci --nocache_test_results --nozip_undeclared_test_outputs \
    --test_arg='-test.run=^(TestSearchAnswersMainsRowsOrderTotalAndReachable)$' "$target" > "$out/$1.bazel.log" 2>&1 || status=$?
  cp "$("${bazel[@]}" info --config=ci bazel-testlogs)/packages/envoy/internal/dispatch/api/api_group2_test/test.log" "$out/$1.test.log"
  echo "$1 bazel exit $status; failed leaves $(grep -c -- '--- FAIL: TestSearchAnswersMainsRowsOrderTotalAndReachable/[^/]*/' "$out/$1.test.log" || true)" | tee -a "$out/plant.txt"
  return "$status"
}

planted=0
run planted || planted=$?
git checkout -- "$file"
control=0
run control || control=$?
[ "$planted" -ne 0 ] && [ "$control" -eq 0 ]
