#!/usr/bin/env bash
# The cases of check-bun-lock.sh, which its target runs with no network (block-network), as this
# harness's target does: each case copies the script and the workspace of testdata/check-bun-lock
# (a root manifest, one workspace member and the bun.lock the two imply) into a directory of its
# own, changes one thing, and runs the script there with the pinned Bun.
#   - the fixture as it is: bun.lock agrees, and the script passes with no registry;
#   - the root manifest names a registry dependency bun.lock holds no resolution of: bun cannot
#     reach the registry, and the script refuses the lock, naming the dependency, where a lock that
#     needs no registry would pass;
#   - the member's version changed: bun rewrites bun.lock with no registry, and the script refuses
#     the lock, printing the difference.
set -euo pipefail
source "$(dirname "${BASH_SOURCE[0]}")/test-lib.sh"

script=$(realpath "$(dirname "${BASH_SOURCE[0]}")/check-bun-lock.sh")
fixture=$(realpath "$(dirname "${BASH_SOURCE[0]}")/testdata/check-bun-lock")
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT

# workspace NAME: a copy of the fixture with the script at .github/scripts/, where the script finds
# the root it checks; prints its path.
workspace() {
  local dir="$work/$1"
  mkdir -p "$dir/.github/scripts"
  cp -R "$fixture/." "$dir/"
  cp "$script" "$dir/.github/scripts/check-bun-lock.sh"
  printf '%s\n' "$dir"
}

# run DIR: the script's output and its status, as `<status>\n<output>`.
run() {
  local status=0 output
  output=$(HOME="$work/home" bash "$1/.github/scripts/check-bun-lock.sh" 2>&1) || status=$?
  printf '%s\n%s\n' "$status" "$output"
}

echo "the fixture as it is"
agrees=$(workspace agrees)
result=$(run "$agrees")
check "exits 0" "$(is "$(head -n 1 <<<"$result")" 0)"
check "says bun.lock agrees" "$(contains "$result" '^bun.lock agrees with the workspace manifests$')"

echo "a registry dependency bun.lock does not resolve"
unresolved=$(workspace unresolved)
cat > "$unresolved/package.json" <<'JSON'
{
  "name": "check-bun-lock-fixture",
  "private": true,
  "workspaces": ["member"],
  "dependencies": {
    "left-pad": "^1.3.0",
    "member": "workspace:*"
  }
}
JSON
result=$(run "$unresolved")
check "exits 1" "$(is "$(head -n 1 <<<"$result")" 1)"
check "refuses bun.lock, naming the dependency it holds no resolution of" \
  "$(contains "$result" '^::error file=bun.lock::bun.lock disagrees with the workspace manifests: it holds no resolution of left-pad@^1.3.0;')"

echo "a member version bun.lock does not hold"
moved=$(workspace moved)
cat > "$moved/member/package.json" <<'JSON'
{
  "name": "member",
  "version": "1.0.1"
}
JSON
result=$(run "$moved")
check "exits 1" "$(is "$(head -n 1 <<<"$result")" 1)"
check "prints the difference" "$(contains "$result" '^+      "version": "1.0.1",$')"
check "refuses bun.lock" "$(contains "$result" '^::error file=bun.lock::bun.lock disagrees with the workspace manifests; run bun install')"

summary "check-bun-lock.sh refuses a bun.lock that disagrees with the manifests with no registry"
