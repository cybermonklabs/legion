# Operating gcp:Dispatch

## Activating controller delivery reservations

Merging the code does not change the running deployment.
Once the classified writer and listener are running with `DISPATCH_CONTROLLER_DELIVERY_GATE=off`, deliberately addressed sends can proceed while routine delivery waits for admission.
Routine automatic sends stay owed or parked until the reservation authority can admit them. Origin-size notices use the listener log while the gate is off.
Leave controller feed writes off until their separate rollout checks pass.

An older Dispatch writer omits the delivery class on direct sends and role publishes.
During a transition, give the old workload's account to `ENVOY_LEGACY_DISPATCH_PRINCIPAL` and give the classified workload a distinct `ENVOY_DISPATCH_PRINCIPAL`.
Bind each account to its workload's image and list both accounts in the listener's verified identity configuration.
Two images that present one account cannot be distinguished at the listener.
The listener names the below-floor identity in its startup log and refuses to start with reservations on while that identity is configured.
An authenticated Dispatch direct send or role publish that omits its delivery class receives HTTP 503 with `Retry-After: 1` and stores no copy.
An explicitly invalid class receives HTTP 400.
During a swap from Dispatch 59.3.0, preserve pending sends under their original keys.
The released worker stops scheduling retries when its next delay would cross 24 hours from the intent's creation, so compare the remaining cutover time to the age of the oldest affected intent.
New Search writers send to `/v1/messages/send/search-v1` with `search_intake: true`.
A listener that lacks this route leaves the Search intent pending. The writer will not resend it to `/v1/messages/send`.

New deliberate publications place `dispatch_deliberate: true` on the broker envelope and leave `controller_delivery` absent.
Readers that ignore the new field see the same unguarded wire shape they saw before.
An intermediate reader that interprets every present `controller_delivery` value as guarded can withhold a previously published `controller_delivery: "deliberate"` copy that has no epoch.
Resolve those exact retained copies before that reader takes custody.
New architect custody needs one compatible Dispatch service and listener set.
An older Dispatch replica on the request queue can answer a custody operation as unknown, and an older listener can acknowledge an architect copy without its acceptance record.
Replace all listeners that share role takeover records, session handover records, or kept-role cursors before relying on routine-copy recovery.
An older listener can omit retry positions, refused copies, or kept-role progress when it rewrites those records.
On a kept-role cursor the earlier copy remains owed, but an older writer that drops the progress can send an already delivered deliberate copy to a new holder.
Before rolling back those listeners, use compatible listeners to drain deferred takeover and handover copies, ordinary kept-role copies, and the owed copies in kept-role cursor `progress` records.

Historical Dispatch mail custody does not wait for `DISPATCH_CONTROLLER_DELIVERY_GATE`.
A Dispatch worker records and lists historical Dispatch mail with the gate on or off, because recording a copy does not deliver it.
A listener takeover that meets a Dispatch copy with no delivery class asks Dispatch to record that copy, and stops at it until Dispatch confirms the record.
While compatible listeners run, keep a compatible Dispatch worker or `envoy-dispatch serve-historical-mail-custody` running.
If Dispatch is rolled back to a release without this custody service while compatible listeners run, such a takeover hands no later copy to the successor until custody answers again.
Each attempt logs the warnings `listener kept an unclassified historical Dispatch copy owed because takeover custody or its position could not be confirmed` and `listener takeover copy pass failed; the next pass goes on from its record`, with the previous session and the stream sequence. No metric counts these stalls.

Dispatch reads a session mailbox's floor only through listeners of this release, which answer `envoy.dispatch.historical-mail-floor.v1`: the cluster listeners, and on the way back the floor-only process `envoy-listener serve-historical-mail-floor`.
`envoy-dispatch deliver-historical-mail` needs that floor for every direct copy, and exits 3, publishing nothing and binding nothing, when it cannot use it.
A copy that a listener of this release held in custody is delivered only while the floor shows its original settled: the ack floor has reached the original's sequence.
An inventory-only copy is delivered only while a cluster listener of this release shows its original still pending: deliver it only at the forward cutover fence, after every listener that can serve the mailbox runs this release.
The exit 3 line says why, after `UNKNOWN: the bound historical mail delivery has no confirmed outcome:`.
`the mailbox floor shows the original still pending; repeat after the listener settles it` is the only case to repeat.
`no listener answered the historical mailbox floor request` means that no floor responder runs.
`only the floor-only process's snapshot answered the mailbox floor, and an inventory-only copy is not delivered on its answer` is the way back's refusal of an inventory-only copy.
`the listener refused the historical mailbox floor request: the floor-only process could not read mailbox <session> for its snapshot` stays for that mailbox's copies until the way back ends.

