# Fan-out's copies of the mark records: the core's rules

This document holds the rules of INFRA-9512's mark core for fan-out's copies, tombstones and reconcile, and for the end reader, the answers' echo and the no-head listing's fence, that the spec's components do not state. The spec (dispatch://INFRA-9512/spec) governs where the two differ, and INFRA-8633's copy design, from its v90 on, cites this document for these rules.

## The copy and its version

- The record `mark.<sid>` and its copy `markcopy.<sid>` both carry a version: a counter that fan-out raises on every write of the record.
- The record and each copy also carry their writer's term: the owner's term of INFRA-8633's R5, the counter in the owner key's value that each owner-key acquisition raises, a takeover or a restart's activation, with `envoy_fanout`'s stream identity.
- Where a copy and its record carry the same version and differ, the write of the later term wins, and the reconcile rewrites the other. A term of `envoy_fanout`'s current identity is later than one of an earlier identity. Within one identity, the higher counter is later. So a deposed owner whose copy put passed against a restored owner key's revision before its partition was taken over cannot leave a tie that no rule settles.
- The copy's fields `prior`, `pending` and `restored`, the key that holds only `pending`, and V are spec component 1. What `restored` names is in "The repair's counts" below.

## The write order

Spec component 3 sets the order: the copy first, then the record. The two writes are these.

1. The copy, by compare-and-set on the copy's revision, in an atomic batch with the partition's owner key at the revision that the owner holds, with the version only rising. So an old partition owner still writing during a takeover cannot lower it, and its copy put after the takeover is refused. The batch is within one stream, so the copy needs no grant beyond `markcopy.<sid>`.
2. The record, by compare-and-set on the record's revision, with the version only rising. So a deposed owner's late record put cannot lower it.

Only then does fan-out act on the write: an answer, a wake, a delete (INFRA-9512's architect, dispatch://INFRA-8633/comment/a8964827-f069-47ee-b749-f717fe18b7f5).

A forward write of a missing record is a create under C7's guard, at expectation 0 (INFRA-7055's inventory).

The write-back of a refused mark (spec component 4) is a compare-and-set on the copy's revision in an atomic batch with the owner key, as the copy write is, so a deposed owner cannot make it. Where it puts an older state back, it is the one copy write that lowers a version (INFRA-8633's architect, dispatch://INFRA-8633/comment/5c1b7337-65ca-4d1a-8734-26e8762ed1e5, point 2, confirmed by INFRA-9512, dispatch://INFRA-8633/comment/fbe46eda-d3f3-4496-8fef-5a875fae2d0a). Where the write-back at the refusal itself finds `prior` absent, it removes the copy key by a key-value purge whose marker carries a one-second `Nats-TTL`, as `markheld.<sid>` is removed, since `envoy_fanout` denies `STREAM.MSG.DELETE` (INFRA-9512, dispatch://INFRA-8633/comment/3d17db6c-f01a-481c-ac9a-0d3556d94d8b, item 2). A reconcile's write-back keeps `pending` instead (spec component 4). When fan-out removes `pending` from a key that holds only `pending`, it removes that key by the same purge (dispatch://INFRA-8633/comment/55065bbc-c0d1-4205-b630-bba0c866deb8). Every other write of a partition's `markcopy.<sid>` and `markheld.<sid>` keys is fenced as the copy write is: the create of `markheld.<sid>`, and each key-value purge, of a copy key, a key that holds only `pending`, a tombstone at its keep and a settled `markheld.<sid>`, is a compare-and-set on the revision that fan-out read, at `bus.CreateIfAbsent`'s expectation for a create, in an atomic batch with the partition's owner key at the revision that the owner holds. So a deposed owner cannot purge a copy, a `pending` or a tombstone that the new owner wrote, or leave a `markheld.<sid>` that the new owner does not hold, and only the partition's owner writes the keys that spec component 3's listing of `envoy_fanout` reads without a (`last_seq`, `messages`) fence. nats-server v2.15.4 accepts a subject roll-up, which a key-value purge is, in an atomic batch as the first message of its subject (`server/jetstream_batching.go`, lines 968 to 980).

## Tombstones and their keep

- A tombstone carries the deleted record's owner, actor UID, binding generation, N and end `case` (`a`, `b`, `c` or `m`), beside the version and term that every copy carries (dispatch://INFRA-9901/comment/e54fc294-d9d0-4551-a4a0-50b00d391f31). Where fan-out keeps no end that names the case, it writes `b`, the end that a binding's deletion puts.
- It carries no `Nats-TTL`, and `envoy_fanout` has no age limit, so only fan-out removes it.
- The tombstone keep is 96 hours from the record's deletion, the same span as `EndKeyKeep`: ENVOY_NOTIFICATIONS' 72-hour age, as row 3 keeps an end key, plus the 24 hours that a writer hold of ENVOY_MAILBOXES may stand before fan-out stops. So a tombstone stands for every backup that a repair of `envoy_session_marks` alone may use, whose age the 72-hour bound counts from the hold's start (INFRA-9512, dispatch://INFRA-8633/comment/00692101-3aca-499b-84c8-3233c3b942d4, point 2).
- A tombstone that still holds `pending` when its keep ends is replaced, not removed, as spec component 4 says.
- Fan-out removes a tombstone by a key-value purge whose marker carries a `Nats-TTL` of one second, as it removes its settled nonce keys, because `envoy_fanout`'s stream denies `STREAM.MSG.DELETE` (`DenyDelete` true, which nats-server turns off in place for no stream). The marker then leaves the stream, so the subject is unlisted. A first copy written before the marker leaves still passes its guard, because `bus.CreateIfAbsent` writes over a marker at the marker's sequence (INFRA-9512, dispatch://INFRA-8633/comment/8d358e58-cbd7-4d36-83a4-9f53f171139c).
- No tombstone is removed between the start of a repair's hold and the reconcile. Fan-out can write nothing during a writer hold, and the gate (spec component 4) holds the removal of a tombstone until `marks-reconciled` names the current identities.
- Where no record exists, the apply step reads the tombstone. A late mark of that binding at or below that N is answered ended with the tombstone's case and N. A returned session's first mark, of another binding, creates its record (row 3, C7).
- A create finds the tombstone by a direct get of `markcopy.<sid>` in `envoy_fanout`. Its fence is the copy write: a compare-and-set that expects the revision that the read gave, or no message on that subject (`Nats-Expected-Last-Subject-Sequence` 0) where the read gave none. The stream's leader checks it when it applies the atomic batch (nats-server v2.15.4 checks each message's per-subject expectation in a batch). So a false absence of a standing tombstone, or an older version of the key, makes the leader refuse the batch, and fan-out reads again. The create never acts on an absent tombstone that the leader has not confirmed by accepting that write, so the read needs no `STREAM.INFO` and no R13 guard of its own. A purge marker reads as absent, and the write then expects the marker's sequence (INFRA-7055, dispatch://INFRA-8633/comment/4d189cae-70fc-41de-a9ed-0a2bc7db631d).

## The reconcile's branches

Spec component 4 says when the reconcile runs, what it holds, how it treats a copy newer than its record, and the forward writes after a new identity. These are the rest of its rules.

### The premise

A repair of `envoy_session_marks` brings back the records that the backup held, and the copy store is current. A tombstone lives 96 hours, while a repair's backup is at most 24 hours old (INFRA-7052's repair walk), so the copies show how each restored record ended. This needs the bound that INFRA-7052 holds: a repair of `KV_envoy_session_marks` alone admits only a backup whose own writer hold started less than 72 hours before the repair's hold (INFRA-7052's v108, in review: dispatch://INFRA-7052/comment/5ae98f55-52bd-4b83-8028-7027d1941d95). The time from the hold's release to the reconcile adds nothing, since no tombstone is removed in it. Where no such backup is left, the repair takes the empty path instead, an empty bucket, from which the reconcile writes every record forward from the copies (dispatch://INFRA-7053/comment/d5580dbb-7e9e-47a6-8823-2e745974e7e8, point 2).

### A key that is listed but cannot be read

- Each read of the reconcile that finds a record, a copy or a tombstone absent confirms the absence by INFRA-7052's R13 reads. A key that is listed but cannot be read answers `unavailable`, and the reconcile takes no act on that session until a later read settles it.
- Such a session holds only itself. Its owner records it in `markheld.<sid>` in `envoy_fanout`, which holds the change it is held under: which store's identity changed, both identities on each side, and, where only `envoy_fanout`'s identity changed, whether that reconcile read the session's record, found it absent or could not read it (INFRA-9512's architect, dispatch://INFRA-8633/comment/a8964827-f069-47ee-b749-f717fe18b7f5 and dispatch://INFRA-8633/comment/b37c2d16-17d8-4947-b1c5-2b032e03d12e).
- A held session does not stop the reconcile: its owner still records the gate, and row 15's hour alert names the session. So one unreadable key never keeps `marks-reconciled` unwritten.
- A later read settles a held session by the change stored with it, never by the identity records, which by then match the current identities. This covers each act that no create's guard would refuse, such as a tombstone written over a live copy where only `envoy_fanout`'s identity changed, and the delete of a record with neither a copy nor a tombstone under a change of the marks bucket alone. Where a reconcile under a further new identity finds a session's `markheld.<sid>` still standing, its owner first rewrites the stored change, by compare-and-set, to the union of the two changes: each store whose identity changed in either, with the earlier change's identities before and the current ones after; and it creates the session's `held.<sid>` at expectation 0 where that key is absent, as after a repair of `envoy_session_marks` from a backup taken before the hold; both before it records the gate. The later read settles the session by that union, so a session held under a change of `envoy_fanout` alone and then through a repair of `envoy_session_marks` is settled as after a change of both stores, which writes its live copy forward rather than tombstoning it. Where the earlier change was of `envoy_fanout` alone, its reconcile read the session's record from a current `envoy_session_marks`, and the union keeps that read: where it found no record, the later read settles the session as that change does, writing the copy back to its `prior` or a tombstone and nothing forward; where it found the record, no tombstone deletes the session's record. The union alone decides only where that reconcile could not read the record.
- An unreadable identity record, by contrast, holds the whole reconcile ("An identity record that cannot be read", below). Keys that fan-out cannot decode follow spec component 4.

### Where both the record and the copy exist

- The higher version wins.
- A copy newer than its record deletes the record where the copy is a tombstone, but not after a new identity of `envoy_fanout` alone: there the records are current, so the reconcile rewrites each copy from its record, a restored tombstone among them, and deletes no record (spec component 4). A create where no copy key stands, as after a tombstone's removal at its keep, has no version to raise, so a tombstone that such a restore brings back can carry a higher version than its session's later record.
- Every other case of this branch is spec component 4.

### Where the copy exists and the record does not

