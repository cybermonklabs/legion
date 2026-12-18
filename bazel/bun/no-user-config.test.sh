#!/usr/bin/env bash
# no-user-config.test.sh: holds bazel/bun/no-user-config.sh, which every Bun command of the
# repository rules of bazel/bun/repositories.bzl runs through, to a planted user. It is run by
# //bazel/bun:no_user_config_test under with-tools.sh: in the sandbox with no network, with the
# declared Bun first on PATH, and with BUN_INSTALL_CACHE_DIR naming a writable copy of the install
# cache of tools/moves/internal/tsbridge's bun.lock (the carry_typescript tool).
#
# Each case is the frozen install of tsbridge's bun.lock that the repository rules run, in fresh
# copies of the project and of the cache. With the cache it passes offline; a setting that turns the
# cache off or moves it makes it fetch, and the sandbox reaches no registry, so it fails. The planted
# user holds one such setting on each route a caller's environment can carry one to Bun:
# - bunfig: a .bunfig.toml in $HOME and in $XDG_CONFIG_HOME, [install.cache] disable = true;
# - bun-options: BUN_OPTIONS=--config=<a .bunfig.toml that disables the cache>;
# - npmrc: NPM_CONFIG_USERCONFIG and npm_config_userconfig naming an .npmrc with cache=false;
# - bash-env: BASH_ENV naming a startup file that moves BUN_INSTALL_CACHE_DIR to an empty directory,
#   which a bash that starts the install reads first.
# For each route alone, its control runs the install as the planted user (through `bash -c` for
# bash-env) and must fail, or the route had no effect and the test shows nothing. Then the install
# runs as the repository rules run it, no-user-config.sh executed directly with the cache named
# after its directory, inside the planted user's whole environment, and must pass and install
# TypeScript: so a no-user-config.sh that let any route through fails here.
set -euo pipefail

fail() {
  echo "no-user-config.test.sh: $*" >&2
  exit 1
}

script=$PWD/bazel/bun/no-user-config.sh
project=tools/moves/internal/tsbridge
cache=${BUN_INSTALL_CACHE_DIR:?the carry_typescript tool names the install cache in BUN_INSTALL_CACHE_DIR}
bun=$(command -v bun) || fail "no bun on PATH"
[ -x "$script" ] || fail "no executable $script"

user=$TEST_TMPDIR/user
mkdir -p "$user/config" "$user/empty-cache"
disabled='[install.cache]
disable = true
'
printf '%s' "$disabled" >"$user/.bunfig.toml"
printf '%s' "$disabled" >"$user/config/.bunfig.toml"
printf '%s' "$disabled" >"$user/options.bunfig.toml"
printf 'cache=false\n' >"$user/.npmrc"
printf 'export BUN_INSTALL_CACHE_DIR=%q\n' "$user/empty-cache" >"$user/bash-env.sh"

# copy <name>: fresh copies of the project and of the cache under $TEST_TMPDIR/<name>, printed.
copy() {
  local dir=$TEST_TMPDIR/$1
  mkdir -p "$dir/project"
  cp "$project/package.json" "$project/bun.lock" "$dir/project/"
  cp -R "$cache" "$dir/cache"
  printf '%s\n' "$dir"
}

installed() {
  [ -f "$1/project/node_modules/typescript/lib/typescript.js" ]
}

# control <route> <NAME=value...> -- <launcher...>: the install as the planted user with that
# route's variables, through <launcher...> (none, or `bash -c`), must fail.
control() {
  local route=$1 dir
  shift
  local variables=()
  while [ "$1" != -- ]; do
    variables+=("$1")
    shift
  done
  shift
  dir=$(copy "control-$route")
  if (cd "$dir/project" && env BUN_INSTALL_CACHE_DIR="$dir/cache" "${variables[@]}" "$@" \
    "$bun" install --frozen-lockfile --ignore-scripts >"$dir/out" 2>&1); then
    fail "$route: the install as the planted user passed, so this route had no effect and the test shows nothing: $(cat "$dir/out")"
  fi
  ! installed "$dir" || fail "$route: the install as the planted user failed but installed TypeScript"
  echo "control $route: as the planted user, the install fails: $(tail -n 1 "$dir/out")"
}

control bunfig HOME="$user" XDG_CONFIG_HOME="$user/config" --
control bun-options HOME="$TEST_TMPDIR/control-home" BUN_OPTIONS="--config=$user/options.bunfig.toml" --
control npmrc HOME="$TEST_TMPDIR/control-home" NPM_CONFIG_USERCONFIG="$user/.npmrc" npm_config_userconfig="$user/.npmrc" --
control bash-env HOME="$TEST_TMPDIR/control-home" BASH_ENV="$user/bash-env.sh" -- bash -c 'exec "$@"' bash

dir=$(copy isolated)
(
  cd "$dir/project"
  env HOME="$user" XDG_CONFIG_HOME="$user/config" XDG_CACHE_HOME="$user/cache" \
    BUN_OPTIONS="--config=$user/options.bunfig.toml" \
    NPM_CONFIG_USERCONFIG="$user/.npmrc" npm_config_userconfig="$user/.npmrc" \
    BASH_ENV="$user/bash-env.sh" BUN_INSTALL_CACHE_DIR="$user/empty-cache" \
    "$script" "$dir/home" "BUN_INSTALL_CACHE_DIR=$dir/cache" DO_NOT_TRACK=1 -- \
    "$bun" install --frozen-lockfile --ignore-scripts >"$dir/out" 2>&1
) || fail "through no-user-config.sh the install failed, so a planted user's setting reached it: $(cat "$dir/out")"
installed "$dir" || fail "through no-user-config.sh the install passed and installed no TypeScript: $(cat "$dir/out")"
echo "isolated: through no-user-config.sh, inside the planted user's whole environment, the install passes from the cache"
echo "no-user-config.test.sh: passed"
