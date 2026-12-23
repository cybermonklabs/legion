#!/usr/bin/env bash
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
work=${1:-"${GITHUB_WORKSPACE:?GITHUB_WORKSPACE must name the checkout}/go.work"}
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
