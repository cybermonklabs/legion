#!/usr/bin/env bash
# Run a Dispatch Playwright target's command with the contracts Bazel built for it, in the checkout.
#
#   .github/scripts/dispatch-browser-contracts.sh --dist <runfile> --generated <runfile> -- <command> [<argument>...]
#
# Each <runfile> is a directory under the test's runfiles, as a BUILD file's $(rlocationpath)
# writes it: --dist //packages/contracts:dispatch_dist, the contracts bundle (`bun run
# build:dispatch`'s dist/); --generated //packages/contracts:api_generated, the OpenAPI documents
# and API types scripts/gen-api.ts assembles, each at its path from the root. A Playwright target
# runs in the checkout, and its Node runner reads both there: e2e/playwright.config.ts imports
# @legion/contracts, which the workspace's link resolves to packages/contracts and its exports to
# dist/, and the harness opens packages/contracts/schemas/dispatch-openapi.json. Git holds none of
# them. The script puts the target's own copies at those paths, in place of what a build of the
# checkout left there, so the run reads the bytes its action key holds; then it runs the command.
# Every target that runs it is exclusive, so no other test reads the paths while they change.
# Bazel's outputs are read-only, and the copies take the umask's mode, so a build of the checkout
# can write over them later.
set -euo pipefail

usage() {
  echo "dispatch-browser-contracts.sh: usage: --dist <runfile> --generated <runfile> -- <command> [<argument>...]" >&2
  exit 2
}

runfiles=${TEST_SRCDIR:-${RUNFILES_DIR:-}}
[ -n "$runfiles" ] || { echo "dispatch-browser-contracts.sh: neither TEST_SRCDIR nor RUNFILES_DIR names the runfiles" >&2; exit 2; }
resolve() {
  [ -d "$runfiles/$1" ] || { echo "dispatch-browser-contracts.sh: no runfile directory $1 under $runfiles" >&2; exit 2; }
  printf '%s/%s' "$runfiles" "$1"
}

dist= generated=
while [ "$#" -gt 0 ] && [ "$1" != -- ]; do
  [ "$#" -ge 2 ] || usage
  case $1 in
    --dist) dist=$(resolve "$2") ;;
    --generated) generated=$(resolve "$2") ;;
    *) usage ;;
  esac
  shift 2
done
[ "${1:-}" = -- ] && [ "$#" -ge 2 ] && [ -n "$dist" ] && [ -n "$generated" ] || usage
shift

[ -f "$dist/index.js" ] || { echo "dispatch-browser-contracts.sh: $dist holds no index.js, the bundle's entry" >&2; exit 1; }
root=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd -P)
contracts=$root/packages/contracts
[ -d "$contracts" ] || { echo "dispatch-browser-contracts.sh: $root holds no packages/contracts" >&2; exit 2; }

rm -rf -- "$contracts/dist"
cp -RL --no-preserve=mode "$dist" "$contracts/dist"
cp -RL --no-preserve=mode --remove-destination "$generated/." "$root/"
exec "$@"
