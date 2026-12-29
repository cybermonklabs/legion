#!/usr/bin/env bash
set -euo pipefail

machine=$(uname -m)
if [ "$machine" != x86_64 ]; then
  echo "codegraph-text-test.sh: the image's CodeGraph CLI is its linux-x64 package, and this machine is $machine" >&2
  exit 2
fi
outputs() {
  local marker
  marker=$(readlink -e "$TEST_SRCDIR/${1%/*}/store/.root") || {
    echo "codegraph-text-test.sh: no declared install outputs beside $1" >&2
    exit 2
  }
  printf '%s\n' "${marker%/*}"
}
plugin_deps=$(outputs "${CODEGRAPH_PLUGIN_MEMBERS:?}")
cli_deps=$(outputs "${CODEGRAPH_CLI_MEMBERS:?}")
scratch=$(mktemp -d "${TEST_TMPDIR:?}/codegraph-text.XXXXXX")
export HOME="$scratch" TMPDIR="$scratch" BUN_INSTALL_CACHE_DIR="$scratch/bun-cache" XDG_CACHE_HOME="$scratch/cache"
export CODEGRAPH_PLUGIN="$plugin_deps/node_modules/@bopstack/pi-codegraph"
export CODEGRAPH_CLI_ROOT="$cli_deps/node_modules/@colbymchenry/codegraph-linux-x64"
exec "$TEST_SRCDIR/$BUN" test --no-install ./docker/omp-plugins/codegraph-text.test.ts "$@"
