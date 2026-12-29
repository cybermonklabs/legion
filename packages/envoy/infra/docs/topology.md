# `envoy-infra topology`

[Envoy infrastructure](../README.md)

`envoy-infra topology apply` makes the stores in `topology.Declared()` and compares
existing stores with their declared settings.
The table contains the key-value buckets `envoy_listener`, `legion_tasks`, `envoy_private_projects`, `envoy_privacy_answer` and `envoy_waiting_items`, `ENVOY_MEASURE`, `ENVOY_CI_EVENTS` with `clickhouse-ci`, `ENVOY_CI_COPIES` with `dispatch-ci`, and `ENVOY_CI_RECEIPTS` with `dispatch-ci-receipts`.
It also contains `ENVOY_INTAKE_DELIVERIES` with `envoy-intake-github` and `envoy-intake-slack`, and the object store `envoy_intake_bodies`.
Apply these intake rows before starting the [webhook intake receiver](../../cmd/intake-receiver/README.md).
After them come the buckets `envoy_merge_state` and `envoy_webhook_redelivery`, and `KV_envoy_presence`, the stream of the bucket `envoy_presence`.
The merge-state and webhook redelivery rows hold the settings their owning code gives each bucket
(`mergestate.Open`: no age; `redeliver.OpenState`: an age of 72 hours), each at one value per key,
on file storage at three replicas, so an apply over a bucket that code made raises its copies and
changes nothing else.
The presence row is the stream of a bucket of one value per key, a one-hour age, file storage and
three replicas, with rollup headers refused and no subject delete marker; a client opens it as the
bucket `envoy_presence`, and an apply over the bucket nats.go makes with those settings turns its
rollup headers off and changes nothing else.
None of the three has a byte limit.
`apply` and `check` read only the stores the table declares.
They do not report, change, or delete undeclared streams such as `ENVOY_CI_REVISIONS`.
The CI evidence lane's copies and receipts use `ENVOY_CI_COPIES` and `ENVOY_CI_RECEIPTS`, and its
repair answers `ENVOY_NOTIFICATIONS`; see
[the CI copy stream purge procedure](nats-hub.md#purging-the-ci-copy-stream).

`envoy_privacy_answer` holds Dispatch's deployment-wide `answer` key with no expiry.
Of all grants, only Dispatch's publishes that key, and every listener's grant reads it from the stream leader.
Before the hub is split into accounts, a listener or a host user can have the server store a value there: see [Dispatch session-access service](nats-permissions.md#dispatch-session-access-service).
It is separate from `envoy_private_projects`, whose sync deletes each key that names no private project.
[Stored privacy answer](../../deploy/README.md#stored-privacy-answer) says when to apply it.

## Waiting items

`envoy_waiting_items` holds items whose receivers a listener cannot judge while a session-access answer is missing.
No listener in this build uses it.
Its backing stream, `KV_envoy_waiting_items`, captures `$KV.envoy_waiting_items.>`, with one message per subject.
It uses limits retention, file storage and three replicas, like its neighbouring stores.
It has no age limit and a byte limit of 4 GiB (`4294967296`).
At the measured notification rate of 16,823 bytes a second, that is about three days of the whole stream's traffic.
Actual capacity depends on the stored envelopes, keys and headers.
The byte limit bounds disk use, not how long an item may wait.

The stream refuses new messages when full, and refuses another message on an occupied subject even without a create header.
It never evicts an older item to admit a new one.
Rollups, stream purges, per-message expiry and direct gets are disabled.
Deleting one message by sequence is allowed.
An acknowledgement of the source item must follow a confirmed store, never precede it.
A full store is a delivery incident: restore access answers and let the listener drain it.
Do not purge it to silence the alarm.

The listener opens the existing bucket and uses `Create` with a deterministic opaque key for each item and receiver.
A repeat returns `nats.ErrKeyExists` without replacing the item.
An occupied key cannot be changed with `Put` or `Update`.
Read with `Get`, which uses the stream leader because direct gets are disabled.
List subjects with `STREAM.INFO` and a subject filter, reading every page.
Delete with `STREAM.MSG.DELETE` at the entry's revision.
Do not use KV `Delete` or `Purge`: those write markers or rollups rather than physically deleting the item.
The key contains no person, project or item text, since a metadata reader can list it.
Use the dedicated [waiting-items reply prefix](nats-permissions.md#waiting-items-store) for every request.

At the first account-layout step the stream sits in `JETSTREAM`.
At containment it sits in `STORE`.
`CLIENTS` imports its key publishes, info, leader reads and single-message deletes under their original subjects.
The listener's grant adds no consumer, direct-get or stream-management permission.

Before applying, compare `envoy-infra topology list --json`'s `fileStore` with each server's available JetStream file store.
This row adds 4 GiB per replica, plus the topology calculator's ten percent allowance.
Grow the deployment's file-store limit and disks first when needed.
Three replicas require three servers.
See [waiting-items monitoring](nats-hub.md#waiting-items-monitoring) and the [rollout order](../../deploy/README.md#waiting-items-store).

## CI event stores

`ENVOY_CI_EVENTS` carries workflow events for ClickHouse: it captures `notifications.ci.>`, where the webhook
listener stores each GitHub `workflow_job` delivery on `notifications.ci.<owner>.<repo>.workflow_job`
and each `workflow_run` delivery on `notifications.ci.<owner>.<repo>.workflow_run`, of every action,
with `ENVOY_CI_LANE=on`.
It uses limits retention, file storage, three replicas, discard old, a 72-hour age and a 2-minute
duplicate window, so a reader reads up to 72 hours back.
Its one declared consumer is ClickHouse's durable `clickhouse-ci`: a pull consumer of explicit
acknowledgement over `notifications.ci.>`, from the first message, replayed at once, with no
redelivery limit, at most 10,000 deliveries unacknowledged, a 60-second ack wait and no replica
count of its own, so it keeps as many copies as the stream, also on a held stream of fewer copies
than the row's.
Its byte limit is summed over the two kinds: 72 hours of each kind's busiest-hour deliveries at
that kind's message size, at 70%, from the readings `workflow_job.rate`, `workflow_job.size`,
`workflow_run.rate` and `workflow_run.size` in `topology/testdata/ci-events-readings.json`; past it
the oldest messages are dropped, sooner where the messages run larger than those readings or the
rates higher.
Three replicas need a hub of three or more servers.
Until a provisioning Job runs `apply`, the webhook listener creates the stream and `clickhouse-ci`
at its start when the hub lacks them, exactly as the table declares them, and never updates either:
it logs each way a held stream or durable differs from its row and uses it as the hub holds it.

`ENVOY_CI_COPIES` holds the webhook listener's copy of each GitHub CI delivery on
`envoy.ci.copies.>`, and `ENVOY_CI_RECEIPTS` its receipt of each copy on `envoy.ci.receipts.>`.
Each uses limits retention, file storage, three replicas, discard new, no delete of one message,
and an age limit and duplicate window of 12 hours for copies and 72 hours for receipts; at its byte
limit it refuses new messages.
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

`list --json` prints one JSON object without connecting:
`fileStore`, the bytes each hub member's JetStream file store needs for the byte limits of the
stores that have one, with a tenth more for Raft logs and snapshots (`internal/topology.FileStore`;
an unbounded bucket adds nothing), and `stores`, each with its `name`, `kind`, `owner`,
`maxBytes`, `maxMsgs`, `maxAge`, `replicas` and `consumers`.
The `kind` is `stream`, `bucket` (key-value) or `object`; the last two use their backing stream name, `KV_<bucket>` or `OBJ_<bucket>`.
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

`check` reads the configuration of each declared stream and of each declared durable as nats-server returns it, and compares every key of it.
A key the table declares differs from its declared value.
Any other key differs where the hub holds a value other than the one nats-server gives a create that omits it.
The only keys it skips are the metadata keys that start `_nats.`, which the server sets itself.
`check` sends no create, update or delete and prints one line per difference, naming the key by its JSON name (`max_bytes`, `allow_msg_ttl`, `metadata.<key>`).
A source, mirror, republish or subject transform is a difference, and so is a key that `check` has no rule for.

`apply` prints one line per item it creates and per key it changes.
It moves each differing key to its declared value, or to the server's default where the table declares none, and keeps every other key as the hub holds it.
It changes nothing when the hub matches the table and never deletes a store or consumer.
It refuses to lower a byte limit, message limit, bucket history, age, replica count or a consumer's limit of unacknowledged deliveries.
An unlimited byte, message or age limit counts as greater than a finite one.
It also refuses a retention change, a change the server cannot make in place (turning per-message TTLs off among them) and a key that `check` has no rule for.
It prints each refusal on its own line and exits 1.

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
Exit `0` means apply succeeded or check found no difference.
Exit `1` means drift, a refused change, a failed request or failed admission.
Exit `2` means a usage error, including both credential flags or neither credential flag.
