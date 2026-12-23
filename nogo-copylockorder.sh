#!/usr/bin/env bash
set -uo pipefail
cd "$(git rev-parse --show-toplevel)"
N=/work/tmp/nogo; mkdir -p $N/bin
echo "ref: $(git rev-parse HEAD)"
curl -fsSL -o $N/bin/bazel https://github.com/bazelbuild/bazelisk/releases/download/v1.31.0/bazelisk-linux-amd64 || exit 3
echo "37c6c243a5a0d2cb6a16a74012c108c47ae9eb5c0455251881e66e7f393a4ce1  $N/bin/bazel" | sha256sum -c - || exit 3
chmod +x $N/bin/bazel; export PATH=$N/bin:$PATH
bz() { bazel --output_user_root=$N/root "$@"; }
echo ZGlmZiAtLWdpdCBhL3BhY2thZ2VzL2Vudm95L2ludGVybmFsL2Rpc3BhdGNoL2RvY3MvY29waWVkX2Fza3MuZ28gYi9wYWNrYWdlcy9lbnZveS9pbnRlcm5hbC9kaXNwYXRjaC9kb2NzL2NvcGllZF9hc2tzLmdvCi0tLSBhL3BhY2thZ2VzL2Vudm95L2ludGVybmFsL2Rpc3BhdGNoL2RvY3MvY29waWVkX2Fza3MuZ28KKysrIGIvcGFja2FnZXMvZW52b3kvaW50ZXJuYWwvZGlzcGF0Y2gvZG9jcy9jb3BpZWRfYXNrcy5nbwpAQCAtNTc2LDMgKzU3NiwxMCBAQAogCX0KIAlyZXR1cm4gaGlzdG9yaWVzLCBuaWwKIH0KKworZnVuYyBwbGFudGVkQ29waWVkQXNrU291cmNlcyhjdHggY29udGV4dC5Db250ZXh0LCB0eCBwZ3guVHgsIGxlZGdlciAqTGVkZ2VyLCBvd25lciBhcnRpZmFjdE93bmVyKSBlcnJvciB7CisJaWYgZXJyIDo9IGxlZGdlci5Db21taXQoY3R4KTsgZXJyICE9IG5pbCB7CisJCXJldHVybiBlcnIKKwl9CisJcmV0dXJuIGxvY2tQcm9qZWN0Q29waWVzKGN0eCwgdHgsIG93bmVyKQorfQo= | base64 -d > $N/copylockorder.patch
P='plantedCopiedAskSources calls .*lockProjectCopies, which takes the copy lock'
fail=0
T=//packages/envoy/cmd/dispatch:dispatch_lib
bz build --config=ci $T > $N/clean.log 2>&1; rc=$?
[ $rc -eq 0 ] && echo "CLEAN: $T built" || { echo "CLEAN: $T FAILED rc=$rc"; fail=1; }
git apply $N/copylockorder.patch || { echo "the plant did not apply"; exit 1; }
bz build --config=ci $T > $N/planted.log 2>&1; rc=$?
line=$(grep -m1 -E "$P" $N/planted.log)
if [ $rc -ne 0 ] && [ -n "$line" ]; then echo "CONTROL copylockorder: $T failed (exit $rc), naming the call: $line"
else
  echo "CONTROL copylockorder on $T: not shown (exit $rc); trying //packages/envoy:code_rules_vet"
  bz test --config=ci --nocache_test_results //packages/envoy:code_rules_vet > $N/crv.out 2>&1; rc=$?
  tl=$(bz info --config=ci bazel-testlogs 2>/dev/null)
  find "$tl/packages/envoy/code_rules_vet" -name test.log | sort | xargs cat > $N/crv.test.log 2>/dev/null
  line=$(grep -m1 -E "$P" $N/crv.test.log)
  if [ $rc -ne 0 ] && [ -n "$line" ]; then echo "CONTROL copylockorder: //packages/envoy:code_rules_vet failed (exit $rc), naming the call: $line"
  else echo "CONTROL copylockorder: NOT SHOWN (code_rules_vet exit $rc)"; grep -o -E '[^ ]+\.go:[0-9]+:[0-9]+: [a-z]+: .*' $N/crv.test.log | cut -c1-300 | head -10; fail=1; fi
fi
git apply -R $N/copylockorder.patch
git status --porcelain | head -5
echo "NOGO_CONTROLS_EXIT $fail"
bz shutdown >/dev/null 2>&1
exit $fail
