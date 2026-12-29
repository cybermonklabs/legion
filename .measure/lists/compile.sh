#!/usr/bin/env bash
# Compiles every package of packages/envoy with its tests, naming all errors, then runs its code rules (cmd/code-rules) over all of them.
set -uo pipefail
out=$(mktemp -d "$TMPDIR/compile.XXXXXX"); root=$(git rev-parse --show-toplevel)
cd "$root/packages/envoy" || exit 1
go build -gcflags=-e ./... >"$out/build.log" 2>&1; echo "BUILD EXIT $?"
go test -exec true -count=1 -run '^$' -vet=off -gcflags=-e ./... >"$out/tests.log" 2>&1; echo "TESTS EXIT $?"
for tag in multiprocess twobuild; do
  packages=$(grep -rlE "^//go:build .*\b$tag\b" --include='*_test.go' . | xargs -r -n1 dirname | sort -u)
  go test -tags "$tag" -exec true -count=1 -run '^$' -vet=off -gcflags=-e $packages >>"$out/tests.log" 2>&1; echo "TESTS WITH $tag EXIT $?"
done
grep -hE '^[^ ]+\.go:[0-9]+' "$out/build.log" "$out/tests.log" | sort -u >"$out/errors.log"; wc -l <"$out/errors.log"
cut -d: -f1 "$out/errors.log" | sort | uniq -c | sort -rn | head -60; head -250 "$out/errors.log" | cut -c1-260
status=0; [ ! -s "$out/errors.log" ] || status=1
if [ -d cmd/code-rules ]; then
go build -o "$out/code-rules" ./cmd/code-rules && go vet -vettool="$out/code-rules" ./... >"$out/lint.log" 2>&1; lint=$?
for tag in multiprocess twobuild; do
  packages=$(grep -rlE "^//go:build .*\b$tag\b" --include='*_test.go' . | xargs -r -n1 dirname | sort -u)
  go vet -vettool="$out/code-rules" -tags "$tag" $packages >>"$out/lint.log" 2>&1 || lint=1
done
echo "LINT EXIT $lint"; grep -hE '^[^ #]+\.go:[0-9]+' "$out/lint.log" | sort -u | head -60 | cut -c1-320; [ "$lint" = 0 ] || { tail -5 "$out/lint.log" | cut -c1-300; }
fi
echo ran >>"$LEGION_E2E_CASE_RECEIPTS"
exit $status
