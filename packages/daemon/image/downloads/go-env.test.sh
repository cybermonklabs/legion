#!/usr/bin/env bash
# Tests go-env.sh, the go_env genrule's command (BUILD.bazel), over go.env files it writes. A
# go.env of the SDK's shape gets the warm module cache's GOPROXY line in place of its own and
# CGO_ENABLED=0 after its last line, every other line kept. A planted go.env whose only GOPROXY= is
# inside a comment is refused, naming the file, and no go.env is written.
#
# Usage: go-env.test.sh, from the harness's root.
set -uo pipefail

work=$(mktemp -d "${TEST_TMPDIR:-/tmp}/go-env.XXXXXX")
trap 'rm -rf "$work"' EXIT
failures=0
script=packages/daemon/image/downloads/go-env.sh
warm='GOPROXY=file:///home/legion/go/pkg/mod/cache/download|https://proxy.golang.org|direct'

printf '%s\n' '# Use the Go module mirror and checksum database by default.' \
  'GOPROXY=https://proxy.golang.org,direct' 'GOSUMDB=sum.golang.org' '' 'GOTOOLCHAIN=auto' > "$work/stock"
printf '%s\n' '# Use the Go module mirror and checksum database by default.' "$warm" \
  'GOSUMDB=sum.golang.org' '' 'GOTOOLCHAIN=auto' 'CGO_ENABLED=0' > "$work/want"
if out=$(bash "$script" "$work/stock" "$work/out" 2>&1) && diff "$work/want" "$work/out" > "$work/diff"; then
  echo "ok: the SDK's GOPROXY line becomes the warm module cache's, and CGO_ENABLED=0 follows the last line"
else
  echo "FAIL: the go.env written from the SDK's shape is not the wanted one: $out"
  cat "$work/diff" 2>/dev/null
  failures=$((failures + 1))
fi

printf '%s\n' '# GOPROXY=https://proxy.golang.org,direct is the default.' 'GOSUMDB=sum.golang.org' > "$work/planted"
status=0
out=$(bash "$script" "$work/planted" "$work/refused" 2>&1) || status=$?
if [ "$status" != 0 ] && [[ $out == *"$work/planted"* ]] && [[ $out == *GOPROXY=* ]] && [ ! -e "$work/refused" ]; then
  echo "ok: a go.env with no GOPROXY= line is refused, naming it: $out"
else
  echo "FAIL: a go.env with no GOPROXY= line gave exit $status, output '$out', and $( [ -e "$work/refused" ] && echo 'a' || echo 'no') go.env"
  failures=$((failures + 1))
fi

[ "$failures" = 0 ] || { echo "go-env.test.sh: $failures case(s) failed"; exit 1; }
echo "go-env.test.sh: every case passed"
