## What changes

Editing the Dispatch domain model reruns tests that only use the document parser. The parser now imports a small package with the typed block attribute value and the reserved graph edge kinds. The parser's host-Go coverage test stages the same smaller source dependency. The wire encoding, edge-kind list, and assertions are unchanged.

This serves [INFRA-9347, narrowing Legion's test inputs](https://dispatch.tail12ec1c.ts.net/issues/INFRA-9347).

## Verification

- Bazel's declared graph for `model.go` reaches **341 → 261** labels within the original 344-label replay cohort at this branch's base and head: **80 fewer**. The Go-library-only graph drops **326 → 245**; the two counts differ because the file can also be supplied as data. The graph check rejects the baseline (all five document-parser test labels still reach `model.go`) and passes on the change. The model package's own test and the Dispatch API test still reach `model.go`.
- All 80 labels freed from `model.go` still reach the new `blockwire` library, so the graph retains their dependency on the moved declarations.
- The block attribute JSON test, the document parser's directive and issue-attribute round trips, and the document read-cache accounting test passed. `go run ./cmd/dispatch-modules check --exact` passed. Gazelle was run for the five affected packages; its follow-up diff showed only the known local generator's stale `pgerrcode` resolution, which this patch does not change.
- `go run -p 2 ./cmd/dispatch openapi --check` passed: the command's fresh render matched the committed OpenAPI entries for both API versions.
- The focused API run passed both the structural-edge test and the catalogue's invalid-edge control with the full API test package compiled.
- `go vet` passed on the wire, model, parser, and docs packages and on the API's 867 production Go files. Vetting the API test package together with production timed out.
- A local Go cache control warmed both a test that imports the model (`TestCommentDeliveryDoesNotNotifyRoutesForHumanAuthors`) and a parser test. Both were cached with no change; a non-behavioral edit to `model.go` via Go's source overlay reran the event test and left the parser test cached. This is not the Bazel replay.

**Replay measurement: pending a Job.** On base `6ac1341446a` and this head, append the replay tool's Go edit to `packages/envoy/internal/dispatch/model/model.go`: `var reachReplayNonce string` and `func init() { reachReplayNonce = "<job nonce>" }`, then revert it. Use the same nonce, test population selection, unchanged check, and forced-rerun check in both arms. In a separate arm, apply the same edit to `packages/envoy/internal/dispatch/blockwire/blockwire.go` at head, to measure reach of the new source itself.

## Merge order

The simulated merge against [#8145, “refactor(testhelpers): share fixture helpers across Go modules”](https://github.com/cybermonklabs/legion/pull/8145), conflicts in the Dispatch API `BUILD.bazel`, `going_catalogue.go`, `going_catalogue_test.go`, and `model/model.go`. The API build file also conflicts on bare main against that head. Neither pull request is in this branch; whichever lands second reconciles with main.

<details>
<summary>The 80 labels that no longer reach model.go</summary>

```text
//.github/scripts:check_private_names_port_test
//packages/daemon/cmd/legion:legion_builds_census_test
//packages/daemon/cmd/legion:legion_test_shards_test
//packages/daemon/internal/admit:admit_go_list_test
//packages/daemon/internal/admit:admit_operation_race_test
//packages/daemon/internal/admit:admit_test
//packages/daemon/internal/answer:answer_test
//packages/daemon/internal/answerloop:answerloop_test
//packages/daemon/internal/api:api_merge_order_test
//packages/daemon/internal/api:api_test
//packages/daemon/internal/appauth:appauth_test
//packages/daemon/internal/blockers:blockers_test
//packages/daemon/internal/classify:classify_test
//packages/daemon/internal/config:config_test
//packages/daemon/internal/core/lean:close_wait_fixed_seed_test
//packages/daemon/internal/core/lean:close_wait_test
//packages/daemon/internal/core/lean:step_workflow_fixed_seed_test
//packages/daemon/internal/core/lean:step_workflow_test
//packages/daemon/internal/core/workflow:workflow_test
//packages/daemon/internal/corerun/workflowcore:workflowcore_test
//packages/daemon/internal/daemon:daemon_plugin_pack_test
//packages/daemon/internal/dispatchtool:dispatchtool_test
//packages/daemon/internal/experiment:experiment_test
//packages/daemon/internal/fault:fault_test
//packages/daemon/internal/ghtool:ghtool_test
//packages/daemon/internal/githubtest/worldauth:worldauth_test
//packages/daemon/internal/leakguard:leakguard_test
//packages/daemon/internal/modeltoken:modeltoken_test
//packages/daemon/internal/natsauth:natsauth_test
//packages/daemon/internal/pause:pause_test
//packages/daemon/internal/projection:projection_test
//packages/daemon/internal/record/leancopy:leancopy_test
//packages/daemon/internal/record:record_check_states_test
//packages/daemon/internal/record:record_copy_writers_test
//packages/daemon/internal/record:record_fence_reads_test
//packages/daemon/internal/record:record_test
//packages/daemon/internal/reopenreport:reopenreport_test
//packages/daemon/internal/repocache:repocache_test
//packages/daemon/internal/runtime/sandbox:sandbox_test
//packages/daemon/internal/runtime/tmux:tmux_test
//packages/daemon/internal/store:store_test
//packages/daemon/internal/stream:stream_test
//packages/daemon/internal/textcheck:textcheck_go_list_test
//packages/daemon/internal/textcheck:textcheck_test
//packages/daemon/internal/websearch:websearch_test
//packages/daemon/internal/workflow:workflow_test
//packages/envoy/cmd/dispatch-migrate:dispatch-migrate_test
//packages/envoy/dispatchbody:dispatchbody_test
//packages/envoy/infra/gcp:gcp_test
//packages/envoy/internal/ciphertoken:ciphertoken_test
//packages/envoy/internal/dispatch/accesslog:accesslog_test
//packages/envoy/internal/dispatch/embed:embed_test
//packages/envoy/internal/dispatch/files:files_test
//packages/envoy/internal/dispatch/githubapp/ratelimit:ratelimit_test
//packages/envoy/internal/dispatch/githubapp:githubapp_test
//packages/envoy/internal/dispatch/issuelist:issuelist_test
//packages/envoy/internal/dispatch/itemblocks:itemblocks_test
//packages/envoy/internal/dispatch/mergewindow/cancel:cancel_test
//packages/envoy/internal/dispatch/pmdoc:control_composed_workflows_remove_issue
//packages/envoy/internal/dispatch/pmdoc:pmdoc_bench_test
//packages/envoy/internal/dispatch/pmdoc:pmdoc_counted_test
//packages/envoy/internal/dispatch/pmdoc:pmdoc_tables_noinline_test
//packages/envoy/internal/dispatch/pmdoc:pmdoc_test
//packages/envoy/internal/dispatch/pmdoc:pmdoc_web_fixture_test
//packages/envoy/internal/dispatch/redeliver:redeliver_test
//packages/envoy/internal/dispatch/rerank:rerank_test
//packages/envoy/internal/dispatch/specform:specform_counted_test
//packages/envoy/internal/dispatch/specform:specform_test
//packages/envoy/internal/dispatch/store/dpopreplay:dpopreplay_test
//packages/envoy/internal/dispatch/store/peoplestore:peoplestore_test
//packages/envoy/internal/dispatch/store/projectowners:projectowners_test
//packages/envoy/internal/dispatch/store/storetest:storetest_test
//packages/envoy/internal/dispatch/versions:versions_test
//packages/envoy/internal/dispatch/xidwindowtest:xidwindowtest_alone_test
//packages/envoy/internal/dispatch/xidwindowtest:xidwindowtest_host_test
//packages/envoy/internal/dispatch/xidwindowtest:xidwindowtest_test
//packages/envoy/internal/integration:integration_test
//packages/envoy/loadtest/browsertype:browsertype_test
//scripts:stage1_skeleton_test
//tools/bazelci/cmd/ci-test-results:ci-test-results_test
```

</details>
