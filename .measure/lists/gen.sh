bash .measure/gen/run.sh; s=$?; echo ran >>"$LEGION_E2E_CASE_RECEIPTS"; cat /work/out/summary.txt; exit $s
