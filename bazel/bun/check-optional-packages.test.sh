#!/usr/bin/env bash
set -uo pipefail

here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
# shellcheck source=bazel/sh/test-lib.sh
. "$here/../sh/test-lib.sh"
work=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/optional-packages.XXXXXXXX") || exit 1
cd -- "$work" || exit 1
export HOME="$work"

bun "$here/testdata/registry.mjs" &
server=$!
trap 'kill "$server"; rm -rf -- "$work"' EXIT
until [ -s url ]; do kill -0 "$server" || exit 1; sleep 0.1; done

project() {
  rm -rf "$1"
  mkdir "$1"
  printf '{ "name": "project", "dependencies": { "%s": "1.0.0" } }\n' "$2" >"$1/package.json"
  printf '[install]\nregistry = "%s"\nlinker = "%s"\n' "$(<url)" "$1" >"$1/bunfig.toml"
}

examine() {
  status=0
  bun "$here/check-optional-packages.mjs" "$work/$1" >log 2>&1 || status=$?
}

install() {
  rm -rf cache "$1/node_modules"
  installed=0
  (cd "$1" && BUN_INSTALL_CACHE_DIR="$work/cache" bun install --ignore-scripts "${@:2}") >log 2>&1 || installed=$?
  examine "$1"
}

for linker in isolated hoisted; do
  rm -f down
  project "$linker" optional
  install "$linker"
  check "$linker: an install whose lock has no optional package passes" "$(is "$installed $status $(<log)" "0 0 check-optional-packages: looked for 0 optional packages")"
  project "$linker" parent
  install "$linker"
  check "$linker: an install with its optional package passes" "$(is "$installed $status $(<log)" "0 0 check-optional-packages: looked for 1 optional packages")"
  rm -rf "$linker"/node_modules/parent "$linker"/node_modules/.bun/parent@*
  examine "$linker"
  check "$linker: an install in which no package needs an optional one fails" "$(is "$status $(contains "$(<log)" 'no package in')" "1 true")"
  touch down
  install "$linker" --frozen-lockfile
  check "$linker: Bun accepts a 503 for an optional package, and the check does not" "$(is "$installed $status" "0 1")"
  check "$linker: the failure names the package" "$(contains "$(<log)" 'lacks optional, which bun.lock gives for this machine')"
done

summary "check-optional-packages.mjs"
