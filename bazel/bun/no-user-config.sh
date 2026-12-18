#!/usr/bin/env bash
# Runs a command with no user's configuration: HOME, XDG_CONFIG_HOME and XDG_CACHE_HOME all name
# the one directory the caller gives, which this script makes. Every Bun command of the repository
# rules of bazel/bun/repositories.bzl runs through it. Bun reads a global .bunfig.toml from
# $XDG_CONFIG_HOME before $HOME, so with HOME alone set, a user's [install] or [run] settings (a
# disabled cache, another registry, a preload) would still reach an install and change what it
# writes. no-user-config.test.sh plants such a file in both places and holds this script to them.
#
# Usage: no-user-config.sh <directory> <command> [<argument>...]
set -euo pipefail

usage='usage: no-user-config.sh <directory> <command> [<argument>...]'
home=${1:?$usage}
shift
[ "$#" -gt 0 ] || { echo "$usage" >&2; exit 2; }
mkdir -p "$home"
export HOME=$home XDG_CONFIG_HOME=$home XDG_CACHE_HOME=$home
exec "$@"
