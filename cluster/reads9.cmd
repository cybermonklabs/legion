s=0
( cd packages/envoy; go run -tags testhooks ./cmd/dispatch openapi ) || exit 1
git status --short | head; [ -z "$(git status --short)" ] && echo "documents: unchanged" || s=1
$BZ test --noshow_progress --keep_going --test_output=errors --experimental_ui_max_stdouterr_bytes=200000000 --local_test_jobs=3  \
  //packages/envoy/internal/dispatch/api/tests/rest:rest_test_shard_1 \
  //packages/envoy/internal/dispatch/api/tests/access:access_test_shard_2 \
  //packages/envoy/internal/dispatch/api/tests/delivery:delivery_test_shard_1 \
  //packages/envoy/internal/dispatch/api/tests/routes:answers_at_a_cut_1_test \
  //packages/envoy/internal/dispatch/api/tests/routes:caller_reads_10_test \
  //packages/envoy/cmd/dispatch:openapi_check \
  //packages/envoy/cmd/dispatch:openapi_hooks_check \
  //packages/daemon/internal/dispatch:api_document_test >/work/out/tests.log 2>&1 || s=1
grep -aE '^//|^Executed|^ERROR' /work/out/tests.log
exit $s
