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
echo ZGlmZiAtLWdpdCBhL3BhY2thZ2VzL2Vudm95L2ludGVybmFsL2Rpc3BhdGNoL2FwaS92Ml9hc2tzLmdvIGIvcGFja2FnZXMvZW52b3kvaW50ZXJuYWwvZGlzcGF0Y2gvYXBpL3YyX2Fza3MuZ28KLS0tIGEvcGFja2FnZXMvZW52b3kvaW50ZXJuYWwvZGlzcGF0Y2gvYXBpL3YyX2Fza3MuZ28KKysrIGIvcGFja2FnZXMvZW52b3kvaW50ZXJuYWwvZGlzcGF0Y2gvYXBpL3YyX2Fza3MuZ28KQEAgLTEwNzMsNiArMTA3Myw3IEBACiAvLyAoZGlzcGF0Y2g6Ly9JTkZSQS00MDcxL3NwZWMgUjg6IGEgZm9sbG93ZXIgcmVjb3JkcyBubyBzZXR0ZXIsIHNvIGFueSBjYWxsZXIncyBlcXVhbCBQVVQgaXMgYQogLy8gbm8tb3ApLiBUaGUgZm9sbG93ZXIgaXMgcmVhZCBvbiB0aGUgZm9sbG93J3Mgb3duIHRyYW5zYWN0aW9uLCBiZWZvcmUgaXQgY29tbWl0cyAoYXNrUmVhZEJhY2spLgogZnVuYyAocyAqc2VydmVyKSBmb2xsb3dBc2tWMih3IGh0dHAuUmVzcG9uc2VXcml0ZXIsIHIgKmh0dHAuUmVxdWVzdCkgeworCV8sIF8gPSBzLmRlcHMuU3RvcmUuUG9vbC5FeGVjKHIuQ29udGV4dCgpLCAidXBkYXRlIGFza3Mgc2V0IHN0YXRlID0gc3RhdGUgd2hlcmUgaWQgPSAkMSIsIHIuUGF0aFZhbHVlKCJpZCIpKQogCXZhciBhbnN3ZXIgbW9kZWwuQXNrRm9sbG93ZXIKIAlpZiAhcy5jaGFuZ2VBc2tGb2xsb3dlclYyKHcsIHIsIHRydWUsIGZ1bmMoY3R4IGNvbnRleHQuQ29udGV4dCwgcSBxdWVyeWVyLCBhc2tJRCwgc2Vzc2lvbklEIHN0cmluZykgZXJyb3IgewogCQlmb2xsb3dlcnMsIGVyciA6PSBhc2tzLkZvbGxvd2VycyhjdHgsIHEsIGFza0lEKQo= | base64 -d > $N/keyedwrite.patch
T=//packages/envoy/cmd/dispatch:dispatch_lib
bz build --config=ci $T > $N/clean.log 2>&1; rc=$?
if [ $rc -eq 0 ]; then echo "CLEAN: $T built"; else echo "CLEAN: $T FAILED rc=$rc"; tail -60 $N/clean.log; fail=1; fi
git apply $N/keyedwrite.patch || { echo "CONTROL keyedwrite: the plant did not apply"; exit 1; }
bz build --config=ci $T > $N/planted.log 2>&1; rc=$?
git apply -R $N/keyedwrite.patch
line=$(grep -m1 -E 'keyedwrite: a keyed route.s handler reaches, in api\.server\.followAskV2, a bare write: update asks set state = state where id = \$1' $N/planted.log)
if [ $rc -ne 0 ] && [ -n "$line" ]; then echo "CONTROL keyedwrite: $T failed (exit $rc), naming the call: $line"
else echo "CONTROL keyedwrite: NOT SHOWN (exit $rc)"; grep -E "^ERROR|nogo|\.go:[0-9]+:" $N/planted.log | head -30; fail=1; fi
git status --porcelain | head -5
echo "NOGO_CONTROLS_EXIT $fail"
bz shutdown >/dev/null 2>&1
exit $fail
