#!/usr/bin/env bash
set -uo pipefail
cd "$(git rev-parse --show-toplevel)"
N=/work/tmp/nogo; mkdir -p $N/bin
echo "ref: $(git rev-parse HEAD)"
curl -fsSL -o $N/bin/bazel https://github.com/bazelbuild/bazelisk/releases/download/v1.31.0/bazelisk-linux-amd64 || exit 3
echo "37c6c243a5a0d2cb6a16a74012c108c47ae9eb5c0455251881e66e7f393a4ce1  $N/bin/bazel" | sha256sum -c - || exit 3
chmod +x $N/bin/bazel; export PATH=$N/bin:$PATH
bz() { bazel --output_user_root=$N/root "$@"; }
fail=0
echo ZGlmZiAtLWdpdCBhL3BhY2thZ2VzL2Vudm95L2ludGVybmFsL2Rpc3BhdGNoL2FwaS9wbGFudGVkX2Fkdmlzb3J5X2xvY2suZ28gYi9wYWNrYWdlcy9lbnZveS9pbnRlcm5hbC9kaXNwYXRjaC9hcGkvcGxhbnRlZF9hZHZpc29yeV9sb2NrLmdvCm5ldyBmaWxlIG1vZGUgMTAwNjQ0Ci0tLSAvZGV2L251bGwKKysrIGIvcGFja2FnZXMvZW52b3kvaW50ZXJuYWwvZGlzcGF0Y2gvYXBpL3BsYW50ZWRfYWR2aXNvcnlfbG9jay5nbwpAQCAtMCwwICsxLDcgQEAKK3BhY2thZ2UgYXBpCisKK2ltcG9ydCAibmV0L2h0dHAiCisKK2Z1bmMgKHMgKnNlcnZlcikgcGxhbnRlZEFkdmlzb3J5TG9jayh3IGh0dHAuUmVzcG9uc2VXcml0ZXIsIHIgKmh0dHAuUmVxdWVzdCkgeworCV8sIF8gPSBzLmRlcHMuU3RvcmUuUG9vbC5FeGVjKHIuQ29udGV4dCgpLCAic2VsZWN0IHBnX2Fkdmlzb3J5X3hhY3RfbG9jayhoYXNodGV4dCgkMSkpIiwgci5QYXRoVmFsdWUoImlkIikpCit9Cg== | base64 -d > $N/advisorylocks.patch
echo ZGlmZiAtLWdpdCBhL3BhY2thZ2VzL2Vudm95L2ludGVybmFsL2Rpc3BhdGNoL2FwaS92Ml9hc2tzLmdvIGIvcGFja2FnZXMvZW52b3kvaW50ZXJuYWwvZGlzcGF0Y2gvYXBpL3YyX2Fza3MuZ28KLS0tIGEvcGFja2FnZXMvZW52b3kvaW50ZXJuYWwvZGlzcGF0Y2gvYXBpL3YyX2Fza3MuZ28KKysrIGIvcGFja2FnZXMvZW52b3kvaW50ZXJuYWwvZGlzcGF0Y2gvYXBpL3YyX2Fza3MuZ28KQEAgLTEwNzMsNiArMTA3Myw3IEBACiAvLyAoZGlzcGF0Y2g6Ly9JTkZSQS00MDcxL3NwZWMgUjg6IGEgZm9sbG93ZXIgcmVjb3JkcyBubyBzZXR0ZXIsIHNvIGFueSBjYWxsZXIncyBlcXVhbCBQVVQgaXMgYQogLy8gbm8tb3ApLiBUaGUgZm9sbG93ZXIgaXMgcmVhZCBvbiB0aGUgZm9sbG93J3Mgb3duIHRyYW5zYWN0aW9uLCBiZWZvcmUgaXQgY29tbWl0cyAoYXNrUmVhZEJhY2spLgogZnVuYyAocyAqc2VydmVyKSBmb2xsb3dBc2tWMih3IGh0dHAuUmVzcG9uc2VXcml0ZXIsIHIgKmh0dHAuUmVxdWVzdCkgeworCV8sIF8gPSBzLmRlcHMuU3RvcmUuUG9vbC5FeGVjKHIuQ29udGV4dCgpLCAidXBkYXRlIGFza3Mgc2V0IHN0YXRlID0gc3RhdGUgd2hlcmUgaWQgPSAkMSIsIHIuUGF0aFZhbHVlKCJpZCIpKQogCXZhciBhbnN3ZXIgbW9kZWwuQXNrRm9sbG93ZXIKIAlpZiAhcy5jaGFuZ2VBc2tGb2xsb3dlclYyKHcsIHIsIHRydWUsIGZ1bmMoY3R4IGNvbnRleHQuQ29udGV4dCwgcSBxdWVyeWVyLCBhc2tJRCwgc2Vzc2lvbklEIHN0cmluZykgZXJyb3IgewogCQlmb2xsb3dlcnMsIGVyciA6PSBhc2tzLkZvbGxvd2VycyhjdHgsIHEsIGFza0lEKQo= | base64 -d > $N/keyedwrite.patch
echo ZGlmZiAtLWdpdCBhL3BhY2thZ2VzL2Vudm95L2ludGVybmFsL2Rpc3BhdGNoL2FwaS9wbGFudGVkX293bmVyX3Jvd19sb2NrLmdvIGIvcGFja2FnZXMvZW52b3kvaW50ZXJuYWwvZGlzcGF0Y2gvYXBpL3BsYW50ZWRfb3duZXJfcm93X2xvY2suZ28KbmV3IGZpbGUgbW9kZSAxMDA2NDQKLS0tIC9kZXYvbnVsbAorKysgYi9wYWNrYWdlcy9lbnZveS9pbnRlcm5hbC9kaXNwYXRjaC9hcGkvcGxhbnRlZF9vd25lcl9yb3dfbG9jay5nbwpAQCAtMCwwICsxLDEyIEBACitwYWNrYWdlIGFwaQorCitpbXBvcnQgKAorCSJjb250ZXh0IgorCisJImdpdGh1Yi5jb20vamFja2MvcGd4L3Y1IgorKQorCitmdW5jIHBsYW50ZWRPd25lclJvd0xvY2soY3R4IGNvbnRleHQuQ29udGV4dCwgdHggcGd4LlR4LCBrZXkgc3RyaW5nKSBlcnJvciB7CisJXywgZXJyIDo9IHR4LkV4ZWMoY3R4LCAic2VsZWN0IGtleSBmcm9tIGlzc3VlcyB3aGVyZSBrZXkgPSAkMSBmb3IgdXBkYXRlIiwga2V5KQorCXJldHVybiBlcnIKK30K | base64 -d > $N/ownerlocks.patch
echo ZGlmZiAtLWdpdCBhL3BhY2thZ2VzL2Vudm95L2ludGVybmFsL2Rpc3BhdGNoL2FwaS9wbGFudGVkX2xvY2tfd2FpdC5nbyBiL3BhY2thZ2VzL2Vudm95L2ludGVybmFsL2Rpc3BhdGNoL2FwaS9wbGFudGVkX2xvY2tfd2FpdC5nbwpuZXcgZmlsZSBtb2RlIDEwMDY0NAotLS0gL2Rldi9udWxsCisrKyBiL3BhY2thZ2VzL2Vudm95L2ludGVybmFsL2Rpc3BhdGNoL2FwaS9wbGFudGVkX2xvY2tfd2FpdC5nbwpAQCAtMCwwICsxLDEyIEBACitwYWNrYWdlIGFwaQorCitpbXBvcnQgKAorCSJjb250ZXh0IgorCisJImdpdGh1Yi5jb20vamFja2MvcGd4L3Y1IgorKQorCitmdW5jIHBsYW50ZWRUYWJsZUxvY2soY3R4IGNvbnRleHQuQ29udGV4dCwgdHggcGd4LlR4KSBlcnJvciB7CisJXywgZXJyIDo9IHR4LkV4ZWMoY3R4LCAibG9jayB0YWJsZSBpc3N1ZV9mYWN0c19jdXJzb3IgaW4gc2hhcmUgcm93IGV4Y2x1c2l2ZSBtb2RlIikKKwlyZXR1cm4gZXJyCit9Cg== | base64 -d > $N/lockwaits.patch
echo ZGlmZiAtLWdpdCBhL3BhY2thZ2VzL2Vudm95L2ludGVybmFsL2Rpc3BhdGNoL2RvY3MvcGxhbnRlZF9jb3B5X2xvY2tfb3JkZXIuZ28gYi9wYWNrYWdlcy9lbnZveS9pbnRlcm5hbC9kaXNwYXRjaC9kb2NzL3BsYW50ZWRfY29weV9sb2NrX29yZGVyLmdvCm5ldyBmaWxlIG1vZGUgMTAwNjQ0Ci0tLSAvZGV2L251bGwKKysrIGIvcGFja2FnZXMvZW52b3kvaW50ZXJuYWwvZGlzcGF0Y2gvZG9jcy9wbGFudGVkX2NvcHlfbG9ja19vcmRlci5nbwpAQCAtMCwwICsxLDE0IEBACitwYWNrYWdlIGRvY3MKKworaW1wb3J0ICgKKwkiY29udGV4dCIKKworCSJnaXRodWIuY29tL2phY2tjL3BneC92NSIKKykKKworZnVuYyBwbGFudGVkQ29waWVkQXNrU291cmNlcyhjdHggY29udGV4dC5Db250ZXh0LCB0eCBwZ3guVHgsIHJvb20gc3RyaW5nLCBvd25lciBhcnRpZmFjdE93bmVyKSBlcnJvciB7CisJaWYgZXJyIDo9IGNsZWFyU2V0dGxlbWVudFBlbmRpbmdSb3coY3R4LCB0eCwgcm9vbSk7IGVyciAhPSBuaWwgeworCQlyZXR1cm4gZXJyCisJfQorCXJldHVybiBsb2NrUHJvamVjdENvcGllcyhjdHgsIHR4LCBvd25lcikKK30K | base64 -d > $N/copylockorder.patch
echo "== clean: bazel build --config=ci of api, docs and cmd/dispatch:dispatch_lib (nogo_full runs beside each compile)"
bz build --config=ci //packages/envoy/internal/dispatch/api:api //packages/envoy/internal/dispatch/docs:docs //packages/envoy/cmd/dispatch:dispatch_lib > $N/clean.log 2>&1; rc=$?
grep -E "^(ERROR|INFO: (Build completed|Elapsed))|nogo" $N/clean.log | head -40
if [ $rc -eq 0 ]; then echo "CLEAN: build passed"; else echo "CLEAN: build FAILED rc=$rc"; tail -80 $N/clean.log; fail=1; fi
echo "== bazel test //bazel/go:vet_suite_test and nogocheck_test"
bz test --config=ci --nocache_test_results //bazel/go:vet_suite_test //packages/envoy/internal/lint/nogocheck:nogocheck_test > $N/suite.log 2>&1; rc=$?
grep -E "^//|PASSED|FAILED|NO STATUS|^ERROR" $N/suite.log | head -20
[ $rc -eq 0 ] && echo "SUITE: passed" || { echo "SUITE: FAILED rc=$rc"; cat bazel-testlogs/bazel/go/vet_suite_test/test.log 2>/dev/null | tail -40; fail=1; }
control() {
  local name=$1 target=$2 pattern=$3 rc line
  git apply $N/$name.patch || { echo "CONTROL $name: the plant did not apply"; fail=1; return; }
  bz build --config=ci $target > $N/$name.log 2>&1; rc=$?
  git apply -R $N/$name.patch
  line=$(grep -m1 -E "$pattern" $N/$name.log)
  if [ $rc -ne 0 ] && [ -n "$line" ]; then echo "CONTROL $name: $target failed (exit $rc), naming the call: $line";
  else echo "CONTROL $name: NOT SHOWN (exit $rc)"; grep -E "^ERROR|nogo|\.go:[0-9]+:" $N/$name.log | head -30; fail=1; fi
}
control advisorylocks //packages/envoy/internal/dispatch/api:api 'plantedAdvisoryLock spells an advisory lock outside the registry'
control keyedwrite //packages/envoy/internal/dispatch/api:api 'followAskV2.*bare write: update asks set state = state where id = \$1'
control ownerlocks //packages/envoy/internal/dispatch/api:api 'the statement in plantedOwnerRowLock locks a row'
control lockwaits //packages/envoy/internal/dispatch/api:api 'plantedTableLock takes a lock that waits'
control copylockorder //packages/envoy/cmd/dispatch:dispatch_lib 'plantedCopiedAskSources calls docs\.lockProjectCopies, which takes the copy lock'
git status --porcelain | head -5
echo "NOGO_CONTROLS_EXIT $fail"
bz shutdown >/dev/null 2>&1
exit $fail
