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
echo ZGlmZiAtLWdpdCBhL3BhY2thZ2VzL2Vudm95L2ludGVybmFsL2Rpc3BhdGNoL2FwaS92Ml9hc2tzLmdvIGIvcGFja2FnZXMvZW52b3kvaW50ZXJuYWwvZGlzcGF0Y2gvYXBpL3YyX2Fza3MuZ28KaW5kZXggMzMwYjdmMTI1YS4uZTRkYjZmNGIwZCAxMDA2NDQKLS0tIGEvcGFja2FnZXMvZW52b3kvaW50ZXJuYWwvZGlzcGF0Y2gvYXBpL3YyX2Fza3MuZ28KKysrIGIvcGFja2FnZXMvZW52b3kvaW50ZXJuYWwvZGlzcGF0Y2gvYXBpL3YyX2Fza3MuZ28KQEAgLTg1MSw2ICs4NTEsNyBAQCBmdW5jIChzICpzZXJ2ZXIpIGNoYW5nZUFza0ZvbGxvd2VyVjIoCiB9CiAKIGZ1bmMgKHMgKnNlcnZlcikgZm9sbG93QXNrVjIodyBodHRwLlJlc3BvbnNlV3JpdGVyLCByICpodHRwLlJlcXVlc3QpIHsKKwlfLCBfID0gcy5kZXBzLlN0b3JlLlBvb2wuRXhlYyhyLkNvbnRleHQoKSwgInVwZGF0ZSBhc2tzIHNldCBzdGF0ZSA9IHN0YXRlIHdoZXJlIGlkID0gJDEiLCByLlBhdGhWYWx1ZSgiaWQiKSkKIAl2YXIgYW5zd2VyIG1vZGVsLkFza0ZvbGxvd2VyCiAJaWYgIXMuY2hhbmdlQXNrRm9sbG93ZXJWMih3LCByLCB0cnVlLCBmdW5jKGN0eCBjb250ZXh0LkNvbnRleHQsIHEgcXVlcnllciwgYXNrSUQsIHNlc3Npb25JRCBzdHJpbmcpIGVycm9yIHsKIAkJZm9sbG93ZXJzLCBlcnIgOj0gYXNrcy5Gb2xsb3dlcnMoY3R4LCBxLCBhc2tJRCkK | base64 -d > $N/keyedwrite.patch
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
