# Operating gcp:Dispatch

## Activating controller delivery reservations

Merging the code does not change the running deployment.
Once the classified writer and listener are running with `DISPATCH_CONTROLLER_DELIVERY_GATE=off`, deliberately addressed sends can proceed while routine delivery waits for admission.
Routine automatic sends stay owed or parked until the reservation authority can admit them. Origin-size notices use the listener log while the gate is off.
Production and staging run with `DISPATCH_CONTROLLER_DELIVERY_GATE=on` from before this change merges.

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
New writers send routine copies to `/v1/messages/send/routine-v1` and routine role publishes to `/v1/messages/publish/routine-v1`.
Replace the listeners with ones that serve these routes before the writer.
The writer will not resend a routine copy to `/v1/messages/send` or `/v1/messages/publish`.
While no listener serves these routes, routine copies fail as controller delivery unavailable and are retried, and side questions stay owed.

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

A replacement's custody row is its mark: `quarantined_at` or `delivered_sequence` on `historical_dispatch_mail`. A listener of this release asks Dispatch before it hands out a historical original, and drops an original whose row is marked. Nothing deletes an original from `ENVOY_NOTIFICATIONS`.
`envoy-dispatch deliver-historical-mail` first asks the listeners of this release to answer a probe on `envoy.dispatch.historical-mail-floor.v1`. Only cluster listeners of this release answer it.
With no answer, it exits 3 and binds and publishes nothing. The line is `UNKNOWN: the bound historical mail delivery has no confirmed outcome: no listener of this release answered the historical mailbox floor probe; nothing was bound or published; the released owner delivers the original once and custody keeps its bytes:`, then the NATS error.
An inventory-only copy is delivered only while a cluster listener of this release shows its original still pending. A delivery that is already bound goes on without the probe.
Do not run `envoy-listener inventory-historical-controller-mail` while deliveries run.

