#!/usr/bin/env bash
# Row 328's sizing --run_under: runs the test under row328-sample.py, which records the peak use of
# /dev/shm while the test runs, then through test_path_ci as CI runs every test. Beside it, a loop
# prints each new largest total size of the Bun TMPDIRs under /dev/shm the moment it sees one, with
# TEST_TMPDIR's size and each file over 50 MiB under either (bytes:hard links:directory), so a run
# that Bazel kills still keeps its peak in test.log.
src=$TEST_SRCDIR/_main
echo "row328 sizes: ${TEST_TARGET:-?} TEST_TMPDIR $(findmnt -no TARGET,FSTYPE -T "$TEST_TMPDIR"); TMPDIR ${TMPDIR-unset}" \
  "$(findmnt -no TARGET,FSTYPE -T "${TMPDIR:-/tmp}"); runfiles links $(find "$src/.." -type l | wc -l);" \
  "/dev/shm $(findmnt -no SOURCE,FSTYPE,OPTIONS -T /dev/shm) $(stat -c '%A %U' /dev/shm)"
(
  peak=0
  while :; do
    size=$(du -sbc /dev/shm/bun-test.* 2> /dev/null | tail -1 | cut -f1)
    if [ "${size:-0}" -gt "$peak" ]; then
      peak=$size
      big=$(find /dev/shm/bun-test.* "$TEST_TMPDIR" -xdev -type f -size +50M -printf '%s:%n:%h ' 2> /dev/null)
      test_tmp=$(du -sb "$TEST_TMPDIR" 2> /dev/null | cut -f1)
      echo "row328 tmpdir: Bun TMPDIRs under /dev/shm hold $((peak / 1048576)) MiB, TEST_TMPDIR $((${test_tmp:-0} / 1048576)) MiB at $(date -u +%T); files over 50 MiB: $big"
    fi
    sleep 1
  done
) &
python3 "$src/bazel/sh/row328-sample.py" "$src/bazel/sh/test_path_ci" "$@"
status=$?
kill $! 2> /dev/null
exit "$status"
