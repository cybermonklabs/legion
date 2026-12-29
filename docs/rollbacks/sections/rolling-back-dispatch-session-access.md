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

2. Roll every listener of this build back while Dispatch still answers item verdicts and reconciles the stored answer.
   Do not roll listeners back into a deployment with private projects or limited members: older listeners treat Dispatch items as public.
   Both restriction routes retain their activation `409` in this release.

3. Once those listeners have stopped, roll Dispatch back.
   Leave the bucket and grants in place until no running listener needs them.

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

An item addressed to a session lasts up to `ENVOY_NOTIFICATIONS`' 72-hour age.
A comment or message kept for a role lasts one hour by default; an event lasts up to three one-hour windows.
A `controller.feed` event has no such kept-role limit.
When a comment or message's keep ends, Dispatch marks it failed and does not send it again automatically.
Restoring Dispatch before expiry lets the same receiving session take a held item without registering or claiming its role again.
The kept-role sweep retries role copies every five minutes.
A role delivery already marked failed needs its normal explicit retry; restoring the responder does not undo that failure.
