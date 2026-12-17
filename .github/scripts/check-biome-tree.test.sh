#!/usr/bin/env bash
# Tests GitHub workflow-command property escaping in `check-biome-tree.sh`.
# A skipped TypeScript file whose name holds ',' and '::' must be annotated under its whole
# name, not a different file or another command property.
#
# The fixture copies the checker into a miniature git repository and links this repository's
# node_modules, so it runs the Biome that bun.lock pins. The checker is copied, not symlinked:
# Biome panics on a file symlink that points outside the project (biomejs/biome#12984).
#
# Run from anywhere, after `bun install`: .github/scripts/check-biome-tree.test.sh
# CI runs it as the test target //.github/scripts:check_biome_tree_test, in a leg of a test job of
# ci.yaml.
set -euo pipefail
shopt -s inherit_errexit

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
check_script="$script_dir/check-biome-tree.sh"
node_modules=$(cd "$script_dir/../.." && pwd)/node_modules
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

# shellcheck source=.github/scripts/test-lib.sh
source "$script_dir/test-lib.sh"

command -v git > /dev/null || { echo "  FAIL: git is required" >&2; exit 1; }
[ -x "$node_modules/.bin/biome" ] || { echo "  FAIL: $node_modules/.bin/biome is missing; run bun install first" >&2; exit 1; }

fixture() {
  local root="$work/$1"
  if [ -e "$root" ]; then
    echo "  FAIL: the fixture name '$1' is already taken by an earlier case" >&2
    return 1
  fi
  mkdir -p "$root/.github/scripts" "$root/src"
  cp "$check_script" "$root/.github/scripts/check-biome-tree.sh"
  ln -s "$node_modules" "$root/node_modules"
  printf 'node_modules\n' > "$root/.gitignore"
  cat > "$root/biome.json" <<JSON
{
  "vcs": { "enabled": true, "clientKind": "git", "useIgnoreFile": true },
  "files": { "maxSize": 2000 },
  "formatter": { "indentStyle": "space" }
}
JSON
  ts "$root/src/small.ts" 100
  git -C "$root" init -q
  git -C "$root" add .
  echo "$root"
}

ts() {
  mkdir -p "$(dirname "$1")"
  awk -v n="$2" 'BEGIN {
    s = 0
    for (i = 0; ; i++) {
      line = sprintf("export const v%d = %d;\n", i, i)
      if (s + length(line) + 40 > n) break
      printf "%s", line
      s += length(line)
    }
    rest = n - s - 3
    pad = ""
    for (j = 0; j < rest; j++) pad = pad "x"
    printf "//%s\n", pad
  }' > "$1"
}

run_check() {
  set +e
  out=$(cd "$1" && .github/scripts/check-biome-tree.sh 2>&1)
  status=$?
  set -e
}

# The runner ends a workflow command's properties at `::` and splits them on `,`, so a file name
# holding either must reach `file=` escaped, as check-workflow-files.sh's escape_property writes it,
# or the annotation names another file.
echo "case: a skipped file whose name holds ',' and '::' is annotated with that name escaped"
root=$(fixture escaped)
ts "$root/src/a,b::c.ts" 3000
git -C "$root" add src
run_check "$root"
check "fails" "$(is "$status" 1)"
check "escapes the name in file=, and keeps it whole" \
  "$(contains "$out" '^::error file=src/a%2Cb%3A%3Ac\.ts::src/a,b::c\.ts: Biome reads none of this file')"

summary "check-biome-tree.sh"
