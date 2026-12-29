# `envoy-infra topology`

[Envoy infrastructure](../README.md)

`envoy-infra topology apply` makes the stores in `topology.Declared()` and compares
existing stores with their declared settings.
The table holds one row for every stream and bucket of the hub, each in its owner's file
(`topology/rows_<owner>.go`, intake's in `topology/intake.go`) with its owner, its writer and write
rule, whether the backup takes it and the source of its byte limit.
Its streams are `ENVOY_NOTIFICATIONS` with ClickHouse's `clickhouse-notifications`, `ENVOY_MAILBOXES`, `ENVOY_CONTROL`,
`ENVOY_MEASURE`, `ENVOY_CI_EVENTS` with `clickhouse-ci`, `ENVOY_CI_COPIES` with `dispatch-ci`,
`ENVOY_CI_RECEIPTS` with `dispatch-ci-receipts`, and `ENVOY_INTAKE_DELIVERIES` with
`envoy-intake-github` and `envoy-intake-slack`; its object store is `envoy_intake_bodies`; and its
key-value buckets are `envoy_dpop_proofs`, `legion_agents`, `legion_tasks`, `envoy_interests`,
`envoy_sessions`, `envoy_known_sessions`, `envoy_roles`, `envoy_ci_state`,
`envoy_webhook_redelivery`, `envoy_listener`, `envoy_last_seen`, `envoy_private_projects`,
`envoy_ci_evidence`, `envoy_merge_state`, `envoy_presence`, `envoy_fanout` and
`envoy_fanout_liveness`.
The merge-state and webhook redelivery rows hold the settings their owning code gives each bucket
(`mergestate.Open`: no age; `redeliver.OpenState`: an age of 72 hours), each at one value per key,
on file storage at three replicas, and a byte limit that code leaves unset. So an apply over a
bucket that code made raises its copies, stamps it and refuses the first byte limit, since no apply
lowers one.
The presence row is a bucket of one value per key, a one-hour age, file storage and three
replicas, with rollup headers refused and no subject delete marker. An apply over the bucket
nats.go makes with those settings turns its rollup headers off, stamps it, gives it a stream
identity and refuses the first byte limit. Its count is owed by INFRA-7053, so it takes the 64 MiB
floor.
Apply the intake rows before starting the [webhook intake receiver](../../cmd/intake-receiver/README.md).
`apply` and `check` read only the stores the table declares. They do not report, change, or
delete an undeclared stream. One such stream is on the table's retired list (`topology.Retired`):
`ENVOY_CI_REVISIONS`, with its durable `dispatch-ci-revisions`, which no build reads or writes. A hub
can still hold it, so the file store keeps room for it until a held run deletes it and a change of
the table takes the name off the list.
The CI evidence lane's copies and receipts use `ENVOY_CI_COPIES` and `ENVOY_CI_RECEIPTS`, and its
repair answers `ENVOY_NOTIFICATIONS`; see
[the CI copy stream purge procedure](nats-hub.md#purging-the-ci-copy-stream).

`ENVOY_CONTROL` captures `notifications.envoy.control.>` for 48 hours with deletes and purges
denied and no per-message TTL. Its byte limit waits for the capacity bounds of INFRA-8632 and
INFRA-8633, so the row is unresolved: `apply` makes no such store, prints
`left stream ENVOY_CONTROL unmade: its byte limit waits for INFRA-8632's capacity bound and
INFRA-8633's capacity bound, so no apply makes it` and still exits `0`, and `check` prints the
store missing as owed. On a fixture hub, `apply --fixture-capacity ENVOY_CONTROL=<bytes>` makes
it at that byte limit with the row's other settings; the flag takes only a stream whose byte limit
is owed and is never for production.

`ENVOY_MAILBOXES` captures `notifications.envoy.mailbox.>` for 72 hours of duplicates, with
per-message TTL, purges denied and the republish of
`notifications.envoy.mailbox.session.>` to `envoy.live.session.>`. Its byte limit waits for counts
that INFRA-7049 and INFRA-8633 owe, so the row is unresolved: `apply` makes no such store, under
the hold too, and prints it as `left stream ENVOY_MAILBOXES unmade: ...`; `check` prints it missing
as owed.

Neither `ENVOY_NOTIFICATIONS` nor `ENVOY_MAILBOXES` declares a `max_msg_size`: the hub's `max_payload` is the one bound on the size of a message.

Each store `apply` makes or updates carries the table's version in `envoy.topology.version` and
the digest of its inputs in `envoy.topology.inputs`. The one input is the session bucket's age,
which `apply` and `check` read from `ENVOY_SESSION_MAX_AGE`, a positive Go duration, or `2h0m0s`
where it is unset or blank; any other value is a usage error.

`ENVOY_CI_EVENTS` carries workflow events for ClickHouse: it captures `notifications.ci.>`, where the webhook
listener stores each GitHub `workflow_job` delivery on `notifications.ci.<owner>.<repo>.workflow_job`
and each `workflow_run` delivery on `notifications.ci.<owner>.<repo>.workflow_run`, of every action,
with `ENVOY_CI_LANE=on`.
It uses limits retention, file storage, three replicas, discard new and a 72-hour age, so a reader
reads up to 72 hours back. Its duplicate window is 6 hours: a delivery GitHub sends again within 6
hours is stored once, and a later one is stored a second time. The redelivery sweep asks for a
missed delivery every 2 minutes and waits at most an hour between two tries, so its resends come
well inside the window. The window is shorter than the age because every server keeps each id of the
window in memory (see [the hub's sizing](clustered-nats-hub.md#sizing)).
Its one declared consumer is ClickHouse's durable `clickhouse-ci`: a pull consumer of explicit
acknowledgement over `notifications.ci.>`, from the first message, replayed at once, with no
redelivery limit, at most 10,000 deliveries unacknowledged, a 60-second ack wait and no replica
count of its own, so it keeps as many copies as the stream, also on a held stream of fewer copies
than the row's.
Its byte limit is twice its input, so that ten times today's CI lane fills at most half of it:
the 72-hour population of the lane at ten times, 130,565,347 messages and 149,302,142,710 bytes,
as the CI census model gives it, which is a model and not a measurement; that is
284,772 MiB. Past it the stream refuses each new message, and only CI publications are refused.
Three replicas need a hub of three or more servers.
Until a provisioning Job runs `apply`, the webhook listener creates the stream and `clickhouse-ci`
at its start when the hub lacks them, exactly as the table declares them, and never updates either:
it logs each way a held stream or durable differs from its row and uses it as the hub holds it.

`ENVOY_CI_COPIES` holds the webhook listener's copy of each GitHub CI delivery on
`envoy.ci.copies.>`, and `ENVOY_CI_RECEIPTS` its receipt of each copy on `envoy.ci.receipts.>`.
Each uses limits retention, file storage, three replicas, discard new, no delete of one message,
an age limit of 12 hours for copies and 72 hours for receipts, and a duplicate window of 6 hours,
as `ENVOY_CI_EVENTS` has; at its byte limit it refuses new messages.
Each has one declared consumer, Dispatch's `dispatch-ci` and `dispatch-ci-receipts`: a pull
consumer of explicit acknowledgement over the stream's whole subject space, from the first
message, replayed at once, with no redelivery limit, at most 1,000 deliveries unacknowledged and a
2-minute ack wait.
Dispatch binds them and creates neither.

```sh
envoy-infra topology apply --servers nats://hub.internal.example:4222 \
  --token-file /var/run/secrets/topology/token --admit-wait 15m --placement-wait 15m
envoy-infra topology check --servers nats://hub.internal.example:4222 \
  --token-file /var/run/secrets/topology/token
envoy-infra topology list --json
```

`list --json` prints one JSON object without connecting, at the table's own inputs:
`version`, the table's version; `fileStore`, the bytes each hub member's JetStream file store
needs for the byte limits of the stores that have one and of the retired streams, with a tenth more
for Raft logs and snapshots (`internal/topology.FileStore`; an unbounded bucket and a stream whose byte limit is
owed add nothing); `retired`, each stream of the retired list with its `name`, its last `maxBytes`
and `replicas` and its `consumers`; and `stores`, which holds no retired stream, each with its `name`, `kind`, `owner`, `maxBytes`, `maxMsgs`, `maxAge`,
`replicas`, `consumers`, `subjects` and `maxMsgsPerSubject`. The `kind` is `stream`, `bucket` (key-value) or `object`; the last two
use their backing stream name, `KV_<bucket>` or `OBJ_<bucket>`.
`subjects` are the subjects the store captures: a stream's declared subjects, a bucket's
`$KV.<bucket>.>` and an object store's `$O.<bucket>.C.>` and `$O.<bucket>.M.>`.
`maxMsgsPerSubject` is a bucket's history, 1 where it sets none, and the declared
`max_msgs_per_subject` of a stream or object store, -1 where it sets none; a bucket with 1 and a
`maxAge` of `0s` keeps one version of each key forever.
Without `--json` it is a usage error.

`StaticUserCensus` of `github.com/sjawhar/envoy/staticcensus` judges the static users of one stack's
rendered `auth.conf`, and imports nothing of this module, so a caller needs no Pulumi.
The caller also gives it a family table and the subjects the stack's streams capture.
It judges each row of the table whose capture overlaps a captured subject, so a wider capture such as
`notifications.envoy.>` judges a `notifications.envoy.mailbox.>` row.
It returns each judged row's capture with each static user that can publish on it, as
`static:<name>`, or `nkey:<public nkey>` where `auth.conf` gives no name, and an error naming each
one the row does not name a writer.
Where no row is captured, it returns no row and no error.
It refuses an empty table and no captured subject.
It reads an `auth.conf` only as this module's hub components write it, since nats-server reads forms
that the census does not. It refuses a file that holds a seed or declares no user, a key that the
components do not write in each block it reads, an account whose name is not of capital letters,
digits and underscores, such as `$SYS`, and a value of another form, such as an import of a subject
with a placeholder (`$1`, `{{...}}`).
A user can publish on a subject that its publish allow reaches outside its denies, taken together,
and on one that an import carries such a publish onto: a service import of its account, onto the
imported subject, a stream import another account takes from its account, and chains of those.
A user that can publish on `_R_.>` answers the service imports other accounts take from its account,
and so can publish on every subject of those accounts.
The census does not count an answer that the server itself stores: a JetStream API request, or an
acknowledgement sent with a reply subject, can have the server store one on a captured reply subject,
whatever the user's publish deny says.
A static user whose name `auth.conf` does not give is a writer of no row. A user's name is the comment
line of one word above it, where its line is its own JSON object and nothing else, as the components
write it.
`ReleasedFamilies` of the same package returns the rows of the release's own family table
(`natsgrant.ProtectedFamilies`), to pass as that table.

For a token file, list its service identity as `topology/-/*=<account>` in `BROKER_NATS_SERVICES`.
To apply from Google Cloud, use `--google-audience <audience>` instead and list the workload's service account as `topology/-/*=google:<service account email>`.
Use the audience the broker verifies for NATS.
On a hub without an auth callout, use `--seed-file <path>` and give the seeded user a copy of `natsgrant.Topology()` as its permissions.
Choose exactly one credential flag.
`apply` and `check` use the inbox prefix `_INBOX_envoy._topology` (`natsgrant.TopologyInbox`).
`apply`, `check` and `deny-check` connect to one of the `--servers` URLs. When that connection
drops, the command exits 1 and does not connect again, to that server or to another. Only `apply`
connects again, and only after a request or a subscription its grant refuses, within
`--admit-wait` (below).

`check` reads the configuration of each declared stream and of each declared durable as nats-server returns it, and compares every key of it.
A key the table declares differs from its declared value.
Any other key differs where the hub holds a value other than the one nats-server gives a create that omits it.
It keeps the metadata keys that start `_nats.`, which the server sets itself, and a store's
identity `envoy_stream_id`, its recovery records `envoy_recovery.<stream identity>` and the
listener builds' `dispatch.stream-generation`, which no row declares.
`check` sends no create, update or delete and prints one line per difference, naming the key by its JSON name (`max_bytes`, `allow_msg_ttl`, `metadata.<key>`).
A source, mirror, subject transform or republish the row does not declare is a difference, and so is a key that `check` has no rule for; `apply` removes them, and sets a declared republish.
Some differences are owed, and `check` prints them with `: owed, ` and the reason: a store whose
byte limit waits for its owners' bounds and is missing, and on `ENVOY_NOTIFICATIONS` its two keyed
lanes, `notifications.envoy.brokerwake.>` and `notifications.envoy.notice.>`, and the fast batch
publishes (`allow_batched`) that only the held streams update sets.

`apply` prints one line per item it creates, per key it changes and per store it leaves unmade.
It moves each differing key to its declared value, or to the server's default where the table declares none, and keeps every other key as the hub holds it.
It changes nothing when the hub matches the table and never deletes a store or consumer.
It never adds a keyed lane to a stream that exists, nor turns on fast batch
publishes, which only the held streams update sets, and keeps each one a stream holds; it prints a
`left stream <name>: <key> is <held>, declared <row>: owed, <reason>` line for each owed key.
It gives each store it makes a fresh `envoy_stream_id`. It gives `ENVOY_NOTIFICATIONS` and
`KV_envoy_presence` one also where they are there without it, once, in place, before it makes the
store's consumers; the store keeps its other settings and stored keys.
Before it makes a consumer of more than one copy, it waits until its stream's assignment has a
leader, no desired placement and every replica current.
It refuses to lower a byte limit, message limit, bucket history, age, replica count or a consumer's limit of unacknowledged deliveries.
A duplicate window is none of these: it follows the row in both directions.
An unlimited byte, message or age limit counts as greater than a finite one.
It also refuses a retention change, a change the server cannot make in place (turning per-message TTLs off among them) and a key that `check` has no rule for.
The update it sends keeps the hub's value of each refused key, so the store's other keys and its consumers still apply.
A stream update the hub refuses for want of file-store room (error code 10047, or 10005 naming insufficient storage) applies none of its keys; `apply` reports the store, still makes and updates its declared consumers, and goes on to the next store.
A stream the hub refuses to make for want of that room stays unmade with its consumers; `apply` reports the store and goes on to the next one, a reserved store's first creation included.
It prints each refusal on its own line and exits 1, unless the hold applies (below), under which it exits 0 after a refusal.

`apply` never makes a bucket a listener copies (a `Copied` row: `envoy_interests`, `envoy_roles`,
`envoy_sessions`, `envoy_known_sessions` and `envoy_ci_state`), since a bucket made again, empty,
loses each write a listener acknowledged.
It updates one the hub holds as any other store, and names a missing one with its repair, applies
every other row and exits 1 under every hold value.
`ENVOY_COPIED_BUCKET_REPAIR` selects the repair the line names, the one
[the listener names](buckets.md#missing-buckets-and-replica-counts) for the same value: `create`,
plain `envoy-infra buckets create`; `restore`, [Recovery of the hub](nats-hub.md#recovery-of-the-hub);
unset, `buckets create` with `--break-glass`; any other value is a usage error.

The rows of `ENVOY_NOTIFICATIONS` and `ENVOY_MAILBOXES` are reserved.
`ENVOY_TOPOLOGY_HOLD` unset or `reserved` holds them.
For a reserved stream the hub holds, `apply` prints `held stream <name>: ...`, sends no create or
update of the stream or its consumers, makes each declared consumer the stream lacks
(`clickhouse-notifications` among them), and refuses every other difference, a raise it would make
without the hold included; it reports a missing keyed lane as owed.
A reserved stream the hub lacks it makes only before the stack's cut, where the run expects the
pre-cut grant, and only where its create captures no protected family:
its first creation, one create of the complete row but its keyed lanes, which the hub refuses where
the stream exists, so `apply` holds a stream another client made and never updates it; then a read
back compared with the row, then its declared consumers.
After the cut it refuses the missing stream and its declared consumers, naming held provisioning.
`off` holds nothing, makes no missing reserved stream and refuses it. Any other value is a usage
error.

A protected family is a family that only named writers publish and that production does not capture:
each family of `natsgrant.ProtectedFamilies` but `notifications.envoy.kept.session.>`,
`notifications.envoy.kept.daemon.>`, `notifications.envoy.kept.fence.>` and
`notifications.legion.*.wake`, which `ENVOY_NOTIFICATIONS` captures today. The mailbox streams' hold
barrier, `notifications.envoy.mailbox.hold.barrier`, is judged and named apart from their family.
This release cannot read that the auth service denies one, so it withholds each row that adds one to
its stream, by making the stream or by widening its subjects, whatever the inputs.
For a withheld row `apply` sends no create and no update of the stream, under the hold, after the cut
and under `off`.
It owes an absent stream as `waiting for the auth service`, with its declared consumers, and a
standing one's subjects and each other field its update would have set.
It refuses none of them, goes on to the next row and exits 0 for it.
Under the hold it still refuses every other difference of a standing withheld stream.
`check` prints an absent withheld stream, or a standing one's subjects, as owed and exits 0 for it;
any other difference of that stream exits 1, so a limit that drifts shows while the row waits.
A row whose stream holds each of its captures already is not withheld, and neither is one that
captures no protected family, such as `ENVOY_CI_EVENTS` or a bucket.

The deny read, which `deny-check` runs, looks for a fault in each protected family a capture adds.
It finds one where no row of the release's family table (`natsgrant.ProtectedFamilies`) covers the
family; where a builder of the release (`natsgrant.Builders`) or a static user of the hub that the
row does not name a writer can publish on the family; where an input is unset or a read of it
failed; and where the layout gate refuses.
An identity can publish on a family where a subject of the family lies in its publish allow and
outside each of its denies (`natsgrant.PassesFamily`), so several denies can cover a family that
none covers alone.
It judges the static users by the rule of `StaticUserCensus` above, so an `auth.conf` that the census refuses is a fault of every protected family.

`deny-check`, run before `apply` with the same pod input and credentials, reads the declared
stores without a write, as `apply` would find them, and runs the deny read over each protected
family a capture the run would add covers, on a stream it would make or one whose subjects its
update would set.
It prints `family <family> of stream <stream> refused: <reasons>` on stderr for a family with a
fault, and `family <family> of stream <stream>: not judged: waiting for the auth service: ...` on
stdout for any other, and exits 1 where it refused any family.
A run that adds no such capture, or whose pod input makes `apply` exit without acting, exits 0.

`apply` and `deny-check` read their pod input from the environment, and a malformed value is a
usage error:

| Variable | Values |
| --- | --- |
| `ENVOY_TOPOLOGY_AUTH_SWITCH` | `on`, `off`, `mixed`; empty or unset is no switch value |
| `ENVOY_TOPOLOGY_STAND_UP` | `1`, or unset |
| `ENVOY_TOPOLOGY_CUT_STATE` | `set` or `unset`; unset means the render predates the pod input |
| `ENVOY_TOPOLOGY_REPORT` | `<namespace>/<name>` of the record's ConfigMap, or unset; `envoy-deny-proofs` is read in its namespace |
| `ENVOY_TOPOLOGY_AUTH_GENERATIONS` | `<namespace>/<deployment>=<generation>`, comma-separated; read only with `ENVOY_TOPOLOGY_REPORT` |
| `ENVOY_TOPOLOGY_AUTH_CONF` | `<namespace>/<name>` of the ConfigMap whose key `auth.conf` holds the hub's static users, read by name; `deny-check` alone reads it, and unset is a fault of every protected family |
| `ENVOY_TOPOLOGY_ACCOUNTS_BLOCK` | `none` where the render holds no accounts block, or the 64 lowercase hex digits of the applied block, which the key `layout` of `envoy-deny-proofs` must name; `deny-check` alone judges it, and unset is a fault of every protected family |

The first rule that matches names the grant the run expects: the stand-up value, the grant of the
cut state it passes (post-cut where `set`, pre-cut where `unset`); the cut state `unset` with no
switch value, a stack with no auth callout, the pre-cut grant; the cut state `set` with no switch
value, or all three absent, none; the switch `on`, the post-cut grant; `off`, the pre-cut grant;
`mixed`, none.
A run that expects no grant exits 1 without connecting.
Its first request after admission is a create of `ENVOY_CI_EVENTS` with a body nats-server cannot
parse, so it changes nothing: a JetStream error answer shows the pre-cut grant, and the server's
permissions violation naming that subject shows the post-cut grant.
A run whose probe shows another grant, or neither within 5 seconds, or meets any other outcome,
exits 1 without acting and writes nothing.

With `ENVOY_TOPOLOGY_REPORT` set, `apply` records its run in that ConfigMap, which must exist,
through the pod's Kubernetes API access (the ServiceAccount token and CA at
`/var/run/secrets/kubernetes.io/serviceaccount/`), with a get and an update of that one ConfigMap.
Its first write, after the probe, sets `run-id`, 32 lowercase hex characters, and `digest`, the
lowercase hex SHA-256 of the bytes `list --json` prints, removes `result`, `refused`, `owed` and
`failure`, and keeps every other key.
The same write sets `job-hold`, `{"hold":"reserved"|"off","runId":...,"generations":{"<namespace>/<deployment>":<generation>}}`,
from `ENVOY_TOPOLOGY_AUTH_GENERATIONS`.
Under the stand-up input and on a stack with no callout the run writes no `job-hold`; elsewhere,
empty or missing generations write no `job-hold`, record `failed` naming the input and exit 1.
Its end write sets `result`: `passed`; `refused`, where it refused a difference, found a copied
bucket missing, or left a reserved stream absent that is not withheld; or
`failed`, where another error ended it.
`refused` lists `{"store","consumer","field","hub","row"}` for each refused difference, the field
`room` for an update or a create the hub had no room for, whose `row` is `declared` for a create, and `{"missingBucket":"<bucket>"}` for each missing
copied bucket.
`owed` lists `{"store","consumer","field","reason"}` with the reason `unresolved` (a store whose
byte limit waits), `lane key`, `held update`, `waiting for the auth service` (a withheld row's
stream or field), or `topology job` (a declared consumer of a withheld absent stream).
`failure` holds the error, with `failed` alone.
The end write is an update on the version the run read with its own run id; where another run's
id stands, the run writes nothing, and where the record changed under its own id, it writes nothing
and exits 1.

Each create or update waits at most 10 seconds for the hub's answer.
If a deadline, cancellation or connection failure leaves the outcome unknown, `apply` names the request and exits 1 without resending it.
The hub may have applied the write.
Inspect the hub before you run `apply` again.
The warning can also appear if the connection closes or the caller cancels just before the client sends the request.

`apply` runs again after each pause of 1 second, a chosen length, while every failure of a run is one of three:
a stream create, or an update that raises a stream's replicas, answered `no suitable peers for placement, peer offline` (error code 10005), as a hub answers after a member's route pool registers again until that member's next STATSZ reaches the meta leader and while a member is down;
a request answered `JetStream system temporarily unavailable` (error code 10008), as a hub answers while it elects a leader, which a member that comes back after more than one election timeout makes it do;
or a read of a stream that no member answers within its bound of 5 seconds while `apply`'s own context lasts, which the same election can leave, since a member that still knows a leader and holds no assignment of the stream leaves the read to that leader.
It runs again until a run is taken or fails another way, `--placement-wait` passes, or the command gets SIGINT or SIGTERM.
It keeps no span of its own: the member's STATSZ comes when the member's load lets it, and the election ends when the members choose a leader; the topology user can read neither, nor cause the STATSZ, since its grant names no `$SYS` subject and no account but the system account imports nats-server's STATSZ ping.
It logs each such answer with the time on stderr and prints each item made once; at the bound it exits 1 with the answer, and at the signal with the answer and the cancellation.
The hub can still make a create or an update it answered `temporarily unavailable` or `no suitable peers for placement, peer offline`: each member keeps the requests it takes in a queue with no age limit and checks that it leads the meta group only when it handles one, so the leader chosen next, or a paused member that runs again and wins an election, can make the request after another member answered it.
So `apply` lists such an item once a later run is taken, which finds every store as declared, and leaves it out when it exits 1 unless a later run made it.
A later run that changes the same key of such an item prints its own line in place of the earlier one.
"No suitable peers" for any other reason, every other failed request, a read the signal ended, and any of the three beside another refusal end `apply` at once.

`--admit-wait <duration>` defaults to `0`.
It is one bound, counted from the command's start, that covers the wait for admission and `apply`'s wait for a refused grant together.
After a refusal, each retry uses the remaining bound for credential acquisition and connection.
At the bound the command stops waiting, cancels credential reads it can interrupt, and discards late acquisition results.
Connection work and file operations it cannot interrupt may finish in the background, but the command never uses their result.
An acquisition that ends at or after the bound cannot start an apply.
The first acquisition before any refusal and the requests of an admitted connection gain no deadline from this flag.
An already-canceled caller starts no credential read or connection.
An accepted connection has no acquisition deadline, but disposing its attempt cancels its credential-reader lifetime before the replacement starts.
Disposal also closes the latest dialed socket, including a reconnect held in its TLS handshake.
Disposal joins reads whose descriptors support cancellation, including pollable non-FIFO inputs, and does not wait for opaque connection cleanup.
On an authorization refusal, the command logs the refusal and its time.
With a positive wait, it retries every 10 seconds until admission or the bound.
At the bound it exits with the last refusal.
Any other connection error ends the command immediately, and cancellation ends either wait.

The auth service answers each connection with the topology identity's grant at that moment, and a connection keeps that grant.
When the hub refuses a request or a subscription of `apply` that the grant lacks, as it does until the broker grants the identity a new row's calls, `apply` logs `<time> refused: <subject>` and closes the connection.
The command stops waiting for a refused request even when the client's cancellation cleanup is held by a reconnect, and keeps the changes completed before that refusal.
With `--admit-wait=0`, a recognized permission refusal ends `apply` even when the read also timed out; it is not retried as an unanswered read.
Each attempt keeps at most one unfinished native request; a later request waits for that slot only within its own context.
Cancellation does not join native request cleanup, and an already-entered call can still publish after a successful reconnect.
When a connection closes, the request waits within its context for earlier queued permissions callbacks before classifying the close.
With a positive wait, it connects again 10 seconds later, which takes the grant the auth service answers then, and applies again from the first row, until a run is taken or the bound passes.
At the bound it exits 1 with `grant wait of <bound> ended; last refused subject: <subject>`, and prints each change the attempts made, once.
If admission refusals consume the remaining bound after a grant refusal, the final error includes both the admission refusal and that last refused subject.
If the shared bound cancels retry acquisition, the final error names the last refusal and, after a grant refusal, the last refused subject.
Other cancellation, credential-read failures and connection errors retain their own errors instead.
With `0`, `apply` exits 1 at the first refused request or subscription, and `check` does so whatever the bound.

`--placement-wait <duration>` bounds `apply`'s wait on those answers, from its first such answer, and defaults to `0`, no bound of its own, unlike `--admit-wait`'s `0`.
With no bound, a member that stays down, or a hub that stays without a leader, holds `apply` until the command gets SIGINT or SIGTERM, so a caller that sets none needs a deadline of its own, such as a Kubernetes Job's `activeDeadlineSeconds`, which sends the command SIGTERM.
`check` refuses the flag.

If stdout cannot write an output line, the command reports the failure on stderr and keeps the exit status below.
Exit `0` means apply succeeded, leaving unmade only the stores whose byte limit is owed or whose row is withheld, or, under the hold, refusing differences; or check found no difference but owed ones; or deny-check refused no family.
Exit `1` means drift, a refused change outside the hold, a missing copied bucket, a family deny-check refuses, a failed request, record write or admission, or a run that exits without acting.
Exit `2` means a usage error, including both credential flags or neither credential flag, and a malformed pod input.
