# Report: block mm-docs, the architecture records (INFRA-9512)

Items 1 to 4 of `brief-mm-docs.md`. No commit, no jj or git write. Spec lines are `spec-v19.md` line numbers.

## Files changed

- `packages/envoy/ARCHITECTURE.md`
  - Parts: a new bullet, "Fan-out's marks", right after the `cmd/fanout` bullet (lines 41 to 56).
    The marks could not go inside the `cmd/fanout` bullet itself: `scripts/semantic-line-breaks.ts` rule R3 caps a list item at 50 screen rows, and the joined bullet reached 54 (`packages/envoy/ARCHITECTURE.md:35: R3: 54 screen rows`). The new bullet sits next to it, in the fan-out section.
  - Invariants: one sentence added to the pinned-connection bullet (line 230), so that bullet's reason ("A write held across a drop then ends with its connection …") covers it.
- `packages/contracts/ARCHITECTURE.md`: a new bullet (lines 18 to 21) right after "Written twice by hand", whose last item is INFRA-9901's `marks.go` of `envoy-native-marks.ts`.
- `.dispatch/architecture/*.md`: not changed (item 3 below).

## Each sentence, its spec source and the code that does it

### `packages/envoy/ARCHITECTURE.md`, "Fan-out's marks"

| # | Sentence (short form) | Spec v19 | Code |
| --- | --- | --- | --- |
| 1 | The owner marks the session while the agent is suspended, by a mark message on `notifications.envoy.mark.owner.<owner>.<sid>`; fan-out applies it in source order with the session's mail. | Summary (l.7); R1 (l.39); comp. 1 (l.105) | `native.MarkOwnerPrefix`; `scan/marks_apply.go` (the partition decides each mark source in order) |
| 2 | While the mark stands, fan-out keeps the contexts from retiring for absence and wakes the owner on `notifications.envoy.ownerwake.<owner>` while mail waits. | Summary (l.7); R2 (l.43); R3 (l.47) | `scan/marks_absence.go` (`dispatchAbsence`, `marks.ReleasedBy`); `scan/marks_wakes.go` (`storeOwedWakes`, `native.OwnerWakePrefix`) |
| 3 | Fan-out alone writes `mark.<sid>` in `envoy_session_marks`, so it reads the records by key and by listing and keeps no watch or durable on the bucket. | comp. 9's invariant list (l.190); Decision 1 (l.280: "since fan-out alone writes `mark.<sid>` and reads the records by key and by listing") | `store/marks.go` (`Marks.putRecord`, `Record`, `ListMarks`, `ReadRecordsUpTo`); no consumer or watch on `KV_envoy_session_marks` in `internal/fanout` outside tests (git grep) |
| 4 | It writes its copy into `envoy_fanout` before the record, and turns the copy into a tombstone when it deletes the record. | comp. 3 (l.115); restore bullet (l.135) | `store/marks.go` package comment and `Marks.Delete` ("its copy becomes the tombstone first") |
| 5 | It reconciles `envoy_session_marks` with those copies at each start and takeover and after a new identity of either store, so a restore of `envoy_session_marks` alone loses no applied mark or end and brings back no deleted record. | R7 (l.63); restore bullet (l.135) | `scan/marks_restore.go` (`startReconcile`, `runReconcile`); `marks.Reconcile` (`recordAlone`: under a new marks identity a record with no copy is deleted) |
| 6 | A mark extends no expiry: copies keep their 72-hour `Nats-TTL`, markers their own lifetime, the position its normal keep, since mail expires under Envoy's 72 hours and catch-up tells the session of the gap. | R2 (l.43); Problem (l.13); Non-goals, catch-up's gap (l.25); R4 (l.51) | `store/copy.go` (`CopyTTL`, the writer takes no mark input) |
| 7 | A full mark store stops no delivery: no copy and no takeover waits on a write to `envoy_session_marks` or `envoy_session_ends`. | R6 (l.59); comp. 9 list (l.190) | `scan/marks_loop.go` package comment ("one goroutine for each mark, so a write that waits never holds a copy"); reconcile in its own goroutine (`marks_restore.go`); tests `TestAFullMarksBucketStopsNoPartition`, `TestAFullBucketHoldsOnlyThePartitionsMarkWork`, `TestAPendingMarkHoldsTheCheckpointNotTheCopies` |
| 8 | A checkpoint stays below a mark's source only until the write's outcome or the batch bound passes; a full store answers at once with a refusal. | R6 (l.59); restore bullet (l.135, "the checkpoint stays below the mark's source until that outcome or … the checkpoint batch bound") | `scan/hold.go` `Partition.SetPending` / `EndPending`; `store.WriteResult` Refused |
| 9 | While the reconcile's gate is shut (as after a new identity of `envoy_session_marks` or `envoy_fanout`), it holds only the mark-dependent acts: mark and end decisions, absence retirements, deletes in the mark stores, the wakes' re-store. | R6 (l.59); restore bullet (l.135, "Until `marks-reconciled` names the current identities, the gate holds only the acts that depend on the mark state: …"); comp. 9 list (l.190) | `MarksGate.MarksOn` (`marks_loop.go`), `absenceHeld`, `wakesHeld` (`marks_restore.go`), `endsPass` returns before removals unless `On` (`marks_ends.go`) |
| 10 | Copies and checkpoints go on for every session meanwhile, since no copy depends on the mark state. | restore bullet (l.135) | the gate is read only by the mark, end, absence, wake and move-back paths (grep of `gateHeld`, `absenceHeld`, `wakesHeld`, `MarksOn`) |
| 11 | End (c) applies only while catch-up keeps the retired contexts' heads, 72 to 74 hours after the retirement. | R5 (l.55); ends bullet (l.131) | `marks.EndCDue` / `HeadLifeOf` (`marks/endc.go`), heads read at the leader (`scan/marks_heads.go`); catch-up's `collectionDeleteAge` 72 h with hourly passes; the same 72-to-74 figure is in `packages/envoy/alerts/README.md` |
| 12 | A collected, absent or undecodable head is no evidence of retirement, so a mark whose end (c) fan-out reaches later stands until its owner or an operator ends it. | R5 (l.55, "since a collected, absent or unreadable head is no evidence of retirement"); ends bullet (l.131) | `EndCDue` needs a found head with `RetiredOwn`; `Unreadable` is no `RetiredOwn`; test `TestNoEndCFromACollectedOrUndecodableHead` |
| 13 | Each hold on ends counts in fan-out's lag from the partition's ends frontier, a time at or before every source a hold defers. | R5 (l.55, "A hold on ends counts in fan-out's lag"); comp. 7 (l.161) | `marks.EndsFrontier` (`marks/frontier.go`); `holdsEnds` (`scan/marks_frontier.go`); `envoy_marks_ends_lag_seconds` (`service/marks_series.go`) |
| 14 | Under a shut gate or for a held session no end is taken while copies go on and `envoy_fanout_partition_lag_seconds` reads 0, so `envoy_marks_fanout_lag` reads both and fires once either passes 48 hours, before catch-up's keep runs out. | comp. 7 (l.168: "since under a held gate, or for a held session, fan-out takes no end while its copies go on and its lag gauge reads 0"); R5 (l.55, the 48-hour alert) | `packages/envoy/alerts/delivery.rules.yaml` rule `envoy_marks_fanout_lag` (`L(X) > … or L(E) > …`, 172800 s) |
| 15 | The frontier is kept in the checkpoint record as `ends_frontier_at`, cleared only once the partition holds nothing, so no checkpoint passes a deferred source without it, and a restart or takeover keeps it. | comp. 7 (l.161: "no commit can pass such a source without the frontier, since both are in one record"; "cleared only once the partition holds nothing"; "So a restart or takeover keeps it") | `Partition.commitProgress` (`scan/partition.go`: `checkpoint.EndsFrontierAt = frontier`); `EndsFrontier.Observe` clears where nothing holds; activation `Resume` from the read checkpoint (`marks_frontier.go`); `omitzero` on the generated field; test `TestTheEndsFrontierSurvivesARestartAndATakeover` |
| 16 | The mark core, `internal/fanout/marks`, does no input or output (no clock, store or series, no goroutine), so a checkpoint commit takes the frontier from it with no read that could fail or block the commit. | comp. 2 (l.113, "does no input or output"); comp. 9 list (l.190); comp. 7 (l.161, the hook "does no input or output and cannot fail or block the commit") | `marks/marks.go` package comment; `go list -f '{{join .Imports "\n"}}' ./internal/fanout/marks/` = `errors`, `listenerwire`, `listenerwire/native`, `slices`, `strconv`, `time`; `Partition.observeAtCommit` → `frontierFromMemory` |

