#!/usr/bin/env bash
set -euo pipefail

# checkout.sh puts a variable's value in the place of ${NAME} in an argument, and fails when the
# variable is not set; a BUILD file writes $${NAME}, because Bazel expands a single $.

usage='usage: checkout.sh [--in <directory>] (<script from the root> | -- <command>) [<argument>...]'
directory=.
if [ "${1:-}" = --in ]; then
  directory=${2:?$usage}
  shift 2
fi
if [ -n "${LEGION_TEST_CHECKOUT:-}" ]; then
  root=$LEGION_TEST_CHECKOUT
else
  pins=$(readlink -e "$TEST_SRCDIR/_main/.bazelversion") || { echo "checkout.sh: no .bazelversion runfile; the target holds //:bazel_pins" >&2; exit 2; }
  root=$(dirname "$pins")
fi
if [ "${1:-}" = -- ]; then
  shift
  program=${1:?$usage}
else
  program=$root/${1:?$usage}
fi
shift
cd "$root/$directory"
export PWTEST_CACHE_DIR="$TEST_TMPDIR/playwright-transform-cache"

arguments=()
for argument in "$@"; do
  expanded=
  while [[ $argument =~ ^(([^$]|\$[^{])*)\$\{([A-Za-z_][A-Za-z0-9_]*)\}(.*)$ ]]; do
    name=${BASH_REMATCH[3]}
    [ -n "${!name+set}" ] || { echo "checkout.sh: $name is not set; the unit passes it with --test_env=$name" >&2; exit 2; }
    expanded+=${BASH_REMATCH[1]}${!name}
    argument=${BASH_REMATCH[4]}
  done
  arguments+=("$expanded$argument")
done
exec "$program" "${arguments[@]}"
