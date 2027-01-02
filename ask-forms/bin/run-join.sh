#!/usr/bin/env bash
# run-join.sh <commit> <log>: the reached tests on the join with a train group, beside v107.0.0
set -uo pipefail
cd "$LEGION_WORKSPACE"
export GIT_CONFIG_COUNT=5 GIT_CONFIG_KEY_0=pack.threads GIT_CONFIG_VALUE_0=1 GIT_CONFIG_KEY_1=core.deltaBaseCacheLimit GIT_CONFIG_VALUE_1=8m GIT_CONFIG_KEY_2=pack.windowMemory GIT_CONFIG_VALUE_2=16m GIT_CONFIG_KEY_3=core.packedGitLimit GIT_CONFIG_VALUE_3=128m GIT_CONFIG_KEY_4=core.packedGitWindowSize GIT_CONFIG_VALUE_4=8m
D=//packages/envoy/internal/dispatch
labels=(
  //:gazelle_test
  //packages/daemon/internal/registry:registry_test
  //packages/daemon/cmd/legion:legion_ci_file_test
  //packages/daemon/cmd/legion:legion_host_end_test
  //packages/daemon/cmd/legion:legion_leak_check_standin_test
  //packages/daemon/cmd/legion:legion_test_shard_1
  //packages/daemon/cmd/legion:legion_test_shard_10
  //packages/daemon/cmd/legion:legion_test_shard_11
  //packages/daemon/cmd/legion:legion_test_shard_12
  //packages/daemon/cmd/legion:legion_test_shard_2
  //packages/daemon/cmd/legion:legion_test_shard_3
  //packages/daemon/cmd/legion:legion_test_shard_4
  //packages/daemon/cmd/legion:legion_test_shard_5
  //packages/daemon/cmd/legion:legion_test_shard_6
  //packages/daemon/cmd/legion:legion_test_shard_7
  //packages/daemon/cmd/legion:legion_test_shard_8
  //packages/daemon/cmd/legion:legion_test_shard_9
  //packages/daemon/cmd/legion:legion_tls_test
  //packages/envoy/internal/dispatch/api/tests/sight:sight_test
  //packages/envoy/internal/pglisten:pglisten_test
  $D/legion:legion_test
  $D/workflowstore:workflowstore_test
  $D/mergebot:mergebot_test
  $D/graphcensus:graphcensus_test
  $D/graphstore:graphstore_test
  $D/graphstore:graphstore_reads_rest_on_test
  $D/refs:refs_test
  $D/refs:refs_count_document_project_test
  $D/docs:docs_test
  $D/store:store_test
  $D/store:store_reads_rest_on_test
  $D/store:store_table_classes_test
  $D/store:store_one_source_test
  $D/store:store_migration_files_test
  $D/store:store_generated_sql_test
  $D/api/tests/legion:legion_test
  $D/api/tests/delivery:delivery_test
  $D/api/tests/graph:graph_test
  $D/api/tests/asks:asks_test
  $D/api/tests/rest:rest_test
  //packages/envoy/cmd/dispatch-seed:dispatch-seed_test
  //packages/envoy/cmd/dispatch:dispatch_test
  //packages/envoy/cmd/dispatch:dispatch_store_census_test
  //packages/envoy/cmd/dispatch:dispatch_previous_schema_test
  //packages/envoy/cmd/dispatch:dispatch_twobuild_previous_test
  //packages/envoy/cmd/dispatch:dispatch_twobuild_same_test
)
args=(); for l in "${labels[@]}"; do args+=(--bazel "$l"); done
"$LEGION_REMOTE_TEST" --ref "$1" "${args[@]}" --two-builds-previous legion-envoy-v107.0.0 --cpus 30 --request-limits --no-timing --mem 80Gi --work-disk 96Gi --out "$2.full" > "$2" 2>&1
echo "exit $?"; tail -40 "$2" | cut -c1-250
