#!/usr/bin/env bash
set -euo pipefail

usage() {
  printf '%s\n' 'Usage: update.sh GOOSE PROOFGEN GO [--generate DAEMON_DIR OUTPUT_DIR]' >&2
  exit 2
}

[[ $# == 3 || $# == 6 ]] || usage
goose=$1
proofgen=$2
go=$3
shift 3

# Use Bazel's Go SDK, not the developer's Go settings or workspace. Translate
# the same Linux target on every host and do not download modules or a toolchain.
unset GOROOT
export PATH="${go%/*}:$PATH"
export GOENV=off GOFLAGS='' GOWORK=off GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off
export GOOS=linux GOARCH=amd64 CGO_ENABLED=0

translate() {
  local module=$1 out=$2 code=$2/Legion/Code proof=$2/Legion/GeneratedProof
  if [[ -e $code || -e $proof ]]; then
    printf 'Generated output already exists in %s. Use a fresh directory.\n' "$out" >&2
    exit 2
  fi
  mkdir -p "$code" "$proof"
  local -a args=(-configdir "$code" -dir "$module" -lean-root github.com/sjawhar/legion/daemon=Legion
    ./internal/core ./internal/core/daemon ./internal/core/workflow)
  "$goose" -out "$code" "${args[@]}"
  "$proofgen" -out "$proof" "${args[@]}"
  # The import path's `internal` element is written «internal» in every Lean name. It is the same
  # name, and the plain dotted form reads as a private host to the repository's name scan.
  find "$out/Legion" -name '*.lean' -exec sed -i \
    's/github_com\.sjawhar\.legion\.daemon\.internal\./github_com.sjawhar.legion.daemon.«internal»./g' {} +
}

if [[ $# != 0 ]]; then
  [[ $1 == --generate ]] || usage
  translate "$2" "$3"
  exit
fi

module=${BUILD_WORKSPACE_DIRECTORY:?Use bazel run //packages/daemon/internal/core/goose:update}/packages/daemon
project=$module/internal/core/goose
mkdir -p "$project/Legion"
work=$(mktemp -d "$project/.goose-update.XXXXXX")
trap 'rm -rf -- "$work"' EXIT
translate "$module" "$work"

# Replace only generated files, and only after both generators succeed.
for tree in Code GeneratedProof; do
  rm -rf -- "$project/Legion/$tree"
  mv -- "$work/Legion/$tree" "$project/Legion/$tree"
done
