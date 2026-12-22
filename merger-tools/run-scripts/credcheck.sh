set -uo pipefail
# INFRA-7125: the two credential-check tests of dispatch/api whose loops wait for each socket check
# to return, each on the api_test shard target that holds it (bazel/go/defs.bzl deals the tests
# over api_test and api_test_shard_<n>), with bazel test --config=ci filtered to the test. A
# filtered shard can fail its database-skip check on the expected skips it did not run, so the
# verdict is each test's case in test.xml.
out=/work/results
tools=/work/bazel-tools
mkdir -p "$out" "$tools" /work/ctl
head=$(git rev-parse HEAD)
echo "candidate $head" | tee "$out/identity.txt"
curl -fsSL --retry 3 --max-time 120 https://github.com/bazelbuild/bazelisk/releases/download/v1.31.0/bazelisk-linux-amd64 -o "$tools/bazel"
echo "37c6c243a5a0d2cb6a16a74012c108c47ae9eb5c0455251881e66e7f393a4ce1  $tools/bazel" | sha256sum -c
chmod 0755 "$tools/bazel"
export PATH="$tools:$PATH" BAZELISK_HOME=/work/cache/bazelisk BAZELISK_VERIFY_SHA256=bc4b5efbaf8b1d85913fb0e6873e40e4d9b33244d30cbbbbcd1b7835d940f8fa
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts
testlogs=$(bazel info bazel-testlogs)
status=0
run() {
  id=$1
  label=$2
  filter=$3
  dir="$out/$id"
  mkdir -p "$dir/testlogs"
  git status --porcelain | tee "$dir/tree.txt"
  code=0
  bazel test --config=ci --nocache_test_results "--build_metadata=COMMIT_SHA=$head" "--test_filter=$filter" \
    "--build_event_json_file=$dir/bep.json" --nobuild_event_json_file_path_conversion "$label" >"$dir/bazel.log" 2>&1 || code=$?
  echo "$id $code" | tee -a "$out/exits.txt"
  cp -R "$testlogs/packages/envoy/internal/dispatch/api/." "$dir/testlogs/" 2>/dev/null || echo "no testlogs for $id" | tee -a "$dir/missing.txt"
}
run shard1 //packages/envoy/internal/dispatch/api:api_test '^TestASocketCheckJoinedToARateLimitedRequestGetsTheBrokersAnswer$'
run shard5 //packages/envoy/internal/dispatch/api:api_test_shard_5 '^TestABrokerTokensLiveSocketCheckIsBoundedAfterItsKeptAnswerEnds$'
[[ $code == 0 ]] || status=1
git checkout -- . && git clean -fdq -- packages
[[ -z $(git status --porcelain --untracked-files=no) ]] || { echo "tree not clean after the control" | tee -a "$out/exits.txt"; status=1; }
bazel shutdown
exit "$status"
