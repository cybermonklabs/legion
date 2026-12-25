# Brief: verify the joined part (2) and mm-apply chain (INFRA-9512)

Read `/legion/scratch/tmp/impl9512/brief-common.md` for rules (comments, controls form, pod limits, the 25 s rule, report). You work in the main workspace `/legion/workspaces/cybermonklabs/legion/infra-9512`; no commits, no jj/git writes, no Bazel (your caller runs Gazelle at the same time, which only writes BUILD.bazel files).

The tree now joins two chains that were built apart: INFRA-8633's part (2) (`scan/hold.go`, `scan/partition.go`, `scan/routed.go`, `service/hooks.go`; report `report-mm-pending.md`) and INFRA-9512's mark step (`scan/marks_*.go`; reports `report-mm-apply.md`, `-2`, `-3`, `-4`). Your caller resolved their conflicts:
- `scan/scan.go`: both chains' `Config` fields kept (`HoldHooks`, `RetireEnd`, `BatchBoundReached`, and `Marks`).
- `scan/partition.go`: both `p.dropJoined(through)` and `p.marks.pruneCopies(through)` kept.
- `scan/routed.go`: `CheckAbsence` now calls `dispatchAbsence` (`scan/marks_absence.go`), and part (2)'s hold of a pending session's absence requests moved into `dispatchAbsence`'s absence branch (`if _, pending := p.pending[w.Session]; pending { requeue }`).
- `controls/successor-from-durable.patch` is the mark step's re-cut.

Yours:
1. Three controls no longer apply: `pending-absence-retires` and `pending-stored` (part (2)'s; they patched code that moved to `dispatchAbsence`) and `mm-vmail-stop-delivery` (the mark step's, on `partition.go`). Re-cut each so it applies and breaks the same behaviour, and prove each fails the test its header names (service tests with `-tags natslive`), then reverse it. Prove them in a scratch copy of the tree (`cp -a` under `mktemp -d`) so you never leave a control applied in the shared tree.
2. Run by name, one at a time, at most the tests that cover the joined code: the service tests `TestAPendingSessionStopsItsAbsenceRetirementsButNotItsWakesOrItsRetireHook`, `TestQueuedWritesEnterTheHoldWhenItsCauseBegins`, `TestTheHoldSurvivesARestartAndATakeover`, `TestAHookRegisteredTwiceFailsTheServicesStart`; the scan tests `TestThePartitionCopiesNothingPastAnUnstoredConfirmation`, `TestAnOwnerRequestsTheRetirementOfAContextAbsentPastTheLimit`, `TestAMarkStopsNoDelivery`, `TestTheMarkStepCallsSetPendingAndEndPending`, `TestAnAbsenceCheckReadsTheAuthorityBeforeReleasingAMarkedContext`, `TestAnInPlaceRecoveryKeepsTheMarkedSessions`, `TestARefusedAbsenceRetirementIsCheckedAgainBeforeItsRetry` if it exists, and `TestATakeoverReadsRetainedPresenceBeforeDecidingALapse`; and any other test whose file the conflicts touched. If one fails, find whether the join caused it (compare with the commit before the join: the mark step's commit was built on a tree without part (2)) and fix the joined code; report each fix.
3. Confirm every patch under `internal/fanout/controls/` applies, `go -C packages/envoy vet -tags natslive ./internal/fanout/...` and `gofmt -l` are clean.

Report path: `/legion/scratch/tmp/impl9512/report-integrate.md`, kept current.
