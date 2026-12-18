#!/usr/bin/env bash
# Builds the Go binaries the reference generators run, into the directory named as the only
# argument. scripts/generate.ts calls this before any generator and puts that directory first on
# each generator's PATH, so a generator runs `legion`, `envoy-dispatch`, `envoy-broker`,
# `agent-secrets`, `agent-secrets-helper` or `broker-refgen` by name and documents the code at this
# commit.
#
# This file and //docs/site:commands (docs/site/BUILD.bazel) are the two places the docs build
# names a Go module path or command package: when a module moves, change both.
#
# Under Bazel, //docs/site:build names in DOCS_SITE_COMMANDS the directory of the six that Bazel
# built (//docs/site:commands, a runfile path its runfiles resolve), and this script links each
# from there instead of building it, so the build compiles nothing and reads no module cache.
#
# Usage: docs/site/scripts/build-binaries.sh <bin dir>
set -euo pipefail

if [[ $# -ne 1 ]]; then
  echo "usage: $0 <bin dir>" >&2
  exit 2
fi
bin=$(realpath -m "$1")
root=$(cd "$(dirname "$0")/../../.." && pwd)
commands=(legion envoy-dispatch envoy-broker agent-secrets agent-secrets-helper broker-refgen)

mkdir -p "$bin"
if [[ -n ${DOCS_SITE_COMMANDS:-} ]]; then
  built=$DOCS_SITE_COMMANDS
  if [[ $built != /* ]]; then
    built=${TEST_SRCDIR:?a relative DOCS_SITE_COMMANDS is a runfile path, which needs TEST_SRCDIR}/$built
  fi
  for command in "${commands[@]}"; do
    [[ -x $built/$command ]] || { echo "$0: DOCS_SITE_COMMANDS ($built) holds no executable $command" >&2; exit 1; }
    ln -sf "$built/$command" "$bin/$command"
  done
  echo "linked ${commands[*]} from $built into $bin"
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
echo "built ${commands[*]} into $bin"
