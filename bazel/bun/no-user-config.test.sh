#!/usr/bin/env bash
# no-user-config.test.sh: holds bazel/bun/no-user-config.sh, which every Bun command of the
# repository rules of bazel/bun/repositories.bzl runs under, to a planted user configuration. It is
# run by //bazel/bun:no_user_config_test under with-tools.sh: in the sandbox with no network, with
# the declared Bun first on PATH, and with BUN_INSTALL_CACHE_DIR naming a writable copy of the
# install cache of tools/moves/internal/tsbridge's bun.lock (the carry_typescript tool).
#
# The planted user has a .bunfig.toml in both $HOME and $XDG_CONFIG_HOME that turns Bun's install
# cache off. A frozen install of tsbridge's bun.lock can then only fetch, and the sandbox reaches no
# registry. Each case runs that install, as the repository rules run it, in fresh copies of the
# project and of the cache:
# - control: as the planted user, it fails and installs no TypeScript. Were it to pass, the planted
#   file would have no effect and the other cases would show nothing, so the test fails;
# - with HOME alone pointed away from the planted user, the file in XDG_CONFIG_HOME still reaches
#   the install, which fails: a no-user-config.sh that set HOME alone would fail the next case;
# - under no-user-config.sh, the planted user's environment around it, the install passes and
#   installs TypeScript from the cache.
set -euo pipefail

fail() {
  echo "no-user-config.test.sh: $*" >&2
  exit 1
}

script=$PWD/bazel/bun/no-user-config.sh
project=tools/moves/internal/tsbridge
cache=${BUN_INSTALL_CACHE_DIR:?the carry_typescript tool names the install cache in BUN_INSTALL_CACHE_DIR}
command -v bun >/dev/null || fail "no bun on PATH"
[ -x "$script" ] || fail "no executable $script"

user=$TEST_TMPDIR/user
mkdir -p "$user/config"
for planted in "$user/.bunfig.toml" "$user/config/.bunfig.toml"; do
  printf '[install.cache]\ndisable = true\n' >"$planted"
done

# run <name> <command...>: runs the frozen install in a fresh copy of the project, with a fresh copy
# of the cache as BUN_INSTALL_CACHE_DIR and the planted user's HOME and XDG_CONFIG_HOME, through
# <command...> (none, `env HOME=...`, or no-user-config.sh), and prints the copy's directory. Its
# own status is the install's.
run() {
  local name=$1 dir
  shift
  dir=$TEST_TMPDIR/$name
  mkdir -p "$dir/project"
  cp "$project/package.json" "$project/bun.lock" "$dir/project/"
  cp -R "$cache" "$dir/cache"
  printf '%s\n' "$dir"
  (
    cd "$dir/project"
    HOME=$user XDG_CONFIG_HOME=$user/config XDG_CACHE_HOME=$user/cache BUN_INSTALL_CACHE_DIR=$dir/cache \
      "$@" bun install --frozen-lockfile --ignore-scripts >"$dir/out" 2>&1
  )
}

installed() {
  [ -f "$1/project/node_modules/typescript/lib/typescript.js" ]
}

if dir=$(run control); then
  fail "the frozen install as the planted user passed, so its .bunfig.toml had no effect and this test shows nothing: $(cat "$dir/out")"
fi
! installed "$dir" || fail "the frozen install as the planted user failed but installed TypeScript"
echo "control: as the planted user, the frozen install fails: $(tail -n 1 "$dir/out")"

if dir=$(run home-only env HOME="$TEST_TMPDIR/home-only/home"); then
  fail "with HOME alone pointed away, the planted XDG_CONFIG_HOME/.bunfig.toml did not reach the install, so this test cannot tell a script that sets HOME alone: $(cat "$dir/out")"
fi
echo "home-only: with HOME alone pointed away, the planted XDG_CONFIG_HOME file still fails the install"

dir=$(run isolated bash "$script" "$TEST_TMPDIR/isolated/home") ||
  fail "under no-user-config.sh the frozen install failed, so the planted user's configuration reached it: $(cat "$TEST_TMPDIR/isolated/out")"
installed "$dir" || fail "under no-user-config.sh the install passed and installed no TypeScript"
echo "isolated: under no-user-config.sh the frozen install passes from the cache"
echo "no-user-config.test.sh: passed"
