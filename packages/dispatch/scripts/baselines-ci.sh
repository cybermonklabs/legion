#!/usr/bin/env bash
# baselines-ci.sh <check:modules|ratchets>: the two checks of this package that compare the head
# with the change base. Their targets (BUILD.bazel's check_modules and ratchets) run it in the
# checkout through .github/scripts/with-legion-base.sh, which sets BASELINES_BASE to the change
# base, or leaves it unset under the no-base fact CI_COMPARISON_KIND=none.
#
# check:modules writes @legion/contracts' generated API modules first, which the leg's install
# (--ignore-scripts) leaves out and dependency-cruiser resolves imports into. With a base it passes
# --base, which reads the base's move registry for the move exception; with none it checks the head
# alone and grants no move exception. ratchets needs a base: under the no-base fact it says that it
# compared no baseline and exits 0.
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")/.."
case "${1:-}" in
  check:modules)
    bun ../contracts/scripts/gen-api.ts
    if [ -n "${BASELINES_BASE:-}" ]; then
      exec bun run check:modules --base "$BASELINES_BASE"
    fi
    exec bun run check:modules
    ;;
  ratchets)
    if [ -z "${BASELINES_BASE:-}" ]; then
      echo "baselines-ci.sh: no change base (CI_COMPARISON_KIND=${CI_COMPARISON_KIND:-unset}), so ratchets compared no baseline"
      exit 0
    fi
    exec bun run ratchets -- --base "$BASELINES_BASE"
    ;;
  *)
    echo "usage: baselines-ci.sh check:modules|ratchets" >&2
    exit 2
    ;;
esac
