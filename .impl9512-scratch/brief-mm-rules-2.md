# Brief: finish block mm-rules (INFRA-9512), second worker

Read `/legion/scratch/tmp/impl9512/brief-common.md` first, then your block `blocks/mm-rules.md` (plan v53), `blocks/_global-constraints.md`, `blocks/_decisions.md` (decisions 1, 5, 10 and 12 bind this block), `blocks/_how-confirm.md`, `blocks/rows-header.md`, `blocks/rows-mm-rules.md`, and the first worker's report `report-mm-rules.md` (it says what is done, the design of what is left, the name mappings to INFRA-9901's types, and every control name). You continue its work in the main workspace `/legion/workspaces/cybermonklabs/legion/infra-9512`, where `packages/envoy/internal/fanout/marks/` holds its files as of its last snapshot.

## State you start from (check it against the report before you change anything)
- Done and passing at the snapshot: `ids.go` (with `ids_test.go`), `visibility.go`, `endc.go`, `release.go`, `mark.go` (`ApplyMark`, with `mark_test.go`), `records.go`, `marks.go`, `helpers_test.go`. Run them first: `go -C /legion/workspaces/cybermonklabs/legion/infra-9512/packages/envoy test -parallel 1 -count=1 ./internal/fanout/marks/`.
- `end.go` holds `ApplyEnd`'s types only; `ApplyEnd` returns nil. **`end_test.go` was lost** with the old pod: write the `ApplyEnd` tests again from the block (each named test, each row), failing first.
- The tree has moved since the snapshot:
  - `native.MarkTombstone` now has `Case`. So drop the interim `tombstoneEndCase` constant and the reflection helper `tombstoneOf`. A late mark at a tombstone of its binding at or below its N is answered ended with the tombstone's own `Case` and `N` (plan v53). Each tombstone row names a case and expects that case, and the six rows the report says were skipped now run.
  - `marks.json`'s keyless end-answer id rows now hold `binding_generation` (INFRA-9901's `5484cf51`), so `TestWakeIDsAreKeyedAndStable` checks every `lane_msg_ids` row, those two among them.
- **Open question:** what an older binding's mark is answered when no `prior_ends` entry of its binding stands, and what a binding-0 mark over a standing higher binding is answered. INFRA-9512's architect is deciding. Keep the report's current behaviour (ended (b) at its own N; stale) behind one helper each, and list each in your report as open. Your caller tells you the decision if it comes while you work.

## Left to build (all of it is the block's)
1. `ApplyEnd`: body and every test the block names (`TestApplyEndTouchesOnlyItsBinding`, `TestAnEndUnderAPendingView`, `TestAnOlderBindingsEndBAppliesBesideATake`, `TestAReplayRetiresOnlyTheSnapshot`, `TestAnEndReadsStoredHeadsSeparatelyFromForwardingStatus`, `TestANinthPriorEndDropsTheOldest`, `FuzzApplyEndIsIdempotent` with its seed corpus), with the rows the check rows assign to `mm-rules` (CR68, CR69 among them). The report's design notes for `ApplyEnd` and its owed fix in `TestAnEndUnderAPendingView` (an end (a) prunes the record's earlier (a) entry) apply.
2. `Reconcile`, `ReconcileInput`, `ReconcileAction`, `UnionHeldChange` and their tests (`TestTheReconcileDecisionTable` with every row the block and the CR rows name, `TestDecisionFourEndsARecordWithNoLiveContext`, `TestTheHeldChangeIsTheUnionOfBothChanges`).
3. `BUILD.bazel` for the package, by hand: `go_library` `marks` and a plain `go_test` `marks_test`, `size = "small"`, with `data = ["//packages/contracts:fixtures/envoy-native/marks.json"]  # keep`. Your caller runs Gazelle.
4. Every control the report lists, each a patch in `packages/envoy/internal/fanout/controls/`, proven against its named test, then reversed.
5. `go vet`, `gofmt -l`, and the whole-package run (plain tests only, no NATS).

Writable paths: `packages/envoy/internal/fanout/marks/` and new control patches. Nothing else.

Report path: `/legion/scratch/tmp/impl9512/report-mm-rules-2.md` (keep it current as you go).
