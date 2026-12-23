#!/usr/bin/env bash
set -euo pipefail

fail() { echo "go-build-cache.test.sh: $*" >&2; exit 1; }

cc_id=$TEST_SRCDIR/$1
cc_script=$TEST_SRCDIR/$2
case $(command -v go) in "$TEST_SRCDIR"/*) ;; *) fail "go is not a declared runfile" ;; esac
case $GOCACHE in "$TEST_TMPDIR"/*) ;; *) fail "GOCACHE is outside TEST_TMPDIR: $GOCACHE" ;; esac
case $GOMODCACHE in
  /tmp/legion-go-modcache | "$TEST_TMPDIR"/*) ;;
  *) fail "GOMODCACHE is neither private nor the sandbox's stable path: $GOMODCACHE" ;;
esac
[[ -z $(ls -A "$GOMODCACHE") ]] || fail "module cache is not empty: $GOMODCACHE"
if [[ -n ${LEGION_TEST_SANDBOX:-} && $GOMODCACHE != /tmp/legion-go-modcache ]]; then
  fail "${LEGION_TEST_SANDBOX}: GOMODCACHE is $GOMODCACHE, want /tmp/legion-go-modcache"
fi

case $LEGION_GO_CACHE in "$TEST_SRCDIR"/*) ;; *) fail "the build cache is not a declared runfile" ;; esac
entry=$(find -L "$LEGION_GO_CACHE" -name '*-d' -print -quit)
[[ -n $entry ]] || fail "the shared build cache has no entry"
copied=$(find . -name "${entry##*/}" -print -quit)
[[ -z $copied ]] || fail "the harness copied a cache entry into its source tree: $copied"
keyed=$(cat "$cc_id")
here=$(bash "$cc_script")
[[ -n $keyed && $keyed == "$here" ]] || fail "compiler identity differs: expected '$keyed', got '$here'"

served=(net/http)
if [[ $GOMODCACHE == /tmp/legion-go-modcache ]]; then
  served+=(github.com/jackc/pgx/v5/pgxpool)
fi
for package in "${served[@]}"; do
  out=$(go build -x "$package" 2>&1) || fail "go build $package failed: $out"
  if grep -q '/compile ' <<<"$out"; then
    fail "go build $package compiled instead of reusing the seed: $out"
  fi
done
out=$(go build -x -gcflags=-N net/http 2>&1) || fail "go build -gcflags=-N net/http failed: $out"
grep -q '/compile ' <<<"$out" || fail "changing the compiler flags did not show a compiler invocation: $out"
printf 'cache hits: %s; changed compiler flags caused a compile\n' "${served[*]}"
