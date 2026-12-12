#!/usr/bin/env bash
# host-go.sh: makes the Go SDK Bazel already uses the job's host go, what actions/setup-go does
# with the same Go and no download of its own.
#
# rules_go's go_sdk extension takes its version from go.work (`MODULE.bazel#go_sdk.from_file`) and
# fetches that go.dev archive into Bazel's output base, from the repository cache setup-bazel
# restored before this step. The extension also writes the repository go_host_compatible_sdk_label,
# whose defs.bzl names the first SDK that runs on the host (rules_go's go/private/extensions.bzl,
# host_compatible_toolchain; Gazelle reads the same file). This script finds that repository and
# the SDK's through `bazel mod dump_repo_mapping`, fetches both with `bazel fetch --repo` and reads
# the output base with `bazel info`: none of the three loads or analyses a target, so the Bazel
# server it starts carries no analysis that a later command would discard.
#
# Each of these commands reads ~/.bazelrc, where setup-bazel writes the job's startup-flags as a
# startup line, as every later Bazel command of the job does, so they all take the server this
# step starts rather than replacing it.
#
# Then, as setup-go does: GOTOOLCHAIN=local into $GITHUB_ENV, the SDK's bin and `go env GOPATH`'s
# bin onto $GITHUB_PATH (the GOPATH bin first, as setup-go leaves them), and the version, without
# its "go", as the step output go-version, the string setup-go's go-version output gives, so a
# cache key that names the Go version is the one a setup-go job saved.
#
# The SDK must be the Go go.work names (its toolchain line, else its go line, as rules_go reads it):
# a repository map that names no repository it should, a defs.bzl that names no SDK, an SDK whose
# bin/go is no executable go, or a go of another version fails the step, naming what it found.
set -euo pipefail

fail() {
  echo "::error::setup-bazel host-go: $*" >&2
  exit 1
}

started=$(date +%s%N)
work="${GITHUB_WORKSPACE:?GITHUB_WORKSPACE must name the checkout}/go.work"
[ -f "$work" ] || fail "the checkout has no go.work, which names the Go of Bazel's SDK"
want=$(sed -n 's/^toolchain go\([0-9][0-9.a-z]*\)$/\1/p' "$work")
[ -n "$want" ] || want=$(sed -n 's/^go \([0-9][0-9.a-z]*\)$/\1/p' "$work")
[ -n "$want" ] || fail "go.work names no Go version in a toolchain or go line"

# Bazel writes its client's environment into the build events of a command that writes them, and
# the server this step starts serves the job's later commands: neither holds the OIDC request.
unset ACTIONS_ID_TOKEN_REQUEST_TOKEN ACTIONS_ID_TOKEN_REQUEST_URL

# mapped <repository> <name>: the canonical name that <repository>'s repository map gives <name>.
# The map is one JSON object of names to canonical names, neither of which holds a quote.
mapped() {
  local map
  map=$(bazel mod --lockfile_mode=error dump_repo_mapping "$1") ||
    fail "bazel mod dump_repo_mapping '$1' failed (its output is above)"
  [[ $map =~ \"$2\":\"([^\"]+)\" ]] ||
    fail "the repository map of '${1:-the main repository}' names no $2"
  printf '%s' "${BASH_REMATCH[1]}"
}

fetch() {
  bazel fetch --config=ci --repo="@@$1" ||
    fail "bazel fetch --repo=@@$1 failed (its output is above)"
}

rules_go=$(mapped '' rules_go)
label_repo=$(mapped "$rules_go" go_host_compatible_sdk_label)
fetch "$label_repo"
output_base=$(bazel info --config=ci output_base) ||
  fail "bazel info output_base failed (its output is above)"
defs="$output_base/external/$label_repo/defs.bzl"
[ -f "$defs" ] || fail "bazel fetch --repo=@@$label_repo left no $defs"
sdk_name=$(sed -n 's|^HOST_COMPATIBLE_SDK = Label("@\([^/"]*\)//:host_compatible_root_file")$|\1|p' "$defs")
[ -n "$sdk_name" ] || fail "$defs names no host-compatible Go SDK"
sdk=$(mapped "$label_repo" "$sdk_name")
fetch "$sdk"
go="$output_base/external/$sdk/bin/go"
[ -f "$go" ] && [ -x "$go" ] || fail "Bazel's Go SDK $sdk holds no executable bin/go at $go"
have=$(GOTOOLCHAIN=local "$go" env GOVERSION) || fail "$go env GOVERSION failed"
[ "$have" = "go$want" ] || fail "Bazel's Go SDK at $go is ${have:-no Go version}, and go.work names go$want"
goroot=$(GOTOOLCHAIN=local "$go" env GOROOT)
gopath=$(GOTOOLCHAIN=local "$go" env GOPATH)
[ "$goroot/bin/go" -ef "$go" ] || fail "$go env GOROOT is $goroot, whose bin/go is not $go"
[ -n "$gopath" ] || fail "$go env GOPATH is empty"
mkdir -p "$gopath/bin"

echo "GOTOOLCHAIN=local" >>"${GITHUB_ENV:?GITHUB_ENV must name the env file of the runner}"
{
  echo "$goroot/bin"
  echo "$gopath/bin"
} >>"${GITHUB_PATH:?GITHUB_PATH must name the path file of the runner}"
echo "go-version=$want" >>"${GITHUB_OUTPUT:?GITHUB_OUTPUT must name the output file of the step}"
elapsed_ms=$((($(date +%s%N) - started) / 1000000))
echo "setup-bazel: host go $have from Bazel's Go SDK at $goroot, in $elapsed_ms ms"
