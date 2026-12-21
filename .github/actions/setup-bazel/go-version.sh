#!/usr/bin/env bash
# go-version.sh: prints the Go version go.work names, as rules_go's go_sdk.from_file reads it
# (`MODULE.bazel#go_sdk.from_file`): its toolchain line, else its go line, without the "go".
# With --output it writes `go-version=<version>` to $GITHUB_OUTPUT instead, the output
# actions/setup-go gives, so a Go cache key that names the version reads the same text in a job
# that runs no setup-go as in a fill that does. host-go.sh holds Bazel's SDK to the same version.
#
# A version with no patch number (go 1.27) fails: go.dev serves no archive of that
# name, and setup-go would report the patch release it installed, not the line's text.
#
# Usage: go-version.sh [--output] [go.work]   (default: $GITHUB_WORKSPACE/go.work)
. "$(dirname "${BASH_SOURCE[0]}")/../../scripts/ci-log-command.sh" || exit "$?"
set -euo pipefail

fail() {
  { printf '%s' "go-version: $*" | ci_log_command error || exit "$?"; }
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
