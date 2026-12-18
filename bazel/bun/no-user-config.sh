#!/usr/bin/env -S -i /bin/bash
# shellcheck shell=bash
# Runs a command with an allowlisted environment and no user's configuration. Every Bun command of
# the repository rules of bazel/bun/repositories.bzl runs through it, executed directly, so its
# first line is the launch: env -i starts bash with an empty environment, so bash reads no BASH_ENV
# startup file and imports no exported function. The command gets PATH=/usr/bin:/bin; HOME,
# XDG_CONFIG_HOME and XDG_CACHE_HOME all the directory the caller names (Bun reads a global
# .bunfig.toml from $XDG_CONFIG_HOME before $HOME); TMPDIR, its tmp/; and each NAME=value the
# caller lists before --; and nothing else. So no setting of whoever ran Bazel reaches it, whatever
# its name: not BUN_OPTIONS naming a .bunfig.toml, not NPM_CONFIG_USERCONFIG or
# npm_config_userconfig naming an .npmrc, not BUN_INSTALL_CACHE_DIR, nor one no list here names.
# no-user-config.test.sh plants a setting on each route it knows around it and holds it to them.
#
# Usage: no-user-config.sh <directory> [<NAME>=<value>...] -- <command> [<argument>...]
set -euo pipefail

usage() {
  echo 'usage: no-user-config.sh <directory> [<NAME>=<value>...] -- <command> [<argument>...]' >&2
  exit 2
}

export PATH=/usr/bin:/bin
[ "$#" -ge 1 ] || usage
home=$1
shift
assignments=()
while [ "$#" -gt 0 ] && [ "$1" != -- ]; do
  [[ $1 =~ ^[A-Za-z_][A-Za-z0-9_]*= ]] || usage
  assignments+=("$1")
  shift
done
[ "${1:-}" = -- ] || usage
shift
[ "$#" -gt 0 ] || usage
mkdir -p "$home/tmp"
export HOME=$home XDG_CONFIG_HOME=$home XDG_CACHE_HOME=$home TMPDIR=$home/tmp
for assignment in ${assignments[@]+"${assignments[@]}"}; do
  export "${assignment?}"
done
exec "$@"
