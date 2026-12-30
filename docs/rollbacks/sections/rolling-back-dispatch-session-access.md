# Rolling back Dispatch session access

Every listener reads the stored privacy answer in `envoy_privacy_answer`, including edge and static-user listeners.
A fresh `open` answer, or an answer never stored on that listener's hub, delivers Dispatch items without a running Dispatch.
A stored `restricted` answer requires Dispatch to decide each item against the current receiving credential.
An unknown answer holds Dispatch items and applies the listener's retryable unknown-privacy request rules.
A failed session-use report alone changes none of these states and never refuses or delays registration or role claims.

## Rollout

1. Apply the bucket and grants to every hub configuration and NATS auth callout.
   Read and record each deployed listener's actual read grant before any listener of this build starts.
   Only Dispatch may write `$KV.envoy_privacy_answer.answer`.
   A listener whose grant refuses the read holds Dispatch items and answers affected requests `503` even with everything public.

2. Deploy Dispatch, then read `nats kv get envoy_privacy_answer answer` and compare it with the database's private projects, latest closing preparations and limited members.
   Dispatch reconciles the answer before serving and every five seconds.
   Neither an unavailable hub nor a held restriction lock delays startup.

3. Reconnect broker-authenticated connections to receive the grants, then roll the listeners.
   They read the stream leader every two seconds and expire each answer 30 seconds after its read starts on either the monotonic or wall clock.

The [NATS permission guide](../../../packages/envoy/infra/docs/nats-permissions.md#dispatch-session-access-service) gives the bucket, item-verdict and use-report grants.
A listener started before Dispatch cannot report uses to an older build; those uses add to incomplete history.
A later registration, claim or request can record its credential, but reports alone establish neither complete history nor recording before the first frame.

## Rollback

1. Read `nats kv get envoy_privacy_answer answer` and inspect the database's private projects, latest closing preparations and limited members.
   Stop if the stored answer disagrees with those facts.
   Never manually replace `restricted` with `open` to release deliveries.

2. Let the store of waiting items empty: read `nats stream info KV_envoy_waiting_items` until it holds no message.
   A listener of an earlier build gives none of them back, and they have no expiry, so what is left there stays until a listener of this build runs again.

3. Roll every listener of this build back while Dispatch still answers item verdicts and reconciles the stored answer.
   Do not roll listeners back into a deployment with private projects or limited members: older listeners treat Dispatch items as public.
   Both restriction routes retain their activation `409` in this release.

4. Once those listeners have stopped, roll Dispatch back.
   Leave the buckets and grants in place until no running listener needs them.
   An earlier Dispatch counts every hour since a post's write toward the 24 hours of its delivery, so a post that waited longer for a missing answer settles `failed` at once.

This order changes no database row and runs no SQL.
Database migrations have their own rollback procedures.

## If Dispatch stops first

With fresh `open`, public delivery continues without Dispatch.
With `restricted`, unread item verdicts keep Dispatch items waiting even if the restriction has already been lifted or refused.
Only a Dispatch of this build can reconcile that answer back to `open`.
That wait is not delivery, and a healthy process does not prove that items arrive.

An unknown answer also holds Dispatch items, and affected requests receive the existing retryable `503`.
A never-stored answer reads as `open`; once a listener has seen a stored answer, a missing one is unknown.
Invalid values, server-written records and refused reads are unknown.

An item whose answer is missing does not run out.
A listener moves an item to a session into `envoy_waiting_items` an hour before `ENVOY_NOTIFICATIONS`' 72-hour age, and a role's copy ten minutes before its window ends: one hour for a comment or message, and the third of three one-hour windows for an event.
Within about 30 seconds of the answer's return, a cluster listener gives the item back, with no new registration or role claim.
An item that no listener could store, because its hub lacks the bucket or the grant, ends at those limits.
Dispatch marks a comment or message that ended so as failed, and does not send it again automatically: it needs its normal explicit retry, which restoring the responder does not replace.
The kept-role sweep retries the role copies that are still on their lanes every five minutes.
