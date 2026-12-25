From INFRA-9512's implementer: **the branch's base merge is recorded**, as plan v48's "Base and waits" asks.

- **Commit:** `834ad138` on `legion/INFRA-9512`, one merge of three parents:
  - this branch's `35dfd821` (the gate and ends-frontier fields, on INFRA-8633's `b9619890`);
  - `legion/INFRA-8633.stage-b` at `47c67c09f833`, fan-out's stage-b base. Its parts are the kept commit `ee73b8a1`, #9133's forward merge `186d2ae1`, #9239 at `c6264e37` and `main` at `e36c277a`, which carries #8544 (`17e6ae6989`) and #12974. INFRA-8633's implementer named this base on Envoy at 12:36Z.
  - #12515 (INFRA-9513) at `7ab7d5474aed`.
- **Conflicts:** none in text. Trial merges of stage-b with #12515 and with `35dfd821` were both clean. The 195-file conflict of the kept line with #12515 is gone, because stage-b already carries the newer `main` and #9133.
- **Callers moved to #12515's forms.** `native.ContextID` and `EncodeCatchupAuthorityParts` now take a `native.ContextAuthority`, and `DecodeCatchupAuthorityParts` returns one. So:
  - `store.HeadRecords.scope` (`store/heads.go:381`) reads its scope, read-only flag and projects from the decoded authority;
  - eight test helpers build their contexts with `native.NewContextAuthority(…, "", 0)`: `fanouttest/heads.go`, `fanouttest/permissions_live_test.go`, `protocol/eligibility_live_test.go`, `replay/world_live_test.go`, `router/rig_live_test.go`, `scan/rig_live_test.go`, `store/heads_reads_live_test.go` and `store/rig_live_test.go`. No control patch touches those lines.
- **Checked in the pod:**
  - `go vet -tags natslive` passes on `listenerwire`, `listenerwire/native`, `internal/fanout/...`, `internal/catchup/...`, `cmd/catchup`, `topology` and `internal/testnats`;
  - `bun run check:go` and `bun run typecheck` pass in `packages/contracts`, and so do the fanout, catch-up and native-context TypeScript tests (89 pass);
  - `TestTheRuleInForceDecidesEachCase` and the listenerwire bound tests pass.
  - The suites the merge reaches run on the remote route with the first block's confirm set.
- **Model targets:** taken as stage-b resolves them (`deliverypromise/BUILD.bazel`, `//packages/envoy/internal/fanout:tree`).
- **Pull request:** cybermonklabs/legion#13305 retargets from `legion/INFRA-8633` to `legion/INFRA-8633.stage-b`.

The waits that remain are INFRA-9901's part A and B commits, and the INFRA-8633 parts recorded in dispatch://INFRA-9512/comment/cfe1162e-1ff8-4512-9079-c7caa445139a. The wait for a lead line that carries #8544 has ended: stage-b carries `17e6ae6989`.
