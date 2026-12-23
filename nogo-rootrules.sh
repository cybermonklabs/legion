#!/usr/bin/env bash
set -uo pipefail
cd "$(git rev-parse --show-toplevel)"
N=/work/tmp/nogo; mkdir -p $N/bin
echo "ref: $(git rev-parse HEAD)"
curl -fsSL -o $N/bin/bazel https://github.com/bazelbuild/bazelisk/releases/download/v1.31.0/bazelisk-linux-amd64 || exit 3
echo "37c6c243a5a0d2cb6a16a74012c108c47ae9eb5c0455251881e66e7f393a4ce1  $N/bin/bazel" | sha256sum -c - || exit 3
chmod +x $N/bin/bazel; export PATH=$N/bin:$PATH
bz() { bazel --output_user_root=$N/root "$@"; }
echo ZGlmZiAtLWdpdCBhL3BhY2thZ2VzL2Vudm95L2ludGVybmFsL2Rpc3BhdGNoL2FwaS92Ml9hc2tzLmdvIGIvcGFja2FnZXMvZW52b3kvaW50ZXJuYWwvZGlzcGF0Y2gvYXBpL3YyX2Fza3MuZ28KLS0tIGEvcGFja2FnZXMvZW52b3kvaW50ZXJuYWwvZGlzcGF0Y2gvYXBpL3YyX2Fza3MuZ28KKysrIGIvcGFja2FnZXMvZW52b3kvaW50ZXJuYWwvZGlzcGF0Y2gvYXBpL3YyX2Fza3MuZ28KQEAgLTEwNzMsNiArMTA3Myw3IEBACiAvLyAoZGlzcGF0Y2g6Ly9JTkZSQS00MDcxL3NwZWMgUjg6IGEgZm9sbG93ZXIgcmVjb3JkcyBubyBzZXR0ZXIsIHNvIGFueSBjYWxsZXIncyBlcXVhbCBQVVQgaXMgYQogLy8gbm8tb3ApLiBUaGUgZm9sbG93ZXIgaXMgcmVhZCBvbiB0aGUgZm9sbG93J3Mgb3duIHRyYW5zYWN0aW9uLCBiZWZvcmUgaXQgY29tbWl0cyAoYXNrUmVhZEJhY2spLgogZnVuYyAocyAqc2VydmVyKSBmb2xsb3dBc2tWMih3IGh0dHAuUmVzcG9uc2VXcml0ZXIsIHIgKmh0dHAuUmVxdWVzdCkgeworCV8sIF8gPSBzLmRlcHMuU3RvcmUuUG9vbC5FeGVjKHIuQ29udGV4dCgpLCAidXBkYXRlIGFza3Mgc2V0IHN0YXRlID0gc3RhdGUgd2hlcmUgaWQgPSAkMSIsIHIuUGF0aFZhbHVlKCJpZCIpKQogCXZhciBhbnN3ZXIgbW9kZWwuQXNrRm9sbG93ZXIKIAlpZiAhcy5jaGFuZ2VBc2tGb2xsb3dlclYyKHcsIHIsIHRydWUsIGZ1bmMoY3R4IGNvbnRleHQuQ29udGV4dCwgcSBxdWVyeWVyLCBhc2tJRCwgc2Vzc2lvbklEIHN0cmluZykgZXJyb3IgewogCQlmb2xsb3dlcnMsIGVyciA6PSBhc2tzLkZvbGxvd2VycyhjdHgsIHEsIGFza0lEKQo= | base64 -d > $N/keyedwrite.patch
echo ZGlmZiAtLWdpdCBhL3BhY2thZ2VzL2Vudm95L2ludGVybmFsL2Rpc3BhdGNoL2RvY3MvcGxhbnRlZF9jb3B5X2xvY2tfb3JkZXIuZ28gYi9wYWNrYWdlcy9lbnZveS9pbnRlcm5hbC9kaXNwYXRjaC9kb2NzL3BsYW50ZWRfY29weV9sb2NrX29yZGVyLmdvCm5ldyBmaWxlIG1vZGUgMTAwNjQ0Ci0tLSAvZGV2L251bGwKKysrIGIvcGFja2FnZXMvZW52b3kvaW50ZXJuYWwvZGlzcGF0Y2gvZG9jcy9wbGFudGVkX2NvcHlfbG9ja19vcmRlci5nbwpAQCAtMCwwICsxLDE0IEBACitwYWNrYWdlIGRvY3MKKworaW1wb3J0ICgKKwkiY29udGV4dCIKKworCSJnaXRodWIuY29tL2phY2tjL3BneC92NSIKKykKKworZnVuYyBwbGFudGVkQ29waWVkQXNrU291cmNlcyhjdHggY29udGV4dC5Db250ZXh0LCB0eCBwZ3guVHgsIGxlZGdlciAqTGVkZ2VyLCBvd25lciBhcnRpZmFjdE93bmVyKSBlcnJvciB7CisJaWYgZXJyIDo9IGxlZGdlci5Db21taXQoY3R4KTsgZXJyICE9IG5pbCB7CisJCXJldHVybiBlcnIKKwl9CisJcmV0dXJuIGxvY2tQcm9qZWN0Q29waWVzKGN0eCwgdHgsIG93bmVyKQorfQo= | base64 -d > $N/copylockorder.patch
T=//packages/envoy:code_rules_vet
log() { local tl; tl=$(bz info --config=ci bazel-testlogs 2>/dev/null); find "$tl/packages/envoy/code_rules_vet" -name test.log 2>/dev/null | sort | xargs cat 2>/dev/null; }
findings() { grep -o -E '[^ ]+\.go:[0-9]+:[0-9]+: [a-z]+: .*' "$1" | sed -E 's#^.*(packages/envoy/)#\1#' | sort -u; }
bz test --config=ci --nocache_test_results $T > $N/clean.out 2>&1; rc=$?
log > $N/clean.test.log
echo "CLEAN: $T exit $rc, $(findings $N/clean.test.log | wc -l) findings"
findings $N/clean.test.log | cut -c1-300 | head -40
echo "clean test.log: $(wc -l < $N/clean.test.log) lines"; [ "$(findings $N/clean.test.log | wc -l)" -gt 0 ] || head -60 $N/clean.test.log | cut -c1-300; [ -s $N/clean.test.log ] || grep -E "^FAIL|see /" $N/clean.out | head -5
fail=0
git apply $N/keyedwrite.patch && git apply $N/copylockorder.patch || { echo "the plants did not apply"; exit 1; }
bz test --config=ci --nocache_test_results $T > $N/planted.out 2>&1; rc=$?
log > $N/planted.test.log
git apply -R $N/copylockorder.patch; git apply -R $N/keyedwrite.patch
echo "PLANTED: $T exit $rc, $(findings $N/planted.test.log | wc -l) findings, test.log $(wc -l < $N/planted.test.log) lines"
echo "== findings only with the plants"
comm -13 <(findings $N/clean.test.log) <(findings $N/planted.test.log) | cut -c1-400
check() {
  local name=$1 pattern=$2 line
  line=$(grep -m1 -E "$pattern" $N/planted.test.log)
  if [ $rc -ne 0 ] && [ -n "$line" ] && ! grep -q -E "$pattern" $N/clean.test.log; then echo "CONTROL $name: $T failed (exit $rc), naming the call: $line"
  else echo "CONTROL $name: NOT SHOWN (exit $rc)"; fail=1; fi
}
check keyedwrite 'keyedwrite: a keyed route.s handler reaches, in api\.server\.followAskV2, a bare write: update asks set state = state where id = \$1'
check copylockorder 'copylockorder: docs\.plantedCopiedAskSources calls docs\.lockProjectCopies, which takes the copy lock, after docs\.Ledger\.Commit'
[ -s $N/planted.test.log ] || { echo "no test.log; the build said:"; grep -E '^ERROR|FAILED|nogo' $N/planted.out | head -30; }
git status --porcelain | head -5
echo "NOGO_CONTROLS_EXIT $fail"
bz shutdown >/dev/null 2>&1
exit $fail
