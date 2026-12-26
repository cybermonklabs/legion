#!/bin/sh
# shellcheck shell=bash
legion_runfiles=${TEST_SRCDIR:-${RUNFILES_DIR:-$0.runfiles}}
if [ -n "${TEST_SRCDIR:-}${RUNFILES_DIR:-}${TEST_TARGET:-}${RUNFILES_MANIFEST_FILE:-}" ] || [ -d "$legion_runfiles" ]; then
  # shellcheck source=/dev/null
  . "$legion_runfiles/_main/bazel/sh/runtime.sh" || exit
  legion_bash_bootstrap "$@"
elif [ -z "${BASH_VERSION:-}" ] || [ "${BASH##*/}" = sh ]; then
  exec bash "$0" "$@"
fi
set -euo pipefail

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
  if [[ $argument == @* ]]; then
    read -r -d '' -a words < "$root/${argument#@}" || true
    arguments+=("${words[@]}")
    continue
  fi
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
