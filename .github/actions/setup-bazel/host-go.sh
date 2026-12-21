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
# the output base with `bazel info`: none of the three loads or analyses a target, so they add no
# analysis that a later command would discard. They pass no startup option, so the server they
# start takes the rc startup line every later Bazel command of the job takes, and none replaces it.
#
# Then, as setup-go does: GOTOOLCHAIN=local into $GITHUB_ENV, and the SDK's bin and `go env
# GOPATH`'s bin onto $GITHUB_PATH (the GOPATH bin first, as setup-go leaves them). GOROOT goes into
# $GITHUB_ENV as the SDK repository's path under the output base, external/<repository>, not the
# path it resolves to: go takes its root from its executable's resolved path, which a repository
# contents cache moves to a new directory with each entry, and GOROOT is in each test's key
# (.bazelrc's test:ci --test_env=GOROOT), so the keys would change with each entry.
#
# The SDK must be the Go go.work names (go-version.sh reads it): a repository map that names no
# repository it should, a defs.bzl that names no SDK, an SDK whose bin/go is no executable go, or a
# go of another version fails the step, naming what it found.
. "$(dirname "${BASH_SOURCE[0]}")/../../scripts/ci-log-command.sh" || exit "$?"
set -euo pipefail
# shellcheck source=.github/scripts/ci-log-guard.sh
. "$(dirname "${BASH_SOURCE[0]}")/../../scripts/ci-log-guard.sh"
# shellcheck source=.github/scripts/ci-file-command.sh
. "$(dirname "${BASH_SOURCE[0]}")/../../scripts/ci-file-command.sh"

fail() {
  { printf '%s' "setup-bazel host-go: $*" | ci_log_command error || exit "$?"; }
  exit 1
}

started=$(date +%s%N)
want=$(bash "$(dirname "${BASH_SOURCE[0]}")/go-version.sh")

# Bazel writes its client's environment into the build events of a command that writes them, and
# a server these commands start serves the job's later commands: neither holds the OIDC request.
unset ACTIONS_ID_TOKEN_REQUEST_TOKEN ACTIONS_ID_TOKEN_REQUEST_URL

# mapped <repository> <name>: the canonical name that <repository>'s repository map gives <name>.
# The map is one JSON object of names to canonical names, neither of which holds a quote.
mapped() {
  local map
  map=$(ci_log_guard_stderr bazel mod --lockfile_mode=error dump_repo_mapping "$1") ||
    fail "bazel mod dump_repo_mapping '$1' failed (its output is above)"
  [[ $map =~ \"$2\":\"([^\"]+)\" ]] ||
    fail "the repository map of '${1:-the main repository}' names no $2"
  printf '%s' "${BASH_REMATCH[1]}"
}

fetch() {
  ci_log_guard bazel fetch --config=ci --repo="@@$1" ||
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

ci_file_env GOTOOLCHAIN local
ci_file_env GOROOT "$goroot"
ci_file_path "$goroot/bin"
ci_file_path "$gopath/bin"
elapsed_ms=$((($(date +%s%N) - started) / 1000000))
echo "setup-bazel: host go $have from Bazel's Go SDK at $goroot (GOROOT), GOTOOLCHAIN=local, in $elapsed_ms ms"
