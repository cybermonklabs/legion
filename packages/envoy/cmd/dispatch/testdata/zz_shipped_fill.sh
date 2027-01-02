#!/usr/bin/env bash
# The shipped server's key fill after a restore, with the change and with the base's key_fill.go as the control.
set -uo pipefail
S=internal/dispatch/store; cd packages/envoy || exit 2
run() { go test -p 1 -tags testhooks ./cmd/dispatch -run '^TestZZTheShippedServerEndsItsKeyFillAfterARestore$' -v -count=1 -timeout 20m 2>&1 | grep -aE 'ZZ |--- |^(ok|FAIL|panic)|does not end|_test\.go:[0-9]+: |^#|\.go:[0-9]+:[0-9]+:' | cut -c1-700; return "${PIPESTATUS[0]}"; }
echo "== without the tag, the package compiles"; go build ./$S ./cmd/dispatch && echo "builds" || exit 1
rm -f envoy-dispatch dispatch
echo "== the change"; run; a=$?
cp cmd/dispatch/testdata/zz_base_key_fill.go.txt $S/key_fill.go
echo "== control: the base's key_fill.go"; run; b=$?
echo "change exit $a, control exit $b"; [ $a = 0 ] && [ $b != 0 ]
