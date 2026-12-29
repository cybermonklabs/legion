# NATS permissions

[Envoy infrastructure](../README.md) · [Authorization configuration](nats-authorization.md) · [Writer hold](writer-hold.md)

## Permission sets

`core` also hands out the grants Envoy's own clients need, so no consumer spells Envoy's subjects.
Each is a `core.Permissions`, a publish and a subscribe `Rules` that a user takes as its `Publish`
and `Subscribe`, each an allow list and a deny list. The grants themselves are `natsgrant`'s
(`packages/envoy/natsgrant`), built from Envoy's own names (`packages/envoy/internal/bus`,
`packages/envoy/internal/contracts` and `packages/envoy/topology`), and `core` wraps each.
The [NATS authorization service](nats-hub.md#the-auth-service) uses the same grant builders as
static users of the same kind, except for a daemon whose `BROKER_NATS_SERVICES` entry holds `-` for its
projects: the service narrows the daemon grant to the projects that the exchange maps its account to.
It adds the private-projects bucket grants described below.
The auth service and the GCP hubs add the stack's protected-consumer denies where they issue or render each grant.
A hub user with `permissions` is the exception: the hub adds none of these denies to its rules ([The hub's users](nats-hub.md#the-hubs-users)).
The inventory uses the stack's project keys and listener machine ids and denies create, delete, pause, reset, pull and acknowledgement forms reached by an allow unless the owner list keeps the call.
It protects both names of each alternating pair and retention generations `keep-to-max-age-g1` through `keep-to-max-age-g32`.
The held operator keeps the delete of `dispatch-ci` on `ENVOY_NOTIFICATIONS` and of each retention generation below the current one, and of no other protected consumer.
No grant owns catch-up's durables, `catchup-retirements` on `ENVOY_NOTIFICATIONS` and `envoy-catchup` on `ENVOY_CATCHUP_REQUESTS`, so every grant that reaches one is denied it.
The builders' lists alone are not an issued grant.
The auth service requires `BROKER_NATS_LEGION_PROJECTS` and `BROKER_NATS_LISTENER_MACHINE_IDS`; the hubs take the same lists in `protectedConsumers`.
The machine-id list also accepts `json=` followed by a JSON string array to preserve static ids with interior spaces.
Inventory ids follow the hub's machine-id rule, and two ids that spell one durable are refused.
An id whose durable is the reserved `listener-ci-repairs` is refused by the hub, the auth service and listener startup.

At the same two places, the six grants built on the listener grant take a publish deny of each subject family that only its named writers publish (`natsgrant.ProtectedFamilies`), with or without the two lists.
A deny that Dispatch's grant gains goes there and not in `natsgrant.Dispatch`, whose output a deployment's pin rule can compare across releases.
`HostPermissions`, `ListenerHostPermissions` and `WebhookListenerHostPermissions`, which subscribe to all of `notifications.>`, also take a subscribe deny of `notifications.envoy.list.>`, a session's list of topics and rights.
The server still accepts their subscription and leaves the lists out of it.
Each family's `Level` is the first login level whose record holds its deny.
A hub at that level or above takes a sign-in from no auth service that lacks the deny ([The login level](nats-hub.md#the-login-level)).
`Listener`, `ListenerHost`, `WebhookListener`, `WebhookListenerHost`, `Dispatch` and `Host` take these, each under `notifications.envoy.`:

- `mailbox.>`, `agentinput.cut`, `context.>`, `retire.>`, `list.>`, `fanout.>` and `authority.>`;

- `deadletter.*.*`, `deadletter.r.*.*`, `catchup.witness`, `catchup.visibility`, `control.>` and `hold.barrier`;

- `brokerwake.>`, `mark.*.*`, `mark.owner.>`, `ownerwake.>`, `kept.session.>` and `kept.daemon.>`.

`Host` also takes `kept.fence.>` and `notice.>`, which the other five publish.
No other grant takes any of them: the edge listener, session, daemon, operator, proof-frontier, topology and reader grants keep their own lists.
Every subject of the kept lane that a listener or Dispatch writes, `kept.role.>`, `kept.cursor.>`, `kept.for.>` and `kept.expired.>`, stays allowed.

Below, `<m>` is the machine id as `bus.ListenerDurable` spells it: each space as `-`, and each character NATS refuses in a consumer name as `%` and two hex digits.

### Listener grant

`ListenerPermissions(machineID)` is what `envoy-listener` needs as that machine.
`HostPermissions` and `DispatchPermissions` use its shared base.
The session consumers, merge-state purge and session-access client grant are added separately.
It publishes to:

- every notification topic, `notifications.>`: the subjects of the `ENVOY_NOTIFICATIONS` stream,
  the role lanes, every exception lane, and every other `notifications.` topic a caller may
  publish straight onto NATS (one the stream does not capture), but the three lanes and the two
  stream barriers its publish deny names (below);
- the stream's `$JS.API.STREAM.INFO`, `CREATE` and `UPDATE`, its stored-message get
  `$JS.API.STREAM.MSG.GET.ENVOY_NOTIFICATIONS`, its durable consumer `listener-<m>`'s
  `$JS.API.CONSUMER.INFO` and `CREATE`, the durable's acknowledgements
  `$JS.ACK.ENVOY_NOTIFICATIONS.listener-<m>.>`, `$JS.API.INFO`, and `$JS.API.STREAM.NAMES`. The
  stored-message get reads one stored message at a time and can create, change or delete nothing.
  `$JS.API.STREAM.NAMES` is read from the meta leader after a stream-not-found answer to
  `STREAM.INFO` on a bucket write or stored publish so a lagging assigned member is distinguished
  from a deleted stream; if refused by a hub or callout predating the grant, the write falls back
  to stop as gone and logs one WARN per client. `HostPermissions`, `DispatchPermissions` and
  `EdgePermissions` hold both through those same base entries. `SessionPermissions` holds
  neither, so a session holding that set alone reads no stored message itself and takes its own
  from the consumer its listener relays. `DaemonPermissions` holds the stored-message get, for
  `legion state`'s read of each durable consumer's lag (below), and not `$JS.API.STREAM.NAMES`;
- for each key-value bucket, `envoy_interests`, `envoy_roles`, `envoy_sessions`,
  `envoy_known_sessions`, `legion_agents` (the Legion agent registry), `envoy_ci_state`,
  `envoy_merge_state` and `envoy_dpop_proofs`, the calls nats.go's key-value store makes: the info,
  create and update of the bucket's stream `KV_<bucket>`, its direct and stream message gets,
  `$KV.<bucket>.>`, and its watchers' consumer create and delete and their flow-control replies.
  The update is the raise a
  start, or the listener's keeper every 30 seconds after, sends when it finds a bucket with fewer
  copies than `ENVOY_NATS_REPLICAS` (for `envoy_known_sessions` the keeper alone, since a start
  opens that bucket as it finds it); neither writes fewer copies than it found. A grant without
  it ends that raise at once with the server's refusal,
  `raise KV_<bucket>: ENVOY_NATS_REPLICAS=<n>: bus: NATS denied the publish to "$JS.API.STREAM.UPDATE.KV_<bucket>": ...`:
  a start stops on it. The keeper, startup wait, self-health monitor and known-session store
  share one ten-minute no-grant backoff (`bus.CopiedBucketNoGrantBackoff`) for refused bucket reads;
  the keeper also waits ten minutes after a refused update.
  When the keeper starts a refusal episode it logs one WARN,
  `envoy nats keeper may not raise a bucket under its grant; it asks again after the backoff`.
  If another caller on the same client already recorded a refusal of that read, the keeper waits
  without a second WARN.
  For every copied or kept bucket, the connection logs `envoy nats async error` once at WARN
  per bucket and request kind until the server answers a request of that kind for that bucket.
  A listener with a grant that lacks `legion_agents` serves everything else and answers 503 on
  the registry routes (`/v1/legion/agents`) while it retries
  the open in the background (1 s doubling to 1 min, and at once after each NATS reconnect), so
  the routes serve once the grant reaches it, by a reload or a reconnect, without a restart.
  A listener whose grant lacks `envoy_known_sessions` logs one WARN naming that bucket and serves
  everything else: a publish answers no recipient count, and a send to a session with no registry
  entry answers 404. It records no session's principal, so it admits each registration, heartbeats
  included, with a warning that says so (one more WARN line a minute at most), refuses every
  claim's handover of a replaced session's messages with a warning, and names no successor on
  `GET /v1/sessions/{session_id}/successors`.
  The WARN naming `envoy_known_sessions` at startup is the store's own line.
  A reconnect does not end a refused bucket read's ten-minute backoff.
  A reconnect still moves an open watcher or wakes the retry for a missing bucket at once.
  Under a working grant, the store retries a missing bucket or an unanswered open in the
  background, starting at 1 s and doubling to 5 min;
- for the bucket `envoy_listener` (for a machine's delivery lease, the hand-back marks of its
  stopping pods and its delivery ledger), the nine subjects that the calls of a listener that
  opens the bucket send, and no wider one (`natsgrant.ListenerState`, whose doc names the function
  behind each call), where `<u>` is `listener-<m>` as the bucket's keys spell it
  (`bus.ListenerLeaseKey`): each byte other than `-`, `/`, `_`, `=`, a letter or a digit, the `%`
  of each of `<m>`'s escapes among them, is written as `/` and two upper-case hex digits, so the
  durable `listener-host%2Eexample` is `listener-host/252Eexample` there.
  No listener of this release opens the bucket yet: the listener of dispatch://INFRA-557 and
  dispatch://INFRA-6344 will, and the grant is shaped to its calls:
  - `$JS.API.STREAM.INFO.KV_envoy_listener`: the open's lookups and its read of a found bucket,
    the copy and leader waits, the read of an age raise and the keeper's raise;
  - `$JS.API.STREAM.CREATE.KV_envoy_listener`: the create of an absent bucket;
  - `$JS.API.STREAM.UPDATE.KV_envoy_listener`: the copy raise, the age raise, the keeper's raise
    and nats.go's update of a bucket another pod created first;
  - `$JS.API.DIRECT.GET.KV_envoy_listener.$KV.envoy_listener.lease.<u>` and
    `$KV.envoy_listener.lease.<u>`: the lease's reads (`Get`) and its create, renewal and release
    (`Create`, `Update`);
  - `$JS.API.DIRECT.GET.KV_envoy_listener.$KV.envoy_listener.handback.<u>.*` and
    `$KV.envoy_listener.handback.<u>.*`: a clean-hand-back mark, written (`Put`) when a pod of
    that listener stops gracefully and read (`Get`) by the pod that takes its lease, one token
    after the prefix, the revision the mark vouches for;
  - `$JS.API.DIRECT.GET.KV_envoy_listener.$KV.envoy_listener.delivery.<u>.*.*` and
    `$KV.envoy_listener.delivery.<u>.*.*`: the delivery ledger's attempt (`Create`, `Get`,
    `Update`), record (`Put`) and clear (`Delete`), two tokens after the prefix, the digest and
    the session token.

  A read is a direct get of the key's own subject, which a `Get` sends, and so does nats.go's
  `Create` after a write that failed. The entry holds no other call on the bucket: no get by
  revision, history, key list or watch, so no stream message get, no consumer create or delete
  and no flow-control reply, and one machine's user cannot write another machine's lease,
  hand-back marks or ledger by a key write, nor request a read of one by a direct get.
  That is a subject's reach, and it does not make the bucket a machine's own: NATS grants act on
  subjects, not on headers or stream configuration. Every listener user of the fleet can purge
  the shared bucket through a rollup header (a write to its own key carrying `Nats-Rollup: all`,
  which the bucket's stream takes and answers by purging every machine's keys), change its
  configuration, its limits included, through `$JS.API.STREAM.UPDATE.KV_envoy_listener`, which
  the raises need, and read every reply through `_INBOX.>`, another machine's direct-get answer
  included. So the bucket trusts all listener users of the fleet, as their shared `_INBOX.>`
  subscription already trusts them with every reply.
  An edge listener's grant (`EdgePermissions`, below) never holds the bucket;
- for the refusal-history bucket `envoy_refusals`, stream info, create and update on
  `KV_envoy_refusals`, and two calls for this machine's keys only (`natsgrant.Refusals`):
  `$JS.API.DIRECT.GET.KV_envoy_refusals.$KV.envoy_refusals.refusal.<u>.*.*` and
  `$KV.envoy_refusals.refusal.<u>.*.*`. The durable `<u>` is encoded as for `envoy_listener`;
  the two tokens after it are the message digest and the session token. There is no stored-message
  get, watch or stream purge grant. As with `envoy_listener`, the key subjects do not restrict
  stream configuration, rollup headers or replies on shared inboxes;
- for the bucket `envoy_last_seen` (for every session's last-seen record), the five subjects that
  the calls of a listener that opens the bucket send, and no wider one (`natsgrant.LastSeen`),
  the same for every machine.
  No listener of this release opens this bucket yet either; the same listener of
  dispatch://INFRA-557 and dispatch://INFRA-6344 will:
  - `$JS.API.STREAM.INFO.KV_envoy_last_seen`: the open's lookups and its read of a found bucket,
    the copy and leader waits, the read of an age raise and the keeper's raise;
  - `$JS.API.STREAM.CREATE.KV_envoy_last_seen`: the create of an absent bucket;
  - `$JS.API.STREAM.UPDATE.KV_envoy_last_seen`: the copy raise, the age raise, the keeper's raise
    and nats.go's update of a bucket another pod created first;
  - `$JS.API.DIRECT.GET.KV_envoy_last_seen.$KV.envoy_last_seen.seen.*` and
    `$KV.envoy_last_seen.seen.*`: every session's last-seen record, which that listener will
    write when a session registers (`Put`) and read for a lapsed session (`Get`), one token after
    the prefix, the session token.

  The keys are not scoped to the reading or writing machine because that listener will read them
  across machines: a role claim names its holder session and no machine, so that listener will
  answer a lapsed holder's `last_seen` out of that session's record on whichever machine is asked
  about the role, not only on the one the holder registered through. So the grant gives no
  machine keys of its own there: every listener user of the fleet may write and read all of it,
  and can purge it or change its configuration as it can `envoy_listener`'s.
  A hub's users gain these subjects only when envoy-infra renders their grant again.
  An edge listener's grant (`EdgePermissions`, below) never holds the bucket;
- `$JS.API.STREAM.PURGE.KV_envoy_interests`, which the interest bucket's delete-marker collection
  sends, and `$JS.API.STREAM.PURGE.KV_envoy_known_sessions`, which the known-session store's
  purge of its replaced chunks' markers sends every five minutes (a user without it keeps those
  markers for the bucket's 30-day MaxAge, and its listener logs one WARN and serves on).
  NATS grants a purge by stream alone: the subject a purge filters to is in the request, not in
  the subject the grant matches, so each entry lets its user purge any key of that bucket.
  That removes nothing the user's `$KV.<bucket>.>` write could not: a delete or a rollup purge
  of a key already removes its record and its history and leaves one marker, and the stream purge
  removes that marker too.
  Its one difference is that a purge of a live record leaves no marker a watcher is delivered, so
  a running listener keeps serving that record until it reads the bucket again.
- the listener-only `$JS.API.STREAM.PURGE.KV_envoy_merge_state`, with which the listener retires a
  merge-state record's earlier generations: that bucket has no expiry, so a key delete would leave
  its marker there for good. `HostPermissions`, `DispatchPermissions` and `EdgePermissions` do not
  hold it. As with the purges above, the grant reaches the whole bucket; the listener's own request
  limits each purge to one key, up to the revision it read, so a newer generation stays.
  The listener with the GitHub webhook route creates `envoy_merge_state` when it first opens it,
  as it creates `legion_agents`: no listener keeps a watcher-fed copy of it, so `envoy-infra buckets`
  does not create it. With `ENVOY_STREAMS_OPERATOR_MADE=1` it creates neither: the topology Job makes the
  first and the hub's session listener the second.
  Apply the bucket's nine calls above to every listener's and Dispatch's user,
  and this purge to the listener users, before a listener or an `envoy-dispatch` that reads merge
  states deploys: a `DispatchPermissions` update gives no listener user the purge, and the
  webhook listener takes it through its listener set. A listener whose grant lacks the bucket's
  calls keeps every webhook route open and accepts each delivery, retries the merge-state open in
  the background (1 s doubling to 1 min, with the WARN
  `merge-state store unavailable; existing webhooks remain open`), and once the store opens owes a
  fresh read of every retained record with a live subscriber, which covers the deliveries it
  accepted meanwhile, then logs `listener merge state ready`. A listener that lacks only the purge
  keeps each record it cannot retire and tries again at its next scan; no sent identity is lost.
  Merge-state delivery needs that listener and the reader in `envoy-dispatch` both. A rollback
  keeps the bucket and these grants while any upgraded listener remains, so a later upgrade
  finds every identity already sent.

Each bucket in the entries above is granted to every user built on this set: the listener's own,
the host user a host's sessions share (`HostPermissions`) and Dispatch's.
So every session on a host can write another session's record in any of the eight key-value
buckets from `envoy_interests` to `envoy_dpop_proofs`, its session entry in `envoy_sessions` and
its known-session record in `envoy_known_sessions` among them, and any session's last-seen record
in `envoy_last_seen`.
In `envoy_listener` and `envoy_refusals`, the host user can read by direct get and write only
its own machine's keys. It can inspect the refusal-history stream but cannot create or update it.
Sessions sharing that user can write the same machine's refusal records.
The auth service's per-session credentials, which give each session a NATS user of its own, are what narrow
that reach; nothing here can, since one user serves every session on the host.

Its publish deny names the three lanes of `notifications.>` that one user alone publishes, and the
two stream barriers that only the held operator publishes, so the server refuses each to every
other set built on these entries:

- `notifications.dispatch.>`, Dispatch's lane. Only Dispatch's user publishes it: `envoy-dispatch`'s
  outbox publishes every issue, document and project event there. `DispatchPermissions` takes
  this lane off its deny.
- `notifications.github.>`, GitHub's lane. Only the user of the listener that receives GitHub's
  webhook publishes it: that listener's webhook route and CI summary loop publish every GitHub
  event there. `WebhookListenerHostPermissions` takes this lane off its deny, and so does the auth
  service's `webhook-listener` kind (`natsgrant.WebhookListener`). Its `listener` kind keeps the
  deny.
- `notifications.ci.>`, the CI lane. Only the user of the listener that receives GitHub's webhook
  publishes it: that listener's webhook route publishes each `workflow_job` and `workflow_run` delivery there, and
  the `ENVOY_CI_EVENTS` stream stores it. `WebhookListenerHostPermissions` and the
  `webhook-listener` kind take this lane off their deny. `DispatchPermissions` and the `dispatch`
  kind keep it open too, though Dispatch publishes nothing there: a deployment's pin rule can
  compare that set across releases, and a deny added to it would fail the rule. No session connects
  as Dispatch's user. `HostPermissions` also denies a subscription to
  the lane (below).
- `notifications.envoy.hold.barrier` and `notifications.envoy.mailbox.hold.barrier`, the stream
  barriers, which the writer hold stores on `ENVOY_NOTIFICATIONS` and on `ENVOY_MAILBOXES` to mark
  where the hold began. Only the held operator publishes them (`held`, below). `DispatchPermissions`
  alone takes both off its own deny, since a pin rule can compare that set; the
  [protected families](#permission-sets) deny both to Dispatch's user where a hub renders it or the
  auth service issues it. Every other grant `natsgrant` builds either cannot publish them or denies
  both. A hub refuses to render a static user whose publish rules admit
  either unless it denies it explicitly ([The hub's users](nats-hub.md#the-hubs-users)).

The Legion daemon trusts an event on Dispatch's lane as Dispatch's, and it applies a merge and a
deciding review from an event on GitHub's lane. The deny refuses a direct publish on each lane by
a session on a host. A caller of a listener's `/v1/messages/publish` publishes with the listener's
user, so the deny covers that caller too, except on the two listeners whose user publishes the
lane: the listener beside `envoy-dispatch`, which shares Dispatch's user, and the webhook listener.
No grant can refuse that caller there, so the route refuses a topic under `notifications.dispatch.`,
`notifications.github.` or `notifications.ci.` on every listener: it answers `400` naming the lane
and publishes nothing. No grant reads an envelope's `source` either, and a session shows a message
under source `dispatch` or `github` as that publisher's own, so the listener's routes refuse those sources on
every topic: `/v1/messages/publish` answers `400` naming `source`, but for two publishes under
source `dispatch` from Dispatch's own principal, its delivery of a post (`dispatch_post`) and a
role publish that asks for a keep time (`keep_for`); `/v1/messages/send` answers `400` naming
`source` for `github` and takes `dispatch` from the principal `ENVOY_DISPATCH_PRINCIPAL` names
alone, answering every other caller `403` naming `source`. A Dispatch whose own listener names no
`ENVOY_DISPATCH_PRINCIPAL`, or that presents no identity of its own (`ENVOY_ACCOUNT_TOKEN_FILE` or
`ENVOY_ACCOUNT_GOOGLE_AUDIENCE`), therefore sends no direct message through the listener's send
route. A message to a session that no store of the listener knows still goes, since Dispatch
publishes it on the session's subject itself, with its own NATS user (`queueForUnknownSession`).

The deny alone does not stop a user that may create or update a stream from putting a message on a
lane. Either call carries the stream's whole configuration, and the server acts on it with no
client, so no publish permission refuses what follows: a subject transform, or a `Sources` entry
with transforms, stores a publish the deny allows under Dispatch's lane or GitHub's, where the
daemon trusts it, and a republish whose destination is under `notifications.ci.` has
`ENVOY_CI_EVENTS` store what the stream stores, as the CI lane's. The base entries keep the create
and the update of the notification stream, `$JS.API.STREAM.CREATE.ENVOY_NOTIFICATIONS` and
`$JS.API.STREAM.UPDATE.ENVOY_NOTIFICATIONS`, and of each bucket, since a listener owns the
notification stream and raises the buckets it opens. `ListenerPermissions`,
`ListenerHostPermissions`, `WebhookListenerHostPermissions` and `DispatchPermissions` keep them, and
so do the auth service's `listener`, `webhook-listener` and `dispatch` kinds: no session shares
their users, the webhook listener's user and Dispatch's may publish on the CI lane anyway, and a
listener's own user, which can still republish onto it, is held by that listener alone.
`EdgePermissions` and the `edge-listener` kind take them off, and so does `HostPermissions`, the
set of the user a host's listener and every session on the host share. That listener therefore
owns no stream: its start reads `ENVOY_NOTIFICATIONS`, ends naming it when the server holds none,
and opens only the buckets it finds at `ENVOY_NATS_REPLICAS` copies, so a listener of a user of its
own must make them first. `SessionPermissions`, the hub's shared session user, and
`natsgrant.Session`, the grant of a session the auth service admits, hold no stream call. So no
session can configure a stream. Of the auth service's other kinds only `topology`, which makes the
stores the topology table declares, and the operator's `held` phase hold a stream's create or
update.

It subscribes to `_INBOX.>`, and to the role lanes in the queue group every listener shares,
`notifications.role.> envoy-roles`, so each role message is forwarded once whichever machine's
listener takes it, and in the machine's own group, `notifications.role.> envoy-listener-<m>`, which
a listener of an earlier release subscribes in and a listener refused the shared group falls back
to. It denies a subscription to the CI lane, `notifications.ci.>`, in every set built on it, the
`notifications.>` subscribe of `ListenerHostPermissions` and `WebhookListenerHostPermissions`
included, but `EdgePermissions` and `DispatchPermissions`, whose subscribe names no lane subject
(`DispatchPermissions` takes no new deny, since a deployment's pin rule can compare that set across
releases): no program reads the
lane but through JetStream (the webhook listener publishes it, and its readers pull a durable of
`ENVOY_CI_EVENTS`). nats-server delivers a push consumer's messages on its deliver subject only
while a client holds a subscription to that very subject. No set here and no grant `natsgrant`
builds admits a subscription to any lane subject, so a push consumer that one of their users aims
at the lane finds no subscriber. A hub's operator user, which `envoy-infra buckets` runs as,
subscribes every subject: a push consumer aimed at the lane delivers there while an operator holds
an exact subscription to its deliver subject.

The shared base also publishes the stream info and leader message-get requests for `envoy_privacy_answer`.
The host, static-user, edge and webhook grants hold them too, and none of these grants publishes a key of the bucket.
On a hub whose clients share one account, the server can still store a message there for them: see [Dispatch session-access service](#dispatch-session-access-service).

The server sends some messages through its own client, which no permission of a user's holds back,
so any user that holds a JetStream request, every set here but `SessionPermissions`, can have
`ENVOY_CI_EVENTS` store a message:

- An API request's answer goes to whatever reply subject its sender names. A direct get of a bucket
  the sender writes stores a body of its choice under a lane subject, with the headers of a direct
  get's answer (`Nats-Stream`, `Nats-Subject`, `Nats-Sequence`, `Nats-Time-Stamp`), or, sent with
  `{"no_hdr":true}`, with no header at all.
- A pull request (`CONSUMER.MSG.NEXT`) delivers to its reply subject, and the stream stores each
  delivery under the subject the message was published on, with that message's own headers. A
  forged envelope pulled this way lands under a subject outside the lane, and a pull of ClickHouse's
  durable stores a genuine envelope again, under its own lane subject and message id, which the
  stream drops as a duplicate within its duplicate window.
- A stream's republish onto the lane, which only the users that keep a stream's update can add,
  stores each copy under the lane subject with all four headers above.

No grant can refuse these. So a reader of the lane applies a message only when it is stored under a
subject of the lane (its filter subject), carries none of those four headers, reads as a lane
envelope, and carries as its `Nats-Msg-Id` the envelope's `source_event_id`, as
`bus.Client.PublishCI` sets it, or `<source_event_id>.republish.<stream sequence>`; and it applies
each dedupe key once. `natsgrant`'s
`TestEveryMessageAUserStoresOnTheCILaneIsRefusedByTheReadersRuleOrRepeatsAKey` holds the server to
that. The stream discards its oldest messages at its byte limit, so enough of these messages can
evict genuine ones before a reader reads them. A reader must therefore record the sequences it
lost and repair them from their source.

The same answers reach Dispatch's lane and GitHub's: a host session can have a direct get of its own
key answered on either, and `ENVOY_NOTIFICATIONS`, which captures both lanes, stores the answer. The
Legion daemon checks no header or message id there yet; that gap stays open until every reader of
those lanes applies the same rules (2) to (4).

After those entries, and in `ListenerPermissions`, `ListenerHostPermissions` and
`WebhookListenerHostPermissions` alone, come the
calls of the session consumers, one durable pull consumer per session named `s-<session id>` in the
default fixed naming mode and `session~<random>` in the fresh one (`bus.SessionConsumers`), on any
consumer of the stream: `$JS.API.CONSUMER.CREATE` (with and
without a filter subject in its subject), `INFO`, `DELETE`, `MSG.NEXT`, `PAUSE` and `RESET` on
`ENVOY_NOTIFICATIONS.*`, the acknowledgements `$JS.ACK.ENVOY_NOTIFICATIONS.*.>`, and the stream's
consumer list `$JS.API.CONSUMER.LIST.ENVOY_NOTIFICATIONS`, which a listener that starts relaying
every session at once reads instead of one info per session (a grant without it costs that
listener one info per session). A NATS wildcard is a whole token, so these entries reach every
consumer of the stream, and let the listener create a push consumer that delivers the stream's
messages to any subject. The auth service and the GCP hubs deny it each of those calls, the info
apart, on a protected consumer unless the owner list keeps the call. That reach is why only
a user no session shares holds them: `HostPermissions` and `DispatchPermissions` keep the
per-durable scope of the base entries above. A listener connecting as one of those users keeps its
own durable alone, and answers every registration that asks for consumer delivery `503 no_grant`,
writing nothing. A host's listener learns it from the server, which refuses its consumer calls (one
probe and one refusal per ten-minute episode). A listener with `ENVOY_NO_SESSION_CONSUMER_GRANT=true`,
as `gcp:Dispatch` runs it beside Dispatch, makes no call. A session registering through either is not
registered at all and receives nothing until that user's grant carries the session consumers, and
until that setting is unset where it was set.
`PAUSE` and `RESET` are a relay's hand-over calls: a pause holds the consumer's deliveries while
the old relay's pull request can still reach the server, and a reset gives back what the old
relay took. nats-server answers `RESET` from v2.14.0 on. No listener of this release sends either;
the grant holds them first because a listener keeps the grant it connected with until it
reconnects, so every hub renders them before a listener that sends them connects.

The listener, listener-host, webhook-listener, host, Dispatch, session and edge grants hold no
subject of the Legion task bucket `legion_tasks`.
The topology service keeps the stream's info, create and update calls because its table declares
the store (see [Topology](topology.md)).

The topology provisioner creates `envoy_private_projects`, which holds one key per Dispatch project that is private or turns private, and the completion marker `synced`.
Dispatch binds it and writes keys; its auth-service grant (`natsgrant.PrivateProjectsWrite`) contains the five listener reads and `$KV.envoy_private_projects.>` for puts and deletes, but no stream create or update.
The topology service receives the stream's info, create and update calls from the table.
The auth service grants listeners and webhook listeners the five reads (`natsgrant.PrivateProjectsRead`); an edge listener receives neither grant.
Static serving users receive neither grant.
Each Dispatch process writes without a lease and retries when the provisioned bucket is missing.
Before a listener has seen a synced listing, a missing or unsynced bucket is absent and no project is private; a refused read is unknown, and with `ENVOY_STREAMS_OPERATOR_MADE=1` so is a missing or unsynced bucket.
After a synced listing, a missing, unsynced or refused bucket is unknown until another synced listing.
The provisioner, Dispatch, auth service and listeners may roll out in any order; see
[Private projects rollout](../../deploy/README.md#private-projects-rollout) for states and checks.

Then in `ListenerPermissions`, `ListenerHostPermissions` and `WebhookListenerHostPermissions`
come the session consumers' selection bucket's calls, `envoy_session_consumers`,
which a listener in the fresh consumer naming mode
(`ENVOY_CONSUMER_NAMES=fresh`) keeps each session's current consumer name in, and which a listener
in the default fixed mode reads at its start and on every new connection, making no consumer call
on that connection until the read says the cutover has not converted the bucket: the leader read
of a key's last message, `$JS.API.STREAM.MSG.GET.KV_envoy_session_consumers`, and the writes to
`$KV.envoy_session_consumers.>` (`natsgrant.KVRecordStore`), the two calls the selection store
makes. They hold no create or update of the bucket's stream, so no listener makes the bucket, or
makes it again empty after a loss: the operator's create-bucket does, and every session-consumer
call of the fresh mode refuses until it has. `HostPermissions` holds
none of them, and a host's listener (`ENVOY_LISTENER_ROLE=host`, which `host:Listener` renders under `hostUser: true`)
reads no marker at all: it runs fixed names for good. `HostPermissions` is retiring, no
production connection holds it, and the cutover's window requires that no host listener runs at
or after it, so a host listener never meets a converted bucket and its durable is never
converted. A read it may not make would only have the server log a permissions violation at each
start and connect. The listener refuses `ENVOY_CONSUMER_NAMES=fresh` beside that role.

After the selection-bucket calls come those on `envoy_consumer_repairs`, the bucket of the claims under
which a listener repairs a session consumer past the stream's end in the fixed naming mode
(`natsgrant.ConsumerRepairs`): the bucket's create, `$JS.API.STREAM.INFO` and
`$JS.API.STREAM.CREATE` on `KV_envoy_consumer_repairs`, with no update, so no listener changes a
bucket another made; the leader read of a key's last message and the walk over a session's keys,
`$JS.API.STREAM.MSG.GET.KV_envoy_consumer_repairs`, which only the stream's leader answers; and
the claims' writes to `$KV.envoy_consumer_repairs.>`, each a publish that expects the key's last
sequence. They hold none of nats.go's other key-value calls (a direct get, a watcher's consumer).
No listener of this release makes these calls. The edge grant holds them all but the bucket's
create, so an edge listener writes claims only in a bucket a full listener made.

### Dispatch session-access service

A listener asks Dispatch whether the credential of a session may receive an item of Dispatch's, and tells it which credential a session used.
`packages/envoy/internal/bus/dispatch_session_access.go` holds both ends; no server of this release calls them.
These are core NATS requests, not notification topics or JetStream durables:

- A listener in the cluster asks on `dispatch.session-access.v1` (`bus.DispatchSessionAccessSubject`), with a reply under `_INBOX_envoy._session_access.` (`bus.DispatchSessionAccessReplyPrefix`), which every listener in the cluster subscribes.

- An edge listener asks on a subject of its own, `dispatch.session-access.edge.<machine id>.v1` (`bus.EdgeSessionAccessSubject`), with a reply under `_INBOX_envoy._session_access_edge.<machine id>.` (`bus.EdgeSessionAccessReplyPrefix`).
  Its grant alone holds the two, and the machine id is spelled as in its inbox prefix, so it is one subject token.

- Dispatch's processes share the requests through one queue subscription, `dispatch.session-access.> dispatch-session-access` (`bus.DispatchSessionAccessSubjects`, `bus.DispatchSessionAccessQueue`).

Each reply address ends in one token of 128 random bits, so a listener's address tells nothing about its next one.
Dispatch reads who asks from the subject that the message itself carries, and answers only at a reply address of that same asker; every other pair of subject and address is neither judged nor answered.
A push consumer can have the server deliver a stored message to that subscription, but the message keeps its stream subject and names an acknowledgement as its reply, so it is no request.
An answer to a listener in the cluster can hold the text of the item as its receiver may read it.
An answer to an edge listener, whose server stands at a public address, holds the verdict alone.
NATS checks the connection and the subjects, and not the credential that a request names, so Dispatch trusts a listener in the cluster to name the one that the session registered with.

`envoy_privacy_answer` has two keys:

- `answer` says whether anything in Dispatch is private, so that a listener need not ask while nothing is.
  Dispatch and each listener in the cluster ask the server about it with a reply address under `_INBOX_envoy._privacy_answer.` (`bus.PrivacyAnswerReplyPrefix`), which ends in 128 random bits too.

- `session_use_floor` (`bus.SessionUseFloorKey`) is reserved for the broker's newest row number and up to 10,000 exact outstanding own-use row-number/session-hash identities.
  Only Dispatch publishes its exact key and subscribes to replies under `_INBOX_envoy._session_use_floor.` (`bus.SessionUseFloorReplyPrefix`).
  This prerequisite supplies the constants and grants, not the floor codec, reader or writer.

Whoever sees such an address can answer on it before the server's own answer arrives, even without a right to publish there: the server answers a direct get with what the asker stored, on whatever address the request names.
So no user of a session or a host subscribes or publishes under `_INBOX_envoy._privacy_answer.`, and no listener, host, edge or session subscribes or publishes under `_INBOX_envoy._session_use_floor.`.
An edge listener reads `answer` on its own inbox, which no other grant here reaches.
A host's listener reads it on its ordinary inbox, which the user of every host sees, so a session on any host can mislead it.
Keep no project private while a listener of the hub runs under a host's user: give each listener a user of its own first.
A hub with `privateProjects` admits no static user but the auth service's, so none of its listeners has one.

The grants separate those operations:

- `ListenerPermissions`, `ListenerHostPermissions` and `WebhookListenerHostPermissions` publish `dispatch.session-access.v1` and subscribe `_INBOX_envoy._session_access.>` and `_INBOX_envoy._privacy_answer.>`.
  They cannot publish a reply to session-access requests, write either key of `envoy_privacy_answer`, or subscribe `_INBOX_envoy._session_use_floor.>`.

- `EdgePermissions` publishes `dispatch.session-access.edge.<machine id>.v1` and subscribes `_INBOX_envoy._session_access_edge.<machine id>.>`, so it can ask neither as a listener in the cluster nor as another edge machine, and reads no answer meant for either.

- `DispatchPermissions` publishes `dispatch.session-access.v1`, `_INBOX_envoy._session_access.>` and `_INBOX_envoy._session_access_edge.*.>`, and subscribes `dispatch.session-access.> dispatch-session-access`, `_INBOX_envoy._session_access.>`, `_INBOX_envoy._privacy_answer.>` and `_INBOX_envoy._session_use_floor.>`.
  The listener beside it asks under the same user.
  Of all grants it alone publishes `$KV.envoy_privacy_answer.answer` and `$KV.envoy_privacy_answer.session_use_floor`.

- `HostPermissions` holds neither the request nor its reply.
  It reads the bucket, as every listener's grant does, publishes no key of it, and holds nothing under `_INBOX_envoy._privacy_answer.` or `_INBOX_envoy._session_use_floor.`.

- `SessionPermissions` holds nothing of the service or the bucket.
  Its `_INBOX.>` does not match `_INBOX_envoy._session_access.>`, whose first subject token differs.

While the hub's clients share one account, the server itself can change the stored answer for a user that may not publish it, since it answers an API request on whatever reply subject the request names:

- A listener or a host user stores `open` in a bucket that it writes, and asks for a direct get of it with `{"no_hdr":true}` and the answer's key as the reply address.
  The copy reads as Dispatch's own answer.

- An edge listener names the key as the reply address of a `$JS.API.STREAM.INFO` request.
  The JSON that is stored reads as an unknown answer, and a listener then holds every message of Dispatch.

- A session's user can do neither.

The split into accounts closes the direct get, since the import by a wildcard keeps such a copy out of the bucket (`TestAListenersReplyAddressWritesNoPrivacyAnswer`).
So no server may rely on `answer` or `session_use_floor` before that split.
Floor reads must use the current safe reply and shared stream-decoding helpers, including the leader's check of a missing entry, and reject server-written entry headers.

No grant subscribes `_INBOX_envoy.>` as a whole, which would hold every reply form.
The [session-access grant tests](../../natsgrant/session_access_live_test.go) exercise each allowed and refused request and reply, and a broken-in edge user, which asks as itself alone and reads no answer but its own.
[Stored privacy answer](../../deploy/README.md#stored-privacy-answer) says when to roll the grants out.

### Waiting-items store

`envoy_waiting_items` holds an item while a listener cannot judge its receiver because a session-access answer is missing.
The [topology guide](topology.md#waiting-items) gives its limits and immutable-create contract.
No listener in this build opens it.

`natsgrant.WaitingItems()` grants these publishes:

| Subject | Operation |
| --- | --- |
| `$KV.envoy_waiting_items.>` | Store one item on its opaque key |
| `$JS.API.STREAM.INFO.KV_envoy_waiting_items` | Open the existing bucket, count items and list keys |
| `$JS.API.STREAM.MSG.GET.KV_envoy_waiting_items` | Read one item from the leader |
| `$JS.API.STREAM.MSG.DELETE.KV_envoy_waiting_items` | Delete one item by sequence |

All requests use reply subjects under `_INBOX_envoy._waiting_items.` (`bus.WaitingItemsReplyPrefix`).
For nats.go, pass `nats.CustomInboxPrefix("_INBOX_envoy._waiting_items")` on the connection.
The ordinary `_INBOX.>` is not private: host and Dispatch users subscribe to it.
No grant publishes on the dedicated waiting-items reply subjects.
Only cluster listener grants subscribe to them.
A permitted JetStream request makes the server answer there.

| Hub user or grant | Access to waiting items |
| --- | --- |
| `Listener`, `ListenerHost`, `WebhookListener`, `WebhookListenerHost` | Store, leader read, list and physical delete, plus the dedicated replies |
| `Host`, including a listener sharing its host's user | None |
| `Edge`, `Session`, `SessionPattern`, `Daemon` and project-scoped daemon users | None |
| `Dispatch`, `ClickHouse`, intake receiver, probes, capture/audit readers and drill users, consumer-age/drill users, OSS Verify users and proof-frontier users | None |
| `JSRead`, `Measure` | Stream metadata only; no item body or dedicated reply subscription |
| `Topology` | Stream info, create and update; no item body, key publish or single-item delete |
| Released/preparing operator | None |
| Held operator, including `OperatorHeldIn` | Existing stream/consumer deletion and consumer listing authority; no item body or key publish |
| Held session/daemon/API grants | No additional access |

No grant here gives a direct get, consumer creation, pull, snapshot, restore or purge on this stream.
An operator's held authority can destroy the stream, so it is not a diagnostic credential.
Explicit custom administrator permissions remain the deployment's responsibility.
The live [grant table and takeover controls](../../natsgrant/waiting_items_live_test.go) and [floor and edge-handoff grant controls](../../natsgrant/session_use_grants_live_test.go) exercise every grant and subject on a real server.
A session with the listener's grant added can read the item.
The same session without it cannot read the item or see the dedicated reply.

An edge listener has no grant on `envoy_waiting_items`.
Instead, it hands a stream reference to cluster listeners through `CLIENTS`-local core NATS messages:

- `EdgePermissions` publishes `envoy.waiting.edge.<machine id>.v1` (`bus.EdgeWaitingSubject`) and subscribes `_INBOX_envoy._waiting_edge.<machine id>.>` (`bus.EdgeWaitingMachineReplyPrefix`), with the machine id spelled as in its inbox prefix.

- `Listener`, `ListenerHost`, `WebhookListener` and `WebhookListenerHost` (including rendered static cluster listener users) subscribe `envoy.waiting.edge.*.v1 envoy-waiting-edge` (`bus.EdgeWaitingSubjects`, `bus.EdgeWaitingQueue`) and publish `_INBOX_envoy._waiting_edge.*.>` (`bus.EdgeWaitingReplyPrefix`).

- `Host`, `Session` and `Dispatch` hold none of these handoff grants.

- All edge, cluster listener, Dispatch and static users reside in `CLIENTS` at both `first-hold` and `containment`, so the handoff uses no account import or export and no stream export of its reply prefix.

Before the account split, a host can make the server store host-chosen text on a free waiting-item subject by naming it as a direct-get reply.
It cannot replace an occupied key.
At containment the key's wildcard service import keeps that copy out of `STORE`.
Use the store for private delivery only after that split.
Do not infer a trusted writer from an arbitrary message or a create header in the unsplit account.

### Session grant

`SessionPermissions()` is what any agent session needs, with `*` for the session id. It publishes
to `_INBOX.>`, for the replies to a session consumer's
relay frames, and `agentstream.*.frames`, and subscribes to its own relay subject
`notifications.envoy.deliver.*` and its agent stream's control subject `agentstream.*.control`,
and to nothing else — no other `notifications.` subject,
so a session can read no topic the listener does not relay to it. While sessions share one user,
each holds the same set, so the relay subject carries `*` and one session can read another's
relay frames. A session the NATS auth service admits holds `natsgrant.Session` instead, which
names its own id alone and publishes its replies under `_INBOX.*.<session id>.>` alone
(`bus.SessionReplies`).
It does not
subscribe to `_INBOX.>`, so a client holding this set alone may answer a request but not make one:
sessions that share one user holding it, as a `gcp:NatsHub`'s `sessionUser` does, would otherwise
each receive every other session's replies, so request/reply from such a session is refused by
design.
The listener's connection probe of a session needs no rule of its own: it is a request on that
same relay subject, which the session's relay subscription receives and answers under this set's
`_INBOX.>` publish, and the listener's `notifications.>` publish and `_INBOX.>` subscribe carry the
listener's side. Its reply subject names the session, `<reply inbox>.<session id>.<random token>`
(`bus.SessionReplySubject`: a new reply inbox of the listener's, the session's id, and 128 random
bits), as each relay frame's does under the relay's one reply inbox. The probe waits only on the
subject it made for that session, and the relay moves a frame only on a reply whose subject names
the session the frame was sent to: a reply naming another session changes nothing.
A host's user, holding `HostPermissions`, subscribes to `_INBOX.>` for its listener.

### Shared host user

`HostPermissions(machineID)` is the grant of a host's one NATS user, which its listener and every
session on the host share: in each direction the listener's base entries, the session consumers'
left out and every stream's create and update taken off, then each of the session's the base
lacks, and `notifications.>`
itself, which keeps a shared host user's sessions at today's reach until the auth service's
per-session credentials;
a listener connecting as this user can give its sessions no consumer, so it refuses their
registrations `no_grant`, and owns no stream (see the base entries' deny above). Its publish
direction keeps the base entries' deny of Dispatch's lane, GitHub's lane and the CI lane, so no
session on the host publishes directly on any of them, and since it holds no stream's create or
update, no session on the host can have a message stored under a lane by a stream's subject
transform or republish either. Its subscribe direction denies the CI lane,
`notifications.ci.>`, as every set built on the base entries does: without it `notifications.>` would
hand every session on the host each raw `workflow_job` and `workflow_run` body, and a session subscribed to the lane
could answer the webhook listener's CI publish with a forged acknowledgement that the webhook route
reads as stored. nats-server admits the subscription to `notifications.>` and withholds from it
each message under the deny, and refuses a subscription to `notifications.ci.>` by name. A
`gcp:NatsHub` user with `machineId` holds it, and a hub's own `listener` holds
`ListenerPermissions` for the hub's hostname. Sharing one user makes the host one
trust domain: any process that reaches the server as it, a listener's own process or any session on
the host, holds the whole grant above, host sessions included, since sessions run as the Unix user
that already reads the host's seed. See the [host and listener grant tests](../core/permissions_live_test.go)
and [integration test instructions](development.md).

Its publish deny also covers public and private project wake lanes,
`notifications.legion.*.wake` and `private.*.notifications.legion.*.wake`, but keeps the shared lane `notifications.legion.wake`.

### Dedicated listener user

`ListenerHostPermissions(machineID)` is the grant of a listener's own NATS user, one no session
shares: `ListenerPermissions(machineID)`, the session consumers' calls
included, then a plain `notifications.>` subscribe that no Envoy program uses any more. A
`gcp:NatsHub` user with
`listenerMachineId` holds it, for a listener whose process is the only thing holding that seed: a
session connecting as it could create, pull and delete any session's consumer. A host whose
sessions share the listener's user takes `machineId` and `HostPermissions` instead, whose
listener can give its sessions no consumer and so refuses their registrations `no_grant`. The two
sets therefore allow the same calls a listener makes; the
subscribe stays rather than being dropped because a change to a set rewrites every hub's rendered
authorization, which replaces a VM hub's instance and reaches a clustered hub only as a live
reload. This repository's listener runs under this set against the real servers below: it answers
a registration `consumer` and relays a send on the session's relay subject, with no refusal. It
keeps the base entries' deny of Dispatch's lane, GitHub's lane and the CI lane.

### Webhook listener user

`WebhookListenerHostPermissions(machineID)` is the grant of the user of the listener that
receives GitHub's webhook, whose `ENVOY_WEBHOOKS` names `github`: `ListenerHostPermissions(machineID)`
with GitHub's lane, `notifications.github.>`, and the CI lane, `notifications.ci.>`, taken off its
publish deny, and with the calls the listener makes on the `ENVOY_CI_EVENTS` stream last in its
publish: the stream's info, `$JS.API.STREAM.INFO.ENVOY_CI_EVENTS`, and create,
`$JS.API.STREAM.CREATE.ENVOY_CI_EVENTS`, then, for each durable the topology table declares on
that stream ([Topology](topology.md)), ClickHouse's `clickhouse-ci`, its info and
create, as the topology service's grant names them. The listener's start reads the stream's info
and creates the stream when it is absent, and reads and creates each declared durable, so the CI
lane has a stream before the provisioning Job applies the table. The set holds no update of the
stream, so the listener changes nothing of a stream the provisioning Job made, and no
stored-message get of it. A durable's update goes on its create subject, so the set cannot refuse
it; the listener sends none. A CI publish that
no stream answers ("no responders") reads `$JS.API.STREAM.INFO.ENVOY_CI_EVENTS`, which this set
adds, and `$JS.API.STREAM.NAMES`, which the base entries hold. It still denies Dispatch's lane. A
`gcp:NatsHub` user with `listenerMachineId` and `githubWebhook: true` holds it.
The auth service answers such a listener, listed as a `webhook-listener` entry of
`BROKER_NATS_SERVICES`, with the same grant in its `ListenerPermissions` form,
`natsgrant.WebhookListener`. A listener that receives GitHub's webhook under any other set or
kind has every GitHub event it publishes refused, its webhook deliveries, its CI settlements and
its CI-lane publishes alike.

### Edge listener grant

`EdgePermissions(machineID, projects)` is the grant of an edge listener's own NATS user: the
listener that serves the sessions of an outside person's projects (`ENVOY_EDGE_PROJECTS`), which no
session and no other listener shares. It is `ListenerPermissions(machineID)` with these changes, its publish deny included: it denies Dispatch's lane, GitHub's lane and the CI lane, since an edge listener publishes none of them. Its
publish list names none of them, so the deny refuses nothing that list admits today; it keeps each
lane refused if the list grows.
It holds none of the subjects of the listener state, refusal-history or last-seen buckets
(`envoy_listener`, `envoy_refusals`, `envoy_last_seen`), and not the merge-state bucket's
purge, since an edge listener mounts no GitHub webhook route and so retires no merge-state record.
It refuses a machine id that holds a wildcard, white space, a control character or
`%`, and a project list that is empty or not project keys, sorted, each once. It takes a dotted
machine id, such as a fully qualified host name, as a listener's durable does: its inbox prefix and
its relay receipts spell the id as the durable spells it, each dot as `%2E`, so each is one subject
token. An id with none of the characters that spelling escapes (a dot, `/` or `\` among those it
takes) keeps its prefix byte for byte. In place of `notifications.>` it publishes this list and
no other notification topic: `notifications.agent.>` (a send); `notifications.role.<KEY>.>` for
each project (a role message in the form that names the project); `notifications.legion.<KEY>.reports`
for each project (the receipt its relay sends a Legion daemon of that project once its session
answered a frame done); `notifications.envoy.deliver.*`
(a relay frame); `notifications.envoy.relayreply.>` (every edge machine's relay receipts, since the
listener serving a session's relay socket answers on the family of the machine holding the
session's consumer); `notifications.envoy.resume.>` (where a deleted session consumer stopped);
`notifications.envoy.exceptions.notifications.agent.>` and
`notifications.envoy.exceptions.notifications.role.<KEY>.>` for each project (a failed delivery's
report, and an unheld role's refusal); and `notifications.envoy.refused_message_end.*` (a
refused-message end event with exactly one session token after the prefix).
So a direct publish of the edge's reaches no Dispatch, GitHub, Slack or team event, no Legion
subject but its own projects' report subjects, no other project's role lane and no role lane in the form
that names no project, nothing on the kept role lane `notifications.envoy.kept.>` and no other
exception lane. A message on a role lane of its own project that names a role of another project
is the shared listeners' role lane to refuse, which it does with the edge mode of #4810
(`roleLaneProjectError`). It holds no `$JS.API.STREAM.CREATE` or `UPDATE` of
`ENVOY_NOTIFICATIONS` or of any bucket's stream (`KV_<bucket>`), and no `$JS.API.DIRECT.GET` of any
bucket, so it can change no stream's subjects, limits or republish:

- A republish to a `$JS.API.…` subject would be a JetStream API request in the stream's account,
  with the stored value as its body. nats-server 2.15.4, which the clustered hub runs, suppresses
  a republish there. That route is why the edge holds no stream update.
- The stream itself answers a direct get, on whatever reply subject the request names and with the
  stored value as its body, so a direct get aimed at `$JS.API.…` would be such a request too: a
  value written as a stream update would change that stream, and an empty one aimed at a stream
  delete would delete it. nats-server 2.15.4 refuses the request at its publish. So an edge
  listener reads its buckets with stream message gets (`$JS.API.STREAM.MSG.GET.KV_<bucket>`),
  whose answer is the JetStream API's own and not a stored value. Aimed at the API, 2.15.4 refuses
  them at their publish, as it does a stream info and a stored publish aimed there.
- A holder of this set can still have the server answer with no body on whatever reply subject it
  names, needing no other client: a `no_wait` pull on a consumer with nothing to deliver is
  answered a `404 No Messages` status, and a synchronous ack an empty reply. On a server that takes
  such a publish, one aimed at `$JS.API.STREAM.DELETE.<s>` deletes stream `<s>`, so a holder could
  delete any stream of its account without changing it. That reach is availability only - no
  message of any project crosses it - and was accepted for day one until the hub that renders this
  set ran nats-server 2.15.3, which refuses every publish whose reply is under `$JS.`. That is met:
  the deployment renders this set on the clustered hub alone, which runs 2.15.4 and refuses it
  too, so no deployed edge has the reach.

It holds no subject of the Legion task bucket, as `ListenerPermissions` holds none.

An edge listener reads the stream and its start ends, naming the stream, on a server that has
none. It finds each bucket it opens: the interest, role, session and DPoP-proof buckets end its
start, naming the refused create or raise, when the server lacks one or holds it at fewer copies
than `ENVOY_NATS_REPLICAS`. The Legion agent bucket's open logs one ERROR and is retried in the
background, and so is the known-session bucket's, which raises no bucket it finds with fewer
copies. Every listener on this build that is not an edge listener creates the DPoP-proof bucket
`envoy_dpop_proofs` at its start, whether or not it takes broker tokens, so a full listener on
this build starts before an edge listener does. It subscribes its own machine's ordinary inbox prefix
`_INBOX_envoy_edge_<machine id>.>` in place of `_INBOX.>`, so one edge machine is delivered no
other machine's ordinary replies, every session's relay subject `notifications.envoy.deliver.*`, and its own
machine's relay receipts `notifications.envoy.relayreply.<machine id>.>`, the machine id in both
spelled as its durable spells it, so no edge machine
subscribes another machine's receipts, and no stream it reads captures them.
Every connection of an edge listener names its inboxes under that prefix.
It takes Dispatch's session-access answers on an address of its own, `_INBOX_envoy._session_access_edge.<machine id>.>`, asks for them on a subject of its own, `dispatch.session-access.edge.<machine id>.v1`, and uses the same per-machine spelling for waiting-item handoff requests on `envoy.waiting.edge.<machine id>.v1` and replies on `_INBOX_envoy._waiting_edge.<machine id>.>`.
It subscribes no role lane: a shared listener forwards a role message held at the edge to the holder's agent subject.
Its lists name no `agentstream.` subject.

The relay receipts, and the subscription to the relay subjects, are the relay socket's
(`cmd/listener/relay_socket.go`): the replica serving a session's socket subscribes the session's
relay subject and publishes each receipt the client sends on the receipt subject of the machine
that relayed the frame, under which that machine's session relay names it. Since every edge machine
publishes every machine's receipts and subscribes every session's relay subject, which carries
each frame's receipt subject, one edge machine can forge a receipt for another machine's frame. It
is not the only user that can: every grant built on the listener grant (`Listener`,
`ListenerHost`, `WebhookListener`, `WebhookListenerHost`, `Dispatch` and `Host`) publishes `notifications.>`, the receipt family included, but for the lanes it denies, and `ListenerHost`, `WebhookListenerHost` and `Host`
also subscribe `notifications.>`, so they read each frame's
receipt subject as it is relayed and can answer it too. A forged `done` acknowledges a frame its
session then never receives. For an edge machine and a `ListenerHost` user that adds nothing past
the reach below, since each can already update or delete any session consumer; a `Host` user holds
no session-consumer call, so for it the receipt is reach it would not have otherwise.

An edge listener holds itself to that list. It keeps no role message for a role's next holder and
hands no kept lane over, so a publish to a role no session holds is answered 404 with its refusal's
exception, and the shared listeners' sweeps, every five minutes, hand the kept lane of a role held
at the edge to its holder. A claim at the edge that takes a role from another session writes no
takeover record and runs no takeover pass, and its session relay copies no role message to a kept
lane: a frame of a role another session holds goes to the edge session as every frame does. Two
limits of edge mode follow from that, against the role takeover's promise that a session taking a
role receives what the previous holder had not read. When a claim lands at the edge, the role's
new holder does not receive the role messages its previous holder had not read: they stay on the
previous holder's own subject, which that session receives if it comes back and nothing else
reads. And a role message forwarded to an edge session that has since lost the role still reaches
that session, while a takeover pass a shared listener runs for the new holder copies it to the new
holder too, so both sessions receive it (read from the code, not run). A
delivery exception whose lane the list does not hold, such as the
report of a refused GitHub or Dispatch event a session follows, is not published: the message is
acknowledged undelivered to that session and counted on
`envoy_edge_exceptions_withheld_total{topic_prefix, reason}`.

What the lists do not hold back:

- NATS does not check the credential that a session-access request names, so the edge can ask whether any person may read any event of Dispatch's, and can report a use of any session.
  Its answer holds no content, and the subject of each request tells Dispatch that an edge asks.
- The session consumers' calls name the consumer by `*`, since each session's consumer is named
  for its session. A NATS wildcard matches a whole token and a consumer name is one token, so no
  permission can hold these calls to the edge's own consumers. The auth service denies the edge the
  [protected consumers](#permission-sets) it does not own, every other listener's durable and
  Dispatch's among them. It can create, update, delete, read, pull, pause and reset every session's
  consumer and each other consumer the inventory does not name, and a consumer it creates on any
  filter reads any stored message, another project's Dispatch event among them.
- nats-server checks a push consumer's deliver subject against no permission, only that it is not
  reserved, a `$JS.API.` subject among them, and that the stream does not carry it, and delivers
  only where a client subscribes. A delivery is sent under
  the message's own stream subject, not the deliver subject: each subscription matching the
  deliver subject receives it as a message of the stream's subject. So through a consumer it
  creates, the edge can hand any message it stored, or any message of the stream, to any
  subscriber of any subject the stream does not carry: every project's role lanes and their
  exception lanes, any reply inbox, and the agent stream subjects. A deliver subject the stream
  carries is refused as a cycle: the agent subjects, Dispatch, GitHub, Slack, Legion, Ghostwispr,
  WhatsApp and team topics, the exception lanes of the agent subjects and of team topics, the
  kept lane, the resume lane and the takeover lane.
- A push consumer delivering under `$JS.API.` is refused at its create by nats-server 2.15.4, which
  the clustered hub runs, so neither a delivery nor a heartbeat reaches the JetStream API
  (`TestAnEdgePushConsumerDeliveringOnItsAccountsJetStreamAPI`,
  `TestAPushConsumersHeartbeatAimedAtAStreamDeleteWhileAClientSubscribesIt`). A stream whose
  subjects take the deliver subject - another stream of the account, a key-value bucket's stream
  among them - stores the delivery under its stream subject, as a message of that stream and never
  as a key, and counts it toward that stream's limits; that needs some other client to subscribe
  the deliver subject. A consumer created with an idle heartbeat also sends heartbeats, empty
  status messages that carry no stored subject, to its deliver subject while a client subscribes
  it, so one aimed at a stream delete would be a request of the account's. No Envoy client
  subscribes a `$JS.API.` subject, and the edge's own grant subscribes none.
- nats-server 2.15.4 refuses a subscription to `notifications.envoy.deliver.>` under the allow
  entry `notifications.envoy.deliver.*`: it checks a subscription against the allow list as a
  filter, and that entry covers one token past the prefix, not `>`.
- Today's agent, relay and resume subjects name no project, so an edge listener can publish on
  any session's.
- Its key-value calls write every record of the eight listener buckets: interests, roles,
  sessions, known sessions, Legion agents, CI state, merge state and DPoP proofs. They include a
  consumer on each bucket's stream, which does not carry the notification subjects, so such a
  consumer can deliver a bucket's message onto the Dispatch, GitHub, Slack, Legion, team, kept,
  resume and
  takeover subjects wherever a client subscribes them: the cycle refusal above holds only for the
  notification stream's own consumers. No row creates such a consumer: this one is read from the
  server's rule above.
- Its selection bucket calls are `ListenerPermissions`' leader read
  (`$JS.API.STREAM.MSG.GET.KV_envoy_session_consumers`) and, in place of its write of every key, the
  writes of a session's record and of its own durable's: `$KV.envoy_session_consumers.*` (a session
  id is one token) and `$KV.envoy_session_consumers.durable.listener-<machine id>`. So it writes
  every session's selection record, which names the consumer a session's messages come from in the
  fresh naming mode: no reach past the consumer calls above, which already create, update and
  delete any session's consumer. It writes neither the bucket's sentinel (`envoy.bucket`), where a
  cutover marker it wrote would stop every fixed-mode listener at its next connect, nor another
  listener's durable record; ending the bucket's replay mode, which rewrites the sentinel, is the
  shared listeners' sweeps' (`natsgrant/edge_selection_test.go` holds both on a real server).

Its read is the whole bus until subjects and keys name their project, and its writes through the
consumer calls are as wide until something other than the edge creates its consumers. The auth
service answers an `edge-listener` entry of `BROKER_NATS_SERVICES` with the same set for the
projects the entry lists, and the deployment repository's hub user for an edge listener copies it
entry for entry from `packages/envoy/natsgrant/testdata/edge.golden.json`, rendered for machine `m`
and project `PRIV`. The auth service adds the protected-consumer denies to that set. The file holds
none of them and a hub adds none, so a hub user copied from it needs the deployment's own.

See the [edge grant tests](../../natsgrant/natsgrant_live_test.go),
[JetStream API boundary tests](../../natsgrant/natsgrant_jsapi_live_test.go), and
[listener integration tests](../../cmd/listener/edge_live_test.go) for the exercised cases.

### Daemon grant

`DaemonPermissions()` is the grant of a Legion daemon's dedicated NATS user. It publishes the
notification stream's info request, its stored-message get
`$JS.API.STREAM.MSG.GET.ENVOY_NOTIFICATIONS` (the read `legion state` makes of a durable consumer's
oldest waiting message where the daemon does not hold that message itself, whose time is that
consumer's lag; it reads one stored message at a time and can create, change or delete nothing), the
info, create and next-message requests of any consumer of that stream, and their acknowledgements.
The daemon also publishes its GitHub API
use to `notifications.envoy.github_rate.>`, and to no other notification subject. The notification
stream stores each message and acknowledges it on a reply inbox. The daemon subscribes to its
role-lane delivery exceptions and to reply inboxes. The set's consumer subjects are not narrowed to
its own durables, and where the set is issued or rendered it takes the denies of the
[protected consumers](#permission-sets) no daemon owns. So its seed can read, recreate and drain
every project's daemon consumers and each consumer the inventory does not name, and create a push
consumer that delivers the stream's messages to any subject, one it may not publish to included. Its `_INBOX.>` subscription receives every reply any client
on the server gets, key-value reads and watch updates included, such as the listener's
`envoy_roles` and `envoy_sessions` watchers. A `gcp:NatsHub` or `gcp:ClusteredNatsHub` user with
`daemon: true` receives this set; its seed belongs to the daemon, not to a host or session. The
set holds no consumer delete, so it cannot hold the delete a Legion daemon sends at each start
for the consumer its earlier releases made,
`$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.legion-go-<project>-dispatch-server`.
The server refuses that publish at every start of a daemon on this set: it logs
`Publish Violation - Subject "$JS.API.CONSUMER.DELETE.ENVOY_NOTIFICATIONS.legion-go-<project>-dispatch-server"`,
which an `aws:NatsService`'s `auth-error` filter counts into `AuthErrors`, and the daemon logs
`NATS refused the daemon a permission` at error and
`intake: an earlier release's durable consumer's delete was not answered in time` at warn, and
starts. A daemon user that should delete that consumer takes `permissions` in place of
`daemon: true`: this set's entries, that delete for its project, and a copy of the publish denies
that the hub renders for `daemon: true`, since the hub adds no protected-consumer deny to a
`permissions` user.

This set holds no subject of the task bucket `legion_tasks` (`packages/envoy/legiontasks`).

### ClickHouse reader grant

`ClickHousePermissions()` is the grant of the event store's NATS reader, Redpanda Connect
(`natsgrant.ClickHouse()`). It publishes, for `clickhouse-notifications` on `ENVOY_NOTIFICATIONS`
and then `clickhouse-ci` on `ENVOY_CI_EVENTS`, the durable's info
(`$JS.API.CONSUMER.INFO.<stream>.<durable>`), which the reader reads when it binds the durable, its
pull (`$JS.API.CONSUMER.MSG.NEXT.<stream>.<durable>`) and its acknowledgements
(`$JS.ACK.<stream>.<durable>.>`). It subscribes every reply inbox, `_INBOX.>`, since the reader
takes no inbox prefix of its own, and it has no deny list. It names each durable whole, so it
reads no other consumer of either stream, and it holds no consumer create, since a create carries
any filter subject in its body: the reader binds only a durable a listener or
`envoy-infra topology apply` made. Its `_INBOX.>` subscription receives every reply any client on
the server gets on nats.go's default prefix, as the daemon's does, and a client that may publish
under `_INBOX.`, as a host's sessions may, can put a message on the reader's reply subject, which
the reader would store as one its durable delivered. A `gcp:NatsHub` or `gcp:ClusteredNatsHub`
user with `clickHouse: true` receives this set; the auth service answers the reader's
broker-minted credential with the same grant. See the [ClickHouse grant test](../core/clickhouse_permissions_test.go).

### Dispatch grant

`DispatchPermissions(machineID)` is the grant of Dispatch's one NATS user, shared by
`envoy-dispatch` and the listener beside it. It adds to the base entries of
`ListenerPermissions(machineID)`, the session consumers' left out, the info,
filtered create, delete and acknowledgements of Dispatch's `delivery-events`, `delivery-jobs` and
`legion-state-events` durables (`core.DispatchDurables()`; the last is the Legion state intake's,
on every Legion daemon's state lane); the info, unfiltered create, pull and acknowledgements of
`dispatch-ci-notifications` on `ENVOY_NOTIFICATIONS`, which Dispatch creates itself, and of
`dispatch-ci` there, which a release that reads the combined lane creates; the stream info of
`ENVOY_CI_COPIES` and `ENVOY_CI_RECEIPTS` and the info, pull and acknowledgements of `dispatch-ci` and
`dispatch-ci-receipts` on them, which the topology declares and Dispatch only binds; no delete of any
of these CI durables; the info, both create forms, pull
and acknowledgements of `merge-bot-runner-events`, but no delete of that durable; the key-value
calls for `envoy_webhook_redelivery`; publication of every session's agent-stream control subject;
subscription to every session's agent-stream frames; publication and subscription on
`dispatch.rooms.>` for document-room messages and their replies under the same prefix; the
control store's two reads at its leader, `$JS.API.STREAM.INFO.ENVOY_CONTROL` and
`$JS.API.STREAM.MSG.GET.ENVOY_CONTROL`, with no direct get there; and subscription to every subject
under Dispatch's reply prefix, `_INBOX_envoy.dispatch.<machine id>` with the machine id spelled as
the listener spells it (`natsgrant.DispatchReplyPrefix`), whose `outbox` token no other grant's
allow entry reaches. A `gcp:NatsHub` user with
`dispatchMachineId`
holds it, and the hub's duplicate-durable check reserves for that user the durables
`core.DispatchReservedDurables()` lists: the three above, `dispatch-ci`, `dispatch-ci-notifications`
and `merge-bot-runner-events`.
No session shares the user, so it holds none of `SessionPermissions`: it is a direct
publish to a session's agent-stream frames, or a read of a session's relay subject, that is refused.
It also serves the [session-access service](#dispatch-session-access-service): it publishes
`_INBOX_envoy._session_access.>` and `_INBOX_envoy._session_access_edge.*.>`, and subscribes `dispatch.session-access.> dispatch-session-access`.
The co-located listener's requests need the `dispatch.session-access.v1` publication and
`_INBOX_envoy._session_access.>` subscription as well.
Both take the server's answers about the stored privacy answer under `_INBOX_envoy._privacy_answer.>`, and Dispatch alone writes `$KV.envoy_privacy_answer.session_use_floor` and subscribes `_INBOX_envoy._session_use_floor.>`.
Its publish deny removes Dispatch's lane, `notifications.dispatch.>`, GitHub's lane,
`notifications.github.>`, the CI lane, `notifications.ci.>`, and both stream barriers from the base
entries' deny; the protected families deny the barriers where the grant leaves Envoy.
Dispatch publishes events on its own lane and CI repair and replay messages on GitHub's lane.
It also denies the listener's resume lane, `notifications.envoy.resume.>`, which holds each session's
resume record: the floor its consumer starts again at. Only a listener that holds the session consumers' calls writes a record
(`bus.SessionConsumers`), and this set holds none of them, so no Dispatch path publishes there. A
user that could would write a whole record, a floor and the stream's id, which
`$JS.API.STREAM.INFO` reads. A session that comes back would then start past the messages stored
while it was away. The listener sets and `HostPermissions` keep the lane. This set keeps the kept
lane, `notifications.envoy.kept.>`, and the wake subjects, `notifications.legion.wake` and each
project's `notifications.legion.<project>.wake`, since this user publishes them.
The outbox keeps a role route's copy on the kept lane.
The listener beside `envoy-dispatch` keeps a role message with no holder there and moves the kept
lane's drain cursors.
It reports role, agent and followed-topic wakes on the shared wake subject and on the wake subject
of each wake's known project.
It uses the base entries' stored-message get to read a shared copy the stream already held before
storing that envelope as the project's copy.
It reports `listener_ready` on the shared wake subject alone.
Whatever holds its seed, `envoy-dispatch` or the listener beside it, can still read every session's
frames and send control to any session; its filtered create on `delivery-events` lets it create
that durable on any filter, so it can read any retained notification; and, since NATS checks no
push consumer's deliver subject against a grant, a consumer it creates can deliver any payload onto
a session's frames. Its `_INBOX.>` subscription, the base grant's, receives every reply any
client on the server gets, other listeners' durable push deliveries included. See the
[Dispatch grant test](../core/dispatch_permissions_live_test.go).

## Broker service identities

The auth service handles `operator`, `probe`, `jsread`, `stepdown`, `ossv-find`,
`ossv-find-consumers`, `topology`, `consumer-age`, `consumer-drill`, `capture-read`, `audit-read`,
`audit-drill`, `audit-drill-control`, `broker-wake` and `proof-frontier` entries of `BROKER_NATS_SERVICES`; on a hub with the auth callout, none of those
entries configures a static user. List `operator` and
`probe` at most once each, as `operator/-/*=<account>` and `probe/-/*=<account>`. List
`jsread/-/*=<account>` for each account the deployment's Legion pods run under, and
`stepdown/-/*=<account>` for each account the operator's step-down command runs under. List
`ossv-find/-/*=<account>` and `ossv-find-consumers/-/*=<account>` each for the one account of the
OSS Verify find-index runner and of the Job that makes its consumer. List `topology/-/*=<account>`
once for each account of the provisioning Job that runs `envoy-infra topology apply`; that account
holds no other entry for the user `service`, so the Job runs under an account of its own. List
`consumer-age/-/*=<account>` for the account of the job that measures the age of the oldest message
ClickHouse's durables have not acknowledged (`natsgrant.ConsumerAge`: those durables' infos and the
two streams' stored messages, under the inbox prefix `_INBOX_envoy._consumer_age`). List at most
one `consumer-drill/-/*=<account>` entry for the drill job, with no machine ID or project scope.
Its grant uses the inbox prefix `_INBOX_envoy._consumer_drill` and allows the job to create,
update, inspect and delete `clickhouse-drill` on `ENVOY_NOTIFICATIONS`, inspect that stream and
retrieve its stored messages. It does not allow a direct notification publish, pull, acknowledgement
or requests to manage another durable. NATS checks request subjects, not bodies: a stored-message
request can read message bodies from any project on that stream, and a create request can make
the drill consumer push copies to a subject of its choosing. Any subscriber to that subject can
receive those copies, and a stream that captures the subject can store them while a client
subscribes. Use a separate account only for the drill and remove its entry afterwards.

List `broker-wake/-/*=<account>` for each broker account that publishes wakes.
The kind takes no machine ID and only the scope `*`, and the broker refuses any other form at startup, naming `BROKER_NATS_SERVICES`.
Two broker accounts can each have an entry.
Without an entry, the auth service admits no broker wake user.
The client presents the CONNECT user `service` and its platform token.
Its grant, `natsgrant.BrokerWake()`, publishes only `notifications.envoy.brokerwake.*` and subscribes only `_INBOX_envoy._broker_wake.>`, the reply prefix `bus.BrokerWakeInbox`.
It cannot publish agent messages or notices, subscribe to its wake lane, or create or read a stream.
At either account-layout step, it sits in store-less `BROKER_WAKE` and reaches the notification stream through a same-name service import from `JETSTREAM`.
The service response carries the stream's acknowledgement to the brokers' inbox, which all entries of this kind share: each such account can hear the other's acknowledgements.
Deploy a broker that knows this kind before adding an entry, since an older broker refuses it.
The stack's notification stream must store `notifications.envoy.brokerwake.>` before a broker's wake setting goes on: neither the grant nor a rendered layout adds that subject to the stream.

`session-move/-/*=<account>` names the account of the tool that moves sessions between mail paths, as a
caller of the broker's `/v1/nats/sessions` routes. The kind has no grant, so the auth service refuses its
sign-in at the hub.

A verification workload uses `capture-read/-/*=system:serviceaccount:<namespace>:<name>`, with the CONNECT user
`capture-read`, its projected token as the password, and `_INBOX_envoy._capture_read` as the inbox
prefix. It can read `ENVOY_NOTIFICATIONS` stream info, stored messages, and the
`clickhouse-notifications` consumer's info. It cannot create or pull a consumer. Its workload
must be allowed to read message bodies from the whole notification stream. `audit-read`,
`audit-drill` and `audit-drill-control` entries are described under
[Audit reader and drills](#audit-reader-and-drills). List at most one
`proof-frontier` entry for the dedicated Kubernetes workload below. ClickHouse's NATS
reader is no entry: it presents the CONNECT user `clickhouse` and, as its password, a NATS user JWT
that the account key `BROKER_NATS_CLICKHOUSE_ISSUER` names signed, at most 30 days long, and is
answered with `natsgrant.ClickHouse`. A hub with static users admits the reader without the auth
service instead: a `gcp:NatsHub` or `gcp:ClusteredNatsHub` user with `clickHouse: true`
([The hub's users](nats-hub.md#the-hubs-users)) holds the same grant, and the reader connects
by that user's seed. The CONNECT user selects the grant for the account's
verified token: `stepdown` for a step-down entry, `capture-read` for a capture entry, `audit-drill`
or `audit-drill-control` for a drill entry of that name, and
`service` for the other service entries.

### Operator grant

Before enabling it, [audit access to the operator identity](writer-hold.md#audit-access-to-the-operator-identity).

`natsgrant.Operator(phase)` is the
deployment's one operator identity's grant, a function of the NATS writer hold's phase, which the
hold's row holds and the auth service reads at each decision. The row stands in the login's database,
which `BROKER_NATS_LOGIN_DATABASE_URL` names, or in the secrets broker's own where that is unset. Each
phase holds the one before it, and every phase subscribes `_INBOX_envoy._operator.>` alone, so an
operator connects with that inbox prefix, which sits under the one reply root `_INBOX_envoy`
(`natsgrant.ReplyRoot`), the token a render that gives JetStream its own account exports:

- `released`, no hold, and the grant whenever the auth service cannot read the row, which names no
  subject that writes: `$JS.API.INFO`; the infos of `ENVOY_NOTIFICATIONS`,
  `KV_envoy_session_consumers` and each copied bucket (`envoy_interests`, `envoy_roles`,
  `envoy_sessions`, `envoy_known_sessions`, `envoy_ci_state`); the stored-message get of
  `KV_envoy_session_consumers`, the consumer names and infos of `ENVOY_NOTIFICATIONS`, and the info
  of `ENVOY_MEASURE`. Its one backup is a records-only copy of `KV_envoy_session_consumers`, its
  messages read one by one with that get (`internal/bus/kvrecords`, format `envoy-kv-records-v1`),
  each with its sequence, subject, headers, time and data, signed with the operator's hold key. A
  restore from it writes each message again, so it cannot reproduce the stream's `last_seq`. No
  snapshot and no stream create is in `released`: nats-server checks a snapshot's deliver subject
  for its syntax alone and sends every chunk there from the stream's own sender, and a create
  carries a republish or a source of the caller's choosing, so either writes any subject, a
  protected bucket's key among them. A stream create or update reads every stream of the account
  through a source, and writes any KV bucket of the account through a RePublish whose destination
  is a KV subject: the server checks only that the destination does not loop into the stream itself
  (measured on 2.15.1 and 2.10.29 with a user holding exactly the measurement job's old grant), so
  it writes chosen self-keyed records and a bucket's sentinel. Naming
  no write subject does not keep a grant from writing:
  the boundary is one bus, a grant per connection, and, without a layout step, every client in `$G`, and any grant that
  holds a JetStream API request can have the server store a JetStream answer on any subject a
  stream in `$G` captures, by naming it as the request's reply. The writers of a bucket by design
  (today Listener, ListenerHost, Dispatch, and Host, which retires) can choose those bytes, by
  writing a key of a bucket they write and direct-getting it with that reply; Measure can copy a
  listener lease message, with its headers, onto any captured subject; Daemon can have a
  notification it may pull stored, under the notification's own subject, in any stream that
  captures the pull's reply subject. OSSVFind can do the same with a notification its durable
  admits, and ClickHouse with a notification or CI event either of its durables admits.
  Edge, which writes buckets but holds no direct get of them, can publish a notification
  and have it stored elsewhere through its pull of a consumer it is not denied, as Daemon can; OSSVFindConsumers,
  while its durable is absent, can create it as a push consumer whose deliver subject it chooses.
  ConsumerDrill can do the same on the notification stream at any time by deleting and recreating
  its own durable. Edge can create such consumers on a bucket's stream or the notification stream.
  While some client subscribes to the chosen subject, any stream capturing it stores each message
  the consumer's filters admit (`EdgePermissions`, above, says what such a delivery reaches).
  Topology can set a republish or source on the streams it creates or updates. The released
  operator grant itself can store only a server JSON document, and the held operator writes
  keys by design. BrokerWake, on a hub with no layout step, can have the stream's acknowledgement
  of its own publish, whose text it does not choose, stored under a reply subject that it names;
  from the first hold on, its account has no way to a store. Session grants hold no
  `$JS.API.` publish. So no
  record the hold trusts for completion is in NATS (the broker's cutover record in Postgres
  decides), and every reader of a bucket value decodes strictly and fails closed on a value that is
  not an exact record of its key's kind;
- `prepare`, a hold being prepared while every client is still admitted: also
  `$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.*`, which raises the consumers' inactive thresholds
  (one subject serves a consumer's create and its update, so it admits a named create too), and the
  infos of `KV_legion_agents`, `KV_envoy_dpop_proofs` and `KV_envoy_webhook_redelivery`;
- `held`, a hold set, while only the operator should be connected: also the barrier
  stream `ENVOY_HOLD_BARRIER`'s create and delete; `STREAM.LIST`, `STREAM.NAMES` and
  `CONSUMER.LIST.*`; the consumer delete on `ENVOY_NOTIFICATIONS`; the create of `ENVOY_MEASURE`;
  the session consumers' records, their bucket's create, snapshot and restore; each copied bucket's
  create, update, delete, snapshot and restore with its chunks, and its barrier key
  `$KV.<bucket>.hold.barrier.*`; the create and update of `ENVOY_NOTIFICATIONS` and the buckets
  `prepare` names; every stream's and consumer's delete; the stored-message get and the purge of
  `ENVOY_CI_COPIES`, which `envoy-dispatch ci-purge` uses, on a hub with no layout step, to inspect and then record the range
  `dispatch-ci` may still need before purging
  ([Purging the CI copy stream](nats-hub.md#purging-the-ci-copy-stream)); the snapshot and restore
  of every other protected stream; and last the publishes of the two stream barriers,
  `notifications.envoy.hold.barrier` and `notifications.envoy.mailbox.hold.barrier`, and of the
  agent-input cut, `notifications.envoy.agentinput.cut`, the stored-message get of
  `ENVOY_NOTIFICATIONS`, `$JS.API.STREAM.MSG.GET.ENVOY_NOTIFICATIONS`, with which the hold reads
  the last message of a family it moves and the storage scrub reads the stream, and the put of the
  role-lease bucket's key `$KV.envoy_role_leases.accounts.moved`, which records that a step's stores
  sit in their new accounts. Each of the operator's snapshots, and so each backup of a copied bucket, and each purge of the CI copy stream is taken under a hold.

Every phase's grant also takes the flow-control deny and the role-lease deny every grant
`natsgrant` builds takes: an explicit deny of each flow-control form of the context records and of
each role-lease key (`natsgrant.RoleLeaseKeys()`) its publish allow overlaps. Under a hold, an allow
entry that lies inside a role-lease key is the held operator's own row on that key and selects no
deny of it, while an entry wider than the key still does.

The held operator is one CONNECT user per store account under a layout step, and `service` with no
step. With no step tag on the request's server, the operator's user `service` sits in the account
`BROKER_NATS_ACCOUNT` names and holds its phase's grant, `held`'s included. Under a layout step
(the hub's `accountLayout`), `service` sits in `CLIENTS`, which holds no stream, and a row that reads
`held` gives it `prepare`'s grant; the held rows go to `operator-<account word>`
(`natscred.OperatorUserPrefix`, `notifications` for `JETSTREAM`), one user for each account the
server's step gives JetStream, which the auth service admits only while the row reads `held`, into
that account, refusing it `operator_user_not_held` otherwise. Each holds `natsgrant.OperatorHeldIn`
of the streams its account stores: every `held` entry that names one of those streams, a publish
going with the stream that captures it (the notification stream's barrier and the agent-input cut
with `ENVOY_NOTIFICATIONS`, the mailbox barrier with `ENVOY_MAILBOXES`), and the entries that name
no stream, `$JS.API.INFO`, `STREAM.LIST`, `STREAM.NAMES`, `CONSUMER.LIST.*`, `STREAM.DELETE.*` and
`CONSUMER.DELETE.*.*`, which reach that account's own store alone. Of the
[protected consumers](#permission-sets), each keeps the delete of the ones the held `service` user
does and is denied the rest. Each also holds its side of each
of the step's moves, so a store's move rows sit only with the two accounts of its move: in the
account a move takes a store out of, the store's snapshot `$JS.API.STREAM.SNAPSHOT.<store>`, the
acknowledgements of its chunks `$JS.SNAPSHOT.ACK.<store>.>` and its delete
(`natsgrant.MoveSourceRows`); in the account the move brings it into, its restore
`$JS.API.STREAM.RESTORE.<store>`, the chunks `$JS.SNAPSHOT.RESTORE.<store>.*` and its delete
(`natsgrant.MoveDestinationRows`). With no step tag, a row that reads `held` also gives `service`,
which then sits in the global account, that account's side of every carried step's moves out of it,
less what `held` already names (`natsgrant.GlobalSourceMoveRows`).

No phase names a `$SYS` subject or the retired hold bucket `KV_envoy_maintenance`. The one grant
that names a `$SYS` subject is the hold census's, `natsgrant.HoldCensus()`: publish
`$SYS.REQ.SERVER.PING.CONNZ`, `$SYS.REQ.SERVER.PING.ACCOUNTZ`, `$SYS.REQ.SERVER.PING.JSZ` and
`$SYS.REQ.SERVER.*.KICK`, and subscribe `_INBOX_envoy._hold_census.>` alone. The operator entry's
account asks for it with the CONNECT user `hold-census` (`natscred.HoldCensusUser`), which the auth
service admits only while the row reads `held`, into the system account `$SYS`, whatever the
server's step, and the auth service answers no other grant in `$SYS`. `packages/envoy/natscensus`
reads every declared server's connections and accounts through it, with two of the three `PING`
requests, `CONNZ` and `ACCOUNTZ`.

`natsgrant.HoldProbe()` is the hold probe's grant: publish and subscribe `_ENVOY_HOLD_PROBE.none`,
a subject nothing else uses, so the probe only shows whether the hub admits a connection.

### JetStream reader

`natsgrant.JSRead()` is the JetStream reader's grant, a copy, entry for entry, of the lists of the
static user `legion-jsread` the deployment repository renders today. It publishes `$JS.API.INFO`,
`$JS.API.STREAM.NAMES`, `$JS.API.STREAM.LIST`, `$JS.API.STREAM.INFO.*`, `$JS.API.CONSUMER.NAMES.*`,
`$JS.API.CONSUMER.LIST.*` and `$JS.API.CONSUMER.INFO.*.*`, and subscribes its own inbox prefix
alone, `_INBOX_legion_jsread.>` (`natsgrant.JSReadInbox`), so the reader connects with that prefix,
never `_INBOX.>`; it has no deny list. It reads no message: it holds no direct get, no
stored-message get and no consumer create. It holds no create, update, delete or purge of a stream
or consumer and publishes nothing outside the JetStream API; as every grant that holds a JetStream
API request, it can have the server publish a JetStream answer on a reply subject of its choosing
(`released`, above). A stream's info still names the stream's subjects and, asked
with a subject filter, how many stored messages each subject holds, every project's among them, so
the grant cannot be held to projects: a `jsread` entry takes no machine id and `*` alone, and the
broker refuses one with a machine id or with `-` at its start, naming the entry. No project may be
private while `BROKER_NATS_SERVICES` lists a `jsread` entry. This repository's auth service holds
no privacy rule for any kind; the rule is the deployment repository's (dispatch://INFRA-6425, R7).

The `proof-frontier` service can read Dispatch issue events for the start page. List at most one
`proof-frontier/-/EXAMPLE,SECOND=system:serviceaccount:<namespace>:<name>` entry in
`BROKER_NATS_SERVICES`. The first `-` means no machine ID. List 1–16 distinct uppercase project
keys. The scope cannot be `*`, `-`, or empty.

The grant allows consumer info, pull and acknowledgement only for `proof-frontier-dispatch-<PROJECT>`
on `ENVOY_NOTIFICATIONS`, and creates that durable only with the filter
`notifications.dispatch.issue.<PROJECT>.>` in the request subject.
It includes neither the unfiltered create nor `CONSUMER.DURABLE.CREATE`.
The broker authorizes the create subject; it creates no consumer itself.

Connect as `service` with a projected token for `BROKER_NATS_K8S_AUDIENCE` from the configured
non-default Kubernetes ServiceAccount. Set the reply prefix to `_INBOX_proof_frontier`
(`natsgrant.ProofFrontierInbox`). The grant subscribes only to `_INBOX_proof_frontier.>` and
does not allow direct publishes to notification topics.

Set the service up in this order, which also serves a project that you add later.
The entry comes first because no other grant that the auth service issues creates these durables.

1. Name each project in `BROKER_NATS_LEGION_PROJECTS` and in the entry of `BROKER_NATS_SERVICES`.
   The broker refuses to start while the first list omits a project of the entry.
2. Create each missing durable with the proof-frontier credential and a filtered request, not
   `nats consumer add`, whose stream lookup the grant does not allow:

   ```sh
   nats req --inbox-prefix _INBOX_proof_frontier '$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.proof-frontier-dispatch-<PROJECT>.notifications.dispatch.issue.<PROJECT>.>' '{"stream_name":"ENVOY_NOTIFICATIONS","config":{"durable_name":"proof-frontier-dispatch-<PROJECT>","ack_policy":"explicit","filter_subject":"notifications.dispatch.issue.<PROJECT>.>"}}'
   ```

3. Read each listed durable with the same credential.
   Its `ack_policy` must be `explicit`, and its `filter_subject` exactly
   `notifications.dispatch.issue.<PROJECT>.>`, with the same uppercase key as its name.
   The answer for a missing durable is `consumer not found`:

   ```sh
   nats req --inbox-prefix _INBOX_proof_frontier '$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.proof-frontier-dispatch-<PROJECT>' ''
   ```

4. Start the reader.

Use the grant only on a patched NATS hub. A broker built before this grant does not know the
`proof-frontier` kind and refuses to start while `BROKER_NATS_SERVICES` lists an entry of it,
naming the entry. So add the entry only once a broker with this grant is running, and remove it
before rolling back to a broker without it.

### Audit reader and drills

nats-server publishes an event on `$JS.EVENT.ADVISORY.API` for an answer of its JetStream API, a success or an error, in the account that serves the request.
It publishes none for some answers, among them a pull, a direct get, a consumer reset and a stored message that a get hands out.
`natsgrant.AuditRead()` is the grant of the reader of those events (`cmd/audit-reader/README.md`): it subscribes to that subject alone and publishes only under its own inbox prefix, `_INBOX_envoy._audit_read.>`.
The reader sends no request.
The publish entry is there because nats-server reads an empty allow list as every subject.
An event holds a request, its answer and, in most events, a client's user, host and connection name, so give `audit-read/-/*=system:serviceaccount:<namespace>:<name>` to the reader's service account alone, one that nothing else runs under.
No other grant subscribes to the subject.

`natsgrant.AuditDrill()` and `natsgrant.AuditDrillControl()` are the grants of two drills of the alert on a stream's write.
Each publishes `$JS.API.STREAM.DELETE.audit/drill` and under its own inbox prefix (`_INBOX_envoy._audit_drill`, `_INBOX_envoy._audit_drill_control`), and subscribes to that prefix alone.
nats-server refuses the stream name `audit/drill` at a create and at a restore, since it holds a path separator, so the delete changes nothing: the hub answers it with "stream not found" (10059) and publishes its audit event.
A deployment lists the control's name in the reader's set of makers and leaves the other one out, so one delete opens the alert and the other does not.
A client sends the delete as a plain request, because nats.go's `jetstream` package refuses the name before it sends the call.
Each drill has a CONNECT user of its own, the name of its kind, so the account that runs the drills can also hold a `service` and a `capture-read` entry.

Each of the three kinds takes no machine id, `*` alone as its scope, and a Kubernetes service account.
Each step of [the account layout](nats-hub.md#the-account-layout) places them in `CLIENTS`, which holds no stream, so the reader covers no step.
A broker built before these kinds refuses to start while `BROKER_NATS_SERVICES` lists one, so deploy a broker that knows them before you add an entry.

### Leader step-down

`natsgrant.StepDown()` is the leader step-down service's grant, a copy, entry for entry, of the
lists of the static user `envoy-stepdown` the deployment repository renders today. It publishes
`$JS.API.STREAM.LEADER.STEPDOWN.ENVOY_NOTIFICATIONS` and
`$JS.API.CONSUMER.LEADER.STEPDOWN.ENVOY_NOTIFICATIONS.>`, the leader step-down of the notification
stream and of any of its consumers, which moves a leadership off a server that nears its memory
kill by a brief leader election (dispatch://INFRA-5508), and subscribes its own inbox prefix alone,
`_INBOX_envoy_stepdown.>` (`natsgrant.StepDownInbox`), so the service connects with that prefix,
never `_INBOX.>`; it has no deny list. It refuses `$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS` on
purpose, so a client sends the step-down request alone, as the deployment's `hub-stepdown` command
does, and natscli's `nats stream cluster step-down`, which reads the stream's info first, is
refused. It reads no message and no other stream, and holds no create, update, delete or purge of
a stream or consumer; as every grant that holds a JetStream API request, it can have the server
publish a JetStream answer on a reply subject of its choosing (`released`, above). The
notification stream serves every project, so the grant cannot be held to projects: a `stepdown`
entry takes no machine id and `*` alone, and the broker refuses one with a machine id or with `-`
at its start, naming the entry. A client asks for a `stepdown` entry with the CONNECT user
`stepdown` (`natscred.StepDownUser`; the credential `natscred.StepDown` presents it at each
connect and each renewal probe) beside its platform token. An account can have separate
`stepdown`, `capture-read`, `audit-drill`, `audit-drill-control` and `service` entries. Each connection gets only the grant
selected by its CONNECT user. A connection gets a refusal if the account has no entry for that
user. Duplicate entries for the same account and CONNECT user are refused at broker startup.

### OSS Verify find index

`natsgrant.OSSVFind()` is the grant of the OSS Verify find-index runner, which reads GitHub push
events from the one durable consumer `ossv-find-builder` of `ENVOY_NOTIFICATIONS`
(`natsgrant.OSSVFindDurable`). It publishes
`$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.ossv-find-builder`,
`$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.ossv-find-builder` and
`$JS.ACK.ENVOY_NOTIFICATIONS.ossv-find-builder.>`, and it subscribes its own inbox prefix alone,
`_INBOX_ossv_find.>` (`natsgrant.OSSVFindInbox`), so the runner connects with the inbox prefix
`_INBOX_ossv_find`, never `_INBOX.>`; it has no deny list. It reads no other consumer, where
`Daemon()` and the listener kinds' session consumer calls reach each one that no deny protects, and
it holds no consumer create, so the runner cannot change the filters it reads through, and no
stored-message get and no direct get. nats-server checks the reply subject of a pull against no
permission, and 2.15.4, which the clustered hub runs, refuses only one under `$JS.`
(`EdgePermissions`, above), so, as `Daemon()` can, a holder can have each
notification its durable admits delivered to a subject of its choosing and stored by any stream
that captures that subject (`released`, above). So only the runner, which runs reviewed code,
holds this kind; the deployment's test Jobs hold no NATS credential, and no second durable is
named.
`natsgrant.OSSVFindConsumers()` is the grant of the Job that makes that consumer: it publishes
`$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.ossv-find-builder`, the create of the durable with its
filter subjects in the request's body, which also updates it when it exists, and
`$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.ossv-find-builder`, and it subscribes
`_INBOX_ossv_find_consumers.>` (`natsgrant.OSSVFindConsumersInbox`) alone, so the Job connects with
the inbox prefix `_INBOX_ossv_find_consumers`; it holds no next message, no acknowledgement, no
consumer delete, no stored-message get and no direct get. Each prefix is one subject token, with
no trailing dot, so neither kind's subscribe reaches the other's inbox. NATS authorizes subjects
alone, so a create's body can name any filter subject and, for a push consumer, a deliver subject
of its choosing, which nats-server checks against no permission (`EdgePermissions`, above, says
what each version does check). So while the durable does not exist (at the first
apply, or after the hub loses it), a holder of `ossv-find-consumers` can create it as a push
consumer and have every message a filter it names admits delivered to a subject of its choosing:
to its own inbox, which it reads, or to another subject, where any subscriber reads it and, while
a client subscribes it, any stream that captures that subject stores it, as the edge listener's
consumer creates can (`EdgePermissions`, above). An existing pull durable cannot become a push
consumer, but an update can set its inactive threshold, after which the server deletes it once no
client has pulled from it for that long, so a holder can bring that absence about. So the
deployment runs that kind only in the Job of its apply. Both grants name a consumer of the
notification stream, which serves every project, so neither can be held to projects: each entry
takes no machine id and `*` alone, and the broker refuses one with a machine id, with `-` or with
a list of projects at its start, naming the entry. One account is named in one of the two entries:
both are asked for by the user `service`, and two entries of one account for that user are
refused at the broker's start, naming both. A broker older than this release refuses to start on
either entry, as an entry of an unknown kind.

### Topology provisioning grant

`natsgrant.Topology()` is the provisioning grant for the [public topology table](topology.md).
The authoritative inventory is `envoy-infra topology list --json`. The grant takes its list of
stores from `topology.Declared()` and publishes
`$JS.API.INFO` and, for every declared stream (including `KV_<bucket>` and `OBJ_<bucket>`),
`$JS.API.STREAM.INFO.<name>`, `$JS.API.STREAM.CREATE.<name>` and `$JS.API.STREAM.UPDATE.<name>`
by the stream's exact name; and for each declared consumer,
`$JS.API.CONSUMER.INFO.<stream>.<durable>`, `$JS.API.CONSUMER.CREATE.<stream>.<durable>` and
`$JS.API.CONSUMER.CREATE.<stream>.<durable>.>`, the last because nats.go sends the create of a
consumer with one filter subject on the subject that ends in that filter. It subscribes its own
inbox prefix alone, `_INBOX_envoy._topology.>` (`natsgrant.TopologyInbox`, under the reply root),
so the commands connect with that prefix, never `_INBOX.>`; it has no deny list. It names no
wildcard over a stream or a consumer and nothing of `ENVOY_NOTIFICATIONS`, and it holds no pull,
no acknowledgement, no delete of a stream or a consumer, no stored-message get and no direct get.
What its names do not hold back: a stream create or update carries a configuration of the caller's
choosing, whose source or republish can read any stream of the account (`released`, above), and a
consumer create carries one too, so while a declared durable is absent a holder can create it
as a push consumer that delivers to a subject of its choosing. This applies to the intake
route durables as well as to `clickhouse-ci`. NATS does not restrict the configuration in the
request body, so only the provisioning Job's service account holds the kind and its token reaches
no serving process. On a hub without an auth callout the same reach is a static user's
long-lived seed, whose permissions are a copy of `natsgrant.Topology()`. As every grant that holds
a JetStream API request, it can have the server publish a JetStream answer on a reply subject of
its choosing (`released`, above). The table includes CI events from all projects, so the grant cannot
be held to projects: a `topology` entry takes no machine id and `*` alone, and the broker refuses
one with a machine id or with `-` at its start, naming the entry. A broker older than this release
refuses to start on a `topology` entry, as an entry of an unknown kind.

## Release and stream compatibility

A plugin release builds the sets from Envoy's names at its own commit, so a listener built from a
later commit that publishes or subscribes to a subject those names lacked needs a hub rendered by
a later release.

The listener's set covers a stream it creates, or one a listener of the same names created. A
stream an older listener created with the role lanes on it is migrated by the listener's start-up
(`packages/envoy/internal/bus/stream.go`, `migrateRoleLanesOffStream`), which lists the stream's
consumers, reads and updates every one, and purges the role lanes. The set grants none of those
calls, so on such a stream, as on a hub given a backup of one, the server refuses the migration.
Dispatch's server connects with `bus.Connect` and does not attempt the stream migration.
It does not set the stream's byte limit; `streamMaxBytes` applies only to the dispatch-listener.

## Standalone intake receiver permissions

`core.IntakeReceiverPermissions()` is the static-user form of `natsgrant.IntakeReceiver()`.
The broker's `intake-receiver` NATS service kind uses that same grant.
It publishes delivery subjects, writes body chunks and metadata, purges body objects, and reads only its stores' and route durables' configuration.
Its body-stream message-get and purge calls are stream-wide because NATS cannot scope those calls to one object's metadata.
The receiver restricts their use to its own attempt objects.
Its one subscription is `_INBOX_envoy._intake_receiver.>`.
The grant has no stream creation/update, delivery read, notification or CI-store permission.
This wrapper creates no deployment or topology. Provision the canonical `topology.Intake` stores with `envoy-infra topology apply`. For test and harness clusters, run `go run ./internal/intake/stores/testdata/provision` from `packages/envoy`.
