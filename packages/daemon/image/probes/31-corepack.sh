#!/bin/sh
# corepack's pnpm and yarn, which a project with no packageManager gets, each at the default the
# image's corepack ships (COREPACK_DEFAULT_TO_LATEST=0 is image ENV): pnpm, yarn, yarnpkg and pnpx
# fetch it from the server npm, at COREPACK_NPM_REGISTRY, where corepack reads the version's registry
# document for the tarball's address, downloads the tarball and holds its bytes to the hash its
# default names. Each answers the version of its row (packages/daemon/image/image.MODULE.bazel's
# corepack_pnpm and corepack_yarn, whose VERSION files are /probe/files/pnpm-VERSION and
# yarn-VERSION); pnpx, which is `pnpm dlx` and takes no --version, names it on its help's first line.
# COREPACK_HOME, TMPDIR and XDG_CONFIG_HOME are in scratch, so nothing lands in the home.
set -eu
scratch="$(mktemp -d)"
export TMPDIR="$scratch" COREPACK_HOME="$scratch/corepack" XDG_CONFIG_HOME="$scratch/config" \
  COREPACK_NPM_REGISTRY="http://127.0.0.1:$PROBE_SERVER_NPM"
pnpm_version="$(cat /probe/files/pnpm-VERSION)"
yarn_version="$(cat /probe/files/yarn-VERSION)"
pnpm="$(pnpm --version)"; echo "pnpm --version: $pnpm"; test "$pnpm" = "$pnpm_version"
yarn="$(yarn --version)"; echo "yarn --version: $yarn"; test "$yarn" = "$yarn_version"
yarnpkg="$(yarnpkg --version)"; echo "yarnpkg --version: $yarnpkg"; test "$yarnpkg" = "$yarn_version"
pnpx --help > "$scratch/pnpx-help"; pnpx="$(sed -n 1p "$scratch/pnpx-help")"; echo "pnpx --help: $pnpx"
test "$pnpx" = "Version $pnpm_version"
rm -rf "$scratch"
