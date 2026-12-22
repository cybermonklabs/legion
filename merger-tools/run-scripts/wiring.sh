set -uo pipefail
# INFRA-7125: Dispatch's wiring of the post-tie re-check (brokerTokenActor calling
# ciphertoken.Verifier.Recheck), tested with bazel test --config=ci of the api_test label filtered
# to TestABrokerTokenIsHeldToItsAnswersDeadlineAcrossTheSessionsTie at the candidate, then with the
# control patch (the re-check removed from brokerTokenActor) applied alone and taken back out. The
# control is caught where bazel test exits 3 (tests failed), not 1 (build failure). The candidate
# also runs the cleanup guard's label (testcleanup_test), which reads every test file of the
# guarded directories.
out=/work/results
tools=/work/bazel-tools
mkdir -p "$out" "$tools" /work/ctl
head=$(git rev-parse HEAD)
echo "candidate $head" | tee "$out/identity.txt"
echo 'H4sIAAAAAAAAA+2V224aMRCGuU2eYnpVKLvLIQGqVJFIc1m1lVKS28p4Z8HC2FvbhKIo796xzSGNepB6UFvVnwSO7PHvmd9jwrVyRkvbafw+usRoMPBjbzToPhx3NHqDk16fPsPuaaPb6/dPBg0Y/Mac9qysYwagIXEmtPp63PfW/1H47v5LYWvm+Dw3yOfIFzQu9S2WRZj9qTP8BQ9PT792//3+aPT5/fepA4YN6P6iGr/Jf37/eZ4D69SML9gMbQfVrd50hHJoFJP7puiwWnSmRi/QvHf0rYqZPm632zD9sa3jMeQno1HWG0Lbj89hPD6GI1EBGgNn52ALakNtyndoLdk+8RubprikbsWPrtnK4BaNqAT15yWTEk3rRdj65ByUkHBHYkcG3cooWOoSZXHBnTZ39xlUTFrMfDDF3B/nR50OTOYITiBwpmDNhAOtQDgLNRqr1VMLNqaR67VCA1LzBTQZ5zRbTARuk6SkrAY39zo+JRAW5ijLeIbTQZIpu0ZDkiWyUgqFdBZHStIgTLHyA51PO1m5FM5hCU0u6jma6N1NrNoUV/GVtgpSj8dlsMDaXSsnZHawscTaFi+D/cFEu9v5uZvmYGiLFLcXsXcz/46btpgejrjCamWZbJKC19p6fEHm8AU6MoiqM/hhhdbBqp4ZVqIFrleK7PEWVcLQSkgSKqOXwdLoG/3J3MEa4YqYrK88A73wNT+oq7hhcoXNmNu7cPwrinyFm7v7VtF89niBmog0QrlesbDomntTYy1tX8vr68nFm8nZo7vep8UqF1KNTbUWbg5KU8l5rElXX+6EgsS3alTGo/6mZg0mhjYI2jF5sFzXdOa2vWLHwlzL0oao7USIOov2RQnxcP2pjfrU30CPWZHH3Ak1A2pIH7YMrU2NaShXm8HaCIe+hHJbRhATBsKt0lugtTC1gVIXUfstSe+SDnlYNLckQtawujb0v4a8rNlUSOE2mY/VH8GKmcqF2kVYei1yszWY6j3+0z+fiUQikUgkEolEIpFIJBKJRCKRSCQSiUQikUj8FXwCvrA47QAoAAA=' | base64 -d | tar -xz -C /work/ctl
curl -fsSL --retry 3 --max-time 120 https://github.com/bazelbuild/bazelisk/releases/download/v1.31.0/bazelisk-linux-amd64 -o "$tools/bazel"
echo "37c6c243a5a0d2cb6a16a74012c108c47ae9eb5c0455251881e66e7f393a4ce1  $tools/bazel" | sha256sum -c
chmod 0755 "$tools/bazel"
export PATH="$tools:$PATH" BAZELISK_HOME=/work/cache/bazelisk BAZELISK_VERIFY_SHA256=bc4b5efbaf8b1d85913fb0e6873e40e4d9b33244d30cbbbbcd1b7835d940f8fa
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts
testlogs=$(bazel info bazel-testlogs)
label=//packages/envoy/internal/dispatch/api:api_test_shard_4
filter='^TestABrokerTokenIsHeldToItsAnswersDeadlineAcrossTheSessionsTie$'
status=0
run() {
  id=$1
  dir="$out/$id"
  mkdir -p "$dir/testlogs"
  git status --porcelain | tee "$dir/tree.txt"
  code=0
  bazel test --config=ci --nocache_test_results "--build_metadata=COMMIT_SHA=$head" "--test_filter=$filter" \
    "--build_event_json_file=$dir/bep.json" --nobuild_event_json_file_path_conversion "$label" >"$dir/bazel.log" 2>&1 || code=$?
  if [[ $id == candidate ]]; then
    guard=0
    bazel test --config=ci --nocache_test_results "--build_metadata=COMMIT_SHA=$head" \
      "--build_event_json_file=$out/guard-bep.json" --nobuild_event_json_file_path_conversion \
      //packages/envoy/internal/testcleanup:testcleanup_test >"$out/guard-bazel.log" 2>&1 || guard=$?
    echo "guard $guard" | tee -a "$out/exits.txt"
    mkdir -p "$out/guard-testlogs"
    cp -R "$testlogs/packages/envoy/internal/testcleanup/." "$out/guard-testlogs/" 2>/dev/null || echo "no testlogs for the guard" | tee -a "$out/missing.txt"
    [[ $guard == 0 ]] || status=1
  fi
  echo "$id $code" | tee -a "$out/exits.txt"
  cp -R "$testlogs/packages/envoy/internal/dispatch/api/." "$dir/testlogs/" 2>/dev/null || echo "no testlogs for $id" | tee -a "$dir/missing.txt"
}
run candidate
[[ $code == 0 ]] || status=1
sha256sum /work/ctl/controls/dispatch-recheck-removed.patch | tee "$out/control.patch.sha256"
cp /work/ctl/controls/dispatch-recheck-removed.patch "$out/control.patch"
if git apply /work/ctl/controls/dispatch-recheck-removed.patch; then
  run control
  [[ $code == 3 ]] || status=1
else
  echo "control apply-failed" | tee -a "$out/exits.txt"
  status=1
fi
git checkout -- . && git clean -fdq -- packages
[[ -z $(git status --porcelain --untracked-files=no) ]] || { echo "tree not clean after the control" | tee -a "$out/exits.txt"; status=1; }
bazel shutdown
exit "$status"
