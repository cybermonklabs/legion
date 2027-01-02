# n19/run.sh: runs, at the merge commit in head19, the worker test and the tests of what both sides of the merge changed, in one launch
cd /legion/scratch/tmp/sc; export LEGION_REMOTE_TEST_SRC_BUNDLE=off; E=//packages/envoy; D=$E/internal/dispatch; A=()
for l in $E/cmd/dispatch:dispatch_multiprocess_test $E/cmd/dispatch:dispatch_openapi_document_test $D/api/tests/checks:checks_test $D/api/tests/routes:routes_test $D/routes:routes_test $D/architecture:architecture_test $D/events:events_test \
  $D/store:store_generated_sql_test $D/store:store_migration_files_test $D/store:store_table_classes_test $E:go_vet_linux //:gazelle_test \
  //packages/envoy-client:bun_test_dispatch //packages/envoy-client:bun_test_dispatch_cli //packages/envoy-client:bun_test_dispatch_config_cli //packages/envoy-client:bun_test_dispatch_io //packages/envoy-client:typecheck \
  //packages/contracts:bun_test //packages/contracts:typecheck //packages/contracts:check_go \
  //packages/dispatch:bun_test_web_main_features_issue-page //packages/dispatch:bun_test_web_main_features_project //packages/dispatch:typecheck_app //packages/dispatch:typecheck_test; do A+=(--bazel "$l"); done
"$LEGION_REMOTE_TEST" --ref "$(cat head19)" "${A[@]}" --cpus 30 --cpu-request 28 --mem 96Gi --work-disk 192Gi --deadline 7200 --out n19/out.txt --tail 60 --title "INFRA-10507 merge of main" > n19/run.log 2>&1
echo "exit $?"; grep -aE '^(//|FAIL|--- FAIL|Executed|ERROR)|FAILED|no such target|^LEGION_REMOTE_TEST_EXIT' n19/out.txt | sort -u | cut -c1-220
