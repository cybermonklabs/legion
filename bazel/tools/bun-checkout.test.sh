#!/usr/bin/env bash
# bun-checkout.sh publish's check of an existing install, on a scratch install of two members,
# node_modules and packages/a/node_modules. It refuses every change of a member: a dependency's
# bytes (the first refusal case, so a later pass is not a check that sees nothing) and an extra
# entry, such as the .vite-temp directory, empty or holding a bundled config, that a Vite load
# leaves in the nearest node_modules where it writes its bundle there. This repository's Vite writes
# it outside the checkout (patches/vite@5.4.21.patch), so the check holds no exception for it. A
# publication that fails partway leaves no staging directory beside the checkout. And
# bun-checkout.sh layout's split of an install with Bun's store links into bun_store's outputs.
#
# Run from anywhere: bash bazel/tools/bun-checkout.test.sh
set -euo pipefail
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
tool=$here/bun-checkout.sh
work=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/bun-checkout-test.XXXXXX")
trap 'rm -rf -- "$work"' EXIT
src=$work/source
root=$work/checkout
deps=$work/install
mkdir -p "$src/node_modules/pkg" "$src/packages/a/node_modules" "$root" "$deps"
printf 'export default 1;\n' >"$src/node_modules/pkg/index.js"
printf 'export default "a";\n' >"$src/packages/a/node_modules/dep.js"
bash "$tool" archive "$src" "$deps/install.tar" node_modules packages/a/node_modules
sha256sum "$deps/install.tar" | cut -d' ' -f1 >"$deps/install.sha256"
printf 'node_modules\npackages/a/node_modules\n' >"$deps/members.txt"
printf 'packages/a\n' >"$deps/workspaces.txt"

cases=0
failures=0
# expect WANT NAME: publish the install into the checkout and hold its exit status to WANT.
expect() {
  local want=$1 name=$2 got=0
  cases=$((cases + 1))
  bash "$tool" publish "$deps/install.tar" "$root" >"$work/publish.log" 2>&1 || got=$?
  if [ "$got" = "$want" ]; then
    echo "ok: $name (exit $got)"
  else
    echo "FAIL: $name: exit $got, want $want"
    sed 's/^/  /' "$work/publish.log"
    failures=$((failures + 1))
  fi
}

# A publication that fails partway, here at a member whose workspace directory the checkout lacks,
# leaves no staging directory beside the checkout.
cases=$((cases + 1))
if bash "$tool" publish "$deps/install.tar" "$root" >"$work/publish.log" 2>&1; then
  echo "FAIL: a checkout without packages/a was published"
  failures=$((failures + 1))
elif compgen -G "$work/.bun-checkout.*" >/dev/null; then
  echo "FAIL: a failed publication left $(compgen -G "$work/.bun-checkout.*")"
  failures=$((failures + 1))
else
  echo "ok: a failed publication leaves no staging directory"
fi
mkdir -p "$root/packages/a"
expect 0 "the rest of the install is published"
expect 0 "the published install is verified"

printf 'export default 2;\n' >"$root/node_modules/pkg/index.js"
expect 2 "a changed dependency is refused"
cp "$src/node_modules/pkg/index.js" "$root/node_modules/pkg/index.js"
expect 0 "the dependency restored is verified"

mkdir "$root/packages/a/node_modules/.vite-temp"
expect 2 "an empty .vite-temp in a member is refused"
printf 'export default {};\n' >"$root/packages/a/node_modules/.vite-temp/vite.config.ts.timestamp-1-1.mjs"
expect 2 "a bundled config held in a member's .vite-temp is refused"
rm -rf -- "$root/packages/a/node_modules/.vite-temp"
expect 0 "the install restored is verified"

# layout: the largest directories that hold no link, the files outside them and every link,
# depth-first with each directory's entries sorted by name, and a member with no link as one
# directory.
lay=$work/layout
mkdir -p "$lay/node_modules/.bun/a@1/node_modules/a/lib" "$lay/node_modules/.bun/b@1/node_modules/b" \
  "$lay/node_modules/.bin" "$lay/packages/w/node_modules"
printf 'a\n' >"$lay/node_modules/.bun/a@1/node_modules/a/lib/index.js"
printf 'b\n' >"$lay/node_modules/.bun/b@1/node_modules/b/index.js"
printf 'tag\n' >"$lay/node_modules/.bun/marker"
printf 'w\n' >"$lay/packages/w/node_modules/x.js"
ln -s ../../b@1/node_modules/b "$lay/node_modules/.bun/a@1/node_modules/b"
ln -s .bun/a@1/node_modules/a "$lay/node_modules/a"
ln -s ../a/lib/index.js "$lay/node_modules/.bin/a"
want=$(printf '%s\n' \
  $'link\tnode_modules/.bin/a\t../a/lib/index.js' \
  $'tree\tnode_modules/.bun/a@1/node_modules/a' \
  $'link\tnode_modules/.bun/a@1/node_modules/b\t../../b@1/node_modules/b' \
  $'tree\tnode_modules/.bun/b@1' \
  $'file\tnode_modules/.bun/marker' \
  $'link\tnode_modules/a\t.bun/a@1/node_modules/a' \
  $'tree\tpackages/w/node_modules')
cases=$((cases + 1))
got=$(bash "$tool" layout "$lay" node_modules packages/w/node_modules 2>&1) || got="exit $?: $got"
if [ "$got" = "$want" ]; then
  echo "ok: layout splits the store's links from the directories that hold none"
else
  echo "FAIL: layout printed:"
  printf '%s\n' "$got" | sed 's/^/  /'
  failures=$((failures + 1))
fi

if [ "$cases" -eq 0 ]; then
  echo "UNKNOWN: no case ran"
  exit 1
fi
echo "bun-checkout.test.sh: $((cases - failures)) of $cases cases passed"
[ "$failures" -eq 0 ]
