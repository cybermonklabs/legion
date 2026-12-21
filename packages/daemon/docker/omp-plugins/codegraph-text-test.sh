#!/usr/bin/env bash
# The run of //packages/daemon:codegraph_text_test: codegraph-text.test.ts against the CodeGraph
# plugin and CLI as the worker image installs them, each from its committed lockfile at Bazel's
# fetch (MODULE.bazel's codegraph_plugin_deps and codegraph_cli_deps). Their declared archives are
# extracted into separate test-owned directories, preserving their node_modules links. The image
# ships the CLI's linux-x64 package, so the run needs an x86_64 machine. HOME, TMPDIR and the
# caches point into the test's own temporary directory.
#
# Usage (the target writes it): codegraph-text-test.sh, from packages/daemon, with
# CODEGRAPH_PLUGIN_ARCHIVE, CODEGRAPH_CLI_ARCHIVE and BUN the runfiles paths of the two install
# archives and the pinned Bun; tar on PATH is the declared tool.
set -euo pipefail

machine=$(uname -m)
if [ "$machine" != x86_64 ]; then
  echo "codegraph-text-test.sh: the image's CodeGraph CLI is its linux-x64 package, and this machine is $machine" >&2
  exit 2
fi
scratch=$(mktemp -d "${TEST_TMPDIR:?}/codegraph-text.XXXXXX")
plugin_deps=$scratch/plugin
cli_deps=$scratch/cli
mkdir -p "$plugin_deps" "$cli_deps"
LC_ALL=C TAR_OPTIONS= tar -xf "$TEST_SRCDIR/${CODEGRAPH_PLUGIN_ARCHIVE:?}" -C "$plugin_deps"
LC_ALL=C TAR_OPTIONS= tar -xf "$TEST_SRCDIR/${CODEGRAPH_CLI_ARCHIVE:?}" -C "$cli_deps"
export HOME="$scratch" TMPDIR="$scratch" BUN_INSTALL_CACHE_DIR="$scratch/bun-cache" XDG_CACHE_HOME="$scratch/cache"
export CODEGRAPH_PLUGIN="$plugin_deps/node_modules/@bopstack/pi-codegraph"
export CODEGRAPH_CLI_ROOT="$cli_deps/node_modules/@colbymchenry/codegraph-linux-x64"
exec "$TEST_SRCDIR/$BUN" test --no-install ./docker/omp-plugins/codegraph-text.test.ts
