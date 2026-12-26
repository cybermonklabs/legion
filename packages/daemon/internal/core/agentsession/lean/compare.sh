#!/usr/bin/env bash
set -euo pipefail

runfiles=${RUNFILES_DIR:-$0.runfiles}
[ -f "$runfiles/_main/bazel/tools/with-tools.sh" ] ||
  { echo "compare.sh: no runfiles tree at $runfiles: run it with bazel run" >&2; exit 2; }
runfiles=$(cd "$runfiles" && pwd -P)
scratch=$(mktemp -d "${TMPDIR:-/tmp}/leancompare.XXXXXX")
trap 'rm -rf "$scratch"' EXIT
outputs=${LEANCOMPARE_OUTPUTS:-$(mktemp -d "${TMPDIR:-/tmp}/leancompare-outputs.XXXXXX")}
[[ $outputs == /* ]] || outputs=${BUILD_WORKING_DIRECTORY:-$PWD}/$outputs
if ! mkdir -p "$outputs"; then
  echo "compare.sh: cannot write outputs to $outputs; using a temporary directory" >&2
  outputs=$(mktemp -d "${TMPDIR:-/tmp}/leancompare-outputs.XXXXXX")
fi
echo "compare.sh: ${LEANCOMPARE_TARGET:?cores.bzl names the target in LEANCOMPARE_TARGET} keeps what it finds in $outputs" >&2
TEST_SRCDIR=$runfiles RUNFILES_DIR=$runfiles TEST_TMPDIR=$scratch TEST_UNDECLARED_OUTPUTS_DIR=$outputs \
  "$runfiles/_main/bazel/sh/deadline.sh" "${LEANCOMPARE_TIMEOUT:?cores.bzl sets LEANCOMPARE_TIMEOUT}" \
  "$runfiles/_main/bazel/tools/with-tools.sh" "$@"
