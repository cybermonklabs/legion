#!/usr/bin/env bash
# go-version.sh: prints the Go version the root go.mod names, as rules_go's go_sdk.from_file reads it
# (`MODULE.bazel#go_sdk.from_file`): its toolchain line, else its go line, without the "go".
# With --output it writes `go-version=<version>` to $GITHUB_OUTPUT instead, the output
# actions/setup-go gives, so a Go cache key that names the version reads the same text in a job
# that runs no setup-go as in a fill that does. host-go.sh holds Bazel's SDK to the same version.
#
# A version with no patch number (go 1.27) fails: go.dev serves no archive of that
# name, and setup-go would report the patch release it installed, not the line's text.
#
# Usage: go-version.sh [--output] [go.mod]   (default: $GITHUB_WORKSPACE/go.mod)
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
  module=$1
else
  module="${GITHUB_WORKSPACE:?GITHUB_WORKSPACE must name the checkout}/go.mod"
fi
[ -f "$module" ] || fail "there is no $module, which names the Go of Bazel's SDK"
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
' "$module") || fail "$module has a malformed go or toolchain line"
[ -n "$version" ] || fail "$module names no Go version in a toolchain or go line"
if [[ ! $version =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
  printf -v quoted_version '%q' "$version"
  fail "$module names Go $quoted_version, which has no patch number"
fi
if [ "$output" = true ]; then
  echo "go-version=$version" >>"${GITHUB_OUTPUT:?GITHUB_OUTPUT must name the output file of the step}"
else
  printf '%s\n' "$version"
fi
