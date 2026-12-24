# `envoy-infra topology`

[Envoy infrastructure](../README.md)

`envoy-infra topology apply` makes the stores in `topology.Declared()` and compares
existing stores with their declared settings.
The table holds one row for every stream and bucket of the hub, each in its owner's file
(`topology/rows_<owner>.go`, intake's in `topology/intake.go`) with its owner, its writer and write
rule, whether the backup takes it and the source of its byte limit.
Its streams are `ENVOY_NOTIFICATIONS` with ClickHouse's `clickhouse-notifications`, `ENVOY_CONTROL`,
`ENVOY_MEASURE`, `ENVOY_CI_EVENTS` with `clickhouse-ci`, `ENVOY_CI_COPIES` with `dispatch-ci`,
`ENVOY_CI_RECEIPTS` with `dispatch-ci-receipts`, and `ENVOY_INTAKE_DELIVERIES` with
`envoy-intake-github` and `envoy-intake-slack`; its object store is `envoy_intake_bodies`; and its
key-value buckets are `envoy_dpop_proofs`, `legion_agents`, `legion_tasks`, `envoy_interests`,
`envoy_sessions`, `envoy_known_sessions`, `envoy_roles`, `envoy_ci_state`,
`envoy_webhook_redelivery`, `envoy_listener`, `envoy_last_seen`, `envoy_private_projects`,
`envoy_ci_evidence`, `envoy_fanout` and `envoy_fanout_liveness`.
Apply the intake rows before starting the [webhook intake receiver](../../cmd/intake-receiver/README.md).
`apply` and `check` read only the stores the table declares. They do not report, change, or
delete undeclared streams such as `ENVOY_CI_REVISIONS`. See
[the CI copy stream purge procedure](nats-hub.md#purging-the-ci-copy-stream).

`ENVOY_CONTROL` captures `notifications.envoy.control.>` for 48 hours with deletes and purges
denied and no per-message TTL. Its byte limit waits for the capacity bounds of INFRA-8632 and
INFRA-8633, so the row is unresolved: `apply` makes no such store, prints
`left stream ENVOY_CONTROL unmade: its byte limit waits for INFRA-8632's capacity bound and
INFRA-8633's capacity bound, so no apply makes it` and still exits `0`, and `check` prints the
store missing as owed. On a fixture hub, `apply --fixture-capacity ENVOY_CONTROL=<bytes>` makes
it at that byte limit with the row's other settings; the flag takes only an unresolved stream and
is never for production.

Each store `apply` makes or updates carries the table's version in `envoy.topology.version` and
the digest of its inputs in `envoy.topology.inputs`. The one input is the session bucket's age,
which `apply` and `check` read from `ENVOY_SESSION_MAX_AGE`, a positive Go duration, or `2h0m0s`
where it is unset or blank; any other value is a usage error.

`ENVOY_CI_EVENTS` carries workflow events for ClickHouse: it captures `notifications.ci.>`, where the webhook
listener stores each GitHub `workflow_job` delivery on `notifications.ci.<owner>.<repo>.workflow_job`
and each `workflow_run` delivery on `notifications.ci.<owner>.<repo>.workflow_run`, of every action,
with `ENVOY_CI_LANE=on`.
It uses limits retention, file storage, three replicas, discard new, and a 72-hour age equal to
its 72-hour duplicate window, so a reader reads up to 72 hours back and a delivery GitHub sends
again within 72 hours is stored once.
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

```sh
envoy-infra topology apply --servers nats://hub.internal.example:4222 \
  --token-file /var/run/secrets/topology/token --admit-wait 15m --placement-wait 15m
envoy-infra topology check --servers nats://hub.internal.example:4222 \
  --token-file /var/run/secrets/topology/token
envoy-infra topology list --json
```

`list --json` prints one JSON object without connecting, at the table's own inputs:
`version`, the table's version; `fileStore`, the bytes each hub member's JetStream file store
needs for the byte limits of the stores that have one, with a tenth more for Raft logs and
snapshots (`internal/topology.FileStore`; an unbounded bucket and an unresolved stream add
nothing); and `stores`, each with its `name`, `kind`, `owner`, `maxBytes`, `maxMsgs`, `maxAge`,
`replicas` and `consumers`. The `kind` is `stream`, `bucket` (key-value) or `object`; the last two
use their backing stream name, `KV_<bucket>` or `OBJ_<bucket>`.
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
It keeps the metadata keys that start `_nats.`, which the server sets itself, and a store's
identity `envoy_stream_id`, its recovery records `envoy_recovery.<stream identity>` and the
listener builds' `dispatch.stream-generation`, which no row declares.
`check` sends no create, update or delete and prints one line per difference, naming the key by its JSON name (`max_bytes`, `allow_msg_ttl`, `metadata.<key>`).
A source, mirror, republish or subject transform is a difference, and so is a key that `check` has no rule for.
Some differences are owed, and `check` prints them with `: owed, ` and the reason: a store whose
byte limit waits for its owners' bounds and is missing, and on `ENVOY_NOTIFICATIONS` each capture
and the fast batch publishes (`allow_batched`) that only the held streams update sets.

`apply` prints one line per item it creates, per key it changes and per store it leaves unmade.
It moves each differing key to its declared value, or to the server's default where the table declares none, and keeps every other key as the hub holds it.
It changes nothing when the hub matches the table and never deletes a store or consumer.
It never adds a capture or turns on fast batch publishes that only the held streams update sets,
and keeps each one a stream holds.
It gives `ENVOY_NOTIFICATIONS`, `KV_envoy_presence` and `KV_envoy_session_positions` a fresh
`envoy_stream_id` where it makes them, and once, in place, where such a store holds none,
before it makes the store's consumers; the store keeps its other settings and stored keys.
Before it makes a consumer of more than one copy, it waits until its stream's assignment has a
leader, no desired placement and every replica current.
It refuses to lower a byte limit, message limit, bucket history, age, replica count or a consumer's limit of unacknowledged deliveries.
An unlimited byte, message or age limit counts as greater than a finite one.
It also refuses a retention change, a change the server cannot make in place (turning per-message TTLs off among them) and a key that `check` has no rule for.
It prints each refusal on its own line and exits 1.

Each create or update waits at most 10 seconds for the hub's answer.
If a deadline, cancellation or connection failure leaves the outcome unknown, `apply` names the request and exits 1 without resending it.
The hub may have applied the write. Inspect the hub before you run `apply` again.
The warning can also appear if the connection closes or the caller cancels just before the client sends the request.

`apply` runs again after each pause of 1 second, a chosen length, while every failure of a run is one of three:
a stream create, or an update that raises a stream's replicas, answered `no suitable peers for placement, peer offline` (error code 10005), as a hub answers after a member's route pool registers again until that member's next STATSZ reaches the meta leader and while a member is down;
a request answered `JetStream system temporarily unavailable` (error code 10008), as a hub answers while it elects a leader, which a member that comes back after more than one election timeout makes it do;
or a read of a stream that no member answers within its bound of 5 seconds while `apply`'s own context lasts, which the same election can leave, since a member that still knows a leader and holds no assignment of the stream leaves the read to that leader.
It runs again until a run is taken or fails another way, `--placement-wait` passes, or the command gets SIGINT or SIGTERM.
It keeps no span of its own: the member's STATSZ comes when the member's load lets it, and the election ends when the members choose a leader; the topology user can read neither, nor cause the STATSZ, since its grant names no `$SYS` subject and no account but the system account imports nats-server's STATSZ ping.
It logs each such answer with the time on stderr and prints each item made once; at the bound it exits 1 with the answer, and at the signal with the answer and the cancellation.
A member that knows no leader answers a create or an update `temporarily unavailable` while the leader chosen next can still make it, so `apply` lists such an item once a later run is taken, which finds every store as declared, and leaves it out when it exits 1 unless a later run made it.
"No suitable peers" for any other reason, every other failed request, a read the signal ended, and any of the three beside another refusal end `apply` at once.

`--admit-wait <duration>` defaults to `0`.
On an authorization refusal, the command logs the refusal and its time.
With a positive wait, it retries every 10 seconds until admission or the wait expires.
At the bound it exits with the last refusal.
Any other connection error ends the command immediately, and cancellation ends an admission wait.

`--placement-wait <duration>` bounds `apply`'s wait on those answers, from its first such answer, and defaults to `0`, no bound of its own, unlike `--admit-wait`'s `0`.
With no bound, a member that stays down, or a hub that stays without a leader, holds `apply` until the command gets SIGINT or SIGTERM, so a caller that sets none needs a deadline of its own, such as a Kubernetes Job's `activeDeadlineSeconds`, which sends the command SIGTERM.
`check` refuses the flag.

If stdout cannot write an output line, the command reports the failure on stderr and keeps the exit status below.
Exit `0` means apply succeeded, leaving unmade only the stores whose byte limit is owed, or check found no difference but owed ones.
Exit `1` means drift, a refused change, a failed request or failed admission.
Exit `2` means a usage error, including both credential flags or neither credential flag.
