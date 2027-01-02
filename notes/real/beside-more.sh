C=$1; out=$2; S=//packages/envoy/internal/dispatch/store; L=()
for t in store_reads_rest_on_test store_table_classes_test store_delivery_columns_test store_one_source_test store_bm25_ranker_test store_autovacuum_test store_builtin_ranker_test store_migration_files_test store_generated_sql_test; do L+=(--bazel $S:$t); done
for i in $(seq 1 10); do L+=(--bazel $S:store_down_files_${i}_test); done
for t in store_issue_policy_test store_policy_rule_postgres17_test control_issue_create_clients_old_constraint control_issue_create_receiver_backfill; do L+=(--bazel $S:$t); done
L+=(--bazel //packages/envoy:squawk_migrations --bazel //packages/envoy/internal/dispatch/pgchannels:pgchannels_test)
"$LEGION_REMOTE_TEST" --ref $C "${L[@]}" --out $out.log > $out.out 2>&1; echo exit $?
grep -aE "^//packages.*(PASSED|FAILED|TIMEOUT|NO STATUS)" $out.log | sort -u | awk '{print $2,$3}' | sort | uniq -c
grep -aE "^//packages.*(FAILED|TIMEOUT|NO STATUS)" $out.log | sort -u | cut -c1-200
grep -a -- '--- FAIL' $out.log | sort -u | cut -c1-200 | sed -n 1,40p
