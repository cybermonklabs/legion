#!/usr/bin/env bash
# no-user-config.test.sh: holds bazel/bun/no-user-config.sh, which every Bun command of the
# repository rules of bazel/bun/repositories.bzl runs through, to a planted user. It is run by
# //bazel/bun:no_user_config_test under with-tools.sh: in the sandbox with no network, with the
# declared Bun first on PATH, and with BUN_INSTALL_CACHE_DIR naming a writable copy of the install
# cache of tools/moves/internal/tsbridge's bun.lock (the carry_typescript tool).
#
# Each case is the frozen install of tsbridge's bun.lock that the repository rules run, in fresh
# copies of the project and of the cache. With the cache it passes offline and installs TypeScript.
# A setting that turns the cache off, names another registry (whose packages the cache files under
# another name) or makes the install a dry run changes that: it fetches, and the sandbox reaches no
# registry, or it installs nothing. The planted user holds one such setting on each route a
# caller's environment can carry one to Bun:
# - bunfig: a .bunfig.toml in $HOME and in $XDG_CONFIG_HOME, [install.cache] disable = true;
# - home-npmrc: an .npmrc in $HOME, with cache=false, read where $XDG_CONFIG_HOME holds none;
# - userconfig-npmrc: NPM_CONFIG_USERCONFIG and npm_config_userconfig naming an .npmrc with
#   dry-run=true;
# - bun-options: BUN_OPTIONS=--config=<a .bunfig.toml that disables the cache>;
# - npm-registry: NPM_CONFIG_REGISTRY and npm_config_registry naming another registry;
# - bash-env: BASH_ENV naming a startup file that exports BUN_OPTIONS=--config=<that .bunfig.toml>,
#   which a bash that starts the install reads before anything else, so no later export undoes it.
# For each route, with that route's variables around it:
# - without the isolation (the install run as the planted user, through `bash -c` for bash-env, as
#   a bash that started no-user-config.sh would have read the file), the install fails or installs
#   no TypeScript. Were it to pass and install it, the route had no effect, and its other half
#   would show nothing;
# - with it, as the repository rules run it (no-user-config.sh executed directly, the cache named
#   after its directory), the install passes and installs TypeScript.
# A last case plants every route at once, and the install through the script still passes.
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
mkdir -p "$user/config" "$user/npmrc-home" "$TEST_TMPDIR/plain-home" "$TEST_TMPDIR/plain-config"
disabled='[install.cache]
disable = true
'
printf '%s' "$disabled" >"$user/.bunfig.toml"
printf '%s' "$disabled" >"$user/config/.bunfig.toml"
printf '%s' "$disabled" >"$user/options.bunfig.toml"
printf 'cache=false\n' >"$user/npmrc-home/.npmrc"
printf 'dry-run=true\n' >"$user/userconfig.npmrc"
printf 'export BUN_OPTIONS=%q\n' "--config=$user/options.bunfig.toml" >"$user/bash-env.sh"
plain=(HOME="$TEST_TMPDIR/plain-home" XDG_CONFIG_HOME="$TEST_TMPDIR/plain-config")

# install <name> <NAME=value...> -- <launcher...>: the frozen install in fresh copies of the
# project and the cache under $TEST_TMPDIR/<name>, with the cache in BUN_INSTALL_CACHE_DIR, then the
# NAME=value pairs, through <launcher...>. It prints the copy's directory; its status is the
# install's.
install() {
  local name=$1 dir variables=()
  shift
  while [ "$1" != -- ]; do
    variables+=("$1")
    shift
  done
  shift
  dir=$TEST_TMPDIR/$name
  mkdir -p "$dir/project"
  cp "$project/package.json" "$project/bun.lock" "$dir/project/"
  cp -R "$cache" "$dir/cache"
  printf '%s\n' "$dir"
  (
    cd "$dir/project"
    env BUN_INSTALL_CACHE_DIR="$dir/cache" "${variables[@]}" "$@" \
      "$bun" install --frozen-lockfile --ignore-scripts >"$dir/out" 2>&1
  )
}

installed() {
  [ -f "$1/project/node_modules/typescript/lib/typescript.js" ]
}

# isolated <name> <NAME=value...>: the install as the repository rules run it, through
# no-user-config.sh executed directly, with the NAME=value pairs around it, must pass.
isolated() {
  local name=$1 dir
  shift
  dir=$TEST_TMPDIR/$name
  install "$name" "$@" -- "$script" "$dir/home" "BUN_INSTALL_CACHE_DIR=$dir/cache" DO_NOT_TRACK=1 -- >/dev/null ||
    fail "$name: through no-user-config.sh the install failed, so a planted user's setting reached it: $(cat "$dir/out")"
  installed "$dir" || fail "$name: through no-user-config.sh the install passed and installed no TypeScript: $(cat "$dir/out")"
  echo "$name: through no-user-config.sh the install passes from the cache"
}

# route <route> <NAME=value...> -- <launcher...>: without the isolation, through <launcher...>, the
# install fails or installs no TypeScript; with it, it passes and installs TypeScript.
route() {
  local route=$1 dir status=0 variables=()
  shift
  while [ "$1" != -- ]; do
    variables+=("$1")
    shift
  done
  shift
  dir=$(install "$route-without" "${variables[@]}" -- "$@") || status=$?
  if [ "$status" -eq 0 ] && installed "$dir"; then
    fail "$route: without no-user-config.sh the install passed and installed TypeScript, so this route had no effect and the test shows nothing: $(cat "$dir/out")"
  fi
  echo "$route-without: without no-user-config.sh the install exited $status and installed $(installed "$dir" && echo TypeScript || echo nothing): $(tail -n 1 "$dir/out")"
  isolated "$route-with" "${variables[@]}"
}

route bunfig HOME="$user" XDG_CONFIG_HOME="$user/config" --
route home-npmrc HOME="$user/npmrc-home" XDG_CONFIG_HOME="$TEST_TMPDIR/plain-config" --
route userconfig-npmrc "${plain[@]}" NPM_CONFIG_USERCONFIG="$user/userconfig.npmrc" npm_config_userconfig="$user/userconfig.npmrc" --
route bun-options "${plain[@]}" BUN_OPTIONS="--config=$user/options.bunfig.toml" --
route npm-registry "${plain[@]}" NPM_CONFIG_REGISTRY=http://127.0.0.1:9/ npm_config_registry=http://127.0.0.1:9/ --
route bash-env "${plain[@]}" BASH_ENV="$user/bash-env.sh" -- bash -c 'exec "$@"' bash

isolated every-route HOME="$user" XDG_CONFIG_HOME="$user/config" XDG_CACHE_HOME="$user/cache" \
  BUN_OPTIONS="--config=$user/options.bunfig.toml" NPM_CONFIG_USERCONFIG="$user/userconfig.npmrc" \
  npm_config_userconfig="$user/userconfig.npmrc" NPM_CONFIG_REGISTRY=http://127.0.0.1:9/ \
  npm_config_registry=http://127.0.0.1:9/ BASH_ENV="$user/bash-env.sh"
echo "no-user-config.test.sh: passed"
