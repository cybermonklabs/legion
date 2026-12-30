# Rolling back a listener that asks Dispatch who may receive an item

A listener of this release reads whether anything in Dispatch is private from the key `answer` of the bucket `envoy_privacy_answer`.
While the answer is `open`, or none was ever stored, it delivers Dispatch's items as an earlier listener does.
While it is `restricted`, it asks Dispatch about each item before it gives the item to a session.
An earlier listener reads no answer and asks nobody: it can give a session the text of an issue that the session's credential may not read.

**While the stored answer is `restricted`, roll no listener back below this release.**

1. Read the stored answer on the hub: `nats kv get envoy_privacy_answer answer`.
   Where there is no bucket or no key, or the answer is `open`, go to step 3.

2. Where it is `restricted`, make every project public, lift the limit of every limited person, and wait until the answer reads `open`.
   Only Dispatch writes the answer, and it writes `open` once nothing is private.
   Never write it by hand: Dispatch's items would then reach every session that follows their topic.

3. Let the store of waiting items empty: read `nats stream info KV_envoy_waiting_items` until it holds no message.
   A listener of an earlier release gives none of them back, and they have no expiry, so what is left there stays until a listener of this release runs again.

4. Roll back the listeners, in any order.
   A listener that stays on this release and one that went back can serve one hub at the same time while the answer is `open`.

5. Leave the buckets and the grants of the [session-access service](../../../packages/envoy/ARCHITECTURE.md#session-access) and of the [waiting-items store](../../../packages/envoy/deploy/README.md#waiting-items-store) in place.
   A listener of this release that runs without the session-access grants holds Dispatch's items, and one without the waiting-items grants stores none of them.

The listeners change no database, so their rollback has no migration to undo.
A rollback of Dispatch leaves the columns of migration `20261229093000_delivery_intents_unanswered` in place.
An earlier Dispatch reads none of them and counts every hour since a post's write toward the 24 or 72 hours of its delivery, so a post that waited longer for a missing answer settles `failed` at once.

On this release an item whose answer is missing does not run out.
A listener moves an item to a session into `envoy_waiting_items` an hour before the 72-hour age of `ENVOY_NOTIFICATIONS`, and a role's copy ten minutes before its window ends: one hour by default for a comment or message, and the third of three one-hour windows for an event.
Within about 30 seconds of the answer's return, the cluster listener that holds its machine id's delivery lease gives the item back, with no new registration or role claim.
An item that no listener could store, because its hub lacks the bucket or the grant, ends at those limits.
An item that still waits on the stream or a role's lane when the listeners go back stays there, and an earlier listener delivers it if those limits have not passed.
Dispatch marks a comment or message that ended so as failed and does not send it again by itself: it needs its normal explicit retry.
