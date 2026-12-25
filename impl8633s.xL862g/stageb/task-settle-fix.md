# Fix 2: a nonce key settles with the source that owns its write

Workspace: the parent names it, a jj workspace at the pushed stage-b head. Read /legion/scratch/tmp/impl8633s.xL862g/stageb/context.md whole first. Its rules bind you: the comment rule, no time.Sleep, tests well inside 60 s, the build lock, the shared sessions database rule, and the report form. The pod has 2 CPUs: run one Go command at a time under the lock. Do not push; tell the parent each wip commit id.

## The defect (the architect, Envoy 2026-12-24 19:48Z)

A nonce key's settle_seq is max(mw.source, floor). The floor is pending+1, else accepted+1 (store/nonce.go:80-84, 115). The owner purges every key whose settle_seq is at or below a committed checkpoint (owner.go:434-452; nonce.go:183-203). The source a write carries is not always the source that owns it:

- **Backfill.** A registration R, the queue head, stores its backfill copies and withheld markers (scan/partition.go:1697-1703; store/backfill.go:113). Each carries the backfilled source's old position (protocol/backfill.go:275-277, 284-286). So the key's settle_seq is max(b, accepted+1), which can be below R. The sequence:
  1. accepted = A, and a source S with A < S < R settles.
  2. R's backfill copy of an older b meets a foreign duplicate, so its key gets settle_seq ≤ S.
  3. A later write of R is refused, so R stays unsettled.
  4. CommitStep commits through p.settled = S (partition.go:1747-1751), and the purge removes b's key.
  5. After a takeover the new owner stores the copy again: raw id → foreign → a fresh nonce → a second copy of b (copy.go:390-398).
- **Rebuild in place.** Rebuilt copies carry their old sequences (recovery.go:458-470), while the in-place commits name kept.through (partition.go:561-574, 879-884), which can be above accepted+1. So a rebuilt copy's key can be purged before the rebuild ends. This is inferred, so prove or refute it with a test of its own.

## The fix

settle_seq is the owning source:
- for a backfill write, the registration's own sequence, o.src.Seq at partition.go:1697;
- for a write of a rebuild in place, above max(Through, kept.through): the rebuild's end.

Find the narrowest place to pass the owning source: the write's struct, or the call that records the nonce. Do not change what the write's Source field means for anything else, such as the digest, ids or headers. Name every reader of mw.source you checked.

## Tests (natslive, store package), written first and failing today

1. **The backfill.**
   - Setup: store sources b < s < r and run advanceTo(s-1). Plant a foreign role copy under the raw id of b's copy, as ids_live_test.go:785-786 does. Store R's backfill copy of b (Source = b), and its key is recorded.
   - Steps: advanceTo(s); then a takeover by B, as ids_live_test.go:787-830 does, stores the copy again.
   - Assert that b's nonce key is still there after advanceTo(s), and that the mailbox holds exactly one copy of b after the takeover.
2. **The rebuild in place.** A rebuilt copy meets a foreign duplicate during a rebuild in place, then a commit names kept.through, and then a takeover comes. Assert that the key is kept and the mailbox holds one copy. If you find this cannot happen, show why with file:line, and keep the test as the proof that it does not.

## Controls

Each is a patch under internal/fanout/controls/ in the established header form, and each must fail its test by its own command:
- `settle-from-write-source`: keeps today's max(source, accepted+1) for a backfill write;
- the same for the rebuild-in-place path, if test 2 shows the defect.

## Out of scope

The nonce limit L, a commitDue case, a backfill or rebuild cursor, and any change to the capacity rows. Those follow from the architect's next decision.

## Report

Each command with its outcome, each test's measured time, the red runs, every path changed, the readers of mw.source you checked, and your wip commit ids.
