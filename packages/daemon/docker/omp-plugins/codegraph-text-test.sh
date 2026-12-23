#!/usr/bin/env bash
# The run of //packages/daemon:codegraph_text_test: codegraph-text.test.ts against the CodeGraph
# plugin and CLI as the worker image installs them, each from its committed lockfile at Bazel's
# fetch (MODULE.bazel's codegraph_plugin_deps and codegraph_cli_deps), so the run reads no network
# and Bazel reruns it only when the lockfiles, the patch or the test files change. The image ships
# the CLI's linux-x64 package, so the run needs an x86_64 machine. HOME, TMPDIR and the caches
# point into the test's own temporary directory, and both installed trees are only read.
#
# Usage (the target writes it): codegraph-text-test.sh, from packages/daemon, with
# CODEGRAPH_PLUGIN_MANIFEST, CODEGRAPH_CLI_MANIFEST and BUN the runfiles paths of the two
# installs' package.json and of the pinned Bun.
set -euo pipefail

machine=$(uname -m)
if [ "$machine" != x86_64 ]; then
  echo "codegraph-text-test.sh: the image's CodeGraph CLI is its linux-x64 package, and this machine is $machine" >&2
  exit 2
fi
installed() { dirname "$(readlink -e "$TEST_SRCDIR/$1")"; }
plugin_deps=$(installed "$CODEGRAPH_PLUGIN_MANIFEST")
cli_deps=$(installed "$CODEGRAPH_CLI_MANIFEST")
scratch=$(mktemp -d "${TEST_TMPDIR:?}/codegraph-text.XXXXXX")
export HOME="$scratch" TMPDIR="$scratch" BUN_INSTALL_CACHE_DIR="$scratch/bun-cache" XDG_CACHE_HOME="$scratch/cache"
export CODEGRAPH_PLUGIN="$plugin_deps/node_modules/@bopstack/pi-codegraph"
export CODEGRAPH_CLI_ROOT="$cli_deps/node_modules/@colbymchenry/codegraph-linux-x64"
exec "$TEST_SRCDIR/$BUN" test ./docker/omp-plugins/codegraph-text.test.ts "$@"
