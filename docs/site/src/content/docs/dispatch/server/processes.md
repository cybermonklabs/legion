---
title: Running more than one process
---
## Running more than one process

Two `envoy-dispatch` processes serve one Postgres and one NATS, so a release rolls instead of taking Dispatch away from everyone while it deploys.
Processes can also split the work by role: `DISPATCH_ROLES` names a process's roles among `api`, `rooms` and `worker`, all three when it is unset, and [Roles](/legion/dispatch/running-dispatch/#roles) says what each role serves and runs.
A rolling update is supported, under two preconditions; the server checks the first itself.

**Every process is given the same `DISPATCH_SIGNING_KEY`.**
A session cookie, or the sign-in's state cookie, minted by one process is presented to whichever process the next request reaches, and every stored refresh token is [sealed under a key derived from the current key](/legion/dispatch/server/identity/).
Unset, each process mints a key of its own in its own data directory (`cmd/dispatch/startup_auth.go`, `auth.LoadOrCreateSigningKey`), which no other process holds.
The server refuses that through the registry of live server processes (`internal/dispatch/processes`, migration `0135`):
once a process has bound its port, and before it serves, it registers the fingerprint of each of its keys (none reveals its key), and it refuses to start, logging `msg="dispatch: register this server process"` at ERROR with an error that names the other process and the rotation steps, and exiting 1, when a live process's key set does not share its own both ways:
the other's current key among its keys, and its current key among the other's.
The refusal stands only beside a process that stays live:
refused, a process logs at WARN which live process refuses it and waits up to the [registry's admission limit](https://cybermonklabs.github.io/legion/dispatch/reference/limits/) for that process to stop heartbeating, trying again at each [heartbeat interval](https://cybermonklabs.github.io/legion/dispatch/reference/limits/), before it exits 1, serving nothing meanwhile (a SIGTERM or Ctrl-C during the wait is a clean stop:
the process logs `msg="dispatch: stopped while waiting for admission to the registry of live server processes"` at INFO and exits 0).
So a restart after a kill, whose dead process's row still counts as live, starts once that row lapses, while a live process, heartbeating at the [registry's heartbeat interval](https://cybermonklabs.github.io/legion/dispatch/reference/limits/), keeps refusing.
`DISPATCH_TEST_PROCESS_HEARTBEAT` replaces the [default heartbeat interval](https://cybermonklabs.github.io/legion/dispatch/reference/limits/) for an end-to-end test, the live window staying three beats of it, and a deployment never sets it.
A process with a minted key therefore refuses beside any live process, and a process refuses beside it;
processes that share one data directory share its key and start.
A pod rolled with a changed secret beside pods that hold only the old key refuses the same way, so the roll stalls on the new pod while the old ones keep serving.
Each step of a [rotation](/legion/dispatch/server/identity/) passes the check beside processes still on the step before.
A process whose heartbeat lapsed (frozen, or cut from the database, for longer than the live window) or whose row was pruned drops out of the registry while it runs, so a process started meanwhile is checked without it;
the first one checks its keys again before it counts as live once more, and beside a live process whose keys it does not share it logs `msg="dispatch: this server process no longer shares its signing keys with a live server process"` at ERROR, stops serving as a SIGTERM stops it (the listener closes at once, the requests in flight are answered, its row is deleted), and exits 1.

**Every release keeps the build before it working** (see [Two builds at once](#two-builds-at-once)):
a rolling update runs the old build and the new build against one database and one NATS at once, and the page and the `dispatch` command of either build reach either process.
A release is an exception to it only where this document says so, and each exception is named here or in the section that owns it.
Each crossing before this rule is named where it happened rather than counted here:
the migrations the [Dispatch store's rolling-release rules](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/README.md) mark as deployed with no server of the earlier release running, which a deployment still on a release before them crosses with Dispatch stopped;
the release that introduced the process registry (`server.started`, below), deployed with no process of the release before it serving beside it;
and the release that moves live updates to `/ws/live` and adds keyed writes (immediately below), which deploys with no server of the earlier release running because of its API.
An exception still to come rather than past is named under Stored documents in [Two builds at once](#two-builds-at-once): an upgrade of ygo that changes its update encoding, which no build can roll through because the build that cannot read the new encoding is already serving when it arrives.

**A build keeps the earlier build's requests answerable while both serve** (see [Two builds at once](#two-builds-at-once) for each surface).
A route either build serves answers a body either build sends: a member one build does not declare is ignored rather than refused, so a request still does what it asks for, and a member whose loss would change what a request does ships as a route of its own instead, but for the exceptions that [Two builds at once](#two-builds-at-once), Request bodies, names.
A route is added freely and removed only in the release after the one that stops calling it, and a page or command that reaches a build without a route it wants is answered `404 NOT_FOUND`, or `404 NO_ROUTE` under `/api/v2`, with `no route for <METHOD> <path>` (`writeNoRoute`, `internal/dispatch/routes/router.go`), on a connection the answer closes, which the page retries on either code and the `dispatch` command on `404 NOT_FOUND` alone, so that the next attempt, on a new connection, can reach the other build.
So the two surfaces a client crosses a roll on, the body it sends and the route it sends it to, are the earlier build's as much as this one's for the length of the roll.

**The release that moves live updates to `/ws/live` and adds keyed writes deploys with no server of the earlier release running**, because of its API rather than its schema.
An earlier server ignores the `Idempotency-Key` header and keeps no key, so while both serve one database a write can run twice:
one an earlier server ran whose answer was lost is run again by its retry on a new server, which holds no key for it, and a retry of one a new server ran runs again on an earlier one.
The page and the `dispatch` command both retry a write whose answer was lost, under its key, and ask nothing first.
Stop the earlier release, or scale it to zero, before this one serves:
a Kubernetes Deployment's `strategy: Recreate`, which `envoy-infra:gcp:Dispatch` uses at its default one replica;
a deployment running more than one replica, which rolls, is scaled to zero first, as for [migration `0117`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/migrations/0117_architecture_sources_per_repo.up.sql).
The compose auto-deployer stops the old container before it starts the new one.
Releases after this one roll again.
A rollback to an earlier release brings the same hazard back, the other way:
a tab still open, and every `dispatch` client, which sends a failed write again under its key and asks nothing first, retry a write whose answer was lost against the earlier server, which runs it again.
Fix forward instead; if you must roll back, stop this release first, knowing a write in flight at that moment may land twice.
A rollback to a build whose keyed layer passes a caller it cannot resolve on to the handler, rather than answering that caller itself, brings the double write back too, for every `dispatch` client that sends a failed write again with no `/healthz` read (`packages/envoy-client/README.md`), for as long as that build serves:
that build can run a keyed write with no key, so a write whose answer was lost, sent again under its key, can land twice.
Do not roll Dispatch back past `91be99d7ce57` (the first build with `/api/v2`, cybermonklabs/legion#4274, and the deployment's rollback floor): it includes `b1c42d1d7d`, whose keyed layer answers an unresolved caller itself (cybermonklabs/legion#4350), `dca0357eb`, the first build with the owner lock protocol, and `c9af8be14`, which takes the dependency lock on priority writes; builds from `dca0357eb` to before `c9af8be14` pass the protocol check but take no such dependency lock, so only the floor keeps them out; fix forward instead.
Once `0141_drop_broadcast_idempotency_keys` has applied, a rollback past this release also loses broadcasts:
the earlier build's broadcast send reads and writes the table `0141` drops, so every broadcast send fails while the rest of that build keeps working.
A tab opened before the deploy needs a reload:
`GET /api/v1/events` is gone, so it shows `Live updates unavailable`, and its broadcast body still carries `idempotency_key`, which this release refuses by name (`400 INVALID_JSON`, "idempotency_key is the Idempotency-Key header, not a body member"), so that tab sends no broadcast until it reloads.

**A rollout that adds a project to `DISPATCH_PARENT_STATUS_RULE_PROJECTS` leaves a window until the last process of the previous configuration stops.**
An older build, or any build that does not list the project, can still accept writes that break the rule there after the new process repairs its trees.
The next start repairs them, and with `DISPATCH_MIGRATE_STEP=on` so do the next `envoy-dispatch migrate` run and each new server whose roles include `worker` once it is ready ([The parent status repair](#parent-status-repair)).

**The release that stores a message for a stopped session (INFRA-626) rolls, so for the length of the update an earlier server and a new server both take a model or thinking switch.**
A switch is the live view's one-line `/model <value>` or `/effort <value>` message.
It must be a person's own Send or Aside, not one an agent wrote for them, on no issue and no broadcast's copy.
A new server sends that shape with `connected_only`, whatever the request says (`internal/dispatch/api/message_delivery.go`).
A stopped session refuses it and its attempt records `the session is stopped`:
stored for a stopped session, the line would change that session's model at an unknown later time.
Every other message whose body is such a line - an issue message, a mention, a broadcast copy, a BTW, a session's message, one an agent wrote for its person - reaches the session as a card and changes no model, so a new server queues it for a stopped session like any other message.
A tab opened before the deploy sends the switch without `connected_only`, and a new server holds it to a running session by that rule all the same, so that tab needs no reload for it.
An earlier server that takes the same switch, until the update ends or for good after a rollback, sends it as that release always did:
its registry read does not find a session the listener knows only by its record, so it fails that attempt `no live session`, and it sends the switch to a session whose registry entry still stands, for which the listener stores it if that session's process has gone, as it did before this release.
A tab opened after the deploy sends `connected_only`, which an earlier server ignores, as `decodeJSON` ignores every member a route does not declare (it logs the member and decodes the rest).
So that earlier server sends the switch as that release always did (above), and the page shows no refusal.
After a rollback every press is sent that way until the deployment moves forward again.
An earlier server's delivery sweep resumes an attempt without the flag, since that build does not read the column, so it can send a switch attempt a new server left pending the way the earlier release sends one (above).
For example, a new server killed mid-send leaves the attempt unsettled while an earlier server still serves, in a rolling update or a rollback.
The earlier server's sweep can send any such pending attempt once its claim lapses (`model.DeliveryClaimLapse`, and the sweep's one pass a minute in [`delivery_sweep.go`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/api/delivery_sweep.go)), unless a new server's sweep takes it first and sends it with the flag.

What the two processes share, and what each keeps to itself:

- One process whose roles include `worker` holds the outbox at a time: it relays the delivery intents, with NATS on or off, on the relay's own pool of 4 connections (`store.Pool.OpenRelay`), and with NATS on it also publishes the events outbox; a process without that role runs no outbox and opens no relay pool.
  Each such process's outbox reads and sends events only while it holds the publisher hold `dispatch-outbox` (`duty.Hold`, migration `20261101143201_duty_holds`), renewed every second on the outbox's own pool, and stands by while another holds it.
  With NATS on, `/healthz` says which (`outbox_publisher`); with NATS off it reads false in every process, the one that relays included.
  A holder that stops sends nothing more, records what NATS already answered, releases the rest of each batch in flight and then the hold, which wakes the standby at once.
  Before closing the database pool, a graceful stop waits for the outbox until the serving exit deadline (25 seconds after shutdown starts).
  If the outbox is still stopping when Dispatch gives up waiting, the warning includes that deadline.
  One that is killed is replaced once its hold lapses, six seconds after its last renewal;
  one whose NATS stays down for three seconds, or whose failed sends meet a connection that does not answer a probe, or whose expiry pass finds by a probe a connection that does not answer (a probe made two seconds after the last one that answered, or as the pass ends when the pass reports a failure or ran two seconds or longer), or whose handover of a kept copy, in a scan batch or the fallback pass, fails a read or its forward and finds by a probe a connection that does not answer, with no failed send needed for either, releases the hold too.
  One that finds its hold lost releases it as well, which stops its renewal and deletes the row only while the row still names it.
  One that is alive but whose renewal is not confirmed within four seconds of the last one that was stops publishing at that moment, and no standby may take the name while its row stands: until its release, right after the line that ends the turn, deletes the row, or until the row lapses two seconds later when that release cannot reach the database first;
  the line that ends the turn carries `stopped` and `stopped_by`, the moment it stopped bounded from below and from above rather than dated by the moment the line was written, and one value, the hold's deadline, whenever the turn ended there;
  the line that begins it (`took the publisher hold`) carries `started`, read before the process began publishing.
  A holder sends nothing once its hold's deadline has passed, a send already waiting for a connection included (`bus.Client.WindowUntil`), so one that freezes and resumes publishes nothing beside the new holder.

- Each owner's events (an issue's, a document's or a project's) keep their order per destination:
  an event goes to a session's subject, or to the owner's topic family, only after every earlier unpublished event of its owner bound there has reached it or had it refused for good (`published_destinations`, `refused_destinations`).
  A refusal is counted and logged at each scan that sends the destination: a batch that stops before the refused send's stand-in goes leaves the event to the next scan, which counts and logs the refusal again.
  The owner's topic family comes first beside that, because a session that follows the topic and is also sent the owner's events on its own subject takes both in stream order:
  no later event of the owner goes to any session's subject while an earlier one's topic send has neither reached the topic family nor been refused for good.
  So while an owner's topic family cannot be published, that owner's sends to session subjects wait too, until the retry that publishes the topic send, and a session that gets nothing from the owner may be waiting on the topic family rather than on its own subject.
  A failed send to a session's own subject holds back only that subject.
  A mention intent follows the same order, and the session's other copy waits for its outcome.

- A batch does not block the next.
  The holder runs up to four side by side, each reading only owners no other batch holds in flight, so an event waiting out the five-second wait for the stream's acknowledgement of a role forward holds back its own owner's later events and nothing else;
  every other owner's events are read, sent and recorded beside it.
  An owner is settled, recorded and given back as soon as its own sends are answered rather than at its batch's end, so its next events follow at once.
  The batches run one statement at a time on the [outbox pool's connections](https://cybermonklabs.github.io/legion/dispatch/reference/limits/), so the hold's renewal never waits behind them.

- Each event reaches each receiver once, delivered at least once.
  A holder that dies between NATS's acknowledgement and the write that records it leaves the batch to be sent again by the next holder:
  JetStream drops the repeat by its MsgId inside its 72-hour duplicate window, and a role's holder, to which the outbox forwards a role-routed event itself, drops a repeat forward by its dedupe key.
  Dispatch publishes nothing on `notifications.role.*`.

- A reader's events subscription on its live socket carries the other process's events.
  It is re-sourced from Postgres through a per-process relay on `listen dispatch_events` (migration `0107_events_notify`), so an event committed on either process reaches every open subscription with no reconnect.

- The two delivery durables keep their shape, and each delivers to one process at a time:
  the process that holds that durable's hold (`duty.Hold`, migration `20261101143201_duty_holds`, a row with an [intake lease](https://cybermonklabs.github.io/legion/dispatch/reference/limits/) on the database's clock, renewed at the [intake hold renewal interval](https://cybermonklabs.github.io/legion/dispatch/reference/limits/)).
  The other processes whose roles include `worker` stand by and try for the hold at the [durable bind interval](https://cybermonklabs.github.io/legion/dispatch/reference/limits/), and also when a hold their read found live is due to lapse (`heldDurable.run`).
  A process that stops hands back every message it was delivered and did not handle and releases the hold, so another process takes the durable over at once and is redelivered those messages within seconds;
  a process that dies is replaced within the [hold's lifetime](https://cybermonklabs.github.io/legion/dispatch/reference/limits/) and one [bind interval](https://cybermonklabs.github.io/legion/dispatch/reference/limits/).
  A Postgres stall can delay the take-over past that bound, since the take-over runs statements on Postgres (`delivery/held_durable.go`, `heldDurable.attempt`; `delivery/held_durable_takeover.go`, `heldDurable.takeOver`).
  A take-over moves the durable to a fresh deliver subject, which fences the old holder off:
  a subscription its client sends again after a reconnect gets nothing.
  It keeps the durable where `takeOver`, `takeOverStart` and `keptConfig` allow it (`delivery/held_durable_takeover.go`, `delivery/takeover_start.go`), and otherwise creates it again.
  A kept durable is updated to `keptConfig`'s config on that subject and keeps its acknowledgement state.
  Created again at its floor, a durable delivers again to the new holder every message it delivered past that floor, at most 4 stream sequences' worth where it is created again because it delivered no more than that past the floor;
  kept, it delivers again at most its own `MaxAckPending` of the messages it had not had acknowledged, 4 for the events durable (`delivery.intakeMaxAckPending`) and 64 for the jobs durable (`delivery.jobMaxAckPending`).
  A take-over that deletes the durable first records the start it creates it again at as the hold's token, and a holder that stops before that create lapses its hold with the start still recorded, so the next holder creates the durable there (`delivery/held_durable.go`, `intakeHoldToken`).
  A standby takes the hold only while its row still records the token the standby read just before the take (`duty.HoldOptions.CompareToken`): a start another process recorded between that read and the take is kept, and the standby reads it at its next try, rather than replacing it with the older token and creating the durable after the stream's last message, which would never deliver the messages from that start on.
  A row that is gone is taken whatever the standby read, since only a release deletes one, and a holder whose start the next must read lapses rather than releases.
  The take-over runs whole under that durable's own Postgres consumer lease, which the reconciliation of the build before holds takes too, so no two processes change one durable at once.
  A durable bound by a build before holds, which binds by lookup and holds nothing, is left to that build until it lets go (`delivery/held_durable.go`, `heldDurable`).
  Each take-over of the delivery intake's durable then marks the check states of every issue that holds an open pull request owed (`cievents.MarkOpenHeadsOwed`), since the holder before may have acknowledged a settlement it did not mark.
  The intake delivers meanwhile, so a marking that fails or waits holds up no event: it runs again until it commits, or the hold or the process ends and the next take-over marks.
  The settler re-reads each affected head from the listener's CI bucket in legacy serving and Dispatch's CI record in event serving.

- A delivery a process left behind is sent by another.
  No request of this build sends a delivery itself:
  every delivery writer commits its attempt row `pending` and claimed beside one `delivery_intents` row, in its own transaction — the four that post something with the post and its event, the two Retries with the attempt they claim and no event — and the outbox's relay sends that intent after the commit (`api/relay_intent.go`, migration `20261222210717_delivery_intents`).
  A broadcast's copies leave from the relay too, not from work behind the request.
  So an attempt a process left pending — killed between its claim and its settle, a direct message, a broadcast recipient's, a comment mention's or a Retry's alike — is relayed by whichever process takes the publisher hold next, within six seconds of the killed process's last renewal, under its own attempt number and idempotency key, so the session is handed it once.
  No mention, direct message, broadcast copy or Retry is sent while no process holds the publisher hold: the relay and its claim renewal run only beside a held hold, a standby takes the hold only while its NATS client reads connected (`outbox/lease.go`, `standby`), and a holder gives it up 3 seconds after its NATS client loses its connection (`natsLossGrace`), although the relay itself sends over the listener's HTTP API.
  So while every Dispatch process's NATS client is disconnected, a message's create and a Retry answer `pending`, nothing is lost, and the intents are sent once a process reconnects and takes the hold, inside each intent's bound (`model.DeliveryIntent.RetryDeadline`, below).
  An attempt that a build from before the delivery intents left with no intent of its own is adopted by that relay's intent pass once its claim lapses, which writes the intent it owes under the attempt's claim and sends it with the attempt's own idempotency key (`adoptOldBuildAttempts`, `internal/dispatch/outbox`), not by the delivery sweep.
  The delivery sweep (`api/delivery_sweep.go`, `settleOwedDeliveries`), which the [delivery resume](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/api/maintenance.go) runs under its own lease, `delivery-resume`, once a minute across the processes whose roles include `worker` (`api.RunDeliveryResume`), sends no delivery attempt:
  it settles `failed` the owed attempts whose mention is gone and those whose document is gone, and settles superseded the pending attempts that no sender holds and that a later attempt of their mention has already delivered the comment in the place of.
  An attempt it reads is one created between a claim lease and `DELIVERY_DUPLICATE_WINDOW_MS` (72 hours) ago, past which a resend is no longer recognised as a repeat;
  an older one is left for a person's Retry.
  A Define's side question that a process left unsent, which has no attempt and no intent, is the one thing the sweep still sends: it is sent once under the definition's key within its 60-second wait.
  The first delivery-sweep pass after that wait clears a question still owed with no answer ([Rewrite and Define](/legion/dispatch/server/rewrite-and-define/)).
  When the listener refuses a role-marked message or comment mention with `404 role_not_kept`, it kept nothing.
  The relay leaves the attempt pending and tries its intent again on the outbox's back-off while that attempt is less than an hour old (`roleHolderWait`, `intentShouldRetry`), and records it `failed` with the listener's reason past that hour.
  Later copies on the role's kept lane can reach the new holder first, and separate retries can also arrive out of order.

- A send waits out a listener take-over.
  While the active Envoy listener pod is replaced, its successor refuses connections, answers 502, 503 or 504, or does not hold the session yet.
  A send the listener answered "no live session" for is tried again by the relay, under the attempt it holds and the same idempotency key and renewing its claim before each try, while the next try still starts within 12 seconds of the relay's first try of that intent, and only then settles `failed` (`api/relay_intent.go`, `intentShouldRetry`, `listenerTakeoverWindow`).
  A transport failure — the listener unreachable (a connection refused, reset or timed out, a 408, a 429, a 5xx but the listener's own 500), a receipt timeout, a 503 coded `maybe_stored`, whose publish the stream never acknowledged, or an account token Dispatch could not present — is tried again the same way, but only while the next try starts inside the intent's bound (`model.DeliveryIntent.RetryDeadline`), inside the stream's 72-hour duplicate window.
  The bound is 24 hours from the intent's own commit for an intent the relay first tried within that day where that comes before its window bound (`model.IntentMaxRetryAge`), and 72 hours from the earlier of its commit and its attempt's creation for every other (`model.IntentSendWindow`).
  A message meant only for a session running now, by `connected_only` or as a model or thinking switch, keeps the 24 hours also when no relay tried it.
  Every other failure — no listener configured, a 403 the mode was refused with, a session that does not advertise it, a 409 for a stopped session, a 400 — settles at once.

- An intent still pending past its bound settles `failed` with no further send, whether or not the relay tried it before; later deliveries to the same addressee then go on (`loadDuePassIntents`, `settlePastBoundIntent`).
  It records its last failure verbatim; without one, a tried intent reports that it may already have been delivered, and an untried one reports that it was not sent.
  Where the post or its attempt holds a value that the server cannot decode, the intent and its attempt end with that error, after the last failure if there is one, and with no receipt event; an ERROR line names the intent (`endUnreadableIntent`).
  They end when the relay reaches them and no other sender holds the attempt, once 24 hours have passed since the intent's commit or the intent is past its bound.
  An intent whose event the outbox cannot decode, and so cannot publish, is not reached before that bound.
  Where the relay cannot decode something else that the delivery needs, such as the comment's event, the delivery ends at the same time, with its receipt and its last failure.
  Without a last failure, one that the relay first tried after those 24 hours ends with the decode error, and one that was already past its bound reports as above.
  Where only a later build sends the attempt, both stay pending for it.

- The request waits out none of the relay's tries:
  a message's create and a Retry wait at most a second on the server's clock for the relay to settle the attempt they opened, and answer it `pending` when it has not settled by then (`awaitRelayOutcome`, R5 of dispatch://INFRA-7343), while a comment's create and a broadcast's create wait for nothing and answer their attempts pending.
  A mention of a session that is really gone therefore reads `failed: no live session` about twelve seconds after the write, whenever its reader next reads it.
  A targeted message to such a session is queued instead at that moment:
  when neither the listener's registry nor its known-session store holds the session, the relay publishes the message on the session's own subject, `notifications.agent.<session>`, under the dedupe key the listener's send would have used, and records the attempt `queued` (`api/message_queue_publish.go`).
  The listener finds no record of the session, waits once for its agent wait (`ENVOY_UNPLACEABLE_RETRY_WINDOW`) and then reports the agent wake, or, for a stopped Legion agent whose project answers, hands the copy to the agent's daemon in place of the wake (the `queueForUnknownSession` comment), and the session reads the copy when it registers again under its id within the stream's 72 hours.
  When they settle, a process with no NATS (`DISPATCH_NATS_DISABLED=1` without test hooks), a failed publish, a role target, a send whose request set `connected_only`, and a model or thinking switch, which is sent `connected_only` whatever its request says, settle `failed`.
  A process killed with a relay in flight leaves its intent to the next holder of the publisher hold, which takes it over once the claim that process left lapses.
  If an earlier sender still holds the attempt, the relay schedules its next pass for that claim's lapse and sends nothing while the claim is live.
  A receipt timeout is a call the listener did not answer within 5 seconds of its start (`envoy.CallWindow`).
  A test process can end its listener calls at another moment with `DISPATCH_TEST_ENVOY_CALL_DEADLINE`, an RFC 3339 moment or `none` for no end, for a test that holds a call at its stand-in listener until a fact it waits on; a deployment never sets it.

- Times that one process writes and another compares come from the database's clock, never a host's:
  an issue's `claimed_at`, an ask's answer time (the answer route's and a carried approval's, the `created_at` of the `ask.answered` event beside it) and the "snooze must be in the future" check, as the delivery claims' lease, the route roster's age and the GitHub rate limits are.

- Route status and the agents list come from one stored listener answer.
  Every issue read judges its `route_status` against the `route_roster` row (migration `0159`), the listener's last live-session list, and `GET /api/v1/agents` lists that row's sessions, so both processes read a route the same way, list the same agents, and a `route_status` page read on either is cut from the same answer.
  A process that finds the row older than five seconds by the database's clock asks the listener once, however many of its reads wait, and stores the answer, unless the other process stored one from a later call;
  a listener that did not answer is stored too, so every process reads `unknown` and answers the agents list `503 ENVOY_UNAVAILABLE` for the next five seconds together (`api/issue_route_status.go`).
  A refresh of the answer between two page reads can still move issues across a page boundary, as any change does under offset paging.

- The subscriber routes read the listener's filtered queries alone.
  The `/api/v1` and `/api/v2` issue and document subscriber lists ask the listener `GET /v1/interests/?subject=` for each base subject of their owner, whose rows the listener narrows to the topics that deliver it, and `GET /v1/sessions?ids=` for the sessions those rows name, in groups of at most 200, never either whole list (`api/subscribers.go`).
  A list also holds each session that an open unsubscribe request of its owner names and those rows do not: it asks `GET /v1/sessions?ids=` for all of them together, and `GET /v1/registry/{session}` for each one that is not running (`api/unsubscribe_requests.go`).
  A removal reads `GET /v1/interests/{session}?subject=` for each base subject.
  An answer that names a session the read did not ask for, a listener's that ignores `ids=`, is refused with `503 ENVOY_UNAVAILABLE` and logged at Error (`envoy.Client.SessionsByID`).

- GitHub's rate limits hold every process.
  GitHub budgets the App and each installation, not a process, and may ban an integration that keeps sending requests while limited.
  The REST transport records limits in `github_rate_limits` (migration `0160`) and checks the shared hold before it sends a request.
  Scope `app` holds the calls the App JWT signs (installation lookups, token mints, the webhook delivery endpoints) and `installation:<id>` the calls under that installation's token, each for the wait GitHub gave, by the database's clock.
  GitHub budgets each installation's GraphQL points apart from its REST calls and from every other installation's points, so a GraphQL query's primary limit is held under `graphql:installation:<id>`, the installation whose token met it, and holds that installation's queries alone; a limit met with a token that names no installation is held under `graphql`, which holds every query; a GraphQL secondary limit is held under `installation:<id>`, as GitHub shares it with that installation's REST calls (`githubapp.Client.GraphQL`).
  For the same reason a REST call's primary limit under `installation:<id>` holds that installation's REST calls and not its GraphQL queries: each row keeps beside its end (`until`) the end that holds every transport (`shared_until`, migration `20261222194400`), and a query waits for that one alone.
  A secondary limit moves both ends by its own wait.
  A write by a release before that migration sets only `until`, and the migration's trigger then makes the whole hold hold every transport, since nothing says which limit it is.
  Where a REST call's primary limit holds past the hold of every transport, the row's cause, process and start are the REST hold's, and the hold of every transport, a secondary limit (the one limit that moves it on such a row), keeps its own start (`shared_started_at`, migration `20261223003600`), since a `github_rate` message names a hold by its scope and its start: the messages report such a secondary limit as a hold of its own, and the REST primary limit as a hold of each REST resource it stops (`core`, `search` and `code_search` of an installation, `core` of an App or a user), each named `<scope>/<resource>@<start>`.
  When a query with an installation token meets a secondary limit, Dispatch also records the limit under `graphql` and pauses every installation's GraphQL queries for the wait GitHub gave, as a precaution.
  A call under an active hold fails without asking GitHub, except for the rate reading's `ReadPastHold`, which is sent past a REST call's primary limit alone and held by the part of a hold that holds every transport.
  The GitHub proxy answers a held read as the [access log](/legion/dispatch/server/access-log/#handler-error-lines) page says, beside its other answers to GitHub's failures.
  When a rate limit or a permission refusal prevents intake from storing a merge or deploy run, intake saves the accepted envelope before acknowledging it.
  A delivery reconcile pass retries the saved pull request or run by ID, without searching for merges or listing deploy runs.
  The [webhook redelivery sweep](/legion/dispatch/server/webhook-redelivery/) stops.
  A database that cannot be read or written leaves each process to GitHub's own answers, with a log line.
  Installation tokens stay in each process:
  GitHub budgets the installation, not the token, and storing tokens would put live credentials in Postgres and its backups.
  A repository's installation is remembered for ten minutes, so every process finds an App moved to another installation within that.

- <a id="github-proxy-memory"></a>Each process keeps the GitHub proxy's memory to itself (`internal/dispatch/githubapi/cache.go`), so two processes can answer one read differently for a while.
  A process remembers up to `proxyAbsentRepositories` repositories with no installation, or a suspended one, each for `proxyAbsentWindow`, and answers each with the same `404` again without asking GitHub.
  It keeps a `200` answer from GitHub whose body fits in `proxyCacheBodyLimit` until it evicts it, or until a later answer of the same read replaces or removes it, unless that later answer is a `5xx`, a limit or no answer.
  A kept answer is served only while it was validated at most `proxyStaleIfError` ago and no newer check-run read marked it stale.

- Dispatch processes share two PostgreSQL advisory locks per GitHub App installation, one for bulk GraphQL reads and one for targeted reads.
  A query holds its lock for one request and any work to record the response's cooldown.
  Each process can hold up to four installations' connections in each lane.
  A query waits for a connection or lock for up to 20 seconds, or until its caller's earlier deadline.
  A full lane logs the waiting installation and any tracked holders, and increments `envoy_dispatch_github_graphql_pool_waits_total` for that lane.

- No leased background loop starts a pass beside another process's pass of the same loop, and the one overlap is a holder whose lease connection died: its pass can run on beside the new holder's, to its end or, in the three loops below, to its first write.
  Each pass takes a named session-level advisory lease for its length (`duty.Exclusive`), so a process whose attempt lands inside another's pass finds it held and logs a skip.
  The leased timer loops that the `store.LeasePoolSize` comment (`internal/dispatch/store/pool.go`) lists write each pass to `duty_passes` (migration `0115`), so a process whose tick lands between another's passes still finds the period served and logs a skip.
  A row per lease and period is what keeps two builds whose interval for one loop differs from each running on every tick after the other's pass: the processes at one period make one pass per period between them, whatever the processes at another period do.

- A lease or a hold keeps one holder, and it does not stop the late write of a holder that lost it, such as a pass whose lease connection died while its GitHub read ran on.
  Three loops would do harm with such a write: the merge window reconcile (`merge-window-reconcile`), the check states settler (`check-states:<KEY>`) and the Legion state intake (hold `delivery-intake-legion-state-events`).
  Each writes under a generation of its lease's name, a row of `duty_lease_generations` that a holder advances once it holds the lease and before its first write (`duty.ExclusiveFenced`, `duty.AdvanceGeneration`).
  Each of their writes, save a wake (`pg_notify`), the GitHub client's rate ledger and the intake's age-based read prune, reads that row `for share` in its own transaction (`duty.BeginFenced`); where the generation has moved past the holder's, the write writes nothing and the pass ends.
  An advance that timed out and landed late can move it under a holder that still owns its hold.
  Once a write of the Legion state intake is refused for that, the intake stops delivering at a later check, and its next take-over advances the generation again.
  A build older than migration `20261225072844` advances no generation and checks none, so while a roll from it runs, a late write of its processes, or of a process one of them took the lease from, still commits.
  The new holder's advance waits for an open write of the old one, and Postgres ends such a transaction once it is idle for ten seconds.
  Its row lock ends at most ten seconds after its last statement ends.
  A waiting advance then proceeds; one that already timed out must be tried again.
  Every other leased loop's late write is a claim, a compare-and-set or an idempotent write, except that a late GitHub readiness repair or sweep can clear a retry that a newer read set, which leaves that observation to the next sweep; no admission reads it.

- Leased woken loops take their lease with no period:
  a process that finds it held tries again until a pass of its own runs, since the other process's pass may have read before the change that woke this one.
  The [suggestion outcome sweep](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/api/suggestion_outcomes.go) takes no lease at all:
  each of its pages holds the `suggestion_outcome_cursor` row `for update`, which serialises two processes by itself.
  The settlement resumption is leased because a settlement reads the store under the document's lock whichever process runs it, so one process per minute arms every owed settlement.

- The BM25 counts fill (lease `search-items-fill`, `api.RunBM25CountsFill`) is leased and is no loop of a cadence: it is one pass over the search table's long texts, started once at boot in each process whose roles include `api`, since it pauses on the answers reads its own process serves, as the keyword fill does, and it takes its lease with no period because its record in `search_items_bm25_terms_fill` says when there is nothing left to do.
  A process that finds the lease held logs the skip and tries again every five minutes until that record reads done, so a holder killed mid-pass costs the fill one wait rather than lasting until something next boots.

- The search word counts' walk (lease `search-word-counts-fill`, `api.RunSearchWordCountsFill`) runs in each process whose roles include `worker`, on a lease caller of its own: it walks whenever a project is on the counts' not-filled list, looking every minute, and takes its lease with no period.
  The walk and the BM25 counts fill can run at the same time, in processes of different roles, and each takes the search items lock for one bounded batch.

- Held duties use a renewable hold, not a lease for each pass or delivery.
  Loops without a lease do work local to their process, run steps that are safe to repeat, or use another way to claim or serialize shared work, such as the search items worker's transaction lease (`duty.TryTransactionLease`), and the file text extractor's claim of its rows of `file_text` for a minute (`api.RunFileTextExtractor`, [Backfills](/legion/dispatch/server/backfills/#backfilling-the-file-text-of-uploaded-files)).
  [Background loops](/legion/dispatch/server/background-loops/) locates the loop classes and their code owners.
  Every caller of the [lease pool](https://cybermonklabs.github.io/legion/dispatch/reference/limits/) that the process's roles declare reserves a connection by name at boot, including callers that renew holds, and a process reserves no caller outside its roles.
  `store.LeaseCallers.Complete` refuses startup unless the reservations match the callers those roles declare.
  `store.LeasePoolSize` in `internal/dispatch/store/pool.go` declares the pool's default size in a process that runs all three roles, and its comment names each caller and why it holds a connection; `leaseCallersOf` in `cmd/dispatch/roles.go` gives the callers each set of roles declares.
  The [`reserveLeases` comment](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/cmd/dispatch/startup_leases.go) describes how those callers reserve their connections by name at boot.

- <a id="parent-status-repair"></a>The parent status repair runs before any process of a release serves, with projects in `DISPATCH_PARENT_STATUS_RULE_PROJECTS`.
  Dispatch refuses to start, and `envoy-dispatch migrate` refuses its run, if a listed key does not name an existing project.
  It is a release pass (`api.RunParentStatusRepairAtBoot`, `parentStatusReleasePass` in `cmd/dispatch/release_passes.go`): `envoy-dispatch migrate` runs it on every run, also where this build's receipt is recorded already, since what it finds was left by a process of an older build or of a build a rollback restored; with `DISPATCH_MIGRATE_STEP` off, the boot runs it after building the API dependencies.
  Either way it runs before granting fallback project owners, and a step-off process runs it before starting the events outbox or serving HTTP.
  It then records its end for the release build in `release_pass_receipts`, and a step-on process's `/readyz` names `pass parent-status-repair` until that receipt is recorded.
  A step-on process listens before it opens the database: its readiness gate serves only `/livez`, `/readyz` and `/metrics` until the receipt is recorded and the registry of live servers admits the process, and it starts the events outbox and its background loops only once both hold, some (the boot repairs, the decisions step, the search index build, the meaning vector partitions and index build, the display tree fill, the event store's ClickHouse migrations and the `server.started` announcer below) only after the gate opens.
  A step-on process whose roles include `worker` runs the repair again once its readiness gate has opened, as a one-shot boot repair under the lease `parent-status-repair-once-ready` (`bootRepairJobs` in `cmd/dispatch/boot_repairs.go`).
  A restart of a step-on process without `worker`, such as an `api` pod, repairs nothing.
  During a roll that adds a project, a process of the earlier list can still close a newly listed issue over an open one until it stops; the next start or migrate run repairs it.
  With the step off, the optional profiler, the NATS stream presence loop and receipt-stream checkpoint work can already be running during repair.
  Dispatch reopens each closed issue in a listed project with an open descendant, regardless of that descendant's project.
  Each reopen and its comment commit together, and it also reopens any closed ancestor in a listed project.
  The repair changes no links and leaves open issues, including held issues, alone.
  The repair itself takes no lease: the same issue owner locks as for an HTTP reopen prevent two processes reopening an issue twice; the boot repair's lease only keeps two step-on processes from running it at once.
  The repair logs its `reopened` and `failed` counts.
  A failed read or reopen ends the migrate run or the step-off boot with exit 1 and writes no new receipt: a failed migrate run stops the rollout (on Kubernetes, the migrate Job's failure stops the Deployment's update), and a failed step-off boot keeps that process from serving.
  Fix the failure and run it again.
  To restore serving with the rule disabled for the affected project, remove its key from the setting and run it again.
  If the open descendant should be closed or no longer belongs under the parent, close it or change its parent before retrying the repair.
  A stop during the repair exits a step-off boot cleanly; `envoy-dispatch migrate` sets no signal handler, so the signal ends it at once with its run unfinished, and the next run repairs again.
  A step-on process's repair after its gate opens logs a failed reopen and tries again on the boot repairs' backoff, without leaving the process unready.
  With no projects listed, the repair reads and writes nothing, records no receipt, and readiness does not wait for one.

- The delivery live hub and the event-stream relay run in each process whose roles include `api`, and the events outbox in each whose roles include `worker`, each on a `LISTEN` connection of its own (`api/delivery_live_hub.go`, `api/event_stream_relay.go`, `outbox/lease.go`), and the [document rooms' room sync](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/docs/room_sync.go), which runs in every role, shares the process's listener hub with the [woken loops](/legion/dispatch/server/background-loops/).
  Each process serves its own browser sockets - a process whose roles include `api` each page's `GET /ws/live` socket and every SSE stream, and one whose roles include `rooms` every live document - so each needs the notifications and the recomputed views for the sockets it serves, and sharing them would need a cache across the processes.
  The [Postgres listener connection limit](https://cybermonklabs.github.io/legion/dispatch/reference/limits/) bounds the connections one process can hold at once outside the shared pool in production (`store.ListenerConnections`): the ones of those three its roles open, the shared listener hub and the room sync's NOTIFY sender, the hub's and the relay's held only while something subscribes to them.

- A warning of a deploy run that counts as no deploy is logged once across the processes.
  Each reconcile pass judges the deploy runs on `main` of the last 28 days that completed at least five minutes before it, and a successful run holding none of `production_job_names`, or whose production job lists no step named `production_apply_step_name`, is named in the log;
  the process whose insert into `delivery_run_warnings` (migration `0161`) writes the run's row logs it, and every other process finds the row and stays quiet.
  A database that cannot record the row leaves the process to log it anyway.

- A test hook acts on every process (test processes only, so never in a real deployment).
  A browser suite against two processes holds its page's live socket (`GET /ws/live`, which carries its event feed, delivery views and conversation viewer) and its document on whichever process the page reached, and calls a hook on whichever its request reaches.
  So each process with the hooks on listens on `dispatch_test_hooks` on a connection of its own, holding on it a session-level advisory lock keyed by that connection's backend pid, which dies with the connection;
  a hook call notifies every process, each acts on itself and acknowledges, and the call answers once every process that held a lock when it was sent has acknowledged or died, or `504 TEST_HOOK_TIMEOUT` after ten seconds naming the lock keys that never answered (`api/test_hooks_fanout.go`).
  `quiesce` therefore answers only once no process has a document open.
  A published frame larger than one notification's 8000 bytes travels in several, sent in one transaction.
  That connection is one more per process outside the shared pool, under the test hooks alone.

- The registry of live server processes is shared.
  Each process stamps its `server_processes` row at the [registry heartbeat interval](https://cybermonklabs.github.io/legion/dispatch/reference/limits/), on a [registry pool](https://cybermonklabs.github.io/legion/dispatch/reference/limits/) of its own, and counts as live while that heartbeat is within the [live window](https://cybermonklabs.github.io/legion/dispatch/reference/limits/) of the database's `now()`;
  it deletes its row once its HTTP drain has ended, so a draining process counts as live until its last request is answered.
  A row a process left behind (killed, its node lost) counts as live for the [registry's live window](https://cybermonklabs.github.io/legion/dispatch/reference/limits/) after its last heartbeat, so a process refused beside it at boot waits up to the [registry's admission limit](https://cybermonklabs.github.io/legion/dispatch/reference/limits/) for it to lapse before it exits 1 (the signing key precondition, above);
  the prune loop deletes such a row 10 minutes after its last heartbeat, under the lease `server-processes`.
  A process whose heartbeat lapsed (frozen, cut from the database) or whose row was pruned checks its keys again, under the registry's lock, before it counts as live once more:
  it writes its row again, logging that it rejoined at WARN, when every live process shares its key set, and otherwise stops, after draining, and exits 1 (the signing key precondition, above).
  Operator subcommands never register.

- A sign-in started on one process completes on the other:
  its state travels in the browser's [signed `dispatch_oauth_state` cookie](/legion/dispatch/server/identity/), not in a process, given the same `DISPATCH_SERVER_URL` and `DISPATCH_SERVED_ORIGINS` on every process.

- `server.started` names the build every live process serves, once each time that build changes.
  A process that finds every live process serving one stamped, non-empty commit that is its own and that the latest row of `server_build_announcements` does not name inserts a row, with `tuple_kinds` the relation kinds its build writes as tuples of the node and tuple store (`refs.TupleKinds`, the kinds `graph_edges`' tuple arm renders), `emits` the event kinds its build publishes for the Legion daemon's step and plan writes (`model.RecordEventTypes`: `step.recorded` and `plan.recorded`), and `emits_fields` the fields its build adds to events that existed before it, each `<event type>:<field>` (`model.RecordEventFields`, empty for this build);
  a process whose heartbeat lapsed is no live process, so the fleet it reads can agree on another build's commit, and it inserts nothing for that commit, which it would otherwise name with its own build's kinds;
  any process whose bus is connected publishes each row not yet published, with the event id `dispatch-server-started-<commit>-<seq>`, `started_at` the database's time of the announcement, and `emits` and `emits_fields` the row's lists, each left out where the row holds none and written as `[]` where the row holds an empty one.
  The row is the record a reader holds a build to, since a bus message can expire: a build whose row lists no `emits`, one of an earlier release or a later build without the events such as a revert, publishes neither event, and one whose row lists no `emits_fields` adds no field, so a reader that copies step and plan records reads from the table which announced builds publish the events, and with which fields, and opens and closes each window at the build's `announced_at`.
  No record names the build that wrote it, and a build is announced only once every process serves it: a roll to a build without the events writes without them before its announcement, and such a roll stopped before every process serves it is never announced, so the writes its processes made have no event and no row shows them.
  Each process looks when a process joins or leaves the registry and when an announcement is inserted, and at the earliest heartbeat lapse of a live process, a read of the registry alone; after a pass that could not decide or announce (a failed read, a held lock, a bus that is down, a failed publish) it looks again 5 seconds later.
  An advisory lock keeps two from inserting or publishing at once.
  So a roll announces nothing until its last old process is gone, a restart of every process on one commit announces nothing, and a rollback to an earlier commit announces it again.
  A process whose NATS is down announces into the table and leaves the publish to one whose bus answers.
  A step-on process starts its announcer only once its readiness gate has opened, since an agreeing pass of it can make the delivery rank cutover, which alters `project_rank_orders`.
  Builds before this registry do not register:
  the first release that carries it announces as soon as its own processes agree, and a process of an earlier release that starts during that release still publishes its own start, so that release is deployed with no process of the earlier one serving beside it (production ran one pod with `Recreate` for it).

- A definite answer that the notification stream is missing stops the boot.
  Dispatch's publisher connects in the background with `bus.Connect` and runs no stream keeper.
  [`checkStreamAtStart`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/cmd/dispatch/stream_presence.go) bounds the wait for a connection and the stream read.
  If NATS confirms `ENVOY_NOTIFICATIONS` is missing, Dispatch logs the stream's name and exits `1` before binding a port.
  Provision the stream before starting Dispatch, normally by starting a shared listener on that bus.
  If NATS does not answer, refuses the credential, or cannot answer the stream read, Dispatch logs what happened and starts serving.
  Each NATS client retries its connection in the background.
  The webhook redelivery sweep opens its KV bucket on its first pass with NATS connected, and the agent conversation relay answers `503 STREAM_UNAVAILABLE` until it can connect.
  [`streamPresence.follow`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/cmd/dispatch/stream_presence.go) checks presence after connecting, after each connection change while connected, and on its recurring schedule while connected.
  The outbox retries unpublished events once the stream is available; Dispatch never repairs the stream itself.
  The shared listener owns the stream's byte limit.
  [`retiredSettings`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/cmd/dispatch/settings.go) defines the warning for retired stream configuration, whose value Dispatch ignores.
  [`settings_nats.go`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/cmd/dispatch/settings_nats.go) declares the redelivery bucket's replica configuration.
  A [sign-in issuer](/legion/dispatch/server/identity/) or [service-account issuer](/legion/dispatch/server/credentials-and-scopes/#bearer-credentials) that cannot be reached is discovered in the background.
  Until then only what needs it answers `503`.
  `/healthz` reports `nats`, `missing_streams`, `signin`, `service_tokens` and `outbox_nats`, and none of these fields fails the probe.
  `outbox_inbox` and `outbox_inbox_refused` do until the process's first confirmation: once the outbox's subscription is sent and until its first answer settles, `/healthz` answers `503` with `outbox_inbox` `pending` and `outbox_inbox_refused` `null`; while the server refuses the inbox, `/healthz` answers `503` with `outbox_inbox` `refused` and `outbox_inbox_refused` naming the refusal, and in both states the outbox sends nothing.
  Before that subscription is sent, as while NATS is down at start, `outbox_inbox` is `not_subscribed` and does not fail the probe.
  A process that does not run the `worker` role opens no connection for the outbox: `outbox_nats`, `outbox_inbox`, `outbox_inbox_refused` and `outbox_one_at_a_time` are `null` there, and none of them fails its probes.
  Once the server has confirmed the subscription, neither field fails the probe for the life of the process: a grant withdrawn later stops the outbox alone, and Dispatch writes [one line at `ERROR`](/legion/dispatch/running-dispatch/) that names the refusal.
  `missing_streams` is `[]` when the last accepted stream read found `ENVOY_NOTIFICATIONS`, `["ENVOY_NOTIFICATIONS"]` when it found no stream, and `null` when presence is unknown or NATS is disabled.
  The probe sends NATS no request.
  The metric `envoy_dispatch_nats_stream_missing{stream="ENVOY_NOTIFICATIONS"}` is `1` when missing and `0` when present, with no sample while presence is unknown and no metric family when NATS is disabled.

- Each build's dashboard assets are in the database.
  `envoy-dispatch migrate` publishes the release's web dist assets before the rollout, or, with `DISPATCH_MIGRATE_STEP` off, every process publishes its own at boot, before it listens (`internal/dispatch/dashboard`, migration `0136`); every process answers a local miss under `/assets/` from there (`staticHandler` and `serveRetainedAsset` in `internal/dispatch/routes/router.go`), so a page of one build served by one process is served its chunks by a process of another build.
  The published files include the `.br` and `.gz` copy the web build writes beside each JavaScript, CSS and SVG file of at least 1 KiB (`packages/dispatch/web/src/precompressed-assets.ts`).
  They include each chunk's source map too: every web build writes a hidden map of each chunk, the Web Workers' bundles among them, into `dist/source-maps`, outside `dist/assets` (no chunk names its map), and the publish stores each map under `source-maps/<file name>`, linked to the build as its assets are, so the prune deletes a map once no build it keeps links it, as it deletes an asset.
  A chunk that a later build leaves unchanged keeps the map stored first, and the publish logs no collision for the later build's map of it.
  No map is served from the dist: `/source-maps` and every path below it answer `404` to every caller (`sourceMapRoots` and `staticHandler` in `internal/dispatch/routes/router.go`), and a signed-in caller reads a map at `GET /api/v2/source-maps/{file}` (see the [HTTP API reference](https://cybermonklabs.github.io/legion/dispatch/reference/api/)).
  A publish fails where the database refuses the write, or where the build holds a file over 8 MiB, a map among them, which CI's `bun run check:asset-sizes` in `packages/dispatch` refuses first:
  `envoy-dispatch migrate` then exits 1, so the rollout does not start, and with the step off the process exits before it is ready, so a rolling update keeps the processes it would have replaced.
  A publish of a build already stored writes no bytes.
  The prune after each publish keeps every build a live server process serves and the 20 builds started most recently;
  a failed prune is logged and a step-off boot goes on, while `envoy-dispatch migrate` exits 1.
  The prune runs after the publish commits, so `migrate wait` and `/readyz` read the assets as published without waiting for it.

**Two processes share a live document session through Postgres.**
Durable convergence does not depend on it:
every admitted edit is appended under the document's advisory lock, Yjs updates commute, and the stored history is the union of them, so no admitted edit is lost whichever process took it.
The append rules below are subject to the refusals described by `gateAppend` in the [append gate](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/docs/append_gate.go).
Each process holds its own room for a document.
Postgres is the only channel between the rooms (`docs/room_sync.go`), so the message bus can be down and the rooms still sync:

- **Edits.**
  Every durable change notifies `dispatch_doc_head` (`{"r": artifact id, "v": head, "p": process id}`) and `dispatch_doc_changed` (the bare artifact id, which the earlier build reads) from inside the transaction that wrote it.
  Every other process that holds a room of the document reads the stored rows its room does not hold from `doc_updates` and applies them as one batch.
  The room stays open, and its browsers see the edit on the socket they already have.

- **Closes.**
  The stored-history catch-up closes and reloads a room only when its stored history is replaced:
  a rebuild, a prune, a delete of stored history, or a compaction that folds rows the room has not taken in yet.
  A compaction keeps the head row, so it closes only a room that is behind at that moment.
  A browser's append that such a fold lets through closes its room at once in the same way (below).
  The [document service](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/docs/service.go) describes the other room closes:
  an issue's close or reopen, a document's deletion or retirement (`documentRemoved`), a failed room's eviction (`failRoom`), and shutdown with an editor connected to the room.
  A browser disconnected by a room close reconnects and syncs a reloaded room only if its new connection passes [socket admission](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/docs/socket_admission.go).

- **Appends from a room that is behind.**
  Being behind does not by itself refuse a browser's edit: an admitted edit is stored at the head, and the room's cursor takes it in when the catch-up fills the gap.
  It is accepted too when a compaction folded the rows the room holds, because the fold keeps every item the edit builds on.
  The append that stored the edit then closes the room at once (`closeRoomOnReplacedHistory`), and its browsers reconnect to a room reloaded at the head.
  A write computed from the room's content (a settlement's repair, a live write's fork, a version's capture) still needs a room at the head (`ErrRoomBehindHead`).
  A settlement catches its room up under the document's lock and then continues.
  A version whose room is behind is rendered from the stored document (`storedTree`).

- **Cursors and presence.**
  Each process relays its rooms' awareness on `dispatch_doc_awareness` through its NOTIFY connection.
  It sends the changes of one room once per 50 ms at most, and each send carries every reader who moved within that window, at the state the room holds when it ends, so readers moving at the same moment all cross rather than the last of them:
  the relay reads each room's awareness itself (`watchRoomAwareness`) rather than taking ygo's outbound lane, which keeps one awareness blob per room.
  A room that loads for a reader, and a reader that joins a loaded room, ask the other processes for their readers' states, so a reader who opens second sees the first reader's cursor at once.
  A room forgets a client it hears nothing from for 30 seconds (`AwarenessExpiry`), so a cursor relayed from a process that stopped without a word goes away.
  A document socket may hold at most four awareness clients at once (`maxAwarenessClientsPerSocket`).
  A tab sends its own client first, and then echoes the room's other readers back on the same socket, so the other three places hold echoes:
  `@hocuspocus/provider` 2.15.3 sends every client that an awareness change touched, and applying the room's other readers makes such a change.
  The clients a frame names past the four are taken out of it before ygo applies it (`awareness_limit.go`), and a dropped echo tells the room nothing it does not hold already.
  So a tab claiming thousands of client ids neither fills a room's memory, nor shows the room's other readers thousands of cursors, nor becomes thousands of notifications.
  A socket's clients go when it does, and a client that leaves gives its entry back at once rather than two expiries later (`reclaimAwarenessSlots`), so a reader who joins after such a frame is taken in and relayed at once.
  A client's removal is relayed at the clock the relay recorded for that client, so the other processes take it rather than drop it as older than the state they hold.
  A socket whose message names neither a document nor a message type - a three-byte message as much as one that has said nothing by 512 bytes (`maxDocumentMessageHeader`) - is closed rather than read on:
  nothing this service reads looks like that.
  A room also holds about 31 MB of its clients' states (`MaxAwarenessBytesPerRoom`) and, as a last resort, `maxAwarenessClientsPerRoom` client entries - 4,000, the connections one process admits (`maxRoomConnections`, 1,000) each holding the four clients a socket may, which is the same bound another process's relayed clients passed before they crossed - so it stands above every client real readers can put in a room and refuses none of them, here or on another process.

- **Issue close and reopen.**
  Migration `20261101181500`'s trigger notifies `dispatch_issue_open_changed` when an issue's `closed_at` changes, whichever process or build wrote it.
  Each process reads the issue's current state and closes a room only if that changes its recorded issue state or a connection was admitted under the other state.
  Its browsers then reconnect read-only or read-write as the issue now allows.
  A repeated wake leaves a room and its correctly admitted connections open, including a room a settlement loaded after the close with no browser.
  The listener's reconnect applies the same rule to every loaded resident room and every room record held in the process, including sockets whose admission has not yet joined a loaded room.
  Admission holds the room's record before reading the issue, and issue reads are ordered by when they started, so a delayed read cannot replace a newer one.
  A socket registered before it joins is cancelled when its admission is revoked, even if the room's close fails.
  A room with no record still closes on a wake.
  A wake closes only the room that was loaded or loading when it began to apply the change, so a room that a browser loads later stays open.
  If a settlement of the document is running, the wake lets it finish before it closes the room.
  The close leaves the document's stored latest editor as it is: each stored edit named its own editor in its own transaction.
  A browser's append also reads the issue's state in its own transaction.
  The append is refused when its room took the edit more than 2 seconds (`closeMargin`) after the close committed.
  The issue-close test admits an edit that the room took before then, even when its append reaches the database after the close.
  Once stored, the document's next settlement saves it, whether or not the issue is closed.
  An append the issue refuses closes the room instance that took it, even if the issue reopened before the close ran.
  If that instance is already gone, the refusal changes nothing, and the issue's own wake ends the connections whose admission it revokes.
  For a known room instance, it pins that document before recording the refusal and closes only that instance, so an idle unload cannot swap in a replacement room before the close.
  Its earlier issue read cannot replace a newer read recorded by a waiting admission.
  A close through `PATCH` stamps `closed_at` again after it has written the blocks of the asks it withdraws, just before its events and its commit, so the 2 seconds count from about the commit.
  The issue-close test admits an edit typed while the close's transaction runs, however long the close takes to withdraw the issue's open asks.
  The `issue.closed` event takes `closed_at` from the row, so it carries the stored stamp, and so do the response and every later read.
  A close written before this change carries in its `issue.closed` the earlier stamp, from the start of the close's transaction.
  A close made through the earlier build stamps `closed_at` only at the start of its transaction, so for that close the 2 seconds count from that start.

- **Questions about a room.**
  A process asks the other members about a room on `dispatch_doc_query`, and each member answers on `dispatch_doc_answer`.
  For each question, the asker waits 500 ms at most.
  Then it continues without the members that did not answer, and logs a WARN that names them.
  An agent's write asks up to three questions, so it can wait up to 1.5 seconds in all:

  1. Before the write forks, every member that holds the room stores its updates, so the write sees what a person on another process typed.

  2. Before the commit, the lost-edit check has every member share its room's unstored updates and its connected people.
     `409 EDIT_LOST_TO_CONCURRENT_CHANGE` names the people connected on this process and on every member that answered.

  3. After the commit, every member that holds the room stores its updates again, and `lost_ops` is judged on the document at the stored head.

  A rebuild asks whether any member holds the room.
  It answers `409 DOCUMENT_LIVE` when this process holds one, or when a member that answered holds one.
  While a rebuild runs, its process refuses to load the document's room, so a browser that joins then must try again and cannot load the history that the rebuild replaces.

- **Reads.**
  A read compares the room with the stored head.
  When the room is behind, the read takes the stored document and does not wait for the catch-up, so no read returns text older than the store.

- **Ask authors and the edit queue.**
  The author of an ask block is stored (`doc_ask_block_authors`, migration `20261101181501`), so a settlement on any process names who wrote it.
  The cap of 32 queued conditional edits of one document counts the queue of this process and of every other member (`doc_conditional_edit_queue`, migration `20261101181502`).
  Each process first queues a document's conditional edits in memory and admits them one at a time, and the admitted edits take turns.
  On each process, at most three of a document's conditional edits hold a database connection at once:
  the edit being admitted holds one for its short admission transaction, the edit whose turn it is holds its write transaction, and an edit that has just left holds one to write this process's count, which it does after it hands the turn on (`releaseConditionalEdit`).
  An edit that waits for its admission, or for its turn, holds none.

- **Which process served a socket.**
  Every answer to a `/ws/doc/{room}` request carries `X-Dispatch-Process: <host name>`: the pod's name in production.
  That includes the `101` upgrade, the document service's own `404` and `503` answers, and every answer the api package writes before the upgrade: each refusal of a credential (`401`, `403`, `429`, `503`), the `404` of a room whose project the credential does not read, and the `400` answers to a room id or a query parameter that holds U+0000 or bytes that are not UTF-8.
  A check that opens sockets through a load balancer reads it to record which process each socket reached.
  A host name the process cannot read, or one that holds bytes a header cannot carry, sends no header.
  Before its readiness gate opens, a step-on process answers such a request with a `503` (`routes.RefuseWhileStarting`) that carries no such header.

The processes a question waits for are the members: the processes whose listener connection is named `dispatch-listener <process id>` in `pg_stat_activity`.
Each process makes its id when it starts.
A process that stops loses that connection, and with it its membership, so nothing has to be cleaned up.
A process of the earlier build has no such connection, so it is no member.
Room sync does not take its members from the registry of live server processes (above):
a member must be a process whose LISTEN connection is up now, since only such a process can hear a question and answer it.
The registry counts a process by its heartbeat, for the [registry's live window](https://cybermonklabs.github.io/legion/dispatch/reference/limits/) after the last one and through its listener's redials and its shutdown drain, so it would count processes that cannot hear, and each question would wait 500 ms on them.

While a process's listener connection redials, live sync to that process pauses.
The wait between attempts doubles from 1 second to 30 seconds, plus up to half again, so one wait can last 45 seconds (`pglisten.RedialBackoff`).
In that time its rooms do not catch up and do not receive the other processes' awareness, and it is not a member, so no question waits for it.
Reads stay fresh, because a read compares with the stored head.
Appends stay correct, because the append gate reads the head and the issue's state under the document's lock.
When the LISTEN stands again, the process catches up every room it holds and reads the issue state of each one again.

During the roll that releases this behaviour, processes of the earlier build behave as before:

- They still close a room that falls behind, and its browsers reconnect.

- They relay no awareness and apply none, so they show no other process's cursors.

- They do not listen on `dispatch_issue_open_changed`, so they do not act on a close or reopen made through this build.
  Their open rooms of the issue's documents keep the scope that their browsers connected with, unless the close or reopen writes the document.
  A close writes the resolved state of the issue's open asks into the blocks that show them, and a reopen writes them open again (`WriteIssueAskStates`).
  That write moves the document's head, so an earlier-build room of the document closes as a room that falls behind, and its browsers reconnect with the scope the issue now allows.

- They are not members, so no question waits for them.

Every change this build writes still notifies `dispatch_doc_changed`, which the earlier build reads, and an issue that the earlier build closes still closes this build's rooms through the trigger.

**Each process holds its own database connections.**
A process opens only the pools and listeners of its roles, at the default sizes or those its `DISPATCH_POOL_SIZE_*` settings give; [Roles](/legion/dispatch/running-dispatch/#roles) gives each pool's roles, default size and floor, and each role set's connections at the default sizes.
The [operating limits](https://cybermonklabs.github.io/legion/dispatch/reference/limits/) give the default pool sizes and the maximum connections of a process that runs all three roles.

Before scaling or rolling, size `max_connections` for every process that can hold connections at the same time.
Include surge pods, terminating pods, PostgreSQL's reserved slots and other database clients.
The [deployment component](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/infra/README.md#gcpdispatch) defines the rollout and shutdown controls.
Increase database capacity before starting processes whose combined connection demand would exceed it.

A test process given `DISPATCH_TEST_POOL_BUDGET`, which a real deployment's start refuses, opens no more connections than that budget, each pool scaled toward the smallest size that still serves its callers (`store.ScaledPoolSizes`), so that the processes a test suite starts fit a test server smaller than production's sizes need (`cmd/dispatch/connection_ceiling_test.go`).

**A connection is closed after its next response once it is 60 seconds old** (`maxConnAge`, `cmd/dispatch/conn_age.go`):
the server stamps each connection's accept time and answers the first request it reads at that age or later with `Connection: close`, whatever the request's headers, and only a request whose handler hijacks the connection before it writes, as a websocket upgrade does, keeps its connection (`TestMaxConnAgeClosesAnAgedConnectionAfterARejectedUpgrade`).
kube-proxy and the front door spread load per connection, not per request, so while callers reuse their keep-alive connections a process that has just rolled in gets little traffic;
a closed connection makes the client open a new one, which kube-proxy spreads across every ready process.
Shutdown needs none of this: once `Server.Shutdown` begins, Go's server already writes every response with `Connection: close` and closes the connection after it.
One race remains: a client can write a request onto an idle pooled connection at the instant the server closes it.
Clients retry an idempotent request on a new connection, but a proxied `POST` can come back as a `502`.

**The server keeps an idle client connection open for 650 seconds** (`idleTimeout`, `cmd/dispatch/startup_http.go`, which `newHTTPServer` in `cmd/dispatch/conn_age.go` sets as the server's `IdleTimeout`).
An internal Application Load Balancer keeps an idle connection to a backend for 600 seconds, a value Google fixes, and Google asks for a backend idle timeout above it ("Backend HTTP keepalive timeout" on Google's internal Application Load Balancer page).
A server that closes an idle connection first can close it at the instant the balancer sends a request on it, and that request fails with a `502`.
`TestTheServerKeepsAnIdleConnectionOpenPastTheLoadBalancersBackendKeepalive` fails when the timeout is 600 seconds or less.
`maxConnAge` does not change: it closes a connection that is 60 seconds old after its next response, and it never closes an idle one.

**A stopping process has 30 seconds from its SIGTERM** (`stopGrace`, `cmd/dispatch/shutdown.go`).
It closes its listener when the signal arrives, so it accepts no new connection after the signal, and it then answers the requests in flight and stops.
Under `envoy-infra`'s `gcp:Dispatch` the app pod also waits before the signal, and two inputs set that drain:

- `preStopSeconds`, 5 by default and at least 1, is the sleep of the `envoy-dispatch` container's `preStop` hook.
  The kubelet sends the signal only once the hook returns, so the process still answers while the pod's removal from its Service's endpoints reaches every node's proxy, the front door and any load balancer that sends to it.

- `terminationGracePeriodSeconds`, 35 by default, is the pod's grace period.
  The kubelet spends the wait and then the process's 30 seconds inside it, so the component refuses one under `preStopSeconds` plus 30, set or defaulted, naming `terminationGracePeriodSeconds`.

A load balancer that takes longer than 5 seconds to stop sending requests to a stopping pod needs a longer wait, and a grace period raised with it (`packages/envoy/infra/README.md`, "gcp:Dispatch").

### Two builds at once

A release rolls: while build N serves, build N+1 starts beside it on the same Postgres and NATS, and a page or a `dispatch` command of either build can reach a process of either build.
So for each surface the two builds share, this is what build N+1 may change while build N serves:

- **Request bodies.**
  A new member is additive and ignorable.
  A route decodes a body into the members it declares and ignores every other one (`api/server.go`, `decodeJSON`;
  the JSON upload, `jsonArtifactUpload`), and logs the ignored top-level names at debug with the route.
  Some refuse such a member instead, among them a [delegated token](/legion/dispatch/server/credentials-and-scopes/#delegated-tokens)'s write on a route that declares a delegated operation (`routeDecl.Delegation`), for a member outside that operation's text and placement fields, `403 DELEGATION_ONLY_TOKEN` (`delegationBodyRefusal` in `api/delegation_policy.go`);
  `POST /api/v1/projects/{key}/results`, which takes `commit`, `check`, `verdict` and `observed` alone, `400 RESULT_INPUT` (`validSpecCheckResultInput` in `api/spec_results.go`);
  and a test hook (below).
  So a member whose loss changes what a request does (a precondition, a guard, a member that makes the request do something else) ships as a new route unless one of the exceptions below applies:
  build N would otherwise ignore it and do the request without it.
  A task attestation naming a pull request uses `PUT /issues/{key}/pull-request-attestations/{generation}/{task}/{attester}/{place}/{owner}/{repo}/{number}` on either API version, so a build without that route refuses it instead of storing it under no pull request.
  The attested task's pull request and its `read_head` identify where a pass counts; a client that does not know the pull request uses the unnamed route.
  The attestation read keeps each source's pull request but can show a failure or a reviewer's read from another source whose attempt, then entry, is equal to or greater than the record's.
  Only a correction of that run withdraws its failure from other sources; a pass on a newer run does not.
  Once a writer uses the named route, do not roll Dispatch back to a build without it: that build cannot read named evidence or keep the runs that revoke earlier passes.

- An existing route may take such a member when the caller requests no other change and a server that ignores the member changes nothing.
  The caller must require an explicit acknowledgement of that member before reporting success, even when the requested change is a no-op.
  The blocker commands (`dispatch issue blocker add` and `dispatch issue blocker remove`) use this exception: their issue PATCH sends `needs_add` or `needs_remove` without other issue changes, and they require `needs_change` in the answer.
  An older exception rests on the recorded deploy order rather than on an acknowledgement: the `needs` of each task of a plan write (`api/plans.go`, `planTaskInput`), whose loss changes only what the steps read shows, never what Legion runs.
  The release that added it deploys Dispatch before the daemon, the route's one writer (`docs/rollbacks/sections/rolling-back-the-release-that-records-each-tasks-needs.md`, "Rolling back the release that records each task's needs").
  A second member rests on the same deploy order, Dispatch before the daemon: the `attesters` of each task of a plan write (`api/plans.go`, `planTaskInput`).
  A Dispatch of the release before drops it, so the plan reads its attesters as not recorded, `null`, which is not the `[]` of a task that needs no attestation, and a later write of the plan at the same version fills them (`workflowstore.PutPlan`).
  Block IDs (`block_id`, `task_block_id`, `attester_block_id`) rest on it too and gate the check (`docs/rollbacks/20261222161400_attestation_block_identity.md`): an older Dispatch keeps verdicts under the slug; a newer one fills only plan-task IDs and hides verdicts whose IDs differ from the plan's.
  The `end_commit` of a step write (`api/steps.go`, `stepWriteInput`) needs no such order: Dispatch takes it from a person's acceptance alone (`putIssueStepFrom`), and the release that added it also first took a person's step write, so no Dispatch that admits that writer drops the member.
  A member a route stops taking stays declared and is refused by name, so a page or command that still sends it is told rather than silently served without it:
  `primary` on the JSON upload, `idempotency_key` on a broadcast, whose key is the `Idempotency-Key` header.
  Two routes refuse every member they do not declare, by name, rather than ignore it, because a person's Rewrite that dropped what the body said would be applied with nothing to say so (`api/ask_rewrite_request.go`):
  `POST /asks/{id}/rewrites` takes no body, and refuses one that holds anything, naming `POST /asks/{id}/instructed-rewrites` where it holds `instructions`;
  `POST /asks/{id}/instructed-rewrites` takes `instructions` alone, and refuses any other member, and instructions of `null`.
  So a member either route takes later ships as a new route, whatever its loss would change.
  `POST /api/v1/issues/{key}/status-change` and `PATCH /api/v2/issues/{key}` accept and ignore `include_parent` so a request from an older client still applies its other fields.
  That member does not change any ancestor's status; a reopen can still reopen closed ancestors in listed projects under the parent status rule.
  A test hook (`/_test/…`, mounted only in a test process, never in a real deployment) refuses every member it does not declare (`decodeJSONTestHook`): no client of another build calls one.

- **Routes.**
  A route is added freely.
  Build N answers a route that only build N+1 serves with the JSON `404 NOT_FOUND` `no route for <METHOD> <path>`, or `404 NO_ROUTE` with the same message under `/api/v2` (`writeNoRoute`).
  A path under the server's roots (`serverRoots` in `internal/dispatch/routes/router.go`) asked with a method that no route there serves falls through to `/`, which is `staticHandler`, and is answered the same way.
  That answer closes its connection (`Connection: close`).
  The page (`web/src/api/client.ts`), on either code, and the `dispatch` command (`packages/envoy-client/src/dispatch-http.ts`), on `404 NOT_FOUND` alone (`isNoRoute` in each), send that request again, with the same body, after 1, 2 and 4 seconds, each wait jittered by a quarter:
  no handler ran, and the next attempt goes on a new connection, which kube-proxy and the front door spread across every ready process, so it can reach the other build.
  After the last attempt they say that the action is not offered yet because a release is in progress.
  The GitHub proxy, `/api/github/rest/`, is mounted for every method, so it answers every method but `GET` itself: once the caller passes sign-in and the restricted-member check, it answers `405 METHOD_NOT_ALLOWED` (`proxyREST`), which neither client retries as a no-route response.
  A route is removed only in the release after the one that stops calling it, so no page or command still serving calls a route that is gone.

- **A comment with no issue and no document.**
  No route of this build writes one, and this build holds no rule of who reads one, so it gives none of its text to any reader: every route whose `{id}` names a comment answers such a comment `403 THREAD_FORBIDDEN`, after the request's credential and scope checks and the early part of the route's caller gate, and before the late part of that gate, the sight gate, the project check, the delegated-write gate or the run check runs or its body, its `Idempotency-Key` or its handler is read (`refuseOwnerlessComment`, `api/ownerless_comment_guard.go`); a credential that did not resolve gets its 401 as for any other id, and the project check refuses a write of such a comment under a credential that names a project.
  The reads of the reference graph resolve nothing of it: not its node, its blocks, their texts or its id written short (`model.OwnerlessCommentSQL`, `ItemKind.andOwned`, `refs/item_blocks.go`).
  That build copies each message into such a comment under the message's own id at any moment, so no route's own handler reads a message's id: just around the handler, inside every layer that answers a missing id first, one read finds whether a comment or a message holds the id (`answerMessageIDAsMissing`).
  Where no comment holds it and a message does, the handler runs on a fresh id in the requested id's form that no row holds, and its answer is written under the requested id, so the caller gets exactly the answer of an id no row has, the answer a key stores and its replay included.
  Where the copy has committed by then, the answer is `403 THREAD_FORBIDDEN` naming no `Idempotency-Key`, which a client would take as its key's final answer, and the keyed layer keeps no answer under the request's key, so the same key sent again runs the request again.
  A write also rechecks ownership once its body has arrived and before the keyed layer claims a key or replays an answer, so a copy that committed while the caller held the body is refused and no key keeps an answer (`refuseOwnerlessCommentAfterDecoder`, `checkCommentAfterBody`).
  A route the `/api/v2` decoder reads rechecks after the decoder; any other route rechecks when its JSON reader has decoded the body or when the keyed layer has spooled or digested it.
  The recheck reads no body itself: the layer that reads the body answers its limit, `Expect: 100-continue` and a failed read.
  It reads the requested id, also on a write whose handler the read just around it runs for an id no row holds, so a copy that commits while the caller holds the body of a write the keyed layer does not take is refused too.
  The reads after the request's first run run independently of the client's close, within the keyed layer's bookkeeping deadline, so a client's half-close does not cancel one before the keyed layer runs the write.
  So a later build may write a post to one session as such a comment while this build serves beside it, or after a rollback to this build.

- **Recovery points of a later build.**
  A repeat under its key of a message write or a broadcast whose recovery point names a post that build wrote with no message side answers `503 RECOVERY_UNREADABLE`, with no `Idempotency-Replayed` and nothing written (`recoveredMessage`, `replayBroadcast`, `recoveryReplayAnswer`), so the caller asks again under that key until a process of that build answers it rather than send the post again under a new key.
  That build links a broadcast's copy through `comments.broadcast_id`, a column this build's schema lacks, so the broadcast's replay reads the catalog for the column before it names it.

- **Delivery rows of a later build.**
  The delivery senders leave to the later build each row it writes for a comment with no issue and no document, or for a message it carries into comments: the sweep, the adoption, the intent pass, its claim renewal, the comment and message relays and a post's delete send, settle, fail, claim and renew none of them, and none holds back a row of this build on its lane (`model.LaterReleaseIntentSQL`, `LaterReleaseCommentAttemptSQL`, `LaterReleaseMessageAttemptSQL`).
  Each relay reads that rule again in a statement of its own once it holds the attempt's lock, before it claims, settles or defers, so an attempt that a later build's intent comes to name after the relay's due read and before the relay's own read of the rule is neither claimed nor sent, and the relay leaves its own intent of that attempt untouched.
  An intent names an attempt only when post id, target and attempt number match; a message attempt takes its target from the message row.
  Another target's equal attempt number does not transfer ownership of a base delivery.
  The two Retry routes' own reads and writes, and an attempt's addressee's own reply, accept and error callbacks, keep their existing rules.
  The callbacks also keep the existing live-role-holder rule, and a pending attempt that names no session can take its addressee from either side's intent.
  The publisher adds no relay copy for such an intent.
  It sends no copy when the recipient it chooses is a session whose attempt of the post only the later build will send, holding none behind that attempt: the later build delivers the post when it relays the attempt, and no copy waits on it or is kept as a fallback copy (`selectEventDestinations`, `decidePostIntentCopy`, `model.LaterReleaseSendsAloneSQL`).
  A copy it already kept for a role, or handed to the role's holder, goes on as it was kept, also to that session.
  An attempt of a role that names no session decides only the copy for the holder this read resolves; copies for other sessions still go out.
  Where that role has no holder, its own route copy is not kept beside the later build's pending delivery.
  Leaving a copy to the later build records no historical delivery and supplies no mention dedupe key; actual sent and failed attempts keep their existing key rules.
  A failed role-holder read retries copies that need that identity instead of treating an unreadable role as unrelated or vacant.
  Independent owner-topic delivery and keeps for separately resolved unclaimed roles continue while that identity is unreadable, and unresolved session obligations keep later session deliveries in order.
  A mirrored message attempt that no comment intent names stays this build's to send or adopt, so its copies keep their actual-state rules.
  The outbox's pass over ended role copies records the end of such a comment's copy in `kept_delivery_expiries`, the row that build reads to settle the attempts the copy carried, with no owner lock and no settle of its own, and the prune keeps that row past its retention (`settleKeptDelivery`, `Outbox.pruneKeptDeliveryExpiries`, `model.LaterReleasePostSQL`).
  A send of that build can wait untried for more than a day, while a process of this build relays or after a rollback to it, and that build bounds its sends by the same rule.
  So an intent a relay did not try within a day of its commit stays in the relay's due read until `contracts.DeliveryDuplicateWindow` after the earlier of its commit and its attempt's creation, and past that bound it is failed with no send (`model.DeliveryIntent.WindowBound`, `RetryDeadline`).
  Audience database preparation finishes before the relay's final bound check and listener handoff.

- **Query values and opaque tokens** (a cursor, a `kind`, an enum value in a query): reader-first.
  The release that reads a new value or token shape ships before the release that sends or mints it.
  A reader that meets a value it does not know answers without it where it can:
  `GET /api/v1/references?kind=` answers no edges of a kind this build does not emit and lists that kind in `unknown_kinds`.
  One query key is an exception: `reference` on `GET /api/v2/projects/{key}/artifacts`.
  The `dispatch` command sends it before every process declares it (`listProjectDocuments`, `packages/envoy-client/src/dispatch-http.ts`).
  An older process refuses the read with `400 QUERY_KEY_UNKNOWN` and names the key in the answer's `key`.
  The command then reads `GET /api/v1/projects/{key}/artifacts?unlinked=true` instead, and matches the id, slug or file name itself.
  Only its lookup of deleted documents adds `include_deleted=true`.

- **History capability probes across builds.**
  Older processes reject query keys that their route does not declare with `400 QUERY_KEY_UNKNOWN` (`apicode.QueryKeyUnknown`, [API errors](/legion/dispatch/server/api-errors/)).
  The history support probe therefore keeps `before=probe` and sends `X-Dispatch-Agent-History-Probe: true` (`contracts.DispatchAgentHistoryProbeHeader`).
  A process that understands the header returns `200` with `supported:false` when no valid history reply arrives.
  An older process ignores that header and returns `409 AGENT_HISTORY_NO_ANSWER` in the same case.
  The page reads both answers as unavailable history (`web/src/features/agent-view/useAgentStream.ts`).
  Valid history pages keep their existing response.

- **Socket frames.**
  A new member is additive: the live socket (`GET /ws/live`) ignores a member a frame does not declare (`decodeSocketClientFrame`).
  A new frame type or view kind degrades on build N, which answers it `INVALID_FRAME`:
  the page then closes the socket and reconnects with the backoff of a lost socket (`packages/dispatch/web/src/api/live-socket.ts`), until it reaches a process that serves the frame.
  A subscribe frame's `resume` is the exception to the ignoring:
  it is the point the view restarts from, so a member the view's resume does not take is refused by name (`decodeLiveResume`) rather than dropped, which would restart the view somewhere else.

- **Response members.**
  A new member is optional to every reader: a page or command of build N+1 works when build N answers without it.
  A member is removed only once no page or command still serving reads it.
  Keyed array and bodiless answers retain their unnegotiated status, headers and exact body bytes in `request_keys`, so an older server that replays those columns verbatim still answers a bare array or an empty `204`.
  Recipient negotiation belongs to the server answering the request, not to the key's identity ([Keyed writes](/legion/dispatch/server/keyed-writes/)).

- **Stored documents.**

  - Reader-first, by the schema manifest (`internal/dispatch/pmdoc/schema/blocks.json`).
    Every node, mark, typed block, attribute and enum value carries `since`, the schema version from which a build reads it, and `creatable_since`, the version from which a build creates it;
    both are 1 where the manifest names neither.
    A new element is readable one release before it is creatable, unless the page admission below gates it: `legion-envoy-v29.1.0` first declares `requirement`, `plan_task` and `check`, at manifest version 3, and this build gives them `since` 3 and `creatable_since` 3 (Generations and holds, below).
    A server-side write (an agent's edit, a settlement, an import) is bound by this build's manifest alone, so one can still add such an element during a roll; a build of this manifest at an earlier version then answers `409 DOC_NEWER_CONTENT` for that document (the release before the manifest: Generations and holds, below).
    Every write path refuses an element this build reads but may not create yet (`pmdoc`, `refuseUncreatable`), unless the document already holds it, and the editor offers only the elements it may create.

  - This build reads and creates `check`'s `subject` and `program`, which manifest version 6 reads and version 7 creates.
    This build reads and creates `plan_task`'s `parent` (read from version 7, created from 8), `owner` (read from 8, created from 9) and `merges` (read from 11, created from 12).
    This build serves manifest version 22.

  - Task attributes.
    Block schema version 16 reads three optional `plan_task` values: `skills` and `docs`, each a list of strings, which it creates, and `size`, the task's estimate, a whole number of minutes from 1 to 10000.
    The plan document writes `size` as a base-10 integer (`size="90"`), the document holds the number, and each read that lists a block's attributes gives it as a JSON number.
    This build creates `size`: a write sets or changes a size only as the plain count, a base-10 integer (`size="90"`), and the document holds the count, which every rendering of this build writes as the plain integer.
    It refuses a unit (`90m`, `1h30m`, `2d`), a fraction, a sign, a space and an empty value in every size a write's text carries, one the write leaves unchanged included, so an upload of old text that still spells a size `90m` is refused; every read of the document writes the plain integer, so a write built on a read carries none.
    That is a change to what the renderer writes, so this build stands at renderer version 12 (`pmdoc.RendererVersion`): a text read renders again a version a build of 16 to 18 stored at renderer version 10 with `size="90m"`, and answers `size="90"`, which a write built on the read gives again.
    It refuses zero and more than 10000 only in a size the write sets or changes, so a count outside 1 to 10000 that a task already holds is kept where the write gives that count again, and may be removed.
    A build of 16 of the release before stored a size as its total minutes followed by `m` (`size="90m"`), any whole count from 0, and numbered versions keep that form, so a read of a stored document takes it as the count it spells, a count outside 1 to 10000 among them.
    A build before this raise writes sizes as that build does, so that it and `legion-envoy-v37.0.0`, serving one store during a roll or after a rollback, each read every size the other wrote: every API or markdown write may set, change or remove a size, in a new document and in one that holds sizes, in that build's grammar, whole hours, whole minutes or both (`45m`, `2h`, `1h30m`, any whole count from 0), or as the plain count (`90`), and it writes every size a document holds in the stored form (`90m`), which that build reads; every other spelling is refused, 400.
    The room of a build before this raise takes a browser's Yjs update of a size unchecked: a page built at `6cece6d2` or `legion-envoy-v37.0.0` sets and changes sizes until it reloads, and such a build stores each such size in that stored form too.
    This build's room refuses a page's update that sets or changes a size to a count outside 1 to 10000, and closes the page as it closes one whose update the schema refuses.
    It takes a count outside that range on a task that held it when the room loaded, where the update writes it again on that task, as a move does, until a write changes or removes that task's count.
    This build reads `size` from version 16 and creates it from version 19, so every write uses the plain integer.
    This build serves only once every Legion daemon that reads plans from this Dispatch runs a release that holds the daemon pull request's numeric attribute decode (cybermonklabs/legion#9125) or a later one: this build gives a stored `size="90m"` as the JSON number 90 on every read that lists a block's attributes, and an older daemon decodes the value as a string, so that number fails its plan read.
    An omitted `size` stays absent; an empty list records no extra skills or documents.
    Version 20 reads a task's optional `pull_request`, a string such as `acme/widgets#41`.
    Version 20 also reads `attests`, references to `plan_task` blocks in the same plan.
    Versions 20 to 22 preserve both attributes on an edit and refuse to introduce them; creation of `pull_request` is staged for version 23, and of `attests` for version 24, provisionally, until the daemon release that reads it.

  - Where a task works.
    Version 22 reads a task's optional `workspace`, where the task works: `issue`, its issue's working copy, which its steps share; `worktree`, a working copy of its own; or `pod`, a pod of its own.
    The manifest gives it no default: an omitted `workspace` stays absent, and means `issue`.
    Version 22 keeps a `workspace` a document holds on every edit, and refuses a write that introduces it into a document that holds none; creation is staged for version 24, provisionally: it moves to the writer raise that lands with the daemon release that places a task by it.
    No build creates it before every Legion daemon that reads plans from this Dispatch places a task by it: an older daemon reads no `workspace`, so it would put a task that asks for a working copy or a pod of its own in the copy it chooses itself.

  - The roll from 15 to 16.
    During the roll from 15 to 16, every document editor is read-only: while one process registers 16/16 and another 15/12, no page meets the fleet's bounds (Stored documents: the document socket, below), so every page of every document is read-only on every process until the last process of 15 stops, and writable again once every process runs 16.
    A later roll between builds of 16 adds no such freeze.
    After a rollback to 15, a page loaded at 16 stays read-only until it is reloaded, and a reload does not lift the refusal of a document that holds content 15 does not read (`409 DOC_NEWER_CONTENT`).

  - Elements creatable from version 19.
    A write on version 19 or later may add each of these five elements to a document that holds none.
    They are the typed block `plan_role`, read from version 13; `check`'s `ci_repo`, read from 14, and `branches`, read from 18; and `plan_task`'s `size`, read from 16, and `issue`, read from 17, one issue written as `dispatch://<KEY>`.
    A markdown write gives a task's `size` only as the count (`size="90"`), and the document holds the count (Task attributes, above).
    A build at version 18 reads all five.
    It refuses a write that first introduces `plan_role`, `ci_repo`, `branches` or `issue` into a document that does not already hold it, while it takes a write into a document that already holds it, and it sets a size as the release before does, its count followed by `m` (Task attributes, above).
    The first write that introduces one of those four needs a process at version 19 or later.
    Those processes refuse a write that spells a size with a unit (`90m`, `1h30m`), which a process of 18 takes.
    This build reads and creates `decision`, `reading` and `ask`'s `shaped`, which version 12 reads and version 15 creates.
    A build of version 12, 13 or 14 refuses a write that adds any of them to a document not already holding that element.
    It accepts a write that adds one where the document already holds that element, and states none of its typed facts; the drain of `refs_decisions_forms_owed` indexes such a version with this build's pass, which states them ([migration `20261126040100`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/migrations/20261126040100_refs_forms_decisions_relay_trigger.up.sql)).
    Manifest version 14, which adds `ci_repo`, moved the `creatable_since` of the other four from 14 to 15, and manifest version 15, which creates `decision`, `reading` and `ask`'s `shaped`, moved that of `plan_role` and `ci_repo` from 15 to 16.
    Version 16 creates `skills` and `docs` and moved `plan_role` and `ci_repo` from being creatable at 16 to 17, because that release writes neither.
    Version 17 adds `issue`, read from 17, and moved `plan_role` and `ci_repo` from 17 to 18, and version 18 adds `branches`, read from 18, and moved `issue`, `plan_role` and `ci_repo` from 18 to 19, because neither release writes any of them, so neither makes anything creatable.

  - The migrations, the rollback and the roll.
    Migration `20261212000635` moved `size` from being creatable at 16 to 19, because no build before this raise writes it in the integer form: such a build writes a size as the release before does, its count followed by `m` (Task attributes, above).
    [Migration `20261220103500`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/migrations/20261220103500_graph_supertags_version_19.up.sql) moves every block type from 18 to 19, when all five become creatable.
    A rollback is the image alone: the nodes, their tuples and the migration record stay, a build of 18 reads every document this build writes, since it reads all five, refuses again a write that first introduces `plan_role`, `ci_repo`, `branches` or `issue`, and writes a size as the release before does.
    This build serves only once production serves `legion-envoy-v40.3.0` or a later release, so a rollback reaches a build of 18 that writes and reads sizes as F0 does: `legion-envoy-v37.0.0` reads a size only in its hours-and-minutes grammar, which the plain count this build writes (`size="90"`) does not match, so a task this build sized would fail its read there.
    The roll from 18 to 19 makes no page read-only: a process of 19 registers 19/18, a process of 18 registers 18/16, and each page's R is at most every live process's V and at most the highest R among them, and each page's V at least every live process's R (Stored documents: the document socket, below).
    The roll from 19 to 20 leaves the creation version at 18.
    Both builds can edit existing documents that do not carry `pull_request` or `attests`.
    [Migration `20261222142100`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/migrations/20261222142100_graph_supertags_plan_task_workspace.up.sql) follows the raises to 20 (`20261222135642`) and 21 (`20261222135742`): it adds `plan_task`'s `workspace`, read from 22, moves every block type from 21 to 22, and moves the creation those raises staged at 22: `pull_request` to 23, and `attests`, `workspace` and the issue-tree form of `needs` to 24.
    The three at 24 are provisional: each moves to the writer raise that lands with the daemon release that reads it, and a later unrelated raise moves each still-staged element's creation to its own version plus one.
    The way back is the migration's down file, which leaves the schema a reader reads as `20261222135742` left it, appending tuples and deleting no node or tuple, run with a delete of version `20261222142100` from `schema_migrations` in one transaction.
    A rollback of the image alone also serves: a build of 19, 20 or 21 installs the store's schema at its own version, without what it does not read, reads and writes every document that holds none of that, and answers `409 DOC_NEWER_CONTENT` for a document that holds it; no build before 23 creates `pull_request`, and none before 24 creates `attests`, `workspace` or an issue-tree need, outside a test process, so no document a deployment serves holds one before then.
    The roll from 21 to 22 makes no page read-only: a process of 22 registers 22/18, since it creates no element that 21 does not, and a process of 21 registers 21/18.

  - An element stays readable while stored documents may hold it: no release removes a readable element from the manifest.
    A build that still meets an element it does not know answers `409 DOC_NEWER_CONTENT` for that document, and its document socket closes with `4425` (`contracts.DocumentNewerContentCloseCode`; `DocNewerContent` in the [API error codes](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/api/apicode/codes.go)).
    No route repairs, replaces or rebuilds such a document, since each of those would delete the element;
    settlement writes no version of it and leaves an approval to carry over to a build that reads it; and the excerpt reconciliation leaves its mentions owed.

- **Stored documents: renderings.**
  A renderer change (the markdown a tree renders as) and a reference-grammar change (what a body's references parse as) are reader-first too:
  a build whose renderer writes an unchanged document differently writes no new version of it, and a rewrite of a body keeps the reference edges to node kinds this build does not know.
  The writer preserves a carriage return as `&#13;` in a text node outside code, in a link or image title and in an image alt.
  It doubles a literal backslash right before a character it writes as a reference, in text, in a link or image destination and in a footnote label.
  Paragraph and heading bodies in `dispatch-exchange-v1` use the same spelling.
  A current-text read serves a stored rendering only when its renderer version is this build's (`pmdoc.RendererVersion`); otherwise it answers this build's rendering of the room.
  The room may already cache that rendering.
  Numbered historical versions retain their stored bytes.

  `ParseForWrite` and `ParseInline` normalize CR LF and lone carriage returns with `pmdoc.LineFeeds` before decoding character references.
  A carriage return decoded from a reference stays in the text.
  An exchange's code and front matter bodies keep their bytes, carriage returns included.

- **Stored documents: the document socket.**
  A page's document socket is writable by the whole fleet's numbers (`internal/dispatch/docs/socket_admission.go`, `authorize`):
  each process registers V, the schema version it reads, and R, the highest `since` among the elements it may create, in `server_processes` (migration `20261101030537_server_processes_schema`).
  A page presents its own V and R as `schema_version` and `schema_creatable`, and is writable on an open issue when its R is at most every live process's V and at most the highest R among the live processes, and its V is at least every live process's R and the highest `since` among the elements the document holds; otherwise it is read-only.
  The bound on the highest R makes a page of a newer build read-only after a rollback: no live process creates what that page creates.
  A page that sends no `schema_creatable` predates the manifest, so its R is 1, and a process of a build that predates the fleet columns counts as reading version 0, which no page's R is at or under.
  At each interval of the [registry's live window](https://cybermonklabs.github.io/legion/dispatch/reference/limits/) each process checks its open document sockets again and closes each writable one the fleet no longer admits with `4412` (reason `DOC_ADMISSION_REVOKED`; `DOCUMENT_ADMISSION_REVOKED_CLOSE_CODE` and `DOCUMENT_ADMISSION_REVOKED_CLOSE_REASON` in `packages/contracts`);
  the close frame goes out once the frame the server has in flight on that socket is out, which it waits at most a second for, so a peer too slow to take it in that second gets no close frame at all and reads the end as `1006`;
  from the revoke on, that frame's remaining payload and the close frame are all the socket carries, and the room takes no message the page completes after it, whenever that message began: the revoke holds back the socket's connection in both directions before it returns, so no room update made after it reaches the page and no edit whose last byte the page sends after it reaches the room, however late the process gets to the close (`internal/dispatch/docs/socket_end.go`);
  the provider reconnects on either `4412` or `1006`, the new socket is admitted again, and the reconnect's sync restores what was in flight and every update made since, so the one-second wait bounds only which close code a page reads.
  The same close ends a document socket whose upgrade's [IAP assertion has expired](/legion/dispatch/server/identity/), with the same reconnect.
  A schema switch, which closes with `4409`, and the end of a caller who no longer resolves, which sends no close frame, and whose reconnect is judged afresh, hold the socket back in the same way.
  If the socket's read filter (`internal/dispatch/docs/awareness_limit.go`) read a message's first frame before an end that sends a close frame, but ygo requests that message's last byte after the end, the filter abandons the message and discards everything the page sends, its close reply included.
  This can happen even before the filter hands any payload to ygo; the socket then waits for ygo's five-second closing handshake, unless EOF, a transport error or server shutdown ends the read first.
  A whole message first read after the end is instead refused while the close reply remains readable.

- **Stored documents: ygo's encoding.**
  A change of ygo's own update encoding is the one stored-document change no build can answer and no test here proves: a build that meets history written with an encoding it does not know cannot decode it, and the build that cannot is already serving when the new encoding arrives, so the reader-first rule above has nothing to act on.
  An upgrade of that dependency that changes the encoding is therefore a release deployed with no server of the earlier release running, like the migrations that took that exception, rather than a roll.
  What this build does answer is an element it does not know (`DOC_NEWER_CONTENT`, above) and the encodings two deployed builds already speak, which the two-build documents test drives; neither is the upgrade.
  This is the one statement of that rule; the other documents point here for it.

- **Stored versions.**
  A version row holds its whole text, or a delta (`artifact_version_forms.text_form` 2) against the version after it, and every reader of version text goes through one accessor (`internal/dispatch/versions`).
  The version form's metadata (the delta, the text's length and SHA-256, and the schema version) is stored in `artifact_version_forms`, keyed by the version row, with no foreign key (migration `20261222010748_artifact_versions_text_form`).
  This release reads both forms and writes whole rows only, as every build before it does.
  Every process of this release records that it reads delta rows in a registration table of its own, `server_process_version_forms`, keyed by its instance, with no foreign key: `version_forms = 2` (`processes.VersionForms`, migration `20261222010750_server_processes_version_forms`), written in the statement that writes its `server_processes` row and deleted with that row; a process of an earlier build writes no row there.
  Neither migration takes a lock on `artifact_versions` or `server_processes`: each creates a table of its own and alters no existing one, and a foreign key to either table would take `SHARE ROW EXCLUSIVE` on it, which waits behind the previous release's readers.
  Once any build has written a delta row, the lowest build a rollback can go to is the first release that carries migration `20261222010750_server_processes_version_forms`: a build before it reads a delta row as a file version, since a row with no `markdown` is a file version to it (`internal/dispatch/files/backfill.go`, `nextVersion`).
  The two-build test reads every version the previous release wrote back through this release as the previous release answered it, and each build reads every version the other writes (`twobuild_versions_test.go`).

- **NATS.**
  Dispatch does not create, reconcile or keep `ENVOY_NOTIFICATIONS` across a roll.
  Shared listeners alone own the stream and its configuration generation (`dispatch.stream-generation`, `streamConfigGeneration` in `internal/bus/stream.go`).
  An earlier Dispatch build that still owns the stream may reconcile it until that process stops.
  Delivery durables still carry `dispatch.consumer-generation`, and a durable configuration change takes a new generation (`consumerConfigGeneration` in `internal/dispatch/delivery/intake.go`).
  An intake that finds a higher generation uses the deployed configuration when taking over its durable, so build N does not revert what build N+1 set (`takeOverConfig` and `keptConfig` in [`delivery/takeover_start.go`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/delivery/takeover_start.go)).
  The take-over keeps and updates the existing consumer where allowed and recreates it otherwise ([`delivery/held_durable_takeover.go`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/delivery/held_durable_takeover.go)).
  When the NATS grant refuses the create of the delivery durable `delivery-events` with this build's several filter subjects, the take-over creates it with generation 2's single filter `notifications.github.>` at the same start, logs one WARN per refused try naming the refused subject, and tries this build's configuration again after 15 minutes and at each start (`deliveryFallbackConfig` in `intake.go`, `heldDurable.fallback`).
  The NATS client's error handler also logs one ERROR line naming the denied subject for each refused try.
  Each client chooses its transport from the deployed stream's subjects as it last read them, checking again before a non-role topic would take core NATS (`bus.Client.UsesCoreTransport`, `PublishTakesJetStream`).
  A topic that an older build does not store itself but a newer listener added to the stream is published through JetStream with its message id once the older transport has read subjects that capture it.
  Without a successful reread, the transport may keep core NATS on its held subjects: inside the reread gap, during a young in-flight read, with no connection or stream-read permission, or when the read fails or the caller's context ends first (`rereadForTransport` in [`internal/bus/publish_transport.go`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/bus/publish_transport.go)).
  The stream stores a core publish of a topic it captures too, but without a message id or acknowledgement.
  A topic the client stores itself is never sent over core NATS.
  If a successful fresh read of the deployed stream's subjects confirms that it does not capture the topic, the publish sends nothing and fails with `bus.ErrSubjectNotDeployed`, so a queued message to a session no listener holds settles failed and the build announcer leaves its announcement unpublished for the next pass.
  If no fresh subjects answer is available, the publisher attempts JetStream instead (`undeployedOnFreshRead` in [`internal/bus/nats.go`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/bus/nats.go) and `publishAckOn` in [`internal/bus/publish_transport.go`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/bus/publish_transport.go)).
  Retiring a subject remains an operator step once no deployed build needs it (`streamReconciliation`).
  Each delivery durable has one intake holder at a time, the process that holds its `duty.Hold` (above).

- **Messages.**
  Envelope and payload members are additive:
  the members of the Dispatch events the outbox publishes (`internal/dispatch/outbox/publisher.go`, `envelope`), of `server.started` (`internal/dispatch/startup`), of the GitHub envelopes the delivery intakes read (`internal/contracts/normalize.go`) and of the checks settlement they route beside them (`internal/cistore/loop.go`, `settlementEnvelope`).
  Every consumer ignores a member it does not know.
  The listener decodes an envelope into the members it declares and hands the payload on unread (`cmd/listener/delivery.go`, `listenerDeliveryHandler`).
  The session plugins parse the envelope and the Dispatch event with schemas that drop or carry through every other member (`packages/envoy-client/src/delivery.ts`, `renderInbound`;
  `DispatchEventSchema` in `packages/contracts/src/dispatch-api.ts`).
  The Legion daemon decodes each envelope and payload into the members it declares (`packages/daemon/internal/intake/decode.go`, `decodeMessage`).
  The intakes decode an envelope into the members it declares, read a payload's string members and skip every other member (`internal/dispatch/delivery/intake.go`, `flatPayload`; `jobs.go`, `receive`).
  A consumer ignores an event type or `kind` it does not know, and acks it:
  the daemon decodes it to no fact and acks it (`decodeDispatchEvent`, `decodeProjectUpdate`, `decodeGitHubFact`;
  `consume.go`, `consumeMessage`), and the intakes ack it with no write and no GitHub call (`route`, `receive`).
  The session plugins refuse no type either: they show an event of a type they do not know with its type and payload as they came (`dispatchPayload`).
  So a member whose loss changes what a message means ships as a new type or kind, never as a new member:
  a consumer that does not know the member would act on the message without it.
  A member or a kind is removed only after no running build reads it.
  A new envelope `source`, `urgency` or `expects_reply` value is reader-first:
  the listener drops an envelope that holds a value it does not know and delivers it to no session (`listenerwire/envelope_generated.go`, `Envelope.Validate`).

- **Settings.**
  A loop interval may change: a periodic loop records its passes per lease and period (`duty_passes`, the row `<lease>/<period_ns>`;
  `duty/exclusive.go`), so two builds with different intervals for one loop each run it once per their own period, and two builds at one interval share it as one build does.
  The embedder is coordinated by the code:
  one identity is active at a time (`embedder_active`, migration `20261101030538_embedder_active`), it stays active while a live process carries it, and only the processes configured with it [embed, drop or reserve tokens](/legion/dispatch/server/search/), so two builds with different embedders do not drop each other's vectors.
  So is the file store: while a live process has no bucket (`file_store` false or unset), an upload keeps its bytes in its row as well as in the bucket, and `backfill-files` refuses;
  [turning the store off](/legion/dispatch/server/moving-uploaded-files/) takes `backfill-files --restore` before the release that unsets it.
  Both decisions read only the live rows of `server_processes` (`internal/dispatch/processes`, `Live`).
  A build that writes a row but predates the fleet columns (migration `20261101030537_server_processes_schema`) registers no embedder identity and no `file_store`, so it counts as carrying no identity and as having no bucket.
  A build that writes no `server_processes` row at all (every release before migration `0135_server_processes`, such as `legion-envoy-v19.0.0`, which stops at migration `0134`) is invisible to both decisions:
  while it serves, every process that has a row can have a bucket, so an upload keeps no bytes in its row and `backfill-files` does not refuse, and a process of that build with no bucket then answers `503 FILE_STORE_UNAVAILABLE` for an upload whose bytes are only in the bucket.
  Every build before this rule drops the vectors of every identity but its own, whatever the active one is.
  So turn on the file store, or change the embedder, no sooner than the release after the first one that carries the rule, and only after every process of the earlier release is gone.

- **SQL.**
  [Expand and then contract across two releases](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/README.md).

- **The keyword table's narrowed issue versions.**
  Each process registers how it reads the keyword table's issue versions in `server_process_keyword_spec_vectors`, keyed by its instance (migration `20261202072449_search_text_versions_spec`): this build registers 1 (`processes.KeywordSpecVectors`) and reads a version that stores its spec's vector once whole, through `store.TextVersions`.
  A process with no registration row, or a row at 0, counts as an earlier build that reads the stored vector as the version's whole one, which ranks its spec words at 0 and misses its phrases.
  So while a process registered at 0 has heartbeated within `store.OwnerLockLegacyWindow` (`processes.EarlierKeywordSpecVectors`), the keyword fill's pass narrows no version, and no process of this build narrows again until none has.
  Before a rollback to a build before this release, first start a process of the target build, whose registration at 0 holds the narrowing pass, or stop every process.
  Then run `envoy-dispatch keyword-versions-restore`, which writes every narrowed version whole again and deletes every mark, and roll back only once it reports none left: exit 0 and `failed=0`.
  A batch writes nothing while a live process of this build serves with no earlier-build process in the fleet, since its pass would narrow the restored rows again.
  The [spec-vector migration header](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/migrations/20261202072449_search_text_versions_spec.up.sql) owns the full rollback procedure.
  A fill of a build before this release that finds the event log reset empties the keyword table and its cursor row and fills them again, and leaves the marks, which it knows nothing of; the cursor row it writes takes a new token (`search_text_versions_fill.token`), and a mark counts only while it carries the cursor row's token, so this build reads each row under such a mark whole as it stands, and deletes those marks at its pass's next hold and in the restore.

- **An event's static recipients.**
  This build records each event's static recipients at its commit, as rows of `event_recipients`, and marks the event (`event_recipients_written`, migration `20261223090100_event_recipients`); its outbox chooses that event's static destinations from its at-commit rows, without using the current route or claim.
  The build before this one ignores the mark and the rows: its outbox, while it holds the publisher hold, routes every event by its lookups when it publishes it, this build's events among them, whose rows stay as their write recorded them.
  This build routes an event of the build before, which has no mark, by those lookups, and records each recipient that a copy reached as a row, except a session whose id is longer than 1,905 bytes, not written at the commit (`recordBatch` in `internal/dispatch/outbox/publisher.go`).
  The catch-up pass writes the rows of what the build before published, from `published_destinations` ([Backfills](/legion/dispatch/server/backfills/), "The recipients' catch-up pass"), on each tick of each process of this build whose roles include `api`, for its whole life, by the first tick that starts at least the pass's one-second margin after the publish commits.
  So such an item is listed within about six seconds of its publish, and until then a read at a past cut can miss it too.
  Another open transaction delays no item: it holds back the pass's cursor alone, and the next passes read the same events again.
  While no cursor exists, the item of a publish whose transaction's start the pass could not read waits for the first tick that can compute a bound.
  An incremental answers read waits for possible catch-up additions to marked events as well as unmarked ones within its supported window.
  Its opaque cursor identifies the membership rules: this build refuses a valid older cursor with `409 ANSWERS_CURSOR_STALE`, and the older build refuses this build's cursor with `400 INVALID_QUERY`.
  After either incompatible-cursor refusal, a consumer reads the full list and replaces its cached items and cursor; requests alternating between builds can require repeated full reads.

- **Board moves between equal neighbours.**
  Each process registers its board rank lock order in `server_process_rank_lock_order`, keyed by its instance (migration `20261217112819_server_process_rank_lock_order`):
  this build registers 1 (`processes.RankLockOrder`).
  A move between two neighbours of one rank, in any projects, rewrites the run of that rank from the second neighbour on, so it takes the owner locks of the run and only then tries the board rank key of each project it rewrites (`boardrank.TryRankKeys`);
  where one is held it rolls back, waits for that key alone in a transaction of its own (`boardrank.WaitKey`) and starts again.
  It never waits for a rank key while it holds an owner lock, so it forms no cycle with a writer of either build, which takes its own project's rank lock before its owner locks.
  It reads the run's new ranks under those locks (`boardrank.Allocate`) and writes them in the PATCH's write phase, just before the issue's own update (`boardrank.WriteRun`), so its transaction holds no transaction id through the close's document work, a session's write advice or the external-link read.
  A move that names one neighbour also takes the owner lock of the issue on that neighbour's other side, where it lands (`boardrank.Plan.Owners`), so a move rewriting that issue at the same time finishes first;
  where another issue stands there under its locks, it plans again (`boardrank.ErrPlanChanged`), and a move whose place changed three times under it answers 409 RANK_CONTENDED and changes nothing.
  A process with no registration row, or a row at 0, counts as an earlier build.
  While such a process is live (`processes.EarlierRankLockOrder`, over `processes.LiveWindow`), a move between equal neighbours answers 409 RANK_CONTENDED before it takes any lock and changes nothing;
  every other move, and every create, takes the rank lock as before.
  Admission writes the row in the same statement as `server_processes`, and deregistration and prune delete both in one statement;
  the table has no foreign key, so its migration takes no lock on `server_processes`.
  `twobuild_ranks_across_projects_test.go` (tag `twobuild`) holds this beside the rank-first release, legion-envoy-v35.129.0 (`RANK_FIRST_COMMIT` of `packages/envoy/scripts/dispatch-build-pins.txt`), which takes its project's rank lock before its owner locks:
  its move holding that lock while this build's equal move is refused before any lock, two equal moves of this build whose runs cross two projects, and that release starting, or serving with a lapsed row, while an equal move holds one owner lock and waits for another, each with no deadlock in either build's log.

- **Owner locks.**
  Both builds take the same advisory owner lock (`store.LockOwner`) before reading what a write of one issue, document or project decides on, so a writer of either build sees what the other committed.
  A build at owner-lock protocol 1 names that protocol when it publishes its dashboard (`dashboard_builds`) and registers its process (`server_processes`).
  A build that names no protocol reads as 0, and migration `20261221082654_owner_lock_gate_retired` refuses its publish and its registration with SQLSTATE `23514` and `<table> refuses owner-lock protocol 0; use a build that carries 91be99d7ce57 or later (the rollback floor in docs/site/src/content/docs/dispatch/server/processes.md)`.
  On a protocol-0 build, dashboard publish comes before the boot's repairs and background writes, and stops that image before any write that an owner lock guards; such an image migrates and fills the document search index first, and neither takes an owner lock.
  A build started with no web files reaches the refusal at registration instead.
  The read phase takes the advisory owner lock alone, with no fleet read or owner-row lock.

- **Retiring the owner lock gate.**
  The rollback floor above keeps protocol-0 builds out of the fleet; the migration's three windows are a best-effort guard for a protocol-0 process already serving or booting, since a refused heartbeat can leave that process serving.
  The migration refuses while a protocol-0 row in `server_processes` has a heartbeat within the last 70 minutes, a protocol-0 row in `dashboard_builds` has a `last_live_at` within the last hour, or a protocol-0 row in `dashboard_builds` has a `last_started_at` within the last hour with no `last_live_at` after it.
  The 70 minutes cover the 10 minutes before a process can be pruned and the hour after that; a later prune or deregistration stamps the build's `last_live_at`, starting its hour at the actual deletion.
  The third window covers a build that has published and not registered yet: such a build writes owners under the owner's row alone between its publish and its registration, so a protocol-1 write of the same owner, which takes the advisory lock alone, would not wait for it.
  The error starts `cannot retire the owner lock gate: builds at owner-lock protocol 0 can still return.` and names each blocking row and the time its window ends on the database's clock.
  Stop the named processes and boot again after the latest window end.
  The guard can miss a process cut off from the database for more than about 70 minutes once its windows have passed; a boot that takes more than an hour from its dashboard publish to its registration, once that hour has passed (every step between the two is bounded at 30 to 60 seconds, but the seed of the repository projects is not); the writes a build with no web files makes before it registers, since it publishes nothing; a process with no web files once its registry window has passed; or one whose build row the dashboard prune deleted.
  A rollback below the floor voids the guard.
  The migration keeps `owner_lock_fleet`, `owner_lock_fleet_read` and `owner_lock_legacy_mark` for this release, so a last-release `owner_lock` call that waited behind it answers once it commits (the comments of `20261221082654_owner_lock_gate_retired.up.sql`).

- **An earlier build in the fleet.**
  The keyword table's spec-vector pass and the Legion state intake count an earlier build while its `server_processes` row has heartbeated within the last 10 minutes (`store.OwnerLockLegacyWindow`, the same duration as `processes.PruneAge`), unless it is deregistered first.
  A heartbeat outside that window stops counting without waiting for the prune to delete its row.

- **Operator commands.**
  A subcommand that an operator runs beside the serving builds neither publishes nor registers: run it from an image at or above the rollback floor.
  No deployment step runs the removed migration census; no-flag `census` exits 2, while `census --store` remains the [graph-store census](/legion/dispatch/server/store-census/).
  The file-backfill Job remains separate from migration execution.
  The deployment stack's `declareFileJob` (`theorem-labs/agent-infra`, `dispatch/main.go`) starts `backfill-files` once the server has rolled out, and only when a file move or restore is set.
  The stack refuses that Job with `replaceUnderHold`, which would skip the rollout wait.
  The Job uses `pulumi.com/skipAwait=true`, so the apply does not wait for file processing to finish.

The two-build test checks this rule (`cmd/dispatch/twobuild_*_test.go`, `go test -tags twobuild ./cmd/dispatch`, in Bazel `//packages/envoy/cmd/dispatch:dispatch_twobuild_previous_test`).
That target is `medium`, and CI runs only `small` tests.
In CI, two smaller checks run the previous release on this tree's schema.
`//packages/envoy/cmd/dispatch:dispatch_previous_schema_test` starts it there and calls its API.
`//packages/dispatch:e2e_cross_build_previous` and its siblings migrate the database to that schema while the release serves the web app.
See [Testing Dispatch across builds](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/cmd/dispatch/compatibility-testing.md) for commands to compare builds and collect restore evidence.
`packages/envoy/scripts/build-dispatch-build.sh` builds the previous release from its commit, and the test runs it beside this tree on one Postgres, cloned at this tree's schema, and one NATS whose notification stream the test provisions.
It drives each build's `dispatch` command against the other build's server, reads and edits each build's stored documents and opens their document socket on the other build, passes messages both ways while it checks that the stream and consumer settings stay as they are, and races a write of each build on one issue, the previous build's committing first.
The [document-node tests](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/cmd/dispatch/twobuild_nodes_test.go) describe the removal/create orders each build pairing can run and the node statements each order must leave.
Where the previous build removes a document's row, as a build before the deleted mark does, the orders cover its removal of a document this build made and a create at the freed address.
This build's removal deletes the row too and states its node gone in the same transaction (`removeArtifact`), so no live node stands behind a removed row and the census names nothing.
Beside a build that writes no document nodes, they hold the census to naming a removed document's node `orphaned`, the backfill to leaving it, and this build's own passes, the block-index tick's object pass and the decisions step's phase 1, to curing every row the previous build left once that build stops.
Beside a build whose removals write document nodes, they hold each node to that build's own statement and the census to naming none.
The same-tree pairing (`//packages/envoy/cmd/dispatch:dispatch_twobuild_same_test`) runs this tree as the previous build too, whose removal deletes the row and states its node gone as this build's does.
A build of the deleted mark keeps the row, marks it deleted and removes no row, so beside it the orders of a removal skip and this build's own removal covers the pairing.
Through the previous build it adds a decision, a reading and an ask's `shaped` to a spec this build wrote holding each (`twobuild_typed_nodes_test.go`): beside a build that creates none of them, it reads that the version holds none of their typed facts and holds this build's passes, once that build stops, to stating every one; beside one that creates them, it holds that build's own write to stating them.
On a database the previous build alone migrated, at its schema, it records what the previous build answers for every version it wrote through each route that returns version text, at the present and at a past time, and holds this build, once its migrations have run there, and the previous build beside it to the same answers; then each build writes versions, the CLI of each reads them, and each build reads every version the other wrote (`twobuild_versions_test.go`).
Beside the previous release, `TestTwoBuildsKeepThePriorityMembersEqualToTheWalk` in `twobuild_priority_members_test.go` checks the census and expected rows of `priority_members` after each write to priority membership, issue parents and stored issue fields.
It compares this build's `GET /api/v1/priorities` answers, including the project-filtered and summary forms, with the previous build's answers, allowing fields this build adds.
Its negative controls change a stored row and require the read to expose that change; its newest-event check includes an append through the previous build.
Beside the previous release it holds that this tree's delete writes no mark (`TestTwoBuildsS1WritesNoDeleteMark` in `twobuild_documents_test.go`): at `/api/v1` and `/api/v2`, a delete of a written document, and of one a release of the marked delete deleted and restored before, answers 409 `ARTIFACT_NOT_UNTOUCHED` for a person who names no page, for a page that holds the document-delete capability and for an earlier page, adds no row of `artifact_deletions`, and leaves the count of deletes and the document as they stand.
The delete-mark test hook stands in for that earlier delete and restore, since this tree serves no delete that marks.
The row sends the table through the previous build too where that build answers a restore of a live document 409 `RESTORE_NOT_AVAILABLE`, and through this tree alone beside a release that serves the marked delete (200) or a build before the restore route (404 `NOT_FOUND`, no route); any other answer fails the row.
Beside the previous release, `TestTwoBuildsKeepTheIssueResolvedEqualToTheWalk` in `twobuild_issue_resolved_test.go` checks that the census of `issue_resolved` matches the walks after each write to an issue's parent, priority, repository or component attachment.
It compares this build's listing and page with their walks at a cut taken after the write, excluding members the historical response names as absent, and checks that the previous build lists the same issue keys.
It also stops this build, writes through the previous build alone, and starts this build again to check the rollback and roll forward.
Beside the previous release, [`TestTwoBuildsKeepADependencyBothWays`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/cmd/dispatch/twobuild_dependencies_test.go) checks the dependency list on issues of one project.
Its `current_server_to_previous_server` case writes the same list under `needs` and `blocked_by` on this server and reads it back under `blocked_by` on the previous server.
Its `previous_server_to_current_cli` case writes `blocked_by` on the previous server, reads that answer with this tree's `dispatch read`, and checks the `blocked_by` that `dispatch api` prints.
Its `current_cli_to_previous_server` case runs this tree's `dispatch issue-update` with `--blocked-by` and with `--clear-blocked-by`, and each exits 2 before any HTTP request, names `dispatch issue blocker add` and `dispatch issue blocker remove`, and keeps the issue's nonempty dependency list.
Against an earlier build that ignores `needs_add` and `needs_remove` and answers without `needs_change`, each blocker command exits 1, says that the server is older than the command and that the links did not change, and keeps that list.
Both commands cover a request that would change a link and one already satisfied, since an unchanged list alone cannot prove that the server understood the request.
The case reads `needs` when present, else `blocked_by`, and requires both lists to agree when both are answered.
It probes each server directly for merge support, requiring it from the current server.
Against a previous build that supports merges, including the same-tree pairing, the blocker commands instead exit 0 and print the resulting list and the added, removed or unchanged keys; every case keeps at least one dependency.
It also runs the page admission across the earlier build's departure.
Beside the previous release, a page of this tree is admitted by that release's numbers, and it stays writable throughout when they are this tree's own.
For the owner lock refusal rows (`twobuild_owner_lock_test.go`) `build-dispatch-build.sh` also builds the protocol-0 release `legion-envoy-v30.20.2`, the first-rollout build, with `--commit edb69e0d7588ec037847182e74a04a343a0664c9`: the tests require its dashboard publish and its registration to fail on a migrated database, and require this build's migration to refuse while that release still serves.
The test ages the build's departure time, and its publish before it, past the hour after that release stops, then starts this build and requires a new boot of the protocol-0 release to be refused at publication.
That tag is lightweight and can move, so the commit is the pin: the test fails a first-rollout build of another commit (`firstRolloutRelease` in `twobuild_harness_test.go`), and `packages/envoy/scripts/dispatch-build-prepare.sh` fails when the tag names another commit (`FIRST_ROLLOUT_COMMIT` of `dispatch-build-pins.txt`).
The browser target `//packages/dispatch:e2e_cross_build_previous_transport` runs each build's page against the other build's server and checks whether the live registry's schema numbers admit the document as writable or read-only (`packages/dispatch/e2e/cross-build.multiprocess.e2e.ts`, `pageWritable`).

Every healthy Dispatch-server launch records that instance's `/healthz` commit with the SHA-256 of its executable, read through `/proc/<pid>/exe` on Linux and checked against the launch input's file identity.
Ordinary current-side servers carry the checkout's actual commit; the forward-repair registry control and the same-source control keep their deliberate empty stamps and are identified as controls.
When the earlier build is this checkout's commit, as in `dispatch_twobuild_same_test`, this checkout's server runs unstamped as the same-source control, and its records name that control, `same-source-pair` (`twoBuildCurrentBeside` in `twobuild_pairs_test.go`): stamped, both servers would register one commit, each would count the other as its own build, and the pair would run none of the paths only a roll reaches.
Its binary keeps its current-build receipt, as the stamped server's does.
Each CLI invocation records the self-contained `dispatch.js` bundle it runs: the historical bundle or this checkout's bundle, built once through `packages/envoy-client/scripts/build-dispatch-cli.sh` without installing dependencies.
This checkout's bundle is no control beside either server: its records name the checkout and its commit, and no control.
These small JSON files go under `TEST_UNDECLARED_OUTPUTS_DIR`, or the existing `EVIDENCE_DIR` / base64-log convention outside Bazel, with test and invocation identities and the original historical build variable and directory.
A skipped row retains no consumption records.
The records bind consumed bytes to a process stamp or CLI invocation; matching hashes alone do not prove a commit.
An earlier build's link is its native build spawn and receipt, paired through that original build-directory input.
This checkout's `envoy-dispatch` and `dispatch.js` are built inside the test spawn (`cmdtest.BuildStamped`, or `cmdtest.Build` for the same-source control, and `build-dispatch-cli.sh`), so that spawn writes a `twobuild-current-build-<uuid>.json` receipt for each built file (`twoBuildCurrentBuild` in `twobuild_consumption_test.go`), by the same convention as the records.
A receipt holds the run id, the component, its absolute path, SHA-256 and size, the builder and the directory it ran in, the commit the checkout stood on (which a stamped binary also carries as its `-X` stamp, and the same-source control's binary does not), and the SHA-256 and size of `git status --porcelain=v1 -z` in that checkout.
It is written once per built file in a test process and stays when the row that first asked for the build skips, since later rows consume the same build; a failure to write it fails that row and every later row that asks for the same build.
A reader joins each ordinary current record to the receipt with the same run id, component, path and SHA-256, and compares the receipt's commit with the `GITHUB_SHA` in the test spawn's environment, which Bazel's execution log records.
A changed checkout still runs: its receipt records a non-empty tree status, and the reader refuses that receipt.
Neither link shows which sources the compiler read.

The cacheable targets (`dispatch_twobuild_previous_test` and `dispatch_twobuild_same_test`) declare this tree's side instead, so their key holds what it runs and no fact of the checkout or of git: `ENVOY_TEST_BINARIES` hands `cmdtest.BuildStamped` and `cmdtest.Build` their Bazel builds of `envoy-dispatch`, and of `envoy-dispatch-rank-cutover`, the delivery-rank cutover row's stamped build; `DISPATCH_CURRENT_CLI` names the `dispatch.js` of `//packages/envoy-client:dispatch_cli_bundle`, `DISPATCH_CURRENT_BROKER` names `//packages/envoy/cmd/cipherd:cipherd_twobuild` for the forward-repair broker, and `DISPATCH_CURRENT_COMMIT` is the commit the stamped server carries and the rows read as this tree's (`twoBuildCurrentSource` in `twobuild_consumption_test.go`).
That commit is a constant of the BUILD file, `1111111111111111111111111111111111111111`, which names no release, so every row still tells this tree from each release; a commit read from git would give each commit a key of its own.
The receipt of a declared component names the builder `bazel`, carries `declared: true`, the runfile's path and directory and that commit, and no tree status: it reads no checkout, and the sources it was built from are the target's inputs, which Bazel's key for the target holds.
These servers and the broker build under the targets' inner test's tag set, `testhooks` with `twobuild`, so each package they share compiles once for both.
The same-build target reads `dispatch_current_build` as its previous build, this tree's build in `build-dispatch-build.sh`'s layout, stamped with the same commit, so this tree's server again runs unstamped beside it as the same-source control.
Only those targets write declared receipts.
`dispatch_twobuild_previous_test` uses a declared build of the checked-in previous release.
To compare against a different release, pass `--repo_env=TWO_BUILDS_PREVIOUS=<full-commit-id>` to Bazel.
Release N+1, which the two next-release rows boot (`nextRelease`), is declared there too: `DISPATCH_NEXT_RELEASE_BUILDS` names `dispatch_next_release_builds`, this tree's `envoy-dispatch` linked again with each set's migrations edited and each baseline that covers an edited file left out, beside the edited files and the list of those baselines, which the row compares with its own edit and its own list before it boots the binary.
With no such variable, a native Go test run builds N+1 itself with `go build -overlay` in the checkout, leaving out the same baselines.
The two rows that plant a migration of their own (`candidateWithLaneMigration`) are declared the same way: `DISPATCH_PLANTED_MIGRATION_BUILDS` names `dispatch_planted_migration_builds`, this tree's `envoy-dispatch` linked again with each planted file added to the store's migrations, beside the file, which the row compares with its own SQL before it runs the binary, and with no such variable the row builds it with `go build -overlay` in the checkout.

The forward-repair row (`twobuild_forward_repair_test.go`) keeps served build R live while failed build F migrates and writes, kills F with SIGKILL, then starts repair build N on the surviving database.
Before the kill, R reads F's issue, comment, created document and edit of R's document.
N reads the surviving data; after N writes, R reads N's issue, comment and specification.
Broker B runs the real NATS auth callout: signed service tokens connect, while anonymous and unlisted services are refused.
`TestForwardRepairDeniesDispatchPublishWithListenerGrant` lets Dispatch's account connect with a listener grant and publish to the resume lane, but requires an asynchronous refusal for a Dispatch publish and its `Publish Violation` log.
After each phase's writes, the test waits for the outbox's published count to advance and for no unpublished events to remain.
After repair publication, it checks the NATS permission log for violations.
The [server README's Tests section](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/cmd/dispatch/README.md#tests) has the immutable-image inputs and evidence command.


Generations and holds protect from the release after the first one that carries them.
The build before them compares stream and consumer settings with no generation, binds its delivery durable by lookup with no hold, and refuses a request member it does not declare.
So each protection binds from the release after the one that introduces it, and that release would ideally change no request member, stream or consumer setting, or loop interval.
The release that introduced generations changed no stream setting from the release before it: the stream's subjects in that earlier release already carried a team's own topic `notifications.team.>` and its exception lane `notifications.envoy.exceptions.notifications.team.>` (both since `legion-envoy-v30.8.0`) and the listener's own lanes `notifications.envoy.kept.>` and `notifications.envoy.resume.>`, at the same `MaxAge`, `Duplicates` and `Discard`, so the two builds of that roll compiled one set of settings between them.
What that release added is the stamp: generations 1 to 4 came with it, and generation 4 is the pinned row of the settings it shipped, generation 3's subjects with the team topic and its exception lane added.
Generation 5 adds the listener's takeover lane `notifications.envoy.takeover.>` to generation 4's subjects at the same `MaxAge` and `Duplicates` (`streamGenerations` in `internal/bus/stream_config_test.go`).
Generation 6 keeps generation 5's subjects, `MaxAge` and `Duplicates`, and adds the opt-in switch to interest retention with `keep-to-max-age-g6`.
Generation 7 adds cipher's Event Streams, the GitHub kind `stream`, to the GitHub kinds its retention durable keeps.
Generation 8 adds each program's GitHub API use `notifications.envoy.github_rate.>`; ClickHouse reads it, and the retention durable keeps it.
Generation 9's retention durable covers every notification subject, including the GitHub continuous integration references and receipts that sessions read on their usual consumer.
Generation 10 keeps the stream's `allow_batched` as the stream holds it, which a writer of generation 9 drops, and its retention durable `keep-to-max-age-g10` replaces `keep-to-max-age-g9`.
An owning build leaves a stream stamped with a higher generation than its own as it is (`keepStream`).
A build before the stamp keeps a deployed subject that overlaps none of its own (`reconcileSubjects`), so it leaves those subjects in place whatever the stamp says.
The document elements of version 3 are already out: the three typed blocks `requirement`, `plan_task` and `check` ship from `legion-envoy-v29.1.0`, the first release carrying the commit that added them.
Every release from that one on, `legion-envoy-v29.2.0` and this one included, reads and creates them at manifest version 3, and reads a document holding them as a document of its own schema.
A release before it, such as `legion-envoy-v29.0.0` at manifest version 2, declares none of the three and has no newer-content answer at all, so it reads a document holding one as outside the schema, and while it serves, a repair or a rebuild asked of it would rewrite that document without them.
Until every process of such a build is gone, leave such a document to a process of a build at version 3.
Version 4 adds one element, the `check` block's `ci_check` attribute (main's #3972), and it ships the same way: from `legion-envoy-v30.12.0`, the first release carrying it, every release reads and creates it at manifest version 4.
A release before it, such as `legion-envoy-v30.11.0` at version 3, does not declare it and has no newer-content answer either, so it reads a check carrying `ci_check` as outside the schema, and a repair or a rebuild asked of it would drop the attribute.
Until every process of such a build is gone, leave such a document to a process of a build at version 4.
This release's own document change is the page admission over the fleet (Stored documents, above), and it binds the same way.
A server of any build before this one knows no fleet: it compares the page's `schema_version` with its own manifest version exactly (`schemaReadOnly` in that build) and holds a page of any other version read-only, which is what `legion-envoy-v29.0.0` at version 2 does with every page of version 3, and what `legion-envoy-v29.2.0` at version 3 does with a page of any other version.
A process of such a build registers no schema numbers either, so while one is live this build reads the fleet's lowest version as 0 and holds every page it serves read-only, whichever build's page it is.
So during the first rollout onto this release every page is read-only on this build's processes, and a page is writable on a process of the older build only where its version is that build's own.
That lasts until every process of the older build is gone: a process stopped as a deploy stops it deletes its row at the end of its HTTP drain and leaves the fleet then, and one killed without deregistering leaves it up to the [registry's live window](https://cybermonklabs.github.io/legion/dispatch/reference/limits/) after its last heartbeat.
Each page is writable again on the socket it opens after that, which is the socket a reload opens: a socket already admitted read-only stays open and read-only, since the re-check closes writable sockets alone.
In that first overlap, a take-over that creates the durable (`delivery/held_durable_takeover.go`, `heldDurable.finishTakeOver`) first deletes any durable it found, all under the durable's consumer lease, and tries a failed create again within its own bounds (`heldDurable.retryHeld`); one that keeps the durable never leaves it absent.
The build before holds reconciles the durable under that same lease every 30 seconds and does not read the start the take-over recorded.
So one case is left: a process of the new build killed between the delete and the create (or one that loses its hold, or fails every try, first) gives up the lease with the durable absent.
A process of the build before holds that takes the lease next creates the durable with its own config:
the events durable then delivers from the stream's first message, which replays up to 72 hours of GitHub events, and the jobs durable from the next new message, which skips every job the old durable had not acknowledged.
A take-over of the new build that takes the lease first creates the durable at the recorded start instead.
A body's reference edges bind from that release too:
a build before the guard rewrites a body by deleting every edge its source holds, so it drops the edges to the node kinds it does not know
— a comment's and a message's blocks among them — until a build that knows those kinds rewrites the body.


## Excerpt and block-index reconciliation

The [excerpt reconciliation](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/docs/reference_excerpts.go) compares its read text with the listed version's stored text under the owner lock.
It reads that version once by `(artifact_id, number)` and accepts identical bytes without another parse or render.
For a different renderer version or no renderer stamp, it also accepts a matching re-rendering when the bytes differ.
A mismatch writes no mention or freshness row and defers the document; the loop reads it again when due without another wake.

An unreadable document or one with no stored state represents that version's markdown with no blocks, so no block holds an excerpt and the keyed read only confirms stored markdown.
Every other read, including an empty document, must match the version's text.
The [block-index reconciliation](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/docs/block_index.go) makes the same distinction: with no settlement pending its owed-document pass leaves mismatched text owed for a later tick, while its window pass uses the version's own stored rendering.

Retired documents are excluded from excerpt batches, retry reads, freshness marking and owed-document index work, both before and under the owner lock, so their recorded blocks retain text, references and excerpts.
The window pass windows a retired document from its latest version when it holds block rows or an indexed version, and otherwise settles only its window marker.
The reference-forms drain settles a retired document's rows without owing it another block index.

## Native GitHub cost receipts

Dispatch enables a separate `github-native-cost-receipt/v1` stderr stream before constructing installation-sending clients.
Each execution has an immutable ID; a restart is a new participant.
The stream records its opening, contiguous attempt/answer sequences, idle checkpoints and orderly close.
Keep opening-through-closing coverage for the approved interval, including boundary-spanning attempts and their later prices.
The [native-cost contract](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/githubrate/native-cost.md) owns the receipt fields, separate REST-request and GraphQL-price units, independent population evidence, manifest, behavioral fixtures and shared reader command.
It also defines `PASS`/exit 0, `FAIL`/exit 3 and `UNKNOWN`/exit 4: missing evidence or unanswered, unfinished, unpriced or timeout attempts by the judged caller prevent a passing budget verdict.
Other known callers' unpriced or unanswered attempts remain separately unknown and do not alone prevent that caller from passing.
An interval whose upper amount exceeds budget while its lower does not is unknown rather than a measured exceedance.
The reader checks evidence consistency, not the authenticity or completeness of a supplied process census or its approval.
Run its binary directly to preserve those exits; sampled installation usage is not a caller's charge, and reading-only historical inputs stay unknown.
