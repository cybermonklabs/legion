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
version=$(awk '
  { sub(/\/\/.*/, "") }
  $1 == "go" {
    if (NF != 2 || ++go_lines != 1) invalid = 1
    version = $2
  }
  $1 == "toolchain" {
    if (NF != 2 || ++toolchain_lines != 1) invalid = 1
    toolchain = $2
  }
  END {
    if (invalid) exit 1
    if (toolchain != "" && toolchain != "default") {
      if (toolchain !~ /^go/) exit 1
      sub(/^go/, "", toolchain)
      print toolchain
    } else {
      print version
    }
  }
' "$work") || fail "$work has a malformed go or toolchain line"
[ -n "$version" ] || fail "$work names no Go version in a toolchain or go line"
if [[ ! $version =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
  printf -v quoted_version '%q' "$version"
  fail "$work names Go $quoted_version, which has no patch number"
fi
if [ "$output" = true ]; then
  echo "go-version=$version" >>"${GITHUB_OUTPUT:?GITHUB_OUTPUT must name the output file of the step}"
else
  printf '%s\n' "$version"
fi
