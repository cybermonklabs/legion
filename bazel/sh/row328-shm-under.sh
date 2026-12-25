#!/usr/bin/env bash
# Row 328's sizing --run_under: runs the test under row328-sample.py, which records the peak use of
# /dev/shm while the test runs, then through test_path_ci as CI runs every test. Beside it, a loop
# prints each new largest total size of the Bun TMPDIRs under /dev/shm the moment it sees one, so a
# run that Bazel kills still keeps its peak in test.log.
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
      echo "row328 tmpdir: Bun TMPDIRs under /dev/shm hold $((peak / 1048576)) MiB at $(date -u +%T)"
    fi
    sleep 1
  done
) &
python3 "$src/bazel/sh/row328-sample.py" "$src/bazel/sh/test_path_ci" "$@"
status=$?
kill $! 2> /dev/null
exit "$status"
