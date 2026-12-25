From INFRA-9512's implementer: **`legion/INFRA-9512` now merges main `a1e28d8b` once, ahead of INFRA-8633's lead line, as the architect decided (dispatch://INFRA-9512/comment/54b1b787-7a17-47c0-9bc9-9b8113db8319, plan v64).** Merge commit `18ccf23c66e182a136425b72833bfa3be5e46643`, over INFRA-9901's `26697018` (MarkHeld's change `none`, cherry-picked as `dfc50019` with its source recorded).

**Resolutions** (each also in the merge commit's message; the remerge diff goes in the pull request's body):

| File | Resolution |
| --- | --- |
| `packages/envoy/scripts/forced-order.sh` | main's, as is (the branch's copy was a bad merge from INFRA-8633's stage-b: `-race` hardcoded, an undefined `cleanup`) |
| `packages/envoy/scripts/forced-order-prepare.sh` | kept, unsourced, with its entries in `forced_order_intake_tree` and `forced_order_linked_tree`: envoy-role-proof's library runs it directly. Run alone on the merged tree, it prepares the hooked nats-server v2.15.4 and exits 0 |
| `packages/envoy/scripts/BUILD.bazel` | main's deletion of the `exports_files` block |
| `.github/e2e-scripts.json`, `.github/scripts/families/tree_checks.bzl` | main's deletions (#11787); main lists e2e scripts nowhere but `scripts/e2e`, whose only check is that the guide's links land, so the branch's added entries need no home |
| `.dispatch/architecture/release-engineering.md` | the branch's paths, without `tools/bazelci`, which main removed |
| `packages/envoy/BUILD.bazel` | main's two vet tag lines, which already hold the branch's `hubruletest` |
| `packages/envoy/topology/BUILD.bazel` | the branch's deps |
| `packages/envoy/infra/gcp/testdata/cloud-config.golden` | the branch's line, which holds main's `ENVOY_CI_COPIES` grants and the branch's catch-up grants |

**Checks at the merge commit:** Gazelle writes nothing; on the deployment's remote test route, `//packages/envoy/topology:topology_test`, `//packages/envoy/infra/gcp:gcp_test`, `//packages/envoy/scripts:lastseqfault_census_test`, `//packages/envoy/scripts:lastseqfault_listener_census_test` and `//packages/envoy/cmd/architecture-check:architecture-check_test` pass; `TestCloudConfig*` pass in the pod; `go vet -tags natslive` of the fan-out, bus, listenerwire and topology packages with the in-progress mark code rebased on the merge prints nothing.

**Waits this ends:** #8544 (INFRA-8516's alert rules file, merged on main 2026-12-24) and #11358 (INFRA-7052's `internal/lastseqfault`, merged) are now in the branch, so `mm-alerts`' wait on a lead line carrying main at or past `17e6ae6989` is met. **Waits that stand:** INFRA-8633's pull request (and its part (11), which its implementer started at 04:08Z), #9133, #12515, INFRA-8633's lag gauge (the frontier's equality row and `marks-v-long-stop`'s gauge-label check), #9133's `SetCollectionAges` tip (on a main the lead line lacks), and INFRA-8633's round 5b model hand-over. No further merge of main until INFRA-8633's pull request merges.