A deletion leaves no version behind, since row 5(v) removes a record by sequence with no marker. So the store whose identity changed decides. Spec component 4 writes a copy that holds `prior` back to `prior`, and writes the copy forward after a new identity of `envoy_session_marks`. The one branch it leaves here: where only `envoy_fanout`'s identity changed, any other copy shows a record deleted after the copy's point, so fan-out writes a tombstone (INFRA-9512, dispatch://INFRA-8633/comment/5e868c1d-e4d2-4282-8ab8-9ffe58d5dcbd, item 1). It takes the copy's case where the copy shows the record ended, and case `b` where the copy shows it standing, since no stored end then names the case, and its `deleted_at` is the reconcile's time, which keeps it longer, never shorter (dispatch://INFRA-9512/comment/5b8d2a6d-3c77-496d-b50a-79a50951c087).

### Where the record exists and neither a copy nor a tombstone does

- The store whose identity changed decides.
- A record beside a key that holds only `pending` is not in this branch, whichever store changed: it is settled by its N ("A record beside a key that holds `pending`", below).
- Where both `marks-identity` and `fanout-identity` are missing, as at the first start, that counts as a change of both stores: the reconcile writes every copy and deletes no record. A missing `fanout-identity` on its own counts as a change of `envoy_fanout`. So the delete below runs only where `envoy_fanout` is known to be current.
- Where only the marks bucket's identity changed, `envoy_fanout` is current, and a copy is written before its record. So the record was deleted and a repair brought it back: the reconcile deletes it. This delete is among the deletes that confirm absence (above).
- In every other case fan-out writes the copy (spec component 4).

### A record beside a key that holds `pending`

- At the replay at P, a record beside a key that holds only `pending` counts as a record newer than its copy. Fan-out writes the copy from the record, which removes `pending`, decides the mark from the record, and ends the pending view through `EndPending` (INFRA-9512, dispatch://INFRA-8633/comment/55065bbc-c0d1-4205-b630-bba0c866deb8 and dispatch://INFRA-8633/comment/05515c84-c422-48c0-b0ce-f9fb79a6ba22, point 1).
- In a reconcile, spec component 4's settle by the record's N applies beside each of the three keys that hold `pending`: a copy that keeps it, a key that holds only `pending`, and a tombstone that holds it. Where the record settles the session, the reconcile does not set the view pending again, so no wait is left between the reconcile and the replay (INFRA-9512, dispatch://INFRA-8633/comment/05515c84-c422-48c0-b0ce-f9fb79a6ba22, point 2, and dispatch://INFRA-8633/comment/0fa2cd14-be5f-4bb5-966d-2e458aa22117, last paragraph).

### A copy of this activation's term

- At a plain start or takeover, the reconcile leaves as written a copy whose term is this process's activation term: a create or raise that this process wrote after its activation, whose record write it still owns through its pending view. Writing that copy back would revert this process's own write.
- Each activation writes its owner key at one above the highest term it reads (INFRA-8633's owner-key acquisition, `internal/fanout/store/contender.go`). So no copy of an earlier owner, and no copy of this replica's own earlier process after a restart, carries the activation term, and each such copy newer than its record is written back with `pending`, also where the replay at P already answered that mark with no write.
- Whatever its term, a copy that holds an end the record lacks is written forward, and a tombstone deletes its record.
- After a new identity of `envoy_session_marks` or `envoy_fanout`, the identity branches above apply and this rule plays no part.

### Order

- The reconcile does every delete, for tombstones and for deleted records, before any forward write. Under a new identity the order is: the deletes, then the forward writes, and last `marks-reconciled`.
- The listing only names the keys. The reconcile reads each listed record and copy and compares their versions, so a rewrite of an existing key, an end or a new mark over an ended record, is found by its version even where its delivery was lost.
- `marks-reconciled` is written only once every record and copy match.

## The identities, the gate and the fence

### The identity records

- Each store records the other's last-seen identity: `marks-identity` in `envoy_fanout` holds `envoy_session_marks`' identity, and `fanout-identity` in `envoy_session_marks` holds `envoy_fanout`'s.
- The ends rule: fan-out records the last-seen identity of `envoy_session_ends` in two keys, `ends-identity` in `envoy_fanout` and `ends-identity` in `envoy_session_marks`. A current identity that differs from either record is a change. A missing record counts as a change only where the other store's record is missing too, or differs, so an empty start of `envoy_fanout` alone is no change.
- On a change of `envoy_session_ends`' identity, partition 0's owner purges every `answered` key whose `ends_stream_id` is an earlier identity before it writes either `ends-identity` record. No partition answers an end under an identity that both `ends-identity` records do not yet name. So a crash leaves the change visible and the purge runs again, and old and new keys never stand together (INFRA-9512, dispatch://INFRA-8633/comment/a9cde6c7-0740-437d-abdc-4d821316ca4e).

### An identity record that cannot be read

- An identity record that cannot be read, `marks-identity`, `fanout-identity` or either `ends-identity`, answers `unavailable`, never "changed". So "the store whose identity changed decides" never takes the wrong branch (INFRA-7055, Envoy ee09b76d).
- It holds the whole reconcile under that change, not one session, since the record itself decides the branch, no stored change can stand in for it, and partition 0 cannot compare-and-set a key whose revision it cannot read. The reconcile reads it again once a minute, takes no branch, deletes and writes forward nothing, and raises row 15's hour alert naming the key. Once the record reads, the reconcile settles every session and writes `marks-reconciled`.
- Where the record is in `envoy_session_marks` (`fanout-identity`, or its `ends-identity`), the remedy is INFRA-7052's repair of that store, which gives it a new identity and a readable record; the reconcile then runs under it.
- Where the record is in `envoy_fanout` (`marks-identity`, or its `ends-identity`), a repair of `envoy_fanout` would roll the copies back and break "the copy store is current". So fan-out itself, once the alert has stood for an hour, removes the key by a key-value purge, which needs no revision, since none can be read, unlike a tombstone's removal. A purged `ends-identity` there is then judged by the ends rule against the record in `envoy_session_marks`. A missing `marks-identity` counts as a change of both stores.
- The purge path. The stream identities stay the same, so `marks-reconciled` would still name them and gate no partition. So before that reconcile, partition 0 raises the generation by the first two writes of "The generation" below, which gates every partition and makes the role service answer `unavailable`. An owner key can still hold a gate record for the unchanged identities from the last reconcile, so partition 0 waits until every owner key records the gate for that generation. It stores the restore wake, so an owner's end ends again a mark that this branch writes forward, and it writes `marks-reconciled` again for both identities when the reconcile ends.
- No operator directs a branch or writes the record, since a compare-and-set cannot write a key whose revision cannot be read (INFRA-9512, Envoy ac468eba).

### The gate

Spec component 4 lists the acts that the gate holds and says that it applies only after a new identity of `envoy_session_marks` or `envoy_fanout`, and on the purge path above, and it holds while a setting of `none` meets a stack that still has marks (CR60), as spec component 4 says.

- A partition is gated, and reconciles, while `marks-reconciled` does not name both current identities, whatever `marks-identity` and `fanout-identity` say. So a crash between partition 0's writes leaves every partition gated until `marks-reconciled` is written.
- When an owner has settled its sessions, it records the gate in its owner key: the `envoy_session_marks` identity, the `envoy_fanout` identity, the reconcile generation that `marks-reconciled` names, its count of held sessions and its owner term.
- The owner key keeps only this bounded gate record, never a list of held sessions. `FanoutOwnerMaxBytes` is 587 B at the base (`listenerwire/fanout_generated.go` line 91), and INFRA-9512's pull request raises it by the gate field alone. A takeover's contender writes only `{Term, Holder, Phase, Unknown}` (`listenerwire/fanout_generated.go`, `store/contender.go`), so a list would be lost (INFRA-9512, dispatch://INFRA-8633/comment/b3b35450-15be-4603-bf39-c576a89053f5, point 2, and dispatch://INFRA-8633/comment/8690efba-a7cf-4800-a96d-ed5afc69e8c3; INFRA-9512's planner, dispatch://INFRA-8633/comment/3d39a359-9f11-417c-8076-95592b5254a3).
- The count of held sessions in the gate record is the number of the partition's `markheld` keys at the moment it records the gate, so a session found again is not counted twice.
- Partition 0 counts a gate record only where both its generation and its identities are current. A gated owner whose record differs in either reruns its part and records the gate again. So a real new identity that arrives inside a reconcile makes every owner rerun under it.
- A partition with no owner is taken over first. A takeover does not carry the gate: the new owner runs its partition's reconcile again, settles each `markheld` key by its stored change, and records the gate again.
- A replica that holds its partition for damage still runs that partition's marks reconcile, which reads no source record, and records the gate under its term. So a damage hold never keeps `marks-reconciled` unwritten (INFRA-9512, Envoy 0b88daa5).
- Once every owner key records the gate, partition 0 writes `marks-identity` in `envoy_fanout`, then `fanout-identity` in `envoy_session_marks`, then `marks-reconciled`. A refused put reads the key again: where it already holds the value to be written, another owner of partition 0 wrote it and the steps go on; otherwise they start again from that read. A put that answers `unavailable` is tried again at the retry interval, and every partition stays gated meanwhile. A later owner of partition 0 that finds every owner key recording the gate and `marks-reconciled` not naming both identities does these steps again. So every partition's copies come before the identity records, and those before `marks-reconciled`.
- Each gated partition reads `marks-reconciled` at the leader at each step of its loop. When the gate opens, it refills its view by its activation read. A partition that crashes part-way redoes its own part, which is idempotent (INFRA-9512, dispatch://INFRA-8633/comment/290a6c14-7796-4268-bdf6-862611b12c32).

### The generation: `reconcile-gen`

- `reconcile-gen` in `envoy_session_marks` holds a generation and `ended`, true or false. Partition 0's owner writes it. The only other writer is INFRA-7052's restore and repair, whose put of {max(restored generation, 1), `ended` false} lands under its writer hold and is read back before the hold lifts (INFRA-7052's v108, in review: dispatch://INFRA-7052/comment/5ae98f55-52bd-4b83-8028-7027d1941d95). Fan-out reads an absent key as generation 0 with `ended` true.
- Partition 0's owner creates it once, at generation 0 with `ended` true, at expectation 0 under R13's guard, as soon as it finds `envoy_session_marks` and before any other write of the mark core there, on the never-on and the before-buckets branches alike. So the key stands wherever the bucket does (dispatch://INFRA-7055/artifact/expect-zero-inventory-2026-12-20-md@v18, row C24).
- A reconcile that can write a record forward writes a generation: every reconcile under a new identity of `envoy_fanout` or `envoy_session_marks` where the never-on test fails, and the purge path. It does so in this order:
  1. Partition 0 puts `reconcile-gen` to the higher of the generation that key holds and the one that `marks-reconciled` names, plus one, with `ended` false, by compare-and-set on the revision it read, or at expectation 0 where the key is still absent.
  2. It writes `marks-reconciled` naming no marks identity and that generation, by compare-and-set.
  3. Each owner records the gate only after its last write forward and its `held.<sid>` puts.
  4. Once every owner key records the gate for that generation, partition 0 puts `reconcile-gen` to the same generation with `ended` true.
  5. Only then does it write `marks-reconciled` naming the identities and that generation.
- No step waits for a time. So every such reconcile starts gated under a generation of its own, and `ended` true never stands while a held session's record may still be missing with no `held.<sid>` standing for it (step 3), so the role service answers `unavailable` for that session alone.
- A restart of partition 0 inside the reconcile keeps the generation it finds where `reconcile-gen` holds it with `ended` false and `marks-reconciled` names no marks identity and that generation. Otherwise it makes the first two writes again with a higher generation.
- Every `marks-reconciled` written before the first such reconcile, at the write before the buckets exist, the first start and the never-on settle, names the generation that `reconcile-gen` holds: 0 where no repair has put it, and at least 1 after a repair rehearsed before the turn-on, whose put sets at least 1. The never-on settle writes nothing forward, so it raises no generation: it names the generation that `reconcile-gen` holds, 0 where the key is absent. Where that key holds `ended` false, from a reconcile cut short, it first puts the same generation with `ended` true.
- These writes serve the role service's reader test (INFRA-7055, dispatch://INFRA-9512/comment/1f2e5634-daa7-4b54-9489-ef64199e6518), which the mark core does not run.

### `held.<sid>`

- A session that an owner holds, whose `markheld.<sid>` key the reconcile creates, also gets `held.<sid>` in `envoy_session_marks`, which the owner creates at expectation 0 before it records the gate.
- When a later read settles the session, the owner makes the settle's write: a record written forward, or a record deleted where the copy is or becomes a tombstone. Only once that write is acknowledged does it delete `held.<sid>`, before it purges `markheld.<sid>`. A settle that writes nothing deletes `held.<sid>` too.
- `envoy_session_marks` denies purges and roll-ups from its first create. So the owner deletes `held.<sid>` by `STREAM.MSG.DELETE` of its one message by sequence, after a leader read that checks the stream identity and that the key at that sequence is `held.<sid>`, as row 5(v) removes `mark.<sid>`. Each retry of the delete repeats that leader read. The delete leaves no marker, so a later hold of the same session creates the key again at expectation 0 (INFRA-9512, INFRA-7052 and INFRA-7057, dispatch://INFRA-9512/comment/def1dd29-0c5a-418f-b4b3-3a3788b9f053).
- Each reconcile under a new identity lists `held.*` across every partition, after its `mark.*` listing. A session with a `held.<sid>` and no `markheld.<sid>`, as after a restore of `envoy_session_marks` from before its settle, or an empty start or restore of `envoy_fanout` that lost its `markheld.<sid>`, is settled by its owner as a held session is, by its record and copy. Its `held.<sid>` is deleted the same way once the record matches its copy.
- No fence spans the two streams, so a deposed owner paused inside a reconcile can create `held.<sid>` after the new owner deleted it. So each partition owner also lists its sessions' `held.*` once a minute, inside a reconcile and outside one. Each `held.*` listing, of the reconcile and of this sweep, reads the whole set at one sequence in item 87's paged read with its closing read (spec component 3). It settles each marker that has no `markheld.<sid>` by the rule above and deletes it after the leader read. So such an orphan holds its session `unavailable` for about a minute, not until the next reconcile (INFRA-9512, Envoy e2ecd1be).
- Fan-out's `held.*` listings, the reconcile's and the sweep's, are never followed by a `mark.*` listing, and each reads a session that `held.*` names by its record and copy by name. So fan-out takes no fence between the two listings (INFRA-9512, dispatch://INFRA-8633/comment/91a20d0d-3340-48af-8aa0-5d0dcb984d9b, item 4; INFRA-7055, dispatch://INFRA-8633/comment/b688c7cc-95f7-4601-8615-c3fcc40cec7e, point 4).

### The fence

Spec component 4 states the reconcile's fenced first reads after a new identity: the `fanout-fence` put, F, and `marks-reconciled` written only from such reads.

- The restore wake that goes with that reconcile is stored only from such reads too (INFRA-9512, dispatch://INFRA-8633/comment/13c96310-4238-4836-9911-cea9c636d044).
- `fanout-fence` is one literal key that every partition owner shares, at most 128 B, put by a plain put (INFRA-9512, Envoy 62a1d378). No reader takes it: the reconcile's listings name `mark.*` and `held.*` alone, fan-out has no durable on `envoy_session_marks`, and no planted-key rule treats it as a mark-family key.
- INFRA-7052's writer hold refuses fan-out's writes, so the fence put lands only after the hold lifts, and its F is past the restore's put. A put that the hold refuses leaves the reconcile with no F: it answers `unavailable` and puts again.
- F is never taken from leader reads alone. A leader that has lost its quorum and skipped its step-down check can answer a leader read and a `STREAM.INFO` from a point before the barrier stood (INFRA-9512, dispatch://INFRA-9512/comment/391a6e82-ff5f-47c1-9643-19573e992c9f). A non-leader replica in nats-server v2.15.4 starts to answer direct gets once its log is within 90% of the group's commit, before it is current (`server/jetstream_cluster.go`, `monitorStream`, `syncThreshold`). So a replica added or rebuilt after a restore's hold lifted can stand between the restored messages and the restore's put, and F refuses its answers until it passes the put.
- F belongs to one identity of the stream and is kept only in memory. After a restore, sequences start again from the backup's, and every recovery makes a full-stop restart, which clears it.
- The reconcile's other writes are compare-and-set puts or deletes by sequence, which a stale read only makes fail and be tried again.
- Every stream-info listing of `envoy_fanout` that acts on an absence is a leader answer by spec component 3's leader test: the never-on test's listings of `markcopy.*` and `wake-key`, and the before-buckets branch's listing of `wake-key`, among them (INFRA-7055, dispatch://INFRA-8633/comment/2aa737fd-fea9-4af9-b06d-b3ba9daf7248, item 62).

### The no-head listing's fence

Spec component 5 states the leader listing of a session's heads before a `not_owner` refusal. The listing is a leader `STREAM.INFO` of `KV_envoy_context_records` filtered to `$KV.envoy_context_records.h.<sid>.*`. It finds no live head where each listed subject, read by the leader message get, is a retirement, an uncommitted creation, or a delete or purge marker. That listing's `last_seq` must reach the highest revision of `KV_envoy_context_records` that fan-out holds. Fan-out keeps that revision with the bucket's identity from its recovery record (INFRA-7052's R7), and drops it on a new identity. After that, the listing's fence is a leader `STREAM.INFO` read first, so a restore from an older backup does not hold such sessions until the new log passes the old revision. Where fan-out holds a head, the fence is the revision of the head of the context whose authority part is read (mark contract inputs, items 51, 54 and 68; INFRA-7055, dispatch://INFRA-8633/comment/3bc21a27-d498-40e8-a2a2-e2b0cb2c80bc).

## The restore wake and `wake-key`

Spec component 4 says when the restore wake is stored, on which owners' lanes, and when none is stored.

- The restore wake names only the bucket and its new identity. It is a fifth case of row 7, of its own form.
- Partition 0's owner stores every restore wake first, and only then writes `marks-reconciled` or the `ends-identity` records. So a crash between them leaves the change still visible, and the wake is stored again.
- The ends rule does not wait for an `ends-identity` record that answers `unavailable`. Fan-out stores the restore wake as soon as either record answers `unavailable` and the other does not show the identity unchanged, since a needless wake costs only a republish, at most once for each identity pair it reads. It writes the records again only once both read (INFRA-9512, Envoy 148c0439).
- `wake-key` holds 32 random bytes and the flag `first_wake_owed`, at most 64 B as stored.
- It keys the HMAC-SHA256 of every wake id that the mark core sets, over row 7's inputs. For a copy wake: the session, the lane, P and the lowest unhandled record. For a presence-lapse wake: those and the revision of the presence key's last put before the lapse. So a lapse wake after a copy wake of the same lowest record is a new message and reaches the owner, every observer of one lapse that read its last put sets the same id, and the next registration's put makes the next lapse a new wake. A partition owner that never read that put, as after a takeover once the key had expired, uses the last revision it read, or 0. That can store one more wake for the lapse, which the owner treats as a repeat. Residual: where an owner missed the put between two lapses of the same lowest unhandled record, the second lapse wake takes the first one's id and ENVOY_NOTIFICATIONS drops it, so row 7's interval wake carries it, late but never lost (INFRA-7055, dispatch://INFRA-8633/comment/fa34493c-d313-4391-8c4f-7a71bff953b4; mark contract inputs, item 38; INFRA-7055, dispatch://INFRA-8633/comment/2f19de6f-2aff-4e4a-833c-eef3ce636d36, point 3; INFRA-9512, dispatch://INFRA-8633/comment/c3d63998-6616-4aeb-be6f-7bf7e62a8524, point 3). So no host session can guess a wake's id and make ENVOY_NOTIFICATIONS, which drops a repeated message id for 72 hours, drop fan-out's wake.
- Partition 0's owner creates `wake-key` at expectation 0 where it is missing, only where the stack's marks-on object reads present. It creates the key once its own `ENVOY_FANOUT_MARKS` is on, or once a listing across all partitions finds any `mark.*` in `envoy_session_marks` or `markcopy.*` in `envoy_fanout`. An empty repair with every flag off creates no key; its report follows "The repair's counts" below. Its creates use row C23 of dispatch://INFRA-7055/artifact/expect-zero-inventory-2026-12-20-md@v18, with one later write for each create.
- Every create of `wake-key` sets `first_wake_owed`: the first create on a stack, the create that follows the hour purge of an unreadable `wake-key`, and the create after an empty start of `envoy_fanout`. In each, the marks met while the key is missing or unreadable are not decided ("Before the first turn-on"), and must be put again.
- After the create, partition 0's owner stores the restore wake once the key reads, and only then clears `first_wake_owed` by compare-and-set. Any owner of partition 0 that reads the flag set, after a crash between the create and the wake or a lost create answer, stores the wake again, and `RestoreWakeID` collapses a repeat (INFRA-9512, Envoy 818bf6d3). The wake lets the owner, which reads no `envoy_fanout` key, treat it as a restart and put the mark again (INFRA-7180, dispatch://INFRA-9512/comment/b5362a43-f2d5-4467-afb5-b39569faeb62).
- Fan-out honours the flag only where the setting names the marks-on object. So a `wake-key` planted under `none` with the flag set stores no wake.
- A restore of `envoy_fanout` brings the stored key back, and fan-out keeps it. A refused create reads the key and uses it, and no partition sets a wake id before the key reads, so every owner uses the one stored key. Answer ids, also before the key reads, are spec component 2.
- A `wake-key` that is listed but cannot be read is neither missing nor readable: row 15's hour alert names it. Once the alert has stood for an hour, where the setting names the marks-on object, fan-out removes it by a key-value purge, which needs no revision, as it removes an unreadable `marks-identity`. Partition 0's owner then creates it again at expectation 0, with `first_wake_owed` set, so the restore wake is stored again, at the cost of at most one repeated wake.
- Where the setting reads `none`, fan-out removes no unreadable `wake-key`. It counts as a listed `wake-key` under `none` ("Before the first turn-on"), since under a stale `none` nothing would create the key again.
- Only an empty start, or the purge of a key that cannot be read, makes a new key, and each costs at most one repeated wake (INFRA-6722's change 4(a), approved; INFRA-7180, dispatch://INFRA-9512/comment/3891941f-2964-498b-8c62-749fa96258c7).

## Before the first turn-on

Spec component 4 keeps copy design v89's section 6, less catch-up, and states the changes that v30 makes to it. These are that section's rules.

- While the configured marks-on object reads absent, fan-out writes no mark-work key except `marks-reconciled`, `reconcile-gen`, the four identity records and `fanout-fence` for fenced reads after a new identity. It writes no `wake-key`, `markcopy.*`, `markheld.*`, repair-count key or `answered.*` key in that state. The first turn-on read therefore cannot be blocked by a mark-work key that fan-out itself wrote. After object creation, an empty repair may write the report keys under "The repair's counts", without creating `wake-key` or turning a marks flag on.
- No partition applies a mark or answers an end until `wake-key` reads. Decision 3 governs the answer or hold before then. During a rolling turn-on no partition applies a mark before partition 0's owner has marks on.
- Once `wake-key` reads, each owner performs the mark work regardless of its own flag. This includes the reconcile, restore wakes and repair counts. The flag decides only whether that owner applies a new mark.
- An empty reconcile with no `wake-key` still writes `marks-reconciled` after a repair. It holds no session and stores no restore wake. It writes repair counts only where the configured marks-on object reads present, using the no-wake report below. While that object reads absent, it writes no repair count. The ends rule owes no restore wake until `wake-key` reads.
- No gate on a never-on stack. Where the never-on test (spec component 4) finds nothing, read across every partition, there is nothing to settle. Under `none`, a `mark.*` record that this test finds raises `planted_key` as a stale setting. A key that fan-out takes as planted, with `wake-key` absent and the object read absent, does not count, since no mark can have stood: the settle runs with no gate and writes `marks-reconciled` naming the never-on settle's generation, while the planted-key rule alerts. Where that read of the object fails, fan-out holds the partitions' gate with `planted_key` and writes no `marks-reconciled` (INFRA-9512, Envoy 0c33ad38).
- So at each start, and under each new identity of `envoy_session_marks` or `envoy_fanout` on such a stack, the first start and each repair before the turn-on among them, partition 0 writes the four identity records ("The core's keys"). It writes `marks-reconciled` naming the never-on settle's generation without waiting for the other owner keys, and no partition is gated.
- The wait for every owner key applies only once `wake-key` reads. During the first rollout onto such a stack, an owner of an older release never records a gate and cannot carry an owner key past 587 B, so a wait for every owner key would hold each partition that a new replica takes from the gate's acts, its absence retirements among them, for the whole rollout. This is safe because of the `wake-key` rule above (INFRA-9512's plan review, Envoy 3e7c8d1d).

### Planted keys

- Before INFRA-7057's containment cut, a writer other than fan-out could put a key in `envoy_fanout`. Fan-out takes `envoy_fanout`'s mark-family keys, `markcopy.*`, `markheld.*`, `answered.*`, `marks-repair.<partition>`, `marks-repair` and `wake-key`, as its own only where the stack's marks-on object reads present.
- This rule applies while `wake-key` is absent, since once a real `wake-key` reads every key is a real mark's. A `wake-key` that stands while the setting reads `none` is planted, or the setting is stale, since no flag can be on under a true `none`.
- Where the object reads absent through `none`, each such key is planted: fan-out creates no `wake-key` from it and writes no record forward from it, and the `planted_key` step names each key with its revision.
- Where a `wake-key` is listed while the setting reads `none`, readable or not, fan-out holds the partitions' gate only where a `mark.*` record is listed, where that read cannot be made while `envoy_session_marks` exists, or where `envoy_session_marks` is not found while `marks-identity` stands in `envoy_fanout`, which shows that the bucket once existed, as after a held restore. Where a mark bucket or a reader durable is not found, it takes the `mark.*` listing from `envoy_session_marks`' stream info, the only read it makes of either bucket then.
- Where none of these is found, it holds only the mark-family keys: it applies no mark, answers no end, and lets the settle run with no gate, writing `marks-reconciled`. So a never-on stack with a planted `wake-key` holds none of the gate's acts until the held purge runs. Spec Decision 3 says how a mark is answered there.
- Where the read of the object fails, fan-out acts on no mark-family key, so a failed read never takes a real mark's key as planted.
- So the `wake-key` create, and the reconcile's forward write of a record from a copy, each require the object to read present (INFRA-9512, dispatch://INFRA-8633/comment/813fe497-a812-4a18-b379-fec56f93f66c, item 1; INFRA-8633's architect, dispatch://INFRA-8633/comment/5c1b7337-65ca-4d1a-8734-26e8762ed1e5, point 1, confirmed by INFRA-9512, dispatch://INFRA-8633/comment/fbe46eda-d3f3-4496-8fef-5a875fae2d0a; INFRA-9512, Envoy cc2fc27b, 483724b4 and 0c33ad38).

### Before the buckets exist

A fan-out release may run on a stack before either mark bucket is provisioned (INFRA-9512, dispatch://INFRA-9512/comment/dc643b08-2b94-4191-af0d-76e0abc75fc5). Spec Decision 3 names the branch's three conditions.

- The `wake-key` condition is read from `envoy_fanout`'s listing by its stream info, and holds only where the key is absent, not unreadable.
- The marks-on object is read through the setting `ENVOY_MARKS_ON_OBJECT`. `none` is explicit for a stack that has no such object. A release whose settings table declares the setting reads `none` as the object absent, which keeps marks off, and never as a failed read, so its first deploy does not stall. Only an empty or missing value is a failed read, since a setting that failed to render must not read as a stack that never turned marks on. A release from before INFRA-9512's merge neither declares nor reads the setting, and runs none of these rules (INFRA-9512, dispatch://INFRA-9512/comment/c7513cdb-6718-4162-8f31-7900752bc8ef; INFRA-7180, dispatch://INFRA-9512/comment/b28712ba-49c0-4916-8019-2824a792496d).
- An empty start of `envoy_fanout` loses `wake-key`, and a held restore can leave `envoy_session_marks` absent at the same time. So without the object condition fan-out could take this branch on a stack that has marks. In every other case, a failed read included, fan-out holds as spec Decision 3 says, and row 15's hour alert names the hold.
- In the branch, fan-out reads no key of either bucket but `reconcile-gen` in `envoy_session_marks`, where that bucket exists, and that bucket's stream info. It writes nothing in them but two writes of `reconcile-gen`, which never both apply: where the key is absent, the create at generation 0 with `ended` true ("The generation"); and where the key holds `ended` false, as after a repair rehearsed before the turn-on, a put of the same generation with `ended` true, since no mark can stand while the object reads absent.
- Meanwhile partition 0 writes `marks-reconciled` in `envoy_fanout`, naming `envoy_fanout`'s identity and `envoy_session_marks`' identity, read from that bucket's stream info where the bucket exists, and no marks identity only where it is not found. The branch also runs where `envoy_session_marks` exists and `envoy_session_ends` or a reader durable does not. `marks-reconciled` names the generation that `reconcile-gen` holds, 0 where the key or the bucket is absent, and partition 0 looks again at each bucket check. It writes `marks-reconciled` again at the next bucket check that finds either identity changed. Once both buckets and its readers exist, partition 0 runs the settle above, which writes `marks-reconciled` again for both identities.
- Where `wake-key` reads, a missing mark bucket or a missing reader durable is `unavailable`, never a fresh start, and row 15's hour alert names it.

### End keys before the first turn-on

So an end key put before the turn-on stands unanswered until `wake-key` reads, and is answered then. Until then none is deleted, so a long time before the turn-on can fill `envoy_session_ends`; INFRA-7052's 70% and 90% store alerts and the writers' retries carry that (spec components 4 and 7).

## The repair's counts

- After each repair of `envoy_session_marks` while the configured marks-on object reads present, each partition's owner writes `marks-repair.<partition>` by compare-and-set. This includes an empty repair after object creation but before any marks flag turns on. If that repair's empty settle owes no restore wake, the owner uses its settle completion time as `window_start`. Its `restored` and `untouched` counts are 0. It creates no `wake-key` and stores no restore wake for that report. The stored window survives takeover under the rules below. While the object reads present, these count keys are permitted before the first marks flag turns on. While the object reads absent, fan-out writes no count or summed report and stores no restore wake; INFRA-7052's follow-up waits for none.
- Each partition's key holds the repair's marks identity, `window_start`, `restored` and `untouched`. For a repair with a restore wake, `window_start` is when that partition's owner reads the wake. For the empty no-wake case, it is the settle completion time above. A new owner keeps that stored start and closes the window at `window_start` plus `topology.RestoredRecordWindow`, or at takeover if that time has passed. `restored` counts the partition's restored standing records whose copies the reconcile flagged `restored`. `untouched` counts copies still flagged when the window closes.
- From its own window's close, partition 0 reads every partition's key once per `topology.RepairReportPoll`, one minute. Once every key names that repair identity with its window closed, partition 0 writes `marks-repair` by compare-and-set. It holds the identity, sums of `restored` and `untouched`, and `closed_at`, the time of that write. INFRA-7052's read-only follow-up waits for `closed_at` and reads `marks-repair` alone: identity, `closed_at`, `restored` and `untouched` (dispatch://INFRA-7052/comment/0f73e26e-16ab-4d86-a96f-a5637a86f081).
- `markcopy.<sid>` gains `restored`, naming the repair's marks identity, and any later write of the copy replaces it. So the untouched count is the partition's flagged copies, rebuilt at a takeover (INFRA-9512, Envoy 0b88daa5).

## The end keys, the end reader and the answers

### The end reader

- Fan-out creates no consumer in the Store account, since INFRA-7057's Store row and R11's containment rule forbid it (INFRA-7055, dispatch://INFRA-7057/comment/35d81dda-a455-44a2-b39f-32eeaf7deb54, item 1).
- Each partition below the count reads `envoy_session_ends` through a provisioned durable of its own, `envoy-fanout-envoy_session_ends-p<p>`, made as fan-out's presence and position readers are, from `scan.ReaderConsumerConfig`: filter `$KV.envoy_session_ends.end.>`, so the held read's barrier key is never read; deliver all; ack none; no inactive threshold; and the stream's replicas.
- `nativeaccounts` renders that durable's crossings on their own, as `endReaderCrossings`, not as a row of `ReaderBuckets` beside `envoy_presence` and `envoy_session_positions`, since a row there would make `fanouttest.ProvisionReaders` create that durable in every rig (INFRA-9512's planner, dispatch://INFRA-8633/comment/0c3ec870-edef-4c54-b8e4-d6c43de0b88d, item 2; INFRA-8633's architect, dispatch://INFRA-8633/comment/cb75ee22-35ab-44b4-bb04-c7cb7cf788e8, item 3, confirmed by INFRA-9512, dispatch://INFRA-8633/comment/75210c12-0340-4f17-8fa5-686975ef44d1, item 3).
- Fan-out holds that reader's stream info, pulls, consumer info and reset, and creates nothing. Beside the reader it holds the get by sequence, `$JS.API.STREAM.MSG.GET.KV_envoy_session_ends`, with which the `answered` walk reads the message at an `end_seq`, and the delete by sequence.
- The bucket keeps one version for each key, so a read from sequence 1 meets every standing end key and `.op` key once, and then each later put. Each partition takes only the keys of its own sessions, both the owner's key and the operator's `.op` key. These end readers are the reader durables that "Before the buckets exist" names; fan-out has no durable on `envoy_session_marks`.
- An end whose answer fails is kept in memory and tried again, and a restart reads it again at the reader's reset (spec component 4 lists the resets).
- The reader's stream-identity check is the ends rule's read of `envoy_session_ends`' identity.

### Which end applies

- An `.op` end applies only where `<owner>` is the mark's owner, by the same rules on N and binding as the owner's key, and only past the layout (spec Decision 3) and the header rule (spec component 4).
- One subject holds one key. So a withheld key for a session that D counts takes only that session's `.op` slot within `EndKeysMaxCount`, while a forged key that names any other session is kept out by the layout alone.
- At one N, an end (b) can replace an end (a), and nothing replaces (b). So the case and N name each end exactly, and no end id is needed.
- An end (b) of N on a record that (a) ended at N applies (b). Fan-out writes the record with case (b), copy first, requests the retirement of the ended binding's contexts, with no copy delete and no gap marker (dispatch://INFRA-6725/spec@v30), and answers with the echo of (b) and the state "ended (b)". An operator's (b) is handled the same way.
- An end (a) of N on a record that (b) ended at N changes nothing. Its answer echoes (a) and reports "ended (b)".
- So the order of the two keys does not matter: a (b) after an (a) applies, and an (a) after a (b) changes nothing.
- A duplicate of an end already applied changes nothing. Its answer echoes it again and reports the record's state and N (INFRA-7053's proposal, Envoy 07953cf4).
- A gate hold longer than W, or two identity changes within one keep, which restart it twice, is carried by the writers' retries and the held-reconcile alert (INFRA-9512, Envoy 0b2ea7fa).

### Every answer echoes its request

- Every answer to an owner's write, a mark or an end, terminal or "stale", echoes the request it answers: its key (the mark's key, the owner's `end.<owner>.<sid>` or the operator's `end.<owner>.<sid>.op`), its binding generation and its N, for a mark its publication id, and for an end its case (INFRA-9380, Envoy d582cd3f; INFRA-7053, dispatch://INFRA-7053/comment/9972c003-294f-41fb-a013-d469338c8f7c).
- An end is a plain key-value put with no publication id, so no answer to an end carries one.
- The answer reports the record's state: standing, or ended with its case; "removed" where only a tombstone stands, with the tombstone's binding generation and N; or "absent" where the session has no record and no copy of any kind, live or tombstone. Where a record stands, it also reports the record's N.
- An answer to an `.op` end goes where an answer to the owner's key goes, and its echo names `.op`.

### The `answered` keys

- `answered.<owner>.<sid>` and `answered.<owner>.<sid>.op` in `envoy_fanout` hold the time of fan-out's answer to the end key of that name, the end key's sequence and `envoy_session_ends`' stream identity at that answer, `{answered_at, end_seq, ends_stream_id}`: at most 128 B of value plus the identity.
- A recovery of `envoy_session_ends` starts its sequences again, so a delete by sequence first reads the message at that sequence and checks its subject.
- Each is created with the answer, as a create at expectation 0, or at the sequence of the purge marker that a removal left while that marker stands, as `bus.CreateIfAbsent` writes. It is written by compare-and-set where a later put of the end key is answered again.
- Removal walks the `answered` keys, not the end keys. A withheld `.op` key has no `answered` key, so this walk never meets it. The end reader deletes it at its keep (spec component 4).
- Each partition walks its sessions' `answered` keys at each start and takeover, before it answers any end, and once per re-wake interval.
- Between walks, it also schedules deletes from its own answers. It deletes an end key within a minute after its keep ends.
- A scheduled delete retains `answered_at`, `end_seq` and `ends_stream_id`. Before the delete, it reads the `answered` key again at the leader. It proceeds only if all three values still match, the ends stream's current identity is that `ends_stream_id`, and both `ends-identity` records name it.
- It reads the message at `end_seq` and checks the end-key subject before deleting that sequence. It then removes the matching `answered` key. A replaced answer or a changed ends identity cancels the scheduled delete and is handled by the current answer or the next identity reconciliation.
- Once both `ends-identity` records name the current identity, a key whose `ends_stream_id` is any other identity is removed at once. So a key written under an older identity that a partition still held after partition 0's purge goes too.
- For a key of the current identity, the walk reads the message at `end_seq`. Where no message with the key's end-key subject stands there, it removes the `answered` key at once, whatever its keep. Where that end key stands and its keep has passed, it deletes it by that sequence and then removes the `answered` key.
- Each removal is a key-value purge whose marker carries a `Nats-TTL` of one second, as a tombstone's is. So the walk itself removes an `answered` key whose end key is gone, whether a crash fell between the delete and the purge or a restore of `envoy_fanout` brought back keys whose end keys were deleted after its backup. A delete that fails is tried again at the next walk.
- After a new identity of `envoy_fanout`, each partition's first walk runs before it answers any end. That walk reads the restored keys' `answered_at`, a real answer time, so an end key whose keep it finds passed had its full keep.
- After any new identity of `envoy_fanout`, an empty start or a restore from a backup that lacks the later `answered` keys, fan-out answers each standing end key again, and the keep counts from that new answer, which only makes it longer (INFRA-9512, Envoy 3dd710dc).
- Their bound is spec component 6.

## The core's keys

INFRA-7052's held purge of planted keys is the one remover of `wake-key` and the mark-family keys other than fan-out, by `STREAM.PURGE` with a subject filter in `envoy_fanout` and by `STREAM.MSG.DELETE` by sequence of a planted `mark.*` record in `envoy_session_marks`, which denies purges, under the operator's hold (INFRA-7052's architect, by Envoy 788069df), and only where the stack's marks-on object is absent (dispatch://INFRA-7052/comment/c6a1e7c3-8168-43a5-91a7-bbe7c5f0e535). Where a line below says that fan-out alone writes a key, that purge is the one exception. Bounds that spec component 6 gives are not repeated.

| Store, key | Who writes it, and how | Who reads it |
| --- | --- | --- |
| `envoy_fanout`, `markcopy.<sid>` | Fan-out alone ("The write order"; "Tombstones and their keep"). Row C13. | Fan-out alone. |
| `envoy_fanout`, `markheld.<sid>` | Fan-out alone: created at expectation 0 through the guard; purged with a one-second marker once the session is settled. Row C21. | Fan-out alone. |
| `envoy_fanout`, `marks-repair.<partition>` | Its partition's owner ("The repair's counts"). Row C22. | Partition 0, for the sum. |
| `envoy_fanout`, `marks-repair` | Partition 0's owner ("The repair's counts"). Row C17. | INFRA-7052's read-only follow-up to a repair, by the released-phase operator's direct get of that one key, which INFRA-7057 grants. |
| `envoy_fanout`, `marks-identity` | Fan-out alone. Its first put expects 0 (row C14); every later write is a compare-and-set. | Fan-out alone. |
| `envoy_fanout`, `ends-identity` | Fan-out alone. Its first put expects 0 (row C18); every later write is a compare-and-set. | Fan-out alone. |
| `envoy_fanout`, `answered.*` | Fan-out alone ("The `answered` keys"). Row C20. | Fan-out alone. |
| `envoy_fanout`, `wake-key` | Partition 0's owner ("The restore wake and `wake-key`"). Row C23. | Fan-out alone. |
| `envoy_fanout`, `marks-reconciled` | Partition 0's owner ("The gate"; "The generation"). Row C16. | Fan-out by a leader read by key. The role service by a direct get of that literal key, since a replica's stale answer names an older identity and only delays the reader, which answers `unavailable` and tries again (INFRA-7055, dispatch://INFRA-7057/comment/35d81dda-a455-44a2-b39f-32eeaf7deb54, item 2). So `envoy_fanout` keeps `allow_direct` true, the key-value default. |
| `envoy_fanout`, each partition's owner key (INFRA-8633's R5) | Fan-out's own key ("The write order"; "The gate"). | Fan-out. |
| `envoy_session_marks`, `fanout-identity` | Fan-out alone: a create at expectation 0 where it is missing (row C15), then by compare-and-set put. | Fan-out alone. |
| `envoy_session_marks`, `ends-identity` | Fan-out alone, kept beside `fanout-identity` so that an empty start of `envoy_fanout` still shows it. Its first put expects 0 (row C19); every later write is a compare-and-set. | Fan-out alone. |
| `envoy_session_marks`, `reconcile-gen` | Partition 0's owner, and INFRA-7052's restore and repair ("The generation"). Row C24. | Fan-out; the role service's reader test. |
| `envoy_session_marks`, `fanout-fence` | Every partition owner ("The fence"). | No reader. |
| `envoy_session_marks`, `held.<sid>` | The session's owner ("`held.<sid>`"). At most one for each `markheld.<sid>` key, which stays with it. Row C25. | Fan-out; the role service, which answers `unavailable` for that session while it stands. |
| `envoy_session_marks`, `hold.barrier` and `roles-fence` | INFRA-7052's hold and the role service. Fan-out never writes them. | No fan-out reader takes them. |
| `envoy_session_ends`, `end.<owner>.<sid>` and `end.<owner>.<sid>.op` | The owners and the operator. Fan-out deletes each by `STREAM.MSG.DELETE` of its one message, by sequence (INFRA-7052, dispatch://INFRA-7052/comment/f8dfad80-57c1-4d7b-b9c8-8fbe32368a4d); spec components 3 and 4 give when. | Fan-out's end reader. |

## Cases

These cases test rules of the mark core that the checks of this issue's Verification (dispatch://INFRA-9512/artifact/verification-md) do not hold yet. Each comes from copy design v89's checks and the cases and controls of its end-key sections, at the v89 lines named, rewritten to the spec where the spec differs. Items of the role service, INFRA-7052, INFRA-7057 and INFRA-9380, and items that the spec removes, are left out. A part that another issue builds runs as a stand-in (spec Decision 2). Where each item of copy design v89 went, to a rule, a case, a check of the Verification or another issue, is in dispatch://INFRA-9512/artifact/copy-rules-cases-log-md@v1.

**CR1. The copy comes before the record.** v89 lines 208.

- Run: Crash fan-out between the two writes of a mark, after the first, then repair `envoy_session_marks` alone from a backup taken before the mark, and restart fan-out.
- Pass: The first write is always the copy. The reconcile under the new identity finds the live copy with no record and writes the record forward.
- Negative control: A build that writes the record before the copy: the crash leaves no copy, the repair's backup holds no record, and the mark is lost, so the reconcile writes nothing forward and the case fails.

**CR2. Compare-and-set and the owner-key batch.** v89 lines 232, 437, 438.

- Run: Take a partition over while the deposed owner still writes. (i) For a session that the new owner has not written since the takeover, let the deposed owner's copy put of a mark arrive after the takeover's write of the owner key. (ii) For a second session, let the deposed owner's copy put of a create land before the takeover and hold its record put in a fixture; let the new owner apply that mark by its replay and then the owner's end (a) of that N, copy first; then release the held put. (iii) In the store's tests, send a copy write whose batch holds the owner key at its current revision and expects a revision of the copy below its current one.
- Pass: In (i) the copy put is refused and the deposed owner sends no record put. In (ii) the released record put is refused, and the record reads ended (a) at its copy's version. In (iii) the write is refused, and the copy's version does not fall. No reconcile finds a live copy with no record, or a record older than its copy, from the deposed puts.
- Negative control: A copy put outside the batch with the owner key: (i)'s copy put lands after the takeover, and the deposed owner's record put follows it. A record put without compare-and-set: (ii)'s released put writes the standing record over the ended one, older than its copy. A copy put without compare-and-set: (iii)'s write lowers the copy's version.

**CR3. A version tie is settled by the term.** v89 lines 439.

- Run: Give a copy and its record the same version and different contents under two terms, as a deposed owner's copy put that passed against a restored owner key's revision leaves them, and run a reconcile.
- Pass: The write of the later term wins, a term of `envoy_fanout`'s current identity being later than one of an earlier identity and, within one identity, the higher counter later; the reconcile rewrites the other, and `marks-reconciled` is written.
- Negative control: A tie settled by neither term: `marks-reconciled` is never written, or the mismatch stands.

**CR4. A pending end keeps its own version.** v89 lines 226.

- Run: Let the full `envoy_session_marks` refuse an end, then refuse the owner's next mark, a raise, and restart fan-out before the end lands.
- Pass: The raise's write-back keeps the end at the version of the end's write, above the record's, so the copy stays newer than its record; the restart's reconcile writes the end forward, retried until it lands, and the terms' tie never decides it.
- Negative control: A write-back that keeps the pending end at the record's version: the equal version leaves the reconcile to the terms' tie, and the end is not written forward.

**CR5. A raise's copy without its record, then a plain restart.** v89 lines 179.

- Run: Crash fan-out after a raise's copy and before its record write, then restart it.
- Pass: The reconcile rewrites the copy from the record and writes nothing forward; the replay at P applies the raise and answers it once.
- Negative control: A reconcile that writes the raise's copy forward at the plain start instead of back (the fault of v89's control at line 224).

**CR6. The tombstone answers a late mark and lets a new binding in.** v89 lines 117, 239.

- Run: As `marks-v-copy` (2): end M5's record by end (a) and delete it, then repair `envoy_session_marks` alone from a backup that still holds it. Then send a late mark of M5's binding at M5's N, and a returned session's first mark under a new binding. In a second run, with the tombstone keep shortened, let fan-out read the tombstone once its keep has passed and hold the tombstone's removal alone in a test hook, after that read and before it builds the purge's batch, while the partition goes on applying marks, until the new binding's first mark has written its live copy over that tombstone; then release the purge.
- Pass: The late mark is answered ended with case `a`, the case of the end that ended M5's record, and M5's N. The new binding's first mark creates its record. In the second run the purge is refused, and the live copy stands beside the new record.
- Negative control: A tombstone that carries N alone: the returned session's first mark is answered ended. A tombstone without the end's case, or one that holds `b` for a record whose end it knew: the late mark's answer names another case. A tombstone purge that expects no revision: the second run's purge erases the live copy, and a later repair of `envoy_session_marks` alone deletes the new record as one with neither a copy nor a tombstone.

**CR7. A repair keeps each restored record's kind.** v89 lines 117.

- Run: Run v89's marks repair (lines 117 to 123): after the backup, the owner applies M1 and ends M2 by its own (b), fan-out writes (c) for M3, and an operator puts (b) for M4 of a retired owner; then repair `envoy_session_marks` alone from that backup.
- Pass: M1 stands; M2, M3 and M4 read ended with cases `b`, `c` and `b`, each at its own N.
- Negative control: A reconcile that restores M2, M3 or M4 as standing, or with another case. (Derived; v89 states no control for this case.)

**CR8. A create's copy write fences a false absence.** v89 lines 151, 252.

- Run: With a tombstone standing, let a lagging follower answer a create's direct get of `markcopy.<sid>` with no message.
- Pass: The leader refuses the copy write's batch, fan-out reads again, and the create acts only once the leader accepts its write; the tombstone is never overwritten unread.
- Negative control: A create whose copy write sets no expectation where its read gave no copy: on the follower's false absence it writes over a standing tombstone that it never read.

**CR9. A tombstone that holds `pending` outlives its keep.** v89 lines 192, 250.

- Run: Let a reconcile's write-back of a create over an older tombstone leave that tombstone holding `pending`, with no record. With the tombstone keep shortened, let it end while the tombstone still holds `pending`, then restart fan-out.
- Pass: Fan-out replaces the tombstone with a key that holds only `pending`, not deleting it, and the restart sets the session's view pending again from that key.
- Negative control: A build that deletes a tombstone that holds `pending` at its keep: after the restart the session is no longer pending before the mark is decided.

**CR10. A repair of `envoy_fanout` alone from before a delete.** v89 lines 195, 233.

- Run: Repair `envoy_fanout` alone from a backup taken before M5's record was deleted.
- Pass: Fan-out writes M5's copy back to its `prior`, or writes M5's tombstone where the copy holds no `prior`, and the record does not come back.
- Negative control: A reconcile that writes a missing record forward whatever store changed: M5 comes back standing.

**CR11. A repair of `envoy_fanout` alone rebuilds the copies.** v89 lines 168.

- Run: Repair `envoy_fanout` alone from an older backup that lacks the copies of some standing records and holds older copies of others. It also holds the tombstone of a session whose tombstone fan-out removed at its keep after the backup, and whose record a later create then wrote.
- Pass: Every copy is written again from its record; no record is deleted, and only ends are written forward. The later record stands, and its copy is rewritten from it over the restored tombstone.
- Negative control: A reconcile that deletes a record with no copy under a new identity of `envoy_fanout` alone, as under a change of `envoy_session_marks` alone: a standing mark ends. (Derived; v89 states no control for this case.) A reconcile that lets a restored tombstone newer than its record delete the record under a new identity of `envoy_fanout` alone: the later record is deleted, and its mark ends.

**CR12. A restored copy of a refused raise.** v89 lines 197, 213.

- Run: With `envoy_session_marks` full, back up `envoy_fanout` between a refused raise's copy and its write-back; free room in `envoy_session_marks`, as `marks-v-copy` (10) does, so that the reconcile's `fanout-fence` put and any forward write would land; then restore `envoy_fanout` alone from that backup.
- Pass: The restored copy is newer than its record; the reconcile writes it back from the record as at a plain start and writes nothing forward; the raise never lands.
- Negative control: A reconcile that, under a new identity of `envoy_fanout` alone, writes the raise forward: the refused raise stands.

**CR13. A forced recovery of `envoy_fanout`.** v89 lines 198, 235.

- Run: Force a recovery of `envoy_fanout` after a lost quorum that keeps M5's record delete in `envoy_session_marks` and loses M5's tombstone.
- Pass: The new identity runs the reconcile, which writes M5's copy back to its `prior`, or its tombstone where the copy holds no `prior`; M5 stays ended.
- Negative control: A reconcile that does not run on the forced recovery's new identity: M5 comes back.

**CR14. A forced recovery of both buckets.** v89 lines 199, 236.

- Run: Force a recovery of both buckets that loses M5's record delete and its tombstone, and in the same run keeps a mark's copy create and loses its record create.
- Pass: M5's record comes back and O1's republished end (stand-in) ends it again; the mark whose record was lost comes back standing.
- Negative control: A tombstone written when both buckets were recovered: it ends a mark that the owner still holds.

**CR15. A crash between the writes, then a repair.** v89 lines 169.

- Run: Crash fan-out between the copy put and the record put of a create, then repair `envoy_session_marks` alone, then restart fan-out.
- Pass: Under the new identity the live copy with no record is taken as applied and lost and written forward.
- Negative control: A reconcile that writes that copy back to its `prior`, as at a plain start, after the new identity of `envoy_session_marks`: the write is lost. (Derived; v89 states no control for this case.)

**CR16. A forward write that the full bucket refuses.** v89 lines 194, 209, 234.

- Run: Repair `envoy_session_marks` so that one copy is newer than its restored record and one restored record must be deleted, with the re-wake interval set to at least three minutes, and raise the limit right after a refused put of the forward write, once the held-reconcile alert has fired, under a test byte limit at which the repair's `reconcile-gen` put and the reconcile's `fanout-fence` and `reconcile-gen` puts land but the record that it writes forward does not, even once the delete has freed the deleted record's bytes: the record written forward holds 64 project keys and a 256-byte title, and the deleted record neither.
- Pass: The reconcile makes the delete first, then the forward write; the full bucket refuses it; it is put again, with a backoff from one second up to one minute, until the raise frees room, and then lands within a minute of the raise. Meanwhile the gate holds, copies go on, and the held-reconcile alert fires after an hour.
- Negative control: A reconcile that gives up the refused forward write, or writes that copy back: a write whose owner was answered applied is lost. A reconcile that puts the refused forward write again only once in each re-wake interval: it lands more than a minute after the raise.

**CR17. A recovery that leaves `envoy_session_marks` empty.** v89 lines 167.

- Run: Recover `envoy_session_marks` empty, with copies standing for standing and ended marks.
- Pass: The reconcile under the new identity writes every record forward from its copy, and partition 0's owner stores the restore wake before it writes `marks-reconciled`.
- Negative control: A reconcile that writes nothing forward into the empty bucket, or stores no restore wake: the standing marks are lost, or an owner's unapplied end is never put again. (Derived; v89 states no control for this case.)

**CR18. Missing identity records at a first start.** v89 lines 203, 237.

- Run: Start fan-out with both `marks-identity` and `fanout-identity` missing and records standing with no copy; then again with `fanout-identity` alone missing.
- Pass: Fan-out writes every copy and deletes no record, in both runs.
- Negative control: A first start, or a start with `fanout-identity` alone missing, that deletes a record: every standing mark ends.

**CR19. A repaired record with neither copy nor tombstone.** v89 lines 204, 238.

- Run: With `envoy_fanout` current, repair `envoy_session_marks` alone from a backup that holds a record with neither a copy nor a tombstone, its tombstone having gone after its keep. Beside it, restore a record of a session whose copy key holds only `pending`.
- Pass: The reconcile deletes the first record and writes no copy. The second is not in this branch: the reconcile settles it by the record's N.
- Negative control: A reconcile under a change of `envoy_session_marks` alone that writes the copy back, or rewrites it from the record, in place of deleting the record: a deleted mark comes back.

**CR20. An unreadable session key holds only its session.** v89 lines 434, 435, 436.

- Run: Under a new identity of `envoy_fanout` alone, make two sessions' keys listed but unreadable: session A's `markcopy.<sid>`, where A's mark ended before `envoy_fanout`'s backup and fan-out deleted A's record after it, so that A has no record and its restored copy holds the ended state and no `prior`; and session B's `mark.<sid>`, while B's record stands beside its live copy, which holds no `prior`; then let both keys read after the reconcile has ended.
- Pass: The reconcile takes no act on A or B until its key reads, records each in `markheld.<sid>`, still records the gate and writes `marks-reconciled`; each later read settles its session by its stored change, "only `envoy_fanout` changed", though the identity records then match: A's copy becomes a tombstone and its record does not come back, and B's mark stands.
- Negative control: A partition that records no gate while the session is `unavailable`: `marks-reconciled` is never written. A reconcile that writes a tombstone over a live copy on a read it could not settle: a standing mark ends. A settle by the identity records: it reads "neither changed" and writes forward a record that it should have tombstoned.

**CR21. A held session beside an ended generation.** v89 lines 132, 378, 392.

- Run: Under a new identity of `envoy_session_marks`, make one session's record unreadable while the reconcile writes the others forward; then let it read. In a variant, hold a session under a new identity of `envoy_fanout` alone while its `markcopy.<sid>` is listed but unreadable and its record stands; keep the key unreadable through a repair of `envoy_session_marks` from a backup that lacks that record and holds no `held.<sid>`, and through that repair's reconcile; then let the key read. In a second variant, let the session's mark have ended and its record have been deleted after `envoy_fanout`'s backup, so that the unreadable restored copy is live, holds no `prior` and has no record beside it, and let the repair's backup lack the record; in a third, let the unreadable restored copy be a tombstone whose version is above that of the session's later standing record, which the repair's backup holds.
- Pass: `held.<sid>` is created before the owner records the gate; `reconcile-gen` reaches `ended` true, and `marks-reconciled` is written, while `held.<sid>` stands; the settle writes the record forward and, once that write is acknowledged, deletes `held.<sid>`, then purges `markheld.<sid>`. In the variant, the repair's reconcile rewrites the session's stored change to a change of both stores and creates its `held.<sid>` again before the owner records the gate, and the later read writes the record forward from the live copy. In the second variant the copy becomes a tombstone and no record is written forward; in the third the record stands and its copy is rewritten from it.
- Negative control: A fan-out that records the gate while the held session has no `held.<sid>`, or deletes it before the settle's write is acknowledged. In the variant, a settle by the first stored change alone: it writes a tombstone over the live copy, and the standing mark ends; a `held.<sid>` not created again: the role service reads the session's record as absent while the session is held. A settle by the union alone: the second variant writes the deleted mark forward as standing, and the third deletes the standing record. A fan-out that puts `ended` true before an owner's last write forward or before every owner key records the gate.

**CR22. A `held.<sid>` with no `markheld.<sid>`.** v89 lines 133, 134, 404.

- Run: Restore `envoy_session_marks` from a backup that holds a `held.<sid>` whose session settled after the backup; separately, start `envoy_fanout` empty while a `held.<sid>` stands, losing its `markheld.<sid>`.
- Pass: The reconcile lists `held.*` across every partition, after its `mark.*` listing, settles each such session by its record and copy, and deletes the marker once they match.
- Negative control: A reconcile that does not list `held.*`: the marker stands for good, and the session stays `unavailable` to the role service.

**CR23. An orphan `held.<sid>` and the minute sweep.** v89 lines 135, 405.

- Run: Pause a deposed owner inside a reconcile, let the new owner settle a session and delete its marker, then let the deposed owner create `held.<sid>` again. In a second run, pause the deposed owner before it creates that session's `markheld.<sid>` and `held.<sid>`, and let it create both once the new owner has settled the session.
- Pass: The owner's minute sweep, outside any reconcile, finds the orphan and deletes it within about a minute. In the second run the deposed owner's create of `markheld.<sid>` is refused, and no `held.<sid>` of that session stands a minute later.
- Negative control: An owner that sweeps no orphan between reconciles: the late marker holds its session until the next reconcile. A `markheld.<sid>` create outside the batch with the owner key: the second run's `markheld.<sid>` lands, the sweep keeps the `held.<sid>` beside it, and the role service answers `unavailable` for that session until a later reconcile settles it by the stale change.

**CR24. `held.<sid>` goes by delete, not purge.** v89 lines 403.

- Run: Settle a held session, then hold the same session again.
- Pass: The owner deletes `held.<sid>` by `STREAM.MSG.DELETE` of its one message after a leader read of the key at that sequence, leaving no marker; the later hold creates `held.<sid>` again at expectation 0.
- Negative control: A fan-out that removes `held.<sid>` by a key-value purge or a delete marker: the purge is refused, or the later create at expectation 0 is refused.

**CR25. A held session decides the generation.** v89 lines 144, 406.

- Run: On a stack whose other marks have all ended, hold a session with no record; then start `envoy_fanout` empty, losing `wake-key`, every copy and the `markheld.<sid>`. In a variant, repair `envoy_session_marks` while an unreadable `wake-key` awaits its purge.
- Pass: The `held.<sid>` makes the never-on test fail, so the reconcile writes a new generation, settles the session with no write and deletes the marker; in the variant the repair's reconcile also writes a new generation.
- Negative control: A build that decides whether a reconcile writes a generation by `wake-key` alone: the reconcile writes forward with no new generation, and the restored older `reconcile-gen` never matches.

**CR26. `reconcile-gen` stands wherever the bucket does.** v89 lines 127, 147, 394.

- Run: Start fan-out where `envoy_session_marks` exists and holds no `reconcile-gen`, and run a provisioned stack with no generation write after that.
- Pass: Partition 0's owner creates `reconcile-gen` at generation 0 with `ended` true, at expectation 0, before any other write of the mark core in that bucket, and `marks-reconciled` names generation 0.
- Negative control: A fan-out that leaves `reconcile-gen` absent in a bucket that exists: the role service's read of a session with no `mark.<sid>` and no `held.<sid>` gets `404 No Results` with no fence.

**CR27. A restore leads to a higher generation.** v89 lines 128, 376.

- Run: Restore `envoy_session_marks` from a backup taken after generation g's reconcile ended; the restore's stand-in puts `reconcile-gen` at g with `ended` false under its hold.
- Pass: The reconcile puts g + 1 with `ended` false, writes `marks-reconciled` naming no marks identity and g + 1, and, once every owner key records the gate, puts g + 1 with `ended` true and then writes `marks-reconciled` naming the identities and g + 1.
- Negative control: A fan-out that writes `marks-reconciled` with a new generation before it puts `reconcile-gen`.

**CR28. The generation that a settle with no forward write names.** v89 lines 391, 409, 410.

- Run: Run the never-on settle where `reconcile-gen` is absent and where it holds g with `ended` false; run the before-buckets branch after a repair rehearsed while `envoy_session_ends` or a reader durable is missing; run a stack where `envoy_session_marks` exists and `envoy_session_ends` does not.
- Pass: `marks-reconciled` names the generation that `reconcile-gen` holds, 0 where it is absent, and a `reconcile-gen` with `ended` false is first put to the same generation with `ended` true.
- Negative control: A settle that names another generation, or leaves `ended` false: the role service fails its test and answers `unavailable` for good.

**CR29. An identity record that cannot be read.** v89 lines 348, 349.

- Run: Make `marks-identity` listed but unreadable during a reconcile under a change of `envoy_session_marks`, then let it read.
- Pass: It answers `unavailable`, never changed or unchanged; the reconcile takes no branch, deletes and writes forward nothing, reads it again once a minute, exports 1 on that key's series, and the hour rule fires; once it reads, the reconcile settles every session and writes `marks-reconciled`.
- Negative control: An identity record taken as changed, as unchanged, or never read again: the wrong branch, or no `marks-reconciled`. No series or no rule for it: every partition is held with no alert.

**CR30. The remedy for an unreadable identity record in `envoy_fanout`.** v89 lines 350, 351, 352, 353.

- Run: Keep `marks-identity` unreadable until its alert has stood an hour.
- Pass: Fan-out purges the key, with no repair of `envoy_fanout`; before the reconcile, partition 0 puts a higher `reconcile-gen` with `ended` false and writes `marks-reconciled` naming no marks identity; it counts only gate records of that generation; it stores the restore wake before it writes `marks-reconciled` again for both identities.
- Negative control: A repair of `envoy_fanout` as the remedy: the copies roll back. A purge that leaves `marks-reconciled` naming the unchanged identities: no partition is gated while records are written forward. A partition 0 that counts a gate record of an earlier generation: `marks-reconciled` comes before the sessions are settled. A purge with no restore wake: a record written forward stands with no owner's end.

**CR31. The gate record across takeovers, restarts and damage holds.** v89 lines 200, 354, 355, 356.

- Run: Take a partition over, and restart partition 0's owner, inside a reconcile under a new identity; hold one partition for damage; let a session be held when the takeover comes.
- Pass: The new owner runs its partition's reconcile again, settles the held session by its stored change and records the gate again; partition 0 keeps the generation that `reconcile-gen` holds with `ended` false; the damaged partition records the gate under its term; `marks-reconciled` is written once every owner key records the gate.
- Negative control: The held sessions kept as a list in the owner key: the contender drops it. A partition held for damage that records no gate: `marks-reconciled` is never written. A takeover that carries the old gate record without its own reconcile: the held session is never settled.

**CR32. Fan-out's fence against a replica added after the hold.** v89 lines 149.

- Run: After a restore of `envoy_session_marks`, add a replica after the hold lifts and let it answer the reconcile's first reads from a point between the restored messages and the restore's put.
- Pass: The reconcile's F, the sequence of its `fanout-fence` put, refuses those answers, and it reads again until an answer reaches F; `marks-reconciled` and the restore wake come only from such reads.
- Negative control: A reconcile that accepts the added replica's answer below F: it takes restored records that lack the restore's put as current and writes `marks-reconciled` from them. (Derived; v89 states no control for this case.)

**CR33. Trace TR-R.** v89 lines 136, 388.

- Run: Let a follower in mid catch-up answer one of fan-out's leader reads, a filtered `STREAM.INFO` naming the new leader and listing that leader among its replicas, with a count of 0 for a key the leader holds.
- Pass: Fan-out refuses the answer and reads again.
- Negative control: A leader test that accepts an answer whose `cluster.leader` names a server that its `cluster.replicas` also lists.

**CR34. A partition lists only its own keys in `envoy_fanout`.** v89 lines 141, 263, 264.

- Run: Run a partition's reconcile that lists its sessions' `markcopy.*` and `markheld.*` through #9133's pager, with other partitions' keys present and one page whose `last_seq` is below the partition's own last acknowledged write.
- Pass: The partition keeps only its own sessions' keys, refuses that page and reads it again.
- Negative control: A listing that takes other partitions' keys. A listing that accepts a page below the partition's own last acknowledged write.

**CR35. The no-head fence across a restore of `envoy_context_records`.** v89 lines 142, 262.

- Run: Restore `envoy_context_records` from an older backup, then mark a session with no context.
- Pass: Fan-out drops its held revision with the old identity, fences the no-head listing at a leader `STREAM.INFO` read first, and refuses the mark `not_owner` once the leader confirms no live head.
- Negative control: A no-head fence kept across the restore: the session gets no answer until the new log passes the old revision.

**CR36. A mark decided before the gate outlives the batch bound.** v89 lines 186.

- Run: As `marks-v-copy` (7), but let a mark decided before the gate have a record write whose answer the store holds past the checkpoint batch bound.
- Pass: The checkpoint advances below that mark's source until the bound; there the mark is settled with no answer and the checkpoint passes it; the owner's retry of the same N decides it once the gate opens.
- Negative control: A checkpoint held below that source past the batch bound: the partition stops behind a write to the mark store. (Derived; v89 states no control for this case.)

**CR37. A pending session keeps its contexts and its wakes.** v89 lines 187, 243, 244.

- Run: Decide a session's mark and hold its write's outcome; keep the session without presence past fan-out's absence bound, with copies waiting.
- Pass: Its absence retirements stop while the view is pending, and its wakes are still stored and re-stored.
- Negative control: A build that still retires the pending session's contexts for absence. A build that stops its wakes.

**CR38. A session hold does not stop the partition.** v89 lines 193, 229.

- Run: As `marks-v-mail` (2b), with copies for the partition's other sessions stored while the marked session's writes below P are held.
- Pass: The other sessions' copies are stored and their checkpoints move throughout; the marked session's mark applies at once.
- Negative control: A mark that waits for the session hold's writes below P: its partition stops.

**CR39. A key that holds only `pending` under new identities.** v89 lines 190, 248.

- Run: Refuse a create with no `prior` and no record, crash before the write-back, and restart, so the reconcile's write-back leaves a key that holds only `pending`. Then give `envoy_session_marks` a new identity; then give `envoy_fanout` alone a new identity.
- Pass: The first reconcile writes nothing forward from the key, the second writes no tombstone over it, and each sets the session's view pending again from it.
- Negative control: A build that reads the key as a live copy: it writes it forward, or tombstones it.

**CR40. A record beside a key that holds `pending` is settled by its N.** v89 lines 191, 249.

- Run: Leave a key that holds only `pending` from a reconcile's write-back of a create with no `prior`. Let the deposed create of that N land and the reconcile of a second restart meet it first; separately, let that reconcile meet a record of a later N of that owner.
- Pass: Each writes the copy from the record, which removes `pending`; the core decides the mark from the record, applied where a live head names the owner and binding and no end of that N stands, otherwise ended; the reconcile does not set the view pending again.
- Negative control: A build that sets the view pending again beside a record of the pending N or of a later N: the session waits on a re-read for a mark its record already settles.

**CR41. A raise's pending view across two restarts.** v89 lines 189.

- Run: Restart fan-out twice before a written-back raise is decided; then, for the raise and for a create over an older tombstone, send `retire` after the second restart, once the heads view holds the retirement.
- Pass: The second reconcile finds the raise's copy no newer than its record and sets the view pending again from `pending` until the replay, the owner's retry or the leader re-read decides it. `retire`'s hook takes each view set again from `pending` as of the written-back kind and decides it at once with case `m`, copy first, by compare-and-set at the revision it read, ends the view, stores the answer and reports done.
- Negative control: A build that drops `pending` from the raise's copy at its write-back: after the second restart the session is no longer pending, and its contexts retire for absence before the mark is decided. (v89 line 247 states it for creates.)

**CR42. Ends and `retire` at a plain start wait for the reconcile.** v89 lines 176, 221.

- Run: Restart fan-out, with no takeover, while a session's create has a copy and no record and the old process's put of that record is in flight. Let the owner's end (a) for that N arrive, and in another run a `retire` for the session once the heads view holds its retirement; each once before the reconcile's listing of `markcopy.*` returns and once after it, before the session is settled.
- Pass: The end waits until the reconcile has written the copy back and set the view pending, then lands by the fenced ended write, so the record stands ended (a) at N; `retire`'s hook reports not done until then and then decides the written-back view at once with case `m`; the old process's create never stands.
- Negative control: A build that applies the end, or decides `retire`'s end (m), at the plain start before the listing returns, or after it and before the session is settled: the old process's create lands and stands.

**CR43. A refused create's deposed twin and the owner's end (a).** v89 lines 172, 219.

- Run: Refuse a create with no `prior`, so its write-back purges the copy key and answers `refused: full`; let the owner retry the same N, so that the partition writes the copy again, a write that follows the purge, and puts the record; take the partition over while that create is in flight and before the replay of the retry's source, the deposed owner's checkpoint having passed it at the batch bound; the owner has put end (a) for that N; let the deposed create land at revision 0 before the new owner's fenced write. In a second run, with no end (a), pause the deposed owner after its record write is refused and before its purge of the copy key; take the partition over, free room, let the new owner apply the owner's retry of that N, and then let the deposed owner go on.
- Pass: The takeover's reconcile lists the copy key that the retry wrote and sets the session's view pending; the stored end (a) of that N decides the view; the new owner's fenced write of the record ended by (a), at revision 0, is refused because the deposed create landed, and the leader read that follows finds that record and decides the mark under the end: it writes the record ended by (a) at the revision it read; the mark is answered ended, never applied first. In the second run the deposed owner's purge is refused, and the copy still equals the applied record.
- Negative control: A new owner that, finding the deposed create landed, answers it applied rather than deciding it under the stored end (a) of that N: the owner gets an applied answer for an N it ended, and the case fails. A purge of the copy key that is neither a compare-and-set nor in the batch with the owner key: the second run's purge removes the applied mark's copy, and a repair of `envoy_session_marks` alone then deletes its record as one with neither a copy nor a tombstone.

**CR44. A deposed raise against a stored end (a).** v89 lines 173.

- Run: Take a partition over and write back a refused raise while the deposed owner's raise of the same N is in flight; the owner's end (a) for that N is stored.
- Pass: The new owner keeps the session pending, re-reads the record at the leader with a backoff from one second up to one minute while wakes are still stored, and writes end (a) by compare-and-set at the revision it read; the deposed raise is refused; the record stands ended (a) at N.
- Negative control: A takeover that fences a written-back create but not a raise: the deposed raise lands and the record stands raised. (Derived; v89 states no control for this case.)

**CR45. `first_wake_owed` after a crash or a lost answer.** v89 lines 129, 398, 421.

- Run: Crash partition 0's owner between the first create of `wake-key` and the restore wake; separately, lose the create's answer.
- Pass: The next owner of partition 0 reads `first_wake_owed` set, stores the restore wake on every lane that `ENVOY_FANOUT_OWNER_LANES` names, and only then clears the flag.
- Negative control: No restore wake when `wake-key` is first created, or none after the crash, or the flag cleared before the wake is stored on every lane: a mark not decided during the rolling turn-on is never put again.

**CR46. Which restores and starts owe a restore wake.** v89 lines 130, 131, 365, 399, 400, 401.

- Run: Restore `envoy_fanout` alone from a backup whose `wake-key` has `first_wake_owed` clear, and from one taken between the key's create and its wake, with the flag set; start `envoy_fanout` empty; purge an unreadable `wake-key` after its hour.
- Pass: The restore with the flag clear stores no restore wake; the one with the flag set stores it again and clears the flag; the empty start's and the purge's re-created keys have the flag set and store exactly one wake each.
- Negative control: A wake after the restore with the flag clear, or more than the one owed wake: every owner republishes for nothing. A build that ignores a restored flag that is set: the owed wake is never stored. A re-created key with no flag: marks not decided while the key was missing are never put again.

**CR47. A planted `wake-key` with the flag set under `none`.** v89 lines 402.

- Run: Plant a `wake-key` with `first_wake_owed` set while the setting reads `none`.
- Pass: Fan-out stores no wake.
- Negative control: A fan-out that stores a wake for that key.

**CR48. An unreadable `wake-key`.** v89 lines 158, 413, 423.

- Run: Make `wake-key` listed but unreadable while the setting names the marks-on object; then again under `none`.
- Pass: Row 15's hour alert names it. With the object named, fan-out purges it after the hour and partition 0 creates it again with `first_wake_owed` set. Under `none`, fan-out removes nothing, raises `planted_key`, and holds as for a listed `wake-key` under `none`.
- Negative control: No alert, or no purge: every partition waits on it with no alert. A purge under `none`: on a stack whose `none` is stale nothing creates the key again, and real mark-family keys are taken as planted.

**CR49. One stored key for every wake id.** v89 lines 424.

- Run: Let two owners of partition 0 race to create `wake-key`, so one create is refused, while partitions meet copies that need wakes before the key reads.
- Pass: No partition sets a wake id before the key reads; the refused creator reads the stored key and uses it; each wake is stored once.
- Negative control: A partition that sets a wake id before the key reads, or keeps its own key after a refused create: two owners key one wake differently, and the stream keeps both copies.

**CR50. A lapse wake after a copy wake reaches the owner.** v89 lines 143.

- Run: Store a copy wake while the session's presence stands, then let the presence lapse with the same lowest unhandled record.
- Pass: The lapse wake is stored under its own id and reaches the owner.
- Negative control: A lapse wake that takes the copy wake's id: ENVOY_NOTIFICATIONS drops it as a repeat (v89 line 253).

**CR51. The restore wake comes before the records that close a change.** v89 lines 428.

- Run: Crash partition 0's owner after it stores the restore wake and before it writes `marks-reconciled`; separately, after the wake for a new identity of `envoy_session_ends` and before the `ends-identity` records.
- Pass: The change stays visible after the restart, and the wake is stored again.
- Negative control: `marks-reconciled` or `ends-identity` written before the wake, with a crash between: the wake is never stored.

**CR52. The ends rule and the `answered` keys under a new identity of `envoy_session_ends`.** v89 lines 360, 361, 429.

- Run: Start `envoy_fanout` empty while `envoy_session_ends` was recovered too. In a second run, with `envoy_fanout` current, recover `envoy_session_ends` alone from a backup while `answered` keys of the earlier identity stand, one of them naming in its `end_seq` the sequence at which the recovered stream then stores an unanswered put of the same end key, with that key's earlier keep passed. In a third run, let a walk read an `answered` key, then, before the next walk and before that key's keep ends, recover `envoy_session_ends` alone so that an unanswered put of the same end key lands at that key's `end_seq`.
- Fourth run: Without changing either store identity, answer an owner's end (a) and let a walk schedule its deletion. Before that keep ends, replace the same owner key with end (b) of the same N and let fan-out answer it. Hold the next periodic walk in a fixture until the first answer's scheduled deadline passes. Then release the walk and observe the replacement end through its own keep.
- Pass: The missing `ends-identity` in `envoy_fanout`, beside a differing record in `envoy_session_marks`, is a change: the restore wake is stored; every `answered` key of the earlier identity is purged before either `ends-identity` record is written; no end is answered under an identity that both records do not name; an earlier-identity key counts as unanswered. In the second run every `answered` key of the earlier identity is purged before either `ends-identity` record is written and before any end is answered, and the unanswered end key at the named sequence is answered, never deleted unanswered. In the third run that put is answered and stands until its own keep has passed.
- Fourth run pass: The old timer changes neither the replacement end nor its newer `answered` tuple. Both remain until the keep measured from the new answer expires. The replacement end is then deleted and its matching answer removed.
- Negative control: An empty start that reads its own missing `ends-identity` as no change: the wake is lost. An answer before the purge: old and new keys stand together. A key read without its `ends_stream_id`: in the second run the walk finds the new put of that end key at the old key's `end_seq`, past the old keep, and deletes it unanswered. A delete between walks by the last walk's read alone: the third run deletes that put at the old key's keep, before its own keep has passed.
- Fourth run control: A timer that checks only stream identity, not the fresh answer tuple, purges the replacement answer when its old sequence is absent. The replacement end then misses cleanup at its own keep, so the run fails.

**CR53. A repair of `envoy_session_marks` alone wakes the owners.** v89 lines 201.

- Run: Put an owner's end key before a repair of `envoy_session_marks` alone, unapplied, so the copy lacks it; repair; let the owner's stand-in republish at the restore wake.
- Pass: Partition 0's owner stores the restore wake after the reconcile; fan-out applies the republished end, and the mark ends.
- Negative control: A fan-out that stores no restore wake after a reconcile under a new identity of `envoy_session_marks` alone: the owner's stand-in is not woken and republishes nothing, and the case fails on the restore wake, though the end still applies from its stored key when the end reader reads it again. (Derived; v89 states no control for this case.)

**CR54. A never-on stack gets no mark key.** v89 lines 367.

- Run: On a stack whose marks setting has never been on and whose marks-on object reads absent, put an end key. Rehearse a repair of `envoy_session_marks` whose backup holds an undecodable `mark.<sid>`, and run its reconcile.
- Pass: Fan-out writes only `marks-reconciled`, `reconcile-gen`, the four identity records and `fanout-fence`: no `answered` key for the end key and no `markheld` for the undecodable record; and the turn-on read passes once INFRA-7052's held purge has deleted the planted record that the read names.
- Negative control: A fan-out that writes `wake-key`, `markheld`, repair-count or `answered` keys while the marks-on object reads absent: the first turn-on is refused for good.

**CR55. A mark met before `wake-key` reads.** v89 lines 368, 370.

- Run: During a rolling turn-on, let a partition whose flag is on meet a mark before partition 0's owner has created `wake-key`, with the owner listed in `ENVOY_FANOUT_OWNER_LANES` and the start guard answered; then a repair.
- Pass: The partition applies nothing and does not stop; the mark gets no answer and is settled, but for `refused: full` where the bucket is full (spec Decision 3); the owner's retry decides it once `wake-key` reads.
- Negative control: A partition that applies the mark: its record stands while partition 0's owner, still off, stores no restore wake for it after a repair. A partition that stops at the mark.

**CR56. An owner whose flag is off keeps the work.** v89 lines 369.

- Run: With `wake-key` standing, move partition 0 by a takeover onto a replica whose flag is off, then repair `envoy_session_marks`. Repair it again with two restored standing records in another partition. Take that partition over midway through its window, then let the owner touch one record before the original window closes. In a third run, repair an empty marks bucket after object creation but before any marks flag turns on, with no `wake-key`, record or copy.
- Pass: In the first run the new owner reconciles, stores the restore wake and writes the counts. The summed report names the repair identity and the partitions' summed counts. Its `closed_at` is within one `topology.RepairReportPoll` of the last window's close, with the re-wake interval longer than the poll. In the second run the new owner preserves `window_start`; its `untouched` is 1 and the same close bound holds. In the third run each partition stores its settle completion time as `window_start` and closes a zero-count report under the same timing rules. Partition 0 sums it within one poll of the last close. No `wake-key` or restore wake is created.
- Negative control: An off-flag owner skips the work: restored marks receive no wake. Partition 0 polls only once per re-wake interval: the report misses its close bound. A takeover closes early: `untouched` is 2. A takeover restarts the window: the report misses its close bound. An empty repair waits for a restore wake: its report never closes.

**CR57. The first rollout onto a never-on stack.** v89 lines 164, 419.

- Run: Roll the mark work onto a never-on stack while an owner of an older release holds a partition.
- Pass: Partition 0 writes the identity records and `marks-reconciled` without waiting for that owner's key, and the partitions that new replicas take are not gated.
- Negative control: A new owner that waits for the older release's owner key: the partitions that new replicas take hold the gate's acts for the whole rollout.

**CR58. A planted `markcopy.<sid>` under `none`.** v89 lines 153, 373, 375, 414.

- Run: Before the first rollout, plant a `markcopy.<sid>` in `envoy_fanout`, with the setting `none` and both mark buckets and the readers in place.
- Pass: Fan-out creates no `wake-key` and no `mark.<sid>`, raises `planted_key` naming the key with its revision, removes nothing, and lets the settle run with no gate, writing `marks-reconciled`.
- Negative control: A fan-out that creates `wake-key` or writes `mark.<sid>` forward from the planted copy. A fan-out that removes the planted key itself. A planted key that stops the settle.

**CR59. A planted `wake-key` and copy under `none`, with no record.** v89 lines 155, 411, 412.

- Run: Plant a `wake-key` and a `markcopy.<sid>`, with the setting `none` and no `mark.*` record; send a mark; then let INFRA-7052's held purge stand-in remove both keys.
- Pass: Fan-out raises `planted_key`, removes neither key, creates no `mark.<sid>`, applies no mark, and runs with no gate; the mark gets `refused: off` only in spec Decision 3's cases, and otherwise no answer. After the purge fan-out runs as on a never-on stack.
- Negative control: A fan-out that holds the gate there: no context retires for absence until the held purge runs. A fan-out that applies the mark.

**CR60. A stale `none` on a stack that has marks.** v89 lines 156, 159.

- Run: With `wake-key`, copies and `mark.*` records standing, set the setting to `none`; then again after a held restore that left `envoy_session_marks` absent.
- Pass: Fan-out purges nothing, holds the gate and raises `planted_key`, in both runs.
- Negative control: A fan-out that takes the keys as planted and runs with no gate: marks are decided against a state it cannot read. (Derived; v89 states no control.)

**CR61. A stale `none` on a stack whose marks have all ended.** v89 lines 157.

- Run: With `wake-key`, tombstones and `answered.*` keys standing and no `mark.*` record, set the setting to `none`; send a late mark of an ended binding.
- Pass: Fan-out purges nothing, applies no mark, gives the late mark `refused: off` only in spec Decision 3's cases and otherwise no answer, and stores copies with the 72-hour age.
- Negative control: A fan-out that purges a key, or applies the late mark. (Derived; v89 states no control.)

**CR62. Planted keys where a bucket or the ends store is missing.** v89 lines 160, 161.

- Run: Plant a `wake-key` on a stack whose mark buckets are not provisioned and with no `marks-identity`, setting `none`; separately, plant a `wake-key` and a `markcopy.<sid>` where `envoy_session_marks` exists and `envoy_session_ends` does not.
- Pass: Fan-out raises `planted_key`, removes nothing and runs with no gate; marks get `refused: off` only in spec Decision 3's cases and otherwise no answer; in the second run it takes the `mark.*` listing from `envoy_session_marks`' stream info, finds no record, and runs with no gate.
- Negative control: A fan-out that holds the gate in either run. (Derived; v89 states no control.)

**CR63. A real copy after an empty start, with the object present.** v89 lines 162, 415.

- Run: After an empty start, leave a real `markcopy.<sid>` with no record and no `wake-key`, with the marks-on object present.
- Pass: Fan-out creates `wake-key` and writes the record forward.
- Negative control: A real key, with the object present, taken as planted.

**CR64. The before-buckets branch.** v89 lines 163, 165, 371, 416, 417, 418.

- Run: Deploy for the first time a release that declares `ENVOY_MARKS_ON_OBJECT`, rendered `none`, on a stack with no mark bucket; store copies for marked and unmarked sessions; keep a session without presence past fan-out's absence bound. Then start `envoy_fanout` empty after a held restore that left `envoy_session_marks` absent, with the marks-on object present.
- Pass: The first run takes the before-buckets branch and holds no gate; copies are stored with `Nats-TTL: 72h`, checkpoints move, contexts retire for absence and wakes go on. The second run does not take the branch: it holds as spec Decision 3 says.
- Negative control: A release that reads `none` as a failed read: its first deploy holds the gate for good. A branch that stops copying, absence retirements or wakes. A branch taken while the object exists: every mark is refused on a stack that has marks.

**CR65. `envoy_session_marks` without `envoy_session_ends`.** v89 lines 166, 372.

- Run: Run a stack where `envoy_session_marks` exists and `envoy_session_ends` does not.
- Pass: Partition 0 writes `marks-reconciled` naming both identities and the generation that `reconcile-gen` holds.
- Negative control: A fan-out that writes no `marks-reconciled` there: the role service answers `unavailable` for good.

**CR66. End keys put before the turn-on.** v89 lines 327, 422.

- Run: Put an owner's end key, and an `.op` key that passes the header rule, before the turn-on, and keep them unanswered past `EndKeyKeep`; then let `wake-key` be created.
- Pass: Neither is deleted by age; the end reader is reset when `wake-key` first reads and answers both.
- Negative control: An end reader not reset when `wake-key` first reads: an end that stood before the turn-on is never answered, and its mark stands.

**CR67. Every answer echoes its request.** v89 lines 300, 323, 331, 335, 339, 344.

- Run: Stop fan-out; put an operator's (b) of N and then the owner's (a) of N; start fan-out. Separately: hold an owner's (a) of N, replace it by (b) of N, and deliver a delayed answer to (a); re-mark at N+1 on a restore wake and deliver a late answer to the mark of N.
- Pass: Fan-out applies (b) and answers each key with its own echo (key, binding generation, N, case), each reporting "ended (b)"; the delayed answer echoes (a); the late mark answer echoes the mark's key, binding generation, N and publication id. The owner's stand-in clears only the request each echo names.
- Negative control: An answer that echoes the record's case (c) in place of the request's (a). An answer to a mark that echoes no key.

**CR68. Answers at an ended record, a tombstone, and no record.** v89 lines 324, 328, 329, 340.

- Run: End a mark by (c) and send an end of N; delete a record and send an end of N while its tombstone stands; send an end after the tombstone has gone.
- Pass: The answers echo each end and report "ended (c)", "removed" with the tombstone's binding generation and N, and "absent".
- Negative control: A fan-out that sends no answer at a tombstone, or where the session has no record and no copy: the owner holds its end for good.

**CR69. Stale answers.** v89 lines 332, 333, 334, 342.

- Run: Send an owner's end (a) of 7 to a standing mark of 8 of its binding; an end whose binding matches neither the record nor a context of that binding; a mark of N to a standing mark of N+1.
- Pass: Each answer is "stale" and echoes its request: the end (a) of 7 with "standing at 8"; the other binding; the mark's key, binding, N and publication id with "standing at N+1".
- Negative control: An answer that names the record's N and binding in place of the echo.

**CR70. No end answer before the reconcile, for a record that a repair lost.** v89 lines 330, 341.

- Run: Repair `envoy_session_marks` alone from a backup that lacks a standing record whose live copy stands, and send an end for that session before `marks-reconciled`.
- Pass: No answer comes before `marks-reconciled`; after the reconcile writes the record back, the end is answered against it.
- Negative control: A fan-out that answers the end before `marks-reconciled` and reports "absent": the owner clears an end it still needs, and the mark comes back standing.

**CR71. The `answered` walk.** v89 lines 358, 359.

- Run: Crash fan-out between an end key's delete and its `answered` key's purge. Separately, restore `envoy_fanout` from a backup holding `answered` keys whose end keys were deleted afterward; make one delete fail. In a third run, with the re-wake interval set to at least three minutes, answer an end, stop the partition's process before its keep expires, and start it after expiry without changing either stream identity. Start before the next periodic walk would be due. Hold the activation walk's `answered` listing in a fixture, allow the end reader's answer path to run, and observe that it cannot answer while the walk is held. Release the listing and finish activation. Repeat this third run with a partition takeover instead of a process restart: stop the old owner before the keep expires, and let a running replica take the partition only after expiry.
- Pass: Each partition walks at every start and takeover before answering any end, then once per re-wake interval. The walk removes an answer whose end key is gone and retries a failed removal at its next walk. In both third-run variants no answer is stored while the activation walk is held. After release, the walk removes the expired end and its answer before the end reader can answer that key again; cleanup completes within one minute of the release.
- Negative control: A walk driven only by end keys never finds the orphan answer. Omitting the start or takeover walk leaves the corresponding third run's expired key until the periodic interval. Letting the end reader answer while the activation walk is held resets that key's keep and violates the held-walk observation. Each fails the run.

**CR72. Answering again after a restore.** v89 lines 184, 364.

- Run: Restore `envoy_fanout` from a backup that lacks the later `answered` keys; separately, restore `envoy_session_ends` from a backup that brings back an answered end key of an ended record.
- Pass: Fan-out answers each standing end key again and the keep counts from the new answer; the restored key's keep then ends after the record's own `EndKeyKeep`, and the record waits for fan-out's delete of that key, then goes.
- Negative control: No answer again after the restore: the end keys answered after the backup are never deleted.

**CR73. The reconcile's tombstone takes a case.** Copy rules, "Where the copy exists and the record does not"; spec v18 component 5.

- Run: End a record by end (a) and delete it; then restore `envoy_fanout` alone from a backup whose copy shows that record ended. Separately, end and delete a record, then restore `envoy_fanout` alone from a backup whose copy shows it standing. After each reconcile, send a late mark of that binding at the record's N.
- Pass: Each reconcile writes a tombstone. The first holds case `a` and the record's N, and its late mark is answered ended with case `a` and that N. The second holds case `b`, and its late mark is answered ended with case `b` and that N. Each tombstone's `deleted_at` is the reconcile's time.
- Negative control: A reconcile that writes no tombstone: the late mark creates a record. A reconcile that writes a fixed case: the first run's answer names `b`, not `a`.


Content: sha256:437c5764cd06a7f2963502ab679fa8786a58c0de4d8276f48af8e02ee8abc0db
