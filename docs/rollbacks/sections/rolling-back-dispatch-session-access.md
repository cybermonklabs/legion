# Rolling back a listener that asks Dispatch who may receive an item

A listener of this release reads whether anything in Dispatch is private from the key `answer` of the bucket `envoy_privacy_answer`.
While the answer is `open`, or none was ever stored, it delivers Dispatch's items as an earlier listener does.
While it is `restricted`, it asks Dispatch about each item before it gives the item to a session.
An earlier listener reads no answer and asks nobody: it can give a session the text of an issue that the session's credential may not read.

**While the stored answer is `restricted`, roll no listener back below this release.**

1. Read the stored answer on the hub: `nats kv get envoy_privacy_answer answer`.
   Where it is `open`, go to step 3.
   Where there is no bucket or no key, the hub alone does not show that nothing is private, since a key that was lost reads the same as one that was never stored.
   Go to step 3 only where Dispatch shows that every project is public, no person is limited and its row rules are switched off, or where no Dispatch of this deployment ever wrote the answer.

2. Where it is `restricted`, make every project public, lift the limit of every limited person, switch Dispatch's row rules off, and wait until the answer reads `open`.
   Only Dispatch writes the answer, and it keeps `restricted` as long as one of the three stands, so the row rules alone keep it there while everything is public.
   Never write it by hand: Dispatch's items would then reach every session that follows their topic.

3. Let the store of waiting items empty: read `nats stream info KV_envoy_waiting_items` until it holds no message.
   A listener of an earlier release gives none of them back, and they have no expiry, so what is left there stays until a listener of this release runs again.

4. Wait until no message is left that a role's kept lane passed over while its holder could not be given it.
   Do this after step 3, because the store gives a role's message back to that role's lane.
   A lane's cursor lists those messages (`passed`), and an earlier listener drops the list at its first write of the cursor: they then leave the stream with no delivery and no notice.
   While the answer is `open`, a listener of this release delivers or ends each of them within an hour, or within the keep time that its sender asked for.

5. Roll back the listeners, in any order.
   A listener that stays on this release and one that went back can serve one hub at the same time while the answer is `open`.

6. Leave the buckets and the grants of the [session-access service](../../../packages/envoy/ARCHITECTURE.md#session-access) and of the [waiting-items store](../../../packages/envoy/deploy/README.md#waiting-items-store) in place.
   A listener of this release that runs without the session-access grants holds Dispatch's items, and one without the waiting-items grants stores none of them.

The listeners change no database, so their rollback has no migration to undo.
A rollback of Dispatch leaves the columns of migration `20261229093000_delivery_intents_unanswered` in place.
An earlier Dispatch reads none of them and counts every hour since a post's write toward the 24 or 72 hours of its delivery, so a post that waited longer for a missing answer settles `failed` at once.

On this release an item whose answer is missing does not run out.
A listener moves an item to a session into `envoy_waiting_items` an hour before the 72-hour age of `ENVOY_NOTIFICATIONS`, and a role's copy ten minutes before its window ends: one hour by default for a comment or message, and the third of three one-hour windows for an event.
Within about 30 seconds of the answer's return, the cluster listener that holds its machine id's delivery lease gives the item back, with no new registration or role claim.
An item that no listener could store, because its hub lacks the bucket or the grant, ends at the 72-hour age.
An item that still waits on the stream or a role's lane when the listeners go back stays there, and an earlier listener delivers it if that age or its window has not passed.
Dispatch marks a comment or message that ended so as failed and does not send it again by itself: it needs its normal explicit retry.