Before the last listener of this release stops on the way back to an earlier release, run `envoy-dispatch historical-mail-gate`.
It prints `held_open <n>` and `bound_open <n>`. Each held copy still owed gets a line `L3 <stream>/<seq> <subject> authorization <kind>|<ref> destination <subject> custody bytes kept`.
For each open delivery it first reads the exact broker permit. A committed one gets its receipt written and a line `L4 committed <stream>/<seq> at broker sequence <n> receipt written`. A canceled one gets `L4 disposed <stream>/<seq> permit <id> canceled at broker sequence <n>: never deliver again`, in no count. One that did not commit, for a copy that a listener of this release held, gets `L4 held <stream>/<seq> permit <id> ... take unproven`: its original can stay stored after the listener settled it, so the stream copy proves no take.
Any other open delivery gets `L4 passed <stream>/<seq> permit <id> ... take unproven: <evidence>` when the session consumer's ACK floor or the kept cursor has passed the original. Neither proves a take: an ACK can follow a drop, and a keep expiry settles the cursor with no take. Else it gets `L4 present|gone <stream>/<seq> ...`, from a read of the original in the same stream generation. A read that fails is `UNKNOWN <stream>/<seq>: <reason>`.
Close each `L3`, `L4 held`, `L4 passed`, `L4 present` or `L4 gone` line by a rerun of `deliver-historical-mail` with the authorization and destination that the line prints, or, when the copy must not be delivered again, by `envoy-dispatch historical-mail-dispose --stream-id <id> --sequence <n> --permit <id>` with the line's permit. The disposition cancels that permit in the broker, so no replacement can commit, every later rerun exits 2 `REFUSED: ...`, and both gate reads list the row as `L4 disposed`. Record its reference in the Dispatch comment. `deliver-historical-mail` exits 0 delivered, 1 could not read or bind, 2 denied or disposed, 3 UNKNOWN, 4 absent from custody, and 64 for invalid arguments. `historical-mail-dispose` exits 0 disposed, 1 committed first (receipt written, nothing disposed), 2 not the row's permit, 3 UNKNOWN, 4 absent, and 64.
Each replaced original that is still pending gets a line `L5 direct ...` or `L5 kept ...`. The earlier listener relays such an original once beside its replacement when the session comes back during the way back. The count is kept as a duplicate, not a loss.
It exits 0 when both counts are 0 and every read answered, 1 when a count is above 0, and 3 when a read is UNKNOWN. An UNKNOWN is never counted as 0.
Stop the last listener of this release only at exit 0, or with a recorded override that lists each `L3` copy. An `L3` copy is delivered at the next forward cutover, and custody keeps its bytes.
A listener of this release can still hold a copy until it stops, and Dispatch can still commit a mark that such a listener asked for. So right after the last one stops, run `envoy-dispatch historical-mail-gate --after-stop`. In one database transaction it waits for each mark in flight and holds off every other, proves that no listener of this release answers the probe, reads the rows, and proves it again. Only a NATS no-responders answer proves it; a probe that times out or fails otherwise is UNKNOWN, exit 3. Each later mark needs a probe answer, so none can be written after the read while no listener of this release runs. If a listener still answers, the gate reads nothing, prints `REFUSED: ...` and exits 2. It reads no floor, and it lists each copy held after the first read as `L3 late ...` with its authorization and destination. It prints no `L4 passed`; it prints `L4 disposed` for each disposed row. Each `L3 late` copy is delivered at the next forward cutover. Record these lines with the override.
The earlier listener relays each inventory-only copy's original once.
After the next forward cutover, `envoy-dispatch historical-mail-gate --recreated-since <time of the last stop>` prints `L5 recreated ...` with the creation time in nanoseconds for each session consumer made after that time below a held original that selects the original's subject. A session with no live consumer is UNKNOWN, since a consumer made and deleted in between cannot be read; the list is a lower bound.
An offline session's inventory-only copy expires at the stream's MaxAge, as in the earlier releases, and custody keeps its bytes.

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
   Verify that `allow_atomic` stays false on `ENVOY_NOTIFICATIONS`: the stream takes no atomic batches.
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
   The cutover operator Job runs `envoy-dispatch cutover-operator release --expect-workers <N> --controller-project <KEY>` as the `ControllerCutoverOperator` identity, with `NATS_URLS`, `ENVOY_ALLOW_REMOTE_NATS=1` and `NATS_SERVICE_TOKEN_FILE`, where `<N>` is the held worker Deployment's replica count and `<KEY>` is the Dispatch project key of the enrolled controller, a fixed setting of the Job.
   It asks `envoy.dispatch.controller-projection.held-workers` for the held workers' `process` identifiers and needs exactly `<N>`. Each answer says whether that worker's outbox is already released. For each released worker it prints `already released <process>` with the witness session and epoch of that worker's release, and sends it nothing. It verifies each held worker, and sends each one `envoy.dispatch.controller-projection.release-outbox-<process>` with a fresh state of the holder of `<KEY>`'s controller role. Each receipt names `<KEY>`, the witness session and its epoch; compare them with the state read of the enrolled controller.
   The worker's release receipt (`WorkerOutboxReleaseReceipt`) keeps its cross-version format and carries no session. The operator's release line names the project, the session it sent and the epoch. It binds each worker's receipt by the request's one-token reply inbox and by `receipt.State == witness.Expected`. The install and verify receipts carry the project, the witness and its epoch.
   The release checks the state of the witness session alone. A handover of another project's controller role that begins after the verify is settled by the delivery gate: while it is open, both of its holders are pending and get no routine copy, and after it completes the new holder is the controller recipient and the old holder gets routine copies as an ordinary session.
   It exits 0 only when every held worker answered a release that names its own process, or was already released; 1 on a refusal, a failed verify, or no holder of `<KEY>`'s controller role; 2 when `<KEY>` is missing or not a project key, a held worker is missing or extra, an answer is missing or names another process or project, or NATS fails.
   A request on the old `envoy.dispatch.controller-delivery.` subject is refused.
   Repeating the same release for that process returns `already_released: true` with the first release's state.
   A restarted worker with the hold setting on starts held again, reads the existing durable membership projection, and answers the held-workers request as not released. It does not release itself, and install refuses once a release is recorded.
   After a partial release, a stopped operator, a change of the witness epoch, or a worker restart, run the same release Job again. It releases only the workers that are still held, with a fresh witness, and exits 0 when all `<N>` are released. During a rolling restart, `<N>+1` answering workers exit 2: run it again at `<N>`.
   A worker that starts with the hold setting absent and the gate on reads the installed projection, starts unheld, and needs no install, also after a recorded release.
   Unset the hold setting in a later worker rollout once the listener is serving.
   Prove a guarded routine copy reaches an eligible ordinary session and a deliberately addressed message still reaches a controller.
4. Re-read the pending counts and age while the new worker drains the lanes.
   If gate errors persist, check worker startup, role-writer authority and stream permissions before retrying.
   Keep pending rows and parked copies in custody while correcting the failure.

Delivery intents stop retrying at 24 hours and then record failure.
A kept role copy is usually eligible for an hour, with requested windows up to three hours, after which its expiry path handles it subject to broker retention.
Guards do not extend the stored copy's retention.
The ordinary event outbox backs off and logs at its dead-letter threshold, and that threshold itself does not delete or settle its row.
With continuing input an unresolved event backlog can keep growing over a day or a week, even after its oldest intents and parked copies have expired.
An owed definition side question keeps its existing answer window and can expire before activation.
Sample debt before a delay and again before the shortest relevant retention window ends.
