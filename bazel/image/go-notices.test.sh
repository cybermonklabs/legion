#!/usr/bin/env bash
# Tests go-notices.sh, go_notices's action (bazel/image/go_notices.bzl), as the action runs it:
# scripts/go-third-party-notices.sh, with the declared go and go-licenses (the go and go_licenses
# tools), over a workspace of one main module, example.com/fixture, whose one dependency comes
# from a GOPROXY=file:// tree this test writes, with no network.
#
# - The planted case: the dependency, example.com/nolicense, ships no license file, so its license
#   cannot be determined. The action fails, naming the module, and writes no notices.
# - Its control: the same workspace on example.com/withlicense, which ships the MIT license, passes,
#   and the notices name that module, its version and its license.
# - The notices go_notices wrote in the build for agent-secrets (//packages/envoy/cmd/cipher),
#   which links modules of other repositories: the header, the Go standard library's section and a
#   section for each of those modules, each with its license.
#
# Usage: go-notices.test.sh <bsdtar> <agent-secrets's notices>, bsdtar as an rlocation path and
# the notices from the harness's root; go and GO_LICENSES are the tools'.
set -uo pipefail

bsdtar=$TEST_SRCDIR/$1 built=$2
work=$(mktemp -d "${TEST_TMPDIR:-/tmp}/go-notices.XXXXXX")
trap 'chmod -R u+w "$work" 2>/dev/null; rm -rf "$work"' EXIT
failures=0
go_bin=$(go env GOROOT)/bin/go
proxy=$work/proxy

# module <path> [<file> <text>]...: writes version v1.0.0 of the module into the proxy tree, with a
# go.mod and the files given.
module() {
  local path=$1 stage=$work/stage/$1@v1.0.0 files=()
  shift
  mkdir -p "$stage" "$proxy/$path/@v"
  printf 'module %s\n\ngo 1.22\n' "$path" > "$stage/go.mod"
  files+=("$path@v1.0.0/go.mod")
  while [ "$#" -gt 0 ]; do
    printf '%s' "$2" > "$stage/$1"
    files+=("$path@v1.0.0/$1")
    shift 2
  done
  cp "$stage/go.mod" "$proxy/$path/@v/v1.0.0.mod"
  printf '{"Version":"v1.0.0","Time":"2026-01-01T00:00:00Z"}\n' > "$proxy/$path/@v/v1.0.0.info"
  echo v1.0.0 > "$proxy/$path/@v/list"
  (cd "$work/stage" && "$bsdtar" --format=zip -cf "$proxy/$path/@v/v1.0.0.zip" "${files[@]}")
}

mit="MIT License

Copyright (c) 2026 Fixture

Permission is hereby granted, free of charge, to any person obtaining a copy
of this software and associated documentation files (the \"Software\"), to deal
in the Software without restriction, including without limitation the rights
to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
copies of the Software, and to permit persons to whom the Software is
furnished to do so, subject to the following conditions:

The above copyright notice and this permission notice shall be included in all
copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED \"AS IS\", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
SOFTWARE.
"
module example.com/nolicense dep.go $'package nolicense\n\nconst Name = "nolicense"\n'
module example.com/withlicense dep.go $'package withlicense\n\nconst Name = "withlicense"\n' LICENSE "$mit"

# notices <case> <dependency>: a workspace of example.com/fixture, whose main package imports the
# dependency, its go.sum written by go from the proxy, then go-notices.sh over it. Sets status and
# out, and the notices file at $work/<case>/notices.
notices() {
  local name=$1 dependency=$2 tree=$work/$1/tree
  mkdir -p "$tree/fixture" "$tree/scripts" "$tree/tools/pinned/go-licenses"
  printf 'go 1.22\n\nuse ./fixture\n' > "$tree/go.work"
  printf 'module example.com/fixture\n\ngo 1.22\n\nrequire %s v1.0.0\n' "$dependency" > "$tree/fixture/go.mod"
  printf 'package main\n\nimport "%s"\n\nfunc main() { println(%s.Name) }\n' "$dependency" "${dependency##*/}" > "$tree/fixture/main.go"
  (cd "$tree/fixture" && GOWORK=off GOFLAGS=-mod=mod GOPROXY=file://$proxy GOSUMDB=off \
    GOMODCACHE=$work/$name/tidy-mod GOCACHE=$work/$name/tidy-cache "$go_bin" mod tidy) ||
    { echo "FAIL: $name: go mod tidy of the fixture failed"; failures=$((failures + 1)); return 1; }
  cp scripts/go-third-party-notices.sh "$tree/scripts/"
  cp tools/pinned/go-licenses/go.mod "$tree/tools/pinned/go-licenses/"
  (cd "$tree" && find . -type f | sed 's|^\./||' | while read -r f; do printf '%s\t%s\n' "$tree/$f" "$f"; done) > "$work/$name/manifest"
  status=0
  out=$(bash bazel/image/go-notices.sh "$go_bin" "$GO_LICENSES" "$proxy" "$work/$name/manifest" fixture \
    "$work/$name/notices" . 2>&1) || status=$?
}

if notices planted example.com/nolicense; then
  if [ "$status" != 0 ] && [[ $out == *example.com/nolicense* ]] && [ ! -e "$work/planted/notices" ]; then
    echo "ok: a module whose license cannot be determined fails the notices, naming it"
  else
    echo "FAIL: planted: exit $status, notices $( [ -e "$work/planted/notices" ] && echo written || echo absent): $out"
    failures=$((failures + 1))
  fi
fi

if notices control example.com/withlicense; then
  if [ "$status" = 0 ] && grep -q '^example.com/withlicense@v1.0.0$' "$work/control/notices" &&
    grep -q '^License: MIT$' "$work/control/notices"; then
    echo "ok: the same workspace on a module with the MIT license writes its notices"
  else
    echo "FAIL: control: exit $status: $out"
    failures=$((failures + 1))
  fi
fi

modules=$(grep -c '^[a-z0-9.-]*\.[a-z]*/[^ ]*@v[^ ]*$' "$built")
licenses=$(grep -c '^License: ' "$built")
if head -1 "$built" | grep -q '^Third-party software compiled into the Go programs' &&
  grep -q '^Go standard library and runtime go1\.' "$built" && [ "$modules" -gt 0 ] &&
  [ "$licenses" = $((modules + 1)) ]; then
  echo "ok: agent-secrets's notices hold the standard library and $modules modules, each with its license"
else
  echo "FAIL: agent-secrets's notices: $modules module section(s), $licenses license line(s):"
  head -20 "$built"
  failures=$((failures + 1))
fi

[ "$failures" = 0 ] || { echo "go-notices.test.sh: $failures case(s) failed"; exit 1; }
echo "go-notices.test.sh: every case passed"
