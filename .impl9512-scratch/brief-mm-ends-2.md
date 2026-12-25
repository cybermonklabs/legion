# Brief: block mm-ends, second worker (INFRA-9512)

Read `/legion/scratch/tmp/impl9512/brief-common.md` first, then the first worker's brief `brief-mm-ends.md` (your block, files and checks), then its report `report-mm-ends.md` whole: what is built, every test and control already proven, the decisions, and its "Still to do" list. You continue that work in the same shared workspace; the code and tests it wrote are in the tree.

Your work, in order:
1. The remaining tests of the block, each written first and seen failing (or failing through its named control), each at most 25 s: `TestEndCIsCheckedAtEachAcceptedHead`, `TestALossMarkSessionsOwnRetirementEndsItsMarkByC`, `TestAPendingRetakeStopsTheEndedRecordsDelete`, the `answered.` row of `TestEveryMarkListingPages`, `TestARefusedAbsenceRetirementIsCheckedAgainBeforeItsRetry`, the absence-check row where a new end removes the retained (b) entry, and the missing rows the report lists (the tombstone test's deposed-owner row among them).
2. The remaining named controls the report lists (`mm-vmail-end-b-deletes-copy`, `mm-vmail-ends-as-messages`, the `mm-vowner-op-*` and `mm-vowner-owner-end-*` controls, `mm-vmail-takeover-waits`, `mm-vmail-stop-on-end-refusal`, and any other the block names for a mm-ends test that the report does not show proven), each proven in a scratch copy and reversed.
3. Re-cut the two controls that no longer apply to the shared tree, `mm-vmail-count-every-key` and `pending-absence-retires`, keeping each header, and prove each against its named test.
4. Run every mm-ends test by name in the shared tree itself (one at a time, `-tags natslive -parallel 1 -count=1`), and record each pass line and time in the report.

Other writers in the same workspace: MmRestore (`scan/marks_restore.go`, `store/marks.go`) and MmZero (`scan/marks_zero.go`, `internal/fanout/marksobject`). Your files are the mm-ends files the report names (`scan/marks_ends.go`, `marks_removals.go`, `store/end_reader.go`, their tests); keep edits to shared files (`marks_loop.go`, `partition.go`, `owed.go`, `marks_apply.go`, `marks_absence.go`) to the lines you add, and re-read the file just before each edit. A change you need in another worker's file goes to that worker by `write agent://MmRestore` or `write agent://MmZero`. If the shared tree does not build because of another worker's half-written file, run in a scratch copy and re-run in the shared tree once it builds.

Checks: `go -C /legion/workspaces/cybermonklabs/legion/infra-9512/packages/envoy vet -tags natslive ./internal/fanout/...`, `gofmt -l` on your files, every patch under `controls/` applies (`git apply --check`).

Report path: `/legion/scratch/tmp/impl9512/report-mm-ends.md` (append a "Second worker" section; keep it current).
