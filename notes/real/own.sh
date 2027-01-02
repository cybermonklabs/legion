C=$1; out=$2; S=//packages/envoy/internal/dispatch/store
"$LEGION_REMOTE_TEST" --ref $C --bazel $S/cmd/baseline:baseline_test --bazel $S/cmd/baseline:baseline_prove_test --bazel $S/cmd/coldmigration:coldmigration_test --bazel //packages/envoy:edited_migrations --bazel //packages/envoy/internal/dispatch/api/tests/issues:source_guards_test --out $out.log > $out.out 2>&1; echo "exit $?"
grep -aE "^//packages.*(PASSED|FAILED|TIMEOUT|NO STATUS)" $out.log | sort -u | cut -c1-160
grep -a -- '--- FAIL' $out.log | sort -u | cut -c1-200 | sed -n 1,40p; grep -a "run 2027" $out.out | head -1 | cut -c1-250
