# The rebuild boundary and the stored rebuild decision

CORRECTED (the architect, Envoy 2026-12-24T17:42Z): no 16-link cap and no stop. A later restore read before the boundary is passed replaces the rebuild; the record holds one rebuild with at most 3 recovery ids (one per chain) and its owed gaps; any next owner, after a restart or a takeover, keeps the boundary; a held session gets no rebuild_complete before its release (SessionHold's side); a registration whose record a notifications restore lost gets stream_replaced and no registration marker. Items 5 and 6 below are replaced by this; see the parent's message of 17:4xZ.

Workspace: /legion/scratch/tmp/ws-rs (jj workspace `rs`). Build on your own pushed head 0a5f5b55 (parts (4), (1), (5)), with a new change on top.
Read /legion/scratch/tmp/impl8633s.xL862g/stageb/context.md whole first. Its rules bind you: the comment rule, no time.Sleep, tests well inside 60 s, the report form. The pod has 2 CPUs: run one Go command at a time, under the lock, and use remote-go-test.sh for any batch. Push in the background, without `--allow-new` (jj 0.46 refuses it).

## The defect (the architect, Envoy 2026-12-24T17:32Z; spec v98 in review)

At e0f6bc98, `store/recovery.go` `recoverFrom` sets `rec.Through` to the mapped checkpoint position or the reached source (recovery.go:278-284), not to ENVOY_NOTIFICATIONS' last sequence, which is what its own comment says. As a result:
- a registration committed under the old mailbox identity above the owner's position gets its marker after rebuild_complete;
- a context first registered there gets no rebuild_complete at all.

The rebuild's other decisions are not stored either. These include which gaps it owes and where, and which recovery ids its rebuild_complete covers. They come from the checkpoint as it was at recovery, which the first commit after the rebuild overwrites (partition.go:923), from the live retention floor, and from `reached`, which is held in memory. So an owner that restarts mid-rebuild decides differently.

## The fix, as decided (the architect, Envoy 2026-12-24T17:34:45Z)

1. **Through** is ENVOY_NOTIFICATIONS' last sequence. It is read at the stream's leader when the recovery is read after the restore, and it is never lower than After.
2. **Copy order.** The owner copies every source up to Through in source order, rebuilt or new. Only then does it store rebuild_complete into each mailbox registered at Through.
3. **The stored decision.** It is one optional object in `FanoutCheckpoint`, the open rebuild, and holds:
   - ENVOY_NOTIFICATIONS' identity;
   - After;
   - Through;
   - the recovery ids whose rebuild_complete it owes;
   - each owed gap's kind, gap stream id and first sequence.

   It is stored before the rebuild's first marker write, in the same atomic batch as the positions it bounds. Every commit keeps it until the rebuild has passed Through and no stored hold position of the partition lies at or below Through. Then it is dropped, and recovery_id and restored_through are kept as today. An owner that starts again before passing Through reads it and keeps the same boundary and the same owed markers. It never decides them again from its present checkpoint.
4. **Contract.** The field goes in `packages/contracts/src/envoy-fanout.ts`, then run `bun run gen:go`, giving `listenerwire/fanout_generated.go`. The codec stays at version 2: the field is optional, and an older release keeps it through Unknown. Add round-trip vectors to `listenerwire/testdata/fanout/FanoutCheckpoint.json`: valid rows, and refused rows for a malformed open rebuild, such as Through below After, an empty identity, an unknown gap kind or 17 links.
5. **Cap: N = 16 restore links.** A recovery whose path passes 16 links stops its owner through the existing stop path and its alert. It never stores a truncated decision. Add a test at 16 links and at 17 links, and a control that stores the decision truncated.
6. **Size.** Derive the new `FanoutCheckpointMaxBytes` from the codec at 16 links and 3 gaps, and add a vector at that maximum. `TestTheLargestFanout...EncodesWithinItsStatedBytes` (or its checkpoint row) must hold it. The fan-out state's max value size follows from the largest value. If the checkpoint becomes the largest, say so. Report the number as soon as you have it: the architect gives it to INFRA-7052 for the checkpoint's capacity term. Change no file under `topology/` except through the constant it already reads.
7. **Fragment.** Update the changelog fragment that says sources past the boundary are copied after rebuild_complete.

## Tests and controls (fanout-v-engine's restore case)

Write the tests first, and see each one fail on today's code.
- An owner that lags behind the stream's tail when the restore comes.
- A registration committed under the old mailbox identity above the checkpoint, before the restore. Its marker must come before rebuild_complete.
- A context first registered above the checkpoint and at or below Through. It must get rebuild_complete.
- A restart between the rebuild's checkpoint and Through. The second owner keeps the same Through and the same owed markers, and each marker is stored once, in source order.
- The 16-link and 17-link rows above.

Controls. Each one is a patch under `internal/fanout/controls/` that must fail its test by its own command:
- rebuild_complete placed at the checkpoint;
- rebuild_complete placed at the reached source;
- the boundary kept in memory only, not stored;
- a context first registered below the boundary left out;
- the decision stored truncated.

## Out of scope

Leave the held-session markers alone. The release from a hold writes the stored markers when its replay passes After and Through, and SessionHold builds that on your record next. Do not touch `scan/hold.go`'s owes. Your record and its accessor are the interface SessionHold reads, so name the type, its fields and the accessor in your report.

## Before the new work

Your rebuilt parts (4), (1), (5) are unverified on the new base. First run vet on the packages you touched, scan first, then the green batch (`/legion/scratch/tmp/rs-checks.sh`), in one remote run if staging works, else locally under the lock, one package at a time. Then do the new work. Then run the adapter red run and all your controls once, at the end, over both rounds, with each control by its own command. `drop-registration-marker` runs replay tests: run it too.

## Report

Each command with its outcome, each new test's measured time, every path changed, the record's type, fields and accessor, the new FanoutCheckpointMaxBytes and its derivation, and the pushed branch.
