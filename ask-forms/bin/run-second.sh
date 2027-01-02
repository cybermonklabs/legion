#!/usr/bin/env bash
# run-second.sh <commit> <log>: both Envoy vets and the store suite on the join with #20221, with the tests of the view and its readers
set -uo pipefail
cd "$LEGION_WORKSPACE"; D=//packages/envoy/internal/dispatch
export GIT_CONFIG_COUNT=5 GIT_CONFIG_KEY_0=pack.threads GIT_CONFIG_VALUE_0=1 GIT_CONFIG_KEY_1=core.deltaBaseCacheLimit GIT_CONFIG_VALUE_1=8m GIT_CONFIG_KEY_2=pack.windowMemory GIT_CONFIG_VALUE_2=16m GIT_CONFIG_KEY_3=core.packedGitLimit GIT_CONFIG_VALUE_3=128m GIT_CONFIG_KEY_4=core.packedGitWindowSize GIT_CONFIG_VALUE_4=8m
args=(); for l in //packages/envoy:go_vet_linux //packages/envoy:go_vet_darwin $D/store:store_test $D/store:store_reads_rest_on_test $D/store:store_table_classes_test $D/store:store_delivery_columns_test $D/store:store_one_source_test $D/store:store_migration_files_test $D/store:store_generated_sql_test $D/store/storetest:storetest_test $D/refs:refs_test $D/graphcensus:graphcensus_test //packages/envoy/cmd/dispatch:dispatch_store_census_test //packages/envoy/cmd/dispatch:dispatch_previous_schema_test //:gazelle_test; do args+=(--bazel "$l"); done
"$LEGION_REMOTE_TEST" --ref "$1" "${args[@]}" --cpus 30 --request-limits --no-timing --mem 80Gi --work-disk 96Gi --out "$2.full" > "$2" 2>&1
echo "exit $?"; date -u +%H:%M:%SZ; grep -aE '^//\S+ .*(PASSED|FAILED|TIMEOUT|NO STATUS)|^ERROR|FAILED TO BUILD' "$2.full" | sort -u | cut -c1-200 | tail -70; tail -6 "$2" | cut -c1-250
