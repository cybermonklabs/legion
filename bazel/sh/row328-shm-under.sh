#!/usr/bin/env bash
# Row 328's --run_under for reading what fills /dev/shm: the test runs under row328-sample.py, then
# through test_path_ci as CI runs every test. Beside it, a loop prints, each time /dev/shm's use has
# grown by 256 MiB more, the sizes of the test's undeclared outputs, its TEST_TMPDIR and the largest
# directories under both, so a run that fills /dev/shm keeps the record of what grew.
src=$TEST_SRCDIR/_main
outputs=${TEST_UNDECLARED_OUTPUTS_DIR:-}
echo "row328 du: ${TEST_TARGET:-?} TEST_TMPDIR $TEST_TMPDIR; outputs ${outputs:-unset}; TMPDIR ${TMPDIR-unset}"
(
  shown=0
  while :; do
    used=$(df -B1M --output=used /dev/shm | tail -1 | tr -d ' ')
    if [ "${used:-0}" -ge $((shown + 256)) ]; then
      shown=$used
      echo "row328 du: /dev/shm holds $used MiB at $(date -u +%T); outputs $(du -xsm "$outputs" 2> /dev/null | cut -f1) MiB;" \
        "TEST_TMPDIR $(du -xsm "$TEST_TMPDIR" 2> /dev/null | cut -f1) MiB; largest:" \
        "$(du -xm --max-depth=5 "$outputs" "$TEST_TMPDIR" 2> /dev/null | sort -rn | head -8 | sed "s#$TEST_TMPDIR#<TEST_TMPDIR>#; s#$outputs#<outputs>#" | tr '\t\n' ': ')"
    fi
    sleep 2
  done
) &
python3 "$src/bazel/sh/row328-sample.py" "$src/bazel/sh/test_path_ci" "$@"
status=$?
kill $! 2> /dev/null
exit "$status"
