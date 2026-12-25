#!/usr/bin/env bash
# Row 328's sizing --run_under: runs the test under row328-sample.py, which records the peak use of
# /dev/shm while the test runs, then through test_path_ci as CI runs every test.
src=$TEST_SRCDIR/_main
echo "row328 sizes: ${TEST_TARGET:-?} TEST_TMPDIR $(findmnt -no TARGET,FSTYPE -T "$TEST_TMPDIR"); TMPDIR ${TMPDIR-unset}" \
  "$(findmnt -no TARGET,FSTYPE -T "${TMPDIR:-/tmp}"); runfiles links $(find "$src/.." -type l | wc -l)"
exec python3 "$src/bazel/sh/row328-sample.py" "$src/bazel/sh/test_path_ci" "$@"
