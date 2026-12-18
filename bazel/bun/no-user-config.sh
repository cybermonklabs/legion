#!/usr/bin/env -S -i /bin/bash
# shellcheck shell=bash
# Runs a command with no user's configuration. Every Bun command of the repository rules of
# bazel/bun/repositories.bzl runs through it, executed directly, so its first line is the launch:
# env -i starts bash with an empty environment. So bash reads no BASH_ENV startup file, imports no
# exported function, and the command inherits no variable of the caller's: no NPM_CONFIG_USERCONFIG
# or npm_config_* naming an .npmrc, no BUN_CONFIG_* or BUN_INSTALL_CACHE_DIR, none of which an
# install should take from whoever ran Bazel. The command gets PATH=/usr/bin:/bin, HOME,
# XDG_CONFIG_HOME and XDG_CACHE_HOME all the directory the caller names (Bun reads a global
# .bunfig.toml from $XDG_CONFIG_HOME before $HOME), and each NAME=value the caller lists before --.
# no-user-config.test.sh plants each of those user settings around it and holds it to them.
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
mkdir -p "$home"
export HOME=$home XDG_CONFIG_HOME=$home XDG_CACHE_HOME=$home
for assignment in ${assignments[@]+"${assignments[@]}"}; do
  export "${assignment?}"
done
exec "$@"
