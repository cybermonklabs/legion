# envoy-listener

The listener takes webhooks in, serves the `/v1` API, and delivers the events of one machine id (`ENVOY_MACHINE_ID`) to the sessions it owns.
Any number of listener processes may run for one machine id, in Kubernetes as pods of one Deployment:
one of them, the active pod, delivers what the machine's durable consumer `listener-<machine id>` carries;
every other is a standby that serves everything else and takes over delivery when the active pod stops or is lost.
A production Deployment keeps one replica per machine id until a released image, the Deployment's settings and the hub's NATS grants meet the conditions of `packages/envoy/infra/docs/gcp-dispatch-inputs.md`, "Replicas and graceful shutdown".
A staging Deployment may run two pods on an image with the delivery lease (#2404), to measure the hand-over and the take-over (dispatch://INFRA-4808/comment/9e1be2f5-6e82-4558-8b4e-9a49f6042943).
This file holds how those pods share one machine id.

This file uses semantic line breaks: one sentence per line, and a long sentence may break after a clause.
A blank line separates list items.
Add a new item next to the item it belongs with, never at the end of a list unless it belongs there, so two pull requests that add items or change different sentences do not conflict.
`bun scripts/semantic-line-breaks.ts packages/envoy/cmd/listener/README.md` checks the layout, and `--write` fixes it.

## Cloud webhook intake

`ENVOY_INTAKE_FAILURE_LIMIT` sets how long the listener retries a failing delivery while other deliveries in its lane succeed.
It defaults to `12h` and accepts a positive duration such as `90m`.
An invalid value stops listener startup.
A delivery that keeps failing warns once at one hour if it is still being retried.
See the [deployment guide](../../deploy/README.md#cloud-webhook-intake) for the work and failed queues.

## Run model: an active pod and standbys

Every pod of a machine id, active or standby:

- serves `/v1`, `/healthz`, `/metrics` and the webhook routes;

- with `ENVOY_DISPATCH_ENDPOINTS=on`, answers Dispatch's request subjects (`dispatch_endpoints.go`), since they run the functions of the `/v1` routes;
  the pods share one queue group, so each request reaches one pod, and `dispatch_endpoints` in `/healthz` says of each pod whether it serves them;

- authenticates `/v1` by the same settings and counts what it admits in its own `envoy_listener_requests_total` (`apiauth.go`), warning once a minute of its own shared-token, credential-less and unverified broker-token admissions;
  a census of the shared token, the open `/v1` or an unverified broker token therefore reads every pod's `/metrics`, never one pod's;

- is a member of the role lane's core-NATS queue group: `envoy-roles` (`bus.RoleLaneQueue`), the one every listener of every machine shares, or, where its NATS user may not subscribe in that group, its machine's `envoy-listener-<machine id>`, chosen in that order at its start (`bus.ConnectRoleLane`) and at each resend of a subscription the server refused (`bus.Client.ResendRefusedCore`, which the self-health check calls);
  NATS hands each message of a queue group to one member, so two pods in one group never both forward a role message,
  and listeners left in different groups each forward it, of which the stream keeps one copy for the holder by the forward's `Nats-Msg-Id` (`roleForward.msgID`, `role_lane.go`);

- takes the role sends that the role service hands over, unless it is an edge listener or signs in to NATS with no service credential (`takesNoRolePass`, `role_pass.go`):
  it starts once its `/v1` is open, whether or not it holds the delivery lease, answers each as its own publish route answers one, and leaves the queue group (`native.RolePassQueue`), of which NATS gives each send to one pod, before its HTTP server stops;

- writes the record that says that the listeners of its stack run (key `_listeners` in the bucket `envoy_presence`, `listeners_record.go`), unless it is the listener beside Dispatch or a host's (`ENVOY_LISTENER_ROLE=host`):
  from the moment its `/v1` is open it writes every 15 seconds while it reaches the store, also with no session, and all listeners share the one record, so a stop shows only once none of them has written for 90 seconds;
  those two serve no session, so their record would hide a stop of the others, and a host's NATS user holds no right to it;
  a pod whose NATS grant lacks the key logs `listeners' record refused` once, stays ready, and tries again when it signs in to NATS again;

- runs the self-health monitor over its caches and its own role lane; an inactive role lane is logged at each probe and is never a reason to rebuild or restart the pod (`isUnrecoverableSelfHealthFailure`);

- reports the Legion wakes the routes it serves raise
  — a role send with no live holder, a send to a session that is gone
  — and says it is alive and reporting on the same topic at its start and every `listenerReadyInterval` after it, except while its last one still waits for NATS (`wake.go`).
  Every pod reports, because every pod serves those routes and one request reaches one of them;
  the report an agent delivery raises when it gives up is the holder's, off the durable path.
  An agent wake takes its id from the session and the message (`agentWakeID`), so the route, every shared listener and a pod that takes over store one wake of that message.
  Each pod's liveness report carries a fresh event id and says that this pod can report wakes, not that it holds the delivery lease.

Only the pod holding the machine's **delivery lease** receives the durable consumer, writes its policy, and runs the loops one deliverer runs (`holderLoops`, `holder_loops.go`):
the interest reaper, the role-claim reaper, the session reaper, the interest marker collector, the sweep of the kept role lanes with the takeover passes it runs (`startKeptRoleSweep`, `keptSweepConfig`), the session consumer sweep and, on a listener with the GitHub webhook route, the CI summary and merge-state loops.
A listener without a lease, including an edge listener or one whose NATS user lacks the grant for `envoy_listener`, runs as its machine id's only pod.
It receives while no other subscriber holds the durable and runs those loops, plus the edge repository loop on an edge listener.
One whose grant lacks `envoy_listener` does so only until a grant lets it open that bucket and it joins the lease ("Without the grant: no-lease mode" below).
A standby runs none of them, never creates or updates the durable, and registers no JetStream subscription, so a NATS restart leaves it nothing to re-subscribe.

### The delivery lease

The lease is the key `lease.<durable>` (`lease.listener-<machine id>`) in the KV bucket `envoy_listener` (`bus.ListenerStateBucket`), which the listener creates at `ENVOY_NATS_REPLICAS` replicas, file storage, one value per key and a 20 minute `MaxAge` (`topology.ListenerStateMaxAge`), raising a bucket with a shorter one on every open.
With `ENVOY_STREAMS_OPERATOR_MADE=1` the listener neither makes nor changes that bucket: the topology Job makes it from its table (`topology.Declared`), and a shorter `MaxAge` is one WARN at each open.
The `<durable>` of every key of this bucket, the lease's, the hand-back and standby marks' and the ledger's, is the durable's name as one KV key token (`bus.ListenerLeaseKey`, `bus.ListenerHandBackPrefix`, `bus.ListenerStandbyPrefix`, `bus.ListenerLedgerPrefix`): each byte outside nats.go's key alphabet, and a `.`, is `/` and two upper-case hex digits, since nats.go refuses the `%` a dotted machine id's durable spells its dots with.
So `host.example.internal`, whose durable is `listener-host%2Eexample%2Einternal`, holds the lease `lease.listener-host/252Eexample/252Einternal`, and an id with none of the characters the durable escapes keeps the key it has always had.
The record lives for 20 minutes after its last write.
Only its subscription evidence, not its age or expiry, permits a successor to receive beside a push binding.
The bucket holds the lease, the clean-hand-back and standby marks, the delivery ledger and the pods' failed role renewals alone, so no record of it outlives its 20 minutes; the sessions' last-seen records, which must outlive the session's last-seen window, are in a bucket of their own, `envoy_last_seen` ("State the pods share" below).
The lease record's value is JSON: `holder` (the holding pod's instance), `boot` (random per process start), `acquisition_id` (new at every take), `deliver_subject`, `service_since`, `acquired_at`, `released`, `subscribed`, `former_boots` (below), and `stale_binding`, `unsettled` and `ack_wait_owed` ("Take-over" below);
a field this build does not know is kept across every rewrite.
`former_boots` names the boots that held the lease before `holder` (`formerBoots`, `lease_record.go`):
each entry holds `boot`, `stopped` and `released`.
`stopped` is not the time that boot stopped holding the lease.
It is the server time of the write that took the lease from that boot, the `acquired_at` of the record that write made (`acquire`, `lease.go`).
`released` is `true` when that boot released the record, and is left out when a standby took the record after it expired.
Each acquisition adds the boot of the record it replaces, unless that boot is the acquiring pod's own, and keeps of the list before it only the other boots that stopped less than 70 s before it (`leaseFormerBootAge`), at most the newest 16 (`leaseFormerBootsMax`) (`formerBoots`, `lease_record.go`).
So the 70 s counts from that take, not from the release.
A boot that released the record long before a pod took it is still named, and each successor whose record names it waits for its settle (`FormerHolder`, `FormerSettleWait`), as for a recent release.
A renewal and a release leave the list as it stands.

Beside the lease, a pod that stopped gracefully writes one key per hand-over it saw through:
`handback.<durable>.<revision>` (`bus.ListenerHandBackPrefix`), the clean-hand-back mark, named for the revision of the lease record its own release wrote.
Its value is JSON: `instance`, `boot` and `revision`.
The pod that takes that very revision reads it inside its settle hold, which ends once every outstanding message is in its hands and, with the mark there, at the latest at the first settle poll (250 ms) at or after the hand-back delay and a second (3 s, `handBackSettleCap`), where with no mark it lasts up to its 7 s cap ("Take-over" below).
Nothing deletes a mark: the bucket's 20 minute `MaxAge` drops it, no pod reads a mark for a revision it did not replace, and revisions never repeat, so an old mark is never read as a newer hand-over's.

A pod that delivered without a lease and stands by once its join reads another pod holding the lease writes one more key ("Without the grant: no-lease mode" below):
`standby.<durable>.<holder boot>` (`bus.ListenerStandbyPrefix`), the standby mark, named for the `boot` of the record it stood by for.
Its value is JSON: `instance`, `boot` and `holder_boot`.
The holder takes it only when it names its own boot and the bucket wrote it after that holder's acquiring write, so a mark an earlier term of the same process was given is not read as this term's (`lease.StandbyMarked`); the bucket's `MaxAge` drops it.
One key per holder boot is one mark for the one pod without a lease that can receive beside a holder; two that receive at once, which the one-pod rule excludes, write the same key, and "Without the grant: no-lease mode" below says what that leaves uncovered.

| Constant (`lease.go`) | Value | What it does |
| --- | --- | --- |
| `leaseRenewEvery` | 1 s | The holder renews the record with a compare-and-set at its last revision. |
| `leaseRetryEvery` | 100 ms | The holder tries a failed renewal again after this wait, not after `leaseRenewEvery`: the last full interval ends 1 s before its validity does, and a link that is back in that second still saves the term. |
| `leaseTTL` | 5 s | A standby takes an unreleased record only after its acquisition identity and revision have stayed unchanged this long on its monotonic clock; a known-lost absent record must stay absent for the same interval. |
| `leaseMargin` | 1 s | The holder counts itself the holder until the start of its last successful renewal plus `leaseTTL` minus this, so its term ends before an unchanged-record TTL permits takeover. |
| `leaseStandbyPoll` | 500 ms | How often a standby reads the record. |
| `leaseReceiveLost` | 3 s | How long this pod's receive connection may be down before the holder stops renewing and releases the record ("Take-over" below). |

A standby takes an absent record with a create, a released one at once, and an unreleased one only once the TTL has passed; no wall clocks are compared.
A pod that has read or written a record, or seen its bucket answer no responders or no stream, treats a later absent record as possible bucket loss and carries `unsettled` when it takes it ("Take-over" below).
It takes that record only once every poll has found it absent for the TTL, timed from the first (`lease.absentSince`).
That wait outlasts the former holder's remaining validity when no renewal succeeds.
A poll whose read fails or finds a record, and one made while the pod's receive connection is down, start the timing again.
A new pod with no earlier record or bucket-loss evidence takes an absent record at once, including an empty remade bucket while an older holder is still valid.
Without earlier subscription evidence, it waits for the old push binding, receives nothing and owns no session relays until the old holder unsubscribes.
The old term gives up relay ownership before unsubscribing.
An overlap between leased pods can last a few seconds after the lease's bucket was deleted: a new pod took the absent record while the old holder was still valid, and the old holder's receive link drops and comes back.
Both then handle the durable's messages, and both relay.
Every lease-backed receiving start also checks the durable's outstanding messages and settles when it finds messages this term did not receive, after the binding wait.
Messages delayed for unread copies stay outstanding, so a take-over waits the full settle cap before deciding other messages.
A take whose answer is lost or whose read-back lags keeps an unresolved ownership obligation.
The pod reconciles that obligation from the record before holding or reporting a successful stop.
An absent read after this pod's own write, or a read behind a known revision, proves neither that the write failed nor that ownership transferred.
A lower-revision read checks the stream's creation time and last sequence to distinguish a recreated bucket from a lagging copy.
A stop that reads no key tries to create a released record: a conflict means that it reads again, and an unanswered create remains unknown.
A stop returns an error while ownership stays unknown; the existing validity deadline still ends the receive term.
Lease reads never use `GetFromLeader`: the per-machine grant permits reads by key, not the unscoped stream get that helper needs.
A record's acquisition identity and revision are compared together, since a recreated bucket can repeat a revision even when the same process took it again.
After validity expires, the holder reads and checks that the record belongs to this pod and is unreleased before renewing or releasing, then writes at the revision that read returned.
Still-valid renewals and releases do not read before every write.
If another pod reaches the same revision in a remade bucket, an in-flight take, renewal or release can overwrite its record.
The displaced pod sees the conflict at its next renewal, within 1 s, and steps down.
The expired-holder read does not prevent those in-flight writes.
A stop that meets its own unconfirmed renewal releases the current revision, rather than treating the conflict as another holder.
The holder receives with a core subscription on the durable's deliver subject, never `nats.Bind`, and handles a message only while that exact receive term holds the lease.
It becomes active only after a round trip shows that the server did not refuse that subscription.
An independent timer ends the term at its validity deadline, cancels its holder loops and revokes its relays even while a lease call is unanswered.
Renewals move that timer to their new validity; an answer after the previous validity ended starts a new settling term, never revives the old one.
An expired term logs its lapse before a release after a receive-connection loss, even when the bucket cannot answer the release.
Every lease call is bounded: renewal and its own-record read by the validity being renewed, take by its proposed validity, a try after a lapse by the 2 s request wait, and release by 2 s (`handBackReleaseWait`) within the stop's remaining budget.
A deadline leaves a write's outcome unknown, so the next read reconciles it.
Messages received by a term that no longer holds are dropped without acknowledgement and return at the durable's ack wait.

The durable cannot decide a followed-topic message until its interest and session copies have each completed one usable read.
Until then it sends the message back after 30 s, 1 min, 2 min, 4 min, then 5 min at each later delivery.
At most 128 messages wait at one time, because each keeps one of the durable's 256 places and a full durable delivers no agent message.
A followed message that finds no free place follows the current decision path, and a WARN counts such messages no more than once a minute.
A stopped session can miss that wake, as it does without this wait, but still reads the message when it registers again unless its consumer was deleted meanwhile.
When a term starts, every message outstanding on the durable, of any kind, takes a place that a new followed message cannot have.
Such a message gives up that place the first time it comes back, and a followed one then waits in a place of its own if one is free.
Five minutes into the term, when the longest delay has passed, the places of the messages that did not come back are free.
At the handler's last try (below), the listener logs that it could not decide the message and follows the current decision path.
Agent messages and the listener's own wake reports do not wait for these copies.

Renewing is not the whole of holding.
The lease renews on a NATS connection of its own (`envoy-listener-lease <instance>`), while the durable is received on the pod's main client (`envoy-listener <instance>`), so the one can be up while the other is down.
The receive loop gives the lease one signal for that as the lease starts (`durableReceiver.receiveUp`, `lease.Start`), the connection and subscription state `/healthz` checks on the active pod (except during a grant-refused resubscription or durable read, where `/healthz` is 503 while the signal stays up):
the main client has a connected connection, and a term that is receiving is subscribed on that very connection.
A pod still preparing - reading the durable, waiting out a binding, settling before it has subscribed - counts as receiving, as `/healthz` counts it a standby rather than an inactive subscription.
The lease judges that signal once a round, for the holder's release and the standby's take alike ("Take-over" below).

The lease's own connection takes the rules of the listener's other connections: it declares a link that goes silent lost two to three seconds in and reconnects (`bus.WithSilentCutDetection`), so a holder whose lease link alone is cut renews again within seconds (`dialLease`).
When the server ends its login, it redials at once, and it stays open however often the server refuses it (`bus.WithPromptReconnect`).
On each of the listener's connections, the first 12 waits between two redials are at most 500 ms (`listenerRedialMax`), and later ones grow to 2 s.
So a loss of the link that closes the connections and is over after 2 s ends no term, at whatever moment between two renewals it comes (`TestALinkBackAfterTwoSecondsEndsNoTerm`).
Where packets only vanish, the listener counts a connection as lost after two to three seconds, and a call made by the running lease on it ends then too (`bus.EndsWithConnection`).
So a silent loss of 2 s ends the term only where it comes shortly before a renewal and the pings notice it late.
When nats.go closes it for good, as it does on a server error that it does not know, or the bucket is gone, the lease opens the bucket again, on a connection dialled again when the old one closed, and logs `listener lease bucket reopened` at INFO (`lease.bucketLost`, `lease.reopenBucket`).
A read answered with no responders, or a write with no stream, can mean a stream electing a leader as well as a gone one, so the lease first reads whether the stream is gone (`bus.KeyValue.StreamGone`) and opens nothing while it stands.
A try that fails logs `listener lease bucket reopen failed; retrying` at WARN, at ERROR when the NATS grant refuses the bucket, and is tried again after 1 s, the wait doubling up to 30 s.
A reopen, its dial included, runs under the lease's run, so a graceful stop's release ends it with no line logged.
The start dials the connection again too when nats.go closes it for good while the start's open of the bucket is still failing.
A credential that the server refuses meanwhile leaves the connection open and redialling, and the start waits the refusal out as it does a first dial's.

The receiver watches `bus.Client.ConnectionChanged` for its lifetime, independently of reconnect hooks.
It takes the change channel before reading the current connection, so a replacement between those reads is not missed.
The watcher updates the receiver's copy even while it prepares, waits out an old build's binding or backs off a failed subscription.
It wakes the receive loop to repair an active subscription or take the lease when no term runs.
The receive signal compares that copy and the term's subscription with `bus.Client.ConnectedConn`; it stays down until they name the current connected connection.
A reconnect in place keeps the connection and nats.go re-sends its subscriptions.
Durable replies use the client's current connection, including replies for messages queued before a replacement.
A term that has ended takes no new message, but keeps its in-hand message alive with `InProgress` and answers it once: ACK when done, NAK when cancelled.
Queued messages that it never began are dropped on lease loss, or handed back with a NAK when it leaves for an old build or stops.

The listener's own durable always uses `listener-<machine id>`, independently of `ENVOY_CONSUMER_NAMES`.
Its create, read, policy correction and subscription neither read the sessions' selection bucket nor wait for its cutover marker.
A start with fixed session names still waits for that marker before it receives, since the sessions need it.
A host's listener and one with `ENVOY_NO_SESSION_CONSUMER_GRANT=true` read no marker, and a read that the NATS grant refuses means that there is none, so neither waits.
`ENVOY_CONSUMER_NAMES` selects session consumer names alone.
Fixed session consumers still read the marker before consumer calls and refuse a converted store.
Fresh session consumers still require an admitted selection, which `/healthz` reads at each probe whose earlier checks passed.

A reconnect hook's error does not skip the hooks after it; the run reports its errors, and each retry for that connection event runs only the hooks that have not succeeded.
The interest registry also opens a read handle on the replacement connection before it restarts its watch, so a failed watch does not stop a live session's relay from reading its row.
Rows read through that handle do not enter the cache until the watch has reopened with its matching epoch.
Interest-row writes still use the watch's handle.
A registration, a subscribe or the claim of a role that is new to the session, which adds the role's topic to its row, can therefore fail until the watch succeeds or the monitor restarts the pod, about 75 s later.

The spent-proof store changes its bucket handle when the client replaces its connection.
It keeps one verifier, so introspection answers, broker-call limits and the live-token peak survive the replacement.
A request that releases a spent proof uses the handle on which it recorded that proof.
The legion agent registry, known-session store and spent-proof store can open before their reconnect hooks are registered.
After registering each hook, the start runs it if the client has already replaced the connection (`hookOpenedStore`).
A failed move retries after 1 s, doubling to 30 s, with a WARN naming the `store`.

The signal loads atomics and waits for nothing.
The lease reads it from the loop that renews the record, so it may wait on no lock a call into nats.go can hold:
nats.go holds its connection's lock across every reconnect dial and the connect init after it, which a route that drops the pod's packets leaves hanging for the 5 s connect timeout, and the receive loop's own lock is held across an unsubscribe that waits for that same lock.
The receive loop keeps its atomic current from each term's subscribe and end, and the bus client keeps its connected flag from its connection's connect, reconnect, disconnect and close callbacks (`bus.Client.Connected`), so no caller of it waits on a connection either.
Those events are the flag's only source:
an install sets it from what its connection's events have reported so far, under the same lock the events take, and never asks the connection, so no event that lands around an install is lost.
nats.go runs those callbacks one at a time on one goroutine per connection, so the client runs a connection event's own work - restoring its subscriptions and running the reconnect hooks, which make requests of the server - on a goroutine of its own (`Client.queueReconnect`):
on the callback goroutine, a cut during a slow hook waited behind it and the flag read up for as long as the hook ran.

The durable's ack wait is 6 s (`consumerAckWait`).
The holder sends `InProgress` every 2 s for every message it has received and not settled, queued or in hand, so a message waits out the ack wait only once the pod holding it has died or lost the lease.

The server sets no limit on the deliveries of one message (`MaxDeliver` is -1): it also counts the deliveries it sends to a connection that died without closing, one per ack wait, and with a limit it would drop a message there without a line in the listener's log.
The handler's limit is 20 (`consumerMaxDeliver`), and it holds only in a receive term at least five minutes old (`lastTry`, `delivery.go`), since a new term can first see a message with its deliveries already spent on a dead connection.
In a younger term a message with 20 deliveries or more that has to go back waits 30 s, whatever its wait would be.
The last try ends the message: if it fails, the listener acknowledges the message and logs a WARN, `listener ended a message whose last try failed` where no line of the failure itself says so.
A message that ends the listener's process at each try has no last try: it comes back until the stream drops it.
A stop's hand-back is no try: it gives such a message to the next holder too.
A listener without a lease keeps its term across a reconnect in place, so a message whose deliveries a cut link spent gets one try there.

The listener needs nats-server v2.15.0 or later.
This build's durable has no `MaxDeliver`, but a rollback can bring back a build that sets it, and with it set every nats-server from v2.10.29 through v2.14.x loses a message it is pushing to the durable's deliver subject as that subject's only subscriber goes:
the server counts the write undelivered (`server/stream.go` `internalLoop`, `consumer.didNotDeliver`) and takes one off the message's delivery count, which underflows a first delivery's count, having none, to 2^64-1 (`decDeliveryCount`, v2.10.29 `server/consumer.go:3533-3538`);
`hasMaxDeliveries` (`:1738-1765`) then drops the message at the ack wait, with no redelivery and no advisory, so no settle hold, hand-back or retry brings it back.
Without a limit the message comes back all the same.
v2.15.0 fixed that subtraction (v2.15.1 `server/consumer.go:4866-4883`), where such a message comes back one ack wait (6 s) later like every other outstanding message.
The Go tests link the server `packages/envoy/go.mod` pins, v2.15.4, and `TestEveryBackloggedMessagePushedAtAVanishingSubscriberComesBackExactlyOnce` (`durable_backlog_cut_test.go`) holds it to that:
with `MaxDeliver` set it fails with messages missing on v2.10.29.

### Take-over

- **Graceful stop** (SIGTERM on the active pod):
  the stopping pod first waits up to 125 ms (`handBackProbesWait`) for a paused session relay to confirm a message that its session has answered (`settleAnsweredProbes`).
  It then stops handing messages to the handler, gives the message in hand its grace, and hands back everything it has not handled:
  it NAKs those messages with a 2 s delay (`handBackDelay`), as one batch in stream order, stops the session relays and waits for what the first wait left of 250 ms (`handBackRelayWritesWait`) for in-flight answer writes and owed role receipts to finish, and then releases the lease marked `unsettled`.
  A message in hand whose grace runs out has its handling cancelled.
  A retry uses the same hand-back delay (`handBackCancel`):
  a retry due at once would be pushed back to the stopping pod alone, or, once its subscription is gone and before the standby subscribes, to no subscriber, and then wait out its ack wait.
  A message for a session with no record still reaches its decision: it either returns to the next pod or stores its wake report before acknowledgement.
  A standby takes the released lease at its next poll and settles (below):
  it subscribes at once and holds what it receives until every outstanding message is in its hands, or until the stopping pod's clean-hand-back mark is there and the hand-back delay and a second (3 s) have passed since it subscribed, then delivers in stream order, so per-session order is kept.
  The stopping pod keeps its subscription meanwhile, since nats-server loses a message whose first delivery is still in its send queue when the deliver subject's last subscriber goes:
  it NAKs with the same delay each message that reaches it after the stop, a repeat of one it already handed back included (three NAKs of one message at most, `handBackNaksMax`, then it drops it), and reads the lease record every 250 ms (`lingerPoll`) until it names another holder with `subscribed` true (which that holder writes once the server has accepted its subscription), or for 3 s (`lingerMax`) after the batch at most.
  When no other pod has taken the record, there is no standby to wait for and it stops waiting;
  no end but a subscribed holder comes before 1 s (`lingerUntaken`, two standby polls) and one poll have passed since the release, however far its 3 s cap has run, so a standby taking the record has the deliver subject held for it while it subscribes.
  Then it drains the subscription, for 2 s at most (`handBackDrainWait`).

  Once that is done the stopping pod writes the mark, `handback.<durable>.<the revision its own
  release wrote>`, and only when every part of the hand-over went through:
  its own release wrote that record (a release its lease loop outlasted writes none), the term had no lost node's push binding open beside it (`stale_binding` false on the record it released), the message in hand's handler returned rather than ignoring its cancel, its linger ended by reading another holder `subscribed`, and the server confirmed its drain rather than the 2 s drain wait running out.
  So everything it handed back is back within the standby's 3 s hold.
  A stop that falls short of any of that - no standby took the record, no other holder was subscribed when the linger ended, the successor's subscribe never reached the server, the release timed out and a later one wrote the record, a lost node's binding stood beside the term, or a handler was still running after its cancel, holding a message nothing keeps alive once the term stops - writes no mark, and what the durable pushed meanwhile may have gone to no subscriber, or to that binding alone, so the next holder settles for an ack wait instead (below).
  A write of the mark that fails, or that outlasts its 250 ms (`handBackMarkWait`), costs the same and nothing more.
  The stop's own line says which of those it was (`no_mark`).
  The standby delivers about 2 to 3 s after the stop (the hand-back delay and a settle read), about 3 to 4 s after it when a message waits out a retry's delay and holds the hold to the mark, plus the message in hand's grace when it takes it.
  The tests bound it at 10 s.

- **Hard stop** (SIGKILL, node or network loss): a standby takes the expired lease about 5 to 6 s after the last renewal (the TTL and one poll).
  Its term must settle: it subscribes at once, beside the dead pod's push binding when the server still counts a lost node's connection, and holds every message it receives, keeping it alive with `InProgress`, until every message the durable has outstanding is in its hands.
  It reads the durable every 250 ms (`settlePoll`) and ends the hold once `NumAckPending` is no more than the messages it holds, or at the cap of one ack wait and a second (`settleMargin`), 7 s after it subscribed;
  then it delivers the held batch in stream order and goes on live.
  The messages the dead pod had in hand come back one ack wait after its last `InProgress`, and those the server pushed to a lost node's connection alone before the standby subscribed one ack wait after that push, so all are back within the cap:
  they land in the held batch and a session keeps the order of its events.
  With nothing outstanding the hold ends at its first read and messages reach their sessions about 5 to 6 s after the last renewal;
  otherwise once the dead pod's messages are back, or when a message waits out the rest of a retry's delay (a failed delivery's 30 s, an unplaceable delivery's 5 s, a copy held for its session's own consumer's 9 s, `consumerCopyHold`), once that rest ends or at the cap, whichever comes first.
  A message whose delay ends after the cap stays outstanding and arrives after the hold, as it would have on the dead pod.
  A copy held for its session's own consumer is such a message to the standby, which cannot tell it from one the dead pod had in hand; the pod's own held copies are not: a settle hold counts each copy its own pod holds as in hand while that copy's hold runs, since it comes back only to be decided and is delivered to nobody (`unplaceableDeferrals.consumerHoldsWaiting`, `receiveTerm.settle`).
  So a pod whose late join adopts its own subscription over a dead holder's record ("Without the grant: no-lease mode" below) ends its hold at its first read when nothing but its own held copies is outstanding.
  Only the durable's own work waits for the hold (wake reports, hand-offs, the fan-out): the session relays start before it.
  The tests bound it at 15 s, an idle session after a node or network loss included (`TestTwoPodsNodeLossDeliversAnIdleSessionsNextMessagesWithin15s`).
  A server lost with the dead pod's node can leave a request of the take-over unanswered.
  So each read of the durable through `readListenerDurable` (among them the take-over's preparation, the bind and the bind's claim, the reconnect check, the probe, the settle hold's reads, the hand-back read and the start's read) sends its `CONSUMER.INFO` again 1, 3 and 7 s after its first request while none is answered, leaves every request open until the read's bound, and takes the first answer to any of them (`readDurableAgain`).
  The bound is the caller's deadline, or 10 s (`bus.RequestTimeout`) where the caller sets none, and a repeat due after it is not sent.
  One lost answer then costs the take-over about a second, not the bound and a `durablePoll`.
  An error answer and a lost connection end the read at once; `/healthz` reads the durable with one request.
  The server keeps the lost pod's pull request on the session's consumer for up to 30 s (`sessionPullExpires`), and while it lasts the request would take the session's next message, which would come back only after the consumer's ack wait (60 s, `bus.SessionConsumerAckWait`), late and behind later ones.
  So a relay that the gain of a receive term starts, where the pod took the lease from an expired record as the take-over after a node loss does, makes its session's consumer again at its ack floor, before it pulls, where the server reports a pull request waiting on it, until a restart of that relay works (`relayRun.gained`, `bus.SessionConsumers.RestartAtFloorDroppingRequests`): no request of its own waits then, and the delete ends the lost pod's.
  A consumer that such a gain's list read with a waiting request is not kept as listed (`KeepListed`).
  A term taken from a released record or an absent one, or held with no lease, keeps a consumer that a request waits on where nothing awaits an ack: only an expired take follows a holder that may have left a pull waiting, since a holder that released its term unsubscribed its pull's inbox as the term ended, which ends its request, a record the bucket holds none of was never written or was dropped at its 20-minute MaxAge, long after a lost pull's 30 s, and a term with no lease has no record that names a lost holder, so a request that waits then is taken as another listener's.
  A pod that is killed or stops closes its connection, which ends its requests.
  A pod that takes its own lease back after such a loss drops the requests that its earlier term left on the consumers, before it pulls (`sessionRelays.mayMeetOwnRequest`).
  A consumer list read while an old request could still take a message is not used to restart that session, even if the request ended before the restart.

- **Subscription evidence and a clean stop after a hard one.**
  `subscribed` is written by an immediate renewal only after the server has accepted this holder's subscription.
  A take turns its predecessor's `subscribed` into `stale_binding`, and carries `unsettled`.
  Only `stale_binding` permits receiving beside a push binding; settling alone does not.
  A pod that merely waited for an old build never invents that evidence after a lapse, receive loss or bucket loss.
  A holder that finds the durable not push-bound clears `stale_binding`.
  A holder whose term is a hand-back candidate (below) clears it too once that hand-back's mark is there:
  the mark says the binding it subscribed beside was the stopping pod's own linger.
  The first graceful release keeps the flags and stays before the drain, so the successor may subscribe beside the draining holder without a delivery gap.
  After the drain completes, a second write at that release's revision always clears `subscribed` and clears `stale_binding` if a durable read proves it unbound.
  The server can count the drained subscription for a moment longer, so where the released record carries `stale_binding` the stop reads again every 20 ms (`handBackReadEvery`), for 250 ms at most (`handBackReadWait`).
  Elsewhere the answer clears nothing, and the stop reads once.
  Where the first release failed, or its record could not be cleared after the drain, the stop reads and clears once more after its second release by the same rule.
  It waits then for a late end of the binding only if no earlier read proved the durable unbound.
  A conflict leaves the newer holder alone.
  An unfinished drain or exhausted stop budget leaves the flags unchanged.
  `unsettled` remains until the outstanding-message hold ends, so a stop during that hold hands the debt on.
  `ack_wait_owed` is the ack wait the releasing term still owed its successor:
  every term that must settle owes one from its acquiring write until its own settle hold ends, one taken from a hand-back included, so every release - a stop, a lapse, a give-up, a stop before the term ever subscribed - writes the debt as the term stands, a release during a lapse or after a lost receive connection writes it set, and every take writes it false.
  A release the lease's loop outlasts (`handBackReleaseWait`, 2 s) writes no record and records the debt instead, so the release that lands after the linger has let go of the deliver subject carries it, and that release is vouched for by no mark.
  The successor's term is a hand-back candidate when the released record it took carries `unsettled` without `ack_wait_owed` and without `stale_binding`.
  Its settle hold then ends at the hand-back delay and a second once the mark for the revision it replaced is there, read every `settlePoll` inside the hold.
  Otherwise the cap is one ack wait and a second:
  the messages the stopping pod handed back come back after the hand-back delay to the next pod and to a lingering binding alike, but one that went to such a binding alone, or to no subscriber at all once the linger ended, or that a dead pod before the stopping one still held, comes back one ack wait later.
  A mark that cannot be read leaves the ack wait's cap standing, so a bucket that does not answer costs 4 s of a hand-over and no message.

- **A holder that cannot use the durable.**
  A holder whose reads, creations, policy corrections or subscribes of the durable fail retries every second (`durablePoll`), timing the give-up from the start of the first failure since its term began or an attempt last succeeded.
  The alarm counts from the start of the take-over until the pod receives, and from that first failure afterwards:
  at 135 s (`durableTakeoverAlarmAfter`) it logs `lease holder cannot deliver from the durable` at ERROR, with the failure as `reason` and `waited_ms`, which the AWS `subscribe-exhausted` alarm matches; once failures themselves have lasted 135 s it gives the lease up:
  it releases the record, keeping `unsettled` and `ack_wait_owed` as its term left them, so the next holder settles as this one would have, and a standby takes the record at its next poll.
  The pod goes back to standby and does not take back the record it released for two standby polls (1 s), so every other standby has its chance first;
  a pod that runs alone takes it back after that and tries again, alarming again at the end of each stuck term.
  A listener without a lease has no one to give it to: it keeps retrying and logs the line again every 5 min (`durableTakeoverAlarmEvery`).
  A read, create, policy correction or subscription that the NATS grant refuses gives no lease up.
  Every pod uses the same NATS user and would be refused alike.
  Restarting each pod would delay recovery once the grant is fixed.
  The holder keeps the lease and tries again, logging `durable consumer refused by the NATS grant; retrying` at ERROR at every try, with the refused `subject`, the server's text in `error` and `retry_in`, which starts at 1 s and doubles up to 30 s (`refusedBackoff`);
  its alarm line comes again every 5 min while the refusal lasts, and `/healthz` answers 503 from the first refused try until a try succeeds.
  The same rule applies to a refused resubscription after the client replaces its connection.
  That refusal does not count as a lost receive connection.

- **A holder whose receive connection is lost.**
  The lease and the durable ride two connections, so a pod can renew a lease it receives nothing on:
  the main client's link freezes or its hub stops answering, nats.go declares the connection stale two to three seconds later (`bus.WithSilentCutDetection`) and reconnects about a second after that, while the lease's own connection renews throughout.
  A holder whose receive signal has been down for `leaseReceiveLost` (3 s) stops renewing and releases the record with the WARN `listener lease released: the receive
  connection is down`, naming `down_ms`; a connection back inside those 3 s costs it nothing, not even a new term.
  The release carries `unsettled` for messages a subscribed term may have left outstanding and `ack_wait_owed` set, and preserves evidence that its subscription can still be bound.
  A term that only waited for an old build's binding does not acquire subscription evidence from losing its connection.
  The successor settles, but receives beside a binding only when the record carries `stale_binding`.
  With `ack_wait_owed` set the successor's term is no hand-back candidate, so its settle hold keeps its 7 s cap, and no clean-hand-back mark vouches for a release no hand-over went through.
  The receive loop ends the term as it ends any lost lease - it drops the subscription and leaves what it queued to come back at its ack wait - since nothing can be NAKed over a connection that is down.
  Where the bucket answers the lease's calls at once and takes the release, and a standby's own receive connection is up, the take-over delays a message that the stream stores as the connection is cut by
  up to 3 s before nats.go declares the connection stale (`bus.WithSilentCutDetection`), up to the holder's 1 s renewal round before the lease reads the signal down (`leaseRenewEvery`), the 3 s bound, the standby's 0.5 s poll (`leaseStandbyPoll`) and its 7 s settle hold (`consumerAckWait` and `settleMargin`), plus the standby's subscribe and the delivery itself.
  The settle hold is the durable's: a session's own messages ride its consumer, which the cut pod's relay still pulls until the term ends, so what waits is a message published between that end and the successor's first pull: the standby's poll, its start, and its relays' wait beside the lost connection's binding, which no standby mark ends, so it lasts the 2.5 s cap from the standby's acquisition (`besideCap`: a standby poll, a renewal and `relayFormerSettle`; "Without the grant: no-lease mode" below says why the relays wait there).
  A message that also waits for something else, such as the retry of a failed delivery, can take longer.
  A role message that a client publishes straight onto NATS has no such bound: the role lane has a connection of its own, so the cut pod goes on taking messages that it cannot forward, and each waits until the main connection is back, or is lost.
  One sent through a ready pod's `POST /v1/messages/publish` does not use the role lane.

- **A cut holder after its release.**
  No standby takes the lease while its own receive connection is down - not an absent record, not a released one, not an expired one - so the cut pod does not take back what it just released;
  it stands by again, and may take the lease, once the connection is up.
  A holder whose renewals have lapsed still renews while its connection has been down less than those 3 s, and so resumes its own record; at 3 s it releases the record instead.
  The holder stops holding before it writes the release, so a release that lands while its reply is slow or lost leaves no moment in which this pod and the standby that took the record both count themselves the holder.
  A release the bucket does not take ends the hold all the same, with no renewal after it:
  the record stays unreleased, and a standby takes it as an expired one once the TTL has passed, and settles.
  That holds whatever the lost route does to the pod's reconnects.
  A route that drops its packets rather than refusing them leaves every reconnect dial hanging for the connect timeout, with nats.go's connection lock held throughout, so the lease would read the signal only between dials:
  it reads atomics instead ("The delivery lease" above), and the release lands on its own bound.

The lines to read are `listener lease acquired` (with `from`:
`absent`, `released` or `expired`, and `settle`, `stale_binding`, `hand_back` - the term is a hand-back candidate - and `replaced`, the revision its mark would be keyed by), `listener lease term must settle; receiving at
once and holding what arrives until the durable's outstanding messages are in hand` (with `cap` and `hand_back`, and `adopted` when a lease that joined holds the term it took over), `durable still push-bound by an earlier lease holder; receiving beside it`, `settle hold ended;
delivering the held messages in stream order` (with `outcome` `settled`, `cap` or `handed back`, `held_ms`, `messages`, `ack_pending` and `hand_back_marked`), `settle hold: hand-back mark read
failed; holding on` (with `error`), `durable receiving` (with `lease`, `waited_ms` and `settle`), `handed the durable's messages back to the next holder` (with `handed_back`, `lingered_ms`, `linger_end` `receiving holder seen`, `not taken` or `timeout`, `renaked_repeats`, `dropped_repeats`, `hand_back_marked` and, when that is false, `no_mark`:
why no mark was written), `cancelling the message in hand after the shutdown grace` (with `grace`), `the message
in hand was still being handled after its cancel`, `clean hand-back not marked; the next holder
settles for an ack wait` (with `error`), `durable consumer read failed; retrying` and `durable subscribe failed;
retrying` (with `error`), `durable consumer refused by the NATS grant; retrying` (ERROR, with `subject`, `error` and `retry_in`), `lease holder cannot deliver from the durable` (ERROR, with `reason` and `waited_ms`), `giving the listener lease up: this pod cannot deliver from the durable`, `listener
lease lost: another listener holds it`, `listener lease released: the receive connection is down` (WARN, with `down_ms` and the `revision` it released), `listener lease released`, `listener lease not released; a standby takes it once it expires` (WARN, with `error`), `listener lease lapsed: its renewals failed for the lease's validity` (WARN), `listener lease resumed: a renewal after its validity found its own record current` (with `term` and `revision`), `listener lease state unavailable` (WARN, with `action` and `error`, once per failed-call streak), `listener lease state available again`, the bucket reopen lines above, `settle hold: durable read failed; holding on` (WARN, with `error`) and `settle hold: durable read recovered`.

### Graceful stop order

On SIGTERM or SIGINT, once `/v1` serves (`shutdownListener`):

1. the self-health monitor, the background passes over the stores and the `listener_ready` loop stop, and so does the last-seen bucket's open while it still tries the bucket (`stopLastSeen`), and role handovers started by requests are cancelled and accept no new work;

2. receiving stops, inside a 10 s budget the HTTP stop shares:
   the holder-only loops are told to stop, and the listener waits, unless it has lost the lease, up to 125 ms (`handBackProbesWait`) for a paused session relay to confirm a message that its session has answered (`settleAnsweredProbes`).
   The handler then takes no more messages, and the message in hand gets 3 s (`inflightGrace`) before its handling is cancelled.
   Its handler has a second more (`inflightCancelWait`) to return.
   A cancelled handling is a retryable failure: its ledger attempt is cleared, and the handler's next retry NAKs the message with the 2 s hand-back delay, while a delivery call already under way runs to its own time limit.
   A no-record delivery still decides whether to return the message or store its wake report, at any delivery count.
   A message on the broker's lane or the notice lane is read again first: if that read fails once the handling is cancelled, the message goes back.
   Every message not handled (queued, or held by a settle hold) is NAKed with the 2 s hand-back delay in stream order; the session relays then stop and wait for what the first wait left of 250 ms (`handBackRelayWritesWait`, inside `handBackMax`) for in-flight answer writes and owed role receipts before the lease is marked released and `unsettled` (2 s at most).
   The subscription then stays until the lease record names another holder `subscribed`, 3 s after the NAKs at most and 1.25 s after the release at least (the floor that holds the deliver subject while a standby subscribes), and then drains (2 s at most); when every part of the hand-over went through, the clean-hand-back mark is written (one bucket call, 250 ms at most, `handBackMarkWait`).
   The stop budget bounds both of these relay waits, the release, the post-drain durable reads (250 ms at most together) and the post-drain lease clear (250 ms at most), both a second time where the first release or its clear failed, while the flush and drain use their own bounds.
   These bounds add up to 11.25 s (`handBackMax`), so a hand-back whose every step runs to its bound outlasts the 10 s budget.
   The stopped relays' settle is not in `handBackMax`: the shutdown's next step waits up to 750 ms (`relaySettleGrace`) for each stopped relay to settle the frame it had unanswered.
   The budget also bounds how long the shutdown waits for the receive stop.
   Past it the shutdown goes on to the relays, the HTTP stop and the kept reports with no time left, while the hand-back may still be running.
   Before it closes the lease's own connection and drains the NATS client (step 7), the shutdown waits for that hand-back until 11.25 s (`handBackMax`) after the stop began, so a hand-back inside its bounds writes its mark however soon the steps in between return.
   A hand-back still running then is cut off by the listener's own shutdown, not the runtime's kill: the lease's connection closes under a mark write still in flight, and `client.Drain` ends the subscription of a hand-back still lingering or draining.
   So a longer grace period in the runtime keeps no more marks, and after a stop that wrote none the next holder holds until its messages settle or its 7 s cap.
   A listener without a lease drains its subscription and NAKs what it has not handled at once, in stream order;

3. each relay the term's end stopped settles the frame it had unanswered, up to 750 ms (`relaySettleGrace`), out of what the receive stop left of the budget, then returns to the server, with a nak, every message it still holds, the frames the settle left in doubt among them (`sessionRelays.release`), and has the server confirm those naks, so the pod that receives the durable next is delivered them at once.
   It returns them, and passes on the session's naks and progress, only until the pod that takes the lease may act on the session's consumer (`sessionRelays.handOverLeft`): while this pod holds the lease, to its loss deadline, and after its release, for the 1 s that pod waits before it restarts a session's consumer, shortened to 800 ms for the two pods' clock rates (`lease.UntilHandedOver`).
   What is left then it does not give back, and the next pod's restart at the ack floor sends it once more ("When a session can see a message twice" below).
   The session's `done` is acked through the whole grace whatever the bound: the server acks by stream sequence only and ignores an ack above the consumer's delivery pointer (nats-server v2.15.1 `processAckMsgLocked`), so an ack, which names a message the session holds, can at most drop a redelivery of it on a consumer created again, and loses, repeats and reorders nothing.
   A listener without a lease, whose term ends with the shutdown itself, returns nothing;

4. the HTTP server shuts down within what is left of the budget, and then the endpoints for Dispatch take no further request and answer those they have begun within the same budget;

5. the work on base pushes ends after the HTTP server and, where the listener reads cloud queues, after that reader.
   It works off the pushes that the listener still holds, for 5 s at most (`lastPushWork`), and the stop waits for it within the same 10 s budget.
   A push it does not finish keeps its note, and the next scan of the listener that holds the delivery lease works it off.
   Role handovers are then joined within that budget, and the role lane drains (5 s);

6. the reports that the listener still keeps are tried at once, within what is left of the 10 s, and the cache watchers stop;

7. once the receive stop's hand-back has ended, or 11.25 s have passed since the stop began (step 2), the NATS client drains while the lease's own connection closes, and the stop waits for a delivery, a request or a report of one that still runs.
   All of these share 13 s.
   At their end each report that is still open logs its line and is counted;

8. the listener writes its stopping record, and then the event lines still queued, until the stop's 28 s have passed.
   No report's line begins once it writes that queue.

The process exits 1.
A runtime must allow about 28 s after SIGTERM; give it 30 s.
The hub's listener pod gives it 40 s, the 5 s pre-stop wait included (`terminationGracePeriodSeconds` in `infra/gcp/testdata/clustered-hub-listener-pod.golden`).
A lease left unreleased (the budget ran out) is taken by a standby once it expires, as after a hard stop.

## Start: what ends it and what it waits out

From `main` until `/v1` serves and the lease starts, each failure of the start falls in one of three groups, by what decides it (`start_rule.go`).
This section is the one statement of that rule; the code and the other guides point here.
A failure that fits more than one group is judged in one order at every step: a credential still refused at the connect's last try, an answer from the cluster's state, the grant's refusal, a connection limit, a NATS that does not answer, the account's or the server's state, another stream holding the subjects of a bucket or the notification stream, then anything else (`startStep.classify`).
Five checks that belong to one step each are asked before that order (`startHook`): at the NATS connect, an edge listener's stream the server does not hold yet; at the later connections, a nats-server release below the listener's floor; and at the listener state bucket, a missing bucket with `ENVOY_STREAMS_OPERATOR_MADE=1`, a grant that refuses the bucket, after which the listener delivers without a lease, and a refused credential, waited out under what is left of the start's wait.
Each kind of refusal backs off on a wait of its own, so a refusal of one kind that follows another's waits from 1 s again.

### The listener's own configuration ends the start

  An error that the listener's settings alone decide ends the process, exit 1, with one line that names it:
  no retry gets past it, and a crash loop that carries its name is the signal an operator needs.
  These are `config.Load`'s refusals, the instance name (`listenerInstance`), a missing, malformed or out-of-range setting (the API auth, OIDC, Google, broker-token and sender-limit settings, the webhook settings, the session windows and the periods), the listening socket, an origin `ciphertoken.New` refuses, and the NATS credential: a seed the connect cannot read, or a credential the server refuses.
  A credential the server refuses ends the start only once the start has waited it out: a hub's servers refuse a new nkey until each has reloaded a configuration that names it, so each connect of the start, the main client's (`connectListener`), the session consumers', an edge listener's relay sockets' and the role lane's (`openStartConnection`), tries again after 1 s, each wait doubling up to 10 s, for up to 180 s counted from the start's first try (`listenerCredentialWait`, `bus.WithCredentialWait`).
  An edge listener reads the stream in place of the reconcile, inside the same wait: a refusal of that read, an authorization one or the grant's, is waited out the same way.
  An authorization refusal of the read that outlasts the wait ends the start as a refused connect does, the read wrapping it beside its own error (`startCredentialRefused`).
  Every other failure of the read is the start rule's below, since the grant, another program or NATS lifts it: a grant that still refuses the read once the wait is over, a stream the server does not hold, and a read that did not answer (`streamReader.present`, `connectListener`).
  Each refusal is logged at WARN with the wait that follows it (`envoy nats credential refused at start; trying again`), `/healthz` answers `503` `unhealthy` with the error `nats credential refused: <refusal>` meanwhile, and `/livez` `204`; `/healthz` stops naming the refusal once that whole connect step has passed, the stream's reconcile included.
  A refusal that outlasts the 180 s ends the process, exit 1, its last line naming the credential (`nkey user <public key>`) and the refusal: `connect to NATS and reconcile the ENVOY_NOTIFICATIONS stream: ...; the NATS credential: ...` for the main client (`startFailureLine`), and the step's ERROR with `nats_credential` for a later connect (`natsStart.stepFailed`).
  So does a connect begun once the 180 s have passed, which waits no refusal out, when the last of its ten dials, a second apart, is refused: its last line names the credential the same way (`connectListener` and `openStartConnection` record the refusal).
  The delivery lease's own connection (`openDeliveryLease`), which `bus.Dial` makes and which takes no credential wait of its own, waits out a refused credential under the same 180 s: each refusal logs `listener state bucket connection's credential refused at start; trying again` at WARN with `retry_in`, a wait that starts at 1 s and doubles, and `/healthz` names it meanwhile; one that outlasts the wait ends the start with `listener state bucket connection failed` at ERROR naming `nats_credential`.
  A setting that refuses that connection before it dials, a NATS URL that is not this machine's among them, ends the start at once, `listener state bucket open failed` at ERROR.
  A connect's last try decides: one that got past a refusal and then failed ten dials in a row for another reason ends with the last of those errors, naming the earlier refusal beside it, and the start judges it by that last error (`bus.FinalTryRefused`), so a later connect's connection the server refuses for its connection limit is tried again, below.
  The main connect judges its last try the same way (`bus.LastTryError`): an edge listener whose read of the stream the grant refused, and whose later dials then reach a server that takes no nkey, ends the start on that server's error, naming the refusal beside it, and does not wait for the grant as if the read were still refused.
  A grant that refuses the stream's reconcile after the connect got in is no refusal of the credential, and neither is a grant that still refuses an edge listener's read once the 180 s have passed: each is the grant's, below.
  A restarted pod reads its credential again, so a fixed seed is taken at its next start.
  A durable that carries an idle heartbeat or ack policy NATS cannot change in place ends it too (`subscribe refused, shutting down`, "Recreating the durable" below): only an operator who recreates it gets past it.
  The NATS connect ends it too on a refusal that a setting of the listener answers: a server that takes no nkey (`nats: nkeys not supported by the server`), and a stream whose byte limit or copies the account has no room or tier for, `ENVOY_STREAM_MAX_BYTES` above the account's limit (JetStream error code 10122) or unset where the account requires one (10113), and no tiered limit for the copies `ENVOY_NATS_REPLICAS` asks (10120).
  With `ENVOY_CI_LANE=on`, a topology table that declares no `ENVOY_CI_EVENTS` row ends it too, before the webhooks open, with one ERROR naming the stream (`ciLaneRow`): the table is the listener's code, and only another build gets past it.
  An unclassified answer to either start-time stream read also ends the start, exit 1, as an unclassified store-open answer does.

### An answer from the NATS cluster's state, or a refusal only the grant, the account, the server or another program can lift, keeps the pod up, and the start tries again

  A server answers some requests from its cluster's state and not from the request, even where the answer reads like a refused setting:
  no member can place the copies `ENVOY_NATS_REPLICAS` asks for (`no suitable peers for placement`, JetStream error code 10005; `replicas > 1 not supported in non-clustered mode`, 10074), JetStream is temporarily unavailable (the meta group has no leader, `JetStream system temporarily unavailable`, 10008; `insufficient resources`, 10023), or the member asked leads no longer (10009).
  A NATS rolling restart and a cluster that is still forming answer so, and the same start succeeds once the members are back, with no setting changed; the start reads the code, never the text (`bus.ClusterStateAnswer`).
  The start's opens of the stream (the NATS connect, `connectListener`), the spent-proof bucket (`openSpentProofBucket`), the store buckets (`openStartStore`), the listener state bucket (`openDeliveryLease`), the last-seen bucket (`startLastSeenBucket`) and, with `ENVOY_CI_LANE=on`, the CI events stream's read or create (`openCIEventsStream`) each log `start refused by the NATS cluster's state; retrying` at every such try, with what was refused (`stream`, `bucket` or `buckets`), the `setting` it asked (`ENVOY_NATS_REPLICAS=<n>`), the answer's `code`, the server's text in `error` and `retry_in`, and try again after a wait that starts at 1 s and doubles up to 30 s (`refusedBackoff`).
  The CI events stream's copies are its topology row's, which no setting chooses, so its line names them as `declared_replicas` in place of the `setting`; the topology package returns the hub's answer, and the start reads the same codes from it (`ciLaneClusterState`).
  The reads of the notification stream's server time (`serverTimeStep`) and, with `ENVOY_GITHUB_CI_COPIES=on`, the CI copies stream's identity (`openCICopyEpoch`) use the same rule, naming the stream but no replica setting because they ask for no copies.
  The line is an ERROR from the first try, except for 10008 and 10023, what a routine JetStream leader change answers until its election ends: those are a WARN until the step's first of them came 30 s before, and an ERROR at each try after (`clusterUnavailableWarnFor`).
  A NATS grant that refuses the stream's read or create at the reconcile, or an edge listener's read of it once the 180 s credential wait is over (`notification stream refused by the NATS grant; retrying`, with the `stream` and the `grant` it lacks, the edge's own on an edge listener), the durable (`durable consumer refused by the NATS grant; retrying`, "A holder that cannot use the durable" above), the spent-proof bucket (`spent-proof bucket refused by the NATS grant; retrying`), a store bucket after the copied-bucket preflight has passed (`KV bucket refused by the NATS grant; retrying`, with the `bucket` and the `grant` it lacks), the CI events stream's read or create with `ENVOY_CI_LANE=on` (`CI events stream refused by the NATS grant; retrying`, with the `stream` and the `grant` it lacks, `infra/core WebhookListenerHostPermissions`), the role lane in both its queue groups (`role lane refused by the NATS grant; retrying`) or the session relay's reply subscription (`session relay reply subscription refused by the NATS grant; retrying`) keeps the pod up and backs off the same way, each try logging its line at ERROR with the refused `subject`, the server's text in `error` and `retry_in`:
  every pod of the machine connects as the same NATS user and would be refused alike, and an exit would only send each pod into a crash loop whose backoff delays the recovery by minutes once the grant is fixed.
  A copied bucket's grant refusal found by the preflight (`awaitCopiedBuckets`) instead shares the keeper's refusal record: one WARN names the refused subject, and no further read is sent during the ten-minute backoff.
  The pod stays live and unready; once a later read succeeds, the same process continues its start.
  The start's server-time read and CI copies identity read also retry a grant refusal, with `notification stream refused by the NATS grant; retrying` and `CI copies stream refused by the NATS grant; retrying`.
  A nats-server release the listener refuses (`natsversion`'s floor, asked as the session consumers' connection opens) is waited out the same way, `nats-server release below the listener's floor; retrying` at ERROR at each try with the server's `release`, the `floor` the listener needs and `retry_in`: the session consumers open before the role lane, so meanwhile no role message is forwarded and no frame relayed, no durable is received, and `/v1` answers 503 `service starting`.
  A server that refuses the role lane's or the session consumers' connection itself, as an account at its connection limit does, is named and backed off the same way (`role lane connection failed; retrying`, `session consumer connection failed; retrying` at ERROR): those connections take the settings the NATS connect already took, so no failure of theirs is the listener's configuration's (`openStartConnection`).
  The NATS connect itself that a connection limit refuses, the server's own or the account's (`nats: maximum connections exceeded`, as the server's own limit answers the connect's handshake, or `nats: server maximum connections exceeded` on a connection already connected; `nats: maximum account active connections exceeded`), is backed off the same way too, `NATS connect refused by a connection limit; retrying` at ERROR at each try (`connectListener`, `connectionLimitRefusal`): the limit is the account's or the server's state, which other connections change, and every pod of the machine connects as one NATS user.
  So is the delivery lease's own connection, `listener state bucket open failed; retrying` at ERROR at each try (`openDeliveryLease`).
  The server's own limit sends its `-ERR` and closes before it reads the connect's `CONNECT`, so the close can refuse the `PING` nats.go writes after it ("broken pipe"); a bus socket reports such a write of the handshake written, and nats.go reads on to the server's words (`severableConn.Write` in `internal/bus`), so each try names the limit.
  An account at one of its JetStream limits is backed off the same way at the stream's create or update (`notification stream refused by the NATS account's limits or the server's state; retrying`, with the `stream`), the spent-proof bucket (`spent-proof bucket refused by the NATS account's limits or the server's state; retrying`, with the `bucket`), the listener state bucket (`listener state bucket refused by the NATS account's limits or the server's state; retrying`, with the `bucket`) and a store's buckets (`KV bucket refused by the NATS account's limits or the server's state; retrying`, with the `buckets`), each try logging its line at ERROR with the answer's `code`, the server's text in `error` and `retry_in` (`bus.AccountStateAnswer`, `bus.BucketAccountStateAnswer`).
  Those limits are the account's resources (JetStream error code 10002), its consumers (10026, which the stream's compiled consumer cap of 24000 meets in an account whose `max_consumers` is lower), its streams (10027), its memory or storage (10028, 10047), and, at a bucket, whose byte limit is the listener's code and no setting, an account that requires every stream to set one (10113).
  Any other answer whose HTTP status is 500 or more, the server failing a request it took, is backed off the same way, a 503 that the third group below reads first waited out there instead, but for a configuration the server finds invalid (10052, which an `ENVOY_SESSION_MAX_AGE` below the session bucket's two-minute duplicate window draws), which ends the start.
  An operator who raises the account's limit or frees what it counts, or the server's recovery, lifts each with no change to the listener, and every pod of the machine shares the account.
  Both start-time stream reads back off on account or server-state answers under the same rule.
  A bucket or stream whose subjects another stream holds (JetStream error code 10065) retries at ERROR on the 1 to 30 s backoff.
  The line names the bucket or stream and `retry_in`.
  This applies to every bucket-open start step, the notification stream's connect, and the CI events stream.
  The other program can remove its stream, so the listener stays live and unready rather than exiting.
  An edge listener whose read finds no stream on the server is backed off the same way, `notification stream not held by the NATS server, and an edge listener may not create it; retrying until a shared listener creates it` at ERROR at each try with the `stream`, the read's `error` and `retry_in` (`connectListener`, `errEdgeStreamMissing`): a shared listener, whose grant may create the stream, lifts it.
  Any other failure of the CI events stream's read or create is backed off the same way, `CI events stream read or create failed; retrying` at ERROR at each try with the `stream`, the `error` and `retry_in` (`openCIEventsStream`): an answer the hub gives to the request itself, as a stream of another program that holds the lane's subjects or an account with no room for the row's copies or bytes draws, and a member that still lags behind the stream's create among them.
  The stream and its consumer are the topology row's, which no setting of the listener's changes, so another program, the operator or the hub itself lifts each.
  With `ENVOY_STREAMS_OPERATOR_MADE=1` the start makes no CI events stream, and a missing one ends it with an error that names the topology Job, the stream's maker (`operatorMadeStreams`).

### A NATS that does not answer keeps the pod up, and the start waits for it

  A dial no server answers, a server that ends the handshake because the connect's CONNECT came after its `auth_timeout` (`nats: Authentication Timeout`), a request no server answers, an edge listener's read of the stream that drew no answer, a connection that closed under a step (the stream's ensure finding it closed as it reads the server's version among them), a request sent while nats.go reconnects the connection (`bus: NATS is reconnecting`, `bus.ErrReconnecting`), and a step the start's hang guard ends (36 s for one open of the stream or of a bucket, `bus.EnsureKeyValue`) are tried again every 2 s (`startRetry`, `natsConnectionError`) with a WARN, for as long as NATS takes:
  `NATS connect failed; retrying`, `<store> open failed; retrying`, `spent-proof bucket open failed; retrying`, `listener state bucket open failed; retrying`, `last-seen bucket open failed; retrying`, `notification stream read failed; retrying`, `CI copies stream read failed; retrying`, `CI events stream read or create failed; retrying`, and, once the ten dials of the session consumers' or role lane's connection found no server, their connection-failed retry lines.

An answer to the CI copies stream's identity read from a copy that is not the stream's leader (`bus.ErrNotFromLeader`) follows the same WARN and retry rule.
That answer supplies no epoch; the start waits for the leader's answer.

Meanwhile the pod is live (`/livez` 204) and not ready (`/healthz` `503 starting`, or `503 unhealthy` naming the refusal while a connect waits out a refused credential), `/v1` stays closed, and a SIGTERM or SIGINT ends it at once.
The start installs no handler for either before the listener can keep a report; from then on it names each report that it still keeps and exits 1.
`host:Listener` waits at most 90 s for its health check unless `waitForHealthy: false`, so `pulumi up` fails when the listener takes longer to become ready.
ECS replaces an `aws:WebhookListener` task whose health check keeps failing: that check reads `/healthz` until it has passed once with a status other than `starting`, and `/livez` from then on.

The listener state bucket's grant refusal ends nothing either: the pod delivers without a lease, tries the bucket again by this rule, and joins the lease with no restart once a grant lets it open the bucket ("Without the grant: no-lease mode" below).
With `ENVOY_STREAMS_OPERATOR_MADE=1` a missing listener state bucket is no such refusal: the pod stays up and unready, and tries again on the 1 to 30 s backoff.
Each try logs `listener state bucket missing, and this process makes no store; retrying until it exists` at ERROR, with an `error` that names the topology Job (`bus.MissingStore`).

The last-seen bucket, `envoy_last_seen` ("State the pods share" below), ends nothing and holds nothing back either.
Its open starts once the session registry is open, on the main client's connection, in a loop of its own that neither the lease's open nor the lease's join waits on (`startLastSeenBucket`).
The start waits only for the loop's first try to end, whatever it came to, before `/v1` opens, and that try ends within 6 s (`lastSeenOpenBound`), so a healthy start has the bucket before its first registration.
Each try that fails is tried again by the rule above:

- a grant that refuses the bucket logs `last-seen bucket refused by the NATS grant; keeping last-seen in process and retrying` at ERROR at each try, with the `bucket`, the `grant` it lacks, the refused `subject`, the server's text in `error` and `retry_in`, which starts at 1 s and doubles up to 30 s (`refusedBackoff`);

- an answer of the cluster's state logs `start refused by the NATS cluster's state; retrying` as above, with the `bucket`;

- an account at one of its JetStream limits, or a server that fails the request, logs `last-seen bucket refused by the NATS account's limits or the server's state; keeping last-seen in process and retrying` at ERROR at each try, with the `bucket`, the answer's `code`, the server's text in `error` and `retry_in`, which starts at 1 s and doubles up to 30 s (`refusedBackoff`);

- any other failure, a bucket that does not exist yet and a try that drew no answer within its 6 s included, logs `last-seen bucket open failed; retrying` at WARN, with the `bucket`, `retry_in` 2 s and the `error`.

None of them keeps the pod unready, and none ends it: the pod serves, keeps last-seen times in its own process meanwhile, and opens the bucket with no restart once the bucket exists and the grant, the cluster and the account take the open, logging `last-seen bucket opened: recording each session's last-seen time in it` at INFO.
A try the shutdown cut logs nothing.
An edge listener opens no last-seen bucket: its grant holds no call of it (`natsgrant.Edge`), so it logs `last-seen bucket not opened: an edge listener's grant holds no last-seen bucket; keeping last-seen in process` at INFO once and keeps last-seen times in process.

## Ended pods and accounts

An operator ends one pod or one Google account at the secrets broker when its token has leaked ([the broker's guide](https://cybermonklabs.github.io/legion/broker/operate/)).
A listener with `ENVOY_AGENT_SECRETS_URL` and an `ENVOY_OIDC_*` pair asks the broker about the pod or the account of each identity token that it admits otherwise (`service_ends.go`).
It takes the account from the token's verified email, so where `ENVOY_OIDC_ISSUER` is Google it refuses a token without one.

- The question names the pod's uid or the account's address, and never carries the token.
  A token that the listener refuses by itself, from a stranger or an unlisted account, causes no question.

- An ended pod is refused `401 service_ended` with every token.
  An ended Google account is refused with each token from before its end or from the same second, and gets in with a newer one.

- An answer stands for 6 seconds, and a question adds at most 1 second to a request, or 2 to the first ones after a start.
  A request that runs longer is judged again each second until its answer is written.
  Within ten seconds of its service's end the listener closes its connection, and a wait for checks is first answered `401 service_ended`.
  An answer that was finished before the end can still reach the caller afterwards.

- While the broker does not answer, the listener goes on by what it knows: an ended pod stays out, and the others get in for ten minutes after the last answer to any question, and a request that runs then ends within a minute.
  After that each is refused `503 identity_unchecked` with `Retry-After: 1` until the broker answers.
  The listener asks about itself once a minute, so a quiet hour does not count as silence.

- A broker of a release that does not know the question refuses nobody here, and the listener logs that once.
  The listener then asks it every five minutes whether it knows the question now, and asks about no caller until it does.

The broker must list the listener's own account under `listener` in `BROKER_API_ACCOUNTS`.
A listener with an `ENVOY_OIDC_*` pair may leave `ENVOY_PUBLIC_URL` unset: it then asks these questions and takes no broker token.

## Readiness: `/healthz`

`/healthz` takes no credential and answers within 5 s (`healthzDeadline`): a check that has not answered by then makes the answer `503 {"status":"unhealthy"}`.

- `503 {"status":"starting"}`:
  Until the pod can serve: NATS connected, the spent-proof bucket open, the webhook and `/v1` gates open, and the interest and session copies' first usable reads complete.
  Fresh naming also needs one admitted selection; fixed naming has no selection gate.
  A pod with a lease must have held it once or observed another holder's current unreleased record advance in revision since its first observation; an unchanged dead record does not admit readiness.
  No-lease and edge listeners have no lease-readiness condition.
  A listener that asks the secrets broker whether a caller's pod or account has ended refuses every such caller until the broker has answered it once ([Ended pods and accounts](#ended-pods-and-accounts)).
  So with `ENVOY_OWN_SERVICE_URL` set it stays `starting` while another copy behind that address answers `/healthz` `200` and can admit them: one whose `service_ends` is `true` or absent.
  A copy that gets no such answer there is ready without the broker, as when every copy starts anew in the broker's outage, and does not leave its Service again for this.
  The durable need not be subscribed: a holder waiting out an old build must be ready so the roll can retire that build.
  An unanswered start read keeps the process live and unready.
  The answer carries any reported failure in `error`, `receive_failing_ms` and `missing_buckets`, without a `role`.
  An unadmitted fresh selection answers `503 not_ready`, with `bucket`, `key`, `reason` and `cutover`; one that the listener cannot read answers `503 starting`, with the error once `/v1` is open.
  An identity token issuer it has not read yet keeps it nowhere: the pod becomes ready, reads the issuer in the background, and answers that issuer's tokens `503` with `Retry-After: 1` and the code `identity_unchecked` until it has read it (`refuseIdentityToken`), a check made in `apiAuth` before any route runs.
  Every answer, `starting` included, carries `oidc` and `google`: `false` until the listener has read that issuer, `true` after, `null` for a pair not configured; they never decide the status (`issuer_health.go`).
  `service_ends` is whether the secrets broker has answered this process once whether a pod or an account has ended; a listener that asks nobody leaves it out.
  The start's cache warm-up waits are bounded at 30 s each and can open `/v1` with an incomplete interest or session copy.
  Routes that need that copy answer `503 refilling` while first readiness still waits for both copies' first usable reads.
  Once each fact has been proved, a later loss is reported without closing first readiness again.
  Routes that need a refilling copy answer their own `503 refilling`, so a NATS blip that makes every pod refill does not leave every other route without endpoints.

- `503 {"status":"waiting","missing_buckets":[…]}`:
  While the start waits for a required copied bucket that a read found missing (`envoy_interests`, `envoy_roles`, `envoy_sessions`, and `envoy_ci_state` beside the GitHub webhook route; never `envoy_known_sessions`, which no start waits for).
  The pod stays up until the operator creates the missing bucket with `envoy-infra buckets create`, as named in `error`.
  The same process then continues its start.
  Every `/v1` route answers `503` meanwhile, and so does every webhook route, except while the start waits again because the interest or session registry's open found its bucket deleted after the first wait: the webhook routes are open by then (`openExisting`).
  With `ENVOY_GITHUB_CI_COPIES=on` they open only after the interest copy's warm-up, so a wait again at the interest registry's open keeps them shut.
  A wait again at the CI store's open, which comes before the webhook routes open, keeps them shut.
  On ECS the container health check reads `/healthz` and replaces the task meanwhile; its replacement waits the same way.

- `200 {"status":"healthy","role":"active",…}`:
  The pod receives the durable.
  The body carries the durable's lag, `num_pending` and `num_ack_pending`.
  It leaves both out while NATS still counts the messages that wait, since the number in that answer can be too high.

- `200 {"status":"healthy","role":"standby",…}`:
  The pod is ready, does not deliver, and another pod of the machine holds the lease: `active_instance` names it.

- `200 {"status":"degraded",…}`:
  A transient KV failure the monitor and the NATS reconnect retry, or, on the active pod, a durable whose lag could not be read.
  Also a pod that is the machine's deliverer and does not receive yet - it holds the lease, or runs without one, or has read no holder at all, or the record still names this pod while it no longer holds it (its renewals lapsed, and no other pod has taken the record yet):
  nothing of the durable reaches a session until it receives, so no such answer is healthy.
  `role` is `standby` and `receive` says what it waits for (`preparing the durable`, or `waiting for another subscriber's push binding to end`);
  when its reads, creations, corrections or subscribes of the durable fail, `error` is `durable consumer unavailable: <failure>` and `receive_failing_ms` how long it has failed.
  It stays `200`, as a standby does, so a readiness probe keeps it in service.

- `200 {"status":"degraded","missing_buckets":[…]}`:
  A running pod, active or standby, whose check found a copied bucket missing while every other check that can answer `503` passes: the checks of a cache whose bucket is missing are skipped, so its stopped watcher answers this and not `503`.
  The body carries `status`, the repair in `error` and the buckets in `missing_buckets`, beside the `oidc` and `google` every answer carries: no `role` and no other report.
  The pod stays in service for the routes that need no missing bucket, and a write to a missing bucket answers `503`, except for `envoy_known_sessions`: its store writes nothing (`session.KnownSessions.ReconcileTopicsWithin`), a registration is answered `200` with a warning that its principal is not recorded or, where its token leaves out a private project of the session's entry, `503` until the session bucket's TTL (default two hours) after the entry's `updated_at`, and every claim is refused its handover while the bucket is missing (`knownBucketNotOpenWarning`).
  Without that bucket a session's entry alone says who may change the session: a broker token whose principal and key the entry does not name is answered `503` with `Retry-After: 1` for a registration, a role claim, a deletion or an unsubscribe, a registration only until the same time has passed (`entryRule`).

- `503 {"status":"unhealthy",…}`:
  A NATS flush failed (`nats unavailable`), the role lane's subscription is not valid (`role lane subscription inactive`), a cache watcher stopped;
  on the active pod also its subscription is not valid, the durable is gone, the durable is not push-bound or it delivers to another subject.
  Before reporting an unbound durable, health reads it again after 250 ms, as the self-health probe does.
  An active pod whose receive connection is down answers `nats unavailable`, before and after the lease releases its record at `leaseReceiveLost` (3 s), since the flush is asked first ("Take-over" above).
  `subscription inactive` is the answer of an active pod whose connection is up and whose subscription is not valid.
  A refused resubscription is different: the pod keeps the lease while it retries, and the unhealthy answer carries the refusal's reason and duration until the server accepts the subscription.
  Also the failing durable above once it has failed for 135 s:
  a lease holder gives the lease up then and answers as a standby, so only a listener without a lease, which keeps retrying, stays unready.
  And the durable the NATS grant refuses, from the first refused try until a try succeeds: the holder keeps the lease and stays unready, and `/livez` answers `204` throughout, so nothing restarts it ("A holder that cannot use the durable" above).
  One case differs: while a pod receives, its durable is deleted and the grant refuses to create it again.
  The self-health monitor then ends the pod at its third failed check, and only its ERROR `self-health rebuild failed`, logged at each of the three, names the refusal, in `error`.

Every healthy answer also carries the body fields it always did (`ci_cache`, the session registry's fields).
A standby is ready: route traffic to it.
A pod stays unready until it has proved each first-readiness fact above; a later loss is reported without closing first readiness again.
A stopped cache watcher still answers `503 unhealthy`.
An unreadable, untakeable or unrenewable lease is named with its failure duration, including before first readiness.
A lease holder or listener without a lease whose registry copies have not completed their first reads also reports that failure, while it continues to deliver messages those copies do not decide.
A pod that was ready stays at `200 degraded` during these failures.
After 135 s, an affected pod logs the alarm line at ERROR and repeats it every five minutes, with the failure in `reason` (and the pod name for a lease failure).
A standby behind a live holder does not report its own unread copies.
A lease failure on a standby can still raise the alarm while another pod delivers, and the standby names no active holder once its observed record has stopped advancing for the TTL.
The self-health monitor still ends a pod whose copies stay unread after about 90 s while its NATS connection stands.
Before that exit, it logs the same alarm with the standing failure's reason, even before 135 s, unless this pod delivers with both copies read or another holder's record advances.

A probe contract that fits these answers:

- readiness: an exec of `curl -fsS http://127.0.0.1:<port>/healthz`, `timeoutSeconds` 6 or more, above the handler's 5 s deadline;

- liveness: the same request without `-f`, with `--max-time 8`, so a `503` (starting, or a dependency down) is no liveness failure and only a process that does not answer is restarted;

- `terminationGracePeriodSeconds` 30 or more, for the graceful stop above.

## State the pods share

Every pod of a machine id reads and writes the same records, so a pod that takes over, or a standby answering `/v1`, answers as the active pod would, except where it answers from a record of its own (below):

- **Delivery ledger** (`internal/dedupe`, `delivery.<durable>.<32 hex of sha256(dedupe key)>.<session token>` in `envoy_listener`, where the session token is the session id itself when the id is 1 to 128 characters of ASCII letters, digits, `_` and `-`, and otherwise `=` and the first 32 hex of the id's sha256, `bus.SessionKeyToken`):
  these ask it, and nothing else does — a role-lane forward, the kept lane's drain of a role's stored copies (`keptRoleForwardAttempt`), a fan-out refusal, an unplaceable agent delivery's give-up, an agent-subject delivery to a session with no record or whose record it could not read, which hands the message to the session's stopped Legion agent's daemon (`offerAgentDeliveryToLegion`, recorded delivered once the hand-off is published), reports a wake or sends the message back (`noRecordAgentDelivery`, `decideNoRecordAgentMessage`, `unreadAgentDelivery`; a message there whose session's consumer took it before the session went gives its attempt up), the wake a copy on a session's agent subject that its own consumer holds reports, held and not taken by that consumer or finding the hold's cap reached (`reportConsumerCopyWake`; the hold and a copy the consumer took ask nothing), and the publish route's confirmation that the stream stored a forward it made.
  A role forward's copy on its holder's agent subject asks it as any message there does, under the copy's own dedupe key, which no forward records, and its skip is logged under the agent subject's lines, not `listener role dedupe skip`.
  No session receives from a plain NATS subscription, so no copy is read off the bus outside this listener and nothing asks the ledger for one.
  Before any of them, a pod records the pair attempted, and once it lands, delivered, in one write (`dedupe.Ledger.Record`) that names the forward's stored copy unless the publisher names the message or the pod does not know the copy (a role forward the stream answered as a duplicate whose copy it could not read, `laneForwardRecord`, or a stored sequence of 0, `forwardRecord`), so no stop leaves the record delivered without a copy it would have named:
  a pair another pod delivered is not delivered again.
  A refusal or a give-up stays reported only in the process of the pod that reported it, which keeps that attempt (`dedupe.Ledger.Keep`, below):
  another pod that reaches the same pair takes the attempt over once it is 35 s old, or sooner as a former holder's, and handles it again, so the same refusal or give-up is reported again under the same id ("Delivery exceptions" below).
  An ask on the durable lane holds its message: while the ledger cannot answer, the message is NAKed and retried every 30 s (`durableRetryDelay`).
  The relay of a session's own consumer asks it for nothing ("When a session can see a message twice" below).

- **Delivery ledger skips, take-overs and an unreadable ledger.**
  A pod skips a pair as `listener attempt-dedupe skip` only for an attempt it holds itself:
  one whose forward may still be running (less than 35 s old and not settled), or one a delivery kept (`dedupe.Ledger.Keep`:
  a give-up, a fanout refusal) for 5 minutes.
  On the role lane that skip, and every other skip the ledger answers there, is logged as `listener role dedupe skip` instead (`ledgerAttempt`).
  An attempted record of its own boot that it holds no such attempt for (a clear that could not be written, a write whose reply was lost) is taken over and the pair delivered.
  An attempt by a boot that held this machine's lease before the current holder (the lease record's `former_boots`) is taken over without that wait, so the settle hold delivers that message in stream order:
  at once for a holder taken over by force (killed, its node lost, its record left to expire), which writes nothing more, and, on a pod that has held a term, only 2.25 s after that term's acquisition (`ledgerFormerSettle`, `roleForwardTimeout` + 250 ms, `lease_record.go`) for one that released the record, which is alive and whose role lane is finishing the forward it had in flight; a pod that has never held a term takes that attempt over at once too (`lease.FormerHolder`).
  An attempt by a pod that still holds or renews a lease, or by a live pod's role lane, less than 35 s old (`deliveryHandlingLimit` and `ledgerTakeoverMargin`) is retried later on the durable lane;
  an older one is taken over, since its writer died; a role forward's attempted record, the live lane's and the kept drain's, names the copy it is about to store and its message id (`roleForward.intent`, `keptIntent`), and either lane that takes that record over stores an unchanged message under that id (`roleForward.storedAs`), so the stream drops it when the dead pod stored its copy first; a clear of that take-over marks the record cleared with those ids, which any pod's next attempt takes over at once.
  A ledger that cannot be read NAKs the durable message for a retry; the role lane then delivers without it and logs `delivery ledger unavailable`.
  The one exception is a report this listener owes at the stream's 20th and last delivery (`consumerMaxDeliver`), after which the server sends the message no more, so a retry there would end it with no report and no line (`reportLedgerAttempt`): the wake, or the hand-off, of a message on a session's agent subject, and the delivery exception of a recipient the fan-out refuses.
  A ledger that cannot be read (`delivery ledger unavailable` with `"retry":false,"last_delivery":true`) and another pod's attempt (WARN `listener decides at the stream's last delivery a message another pod's attempt holds`) each have the pod make the report there, under no attempt of its own, which leaves the other pod's attempt standing.
  Both pods may then publish the same report, which the stream stores once under its one id (the wake's `agentWakeID`, the hand-off's MsgId, the exception's `deliveryExceptionID`).

- **Delivery exceptions** carry an id derived from the event id, the recipient session and the reason, so a redelivery that fails the same way publishes an exception with the same id and dedupe key, which the stream stores once.

- **Clean-hand-back marks** (`handback.<durable>.<revision>` in `envoy_listener`):
  a pod that stopped gracefully vouches for the lease record it released, and the pod that took that record reads the mark inside its settle hold ("Take-over" above).
  A mark nobody reads leaves the bucket with its 20 minute `MaxAge`.

- **Standby marks** (`standby.<durable>.<holder boot>` in `envoy_listener`):
  a pod that delivered without a lease and stood by names the holder it stood by for, and that holder's relays, when its term received beside this pod's binding, read the mark before they restart a session's consumer ("Without the grant: no-lease mode" below).
  A mark nobody reads leaves the bucket with its 20 minute `MaxAge`.

- **Last seen** (`seen.<session token>` in the KV bucket `envoy_last_seen`, `bus.LastSeenBucket` and `bus.LastSeenKey`, the same session token as in the ledger key above):
  every session registration write records when the session was last seen, only over an earlier time and at the revision of the record it read (`session.SessionRegistry`'s `recordSeen`), so a registration that stalls while a newer one records never moves the time back, and every pod of every machine that has opened the bucket answers a lapsed session's `last_seen` out of that record alone, so two such pods never answer one session differently - a pod that watched the session keeps no answer of its own.
  The registry reports it for the session TTL and then its last-seen retention (`session.LastSeenMemory`, 2 hours, never less than the TTL) past the last write, 4 hours at the default 2 hour TTL (`session.SessionRegistry.LastSeenWindow`).
  The bucket must keep each record for that window and the interest reaper's 15 minutes more (`store.InterestReapAllowance`), 4 h 15 min at the default session settings (`lastSeenMaxAge`), so that window, not the bucket, ends the answer on every pod at once.
  A longer session TTL raises that age: `ENVOY_SESSION_MAX_AGE`, or a session bucket that already keeps its records longer, at 6 h makes it 12 h 15 min (`lastSeenAge`).
  No listener makes the bucket or changes its age: the hub's deploy makes it, and each try of the listener opens the bucket that exists.
  A bucket that keeps its keys for less than that age is logged at WARN, `last-seen bucket keeps a record for less than the listener needs, and the listener leaves its age as its maker set it: a lapsed session's last_seen can end before its last-seen window does`, with `max_age` and `needed`, and the pod goes on with it.
  The records are in a bucket of their own so that their age keeps no lease or ledger record: `envoy_listener` keeps its keys 20 minutes.
  The bucket is opened on the main client's connection, by a loop of its own that never ends the process ("Start" above), and opened again on each connection the client dials to replace a closed one, so the records and reads follow the client's connection; until it opens, at the start or later, and after a try on such a replacement failed, until a later try opens it, the pod keeps last-seen times in its own process, which a restart forgets.
  So until the bucket exists, each pod tries the open again and answers from its own process, and two pods can answer one session's `last_seen` differently.
  With no record in the bucket - it was never written, a bucket with a shorter age removed it, or it could not be read within the request's budget - no pod answers one.

- **Role-claim grace** counts from the machine's service start, `service_since` in the lease record:
  the server's time of the write that took the lease when no pod of the machine was serving (no record, an unstamped take, or one last written more than two TTLs before).
  A claim stored before `service_since` keeps its grace for `ENVOY_SESSION_LIVE_WINDOW` (5 minutes by default) after it; every pod answers a claim alike, whenever it started.

- **Registry writes** are compare-and-set at the revision the pod read, a write over a key that held no entry included, and what each answers once it loses that race differs:

  - A session registration and an interest are merged again over the bucket's value on a conflict, and a role claim's release or hand-back weighs the claim again at the revision it now stands at.
    Each answers `503` with `Retry-After: 1` once its attempts are spent:
    32 for a session registration (`entryWriteLosses`, `internal/session/registry.go`, the bound every write of a session's entry shares), 3 for an interest (`interestWriteAttempts`, `internal/store/interest_writes.go`) and 3 for a release or hand-back (`roleClaimReleaseAttempts`, `internal/store/role_release.go`).

  - A role claim's renewal (`renewRoleClaim`, `internal/store/role_renewal.go`) makes one attempt.
    A renewal that a claim landed under is dropped and logged, the registration that sent it still answers `200`, and the next registration renews the claim that stands.

  - A role claim writes at the revision of the entry the stream leader returned: the claim's own, the delete marker of the release that ended the last claim, or none for a key that never held one (`readRoleRecordFromLeader`, `internal/store/roles.go`).
    An abandoned write that lands late cannot overwrite a change made since that read.
    A hard claim with no `if_claim_revision` reads again and writes again on a conflict until its request's budget ends, so the last write still wins; one that met a conflict at every try answers `503` with `Retry-After: 1` (`ErrRoleClaimContended`) and writes nothing, its interest topic rolled back unless the claim that stands names its session (`rollBackUnlessHeld`).
    A soft claim, or one that carries `if_claim_revision`, makes one try, and one that a claim landed under is refused with `409` (`ErrRoleHeld`, `ErrRoleClaimRevisionMismatch`);
    `/v1/roles/set` decides a soft claim that named no revision once more first, on the claim that replaced the one it read.

  - A takeover record (`bus.TakeoverSubject`, `cmd/listener/role_takeover.go`) is a message of the stream rather than a key, written by a pass only while its subject's newest message is the one its pass read (`bus.Client.WriteTakeoverRecordAt`), and never over a finished record (`bus.ErrTakeoverRecordFinished`); a write that lost that race, or whose record the stream removed meanwhile, stores nothing (`bus.ErrTakeoverRecordMoved`) unless the stream refused a resend after a first send nobody answered, which may have stored the record, and the record's next pass reads it again either way.
    The claim route's first write of a record stores only while the record's subject holds nothing (`bus.Client.WriteTakeoverRecord`), so no send of it lands over a pass's write, a finish included; a resend after a first send nobody answered, refused because the subject holds a message, counts as stored only when the subject's newest record names the same claim (role, previous holder and claim time), and fails the write otherwise.
    A release, a registration that releases a role and the role claim reaper write a new record by that same first write before they free the role (`recordFreedRoles`, `cmd/listener/role_release_record.go`), and start no pass of it.
    The claim route writes a new record and runs its passes on whichever pod served the claim, within its handover window (10 min, `roleKeepHandoverWindow`) and not the request's;
    the kept lane's sweep runs the passes of every unfinished record on the lease holder alone, each copy and record write held to its receive term and the lease's loss deadline (`takeoverWriteContext`), as the reapers' deletes are.
    Two pods' passes over one record store each copy once, under its message id (`takenCopyIdentity`), which the stream's 72-hour duplicate window keeps for as long as the frame it copies is stored.

  A pod whose cache has not seen a registration reads the bucket before `/v1/messages/send` or `/v1/roles/set` answers that the session is unknown.

Some records are each pod's own:
the renewals of a role's claim that failed on this pod (`store.Registry.RenewalFailedWithin`), which the pod also shares with the machine's other pods (below);
and, deliberately, the **publish route's confirmation record** (`listenerDeps.confirmed`, `internal/dedupe`'s in-process cache), which holds each (dedupe key, session) the stream stored a forward of through `/v1/messages/publish` on this pod, with the stream sequence of that stored copy, and each such forward under the request that made it (`forwardRequest`: the source, the source session, the role topic and the dedupe key).
Only a forward the route itself made counts.
The route's confirmation records its stored forward in the delivery ledger above too (`listenerDeps.confirm`), but a ledger record can also come from another pod, or from another lane's forward, refusal or give-up,
so the ledger cannot show that this route forwarded the key to this holder, and the route reads its own record instead.
The ledger cannot answer a repeat with the copy it repeats either: its record names neither the request nor the stream sequence of the stored copy, which the answer reads back (`storedCopy`).
So a repeat of a role send to the same holder is answered from this record's sequence (`dedupe.Cache.Stored`), and an echo, the repeat of a sender that has since taken the role, from the forward recorded under its request (`dedupe.Cache.Forward`, `roleSend.settledBeforeForward`).
No answer reads another pod's record.
A send retried against another pod of the machine forwards again, and the stream keeps one copy of that forward under its `Nats-Msg-Id` (`bus.ForwardMsgID`), so that pod answers the duplicate from the copy the stream holds.
An echo that reaches the other pod, after a take-over say, finds no forward recorded there under its request:
it forwards nothing, as an echo never does, and is answered 200 with its own envelope, whose event id no stored message carries, so it gives no session a second copy.
The control of `TestARoleRepeatFromTheSenderThatTookTheRoleAnswersTheStoredForward`, a holder's first publish to its own role, shows that answer.

The failed renewals of role claims are shared across the machine's pods.
Each pod that records one also writes it to `envoy_listener` under the machine's key of that role and session (`renewal.<durable>.<digest>`, `bus.ListenerRenewalFailurePrefix` and `store.RenewalFailureDigest`), from a writer beside the requests, so no request waits on that bucket.
A write that fails is logged at WARN (`listener renewal failure record not shared with the machine's other pods`) and is not sent again; the pod's next failed renewal of that role and session writes the key again.
The guard that refuses a role to a second process of its live holder's session (`roleOwnSessionVerdict`) reads the pod's own record and then that key (`store.Registry.RenewalFailedFor`), so once the recording pod's write lands, a second process gets the same answer from each pod, whichever pod's renewals failed.
While that write fails the recording pod logs the WARN above, and the other pods answer from their own records.
The key holds the last failure written, not the newest: if a pod's write of an older failure lands after another pod's write of a newer one, the pods that recorded neither stop refusing one live window after the older failure, earlier than the pod with the newer failure by up to the gap between the two.
A shared failure counts for one live window from the time it was recorded, on the reading pod's clock, and the bucket removes the key 20 minutes after its last write (`topology.ListenerStateMaxAge`), so with a live window over 20 minutes (`ENVOY_SESSION_LIVE_WINDOW`; 5 minutes by default) the pods that did not record a failure stop refusing on it 20 minutes after its last write.
A pod that cannot read the key, and a key whose record it cannot decode, refuse the claim with the bus-unavailable 503 and `Retry-After: 1`, since a failure on another pod may stand.
A pod whose grant refuses the read (`bus.ErrPublishDenied`) answers from its own record alone and logs `listener renewal failure records are not granted` at WARN once; the grant that refuses the read refuses every pod's write too, so no pod's answer rests on a shared failure then.
A refused read is known only when its wait ends, and a claim's request budget (3.5 s) ends before the registry's request wait (10 s), so each claim that reaches the read before a refused read ends waits out its budget and answers the bus-unavailable 503 with `Retry-After: 1`; then, for a minute from the start of that refused read, the pod answers from its own record without reading the key, and after that minute the next claim reads the key again.
A listener without the delivery lease's bucket, an edge listener among them, keeps the record in its own memory alone.

### When a session can see a message twice

The listener delivers a stored message to a session through that session's own consumer, relayed as a frame, and the consumer's ack floor, not the delivery ledger, is what says the session has it.
Every restart of a session's consumer (`bus.SessionConsumers.RestartAtFloor`) sends again every message that awaits an ack.
Most restarts keep the consumer and have the server put those messages back (`keepAtFloor`).
A few delete it and create it again after its ack floor: the doc comments of `bus.SessionConsumers.RestartAtFloor` and its two variants name when, and `sessionRelays.restart` chooses the variant.
Such a restart also sends again a frame the session answered `done` out of order above one it is still holding:
the server cannot move the floor past a frame still unacked, so the frames acked after it are above the floor and come again.
Every repeat carries the message's own event id, and the client's dedupe writes it once
— it joins a copy of a frame it still holds, and drops one it has already written (`packages/envoy-client`'s consumer delivery).

A relay restarts when:

- a receive term ends and the pod that takes over starts the session's relay.
  The stopping relay has `relaySettleGrace` (750 ms) to hear a `done` and ack the frame on it, and the successor waits what is left of `relayFormerSettle` (1 s from its acquisition) before it restarts, so a `done` that arrives inside the grace is acked in time to lift the ack floor as far as the frames still held below it allow;
  every frame left above that floor is sent again, as above.
  The successor waits whenever the record it took names in `former_boots` a pod that released the lease, after a forced take too, and waits for nothing only when every pod named there was taken over by force; each entry stays named for 70 s (`leaseFormerBootAge`) from the take that replaced it, however long before that take its pod released ("The delivery lease" above).
  A frame still unwritten when the grace ends is in doubt (`session relay left a frame in doubt`), whether or not its `received` came back:
  the session answers `received` once it decodes a frame and `done` once its host wrote it, and only `done` says the message landed.
  Before the grace, the stopping relay reads the replies its connection already holds, so a frame whose `done` reached the pod while it was not scheduled is acked rather than left to the grace.
  The stopping relay naks on the consumer - the naks of its hand-back, which returns with its frames a role message whose judgement the term's end cut (`listener session relay left a role message to the session's next relay`), and the session's own naks and progress it passes on - only until the pod that takes over may act there (`sessionRelays.handOverLeft`): while it holds the lease, to the lease's loss deadline, and after its own release, for the successor's `relayFormerSettle` wait counted from that release and shortened to 800 ms for the two pods' clock rates (`lease.UntilHandedOver`).
  It acks the session's `done` whatever the bound, since the server acks by stream sequence only and ignores an ack above the consumer's delivery pointer (`processAckMsgLocked`): such an ack can only drop a redelivery of a message the session took.
  A pod that lives on past its loss deadline, as one cut off from its lease's updates does, naks nothing and gives nothing back, and the successor's restart sends every frame it held and the session did not answer `done` once more, each under its own event id and in stream order:
  a nak of the old relay's that landed after that restart would name a delivery of the consumer the successor now acts on and have that message sent again behind later ones (nats-server's `processNak`).
  Each of its relays whose pull or frame publish finds the term over, or the loss deadline passed, writes `session relay sends nothing more` once and acts on no consumer until the term's end stops it or a new term starts it again at the ack floor; a registration of the session meanwhile restarts nothing, and a frame it judged to withhold or give back (a lane frame it could not read again among them) gets no ack or nak once the term its pull was held to is over, but stays unanswered at the consumer for the next relay (`termAcker`).
  A hand-back's naks count as given back only once a flush the server answered inside that bound has confirmed them (`session relay stopped; its hand-over bound ran out` otherwise).
  A term that comes back to the same pod, as a lease that lapsed and was resumed does, restarts a session's relay only once the run the ended term stopped has handed that session's frames back:
  its naks name the consumer, which the restart creates again under the same name, and a nak that reached the new consumer after it had delivered that message would deliver it once more;

- the session moves to another machine, or its record leaves consumer delivery or goes (a clean stop, a reap or a lapse): its relay here gives back nothing it held and passes on only the session's `done`, since the consumer is no longer this listener's to act on, and the relay that takes the session next, at its next registration where its record went, restarts the consumer at the floor;

- its session-consumer link drops and comes back.
  The frame's reply and the consumer's acknowledgement ride that one link, so a frame answered under the drop was recorded nowhere, and the relay restarts at the ack floor as soon as the link is back;

- a pod is killed or its node is lost: nothing settled the frames it had out, and the pod that takes the lease over restarts the consumer at the floor;

- a frame drew no reply inside the relay's receipt wait, so the relay pauses and probes again after 2, 4, 8, 16 and then every 30 s.
  This one can therefore repeat a frame more than once.
  The relay reads the replies its connection already holds before it judges a frame unanswered, so a pod that was not scheduled for longer than the receipt wait does not repeat a frame whose answer reached it meanwhile.
  Nor does it count such a stretch (over 1 s, `relayStallGap`) against a frame published before it: a publish only buffers, so the frame may have reached the session only once the pod ran again, and its unanswered frames get a full receipt wait from then;

- a pull, a publish or a restart failed and the run retries;

- the session registers under a new epoch through any pod of its machine.
  The active pod reads another pod's registration through its session watcher and compares that epoch with its relay's epoch;

- the session leaves the set this pod relays and rejoins it.

A same-epoch registration starts an ended relay, wakes a paused relay and leaves a running relay on its existing consumer.
A pod that does not relay the session rewrites that entry unchanged through a compare-and-set when a consumer creation finishes after the entry write.
This notifies the active pod without another heartbeat, while preserving a newer registration or a removed entry.
The active pod tells its own relay instead and writes nothing.
When it cannot learn whether its creation succeeded, it starts the relay, which looks for the consumer until it is there or the session has ended: NATS can finish the creation later.

Outside the relay, a repeat also comes from the role lane's take-over of a former boot's unresolved attempt, and from the kept lane's drain forwarding again a copy whose pod was killed before it settled the forward (`role_keep.go`).
Each of those carries its own event id too.
## Two builds of the listener

During a roll two builds run for one machine id, and each must deliver what the other expects:

- **The durable takes every stored message.**
  Its filter is `>` (`consumerFilterAll`), not a build's own list of stream subjects, so a build whose stream carries a subject the other does not know still has it delivered.
  It is `>` and not empty because nats-server 2.10 accepts an update that clears a push durable's filter and then delivers nothing published after it.
  Before receiving, a holder corrects no push-bound durable's policy: it waits for another build's binding to end, and receives beside its own when the record carries `stale_binding`.
  An active holder also corrects a failed start's policy when its receive connection has not reconnected.

- **A session's consumer takes what its filter captures.**
  A relay's restart writes the filter from the session's followed topics: each one a consumer can filter on, whatever either build's stream subjects capture (`sessionConsumerFilter`, `bus.CanFilterOn`), in every form a reader takes it in (`bus.SessionConsumerFilters`).
  A consumer keeps its position when its filter changes, so a topic either build knows is delivered from the sequence the session had reached.
  Once the newer build's start adds a subject that captures a topic in the filter, the consumer delivers what the stream stores on it.
  A topic left out until the next registration would lose every message the stream stored on it in between, because the consumer moves past a message its filter does not match.

- **A publish on a topic only the newer build captures is stored.**
  The publish route refuses such a topic only on a read of the stream's subjects that started after the request asked (`bus.SubjectsAsk.Uncaptured`), and not when no such read can be made, so the older pod stores such a publish too.
  The one exception is a pod whose NATS user may not read the stream: it refuses on the subjects it holds.

- **Fields a build does not know are kept.**
  Session registrations, interests, role claims and the lease record keep every JSON field they carry across every read-modify-write, and a known-session record (`session.KnownSession`) across every rewrite this listener makes of its copy of it.

A listener build without the delivery lease, whose `/healthz` carries no `role`, binds the durable with `nats.Bind`.
An earlier build with `ENVOY_CONSUMER_NAMES=fresh` is bound to a consumer of another name, for which this build does not wait: stop it before the first pod of this build starts (`packages/envoy/deploy/README.md`, "Moving a listener off a fresh durable name").
Run one with fixed names beside this build only during a roll from the old build to this one:
this build's lease holder waits out a push binding unless the record carries `stale_binding` and the durable has this build's policy.
Once the binding ends, it subscribes at the next poll, within a second, unless the old build left messages outstanding.
Then it first allows up to one ack wait of this build (6 s) for the old build to acknowledge its messages.
Past 135 s over that whole loop it logs `lease holder cannot deliver from the durable` at ERROR, and again every 5 min, which the AWS `subscribe-exhausted` alarm matches; it never exits for it.

A build without the lease writes its own policy before each bind.
A holder that finds an unbound durable under another policy subscribes on a new deliver subject, proves that subscription, then moves the durable to it while correcting the policy.
It receives only once the durable names that subject, from the update's answer or a later read.
An old build whose link returns then receives nothing on its old subject.
Two pods of this build keep the durable's subject.
A wildcard subscriber can make NATS refuse the move even while the durable reads unbound.
After dropping its new subscription and reading again after 250 ms, the holder retries the move every 250 ms for 10 s while the durable stays unbound.
If the move is still refused, it receives on the durable's existing subject and logs a WARN.

After a replaced connection or reconnect in place, the holder checks the durable before correcting its policy.
Another policy, or a push binding on another subject, ends its subscription, and it waits again under the same lease term.
After a reconnect in place, another deliver subject does so too when nothing is bound to it; after a replaced connection, the pod binds that subject and its term goes on.
A durable bound on this pod's subject under this build's policy can be its own dead connection, so the pod subscribes beside it at once.
Without a reconnect, another policy is a failed bind attempt of an old build: the holder corrects it at its next self-health check, up to 30 s later, without ending its subscription.
Until then the durable has the old build's 60 s ack wait.
While an old build writes that policy, a message sent back with a delay can return up to 54 s later than requested.
No live session waits for that return, because its own consumer delivers the message; for a session with no record, the wake or hand-off to Legion is decided at that return and can come up to 54 s later.
An unanswered policy correction ends the subscription too, since its outcome is unknown.
After a reconnect in place, nats.go restores the subscription before the holder can read the durable.
If an old build bound the durable during the cut, both builds can handle a message for about one round trip before that read ends this pod's subscription.
A silent cut between the subscribe and the lease record's write can leave a dead connection whose binding no record names.
The next holder waits until the server drops that connection, and logs the alarm at 135 s.

The old build can also resume its session relays when its link returns; it has no delivery term to stop them.
During that overlap a session message can arrive once more with the same id, within 30 s of the returning link.
So can a message that the old relay had sent and gave back unconfirmed as it stopped, shortly after the overlap.
The session drops the repeat by its id.
The two-build check still requires every durable message once, every session message present and first arrivals in stream order; an allowed same-id repeat can arrive after a later message.

A relay restart that is cut between its delete and its create leaves the session with no consumer, and so without messages, until its next registration, up to 90 s.
Before that delete this build stores where the consumer stopped, so the registration creates the consumer no later than there, whatever resume point it sends, and the messages stored meanwhile arrive late.
An older build stores nothing before the delete of a restart, so the registration creates the consumer after the session's resume point: a session that registers without one can lose those messages, and a message below the resume point that never reached the session is lost.
In the first roll, an old build whose link returns relays beside the active pod until its self-health check finds the durable no longer bound to its own subscription, up to 30 s later.
Each of its relay restarts deletes a session's consumer and makes it again.
The active pod's relay can look in between and find none, so it looks again for 2 minutes (`relayMissingBound`) before it pauses, and goes on once the consumer is back.
The check can also end such a restart between its delete and its create, which leaves the session with no consumer.

An unreleased record stays in the bucket for 20 minutes.
Its `subscribed` and `stale_binding` fields, rather than its expiration, identify a binding that a leased holder may have left.
Rolling back to a build without the lease works: that build corrects the durable's filter and binds once this build's pods have stopped.
With `ENVOY_CONSUMER_NAMES=fresh` that build goes back to its own fresh-named consumer instead (`packages/envoy/deploy/README.md`, "Moving a listener off a fresh durable name").
An older build sets the durable's `MaxDeliver` again, to 200, or to 20 where it has no lease, and the server then drops each waiting message that already has that many deliveries.
A completed two-step clean release removes this pod's subscription evidence, so a later roll forward waits out that old build.
A bound durable's policy is checked before any correction, even when the lease record carries `subscribed` or `stale_binding`.
The next holder waits out another build's binding instead of receiving beside it.
After a node was lost, an old build's failed bind can also leave its policy over this pod's dead connection's binding.
The holder then waits until the server drops that connection: 40 to 60 s with production's ping settings, and up to 6 s more for the outstanding messages.
If movement remains refused for 10 s and the holder falls back to the old subject, a returning old build can receive beside it.
A rollback that stops every pod of this build before starting the old one avoids overlapping leased and unleased builds.

## Without the grant: no-lease mode

The listener's NATS user needs the `envoy_listener` bucket in its grant (`infra/core` `ListenerPermissions`, `DispatchPermissions` and `HostPermissions`, and the NATS auth service's answer to a listener or Dispatch connection, carry it).
That grant names only the machine's own keys, `lease.listener-<machine id>`, `handback.listener-<machine id>.*`, `standby.listener-<machine id>.*`, `delivery.listener-<machine id>.*.*` and `renewal.listener-<machine id>.*` (each `listener-<machine id>` in the key spelling "The delivery lease" gives), and lets the listener write each of them and read each by key ("State the pods share" says what the renewal keys hold).
The listener's other calls on the bucket are the bucket stream's info, create and update, which the open and the raises send (`natsgrant.ListenerState` names the call behind each subject);
that is a subject's reach.
The same grants hold the `envoy_last_seen` bucket, every session's last-seen record: the bucket stream's info, create and update, and a write and a read by key of every session's `seen.*` record (`natsgrant.LastSeen`).
A hub's users gain it only when envoy-infra renders their grant again; a pod whose grant lacks it serves all the same, keeping last-seen in its own process, and opens the bucket once the grant carries it ("Start" above).
The grant reads each of the listener's other buckets but `envoy_presence` by key too, a direct get on the key's own subject, and refuses a get by revision there, a direct get on the stream's bare subject.
On `envoy_presence` it is the other way round: the grant refuses the direct get on a key's own subject, so the listener reads a key from the stream's leader, by a stream message get, and it allows the direct get on the bare subject, which reads many keys at once.
So the listener reads back each write it must stamp, the lease's acquiring write and a session registration in `envoy_sessions`, by key, and counts it as its own only at the revision it wrote;
another revision there means a newer write landed first, except that a registration's read back that finds an older revision or no record, which a copy behind the stream's leader can answer, reads the key again from the leader, a stream message get the grant holds on `envoy_sessions` (`session.SessionRegistry`'s `recordSeen`).
A grant that allows the bucket and refuses the machine's lease key gives no delivery without a lease: the listener tries the key again and stays not ready.
A listener whose grant refuses `envoy_listener` does not exit: it logs one ERROR, `listener lease unavailable: the NATS user lacks the grant for KV bucket envoy_listener; delivering without a lease`, and delivers as the machine's one deliverer, receiving from the durable only while no other subscriber holds it push-bound and waiting for as long as one does.
`/healthz` says so in `lease`: `"lease":"unavailable: missing NATS grant for KV bucket envoy_listener"`.
The shared state above falls back to the pod's own: the ledger is in process, the role-claim grace counts from the pod's own start, and the role grant guard reads only the failed renewals the pod itself recorded.
Last-seen is the last-seen bucket's, which a pod without the lease opens all the same when its grant carries it, and keeps in process when it does not.
Run one pod per machine id in this mode: it has no fencing against a second deliverer after a reconnect in place.
The rule holds while any pod of the machine id runs with a grant that lacks `envoy_listener`: no second pod of the machine id may hold the lease meanwhile.
One case the listener cannot cover breaks it, a pod whose grant lacks the bucket that first opens it after another pod of its machine id took the lease and received beside its binding:
that holder's relays restart the session consumers once its cap passes (below), and this pod's relays act on the same consumers until its join can read the record, up to the 30 s retry of the bucket later, so a session can be handed a message twice, or after a later one.
Covering it would hold every holder that receives beside a binding it cannot name, a lost node's lingering connection among them, for about 35 s (the 30 s retry, the join's try, a renewal, a poll and the 800 ms hand-over bound) before its relays restart a session's consumer, past the 15 s a hard take-over is bounded at.
A pod that finds it was in that case says so at its decision: the record its join first read already named the holder it stands by for, with `subscribed` true, and it logs `listener delivered without a lease beside another pod that held the lease and received: both pods' relays may have acted on the same session consumers; run one pod per machine id while its NATS grant lacks the listener state bucket` at ERROR (`lease.StoodByForAnEarlierReceiver`).
A second pod run without a lease breaks the rule in another way the listener does not cover, once both receive at once:
two pods that read the durable before either's subscription reached the server both subscribe, and one whose connection was replaced subscribes again on the new one with no read of the binding (`durableReceiver.resubscribe`), beside a pod that bound the durable in the gap.
Their relays then act on the same session consumers as each other, each restarting a consumer at its ack floor under the other's pull, so a session can be handed a message twice, or after a later one, before any pod holds the lease.
A holder that settles beside the two does not make that whole, and adds a window of its own: each pod writes a standby mark at its decision, under the one key the holder's boot names, and the holder's relays restart a session's consumer `relayFormerSettle` after the first mark they read, which can fall inside the later pod's 800 ms hand-over bound.
The holder cannot wait for every such mark: nothing tells it how many pods stand by, since a pod's join writes nothing to the bucket before its decision.
So neither a take-over's delivery of each message once and in stream order ("Take-over" above) nor a join's hand-over to the holder below holds for two pods without a lease that receive at once.
A second pod without a lease that waits out the first one's binding, as a pod without a lease does whenever it finds the durable push-bound (`durableReceiver.serve`), is no such pod: its relays follow no term until it subscribes (`durableReceiver.begin`), so it acts on no session's consumer, and its join, finding another pod holding the lease, stands it by with no term to clear and writes no mark.

The pod tries the bucket again on the lease's own connection by the start rule ("Start" above), logging `listener state bucket refused by the NATS grant; delivering without a lease and retrying` at ERROR at each try, with the `bucket`, the `grant` it lacks, the refused `subject`, the server's text in `error` and `retry_in`, which starts at 2 s (the pod waits 1 s before its first try) and doubles up to 30 s (`joinDeliveryLease`).
A grant applied after the pod started is so taken within one wait, with no restart, and the pod joins the lease:

- The shared state follows: the keeper keeps the bucket, the role-claim grace counts from the lease's `service_since`, and the ledger is the machine's shared one.
  Last-seen does not follow the join: it is recorded in the last-seen bucket from the moment that bucket opens, which its own loop does, before the join, after it or at the start ("Start" above).
  A pair the pod delivered or attempted before the join is still answered from its own ledger for as long as that record stops a delivery, since the shared ledger holds nothing of it (`dedupe.Joining`).
  Another pod that meets a repeat of such a message forwards it again with no pair in the shared ledger, and the stream stores that forward once: every forward to a session carries one `Nats-Msg-Id` however often it is sent (`bus.ForwardMsgID`), which the stream keeps for its 72 h duplicate window, so the session is handed the message once.

- The pod tries to take the record before it gives anything up (`lease.Contend`).
  A record that is absent or released it takes, and its subscription, its queue and the message in hand become the holder's: nothing is unsubscribed, so no message waits for the switch and no second pod delivers (`durableReceiver.joinTerm`, `durableReceiver.adopt`).
  A record that is not released and that nobody writes, a dead holder's however long the bucket has kept it, it takes as any standby takes it, once its revision has stood unchanged for the TTL (5 s), delivering on its subscription until then, and that subscription becomes the holder's in the same way.
  The term then settles as a term taken over an expired record does, on that subscription (`durableReceiver.adopt`): it holds what arrives until every message the durable has outstanding is in its hands, or for the settle cap (7 s), and delivers that in stream order, so what the dead holder received and never acked, which comes back at its ack wait, goes before newer messages;
  where no other subscriber holds any, the hold ends at its first read of the durable, the copies this pod holds for their sessions' own consumers counted as in hand ("Hard stop" above).
  `/healthz` drops `lease` and names the pod `active`, and the holder's loops start under the lease.

- A record another pod holds it cannot take: that pod took the lease while this one delivered without it.
  That pod waits out this pod's push binding as a pre-lease build's ("Two builds of the listener" above), unless its term must settle (it took an expired record, or a released one carrying `stale_binding` or `unsettled`): such a term subscribes beside the binding at once.
  Its durable delivery goes on from that subscribe, but its relays restart no session's consumer until this pod's relays can no longer act on it: until it has read this pod's standby mark and `relayFormerSettle` (1 s) has passed since, or, with no mark read, until 2.5 s after its acquisition (`besideCap`: a standby poll, a renewal and `relayFormerSettle`), the time by which a pod whose join already read the record when that pod took it has decided and its relays' bound has ended (`lease.BesideWait`).
  It reads the mark every 250 ms (`settlePoll`) until it has it or the cap has passed, and logs `standby mark read: the pod beside this term's subscription stood by, so its relays restart session consumers relayFormerSettle from now` when it reads it.
  nats-server reports a push consumer's binding as one flag, which the holder's own subscription keeps set, so the holder cannot see this pod's binding go, and it cannot tell it from a dead or lost holder's lingering connection: beside a binding no mark ever comes from, its relays wait the cap.
  A term taken from a hand-back candidate waits for no mark: the binding beside it is the stopping pod's own linger, and no pod without a lease can bind the durable while that pod held it.
  This pod tells that record from a dead holder's by its revision alone, with no clock: it reads the record again until it finds it at another revision than its first read did, which that pod's next renewal writes, within the 1 s renewal and a 0.5 s poll of that first read.
  It delivers until then, and then stops delivering at once: from that read on, nothing its handler takes is forwarded or acked, so each such message comes back to the holder at its ack wait and is delivered there once, and the message in hand settles as normal, its ack included.
  Its relays stop at that decision, and so does each act they started on a session's consumer under the term, a restart that waits for its connection among them, though the pod's own context lives on (`sessionRelays.termContext`).
  The decision gives the cleared term a hand-over bound of its own, which a term no lease bounds has none of: 800 ms from the decision, `relayFormerSettle` (1 s) shortened by (ttl - margin) / ttl as a release's bound is (`lease.handOverWait`).
  Each stopped relay has `relaySettleGrace` (750 ms) to settle the frames it forwarded and acks each frame the session answers `done` within it; it gives back what the settle leaves, and passes on a session's `nak` or progress, only inside the bound (`sessionRelays.handOverLeft`).
  Then it writes its standby mark for the holder (`lease.MarkStandby`), after the decision, so a holder that waits `relayFormerSettle` from its read of the mark waits past this pod's bound; a write that fails is logged at WARN and leaves that holder its cap.
  `relayFormerSettle` after the decision, its subscription goes, and the pod stands by under the lease.
  That end ends, at its next poll (1 s), the wait of a holder that waits the binding out, whose relays then restart each session's consumer at its ack floor at once: each frame the session answered `done` within the grace is acked before they read that floor, and a frame still in doubt, one the session answered `nak`, and any frame above either is sent again ("When a session can see a message twice" above).

- A stop ends a join still trying before it stops receiving, and waits for it, within the receive stop's budget ("Graceful stop order" above): a lease the join took as the pod stopped is ended with the pod's receiving, its term handed back as any holder's is, or released by the stop when the pod had not taken it up yet, so no standby waits out the record of a pod that stopped gracefully (`durableReceiver.Stop`).
  The join's wait for its next try of the bucket, up to 30 s, ends at the stop too, so it spends none of that budget, and an open that succeeds once the stop came makes no lease (`joinDeliveryLease`).
  A try the stop cut, in that wait or in its open of the bucket, logs nothing of its own from the stop on, so a pod stopped while it still tries the bucket logs none of `listener state bucket refused by the NATS grant; delivering without a lease and retrying` at ERROR, `start refused by the NATS cluster's state; retrying` (`clusterStateLine`) and `listener state bucket open failed; retrying` at WARN for a retry it will not make.
  A shutdown that comes as the lease joins ends the term the pod received on without a lease, its subscription drained and what it holds NAKed, rather than handing that term to the lease (`durableReceiver.receive`); one that comes once the lease has taken the term over ends it as the holder's term, with the hand-back a holder's stop makes (`durableReceiver.run`).

Deploy prerequisite: render and apply the NATS grant carrying `envoy_listener` and `envoy_last_seen` (for a `gcp:NatsHub`, its users, which gain `envoy_last_seen` only when envoy-infra renders their grant again;
for a host, its NATS authorization) before running a second pod of a machine id.

An edge listener (`ENVOY_EDGE_PROJECTS` set) always runs in this mode.
Its grant (`natsgrant.Edge`) holds no call of `envoy_listener`, so it opens no lease connection, logs one INFO, `delivery lease not opened: an edge listener's grant holds no listener state bucket; delivering without a lease`, and never tries the bucket again (`main.go`).
It holds no call of `envoy_last_seen` either, so it opens no last-seen bucket, logs one INFO, `last-seen bucket not opened: an edge listener's grant holds no last-seen bucket; keeping last-seen in process`, and keeps last-seen times in process.
`/healthz` says `"lease":"unavailable: missing NATS grant for KV bucket envoy_listener"` as above.
Run one edge pod per machine id, since a second one has no lease to stand by under:
a second edge pod for one machine id, a rolling update's surge pod included, can deliver a message twice.
So an edge Deployment runs one replica under the `Recreate` strategy.
The relays of an edge listener acknowledge a frame they withhold (a GitHub event while no fresh repository answer stands, or a frame of no project the session's token lists, `edge_frames.go`), or give it back, while their pull's receive term lasts, as every relay does (`termAcker`), but no lease fences that term (`acknowledgeWithheld`, `giveBackWithheld`, `session_relay.go`), because an edge listener holds no lease and runs one pod:
an edge standby would need that withhold fenced by the lease, with a reviewed change to the edge's grant.
An edge listener serves its sessions' relay sockets (`relay_socket.go`) on a NATS connection of their own, and opens that connection by the start rule, as it opens the session consumers' (`openStartConnection`, "Start: what ends it and what it waits out" above).
A server that refuses that connection, or dials that find no server, log `relay socket connection failed; retrying` (and a grant refusal `relay socket connection refused by the NATS grant; retrying`) and the start waits, since an exit would only send the pod into a crash loop.
At a stop the relay sockets close, each with 1012, after the session relays have settled (`shutdownListener`), and before the HTTP server shuts down, which does not wait for a hijacked connection.
An edge session answers its frames over its socket alone, so a socket closed before the relays settled would leave each stopped relay's 750 ms settle (`relaySettleGrace`) nothing to hear, and every frame it had out would be given back and sent again.

## Environment

The settings every listener reads are listed on the docs site's Envoy page ("Running the listener").
These concern the pods of one machine id:

- `ENVOY_MACHINE_ID`:
  The machine id.
  Every pod with the same id shares one durable, one lease and one queue group; two machines whose ids collide silently become each other's standby.

- `ENVOY_INSTANCE_ID`:
  The pod's instance name: the lease record's `holder`, `/healthz`'s `active_instance`, the `instance` field of every JSON log line, and the NATS client names (`envoy-listener <instance>`, `envoy-listener-lease <instance>`).
  Default: the host name, the pod's name in Kubernetes.
  Go's text log lines carry no instance prefix, since the deployed text metric filters match by position.

- `ENVOY_NATS_REPLICAS`:
  Replicas of every bucket the listener creates, `envoy_listener` included.

## Recreating the durable

Recreating `listener-<machine id>` (to drop a setting NATS cannot change in place, as `subscribe
refused, shutting down` names) keeps its cursor only while no pod of the machine runs: stop every pod of the machine id first, active and standby.
A lease holder that finds the durable missing creates it at deliver policy `new`, which skips every message stored before the create, and a standby takes the lease and does the same when the active pod stops.
Then recreate it as `packages/envoy/deploy/README.md` ("Recreating a listener's durable") shows and start the pods;
the lease holder stamps the rest of the policy onto it and subscribes.

## Tests

The two-process and two-build tests start real listener binaries against one in-process NATS server, each behind a relay that can cut, freeze or delay its link.
They carry the build tag `multiprocess`.
`BUILD.bazel` partitions them into `listener_multiprocess_state_test` and the `listener_multiprocess_<group>_test` targets.
The targets carry `x86_64`; `ci` selects the small ones for a pull request as it selects other small tests.
Those whose cases a time limit of a few seconds decides (`_MULTIPROCESS_ALONE` in `BUILD.bazel`, and `listener_multiprocess_state_test`) also carry `exclusive-if-local` and run alone; the others run beside other targets.
For example, the standby-readiness rows run with `bazel test --config=ci //packages/envoy/cmd/listener:listener_multiprocess_readiness_test`.
To run the same suite locally with `go test`:

```bash
cd packages/envoy
go test $(scripts/nats-server-stamp.sh) -tags multiprocess -count=1 -timeout 20m -v -run '^Test(TwoPods|TwoBuilds)' ./cmd/listener
```

`TestTwoBuildsTheFirstRollFromTheReleasedBuildSkipsOrDoublesNoMessage` skips if `ENVOY_LISTENER_OLD_BINARY` is unset or empty.
To run it, set that variable to the path of a listener built from the commit behind production's dispatch-listener image.
The test judges the old build by whether its active pod holds the delivery lease.
With a build that does, it also rolls back, and it waits for unread mail to reach its end, so it takes about 30 minutes: give `go test` a `-timeout` of 60 minutes.
CI's run does not set the variable and skips the row.
Check `c-oldbinary` in the change's Verification records the run with the released build.

The lease, receive and ledger rows that need no second process (`lease_test.go` and the `lease_*_test.go` files beside it, `receive_test.go` and the `receive_*_test.go` files beside it, `ledger_test.go`) run with the package's other tests.

The durable-grant-refusal and JetStream-unavailable process tests keep their default observations short.
To watch both processes until 60 seconds after their first refusal or unavailable answer, run:

```bash
cd packages/envoy
go test $(scripts/nats-server-stamp.sh) -count=1 -timeout 15m -run '^(TestAListenerWhoseGrantRefusesItsDurablesCreateStaysLiveAndUnready|TestAListenerWhoseJetStreamIsTemporarilyUnavailableWarnsAndStaysUnready)$' ./cmd/listener -args -startwatch=60s
```

Both observations require the process to stay alive, `/healthz` to answer 503 and `/livez` to answer 204.
The JetStream row also requires `starting` and checks the transition from WARN to ERROR after 30 seconds.
The flag defaults to `0`, which leaves the extended observations off.

To prove a standby survives the production durable cutoff, run `TestTwoPodsStandbyStaysHealthyPastTheDurableCutoff` with `-standbywatch=150s`.
The flag defaults to `0`; the extended run uses production timing, stays in standby for that duration and then takes over.

## What proves each delivery fact

The durable's bind no longer stands for all these facts.
Each fact has its own proof and ownership.

| Fact or job | Proof and owner now | Behavior test |
| --- | --- | --- |
| `/v1` has its dependencies | The start publishes route dependencies before the receiver starts; it does not wait for durable ownership. | `TestHealthzReadyzOfTheListenerBinaryAnswers200OnlyOnceV1Serves` |
| The interest and session copies have each completed one usable read | First readiness latches both; later refills are reported by the routes that need them. | `TestAPodIsFirstReadyOnlyOnceEachFactIsProven` |
| Fresh consumer naming admits this pod | First readiness proves selection once; later selection loss is degraded. Fixed naming has no selection gate. | `TestAPodIsFirstReadyOnlyOnceEachFactIsProven` |
| A lease-backed pod has observed a live delivery term | It has held once or observed another holder's current unreleased record advance in revision; a binding wait may still be ready. | `TestAPodIsFirstReadyOnlyOnceEachFactIsProven` |
| The server accepted the durable subscription | A subscribe/flush/refusal round trip precedes activation; health and the probe also require `PushBound` and matching subject. | `TestARefusedDurableSubscriptionIsNotActive` |
| The receiver uses the current connection | Its lifetime connection watcher takes the change channel before the current connection without waiting for reconnect hooks; durable calls have no session marker gate. | `TestAReceiverWhoseConnectionIsReplacedDuringItsStartTakesTheLease`, `TestAReplacedConnectionBehindAFailingHookStillDelivers` |
| Broker tokens use the current connection without losing cached answers | A reconnect hook replaces only the spent-proof bucket handle. | `TestBrokerTokensAreCheckedOnAReplacedConnection`, `TestBrokerTokensAreServedAfterTheServerRefusedTheListenersCredential`, `TestBrokerTokensAreServedAfterTheServerClosedTheListenersConnection` |
| A store follows a replacement before hook registration | The hook checks the current connection after registration and repairs a missed replacement. | `TestAStoreWhoseConnectionIsReplacedBeforeItsHookMovesToTheNewOne` |
| A lost or unanswered lease call grants no extra validity | The term's timer expires independently of bucket I/O; each call has a deadline and unknown writes are reconciled. | `TestEveryLeaseAnswerKeepsTheTermRules`, `TestATermHandlesOnlyItsOwnMessages`, `TestTwoPodsFailingRenewalsEndTheOldPodsRelaysBeforeTheTakeover` |
| Durable lag and policy describe this receiver | Only the accepted holder reads active lag and corrects the policy; a standby never writes it. | `TestHealthzConsumerLag`, `TestHealthzReportsARecreatedDurableUnhealthy` |
| An old build cannot resume on a durable this build moved | An unbound durable under another policy moves only after the new subscription is proved; reconnects are judged before any policy correction. | `TestTwoBuildsTheOldBuildsLinkDropDoublesNoMessage`, `TestAReconnectInPlaceIsJudgedByTheDurablesPolicy`, `TestACorrectionWhoseAnswerIsLostEndsTheTermsSubscription` |
| NATS, caches, missing buckets and the role lane remain visible | Every pod runs its process-local health monitor and repairs its copies, apart from delivery-term ownership. | `TestHealthzIsDegradedOnceACachesReadsCannotCompleteForTheBound`, `TestAMissingBucketDoesNotHideAnotherFailureFromHealthz`, `TestHealthzAnswersUnhealthyWithoutTheRoleLane` |
| A durable with immutable refused settings stops the listener | The durable's existing setting refusal remains fatal. | `TestARefusedDurableStopsTheListenerAtOnce`, `TestADurableRefusedInTheMiddleOfATermStopsTheListener` |
| Failure to deliver or use the lease cannot stay silent | Affected pods time failures, report their reason and duration, and emit the bounded ERROR alarm. | `TestALeaseNoPodCanUseIsReportedAndAlarmed`, `TestAPreLeaseBindingIsWaitedOutAndAlarmedOn` |
| Reapers, interest-marker collection, kept-role sweep and session-consumer sweep have one owner | Holder loops start for the accepted receive term and stop when it ends; no-lease mode has one pod. | `TestATermHandlesOnlyItsOwnMessages` |
| Failed consumer deletes observed from a standby get a retry | The term installs record hooks before relay ownership starts its consumer list. Retries and full sweeps remain holder-owned. | `TestTheHolderRetriesAStandbysFailedDeleteAfterItsEmptyTermListBeforeItsLoopsStart`, `TestAFailedConsumerDeleteIsTriedAgainByNameWithNoList` |
| A registration through any pod restarts or resumes its relay correctly | Shared entry changes carry registration/epoch evidence; a late create on another pod writes the entry again; the active pod looks for the consumer of a create it could not confirm. | `TestARegistrationThroughTheStandbyRestartsTheActivePodsRelay`, `TestAConsumerCreatedPastItsBoundIsRelayedWithoutAnotherRegistration`, `TestARelayFindsTheConsumerThatTheServerMadeAfterTheCreatesBound` |
| Accepted GitHub deliveries survive a late merge-state open | Each pod that missed deliveries refreshes once after opening; only the holder runs the ongoing loop. | `TestAStandbyRefreshesTheDeliveriesItTookBeforeItsStoreOpened` |
| CI repair folding, wake reports and presence observations remain process-owned | They run independently of receive terms. A wake liveness report proves no delivery ownership. | `TestARepairAnswerFoldsOnlyOntoHeldRecords`, `TestAWakeReportIsRetriedUntilTheBusTakesIt`, `TestPresenceReadsAreBoundedAndNoneIsDropped` |
| Holder-produced gauges remain last-pass observations | Only holder passes write `envoy_ci_legacy_records_held` and `envoy_role_kept_sweep_hold_age_seconds`; each process retains its last value after handover. They are not live fleet totals. | `TestTheHeldBacklogIsCountedAndLoggedOnce`, `TestTheSweepReportsTheCopiesItWalkedAndTheCopyThatHoldsItsWalk` |
| Shutdown ends term work before HTTP and connection drains | The graceful hand-back keeps its release before drain and uses a second fenced write afterward. | `TestTwoPodsGracefulStopDeliversWithin10s`, `TestASIGTERMDuringADurableReadTheServerDoesNotAnswerStopsTheListener` |
| A take-over that loses one answer of NATS delivers as one that loses none | Each receive-loop read of the durable sends its request again 1, 3 and 7 s after the first, keeps every request open, takes the first answer, and ends at an error answer. | `TestADurableReadWhoseFirstRequestIsLostIsAnsweredByItsRepeat`, `TestADurableReadTakesItsFirstRequestsAnswerThatComesAfterTheRepeat`, `TestADurableReadEndsAtItsFirstErrorAnswer`, `TestTwoPodsATakeoverWhoseFirstDurableReadIsLostDeliversWithin15s` |

`natsgrant.TestTheTestGrantFixturesAreTheRenderedGrants` compares both static test grants with their rendered grants at the machine placeholder, including every publish and subscribe allow and deny list.
