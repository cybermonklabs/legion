#!/usr/bin/env bash
# A version with no patch number (go 1.27) fails: go.dev serves no archive of that
# name, and setup-go would report the patch release it installed, not the line's text.
set -euo pipefail

fail() {
  echo "::error::go-version: $*" >&2
  exit 1
}

output=false
if [ "${1:-}" = --output ]; then
  output=true
  shift
fi
if [ "$#" -gt 0 ]; then
  work=$1
else
  work="${GITHUB_WORKSPACE:?GITHUB_WORKSPACE must name the checkout}/go.work"
  [ -e "$work" ] || work="$GITHUB_WORKSPACE/go.mod"
fi
[ -f "$work" ] || fail "there is no $work, which names the Go of Bazel's SDK"
version=$(sed -n 's/^toolchain go\([^[:space:]]*\)[[:space:]]*$/\1/p' "$work")
[ -n "$version" ] || version=$(sed -n 's/^go \([^[:space:]]*\)[[:space:]]*$/\1/p' "$work")
[ -n "$version" ] || fail "$work names no Go version in a toolchain or go line"
[[ $version =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] || fail "$work names Go $version, which has no patch number"
if [ "$output" = true ]; then
  echo "go-version=$version" >>"${GITHUB_OUTPUT:?GITHUB_OUTPUT must name the output file of the step}"
else
  printf '%s\n' "$version"
fi
