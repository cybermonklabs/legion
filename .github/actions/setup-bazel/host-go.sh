#!/usr/bin/env bash
set -euo pipefail

fail() {
  echo "::error::setup-bazel host-go: $*" >&2
  exit 1
}

started=$(date +%s%N)
want=$(bash "$(dirname "${BASH_SOURCE[0]}")/go-version.sh")

unset ACTIONS_ID_TOKEN_REQUEST_TOKEN ACTIONS_ID_TOKEN_REQUEST_URL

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
goroot="$output_base/external/$sdk"
go="$goroot/bin/go"
[ -f "$go" ] && [ -x "$go" ] || fail "Bazel's Go SDK $sdk holds no executable bin/go at $go"
have=$(GOTOOLCHAIN=local "$go" env GOVERSION) || fail "$go env GOVERSION failed"
[ "$have" = "go$want" ] || fail "Bazel's Go SDK at $go is ${have:-no Go version}, and go.work names go$want"
resolved=$(GOTOOLCHAIN=local "$go" env GOROOT)
gopath=$(GOTOOLCHAIN=local "$go" env GOPATH)
[ "$resolved/bin/go" -ef "$go" ] || fail "$go env GOROOT is $resolved, whose bin/go is not $go"
[ -n "$gopath" ] || fail "$go env GOPATH is empty"
mkdir -p "$gopath/bin"

{
  echo "GOTOOLCHAIN=local"
  echo "GOROOT=$goroot"
} >>"${GITHUB_ENV:?GITHUB_ENV must name the env file of the runner}"
{
  echo "$goroot/bin"
  echo "$gopath/bin"
} >>"${GITHUB_PATH:?GITHUB_PATH must name the path file of the runner}"
elapsed_ms=$((($(date +%s%N) - started) / 1000000))
echo "setup-bazel: host go $have from Bazel's Go SDK at $goroot (GOROOT), GOTOOLCHAIN=local, in $elapsed_ms ms"
