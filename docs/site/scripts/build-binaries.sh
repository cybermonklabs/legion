#!/usr/bin/env bash
# Builds the Go binaries the reference generators run, into the directory named as the only
# argument. scripts/generate.ts calls this before any generator and puts that directory first on
# each generator's PATH, so a generator runs `legion`, `envoy-dispatch`, `envoy-broker`,
# `agent-secrets`, `agent-secrets-helper` or `broker-refgen` by name and documents the code at this
# commit.
#
# With DOCS_SITE_BINARIES set, it builds nothing and copies them from that directory, which
# //docs/site:build names: Bazel built them there (docs/site/BUILD.bazel, :reference_binaries), so
# the target's key holds their bytes and the run needs no host go.
#
# This file and :reference_binaries are the places the docs build names a Go module path or
# command package: when a module moves, change both.
#
# Usage: [DOCS_SITE_BINARIES=<dir>] docs/site/scripts/build-binaries.sh <bin dir>
set -euo pipefail

if [[ $# -ne 1 ]]; then
  echo "usage: $0 <bin dir>" >&2
  exit 2
fi
bin=$(realpath -m "$1")
root=$(cd "$(dirname "$0")/../../.." && pwd)
names=(legion envoy-dispatch envoy-broker agent-secrets agent-secrets-helper broker-refgen)

mkdir -p "$bin"
if [[ -n "${DOCS_SITE_BINARIES:-}" ]]; then
  for name in "${names[@]}"; do
    # install, not cp: Bazel's outputs are read-only, and so is the copy an earlier run left.
    install -m 0755 "$DOCS_SITE_BINARIES/$name" "$bin/$name"
  done
  echo "copied ${names[*]} from $DOCS_SITE_BINARIES into $bin"
  exit 0
fi

# The Go coordinator.
legion_module=packages/daemon
envoy_module=packages/envoy

go -C "$root/$legion_module" build -o "$bin/legion" ./cmd/legion
go -C "$root/$envoy_module" build -o "$bin/envoy-dispatch" ./cmd/dispatch
go -C "$root/$envoy_module" build -o "$bin/envoy-broker" ./cmd/cipherd
go -C "$root/$envoy_module" build -o "$bin/agent-secrets" ./cmd/cipher
go -C "$root/$envoy_module" build -o "$bin/agent-secrets-helper" ./cmd/cipher-helper
go -C "$root/$envoy_module" build -o "$bin/broker-refgen" ./cmd/cipher-refgen
echo "built ${names[*]} into $bin"
