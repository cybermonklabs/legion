s=0
$BZ test --noshow_progress --keep_going --test_output=errors --experimental_ui_max_stdouterr_bytes=200000000 --local_test_jobs=2  \
  //packages/envoy/internal/dispatch/api/tests/closes:closes_test_shard_2 \
  //packages/envoy/internal/dispatch/api/tests/issues:issues_test_shard_1 \
  //packages/envoy/internal/dispatch/api/tests/issues:issues_test_shard_2 >/work/out/tests.log 2>&1 || s=1
grep -aE '^//|^Executed|^ERROR' /work/out/tests.log
exit $s