On the way back to an earlier release, stop every listener of this release first, so that none acknowledges an original after the snapshot.
Then start `envoy-listener serve-historical-mail-floor` under the cluster listener's NATS user and wait for its line `historical mailbox floor ready`.
Before that line it prints `historical mailbox floor snapshot: <n> held copies in <m> mailboxes; <k> held copies in <j> mailboxes could not be read and stay UNKNOWN: [<sessions>]`.
It reads each such mailbox's floor once and answers from that snapshot, so a later acknowledgement by the earlier listener does not make a pending original look settled.
Only then start the earlier listener.
`envoy-dispatch check-historical-mail-floor` prints `historical mailbox floor answered, source <source>, responder floor-only-snapshot` while the floor-only process answers, and `responder cluster-listener` while a cluster listener of this release answers.
Deliver each held copy beside the earlier listener, then stop the floor-only process.
The earlier listener relays each inventory-only copy's original once, and the original of a held copy that was still pending in the snapshot.
An offline session's inventory-only copy then expires at the stream's MaxAge, as in the earlier releases, and custody keeps its bytes.

Before applying the new writer, take a read-only backlog sample from the Dispatch database:

```sql
select count(*) as unpublished_events,
       count(*) filter (where publish_error like '%while DISPATCH_CONTROLLER_DELIVERY_GATE is off%') as events_blocked_by_gate,
       min(created_at) as oldest_unpublished
from events
where published_at is null
  and (payload ->> 'pending') is distinct from 'true';

select reason, count(*) as pending_intents, min(created_at) as oldest
from delivery_intents
where state = 'pending'
group by reason
order by reason;
```

These counts cover PostgreSQL debt.
They include work unrelated to the gate, and `events_blocked_by_gate` counts the subset that has already reported that refusal.
Use `envoy_dispatch_outbox_oldest_unsent_seconds` to track its age across retries.
Read the kept role lanes separately if the listener reports a deferred role copy.
An absent metric sample or an unreadable queue means the backlog is unknown.

1. Apply the compatible schema and stream configuration before starting new writers.
   Verify the notification stream supports atomic publication on its leader.
2. Establish the floor with a complete list of writer identities and immutable running image digests.
   List Kubernetes contexts with `kubectl config get-contexts -o name`.
   For each deployment's contexts, use `kubectl --context <context> -n <namespace> get deployment,replicaset,pod,job,cronjob -o json` to read the workload specs, current pod `status.containerStatuses[].imageID` and configured service accounts.
   Include deployments that can restart a writer, outbox and recovery workers, and old listener role writers.
   Compare each digest with the release record for classified publication and compatible custody.
   Verify the legacy HTTP account receives 403 when the classified listener serves the route, and verify a classified request succeeds with its own account.
   A raw JetStream message stores no authenticated publisher identity.
   Read the active hub grants for every direct writer and the permissions that reconnect or restart can restore.
   Retire the old publisher grant and verify that every existing connection holding it has disconnected.
   A grant reload does not change the grant of an already connected client.
   If old and new writers share a NATS seed or service grant, separate their identities or replace the old grant for every holder before treating the floor as established.
   Prove old writer credentials cannot store a marked test copy and a current writer can, using an isolated probe session.
   Resolve or drain already retained unclassified direct copies with their original authority before replacing their intake.
   For any unreadable writer, credential, queue or context, leave the gate off and record which evidence is missing.
3. Start the compatible worker with `DISPATCH_CONTROLLER_DELIVERY_GATE=on` and `DISPATCH_WORKER_OUTBOX_HOLD=on` while the dedicated listener has no serving replicas.
   The worker reads or initializes the controller membership projection and serves the `envoy.dispatch.controller-delivery.state` NATS request while its outbox is held.
   Check that `dispatch-outbox` has no live publisher and that pending intents have not been taken.
   Use the authenticated NATS state request with `{"session_id":"<session>"}` to read a settled nonzero epoch for a known recipient.
   Admit the compatible listener with the delivery gate on, then confirm the same state through `GET /v1/registry/<session>/controller-delivery`.
   Compare the HTTP decimal epoch string to the NATS epoch without rounding, and keep the original NATS state for the release request.
   Read each held worker's `process` identifier from its `dispatch: worker outbox held` log.
   Use the same authenticated NATS caller and reply subject family to request `envoy.dispatch.controller-delivery.release-outbox-<process>` with `{"session_id":"<session>","expected":<state>}`.
   Confirm the returned `worker_id` and `state` match the verified process and membership.
   Repeating the same release for that process returns `already_released: true` with the first release's state.
   A restarted worker with the hold setting on starts held again and reads the existing durable membership projection.
   Verify the epoch and release the replacement before counting it as a publisher.
   Unset the hold setting in a later worker rollout once the listener is serving.
   Prove a guarded routine copy reaches an eligible ordinary session and a deliberately addressed message still reaches a controller.
4. Re-read the pending counts and age while the new worker drains the lanes.
   If gate errors persist, check worker startup, role-writer authority and atomic stream permissions before retrying.
   Keep pending rows and parked copies in custody while correcting the failure.

Delivery intents stop retrying at 24 hours and then record failure.
A kept role copy is usually eligible for an hour, with requested windows up to three hours, after which its expiry path handles it subject to broker retention.
Guards do not extend the stored copy's retention.
The ordinary event outbox backs off and logs at its dead-letter threshold, and that threshold itself does not delete or settle its row.
With continuing input an unresolved event backlog can keep growing over a day or a week, even after its oldest intents and parked copies have expired.
An owed definition side question keeps its existing answer window and can expire before activation.
Sample debt before a delay and again before the shortest relevant retention window ends.
