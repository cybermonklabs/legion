# Common brief for INFRA-9512 workers (read first)

You build one block of INFRA-9512's plan (cybermonklabs/legion): fan-out keeps a suspended agent's session marked so Envoy keeps its mail until it wakes (R18). The plan, spec and checks are long; you get only what your block needs.

## Workspace and writes
- Workspace: `/legion/workspaces/cybermonklabs/legion/infra-9512` (a jj workspace). Edit files in place. Do NOT commit, describe, push, rebase, or run any `jj`/`git` write: your caller commits. Another worker may edit other paths in the same tree at the same time; touch only your writable paths.
- Use absolute paths or `go -C`/`(cd … && …)`: the shell's cwd may be another role's.
- Scratch goes under `$TMPDIR` (`mktemp -d`); delete only what you made.

## Sources (read the ones your brief names)
- Your block: `/legion/scratch/tmp/impl9512/blocks/<block>.md` (verbatim plan text, plan v60). It is your requirements, with exact names, values, tests and controls.
- Plan sections that bind every block: `blocks/_global-constraints.md`, `blocks/_decisions.md`, `blocks/_how-confirm.md` (pod commands, tags, controls form, Bazel budget).
- Check rows: `blocks/rows-header.md` (the table header) and `blocks/rows-<block>.md` (rows that name your block).
- Spec v19: `/legion/scratch/tmp/impl9512/spec-v19.md`; copy rules v7: `copy-rules-v7.md`; Verification v17: `verification-v17.md`. Read sections, not whole files. Your block cites spec v17, copy rules v6 and Verification v15; where v19, v7 or v17 differ, the newer text is the requirement (approved by INFRA-7180 in the person's place). v17/v6/v15 are at `spec.md`, `copy-rules.md`, `verification.md` if you need to compare.
- Guides: `AGENTS.md` (root), `packages/envoy/AGENTS.md`, `packages/envoy/ARCHITECTURE.md`, `docs/testing.md`, and `docs/testing/a-test-in-a-package-whose-tests-run-beside-each-other.md`.
- Skills: `skill://test-driven-development` (write each failing test first and watch it fail), `skill://systematic-debugging` when stuck.

## What is already in the tree
- INFRA-8633's fan-out (`packages/envoy/internal/fanout/...`, `cmd/fanout`), at its stage-b head, and #12515's `native.ContextAuthority` (`NewContextAuthority`, `Scope()`, `ReadOnly()`, `Projects()`, `Owner()`, `BindingGeneration()`).
- INFRA-9901's parts A and B (cherry-picked, through its commit 7a0aa11d): the mark records in `packages/envoy/listenerwire/native/marks.go` and `marks_generated.go` (Go) and `packages/contracts/src/envoy-native-marks.ts` (TypeScript), vectors in `packages/contracts/fixtures/envoy-native/marks.json`; header rules in `packages/envoy/listenerwire/stored_header_block.go`; mark-store sizing in `packages/envoy/topology/fixed_infra-9512.go`. The plan's names for these types may differ in detail: read the real declarations and use them. Each tombstone (`native.MarkTombstone`) carries `Case` (a, b, c or m), and `native.MarkCopyMaxBytes` (V) is 7,442. If a record lacks something your block needs, stop and report it; do not edit INFRA-9901's files.
- `envoy_fanout`'s mark rows in `topology.FanoutPersistedKinds()` (block mm-topology).
- The owner key's `gate` (`listenerwire.FanoutGate`) and the checkpoint's `ends_frontier_at` (`listenerwire.FanoutCheckpoint.EndsFrontierAt`).
- The mark core (block mm-rules) in `packages/envoy/internal/fanout/marks/`: `ApplyMark`, `ApplyEnd`, `Reconcile`, `UnionHeldChange`, the lane ids, `Visibility`, `EndCDue`, `ReleasedBy`, `AbsenceFrom`, with their sealed sums. Read its exported declarations and use them; do not edit them. Its report is `/legion/scratch/tmp/impl9512/report-mm-rules-2.md`.
- The rig's stand-ins (block mm-rig) in `packages/envoy/internal/fanout/fanouttest/` and `internal/nativeaccounts/`: every rig has the CLIENTS, ENDTOOL and owner accounts and an auth callout; `SnapshotBucket` returns `BucketSnapshot`, which `RestoreBucket` takes; `testnats.Proxy.DropPublishes` drops a put so the writer sees no answer. Its report is `/legion/scratch/tmp/impl9512/report-mm-rig-2.md`. Use them; do not edit them.
- The marks store (block mm-store): `bus.Client.ListSubjects`/`ListOwnKeys` (`internal/bus/subject_listing.go`), the owner's own mark keys (`internal/fanout/store/owner_marks.go`: `WriteOwnKey`, `PurgeOwnKey`, `RecordGate`, …), and the adapter `internal/fanout/store/marks.go` (`OpenMarks`, `MarksConfig`, `MarkWriteHooks`, `WriteResult` = Stored/Refused/HeldBack/Unknown); `fanouttest/markhooks.go` and the mark write kinds in `fanouttest/writekinds.go`. Report: `report-mm-store.md`.
- The protocol core's marks (block mm-core): `ClassMark`, the mark views (`MarkView`, `SettledView`, `Standing`, `Ended`, `PendingView`), `SetMarked`, `ResumeMark`, `MarkPending`, `MarksLoaded`, `Release`, `WriteMark`, `WriteReadReleased`, `WriteMarkWake`, `Config.Marks`, copy ages and mark wakes, `PresenceEntry`. Report: `report-mm-core.md`.
- The partition loop's mark step (block mm-apply): `scan/marks_loop.go`, `marks_apply.go`, `marks_owner.go`, `marks_heads.go`, `marks_absence.go`, with the handled replay, `store.FirstWaitingCopy`, `store.StartGuard` and the reader rule. Reports: `report-mm-apply.md`, `-2`, `-3`, `-4`.
- INFRA-8633's part (2), joined in: `scan/hold.go` (`HoldSession`, `HoldPosition`, `SetPending`, `EndPending`, `Retire`), `scan.Config.RetireEnd` and `BatchBoundReached`, `service.RegisterRetireEnd` and `RegisterBatchBoundReached`. Report: `report-mm-pending.md`.
- The listener's mark families (block mm-listener). Report: `report-mm-listener.md`.
- INFRA-7052's `internal/lastseqfault` (#11358, merged on main) and INFRA-8516's alert rules file (#8544, merged), both in the tree.

## Rules
- Comments: a comment says why, and only where the code cannot show it. Never restate the code, narrate the change, record history or an incident, quote a Dispatch issue, or leave a TODO.
- Each new top-level Go test starts with `t.Parallel()` unless its package's convention or a shared resource says otherwise (see the testing doc above).
- Controls: each named control is a patch file `packages/envoy/internal/fanout/controls/<name>.patch` in the existing form (read `controls/apply-twice.patch`): a header naming the control, its check, what it breaks, the test it must fail and the exact `go -C packages/envoy test …` command, then a unified diff with `a/`/`b/` paths from the repo root. Prove each: `git apply --check`, apply, run its named test and see it fail, then `git apply -R`. Report each control's failing line.
- Pod limits (the pod's memory is shared with other agents): one `go test` process at a time, every `go test` with `-parallel 1`, run tests by name (`-run '^(A|B)$'`), never a whole large package, never two NATS tests at once; no Bazel at all (your caller runs Gazelle); no shell loops that spawn many processes.
- Test size: no new test, and no row of a table test, may take over 25 s of measured time (fan-out's targets are being split into parts that each hold at most 25 s of tests); where a case needs a longer wait, use a scaled bound or a fake clock. Report each test's measured time.
- Do not dispatch subagents.
- If your assignment needs CI status, read the assigned head's checks once. Report running checks as running. Do not wait for or poll CI. Never run `gh run watch` or `gh pr checks --watch`. Do not loop or `sleep` around a CI read. Return the result to your caller. Your caller waits for CI on Envoy events.

## Report
Write your full report to the report path your brief names: files changed, each test you wrote and its pass line, each control and its failing line, each departure from the block text with its reason, and anything you could not do. Return only a short status and the report path.

## The pod may be replaced
The pod can be replaced while you work, which loses every file that is not committed. Your caller snapshots and pushes the tree from time to time; keep your report file current as you go, not only at the end: each passing test, each written control, each decision.
