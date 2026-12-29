#!/bin/bash
# Mutant batch for the client slice: a base pass, then each mutant applied in turn against the client's and the lane repair's tests.
set -uo pipefail
bindir=$RUNNER_TEMP/rt-bin
mkdir -p "$bindir"
source .github/scripts/ci-tools.sh
ci_tools_fetch bazel "$bindir/bazel"
chmod 755 "$bindir/bazel"
export PATH=$bindir:$PATH
/work/bin/rt-npm-cache bun install --frozen-lockfile --ignore-scripts >/dev/null 2>&1
echo "AT $(git rev-parse HEAD) BATCH $1"
targets=(//packages/envoy/internal/dispatch/githubapp:githubapp_test //packages/envoy/internal/dispatch/lanerepair:lanerepair_test)
runt() {
  bazel test --config=ci --nocache_test_results --test_timeout=600 --test_output=errors "${targets[@]}" >"$1" 2>&1
}
showf() {
  awk '/--- FAIL: |_test\.go:[0-9]+:|\.go:[0-9]+:[0-9]+: |^ERROR: |FAIL: \/\/|PASSED in|FAILED in|NO STATUS|TIMEOUT/ {n++; if (n<=30) print "  " p ": " substr($0,1,300)}' p="$1" "$2"
}
mutant() {
  local start=$SECONDS
  printf %s "$2" | base64 -d >/tmp/m.patch
  if ! git apply /tmp/m.patch; then echo "MUTANT $1 NOT_APPLIED"; return; fi
  git diff -U0 | awk '/^[-+][^-+]/ {print "  '"$1"' diff: " substr($0,1,300)}'
  if runt /tmp/mut.out; then
    echo "MUTANT $1 SURVIVED (githubapp_test and lanerepair_test passed)"
  elif ! grep -q -- '--- FAIL: ' /tmp/mut.out; then
    echo "MUTANT $1 BROKEN (no test reported FAIL)"
  else
    echo "MUTANT $1 KILLED at $(grep -Eo -m1 '[A-Za-z_]+_test\.go:[0-9]+: .*' /tmp/mut.out | cut -c1-300)"
    echo "  $1 failing tests: $(grep -Eo -- '--- FAIL: Test[A-Za-z0-9_]+' /tmp/mut.out | awk '{print $3}' | sort -u | tr '\n' ' ')"
  fi
  showf "$1" /tmp/mut.out
  echo "  $1 took $((SECONDS - start)) s"
  git checkout -- .
  if [ -n "$(git status --porcelain --untracked-files=no)" ]; then echo "MUTANT $1 REVERT_FAILED"; exit 1; fi
}
if runt /tmp/base.out; then echo "BASE PASSED"; else echo "BASE FAILED"; fi
showf base /tmp/base.out
case $1 in
c)
  mutant toplevelmessage ZGlmZiAtLWdpdCBhL3BhY2thZ2VzL2Vudm95L2ludGVybmFsL2Rpc3BhdGNoL2dpdGh1YmFwcC9kZWxpdmVyaWVzLmdvIGIvcGFja2FnZXMvZW52b3kvaW50ZXJuYWwvZGlzcGF0Y2gvZ2l0aHViYXBwL2RlbGl2ZXJpZXMuZ28KaW5kZXggY2NlZjliZmU4OTIuLmE0OTQ2ZGEwOTE0IDEwMDY0NAotLS0gYS9wYWNrYWdlcy9lbnZveS9pbnRlcm5hbC9kaXNwYXRjaC9naXRodWJhcHAvZGVsaXZlcmllcy5nbworKysgYi9wYWNrYWdlcy9lbnZveS9pbnRlcm5hbC9kaXNwYXRjaC9naXRodWJhcHAvZGVsaXZlcmllcy5nbwpAQCAtNDMwLDcgKzQzMCw3IEBAIGZ1bmMgY3V0T2ZmR3JhcGhRTEVudmVsb3BlKGJvZHkgW11ieXRlKSAobWVzc2FnZSBzdHJpbmcsIGVudHJpZXMgW11ncmFwaFFMRXJyb3JFCiAJCQkJcmV0dXJuIG1lc3NhZ2UsIGVudHJpZXMKIAkJCX0KIAkJCXZhciB0ZXh0IHN0cmluZwotCQkJaWYgbmFtZSA9PSAibWVzc2FnZSIgJiYganNvbi5Vbm1hcnNoYWwobWVtYmVyLCAmdGV4dCkgPT0gbmlsIHsKKwkJCWlmIGZhbHNlIHsKIAkJCQltZXNzYWdlID0gdGV4dAogCQkJfQogCQkJY29udGludWUK
  mutant syntaxraw ZGlmZiAtLWdpdCBhL3BhY2thZ2VzL2Vudm95L2ludGVybmFsL2Rpc3BhdGNoL2dpdGh1YmFwcC9kZWxpdmVyaWVzLmdvIGIvcGFja2FnZXMvZW52b3kvaW50ZXJuYWwvZGlzcGF0Y2gvZ2l0aHViYXBwL2RlbGl2ZXJpZXMuZ28KaW5kZXggY2NlZjliZmU4OTIuLjExZTU4YTljY2Y0IDEwMDY0NAotLS0gYS9wYWNrYWdlcy9lbnZveS9pbnRlcm5hbC9kaXNwYXRjaC9naXRodWJhcHAvZGVsaXZlcmllcy5nbworKysgYi9wYWNrYWdlcy9lbnZveS9pbnRlcm5hbC9kaXNwYXRjaC9naXRodWJhcHAvZGVsaXZlcmllcy5nbwpAQCAtMjU0LDcgKzI1NCw3IEBAIGZ1bmMgbGltaXRUZXh0KGJvZHkgW11ieXRlKSBbXWJ5dGUgewogCQl2YXIgc3ludGF4ICpqc29uLlN5bnRheEVycm9yCiAJCXN3aXRjaCB7CiAJCWNhc2UgZXJyb3JzLkFzKGVyciwgJnN5bnRheCk6Ci0JCQlyZXR1cm4gYm9keQorCQkJcmV0dXJuIHRleHQKIAkJY2FzZSBlcnIgIT0gbmlsOgogCQkJcmV0dXJuIGFwcGVuZCh0ZXh0LCB1bmZpbmlzaGVkU3RyaW5nKGJvZHlbcmVhZGVyLklucHV0T2Zmc2V0KCk6XSkuLi4pCiAJCX0K
  mutant statuswhole ZGlmZiAtLWdpdCBhL3BhY2thZ2VzL2Vudm95L2ludGVybmFsL2Rpc3BhdGNoL2dpdGh1YmFwcC9jbGllbnQuZ28gYi9wYWNrYWdlcy9lbnZveS9pbnRlcm5hbC9kaXNwYXRjaC9naXRodWJhcHAvY2xpZW50LmdvCmluZGV4IDkxYjQzMjQ0NTIxLi45ODlhNWJlMjA1ZSAxMDA2NDQKLS0tIGEvcGFja2FnZXMvZW52b3kvaW50ZXJuYWwvZGlzcGF0Y2gvZ2l0aHViYXBwL2NsaWVudC5nbworKysgYi9wYWNrYWdlcy9lbnZveS9pbnRlcm5hbC9kaXNwYXRjaC9naXRodWJhcHAvY2xpZW50LmdvCkBAIC0xMjkzLDcgKzEyOTMsNyBAQCBmdW5jIChjICpDbGllbnQpIGdyYXBoUUxBcyhjdHggY29udGV4dC5Db250ZXh0LCBhcyBDcmVkZW50aWFsLCBxdWVyeSBzdHJpbmcsIHZhcgogCWlmIHVuZmluaXNoZWQgewogCQlsaW1pdGVkLCBzZWNvbmRhcnkgPSBjLmN1dE9mZkdyYXBoUUxMaW1pdChzdGF0dXMsIGhlYWRlciwgYm9keSkKIAl9IGVsc2UgewotCQlsaW1pdGVkLCBzZWNvbmRhcnkgPSByZWFkR3JhcGhRTExpbWl0RXZpZGVuY2Uoc3RhdHVzLCBib2R5KS5wYWNpbmdMaW1pdChzdGF0dXMsIGhlYWRlciwgYm9keSwgYy5saW1pdE5vdygpKQorCQlsaW1pdGVkLCBzZWNvbmRhcnkgPSByZWFkR3JhcGhRTExpbWl0RXZpZGVuY2UoaHR0cC5TdGF0dXNPSywgYm9keSkucGFjaW5nTGltaXQoc3RhdHVzLCBoZWFkZXIsIGJvZHksIGMubGltaXROb3coKSkKIAl9CiAJaWYgbGltaXRlZCA9PSBuaWwgewogCQlyZXR1cm4gYm9keSwgc3RhdHVzLCBoZWFkZXIsIHRpbWVzLCBuaWwK
  mutant statusexported ZGlmZiAtLWdpdCBhL3BhY2thZ2VzL2Vudm95L2ludGVybmFsL2Rpc3BhdGNoL2dpdGh1YmFwcC9kZWxpdmVyaWVzLmdvIGIvcGFja2FnZXMvZW52b3kvaW50ZXJuYWwvZGlzcGF0Y2gvZ2l0aHViYXBwL2RlbGl2ZXJpZXMuZ28KaW5kZXggY2NlZjliZmU4OTIuLjVhN2Q4NzgyNjRiIDEwMDY0NAotLS0gYS9wYWNrYWdlcy9lbnZveS9pbnRlcm5hbC9kaXNwYXRjaC9naXRodWJhcHAvZGVsaXZlcmllcy5nbworKysgYi9wYWNrYWdlcy9lbnZveS9pbnRlcm5hbC9kaXNwYXRjaC9naXRodWJhcHAvZGVsaXZlcmllcy5nbwpAQCAtMzI3LDcgKzMyNyw3IEBAIGZ1bmMgR3JhcGhRTFJhdGVMaW1pdChzdGF0dXMgaW50LCBoZWFkZXIgaHR0cC5IZWFkZXIsIGJvZHkgW11ieXRlKSAobGltaXRlZCAqUmF0CiB9CiAKIGZ1bmMgZ3JhcGhRTFJhdGVMaW1pdEF0KHN0YXR1cyBpbnQsIGhlYWRlciBodHRwLkhlYWRlciwgYm9keSBbXWJ5dGUsIG5vdyB0aW1lLlRpbWUpICgqUmF0ZUxpbWl0RXJyb3IsIGJvb2wpIHsKLQlyZXR1cm4gcmVhZEdyYXBoUUxMaW1pdEV2aWRlbmNlKHN0YXR1cywgYm9keSkucGFjaW5nTGltaXQoc3RhdHVzLCBoZWFkZXIsIGJvZHksIG5vdykKKwlyZXR1cm4gcmVhZEdyYXBoUUxMaW1pdEV2aWRlbmNlKGh0dHAuU3RhdHVzT0ssIGJvZHkpLnBhY2luZ0xpbWl0KHN0YXR1cywgaGVhZGVyLCBib2R5LCBub3cpCiB9CiAKIGZ1bmMgKGUgZ3JhcGhRTExpbWl0RXZpZGVuY2UpIHBhY2luZ0xpbWl0KHN0YXR1cyBpbnQsIGhlYWRlciBodHRwLkhlYWRlciwgYm9keSBbXWJ5dGUsIG5vdyB0aW1lLlRpbWUpIChsaW1pdGVkICpSYXRlTGltaXRFcnJvciwgc2Vjb25kYXJ5IGJvb2wpIHsK
  mutant escapebound ZGlmZiAtLWdpdCBhL3BhY2thZ2VzL2Vudm95L2ludGVybmFsL2Rpc3BhdGNoL2dpdGh1YmFwcC9kZWxpdmVyaWVzLmdvIGIvcGFja2FnZXMvZW52b3kvaW50ZXJuYWwvZGlzcGF0Y2gvZ2l0aHViYXBwL2RlbGl2ZXJpZXMuZ28KaW5kZXggY2NlZjliZmU4OTIuLjUyOWRlM2M3YmE1IDEwMDY0NAotLS0gYS9wYWNrYWdlcy9lbnZveS9pbnRlcm5hbC9kaXNwYXRjaC9naXRodWJhcHAvZGVsaXZlcmllcy5nbworKysgYi9wYWNrYWdlcy9lbnZveS9pbnRlcm5hbC9kaXNwYXRjaC9naXRodWJhcHAvZGVsaXZlcmllcy5nbwpAQCAtMjcwLDcgKzI3MCw3IEBAIGZ1bmMgdW5maW5pc2hlZFN0cmluZyhyZXN0IFtdYnl0ZSkgW11ieXRlIHsKIAkJcmV0dXJuIG5pbAogCX0KIAlwYXJ0aWFsIDo9IHJlc3RbMTpdCi0JZm9yIGN1dCA6PSBsZW4ocGFydGlhbCk7IGN1dCA+PSAwICYmIGN1dCA+PSBsZW4ocGFydGlhbCktNjsgY3V0LS0geworCWZvciBjdXQgOj0gbGVuKHBhcnRpYWwpOyBjdXQgPj0gMCAmJiBjdXQgPj0gbGVuKHBhcnRpYWwpOyBjdXQtLSB7CiAJCXZhciB0ZXh0IHN0cmluZwogCQlpZiBqc29uLlVubWFyc2hhbChhcHBlbmQoYXBwZW5kKFtdYnl0ZXsnIid9LCBwYXJ0aWFsWzpjdXRdLi4uKSwgJyInKSwgJnRleHQpID09IG5pbCB7CiAJCQlyZXR1cm4gW11ieXRlKHRleHQpCg==
  ;;
*)
  echo "unknown batch $1"; exit 64
  ;;
esac
echo "BATCH $1 DONE"
