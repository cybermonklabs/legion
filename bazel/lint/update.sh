#!/usr/bin/env bash
set -euo pipefail

export RUNFILES_DIR=${RUNFILES_DIR:-$0.runfiles}
export TEST_TMPDIR
TEST_TMPDIR=$(mktemp -d "${TMPDIR:-/tmp}/lint-baseline-update.XXXXXXXX")
trap 'rm -rf -- "$TEST_TMPDIR"' EXIT
export HOME=$TEST_TMPDIR
runner=$RUNFILES_DIR/$1
shift
settings=()
while [[ $1 != -- ]]; do settings+=("$1"); shift; done
shift
env "${settings[@]}" bash "$runner" "$@"
