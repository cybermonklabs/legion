#!/usr/bin/env bash
# baselines-ci.sh <check:modules|ratchets>: the two checks of this package that compare the head
# with the change base. Their targets (BUILD.bazel's check_modules and ratchets) run it in the
# checkout through .github/scripts/with-legion-base.sh, which sets BASELINES_BASE to the change
# base, or leaves it unset under the no-base fact CI_COMPARISON_KIND=none.
#
# check:modules writes @legion/contracts' generated API modules first, which the leg's install
# (--ignore-scripts) leaves out and dependency-cruiser resolves imports into. With a base it passes
# --base, which reads the base's move registry for the move exception; with none, check:modules
# takes the merge base of HEAD and origin/main for the move exception, and grants none where
# there is no such merge base. ratchets needs a base: under the no-base fact it says that it
# compared no baseline and exits 0, and with no base and no such fact it exits 2.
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
      if [ "${CI_COMPARISON_KIND:-}" = none ]; then
        echo "baselines-ci.sh: no change base (CI_COMPARISON_KIND=none), so ratchets compared no baseline"
        exit 0
      fi
      echo "baselines-ci.sh: BASELINES_BASE is empty and CI_COMPARISON_KIND is '${CI_COMPARISON_KIND:-}', not none, so ratchets has no base to compare; run it through .github/scripts/with-legion-base.sh BASELINES_BASE" >&2
      exit 2
    fi
    exec bun run ratchets -- --base "$BASELINES_BASE"
    ;;
  *)
    echo "usage: baselines-ci.sh check:modules|ratchets" >&2
    exit 2
    ;;
esac
