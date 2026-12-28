## What changes

Editing the Dispatch domain model reruns tests that only use the document parser. The parser now imports a small package with the typed block attribute value and the reserved graph edge kinds. The parser's host-Go coverage test stages the same smaller source dependency. The wire encoding, edge-kind list, and assertions are unchanged.

The skill-scenario parser compiles against both current and historical Dispatch source. It now passes block attributes through to JSON without naming their Go type, and still omits the field when the slice is empty. The wire-only test now runs in `blockwire_test` instead of `model_test`; the model's production import of the wire package remains.

This serves [INFRA-9347, narrowing Legion's test inputs](https://dispatch.tail12ec1c.ts.net/issues/INFRA-9347).

## Verification

- Bazel's declared graph for `model.go` reaches **341 → 261** labels within the original 344-label replay cohort at base `6ac1341446a` and model migration commit `dc87b7bd6b91`: **80 fewer**. The Go-library-only graph drops **326 → 245**; the two counts differ because the file can also be supplied as data. The graph check rejects the baseline (all five document-parser test labels still reach `model.go`) and passes on the migration. The model package's own test and the Dispatch API test still reach `model.go`. The reproduction below can also be run at the current review head.
- All 80 labels freed from `model.go` still reach the new `blockwire` library, so the graph retains their dependency on the moved declarations.
- The block attribute JSON test, the document parser's directive and issue-attribute round trips, and the document read-cache accounting test passed. `go run ./cmd/dispatch-modules check --exact` passed. Gazelle was run for the five affected packages; its follow-up diff showed only the known local generator's stale `pgerrcode` resolution, which this patch does not change.
- `go run -p 2 ./cmd/dispatch openapi --check` passed: the command's fresh render matched the committed OpenAPI entries for both API versions.
- The focused API run passed both the structural-edge test and the catalogue's invalid-edge control with the full API test package compiled.
- `go vet` passed on the wire, model, parser, and docs packages and on the API's 867 production Go files. Vetting the API test package together with production timed out.
- A local Go cache control warmed both a test that imports the model (`TestCommentDeliveryDoesNotNotifyRoutesForHumanAuthors`) and a parser test. Both were cached with no change; a non-behavioral edit to `model.go` via Go's source overlay reran the event test and left the parser test cached. This is not the Bazel replay.
- After moving the wire cases, `go test -count=1 -v ./internal/dispatch/blockwire` passed `TestBlockAttributeValueWire` with all its existing cases. The generated Bazel rule embeds `blockwire`, not `model`.
- The scenario parser's actual Go overlay built against both the pre-move source and the corrected source tree. Both binaries omitted the attribute field for an untyped block and returned the same typed `steps` attribute. A separate serialization check exercised nil and empty slices and kept the JSON number for a typed minutes attribute on both.
- The original overlay source failed against the same corrected Envoy sources with `undefined: model.BlockAttributeValue`, so the compatibility check reproduces the review finding.
- At `45df7ee44dca`, Gazelle in diff mode checked nine affected packages. The raw run produced only five substitutions from the prebuilt binary's known stale `pgerrcode` resolution. With the committed `:pgerrcode` label supplied through a temporary resolve directive, the same command exited zero and produced an empty diff. No resolve directive or generated dependency correction is in the pull request.

### Measured Bazel replay

**Editing `model.go` reran 99 fewer cacheable targets: 414 → 315 (23.9%)** among the targets with results. The jobs were `reach-model-20261223t020142z-mergebase-5dtnm` at the exact merge base [`6ac1341446a`](https://github.com/cybermonklabs/legion/commit/6ac1341446a047250606ddaf6729e42c0ccca2f7) and `reach-model-20261223t020142z-b-zx2jg` at [`45df7ee44dca`](https://github.com/cybermonklabs/legion/commit/45df7ee44dcac84ed95cdea7641fe92711d70247). See the [replay job logs](https://dispatch.tail12ec1c.ts.net/issues/INFRA-9347/artifacts/phase2-reach-model-jobs-tar-gz), lines 5660–5668 and 6607–6616 of the two jobs’ `log.txt` files respectively.

| Revision and edited file | Cacheable reruns (historical seconds; labels timed) | External reruns (historical seconds; labels timed) | Total reruns (historical seconds; labels timed) | Replay edit phase, wall seconds |
| --- | ---: | ---: | ---: | ---: |
| Merge base: `model.go` | 414 (26,161.8305 s; 234/414) | 126 (5,678.4015 s; 93/126) | 540 (31,840.2320 s; 327/540) | 910 |
| Measured head: `model.go` | 315 (21,988.9945 s; 166/315) | 126 (5,678.4015 s; 93/126) | 441 (27,667.3960 s; 259/441) | 775 |
| Measured head: `blockwire.go` | 415 (26,161.8305 s; 234/415) | 126 (5,678.4015 s; 93/126) | 541 (31,840.2320 s; 327/541) | 913 |

Historical seconds sum each rerun label’s median uncached CI duration when one is available (`baseline-tests.json`); untimed labels are unknown, not zero. They are not elapsed CI time. Replay wall seconds are from the edit phase’s start to the revert phase’s start, including builds and artifact upload. The jobs replaced test bodies with a no-op to count cache misses; they did not time ordinary test execution. The same 126 external labels reran even with no edit and are not a saving from the change.

On the **2,090 labels with results on both revisions** (1,964 cacheable and 126 external), 99 labels left the cacheable `model.go` rerun set, none joined, and 315 remained. The selected population grew from 2,094 to 2,096: `//packages/envoy/internal/dispatch/blockwire:blockwire_test` and `//packages/envoy/internal/dispatch/blockwire:envoy_gofmt_test` are the only additions, and no selected target disappeared. Neither addition reran for `model.go`. Both reran for `blockwire.go`; compared with the base `model.go` set, the only label that stopped rerunning for that wire edit was `//packages/envoy/internal/dispatch/model:envoy_gofmt_test`.

Controls: the unchanged runs had **zero cacheable reruns** ([base](https://storage.cloud.google.com/theorem-build-io/out/infra9347/reach-measure-v3/model-mergebase-base-again.count.txt), [head](https://storage.cloud.google.com/theorem-build-io/out/infra9347/reach-measure-v3/model-b-base-again.count.txt)). The forced-rerun runs reused no cached results and reran **1,964/1,968** eligible cacheable labels at [base](https://storage.cloud.google.com/theorem-build-io/out/infra9347/reach-measure-v3/model-mergebase-positive.count.txt) and **1,966/1,970** at [head](https://storage.cloud.google.com/theorem-build-io/out/infra9347/reach-measure-v3/model-b-positive.count.txt). Each revert reproduced the edit's rerun label set exactly. The whole-population verdict remains `UNKNOWN`: these same four labels failed to build and gave no result in either job:

- `//bazel/tools:tool_prepush_strace_test`
- `//bazel/tools:tool_prepush_strace_x86_64_test`
- `//packages/daemon/internal/leakguard:leakguard_prepush_step_test`
- `//scripts:convert_uncached_tests_test`

### Prose-only update after the replay head

The replay was run at [`45df7ee44dca`](https://github.com/cybermonklabs/legion/commit/45df7ee44dcac84ed95cdea7641fe92711d70247). The delta to [`a9f12596d05d`](https://github.com/cybermonklabs/legion/commit/a9f12596d05d69fc46e98fa36b1b0f5379d5efaf) is prose only: two stale code comments were deleted, and the plan-size negative-control instructions now point to `blockwire.go`.

```text
packages/contracts/src/dispatch-api-graph.ts                      | 6 ------
packages/daemon/internal/daemon/composed_workflows_live_test.go   | 4 ----
scripts/e2e/docs/plan-task-size.md                                | 2 +-
3 files changed, 1 insertion(+), 11 deletions(-)
```

Current head [`c1e61ea24fa3`](https://github.com/cybermonklabs/legion/commit/c1e61ea24fa33ef225be5ba63b061187030130dd) merged `origin/main` at [`8e170e7d71de`](https://github.com/cybermonklabs/legion/commit/8e170e7d71de9de4937b2da4ce58458eab8dda63) once; the measured replay above remains on `45df7ee44dca`.

## Merge order

The simulated merge against [#8145, “refactor(testhelpers): share fixture helpers across Go modules”](https://github.com/cybermonklabs/legion/pull/8145), conflicts in the Dispatch API `BUILD.bazel`, `going_catalogue.go`, `going_catalogue_test.go`, and `model/model.go`. The API build file also conflicts on bare main against that head. Neither pull request is in this branch; whichever lands second reconciles with main.


The open pull-request scan found 14 that add references to the removed names: [#6399](https://github.com/cybermonklabs/legion/pull/6399), [#9021](https://github.com/cybermonklabs/legion/pull/9021), [#8702](https://github.com/cybermonklabs/legion/pull/8702), [#6539](https://github.com/cybermonklabs/legion/pull/6539), [#4984](https://github.com/cybermonklabs/legion/pull/4984), [#6467](https://github.com/cybermonklabs/legion/pull/6467), [#6606](https://github.com/cybermonklabs/legion/pull/6606), [#6852](https://github.com/cybermonklabs/legion/pull/6852), [#7045](https://github.com/cybermonklabs/legion/pull/7045), [#7119](https://github.com/cybermonklabs/legion/pull/7119), [#8985](https://github.com/cybermonklabs/legion/pull/8985), [#10343](https://github.com/cybermonklabs/legion/pull/10343), [#10581](https://github.com/cybermonklabs/legion/pull/10581), and [#10685](https://github.com/cybermonklabs/legion/pull/10685). They already conflicted with `main` when checked. [#6399’s work, INFRA-3577](https://dispatch.tail12ec1c.ts.net/issues/INFRA-3577), is in the backlog; its new test still needs the migration even if its lines merge cleanly. #6539 adds the name in TypeScript comments only.

For whichever Go change lands second, replace the removed selectors with `blockwire.BlockAttributeValue` or `blockwire.GraphEdgeKinds`, import `github.com/sjawhar/envoy/internal/dispatch/blockwire`, and regenerate the Bazel dependency on `//packages/envoy/internal/dispatch/blockwire` with Gazelle. Do not restore a model alias.

## Reproduce the graph counts

Use two clean checkouts: base `6ac1341446a047250606ddaf6729e42c0ccca2f7` and this pull request's head. The intersection uses **only** the 344 unique cacheable labels between `-- run, cacheable` and `-- run, external` in `main-after-e02.count.txt` (the `model.go` edit, identical to its revert), from replay Job `reach-after-20261222t205855z-m8ntl` at `ccd91893fa34555c182f7d76a900ce083359971d`. The exact extracted labels are in the cohort section below.

```sh
scratch=$(mktemp -d)
# Set base_checkout and head_checkout to the two absolute checkout paths.
for arm in base head; do
  case "$arm" in base) checkout=$base_checkout;; head) checkout=$head_checkout;; esac
  (cd "$checkout" && bazel query --noimplicit_deps --order_output=no --output=xml \
    'kind(rule, //...) + //packages/envoy/internal/dispatch/model:model.go') > "$scratch/$arm.xml"
done
gh pr view 12475 --repo cybermonklabs/legion --json body --jq .body > "$scratch/review.md"
python3 - "$scratch" <<'PY'
from collections import defaultdict
from pathlib import Path
import sys
import xml.etree.ElementTree as ET
root = Path(sys.argv[1])
body = (root / 'review.md').read_text()
cohort = set(body.split('<!-- model-reach-cohort-begin -->\n```text\n', 1)[1].split('\n```', 1)[0].splitlines())
assert len(cohort) == 344
pkg = '//packages/envoy/internal/dispatch/model:'
results = {}
for arm in ('base', 'head'):
    nodes = {n.get('name'): n for n in ET.parse(root / f'{arm}.xml').getroot()}
    reverse = defaultdict(set)
    for parent, node in nodes.items():
        for entry in node.findall('rule-input'):
            child = entry.get('name')
            if child in nodes:
                reverse[child].add(parent)
    for what, child in [('file', pkg+'model.go'), ('library', pkg+'model')]:
        assert child in nodes
        frontier = [child]
        seen = {child}
        for node in frontier:
            more = reverse[node] - seen
            seen.update(more)
            frontier.extend(sorted(more))
        results[arm, what] = seen & cohort
        print(arm, what, len(results[arm, what]))
assert not (results['head', 'file'] - results['base', 'file'])
print('\n'.join(sorted(results['base', 'file'] - results['head', 'file'])))
PY
```

<details>
<summary>The exact 344-label replay cohort</summary>

<!-- model-reach-cohort-begin -->
```text
//.github/scripts:check_go_build_tags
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
//packages/daemon/internal/daemon:daemon_group1_test
//packages/daemon/internal/daemon:daemon_group2_test
//packages/daemon/internal/daemon:daemon_group3_test
//packages/daemon/internal/daemon:daemon_group4_test
//packages/daemon/internal/daemon:daemon_group5_test
//packages/daemon/internal/daemon:daemon_kept_property_test
//packages/daemon/internal/daemon:daemon_nats_grant_servers_test
//packages/daemon/internal/daemon:daemon_plugin_pack_test
//packages/daemon/internal/daemon:daemon_step_models_chain_test
//packages/daemon/internal/daemon:daemon_test
//packages/daemon/internal/dispatchtool:dispatchtool_test
//packages/daemon/internal/experiment:experiment_test
//packages/daemon/internal/fault:fault_test
//packages/daemon/internal/ghtool:ghtool_test
//packages/daemon/internal/githubtest/worldauth:worldauth_test
//packages/daemon/internal/intake:intake_check_states_test
//packages/daemon/internal/intake:intake_test
//packages/daemon/internal/leakguard:leakguard_test
//packages/daemon/internal/modeltoken:modeltoken_test
//packages/daemon/internal/natsauth:natsauth_test
//packages/daemon/internal/pause:pause_test
//packages/daemon/internal/platform/pg:pg_type_walk_test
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
//packages/daemon/internal/store/storetext:storetext_source_walk_test
//packages/daemon/internal/store:store_test
//packages/daemon/internal/stream:stream_test
//packages/daemon/internal/textcheck:textcheck_go_list_test
//packages/daemon/internal/textcheck:textcheck_repository_walk_test
//packages/daemon/internal/textcheck:textcheck_test
//packages/daemon/internal/websearch:websearch_test
//packages/daemon/internal/workflow:workflow_test
//packages/dispatch:census_structure
//packages/dispatch:e2e_chromium_alone
//packages/dispatch:e2e_chromium_bus
//packages/dispatch:e2e_embedder
//packages/dispatch:e2e_firefox_alone
//packages/dispatch:e2e_full_shard_11
//packages/dispatch:e2e_full_shard_12
//packages/dispatch:e2e_full_shard_13
//packages/dispatch:e2e_full_shard_14
//packages/dispatch:e2e_full_shard_15
//packages/dispatch:e2e_full_shard_16
//packages/dispatch:e2e_full_shard_17
//packages/dispatch:e2e_full_shard_18
//packages/dispatch:e2e_full_shard_19
//packages/dispatch:e2e_full_shard_20
//packages/dispatch:e2e_full_shard_201
//packages/dispatch:e2e_full_shard_202
//packages/dispatch:e2e_full_shard_203
//packages/dispatch:e2e_full_shard_204
//packages/dispatch:e2e_full_shard_205
//packages/dispatch:e2e_full_shard_206
//packages/dispatch:e2e_full_shard_207
//packages/dispatch:e2e_full_shard_208
//packages/dispatch:e2e_full_shard_21
//packages/dispatch:e2e_full_shard_22
//packages/dispatch:e2e_full_shard_23
//packages/dispatch:e2e_full_shard_24
//packages/dispatch:e2e_full_shard_25
//packages/dispatch:e2e_full_shard_26
//packages/dispatch:e2e_full_shard_27
//packages/dispatch:e2e_full_shard_28
//packages/dispatch:e2e_full_shard_29
//packages/dispatch:e2e_full_shard_30
//packages/dispatch:e2e_full_shard_31
//packages/dispatch:e2e_full_shard_32
//packages/dispatch:e2e_full_shard_33
//packages/dispatch:e2e_full_shard_34
//packages/dispatch:e2e_full_shard_35
//packages/dispatch:e2e_full_shard_36
//packages/dispatch:e2e_full_shard_37
//packages/dispatch:e2e_full_shard_38
//packages/dispatch:e2e_layout_shard_1
//packages/dispatch:e2e_layout_shard_2
//packages/dispatch:e2e_multiprocess_witness
//packages/dispatch:e2e_verified_github
//packages/dispatch:e2e_visual
//packages/dispatch:e2e_webkit_alone
//packages/envoy-client:stack_commands_bundle
//packages/envoy/cievidence:cievidence_conclusion_table_test
//packages/envoy/cmd/cipher-refgen:cipher-refgen_test
//packages/envoy/cmd/dispatch-migrate:dispatch-migrate_test
//packages/envoy/cmd/dispatch-modules:dispatch-modules_real_test
//packages/envoy/cmd/dispatch-seed:dispatch-seed_test
//packages/envoy/cmd/dispatch:control_issue_create_receiver_unknown_off
//packages/envoy/cmd/dispatch:dispatch_alone_test
//packages/envoy/cmd/dispatch:dispatch_basebuild_test
//packages/envoy/cmd/dispatch:dispatch_checkout_builds_test
//packages/envoy/cmd/dispatch:dispatch_full_margin_memory_test
//packages/envoy/cmd/dispatch:dispatch_measurements_test
//packages/envoy/cmd/dispatch:dispatch_memory_test
//packages/envoy/cmd/dispatch:dispatch_merge_bot_runtime_test
//packages/envoy/cmd/dispatch:dispatch_multiprocess_test
//packages/envoy/cmd/dispatch:dispatch_test
//packages/envoy/cmd/dispatch:dispatch_textsearch_refusals_test
//packages/envoy/cmd/dispatch:dispatch_twobuild_previous_test
//packages/envoy/cmd/dispatch:dispatch_twobuild_same_test
//packages/envoy/cmd/dispatch:event_store_containers_test
//packages/envoy/cmd/dispatch:openapi_check
//packages/envoy/cmd/event-jobs:event-jobs_test
//packages/envoy/cmd/event-jobs:event_jobs_code_survival_containers_test
//packages/envoy/cmd/event-jobs:event_jobs_git_facts_containers_test
//packages/envoy/cmd/listener:event_store_containers_test
//packages/envoy/cmd/listener:listener_group1_test
//packages/envoy/cmd/listener:listener_group2_test
//packages/envoy/cmd/listener:listener_group3_test
//packages/envoy/cmd/listener:listener_group4_test
//packages/envoy/cmd/listener:listener_serverchange_test
//packages/envoy/cmd/listener:listener_test
//packages/envoy/cmd/listener:listener_walk_test
//packages/envoy/cmd/listener:listener_writer_inventory_test
//packages/envoy/cmd/merge-bot-check:merge-bot-check_test
//packages/envoy/cmd/merge-bot-check:required_check_carriers_test
//packages/envoy/cmd/merge-window-replay:merge-window-replay_test
//packages/envoy/dispatchbody:dispatchbody_test
//packages/envoy/going/chips:chips_test
//packages/envoy/going/eval:eval_test
//packages/envoy/infra/gcp:gcp_test
//packages/envoy/infra:go_vet_live
//packages/envoy/internal/bus:bus_census_test
//packages/envoy/internal/cipher/identity/boot:boot_boundary_test
//packages/envoy/internal/cipher/secretstore/backends:backends_listing_test
//packages/envoy/internal/ciphertoken:ciphertoken_test
//packages/envoy/internal/dispatch/access:access_test
//packages/envoy/internal/dispatch/accesslog:accesslog_test
//packages/envoy/internal/dispatch/api:api_access_plan_test
//packages/envoy/internal/dispatch/api:api_alone_test
//packages/envoy/internal/dispatch/api:api_claim_model_test
//packages/envoy/internal/dispatch/api:api_corpus_measurement_test
//packages/envoy/internal/dispatch/api:api_dispatch_cli_test
//packages/envoy/internal/dispatch/api:api_no_database_test
//packages/envoy/internal/dispatch/api:api_norace_counted_test
//packages/envoy/internal/dispatch/api:api_norace_test
//packages/envoy/internal/dispatch/api:api_pg_stat_test
//packages/envoy/internal/dispatch/api:api_source_guards_test
//packages/envoy/internal/dispatch/api:api_test
//packages/envoy/internal/dispatch/api:api_test_shard_2
//packages/envoy/internal/dispatch/api:api_test_shard_3
//packages/envoy/internal/dispatch/api:api_test_shard_4
//packages/envoy/internal/dispatch/api:api_test_shard_5
//packages/envoy/internal/dispatch/api:api_test_shard_6
//packages/envoy/internal/dispatch/api:api_test_shard_7
//packages/envoy/internal/dispatch/api:api_test_shard_8
//packages/envoy/internal/dispatch/api:api_test_shards_test
//packages/envoy/internal/dispatch/api:control_issue_create_clients_edit_drops
//packages/envoy/internal/dispatch/api:control_issue_create_clients_mint_authority
//packages/envoy/internal/dispatch/api:control_issue_create_clients_p0
//packages/envoy/internal/dispatch/api:control_issue_create_clients_read_beside
//packages/envoy/internal/dispatch/api:control_issue_create_clients_read_only
//packages/envoy/internal/dispatch/api:control_issue_create_receiver_no_person
//packages/envoy/internal/dispatch/api:control_issue_create_receiver_other_project
//packages/envoy/internal/dispatch/api:control_issue_create_receiver_owner
//packages/envoy/internal/dispatch/api:control_issue_create_receiver_v1_only
//packages/envoy/internal/dispatch/architecture:architecture_alone_test
//packages/envoy/internal/dispatch/architecture:architecture_test
//packages/envoy/internal/dispatch/asks:asks_test
//packages/envoy/internal/dispatch/asof:asof_test
//packages/envoy/internal/dispatch/boardrank:boardrank_test
//packages/envoy/internal/dispatch/checkapply:checkapply_test
//packages/envoy/internal/dispatch/cireconcile:cireconcile_test
//packages/envoy/internal/dispatch/cmd/seed-issue-shape:seed-issue-shape_test
//packages/envoy/internal/dispatch/dashboard:dashboard_test
//packages/envoy/internal/dispatch/delivery/linearhistory:linearhistory_test
//packages/envoy/internal/dispatch/delivery/measures:measures_test
//packages/envoy/internal/dispatch/delivery:delivery_alone_test
//packages/envoy/internal/dispatch/delivery:delivery_test
//packages/envoy/internal/dispatch/deliveryaudit:deliveryaudit_test
//packages/envoy/internal/dispatch/deliveryrank:deliveryrank_test
//packages/envoy/internal/dispatch/docs:docs_alone_test
//packages/envoy/internal/dispatch/docs:docs_bench_test
//packages/envoy/internal/dispatch/docs:docs_block_path_test
//packages/envoy/internal/dispatch/docs:docs_edit_rebuild_test
//packages/envoy/internal/dispatch/docs:docs_measurements_test
//packages/envoy/internal/dispatch/docs:docs_norace_test
//packages/envoy/internal/dispatch/docs:docs_test
//packages/envoy/internal/dispatch/docs:docs_test_shard_2
//packages/envoy/internal/dispatch/docs:docs_test_shard_3
//packages/envoy/internal/dispatch/docs:docs_test_shard_4
//packages/envoy/internal/dispatch/docs:docs_test_shard_5
//packages/envoy/internal/dispatch/docs:docs_test_shard_6
//packages/envoy/internal/dispatch/docs:docs_test_shard_7
//packages/envoy/internal/dispatch/docs:docs_test_shard_8
//packages/envoy/internal/dispatch/docs:docs_test_shards_test
//packages/envoy/internal/dispatch/duty:duty_alone_test
//packages/envoy/internal/dispatch/duty:duty_test
//packages/envoy/internal/dispatch/embed:embed_test
//packages/envoy/internal/dispatch/embedqueue:embedqueue_alone_test
//packages/envoy/internal/dispatch/embedqueue:embedqueue_measurements_test
//packages/envoy/internal/dispatch/embedqueue:embedqueue_test
//packages/envoy/internal/dispatch/events:events_test
//packages/envoy/internal/dispatch/files:files_test
//packages/envoy/internal/dispatch/githubapi:githubapi_test
//packages/envoy/internal/dispatch/githubapp/ratelimit:ratelimit_test
//packages/envoy/internal/dispatch/githubapp:githubapp_test
//packages/envoy/internal/dispatch/graphcensus:graphcensus_test
//packages/envoy/internal/dispatch/graphstore:graphstore_test
//packages/envoy/internal/dispatch/hnswfreeze:hnswfreeze_test
//packages/envoy/internal/dispatch/identity:identity_test
//packages/envoy/internal/dispatch/issuelist:issuelist_test
//packages/envoy/internal/dispatch/issuerecords:issuerecords_test
//packages/envoy/internal/dispatch/itemblocks:itemblocks_test
//packages/envoy/internal/dispatch/legion/legionbench:legionbench_test
//packages/envoy/internal/dispatch/legion/legiontest:legiontest_test
//packages/envoy/internal/dispatch/legion/metrics:metrics_measurements_test
//packages/envoy/internal/dispatch/legion/metrics:metrics_test
//packages/envoy/internal/dispatch/legion:legion_test
//packages/envoy/internal/dispatch/legionfacts/independent/cmd:cmd_test
//packages/envoy/internal/dispatch/legionfacts/independent:independent_test
//packages/envoy/internal/dispatch/legionfacts:legionfacts_test
//packages/envoy/internal/dispatch/mergebot/mergebotgithub:mergebotgithub_test
//packages/envoy/internal/dispatch/mergebot/mergebotstore:mergebotstore_test
//packages/envoy/internal/dispatch/mergebot:mergebot_test
//packages/envoy/internal/dispatch/mergewindow/cancel:cancel_test
//packages/envoy/internal/dispatch/mergewindow/conflicts:conflicts_test
//packages/envoy/internal/dispatch/mergewindow/mergewindowtest:mergewindowtest_test
//packages/envoy/internal/dispatch/mergewindow:mergewindow_check_states_test
//packages/envoy/internal/dispatch/mergewindow:mergewindow_test
//packages/envoy/internal/dispatch/model:envoy_gofmt_test
//packages/envoy/internal/dispatch/model:model_check_states_test
//packages/envoy/internal/dispatch/model:model_test
//packages/envoy/internal/dispatch/outbox:outbox_alone_test
//packages/envoy/internal/dispatch/outbox:outbox_expects_reply_test
//packages/envoy/internal/dispatch/outbox:outbox_test
//packages/envoy/internal/dispatch/pmdoc/schemanodes:schemanodes_test
//packages/envoy/internal/dispatch/pmdoc:control_composed_workflows_remove_issue
//packages/envoy/internal/dispatch/pmdoc:pmdoc_bench_test
//packages/envoy/internal/dispatch/pmdoc:pmdoc_counted_test
//packages/envoy/internal/dispatch/pmdoc:pmdoc_tables_noinline_test
//packages/envoy/internal/dispatch/pmdoc:pmdoc_test
//packages/envoy/internal/dispatch/pmdoc:pmdoc_web_fixture_test
//packages/envoy/internal/dispatch/prclose:prclose_test
//packages/envoy/internal/dispatch/prioritystore:prioritystore_test
//packages/envoy/internal/dispatch/processes:processes_test
//packages/envoy/internal/dispatch/redeliver:redeliver_test
//packages/envoy/internal/dispatch/refs:refs_measurements_test
//packages/envoy/internal/dispatch/refs:refs_test
//packages/envoy/internal/dispatch/rerank:rerank_test
//packages/envoy/internal/dispatch/reviewer:reviewer_test
//packages/envoy/internal/dispatch/routes:routes_test
//packages/envoy/internal/dispatch/sessionanswers:sessionanswers_measurements_test
//packages/envoy/internal/dispatch/sessionanswers:sessionanswers_test
//packages/envoy/internal/dispatch/specform:specform_counted_test
//packages/envoy/internal/dispatch/specform:specform_test
//packages/envoy/internal/dispatch/specresults:specresults_test
//packages/envoy/internal/dispatch/startup:startup_test
//packages/envoy/internal/dispatch/store/dpopreplay:dpopreplay_test
//packages/envoy/internal/dispatch/store/peoplestore:peoplestore_test
//packages/envoy/internal/dispatch/store/projectowners:projectowners_test
//packages/envoy/internal/dispatch/store/storetest:storetest_test
//packages/envoy/internal/dispatch/store:store_measurements_test
//packages/envoy/internal/dispatch/store:store_test
//packages/envoy/internal/dispatch/store:store_test_shard_2
//packages/envoy/internal/dispatch/store:store_test_shard_3
//packages/envoy/internal/dispatch/store:store_test_shard_4
//packages/envoy/internal/dispatch/store:store_test_shard_5
//packages/envoy/internal/dispatch/store:store_test_shard_6
//packages/envoy/internal/dispatch/store:store_test_shards_test
//packages/envoy/internal/dispatch/tables:tables_repository_test
//packages/envoy/internal/dispatch/telemetry/telemetrytest:telemetrytest_test
//packages/envoy/internal/dispatch/telemetry:telemetry_containers_1_test
//packages/envoy/internal/dispatch/telemetry:telemetry_containers_2_test
//packages/envoy/internal/dispatch/telemetry:telemetry_containers_3_test
//packages/envoy/internal/dispatch/telemetry:telemetry_containers_49_test
//packages/envoy/internal/dispatch/telemetry:telemetry_containers_4_test
//packages/envoy/internal/dispatch/telemetry:telemetry_containers_50_test
//packages/envoy/internal/dispatch/telemetry:telemetry_containers_5_test
//packages/envoy/internal/dispatch/telemetry:telemetry_containers_6_test
//packages/envoy/internal/dispatch/telemetry:telemetry_containers_7_test
//packages/envoy/internal/dispatch/telemetry:telemetry_containers_8_test
//packages/envoy/internal/dispatch/telemetry:telemetry_containers_9_test
//packages/envoy/internal/dispatch/telemetry:telemetry_containers_acceptance_edges_test
//packages/envoy/internal/dispatch/telemetry:telemetry_containers_issue_prs_test
//packages/envoy/internal/dispatch/telemetry:telemetry_containers_no_loss_controls_test
//packages/envoy/internal/dispatch/telemetry:telemetry_containers_no_loss_test
//packages/envoy/internal/dispatch/telemetry:telemetry_containers_one_record_test
//packages/envoy/internal/dispatch/telemetry:telemetry_containers_prerequisite_edges_test
//packages/envoy/internal/dispatch/telemetry:telemetry_containers_project_deploys_test
//packages/envoy/internal/dispatch/telemetry:telemetry_containers_timeline_refresh_test
//packages/envoy/internal/dispatch/telemetry:telemetry_containers_timeline_volume_test
//packages/envoy/internal/dispatch/telemetry:telemetry_containers_two_replicas_test
//packages/envoy/internal/dispatch/telemetry:telemetry_containers_versions_blockers_test
//packages/envoy/internal/dispatch/telemetry:telemetry_test
//packages/envoy/internal/dispatch/texttreefill:texttreefill_test
//packages/envoy/internal/dispatch/texttrees:texttrees_test
//packages/envoy/internal/dispatch/textversions:textversions_alone_test
//packages/envoy/internal/dispatch/textversions:textversions_test
//packages/envoy/internal/dispatch/versions:versions_test
//packages/envoy/internal/dispatch/workflowstore:workflowstore_test
//packages/envoy/internal/dispatch/xidwindowtest:xidwindowtest_alone_test
//packages/envoy/internal/dispatch/xidwindowtest:xidwindowtest_host_test
//packages/envoy/internal/dispatch/xidwindowtest:xidwindowtest_test
//packages/envoy/internal/integration:integration_test
//packages/envoy/internal/pglisten:pglisten_alone_test
//packages/envoy/internal/pglisten:pglisten_test
//packages/envoy/internal/textcheck:textcheck_go_list_test
//packages/envoy/internal/textcheck:textcheck_test
//packages/envoy/loadtest/browsertype:browsertype_test
//packages/envoy/loadtest:loadtest_test
//packages/envoy/scripts:forced_order_intake_test
//packages/envoy/scripts:forced_order_linked_test
//packages/envoy/scripts:forced_order_v2_10_29_test
//packages/envoy/testwait:testwait_test
//packages/envoy:code_rules_vet
//packages/envoy:go_vet_cipher_no_github
//packages/envoy:go_vet_cipher_no_google
//packages/envoy:go_vet_cipher_no_kubernetes
//packages/envoy:go_vet_linux
//packages/envoy:go_vet_modellive_agentloop
//packages/envoy:go_vet_moto_cipher
//packages/pi-legion:bun_test
//packages/pi-legion:bun_test_controller_p0
//packages/pi-legion:bun_test_replay
//scripts:stage1_skeleton_test
//tools/bazelci/cmd/ci-test-results:ci-test-results_test
```

</details>

<details>
<summary>The 80 replay labels that lost their model.go path</summary>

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