### `packages/envoy/ARCHITECTURE.md`, the pinned-connection invariant

| Sentence | Spec v19 | Code |
| --- | --- | --- |
| Every write fan-out makes to `envoy_session_marks` goes on that pinned connection too. | comp. 3 (l.115, "It writes on the partition's pinned connection"); comp. 9 list (l.190) | `store/marks.go` (`Marks.connection` / `writeConnection` take `PinnedClient.Client()`, dialled with `bus.WithoutReconnect` in `store/dial.go`); `scan/marks_zero.go` `putMarksKey` uses `cfg.Pinned.Client()` |

### `packages/contracts/ARCHITECTURE.md`

| Sentence | Spec v19 | Code |
| --- | --- | --- |
| Fan-out's records are written in `src/envoy-fanout.ts` as field tables with their TypeScript codec; `scripts/gen-go.ts` writes the tables into `listenerwire/fanout_generated.go`, which the Go codec `listenerwire/fanout.go` reads; both run the vectors under `listenerwire/testdata/fanout/`. | comp. 7 (l.161, "added to the contract type in `packages/contracts/src/envoy-fanout.ts` and generated, never edited by hand") | `scripts/gen-go.ts` l.268 and l.2272; `listenerwire/fanout.go` package comment; `src/envoy-fanout.test.ts` l.34 reads the vectors |
| `FanoutCheckpoint` carries an optional `ends_frontier_at`, the time from which a partition's lag on ends counts, left out while the partition holds nothing. | comp. 7 (l.161); crossings row (l.210) | `FANOUT_SHAPES.FanoutCheckpoint` field `ends_frontier_at` (`optional: true`); generated `EndsFrontierAt time.Time \`json:"ends_frontier_at,omitzero"\`` |
| A reader keeps each field it does not know and writes it back, so a release that does not know `ends_frontier_at` keeps it when it rewrites a checkpoint. | comp. 7 (l.161, "A release that does not know the field keeps it"); crossings row (l.211) | the compatibility rule in `src/envoy-fanout.ts`'s module comment; `store/owner.go` l.289 `checkpoint.Unknown = o.unknown` |
| `FANOUT_CHECKPOINT_CODEC_VERSION` is 3, the first version with `ends_frontier_at`; each change raises it by one; nothing reads it at run time and no encoded record carries it. | comp. 7 (l.161, "the contract's rule raises the codec's version to 3, which nothing reads at run time and no encoded record carries") | `src/envoy-fanout.ts` l.181-187; generated `FanoutCheckpointCodecVersion = 3`; its only other reference is `listenerwire/fanout_live_test.go` l.314 |

