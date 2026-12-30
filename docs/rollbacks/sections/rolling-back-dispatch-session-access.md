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

3. Wait until no message is left that a role's kept lane passed over while its holder could not be given it.
   A lane's cursor lists those messages (`passed`), and an earlier listener drops the list at its first write of the cursor: they then leave the stream with no delivery and no notice.
   While the answer is `open`, a listener of this release delivers or ends each of them within an hour, or within the keep time that its sender asked for.

4. Roll back the listeners, in any order.
   A listener that stays on this release and one that went back can serve one hub at the same time while the answer is `open`.

5. Leave the bucket and the grants of the [session-access service](../../../packages/envoy/ARCHITECTURE.md#session-access) in place.
   A listener of this release that runs without them holds Dispatch's items.

The release changes no database, so there is no migration to undo.
An item that waited on the hub for Dispatch's decision stays there, and a listener delivers it after the rollback if its time has not run out: 72 hours for a session's item, and one hour by default for a comment or message kept for a role.
