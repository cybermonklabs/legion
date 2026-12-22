# Architecture

## Transport

```text
GitHub webhook  --\
Slack events    ---+--> NATS ── JetStream ──> listener ──> session wake / cold resume
Agent messages  --/       |
                            +── core NATS role lane ──> listener arbitration ──> current role holder
```

The standalone `cmd/intake-receiver` is the public storage boundary for GitHub and Slack webhooks.
It verifies raw signatures and writes `ENVOY_INTAKE_DELIVERIES`, putting bodies above 512 KiB in `envoy_intake_bodies` before publishing their receipts.
`internal/intake/delivery` is the shared receipt codec and `internal/intake/bodies` owns whole-body puts and two-purge deletes.
`topology.Intake` declares the stores and processor route durables. Receiver startup checks those values through `internal/intake/stores` but creates nothing.
The listener's existing webhook routes remain available until ingress moves to the receiver.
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
- `rolegeneration`
  - a role's holder generation in one Cloud Storage object outside NATS
  - compare-and-set on the object's Cloud Storage generation
  - imports neither NATS nor Pulumi; `envoy-infra roles generation` is its command
- `cmd/github`
  - webhook verification
  - event normalization
  - NATS publish
- `cmd/slack`
  - request verification
  - challenge handling
  - event normalization
  - NATS publish

## Runtime shape

- one listener container per machine
- one GitHub receiver container on the public EC2 host
- one Slack receiver container on the public EC2 host
- NATS cluster across all machines via Tailscale mesh, with JetStream for durable notifications and core NATS for live role routing
- JetStream stream `ENVOY_NOTIFICATIONS` with 72h retention for non-role notification replay on listener restart, and an optional byte limit (`ENVOY_STREAM_MAX_BYTES`) past which it refuses new publishes (`DiscardNew`; the sender gets the retryable `bus.ErrStreamFull`, which the webhook answers 503) and drops no stored message to make room, so the limit is sized above the stream's 72-hour volume. It runs limits retention unless `ENVOY_NOTIFICATIONS_RETENTION=interest` on the session listener; under interest retention a GitHub CI copy (`notifications.github.*.*.ci.>`) is stored only while a consumer covers it and leaves once every consumer that covers it acknowledged it, or with the last deleted consumer that wanted it, and every other message stays its 72h because the session listener keeps `keep-to-max-age-g<stream generation>`, a durable nothing reads over every other subject; per-machine durable consumers carry a 7d inactive threshold so the server garbage-collects consumers of decommissioned listeners. A restart resumes the machine's durable at its cursor. A durable the listener creates (under a new machine id, or after its durable was deleted) starts at deliver policy new, so it replays nothing stored before the create: it reports no wake and forwards no role message for an older message, and a deleted durable's unacknowledged messages are skipped (`packages/envoy/deploy/README.md`, "Recreating a listener's durable")
- Role lanes and delivery-exception lanes for role topics use core NATS; they have no durable consumer, retention, or replay. Stream reconciliation excludes role subjects and purges any role message captured while that configuration is updated. The listener forwards a role message to its holder's agent subject, which the stream stores, so a holder on consumer delivery gets the forward through its session consumer also after a restart.
- Session consumers: a session that asks at registration (`delivery`) gets a durable pull consumer `s-<session id>` on the stream, filtered on its agent subject and its stored followed topics; the listener that owns the session relays it in stream order on `notifications.envoy.deliver.<session id>` (core NATS, not stored) and acks a message only on the session's `done`.
  The session sends `done` after writing the message or deliberately skipping it.
  The one exception is a stored message whose frame (its bytes with the relay's headers) is past the server's max payload: the listener acks it with one WARN naming the session and the event, and the session does not receive it, so that message does not hold back the messages after it. A filter built from a stored row (a relay restart, an unsubscribe, a takeover of the session's role) holds only the topics the row's rule keeps and the filter itself takes (`sessionDelivery.storedRowFilter`: `store.LaneHolders.Keeps`, then `sessionFilter` with the row's merges): it drops another session's private stream subject (its inbox, a failed-delivery lane, or a wildcard reaching one), a Legion controller notice lane whose role the session does not hold now, as that role's claim record on the role bucket stream's leader says (`store.Registry.ReadLaneHolders`, `store.LaneHolders.Keeps`), a role lane, a topic the server refuses as a filter subject, a topic that does not begin with `notifications.`, and a wildcard that feeds a merge reaching another session's subjects; it drops no topic for what the deployed stream captures now. Of those drops only the last two are logged. A publish's `recipients` counts a session only through a topic that filter would hold, asked the same way: the row's rule and whether the filter takes the topic (`recipientJudgment.filtered`, `filterTakes`), then the row's merges (`carriedFor`). A claim that takes a Legion controller role from another session filters that session's consumer on its stored row again before the claim is answered, inside the claim route's 3.5 s budget, so a notice published on the role's lane after the answer reaches the new holder alone; a narrowing that did not land is logged at WARN. That consumer is the only way a message reaches a session: no plain NATS subscription of the session's own and no fallback path carries one.
  When the oldest unanswered frame reaches the receipt deadline, the relay stops its pull and retains only that frame's metadata and server acker.
  At the existing doubled and capped pause times, and at once at a registration with the same epoch (or at the edge a role claim) heard after that frame went out, it reads the exact stored sequence again and checks its stream identity, store time, consumer incarnation, ownership, stored filter and current edge permissions before resending that one frame.
  A probe whose stored filter is no longer the one the relay last restarted on takes the full rewind instead, and so does one whose reads answer that the consumer, the stream or the stored message is gone or replaced; a read that fails without such an answer sends nothing and waits for the next pause time.
  Silence sends no consumer reset, ACK or NAK, and replies to a retained probe never invoke the old acker directly from the receipt callback.
  Before a full rewind at the acknowledgement floor, the relay honors any recorded NAK delay, retires the probe token, and acknowledges a recorded `done` only when the consumer incarnation, stream identity and exact stored message still match.
  If that reply owes a take receipt, the relay publishes the receipt before acknowledging the matching frame.
  The probe's read and receipt share one call deadline under the session lock.
  A retryable receipt failure asks the consumer to redeliver after a delay.
  The relay releases the session lock and waits from the end of that request before it rewinds.
  A takeover and the session's reply compete for the probe's reply token after the role-claim read, so only one settles the delivery.
  Each rewind out of a probe logs one INFO line, `session relay ends its pause probe and restarts at the ack floor`, whose `cause` names why: `reply`, `definite_mismatch`, `filter_changed`, `wake_filter_changed`, `edge_withheld`, `role_taken_over` or `send_failed`.
  The consumer is deleted when the session deregisters (`DELETE /v1/sessions/<id>`), when the session reaper deletes its record (`session.SessionReaper.DeleteConsumer`), when a shared listener's sweep finds the session gone (`sessionConsumerSweep.pass`), or by name at the next sweep interval on each shared listener that has held the session consumers' grant and whose session cache saw another listener delete its record (`sessionDelivery.keepObserved`).
  A sweep pass runs only on the task holding its machine's durable binding, at `ENVOY_SESSION_CONSUMER_SWEEP_INTERVAL` (5m by default), and tries at most 256 deletes.
  It lists the stream's consumers only for an armed cause: a session record that lapsed with no observed delete (`session.SessionRegistry.OnLapse`), or a pass that could not finish.
  That holds in the fixed naming mode (`ENVOY_CONSUMER_NAMES` unset or `fixed`); in the fresh mode every trusted pass lists, since that list also ends the selection bucket's replay mode (`endReplay`) and deletes each session's retired consumer names (`cleanRetired`).
  A lapse is found at the cached deadline or when a completed read removes a row it found no evidence of, including a refill completed entirely between sweep intervals.
  Every such read removal reports a lapse regardless of its local deadline, since server and local clocks have no declared skew bound; delivered delete/purge markers and malformed values raise no lapse, and an unchanged refill arms nothing.
  A pass over an untrusted session cache lists nothing and arms the next trusted pass even if the sweep had settled with no cause.
  A failed list, the delete cap, a leader read that did not answer, a record the bucket still holds or a grant refusal keeps an existing cause armed; a grant-refusal-only pass creates no new cause unless it drops a binding list it held.
  Causes in one interval share one list, and in the fixed mode a trusted pass with no cause lists nothing of its own.
  In the fixed mode the first pass after a gain of the durable binding uses the list the session relays made at that gain (`sessionRelays.listConsumers`), so a start costs one list; in the fresh mode no pass uses that list, and every trusted pass after it has come makes a list of its own, with a cause or none.
  A failed leader read or consumer delete keeps the consumer's name for a retry at the next interval (`sessionDelivery.retryFailedDeletes`), whether the reaper, a clean stop, a pass or a retry made the attempt.
  A shared listener that has held the session consumers' grant, shown by the server answering a session consumer call of its own (`sessionDelivery.consumerGrantHeld`), also keeps the name of each session whose record's delete or purge its session cache delivered while it had no delete of its own in flight for that session (`session.SessionRegistry.OnDelete`), since the listener that deleted the record may have deleted no consumer: one whose NATS user may not manage session consumers has its consumer delete refused and keeps no name.
  The retry deletes by name (`bus.SessionConsumerName`), with no list, and tries at most 256 names per interval on every listener.
  A name whose record the bucket's leader holds again, or whose consumer is already gone, is dropped after its try, so an observed delete costs each such listener one try, and more only where that try fails as a delete.
  A delete refused for want of a grant keeps no name, no observed delete keeps one on a listener that has not held the grant or while the grant-refusal backoff stands, and no retry runs while it stands, so a listener whose NATS user may not manage session consumers, which observes every record delete of the fleet, keeps none of them.
  An edge listener runs the retry by name and no sweep pass, and keeps no name for an observed delete, since shared listeners' passes and retries judge its sessions too.
  Before deleting a consumer the listener records its ack floor on `notifications.envoy.resume.<session id>`, a lane of the stream no consumer filter takes, so a session that comes back with no resume point of its own is created again there.
  The inactive threshold, which each listener derives at start as the record's life, one reap interval and one sweep interval, plus a 15-minute margin for the passes and retries a delete can take past its first interval (`bus.InactiveThresholdFor`; 1h floor), is the server's backstop for a consumer no delete of the listener's removed; the server's removal records no resume floor, which only the listener's own delete records.
  When a session registers from a stopped interest row with no resume point, pending start or resume record for this stream, its new consumer starts at the stream's first sequence so it receives retained messages on its kept topics.
- Session replies: each relay frame's reply subject is the listener's reply inbox, then the session's id, then a token of 128 random bits (`bus.SessionReplySubject`, `crypto/rand.Text`), so no session can work out the token of a frame sent to another from its own. The relay moves a frame only on a reply whose subject names the session the frame was sent to: a reply that names another session, on the frame's token, moves nothing (`sessionRelays.onReply`). The first such reply is logged at WARN, then at most one a minute, each line counting in `held` the replies held back before it (`relayRefusedReplyLogEvery`). The send route's connection probe and Dispatch's agent stream replay (`agentstream.NATS.Replay`), the other two requests a session answers, ask on such a subject too, each on a reply inbox of its own, so neither reaches the relay's reply handler.
- Session trust: a session the NATS auth service admits holds a grant of its own (`natsgrant.Session`): it subscribes its own relay subject and control subject alone, and publishes its replies under its own id alone (`bus.SessionReplies`, `_INBOX.*.<session id>.>`), so it can neither read another session's frames nor answer one. A holder of the shared session user (`core.SessionPermissions`, a `gcp:NatsHub`'s `sessionUser`) or of a host user (`core.HostPermissions`) can still read any session's relay subject and publish `done` to the reply subject a frame carries, which acknowledges that session's message away, since the relay reads the session the subject names and not who published the reply. That stays open while a hub renders either user.
- Each shared listener creates and reconciles `ENVOY_NOTIFICATIONS` and sets the replica count of its KV buckets (`ENVOY_NATS_REPLICAS`, 1 to 5, default 1; more than 1 needs a clustered NATS).
  Its start uses `ENVOY_STREAM_MAX_BYTES` for the notification stream when set.
  It creates the stream at that count and limit, and each bucket it opens that it keeps no copy of at that count.
  The operator's `envoy-infra buckets create` makes the copied buckets, with that count when `ENVOY_NATS_REPLICAS` is set for it or `--replicas` says so.
  A listener's start waits for missing required copied buckets, with `/healthz` answering 503 `waiting`.
  Every 30 seconds its keeper restores the replica count, byte limit, discard policy and `envoy_stream_id` where needed, and raises the listener's own buckets to their replica count.
  The keeper never lowers the replica count or the byte limit.
  A concurrent start can write back earlier settings because JetStream's update has no compare-and-swap, so use the same values on each shared listener.
  Edge listeners and Dispatch do not create or reconcile the notification stream.
  Dispatch uses `ENVOY_NATS_REPLICAS` only for its webhook redelivery bucket and reads no `ENVOY_STREAM_MAX_BYTES`.
- JetStream KV bucket `envoy_interests` for session subscriptions. A subscription too large for one NATS message (the server's max payload) is stored in chunks under `=chunk.<generation>.<index>` and a manifest under the session's id, written last; readers join and check the chunks, so they read the old subscription or the new one whole (`internal/kvchunk`). The known-session records of `envoy_known_sessions` are stored the same way
- JetStream KV bucket `envoy_sessions` for session host data, plus the `plugin` and `plugin_version` each registration names (the npm package the session registers through and that plugin's build; absent for a session whose plugin predates them).
  The operator's `envoy-infra buckets create` provisions it with a `MaxAge` of 2h, the default gone horizon plus one hour (`session.BucketMaxAge`).
  At start, the listener applies `ENVOY_SESSION_MAX_AGE` to an existing bucket's `MaxAge`; unset, the listener leaves an existing bucket as it is.
  That age bounds how long a record survives, not how long a session is alive: liveness is computed from each record's `UpdatedAt` (see “Session state”), never from the presence of a key
- JetStream KV bucket `legion_agents`, no TTL and never deleted, for the Legion agent registry: one entry per Legion session the daemon ran, under `session.<id>` and the same entry under `issue.<ISSUE>.<id>` and `role.<role_token>.<id>` (`project.*` is the daemon's own and no listener read reaches it)
- Each listener serves `envoy_interests` and `envoy_sessions` from an in-memory copy its watcher keeps (`internal/kvwatch`), and the role claims of `envoy_roles` too. A watcher reads its bucket again on a reconnect, a recreated bucket or a failed watch without emptying the copy: every row stays until the new read completes, each delivered record replaces its row as it arrives, and only the completed read removes the rows it did not find. An incomplete read removes nothing, and the listener reads again itself. The role claim watcher also reads its bucket in full one minute after each read that completed, by the same rules, so a claim the copy lost is put back and one the bucket no longer holds is taken out within 2 minutes. No act decides from that copy: each reads the role's claim record from the bucket when it acts.
- one Cloud Storage object outside the NATS store holds a role's holder generation (`rolegeneration`), which a recovery raises before the role service serves again, so a store restored from a backup cannot roll the generation back

## Listener API

All `/v1/*` endpoints answer 503 `service starting` until NATS is connected and the interest and session caches are warm; they do not wait for the durable consumer. The two list reads, `GET /v1/sessions` and `GET /v1/interests/`, answer that time with the refilling 503 the routes themselves give (below).
A listener's caches follow their buckets through watchers (`internal/kvwatch`): the interest,
session and role claim buckets, and the CI bucket on a listener that mounts the GitHub webhook
route. A start reads each bucket in full, and so does a rewatch after a NATS reconnect or a
self-health rebuild (`kvwatch.Watcher.Rewatch`), which resumes from no revision: the copy keeps
every row while the new read runs, each delivered record replaces its row as it arrives, and only
a completed read removes the rows it did not find, so an incomplete read removes nothing and the
listener reads again itself. A rewatch that cannot be created is logged at WARN. The role claim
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
A list read answers `503` with `Retry-After: 5` and `{"error":"envoy: the agent list is refilling; try again in a moment","code":"refilling"}` while a session or interest copy it reads cannot be served: before that copy's first complete read, and once it has not followed its bucket (a read under way, an ended watcher, a recreated bucket, a lost NATS connection) for longer than 2 minutes, or half the bucket's `MaxAge` when that is shorter. A list from such a copy could be missing a live agent that a caller would take for absent. The `envoy_active_sessions` and `envoy_active_interests` gauges have no sample then; `0` is only ever a complete empty copy.
Every `/v1` request with a body must set `Content-Type: application/json` (parameters such as
`charset=utf-8` are accepted). The listener returns a JSON 415 error otherwise. Webhook routes
retain their signature and content handling. Every route that reads a body reads it to a limit,
and a longer body is a 413 (see “Request body limits” below).
A listener with no bearer configured serves `/v1` only to a `Host` that names it: loopback, or a
name in `ENVOY_ALLOWED_HOSTS` (port stripped, case folded, one trailing dot dropped). Any other
`Host` gets a JSON 421, so a DNS-rebinding page cannot reach the bearer-free API. A listener that
requires a bearer checks no `Host`.

| Endpoint | Method | Description |
|----------|--------|-------------|
| `/v1/sessions` | GET | Lists the `live` sessions across all machines, and the `unresponsive` ones too when asked with `include=unresponsive` — joins `envoy_interests` (topics, dir) with `envoy_sessions` (self-subscribed delivery mode, `plugin`, `plugin_version`, `client_instance_id`), and reports as each session's `roles` those whose claims in `envoy_roles` name it, from the listener's watched view of that bucket, whatever role topics its record carries. Every row's `port` is 0, since a registration naming a port is refused and the field stays only because every released client parses it. Each row carries the session's `state` (`live` or `unresponsive`), its `last_seen`, computed from its registration's `UpdatedAt`, and `client_instance_id`, the client process that wrote that registration, left out where the entry carries none: a row and the single answer of `/v1/registry/{session_id}` are one shape built one way (`sessionInfoWith`), so every field of one is a field of the other. The list is not itself the liveness answer, and a row's absence is not death. A cache view, and a list cannot be made authoritative key by key, so a caller holding one session id asks `/v1/registry/{session_id}` instead. Answers the refilling 503 while either copy cannot be served. A row's topics come from the listener's interest copy alone (`store.Registry.Cached`, `listedSessionInfo`), with no read of the bucket per row, which over a slow KV leader would hold the answer for seconds per row; a copy that can be served has completed a read of the whole bucket, so a session it holds no interest record for subscribed to nothing. Such a session is listed with `topics` as `[]`, never `null`, as `packages/contracts/fixtures/envoy-session-no-interests.json` states, and so is one whose record's topics are null and one whose id the interest bucket refuses as a key (an earlier listener's id past its get bound that `envoy_sessions` still lists, or one outside nats.go's key alphabet) that the copy holds no record for. The roles of every row are read in one pass (`store.Registry.RolesBySession` for the whole list, `store.Registry.RolesOf` for `ids`), and a claims view that is not complete is a read that did not answer: a 503 with `Retry-After: 1`, never a row with no roles. The claims view answers only while it is complete (`store.Registry.RolesHeldBy`): the role claim watcher's first scan delivered every claim, and after a recreated bucket's reset only once the refill's scan has; until then it is `store.ErrRoleViewNotReady`, never a holder without its role. A scan kvwatch's own idle wait ended is read again 5 s later (`rereadDelay`) until one completes. The view can drift from the bucket while it follows it, so the role claim watcher reads the bucket whole again a minute after each read that completed: a role a row lacks, or still names after its claim moved, is right again within 2 minutes (`store.RoleClaimRepairBound`), and the list keeps answering from the view meanwhile. `ids=<id>,<id>` lists only the named sessions, looked up by key in the session copy (`session.SessionRegistry.ListByIDs`) rather than by a walk of every row, with the same rows, selector, filters, refusals and edge scope as the whole list; it is still a cache view. It takes at most 200 distinct ids (`listenerwire.MaxSessionQueryIDs`), blanks and repeats left out, and more are refused `400 {"error":"ids may name at most 200 sessions","expected":["ids"]}`; a request that sends the `ids` parameter more than once is refused `400` naming `ids`, so no id is dropped in silence; an id that names no listed session is left out, and naming none answers `[]` |
| `/v1/interests/subscribe` | POST | Persist a session's subscribed topics; `self_subscribed: true` marks a session that holds its own NATS connection, one the listener relays its consumer to ("Session consumers" under "Runtime shape", above, states how a session's messages reach it). A registration whose `port` is above 0 is refused `400 {"error":"port is not supported: …","expected":["port"]}` before anything is stored: the listener delivers to no port. A stored record this build cannot decode (`store.ErrMalformedInterest`) is replaced, not merged, logged at WARN by the registry; the session's role claims are kept. A write route (see “Write route answers” below). A consumer call that meets a NATS reconnect, or whose request is lost with its NATS connection, answers `503` with `Retry-After: 1` and a body that opens `envoy: the message bus did not answer` and names `bus: NATS is reconnecting` or `bus: the request was lost with its NATS connection`, inside 3.5 s of the request's arrival (`sendRequestBudget`); the pass that meets it writes nothing, since its consumer call comes before its row. Each read of the connection's state made once the budget has ended can add up to 100 ms (`ConnLockWait`), and a send or subscribe that meets a handshake begun just after its read waits for that attempt. A client of this release retries it, holds it for two minutes from the first such answer, and then tells its session that the registration is not recorded for certain; a pi-envoy from 17.8.0, or a claude-envoy, of a release before this one tells it at once as a session with no durable consumer that receives nothing. A `notifications.` topic no stream subject captures yet, and that is no role lane, is stored like any other topic, the session's consumer filters on it, and `warnings` names it (`<topic> is registered, but no stream subject captures it yet, so nothing is delivered to <session> on it until one does; …`), the answer still 200: a subject a later build adds captures it from then on, and the consumer, which already filters on it, delivers what the stream stores on it. The listener names such a topic only on a read of the deployed stream's subjects made after a full registration (below) asked; a registration on the unchanged path makes no read, and names what its session's last full registration named while the subjects this listener holds judge the same topics. A topic this build stores is no such topic, also while the deployed stream does not capture it, as during a hub move's quiesce: the session's consumer filter drops no topic of its stored row for what the deployed stream captures, so a message stored on such a topic once the stream captures it again is delivered. A caller that publishes on such a topic is refused by name at `/v1/messages/publish` and told to publish to a `notifications.team.<name>` topic. A topic that reaches a private stream subject (`bus.privateStreamSubjects`, `internal/bus/stream.go`) that is not the session's own is not stored and is named in `warnings`. Two more kinds of topic are left out of the session's consumer filter, and so of the stored row: a topic that does not begin with the literal `notifications.` (the stream stores nothing outside it, and one with a wildcard first token, such as `*.team.foo`, would widen the filter through the reduction below), and a wildcard topic that fed a merge of the filter's reduction reaching another session's private subjects (the server takes no overlapping filters, so two wildcards that each pass the rule above alone, such as `notifications.envoy.exceptions.foo.*` and `notifications.envoy.exceptions.*.bar`, would reduce to `notifications.envoy.exceptions.>`). Each is named in `warnings` with the reason on every registration answered 200 and logged at WARN (`listener left a topic out of the session's consumer filter`, with the session and the topic) at most once per session and topic an hour, the stored row's own copy from an earlier build included, so no publish counts the session as a recipient for a topic its consumer never delivers; until that session's next registration, a publish counts no session as a recipient through such a topic of a row or a known-session record an earlier build stored, and the durable path skips such a session for a message it matches only through one, logging the same line (`from` `fanout`, with the subject) at most once per session and topic every ten minutes. A change of a session consumer's filter, an update in place or a restart at the ack floor that deletes and creates it again, that drops a subject no subject of the new filter contains while the stream holds messages on it from the consumer's position on passes them over (the server goes on from that position with the new filters), and the same line names it (`from` `narrowing`, `topics` the dropped subjects, `pending_by_topic` the messages on each and `pending_passed_over` their sum): an update's once the server took it, from the consumer's next sequence, and a restart's once its delete landed, from its ack floor plus one, before its create, so a create that fails leaves the loss named. In the fresh consumer naming mode a restart replaces the consumer with a fresh one at its ack floor plus one, and its line comes once the replacement is published, whatever the old consumer's delete did after; a replace that fails before its publish, or whose publish the store took with no answer, gives none. A restart whose delete brings no answer (a timeout, a lost connection, an answer that does not decode), which the server may have applied, reads the consumer back within the restart's own bound, for at most 2 s: a consumer gone gives the line as a landed delete does, one still there gives none (the next restart counts from its floor), and a read back that fails too, one the end of the restart's bound leaves unsent included, gives the line with `delete_confirmed` `false`; an answer the server sent, its refusal under the grant included, is definite and gives none. Each count is read on its own subject just before the change, so a message stored on the subject or delivered from it between that read and the change makes the real loss differ from it by one; a widening, which drops a subject for one that contains it, passes nothing over and logs nothing. A create where no consumer stands counts nothing, since nothing records the filter of the consumer it replaces: the resume record of a consumer the listener deleted holds its floor and the stream's identity alone, the server's own removal of an idle consumer records nothing, and a restart's retry at its pending start reads no consumer. Such a create passes over at most the messages the stream holds on the subjects the replaced consumer carried and its filter does not contain, from its start (the resume floor plus one, the pending start, or the caller's) to the stream's last sequence at the create; a restart's retry, only on subjects its filter drops beyond those the restart's own line counted. An optional `delivery` object (`consumer`, `epoch`, `resume`) asks for a session consumer, created or refiltered before the call answers. A registration of `@sjawhar/pi-envoy` 14.1.0 or later that asks for none is given one as if it had asked, with no `epoch` and no `resume`, since every such build reads its relay subject whether it asked or not ("Session consumers" under "Runtime shape", above). The answer's `delivery` says `consumer` (with the relay `subject` and `stream_id`), and a registration the listener can give no consumer is refused by name — `503 no_grant`, `consumer_limit` or `consumer_error`, `413 too_large` for a filter whose request is past the server's max payload, `409 not_requested` or `invalid_session_id` — with nothing written (`subscribeHandler` in `cmd/listener/api.go` decides before either write; the reasons are in `cmd/listener/session_delivery.go`). A registration takes one of two paths. A heartbeat whose topics, roles, consumer, directory, title and capabilities have not changed since the last full registration this listener keeps of the session, on the task that holds its machine's durable binding, with no repair owed since (`registrationCauses`, `cmd/listener/registration_memory.go`), takes the unchanged path (`registerUnchanged`, `cmd/listener/registration_path.go`): it writes only the session's entry, by one compare-and-swap at the revision of this listener's own last write of it (`session.SessionRegistry.PutAt`), reads no consumer or stream state, tells a resume point's gap from the stream's first sequence the listener holds ("Gap notices"), writes no interest row and no known-session record, renews the session's role claims as the full path does, logs its `listener subscribe` line at DEBUG, and is answered `200` once a read of the known-session bucket's leader finds the record still at the revision the admission read (`session.KnownSessions.LeaderHoldsAdmission`). A compare-and-swap another write beat, and a leader read that does not find the record at that revision, run the full path in the same request. Every other registration takes the full path, as each session's first does after the listener starts: it writes the entry and the interest row and sets the consumer, rewriting an unchanged row or record only once it is 5 or 10 minutes old (`store.InterestRefreshAge`, `session.KnownSessionRefreshAge`), and it is answered `200` only once the session's known-session record is written (`answerRegistration`, `cmd/listener/api.go`), the registration given a consumer it did not ask for included, with two exceptions below. That write comes last, fenced on the registration's admission, and has a bound of its own, one second, armed as the write starts (`knownRecordWriteTimeout`). A write that does not land in that bound is answered as the bus-unavailable `503` with `Retry-After: 1`, which every client retries, and so is any other write nothing answered, and a failed write whose leader read after it nothing answered, whatever the bucket's leader holds; nothing the registration stored is undone. A write the bucket refused while its leader holds no record of the session, or one naming no recorded principal, gets the store's own refusal (`413` or `400`), which the client does not retry. A write the bucket refused while its leader names another principal, and a write that a record written since the admission beat (`session.ErrPrincipalUnrecorded`), are answered `503` with `Retry-After: 1` naming it, and the client registers again. The first exception is a write the bucket refused while its leader holds the session's record naming this registration's principal (`session.ErrRecordStands`): that is a WARN beside the `200`, since the session stays recorded as the principal it registers as. The second is a listener whose known-session bucket is not open, which writes no record and still answers `200`. `envoy_listener_registrations_total{path="full"\|"unchanged"}` counts each registration by the path that wrote the session's entry, an unchanged heartbeat whose write or fence sends it on to the full path once on each series, and `envoy_listener_full_registration_writes_total{bucket}` each bucket write a full registration sends. A listener that repairs a session's consumer after deleting it writes the session's entry back unchanged (`session.SessionRegistry.RewriteUnchanged`, each compare-and-swap counted on `envoy_session_consumer_repair_rewrites_total`), and so does one whose fence of a consumer filter write ends unconfirmed, so the listener that answers the session, which may be another, loses its next compare-and-swap and registers the session in full |
| `/v1/interests/unsubscribe` | POST | Remove persisted topics for a session and answer in `removed` every topic it named that the record no longer holds, with every other form of them the record held, and never a role lane topic the record kept, so a named topic the record never held is in it too; a consumer-delivery session's consumer stops filtering on them. A stored record this build cannot decode is left as it is (it routes none of its topics), logged at WARN. A session the bucket holds no record for has nothing removed, and the route answers 200 with `removed` as `[]`. The request carries `client_instance_id`, the process handing the interests back, and that decides which role claims it frees: of the roles the topics name, only the claims naming that same process, so a second process that resumed this session's id frees none of the holder's. An absent process matches nothing: a release that states no process frees no claim, and a claim that names no process (one whose claimant stated none: an older client's, or a session pod's claim of its launch role) is freed by no release this route makes; the role claim reaper frees it. A role lane topic whose claim this release did not free stays in the record and is left out of `removed`, because one record serves every process running under one session id and that topic is the interest half of a claim that still stands, written there by the claim itself; no delivery rides on it, since a role lane never enters a session's consumer filter and a role message goes to its holder's agent subject with the holder read off the claim. Such a release — stating no process, not forcing, and naming that role's own lane topic — is a hand-back, and it marks the claim it could not free (`handed_back`), whether that claim names a process or none: no registration renews or adopts a marked claim, `GET /v1/roles/<role>` answers `handed_back` meanwhile, and the role claim reaper frees the role at its first pass past the live window, unless the holder, which reads a marked claim as a role it does not hold, claims it back at its next heartbeat. A release that loses its conditional delete to a record written since reads the claim again, and one still naming that same session and that same process, and carrying the same `grant_id`, is its own holder's renewal, so the delete goes out again at the revision that renewal left, three deletes in all; a claim renewed under every one of them is left standing and fails the route naming the role, rather than reporting a release it did not make. A claim granted again since the release read the claim, to any process, the one the release states included, and in any millisecond, is no claim the release read, and it is left standing as the hand-back's mark leaves it. This route never forces a release; `DELETE /v1/interests/{session_id}` is the only caller that does. The consumer's filter update runs after the record is written. If it fails because NATS is reconnecting or the request was lost with its connection, the route answers `503` with `Retry-After: 1` and a body that opens `envoy: the message bus did not answer` and names `bus: NATS is reconnecting` or `bus: the request was lost with its NATS connection`, inside 3.5 s of the request's arrival (`sendRequestBudget`). Each read of the connection's state made once the budget has ended can add up to 100 ms (`ConnLockWait`), and a send or subscribe that meets a handshake begun just after its read waits for that attempt. On that 503 the record may already be written. envoy-client's retry removes the topics again and sets the filter; a retry after a first attempt that took the record's last topic finds no record and answers 200 with `removed` as `[]` once its own filter update is answered. A caller whose retry finds the topics gone leaves the filter to the session's next registration. A write route |
| `/v1/interests/` | GET | List persisted interests in session ID order, including stopped sessions. Optional `subject` selects the rows with a topic that matches the subject (`store.Registry.ListMatching` finds the candidates in either name form) and narrows each row to the topics that match it (`store.MatchingTopics`: a form of the topic, from `contracts.TopicForms`, as a pattern against the subject as given under `routing.Match`), in their stored spelling and order, leaving out a row with none. That is the rule of live delivery, which looks up the published subject alone, and of Dispatch's own `matchingTopics`, so a deployed Dispatch that matches the narrowed rows again gets them back unchanged; `TestTheInterestsQueryForASubjectEqualsTheMatchOverAllInterests` holds the answer to that match over the whole list. An empty `subject` lists every row with all its topics. It answers the refilling 503 while the interest copy cannot be served. Edge listeners refuse every list form with 403. |
| `/v1/interests/{session_id}` | GET/DELETE | Get or delete a session's persisted interests. A GET with a non-empty `subject` answers the row with only the topics that match that subject, by the list's rule, `[]` when none does, after the edge's scope of its topics. A GET reads a cache miss from the bucket within 3.5 s, and up to `ConnLockWait` (100 ms) later when a reconnect's handshake holds nats.go's connection lock: 404 only for a key the bucket does not hold, 413 or 400 for an id NATS will not take as a key, `500 {"error":"envoy: the interest record of session <id> is unreadable: <reason>"}` with no `Retry-After` for a record this build cannot decode (`store.ErrMalformedInterest`), 503 with `Retry-After: 1` for a read that did not answer. A DELETE removes a record this build cannot decode too, forcing the release of every role claim the session holds whichever process holds it; it is the one caller that forces a release, because an operator clearing a session's interests states no process and a release naming none frees nothing a process the claim names holds. It names no role's lane topic either, so it is no hand-back and marks nothing. A DELETE answers 204. Its consumer's filter update runs after the record is deleted. If it fails because NATS is reconnecting or the request was lost with its connection, the route answers `503` with `Retry-After: 1` and a body that opens `envoy: the message bus did not answer` and names `bus: NATS is reconnecting` or `bus: the request was lost with its NATS connection`, inside 3.5 s of the request's arrival (`sendRequestBudget`); the record is deleted all the same. Each read of the connection's state made once the budget has ended can add up to 100 ms (`ConnLockWait`), and a send or subscribe that meets a handshake begun just after its read waits for that attempt. It is a write route |
| `/v1/roles/set` | POST | Claim a role; the claim makes the session the holder, and the route also adds the role's topic to its record. The request carries `client_instance_id`, the process making the claim (the id every registration carries: one per Oh My Pi Envoy extension instance and one per Claude Code channel-server process, minted when that instance starts), and the claim record names it as the process holding the role. An explicit claim reads no holder: it writes with the revision of the claim record it read and, on a conflict, reads and writes again until its request's budget ends, so the last write wins; one that met a conflict at every try answers `503` with `Retry-After: 1` and writes nothing. Before each try whose read names another session it writes a takeover record (below); a try whose record did not store writes no claim and answers `503` with `Retry-After: 1`, and the Legion claim boot claims again. When nothing answered the record's write, that `503`'s body opens `envoy: the message bus did not answer` and names the takeover record, as the claim's own write that the bus did not answer does; a full stream, a denied publish and a refused record keep the `503` that names the record alone. A claim of either kind that lands and names another session as `previous_session_id`, the session it replaces, writes that session's handover record (below) when the claim's credential, the claimant's last registration and that session's last registration name one principal, so that session's unread messages reach the claimant whether or not it still held the role; a handover record that did not store, and a rule the listener could not read (the known-session bucket's leader not answering, or the claimant's own registration not recorded with its principal yet), answer `503` with `Retry-After: 1`, the claim standing, and the client's next claim writes it. A claim that does not name one principal, and every such claim through a listener whose known-session bucket is not open, stands, writes no handover record, and is answered `200` with a warning that no message of that session is handed over and why. A soft claim is granted when the role is unheld, when its holder is not `live` — `gone`, or `unresponsive` past the live window, which is how a relaunched Legion role recovers its own role — and when its holder is the session this one continues (`previous_session_id`) and that predecessor is this claimant's to take: the predecessor is not `live`, or its live entry carries the claimant's own `client_instance_id`, or either side carries no instance id. The last case is a client older than the field, and the listener logs that takeover with both session ids; the predecessor rule reads the claimant's instance from the request and falls back to its stored entry only where the request states none. A role already held under the claimant's **own** session id is decided on the standing claim and never on the session record, which names whichever process registered that id last: granted where that claim names this very process, granted where nobody has answered for the claim inside the listener's configured live window (`renewed_at`, which every registration of the holding process stamps) and this listener can vouch that the holder stopped, and otherwise refused the 409 naming that session, logged once with the holder's instance and the claimant's. The claim record reads the same whether its holder stopped registering or this listener failed to renew it, so that renewal arm refuses the claim, naming the state and claiming nothing rather than hand a live holder's role to a second process, in three states: while the role claim view cannot be served (`store.Registry.RoleViewErr`, the state a listener restart leaves until its first read of the bucket completes), while the copy's last whole read of the bucket is past its 2-minute bound or none has completed (`store.RoleClaimRepairReport.Err`), and while this listener's own renewal of that role for that holder failed inside the live window (`store.Registry.RenewalFailedWithin`: a claim read or write that did not answer or failed, or a registration whose store work failed before its renewal ran). The first is the bus-unavailable 503 with `Retry-After: 1`. The other two are the grant guard's own: the bus answered every read they rest on, so they get the 409 a second process gets while the holder still answers for its claim, `{"error":"envoy: the role grant guard refused the claim because this listener cannot vouch that its holder stopped renewing it: <state>","holder":…,"role":…}` with the claimant's own session id as `holder` and no `Retry-After` (`grantGuardPrefix`, `writeGrantGuardRefusal`), logged once with the arm that refused as well. It is a 409 and not a 503 because a 503 says the claim wrote nothing and may be made again, which the Legion claim boot does after a growing wait (`packages/pi-shared/src/legion-claim-core.ts`), while this refusal names the session that holds the role: both harnesses wait out a 409 that names their own session, claude-envoy for at most the live window and 10 s. The record of failed renewals is kept by role and holder session, not by process: a renewal of that claim that writes clears it, but a failure another process of the same session recorded while the claim names a process that has stopped (a restarted process whose registration or claim read failed) is cleared by no renewal, and refuses until one live window after the last failure. A relaunched process's own registrations clear no failure recorded against the claim that names the process before it, and record none while their store calls answer, so that arm stops refusing the relaunched process one live window after the last failure, inside claude-envoy's wait unless one of this listener's store calls for that session fails again more than about 10 s after the relaunched process's first claim. That record is this listener's own and a restart loses it, so the repair's bound and not the record is what bounds the harm. The arm that grants to the process the standing claim names is not gated: it rests on no renewal, and it is that holder re-claiming its own role after a listener restart. So a second process that resumed a live session's id cannot take the role that session holds, and reads `/v1/roles/{role}`'s `client_instance_id` to see which process does. A `live` holder refuses the claim atomically, a predecessor still live under another client instance among them, which gets the 409 any other live holder gets. The predecessor's entry is read from the `envoy_sessions` bucket itself, not from this listener's cache of it, and a predecessor read that did not answer is the bus-unavailable 503. The claimant's stored instance is the one in its record as the bucket stream's leader answers the read the claim's refresh of that record makes, where that record is the session's own registration, and a leader read that did not answer is the bus-unavailable 503; any other record there leaves it the entry the claimant's lookup found, the cached one where this listener's cache holds the session. A claim carrying `if_claim_revision` is conditional: it lands only while the role's claim record is still at that `envoy_roles` revision, the one `/v1/roles/{role}` reported as `claim_revision`, where `0` names a role with no claim record at all. Any other revision, a record where the claim names none, or none where it names one is `409 {error, role, holder, claim_revision}` carrying the revision the bucket does hold, and so is a claim that lost its conditional write to a claim that landed in between; no claim record is written, so the role keeps the holder the standing claim gave it. A hard claim with no `if_claim_revision` is weighed by the last-claim-wins rule alone, while a soft one with none carries a precondition the route supplies in the caller's place: the revision of the claim record the route decided on, `0` where no record stands, since the route decides on one read of that record and the write reads it again, and without the precondition two processes of one session id claiming one unheld role in the same moment were both granted it. A record replaced under such a claim is no answer for a caller that asked nothing about revisions: the route reads the claim again, decides the whole thing again on what the second read finds, and tries once more, a second mismatch answered with the same 409. A claim stating its own `if_claim_revision` is never decided again, that revision being the caller's own precondition. A write route |
| `/v1/registry/{session_id}` | GET | The authoritative answer for one session — reads through the cache to the session bucket, so a session the cache has not read yet is still found, and returns the same body a `/v1/sessions` row carries, roles from the claims included, with the session's `state`, `last_seen` and `client_instance_id`, the client process that wrote the registration, left out where the entry carries none as `/v1/roles/{role}` leaves its own out. It takes the list's selector: a session whose state is `unresponsive` is a 200 asked with `include=unresponsive`, and without it the 404 below, which names that session's `state` and `last_seen` all the same, so a caller reads `state` rather than the status code to decide whether the session ended. A live session with no interest record is a 200 with `topics` as `[]`, as the list shows it, and so is one whose id only the interest bucket refuses as a key and that the listener's interest copy holds no record for, logged at WARN naming it: Dispatch's envoy client reads a 413 or 400 here as a session that cannot exist. It refuses with 413 or 400 for an id the session bucket will not take as a key, `404 {"error":"no live session <id>", "state":…, "last_seen":…}` for a key the bucket does not hold, which is `gone`, and for an `unresponsive` session the caller did not ask for, the unreadable-interest-record 500 `/v1/interests/{session_id}` gives, and 503 with `Retry-After: 1` for a read that did not answer, the session's, its interest record's or the claims view's, all within a 3.5 s budget. `view=registration` asks instead for the stored registration alone (`listenerwire.SessionRegistration`: `session_id`, `state`, `last_seen`, `updated_at`, `client_instance_id`), read from the session bucket itself and never from this listener's cache, with no interest record and no role claims joined to it, so it answers whenever that bucket answers, and no state filter applies to it: every entry the bucket holds is a 200 carrying its record's own state, `gone` included, and the 404 is the bucket holding no record. It is what the Legion daemon's clean stop of a role whose process ended (a probe judged it gone, or a suspension's own stop ended it) reads before it deletes — the full answer's two extra reads are none of the stop's business, and either refusing would leave a dead session's claims standing to the gone horizon. Any other value of `view` is a 400 naming the selector |
| `/v1/sessions/{session_id}` | DELETE | Remove a session's registration; the session is `gone` from that moment, with no live window to wait out. A caller that must not remove a registration another process wrote names a condition, and the registration is removed only while the stored entry meets it, answered `200 {"deleted":true}` for one that is gone and `200 {"deleted":false,"reason":…}` for one that stayed. With `client_instance_id` it is removed only while it carries that id or carries none, so a departing client instance never removes the registration a later instance made under the same session id; with `if_not_registered_after` (unix milliseconds, and a value that is not a positive whole number of them is a 400) only while it was last written at or before that moment. The entry is kept when **either** condition refuses it (`session.DeleteConditions.keeps`), so naming both narrows what a delete takes and widens nothing. The Legion daemon's clean stop of a role's session, sent when its probe judged the role's process gone or when a suspension's own stop ended that process, names both at once (dispatch://INFRA-2064). Its moment is the one its own probe judged the process gone, or the one that suspension's stop returned, with nothing subtracted: on clocks that agree this listener stamped the ended process's last heartbeat before that moment, so the moment deletes it, where a stop dated earlier would read the same heartbeat as a registration written since and refuse the stop that was owed. Its instance id, read from `/v1/registry/{session_id}?view=registration` a moment before, is what makes carrying that moment undated safe: where the read answered the dead process's own entry, a relaunch's registration is refused by its own identity whatever the two clocks say, and where the read was answered after the relaunch had registered, the id names that successor and the moment keeps the registration instead. A write route |
| `/v1/sessions/{session_id}/successors` | GET | `{"session_id":…,"principal":…,"successors":[…]}`: the sessions that replaced that session, sorted and each once, `[]` when none (`handoverSuccessors`): each session the stream's handover records name as its successor (`bus.Client.HandoverSuccessors`), and each that replaced one of those in turn, however long the chain, since a message handed to a session replaced before it read it is handed on with its delivery unchanged. Successors are named only between sessions of one principal: a session is named only while its last registration names the principal the asked-about session last registered as, read from the known-session bucket's leader, so a session that registered as another principal since its claim is named no more, nor is any session only it leads to; a session whose principal no registration of this build recorded has none. `principal` is that principal, which each named session last registered as too (in the form that names the credential's kind and scope, `internal/ciphertoken/principal.go`), shown only to the caller whose verified identity is the listener's `ENVOY_DISPATCH_PRINCIPAL`, and only beside a named session: every other caller (a session's broker token, the shared token, another identity, an open `/v1`, and every caller of a listener that sets no `ENVOY_DISPATCH_PRINCIPAL`) reads `""`, and so does an answer whose `successors` is empty. A listener whose known-session bucket is not open names none, `200` with `[]`, as it hands nothing over, until its store opens the bucket; to Dispatch it adds `"read_pending":true`, which Dispatch answers 503 `ENVOY_UNAVAILABLE`, so the reply is tried again rather than refused. Dispatch accepts a successor's reply on a broker token only where the token acts for that principal. The records are those the claim route writes for a claim that names the session it replaces (see "Role delivery and exceptions" below), read by their subjects alone, one `STREAM.INFO` for each form a role takes in a subject; a finished record still names its successor while the stream keeps it. Dispatch reads it before a reply's transaction, so the session that replaced the one a `session:` attempt names may answer that attempt, a copy of which the listener handed it. A read of the stream or the bucket that did not answer within 3.5 s, the whole chain's included, is the bus-unavailable 503 with `Retry-After: 1`, never a list naming part of the chain. A broker token is not narrowed to its own session here, as the registry read is not. An edge listener reads the shared listeners' records, which its grant's `STREAM.INFO` allows, and names a successor only where the token's projects show that session, confirmed by its stored record as a row of `/v1/sessions` is |
| `/v1/legion/agents/sessions/{session_id}` | GET/PUT | One Legion session's registry entry. GET adds `live` (the session's own state in the session registry, true only while it reads `live`; an `unresponsive` session reads false and has not ended, see “Session state”), `answering` (the flag the entry's project last stated in its answering record, `project.<legion_project>`, false while the project has stated none) and `replaced_by`/`replaced_at` (the next session of its role token by `started_at`), all derived at the read, or answers `404 {"error":"unknown legion agent <id>"}`; PUT records the daemon's entry for the session, and a write moving a recorded session to another issue or role is a 409, concurrent writes included: a write claims `session.<id>` by compare-and-swap before it writes the index keys. A secrets-broker access token is refused the PUT with the 403 the project route below names, written out there. All four registry routes answer 503 naming the missing grant on a listener whose NATS user lacks the `legion_agents` grant; every other route serves. A read or write the bucket did not answer is a 503 with `Retry-After: 1`. A record the bucket holds that does not decode (`legionagents.ErrMalformedRecord`: a session's entry, an index key's, or a project's answering record) is a 500 (`listenerwire.FaultStatus`) with no `Retry-After` and `code: "malformed_record"` (`listenerwire.CodeMalformedRecord`), `envoy: the legion agent registry holds a record it cannot decode: …` naming the session, the key or the project, since asking again reads the same record: on every read that meets it, and on both entry PUTs, which read the session's stored entry before they write. The project PUT reads nothing first, so the next PUT of the project replaces an answering record that does not decode |
| `/v1/legion/agents/roles/{role_token}` | GET | `{"entries":[…],"answering":<bool>}`: a role token's sessions, newest first (the first is the current holder), `[]` when none, and `answering`, the flag the role token's own project last stated in its answering record (`project.<legion_project>`), false while the project has stated none, written out whether there are entries or not; an edge listener answers it only for a role whose issue is of one of its token's projects, and `false` for any other |
| `/v1/legion/agents` | GET/PUT | GET `?issue={KEY}`: an issue's sessions by role in workflow order, then newest first, `[]` when none. PUT: a batch of at most 256 entries and 4 MiB, the `/v1` body limit, every entry validated before the first write (400 naming the bad entry's index); a batch that fails after that names how many were written (`written`) with the failed entry's own status, a 503 to retry for a write the bucket did not answer, a 500 with no `Retry-After` and `code: "malformed_record"` for a session whose stored entry does not decode; a secrets-broker access token is refused the PUT with the 403 the project route below names, before its body is read. Every read comes from the bucket itself, never a cache |
| `/v1/legion/projects/{legion_project}` | PUT | A Legion project's answering record, `{"answering":<bool>,"updated_at":"<RFC 3339 UTC>"}`, stored as `project.<legion_project>` in the `legion_agents` bucket and answered as stored. While the flag the record last stated is true, whatever the record's age, the listener hands the messages of the project's stopped agents to `notifications.legion.<legion_project>.agents.<session>` (`handOffToLegion`). No Legion daemon writes the record yet, so until one does the listener hands nothing off. A secrets-broker access token is refused `403 {"error":"this access token acts as session <id>, and a secrets-broker access token may not write the Legion agent registry"}`, as on the two PUTs above, since such a token always names a session. A credential that names no session, such as the shared token or an identity token, is not refused. A path that is no Legion project token, a body without `answering` and an `updated_at` that is no RFC 3339 UTC time are a 400, a method other than PUT a 405, and no refusal writes anything |
| `/v1/messages/send` | POST | Send a direct agent-to-agent message. The listener reads the session store, then the known-session store (sessions whose known-session record still lives: a record lives 30 days from its last write or from the sweep's daily touch of each session of the listener's machine that is not gone). `200` with `state` `connected`, `no_receiver` or `stopped` stores the message. `409` refuses a stopped target when the request sets `connected_only`. `404` means neither store knows the session. A failed store read or unacknowledged publish returns `503` with `Retry-After: 1` (see “Send and publish answers”). The source `dispatch`, which every Dispatch send carries, is taken only from the principal `ENVOY_DISPATCH_PRINCIPAL` names, as `apiAuth` verified it, and refused `403` naming `source` from every other caller and from every caller of a listener that names no principal (`dispatchFieldRefusal`); the source `github` is refused `400` naming `source` from every caller (`publisherSourceRefusal`). Both are refused once the envelope is built, so the `listener send` line records the refused source, and before the sender limit or any read: nothing is stored and no wake is reported. An edge listener's sender rule (`403` `sender_not_session`) and a role mark's refusal answer first. So a Dispatch whose own listener names no `ENVOY_DISPATCH_PRINCIPAL`, or that presents no identity of its own (`ENVOY_ACCOUNT_TOKEN_FILE` or `ENVOY_ACCOUNT_GOOGLE_AUDIENCE`), sends no direct message through this route. A message to a session that no store of the listener knows does not take this route: Dispatch publishes it on the session's subject itself (`queueForUnknownSession`), and it still goes. The start log's `listener role marks:` line names whose sends may carry the source `dispatch` and a role mark: that principal alone, or no caller while it is unset. Only `ENVOY_DISPATCH_PRINCIPAL` may send the optional `role` field, and so `keep_for` on a send, which needs a role mark: a Legion daemon's own broker token that sends `keep_for` with no `role` is refused `400` naming `keep_for`; one whose `role` is another project's, or whose keep time is past the hour, is refused naming `keep_for` (`403`, `400`), since the keep time is read first; and one within both is refused `403` naming `role`. Other callers get `403` naming the field. If the role moves before the send, the listener can keep the message for its new live holder (`202` with `kept` and `kept_until`). With `keep_for`, a target that still holds the role but is not live counts as no live holder. With no live holder, it may hand the send to the Legion daemon and return `200` with its `recipient`, without reporting a wake. Otherwise it keeps a copy (`202`) only when the send names a `source_session` or asks for a keep time (`keep_for`). A send with neither returns `404 role_not_kept` and raises the role's wake. The corresponding publish refusal has no code. Dispatch leaves a refused message or comment mention pending and retries the same attempt. If the listener still refuses after the hour, Dispatch records the attempt as failed with the listener's reason. |
| `/v1/messages/publish` | POST | Publish an event. Required `message` becomes the human `payload_summary`; optional `payload` is distinct machine data in `payload`. A body whose `source` is `dispatch` or `github` is refused `400` naming `source`, on every topic (`publisherSourceRefusal`), since a session reads a message under either as Dispatch's or GitHub's own; nothing is published, kept or woken. Of the refusals of the topic, only those of a field that needs a role topic (`keep_for`, `connected_only`, `dispatch_post`) answer first. It takes source `dispatch` on two publishes alone, each from the principal `ENVOY_DISPATCH_PRINCIPAL` names alone: Dispatch's delivery of a post (`dispatch_post`, `refuseDispatchPost`), and a role publish that asks for a keep time (`keep_for`, `parseKeepFor`). An edge listener's sender rule (`403` `sender_not_session`) answers first. A topic the stream captures is answered once JetStream stored it, bounded to five seconds; `notifications.team.<name>` is such a topic, and each session that follows it reads the stored copy from its own consumer. That answer carries `recipients`, the sessions other than the sender whose interest row or known-session record follows the topic through a topic the filter built from its stored row holds ("Session consumers" above), and `recipients_connected`, how many of those are live; a topic no session follows that way answers `recipients` 0, and a publish taken over core NATS, which happens only where the request's read of the stream's subjects, the read that refuses an uncaptured topic, could not be made, leaves both counts out, since whether the stream stores it is unknown: absent counts mean the listener does not know them. Counting a controller notice lane reads that role's claim record from the role bucket stream's leader, within 500 ms, and a read that did not answer leaves both counts out. A publish under a Legion daemon's own secrets-broker token (`daemonCaller`) carries neither count, and the listener makes no count for it, since the daemon reads only the holder of its answer; a publish under the shared bearer is counted, since no rule there tells the daemon from the callers whose answers a session may show. The interest index answers the count's match for every machine in one walk (`store.Registry.MatchAllMachines`), so the count's work follows the topic's followers and does not grow with the number of machines (`recipientCounts`). A role topic is forwarded to its live holder's agent subject and answered once the stream stored that forward, or with a 504 after four seconds (see "Role delivery and exceptions"). Any other `notifications.` topic that neither the deployed stream nor this build captures is refused `400` by name, since no session would receive it. A topic this build stores that the deployed stream does not capture, as during a hub move's quiesce, is sent nowhere and answered the 503 below that says the message was not sent, with `Retry-After: 1` (`bus.ErrSubjectNotDeployed`), once a read of the stream's subjects made for the request confirms the stream does not capture it: the caller may send it again later. A topic under `notifications.dispatch.` or `notifications.github.` is refused `400` with an error that names the lane, under any other source, and nothing is published; an edge listener refuses every topic but its projects' role subjects before that, with `403` `topic_not_published` (`edgePublishRefusal`), so a session at the edge gets that answer for these lanes: Dispatch and the listener that receives GitHub's webhook publish those lanes straight to NATS, and no grant refuses a caller of this route on the listener whose own user holds the lane. An agent topic (`notifications.agent.`) is refused `400` too, since a direct message goes through `/v1/messages/send`; so is every Legion wake subject, `notifications.legion.wake` and `notifications.legion.<token>.wake` for any one token, a wildcard included, in each of its forms (`contracts.TopicForms`, `bus.IsLegionWakeSubject`), with an error naming the subject, since only the listener publishes a wake ("Wake subjects" below), and the edge's `403` answers it first; and so are the listener's own lanes (`notifications.envoy.kept.`, `notifications.envoy.resume.` and `notifications.envoy.takeover.`), each by name. A publish of a captured topic the bus did not serve, and a role-holder read at a role send's first resolution that did not answer, are both the 503 below rather than a 500. |
| `/healthz` | GET | Health check (always available, even during startup); its bus checks answer within 3 s, except that `SubOK`, read after its flush, can wait out a handshake of the listener's connection that begins after the flush, and `CoreSubOK`, read on the role lane's own connection, which no flush precedes, can wait out a handshake of that connection while the lane still reads connected, including one that began before the flush, while `Connected` reads the flag the connection's events keep and answers at once, and a rebuild of the KV watches that has not succeeded for a minute after a reconnect is `200 degraded` naming the `KV watch rebuild` - not a refusal, which would take the probes' only listener out and replace it with one that rebuilds into the same failure on empty caches, so the state pages through the `<N>-reconnect-hooks-stalled` alarm instead - while a rebuild that fails and is run again under that minute leaves the answer it had (see “Webhook and health check bounds” below). The healthy answer, and every degraded one that keeps its fields, carries `role_claim_repair`: `completed_at` (RFC 3339, UTC) and `age_seconds` of the role claim watcher's last whole read of the role bucket, both `null` before one completes, `bound_seconds` (120, `store.RoleClaimRepairBound`), and `put_back` and `took_out`, the claims that read put back into the copy and took out of it. A read older than the bound is `200 degraded` naming `role claim repair unavailable`, never `503`, and `GET /v1/sessions` still answers `200` from the copy then |

## Session state

A session is `live`, `unresponsive` or `gone`, computed from its registration record's `UpdatedAt`
and from nothing else — never from whether a cache, a list or the bucket's key set holds it:

| State | Rule |
| --- | --- |
| `live` | It registered within `ENVOY_SESSION_LIVE_WINDOW` (a Go duration, default 5m) |
| `unresponsive` | Its last registration is older than the live window and newer than `ENVOY_SESSION_GONE_HORIZON` (a Go duration, default 1h). It is not dead: it keeps its role claims and its issue claims, a message sent to it is stored and reaches it when it answers again, and nothing starts a replacement for it |
| `gone` | Its last registration is older than the gone horizon, or the registry holds no record of it |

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
(`Get`, `Lookup`, `LastSeen`, and `Refresh` and `RefreshFromLeader`, which answer through `Get`),
`List` without the option, and so every decision that acts on a session being live or gone, such
as a role resolution (`roles.ResolveHolder`), a send's recipient state or a reaper.

Every list row, every one-session lookup, every send or publish refusal that names a session and
every role answer carries that session's `state` and `last_seen`. Only the rows of
`GET /v1/sessions` keep the stale episode's moment above; every other answer judges the session at
the current time. So during an episode `GET /v1/registry/<id>`, a role answer's `holder_state`,
`last_seen` in a 404 and a Legion agent's `live` field can call a session `unresponsive` that
`GET /v1/sessions` still lists `live`. A role answer names the holder's
state as `holder_state` and says, with `claim_released`, whether that answer released the claim;
it is always `false`, because no answer releases one. `GET /v1/roles/<role>` also carries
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
(above), and by an edge listener's registration releasing a claim of another project's role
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
a `grant_id` it draws at random, which renewals and the adoption carry over, so once every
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
horizon. A Legion role whose agent process exits is `gone` at once rather than at the end of the
live window, so its successor's soft claim takes the role without waiting the window out; a soft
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

## Send and publish answers

`POST /v1/messages/send` resolves its target from the session store, not from this listener's
cache of it: the cache answers a hit, and a miss is read through to the `envoy_sessions` bucket
within one second (`liveSessionEntry`, `cmd/listener/role_holder.go`), the same direct get the role
paths already make. That read and the publish share one 3.5 s budget taken from the caller's own
request context, so a store or a bus this listener cannot reach is answered inside the caller's
attempt:

| Outcome of the attempt | Answer |
| --- | --- |
| The store holds an entry within the gone horizon, and the connection probe of the session's relay subject was answered, met silence or failed any other way, or was not made because the entry records no consumer delivery | `200`, `state` `connected`, `recipient_state` `live` or `unresponsive` by the entry's age and `last_seen` the entry's; the message is stored. A probed entry that advertises no delivery mode gets the next row instead |
| The store holds an entry within the gone horizon that records consumer delivery and advertises no delivery mode (`capabilities` empty), as a Claude Code terminal does while no mod is connected to it, and the probe passed as in the row above | `200`, `state` `no_receiver`, no `recipient_state` and `last_seen` the entry's; the message is stored. The session runs, but nothing writes the message into its conversation now, so the answer does not say `live`. It gets the message from its own consumer if it takes messages within 72 hours. Only a send whose frame names no `delivery.mode` gets here; one that names a mode is the `403` below. `connected_only` does not refuse it, and it raises no wake |
| The store holds an entry within the gone horizon, and the probe met no responders | `200`, `state` `stopped`, `recipient_state` by the entry's age and `last_seen` the entry's; the message is stored |
| The store has no entry within the gone horizon (`nats.ErrKeyNotFound`, or an entry past it), the Legion agent registry names the session, and the session's project last stated `answering: true` (`handOffToLegion`, `cmd/listener/legion_handoff.go`) | `200`, `recipient` the session, `recipient_state` `gone`, an empty `state` and no `last_seen` (`handedOffSendResponse`); the message is stored for no session, and the listener raises no wake report. The listener hands the message to the stopped Legion agent's daemon on `notifications.legion.<legion_project>.agents.<session>`, and that daemon decides whether the message wakes the agent. This row applies only while the session's project answers. While it applies, it takes precedence over four rows below, each of which a target with no entry within the gone horizon can get without the hand-off: the known-session row, the `404` row, the `403` row for the frame's `delivery.mode`, and the `503` row for an agent subject that the deployed stream does not capture (`bus.ErrSubjectNotDeployed`). While the deployed stream does not capture the hand-off subject itself, as when a hub move's quiesce narrows `notifications.legion.>`, as a read of its subjects made for the hand-off's publish confirms, the hand-off sends nothing (`bus.Client.PublishRetained`), and the send gets the not-sent `503` row below, recorded `subject_not_deployed`, which costs the sender nothing; the same send, made again, is handed off once the stream captures the subject again, which its own read finds. The listener decides the hand-off before it reads the known-session record (`sendHandler`). A `connected_only` send, a body that carries `"handoff": false` and a send whose `source` is `envoy` are never handed off |
| The store has no entry within the gone horizon (`nats.ErrKeyNotFound`, or an entry past it), and the known-session store holds a record of the session | `200`, `state` `stopped`, `recipient_state` `gone` and `last_seen` the entry's for an entry past the horizon, else the later of the final heartbeat the listener remembers of the session (two hours, `session.LastSeenMemory`) and the record's `last_seen`, which the session reaper sets to the session's last heartbeat before it deletes the entry (`stoppedLastSeen`); the message is stored, and the session gets it from its own consumer if it runs again under the same id within 72 hours |
| The target is stopped (either `stopped` row above) and the request set `connected_only` | `409 {"error":"the session is stopped"}`, recorded `session_stopped`, with nothing stored. No other state is refused |
| Neither store knows the session (no entry within the gone horizon and no record, which also covers a session id no session can register under) | `404 {"error":"no live session <id>"}` |
| The store read did not answer (its second ran out, or the read failed any other way) | `503 {"error":"envoy: the message bus did not answer: <reason>"}` with `Retry-After: 1` |
| The target's entry, or for a target with no entry its known-session record when that record carries capabilities, does not advertise the frame's `delivery.mode`, or that mode cannot be read unambiguously | `403` naming the session, and the mode when it could be read |
| The request body is longer than 4 MiB, the `/v1` body limit | `413 {"error":"body too large: the limit is 4194304 bytes (4 MiB)"}`, recorded `too_large`, with nothing read past the limit and nothing stored (see “Request body limits”) |
| The route-built envelope exceeds the max payload its connection advertises (`refuseTooLargeToPublish`), or the final publish is refused as too large (`bus.ErrTooLarge`) | `413` naming the size against the server's max payload, with no `Retry-After`, recorded `too_large` |
| The publish is refused for its subject or key (`bus.ErrRefused`) | `400` naming the refusal, with no `Retry-After` |
| The stream refuses the publish because it holds its byte limit (`bus.ErrStreamFull`) | `503 {"error":"envoy: the message bus refused the message because its stream is full: <reason>"}` with `Retry-After: 1`, recorded `stream_full` |
| The stream answers the publish as a duplicate of another request's copy (a repeat under the same key), and the listener reads that copy back at the sequence the verdict named | `200` as the rows above, with `duplicate: true` and an answer read from the stored copy (`publishHeld`, `cmd/listener/stored_copy.go`): the copy's envelope whole (its `event_id`, `issued_at` and body) to the request's own copy and to the copy's own sender (the same `source` and the `source_session` the copy names, and, where the request presents a broker token, the session it proves; a copy that names no session is whole only to its own request); to anyone else, where the request names `Envoy-Reads: key-taken` (`listenerwire.ReadsHeader`), only the copy's `event_id`, times, `topic`, `dedupe_key` and `expects_reply`, and otherwise the envelope the listener built for the request (`requestSender.answer`); the record line names the copy's `event_id` and the request's own sender; a verdict on a resend (`bus.StoredAck.Resent`: the bus's own after the connection's loss took the first send's answer, or one `publishPastInProcess` made after an unanswered send was refused as still in process) that names this request's first send is answered as a new copy, with no `duplicate`; a role send's repeat from a session that has since taken the role, which forwards nothing, is answered from the forward this listener's record names for the earlier holder for the same request (`settledBeforeForward`): the record is the listener's own and lasts 10 minutes; a repeat after that or on another listener answers its own new envelope |
| The stream answers the publish as a duplicate, and the copy cannot be read back: the read fails or does not answer, the verdict names sequence 0, or that sequence no longer holds a copy with the request's dedupe key | `503 {"error":"envoy: the stream already knows this message's id, and no stored copy of it was read: <reason>"}` with `Retry-After: 1` and no envelope, recorded `stored_copy_unreadable`, and with `"code":"maybe_stored"` where an earlier send of the same publish went unanswered (`bus.ErrUnacknowledged`); the same request again gets the copy once it can be read |
| The server denies the publish under this listener's own grant (`bus.ErrPublishDenied`) | `403 {"error":"envoy: the message bus denied the publish under this listener's own permissions: <reason>"}` with no `Retry-After`, recorded `publish_denied` (below) |
| NATS was reconnecting and the publish waited for the connection until the budget ended (`bus.ErrReconnecting`) before it sent anything | `503 {"error":"envoy: the message bus did not answer: <reason>"}` with `Retry-After: 1`, whose reason says `bus: NATS is reconnecting`; nothing was sent, and nothing is sent later |
| The publish was sent and no acknowledgement arrived: the budget ended first, or the connection's loss took the answer and the resend's too, or came too near the budget's end for a resend (`bus.ErrUnacknowledged`) | `503 {"error":"envoy: the message bus did not answer: <reason>","code":"maybe_stored"}` with `Retry-After: 1`. A send whose answer the connection's loss took on a running client is sent again under the same `Nats-Msg-Id` once the connection is back (`bus.Reconnected`), so the stream keeps one copy, and the route answers that resend's acknowledgement, marked `Resent`, as the rows above. A retry under the same event-naming key answers the stored copy with `duplicate: true` if the first send landed, or stores the first copy otherwise. The failed send does not increment `envoy_sends_unresponsive_total`; its retry increments it only for a successful nonduplicate send to an unresponsive session |
| A clustered stream refuses the publish because an earlier publish under the same message id is still in process (`bus.ErrDuplicateInProcess`) | The listener publishes again every 50 ms until the stream names the earlier copy, and answers that copy as the duplicate rows above do (`publishPastInProcess`, `publishHeld`); a request whose budget ends first gets `503 {"error":"envoy: an earlier attempt of this message is still being stored: <reason>","code":"maybe_stored"}` with `Retry-After: 1`, recorded `earlier_attempt_in_process`, which costs its sender nothing unless a send of its own went out unanswered |
| The deployed stream does not capture the subject the send is published on, a subject this build stores, as during a hub move's quiesce, as a read of its subjects made for the request confirms (`bus.ErrSubjectNotDeployed`; a read that cannot be made refuses nothing): the target's agent subject; for a send the hand-off row above takes, the hand-off subject `notifications.legion.<legion_project>.agents.<session>`; or, for a send marked with a `role` that the listener keeps for the role's next holder (`202` with `kept`, in the route table above), the role's kept lane `notifications.envoy.kept.role.<role>`, which the listener asks of the bus before it reports the role's wake (`keptLaneRefusal`), so a refusal found then reports no wake | `503 {"error":"envoy: the message was not sent, and may be sent again later: <reason>"}` with `Retry-After: 1`, recorded `subject_not_deployed`, with nothing sent or stored, and no charge to the sender; the prefix is `MESSAGE_NOT_SENT_PREFIX` in `packages/contracts`, which `envoy-client` reads as a message nothing stored, so the caller may send it again later; a keep on the role's kept lane that no such read confirms, whose publish then reaches JetStream because the listener holds its NATS connection or gets it back within the keep's 2 s, where no stream answers it (`keepUnanswered`), is instead the next row's `503` that says the message bus did not answer, with `Retry-After: 1`, recorded `bus_unavailable`, with nothing stored and no charge to the sender, its wake included; a keep made while the listener has no NATS connection for the whole of the keep's 2 s sends nothing, whatever the stream captures, and is the `503` that says the message bus did not answer, with `Retry-After: 1`, with its wake charged |
| Any other publish failure | `503` with the prefix `envoy: the message bus did not answer` and `Retry-After: 1`, carrying the bus's own reason |
| Before the store read, the sending agent session's count under the operator's sender limit holds no message (below) | `429` with `Retry-After`, recorded `sender_rate_limited`, with nothing read, reported or stored |

After local validation and authorization, both routes measure the route-built envelope's encoded JSON, with the `Nats-Msg-Id` header a stored publish carries where the envelope earns one, against the server's max payload (`bus.Client.TooLargeToPublish`).
The last limit their bus client observed is only a prefilter: an envelope within it, or any envelope while no limit is known yet, is not refused there.
An envelope past that cached limit is refused only when a read of the advertised limit of the connection the client is connected over answers and finds it past that limit, which the `413` names.
That read waits for nats.go's connection lock until the route's deadline, or until `ConnLockWait` (100 ms) after it starts when that comes later, so a free lock answers even a request whose deadline has expired.
A cached limit refuses nothing by itself; a cache left too low by a reconnect or an INFO update, a read that does not answer because a reconnect or a write holds the lock, and a client with no connected connection give no `413` there, and the route goes on to its usual answers.
The check sends nothing, and an envelope it refuses is refused before the sender limit or any bus request.
On the publish route, it follows arming the bus-work budget, whose deadline bounds its read, and precedes reading the deployed stream's subjects.
It measures only the envelope built so far, not the sender stamp or a keep's headers added later; the size check before each send (`checkEnvelopePayload`) still refuses what crosses the limit with them, and what the early check let through.

A target whose entry the store holds within the gone horizon is resolved whatever its state, so a
send to an `unresponsive` session is published to its inbox and waits there for it. The `404` is
only a target with no entry within the gone horizon and no known-session record; it reports that
target's `state` as `gone`, and its `last_seen` while the registry still remembers it (two hours
past the last registration, `session.LastSeenMemory`), so a caller never reads a refusal as the end
of a session that is merely quiet. A listener whose known-session store does not answer (no store,
a bucket its grant does not open yet, its first read not complete, or a copy past its stale bound)
holds no records, so a target with no entry within the gone horizon gets the `404` there, and one
whose entry stands is still judged by its probe, as above.

`POST /v1/messages/publish` answers the publish of a topic the stream captures that failed, and a
role send's first role-holder resolution that did not answer, exactly the same way; that
resolution (the claim read and the holder's session read; it writes nothing to the role bucket, so
a holder it finds past the live window keeps its claim) runs
inside the same 3.5 s budget, and one the budget runs out on is that 503 too, naming the call that
did not answer.
Its 400s and its 403 for a denied publish are unchanged.
An envelope past the limit its connection advertises gets 413 before role-holder resolution when the early size check's read of that limit answers, as described above.
Its role 404s
(`unclaimed`, `holder_lapsed`) keep their bodies, and a role send gives one only when the listener
kept nothing: the request sent `keep: false`; the role's token is one `roles.Valid` refuses, which
no claim can ever name; or the keep itself failed, also a keep whose publish went out and was
never acknowledged, which may have stored the copy. A role send whose message the
listener kept answers `202` instead, both for a role nobody claims and for a claim whose holder
is not live. Two failed keeps are no such 404. A keep the bus refuses before it sends anything,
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
wake reported before the keep included (`roleSend.keepNotSent`, `senderCharge.keepFailed`),
unless an earlier forward of the same send failed with no refusal, which may have stored the
message, so the send costs one (`sendToRole`). A keep made while the listener has no NATS
connection for the whole of the keep's 2 s is neither: its publish waits for a reconnect and sends
nothing, whatever the stream captures, and it is a keep that failed, the 404 above with its
refusal exception, whose wake costs the sender one. A role topic's send then runs on within its own
4 s and answers its 200, 202, 403 `capability` or 504 as "Role delivery and exceptions" says.

A publish the server denies under this listener's own grant (`bus.ErrPublishDenied`) is the
table's `403` on either route. A publish on either transport can be denied this way: a core
publish reads the denial from the connection's last error across its flush (`confirmPublished`,
`internal/bus/confirm.go`), and a JetStream publish, which the stream acknowledges with nothing
when the server refuses it, reads the violation the server reported under its own subject
(`deniedPublish`, `internal/bus/denials.go`). So a topic the stream captures is answered that 403
too, and so is `POST /v1/messages/send`, which publishes `notifications.agent.<id>` over
JetStream. That is a change for a client: such a publish and such a send were the retried `503`
with `Retry-After: 1` before, and are now a `403` with none, which
`packages/envoy-client/src/transport.ts` does not retry (it retries every status at or past 500 and
none below it).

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
by the rate, up to the burst. It is the listener process's own, so each replica keeps its own
count and a restart fills each count again. The sender is the session a secrets-broker token
proves, else the request's `source_session`. Only a message whose `source` is `agent` or absent
and that has a sender is counted. So a message of Dispatch (`dispatch`) or of Envoy itself
(`envoy`) is not counted, and neither is the Legion daemon's notice, which names no sender. The
check comes after the request's own checks, the publish route's `ReachesNoSession` 400 included,
and before the route reads a session, resolves a role, reports a wake or stores anything
(`senderLimit.admit`).

A message that finds its count at 0 is answered `429`, recorded `sender_rate_limited`, and the
listener stores it nowhere, keeps it for no later holder of a role and reports no wake for it
(`requestRecord.refuseSenderRateLimited`). `Retry-After` gives the whole seconds, rounded up and
at least 1, until the count holds one message again (`ratelimit.Keyed.WaitAt`). The JSON body
holds `reason: "sender_rate_limited"`, `retry_after_seconds` (the same seconds),
`messages_per_minute`, `burst`, and an `error` that is the sentence `Your sending is rate limited.
This message was not sent. This listener lets one session send <rate> messages a minute and
<burst> at once. You can send it again after <seconds> seconds.` with the values filled in. Where
a value in the sentence is 1 its noun is singular: `1 message a minute`, `after 1 second`. No
client sends such a message again by itself (`packages/envoy-client/src/transport.ts` retries
nothing below 500). The one exception is the Legion stall notice: its sender waits the seconds
and sends it again, at most 3 times (`packages/pi-legion/src/stall-evidence.ts`). This is not the
429 of the broker token check, `too many access tokens checked from this address`, whose log
line's reason is `rate_limited`.

A counted message costs its sender one where the route stores it, may have stored it or reports
a wake for it, whatever it answers (`senderCharge`). So a send to a target with no entry costs
one once the route reports its wake. A message the route hands to a stopped Legion agent's daemon
(`handOffToLegion`) reports no wake and costs what the hand-off's own publish stored, by the rule a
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
costs one for a forward the stream confirmed, also one it answered as a duplicate. The listener does
not tell a `504` that forwarded nothing from one whose forward the stream may hold. A `503` after
the listener sent the message to the stream and the write's acknowledgement did not arrive in time,
or the connection's loss took it and the resend's too, costs one too (`bus.ErrUnacknowledged`,
`senderCharge.published`), since the stream may hold it. The send and topic-publish routes answer
that `503` with `code: "maybe_stored"` and `Retry-After: 1`, as the route table above states.
A refusal before any store or wake report, such as a `400`, `403`, `413` or a `503` before the
listener sent anything, one while it waits for NATS to reconnect among them, costs nothing. A
repeat the listener recognises costs nothing too: the stream's `duplicate` answer to a send or a
topic publish, and a role send's repeat of a kept copy (`keptRoleCopy.repeat`) or of a forward in
the route's own 10-minute record. So does an echo, a role message from the session that holds the
role. A `duplicate` that answers a resend (`bus.StoredAck.Resent`) is no such repeat, since the
first send may have stored the copy it names, so it costs one: the bus's own resend after the
connection's loss took its first send's answer, and a publish the listener makes again after an
unanswered send was refused as still in process (`publishPastInProcess`). A keep's own unanswered
send may have stored the copy a later duplicate names, so the keep reads that copy's event id
before it calls it a repeat. A role send's echo, repeat or `403` costs nothing only while the send
has made no forward. After an earlier forward
of the same send it costs one, as any answer then does, since that forward may have stored the
message. A repeat that finds the count at 0 is refused as a new message is, because the check
comes first.

A role-holder read that did not answer, within its cap or the 3.5 s budget, is the bus-unavailable
503 above with `Retry-After: 1`, naming the call, on the publish route and on
`GET /v1/roles/<role>` alike, and a key NATS refuses keeps its 413 or 400. On both routes a
claim record no read can decode (`store.ErrMalformedRoleClaim`: one naming no holder, or JSON that
is not a claim) is `500 {"error":"envoy: the claim record of role <role> is unreadable: <reason>"}`
with no `Retry-After` (`writeRoleClaimUnreadable`), recorded `role_claim_unreadable` on a publish:
the bus answered, and a retry reads the same record. One resolution is one claim read: neither
route retries, because a holder that stopped answering keeps its claim and there is no release for
a second read to see past. `store.Registry` bounds that claim read by the caller's context itself
(`RoleClaim`), since nats.go's KV calls take none.

A send and a publish stamp the envelope's `sender` from the sender's interest record and session
entry (`senderStamp`, `cmd/listener/api.go`), whose cache misses are read through to their buckets
within one second of the same budget (`senderStampReadTimeout`; `store.Registry.Get` bounds the
bucket read alone, so a cache hit answers in the caller's goroutine). The `machine` and `cwd` are
the interest record's, and the session entry's where that record is not found or not read, since
each registration writes both; a sender whose entry is not read either, from this listener's cache
or from the bucket within the same window, gets neither. The stamp is only enrichment: a read that
does not answer leaves it the session id and what this listener's session cache holds, and the
publish that follows meets the same silent bus and answers the 503 above inside the caller's
attempt. The stamp's `roles` are the roles whose claims name the sender, from the claims view the
session routes read; a view that is not complete (`store.ErrRoleViewNotReady`) leaves them out,
and the send goes on.

A publish whose caller's context has already ended puts nothing on the wire; on these two routes it
is answered the 503 above, with one exception. A publish that reads the connected server's payload
limit before its send and before its context check (`checkEnvelopePayload`, `internal/bus/nats.go`)
is answered the 413 above (`bus.ErrTooLarge`) when that read answers and the envelope is past that
limit. A fitting envelope, or one whose limit read did not answer or reported no limit, is answered
the 503. A role send's forward, published as a core message whose reply carries
the stream's acknowledgement, checks its context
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
The record contains no credential or message content.
The `event_id` of an accepted repeat is the stored copy's, whatever its answer carries.
The `holder` field names a holder where the role topic resolved one.
The `outcome` for a handler response is one of `accepted`, `invalid_request`, `too_large`,
`bus_unavailable`, `stream_full`, `stored_copy_unreadable`, `earlier_attempt_in_process`,
`subject_not_deployed` and `sender_rate_limited`, plus `no_live_session` for send,
`session_stopped` for a `connected_only` send whose target is stopped and for a `connected_only`
role publish or role-marked send that no live session takes, `capability_refused` for send and a role send,
`publish_denied` for send and publish alike, since a publish on either transport can be denied,
and `role_unclaimed`, `role_lapsed`, `role_claim_unreadable`, `forward_unsettled`,
`forward_key_conflict` and `delivery_failed` for publish.
An unconfirmed forward whose window ends while it is still in process is `earlier_attempt_in_process`.
A kept role message records `accepted` because the listener answers 202.
`role_unclaimed` and `role_lapsed` name sends that the listener could not keep or deliver.
`role_no_source_session` names a publish or role-marked send that named no source session and was not kept.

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
| `skipped` | Nothing to deliver: the session's own consumer holds the message and the relay of that consumer delivers it, a message on a session's agent subject that the session's consumer took (read at the delivery after the listener's hold) or that no consumer of the session holds, the durable's subject matches no session of this machine, or a role message would echo back to the session that holds the role |
| `dedupe` | A repeat the dedupe cache recognised as already delivered, or the attempt cache as already attempted |
| `kept` | A role message no live holder could take, kept for one hour for the next session to hold the role live, and dropped at the end of that hour if none does |
| `failed` | The delivery, the role forward, or the delivery-mode guard before either, failed |
| `handed_off` | A message the listener handed to a stopped Legion agent's daemon instead of a session: a message on the agent subject of a session with no record (`offerAgentDeliveryToLegion`), and a role publish whose role has no live holder (`roleSend.noHolder`) |
| `wake_reported` | A message on the agent subject of a session with no record, or one the listener held for the session's consumer that the consumer did not take, once the stream stored the session's wake report, both its copies where the session's project is known ("Wake subjects" below), and the listener acknowledged the message. A report the stream never stored is the WARN `listener agent wake not stored`, which no label counts |
| `unresponsive` | A message on a topic that an `unresponsive` session's interest row names, which `envoy_fanout_unresponsive_skipped_total` counts too: nothing is pushed to that session and nothing failed, since its own consumer holds the message and its relay delivers it when the session answers again |
| `wake_left_to_shared` | A message an edge listener's durable delivers on the agent subject of a session with no record: the edge's grant may not publish the wake topic, so it reports no wake and acknowledges the message, and the shared listeners, which read the same message from their own durables, report the wake when no listener holds the session's interest row |

`envoy_delivery_duration_seconds` carries the same label for the attempts it times.

## Delivery and traffic series

These series count what each delivery to a session came to, from the frame the listener sends to the session's receipt, and the registrations the listener refused.
They also count each message the notification stream stores, once, with its recipients and its size ("Recipients of a stored message", below), and the acknowledgements, the floor and the messages the floor passed of each service durable ("Service durables", below).
They also count the traffic of the listener and the other Envoy programs that store or call: webhook deliveries, registrations and sessions, role sends, relay replies, logical publishes and each program's JetStream API requests ("Labels kept whole" and the sections after it, below).
The listener (`cmd/listener`) serves its series on `/metrics`, and the delivery probe (`cmd/envoy-probe`) serves its own on the address `ENVOY_PROBE_METRICS_ADDR` names.
Dispatch (`cmd/dispatch`) serves its acknowledgement series on its own `/metrics`.
Dispatch serves its logical publishes and its JetStream API series there too, and Dispatch's `redeliver-webhooks` mode, envoy-mcp (`cmd/mcp`) and natstail (`cmd/natstail`) serve their JetStream API series on a `/metrics` of their own ("JetStream API requests", below).
No label holds a session id, a role name, a topic or a hook URL: each label below, except `envoy_listener_durable_outcomes_total`'s `delivery_status` and the labels kept whole ("Labels kept whole", below), takes its values from a fixed list in code, which holds `other` for a value outside it, and a counter with such a label serves each value of its list at 0 from the program's start.
There are two exceptions: the JetStream API counter bank's counters, which serve each combination from its first count in the lifetime ("The counter bank", below), and a series with labels kept whole, which serves each tuple of its whole values from that tuple's first count ("Labels kept whole", below).
A fleet reading adds the listeners' counters and each gauge the table reads by "sum", and takes the largest of each gauge it reads by "maximum".
The committed totals `envoy_stream_messages_uncounted_total`, `envoy_service_durable_floor_passed_messages_total` and `envoy_service_durable_uncounted_total` are the exception to both rules.
Each is one count of the stream, which every listener that holds its committed record serves, so a fleet reading takes its largest value and never adds them, and only among the listeners that serve the newest record: for U, the newest census baseline time ("Reading the census", below); for the two floor totals, the newest floor epoch start ("Service durables", below).
A listener serves these totals and the two census baseline gauges only from a committed record it holds, and serves no sample, not 0, before it holds one.
A listener that may not run the census ("The counting listener", below) serves no `envoy_stream_` series, and no `envoy_service_durable_` series but the acknowledgements.
A reading takes the JetStream API counter bank's series per process lifetime, between two cuts of that lifetime ("The counter bank", below).

| Series | Program | Type | Labels and values | What it counts | Fleet reading |
| --- | --- | --- | --- | --- | --- |
| `envoy_session_delivery_outcomes_total` | listener | counter | `outcome`: `sent`, `received`, `done`, `nak`, `redelivered`, `refused`, `expired`, `dead_letter`, `gap` | each outcome of a session relay's delivery, counted once by the relay that owns the frame ("Outcomes", below); `received` is the delivered count | sum |
| `envoy_session_delivery_refusals_total` | listener | counter | `reason`: `too_large`, `not_in_project`, `project_not_held`, `ambiguous_key`, `prototype_key`, `dispatch_project_unread`, `answer_unknown`, `other` | each `refused`, by the reason of its first refusal | sum |
| `envoy_session_delivery_expiries_total` | listener | counter | `reason`: `kept_hour`, `stream_removed`, `session_gone`, `other` | each `expired`, by its reason ("Expiries", below) | sum |
| `envoy_session_delivery_handover_receipts_total` | listener | counter | none | first receipts of a relay at or below its boundary H ("Receipts and the boundary", below) | sum |
| `envoy_session_delivery_open_receipts_total` | listener | counter | none | receipts a relay took and saw no completion for, counted when the relay ends; a run that a new run replaces adds nothing | sum |
| `envoy_session_delivery_open_receipts` | listener | gauge | none | the open receipts of this listener's relays now | sum |
| `envoy_session_relay_moves_total` | listener | counter | `kind`: `machine`, `binding`, `other` | relay starts that take a session over from another listener ("Moves", below) | sum |
| `envoy_session_delivery_awaiting_receipt` | listener | gauge | none | distinct stored messages framed to a session with no receipt yet | sum |
| `envoy_session_delivery_owed_oldest_seconds` | listener | gauge | `recipient_state`: `live`, `unresponsive` | the age of the oldest stored message a run owes with no completion, by the state of the session it is owed to | maximum |
| `envoy_session_delivery_presence_backlog` | listener | gauge | none | owed messages waiting for a presence read ("The presence observer", below) | sum |
| `envoy_registrations_refused_total` | listener | counter | `cause`: each cause of "Registration refusals", below, and `other` | each refused `POST /v1/interests/subscribe`, once, where its answer is written | sum |
| `envoy_sessions_without_consumer` | listener | gauge | none | sessions whose relay on this listener found no consumer and that have not registered since ("Consumers and restarts", below) | sum |
| `envoy_session_consumer_missing_total` | listener | counter | none | each time a relay on this listener finds no consumer for its session | sum |
| `envoy_session_consumer_restarts_total` | listener | counter | `reason`: `redeliver`, `lost`, `repair`, `other` | each recreation of a session consumer, by its reason | sum |
| `envoy_listener_durable_outcomes_total` | listener | counter | `delivery_status` (above) | the outcome for each recipient of the machine durable's deliveries and of role sends, not a receipt | sum |
| `envoy_stream_messages_stored_total` | listener | counter | `family`: each family of "Subject families", below | each stored message the census counts, once, by the family of its subject | sum |
| `envoy_stream_message_recipients` | listener | histogram | `family`; `kind`: `session`, `role`, `service_durable`, `other` | the distinct eligible recipients of each stored message the census counts, observed once for each of `session`, `role` and `service_durable`, 0 included; `other` is the fixed list's value for a kind outside it and is never observed ("Recipients of a stored message", below) | sum of the buckets |
| `envoy_stream_message_recipients_max` | listener | gauge | `family`; `kind` | the largest recipients observation of the last 2 minutes, 0 for a window with none ("Maximum gauges", below) | maximum |
| `envoy_stream_message_size_bytes` | listener | histogram | `family` | the stored size of each stored message the census counts: its subject, headers and data; the histogram's count is the count of stored messages a reading takes | sum of the buckets |
| `envoy_stream_message_size_bytes_max` | listener | gauge | `family` | the largest stored size of the last 2 minutes, 0 for a window with none | maximum |
| `envoy_stream_messages_uncounted_total` | listener | counter | none | U, the census record's committed count of stream sequences the stream removed before the census read them ("Each batch", below) | maximum across the listeners that serve the newest baseline time, never the sum ("Reading the census", below) |
| `envoy_stream_census_baseline_sequence` | listener | gauge | none | the stream sequence at which the committed record's count starts (`baseline_sequence`), served with U from one snapshot | one value for each baseline: a new value names a new baseline |
| `envoy_stream_census_baseline_timestamp_seconds` | listener | gauge | none | the UTC wall-clock time at which the census wrote the committed record's baseline (`baseline_written_at`), served with U from one snapshot | as the baseline sequence |
| `envoy_stream_census_resets_total` | listener | counter | none | each new count the census starts after it lost its record, counted by the one listener whose new record wins ("A new baseline and a lost record", below) | sum |
| `envoy_stream_census_pending` | listener | gauge | none | the census's own backlog on its durable `envoy-stream-census`: the messages it has not delivered and those it delivered and holds unacknowledged, a batch held not ready among them | maximum |
| `envoy_stream_census_list_reads_total` | listener | counter | none | each read of the stream's consumer list the census makes, every `ENVOY_STREAM_CENSUS_LIST_INTERVAL` | sum |
| `envoy_service_durable_acknowledgements_total` | listener, Dispatch | counter | `durable`: the values of "Service durables", below; `outcome`: `acked`, `terminal`, `other` | each acknowledgement a program sends for a durable of its own, when it sends it, as `acked`, and each message a term or the delivery limit ends, as `terminal`: the listener counts `listener`, and Dispatch counts `delivery-events`, `delivery-jobs` and `legion-state-events` | sum |
| `envoy_dispatch_intake_give_ups_total` | Dispatch | counter | `durable` | each envelope Dispatch's intake acknowledges after `headWriteMaxDeliveries` deliveries, which counts as `acked` too | sum |
| `envoy_service_durable_floor_passed_messages_total` | listener | counter | `durable` | the committed total of stored messages, matching the durable's filter, that the advances of its acknowledgement floor passed: no count of acknowledgements ("Service durables", below) | maximum for each `durable` among the listeners that serve the newest epoch start, never the sum |
| `envoy_service_durable_uncounted_total` | listener | counter | `durable`; `reason`: `unread`, `bound`, `recreated`, `other` | the committed total of messages the floor counting could not count, by reason | maximum for each `durable` and `reason` among the listeners that serve the newest epoch start, never the sum |
| `envoy_service_durable_floor_epoch_start_seconds` | listener | gauge | none | the UTC Unix time at which the committed floor checkpoint's epoch began, served from the same snapshot as its totals | the newest value across listeners names the epoch whose totals a reading takes; a changed timestamp starts a new count with unknown coverage before it |
| `envoy_service_durable_pending_sequences` | listener | gauge | none | the matching sequences the census holder keeps pending for the floor counting; with the spans of counted sequences, at most 1,000,000 ("Service durables", below) | per listener, against that bound |
| `envoy_service_durable_ack_floor` | listener | gauge | `durable` | the lowest acknowledgement floor (`AckFloor.Stream`) among the durables of the value, from the last read of the consumer list; only the census holder serves it, and only while it holds the pin: a listener that loses its hold stops serving every sample of it at once, and after a pin lapses on a quiet stream, no listener serves it until the next stored message pins one | the holder's sample: no other listener serves one; a missing sample is no observation, never a zero or a durable that stopped |
| `envoy_census_record_sequence_issued` | listener | gauge | none | the highest census record sequence number the process issued, each number issued before its record is written ("Census records") | per process, read with that process's lifetime below |
| `envoy_jetstream_api_lifetime_id` | listener, Dispatch, Dispatch's `redeliver-webhooks` mode, envoy-mcp, natstail, the webhook intake receiver, `envoy-infra topology`, `envoy-infra buckets` | gauge | `part`: `0`, `1`, `2`, `3` | the id of the process's lifetime as four unsigned 32-bit parts, part 0 the id's first 8 hexadecimal digits; registered once from the process's one identity (`metrics.RegisterProcessLifetime`), which the JetStream API counter bank serves beside its counters too | per process: the four parts give back the 128-bit id exactly |
| `envoy_jetstream_api_lifetime_start_seconds` | listener, Dispatch, Dispatch's `redeliver-webhooks` mode, envoy-mcp, natstail, the webhook intake receiver, `envoy-infra topology`, `envoy-infra buckets` | gauge | none | the UTC time the process's lifetime started, in Unix seconds | per process |
| `envoy_webhook_deliveries_total` | listener, the webhook intake receiver | counter | `route`: `github`, `slack`; `event`; `action`: the action list's values ("The action list", below), `none`, `other`; `hook`; `result`: the listener's `published`, `ci_recorded`, `ignored`, `refused`, `failed`, `other`, and the receiver's `stored`, `duplicate`, `refused`, `ignored`, `other`; `route`, `event` and `hook` kept whole ("Labels kept whole", below) | each webhook delivery whose signature verifies, once, in the program that serves its route, the listener before its CI branch returns ("Webhook deliveries", below) | sum, of the program that serves the public route |
| `envoy_webhook_refused_total` | listener | counter | `route`; `reason`: `missing_headers`, `invalid_signature`, `other` | each webhook delivery the route refuses at its header or signature check, with no event and no hook | sum |
| `envoy_webhook_body_bytes` | listener, the webhook intake receiver | histogram | `route` | the body size, in bytes, of each delivery `envoy_webhook_deliveries_total` counts | sum of the buckets, of the program that serves the public route |
| `envoy_webhook_body_bytes_max` | listener, the webhook intake receiver | gauge | `route` | the largest body size of the last 2 minutes, 0 for a window with none ("Maximum gauges", below) | maximum |
| `envoy_ci_observations_total` | listener | counter | `outcome`: `new`, `transition`, `repeat`, `other` | each check observation of a webhook delivery that the CI record folds, by what the record decided ("Webhook deliveries", below) | sum |
| `envoy_registrations_total` | listener | counter | `plugin`, `plugin_version`: kept whole; `resume`: `yes`, `no`, `other` | each registration the listener admits, once, where it answers it 200, renewals included; `yes` for one that carries a resume point (`delivery.resume`) | sum |
| `envoy_session_deregistrations_total` | listener | counter | `result`: `deleted`, `kept_another_instance`, `kept_later_registration`, `kept_lost_race`, `refused`, `unavailable`, `abandoned`, `other`; `caller`: `daemon_clean_stop`, `session`, `other` | each request to `DELETE /v1/sessions/{session_id}` the route ends, once, at its first final status ("Deregistrations", below) | sum |
| `envoy_live_sessions` | listener | gauge | `plugin`, `plugin_version`: kept whole | this machine's live sessions, reported only by the process that holds the machine's durable binding, and only while its binding evidence is fresh ("Registrations and live sessions", below) | sum |
| `envoy_roles_held` | listener | gauge | none | the roles this machine's live sessions hold, reported as `envoy_live_sessions` is | sum |
| `envoy_session_starts_total` | listener | counter | none | each registration write that landed where no registration of its session stood, as its answer showed: an absent key, a delete or purge marker, or a value that is no registration; once, by the process whose write was answered | sum; a lower bound, to which `envoy_session_unanswered_writes_total{kind="start"}` adds the upper bound; starts minus ends is no count of live sessions |
| `envoy_session_ends_total` | listener | counter | `how`: `clean_stop`, `reaped`, `other` | each delete that removed a session's registration, as its answer showed, once, by the process whose delete was answered, by how it ended ("Registrations and live sessions", below); a record the bucket's maximum age drops is in no count | sum; a lower bound, to which `envoy_session_unanswered_writes_total` of the same `kind` adds the upper bound |
| `envoy_session_unanswered_writes_total` | listener | counter | `kind`: `start`, `clean_stop`, `reaped`, `other` | each sent registration write or delete that no answer of the server reached, a context's end, the loss of its connection or its close, and which would have been a start or an end of that kind had it landed ("Registrations and live sessions", below) | sum, beside the starts or ends of the same kind |
| `envoy_session_topics` | listener | histogram | none | the topic count of each admitted registration's stored interest row, the session's agent subject among them | sum of the buckets |
| `envoy_session_topics_max` | listener | gauge | none | the largest topic count of the last 2 minutes, 0 for a window with none | maximum |
| `envoy_role_sends_total` | listener | counter | `path`: `publish`, `send_mark`, `core_lane`, `other`; `caller`: `session`, `daemon`, `dispatch`, `service`, `shared_token`, `core_unverified`, `other` | each role send, by its path and its caller's class, each with one log line that names its caller ("Role sends", below) | sum |
| `envoy_relay_replies_total` | listener | counter | `word`: `received`, `progress`, `done`, `nak`, `other` | each reply on a relay frame's reply subject, once, by its word ("Relay replies", below) | sum |
| `envoy_logical_publishes_total` | listener, Dispatch | counter | `producer`: `listener_publish`, `listener_send`, `webhook`, `dispatch_outbox`, `other`; `transport`: `core`, `jetstream`, `unobserved`, `other` | each listener request at producer entry with its envelope, each webhook handling once an envelope entered its publisher, and each outbox event's first committed guarded transition to published ("Logical publishes", below) | sum of process-local counters, subject to the process-end limit below |
| `envoy_logical_publish_records_total` | listener, Dispatch | counter | `producer` | each native non-Duplicate acknowledgement, including partial successes, and each qualifying existing listener ownership match, once per subject and message id; unknown followed by Duplicate proves no record ("Logical publishes", below) | sum of process-local counters, not an atomic cut with the other publication series |
| `envoy_logical_publish_retries_total` | listener, Dispatch | counter | `producer` | each server-answered refusal or native Duplicate acknowledgement; an unanswered send and a local no-send add neither a record nor a retry | sum of process-local counters, not an atomic cut with the other publication series |
| `envoy_jetstream_api_attempts_total` | listener, Dispatch, Dispatch's `redeliver-webhooks` mode, envoy-mcp, natstail, the webhook intake receiver, `envoy-infra topology`, `envoy-infra buckets` | counter | `family`: each family of "JetStream API families and callers", below; `origin`: `sdk`, `raw`, `other`; `caller`: the callers of the same section | each JetStream API request attempt: A of the counter bank ("JetStream API requests", below) | per process lifetime, between two cuts ("The counter bank", below) |
| `envoy_jetstream_api_answers_total` | listener, Dispatch, Dispatch's `redeliver-webhooks` mode, envoy-mcp, natstail, the webhook intake receiver, `envoy-infra topology`, `envoy-infra buckets` | counter | `family`; `origin`; `caller`; `code`: `none`, each numeric `err_code` of the pinned server's schema, the `DIRECT.GET` statuses `404`, `408`, `412`, `413` and `500`, and `other` ("JetStream API families and callers", below) | each answer to a counted attempt, by its code: R, summed over the codes | as the attempts |
| `envoy_jetstream_api_raw_refusals_total` | listener, Dispatch, Dispatch's `redeliver-webhooks` mode, envoy-mcp, natstail, the webhook intake receiver, `envoy-infra topology`, `envoy-infra buckets` | counter | `family`; `caller`; `cause`: `draining`, `max_payload`, `reconnect_buffer`, `other` | each proved no-publish refusal of a raw attempt that its boundary counted: F | as the attempts |
| `envoy_jetstream_operation_outcomes_total` | listener, Dispatch, Dispatch's `redeliver-webhooks` mode, envoy-mcp, natstail, the webhook intake receiver, `envoy-infra topology`, `envoy-infra buckets` | counter | `caller`; `kind`: `api`, `publish`, `other`; `outcome`: `success`, `coded_error`, `returned_error`, `other`; `code` | each inventoried repository operation's final returned outcome, once, apart from every request count; the receiver makes none | sum |
| `envoy_jetstream_api_unresolved_balance` | listener, Dispatch, Dispatch's `redeliver-webhooks` mode, envoy-mcp, natstail, the webhook intake receiver, `envoy-infra topology`, `envoy-infra buckets` | gauge | `family` | B = A − R − F at the bank's cut: unresolved observation evidence, never a count of requests in flight | per process lifetime, at its cut |
| `envoy_jetstream_api_cut_timestamp_seconds` | listener, Dispatch, Dispatch's `redeliver-webhooks` mode, envoy-mcp, natstail, the webhook intake receiver, `envoy-infra topology`, `envoy-infra buckets` | gauge | none | the UTC wall-clock time, in Unix seconds, of the cut that the bank's series of this scrape were copied at | per process |
| `envoy_jetstream_api_cut_valid` | listener, Dispatch, Dispatch's `redeliver-webhooks` mode, envoy-mcp, natstail, the webhook intake receiver, `envoy-infra topology`, `envoy-infra buckets` | gauge | none | 1 for a coherent cut; 0 for a cut with R + F > A for a family, an overflowed counter or an invalid timestamp, which a reading takes as no cut | per process |
| `envoy_probe_last_send_timestamp_seconds` | probe | gauge | `path`: `direct`, `role` | the time of the path's last send the listener accepted | maximum |
| `envoy_probe_oldest_unreceived_send_timestamp_seconds` | probe | gauge | `path` | the send time of the path's oldest message with no receipt, 0 when none | per path: the probe runs as one process |
| `envoy_probe_overdue_messages_total` | probe | counter | `path` | each message with no receipt 60 s after its send, by the probe's own clock, once; served at 0 for each path from the start | sum |
| `envoy_probe_overdue_messages` | probe | gauge | `path` | the messages overdue now: a late receipt lowers it, and not the counter | sum |
| `envoy_probe_send_to_receipt_seconds` | probe | histogram | `path` | the time from a message's send to its receipt | sum of the buckets |
| `envoy_probe_send_to_receipt_seconds_max` | probe | gauge | `path` | the largest send-to-receipt time of the last 2 minutes, 0 for a window with none ("Maximum gauges", below) | maximum |
| `envoy_probe_sends_total` | probe | counter | `path`; `result`: `accepted`, `refused`, `failed` | each send of the probe, by its result | sum |
| `envoy_probe_duplicate_receipts_total` | probe | counter | `path` | each later copy of a message the probe already received, which records no second receipt | sum |

The probe registers its own test session, holds its own role, and sends that session a direct message and a role message every 15 seconds each, both from a second session of its own; `cmd/envoy-probe/README.md` has its settings.
The rules of the alerts on these series are in `alerts/README.md`.

### Outcomes

| `outcome` | What counts it |
| --- | --- |
| `sent` | A frame the relay sent, once for each copy, except a connection probe (`Envoy-Probe`) |
| `received` | The relay's first receipt of a message, in any of its runs and passes, for a sequence above its boundary H: the delivered count |
| `done` | The relay's first completion of a message by the session, where a listener's own answer is no completion |
| `nak` | A session's nak of a frame; the copy sent after it counts here and not again as `redelivered` |
| `redelivered` | A copy of a stored identity the relay sent before, in this run or pass or an earlier one; a copy whose `Envoy-Delivered` is above 1; or a sequence at or below the largest delivered position the relay's starts read from the consumer on that same stream (`PriorDelivered`). Thus a copy sent again after a pause or restart counts even when its delivery count reads 1; the copy after a session's nak counts in `nak` instead. |
| `refused` | The relay's first refusal of a message, by its reason in `envoy_session_delivery_refusals_total`: a frame too large to send (`passTooLarge`, `too_large`), the edge's withheld verdict (the edge verdict's reason), and the socket bridge's withheld answer; the edge answers a nak again at each delay for a frame it withholds for want of an answer, and those repeats count no second refusal, so `refused` counts messages |
| `expired` | An owed copy the delivery path dropped, by its reason in `envoy_session_delivery_expiries_total` ("Expiries", below) |
| `dead_letter` | A kept role copy that ended with a dead letter to its sender (`endKeptCopyWithDeadLetter`) |
| `gap` | A notice to a session that messages may be missing ("Gap notices", below) |

A frame sent with no receipt stays `sent`, and a message to a session that never answers counts in `expired` when it expires and in no delivered count.
The per-minute "delivered again" reading is `nak` plus `redelivered`.

### Relays, runs and passes

A listener's relay of a session lasts from the run (`relayRun`, `cmd/listener/session_relay.go`) that takes the session until the session is no longer this listener's to relay: it moves to another listener, this process loses the machine's binding, the session is gone, or the listener stops.
Those are the cancel causes `relayCancelNotOurs`, `relayCancelBindingLost`, `relayCancelSessionGone` and `relayCancelListenerStopping`, and the run's own `wanted` check when it answers one of them and records the run's end first.
Within a relay, a new run replaces the run only where `sessionRelays.apply` starts one: a registration of a new delivery epoch heard after the run last restarted (`relayRun.restartedBefore`), or a registration that resumes a run that ended or is returning on its own.
A run that `restartFailed` ended, for a session with no consumer or a refused grant, ends no relay: the next registration's run replaces it.
A reconnect, a receipt pause or a retry replaces no run: the same run starts a new pass (`relayNATS`), which restarts its pull and can recreate its consumer; a receipt pause first probes its oldest unanswered frame (`probeNATS`), and starts that pass once the probe rewinds.
Every run and pass of a relay belongs to that one relay, so a run replaced by a new epoch, or a reconnect within a run, counts no second receipt and no move.

A relay ends at one finisher in `sessionRelays`, which `apply`, `stopAll` and a run's exit call: it ends each relay once, by its relay id, adds its open receipts and drops its record.
A relay whose run is live ends at that run's exit, once the run has stopped taking receipts, so a receipt the run takes while it stops is in the count.
A relay whose run already returned, or that has no run, ends at once.
A session that registers again after its relay ended starts a new relay, with a new relay id and record, and a reply counts in the record that holds its reply token, so neither relay counts the other's receipts.

### Receipts and the boundary

A receipt is the session's first `received` reply to a frame, or its `done` where no `received` came before it, since `done` also proves the frame arrived.
The relay keeps in memory, for its whole life, a record of the stored messages it framed to the session and their receipts, keyed by session, stream identity and stored sequence, never by the server's delivery count.
So a copy it sends again after its own pause or consumer restart, which the server numbers as delivery 1, counts no second receipt.
A `received` or `done` that arrives after a pause or a restart forgot the frame's reply token still counts once through the record, and acknowledges nothing.
The record keeps the reply tokens of only a message's newest four forgotten copies (`relayForgottenTokensKept`), since each rewind or restart at the ack floor sends the session its unacknowledged messages again under new tokens: a reply to a copy older than a message's newest four forgotten copies counts nothing, as a reply to any token the relay does not hold counts nothing.
No identity is dropped for that bound: a session that wakes answers every copy it read, the newest among them, and that answer counts the receipt.
The in-memory receipt identity bookkeeping writes no NATS state, and no listener keeps receipt state for another listener's relay.
A live frame's `done` reply still acknowledges its message with `Ack()`; a reply through a forgotten token counts its receipt or completion but never ACKs or NAKs the message.
The answer the socket bridge writes itself for a frame the edge withholds carries `Envoy-Relay-Answer: withheld`, and the relay counts it as a refusal, never as the session's receipt, completion or nak.

Neither the delivery count nor a consumer's delivered position tells a message an earlier relay framed: `RestartAtFloor` recreates a consumer that still has messages waiting for an acknowledgement, and a recreated consumer reports only the position it starts from.
So each relay keeps a boundary H for each stream identity: the stream's last sequence, read by the consumer start itself (`bus.SessionConsumerStart.LastSeq`).
H is the reading of the relay's first start on that stream.
Each later start of any of the relay's runs that recreated the consumer raises that stream's H to its own reading where that is higher, and a start that kept the consumer leaves H.
The relay log records name each reading ("Relay log records", below): `relay_start`'s `last_seq`, and `consumer_recreated`'s `last_seq` and `boundary`.
The relay's first receipt for a sequence at or below its stream's H counts in `envoy_session_delivery_handover_receipts_total`, whatever the frame's delivery count, because an earlier relay could have framed that message and counted its receipt.
Every other first receipt counts as `received`, and a later receipt for the same message in the same relay, in any of its runs, counts nothing.
The consumer's delivered position before a start kept or recreated it (`PriorDelivered`) classifies copies and never receipts: a first send of the relay at or below the largest such position of its starts on that same stream counts as `redelivered`.
Neither a boundary nor a prior-delivered position from another stream classifies a new stream's messages.
A copy of a message another relay framed counts as a first send, not as `redelivered`, when this relay has not sent it before, receives it as delivery 1, and holds it at a sequence above every delivered position its starts read, since no record across listeners says that an earlier relay framed it.
Such a copy comes from a reset of the consumer's history between the two relays' pulls of the message, in either order and whichever relay frames it first, by a recreation or by a delete and a new create at any process, or, in the fresh naming mode (`ENVOY_CONSUMER_NAMES=fresh`), from a replaced consumer that still delivers to one relay while a later consumer of the session delivers to the other, from the replacement's publication until the replaced consumer's delete, which can come late or fail.

An earlier relay stops framing only when its listener's session cache hears of the move, through the cache's KV watch (`sessionRelays.onChange` and `wanted`), and nothing bounds when it hears: `relayPruneInterval`, 30 s, bounds only lapsed records.
While two relays of one session overlap, a new relay that kept the consumer can be sent a message after the earlier relay took its receipt, and both count it as delivered ("Moves", below).

### Open receipts

A receipt is open from the moment the relay counts it, as `received` or as a receipt after a hand-over, until the relay sees that message's completion.
The relay keeps the count across its runs, and its end adds the count to `envoy_session_delivery_open_receipts_total` before it drops its record.
A run end that leaves the relay adds nothing.
`envoy_session_delivery_open_receipts` is the sum of the open receipts of the listener's relays now.
`envoy_session_delivery_owed_oldest_seconds` reads the messages that the listener's running relays have sent and not seen completed, so it leaves out every owed message that no running relay has sent, a backlog that a relay has not pulled among them, and the messages left with no relay record once relays end, while no process holds the machine's binding or after the session's record lapses while its consumer stays.

### What the record holds

The record keeps each message it framed and has not settled, whatever its sequence: at most the consumer's `MaxAckPending` (1024, 16 at the edge), and the copies the presence observer has yet to settle.
It keeps each message it settled as a done sequence of its stream identity, so a later copy of it counts no receipt again.
Done sequences are kept as sorted ranges, and two join one range only where they are adjacent in the stream, so a session whose messages fall between another session's holds one range for each completion, however orderly its answers.
A done range goes once the consumer can no longer hand its messages back, which the record learns from the consumer's ack floor.
Each consumer start of any of the relay's runs drops the ranges at or below the floor it read, and those of another stream.
Within a pass, a full registration whose consumer call found the session's consumer standing hands the relay what that call read of it: when the server created it, its ack floor and the last sequence it delivered (`relayConsumerFloor`).
A heartbeat on the unchanged path reads no consumer and hands none.
So that the ranges stay bounded while heartbeats stay unchanged, the relay reads its own consumer once a stream's done ranges pass 256 (`relayDoneRangesBound`, about 4 KiB), at most once every 90 seconds (`relayFloorReadInterval`, the heartbeat), off the lock and on no registration's path, and hands that read on as a registration's would.
A relay under the bound makes no such read.
The relay takes that floor only for the consumer its latest start left standing, by creation time, since frames of a consumer created again since can still be queued for the pass, and keeps the first it took until a frame crosses it.
A frame crosses it when the pass takes a message of the same stream above both the ack floor and that delivered position: the first message the consumer delivered after the read, so each copy delivered before that read was judged against the done ranges first.
The record then drops the ranges of that stream at or below the ack floor, and a start drops a floor it has not applied.
A completion above the ack floor stays, since the consumer can still deliver it again: a session that completes messages past one it leaves unanswered keeps their ranges until that message is completed and the floor passes them.
A consumer replaced in the gap between two pull requests of a pass meets the same rule a start's prune does: the record promises no more than the floor the consumer it read reported.
No message the record has not settled leaves it for any floor, no cap drops a message, and the relay's end drops the whole record.

### Moves

`envoy_session_relay_moves_total` counts each relay start that takes a session over from another listener, once, by kind.
A new run of the same relay counts none, so a reconnect to the same listener counts no move.

- `machine`: the session's previous relay ran on another machine.
  A mark kept by session in `sessionRelays` (`relayMoveMarks`) says so, and two things set it.
  A registration (`registerPass`) reads the session's previous entry from this listener's session cache before it writes the new one, and an entry that names consumer delivery on another machine id sets a pending mark before the entry's write, since the cache's watch can start the run before the handler answers; once the write has taken effect, the registration stamps its mark with the process's bind epoch, where no later mark replaced it.
  This process's session cache, when it applies a change whose previous entry names consumer delivery on another machine id and whose new entry names this machine, sets a mark stamped at once, so the process that relays the session judges its move also where another process of the machine served the registration, as during a rolling deploy; an entry the cache first loads, with no previous entry, sets none.
  A later mark of a session replaces an earlier one, so one hand-over counts once.
  The bind epoch starts at 0 and advances on each actual acquisition read that finds another process holding the binding; losing the binding or completing a bind does not change it, and a process stamps with it whether or not it holds the binding.
  The relay's first successful start takes the mark: a pending mark, or one stamped with the current epoch, counts the move, and any other is dropped, since another process of the machine may have relayed the session since it was stamped.
  So a mark is kept until a relay start takes it, under a bind of this process none of whose reads found another holder after the mark was made.
  No relay loop pass that finds the session not this process's to relay retires a mark, since the entry write that brings the session here can still be in flight.
  A registration answered anything but 200 clears its own mark where no relay took it and no later mark replaced it, and a session whose record leaves the cache drops a stamped mark and keeps a pending one, whose write is still in flight.
  The mark uses this process's view of the previous entry and of other holders, not a record of which listener relayed the session; the estimate's windows are listed below.

- `binding`: the session's previous relay ran in another process of the same machine, whose binding this process took, as each rolling deploy of the in-cluster listener does.
  Only the process that holds the machine's durable binding starts relays, and a process judges a `binding` move by what it read when it bound.
  Where its bind found another process holding the binding, every relay that gain starts counts, the sessions registered through this process before its bind among them, since `/v1` opens before the bind and the holder relays a registration made through any process of its machine.
  At a process's first bind, where it found no holder, a relay counts when the session's consumer was created before the process started, by the server's clock, or has delivered a message, as read from the consumer before the relay starts or recreates it (`PriorCreated`, `PriorSent`).
  At a later rebind of the same process whose read found no other holder, none counts.

- `other`: a kind outside the list.

A `machine` mark takes precedence over a `binding` judgment, so one start counts one kind.
The bind's read of the durable (`listenerDurable`) found another holder when it answered push-bound with a deliver subject other than the one this process subscribes on.
An "already bound" refusal alone is no such evidence, since this process's own earlier attempt can cause it, and the first read of one acquisition that found a holder stands through that acquisition's retries.
The process's start is the timestamp of the stream info answer the listener reads after it connects and before `/v1` opens (`jetstream.StreamInfo.TimeStamp`): the server's clock, never the operating system's.

The `machine` count is an estimate in two classes of windows:

- This process does not act on each value of the session in turn.
  The bucket keeps one value for each session, so the watch can skip a value or a delete, first load a session with no previous entry, or apply a move only after this process took the binding from the process that relayed the session.
  The relay loop acts only on a session's newest value when several changes reach it together, so a session that left and came back while its relay here ran on ends no relay and counts no move.
- A mark rests on the session's previous entry and on reads of holders, not on which process or machine relayed the session.
  The previous entry can name a machine whose listener never started the session's relay: it was unbound, or the session moved back before a relay started there.
  A holder this process read after the mark was made may never have relayed the session; a holder it never read, or read only before the mark was made, may have relayed it.

The rate of these errors has not been measured; a reading states the `machine` count as an estimate.

The `binding` count is an estimate, because no listener reads a record of which process last relayed a session: such a record would add a NATS write on the delivery path at each consumer's first relay.
It is wrong in seven windows:

<!-- binding-move-windows:begin -->

- `live-unseen-relay`: it misses a move whose earlier relay is still live and unseen: a process B finds no holder and reads a consumer that a process A recreated after B's start and has not yet pulled from, while A, whose binding is gone but whose health probe (every 30 seconds) has not yet heard so, resumes pulling beside B; A and B can then both take a receipt for one message, so delivered counts it twice while no move is counted.

- `ended-recreated-undelivered`: it misses a move where another process relayed the session but the session's consumer was created after this process started, the first time or again, by any process, this one included, and had delivered nothing when this process's relay started, as when an ended process created or recreated it and ended before delivering from it.

- `registered-after-holder-seen`: it counts a false move for a session first registered at a process after that process saw another process holding the binding and before its own next bind succeeds: no process relayed that session.

- `second-unbound-process`: it counts a false move for a session whose consumer was created before this process started by a process that never started its relay, when this process's first bind finds no holder: a second process of the machine that registered it while unbound, having started before this process, or a process that held the binding and stopped before its relay loop started the session's relay; no process relayed that session.

- `holder-never-relayed`: it counts a false move for a session whose relay the holder this process's bind found never started, as when this process relayed the session, lost the binding to that holder, and bound again before the holder's gain reached its relay loop.

- `rebind-unseen-holder`: it misses a move at a rebind of the same process whose read found no holder, where another process relayed the session after this process's last relay of it, or at all where this process never relayed it: a process that held the binding unseen between this process's loss of the binding and that read, or one that relayed the session before this process's first bind, whose gain never started the session's relay.

- `clustered-clock-skew`: on a clustered NATS server, a consumer created within the skew between the stream leader's clock, which stamps the process's start, and the clock that stamps the consumer's creation can fall on either side of that start.
<!-- binding-move-windows:end -->

Delivered can count a message twice when two relays of one session both take its receipt, during a move or in the `live-unseen-relay` window, where no move is counted.
Where both completions arrive before the earlier relay ends, neither relay counts an open receipt for that message.
Production cannot see that case: the open receipts, the receipts after a hand-over and the moves are what a reading has beside delivered.
A load harness that keeps its own record of each message measures the double count for each move and kind, and a reading of delivered states that measured excess per move, times the moves counted, as an estimate, and names the windows above.
Production promises no bound on distinct deliveries: receipt state kept across listeners would need a NATS write for each receipt and each completion on the delivery path.

### Expiries

`expired` counts a message whose owed copy the delivery path dropped, by `reason`:

- `kept_hour`: a kept role copy past its hour (`keptRoleDroppedReport`).

- `stream_removed`: a framed copy that the stream removed before the session completed it, which the presence observer (below) finds by the copy's stored sequence, not only by the stream's first sequence, so a copy removed from the middle of the stream counts too.

- `session_gone`: the messages a session's consumer still owed when it is deleted, `NumPending` plus `NumAckPending` from the info the delete read.
  The code that deletes the consumer counts them: a clean stop (`sessionDelivery.deleteAfterAnswer`), the session reaper (`session.SessionReaper.DeleteConsumer`), the consumer sweep (`sessionConsumerSweep`) or the retry by name (`sessionDelivery.retryFailedDeletes`), each through `sessionDelivery.tryDelete`, which counts only a delete that found a consumer.

Each such delete first records the consumer's floor on the session's resume lane (`SessionConsumers.Delete`, `recordResumeFloorAt`), and the next registration of that session id makes its consumer at that floor plus 1.
So a session that registers again within the stream's age is delivered its `session_gone` messages again, and since its new relay's boundary is the stream's last sequence at its start, their receipts count as receipts after a hand-over, not as delivered: the reason tells a reading these messages apart.
A session record that lapses out of the bucket while its consumer stays is no expiry: its relay ends (`relayCancelSessionGone`) and hands its frames back to that consumer, and the session is delivered them when it registers again.
The inactive threshold a session consumer carries deletes that consumer on the server, which no listener sees, so nothing counts what that consumer owed.

### The presence observer

`stream_removed` comes from one presence observer for each listener, which runs every 60 s (`presenceInterval`; a test build sets `-X main.presenceIntervalBuild=<d>`), so the per-minute readings see a removal.
An owed message is a stored message the listener framed to a session and saw no completion for.
Each cycle reads the stream's identity, first sequence and `num_deleted` once, and then:

1. An owed message below the first sequence was removed: it counts one `stream_removed`, with no message read.

2. With `num_deleted` at 0, every owed message at or above the first sequence is present, and the cycle reads nothing more.
   Under limits retention the stream discards new messages when it is full and its age limit removes the oldest first, so only a `DeleteMsg` makes a hole.
   Under interest retention (`ENVOY_NOTIFICATIONS_RETENTION=interest`) a CI copy also leaves from inside the stream, once every consumer that covers it has acknowledged it or with the last deleted consumer that wanted it.
   The server counts every hole inside the stream in `num_deleted`, whatever made it.

3. With `num_deleted` above 0, the cycle reads again each owed message at or above the first sequence that no read checked since the first sequence or `num_deleted` last changed, with one exact read of its sequence (`bus.Client.StoredMessageExists`).
   Reads are shared across sessions by stream and sequence, oldest first, at most 256 a cycle.
   The rest wait for the next cycle, and `envoy_session_delivery_presence_backlog` serves how many wait: nothing is dropped.

4. A not-found answer proves the removal: one `stream_removed`, and the message leaves both owed gauges and is marked ended, so a late copy counts no second expiry.
   A timeout, a refusal, a reconnect or a malformed answer proves nothing: the message stays queued, and one WARN names the failure.

5. A new stream identity retires every record of the old stream, with no expiry.

The observer changes no acknowledgement, and with no hole in the stream it costs one stream info read a minute.
Each successful read of the stream's state also gives the listener the stream's identity and first sequence it holds, as soon as the read answers, and that pair decides the `delivery.gap` of a heartbeat on the unchanged path for a resume point whose next sequence is below that first sequence ("Gap notices").
A message the stream removed before any relay framed it has no record of whom it was for: it counts no expiry and no lost message, and a gap notice may tell it.

### Gap notices

A gap is a notice to a session that messages may be missing, not a count of lost messages.
`gap` counts each notice the listener sends, from three places:

1. The registration answer, `delivery.gap`.
   Where the registration sends a resume point on the current stream, the answer tells a gap when the next sequence that point is owed, the resume point plus 1, is below the stream's first sequence, read with the stream's identity in one read, and that resume point's gap was not told before.
   A heartbeat on the unchanged path makes no such read: it tells that gap from the first sequence the listener holds, at the first heartbeat after the read that shows it (below).
   The answer also tells the gap the consumer's start reports, as when the start creates a consumer below the stream's first sequence, and without a resume point it tells only that one; `Ensure` reports no gap for a consumer that exists.
   The answer also tells a gap where the resume point names another stream than the current one or lies past the stream's end, and where the consumer's start was clamped; the registration records none of these as told, so each full registration that sends such a point is told the gap again, and each such answer counts.

2. A frame.
   The relay's start compares the next sequence the consumer owes, the acknowledgement floor its info reports plus 1, with the stream's first sequence, and where that is below, the next frame carries `Envoy-Gap: true`.
   A frame too large to send (`passTooLarge`) carries its gap on to the next frame and makes none.

3. The edge's repository mark: a frame with `Envoy-Gap-Reason: repository_withheld`.

A gap for a resume point below the stream's first sequence is told once for each resume point.
The registration's own write of the session's entry records the resume point, its stream identity and sequence, whose gap the answer told.
A later registration that sends the same resume point on the same stream, a heartbeat among them, is told no gap from it, and one with another resume point, or on another stream, is compared again.
A heartbeat that the listener answers on its unchanged path reads no stream (`registerUnchanged`).
Each listener holds the stream's identity and first sequence from the presence observer's read of the stream's state every 60 seconds ("The presence observer", `sessionDelivery.heldStream`), a read it makes apart from registrations and never on the unchanged path.
The unchanged path compares the resume point plus 1 with that held first sequence and tells the gap once for each resume point, as the full path does, recording the told point in its one write of the session's entry (`heldResumeGap`).
So when the stream's first sequence rises above a resume point plus 1, the point is told at the first heartbeat after the listener's next successful read: at most 150 seconds after the rise, while the reads succeed and the heartbeats come on time.
When the known-session fence fails after an unchanged write that recorded a told point, the full path answers the registration in that write's place and judges the point from its own read; where its answer tells no gap from that point and the entry still records it, the full path's write sets the entry's told point back to the one the unchanged write replaced, none included, so a later registration with that point is compared again.
A resume point that names another stream than the kept answer's takes the full path, which tells the gap; a point past the stream's end is answered no gap on the unchanged path, and the session's next full registration tells it.
A client shows its host a new notice for each answer that carries a gap, and a session owed nothing the stream still holds keeps its resume point until a frame arrives, so an answer at each registration would repeat the notice at each heartbeat.
A registration that answers anything but 200 while the entry still records the told resume point its own write recorded writes one WARN naming the session and that resume point, so the lost notice is not silent; after a set-back it writes none.
The frame's floor comparison can still tell the gap.

A registration can run several passes, the unchanged path's and then each of the full path's, and each may compute a gap; the answer's gap counts once, where its 200 is written (`answerRegistration`, or the unchanged path's own 200 in `subscribeHandler`).
The client reads an answer's gap and the next frame's gap as one notice when the answer arrives first: `answered` sets `gapTold` (`packages/envoy-client/src/consumer-delivery.ts`), and the next frame clears it.
Where the frame arrives first, the client tells the frame's gap, clears `gapTold`, and tells the answer's gap again: two notices on the client for what the listener counts as one.
The listener counts the pair once, through a mark it keeps by session, set before the entry's write, since the run can send its first frame before the answer is written:

| Mark | Event | Count | Mark after |
| --- | --- | --- | --- |
| none | a pass computes an answer gap | 0 | pending |
| answered | a pass of a later registration computes an answer gap | 0 | pending |
| pending | another pass of the same registration | 0 | pending |
| frame told | another pass of the same registration | 0 | frame told |
| pending | the run sends a frame with `Envoy-Gap` | 0 | frame told |
| pending | the 200 answer is written | +1 | answered |
| frame told | the 200 answer is written | +1 | none |
| answered | the run sends its next frame under the answer's bind epoch, with or without `Envoy-Gap` | 0 | none |
| answered | the next frame carries `Envoy-Gap`, after a later read found another holder | +1 | none |
| answered | a `session_not_ours` or `session_gone` pass rejects the answer's entry or a later one | 0 | none |
| pending | the registration answers anything but 200 | 0 | none |
| frame told | the registration answers anything but 200 | +1, the frame's notice | none |
| pending | a 200 with no gap, after an unchanged pass whose write another write won, or whose fence failed, withdrew its gap | 0 | none |
| frame told | a 200 with no gap, after an unchanged pass whose write another write won, or whose fence failed, withdrew its gap | +1, the frame's notice | none |
| none | a frame with `Envoy-Gap`, or the edge's repository mark | +1 | none |

The listener pairs the answer and the next frame once, whatever their order, and writes no log line for a gap.
An answered mark records the revision returned by the registration's own entry write.
A pass that finds the session not this listener's to relay retires that mark only for `relayCancelNotOurs` or `relayCancelSessionGone`, and only where the revision the pass read is at least the answer's revision.
For a missing entry, the pass compares the cache's retained fence revision: the delete or purge marker's, or the lapsed entry's own; a cache with no retained revision supplies 0, which cannot retire a mark of a later write.
A pass that read an older entry before the registration's write and settles after its gap answer leaves that newer mark alone.
A `relayCancelBindingLost` pass retires nothing, and pending and frame told marks stay for their registration's answer.

Across a binding hand-over, an answered mark follows the same bind rule as a move mark.
It remains valid unless an acquisition read after the answer found another process holding the binding; an earlier holder read cannot invalidate it when the bind completes later.
Where the binding passes between processes of the machine between the answer and the next frame, this process-local pairing can be off by one: the pair can count as two notices, or the pairing can join notices the session shows apart.
The session shows one notice when the answer comes first, and two when a gapped frame arrives before the answer.

A gap does not see two removals.
One is an unframed message deleted inside the stream, which moves neither the stream's first sequence nor a consumer's floor.
The other is a removal at the stream's start that moved the reported floor of a session that sends no resume point.
A purge stores each consumer's acknowledgement floor at the stream's first sequence less 1 (the purge's `writeStoreState` in nats-server), and the consumer's info reads that floor, so after a purge the floor plus 1 is the first sequence and the relay's start sees no gap.
`checkAckFloor`'s correction of a consumer with nothing pending moves only the server's in-memory floor, so the info's floor stays where it was and the start still tells the gap.

### Consumers and restarts

`envoy_sessions_without_consumer` counts the sessions whose relay on this listener found no consumer (`restartFailed`'s `ErrSessionConsumerNotFound`) and that have not registered since, and `envoy_session_consumer_missing_total` counts each such find.
A session leaves the gauge once its next registration's consumer call, a repair or a later start of its relay gives it a consumer, or once its relay leaves this listener.
`envoy_session_consumer_restarts_total` counts each recreation of a session consumer, which is not a relay start, by `reason`:

- `redeliver`: `RestartAtFloor` or `RestartAtFloorDroppingRequests` deleted and created the consumer of a relay that restarted with frames awaiting an acknowledgement, as a paused relay's rewind out of its probe does.
  It is the routine work of every session that stalls, so no alert reads it.

- `lost`: a session whose relay found no consumer, and whose next registration made it again.

- `repair`: `repairRegistered` made a consumer the session's entry lacked.

- `other`: a recreation for none of these reasons, such as a restart that created the consumer at the start a failed restart left pending, created again a consumer whose next sequence was past the stream's end, or created again, after the relay's pull itself ended, was lost with its connection or failed, a consumer with nothing awaiting an acknowledgement for which the server still held a waiting pull request (`RestartAtFloorDroppingRequests`).

A start that keeps its consumer (`keepAtFloor`, `KeepListed`) counts nothing.

### Maximum gauges

A histogram registered with a maximum also serves `<name>_max`: for each label set, the largest observation of the last 2 minutes, exact over a sliding window on the caller's clock, and 0 for a window with no observation.
The probe's `envoy_probe_send_to_receipt_seconds` has one, and so do the census's `envoy_stream_message_recipients` and `envoy_stream_message_size_bytes`, the webhook routes' `envoy_webhook_body_bytes` and the registrations' `envoy_session_topics`; the listener's other histograms keep their series and serve no maximum.
The window is `maxWindowBuild` of `internal/metrics`, 2 minutes unless a test build sets `-X github.com/sjawhar/envoy/internal/metrics.maxWindowBuild=<d>`.

### Subject families

`bus.SubjectFamily` (`internal/bus/families.go`) gives each stored subject, in either of its forms, one family, from one table beside the stream's subjects (`streamSubjects`).
The table's last row, `other`, takes every subject that no other row names, so the families partition every stored subject.

| `family` | Stored subjects |
| --- | --- |
| `agent` | `notifications.agent.>` |
| `dispatch` | `notifications.dispatch.>` |
| `github` | `notifications.github.>` |
| `slack` | `notifications.slack.>` |
| `legion` | `notifications.legion.>` |
| `ghostwispr` | `notifications.ghostwispr.>` |
| `whatsapp` | `notifications.whatsapp.>` |
| `team` | `notifications.team.>` |
| `envoy_exceptions` | `notifications.envoy.exceptions.>` |
| `envoy_kept` | `notifications.envoy.kept.>` |
| `envoy_resume` | `notifications.envoy.resume.>` |
| `envoy_takeover` | `notifications.envoy.takeover.>` |
| `other` | every other subject: one the deployed stream carries beyond this build's list, or a newer build's subject during a roll |

The census reads the notification stream `ENVOY_NOTIFICATIONS` alone.
The CI lane `notifications.ci.` is on a stream of its own, which the census does not read, so no family counts its messages.

### Service durables

A service durable is a durable consumer of the notification stream that the census counts as a `service_durable` recipient ("Recipients of a stored message", below).
A session's consumer, `s-<session id>` in the fixed consumer naming mode and `session~<random>` carrying its session id in its metadata in the fresh one (the recognition `SessionConsumerSets` lists sessions by), and the census's own `envoy-stream-census` are not service durables.
A passed-over counter (`p-`) and an operator's ephemeral consumer (natstail, the `nats` command) have no durable name, so neither is one.

The `durable` label takes its value from one list in code, `servicedurables.Values`, and `servicedurables.Label` gives each durable's logical name its value (`bus.ServiceDurableOf`).
A durable's logical name is its consumer name, but for a fresh name of the listener's own durable in the fresh naming mode, `listener-<machine id>~<random>`, whose metadata names the durable and whose selection record the session consumers' selection bucket keeps under its key (`consumernames.DurableKey`): its logical name is the name before the `~`, so its label is `listener`, never `other`, and no label holds the random suffix.
The listener's own durable is the one service durable the fresh naming reaches; any other name, one that only looks fresh among them, is its own logical name.
A name that holds a key counts under its form with the key left out, so a machine or a project adds no value: no label holds a session id, a machine id or a project key.
A durable outside the list counts as `other`, the list's fixed fallback.
Each value has one kind of count, by where its acknowledgement is sent:

<!-- service-durable-values:start -->

| `durable` | The durables it names | Its count |
| --- | --- | --- |
| `delivery-events` | Dispatch's `delivery-events` (`bus.DispatchDeliveryDurable`) | acknowledgements, counted by Dispatch |
| `delivery-jobs` | Dispatch's `delivery-jobs` (`bus.DispatchJobDurable`) | acknowledgements, counted by Dispatch |
| `legion-state-events` | Dispatch's `legion-state-events` (`bus.DispatchLegionStateDurable`) | acknowledgements, counted by Dispatch |
| `listener` | every listener's machine durable `listener-<machine id>` (`bus.ListenerDurable`), with the machine id left out | acknowledgements, counted by the listener that sends them |
| `legion-go-dispatch` | the daemon's `legion-go-<project>-dispatch`, with the project left out | the messages its floor passed, counted by the census holder |
| `legion-go-github` | the daemon's `legion-go-<project>-github`, with the project left out | the messages its floor passed, counted by the census holder |
| `legion-go-wake` | the daemon's `legion-go-<project>-wake`, with the project left out | the messages its floor passed, counted by the census holder |
| `ossv-find-builder` | the OSS Verify Job's `ossv-find-builder` (`natsgrant.OSSVFindDurable`) | the messages its floor passed, counted by the census holder |
| `clickhouse-notifications` | ClickHouse's `clickhouse-notifications` (`bus.ClickHouseDurable`), which a listener's start creates | the messages its floor passed, counted by the census holder |
| `other` | every other service durable | the messages its floor passed, counted by the census holder |

<!-- service-durable-values:end -->

An acknowledgement counts where it is sent and when it is sent, so its count has no lag and no gap at a recreated durable or a change of counting listener.
`bus.DurableAcks` counts where a program sends its Ack or its Term, or answers the last delivery its delivery limit allows with anything but an acknowledgement (`Ended`).
`envoy_service_durable_acknowledgements_total{durable, outcome}` counts an acknowledgement as `acked`, and a message that a term or the delivery limit ends as `terminal`, never as `acked`.
The listener counts its machine durable under `listener` (`jetStreamDeliveryHandler`, `deliveryMessage.finalize`), whose limit is 20 deliveries (`consumerMaxDeliver`; a test build shortens it with `consumerMaxDeliverBuild`).
A last delivery that never reaches the program, as when its process stopped, counts in neither outcome.
Neither the listener nor Dispatch sends a term.
Dispatch counts each acknowledgement of its three durables, which set no delivery limit.
Its intake's give-up of an envelope after `headWriteMaxDeliveries` deliveries (30) acknowledges the envelope, so the give-up counts as `acked`, and also in `envoy_dispatch_intake_give_ups_total{durable}` as a give-up of Dispatch's own.
No count changes how a program delivers, acknowledges, naks or gives up.

The daemon and the OSS Verify Job serve no metrics, so for their durables, and for each durable outside the list, the census holder counts the messages the durable's floor passed.
At each read of the consumer list it reads each durable's acknowledgement floor (`AckFloor.Stream`, a stream sequence).
When a floor advances, `envoy_service_durable_floor_passed_messages_total{durable}` grows by the stored messages that match the durable's filter and whose sequences are above the old floor and at or below the new one.
The holder takes each stored message's subject and sequence from the stream with a headers-only reader in stream order (`bus.SessionConsumers.StoredSubjects`), and matches it against each durable's filter with the NATS wildcard helper.
The reader is a consumer of its own on the stream, with a name and no durable name, no acknowledgement and one copy in memory, which the holder deletes once the read is done; a holder that dies mid-read leaves it to the server, which deletes it once nothing has read it for its `InactiveThreshold` of 30 seconds.
It names no durable, so it is no service durable: a read of the consumer list that meets it, this listener's or another's, gives it no recipient, no floor and no position sample.
Each read runs from the floor counting's own read frontier, the stream sequence through which the holder last read the stream, to the stream's last sequence, and spans at most 100,000 stream sequences (`floorReadBound`) within one minute (`floorReadWait`).
A read that meets the sequence bound stops there, keeps that sequence as its read frontier, and the next read of the consumer list goes on from it, so the first read over a long retained stream classifies it over several reads, each sequence once; a read that passes the minute commits nothing, and the next read reads again.
That count is not a count of acknowledgements:

- It lags while an earlier message is held, since a floor does not pass a message that waits for its acknowledgement.

- It includes a message that the delivery limit ended, which the floor passes as it passes an acknowledged one, though only at a later acknowledgement: nats-server v2.15.1 moves the floor past an ended message when the next acknowledgement moves it, not when the limit ends the message.

- It counts only the messages that match the durable's filter, while a filtered durable's floor moves past every message that does not match.

A message that the floor counting cannot count is counted in `envoy_service_durable_uncounted_total{durable, reason}`, never in silence, and no message counts twice:

- `unread`: a sequence known to match that the stream removed before the holder classified it.
  A stream hole whose subject the holder never read counts here too, as an upper bound, since whether it matched the filter is unknown.
  So does, at the read that reaches a recreated durable's first floor, each sequence above that floor that the stream removed and that the old generation held pending, and, where the old filters do not match every subject the new ones do, every removed sequence there, whose match under the new filters is unknown.
  The checkpoint keeps, for each durable, the spans of sequences above its frontier that a read already counted as uncounted (each hole counted here, and each sequence counted as `bound`), so no later read counts one of them again: neither that recreated durable's read nor a read past a read that the read bound cut short.

- `recreated`: the durable was created again, with a new creation time (`Created`).
  The matching messages between the old durable's committed frontier and the first floor of the new one count here, by the old durable's filters.
  The checkpoint keeps each durable's `Created` beside its frontier, and keeps the old durable's identity while the durable is absent, so a delete and a create while no listener counts is never taken for a floor advance.
  A read classifies the interval as far as its read frontier reaches: until a committed read frontier passes the replacement's first floor, the checkpoint keeps the old generation's `Created` and filters and the replacement's `Created`, filters and first floor, and the next read goes on classifying the interval, this holder's or a successor's, ending at that first floor, never at a later floor of the replacement.
  The checkpoint also keeps each durable's starting floor in the epoch: the floor at the first read that tracked it, lowered to a replacement's first floor where that is lower, so its counted range runs unbroken from the starting floor to its frontier across its generations, and a new epoch starts it again at the durable's floor.
  A replacement whose first floor lies below the old generation's frontier counts nothing twice there: between the starting floor and that frontier the earlier generations counted every stored sequence their filters matched and every hole they read past, so the replacement counts only a stored sequence its filters match and the old ones did not, and no hole; at or below the starting floor nothing was read for the durable, so the replacement counts there as a first read does, a matching stored sequence when its floor passes it and a hole once as `unread`.
  One case cannot be counted exactly: a replacement whose filters match what the old ones did not, made below the old frontier, meets a hole there that was a sequence the old generation read as stored and unmatched and the stream removed since.
  It cannot be told from a hole the old generation already counted, so it counts nowhere, and the read that meets such holes logs one WARN naming the durable, their range and how many there are, the record of the loss.

- `bound`: the holder keeps at most 1,000,000 entries across all floor-counted durables: each pending matching sequence and each span of counted sequences takes one, at most 16 MB (`envoy_service_durable_pending_sequences` serves the pending sequences; a test build sets `-X main.floorPendingBoundBuild=<n>`).
  Past that bound, the durable that holds the most closes its lowest entries, pending sequences and counted spans alike, into one counted span, as many as frees the excess, in the same checkpoint commit, so its oldest pending sequences go first.
  A durable with one entry closes nothing, so a bound below the number of durables can be passed by at most one entry for each durable.
  Each sequence of the closed span that no span held counts here once: the pending sequences it closes, and the sequences between its entries.
  Those between them include sequences that did not match the filter, so past the bound `bound` is an upper bound, as `unread` is for a hole: closing them without counting them would leave a removed sequence that a later replacement's filters match counted nowhere.

- `other`: a reason outside the list.

A durable with no earlier checkpoint entry takes its current floor as its starting point.
A durable keeps its last known state, a durable the list answers as `missing` or `offline` among them, until a read of the consumer list leaves it out and `ConsumerGone` (`internal/bus`) answers that the server holds no such consumer.
The list is paged by offset in name order, so a consumer made or deleted during a read can move another's name past a page boundary, and an absence from the list proves no deletion: only the server's own answer to the consumer's info, that it holds none, does.
A listener that takes over the count restores each durable's pending runs and the read frontier from the committed checkpoint and reads on from there, so it counts each floor advance it did not see from the runs and the stream, or as `uncounted`; only a durable with no committed entry is read from its current floor, under the same bound.

Both totals are committed cumulative totals of the stream, not increments of one process ("The census bucket", below).
Each listener serves the totals of the newest committed checkpoint it holds, so a listener that does not count serves them too.
A reading first takes the newest `envoy_service_durable_floor_epoch_start_seconds` across listeners, then `max by (durable)` of the messages the floor passed and `max by (durable, reason)` of the `uncounted` among the listeners that serve that epoch start, and computes a window's change on those logical totals.
After a new epoch, a listener that still holds the old checkpoint serves the old epoch's larger totals, so a maximum over every listener would take the old epoch.
A reading never sums listeners, never takes each pod's `increase` before it selects the logical total, and never joins totals across different epoch starts.
Each listener serves `envoy_service_durable_floor_epoch_start_seconds` from the same committed checkpoint snapshot as both floor totals.
A missing checkpoint, one holding no state of any format, or one naming another notification stream identity starts a new epoch: its totals restart and its start time moves.
When the start changes, a reading names a new epoch with unknown coverage before it.
A listener's growth across a change of counting listener is its final total less the logical total it took over, not its total since its process started at 0.

`envoy_service_durable_ack_floor{durable}` is the position series: each durable's `AckFloor.Stream`, never its consumer sequence, from each paged read of the consumer list (`CONSUMER.LIST`, 256 consumers a page, every `ENVOY_STREAM_CENSUS_LIST_INTERVAL`, 5 minutes by default).
For the durables of one value, such as every `legion-go-<project>-wake`, it is the lowest floor, the one furthest behind.
Only the census holder serves it, and the other listeners serve no sample.
A listener that loses its hold of the count stops serving every sample of it at once, before its next read of the consumer list (`censusFrontier.lose`, `floorCounter.release`): at a fetch the server answers 423, at a pin check or a refused commit that finds another pinned client, and when it opens the census again.
It keeps serving the committed totals, and the checkpoint does not change.

In the fresh naming mode one logical durable can have several physical consumers at once: a candidate that `consumernames` creates before the durable's selection record publishes it, and a predecessor that is still held because its delete failed.
The record alone says which of them is the durable.
So at each read of the consumer list the census reads the selection record of each fresh-named durable it lists or holds a state of, each with one plain read of its key (`bus.SessionConsumers.ReadSelections`, `consumernames.KVStore.Read`), all within one request wait, and never a call that settles, adopts or writes a record or a consumer.
The listener's grant already holds that read (`natsgrant.KVRecordStore` of the selection bucket).
The consumer the record selects is the durable's one incarnation: its acknowledgement floor is the durable's position, under the durable's logical name, and its filters make the durable one `service_durable` recipient.
A consumer the record does not select serves no position, makes no recipient and takes no label of its own, `other` included.
When the record selects another consumer, the last one's position and filters retire, and the new one's count from the read that lists it.
A read of the record that proves nothing, a request that failed or did not answer in time, a key with no record or a delete marker, or a record whose names are none of the family's, switches nothing: the durable's contribution stays the last known one, its last position and its last confirmed filters, as for a consumer missing from an incomplete list, though the list reads its consumer's floor further on.
Where the census holds no state of the durable yet, it takes none until a read of the record answers: the holder serves no position of it, and the census judges no batch while the list holds a consumer of it, since its eligibility is unknown, never no recipient ("Recipients of a stored message", below).
Such a batch is held as a batch is held for any other missing evidence, unacknowledged and counted in `envoy_stream_census_pending`, and the census logs once for each such durable, naming its logical name, that its first selection record cannot be read.
A record that answers and selects no consumer is no unknown: the durable has no incarnation, and no recipient or position.
The listener's own durable is counted by its acknowledgements where the listener sends them, so the floor counting makes no floor-passed or `uncounted` total for it in either mode, and the selection record decides only its identity and its position; `recreated` stays the floor-counted durables' reason, and none of them uses the fresh naming.

### Labels kept whole

The registration and live-session series preserve the plugin and version that the session names, and the webhook delivery counter preserves its route, event and hook, within the forms and combination limits below.
No label holds a session id, a role name, a topic or a hook URL.
A value outside its form becomes `other` in that label alone.

| Label | Its form | Expected count |
| --- | --- | --- |
| `plugin` | empty or printable ASCII, at most 64 bytes | 3: the deployed plugins |
| `plugin_version` | empty or printable ASCII, at most 64 bytes | one for each deployed version of each plugin |
| `route` | the handler sets `github` or `slack` | 2 |
| `event` | lowercase ASCII letters, digits and underscores, at most 64 bytes | 19: the 17 events of the action list (below) and the 2 Slack kinds |
| `hook` | empty, `none`, or at most 20 decimal digits | 2: the App's one webhook and Slack's `none` |

`envoy_registrations_total` and `envoy_live_sessions` share one table of at most 1,024 pairs of plugin and version per listener process, so the two stay in step: a pair the counter names is a pair the gauge names.
OpenTelemetry's [cardinality limit](https://opentelemetry.io/docs/specs/otel/metrics/sdk/#cardinality-limits) is per metric; this shared table departs from it to keep that agreement.
A new pair past that cap becomes `(other, other)` in both metrics.
The table is expected to hold one pair for each version of the 3 plugins that registers while the process runs: at the busiest release rate seen, about 6 to 9 new pairs a day, so a process would run about 110 days before it filled the table.
The registration counter has at most 3,075 samples: 1,024 admitted pairs and one overflow pair, each with its three `resume` values.
The live-session gauge has at most 1,025 samples and adds every live session whose pair was refused to its overflow sample, so its sum still counts the live sessions.

`envoy_webhook_deliveries_total` admits at most 64 combinations of route, event and hook per process of each program that serves it, the listener and the webhook intake receiver ("Webhook deliveries", below), each with a table of its own under the same forms and cap.
Slack's two fixed combinations, `(slack, message, none)` and `(slack, mention, none)`, occupy two slots from the start.
A new combination past that cap becomes `(route, other, other)`: the handler's route keeps its value.
The table is expected to hold 19 combinations: `github` with each of the 17 events and the App's hook, and Slack's two.
The combination whose client-chosen labels are all `other` consumes no slot in either table, whether supplied directly or produced by form checks.
A combination whose event is `other`, by its form, past the cap or as sent, carries the action `other`, or `none` where its payload has no action: its event no longer names the schema its actions come from.
The webhook counter has at most 8,592 samples in a listener: each of the 62 remaining combinations can serve the 21 actions of `pull_request`, plus `none` and `other`, with six results (138 samples); the two Slack combinations and the GitHub overflow combination each serve `none` and `other` with six results (12 samples).
The receiver's has at most 7,160, from the same table and action lists with its own five results (its four and `other`): each of the 62 remaining combinations serves 23 actions with five results (115 samples), and the two Slack combinations and the GitHub overflow combination each serve `none` and `other` with five results (10 samples).
Each table logs one WARN at its first combination past the cap (`cause=limit`), and none at a later one, naming the metric that first refused and the original refused values, each limited to 64 bytes in that log: one for webhook deliveries and one shared by registrations and live sessions.
A value outside its form logs nothing: it already shows as `other` in its own label, and must not use up the WARN that tells an operator the table is full and real new builds or hooks now count as `other`.
The route-only webhook refusal and body-size metrics have no client-chosen event or hook label: their routes remain the two handler values.
The listener's refusal counter has at most six samples (two routes, three reasons); the receiver serves none, and counts its refusals in `envoy_intake_refusals_total` (`cmd/intake-receiver/README.md`).
Each program's body-size histogram has at most 22 samples (two routes, eight explicit buckets plus `+Inf`, sum and count), and its maximum gauge two.
The CI observation metric keeps its four fixed outcome values.

A registration from a client that predates the plugin fields names no plugin and no version, and counts under the empty value of each; the listener trims both before it counts or stores them, so a value of spaces alone is the empty value too.
`envoy_live_sessions` reads the plugin and version the session's stored registration names, the same trimmed values.

A whole value is not known before it comes, so a series with labels kept whole serves no sample of a tuple of whole values before that tuple's first count.
From that count on, the tuple serves every value of the series' other labels that the tuple can take, from their lists in code, `other` among them, each at 0 until counted (`metrics.WholeLabels`).
For `envoy_webhook_deliveries_total`, a tuple's `action` values are its event's own actions from the action list (below), with `none` and `other`, each with every `result`: a first delivery of `issues` serves the 16 actions of `issues`, `none` and `other` with each of the six results, and no action of another event, so a tuple serves only the series its event can count.
An event outside the action list, an event counted as `other`, and a Slack kind serve `none` and `other` alone.
`envoy_webhook_refused_total` serves every `reason`, and `envoy_webhook_body_bytes` and its maximum their one series, for each `route` from its first count.
`envoy_live_sessions` is read at each collection, so it serves one sample for each admitted pair with live sessions, plus one summed overflow sample when needed, and none for a pair no live session names.

### Webhook deliveries

`envoy_webhook_deliveries_total{route, event, action, hook, result}` counts each delivery whose signature verifies, once, in each program that serves a webhook route: the listener's webhook handler (`internal/webhook`) and the webhook intake receiver (`internal/intake/receiver`), from one declaration of the series, its label table, its forms and the action list (`internal/webhookseries`).
A reading takes the deliveries series of the program that serves the public route.
The listener counts before the CI branch returns, the branch where a pull request's check events update the CI record and publish nothing (`contracts.GithubCIObservations`), so the deliveries that feed the CI record, about 91% of all deliveries, count too.
`action` is the payload's `action`, read for every verified GitHub delivery, through the action list (below): `none` for a delivery that carries no action, as one of an event whose schema names no action, such as `push`, `status` and `ping`, never does, and `other` for an action the list does not hold for the delivery's event, an event outside the list included.
A Slack delivery's `event` is its kind (`contracts.SlackKind`), and its `action` and `hook` are `none`.
`result` says what the program did with the delivery, from a list of each program's own.
The listener's:

- `published`: it published the delivery's envelopes, the delivery's logical publish ("Logical publishes", below).

- `ci_recorded`: the CI branch took the delivery's check observations, and nothing was published.

- `ignored`: it published no envelope and recorded nothing.

- `refused`: it refused the delivery after the signature verified: a body that is no JSON, or a GitHub envelope that fails validation, each answered 400, or an envelope or a check observation the bus refuses (`bus.ErrRefused`), answered 422.

- `failed`: its CI record or an envelope's publish failed, and the handler answered 503, so GitHub delivers it again; each redelivery counts as a delivery of its own. A publish that a clustered stream holds in process from an earlier delivery of the same event (`bus.ErrDuplicateInProcess`) is answered 503 too and counts here.

- `other`: a result outside the list.

The receiver's:

- `stored`: the delivery stream acknowledged the delivery, which `envoy_intake_deliveries_total` counts `stored` too.

- `duplicate`: the stream acknowledged it as a duplicate of a delivery within its window.

- `ignored`: a Slack `url_verification`, which the receiver answers with its challenge and stores nothing of.

- `refused`: every other answer after the signature verified: a Slack body that is no JSON object (400), and a full store, a store error, a request whose bound ended before its answer, or a delivery no stored message holds (503).

- `other`: a result outside the list.

The receiver reads a GitHub delivery's `action` with a scan of its body (`webhookseries.BodyAction`), in the handler after the signature check and before it builds the delivery's message, whatever the body's size: the first top-level member named `action`, read through the action list as the listener reads it, so a value that is no string or is empty counts `none`, and the scan stops there.
The scan reads a member's name with its escapes, so `"\u0061ction"` names `action`; it skips each member before that one without decoding it, in one loop with no recursion, allocates the action's value alone, and reads nothing of the body after it.
A body in which the scan reaches the body's end, or malformed JSON, before a top-level `action` takes `none`, a value nested deeper than 256 levels before it among them, and a body malformed after its action keeps that action.
So the receiver's label equals the listener's where the body is valid JSON, names `action` once at its top level and nests no deeper than 256 levels before it: a body malformed after its action keeps that action in the receiver, where the listener answers 400 with `none`, and of a repeated `action` the receiver takes the first and the listener the last.
A Slack delivery's kind is read by the same scan, from the first top-level `event` and the first `type` within it (`webhookseries.SlackKind`), by the rule of `contracts.SlackKind`.
The scan's time counts against the request's bound, 7 seconds for GitHub and 2 for Slack, as the body's hash does, so a request near its bound can end 503 `store_timeout`: on the repository's gVisor test pod, a 26 MB body took under 20 µs with its action first and from 29 to 55 ms with no action, which the scan walks whole.
The count holds no part of the body's charge, which the handler or the store's worker gives back at its own end, and is made as the handler returns.

A delivery that the listener's route refuses before its signature verifies counts in `envoy_webhook_refused_total{route, reason}` instead, with no event and no hook, so a refused delivery adds no event or hook value; the receiver counts it in its own `envoy_intake_refusals_total` and `envoy_intake_deliveries_total`, and in no webhook series.
Its `reason` is `missing_headers` for a GitHub delivery with no `X-GitHub-Delivery` or no `X-GitHub-Event` header (400), `invalid_signature` for a signature that does not check (401, `verify.Github` or `verify.Slack`), or `other`.
The signature covers the body alone: a verified body sent again with other unsigned `X-GitHub-Event` and `X-GitHub-Hook-ID` headers can choose other event and hook values, subject to the forms and combination limit in "Labels kept whole".
`envoy_webhook_body_bytes{route}` observes the body size of each delivery that `envoy_webhook_deliveries_total` counts.

`envoy_ci_observations_total{outcome}` counts each check observation of a webhook delivery that the CI record folds (`cistore.Store.Record` for a check run, `cistore.Store.RecordSuite` for a check suite), by what the record's rules decided (`cistore.Decision`): `new` for a check run or a suite the record did not hold, `transition` for a held one whose state the record took as new (a newer run of the check's name, an older run the record keeps beside it, or a later state of the same run or suite), `repeat` for an observation the record holds already or holds a newer one of, a redelivery, a duplicate or a late copy, and one that restores only a field an earlier writer dropped (a run's App or start, a suite's pull request listing), and `other` for a decision outside the list.
An observation whose write fails counts nothing here; its delivery counts as `failed`, or as `refused` for a write the bus refuses.

### The action list

The `action` label takes its values from one list in code (`internal/webhookseries/githubactions.go`): for each event of `appEvents`, every action that `octokit/webhooks`' schema names at the pinned commit `aa80c24a3f55354465b8b1438d33dd5602956d0d`.
An event's actions are the names of its files `payload-schemas/api.github.com/<event>/<action>.schema.json`, and an event whose directory holds only `event.schema.json` has no action, so its deliveries count as `none`.
An action outside the list counts as `other`, so for a combination that keeps its event, `other` takes only an action that the schema does not name.
`appEvents` is the union of the events that the App's webhook delivers and the events that an approved spec subscribes the App to, each entry with its source beside it:

| Event | Source |
| --- | --- |
| `check_run` | the App's live events (`gh api /apps/legion-envoy --jq .events`, kept in `internal/webhookseries/testdata/legion-envoy-app-events.json`) |
| `check_suite` | the App's live events |
| `issues` | the App's live events |
| `issue_comment` | the App's live events |
| `merge_group` | the App's live events |
| `pull_request` | the App's live events |
| `pull_request_review` | the App's live events |
| `pull_request_review_comment` | the App's live events |
| `push` | the App's live events |
| `repository` | the App's live events |
| `status` | the App's live events |
| `workflow_run` | the App's live events |
| `installation` | the events GitHub sends every App, whatever it subscribes |
| `installation_repositories` | the events GitHub sends every App |
| `github_app_authorization` | the events GitHub sends every App |
| `ping` | the events GitHub sends every App |
| `workflow_job` | an approved spec that subscribes the App to it, outside the App's live events; its actions at the commit are `completed`, `in_progress`, `queued` and `waiting` |

The schema's event directories and action files at that commit are committed fixtures, and a test reads the list in code against them: it fails, naming the event and the action, for an action the schema names that the list lacks and for one the list holds that the schema does not name.
The App's manifest, `scripts/github-apps/envoy.json`, subscribes 9 of these events (`default_events`), each among the App's live events, and a test holds that.
A corpus of webhook deliveries that takes its mix of events and actions from this list reads the same source as the label.

### Registrations and live sessions

`envoy_registrations_total{plugin, plugin_version, resume}` counts each registration the listener admits, where it answers it 200 (`answerRegistration`), so each request counts once on the listener that answers it, and each renewal counts as a registration; `resume` is `yes` for a registration that carries a resume point (`delivery.resume`) and `no` for one that does not.
`envoy_session_topics` observes, at the same answer, the topic count of the interest row the registration stored, the session's agent subject among them, one `agent` topic for each session; a session registers about every 103 s, so each session weighs alike.

`envoy_session_starts_total` counts each registration write that landed where no registration of the session stood: the write's winning attempt read an absent key, a delete or purge marker, or a stored value that is no registration (`session.SessionRegistry.PutWithin`).
A renewal, whose winning attempt read the session's registration, counts none, and so does a write the bucket refused.
The process whose write was answered counts it, inside the bounded bucket call (`bus.BoundedOn`).

`envoy_session_ends_total{how}` counts each delete that removed a session's registration, as its answer showed, by how it ended, once, by the process whose delete was answered, inside the bounded bucket call:

- `clean_stop`: a clean stop (`DELETE /v1/sessions/{session_id}`) that deleted the session's registration, by either of the route's deletes: the unconditional one (`session.SessionRegistry.Delete`) and the conditional one (`session.SessionRegistry.DeleteIf`).
  A stop of a key already absent deletes nothing and counts no end, though the route answers it as a delete; a value that does not decode as a registration, or a server-written value the leader classifies as such, counts no end either.

- `reaped`: a record the session reaper deleted past the gone horizon (`session.SessionRegistry.ReapSessions`), at the revision the pass judged; a delete the bucket refused, because the session registered again or another listener's pass deleted the record first, counts none.

- `other`: the fixed list's value for anything else.

A write or a delete goes out under its caller's context (`bus.KeyValue.UpdateWithin`, `DeleteWithin` and the deletes beside them), sent under a context that ends shortly before the caller's own deadline, so it can land after its wait ended, and the call then returns that context's end, which shows nothing of whether it landed.
A write is answered when the server's answer reached its native call, also after the caller stopped waiting or after a reconnect: a success, or an answer that shows the write did not land, such as a refusal for a revision another write moved.
Every other end of a native call that may have sent the write leaves it unanswered: any context's end, the first send's own deadline among them, which ends 100 ms (`noStreamMargin`) before the caller's, the reaper's own publish wait, and the loss or the close of its connection.
Each write counts once, when its native call ends, not when it is sent and not when its caller's wait ends: a lost connection ends that wait, but the call can still be answered after it.
An unanswered write counts in `envoy_session_unanswered_writes_total{kind}`, once, by the process that sent it, and in neither starts nor ends, where the same read that decides an answered start or end found it would be one: `kind` is `start` for a write whose attempt read an absent key, a delete or purge marker, or a value that is no registration; `clean_stop` for a clean stop's delete whose own fencing read found a registration (the unconditional delete's leader read, the conditional delete's read for the stop); and `reaped` for the reaper's delete of the record its pass judged.
A call that `bus.BoundedOn` never started because its caller had already stopped waiting, and a send the bus proves unsent, count nothing; any other end of a native call that may have sent the write counts, though nothing may have been sent, so the unanswered count is an upper-bound term.
A reading takes starts and ends as lower bounds and adds the unanswered count of the same kind for the upper bound: an unanswered write may have landed or not, and nothing is inferred about it.
The three counters are process-local, as the logical publishes' are ("Logical publishes", below): a process exit loses every start, end and unanswered write counted after its last externally retained sample, and with no retained sample its whole counting lifetime, and a process that ends with a write on the wire counts it nowhere.
Unanswered writes are most likely at a process's stop, so both bounds hold only within the samples retained of each process.

No local cache expiry, prune, change replay or reconcile counts a start or an end.
A record the bucket's maximum age drops is in no count: JetStream delivers no notice of that expiry, and each listener's copy drops the row on its own; this happens when no reaper deletes the record between the gone horizon and that age (by default the horizon plus one hour, `session.BucketMaxAge`).
A server-written copy under a session key at its source's own sequence can be read as a registration: a conditional stop or a reaper pass that deletes it counts one end (`clean_stop` or `reaped`), while a registration written over it reads as a renewal and counts no start.
So starts minus ends is no count of live sessions; `envoy_live_sessions` is.

`envoy_live_sessions{plugin, plugin_version}` and `envoy_roles_held` report this machine's live sessions and the roles they hold: the registrations the listener's session copy holds that name this machine and read live (`session.Live`), by the plugin and version each names, and the roles the role claim copy names for those sessions.
`envoy_roles_held` reports no sample while the claim copy cannot answer (`store.Registry.RoleViewErr`).
Only the process that holds the machine's durable binding reports them, so during an orderly handover two processes of one machine id, as in a rolling deploy, report the machine's sessions once.
The collector reads the owned state that `sessionRelays.setOwned` keeps, and makes no second ownership flag.
It reports a sample only while the process holds the binding, has not begun to stop, and holds positive binding evidence younger than 90 seconds.
With no evidence, expired evidence or the binding not held, it reports no sample, not 0.

Positive binding evidence comes from two places:

- Each successful bind or rebind, which publishes its evidence into the listener's holder for its binds before its `setOwned(true)` ("Relay log records", below).

- Each successful `ConsumerInfo` read of the machine's durable, for the current binding generation and subscription subject, that does not find the durable unbound (`durableUnbound`), stamped with the time the read started on the monotonic clock, not the time it completed.
  An answer for an older binding generation or another subscription subject is ignored.

A failed read never renews the evidence, and neither does a probe that returns nil after an unclassified error or an interrupted confirmation wait, nor a health pass that stops at a cache failure.
The 90-second bound is checked each time `/metrics` collects the gauges, not by the self-health monitor.
Ninety seconds allows the monitor's 30-second cadence and a normally bounded probe, without taking that cadence as a deadline.
So after an unclean loss of the binding, the old process's contribution stays only until 90 seconds after its last positive evidence, and its first collection after that reports none; until then, a fleet reading can count the machine's sessions in both processes.
While confirmation fails or is skipped, a holder's gauges can undercount once its evidence expires.
The evidence and its expiry change no delivery: an expiry sends no NATS request and changes no relay state.

### Deregistrations

`envoy_session_deregistrations_total{result, caller}` counts each request `deleteSessionHandler` ends, once, decided at the route's first final status write and never revised.
If the caller's own request has ended by then, the request counts `abandoned`, whatever status follows, 200 included.
The route's own context (`r.Context()`) does not tell that: a deregistration is carried out after its caller goes (`stopOutlivesItsCaller`), so the count reads the context of the request the caller sent (`callerContext`).
Otherwise it counts what the route writes:

- `deleted`: a 200 that removed the registration, or a delete, conditional or unconditional, of a key already absent.

- `kept_another_instance`, `kept_later_registration`, `kept_lost_race`: the three 200s that kept the registration (`session.EntryKeptForAnotherInstance`, `session.EntryKeptForALaterRegistration`, `session.EntryKeptAfterLostRace`).

- `refused`: every 4xx the route writes.

- `unavailable`: every 5xx the route writes, the store errors `writeStoreError` answers among them; the route's own bounded context ending while the caller's request is live is `unavailable`, not `abandoned`.

`caller` is `daemon_clean_stop` for a request `daemonCleanStop` admitted, and `session` for every other.
A request the listener's authentication refuses before the route runs is not counted here, and neither is the consumer delete after the answer (`deleteAfterAnswer`), whose outcomes are its own.
A panic before any status counts nothing, and one after the first status leaves the count that status made; the count changes no answer and no panic handling.

### Role sends

`envoy_role_sends_total{path, caller}` counts each role send once, by its path: `publish` for a role publish, as the publish route hands it to `sendToRole`; `send_mark` for a send marked with a role whose target does not hold it, as the send route hands it to `answerRoleSend`; `core_lane` for a role message the core role lane takes (`coreNATSDeliveryHandler`), as it resolves its holder (`resolveRoleForward`), and not again where a stale resolution is made again; or `other`.
Its `caller` is the class of the caller:

- `session`: a broker token.

- `daemon`: a daemon caller (`daemonCaller`).

- `dispatch`: the verified Dispatch principal.

- `service`: another OIDC or Google identity.

- `shared_token`: the shared token.

- `core_unverified`: the core lane, which names its caller only in the envelope's unverified `SourceSession`.

- `other`: a class outside the list, such as a request the open `/v1` admitted with no credential.

Each role send writes one INFO line, `listener role send caller`, with the caller's class (`caller_class`), its principal or session (`caller`) and the path (`path`): the broker token's session, the verified principal of an identity token, and for the shared token, an open request and the core lane the request's or envelope's own unverified `source_session`.

### Relay replies

`envoy_relay_replies_total{word}` counts each reply on a relay frame's reply subject once, by its word: `received`, `progress`, `done` and `nak` (`bus.RelayReply*`), and `other` for any other word.
The relay's reply handler (`sessionRelays.onReply`) counts a reply in the relay record that holds the reply's token, found by that token, so a session's two relays never count each other's replies.
A reply whose token no record holds, as one to a frame whose relay ended and whose record the relay finisher dropped, counts once by its word too.
The answer that the edge's relay socket writes itself for a frame it withholds (`Envoy-Relay-Answer: withheld`, "Receipts and the boundary", above) is no session's reply and counts nothing here: the relay counts it as its refusal.
The count changes neither the outcome counts nor how the relay handles a reply.

### Logical publishes

`envoy_logical_publishes_total{producer, transport}` counts each logical publish once at its producer's boundary:

- `listener_publish`: each request to the `/v1/messages/publish` handler (`publishHandler`) that reached its producer's publish with its envelope.

- `listener_send`: each request to the `/v1/messages/send` handler (`sendHandler`) that reached its producer's publish with its envelope.

- `webhook`: a verified GitHub or Slack delivery that enters its envelope-publish handling, begun once before its envelope loop and counted once an envelope reached the publisher, so a delivery that makes several envelopes, as a comment that mentions the trigger does, is one logical publish.

- `dispatch_outbox`: only event ids returned by the guarded `published_at IS NULL` update in `recordBatch`, after its transaction commits.

- `other`: a producer outside the list.

The webhook intake receiver serves no producer and counts no logical publish: it stores each delivery for the intake processor and publishes no envelope, so its store is no handling of a delivery.

A listener request reaches its producer's publish at its first call of one with its envelope: the send or topic publish (`publishHeld`), a role forward (`sendToRole`), a hand-off's publish to a Legion daemon (`handOffToLegion`), or a request-owned keep for a role's next holder once `keepsNothing` passes (`keepRoleSend`, `roleSend.noHolder` through `keepForNextHolder` with the request).
From that call it counts one logical publish, whether the publish stored anything, was refused, sent nothing, or got no acknowledgement: the count does not wait on storage, an acknowledgement or a send.
A request the handler answers before such a call counts none: one refused for its method or its body, and every refusal of the route's own before it, such as a send to a session no store knows, a topic that reaches no session, a sender over its limit, a keep `keepsNothing` refuses before any publish (at an edge listener or for an unkeepable role), or a role publish the listener answers from the forward it already stored for the same key, with nothing forwarded.
A request refused before reaching its handler does not count either.

`transport` is `core` when the operation selected only core NATS and `jetstream` when it selected only JetStream.
Each native publish entry reports the transport it selected before any check that can end it unsent (`publishAckOnAs`, which the by-key publishes of the send and publish routes reach too, `publishStoredAck`, `PublishRetained`, `PublishCI` and `startStoredForward` in `internal/bus`), so an operation that ends before its send, with no connection or on a refused subject, still counts that transport.
An operation that selected both known transports counts once under `other`, never once per transport.
An operation whose selected transport was not observed uses `unobserved`, which takes precedence over either known transport and their mixture.
It is not a send that nobody saw.
In the outbox it has two sources: a role destination an earlier hold recorded, and a committed event with no send at all, which includes every event with no destination, such as an ownerless event (below).
For the listener and the webhooks it is a publication that counted and then ended before any publish entry selected a transport; a delivery the CI lane refuses before it builds its envelope (`errCILaneNoGUID`, `errCILaneNoObject`) counts no publication at all.
`envoy_logical_publish_records_total{producer}` counts native evidence of stored records across envelope, topic, rename and session copies.
A native non-Duplicate acknowledgement adds one record without a readback.
`envoy_logical_publish_retries_total{producer}` adds one retry for each server-answered refusal, including stream-full, and each native Duplicate acknowledgement.
An unanswered send adds neither a record nor a retry.
Neither unknown followed by Duplicate, `Resent`, a nil error nor a producer's later delivery verdict proves ownership of a stored record.
A later non-Duplicate acknowledgement counts its own new record and resolves no earlier lost acknowledgement.
A local no-send and a backoff without a send add neither a record nor a retry.

The listener uses only ownership reads its delivery path already makes: `publishHeld`, `roleSend.heldCopy`, `answeredLateForward`, `answerHandedOff` and a request-owned keep's `heldKeptRoleCopy`.
After a Duplicate, a stored `EventID` matching the request's original fresh `sender.eventID`, before `answerStored` changes the answer, adds one record for the actual subject and message id, once in the operation.
A successful mismatch resolves ownership to another request only when the outgoing envelope carried this request's original fresh id.
A `pastWithdrawn` forward instead retains an earlier sender's `EventID`; even a successful read cannot establish which request stored it after a lost acknowledgement.
That outcome stays unresolved and counts no record.
Webhooks and the outbox use native acknowledgements alone: webhooks add no readback request, and the outbox adds no per-attempt envelope or header.

Each unresolved outcome emits exactly one WARN naming `producer`, `subject`, `message_id` and `cause`.
A failed existing ownership read uses `readback_failed`, including request-owned keeps, role forwards and hand-offs.
An outcome with no qualifying ownership read uses `no_readback`, including webhooks, the outbox and inherited-ID forwards.
The warning is emitted while handling the Duplicate or when handling or the publisher hold ends if still unresolved, never at both points for the same outcome.
An unresolved outcome is not proof of zero storage.
Outbox records count at their native acknowledgements even when another destination later releases or blocks the event.
The outbox retains that evidence across scans while this process holds the publisher hold; a failed database recording and replay count no logical publication until the first committed guarded transition.
Neither `settleEvent`, `done.published`, the first send nor `backOffAttempt` is that counting point.
The end of the hold reports unresolved outcomes and drops their evidence, since the next holder may publish those events.
A later hold cannot recover ownership from that discarded evidence.
The committing hold uses the transports its own native sends selected.
A destination that is not a role route proves `jetstream`: the outbox sends topic and session destinations only through `window.PublishAsync`.
A role destination recorded by an earlier hold makes the logical publication `unobserved`, whether that hold forwarded, kept or skipped it: its recorded role subject does not distinguish those paths.
A committed event with no native send and no earlier recorded destination uses `unobserved` too: an event with no destination, such as an ownerless event, commits published with no send.
No transport or ownership evidence is retained across holds, and transport classification emits no WARN.
A fallback pass's held copy is a destination of an event whose own logical publication its batch counts: the copy's records and retries count under `dispatch_outbox`, and it adds no logical publish. It shares its event's pending evidence when this hold has it; otherwise its evidence lasts only the pass.
There is no given-up publication: reaching `DeadLetterAttempts` logs and continues retrying.
A pending event can therefore have partial records and proven retries but no logical publication yet.
A CI-only webhook delivery, an ignored one and one refused before its first publish, as an envelope that fails validation is, publish no envelope and add no logical publish.
A repeated HTTP delivery is a new handling and another logical publish, which can store no record, since the stream deduplicates it.
Internal wakes, internal kept copies (`keepRoleLaneMessage`, takeover copies, handover copies, withdrawal marks and the async drain), cursors, resume records, exceptions and frames are no logical publishes, carry no request observer, and add no records or retries; the census counts their stored records ("Recipients of a stored message", below).
A request-owned keep for a role's next holder (`keepRoleSend`, `roleSend.noHolder`) publishes over JetStream under the request's observer, so a keep-only request counts under `jetstream` with its stored record or retry, and a role publish that tried a core forward, sent or not, before falling back to keep counts under `other`.

These counters are process-local and do not form a common atomic multi-counter cut.
A process exit can lose outcomes before their native observation, an outbox commit before its logical publication is counted, and increments after the last externally retained sample.
With no retained sample, an exit can lose the process's whole counting lifetime.
Scrape cadence, process-lifetime metadata, an HTTP write and WARN logs provide no numeric time or count loss bound.
The counters are no durable ledger of publications, and a reading joins no lifetimes and claims no exact attribution to a producer across these gaps.
The stored-message census remains the source of stored-message totals, with its independent coverage rules.

### JetStream API requests

A JetStream API request is each message a program sends on `$JS.API.` other than `$JS.API.CONSUMER.MSG.NEXT.`, which goes through `PublishRequest` and reaches no trace callback.
A stream publish adds no API request, and a `CONSUMER.MSG.NEXT` adds no attempt, no answer and no refusal, a denied one included.
Each counted program observes three sets apart, by API family, with no patched nats.go and no state or id for each request:

- SDK requests: each `ClientTrace.RequestSent` of a legacy or a typed JetStream context counts one attempt, and each `ResponseReceived` counts one answer by its code, `none` for an answer with no error; nothing else counts an SDK attempt or answer, and both have `origin="sdk"` and `caller="none"`.
  This covers direct calls, compound methods, internal lookups, the requests of an ordered consumer's reset, cleanups and retries: each retry the SDK sends is one more attempt.
  No outer SDK return classifies an individual request or gives it a repository caller.

- Raw requests: a one-request sender of this repository that goes through neither trace counts its attempt, its answer by code and its proved no-publish refusal at its own send and reply boundary, with `origin="raw"` and its caller.
  A refusal counts only against an attempt that the same boundary counted, and a validation exit before the boundary sends nothing and is an operation outcome only; so is a consumer call the marker gate refuses unsent in the fixed naming mode (`bus.ErrMarkerUnread`).
  A request of the same sender on a subject outside `$JS.API.`, a selection record's write to its key, which the bucket's stream acknowledges, is a publish and no API request: it counts no attempt, answer or refusal.

- Repository operations: each inventoried operation of this repository, such as `namedRequests.AddConsumer`, counts its final returned outcome once in `envoy_jetstream_operation_outcomes_total`, with its caller: `success`, `coded_error` for a returned coded API error, or `returned_error` for another returned error, and its `kind`, `api` or `publish`.
  Its code describes the returned value, never an answer the server gave an individual request, and one operation is not one request.
  The inventory is: each method of a legacy context that sends a request (`AddStream`, `UpdateStream`, `StreamInfo`, `PurgeStream`, `AccountInfo`, `GetMsg`, `GetLastMsg`, `AddConsumer`, `UpdateConsumer`, `ConsumerInfo`, `DeleteConsumer`, `KeyValue`, `CreateKeyValue` and `Subscribe`) and the create of a copied bucket's create-only open (`createStream`), which sends a raw `STREAM.CREATE` on a client's own context and the SDK's `AddStream` on another, counted by the outermost wrapper of the call, the refusal reads (`refusalReads`) of the client's own context and of a bucket call's, so a compound call such as `AddConsumer`, a lookup and a create, is one operation, and a refusal that answers a call before its send does is that call's outcome; each raw one-request sender, whose outcome counts once, a check before its send included; each stored publish, forward and publish window send, of kind `publish`; and each request of the session consumers' selection store, a record's read of kind `api` and a write to a key of kind `publish`, whose outcome is what the request returned: its error, or the error object its answer carries.
  A typed context's calls, a bucket handle's reads and watches and the census's reads, are SDK requests and no operation, but for the typed create of ClickHouse's durable (`Client.EnsureClickHouseDurable`), one operation of the caller `durable`.

No set is added to or subtracted from another: an operation outcome enters no request count, and no request count stands for operations.
An SDK request that gets no response callback, as at a timeout, a no-responders, a permission denial or a closed connection, gives no answer and no refusal, and stays in the unresolved balance B ("The counter bank", below).

A counted use of a listing method of the legacy context (`ConsumerNames`, `ConsumersInfo`, `StreamNames`, `Streams` and the like) would lose its pages: in nats.go v1.55.0 each builds a context of its own that drops the trace, and hides a page that gets no answer by closing its channel.
So `migrateLegacyConsumerFilters` lists consumers with a paginated request of this repository's own, `$JS.API.CONSUMER.NAMES` with its offset (`bus.StreamConsumerNamesSubject`), on the connection that ensures the stream, which at a start is the one the client is installing, before it is the client's, under the ensure's context and the client's request wait.
Each page is a raw attempt of the caller `stream_subjects` and one operation of that caller, as each page of a bucket's key list is: the list is one request a page, and no operation of the inventory holds the whole list.
A coded, denied or unanswered page, and an answer that holds less than the page its count says it holds, returns its failure to the migration, which never reads a failed list as an empty one.
The listener's and Dispatch's grants hold the read of the names, `bus.StreamConsumerNamesSubject` (`natsgrant.Listener`, `natsgrant.Dispatch`); of the programs that start a stream, no other's grant does. The measurement grants (`natsgrant.Measure`, `natsgrant.JSRead`) and the operator hold's release (`operatorReleased`) hold it too, for reads of their own.
Dispatch's grant reads no consumer but its own durables and its listener's.
The listener beside `envoy-dispatch` shares that grant and owns the stream (`bus.ConnectOwningStream`), so a start of it that migrates a stream still carrying the role lanes lists the names and returns the refusal of the first other consumer's info to its caller, rather than taking the consumers it may not read for none.
`envoy-dispatch` itself connects with `bus.Connect` and does not attempt the stream migration.

The counting is observation only.
It adds no preflight refusal, request serialization, context substitution, early return, wait or retry, and keeps each request's options, context, timeouts, returned value and error, so a program's requests behave the same with the counts on and off.
The SDK observer is the trace alone, on every context factory (`bus.JetStreamOn` for a legacy context, `bus.NewJetStreamOn` for a typed one, `wrapKeyValue`'s typed handle and each context the SDK derives from it), the raw observer is the one-request sender alone, and an operation counts at its one boundary of the inventory, so no delegate above or below it counts it again.

A program counts in one bank by connecting each of its clients with `bus.WithJetStreamAPIBank`.
Every JetStream context built on such a client's connection carries the bank's trace: the client's own (`Client.JS`, built again on a connection that replaces a closed one), its stream's ensure and subject reads, each context `bus.JetStreamOn` and `bus.NewJetStreamOn` build on the connection, which find the client that owns it, and each bucket handle opened on it, with the legacy push context nats.go derives from the handle for each watch.
A context built with a `ClientTrace` of its caller's keeps it: the observer is the context's last trace and calls the caller's first, so `StreamInfoTime` and `ConsumerInfoWithTime` still read the time on their answer.
Each raw sender counts in the bank of its client, `internal/bus/kvrecords` and `bus.ServedStreamConfig` in that of the client that owns the connection each is given (`bus.JetStreamAPIBankOn`), and `internal/topology`'s one sender in the bank its caller gives it (`topology.CountedIn`).
A client without the option, and a connection no client owns, count nothing and send what they sent before.
So does an `internal/topology` Requester given without `CountedIn`.

The counted programs are the listener, with its main and edge connections, Dispatch's server, Dispatch's `redeliver-webhooks` mode, envoy-mcp, natstail, the webhook intake receiver, and `envoy-infra`'s `topology` (`apply` and `check`) and `buckets` (`create`, `check` and `create --break-glass`) modes; `buckets recreate` refuses before it reads its flags, and connects to nothing.
The listener installs one bank through `bus.WithJetStreamAPIBank` in the connect options of its main client, role lane, session consumers and the edge's separate relay-socket client.
The fixed-mode marker reads, the fresh-mode early durable and starting-health selection reads, and the constructor's stream and bucket requests all run after that install.
envoy-mcp and natstail each make one bank and one process identity before their `bus.Connect`; none attaches the bank after the constructor returns.
The webhook intake receiver makes its one process identity, lifetime and bank as it starts (`run`, `cmd/intake-receiver`), and serves them on its metrics listener (`ENVOY_INTAKE_METRICS_LISTEN`) from before it dials, so before `stores.Check`'s first request.
It dials with `bus.Dial`, so no client owns its connection and `bus.WithJetStreamAPIBank` cannot reach it: its one JetStream context, which `stores.Check`, the body store's open, puts and deletes and each delivery's publish use, is `bus.JetStreamCountedIn`'s, the bank's trace with no wrapper around it.
So each of its API requests is an SDK request, it counts no operation, and its context returns the SDK's own errors, which its store classifies itself.
A delivery's publish goes to the delivery stream's subject, outside `$JS.API.`, and is no request.
The intake stores' provisioning driver (`internal/intake/stores/testdata/provision`) is a test program, and counts nothing.
`envoy-infra topology` and `envoy-infra buckets` each make one process identity, lifetime and bank as a run starts, after its usage checks and before it connects.
`topology` connects with plain nats.go and sends its requests itself, so it passes its connection through `internal/topology.CountedIn`: each request of `Apply` and `Check` is a raw request of the caller `topology`, counted at its send and its answer, and what each returns is one operation of that caller.
`buckets` installs the bank with `bus.WithJetStreamAPIBank` on the connection of each mode, `create`, with `--break-glass` or without, and `check`, so its requests count in the bus: `create`'s read of each bucket's stream and each create are raw requests of the caller `stream_subjects`, each with its operation, and its other requests, and `check`'s, are SDK requests under the bus's own operation callers (`kv`, `stream_subjects`).
Dispatch's server makes its one process identity, lifetime and bank as it prepares its start (`prepareStartup`, `dispatchMetrics`), before its first NATS client starts, and installs the bank in the connect options of its publisher and of each of its three intake clients, `dispatch-intake`, `dispatch-job-intake` and `dispatch-legion-intake`, whose background connects can send a request at once; its `/metrics` serves that same registry.
Its agent conversation relay connects with `bus.Dial`, core only, and counts nothing.
Dispatch's `redeliver-webhooks` mode, `--dry-run` included, which still connects and opens the sweep's state bucket, makes an identity, a lifetime and a bank of its own before it opens the database or calls `bus.Connect`, serves them from then on, and keeps serving until it returns, its final GitHub call included.
Each keeps its counts in its own registry and serves them on its `/metrics`; envoy-mcp uses its existing HTTP mux, the receiver its metrics listener, and natstail, the `redeliver-webhooks` sweep and `envoy-infra`'s `topology` and `buckets` serve theirs on the address `ENVOY_METRICS_ADDR` names, when it is set (`internal/metrics.Serve`), from before they connect until they return.
Each counted process sends its requests under an inbox prefix of its own: `ENVOY_INBOX_PREFIX` for the listener, envoy-mcp and natstail, `DISPATCH_NATS_INBOX_PREFIX` for Dispatch's server and sweep, `bus.IntakeReceiverInbox`, which is no setting, for the receiver, and one for each `envoy-infra` mode (`natsgrant.TopologyInbox` for `topology`, `--inbox-prefix` for `buckets`, `_INBOX_envoy_buckets` unless it names another, and nats.go's default `_INBOX.` for `buckets create --break-glass`).
So a recorder of `$JS.API.>` (`internal/jsapitap`) gives each request to its program by its reply subject.
`ENVOY_INBOX_PREFIX` is passed unchanged to `bus.WithInboxPrefix` on every connection of those programs, and `DISPATCH_NATS_INBOX_PREFIX` to Dispatch's publisher, intakes and sweep client.
When either is unset or empty, an ordinary connection keeps NATS's default and an edge listener keeps `natsgrant.EdgeInboxPrefix(machineID)`.
A hub whose grant admits Dispatch's replies under `_INBOX.>` alone (`natsgrant.Dispatch`) admits a Dispatch prefix inside it, `_INBOX.<name>`, and no other.
An explicit edge prefix must lie within that machine's existing inbox grant for the connection to work.
Tests give separate processes distinct children of that edge root; a push consumer is adopted only when its deliver subject fits the connection's own inbox prefix.
Session receipt subjects do not take either configured API inbox prefix.
The listener's session relay and connection probe use a plain `_INBOX.<nuid>` from `nats.NewInbox()` on a non-edge listener, followed by the session id and the random reply token (`bus.SessionReplySubject`).
This keeps replies inside the session's `_INBOX.*.<session id>.>` publish grant (`bus.SessionReplies`, `natsgrant.Session`) and the listener's `_INBOX.>` subscribe grant.
At the edge, both use the machine's existing receipt family and a new nuid (`natsgrant.EdgeRelayReplyPrefix(machineID)`), followed by the session id and token; sessions answer frames over their relay socket, and the edge's grant publishes every machine's receipts and subscribes only its own.
Every other inbox keeps the configured prefix, so the recorder still attributes API requests by process.

The exempt-program inventory has three entries:

- `dispatch-seed` seeds Postgres and makes no NATS request.
- `natsprobe` is exempt as the operator's permission-probe tool, not because every accepted invocation avoids JetStream: its `--publish` subject is unrestricted and can name `$JS.API.*`.
- `envoy-probe` uses `bus.Dial`, a core subscription and receipt publishes, and sends no JetStream API request. The JetStream work caused by its HTTP calls counts in the listener. A recorder test completes both receipt paths and the probe's exit with no API request under its connection's prefix; a control that adds one API call fails that test.

Dispatch's agent-stream connection and the broker also use `bus.Dial` and are no API clients.
`TestEveryCommandThatLinksTheBusIsCountedOrExempt` (`cmd/dispatch`) drives each counted mode as a real process, on a NATS of its own with an inbox prefix of its own, and finds the bank's lifetime and cut series on its `/metrics`, every request the server received under that prefix counted, and no request under another.
Each `envoy-infra` mode runs there as an nkey user holding its grant, and the row reads it while the test holds it after its requests.
For `topology`, the test holds the hub's answer to the run's last request at a relay.
For `buckets create`, with `--break-glass` or without, it holds the answer to its last bucket create.
For `buckets check`, it holds the writer proof's host query.
The `topology` rows and the `buckets create` row also check each count of the lifetime exactly.
envoy-mcp's first launch is started on a port the test holds, so it finds the port taken after its NATS connect.
Each launch takes its replies under a prefix of its own, recorded from before it starts, and only the launch that serves is read against its bank.
It holds every other command under `cmd` and `infra/cmd` whose build links `internal/bus` or nats.go (`go list`) to a named exemption: the three above; `cipherd`, whose NATS auth service is `bus.Dial` and core only; `dispatch-grant`, which renders a grant and connects to nothing; `dispatch-freeze-test`, which runs HNSW freeze proofs on a scratch Postgres and the `envoy-dispatch` servers it starts with `DISPATCH_NATS_DISABLED=1`, and makes no NATS request; `merge-bot-check`, which checks the merge bot's evidence from GitHub's and Dispatch's HTTP APIs, files and git, and makes no NATS request; the Pulumi plugin `pulumi-resource-envoy-infra`, which renders grants, settings and subjects and connects to no NATS; and Dispatch's subcommands other than `redeliver-webhooks`, which branch before the server's bus starts.
A command in neither list fails it.

### JetStream API families and callers

The `family` label is a request's operation: the tokens of its subject after `$JS.API.`, without the stream, bucket, consumer or reply inbox it names.
One table in code (`internal/bus/jsapi.go`) gives each request its family, and the SDK and raw observers and the recorder's readings use that one table: `INFO` (the account's information), `STREAM.CREATE`, `STREAM.UPDATE`, `STREAM.INFO`, `STREAM.DELETE`, `STREAM.PURGE`, `STREAM.NAMES`, `STREAM.LIST`, `STREAM.MSG.GET`, `STREAM.MSG.DELETE`, `DIRECT.GET`, `CONSUMER.CREATE`, `CONSUMER.DURABLE.CREATE`, `CONSUMER.INFO`, `CONSUMER.DELETE`, `CONSUMER.NAMES`, `CONSUMER.LIST`, each other operation the programs' requests reach, as the inventory in code lists them, and `other`.

`caller` is `none` for an SDK request.
A raw request and an operation take one of the repository's fixed callers: `session_consumers`, `stored_publish`, `async_publish`, `kv`, `durable`, `stream_state`, `stored_read`, `kept_lane`, `census`, `spent_proofs`, `stream_subjects`, `mcp_bridge`, `tail`, `topology`, or `other`.
No request identity, goroutine id, mutable current-caller slot, stack walk or tracker of each request gives a caller: each raw sender and each operation of the inventory has one fixed caller, whichever call reaches it, so each caller counts the one fixed set below.
The one exception is the listener's kept lane, which passes `kept_lane` at each of its own call sites (the senders' `...By` forms, such as `NextStoredMessageBy`, `PublishStoredAckKeptForBy` and `StartRequestStoredWithinBy`), so each request the kept lane makes, and each error it gets, counts under `kept_lane` and under none of those senders' fixed callers; the caller follows what a request does, not the seam it goes through.

| `caller` | What counts under it |
| --- | --- |
| `none` | Every SDK request, from a context's trace, and no raw request or operation. |
| `durable` | The operations of a legacy context's consumer methods: `AddConsumer`, `UpdateConsumer`, `ConsumerInfo`, `DeleteConsumer` and `Subscribe`. The raw request of `Client.UpdateExistingConsumer`, with its operation. The raw requests of a naming family's adoption and correction of a consumer (`Client.ConsumerAdoptable`, `Client.ConsumerInfo`, `Client.UpdateConsumer`), each with its operation, whichever family asks: the listener's own durable's, and a session family's adoption of its candidate. The operation of the create of ClickHouse's durable at the listener's start (`Client.EnsureClickHouseDurable`), whose `CONSUMER.CREATE` is an SDK request of a typed context. |
| `kv` | The operations of a legacy context's bucket and message methods: `KeyValue`, `CreateKeyValue`, `AccountInfo` (the first request of a bucket's create), `GetMsg` and `GetLastMsg` (a key's read from the stream's leader, and the session relay's read of the stored message a paused frame names, `probeIncarnationMatches`). Each raw page of a bucket's key list (`KeyValue.StoredKeys`, which `HeldEntries` and every `internal/kvwatch` key scan read through: the listener's role-claim scan at its start, its interest markers and Legion agents, Dispatch's webhook redelivery sweep and `redeliver-webhooks`, and the CI record's webhook marks) and each raw request of a records copy (`internal/bus/kvrecords`, which no program of this module reaches, and library tests prove), each with its operation. Each request of the session consumers' selection store (`Client.SelectionStore`, `consumernames.KVStore`): a record's or the sentinel's read, a raw `STREAM.MSG.GET` with an operation of kind `api`, and a write to a key, a publish that counts no API request, with an operation of kind `publish`; the fresh naming mode's records, the fixed mode's read of the cutover marker and the census's reads of the listeners' durables' records among them. |
| `stream_subjects` | The operations of a legacy context's stream methods, `AddStream`, `UpdateStream`, `StreamInfo` and `PurgeStream`, whichever stream they name: the notification stream's ensure, migration and subject reads, and a bucket stream's create, raise and reads. Each raw `CONSUMER.NAMES` page of the migration (above), with its operation. Each raw `STREAM.INFO` of `bus.ServedStreamConfig`, `envoy-infra buckets create`'s read of a bucket's stream, and each raw `STREAM.CREATE` of a copied bucket's create-only open on a client's own context (`bus.CreateMissingCopiedBucket`), each with its operation. The kept lane's discovery operation counts under `kept_lane`, while its SDK request stays `none`. |
| `stream_state` | The raw `STREAM.INFO` of the notification stream's identity and sequences (`StreamID`, `StreamIDAndLastSequence`, `FirstStoredSequence`, and the stream read `SessionConsumers` shares), with its operation, but for the kept-role sweep's reads, which count under `kept_lane`. |
| `stored_read` | Each raw stored-message read of the notification stream, a `STREAM.MSG.GET` (`NextStoredMessage`, `LastStoredMessage`, `StoredMessageExists`, `FirstStoredMessageSince` and every read built on them, Dispatch's outbox's read of a lane's drain cursor, `ReadKeptRoleCursor`, among them), and the filtered `STREAM.INFO` of `LastStoredSequence`, each with its operation, but for the kept lane's reads, which count under `kept_lane`. |
| `session_consumers` | Each raw consumer request of the session consumers (`SessionConsumers`): a consumer's create or update, info and delete, and each page of `ListSessionConsumers` and `ProbeConsumerCalls`, each with its operation; one the marker gate refuses unsent counts its operation alone. |
| `census` | Each raw consumer request of the census: `MakeCensusConsumer`, `CensusInfo`, `ConsumerGone` and each page of `ListConsumers`, each with its operation, none of them behind the marker gate. The census's typed reads (`OpenCensus`, `StoredSubjects`) are SDK requests. Its reads of the selection records (`ReadSelections`) count under `kv`. |
| `stored_publish` | Operations of kind `publish`: each stored publish's send (`sendStored`, which every stored publish reaches), and each forward (`StartRequestStoredTo`, `StartRequestStoredWithin`), counted where its start fails or where its `Wait` returns: the publish route's and the role lane's forwards to a session among them. The kept lane's publishes and forwards count under `kept_lane`. |
| `async_publish` | Operations of kind `publish`: each send of a publish window (`PublishAsync`, `PublishStoredAsync`, `Request`), as its outcome is decided. |
| `kept_lane` | The listener's kept lane's requests and operations. **Writes onto the lane:** the keep (`storeKeptRoleCopy`); takeover copies (`keepTakenRoleFrame`), including the session relay's copies (`relayCopyFrame`) and late-forward copies (`lateFrameWithdrawn`); withdrawal marks (`withdrawLateForward`). **Deliveries to a session:** the walk's forwards to the holder (`walkKeptRole`), and takeover handover copies onto the successor's agent subject (`handOverDirectFrame`). **Reads and bookkeeping:** lane-head reads (`readKeptLaneHead`), the walk's stored reads and copy read-backs (`readKeptRoleAt`), cursor writes and reads, dead letters, expiry notices, lane discovery's operation (`KeptRoleForLaneSubjectsBy`), and the kept-role sweep's stream-state reads, walk of the kept copies and wake report, with that report's read-back of a shared copy JetStream already holds (`storeKeyedWake`). |
| `topology` | Each raw request of `envoy-infra topology apply` and `check`, from `internal/topology`'s one sender (`request`): the `STREAM.INFO`, `STREAM.CREATE` and `STREAM.UPDATE` of each declared store and the `CONSUMER.INFO` and `CONSUMER.CREATE` of each declared consumer, each with its operation, counted where the command passes its connection through `CountedIn`. The webhook listener's create of the CI lane's stream at its start goes through `bus.Client.APIRequester`, the requester it hands `internal/topology`'s `CreateOnly`, and counts here too, one raw request and one operation for each request. No other program sends one. |
| `spent_proofs`, `mcp_bridge`, `tail` | They stay in the list, and no request counts them: the spent-proof bucket's calls count as `kv`, envoy-mcp's publishes through JetStream as `stored_publish`, and natstail makes no operation. |
| `other` | The list's catch-all. |

The kept lane's SDK requests still have `origin="sdk"`, `caller="none"`: lane discovery's `STREAM.INFO` and the role and session bucket reads that resolve the holder, including the claim checks before the walk forwards each copy.
Lane discovery's operation counts once under `kept_lane`; the bucket operations keep `kv`.
A keep may also wait for a deployed-subjects read, shared by every judgement asked before it; that read stays SDK/`none` with operation caller `stream_subjects`.
The takeover records the sweep reads and the takeover passes it runs retain their fixed callers, except for the copies listed in the `kept_lane` row.

An ordinary API reply's `code` is its JSON `error.err_code`, one of the numeric codes of the pinned nats-server v2.15.1's schema (`server/errors.json`, 227 codes), and `none` for a reply with no coded error.
A `DIRECT.GET` reply's code comes from its `Status` header alone, `404`, `408`, `412`, `413` or `500`, and `none` with no status; its body is the stored message, which is never parsed for an error, even when it is JSON that holds an `error` object.
The pinned server also answers `204`, only at the end of a batched direct get or of a multi-last direct get (`MultiLastFor`, with or without `batch`), and `429`; no counted caller sends either form, so `204` and `429` count as `other`.
A code outside these lists is `other`.
A returned SDK local error never counts a refusal, in a compound operation either.
For a raw request alone, the send call's own no-publish result proves a refusal, by its `cause`: `draining` for a draining connection (`ErrConnectionDraining`), `max_payload` for a payload over the server's maximum (`ErrMaxPayload`), and `reconnect_buffer` for a full reconnect buffer (`ErrReconnectBufExceeded`).
A later confirmation, permission, timeout or decoding error proves nothing about the publish, and counts no refusal.
The cause `other` is the list's catch-all.

### The counter bank

Each counted process keeps, for each family, cumulative unsigned integers A, the attempts, R, the answers summed over the codes, and F, the proved raw refusals, always 0 for SDK requests; their origin, caller and code subcounts are in the same bank.
Each attempt, answer and refusal updates the bank under one short mutex, which no send, network operation, wait, trace decorator or test barrier holds.
A cut copies every field, its wall-clock timestamp and the process lifetime while it holds that mutex, and computes B = A − R − F from that copy.
A scrape serves the attempts, the answers, the refusals, `envoy_jetstream_api_unresolved_balance`, `envoy_jetstream_api_cut_timestamp_seconds` and `envoy_jetstream_api_cut_valid` from one cut, never from counters read one after another.
The process lifetime is `envoy_jetstream_api_lifetime_id{part}` and `envoy_jetstream_api_lifetime_start_seconds` (above), registered once in each process from its one `metrics.ProcessIdentity` (`metrics.RegisterProcessLifetime`).
The listener's bank uses the one lifetime registration the listener makes for its census records ("Census records", below); Dispatch's server, its `redeliver-webhooks` run, envoy-mcp, natstail and the webhook intake receiver each make the same registration for their one identity, never a second copy.
The identity never changes within a lifetime, so every cut of a lifetime reads the same id and start, which in the listener are the ones its census records name.

`envoy_jetstream_api_attempts_total`, `envoy_jetstream_api_answers_total`, `envoy_jetstream_api_raw_refusals_total` and `envoy_jetstream_operation_outcomes_total` serve each combination of their labels from its first count in the lifetime, not each value of their lists at 0 from the start, which would be tens of thousands of series in each program, nearly all of them always 0.
A combination absent from a cut reads as 0 within that lifetime, since each lifetime starts at zero (below).
So a reading compares two cuts of one lifetime, and a raw `increase()` across a series' first appearance reads it wrongly.
The lifetime, the cut timestamp, `envoy_jetstream_api_cut_valid` and `envoy_jetstream_api_unresolved_balance{family}`, for every family, are served from the start.

B is unresolved observation evidence: requests whose answer is still to come, answers whose accounting is late, and requests that never give another event.
It is no gauge of requests in flight, and its change is no rate or share of unanswered requests.

Each process builds its bank, with its zero counters, its lifetime id and its start time, and installs every SDK trace and raw boundary observer, before any measured connection or context can send its first request, `Client.install`'s stream and bucket requests among them.
So the cut at a lifetime's start reads zero, and a reading may take that zero tuple, at the lifetime's start time, as the opening cut of the lifetime's first interval.
Without the lifetime's id and start, or without that installation before the first request, the first interval is incomplete.

Between two valid cuts of one lifetime, a reading takes the balances B0 and B1, the changes dA, dR and dF, and the time elapsed between the cuts' timestamps.
For S, the API publishes the client accepted in the window: max(0, dR − B0) ≤ S ≤ dR + B1, and the upper bound also equals B0 + dA − dF.
Divided by the elapsed time, the bounds give a rate interval, and the reading states both balances and the interval's width.
No deadline bounds late accounting.
The interval is no rate the servers received: a reading shows the attempt and answer rates apart, takes error rates by code as rates of observed answers, and shows operation outcomes apart.
Against a recorder of `$JS.API.>`, a window that ends at its programs' completed events reads answers ≤ the recorder's requests ≤ A − F, never an equality after subtracting operation errors.

An interval is incomplete when a cut is missing, its two cuts are of different lifetimes (a restart), a counter decreased or overflowed, a timestamp is invalid, or a cut has R + F > A for a family.
A reading never clamps an invalid balance and never joins two lifetimes, and a program publishes no repaired value as a valid cut.

In the observation build (`envoy_observation_test`), the bus and listener expose observation-only test hooks (`api-attempt-recorded`, `api-answer-before-accounting`, `api-answer-accounted`, `api-raw-refusal-before-accounting`, `api-cut-copied`, `api-startup-requests-complete`, `api-periodic-before-work`, `api-operation-settled`, `api-reset-request-parked`, `api-reset-before-accounting`, `consumer-names-before-page`, and `consumer-names-after-failure`) and the `/test/jsapi` control route, with every synchronization gate outside the bank mutex and the control-registry mutex.
That build also orders each count of an attempt, an answer, a raw refusal and an operation's outcome against each cut's copy, with a lock it takes before the bank mutex and releases before any gate: `api-cut-copied` reports the number of cuts copied so far, `api-attempt-recorded`, `api-answer-accounted` and `api-raw-refusal-accounted` report the number copied before the count, and `api-operation-settled` reports the number copied before its outcome and before its operation's latest answer, so a test places each count between two cuts and can tell an outcome whose answer came before a cut.
An attempt's report and an SDK answer's reports also name the request's subject; a raw answer or refusal names none, since `RawAPIAttempt` keeps only the family and the caller.
An operation's answer is one its goroutine counted, or one counted on a goroutine that `Bounded`, `boundedBeside` or `refusedByRecord` started for its call while the goroutine that started it still waited for it; those three hand the operation over, and end the hand-over when they return, through a hook that does nothing in a normal build.
An answer or an outcome such a call counts after its waiter returned is linked to no operation.
Normal builds compile no-op hooks, add no per-request state or tracker, refuse observation settings, and serve no `/test/` route.
The ordered-consumer reset proof (`TestJetStreamRequestObservationsKeepTheirSourcesAndCuts`'s J10) uses the legacy context's real idle heartbeat (`nats.IdleHeartbeat`, default 5 s) and joins each wire reset generation's deliver inbox (`SUB` on `testnats.StartProxy`, excluding the initial subscription and the request-reply wildcard) to the `RequestSent` decorator's hook-return report after the bank's counting hook runs.

## Recipients of a stored message

Exactly one listener counts each message that the notification stream `ENVOY_NOTIFICATIONS` stores, from the stored stream and not from the publish request, so each stored message counts once, whichever route or producer stored it.
It reads the stream through one durable pull consumer, `envoy-stream-census`, which has no filter subject.
So it also reads a subject the deployed stream carries beyond this build's list, a newer build's subject during a roll, and the listener's own lanes `notifications.envoy.kept.>`, `notifications.envoy.resume.>` and `notifications.envoy.takeover.>`, which every other consumer leaves out.
The listener's machine durable filters on `bus.StreamSubjects` (`startListenerSubscription`, `cmd/listener/durable.go`), which names none of them.
A session's consumer filters on its topics, and the registration route refuses a topic that reaches a private stream subject (`bus.ReachesPrivateStreamSubject`), as each of the lanes is.
A consumer whose one filter is `notifications.>` has its filters rewritten without them by `migrateLegacyConsumerFilters` (`consumerFilterSubjects`).
The census sends no frame to a session and runs no delivery handler: it reads, counts and acknowledges, so a kept copy it reads starts no role delivery.
Its own `bus` helper makes the census durable, not `consumerFilterSubjects`.
`migrateLegacyConsumerFilters` rewrites only a consumer whose one filter is `notifications.>`, and the session sweep reads only `s-` consumers, so neither changes the census durable.

For each message it counts, the census observes the message's family ("Subject families", above), its stored size (its subject, headers and data), and its number of distinct eligible recipients of each kind:

- `session`: each candidate session that delivery's own judgment of its stored row keeps for the message's full stored subject.
  The candidates are the ones `recipientCounts` reads: the known-session records, one for each session that registered in the last 30 days, and the interest rows of every machine, joined by session id.
  A candidate counts only where `recipientJudgment.keeps` (`cmd/listener/recipients.go`) keeps the subject for its topics, never by a topic match alone.
  That is the judgment a consumer filter built from a stored row applies: `filterTakes` and `store.LaneHolders.Keeps` (`recipientJudgment.filtered`, `sessionDelivery.storedRowFilter`), each topic in its forms (`contracts.TopicForms`) and the whole-row reduction `carriedFor`.
  The census builds the literal-topic shortcut and the controller-lane holders as `recipientCounts` builds them, and copies no part of the rule.
  The envelope's source session is never a recipient.
  A message on a candidate's own agent subject, in its old or its project form, counts that candidate even where its interest topics leave its inbox out, since the session's own consumer is filtered on its agent subject.
  That rule needs the candidate's session record or row and never makes a session from an unknown subject id, and the source session is still left out.
  Another session's private inbox interest goes through `keeps`, which leaves it out.

- `role`: a stored role forward, an agent subject whose envelope the relay reads as a role message (`readRoleFrame`), counts its role and not the session that holds it, and a kept copy on a role's kept lane, `notifications.envoy.kept.role.<role>` or a timed lane `notifications.envoy.kept.for.<minutes>.role.<role>`, counts its role.
  Each counts one role, never the sessions that hold it.
  A drain cursor (`notifications.envoy.kept.cursor.`), an expiry notice (`notifications.envoy.kept.expired.`), a resume record and a takeover record have no session and no role recipient: no session or role reads them, and the listener reads them itself.

- `service_durable`: each service durable ("Service durables", above) whose filter matches the subject, or that has no filter and so receives the whole stream, as the census's last read of the consumer list gives them: one for each logical durable, with the filters of its incarnation, so a fresh-named durable's candidate or predecessor beside it makes no second recipient.
  The census checks every service durable's filter for every subject, the drain cursors, expiry notices, resume records and takeover records included.
  A session's consumer of either naming mode, a passed-over counter, an operator's ephemeral consumer and the census itself are never service durable recipients; a session counts as a `session` recipient by its records alone, whatever its consumer's name.

The census reads the consumer list with `CONSUMER.LIST`, 256 consumers a page, every `ENVOY_STREAM_CENSUS_LIST_INTERVAL` (5 minutes by default, `deploy/README.md`), and counts each read in `envoy_stream_census_list_reads_total`.
Beside each read it reads the selection record of each fresh-named durable ("Service durables", above).
It keeps a durable as it was at its last read, a durable that the answer lists as `missing` or `offline` among them, until a read leaves the durable's incarnation out and `ConsumerGone` answers that the server holds no such consumer; a read whose selection record proves nothing keeps it too, and a record that selects another consumer, or none, retires it.
The same read feeds the floor counting ("Service durables", above).

Unknown eligibility is not zero recipients.
Before it observes a batch, the census requires the known-session copy to be opened and the interest copy to be servable, as `recipientCounts` does, and its last read of the consumer list to hold no fresh-named durable whose selection record has proved nothing and whose filters no read confirmed ("Service durables", above).
It gathers the batch's distinct controller notice lanes and reads the holders of each once (`store.Registry.ReadLaneHolders`), all within one shared budget of 500 ms (`recipientLaneReadTimeout`) for the whole batch, not one budget for each lane or message.
A read that did not answer is no empty set of holders.
Until every input is available, the census makes no histogram observation, records no message as counted and acknowledges nothing.
A batch it cannot judge whole is left unacknowledged, and the server delivers it again once the census's `AckWait` runs out.
The census runs the start rule before it counts the next batch, so the messages of the left batch are on the awaited list and count once when they come again, and no later commit takes them for holes.
The first read of the consumer list is among the inputs, so no batch is ready before it.
It prepares every eligibility result of a batch before it publishes the batch's first observation, so a retry in the same process cannot observe a prefix again.
A start commit made before the evidence is complete can still keep awaited sequences and classify proved removals, and never records an unjudged message as counted.

### The counting listener

A listener runs the census only when it is no edge listener and its NATS user holds the session-consumer calls (`natsgrant.Listener`).
It makes no census call until its first bind of its own durable (`bindListenerDurable`) has succeeded, so a listener whose bind fails asks the server nothing of the census.
The probe of those calls comes before that bind: the start's create of ClickHouse's durable reads it (`ensureClickHouseDurable`), and the census takes the answer it keeps.
From that bind on, it starts the census only once `sessionDelivery.holdsConsumerGrant` answers yes.
While it answers no, the listener serves no `envoy_stream_` series and no `envoy_service_durable_` series except `envoy_service_durable_acknowledgements_total`.
Its process lifetime and census-record sequence metrics remain served.
A listener that connects as a Host or Dispatch user holds none of those calls, so it never creates or pulls the census.
The census also needs its store in the private bucket `envoy_census` ("The census bucket", below): every start reads or writes its record before it counts, so without the store the census counts nothing.

The census durable uses JetStream's pinned-client priority policy: `PriorityPolicy: pinned_client`, one priority group, `census`, and a `PinnedTTL` of 30 s (a test build sets `-X main.censusPinnedTTLBuild=<d>`, at least 3 s).
The server gives every message to the one pinned listener, and pins another when that one stops pulling or when the consumer's leader moves.
That listener is the one that counts, with no lease of its own: `natsgrant.Listener` already holds the consumer calls the census makes.
A listener knows it holds the count when the pin id of its census messages (`Nats-Pin-Id`) equals the `priority_groups[].pinned_client_id` of the census's own entry in the consumer list, and only then does it count the floors of "Service durables".
A list read that names the census `missing` gives no entry to compare, so that read counts no floor.

The census holds at most 256 unacknowledged messages (`MaxAckPending`), and its `AckWait` equals its `PinnedTTL`, since a change of pin delivers nothing again: a batch its holder did not acknowledge comes back to the next holder at about the time the pin moves.
The holder fetches at most 256 messages at a time with `Fetch(ctx)`, bounded by a context deadline at a third of `PinnedTTL` (`FetchContext`).
The SDK sets the server's expiry before that deadline so its timeout answer can arrive; cancelling the fetch removes its reply subscription.
It uses no `Consume` and no prefetch, so no message waits in a client buffer, and each fetch has at most one commit.
A holder with nothing to read pulls again as soon as its fetch returns, since the server keeps a pin only while the pinned client pulls.
Between two fetches the holder makes each read of the consumer list that is due (`censusFrontier.pullBatches`, `listTick`), and the floor counting runs at that read (`floorCounter.tick`).
The floor counting's read of the stream may take up to one minute (`floorReadWait`), longer than the 30 s `PinnedTTL`, so a long floor read, such as the first over a long retained stream, can let the holder's pin lapse, and the lapse then runs as the paragraphs below say.
The server pins a listener only when it delivers a message, so after a pin lapses on a quiet stream no listener holds the count until the next message is stored.
Positions are served only while a listener holds the pin, and a listener stops serving them the moment it loses its hold, so in that gap no listener serves `envoy_service_durable_ack_floor`, and the samples come back from the next stored message on.
A reading takes a missing `envoy_service_durable_ack_floor` sample as no observation, never as a zero or as a durable that stopped.
The floor-passed counts of the gap are not lost: the counting resumes at the next holder's first successful read of the stream and goes on over as many bounded reads as it needs ("Service durables": at most 100,000 sequences within one minute a read), and accounts for each message once, as floor passed or `uncounted`.
A fetch with an old pin id can be answered 423, which nats.go returns as `ErrPinIDMismatch`: the holder takes it as a loss of its hold, reads the record again at its next pin gain, and neither exits nor reports a delivery failure.
At a change of the consumer's leader the server clears the waiting pulls and the pin, keeps the pending messages, and pins the next listener it delivers to, so both listeners keep running and pulling.
A listener stopped with `SIGTERM` stops pulling, commits and acknowledges the batch it counted, and records the messages of a batch whose commit could not be made and that the server has not delivered again, observing none of them a second time; then it exits, so a clean change of holder counts each message once (`censusFrontier.drain`, `recordObserved`).
At the start of a stop, the listener cancels a census fetch in flight without cancelling the context used for commits, so an idle fetch does not spend the session-consumer drain's HTTP window.
The stop's wait for that record is not bounded by the HTTP stop's budget and has no deadline of its own.
It ends once the record lands; once the listener no longer holds the count by its pin rule, as after a pause longer than the pin or a move of the census consumer's leader, where the next holder counts those messages again; or when the platform kills the process.
Where nothing fails it takes milliseconds, and the later steps of the stop share what is left of the HTTP budget.
The census's acknowledgements ride the session-consumer connection, so the session-consumer drain waits for this one: a census commit that cannot land within the HTTP window, as on a slow or unreachable census bucket, delays it, and that drain then closes the connection without a drain, with its WARN, and the server delivers again the messages whose acknowledgements were not sent.

### Each batch

The census keeps its committed state in one record, `census/frontier` ("The census bucket", below), which the holder writes by compare-and-set at the revision it last read.
The record holds the stream's identity, the baseline's sequence and write time, the frontier F, the awaited list and the committed `uncounted` total U.
Every stream sequence at or below F is classified: counted, `uncounted`, or awaited.
The awaited list holds at most 256 sequences that an earlier holder was delivered and did not commit.
It holds the sequence of each awaited message, never a span of sequences, so a hole between two awaited messages counts in U once and is never awaited.

The holder takes each batch in this order:

1. The pin check.
   When the batch's fetch began more than its maximum wait plus 1 s ago by the monotonic clock, so that a pause can have come between, the holder reads the census durable's info.
   It counts the batch only if the info's `priority_groups[].pinned_client_id` equals the batch's `Nats-Pin-Id`.
   A batch that fails the check counts nothing, is not acknowledged, and ends the listener's hold.

2. The classified messages.
   A message at or below F that the awaited list does not hold was committed by an earlier holder, which commits before it acknowledges: it counts nothing and is acknowledged.

3. The count.
   Each message above F, and each awaited message, counts once in the histograms.
   A sequence between F and the batch's highest sequence that the batch does not hold is a hole: a message the stream removed before the census read it, since the server delivers the stream in order and an earlier holder's unacknowledged messages are on the awaited list, not above F.
   A message this listener observed in a batch it could not record, its commit refused, unanswered or not made, is not observed again by this listener when the server delivers it again.
   The listener keeps such a message in mind until the record shows it classified, at or below F and not on the awaited list, and a clean stop records it before the listener exits.
   A message the record holds as awaited stays in mind, so this listener commits it without observing it again.
   Where this listener proves the removal of a message it keeps in mind, as an awaited sequence or as a hole in (F, d] at its start rule, as an awaited sequence at its removal pass, or as a sequence of (F, L] at its tail rule, the commit records that message as counted, never as `uncounted`, since it is in this listener's histograms already.
   The message stays in mind until that commit lands.
   A change of the stream's identity empties that memory, since a new stream's sequences start again at 1.
   A successor that takes the count meanwhile still counts such a message again, within the bound below.

4. The commit.
   One compare-and-set of the record sets F to the batch's highest sequence where that is above F, takes the counted awaited messages off the list, and adds the holes to U.
   Only then does the holder acknowledge the batch.
   A refused commit sends the holder to the census durable's info: where its pin id is no longer the pinned client, it counts nothing more and is no longer the holder.
   Where it still holds the pin, because an earlier holder committed first, it reads the record again, runs the start rule on it, and commits its batch on that record, counting none of the batch's messages again.
   A commit that finds no record starts a new count ("A new baseline and a lost record", below) and records the batch in it.
   A commit whose answer was lost is read back by its nonce.

   The observation build reports each batch's end as `census-batch-settled`: `acknowledged`, `dropped-at-pin-check`, `dropped-at-refused-commit`, `recorded-in-new-count`, or `left-unacknowledged`.
   A batch ends `left-unacknowledged` when its eligibility cannot be judged whole, its start rule cannot complete or its commit cannot be made, and when the listener stops before it counts the batch.
   Such a batch is recorded nowhere and comes again from the server, and the start rule runs before the next count.

5. U served.
   `envoy_stream_messages_uncounted_total` serves U as the committed record holds it ("Reading the census", below).

So a change of holder counts each message once, with one bound:

- A kill, a pause longer than the pin (a stopped process, a cut network) or a move of the census consumer's leader, while the holder holds a batch it counted and did not commit, lets the next holder count that batch again: at most 256 messages, the census's `MaxAckPending`, and no hole twice.

- A kill or a leader move after the batch's commit counts nothing again.

- A clean stop counts nothing again: the stopping holder records the batch it counted and any batch whose commit could not be made before it exits, unless its hold ends first.

- A holder that ends after its start commit leaves its awaited list to the next holder.

- A listener that resumes after its pin moved counts nothing more: its batch pin check fails, its list-read pin check prevents the removal pass and tail rule, or its commit is refused after the new holder's start moved the record's revision.

### The start rule

Each time a listener's pin id changes, the first time it gains the pin or again after another listener held it, the listener reads the record: F, U and the awaited list.
Every entry to the start rule, its run again after a refused commit included, first reconciles each recorded awaited sequence against the stream:

- A sequence below the stream's current first sequence, an exact get's explicit no-message answer, or a next-message get that passes the sequence proves its removal.

- A timeout, a denial or any other failed read proves nothing.
  On such a failure the listener keeps the record unchanged and makes no start commit, no histogram observation and no acknowledgement.
  The fetched batch stays unacknowledged and comes back through the normal recovery if the pin moves, and the listener runs the start rule again once the stream read can succeed.

Once the reconciliation is complete, the listener reads the census durable's info, whose delivered sequence d is `Delivered.Stream`.
Every message the stream still holds in (F, d] was delivered to an earlier holder that did not commit it, and is unacknowledged, since a holder commits before it acknowledges.
The listener lists those messages with stream message gets that ask for the next stored message at or after a sequence (`$JS.API.STREAM.MSG.GET.ENVOY_NOTIFICATIONS` with `seq` and `next_by_subj` `>`): one get for each stored message, and one more past d.
Before it counts any batch, it commits once.
In that commit the new awaited list is the retained awaited sequences joined, as a set, with those stored messages, and F becomes d where d is above F.
U grows by the proved removals from the old awaited list plus the holes in (F, d].
No removal is published or taken off the record before that commit succeeds.
A refused or uncertain commit follows the revision and nonce rules ("The census bucket", below), so no pass counts a hole twice.

A sequence leaves the awaited list only through a commit that records its count, or through its proved removal, never because a later start rebuilt the list from a range.
An earlier holder can commit F = d with an awaited message and end before it counts it, and its successor's range (F, d] is then empty.
The joined list holds at most 256 distinct sequences, which the listener checks before the commit.
A list over that bound makes no commit, counts nothing and acknowledges nothing, and is never truncated.
The server delivers the awaited messages again once the census's `AckWait` runs out, and each counts once then, in its batch.
At each read of the consumer list, the listener reads the census record, the stream's last sequence L, and then the durable's info.
It requires `PinnedClientID` to equal its own pin before it proves the removal of awaited sequences with the same helper, or runs the tail rule below.
It does so also while a batch it left unacknowledged waits to come again and its next start rule has not run: each commit is fenced on the record it read, and the unacknowledged batch keeps the tail rule from committing.
A proved removal leaves the list and adds one to U in one commit, except a sequence this listener keeps in mind ("Each batch", step 3), which leaves the list as counted.
A get that proves nothing keeps its sequence, and every later awaited sequence, on the list.
The start and that periodic pass compare and update the same revision, so they cannot both count one removal.

### The tail rule

A removal at the stream's end, with no later message, leaves no hole for a batch to see.
So at each read of the consumer list, in the batch loop's own goroutine between two batches, the holder uses the last sequence L and the durable's info read after it, under that pin check.
A message stored between the two reads then shows as pending and stops the rule.
Where the census durable still pins this listener, has nothing to deliver and nothing unacknowledged (`num_pending` and `num_ack_pending` both 0), and L is above F, those counts are only a hint, since a stream leader and a consumer leader can be at different replication positions.
Before it moves F, the holder asks the stream's leader, which alone answers that request, for the next stored message at or after F + 1 (`STREAM.MSG.GET` with `seq` F + 1 and `next_by_subj` `>`).
A message at or below L moves nothing, and the holder waits for its delivery.
No message, or a next message above L, proves that (F, L] holds only removed messages: the holder commits F = L and adds L − F to U, less the messages of (F, L] it keeps in mind ("Each batch", step 3), which that commit records as counted.
Any error but the explicit no-message answer moves nothing.
A later message has a sequence above L, so it cannot change that prefix.

The census schedules its reads of the consumer list on the real clock.
In the observation build it schedules them on the controlled clock that the control server reads and moves (`GET` and `POST /test/clock`), so a test can bring the next read due without waiting `ENVOY_STREAM_CENSUS_LIST_INTERVAL`.
The census's fetches, its pin and its NATS requests keep the real clock in both builds.

### A new baseline and a lost record

At its start the census reads its record and its durable before it creates either.
It does the same again whenever its durable disappears under it: a fetch or a read of the durable's info that finds no census durable sends it back to that start.
That neither exists does not prove a first deployment.

- No record and no census durable: a new baseline.
  The listener reads the stream's current info and writes a new record at revision 0 of its key: `baseline_sequence` is the sampled first sequence FirstSeq, F is max(FirstSeq, 1) − 1, U is 0, and the awaited list is empty.
  An empty stream that was never written reports FirstSeq 0, and F is then 0, with no underflow.
  `baseline_written_at` is the writer's real UTC wall-clock time, read just before the compare-and-set, never the stream's creation time or a test clock.
  Only then does the listener make the census durable, at `DeliverAllPolicy`, whose floor starts at that same F, so a census durable exists only after a record was written.
  Of two listeners that start together, one write wins, and the other, refused, reads the record.
  A start that ends between the write and the make leaves a record and no durable: the next start makes the durable, and each message at or below F comes again and counts nothing.
  This state comes at the first deployment, and also after an operator deletes both objects and every listener restarts.
  The census cannot tell the two apart and claims neither: it logs `census new baseline` with the baseline's sequence, its write time and unknown earlier coverage, and never logs a first deployment or a recovered history.
  It counts no reset for this state.
  Only a message the stream had already removed below FirstSeq is in neither count, since nothing records how many there were.
  A message removed from inside the stream above it still counts in U once, through a batch's holes or the tail rule.
  After a loss of both objects, a retained message that the earlier count already counted counts again in the histograms, and the 256 bound does not cover that repeat.
  No series shows how many counts, resets or `uncounted` messages the loss erased.

- No record and a census durable: a lost record.
  No listener deletes the record, so this state means the bucket was deleted or created again after a record was written.
  The store opens the bucket again with its bounded open, which creates it where it is gone.
  The holder starts a new count at its start rule, or at a commit that finds no record.
  F starts at the census durable's acknowledgement floor (`AckFloor.Stream`), which is also the new record's `baseline_sequence`, with U at 0 and the holder's own write time as `baseline_written_at`.
  As at any start, the stored messages in (F, d] are awaited, except those of a batch this holder counted and holds, which the same write records as counted.
  The sequences in (F, d] that the stream no longer holds add to U, and F becomes d.
  The write is at revision 0 of the key in the new bucket, so one start wins and the other reads its record.
  The winner adds one to `envoy_stream_census_resets_total`, so a reading sees the reset.
  The server moves a consumer's floor past a pending message that the stream removes, with no acknowledgement.
  So a message removed while the record was lost, whose sequence the new floor has already passed, is in no count unless the holder counted it before the loss: the record that would show it is gone.
  A message of a batch the holder counted and holds is in its histograms once and never in U, whether or not the new floor has passed it.
  A message removed above that floor still counts in U.

- A record of another stream.
  The record names the stream it counts, the stream's `envoy_stream_id` metadata as `bus` reads it.
  A record whose stream is not the stream's current identity is no record of this one: its frontier and awaited sequences are places in a stream that is gone, as after the stream was deleted and created again.
  The listener logs both identities and never a recovered history.
  With no census durable, it writes a new baseline as above, over that record and at its revision, and counts no reset.
  A reading sees that change as a new baseline identity in `envoy_stream_census_baseline_sequence` and `envoy_stream_census_baseline_timestamp_seconds`.
  With a census durable, the listener that holds the pin starts a new count from the durable's acknowledgement floor as for a lost record, over that record and at its revision, and adds one to `envoy_stream_census_resets_total`.
  That new count has a baseline identity of its own, at that floor and its own write time.
  In both cases `uncounted` starts again from 0 under the new baseline identity.
  A reading joins no counts across the new baseline identity, and does not read that drop of `uncounted` as a counter reset.
  The old stream's messages that the old count had not classified, which are in no listener's histograms and not yet in U, are in neither count, whether they lie above the last committed F or are awaited at or below it.
  A stream that carries no identity proves nothing: at such a read the census writes no new baseline, commits nothing, and counts and acknowledges nothing, and it logs this once.
  The stream's keeper puts a missing identity back, and a later read decides.
  An empty identity never matches another.

A normal commit keeps `baseline_sequence` and `baseline_written_at` as they are.
A write whose answer was lost is read back by its nonce, which finds the same baseline, so the readback makes no new time.
Neither path recovers an erased baseline.

### Reading the census

Each listener serves U, `envoy_stream_census_baseline_sequence` and `envoy_stream_census_baseline_timestamp_seconds` from one immutable snapshot of the committed record it last read, so a scrape never mixes two records and makes no NATS request.
It serves the three from the record of the bucket incarnation it watches.
It serves none of them while that incarnation holds no record, and none from an incarnation it no longer watches.
U is one committed total that every listener can serve, but while listeners serve different records, one that still holds the older record serves its larger U.
So a reading takes U only from the listeners that serve the newest `envoy_stream_census_baseline_timestamp_seconds`, and its largest value among them, never the sum.
A reading that crosses a new baseline names it, with unknown coverage before it, and never joins the two parts as one exact count.

The histograms and `envoy_stream_messages_stored_total` are each listener's own counts, and a reading sums them across listeners.
That sum counts each stored message once, but for the repeats stated above: at most 256 messages at a change of holder that ends a counted batch before its commit, and the retained messages counted again after a loss of both objects.
A reading sums `envoy_stream_census_resets_total` across listeners, since only the listener whose new record wins adds to it.

## The census bucket

The census and the floor counting keep their committed state in a private JetStream KV bucket, `envoy_census`, which only listener grants hold.
A KV bucket keeps that state off the notification stream, where a record would feed the census itself and would expire once 72 hours pass with no new record.
It keeps that state out of consumer metadata too, whose updates have no compare-and-set and whose size is limited.

| Key | What it holds | Layout | Version | Writer |
| --- | --- | --- | --- | --- |
| `census/frontier` | the census record ("Recipients of a stored message", above): the notification stream's identity, `baseline_sequence`, `baseline_written_at`, the frontier F, the awaited list of at most 256 sequences, the committed `uncounted` total U, and the commit's nonce | one value, smaller than one NATS message, written whole with no chunks | a version in its format | the census holder; the first record and a new count's record at revision 0 of the key |
| `floor-v1` | the floor checkpoint ("Service durables", above): the notification stream's identity, an owner token and the commit's nonce, then the floor counting's state: its epoch's `epoch_started_at`, the stream sequence through which the holder read the stream for it, each tracked durable's name, `Created`, filter, counted frontier, last floor and pending matching sequences (as delta-encoded runs), and the cumulative totals of each fixed label | a `kvchunk` manifest under the key, with its chunks under `=chunk.<generation>.<index>` when the checkpoint is larger than one value | `v1` in its key, and a version in its format and in its state's | the census holder that owns the checkpoint |

A record of a format version the listener does not support stops its observer, and the listener never reads that record as zero.
A record that does not parse, or that does not match its key, is no zero record either.
A new notification stream identity starts a new checkpoint epoch.
The floor checkpoint's state keeps `epoch_started_at`, the first writer's real UTC wall-clock time sampled before the epoch's first commit.
Ordinary commits and takeovers preserve it; an absent or unreadable state starts a new epoch with restarted totals, and the winning commit logs `floor checkpoint new epoch` with that time and unknown earlier coverage.

Each write is a compare-and-set: `KeyValue.UpdateWithin` at the exact revision the writer read, revision 0 included, which matches only a key with no entry at all, so a delete marker refuses it.
It is sent under the writer's context and ends with it.
No write uses `Create`, which can write again over a newer delete marker.
`bus.IsCASConflict` decides a refusal: wrong last sequence, 10071, or 10164, which the leader of a replicated bucket answers instead to a write that meets another write of the key still being replicated.
`floor-v1` is written with `kvchunk.Write`, whose head is that `UpdateWithin`: the chunks land first, and the record becomes visible only through its one manifest head.
It is read with `kvchunk.Read` and its handling of a damaged record, at the revision that `Read` returns, even where that read followed a newer head.
`kvchunk.Write` answers a refused compare-and-set with `Stored` false and no error, and publishes no checkpoint head, so a writer checks `Stored` and not the error alone.
A write whose answer was lost is uncertain: the writer reads the key from the stream's leader and compares the nonce before it decides whether its write committed.

One goroutine of the census holder owns each proposal: it builds the proposal from the committed record and what it observed since, and commits the frontiers, the durables' generations, the classifications and the totals together.
A newly pinned holder reads the checkpoint from the stream's leader and claims its owner token with a compare-and-set, so a former holder cannot write over a newer revision.
After a refused write, a holder stops where the owner changed, and never takes the new revision as its own.
The pin check saves stale work, and the record's revision fences every write.
A refused write publishes no metric change.
A failed write, or a record that does not parse, keeps the last valid snapshot and the pending observations: the holder logs the failure and tries again at the next observer event, and changes neither session delivery nor the census's acknowledgements.

Only a confirmed commit gives metric samples, through an immutable snapshot that the collector reads whole (`internal/metrics`), never by an addition to a counter after a separate frontier update.
So a kill before a commit leaves the previous record to replay, and a kill after it leaves the whole new total to the next holder.
A kill between the commit and the listener's publication of its samples loses no count, and a kill after the publication counts nothing twice.

Every listener that may run the census watches the bucket's keys with the store's watcher, and serves the totals of the newest committed record it holds, so a listener that does not count serves them too.
A listener with no valid record serves no sample and no made-up 0.
Within one census baseline or one floor epoch, the largest value across listeners is the newest committed one, even while another listener still serves an older record; across them, a reading follows "Reading the census" and "Service durables".
Each snapshot keeps its key and the bucket incarnation it was read from.
A listener serves only the incarnation it watches: after a reconnect it publishes nothing from an incarnation it no longer watches, and an older value counts only as a committed value of its own stream epoch, never as the current position.
A read or a write that finds the bucket gone opens it again with the store's bounded open, which creates it, and the store then serves the new incarnation alone, with no `uncounted` sample until a record exists in it.

The bucket uses file storage, keeps one entry of history and has no maximum age, at the deployment's replica count (`ENVOY_NATS_REPLICAS`).
The store's own collection deletes the chunks that a crash or an unanswered write left behind, through `kvchunk.Collect`.
A pass collects only once `kvchunk.CollectionReady` has found the current watcher following the bucket, applied through the bucket stream's last sequence read at the pass's start, and still following.
It deletes a chunk that no record names only once the copy took it more than `kvchunk.Grace` ago (10 minutes), ten times `kvchunk.WriteBound` (1 minute), the longest a write takes from its first chunk to its head.
A stale, lagging or incomplete read collects nothing.

Each delete of a chunk, a replaced checkpoint's or a collected one's, leaves a delete marker on a chunk key that nothing writes again, and with no maximum age the bucket would keep each marker for good.
So the store's marker pass purges each such marker once its watcher was delivered it more than `kvchunk.MarkerGrace` ago (5 minutes), with a purge of the bucket's stream filtered to that one chunk's subject (`kvchunk.PurgeMarkers`).
Only a chunk key in the shape a write of this build makes is ever purged, never `census/frontier` or `floor-v1`.
A purge the server refuses keeps every marker it did not purge for the next pass, whatever its age, and logs one WARN until a pass purges again.

Only listener grants hold the bucket's calls: `natsgrant.Listener` and the grants built on it, with `natsgrant.Census`, the subjects of `natsgrant.KVWrite` for the bucket and the one purge of its stream, `$JS.API.STREAM.PURGE.KV_envoy_census`, which the marker pass sends.
The bucket is not in `bus.ListenerBuckets`, and `natsgrant.Edge`, the Host, Dispatch and session grants and the measurement job's grant (`natsgrant.Measure`) hold none of its writes or its purge.
The auth service answers a connection's grant from the same `natsgrant` table, so no second grant table names the bucket.
`deploy/README.md`, "Listener configuration", gives the deployment's steps.

## Registration refusals

`envoy_registrations_refused_total{cause}` counts each refused `POST /v1/interests/subscribe` once, where its answer is written.
Each refusal site of the route passes its cause to the writer it calls (`cmd/listener/registration_refusals.go`), so the route writes no refusal without one.
The route runs through the request record, the startup gate, the API auth middleware (`apiAuth`), `subscribeHandler`, `registerSession`, `registerPass`, `sessionDelivery.consumerFor` and `answerRegistration`, and the auth middleware's refusals count for this route alone.
Each item below names a cause, the function that writes its refusal, and how it arises.
A cause marked fault-only is one no listener process makes without a fault: a test makes it on the listener's own handler chain in its own process, with the store or the connection the fault needs failing.
`other` is the value of a refusal whose cause is outside this list, and no site names it.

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

- `session_not_bound` (`subscribeHandler`): a broker token that acts as another session (`sessionNotBound`), answered 403.

- `port` (`subscribeHandler`): a `port` above 0, answered 400.

- `topic_not_in_project` (`edgeTopicHold.refusal`): an edge listener gets a topic of no project the token lists, answered 403.

- `repository_not_in_project` (`edgeTopicHold.refusal`): an edge listener gets a GitHub topic of a repository of no project the token lists, answered 403.

- `repositories_unknown` (`edgeTopicHold.answerRepositoryOutage`): an edge listener's read of the projects' repositories gave no whole answer, answered 503.

- `known_record_unreadable` (`subscribeHandler`): the session's known-session record could not be read or cleared before the registration (`session.KnownSessions.AdmitRegistration`), answered 503.

- `edge_bus_unavailable` (`writeEdgeReleaseRefusal`): an edge listener's release of the session's claim of another project's role met a bus that did not answer, answered 503; fault-only

- `edge_release_failed` (`writeEdgeReleaseRefusal`): the bus answered an edge listener's release of the session's claim of another project's role with a failure, such as a claim record no read decodes, answered 503.

- `not_requested` (`sessionDelivery.consumerFor`): a registration that asks for no session consumer, answered 409.

- `invalid_session_id` (`sessionDelivery.consumerFor`): a session id that can name no session consumer, holding a dot, a star, an angle bracket, a slash, a backslash or whitespace, answered 409.

- `consumer_error` (`sessionDelivery.consumerFor`, and `registerUnchanged`'s wait for the session's lock): the listener holds no session-consumer connection, or the consumer call failed for a reason no other cause names, answered 503; fault-only

- `no_grant` (`sessionDelivery.consumerFor`): the listener's NATS grant may not manage session consumers, answered 503.

- `too_large` (`sessionDelivery.consumerFor`): the consumer's filter is too large for the bus, answered 413.

- `consumer_limit` (`sessionDelivery.consumerFor`): the stream holds as many consumers as its `max_consumers` allows, answered 503; fault-only

- `registry_unavailable` (`subscribeHandler`): the write of the session's entry failed, answered 503; fault-only

- `store_unavailable` (`subscribeHandler`): another store or consumer call of the registration failed, a NATS reconnect among them, answered with the store's error; fault-only

- `interest_plan_conflict` (`registerSession`): another writer stored the session's interest row under each of the registration's three plans, answered 503; fault-only

- `answer_unrecorded` (`answerRegistration`): the known-session record's write lost to a record written since the admission, or the bucket's leader names another principal (`session.ErrPrincipalUnrecorded`), answered 503; fault-only

- `answer_store_error` (`answerRegistration`): the known-session record's write failed otherwise, answered with the store's error; fault-only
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
| `bind` | each successful bind or rebind of the machine's binding, before its gain reaches the relay loop | `bind_id`; `branch`: `holder`, `same` or `none`; `holder_push_bound`, `holder_deliver_subject` and `holder_created`, from the durable info answer that judged, where it names them; `deliver_subject`, this process's own; `process_start`; `read_at`; `read_at_source`: `consumer_info` or `stream_info` |
| `relay_start` | the relay's first successful consumer start | `cause`: `binding` for a relay a gain made, `registration` for one a registration made, `cache` for one a cache change outside a gain made, or `other`, and where notices combine, `binding` comes before `registration` and `registration` before `cache`; `last_seq`; `move_kind`, on every start: `machine` or `binding`, the kind of the move its judgment counted in `envoy_session_relay_moves_total`, or `none` for a start that counted none; for a start a gain made, `bind_id`, `consumer_created`, `consumer_delivered` and `move_counted`, the inputs and the result of its move judgment |
| `run_replaced` | a new run replaces a run of the same relay | `cause`: `new_epoch`, `resumed_after_end`, `returning` or `other` |
| `consumer_recreated` | a successful start recreates the consumer | `last_seq` and the resulting `boundary` |
| `forget` | a run forgets its frames | `cause`: `pause`, `pull_end`, `hand_over` or `other`; `stream_seqs`, the stored sequences of the frames it forgot |
| `relay_end` | the relay finisher ends the relay | `cause`: `not_ours`, `session_gone`, `binding_lost`, `listener_stopping` or `other`; `open_receipts`, the count the end adds to `envoy_session_delivery_open_receipts_total` |

A reconnect's new pass writes no `relay_start` and no `run_replaced`: it writes the `consumer_recreated` of a recreation it makes, and the retirement of a pause's probe before it writes the `forget` of the probe's token where the session has not answered the probe `done` or `nak`.
A run canceled before any successful start writes no start and no end, and counts no open receipt.
A relay end's `cause` is the one whose decision the run recorded first: the run's own lookup of its session, or a stop of the run by the relay loop or by the listener's stop, so a stop that comes after that decision records nothing and does not change it.
A run that replaces one whose end was decided for a cause that ends its relay, as a registration of a new epoch heard after that decision does, starts a relay of its own, which writes `relay_start` rather than `run_replaced`.

A bind's branch is `holder` where the bind's read found another process holding the binding, otherwise `same` where this process held the binding before, and otherwise `none`, a first bind that found no holder.
The `binding` series and the record take the same judgment.
The holder fields are what the durable's info answer says: that it is push-bound, its deliver subject and the durable's creation time.
The answer names no process, and processes that bind one durable share its deliver subject, so the record names no holder process: a reader matches the evidence to a process by its own knowledge, such as the `deliver_subject` another process's bind record names.

`process_start` and `read_at` are on the server's clock.
`process_start` is the timestamp of the stream info answer the listener reads after it connects and before `/v1` opens, the start that the `binding` rule compares consumers' creation with.
`read_at` is the timestamp of the durable's consumer info answer that judged the bind (`read_at_source=consumer_info`).
A not-found answer carries no timestamp, so after one, `read_at` is the timestamp of the stream info read that follows it (`read_at_source=stream_info`).
In the fresh consumer naming mode the durable's consumer info answer is that of the physical current its selection record names, read before the bind corrects and binds it, and a durable the bind created, one the record named none of or the server no longer held, is a not-found answer.
No local time stands in for either.

Each successful bind publishes its values into a holder the listener keeps for its binds, before the bind calls `setOwned(true)`, and the relay loop copies the values of the gain it starts into each relay and run it starts.
A start record reads that copy, never the process's latest bind.
A start judges its move once, after it read the session's consumer, and copies the inputs and the result into its record, so a later bind, a cleared session list or the old run's cancel changes neither the record nor the count, and holding the record's line delays neither the relay loop nor the count.
Relay starts run apart from the bind, so a start that a gain made can be written after a later bind of the same process, and a relay's end after records of later relays.
Join each `relay_start` to its `bind` by `bind_id`, and a relay's records by `relay_id`, never by the order of the lines.

### Losing the binding

The initial bind and the self-health monitor's loss and rebound call `sessionRelays.setOwned(bool)`.
A change from owned to not owned also sets a loss latch beside the changed flag: a repeated `false` sets no second loss, and a later `true` does not clear it.
The relay loop, once it has checked that the listener is not stopping, takes and clears the latch with its batch of notices.
With the latch set it calls `stopAll` with the binding-lost cause, which ends each relay of the lost binding once, and only then reads the latest ownership and starts the relays of a gain.
So a loss and a gain that reach the loop together end the old relays before the gain's relays start, and no run of an old relay sends a pull request after that.
In that window the gain's relays restart, and send again the frames waiting for an acknowledgement, as a rewind out of a pause does.
The line `session relays follow the durable binding`, with its `relaying` attribute, is written once for each change of ownership, and draining the latch writes no line.

With the setting off, the listener writes none of these records, and neither the counting this section and "Delivery and traffic series" describe nor the loss latch writes a line of its own: the relay's lifecycle (a bind, a loss of the binding and the bind that follows it, a relay start, a run replacement, a new pass, a consumer recreation, a forget and a relay end) writes the lines of the relay's own work alone.
The one exception is a loss and a gain that reach the relay loop together: each run of a lost relay that held a pull writes the hand-over line that `sessionRelays.handOver` writes for a binding loss (`relayHandOverLines`), the same line it writes when the loop reads a loss alone.
No other line is added.

## Census records

The listener writes four kinds of INFO record for the count of registrations that name no client instance: registration records, relay-socket records, process records and a stopping record (`cmd/listener/census_records.go`).
They are always written, with no setting, and they stay apart from the relay log records above: their own message, `envoy census record`, and their own keys.
No record carries a payload, a request body, a frame, a token or a DPoP proof.
No record changes a request, a delivery, a wait, a role outcome, the panic handling of `net/http` or a close frame.
No record joins a connection to a registration: a registration record and a relay-socket record share no key that ties one to the other, and a reading takes none as such a join.

Every record carries these keys, beside the logger's `time`, `machine_id` and `instance`:

| Key | What it holds |
| --- | --- |
| `kind` | `registration`, `relay_socket_opened`, `relay_socket_closed`, `process` or `stopping` |
| `record_seq` | the record's sequence number in its process: 1 for the process's first record, and one more for each record of every kind after it |
| `replica` | the process's replica: `ENVOY_INSTANCE_ID`, else the host name, which in Kubernetes is the pod's name (`listenerInstance`) |
| `lifetime_id` | the id of the process's lifetime, 32 hexadecimal digits (`metrics.ProcessIdentity`), made when the process starts, so a container restart that keeps the replica's name gives a new id |
| `lifetime_start` | the UTC time the process's lifetime started, in RFC 3339 with nanoseconds |

The lifetime id is the one the relay log records name as their `process_id`: the process makes one `metrics.ProcessIdentity` at its start, and every writer takes it.
The record sequence is apart from the relay sockets' pairing number.
A record's number is issued before the record exists: one atomic step takes the next number and raises the served number to it, and only then is the record written, with no lock held across the write.
Each process serves the highest number it issued as the gauge `envoy_census_record_sequence_issued`, and beside it its lifetime from the same identity: the id as `envoy_jetstream_api_lifetime_id{part}`, four unsigned 32-bit parts with the fixed parts `0` to `3` (part 0 the id's first 8 hexadecimal digits), and the start as `envoy_jetstream_api_lifetime_start_seconds`, in Unix seconds, each registered once (`metrics.RegisterProcessLifetime`), the names the JetStream API counter bank serves its lifetime under.
The id and start never change within a lifetime, so a scrape reads the sequence with the lifetime that issued it; a scrape that reads them each minute does so on a path apart from the log store.
Since the number is issued first, the served number is never below the number of a record a reader can see, and at a quiet moment it equals the number of the last record the process wrote.
A served number above the last kept record shows the records above it as missing until they are kept.

### Registration records

A registration record covers each request to `POST /v1/interests/subscribe` that the route's handler answers, accepted or refused.
A wrapper at the route's registration (`censusRecords.registrationRoute`) observes the status the handler commits, and a deferred function writes one record when the handler returns and while a panic unwinds through it.
It recovers no panic and writes no status, so the native panic handling of `net/http` is unchanged.
A committed answer is recorded exactly once, a handler that later panics included.
A panic before any status gives an uncommitted record with no status, never an invented 200.

| Key | When | What it holds |
| --- | --- | --- |
| `committed` | always | whether the handler committed a status; a handler that returned with none is the 200 `net/http` then answers |
| `status` | committed | the status: 200 is accepted, a 200 with a known-session warning among them, and any other status refused |
| `refusal_code` | a refusal names one | the refusal's `code`, or its `reason` |
| `refusal_fields` | a refusal names any | the fields the refusal names, its `expected` |
| `body` | always | `decoded` for a body the route decoded, `undecoded` for one it never decoded: a method it refuses, a body past the limit, a body that is no JSON |
| `session_id`, `plugin`, `plugin_version` | decoded | the session id, trimmed, and the plugin and its version the body names |
| `client_instance_id_empty` | decoded | whether the body's trimmed `client_instance_id` is empty, which an omitted, an empty and a blank value all are |

A record of an undecoded body holds none of the decoded keys.
A missing `client_instance_id_empty` is no evidence of an empty instance id.

### Relay-socket records

An edge listener writes a `relay_socket_opened` record right after each successful WebSocket upgrade, and a `relay_socket_closed` record at every end of such a socket.
Both hold `session_id` and `pairing`, a number the process mints at the open only to pair the two, from one counter across every session.
A closed record also holds `ended_by`: `listener`, with the close frame's `code` and `reason`, or `client_or_connection` for a client's close frame, a lost connection or a write that failed.
A socket upgraded while the listener stops, before it is attached, records the listener's `1012` `stopping` close before that close frame is written.

### Process and stopping records

A `process` record is written every 60 seconds while the process runs, from a ticker that starts with the process (a test build sets the interval with `-X main.censusProcessRecordIntervalBuild=<d>`).
Its `record_seq` is the latest the process has used, so a gap between kept records shows even when no registration comes.

On a graceful shutdown, the process writes a `stopping` record after the shutdown's existing steps: the relay sockets' stop, the relays, the tasks, the HTTP server's `Shutdown`, the delivery drain and the drains after it, which keep their order and timing.
It adds no wait of its own but the one for the process-record ticker: the ticker is stopped and its write in progress has finished before the record.
Each producer of records joins one count of pending producers when it starts, a registration when the wrapper starts, before any other work, and a relay socket when the route admits it, before its upgrade; it leaves once it has written its records, or once it ended with none.

| Key | What it holds |
| --- | --- |
| `pending` | the count of pending producers when the record is written |
| `shutdown_completed` | whether the HTTP server's `Shutdown` returned with no error, so every request that was not hijacked had returned |
| `final` | true only when `Shutdown` completed, the process-record ticker stopped with its last write finished, and `pending` is zero |

With `final` true the stopping record is the process's last record and carries its final record sequence number, and a reading takes it, or the start of the replica's next lifetime, as the lifetime's end.
With `final` false a record can follow it, and it ends nothing.
A killed process writes no stopping record.

### Where the records are kept, and how they are read

The records are kept in the `_Default` Cloud Logging bucket of the project that runs the envoy cluster, whose retention was 30 days when its configuration was read on 2026-12-08.
The bucket is not locked, so a later change of its configuration can change that retention.
A measurement Job outside this repository is their exporter: each UTC day it exports the records, whole for every process and with coverage, before they expire, and those exports are the source a later reading keeps.

A reading takes the kept records of each lifetime (`lifetime_id`) in `record_seq` order, which runs 1, 2, 3 and so on, and the scraped `envoy_census_record_sequence_issued` of each lifetime:

- A number missing between two kept records of a lifetime is a gap: a record that was not kept.
- A tail after a lifetime's last kept record stays unproven until a later kept record, or a scraped number at or above the tail's numbers, bounds it; a scraped number above the last kept record shows the records up to it as missing.
- The rest of a lifetime after its last scrape stays unproven to the end of the reading's window, unless a stopping record with `final` true or the replica's next lifetime ends it.
- A lifetime that the scrape shows and no kept record names is a missing lifetime.
- Each UTC day that such a part reaches is unproven.

From the records alone a reading finds a gap between kept records and nothing more.
These cases stay unproven: a refusal before the route's handler (the startup gate, authentication), a panic before any status, missing closed records after the process ended, a tail after a process's last kept record that no later kept record or scraped number bounds, the rest of a lifetime after its last scrape when no stopping record and no next lifetime of the replica ends it, a killed process, a lifetime that the scrape shows and no kept record names, and a socket's client build and instance status, which the relay-socket records do not hold.

## Profile server

`ENVOY_PROFILE_PORT` starts a profile server on a port and a mux of its own, bound on `ENVOY_LISTEN_HOST` (`cmd/listener/profile_server.go`).
It serves `net/http/pprof`'s index (`/debug/pprof/`, which serves `heap` and the other named profiles), `cmdline`, `profile` (a CPU profile), `symbol` and `trace`, in a server with its own read-header timeout.
Unset, no profile server starts; `0` binds a port the kernel chooses and logs the address it bound, for a test; a value outside 0 to 65535 refuses the start, naming the setting.
Neither the API port nor `ENVOY_PROXY_PORT` serves any of these routes: the API mux answers 404 to them.
The in-cluster listener's profile port is `6060`: a deployment that serves the listener's profiles sets `ENVOY_PROFILE_PORT=6060`; the listener's Deployment in `infra/gcp` (`dispatch_kube.go`) sets no profile port.
The profile server checks no credential: before enabling it, a deployment must fence its port to trusted callers, with a NetworkPolicy or an equivalent network rule.

## Write route answers

`POST /v1/interests/subscribe`, `POST /v1/interests/unsubscribe`, `POST /v1/roles/set`,
`DELETE /v1/interests/{session_id}` and `DELETE /v1/sessions/{session_id}` do every store read and
write inside the same 3.5 s budget taken from the request's own context, where a silent bus held
each for the 10 s JetStream wait: each bucket call waits through `bus.BoundedOn` (`internal/bus/kv.go`), which stops waiting when the context ends, and ends the call at the drop of the connection it went out on, with `bus.ErrRequestLostWithConnection`.
A call through nats.go's legacy KV handle takes no context, so that wait is all that bounds it; a call sent under the context, as the interest and session deletes send their read and delete (`bus.KeyValue.DeleteAtRead`, `DeleteWithin`), is also not sent once the context has ended.
`POST /v1/interests/unsubscribe` and `DELETE /v1/sessions/{session_id}` are the exception to "the request's own context": they are a plugin's stop, the hand-back of its role claims and its deregistration, whose caller is most often a process that exits as it sends them, so apiAuth runs each, its broker-token check included, on a context the caller's going does not end (`stopOutlivesItsCaller`, `cmd/listener/apiauth.go`), bounded by its calls' own bounds end to end (`stopRequestBound`), and the claims are freed and the session's record deleted whether or not the caller is still there for the answer (`TestAStopWhoseCallerHungUpIsStillCarriedOut`).
A call through a bucket's jetstream handle under a context with no deadline waits the owning bus client's request wait, 10 s (`bus.RequestTimeout`, unless the client set `bus.WithRequestWait`; a connection no client owns waits 10 s too), since the bus opens that handle with it as its default timeout (`wrapKeyValue`); the jetstream package's own default would end such a call at 5 s. In production that is the 10 s every store's legacy handle waits.
Two callers that hold something while they wait have a shorter bound of their own: a broker token's spent-proof create waits at most the route budget, 3.5 s (`spentProofCreateBound`, `cmd/listener/brokerauth.go`), below the 5 s the client gives each attempt, and each write Dispatch's CI verify loop makes under its `ci-verify` lease waits at most `cistore.RecordWait`, 4 s, so the pass goes on and lets the lease go when it ends.
The session reaper's delete and the serial maintenance loops (the interest and role reapers, the known-session touch, the chunk writes) keep the 10 s: they hold no lock or lease a request waits on, and the listener's shutdown still ends each of their writes.
While NATS reconnects, `bus.BoundedOn` normally waits for the bucket's connection within the same context, since with the reconnect buffer off nats.go refuses every send at once then.
Calls marked `bus.WithLockHeld`, and every session-consumer request, instead answer an unsent connection loss immediately.
Their callers release session locks, relay restart turns and role keep guards before waiting through `bus.Reconnected`.
A pull's caller waits there before starting its next `SessionConsumers.Pull`.
A legacy JetStream request begun while reconnecting still answers `bus.ErrReconnecting` immediately.
Store work that did not answer, whatever it names, is `503 {"error":"envoy: the message bus did not answer: <reason>"}` with `Retry-After: 1` (`writeStoreError`, `cmd/listener/api.go`).
A context that ends while waiting for the connection keeps its own error beneath `bus.ErrReconnecting`.
A request whose reply the drop lost answers `bus.ErrRequestLostWithConnection`, not the refusal of an unsent request.
The store's own answers keep the answers they had: a refused key its 413 or 400, a held role its 409, and no
key, an undecodable record or a lost compare-and-swap the status the route always gave it; an
error a claim joins from several is one only when every part of it is. A write still waiting for
the connection when the budget ended was never sent and never lands. A write the budget abandoned
after it was sent may still land after the 503: a put rewrites the record the caller's retry
writes again, and a delete or a claim is conditional on the revision it read
(`store.Registry.UpsertWithin`, `Remove`, `SetRoleWithPrevious`, `session.SessionRegistry.PutWithin`
and `Delete` say why each is safe). A registration's known-session record write is the one store
write outside that budget: it comes last, on a bound of its own of one second, so a registration
answers within 4.5 s (`knownRecordWriteTimeout`, `answerRegistration`), but for two gaps: each
read of the connection's state made once a bound has ended can add up to 100 ms (`ConnLockWait`),
and a send or subscribe that meets a handshake begun just after its read waits for that attempt.
A first attempt that no answer settled, one that ran out of its second or lost its connection, is
sent again within what is left of the budget and that second after it, after 100 ms, then twice
the pause before, up to 400 ms, and each retry's write ends 250 ms before that window does, so
the read of the bucket's leader after it has time of its own. A retry is the same
compare-and-swap at the admission's revision, so a record written since is never written over;
one that finds the record its own lost-answer attempt wrote answers 200 with the record's WARN.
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
one has. Each read of the gate's state on the connection is made within the budget (`readWithin`),
so a reconnect's handshake that holds nats.go's connection lock counts as the gate shut rather than
holding the registration past its budget. A call the hub answers `503` with `err_code` `10008`
(`JetStream system temporarily unavailable`, which a member gives while it knows no leader of the
meta group, or of the consumer's or stream's own Raft group) is sent again after 100 ms, then after
twice the pause before, up to 1 s, each such answer logged at WARN (`retryLeaderless`). Every server
takes the JetStream API on a plain subscription, so a create or update so answered may still have
been made by the meta leader (`bus.ErrConsumerWriteUnconfirmed`): a registration refused after one,
on any attempt, settles the session consumer's filter against the bucket's row as for a call whose
answer was lost, whatever a later call answered. A registration whose budget ends first is refused
as before, `503 consumer_error`.

In the fixed naming mode a registration does not wait for as long as the hub takes over the create
of a missing consumer (`sendCreate`). Its start and gap are fixed under the session's lock
(`bus.SessionConsumers.Prepare`), the create is sent on its own 5 s bound, and the registration
waits for it at most 500 ms, or what is left of its budget. A create that ends in that time is
answered as before; one still in flight is answered 200 with the start and gap it was fixed at and
lands at exactly that start. While it is in flight, a registration of the same session answers
with that start and sends no create; its gap is that start's, or its own resume point's when that
point names another stream or lies past the stream's end (`resumeGap`), and a registration whose
second stream read for that fails is refused. A relay restart pauses, and a delete waits for the
create within its bound before it reads the bucket. The landing repairs the consumer under the
session's lock, as a registration's confirm does, and then starts the relay, unless the session
was deleted meanwhile (`land`). A create that fails after its answer is logged at WARN, and the
session's next registration creates the consumer at the answered start, reporting a gap if that
start aged out and warning of the failure (`keptCreate`). The fresh naming mode creates
synchronously.

## Request body limits

Every route that reads a request body reads it to a limit above the largest real request of that
route: a `/v1` route through `http.MaxBytesReader`, and a webhook route through the webhook body
budget's read (`bodybudget.BodyBudget`, below). A body past the limit is answered `413` with an error
that names the limit in bytes and in MiB, whatever the body holds. The route then does nothing
else: it writes to no store, publishes nothing and makes no consumer. A `/v1` route refuses a
request whose `Content-Length` is past the limit before it reads the body. A `/v1` body that is not
JSON stops the decode early, so the route reads the rest of it to the limit: a body past the limit
is a `413`, and any other is a `400 invalid json`.

| Routes | Limit | Largest real request |
| --- | --- | --- |
| Every `/v1` route that reads a body (`apiBodyLimit`, `cmd/listener/body_limit.go`) | 4 MiB (4,194,304 bytes) | A send or a publish whose message and payload each come near the NATS max payload, the server's default of 1 MiB, which no deployment changes: about 2 MB. The envelope must fit that payload, and it carries the payload and only a one-line summary of the message. The largest registration the live listener held on 2026-11-16 named 802 topics in about 35 KB |
| `/webhook/github` (`githubMaxBody`) | 25 MiB (26,214,400 bytes) | GitHub's documented cap, 25 MB. No envelope carries the body whole, so a body past the NATS max payload is served |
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
MiB) held at once across every webhook route` (`bodybudget.BodyBudget`). A body is charged as its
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

The webhook routes and `/healthz` do their bus work within the request; the last two rows below
are the checks `/healthz` makes with no call of its own, one from a stall the bus already recorded
and one from the time the role claim copy's last whole read completed. The webhook routes keep
every answer and status they had, and `/healthz` every answer but a check's that did not answer;
what changed is how long a silent bus can hold them.

| Path | Bus work | Bound | A call that did not answer |
| --- | --- | --- | --- |
| `/webhook/github`, a check_suite or check_run | CI record writes (`cistore.Store.Record`, `RecordSuite`) | each record 4 s (`cistore.RecordWait`: the wait for a write it queues behind and its own 2 s write budget), every KV call included; all of it ends when GitHub drops the delivery or at the route's write deadline | `503 service unavailable`, as a failed record |
| `/webhook/github`, any other event | publishes | the request, the route's write deadline, and the bus's 5 s a publish | `503 service unavailable` |
| `/webhook/slack` | publishes | 2.5 s from the handler's start (`webhook.SlackAnswerBudget`), inside the 3 s Slack waits | `503 service unavailable` |
| `/healthz` | flush, each cache's KV ping, the durable consumer's info read | 3 s from the request's start, shared (`healthzBudget`) | `503 unhealthy` naming the dependency and `context deadline exceeded`, so the container health check fails, as it did when the 10 s wait outran it; a check that answered with a failure keeps its answer (`200 degraded` or `503 unhealthy`) |
| `/healthz`, the KV watch rebuild | none: the stall the bus client recorded for its reconnect hooks (`bus.Client.HookStall`) | a minute of hooks due with no run that succeeded (`bus.RepairGrace`) | `200 degraded`, `KV watch rebuild unavailable: <last rewatch error> (no rebuild has succeeded for 1m0s)`, the stall alone when no run has failed behind it; when the last failure is the fixed naming mode's read of the cutover marker (`bus.ErrMarkerRead`), whose hook runs after the rebuild, `cutover marker read unavailable: <the read's error> (no read has succeeded for 1m0s)` with `"bucket": "envoy_session_consumers"` and `"key": "envoy.bucket"`; deliberately not a refusal, since the ECS container health check and GKE's readiness probe both read `/healthz` on a single task, so refusing would replace or unroute the only listener and its replacement would rebuild into the same failing rewatch with caches that warm up empty, losing the fanout messages the running task's stale caches still place, and the state pages through the `<N>-reconnect-hooks-stalled` alarm on the bus's ERROR `envoy nats reconnect hooks have not succeeded` instead; a shorter stall keeps the answer the checks above gave, since the bus runs the hooks again within seconds of a failed run |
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
holder again and forwards the same envelope 100 ms later (one `event_id` and one `Nats-Msg-Id`, so
the stream keeps one copy however many attempts there are), until the stream acknowledges one or
four seconds from the request's arrival have passed. No attempt
forwards to a holder that is not live. The holder's listener holds the stored forward until the
holder's consumer takes it, and reports the holder's agent wake when it did not, as for any message
on that agent subject (below, where a message on a session's agent subject is decided): a holder that read `live` at the forward but
whose process had ended is woken. It answers `200` with the `holder` and its `holder_state`
once the stream stored the forward. It answers `202` when no live session holds the role and the
listener kept the message for the role's next live holder, for one hour or for the keep time
Dispatch asked (`keep_for`, below). The 202 carries
`kept: true`, `kept_reason` and `kept_until`, the end of that keep in Unix milliseconds.
`kept_reason` is `unclaimed` when nothing claims the role, and `holder_lapsed` when the claim's
holder is not live, which also names that holder, its `holder_state` (`unresponsive` inside the
gone horizon, `gone` past it) and its `last_seen`. Such a claim stands: the publish is not
forwarded to its holder, nothing releases the claim, and an `unresponsive` holder is not dead, so
the sender starts no replacement for it. It answers `404` with `reason` `unclaimed` or
`holder_lapsed` when no live session holds the role and nothing was kept: the sender asked for
that with `keep: false`, the publish names no `source_session`, no Dispatch post and no keep time
(`keep_for`) while `ENVOY_KEEP_ROLE_WITHOUT_SOURCE_SESSION` is unset, or the keep was refused or
failed, but for two keeps of a role's kept lane that the deployed stream does not capture. A keep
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
copy ends telling no one. Two publishes that name no `source_session` are kept whatever that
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
above. That reason is always `delivery_failed`, the one 504 reason the route gives: the message
is not known to have been stored for its holder (no live holder to forward to, a holder lookup
that failed or ran out of time, a publish or flush to the server that failed or timed out, or the
stream did not acknowledge storing the forward,
`bus.ErrForwardNotStored`). A forward a send stored itself - a new copy, or a duplicate of a send
of its own that went out unanswered - later than `roles.ForwardFenceAge` and the route's 3.5 s
budget after the resolution that chose its holder (`roles.ForwardStoredTooLate`) may sit on a
holder that lost the role. The route first judges that by the listener's clock when the stream
acknowledges the forward, and then by the stream's own: it reads the forward back and treats it
as late only when the time the stream stored it is late for the resolution too, and at least the
fence and the budget, less one minute for the two clocks, after the forward's own `issued_at`
(`frameStoredLate`). A forward the stream stored in time is answered `200`: a takeover record's
passes copy it should its holder lose the role. For a late one the route reads the role's claim
from the role bucket stream's leader before it answers (`withdrawLateForward`), for the role the
forward's topic names. When the claim still names the forward's holder, the holder reads the
forward from its own subject, a takeover copies it should the holder lose the role later, and the
send is answered `200`. When the claim names another session or none, the route withdraws the
forward. It publishes a withdrawal mark to the role's kept lane under the `Nats-Msg-Id` that a
takeover pass's or the session relay's copy of that frame takes, and the stream's own duplicate
window (72 hours, longer than any takeover record's life) decides which landed first; a mark the
stream answers as a duplicate is read back at the sequence it names. When the mark landed first,
no copy of the frame can store, and the send is answered `504 delivery_failed` with an error that
wraps `roles.ErrForwardStoredTooLate`; the sender's retry resolves the holder again and is the
message's delivery. When a copy landed first, the mark comes back a duplicate, the copy is
already on the kept lane, and the send is answered `200`. When the forward cannot be read back,
the claim cannot be read, or no mark can be published at all, the send is answered `503` with
`code: "maybe_stored"` and `Retry-After: 1`. That branch can give the role's holder a second copy
under a new event id if a later pass copies the forward and the sender retries: that duplicate is
accepted in place of a loss nothing reports.

A forward the stream answers as a duplicate of a frame another send stored, a retry under the
same key among them, withdraws nothing: it reads that frame back with the time the stream stored
it. A frame that carries `kept_at` (the kept lane's drain, or Dispatch's outbox, forwarded a kept
copy) or that the stream stored less than the fence and the budget, less one minute, after its
own `issued_at` can carry no withdrawal mark, and is answered at once as the forward the stream
holds, at any age, with no read of the kept lane. For a frame stored late the route asks the
stream: it publishes the frame's takeover copy to the kept lane of the role the frame's topic
names, under the `Nats-Msg-Id` the mark takes. A copy the stream stores stands, a handover of the
lane hands it to the role's holder, and the send is answered `200` for the frame. A duplicate is
read back at the sequence the stream names. A copy is answered `200` the same way, whatever its
age: nothing on the lane tells a copy a walk handed to a holder from one whose hour ended with no
holder, and a copy that reached a session is not handed out again. A mark means the frame was
withdrawn, so the route forwards the frame again, under its own event id and the id
`<forward id>:past-withdrawn:<sequence>`, which every listener derives alike, so the retries that
meet the frame store one forward past it on that holder's subject, and answers `200` for that
forward. That is one publish and at most one read of the lane. If the withdrawal cannot
be written, the copy or its read fails, or an edge listener cannot use the kept lane, the
send returns `503` with `code: "maybe_stored"` and `Retry-After: 1`. The listener records
`forward_unsettled`. If a key reused for a second role meets a withdrawn frame of the first role,
the publish route returns `409` and records `forward_key_conflict`. The sender must use a new key
for a different message. A frame for another role that was not withdrawn still gets the duplicate
answer for the frame that stands. The drain ends a conflicting kept copy with a dead letter to its
sender or a notice to Dispatch, as applicable. If the copy names no sender session and is not
Dispatch's, the listener logs the drop at ERROR and counts one failed delivery. The drain
continues with the next copy.

A retry under the same key is the same request, answered as the first send was. So when a frame's
copy on the kept lane ended its hour with no holder taking it, a later retry that meets the frame
as a duplicate is answered `200` while no session receives the message. The sender had the copy's
dead letter, which tells it to send the message again as a new message with a new key, when its
publish named a sender session (`judgeKeptRoleCopy`), whatever the copy's age: a stale copy, one no
walk read until more than an hour after its keep window ended (`roleKeepStaleAfter`), gets it too,
and its drop line and count name it stale. A copy of a publish that named no sender session ends
with the drop line (`listener dropped a kept role message older than the keep window`) and no
notice to anyone: the retry's `200` is the only answer that sender gets. Dispatch's own copies end
with an expiry notice to Dispatch in place of a dead letter. A
holder can be handed one message more than once under one event id, which its host shows once: a
holder whose own consumer still holds a frame whose takeover copy stands, and a holder of a
forward past a withdrawn frame, which keeps that frame's `issued_at`, so a later duplicate of it is
judged late and its takeover copy stands too. Nothing is deleted: the forward stays on the
holder's subject and the mark on
the kept lane, where the walk ends it with an Info line and forwards it to no one. A send whose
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
holder stops at a copy inside its hour, or three walks running make no progress at all; a walk
that failed is waited out on a widening cadence while the holder is live. The role's cursor,
`notifications.envoy.kept.cursor.<role>`, carries the lane's progress and one walk's claim of it,
so two listeners walking one lane do not forward a copy twice. A copy a walk ends in one cursor
write with no claim - one it sends nothing for, or one whose dead letter the stream would refuse
before its publish - carries an `end_id` of the walk's own in that write (`bus.KeptRoleCursor`).
When the stream stores the write and its answer is lost, the walk reads back the one write stored
after the cursor it wrote against, and reports the copy only when that write carries its own
`end_id`; another walk's write there means that walk reports it. A handover this process lost - a
restart, a rolling deploy - is picked up by a sweep every five minutes, which hands over every lane
that holds copies after its cursor, whether the role has a live holder, a holder that is not live
or no claim at all. Each listener sweeps at a phase of its own in each five minutes of the clock,
read from a hash of its host name (in Kubernetes, the pod's name), so its first sweep comes within
five minutes of its start and two listeners started together do not sweep together. A sweep's
pass walks the kept copies of every role from where its last completed pass left off. It reads
the stream's newest sequence as a common bound, then reads the default and keep-time copy
families through that bound with separate filters, and the head and cursor of each lane it finds.
An empty copy family costs no stored-message read. Only the stream leader answers these reads. Each
read loads the file-store block that holds its message. Reading the head of every lane across the
stream's 72 hours would load about the whole stream into the leader's memory. The next pass
starts at the oldest copy whose cursor has not passed it or whose lane head the sweep could not
read, and that the stream still holds. A copy at the stream's 72-hour age limit can leave between
the walk and its lane's head read and then read as past its lane's cursor, so a pass in which a
lane holds the walk reads the stream's first sequence once, after its last lane-head read; no copy
below it holds the walk, whatever its lane's cursor says, since it left at its age, no handover can
end it, and a walk held at it would start again at the stream's oldest kept copies. If no copy
holds the walk, the next pass starts after the last copy it walked. A copy waiting inside
its keep window keeps the walk about that window and one interval behind the stream's end. The
first pass of a listener process walks every kept copy the stream holds. So does a pass that reads
a stream identity other than the last
(`envoy_stream_id`), since a stream created again numbers its messages from 1; a pass that reads no
identity; and a pass that reads back the newest message any completed pass since the last reset
rested on - a copy a pass set the walk start by, or a drain cursor a lane-head read returned that
found a walked copy finished (one read, near the stream's end unless a lane holds the walk far
back) - and finds the stream no longer holds it at its sequence with its stored time, as a stream
restored from an older snapshot under the same identity between two passes does, and as a stream
does once that message left at its age (the last two at WARN). Before the walk, a pass checks the
stream identity and can read back a prior pass's mark even when the kept prefix is empty. A
restore during the pass can still leave a copy the loop does not walk again.
`envoy_role_kept_sweep_walked_total` counts the copies the walks read, and
`envoy_role_kept_sweep_hold_age_seconds` is the age of the copy the next walk starts at, 0 when none
holds it back; a pass held at a copy an hour past the end of its keep, and never under two hours
old, names the role whose lane holds it at WARN (`listener kept role sweep's walk is held back at a
copy two hours old or older`, with the copy's `keep_window`).
`envoy_role_kept_sweep_passes_total` counts the passes that completed, each one whose walk read
through its bound and whose context did not end, so copies walked with no pass counted are walks
that failed or were cut off. A walk that
finds no live holder ends each copy whose keep ended and stops at the first copy inside its keep,
which waits for the role's next live holder. The walk and the handover, the sweep's included, read
who holds the role from its claim record in the role bucket, never from the listener's copy of the
claims: a walk reads the record before each copy and goes on only while it names the holder the walk
forwards to, and a read that did not answer ends the walk as a failed one. Each forwarded copy
carries `kept_at`, the Unix-millisecond time its message was first kept, so the holder can judge
the message's age, and the forward's headers carry the same time (`Envoy-Keep-Since`,
`bus.Keep.Since`): a takeover's copy of the frame keeps it, and a copy's keep window counts from
it, not from the copy's own store time (`keptCopyStart`), so a message moved from holder to holder
ends, with its dead letter, one window after its publish.

A receipt tells a sender that a session of the role took its message: that the holder's session
answered the frame done to the relay that sent it, which is the message delivered into that
session. Neither the stream's acknowledgement of a forward nor the session consumer's ack floor is
one: the first says the frame is on the holder's subject, and the relay acknowledges frames the
session never receives - a frame it copies to the role's next holder because the role's claim names
another session (`takeOverFrame`), one NATS refused as too large to relay (`passTooLarge`), and one
an edge's relay socket withholds from its session, which it answers done with the header
`Envoy-Relay-Withheld: true` (`relayHeaderWithheld`). None of them sends a receipt. The answer
stays the word `done`, which a relay of an earlier release acknowledges as before; a relay socket
of an earlier release sets no header, so during a roll a frame such a socket withholds still sends
its receipt, until the roll ends. Only a sender that asked for receipts gets one: a Legion daemon's
role publish under its own session, on the daemon's own broker token (`daemonSendsAsItself`), whose
notice core reads them; the publish route marks its keep and its frames with `Envoy-Keep-Receipts`,
and every later forward of the message, from a kept lane or of a takeover's copy, carries the
mark. Each forward of such a message that Envoy tells its sender the end of
(`bus.KeptCopySession`) - the publish route's own and the walk's - carries the receipt it owes in
its headers (`owedReceipt`: `Envoy-Receipt-Id`, `-Key` and `-Role`): the id
`envoy.receipt.<role>.<the forward's Nats-Msg-Id>`, which names the message and the holder, the
key the sender gave the message, and the role. The relay that sends the frame to the holder's
session sends the receipt when the session answers it done, before it acknowledges the frame
(`settleOwedReceipt`), however long after the store that is: a stored envelope from source `envoy`
on the daemon's report subject, `notifications.legion.<project>.reports`
(`bus.LegionReportSubject`), under that id as its dedupe key and message id, so the stream holds
one receipt for each message and holder however many relays send it, with `source_event_id`
naming the message and `source_dedupe_key` the sender's key. Its text says when Envoy kept the
message, for a frame from a kept lane, or when the stream stored it for that session, for a frame
the publish route forwarded at once, and when the session took it. The dead letter of a copy whose
sender asked for receipts goes to that report subject too, with the sender's key in
`source_dedupe_key`; every other sender's dead letter stays on its agent subject and carries no
key. A Legion daemon's notice core reads the report subject alone and maps each report to its
notice by that key: a receipt ends the notice, and a dead letter ends its wait at that recipient,
so the core decides its next step without reading the report's text. Who may write
there is the trust boundary of the notice core's reports: a shared listener's grant publishes every
project's report subject; an edge listener's grant publishes the report subject of each project it
serves alone (`natsgrant.Edge`), beside that project's role subjects, so its relay's receipt of a
frame its session answered done is stored, and an edge machine can write a report for its own
projects' daemon notices only, as it can already message their roles; no session's grant publishes
any (`natsgrant.Session`), and the publish route refuses it to every caller as it refuses the wake
subjects (`bus.IsLegionReportSubject`). A host user its sessions share can write one too, the
trust every wake subject already carries.
A holder whose session never answers the frame sends no receipt; the takeover copies the frame to
the role's kept lane, where the next holder's forward owes a receipt of its own, or the copy ends
with its dead letter. A receipt the stream would refuse for good is not published, as a dead
letter is not (`deadLetterRefusal`: a sender that is not one subject token names another session's
subject, or none), and one the stream refused for good is not sent again; either is logged at
ERROR and the frame acknowledged. A receipt that failed for a reason that can pass has the frame
sent to the session again after its delay, so the session answers it done again, as at-least-once
delivery allows (R4), and the receipt is sent again under the same id; at the frame's twentieth
delivery (`relayReceiptDeliveries`) it is logged at WARN and the frame acknowledged.
`envoy_role_receipts_total{result}` counts them: `stored`, `refused` and `not_stored`. A receipt
itself wakes nobody: on the agent subject of a session with no record, or one whose consumer did
not take it, it is acknowledged with no wake and no hand-off (`envoyReceipt`). A frame that no
relay sends sends no receipt, and its sender's notice core moves it on at its own bound: a frame
to a session whose record names no consumer delivery.

A shared listener's relay sends a role frame only while the role's claim names its session: it
reads the claim before it sends the frame (`takeOverFrame`), copies a frame whose claim names
another session, or none, to the role's kept lane and acknowledges it, and gives back to the server
a frame whose claim read or copy failed, neither sent nor acknowledged. An edge's relay reads no
claim and sends every frame to its session: its grant publishes no kept lane, and nothing else
reads the frames on its session's own subject, since a claim made through an edge listener, a
release and a reap of a holder that went silent write no takeover record, so no takeover pass
copied them. A frame it did not send would be lost. So a former holder on an edge can receive a
role message after its role moved, under the message's one event id, which its host shows once:
delivery there is at least once, never lost.

A role send never answers 504 for a forward the stream may hold. A forward the stream stored past
its fence (`roles.ForwardStoredTooLate`) is withdrawn (`withdrawLateForward`), and the send
forwards the frame past the withdrawal to the role's holder as it resolves it then, in a window of
its own, and answers that forward (`answeredLateForward`, `pastWithdrawn`), so the message reaches
the role's holder; a shared relay of the former holder sends the withdrawn frame nothing, and an
edge relay may send it to the former holder too (above). A send whose window
ends after a forward went out and was not acknowledged answers 503 with code `maybe_stored`
(`roleSend.unacknowledged`, `forwardMayHaveStored`); 504 `delivery_failed` is left for a send no
forward of which could have stored the message: each refused by the stream, answered no-responders,
or ended before its publish.

On shutdown, the listener cancels every handover of a kept role lane. It waits for them within
the existing HTTP shutdown budget before draining the role lane or the main client. A wait whose
work has finished reports success even when its shutdown context has also ended. If handovers are
still running at the deadline, the listener warns and continues its bounded shutdown.

Each copy is kept for one hour from the time the stream stored it, or for the keep time Dispatch
asked (`keep_for`, below). No walk forwards a copy whose
keep ended: the first walk that reads it drops it, whether or not any session holds the role, and
counts it on `envoy_role_kept_expired_total`. When the listener kept that copy and its publish
named a sender session, the walk sends that session a dead letter. The publish route keeps no copy
for a publish that names none, except a role publish that names a Dispatch post or asks for a keep
time (above), unless `ENVOY_KEEP_ROLE_WITHOUT_SOURCE_SESSION=1`, and nor does the send route for a
send Dispatch marks with its role when no session holds the role live, except one that asks for a
keep time. Dispatch answers for a copy that names a Dispatch post or a keep time. A copy kept all
the same with no sender session, and not one Dispatch answers for, such as one published straight
onto the role lane, one the compatibility setting kept, or one kept for a live holder that then did
not take it, ends telling no one. At the end of its hour, on a delivery-mode refusal, or at a terminal key
conflict, the walk logs an ERROR and increments `envoy_role_kept_expired_unaccounted_total`.
Only the hour-end drop also increments `envoy_role_kept_expired_total`. The ERROR names
`forward_unconfirmed` if a forward may have reached the holder. The walk also sends a copy's sender session a
dead letter for a copy inside its hour whose live holder does not take the copy's delivery mode,
and `envoy_role_dead_letters_total` counts both. The dead letter is
a stored envelope from source `envoy` on the sender's agent subject, and it names the role, the copy's
event id, its first line, why Envoy dropped it, when Envoy kept it and dropped it, and the key the
sender gave the message (`keptCopyKey`: a takeover copy's names the key of the message it copied),
and tells the sender to send the message again as a new message with a new key, since a send
under the same key is answered as the first one was. The summary
of a copy from source `dispatch` is the head of a Dispatch comment's or message's body, which its
author can edit or delete before the copy's hour ends, so that copy's dead letter quotes none of
it: it names the post by its id and its `dispatch://` reference, read from the Dispatch event the
copy's payload holds, or by the copy's event id alone where that event names no post
(`keptCopyNamed`). The stream
holds one dead letter for each copy, however many walks send it. A dead letter the bus refuses
before it sends anything, because the deployed stream does not capture the sender's agent
subject, as a read of its subjects made for the publish confirms (`bus.ErrSubjectNotDeployed`,
from `bus.Client.PublishStoredAs`), is a publish that failed for a reason that can pass: the walk ends
as a failed one with the copy's claim left, so the copy is not released, and the walk that takes
the claim over once it is past `bus.KeptRoleClaimWindow` sends the dead letter again
(`endKeptCopyWithPublish`). A copy whose hour ended more than an hour before the walk, and that
no walk has claimed, is dropped as stale and still gets its dead letter; the drop line and the
count name it stale. A copy Dispatch's outbox kept gets no dead letter at all: whatever its age, and inside its
hour when the role's live holder does not take its delivery mode, the walk tells Dispatch with an
expiry notice instead (below). Nor does a copy of a role publish that names a Dispatch post and
that the publish route kept: at the same two ends, the walk stores the same expiry notice for
Dispatch, naming the post. An expired one counts under `kept_by="listener"`. While a lane holds a
copy the listener kept with at least twenty minutes of its keep window left, and no live session
holds the role, each sweep raises the role's wake report again, on `notifications.legion.wake` and
on the wake subject of the project the role's token names ("Wake subjects" below), at most once for
a role in each five-minute interval on each subject across every listener. A sweep's report the bus
refuses before it sends anything, while the deployed stream does not capture one of its wake
subjects, as a read of its subjects made for the publish confirms (`bus.ErrSubjectNotDeployed`), is
logged and not sent again by that sweep, and so is a report the stream did not store both copies
of; the next sweep raises it again while the two conditions above hold, and meets a copy already
stored as a duplicate (`publishSweptRoleWake`).
`GET /v1/roles/<role>`
still answers 404 for an unheld or lapsed role: only the publish route gained the kept answer, and
the send route's for a send Dispatch marks with its role, whose role moved before it arrived to a
session that holds it live, that names a `source_session`, or that asks for a keep time
(`keep_for`), whose target may then also be a holder that is not live. A
sender that keeps a queue of its own and redelivers from it asks not to be kept (`keep: false` in
the publish body) and gets the 404. The Legion daemon's notice queue does. The opt-out is the
route's alone: a message published straight onto a role lane is always kept. Dispatch's
role-routed events do not cross the lane: the outbox keeps its own copies on the kept lane (below).

Dispatch's verified principal (`ENVOY_DISPATCH_PRINCIPAL`) and a Legion daemon's own broker token
(`daemonCaller`) may ask for a keep time of their own: `keep_for`, a Go duration of a whole number
of minutes from 1 minute to 3 hours for Dispatch and to 1 hour, Envoy's keep, for a daemon
(`bus.ParseKeepFor`, `bus.KeptRoleWindowMax`, `roleKeepWindow`), on a role publish and on a send
marked with a role (`listenerwire.PublishRequest.KeepFor`, `listenerwire.SendRequest.KeepFor`,
`parseKeepFor`). The daemon's notice core keeps no message of its own: it asks Envoy to keep each
notice for the time it waits on the notice's recipient, on a role of its own project, and names its
own session (`legion-daemon:<P>`) as the sender. A keep time makes no publish Dispatch's own: only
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
(`notifications.envoy.kept.>`), no consumer filter takes them, and a listener of an earlier build
walks and ends only the default lanes. One send has one copy across all of a role's lanes: a copy
on a keep-time lane takes the message id the same send's copy on the default lane would take
(`bus.KeptMsgID`), the stream's duplicate window holds across subjects, and the read at the
sequence a duplicate names (`readKeptRoleAt`, under the kept prefix) takes the message on
whichever of the role's lanes holds it: a repeat whose copy is still kept names that copy's
`kept_until` whatever keep time it asks, and a repeat whose copy ended stores a new copy under the
`:after:<seq>` rule on the lane of the keep time it asks. The copy carries the keep time and the
send's own dedupe key (`publish.<idempotency_key>` for a publish, the send's key for a send) in
the NATS headers `Envoy-Keep-For` and `Envoy-Keep-Key` (`bus.KeptKeepForHeader`,
`bus.KeptKeepKeyHeader`, read into `bus.StoredMessage.Keep` by `bus.KeepOf`), which only the
listener writes, and only after it proved Dispatch's principal, so every reader of the copy
measures it by its own keep (`keptCopyWindow`). A holder's claim drains each of the role's lanes,
the default lane and each keep-time lane the stream's subject list names for the role (`keptRoleLanes`;
when the stream does not give that list - no answer within `roleKeepDrainWindow` (a lookup
lost with its connection is sent again within that window) or a stream error - a claim's
handover drains only the default lane, and a sweep's handover the lanes on which the sweep
found copies left, and the default lane),
under the role's guard, each from its own cursor under its own claims, in turns
(`handOverKeptLanes`): each pass of a lane runs in turn, and a lane whose next pass must wait - a
read or a walk that failed, on its own widening pauses, or the default lane under another walk's
claim, walked again after `bus.KeptRoleClaimWindow` - waits while the role's other
lanes are walked, so no lane holds another back. A copy
that waits for a live holder, and a keep-time lane another walk holds a claim on, end that lane's
part, the second left to that walk and the sweep. Copies of one lane reach the holder in stream
order, and two lanes carry no order between them. The sweep reads
the default lanes and the keep-time lanes with two filters from its one position, keys each lane by
role and keep time, and holds that position at the lowest copy any lane still holds unfinished; a
lane's copies wake their role while 20 minutes of their own keep are left. A copy's kind is its
owner's: unless it is already an outbox or a Dispatch post copy, a copy with a keep time whose
source is `dispatch`, which only Dispatch's principal can send, is `bus.KeptCopyDispatchKept`
(`bus.ClassifyKeptCopyFor`), and the stale rule drops none of them. Dispatch answers for it: when
its keep ends with no session taking it, on a delivery-mode refusal, or at a terminal key
conflict, the walk stores the expiry notice below, whatever the copy's age, with the
`Envoy-Keep-Key` value as its dedupe key and `keep_for`, the keep time it was kept for, which is
how a reader of the notice tells its kind (`bus.KeptCopyExpiry.CopyKind`); the expired count
names it `kept_by="dispatch_keep_for"`. A Legion daemon's copy with a keep time names the daemon's
session as its sender, so it is a copy owed a dead letter, which goes to the daemon's report
subject, `notifications.legion.<project>.reports` (`daemonReports`), and never a notice on
Dispatch's expiry lane. A publish that names a Dispatch post and
asks for a keep time stays a copy of that post, kept for that time on that time's lane.

Each frame the listener stores for a holder of a send with a keep time carries both headers: the
walk's forward of a kept copy, the publish route's live forward, and the store of a live marked
send. The envelope does not change, so a released plugin reads the frame as it reads any. A takeover's
copy of such a frame (`keepTakenRoleFrame`) keeps both headers and goes on that keep time's lane,
from each of its callers: the takeover pass, the session relay and the settlement of a late
forward. A copy of a copy keeps both too, so after any number of takeovers the expiry notice names
the send's own key, where the copy's message id names only the key of the frame one takeover
copied. A second forward of a late frame, by `forwardPastLateFrame` or by the publish route's
retry past a withdrawal, keeps the stored frame's headers. The takeover pass reads back 3 hours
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
(`roleSend.noHolder`), with nothing handed off, nothing kept and no wake raised, and on a topic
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

A role taken by a different session gets the role messages its previous holder did not read. A
holder stays live for five minutes after its last registration, and every role route judges it by
that age alone, so a message sent to the role while the holder had crashed inside that window is
stored on the holder's own subject (`notifications.agent.<holder>`), where only that session
reads it. Before each try of a claim's write, when the claim record that try read names another
session, the claim route publishes a takeover record on a lane of the listener's own,
`notifications.envoy.takeover.<role>.<previous holder>.<attempt>`, with the claim's time. The
stream carries that lane, no consumer filter takes it and no session may register it, as the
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
the previous holder's subject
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
(`readRoleFrame`): past a leading UTF-8 byte order mark, the message's top-level fields are split
by their brackets and strings, at any depth,
as the plugins' `JSON.parse` splits them, and only its `topic` and `role` fields are read, each by
its exact key, the last of a repeated key winning. The plugins read `topic` the same way; they
never read `role` from an inbound frame, so the rule for it is the listener's own. So a later
`"TOPIC"` key, an event id written as a number, or a value nested deeper than the 10,000 levels
`encoding/json` reads does not change what it is. That read keeps the event id beside the two and
no other field, so the relay's read of a frame makes no allocation for each key the frame holds,
and its error names a field and its JSON type, or a key quoted and cut to 40 characters of the
quote, never a whole value: the walk logs it. Only for a role message to copy is the envelope then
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
is the envelope without the forward mark, with the message's event id and a dedupe key of its own
in the minted form (32 hex digits of the SHA-256 of the message's key and the frame's stream
sequence, after `publish.` when the message's key has it, as the publish route's keys do, and after
`agent.takeover.` otherwise, so a copy of a copy is still the listener's and not Dispatch's outbox's
by its key), under the kept message id followed by `:frame:` and that sequence, so two
copies of one frame are stored once and no copy is dropped as a repeat of an earlier kept copy of
the same message. A minted key names its event, so every walk, a listener of the release before
included, forwards the copy under that key: a role taken back reaches its previous holder, where
the role lane's own forward of the message to it would have the stream drop the copy, and a host
that already showed the message drops the copy by its event id. A pass reads at most
two hundred messages and writes the record again with the sequence it reached. The claim route's
handover runs passes before it walks the lane, and the sweep runs passes of every record that is
not finished every five minutes, so a listener that stopped at any step delays a message and loses
none. After an ordinary record's one-hour window ends, a pass uses filtered stream info and,
if the previous holder's subject is not empty, the newest stored message's sequence. If no
messages remain at or after the record's saved sequence, the pass marks it finished without
reading the claim. Otherwise it checks the claim and reads through that bound, without asking
for a message after it. The role forward fence ensures forwards that resolved the previous
holder before the claim have already stored if they are eligible for copying.
No pass runs a finished record again or writes over it. Each listener reads it again only when
the age limit removes an older message from its subject. The record ages out with the stream.
The sweep does not read the kept lane for a role absent from its walk unless a takeover pass
may have written a copy there. A copy stored after the walk's bound remains for the next sweep
if no handover reaches it first. The claim route still drains the kept lane after its passes.
A listener whose NATS user holds none of the session consumers' calls, Dispatch's and a host's,
runs no pass and reads no record. Its grant probe uses a bounded consumer list, and it retries
a refusal after ten minutes. A role release, a reaper's delete of its claim, or a claim no read
answers leaves its records where they are.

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
the session in its own conversation on its own agent subject (`dispatchDirectMessage`). It then
judges a role message by its role only when its topic is a role lane or an agent subject in the old
form or in the new form under one of the token's projects (`roleFrameVerdict`,
`roleMarkOnAgentSubject`); a role-marked frame with any other topic, or none, it judges by its
topic, as a frame with no role mark.

A session that replaces another of its own principal (below) gets the replaced session's unread
messages, whether or not the replaced session's claim of the role still stands. The role claim
reaper frees a dead holder's claim, so the claim of the session that replaces it often reads no
holder and writes no takeover record; the claimant names the session it replaces instead, in
`previous_session_id`, on a soft claim or an outright one (a Legion session names the session its
claim abandoned, which the daemon's registration answers as `replaces`). Once such a claim lands,
the claim route writes a handover record, a takeover record whose attempt token is
`handover-<claimant>` (`bus.HandoverSubject`): one subject for a claimant and the session it
names, so a claim made again at each registration costs no second record, and a write that finds
the record is no error.
A record that did not store, and a rule the listener could not read (below), answer the claim
`503` with `Retry-After: 1` and the code `handover_unrecorded` (`listenerwire.CodeHandoverUnrecorded`):
the claim stands, and the client's next claim judges and writes the record. A `previous_session_id`
no session consumer can be named for (one holding `.`, `*`, `>`, `/`, `\` or whitespace) is
answered `400` before anything is written. A handover record's passes are a takeover record's,
with five differences.

First, while the replaced session is `live` they copy nothing and set the record back as a pass
that finds the previous holder holding the role does: a session that answers reads its own
messages, and a person's direct messages go to no other session while that person's session
answers. A handover record's life runs from the last pass that found the replaced session live, or
holding the role, where that is later than the claim, and such a pass never finishes it: a session
that stays live past the record's life and then stops is handed over then.

Second, they copy nothing either, and set the record back the same way without moving its life,
while the two sessions' last registrations do not name one principal: a session that registered
as another principal since the claim, or while the pass runs, is handed nothing more. The two
rules are one gate (`handoverFence`), judged before the pass and again as the last step before
each copy: the session's state from the listener's cache and, where that does not read it live,
from the session bucket's leader (`sessionLiveNow`), and both registrations from the known-session
bucket's leader (`handoverStands`), each copy held to the principal the pass started under. So a
registration that lands while a pass runs, through any listener, ends it before its next copy.

Third, they copy more of the replaced session's subject: a role message of any role goes to that
role's kept lane, whose walk hands it to the role's next live holder within the hour (the
claimant, for each role it claims), and a message whose topic is the replaced session's own agent
subject, in either form - a direct message to it, or a dead letter - goes to the claimant's own
agent subject, with the claimant's subject as its topic, the message's event id and sender, and a
dedupe key in the minted form, under the message id
`notifications.agent.<claimant>:handover:<event id>`, so the stream keeps one copy of a message
for a session however many passes, records and hops make it, and two sessions that each replaced
the other copy a message to and fro once. A message that names no event id is given one on its
first copy, drawn from the frame it was first read from (`handedOverEventID`), and every later
copy keeps it. A direct message has no hour: it is copied however long before the claim it was
stored, from the replaced session's floor on.

Fourth, with no floor known, a pass starts at the first message the stream holds on the replaced
session's subject, not three hours (`maxRoleKeepWindow`) before the claim as a takeover record's does, so a direct message
stored earlier and never read is handed over too, along with what the session read in the
stream's retention.

Fifth, a handover record lives the stream's retention, 72 hours (`handoverRecordLife`), not the
one-hour keep window: nothing fences a direct send to a session as the role lane's fence fences a
forward, and a sender can write to the replaced session long after the claim (a person who answers
a Dispatch ask the session made, a peer that knows its id). Each message sent to the replaced
session within that time is handed over; one sent after the record finished stays on the replaced
session's own subject for the stream's retention, as every message to a session that is not live
did before handovers. While it lives, each sweep's pass of the record on each listener that runs
passes reads the role's claim, the replaced session's state, both principals and the replaced
session's subject, and writes the record again every 15 minutes.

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
nothing. Before a registration changes anything of the session (its entry, its consumer, its
relay, a role claim it releases or renews), the listener reads the session's record from the
bucket's leader, and where it names another principal, recorded, writes it again with no
principal recorded over the revision the read found, keeping its topics, title, capabilities and
last_seen (`session.KnownSessions.AdmitRegistration`): from then on the gate refuses every
handover to or from the session until the registration's own write records the new principal,
while a send to the session and a publish's count still find the record if that write never
comes, as for a stopped session whose registration is refused after its admission. A record
stored in chunks is joined and written again with every topic it held, and one whose chunks are
gone is written whole from its manifest's view. A leader that does not answer, and a clear the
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
record naming the first one's principal. A registration whose record a listener's copy holds
unchanged inside the refresh age is skipped only where its admission found the leader's record
naming its principal and the leader still holds that revision; otherwise it is the
compare-and-swap write, so a skip never answers `200` over a record written since the admission.
A registration whose write failed is answered the same `503` unless the leader confirms the
record names its principal, none recorded, or nothing; so the session registers again until the
record names the principal it registers as. What no step fences is a registration whose listener
stops between the session entry's write and the record's write: the record another registration
wrote since stands beside its entry until its client registers again. The claim
route writes the handover record
only when the claim's credential, the claimant's last registration and the replaced session's
last registration name one principal, none equal to none, each registration read from the
bucket's leader (`session.KnownSessions.Read`). A replaced session with no record, one whose
principal no registration of this build recorded, a listener with no known-session store, and a
listener whose known-session bucket is not open are refused. A refused claim stands, writes no
handover record, is answered `200` with a warning that
no message of that session is handed over, and is logged at INFO with the role and both sessions;
the replaced session's consumer keeps its messages for that session. A refused claim that took
the role from the session it names still moves that role's own unread messages to the role's
holder, as every takeover does, since they were sent to the role, and its warning says so. What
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
identity (`ENVOY_DISPATCH_PRINCIPAL`), and answers every other caller the same successors with no
principal, so no session reads which person or service another session registered as; a listener
whose known-session bucket is not open names no successor, as it hands nothing over. A listener of an earlier build reads a
known-session record with its principal unknown and writes it back without one, so a record such
a listener rewrote names no recorded principal until its session's next registration through
this build, and a claim naming that session is refused until then, whatever its credential.

The session relay delivers a role message to a session only while the role's claim names that
session. It reads the claim from the role bucket for each frame that is a role message; when the
claim names another session, or none, it copies the frame to the role's kept lane as a pass does,
with the keep headers its delivery carried, on that keep time's lane,
acknowledges it only once the stream stored the copy, and logs `listener session relay copied a
role message to the role's kept lane` with the session, the role, the holder and the event id. A
frame under such a claim that the listener's wire rules or the envelope's own refuse is copied the
same way, with the values the copy keeps as above, and the walk forwards it. A frame whose role
no read can tell (not a JSON object, or a topic or `role` that is not a string and names no role)
is sent to the session whose subject holds it, as a frame that is no role message is. So the relay
ends no message: every role message it tells is copied or delivered. A claim read or a copy that
failed gives the frame back with a delay, neither delivered nor acknowledged. A frame that is no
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
`internal/roles`) and sends the envelope, its role topic kept, to the holder's agent subject, so
Dispatch's events no longer cross `notifications.role.*`. That resolution writes nothing to the
role bucket here either. A role with no claim, and one whose holder is `gone`, is kept on that
role's kept lane for one hour for the holder that claims it next, as the listener's own copies
are, and the `gone` holder's claim is left where it is for the role claim reaper. When an outbox
copy's hour ends with no session taking it, or the role's live holder does not take its delivery
mode inside that hour, the walk that drops it sends no dead letter: it stores
an expiry notice on `notifications.envoy.kept.expired.<role>` instead (`bus.KeptCopyExpiry`: the
event id, the role, the attempt the copy was kept for, its dedupe key, its stream sequence, when it
was kept and dropped, and `forward_unconfirmed`, set when a walk claimed the copy to forward it and
no walk confirmed that forward, so the copy may have reached the session that held the role), one
per copy under the message id `envoy.kept-expired.<role>.<sequence>`, counted on
`envoy_role_kept_expiry_notices_total`. Dispatch's outbox reads either end alike, since the notice
names no reason: it keeps the event again, or records it undelivered at its third keep. The walk
stores the same notice for a copy of a role publish that names a Dispatch post (`dispatch_post`,
above) and that the publish route kept, at the same two ends. Its source
event id is `dispatch-post:<kind>:<id>`, which names the post and not an outbox event. The walk
judges the kind of each copy by `bus.ClassifyKeptCopyFor` over the envelope and the keep time
read from its header. The listener's keep and its wake scan use the same rule. There are five kinds:
an outbox copy (source `dispatch`, no role mark, a key that does not begin with `publish.` and no
post in its source event id), a copy of a Dispatch post (the same, under a `publish.` key and with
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
`Dispatch` (its envoy-listener runs beside envoy-dispatch), and the legacy `ListenerHost` and
`Host` sets built on the listener's (`natsgrant/natsgrant.go`). Dispatch reads it with the
stream's stored-message read its grant holds; `ListenerHost` and `Host` also subscribe every
notification topic, so they receive it. No session's own set (`Session`, `SessionPattern`) can
read it: no consumer filter takes it, no session may register an interest reaching it, those sets
hold no stream read, and the publish route refuses it. A legacy host's sessions that share its
`Host` user share that user's reach. Dispatch's outbox reads the notices from the stream every
30 seconds, and after every scan, with the stored-message read it already holds
(`readKeptExpiries`). Its cursor in `outbox_kept_expiry_cursor` names the stream it counts in by
the stream's identity (`bus.StreamIDMetadataKey`), which the outbox reads at most every 30
seconds: a stream created again numbers its notices below a cursor of the one before it, so the
outbox sets such a cursor back to the new stream's start, with one Error line, and reads its
notices from the first. It passes over a notice whose role is no valid role name, that was stored
on another role's expiry subject, whose event was never routed to that role, or that does not
name that event's copy: the notice's sequence is not below its own; the role's kept lane holds a
message there that no read can decode, or another copy than Dispatch's copy of that event under
the notice's dedupe key; or the lane holds nothing there, and the sequence is at or past the
first message the stream still holds, so the stream's retention did not remove a copy there: the
stream removes kept-lane messages oldest first by their age alone, since it discards new messages at
its byte limit and, under interest retention, the retention durable (`keep-to-max-age-g<stream
generation>`) covers `notifications.envoy.kept.>`, so no acknowledgement removes one mid-stream; and
this assumes it has no per-subject limit, which would remove older messages mid-stream. A
passed-over notice writes no row, so nothing is kept again and nothing is recorded undelivered.
It records each other notice in `outbox_role_copy_expiries`, keyed by the event, the role and
the attempt, which is the outbox's own next attempt for that pair (the notice's own attempt is
logged), so a repeated notice reopens the event's delivery to that role once. It then keeps the
event's copy again, read
back from the kept lane by its sequence, under the next attempt (`bus.KeptAttemptMsgID`), or
forwards it to the session that holds the role by then (`keepExpiredCopiesAgain`); nothing else
of the event is sent again. After the third keep (`maxRoleKeeps`) has expired, the outbox stops
and appends a `role.undelivered` event on the event's own issue, document or project, written by
a system actor so it reaches no role, which a person reads in that owner's history. It stops the
same way, with fewer keeps, when a copy cannot be kept again: the stream's retention has removed
it; the stream holds at its sequence a message no read can decode or another event's copy, which
only a stream created again since the notice's record can hold there; or NATS refused its keep or
its forward for good. Where the bound
is reached or no other copy carries its delivery on, every expiry of the event still owed a keep
is settled, and its one `role.undelivered` record is appended, so nothing keeps it again. A copy
that cannot be kept again ends nothing while another copy of the event carries its delivery on,
that is, while another expiry of it is still owed a keep or was kept, forwarded or skipped after
this one was recorded; its row is settled `carried`, and nothing else is written. The outbox also
notes the event in
`outbox_role_undelivered_notes` for a message on the event's issue, or on the issue of the
document a document event is about: the first such note of a role on an issue opens a one-hour
window, every later note of that role there joins it, and once the hour has ended the outbox
posts one message naming every event of the window, through the issue message route's own writer
(`api.Background.PostSystemMessage`) under the same system actor, so it wakes no route either.
The window is kept in Postgres, and its message is written under an id derived from the issue,
the role, the moment the window opened and the events it names. So a restart does not lose the
window, and a post made again after a crash between the post and its mark writes no second
message. A note joins only a window whose message is not posted yet. A long window's events go in
several lists, each at most 50 events and 16,000 UTF-16 units, so no block of the message passes
the writer's 32,000-unit block bound. A reference over 4,096 units, which only a document kept
from before the name bound can have, is named by the document's id and the reference's length
instead. Only the publisher hold's holder records a notice, claims an expiry or posts a window.
Each write that may append a `role.undelivered` record - a notice's record, and a record of a
copy that cannot be kept again - is one holder transaction: it reads the hold's row first with
no lock, and locks it for share only as its last statement before the commit, rolling back when
the hold is no longer its own. So a takeover of the hold either lands before that lock and makes
the record roll back, or waits for its commit, and the new holder reads every write it made; and
the hold's renewal never waits behind a record that is itself waiting on an issue's lock. The
pass's other writes to `outbox_role_copy_expiries` are single statements that check the hold
themselves. An event of
no issue and
of no issue's document never has a copy kept for a role, since the route is read from the issue
alone (`readBatchSQL`, `coalesce(i.route, ai.route)`), and such an expiry logs one Error line. An
`unresponsive` holder's event stays pending and is retried, as a read that failed is, until that
session answers or its record passes the gone horizon: a copy kept for it would spend one of
those three keeps on a session that is still alive. The outbox raises no exception.
That forward is stored only: one copy on the holder's agent subject under its own
`Nats-Msg-Id` (`bus.ForwardMsgID` of the forward's dedupe key and that subject), counted
reached on the stream's acknowledgement of the copy and on nothing else, with no receipt from
any holder, since the holder reads the copy from its own session consumer; a forward the stream
did not acknowledge stays pending in the outbox and is retried.
The listener's role lane names its own forward by the same rule with one exception
(`roleForward.msgID`): the forward's dedupe key and the agent subject when the original
envelope's dedupe key, before the forward's `envoy.role.forward.` prefix is added, names its
event, and the envelope's `event_id` and the agent subject otherwise, since two distinct
envelopes can share a key their sender chose.
So the stream stores one copy of a message per recipient however often it is forwarded, and
two messages under one key as two.

When a role delivery has no holder, or the stream stored no forward for the holder it found,
Envoy emits an envelope on `notifications.envoy.exceptions.<original-topic>`. So does a role-lane
publish the API refuses because no live session holds the role: that refusal is still answered
`404`, and the exception goes out behind the answer, on a goroutine of its own, so it never delays
it. This adds a bus signal only: no Legion consumer acts on a peer's refusal. Upgrade every Legion
daemon before the listener: an older daemon reads either refusal reason as malformed and logs
`ERROR role-lane exception not re-held` once for each refused attempt to publish its own notice. A
held notice row tries again after 1, 2, 4, 8, 16 and 32 s and then every 64 s, and only the oldest
held notice of each architect publishes, so that is about seven ERROR lines in the first minute and
then one every 64 s for each architect whose role is unheld while it has a notice to deliver. The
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
report, keyed on the message's dedupe key as below. That is the window between a Legion role's
process ending and the daemon's clean stop of its session reaching the listener: the record still
stood, so the message was acknowledged at once before this hold and nothing woke the role
(dispatch://INFRA-9190). The hold counts against the cap below (64 held at once): a message that
finds the cap reached has its wake reported at once and logs WARN `listener could not hold a copy
for its session's consumer` with `reason` `deferral_cap`, and one first seen at the stream's 20th
and last delivery is decided there on the consumer's read with the same WARN and `reason`
`last_delivery`. A wake for a message a live session was about to take costs the daemon a mark on
a live claim, or, for a claim still in its release, a resume once the release has recorded it.
A listener that restarts during a hold holds the message once more
and then decides it. A record that names no consumer delivery, or a consumer that starts past the
message, is acknowledged and counted `skipped` at once, since the consumer of the session's next
registration delivers it. Only a listener whose NATS user holds the session consumers' calls
holds a message (`readsSessionConsumers`, the takeover pass's answer): an edge listener, which
reports no wake, and the listener beside envoy-dispatch (`natsgrant.Dispatch`) acknowledge it as
before, and the listeners that hold the calls hold it. A message a listener already holds when the
server starts refusing it those calls gets the session's wake at its next delivery, with no read and
the WARN `listener can no longer read the session's consumer, so the copy it holds reports the
session's wake`.

A message whose session's interest row names another listener is that listener's to decide, and
this one acknowledges it. A message to a session with no record, or with a record past the gone
horizon, waits once. Its first delivery is sent back for `ENVOY_UNPLACEABLE_RETRY_WINDOW` (default
60 s), counted from that delivery and not from the message's age in the stream, so a session that
is only restarting registers again and gets the message from its consumer with no wake. When the
session still has no record at the next delivery, the listener decides the message
(`decideNoRecordAgentMessage`): a listener whose user holds the session consumers' calls reads the
session's consumer first, and a message that consumer took before the session went is acknowledged
and counted `skipped` with no wake. The listener beside envoy-dispatch makes no such read: it
decides the message as below, so a message the session read before its stop still gets a wake from
it and the role still resumes for it. Otherwise the listener
first offers the message to the session's Legion daemon
(`offerAgentDeliveryToLegion`, under the rules of `handOffToLegion`: the Legion agent registry
names the session, its project last said it answers, and the session bucket's leader holds no
record of the session within the gone horizon). The offer publishes a hand-off
(`listenerwire.LegionHandoff`) on `notifications.legion.<project>.agents.<session>`. A message
handed off logs INFO `listener agent handed off to its legion daemon`, counts `handed_off`,
reports no wake, and is
acknowledged. A hand-off whose publish failed logs ERROR `listener legion hand-off failed`,
counts `failed`, and reports no wake; so does a hand-off refused because the deployed stream does
not capture the hand-off subject, as a read of its subjects made for the hand-off's publish
confirms (`bus.ErrSubjectNotDeployed`). Below the stream's 20th and last delivery the
message is sent back to be decided again; at that last delivery, after which the stream delivers
it no more, and on a core delivery, which nothing delivers again, it ends with that ERROR line
alone. A
message no daemon took gets one wake report, on `notifications.legion.wake` and on the wake subject
of the project the session's Legion agent registry entry names ("Wake subjects" below), keyed on
the message's dedupe key (`agentWakeID`), as the send route's report of the same message is, so
the stream keeps one agent wake of the message on each subject whichever listeners decide it. Its
project comes from
the offer's read of the entry, or, where the offer made none, from one read within 2 s
(`legionRegistryReadBound`), which can add 2 s to that delivery. The listener waits up to 2 s for
the stream to store each copy. A report whose copies are both stored, or were stored already under
its key, logs INFO `listener agent wake reported`, counts `wake_reported`, and the message is
acknowledged. A report the stream did not store both copies of sends the message back for the
same wait, and at the stream's 20th and last delivery the listener logs WARN `listener agent wake
not stored` and acknowledges the message. A read of the record that does not answer is neither a
record nor the lack of one: the message is sent back for the wait, the listener logs WARN
`listener agent record unread` once for that message, and at the last delivery it decides the
message as for no record, the offer to the daemon first. A message to a session with no record is
decided at once under a wait at or below zero, on a core delivery, and on a durable delivery whose
metadata does not parse. A read that did not answer is decided at once only on the last two; under
a wait at or below zero its message comes back with no delay until the last delivery.

At most 64 first deliveries wait at once, for the agent wait and for a session's consumer together
— a quarter of the durable's 256 ack-pending slots, one
of which a waiting message holds for its whole wait — and a first delivery that finds that cap
reached reports its wake at once. With the 9 s hold that is about seven held messages a second
of steady traffic to live sessions before one reports at once. A message sent back after a report the stream did not store, or
after a read that did not answer, takes a free slot when there is one and is sent back whether or
not it got one, so the 64 bounds the first deliveries' waits alone. The 64 is one budget for the
whole listener: a single set, made once at start and shared by every delivery handler built from
it, the one a self-health rebind builds after a NATS flap included, so a rebind opens no second
budget beside the first. The set is keyed on each message's JetStream stream sequence, so only
that message's next delivery gives its slot back, and a redelivery of a message this listener
never sent back (an expired ack wait) frees nothing. A slot whose message never comes back here
(the stream dropped or purged it, or its redelivery reached another subscriber) expires after the
wait plus two 60 s ack waits, 180 s at the default, the longest a waiting message can stay
pending, so such slots cannot hold the budget for longer than that.

A role lane publishes its exception on the attempt itself, since nothing redelivers a core message.
No path NAKs a message because its exception could not be published. Such a failure logs ERROR
`listener exception publish failed`. A fan-out refusal whose exception failed also clears the
attempt record the refusal wrote, so an identical redelivery decides the refusal again and
publishes its exception, where it would otherwise be skipped as already attempted. Role
exceptions use core NATS with the role lane. A team topic's exception keeps JetStream, since the
stream captures its lane. Exception topics do not produce further exception events.

### Wake subjects

The listener reports each wake of a released Legion pod on the shared wake subject, `notifications.legion.wake` (`bus.LegionWakeTopic`), which every Legion daemon reads.
It stores each report of a known project on that project's wake subject too, `notifications.legion.<project token>.wake` (`contracts.LegionWakeSubject`): the route's role wake (`reportRoleWake`), the sweep's role wake (`publishSweptRoleWake`), the send route's agent wake (`reportAgentWake`), the durable's agent wake (`storeAgentWake`) and the followed-topic wake (`reportFollowedWakes`).
Every report is stored through one pair publish (`storeWakeCopies`).
The shared copy goes first, under the report's key as its stream message id and its dedupe key.
The project copy goes after it, with stream message id `<key>:<project subject>` (`bus.ForwardMsgID`).
The two copies are one envelope but for its topic, which names the subject that stores the copy, so both carry one event id.
Where the stream answers that it already held the shared copy, the project copy is the copy the stream holds, read by the sequence its answer names (`STREAM.MSG.GET`, which the listener's grant holds), so the copies match also where two listeners raced to store one keyed report.
A report counts as stored only once both its copies are stored.
A copy the stream answers as a duplicate counts as stored, so a retry of the pair stores no second copy of either.
The route's reports retry the pair until both copies are stored, the grant refuses one, `wakeReportBudget` (5 minutes) ends or the listener stops.
The durable's agent wake and the followed-topic wake use redelivery of the original message to retry the pair, within that message's delivery limit.
The sweep's role wake makes one attempt and relies on the next sweep to report again.
The line `legion wake report published`, or `legion wake report was already stored` where the stream held the last copy already, names each subject that stores the report in `subjects`.

A role wake's project is the token after `legion-` in the role's name, up to its next hyphen, in either form of the name (`contracts.CanonicalRole`), as the daemon reads it (`roleWakeProject`): an issue's role token and the controller's `legion-<project token>-controller` alike.
An agent or followed-topic wake's project is the `legion_project` of the session's entry in the Legion agent registry (`legionagents.Agent.LegionProject`).
An agent wake reuses the entry the send route's hand-off or the durable's offer read (`legionHandoffTarget.read`).
Where neither read the entry, the wake makes one read within `legionRegistryReadBound` (2 s), through `agentWakeProject`.
The send route makes that read off its answer, so the read delays no answer.
Each listener reads a followed-topic wake's session entry at most once in each five-minute interval (`followedWakeMemo.project`), within the same 2 s bound.

A wake of no project the listener knows goes on `notifications.legion.wake` alone, and the listener counts it on `envoy_listener_wakes_without_project_total{kind,cause}`.
The cause is `not_a_legion_role` for a role wake whose role names no Legion project, `no_entry` for an agent or followed-topic wake of a session the registry holds no entry for, and `unread` for one whose entry the listener could not read: a read that failed or ran past its bound, a registry that is not open, or an entry that does not decode or names no project token.
Each listener counts each wake it decides, whether or not its publish then succeeds, so one message that the send route and two durables judge counts three times.
The listener declares at its start, at 0, the five series that can occur (`wakesWithoutProjectSeries`): `role_message` with `not_a_legion_role`, and `agent_message` and `followed_topic` each with `no_entry` and with `unread`.
`listener_ready` names no project: it goes on `notifications.legion.wake` alone, at the listener's start and every 5 minutes, and is counted under no cause.

The route's role wake and each `listener_ready` take a key of their own (`freshWakeID`), the sweep's role wake the role and its five-minute interval (`sweptRoleWakeID`), and the followed-topic wake the session, the subject and the interval (`followedWakeID`).
An agent wake's key is `legion.wake.agent.<session>.<dedupe key>`, with the dedupe key of the message to the session (`agentWakeID`).
The copy the send route stores, each repeat of its send under the same idempotency key, and the copy Dispatch queues for a send the route answered `404` all carry that dedupe key (`contracts.AgentSendEnvelope`).
So the send route and the durable of every listener that decides one message store one agent wake of it on each subject.
The send route keys its wake on the request envelope's dedupe key at each of its answers that reports one: a send the stream stored, a repeat, the `404`, the `403` for the delivery mode, the connected-only `409` and a publish that failed; a repeat reads no stored copy for its key, and `requestRecord.held` names only the copy a repeat is answered with.
The key is never the message's own stream message id (`bus.ForwardMsgID`): the wake subjects and the agent subjects are one stream, which would drop the wake as a duplicate of the message.
The event id of every report is made of its key (`keyedEventID`).

Every wake subject is under `notifications.legion.>`, a private stream subject, so no session may register an interest reaching one (`bus.ReachesPrivateStreamSubject`), and a project copy causes no delivery and no wake in a listener whose durable reads it, as the shared copy causes none.
A daemon that reads `notifications.legion.wake` alone, as every daemon does today, gets every wake.
The publish route refuses every wake subject to its callers (`bus.IsLegionWakeSubject`, "Listener API" above).

### Followed-topic wakes

A shared listener also publishes a `followed_topic` report for a gone session that follows the message's subject, on `notifications.legion.wake` and on the wake subject of the project the session's Legion agent registry entry names ("Wake subjects" above).
It finds both gone sessions whose interest rows still name this listener and sessions whose rows the reaper has stopped.
A session's own publishes and messages on private stream subjects raise no followed-topic wake.
Edge listeners raise none, and earlier listener releases do not report this wake.
The report names the session and topic, not a role.
The resumed session receives the original message through its own durable consumer.

Each publish waits up to 2 s for JetStream to store its copy.
JetStream stores at most one report per session and subject on each wake subject in each five-minute interval, even when several listeners publish it.
Each listener remembers the keys that JetStream confirms for that interval, so a burst on one subject needs no repeat publish.
The listener logs `legion wake report published` for a new report and `legion wake report was already stored` for a duplicate.
If any report is not stored on every wake subject it needs, the listener requests redelivery of the original message.
On the last delivery, or when there is no delivery count, it logs WARN `listener followed-topic wake not stored` for each failed report and settles the original message as usual.