## Item 3: component notes

Every new package lies under a note's `paths`, so no note changes:

- `packages/envoy/internal/fanout/marks`, `marksobject`, `turnon`, `markcheck`: under `.dispatch/architecture/envoy.md`, `paths: [packages/envoy]`.
- `packages/envoy/modelreplay/markprotocol` (block mm-models' path; not in the tree yet): under `envoy.md`'s `packages/envoy`.
- `packages/envoy/infra/fanoutcmd`: under `envoy-infra.md`, `paths: [packages/envoy/infra]` (and `envoy.md`'s).

No note's front matter changed, so `go run ./cmd/architecture-check` was not needed and not run.

## Checks

Both run from the repository root on the final edits.

`bun scripts/semantic-line-breaks.ts packages/envoy/ARCHITECTURE.md packages/contracts/ARCHITECTURE.md`:

```
(no output)
exit=0
```

Before the split into its own bullet, the same command printed `packages/envoy/ARCHITECTURE.md:35: R3: 54 screen rows: - \`cmd/fanout\` with …` and exited 1.

`bun test scripts/semantic-line-breaks.guides.test.ts`:

```
bun test v1.4.4 (38afee6c8)

 6 pass
 0 fail
 17 expect() calls
Ran 6 tests across 1 file. [71.66s]
```

The pod had no root `node_modules`, so the first run failed with `Cannot find package 'mdast-util-from-markdown'`. I ran `bun install --frozen-lockfile` at the root, which `PARSER_MISSING` in `scripts/semantic-line-breaks.ts` asks for (1,121 packages, 158 s; `bun.lock` and `package.json` unchanged; its postinstall writes only gitignored files under `packages/contracts`). The installed `node_modules` stays in the tree, gitignored.

Use with a wrong input: a scratch copy of `packages/envoy/ARCHITECTURE.md` with the added lines 42 and 43 joined into one line made the checker refuse it, `…/ARCHITECTURE.md:42: R1: …oy.ownerwake.<owner>\`, while mail waits. Fan-out alone writes the session's reco…`, exit 1. The scratch directory is deleted.

CI: not read (the assignment needs no CI status).

## What I could not do, departures, doubts

- Departure from "inside the existing fan-out section": the marks are a bullet of their own beside the `cmd/fanout` bullet, because R3 refuses the joined bullet (54 screen rows of 50).
- I kept the spec's issue keys and series owners out of the text (the repository's rule: no Dispatch issue in a document outside `docs/plans/`).
- The contracts bullet also states where fan-out's records live. `packages/contracts/ARCHITECTURE.md` did not mention `src/envoy-fanout.ts` before, so `ends_frontier_at` had no context without it.
- Seen, not changed (outside my scope): `.dispatch/architecture/contracts.md`'s `paths` and the "Component notes" line of `packages/contracts/ARCHITECTURE.md` do not name `listenerwire/fanout_generated.go` or `listenerwire/testdata/fanout`, which `envoy.md` covers through `packages/envoy`; this predates INFRA-9512. The generated `FanoutCheckpointCodecVersion` comment says `fanoutread.CopiedThrough` reads it, but no `fanoutread` package is in this tree; the spec's "nothing reads it at run time" is what the tree shows.

## Where to resume

Nothing is left in items 1 to 4. Both checks pass on the final text.

- If a reviewer wants the marks inside the `cmd/fanout` bullet itself, R3 refuses it (54 of 50 screen rows), so a sentence of that bullet would have to move elsewhere first.
- If another worker changes the mark code after this, read the "Code" column above against it. The sentences most tied to details are 9 (which acts the gate holds), 11 (the 72-to-74-hour keep) and 16 (the mark core's imports).
- The pull request body, the changelog fragments and `packages/envoy/infra/README.md` are not part of this share.
