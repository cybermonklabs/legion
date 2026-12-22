#!/usr/bin/env bash
# The program of cores.bzl's run targets, <core>_seeded_compare and <core>_fuzz_compare: entry-test.sh
# under with-tools.sh, as their tests run it. `bazel run` sets none of the variables Bazel gives a
# test, so this gives them: TEST_SRCDIR (the runfiles root), TEST_TMPDIR (a new directory, deleted
# after the run), TEST_TIMEOUT (the target's deadline less the wrapper's grace) and TEST_UNDECLARED_OUTPUTS_DIR
# (LEANCOMPARE_OUTPUTS, or a new directory it names on stderr), where the run keeps what it finds:
# failures.txt, the failing seeds of a fresh-seed run, and a fuzz run's failing input. Its exit
# status and the last line on stdout are entry-test.sh's.
set -euo pipefail

runfiles=${RUNFILES_DIR:-$0.runfiles}
[ -f "$runfiles/_main/bazel/tools/with-tools.sh" ] ||
  { echo "compare.sh: no runfiles tree at $runfiles: run it with bazel run" >&2; exit 2; }
runfiles=$(cd "$runfiles" && pwd -P)
scratch=$(mktemp -d "${TMPDIR:-/tmp}/leancompare.XXXXXX")
trap 'rm -rf "$scratch"' EXIT
outputs=${LEANCOMPARE_OUTPUTS:-$(mktemp -d "${TMPDIR:-/tmp}/leancompare-outputs.XXXXXX")}
# bazel run starts this in the target's runfiles tree, which the next build of it replaces, so a
# relative LEANCOMPARE_OUTPUTS names a directory below the one bazel run was called from.
[[ $outputs == /* ]] || outputs=${BUILD_WORKING_DIRECTORY:-$PWD}/$outputs
if ! mkdir -p "$outputs"; then
  echo "compare.sh: cannot write outputs to $outputs; using a temporary directory" >&2
  outputs=$(mktemp -d "${TMPDIR:-/tmp}/leancompare-outputs.XXXXXX")
fi
echo "compare.sh: ${LEANCOMPARE_TARGET:?cores.bzl names the target in LEANCOMPARE_TARGET} keeps what it finds in $outputs" >&2
# set -e ends the script with with-tools.sh's status, after the trap.
TEST_SRCDIR=$runfiles RUNFILES_DIR=$runfiles TEST_TMPDIR=$scratch TEST_UNDECLARED_OUTPUTS_DIR=$outputs \
  "$runfiles/_main/bazel/sh/deadline.sh" "${LEANCOMPARE_TIMEOUT:?cores.bzl sets LEANCOMPARE_TIMEOUT}" \
  "$runfiles/_main/bazel/tools/with-tools.sh" "$@"
