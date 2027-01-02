C=$1; out=$2; S=//packages/envoy/internal/dispatch/store; L=()
for i in $(seq 1 30); do L+=(--bazel $S:store_test_shard_$i); done
L+=(--bazel //packages/envoy/internal/dispatch/api/tests/issues:source_guards_test --bazel //packages/envoy:edited_migrations --bazel $S/cmd/baseline:baseline_prove_test)
for t in dispatch_previous_schema_test dispatch_twobuild_previous_documents_test dispatch_twobuild_previous_test dispatch_twobuild_same_documents_test dispatch_twobuild_same_test; do L+=(--bazel //packages/envoy/cmd/dispatch:$t); done
L+=(--bazel //packages/envoy/internal/dispatch/readiness:readiness_test --bazel //packages/envoy/internal/dispatch/embedqueue:embedqueue_test)
"$LEGION_REMOTE_TEST" --ref $C "${L[@]}" --out $out.log > $out.out 2>&1; echo exit $?
grep -aE "^//packages.*(PASSED|FAILED|TIMEOUT|NO STATUS)" $out.log | sort -u | awk '{print $2,$3}' | sort | uniq -c
grep -aE "^//packages.*(FAILED|TIMEOUT|NO STATUS)" $out.log | sort -u | cut -c1-200
grep -a -- '--- FAIL' $out.log | sort -u | cut -c1-200 | sed -n 1,40p
