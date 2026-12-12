#!/usr/bin/env bash
# host-go.sh: makes the Go SDK Bazel already uses the job's host go, what actions/setup-go does
# with the same Go and no download of its own.
#
# rules_go's go_sdk extension takes its version from go.work (MODULE.bazel's go_sdk.from_file) and
# fetches that go.dev archive into Bazel's output base, from the repository cache setup-bazel
# restored before this step. rules_go's go_bin_for_host target (go/tools/go_bin_runner, the go
# binary of the Go toolchain resolved for the host, which `bazel run @rules_go//go` runs) names that
# SDK's bin/go; the query fetches the SDK and builds nothing. A job whose tests build Go under Bazel
# fetches the same SDK for its first test anyway, so here it is only fetched first.
#
# Then, as setup-go does: GOTOOLCHAIN=local into $GITHUB_ENV, the SDK's bin and `go env GOPATH`'s
# bin onto $GITHUB_PATH (the GOPATH bin first, as setup-go leaves them), and the version, without
# its "go", as the step output go-version, the string setup-go's go-version output gives, so a
# cache key that names the Go version is the one a setup-go job saved.
#
# The SDK must be the Go go.work names (its toolchain line, else its go line, as rules_go reads it):
# a query that names no file, more than one, a file that is not an executable go, or a go of
# another version fails the step, naming what it found.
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
# the server this query starts serves the job's later commands: neither holds the OIDC request.
unset ACTIONS_ID_TOKEN_REQUEST_TOKEN ACTIONS_ID_TOKEN_REQUEST_URL
query=$(bazel cquery --config=ci --output=files @rules_go//go/tools/go_bin_runner:go_bin_for_host) ||
  fail "bazel cquery of @rules_go//go/tools/go_bin_runner:go_bin_for_host failed (its output is above)"
[ -n "$query" ] ||
  fail "bazel cquery of @rules_go//go/tools/go_bin_runner:go_bin_for_host named no file, not the one go of Bazel's Go SDK"
mapfile -t files <<<"$query"
named=$(printf "'%s', " "${files[@]}")
[ "${#files[@]}" -eq 1 ] ||
  fail "bazel cquery of @rules_go//go/tools/go_bin_runner:go_bin_for_host named ${#files[@]} files (${named%, }), not the one go of Bazel's Go SDK"
output_base=$(bazel info --config=ci output_base) || fail "bazel info output_base failed (its output is above)"
go="$output_base/${files[0]}"
[ "${go##*/}" = go ] && [ -f "$go" ] && [ -x "$go" ] ||
  fail "Bazel's Go SDK names $go as its go, which is no executable go"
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
