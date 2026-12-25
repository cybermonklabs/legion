# The recipient cursor and the nonce limit (spec v101)

Spec v101 and Verification V75 carry this rule. They wait for INFRA-7180's approval, and no head is accepted on it until then. The architect said at Envoy 2026-12-24T22:07Z that you may build it now.
Read the rule in v101 itself: /legion/scratch/tmp/impl8633s.xL862g/stageb/spec-v101.md, line 176 (R5) and line 234 (Design, "The cursor and the nonce limit"). Read also line 253, the storage terms. Where this brief and v101 differ, v101 wins: tell the parent.


v102 (pending) makes the open rebuild's progress cursor-level: `progress`, `progress_phase` and `progress_mailbox_hash`, together, in hash order within the source. A successor resumes after that point, and the rebuild's keys settle at it. Until this work, ResolverRest's commit writes no progress at all, because the group refuses a progress with no phase and no hash. That commit drops one assertion, `Progress == s2` in TestACommitDuringARebuildInPlaceKeepsTheRestoreOwed. Restore it at cursor level: (source, phase, hash).
Nothing here starts on the rebuild cursor until the parent sends v102's number.

**The gate (the architect, Envoy 22:32Z).** The CopyWriter creates no new nonce key while any recorded nonce's write is unconfirmed. So every queue that meets a foreign duplicate waits as the head does: the head's queue, and each held session's drain (scan/hold.go storeDrain), which store through the same p.cw. That keeps one unconfirmed nonce write per partition.
- Today a refused store returns nil with o.refusal set (scan/partition.go:1730-1754). The loops skip only that refused owed write, so another queue can create a second nonce key while the first is unconfirmed.
- A queue waiting on the gate must not block other queues' writes that need no nonce.
- The wait ends when the unconfirmed write confirms on its retry.
- Test: a drain and the head each meet a foreign duplicate while one publish answer is lost. The second queue waits until the first nonce write confirms, and live unconfirmed nonce writes never pass 1. Control: a build without the gate, which holds two.
- The FanoutNonce `writer` field (head, backfill, rebuild or drain, with the drain's context) is in ResolverRest's contract-only commit. This work writes it, and the purge settles each key at its writer's recorded point.
The parent names the base when it starts you. The base is ResolverRest's tested head, which holds:
- the contract fields: on FanoutCheckpoint, the cursor `cursor_stream_id`, `cursor_seq`, `cursor_phase` and `cursor_mailbox_hash`, plus `backfill_through`, `retention_first_seq` and `start_wait_since`; on FanoutNonce, `source_stream_id`, `source_seq`, `phase` and `mailbox_hash` (commit 28df2327);
- the open rebuild's progress field;
- Fix 2: each nonce key records the source that owns its write (store/nonce.go, copy.go, backfill.go and recovery.go, as on stage-b at afdc3e2f).
This work makes those fields behave. Add no contract field without asking the parent.

Read /legion/scratch/tmp/impl8633s.xL862g/stageb/context.md whole first. Its rules bind you: the comment rule, no time.Sleep, tests well inside 60 s, the build lock, the shared sessions database rule, and the report form. The pod has 2 CPUs.

## Why

INFRA-7052 needs a number for the nonce term. Today one source can create Batch × C keys, and a backfill or a rebuild can create many more. A takeover also redoes a source's writes from the start. A cursor on the head's own writes makes each recipient its own unit. The rule then bounds a partition's live nonce keys at 2 × Batch, plus one for each takeover in a chain that ends between creating a key and committing a cursor past it.

## The rule, in v101's terms

1. **Order.**
   - A source's mailbox writes go in ascending order of the mailbox hash, the SHA-256 of the mailbox subject. That covers copies, withheld markers, and the writes of each marker phase: the gaps, stream_replaced with its live-head list, rebuild_complete, and the live retention gap.
   - Each context gets at most one write per source, so the order is total.
   - Every marker list today is sorted by ContextKey (recovery.go:571-574, 727-731) or by subject (headMailboxes, recovery.go:621). Each moves to hash order. The line numbers are from stage-b: find them again at your base.
2. **The cursor.**
   - The checkpoint records the head source, its phase and the last confirmed mailbox hash. commitProgress writes the cursor beside the checkpoint while the source is the head, and counts a cursor change as a change. Today it returns early when nothing it compares has changed (scan/partition.go:908-911).
   - A backfill records `backfill_through`, its own progress point.
   - An open rebuild uses its progress field.
   - A live retention gap records `retention_first_seq`, the first sequence its marker names. routed.go:127-130 names p.seen+1, which a successor would not see again.
   - The cursor holds only under the ENVOY_MAILBOXES identity the checkpoint names.
3. **The successor.**
   - In the cursor's head source and phase, a new owner skips every mailbox whose hash is at or below the committed cursor, and keeps the earlier owner's decision there, also where its own recipient read differs.
   - A nonce key above the committed cursor binds its write: a new owner stores that write again under that nonce, whatever its own read says.
4. **Nonce keys.**
   - A key's record names its owning source, its phase and its mailbox hash.
   - A key at or below a committed cursor is purgeable.
   - For a backfill's or an open rebuild's write, that cursor is the point the checkpoint records for that backfill or rebuild. Their keys count toward the same limit, and the head waits on them as on others. This replaces Fix 2's interim owners: for a backfill, the registration; for a rebuild, max(Through, boundary)+1.
5. **The wait and the purge.**
   - A copy under a nonce is stored and confirmed before the head creates its next nonce key. Today's code already holds this (copy.go:386-406, 437).
   - The head waits to create a nonce key only while the partition holds at least Batch live keys and at least one of them is purgeable. A key above the confirmed cursor never makes the head wait.
   - The wait commits the cursor at once, also with no other progress pending. Fix 1: today commitLocked returns before purging when nothing is pending (owner.go:412-414). The purge follows the commit.
   - The wait is recordNonce answering "no room" after its reuse check (nonce.go:111-114). Partition.store turns that into a refusal with retryAt (partition.go:1708-1716). A new commitDue case (room short, purgeable keys present) commits the cursor at once through CommitIfFull (routed.go:184-189).
   - A purge starts only once 1 s has passed since the previous purge's last marker was stored. There is no cap on one purge's size: one purge removes at most the partition's live keys.
6. **Sizes.** They are settled at 28df2327: 4,344 B for the checkpoint, 299 B for the nonce, and 91 B for the longest nonce subject. Report any test that changes them. Update topology's nonce term and purge-marker term to v101's storage terms (line 253): 2 × Batch live keys plus the margin of Batch takeovers, and two purges' markers, each at most the partition's live keys.

## Tests, written first and failing

- A takeover in the middle of a source stores each recipient once. Cover copies, a withheld marker, and each marker phase.
- A successor keeps the predecessor's decisions at or below the cursor, even where its own visibility read would now decide otherwise.
- A key above the cursor binds its write: a successor whose read differs stores that write again under the same nonce.
- More than Batch foreign duplicates across several sources settle, with no deadlock and with live keys at most 2 × Batch throughout. Count the keys at the leader.
- A backfill with more than Batch foreign duplicates, and a rebuild with more than Batch, each with live keys at most 2 × Batch throughout. The architect asked for these.
- A backfill taken over in the middle resumes after `backfill_through`.
- A live retention gap taken over keeps its first sequence and its marker id.
- The purge spacing: no purge starts within 1 s of the previous purge's last marker.
- TestThreeHundredForeignDuplicatesOfOneSourceSettleAcrossATakeover (ids_live_test.go:832-841) expects at most 2 × Batch live keys.

## Controls

Each must fail its test by its own command:
- a build that orders by ContextKey;
- one with no forced commit;
- one that purges above the cursor;
- one that resumes a backfill from its start;
- one that names the retention gap from the checkpoint;
- one that settles backfill keys only when the registration settles;
- one that settles rebuild keys only at the rebuild's end;
- one that starts a purge without the 1 s spacing.

## Report

Report each command with its outcome, each test's measured time, the red runs, every path you changed, any size that moved, and your wip commit ids (`jj commit -m 'wip(Cursor): <step>' <paths>`). Do not push.
