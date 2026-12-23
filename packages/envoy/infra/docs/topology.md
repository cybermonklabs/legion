# `envoy-infra topology`

[Envoy infrastructure](../README.md)

`envoy-infra topology apply` makes the stores in `topology.Declared()` and compares
existing stores with their declared settings.
The table contains `ENVOY_CI_REVISIONS` with `dispatch-ci-revisions`, the key-value buckets `envoy_listener`, `legion_tasks` and `envoy_private_projects`, `ENVOY_MEASURE`, and `ENVOY_CI_EVENTS` with `clickhouse-ci`.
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
The revisions stream uses interest retention, file storage, three replicas and discard new.
It has no age limit: its byte limit is a capacity budget, not an expiry.
Its durable must exist before publication starts, because interest retention keeps no revision
when no consumer wants it.

`ENVOY_CI_EVENTS` is the CI lane's stream: it captures `notifications.ci.>`, where the webhook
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

```sh
envoy-infra topology apply --servers nats://hub.internal.example:4222 \
  --token-file /var/run/secrets/topology/token --admit-wait 15m --placement-wait 15m
envoy-infra topology check --servers nats://hub.internal.example:4222 \
  --token-file /var/run/secrets/topology/token
envoy-infra topology list --json
```

`list --json` prints the table as one JSON object without connecting: `version`, `inputsDigest`,
`fileStore`, the bytes each hub member's JetStream file store needs for the byte limits of the
stores that have one, with a tenth more for Raft logs and snapshots (`internal/topology.FileStore`;
an unbounded bucket adds nothing), and `stores`, each with its `name`, `kind`, `owner`,
`maxBytes`, `maxMsgs`, `maxAge`, `replicas` and `consumers`. The `kind` is `stream`, `bucket`
(key-value) or `object`; the last two use their backing stream name, `KV_<bucket>` or `OBJ_<bucket>`.
Without `--json` it is a usage error.

For a token file, list its service identity as `topology/-/*=<account>` in `BROKER_NATS_SERVICES`.
To apply from Google Cloud, use `--google-audience <audience>` instead and list the workload's
service account as `topology/-/*=google:<service account email>`. Use the audience the broker
verifies for NATS. On a hub without an auth callout, use `--seed-file <path>` and give the seeded
user a copy of `natsgrant.Topology()` as its permissions. Choose exactly one credential flag.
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
`apply` runs again after each pause of 1 second, a chosen length, while every failure of a run is one of three:
a stream create, or an update that raises a stream's replicas, answered `no suitable peers for placement, peer offline` (error code 10005), as a hub answers after a member's route pool registers again until that member's next STATSZ reaches the meta leader and while a member is down;
a request answered `JetStream system temporarily unavailable` (error code 10008), as a hub answers while it elects a leader, which a member that comes back after more than one election timeout makes it do;
or a read of a stream that no member answers within its bound of 5 seconds while `apply`'s own context lasts, which the same election can leave, since a member that still knows a leader and holds no assignment of the stream leaves the read to that leader.
It runs again until a run is taken or fails another way, `--placement-wait` passes, or the command gets SIGINT or SIGTERM.
It keeps no span of its own: the member's STATSZ comes when the member's load lets it, and the election ends when the members choose a leader; the topology user can read neither, nor cause the STATSZ, since its grant names no `$SYS` subject and no account but the system account imports nats-server's STATSZ ping.
It logs each such answer with the time on stderr and prints each item made once; at the bound it exits 1 with the answer, and at the signal with the answer and the cancellation.
A member that knows no leader answers a create or an update `temporarily unavailable` while the leader chosen next can still make it, so `apply` lists such an item once a later run is taken, which finds every store as declared, and leaves it out when it exits 1 unless a later run made it.
"No suitable peers" for any other reason, every other failed request, a read the signal ended, and any of the three beside another refusal end `apply` at once.

`apply` and `check` read `ENVOY_CONSUMER_NAMES` once.
Unset or `fixed` selects fixed names: `apply` creates each declared durable when absent.
With `fresh`, Dispatch creates its durable `dispatch-ci-revisions` under a fresh name and records
that selection, and the topology command does not create it.
`check` still compares an existing fixed-name durable.
When Dispatch's durable is absent, `check` prints one line saying it is owed to its fresh-mode
creator, Dispatch, without counting it as a difference.
Publication must wait for Dispatch's durable in this mode.
ClickHouse's durable `clickhouse-ci` keeps its declared name in either mode: `apply` creates it when
absent, and `check` counts its absence as a difference.
Any other setting value is a usage error.
A value containing an nkey seed is refused without printing the value.

`--admit-wait <duration>` defaults to `0`.
It is one bound, counted from the command's start, that covers the wait for admission and `apply`'s wait for a refused grant together.
On an authorization refusal, the command logs the refusal and its time.
With a positive wait, it retries every 10 seconds until admission or the bound.
At the bound it exits with the last refusal.
Any other connection error ends the command immediately, and cancellation ends either wait.

The auth service answers each connection with the topology identity's grant at that moment, and a connection keeps that grant.
When the hub refuses a request or a subscription of `apply` that the grant lacks, as it does until the broker grants the identity a new row's calls, `apply` logs `<time> refused: <subject>` and closes the connection.
With a positive wait, it connects again 10 seconds later, which takes the grant the auth service answers then, and applies again from the first row, until a run is taken or the bound passes.
At the bound it exits 1 with `grant wait of <bound> ended; last refused subject: <subject>`, and prints each change the attempts made, once.
If admission refusals consume the remaining bound after a grant refusal, the final error includes both the admission refusal and that last refused subject.
Cancellation, credential-read failures and other connection errors retain their own errors instead.
With `0`, `apply` exits 1 at the first refused request or subscription, and `check` does so whatever the bound.

`--placement-wait <duration>` bounds `apply`'s wait on those answers, from its first such answer, and defaults to `0`, no bound of its own, unlike `--admit-wait`'s `0`.
With no bound, a member that stays down, or a hub that stays without a leader, holds `apply` until the command gets SIGINT or SIGTERM, so a caller that sets none needs a deadline of its own, such as a Kubernetes Job's `activeDeadlineSeconds`, which sends the command SIGTERM.
`check` refuses the flag.

If stdout cannot write an output line, the command reports the failure on stderr and keeps the exit status below.
Exit `0` means apply succeeded or check found no difference.
Exit `1` means drift, a refused change, a failed request or failed admission.
Exit `2` means a usage error, including both credential flags, neither credential flag or an
invalid consumer-name mode.
