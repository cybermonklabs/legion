# Architecture

## Transport

```text
GitHub and Slack webhook ──> intake receiver ──> cloud queues ──> listener webhook handlers
Agent messages ────────────> NATS ── JetStream ──────────────────> listener ──> session wake / cold resume
                              |
                              +── core NATS role lane ────────> listener arbitration ──> current role holder
```

The standalone `cmd/intake-receiver` is the public storage boundary for GitHub and Slack webhooks.
It verifies signatures and stores the original body, selected headers and arrival time in the cloud queue before it acknowledges delivery.
The listener reads CI events and other events independently, then signs each stored delivery with its current secret before passing it to the existing webhook handler.
Both the queued and direct HTTP routes share handled delivery IDs when queue reading is enabled.
The receiver's settings, health policy, metrics and shutdown order are in `cmd/intake-receiver/README.md`.

## Core pieces

- `packages/contracts`
  - envelope schema
  - env parsing
  - subject helpers
  - signing / verification helpers where envoy owns them
- `cmd/listener`
  - machine-scoped consumer
  - routing and dedupe
  - hot wake vs cold resume
- `internal/webhook`
  - GitHub and Slack signature verification, Slack challenge handling, event normalization and NATS publishing for the listener's webhook routes

## Runtime shape

- Listener pods with the same machine ID serve `/v1` and the configured GitHub and Slack webhook routes.
  The active pod alone receives from the machine's durable consumer. Its delivery lease is stored under `lease.<durable>` in `envoy_listener`.
  Standby pods can take over that lease. Without the lease grant, or on an edge listener (`ENVOY_EDGE_PROJECTS`), run only one pod for the machine ID.
  See the [listener run model](../cmd/listener/README.md#run-model-an-active-pod-and-standbys).
- a NATS cluster with JetStream for durable notifications and core NATS for live role routing, which the components of `packages/envoy/infra` deploy
- The listener's own durable always uses `listener-<machine id>`, and none of its calls reads the sessions' selection bucket or waits for its cutover marker.
  `ENVOY_CONSUMER_NAMES` selects session consumer names alone; both session naming modes and their marker rules remain separate from durable ownership.
- JetStream stream `ENVOY_NOTIFICATIONS`, whose retention is `bus.streamDuplicateWindow`, for non-role notification replay on listener restart, and an optional byte limit (`ENVOY_STREAM_MAX_BYTES`) past which it refuses new publishes (`DiscardNew`; the sender gets the retryable `bus.ErrStreamFull`, which the webhook answers 503) and drops no stored message to make room, so the limit is sized above the stream's volume over that retention. It runs limits retention unless `ENVOY_NOTIFICATIONS_RETENTION=interest` on the session listener; under interest retention a GitHub CI copy (`notifications.github.*.*.ci.>`) is stored only while a consumer covers it and leaves once every consumer that covers it acknowledged it, or with the last deleted consumer that wanted it, and every other message stays for `bus.streamDuplicateWindow` because the session listener keeps `keep-to-max-age-g<stream generation>`, a durable nothing reads over every other subject; per-machine durable consumers carry the inactive threshold `consumerInactiveThreshold` (`cmd/listener/durable.go`) so the server garbage-collects consumers of decommissioned listeners. A restart resumes the machine's durable at its cursor. A durable the listener creates (under a new machine id, or after its durable was deleted) starts at deliver policy new, so it replays nothing stored before the create: it reports no wake and forwards no role message for an older message, and a deleted durable's unacknowledged messages are skipped (`packages/envoy/deploy/README.md`, "Recreating a listener's durable")
- Role lanes and delivery-exception lanes for role topics use core NATS; they have no durable consumer, retention, or replay. Stream reconciliation excludes role subjects and purges any role message captured while that configuration is updated. The listener forwards a role message to its holder's agent subject, which the stream stores, so a holder on consumer delivery gets the forward through its session consumer also after a restart.
- Session consumers: a session that asks at registration (`delivery`) gets a durable pull consumer `s-<session id>` on the stream, filtered on its stored followed topics, on the private form of each followed topic that takes records (`contracts.PrivateRecordFilter`), and on its own subjects (`bus.SessionOwnSubjects`: its agent subject in both forms and each per-session form that names it, Dispatch's `notifications.dispatch.agent.*.<session id>`, the merge-state copy, the broker's wake lane and the notice lane, which it names whether or not the stream captures them yet); the listener that owns the session relays it in stream order on `notifications.envoy.deliver.<session id>` (core NATS, not stored) and acks a message only on the session's `done`.
  The listener hands the bus the followed topics alone, and the bus adds the private forms of those that take records and the own subjects (`bus.SessionConsumerFilters`): the followed topics and the agent subject, each in both forms, and the private form of each followed topic that takes records are reduced to filters that do not overlap, and the per-session forms join them as they are, less any filter that another contains.
  So outside the four forms' lanes the consumer takes what its follows and their private forms take, and, where two follows overlap in part, everything under their common prefix (`bus.SessionConsumerFilters`), which the relay then sorts out.
  A follow may overlap a form in part, such as `notifications.dispatch.*.INFRA.>` beside `notifications.dispatch.agent.*.<session id>`: nats-server delivers a message that both match once, and refuses only a filter that another contains.
  It takes a partial overlap from v2.12.5 on, so the listener refuses to start against an older server (`natsversion.ListenerRefusal`); the release to run is v2.15.0 or later, since an earlier server can lose a message while a listener restarts whose build limits its durable's deliveries (a rollback can bring one back), and v2.12.5 can lose consumers of a cluster.
  While a consumer is behind, its `num_pending` can count such a message once for each filter, until the consumer reads it.
  A copy on another session's per-session form that a follow brings in is withheld at the relay and acknowledged undelivered (`another_session_form`), and the listener's own durable, whose filter is every subject, takes both envoy lanes from the capture that a deployment makes, which the stream's carried subjects leave to it.
  The session sends `done` after writing the message or deliberately skipping it.
  A filter built from a stored row (a relay restart, an unsubscribe, a takeover of the session's role) holds only the topics the row's rule keeps and the filter itself takes (`sessionDelivery.storedRowFilter`: `store.LaneHolders.Keeps`, then `sessionFilter` with the row's merges): it drops another session's private stream subject (its inbox, a failed-delivery lane, or a wildcard reaching one), each session's list (`native.SessionListPrefix`), the session's own too, a Legion controller notice lane whose role the session does not hold now, as that role's claim record on the role bucket stream's leader says (`store.Registry.ReadLaneHolders`, `store.LaneHolders.Keeps`), a role lane, a topic the server refuses as a filter subject, a topic that does not begin with `notifications.`, and a wildcard that feeds a merge reaching another session's subjects; it drops no topic for what the deployed stream captures now. Of those drops only the last two are logged. A publish's `recipients` counts a session only through a topic that filter would hold, asked the same way: the row's rule and whether the filter takes the topic (`recipientJudgment.filtered`, `filterTakes`), then the row's merges (`carriedFor`). A claim that takes a Legion controller role from another session filters that session's consumer on its stored row again before the claim is answered, inside the claim route's budget (`sendRequestBudget` in `cmd/listener/api.go`), so a notice published on the role's lane after the answer reaches the new holder alone; a narrowing that did not land is logged at WARN. That consumer is the only way a message reaches a session: no plain NATS subscription of the session's own and no fallback path carries one.
  A relay's pull asks for little until its session answers, since the server searches the stream for each request's next message, and a search over a long distance holds up the consumer's other requests for seconds.
  The first request of a pull asks for exactly the messages that the restart had the server put back (`bus.PullRequeued`), which the server delivers without a search, and for one message where it put none back (`bus.SessionConsumers.Pull`).
  Once the session answers a frame of that pull, each request asks for 1,024 messages (`sessionPullBatch`), and the server stops earlier where the consumer's `MaxAckPending` is lower; an answer that the listener gave for the session, marked withheld, does not count (`bus.SessionPull.FrameAnswered`).
  Until then the pull sends no request while one of its frames waits for an answer.
  Where none waits, since the listener settled every message itself, the next request asks for twice as many as one that was filled, and for as many as one that ran out.
  So a session that answers nothing costs one search, up to its first unread message, and none at a restart that puts that message back.
  A request for more than one message, after the listener settled a silent session's first messages itself, can still search past the message that the session is then sent.
  A server can answer a pull request that no subscription on it or its routes takes with 503, no responders: for a consumer that the server does not hold, and, around a change of the consumer's leader, for one it holds, since a new leader can answer reads of the consumer before it takes pull requests, and the other servers hear that it takes them only over their routes.
  A request that a server has already sent over a route to a leader that stops can also go unanswered, which the pull's bound on silence (two heartbeat intervals) covers.
  So the pull reads the consumer at a 503, for at most a second, and ends with `bus.ErrSessionConsumerNotFound` only where the read finds no consumer; where the read finds it, or fails, as it can while the consumer has no leader, the pull asks again after a wait that doubles from 50 ms up to a second.
  Once its requests have gone untaken for two heartbeat intervals since the first 503, it ends stalled (`bus.ErrSessionPullStalled`): a wait ends at that bound at the latest, and the pull sends no request past it, also where an observer's `BeforeRequest` holds the request past it.
  The pull keeps the wait and the bound past a call of `Next` that its context ends, as the relay's call does at the receipt deadline: the next call waits out the rest of the wait, or ends stalled, before it sends a request.
  A non-503 answer that `Next` hands over or acts on ends the bound; an idle heartbeat only feeds the separate bound on silence.
  A loss of the pull's connection during the read or the wait ends it with `bus.ErrSessionPullReconnected`.
  So does a loss that the pull finds just before it sends its next request, after an observer's `BeforeRequest`, once the connection that replaced the lost one has connected, where the server would hold that request for a pull that has ended; the pull then does not send it (`bus.SessionPull.Next`).
  A reconnect that completes between that check and the send lets the request out on the new connection: the pull hands over any message already delivered for it, and then ends at the loss; the server drops a waiting pull request once no subscription takes its reply subject, which ends when the relay drains the ended pull's inbox subscription (`Detach`) or stops it.
  While NATS still reconnects, nats.go refuses the request, since the connection keeps no reconnect buffer, and the pull ends with `bus.ErrReconnecting`.
  When the oldest unanswered frame reaches the receipt deadline, the relay stops its pull and retains only that frame's metadata and server acker.
  At the existing doubled and capped pause times, and at once at a registration with the same epoch (or at the edge a role claim) heard after that frame went out, it reads the exact stored sequence again and checks its stream identity, store time, consumer incarnation, ownership, stored filter, whose consumer filters (`bus.SessionConsumerFilters`, the session's own subjects among them) take the message's subject, and current edge permissions before resending that one frame, or, for a message too large to relay, its notice.
  A probe whose stored filter is no longer the one the relay last restarted on takes the full rewind instead, and so does one whose reads answer that the consumer, the stream or the stored message is gone or replaced; a read that fails without such an answer sends nothing and waits for the next pause time.
  Silence sends no consumer reset, ACK or NAK, and replies to a retained probe never invoke the old acker directly from the receipt callback.
  Before a full rewind at the acknowledgement floor, the relay honors any recorded NAK delay, retires the probe token, and acknowledges a recorded `done` only when the consumer incarnation, stream identity and exact stored message still match.
  Where a listener's stop itself ends the relay, the relay settles a recorded `done` within that stop, with the same checks (`settleProbe`).
  Once the stop has begun, these checks read the consumer by its name (`bus.SessionConsumers.InfoByName`), which leaves a replacement that another listener left open for the next restart to finish.
  A clean stop gives the relays a share of its time to settle before the receive term ends (`settleAnsweredProbes`).
  Where the term ends before a relay has settled, as when the lease is lost, the relay settles nothing, and the next listener sends the host the message again.
  If the message owes a take receipt when the probe settles, whatever the probe's own reply owed, the relay publishes the receipt before acknowledging the matching frame.
  Every acknowledgement of a message that the session answered passes `sessionRelays.acknowledgeAnswered` (`cmd/listener/relay_answered.go`).
  The first answer after a notice of missing messages is acknowledged only once the write that removes that notice's mark from the known-session record is stored, since a mark that stayed would keep a later loss untold.
  If that write fails, the message stays unacknowledged and comes again, once its ack wait has passed or at the relay's next restart.
  The listener remembers that the session answered it: it tries the write again and acknowledges the message, and sends the host nothing.
  At most one message of a session waits like this, and every other answer is acknowledged whether its write succeeded or not, so a store that takes no write does not stop the session's mail.
  After two ack waits (`heldAnswerLapse`) another message can take the place, since one that the stream has removed never comes again.
  A take receipt goes out without waiting for the write.
  A listener that stops tries the write again within its stop, also where the write fails only then; where that fails too, or the listener crashed, the next listener sends the host the message again.
  The probe's read and receipt share one call deadline under the session lock.
  A retryable receipt failure asks the consumer to redeliver after a delay.
  The relay releases the session lock and waits from the end of that request before it rewinds.
  A takeover and the session's reply compete for the probe's reply token after the role-claim read, so only one settles the delivery.
  Each rewind out of a probe logs one INFO line, `session relay ends its pause probe and restarts at the ack floor`, whose `cause` names why: `reply`, `definite_mismatch`, `filter_changed`, `wake_filter_changed`, `edge_withheld`, `role_taken_over` or `send_failed`; `edge_withheld` is a probe whose message the edge withholds from the session now, and on a listener that is not an edge one whose message the private-project rule withholds or gives back (`sessionRelays.privateCheckedWithholds`).
  A restart keeps the consumer and has the server put back every message that awaits an acknowledgement, whichever process it was delivered to: it sets the consumer's `AckWait` to `requeueAckWait`, waits `requeueWait`, and sets `AckWait` back (`bus.SessionConsumers.RestartAtFloor`), and nats-server then delivers those messages before any new one, in the order they reached its queue.
  Before the relay hands on the first of them, its pull waits for the count that the restart's second update answered and puts those that came in stream order (`bus.SessionPull.AwaitRequeued`), since the server's queue holds a message that an ending relay returned before one that it could not return.
  One that comes later than `requeuedNextWait` after the one before it keeps the server's order.
  Where none of them comes, the relay asks nothing and counts each as missing, since an ending listener can pull one after the server has put it back.
  Where some come and others do not, the relay asks the server how many can still be missing (`bus.SessionConsumers.NotReturned`): one that was delivered since and is still on its way is not.
  The server counts what awaits an acknowledgement and does not say which messages those are, so a late acknowledgement of an earlier delivery can leave open whether a missing message or one that came was confirmed; a message that can be missing counts as missing, since the relay has handed on none yet.
  The first such message, which the server does name, does not settle it: the leader of a replicated consumer counts an acknowledgement at once, and names the first message by what its replicas have stored.
  Where the server does not answer that question either, the relay logs it at WARN and counts each message that did not come, and it ends where its own context has ended.
  Where one can be missing, since the server's timer fired after `AckWait` was set back or the consumer's leader changed, the relay restarts again before it hands on any message, at most `relayRequeueRepeats` times; after that a missing message comes once its ack wait has passed.
  The second update goes out also where the restart was cancelled meanwhile; another listener can have the session by then and can have changed its filter, so that update takes the consumer's plan as the server holds it and changes `AckWait` alone.
  Where the read of that plan finds no consumer, the restart counts it as gone, as where an update says so.
  The second update waits 5 seconds for its answer (`bus.SessionConsumerCallTimeout`), and the read before it takes its time from the same 5 seconds, since the listener's stop has 10 seconds for all that it waits for.
  nats-server compares every two filters of a consumer at each update, whichever setting the update changes, and takes about 3.1 seconds for the longest list that the tests hold, 4,806 filters.
  With a wait of 2 seconds, each restart of such a session that has a message awaiting an acknowledgement would fail on its second update, and the session would receive nothing.
  The same still happens while nats-server takes longer than about 5 seconds for one update: each restart fails, and the relay tries again until an update is answered in its time.
  The session's messages wait in the stream meanwhile, unacknowledged, so this holds them back and loses none that the stream still keeps.
  The short `AckWait` can stay on the consumer in three ways: the listener crashes between the two updates, the second update or the read before it fails or gets no answer in its time, or nats-server makes an unanswered first update after it answered the second.
  The next restart, filter write or full registration that finds the short `AckWait` on the consumer sets it back, a restart before its pull, also where nothing awaits an acknowledgement.
  A restart whose update got no answer in its time fails, since the server can still make that update once the relay pulls.
  nats-server can still make a filter update that got no answer, so the listener remembers that update's list for the consumer (`bus.SessionConsumers`), and until it forgets the list the next registration, filter write or restart that keeps the consumer sends its own update, even where the consumer already shows its plan.
  The listener forgets the list once it reads the consumer with it, once a later update of the consumer is answered, once the consumer is deleted, or once a call that holds the session's lock finds no consumer.
  In the fixed naming mode a read without that lock and the answer to a create leave the list, since either can come after a newer update of the consumer of that name was left unanswered.
  An update sent over an unanswered one with another list carries a mark in the consumer's `description`, and only a read that shows the mark proves that update made, so a list whose update always outlasts its call is not sent without end.
  nats-server starts on the updates of all connections in the order it received them, but it checks several at a time and makes each one when its check ends, so it can make a short list before a longer one that it received first.
  So an update that got no answer can still change the filter after a later one was answered, and the listener sets that right only at the session's next full registration, filter write or restart (below).
  The remembered list is one process's, so another listener that takes the session over, or the same one after it starts again, does not know which updates are still unanswered.
  Therefore a listener does not keep its first registration of a session whose consumer it did not create, whether or not that registration sent an update, and the session's next heartbeat reads the consumer again and sets a filter that a late update changed (`registrationMemory.meet`).
  The listener counts a consumer as its own only where the registration learned that this listener's create made it.
  A create that got no answer, that was still in flight when the registration answered, or that ended with a consumer another listener had published does not count, and costs the session one more full registration.
  In the fixed naming mode nats-server answers a create that equals the consumer it already has as if it had made it, so a consumer that another listener made a moment before with the same settings counts as this listener's own.
  It keeps the second one, and it keeps the first one where it created the consumer, so each later heartbeat that changes nothing takes the unchanged path and reads no consumer while the listener trusts that registration (below).
  A registration that the listener answers outside a receive term does not count and is not kept.
  A registration counts as the first again after the session's entry goes or names another machine, and after the listener loses its receive term, since another listener can write the filter while this one is without it.
  The listener judges the change that its watcher reports and not the entry that stands when the report comes, so an entry that went and is back already counts as gone (`listenerDeps.initRegistrationMemory`).
  Where the listener writes the entry again before its watcher has reported another listener's delete, its copy can go from the old entry to the new one with no departure, and then only the end of the trust has the consumer read again.
  A listener trusts a kept registration for 15 minutes, less a part of 5 minutes that follows from the session's id, and the first heartbeat after that takes the full path, which reads the consumer and sets a wrong filter right (`registrationTrustedFor`).
  Where only that age asks for the full path, the listener first makes the reads that a full registration needs, all within 1 second (`trustEndedReadWait`): the stream, then the session's interest row at its bucket's leader, and then the consumer.
  In the fixed naming mode, where a reconnect has left the gate of the session consumers' cutover marker shut, it reads that marker before them, so the warning that names the read without an answer can name the marker too.
  The heartbeat takes the full path once the hub has answered each of these reads.
  The listener makes these reads only while the request has 2 seconds left, 1 for the reads and 1 for the writes after them (`hubAnswers`), so a heartbeat that waited long for the session's lock still renews the session's entry.
  With less time left it logs a WARN line, the heartbeat takes the unchanged path, and the next heartbeat tries again, so where every heartbeat has less than 2 seconds left the trust does not end.
  A refusal, a missing row and a missing consumer are answers, and an error that says one of them has no leader is none.
  Without every answer the heartbeat takes the unchanged path, which renews the session's entry, and the next heartbeat reads again, so while the hub is silent on one of these reads the end of the trust alone refuses no heartbeat.
  A relay's restart whose consumer call gets no answer still drops the kept registration (`sessionRelays.restart`), so the session's next heartbeat takes the full path and is refused while the hub stays silent.
  The unchanged path itself needs the session's entry and its known-session record, so a hub that is silent on either refuses the heartbeat on both paths, and the listener reads neither here.
  A hub that answers these reads but refuses, or does not finish in time, a write that the registration needs refuses the heartbeat.
  Where only the repair of a change that came during the registration fails, the heartbeat can still be answered `200`, and the listener does not keep that registration.
  In both cases each later heartbeat takes the full path until one succeeds, and a session whose heartbeats are refused meanwhile can lapse, where the entry write of the unchanged path alone would have kept it live.
  The entry's write keeps the rest of the request's 3.5 seconds (`sendRequestBudget`), and a hub that does not answer is asked for at most one read of the interest row and one of the consumer for each session in a heartbeat's 90 seconds, and for four stream reads a second for all sessions together, which share them.
  So a filter that a late update makes wrong unseen stays wrong for at most 15 minutes and the wait for the next heartbeat (90 seconds, `contracts.SessionHeartbeat`) while the hub answers in that time, whether that update was overtaken, was sent before a take-over, came from a second live listener of the session, or only looked made because the consumer already showed its list.
  Events published meanwhile on a topic that the filter lacks do not come back to the session.
  The registration, restart or repair that puts the topic back tells the session a gap for them ("Gap notices").
  A late update can also bring back a topic that the session has left, and then the session's client is sent the events on it until the filter is set right, and answers them `done` without showing them.
  The bound costs each live session one full registration in 10 to 15 minutes: about eleven requests to the hub beyond an unchanged heartbeat's, which are nine reads (two of the stream, three of the consumer and four of the stores) and a write each of its interest row and its known-session record, both past their refresh ages by then (`store.InterestRefreshAge`, `session.KnownSessionRefreshAge`).
  It sends no filter update where the filter is right.
  nats-server puts back what awaits an acknowledgement whatever the filter is now, so a message on a topic the session has left is sent once more, and the session's client answers it `done` without showing it.
  A session that answers nothing would be sent it again at each restart, with every other unconfirmed message behind it, so a restart after a probe that found its message outside the filter deletes and creates the consumer instead (`RestartAtFloorDroppingUnfollowed`).
  Where the answer to either update shows a pull request that waits, another relay's or one that a lost connection left, that request takes what is put back, so the restart deletes and creates the consumer instead.
  With fixed names, another process can delete the consumer and create it again under the same name between the restart's read and either update.
  An update answers the consumer's creation time, so where the filter's update or the second of the two names another time than the one read, the restart goes on with the consumer that the answer describes, its ack floor and its delivered position: those it read are the deleted consumer's, and a relay that took them for the new one's would forget which messages the session has completed.
  It sends no further request for it: the messages that the new consumer has unconfirmed come once the relay restarts again (`relayRequeueRepeats`), or once their ack wait has passed.
  In one case it does: where the deleted consumer had unconfirmed messages and the answer to the filter's update came from the new one, the two updates of `AckWait` go to the new consumer, and the server puts back at once what that one has unconfirmed.
  Such an answer counts only where it shows everything that the update sent: the filter, the other settings and, where the update carries one, its mark in the consumer's description.
  A single server that started again answers a consumer's first update with everything as it was at its start, the time of that start as the consumer's creation, and then the restart goes on with what it read; for the same reason the answer to the first of the two updates of `AckWait` tells the restart only whether a pull request waits, and that the consumer is gone.
  Where the restart then deletes that consumer and creates it again, it starts after the floor that it read first, or after the last delivered message where the last answer shows none that awaits an acknowledgement, and no answer's floor counts: an older filter that a third process put on the new consumer can have let a waiting pull request pass a message before one that it confirmed.
  So what the new consumer had confirmed can come again.
  Where the restart keeps that consumer, it judges whether the stream has lost messages of the session from the floor that it read first (`GapFloor`).
  The relay then reads the stream once more, for at most a second, after it has set the filter, and where the stream was replaced before that consumer was made, the start takes the new stream's identity and sequences, and judges that loss from the new consumer's own floor (`bus.Client.OnItsStream`).
  A read that fails, or a stream newer than the consumer, leaves the start as it was.
  Where the server answers the first of the two that the consumer is gone, the restart makes its own at the floor it read, whatever the second answers, and deletes a consumer that another listener made meanwhile, so that session can be sent messages again.
  A restart deletes the consumer and creates it again at its ack floor only where the stream lost messages that the consumer was past, where the server answers an update that the consumer is gone, where a message awaits an acknowledgement and either a pull request waits, the filter changed or the probe's message is outside it, or where a pull request still waits after a pull of this listener's own relay ended and the server may still hold its request, in this receive term or in the one before (`sessionRelays.mayMeetOwnRequest`), or where a pull request waits and either the probe's message is outside the filter or a relay that found no consumer looks again (`sessionRelays.restart`, `run.unfollowed`, `run.missingUntil`), or where a pull request waits before the first restart that works of a relay that the gain of a receive term started, where the lease was taken from an expired record, as a lost node's request can (`relayRun.gained`).
  While the session's path is not known, a restart takes the consumer as it stands and changes nothing at it.
  A relay that finds that the stream lost messages meanwhile restarts once the path is known.
  The relay then keeps each of these reasons to drop a waiting request for its next restart.
  A create at an old sequence makes nats-server count the pending messages from there, which can read each later block of the stream while every write to the stream waits.
  The relay counts the deliveries of a message put back from the first one it receives, and from 1 again where another listener made the consumer again meanwhile, so `Envoy-Delivered`, the delays of a refused message and a take receipt's attempts start again at 1, as with a consumer created again.
  The consumer is deleted when the session deregisters (`DELETE /v1/sessions/<id>`), when the session reaper deletes its record (`session.SessionReaper.DeleteConsumer`), when a shared listener's sweep finds the session gone (`sessionConsumerSweep.pass`), or by name in a holder-owned sweep interval after a shared listener that has held the session consumers' grant saw another listener delete its record (`sessionDelivery.keepObserved`).
  A sweep pass and failed-delete retries run only in the holder-owned sweep loop, at `ENVOY_SESSION_CONSUMER_SWEEP_INTERVAL` (`defaultSessionConsumerSweepInterval` by default), and a pass makes at most `sessionConsumerSweepCap` tries, each for one session: in the fresh mode one try can delete several retired consumers.
  The shared listener installs its `OnDelete` and `OnLapse` observers for the receive term before relay ownership starts the term's consumer list, and removes them when the term ends.
  It lists the stream's consumers only for an armed cause: a session record that lapsed with no observed delete (`session.SessionRegistry.OnLapse`), or a pass that could not finish.
  That holds in the fixed naming mode (`ENVOY_CONSUMER_NAMES` unset or `fixed`); in the fresh mode every trusted pass lists, since that list also ends the selection bucket's replay mode (`endReplay`) and deletes each session's retired consumer names (`cleanRetired`).
  A lapse is found at the cached deadline or when a completed read removes a row it found no evidence of, including a refill completed entirely between sweep intervals.
  Every such read removal reports a lapse regardless of its local deadline, since server and local clocks have no declared skew bound; delivered delete/purge markers and malformed values raise no lapse, and an unchanged refill arms nothing.
  A pass over an untrusted session cache lists nothing and arms the next trusted pass even if the sweep had settled with no cause.
  A failed list, the delete cap, a leader read that did not answer, a record the bucket still holds or a grant refusal keeps an existing cause armed; a grant-refusal-only pass creates no new cause unless it drops a binding list it held.
  Causes in one interval share one list, and in the fixed mode a trusted pass with no cause lists nothing of its own.
  In the fixed mode the first pass after a gain of the durable binding uses the list the session relays made at that gain (`sessionRelays.listConsumers`), so a start costs one list; in the fresh mode no pass uses that list, and every trusted pass after it has come makes a list of its own, with a cause or none.
  An incomplete list retains usable records from all answered pages but excludes names also reported missing or offline.
  Only a missing or offline name keeps the scan incomplete. Relays can use the records it returned, but the sweep keeps its cleanup cause and does not end selection replay until a complete scan.
  An entry that is nil or has no name is left out, and when the counts then do not add up in three reads, the list fails (`listConsumers`).
  A failed leader read or consumer delete keeps the consumer's name for a retry at the next holder-owned interval (`sessionDelivery.retryFailedDeletes`), whether the reaper, a clean stop, a pass or a retry made the attempt.
  A standby that handled a clean stop retries after it takes the lease.
  During that term, a shared listener that has held the session consumers' grant, shown by the server answering a session consumer call of its own (`sessionDelivery.consumerGrantHeld`), also keeps the name of each session whose record's delete or purge its session cache delivered while it had no delete of its own in flight for that session (`session.SessionRegistry.OnDelete`), since the listener that deleted the record may have deleted no consumer: one whose NATS user may not manage session consumers has its consumer delete refused and keeps no name.
  The retry deletes by name (`bus.SessionConsumerName`), with no list, and tries at most `sessionConsumerSweepCap` names per interval of that holder-owned loop.
  A name whose record the bucket's leader holds again, or whose consumer is already gone, is dropped after its try, so an observed delete costs each observing holder one try, and more only where that try fails as a delete.
  A delete refused for want of a grant keeps no name, no observed delete keeps one on a listener that has not held the grant or while the grant-refusal backoff stands, and no retry runs while it stands, so a listener whose NATS user may not manage session consumers, which observes every record delete of the fleet, keeps none of them.
  An edge listener runs the retry by name in its ordinary single-pod holder work, with no sweep pass or record-end observers, since shared listeners' passes and retries judge its sessions too.
  A no-lease listener runs its ordinary single-pod holder work too.
  Before deleting a consumer the listener records its ack floor on `notifications.envoy.resume.<session id>`, a lane that no session consumer's filter takes.
  The machine's durable acknowledges those records without relaying them. A session that returns with no resume point of its own can start after the recorded floor.
  In the fixed naming mode a relay restart that makes the consumer again records that floor too, before its delete, so where a stop, a crash or the end of the receive term cuts it between its delete and its create, the next create of the session starts no later than that floor plus 1, whatever resume point the registration sends.
  Where such a restart finds the consumer already gone, it first saves the start after that floor in the listener's memory, so its next try still starts there when the record cannot be written.
  Where it then reads a stream with another identity than at its first read, that start is a sequence of the old stream, and the consumer starts at the new stream's first message.
  A saved start stays in the listener's memory until a create of this listener is answered, a restart or a registration keeps a consumer it finds, a deregistration records it, or a registration or a deregistration finds a later resume record of the session from another writer.
  It knows neither its stream nor what the session confirmed at another listener since.
  In these orders a message can still be lost or repeated with nobody told:

  - The stream is made again before a create from a saved start, which can then skip the new stream's first messages.

  - Another process makes the consumer from a later start, between a restart's two updates of `AckWait`, or after the consumer was found gone and before the restart fails.
    The next restart keeps that consumer, so the unconfirmed messages before its start are not delivered.

  - A restart saves a start and fails, and the session goes on at another listener and comes back.
    A relay restart that then finds no consumer creates it from the saved start and looks for no later resume record, and a registration does the same where the stream holds none.
    That create repeats messages that the session confirmed there, and on a stream made again meanwhile it can skip some that it did not.

  - The consumer is gone and no record says where it stood, as where the record could not be written, or where a delete with no answer was made late.

  - A listener stops, or the session's registration ends, before the session has heard of a gap that it is owed.
    The gap for a lost topic is known only to the process that found it, so the session is not told either where that process neither relays to it nor answers its next heartbeat.

  - A late delete takes the consumer of a session that has registered again at another listener, after that consumer had lost a topic and passed a message on it.
    The repair after the delete finds no consumer and makes one after the floor of the deleted one, so nothing compares the lost topic with the session's row.

  - The registration answer that tells the gap of a lost topic is lost on its way to the session.
    The listener takes a gap for told once it has written the answer.

  - Two listeners write the filter of one session at the same moment.
    One has found a topic on the consumer, the other takes it off with an older list, a pull passes a message on it, and the first puts it back with the list that it had already made.
    The first never saw the topic missing, and the other finds it back, so neither tells the session.
    An earlier write of the same listener that got no answer does the same where it lands at that moment.

  - The session was told of another gap before, and its client takes the gap of the lost topic for that notice.
    After a registration's answer that told a gap, `consumer-delivery.ts` shows no gap without a key on the next frame, however late that frame comes (`gapTold`).
    The first frame after a relay restart can also carry a key that the client has shown and not confirmed yet, and a client shows nothing for such a key.
    The client answers `received` both times, and that settles the gap of the lost topic, also on a frame with a key, so nothing tells it later.
    The client can pass over the gap in a registration's answer in the same way (`answered`).
    It shows nothing for a key that it has shown and not confirmed yet.
    It shows nothing for a gap without a key where its last gap moved it back to the position that it resumes from and no answer without a gap has come since, or where it has just told the session that the stream was made again.
    The listener takes the gap in that answer for told all the same.

  - A wildcard that is left on the consumer covers a topic as the session's row spells it, and not the other form of its subject.
    `notifications.dispatch.*.INFRA-1.*.>` covers `notifications.dispatch.issue.INFRA-1.issue.updated`, and not `notifications.dispatch.issue.INFRA.INFRA-1.issue.updated`.
    `LostTopics` compares the row's spelling alone, so it finds no topic lost.

  A restart that cannot write the record deletes nothing.
  The restart's write holds only over the record it read: where another writer's record came first, the restart reads the consumer again, and the record too unless the consumer is gone.
  Once the consumer exists again, the listener puts the record back as the restart found it, unless a later record was written; where that write fails, or the restarting listener stops first, the floor stays and a later create can repeat messages.
  A record put back names when it was first written (`since`), and a create counts its life from then, and a restart's record that was left behind (`restart` marks it) is put back by no later restart.
  A stream of more than one copy can answer with an old end for a while after its leader changed, so an end before a session's position is not yet a loss (`SessionConsumers.judgeEnd`).
  Until it is known, a restart keeps the consumer and the relay goes on delivering from it, and a registration or a repair without a consumer creates none and is answered `503 consumer_error`, which the client sends again.
  The listener remembers for the session's position when the first such answer came, and the relay asks again every five seconds (`sessionRelays.settleEnd`).
  A running relay asks too once a registration of its session found the client's or the consumer's position past the stream's end, and goes on asking while the answer is in doubt: the registration tells its client of no loss then, and once new messages have filled the lost sequences, no later registration finds one.
  Such a registration writes a new mark into the session's entry (`SessionEntry.EndDoubt`), so the relay looks also where another listener answered the registration.
  A heartbeat that changes nothing reads no end and asks for no such look.
  Looks that come while a read of the stream is under way share the next read, and while an answer is late, a further read starts at most every 250 ms.
  The sessions that hold one answer about the stream share the read of a message in it.
  The stream lost messages where it stored one more than five seconds after that answer at a sequence before the position; five seconds allow for the clocks of two NATS servers.
  An end that has not moved for two minutes also counts as a loss, since a session that gets its mail twice is better off than one that gets none.
  A message that the consumer hands over starts the two minutes again and proves nothing, since a stream that lost messages can have grown past the position: the message at the position of the first answer still decides.
  Where the end covers the position again and no such message is there, nothing was lost.
  A consumer that was made more than five seconds after the remembered answer starts where its maker judged that the stream stands, so it ends the memory: its position is judged anew.
  The resume record of a consumer that was deleted keeps when the consumer was made (`SessionResumeRecord.Created`) for the same comparison, and a record without it ends no memory.
  The memory is the process's own: a listener that stops first judges anew, and a stream that lost messages and grew past the position within those five seconds, or before the next listener asks, is not told from a sound one.
  A position that a restart found past the stream's end stays judged so for the retries of its create and for a deregistration after a failed restart, since the restart's own record moves the stream's end.
  A retry that finds a consumer which ends that memory, as the one that a create without an answer made does, keeps that consumer.
  In the fresh naming mode a restart writes no resume record, since the session's selection record holds the new start before the restart deletes anything.
  In the fixed naming mode a restart deletes only the consumer that it read: it reads the consumer a second time right before its delete, and where another call made it again meanwhile, it deletes nothing and starts over from the new one.
  Where that read fails, the restart fails too and deletes nothing.
  Where it finds the consumer of the first read, the new one starts after the floor of that first read, so what the session confirmed between the two reads is delivered again.
  The later floor can lie past a message that the session never got: a consumer passes over the messages of a topic that it does not follow, and its floor with them, and another listener can take a topic from it and give it back between the two reads.
  The server deletes by name alone, so a session that stops and returns through another listener after that second read can still lose its new consumer to the delete.
  So between its delete and its create the restart reads the session's record at the bucket's leader, and where a registration came after its last read of the consumer, it creates the consumer no later than the start that the record names (`sessionRelays.owedSince`).
  A registration that writes its record after that read confirms its consumer after the restart's delete, and a consumer that starts later than the record's start is then made again at that start (`sessionDelivery.confirmRegistered`, `bus.SessionConsumers.EnsureNoLater`).
  A registration can be answered before it knows its consumer: NATS still makes it, or the one that the registration's create met starts later than the session was told.
  Such a registration marks its start in the session's record as a promise (`consumer_unconfirmed`, `session.SessionEntry.PromisedStart`).
  The listener does not keep it for the unchanged path, which looks for no consumer, so the session's next heartbeat takes the full path (`listenerDeps.keepRegistration`).
  Until a later registration finds its consumer, each registration of the session, at any listener, starts the consumer no later than that start (`sessionDelivery.promisedStart`).
  A registration that replaces the record without having read the promise carries it over in the same write (`session.stampClaim`).
  The mark names its registration and its start, so it no longer counts once a listener of an earlier build has registered the session, though that listener keeps the field.
  The promise ends with the record, at the session's stop.
  Both checks tell the consumers of a session apart by their creation time (`session.SessionEntry.ConsumerOrder`), as a late delete's repair does.
  A session that returns with a resume point and finds a consumer that starts later, while the bucket holds no registration of it or one with such a mark, gets the consumer made again at its own start (`sessionDelivery.owedBefore`).
  A registration can take more than one pass, and that check of a later pass reads the record that an earlier pass wrote.
  So the registration remembers the consumer that its last pass left and the place of it, and a later pass that finds another consumer makes it again where it starts after both that place and the start that the session asks for (`passPlace`).
  A session that returns with no resume point, while the bucket holds no registration of it, asks for the start after its resume record's floor, so that neither a create that is still to be made nor a consumer that was made after its stop skips what it has not confirmed (`sessionDelivery.returnStart`).
  A delete goes by name, so on the second of two listeners it can take the consumer of a session that has registered again meanwhile.
  The listener then creates that consumer again at the start that the session's record names, and after the recorded floor only where that record, read at the bucket's leader, names the creation time of the consumer that the floor was read from (`consumer_created_at`).
  Where the session has come back from another path and the start in its record can belong to another stream (`sessionpath.Answer.NoPlace`), that start never counts: the consumer starts after the floor where the floor counts, and else only at a place in the session's resume record or in this listener's memory.
  Where the record of its moves says at which place this path begins again (`sessionpath.Answer.Back`), the consumer starts after that place, whatever start the session's record or the program names, and only a consumer or a resume record with the number of this stay can put it later.
  The session's record keeps the number of the stay that its start is of (`consumer_stay`), so a start from before the session left, a promised one too, counts for nothing once the session is back (`sessionDelivery.ofStay`).
  A start before the stay that the program names, or a create from before the stay that is still under way, is answered as the first message of the stay (`sessionDelivery.toldStart`), and no consumer of the stay is made again for it (`bus.SessionConsumers.EnsureNoLater`).
  Where the listener has forgotten that create's start already (`bus.SessionConsumers.NoteStart`) and the program names none, the answer is the start 0, which promises nothing.
  A relay restart that makes the consumer again leaves that time as it was until the session's next registration, so a late delete before then starts the consumer at the record's own start, which can repeat messages and skips none.
  A resume record, a restart's too, only lowers a start that a registration or a repair asks for.
  The start that a failed restart left does the same, except one past the stream's end, which replaces the start asked for.
  It counts for the session's registrations until the stream holds a later resume record of the session from another writer (`bus.SessionConsumers.latestPendingStart`).
  The inactive threshold (`inactiveThresholdFor`, `bus.InactiveThresholdFor`) is the longer of the session record's lifetime and the gone horizon, plus one reap interval, one sweep interval and `inactiveThresholdMargin`, with a floor of `bus.SessionConsumerInactiveThreshold`.
  That threshold lets the server remove a consumer the listener did not delete. That removal records no resume floor; only the listener records one, before a delete of its own.
  When a session registers from a stopped interest row with no resume point, pending start or resume record for this stream, its new consumer starts at the stream's first sequence so it receives retained messages on its kept topics.
  Where no resume record of this stream says what a session has read, its new consumer starts no later than the oldest message that the session's known-session record names as owed and that the stream still holds, whatever resume point the registration sends (`bus.SessionConsumers.SetOwed`).
  So the session is sent that message and is not told of it as lost, and what it answered after that message comes again, which the plugin drops by identity.
  A consumer that is made again at a start which was already answered to the session keeps that start.

- A frame too large to publish: a frame carries the stored message's bytes under the relay's own headers, so a message stored with less room than those headers take cannot reach its session whole.
  When the session consumers' publish refuses a frame for its size (`bus.MessageTooLargeError`, from the bus's own check or from nats.go's refusal), the relay publishes a notice in the frame's place, under the frame's own headers and a reply subject of its own that maps to the frame (`noticeReply`), and goes on to the session's next message (`sessionRelays.publishFrame`, `publishTooLargeNotice` in `cmd/listener/relay_too_large.go`), so that message holds back none of the messages after it.
  The frame stays awaited under its token while the notice goes out, so the session's answer to the notice settles the message as its answer to the frame would: `done` acknowledges it, and `nak` has the server deliver it again, and so the notice again.
  The relay acknowledges nothing itself: an acknowledgement before the notice would leave, if the notice's publish failed, a message acknowledged and no notice.
  Each send of a notice writes one WARN line, `session relay sent a notice in place of a message too large to relay; the session's answer to the notice settles the message`, naming the session, the stream sequence, the event id, the topic, the size, the frame size, the max payload and the cut: a `nak`, or a relay restart before the session answered, sends the notice again under the same event id and writes its line again, and a relay restart after the session's `done` sends neither.
  The notice is the listener's own envelope (`source` `envoy`) on the message's own topic, with the summary `a message too large to deliver: <event id> on <topic>, <size> bytes` (the stream sequence where the message names no event id), and its event id and dedupe key (`envoy.too_large.<id>`) are drawn from the stream's identity and the sequence, so every notice of one message is one event to the plugin's delivery ledger.
  Its payload holds `reason` `too_large`, the message's `event_id`, `original_topic`, `stream_seq` and `size`, the `frame_size` those bytes make with the relay's headers and the server's `max_payload`, both as the refusal named them, and the message's `source`, `source_session`, `payload_summary` and a GitHub event's `repo` where the message holds them.
  An edge relay adds the registration's projects in `Envoy-Projects` to the frame of each notice of a Dispatch event, and that `frame_size` counts the line.
  The line takes room from the notice and none from the event, since no other frame has it.
  The notice is built to fit its own frame whatever the message holds (`noticeTexts.carried`): its event id, source, sender session, summary and trace id are each cut to one line of 160 characters (`noticeField`), and so is the topic where the summary names it; the topic itself is kept whole up to what NATS takes as a subject (`contracts.SubjectMaxBytes`), and one that is empty or past that gives way to the subject the frame names; a `repo` is kept whole, or left out when it is past GitHub's own limits or named in a way readers disagree on; a role mark is kept whole, or left out where it would have to be cut; and a `holder_epoch` of 1 or more is kept, so the notice of a role frame carries the epoch of the claim the frame was forwarded under, and any other is left out, since the envelope's schema allows none below 1.
  Once an edge socket has answered a message's notice `nak` as `notice_not_canonical`, this relay sends that message's notice as a build before the holder epoch makes it, with no `holder_epoch` and none in `cut` (`sessionRelays.edgeRefusedNotice`): such an edge takes no other.
  So it refuses a message's notice at most once for each relay that sends the message, but in two cases, which each cost one refusal more: the relay's refusal record drops the message, or the edge's answer comes after the relay forgot the frame, and so sets no mark.
  A redelivery for any other reason keeps the epoch.
  The reason counts from an edge that gives one: a hold answered with no reason reads as the session's own `nak`, so the relay would send that edge the notice with the epoch on every delivery.

- A bare notice: a too-large notice past its room, the max payload less the frame's headers, is built again bare, with every text of the message left out, its trace id among them, no holder epoch, and the subject the frame names as its topic.
  In either notice `cut` names each text the message holds that the notice does not carry as the message holds it, the topic and the holder epoch among them, by its name in the payload or, for the holder epoch, the role mark and the trace id, in the notice's envelope (`holder_epoch`, `role`, `trace_id`), and no other (`noticeTexts.cut`).
  A bare notice still past its room (`errRelayNoticeTooLarge`) is not sent.
  Only a server whose max payload is smaller than the notice's fixed fields, its subject and the relay's headers meets that, and it is the one case in which the session is told nothing: the frame fails as any failed publish does, the relay restarts at the consumer's ack floor, and the message stays unacknowledged and comes first again, so it holds back the messages after it.
  A notice whose publish fails is the frame's failure too, and the relay restarts at the ack floor the same way.
  The listener's own checks leave a frame its room ("Send and publish answers"), and a webhook delivery past that room is refused `422`, as one past the max payload is (`failureOutcome`, `internal/webhook/webhook.go`).
  The writes that keep the stream's bound alone, which `bus.RelayFrameHeaderBytes` names for a message stored on its own subject, can still store a message in that band, and so can an older build or a max payload the server has since lowered; each such message reaches its session whole where its own frame fits, and as the notice where it does not.

- A copy too large for required headers: each forward and keep of the listener names, in `Envoy-Origin-Subject`, the subject its message was first published on ("Each forward and keep", below), and one rule in the bus weighs the stored copy with that header at every store and at the publish route's check of a forward (`fitHeader`, `internal/bus/origin_fit.go`).
  Where only that header takes the stored copy past the max payload, the listener stores the copy without it, writes a WARN line and counts it on `envoy_origin_headers_dropped_total{path,source}`: the message goes where it would go with no header, and a reader then judges the copy by the subject it is stored on.
  The line and the count come where the bus leaves the header out, before the send and whatever comes of it (`bus.Keep.OriginDropped`, `originDropReport`), so the count can be too high and never too low: a send that the server refuses counts, and so does one that finds its copy stored already.
  One request, pass or walk counts each message once, by its event id and source, however often it sends it; a later one that sends it again counts again.
  The bus gives the report the envelope that it sends, so a retry that sends an earlier stored frame again reports that frame and not its own message.
  So a Dispatch direct message of no project that a successor is handed without it reaches only a successor that every project's frames reach.
  A header that names a project or a repository that the copy's own role and topic do not name is never left out, since a reader could then show a private project's message to a session without that project (`bus.OriginNamesMore`).
  Neither is one on the merge-state form, whatever repository it names: the edge rule reads that copy's repository from the payload, and only for the form.
  Neither is a private one, whatever the copy names: it holds the copy to the rule of a private record.
  Neither is one of a GitHub event, or of a Slack channel's, a team's or a meeting's, where the topic is not of that kind, nor one of the daemon's input to a session: a limited member or a successor could otherwise receive a copy that is not for it.
  With `ENVOY_LISTENER_SOURCE_CHECK=true`, a publisher-source copy also keeps its origin header, since that rule needs the first-published subject to confirm the source.
  The role and the topic name only what each reader reads in them: a role names the project of its claim, so a mark with a dot too many, such as `PRIV.x.y`, names none, and an agent topic names none, since the private-project rule reads none there.
  Where a required origin header or kept-copy identity makes the stored copy exceed the payload or header-block limit, no copy is made (`bus.OriginTooLargeError`, `bus.KeptMetadataTooLargeError`), and the end is counted on `envoy_origin_copies_too_large_total{path}`.
  Required metadata is never dropped to fit.
  Metadata that alone takes the copy past a bound gets the typed metadata refusal; a body already too large keeps its ordinary size refusal.
  A failed required terminal report leaves the takeover cursor or relay acknowledgment pending; after reporting succeeds, the following message can proceed.
  The kept walk and the takeover and hand-over passes end a message the same way where its next copy is past the limit whatever its headers (`copyTooLarge`, `cmd/listener/origin_copy.go`), since each would stop there and hold back the messages behind it.
  Such a message fitted where it is stored, and what Envoy adds to the next copy takes it past the limit: a longer key and message id, a kept copy's identity, the time it was kept and, on a forward to a holder, the holder epoch.
  A forward leaves out no holder epoch to fit, since every role message to a holder names it.
  The kept walk ends it at once with the step that ends an expired copy, so a session sender gets a dead letter whose reason is `too_large`, Dispatch gets its expiry notice, and a copy with neither counts on `envoy_role_kept_expired_unaccounted_total`; where a holder may already have an earlier forward, the letter says so.
  The relay's role copy ends no such message: it gives the message back with a delay and goes on, so nothing behind it waits, and a session that takes its role back still gets it.
  Where that session does not take the role back, the relay tries again until the message leaves the stream, and its sender hears nothing.
  The role lane, the relay's role copy, and the takeover and hand-over passes send the session the message names as its `source_session` one dead letter, unless the message is under a publisher's source (`endedOriginCopy`, `cmd/listener/origin_copy.go`).
  A message they end that names no such session, one from Dispatch included, leaves the ERROR line and the count alone: an expiry notice names a kept copy's sequence, and that message has no kept copy.
  On the takeover and hand-over passes and on the relay the letter says that a session may have received the message.
  On the role lane it says so only for a repeat that is too large to keep, of a message whose earlier kept copy was handed over or had ended (`errRepeatTooLarge`).
  A repeat that is too large for a live holder gets no such sentence: the lane forwards it without a question to the stream, so the listener does not know of an earlier send.
  For a direct message it names the session that the sender addressed, read from the subject the message was first published on, and says that a session that replaced it may have the message too: a hand-over knows only the session it replaces, and not each session that a copy went to before.
  Where an earlier hand-over stored its copy without the header, the next one takes that copy's own subject, which is always a plain agent subject, for that place.
  So the letter names no session for a copy that was handed over before and whose origin is a plain agent subject: it says "a session" (`addressedSubject`, `cmd/listener/role_handover.go`).
  A keyed message id hides that a copy was handed over, so the dedupe key that each hand-over gives its copy decides there.
  A message of the publish route opens its key as such a copy does, so under a keyed id its letter says "a session" too.
  The relay's letter says so at a first delivery too: the delivery count starts at 1 again with each new consumer of the session, and at a restart that keeps the consumer and finds messages waiting for an acknowledgement, so it cannot show that the session received nothing.
  On the notice lane each listener that ends an unkept message draws a fresh nonce, event id and minted dedupe key for its letter.
  On the agent subject it keeps the event id, key and message id made from the message's event id and its destination, so listeners of different builds store the letter once.
  The letter quotes none of the message because `source_session` is the publisher's own claim.
  The end is then a WARN line that names the letter, and an ERROR line where there is none, a letter that the bus refuses among them, such as one for a `source_session` too long for a subject.
  These paths log the end of a publisher's copy or one without a sender, without sending a notice.
  A route answers `413` for a copy that is too large without either required header.

- Listener notices: a session's dead letter and pending hand-over notice use `notifications.envoy.notice._.<session id>`, never the role's project, so a sender's edge token need not name that project.
  Before every publish the listener reads the stream's current subjects (`bus.Client.CapturesNow`), including after a lane is added or removed while it runs.
  With source checking off, where no stream stores the lane, it sends the notice on the session's agent subject and logs `listener sent a notice on an agent subject` with `event_id` and `session_id`, also where the send was not acknowledged, with the `error` then.
  With source checking off, a session id the notice lane cannot name uses the agent subject too, with that line at WARN and a reason.
  With source checking on, no letter goes to an agent subject: a missing notice lane leaves a kept letter or pending handover notice owed, before a claim or notice identity is recorded.
  An unkept message ends with one ERROR naming its event id, sender session and why its letter could not be stored.
  A session name with no notice subject gives up the letter with an ERROR and does not hold back a role's next message or its claim.
  The notice envelope keeps its agent topic and source `envoy`.
  A kept letter, a pending notice, or an unkept letter stored on the notice lane uses the `Nats-Msg-Id` `notice.kept.<nonce>`, a fresh 32-character lowercase hexadecimal nonce.
  A kept cursor's `notice` field records that nonce, a separately minted event id and a minted `publish.<random id>` dedupe key before the first publish.
  Every retry and listener that resumes the claim reuses all three, including after an unacknowledged publish.
  The recorded identity is also used on an agent subject, so a retry after the lane starts storing remains one stored notice across the two subjects.
  For an unsent publish, with or without an earlier unacknowledged attempt, the copy stays owed.
  After an unacknowledged attempt the claim runs out its window and the next publish reuses the identity; with no earlier attempt the release may clear it.
  A publish refused for certain settles the copy and gives up the letter with its log line, also after an unacknowledged first attempt.
  A cursor without that field is still finished, and a reader that knows only the older fields ignores it.
  Kept copies from daemon senders still report on `notifications.legion.<project>.reports` with their deterministic identity.
  Each copied value fits within 1024 escaped bytes, with smaller bounds where applicable; a longer key keeps exactly the first 1024 escaped bytes without splitting a rune.
  The whole dead letter stays under 16 KiB.

- The subject a frame names: a frame and its notice name in `Envoy-Subject` the subject the message was stored on, or the session's agent subject for a copy on one of the session's own per-session forms, the one subject every deployed client takes as its own (`bus.RelayFrameSubjects`).
  The relay judges every frame by the copy's scope (`checkedCopyScope`, `cmd/listener/copy_scope.go`): the session the subject it is stored on names, and the projects and repository of the subject it was first read on, which is the stored subject, or the `Envoy-Origin-Subject` that `bus.KeepOf` trusts on it.
  What the text alone names, and the cut of a Dispatch event for its reader, are in the package `internal/frameprojects`, which knows neither the subject nor the reader, so that another program can judge a stored message by the same rule.
  A private name is read in `internal/visible` (`visible.Copy.PrivateName`), since that reading compares the name with the text: the copy belongs to the project of the name, and where the text is not the event that the name tells, no session gets it.
  A person's direct Dispatch message of no project is the reader's own where its `target`, and its `thread_target` where it has one, name the reader or a session that it replaced, or, for a copy on the three-token agent subject of one of these, the session that the copy's trusted origin names (`visible.Copy.DirectTo`, `internal/visible/direct.go`).
  A hand-over leaves the payload as the replaced session's, so without the second case the successor would lose the message wherever the private-project rule or the edge rule applies.
  A post to one session that a later Dispatch build writes as a comment with no issue and no document is judged alike, by the session that its delivery names (`visible.Copy.DirectTo` too).
  It withholds a copy on another session's form, or under a form's prefix naming no session, before any frame or notice: it is acknowledged undelivered, logged at INFO and counted under `reason="another_session_form"`.
  It withholds each session's list (`native.SessionListPrefix`) and each record of a refused message (`native.DeadLetterPrefix`), the session's own too, in the same way under `reason="session_list"`: no filter written today takes one in, but a consumer can hold one that an older filter took in, and a restart has the server send an unconfirmed message again whatever the filter is by then.
  The relay names the subject the copy's projects are read from in `Envoy-Scope-Subject` where it is not `Envoy-Subject`: the per-session form a copy is stored on, or a trusted origin that is a per-session form, an agent subject, or a role subject or kept role lane that names a project; it names none for any other frame (`sessionRelays.sendFrame`).
  It writes both headers itself and passes no header a stored message carries, in any case of its name.
  An edge listener's relay socket trusts that header as it trusts `Envoy-Subject`, with no read of the stream: it reads it first on every frame, an ordinary frame and a claimed notice alike, and derives the copy's scope from the two headers with the relay's function (`relaySocket.frameVerdict`).
  A frame that names the header more than once or in another case, empty, or as a subject no relay names beside its `Envoy-Subject` (`bus.RelayFrameCopy`: the form of the session whose agent subject is shown, or another subject of that list beside a shown subject `bus.KeepOf` trusts an origin on), is answered `done` and counted under `reason="scope_subject"`, and a gap the frame marked is owed to the session's next frame; the socket strips every case of the header before a frame reaches the host.
  Where only this header takes a frame past the max payload, the relay sends the frame whole without it, by the frame's real size (`sessionRelays.sendFrame`).
  A Dispatch direct message of no project that was handed over from another session is then withheld at the edge, since only this header shows the socket that the message was that session's.
  The relay keeps the header where the frame could otherwise reach a session it may not, or be refused as no subject of its own (`scopeDecides`): where `bus.OriginNamesMore` says the origin is needed, and for a copy stored on a per-session form; such a message reaches the session as its notice.

- A notice at the edge: an edge listener's relay socket (`cmd/listener/relay_socket_notice.go`) judges a frame that claims to be a notice (its exact `source` is `envoy` and its `dedupe_key` begins `envoy.too_large.` or is named in a way readers disagree on: `relayNoticeClaimed`) by the message the stream holds, not by the notice's own fields, which a bare notice does not keep and which anyone the edge's grant lets publish on the relay subject can write (`relaySocket.noticeVerdict`).
  A frame whose `Envoy-Subject` is under a per-session form's prefix, a claimed notice among them, is no frame the relay sends, since the relay shows every copy on a form and its notice under the session's agent subject: the socket withholds it first, answered `done` and counted under `reason="shown_form_subject"`, and a gap the frame marked is owed to the session's next frame.
  Under one bound of 2 s, inside the relay's 3 s receipt wait, it reads the message at the frame's `Envoy-Stream-Seq` on the subject the frame's headers name, and the stream's identity, which must be the frame's `Envoy-Stream-Id`, each of the three headers named once and in no other case.
  That subject is the session's own per-session form where `Envoy-Scope-Subject` names one, which the relay writes on every copy stored on a form and its notice, and the frame's `Envoy-Subject` otherwise (`bus.RelayFrameCopy`), so a copy stored on the session's agent subject of a project is not taken under the agent subject in its old form.
  The relay writes the same two headers for a copy on the session's agent subject whose trusted origin is that form, as a message handed from the session to another and back is, so the socket reads that sequence once, by its number, and takes the message there on the form, or on the agent subject with that origin alone (`relaySocket.noticeOriginal`).
  A read that fails takes neither.
  A frame byte for byte that message is the message relayed as itself, and is judged as every frame is, by the subject the message is stored on.
  Otherwise the stored message is judged under the socket's own token by the edge's frame rule (`edgeFrameVerdict`) on the subject it is stored on: a message the socket withholds is withheld, answered and counted as that message would be, so neither it nor its notice reaches the session.
  The notice of a message that passes reaches the session only when the message's frame, under the frame's own headers but `Envoy-Projects`, is past the max payload of the socket's connection, and the notice is byte for byte one of the two the relay builds of that message, with its holder epoch or as a build before the epoch makes it, built again on the socket's side from the frame's own header bytes, its `Envoy-Subject`, that max payload and the notice's `issued_at` (`claimedNotice.canonical`).
  It takes either on any delivery, so a relay of an earlier build has no notice refused for the epoch it does not name.
  Where the frame names the registration's projects in `Envoy-Projects`, sorted, each once and with one space between them (`relayNoticeProjects`), the message is the stored event as those projects cut it, and the socket's token then judges and cuts that result.
  The session gets the event of both cuts itself if its frame fits the max payload without the header, and otherwise the notice that such a frame has, with the `issued_at` of the relay's notice and with a holder epoch only where that one names it (`claimedNotice.replacement`, [Envoy's invariants](../ARCHITECTURE.md#invariants)).
  The relay does not learn that the event went out in the notice's place, and the session answers it on the notice's reply subject, so the message counts in `refused` under `too_large`, and neither its receipt nor its completion counts ("Outcomes", below).
  A header that is repeated, in another case or no such list holds the notice as one that cannot be read, and the socket strips every case of the header before a frame reaches the host.
  Where the frame names no projects, the message is the stored one as the socket's own token cuts it, and its notice goes on as it came.
  A claimed notice whose read fails or names another message, or that is neither, is held: answered `nak`, never `done`, and not counted, so the message stays unacknowledged and the relay sends it again after its nak delay; the socket logs one WARN when a run of such holds starts and one INFO when it verifies a notice again.
  So while a relay and a socket run builds whose notices differ in more than the holder epoch, or hold their sends to different max payloads, each notice to an edge session is held until they agree: a delay, and a loss only where the stream drops the message first.
  A socket of a build that predates this judgment reads a notice by its own fields, as any frame, and can withhold one it cannot judge and answer `done`, which acknowledges the message with no notice reaching the session.

- The lanes' readers' rule: a message stored on the broker's wake lane (`notifications.envoy.brokerwake.<session id>`) or the notice lane (`notifications.envoy.notice.<project>.<session id>`) is applied only under its writer's id form, `brokerwake.<nonce>` on the first and `notice.kept.<nonce>` or `notice.catchup.<nonce>` on the second, each nonce 32 lower-case hex digits (`native.LaneMessageIDAllowed`), and never as a direct get's answer (`copyrules.LaneMessageRefusal`, in `internal/copyrules`, which imports no NATS package).
  The rule judges the stored subject and the raw header block as the stream stored it (`bus.StoredMessage.HeaderBlock`, read by `STREAM.MSG.GET`), never as nats.go decodes it: a line that does not end in CRLF or holds a bare CR, a status line other than `NATS/1.0`, a header line with no colon, no empty CRLF line or bytes past the first one, or the bytes of `Nats-Msg-Id` anywhere but as the name of one line (JetStream's search for a header's name can stop at such bytes and miss the field) are refused `lane_header_block`; `Nats-Stream`, `Nats-Subject`, `Nats-Sequence` or `Nats-Time-Stamp` are refused `lane_direct_get`; a missing or non-writer id for that lane is refused `lane_message_id`.
  It applies where the message would cause anything: the relay loop re-reads a lane copy of its own session by its sequence before the takeover copy, the private rule and the frame's publish, the pause probe passes on the loop's verdict for a frame the loop already sent, the durable path re-reads before it holds, wakes or hands off, the takeover pass judges each message it takes before it copies it to a successor, and an edge socket's notice check judges the message it reads.
  A refused message reaches no host, successor or daemon; it is acknowledged, counted by `envoy_lane_messages_refused_total{reason,path}` (`path` one of `relay`, `durable`, `handover`, `socket_notice`) and logged at INFO with the session and the subject.
  A failed re-read holds the message for redelivery and counts no lane refusal; the durable path counts its NAK as a delivery retry, and on the handler's last try ends the message with a WARN and no wake report.
  A stopped session misses that wake, but its own consumer can still deliver the stored copy when another cause starts it.
  The stream keeps each `Nats-Msg-Id` for its whole retention, so a pull aimed at a lane that replays a stored message stores nothing, and a successor's copy, stored on the successor's agent subject under the listener's own id, is never judged by a writer's form.

- Publisher sources and stored topics: `ENVOY_LISTENER_SOURCE_CHECK=true` enables both checks; empty, unset and `false` leave them off, and every other value refuses startup naming the variable.
  One switch reaches the listener and bus so the source rule and its origin-header size rule cannot differ.
  The relay checks before takeover or delivery, the role lane before forwarding or keeping, the durable reader before holding, waking or handing off, the takeover and handover passes before copying, and the kept drain before forwarding.
  The durable reader acknowledges without a judgment what it hands no session: the delivery exceptions, every `notifications.legion.` subject but a project's controller notice lane, every `private.` subject, and the lanes that only the listener or another reader of its own reads (`bus.ListenerOwnLaneOf`, `bus.IsReaderOwnLane`).
  With the switch on, the send and publish routes answer `400` before storing, waking or handing over any request that the source rule would refuse.
  The answer names `source` or `source_session`, its value and what to send instead: source `agent` or none, and a session's id or no `source_session`.
  The endpoint `sends_resolve` judges the subject that Dispatch names, and answers `bad_request` before it wakes or hands over.
  The send route judges the subject it would store on; the publish route judges its requested topic, including Dispatch's messages to a role.
  It judges a Dispatch message that the role service hands to a listener on the subject that Dispatch sent it on, which the stored copies carry as their origin.
  A delivery exception and a `notifications.legion.` topic other than a project's controller notice lane keep the route's existing source restriction, and source `envoy` is refused there too.
  On a topic under `notifications.team.program.` the publish route gives its own refusal, not the rule's: the rule's answer advises source `agent`, which may not publish there either (`native.PublisherSourceAllowed`).
  The first judgment reads the exact `source` field and calls `native.PublisherSourceAllowed`.
  Dispatch and the Legion daemon each have a row for `notifications.envoy.github_rate.`, which a session can follow even though it is absent from the listener's default filters.
  Repeated or case-variant `source` keys count as `forged_source`; repeated or case-variant `topic` keys count as `topic_mismatch` where the topic is checked.
  Under any source, or none, a `source_session` that is one of the envelope's source names, in any letter case and with white space at its ends, counts as `forged_source`; any other value stays the sender's own claim.
  White space is what Go or JavaScript calls so, U+0085 and U+FEFF included, and the hosts read the name the same way (`packages/contracts/fixtures/envoy-native/source-session.json`).
  The rule reads each field as a host does: by its exact key, and by the last value where that key stands twice.
  With the switch on or off, the listener takes the `source_session` of each copy, notice and hand-off that it makes in the same way (`roleframe.DecodeEnvelope`), so a second spelling of the key or a last `null` never names another sender.
  The listener's own wake reports, under source `envoy` on a wake subject (`bus.IsLegionWakeSubject`), are not judged: the publish route and every session's grant refuse those subjects.
  Escaped keys have their decoded names, and the counter labels the exact last source reading, with `other` for a non-string or unknown source.
  Valid JSON that is no object counts as `forged_source` with source `other`; malformed JSON keeps its existing outcome.
  The kept drain ends both kinds of body before it asks the rule, as copies it cannot decode, and counts them on `envoy_role_kept_undecodable_total`.
  On the three-token agent subject and the listener's own lanes (`bus.OriginHeaderTrusted`) it judges the concrete `Envoy-Origin-Subject`; on every other subject it judges the stored subject and ignores that header.
  A publisher copy on a lane that reads the header is refused where the header is missing, malformed or names that same subject, with an ERROR line naming the event, publication, subject and session or role.
  The kept drain ends it through the sender's dead letter or Dispatch's expiry notice where there is one and continues with the copy behind it.
  The listener's own letters use the notice lane while the switch is on; a missing lane leaves a kept letter owed, and an unkept letter ends with an ERROR instead of falling back to an agent subject.
  After the source passes, a copy on a subject a session may publish must have an envelope `topic` naming the same stored destination.
  Role subjects agree only when both successful `RoleClaimOf` calls name the same claim; an error never agrees.
  Agent subjects agree by session, and by project when both name one; every other pair must be equal word for word.
  The stored subject alone chooses the role, never an envelope's `role` mark: `copyrules.ReadStoredFrame` refuses a marked copy on a role, agent or team subject as `forged_topic`, and on every other compared subject, such as a Legion project's controller lane, the relay takes no role from the mark or the envelope's `topic`; the session gets the stored message with both as they stand.
  Publisher subjects, the four per-session forms, listener-owned lanes and the three-token agent form are exempt from the comparison, so forwards and subagent mail retain their intended routing.
  `copyrules.TopicNamesSubject` makes this comparison, by the functions that `copyrules.ReadStoredFrame` uses.
  A refusal by a reader reaches no host, holder or daemon: it is acknowledged, logged at INFO with the claimed source and `source_session`, stored subject, publication, session or role and the path that refused it, and counted on `envoy_source_messages_refused_total{reason,source,path}` (`path` one of `relay`, `durable`, `lane`, `drain`, `takeover`, `handover`; core delivery counts as `lane`).
  The line names a copy without a `Nats-Msg-Id`, or one stored under a keyed id, by its stream position, and leaves the publication empty where the copy has no position, as on core delivery of a role lane, or the stream's id cannot be read.
  A copy failing both counts only as `forged_source`; an otherwise valid source with a different stored destination counts as `topic_mismatch`, and an unknown source counts as `other`.
  Each reader judges the copy it reads and counts its own refusal, and counts it again where the acknowledgement failed and the copy comes again, so one publication may count more than once: compare a count only within one path, and across paths ask only whether it is zero.
  A publisher copy that fits only without its origin header ends as a copy too large for its origin header, never as a headerless forward.
  A route's `400` is not a reader's refusal and increments none of that counter.
  Set the variable to `false` or remove it and restart the listener to turn both checks and the publisher-header size rule off.
  To inspect refusals, read `envoy_source_messages_refused_total{reason,source,path}` and the INFO line `listener refused a message before delivery: its source may not publish on its subject, its source_session is a publisher's name, or its topic does not match its subject`.
  Before changing the switch, follow the [source-check deployment conditions](../infra/docs/gcp-dispatch-inputs.md#nats-routing-replicas-and-consumers).

- The broker's wakes (`internal/cipher/wake`): the sweep that expires a request, or denies it on a broker that signs nobody in, writes a row of `session_wakes` in the same transaction (`requests.Machine.endPending`, `Wakes.Record`), and the last sweep of each tick sends the rows that are due (`Wakes.SendOwed`).
  A row holds the nonce of the wake's `Nats-Msg-Id`, its event id and its dedupe key, each random, and its path, `lane`.
  With `BROKER_ENVOY_WAKE_LANE=brokerwake` the path is the lane: `Lane.send` publishes on `notifications.envoy.brokerwake.<session id>` as `brokerwake.<nonce>` with the stream named in `Nats-Expected-Stream`, and waits for the stream's acknowledgement on an inbox under `_INBOX_envoy._broker_wake`.
  The broker opens the lane's connection after its NATS auth service has started: that service can be the one that admits the connection, and the first try waits up to 5 seconds on a hub that does not answer.
  The envelope's topic stays the session's agent subject, as on the other path.
  With the setting empty the path is the listener's send route, `Envoy.send`, keyed by the nonce, and each send logs the stored event's id and the session.
  A success that names no event is a failed send, so its row stays and is sent again.
  A tick claims one due row at a time and moves its `send_after` on before it sends, so two brokers do not send one row together, and a broker that dies mid-send leaves the row due again.
  It claims only a row whose path this broker has a connection for, and leaves any other row as it is for a broker that has one.
  A stored wake's row is deleted; so is one the listener refused, any `4xx` but `401`, `403`, `408` and `429`, and one a minute short of the stream's duplicate window (`contracts.DeliveryDuplicateWindow`), past which a repeat could be stored twice.
  A `401` or `403` judges the broker's token and not the wake, so the row stays.
  After a `401` the broker drops its token, so the next wake reads the file again.
  A tick that sends nothing answers the failure of the last send, so the sweep's failure line is followed by its recovery line only once a wake is stored.
  A broker of a build before the table sends its own wakes at once and reads no row, so during a roll each request's wake is sent by the broker that ended it, or by a later one of the new build.

- Session replies: each relay frame's reply subject is the listener's reply inbox, then the session's id, then a random token (`bus.SessionReplySubject`, `crypto/rand.Text`), so no session can work out the token of a frame sent to another from its own. The relay moves a frame only on a reply whose subject names the session the frame was sent to: a reply that names another session, on the frame's token, moves nothing (`sessionRelays.onReply`). The first such reply is logged at WARN, then at most one each `relayRefusedReplyLogEvery`, each line counting in `held` the replies held back before it. The send route's connection probe and Dispatch's agent stream replay (`agentstream.NATS.Replay`), the other two requests a session answers, ask on such a subject too, each on a reply inbox of its own, so neither reaches the relay's reply handler.
- Session trust: a session the NATS auth service admits holds a grant of its own, `natsgrant.Session`, or `natsgrant.NativeSession` on the mail path `native`. It answers the viewers of its own session on the ACP relay (package `acprelay`, `envoy.acp.<session>.*`); only Dispatch's grant opens a viewer, and no machine's grant reaches those subjects. A holder of the shared session user (`core.SessionPermissions`, a `gcp:NatsHub`'s `sessionUser`) or of a host user (`core.HostPermissions`) can still read any session's relay subject and publish `done` to the reply subject a frame carries, which acknowledges that session's message away, since the relay reads the session the subject names and not who published the reply. That stays open while a hub renders either user.
- Each shared listener creates and reconciles `ENVOY_NOTIFICATIONS` and sets the replica count of its KV buckets (`ENVOY_NATS_REPLICAS`, read by `bus.ParseNATSReplicas`, which holds its default and bounds; more than one copy needs a clustered NATS).
  Its start uses `ENVOY_STREAM_MAX_BYTES` for the notification stream when set.
  It creates the stream at that count and limit, and the buckets it manages at that count, including `envoy_merge_state` on a listener with the GitHub route.
  A shared listener with `ENVOY_STREAMS_OPERATOR_MADE=1` makes, raises and reconciles none of them and runs no keeper.
  The operator's `envoy-infra buckets create` makes the buckets in `bus.CopiedBuckets`, with that count when `ENVOY_NATS_REPLICAS` is set for it or `--replicas` says so.
  A listener's start waits for missing required copied buckets, with `/healthz` answering 503 `waiting`.
  When a successful self-health rebuild leaves only missing required copied buckets, the monitor resets its terminal-repair count and keeps reporting those buckets.
  A restart cannot provision those buckets, so this state stays degraded without ending the listener.
  Three consecutive unrepaired terminal faults still terminate it for restart.
  A lost NATS connection is no such fault, however long it lasts: `nats.go` reconnects without a limit, `bus.Client` replaces a connection that was closed for good, and a restart would lose the reports that the listener keeps ("Kept reports", below).
  At each `defaultKeepInterval` (`internal/bus/keeper.go`) the keeper of any other shared listener restores the replica count, byte limit, discard policy and `envoy_stream_id` where needed, and raises the listener's own buckets to their replica count.
  The keeper never lowers the replica count or the byte limit.
  A concurrent start can write back earlier settings because JetStream's update has no compare-and-swap, so use the same values on each shared listener.
  Edge listeners and Dispatch do not create or reconcile the notification stream.
  Dispatch uses `ENVOY_NATS_REPLICAS` only for its webhook redelivery bucket and reads no `ENVOY_STREAM_MAX_BYTES`.
  A start that moves the role lanes off a stream an older listener created with them (`migrateRoleLanesOffStream`) lists the stream's consumers with a paginated request of this repository's own, `$JS.API.CONSUMER.NAMES` with its offset (`bus.StreamConsumerNamesSubject`), on the connection that ensures the stream, which at a start is the one the client is installing, before it is the client's, under the ensure's context and the client's request wait.
  nats.go's listing methods (`ConsumerNames` and the like) end their list at a page that fails, with nothing to say so; a coded, denied or unanswered page, and an answer that holds less than the page its count says it holds, returns its failure to the migration instead, which never reads a failed list as an empty one.
  The listener's and Dispatch's grants and that of the listener beside Dispatch hold the read of the names (`natsgrant.Listener`, `natsgrant.Dispatch`, `natsgrant.DispatchListener`); of the programs that start a stream, no other's grant does.
  The measurement grants (`natsgrant.Measure`, `natsgrant.JSRead`) and the operator hold's release hold it too, for reads of their own.
  Dispatch's grant reads no consumer but its own durables, its listener's and the ClickHouse durable's info.
  The listener beside `envoy-dispatch` shares that grant, or has one of its own that reads no consumer but its own durable, and owns the stream (`bus.ConnectOwningStream`), so a start of it that migrates a stream still carrying the role lanes lists the names and returns the refusal of the first other consumer's info to its caller, rather than taking the consumers it may not read for none.
- JetStream KV bucket `envoy_interests` for session subscriptions (a subscription too large for one NATS message: `internal/kvchunk`)
- JetStream KV bucket `envoy_sessions` for session host data, plus the `plugin` and `plugin_version` each registration names (the npm package the session registers through and that plugin's build; absent for a session whose plugin predates them).
  The operator's `envoy-infra buckets create` provisions it with the `MaxAge` `bus.SessionBucketMaxAge`; a bucket that exists keeps its own.
  At start, the listener applies `ENVOY_SESSION_MAX_AGE` to an existing bucket's `MaxAge`; unset, the listener leaves an existing bucket as it is.
  That age bounds how long a record survives, not how long a session is alive: liveness is computed from each record's `UpdatedAt` (see “Session state”), never from the presence of a key
- JetStream KV bucket `envoy_listener` with a 20m `MaxAge` for what a machine's listeners share: the delivery lease, its clean-hand-back and standby marks and the delivery ledger
- JetStream KV bucket `envoy_last_seen` lets shared listeners on any machine read a lapsed session's `last_seen`.
  Its `MaxAge` must cover that record's window, the session TTL and its last-seen retention (2h, never less than the TTL) past the last registration, plus the interest reaper's 15m: 4h15m at the default 2h TTL.
  The hub's deploy makes it; no listener makes it or changes its age, and a listener that opens a bucket keeping its records for less logs a WARN and goes on with it.
  A shared listener retries opening it on its main connection without holding back the lease or, after the first try (at most 6 s), readiness.
  Edge listeners and shared listeners that have not opened it keep last-seen times in their own processes, so until the bucket exists two pods can answer one session's `last_seen` differently.
- JetStream KV bucket `legion_agents`, no TTL and never deleted, for the Legion agent registry: one entry per Legion session the daemon ran, under `session.<id>`, the same entry under `role.<role_token>.<id>`, and, for an agent of an issue, under `issue.<ISSUE>.<id>`; a project controller's entry names no issue and has no issue key (`project.*` is the daemon's own and no listener read reaches it)
- Each listener serves `envoy_interests` and `envoy_sessions` from an in-memory copy its watcher keeps (`internal/kvwatch`), and the role claims of `envoy_roles` too.
  The role claim watcher also reads its bucket in full on a schedule (`kvwatch.WithScheduledRead`, `roleClaimRepairInterval` in `internal/store/role_claim_repair.go`), so a claim the copy lost is put back and one the bucket no longer holds is taken out.
  No act decides from that copy: each reads the role's claim record from the bucket when it acts.
- `envoy-listener raise-holder-epochs` is the listener binary's one command besides serving (`cmd/listener/raise_holder_epochs.go`), read off its first argument before the listener's configuration is loaded. With the listener's own NATS settings (`NATS_URLS`, `ENVOY_MACHINE_ID`, its credential and, at an edge, `ENVOY_EDGE_PROJECTS`) it opens `envoy_roles` alone, creating no bucket and no stream, and gives each standing role claim a holder epoch above the one it carries (in `grant_id`'s prefix when prefixed, else in `holder_epoch` paired with `holder_epoch_grant_id`, rising above any carried `holder_epoch`), each in one write conditional on the claim it read (`store.Registry.RaiseHolderEpochs`). It prints one line on standard output, `raised <n>; left <m> that a write changed first; left <k> unreadable; failed <f>`, names each raise that failed with its error on standard error, and exits 0 only when `m`, `k` and `f` are 0 and that line was written, else 1, and 2 for bad arguments. It runs while no listener serves the bucket: after a restore of the role bucket and before any listener starts on it, so no epoch answered before the restore is answered again. A second run raises again, which is safe.

## Listener API

The listener gates `/v1` on the NATS connection and cache startup, not on the durable consumer or the delivery lease.
But the start opens the lease's bucket first: with `ENVOY_STREAMS_OPERATOR_MADE=1`, a missing `envoy_listener` bucket keeps `/v1` shut until that bucket is made.
Until the `/v1` gate opens, `GET /v1/sessions` and `GET /v1/interests/` answer `503 refilling`, the role claim routes `503` with code `role_claim_not_written`, and every other `/v1` route answers `503 service starting` with code `service_starting`.
Once the cache warm-up wait ends, `/v1` can serve even if a cache is still loading; the two list reads keep answering `503 refilling` until their copy can serve.
Before first readiness, `/healthz` needs one usable read of both the interest and session copies.
The listener can receive agent messages before both copies are read.
A followed-topic message waits for both reads within limits: at most 128 such messages wait at one time (`undecidedWaitingMax`), and none waits past its last try.
The listener decides a message past either limit from the copies as they are, and can then wake nobody ([the limits](../cmd/listener/README.md#the-delivery-lease)).
Fresh naming also needs an admitted selection; fixed naming has no selection gate.
A pod with a lease must have held it or observed another holder's current unreleased record advance in revision.
No-lease and edge listeners have no lease-readiness condition.
Waiting for the durable's old subscription does not block first readiness.
Later losses are reported without repeating that first-readiness wait; a stopped cache watcher still answers `503 unhealthy`.
See [readiness](../cmd/listener/README.md#readiness-healthz) for the first-readiness conditions and later degraded answers.
See [listener startup](../cmd/listener/README.md#start-what-ends-it-and-what-it-waits-out) for which failures the process waits out.

With `ENVOY_DISPATCH_ENDPOINTS=on` (off by default), the listener beside Dispatch also answers five NATS request subjects, with the functions of the `/v1` routes: `interests_list`, `interests_unfollow`, `sends_resolve`, `sessions_successors` and `sessions_roles`.
Before it reads the session, `sends_resolve` refuses what `POST /v1/messages/send` refuses there, by the same functions (`sendProjectRefusal`, `taskSubagentRefusal`, `blankSenderRefusal`, `sendRefusal`).
That is a message in a project that is no key, one that names a project under another source than `dispatch`, one with a blank sender, one that is no valid send, one with a forged source or sender while the source check is on, one under another publisher's source, and one that leaves less than 8 KiB of the max payload free.
It answers `bad_request` with the route's words.
It also refuses each message from or to a task subagent's address, of which the route takes a plain message of an agent, and each message with a role mark, since a send for a role does not go through it.
Once it has judged the session's projects, `sends_resolve` asks the stream for the message under the send's id, as the route does for a keyed send (`storedRepeat`).
It answers a stored hand-off `handed_off`, and a stored copy with the state that the session has now, both with `stored: true`; beside such a copy it hands nothing off.
Where that look gets no answer, or the stored copy cannot be read, the answer is `unavailable` with the reason `failed`, and nobody is woken; where an earlier try of the same message is still in process, the reason is `maybe_stored`.
The route wakes a stopped session before its 503 for such a copy, since its callers may give up after it; Dispatch asks again, and the repeat wakes the session once the copy can be read.
Where the hand-off to the session's Legion daemon went out and the stream's answer did not come back, or the call failed after it could hand off, `sends_resolve` answers `unavailable` with the reason `maybe_stored`, as the route answers its code `maybe_stored`: the stream may hold the hand-off, so a caller that sends the message another way can show it twice.
A request with `read_only` never has that reason, since it hands nothing off.
A read of a stopped move answers `still_registered` where the route answers its 409 `still_registered`, and `not_found` where the route answers a 404.
A read of a session says `from_record` where the session has no registration and its known-session record answers for it, as the route does.
`sessions_roles` also lists, in `unregistered`, each session that runs with no registration, which has no presence record: `GET /v1/sessions` lists the same ones as `unresponsive`.
Where the bucket `envoy_known_sessions` is missing nobody knows these sessions, so `sessions_roles` answers `unavailable` with the reason `failed` and names the bucket, while `GET /v1/sessions` answers `200` without them.
Its pods share the queue group `envoy-dispatch-endpoints`, and `dispatch_endpoints` in `/healthz` says whether a pod serves them.
`envoy_dispatch_endpoint_requests_total` counts the requests by `endpoint` and `outcome`, and `envoy_dispatch_endpoint_duration_seconds` measures the time to each answer; `/metrics` serves both whatever the setting.
At a stop the pod ends its subscriptions first, and answers `busy` to a request that it can no longer serve.

A listener's caches follow their buckets through watchers (`internal/kvwatch`): the interest,
session and role claim buckets, and the CI bucket on a listener that mounts the GitHub webhook
route. A start reads each bucket in full, and so does a rewatch after a NATS reconnect or a
self-health rebuild (`kvwatch.Watcher.Rewatch`), which resumes from no revision: the copy keeps
every row while the new read runs, each delivered record replaces its row as it arrives, and only a
completed read removes the rows it did not find, so an incomplete read removes nothing and the
listener reads again itself. A completed read removes no row whose key the bucket held throughout
the read. Except for a key whose delivered record left no row (below), its copy holds each key that
the bucket held from the making of the read's consumer until the read completed. After its scan the
read waits for the newest record of its keys, as the stream's leader names it. A bucket keeps one
record a key, so a key written again before its earlier record was delivered shows only as a gap in
the delivered revisions. After a gap past its scan's end, or at its scan's end when that newest
record is older than the last one in the leader's stream state, or when that state came from another
server, the read lists the keys that the leader holds
(`bus.KeyValue.StoredKeys`). It then also waits until its consumer has delivered each one it had not
delivered yet, at any revision, or until that key has left the bucket. A list takes nothing off the
wait for the newest record, since an older record of a key pays for that key in the list. The read
waits for no key first written after its first list, so only a key that is replaced before each of
its deliveries can keep a read waiting, and `/healthz` reports a read that has waited too long
(below). A read is incomplete when the leader does not answer it, when its consumer delivers nothing
for the scan idle timeout while it waits for the newest record, or while the bucket still holds a
key it waits for, and when a read that lost the copy's revision fences had to list its keys. The
first read of a recreated bucket drops them, for itself and for each read whose watch had begun by
then, so an older record can remove a newer row, and the next read puts it back.
A key whose delivered record left no row can be missing from a completed read's copy when it is
written again and that record is replaced before its delivery. That is a key that was deleted when
the read's consumer was made, or after it, or one with a value that the cache refuses. Its next
record brings it, as in a copy that only follows its bucket. The leader's stream state is taken as
current. A server that is behind and wrongly calls itself the leader can end a read early.
A rewatch that cannot be created is logged at WARN. The role claim
watcher also reads its bucket in full one minute after each read that completed
(`kvwatch.WithScheduledRead`, `roleClaimRepairInterval` in `internal/store/role_claim_repair.go`),
by the same rules, and that read repairs both directions of its copy: it puts back a claim the
copy lost and takes out one the bucket no longer holds. Every completed read counts, the start's
and a rewatch's included, and the bound on the age of the last one is 2 minutes
(`store.RoleClaimRepairBound`, no setting). `/healthz` reports that read as `role_claim_repair`
(below), and `/metrics` as `envoy_role_claim_repair_completed_timestamp_seconds`,
`envoy_role_claim_repair_put_back` and `envoy_role_claim_repair_took_out`, with no sample before
the first read completes. The copy decides no act: the role lane, the kept lane's handover and
sweep, the renewal, the deregistration release and the controller notice lane each read the
role's claim record from the bucket. JetStream
delivers no event when the session bucket's `MaxAge` expires a key, so the session cache gives
each entry a deadline one `MaxAge` after its write, and a timer removes the entry at that
deadline while the copy follows its bucket. During recovery the cache retains rows until a read
completes; every row that read removes for lack of evidence reports a lapse too, without waiting
for its local deadline. That deadline bounds the cache, not a session's life: state is computed
from the record's `UpdatedAt`, and an entry the cache no longer holds is read through to the bucket,
where a record the bucket does not hold is `gone` and nothing else.
A list read answers `503` with `Retry-After: 5` and `{"error":"envoy: the agent list is refilling; try again in a moment","code":"refilling"}` while a copy it reads cannot be served, the sessions, the interests or, with `include=unresponsive`, the known sessions: before that copy's first complete read, and once it has not followed its bucket (a read under way, an ended watcher, a recreated bucket, a lost NATS connection) for longer than 2 minutes, or half the bucket's `MaxAge` when that is shorter. A list from such a copy could be missing a live agent that a caller would take for absent. With `include=unresponsive`, a registered session needs no known-session record, so a caller to whom every project is shown still gets it while that copy alone refills. Where the bucket of the known sessions is missing or was never opened, the list answers `200` without the sessions that only a record names. A caller from whom a project can be hidden gets the `503` for every such list, and one look at the copy decides it for the whole request, so no answer tells it of a session it may not see. A caller from the edge gets no unregistered session at any time, so its list is served. The `envoy_active_sessions` and `envoy_active_interests` gauges have no sample then; `0` is only ever a complete empty copy.
Every `/v1` request with a body must set `Content-Type: application/json` (parameters such as
`charset=utf-8` are accepted). The listener returns a JSON 415 error otherwise. Webhook routes
retain their signature and content handling. Every route that reads a body reads it to a limit,
and a longer body is a 413 (see “Request body limits” below).
A listener with no bearer configured serves `/v1` only to a `Host` that names it: loopback, or a
name in `ENVOY_ALLOWED_HOSTS` (port stripped, case folded, one trailing dot dropped). Any other
`Host` gets a JSON 421, so a DNS-rebinding page cannot reach the bearer-free API. A listener that
requires a bearer checks no `Host`.

During a registration, `/v1/sessions` can list a session with `topics: []` before its interest record reaches the serving pod's watch. The list joins the two local caches without a per-session read.

| Endpoint | Method | Description |
|----------|--------|-------------|
| `/v1/sessions` | GET | Lists the `live` sessions across all machines, and the `unresponsive` ones too when asked with `include=unresponsive` — joins `envoy_interests` (topics) with `envoy_sessions` (`dir`, `port`, self-subscribed delivery mode, `plugin`, `plugin_version`, `client_instance_id`), and reports as each session's `roles` those whose claims in `envoy_roles` name it, from the listener's watched view of that bucket, whatever role topics its record carries. An entry-backed row returns the session entry's stored `port`: this build writes 0 and refuses a registration naming a positive port, but a prior listener's stored nonzero port can remain until registration refresh. Each ordinary entry-backed row carries the session's `state` (`live` or `unresponsive`), its `last_seen`, computed from its registration's `UpdatedAt`, and `client_instance_id`, the client process that wrote that registration, left out where the entry carries none: `sessionInfoWith` builds the same ordinary live/unresponsive entry-backed shape for the list and `/v1/registry/{session_id}`. With `include=unresponsive` it also lists each session that has no entry within the gone horizon and that the session copy still knows of — a row the copy holds past the gone horizon, or one that left it while the registry still keeps its last-seen time, the session TTL and its last-seen retention past its last registration (`session.WithGone`) — or that `ids` names, that the known-session store holds a record of, and that the send route's rule reads running (`judgeSession`: a plugin of it answers the probe of its relay subject), as `/v1/registry/{session_id}` answers it: `state` `unresponsive`, the record's `title`, `capabilities` and `topics`, `last_seen` as the registry read's, and its claims' roles, with empty `machine_id`, `host` and `dir`, which the record holds none of, so a list filtered by directory lists no such session. Where the private-project rule can hide a session, the list reads its agent entry within a separate one-second bound before testing the record's title. Its relay probes run after that judgment and title filter, at most 128 at once (`listProbeConcurrency`), all within one probe's second from the first (`connectionProbeTimeout`), inside the list's 2 s bound and the 3.5 s budget, so the list answers well inside Dispatch's roster window, 2 s from before its request (`routeRosterTimeout`). A probe sent at the start of that second that met silence until its end leaves its session stopped and off the list. One sent later that the second cuts, and one that it leaves unsent, says nothing of its session, which is then listed `unresponsive` from its record, since nobody knows that it stopped. That takes more than 128 silent sessions, as an operator's tail on `notifications.>` makes every stopped one, and the list still answers whole. A probe that fails on its own, or that waits out a reconnect of the listener's connection until that second ends (`bus.ErrReconnecting`), answers the whole list `503` with `Retry-After: 1`, never a list short of a session that may run. A listener that restarted remembers no heartbeat, so a session whose entry left the bucket before the restart is not listed until it registers again, which a running plugin does within one heartbeat. An edge listener lists none. The list is not itself the liveness answer, and a row's absence is not death. A cache view, and a list cannot be made authoritative key by key, so a caller holding one session id asks `/v1/registry/{session_id}` instead. Answers the refilling 503 while either copy cannot be served. An entry-backed row's topics come from the listener's interest copy alone (`store.Registry.Cached`, `listedSessionInfo`), with no read of the bucket per row, which over a slow KV leader would hold the answer for seconds per row; a copy that can be served has completed a read of the whole bucket, so a session it holds no interest record for subscribed to nothing. Such a session is listed with `topics` as `[]`, never `null`, as `packages/contracts/fixtures/envoy-session-no-interests.json` states, and so is one whose record's topics are null and one whose id the interest bucket refuses as a key (an earlier listener's id past its get bound that `envoy_sessions` still lists, or one outside nats.go's key alphabet) that the copy holds no record for. The roles of every row are read in one pass (`store.Registry.RolesBySession` for the whole list, `store.Registry.RolesOf` for `ids`), and a claims view that is not complete is a read that did not answer: a 503 with `Retry-After: 1`, never a row with no roles. The claims view answers only while it is complete (`store.Registry.RolesHeldBy`): the role claim watcher's first scan delivered every claim; after a recreated bucket's reset it goes on answering the old bucket's claims for up to 2 minutes, and past that only once the refill's scan has. Otherwise it is `store.ErrRoleViewNotReady`, never a holder without its role. A scan kvwatch's own idle wait ended is read again 5 s later (`kvwatch.RereadDelay`) until one completes. The view can drift from the bucket while it follows it, so the role claim watcher reads the bucket whole again a minute after each read that completed: a role a row lacks, or still names after its claim moved, is right again once the next such read completes, and the list keeps answering from the view meanwhile, or answers the 503 once the view has not followed its bucket for 2 minutes. `ids=<id>,<id>` lists only the named sessions, looked up by key in the session copy (`session.SessionRegistry.ListByIDs`) rather than by a walk of every row, with the same rows, selector, filters, refusals and edge scope as the whole list; it is still a cache view. It takes at most 200 distinct ids (`listenerwire.MaxSessionQueryIDs`), blanks and repeats left out, and more are refused `400 {"error":"ids may name at most 200 sessions","expected":["ids"]}`; a request that sends the `ids` parameter more than once is refused `400` naming `ids`, so no id is dropped in silence; an id that names no listed session is left out, and naming none answers `[]`. Dispatch's subscriber routes read it with `ids=` and `include=unresponsive`, never the whole list, for the sessions their interest reads named, in groups of at most 200, and refuse an answer that names a session they did not ask for. `dir` and `title` keep a session whose directory or title holds the value, `machine` one whose `host` or `machine_id` is it, `subagents=false` leaves out a title ending `(@<name> subagent)`, `untitled=false` an empty title, and `exclude_ids` the sessions it names, with the bounds of `ids`. `ids` applies before the private-project hold, and `dir` and `title` once it has judged the session's own projects, before its roles and topics; `machine`, `subagents`, `untitled` and `exclude_ids` apply after the edge scope and the whole hold, which judges each row's scope, roles and topics, so what they keep tells nothing of a session the caller may not see (`sessionSelected`). On a listener that is neither an edge nor the one beside Dispatch, while it cannot read which projects are private, a request from any caller but Dispatch is answered `503` with `code` and `reason` both `private_projects_unknown`, `Retry-After: 1` and no rows once a row that `ids` keeps needs that list for its scope, or one that `dir` and `title` keep too needs it for its roles or topics, whatever `limit`, `machine`, `subagents`, `untitled` or `exclude_ids` it sends (`writePrivateHoldError`, `privateProjectsUnknownRefusal`). The handler reads its raw query with `listenerwire.ParseSessionsRawQuery`, pair by pair as `url.ParseQuery` does. It refuses with a 400 a query of more than 10,000 parameters. That number is Go's default bound for a query (`net/url`): the GODEBUG setting `urlmaxqueryparams` changes the bound `url.ParseQuery` keeps, but not the listener's, and past its bound `url.ParseQuery` reads no pair at all. Naming the key, it refuses with a 400 a repeated `limit`, `machine`, `subagents`, `untitled`, `ids` or `exclude_ids`, a `limit` outside 1 to 1000, an empty `machine` (`machine=`), a `subagents` or `untitled` other than `true` or `false`, and a `limit`, `machine`, `subagents`, `untitled` or `exclude_ids` whose escape does not decode or that an unescaped semicolon joins to another pair (`machine=a%3Bb` is read as `a;b`). A pair of any other key that does not decode is dropped, and a key it does not know is ignored. Without `limit` the answer is every matching row, from one read of the copy, so each session comes once. A row of a session with no entry goes through the same selectors: its record names no machine, so a `machine` leaves it out. `limit` (`listenerwire.MaxSessionPageLimit`) answers the first n matching rows in session-id order and `Envoy-Total`, how many rows the selectors and the caller's view kept, both counted once the rows of sessions with no entry are in. An answer holds the whole set when it has no `limit`, or when its `Envoy-Total` equals its row count; no answer continues another. |
| `/v1/interests/subscribe` | POST | Persist a session's subscribed topics; `self_subscribed: true` marks a session that holds its own NATS connection, one the listener relays its consumer to ("Session consumers" under "Runtime shape", above, states how a session's messages reach it). A registration whose `port` is above 0 is refused `400 {"error":"port is not supported: …","expected":["port"]}` before anything is stored: the listener delivers to no port. A stored record this build cannot decode (`store.ErrMalformedInterest`) is replaced, not merged, logged at WARN by the registry; the session's role claims are kept. A write route (see “Write route answers” below). A consumer call that meets a NATS reconnect, or whose request is lost with its NATS connection, answers `503` with `Retry-After: 1` and a body that opens `envoy: the message bus did not answer` and names `bus: NATS is reconnecting` or `bus: the request was lost with its NATS connection`, inside 3.5 s of the request's arrival (`sendRequestBudget`); the pass that meets it writes nothing, since its consumer call comes before its row. Each read of the connection's state made once the budget has ended can add up to 100 ms (`ConnLockWait`), and a send or subscribe that meets a handshake begun just after its read waits for that attempt. A client of this release retries it, holds it for two minutes from the first such answer, and then tells its session that the registration is not recorded for certain; a pi-envoy from 17.8.0, or a claude-envoy, of a release before this one tells it at once as a session with no durable consumer that receives nothing. A `notifications.` topic no stream subject captures yet, and that is no role lane, is stored like any other topic, the session's consumer filters on it, and `warnings` names it (`<topic> is registered, but no stream subject captures it yet, so nothing is delivered to <session> on it until one does; …`), the answer still 200: a subject a later build adds captures it from then on, and the consumer, which already filters on it, delivers what the stream stores on it. The listener names such a topic only on a read of the deployed stream's subjects made after a full registration (below) asked; a registration on the unchanged path makes no read, and names what its session's last full registration named while the subjects this listener holds judge the same topics. A topic this build stores is no such topic, also while the deployed stream does not capture it, as during a hub move's quiesce: the session's consumer filter drops no topic of its stored row for what the deployed stream captures, so a message stored on such a topic once the stream captures it again is delivered. A caller that publishes on such a topic is refused by name at `/v1/messages/publish` and told to publish to a `notifications.team.<name>` topic. A topic that reaches a private stream subject (`bus.privateStreamSubjects`, `internal/bus/stream.go`) that is not the session's own is not stored and is named in `warnings`. Two more kinds of topic are left out of the session's consumer filter, and so of the stored row: a topic that does not begin with the literal `notifications.` (the stream stores nothing outside it, and one with a wildcard first token, such as `*.team.foo`, would widen the filter through the reduction below), and a wildcard topic that fed a merge of the filter's reduction reaching another session's private subjects (the server takes no overlapping filters, so two wildcards that each pass the rule above alone, such as `notifications.envoy.exceptions.foo.*` and `notifications.envoy.exceptions.*.bar`, would reduce to `notifications.envoy.exceptions.>`). Each is named in `warnings` with the reason on every registration answered 200 and logged at WARN (`listener left a topic out of the session's consumer filter`, with the session and the topic) at most once per session and topic an hour, the stored row's own copy from an earlier build included, so no publish counts the session as a recipient for a topic its consumer never delivers; until that session's next registration, a publish counts no session as a recipient through such a topic of a row or a known-session record an earlier build stored, and the durable path skips such a session for a message it matches only through one, logging the same line (`from` `fanout`, with the subject) at most once per session and topic every ten minutes. When a session consumer loses coverage on a subject, the listener logs the affected filter patterns in `topics` with `from` set to `narrowing`. The listener compares the old and new filters without querying how many messages remain on those subjects. An update logs once the server applies it. A restart in fixed naming mode logs after the old consumer is deleted, even if its replacement fails. If the delete goes unanswered, the listener reads the consumer back within the restart budget, for at most two seconds. It logs if the consumer is gone, omits the warning if the consumer is still present, and logs with `delete_confirmed` set to `false` if the read also fails. A restart in fresh naming mode logs when the selection write for the replacement is acknowledged. If the write lands but its reply is lost, the replacement can become current without a warning. A widening that preserves coverage and a create without a prior consumer produce no narrowing warning. An optional `delivery` object (`consumer`, `epoch`, `resume`) asks for a session consumer, created or refiltered before the call answers. A registration of `@sjawhar/pi-envoy` 14.1.0 or later that asks for none is given one as if it had asked, with no `epoch` and no `resume`, since every such build reads its relay subject whether it asked or not ("Session consumers" under "Runtime shape", above). The answer's `delivery` says `consumer` (with the relay `subject` and `stream_id`), and a registration the listener can give no consumer is refused by name — `503 no_grant`, `consumer_limit` or `consumer_error`, `413 too_large` for a filter whose request is past the server's max payload, `409 not_requested` or `invalid_session_id` — with nothing written (`subscribeHandler` in `cmd/listener/api.go` decides before either write; the reasons are in `cmd/listener/session_delivery.go`). A registration takes one of two paths. A heartbeat whose topics, roles, consumer, directory, title and capabilities have not changed since the last full registration this listener keeps of the session, on the task that holds its machine's durable binding, with no repair owed since (`registrationCauses`, `cmd/listener/registration_memory.go`), takes the unchanged path (`registerUnchanged`, `cmd/listener/registration_path.go`): it writes only the session's entry, by one compare-and-swap at the revision of this listener's own last write of it (`session.SessionRegistry.PutAt`), and last its presence record, takes nothing from a read of the consumer or the stream, tells a resume point's gap from the stream's first sequence the listener holds ("Gap notices"), writes no interest row and no known-session record, renews the session's role claims as the full path does, logs its `listener subscribe` line at DEBUG, and is answered `200` once a read of the known-session bucket's leader finds the record still at the revision the admission read (`session.KnownSessions.LeaderHoldsAdmission`). A compare-and-swap another write beat, and a leader read that does not find the record at that revision, run the full path in the same request. Every other registration takes the full path, as each session's first does after the listener starts, and as a heartbeat that changes nothing does once the listener trusts the kept registration no more and the hub answers ("Session consumers" under "Runtime shape", above): it writes the entry and the interest row and sets the consumer, rewriting an unchanged row or record only once it is 5 or 10 minutes old (`store.InterestRefreshAge`, `session.KnownSessionRefreshAge`), and it is answered `200` only once the session's known-session record is written (`answerRegistration`, `cmd/listener/api.go`), the registration given a consumer it did not ask for included, with two exceptions below. Of the writes that the answer depends on, that one comes last. It is fenced on the registration's admission and has a bound of its own: one second from its start (`knownRecordWriteTimeout`), and never later than one second past the registration's budget. The session's presence record is written after it, on this path and on the unchanged one, and a presence write that fails changes no answer. A write that does not land in that bound is answered as the bus-unavailable `503` with `Retry-After: 1`, which every client retries, and so is any other write nothing answered, and a failed write whose leader read after it nothing answered, whatever the bucket's leader holds; nothing the registration stored is undone. A write the bucket refused while its leader holds no record of the session, or one naming no recorded principal, gets the store's own refusal (`413` or `400`), which the client does not retry. A write the bucket refused while its leader names another principal, and a write that a record written since the admission beat (`session.ErrPrincipalUnrecorded`), are answered `503` with `Retry-After: 1` naming it, and the client registers again. The first exception is a write the bucket refused while its leader holds the session's record naming this registration's principal (`session.ErrRecordStands`): that is a WARN beside the `200`, since the session stays recorded as the principal it registers as. The second is a listener whose known-session bucket is not open, which writes no record and still answers `200`. `envoy_listener_registrations_total{path="full"\|"unchanged"}` counts each registration by the path that wrote the session's entry, an unchanged heartbeat whose write or fence sends it on to the full path once on each series, and `envoy_listener_full_registration_writes_total{bucket}` each bucket write a full registration sends. A listener that repairs a session's consumer after deleting it writes the session's entry back unchanged (`session.SessionRegistry.RewriteUnchanged`, each compare-and-swap counted on `envoy_session_consumer_repair_rewrites_total`), and so does one whose fence of a consumer filter write ends unconfirmed, so the listener that answers the session, which may be another, loses its next compare-and-swap and registers the session in full. Optional `holder_epochs` maps role names to the holder epoch the registration states for each role whose claim it renews (`listenerwire.SubscribeRequest.HolderEpochs`, `store.Registry.RenewRoleClaims`): each named role is read from the role bucket stream's leader, and if its standing claim carries a later epoch than stated (before the write or on the leader re-read after a lost compare-and-swap), nothing is written for that role (no failure is recorded) and the `200` answer lists `{role, reason: "superseded"}` in `role_refusals` (`listenerwire.RoleEffectRefusal`, `listenerwire.RoleEffectSuperseded`), while the registration's other roles and topics proceed; a role not named in `holder_epochs`, or stated there as `0` or `null` (no holder epoch is `0`), gets today's renewal checks. The listener compares no stated epoch where it takes from the session a role that the registration's token may not hold, at the edge one outside the token's projects and on any other listener one of a private project the token does not name: it ends the session's own claim of that role, whichever process of the session holds it, at a registration it takes (`edgeTopicHold.releaseRefusedRoles`) and, off the edge, at one it refuses for a private project's topic (`dropRefusedStored`). A request that runs both paths judges each stated epoch once per claim: the full path's renewal answers the unchanged path's refusals again with no read of their claims, and weighs every other stated role against the stated epoch, except that it never refuses the claim the unchanged path's own write sent, told by its session, process, grant and epoch (`store.HolderStatement.JudgedBy`). So a claim the request itself adopted at a raised epoch refuses nothing the request stated, also where that write's answer was lost, a claim granted after it is refused as `superseded`, one granted to the same process included, and each refusal is logged once |
| `/v1/interests/unsubscribe` | POST | Remove persisted topics for a session and answer in `removed` every topic it named that the record no longer holds, with every other form of them the record held, and never a role lane topic the record kept, so a named topic the record never held is in it too; a consumer-delivery session's consumer stops filtering on them. A removal that takes the record's last topic leaves the session's record stored with `topics` as `[]` rather than deleting it: only the interest reaper deletes a session's record this build can decode, once the session is gone (`store.Registry.Reap`). A stored record this build cannot decode is left as it is (it routes none of its topics), logged at WARN. A session the bucket holds no record for has nothing removed, nothing is stored for it, and the route answers 200 with `removed` as `[]`. While a move that takes the session back from another path is open, a request that names a topic other than a role's is answered 503 `path_elsewhere` and removes nothing: the move brings back the topics that the session followed on that path, so the topic would come back. The request carries `client_instance_id`, the process handing the interests back, and that decides which role claims it frees: of the roles the topics name, only the claims naming that same process, so a second process that resumed this session's id frees none of the holder's. An absent process matches nothing: a release that states no process frees no claim, and a claim that names no process (one whose claimant stated none: an older client's, or a session pod's claim of its launch role) is freed by no release this route makes; the role claim reaper frees it. A role lane topic whose claim this release did not free stays in the record and is left out of `removed`, because one record serves every process running under one session id and that topic is the interest half of a claim that still stands, written there by the claim itself; no delivery rides on it, since a role lane never enters a session's consumer filter and a role message goes to its holder's agent subject with the holder read off the claim. Such a release — stating no process, not forcing, and naming that role's own lane topic — is a hand-back, and it marks the claim it could not free (`handed_back`), whether that claim names a process or none: no registration renews or adopts a marked claim, `GET /v1/roles/<role>` answers `handed_back` meanwhile, and the role claim reaper frees the role at its first pass past the live window, unless the holder, which reads a marked claim as a role it does not hold, claims it back at its next heartbeat. Before a release deletes a claim, a listener that is neither an edge nor a host's writes the role's takeover record (`recordFreedRoles`): where that record does not store, the role stays with its holder and the route answers `503` with `Retry-After: 1` and the code `bus_unanswered`, or `stream_full` for a full stream. A release that loses its conditional delete to a record written since reads the claim again, and one still naming that same session and that same process, and carrying the same `grant_id`, is its own holder's renewal, so the delete goes out again at the revision that renewal left, three deletes in all; a claim renewed under every one of them is left standing and fails the route naming the role, rather than reporting a release it did not make. A claim granted again since the release read the claim, to any process, the one the release states included, and in any millisecond, is no claim the release read, and it is left standing as the hand-back's mark leaves it. Optional `holder_epochs` maps role names to the holder epoch the request states for each role it releases or hands back (`listenerwire.UnsubscribeRequest.HolderEpochs`, `store.RoleReleaseAuthority.Stated`): each named role is read from the role bucket stream's leader (a deregistration that scans the bucket, since the role view cannot be served, reads the leader for a role that the session's record does not name only where its scan shows the claim as the session's own), and if its standing claim carries a later epoch than stated (before the write or on the leader re-read after a lost compare-and-swap), the claim is neither deleted nor marked handed back, its lane topic stays in the interest record and out of `removed` (a deregistration whose first read of the record holds such a lane removes the record's other topics, as the bucket's leader holds them, rather than emptying the record, and also keeps the lane of a role whose claim it did not read), and the `200` answer lists `{role, reason: "superseded"}` in `role_refusals` (`listenerwire.RoleEffectRefusal`, `listenerwire.RoleEffectSuperseded`), while the request's other roles and topics proceed; a role not named in `holder_epochs`, or stated there as `0` or `null` (no holder epoch is `0`), gets today's release and hand-back checks. At an edge listener for a role whose name works for no project of the request's token, and on any other listener for a role of a private project a broker token does not name, this route compares the stated epoch with a claim of the request's own session alone, whichever process holds it; with the role free, or claimed by another session, it gets today's checks with no stated epoch, so the answer never tells which of the two holds, or at which epoch. `/v1/interests/subscribe` renews no such role, whatever epoch it states. The store asks the request's rule (`requestRoleRule`, `store.RoleRule`) once for each stated role: a release where it weighs that role's claim, from the read it then acts on, and a renewal for each of its roles before it writes any claim. While the listener cannot read which projects are private, a broker token's request on either route that states an epoch for a role of a project the token does not name is answered `503` `private_projects_unknown` with `Retry-After: 1`. This route then releases nothing and removes no topic. On `/v1/interests/subscribe` that 503, as the route's other answers to that outage (with two exceptions, below) and to one of the repositories, renews the session's entry where the entry names the request's machine and projects, and with it each role claim the request's process already renews, so a long outage costs the session no role (`edgeTopicHold.renewThroughOutage`, `store.Registry.RenewRoleClaims`). It renews neither where it found a newer registration of the session while it narrowed the entry's projects to its token's. It weighs each role that the session's stored registration names and, of the roles that the request alone states, the first 64 by name that a claim can be read under, also while its own copies of the claims and the registrations are not complete: it then reads the registration at the stream's leader, in at most a quarter of the time that the request has left, so that a lost answer leaves the session's entry its renewal (`listenerDeps.registrationInOutage`). It records the outage for each of these roles first, and renews the roles of its own copies before the others. A role that it does not renew, for whatever reason, goes to no second process of the session at this listener while the record stands (`store.Registry.RecordRenewalFailures`). Since a request can state any name, the listener keeps 4,096 records at most of roles that requests alone state, and a further one replaces the oldest. It keeps none for a session id that no interest record can be read under, a too long one included. It compares a stated epoch first and renews no claim with a later one, takes over no claim that names no process (`store.HolderStatement.AdoptingNone`), and gives every such request one answer, whatever claim stands. Two other answers to that outage renew nothing. One is to a registration that the listener already refuses for a topic of a private project: the list becomes unreadable while it removes the session's stored topics of such projects (`dropRefusedStored`). The other is to a caller without the session's own broker token, the shared key included, whose request itself needs the list, for a topic or a holder epoch that it states, while the session's known-session record cannot be read either. That caller is refused 403 where the session's entry names a key. Else the listener cannot tell whether it may register the session, so it writes nothing, and it records the missed renewals unless its own copy of the entry refuses the caller. That check reads the session's record and then its entry, and each read takes at most a quarter of the time that the request has left when it starts (`outageReadShare`), so the session's own token still gets its renewals after a read that nobody answers. Where only a topic of the session's stored row needs the list and the store of known sessions is not open, such a caller has the entry renewed and the missed renewals recorded, as long as the entry names no project that the caller's credential does not. Where the list becomes unreadable while such a request runs, a stated role that needs it is not released when its claim is weighed, is renewed under the same comparison, and the request is answered the same `503`. A renewal that cannot judge one of its roles, and so ends in this `503`, takes over no claim that names no process, of any role. This route never forces a release; `DELETE /v1/interests/{session_id}` is the only caller that does. The consumer's filter update runs after the record is written. If it fails because NATS is reconnecting or the request was lost with its connection, the route answers `503` with `Retry-After: 1` and a body that opens `envoy: the message bus did not answer` and names `bus: NATS is reconnecting` or `bus: the request was lost with its NATS connection`, inside 3.5 s of the request's arrival (`sendRequestBudget`). Each read of the connection's state made once the budget has ended can add up to 100 ms (`ConnLockWait`), and a send or subscribe that meets a handshake begun just after its read waits for that attempt. On that 503 the record may already be written. envoy-client's retry removes the topics again and sets the filter; a retry after a first attempt that took the record's last topic finds the record with no topics and answers 200 with the topics it named in `removed` once its own filter update is answered. A caller whose retry finds the topics gone leaves the filter to the session's next registration. A write route |
| `/v1/interests/` | GET | List persisted interests in session ID order, including stopped sessions. Optional `subject` selects the rows with a topic that matches the subject (`store.Registry.ListMatching` finds the candidates in either name form) and narrows each row to the topics that match it (`store.MatchingTopics`: a form of the topic, from `contracts.TopicForms`, as a pattern against the subject as given under `routing.Match`), in their stored spelling and order, leaving out a row with none. That is the rule of live delivery, which looks up the published subject alone; Dispatch's subscriber routes and write recipients read the narrowed rows as the listener answers them, with no match of their own; `TestTheInterestsQueryForASubjectEqualsTheMatchOverAllInterests` holds the answer to that match over the whole list. An empty `subject` lists every row with all its topics. A caller from whom the private-project rule withholds any project reads each row's `updated_at` as 0, here and on `/v1/interests/{session_id}` (`privateHold.shownRow`). It answers the refilling 503 while the interest copy cannot be served. Edge listeners refuse every list form with 403. |
| `/v1/interests/{session_id}` | GET/DELETE | Get a session's persisted interests, or remove every one of them. A GET with a non-empty `subject` answers the row with only the topics that match that subject, by the list's rule, `[]` when none does, after the edge's scope of its topics. A GET reads a cache miss from the bucket within 3.5 s, and up to `ConnLockWait` (100 ms) later when a reconnect's handshake holds nats.go's connection lock: 404 only for a key the bucket does not hold, 413 or 400 for an id NATS will not take as a key, `500 {"error":"envoy: the interest record of session <id> is unreadable: <reason>"}` with no `Retry-After` for a record this build cannot decode (`store.ErrMalformedInterest`), 503 with `Retry-After: 1` for a read that did not answer; a session whose topics were all removed is a 200 whose `topics` is `[]`. A DELETE leaves the session's record stored with `topics` as `[]`, and deletes a record this build cannot decode, which names no machine an emptied record could keep; it forces the release of every role claim the session holds whichever process holds it, and it is the one caller that forces a release, because an operator clearing a session's interests states no process and a release naming none frees nothing a process the claim names holds. It names no role's lane topic either, so it is no hand-back and marks nothing. A DELETE answers 204. Before a release deletes a claim, a listener that is neither an edge nor a host's writes the role's takeover record (`recordFreedRoles`): where that record does not store, the role stays with its holder and the route answers `503` with `Retry-After: 1` and the code `bus_unanswered`, or `stream_full` for a full stream. Its consumer's filter update runs after the record is written. If it fails because NATS is reconnecting or the request was lost with its connection, the route answers `503` with `Retry-After: 1` and a body that opens `envoy: the message bus did not answer` and names `bus: NATS is reconnecting` or `bus: the request was lost with its NATS connection`, inside 3.5 s of the request's arrival (`sendRequestBudget`); the record's write stands all the same. Each read of the connection's state made once the budget has ended can add up to 100 ms (`ConnLockWait`), and a send or subscribe that meets a handshake begun just after its read waits for that attempt. It is a write route |
| `/v1/roles/set` | POST | Claim a role; the claim makes the session the holder, and the route also adds the role's topic to the session's interest row where one is stored: a session with no row gets none, since only a registration creates a row. The request carries `client_instance_id`, the process making the claim (the id every registration carries: one per Oh My Pi Envoy extension instance and one per Claude Code channel-server process, minted when that instance starts), and the claim record names it as the process holding the role. An explicit claim reads no holder: it writes with the revision of the claim record it read and, on a conflict, reads and writes again until its request's budget ends, so the last write wins; one that met a conflict at every try answers `503` with `Retry-After: 1` and writes nothing. Before each try whose read names another session it writes a takeover record (below); a try whose record did not store writes no claim and answers `503` with `Retry-After: 1`, and the Legion claim boot claims again. When nothing answered the record's write, that `503`'s body opens `envoy: the message bus did not answer`, as the claim's own write that the bus did not answer does. In each case the body says that the takeover record did not store, that the claim was not written and to claim again, and it names the role and no session, since it carries no `holder_epoch` (`takeoverRefusalText`); the listener's log line names both sessions and the record's failure. A claim of either kind that lands and names another session as `previous_session_id`, the session it replaces, writes that session's handover record (below) when the claim's credential, the claimant's last registration and that session's last registration name one principal, so that session's unread messages reach the claimant whether or not it still held the role; a handover record that did not store, and a rule the listener could not read (the known-session bucket's leader not answering, or the claimant's own registration not recorded with its principal yet), answer `503` with `Retry-After: 1`, the claim standing, and the client's next claim writes it. A claim that names a session the known-session bucket holds no record of, while the claim's credential names the principal the claimant last registered as, writes that session's handover record as pending and is answered `200` with a warning that the handover is pending: its passes copy nothing until a record of that session names the claimant's principal, the claimant is told once within the stream's duplicate window, with when the record ends, and each pass that finds that session's mail waiting, or whose check for it runs out of time, logs and counts it. Any other claim that does not name one principal, and every such claim through a listener whose known-session bucket is not open, stands, writes no handover record, and is answered `200` with a warning that no message of that session is handed over and why. Where the private rule hides that session from the caller, or cannot judge it, such a claim is told instead, in its warning and in a message that the claim sends, that the handover is pending, as one that names a session no store knows; its `503` for a message that did not store, or for a role too long for a handover record's subject, is that of a record that did not. A soft claim is granted when the role is unheld, when its holder is not `live` — `gone`, or `unresponsive` past the live window, which is how a relaunched Legion role recovers its own role — and when its holder is the session this one continues (`previous_session_id`) and that predecessor is this claimant's to take: the predecessor is not `live`, or its live entry carries the claimant's own `client_instance_id`, or either side carries no instance id. The last case is a client older than the field, and the listener logs that takeover with both session ids; the predecessor rule reads the claimant's instance from the request and falls back to its stored entry only where the request states none. A role already held under the claimant's **own** session id is decided on the standing claim and never on the session record, which names whichever process registered that id last: granted where that claim names this very process, granted where nobody has answered for the claim inside the listener's configured live window (`renewed_at`, which every registration of the holding process stamps) and this listener can vouch that the holder stopped, and otherwise refused the 409 naming that session, logged once with the holder's instance and the claimant's. The claim record reads the same whether its holder stopped registering or this listener failed to renew it, so that renewal arm refuses the claim, naming the state and claiming nothing rather than hand a live holder's role to a second process, in three states: while the role claim view cannot be served (`store.Registry.RoleViewErr`, the state a listener restart leaves until its first read of the bucket completes), while the copy's last whole read of the bucket is past its 2-minute bound or none has completed (`store.RoleClaimRepairReport.Err`), and while a renewal of that role for that holder failed inside the live window on this listener or on another pod of its machine (`store.Registry.RenewalFailedFor`, which reads the pod's own record, `store.Registry.RenewalFailedWithin`, and then the record the machine's pods share in `envoy_listener`: a claim read or write that did not answer or failed, a registration refused before its renewal ran, or a renewal that could not read whether the request may hold a role it states an epoch for, and so left a claim that names no process as it stood or refused that role's stated epoch). The first is the bus-unavailable 503 with `Retry-After: 1`, as is a read of the machine's shared record of failed renewals that does not answer, since a failure on another pod may stand. The other two are the grant guard's own: the bus answered every read they rest on, so they get the 409 a second process gets while the holder still answers for its claim, `{"error":"envoy: the role grant guard refused the claim because this listener cannot vouch that its holder stopped renewing it: <state>","holder":…,"role":…}` with the claimant's own session id as `holder` and no `Retry-After` (`grantGuardPrefix`, `writeGrantGuardRefusal`), logged once with the arm that refused as well. It is a 409 and not a 503 because a 503 says the claim wrote nothing and may be made again, which the Legion claim boot does after a growing wait (`packages/pi-shared/src/legion-claim-core.ts`), while this refusal names the session that holds the role: both harnesses wait out a 409 that names their own session, claude-envoy for at most the live window and 10 s. The record of failed renewals is kept by role and holder session, not by process: a renewal of that claim that writes clears it, but a failure another process of the same session recorded while the claim names a process that has stopped (a restarted process whose registration or claim read failed) is cleared by no renewal, and refuses until one live window after the last failure. A relaunched process's own registrations clear no failure recorded against the claim that names the process before it, and record none while their store calls answer and none of them is answered `503`, so that arm stops refusing the relaunched process one live window after the last failure, inside claude-envoy's wait unless one of this listener's store calls for that session fails again, or a registration of it is answered `503` again, more than about 10 s after the relaunched process's first claim. Each pod writes that record to the machine's shared record too, which every pod of the machine reads and the bucket keeps for 20 minutes past its last write; a listener without the delivery lease's bucket keeps it in its own memory alone, which a restart loses, so there the repair's bound and not the record is what bounds the harm. The arm that grants to the process the standing claim names is not gated: it rests on no renewal, and it is that holder re-claiming its own role after a listener restart. So a second process that resumed a live session's id cannot take the role that session holds, and reads `/v1/roles/{role}`'s `client_instance_id` to see which process does. A `live` holder refuses the claim atomically, a predecessor still live under another client instance among them, which gets the 409 any other live holder gets. The predecessor's entry is read from the `envoy_sessions` bucket itself, not from this listener's cache of it, and a predecessor read that did not answer is the bus-unavailable 503. The claimant's stored instance is the one in its record as the bucket stream's leader answers the read the claim's refresh of that record makes, where that record is the session's own registration, and a leader read that did not answer is the bus-unavailable 503; any other record there leaves it the entry the claimant's lookup found, the cached one where this listener's cache holds the session. A claim carrying `if_claim_revision` is conditional: it lands only while the role's claim record is still at that `envoy_roles` revision, the one `/v1/roles/{role}` reported as `claim_revision`, where `0` names a role with no claim record at all. Any other revision, a record where the claim names none, or none where it names one is `409 {error, role, holder, claim_revision}` carrying the revision the bucket does hold, and so is a claim that lost its conditional write to a claim that landed in between; no claim record is written, so the role keeps the holder the standing claim gave it. A hard claim with no `if_claim_revision` is weighed by the last-claim-wins rule alone, while a soft one with none carries a precondition the route supplies in the caller's place: the revision of the claim record the route decided on, `0` where no record stands, since the route decides on one read of that record and the write reads it again, and without the precondition two processes of one session id claiming one unheld role in the same moment were both granted it. A record replaced under such a claim is no answer for a caller that asked nothing about revisions: the route reads the claim again, decides the whole thing again on what the second read finds, and tries once more, a second mismatch answered with the same 409. A claim stating its own `if_claim_revision` is never decided again, that revision being the caller's own precondition. Every claim write reads the role's newest message from the role bucket stream's leader (`readRoleRecordFromLeader`) and writes a holder epoch in microseconds into `grant_id` as `<epoch>-<random id>`, raising it above the replaced claim or delete marker's `Envoy-Holder-Epoch` header only on a change of holder (another session, another process of the session, a claim that names no process or over one that names none, or over an epochless claim; a claim by the standing claim's holding process keeps its epoch). If the listener's clock has not passed the replaced record's epoch within the write's budget, the write fails with `store.ErrRoleEpochAheadOfClock` and the route answers `503` with `Retry-After: 1`, writing nothing. A claim that read no record at all writes only after the guard of a write that expects its subject empty (`bus.CreateIfAbsentKeepingRead`) reads the role's subject from the role bucket stream's leader. A claim record or a release's marker the guard finds there sends no write and is the claim's conflict, which the claim answers as it answers a conflict of its own write; a write the stream refuses while the guard's read after the refusal finds no claim record answers `503` with `Retry-After: 1`, the role not held by the claim (`bus.ErrWriteUnknown`); a subject the leader lists but whose last message it cannot read answers `503` with `Retry-After: 1`, writing nothing, and adds one to `envoy_unreadable_subject_total{stream="KV_envoy_roles",writer="role_claim"}`, a series the listener exports at 0 once it has opened the role bucket; and a guard whose four leader requests end before the stream's leader has answered each read it needs (`bus.ErrNoLeaderAnswer`) answers `503` with `Retry-After: 1`, writing nothing and counting nothing. Each of these three `503`s carries the code `role_claim_not_written` (`listenerwire.CodeRoleClaimNotWritten`), since no claim was written, so the client's next try needs no condition on the holder. A claim that wrote nothing because the role's topic was not written on the claimant's interest record, or that was refused and could not take that topic back, is answered with its own cause's status and code, and the text names the role and no session, since such an answer carries no `holder_epoch` (`store.ClaimantRowError`, `hideClaimant`); the listener's log line names the claimant and the whole failure. The `200` answer carries the granted claim's `holder_epoch` (`roleSetResponse`), and every `409` that names the standing holder carries that claim's `holder_epoch` (grant-guard, revision-mismatch and held-role refusals), omitting the key when the claim carries none or when no holder is named (such as an edge's `roleHeldElsewhere`). A write route |
| `/v1/registry/{session_id}` | GET | The authoritative answer for one session — reads through the cache to the session bucket, so a session the cache has not read yet is still found; the cache may still hold a registration another listener deregistered, and the response still applies the entry-and-probe judgment of this build. For an ordinary live/unresponsive entry-backed answer it returns the same body a `/v1/sessions` row carries, roles from the claims included, with the session's `state`, `last_seen` and `client_instance_id`, the client process that wrote the registration, left out where the entry carries none as `/v1/roles/{role}` leaves its own out. It takes the list's selector: a session whose state is `unresponsive` is a 200 asked with `include=unresponsive`, and without it the 404 below, which names that session's `state` and `last_seen` all the same, so a caller reads `state` rather than the status code to decide whether the session ended. `include=stopped`, which Dispatch's delivery sends beside `unresponsive`, answers an `unresponsive` session's entry the same 200, and a session with no entry within the gone horizon that the known-session store holds a record of a 200 built from that record (`listenerwire.StoppedSessionInfo`: `session_id`, `state`, `last_seen`, `title`, `capabilities` and `topics`, with no `port` and no `host`): `state` `unresponsive` where a plugin of the session answers the probe of its relay subject, and `stopped` where the probe meets silence or no responders. A probe that fails, a publish this listener's grant denies among them, is `503` with `Retry-After: 1`, never `stopped` and never the 404. Asked with `include=unresponsive` alone, such a session is that 200 with `state` `unresponsive` where its plugin answers, the 503 where its probe fails, and the 404 otherwise. An entry within the gone horizon is judged by its age alone, with no probe, and the edge listener and the private-project rule hide a session as they hide any other before any probe. A live session with no interest record is a 200 with `topics` as `[]`, as the list shows it, and so is one whose id only the interest bucket refuses as a key and that the listener's interest copy holds no record for, logged at WARN naming it: Dispatch's envoy client reads a 413 or 400 here as a session that cannot exist. It refuses with 413 or 400 for an id the session bucket will not take as a key, `404 {"error":"no live session <id>", "state":…, "last_seen":…}` for a key the bucket does not hold, which is `gone`, and for an `unresponsive` session the caller did not ask for, the unreadable-interest-record 500 `/v1/interests/{session_id}` gives, and 503 with `Retry-After: 1` for a read that did not answer, the session's, its interest record's or the claims view's, all within a 3.5 s budget. `view=registration` asks instead for the stored registration alone (`listenerwire.SessionRegistration`: `session_id`, `state`, `last_seen`, `updated_at`, `client_instance_id`), read from the session bucket's leader and never from this listener's cache, with no interest record and no role claims joined to it. Caller visibility still applies: an edge or private-project rule can hide an entry with `404`, and visibility that cannot be judged is a retryable `503`. No state filter applies to a visible entry: every one the bucket holds is a 200 carrying its record's own state, `gone` included, and a missing or hidden entry is a 404. It is what the Legion daemon's clean stop of a role whose process ended (a probe judged it gone, or the daemon's own stop ended it) reads before it deletes — the full answer's two extra reads are none of the stop's business, and either refusing would leave a dead session's claims standing to the gone horizon. `view=live-move-registration` is Dispatch-only (`403` for any other caller): it reads the registration from the session bucket's leader and requires it to be `live`, then reads the known-session record from its bucket's leader and requires a recorded nonempty principal. A missing or non-live registration, or absent principal evidence, is a `404`; a read that did not answer is a retryable `503`, while a read this listener's NATS grant denies is a `403`. Its `200` (`listenerwire.LiveMoveRegistration`) carries `session_id`, `registration_principal`, and `key_thumbprint` and `proof_hash` where recorded; after Dispatch is authorized the answer has `Cache-Control: no-store`. `view=stopped-move-owner` is also Dispatch-only: it reads the known-session record from its bucket's leader and requires a recorded principal with a nonempty whitespace-free kind and a nonblank name, then succeeds only if the session bucket's leader holds no registration key, even one whose age is `gone`. The `200` (`listenerwire.StoppedMoveOwner`, `Cache-Control: no-store`) carries `session_id` and either `person` for a `person:` principal, `non_person: true` for `service:`, or `unsupported: true` for any other well-formed kind, with no key thumbprint, proof hash or registration principal. Missing or malformed owner evidence is a `404`, and a present registration, live, unresponsive or gone but not yet removed, is `409 {"code":"still_registered"}` (`listenerwire.CodeStillRegistered`); a read that did not answer is a retryable `503`, while a read this listener's NATS grant denies is a `403`. `view=stopped-move-registration`, Dispatch-only too, answers `404` for a session with no stopped record and the same `409` for one that still has a registration. Dispatch's read-only resolve over NATS (`read_only` `stopped_move`) answers `not_found` for both, and Dispatch reads a move only over HTTP. Any other value of `view` is a 400 naming the selector |
| `/v1/sessions/{session_id}` | DELETE | Remove a session's registration; the session is `gone` from that moment, with no live window to wait out. A caller that must not remove a registration another process wrote names a condition, and the registration is removed only while the stored entry meets it, answered `200 {"deleted":true}` for one that is gone and `200 {"deleted":false,"reason":…}` for one that stayed. With `client_instance_id` it is removed only while it carries that id or carries none, so a departing client instance never removes the registration a later instance made under the same session id; with `if_not_registered_after` (unix milliseconds, and a value that is not a positive whole number of them is a 400) only while it was last written at or before that moment. The entry is kept when **either** condition refuses it (`session.DeleteConditions.keeps`), so naming both narrows what a delete takes and widens nothing. The Legion daemon's clean stop of a role's session, sent when its probe judged the role's process gone or when the daemon's own stop ended that process, names both at once (dispatch://INFRA-2064). Its moment is the one its own probe judged the process gone, or the one that stop returned, with nothing subtracted: on clocks that agree the listener pod that took that registration stamped the ended process's last heartbeat before that moment (with two pods it may be another pod than the one the stop reaches: `internal/session/registry.go`), so the moment deletes it, where a stop dated earlier would read the same heartbeat as a registration written since and refuse the stop that was owed. Its instance id, read from `/v1/registry/{session_id}?view=registration` a moment before, is what makes carrying that moment undated safe: where the read answered the dead process's own entry, a relaunch's registration is refused by its own identity whatever the clocks say, and where the read was answered after the relaunch had registered, the id names that successor and the moment keeps the registration instead. A write route |
| `/v1/sessions/{session_id}/successors` | GET | `{"session_id":…,"principal":…,"successors":[…]}`: the sessions that replaced that session, sorted and each once, `[]` when none (`handoverSuccessors`): each session the stream's handover records name as its successor (`bus.Client.HandoverSuccessors`), and each that replaced one of those in turn, however long the chain, since a message handed to a session replaced before it read it is handed on with its delivery unchanged. A session that gets its mail from the read service has its handover in the last entry of its list, not in a record, so for each session of the chain the listener also reads that entry, `notifications.envoy.list.<session>`, from the stream's leader. The handover counts where the read service would lead the mail on (`mailrules.FollowHandovers`): it leads nowhere where the next session's own handover is older, or where that session is back on the old path. The record of a session's moves counts before its list, since a session can be back on the old path before its list says so. For a caller from whom it may have to hide a session, one of an edge or one whose token does not name each private project, the listener reads no list: its own records decide what such a caller may see, and a list can name newer rights than they do. Successors are named only between sessions of one principal: where a session's list counts, the one that the rights in its last entry give, and else the one that the session last registered as, read from the known-session bucket's leader. So a session that got another principal since its claim is named no more, nor is any session only it leads to; a session with no list that counts, whose principal no registration of this build recorded or that the bucket holds no record of, has none, so a pending handover names no successor. `principal` is that principal, which each named session has too (in the form that names the credential's kind and scope, `internal/ciphertoken/principal.go`), shown only to the caller whose verified identity is the listener's `ENVOY_DISPATCH_PRINCIPAL`, and only beside a named session: every other caller (a session's broker token, the shared token, another identity, an open `/v1`, and every caller of a listener that sets no `ENVOY_DISPATCH_PRINCIPAL`) reads `""`, and so does an answer whose `successors` is empty. A listener whose known-session bucket is not open names none for a chain with a session whose principal only that bucket holds, `200` with `[]`, as it hands nothing over, until its store opens the bucket (a caller whom an edge's scope or the private rule holds gets `503` instead for a session that the listener cannot judge without that bucket); to Dispatch it adds `"read_pending":true`, which Dispatch answers 503 `ENVOY_UNAVAILABLE`, so the reply is tried again rather than refused. Dispatch accepts a successor's reply on a broker token only where the token acts for that principal. The records are those the claim route writes for a claim that names the session it replaces (see "Role delivery and exceptions" below), read by their subjects alone, one `STREAM.INFO` for each form a role takes in a subject; a finished record still names its successor while the stream keeps it. Dispatch reads it before a reply's transaction, so the session that replaced the one a `session:` attempt names may answer that attempt, a copy of which the listener handed it. A read of the stream or the bucket that did not answer within 3.5 s, the whole chain's included, is the bus-unavailable 503 with `Retry-After: 1`, never a list naming part of the chain. So is a list entry that does not decode, with the code `malformed_record`, and a session with a list whose record of moves cannot be read. A broker token is not narrowed to its own session here, as the registry read is not. An edge listener reads the shared listeners' records, which its grant's `STREAM.INFO` allows, and names a successor only where the token's projects show that session, confirmed by its stored record as a row of `/v1/sessions` is |
| `/v1/legion/agents/sessions/{session_id}` | GET/PUT | One Legion session's registry entry. GET adds `live` (the session's own state in the session registry, true only while it reads `live`; an `unresponsive` session reads false and has not ended, see “Session state”), `answering` (the flag the entry's project last stated in its answering record, `project.<legion_project>`, false while the project has stated none) and `replaced_by`/`replaced_at` (the next session of its role token and its role by `started_at`), all derived at the read, or answers `404 {"error":"unknown legion agent <id>"}`; PUT records the daemon's entry for the session, and a write moving a recorded session to another issue or role is a 409, concurrent writes included: a write claims `session.<id>` by compare-and-swap before it writes the index keys. A session's secrets-broker access token is refused the PUT with the 403 the project route below names, written out there, and a Legion daemon's own broker token an entry of another project than its own. All four registry routes answer 503 naming the missing grant on a listener whose NATS user lacks the `legion_agents` grant; every other route serves. A read or write the bucket did not answer is a 503 with `Retry-After: 1`. A record the bucket holds that does not decode (`legionagents.ErrMalformedRecord`: a session's entry, an index key's, or a project's answering record) is a 500 (`listenerwire.FaultStatus`) with no `Retry-After` and `code: "malformed_record"` (`listenerwire.CodeMalformedRecord`), `envoy: the legion agent registry holds a record it cannot decode: …` naming the session, the key or the project, since asking again reads the same record: on every read that meets it, but where the listener cannot tell that the caller may see the agent, whom it answers as with no agent, and on both entry PUTs, which read the session's stored entry before they write. The project PUT reads nothing first, so the next PUT of the project replaces an answering record that does not decode |
| `/v1/legion/agents/roles/{role_token}` | GET | `{"entries":[…],"answering":<bool>}`: a role token's sessions, newest first (the first is the current holder), `[]` when none, and `answering`, the flag the role token's own project last stated in its answering record (`project.<legion_project>`), false while the project has stated none, written out whether there are entries or not; an edge listener answers it only for a role whose issue is of one of its token's projects, and `false` for any other |
| `/v1/legion/agents` | GET/PUT | GET `?issue={KEY}`: an issue's sessions by role in workflow order, then newest first, `[]` when none. PUT: a batch of at most 256 entries and 4 MiB, the `/v1` body limit, every entry validated before the first write (400 naming the bad entry's index); a batch that fails after that names how many were written (`written`) with the failed entry's own status, a 503 to retry for a write the bucket did not answer, a 500 with no `Retry-After` and `code: "malformed_record"` for a session whose stored entry does not decode; a session's secrets-broker access token is refused the PUT with the 403 the project route below names, before its body is read, and a Legion daemon's own broker token a batch holding an entry of another project than its own, before any is written. Every read comes from the bucket itself, never a cache |
| `/v1/legion/projects/{legion_project}` | PUT | A Legion project's answering record, `{"answering":<bool>,"updated_at":"<RFC 3339 UTC>"}`, stored as `project.<legion_project>` in the `legion_agents` bucket and answered as stored. While the flag the record last stated is true, whatever the record's age, the listener hands the messages of the project's stopped agents to `notifications.legion.<legion_project>.agents.<session>` (`handOffToLegion`). Each Legion daemon with an `envoy_url` writes the record at boot and every minute, and the record says it does not answer, as no daemon runs an answer loop, so the listener hands nothing off. A session's secrets-broker access token is refused `403 {"error":"this access token acts as session <id>, and a secrets-broker access token may not write the Legion agent registry"}`, as on the two PUTs above. A Legion daemon's own broker token (`daemonCaller`: the session `legion-daemon:<P>`, the one project P and the broker's Legion status), which a daemon with no `envoy_token_file` presents, writes the entries and the answering record of P's Legion project token (`legionclaim.ProjectToken`, P lower-cased with every character but a letter or a digit dropped) alone, and any other project's is refused `403 {"error":"this access token is the Legion daemon of project <p>, and may not write the Legion agent registry of project <q>"}`. A credential that names no session, such as the shared token or an identity token, is refused `403` with `ENVOY_LEGION_KEY_POLICY=enforce`, here and on the two PUTs above, and is not refused with `observe`. A path that is no Legion project token, a body without `answering` and an `updated_at` that is no RFC 3339 UTC time are a 400, a method other than PUT a 405, and no refusal writes anything |
| `/v1/messages/send` | POST | Send a direct agent-to-agent message. The listener reads the session store, then the known-session store (sessions whose known-session record still lives: a reader ages a record by its `last_seen` and answers none 30 days past it; a registration sets `last_seen`, and every other write, the sweep's daily touch of each session of the listener's machine that is not gone among them, moves it only where the record is not yet 30 days old and its scope covers the registration it writes for, and an interest change only where that scope is also recorded, so an interest change's removal of a topic where no recorded scope covers, or from a record past its 30 days, leaves the record's age as it was). `200` with `state` `connected`, `no_receiver` or `stopped`, or with an empty `state` and `recipient_state` `unresponsive` for a target whose entry stands and whose probe met no responders, stores the message. `409 {"error":"the session is stopped"}` refuses a target that is not connected now when the request sets `connected_only`: a stopped one, with no entry within the gone horizon whose probe met silence or no responders, and one whose entry stands and whose probe met no responders, which the answer without the flag names `unresponsive`. A failed store read, a failed probe of a session with no entry within the gone horizon, or an unacknowledged publish returns `503` with `Retry-After: 1` (see “Send and publish answers”). The source `dispatch`, which every Dispatch send carries, is taken only from the principal `ENVOY_DISPATCH_PRINCIPAL` names, as `apiAuth` verified it, and refused `403` naming `source` from every other caller and from every caller of a listener that names no principal (`dispatchFieldRefusal`); the sources `github`, `legion-daemon` and `program` are refused `400` naming `source` from every caller (`publisherSourceRefusal`). Each is refused once the envelope is built, so the `listener send` line records the refused source, and before the sender limit or any read: nothing is stored and no wake is reported. An edge listener's sender rule (`403` `sender_not_session`) and a role mark's refusal answer first. So a Dispatch whose own listener names no `ENVOY_DISPATCH_PRINCIPAL`, or that presents no identity of its own (`ENVOY_ACCOUNT_TOKEN_FILE` or `ENVOY_ACCOUNT_GOOGLE_AUDIENCE`), sends no direct message through this route. A message to a session that no store of the listener knows does not take this route: Dispatch publishes it on the session's subject itself (`QueueForUnknownSession`), and it still goes where Dispatch has NATS, but not one that asks for a running session (`connected_only`), which fails. The start log's `listener role marks:` line names whose sends may carry the source `dispatch` and a role mark: that principal alone, or no caller while it is unset. Only `ENVOY_DISPATCH_PRINCIPAL` may send the optional `role` field, and so `keep_for` on a send, which needs a role mark: a Legion daemon's own broker token that sends `keep_for` with no `role` is refused `400` naming `keep_for`; one whose `role` is another project's, or whose keep time is past the hour, is refused naming `keep_for` (`403`, `400`), since the keep time is read first; and one within both is refused `403` naming `role`. Other callers get `403` naming the field. If the role moves before the send, the listener can keep the message for its new live holder (`202` with `kept` and `kept_until`). With `keep_for`, a target that still holds the role but is not live counts as no live holder. With no live holder, it may hand the send to the Legion daemon and return `200` with its `recipient`, without reporting a wake. Otherwise it keeps a copy (`202`) only when the send names a `source_session` or asks for a keep time (`keep_for`). A send with neither returns `404 role_not_kept` and raises the role's wake. The corresponding publish refusal has no code. Dispatch leaves a refused message or comment mention pending and retries the same attempt. If the listener still refuses after the hour, Dispatch records the attempt as failed with the listener's reason. |
| `/v1/messages/publish` | POST | Publish an event. Required `message` becomes the human `payload_summary`; optional `payload` is distinct machine data in `payload`. A body whose `source` is `dispatch`, `github`, `legion-daemon` or `program` is refused `400` naming `source`, on every topic (`publisherSourceRefusal`), since a session reads a message under one of them as that publisher's own; nothing is published, kept or woken. Of the refusals of the topic, only those of a field that needs a role topic (`keep_for`, `connected_only`, `dispatch_post`) answer first. It takes source `dispatch` on two publishes alone, each from the principal `ENVOY_DISPATCH_PRINCIPAL` names alone: Dispatch's delivery of a post (`dispatch_post`, `refuseDispatchPost`), and a role publish that asks for a keep time (`keep_for`, `parseKeepFor`). An edge listener's sender rule (`403` `sender_not_session`) answers first. A topic the stream captures is answered once JetStream stored it, bounded to five seconds; `notifications.team.<name>` is such a topic, and each session that follows it reads the stored copy from its own consumer. That answer carries `recipients`, the sessions other than the sender whose interest row follows the topic, or, for a session with no interest row or one that names no topic, whose known-session record does, through a topic the filter built from its stored row holds ("Session consumers" above), and `recipients_connected`, how many of those are live; a topic no session follows that way answers `recipients` 0, and a publish taken over core NATS, which happens only where the request's read of the stream's subjects, the read that refuses an uncaptured topic, could not be made, leaves both counts out, since whether the stream stores it is unknown: absent counts mean the listener does not know them. Counting a controller notice lane reads that role's claim record from the role bucket stream's leader, within 500 ms, and a read that did not answer leaves both counts out. A publish under a Legion daemon's own secrets-broker token (`daemonCaller`) carries neither count, and the listener makes no count for it, since the daemon reads only the holder of its answer; a publish under the shared bearer is counted, since no rule there tells the daemon from the callers whose answers a session may show. The interest index answers the count's match for every machine in one walk (`store.Registry.MatchAllMachines`), so the count's work follows the topic's followers and does not grow with the number of machines (`recipientCounts`). A role topic is forwarded to its live holder's agent subject and answered once the stream stored that forward, or after four seconds with a 504, or with a 503 `maybe_stored` where the stream may hold the forward (see "Role delivery and exceptions"). Any other `notifications.` topic that neither the deployed stream nor this build captures is refused `400` by name, since no session would receive it. A topic this build stores that the deployed stream does not capture, as during a hub move's quiesce, is sent nowhere and answered the 503 below that says the message was not sent, with `Retry-After: 1` (`bus.ErrSubjectNotDeployed`), once a read of the stream's subjects made for the request confirms the stream does not capture it: the caller may send it again later. A topic under `notifications.dispatch.` or `notifications.github.` is refused `400` with an error that names the lane, under any other source, and nothing is published; an edge listener refuses every topic but its projects' role subjects before that, with `403` `topic_not_published` (`edgePublishRefusal`), so a session at the edge gets that answer for these lanes: Dispatch and the listener that receives GitHub's webhook publish those lanes straight to NATS, and no grant refuses a caller of this route on the listener whose own user holds the lane. An agent topic (`notifications.agent.`) is refused `400` too, since a direct message goes through `/v1/messages/send`; so is a topic with a part between two dots that is empty or holds a `*`, a `>`, white space or a control character (`native.RefusedSubjectPart`), with an error that names the part, since no later service writes a copy that names such a topic; so is every Legion wake subject, `notifications.legion.wake` and `notifications.legion.<token>.wake` for any one token, a wildcard included, in each of its forms (`contracts.TopicForms`, `bus.IsLegionWakeSubject`), with an error naming the subject, since only the listener publishes a wake ("Wake subjects" below), and the edge's `403` answers it first; and so are every topic under `notifications.envoy.`, where Envoy's own programs write (`listenerLanePrefix`), the topics kept for programs (`notifications.team.program.`, `native.ProgramTopicPrefix`) and each project's agent input (`notifications.legion.<token>.input.` in every version, a wildcard for the token included, `native.ParseAgentInputSubject`), each whatever the deployed stream captures, so no caller stores a lane message under an id of its choosing. A publish of a captured topic the bus did not serve, and a role-holder read at a role send's first resolution that did not answer, are both the 503 below rather than a 500. |
| `/v1/github/checks/wait` | GET | Returns check settlement JSON for `repo`, pull request number `pr` and full head `sha` from retained or live events. The listener checks the caller's authorization again and then reads the current CI record before it returns a settlement. It waits for newer work to settle and returns `503` with code `check_wait_unavailable` if it cannot set its write deadline, cannot check the caller's authorization, cannot establish the current attempt, including when the head also has a record under another spelling of the repository name, or cannot make, read or keep its check subscription; a wait that the listener's stop ends returns `503` with code `listener_stopping`. Before it makes its consumer, the listener refuses a wait past 125 open waits of one caller (a broker token's person or service, an identity token's principal counting as that service) with `429` and code `check_waits_caller_full`, and a wait past its own 500 with `503` and code `check_waits_full`, each with `Retry-After: 10`, which `legion gh wait-ci` waits out before it asks again (`ci_wait_limit.go` derives both limits from the stream's consumer cap). A wait gives its place back when it ends, after it deletes its consumer, also when its client goes away; one whose consumer the listener could not delete keeps its place until the listener, asking every 10 seconds, deletes the consumer or reads that the server has removed it, and one whose create got no answer, or a server error answer such as no meta leader, keeps it so for at least a minute after the create, since the create can still make the consumer; a create that NATS denied, that was never sent, or that the stream's consumer cap refused gives the place back at once, and one that the server refused otherwise gives it back once a delete succeeds or finds nothing. A wait that sends a request body is refused `400` before it takes a place, since the server would not notice its client go away. Each check keeps its newest run. A response that combines evidence has `merged: true` and puts the selected base event's `generation` and `snapshot` under `base_settlement`. It leaves out `check_run_details`, `run_counts` and `superseded_run_ids`, which describe the runs of one settlement alone, so its run-level result is unknown. The wait ends by `timeout` or an earlier `deadline` in RFC 3339. |
| `/healthz` | GET | Readiness is independent of durable ownership. Required copied buckets missing at startup give `503 waiting`; other first-readiness conditions give `503 starting`, or `503 not_ready` for an unadmitted fresh selection unless its read failed. The interest and session copies must each complete one usable read. Fresh naming must admit one selection; fixed naming has no selection gate. A lease-backed pod must hold once or observe another holder's current unreleased record advance in revision; no-lease and edge listeners have no lease-readiness condition. Waiting for the durable's old subscription does not block first readiness. Later losses are reported without closing first readiness again; a stopped cache watcher still answers `503 unhealthy`. Ready pods answer `200` with `role` `active` or `standby`, and dependencies that cannot serve give `503`. An active durable must be push-bound on its expected subject; an unbound read is confirmed after 250 ms. Bus checks share 3 s inside the 5 s answer deadline. The role lane's `CoreSubOK` can still wait on its connection's handshake. A reconnect-hook rebuild stalled for a minute gives `200 degraded` and the reconnect-hooks-stalled alarm rather than a restart. Every healthy answer, and degraded answers retaining its fields, include `role_claim_repair`: `completed_at` (RFC 3339 UTC), `age_seconds` (both null before the first whole read), `bound_seconds` (120), `put_back` and `took_out`. A read older than that bound is degraded, never 503, while `/v1/sessions` can still serve its copy. A missing copied bucket gives `200 degraded` with `status`, `error` and `missing_buckets` only after other failing checks pass; the listener creates no copied bucket and serves routes that need none. Missing `envoy_known_sessions` holds no start. See [readiness](../cmd/listener/README.md#readiness-healthz) and “Webhook and health check bounds” below. |

A named unsubscribe removes both forms of a single-role lane only when they name the same full claim key, so `PUB.lead`, `PRIV.lead` and bare `lead` remain separate interests while other topics keep their legacy-twin identity.
Named release and hand-back judge each full claim key once and use that result for every duplicate or accepted alias.
During a private-project-list outage, fallback deregistration gives the same answer and makes the same earlier authorized releases whether a stated hidden role is absent or held by another session.

An explicit `ids` list with `include=unresponsive` refuses an unrecorded candidate while the private-project list is unavailable, just as it refuses a hidden recorded candidate.
It excludes standing entries before that check, so a title filter that omits an authorized standing entry still answers an empty list.
The implicit gone-session scan and unrestricted callers keep their existing behavior.

The publish route refuses `dedupe_key` values beginning with `agent.takeover.` with `400` naming `dedupe_key`, except in a message that the role service hands over from Dispatch: a take-over gives such a key to an event of Dispatch's, and Dispatch sends that event again under it.
The send route refuses the target session `takeover`, including surrounding whitespace, with `400` naming `target_session`.
Those forms belong to the listener's takeover copies.
The send route also refuses `400` a `target_session` that is no session id, one that holds a dot, a `*`, a `>`, whitespace or a control character, since a role send that is kept names that session's own subject as its origin.

The send route takes the optional `project`, the key of the project that a message's event belongs to or `_` for none, from Dispatch's principal alone and for the source `dispatch` alone.
It refuses `400` naming `project` any other caller, any other source, and a value that is neither `_` nor a project key (`projectRefusal`, `cmd/listener/session_copy.go`).
With `project`, the copy is stored on Dispatch's form for the session, `notifications.dispatch.agent.<project>.<session>`, and its envelope names the topic `notifications.agent.<project>.<session>`.
Without it, the copy is stored on the session's three-token agent subject, which its envelope names too (`placeSessionCopy`).
Either way the message id and the dedupe key are those of the three-token agent subject, so a send repeated on another subject is a duplicate.
A role send that is kept names, as its origin, the subject that the copy would have been stored on.
A session id that Dispatch's form cannot name (`native.ValidNativeSessionID`) keeps its copy on the agent subject, with one WARN line that names the session and the event.
When the send stores a copy for its target session on Dispatch's lane, a listener whose NATS user may not publish that lane answers the `publish_denied` row of “Send and publish answers” and stores no copy on an agent subject instead.
A role send whose target no longer holds the role is still kept on the role's kept lane or handed off to its daemon, also by such a listener.

On `/v1/interests/subscribe`, a session's list under `notifications.envoy.list.` and the record of a refused message under `notifications.envoy.deadletter.` are private from that session too, since only services read them.

`ENVOY_LEGION_KEY_POLICY` decides a publish whose `dedupe_key` begins `legion-`, the Legion daemon's key family (`contracts.IsLegionDaemonKey`), and, with `enforce`, each PUT on `/v1/legion/`.
Its decision allows such a request only when the request's broker token proves the daemon (`daemonCaller`: broker Legion status, one named project and that project's daemon session); every other credential, the shared bearer and no identity included, is refused.
`observe`, the mode when the variable is empty or unset, publishes as before and writes the decision on the request's `listener publish` record line as `legion_key_policy` and `legion_key_verdict` (`allow` or `refuse`).
`enforce` answers a refused PUT `403` before it writes anything, or `401` where the listener asks for a credential and gets none, and a refused publish `403` with the retryable `APIError` naming `dedupe_key`, which the daemon's outbox retries under the same key, before any envelope, cache entry or frame exists.
Any other value stops the listener at startup.
Of a publish, the check reads only `dedupe_key`: one by `idempotency_key` is stored under `publish.<key>` and is never in the family.
Enable enforcement only after accepted publishes from every deployed daemon's actual credential path record `allow`.
Bind each observation to the running listener's build and configuration revision through the workload inventory.
Inventory every listener that writes the stream, including listeners with shared credentials or no identity.
Observation alone closes no suppression path: every writer must enforce, and ids already stored by permissive writers can suppress publishes until a bound after the last such writer leaves.
The bound is the longest role keep of any listener build that ran after that departure, plus the largest age limit and the largest duplicate window the stream held after it, plus one hour: 148 hours at this build.
A role copy such a listener kept can be drained, and a forward it stored can be delivered, after it leaves; the drain's forward of a `legion-outbox:` copy, and each such forward's hand-off and wake, take the daemon's ids for one more duplicate window.
A permissive writer that returns restarts that bound at its later departure.

Every listener but an edge one and the one beside Dispatch holds requests to the private projects their broker token names on `/v1/roles/set`, `/v1/roles/set-if-holder`, `/v1/roles/{role}`, `/v1/messages/publish`, `/v1/interests/subscribe`, `/v1/interests/unsubscribe`, `/v1/sessions`, `/v1/sessions/{session_id}`, `/v1/sessions/{session_id}/successors`, `/v1/registry/{session_id}` (stopped sessions included), `/v1/interests/`, `/v1/interests/{session_id}`, `/v1/legion/agents`, `/v1/legion/agents/sessions/{session_id}`, `/v1/legion/agents/roles/{role_token}` and `/v1/messages/send` (stopped sessions and the Legion hand-off included).
Callers with no broker token of their own, including the listener's shared bearer, name no private project.
Dispatch's verified `ENVOY_DISPATCH_PRINCIPAL` keeps access for its lists, claims and sends.
Wildcard interests stay accepted, one for the records of every project such as `notifications.dispatch.record.>` among them; an explicit private-project topic still requires that project.
The relay judges each outgoing frame against `envoy_private_projects` and the session's replicated registration entry, including the envelope on its own agent subject.
For mail alone, a session registered with a broker token has a known scope only while its project check counts, and `packages/envoy/ARCHITECTURE.md`, "Invariants", says how long that is.
Without such a check its private messages wait unacknowledged, while messages known to be public continue.
A session registered without a broker token has a known empty scope, so its private messages are dropped; one whose scope nothing recorded, such as a session registered without a token while the listener could not read its known-session record, has an unknown one, and they wait.
Cipher supplies the oldest original Dispatch asking time among all of the token's issued projects, refused ones included; cached answers, heartbeats and role renewals do not advance it.
The entry keeps the projects the token names and, in `refused_projects`, those among them that Dispatch refused at that check: their messages are dropped while the check counts, and later ones wait for the next check.
More than 1,024 waiting messages fill that window and hold all later mail until registration supplies a fresh check or the entry expires.
A message that the relay would drop for its private project (`private_project_not_named`) is given back unacknowledged with the relay's give-back delay instead where it is on a role that the session still holds and whose own project is private and not one whose messages the session receives (`sessionRelays.judgeCheckedFrame`): the session's next registration releases that role (`edgeTopicHold.releaseRefusedRoles`), and the relay then copies the message to the role's kept lane for its next holder (`takeOverCheckedFrame`).
A private project's message on a role that the session may keep is dropped once, as any other.
Whether a list, a send or a role check shows a session goes by the projects that session's token named, refused ones included, and its caller is judged by the projects Dispatch still allows the caller's token; neither reads a check time.
An unbound caller cannot refresh a hidden role claimant; a successful claim's answer omits private topics the caller cannot name and topics it cannot judge.
Registration continuity is checked before a refused private-topic registration changes stored topics, roles, consumer filters or recorded scope.
A registration without a broker token over a known-session record that names a private project is answered 403 and changes nothing, whether or not it names a topic (`unboundRecordAuthority`).
While the known-session store is unavailable, a registration that would remove stored private scope is answered 503 with `Retry-After: 1`, and so is one with a broker token that the session's own entry does not name; other registrations keep the store warning.
That refusal writes nothing to the session's entry, so it ends when the store opens or, where the store never does, the session bucket's TTL (default two hours) after the entry's `updated_at`, which a repair of the session's consumer does not move either; the session is then admitted with the warning, as a new one is.
While the store is unavailable, a registration whose token states a move of the session needs the session's entry to name its key, not only its person: without that it is answered 503 `known_record_unreadable` and changes nothing (`errMoveUnjudged`, `cmd/listener/mail_authorization.go`).
A registration with a broker token that is refused for a topic is answered 403 there too, and changes nothing; where the session's entry does not name its caller, the answer is that 503, whatever the topic.
Unsubscribe and session or interest deletion treat a hidden session as unknown and leave it unchanged.
A broker caller's own-session mutations require registration continuity; the shared bearer keeps administration of visible sessions.
An unavailable optional known-session bucket permits own-session claims, unsubscribe and deletion as registration does, with the existing warning and no handover.
A claim that would remove stored private scope, or whose scope loss cannot be judged, still answers 503, claims no role and keeps the stored projects; a late refusal retains the refresh's registration time and machine.
A present unreadable record answers 503 and a mismatched key or person answers 403.
A public send or publish names a hidden source with its session id alone, including a stored duplicate, and returns no older text on that source's authority alone.
The listener beside Dispatch (`ENVOY_NO_SESSION_CONSUMER_GRANT`) relays no session, and reads no list where it connects as a static NATS user.
Its start refuses broker authentication beside the setting, and its lists, role and session reads, claims, publishes and sends require Dispatch's verified identity.
An edge listener ends a socket when its next token check returns a different effective list.
During a Dispatch outage its existing token path can retain access for up to 25 minutes; no edge listener is deployed, and its freshness rule must be repaired before deployment.
"Registration refusals", below, gives each refusal of a registration, and the [invariants](../ARCHITECTURE.md#invariants) say what a listener does while it cannot read that bucket.
Where a claim leaves the holder's entry without the project of a private role, the messages kept for the role wait until the entry names the project.
The relay gives back each message on that role that goes straight to the holder, until the entry names the project or the holder's next registration releases the role and the message is copied to the role's kept lane.
An edge listener's relay acknowledges such a message undelivered instead, for a role of any project that the entry does not name.
Where an edge listener cannot narrow the entry for a registration, it narrows its own admission whatever revision that carries, and the session's frames wait until its next registration or role claim.

### Refusal codes

Every `503` refusal of a `/v1` route, a webhook route or a send that the role service hands over (`rolePass`) names its cause in its `code`,
so a client tells the causes apart without reading the answer's words.
`listenerwire` owns each code (`listenerwire.Code…`),
and the listener writes them from there.
A `503` with no code, with a code `listenerwire` does not export (`listenerwire.IsCode`), or with a body that is no JSON object is a fault of its route.
`checkRefusalCodes` serves each `/v1` route (`registerV1Routes`), the whole `/v1` handler with its starting gate and API auth (`v1API`), and each webhook route and its gate (`openWebhooks`) through a writer that judges every `503` written through it, by whatever call: `writeJSON`, `http.Error`, or `WriteHeader` and `Write`.
Where no such writer serves the request, as for a send handed over or when a test calls a handler itself, `writeJSON` judges the `503` it writes (`requireRefusalCode`),
and a `503` written another way is not judged.
A running listener logs a fault as an error,
and a run of the listener's own tests fails on any fault a test drove the listener to, whether or not that test read the answer.
A listener a test starts as a separate process only logs it,
so such a test catches a wrong or missing code only where it asserts the code itself.
A refusal of what the caller sent, which the caller must change before it asks again, names no code.
`/readyz` and `/healthz` are probes, not refusals: their `503` says the listener is not ready or not healthy, names no code, and is served outside the check.

A webhook route's `503` is the same JSON refusal, its `error` keeping the words it had (`service unavailable`, `webhook body budget full`).
Its code is `body_budget_full` when the delivery's body found no room,
and otherwise names the bus's answer as a `/v1` route names it (`webhook.failureCode`):
`maybe_stored`, `stream_full`, `not_sent`, `store_conflict` or `bus_unanswered`.

| Code | Status | Cause |
| --- | --- | --- |
| `service_starting` | 503 | The `/v1` gate is still closed, or the broker token check is still opening |
| `refilling` | 503 | A list read one of whose copies cannot be served: the sessions, the interests or, with `include=unresponsive`, the known sessions |
| `broker_unreachable` | 503 | The secrets broker gave no usable answer to a token's introspection: none, a status other than `200` (its own `503` among them), or a `200` the listener cannot use |
| `token_unchecked` | 503 | The token's check failed, and neither the token nor the broker is known to be at fault (a spent-proof store that did not answer, for one) |
| `identity_unchecked` | 503 | An identity token whose issuer's discovery or key set could not be read |
| `BROKER_UNAVAILABLE` | 503 | The broker's answer that the token's person is not held has lapsed |
| `BROKER_TOKEN_NOT_ACTIVE` | 401 | The broker says the token is not live |
| `MEMBERSHIP_HELD` | 401 | Dispatch holds the token's person |
| `DELEGATION_ONLY_TOKEN` | 403 | A delegated token asked for more than its policy permits |
| `bus_unanswered` | 503 | The message bus or a bucket did not answer; nothing says the message is stored |
| `role_view_not_ready` | 503 | The listener's copy of the role claims cannot be served, since its watch ended or has not filled; the error keeps the words of a bus that did not answer, which deployed clients read |
| `stream_full` | 503 | The stream refused the message because it holds its byte limit; nothing was stored |
| `not_sent` | 503 | Nothing was sent, since the deployed stream does not capture the topic, or the lookup of a copy stored under the message's key did not answer |
| `maybe_stored` | 503 | An earlier attempt went out unanswered or is still in process, so the stream may hold the message |
| `stored_copy_unread` | 503 | The stream already knew the message's id, and the listener has no copy it can answer with: it could not read one, found none at the sequence named, or, on a kept role publish, found one that had ended and then failed to keep the message again. The sender sends again under the same key |
| `store_conflict` | 503 | The store answered that the record changed under the request or is gone, that the known-session bucket was made again since the registration was admitted, or that the record changed under every attempt of a write that then gave up, a Legion registry write among them; the error of that registry write, and that of a registration whose interest row is gone, keep the words of a bus that did not answer, which deployed clients read |
| `malformed_record` | 503 | A record this build cannot decode: an interest record, a role claim, or a known-session record (also the `500` of a Legion registry record) |
| `role_claim_not_written` | 503 | A role claim that wrote no claim, the starting gate's included |
| `handover_unrecorded` | 503 | A claim that landed and stands, whose hand-over was not finished: the hand-over record or the notice of a pending hand-over did not store, or whether the claim may hand over the messages of the session it replaces could not be read |
| `private_projects_unknown` | 503 | The listener holds no list of private projects that a broker token's request needs |
| `repositories_unknown` | 503 | An edge listener's read of its projects' repositories gave no whole answer |
| `registration_repair_failed` | 503 | A registration could not hold the session's stored interests to the private rule |
| `consumer_error`, `no_grant`, `consumer_limit` | 503 | The registration's session consumer could not be made, as the registration refusal of that name says |
| `path_elsewhere`, `path_unknown` | 503 | The session moves to another path or is on one, or which path serves it is not known now, as the registration refusal of that name says. The unsubscribe route answers `path_elsewhere` only while a move back from the other path is open |
| `registration_lock_held` | 503 | Another registration of the same session held the listener's lock on it until this request's wait ended; the bus was not asked |
| `known_record_unreadable` | 503 | The session's known-session record could not be read or cleared before the registration, or no such record names the session's key and the session's entry does not name the caller |
| `answer_unrecorded` | 503 | The registration's known-session record was not written, because a record was written since its admission or the store refused the write, so the record may name another principal |
| `edge_release_failed` | 503 | The bus answered the release of a refused role's claim with a failure |
| `legion_registry_unavailable` | 503 | The listener holds no usable open handle on the `legion_agents` bucket: it has not opened it, or it opened it and then could not move it to a new NATS connection; for the Legion routes and for a send whose target's Legion entry the private rule needs |
| `listener_stopping` | 503 | A relay socket asked of a listener that is stopping, a send or publish that a stopping listener refused before it sent anything (`errListenerStopping`, below), or a check wait that the listener's stop ended |
| `role_pass_busy` | 503 | A role send that the role service handed over while the listener served as many of them as it takes at once; nothing was sent |
| `role_pass_unavailable` | 503 | A role send that the role service handed over to a listener that takes none now, because the NATS connection that it took this one on has ended or because the NATS server asks its clients for no credential; nothing was sent |
| `relay_sockets_full` | 503 | A relay socket past the replica's cap |
| `body_budget_full` | 503 | A webhook delivery whose body found no room in the webhook body budget within the route's wait for room |
| `check_wait_unavailable` | 503 | `GET /v1/github/checks/wait` could not set its write deadline, check the caller's authorization, establish the current CI attempt, or make, read or keep its check subscription, and returned no settlement |
| `check_waits_caller_full` | 429 | A `GET /v1/github/checks/wait` whose caller already holds the most open check waits the listener serves one caller; it carries `Retry-After` |
| `check_waits_full` | 503 | A `GET /v1/github/checks/wait` to a listener that already holds the most open check waits it serves; it carries `Retry-After` |
| `holder_condition_failed` | 409 | `POST /v1/roles/set-if-holder` found the role held by another session the caller may see |
| `role_not_kept` | 404 | A role send with no `source_session` found no live holder, and nothing was kept |

The `recipient_state` values of a send (`listenerwire.SessionLive`, `SessionUnresponsive`, `SessionGone`)
and the send probe's `state` values (`SendConnected`, `SendStopped`, `SendNoReceiver`)
are `listenerwire`'s too.

## Session state

A session is `live`, `unresponsive` or `gone`, computed from its registration record's `UpdatedAt`
and from nothing else — never from whether a cache, a list or the bucket's key set holds it:

| State | Rule |
| --- | --- |
| `live` | It registered within `ENVOY_SESSION_LIVE_WINDOW` (a Go duration, default 5m) |
| `unresponsive` | Its last registration is older than the live window and newer than `ENVOY_SESSION_GONE_HORIZON` (a Go duration, default 1h). It is not dead: it keeps its role claims and its issue claims, a message sent to it is stored and reaches it when it answers again, and nothing starts a replacement for it |
| `gone` | Its last registration is older than the gone horizon, or the registry holds no record of it |

The send route, `GET /v1/registry/<id>` asked with `include=unresponsive` or `include=stopped`,
`GET /v1/sessions` asked with `include=unresponsive`, and the durable's decision on a copy stored
for a session with no entry read one more thing for a session with no entry within the gone
horizon: the probe of its relay subject, which one rule reads beside the entry
(`judgeSession`, `cmd/listener/session_reading.go`). A plugin that answers it runs, so each of
them answers that session `unresponsive`, though the registry reads it `gone`, and neither hands
its message to a Legion daemon nor wakes for it. Only a probe that meets no responders or silence
leaves it `stopped`, and silence is a probe the server accepted that nothing answered before the
probe's own second ended (`bus.ErrNoReply`): a subscriber that holds the subject and is no
session, as an operator's natstail on `notifications.>` is, answers nothing. A probe that fails,
one that was never published among them (a wait for the listener's reconnecting connection, or a
window that ended before the publish), and a publish the listener's grant denies, leaves it
neither: the routes answer `503` with `Retry-After: 1`, and the durable sends the copy back for
another wait while it has a delivery left, a wait to take and a slot of the deferral cap, and
otherwise decides it as for a stopped session, so a failed probe loses no hand-off and no wake. A
session whose entry stands is never `stopped`: the views judge it by its entry's age alone, and a
send to it whose probe meets no responders names it `unresponsive`, though `connected_only`
refuses it. The reapers and role resolution read the registry's state alone. Dispatch's issue
claim reads `GET /v1/registry/<id>` asked with `include=unresponsive`, so its holder check reads
that probe too: a holder with no entry whose plugin answers stays `unresponsive`, and one whose
probe fails is a read to try again, never an absent holder. A row either view builds from a
session's known-session record says so (`from_record`). Dispatch exempts a row with no
capabilities from the mode check where it carries that field or its state is `stopped`, never for an
empty `machine_id`, which a legacy entry can carry too.
Its agents lists and its states read answer the field under the same name, and its web app judges a mode by the same rule (`deliveryCapabilities` in `packages/dispatch/web/src/features/conversation/delivery.ts`).

The list, registry read and send authorize the same known-session record snapshot that supplies
their answer's metadata, delivery capabilities and `last_seen`: the `UpdatedAt` of an entry past
the gone horizon read with the record, else the record's own `last_seen`, never a heartbeat the
registry remembers, which can be a later registration's.
They read the record (`knownRecordOf`) and decide what it shows (`privateHold.shownRecord`) from one look at the store's copy (`session.KnownSessions.Look`), and show that snapshot only to a caller the
record's own scope shows it to: where an entry newer than the record decides that the session is
shown, a record whose scope the caller may not see is answered as no record, so a newer public
entry shows nothing of an older private registration's record. The list's `dir` and `title`
filters judge a session, by its entry or by its record, only once the private-project rule shows
it to the caller, so whether a hidden session's directory or title matches changes no answer,
the `503` of a rule that cannot judge it included.
For a caller from whom a project can be hidden, the list judges each session that it lists from its record once more just before it adds the row, by the entry and the record that the listener's copies hold then (`privateHold.hidesSession`): a session that registered under a hidden project while the list was made gets no row, and the `503` of a probe that failed does not name it.
The topics and roles of the row are judged then too, so none of a project that turned private in the meantime is shown.
Where the rule cannot judge a session then, the whole list answers `503`.
The other selectors leave a session with no entry out before its probe only where the rule can judge its topics and roles: a selector turns no such `503` into a list without the session.
A `404` for a session with no entry,
in either view of `GET /v1/registry/<id>` and on the send route, names the session's last-seen
time only where the private-project rule shows the caller the registration that time is of, which
the registry reads with it (`session.SessionRegistry.LastSeenEntry`).
An interest row, `GET /v1/roles/<role>`, a role publish's `202` and `404`, and a role question name a session's `last_seen` by the same rule (`privateHold.shownHeartbeat`).
Where the rule does not show the caller that registration, each leaves `last_seen` out, and the error of a role's `404` says `last seen unavailable`.
Two answers have the key there too: the `200` of `GET /v1/roles/<role>` says 0, and the answer to a role question `null`.
A session that asks who holds the role that it holds itself gets its own time, whatever registration that time is of.
The resolution of a role carries the registration that the rule judges (`roles.Resolution.LastSeenEntry`), also where the holder registers again before the answer is written.
For a role that the listener serves itself, the resolution's time is that registration's.
For a role that the role service serves, the lookup also has the service's time, the moment at which the presence record of the holder's process was stored, which names no registration (`resolveAtService`).
A caller from whom nothing can be hidden gets a role's time unchanged: everybody while no project is private, a token that names every private project, and always Dispatch and a Legion daemon that asks by the role question.
Only the first two can get the service's time: the lookup of a role of the service is refused to Dispatch (`callerForLookup`), and the role question reads the listener's own claims (`whoHolds`).
Where the service gives no time, those two get that of the registration which stands for the holder's session, or else of the last one that the listener remembers, if the holder's process made it.
Every other caller gets the time of the registration that the rule judged, never the service's, and none where that registration is hidden or unknown (`privateHold.shownHolder`).
For a role of the service, the rule counts a registration of another process than the holder's as unknown (`resolveAtService`).
A Legion daemon that looks a role up over HTTP is such a caller, with its token's one project.
An edge listener applies this rule to nobody: it shows a holder by its own projects, with the time unchanged (`edgeScope.holderConfirmed`).
Both answers of `GET /v1/roles/<role>` carry `claimed_at` also where the rule withholds `last_seen`, and it can be the same number as the `updated_at` that the holder's interest row withholds.
An interest row's `updated_at` names no registration: a registration writes its own time there, a later one that changes nothing else can leave it, and the interest reaper writes the session's last heartbeat there.
So an interest row, and the `200` of a role claim, which carries the claimant's row, answer `updated_at` as 0 to a caller from whom the rule can hide any private project, the session's own token included (`privateHold.shownRow`).
The answer to a subscribe carries the row too and keeps the stored time: where a registration under a private project wrote the row, only the session itself gets that answer.

While the deployed stream captures the exception lane of the send's topic through every
attempt of a key, a send that names its `idempotency_key` takes one message id for its copy and
for a hand-off to a Legion daemon from the session route, the role route or the endpoint
`sends_resolve`: the id that the copy
takes on the target's three-token agent subject, whichever subject it is stored on
(`placeSessionCopy`). Every retry first asks the stream what that id stored
(`bus.Client.StoredUnderID`), once the sender and the private rule are checked and before any
role claim read, probe, mode check, keep or hand-off: a hand-off is answered as such, and a copy is
answered with the state the probe then reads, or, for a session with no entry, the `503` `maybe_stored` of a probe
that failed, with nothing decided again but a stopped session's wake, raised again under the key,
which the stream stores once. The message at that id's sequence is a copy where it lies on the
send's topic, on the target's three-token agent subject or on Dispatch's form for the target under
any project, and a hand-off where it lies on a hand-off subject (`readKeyedCopy`), so a retry that
names another `project`, or none, finds the copy an earlier attempt stored. An id whose stored
message cannot be read is answered the stored-copy
`503` after that same probe, and raises a stopped session's wake again as a readable copy does. So
the send attempts of that key choose no second destination: a retry is answered the copy or the
hand-off an earlier attempt stored. The durable can still hand off a copy stored for the session,
as it hands off any copy it may offer for a session it finds stopped. A copy a role's kept lane holds keeps its
own id (`bus.KeptMsgID`). The lookup is a publish of the id, with a `Nats-Rollup` value no server
takes, on that exception lane, a subject apart from the agent subject: a refused stream publish
still reaches the core subscribers of its subject, so a host that reads the session's messages over
core NATS does not receive the lookup, though a core subscriber of the lane does; the server
answers it as a duplicate, naming the stored message's sequence, or refuses it, storing nothing
and recording no id.
An unanswered lookup without an earlier in-process verdict answers the existing not-sent `503`, with code `not_sent`, `Retry-After: 1` and no `maybe_stored` code, because no message publish occurred.
A denied lookup keeps its `403` only without an earlier in-process verdict.
Both this lookup and the subject-specific compatibility lookup retry only `bus.ErrDuplicateInProcess`, every 50 ms through `publishPastInProcess` under the existing request deadline.
These retries remain body-free lookups, with no message publish, publication charge or additional budget.
If a lookup cannot settle after an in-process verdict, even because a later lookup is denied, it answers `503` with `Retry-After: 1`, `maybe_stored`, the earlier-attempt prefix and outcome `earlier_attempt_in_process`.
That verdict is positive evidence that an earlier same-ID proposal may still commit, unlike an unanswered lookup alone.
A send whose target the private-project rule hides or cannot place asks once, and takes an in-process verdict as no copy: no copy stored for such a target changes its answer (`README.md`, "Private projects on a shared listener").
Each keyed send starts with one lookup of its keyed ID.
Only a keyed hand-off attempt makes the additional compatibility lookup, once its hand-off subject is known.
That lookup asks for `legion.handoff.<bus.MsgIDKey(envelope)>:<hand-off subject>`, so it finds a retained hand-off an earlier build wrote on the same subject within the same namespace.
Caller-owned keys use `envoy.caller.<dedupe key>`, while publisher-owned IDs remain raw.
The compatibility lookup never tries a raw caller-owned ID.
Its pending ID belongs to an earlier build or an attempt before the lookup lane was deployed, not an ordinary same-build keyed publication.
The following compatibility cases assume both builds use that same key namespace.
Within the stream's 72 hours after the deploy, a key that an earlier build handed off can still take a second destination.
A retry that this build routes to a session copy, because the session's plugin now answers its probe, stores it beside the earlier hand-off.
The message then reaches both the daemon and the session.
A marked retry that selects another stopped agent of the role names another hand-off subject, finds no earlier hand-off and stores one for that agent.
While the deployed stream does not capture a send's lookup lane, the send makes neither lookup and logs one WARN per lane while its digest is retained.
Each listener process retains at most 4,096 fixed-size SHA-256 lane digests and no full lane strings.
New lanes evict the oldest retained digests, so an evicted lane can warn again.
No stream would answer the lookup.
Its hand-off uses the earlier build's subject-specific ID in the same key namespace.
A retry on that same subject stores no second hand-off, but the key can store both a session copy and a hand-off.
A retry stores a second hand-off on the same subject in three cases within that namespace.
In the first two, the first hand-off uses the key's ID and the retry uses the earlier build's ID, which no lookup tells apart.
One is an earlier build serving a retry after this build handed the key off, during the first rollout or a rollback below it.
The opposite order, an earlier build's first attempt and this build's retry, finds that hand-off and stores none while no message-id key is mounted.
The second is a deployed-stream narrowing that removes the lookup lane after this build's hand-off, but leaves its hand-off subject.
The third is a message-id key that is mounted while a listener of the earlier build still runs: that build's hand-off uses an ID that this build does not look up.
A rollout between two builds that both carry this rule stores no second hand-off on a subject.
The daemon's answer loop, which reads the hand-off subjects, records a question once for its project, identity and role token (`ReceiveQuestion` in `packages/daemon/internal/store` at the repository root).
An Envoy message's identity is its envelope's dedupe key (`Envelope.DedupeKey`).
A Dispatch message's identity is Dispatch's own ID (`readOrigin` in `packages/daemon/internal/answerloop`).
A second hand-off stored for a key therefore delivers once.
Every duplicate sequence,
whether found by either lookup or returned by a later message publish, goes through the same
checked read of the stored
destination; none resumes keep, hand-off or refusal selection.
A stored hand-off is answered only where its agent shows to the reader, for every recipient, the addressed target included (`storedHandoffRecipient`): the one a keyed retry's lookup finds, the duplicate a keyed publish or a hand-off attempt's own lookup or publish meets, and the retained hand-off a role publish's duplicate reads back.
A fresh hand-off to the addressed target names it, since its agent was judged before the hand-off, and so does the fresh hand-off of a role-marked send to another recipient, since only Dispatch's own principal may mark a send with a role (`refuseRoleMark`), no rule hides a session or an agent from that principal, and an edge listener hands nothing off; a role send's hand-off and the failure answer of a role send's hand-off name their recipient on the agent's judgment (`shownHandoffRecipient`).
The listener judges the agent by the facts the hand-off carries, its `project` and its `role_token`, which the hand-off copied from the agent's registry entry, whose project never changes; it reads the registry no second time, so a read that fails or misses, as one from a replica a write behind does, decides nothing.
An edge listener judges that agent by its own agent rule (`edgeScope.showsAgentConfirmed`: the issue of the role token among the edge's projects, and the session's registration and stored record in that project), and a shared listener by the private-project rule (`privateHold.agentRefusal`).
A hand-off whose `role_token` is not one of `project`, that carries neither, as a hand-off of an older format may, or that is stored on another subject than `notifications.legion.<project>.agents.<target_session>`, shows its agent to no reader whom a rule can hide an agent from.
A recipient other than the addressed target must also show by the edge and private-project rules on its session.
Where the agent or that session is hidden, a recipient other than the addressed target is answered `recipient` `""`, and the hand-off to the addressed target itself is answered as a stored copy for that target is: a target with a registry entry with the state the probe then reads and no `recipient_state` `gone`; a target with no entry as any stored copy for it, `recipient_state` `gone` and `state` `stopped` where nothing answers its probe, `connected` or `unresponsive` where the plugin of a record the reader sees answers it, and the `503` of a probe that fails.
Neither answer publishes anything again: a send whose duplicate is a stored hand-off hands nothing off, stores no copy and raises no wake.
The stream's duplicate window is its
retention (`streamDuplicateWindow`, 72 hours, which the listener reconciles onto the deployed
stream), so a retry finds what its key stored for as long as the message can be read.

The session registry measures each row's age at the current time, with one exception: the listing
behind `GET /v1/sessions` (`session.SessionRegistry`'s `List`, or `ListByIDs` for its `ids`
filter, called with the `AtStaleEpisodeStart` option) and the `envoy_active_sessions` gauge
(`LiveCount` with the same option), which counts what that listing shows, during a stale episode
in which the copy can still be served. A stale episode begins when the copy stops following its
bucket, for any reason "Listener API" above lists, and ends when a completed read restores
following. The copy can still be served during an episode only if one of its reads completed
before the episode began, so a copy on its first read gets no exception. The copy also stops being
served once the episode is longer than the stale bound: 2 minutes, or half the bucket's `MaxAge`
when that is shorter.

While the copy can still be served, that listing and the gauge measure each row's age at the
moment the episode began, since the copy cannot see the heartbeats that could renew a session
during the episode. So a row that read `live` when the episode began is still listed and counted
`live`. A session that stopped registering after the episode began can also stay listed until a
completed read restores following or the episode passes the stale bound. After either, they
measure age at the current time again.

Every other reader measures age at the current time throughout an episode: the one-session reads
(`Get`, `Lookup`, `LastSeenEntry`, and `Refresh` and `RefreshFromLeader`, which answer through `Get`),
`List` without the option, and so every decision that acts on a session being live or gone, such
as a role resolution (`roles.ResolveHolder`), a send's recipient state or a reaper.

Every list row, every one-session lookup, every send or publish refusal that names a session and
every role answer carries that session's `state`, and its `last_seen` where it is known and the
private-project rule shows the caller the registration that it is of. Only the rows of
`GET /v1/sessions` keep the stale episode's moment above; every other answer judges the session at
the current time. So during an episode `GET /v1/registry/<id>`, a role answer's `holder_state`,
`last_seen` in a 404 and a Legion agent's `live` field can call a session `unresponsive` that
`GET /v1/sessions` still lists `live`. A role answer names the holder's
state as `holder_state` and says, with `claim_released`, whether that answer released the claim;
it is always `false`, because no answer releases one. `GET /v1/roles/<role>` reads the role's claim
from the role bucket stream's leader (`store.Registry.RoleClaimFromLeader`) rather than with a
direct get, so a read starting after Envoy answered a claim names that claim's holder and epoch.
It carries `holder_epoch` (`listenerwire.RoleHolder.HolderEpoch`,
`listenerwire.RoleRefusal.HolderEpoch`) on the 200 and on a lapsed holder's 404 alike, and leaves
the key out for an unclaimed role and for a claim that carries no epoch. The same answers carry
`claimed_at` (`listenerwire.RoleHolder.ClaimedAt`, `listenerwire.RoleRefusal.ClaimedAt`), the
moment of the grant that wrote the claim in milliseconds since `1970-01-01T00:00:00Z`, which no
renewal changes, and leave it out for an unclaimed role and for a claim whose record holds no
grant time (a bare session id an earlier build stored). It also carries
`handed_back` where the holder's claim carries the hand-back mark, on the 200 and on a lapsed
holder's 404 alike, and leaves the key out where it carries none. Both clients read a marked
claim as a role they do not hold (`roleHeldBy` in `@legion/envoy-client/transport`), and the mark
is read nowhere in `POST /v1/roles/set`, which weighs a marked claim by the process it names and
then by its renewal exactly as it weighs any other; every grant writes a fresh record, so a grant
to the process the claim names clears the mark.

No lookup, publish, role-lane delivery attempt, Dispatch outbox forward or daemon probe releases a
role claim, whatever the holder's state. A claim is released only by the role claim reaper, by an
unsubscribe of the process the claim names, by a deregistration
(`DELETE /v1/interests/{session_id}`), which forces the release of every claim the session holds
(above), and by a registration releasing a claim of a role its token may not hold
(`edgeTopicHold.releaseRefusedRoles`). A claim renewed inside
the live window is kept whatever the session bucket says of the id its holder registered under: a
holder renews its claim by registering (`renewed_at`), and that is what keeps the role of a
process whose session id a second process resumed and then deregistered, leaving the record gone
and the holder running. A claim and each renewal are stamped with the registration time
(`updated_at`) the same request wrote to the holder's session record just before, the time the
role lookup lapses the holder by, so a holder the lookup reads as lapsed is one whose claim
`POST /v1/roles/set` reads as no longer renewed; two requests of one holder that cross on
listeners whose clocks differ can leave the renewal up to that difference later. Past that window
the rule is the one dispatch://INFRA-392 settled,
unchanged: an unmarked claim is kept while its holder's own record reads short of `gone` and
freed once that session is gone, for a claim that names a process and a claim that names none
alike, so an `unresponsive` holder keeps its role and the paths that need a live holder report it
instead. The one claim freed past a holder session that still answers is one a hand-back marked
(`handed_back`), and only once its own renewal has lapsed: the mark is the holder's own word that
it gave the role up and no registration renews a marked claim, so a role an older client handed
back comes free one live window plus up to one reap interval later — about ten minutes with the
shipped defaults — while that client is still registering. The mark lands only on the grant the
hand-back read, and a release's delete frees only the grant the release read: every grant writes
a `grant_id` as `<holder epoch>-<random id>`, which renewals carry over untouched and whose random
id an adoption keeps while raising its epoch prefix (and a claim granted by an earlier build without
a prefix gets its raised epoch bound in `holder_epoch` paired with `holder_epoch_grant_id`, which
counts as the claim's epoch only while `holder_epoch_grant_id` equals `grant_id` and still acts as a
floor when copied onto a newer grant), so once every
listener runs a build that writes it, a claim granted again before the mark's write or the
delete, in the same millisecond or later, is left unmarked and standing. A record with no
`grant_id`, which an earlier build wrote, is told from a grant by its `claimed_at`, as that build
tells it. While a listener of an earlier build still writes the bucket, three gaps stay open: a
grant that build writes in the millisecond of the claim a hand-back read reads as that claim; a
hand-back that listener serves follows its own `claimed_at` rule and drops `grant_id` from the
claim it marks; and a grant written in that millisecond with a `grant_id`, which that listener
renews before the mark reads the claim again, has lost its id and is marked, which no code can
prevent. All three close when the last listener of the earlier build is upgraded. A registration
renews every unmarked
claim its own process holds among the roles it weighs: the role topics of the interest record its
own write read from the bucket, and the roles the listener's copy of the claims names for the
session, each renewed as its own claim record says, whatever topics the registration carries. One
that states no process renews the claims of its own session that name none, adopts none, and
notes on the claim that it renewed it (`renewed_without_process`), so no claim of a client that
states no process ages out while it runs; a registration that states a process adopts a claim
that names none only while that note is absent, at the first heartbeat after the claim was
written. The reaper runs on a period of its own,
`ENVOY_ROLE_CLAIM_REAP_INTERVAL` (a Go duration, default 5m), and not on the session reaper's:
while the session bucket's maximum age is below the gone horizon, as the 5m of a bucket an older
build created is, a record the bucket expires reads `gone` too, so a period shorter than that age
takes a merely stalled holder's role that much sooner. Once the maximum age covers the horizon, as
the 2h of a bucket `envoy-infra buckets` creates covers the default 1h, no record goes early, and the period
decides only how long past the horizon a gone holder keeps its role, so it belongs well inside the
horizon. A Legion role whose session the daemon's clean stop deletes is `gone` at once rather than at the end of the
live window, so a soft claim under another session id can take the role without waiting the window out; a soft
claim replaces the holder, it does not release the claim.

Dispatch reads `ENVOY_SESSION_LIVE_WINDOW` and `ENVOY_SESSION_GONE_HORIZON` too and judges a role
route's holder by them (`roles.Windows`, `cmd/dispatch`'s `roleHolderWindows`), so a deployment
gives its listeners and its Dispatch server the same two values.

`ENVOY_SESSION_MAX_AGE` sets the `envoy_sessions` bucket's `MaxAge`; unset, the listener leaves the
bucket's own. A bucket `envoy-infra buckets` creates gets 2h, an hour past the default gone horizon
(`session.BucketMaxAge`); a bucket an older build created keeps its 5m until this setting raises
it. A gone horizon longer than that age reads a record the bucket expired as `gone` before the
horizon, so the operator raises the bucket past the horizon. A listener whose bucket's age is at
or below the gone horizon logs one warning at its start that names both values and
`ENVOY_SESSION_MAX_AGE`. `/healthz` reports the age in use as `session_max_age` and the horizon as
`session_gone_horizon`, each a Go duration string such as `"2h0m0s"`.

### The holder epoch

Each role claim carries a holder epoch (`store.RoleClaim.HolderEpoch`): a reading of the
listener's clock in microseconds since `1970-01-01T00:00:00Z`, which a change of the role's holder
raises, as the raise after a restore does (`envoy-listener raise-holder-epochs`), and which never
goes down or repeats for its role. A grant of this build keeps it in `grant_id` as `<epoch>-<id>`
(decimal digits, a hyphen and the 32 lower-case hexadecimal characters of `id.New`,
`formatEpochGrantID`) and sets neither `holder_epoch` (`RoleClaim.BoundEpoch`) nor
`holder_epoch_grant_id`
(`RoleClaim.BoundGrantID`) on such a claim, so the renewals and hand-back marks of either build
keep it, and `RoleClaim.sameGrant` compares the random id across this build's grants. A claim an
earlier build granted has no epoch in `grant_id`: its next renewal through this build binds a
raise in `holder_epoch` paired with `holder_epoch_grant_id`, the claim's `grant_id`, and leaves
`grant_id` as it is (`applyRaisedEpoch`, `renewRoleClaim`), so that build's `sameGrant` still
matches it. `RoleClaim.HolderEpoch` reads the prefix of `grant_id` where there is one, else
`holder_epoch` only while `holder_epoch_grant_id` equals `grant_id`, else 0, so a build that keeps
the fields it does not know cannot carry an earlier grant's bound epoch onto a new grant. A release
(`releaseReadRoleClaim`) and the role claim reaper (`releaseReadExpiredRoleClaim`) delete a claim
with a conditional delete whose marker carries the deleted claim's epoch floor
(`RoleClaim.epochFloor`) in the NATS header `Envoy-Holder-Epoch` (`epochDeleteHeader`,
`bus.KeyValue.DeleteWithHeader`).

A change of holder raises a role's epoch: a claim by another session, by another process of
the holder's session, a claim that names no process or one over a standing claim that names none
(`RoleClaim.HeldByProcess`), and the adoption of a claim that names no process (`renewRoleClaim`,
which writes `<raise>-<same id>` into `grant_id` where it carries an epoch, else into
`holder_epoch` and `holder_epoch_grant_id`). A claim by the process the standing claim names keeps
that claim's epoch under a new random id (`SetRoleWithPrevious`), or gets a raise where the
standing claim carries none; a renewal other than an adoption or the binding of an epoch to a claim
that carries none, a presence write, a read and a hand-back mark never raise or change it. Every
claim write reads the role's newest message from the role bucket stream's leader
(`readRoleRecordFromLeader`, `bus.KeyValue.ReadFromLeader`): the standing claim or delete marker,
the revision its conditional `Update` names (0 only where no message stands, so no `Create` lands
over a marker), and the floor epoch `E`, which is the standing claim's `RoleClaim.epochFloor` (the
higher of `HolderEpoch` and `holder_epoch`, so a `holder_epoch` copied from a former holder's claim
still floors grants, renewals, adoptions and `RaiseHolderEpochs`) or a marker's
`Envoy-Holder-Epoch`, else 0. A raise reads the listener's clock until it passes `E`, waiting on a
timer within the write's budget (`raiseHolderEpoch`); the claim it writes is stamped from the
store's own clock, so the store's tests can hold that one still (`store.WithClock`) while each
change of holder still gets an epoch above the last (`store.WithEpochClock`, the wall clock unless a
test sets it). One whose budget ends first fails the write with
`store.ErrRoleEpochAheadOfClock`, which says the record's epoch stayed ahead of this listener's
clock and nothing was written, and which `errors.Is` matches to `store.ErrRoleClaimContended`, so
`POST /v1/roles/set` answers it `503` with `Retry-After: 1` and writes no claim, and the claim logs
a WARN naming the role, the claimant, `floor_epoch` (`E`) and `clock_epoch` (the last clock reading
the raise took). The claim route also decides a soft claim on the claim it reads from that leader
(`decideSoftClaim`, `store.Registry.RoleClaimFromLeader`), so the holder and the epoch its 409s
name, the grant guard's among them, are those of the claim that stands once Envoy answered a claim,
even where the copy a direct get reaches is one write behind. A claim whose conditional write lost
reads that leader again until it holds a record past the one the write named
(`readRoleRecordPastFromLeader`), before an outright claim's next try and before a soft or
conditional claim's 409 names the claim that won: the leader of the replicated bucket refuses a
write while the write that beat it is still being replicated (error 10164), before it stores that
write, so a read at once could still name the holder both claimants read.

Where no record keeps a role's earlier epoch (a release by an earlier build, a purged marker, a
claim an earlier build granted, a new bucket, a restore), the new epoch is above each earlier one
while the listeners' clocks differ by less than the time from the grant of that earlier epoch to
the new grant. Four gaps last while an earlier build runs: a claim that build grants carries no
epoch until a renewal through this build binds one; a grant of that build to the holder that
already held the role ends the epoch it had, since that build writes a fresh `grant_id`, so that
holder gets a higher epoch at its next renewal through this build; an adoption by that build keeps
the epoch, since its renewal copies the record it decoded; and a release or a hand-back mark of
that build that loses its conditional write to this build's adoption leaves the claim standing,
since that build's `sameGrant` compares `grant_id` whole (the last two need a claim that names no
process). An earlier build is one of two kinds. One drops each claim field it does not know: its
renewal drops `holder_epoch` and `holder_epoch_grant_id`, and this build's next renewal binds an
epoch above the one dropped. The other keeps them: its renewal keeps both with the `grant_id`, so
the epoch stays, and its grant copies both onto a claim with a new `grant_id`, where they no longer
count, so that claim carries no epoch until this build's next renewal binds one above them.
`scripts/e2e/envoy-role-epoch-two-builds.sh` runs this build beside each kind. A restore of the
role bucket runs `envoy-listener raise-holder-epochs` ("Runtime shape", above) before any listener
serves the restored bucket, so no restored claim repeats or falls below an epoch answered before
the restore.

Each role answer that names a holder carries the holder epoch of that holder's claim: the role
read (above), `POST /v1/roles/set`'s 200 (`roleSetResponse`) and every 409 that names the standing
holder (`writeGrantGuardRefusal`, `store.ErrRoleClaimRevisionMismatch`, `store.ErrRoleHeld`, and
`POST /v1/roles/set-if-holder`'s `holder_condition_failed`). Each role frame stored on a holder's
agent subject carries the envelope's `holder_epoch` from the claim its resolution read
(`envelopeHolderEpoch`, which leaves an epoch past the `int64` range off rather than wrap it): the
role lane's forward (`roleForward.forwarded`, `cmd/listener/role_lane.go`), the publish route's
(`sendToRole`, `cmd/listener/confirmed.go`), the delivery path's
(`resolveRoleForward`, `cmd/listener/delivery.go`), the kept lane walk's
(`cmd/listener/role_keep.go`), and a role-marked send to the target that holds the role
(`sendHandler` and `resolveMarkedKeepSend`, `cmd/listener/send_role.go`). The relay's notice in
place of such a frame too large to relay carries the frame's `holder_epoch` where it is 1 or more
(`tooLargeMessage.notice`, `cmd/listener/relay_too_large.go`), but for the bare notice, which
keeps none (`tooLargeMessage.bareNotice`), and the form of a build before the holder epoch, which
the relay sends once an edge refused the other (`tooLargeMessage.beforeHolderEpoch`). A role publish's 200
carries the `holder_epoch` of the forward the stream stored (`sendToRole`, and `deliveredCopy` for
a repeat that reads that forward back); a repeat that may not read the stored forward is answered
with the envelope it built itself (`requestSender.answer`), which carries none. A copy stored on a
role's kept lane (`storeKeptRoleCopy`, `keepTakenRoleFrame`, `withdrawnFrame`) carries none, since
the walk writes the epoch of the claim it reads when it forwards the copy. An answer carries a
claim's epoch only where it names that claim's holder: an answer that names no holder (an
unclaimed role's 404, the edge's 409 `roleHeldElsewhere`, and a role publish's 200 for an edge
listener's holder the scope hides or for a frame of another role, `roleSend.delivered`), a role
publish's 200 that answers a forward stored for another holder than the one it names (a sender's
repeat after it took the role, an echo, answered from the forward stored for the earlier holder),
and a claim that carries no epoch leave `holder_epoch` out. For the same reason a listener weighs
a request's `holder_epochs` only against a claim of the request's own session or of a holder an
answer may name to it (`holderShown`, `store.HolderStatement`): at the edge one its scope
shows, and on any other listener, for a broker token, one the private rule does not hide. That
holder test is asked before the stated epoch is compared with the claim's, once for each holder
in a request, and its read of another holder's session is bounded by `roleHolderReadTimeout` of
its own, so a stated epoch below the claim's and one above it cost the same read. Over a claim
whose holder either rule hides, or whose read did not answer within that bound, both get the same
answer too, that of a request that states no epoch for that role, so neither `superseded`
nor its absence tells the session that claim's epoch. The envelope declares
the field in `packages/contracts/schemas/envelope.schema.json` and `src/envelope.ts`
(`EnvelopeSchema`) as an optional positive integer (`HolderEpoch *int64` in
`listenerwire/envelope_generated.go`, which `internal/contracts` aliases), left out of every
message that is no role frame.

`internal/roles` carries the claim's epoch on every resolution (`roles.Resolution.HolderEpoch`,
beside `ClaimRevision` on live and lapsed resolutions alike, 0 for an unclaimed role or a claim
that carries none), so every role read and role forward takes it from one resolution
(`roles.ResolveHolder`), and beside it the claim's `ClaimedAt` (`roles.Resolution.HolderClaimedAt`,
0 for an unclaimed role), which the role read reports as `claimed_at`. `listenerwire` adds the
optional `holder_epoch` and `claimed_at` to `RoleHolder` and `RoleRefusal`, `holder_epochs`
(`HolderEpochs`) to `SubscribeRequest` and `UnsubscribeRequest`, and `role_refusals`
(`RoleRefusals []RoleEffectRefusal`, with `RoleEffectSuperseded = "superseded"`) to
`SubscribeResponse` and `UnsubscribeResponse`.
`modelreplay/roleepoch` checks the one-holder model's properties, step rule, read rule and witnesses in `TestTheOneHolderModelHolds`.
`TestEachPlantedFaultBreaksTheOneHolderModel` checks that a trace of each patched model violates the patch's named property.
`TestTheRoleEpochCodeFollowsTheOneHolderModel` replays its traces against `internal/store` on an in-process NATS server.
The `role-epoch` entry in `tests/models/manifest.json` names all three Go tests and the three fault patches that `models run` applies separately.

## Send and publish answers

`POST /v1/messages/send` resolves its target from the session store, not from this listener's
cache of it: the cache answers a hit, and a miss is read through to the `envoy_sessions` bucket
within one second (`shownSessionEntry`, `cmd/listener/private_projects.go`), the same direct get the role
paths already make. For a caller whom the private rule or an edge's scope may hide sessions from, a hidden
hit is read through as well, and what the cache keeps of the session after the read decides. That read and the publish share one 3.5 s budget taken from the caller's own
request context, so a store or a bus this listener cannot reach is answered inside the caller's
attempt:

| Outcome of the attempt | Answer |
| --- | --- |
| The store holds an entry within the gone horizon, and the connection probe of the session's relay subject was answered, met silence or failed any other way, or was not made because the entry records no consumer delivery | `200`, `state` `connected`, `recipient_state` `live` or `unresponsive` by the entry's age and `last_seen` the entry's; the message is stored. A probed entry that advertises no delivery mode gets the next row instead |
| The store holds an entry within the gone horizon that records consumer delivery and advertises no delivery mode (`capabilities` empty), as a Claude Code terminal does while no mod is connected to it, and the probe passed as in the row above | `200`, `state` `no_receiver`, no `recipient_state` and `last_seen` the entry's; the message is stored. The session runs, but nothing writes the message into its conversation now, so the answer does not say `live`. It gets the message from its own consumer if it takes messages within 72 hours. Only a send whose frame names no `delivery.mode` gets here; one that names a mode is the `403` below. `connected_only` does not refuse it, and it raises no wake |
| The store holds an entry within the gone horizon, and the probe met no responders | `200`, an empty `state`, `recipient_state` `unresponsive` whatever the entry's age, and `last_seen` the entry's; the message is stored. The entry stands for a session that may only be stalled, so the answer never says `stopped`, and it raises no wake; a `connected_only` send to it is the `409` row below |
| The store has no entry within the gone horizon (`nats.ErrKeyNotFound`, or an entry past it), the known-session store holds a record of the session, and a plugin of the session answers the probe of its relay subject, which the listener sends before it decides the hand-off below (`judgeSession`) | `200`, `state` `connected`, `recipient_state` `unresponsive` and `last_seen` as in the known-session row below; the message is stored for the session, never handed to its Legion daemon, and raises no wake. A broker token's send is still held to the project the session's Legion agent registry entry names, as a hand-off is: an agent of a private project the token does not name is answered as a session no listener has heard of. A probe that meets silence or no responders leaves the rows below: a subscriber that holds the subject and is no session, as an operator's natstail on `notifications.>` is, answers nothing |
| The store has no entry within the gone horizon, the known-session store holds a record of the session, and its probe failed (a publish the listener's grant denies, a probe never published because the connection was reconnecting or its window ended first, a lost connection) | `503 {"code":"bus_unanswered","error":"envoy: the message bus did not answer: the listener could not probe the relay subject of session <id>: <reason>"}` with `Retry-After: 1`, recorded `bus_unavailable`; nothing is stored, handed off or woken, since the listener cannot tell whether the session runs (`probeUnread`) |
| The store has no entry within the gone horizon (`nats.ErrKeyNotFound`, or an entry past it), no plugin of a session the known-session store holds a record of answered its probe nor did that probe fail (the rows above), the Legion agent registry names the session, and the session's project last stated `answering: true` (`handOffToLegion`, `cmd/listener/legion_handoff.go`) | `200`, `recipient` the session, `recipient_state` `gone`, an empty `state` and no `last_seen` (`handoffSendResponse`); the message is stored for no session, and the listener raises no wake report. The listener hands the message to the stopped Legion agent's daemon on `notifications.legion.<legion_project>.agents.<session>`, and that daemon decides whether the message wakes the agent. This row applies only while the session's project answers. While it applies, it takes precedence over four rows below, each of which a target with no entry within the gone horizon can get without the hand-off: the known-session row, the `404` row, the `403` row for the frame's `delivery.mode`, and the `503` row for an agent subject that the deployed stream does not capture (`bus.ErrSubjectNotDeployed`). While the deployed stream does not capture the hand-off subject itself, as when a hub move's quiesce narrows `notifications.legion.>`, as a read of its subjects made for the hand-off's publish confirms, the hand-off sends nothing (`bus.Client.PublishRetained`), and the send gets the not-sent `503` row below, recorded `subject_not_deployed`, which costs the sender nothing; the same send, made again, is handed off once the stream captures the subject again, which its own read finds. The listener decides the hand-off before it stores the message for the known-session record (`sendHandler`). A `connected_only` send, a body that carries `"handoff": false` and a send whose `source` is `envoy` are never handed off. A send that names its `idempotency_key` is handed off, by this route or by the role route once its role's claim has moved, under the one message id its copy would be stored under on the agent subject, and its retry asks the stream what that id stored before any probe or decision, so, while every attempt reaches a build that makes this lookup ("Session state" above names the upgrade's exception), one message takes one destination: the retry is answered the copy the first send left, the stored copy or the hand-off, with `duplicate: true`, and nothing more is stored or handed off |
| The store has no entry within the gone horizon (`nats.ErrKeyNotFound`, or an entry past it), the known-session store holds a record of the session, and its probe met silence or no responders | `200`, `state` `stopped`, `recipient_state` `gone` and `last_seen` the entry's for an entry past the horizon, else the record's `last_seen`, which the session reaper sets to the session's last heartbeat before it deletes the entry where the record's scope covers that registration, and otherwise leaves at the record's own, both from the snapshot the private rule judged (`recordedLastSeen`), and shown only to a caller the record's own scope shows it to; the message is stored, and the session gets it from its own consumer if it runs again under the same id within 72 hours |
| The store has no entry within the gone horizon, or one that says that another path serves the session, and the record of its moves or its last list entry in the notification stream says that the native path serves it (`nativeRecipients`, `cmd/listener/native_recipient.go`); the relay subject is not probed | `200`; the message is stored for the session and never handed to its Legion daemon. `state` is `connected` and `recipient_state` `live` where the session, or the one at the end of its handovers, has a fresh presence, and no wake is raised. Else, and where nobody can say whether the session runs, `state` is `stopped`, `recipient_state` is `gone`, and the session is woken: the wake names the session at the end of its handovers, or the one that the sender wrote to where these cannot be read. A last list entry that ended by `move` says that this listener's path serves the session, and the other rows hold |
| As in the row above, and the listener cannot read which path serves a session that the known-session store holds no record of, or the request set `connected_only` and nobody can say whether the session runs: its presence cannot be read, or it is old or missing while the read service's own record does not show that the service was running (`presence.ServiceRecord.AbsenceKnown`) | `503` with code `bus_unanswered` and `Retry-After: 1`; nothing is stored, handed off or woken. A session that the caller may not see gets the same answer as one that the listener does not know |
| The target is not connected now (`sessionVerdict.connected`): stopped (the `stopped` row above), its entry stands and its probe met no responders, or it runs with no entry and its record declares no delivery mode - none of its capabilities is `aside`, `btw` or `steer` (`listenerwire.DeclaresDeliveryMode`), so no capabilities at all and `["send","subscribe"]` alike - so a model or effort switch is never stored for it; and the request set `connected_only` | `409 {"error":"the session is stopped"}`, recorded `session_stopped`, with nothing stored, in the same words whichever way it is not connected, since Dispatch's contract names them for every `connected_only` refusal. No other state is refused |
| Neither store knows the session (no entry within the gone horizon, no record and no list entry in the notification stream, which also covers a session id no session can register under) | `404 {"error":"no live session <id>"}` |
| The store read did not answer (its second ran out, or the read failed any other way) | `503 {"code":"bus_unanswered","error":"envoy: the message bus did not answer: <reason>"}` with `Retry-After: 1` |
| The target's entry, or for a target with no entry its known-session record when that record carries capabilities, does not advertise the frame's `delivery.mode`, or that mode cannot be read unambiguously. A record that carries none takes any mode, whether the probe finds the session stopped or running: the message is stored, a stopped session judges it once its next registration declares what it takes, and a running one registers again within a heartbeat, after which its entry judges every send (`recordDeliveryModeVerdict`); an entry that advertises none refuses every mode | `403` naming the session, and the mode when it could be read |
| The request body is longer than 4 MiB, the `/v1` body limit | `413 {"error":"body too large: the limit is 4194304 bytes (4 MiB)"}`, recorded `too_large`, with nothing read past the limit and nothing stored (see “Request body limits”) |
| The message is past the server's max payload, its headers included: the envelope as the route built it, with the message id header its stored publish carries, or alone on a role topic, which the stream does not store. Both routes check it once the request's own field, source and principal checks pass and before the sender limit, so before any store read, probe, role resolution, wake report, keep or hand-off (`firstCopyTooLarge`, `bus.Client.TooLargeToPublishAs`). A message of Dispatch, which is one under the source `dispatch` or marked with a `role`, is held here to this bound alone, always with a message id header, and it must leave 8 KiB of the max payload free (`bus.Client.FirstCopyTooLarge`, `native.OriginHeaderRoomBytes`), so that a later copy of it has room for its origin header | `413` naming `a message of <n> bytes, its headers included, against the server's max payload of <m> bytes`, and for a message of Dispatch the bytes that it must leave free, with no `Retry-After`, recorded `too_large`, with nothing read, reported or stored. Dispatch sends such a message once more, with its payload left out ("Dispatch's stand-in", below) |
| The message is within the max payload, and its relay frame, the envelope with the most bytes the relay's headers can take (`bus.RelayFrameHeaderBytes`: 264 bytes and the subject's length), is not: a send to a session's own subject, a publish on a topic the stream stores, and a role send's forward to a live holder's agent subject (`ownTopicTooLarge`, the one rule `bus.Client.TooLargeToPublishAs` and `publishJetStream` share, and `bus.Client.RelayFrameTooLarge`) | `413` naming `a message of <n> bytes, which reaches a session in a relay frame of <f> bytes with the relay's headers, against the server's max payload of <m> bytes`, with no `Retry-After`, recorded `too_large` |
| The message passes the route's check and is past one of those bounds only at a later send: with the sender stamp or the epoch of the role's holder, which the listener adds after the check, with the four headers of a direct message that records its first handling or with the headers of its keep (`bus.Client.PublishEnrolledDirectSend` and `bus.Client.PublishAckAsKeptFor`, which hold a message of Dispatch to the 8 KiB too), as a role forward under its own message id and keep headers, as a role-marked send stored on its target's own subject, whose frame's room the route leaves to that store, or as a keep under its own headers | The `413` of the bound it passed, from that send's own check before it sends anything (`publishJetStream`, `bus.Client.RelayFrameTooLarge`), once the route's reads are done. Without a key, another sender's message for a role no live session holds is held to the max payload alone, since no holder's subject is known. A message of Dispatch for such a role is held to the bound that leaves 8 KiB free, which the route checks first (`bus.Client.FirstCopyTooLarge`, above). A keep that fits is the `202` kept, and its kept copy reaches the role's next holder whole or as the relay's notice ("A frame too large to publish" under "Runtime shape"). With a key, admission also checks the predictable takeover copy before accepting the keep |
| The publish is refused for its subject or key (`bus.ErrRefused`) | `400` naming the refusal, with no `Retry-After` |
| The stream refuses the publish because it holds its byte limit (`bus.ErrStreamFull`) | `503 {"code":"stream_full","error":"envoy: the message bus refused the message because its stream is full: <reason>"}` with `Retry-After: 1`, recorded `stream_full` |
| The stream answers the publish as a duplicate of another request's copy (a repeat under the same key), and the listener reads that copy back at the sequence the verdict named | `200` as the rows above, with `duplicate: true` and an answer read from the stored copy (`publishHeld`, `cmd/listener/stored_copy.go`), which for a message to a session can lie on its agent subject or on Dispatch's form for it, since both are stored under one message id (`readCopyAt`): the copy's envelope whole (its `event_id`, `issued_at` and body) to the request's own copy and to the copy's own sender (the same `source` and the `source_session` the copy names, and, where the request presents a broker token, the session it proves) that may see that session and read the topic the copy names (a copy that names no session is whole to its own request and, of the callers that may read that topic, to three that repeat it: a Legion daemon proven by its token, under a daemon's key and with the same message, unless the copy's `sender` names another daemon (`senderOf`, `cmd/listener/stored_copy.go`); a session that names none either and whose send the role service hands over, with the same message under another key; and Dispatch, for its own message in a send that the role service hands over (`passedRepeat`, `cmd/listener/role_pass_send.go`); a copy that names the daemon's session is whole to that daemon only for the same message; and to a session whose send the role service hands over, its own copy is whole only for the same message); to the copy's own sender that may not see the session, such as one that never registered, the request's own envelope with the copy's `event_id`, times and `expects_reply`, where both have the same `payload_summary` and `payload` and the same topic, or the same role; to anyone else, and to that sender for other words or another role, where the request names `Envoy-Reads: key-taken` (`listenerwire.ReadsHeader`), only the copy's `event_id`, times, `dedupe_key` and `expects_reply` with the request's own `topic`, and otherwise the envelope the listener built for the request (`requestSender.answer`); the record line names the copy's `event_id` and the request's own sender; a verdict on a resend (`bus.StoredAck.Resent`: the bus's own after the connection's loss took the first send's answer, or one `publishPastInProcess` made after an unanswered send was refused as still in process) that names this request's first send is answered as a new copy, with no `duplicate`; a role send's repeat from a session that has since taken the role, which forwards nothing, is answered from the forward this listener's record names for the earlier holder for the same request (`settledBeforeForward`): the record is the listener's own and lasts 10 minutes; a repeat after that or on another listener answers its own new envelope |
| The stream answers the publish as a duplicate, and the copy cannot be read back: the read fails or does not answer, the verdict names sequence 0, or that sequence no longer holds a copy with the request's dedupe key on a subject that the copy can lie on (the row above). A keep that the stream has once answered as a duplicate is refused after that only for its size (`storeKeptRoleCopy`): it ends here when the read of its copy or of the lane's cursor fails, and when that copy has ended and the keep's next publish fails for a reason other than its size | `503 {"code":"stored_copy_unread","error":"envoy: the stream already knows this message's id, and no stored copy of it was read: try the same request again"}` with `Retry-After: 1` and no envelope, recorded `stored_copy_unreadable`, and with `"code":"maybe_stored"` in place of `stored_copy_unread` where `bus.ErrUnacknowledged` records storage uncertainty (an earlier send of the same publish went unanswered, or a role forward acknowledged past its fence could not be read back) or an attempt of it is still in process. The response names no stored subject or key. The server log retains the full original cause, in the request record or a separate warning when the answer hides a holder. The same request again gets the copy once it can be read, or is kept anew where that copy has ended |
| The server denies the publish under this listener's own grant (`bus.ErrPublishDenied`), and none of the three exceptions below holds | `403 {"error":"envoy: the message bus denied the publish under this listener's own permissions: <reason>"}` with no `Retry-After`, recorded `publish_denied` (below) |
| NATS was reconnecting and the publish waited for the connection until the budget ended (`bus.ErrReconnecting`) before it sent anything | `503 {"code":"bus_unanswered","error":"envoy: the message bus did not answer: <reason>"}` with `Retry-After: 1`, whose reason says `bus: NATS is reconnecting`; nothing was sent, and nothing is sent later |
| The publish was sent and no acknowledgement arrived: the budget ended first, or the connection's loss took the answer and the resend's too, or came too near the budget's end for a resend, or NATS denied the resend, whose error then holds `bus.ErrPublishDenied` too, or a reply came that is no stream answer (`nats.ErrInvalidJSAck`), which starts no resend (`bus.ErrUnacknowledged`) | `503 {"error":"envoy: the message bus did not answer: <reason>","code":"maybe_stored"}` with `Retry-After: 1`. A send whose answer the connection's loss took on a running client is sent again under the same `Nats-Msg-Id` once the connection is back (`bus.Reconnected`), so the stream keeps one copy, and the route answers that resend's acknowledgement, marked `Resent`, as the rows above. A retry under the same event-naming key answers the stored copy with `duplicate: true` if the first send landed, or stores the first copy otherwise. The failed send does not increment `envoy_sends_unresponsive_total`; its retry increments it only for a successful nonduplicate send to an unresponsive session |
| A clustered stream refuses the publish because an earlier publish under the same message id is still in process (`bus.ErrDuplicateInProcess`) | The listener publishes again every 50 ms until the stream names the earlier copy, and answers that copy as the duplicate rows above do (`publishPastInProcess`, `publishHeld`); a request whose budget ends first gets `503 {"error":"envoy: an earlier attempt of this message is still being stored: <reason>","code":"maybe_stored"}` with `Retry-After: 1`, recorded `earlier_attempt_in_process`, which costs its sender nothing unless a send of its own went out unanswered |
| The deployed stream does not capture the subject the send is published on, a subject this build stores, as during a hub move's quiesce, as a read of its subjects made for the request confirms (`bus.ErrSubjectNotDeployed`; a read that cannot be made refuses nothing): the target's agent subject, or Dispatch's form for the target where the send names a `project`; for a send the hand-off row above takes, the hand-off subject `notifications.legion.<legion_project>.agents.<session>`; or, for a send marked with a `role` that the listener keeps for the role's next holder (`202` with `kept`, in the route table above), the role's kept lane `notifications.envoy.kept.role.<role>`, which the listener asks of the bus before it reports the role's wake (`keptLaneRefusal`), so a refusal found then reports no wake | `503 {"code":"not_sent","error":"envoy: the message was not sent, and may be sent again later: <reason>"}` with `Retry-After: 1`, recorded `subject_not_deployed`, with nothing sent or stored, and no charge to the sender; the prefix is `MESSAGE_NOT_SENT_PREFIX` in `packages/contracts`, which `envoy-client` reads as a message nothing stored, so the caller may send it again later; a keep on the role's kept lane that no such read confirms, whose publish then reaches JetStream because the listener holds its NATS connection or gets it back within the keep's 2 s, where no stream answers it (`keepUnanswered`), is instead the next row's `503` that says the message bus did not answer, with `Retry-After: 1`, recorded `bus_unavailable`, with nothing stored and no charge to the sender, its wake included; a keep made while the listener has no NATS connection for the whole of the keep's 2 s sends nothing, whatever the stream captures, and is the `503` that says the message bus did not answer, with `Retry-After: 1`, with its wake charged |
| Any other publish failure | `503` with code `bus_unanswered`, the prefix `envoy: the message bus did not answer` and `Retry-After: 1`, carrying the bus's own reason |
| Before the store read, the sending agent session's count under the operator's sender limit holds no message (below) | `429` with `Retry-After`, recorded `sender_rate_limited`, with nothing read, reported or stored |
| Before that count, a listener with a report keeper is past the point of its stop where it waits for the requests that can still raise a report (`admitReports`) | `503 {"code":"listener_stopping","error":"envoy: the message was not sent, and may be sent again later: the listener is stopping"}` with `Retry-After: 1`, recorded `listener_stopping`, with nothing charged, reported or stored |

Both routes hold the message to the max payload every send of their bus client is held to (`bus.Client.TooLargeToPublishAs`, or `bus.Client.FirstCopyTooLarge` for a message of Dispatch or for a role, then `measured` and `payloadLimit` in `internal/bus/payload_size.go`): the installed connection's own answer, read within `ConnLockWait` (100 ms) under `context.Background()` rather than the route's deadline, or the last limit that connection reported where a reconnect or a write holds nats.go's connection lock past that wait.
So a message past that limit is the `413` above whatever is left of the route's deadline and while the lock is held, and a last reported limit left below the connection's own refuses nothing while the connection answers its read.
Only a client that knows no max payload yet (0, before its first connection) refuses nothing there, and the route goes on to its usual answers.
The check sends nothing, and a message it refuses is refused before the sender limit or any bus request.
On the publish route it follows the role-lane project check and precedes the read of the deployed stream's subjects.

With `ENVOY_LISTENER_FINISHED_BODY_LIMIT=1` (off by default) both routes also judge a message by its finished body: the envelope as the stream stores it but without `github_body`, which no copy carries, encoded again as one JSON string, the form in which a copy's body and the read service's answer carry it to a reader, where a quotation mark of the text counts four times (`copyrules.FinishedBody`).
A message over 1,000,000 bytes in that form is refused `413`, recorded `too_large` and counted once in `envoy_listener_finished_body_refused_total`, separately from a refusal of the server's payload limit.
The initial check precedes sender admission and bus requests; later checks follow sender-stamp reads and may follow a stopped target's wake.
A live role send measures the actual forward, including its dedupe prefix and holder epoch, immediately before publication.
A kept forward is measured at HTTP admission in the form its drain builds (`roleForward.forwarded`), once with the prefixed key and once for each holder its `mention_dedupe_keys` names, with the widest epoch and time it can be given, since its eventual holder and store time are not known yet; the contracts bound no mention key's length, so the item's own keys are the longest any holder could get.
A hand-off to a stopped agent's daemon measures its stamped envelope too.
The server's max-payload checks remain alongside these checks, including the real message-id header for keyed sends and each later send's own check (`checkSend`, `ownTopicTooLarge`, `bus.Client.RelayFrameTooLarge`).

A target whose entry the store holds within the gone horizon is resolved whatever its state, so a
send to an `unresponsive` session is published to its inbox and waits there for it. A target the
private-project rule hides is answered as a session no listener has heard of would be, `404`, or
the same `503` where a store does not answer: its known-session record decides no row above, its
relay subject is not probed, and no copy that an earlier attempt stored under the request's key
answers it (`soughtSession`). Otherwise the `404` is only a target with no entry within the gone
horizon and no known-session record. It reports that target's `state` as `gone`, and its
`last_seen` while the registry can still name it (the session TTL and its last-seen retention past
the last registration, 4 hours at the defaults: the time its `seen.` record in `envoy_last_seen`
gives, or this listener's own on a listener that has not opened that bucket), and only where the
private-project rule shows the caller the registration that time is of. The entry of that
registration that the registry still holds decides, and a session it holds no entry of, one that
lapsed before this listener started say, counts as one the rule may hide
(`session.SessionRegistry.LastSeenEntry`); otherwise the answer leaves `last_seen` out. It leaves
`last_seen` out too where neither an entry nor a record places the target and the private rule may
hide a session from the caller. So a caller never reads a refusal as the end of a session that is
merely quiet.
A listener with no known-session store, or whose grant does not open its bucket yet, holds no
records, so a target with no entry within the gone horizon gets the `404` there. While the copy of an
opened bucket cannot be served (its first read not complete, or past its stale bound), nobody knows
which sessions have a record, so such a target gets a `503`. One whose entry stands is still judged
by its probe, as above.

`POST /v1/messages/publish` answers the publish of a topic the stream captures that failed, and a
role send's first role-holder resolution that did not answer, exactly the same way; that
resolution (the claim read and the holder's session read; it writes nothing to the role bucket, so
a holder it finds past the live window keeps its claim) runs
inside the same 3.5 s budget, and one the budget runs out on is that 503 too, naming the call that
did not answer. Its 400s and its 403 for a denied publish are unchanged, and its 413 for a message
past the server's max payload comes before the role-holder resolution, the sender limit and the
publish, as the send route's does. Its role 404s
(`unclaimed`, `holder_lapsed`) keep their bodies, and a role send gives one only when the listener
kept nothing: the request sent `keep: false`; no session can take the role (`roles.Keepable`), since
no claim can ever name its token, or nobody holds it and its name is longer than a new claim takes;
or the keep itself failed with an error that proves that it stored nothing
(`keepStoredNothing`): the bus or a full stream refused it, the grant denied it, or it never left.
Any other failed keep is a `503` of the table.
The send route refuses a send marked with a role that no session can take with `400` naming `role`:
before it looks for a holder where no claim can ever name the token, and otherwise only once it found
that nobody holds the role and no Legion daemon took the send. A keep the bus refuses for
its size is no such 404 but the table's `413`. That holds too where the stream already knew the message and its
copy was handed over or has ended: the `413` then says both, since no retry of that message can fit. A keep that may have stored the copy, since its
publish went out and was never acknowledged or an earlier attempt of it is still in process, is the
table's `503` with `code: "maybe_stored"`, also when a later attempt of it was denied or too large,
as on the send route (`roleSend.keepFailed`). A keep that
the stream answered as a duplicate and whose copy was not read back is the table's `503` for an
unread copy, on both routes. It is recorded `stored_copy_unreadable` and raises no refusal exception,
since the copy can still wait for the role's next holder, and its wake costs the sender one. A role send
whose message the listener kept answers `202` instead, both for a role nobody claims and for a claim whose holder
is not live. Two keeps that stored nothing are no such 404 either. A keep the bus refuses before it sends anything,
because the deployed stream does not capture the role's kept lane
`notifications.envoy.kept.role.<role>` (`bus.ErrSubjectNotDeployed`), as during a hub move's
quiesce, as a read of its subjects made for the request confirms, is the send route's not-sent
`503` with `Retry-After: 1`, recorded `subject_not_deployed`. The route asks the bus before it
reports the role's wake (`keptLaneRefusal`), so such a refusal reports no wake; a narrowing the
stream takes after that question and before the keep's publish is refused by the publish itself,
on a read of its own (`bus.Client.PublishStoredAck`), after the wake. A keep whose publish
reaches JetStream, where no stream answers it, because the stream does not capture the lane and no
read made for the request confirms that (`keepUnanswered`), is the `503` with `Retry-After: 1`
whose error begins `envoy: the message bus did not answer`, recorded `bus_unavailable`; its
publish reaches JetStream when the listener holds its NATS connection, or gets it back within the
keep's 2 s, and the subjects the listener holds still capture the lane or the read cannot be made.
Neither keeps anything or raises a refusal exception, and neither costs the sender anything, a
wake reported before the keep included (`roleSend.keepFailed`, `senderCharge.keepFailed`),
unless an earlier forward of the same send failed with no refusal, which may have stored the
message, so the send costs one (`sendToRole`). A keep made while the listener has no NATS
connection for the whole of the keep's 2 s is neither: its publish waits for a reconnect and sends
nothing, whatever the stream captures, and it is a keep that failed, the 404 above with its
refusal exception, whose wake costs the sender one. A role topic's send then runs on within its own
4 s and answers its 200, 202, 403 `capability` or 504 as "Role delivery and exceptions" says.

A publish the server denies under this listener's own grant (`bus.ErrPublishDenied`) is the
table's `403` on either route, with three exceptions: an earlier attempt of it may be stored or is
still being stored (below); it is a keep whose message the stream already knew and whose copy has
ended, which is the table's `503` for an unread copy; or it is any other keep of a role publish,
which is the `404` above. A keyed publish whose lookup of its stored copy failed stored nothing, so
its denial is the `403`. A later denied lookup does not settle an earlier proposal the stream
reported in process: that lookup keeps the `503` with `maybe_stored` and outcome
`earlier_attempt_in_process`. A publish on either transport can be denied this way: a core
publish reads the denial from the connection's last error across its flush (`confirmPublished`,
`internal/bus/confirm.go`), and a JetStream publish, which the stream acknowledges with nothing
when the server refuses it, reads the violation the server reported under its own subject
(`deniedPublish`, `internal/bus/denials.go`). A connection keeps only its last error, so a request
that finds another subject's refusal there, while it waits for its answer, takes its own from the
order in which the connection read them (`refusalOrder`, `internal/bus/refusal_order.go`): one that
names its subject and came after its publish, never an older one. So a topic the stream captures is answered that 403
too, and so is `POST /v1/messages/send`, which publishes `notifications.agent.<id>` over
JetStream. That is a change for a client: such a publish and such a send were the retried `503`
with `Retry-After: 1` before, and are now a `403` with none, which
`packages/envoy-client/src/transport.ts` does not retry (it retries every status at or past 500 and
none below it).

A denial that follows an attempt the stream may hold is no such 403, which would say that nothing
was stored. It is the table's `503` with `code: "maybe_stored"` (`leavesStoreUnsettled`), on both
routes, at a keep and at a hand-off: the grant can be taken away between the two sends of one
publish whose connection was lost (`bus.sendStored`, whose error then says both), and while an
earlier attempt under the same message id is still in process (`publishPastInProcess`).

Both routes also hold each agent session to the operator's sender limit
(`cmd/listener/sender_limit.go`). `ENVOY_SENDER_MESSAGES_PER_MINUTE` is how many messages one
session may send in a minute, a whole number from 0 to 60000, and an unset rate or 0 sets no
limit. `ENVOY_SENDER_MESSAGE_BURST` is how many it may send at once, a whole number of 1 or more,
and unset it equals the rate. A burst with no rate, or any other value, stops the start with an
error that names the variable (`parseSenderLimit`). The start logs one line,
`listener sender limit: <rate> messages a minute, <burst> at once, for each agent session in this
process`, or `listener sender limit: none`. Where the rate is 1, the line reads
`1 message a minute`.

The listener keeps one count for each sending session, for both routes together
(`ratelimit.Keyed`). The count starts at the burst and gains one message every 60 seconds divided
by the rate, up to the burst. The limit is each listener pod's own: what that lets a session send
with more than one pod, and when a pod's counts are full again, is stated on the docs site's Envoy
page ("The sender limit"). The sender is the session a secrets-broker token proves, else the
request's `source_session`. Only a message whose `source` is `agent` or absent
and that has a sender is counted. So a message of Dispatch (`dispatch`) or of Envoy itself
(`envoy`) is not counted, and neither is the Legion daemon's notice, which names no sender. The
check comes after the request's own checks, the publish route's `ReachesNoSession` 400 included,
and after the route's size check (`firstCopyTooLarge`), so a
sender at its limit is told that the message is too large, not to wait; it comes before the route
reads a session, resolves a role, reports a wake or stores anything (`senderLimit.admit`).

A message that finds its count at 0 is answered `429`, recorded `sender_rate_limited`, and the
listener stores it nowhere, keeps it for no later holder of a role and reports no wake for it
(`requestRecord.refuseSenderRateLimited`). `Retry-After` gives the whole seconds, rounded up and
at least 1, until the count holds one message again (`ratelimit.Keyed.WaitAt`). The JSON body
holds `reason: "sender_rate_limited"`, `retry_after_seconds` (the same seconds),
`messages_per_minute`, `burst`, and an `error` that is the sentence `Your sending is rate limited.
This message was not sent. This listener lets one session send <rate> messages a minute and
<burst> at once. You can send it again after <seconds> seconds.` with the values filled in. Where
a value in the sentence is 1 its noun is singular: `1 message a minute`, `after 1 second`.
The Envoy client transport does not retry this response. Older Legion plugins can retry a
stuck-call notice after the delay in the response, up to three times. A broker token check has
its own `429` response with `too many access tokens checked from this address` and a log
reason of `rate_limited`.

A counted message costs its sender one where the route stores it, may have stored it or reports
a wake for it, whatever it answers (`senderCharge`). So a send to a target with no entry costs
one once the route reports its wake, and so does a send to a target the private rule hides, which
gets the same answer and reports no wake (`soughtSession`). A message the route hands to a
stopped Legion agent's daemon (`handOffToLegion`) reports no wake and costs what the hand-off's own publish stored, by the rule a
send's publish is charged by (`senderCharge.published`): one for a new copy, one for a publish
that may have stored one, nothing for a repeat the stream already held under the hand-off's
message id, and nothing for a hand-off refused before anything was sent because the deployed
stream does not capture the hand-off subject, as a read of its subjects made for the hand-off's
publish confirms (`bus.ErrSubjectNotDeployed`). A role send whose keep the bus refused before anything was sent,
because the deployed stream does not capture the role's kept lane, costs nothing, on the publish
route and for a send marked with a `role` alike, also when the refusal came after the role's wake,
and so does one whose keep reached JetStream, where no stream answered it, because no read made
for the request confirmed that, though its wake has gone out (`senderCharge.keepFailed`,
`keepUnanswered`). On the publish route either costs one after an earlier forward of the same send
that failed with no refusal, since that forward may have stored the message (`sendToRole`). A keep
made while the listener has no NATS connection for the whole of the keep's 2 s sends nothing and
costs one on both routes, since the role's wake has gone out. A role send's
`504` costs one whether or not a forward went
out, also when the window ended before the first forward (`roleSend.timedOut`), and so does its
`503` for a window that ended with its forward in process (`roleSend.maybeStored`). A role send
costs one for a forward the stream confirmed, also one it answered as a duplicate. A `503` after
the listener sent the message to the stream and the write's acknowledgement did not arrive in time,
or the connection's loss took it and the resend's too, costs one too (`bus.ErrUnacknowledged`,
`senderCharge.published`), since the stream may hold it. The send and topic-publish routes answer
that `503` with `code: "maybe_stored"` and `Retry-After: 1`, as the route table above states.
A refusal before any store or wake report, such as a `400`, `403`, `413` or a `503` before the
listener sent anything, one while it waits for NATS to reconnect among them, costs nothing. A
repeat the listener recognises costs nothing too: the stream's `duplicate` answer to a send or a
topic publish, and a role send's repeat of a kept copy (`keptRoleCopy.repeat`) or of a forward in
the receiving pod's own 10-minute record. So does an echo, a role message from the session that
holds the role. A `duplicate` that answers a resend (`bus.StoredAck.Resent`) is no such repeat,
since the first send may have stored the copy it names, so it costs one: the bus's own resend after
the connection's loss took its first send's answer, and a publish the listener makes again after an
unanswered send was refused as still in process (`publishPastInProcess`). A keep's own unanswered
send may have stored the copy a later duplicate names, so the keep reads that copy's event id
before it calls it a repeat. A role send's echo, repeat or `403` costs nothing only while the send
has made no forward. After an earlier forward of the same send it costs one, as any answer then
does, since that forward may have stored the message. A repeat that finds the count at 0 is refused
as a new message is, because the check comes first.

A role-holder read that did not answer, within its cap or the 3.5 s budget, is the bus-unavailable
503 above with `Retry-After: 1`, naming the call, on the publish route and on
`GET /v1/roles/<role>` alike, and a key NATS refuses keeps its 413 or 400. Where the read that did
not answer is the one of the holder's session, the 503 of both routes, of a soft
`POST /v1/roles/set` and of a send Dispatch marks with the role names the role alone, with no
session id and no `holder_epoch`, to every caller, since that read is also the one that would tell
whether the caller may see the holder; the listener's log line names the holder (`unresolvedHolder`).
A marked send whose target holds the role first reads that target's session, as any send does, and
the 503 of that read can name the target, which the request gave.
The forward loop of a publish is the exception. It tries a look-up that fails again until its window
ends, and then answers the 504, or the 503 with the code `maybe_stored`, of "Role delivery and
exceptions" (`roleSend.windowEnded`). Once a forward of the publish may be stored, it answers that
503 also where the look-up that confirms that the role has no holder fails (`roleSend.refuse`). Each
of the two can name the holder, to a caller that may see it.
Once `GET /v1/roles/<role>`, `POST /v1/roles/set` or `POST /v1/roles/set-if-holder` has read the
claim, each answer of a failure names at most the role, whatever its status, for the same reason,
and the listener's log line has the session and the cause: where the listener cannot check whether
the caller may see the holder, which the answer says of the role (`writeHolderUnchecked`), and, with
`hideClaimant`, where the claim stands and the claimant's credential or scope was not recorded, both
of which the answer says, and where the role's topic was not written on the claimant's interest
record or not taken back (`store.ClaimantRowError`). Two failures of the check whether the caller
may see the holder keep an answer that names no role either: `private_projects_unknown`, for which
no log line names the holder, and an edge listener's read of the holder's stored session, whose log
line names the session and not the role (`edgeScope.confirmUnanswered`). The 404 for a lapsed holder
and a claim's 409 are no such failure: each names the holder, with the claim's `holder_epoch` where
it has one, to a caller that may see that holder.
On the publish route and on `GET /v1/roles/<role>` a
claim record no read can decode (`store.ErrMalformedRoleClaim`: one naming no holder, or JSON that
is not a claim) is `500 {"error":"envoy: the claim record of role <role> is unreadable: <reason>"}`
with no `Retry-After` (`writeRoleClaimUnreadable`), recorded `role_claim_unreadable` on a publish:
the bus answered, and a retry reads the same record. One resolution is one claim read: neither
route retries, because a holder that stopped answering keeps its claim and there is no release for
a second read to see past. `store.Registry` bounds that claim read by the caller's context itself
(`RoleClaim`), since nats.go's KV calls take none.

A send and a publish enrich the envelope's `sender` from the sender's interest record and session entry (`senderStamp`, `cmd/listener/sender_stamp.go`), with metadata filtered before storage by the destination's allowed private projects.
A project topic or role allows its project.
A direct agent destination allows the projects that `mailScope` returns for the target's entry at send time.
With no current mail scope, the direct message still arrives but allows no private sender metadata.
A stopped Legion agent's handoff is stored on its project's subject and uses that subject's scope.
Public and team topics and public roles allow no private project.
Private roles outside that set are omitted, and a sender whose projects are all private and outside it is stored as its session id without title, machine or directory.
An unusable private-project list also leaves only the session id.
The publisher's HTTP response applies its own caller check independently; authored text is unchanged.
Each redelivery, role forward and socket delivery carries the stored stamp without a new decision at each reader.
A handover to a role's next holder and a stopped Legion agent's handoff store a copy of their own, and reduce its stamp again for that destination (`reduceSenderStamp`).
Interest and session cache misses share one second (`senderStampReadTimeout`), while `store.Registry.Get` also bounds the bucket read itself.
The machine and directory come from the interest record, then from the session entry if the record cannot be read; if neither answers in that window, those fields are omitted.
The stamp's roles come from the claims view; an incomplete view (`store.ErrRoleViewNotReady`) leaves roles out while sending continues.

A publish whose caller's context has already ended puts nothing on the wire; on these two routes it
is answered the 503 above, with one exception. The route's size check
(`refuseTooLargeToPublish`, then `measured` and `payloadLimit`) and every send's own
(`checkSend`, `internal/bus/payload_size.go`) read the max payload before the send and before any
context check, within `ConnLockWait`, and fall back to the last limit the connection reported when
that read does not answer. A message past that limit is answered the 413 above (`bus.ErrTooLarge`)
whatever its context holds; a fitting message, or any message while the client knows no max
payload yet, is answered the 503. A role send's forward, published as a core message whose reply
carries the stream's acknowledgement, checks its context
immediately before it publishes (`publishConfirmed`, `internal/bus/confirm.go`): one check sees
both a spent deadline and a cancel while the deadline is still ahead, so a cancel during a wait for
a reconnect sends nothing (a cancel after that check cannot be undone); the
JetStream path has no check of its own and relies on nats.go's, whose request returns the context's
error before it sends anything. It matters because a route's reads run before its publish under the
same deadline, and one that answers just as the deadline ends leaves the publish none: a core
subject has no duplicate window, and the client retries every 5xx
(`packages/envoy-client/src/transport.ts`), so a message emitted behind a failure answer would
reach its subscriber twice.

Each answered send or publish has one caller record, at INFO when accepted and WARN when refused.
The `listener send` record names its `target_session`.
The `listener publish` record names its `topic`.
Both record a request ID, the route, the credential class, the verified principal, the peer address, the source and source session, and the answer's outcome and status.
A send that names a role also records that role.
The principal is the broker session, Kubernetes service-account subject, or Google service-account address that authentication verified.
There is no verified principal for a shared token or an unauthenticated request.
The peer is the socket peer, except on `ENVOY_PROXY_PORT`, where the required PROXY header supplies the peer, and from a forwarding proxy (`ENVOY_TRUSTED_PROXY_RANGES`, and Google's front ends at an edge listener), where it is the client address the proxy appended to `X-Forwarded-For`.
A request the listener answers before it reads that address, such as the `503` of a starting listener, and the `400` of a request from such a proxy without that address, name the socket peer.
The record adds no credential or envelope body fields.
For `stored_copy_unreadable`, the server log retains the complete stored-read cause, which can name stored subjects and keys.
When the answer hides a holder, a separate warning retains that cause and the request record's `error` field contains only safe text.
The `event_id` of an accepted repeat is the stored copy's, whatever its answer carries.
The `holder` field names a holder where the role topic resolved one.
The `outcome` for a handler response is one of `accepted`, `invalid_request`, `too_large`,
`bus_unavailable`, `stream_full`, `stored_copy_unreadable`, `earlier_attempt_in_process`,
`subject_not_deployed`, `listener_stopping` and `sender_rate_limited`, plus `no_live_session` for send,
`session_stopped` for a `connected_only` send whose target is stopped and for a `connected_only`
role publish or role-marked send that no live session takes, `capability_refused` for send and a role send,
`publish_denied` for send and publish alike, since a publish on either transport can be denied,
and `role_unclaimed`, `role_lapsed`, `role_claim_unreadable`, `forward_unsettled`,
`forward_key_conflict`, `delivery_failed`, `role_message_ended`, `role_pass_busy` and `role_pass_unavailable` for publish.
`role_message_ended` is the `410` for the repeat of a message that the role service kept and that ended unread.
`role_pass_busy` and `role_pass_unavailable` are for a role send that the role service hands over, and mean what the answer's code of the same name means.
An unconfirmed forward whose window ends while it is still in process is `earlier_attempt_in_process`.
A kept role message records `accepted` because the listener answers 202.
`role_unclaimed` and `role_lapsed` name sends that the listener could not keep or deliver.
`role_no_source_session` names a publish or role-marked send that named no source session and was not kept.

A send that the role service hands over gets a record too, with `credential` `role_pass`, and its `outcome` is one of publish's.
A `role_pass_unavailable` refusal names no caller in it: the message came, or can have come, over a server that asks its clients for no credential, so nobody has proven the caller that it states.

Only requests for the send and publish routes get caller records. The record uses the canonical
route when a request escapes a byte within a path segment. An escaped slash is not a separator.

Responses before the message handler name no admitting credential or verified principal:

| Outcome | Response before the handler |
| --- | --- |
| `invalid_request` | 400 for invalid edge forwarding, 415 for missing or invalid JSON content type, or 421 for a Host the listener does not serve |
| `auth_refused` | 401 or 403 when authentication does not admit the caller |
| `auth_unavailable` | 503 when the listener cannot complete credential verification |
| `auth_rate_limited` | 429 when the broker token check reaches its rate limit |
| `starting` | 503 from the closed startup gate, which also logs the refusal separately |
| `pre_handler_response` | Any other status before the handler, recorded without assigning an authentication failure |

The line of a message the sender limit refused, and of each message that cost its sender one, also carries `sender`, the session the limit counted.
No other line of the listener carries that field.

`envoy_listener_durable_outcomes_total` counts the outcome for each recipient of each delivery of the machine's durable and of each role send, labelled `delivery_status`.
It counts no receipt: a role forward counts `delivered` once the stream stored it, and a session's own receipts count in `envoy_session_delivery_outcomes_total` ("Delivery and traffic series", below).

| `delivery_status` | Outcome it counts |
| --- | --- |
| `delivered` | A role forward the stream acknowledged storing for its holder |
| `skipped` | Nothing to deliver: the session's own consumer holds the message and the relay of that consumer delivers it, a message on a session's agent subject that the session's consumer took (read at the delivery after the listener's hold) or that no consumer of the session holds, a message on a followed topic that the stream stored before the session's own consumer starts, which an INFO line names with both sequences at each delivery, the durable's subject matches no session of this machine, a role message would echo back to the session that holds the role, a role message was published on a subject that holds a literal `*` or `>`, or a message's envelope names another topic or a role that the subject it is stored on does not (`forged_topic`); the last two end with a WARN line |
| `dedupe` | A repeat the delivery ledger every pod of the machine shares recognised as already delivered, or as already attempted by this process |
| `deferred` | A pair the delivery ledger holds another pod's attempt for, which may still be delivering it: the durable lane retries the message once that attempt can be taken over, and a core lane, which retries nothing, skips it |
| `kept` | A role message no live holder could take, kept for one hour for the next session to hold the role live, and dropped at the end of that hour if none does |
| `failed` | The delivery, the role forward, or the delivery-mode guard before either, failed |
| `handed_off` | A message the listener handed to a stopped Legion agent's daemon instead of a session: a message on the agent subject of a session with no record (`offerAgentDeliveryToLegion`), and a role publish whose role has no live holder (`roleSend.noHolder`) |
| `wake_reported` | A message on the agent subject of a session with no record, or one the listener held for the session's consumer that the consumer did not take, once the stream stored the session's wake report, both its copies where the session's project is known ("Wake subjects" below), and the listener acknowledged the message. A report the stream never stored is the WARN `listener agent wake not stored`, which no label counts |
| `unresponsive` | A message on a topic that an `unresponsive` session's interest row names, which `envoy_fanout_unresponsive_skipped_total` counts too: nothing is pushed to that session and nothing failed, since its own consumer holds the message and its relay delivers it when the session answers again |
| `wake_left_to_shared` | A message an edge listener's durable delivers on the agent subject of a session with no record: the edge's grant may not publish the wake topic, so it reports no wake and acknowledges the message, and the shared listeners, which read the same message from their own durables, report the wake, also where the session's interest row names the edge |

`envoy_delivery_duration_seconds` carries the same label for the attempts it times.

A session's `done` acknowledges the message on the session's own consumer, and never on the listener's durable, so a listener that starts again reads each copy its durable still holds, one that the session took included.
For a message on a followed topic, the listener compares the copy with the session's record and pushes nothing itself.
Where the record does not say that the session's consumer relays the message, the listener acts on the reason (`session.Resolve`).

A message below the consumer start in the record, on a topic that the deployed stream captures, is skipped for that session: the recipient counts `skipped`, and the INFO line `listener skipped a message stored before the session's consumer starts` gives both sequences.
The record does not say why the message is below it: for example, the session took the message from an earlier consumer, its first consumer started after the message, or its consumer was made again below the recorded start and still delivers the message.
The consumer's acknowledgement floor does not settle it either: a new consumer's floor is the sequence before its start, whatever the session took.

For each other reason the recipient counts `failed`, and the ERROR line `listener delivery failed` gives the reason in `error`:

| `error` begins | Meaning | Copy |
| --- | --- | --- |
| `no session record` | The listener holds no record of the session | Not sent back for this recipient |
| `the session record names no consumer delivery` | The record names no consumer that relays the session's messages | Sent back |
| `the deployed stream does not capture the topic` | No session consumer relays the topic | Sent back |

A copy sent back returns after 30 s (`durableRetryDelay`), until the handler's last try, and the listener compares it with the record again, since a registration can rewrite the record.

## Delivery and traffic series

These series count what each delivery to a session came to, from the frame the listener sends to the session's receipt, and the registrations the listener refused.
The listener (`cmd/listener`) serves its series on `/metrics`, and the delivery probe (`cmd/envoy-probe`) serves its own on the address `ENVOY_PROBE_METRICS_ADDR` names.
Each outcome `envoy_session_delivery_outcomes_total` counts also writes an `envoy.delivery` line at the same place ("Event lines", below), so a reading compares the counter's growth with those lines for each replica and minute, where a line with `messages` counts as that many.
No label holds a session id, a role name or a topic: each label below, except `envoy_listener_durable_outcomes_total`'s `delivery_status`, takes its values from a fixed list in code, which holds `other` for a value outside it, and a counter with such a label serves each value of its list at 0 from the program's start.
A fleet reading adds the listeners' counters and each gauge the table reads by "sum", and takes the largest of each gauge it reads by "maximum".

| Series | Program | Type | Labels and values | What it counts | Fleet reading |
| --- | --- | --- | --- | --- | --- |
| `envoy_session_delivery_outcomes_total` | listener | counter | `outcome`: `sent`, `received`, `done`, `nak`, `redelivered`, `refused`, `expired`, `dead_letter`, `gap` | each outcome of the listener's deliveries to sessions, by the rule of its row ("Outcomes", below); `received` is the delivered count | sum |
| `envoy_session_delivery_refusals_total` | listener | counter | `reason`: `too_large`, `forged_source`, `topic_mismatch`, `not_in_project`, `project_not_held`, `ambiguous_key`, `prototype_key`, `dispatch_project_unread`, `answer_unknown`, `private_project_not_named`, `frame_unread`, `another_session_form`, `session_list`, `forged_topic`, `lane_header_block`, `lane_direct_get`, `lane_message_id`, `other` | each `refused`, by the reason of its first refusal | sum |
| `envoy_session_delivery_expiries_total` | listener | counter | `reason`: `kept_hour`, `stream_removed`, `session_gone`, `other` | each `expired`, by its reason ("Expiries", below) | sum |
| `envoy_session_delivery_handover_receipts_total` | listener | counter | none | first receipts of a relay at or below its boundary H ("Receipts and the boundary", below) | sum |
| `envoy_session_delivery_open_receipts_total` | listener | counter | none | receipts a relay took and saw no completion for, counted when the relay ends; a run that a new run replaces adds nothing | sum |
| `envoy_session_delivery_open_receipts` | listener | gauge | none | the open receipts of this listener's relays now | sum |
| `envoy_session_delivery_history_evicted_total` | listener | counter | none | messages a relay acknowledged without a completion and then forgot at its record's limit ("What the record holds", below) | sum |
| `envoy_session_relay_moves_total` | listener | counter | `kind`: `machine`, `binding`, `other` | relay starts that take a session over from another listener ("Moves", below) | sum |
| `envoy_session_delivery_awaiting_receipt` | listener | gauge | none | distinct stored messages a run owes ("Open receipts", below) with no receipt yet | sum |
| `envoy_session_delivery_owed_oldest_seconds` | listener | gauge | `recipient_state`: `live`, `unresponsive` | the age of the oldest stored message a run owes with no completion, by the state of the session it is owed to | maximum |
| `envoy_session_delivery_presence_backlog` | listener | gauge | none | owed messages whose presence in the stream the observer has not settled ("The presence observer", below) | sum |
| `envoy_expiry_walk_place_age_seconds` | listener | gauge | none | the age of the oldest stored message the expiry walk has not passed, as this listener last read it, 0 when it has passed every one ("The expiry walk", below) | maximum |
| `envoy_expiry_walk_known_from_age_seconds` | listener | gauge | none | the time since the expiry walk's `known_from` last moved, 0 until the walk has a place ("The expiry walk", below) | maximum |
| `envoy_expiry_front_overdue_seconds` | listener | gauge | none | how long this listener has seen one message stand as the stream's first with no time or over the stream's age limit, 0 otherwise ("The expiry walk", below) | maximum |
| `envoy_registrations_refused_total` | listener | counter | `cause`: each cause of "Registration refusals", below, and `other` | each refused `POST /v1/interests/subscribe`, once, where its answer is written | sum |
| `envoy_sessions_without_consumer` | listener | gauge | none | sessions whose relay on this listener found no consumer and that have had none since ("Consumers and restarts", below) | sum |
| `envoy_session_consumer_missing_total` | listener | counter | none | each time a session's consumer went missing, as its relay on this listener finds it, once however often the relay looks again ("Consumers and restarts", below) | sum |
| `envoy_session_consumer_restarts_total` | listener | counter | `reason`: `redeliver`, `lost`, `repair`, `other` | each time this listener, relaying a session, finds another consumer there than it last found, by its reason ("Consumers and restarts", below) | sum |
| `envoy_session_moves_oldest_unfinished_timestamp_seconds` | listener | gauge | none | since when the oldest record of a session's move that is open, says unknown, cannot be read or owes the end of the session's list on the new path has been so, 0 where none is | minimum of those above 0 |
| `envoy_session_moves_last_way_back_timestamp_seconds` | listener | gauge | none | when a session's move to the new path last went back to the old one, 0 where none did; a move to the old path that an operator ordered does not count | maximum |
| `envoy_session_moves_last_complete_scan_timestamp_seconds` | listener | gauge | none | when the listener last read the records of sessions' moves completely, 0 before the first time | minimum of those above 0 |
| `envoy_session_moves_listener_start_timestamp_seconds` | listener | gauge | none | when the listener began to read those records | none: it stands in for the last complete read where that is 0 |
| `envoy_session_moves_bucket_missing` | listener | gauge | none | 1 while the hub answers that it has no bucket for those records | maximum |
| `envoy_session_moves_late_old_path_sessions` | listener | gauge | none | the sessions of which a program asked this listener for the old path within the last 5 minutes, and more than 30 minutes after the session's move to the new path had ended, by the time at which the hub stored the closed record | maximum: a session that asks two listeners counts at both |
| `envoy_origin_copies_too_large_total` | listener | counter | `path`: `lane`, `takeover`, `handover`, `relay`, `drain` | each message the listener ends because its copy does not fit the payload or header-block limit, on `lane` and `relay` only where it would fit without a required origin or kept-copy identity header, with an ERROR line, or a WARN line where the path itself sends the sender a dead letter, as every path but `drain` can ("A copy too large for required headers", above); one message can count more than once, at one listener too, since each takeover of the role and each listener that tries the copy counts it | sum |
| `envoy_origin_headers_dropped_total` | listener | counter | `path`: `lane`, `route`, `keep`, `drain`, `late`, `relay`, `takeover`, `handover`; `source`, the source the message claims, `other` for one that no envelope has | each message the listener sends a copy of without its `Envoy-Origin-Subject` header because only that header took the copy past the max payload, counted before the send, with a WARN line ("A copy too large for required headers", above) | sum |
| `envoy_source_messages_refused_total` | listener | counter | `reason`: `forged_source`, `topic_mismatch`, `other`; `source`: the envelope's sources, `other` for an unknown source; `path`: `relay`, `durable`, `lane`, `drain`, `takeover`, `handover` | each source or stored-topic refusal before a reader delivers, forwards, keeps or hands over a copy, with an INFO line; source wins over topic; each reader counts its own judgment, so one publication may count more than once; route refusals count none | sum |
| `envoy_listener_durable_outcomes_total` | listener | counter | `delivery_status` (above) | the outcome for each recipient of the machine durable's deliveries and of role sends, not a receipt | sum |
| `envoy_listener_role_pass_subscribed` | listener | gauge | none | 1 while NATS has confirmed the hand-over subscription on the current receiving connection, 0 otherwise and once stopping begins; the role-pass log explains a missing confirmation or ended connection | maximum |
| `envoy_listener_role_question_subscribed` | listener | gauge | none | 1 while NATS has confirmed the subscription for the role service's questions who holds a role on the current receiving connection, 0 otherwise and once stopping begins; the log lines that begin with `role question` explain a missing confirmation or ended connection | maximum |
| `envoy_listener_finished_body_refused_total` | listener | counter | none | send and publish requests refused by the opt-in finished-body limit, once per refusal; excludes server payload refusals | sum |
| `envoy_listener_reports_dropped_total` | listener | counter | `kind`: `delivery_exception`, `refusal_exception`, `role_message`, `agent_message`, `listener_ready`; `cause`: `full`, `refused`, `stopped` | each of the listener's own reports that it gave up before NATS had it ("Kept reports", below) | sum |
| `envoy_probe_last_send_timestamp_seconds` | probe | gauge | `path`: `direct`, `role`, and `native_session` with a third session | the time of the path's last send the listener accepted; before the first 0, and for `native_session` the time at which the probe started | maximum |
| `envoy_probe_oldest_unreceived_send_timestamp_seconds` | probe | gauge | `path` | the send time of the path's oldest message with no receipt, 0 when none | per path: the probe runs as one process |
| `envoy_probe_overdue_messages_total` | probe | counter | `path` | each message with no receipt 60 s after its send, by the probe's own clock, once; served at 0 for each path from the start | sum |
| `envoy_probe_overdue_messages` | probe | gauge | `path` | the messages overdue now: a late receipt lowers it, and not the counter | sum |
| `envoy_probe_send_to_receipt_seconds` | probe | histogram | `path` | the time from a message's send to its receipt; for `native_session` of the receipts over the native path alone | sum of the buckets |
| `envoy_probe_send_to_receipt_seconds_max` | probe | gauge | `path` | the largest send-to-receipt time of the last 2 minutes, 0 for a window with none ("Maximum gauges", below) | maximum |
| `envoy_probe_sends_total` | probe | counter | `path`; `result`: `accepted`, `refused`, `failed` | each send of the probe, by its result | sum |
| `envoy_probe_duplicate_receipts_total` | probe | counter | `path` | each later copy of a message the probe already received, which records no second receipt | sum |
| `envoy_probe_native_heartbeat_missing_since_timestamp_seconds` | probe | gauge | none | since when the probe's session on the native path has no standing heartbeat, 0 while the last one stands; no sample while the session is not offered the path | the smallest above 0 |
| `envoy_probe_native_heartbeats_total` | probe | counter | `result`: `stands`, `refused`, `unanswered`, `other` | each heartbeat of that session, by what became of it | sum |
| `envoy_probe_native_changes_total` | probe | counter | `state`: `stands`, `lost`, `refused`, `not_offered`, `other` | each change of what the probe says of that session | sum |

The probe registers its own test session, holds its own role, and sends that session a direct message and a role message every 15 seconds each, both from a second session of its own; `cmd/envoy-probe/README.md` has its settings.
With the setting `ENVOY_PROBE_NATIVE_SESSION_ID` it also holds a third session, to which the first one sends a direct message every 15 seconds.
That session is on the mail path that the sign-in service names for it: over the listener, or on the native path, where its presence and its mail come from the read service.
Only a probe with that session serves `native_session` and the three `envoy_probe_native_` series.
The rules of the alerts on these series are in `alerts/README.md`.

### Outcomes

| `outcome` | What counts it |
| --- | --- |
| `sent` | A frame the relay sent, once for each copy, except a connection probe (`Envoy-Probe`) |
| `received` | The relay's first receipt of a message, in any of its runs and passes, for a sequence above its boundary H: the delivered count |
| `done` | The relay's first completion of a message by the session, where a listener's own answer is no completion. Once a listener that stops has ended its relays' runs, it takes no more replies (`sessionRelays.repliesClosed`): a later `done` counts nothing there and acknowledges nothing, and the next listener hands the message out again and counts that copy's `done` |
| `nak` | A session's nak of a frame: live, to a pause probe, or once for each forgotten reply token, and, unless the host has answered the copy before or the relay has tried to send the frame again since, the edge's nak marked `Envoy-Relay-Answer: withheld` to a notice. A nak marked `Envoy-Relay-Withheld: true` alone counts in no outcome: with it a relay socket gives a frame back, and the copy sent after it counts as `redelivered`. The copy sent after a nak that counts does so here and not again as `redelivered` (the row `redelivered` names one exception) until the relay acknowledges the message with `Ack()`, at a frame's answer, a pause probe's settlement, a role takeover's copy to the kept lane, an absent CI copy or a copy the relay withholds itself (`acknowledgedLocked`): the acknowledgement ends that, whether the nak came before or after it, and a settlement that acknowledges nothing ends nothing: a `done` or a completion through a forgotten token, or a live `done` whose role receipt's publish failed, so that the relay naked the message instead. The edge's nak marked `Envoy-Relay-Answer: withheld` to a whole copy is a refusal, so the copy after it counts as `redelivered` |
| `redelivered` | A copy of a stored identity the relay sent before, in this run or pass or an earlier one; a copy whose `Envoy-Delivered` is above 1; or a sequence at or below the largest delivered position the relay's starts read from the consumer on that same stream (`PriorDelivered`), or from one that another process's replaced during the restart (`LostDelivered`). After a restart that found its stream replaced, a first send at or below the old consumer's delivered position counts as `redelivered` too. Thus a copy sent again after a pause or restart counts even when its delivery count reads 1; the copy after a session's nak counts in `nak` instead, and the copy after a frame that a relay socket gave back counts here. Two orders count one copy twice: the session's nak comes late, through a forgotten reply token, and a pause probe then sends the frame again. That copy counts as `redelivered` too (`sendProbe`). The other: a consumer made again sends a message that the relay has settled before, and the session answers that copy with a `nak`. The copy after it counts as `redelivered` too (`nakLocked`). |
| `refused` | The relay's first refusal of a message, by its reason in `envoy_session_delivery_refusals_total`: a message too large to frame, under `too_large`, counted when the notice sent in its place settles the message: at a `done` to the notice that settles the session client's entry ("Receipts and the boundary", below), at the edge's withheld `done` to the notice unless the host has answered it before or the relay has tried to send the frame again since, or at the relay's end where a notice the relay sent is still unanswered, nothing settled the message and its stream is still the relay's (`noticeSettledLocked`, `finishLocked`, `streamGoneLocked`); the relay records each notice's reply token as unanswered before it publishes the notice, takes the token back if the publish fails before any answer to it, and clears it only at an answer to that token. The session's client hands its host the first copy of a message that reaches it and sends `done` to each copy of that entry in the order they arrived (`packages/envoy-client/src/consumer-delivery.ts`), so the entry's settling answer names the copy the host was handed: a whole copy's `done` counts the completion and no refusal, and the notice's `done` counts the refusal, leaves any receipt open for the message as it is, and leaves each copy the client took with the notice owing no role receipt. A copy whose first answer, its `received` or a `done` with no `received` before it, reaches the relay while no entry of the message is open is a new delivery to the host: it counts the receipt if the relay counted none for the message, the completion, and the role receipt the completion owes, and the refusal stays counted once. A whole copy's `done` that settles the message through a forgotten reply token acknowledges nothing, so the role receipt its completion owes goes out at the `done` of the message's next live frame, a notice's included, or at a pause probe's settlement (`receiptClaimLocked`), or at once, with no acknowledgement, where the relay acknowledged the message before. A notice's `received` counts nothing, and its `nak`, the edge's marked `Envoy-Relay-Answer: withheld` included, unless the host has answered the copy before or the relay has tried to send the frame again since, counts a nak and no refusal; one marked `Envoy-Relay-Withheld: true` alone counts nothing: the copy sent after it decides. Also the edge's withheld verdict (the edge verdict's reason); on a listener that is not an edge, the private-project rule's dropped verdict (`sessionRelays.privateCheckedWithholds`: `private_project_not_named`, `frame_unread`, or the edge's reason for a frame the edge's readers cannot place); on every listener, a copy on another session's per-session form (`another_session_form`), a session's list (`session_list`), a frame whose topic or role mark names what the subject it is stored on does not, or cannot be read, or whose envelope holds a doubled field (`forged_topic`, `copyrules.ReadStoredFrame`) and a message on the broker's or the notice lane that its writer did not store (`lane_header_block`, `lane_direct_get`, `lane_message_id`); with `ENVOY_LISTENER_SOURCE_CHECK=true`, a copy that the source rule refuses (`forged_source`, `topic_mismatch`); while a frame it gives back counts nothing; and the socket bridge's withheld answer; the edge answers a nak again at each delay for a frame it withholds for want of an answer, and those repeats count no second refusal, so `refused` counts messages |
| `expired` | An owed copy the delivery path dropped, by its reason in `envoy_session_delivery_expiries_total` ("Expiries", below) |
| `dead_letter` | A dead letter that the bus confirmed to the sender of a message this listener ended: a kept role copy (`endKeptCopyWithDeadLetter`), or a message whose copy does not fit the bus, in a takeover or a hand-over with or without the header that names where it was first published, and in a role's lane or a relay only where it would fit without that header, or a message whose kept copy the bus refuses for a missing or invalid identity (`bus.ErrInvalidKeptIdentity`), in a takeover or a relay (`endedOriginCopy.end` for both). A letter that was refused, that got no confirmation, or that no one could be sent counts nothing, and so do the role receipts and hand-over notices that the same publisher sends. Where the listener ends a message again, as after an acknowledgement that failed, a letter confirmed again counts again. On the session's notice lane the bus stores that letter too, because `endedOriginCopy.end` gives each one a new identity; a kept role copy's letter, which repeats the identity in its cursor, and a letter on the agent subject are stored once within the bus's duplicate window |
| `gap` | A notice to a session that messages may be missing ("Gap notices", below) |

A frame sent with no receipt stays `sent`, and a message to a session that never answers counts in `expired` when it expires and in no delivered count.
The per-minute "delivered again" reading is `nak` plus `redelivered`.

### Relays, runs and passes

A listener's relay of a session lasts from the run (`relayRun`, `cmd/listener/session_relay.go`) that takes the session until the session moves to another listener, this process loses its receive term, the session is gone, or the listener stops.
Those are the cancel causes `relayCancelNotOurs`, `relayCancelTermEnded`, `relayCancelSessionGone` and `relayCancelListenerStopping`. The `wanted` check can record the run's end before the cancel is observed.
Within a relay, a new run replaces the run only where `sessionRelays.apply` starts one: a registration of a new delivery epoch that the run does not hold yet, or one heard after the run last restarted (`relayRun.restartedBefore`), or a registration that resumes a run that ended or is returning on its own.
A run that `restartFailed` ended, for a session with no consumer or a refused grant, ends no relay: the next registration's run replaces it.
A reconnect, a receipt pause or a retry replaces no run: the same run starts a new pass (`relayNATS`), which restarts its pull and can recreate its consumer; a receipt pause first probes its oldest unanswered frame (`probeNATS`), and starts that pass once the probe rewinds.
Every run and pass of a relay belongs to that one relay, so a run replaced by a new epoch, or a reconnect within a run, counts no second receipt and no move.

A relay ends at one finisher in `sessionRelays`, which `apply`, `stopAll` and a run's exit call: it ends each relay once, by its relay id, adds its open receipts and drops its record.
A relay whose run is live ends at that run's exit, once the run has stopped taking receipts, so a receipt the run takes while it stops is in the count.
A relay whose run already returned, or that has no run, ends at once.
A session that registers again after its relay ended starts a new relay, with a new relay id and record, and a reply counts in the record that holds its reply token, so neither relay counts the other's receipts.

### Receipts and the boundary

A receipt is the session's first `received` reply to a frame, or its `done` where no `received` came before it, since `done` also proves the frame arrived.
Only those two are a copy's first answer: a `progress`, which the client sends every 20 s to each reply of an entry it has not settled, marks none, and neither does a `nak`.
The relay keeps in memory, for its whole life, a record of the stored messages it framed to the session and their receipts, keyed by session, stream identity and stored sequence, never by the server's delivery count.
So a copy it sends again after its own pause or consumer restart, whose `Envoy-Delivered` can be 1, counts no second receipt.
A `received` or `done` that arrives after a pause or a restart forgot the frame's reply token still counts once through the record, and acknowledges nothing.
So does the host's `received` or `done` on a sending that a relay socket withheld, beside the refusal that the socket's answer counts, whichever of the two came first.

The record follows the session client's entries by the client's own answers, one transition for each kind of answer: `receivedLocked`, `progressLocked`, `wholeDoneLocked`, `noticeDoneLocked` and `sessionNakLocked` for the session's, and `edgeAnsweredLocked` for an edge relay socket's, which `replyCountedLocked` routes to.
A socket's withheld answer goes around `edgeAnsweredLocked` where the host has answered the copy before, where the relay has tried to send the frame again since, and, for a `done`, where the session has taken a later copy of the message since (`expiryAnsweredLocked`): `onReply` then counts at most its refusal (`edgeRefusedLocked`).
Each message the record holds has one typed phase (`relayPhase`): unsent, sent, settled with no completion, acknowledged, completed, or finished (completed and acknowledged, kept only while its role receipt is in flight), beside its client entry, its receipt mark (none, open, closed) and its role receipt (none, owed, in flight, sent).
Every acknowledgement the relay sends, in a frame's answer, outside it, or for a copy the listener withholds itself (`refuse`), goes through one transition (`acknowledgedLocked`), which settles the message, so an acknowledged message is settled, and no first answer unsettles it.
An entry of a message is open from the first first-answer of any of its copies while none is open, until the client's own `done` or `nak` to a copy of that entry.
A copy whose `received` comes while an entry is open joins it and counts at most the receipt, for a whole copy where none was counted; a copy whose first answer comes while none is open starts a new delivery, which holds the message owed again if something settled it.
The client's first `done` or `nak` to an open entry, to whichever of its copies it goes, is the entry's settling answer, a `done` with no `received` before it included (the client answers a first-handling copy whose held `received` a later copy took over that way), and later answers of that entry count nothing.
The settling answer decides by the kind of copy it goes to: a whole copy's `done` counts the completion, closes the receipt and owes the role receipt, and a notice's counts the `too_large` refusal and closes no receipt.
The edge's withheld answers are not the client's: they open, join and close no entry, so an entry's settling answer counts whatever a withheld `done` settled meanwhile, and one message can count the edge's refusal and the host's completion.
Only the completion closes the open receipt ("Open receipts", below), and at most one refusal counts for each message.

Each reply token's state is typed in the record (`relayTokenState`): its publish, in flight, then published or unsent, and proven where an answer came before the publish's result; a mark for its first answer; and a mark for a `nak` that counted as a nak through it once forgotten.
The forgotten-token bound, the owed readings, the reopening of a settled message and the nak rules read it.
The record keeps only a message's newest four forgotten reply tokens whose publish succeeded, its copies' and the notices' sent in their place (`relayForgottenTokensKept`), since each rewind or restart at the ack floor sends the session its unacknowledged messages again under new tokens: a reply to an older token counts nothing, as a reply to any token the relay does not hold counts nothing.
A frame whose whole copy went out only as its notice holds one token the session can answer, the notice's, so it takes one of the four.
A token whose publish is in flight is kept outside the four until its result, which brings it in as the newest or, for a failed publish, drops it.
A forget walks a run's frames in the order they were sent (`framesInSendOrder`), so the four it keeps are the newest on every run.
A copy or a notice whose publish failed reached no session, so the relay marks its token unsent at the failure, takes back a notice's token (`framePublishFailed`, `noticeUnsent`), and no forget keeps it among those four; the relay still holds the message the consumer delivered for it, so a hand-over gives that message back with the run's other frames.
A pause probe reuses a notice's reply only while the token remains live or forgotten; if an answer retired it meanwhile, the replacement notice gets a fresh token registered before its pending mark.
A run paused on its probe holds no pull, so a hand-over then ends it through its forget (`relayReturned`), which naks none of its frames: their messages reach the next owner once their ack wait passes.
An answer that comes before the publish's result proves the copy reached the session: it marks the token published, brings it among the four and counts the send once, in `sent` and in the message's sends, and a failed result after it drops nothing and counts nothing more.
No identity is dropped for that bound: a session that wakes answers every copy it read, the newest among them, and that answer counts the receipt or, for a notice, settles the message.
The in-memory receipt identity bookkeeping writes no NATS state, and no listener keeps receipt state for another listener's relay.
A live frame's `done` reply still acknowledges its message with `Ack()`; a reply through a forgotten token never ACKs or NAKs the message: one to a copy counts its receipt or completion, and one to a notice counts as an answer to the notice does.
A live `done` or `nak` that retires a frame holding both a whole copy's and its notice's reply token keeps the other token among the forgotten ones, so that copy's or notice's later answers still count.
An edge's withheld answer to a live frame that the host has not answered retires the frame and keeps its own token among the forgotten ones too: a pause probe sends several copies under one token, and the edge's answer to one of them moves no client state of the token, so the session's answers to an earlier copy under it still count.
Once the host has answered a sending, a socket's withheld `done` or `nak` to it counts at most its refusal: a live frame stays live, and the consumer hears nothing until the host's next answer or the end of its wait.
A `nak` that counts as a nak through a forgotten token counts once, however often the session sends it: a pause probe sends each copy under the frame's one token, and the session answers each copy it received; the edge's withheld `nak` to a whole copy, a refusal, leaves that mark unset.
The answer the socket bridge writes itself for a frame the edge withholds carries `Envoy-Relay-Answer: withheld`, and its `nak` for a frame that it gives back carries `Envoy-Relay-Withheld: true` alone.
For a whole copy the relay counts the withheld answer as a refusal, never as the session's receipt, completion or nak; for a notice, its `done` counts the notice's `too_large` refusal and its `nak` counts as a nak, so the copy sent after it counts in `nak`.
A `done` that carries `Envoy-Relay-Withheld: true` and no `Envoy-Relay-Answer`, the form of a socket bridge of an earlier release, is the same refusal, under `other` (`relayAnswerOf`), and owes no role receipt.
The relay reads either mark only on a reply in the edge's reply family (`bus.RelayReplyPrefix`), where a session's answers come through its relay socket, which forwards their bodies and no headers.
On an ordinary reply inbox the session publishes for itself, so an answer it marks there is its own: a marked `done` completes the message and sends the role receipt it owes.

Neither the delivery count nor a consumer's delivered position tells a message an earlier relay framed: the count starts again at a restart that finds messages waiting for an acknowledgement, and a recreated consumer reports only the position it starts from.
So each relay keeps a boundary H for each stream identity: the stream's last sequence, read by the consumer start itself (`bus.SessionConsumerStart.LastSeq`).
H is the reading of the relay's first start on that stream.
Each later start of any of the relay's runs that recreated the consumer raises that stream's H to its own reading where that is higher, and a start that kept the consumer leaves H, also where something else than the relay's restart made that consumer: a message stored for a consumer that vanished, and never sent, is no hand-over.
A start that kept the consumer, found unconfirmed messages on it and had the server put them back raises H too, to the higher of its own reading and the delivered position it read, since another relay's pull can have been given a message between its two readings.
The recreating is the relay's own where one of its creates made the consumer.
The listener keeps those creates for the relay until a look, or the relay's next start, finds a consumer (`relayLooks`), also where the session moves away and back meanwhile.
At its next start, each that made a consumer raises the H of the stream it named to the reading taken just before it was sent, and one whose consumer that start finds on another stream, or that named none, raises that stream's H to the start's own reading.
Such a create is used once: a later consumer is not its work, though with fixed names it has the same name.
The relay log records name each reading ("Relay log records", below): `relay_start`'s `last_seq`, and `consumer_recreated`'s and `boundary_raised`'s `last_seq` and `boundary`.
A reader of the log takes the highest of these that belong to one stream as that stream's H: no record names the stream, and the sequences of a stream made again start low.
The relay's first receipt for a sequence at or below its stream's H counts in `envoy_session_delivery_handover_receipts_total`, whatever the frame's delivery count, because an earlier relay could have framed that message and counted its receipt.
H is what NATS answered: where the new relay makes the consumer again and NATS names an old end of the stream at that reading, the relay's first receipts for messages between that end and the last one that the earlier relay was given count as `received`, and not as a hand-over's.
Every other first receipt counts as `received`, and a later receipt for the same message in the same relay, in any of its runs, counts nothing; a copy whose first answer comes while no client entry of the message is open is a new delivery, which counts a receipt only where the relay counted none for that message ("Outcomes", `refused`, above).
In one case a later receipt in the same relay counts again: the server lost the session's consumer, and a registration made it again from a start below messages that the relay had completed and a floor had passed, because it had no resume point or because the session's resume record lowered its start.
The relay has forgotten those messages by then, and its boundary stays where it was, because no create of the relay's own made that consumer.
So each of them comes again and counts a receipt and `done` a second time: the receipt is `received` above the boundary, and a hand-over receipt at or below it.
A message that the relay had refused, and forgotten in the same way, counts a second refusal where it is refused again.
In one case a first receipt counts nothing: the stream lost messages and stored others at their sequences, and the same relay had seen the message at such a sequence completed.
The new message is sent, and its receipt counts once the relay has forgotten that sequence.
`PriorDelivered` is the consumer's delivered position as a start read it, or, where the start had messages put back or another process made the consumer again meanwhile, as an update answered.
`LostDelivered` is the highest delivered position of the consumers on the same stream that came before that one in the same restart, where the session's consumer was made again meanwhile: those that the restart read, where another process made it again, or the one on the gain's list, where another process or another call of this listener did; only the classification of copies reads it.
Only fixed names have it.
Both classify copies and never receipts: a first send of the relay at or below the largest such position of its starts on that same stream counts as `redelivered`, and after a restart that found its stream replaced, so does one at or below the old consumer's position.
No boundary from another stream classifies a new stream's messages, and no other prior-delivered position does.
A consumer is created by the stream's name, so it stands on the stream that is there, also where that one replaced the stream that the restart had read.
So once a restart has created a consumer and set its filter, the relay reads the stream once more, for at most a second (`bus.Client.OnItsStream`).
Where that read finds another stream than the start names, and the start lies within it, the start takes that stream's identity and sequences, and the delivered position of the consumer before counts no more, so the new stream's messages are not counted under the old one's identity, where a done sequence would fold them and hold back their role receipts.
Where the start lies past that stream's end, the consumer would pass over the stream's first messages, so the relay starts no pull and restarts once more (`bus.UnconfirmedCreateError`), from the first of them.
If the new stream grows up to that start within the second before that restart, messages that another listener's relay of the session has taken can come a second time, until the next change.
A start that names no stream, as that of a consumer that the restart adopted, and a stream with no identity lead to one more restart too, as does a filter that a restart could not give a consumer it adopted.
The relay opens no pull for a start that names no stream.
Until the next change, a message can then come a second time where three things meet: the create got no answer, another listener's relay of the session restarts for a reason of its own right after the adoption, and its session still works on the message when this relay restarts a second later.
A start that is refused for one of these three reasons (another stream's end, no stream, no identity) still ends what made its restart replace the consumer: an unconfirmed message outside the filter, a pull that ended, or a request that an earlier run left.
So the next restart keeps the consumer that this one made, except where it still starts past the stream's end or something else speaks against it, and a message that the session has confirmed meanwhile through another listener's relay does not come again.
The read is a check and no binding: it says nothing of a stream made again after it was answered, and a stream that is newer than the consumer leaves the start as it is.
So does a read that is refused or gets no answer: another listener's session can be working on a message that it took from the new consumer meanwhile, and one more restart would have that message sent again.
The consumer exists whether or not the restart can use it, so a create that gives the relay no start still counts its restart and invalidates the registration, and the relay's next start takes its boundary and its gap from that create (`relayLooks`).
The restart then checks the consumer's filter against the stored row, in what is left of its time, except where the server refused for certain to give an adopted consumer its filter.
That check writes nothing where the row has not changed since the restart read it, so a filter an adopted consumer was not given is written by the next start that keeps it, before its pull.
The check gets no time of its own: after a restart that failed, the next one makes a consumer that still has the old filter and holds unconfirmed messages again from its floor, and a correction would hide that a pull has passed a message on a topic that the old filter lacks.
A start that keeps that consumer has the replaced one's creation and sends, which judge the relay's move; a start on the stream the create named has its last sequence for the boundary, its `PriorDelivered`, its `LostDelivered` and its gap.
A start's gap stays with the relay until a published frame of that stream carries it (`relayRecord.gapStream`), since the server moves a consumer created below the stream's first message up to it, and a later start of that consumer finds no gap.
A copy of a message another relay framed counts as a first send, not as `redelivered`, when this relay has not sent it before, receives it as delivery 1, and holds it at a sequence above every delivered position its starts read, since no record across listeners says that an earlier relay framed it.
Such a copy comes from a reset of the consumer's history between the two relays' pulls of the message, in either order and whichever relay frames it first, by a recreation or by a delete and a new create at any process, or, in the fresh naming mode (`ENVOY_CONSUMER_NAMES=fresh`), from a replaced consumer that still delivers to one relay while a later consumer of the session delivers to the other, from the replacement's publication until the replaced consumer's delete, which can come late or fail.
It also comes after a restart of the relay that forgot what the lost consumer had delivered:

- With fresh names, a restart that goes round again after a conflict with another process, and keeps that one's new consumer.

- With fixed names, a restart that fails before its create is answered, after which the next restart finds another process's consumer and keeps it.

- With fixed names, a restart that finds the consumer gone and goes round again because another process wrote the session's resume record first, and then keeps another process's consumer.

- With fixed names, a restart during which other processes make the consumer again twice: it keeps the delivered position of the consumer that it read first alone.
  All messages count so that only an earlier relay had sent, that nobody had confirmed, and that the new consumer delivers for the first time.
  What this relay sent itself still counts right, and no message is lost, sent twice or refused.

The check after a pause compares the consumer with the creation time that the relay's run holds (`probeIncarnationMatches`).
With fixed names, where a restart keeps a consumer that another process made again during that restart, the run holds the new consumer's time and not that of the restart's first read.
So that check finds the consumer unchanged, the relay restarts only later, and what another listener's session works on at that later moment can come a second time, until the next change.
It takes a consumer made again within the restart, a session that stays silent over the receipt wait, and another listener's relay of the session that works on a message when the relay restarts.

An earlier relay stops framing only when its listener's session cache hears of the move, through the cache's KV watch (`sessionRelays.onChange` and `wanted`), and nothing bounds when it hears: `relayPruneInterval`, 30 s, bounds only lapsed records.
While two relays of one session overlap, a new relay that kept the consumer can be sent a message after the earlier relay took its receipt, and both count it as delivered unless a start of the new one that had messages put back raised its H first ("Moves", below).

### Open receipts

A receipt is open from the moment the relay counts it, as `received` or as a receipt after a hand-over, until the relay counts that message's completion or ends.
Nothing else closes it: a notice's `done`, a withheld `done` and an `Ack()` settle the message and leave its receipt open, and so does whatever drops the message from the record, a floor, the stream's removal or the record's limit.
A first `received` that comes after the relay's `Ack()` opens a receipt as any other does.
The relay keeps the count across its runs, and its end adds the count to `envoy_session_delivery_open_receipts_total` before it drops its record.
A run end that leaves the relay adds nothing.
`envoy_session_delivery_open_receipts` is the sum of the open receipts of the listener's relays now.
`envoy_session_delivery_owed_oldest_seconds` reads the messages that the listener's running relays have sent and not seen completed, so it leaves out every owed message that no running relay has sent, a backlog that a relay has not pulled among them, and the messages left with no relay record once relays end, while no process holds the machine's binding or after the session's record lapses while its consumer stays.
A message settled with no completion, by a notice's `done`, a withheld `done` or an `Ack()` the relay sends outside a frame's answer, stays owed in both gauges while a client entry of it is open with no completion counted, and while a reply token the relay still holds, live or forgotten, carries a whole copy it published that has no first answer (a `nak` is none).
A message that left the record at its limit ("What the record holds", below) reads in neither gauge, and neither does one of a stream that a read found replaced, though it stays in the record (the presence observer's step 5, below).
A whole token stays unseen until the client's own first answer to it, or until its record drops, whatever the edge answered: a session can hold up to four relay sockets (`relaySocketMaxPerSession`), each answering each copy it withholds, so the edge's answers say nothing of the copies the client holds.
A first answer that opens a new entry, and a whole copy published after such a settlement, make the message owed again (`owedNow`).
An open client entry keeps a message owed even where no publish of it returned: an answer before a publish's result proves the copy reached the session.
`envoy_session_delivery_awaiting_receipt` counts the owed messages with no receipt counted, and a removal from the stream counts `stream_removed` only for an owed message the relay has not acknowledged.
A message that leaves the stream after the relay's `Ack()` counts no `stream_removed`, and its owed gauges still read until its record drops (`removedLocked`).
A removal of a message no copy of which counts as sent drops it from the record and counts nothing.

### What the record holds

The record keeps each message it framed and has not settled, whatever its sequence: at most the consumer's `MaxAckPending` (1024, 16 at the edge), and the copies the presence observer has yet to settle.
It keeps each message it settled as a done sequence of its stream identity, so a later copy of it counts no receipt again.
A message settled without a completion keeps its one entry in the record as well, settled, until the floor passes it: what the relay counted for it, the role receipt it owes or sent, and its sends, so a later copy's first answer counts only what was not counted ("Outcomes", `refused`, above).
It is settled so by its notice's `done`, a withheld `done`, or an `Ack()` the relay sends outside a frame's answer: for a role takeover's copy to the kept lane, in a pause probe or in the pass, for an absent CI copy (`acknowledged`), or for a copy the listener withholds itself (`refuse`).
Each records the done sequence, so the floor drops the message once no client entry of it is open, and a client's later `done` to an open entry still counts its completion.
A completed message keeps no entry once the relay has acknowledged it with `Ack()` and sent the role receipt it owes, whichever of the three came last (`dropFinishedLocked`), since nothing is left to count.
Until then it keeps its entry, completed, and its forgotten reply tokens, until the floor passes it, whatever client entry of it is open, since nothing counts after the completion: a completion through a forgotten token acknowledges nothing, and a live `done` whose role receipt's publish failed naks the message instead, so a copy sent after a later `nak` of it still counts in `nak`.
Where the presence observer drops a message the relay never acknowledged, the record still keeps whether a `nak` asked for its next copy (`relayRecord.unacked`), so a copy the relay's run had already pulled counts in `nak` too; an acknowledgement, a floor past it or the relay's next start ends that.
Every `nak` that counts in `nak` before the relay acknowledged its message leaves that mark, whichever way it came (`edgeRefuses`), and one after leaves none, since it brings no further copy.
Done sequences are kept as sorted ranges, and two join one range only where they are adjacent in the stream, so a session whose messages fall between another session's holds one range for each completion, however orderly its answers.
A done range goes once the consumer can no longer hand its messages back, which the record learns from the consumer's ack floor.
Each consumer start of any of the relay's runs drops the ranges at or below the floor it read, and those of another stream: a run ends its earlier pull before it starts, so no copy of another stream comes after it.
Within a pass, a full registration whose consumer call found the session's consumer standing hands the relay what that call read of it: when the server created it, its ack floor and the last sequence it delivered (`relayConsumerFloor`).
A heartbeat on the unchanged path hands the relay none, also where it read the consumer to learn whether the hub answers ("Runtime shape", above).
So that the ranges and the settled entries stay bounded while heartbeats stay unchanged, the relay reads its own consumer once a stream's done ranges and settled entries and the record's dropped unacknowledged messages together pass 256 (`relayDoneRangesBound`, about 4 KiB), at most once every 90 seconds (`relayFloorReadInterval`, the heartbeat), off the lock and on no registration's path, and hands that read on as a registration's would.
The entries count beside the ranges because adjacent settled sequences join one range, so a session whose messages are all settled without a completion would otherwise keep an entry for each with no read.
The read goes by the consumer's name (`bus.SessionConsumers.InfoByName`) and leaves the session's record as it is.
With fresh names a read by the session (`bus.SessionConsumers.Info`) can give up a replacement that another listener left open there, and then a message that the consumer's old filter passed over is lost.
So this read leaves an open replacement open.
A restart's or a registration's create finishes it at its saved start, and what the session confirmed since that start can then come a second time, until the next change.
It takes more than 256 of these ranges, entries and messages, an open replacement of another listener and a confirmation in that time.
A relay under the bound makes no such read.
The read by a restart or a registration that cannot learn which path serves the session (`bus.SessionConsumers.Standing`) leaves it open too.
A registration that does not know the session's place finishes the replacement while the consumer that it replaces stands, since the saved start was read from that consumer, and gives it up once that consumer is gone.
A filter write or a read by the session, such as the walk for expired mail makes (`bus.SessionConsumers.Position`), can still give an open replacement up, with the same loss.
The relay takes that floor only for the consumer its latest start left standing, by its creation time and the stream that start named (`relayConsumer`), since frames of a consumer created again since can still be queued for the pass, and a floor filed under another stream would take the place of its own; it keeps the first it took until a frame crosses it.
A frame crosses it when the pass takes a message of the same stream above both the ack floor and that delivered position: the first message the consumer delivered after the read, so each copy delivered before that read was judged against the done ranges first.
The record then drops the ranges of that stream at or below the ack floor, and a start drops a floor it has not applied.
A completion above the ack floor stays, since the consumer can still deliver it again: a session that completes messages past one it leaves unanswered keeps their ranges until that message is completed and the floor passes them.
A consumer replaced in the gap between two pull requests of a pass meets the same rule a start's prune does: the record promises no more than the floor the consumer it read reported.
No message the record has not settled leaves it for any floor, nor one settled with no completion while a client entry of it is open, since that entry's settling answer still counts ("Outcomes", above); the relay's end drops the whole record.
Those entries would grow the record for as long as messages came, where a client leaves them open or one unanswered message holds the ack floor, so the record keeps at most 1024 messages that the relay acknowledged without a completion (`relayAcknowledgedKept`), at an edge too.
When one more comes, the one with the lowest stream sequence leaves, whatever client entry of it is open (`boundAcknowledgedLocked`), and `envoy_session_delivery_history_evicted_total` counts it.
Its reply tokens go with it, so a later `received`, `done` or `nak` through one of them counts nothing and sends no role receipt; a `nak` to a later copy of it counts as any other.
Its done sequence stays, so that later copy counts no second receipt, and its open receipt stays in the relay's count until the relay ends.
Delivery never waits for this limit: it drops, holds back and resends no message.
A message that waits for its acknowledgement, or whose counted completion owes a role receipt, never leaves for it.
A registration of a new delivery epoch whose receiver differs (a new client instance, `packages/envoy-client/src/consumer-delivery.ts`) closes the session's open client entries (`receiverSeenLocked`), since that client's entries are gone, so a client killed with an entry open does not keep its message past every floor; a new epoch of the same receiver, a reconnect, closes none.
The tokens of the entries it closes lose their first answers, live or forgotten, so an answer through one of them is a new entry's first answer: pi-envoy's new instance can answer `received` to a copy before its registration names its receiver, and its `done` to that copy afterwards still counts the completion.
The answers and the withheld messages that the record keeps beside the done ranges have a bound of their own ("What bounds the memory of answers", under "The expiry walk").

### Moves

`envoy_session_relay_moves_total` counts each relay start that takes a session over from another listener, once, by kind.
A new run of the same relay counts none, so a reconnect to the same listener counts no move.

- `machine`: the session's previous relay ran on another machine.
  A mark kept by session in `sessionRelays` (`relayMoveMarks`) says so, and two things set it.
  A registration (`registerPass`) reads the session's previous entry from this listener's session cache before it writes the new one, and an entry that names consumer delivery on another machine id sets a pending mark before the entry's write, since the cache's watch can start the run before the handler answers; once the write has taken effect, the registration stamps its mark with the process's bind epoch, where no later mark replaced it.
  This process's session cache, when it applies a change whose previous entry names consumer delivery on another machine id and whose new entry names this machine, sets a mark stamped at once, so the process that relays the session judges its move also where another process of the machine served the registration, as during a rolling deploy; an entry the cache first loads, with no previous entry, sets none.
  A later mark of a session replaces an earlier one, so one hand-over counts once.
  The bind epoch starts at 0 and advances on each actual acquisition read that finds another process holding the binding, and once for each lease record of another process that this process's take replaced, at the first answer or read that shows the take in the bucket; losing the binding or completing a bind does not change it, and a process stamps with it whether or not it holds the binding.
  The relay's first successful start takes the mark: a pending mark, or one stamped with the current epoch, counts the move, and any other is dropped, since another process of the machine may have relayed the session since it was stamped.
  So a mark is kept until a relay start takes it, under a bind of this process none of whose reads found another holder after the mark was made.
  No relay loop pass that finds the session not this process's to relay retires a mark, since the entry write that brings the session here can still be in flight.
  A registration answered anything but 200 clears its own mark where no relay took it and no later mark replaced it, and a session whose record leaves the cache drops a stamped mark and keeps a pending one, whose write is still in flight.
  The mark uses this process's view of the previous entry and of other holders, not a record of which listener relayed the session; the estimate's windows are listed below.

- `binding`: the session's previous relay ran in another process of the same machine, whose binding this process took, as each rolling deploy of the in-cluster listener does.
  A process starts relays only within its receive term, and it judges a `binding` move by what it read when it bound.
  Where its bind found another process holding the binding, every relay that gain starts counts, the sessions registered through this process before its bind among them, since `/v1` opens before the bind and the holder relays a registration made through any process of its machine.
  At a process's first bind, where it found no holder, a relay that the gain starts counts when the session's consumer was created before the process started, by the server's clock, or has delivered a message, as read from the consumer before the relay starts or recreates it (`PriorCreated`, `PriorSent`).
  At a later rebind of the same process whose read found no other holder, none counts.
  Where a lease decides which process receives, a bind also reads the lease record that it replaces (`leaseBetween`).
  The listener takes a record of another process to mean that that process held the binding between, except at a first bind that finds the durable not push-bound, which stays a first bind that found no holder; either way it ends the marks made before it.
  It keeps that until a bind finishes and hands the binding to the relay loop, also where its own write got no answer or its term ended first.
  A record of this process says that no process with a lease held the binding between, also where the server still shows this process's own earlier subscription.
  A record that is gone names the other process that this process last read there, if it did.
  Otherwise, and where a record cannot be read, no process is named, this one included: whatever subscription the durable then shows at the start of the term is another holder's.
  A bind within a term, as after the durable was deleted, publishes new bind evidence and starts no relay, so it counts no move.

- `other`: a kind outside the list.

A `machine` mark takes precedence over a `binding` judgment, so one start counts one kind.
The bind's read of the durable (`readListenerDurable`) found another holder when it answered push-bound with a deliver subject other than the one this process subscribes on; at the start of a term, before the process subscribes, any push binding is another holder's, unless the process holds the lease, has bound before, and since that bind has met no lease record that was gone, unreadable or another process's: then a binding with the subject and the settings of that bind is its own.
An "already bound" refusal alone is no such evidence, since this process's own earlier attempt can cause it, and the first read of one acquisition that found a holder stands through that acquisition's retries.
The process's start is the timestamp of the stream info answer the listener reads after it connects and before `/v1` opens (`jetstream.StreamInfo.TimeStamp`): the server's clock, never the operating system's.

The `machine` count is an estimate in two classes of windows:

- This process does not act on each value of the session in turn.
  The bucket keeps one value for each session, so the watch can skip a value or a delete, first load a session with no previous entry, or apply a move only after this process took the binding from the process that relayed the session.
  The relay loop acts only on a session's newest value when several changes reach it together, so a session that left and came back while its relay here ran on ends no relay and counts no move.
- A mark rests on the session's previous entry and on reads of holders, not on which process or machine relayed the session.
  The previous entry can name a machine whose listener never started the session's relay: it was unbound, or the session moved back before a relay started there.
  A holder this process read after the mark was made may not have relayed the session since, or may be this process's own subscription (`holder-never-relayed`, below); a holder it never read, or read only before the mark was made or before an unreadable lease record replaced that holder's record, may have relayed it.

The rate of these errors has not been measured; a reading states the `machine` count as an estimate.

The `binding` count is an estimate, because no listener reads a record of which process last relayed a session: such a record would add a NATS write on the delivery path at each consumer's first relay.
It misses a move that was due wherever a `machine` mark wrongly counts in its place, in the windows of the `machine` count above, since the mark takes precedence.
Beside that, it is wrong in ten windows:

<!-- binding-move-windows:begin -->

- `live-unseen-relay`: it misses a move whose earlier relay is still live and unseen: a process B finds no holder and reads a consumer that a process A recreated after B's start and has not yet pulled from, while A, whose binding is gone, still relays and resumes pulling beside B (an older build until its health probe, every 30 seconds, hears of the loss; a listener of this build until its receive term ends); A and B can then both take a receipt for one message, so delivered counts it twice while no move is counted.

- `ended-recreated-undelivered`: it misses a move where another process relayed the session but the session's consumer was created after this process started, the first time or again, by any process, this one included, and had delivered nothing when this process's relay started, as when an ended process created or recreated it and ended before delivering from it.

- `registered-after-holder-seen`: it counts a false move for a session first registered at a process after that process saw another process holding the binding and before the relay loop has listed the sessions for that process's own next bind: no process relayed that session.

- `second-unbound-process`: it counts a false move for a session whose consumer was created before this process started by a process that never started its relay, when this process's first bind finds no holder: a second process of the machine that registered it while unbound, having started before this process, or a process that held the binding and stopped before its relay loop started the session's relay; no process relayed that session.

- `holder-never-relayed`: it counts a false move for a session that this process relayed last, or that none had relayed, where the holder this process's bind found did not start its relay meanwhile, as when this process relayed the session, lost the binding to that holder, and bound again before the holder's gain reached its relay loop, or where the subscription that the bind found was this process's own: one of a bind whose answer was lost with its connection, at the process's first bind or at a later one on a new deliver subject, as after the durable was deleted; one of a claim that was refused, if the server still shows it at the next read, 250 ms after it was withdrawn; or, at a later bind on the same subject, any earlier one that the server still shows, where the lease record before that bind could not be read, or was gone and the last one that this process had read there was no other process's, where this process takes no lease, or where the durable then has another build's settings.

- `rebind-unseen-holder`: it misses a move at a rebind of the same process whose read found no holder, where another process relayed the session after this process's last relay of it, or at all where this process never relayed it: a process that held the binding unseen between this process's loss of the binding and that read, one that relayed the session before this process's first bind, whose gain never started the session's relay, or a holder that this process saw and then lost from its evidence: the bind that saw it did not finish, this process lost the binding again before that gain started the session's relay, or a lease record that it could not read replaced the one that named that holder.
  Where a lease decides which process receives, a holder that it never saw needs a lease record that the process never read, as when the bucket that holds it was lost, a process of this build whose NATS grant lacks that bucket, which no lease record names and whose subscription reads as this process's own earlier one, or a subscriber without a lease that bound and left between two of the reads that judge the bind.

- `started-after-gain`: it misses a move where another process of the machine relayed the session and this process's relay of it starts only after the gain's pass, since only a relay that the gain starts is judged by the bind: the session was `unresponsive` when the relay loop listed the sessions, or this process's session cache did not hold it yet.

- `machine-move-unmarked`: it counts a `binding` move where a `machine` move was due, for a session whose last relay ran in a process of another machine, when this process holds no `machine` mark of the session that still counts and the `binding` rule above counts the relay that its gain starts, whether its bind found another holder or was its first and found none.
  No mark is made, for example, when its session cache first loads the session with no previous entry, and a stamped mark no longer counts when, after the mark was stamped, this process's take replaced another process's lease record, or one of its binds, finished or not, read another holder.

- `lease-without-binding`: it counts a false move for a session where another process took the lease and never bound, as while its NATS grant refuses it the durable or the durable fails it (`cmd/listener/README.md`, "A holder that cannot use the durable"), and this process, which had relayed the session, took the lease back; the lease record does not tell a process that never bound from one that released its binding.

- `clustered-clock-skew`: on a clustered NATS server, a consumer created within the skew between the stream leader's clock, which stamps the process's start, and the clock that stamps the consumer's creation can fall on either side of that start.
<!-- binding-move-windows:end -->

Delivered can count a message twice when two relays of one session both take its receipt, during a move or in the `live-unseen-relay` window, where no move is counted.
Where both completions arrive before the earlier relay ends, neither relay counts an open receipt for that message.
Production cannot see that case: the open receipts, the receipts after a hand-over and the moves are what a reading has beside delivered.
A load harness that keeps its own record of each message measures the double count for each move and kind, and a reading of delivered states that measured excess per move, times the moves counted, as an estimate, and names the windows above.
Production promises no bound on distinct deliveries: receipt state kept across listeners would need a NATS write for each receipt and each completion on the delivery path.

### Expiries

`expired` counts a message whose owed copy the delivery path dropped, by `reason`:

- `kept_hour`: a kept role copy past the end of its keep window, an hour unless its keep is longer (`keptRoleDroppedReport`).

- `stream_removed`: a framed copy that the stream removed before the session completed it and before the relay acknowledged it, which the presence observer (below) finds by the copy's stored sequence, not only by the stream's first sequence, so a copy removed from the middle of the stream counts too.

- `session_gone`: the messages a session's consumer still owed when it is deleted, `NumPending` plus `NumAckPending` from the info the delete read.
  The code that deletes the consumer counts them: a clean stop (`sessionDelivery.deleteAfterAnswer`), the session reaper (`session.SessionReaper.DeleteConsumer`), the consumer sweep (`sessionConsumerSweep`) or the retry by name (`sessionDelivery.retryFailedDeletes`), each through `sessionDelivery.tryDelete`, which counts a delete that found a consumer.
  When the answer to that delete is lost, the listener keeps the number in memory: its retry by name counts it once if it finds no consumer, and does not count it if the session has registered again.
  In the fresh naming mode, another consumer call for the session can finish a delete that one of these left open, on any listener, and `finishedDeletes.finished` counts them there.
  The listener keeps no such number in that mode, so a delete that the server carried out but whose answer was lost counts nothing, neither at that call nor at a later one, which finds the consumer gone.

Each such delete first records the consumer's floor on the session's resume lane (`SessionConsumers.Delete`, `recordDeregisteredFloor`), and the next registration of that session id makes its consumer at that floor plus 1.
So a session that registers again within the stream's age is delivered its `session_gone` messages again, and since its new relay's boundary is the stream's last sequence at its start, their receipts count as receipts after a hand-over, not as delivered: the reason tells a reading these messages apart.
A session record that lapses out of the bucket while its consumer stays is no expiry: its relay ends (`relayCancelSessionGone`) and hands its frames back to that consumer, and the session is delivered them when it registers again.
The inactive threshold a session consumer carries deletes that consumer on the server, which no listener sees, so nothing counts what that consumer owed.

### The presence observer

`stream_removed` comes from one presence observer for each listener, which runs every 60 s (`presenceInterval`; a test build sets `-X main.presenceIntervalBuild=<d>`), so the per-minute readings see a removal.
An owed message is a stored message the listener framed to a session and saw no completion for.
Each cycle reads the stream's identity, first sequence and `num_deleted` twice, with the expiry walk (below) between the two reads.
The read before the walk serves the heartbeats alone, which must not wait for the walk.
The read after it judges the owed messages, since a restore of the stream can bring a message back while the walk runs; where it fails, the cycle judges none.
By that second read:

1. An owed message below the first sequence was removed: it counts one `stream_removed`, with no message read, unless the relay acknowledged it, and then it counts nothing and stays in the record.

2. With `num_deleted` at 0, every owed message at or above the first sequence is present, and the cycle reads nothing more.
   Under limits retention the stream discards new messages when it is full and its age limit removes the oldest first, so only a `DeleteMsg` or a purge of a subject makes a hole.
   Under interest retention (`ENVOY_NOTIFICATIONS_RETENTION=interest`) the retention durable (`keep-to-max-age-g<stream generation>`) covers every subject that the listener's own configuration of the stream names (`streamCarriedSubjects`), so an acknowledgement removes no message of those, and the same two alone make a hole among them.
   It covers neither envoy lane that a deployment can add to the stream (`streamFilterLanes`), so there the acknowledgement of the last consumer that wants a message removes it, from inside the stream too.
   The server counts every hole inside the stream in `num_deleted`, whatever made it.

3. With `num_deleted` above 0, under either retention, the cycle selects the owed messages at or above the first sequence that the relay has not acknowledged and whose successful read is not cached since the first sequence or `num_deleted` last changed.
   A read of a message the relay acknowledged counts nothing (step 4), so such a message stays in the gauge of the oldest owed message, and in the awaiting gauge where no receipt of it was counted, but takes none of the cycle's reads, and acknowledged messages never hold back the read of an unacknowledged one behind them.
   Reads are shared across sessions by stream and sequence, at most 256 a cycle.
   They go in sweeps, in the order of the sequences: a sweep reaches to the highest sequence owed when it began, each of its cycles goes on where the one before it stopped, and what comes later waits for the next sweep.
   So each owed message has its turn, also where new messages keep coming and `num_deleted` changes before every cycle, as it can under interest retention.
   A read that gets no answer ends its cycle's reads and leaves that cycle without the final observation (step 4).
   Where messages of that cycle had answered and are not settled, the next cycle repeats them alone, as far as they are still selected, so a read that fails keeps no other message from its proof.
   A repeat that ends so too loses the message that failed, and where others are left that had answered or were not yet read, the next cycle repeats those.
   Once every read of a repeat got an answer, the sweep goes on where it stopped, also where the final observation failed: what that leaves unresolved waits for the next sweep.
   A cycle with nothing to read ends a repeat too.
   `bus.Client.ReadSequencePresence` collects those exact GETs before taking at most one final `STREAM.INFO {"deleted_details":true}` observation for ambiguous not-found candidates.
   Readable GETs are positive and need no detailed observation.
   The rest wait for a later cycle, and `envoy_session_delivery_presence_backlog` serves the exact unresolved and unselected count.

4. An exact GET's not-found reply alone proves no removal: the server also returns it for unreadable storage.
   The final response must name the expected stream and nonempty metadata identity, come from its leader, and hold complete, arithmetically consistent deletion metadata.
   Only a candidate explicitly deleted or below the final first sequence settles as removed, unless the response lists it in `lost.msgs`.
   A lost target, an owed target above the final tail, or an in-range target not listed deleted stays unresolved, never cached present.
   A timeout, refusal, reconnect, cancellation, or invalid final response proves no absence; successful positive results from other reads remain cached.
   No exact GET or final stream-info request is asked again, so a transport failure stops the batch with its first cause, and an unanswered request holds the batch until its context ends, which is the client's request wait (10 s by default) when the caller sets no deadline.
   One WARN identifies the first unresolved sequence and cause while the backlog retains all unresolved copies.
   A proven removal counts one `stream_removed`, leaves both owed gauges, and is marked ended so a late copy counts no second expiry.
   A removal of a message the relay acknowledged counts none, and the message stays.
   A later `done` of a message that left so counts nothing and sends no role receipt.
   That holds too where a cycle found the removal while the frame's first publish still ran, and then the removal counts no `stream_removed`.
   A `done` that arrives after the exact read and before the final response completes the message: it counts one completion, and the removal then counts nothing.

5. A new stream identity retires every message of the old stream, with no expiry: none of them counts in an owed gauge any more, and a completed one claims the role receipt it owes and leaves the record.
   A copy of an old message can still wait in the pull of a run that started on the old stream.
   So while the relay's latest start is on the old stream and its run has not returned (`stillFramesLocked`), the record keeps that stream's done sequences and its messages with no completion (`relayRecord.streamRetired`), and such a copy counts as one more copy of its message: a completion counts once, and a receipt counts once.
   The relay's next start on another stream drops them (`streamLeftLocked`), and so does a cycle's read once the run has returned; a receipt still open among them stays in the relay's count until its end.
   A cycle's read also drops the done sequence that a completion adds after the relay left its message's stream.
   A read that began before a relay started on a stream says nothing of that stream, so it retires none of its messages (`streamStartedLocked`), and the next cycle's read decides.
   A restart of the relay on the retired stream, whose own read of it was the older one, leaves it retired.
   A later read of that stream itself ends the retirement: a restore brings a stream back under its own identity.

The observer changes no acknowledgement, and with no hole in the stream it costs two stream info reads a minute, beside those of the expiry walk.
With holes, a cycle also makes the exact reads above, and where one of them finds no message it asks once for the stream's list of holes, whose size grows with their number and with the width of their sequences.
In a test on one server with one replica, the list of 200,000 holes was 1.3 MB and the proof took half a second; a replicated stream, a listener behind a leaf node and a server under load are not measured.
Each successful read of the stream's state also gives the listener the stream's identity and first sequence it holds, as soon as the read answers, and that pair decides the `delivery.gap` of a heartbeat on the unchanged path for a resume point whose next sequence is below that first sequence ("Gap notices").
A message the stream removed before any relay framed it counts no expiry here, since the observer has no record of whom it was for; the expiry walk (below) records that, and its gap notice tells the session.

### The expiry walk

A message that ends unread leaves nothing on the stream to say so, and a consumer's floor moves past it as if it had been read.
So each presence cycle, once its first read of the stream's state has ended, walks the messages that have lived two thirds of the stream's `max_age` (48 of 72 hours), and records each one a session has not settled on that session's known-session record (`sessionRelays.walkExpiry`, `cmd/listener/expiry_walk.go`).
The walk also runs where that read failed.
Every listener shares one place, the key `expiry.walk` of `envoy_known_sessions`, moved by compare-and-swap; no session id holds a dot, so the key names no session.
A cycle records every recipient of a message before the place passes it, so a listener that ends between the two reads the same message again and records the same evidence.
A known-session store that is closed, incomplete or unreadable holds the place, and so does a copy that has not caught up with its bucket when the walk begins: a store that names no session is no proof that nobody was owed the message.

- **How far one cycle goes:** a cycle has a 40 s budget (`expiryWalkBudget`), walks in the first 30 s of it (`expiryWalkTime`) and keeps the rest for the calls that it has begun, for saving the place and for the sessions the listener runs.
  The cycle reads the stream's state before the walk and again after it, each time in at most 5.25 s (`bus.StreamPresenceWait`).
  The walk and the two reads take at most 50.5 s of the 60 s between two presence cycles, and the listener does not compile where their limits no longer fit.
  The exact reads of the presence observer come after that, and have no time limit of their own.
  The walk stops at any recipient, and the place moves through the last message whose recipients are all recorded, whether the budget, an error or the last old message ended the walk.
  A message with more recipients than one cycle records holds the place for several cycles, and each of them goes on from the recipients the last one left: the walk records the recipients of each 4 floors that it reads before it reads the next ones.
  A recipient whose record already names an unsettled message of the same access facts, stored no later, costs no read, except for the messages that the record names behind that one (`session.KnownExpiry.Covers`).
  While walking, the listener keeps up to 4 reads by number in flight ahead of its place (`expiryWalkReadAhead`), passes their answers in stream order, stops the place before the first read that fails even when later reads have answered, and waits for none of the reads left over when the walk ends.
  A listener that is not walking reads only the number after the place.

- **When others write the same record:** a session's record is written by its answers, by its judgements and by the walk, in each listener that holds it.
  A write that another one beats three times in a row waits 5 to 10 ms and tries again, with a wait that doubles up to 160 ms, until the 5 s for that one record are over (`sessionRelays.updateExpiry`).
  The walk then records the other sessions of that message and stays before the message until its next cycle.
  A stop tries three times and no more, since its time also has to do for the consumer's delete.

- **How the listener reads the stream by number:** each read of the walk names one sequence and no subject, so the server searches nothing (`bus.Client.StoredMessageAtInTurn`, `bus.Client.StoredMessageExists`).
  These pass one gate for the whole listener: at most 4 are open at once (`bus.StoredReadsAtOnce`), and one starts each millisecond at most, so 1,000 a second in even steps, whether a number holds a message or not.
  The position of a session without a consumer passes that gate too: it is the session's resume record, read by its subject (`bus.Client.SessionReadFloorInTurn`).
  The server loads one block for it, as for a read by number, and a publish waits for that load in both cases; for this read the server also keeps the store's lock through the load.
  The other readers of that record, such as the create of a consumer and the takeover of a role, pass no gate (`bus.Client.SessionReadFloor`).
  A walk that is behind passes up to 30,000 numbers in a cycle that way.
  A read is sent once, and it keeps its place until the server answers, also where its caller has left.
  One that gets no answer in 10 s holds back every later read at this gate until the listener's next presence cycle, since the server can still be at work on it.
  The presence observer's exact reads do not pass this gate (`bus.Client.ReadSequencePresence`): they go out one after the other once the cycle's walk has ended, so one of them can be open beside the walk's last reads.
  Dispatch makes the same reads, and nothing there opens the gate again after a read that got no answer.
  The read of a message whose sequence its caller already knows passes no gate either, for the same reason (`bus.Client.StoredMessageAt`).
  A keyed send's read of the copy its key stored is such a read: it reads the message at that sequence on any subject (`readKeyedCopy`, `bus.Client.StoredMessageAt`), so a copy that the leader lists and cannot read is named for the target session in the read's ERROR and counted under `writer="listener_session"`.
  The read of a kept copy is also such a read, on any subject (`bus.Client.KeptCopyAt`): a keep reads the copy it stored, and each writer of a kept copy reads the one that a duplicate names.
  The read of a copy that an unkeyed send is told of passes no gate either (`bus.Client.StoredCopyAt`): a caller waits for its answer, so a walk's read that got none must not hold it back.
  It asks again one second after a read gets no answer, and each later wait is twice as long, up to the caller's deadline.
  A registration makes no such read, so it never waits for the walk.
  All it has for the notice is 1 s (`knownRecordWriteBound`): where that runs out, the registration is answered without what the record holds, one WARN says so, and the session's next registration asks again.

- **What lets the place pass a number that holds no message:** an answer of "no message" does not show that a message is gone, since the server gives it for a message that it cannot load too.
  A newer nats-server can answer the read of such a message with 500 and `err_code` 10051, and the walk takes that as the same answer (`readExpiryAt`).
  So the walk reads on through such numbers, up to 256 in a row, and then proves them together (`sessionRelays.passGoneExpiry`).
  A number before the stream's first sequence, read after those answers, left unseen.
  One at or behind it is passed only where the stream lists it as deleted (`STREAM.INFO` with `deleted_details`, `bus.Client.DeletedSequences`), a list that names no message the server holds and cannot load.
  The first number with neither proof is read once more, since a server that loses its lead of the stream gives the answer for any message.
  If the server has no message for it again, it is one that the server cannot load: the place waits before it, and the place's age goes on rising.
  The server builds that list under the stream's lock and sends it whole, so the walk keeps it and reads it again only for a number that it lacks, at most once in a cycle.
  Where the stream's `num_deleted` is 0 it needs no list, since nothing was deleted.
  Above 65,536 deleted sequences (`expiryDeletedListed`) it does not ask, and a number whose read found no message counts as deleted, so there a message that the server cannot load can be lost with nobody told: the list takes up to 11 bytes for each sequence, and a leaf node drops its connection for an answer over the hub's `max_payload`, 1 MiB by default.
  One WARN gives the count each time it passes that number.
  In the same way, an owed message counts as expired only where the stream's first sequence is past it.

- **A message that the server cannot load:** the server does not remove it by its age either, since its age limit finds messages with the same read that steps over this one.
  So once such a message is the stream's first, the front stands still at it, and nothing behind it counts as expired.
  While the server that leads the stream holds a message that it cannot load, mail that expires can go untold for every session, until another server leads or an operator acts.
  The listener logs an error that names the message, once for each: where the walk waits before it, and where it stands at the front.
  What ends the state is a leader with a good copy, or a purge through that message, which comes last, since it can delete mail that another server still has.

- **Which listener walks:** the one that saved the place last goes on walking, and it knows its own save by the revision that save returned.
  Another listener leaves the walk to it until the place is one presence interval and one budget old (`expiryWalkLease`, 100 s), then claims it with a compare-and-swap before it reads a recipient, so of two that claim at once one walks.
  Only a claim or a message passed renews the place, so a listener that hangs, or that a record stops, loses the walk to the next one.
  A listener that runs with `ENVOY_NO_SESSION_CONSUMER_GRANT=true` never walks, and its place age stays 0: it may not read where a session's consumer stands, so mail that the session has read would count as unread (`sessionRelays.walkExpiry`).
  Every other listener's cycle ends with the sessions it runs, whoever walked and however the walk ended: it clears what they have settled since and records what they have lost.
  A session whose floor or record cannot be read or written holds back no other, and neither does one with very many topics, since nothing is read for a topic.
  The walk itself is stricter where the server refuses this listener the read of a position for want of a right (`errExpiryPlaceRefused`): such an answer says nothing of what the session has read, so the place stays, the listener warns, and after the lease another listener walks on.

- **How far behind the walk is:** `envoy_expiry_walk_place_age_seconds` is the age of the oldest message the place has not passed, never the age of the place.
  Each listener that may walk reads that message each cycle, also while another one walks, and the age grows between the reads.
  It stays near two thirds of `max_age` or below while the walk keeps up.
  At five sixths of `max_age` (60 of 72 hours), half of what the walk has left, each listener logs one WARN until the age falls below it again.
  It is 0 when the walk has passed every stored message, and on a stream with no age limit.
  Nobody can read the time of a message that the server cannot load, so in front of one it is the age of the last message that the walk has passed, which the place keeps: a listener that has just started serves it too.
  A listener that does not walk serves the same age where the number after the place holds no message.

- **How long the front stands:** `envoy_expiry_front_overdue_seconds` is 0 while the stream's first message has a time and is younger than `max_age`, and on an empty stream.
  Otherwise it is the time since this listener first saw that message there, so a minute of the server's own delay stays a minute.
  It shows a message that was damaged after the walk had passed it, which the place's age does not.

- **What the walk has seen:** the place holds `known_from`, and the walk has accounted for every sequence from there through the place.
  The first walk of a stream sets it to the stream's first sequence.
  It then moves behind each message that left the stream before the walk read it, at a cycle's start or inside one.
  It moves behind a place that lies past the stream's end, since new mail takes those sequences again and records still name the mail that had them; the place itself starts again at the stream's front.
  It moves behind the stream's last sequence when a setting that can drop messages early goes away: a per-subject limit, `DiscardOld`, or interest retention without the durable that keeps each message to its age.
  It never moves back on one stream, and each move logs one WARN and tells no session anything.

- **How long ago mail last left unseen:** `envoy_expiry_walk_known_from_age_seconds` is the time since `known_from` last moved, from the listener's copy of the place, and 0 until the walk has one.
  It grows for as long as the walk stays ahead of the stream's front, and starts again at 0 at the first walk of a stream and at each WARN.
  A value that keeps falling back says that the walk does not keep ahead.

- **When the walk's record is the whole answer:** what the walk recorded for a session is told wherever `known_from` stands.
  For anything else, the stream's first sequence tells a gap by the rules of "Gap notices", unless the walk has seen each message after the session's position (`sessionRelays.frontGap`).
  It has where all of this holds: the position plus 1 is at or above `known_from`, the stream's first sequence is not past the place plus 1, the position is not before the record's first registration, and the stream has no setting that drops messages early.
  So mail that left unseen is told only while the session's resume point, or its consumer's start or floor, is still before it.
  A registration that finds such a gap then keeps it on the record, so the session is told of it also where it has taken later mail since.
  A session that sends no resume point hears nothing of such mail once its consumer's floor has passed it, or once both its consumer and its resume record are gone.

- **Who is owed a message:** each session with a known-session record whose consumer filter takes it, and always the session's own inbox, whatever topics its record still names.
  A registration that adds a topic saves the stream's last sequence with it, and a message at or below that sequence is not owed on that topic.
  A topic that an earlier build recorded has no such sequence, so in the first `max_age` after the upgrade a session can be told once of a message stored before it followed the topic.
  With the source rule on, the walk skips a message whose source or topic it would refuse, without counting another refusal or recording a loss for a recipient.

- **What settles a message:** the host's `done`, a frame the listener withheld, a role message the listener copied to its role's lane, or a floor read while the message was still stored.
  The listener records each of the first three before it acknowledges the message, so a message that expires a moment later is not taken for a loss.
  A floor alone settles nothing.
  The walk reads the floors of up to 4 recipients at once (`expiryPositionReadsAtOnce`) and keeps them for the cycle.
  It keeps that of a stopped session, one with neither a registration nor a consumer, for as long as the session stays away (`expiryPlaces`), so many messages owed to one such session cost one read.
  These places are in memory only, so a listener that starts and walks reads anew that of each stopped session that it has mail to record for: N sessions take N/1,000 seconds of the pace that the messages need too, once, and few messages pass in that time.
  A floor that was answered before the message's own read was sent needs no more, since the message was still stored then; for any other, one more read shows whether the message still is.
  Before a consumer's delete, the listener judges the session's record by that consumer's position, and saves its floor for the mail that the walk has still to pass (`sessionDelivery.keepSettledPosition`).
  It reads the stream's identity before the position and again after it, and saves nothing where the two differ.
  The saved floor covers no mail before the first message that the position proves (`ExpiryProof.From`), or before the consumer's start where the position proves nothing (`sessionRelays.judgeStop`).
  So a consumer that was made again settles no mail from before it, with one exception.
  A relay that makes the consumer again carries on what it knew of the one before (`session.StartExpiryProgress`), so its position proves mail from that older start on, and the saved floor settles the mail from there.
  Each attempt at the save reads the session's entry at the bucket's leader once more, since the session can have registered again through another listener after the delete's first read.
  Where an entry is there, or the leader does not answer, the listener saves nothing of the consumer's position and keeps the consumer; after a read with no answer it tries the delete again at the next interval.
  With an entry there it records only the stop, and only where a loss is on the record that no notice covers (`KnownExpiry.Untold`): the session is told of that loss at its next registration, and not only after its next answer.
  An answer that this listener heard from the session still comes off the record ("What a stop judges by", below).
  A registration writes its entry before the record, so a save that finds no entry lands before the registration's write, or loses to it and reads again.
  A `done` that was lost before the message ended tells the session of a loss that is none, which is better than a loss nobody hears of.

- **What other writes of the record do:** once no listener of an earlier build runs, each keeps this evidence, read from the bucket's leader and not from the listener's copy.
  A listener that does not know the field can write the older value of its own copy over the walk's, and a message recorded between the two can then expire with nobody told.
  Admission keeps the full record at the exact revision it read, including topics hidden by a chunked manifest and fields this build does not know.
  A registration retries only while that non-expiry source is unchanged and the leader's record names the same ordinary-write origin.
  It tries up to eight times: a session's return alone makes four expiry-only writes, one after the other, while its first registration runs (`session.KnownReturn`).
  Each expiry-only update records that origin and its immediate predecessor revision; the predecessor must match the stored compare-and-swap header.
  Any ordinary rewrite breaks that lineage, even when it copies the same bytes or is followed by more expiry updates.
  Hydrating chunks never substitutes a newer revision for the admitted source, and a source that cannot be recovered proves no equality.
  A read whose hydration followed a newer head lacks that head's compare-and-swap header, so it names no origin.
  Admission reads the head again within its context, at most three reads in all, and a proof read refuses.
  The walk passes over a record it cannot read, so one damaged record holds nobody else's mail.
  The session's next registration or topic change replaces it, and a heartbeat that changes nothing does too (`session.Admission.Holds`).
  A clean stop replaces it only where the listener's copy still holds the session's row from before the damage (`KnownSessions.TouchWithin`).
  Nobody can know what the lost record named, so the write that replaces it saves no boundary for the session's topics and leaves the session owed one notice (`session.DamagedRecordStream`).
  Before that write a frame can tell the stream's front as well, so the session is told of a damaged record twice at most.
  The notice also stands for mail that the walk passed while it could not read the record, even where the mail expires after the notice.
  The walk also passes over a record whose read the server answers with 500 and `err_code` 10051 (`sessionRelays.recordOwed`).
  That answer replaces no record: the session's registration is refused while it lasts, and once the record can be read again, no notice stands for the mail that the walk passed.

- **What the record keeps:** the oldest owed message of each distinct set of access facts, by stream identity and sequence, and never its content.
  The facts are what the frame rules read of the message itself: its projects, its repository, its role or recipient and the subject it was first published on (`expiryCheckedAccessFacts`).
  Delivery and the record read them from the same scope with the same rules (`checkedCopyScope`, `visible.Copy.ProjectFacts`, `edgeFrameRules`).
  The walk judges no session's access, so one unreadable access holds one session's notice and no other's.
  Behind that message it names up to 16 later ones of the set that the walk has passed unread (`session.ExpiryBehindMost`).
  Where the message is lost, the next of these takes its place on the record.
  Each of them costs the walk one write of the record, and in each cycle one read of the session's position. The mail behind the last of them costs neither.
  A set whose owed message was read or withheld is open: old mail of it can wait that the record does not name.
  It is open after a loss too, except where the record names all that waited behind the lost message.
  `noted` on the message says that it does, and `noted_from` in the walk's place says since which sequence every walker has written such names.
  An older listener writes neither and drops both, and then a loss leaves its set open.
  Of an open set the record holds the facts, its place and a time (`session.ExpiryOpenSet`).
  The session has answered each message of the set through the place, or the record names that message, or a loss is recorded that stands for it, and no message after the place was stored before that time.
  The rules are functions of the record and of what the listener has read (`internal/session/known_expiry_rule.go`).
  They ask the server one thing: when the first message after an open set's place was stored, where the time on the record is too old to judge by (`ExpiryRead.StoredFrom`).
  `TestNoOrderOfEventsLeavesALossUntold` walks through every order of the steps around two and three messages against a truth of its own, the server's own steps among them, with a restart of the listener, a relay that restarts or a session that stops while a judgement goes on, and a failed write.
  `TestEachPartOfTheRuleIsNeeded` takes one part of the rule out at a time and finds an order that then goes wrong.

- **What proves that a session has read its mail:** the listener searches nothing for that.
  A relay keeps each message that it takes until the session answers it, whatever its age, and counts the consumer's delivery numbers without a gap (`session.ExpiryProgress`).
  The consumer's position then says how far it has handed out mail (`bus.SessionConsumers.Position`).
  Where the relay has taken every delivery through that position, the session has answered all mail through it, up to the first message that still waits for its answer.
  A delivery that is missing can be on its way, lost, or one that an earlier relay took: the proof then ends at the consumer's floor until that floor has passed it.
  A message that an earlier relay was handed and that does not come again was answered, or it expired, and only its age tells which.

- **What a position counts for:** it is one answer of the server and is used whole, with the stream's identity, the consumer's creation time and the server's time in it (`bus.SessionPosition`).
  It proves something only to the relay that ran when the listener asked, on the same consumer (`session.ExpiryAnswer`).
  A relay that has started since does not know what the one before it was handed, and a consumer that was made again counts its deliveries from 1 again.
  There the answer proves nothing, the set stays open, and the next judgement asks anew.
  A session can also answer a message while a judgement that counts it as waiting is being written: the listener looks once more after the write and takes such a message off the record (`sessionRelays.expiryJudged`).

- **What a stop judges by:** no later judgement can ask, since the consumer goes with the session.
  So from the moment that a delete of the consumer has the session's lock until that delete returns, the listener keeps the session's answers and the relay that started last, also where a relay starts or ends meanwhile (`sessionRelays.watchStop`).
  A relay can do both while the delete waits for a lost connection, since the lock is free then.
  A relay's start is in the listener's memory before the lock is free.
  The listener judges once for each question to the consumer, as it judges a running session, where what the session answered counts too, also of a relay that has ended since.
  It changes two things (`stopEvidence.judgement`).
  What the relay that started last waits for waits too, also after that relay has ended, unless the session answered it.
  And no proof passes a message that this relay waits for: the server moves a consumer past a message that was deleted, as if it had been acknowledged.
  So beside what the session answered and what the saved position settles (`KnownExpiry.KeepSettled`), a stop takes nothing off the record that the judgement of a running session would keep.
  A session can still be told that mail may be missing which it had answered, among others in these orders:
  the relay ends between the question and the judgement, so the position proves nothing, and a set stays open behind the answer that stood on the record;
  a relay made the consumer again and carried the earlier start, a later relay started on that consumer and heard the answers, and a set from before the new consumer stays open, since no one proof covers both parts;
  another listener's relay took over before the last one here had finished, and the session answered a message there;
  or a relay held 256 separate ranges of answers and so did not remember a later one, the record's own write for that answer had failed, and no proof passes its message.
  The judgement of a running session tells it so in the second and the fourth order too, and in the third as long as that relay stands.
  In the first, its next judgement asks again.
  A message that the session answers later leaves the record after that write, after the delete, or at the end, when the listener stops keeping and looks once more.
  Where its copy of the bucket lacks the record, that look asks the bucket's leader, since the copy drops a damaged record too, and a WARN says that the answer could not be taken off.

- **What counts as answered:** the host's `done`, and a repeat of it that the listener answers from memory, each from before the write that records it (`sessionRelays.answeredLocked`).
  A stop keeps these answers, also of a relay that has ended since, and they count whatever comes later.
  Without a stop too, an answer outlasts its relay and what that relay learns of the consumer's floor, for as long as the session's record owes the message (`sessionRelays.leaveAnswersLocked`).
  The listener looks at that record again when a relay of the session starts, learns a later floor or ends here, and forgets each such answer whose message is no longer owed.
  While the known-session store cannot serve, it forgets none of them.
  An answer that comes only once its relay has ended is kept as well, until the walk's next cycle finds no record that owes it (`sessionRelays.pruneLeftAnswers`).
  Each cycle with that store open takes off the record what it still owes of the answers kept here, since a session that has left has no relay whose judgement would (`sessionRelays.oweLate`).
  A listener that stops before such a cycle forgets them, and another one can then tell the session of a message that it had answered.
  A message that the listener refused, or that the session's socket withheld, counts too, but only once the listener's `Ack()` of it has returned no error, and only as long as its relay stands and still remembers it as settled (`sessionRelays.withheldLocked`).
  While the listener holds that acknowledgement back and answers each repeat of the message itself, the message counts too (`sessionRelays.holdsAnswer`).
  A relay that starts again or learns the consumer's floor forgets which messages at or behind that floor were withheld, and marks none of them again when an acknowledgement ends later (`relayRecord.floorLearned`).
  It forgets all of them with its pull, since another listener can show the session the message from then on (`sessionRelays.forgetWithheld`).
  A message that the listener took to its role's lane, or a CI copy that it withheld because its body is gone, leaves the record before its acknowledgement (`settleWithheld`).
  Where that write failed, it stays owed while the stream holds it, since it comes again where its acknowledgement was lost.
  Once it has left the stream it counts, as long as that pull stands, whatever floor the relay has learned since (`sessionRelays.takenElsewhere`).
  Such a message does not count while a running relay here has been handed the message again and waits for its answer (`sessionRelays.answeredExpiry`), nor where the record marks it as shown at a later delivery (below).
  Where that acknowledgement failed or was lost, the server delivers the message again and the session may see it by then.
  So a message that the relay which started last here waits for is owed, unless the session has answered it.
  A stop that finds such a relay ended can therefore tell the session of a message that was withheld, and so can one that was writing its record when the acknowledgement succeeded, where the withholding's own write had failed.
  A repeat of a withholding from memory is marked by the same rule, once its own `Ack()` has returned.
  A message that a relay handed out and that then left the stream is settled for the relay, so nothing counts it twice, but it is no answer (`settledRanges`).
  Two losses are not told, each of a message that the listener or the socket withheld.
  In both, its relay still stands, and the message has not reached that relay again when the listener asks: a running session's next judgement owes the message once that relay waits for it again.
  In the first, the acknowledgement was lost after `Ack()` returned no error.
  In the second, the withholding's own write and its acknowledgement both failed, and the relay's own proof passes the message.

- **A message that is shown again:** the server takes an acknowledgement of any delivery for the whole message, so a late word about an earlier delivery can end the consumer's wait for a message that the session has been shown since.
  So before a relay shows a message that was handed out before, it writes on the session's record that the session is owed it, with that delivery as its mark (`ExpiryCandidate.Shown`, `sessionRelays.oweShown`).
  Mail that comes together shares one write, and mail that is handed out for the first time costs none, except where the walk has passed it with nothing on the record that would tell its loss, or where an earlier consumer can have handed it out.
  While the record takes no write, that mail and the mail behind it wait.
  Where the listener's known-session store is not open, they do not wait, since it can stay so for long: the relay shows them, and the mark is written late, by the message's next delivery or by the first presence cycle with the store open (`sessionRelays.oweLate`).
  Until then only the relay's own memory says that such a message is owed: the session is not told of its loss where that relay ends first and a late word about an earlier delivery ends the consumer's wait.
  Only the session's answer takes such a message off the record, or a withholding of that delivery or a later one; the consumer's position does not.
  A withholding speaks for one sending of one delivery: a relay numbers a frame that it sends again in `Envoy-Relay-Sending`, from 2 on, and a socket's withheld answer names the sending.
  The host's own `received` or `done` outranks a socket's withheld answer to the same sending, whichever comes first.
  A new consumer cannot tell what the one before it had handed out, so the delete of a consumer keeps the last such sequence in the session's resume record (`handed_out`), and the next create writes it into the consumer's metadata (`envoy.handed_out`).
  A session that answered a message can be told of it once where the acknowledgement was lost, the message was shown again and it expired with no second answer.

- **What bounds the memory of answers:** a relay's record keeps the answers, the withheld messages and those taken elsewhere beside the done ranges, each as ranges of its own (`settledRanges`).
  The done ranges, the settled entries and the dropped unacknowledged messages ask together for a read of the consumer's floor (`sessionRelays.floorReadDueLocked`).
  The answers, the withheld messages and those taken elsewhere ask for none, and what prunes the done ranges prunes the first two in the same step.
  One taken elsewhere stays while the session's record owes it, and no longer than the relay's pull.
  The answers that outlast a relay are kept for each session (`leftAnswers`), and only those that its record owes.
  While the known-session store cannot serve, a relay's answers join them unsifted, within the same 256 ranges.
  A message is marked as withheld only while the done ranges hold it, and only above the highest floor that the relay has learned on that stream.
  A consumer that starts lower does not lower that floor, since it can start below a message that has already expired.
  The cost is a notice too many, where a message is handed out again from below that floor, is withheld again, and the withholding's own write fails.
  So the withheld messages are always a part of the done ranges, and a withholding counts no longer than its message counts as done.
  One read puts off the next by `relayFloorReadInterval` at most, and until a read learns the floor, a withholding whose acknowledgement was lost can hide the loss of a message that the floor has passed: the first of the three losses above.
  The answers, the withheld messages and those taken elsewhere each take no new range once they hold 256 (`relayDoneRangesBound`), and a message that extends a range is still kept.
  The first ranges stay: a session that answers its mail in order answers the oldest first, and the oldest messages are the ones that the record owes.
  The cost is a notice too many: where the relay does not remember an answer or a withholding, and its own write failed too, the session can be told of a message that it had answered or that was withheld from it.
  The relay does not remember a later one where more separate ranges than that stand above the last floor that it has learned.
  It also forgets one whose message has left the stream, once it learns a floor past that message: at a start, or from a registration or its own read of the floor once it takes a later message.

- **Why the position alone is no proof:** a consumer passes a message that expired unread without a trace.
  So the listener reads the position first and the stream's first sequence after it: the other way round, a message that expired between the two reads would count as read.
  The servers also remove a message each on its own clock.
  A position therefore moves a set's place only where the first message after that place had more than 5 s to live (`session.ExpiryFrontMargin`) at the time that the consumer's own server wrote on its answer.
  The time that the record holds for the place can be an older message's, since neither a heartbeat of the pull nor a saved position says when the mail after it was stored.
  Where that time is too old to judge by, the listener reads the first message after the place (`session.ExpiryRead.StoredFrom`); where the server does not give it, the place stays and what follows it is still told.
  The listener's clock proves nothing there.

- **When an open set closes:** once the session has caught up, which is where no old message waits for its answer and the position has passed all old mail.
  For mail that lives 72 hours, three times belong together, and all three scale with the stream's `max_age`:
  - The walk passes a message at 48 hours.
  - A message counts as old at 47 hours, an hour before. A listener's clock can be off by as much of that hour as the next time leaves.
  - "Caught up" is written only within 10 minutes of the server's time on the position (`session.ExpiryRead.WrittenAt`), since it ages: young mail grows old, the walk records it, and once the first of it is answered the open set alone stands for the rest.
    The listener compares the clocks after it has read the record, at each try of the write, so after a sleep of the machine it says no more that the session has caught up, and the next cycle asks anew.
    A clock that is further off the server's closes no set.
  It is not written either where the walk has passed a message that the judgement counts as young and the session has not answered all that the walk has passed (`sessionRelays.writtenExpiry`).
  One listener walks for the sessions of every machine, and one whose clock runs more than an hour ahead takes that over: `leadExpiryWalk` compares its clock with a time that the other listener wrote.
  It passes mail early, and once the session has answered the first message of a set, the open set alone stands for all behind it.
  The walk's saved place names when its last message was stored, so the session's own listener sees that and keeps the set open.
  Two moments stay outside, and both need a clock that is wrong by more than that hour: before the listener's copy has the walk's new place, and on a virtual machine whose clock stood still with its host and is not set right yet.
  The server has dropped the connection of such a machine long before, so its write should not arrive.
  The listener knows a sequence that all old mail lies before: the stream's last one of up to 36 hours ago.
  This rests on one fact: a message that is stored after that sequence is young, because the stream stores each message with the server's own stamp and takes over none from elsewhere, and a restored stream has another identity.
  A source that brings mail with old stamps into the stream would break it, and a set could close over old mail that still waits (`sessionRelays.expiryYoung`).
  On a consumer with one copy the server reports the last delivery as the position, however far it has looked, and a skip over exactly one message of another session is not stored either.
  There a set stays open until later mail moves the position, which can end in a notice that is none, and never in a loss that nobody hears of.
  With one copy, the default of `ENVOY_NATS_REPLICAS`, a session can be told of such a loss with nothing lost where its last message was over 48 hours old when it answered it.
  It is told once, about a day later, and at most once more at each return after a stop, until it answers a new message.
  The same holds after a young last message where the listener starts again within the minute after its answer, since the new relay does not know when that message was stored.

- **Where a new consumer starts:** at the latest at the oldest owed message that the stream still holds, with those behind another one, unless a resume record of the stream says what the session has read (`sessionRelays.oldestOwed`).
  The listener reads the session's record from the bucket's leader just before it makes the consumer, because its own copy can lack what the walk of another listener has just recorded, and a consumer never sends what lies before its start.
  Where that read fails, no consumer is made: the registration is answered 503, and the session's next one asks again.
  A listener whose known-session store is not open makes the consumer without the record, as it answers a registration without it, and an owed message before the start is told when it expires.
  A record that cannot be read whole names nothing to start at, and the registration replaces it and tells the session once that messages can be missing.
  A registration whose move of the session is still open does not replace it: it is refused `503` `known_record_unreadable` (`clearPrincipal`, `internal/session/known_principal.go`).

- **What lies before the start of a session's consumer:** nothing hands it out any more, and no answer can show that the session has read it, since a position speaks only for the mail from the consumer's own start on.
  So one notice stands for all of it once the session has caught up (`session.KnownExpiry.Reconcile`).
  Where the session was told of a new notice under that same consumer (`session.KnownExpiry.ToldUnder`), the messages that the record still owes from before the start, its open sets there and the possible losses that were not told yet leave the record.
  Otherwise the owed messages become losses at once, and where a loss waits to be told, each set closes and leaves a possible loss of its own (`after:`, below).
  The next notice stands for all of these that the session may read.
  So a session that was told once gets no second notice for mail from before that start, also where a second message there was lost.
  The record names the consumer by the time at which the server made it, so no listener's clock decides whether a notice came before it.
  A session that comes back is told before it has a relay, so its registration gives the time of the consumer that it has just made.
  A notice that leaves out mail which the session may not read names no consumer, so that mail is still told if the access comes back.
  While the session has not caught up, all of it stays on the record and is told as it expires.

- **What leaves the stream while a set is open:** where the front passes the set's place before a position has moved it, a message can have expired before it was handed out.
  No message names such a possible loss, so it is recorded under `after:` with the stream's identity, together with the time at which it is due.
  After the loss of a message behind which nothing else waited, the set is not open, so the messages of others that leave the stream next bring no second notice.
  Where more of a set waited than the record names, or an older listener wrote the record, one more notice can come for a loss that was told.
  A message that was handed out and expires unanswered is a loss under its own number, and is told at once.
  So is one that somebody deletes or purges while it waits for its answer, however young it is, once the stream's first sequence is past it (`session.ExpiryProgress.Unanswered`).
  For a message under 36 hours old only the relay's memory knows that it waits, so where the relay starts again before that, a message that was deleted from the middle of the stream is not told.

- **When a possible loss is told:** once the session has caught up, one hour after the listener found it (`session.ExpiryLossPatience`), or at the session's return after a stop, whichever comes first.
  A later one joins it and keeps its time, so a session that catches up on old mail hears of what the listener cannot prove at most once an hour, and once more when it has caught up.
  The record holds that time, so a restarted listener, or another one, goes on with it.

- **One notice until the session takes mail:** after a notice the listener records further losses and tells none, until the session answers a message or comes back after a stop.
  What was lost in between is then told once, together.
  A gap of the stream's front waits in the same way, once the session has confirmed its last notice; beside a notice that it has not confirmed, it is told.
  The first answer after a notice is acknowledged only once the record holds it, and where that write fails the message comes again and the write is tried again.
  An answer settles only its own message: what lies before it can still have left unseen.

- **When the listener asks about the consumer:** in each presence cycle for the sessions that it runs and whose record something can change, after the last answer to old mail, and before the consumer's delete.
  Before each window of position reads, the cycle checks that this pod still owns the receive term.
  A listener without a delivery lease still owns its receive term and makes these judgements.
  No answer waits for that question: the listener writes the answer and acknowledges the message first, and asks beside it, one question at a time for each session (`sessionRelays.judgeAfterAnswer`).
  A registration asks nothing about it, and neither does a relay's start: the server answers such a question only once its search for the session's next message has ended, so the question would hold that message back.
  A relay's start judges the record beside its first pull, by the position that the restart itself was answered, and reads the stream's first sequence after that answer.
  No cycle asks about a session whose consumer is still being made, or whose relay waits for its first message (`sessionRelays.expiryStarting`).
  Nor does the walk: what lies at or before the floor that such a session's consumer starts from is read, and what lies after it is owed (`sessionRelays.expiryStartFloor`).
  A create that brought no answer counts as one still being made.
  Neither counts once the session's record names a consumer that another call made since: the walk then reads the session's place from that one.
  A registration that is served by such a consumer tells its front gap, and takes the session's confirmation, in its own answer (`listenerDeps.tellExpiry`).
  The walk does ask about a live session that has no relay yet.
  A front gap goes out with the first frame, under its own key, and the write of the record runs beside it.
  A registration that tells that gap alone has the same key on its answer, whichever of the two comes first and on whichever listener, so a client shows the gap once ("Gap notices", below, says when it has another key).
  Where the session answers that frame before the write ends, the wait for a further notice is over with it.
  A notice that is ready only after the session's one waiting message went out is told by its next registration.

- **Notices with no loss behind them:** a session can be told once of a message whose `done` was lost before it was recorded, or came only after the message had left the stream.
  A session that catches up on old mail can be told of a possible loss that was none, as above.
  So can one that stopped following a topic, where a message on it had been unread for over 48 hours by then and expires later.

- **Two listeners in a rolling deploy:** two listeners of one machine run side by side, and only the one that holds the machine's durable binding relays ("Moves", above).
  Only a pod that owns its receive term can acquire or advance the expiry walk.
  A standby still reads the stream's state and the next message for the expiry metrics, and warns once when those reads start to fail, but it writes no walk place.
  Only an active walk diagnoses and reports a message that the server counts but cannot load.
  A pass captures its receive term once and stops its reads and recipient windows when that term ends, even if the pod owns a new term before a held read returns.
  Progress that the old term completed can still be saved.
  While no pod receives, this machine's walk pauses; an active listener of another machine can acquire it under the existing walk lease.
  Each pod judges by its own copy whether a registration answer has anything to write, and brings that copy up to date with each notice that it tells (`session.KnownSessions.UpdateExpiry`).
  The active pod's copy can miss that a standby has just told a session of a loss.
  A later loss is then told at the session's next answer or at its return: late, and never dropped.
  Shutdown waits for the presence observer, including its known-session and walk-place writes, before draining NATS.

- **Mail that names a session:** a message on a per-session form is owed to the session that it names and to no other, whatever a follow covers, and one under a form's prefix that names no session is owed to nobody, as in delivery (`expiryReach.takes`).
- **What the walk leaves out:** the listener's own lanes, a message on the wake or notice lane that delivery refuses (`copyrules.LaneMessageRefusal`), a message that the stored-frame door refuses (`copyrules.ReadStoredFrame`), and a message whose sender gave it a shorter `Nats-TTL`.
- **CI copies:** the reference of a CI copy is owed like any other message, except to a session whose follows also take its receipt.
  The receipt names the same delivery, so it alone is owed to that session, by the walk (`expiryReach.owes`) and by the relay's memory of unanswered mail (`sessionRelays.takeExpiry`).
  A follow of the receipt counts there only where it was made before the receipt was stored.
  The webhook stores the receipt first, so no reference stands in the stream without it (`githubOptions.tellCIFollowers`).
  Other messages can come between the two, and a delivery that GitHub sends again can store its reference hours after its receipt, so the reference names the receipt's place in the notification stream (`receipt_sequence`).
  The server answers a receipt that it holds already with the place of the first one.
  A reference that names no place is of an older webhook, which can have stored the receipt after it, and the place right before the reference then stands for the receipt's (`ciReceiptOf`).
  The reference is also stored under a repository's former name, but the receipt only under its current one, so a follow of the former name's whole CI lane takes no receipt.
  What was stored before a repository got its present name is the other way round: the copy, its receipt and its reference all give the former name, so the receipt stands there too (`cicopy.ReferenceIn`).
  The relay finds such a copy under that name where `ENVOY_GITHUB_REPOSITORY_RENAMES` names both, and an edge listener withholds it, since it judges the event by the repository that the event itself names.
  The relay asks the same once the copy's body is gone (`sessionRelays.resolveCICopy`): where the receipt stands, it withholds the reference, and any other session gets the message without its body (`contracts.GitHubCICopyWithoutBody`).
  Only the session's record says since when it follows the receipt, so while the listener holds no record of the session, as where its known-session store is not open, the receipt does not stand: the session can then get both, and never neither.
  That message has the copy's own source, event id and dedupe key, so a host that has handled the whole copy knows it as the same message.
  With the source rule on, a stored copy that the rule refuses ends there, and no session gets it without its body.

The session relay also uses this bus proof for a CI-copy reference whose exact GET on `ENVOY_CI_COPIES` answers not-found.
The proof names that copy stream and the epoch recorded in the reference.
Its session-serving NATS grant holds the exact `$JS.API.STREAM.INFO.ENVOY_CI_COPIES` beside the existing copy GET.
`natsgrant.Listener` supplies it to `ListenerHost` and `Edge`, not to the base shared by Host and Dispatch.
The [capability and deployment rules](../deploy/README.md#rolling-out-the-exact-copy-absence-proof) cover static rendering, callout renewal and account imports.
Only a proven absence ends the tries: where the receipt stands, the frame is then acknowledged as `ci_copy_absent`, and any other session gets the message without its body.
The leader's final state proves it in one of two ways, and only once that state passes every check: the deleted count matches the list, the span arithmetic holds, and the list is in order and within bounds.
At the reference's own epoch, the reference's sequence is below the stream's first sequence or among its listed deletions.
At an epoch newer than the reference's, the sequence is below that stream's first sequence, among its listed deletions, or above its last (`bus.ErrNewerStreamLacksSequence`).
Everything else keeps the frame unacknowledged, logs the cause and uses the existing NAK retry: a readable copy, a missing copy stream, an unanswered or non-leader final proof, incomplete or inconsistent state, an epoch older than the reference's, a sequence the newer stream holds in range without listing it, and a lost sequence, also where it is below the first sequence or listed deleted.
An epoch is only the stream's creation time, so another epoch alone proves nothing: a server that still holds a deleted stream can answer its older epoch, a restore changes the time, and a receipt can name an older epoch with the live stream's sequence ([recreating `ENVOY_CI_COPIES`](../deploy/README.md#recreating-envoy_ci_copies)).

The rule leaves three cases, each reached only where an operator step was skipped:

- **Two skipped recreations:** with copy streams E1, E2 and E3 made in turn and E3 live, a receipt can name E1 with E3's sequence, and a server that still holds E2 can answer at E2, newer than E1, with that sequence above its last, so the reference settles.
- **A hub move with a writer running:** a restore whose snapshot lacks the copy settles the reference while only the source hub holds the copy; the move stops every writer first ([the same users](../infra/docs/nats-hub.md#the-same-users)).
- **The same-epoch paths:** in the receipt race, a stale answer at the reference's own epoch with the sequence below its first counts as a gone body, and so does a stale GET that finds an older message at that sequence; both come from the same-epoch proof and the copy's own checks, not from the newer-epoch proof.

Dispatch's receipt recovery does not use this proof: a retained receipt alone authorizes no credentials, object request, claim, answer, or recovery-checked mark.
Once a lost prefix of the copy stream authorizes a canonical object read, its claim may include matching debts through the read-start boundary.
Only a matching usable answer applied by the CI intake covers those debts.
Repository, head, kind, object, context, attempt, raw stream, epoch, and boundary still limit coverage; another object or a debt above the boundary receives none.
A claim, sent request, failed read, unusable answer, or unpublished answer is not success.
Canonical recovery does not reconstruct every historical webhook field or promise event-history equivalence.

The detailed response costs O(B + H log H) server work and O(H) deletion-list bytes for B storage blocks and H holes, plus reported lost-data entries.
There is no hole-count cap, and a client deadline does not bound the server's work constructing the response.
Each batch owns its final observation; it is not returned for reuse by a later GET or pass.
The proof establishes membership at that observation, not an anti-rollback guarantee.

### Gap notices

A gap is a notice to a session that messages may be missing, not a count of lost messages.
`gap` counts each notice the listener sends, from four places:

1. The registration answer, `delivery.gap`, for a position after which the expiry walk has not seen each message.
   That includes a listener with no known-session store, a stream on which the walk has no place yet, and a session with no known-session record.
   Nothing says there what the session lost, so the stream's front is compared instead.
   There, a registration that sends a resume point on the current stream is told a gap when the next sequence that point is owed, the resume point plus 1, is below the stream's first sequence, read with the stream's identity in one read, and that resume point's gap was not told before.
   A heartbeat on the unchanged path judges the gap by no such read: it tells that gap from the first sequence the listener holds, at the first heartbeat after the read that shows it (below).
   The answer also tells the gap the consumer's start reports, as when the start creates a consumer below the stream's first sequence, and without a resume point it tells only that one and the gap of a lost topic (below); `Ensure` reports no gap for a consumer that exists.
   Where the walk has seen each message after the position, neither of these is a gap (`sessionRelays.frontGap`, "The expiry walk"): a quiet session's resume point falls below the stream's first sequence with nothing lost.
   The answer also tells a gap where the consumer had lost a topic, in this registration or in a call since the last notice (below).
   The answer also tells a gap where the resume point names another stream than the current one, where the stream is known to have lost the message at the resume point, and where the consumer's start was clamped; the registration records none of these as told, so each full registration that sends such a point is told the gap again, and each such answer counts.

2. A frame.
   The relay's start compares the next sequence the consumer owes, the acknowledgement floor its info reports plus 1, with the stream's first sequence of the same read.
   Where that is below, and the walk has not seen each message after the floor, the next frame carries `Envoy-Gap: true`.
   It carries that too where the relay's own restart clamped the consumer's start after the stream lost messages, since a registration that came before the loss was known said nothing of it.
   That gap has the key of the stream's front, and the session's record keeps it until it is told.
   Where the session confirmed that front or a later one before, the client would show nothing for that key, so the gap has the key of the new consumer instead (`session.StartKey`).
   Where such a start and an older gap both wait for that frame, the frame has the key of the start.
   A gap that a start or a create of the relay read waits for that frame too, and each is judged by itself, at the position and first sequence where it was found (`startNotice`).
   It ends with the relay where the relay ends before that frame: `gap` counts the notices sent, and a session that sends a resume point is told by its registration.
   The next frame tells the gap that a lost topic leaves, where no answer told it first, and the session's receipt of that frame settles it (below).
   A frame that has no room for its gap, and has room for its message without it, goes out without it: the gap waits for the next frame, and counts there alone (`takeGapOff`).
   The notice a message too large to frame goes out as carries the frame's headers, `Envoy-Gap` among them, and tells its gap as a frame does, counted once at its publish (`gapNotices.frameSent`).
   A pause probe sends the frame again, with the notice it told, and counts that notice no second time (`sendProbe`).
   A probe counts what no copy of its frame has told yet: a repository mark that came since, or a keyed notice that the copies before it were too large for.
   A mark that came since waits for the next frame where the probe has no room for it, and a gap that a copy before the probe carried stays on the probe.

3. The edge's repository mark: a frame with `Envoy-Gap-Reason: repository_withheld`.

4. A loss the expiry walk recorded, or a record that was replaced unread, on the registration answer or on the relay's first frame ("Keyed notices", below).
   It counts each time an answer or a frame tells it, also where the same key is told again or by a later listener, and not when it is recorded.
   Where the stream's front tells the session a gap at the same time, the two are one notice.
   A gap that the answer leaves out for a later notice, and one that a frame too large for it goes out without, count nothing.

An answer's gap counts once the answer has left the listener (`writeToldAnswer`): one whose write or flush fails counts nothing, and leaves the next frame's gap to count by itself.

A session's consumer has lost a topic where a registration, a filter write, a restart or a repair finds it without a topic that the session's stored row held and that the call puts back, and a message on that topic can have gone by (`bus.SessionConsumerStep.LostTopics`, `sessionDelivery.noteLostTopics`).
A filter update that landed late, or one that another listener made from an older row, leaves the consumer so, and a pull can then have passed a message on that topic.
A registration plans from its listener's copy of the row, which can be behind, so before it takes a topic that it puts back for a new one it reads the row at the bucket's leader (`sessionDelivery.followedBefore`).
Where that read fails, the topic counts as one that the row held.
A consumer that its server shows past its start can have passed one.
On a stream with one copy the server shows a consumer that has delivered nothing at its start, however far it has looked, so the listener then asks the stream (`sessionDelivery.mayHavePassed`).
A message can have gone by where the stream holds one on the topic from the consumer's start on, where its first message is after that start, and where it gives no answer.
The listener does not see that a message was removed from the middle of the stream, so it does not tell that loss.
A relay that finds the topic off while the session's path is not known puts nothing back and waits, and its listener owes the gap all the same: another listener can put the topic back before that relay goes on.
The listener logs a WARN line that names the topics, keeps the owed gap in its memory, and sends the session's next heartbeat to the full path.
The next answer that tells a gap settles it, whether or not it arrives.
A frame that tells it settles it once the session answers that frame `received`, `progress` or `done`.
The gap is owed again where the frame ends with no answer, as where the session was away, where the session answers `nak`, and where a relay socket withholds the frame and answers for the session (`gapNotices.topicGapLeaves`).
A `nak` shows nothing of the gap: a client that is closed sends it before it tells its host.
So a session can hear of it twice, and `gap` counts both.
The comparison cannot say whether a message was on the topic, so the session can be told where nothing was missed: also where a build adds a subject to what a repository wildcard takes, where two registrations of one session at the same moment leave a topic off between them, and where the call makes the consumer again from its old start or an earlier one, which delivers those messages again.
A topic that the session follows anew, or that the call drops, is no lost one.

#### Keyed notices

A session owed a loss is told of it when it registers, on either path, or by the first frame of its relay's run (`sessionRelays.judgeExpiryNotice`).
Each lost message is judged then by the access the session has, with the rules its frame would have been held to.
A loss the session may not read stays recorded in silence, and is told if the access comes back; an access that cannot be read holds the notice for the next registration.
All the losses permitted at once give one notice, and the notice names no subject, time or project.
A notice keeps its key until it is confirmed, and its confirmation clears each loss that it holds.
So a registration that tells a notice again leaves in it only the losses that the session may read then: the others go back, and are told later by a notice of their own.
So one loss is told a second time where the host had seen it, its confirmation was lost, and the session's access to that mail then went and came back.
While the session may read none of a notice's losses the notice is silent, and it comes back under the same key.
What the session may read is then told by a notice of its own, beside the silent one.
A frame writes nothing, so it carries a notice only while the session may read all of its losses: the relay checks that in its own copy just before the frame is published (`expiryFrameCarries`).
It checks that again before a frame with a key is sent again after a pause; a frame without a key keeps its gap then, unchecked.
Where the session may not, the notice comes later, with its next registration, and no loss goes untold.
A registration judges this within 1 s of what is left of its 4.5 s (`knownRecordWriteBound`); where that is too short, it answers without the notice, and the next one judges again (`tellExpiry`).
It tells the losses that are due, and it asks the server nothing about the session's consumer.
A full registration decides when its record lands whether it has anything to judge: a front gap on its answer, a gap it confirms, or mail its record holds as owed (`expiryOwed`); it judges after the reconcile of the record's topics (`answerRegistration`).
Where it finds no front gap itself, its answer leaves out the one that a start of this listener's relay after the registration recorded, whether that write lands before the registration's record or after it: the start's first frame alone tells that gap, or the session's next registration where no mail has brought a frame by then.
Where it finds that gap itself, the answer and the frame both tell it, under one key.
An answer that tells the gap of a lost topic is judged as one that finds a front gap itself (`sessionDeliveryOutcome.frontGone`).
What the record owed before that start, which the start's front notice can take in, the answer still tells once it is due, as a notice of its own (`KnownExpiry.ReportBeside`).
The front's notice keeps what the answer did not tell of it and takes in nothing else, so a loss that the registration finds is told by a notice of its own.
Where the session confirmed that front before the start reported it again, the report goes, and what it covered beside the gap is told by a notice of its own (`KnownExpiry.ConfirmBeside`).
While the server still makes the session's consumer, a registration judges nothing and sends no request for it (`sessionDelivery.inFlight`).
A registration that is served by a consumer that another call made since judges as any other does, also while this listener's own create has brought no answer (`listenerDeps.tellExpiry`).
The server answers a read of that consumer only once the create has ended, so the read would hold back the answer for its whole second.
What the session is owed stays on the record, and the relay's start after the create judges it.
Where the create fails, passes its limit or outlives the listener, the session's next registration does.
A new consumer starts at the place that the listener gives it, which can lie past a message that expired unread, so its position is no proof that the session read that message.
Such a registration still writes the session's record once, and that write ends the notice that `delivery.confirmed_gap` names.
For a client that confirms, it also keeps a gap of the stream's front, which the answer leaves out and a later notice tells under its key.

Its key is `delivery.gap_key` on the answer, and `Envoy-Gap-Stream-Id` with `Envoy-Gap-Stream-Seq` on a frame.
A gap of the stream's front has the front's own key, `front:` and the stream's identity with the last sequence that had left the stream, where that gap tells of each loss in the notice as well.
Every other notice has `report` and the revision of the record that it was written over.
One write lands over a revision, so no two notices share such a key, which matters since a client shows nothing for a key it has confirmed.
A front's key can come to a session a second time, where the record missed its confirmation.
So a front gap with a loss that came after it goes out under `report`, and on a record that was replaced unread so does each front gap that a registration tells, until the session confirms a front there.
A frame's front gap on such a record stands for no loss and no other notice, and those are told after it.
More mail can leave the stream between that frame and the judgement beside it.
Then the front gap stands for no loss after it, and such a loss has a notice of its own (`KnownExpiry.ReportFront`).
A loss in the gap can also stand for later mail of the same access facts.
So the gap stands for it only where the same write found it and knows the last message that it stands for, and where that message lies in the gap too (`ExpiryCandidate.Through`).
A write knows that message only where the walk has passed all that has left the stream, and where the record names all mail behind the lost message.
In every other case the session is told of that loss a second time, since a loss that nobody is told of is worse.
That is so where the walk stands behind the front, where more than 16 messages wait behind the lost one, where an earlier write found the loss, where a relay showed a message of the same access facts that the walk had not passed yet, also once the session has answered that one or that one has expired, and where the loss takes in one whose last message is not known.
Nor does such a gap stand for a loss that is known from the front alone, and the gap of a relay's own start stands for no loss there.
A gap of the front that lies behind a later one, which the session was told of and has not confirmed, gets no notice: the later one covers it (`KnownExpiry.Notice`).
A client compares keys for equality and never for order.
The record holds what each notice covers: a lost message by its stream identity and sequence, a loss known from the front under `after:`, the front's own gap under `front:` with the last sequence that had left the stream at the telling, a start that the relay chose after a loss under `front:start:` with the microsecond at which its consumer was made, and a record that was replaced unread under `damaged` with the revision that was replaced.
The listener logs one INFO line for each new notice, `listener tells a session of missing messages`, whose `known_by` is `message` where the record names a lost message, and `front` where only the front says that something left.
The line also names the lowest number of a lost message (`stream_seq`, 0 for `front`), the stream's first number at the telling (`stream_first_seq`) and the number at which the session's consumer starts (`consumer_start`).
A `stream_seq` below `consumer_start` is a message that this consumer never sent, and one at or above `stream_first_seq` was deleted from the middle of the stream.

- A client that sends `delivery.confirms_gap` is told the same key at each registration, across restarts of either side, until it sends that key back as `delivery.confirmed_gap`.
  The confirmation clears exactly what the notice covered, so a loss that came later has a notice of its own.
  So has a loss that was permitted later, with one exception.
  Where the client showed the front's gap while the session could not read a message lost before it, the report of that loss can have the front's key, and the client shows nothing for it.
  That is no untold loss: the notice names no message, and the client showed it after that message had gone.
  The key of a confirmed front gap also counts as the session's position, from the registration that confirms it on, in the comparison with the stream's front alone: it settles no recorded loss, not even one before it.
  The key of such a start is only a sign that the session was told, and moves no position.
  A front gap has a notice of its own beside one that is silent.

- Any other client is told once: the notice ends when the frame is published, or when the answer has left the listener with the client still connected (`writeToldAnswer`).
  The answer carries its length, so the client has all of it before the listener records the telling, however long that takes.
  An answer that fails after it was buffered ends nothing, and the next registration tells the notice again.
  A listener that stops before it has recorded the telling, or cannot record it, tells the notice again too.

The session's entry says whether its client confirms (`SessionEntry.ConfirmsGap`), and the relay reads it there.
Each registration writes it before any relay can start for the new client, whether the registration's call starts it, the entry's own change or a consumer's create that lands late.
So the first frame after a new client's registration has its key where the relay's listener has that entry, and an older client that takes the session over ends the repeats.
A listener whose copy of the entry is behind sends that frame without the key, and the notice stands: it ends as told only where the entry at the session bucket's leader says that the client does not confirm (`expiryTold`).
Such a client can be told twice, the first time without the key.
A role claim's rewrite of the entry keeps it.
While the session has no entry, no notice ends as told.
In a rolling deploy, a listener of an earlier build keeps what the entry said of the client before, until the session registers with a listener that knows the field.

The room kept for the relay's headers (`bus.RelayFrameHeaderBytes`) holds no key, so a frame with no room for one goes out without its notice: without the key, and with `Envoy-Gap` only where it also carries the edge's repository mark and has room for that.
The session's next registration repeats the notice.
A frame loses its notice in the same way once the session may no longer read it, or has confirmed it.
The front's gap goes with the notice, since its key tells it again; a client that does not confirm has no key, so its frame keeps that gap (`gapWithoutNotice`), or the next frame does where it has no room for it.

#### The resume point's gap

A gap for a resume point below the stream's first sequence is told once for each resume point, and to a client that confirms, its report alone repeats it.
To a client that confirms, the point counts as told only where the record keeps that notice (`sessionRelays.frontTold`): where the notice could not be kept, the answer tells no gap, and the next one does.
The registration's own write of the session's entry records the resume point, its stream identity and sequence, whose gap the answer told.
A later registration that sends the same resume point on the same stream, a heartbeat among them, is told no gap from it, and one with another resume point, or on another stream, is compared again.
A heartbeat that the listener answers on its unchanged path judges no gap by a stream read of its own (`registerUnchanged`).
Once the listener no longer trusts the kept registration, that heartbeat can read the stream, only to learn whether the hub answers ("Runtime shape", above).
Each listener holds the stream's identity and first sequence from the presence observer's reads of the stream's state, two in each cycle of 60 seconds ("The presence observer", `sessionDelivery.heldStream`), which it makes apart from registrations and never on the unchanged path.
The unchanged path compares the resume point plus 1 with that held first sequence and tells the gap once for each resume point, as the full path does, recording the told point in its one write of the session's entry (`heldResumeGap`).
It holds what the first read answered before the rest of that cycle's work, the expiry walk among it, so a long walk delays no heartbeat's gap.
So when the stream's first sequence rises above a resume point plus 1, the point is told at the first heartbeat after the listener's next successful read: at most 150 seconds after the rise plus the time that read takes, which is at most 5.25 s, while the reads succeed, each cycle ends within 60 seconds and the heartbeats come every 90 seconds.
When the known-session fence fails after an unchanged write that recorded a told point, the full path answers the registration in that write's place and judges the point from its own read; where its answer tells no gap from that point and the entry still records it, the full path's write sets the entry's told point back to the one the unchanged write replaced, none included, so a later registration with that point is compared again.
A resume point that names another stream than the kept answer's takes the full path, which tells the gap; a point past the stream's end is answered no gap on the unchanged path, and the session's next full registration tells it.
A client shows its host a new notice for each answer that carries a gap, and a session owed nothing the stream still holds keeps its resume point until a frame arrives, so an answer at each registration would repeat the notice at each heartbeat.
A registration that answers anything but 200 while the entry still records the told resume point its own write recorded writes one WARN naming the session and that resume point, so the lost notice is not silent; after a set-back it writes none.
The frame's floor comparison can still tell the gap.

A registration can run several passes, the unchanged path's and then each of the full path's, and each may compute a gap; the answer's gap counts once, where its 200 has left the listener (`writeToldAnswer`, from `answerRegistration` or the unchanged path in `subscribeHandler`).
The client reads an answer's gap and the next frame's gap as one notice when the answer arrives first: `answered` sets `gapTold` (`packages/envoy-client/src/consumer-delivery.ts`), and the next frame clears it.
Where the frame arrives first, the client tells the frame's gap, clears `gapTold`, and tells the answer's gap again, unless both have one key and the client confirms: two notices on the client for what the listener counts as one.
The listener counts the pair once.
For each session it keeps three facts apart (`gapAccount`): the registration under way, from before its relay can start until its answer has gone out or failed, the open pair of the last answer that told a gap, and the gap of a lost topic, which is owed or goes with a frame that the session has not answered.
A session's registrations run one at a time (`registrationLocks`), so there is one of each at most.

| Event | Where | Count | After it |
| --- | --- | --- | --- |
| a registration begins | anywhere | 0 | it is under way, and an earlier answer's pair stays open beside it |
| the run sends its next frame under the answer's bind epoch, with or without `Envoy-Gap` | a pair is open | 0 | the pair is closed |
| the run sends its next frame, after a later read found another holder, or a later take replaced another process's lease record | a pair is open | as for a frame with no pair open | the pair is closed |
| a frame with `Envoy-Gap`, or the edge's repository mark | no pair is open, and a registration is under way | 0 | that registration's frame has told the gap |
| a frame with `Envoy-Gap`, or the edge's repository mark | no pair is open, and no registration is under way or its frame has told already | +1 | as before |
| the 200 that tells a gap has left the listener | a registration is under way | +1 | its own pair is open, in place of an earlier one |
| the 200 that tells a gap has left the listener | its frame has told | +1 | no pair is open |
| the registration answers anything but 200, its answer does not go out, or its 200 tells no gap | a registration is under way | 0 | an earlier answer's pair is open still, where nothing closed it meanwhile |
| the same | its frame has told | +1, the frame's notice | no pair is open |
| a `session_not_ours` or `session_gone` pass rejects the answer's entry or a later one | a pair is open | 0 | the pair is closed |
| such a pass rejects the entry that a registration under way wrote, or a later one | a registration is under way | 0 | its answer still counts, and opens no pair |

The gap of a lost topic goes its own way beside these counts and changes none of them:

| Event | Where | After it |
| --- | --- | --- |
| a topic is found lost | anywhere | the gap is owed |
| the run sends its next frame with that gap | it is owed | it goes with the frame |
| the session answers the frame `received`, `progress` or `done` | it goes with the frame | it is told |
| the frame ends in another way, or is sent without the gap | it goes with the frame | it is owed again |
| the 200 that tells a gap has left the listener | it is owed, or goes with a frame | it is told |
| a `session_gone` pass | it is owed, or goes with a frame | nothing of it is kept |

The listener pairs the answer and the next frame once, whatever their order, and a frame takes the oldest open pair.
Each count writes one `envoy.delivery` line with the outcome `gap` ("Event lines", below), and a new notice of a recorded loss has the one log line that "Gap notices" names beside it.
A pair records the revision returned by the registration's own entry write.
A pass that finds the session not this listener's to relay closes a pair only for `relayCancelNotOurs` or `relayCancelSessionGone`, and only where the revision the pass read is at least the answer's revision.
For a missing entry, the pass compares the cache's retained fence revision: the delete or purge marker's, or the lapsed entry's own; a cache with no retained revision supplies 0, which cannot close the pair of a later write.
A pass that read an older entry before the registration's write and settles after its gap answer leaves that newer pair alone.
A `relayCancelTermEnded` pass closes nothing.

Across a binding hand-over, an open pair follows the same bind rule as a move mark.
It remains valid unless, after the answer, an acquisition read found another process holding the binding or this process's take replaced another process's lease record; an earlier holder read cannot invalidate it when the bind completes later.
Where the binding passes between processes of the machine between the answer and the next frame, or where the evidence names a holder that never relayed (`holder-never-relayed`, `lease-without-binding`), this process-local pairing can be off by one: the pair can count as two notices, or the pairing can join notices the session shows apart.
The session shows one notice when the answer comes first, or where both have one key and the client confirms, and two when a gapped frame arrives before an answer under another key.

A gap does not see two removals.
One is an unframed message deleted inside the stream, which moves neither the stream's first sequence nor a consumer's floor.
The other is a removal at the stream's start that moved the reported floor of a session that sends no resume point.
A purge stores each consumer's acknowledgement floor at the stream's first sequence less 1 (the purge's `writeStoreState` in nats-server), and the consumer's info reads that floor, so after a purge the floor plus 1 is the first sequence and the relay's start sees no gap.
`checkAckFloor`'s correction of a consumer with nothing pending moves only the server's in-memory floor, so the info's floor stays where it was and the start still tells the gap.

### Consumers and restarts

`envoy_sessions_without_consumer` counts the sessions whose relay on this listener found no consumer at its last restart (`sessionRelays.looked`), until a restart, a repair or a registration's consumer call gives them one, or the relay leaves this listener.
The last look of a restart decides: one that finds none puts the session in the gauge, also where the restart meant to make the consumer again and could not, as where the server refuses each create, and one that finds a consumer takes it out, also where the restart then fails for another reason.
A restart whose first update of `AckWait` finds the consumer gone takes no look at what answers the second, so where another listener has made the consumer and the restart then fails before its create, the session stays in the gauge until the next restart or registration.
A restart that had not found the consumer gone, deletes it itself and then fails before its create is answered leaves the gauge as it was.
`envoy_session_consumer_missing_total` counts each session that enters the gauge.
It can count one absence twice: a registration's create ends only after the registration was answered, another listener has removed its consumer by then, the relay finds none before the create's landing takes the session out of the gauge (`land`), and the repair after that landing is refused.

A relay that finds no consumer looks again 1, 3, 7, 15, 31, 61, 91 and 120 s later (`lookAgain`), and pauses until the session's next registration only when the last look finds none.
That is longer than the time between two registrations of a session, so the relay still looks when the next one makes the consumer through another listener.
With fresh names a restart that finds the named consumer gone reads the session's record once more, for the count alone: where another process has changed the record so that it no longer says that the session has none, or where that read fails, the relay looks again and counts no find (`bus.ErrSessionConsumerUnsettled`).
Its waits do not begin anew there, as they do after a find that counts, so its next look can come later or earlier than after such a find.
Where it comes earlier, a message that another listener's session has taken and not yet confirmed can come a second time, until the next change.
That takes another consumer, which another process makes within the second after a look that found none, and before it a changed record or one refused read of it.
A call that makes the consumer after such a failed read counts no find either.
Another listener's restart may have deleted the consumer and not made it again yet.
An older build's listener does so in the first roll to this build, when its link to NATS comes back: it relays beside the lease holder until its next self-health check, at most 30 s later.
A listener of this build without a lease also relays beside the holder once its link comes back, on the same subject, and goes on until its receive term ends (`judgeReconnect` keeps the term, and `probe` accepts it).
A consumer that is back holds the session's own position, so the relay goes on from there.

A create of a session's consumer that brought no answer can still be made, also long after the listener stopped to wait for it.
While one is under way (`bus.SessionConsumers.CreateUnderWay`), this listener sends no second create of that consumer: a registration is answered with a warning that the consumer is still starting, and the relay looks for it.
Both ask first which path serves the session: where another one does, the registration is refused with `path_elsewhere` and the relay ends.
The first look comes 2 to 3 s after the listener stopped to wait, at a time that depends on the session's id, and each next wait is twice as long, up to 30 s.
The looks end when the consumer is there or the session has ended, and a consumer that is there is delivered to at once.
A consumer with another start than the create's is another call's, so it does not show that the create has ended.
Where it starts no later than the create, the session gets its messages from it at once.
The listener makes no such consumer again until 60 s after the create was sent, since that would send a second create beside the first.
A create counts as lost once a look finds no consumer 60 s or more after it was sent; an earlier "not found" proves nothing, since the server also gives it for a consumer that it is still making.
That look sends the create again, at the start that the lost one carried or at an earlier one that a failed restart had left, so the session needs no new registration and gets every message from the start that it was told.
Where the lost create started after a loss of messages and no answer 200 to a registration left while it was under way, a message of the new consumer tells the session of the gap (`bus.SessionConsumers.LossTold`).
A registration that asks for an earlier start than the create's is answered with its own start.
Before the relay delivers from the consumer that it finds, it compares the consumer's start with the one in the session's record, and makes the consumer again where the record promises an earlier one (`bus.SessionConsumers.SetPromised`).
A create that was cut off with its connection after it was sent is held to the same 60 s, and so is one whose time ended while it was written; one that never left the listener is not.
A registration whose own create was cut off with its connection is answered with the create's start and the same warning, not refused.
Where NATS refuses the listener that look, for want of the grant to manage consumers, a registration is refused with `no_grant`, and the relay ends until the session's next registration.

This rule has two limits:

- Only the process that sent the create knows of it.
  Another listener, or this one after a restart, can send a second create of the same consumer while the first still runs.
- A session that ends and registers again while its create is lost waits until that create counts as lost, 60 s or more after it was sent.

The looks hold no restart turn, and all of them count as one find.
For the restart count, a look that finds no consumer while the create can still be made is no look, and the one that finds the create lost is a start of the relay that finds none.
Each marks the session, so a registration meanwhile makes the consumer, and it wakes the relay at once.
A consumer that is lost again once the session has left the gauge is a new find, with a bound of its own.

`envoy_session_consumer_restarts_total` counts the restarts of session consumers (`consumerLooks`).
The listener that relays a session counts one each time it finds that the session's consumer is not the one it last found, whoever made the new one, by whichever call, and whether or not that call got its answer.
A consumer is known by its creation time.
A listener relays a session from the first bind of its receive term until that term ends, while the session's entry names consumer delivery on its machine and the listener does not run with `ENVOY_NO_SESSION_CONSUMER_GRANT=true`, whether or not a relay of the session runs.

It looks at these points, each time at a read made under the session's lock that the look still holds, so the looks come in the order of their reads.
The one read made without that lock is the list of the binding's gain.

- each start of its relay, at the consumer that the start read and at the one it ends on;
  the first start after the binding's gain takes the consumer from the gain's list, and where a call of this listener on the session's consumer ended since that list began, or since an earlier gain's list that a relay still holds, it reads the consumer once more, for at most a second, since that call can have made it again (`bus.SessionConsumers.OnTheConsumerNow`), while the check after a pause still compares with the consumer of the list;
  that read gives the start its facts and leads to no other restart, which would have a message sent again that another listener's session is working on, so where it fails the start goes on from the list, and is no look;

- a start of its relay that finds no consumer;

- each registration it serves, once that registration has written the session's entry (`consumerLooks.registered`);

- each repair (`repairRegistered`);

- its own delete of the consumer (`tryDelete`), where it had looked at the session before: it also deletes the consumers of sessions that other listeners relayed.

Each call answers what it read and did, in order (`bus.SessionConsumerStep`), and the read is the look, also where the call then fails.
A registration that does not write the session's entry and a pass of a relay that was told to end are no looks: they leave only what they did, and that they found none.
A create is one object that holds the consumer's name, the stream's last sequence read before it and how it ended (`bus.SentCreate`), and whoever sends it records that end there.
So a create that ends after its registration was answered is no look either, and the repair that follows it reads the consumer.
A create that was refused, or that no server took, made nothing, and neither did one that was not sent because an earlier one can still be made.
The listener keeps each create that was answered, and the last 256 that got no answer (`openCreatesKept`), until a look finds a consumer: with fresh names a relay that never gets an answer sends more at each retry, and with fixed names one more each time that a create counts as lost.
Each relay keeps its own in the same way, and its next start takes their boundary and gap.
After more than 256 creates with no answer, and no look that finds a consumer, a start on the consumer of an older one leaves the boundary too low and does not tell the gap, and its restart can count under another cause, with a record that names another reading, relay or run.
With fixed names every consumer of a session has one name, so the listener takes a consumer that it finds after a create with no answer for that create's, also where another process made it.
It does the same where the server answered the create with that consumer: the server answers two creates of the same settings alike and names no maker.

A replacement that a pass of the relay began explains one consumer (`begunReplacement`).
It begins once its reservation is written with fresh names, and once its delete may have reached the server with fixed names: a delete that no server took began nothing.
It does not explain the consumer that it set out to replace: the replacement before it does, where the listener has found no consumer since that one began.
It ends at the first consumer that its create is answered with or that a look finds, the old one included, and where a call finds no consumer while no replacement is open.
A consumer that an answered create made keeps the replacement that the create was sent for, also where the relay has begun another since.
Open is the operation in the session's record with fresh names, and with fixed names the kept start of a restart, for as long as the listener remembers the restart that kept it, so a replacement that was given up, as at the consumer limit, does not hide a loss.
The first consumer it finds counts nothing, unless its relay had looked before and found none, also in a pass that then failed to make one, and a consumer found again after the relay found none is the same one and counts nothing.

It forgets what it last found:

- when the session's record names another listener, or its registration replaced a record that did, or none;
  a change that it hears of only after a later look is passed over, by its place among the changes that the session registry recorded (`session.Change.Order`);

- when it binds again, unless the bind finds no other holder (branch `same`);

- when the session's record ends, except for its own delete of the consumer and the repair after that delete, and two to three consumer sweep intervals after that end, on a timer of the process's own (`startEndedSessionPrune`), which runs also where this listener makes no delete or holds no lease and leaves a session whose delete is under way, or waits in a batch of deletes tried again, to its next pass.

Each relay keeps its own creates and the `consumer_recreated` records that it owes (`relayLooks`).
It writes those records at its next start or its end, also where the session's next relay has begun by then, so a record has the boundary of the relay that owed it.
A start whose read of the stream names no identity writes none of them: it pulls, and they wait for the relay's next start that reads an identity, or its end.
A relay that ends before it started writes them with the ids and the boundary of the run that started last before it, also where that run started only after the relay began.
A count made while no relay runs is owed by the next relay that begins, and where none does, whatever makes the listener forget the session writes its record, the listener's stop included ("Relay log records", below).

The `reason` is one of these:

- `redeliver`: a restart of this listener's relay began to replace a consumer with messages awaiting an acknowledgement, and anything but this listener's repair then made the new one.
  A restart keeps such a consumer and has the server put the messages back, which counts nothing, except where a pull request waits on the consumer, the filter changed, the message that the relay's probe looked at is outside it, or the consumer is past the stream's end.
  No alert reads this reason.

- `lost`: the relay, or a registration or a repair of this listener, had found no consumer while no replacement was open.
  A restart that read the consumer and then found it gone, at an update or at its last read before the delete, found none.
  It counts one, also where another process had made the consumer again before the restart made its own.
  With fresh names, the listener reads the session's record again before it says so (`gone`, in `consumernames/names.go`), since a replacement by another process between its two reads looks the same.

- `repair`: this listener's repair made the consumer, or a registration made a consumer again that starts later than the session asks, than its resume record says or than the registration's last pass left the session (`owedBefore`, `passPlace`).

- `other`: a restart of the relay began to replace a consumer with nothing awaiting, such as one whose next sequence was past the stream's end or one with a waiting pull request of a lost connection (`RestartAtFloorDroppingRequests`), or something else than this listener replaced it, as at a hand-over between two processes.
  A replacement that another process began and a call of this listener finished counts here too, since that call read no missing consumer, and where the call is a pass of the relay, the record names that pass.

A start that keeps its consumer (`keepAtFloor`, `KeepListed`) counts nothing, whether or not it had messages put back.
Each restart that deletes and creates the consumer writes one INFO line before its delete, `a relay restart makes the session's consumer again`, whose `cause` is `waiting_request`, `filter_changed`, `past_stream_end`, `consumer_gone` or `starts_later`.
A restart that begins again because another process wrote the session's resume record first writes that line again where it again replaces a consumer that it read.

The count is an estimate, because a listener knows only what it found.
It is wrong in these cases:

<!-- restart-count-windows:begin -->

- `between-listeners`: a replacement between the last look of one listener and the first look of the next counts nothing, as when a listener stops, or loses the session, before its restart's create is answered.
  The same holds for one listener that forgot what it had found, as at a bind that reads another holder where there was none (`holder-never-relayed` and `lease-without-binding`, above).

- `session-end`: a replacement between the last look and the end of the session's record, or across that end, counts nothing, unless the listener finds the consumer at its own delete, or its repair after that delete finds none first: another listener's sweep or the server's inactive threshold can take the consumer first; and a delete that comes after that timer has forgotten the session counts nothing, as where more sessions end together than the deletes before it take (`sessionConsumerSweepCap` in each pass), or where each delete of the session until then failed before it read the consumer.

- `two-between-looks`: two replacements between two looks count as one.

- `two-listeners`: a replacement counts twice where two listeners relay the session at once, also where one of them did not hear that the session had moved, as when it was cut off, and another process of its machine served the registration that brought the session back.

- `same-binding`: a replacement counts twice where the process loses the binding, another process replaces the consumer and counts it, and the first binds again and finds no other holder.
  With a lease this needs a process that no bind handed to the relay loop had found: one whose lease record it never read, or read only before a record that it could not read replaced it, one without a lease that it never saw or whose subscription it took for its own, or one that it saw only in a bind that ended before that.

- `first-consumer`: a session's first consumer counts one where the relay looked before that consumer was made, as after a first registration whose create failed once it had been answered.

- `unknown-begin`: a replacement that a restart of the relay reserved counts `other` instead of `redeliver`, and its record names a later run, where the relay did not learn that it began and another call finished it: the reservation's answer was lost, or the process stood still past the create's bound (ten seconds) before it sent the create.

- `made-between-reads`: with fresh names, a loss whose consumer another process makes again between a call's read of the consumer and its next read of the session's record counts `other` instead of `lost`: the record then names the new consumer, and does not tell why.
  The same holds where that next read of the record fails.

<!-- restart-count-windows:end -->

A NATS server that runs in no cluster and starts again during a restart can make the listener take the consumer that it keeps for another one, since the server answers an update from the time of its own start.
That takes a second event: another process makes the consumer again between the restart's two updates of `AckWait`, or another process's restart has just set `AckWait` back, so that the server's old copy shows exactly the settings that this restart sent.
The start then names a wrong creation time, and until the relay's next start:

- `envoy_session_consumer_restarts_total` counts a replacement under `other`, which in the second of these orders never happened, and one more once the true time is found.

- After a pause the relay starts again after the last confirmed message, so unconfirmed messages can come once more.

- No read of the consumer's floor clears the relay's record.

No message is lost.

### Maximum gauges

A histogram registered with a maximum also serves `<name>_max`: for each label set, the largest observation of the last 2 minutes, exact over a sliding window on the caller's clock, and 0 for a window with no observation.
The probe's `envoy_probe_send_to_receipt_seconds` has one, and the listener's histograms keep their series and serve no maximum.
The window is `maxWindowBuild` of `internal/metrics`, 2 minutes unless a test build sets `-X github.com/sjawhar/envoy/internal/metrics.maxWindowBuild=<d>`.

## Registration refusals

`envoy_registrations_refused_total{cause}` counts each refused `POST /v1/interests/subscribe` once, where its answer is written.
Each refusal site of the route passes its cause to the writer it calls (`cmd/listener/registration_refusals.go`).
Where that answer is a `503` and the request has renewed no role yet, that writer first records a missed renewal of each role of the session that the listener's own copies name (`registrationRefusals.refuse`, `store.Registry.RecordRenewalFailures`).
So a second process of the session gets no role of a first one that still registers and is refused.
A `403` records none, and neither does a `503` to a caller whom the record or the entry could not judge and whom the listener's own copy of the entry refuses (`listenerDeps.copiedEntryRefuses`): a stranger could else keep the role from the session.
A `503` that is written before `subscribeHandler` has read the request's body records none either, since no session is known there.
The route's writer is wrapped in `v1API` (`registrationRefusals.countUncaused`), right under `checkRefusalCodes` and outside the request record, the startup gate and the auth middleware: an answer of status 400 or above written before any cause of the request is counted counts once under `other`, with a WARN that names the route and the status.
The route runs through the request record, the startup gate, the API auth middleware (`apiAuth`), `subscribeHandler`, `registerSession`, `registerPass`, `sessionDelivery.consumerFor` and `answerRegistration`, and the auth middleware's refusals count for this route alone.
Each item below names a cause, the function that writes its refusal, and how it arises.
A cause marked fault-only is one no listener process makes without a fault: a test makes it on the listener's own handler chain in its own process, with the store or the connection the fault needs failing.

<!-- registration-refusal-causes:begin -->

- `not_ready` (`startingGate.ahead`): the `/v1` gate is still closed, before NATS is connected and the caches are warm, answered 503 `service starting`.

- `host_not_allowed` (`apiAuth`): a listener with no bearer configured gets a `Host` it does not serve, answered 421.

- `content_type_not_json` (`apiAuth`): a body whose `Content-Type` is not `application/json`, answered 415.

- `caller_address_missing` (`listenerAPIAuth.readForwardedCaller`): a request from a forwarding proxy (`ENVOY_TRUSTED_PROXY_RANGES`, and Google's front ends at an edge listener) names no forwarded caller address, answered 400.

- `proxied_without_broker_token` (`refuseProxiedWithoutBrokerToken`): a request through a trusted proxy (`ENVOY_TRUSTED_PROXY_RANGES`) presents no broker token the listener verifies, answered 401.

- `tokens_opening` (`refuseBrokerToken`): a broker token presented while the listener's broker token check is still opening, answered 503 `service starting`; fault-only

- `broker_unreachable` (`refuseBrokerToken`): the secrets broker gave no answer to the token's introspection, answered 503.

- `rate_limited` (`refuseBrokerToken`): the caller's address has no token check left in its bucket, answered 429.

- `token_check_failed` (`refuseBrokerToken`): the spent-proof store did not answer, answered 503.

- `token_not_active` (`refuseBrokerToken`): the broker says the token is not live, answered 401 with the not-active code.

- `token_refused` (`refuseBrokerToken`): any other broker token the listener did not admit, a bad proof among them, answered 401.

- `membership_held` (`refuseHeldBrokerToken`): the broker answers the token's person held, answered 401 `MEMBERSHIP_HELD`.

- `membership_lapsed` (`refuseLapsedBrokerToken`): the broker's deadline for the person not being held has passed, answered 503 `BROKER_UNAVAILABLE`.

- `delegation_only` (`apiAuth`): a delegated broker token, which serves only `POST /v1/messages/send`, answered 403 `DELEGATION_ONLY_TOKEN`.

- `token_not_admitted` (`apiAuth`): an edge listener gets a broker token of no project it serves (`EdgeAdmits`), answered 403.

- `edge_credential_refused` (`apiAuth`): an edge listener gets a credential that is not a broker token, answered 401.

- `identity_issuer_unavailable` (`refuseIdentityToken`): an identity token the listener could not check, because its issuer's discovery or key set could not be read, answered 503.

- `identity_token_refused` (`refuseIdentityToken`): an identity token the verifier did not admit, answered 401.

- `broker_token_required` (`apiAuth`): a listener whose only credential is a broker token it requires, one bound off loopback without `ENVOY_API_ALLOW_UNAUTHENTICATED=1` (`listenerRequiresBrokerToken`), gets a request from a peer outside `ENVOY_TRUSTED_PROXY_RANGES` that presents no broker token, whatever its `Authorization` header holds, answered 401.

- `unauthorized` (`apiAuth`): a listener that takes a shared bearer or an identity token gets no credential it admits, a wrong bearer among them, answered 401.

- `method` (`subscribeHandler`): a method other than `POST`, answered 405.

- `body_too_large` (`readAPIBody`): a body past the 4 MiB `/v1` limit, answered 413.

- `invalid_json` (`readAPIBody`): a body that is not JSON, answered 400.

- `session_id_missing` (`subscribeHandler`): a body with no `session_id`, answered 400.

- `session_id_reserved` (`subscribeHandler`): a `session_id` in the address namespace reserved for task subagents (`contracts.TaskSubagentPrefix`, `subagent~`), answered 400.

- `session_not_bound` (`subscribeHandler`): a broker token that acts as another session (`sessionNotBound`), answered 403.

- `port` (`subscribeHandler`): a `port` above 0, answered 400.

- `topic_not_in_project` (`edgeTopicHold.refusal`): an edge listener gets a topic of no project the token lists, answered 403; so does any caller except Dispatch on a listener that is not an edge for an explicit topic of a private project its own broker token does not name (`privateHold.refusedTopics`).
  Registration continuity is checked before `dropRefusedStored` holds the session's stored interests and role claims to that rule; where the listener found a newer registration, or has no known-session store open, a registration with a broker token is refused without that; with no store open, one without a broker token is answered `known_record_unreadable`, or 403 where the session's entry names a key.
  Wildcard interests stay accepted and their messages are judged at delivery.

- `repository_not_in_project` (`edgeTopicHold.refusal`): an edge listener gets a GitHub topic of a repository of no project the token lists, answered 403.

- `repositories_unknown` (`edgeTopicHold.answerRepositoryOutage`): an edge listener's read of the projects' repositories gave no whole answer, answered 503.

- `private_projects_unknown` (`edgeTopicHold.answerRepositoryOutage`, `dropRefusedStored`, `writeEdgeReleaseRefusal`, `subscribeHandler`): a listener that is not an edge holds no list of private projects it may act on, and a caller other than Dispatch needs that list for a topic of a project its own broker token does not name, for a holder epoch it states for a role of one, and, where its registration is refused for a private project's topic, for the role claims that the session holds, answered 503 with `Retry-After: 1`; fault-only
  While the known-session store is unavailable, a registration gets this answer too where only the list can say whether it would remove stored private scope.
  Before that answer a listener that is not an edge checks who may register the session, by the session's record and, where that names no key or cannot be read, by its entry.
  It refuses a caller that may not with 403, or with 503 `known_record_unreadable` where the entry does not name a caller with a broker token.
  Where the record cannot be read, a broker token that the entry names still has the session's entry and roles renewed.
  Where the entry cannot be read either, a caller without a broker token whose request needs the list changes nothing (`subscribeHandler`).
  The missed renewals are recorded then, for such a caller only where the listener's own copy of the entry does not refuse it (`listenerDeps.copiedEntryRefuses`).
  The listener holds no list only while no read of `envoy_private_projects` has answered since its start, while for longer than 30 s neither a full read has succeeded nor the stream's leader has said that nothing was written since the last one, while its NATS grant refuses those reads (a grant from an auth service older than `natsgrant.PrivateProjectsRead`), once the bucket or its completion marker went missing after a synced listing (with `ENVOY_STREAMS_OPERATOR_MADE=1`, while either is missing at any read), while that marker is one that Dispatch did not write (`bus.PrivateProjectsMarker`), or once a read failed after a reading that found the bucket missing or unsynced before the first synced listing, a reading no failed read keeps (`privateProjects.failed`).

- `registration_not_proven` (`subscribeHandler`): a caller that presents neither the current key nor the current proof of the session's registration, nor a token of the person it names (`errRegistrationContinuity`), answered 403.
  The current key is the one that the session's known-session record holds, and the person is the one whose principal recorded it (`session.Admission.RegistrationKey`); a registration of the principal that the record names, and that recorded the key itself, is not asked for a proof.
  At a listener that is not an edge, a registration of any caller but Dispatch that carries no broker token is refused so too where the session's stored entry was written with one (`unboundRegistrationAuthority`), whatever the known-session record says, while the known-session store answers.
  It is refused so too where the session's known-session record names a private project (`unboundRecordAuthority`), or with 503 `private_projects_unknown` where that record names a project and the listener holds no list of private projects.
  Where no known-session record names the session's key, a registration of any caller that carries no broker token is refused so too where the session's stored entry, still within its lifetime, names another key, or was written with a broker token of another person and names no key (`entryRule`), also while the known-session store is away.

- `registration_move_refused` (`subscribeHandler`): a registration whose broker token names a registration to replace (`prior_registration`) may not replace it, answered 403.
  Either the token does not attest the Sandbox and the session of a person's pod, or the registration holds no key or still holds the replaced one, and nothing is read; or the session's known-session record does not hold the principal and the key that the token names, or already names another Sandbox's move (`session.ErrRegistrationMoveMismatch`).
  A session with no known-session record registers as a first registration, whatever registration its token names.
  While that record names a move that is not complete, a registration whose token names no registration to replace is refused so too.
  The stored value under the session's own key says all of this, so the answer is 403 also while a chunk of a large record gets no answer.
  Where that value gets no answer either, the answer is the 503 `known_record_unreadable`: the listener's own copy of it can be older than the move.

- `known_record_unreadable` (`subscribeHandler`): the session's known-session record could not be read or cleared before the registration (`session.KnownSessions.AdmitRegistration`), not read before a registration that is refused for a topic changes the session (`JudgeRegistration`), or not read before a registration that would remove stored private scope, or else no such record names the session's key and the session's entry does not name the caller (`entryRule`), answered 503 with `Retry-After: 1`.

- `edge_bus_unavailable` (`writeEdgeReleaseRefusal`): the bus did not answer an edge listener's release of the session's claim of another project's role, or, on a listener that is not an edge, the release of a claim of a role of a private project the caller's own broker token does not name (`edgeTopicHold.releaseRefusedRoles`, `dropRefusedStored`), answered 503; fault-only

- `edge_release_failed` (`writeEdgeReleaseRefusal`): the bus answered an edge listener's release of the session's claim of another project's role, or, on a listener that is not an edge, the release of a claim of a role of a private project the caller's own broker token does not name (`edgeTopicHold.releaseRefusedRoles`, `dropRefusedStored`), with a failure, such as a claim record no read decodes, answered 503.

- `registration_repair_failed` (`narrowRecorded`, `dropRefusedStored`): a listener could not narrow the session's recorded projects to those the token of its registration names (`session.SessionRegistry.NarrowTokenProjectsWithin`), or a listener that is not an edge refused a caller other than Dispatch for a topic of a private project its own broker token does not name and could not hold the session's stored interests to that rule; fault-only
  Its narrowing, its read of the interest row from the bucket's leader, its judgement of a row missing there, its removal of the refused topics, its strict repair of the consumer's filter (`sessionDelivery.refollowStrict`) or its write of the known-session record failed, answered 503 with `Retry-After: 1`.

- `not_requested` (`sessionDelivery.consumerFor`): a registration that asks for no session consumer, answered 409.

- `invalid_session_id` (`sessionDelivery.consumerFor`): a session id that can name no session consumer, holding a dot, a star, an angle bracket, a slash, a backslash or whitespace, answered 409.

- `consumer_error` (`sessionDelivery.consumerFor`, and `registerUnchanged`'s wait for the session's lock): the listener holds no session-consumer connection, NATS names an end of the stream before the start of a consumer it must create and it is not known yet whether the stream lost messages, or the consumer call failed for a reason no other cause names, answered 503; fault-only

- `no_grant` (`sessionDelivery.consumerFor`): the listener's NATS grant may not manage session consumers, answered 503.

- `too_large` (`sessionDelivery.consumerFor`): the consumer's filter is too large for the bus, answered 413.

- `consumer_limit` (`sessionDelivery.consumerFor`): the stream holds as many consumers as its `max_consumers` allows, answered 503; fault-only

- `path_too_old` (`sessionDelivery.consumerFor`): the session's program takes its mail on the old path alone, and the session moves to another or is on one, answered 409 with the line that says which version to install. `envoy-agent` tells its agent once, in a message that starts a turn (`internal/beside`, `cutOff`).

- `path_elsewhere` (`sessionDelivery.consumerFor`): the session moves to another path, or is on one, answered 503, so the program tries again. `envoy-agent` tells its agent, as for `path_too_old`, once the session has had no registration for 15 minutes (a move waits up to 12 for the old logins to end).

- `path_unknown` (`sessionDelivery.consumerFor`): which path serves the session is not known now, and the registration asks for something that does not stand yet, answered 503.
  The message names what is missing: the record of the session's moves cannot be read or says unknown, no record names a move that the sign-in service has counted, or that service does not say the path.

- `registry_unavailable` (`subscribeHandler`): the read or the write of the session's entry failed, answered with the store's error: 503 where the bus gave no answer, and 403 where the NATS server refuses the listener that read or write; fault-only

- `store_unavailable` (`subscribeHandler`): another store or consumer call of the registration failed, a NATS reconnect among them, answered with the store's error; fault-only

- `interest_plan_conflict` (`registerSession`): another writer stored the session's interest row under each of the registration's three plans, answered 503; fault-only

- `answer_unrecorded` (`answerRegistration`): the known-session record's write lost to a record written since the admission, or the bucket's leader names another principal, or this principal with other projects or none recorded under it (`session.ErrPrincipalUnrecorded`), answered 503; fault-only

- `answer_store_error` (`answerRegistration`): the known-session record's write failed otherwise, or a move's (`session.Admission.Moving`) found the store no longer open, answered with the store's error, or the reconcile of the record's topics with the session's interest row that runs once the record lands failed, answered 503 with `Retry-After: 1`; fault-only

- `other` (`registrationRefusals.countUncaused`): an answer of status 400 or above the route wrote before it counted a cause, or the zero `refusal.Cause`, the one value outside this list; no site names it, and a test holds it at 0 for every refusal it drives.
<!-- registration-refusal-causes:end -->

## Relay log records

`ENVOY_RELAY_LOG=1` makes the listener write one record at each point of a relay's life and at each bind of the machine's binding.
A reader outside the process, such as a load harness, checks each boundary against its own reads of the stream, splits each relay's receipts by it, and applies the `binding` rule to each bind to compare the `binding` series with it.
Unset or `0`, the default, the listener writes none of these records, and any other value refuses the start, naming the setting (`internal/config`).
The normal and observation builds write the same records with the same writer.
With the setting off, registration start-cause tracking is disabled; delivery identity and move accounting still keep their own state.

Each record is one INFO line whose `msg` is `session relay record`, with an `event` field.
A relay record carries `machine_id`, `process_id`, `session_id`, `relay_id` and `run_id`, and a bind record carries `machine_id`, `process_id` and `bind_id`.
The process id is the id of the process's lifetime (`metrics.ProcessIdentity`, 32 hexadecimal digits), made once at the process's start, so two processes of one machine have two; a relay id is new at each relay start, a run id at each run's start, and a bind id at each bind.
So the records of sessions whose events interleave split by listener, process, relay and run.

| `event` | Written when | Payload |
| --- | --- | --- |
| `bind` | each successful bind of the machine's binding, at the start of a receive term before its gain reaches the relay loop, or within a term, which starts no relay | `bind_id`; `branch`: `holder`, `same` or `none`; `holder_push_bound`, `holder_deliver_subject` and `holder_created`, each where the read that judged gives it; `deliver_subject`, this process's own; `process_start`; `read_at`; `read_at_source`: `consumer_info`, `stream_info` or `lease` |
| `relay_start` | the relay's first successful consumer start | `cause`: `binding` for a relay a gain made, `registration` for one a registration made, `cache` for one a cache change outside a gain made, or `other`, and where notices combine, `binding` comes before `registration` and `registration` before `cache`; `last_seq`; `move_kind`, on every start: `machine` or `binding`, the kind of the move its judgment counted in `envoy_session_relay_moves_total`, or `none` for a start that counted none; for a start a gain made, `bind_id`, `consumer_created`, `consumer_delivered` and `move_counted`, the inputs and the result of its move judgment |
| `run_replaced` | a new run replaces a run of the same relay | `cause`: `new_epoch`, `resumed_after_end`, `returning` or `other` |
| `consumer_recreated` | once for each restart that `envoy_session_consumer_restarts_total` counted ("Consumers and restarts"): written at the relay's next start or its end, or where no relay of the session runs, at the point where the listener forgets the session, as after its delete of the consumer; lost if the process ends first | `relay_id` and `run_id`, the relay and run whose restart began the replacement, else those whose create made the consumer, and otherwise those of the start that writes it, or of the last run where none does, both empty where no relay ran since the session's record began; `last_seq`, the stream's last sequence as the create read it, or else as the start that writes it read it, or an earlier reading where nothing read the stream since; where the stream is replaced between the create's read and the create, it is the reading of the start that keeps the new consumer, and the old stream's last sequence only where no start keeps it; and `boundary`, the relay's then, which only a restart of the relay raises, and only where its reading was higher |
| `boundary_raised` | a successful start that kept the consumer leaves H above its value before that start, or, on a relay's first start, above that start's `last_seq`; also where the same start writes a `consumer_recreated` of an earlier create, and never where its read of the stream names no identity | `last_seq` and the resulting `boundary` |
| `forget` | a run forgets its frames | `cause`: `pause`, `pull_end`, `hand_over` or `other`; `stream_seqs`, the stored sequences of the frames it forgot |
| `relay_end` | the relay finisher ends the relay | `cause`: `not_ours`, `session_gone`, `binding_lost`, `listener_stopping` or `other`; `open_receipts`, the count the end adds to `envoy_session_delivery_open_receipts_total` |

A reconnect's new pass writes no `relay_start` and no `run_replaced`: it writes the `consumer_recreated` of a restart it finds or the `boundary_raised` of a raise, and the retirement of a pause's probe before it writes the `forget` of the probe's token where the session has not answered the probe `done` or `nak`.
A relay writes `relay_start` only once a run of it has started the session's consumer, but each replacement of its run and its end whether or not one has.
So a `run_replaced` can come before its relay's `relay_start`, and a relay that ends before any successful start writes its `relay_end` with no `relay_start` and with 0 open receipts.
A relay end's `cause` is the one whose decision the run recorded first: the run's own lookup of its session, or a stop of the run by the relay loop or by the listener's stop, so a stop that comes after that decision records nothing and does not change it.
A run that replaces one whose end was decided for a cause that ends its relay, as a registration of a new epoch heard after that decision does, starts a relay of its own, which writes `relay_start` rather than `run_replaced`.

A bind's branch is `holder` where the bind's read of the durable, or of the lease at a bind that is not the process's first, found another process holding the binding, otherwise `same` where this process held the binding before, and otherwise `none`, a first bind that found no holder.
The `binding` series and the record take the same judgment.
The holder fields are what the durable's info answer says: that it is push-bound, its deliver subject and the durable's creation time.
Where only the lease record named the other holder, at a bind that is not the process's first, they are that lease record's: its deliver subject, and that the durable was not push-bound, with no creation time.
`read_at` is then the time the server stamped on this process's own lease record, which replaced it.
The answer names no process, so the record names no holder process: a reader matches the evidence to a process by its own knowledge, such as the `deliver_subject` another process's bind record names.

`process_start` and `read_at` are on the server's clock.
`process_start` is the timestamp of the stream info answer the listener reads after it connects and before `/v1` opens, the start that the `binding` rule compares consumers' creation with.
`read_at` is the timestamp of the durable's consumer info answer that judged the bind (`read_at_source=consumer_info`).
A not-found answer carries no timestamp, so after one, `read_at` is the timestamp of the stream info read that follows it (`read_at_source=stream_info`).
The durable always uses the fixed name `listener-<machine id>`; the session naming mode changes neither this read nor its cursor.
No local time stands in for either.

Each successful bind publishes its values into the listener's evidence holder.
The first bind of a receive term does so before it gives the relays that term (`sessionRelays.setOwned`).
The relay loop copies the evidence of that gain into each relay and run it starts.
A start record reads that copy, never the process's latest bind.
A start judges its move once, after it read the session's consumer, and copies the inputs and the result into its record, so a later bind, a cleared session list or the old run's cancel changes neither the record nor the count, and holding the record's line delays neither the relay loop nor the count.
Relay starts run apart from the bind, so a start that a gain made can be written after a later bind of the same process, and a relay's end after records of later relays.
Join each `relay_start` to its `bind` by `bind_id`, and a relay's records by `relay_id`, never by the order of the lines.

### Losing the receive term

The first successful subscription for a receive term sets relay ownership: `sessionRelays.setOwned` takes the term as a `relayTerm`.
Under a lease, the term holds the receive term's context and reads from the lease how long the lease term has before it is lost and before it is handed over (`leaseRelayTerm`); without a lease, it holds only the context.
`setOwned` ignores a term whose context has already ended.
The relays' calls to NATS are bounded by the term they follow: a call ends when the term's context ends or, under a lease, when the time before the loss runs out (`sessionRelays.termContext`, `sessionRelays.fencedTerm`); a restart's keep of a listed consumer (`bus.SessionConsumers.KeepListed`) is one of them, while a restart's setting back of `AckWait`, above, is still sent after the term has ended. A relay acks or naks a message it took and judged, as it withholds or gives it back, only while the term its pull was held to lasts, leaving it unanswered for the next relay after that (`termAcker`).
Ending the receive term clears ownership (`sessionRelays.clearOwned`).
A pod that finds another pod holding the lease passes how long its hand-over wait has left; a pod whose term ends another way passes nothing.
Tests give the relays a term that never ends (`setOwned(endlessTerm())`).
A receive term ends when its lease term does, when the listener stops, or when the pod leaves the durable to wait it out (`leaveDurable`), which a policy correction that goes unanswered or crosses a reconnect also does.
A health probe or rebind that keeps the durable leaves relay ownership as it is; a rebind updates the binding evidence.
The probe has the listener bind again (`resubscribe`) where a read answers that the durable does not exist, or where two reads `durableProbeConfirm` apart both find it without a push-bound subscription on this listener's subject; a read that gets no answer changes nothing.
Before receiving, the pod waits out a push binding unless the lease record carries `stale_binding` and the durable has this build's policy.
After a reconnect in place, another policy or another deliver subject ends the pod's subscription and relay ownership; it waits again under the same lease.
On that rebind, and on a replaced connection (`keepsDurable`), another policy or a push binding on another subject ends them in the same way.
There, an unbound durable with this build's policy is bound again on the subject that it names, and the term goes on.
Without a reconnect, the active holder can correct another build's policy without ending its subscription.
For an unbound durable under another build's policy, the holder proves a subscription on a new deliver subject before moving the durable to it while correcting the policy.
The [two-build rules](../cmd/listener/README.md#two-builds-of-the-listener) describe the wait for outstanding messages and the fallback when NATS still refuses that move after 10 s and the durable stays unbound.

The durable's read cannot tell two subscribers on one deliver subject apart.
With the delivery lease only its holder receives during ordinary operation.
Two listeners can still receive on one subject where one has no lease: a second pod without the lease grant or a second edge pod, once a connection comes back, or an older build on a subject the holder fell back to.
If an old build bound the durable during a cut, both builds can also handle a message for about one round trip before the returning holder's read ends its subscription ([two-build rules](../cmd/listener/README.md#two-builds-of-the-listener)).
An overlap between leased pods can last a few seconds after the lease's bucket was deleted: a new pod took the absent record while the old holder was still valid, and the old holder's receive link drops and comes back.
Both then handle the durable's messages, and both relay.
A relay start that finds a message awaiting acknowledgement while the other relay's pull request waits makes the session's consumer again at its acknowledgement floor, which ends the other relay's pull.
So the two can take the consumer from each other, send waiting messages again and change their arrival order.
The session's plugin drops repeats by message identity.

A change from owned to not owned also sets a loss latch beside the changed flag: a repeated `false` sets no second loss, and a later `true` does not clear it.
The relay loop, once it has checked that the listener is not stopping, takes and clears the latch with its batch of notices.
With the latch set it calls `stopAll` with the term-ended cause, reported as `binding_lost` in relay events. It ends the old relays before starting the relays of the latest gain.
So a loss and a gain that reach the loop together end the old relays before the gain's relays start, and no run of an old relay sends a pull request after that.
In that window the gain's relays restart, and send again the frames waiting for an acknowledgement, as a rewind out of a pause does.
The line `session relays follow the receive-term election`, with its `relaying` attribute, is written once for each change of ownership. Draining the latch writes no new line.

With the setting off, the listener writes none of these records, and neither the counting this section and "Delivery and traffic series" describe nor the loss latch writes a line of its own, apart from the `envoy.delivery` line of each counted outcome ("Event lines", below): the relay's lifecycle (a bind, a loss of the binding and the bind that follows it, a relay start, a run replacement, a new pass, a consumer recreation, a forget and a relay end) writes the lines of the relay's own work alone.
The one exception is a loss and a gain that reach the relay loop together: each run of a lost relay that held a pull writes the hand-over line that `sessionRelays.handOver` writes for a binding loss (`relayHandOverLines`), the same line it writes when the loop reads a loss alone.
No other line is added.

## Event lines

The listener, Dispatch, the webhook intake receiver, the role service and the daemon write one structured line on standard error for each event that the traffic measurement counts, at the place in the code where the event occurs (`eventline`).
The events are each delivery outcome to a session or a role, each answer a program sends on a service durable, each webhook delivery, each answer of the session delete route, each session's start and end, each role send and each JetStream API error answer.
A program writes the line on each path that ends with the event, and only there.
No line changes how a program delivers, answers or acknowledges, and no program serves a metric series, keeps a census, reads the stream or holds a bucket or a grant for the measurement.
The measurement reads the lines with the query files of "The measurement's numbers", below.

### The form of a line

Every line goes through `internal/logging`'s `NewCloudHandler`: one JSON object a line, at INFO, in the form Cloud Logging reads, whatever handler the program writes its other logs with.
The listener, the intake receiver, the role service and the daemon write their other logs with `level` and `msg`, so the lines do not go through the handlers of those logs.
Each kind of line has one event name and a fixed set of keys, held by one Go type whose constructors build only the states its keys allow, and a test pins each set.

Every line, a mark among them, carries these keys:

| Key | What it holds |
| --- | --- |
| `time` | the time at which the program made the line, in RFC 3339 with nanoseconds, UTC |
| `severity` | `INFO` |
| `message`, `event` | the event name |
| `program` | `listener`, `dispatch`, `intake-receiver`, `role-service` or `daemon` |
| `replica` | the replica the program names itself by: the listener's instance (`listenerInstance`), the host name of Dispatch, the receiver and the role service, the daemon's project |
| `lifetime_id` | the id of the process's lifetime, 32 lower-case hexadecimal digits, made when the program starts its `Log`, so a container restart that keeps the replica's name gives a new id |
| `lifetime_start` | when that lifetime started, in RFC 3339, UTC, to the second |
| `line` | the line's number in its lifetime's line sequence |

`stream_seq`, `messages`, `delivery_count`, `line`, `last_line`, `roles_held`, `body_bytes` and `code` are JSON numbers, `caller_gone` is a JSON boolean, and every other value is a JSON string.
A line holds no message body, message header, full subject, credential or hook URL: a line about a stored message names its subject family (`eventline.SubjectFamily`), never its subject.

A program starts its `Log` once (`eventline.Start`), before its first NATS connection, so that no answer of its start goes unwritten: the listener and Dispatch in `main`, the intake receiver and the role service in `run` once their settings are read, and the daemon in its command's `start` right before `daemon.Run`.
Each Dispatch subcommand that connects to NATS, `ci-purge`, `ci-backfill`, `ci-lane` and `redeliver-webhooks`, sets `writesLines` in its row of the subcommand table (`cmd/dispatch/subcommands.go`), and `subcommandMain` starts the `Log` before it runs such a subcommand and stops it before the process exits with the subcommand's code; no other subcommand starts a `Log` or writes a line.
The listener's `main` starts its `Log` before it reads its one command besides serving, `envoy-listener raise-holder-epochs`, which connects to NATS, writes no census record and exits through `exitListener`; the `Log` awaits a count of roles held that the raise never registers, so the raise writes no mark.
A second start in one process panics, since a process has one lifetime.
Before the start, and in a program that never starts one (`envoy-infra`, `natstail`), every write does nothing.

The listener, Dispatch, the daemon, the intake receiver and the role service each write their lines, and the listener its census records, through one queue, so a slow standard error never holds a delivery or an acknowledgement.
A write waits for no output, so a line written under a lock or in an ordered or timed step holds none of them up: the `Log` gives each line its number and its time in one step when the program makes it, before the queue, and each census record takes its number from the process's record sequence (`censusRecords.issued`) and its time when the listener makes it, also before the queue; the `Log` puts each, with a copy of the first 4 KiB of each of its strings, masked before the cut, in a queue of at most 4096 entries and 4 MiB of their messages, keys and string values, and one goroutine writes the queue to standard error in the order the entries came.
An entry that finds the queue full, by its count of entries or by their bytes, because standard error takes nothing, is lost, and its number is a gap in its sequence.
Dispatch, the intake receiver, the role service and the daemon stop their `Log` right before each exit after its start but those listed below (`eventline.StopWindow.StopLog`), and the listener right before the exit of its ordered stop (`eventline.StopBy`): the stop ends the marks and writes what is queued until a deadline, and returns by that deadline, so a clean stop loses no line unless standard error takes nothing until then.
The listener has one more exception: its stop does not wait for a handler of a subscription that it has replaced (`registerSubscription`, `internal/bus/nats.go`), so a line that such a handler has yet to write can be lost.
A line written after the stop is still numbered, queued and written in its turn.
A stop's first cause sets its deadline (`eventline.StopWindow`): a stop that no signal of a runtime's kill began, a failure or another exit, ends the write 5 seconds after that stop began (`Begin`), and a signal that a runtime's kill follows ends it half a second before that kill (`Watch`).
A stop that begins after such a signal waits for the signal's kill to be in the window before it opens it (`Begin`), so the signal stays the first cause however near the two came.
A signal that arrives during a stop another cause began can only bring the deadline earlier, to half a second before its own kill, and never later, so a SIGTERM during a drain a failure began does not give that drain the signal's window; a stop a signal began keeps its window.
Dispatch's server stops it through one exit (`exit`, and the deferred `StopLog` of `serveDispatch`): its kill after a signal is its 30-second stop budget (`stopGrace`) after the signal, taken as the signal arrives (`killAfter`); every cancel of its process context begins the window before it ends that context (`Begin`, then the cancel), so a stop that ends that context without a signal, a Serve failure, a refusal by the registry of live servers or a boot exit, ends the write 5 seconds after it began, and a signal that lands right after such a cancel only brings that end earlier; its subcommands stop it with `eventline.Stop`.
The intake receiver stops it in `run`: its kill after a signal is Cloud Run's, 10 seconds after the signal, stamped as the signal arrives (`stopWindowOf`, `stopGrace`), so a signal during its settings read, its start or a drain that a failure began counts from its arrival, whether its drain ended in time or with `serviceboot.Run`'s deadline error, since writing the queue is no wait for the drain; each failure begins the window, so a later signal only shortens it.
The role service stops it in `run`: its kill after a signal is the 15 seconds that `cmd/role-service/README.md` asks a deployment to give its stop (`stopGrace`), stamped as the signal arrives, and a run that fails ends the write 5 seconds after its failure.
The daemon stops it in `legiond start` (`internal/app`'s `start`, where `legion start` hands over): its kill after a SIGTERM is its pod's 30-second grace after the SIGTERM, stamped as the SIGTERM arrives, since `app.Main` watches its signal context before any command runs (`killAfterSIGTERM`, `stopGrace`); `daemon.Run` begins the window first as it halts (`Begin`), which a SIGTERM's kill then keeps, so its stop that no SIGTERM began, a SIGINT, a failed serve or another exit, ends the write 5 seconds after its stop starts.
No program writes the queue past its runtime's kill.
The listener stops it on its ordered shutdown (`shutdownListener`) with `eventline.StopBy` at the stop's own deadline, `stopBudget` after the stop began, so the drain takes only what the stop's steps leave of that budget; every exit without that ordered stop, a failed start among them, goes through `exitListener` (and `fatalListener`), which exits at once and writes nothing still queued, so those lines and records are lost, as for a killed process ("Process and stopping records", below).
Beside the listener's exits without its ordered stop, these skip the stop and can lose the lines still queued: a kill, an unrecovered panic, a listener's SIGTERM or SIGINT before it installs its signal handler, a SIGTERM or SIGINT to one of Dispatch's subcommands, which handles neither, and the daemon's exit once it finds that another daemon took its project's hold or a newer leader epoch (`projectHold.check` and `deposed`, `packages/daemon/internal/daemon/project_lock.go`), which exits at once so that two daemons never run one project.
Each such lifetime of a listener reads as a killed process's.

The listener also writes delivery lines of its own (`Logger.DeliveryLog`) and the role-send line `listener publish role send`, which names the holder, not the caller.
They are operator lines at its decision points, some at debug level, with no stamp and no line sequence, and no count reads them.

### The line sequence and the marks

The line sequence starts at 1 in each lifetime and counts every line of every kind, the marks included.
Every 60 seconds the `Log` writes an `envoy.mark` line, which takes the next number and names the number issued before it in `last_line`, so a lost line, a lost mark among them, shows as a gap in one lifetime's sequence (`docs/queries/line_gaps.sql`); a test build of the listener, of Dispatch or of the intake receiver sets the interval with `-X main.eventMarkIntervalBuild=<d>`.
The listener's marks also carry `roles_held`, the number of roles its copy of the role claim bucket names a holder of (`store.Registry.RolesHeld`), which leaves a deleted claim out.
So the listener writes its first mark once its registry's cache warm-up returns (`registry.WaitForCacheReady`, which gives up after 30 seconds), when it registers that count (`eventline.RegisterRolesHeld`), and every other program writes its first mark at its start.
The census records ("Census records", below) have a record sequence of their own, so a gap in one never reads as a gap in the other.

The gaps do not show three losses: one after a lifetime's last kept mark, which also holds the lines that a stop that waited out its bound, or an exit that skipped the stop, did not write; one before its first kept line or mark in the copy, where none of the lifetime is kept in the 5 minutes before the day; and a lifetime of any program with no kept line at all.
The delivery-outcome counters ("Delivery and traffic series", above) count the same outcomes at the same places, so for each replica and minute a reading compares the growth of the counter with the `envoy.delivery` lines, where a line with `messages` counts as that many, which shows a loss of those lines that the gaps cannot.
The listener writes no mark and counts no delivery outcome before that warm-up returns, so in a start that ends before then, nothing shows a loss before its first kept line or after its last.

### The kinds of line

| `event` | Program | Keys besides the stamp |
| --- | --- | --- |
| `envoy.delivery`, one message | listener | `stream_seq`, `subject_family`, `recipient_kind` (`session` or `role`), `recipient` (the session id or the role's name), `outcome` (`sent`, `received`, `done`, `nak`, `redelivered`, `refused`, `expired`, `dead_letter` or `gap`), `delivery_count`; `reason` (`kept_hour`, `stream_removed` or `session_gone`) only where `outcome` is `expired` |
| `envoy.delivery`, many messages | listener | `messages` in place of `stream_seq`; `recipient_kind` `session`, `recipient` the session id, `outcome`, and `reason` where `expired`; no `subject_family` and no `delivery_count` |
| `envoy.durable_ack` | listener, Dispatch, daemon | `durable` (the durable's logical name), `stream_seq` (the sequence in the durable's own stream), `subject_family`, `outcome` (`ack`, `nak` or `give_up`), `delivery_count` |
| `envoy.mark` | all five | `last_line`; the listener's also `roles_held` |
| `envoy.webhook` | listener, intake receiver | `route` (`github` or `slack`), `webhook_event`, `action`, `hook`, `result` (`stored`, `duplicate`, `refused` or `ignored`), `body_bytes`; `observation` (`new`, `change` or `redelivery`) only for a check run the listener records |
| `envoy.deregistration` | listener | `result` (`deleted`, `kept_another_instance`, `kept_later_registration`, `kept_lost_race`, `refused` or `unavailable`), `caller` (`daemon_clean_stop` or `session`), `caller_gone` (`true` where the caller had gone before the answer) |
| `envoy.session_start` | listener | `session`, `how` (`registered`) |
| `envoy.session_end` | listener | `session`, `how` (`clean_stop`, `reaped` or `lapsed`) |
| `envoy.role_send` | listener, Dispatch | `path` (`publish`, `send`, `core_lane`, `role_service` or `outbox`), `role`, `caller_class`, `caller`; for `outbox` also `event_id`, `role_route` and `actor` |
| `envoy.jetstream_api_error` | listener, Dispatch, role service, daemon | `family`, `code`, `caller` |

### Delivery outcomes

The listener writes an `envoy.delivery` line for each outcome that `envoy_session_delivery_outcomes_total` counts ("Outcomes", above), by its name there, in the same call of `deliveryOutcomes` that counts it, so no site counts without its line:

- `sent` (`sentLocked`), one line for each copy the relay published, when its publish returns (`framePublished`) or at an answer that comes first and proves that the copy arrived (`proveLocked`), and `redelivered` beside it for a copy the relay classed as a repeat, as the counter counts both.

- `received` (`receiptLocked`), at the relay's first receipt of a message above its boundary H; a `done` with no `received` before it is that first receipt too, so it writes a `received` line before its own.
  A first receipt at or below the boundary counts in `envoy_session_delivery_handover_receipts_total` and writes no line.
  A relay that starts again on a consumer whose unanswered messages the server sends again raises H to the stream's last sequence as that start read it (`SessionConsumerStart.LastSeq`), or to the consumer's delivered position (`PriorDelivered`) where that is higher.
  So a message at or below that H that the session receives for the first time after the start has no `received` line.
  Its `done` line keeps it in the count of `deliveries.sql`, once; with no `done`, that count misses it.

- `nak` (`nakLocked`), `done` (`completedLocked`), and `refused` (`refusedLocked`) at the relay's first refusal of a message, all in `cmd/listener/relay_message_state.go`.

- `gap` (`gapNotices.count`, `gap_notice.go`): one line for each notice the counter counts, in the many-messages form with `messages` 1, since a notice names no message.

- `expired` with `reason` `stream_removed` (`presenceSweep`, `presenceRemoved`, through `expiredRemoved`): one line for each session's owed messages below the stream's first sequence at a presence pass, with their number, and one, with `messages` 1, for each session and owed message that the pass found removed above it.

- `expired` with `reason` `session_gone` (`sessionDelivery.tryDelete` and `finishedDeletes.finished`, `session_consumer_delete.go`): one line for each delete that took a session's consumer, the clean stop's, the reaper's, the sweep's and the retry's, or the one that another call finished for them, with the number of messages the consumer still owed.
  A pass or a delete with no owed message writes no line.

- `expired` with `reason` `kept_hour` (`keptRoleDroppedReport`) and `dead_letter` (`reportKeptCopyEnd`), in `role_keep.go`: one role line for the kept copy, at its stored sequence, with `delivery_count` 0.

- `dead_letter` for a message whose copy does not fit the bus with its origin header, or whose kept copy the bus refuses for a missing or invalid identity (`endedOriginCopy.end`, `origin_copy.go`): one line at the sequence of the message that the listener ended, or 0 for one that core NATS delivered, which has none, with `delivery_count` 0, or that of the delivery the session's relay took over (`takeOverCheckedFrame`).
  Its recipient is the role, or the session where the message was for no role, that the `sent_to` of the listener's own log line names.

An outcome of a role message, a role subject or a role mark as `roleframe.Read` reads it, is the role recipient's, named by the role; every other outcome is the session's, named by its session id.
So is the refusal of a copy of another session's per-session subject (`another_session_form`), whatever the copy holds, since the relay judges it by its subject alone.
So is the refusal of a message whose envelope names what its subject does not (`forged_topic`), such as one on a program's topic (`notifications.team.program.`) that names a role, since no role is its recipient.
Such an outcome's `delivery_count` is the relay's own count, which the copy's frame carries as `Envoy-Delivered`: it starts again at 1 after a restart that has the server put messages back, although the server's count goes on.
A `received`, `done` or `nak` has the count of the copy that was answered, and so has a `refused` that an answer brought.
A message that the relay withholds itself has the count of the delivery it withheld, and one whose notice is still unanswered at the relay's end has that of the oldest delivery whose notice got no answer.
A `nak` names the message of the copy it answers, from the relay's frame, also where the relay holds no identity for it, as for the replay of a message already completed; a `received` or `done` of such a copy counts nothing and writes nothing.
What the outcome counter does not count writes no line: a relay's move, the presence backlog, the receipts after a hand-over and the open receipts.

### Answers on service durables

The listener, Dispatch and the daemon write `envoy.durable_ack` for the answers on the service durables listed below.
The line's `stream_seq` is the message's sequence in the durable's own stream: `ENVOY_NOTIFICATIONS` for every durable but Dispatch's CI lanes `dispatch-ci` and `dispatch-ci-receipts`, which read the CI copies and receipts streams.
A give-up writes one `give_up` line and no `ack` line, whether the program acknowledges the message to the server, as Dispatch and the listener do, or terms it, as the daemon does.
Each program builds the line with `eventline.NewDurableAck` from the delivery's metadata, in nats.go's form or in jetstream's: its stream sequence and delivery count, both 0 where the metadata did not parse.

- The listener, on its own durable, `listener-<machineID>` (`bus.ListenerDurable`): every answer goes through `publishDurableAnswer` (`cmd/listener/delivery.go`), which writes one line for each answer the client sent.
  The delivery handler's acknowledgements write `ack`; its send-backs write `nak`, as does each unhandled message that a stop, a lost lease or a hand-back to the standby pod sends back (`receiveTerm.publishAnswer`).
  A message whose delivery still fails at its last try is acknowledged to end it, and writes `give_up` and no `ack` (`retryFailed`).
  A message of which a session's wake cannot be stored at that try does the same (`reportNoRecordWake` for an agent message, `reportFollowedWakes` for a followed topic's), also where its other followers took it.
  The progress notes that keep a message in hand from being delivered again write no line.
  An answer on a session's consumer (`takeOverCheckedFrame`) writes none.
  On `listener-ci-repairs` (`bus.ListenerCIRepairsDurable`), whose messages are Dispatch's repair answers, `ciRepairs.pull` (`cmd/listener/ci_repairs.go`) writes one line for each answer the client sent, by what `fold` made of the message.
  A failed write of the CI record writes `nak`.
  An acknowledgement of a message the listener should fold and never will writes `give_up` and no `ack`: one that is no envelope, an envelope with no repair message, a body that does not decode, or an answer a record's bounds refused (`bus.ErrTooLarge`).
  Every other acknowledgement writes `ack`: of an answer folded, and of a message that holds nothing for the listener to fold, which is a lane control, a replay, an answer with no body, one that names nothing the record keeps, or one of a kind the listener does not fold.

- Dispatch, on `delivery-events` and `delivery-pull-requests`, the delivery intake's durables (`internal/dispatch/delivery`), and on `legion-state-events`, the legion intake's (`internal/dispatch/legion`), each line only once NATS took the answer.
  Every acknowledgement writes `ack` (`intakeDelivery.acknowledge`), and every hand-back, with a delay or without, writes `nak` (`publishHandBack`).
  The event intake writes `give_up` and no `ack` for a message of which it gives a part up (`fateOf`, `Intake.settle`).
  It also writes `give_up` for an event that the merge window could not apply and that it parked, because no later pass applies that event: the repair pass reads from GitHub what it names.
  The message has one answer, so either writes `give_up` even where the rest of the event is kept.
  An event that is kept in `delivery_owed_envelopes`, with nothing given up or parked, writes `ack`, because the reconcile's replay applies it.
  A window record that an earlier delivery stored is not lost, though the last delivery had no time left to read its claim: the park finds the claim (`parkPastCap`), and the line is `ack`.
  Where a park committed and its answer was lost, the next delivery finds the claim too, and writes `ack` although the repair is still owed; a malformed event writes `give_up` then as well.
  The event intake also acknowledges, without decoding it, each message its durable's filters deliver that it does not handle, GitHub's job messages among them.
  The legion intake (`legion.Intake.deliver`) answers through `HeldMessage`: a message released after `stateMaxHolds` hand-backs with its read still owed is acknowledged with `HeldMessage.GiveUp`, which writes `give_up`, and a message whose hold a write of the project's Legion setting ended, superseded by that write, with `HeldMessage.Ack`, which writes `ack`.
  The CI intake (`CIIntake`), on each of its lanes' durables (`dispatch-ci` on `ENVOY_CI_COPIES`, `dispatch-ci-receipts` on `ENVOY_CI_RECEIPTS` and `dispatch-ci-notifications` on `ENVOY_NOTIFICATIONS`), writes each line only where the client sent the answer.
  Each of its hand-backs, with a delay or without, writes `nak`.
  An acknowledgement of a message the intake will never apply, one parked `poison` or `undecodable`, refused for its subject or refused as a receipt it cannot place, writes `give_up` and no `ack`, since no replay takes it (`ciAckOutcome`).
  Every other acknowledgement writes `ack`: of a message applied, of one parked `no_handler`, which a later build's handler replays, or `lock_conflict`, which the intake's replay applies later, and of a copy refused as a duplicate of one applied or so parked.
  Each copy in a fetched batch that the intake hands back whole, at the stop, a watch failure or an epoch change, writes `nak` (`handBack`).
  A message whose metadata does not parse gets no answer and so no line.

- The daemon, on its `legion-go-<project>-*` durables (`internal/intake`), naming each by the consumer that the message's metadata gives: `ackMessage` writes `ack`, `nakResolve` writes `nak`, and `termMessage`, whose every caller is a give-up, writes `give_up`, each only where the client sent the answer.

ClickHouse's reader writes every message it takes into ClickHouse and no line, so `clickhouse-notifications`' count is a query of ClickHouse ("The ClickHouse count", below).
A durable that no program of this repository answers writes no line, and a program outside this repository that writes the same line with these keys into a store the measurement copies is a source of these counts there.

### Webhooks

Each webhook delivery whose signature checks writes one `envoy.webhook` line: the listener's in `internal/webhook` (`GitHubHandler`, `SlackHandler`, through `webhookLine`), as the handler returns, and the intake receiver's in `internal/intake/receiver` (`answer`).
A delivery whose signature fails writes none.
`webhook_event` is GitHub's event or a Slack delivery's kind (`eventline.SlackKind`), and `action` is the payload's action and `hook` the hook's id, each empty where the delivery has none.
GitHub's event and the hook's id come from headers the signature does not cover, so a signed body sent again with other headers chooses them, and the action is whatever the body says.
The line writes each in a fixed form (`eventline.NewWebhook`): an event or an action of lower-case letters, digits and `_` of at most 64 bytes, and a hook empty, `none` or of at most 20 digits; any other value is written `other`.
A listener delivery takes one result, however many topics it publishes to: `refused` where the route's first answer after its signature checked has a status of 400 or more, as it has where its CI record or a publish failed (`webhookLine`, which keeps that status as the route commits it); otherwise `stored` where any publish stored a message or the CI record took an observation as new or changed; otherwise `duplicate` where a publish or the record found a copy it held already; and `ignored` where it published and recorded nothing.
The result includes each CI copy, Dispatch receipt, session reference and session receipt acknowledgement, even when an earlier publication of the delivery was a duplicate.
Suite facts, commit statuses and CI head notes (`NoteJobAttempt`, `NoteDroppedRun`) contribute their semantic outcome: accepted new or changed facts are `stored`, applicable unchanged facts are `duplicate`, and an observation skipped by the record's admission rules, given way at its bounds, or finding no applicable head contributes nothing.
Staging a pending job attempt with no applicable CI head contributes nothing, and a write of only the webhook mark or repository identity does not turn repeated facts into `stored`.
Workflow suite facts, commit statuses and CI head notes add no `observation`.
A check run that the listener records also carries `observation`, what its CI record made of the delivery: `new`, `change` or `redelivery` (`cistore.DecisionNew`, `DecisionTransition`, `DecisionRepeat`).
A delivery that names one or more pull requests takes one observation from the returned decisions of their records: new where any record took it as new, otherwise change where any took it as a change, and otherwise redelivery, independent of the order GitHub lists the pull requests.
A delivery that names no pull request, which the listener folds into each record it holds of the commit (`cistore.Store.RecordHeld`), follows the same precedence (`heldDecision`).
A separate publication (such as a CI copy or a readiness envelope) never raises or removes `observation`.
A check run new to or changed for any record is `stored` with observation `new` or `change`.
When every record held it already, its observation is `redelivery`: the result is `stored` if a separate publication stored a message (including a resend), and `duplicate` otherwise.
A commit with no record adds nothing to the result, and neither does a record past its bounds that refused the delivery, which the delivery goes on past.
A record write (attributed or held) that fails after some records were written is `refused`, and a check run's line carries the observation of only the decisions returned before or with that failure.
The receiver records no check run, and its line for Slack's `url_verification` has the result `ignored`.
A reading takes the lines of the program that serves the public route, never the listener's and the receiver's added together.

### Deregistrations

Each answer the route's handler gives to `DELETE /v1/sessions/{session_id}` writes one `envoy.deregistration` line (`deregistrationWriter`, `deleteSessionHandler`), once, at the answer's first final status.
Its `caller` is `daemon_clean_stop` where the route admits a Legion daemon's clean stop of another session's registration, and `session` otherwise.
Its `result` is `refused` for a 4xx, `unavailable` for a 5xx, and otherwise the outcome the route decided for its 200: `deleted`, `kept_another_instance`, `kept_later_registration` or `kept_lost_race`.
Its `caller_gone` is `true` where the caller's own request had ended before the answer (`callerContext`), and changes no result: the route carries out a stop whose caller has gone (`stopOutlivesItsCaller`), so that stop's line keeps the route's result.
An answer the API's own layer (`apiAuth`) gives before the route's handler runs is no deregistration and writes none: a refused credential, a request through a trusted proxy with no broker token, a 421 for a host the listener does not serve and a 415 for a body that is not JSON.
The route's 405 to another method than `DELETE` writes none either.

### Session starts and ends

`internal/session` writes `envoy.session_start`, with `how` `registered`, where a write of `SessionRegistry` that read no earlier registration of the session lands its entry (`writeEntryAt`), once for each such entry.
It writes `envoy.session_end` only where a delete ended a stored registration of the session, proved on the revision deleted: a writer's put, not one the server wrote, whose value `DecodeEntry` binds to the session, a registration that names no `session_id` included.
`clean_stop` comes from the delete route, which ends a session in `StopWithin`: its fenced delete took the revision that its own leader read answered as such a put, and a compare-and-swap loss whose delete takes a newer revision the server wrote ends nothing.
`reaped` comes from the reaper, in `deleteGone` where its fenced delete landed on the revision one read of the key from the bucket stream's leader, made after `beforeDelete` and before the delete, answered as such a put.
A value a delete removes that is no registration of the session, such as another key's copied record or a record the server wrote, is removed and ends nothing.
So a repeated delete, or one of a session that a lapse or the reaper already ended, writes none.
A record that lapses at the bucket's maximum age (`ENVOY_SESSION_MAX_AGE`) has no delete: the server drops the record's message and leaves the key with no message, while a delete or a purge leaves a `KV-Operation` marker there until that age.
So the `lapsed` line is decided from that state in the bucket, never from a listener's memory: every delete of a session's consumer (`sessionDelivery.tryDelete`, `session_consumer_delete.go`) first reads the session's key from the bucket's leader under the session's lock (`SessionRegistry.RefreshNewestFromLeader`), and that read keeps whether the key holds a message, a marker or nothing.
The listener whose consumer delete the server accepted writes `lapsed` only where that read found no message at all; a marker means a stop or the reaper removed the record and wrote its end line, so none is written.
The delete route's, the reaper's, a sweep pass's and the retry by name's deletes all decide this way, on every listener, an edge listener included, and the server accepts one delete per consumer, so a lapse has one line wherever its consumer delete lands; a lapse heard by a listener's session cache (`SessionRegistry.OnLapse`) only arms its next pass's list.
A delete of a session's current consumer that an earlier delete left open, and that another consumer call finishes before it does its own work (a registration's, a repair's, a relay's, a filter write's, an info read's, a read of the consumer's floor or the sweep's cleanup of retired names, `consumernames` `Selection.Deleted`), is decided by the same leader read of the session's key, made on a goroutine of its own once that call's selection step has returned and under no lock, so no registration, delivery or stop waits for it (`finishedDeletes`, `bus.Client.SetDeleteFinished`); no listener keeps a lapse's cause.
The hook is the client's, so every session consumer handle on a client tells it. A floor read (`bus.Client.SessionReadFloor`) asks for the consumer over the session consumers' client where the listener has one, and else over a handle on its own.
In the fresh naming mode the listener sets it on both of its clients, the session consumers' and its own, as its consumer naming starts (`startConsumerNaming`), before either makes its first session-consumer call, so no call's finished delete goes undecided; the fixed mode keeps no selection record and so finishes no such delete.
These cases have no end line or two:

- a session whose consumer the server removes at its inactive threshold (`bus.InactiveThresholdFor`, which a listener derives above the sweep's worst bound) before any delete lands has no end line;

- a session that registers again before a delete takes the lapsed registration's consumer shows as a second start with no end between;

- a consumer delete the server accepted whose answer was lost writes no line;

- a delete another consumer call finished whose leader read of the key fails or does not answer, as every such read does once the listener's stop begins, writes no line;

- a registration whose call finishes the lapsed registration's open delete writes `lapsed` only where its read of the key comes before its own entry write lands;

- a record the bucket still holds but that a listener's registry already reads as past its deadline, its clock ahead of the server's near the bucket's maximum age, lets a delete take the consumer while the read finds the message, so that delete writes no line, and the server's later drop of the record writes none either;

- a stop's or the reaper's marker that ages out before an accepted consumer delete, which needs every delete to fail for the bucket's whole age, gives `lapsed` beside its `clean_stop` or `reaped`;

- a reaper pass whose leader read of a gone session's key fails or does not answer still deletes, counts and logs that record, but writes no `reaped` line for it, so that reap is missing from the end lines, like the lost-answer case;

- a registration whose entry write never landed has a consumer whose delete writes `lapsed` with no start line.

### Role sends

The listener writes one `envoy.role_send` line for each role send, where the send enters, whatever happens to it next: delivered, kept, unclaimed or refused.
Dispatch's outbox writes one on each pass that settles a role route.
Each line's `path` names its place:

- `publish`: the publish route's role path (`sendToRole`), and a publish to a role lane that the route refuses before that path, such as one past the sender's limit (`requestRecord.write`).

- `send`: the send route (`sendHandler`), where a send marked with a role goes to a target that does not hold that role, before the route answers it as the role's (`answerRoleSend`).

- `core_lane`: the role lane of core NATS (`writeCoreLaneRoleSend`), before the listener ends a message whose subject is malformed or holds a wildcard (`endsUnlessConcrete`).

- `role_service`: a send that the role service hands over to the listener on NATS (`rolePass.publish`), after the listener has read its caller and its role topic and before it checks the rest.
  A hand-over that names no role topic or no caller that may send writes no line, and neither does one that the listener answers as busy.
  Two hand-overs of Dispatch's write none here, since another line counts them (`countedElsewhere`): an event of its outbox has the `outbox` line, and a later attempt of a post that Dispatch keeps again has the line of its first send.

- `outbox`: Dispatch's outbox (`internal/dispatch/outbox`), for each role route it works out for an event.

The line names the role, the caller class and the caller.
On the publish route, the core lane and a hand-over, the role is the one that the message's topic names; a topic that is malformed or holds a wildcard names none, and the line holds the claim key of the topic's text after `notifications.role.`.
That key leaves out the default project's `_.` before a single token, as a role's own name does, so `_.*` is `*`, and keeps it before more than one, as in `_.foo.bar`.
The listener takes the class from the credential (`roleSendCaller`): a Legion daemon's broker token is `daemon` and any other broker token `session`, each naming its session; Dispatch's verified principal is `dispatch` and any other verified principal `service`, each naming itself; the shared token is `shared_token`; any other credential is `other`; and a send on the core lane, which proves no caller, is `core_unverified`.
A hand-over has the caller that the role service verified: a session is `session`, a Legion daemon `daemon` and Dispatch `dispatch`.
Where the class is `shared_token`, `core_unverified` or `other`, the caller is the envelope's unverified source session.
A request that the route refuses before it reads a topic, such as an unreadable body or a wrong method, is no role send, and neither is a marked send to the role's holder, which goes on as an ordinary send.
A kept lane's later walk of the send (`walkKeptRole`) writes no second line.

The outbox's line has the class and caller `dispatch`, and names the event's id, the role route as `role:<role>` and the event's actor (`writeRoleSend`, `eventline.NewOutboxRoleSend`).
The outbox writes it in `settleEvent`, on each pass that settles the route itself, whatever the event comes to.
A forward or a keep that NATS took, and a forward it refused for good, are final, since the batch's record keeps them and no later pass sends them again, so their lines are written even on a pass that releases the event for another send lost with its connection; the echo skip of the holder's own event and the skip of a role name that no claim can name count as such a send.
A forward backed off, and a route that a mention of the comment already served (`sendState` `skipped`), have their lines only on a pass that does not release the event, since the next pass decides them again.
A mention has served the route when it delivered the comment to the session that holds the role or, for a role that no session holds, when a mention of that role was delivered or is kept (`decideKeptIntentCopy`).
A route that waits for a mention still being sent, or that an earlier send of the same issue or document holds back, has no line until the pass that settles it.
The notice of an expired copy and a copy that Dispatch keeps again for its role (`role_expiry.go`) write none.
A route can have lines from more than one pass, so a count counts each pair of event id and role route once (`docs/queries/role_sends.sql`), and the outbox keeps no state for it.

### JetStream API errors

Each site in the listener, Dispatch, the role service or the daemon that handles a JetStream API answer writes one `envoy.jetstream_api_error` line for an answer that carries an error code a server sent.
It writes it through `eventline.APIError`, which takes the caller's name, the API family and the answer, or through `eventline.APIErrorCode`, with the code the caller decoded from a raw request's answer.
`family` is the request's subject after `$JS.API.` up to its stream or consumer name (`CONSUMER.INFO`, `STREAM.MSG.GET`), `code` the error code (10014 for a missing consumer) and `caller` the function that handled the answer, as `census -jsapi` names it ("The tools that check the lines", below).
A request helper or a wrapper of the bus whose own body handles an answer, rather than handing it to its caller, writes that answer's line in the body, under the body's name: `refusalReads.AddConsumer`'s consumer read before its create, `KeyValue.tooLarge`'s read of the bucket's limit and `KeyValue.StreamGone`'s reads.
A raw request whose subject the census cannot read writes its line in its own function too: `KeyValue.subjectsPageAt`, `leaderInfo`, `storedValue`, `streamInfo`, the mailboxes' `stream.send` and, for an answer of a server that does not lead the stream, `LeaderAsks.Request`.
`Client.Subscribe` in the bus reads a push consumer itself where the caller gives no address, and writes the line of that read as `CONSUMER.INFO` (`deliveryAddress`).
After its read finds the consumer, `refusalReads.AddConsumer` calls nats.go's `AddConsumer`, which reads the consumer again and, where that read finds no consumer or no stream, sends the create and returns the create's answer.
The error does not say which of the two requests it answers, so `refusalReads.AddConsumer` makes that call on a copy of its JetStream context, built again with the options the bus built it with and a trace of the requests the copy sends: it leaves an answer that follows a create to its caller's `CONSUMER.CREATE` line, and writes any other as `CONSUMER.INFO`.
These answers write no line:

- an answer with no error, and a transport error, which carries no code;

- an answer of the `DIRECT.GET` family: nats.go answers a direct get that found no message with `ErrMsgNotFound`, whose code, 10037, nats.go made itself from the server's 404;

- nats.go's `ErrJetStreamNotEnabled` value (10076), which nats.go returns in place of a request that no server answered; jetstream's `AccountInfo` returns that value for a 10076 that a server sent, so that answer writes none either;

- the answer to a key-value write, which is a publish acknowledgement, not an API answer, and the answer to a body's put, whose one error carries its publishes' acknowledgements and also the answers to nats.go's own read of the object's meta and its purges of the object's chunks (`obs.Put`), so no line can name an API answer of it alone;

- an answer that nats.go handles inside itself and does not return, which reaches no call site: the answer of no such consumer or no such stream to the read inside nats.go's `AddConsumer`, on which it sends the create, and the answer of no such stream (10059) to the read inside its `KeyValue`, in place of which it returns its own `ErrBucketNotFound`, a value with no code, so `openExisting` and `openKeyValue` write no line for a bucket that does not exist;

- the answer to a call of one of this module's own interfaces whose implementation writes the line itself: the caller writes none, since that would be a second line for one answer.

The other programs that call JetStream write no such line: `envoy-infra` as the topology Job, and `natstail`.
Each server's `/jsz` totals (`api.total`, `api.errors`) hold every answer the server sent, the answers that nats.go handles inside itself among them, so the lines explain a part of `api.errors` and the rest is a remainder that no line explains.

### Where the lines are kept

Each program writes its lines, and the listener its census records, to standard error.
In production the listener, Dispatch and the daemon run in the project that runs the envoy cluster, and that project's `_Default` Cloud Logging bucket keeps their standard error for 30 days, with no exclusion or sink that drops it, as read from the deployment's configuration on 2026-12-21.
The bucket is not locked, so a later change of its configuration can change that retention.
A query that filters on `logs/stdout` finds none of these lines.
Log Analytics is not enabled on that bucket, as read on 2026-12-21, so the measurement copies the day's lines and records to Cloud Storage with `gcloud logging copy`, within the retention, from 5 minutes before the day's start, or from 72 hours and 5 minutes before it for `absent_population.sql`, to 5 minutes after the day's end.
That is more than one mark and process-record interval on each side, so a kept mark or record after the day bounds each lifetime's tail at the day's end, and the last one before the day shows a loss at its start.
The measurement runs the query files over the copy, and does not page the entries out through `entries.list`, which allows 60 requests a minute for a project and is not meant for reads of this size.
It makes such a copy of the empty-instance count's day too, where that day is not the measured day ("Census records", below).
The measurement reads the production deployment alone.

### Volume

At production's rates as read in December 2026, the lines are about 6 to 7 million a day: about 23 to 33 acknowledgements on service durables a second, 4 to 5 session delivery outcomes a second, 24 webhook deliveries a second and 16 JetStream API errors a second.
Those rates are older than the expiry walk ("The expiry walk", above), which reads the notification stream by number: each number that holds no message is answered 10037 and writes a line (`readStoredAt`).
Each NATS client of a program (`bus.Client`) starts such reads at least a millisecond apart, for all its callers together, which bounds neither the reads of several clients nor the lines; how many of them find no message in production is not measured.
The census registration records add about 1.9 million a day (21.9 a second), so the lines and records together are about 7.7 to 8.6 million a day.
At about 1 KiB that Cloud Logging bills for each entry, that is about 8 GiB a day, about $4 a day at $0.50 for each GiB after the free 50 GiB each month ([pricing](https://cloud.google.com/products/observability/pricing)); at ten times the load, it is about $40 a day.
The lines of `dispatch-ci`, one for each answer of Dispatch's CI intake, come to at most about 2 million a day, about 2 GiB and about $1 a day, by GitHub's webhook rate on 2026-12-01.
No line is sampled.
A line for each JetStream API call, not only each error, would double the volume, so the totals of calls come from the servers.
Envoy's log handler has no level setting (`internal/logging`, `slog.LevelInfo`), so a deployment that does not want the lines drops them with an exclusion filter on their event names in its log router, which keeps them out of storage and billing ([exclusion filters](https://cloud.google.com/logging/docs/routing/overview#exclusions)).
The GKE logging agent keeps up with 100 KiB a second on each node ([GKE](https://cloud.google.com/kubernetes-engine/docs/how-to/adjust-log-throughput)).
At ten times the load, one node's listeners can pass that rate, and the agent can then drop lines; the line sequence shows each such loss.

## Census records

The listener writes four kinds of INFO record for the empty-instance count, the count of accepted registrations whose client instance id is empty: registration records, relay-socket records, process records and a stopping record (`cmd/listener/census_records.go`).
They are always written, with no setting, through the listener's own logger's handler (`logging.New`, whose keys are `time`, `level` and `msg`), not `eventline`'s handler, and they stay apart from the relay log records above: their own message, `envoy census record`, and their own keys.
Each record takes the lines' path to standard error (`eventline.Hand`): it goes into the `Log`'s queue in its turn among the lines and waits for no output, and one the queue has no room for, by its count of entries or by the bytes they hold, is lost, as a gap in the record sequence ("The form of a line", above).
The listener serves no metric series for them.
No record carries a payload, a request body, a frame, a token or a DPoP proof.
No record changes a request, a delivery, a role outcome, the panic handling of `net/http` or a close frame, none waits for standard error, and the records add no wait but those of the stop ("Process and stopping records", below).
No record joins a connection to a registration: a registration record and a relay-socket record both hold `session_id`, which names the session and not the registration that a connection came from, so a reading takes no key as such a join.

Every record carries these keys, beside the logger's `time`, `level`, `msg`, `machine_id` and `instance`, and `ts`, the record's time in UTC, in RFC 3339 with nanoseconds, which no query file reads:

| Key | What it holds |
| --- | --- |
| `kind` | `registration`, `relay_socket_opened`, `relay_socket_closed`, `process` or `stopping` |
| `record_seq` | the record's number in its process's record sequence: 1 for the process's first record, and one more for each record of every kind after it |
| `replica` | the process's replica: `ENVOY_INSTANCE_ID`, else the host name, which in Kubernetes is the pod's name (`listenerInstance`) |
| `lifetime_id` | the lifetime id of the listener's `Log` ("Event lines", above), which every line of the process carries too, so a container restart that keeps the replica's name gives a new id |
| `lifetime_start` | the lifetime's start from the same stamp, in UTC, written in RFC 3339 with nanoseconds; the `Log` keeps the start to the second, so it carries no fraction and reads as every line's `lifetime_start` does |

The record sequence is apart from the line sequence (`line`) and from the relay sockets' pairing number.
A record's number is issued before the record is written, with no lock held across the write.
The relay log records' `process_id` is another id, of the relay log's own `metrics.ProcessIdentity`.

### Registration records

A registration record covers each request to `POST /v1/interests/subscribe` that the route's handler answers, accepted or refused.
A wrapper at the route's registration (`censusRecords.registrationRoute`) observes the status the handler commits, and a deferred function writes one record when the handler returns and while a panic unwinds through it.
An answer that tells a session of a gap or of lost messages has its record once the answer is flushed (`recordRegistrationAnswer`), before the listener notes the telling, which can wait for the message server.
It recovers no panic and writes no status, so the native panic handling of `net/http` is unchanged.
A committed answer is recorded exactly once, a handler that later panics included.
A panic before any status gives an uncommitted record with no status, never an invented 200.

| Key | When | What it holds |
| --- | --- | --- |
| `committed` | always | whether the handler committed a status; a handler that returned with none is the 200 `net/http` then answers |
| `status` | committed | the status: 200 is accepted, a 200 with a known-session warning among them, and any other status refused |
| `refusal_code` | a refusal names one | the refusal's `code`, or its `reason` |
| `refusal_fields` | a refusal names any | the fields the refusal names, its `expected`, joined by commas |
| `body` | always | `decoded` for a body the route decoded, `undecoded` for one it never decoded: a method it refuses, a body past the limit, a body that does not decode as the request |
| `session_id`, `plugin`, `plugin_version` | decoded | the session id, trimmed, and the plugin and its version the body names, each with its known credentials masked and then cut to 256 bytes at a character boundary (`callerText`) |
| `topics` | decoded | the number of topics the body names |
| `resume` | decoded | whether the registration carries a resume point |
| `client_instance_id_empty` | decoded | whether the body's trimmed `client_instance_id` is empty, which an omitted, an empty and a blank value all are |

A record of an undecoded body holds none of the decoded keys.
A missing `client_instance_id_empty` is no evidence of an empty instance id.

### Relay-socket records

An edge listener writes a `relay_socket_opened` record right after each successful WebSocket upgrade, and a `relay_socket_closed` record at every end of such a socket.
Both hold `session_id` and `pairing`, a number the process mints at the open only to pair the two, from one counter across every session.
A closed record also holds `ended_by`: `listener`, with the close frame's `code` and `reason`, the `1009` that gorilla/websocket writes for a frame past the read limit among them; or `client_or_connection` for a client's close frame, a frame that breaks the WebSocket protocol, a lost connection or a write that failed.
gorilla/websocket answers a frame that breaks the protocol with its own `1002`, but its error has no type that tells the listener so.
A socket upgraded while the listener stops, before it is attached, records the listener's `1012` `listener_stopping` close before that close frame is written.

### Process and stopping records

A `process` record is written every 60 seconds while the process runs, from a ticker that starts with the process (a test build sets the interval with `-X main.censusProcessRecordIntervalBuild=<d>`).
Its `record_seq` is the latest the process has used, so a gap between kept records shows even when no registration comes, and the record bounds a tail after the last kept record while the process runs.

On a graceful shutdown, the process writes a `stopping` record after the shutdown's other steps: the receiver's stop and lease release, the relays' stop, the relay sockets' stop, the HTTP server's `Shutdown`, the consumer deletes still in flight, the delivery drain, and the drains of the role lane, the caches' watchers and the NATS client after them, with the line of each report that is still open then.
The lease owner's connection closes alongside the NATS client drain, within that drain's existing bound; a reopen already dialling finishes under the same owner lock, so the close takes that new connection too and refuses every later reopen.
The lines and records add three bounded waits.
With its other background loops, and within the HTTP server's shutdown grace (`listenerStopHTTPGrace`), the stop waits for the `listener-ci-repairs` reader to end, so that an answer the reader has sent has its line.
Before the stopping record, the stop waits for the process-record ticker's goroutine to end, so that a record write in progress has finished; that write only hands a record to the `Log`'s queue, which drops an entry it has no room for and never blocks, so this wait is short.
After the stopping record, the listener writes the lines and records its `Log` still queues for at most the rest of the stop's budget (`stopBudget`, 28 seconds from the stop's start), then exits.
Every exit without the ordered stop that the listener makes itself after the `Log` starts goes through `exitListener`: a fatal error at start-up, a signal that comes during the start once the listener keeps reports, a fixed-mode reconnect that finds the store converted, which can come after `/v1` serves, and the `raise-holder-epochs` command, which writes no census record.
Such an exit writes nothing of the queue and exits at once, after the lines that name the reports it still keeps ("Kept reports", below): the lines and records still queued are lost, it writes no stopping record, and the reading takes that lifetime for a killed process, so no request meets a listener whose NATS connections are closed.
The ordered stop closes its NATS connections before it writes the queue, so that, whatever that write takes, another replica can take its role calls as soon as those connections are gone.
Each write of the queue ends at its bound, or once the queue is written where that comes first.

| Key | What it holds |
| --- | --- |
| `shutdown_completed` | whether the HTTP server's `Shutdown` returned with no error, so every request that was not hijacked had returned before the record |
| `serves_relay_sockets` | whether the listener serves relay sockets |
| `relay_sockets_open` | on an edge listener, the relay sockets the replica holds at that moment (`relaySockets.openCount`, `relay_socket_caller.go`): each from its admission, before its upgrade, until it gives its place back, which follows its closed record on every path |

Its `record_seq` is the latest number at that moment.
Where `Shutdown` completed and no relay socket was open, because the listener serves none or the count was zero, the stopping record is the lifetime's last record, and no tail follows it.
Otherwise a record can follow it, with a higher number: a registration whose request `Shutdown` did not wait for, or an edge listener's socket that was in its upgrade or not yet attached, which `relaySockets.stop` does not end.
No later record shows the loss of such a record, so that stopping record starts an unproven tail, which ends at the process's exit.
The exit comes within the stop's budget after its ordered stop begins, on every ordered stop: `shutdownListener` writes what its `Log` still queues until `stopBudget` after the stop began (`eventline.StopBy`), never past that deadline, then exits (`exitListener`).
Each runtime in this list gives its listener at least that budget after any pre-stop wait, and on a signal stop kills the process by the end of that time at the latest: Dispatch's listener pod, a 40-second grace period that includes a 5-second pre-stop wait, so 35 seconds for the stop (`infra/gcp/dispatch_kube.go`); the clustered hub's listener pod, the same 40 and 5 seconds (`clusteredHubListenerGraceSeconds`, `infra/gcp/clusteredhub_listener.go`); the GCP hub VM's `envoy-listener.service`, which `docker stop -t 30` stops (`infra/gcp/cloudconfig.go`); a host's listener container, with a 30-second stop timeout both where Pulumi makes it (`infra/host/listener.go`) and where the host watchdog makes it again (`--stop-timeout 30` in `infra/host/watchdog.go` and `deploy/envoy-watchdog.sh`); the two compose files that run it, each with a 30-second stop grace and no pre-stop wait (`deploy/compose/listener.compose.yml`, `deploy/compose/single-node.compose.yml`); the AWS webhook listener's Fargate task, which sets no stop timeout and so has Fargate's default of 30 seconds (`infra/aws/webhooklistener.go`); and the load harness's listener, whose manifest sets no grace period and so has Kubernetes' default of 30 seconds (`loadtest/cluster/manifests/listener.yaml`).
The session listener's pod is configured in the deployment repository: a reading of that configuration found a 105-second grace period that includes a 45-second pre-stop wait, so 60 seconds for the stop, and the pod's fit to this rule stands unproven until the measurement's census-records check records that reading.
So every listener in the runtimes above, an edge listener among them, exits within the stop's budget after its ordered stop begins, with the grace period only as a backstop, and the reading names that tail from the stopping record's time to 60 seconds after it, or to the start of the replica's next lifetime where that comes first, on every listener.
An exit without the ordered stop writes no stopping record, so its lifetime reads as a killed process's.
A killed process writes no stopping record, and a graceful stop that uses its whole budget and exits before its stopping record is written reads as a killed process.

### Where the records are kept, and how they are read

The records are kept with the lines, in the `_Default` Cloud Logging bucket of the project that runs the envoy cluster, whose retention was 30 days when its configuration was read on 2026-12-08 and again on 2026-12-21 ("Where the lines are kept", above, gives the second read).
The empty-instance count reads one complete UTC day, which the measurement picks by that count's own sources.
The measurement's copy of the day is the one source of the records for every number and for the empty-instance count, with a copy of the count's day where that day is not the measured day: each copy runs from 5 minutes before the day, or from 72 hours and 5 minutes before it for `absent_population.sql`, to 5 minutes after it, and the query files apply the day's bounds to each entry's own timestamp, or to a message's stored time where they count the messages of the stream read.

The reading of the records is `docs/queries/record_gaps_tails.sql`.
It reads every kept record of the copy, past each bound of the day, and takes the records of each lifetime (`lifetime_id`) in `record_seq` order, which runs 1, 2, 3 and so on:

- A number missing between two kept records of a lifetime is a gap: a record that was not kept.

- A lifetime whose first kept record in the copy is not its record number 1, and that has no kept record in the 5 minutes before the day, is unproven from the later of the day's start and its own start time, which every record carries, to that first kept record, since the records before it may be lost.
  A lifetime that starts after the day has no part in it.

- A tail after a lifetime's last kept record stays unproven until a later kept record bounds it.
  After a stopping record that starts a tail, the reading names it to 60 seconds after that record, or to the start of the replica's next lifetime where that comes first.
  A lifetime with no kept stopping record, as a killed process's, has a tail from its last kept record to the start of the replica's next lifetime, or to the day's end.

- The lifetime's end is the stopping record's time where no tail follows it, and the tail's end otherwise.

- A lifetime with no kept record is not seen, so no day can rule one out.

The reading names each unproven part with its span beside the day's count.
Its parts qualify only the numbers that read the records, and a gap in the lines never makes the count's day unproven.
These cases stay unproven: a request refused before the route's handler (the startup gate, authentication); a panic before any status; a process that ended without a socket's closed record; a tail after a process's last kept record that no later kept record bounds; the span from the later of the day's start and a lifetime's own start time to its first kept record, where that record is not its record number 1 and no kept record lies in the 5 minutes before the day; the part of a lifetime after a stopping record whose `Shutdown` failed or that counts an open socket; a killed process, which writes no stopping record; a graceful stop that uses its whole budget and exits before its stopping record is written, which the reading takes for a killed process; a process that exits through `exitListener`, which writes no stopping record either; a lifetime with no kept record; and a socket's client build and instance status, which the relay-socket records do not hold.

## The measurement's numbers

The traffic measurement runs each read and query outside the programs.
This section names the source of each of its numbers: a query file over the lines, the census records or the measurement's reads, or a query of another store where no file reads it.

### The query files

`docs/queries/` holds one DuckDB file for each number below that reads the lines, the census records, the read of one day of the stream or the consumer-list reads.
It also holds the two files that read gaps: `record_gaps_tails.sql`, the gaps and tails over the census records ("Census records", above), and `line_gaps.sql`, the gaps over the lines and marks.
The measurement runs each file unchanged over its copy of the day, and the tests of the lines and the records run them over their own kept lines.
`docs/queries/queries.go` fixes each file's inputs: the copy's entries, one Cloud Logging entry for each line or record, with its keys under `jsonPayload` and its time and severity on the entry; and the JSON-lines schema of the stream read and of the consumer-list reads, which the measurement writes its reads in.
Each file takes the window's bounds and its inputs as parameters, and applies the window to each entry's own timestamp, the time the program wrote in the line, never the time Logging received it; a file that counts the messages of the stream read applies it to each message's stored time.
Each file counts each pair of lifetime id and line number, or of lifetime id and record sequence number, once, since a copy run again over the same hours repeats entries, as a cancelled copy keeps what it wrote.
A file reads only the keys this document fixes for each line and record, and no file reads a key a program adds of its own.
Each gap or unproven span qualifies only the numbers that read its source: those of `record_gaps_tails.sql` sit beside the empty-instance count and the numbers of the census records, and those of `line_gaps.sql` beside the numbers that read that program's lines.

### The tools that check the lines

`linequery` runs a query file as the measurement does: it writes a test's kept lines as Cloud Logging entries in the form of an entry read from the store (`linequery/testdata/copied-entry.json`, every value a placeholder), writes the reads in the schema that `docs/queries/queries.go` gives, and runs the file with DuckDB.
The tests pin the DuckDB command-line release, 2.0.1, by version and sha256 for each CI platform in `bazel/tools/pins.yaml`, as a declared Bazel input (`//bazel/tools:duckdb`, which `DUCKDB` names), since Bazel's sandbox denies the network; a test without it fails and never skips, and the measurement fetches the same version with the same checksum.
The `TestTheQueryFiles` tests (`linequery`) hold each file's counting and window rules over hand-made entries and reads, and the live tests of the listener and of Dispatch run the files that read their lines over the lines they kept.

`census -jsapi` (`internal/measurebounds/census`) checks that each site that handles a JetStream API answer writes its line.
It type-checks the non-test files of every package the listener, Dispatch, the intake receiver, the role service and the daemon build, and takes as a site each call, outside a request helper's, a wrapper's or a forwarder's own body, of a JetStream method of nats.go that sends a `$JS.API.` request (publishes, pulls and a subscription's `Unsubscribe` left out, but a key-value watcher's `Stop` in, since it deletes the consumer nats.go made for the watch), of a bus request helper or wrapper method, of a function that sends a request and hands its answer back unread (`forwarders`), of one of the module's own interface methods whose implementation makes such a request, or of a request handed a `$JS.API.` subject.
A site passes where a call of `eventline.APIError` or `eventline.APIErrorCode` in its own function, with a constant caller spelled as the census names that function (`Recv.Method` for a method, the function's name otherwise), covers it, or where `jsapi-exceptions.txt` beside the command names the site with the reason its answer gets no line there: the answer is a publish acknowledgement (a key-value write) or a body's put, whose one error carries nats.go's own meta read and purge answers with its publishes' acknowledgements, or the function forwards the answer unread to a caller whose site writes it.
The census prints `MISSING` for any other site.
A line helper call covers the nearest site that starts before the call ends and that no other call covers, so a function with two sites needs two calls, and a site inside the call's own arguments is covered by it; walking back, it also covers each earlier such site that lies, beside each site the call already covers, in another arm of one `if` or `switch`, and passes over each that does not, since only one arm's request is sent.
It covers no site after which a `return` or a `panic` in the site's own block, or in a block around it within the same function or function literal, leaves before the call, unless a jump that can pass over the exit comes between them: a `goto`, a labeled `break` or `continue`, a `break` that no `for`, `switch` or `select` between them takes, or a `continue` that no `for` between them takes.
The census reads no family from a line helper call, so a reader of the census holds each site to its own family.
A program the census names whose package its module does not hold prints `UNKNOWN`, and the census exits 2.
It prints `INNER` for a line helper call in a request helper's, a wrapper's or a forwarder's own body whose caller is that body's function, a body that handles an answer itself, which no call of it hands its caller; and `UNTRACED` for one in a function with no site that hands a request a subject the census cannot read, such as a parameter or a prefix its caller gives, whose request can be a JetStream API request no site names.
Any other line helper call whose caller is not the function of a site in its own function is `STRAY`.
`go -C packages/envoy run ./internal/measurebounds/census -programs "$PWD"`, from the repository's root, runs it over this module and the daemon's and exits non-zero on each `MISSING`, `STRAY` and `UNKNOWN` line, while `INNER` and `UNTRACED` lines fail nothing.
It runs before a merge as a program, so a later change that adds a JetStream API call site with no line is caught only by a run of the census or by a larger `/jsz` remainder in the measurement.
To add a site, call `eventline.APIError("<function>", "<family>", err)` in the function that handles the answer, or `eventline.APIErrorCode` with the code it decoded from a raw answer, and run `go -C packages/envoy run ./internal/measurebounds/census -jsapi "$PWD/packages/envoy" ./<package>/...` from the repository's root (`"$PWD/packages/daemon"` for a daemon package); where the answer gets no line there, add the line `<import path> <function> <callee> <reason>` to `jsapi-exceptions.txt` instead.

### Where each number comes from

- Stored messages a second, and their size, by subject family: `stored_messages.sql`, over the read of one day of the stream, which holds for each message its sequence, time, full subject, subject family and data size, and no part of its body.
  The read lies within the stream's 72 hours; it starts earlier where the ClickHouse count's subject list needs it, and runs within 72 hours of the message at the lowest floor that the list needs ("The ClickHouse count", below).
  Messages before the day serve only that list.
  A day is measured only where every read of the stream's information through the window, under the JetStream reader grant (`natsgrant.JSRead`), from the second-to-last consumer-list read before the day's start through the day's stream read, names the retention `limits`, and the day's stream read misses no sequence apart from age at the stream's front; otherwise the day is not measured.
  The full subject, which can name a private project, serves only the join of eligible recipients and the ClickHouse count: it stays inside the production project and is dropped after them.

- Eligible recipients for each stored message, by family and kind: `recipients.sql`, over the stream read, the consumer-list reads and the `envoy.delivery` and `envoy.durable_ack` lines ("Eligible recipients", below).

- Deliveries a second, counted on the acknowledgement: each source keeps its own rule.
  `deliveries.sql` counts the `envoy.delivery` lines by the outcome counters' rule for a receipt, the first `received` line, or a `done` line where no `received` came first, once for each recipient and stream sequence.
  `durable_acks.sql` counts the `ack` lines of `envoy.durable_ack`, without the `give_up` lines, once for each durable and stream sequence.
  `clickhouse-notifications`' count is a query of ClickHouse ("The ClickHouse count", below).

- Webhook deliveries by route, event and hook, body sizes and check observations: `webhooks.sql`, whose rows name the program, since a reading takes the program that serves the public route.

- Registrations and refusals by cause, live sessions and topics per session: refusals by cause come from `envoy_registrations_refused_total{cause}` ("Registration refusals", above), since many refusals, the rate limit's among them, come before the route's handler and have no census record.
  The listener is scraped every 60 seconds, so refusals counted after a process's last scrape are never read.
  Registrations accepted come from `registrations_accepted.sql`; topics per session from `topics_per_session.sql`, each session's latest accepted registration; live sessions from `live_sessions.sql`, the distinct session ids of each 5-minute window, since a session registers again about every 103 seconds; and the empty-instance count from `empty_instance.sql`.

- Deregistrations by result and caller, session starts and ends: `deregistrations.sql` and `session_starts_ends.sql`.

- Roles held: `roles_held.sql`, which takes for each minute the `roles_held` of one listener's latest mark, never a sum across listeners, since every listener copies the one bucket.
  The copy leaves a deleted claim out, whereas the bucket's key count holds its delete marker.
  The number counts claims, which can be a few more than the distinct holders.
  Where role leases replace the claims, it counts only the leases in the copy whose holder is live or unresponsive, since a lease has no expiry of its own and its holder ends only at the gone horizon.

- Role sends by caller: `role_sends.sql`, where a listener line is one send, and the outbox's sends are its pairs of event id and role route, each counted once.

- JetStream API calls and errors by code, and the caller of each error: the totals come from each server's `/jsz` (`api.total`, `api.errors`), which hold a remainder that no line explains ("JetStream API errors", above), and the code and the caller from `jetstream_api_errors.sql`.

- Messages stored each minute: no file reads it.
  It is the rise of the stream's last sequence, `nats_stream_last_seq` for `ENVOY_NOTIFICATIONS`, which the hub's prometheus-nats-exporter gives from each server's `/jsz` every 30 seconds.
  Each copy's series carries its leader and server as labels, so a leader move or a restart starts a new series.
  A reading takes, at each minute's end, `max by (stream_name)(nats_stream_last_seq{namespace="envoy",stream_name="ENVOY_NOTIFICATIONS"})`, and takes the minute's rise as that value less the highest value of every earlier minute, never below 0: never a rate or an increase of one series, and never a sum across copies.
  A copy behind the others can make the highest value fall for a while, as when the server that held the highest copy restarts, and that fall counts nothing.
  A minute with no fresh sample is unread; the next read minute's rise covers both, and the window's first minute takes the minute before the window as its baseline.
  The count misses a stream made again or restored, and a purge past the stream's end.

- Writes a second to each key-value bucket: no file reads it.
  It is the rise of the last sequence of each bucket's stream, from the stream information that the JetStream reader grant reads, read through the window.

- NATS connections and reconnects an hour: no file reads it.
  It is the rise of each server's `nats_varz_total_connections`, which the hub's prometheus-nats-exporter serves from `/varz`, with `nats_varz_connections` for those open.
  A reconnect is a new connection there, so the count holds connections and reconnects together.

### Eligible recipients

`recipients.sql` takes a message's recipients as the distinct recipients of its lines: the session or role of each `envoy.delivery` line, and the durable of each `envoy.durable_ack` line, by its logical name, leaving out `dispatch-ci` and `dispatch-ci-receipts`, whose sequences are another stream's.
To these it adds each consumer whose filters match the message's full subject, in the consumer-list read of the message's minute, and that has no line for that sequence.
A consumer matches only where its creation time (`created`) is at or before the message's time, so a consumer made later in the minute does not count for it.
This covers a session whose owed messages expired in bulk, whose line names no sequence, and each durable that writes no line.
A session's consumer, one whose metadata holds `envoy.session_id` or whose name is `s-` and the session id, stays in.

A durable that writes no line, ClickHouse's reader among them, counts its eligible messages from the stream read and its filters in the consumer list: it is a recipient of a message its filters match only where some consumer-list read of the window shows its delivered stream sequence at or above that message's sequence.
So a durable that nothing reads is left out: the retention durable, `keep-to-max-age-g<gen>`, by its name, and any other durable whose reads never show that sequence, as one whose reader runs at no replica.
Where a message with a role line is stored on one of a session's own subjects, its agent subjects and its four per-session forms (`bus.SessionOwnSubjects`), the role line counts its delivery, so the consumer of the session that owns that subject is left out, whichever of its filters matches: a filter on a followed topic that covers a form stands in for the form's own (`joinedSessionFilters`).
Any other consumer that matches the message and has no line for it is still a recipient.
The file reports each consumer left out for a message on a `left_out` row of its own, with its reason (`retention_durable`, `never_delivered` or `role_holder`) and the number of messages it is left out for.

The sender counts as any other recipient: a session's own consumer, whose filter holds every topic of its row, delivers its own message on a topic it follows, and that delivery is work.
The fan-out's echo refusal (`judgeFollowedTopic`) is no delivery.
The listener makes ClickHouse's durable with `bus.ClickHouseFilters` but never updates one that exists, so the report names any difference between those filters and the ones the reads show.

### The ClickHouse count

ClickHouse's reader acknowledges `clickhouse-notifications` and writes no line, so its deliveries are a count of ClickHouse's `events.bus` for the day, within its retention, as `legion_dispatch_reader`, within that grant's limits: 5 seconds, 2 GB of memory, 200 MB read and 100,000 result rows a query (`internal/dispatch/telemetry/REFERENCE.md`).
`events.bus` holds no stream sequence and keeps a redelivered message as a second row, so the count counts each pair of subject and body MD5 once in the day: two different messages with the same subject and body count once.
It runs one query, or one set of slices, for each subject in its list, with `stream`, `subject` and `written_at` in its filter, so that the table's key, `(stream, subject, written_at)`, narrows what it reads:

```sql
SELECT DISTINCT MD5(body)
FROM events.bus
WHERE stream = 'ENVOY_NOTIFICATIONS'
  AND subject = {subject:String}
  AND written_at >= {from:DateTime64(3, 'UTC')}
  AND written_at < {to:DateTime64(3, 'UTC')}
```

The list is the subjects that match the filters the consumer-list reads show for `clickhouse-notifications`, among the messages that the stream read holds from the lowest acknowledgement floor of that durable in the consumer-list reads, from the second-to-last one before the day's start through the second one after the day's end.
`written_at` is when the reader wrote a row, and a message stored before the day that the reader wrote, or wrote again, in the day lies above that floor.
A query of `DISTINCT subject` over the day is not used: the table is partitioned by month, so a query with no subject in its filter reads every part whose times meet the day, which after merges can hold most of the month, and can pass 200 MB.

The stream read gives each subject's messages and bytes.
A subject whose day passes 50 MB or 25,000 messages, a quarter of each limit, is read in slices of `written_at`, each answering its distinct body MD5s, and the repeats across slices are removed.
A whole-day query or a slice that fails a limit is read again in halves, down to one minute of `written_at`.
A one-minute slice that still fails a limit is counted by `count()` of its rows, which counts each copy and each repeated body.
Where `count()` also fails a limit, the minute's count is the number of the subject's messages in the stream read whose sequence is above the durable's acknowledgement floor at the consumer-list read one before the last read before the minute, and at or below its delivered stream sequence at the read one after the first read after the minute.
The report flags each minute counted by `count()` or by the stream read, and a day with a flagged minute has a count that is an upper bound.

A day is flagged, and not measured, where the durable's creation time in any of those reads is later than the second-to-last read before the day's start, since a listener then made it again and it writes the stream again from its first message; or where the stream's first sequence at the stream read is above the lowest floor that the list needs plus 1.
The whole count, exact or an upper bound, has these limits, which the report states beside it: a pair whose earlier copy was written before the day can be missed; and the count holds only where the clocks of the reads and of ClickHouse differ by less than one read, and where the durable's floor does not fall, as it can where the server lowers it after the stream loses data (`AckFloor`, `internal/bus/session_consumers.go`).

## Profile server

`ENVOY_PROFILE_PORT` starts a profile server on a port and a mux of its own, bound on `ENVOY_LISTEN_HOST` (`cmd/listener/profile_server.go`).
It serves `net/http/pprof`'s index (`/debug/pprof/`, which serves `heap` and the other named profiles), `cmdline`, `profile` (a CPU profile) and `trace`, in a server with its own read-header timeout.
It answers 404 to `/debug/pprof/symbol`, which the index page still names: that handler reads a request of any size and holds its whole answer in memory.
Without that route, `go tool pprof` reads each profile in its default format, which carries the function names, and fails on the text format (`?debug=1`) where it has no copy of the program.
The server reads at most 1 KiB of a request's body, which no route needs: the other handlers read a request's form, and without the limit they hold tens of megabytes of it in memory, and a larger file in the temporary directory, for as long as the profile runs.
Unset, no profile server starts; `0` binds a port the kernel chooses and logs the address it bound, for a test; a value outside 0 to 65535 refuses the start, naming the setting.
Neither the API port nor `ENVOY_PROXY_PORT` serves any of these routes: the API mux answers 404 to them.
The in-cluster listener's profile port is `6060`: a deployment that serves the listener's profiles sets `ENVOY_PROFILE_PORT=6060`; the listener's Deployment in `infra/gcp` (`dispatch_kube.go`) sets no profile port.
The profile server checks no credential: before enabling it, a deployment must fence its port to trusted callers, with a NetworkPolicy or an equivalent network rule.

## Write route answers

`POST /v1/interests/subscribe`, `POST /v1/interests/unsubscribe`, `POST /v1/roles/set`,
`DELETE /v1/interests/{session_id}` and `DELETE /v1/sessions/{session_id}` do every store read and
write inside the same 3.5 s budget taken from the request's own context, where a silent bus held
each for the 10 s JetStream wait: each bucket call waits through `bus.BoundedOn` (`internal/bus/kv.go`), which stops waiting when the context ends, and ends the call at the drop of the connection it went out on, with `bus.ErrRequestLostWithConnection`.
A call through nats.go's legacy KV handle takes no context, so that wait is all that bounds it; a call sent under the context, as the session delete sends its read and delete (`bus.KeyValue.DeleteAtRead`) and the interest writes and deletes theirs (`UpdateWithin`, `DeleteWithin`), is also not sent once the context has ended.
`POST /v1/interests/unsubscribe` and `DELETE /v1/sessions/{session_id}` are the exception to "the request's own context": they are a plugin's stop, the hand-back of its role claims and its deregistration, whose caller is most often a process that exits as it sends them, so apiAuth runs each, its broker-token check included, on a context the caller's going does not end (`stopOutlivesItsCaller`, `cmd/listener/apiauth.go`), bounded by its calls' own bounds end to end (`stopRequestBound`), and the claims are freed and the session's record deleted whether or not the caller is still there for the answer (`TestAStopWhoseCallerHungUpIsStillCarriedOut`).
An unsubscribe that names a topic that is no role's is no such stop, since the session lives on and can follow the topic again: its store work ends 3.5 s after the request arrived, the broker-token check included, or once its caller goes, whichever comes first, and the listener sends no write for it after that (`unsubscribeContext`).
A check that used up that time leaves the unsubscribe the `503` below, and envoy-client asks again.
An unsubscribe that names role topics alone, or no topic, keeps the longer bound.
A call through a bucket's jetstream handle under a context with no deadline waits the owning bus client's request wait, 10 s (`bus.RequestTimeout`, unless the client set `bus.WithRequestWait`; a connection no client owns waits 10 s too), since the bus opens that handle with it as its default timeout (`wrapKeyValue`); the jetstream package's own default would end such a call at 5 s. In production that is the 10 s every store's legacy handle waits.
Two callers that hold something while they wait have shorter bounds: a broker token's spent-proof create waits up to 3.5 s (`spentProofCreateBound`, `cmd/listener/brokerauth.go`), and each write under Dispatch's `ci-verify` lease waits up to 4 s (`cistore.RecordWait`), and up to 4 s more where it may have created the head's record, to take in the job attempts that waited for it (`takePendingJobs`).
The CI verify loop starts no new request after its 30-second admission window, which begins after the read-request listing and verify-placement refresh under its lease; each of those batches has one `cistore.RecordWait` bound. An admitted request has a separate 25 s deadline; a write that may have created the head's record can end up to 4 s after it, since that second wait does not end with the request. A request that hits its own deadline backs off; one the pass did not start stays queued without backoff.
Verify passes are at least five seconds apart by their start times; a pass that reaches its admission deadline releases the lease and is due again without another cooldown, and one whose attempts mostly failed leaves the lease free for five seconds after its end.
The `elapsed` field on `ci verify reached its pass deadline` measures work and cleanup, including lease release.
The session reaper's delete and the serial maintenance loops (the interest and role reapers, the known-session touch, the chunk writes) keep the 10 s: they hold no lock or lease a request waits on, and the listener's shutdown still ends each of their writes.
While NATS reconnects, `bus.BoundedOn` normally waits for the bucket's connection within the same context, since with the reconnect buffer off nats.go refuses every send at once then.
Calls marked `bus.WithLockHeld`, and every session-consumer request, instead answer an unsent connection loss immediately.
Their callers release session locks, relay restart turns and role keep guards before waiting through `bus.Reconnected`.
A pull's caller waits there before starting its next `SessionConsumers.Pull`.
A legacy JetStream request begun while reconnecting still answers `bus.ErrReconnecting` immediately.
Store work that did not answer, whatever it names, is `503 {"code":"bus_unanswered","error":"envoy: the message bus did not answer: <reason>"}` with `Retry-After: 1` (`writeStoreError`, `cmd/listener/api.go`).
A context that ends while waiting for the connection keeps its own error beneath `bus.ErrReconnecting`.
A request whose reply the drop lost answers `bus.ErrRequestLostWithConnection`, not the refusal of an unsent request.
The store's own answers keep the answers they had: a refused key its 413 or 400, a held role its 409, and no
key, an undecodable record or a lost compare-and-swap the status the route always gave it; an
error a claim joins from several is one only when every part of it is. A write still waiting for
the connection when the budget ended was never sent and never lands. A write the budget abandoned
after it was sent may still land after the 503: a put rewrites the record the caller's retry
writes again, and a delete or a claim is conditional on the revision it read
(`store.Registry.UpsertPlanned`, `Remove`, `SetRoleWithPrevious`, `session.SessionRegistry.PutWithin`
and `Delete` say why each is safe).
A write that takes topics off an interest record, a removal or a registration whose plan withholds them, is conditional too, and a registration that finds the record unchanged would leave it at the revision that a late write names.
So while such a write can still land, the session's next registration on this listener takes the full path and writes the record even where nothing changed, and so does a role claim: one of the two writes loses, and a registration that loses plans again (`store.Registry.RemovalUnanswered`).
Two writes of a registration are outside that budget.
Its known-session record write has a bound of its own of one second, so it ends within 4.5 s (`knownRecordWriteTimeout`, `answerRegistration`).
The last check that the registration's admission still stands, a read of the bucket's leader, has one second of its own too, and ends within the same 4.5 s on the unchanged path and on the full one (`leaderHoldsAdmissionWithinBound`).
The put of its presence record comes last, with 400 ms of its own that end 4.75 s after the registration began at the latest (`presenceCallTimeout`, `presenceWriteAfterBudget`), so a registration answers within 4.75 s.
The delete of a stopped process's presence record is outside the budget too, with the same 400 ms of its own (`presenceWriter.stopped`).
Two gaps can add to each: each read of the connection's state made once a bound has ended can add up to 100 ms (`ConnLockWait`), and a send or subscribe that meets a handshake begun just after its read waits for that attempt.
A first attempt of the known-session record write that no answer settled, one that ran out of its second or lost its connection, is
sent again within what is left of the budget and that second after it, after 100 ms, then twice
the pause before, up to 400 ms, and each retry's write ends 250 ms before that window does, so
the read of the bucket's leader after it has time of its own. A retry is the same
compare-and-swap at the admission's revision, so a record written since is never written over;
one that finds the record its own lost-answer attempt wrote answers 200 with the record's WARN.

Role-claim writes synchronize the end of the bounded wait with publication admission at `bus.KeyValue.UpdateWithin`, after its effective send-deadline check (`bus.BoundedWriteOn`).
Closing admission before the update is admitted prevents an unfinished callback from publishing later.
An update admitted first remains a possible write if its answer is unknown when the wait ends.
Admission permits the KV update to start; it does not prove that the server received it.

A failed claim retains evidence that it sent nothing or received an explicit refusal, even when its post-refusal guard reread outlasts the bounded wait.
An abandoned attempt with non-permanent nonwrite evidence answers `503` with `Retry-After: 1` and `role_claim_not_written`, with or without `if_claim_revision`.
Primary publish denial remains `403`, a primary payload refusal remains `413`, and another primary permanent refusal remains `400`, without retry advice.
The store distinguishes the primary failure from recovery and cleanup failures where it joins their diagnostics; only the primary failure determines the status and machine-readable code.
An ordinary guard, read or refusal failure cannot become success by adopting a distinct grant, even for the same session and process, or become a held-role `409` because cleanup found another holder.
Outside genuine compare-and-swap conflict handling, recovery requires the stored claim to name this attempt's session, process and `grant_id`, so a write whose acknowledgement was lost can still succeed.
Genuine conflicts keep their separate outright retry and conditional-revision rules.
An admitted but unresolved write keeps its role topic unless cleanup proves that a newer claim revision belongs to another session.

After a role-topic removal whose outcome is unknown, cleanup fences a current interest row that still contains the topic even when a successful role reread finds no holder or another session.
It rewrites that row unchanged, conditional on its read revision, so a delayed removal against the earlier revision loses.
If compensation then observes the topic absent after that clean nonholder read, it makes at most one counter-silent ownership recheck from the remaining cleanup budget, preserving usable send time for restoration.
A clean same-session holder permits a restoration attempt; a continuing nonholder or unreadable recheck adds no membership.
The earlier nonholder read alone adds no absent topic, and ordinary clean-removal cleanup needs no additional read.
The fence preserves registration identity, directory, stopped state, update time, unrelated topics, unknown fields and the chunked layout.
Compensation stays within the existing cleanup deadline and recreates no missing, malformed or server-copied registration.
A crash, failed read or write, exhausted budget, or a winner that commits after the final qualified ownership read can still prevent restoration; the two buckets have no atomic rollback.

A session holds a role exactly when the role's claim in `envoy_roles` names it, so a claim's
rollback and its old holder's topic cleanup are best-effort tidying of interest topics within the
same budget: a claim that landed answers 200 whatever the cleanup did, and a topic left behind
gives nobody the role. Two writes of a session consumer's filter follow such store work before the
answer. An unsubscribe's (`refollow`) runs on the route's request context, so it ends within the
same 3.5 s of the request's arrival: `storedFilterWrite` bounds it by `sessionConsumerCallTimeout`
(5 s) as well, and the earlier deadline applies. The write first waits for the session's lock
(`lockWithin`), which this listener's registrations, relay restarts and deletes of that session
also take. It then sets the filter from the row the bucket holds, in at most five fenced passes
(`fenceFilterWrite`). If the lock is not free before the budget ends, the write gives up and
sends nothing: the listener logs a WARN line, the filter keeps the removed topics until a later
filter write such as the session's next heartbeat, and the route answers 200. If the last pass
fails because NATS is reconnecting or the request was lost with its connection
(`bus: the request was lost with its NATS connection`), the route answers 503.
A claim that took a Legion controller role from another session narrows
that session's filter (`narrowFormerHolder`: a role claim read from the role bucket stream's
leader, a row read, the wait for that session's lock and one consumer call) within what is left
of the claim's own 3.5 s, on a context the client's hang-up does not cancel, so `POST /v1/roles/set`
still answers inside its budget, and a narrowing the budget cut short, or whose filter write met a
NATS reconnect or lost its request with its connection,
is logged at WARN naming the role, its lane and both sessions.

A registration's consumer calls (`consumerFor`, `cmd/listener/session_delivery.go`) hold two waits
of their own inside that budget. In the fixed consumer naming mode, a registration that finds the
session consumers' cutover-marker gate shut, after a reconnect whose hook has not yet read the
marker or while a failed read waits for the bus's recovery, reads the marker on the current
connection itself (`bus.Client.OpenMarker`, sharing the read another registration has out), and is
refused `503 consumer_error` naming the marker only when that read does not open the gate; only a
read of the marker opens it, on the connection it answered on, so no consumer call goes out before
one has. A consumer call, or a reader's restart, that finds the gate shut by a planned renewal of
the session consumers' login that began after the gate opened, or was under way when it opened
(`natscred.Renewals`), reads the marker once more the same way before it is refused, but only on a
connection that is up: the session consumers' connection answers a loss at once, as does a call
under a lock (`bus.WithLockHeld`), so it waits for no reconnect. After any other reconnect it is
refused at once. Each read of the gate's state on the
connection is made within the budget (`readWithin`), so a reconnect's handshake that holds nats.go's
connection lock counts as the gate shut rather than holding the registration past its budget. A
call the hub answers `503` with `err_code` `10008` (`JetStream system temporarily unavailable`,
which a member gives while it knows no leader of the meta group, or of the consumer's or stream's
own Raft group) is sent again after 100 ms, then after twice the pause before, up to 1 s, each such
answer logged at WARN (`retryLeaderless`). Every server
takes the JetStream API on a plain subscription, so a create or update so answered may still have
been made by the meta leader (`bus.ErrConsumerWriteUnconfirmed`): a registration refused after one,
on any attempt, settles the session consumer's filter against the bucket's row as for a call whose
answer was lost, whatever a later call answered. A registration whose budget ends first is refused
as before, `503 consumer_error`.

A server that does not lead a consumer mostly leaves a `CONSUMER.INFO` unanswered, so one sent while
the consumer has no leader can stay so for good. Each read of a consumer (`bus.Client.consumerInfo`)
therefore asks again 2 s and 3 s after its first request, leaves the earlier requests open, and takes
the first answer to any of them, inside its caller's budget. The second repeat comes before the 3.5 s
that a registration may wait for the session's lock, which the read holds. On a stream that stands
still each request holds one of the server's API workers, so at most two repeats are open at one time
in the process, whichever connection and session they are for. A repeat that is due while two are open
waits at most 250 ms for one of them to end and is else not sent: a healthy server ends one in about a
millisecond, and in a stall the server still holds the request of a read that has given up. An error
answer, no responders and a lost connection end the read at once. A read that asked again logs
`consumer read asked again, since no server had answered it` at INFO, with `consumer`, `requests`,
`waited_ms` and `answered`.

In the fixed naming mode a registration does not wait for as long as the hub takes over the create
of a missing consumer (`sendCreate`). Its start and gap are fixed under the session's lock
(`bus.SessionConsumers.PrepareAt`), the create is sent on its own 5 s bound, and the registration
waits for it at most 500 ms, or what is left of its budget. A create that ends in that time is
answered as before; one still in flight is answered 200 with the start and gap it was fixed at and
lands at exactly that start. While it is in flight, a registration of the same session answers
with that start, or with the earlier one that it asks for, and sends no create; its gap is that start's, or its own resume point's when that
point names another stream or lies past the stream's end (`resumeGap`), and a registration whose
second stream read for that fails is refused. A relay restart pauses, and a delete waits for the
create within its bound before it reads the bucket. The landing repairs the consumer under the
session's lock, as a registration's confirm does, and then starts the relay, unless the session
was deleted meanwhile (`land`). A create that fails after its answer is logged at WARN. The
session's next registration warns of the failure and either adopts a consumer that appeared
meanwhile or creates it at the answered start, reporting a gap if that start aged out
(`promisedStart`, `createFailure`). The fresh naming mode creates synchronously.

## Request body limits

Every route that reads a request body reads it to a limit above the largest real request of that
route: a `/v1` route through `http.MaxBytesReader`, and a webhook route through the webhook body
budget's read (`bodybudget.BodyBudget`, below). A body past the limit is answered `413` with an error
that names the limit in bytes and in MiB, whatever the body holds. The route then does nothing
else: it writes to no store, publishes nothing and makes no consumer. A `/v1` route refuses a
request whose `Content-Length` is past the limit before it reads the body. A `/v1` body that is not
JSON stops the decode early, so the route reads the rest of it to the limit: a body past the limit
is a `413`, and any other is a `400 invalid json`.
An oversized chunked `/v1` request receives its `413` without completing the upload.
Response wrappers still account for the reply, but the limiter receives the underlying server writer because Go's body-limit connection signal does not follow `Unwrap`.

| Routes | Limit | Largest real request |
| --- | --- | --- |
| Every `/v1` route that reads a body (`apiBodyLimit`, `cmd/listener/body_limit.go`) | 4 MiB (4,194,304 bytes) | A send or a publish whose message and payload each come near the NATS max payload, the server's default of 1 MiB, which no deployment changes: about 2 MB. The envelope must fit that payload, and it carries the payload and only a one-line summary of the message. The largest registration the live listener held on 2026-11-16 named 802 topics in about 35 KB |
| `/webhook/github` (`githubMaxBody`) | 25 MiB (26,214,400 bytes) | GitHub's documented cap, 25 MB. With `ENVOY_GITHUB_BODIES=on`, the listener projects pull requests, reviews and pushes: on the delivery's own envelopes the fields their readers take (Dispatch's merge window and the delivery's identity), and on its `body` copy the whole projection, the fields Dispatch decodes and those ctx-memory reads. It projects issues, issue comments, review comments and sub-issue changes too: each of their own envelopes carries the fields ctx-memory reads and no others, with no `body` copy. A body that lacks a field ctx requires goes as `github_body_omitted`. Each uses `github_body_omitted` if its envelope is within 8 KiB of the NATS limit or the server refuses it as too large. The omission is shared across the delivery's own envelopes: once one goes as the marker, each one after it, and the copy, take the same marker. An attempt whose copy the server refuses even as the marker adds no copy; a copy an earlier attempt stored stays. CI copies have their own size marker and keep the whole delivery when it fits. |
| `/webhook/slack` (`slackMaxBody`) | 1 MiB (1,048,576 bytes) | Slack documents no cap on an event. It cuts a message's text at 40,000 characters, and the text and the blocks that repeat it come to 480,000 bytes at six bytes a character |

A `/v1` route answers `413 {"error":"body too large: the limit is 4194304 bytes (4 MiB)"}`, and
the send and publish routes record it `too_large`. A webhook route answers the same words as text,
`body too large: the limit is <bytes> bytes (<n> MiB)`, and does not check the signature of a body
it did not read whole.

## Webhook bodies

Every webhook route reads its body, checks the sender's signature on the bytes it read, and only
then parses them: an event whose signature does not check is a `401` whatever its body holds,
Slack's `url_verification` handshake included, which Slack signs as it signs every request. The
two routes read against one byte budget the listener holds, `ENVOY_WEBHOOK_BODY_BUDGET` bytes
(64 MiB when unset), which the start logs as `listener webhook body budget: <bytes> bytes (<MiB>
MiB) held at once across every webhook route` (`bodybudget.BodyBudget`). Each pod serves the webhook
routes and holds its own budget. A body is charged as its
bytes arrive, never past its route's cap (GitHub 25 MiB, Slack 1 MiB) or its
declared length, and stays charged until its handler returns, a refusal included, so a sender
that sends only headers holds nothing. One read at a time may take the total past the budget, by
at most its own body. A delivery whose next bytes do not fit waits for room at most its route's
room wait, in all: Slack 1 s, GitHub 5 s. It is then answered `503` with
`Retry-After: 1`, the listener logs `webhook body refused path=<route> ...`, and
`envoy_webhook_body_refused_total{path}` counts it. Slack retries a failed event nearly at once,
then after one minute and after five. GitHub does not redeliver: the redelivery sweep
(`internal/dispatch/redeliver`) asks again only for the GitHub App webhook's failed deliveries, so
a delivery from any other GitHub webhook is lost.

Anonymous senders can keep the budget full. One read that holds the total past the limit stops
every other read from charging a byte, and a stalled GitHub read keeps its charge for 60 s at a
25 MiB cap, so several senders taking turns, at about 32 MiB of body every 60 s (4.5 Mbit/s),
keep every signed delivery at a `503` for as long as they send. The listener has no cheap bound
for that; the bound is a limit per source in front of it, such as a relay that refuses unsigned
requests.

## Webhook and health check bounds

The webhook routes and `/healthz` do their bus work within the request; the last four rows below
are the checks `/healthz` makes with no call of its own: one from a stall the bus already recorded,
two from how long a cache and the known-session store have gone without a read that completed since
one that could not learn from the stream's leader what to wait for, that waited in vain, or that
lost the copy's revision fences and had to list its keys, or how long a read has waited, and one
from the time the role claim copy's last whole read completed. The webhook routes keep
every status they had and the words of every answer, a `503`'s now in a JSON refusal with its code,
and `/healthz` every answer but a check's that did not answer;
what changed is how long a silent bus can hold them.

| Path | Bus work | Bound | A call that did not answer |
| --- | --- | --- | --- |
| `/webhook/github`, a check_suite or check_run | CI record writes (`cistore.Store.Record`, `RecordSuite`) | each record 4 s (`cistore.RecordWait`: the wait for a write it queues behind, the gap of at most 1 s after a write of the same record that won, which leaves the oldest delivery that waits its write budget, and that budget of 2 s), every KV call included, and up to 4 s more where the write may have created the record, to take in the job attempts that waited for it; the request's work stops at least 500 ms before the socket's write deadline, but for that second wait | `503 service unavailable` with code `bus_unanswered`, as a failed record, for the delivery that leads the write; the others that it carried go into the next write while their own 4 s last |
| `/webhook/github`, any other event | publishes | the request and its work deadline, at least 500 ms before the socket's write deadline; each publish also has the bus's own limit (2 s for the CI lane, 5 s for the other publishes) | `503 service unavailable` with the code of the bus's answer, `bus_unanswered` or `maybe_stored` |
| `/webhook/slack` | publishes | 2.5 s from the handler's start (`webhook.SlackAnswerBudget`), inside the 3 s Slack waits | `503 service unavailable` with the code of the bus's answer, `bus_unanswered` or `maybe_stored` |
| `/healthz` | flush, each cache's KV ping, the active durable's info read (confirmed after 250 ms if unbound), and with fresh session names the selection sentinel, at each probe whose earlier checks passed | 3 s from the request's start, shared (`healthzBudget`), inside the answer's own 5 s (`healthzDeadline`) | `503 unhealthy` naming the dependency and `context deadline exceeded`, except that the flush answers `nats unavailable` alone, and a fresh selection that cannot be read gives `503 starting` before first admission and `200 degraded` after it; a check that answered with a failure keeps its answer (`200 degraded` or `503 unhealthy`) |
| `/healthz`, the KV watch rebuild | none: the stall the bus client recorded for its reconnect hooks (`bus.Client.HookStall`) | a minute of hooks due with no run that succeeded (`bus.RepairGrace`) | `200 degraded`, `KV watch rebuild unavailable: <last rewatch error> (no rebuild has succeeded for 1m0s)`, the stall alone when no run has failed behind it. The fixed naming mode's read of the cutover marker (`bus.ErrMarkerRead`) has its hook on the session consumers' own connection (`bus.SessionConsumers.MarkerStall`), so it stalls on its own and is reported on its own: `cutover marker read unavailable: <the read's error> (no read has succeeded for 1m0s)`, the stall alone when a lost connection ended each read, with `"bucket": "envoy_session_consumers"` and `"key": "envoy.bucket"`, after the rebuild's stall and `; ` where both stall. The stall is read last, on the active pod's answer and a standby's alike (`okAnswer`), so every refusal above stands and a report the pod already carries - a failing takeover, a durable lag that could not be read - keeps its place with the stall named after it. It is deliberately not a refusal, since GKE's readiness probe reads `/healthz`, so refusing would unroute a pod whose caches still hold what they warmed up with (the ECS check reads `/livez` once its task has been ready). The state pages through the `<N>-reconnect-hooks-stalled` alarm on the bus's ERROR `envoy nats reconnect hooks have not succeeded` instead. A shorter stall keeps the answer the checks above gave, since the bus runs the failed hooks again within seconds. |
| `/healthz`, a cache's reads | none: how long the watcher of the interest, session or CI cache has gone without a read of its bucket that completed, since a read that could not read the newest record of its keys, or list the keys the bucket holds, from the stream's leader, or whose consumer did not deliver what the read waited for within the scan idle timeout, or that lost the copy's revision fences and had to list its keys, or how long one read has waited (`kvCache.ReadErr`, `kvwatch.Watcher.ReadErr`). Only those reads count. A read whose scan timed out does not, nor does one that could not read its stream's state when a record it waited for arrived. The role claim cache is left out (`listenerCache.readsReportedApart`): its view and its repair rows report its reads that do not complete | the copy's stale bound: 2 minutes, or half the bucket's maximum age when that is shorter | `200 degraded`, `<cache> KV read unavailable: <watcher> (KV bucket <bucket>): kvwatch: no read of the bucket completed for <age> ...`, with every field of the healthy answer kept, and judged after every check that can answer `503`; deliberately not a refusal, since a read that completes repairs the copy and the watcher reads its bucket again by itself, so a `503` would take a serving listener out of service for a state that repairs itself |
| `/healthz`, the known-session store's reads | none: how long the known-session store's watcher has gone without a read of `envoy_known_sessions` that completed, since a read that could not read the newest record of its keys, or list the keys the bucket holds, from the stream's leader, or whose consumer did not deliver what the read waited for within the scan idle timeout, or that lost the copy's revision fences and had to list its keys, or how long one read has waited, the reads a cache's row counts (`session.KnownSessions.ReadErr`) | the store's stale bound, as for a cache | `200 degraded`, `known session KV read unavailable: known session store (KV bucket envoy_known_sessions): kvwatch: no read of the bucket completed for <age> ...`, with every field of the healthy answer kept, after a cache's report; past that bound the store answers no record (`session.KnownSessions.Opened`), so a send to a stopped session answers `404` and a publish carries no recipient counts; the store is none of the listener's caches, so the self-health monitor does not act on it |
| `/healthz`, the role claim repair | none: the time the role claim watcher's last whole read of the role bucket completed (`store.Registry.RoleClaimRepair`), a read it makes again one minute after each that completed (`roleClaimRepairInterval`) | 2 minutes since that read completed (`store.RoleClaimRepairBound`, a constant and no setting: the default 5-minute live window less two 90-second heartbeats) | `200 degraded`, `role claim repair unavailable: the last whole read of the role claims completed <age> ago, past the 2m0s bound`, with every field of the healthy answer kept, and judged only while the role claim view answers, since a view that cannot answer is reported as itself; before the first whole read completes the view cannot answer, so the answer then is the role claim view's `200 degraded`, `role claim view unavailable: ...`; deliberately not a refusal, since a readiness probe that runs `curl -f` against `/healthz` would take the listener out of service on a `503`, and `POST /v1/roles/set` refuses meanwhile to take a role held under the claimant's own session id |

A call through nats.go's legacy KV handle takes no context and waits out the JetStream MaxWait
(10 s), so a CI write's KV calls and `/healthz`'s pings are waited for through a context
(`kvCall`, `bus.Bounded`) that stops waiting when the bound ends; a CI write's create or update
is also sent under that context (`bus.KeyValue.CreateWithin`, `UpdateWithin`), whose sends end
100 ms before its deadline. A CI write given up on may still land after the 503: it is a
compare-and-swap at the revision it read (a create when it read none), so it never overwrites a
write since, and a redelivery of its observations writes nothing. A ping given up on runs on to its
own end and changes nothing a later ping would not.

## Subscription visibility

An OMP extension keeps its direct NATS subscriptions locally and persists them through
`/v1/interests/subscribe`. `envoy_list()` reports their union: each topic is marked
`live` (local only), `registry` (persisted only), or `both`. This exposes live delivery
state even while an interest registration or cleanup request is delayed or unavailable.
A session's messages do not come from those subscriptions: they come from its own durable
consumer, which the listener relays ("Session consumers" under "Runtime shape", above).

## Role delivery and exceptions

`notifications.role.<role>` is a live, exactly-one-holder lane. A role message sent through
`/v1/messages/publish` is delivered by the route itself: it resolves the current live role holder
and forwards the envelope, which keeps the original role topic, to
`notifications.agent.<session_id>`, where the stream stores it for that session's own consumer.
No holder answers a receipt, because a session receives what its consumer delivers and nothing
else (INFRA-771), so the stream's acknowledgement that it stored the forward is the whole of the
attempt's outcome. Each attempt waits at most two seconds for that acknowledgement; a stream that
refuses the forward because an earlier forward under its `Nats-Msg-Id` is still in process is sent
the same forward again every 50 ms inside that attempt, until it acknowledges the earlier copy
(`startRoleForward`, `publishPastInProcess`). Without an acknowledgement the route resolves the
holder again and forwards the same envelope 100 ms later (one `event_id`, and one `Nats-Msg-Id` for each holder, so
the stream keeps one copy for each holder however many attempts there are), until the stream acknowledges one or
four seconds from the request's arrival have passed. No attempt
forwards to a holder that is not live. The holder's listener holds the stored forward until the
holder's consumer takes it, and reports the holder's agent wake when it did not, as for any message
on that agent subject (below, where a message on a session's agent subject is decided): a holder that read `live` at the forward but
whose process had ended is woken. It answers `200` with the `holder` and its `holder_state`
once the stream stored the forward, and, where it names the holder, with the forward's
`holder_epoch`; a publish of the holder itself gets the `200` with nothing forwarded. It answers `202` when no live session holds the role and the
listener kept the message for the role's next live holder, for one hour or for the keep time its sender asked (`keep_for`, below). The 202 carries
`kept: true`, `kept_reason` and `kept_until`, the end of that keep in Unix milliseconds.
`kept_reason` is `unclaimed` when nothing claims the role, and `holder_lapsed` when the claim's
holder is not live, which also names that holder, its `holder_state` (`unresponsive` inside the
gone horizon, `gone` past it) and, where the caller may see the registration it is of, its `last_seen`. Such a claim stands: the publish is not
forwarded to its holder, the publish does not release the claim, and an `unresponsive` holder can still run, so
the sender starts no replacement for it. It answers `404` with `reason` `unclaimed` or
`holder_lapsed` when no live session holds the role and nothing was handed off or kept: the sender asked for
that with `keep: false`, the publish names no `source_session`, no Dispatch post and no keep time (`keep_for`) under the source `dispatch` while `ENVOY_KEEP_ROLE_WITHOUT_SOURCE_SESSION` is unset, or the keep failed with an
error that proves that it stored nothing (`keepStoredNothing`), but for a `connected_only` publish, a keep too large for the bus, a failed hand-off and two
keeps of a role's kept lane that the deployed stream does not capture. A send that asked for no keep, for a
Legion role whose project answers hand-offs, is no `404` either when the role and session bucket
streams' leaders do not confirm that no live session holds the role (`roleSend.missConfirmed`). It is
the `503` with `Retry-After: 1` of a holder that could not be read, also where the leaders name a live
holder that the listener's own read missed: nothing was handed to the daemon,
and no wake was reported. Where the stream may hold an earlier forward of the send, that `503`
carries `code: "maybe_stored"` (`roleSend.refuse`). A sender that may not see the holder the leaders name gets the `404` of an
unclaimed role all the same, and so does a send with `"handoff": false`, for which no leader is asked,
both only when no earlier forward of the send may be stored. A keep
the bus refused before it sent anything, as a read of its subjects made for the request confirms
(`bus.ErrSubjectNotDeployed`), is the not-sent `503` recorded `subject_not_deployed` ("Send and
publish answers"), with no wake reported when the listener found the refusal before the wake
(`keptLaneRefusal`). A keep whose publish reached JetStream, where no stream answered it, because
no such read confirmed the narrowing while the listener held its NATS connection, or got it back
within the keep's 2 s (`keepUnanswered`), is the `503` with `Retry-After: 1` that says the message
bus did not answer, recorded `bus_unavailable`. Neither costs the sender anything, a wake reported
before the keep included, unless an earlier forward of the same send failed with no refusal, which
may have stored the message. A keep made while the listener has no NATS connection for the whole of
the keep's 2 s is neither: its publish waits for a reconnect and sends nothing, and it is the `404`,
whose wake costs the sender one. By default a publish that names no `source_session` is not kept,
because the dead letter of a copy that expires goes to that session and there is none: its 404's
`error` names the role and says that nothing was kept and why, and the listener reads that the
role has no live holder from the role bucket stream's leader and the holder's registration from
the session bucket stream's leader, never from a copy (`roleSend.resolve`).
`ENVOY_KEEP_ROLE_WITHOUT_SOURCE_SESSION=1` keeps such a publish all the same, for a daemon of an
earlier release, and hands it to a stopped agent's daemon only when it sets `"handoff": true`; its
copy ends telling no one. It has no effect on a role that the role service serves, which keeps a send
that names no session for a live holder alone. Two publishes under the source `dispatch` that name no `source_session` are kept whatever that
setting says: one that asks for a keep time (`keep_for`, below), and one that
names a Dispatch post (`dispatch_post`, `{"kind":"comment"|"message","id":"<uuid>"}`,
`listenerwire.DispatchPost`). The route takes that field from Dispatch's own verified principal
alone (`ENVOY_DISPATCH_PRINCIPAL`), as it takes a send's `role` (`refuseDispatchPost`). It
answers `403` naming the field to every other caller that carries it, and to every caller of a
listener that names no Dispatch principal. It answers `400` naming the field to a publish that
carries it to a topic that is not a role's, from a `source` other than `dispatch`, with a
`source_session`, or with no valid post. With a role publish that asks for a keep time
(`keep_for`, below), it is one of the two publishes the route takes under the source `dispatch`:
every other body under `dispatch` or `github` is refused `400` naming `source`, on every topic
(`publisherSourceRefusal`). When no live session holds the role and the listener
does not hand the publish off (`handOffToLegion`, below), the route keeps such a publish and
answers `202`. Its copy carries `source_event_id` `dispatch-post:<kind>:<id>`
(`bus.DispatchPostEventID`), which no other writer of the route produces. At the end of that
copy, the walk stores an expiry notice for Dispatch (below). A `holder_lapsed` 404 names the same
holder fields and `claim_released: false`. Also the 503 or 500 `GET /v1/roles/<role>` gives when
its first resolution of
the holder, within 3.5 s of the request's arrival, fails (see "Send and publish answers"); `403`
with `reason: "capability"` when the holder does not take the
payload's delivery mode; and `504` with `reason`, `event_id`, `dedupe_key`, `holder` and
`attempts` once the four seconds passed, which keeps nothing, since keeping is the 202 answer
above. That reason is always `delivery_failed`, the one 504 reason the route gives: no forward of the message
can have been stored for its holder (no live holder to forward to, a holder lookup
that failed or ran out of time, or forwards none of which can have been stored, as below). When the stream may hold a forward, the answer is the `503` with
`code: "maybe_stored"` instead (below). A forward a send stored itself - a new copy, or a duplicate of a send
of its own that went out unanswered - later than `roles.ForwardFenceAge` and the route's 3.5 s
budget after the resolution that chose its holder (`roles.ForwardStoredTooLate`) may sit on a
holder that lost the role. The route first judges that by the listener's clock when the stream
acknowledges the forward, and then by the stream's own: it reads the forward back and treats it
as late only when the time the stream stored it is late for the resolution too, and at least the
fence and the budget, less one minute for the two clocks, after the forward's own `issued_at`
(`frameStoredLate`). A forward the stream stored in time is answered `200`. Should its holder lose
the role before it reads the forward, a pass copies it only where a takeover or handover record is
written, and only within that record's reach, as the passages on the two records below say. A
claim, a release or a reap through an edge listener writes none, and neither does a release or a
reap through a host's listener. For a late forward the route reads the role's claim
from the role bucket stream's leader before it answers (`withdrawLateForward`), for the role the
forward's topic names. When the claim still names the forward's holder, the holder reads the
forward from its own subject, a pass can copy it in the same way should the holder lose the role
later, and the send is answered `200`. When the claim names another session or none, the route withdraws the
forward. It publishes a withdrawal mark to the role's kept lane under the `Nats-Msg-Id` that a
takeover pass's or the session relay's copy of that frame takes, and the stream's own duplicate
window (72 hours, longer than any takeover record's life) decides which landed first; a mark the
stream answers as a duplicate is read back at the sequence it names. When the mark landed first,
no copy of the frame can store, and the send starts again, once, in a window of its own, with the
role resolved anew (`pastWithdrawn`); a second forward stored late and withdrawn in one send is answered `503` with
`code: "maybe_stored"`. When a copy landed first, the mark comes back a duplicate, the copy is
already on the kept lane, and the send is answered `200`. When the forward cannot be read back,
the claim cannot be read, no mark can be published at all, or what holds the mark's id cannot be read, the send is answered `503` with
`code: "maybe_stored"` and `Retry-After: 1`. That branch can give the role's holder a second copy
under a new event id if a later pass copies the forward and the sender retries: that duplicate is
accepted in place of a loss nothing reports.

A forward the stream answers as a duplicate of a frame another send stored, a retry under the
same key among them, withdraws nothing: it reads that frame back, from the holder's agent subject or
from Dispatch's form for the holder, with the time the stream stored it. A frame that carries `kept_at` (the kept lane's drain, or Dispatch's outbox, forwarded a kept
copy) or that the stream stored less than the fence and the budget, less one minute, after its
own `issued_at` can carry no withdrawal mark, and is answered at once as the forward the stream
holds, at any age, with no read of the kept lane. So is a frame that names no role: it was sent to
the session itself, as a mention is, and only a role's forward is ever withdrawn. An event that Dispatch wrote to the holder's
subject itself, or to its own form for the holder, carries no send time (`Envoy-Keep-Since`), and its `issued_at` is the event's own,
which can be hours old. No listener withdraws such a frame. So a send that Dispatch hands over takes
it as standing, and so does the drain where the holder's consumer starts at or below the frame's
sequence, by the session's record as the bucket's leader holds it (`dispatchWrote`,
`ConsumerHoldsStored`): the holder's relay gives the frame to its session, or copies it to the role's
kept lane. For another frame of a role stored late the route asks the stream: it publishes the frame's takeover copy to the kept lane of the role the frame
names, by its topic or its `role`, under the `Nats-Msg-Id` the mark takes. A copy the stream stores stands, a handover of the
lane hands it to the role's holder, and the send is answered `200` for the frame. A duplicate is
read back at the sequence the stream names. A copy is answered `200` the same way, whatever its
age: nothing on the lane tells a copy a walk handed to a holder from one whose hour ended with no
holder, and a copy that reached a session is not handed out again. A mark means the frame was
withdrawn, so the route forwards the frame again, under its own event id and the id
`<forward id>:past-withdrawn:<sequence>`, which every listener derives alike, so the retries that
meet the frame store one forward past it on that holder's subject, and answers `200` for that
forward. That is one publish and at most one read of the lane, and one more of each for every
message under the copy's id that reaches nobody, since the copy is stored past it. The forward past it has an
`issued_at` of its own, on this route the time its holder was resolved and on the kept lane the
time of the resend, so a later duplicate of it is judged by its own age: one the stream stored in
time is answered at once. This route withdraws its own forward past a withdrawn frame in its turn
when the stream stored that one late too, and answers `503` with `code: "maybe_stored"`; the kept
lane withdraws none. The session is shown
that time as the message's, `roles.ForwardFenceAge` (55 minutes) or more after the message was
first sent, so the message can stand beside a newer one of the same sender and look as recent. If
the withdrawal cannot be written or read back, the copy or its read fails, or an edge listener
cannot use the kept lane, the send returns `503` with `code: "maybe_stored"` and `Retry-After: 1`. The listener
records `forward_unsettled`. If a key reused for a second role meets a withdrawn frame of the first role,
the publish route returns `409` and records `forward_key_conflict`, when no earlier forward of the
send may be stored. The sender must use a new key
for a different message. A frame for another role that was not withdrawn still gets the duplicate
answer for the frame that stands. The drain also compares the complete message and sender where a
caller chose a minted-looking key: its spelling proves no ownership. It compares at each id that the
stream answers with a copy it has, and past a copy that is not this message, or that the stream
proves gone, it goes on under `<the first id>:past-other:<sequence>`. A message under an ordinary key
that does not fit under that longer id goes out under its own event id. A distinct collision whose key the unchanged host
deduplicates by ends with `key_conflict`, as does another role's withdrawn-forward conflict.
The dead letter to the sender, or notice to Dispatch, identifies the conflicting copy and tells its
sender to use a new key. If the copy names no sender session and is not Dispatch's, the listener
logs the drop at ERROR and counts one failed delivery. The drain continues with the next copy.
The same owned event is an exception to a words mismatch: a shortened recovery copy can recover the full holder message when its event id, source, source event id and sender match.
Another sender or source gains no recovery by copying an event id.
The kept drain takes the recovered message from the stored holder copy, but the origin and origin-drop report from the kept copy it is walking, except that a copy on Dispatch's per-session form keeps that form and gets its own origin-drop report.
Where the marked forward of a key of the minted form, whether its sender or Envoy chose it, is too large for the bus, the drain tries the unmarked forward form under its own key id and checks duplicates the same way; if that form does not fit either, the message ends at once with a `too_large` letter, and holds up no message behind it.

A retry under the same key is the same request, which can be answered as the first send was. So when a frame's
copy on the kept lane ended its hour with no holder taking it, a later retry that meets the frame
as a duplicate is answered `200` while no session receives the message. The sender had the copy's
dead letter, which tells it to send the message again as a new message with a new key, when its
publish named a sender session (`judgeKeptRoleCopy`) and the bus took the letter (an ERROR line says where it did not), whatever the copy's age: a stale copy, one kept with no keep time that a
walk first claimed long after its window (`roleKeepStaleAfter`), gets it too,
and its drop line and count name it stale. A copy of a publish that named no sender session ends
with the drop line (`listener dropped a kept role message older than the keep window`) and no
notice to anyone: the retry's `200` is the only answer that sender gets. Dispatch's own copies end
with an expiry notice to Dispatch in place of a dead letter. A
holder whose own consumer still holds a frame whose takeover copy stands can be handed one message
more than once under one event id, which its host shows once. Nothing is deleted: the forward
stays on the holder's subject and the mark on the kept lane, where the walk ends it with an Info line and forwards it to no one. A send whose
last attempt ended while the stream still refused its forward as in process is answered instead
`503` with `code: "maybe_stored"`, `Retry-After: 1` and the error `envoy: an earlier attempt of
this message is still being stored: <reason>`, recorded `earlier_attempt_in_process`: the stream
may yet store the earlier forward for the holder (`roleSend.maybeStored`). The route publishes an
exception only behind its 404, as below: its sender has every other answer.

The listener keeps a role message on a stored subject of its own,
`notifications.envoy.kept.role.<role>`. No session may register that subject, and no consumer of
the notification stream delivers it, so a kept copy never re-enters the delivery path it was
taken out of. `notifications.role.>` is still not a stream subject. The next
session that claims the role is handed the role's kept copies off its own claim request, and the
claim is answered before they are forwarded. One walk of a role's lane is bounded - twenty
forwards, two hundred copies read, sixty seconds - and the handover around it walks the lane again,
for the role's holder as it resolves it each time, until the lane is empty, a walk with no live
holder stops at a copy inside its hour, or three walks running make no progress at all. A look at
another walk's standing claim is not one of the three: it, and a walk that failed while the holder is
live, is waited out on a widening cadence. A lane that NATS lists and
cannot read (`bus.ErrUnreadableSubject`) ends its walk instead, so the role's lock and its other
lanes do not wait for it: one retry for each role waits outside the lock and walks the lanes again on
the same cadence, for the handover's ten minutes (`retryUnreadLanes`). A walk ends in the same way
where the stream names the holder's copy as a duplicate, returns no message at its sequence and does
not prove that the copy is gone (`readForwardedFrame`). The listener keeps how far
the search of such a lane got, and its next handover of the lane goes on from there, so that a retry
does not read the same part of the stream again (`roleKeepGuards.takeSearch`). The role's cursor,
`notifications.envoy.kept.cursor.<role>`, carries the lane's progress and one walk's claim of it,
so two listeners walking one lane do not forward a copy twice. A copy a walk ends in one cursor
write with no claim - one it sends nothing for, or one whose dead letter the stream would refuse
before its publish - carries an `end_id` of the walk's own in that write (`bus.KeptRoleCursor`).
When the stream stores the write and its answer is lost, the walk reads back the one write stored
after both the cursor it wrote against and the copy it ended, which can lie days apart, and reports
the copy only when that write carries its own `end_id`; another walk's write there means that walk
reports it. A handover this process lost - a
restart, a rolling deploy - is picked up by a sweep every five minutes, which hands over every lane
that holds copies after its cursor, whether the role has a live holder, a holder that is not live
or no claim at all. The sweep is a loop of the pod holding the machine's delivery lease, and each
such pod sweeps at a phase of its own in each five minutes of the clock, read from a hash of its
host name (in Kubernetes, the pod's name), so its first sweep comes within five minutes of the start
of its receive term and two listeners started together do not sweep together. A sweep's
pass walks the kept copies of every role from where its last completed pass left off. It reads
the newest message under `notifications.envoy.kept.>`, then reads each message there
up to that one, passes over each that is no role copy (a drain cursor, an expiry notice, a
stored notice to a daemon), and reads the head and cursor of each lane it finds. It uses one filter
for the default and keep-time
copies because nats-server loads every file-store block from a read's start to its match with the
stream locked, so a filter of the rarer family would cross hours of the stream in one read. An
empty kept prefix costs no stored-message read. A walk
that does not come to the message it read as the newest fails, as when the stream lost it meanwhile,
and the next pass starts where this one did. So it does when the pass, after its last lane-head read,
cannot read back that message, or a drain cursor past it that was the newest a head read had returned
(at WARN): the walk and the heads could be of two states of the stream. A restored stream loses its
newest messages first, so these reads are enough: a loss after them takes the message that the next
pass reads back, or only messages that the start does not rest on. A pass reads the newest message
before it reads back the one its start rests on. The other way round, that one could stand and the
stream then be restored and filled again, and the walk would start past copies that no pass read. A
newest message below the one the pass's start rests on is the answer of a server that lost the
stream's lead. A walk that ended there could hide the copies before the start, so the pass walks to
the message its start rests on instead, unless the server cannot read that one: then it walks from
the stream's start, which has no copy before it to hide, to the newest message it was told of.
A read of a lane's head or cursor, and the read back below, loads the block that holds its message.
Reading the head of every lane across the
stream's 72 hours would load about the whole stream into the leader's memory. The next pass
starts at the oldest copy whose cursor has not passed it or whose lane head the sweep could not
read, and that the stream still holds. A copy at the stream's 72-hour age limit can leave between
the walk and its lane's head read and then read as past its lane's cursor, so a pass in which a
lane holds the walk reads the stream's first sequence once, after its last lane-head read; no copy
below it holds the walk, whatever its lane's cursor says, since it left at its age, no handover can
end it, and a walk held at it would start again at the stream's oldest kept copies. If no copy
holds the walk, the next pass starts after the last copy it walked. A copy waiting inside
its keep window keeps the walk about that window and one interval behind the stream's end. The
first pass of each receive term walks every kept copy the stream holds. So does a pass that reads
a stream identity other than the last
(`envoy_stream_id`), since a stream created again numbers its messages from 1; a pass that reads no
identity; a pass that finds another leader of the stream than the last pass did, or the same server
leading again (`bus.StreamLeader`, from the read of the newest kept message), since the walks so far
passed over each copy that was damaged on the former leader's disk; and a pass that reads back the
newest message any completed pass since the last reset
rested on - a copy a pass set the walk start by, or a drain cursor a lane-head read returned that
found a walked copy finished (one read, near the stream's end unless a lane holds the walk far
back) - and finds the stream no longer holds it at its sequence with its stored time, as a stream
restored from an older snapshot under the same identity between two passes does, and as a stream
does once that message left at its age (the last two at WARN). A pass that finds the stream holds a
message there that the server cannot read walks every kept copy too, at WARN, as does each pass after
it until one completes: a pass that ended there would leave every role unswept until that message
left. One case can go unnoticed: a stream restored to an older state and then to the newer one again,
both under one identity and both within one pass, holds every message that pass reads back, though a
head was read between the two. Before the walk, a pass checks the
stream identity and can read back a prior pass's mark even when the kept prefix is empty.
`envoy_role_kept_sweep_walked_total` counts the copies the walks read, and
`envoy_role_kept_sweep_hold_age_seconds` is the age of the copy the next walk starts at, 0 when none
holds it back; a pass held at a copy an hour past the end of its keep, and never under two hours
old, names the role whose lane holds it at WARN (`listener kept role sweep's walk is held back at a
copy two hours old or older`, with the copy's `keep_window`).
`envoy_role_kept_sweep_passes_total` counts the passes that completed, each one whose walk came to
its end, whose messages the start rests on the stream still held after the lane heads, and whose
context did not end, so copies walked with no pass counted are passes that failed or were cut off. A walk
that finds no live holder ends each copy whose keep ended and stops at the first copy inside its keep,
which waits for the role's next live holder. The walk and the handover, the sweep's included, read
who holds the role from its claim record in the role bucket, never from the listener's copy of the
claims: a walk reads the record before each copy and goes on only while it names the holder the walk
forwards to, and a read that did not answer ends the walk as a failed one. Each forwarded copy
carries `kept_at`, the Unix-millisecond time its message was first kept, so the holder can judge
the message's age, and the forward's headers carry the same time (`Envoy-Keep-Since`,
`bus.Keep.Since`): a takeover's copy of the frame keeps it, and a copy's keep window counts from
it, not from the copy's own store time (`bus.KeptCopyStart`), so a message moved from holder to holder
ends, with its dead letter, one window after its publish.

A copy on the lane of a private project's role is forwarded only to a holder whose session entry names that project as one that Dispatch did not refuse it (`keptRoleWithheld`).
The walk reads that entry from the leader of the entries' bucket before each such copy, because this listener's own copy of it can still name a project that the holder has given up.
For any other holder the walk, a handover's or the sweep's, stops at the first copy inside its keep, as a walk with no live holder does: the cursor stays before that copy, the later copies of the lane wait behind it in their stored order, and a copy whose keep ended is still dropped.
The project is the role's own, so every copy of such a lane waits for the same reason, and no copy on the lane of a public project's role, or of a role of no project, waits for this rule.
A copy on such a public lane whose own text tells of a private project is forwarded, and the holder's relay judges it as it judges every other frame.
The waiting copies are handed over by the claim of the role that records the project for its holder, by the holder's next registration that changes the projects of its entry, or else by the next sweep.
While the listener holds no list of private projects that it may act on, it leaves the lane of each role whose project the holder's entry does not name in the same way.
As a static NATS user the listener beside Dispatch reads no such list, so it then always leaves such a lane to the walk of another listener.

A receipt tells a sender that a session of the role took its message: that the holder's session
answered the frame done to the relay that sent it, which it can also do after three failed tries to
show the message. Neither the stream's acknowledgement of a forward nor the session consumer's ack floor is
one: the first says the frame is on the holder's subject, and the relay acknowledges frames the
session never receives - a frame it copies to the role's kept lane because the role's claim does not name the session (`takeOverCheckedFrame`; the session can have received one that it did not answer), one too large to relay, which it acknowledges at the session's
`done` to the notice sent in its place (`noticeReply`), and one an edge's relay socket withholds
from its session, which it answers done marked withheld (`Envoy-Relay-Answer: withheld`, with the
header `Envoy-Relay-Withheld: true`, which the `done` of a relay socket of an earlier release carries alone;
`relayAnswerOf`). None of them makes a receipt owed. A message sent both as its notice and as a
whole copy sends the receipt only where its client entry's settling `done` goes to the whole copy:
the session's client hands its host the first copy that reaches it and answers `done` to each copy
of that entry in arrival order, so a `done` to the notice first means the host read the notice,
and a copy the client took with the notice sends no receipt at its `done`. A copy whose first
answer reaches the relay while no entry of the message is open is one the client hands its host
as a new delivery, since the notice carries nothing the client matches to the message, so its
`done` sends the receipt; the edge's withheld answers close no entry, so the entry's settling `done` sends it after a withheld `done` too.
Each message the relay records owes one role receipt at its completion, with at most one publish in flight and retries under the same message id.
Each transition that can make it due, the completion, every acknowledgement the relay sends, a frame's answer and a pause probe's settlement, runs one check (`receiptClaimLocked`): a completed message whose receipt is owed claims it under the relay's lock, which marks it in flight, and a receipt in flight is never claimed again, so a copy answered `done` while the publish runs is acknowledged at once and sends no second receipt.
A whole copy's `done` that completes the message through a forgotten reply token acknowledges nothing, and the message's next acknowledgement claims the receipt: its next live frame's `done`, a withheld `done` included, a pause probe's settlement, or an acknowledgement outside a frame's answer, a role takeover's among them.
A floor's drop of a completed message, or its removal below the stream's first sequence or on another stream, also claims the receipt and publishes it with no acknowledgement.
A retryable failure of that publish is given up at once as `not_stored`, since no later frame can retry it.
Where the relay acknowledged the message before its completion, the completion claims the receipt itself with the same result rule.
The publish's result reads the message as it stands at the result (`receiptResultLocked`): a receipt claimed in a frame's answer of a message still unacknowledged acknowledges that frame once it is stored, refused or given up, and a failure that can pass leaves it owed to the message's next `done` and naks the frame; a message another path acknowledged while the publish ran answers no frame and gives such a failure up.
A message that a floor or a removal drops while its receipt is being sent stays findable by its stream and sequence until that publish's result (`relayRecord.receipting`).
Each acknowledgement finds its message before the `Ack()` (`messageHeld`, `ackFrame`), so one of any copy, a copy framed after the drop included, reaches the receipt's result, whether it came before the drop or after it, or after the relay's end.
Such a message is no part of the record otherwise: a copy framed meanwhile makes no new entry and counts no second completion, and no floor or limit reads it.
The relay's end keeps no message for a later copy: an acknowledgement or a publish still out holds its own, and a returned run lets its ended record go (`releaseEndedLocked`).
A floor or a removal also ends the retry of a message the relay never acknowledged (`lastCopySent`): the server sends no further copy of it, so a failure that can pass counts `not_stored` and acknowledges the claiming frame, as at the twentieth delivery.
The relay's end alone proves no such thing, since the next relay receives the message, so there a failure that can pass counts nothing and naks the frame.
A message of a stream the relay left, or that a read found replaced (`streamGoneLocked`), comes to no later relay, so the relay's end settles it as a removal would: it sends the receipt a completed one owes and ends its retry.
An acknowledgement that another path sent between its `Ack()` and its transition under the relay's lock is not yet in the record at the result, so a retryable failure there leaves the receipt owed and naks the frame; the acknowledgement's transition then claims and publishes it again, after the relay's end too.
The listener's shutdown waits for an acknowledgement from before its `Ack()` until its transition has run, and for the receipt that transition starts (`sessionRelays.lines`).
A missing publish acknowledgement leaves storage unconfirmed, not necessarily absent (`bus.ErrUnacknowledged`).
The retry uses the same receipt message id (`owed.ID`), so JetStream suppresses a second stored copy while that id remains in its duplicate window.
The retryable failure counts no terminal outcome; the later attempt counts only when it is acknowledged, refused for good or given up.
The record keeps a completed message's entry until the receipt is sent and the relay acknowledged the message, or until a floor passes it, which first claims a receipt still owed.
A copy framed after the receipt went out, whose message the record holds as a done sequence, sends none.

A missing receipt does not say that no session took the message.
None reaches the sender in these cases:

- The relay no longer holds the message when its `done` comes: it was removed from the stream, it left the record at the record's limit ("What the record holds", above), or a floor dropped it after another path, such as a role takeover, acknowledged it.
- The session's client took the notice of a too-large message and its whole copy as one delivery, and answered the notice first.
- An anonymous message (`Envoy-Receipt-Project`) was taken over before its first holder answered it, since the next forward owes no receipt.
- Storing the receipt failed for a reason that can pass, and the relay had already acknowledged the message or no copy of it comes again, so the receipt counts `not_stored`.
- The receipt is refused for good, so it is not sent again and counts `refused`.

The answer stays the word `done`, which a
relay of an earlier release acknowledges as before; a relay socket older still sets neither
header, so during
a roll a frame such a socket withholds still sends its receipt, until the roll ends.

The publish route marks a role message sent under the proved Legion daemon's own session with
`Envoy-Keep-Receipts` (`daemonSendsAsItself`).
Each eligible session forward (`bus.KeptCopySession`), including a later forward from a kept lane
or takeover, owes its own receipt (`owedReceipt`).
A role message with an empty `source_session` owes a receipt on its first live forward when the
publish keeps it, uses a reserved `legion-outbox:` key, and proves a daemon for the role's project.
The holder's frame keeps its empty `source_session`.
The forward carries the proved project in `Envoy-Receipt-Project`.
An onward takeover of the anonymous frame drops that obligation, so a later forward owes no receipt.

Every forward that owes a receipt carries `Envoy-Receipt-Id`, `Envoy-Receipt-Key` and
`Envoy-Receipt-Role`. Its receipt id is `envoy.receipt.<role>.<the forward's logical id>`: the id in
clear, whether or not the stream stored the forward under a keyed `Nats-Msg-Id`.
`KeepOf` reads keep and receipt fields only on the listener's own lanes, `notifications.agent.<session>` and parser-valid `notifications.dispatch.agent.<project or _>.<session>` subjects.
It ignores those fields on every other subject.
An origin header remains authoritative only on the listener's lanes and unqualified agent subjects; Dispatch's form keeps its stored subject as the origin.
The relay also requires the receipt id to begin with `envoy.receipt.`.
When the holder's session answers `done`, the relay stores the receipt before acknowledging the
frame (`settleOwedReceipt`). The receipt is an envelope from source `envoy`
on the daemon's report subject, `notifications.legion.<project>.reports`
(`bus.LegionReportSubject`), under that logical id as its dedupe key and the corresponding storage id in `Nats-Msg-Id`, so in either storage form the stream suppresses repeat receipt copies for each message and holder within its duplicate window.
The receipt's `source_event_id` names the message and `source_dedupe_key` names the sender's key.
Its text says when Envoy kept the
message, for a frame from a kept lane, or when the stream stored it for that session, for a frame
the publish route forwarded at once, and names the session that took it and when.
The dead letter of a copy whose sender asked for receipts goes to that report subject too, with the sender's key in `source_dedupe_key`.
Other dead letters addressed to a sender stay on its agent subject without that key.
A shared listener's grant publishes every project's report subject.
An edge listener's grant publishes report subjects for the projects it serves alone (`natsgrant.Edge`).
A frame the edge stores for a shared listener's session can make that listener send a receipt to any project.
Session grants allow no report subjects (`natsgrant.Session`), and the publish route refuses them to every caller, as it does wake subjects (`bus.IsLegionReportSubject`).
A host user its sessions share can write reports and wakes.
A takeover of an unanswered frame copies it to the role's kept lane.
The relay validates the daemon's session as one subject token (`deadLetterRefusal`).
For an anonymous forward it builds that token from the proved project in `Envoy-Receipt-Project`.
The relay logs a permanent refusal at ERROR and acknowledges the frame.
After a retryable failure the relay delays redelivery so the session can answer `done` again.
The relay retries the receipt under the same id. At the frame's twentieth delivery (`relayReceiptDeliveries`), it logs the failure at WARN and acknowledges the frame.
A receipt whose message is acknowledged at the publish result, or was dropped at a floor or a removal by then, has no later delivery to retry it, so its first retryable failure counts `not_stored`.
A claim with no frame, including a claim at a drop, also gives up its first retryable failure.
`envoy_role_receipts_total{result}` counts terminal outcomes: an acknowledged publish as `stored`, a permanent refusal as `refused`, or a publish whose storage remains unconfirmed when the relay gives up as `not_stored`.
A retryable failure below delivery 20 counts nothing while the in-frame claim's message is unacknowledged and no floor or removal dropped it.
A receipt itself wakes nobody: on the agent subject of a session with no record, or one whose consumer did
not take it, it is acknowledged with no wake and no hand-off (`envoyReceipt`). A session without
consumer delivery cannot answer a relay frame, so it generates no take receipt.

A shared listener's relay sends a role frame only while the role's claim names its session: it
reads the claim before it sends the frame (`takeOverCheckedFrame`), copies a frame whose claim names
another session, or none, to the role's kept lane and acknowledges it, and gives back to the server
a frame whose claim read or copy failed, neither sent nor acknowledged, apart from a copy that may not lose
its header and does not fit with it, which it ends ("Runtime shape"). An edge's relay reads no
claim and sends every frame to its session: its grant publishes no kept lane, and nothing else
reads the frames on its session's own subject after a claim or a release through an edge listener,
which writes no takeover record, so no takeover pass copied them.
A frame it did not send would be lost. So a former holder on an edge can receive a
role message after its role moved, under the message's one event id, which its host shows once:
delivery there is at least once, never lost.

A role send never answers 504 for a forward the stream may hold. A forward the stream stored past
its fence (`roles.ForwardStoredTooLate`) is withdrawn (`withdrawLateForward`), and the send
forwards the frame past the withdrawal to the role's holder as it resolves it then, in a window of
its own, and answers that forward (`answeredLateForward`, `pastWithdrawn`), so the message reaches
the role's holder; a shared relay of the former holder sends the withdrawn frame nothing, and an
edge relay may send it to the former holder too (above). A send whose window
ends after a forward went out and was not acknowledged answers 503 with code `maybe_stored`
(`roleSend.unsettled`, `forwardMayHaveStored`), and so does one that a later pass of the same
request would refuse, since every refusal after a send's first forward goes through `roleSend.refuse`: because the
role lost its holder, its next holder does not take the delivery mode, or a later forward was
refused. A forward the send then finds withdrawn is no longer unsettled, and a send with no other
refuses as one that stored nothing. A refusal says that nothing was stored,
and a sender may send a refused message again under another key, which the stream stores beside the
first copy.
Where a later pass finds that nobody holds the role while a forward is unsettled, the send answers that 503 at once: it keeps nothing for the next holder, hands nothing to the role's daemon and raises no wake, since the session that held the role may have the message.
The sender's next request under the same key has no forward in doubt, and is delivered, kept or handed over.
504 `delivery_failed` is left for a send no forward of which could have stored the message:
each refused by the stream, answered no-responders, or ended before its publish.

On shutdown, the listener cancels every handover of a kept role lane. It waits for them within
the existing HTTP shutdown budget before draining the role lane or the main client. A wait whose
work has finished reports success even when its shutdown context has also ended. If handovers are
still running at the deadline, the listener warns and continues its bounded shutdown.

Each copy is kept for one hour from the time the stream stored it (a takeover's copy: from its `Envoy-Keep-Since`), or for the keep time its sender asked (`keep_for`, below).
A message that a proven session sends in its own name to a project's controller, with no keep time asked, is kept for 3 hours (`directControllerKeepWindow`). No walk forwards a copy whose
keep ended: the first walk that reads it drops it, whether or not any session holds the role, and
counts it on `envoy_role_kept_expired_total`, but for a copy that it cannot decode. When the listener kept that copy and its publish
named a sender session, the walk sends that session a dead letter. The publish route keeps no copy
for a publish that names none, except a role publish under the source `dispatch` that names a Dispatch post or asks for a keep
time (above), unless `ENVOY_KEEP_ROLE_WITHOUT_SOURCE_SESSION=1`, and nor does the send route for a
send Dispatch marks with its role when no session holds the role live, except one that asks for a
keep time. Dispatch answers for a copy that names a Dispatch post; for one under the source `dispatch` with only a keep time it gets a notice, which its outbox logs at ERROR and passes over. A copy kept all
the same with no sender session, and not one Dispatch answers for, such as one published straight
onto the role lane, one the compatibility setting kept, or one kept for a live holder that then did
not take it, ends telling no one.
At the end of its hour, on a delivery-mode refusal, at a terminal key conflict, or when its next copy is too large for the bus ("Runtime shape"), the walk logs an ERROR and increments `envoy_role_kept_expired_unaccounted_total`.
Only the hour-end drop also increments `envoy_role_kept_expired_total`.
The ERROR names `forward_unconfirmed` if a forward may have reached the holder.
The walk also sends a copy's sender session a dead letter for a copy inside its hour whose live holder does not take the copy's delivery mode, or whose next copy is too large for the bus.
`envoy_role_dead_letters_total` counts each.
The dead letter is a stored envelope from source `envoy` on the sender's notice lane, on its agent subject where that lane cannot take it and source checking is off, or on a Legion daemon's report subject, and it names the role, the copy's event id, its first line, why Envoy dropped it, when Envoy kept it and dropped it, and the key the sender gave the message (`keptCopyKey`: a takeover copy's names the key of the message it copied).
It tells the sender to send the message again as a new message with a new key, since a send under the same key can be answered as the first one was.
The summary of a copy from source `dispatch` is the head of a Dispatch comment's or message's body, which its author can edit or delete before the copy's hour ends, so that copy's dead letter quotes none of it: it names the post by its id and its `dispatch://` reference, read from the Dispatch event the copy's payload holds, or by the copy's event id alone where that event names no post (`internal/rolenotice`, which builds the dead letter of every kept copy).
Within either storage form, the stream holds one dead letter for each copy, however many walks send it.
A dead letter the bus refuses before it sends anything, because the deployed stream does not capture the letter's subject, as a read of its subjects made for the publish confirms (`bus.ErrSubjectNotDeployed`, from `bus.Client.PublishStoredAs`), is a publish that failed for a reason that can pass: the walk ends as a failed one with the copy's claim left, so the copy is not released, and the walk that takes the claim over once it is past `bus.KeptRoleClaimWindow` sends the dead letter again (`endKeptCopyWithPublish`).
A copy with no keep time of its own, stored more than two hours before the walk and claimed by no walk, is dropped as stale and can still get its dead letter; the drop line and the count name it stale.
A copy Dispatch's outbox kept gets no dead letter at all: whatever its age, and inside its hour when the role's live holder does not take its delivery mode, or its next copy is too large for the bus, the walk tells Dispatch with an expiry notice instead (below).
Nor does a copy of a role publish that names a Dispatch post and that the publish route kept: at the same ends, the walk stores the same expiry notice for Dispatch, naming the post.
An expired one counts under `kept_by="listener"`.
While a lane holds a copy the listener kept that still waits for the role's holder, with at least twenty minutes of its keep window left, and no live session holds the role, each sweep raises the role's wake report again, on the wake subjects of the project the role's token names ("Wake subjects" below), at most once for a role in each five-minute interval on each subject across every listener.
A copy that the next walk ends whoever holds the role wakes nobody: one that a walk claimed for its dead letter or its expiry notice and did not confirm, or one that the source check refuses (`keptCopyWakesItsRole`).
A copy claimed for a forward still waits, since nobody knows that the holder got it.
A sweep's report the bus refuses before it sends anything, while the deployed stream does not capture one of its wake subjects, as a read of its subjects made for the publish confirms (`bus.ErrSubjectNotDeployed`), is logged and not sent again by that sweep, and so is a report of which the stream did not store each copy that is due.
The next sweep raises it again while the two conditions above hold, and meets a copy already stored as a duplicate (`publishSweptRoleWake`).
`GET /v1/roles/<role>`
still answers 404 for an unheld or lapsed role: only the publish route gained the kept answer, and
the send route's for a send Dispatch marks with its role, whose role moved before it arrived to a
session that holds it live, that names a `source_session`, or that asks for a keep time
(`keep_for`), whose target may then also be a holder that is not live. A
sender that keeps a queue of its own and redelivers from it asks not to be kept or handed off (`keep: false` and `handoff: false` in
the publish body) and gets the 404. The `keep` opt-out is the
route's alone: a message published straight onto a role lane carries no `keep` field. Dispatch's
role-routed events do not cross the lane: the outbox keeps its own copies on the kept lane (below).

`internal/rolenotice` is the one renderer of the dead letter above, for the listener
(`rolenotice.ListenerDeadLetter`, through `keptRoleDeadLetter`) and for a role service
(`rolenotice.ServiceDeadLetter`, which nothing calls yet). It has no store, no clock and no network,
and imports neither caller: each hands in what only it can read, such as the key the sender gave the
message (`rolenotice.Notice.Key`). Either letter is from source `envoy` and names the message, the
role, when Envoy kept and dropped the message, and why (`rolenotice.Drop`). Its trace id is
`id.Keyed` of its event id, so one notice builds the same bytes every time.

The renderer builds the deterministic logical message id `envoy.dead-letter.<role>.<sequence>`, its keyed event id and the same dedupe key for daemon reports.
A session's kept letter replaces all three with the identity recorded in its cursor before publishing, on either the notice lane or the agent subject.
An unkept letter keeps its deterministic identity on the agent subject, so another build ending the same message stores it once.
On the notice lane each sender of an unkept letter draws its own identity.

No dead letter, of `internal/rolenotice` or of `endedOriginCopy`, gives the id of a session other than its reader and the session that its reader addressed: the session that holds or held the role can be in a private project that the reader may not see.
The log lines keep the ids.
A letter about a role points to `envoy_role_get`, which hides what its caller may not see and names only the present holder.
Where a session may have received the message, the letter says so and asks the sender to say in a repeat that it may repeat an earlier one.
That is where:

- a forward was not confirmed;

- the holder took the message and refused it (`recipient_refused`);

- the copy was taken from the subject of a session that held the role before;

- the copy was kept for a repeat of a message whose earlier kept copy was handed over or had ended.

`bus.KeptCopyFormer` reads those last two cases from validated keyed metadata or the centralized legacy parser for clear ids.
The after-mark lineage uses the shared `bus.KeptAfterSeparator`; no listener-local suffix parser decides whether the copy came from a former holder.

"A copy too large for required headers", above, has the cases of `endedOriginCopy`.

A receipt to a Legion daemon is no dead letter, and names the session that took the message.

A letter about a message a Legion daemon published under its own session with receipts asked (the listener's `daemonReports`) goes to that daemon's report subject in place of the sender's agent subject, with the sender's key in `source_dedupe_key`; the builder takes a report subject only where it is no wider than the agent subject.

The role service's letter takes the event id and the dedupe key its caller chose, and always goes to
the sender's agent subject: a daemon has its stored notice instead (below). It has two reasons,
`expired` and `recipient_refused`. The role service keeps a message for 72 hours, so its letter of an
expiry says that no read was recorded in that time and never speaks of the listener's hour. Neither
of its letters says, as the listener's do, that Envoy can answer a second send with the same key as
it answered the first.

The builder refuses no field for its length, because a letter the bus refuses would end a message in silence.
The role service's body is at most 4,096 bytes as `json.Marshal` writes it, plus the sender's escaped bytes past 128.
The body of the listener's letter stays strictly under 16 KiB.
Only a sender's name in characters that JSON escapes can take it there; the listener then sends no letter, and the message ends with the ERROR line of a refused letter.
Each field renders unchanged within its cap, measured on its escaped JSON bytes: 128 bytes for the role and source event id, 128 for `source_dedupe_key`, 64 for the delivery mode, and 192 for each id a role service chose.
The role service's key in the text has a cap of 256 escaped bytes.
Past its cap a field renders as its longest rune-whole prefix that leaves room, then `…~sha256:` and the first 32 hexadecimal digits of the SHA-256 of the whole value.
The listener's key instead keeps its first 1,024 escaped bytes without splitting a rune or adding a suffix.
The line that names the message keeps the first line's cut at 160 runes, and names a Dispatch post only while its post id, counted at each place the line copies it, and the reference's owner come to at most 160 runes and 960 escaped bytes.
Past that it names the message by its event id alone, since a cut reference would point nowhere.
The sender is never cut: a letter whose `topic` is not the subject it is stored on is a stored forward to the listener (`storedForwardDelivery`), and the edge, `envoy-client` and the handover read the session from `topic` too.

Dispatch's verified principal (`ENVOY_DISPATCH_PRINCIPAL`) and a Legion daemon's own broker token
(`daemonCaller`) may ask for a keep time of their own: `keep_for`, a Go duration of a whole number
of minutes from 1 minute to 3 hours for Dispatch and to 1 hour, Envoy's keep, for a daemon
(`bus.ParseKeepFor`, `bus.KeptRoleWindowMax`, `roleKeepWindow`), on a role publish and on a send
marked with a role (`listenerwire.PublishRequest.KeepFor`, `listenerwire.SendRequest.KeepFor`,
`parseKeepFor`). A keep time makes no publish Dispatch's own: only
a request whose identity token proves Dispatch's principal carries source `dispatch` with it
(`publisherSourceRefusal`).
The route answers `403` naming `keep_for` to every other caller that carries it, with the reason
Dispatch's principal refused it; then `400` naming `keep_for` to a publish whose topic is not a
role's and to a send with no `role`; then `403` naming `keep_for` to a daemon's request for a role
of another project; then `400` naming `keep_for` and both bounds to a value that does not parse,
is not a whole number of minutes, or is below 1 minute or past the caller's bound. A daemon's send
with `keep_for` and no `role` is that `400`; one whose `role` is another project's, or whose keep
time is past the hour, is refused naming `keep_for` as above, since the keep time is read first;
and one within both is refused `403` naming `role` (`refuseRoleMark`), which only Dispatch's
principal may send. A request with no `keep_for` keeps
the one hour on the role's default lane. When no live session holds the role and no Legion daemon
takes the message, the route keeps Dispatch's request though it names no `source_session` and no
Dispatch post, and answers `202` with `kept_until` at the store time plus that keep time; a
daemon's request is kept on the same terms as any publish that names its sender. A marked send with
`keep_for` whose role's claim names the target,
where this listener's session copy does not read the target live, resolves the role's holder from
the buckets' stream leaders (`resolveRoleHolderFromLeaders`): a target they read live takes the
send as any live target does, and otherwise the send has no live holder, and is kept the same
way, or refused `409` with `connected_only`.

Each keep time has a kept lane of its own: `notifications.envoy.kept.for.<minutes>.role.<role>`
(`bus.KeptRoleForSubject`), with its drain cursor on
`notifications.envoy.kept.for.<minutes>.cursor.<role>` (`bus.KeptRoleForCursorSubject`). Every
copy of one lane has one keep time, so the order the stream stored the lane in is the order its
copies end in, a walk with no holder stops at the first copy inside its keep, and no copy whose keep
ended waits behind a longer one. The default lane (`bus.KeptRoleSubject`) is the role with no keep
time, and keeps each copy with none, a session's, an outbox copy and a `dispatch_post` copy, with
its hour, walk, cursor, claims and stale rule. The stream carries the keep-time lanes too
(`notifications.envoy.kept.>`), no session consumer's filter takes them, the listener's durable acknowledges them undelivered, and a listener of an earlier build
walks and ends only the default lanes.
Within either storage form, one send has one copy across all of a role's lanes: a copy on a keep-time lane takes the logical message id the same send's copy on the default lane would take (`bus.KeptMsgID`).
Keyed storage derives its id from the operation kind and that logical id alone, with no actual subject input.
The stream's duplicate window holds across subjects, and the read at the sequence a duplicate names (`bus.Client.KeptCopyAt`, which names no subject) takes the message on whichever of the role's lanes holds it.
It refuses a message on any other subject as no copy of the role, and answers `nats.ErrMsgNotFound` only where the stream holds nothing at that sequence.
A duplicate that names no sequence is an error for every writer of a kept copy (`bus.ErrDuplicateWithoutSequence`), since it does not show that the stream holds the copy.
A repeat whose copy is still kept names that copy's `kept_until` whatever keep time it asks.
A repeat whose copy ended stores a new copy under the `:after:<seq>` rule on the lane of the keep time it asks.
The copy carries the keep time and the send's own dedupe key (`publish.<idempotency_key>` for a publish, the send's key for a send) in the NATS headers `Envoy-Keep-For` and `Envoy-Keep-Key` (`bus.KeptKeepForHeader`, `bus.KeptKeepKeyHeader`, read into `bus.StoredMessage.Keep` by `bus.KeepOf`), which only the listener writes, and only after it proved Dispatch's principal, so every reader of the copy measures it by its own keep (`bus.KeptCopyWindow`).
A keyed takeover or withdrawal omits `Envoy-Keep-Key` when its explicit original-key metadata carries the same value as NATS writes it; metadata retains the original key's bytes.
Stored-envelope conversion recovers the omitted key only after validating the physical id, trusted kept lane, envelope, stored sequence and copy coordinates; header-only `KeepOf` does not recover it.
A distinct keep key and every clear-mode header remain present.
A holder's claim drains each of the role's lanes, the default lane and each keep-time lane the stream's subject list names for the role (`keptRoleLanes`; when the stream does not give that list - no answer within `roleKeepDrainWindow` (a lookup lost with its connection is sent again within that window) or a stream error - a claim's handover drains only the default lane, and a sweep's handover the lanes on which the sweep found copies left, and the default lane), under the role's guard, each past its own cursor under its own claims, in turns (`handOverKeptLanes`).
Each pass of a lane runs in turn, and a lane whose next pass must wait - a read or a walk that failed, or the default lane under another walk's claim, each on the lane's own widening pauses (`roleKeepDrainBackoff`), which outlast that claim - waits while the role's other lanes are walked, so no lane holds another back.
A walk reads its lane's head again and starts after the cursor.
It takes the next copy that the listener's walk found on the lane (`nextKeptCopyOn`), while the leader that the walk read from still leads and the stream still holds that copy and the message the walk runs to, each with its stored time, and searches for it, or waits for a walk that does, where there is none (below).
A walked copy of the lane that the server cannot read fails the pass, and the loop walks its stretch again, so the next pass knows whether the server cannot read that copy alone or a whole part of the stream (below).
A walk's end that it cannot read costs only the walk: the drain searches, since every role's drain rests on that one message.
A copy that waits for a live holder, and a keep-time lane another walk holds a claim on, end that lane's part, the second left to that walk and the sweep.
Copies of one lane reach the holder in stream order, and two lanes carry no order between them.
The sweep reads the default lanes and the keep-time lanes with one filter from its one position, keys each lane by role and keep time, and holds that position at the lowest copy any lane still holds unfinished; a lane's copies wake their role while 20 minutes of their own keep are left.
A copy's kind is its owner's: unless it is already an outbox or a Dispatch post copy, a copy with a keep time whose source is `dispatch`, which only Dispatch's principal can send, is `bus.KeptCopyDispatchKept` (`bus.ClassifyKeptCopyFor`), and the stale rule drops none of them.
Dispatch answers for it: when its keep ends with no session taking it, on a delivery-mode refusal, at a terminal key conflict, or when its next copy is too large for the bus, the walk stores the expiry notice below, whatever the copy's age.
The notice carries the validated `StoredMessage.Keep.Key` as its dedupe key and `keep_for`, the keep time it was kept for, which is how a reader of the notice tells its kind (`bus.KeptCopyExpiry.CopyKind`); the expired count names it `kept_by="dispatch_keep_for"`.
A Legion daemon's copy with a keep time names the daemon's session as its sender, so it is a copy owed a dead letter, which goes to the daemon's report subject, `notifications.legion.<project>.reports` (`daemonReports`), and never a notice on Dispatch's expiry lane.
A publish that names a Dispatch post and asks for a keep time stays a copy of that post, kept for that time on that time's lane.

nats-server answers a search by subject with the stream locked, and every publish waits for it. So no
read of a lane's next copy searches by its subject. A copy that a sweep's walk saw is read at its own
sequence. Every other goes through `bus.Client.NextKeptMessage`, whose doc comment gives its rules and
their reasons: in a claim's, a registration's and a newly kept message's handover, in the handover
behind a keep of Dispatch's outbox, and in the outbox's read of the next expiry notice. It reads the
lane's newest message, which is the next one where the stream counts it alone on the lane. Else it reads
each message under `notifications.envoy.kept.>` in turn until one is of the lane.

The search sends one request for each kept message it crosses. A walk of the listener's passes the kept
messages of every role in order, so one walk finds the next copy of each lane. `keptWalks` holds what the
walks found: by lane, each copy that they read, and for each walk the stretch that it passed, the kept
message that it runs to and the leader that it reads from. A drain takes the first copy on its lane past
its cursor from there, at any moment of a walk (`nextKeptCopyOn`). Where none is listed, it looks for a
later copy from where the walks that join its cursor got to, while the stream holds the message that they
run to. Some walks join the cursor only through a stretch that the drain searched for itself. Such a walk
counts only while the stream also holds the message that this search rests on: after the stream lost its
newest messages, others can stand in that stretch.

After the listener's start and after each change of the stream's leader no walk stands, and each claimed
or returning role that has more than one copy left on its lane has the same stretch before it. So a drain
searches only a short stretch for itself. Where its lane's newest copy lies `keptSearchReach` messages or
more past where its search would begin, it sends no search. Else it ends its search after
`keptSearchMessages` kept messages and keeps its place. It then asks the loop of the walks for a walk
from its cursor, or waits for the walk that is already in its stretch. The lane is set aside until a walk
finds a copy of its role or ends. The role's other lanes are walked meanwhile, and the wait counts in none
of the drain's own sixty seconds. It ends with the handover's window, at ERROR, and the sweep hands over
what is left.

A send that Dispatch hands over waits behind the kept messages of its role, so it looks for the lane's
next one too. Where that one lies far, the send asks for the walk itself, whether or not another
listener's claim on the lane stands (`roleSend.readOlderKept`). That claim can be one of a listener that
stopped while it handed over the same message. It stands for `bus.KeptRoleClaimWindow`, and the send has
four seconds. With the walk's answer the send sees that the next kept message is its own, and goes on.
Only the hand-over of an older message waits for the claim: the send starts a drain once none stands
(`roleSend.behindKept`), and that drain gets the same walk.

One loop of the process makes every walk (`startKeptRoleWalks`), so a listener never has two searches of
its walks out at once. It starts before the listener serves claims and runs as long as the process, since a
listener serves claims also while it stands by for the lease. The sweep joins it for each term of the lease
(`startKeptRoleSweep`). What follows a pass belongs to the sweep: it alone hands copies over for roles that
no claim asked about, raises their wakes and moves the next pass's start. While no sweep has joined, the
loop makes a walk only for a drain that asks, for such a send of Dispatch's, or for a daemon's hand-over
that looks for a kept match far past the cursor (`roleSend.keptByAnEarlierTry`), and only reads.

A walk for the drains (`walkForClaims`) begins at the lowest cursor that a waiting drain asked from and
runs to the newest kept message. It leaves out each stretch that a walk under the same leader has passed
already. A drain that asks from further on waits for the same walk. For one that asks from further back,
the loop reads the missing stretch before it goes on. It does so between two searches of the walk under
way, the sweep's own walk too, so a drain never waits until the sweep has read its backlog. The sweep's
walk then goes on from its own place and reads each message of its stretch itself, since its next start
rests on every copy there. A walk that fails keeps what it has passed. One of the sweep's, failed or not,
takes the place of each former walk that got no further, so walks that fail again and again do not pile up.
The message that a walk runs to can leave at the end of its keep. So each later walk for the drains reads
back the ends of the former ones: a walk whose end stands rests on the new end from then on, and the
stretch of any other one is read again.

The sweep works beside the loop, one pass at a time, and the loop never waits for it. A pass waits where
`roleKeepSweepHandovers` of its handovers are under way, and one of them can take minutes, while a drain can
ask for a walk whose messages are kept for one minute. A walk for the drains leaves the pass and the
sweep's start alone. A pass that comes due while one is under way begins after it. The end of a sweep ends
its pass, and waits for each handover that its passes started. It neither ends nor waits for a walk under
way, which goes on for the drains.

A drain searches for itself, for `keptSearchMessages` kept messages at a time, in these cases:

- The stretch is shorter than `keptSearchReach`, and no walk under way is in it. The bound is about one
  second of a disk that reads 110 MiB/s, where one search passed 68,451 messages in 3.2 seconds. On a slower
  disk that search takes longer.
- The last walk failed under a leader that still leads, or two in a row could not begin. The drains go on
  from where the walk stopped, however far the next copy lies, and ask for another walk after each search.
- The leader was slow twice to say that it leads, so no walk counts for the drain (below).
- A walk has passed the lane's newest copy and did not see it. Another walk would not see it either, so the
  drain's next search goes on from its own place and not from the end of a walk (`bus.KeptSearch.Alone`).

A handover of the sweep's own waits for no walk, since it would hold its place from the roles behind it.
It leaves a lane with a long stretch to the next pass. The later read of a lane that it could not read
(`retryUnreadLanes`) holds no such place and waits for a walk as any drain does. The role's wake does not
wait for the next pass, which comes five minutes later (`roleWakeInterval`). Where the stream's leader
changed after the sweep's walk, that walk counts for no drain. A copy that it listed still wakes its role
if the stream holds it at the same place and it still waits for the role's holder
(`walkedCopyWakesItsRole`): the new leader can hold a message that the walk passed over, but none that
makes this wake wrong.

A walk asks who leads the stream at a find, at most once a second. Where another server leads, or the
same one again, what it found counts for no drain (below), so it ends there. The drains stay set aside, and
one new walk serves all of them. It starts at once where the walk before it had made a find. Where that one
had made none, it starts a second later, and so does each walk that is woken right after one, so a hub
restart with several changes of the leader starts no walk for each of them. A leader that is slow to answer
is asked again and does not count as another one: a question to the stream can wait behind a search.

Each of these searches is one `bus.Client.NextKeptOfAnyRole`. Each listener, a host's too, sends one at a
time (`bus.WithKeptSearchesInTurn`), and a publish waits behind one of them, not behind several. That does
not make one search shorter: a publish still waits for the longest one. A drain waits for the search that
is out, then for those that asked before it, and never for the whole of a walk. The turn covers one request
and its answer. It is not held while a search waits for its connection. A wait for the turn ends with the
caller's context, and with the connection that the search would go out on: a drain that holds a lock then
fails at once (`bus.WithLockHeld`), and any other one waits for a connection and then for its turn again. A
search gets the client's ten seconds from the moment it has its turn. Such a search is sent once, since
nats-server runs each one that it gets. It keeps its turn until its answer or the end of those ten seconds.
It does so also where its caller has left or its connection was lost, since the server can still be at work
on it. So after a lost connection the next search can wait that long. A search that takes the server longer
can still run beside the next one.

Dispatch's outbox searches with no turns. The handovers behind the keeps of one role in a batch share five
seconds of reading (`keptHandoverBound`), and the read of the next expiry notice has two seconds
(`probeTimeout`), so a wait for each other would use that time up.

A search that comes to a storage block which the server cannot open gets no answer, wherever it would have
gone on. So the walk asks from further and further ahead until the server answers
(`bus.Client.UnreadKeptThrough`), keeps the stretch in `keptWalks` for as long as the same leader leads, and
reads on behind it. Where no kept message that can be read lies behind the stretch, it ends at the stream's last
message of any subject, and that message takes the place of the newest kept one as the walk's end
(`keptWalkEnd`). It stays the end while no more messages are kept than before and a search from behind it finds
none. Then the loop reads every kept message that it does not remember from an earlier pass, and
has the stream count those of each lane (`countUnreadKept`). A lane that lacks none has nothing in the stretch,
nor has one whose newest message can be read and lies before the first stretch, and its drain goes past it. A
lane that lacks some gets a gap in its cursor there, at most `keptGapsMax` for a
lane, those that hold nothing more left out; past that its drain stops at the block. The drains wait for the
count, and what only looks at a lane does not (`keptLook`): a send of Dispatch's, a daemon's hand-over and the
scan for wakes take what a walk has listed in the gaps and then read on behind the stretch. A daemon's
hand-over that found no copy, and passed a gap or a stretch that may hold one, is answered like one whose
lane cannot be read.

At its start a drain takes a message past the cursor's `kept` that the cursor still claims, then what a walk has
listed inside the gaps, from a gap's start on and only as far as walks that join one another read without a break
(`nextKeptCopyInGap`). Where none has, as on a listener that has walked nothing, it asks for that walk and goes on
without it. What a walk read begins at its `began`. For a lane's next message a walk of the sweep counts from the
stream's start on (`from`), since all before its `began` was done, but for a gap or a lost cursor record it counts
for what it read alone. So an ask for one of those (`keptWalkAwaited.whole`) has the loop read what lies before the
`began` of such a walk, and no other ask does.
A gap ends once such walks have read all of it and list nothing more, or once the stream's first message lies behind it. While a message of a gap waits, the
sweep's next walk begins at the gap's start (`keptSweepHold`). Each pass of the sweep asks once from each noted
stretch on. Where the server answers, the walks that went past it count no more, nor does one that still runs,
and the pass begins at the stream's start.

The write of a gap carries an identity (`end_id`). A listener whose write got no answer looks for it before its
next pass over the lane, in the first record after the one that the write expected (`keptGapNote`), and writes
the ERROR line and the count only where the gap is its own. It reads the lane first and then looks for that record,
`keptSearchMessages` messages at most in one pass, and goes on from there in the next. Nothing that this search
meets holds the lane back. Until it can read the record, the sweep takes the
lane as one with work left.

Where the cursor record of a lane lies in the stretch, a server that has let go of the block's list of subjects
answers a write as for a lane with no record. So the drain writes a record that expects none
(`goPastUnreadCursor`), once walks that have ended, and its own reads behind them, have gone from the last stretch
to the newest kept message and found no record of the lane there. A walk that still runs is waited for: the record
can lie in a block that it has yet to come to. A server that still has the list refuses that write with the old record's sequence (`bus.NamedLastSequence`), and
the drain writes again in its place, with a gap that ends with the stretch of that sequence. The gap of the new
record names no start. It says that the old record is the lane's newest one at or before a sequence, and the gap
begins behind that record's `kept`. Where the server named the old record, the drain reads that one alone.
Otherwise it waits until the walks have read every record of the lane that the stream counts
(`readFormerCursor`).

A block can go bad after the walks have passed it. A listed copy in it then has the listener walk again from
there. A lane's record is in no list of copies, so the first time that the sweep cannot read one and no stretch
is noted, its next pass begins at the stream's start (`recordUnread`). Where that walk notes no stretch either,
the record is damaged alone, and the lane waits. Where a stretch is noted already and a walk that stands had read
the record, the drain reads once from the record's number on: that notes the block in which the record lies now, and
the drain goes past it (`goPastUnreadCursor`). A record that stays unread is reported once for as long as the
same leader leads, with the gap's own line where there is a gap.

A walk is what one leader read on its own disk, and another can hold whole a message that was damaged
there (`bus.StreamLeader`). So after a drain has read a copy that the walk names, and before it takes
that copy, it asks who leads the stream, with one `STREAM.INFO` that names no subject. Where another
leader answers, or none, the copy counts as not found: the drain searches a short stretch itself, and has
the loop walk a long one under the new leader. A search asks the same before it takes a copy past a
message that it crossed, and starts again after the cursor where the leader changed under it. A stream that
was recovered can hold a message again that had left it, so a new identity of the stream counts as a new
leader, also where one server holds its only copy and gives no time for its term.

Who leads and how many messages the lane holds are questions that a short search can go without, so each
ends after one second. A search with no answer goes on from the cursor and keeps no progress, and a
change of leader inside it goes unseen. A drain with a long stretch before it asks a second time. After a
second slow answer it searches for itself, however far the next copy lies. Where that search learns the
leader's name, it still ends after `keptSearchMessages` kept messages and keeps its place, and the drain
looks at the walk's copy again. That limit holds for no search without the leader's name. Such a search
keeps no progress, so one that ended at a limit would begin at the same place again.

Where the newest message on a subject cannot be read, the newest kept message of any subject ends the
search in its place. So one damaged expiry notice holds back no older one, of any role. The outbox's read
then fails with its cursor before the damaged notice, until that notice can be read or a newer one stands.
A newest message that the stream holds and the server can no longer read back while a search runs is not
gone (`bus.Client.KeptMessageAt`), so the search fails. Its next try goes on from where it stopped if
that message reads again. Else it begins past the cursor, so one damaged message cannot stop every
later try.

A search that ends before it finds a copy keeps how far it got (`bus.KeptSearch`), and the next pass of the
same handover goes on from there, or from where a walk got to that lies further on and still stands.
`keptSearchMessages` kept messages or `roleKeepDrainWindow` end a drain's search, and two seconds end
each slice of the outbox's. The handover behind a keep goes on, slice after slice, for as long as each
crosses a message: a lane whose last ended copy is days old can have thousands of other roles'
messages before the copy just kept. It reads the role's holder and the lane's cursor again before each
slice, since the role can change hands meanwhile. The holder's later events wait behind it, so it ends
at `keptHandoverBound`, 5 seconds, and the listener's sweep hands the copy over. The search for an
expiry notice goes on in the outbox's next pass.

All handovers of one role in a batch share those 5 seconds, and each role has them for itself, so one
role's slow reads leave no other role's copy behind.
Only reads count: the wait for a forward's acknowledgement does not.
The first keep that finds its role's time used up is logged at WARN, once for each role of a batch,
since the reads that took the time may all have succeeded.
The expiry pass starts the keeps of one role side by side, so the record of what a batch handed to a
holder never moves back to a copy before the one it names.

An event counts as sent once its copy is on the kept lane.
So a later event of the same issue, forwarded straight to the role's holder, can pass a copy that the
batch left there:
- where the role's own reads failed or used up their time, until the listener's sweep hands the copy over;
- where a session claimed the role only after the batch had looked for a holder, until the drain that the
  claim starts has reached the copy.

A publisher that takes over between the two events holds the later one back no more than the one before it.

A stored-message read whose request goes unanswered is sent again while its caller waits, since a
server that lost its leader never answers. The first answer to any of its requests ends it, one that
came while a later request failed included. The server can take seconds over a search, by subject or to
the next kept message, and it runs each request it gets. So a search is first sent again after five
seconds, one that takes its turn never, and every other read after one.

Each forward and keep the listener stores also names, in `Envoy-Origin-Subject` (`native.HeaderOriginSubject`,
`bus.Keep.Origin`), the subject the message was first published on: the role subject the role lane read it on, the
topic a route's request named, the subject Dispatch sent it to the role service on for a message of Dispatch's
that the role service hands over (`roleSend.origin`), and, for a copy of a stored copy (the kept walk's forward, a takeover's copy, a
successor's hand-over), the origin that copy carries, or the subject it is stored on where it carries none. A
direct send's own store carries no such header, since it lies on that subject. Each store writes the header in a header map of its own
(`bus.ForwardKeep`), so it carries the listener's one value and never one the message brought, and no route
takes it from a caller. `bus.KeepOf` reads it back, whatever well-formed subject with no wildcard it names, only
on the three-token agent subject and the listener's own lanes, and takes the stored subject everywhere else.
Keep and receipt fields are also authoritative on a parser-valid Dispatch form for a session, but not on the other per-session forms, malformed forms or project-qualified agent subjects.
Source text grants no header authority.
A role message on a subject that holds a literal `*` or `>`, or is malformed, is copied by no path (`endsUnlessConcrete`): nats-server takes
a publish on a literal wildcard from a client that asks for no strict checks, no reader takes such an origin, and the copy would then
lose the project that the subject names. The role lane, the durable path and a relay that would copy the message to
its role's kept lane each end it, with one WARN line and the `skipped` count, and no dead letter. A session whose
relay hands it the message itself still gets it, judged by the subject it is stored on.
A message on a program's topic (`notifications.team.program.`) is judged as one on any team subject: the door
(`copyrules.ReadStoredFrame`) refuses it as `forged_topic` if its envelope names another topic or carries a `role`,
since routing by either could send it to another program or a role.
The subject-only acknowledgment path (`durableNeedsDelivery`) does not inspect the envelope and counts no refusal; with no follower it acknowledges the message without decoding it.
A hand-over writes one INFO line for each copy under a publisher's source, the listener's own `envoy` among them,
that was first published on an agent subject (`handOverDirectFrame`); a copy handed over again writes it again.

Each frame the listener stores for a holder of a send with a keep time carries both headers: the
walk's forward of a kept copy, the publish route's live forward, and the store of a live marked
send. The envelope does not change, so a released plugin reads the frame as it reads any.
A takeover's copy of such a frame (`keepTakenRoleFrame`) preserves its keep duration and key and goes on that keep time's lane,
from each of its callers: the takeover pass, the session relay and the settlement of a late forward.
Clear copies retain both headers; a keyed copy can recover a redundant omitted keep key from its validated original-key metadata.
After any number of takeovers, the expiry notice still names the send's own key.
The copy's logical id and validated kept-copy metadata name the key of the frame one takeover copied.
A second forward of a late frame, by `forwardKeptCopy` or by the publish route's
retry past a withdrawal, keeps the stored frame's headers except `Envoy-Keep-Since`. It names the origin of
the send or the kept copy that met the frame, or, where the frame lay on a per-session form or names one
as its own origin, that form, which alone can name the event's project (`keepPastWithdrawn`). The takeover pass reads back 3 hours
before the larger of its record's claim time and holder-seen time, copies a frame with a keep time
stored within that keep time before it and a frame with none stored within 1 hour before it; each
cutoff counts from the record, never from the time a pass runs. A listener of an earlier build
copies a frame in a takeover without its headers, so a copy of a Dispatch send with no post and no
source session would end at 1 hour and tell nobody: Dispatch sends `keep_for` only once every
shared listener runs a build with them. The headers have the trust of the listener's own lanes:
an edge listener's grant holds no kept lane but writes every agent subject, so it can store a frame
with them, which a shared listener's takeover then keeps up to 3 hours and reports to Dispatch
under that frame's key; that host can already write any message to any session.

A role publish may also set `connected_only: true`, as a send may: when no live session takes it,
it is refused `409` in the send route's body shape, naming the role as one with no live holder
(`roleSend.noHolder`), with nothing handed off, nothing kept and no wake raised, or answered `503`
with code `maybe_stored` when an earlier forward of the same request may be stored, and on a topic
that is not a role's it is refused `400` naming the field.

A released Legion role gets the copies kept for it when it comes back. The release ends the
role's process. A pi-envoy stop that finishes gives back each role claim the process holds, and
then deletes the session's record (`releaseRoleClaims`, `packages/pi-envoy/extensions/envoy.ts`).
Once the claims are given back the role has no claim, so a message to it is kept as `unclaimed`
at once. A stop that gives back nothing leaves the claim standing. claude-envoy's stop gives back
nothing and only deletes the record, an older pi-envoy's stop gives back nothing, and so may a
pi-envoy stop whose request to give the claims back is not answered within its share of the stop
(250 ms), since the stop goes on without the answer. Such a stop still deletes the
record when its DELETE reaches the listener, and the holder then reads `gone`. A message to the
role is then kept as `holder_lapsed`, and as `unclaimed` once the role claim reaper releases the
claim, at its first pass after the claim's last renewal is older than the live window
(`internal/store/reaper.go`). When such a stop deletes nothing either, the record stays. The
holder then reads live for the live window after its last heartbeat, and a message to the role
is forwarded to its agent subject, not kept. Past the live window the holder reads
`unresponsive`, and a message to the role is kept as `holder_lapsed`. The record reads `gone` at
the gone horizon in a bucket `envoy-infra buckets` creates, or at its 5-minute age in a bucket an older
build created, about when the live window ends. The role claim reaper releases the claim at its
first pass after that, and a message to the role is kept as `unclaimed` from then. Each keep
raises the role's wake report. While the answering record of the role's project says it answers,
the listener hands a message to the role whose newest session in the Legion agent registry is
gone (no record, or one past the gone horizon) to `notifications.legion.<project>.agents.<session>`,
under the rules of `handOffToLegion`. It does so in place of the keep, the `404` and its
exception, and the wake report. When the role comes back, its session registers again or claims
the role, and either one hands it each copy kept for the role whose hour has not ended, as
an Envoy card that carries `kept_at` (a registration that makes the session live again starts
that handover, in `subscribeHandler`). The card can arrive before the task the daemon gives the
woken role (`WakeTask`, `packages/daemon/internal/workflow/wake.go`). `envoy_inbox` lists it, but
the inbox is the memory of the running process, so in a new pod it starts empty and holds only
what that process received.
To check one message, read the session's transcript for the card with that event id and `kept_at`.
The listener's log holds the forward of that event id, `listener role forwarded` with `kept_at`, or
the drop line `listener dropped a kept role message older than the keep window`. The sender's
session holds the dead letter that names that event id, when the publish named that session.

A role that a session claims straight from another gets the role messages its previous holder did
not read.
So does a role claimed after its holder gave it up, after a registration of that holder released it, or after the reaper took it, since each of these writes the same takeover record before it frees the role (`recordFreedRoles`).
Where the record does not store, a registration and a release answer `503` with `Retry-After: 1`, the reaper leaves the claim to its next pass, and the role stays with its holder.
A role whose name is so long that no record of it can store is freed without one.
The reaper writes no record for a holder that left no message of the role unread, and writes one where it cannot learn that.
Neither an edge listener nor a host's listener (`ENVOY_LISTENER_ROLE=host`) writes a takeover record, and an edge's relay copies nothing to the role.
So the new holder of a role that one of them freed gets a message stored on the former holder's own subject in two cases alone: the former holder's relay runs at a shared listener and reads it, or the new holder's claim at a shared listener names the former holder as the session that it replaces.
Until the former holder answers, that relay reads no further than the messages that its pull has asked for by then ("Runtime shape", above).
A holder stays live for five minutes after its last registration, and every role route judges it by
that age alone, so a message sent to the role while the holder had crashed inside that window is
stored on the holder's own subject (`notifications.agent.<holder>`), where only that session
reads it. Before each try of a claim's write, when the claim record that try read names another
session, the claim route publishes a takeover record on a lane of the listener's own,
`notifications.envoy.takeover.<role>.<previous holder>.<attempt>`, with the claim's time. The
stream carries that lane, no session consumer's filter takes it, the listener's durable acknowledges its records undelivered and no session may register it, as the
resume lane. Every claim writes with the revision of the claim record it read, the delete marker of
the release that ended the last claim included and never through a create, and an outright
claim reads again and writes again on a conflict until its request's budget ends, then answers
`503` with `Retry-After: 1` and writes nothing, so the record names the holder the claim really
replaced. A try whose record did not store - a full stream, a write nothing answered within a
second, a leader election - writes no claim either and answers `503` with `Retry-After: 1`, so a
claim that lands always has its record; the role stays with the holder the claim read, and the
Legion claim boot claims again after a wait that starts at one second and doubles up to thirty. A
pass of a record reads the role's claim, except when an expired ordinary record has no messages
left at or after its saved sequence. While the claim names the record's previous holder
(the claim did not land yet or at all, or the role went back to it),
the pass copies nothing, since that holder receives its role messages from its own consumer and a
copy would come back to the subject it was taken from as a new frame. The first such pass of a
record that had moved sets it back to reading that holder's floor anew, so the messages the holder
reads while it holds the role are not copied when it loses the role again. Otherwise the pass reads
the previous holder's own subjects (`bus.SessionOwnSubjects`: its agent subject, that subject's
project forms and its four per-session forms), in stream order,
from the acknowledgement floor of its session consumer on (or the floor the listener recorded when
it deleted that consumer, or, with neither, from three hours before the claim, on the sweep's next
pass), and copies each role message of that role stored after the claim, or before it within the
message's own keep time (`Envoy-Keep-For`) or, with none, within an hour, to the role's kept lane
for that keep time, with both keep headers. A record that found its previous holder holding the
role again writes when it did, and counts each cutoff from then instead, since the holder read its
messages until then; no cutoff counts from the time a pass runs. A pass writes the record when it
changed it (a new sequence, a missed floor, the
record finished) and otherwise only once its last write is fifteen minutes old, and only over the
body it read (a pass that comes late writes nothing over a newer body or over the record's
removal), so a record nothing
moves costs four writes an hour however many listeners sweep it, and never ages out while a pass
needs it. A role message is one whose topic is the role's, or whose `role` field names it. A pass,
the relay, the kept lane's walk and an edge listener's frame rule tell it by one read
(`roleframe.Read`): past a leading UTF-8 byte order mark, the message's top-level fields are split
by their brackets and strings, at any depth,
as the plugins' `JSON.parse` splits them, and only its `topic` and `role` fields are read, each by
its exact key, the last of a repeated key winning. The plugins read `topic` the same way; they
never read `role` from an inbound frame, so the rule for it is the listener's own. So a later
`"TOPIC"` key, an event id written as a number, or a value nested deeper than the 10,000 levels
`encoding/json` reads does not change what it is. That read keeps the event id beside the two and
no other field, so the relay's read of a frame makes no allocation for each key the frame holds,
and its error names the `topic` or `role` field and its JSON type, or the byte the read stopped at,
and quotes nothing of the message: the walk logs it. Only for a role message to copy is the envelope then
read, field by field from every field, a field whose value its type does not take left unset, so
the message is still copied whatever the listener's wire rules or the envelope's own say of it.
An `urgency` or `source` word a newer build adds is kept in the copy, for the holder's reader to
judge, and an `issued_at`
written as `1795191371979.0` is read as that integer, while one written as a JSON string is left
out, as `encoding/json` leaves it.
An `expects_reply` word the envelope does not know is a value that field cannot hold, so the copy
leaves it out, and the holder reads the message with no `expects_reply`. A message
that is not a JSON object, or whose topic or `role` is not a string and names no role, is not
copied: it stays for the previous holder's own consumer, as a message that is no role message
does. The kept lane's walk ends a copy of that kind, which no listener copies there. The keep that
meets a copy as a duplicate and the sweep's wake scan read a kept copy the same way as the walk, so
a copy the walk forwards is held by the one and wakes its role in the other. The copy
is the envelope without the forward mark, with the message's event id and a dedupe key of its own.
The key contains 32 hex digits of the SHA-256 of the message's key and the frame's stream sequence.
For a source-`dispatch` message whose key begins `publish.`, it begins `publish.takeover.`; for any other source's `publish.` message, it begins `publish.`; otherwise it begins `agent.takeover.`.
The first form is outside the minted-key pattern so a caller's earlier minted key cannot make a host drop Dispatch's copy.
Dispatch's source still identifies its key as naming its event; the other forms are minted keys.
Readers accept both `publish.takeover.<hex>` and the earlier `publish.<hex>` form.
The copy's logical id is the kept logical id followed by `:frame:` and the frame's stream sequence.
Two copies of one frame are stored once, while each takeover can forward the message to a previous holder again.
A host that already showed the message drops its copy by the event id.
A pass reads at most
two hundred messages and writes the record again. The claim route's
handover runs passes before it walks the lane, on whichever pod of the machine served the claim and
within its handover window rather than the request, and the sweep runs passes of every record that
is not finished every five minutes, on the pod holding the machine's delivery lease alone, each
copy and record write held to its receive term and the lease's loss deadline; two pods' passes over
one record store each copy once, so a listener that stopped at any step delays a message and loses
none. After an ordinary record's one-hour window ends, a pass uses filtered stream info and,
if one of the previous holder's subjects that a pass reads holds a message, the newest stored message's sequence. If no
messages remain at or after the record's saved sequence, the pass marks it finished without
reading the claim. Otherwise it checks the claim and reads through that bound, without asking
for a message after it. The role forward fence ensures forwards that resolved the previous
holder before the claim have already stored if they are eligible for copying.
A record whose former holder is a wildcard, which no claim writes, gets no pass (`bus.Client.TakeoverRecords`).
A pass reads a former holder's mail by the full name of each subject, on its agent subject, that subject's project forms and its four per-session forms, so it first needs the subjects that hold a message, each list with the stream's last sequence from the same answer (`bus.Client.StoredSubjects`).
A scheduled sweep that has an unfinished record lists the mail of all sessions once for all its passes, with five `STREAM.INFO` requests: one for the project forms of all agent subjects (`notifications.agent.*.*`) and one for the lane of each of the four per-session forms (`listAllMail`).
A record's last pass, a pass that a claim starts and a pass of a sweep whose list failed list the mail of the one former holder, with five `STREAM.INFO` requests too: one for the project forms of its agent subject and one for each of its four per-session forms (`listSessionMail`).
nats-server reads the stream's last sequence before it lists the subjects, so a subject that the list leaves out held nothing at or below that sequence, and a scan that finds a message past it lists the former holder's mail again, and reads each empty subject again, before it returns the message.
A list that fails, that the stream's leader did not answer, or that holds fewer subjects than the server counts, is no list: the sweep logs its own at WARN, and a pass whose own list fails ends with that error and leaves its record unfinished.
The list leaves out the agent subject without a project: every pass reads that one by one stored-message read past the record's saved sequence.
When a pass that is not a record's last reaches the end without an error and its record is written, the record saves how far the pass searched, so the next pass does not make nats-server search the same stretch of the log again.
That place is the stream's first message stored from 10 minutes before the end of the pass's list on (`bus.Client.FirstSequenceSince`), by the time that the server gave that end, and it is never past the list's end or before the place that the pass reached.
What a list or a read can miss is younger: the newest messages that a stream loses with a restore or a crash, and those that a former leader does not hold.
The 10 minutes also cover the difference between two servers' clocks.
A pass that finds no such message, or that stopped at its limit of messages, saves the place that it reached.
So does a pass whose search for that message fails, and it logs that at WARN.
The search has a time limit of 10 seconds (`takeoverPlaceWindow`): the bus sends an unanswered search again after 5 seconds, so the second request gets as long as the first had.
A connection that is stuck while it sends can hold the pass for longer.
A pass that failed saves the place that it reached too, but not one with proof that the stream went back (below).
A pass that was set back, or that found no message to start at, saves none.
The scan reads each subject by one `next_by_subj` request from the replay position, and keeps each answer until it returns it, so the messages keep their stream order.
A refresh that fails returns no message.
The pass then ends, at its place where it has no proof that the stream went back (below), and the next pass starts a new scan, so it skips no earlier mail.
Where a pass has proof that the stream went back (`bus.ErrStreamWentBack`), because it lost its newest messages or a former leader answered, the pass fails and writes nothing: mail can stand anywhere behind what the pass has read, so its record keeps the place that it had.
The one record still written is that of a pending hand-over: where its check for unread mail (`handoverPending`) fails so, the record is written with no place, which passes over nothing, and the ERROR line and the count of the pending hand-over can come only with a later sweep, where the hand-over is still pending then.
One proof is an answer from a stream that ends before a message that the pass knows of (`bus.WithStreamReach`).
The answer is a list, a subject's end or a "no message found", and the pass knows of:

- its own record, which the check for unread mail of a pending hand-over knows too;
- the end that an earlier request of the same list answered;
- the end of its first list;
- each message that its scan holds;
- in a record's last pass, the former holder's newest message, which a pass that is to copy reads before it lists.

The sweep's list is held to no record, so a former leader's short answer to it is no proof.
A pending hand-over whose check takes such a list can find no mail: its ERROR line and its count then come one sweep later.
A second list is held to the scan's messages, and not to the first list's end.
Where the leader lists that newest message and cannot read it, a hand-over's last pass goes on without its place: the scan stops at the message by itself, so mail before it on its subject is copied, and the record does not end while the message stays unreadable.
The other is a message at a place inside the list that was stored after the list's end, on any of the subjects: the scan lists once more, and fails where the new list's end is no older than the message.
Where that end is older too, the stream is whole and a change of leader set its clock back, so the pass goes on.
Where the clock catches up between the two lists, the pass fails on a whole stream, and passes of more than one sweep can fail so until the clock has caught up with the messages stored before it went back.
A role message whose keep time ends before a pass goes through is not delivered from there, as after any other failed pass.
What a failed pass copied is stored once, since the next pass sends it with the same message id.
Eight ways to pass over mail are left, each with a loss or a former leader's answer in the middle of a pass:
a loss between a pass's last read and the write of its record;
a held message that the stream lost and has grown past again, with no younger message to tell of it;
a second list that ends before the first one and is older than the younger message, which looks like a clock that went back;
a loss between two requests of one list, where the stream has grown past its earlier end again by the second, so that the list looks whole;
a loss just before a message that the scan reads after its second list, since the pass takes that message without a look at its time, and mail can stand before it, below a held message that is gone or on a subject that the second list leaves out;
a former leader that answers the search and the end of a subject while the leader answers the stream's info between them;
one answer of a former leader to the read of the former holder's newest message, which can end a takeover's record early;
and two answers of a former leader about one subject in a hand-over's last pass, that the subject has no newest message and then a list that leaves it out, from a stream that reaches the record, which end the record with that subject's message unread.
With no loss at all, on a whole stream too, a record's last pass can leave a message that is stored for the former session while the pass runs.
A takeover's last pass copies up to the newest message that it read at its start (`lastTakenSequence`), and a hand-over's copies until it finds no more.
Each then ends the record, and no later pass reads for it.
A read that finds nothing then reads the subject's end (`bus.Client.NextStoredMessage`), and a failed read of the end never means empty.
Every read of a former holder's subject names its session to the bus (`bus.WithStoredReadOwner`), so a message the leader lists and cannot read holds the pass and is logged at ERROR under that session.
A pass with no saved sequence and no floor starts at the lowest message it finds, and never past the end that the stream had before the first of those reads (`takenSubjectScan.start`).
No pass runs a finished record again or writes over it. Each listener reads it again only when
the age limit removes an older message from its subject. The record ages out with the stream.
The sweep does not read the kept lane for a role absent from its walk unless a takeover pass
may have written a copy there. A copy stored after the walk's bound remains for the next sweep
if no handover reaches it first. The claim route still drains the kept lane after its passes.
A host's listener, whose NATS user holds none of the session consumers' calls, runs no pass and
reads no record. Its grant probe uses a bounded consumer list, and it retries a refusal after ten
minutes. The listener beside Dispatch, whose configuration says that its user holds none of them
(`ENVOY_NO_SESSION_CONSUMER_GRANT`), runs no pass, reads no record and sends no probe. A role
release, a reaper's delete of its claim, or a claim no read answers leaves its records where they
are.

A successful registration, answered consumer cleanup or grant probe caches a positive answer for
ten minutes and clears the prior refusal episode. A cleanup that makes no consumer request leaves
both the positive answer's original expiry and the refusal episode unchanged; cleanup still
succeeds when no consumer name or current selection exists.

An edge listener's frame rule (`edgeFrameVerdict`, `cmd/listener/edge_frames.go`) tells a role
message by the same read, inside a rule of its own. Before it reads the role, it withholds a frame
that names `topic` or `role` under more than one key or under a key that differs from the name
only in case (`ambiguous_key`), so a later `"TOPIC"` or `"ROLE"` key withholds the frame there
rather than leaving its role as it is, a frame with a top-level `__proto__` key, and a Dispatch
frame whose payload is no event of a project the token lists, unless it is a person's message to
the session in its own conversation or a post to the session that a later Dispatch build writes as a
comment with no issue and no document (`visible.Copy.DirectTo` tells both), on its own
agent subject or its own Dispatch form. It then
judges a role message by its role only when its topic is a role lane, an agent subject in the old
form or in the new form under one of the token's projects (`edgeRules.role`), or the agent subject
of no project of the session whose own per-session form the copy was first read on
(`copyScope.topicIsFormersOwn`); a role-marked frame with any other topic, or none, it judges by its
topic, as a frame with no role mark. So the role's next holder gets a copy that the former holder got
on its own form.

An edge listener ends a frame by this rule only where its copy of the session entries is new enough
to judge it (`storedEntries`, `cmd/listener/stored_entries.go`); the package's `ARCHITECTURE.md` says
why. It gives every other such frame back, and neither logs nor counts it as withheld. When it meets
one, it reads the identity and the last sequence of `ENVOY_NOTIFICATIONS`, and then waits up to 1 s
until its copy has caught up with the leader of `envoy_sessions`. It makes one such read at a time and
at most one a second, for all its sessions together, and none while it withholds nothing. When a read
fails or the copy does not catch up, it logs `listener could not read how far its copy of the session
entries reaches` once, and once more when a read answers again. Until then it ends no frame that it
would withhold, so such frames stay in their sessions' relay windows of 16.

An ordinary listener follows the same rule where it withholds a frame of a private project
(`sessionRelays.withholds`). Until a read places such frames, they stay in their session's
consumer, which holds up to 1,024 messages that wait for an answer.

An edge listener's relay socket follows the same rule, with the session's entry beside the token that
opened it (`relaySocket.byStoredEntry`). Where the entry permits a frame that the token does not, the
socket answers `nak` and closes with 4401 `credential_expired`, and the client opens another socket at
once with a fresh token. It closes only where the entry's projects have changed since it opened, or
where the listener could not read the entry when it opened.
Otherwise the fresh token would lack the project too, so the frame waits until the session's next
registration has narrowed the entry.

A session that replaces another of its own principal (below) gets the replaced session's unread
messages, whether or not the replaced session's claim of the role still stands. The role claim
reaper frees a dead holder's claim, so the claim of the session that replaces it often reads no
holder and writes no takeover record, and the reaper's own record covers the role's messages alone; the claimant names the session it replaces instead, in
`previous_session_id`, on a soft claim or an outright one (a Legion session names the session its
claim abandoned, which the daemon's registration answers as `replaces`). Once such a claim lands,
the claim route writes a handover record, a takeover record whose attempt token is
`handover-<claimant>` (`bus.HandoverSubject`): one subject for a claimant and the session it
names, so a claim made again at each registration costs no second record, and a write that finds
the record is no error.
The write runs the guard of a write that expects its subject empty (`bus.CreateIfAbsent`): a
subject the stream's leader lists but whose last message it cannot read stores no record and adds
one to `envoy_unreadable_subject_total{stream="ENVOY_NOTIFICATIONS",writer="handover_record"}`, a
series the listener's client exports at 0 from its start.
A record that did not store, and a rule the listener could not read (below), answer the claim
`503` with `Retry-After: 1` and the code `handover_unrecorded` (`listenerwire.CodeHandoverUnrecorded`):
the claim stands, and the client's next claim judges and writes the record. That answer carries no
`holder_epoch`, so it names the role and no session (`handoverRefusalText`); the listener's log line
names both sessions and the failure. A `previous_session_id`
no session consumer can be named for (one holding `.`, `*`, `>`, `/`, `\` or whitespace) is
answered `400` before anything is written. A handover record's passes are a takeover record's,
run where those run - the claim route's on the pod that served the claim, the sweep's on the pod
holding the machine's delivery lease alone, each copy and record write held to its receive term -
with five differences.

First, while the replaced session is `live` they copy nothing and set the record back as a pass
that finds the previous holder holding the role does: a session that answers reads its own
messages, and a person's direct messages go to no other session while that person's session
answers. A handover record's life runs from the last pass that found the replaced session live, or
holding the role, where that is later than the claim, and such a pass never finishes it: a session
that stays live past the record's life and then stops is handed over then.

Second, they copy nothing either, and set the record back the same way without moving its life,
while the two sessions' last registrations do not name one principal: a session that registered
as another principal since the claim, or while the pass runs, is handed nothing more. So do they
while the known-session bucket holds no record of the replaced session (`passPending`), and such a
pass tells the claimant and pages while mail waits, as the rule below says. The two
rules are one gate (`handoverFence`), judged before the pass and again as the last step before
each copy: the session's state from the listener's cache and, where that does not read it live,
from the session bucket's leader (`sessionLiveNow`), and both registrations from the known-session
bucket's leader (`handoverStands`), each copy held to the principal the pass started under. So a
registration that lands while a pass runs, through any listener, ends it before its next copy.

Third, they copy more of the replaced session's messages: a role message of any role goes to that
role's kept lane, whose walk hands it to the role's next live holder within the hour (the
claimant, for each role it claims), and a message whose topic is the replaced session's own agent
subject, in either form - a direct message to it, or a dead letter - or that is stored on one of that
session's four per-session forms, whatever its topic, goes to the claimant's own
agent subject, with the claimant's subject as its topic, the message's event id and sender, and the
same takeover-key rule: `publish.takeover.<hex>` for a source-`dispatch` `publish.` message and a
minted key otherwise, under the logical message id
`notifications.agent.<claimant>:handover:<event id>`, so the stream keeps one copy of a message
for a session however many passes, records and hops make it, two pods' passes among them, and
two sessions that each replaced the other copy a message to and fro once. A message that names no
event id is given one on its first copy, drawn from the frame it was first read from
(`handedOverEventID`), and every later copy keeps it. A direct message has no hour: it is copied
however long before the claim it was stored, from the replaced session's floor on.

Fourth, with no floor known, a pass starts at the first message the stream holds on the replaced
session's subjects that a pass reads, not three hours (`maxRoleKeepWindow`) before the claim as a
takeover record's does, so a direct message stored earlier and never read is handed over too, along
with what the session read in the stream's retention.

Fifth, a handover record lives the stream's retention, 72 hours (`handoverRecordLife`), not the
one-hour keep window: nothing fences a direct send to a session as the role lane's fence fences a
forward, and a sender can write to the replaced session long after the claim (a person who answers
a Dispatch ask the session made, a peer that knows its id). Each message sent to the replaced
session within that time is handed over; one sent after the record finished stays on the replaced
session's own subject for the stream's retention, as every message to a session that is not live
did before handovers. While it lives, each sweep's pass of the record, on the pod holding the
lease of each machine whose listeners run passes, reads the role's claim, the replaced session's
state, both principals and the replaced session's subject, and writes the record again every 15
minutes.

Delivery is at least once, as for a takeover: a message the replaced session acknowledged out of
order above its floor reaches the claimant too. A handover record's stored body names no role and
no previous session, which its subject names, so a listener of the release before leaves it out as
a record no pass can act on, rather than run it as a takeover record and move it past direct
messages it did not copy. An edge listener writes no handover record, as it writes no takeover
record, and answers such a claim with a warning that says so.

A claim hands over only between sessions of one principal (`handoverRefusal`). The principal a
request's credential acts for names the credential's kind and scope beside the person or service
(`requestPrincipal`; `internal/ciphertoken/principal.go` spells each form): a broker token scoped
to its person, a broker token an operator's entry gave a person for a project (a worker pod's), a
broker token traded from one Dispatch sign-in, which is that sign-in's own principal and no other
sign-in's of the same person, a broker token naming no person, an identity token, and none for
the shared token or an open `/v1`. So a person's own session and an agent session acting for that
person on a project entry are two principals, and so are the sessions of two of that person's
Dispatch sign-ins.
Each registration records its credential's principal, none included,
on the session's known-session record, and marks it recorded (`session.KnownSession.Principal`,
`PrincipalRecorded`). The record's other writes, an interest change and a clean stop, keep the
principal the bucket's stream leader holds, writing over the revision they read it at, so a
listener whose copy has not applied another listener's registration yet never writes the
principal that registration replaced back over it; where the leader does not answer they write
nothing, and where it holds no record, or a delete or purge marker, they create none
(`session.KnownSessions.ReconcileTopicsWithin`, `TouchWithin`): only a registration creates a
record. An interest change sets the record's topics to the record's ∩ the interest row's, both
read from the bucket's leader, the record first, and touches no other field but the time.
A topic that a refused registration, or an edge listener's pass, took off the row and stored there again (`store.TopicRemoval.Restore`) is also given back to a record whose own projects allow it, while the row holds it and whatever entry the session has by then (`listenerDeps.allowedByRecord`, `cmd/listener/session_delivery.go`).
It keeps the sequence after which the session follows it, unless the record holds one for the topic by then, or the session has come back from the native path since, which begins the account of its topics anew (`session.RestoredTopics`).
The listener reads that sequence from the record at the bucket's leader just before it takes the topic off, because its own copy can lack what another listener has just recorded; where the leader gives no answer within 250 ms, it takes the sequence from its copy and logs that where it gives a topic back (`listenerDeps.followedBeforeRemoval`).
A removal
that took a topic off the row, or named one the row no longer holds, writes the record even where
its topics stay as they are, so a registration's write held behind it meets a new revision, and
that write, or an interest change over a record past the 10-minute refresh age, moves the record's
time where the record is inside its retention and its recorded scope covers the session's entry. A
registration whose own row write changed the row writes its record even where the bytes match the
record its admission read, and runs the same reconcile once its record lands, the record that
stands from an earlier attempt included, within its answer's budget (`answerRegistration`): a row
it cannot read from the leader, or a reconcile that does not land, answers the retryable `503`.
Where the leader holds a record whose chunks are gone, the reconcile writes the head's own fields,
its scope, principal, recorded flag, key thumbprint and proof hash included, with the topics of a
copy of the manifest's chunk generation ∩ the row's, and no topic where no such copy is held,
since a manifest's view can carry a wildcard no registration followed. The write checks the known
bucket's creation time before it writes, as an admission does.
The gap between that check and a revision-conditional write assumes the operator does not delete and recreate the bucket while an admitted writer can still finish.
Listeners create no copied bucket, but operator provisioning beside a live admitted writer is not fenced by that rule.
Before a registration changes anything of the session (its entry, its consumer, its
relay, a role claim it releases or renews), the listener reads the session's record from the
bucket's leader, and where it names another principal, recorded, writes it again with no
principal recorded over the revision the read found, keeping its topics, title, capabilities,
last_seen, key thumbprint and proof hash, whatever its age
(`session.KnownSessions.AdmitRegistration`): from then on the gate refuses every
handover to or from the session until the registration's own write records the new principal,
while, for a record inside its 30 days, a send to the session still finds the record if that
write never comes, and so does a publish's count for a session with no interest row, as for a
stopped session whose registration is refused after its admission, and the next
registration's key is judged against the key and proof hash the record kept. Three registrations
write before that admission, and none of them changes the recorded principal. One answered `503`
before its admission, because the list of private projects or, at an edge listener, the
repositories of its projects could not be read, renews what the row of `/v1/interests/unsubscribe`
says of that outage (`renewThroughOutage`, `cmd/listener/project_scope.go`). The listener first checks from the same record,
and from the session's entry where the record names no key or cannot be read, whether the caller may
register the session (`registrationAuthorityInOutage`, `cmd/listener/mail_authorization.go`), and
records no missed renewal of the session's roles for a caller that it answers `403` or where the entry
names another caller. The other two are first judged as the admission would judge them, by a read
of the record that writes nothing (`session.KnownSessions.JudgeRegistration`), and change nothing
of the session where that judgement
refuses them or the read fails. One with a broker token that leaves out a project that the
session's entry or an edge listener's own admission names narrows both to the projects the token
names (`narrowRecorded`, `cmd/listener/private_projects.go`). One refused for a topic of a private
project its token does not name narrows them too, then takes from the session what the token may
not hold (`dropRefusedStored`, `cmd/listener/private_projects.go`; the item
`registration_repair_failed` above says what). Neither takes anything from a newer registration or
role claim. Both read the entry's credential and the edge admission before the judgement
(`readRecorded`), and narrow them only while exactly those stand. A newer one that is still under
way can already be in that read, so two more signs of it count. A registration of another principal
clears the record, then stores its entry, then its own record. The cleared record keeps the earlier
key, so the judgement alone would still pass the session's former holder. The clear therefore names
the entry that stands, by the admission token (`scope.registration`), and an entry with another token
is of a later registration (`session.UnnamedRecord.Precedes`). A role claim's refresh
and a gap mark keep the token, so after a registration that failed before it stored its entry they
do not make the old entry count as newer. The listener reads the token before the clear and again
after it, since a registration that changes nothing writes the entry and leaves the record: it reads
the record after its entry, so an entry it wrote before the clear is in the second read. An entry that
the second read finds stored after the clear is of a registration admitted since, and is not named.
Where the cleared record names no entry, because there was none or because the read failed, each entry
stored since counts as newer. A listener of an earlier release that clears a record leaves the token
that stood there: none, which is judged the same way, or that of the entry under which a role claim or
a clean stop last recorded its scope. An entry that a registration wrote since then counts as newer,
although it is the one being replaced. The sign of the cleared record counts for as long as a
registration can take, by the listener's clock, since one that fails in between leaves the record
without a principal. And an edge admission says until its registration ends that the entry
may be missing (`edgeAdmissions.admitUnstored`). A role claim counts as newer only once it has
landed: it then moves the entry's `narrowed_until` on, also where it names the projects that the
entry had (`session.SessionRegistry.ClaimCredentialWithin`), records there which claim it is
(`claimed_at`), so that an earlier claim that ends later leaves its projects, and counts as the edge admission's next
turn, or, where a registration of the session is under way there, once that has ended
(`edgeAdmissions.admitClaimedMeanwhile`). One that is refused does neither. A claim through a listener of a release that
does not know `narrowed_until` does not move it on, and is then still seen where it names other
projects, but not where it names the same ones. Where a newer one is found, the refused registration
narrows nothing, releases and renews no role and removes no topic, and its answer is the same. One
that lands while a refusal releases a role keeps the role: the refusal reads the entry first and releases
no role whose project a newer entry names. It releases only a claim that
nobody wrote since the judgement read it
(`store.Registry.ReleaseUnrenewedRoleClaims`), and gives it back, with the grant and the epoch it
had, where the entry, read after the release, is a newer one that names the role's project
(`releaseJudgedRoles`, `cmd/listener/private_projects.go`). Another session gets the role only where
the newer registration lands between the first read and the release, and the other session claims the
role before it is given back. One that lands while a refusal removes a
topic keeps the topic: the refusal
stores it again where the entry, read after the removal, is a newer one that names its project, also
where another writer has changed the row since. A topic that an unsubscribe through the same listener has
named since stays out
(`keepNewerTopics`, `cmd/listener/private_projects.go`, and `store.TopicRemoval`). The refusal reads the entry once more after
it gave a role or a topic back, and takes it again where the entry no longer names the project:
another refused registration can have narrowed the entry in between, and found nothing to take.
Where the session has stopped by then, no entry refuses the role or the topic, so it stays. A registration
reads its row again after it wrote its entry and stores what is gone (`rowKeeps`, `cmd/listener/api.go`). The removal
writes no role claim (`store.Registry.RemoveTopics`): a claim that it marked as handed back would not
be renewed, and the newer registration would lose the role. A role claim writes the entry last, so
the refusal stores the lane of a role that the session holds after the removal again, whatever the
entry says. A record stored in chunks is
joined and written again with every topic it held.
If chunks are gone, principal clear preserves topics and newer-build fields only from a verified
full copy matching the head's revision, bucket epoch and generation, otherwise no topics;
the manifest's reduced or synthesized wildcard topics are never full-record evidence.
A chunked record whose checksum-valid body this build cannot decode keeps its readable manifest's
principal, key thumbprint, key holder and proof hash for key continuity, with no topic, expiry
evidence or newer-build field.
A full registration admitted over unreadable metadata can replace it only at that exact admitted
revision, with its own complete topics and fields, never the manifest's summary topics or an
unverified layout used to delete chunks.
A leader that does not answer, and a clear the
bucket refuses, answer the registration `503` with `Retry-After: 1`
(`session.ErrPrincipalUnrecorded`) with nothing of it admitted.
A listener whose known-session bucket is not open can read and write no record until its store
opens the bucket; the first attempt waits at most 2 s.
When the server refuses the grant, the store waits out the shared ten-minute backoff
(`bus.CopiedBucketNoGrantBackoff`), even across a NATS reconnect.
For a missing bucket or an unanswered open under a working grant, it retries after 1 s,
doubling the wait to at most 5 minutes.
A reconnect wakes the retry immediately if there is no active grant backoff; it moves an open
watcher at once.
When the self-health monitor finds a bucket the store last found missing, it calls `BucketPresent`
to wake the retry without waiting for its timer.
Until the bucket opens, the listener admits each registration, heartbeats included, with no
principal recorded, answers it with a warning that says so, and logs that at most once a minute;
it refuses every claim's handover.
The exception is a registration that would remove a private project from the session's entry, which
it answers `503` until the bucket opens or that entry expires.
A registration admitted while the bucket was not open writes no record even where the bucket
opened since (`session.Admission`). The
admission answers the revision it read or wrote (`session.Admission`), and the registration's
own write is a compare-and-swap at exactly that revision: a record written since - by another
registration of the session, through any listener, whose admission cleared this principal or
whose write recorded its own, or by an interest change or a stop - is left as it is, and the
registration writes nothing and is answered the same `503`, so a registration whose write is
delayed past another one's admission never puts back a principal that admission cleared. Of two
registrations of one session admitted before either writes, the one that writes first stands,
and the other registers again at once; until it does, its session entry can stand beside a
record naming the first one's principal.
A registration skips its known-record write inside the refresh age only when the full leader
record admitted by this call matches, its principal, projects and key match, the leader still
holds that revision, and no pass of the operation changed or may have changed the interest row.
That monotonic row-write fact survives lost acknowledgements, reconnects, replans and entry-write
failures; it is not reconstructed from the last pass's revisions.
Every operation attempts required maintenance within its remaining budget before selecting its
HTTP answer, including a registration whose committed record answer was lost with no retry room
left.
An already-spent request budget can prevent sending forced repair before its `503`; the operation
acquires no new budget or detached repair.
For an uncertain write or a record written since admission, matching identity protects the
standing record but proves no successful topic registration.
The admission revision must still stand at the leader after the row mutation, before the known
write, and a later read-only full leader record in that admission's bucket incarnation must name
a validated ordinary-source origin newer than that admission revision and contain the requested
topics still present in the leader row before that operation can answer `200`; otherwise it
preserves the standing record and answers `503`
with `Retry-After: 1`, without re-admission or overwrite.
A revision that only expiry-only writes moved past the admission proves nothing, since a writer
admitted at or before it can still cross that chain and replace the record's topics.
The settled permanent-refusal warning/`200` and unopened-known-store exceptions remain.
Optional proof metadata is omitted on timeout and uses the earlier of its existing timeout and
the registration's final deadline.
`RegistrationBucket` checks the bucket incarnation after the write to supply that optional proof metadata, not as a pre-write incarnation fence.
A refused private-topic registration still judges a missing row and narrows the live credential
when the known record is absent, undecodable or unopened, without creating a record.
The same typed missing-row judgment applies after an uncertain removal or failed filter repair:
its recorded delivery chooses the consumer hold, its cause is logged, the registration cache is
invalidated and the credential is narrowed, while the original `503` with `Retry-After: 1` remains.
An unknown-outcome removal attempts forced reconciliation within its remaining budget before its
`503`, including named, remove-all and administrator DELETE; a conclusively empty remove-all
replay forces no write.
If that attempted repair fails and a held registration's own attempted repair also fails, truthful
`503` responses can leave stale known topics until a successful reconciliation.
A successful removal whose required reconciliation fails instead keeps its existing 2xx answer
with WARN and can leave stale known topics until a later successful reconciliation.
What no step fences is a registration whose listener stops between the session entry's write and
the record's write: the record another registration wrote since stands beside its entry until
its client registers again.
The claim
route writes the handover record
when the claim's credential, the claimant's last registration and the replaced session's last
registration name one principal, none equal to none, each registration read from the bucket's
leader (`session.KnownSessions.Read`). Where the bucket holds no record of the replaced session at
all, and the claim's credential names the principal the claimant last registered as, the route
writes the record as pending (`handoverRefusal`, `passPending`): the claim is answered `200` with
a warning that the handover is pending, logged at INFO, and the record's passes copy nothing until
a known-session record of the replaced session names the claimant's principal, after which the
passes copy under the rules above; a record that comes back naming another principal
refuses the handover while it does (`handoverStands`). Where the private rule hides the replaced
session from the claim's caller or cannot judge it, a claim that is refused for what that session's
record says writes no handover record either, but is answered as pending, as one that names a session
with no record. Its claimant then needs the message that a pending pass sends, which no pass sends
without a record: the claim sends it, after the record where it writes one (`tellHandoverPending`), under
the same dedupe key, so the stream drops the pass's own as a repeat for as long as the record lives, but
where the replaced session runs on and moves the record's end. A message that did not store answers
the claim the `503` of a record that did not, in one text for both, and the log holds the cause.
A pending pass sends the claimant one Envoy message for each role and pair of replaced session and successor, whichever listener or pass sends it.
Its record `notifications.envoy.takeover.<role>.<previous>.notice-<successor>` (`bus.HandoverNoticeSubject`) is created by compare-and-swap before the first publish and holds its nonce, event id and minted dedupe key (`bus.Client.HandoverNoticeIdentity`).
No reader of hand-overs takes that record for one, whatever the successor is named.
Every sender reuses that identity, so the stream keeps one copy within its duplicate window.
The notice uses the no-project notice lane where the stream stores it, or, with source checking off, the claimant's agent subject otherwise (`chooseSessionNoticePath`).
It says the handover is pending, that the messages wait until both records name one principal, and when the handover record ends as that pass reads it.
It names no role, project, message count, sender, topic or summary.
Each pending pass that finds a message a pass would copy on one of the
replaced session's subjects that a pass reads, or whose check times out or returns
`bus.ErrUnreadableSubject` while the parent context remains active, logs `listener held a
handover: the replaced session has no known-session record` at ERROR and counts
`envoy_listener_handovers_pending_total` (`handoverPending`); other immediate read errors return
without that alert. The pass that ends the record tells
and pages nobody. Only a registration creates a known-session record, so a record lost before the
claim stays absent until the replaced session registers again, and no pending handover copies a
message or names a successor without a record that shows both sessions register as one principal.
A replaced session whose record names no principal a registration of this build recorded, a
listener with no known-session store, a listener whose known-session bucket is not open, and a
claim whose credential and registrations name different principals are refused. A refused claim
stands, writes no handover record, is answered `200` with a warning that no message of that
session is handed over, and is logged at INFO with the role and both sessions; the replaced
session's consumer keeps its messages for that session. A refused or pending claim that took the
role from the session it names still moves that role's own unread messages to the role's holder,
as every takeover does, since they were sent to the role, and its warning says so, but for a
replaced session that the private rule hides from the caller. What
the listener could not read is no refusal: a known-session leader that did not answer, and a
claimant whose own registration is not recorded with its principal yet, answer the
claim `503` with `Retry-After: 1`, the claim standing, and the client's next claim judges it
again. A session's own broker token proves that the claimant is itself, not that it continues the
session it names, so without this rule any session could read a stopped session's messages by
naming it, a person's among them. An agent session that names a person's session is refused by
design: its credential acts for its service, for another principal, or for that person on a
project an operator's entry names, never as the person's own token. An agent that runs on its
person's own sign-in token is that person here, since nothing the broker answers tells the two
apart. Dispatch
lets a session answer a delivery attempt of the session it replaced only where the successor read
names it, which holds both sessions to this rule and follows a chain of replacements of one
principal (`handoverSuccessors`), and, on a credential that proves the replying session (a broker
token), only where that credential's principal, in the same form, is the principal the read
names (`actsForSuccessorPrincipal`). The read names that principal only to Dispatch's own verified
identity (`ENVOY_DISPATCH_PRINCIPAL`) and to no other caller, so no session reads which person or service another session is; a listener
whose known-session bucket is not open names no successor where only that bucket holds a principal of the chain, as it hands nothing over. A listener of an earlier build reads a
known-session record with its principal unknown and writes it back without one, so a record such
a listener rewrote names no recorded principal until its session's next registration through
this build, and a claim naming that session is refused until then, whatever its credential.

The session relay, which runs in the receive term of the pod holding the lease, delivers a role
message to a session only while the role's claim names that
session. It reads the claim from the role bucket for each frame that is a role message; when the
claim names another session, or none, it copies the frame to the role's kept lane as a pass does,
with the trusted keep headers its delivery carried, on that keep time's lane,
acknowledges it only once the stream stored the copy, and logs `listener session relay copied a
role message to the role's kept lane` with the session, the role, the holder and the event id.
Where the stream already had a message under the copy's id, that line is `listener session relay
stored no copy of a role message` with the same fields. A
frame under such a claim that the listener's wire rules or the envelope's own refuse is copied the
same way, with the values the copy keeps as above, and the walk forwards it. A frame whose role
no read can tell (not a JSON object, or a topic or `role` that is not a string and names no role)
is sent to the session whose subject holds it, as a frame that is no role message is. So every
role message the relay tells is copied or delivered, apart from one whose copy may not lose its header and
does not fit with it, which the relay ends ("Runtime shape"). A claim read or a copy that
failed for any other cause gives the frame back with a delay, neither delivered nor acknowledged,
while the relays' term allows an act on the consumer; once the term is over or its loss deadline
has passed, the frame is left at the consumer, unanswered, for the next relay of the session
(`takeOverFrame`). A frame that is no
role message costs the read of its topic and role and nothing
else. A forward to a holder from the role lane, the publish route or Dispatch's outbox whose
resolution is 55 minutes old when its publish starts (`roles.ForwardFenceAge`, the keep window
less one sweep interval) resolves the holder again first, so a forward the previous holder was
chosen for is stored inside the window a takeover's passes read. The outbox judges the stream's
acknowledgement of its forward the same way: one stored later than that fence and its
acknowledgement window (`roleForwardAckTimeout`, 5 s) after the resolution is no delivery
(`roles.ForwardStoredTooLate`), and the event stays pending for the next read to resolve the
holder again. Delivery stays at least once: a
frame the previous holder was being handed at the takeover, one it acknowledged out of order above
its floor, and every role message of the hour before a takeover whose holder's floor is unknown
can reach both sessions.

Every other `notifications.` topic the route takes is published to the stream and answered `200`
once the stream stored it. The route forwards it to nobody: each session that registered the
topic reads it from its own consumer, which the listener holding that session relays, whether the
session was connected at the publish or comes back later. A topic that neither the deployed
stream nor this build captures is refused `400` by name (`bus.Client.ReachesNoSession`), once a
read of the stream's subjects made for the request agrees, since nothing would store it and no
session would ever receive it, and no retry turns that into a delivery;
`notifications.team.<name>`, the one namespace an agent names itself, is captured and stored. A
topic this build stores is never sent over core NATS: while the deployed stream does not capture
it (a hub move's quiesce, an operator's edit of the subjects), as a read of its subjects made for
the publish confirms, the bus sends nothing and refuses the publish (`bus.ErrSubjectNotDeployed`),
and the route answers the `503` that says the message was not sent, with `Retry-After: 1` (the
send route's answer for an agent subject above). The bus refuses on no list it read before the
publish asked: during a roll the newer build's start gives the stream back a subject a narrowing
took, and the publish's own read finds it. A read that cannot be made refuses nothing, and the
publish goes to JetStream. The caller may send it again later: `envoy-client` sends it once more
after a uniform random wait of 125–250 ms and then hands the caller the error, which no wait that
short outlasts. The refusal ends with the first publish whose read finds the stream capturing the
topic again.

The role lane, a core-NATS queue subscriber in each listener, carries a role topic a client
publishes straight onto NATS rather than through the route. It resolves the holder at delivery
time, from the role's claim record read from the role bucket within two seconds and never from the
listener's copy of the claims, and forwards once. A role with no live holder, unclaimed or with
a holder that is not live, is kept for the role's next live holder first, as the publish route
keeps one, and a message that was kept publishes no exception and counts as `kept`. A claim
read that did not answer keeps the message too, under the reason `claim_unread`: the lane has
no redelivery, so a kept copy is how the message waits for a read that answers. The handover
the keep starts, or else the sweep's, forwards it only to a live holder: a handover that finds
no live holder forwards nothing, so no exception is published for the copy, and it waits until
a handover finds a live holder inside its hour. Once its hour ends, the first walk that reads it
drops it with a WARN, and sends the dead letter above when the copy names a sender session. A
keep that failed leaves its branch as it was. The lane's outcome is then one of two exception
reasons:
`no_holder` when no session claims the role and its keep failed, and `delivery_failed` when the
holder is not live and its keep failed (an `unresponsive` holder among them, whose claim the
lane leaves alone), when the holder's session read failed, when a claim read failed and its
keep failed too, or when the stream did not acknowledge storing the forward. A role claimant
does not subscribe directly to its role subject.
The forward is stored on the holder's agent subject (one copy per message and holder, by its
`Nats-Msg-Id`), so a holder on consumer delivery that was away gets it from its session consumer
when it is back.

Dispatch's outbox forwards its own role-routed events to the holder itself: it resolves the
holder through the one resolution the listener's routes and its lane use (`roles.ResolveHolder`,
`internal/roles`) and sends the envelope, its role topic kept, to the holder's agent subject, or,
with `DISPATCH_SESSION_COPY_FORM=on`, to Dispatch's own form for the event's project and that
holder (`notifications.dispatch.agent.<project>.<session>`), so
Dispatch's events no longer cross `notifications.role.*`. That resolution writes nothing to the
role bucket here either. A role with no claim, and one whose holder is `gone`, is kept on that
role's kept lane for one hour for the holder that claims it next, as the listener's own copies
are, and the `gone` holder's claim is left where it is for the role claim reaper.
When an outbox copy's hour ends with no session taking it, or the role's live holder does not take its delivery mode inside that hour, the walk that drops it sends no dead letter: it stores an expiry notice on `notifications.envoy.kept.expired.<role>` instead (`bus.KeptCopyExpiry`: the event id, the role, the attempt the copy was kept for, its dedupe key, its stream sequence, when it was kept and dropped, and `forward_unconfirmed`, set when a walk claimed the copy to forward it and no walk confirmed that forward, so the copy may have reached the session that held the role).
Within either storage form, the stream stores one notice per copy under the logical message id `envoy.kept-expired.<role>.<sequence>`, counted on `envoy_role_kept_expiry_notices_total`.
Dispatch's outbox reads either end alike, since the notice names no reason: it keeps the event again, or ends it when its three tries are used up and says so in a comment.
The walk stores the same notice for a copy of a role publish that names a Dispatch post (`dispatch_post`, above) and that the publish route kept, at the same two ends.
Its source event id is `dispatch-post:<kind>:<id>`, which names the post and not an outbox event.
The walk judges the kind of each copy by `bus.ClassifyKeptCopyFor` over the envelope and the keep time read from its header.
The listener's keep and its wake scan use the same rule.
There are five kinds:
an outbox copy (source `dispatch`, no role mark, and either a key that does not begin with `publish.` and no
post in its source event id, or a key that begins `publish.takeover.` and an event's number in its source
event id, which is a takeover's copy of an event that went out under a mention's key), a copy of a Dispatch post (the same, under a `publish.` key and with
a post in its source event id), a copy Dispatch asked to keep for a time of its own (every other
copy that carries `Envoy-Keep-For` and source `dispatch`, `keep_for` above), a copy owed a dead
letter (every other copy that names a source session, a Legion daemon's copy kept for its keep
time among them), and a copy no one hears of. A copy whose key is the outbox's and whose source
event id names a post is neither of the first two. A notice of a copy kept for a time Dispatch
asked carries `keep_for`, a copy of a Dispatch post kept for such a time among them, and
`bus.KeptCopyExpiry.CopyKind` reads a notice that carries it and names no post as the third kind.
The
claim a walk writes for a notice names the end it is for, as a dead
letter's claim does: `expired` or `delivery_mode`, and `_unconfirmed` after it for a forward that
may have reached the holder, so the walk that takes the claim over stores the same notice, with
the same `forward_unconfirmed`, and a delivery mode refusal is never reported as an expired copy.
A walk whose forward of a copy fails gives its claim up so the next walk reads the copy at once,
and where it had taken over another walk's forward claim or its own forward may have been
stored, the cursor it writes names the copy as one whose forward may have reached the holder
(`forward_unconfirmed` on the drain cursor, `bus.KeptRoleCursor`), which the next walk reads as
a forward's claim, so the notice still says so.
The subject lies under the listener's own kept
lane. So only a NATS user whose grant publishes every notification topic writes it: `Listener`,
`Dispatch` and `DispatchListener` (its envoy-listener runs beside envoy-dispatch), and the legacy `ListenerHost` and
`Host` sets built on the listener's (`natsgrant/natsgrant.go`). Dispatch reads it with the
stream's stored-message read its grant holds; `ListenerHost` and `Host` also subscribe every
notification topic, so they receive it. No session's own set (`Session`, `SessionPattern`) can
read it: no session consumer's filter takes it, no session may register an interest reaching it, those sets
hold no stream read, and the publish route refuses it. A legacy host's sessions that share its
`Host` user share that user's reach. Dispatch's outbox reads the notices from the stream every
30 seconds, and after every scan, with the stored-message read it already holds
(`readKeptExpiries`). Its cursor in `outbox_kept_expiry_cursor` names the stream it counts in by
the stream's identity (`bus.StreamIDMetadataKey`), which the outbox reads at most every 30
seconds: a stream created again numbers its notices below a cursor of the one before it, so the
outbox sets such a cursor back to the new stream's start, with one Error line, and reads its
notices from the first. It passes over a notice whose role is no valid role name or is longer than
2,600 bytes, that was stored on another role's expiry subject, whose event was never routed to that
role, or that does not name that event's copy: the notice's sequence is not below its own; the stream
holds a message there on none of the role's kept lanes, one that no read can decode, or another copy
than Dispatch's copy of that event under the notice's dedupe key; or the stream holds nothing there,
and the sequence is at or past the first message that the server can read, so the stream's retention
did not remove a copy there: the
stream removes kept-lane messages oldest first by their age alone, since it discards new messages at
its byte limit and, under interest retention, the retention durable (`keep-to-max-age-g<stream
generation>`) covers `notifications.envoy.kept.>`, so no acknowledgement removes one mid-stream; and
this assumes it has no per-subject limit, which would remove older messages mid-stream. A
passed-over notice writes no row, so nothing is kept again and no comment is written.
The outbox reads the copy by its sequence alone (`bus.Client.StoredMessageAt`), so it finds a copy
on the default lane and on every keep-time lane. A search by a lane's subject from that sequence
would hold every publish back until it met the lane's next copy. nats-server 2.15.4 gives one answer
for a message it removed and for one it holds and cannot read, and a newer one can answer the second
with 500 and `err_code` 10051. Both answers are a miss, and the stream leader's state judges a miss
between the stream's first and last sequence. With `num_deleted` at 0 the message is there and
unreadable. Above 0, it is absent only if the leader lists its sequence among the removed ones
(`deleted_details`). nats-server lists all of them, however many, so the outbox asks for no list above
100,000. Then it takes a sequence below the first message that the server can read as absent, and
every other miss counts as unreadable. The stream's first message counts as unreadable too. The other
damaged messages at the start of the stream count as absent, though the server still holds them.

nats-server's removal by age passes over a message that it cannot read. That message stays the
stream's first, and every later one that leaves by age counts as removed from inside the stream. So
before the outbox refuses a notice or fails on its copy, it asks for the first message that the server
can read. Where that one lies past the copy, the outbox takes the notice: the copy left, or it is part
of a damaged start of the stream, which never leaves by age and would hold back every notice for good.
Any other unreadable copy fails the pass: its notice, and every later one behind it, waits for a next
pass that can read the copy or finds the first readable message past it. Where another server holds the
copy whole, that is the first pass after that server leads the stream.
It records each other notice in `outbox_role_copy_expiries`, keyed by the event, the role and
the attempt, which is the outbox's own next attempt for that pair (the notice's own attempt is
logged), so a repeated notice reopens the event's delivery to that role once. A notice writes no row
either where an earlier expiry of the event under the same dedupe key is settled `forwarded` or
`skipped`: the role is owed the event no more, and the notice is of a keep that the stream stored while
its answer to the outbox was lost. It then keeps the
event again under the next attempt (`bus.KeptAttemptMsgID`), or forwards it to the session that
holds the role by then (`keepExpiredCopiesAgain`); nothing else of the event is sent again. It
builds that copy from the event's own row, as the first copy was built, under the dedupe key and
the role topic of the copy that expired, so what the lane still holds of that copy decides nothing.
A comment's copy carries the keys of the comment's mentions as they stand by then, and where a
mention of the role itself was taken meanwhile, nothing is kept and the row is settled `skipped`.
While a send is still coming for a mention of the comment, nothing is kept, no attempt is counted, and
the row is looked at again after `mentionPendingDelay`: without that mention's key, its session would
see the comment twice if it claimed the role later. A first copy that is kept for a role nobody holds
waits in the same way. Neither waits for an attempt that is sent only after this copy, nor for one that
a later release sends (`decideRoleIntentCopy`).
A pass sends its copies in the order in which their notices were recorded. A copy that NATS refuses
goes once more with its payload left out ("Dispatch's stand-in", below), as a first copy does. The bus client
refuses a copy over the size limit before it sends anything, so what goes in its stead goes in its
place, before the next event (`refusedAtOnce`).
When the three-try bound (`maxRoleKeeps`) is used up, the outbox stops and writes one comment that names the event, the role, when the event was first tried, when the outbox stopped, why, and what to do (`rolesend.UndeliveredSend`).
During mixed clear and keyed writes, each stored copy's expiry can use a try, including both forms of the same keep, so an unclaimed role message can end after two hours rather than three.
So can each copy of an event that the outbox kept a second time because its first copy was near its end (`bus.KeptCopyMargin`), where both notices come after the event's record.
The sender's explanation says that the message was kept for the role until its three tries were used up.
Where any notice carries `forward_unconfirmed`, or any try may have arrived, the comment does not say that the event was not delivered: it says that Dispatch does not know (`rolesend.MayHaveArrived`).
The comment is on the event's issue, on the issue of the document the event is about, or on the project document.
Its author is a system actor, so it wakes no route and reaches no role.
The outbox stops the same way, with fewer keeps, when NATS refused the stand-in of a keep or a forward for good too, and the comment then says that Envoy refused it, while a line of the server's log has the refusal.
Where the bound is reached or no other copy carries its delivery on, every expiry of the event still owed a keep is settled, and its one comment is written, so nothing keeps it again.
A copy that cannot be kept again ends nothing while another copy of the event carries its delivery on, that is, while another expiry of it is still owed a keep or was kept, forwarded or skipped after this one was recorded; its row is settled `carried`, and nothing else is written.
An event whose project document is deleted, an event of a project alone and an event whose row is gone have nowhere to take a comment: each ends with one Error line.
Only the publisher hold's holder records a notice or claims an expiry.
Each write that may end an event's copy - a notice's record, and a record of a copy that cannot be
kept again - is one holder transaction (`inHolderTransaction`), and the comment is part of it, so
the end and its comment are stored together or not at all. It reads the hold's row first with
no lock, and locks it for share only as its last statement before the commit, rolling back when
the hold is no longer its own. So a takeover of the hold either lands before that lock and makes
the record roll back, or waits for its commit, and the new holder reads every write it made. The
API's comment writer queues the comment's statements and sends them only as it commits
(`api.Background.Undelivered`), and they can wait there for the issue's row. The lock of the
hold comes after them, so the hold's renewal never waits behind a record that is itself waiting on
an issue's lock. The pass's other writes to `outbox_role_copy_expiries` are single statements that
check the hold themselves.

Dispatch's stand-in: a message past its size bound goes out once more with its payload left out
(`model.StandInFrame`), under the same message id, dedupe key and project, and one WARN line names it.
Only the stand-in of an event's copy that the role service refused takes a new message id ("The role service repeats a refusal", below).
Each copy that Dispatch addresses to one session or keeps for a role leaves 8 KiB of the max payload
free (`native.OriginHeaderRoomBytes`), so that a later copy of it has room for the subject it was first
published on (`Envoy-Origin-Subject`). The outbox's bus client holds each send to that by the subject it
goes on (`leavesOriginRoom`, `internal/bus/payload_size.go`), as does the copy that Dispatch stores for a
session no store of the listener's holds (`bus.Client.PublishSessionCopy`). The listener's send and publish
routes hold Dispatch's messages to it, and Dispatch's client answers their 413 with the stand-in, once
(`envoy.Client.Send`, `envoy.Client.PublishToRole`): a caller that gets `envoy.ErrTooLarge` knows that the
stand-in was refused too. An event on an owner's topic is held to the max payload alone, and so is the
forward that hands over a copy the stream holds already (`bus.RequestOptions.LaterCopy`). The stand-in of
a delivery stays one that each host reads: its body stands there empty and marked cut
(`body_truncated`), and the first of its deliveries stays.
The stand-in of a comment on an issue or a document names in `left_out` the comment's own parts that are missing beside its body, its anchor and its suggestion, and the read that answers the comment whole.
A host that reads the body shows the card without `payload_omitted`, and `left_out` stays on it.
The event's actor and the post's author stand in it without their `origin` (session title, host and directory), and with what else they hold.
The frame rules read there the actor's project and the session it acts through, and a host shows on whose behalf it acted.
Each name or list that it keeps whole is held to 32 KiB (`model.StandInWholeFieldBytes`): past that a name is cut, ending in `…`, and a list is left out.
An actor or an author past that size stays, with each of its long texts cut the same way.

An event's copy for a role ends `model.RoleMaxTryAge` after its first try, whichever way Dispatch sends to roles.
That is the stream's duplicate window of 72 hours less `model.RoleSendMargin`, the longest time from a sender's check of the limit to the moment when the stream holds what it sent.
Each sender proves at compile time that its own waits fit in that margin, and the words of a comment still say 72 hours.
The outbox judges that before each send, in the batch and in the keep-again, and ends the copy in its place (`errPastRoleLimit`, `pastRoleLimit`).
A later send could show the event twice, since the stream drops a repeat for its window only.
The event's other destinations go on, and an event of the controller feed has no retry limit.
The role service's own mailbox keeps an unread copy for up to 72 hours from its first store, rather than the listener's one-hour keep.
Dispatch's retry limit is separate: it prevents another send after the copy's first try is too old, even when Envoy has not answered.
Before its first send, a batch writes in one statement when its try of each role begins (`openRoleTries`), on the role's row of `event_recipients`: as the copy's first try (`first_tried_at`) where it has none, and as its open try (`open_try_at`).
A batch that tries no role writes nothing there.
`recordBatch` closes those tries, and writes the reason of each that ended with no outcome (`roleForward.failedTry`): a publish that failed, a role service that was unavailable, or a holder that could not be read.
A send that the batch never made is no try, such as one that the hold's deadline or a lost connection kept back, and neither is a wait for a silent holder, a mention or a controller, so the event's count of attempts says nothing about it, and the record takes its first try back.
A try that is still open at a later read is one whose process stopped between its send and its record, so it counts as `maybe_stored`.
A batch that lost the publisher hold records nothing of its events, and closes only those of its tries that certainly gave the role nothing (`closeMissedRoleTries`).
A copy that the role service keeps is recorded only under the publisher hold, since a later holder passes over the notice of a kept copy whose event is still open.
Where the hold is gone by then, the event and the copy's try stay open, and the next holder sends the copy again under the same publication id.
A reason of `maybe_stored` stays whatever a later try hears, since a session that has gone may have the copy.
At `listener` only a forward leaves that reason, a kept copy's handover among them: no session reads the outbox's own keep.
The first expiry notice takes the first try and the doubt over into `outbox_role_copy_expiries`, and each keep-again leaves its reason on its own row there.
The statement that claims a row to keep its copy again opens that try (`expiryClaimQuery`), and `recordExpiredCopies` closes it.
The deletion pass keeps each row of a comment for good, and a role's row of any other event for the 72 hours that the role service keeps a copy, and a day more, after the event was published and after it was last kept again for the role (`store.DeleteUnlistedRecipients`): the role service's last word on a copy can come 72 hours after the publication, and the row also holds the newest id that a copy took.
The comment gives the first try, or the first keep where none is recorded before it, and says that the time is not known where an older build may have tried the copy (`first_try_unknown`).
Such a try can have lost its answer, which no column tells, so the comment then says that Dispatch does not know whether the copy arrived.
The commit's recipient writer sets `first_try_unknown` to false.
With recipient recording at commit off, the outbox sets it when it inserts the role's row, from the event as its batch read it: a counted attempt or any reached or refused destination means an older build may have tried.
The event's `owed_keys` is no such sign, since a record writes it for an event that its batch only read too.
It inserts that row at the event's first record for each role that the batch lists, tried or not, since its own wait for a silent holder or behind an earlier event leaves the same traces.
So a role's row says that a batch listed the role, its `first_tried_at` that a try of the copy began, and neither that it arrived.
Nothing changes that value later.

A comment or a message to a role that ends undelivered gets such a comment too, in the transaction
that ends its attempt. Three ends count: the relay's limit with no final answer
(`model.DeliveryIntent.RetryDeadline`), an expiry notice of the copy that was kept for it, and a
refusal of the role service. A refusal of the listener stays on the delivery line alone, except where an
earlier answer of the role service was lost (`rolesend.UnconfirmedCause`): the session that is refused now, or another
one, may have the post, so the comment says that Dispatch does not know. The comment gives the time of the post's first try
(`delivery_intents.first_tried_at`), or says that it was never tried or that the time is not known.
An expiry notice ends each attempt without a reply that holds the envelope of the kept copy, also one that reads `sent`.
There the role's holder was sent the post and gave the role up before it read it, and the listener moved the post to the role's kept lane.
That session can have the post, and no read was recorded, so the comment says just that, also where the notice carries `forward_unconfirmed` (`rolesend.KeptEnd`).
The relay does the same where it records the send only after the notice was read (`keptDeliveryExpired`).
At `DISPATCH_ROLE_DELIVERY=listener` the listener gives no such notice for a post that was sent to a holder, because that send names the role and not the post: the attempt stays `sent`.
Where one of its tries may have arrived (`rolesend.PossiblyDeliveredCauses`), the comment says that
Dispatch does not know, whatever the last answer was.
So the intent of a role's post
that Envoy took still holds the cause of a lost answer, whether a session has the post or Envoy keeps it,
and a first try with no
recorded outcome, which a stopped process leaves, counts as one that may have arrived.
That is asked of every attempt of the post for the role, also one that a Retry took the place of: each text that leaves it open holds `rolesend.PossiblyDeliveredWords` (`readUndeliveredPost`).
No comment is written where the post, its
mention or its document is gone, or where another attempt of it for the role is on its way or
arrived, nor about an event's copy while a later release still sends the role the comment or the
message that the event tells of. An attempt that nobody sends any more (`model.MentionAbandonedSQL`)
is not on its way, which is judged by the limit that the relay itself sends it by. One function of the API writes the comment for the relay and for the outbox
(`QueueUndelivered`), and the words are in `rolesend.UndeliveredSend`.

The comment is stored once for everybody who reads its issue or document, so it tells nothing of
another project. A role whose name holds one is not named, nor is an event about an issue of one. The
reason of any role stands only where it is Dispatch's own sentence (`rolesend.Account.Own`), since a
text of Envoy, of the listener or of a failed try can name the agent that holds the role, or another
role. Without one the comment's last sentence points to the server's log, whose line for it has the role,
the id of the event or the post, and the whole reason; for an event that sentence gives its id.
While somebody who wrote what was sent, or who
asked for an ended attempt of it, may not see a project of the role, no comment is written and the log
alone tells of it (`roleHiddenFromASender`): the comment would tell them whether anybody holds the role.

A Retry of a mention stores a key of its own, so the session can receive it even after an earlier
attempt reached that same session.
Both send paths recheck release ownership in their last database write before sending, then check the delivery's limit again.
That write also asks for an attempt that is still pending, so a post that its author deletes while the try waits for its turn does not go out.
The claim's current first-try time decides the retry window, since an unsent send may have cleared the time that an earlier read found.
For both the listener and the role sender, the send limit is the earlier of the current publisher hold and the post's retry limit, converted from the database clock to the remaining process time.
A send that never leaves clears only the first-try time it wrote, and only while its process still has the publisher hold; it then recomputes that limit.
A process that lost the hold leaves the time, since the next holder may have sent under it.
An untried post that crosses its first day keeps its 72-hour window, except a message meant only for a running session, which ends at 24 hours.
While the publisher hold remains valid, a send stopped by its earlier limit waits only its lane.
The role sender asks for that limit once the send has its place, and again right before the request leaves.
The listener client asks the relay whether that limit has passed after obtaining its identity token before every HTTP try, including a retry after an identity refusal or an `identity_unchecked` wait.
The relay judges the limit on its process clock; the client's own clock governs only its request window and retry waits.
It leaves an already-started request its answer window, since ending it at the send limit would make delivery uncertain.

At `DISPATCH_ROLE_DELIVERY=service`, comments, messages and event copies for a role go to Envoy's role service, and never to the outbox's own forwards and keeps.
Each process knows it by the setting (`RolesAtService` in the API's `Deps`), and the one that relays alone has the sender (`RoleSender`).
A message with a check tied to its resolved session is the exception.
It keeps the listener's send route; after its turn comes, the relay checks that the check still names that session before it records the first try.
The role service chooses the holder, so what Dispatch reads before a send decides nothing there, and the attempt keeps none of it.
An attempt names a session from an answer alone: the holder that the role service names, or else the holder that Dispatch had read.
The second is so after a lost answer, since that session may have the post and may reply to it, and after a refusal that ends the attempt, such as `key_taken`.
So a stop, or a turn of the setting, never leaves a session named that nobody sent to: the listener's way asks a named session and no other.
Until the answer is recorded, the role's present holder replies as the role's holder (`roleReply`), and the statement that records its first reply or report names it on the attempt (`answeredBy`).
A call that records nothing names nobody, since a session that an attempt names may answer it for good.
After a lost answer a session can have a mention that its attempt does not name in the end, since the retry can reach another holder.
The mention's intent keeps that cause in `last_error` however it ends, beside what its attempt says of the end (`lastingError`), unless the role service itself says how the post ended (`ended`).
The cause also stays in the row while a later try is on its way, since a batch can decide another copy of the comment meanwhile (`stampTry`).
A try at the role service puts that service's own cause (`rolesend.UnconfirmedCause`) in the place of one of the listener's, and a try that sent nothing puts the listener's back.
Where no earlier answer was lost, a try that is on its way has no cause in its row, and neither has one that Dispatch stopped before its record: `loadEventIntents` tells them apart, since it reads the row before the batch's own tries.
A tried row without a cause means that a send may have begun and that nothing was recorded after it, and nothing else (`rolesend.EarlierCause`).
So a try that sends nothing, since nobody holds the role or its holder lacks the mode, writes its cause together with its time (`stampTry`).
After a lost answer another copy of that comment goes under the mention's key to a session that can have the mention, which then drops the copy, and under its own key to every other session (`decideRoleIntentCopy`, `decidePostIntentCopy`, `decideUndecidedCopy`, `mayHaveReached`).
A session can have it where the attempt names it, or where it held the role at the send.
`delivery_intents.holder_at_send` says who that was, by Dispatch's own read right before the send: a session, the empty text where the read found nobody, or null where it had no answer or an older build sent.
`delivery_intents.holder_epoch_at_send` is the epoch of that session's claim, or null where the read told none.
A try whose answer was lost keeps both values through the later ones (`stampTry`).
The two columns decide copies alone: they give nobody the right to reply, and no delivery line shows them.
Where `holder_at_send` is null, any session can have the mention.
A copy takes the mention's key only once nothing of that mention can still come (`mayStillCome`), since a session that got such a copy first would drop the mention when it comes, and have the text alone.
So while the next try is pending and goes out before the copy, the copy for each session that can have the mention waits.
Where that try goes out only after the copy, because a later attempt stands in its place, the copy goes under its own key, since a wait would hold both back.
Where the role service keeps the mention, for the role's next holder, the copy goes under its own key too, and a session that has the mention after all sees the comment twice.
At `service` that also holds for an attempt that reads `sent` and has no reply: the role service can have stored the mention for a running holder, and hands it to the next one under the same key if the holder gives the role up unread.
That holds for a mention of the copy's own event alone, since an edit's copy has another text.
At `service` the copy for the session that holds the role waits while an attempt of the role is pending, whomever that attempt names, since the role service takes the next try to that session (`copyWaitsForIntentAttempt`).
While the role service keeps a mention, the session that held the role at the send gets no copy of its own while it still holds the role under the same epoch and takes the mention's mode, since the mention comes to it (`keptMentionComesTo`).
A session that took the role later gets its copy, and may see the comment twice: the holder before it can have read the kept mention, which nothing tells Dispatch.
So does a session that gave the role up and has it again, and one whose epoch Dispatch did not learn.
While a Retry is on its way, no copy goes to any session, since the session that it reaches can give the role up before the attempt names it (`retryUnderWay`).
The copy for the issue's role still goes, under its own key: that session may never be back, and kept mail has an order within one role alone.
`internal/dispatch/rolesend` holds the rules that both sides follow.
Each try of one attempt has the
same key, so the stream drops a repeat: `publish.<dedupe id>` for a post, by the id that the attempt's
intent holds, and the event's own dedupe key for an event's copy.

The role service repeats a refusal or an end for 72 hours to every send under the same id.
So what goes again after one goes under a new id of one form, `envoybus.KeptAttemptMsgID` with a number from 2 up, and keeps its dedupe key:

- **An event's copy** takes its number from one counter for the event and the role, `publication_number` on the role's row of `event_recipients`.
  A refusal that lets the copy go again raises it, and so does each keep-again, whichever way Dispatch sends to roles.
  The number is recorded before the copy goes out under it, so a crash in between sends the same id again.
  An expiry notice raises it to its own number, since a crash after a keep was stored leaves that number in the notice alone.
- **At most one new id a minute** goes out for one event and role (`newIDEvery`).
  A copy that has to wait for it holds back the later copies for its role, and a claim of the controller role does not shorten the wait.
- **An event that is too large** goes again without its payload, and the row notes that (`payload_left_out`): every later copy then leaves the payload out too, since two copies under one id must be the same.
  Where a keep-again is refused as too large, its smaller copy goes a minute later.
- **A person's Retry of a post** always has a key of its own (`model.CommentMentionIdempotencyKey`), so it needs no number.

After `unavailable`, or no answer, the first send may be stored, so the same id goes again.
After `ended`, only a person's Retry goes out.

An event's copy uses the publisher hold's deadline.
The answer decides:

| Answer | What Dispatch does |
| --- | --- |
| `delivered`, `stored` | The send is settled. |
| `refused` | The send ends with a comment. `forbidden_caller` and `topic_not_in_project` are faults of the deployment, so they end nothing, and the send is tried again. A first `too_large` ends nothing either: the message goes once more in its small form (below). An event of the controller feed waits after `session_stopped`, and goes again under a new id. |
| `ended` | An earlier try was stored and has ended since. The send ends with a comment, and nothing of it is sent again. |
| `unavailable` | The send is tried again: a post on the relay's back-off, and an event's copy on the outbox's, counted under `role_service`, each until its limit. |
| A post's send limit passes before its request starts | Nothing is sent. The post's window is decided again, counted under `send_window`, with the INFO line `dispatch outbox: event waits for its post's send window`, not as a wait for the role service. |

The end of a message that the role service held itself comes as a notice with `final_reason`: `expired`, `recipient_refused`, or a word that this release does not know.
It names a copy in the role service's own store, so Dispatch checks it against its own record and not against the kept lane: the event has the role among its published destinations and the notice has its dedupe key, or an attempt of the post for the role has the notice's event id.
Such a notice ends the message in the transaction that records it, with the undelivered comment and no keep-again.
It also ends an attempt that Dispatch shows as `sent` and that has no reply, since the role service hands a message to a live holder and ends it only by the holder's receipt or by this notice; the comment then says that no read was recorded, and the attempt keeps the session that was sent it.
The notice and the answer `ended` tell of one end: they have the same words, and whichever comes second finds nothing to end.
A notice that comes before the relay has recorded the answer waits for it in `kept_delivery_expiries`.
A notice without `final_reason` is the listener's, and the keep-again follows, but only where the notice is about the newest copy of the event for that role.
Where a later copy has reached a holder since (`reached_holder`), or is on its way, the notice is recorded and nothing else happens.

There the role service alone says who holds a role, too (`RoleReader`, `internal/dispatch/envoy`).
The API and the outbox ask it before each decision about one role, and state Dispatch's scope with each question (`Envoy-Role-Authority`), since it answers none without it.
A read that it cannot answer is an error that is tried again, and never says that nobody holds the role.
The lists of agents and the route status of issues read every held role at once and join them to the listener's list: such a role belongs to its session there and to no other, and every other role keeps the holder that the listener's list gives it.
A holder that the listener's list does not have is no holder there.
Where one page of that read fails, the lists answer as they do when the listener's list cannot be read.
A page can name roles whose holder the role service cannot read now.
Such a role goes to the session that held it in the last stored list (`route_roster`), if the listener still lists that session, and else the route status of its issues is `unknown`.

Each new holder of a role gets a higher epoch, and so does each new process of one holder.
Dispatch stores the epoch beside the session of each attempt for a role (`holder_epoch`), and for each role the highest epoch that has acted (`role_epochs`).
A reply to a message for the role, a send that ends `delivered` and the record of an event's copy each raise it in their own transaction (`internal/dispatch/rolefence`), whose lock on the role's row puts two of them in order.
Where no holder took the event's copy, its record names the holder that was read before the send, and raises the role to the epoch of that read.
An effect with a lower epoch is a former holder's, and does not count as the role's:

- Its reply, or its report that it cannot do the work, is refused with `409 ROLE_HOLDER_SUPERSEDED`, and nothing is written.
- Its copy has still arrived, so the send ends. The attempt names no session, and the graph no holder.

A holder that has started again has an old epoch on its older messages.
So before the reply route refuses an epoch that Dispatch stored, it asks the role service: the session that still holds the role answers under its present epoch. It asks too where the attempt named the session as the reply came in and names it no more.
Where the role service gives no answer, or a later claim acts once more while the reply is recorded, the reply gets `503 ENVOY_UNAVAILABLE` and can be sent again.
An attempt that a build without epochs wrote has none, and is judged without one.

An event's role-recipient row records when its first try began, the reason of the last one that ended nothing, and a try that is still open.
Once `last_try_reason` is `maybe_stored`, no later try clears it, so a comment after a lost answer says that Dispatch does not know whether the copy arrived.
Expiry records keep the first try after recipient retention ends, and every end except an `ended` answer reads any row's doubt, that of an open try included.
An `ended` answer keeps Envoy's own account of how the copy ended.

Envoy keeps a copy for a silent holder too, so only a holder that could not be read holds an event back.
The role sender measures each send before it leaves, with 8 KiB free for the origin header (`RoleSender.encode`), and answers `too_large` for one that does not fit, as the role service does for one that is too large for it.
No message of that send was stored.
Such a message goes once more with its payload left out, and only the answer to that copy counts.
The role service keeps its own `too_large` under the message's id for a role that it serves itself, and answers a repeat under that id with it.
So the small copy of a post goes under the next number of its id where the role service refused it, and under the same id where nothing left Dispatch. An event's small copy always takes the next number.
An event of the controller feed goes to a running session alone (`connected_only`): while none holds the role it waits, with no attempt counted.

At `DISPATCH_SESSION_DELIVERY=envoy`, `dispatchenvoy.Direct` stands where the listener's `Client` stands at `listener`, and no other code of Dispatch asks for the setting but the outbox's question about a private copy.
`Direct` sends a message to a session in two steps: it asks the endpoint `sends_resolve`, which wakes the session or hands the message to its Legion daemon, and then stores the message itself.
So a message that the endpoint handed off is not stored, and one whose ask may have acted is tried again under the same key.
It stores the envelope that the listener's route would build, under the same publication id, so a message that is tried at each value has one copy for its session (`envoybus.SessionSendMsgID`).
The endpoint's hand-off to a Legion daemon takes that id too, and the endpoint asks the stream for the id before it decides, so a message that an earlier try stored at either value is not handed off beside that copy.
Where the answer says `stored`, `Direct` stores nothing and reports the message as sent and as a repeat, also for a session that has stopped since, and where the send's own limit passes while the endpoint answers.
A message that the endpoint refuses as a request goes once more with its payload left out, and the refusal of that copy ends it: the endpoint gives a message that is too large no code of its own.
A send for a role stays the listener's route's, since that route alone keeps it, or hands it on where the holder has changed.
At `DISPATCH_ROLE_DELIVERY=service`, `Direct` and `Client` ask the role service who holds a role (`RoleReader.Holder`), and the outbox's own read of a holder asks it too (`RoleReader.RoleClaim`), so that all of them name one holder under one claim epoch.
Dispatch refuses no mode by that read.
The role service refuses a mode that the holder lacks before it stores the message, and never for a message that it has stored, while a refusal of Dispatch's own could end a post as failed whose first try was stored and whose answer was lost.
The read gives that refusal the name and the title of the holder, as the presence of the process that holds the lease has them, or the newest presence of the session where that process has none.
Only the attempt keeps them, since its line hides them from a reader who may not see the session: the comment about the post names no session.

The stream gives a session whatever lies on its subject, so an item of a private project is judged before it is stored.
A direct message names its project to `sends_resolve`, which answers `outside_projects` for a session without it.
The outbox's own copies to a claimant, an author and a follower need no wake, so the outbox asks about them alone, and only where the event's project is private when the batch reads it (`PrivateCopyRefusal`).
It asks on a goroutine of its own for each copy, so a slow answer holds back that copy's chain and no other.
A session that may not have the copy, or that Envoy does not know, stands in `refused_destinations`; an ask without an answer fails the copy, and the event is tried again.
A private message to a session that Envoy does not know is the exception: it is queued on the stream, and the listener judges it when it hands it over.

A build before the comment noted such an event in `outbox_role_undelivered_notes` for one message per
role, issue and hour. Nothing writes that table now. The outbox still posts the notes that such a
build left once their hour has ended (`postUndeliveredNotes`), through the issue message route's own
writer (`api.Background.PostSystemMessage`), under an id derived from the issue, the role, the
moment the hour began and the events it names, so a post made again writes no second message.

At `listener` an `unresponsive` holder's event stays pending and is retried, as a read that failed is, until that
session answers or its record passes the gone horizon: a copy kept for it would spend one of
those three keeps on a session that is still alive. The outbox raises no exception.
Within either storage form, that forward is stored only: one copy on the holder's subject under the logical id `bus.ForwardMsgID` makes from the forward's dedupe key and the holder's agent subject, whichever of the two subjects the copy is stored on.
The bus derives its physical `Nats-Msg-Id` at the header boundary.
It is counted reached on the stream's acknowledgement of the copy and on nothing else, with no receipt from any holder, since the holder reads the copy from its own session consumer.
A forward the stream did not acknowledge stays pending in the outbox and is retried.
The listener's role lane names its own forward (`roleForward.msgID`) from `bus.MsgIDKey` when the original key names its event or is a daemon outbox key.
For a publisher-owned key and for the daemon's `legion-` family, the base is the dedupe key itself.
A daemon outbox key's base also takes `#` and a digest of `payload_summary` and `payload`, since a new daemon store can reuse a legacy row id.
A program's message (source `program`) has the base `envoy.program.`, its topic, a space and its dedupe key, whatever form the key has.
A subject holds no space, and the listener refuses a message on a program's topic whose envelope names another topic (`copyrules.ReadStoredFrame`), so no two programs' messages have one base in the listener.
Every other base is `envoy.caller.` followed by the forward's dedupe key.
The base and agent subject make the forward id.
An envelope whose key names no event and is no daemon outbox key instead uses its `event_id` and the agent subject, since distinct envelopes can share a caller-chosen key.
The readable names above are logical publication ids, not necessarily the stored `Nats-Msg-Id`.
At the physical header boundary, each bus client with `ENVOY_MESSAGE_ID_KEY_FILE` uses the deployment's shared key and Go's established HMAC-SHA256 implementation over JSON `[kind,logical]`.
The actual subject is not another input, so aliases that share a logical publication id share a storage id.
The physical id has its own Go type, separate from logical ids and protocol values.
The stored id has a fixed version prefix and lowercase digest, with no clear suffix.
Without the setting, the client writes the existing clear form.
Retries on one connection and after reconnect keep the already constructed header bytes; a later publication derives its own storage id from its own logical inputs.
`StoredMessage.MsgID` remains the actual stored header, with validated logical metadata exposed separately.
Envelope `event_id`, `source_event_id` and `dedupe_key`, mention keys, receipt coordinates and the role service's `publication_id` remain clear protocol values.
A keyed kept copy carries compact versioned ASCII metadata on the listener-owned role kept lanes; the lane supplies its role and a validated envelope supplies an ordinary keep's key.
A takeover copy and withdrawal mark retain their original key as unpadded base64url, with the attempt, original frame sequence and after-mark lineage supplied explicitly by the writer.
One builder makes the logical id from those coordinates; writers never recover them by parsing a newly constructed id.
A keyed kept publication with missing or invalid coordinates is refused before storage.
A keyless compatible reader validates that metadata against the trusted lane and envelope for keyed copies and uses the existing parser for clear copies, whose headers remain unchanged except that a withdrawal mark carries no receipt headers.
Caller-supplied headers on ordinary lanes confer no authority, and malformed or contradictory keyed metadata never turns a withdrawal mark into mail or a wake.
The stream compares message ids over all its subjects, so the message that a duplicate names can be one that the drain of the role's kept lanes hands to nobody, and no writer takes such a message for its own copy, except a withdrawal mark.
A takeover copy or a withdrawal that meets the mark of its own frame lets that mark stand, because the message was withdrawn on purpose; a mark whose source the listener's check refuses does not stand.
The listener's keep, its takeover copies and withdrawal marks, and a publish window each store the message again under the identity that follows that one.
For the outbox's keep, a copy that left the stream, or that has less than `bus.KeptCopyMargin` of its hour left, is no copy of its own either: the notice of that copy's end could come before the event's record, and the outbox passes over a notice of an event with no record.
The margin covers every send of a chain as long as a batch, each answered at the end of its wait, and then the record, and the outbox's package does not compile with a shorter one.
The listener's keep takes a copy until the end of its keep, and asks as well whether the lane's cursor is past it.
`bus.ReadKeptCopy` judges the copy's frame, its place on one of the role's kept lanes and its coordinates, for the drain and for each of these writers; the listener alone also judges the copy's source, in its drain and in its writers, where its source check is on.
Where the message that a duplicate names has left the stream, the listener's keep stores the message again, because it answers the sender until when the copy is kept.
A takeover and a session's relay take their copy as stored, because that message can have been handed over already, and a second copy would hand it over twice.
The withdrawal of a late forward and the check whether one was withdrawn end with an error, because nothing there tells a withdrawal mark from a copy.
A compatible direct-send reader accepts the exact legacy id or a canonical keyed id without recalculating it with a key.
It retains subject, sequence, body, publication-coordinate and compare-and-set checks, and refuses missing or malformed ids and server-written records, including `no_hdr` answers.
Only keyed listener admission measures the copy that a takeover would store, before it accepts the original request.
General stored sends, async windows and accepted-mail delivery check actual complete headers and body against `max_payload`, and headers against JetStream's 65,535-byte header-block bound.
An async window or a fast batch also leaves 8 KiB free (`native.OriginHeaderRoomBytes`) in a first copy on a session's subject or a role's kept lane, for the headers of a later copy (`windowSendTooLarge`).
Predictable repair, backfill and lane-control ids use the normal storage codec.
Independent random lane ids, independently keyed CI copies and nonce-backed publication protocols retain their own forms.
Within either storage form, the stream stores one copy of a message per recipient however often it is forwarded, and two messages under one key as two.
Upgrade every Legion daemon before the listener: a daemon that composes a retried notice again sends other bytes under the same key where the text's source changed between tries, which this listener names as another message and can deliver again, where a listener that names an outbox message by its key alone drops the retry.

When a role delivery has no holder, or the stream stored no forward for the holder it found,
Envoy emits an envelope on `notifications.envoy.exceptions.<original-topic>`. So does a role-lane
publish the API refuses because no live session holds the role: that refusal is still answered
`404`, and the exception goes out behind the answer, on a goroutine of its own, so it never delays
it. Each is a bus signal only: no Legion daemon subscribes to a role lane's exceptions.
A Legion daemon learns what became of its own publish from the answer. A daemon of an earlier
release still asks for that subscription. Its login no longer holds the right, so it logs
`NATS refused the daemon a permission` once at each sign-in and works on. The
exception payload preserves the original delivery fields:

| Field | Meaning |
| --- | --- |
| `original_topic` | Original envelope topic |
| `event_id` | Original envelope event ID |
| `reason` | A delivery that failed: `no_holder` or `delivery_failed` (defined above). A publish the API refused: `unclaimed` or `holder_lapsed`, the refusal's own state, told apart from `no_holder` because nothing was forwarded |
| `payload_summary`, `payload` | Original human summary and distinct machine payload. A refusal's exception carries the payload only up to 64 KiB (`refusalExceptionBound`) and leaves a larger one out, so a refusal never becomes a publish NATS refuses whole |
| `dedupe_key` | Original envelope dedupe key |
| `source`, `source_session` | Original envelope source fields |

A message on a session's agent subject raises no exception. The session's own consumer delivers
every such message, so the listener's durable delivers it to nobody, retries no delivery and gives
no message up: it decides only whether the session's consumer took it, whether it goes to a
stopped Legion agent's daemon, and whether the session needs a wake report. A role forward's copy
on its holder's agent subject, which keeps the role's topic, is decided the same way, by the
session its subject names.

A message to a session with a record, `live` or `unresponsive`, whose record says its consumer
holds the message (consumer delivery, started at or below the message), is held in the stream
until that consumer takes it (`decideConsumerCopy`, `cmd/listener/consumer_hold.go`): its first
delivery is NAKed for 9 s (`consumerCopyHold`) and logs nothing, and at the delivery after the hold
the listener reads how far the session's consumer has acknowledged, or, where the consumer is gone,
the floor its delete recorded on the session's resume lane. That is the session's current consumer
whichever consumer it is: a successor started past the message (a relaunch's, a relay's restart at
the floor) was started there because the session had acknowledged through it, and no consumer starts
past a message on its session's subject that the session was not handed. A message the consumer took is acknowledged and counted `skipped`,
whatever the session's record says by then. A message it did not take gets the session's wake
report, keyed on the message's dedupe key as below. So does a message whose read got no answer, with
WARN `listener got no answer when it asked how far the session's consumer has read, so the listener
reports the session's wake now`. That is the window between a Legion role's
process ending and the daemon's clean stop of its session reaching the listener: the record still
stood, so the message was acknowledged at once before this hold and nothing woke the role
(dispatch://INFRA-9190). The hold counts against the cap below (64 held at once): a message that
finds the cap reached is decided at once on the consumer's read and logs WARN `listener could not hold a copy
for its session's consumer` with `reason` `deferral_cap`, and one first seen at the handler's last
try (below) is decided there on the consumer's read with the same WARN and `reason`
`last_delivery`. A wake for a message a live session was about to take costs the daemon a mark on
a live claim, or, for a claim still in its release, a resume once the release has recorded it.
A listener that restarts during a hold holds the message once more
and then decides it. A record that names no consumer delivery, or a consumer that starts past the
message, is acknowledged and counted `skipped` at once, since the consumer of the session's next
registration delivers it. Only a listener whose NATS user holds the session consumers' calls
holds a message (`readsSessionConsumers`, the takeover pass's answer): an edge listener, which
reports no wake, and the listener beside envoy-dispatch (`natsgrant.Dispatch` or
`natsgrant.DispatchListener`) acknowledge it as before, and the listeners that hold the calls hold it. A message a listener already holds when the
server starts refusing it those calls gets the session's wake at its next delivery, with no read and
the WARN `listener can no longer read the session's consumer, so the copy it holds reports the
session's wake`.

While a session has a record, a message to it whose interest row names another listener is that
listener's to decide, and this one acknowledges it (`session.LeavesAgentMessage`). A message to a
session with no record, or with a record past the gone horizon, is decided by each listener whose
user holds the session consumers' calls, whichever listener the row names. The row can name an edge
listener, which reports no wake, or a listener that is down, and neither the row nor a record tells
either.
A message to a session with no record, or with a record past the gone horizon, waits for its record.
Its first delivery is sent back for `ENVOY_UNPLACEABLE_RETRY_WINDOW` (default 60 s), counted from that delivery and not from the message's age in the stream, so a session that is only restarting registers again and gets the message from its consumer with no wake.
A later delivery of a message younger than that wait is sent back for the rest of it, counted from when the stream stored the message: a pod that took the message over may be the first to handle it.
The handler's last try does not wait.
It is the 20th delivery or a later one (`consumerMaxDeliver`), in a receive term at least five minutes old (`lastTry`). The server sets no limit of its own (`MaxDeliver` is -1).
In a younger term a message with 20 deliveries or more that has to go back waits 30 s, because a connection that died can have spent those deliveries unseen.
When the session still has no record at a delivery after the wait, the listener decides the message (`decideNoRecordAgentMessage`): a listener whose user holds the session consumers' calls reads the
session's consumer first, and a message that consumer took before the session went is acknowledged
and counted `skipped` with no wake. The listener beside envoy-dispatch makes no such read, so it
leaves the message to the others where the row names another listener. Where the row names it or no
listener, it decides the message as below, so a message the session read before its stop still gets
a wake from it and the role still resumes for it. Then a listener other than an edge one probes the session's
relay subject and reads it by the send route's rule (`judgeSession`): a plugin that answers runs,
so the message is neither offered nor woken for, and is sent back for the same wait within the
deferral cap below, the 64 messages this listener holds back at once (acknowledged and counted
`skipped` with no wait to take, at its 20th delivery, or with no slot left, which
also logs the cap's WARN), so a running session's next registration delivers it from its consumer
and one that stops answering meanwhile is decided again; a probe that fails logs WARN `listener
could not probe the session's relay subject` and is sent back the same way, neither offered nor
woken for, while it has a wait to take and a slot of the cap, and is decided as for a stopped
session otherwise, so a failed probe loses no hand-off and no wake. A session the probe meets
with silence or no responders is stopped. For a stopped session the listener
judges whether a Legion daemon may get the message (`visible.JudgeHandOff`): one that holds anything of a
private project gets its wake report with no offer. While the listener cannot read which projects
are private, a message that names a project is sent back for the wait, where one of the 64 places
for waiting messages is free and this is not the last try, and otherwise gets its wake report with
no offer too. Any other message the listener first offers to the session's Legion daemon
(`offerAgentDeliveryToLegion`, under the rules of `handOffToLegion`: the Legion agent registry
names the session, its project last said it answers, and the session bucket's leader holds no
record of the session within the gone horizon). The offer publishes a hand-off
(`listenerwire.LegionHandoff`) on `notifications.legion.<project>.agents.<session>`. An event of
Dispatch that was forwarded to the session as a role's holder is not offered
(`forwardsDispatchEvent`), so the agent reads it in its place among its other mail when it is back,
and only its wake is reported. A message
handed off logs INFO `listener agent handed off to its legion daemon`, counts `handed_off`,
reports no wake, and is
acknowledged. A hand-off whose publish failed logs ERROR `listener legion hand-off failed`,
counts `failed`, and reports no wake; so does a hand-off refused because the deployed stream does
not capture the hand-off subject, as a read of its subjects made for the hand-off's publish
confirms (`bus.ErrSubjectNotDeployed`). Below the handler's last try the
message is sent back to be decided again; at that try it is acknowledged with that ERROR line and
WARN `listener ended a message whose last try failed`, and on a core delivery, which nothing
delivers again, it ends with the ERROR line alone. A
message no daemon took gets one wake report, on the wake subjects of the project the session's
Legion agent registry entry names ("Wake subjects" below), keyed on
the message's dedupe key (`agentWakeID`), as the send route's report of the same message is, so
the stream keeps one agent wake of the message on each subject whichever listeners decide it. Its
project comes from
the offer's read of the entry, or, where the offer made none, from one read within 2 s
(`legionRegistryReadBound`), which can add 2 s to that delivery. The listener waits up to 2 s for
the stream to store each copy. A report whose due copies are all stored, or were stored already under
its key, logs INFO `listener agent wake reported`, counts `wake_reported`, and the message is
acknowledged. A report of which the stream did not store each due copy sends the message back for the
same wait, as does a wake that waits for its session's registry entry. The listener then logs WARN
`listener sends a message back until its wake is stored` once for that message, with the error and
without a topic that may be a private project's. At the handler's last try it logs WARN
`listener agent wake not stored` and acknowledges the message. A read of the record that does not answer is neither a
record nor the lack of one: the message is sent back for the wait, the listener logs WARN
`listener agent record unread` once for that message, and at the last try it decides the
message as for no record, with the same judgement before any offer to the daemon. A read of the session's consumer that does
not answer is no answer either: the message is sent back for the same wait, the listener logs WARN
`listener could not read how far the session's consumer has read` at each such read, and at the last
try it reports the wake without that answer. A message to a session with no record is
decided at once under a wait at or below zero, on a core delivery, and on a durable delivery whose
metadata does not parse. A read that did not answer is decided at once only on the last two; under
a wait at or below zero its message comes back with no delay before its 20th delivery, and after
30 s from then on, until the last try.
A cancelled handling is no last try: the message goes to the next holder.

A message that a stopped session's Legion daemon takes raises no wake.
For any other message to a stopped session, one with no record, who reports the wake depends on how the message came:

| Message | Who reports the wake |
| --- | --- |
| A send to the session (`POST /v1/messages/send`) | The send route, as it answers. The listeners of the next row then decide the stored copy and report the same wake, which the stream already holds |
| A copy that another writer stores on the session's agent subject, such as Dispatch's outbox | Each listener whose user holds the session consumers' calls, from its own durable, after the wait. The stream keeps one wake of the message |
| A copy on one of the session's per-session forms: Dispatch's, the merge state's, the broker's wake or the notice lane | The same listeners, by the same rule |
| A message on a topic the session follows | The rules of "Followed-topic wakes" below |

The session's interest row changes nothing in the first three rows, so a session that stopped behind an edge listener wakes as any other does.

A session that ended without a clean stop keeps its record for up to the gone horizon, one hour.
While the record stands, the send route reports no wake, and only the listener that the interest row names holds a message for the session's consumer.
So where that listener is an edge listener, which holds none, a message that arrives while the record stands and that the consumer never takes wakes nobody.
Where that listener is down, such a message wakes nobody until the listener runs again: its durable keeps the message, and the listener decides it then.

At most 64 deliveries wait at once, for the agent wait and for a session's consumer together
— a quarter of the durable's 256 ack-pending slots, one
of which a waiting message holds for its whole wait — and a delivery that finds that cap
reached is decided at once: a live session's on one read of its consumer, and one of a session with no record as above.
A message for a session with no record is decided as above: where the probe finds the session running, the listener acknowledges it as a skip, and where the probe finds the session stopped or fails, the listener offers it to the session's Legion daemon, unless it is a role's event of Dispatch (`forwardsDispatchEvent`), and reports its wake if the daemon does not take it.
With the 9 s hold that is about seven held messages a second of steady traffic to live sessions before one is decided at once.
A message sent back after a report the stream did not store, or after a read of the record or of the session's consumer that did not answer, takes a free slot when there is one and is sent back whether or not it got one, so the 64 does not bound those retries.
The 64 does bound the holds of copies for sessions with no record whose plugin answers the probe or whose probe failed: those wait only within it.
The 64 is one budget for the
whole listener: a single set, made once at start and shared by every delivery handler built from
it, the durable's included, which the receive loop keeps across every resubscribe and lease
take-over, so no handler opens a second budget beside the first. The set is keyed on each
message's JetStream stream sequence, so only that message's next delivery gives its slot back,
and a redelivery of a message this listener never sent back (an expired ack wait) frees nothing.
A slot whose message never comes back here (the stream dropped or purged it, or its redelivery
reached another subscriber) expires after the wait plus 120 s, 180 s at the default: the 6 s ack
wait after a lost NAK, then the redelivery's wait in the pod's local queue behind the message in
hand or a settle hold, with margin (`unplaceableDeferralExpiry`). So such slots hold the budget for
no longer than that.
Each listener that decides the messages of sessions with no record waits on those of sessions that stopped behind another listener too, so they take slots of its 64.

The listener makes the first try of an exception at once: on the delivery itself for a role lane or a fan-out, since nothing redelivers a core message, and behind the answer for a refused publish.
An exception whose first try failed is kept and tried again ("Kept reports" below), and no path NAKs a message for it.
Each exception is an event of its own, so two exceptions of one message are two, and the `Nats-Msg-Id` of one that a stream stores is made from its own dedupe key, which no other exception has, so a repeat of one stays one.
Role exceptions use core NATS with the role lane.
A team topic's exception keeps JetStream, since the stream captures its lane.
One try of it is up to three rounds under that id (`exceptionTries`): a round that gets no answer, or that no stream takes, as while the stream has no leader, is followed by the next, and one round can send the report more than once.
The three share the 5 s that one publish may take (`bus.PublishBound`), so a stream that does not answer holds the delivery no longer than one publish would.
Exception topics do not produce further exception events.

### Kept reports

The listener keeps its own reports until NATS has them (`reportKeeper`, `cmd/listener/kept_reports.go`): its exceptions, the wakes its routes report, and `listener_ready`.
An exception's first try runs where the report is made.
The wakes and `listener_ready` have theirs in the background, at most 64 at once (`wakeReportsInFlight`): one past them is kept untried, as one whose first try failed.
A report whose first try failed logs WARN `listener report kept: NATS has not taken it yet, and it is tried until NATS does`, and one loop tries every kept report again: 250 ms after the first of them was kept, then after waits that double up to 15 s.
A failed try ends that pass for the reports of the same path, JetStream or core NATS, and puts its report last, so one report that NATS cannot take yet holds back no other for long.
A wake that waits for the list of private projects ("Wake subjects" below) ends no pass, since its failed try says nothing of NATS.

No time limit ends a kept report.
It ends in one of three ways:

- NATS has it.
  A stream's answer that it already holds the report counts as stored: each try carries the same message id, and the stream knows an id for 72 hours (`bus.streamDuplicateWindow`).
  No stream holds an exception of a role lane, so that one ends once its publish and flush succeed, and a subscriber that is not connected at that moment misses it.

- NATS refuses it for good: the grant denies the publish (`bus.ErrPublishDenied`), or the message is too large or its subject is not valid (`bus.ErrRefused`).

- The listener ends.
  The stop tries what is kept again at once, within its 10 s for the HTTP server (`stopHTTPGrace`) and before the NATS client drains.
  Where the steps before it, such as the hand-back of the durable's messages, have used those 10 s, it waits for no further try, and names and counts each report that is left.

The keeper holds at most 10,000 reports and 32 MiB of them (`keptReportsMax`, `keptReportBytesMax`), counted as each report's whole message, the texts kept beside it and 1.5 KiB.
A report holds copies of its own for those texts, and of a failed try at most 256 bytes of the error (`keptFailureBytes`), so it holds what it counts, but for the allocator rounding each text up.
The smallest listener that the infrastructure components build has 512 MiB, of which webhook bodies may take 64 MiB.

A report that NATS refused, that found no room, or that was left at the end logs one line with its `kind`, `report_topic`, `dedupe_key`, `cause` and `attempts`, and counts in `envoy_listener_reports_dropped_total`.
The line is ERROR `listener exception publish failed` for an exception and ERROR `legion wake report not published` for a wake, or WARN for a wake that was left at the end.
The stop waits for that line within its 10 s, also where NATS refused the report just then.
A report made after that is tried once, and the listener waits for its end after the drain.
There it first waits for each role handover, each delivery and each publish or send that still runs, for the role forwards that one started and for the `listener_ready` loop, since each can raise a report, the 10 s end no request, and a drain without a connection waits for no delivery.
It begins no other then: a publish or a send that passes its checks after that gets the not-sent `503` with code `listener_stopping` and `Retry-After: 1`, recorded `listener_stopping`, before it stores, hands over or reports anything and before it costs its sender a message.
The drain and all of these waits share 13 s (`stopClientDrain`), however long the steps before them took.
At their end the keeper takes its last step (`terminate`), also where the 13 s ran out: each report that is still open logs its line and counts as `stopped`, and one that is made after that is named at once and not tried.
A listener that ends itself without the stop, for a start that fails or for `session consumer naming stops the listener`, takes that last step before it exits.
So does one that `SIGTERM` or `SIGINT` reaches after the keeper exists and before the start hands both signals to the stop: it logs `received signal, shutting down` with the phase `startup` and exits with 1 at once.
A signal after that, during the bind of the durable too, takes the stop.
A report leaves the keeper's list, logs its line and counts under one lock.
From the keeper on, every exit of the listener first takes that lock for good and names what is still open (`seal`): a line that is being written is finished first, and no other begins.
An exit without the stop does that in `leave` and then exits.
The stop does it after its stopping record, right before it writes the event lines still queued: it has named every report by then, and the lock keeps a new line out of that last write.
Two kinds of report are named as lost although they are stored: one whose try NATS takes in the moment of the last step, and a kept one that was stored while its answer was lost.
Of a listener that is killed only the WARN of each first failed try is left.
A fan-out refusal whose exception is dropped so also clears the attempt record that the refusal wrote, and no later one of the same key, so an identical redelivery decides the refusal again and makes a new exception, where it would otherwise be skipped as already attempted.
An exception that is kept leaves that record.
The record is this process's own.
Where two pods share a machine id and a message's exception and its acknowledgement both failed, the pod that takes over judges the message again, so its sender can get the kept exception beside a delivery or beside a second exception.

### Stored notices to a project's daemon

The body of the listener's exception for a role lane's forward, a followed topic's fan-out or a
refused role publish (`deliveryExceptionEnvelope`) is `listenerwire.RoleLaneException`. A stored
notice has the same body, and the Legion daemon reads the stored notice alone
(`packages/daemon/internal/daemon/stored_notices.go`). The writers and the reader share the one
declaration, so a tag that drifts on one side cannot decode as a zero value on the other. It names the original message (its topic, event id, summary,
payload, dedupe key, source and source session), the session the forward went to, or for a refused
publish the holder that the lookup found, if any, and why the message was not delivered, an open
string: one of the listener's reasons (`delivery_failed`, `no_holder`, `unclaimed`,
`holder_lapsed`) or a stored notice's (`expired`, `recipient_refused`).
The payload is whole, except that a refused publish's (`unclaimed`, `holder_lapsed`) is left out
where it is over 64 KiB (`refusalExceptionBound`).

A stored notice to a project's daemon carries that body on
`notifications.envoy.kept.daemon.<PROJECT>.<role>` (`bus.KeptDaemonSubject`), for a message to the
role that ended unread, with the notice's own id in the stored message's `Nats-Msg-Id` header and
the original message's key as the body's `dedupe_key`. The family lies under the listener's reserved
kept prefix (`bus.KeptTopicPrefix`), so the stream carries it as one of the listener's own lanes
(`listenerOwnStreamLanes`): no session's and no listener's consumer filter takes it, no session may
register an interest reaching it, the publish route refuses a topic under it, and the kept-copy
sweep, which reads the whole kept prefix, passes over it (`walkKeptCopies`):
`bus.ParseKeptRoleSubject` names no role copy in it. `contracts.SubjectProject`, in Go and in
`packages/contracts/src/subject-project.ts`, takes the project from the token after `daemon.` alone,
never from the role, and a subject without both tokens names no project. No code of this module
publishes on the family. The daemon of project `<P>` reads its own notices through a durable consumer
it creates on the stream itself, `legion-go-<P>-kept`, filtered on
`notifications.envoy.kept.daemon.<P>.>`, and applies each id once (`KeptNotice`,
`packages/daemon/internal/intake`).

### Wake subjects

The listener reports each wake of a released Legion pod of a public project on the shared wake subject, `notifications.legion.wake` (`bus.LegionWakeTopic`), which every Legion daemon reads.
Except under `ENVOY_LISTENER_ROLE=host`, it stores each report of a known project on that project's wake subject too, `notifications.legion.<project token>.wake`.
The host listener shares its publishing grant with sessions and stores only the shared copy, so a refusal on the project subject cannot make it redeliver work it already woke.

The wake of a private project, by its session's entry or by its role, goes on that project's own subject alone, `notifications.legion.<project token>.wake` (`wakeStore.subjects`).
The grant of a listener with `ENVOY_LISTENER_ROLE=host` refuses that subject, so a wake that its routes report is given up with an ERROR line and counted as `refused`, and one of a stored message is not stored and ends with that message's last try.
While any project is private or the listener holds no list, a wake names its topic only where that is a topic of the wake's own project or of a project that the list shows as public (`wakeStore.shownTopic`).
So the wake of a public project's session that follows a private project's issue goes on both subjects without its topic, and so does one for a topic that tells no project, such as a GitHub repository's.
The daemon resumes the session without the topic too.
While the listener holds no list of private projects that it may act on, it stores a wake that names a project on the project's own subject and counts it as not stored, since it cannot tell whether the shared copy is due.
A kept report is tried again until the listener can tell, or stops.
The wake of a stored message is tried again at each later delivery of that message, and after the last one it stays on the project's own subject alone.
The sweep's role wake has one try, and the next sweep raises it again.

A wake of a session whose registry entry the listener could not read waits too, while a project is private or the listener holds no list, because the session can be a private project's (`wakeStore.waitsForEntry`).
The listener stores nothing of it, and reads the entry again at each later try.
A kept report waits 30 s for the entry (`wakeEntryWait`) and goes at its next try after that, or when the listener stops.
The wake of a stored message waits until the last try of that message.
After that the wake goes on the shared subject alone with the session's id, so the session's own daemon still gets it.
An entry that does not decode or names no project token tells no project at a later read either, and a registry that is not open can stay so for good, so such a wake goes there at once.

A listener that connects as a static NATS user reads no project as private, so it stores every wake as one of a public project.

The event id and the dedupe key of a report are the hash of its key (`id.Keyed`), since a key can name another project's issue, role or repository.
The shared copy goes first, with that hash as its logical publication id.
When the listener stores a project copy, it goes second, with logical publication id `<hash>:<project subject>` (`bus.ForwardMsgID`).
The bus derives each stored `Nats-Msg-Id` from that copy's operation kind and logical id when the key is configured, and otherwise uses its clear logical id.
The two copies are one envelope but for its topic, which names the subject that stores the copy, so both carry one event id.
Where the stream answers that it already held the shared copy, the project copy is the copy the stream holds, read by the sequence its answer names (`STREAM.MSG.GET`, which the listener's grant holds), so the copies match also where two listeners raced to store one keyed report.
A report counts as stored only once all its required copies are stored.
A duplicate answer counts as stored, so a retry does not add another copy.
A report of the route or of the listener's start whose first try failed is kept and tried again until the stream stores every required copy ("Kept reports" above).
The durable's agent wake and the followed-topic wake retry when the original message is redelivered, within that message's delivery limit.
The sweep's role wake makes one attempt and relies on the next sweep to report again.
The line `legion wake report published`, or `legion wake report was already stored` where the stream held the last copy already, names each subject that stores the report in `subjects`.

A role wake's project is the token after `legion-` in the role's name, up to its next hyphen, in either form of the name (`contracts.CanonicalRole`), as the daemon reads it (`roleWakeProject`): an issue's role token and the controller's `legion-<project token>-controller` alike.
An agent or followed-topic wake's project is the `legion_project` of the session's entry in the Legion agent registry (`legionagents.Agent.LegionProject`).
An agent wake reuses the entry the send route's hand-off or the durable's offer read (`legionHandoffTarget.read`).
Where neither read the entry, or that read failed, the wake makes one read within `legionRegistryReadBound` (2 s), through `agentWakeProject`.
The send route makes that read off its answer, so the read delays no answer.
Each listener reads a followed-topic wake's session entry at most once in each five-minute interval (`followedWakeMemo.project`), within the same 2 s bound.
It does not keep a failed read on which a wake waits, so the next message reads the entry again.

A wake of no project the listener knows goes on `notifications.legion.wake` alone, except one whose role names a private project, and the listener counts it on `envoy_listener_wakes_without_project_total{kind,cause}`.
The cause is `not_a_legion_role` for a role wake whose role names no Legion project, `no_entry` for an agent or followed-topic wake of a session the registry holds no entry for, and `unread` for one whose entry the listener could not read: a read that failed or ran past its bound, a registry that is not open, or an entry that does not decode or names no project token.
Each listener counts each wake it decides, whether or not its publish then succeeds, so one message that the send route and two durables judge counts three times.
A wake that waits for its session's entry is counted once the listener stores it without one.
The listener declares at its start, at 0, the five series that can occur (`wakesWithoutProjectSeries`): `role_message` with `not_a_legion_role`, and `agent_message` and `followed_topic` each with `no_entry` and with `unread`.
`listener_ready` names no project: it goes on `notifications.legion.wake` alone, at the listener's start and every 5 minutes, and is counted under no cause.
While the last one waits to be stored, the listener makes no new one.

The route's role wake and each `listener_ready` take a key of their own (`freshWakeID`), the sweep's role wake the role and its five-minute interval (`sweptRoleWakeID`), and the followed-topic wake the session, the subject, the interval and the `last_seen` of the session's known-session record, where there is one (`followedWakeID`).
An agent wake's key is `legion.wake.agent.<session>.<base>`, where `base` is `bus.MsgIDKey` of the message to the session (`agentWakeID`).
The send route, a repeat of its send and Dispatch's queued copy use that same rule.
So the send route and the durable of every listener that decides one message store one agent wake of it on each subject, without a caller's key occupying the wake of Dispatch's message, and a host listener stores its wake on the shared subject alone.
The route derives the base from the request envelope at each answer that reports a wake: a stored send, a repeat, `404`, the delivery-mode `403`, connected-only `409` and a failed publish.
A repeat reads no stored copy for its wake key; `requestRecord.held` identifies only the copy returned in its answer.
The key is never the message's own stream message id (`bus.ForwardMsgID`): the wake subjects and the agent subjects are one stream, which would drop the wake as a duplicate of the message.

Every wake subject that the listener reports on is under `notifications.legion.>`, a private stream subject, so no session may register an interest reaching one (`bus.ReachesPrivateStreamSubject`), and a project copy causes no delivery and no wake in a listener whose durable reads it, as the shared copy causes none.
The stream also takes a private project's wake subject, `private.<KEY>.notifications.legion.wake` (`bus.PrivateLegionWakeSubjects`), where the role service and the fan-out publish, and no listener does: each stores the wake of a private project there, and on no other subject.
No session follows it, since a registration stores no topic outside `notifications.` (`sessionFilter`), and the durable acknowledges a message on it unread, without a delivery or a wake (`durableEndsUnread`).
Each Legion daemon reads the shared subject, its project's public subject, `notifications.legion.<project token>.wake`, and its project's private one, `private.<KEY>.notifications.legion.wake`, each through a durable of its own.
It applies a wake once by its event id, whichever of them it reads the wake on.
A daemon that reads `notifications.legion.wake` alone gets every wake of a public project that a listener reports too.
Of a private project it gets only the wake of a session whose registry entry is missing, tells no project, or was still unread at the wake's last try.
The listener knows no project for that wake, so it goes on the shared subject, and it names the session's id and no topic of a private project.
The publish route refuses every wake subject to its callers (`bus.IsLegionWakeSubject`, "Listener API" above).

### Followed-topic wakes

A shared listener also publishes a `followed_topic` report for a gone session that follows the message's subject, on the wake subjects of the project the session's Legion agent registry entry names ("Wake subjects" above).
It finds both gone sessions whose interest rows still name this listener and sessions whose rows the reaper has stopped.
A session's own publishes and messages on private stream subjects raise no followed-topic wake.
Edge listeners raise none, and earlier listener releases do not report this wake.
The report names the session and topic, not a role.
The resumed session receives the original message through its own durable consumer.
A stopped follower is judged by the last scope that was stored for it: the projects its token named, without those Dispatch refused then, whatever the age of that check.
An unknown private list or unreadable stopped-session scope postpones an undecidable wake until redelivery; the original message remains in the session's consumer.
A scope is unreadable too where the stream's leader lists the session's known-session record and cannot read it, and such a wait holds back no other session's wake.
The listener beside Dispatch raises no followed-topic wake, whether or not it reads a list; shared listeners see the stopped rows and judge them with their private lists.

Each publish waits up to 2 s for JetStream to store its copy.
JetStream stores at most one report per session, subject and stop of the session on each wake subject in each five-minute interval, even when several listeners publish it.
A stop moves `last_seen` on the session's known-session record, and the report's key holds it, so a session that was woken, ran and stopped again is woken by the next message in the same interval.
A listener that holds no such record, or an older copy of it, makes another key, so it can store one more report.
One more can also follow where the record's `last_seen` moves after the session is already gone: a message that lands before the stop has written it, a role claim whose write comes after the stop, or a session that ended without a stop, whose last heartbeat the reaper writes up to a minute later.
Each listener remembers the keys that JetStream confirms for that interval, so a burst on one subject needs no repeat publish.
The listener logs `legion wake report published` for a new report and `legion wake report was already stored` for a duplicate.
If any report is not stored on every wake subject it needs, the listener requests redelivery of the original message, and logs WARN `listener sends a message back until its wake is stored` once for that message.
On the handler's last try, or when there is no delivery count, it logs WARN `listener followed-topic wake not stored` for each failed report and settles the original message as usual.
