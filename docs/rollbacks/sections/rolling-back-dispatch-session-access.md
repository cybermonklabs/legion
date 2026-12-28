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

3. Roll back the listeners, in any order.
   A listener that stays on this release and one that went back can serve one hub at the same time while the answer is `open`.

4. Leave the bucket and the grants of the [session-access service](../../../packages/envoy/infra/docs/nats-permissions.md#dispatch-session-access-service) in place.
   A listener of this release that runs without them holds Dispatch's items.

The release changes no database, so there is no migration to undo.
An item that waited on the hub for Dispatch's decision stays there, and a listener delivers it after the rollback if its time has not run out: 72 hours for a session's item, and one hour by default for a comment or message kept for a role.
