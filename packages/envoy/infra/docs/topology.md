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
`envoy_ci_evidence`, `envoy_fanout`, `envoy_fanout_liveness` and `envoy_retirements`.
Apply the intake rows before starting the [webhook intake receiver](../../cmd/intake-receiver/README.md).
`apply` and `check` read only the stores the table declares. They do not report, change, or
delete undeclared streams. See
[the CI copy stream purge procedure](nats-hub.md#purging-the-ci-copy-stream).

A stream that the table declared once and no row declares stays on its retired list
(`topology.Retired()`) while a hub can still hold it: today `ENVOY_CI_REVISIONS`, with its durable
`dispatch-ci-revisions`. `apply` and `check` leave it alone too, and each held run deletes it as it
starts ([Retired streams](../writerhold/README.md#retired-streams)). A name leaves the list by a
change of the table, once that delete is on record for every stack that held the stream.

`ENVOY_CONTROL` captures `notifications.envoy.control.>` for 48 hours with deletes and purges
denied and no per-message TTL. Its byte limit waits for the capacity bounds of INFRA-8632 and
INFRA-8633, so the row is unresolved: `apply` makes no such store, prints
`left stream ENVOY_CONTROL unmade: its byte limit waits for INFRA-8632's capacity bound and
INFRA-8633's capacity bound, so no apply makes it` and still exits `0`, and `check` prints the
store missing as owed. On a fixture hub, `apply --fixture-capacity ENVOY_CONTROL=<bytes>` makes
it at that byte limit with the row's other settings; the flag takes only a stream whose byte limit
is owed and is never for production.

`ENVOY_MAILBOXES` captures `notifications.envoy.mailbox.>` for 72 hours of duplicates, with
per-message TTL, purges denied, atomic batches and the republish of
`notifications.envoy.mailbox.session.>` to `envoy.live.session.>`. Its byte limit waits for counts
that INFRA-8633 and INFRA-8538 owe, so the row is unresolved: `apply` makes no such store, under
the hold too, and prints it as `left stream ENVOY_MAILBOXES unmade: ...`; `check` prints it missing
as owed.

`envoy_retirements` holds one key, `legacy-relay`, which records that the legacy relay is retired.
The key is written once ever, by the operator in the broker's retirement window
([Operator grant](nats-permissions.md#operator-grant)): `discard_new_per_subject` has the hub refuse
the key a second write and a delete marker from any user, and the stream takes no roll-up, delete or
purge. `apply` turns those settings on in place on a bucket that lacks them, and `check` names one
that is off.

The `max_msg_size` of `ENVOY_NOTIFICATIONS`, owed to production's measurement of its largest
retained source and at least 87,791 B, and of `ENVOY_MAILBOXES`, that source limit plus the
largest per-copy growth of a copy writer and the header its import adds
(`topology.RequestInfoHeaderMaxBytes`), makes both rows unresolved too:
`apply` makes neither, keeps the `max_msg_size` of one the hub holds and prints it owed, as
`check` does, `list --json` names it under `maxMsgSizeOwed` with its floor and the issues that owe
it, the record owes it as `unresolved`, and on a fixture hub `apply` and `deny-check` take
`--fixture-msg-size <stream>=<bytes>` for such a stream, as they take `--fixture-capacity`.

Each store `apply` makes or updates carries the table's version in `envoy.topology.version` and
the digest of its inputs in `envoy.topology.inputs`.
The table's input is the session bucket's age, a positive Go duration such as `90m`, with
`2h0m0s` as the default for an unset or blank value.
`check` reads it from `ENVOY_SESSION_MAX_AGE`.
After its grant probe, the topology Job reads the held settings from `envoy-topology-report`:
`session-max-age` is its effective age and `lanes=on` is its effective lane key.
Before a held run records them, it uses the committed age and no lane key.
The Job reads the committed settings from `ENVOY_SESSION_MAX_AGE_COMMITTED` and
`ENVOY_LANES_COMMITTED`, whose lane value is exactly `on` or unset.
Where no committed age input is passed, `ENVOY_SESSION_MAX_AGE` supplies it.
Each committed setting that differs from the held record is owed with reason `held update`,
without applying the committed setting or failing the run.
The Job never captures a keyed lane, even with the lane input `on`.
Malformed duration or lane inputs are usage errors; their values are not echoed.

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
needs for the byte limits of the stores that have one and of the retired streams, with a tenth more
for Raft logs and snapshots (`internal/topology.FileStore`; an unbounded bucket and a stream whose
byte limit is owed add nothing); `retired`, the retired list, each stream with its `name` and its
last row's `maxBytes`, `replicas` and `consumers`, `[]` where no name is left, so that a reader
sizes a hub for one and renders no fill alert for it; and `stores`, each with its `name`, `kind`, `owner`, `maxBytes`, `maxMsgs`, `maxAge`,
`replicas`, `consumers`, `subjects` and `maxMsgsPerSubject`. The `kind` is `stream`, `bucket` (key-value) or `object`; the last two
use their backing stream name, `KV_<bucket>` or `OBJ_<bucket>`.
`subjects` are the subjects the store captures: a stream's declared subjects, a bucket's
`$KV.<bucket>.>` and an object store's `$O.<bucket>.C.>` and `$O.<bucket>.M.>`.
`maxMsgsPerSubject` is a bucket's history, 1 where it sets none, and the declared
`max_msgs_per_subject` of a stream or object store, -1 where it sets none; a bucket with 1 and a
`maxAge` of `0s` keeps one version of each key forever.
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
A source, mirror, subject transform or republish the row does not declare is a difference, and so is a key that `check` has no rule for; `apply` removes them, and sets a declared republish.
Some differences are owed, and `check` prints them with `: owed, ` and the reason: a store whose
byte limit waits for its owners' bounds and is missing, and on `ENVOY_NOTIFICATIONS` its two keyed
lanes, `notifications.envoy.brokerwake.>` and `notifications.envoy.notice.>`, and the fast batch
publishes (`allow_batched`) that only the held streams update sets.
A create of `ENVOY_NOTIFICATIONS` carries its owner captures, `notifications.envoy.mark.owner.>`
and `notifications.envoy.ownerwake.>`; an existing stream that lacks one differs, and only the
held streams update adds it.

`apply` prints one line per item it creates, per key it changes and per store it leaves unmade.
It moves each differing key to its declared value, or to the server's default where the table declares none, and keeps every other key as the hub holds it.
It changes nothing when the hub matches the table and never deletes a store or consumer.
It never adds a keyed lane or an owner capture to a stream that exists, nor turns on fast batch
publishes, which only the held streams update sets, and keeps each one a stream holds; it prints a
`left stream <name>: <key> is <held>, declared <row>: owed, <reason>` line for each owed key.
It gives `ENVOY_NOTIFICATIONS`, `ENVOY_MAILBOXES`, `ENVOY_CONTROL`, `KV_envoy_fanout`,
`KV_envoy_presence` and `KV_envoy_session_positions` a fresh `envoy_stream_id` where it makes them,
and once, in place, where such a store holds none, before it makes the store's consumers; the store
keeps its other settings and stored keys.
Before it makes a consumer of more than one copy, it waits until its stream's assignment has a
leader, no desired placement and every replica current.
It refuses to lower a byte limit, message limit, bucket history, age, replica count or a consumer's limit of unacknowledged deliveries.
An unlimited byte, message or age limit counts as greater than a finite one.
It also refuses a retention change, a change the server cannot make in place (turning per-message TTLs off among them), a missing owner capture and a key that `check` has no rule for.
The update it sends keeps the hub's value of each refused key, so the store's other keys and its consumers still apply.
A stream update the hub refuses for want of file-store room (error code 10047, or 10005 naming insufficient storage) applies none of its keys; `apply` reports the store, still makes and updates its declared consumers, and goes on to the next store.
A stream the hub refuses to make for want of that room stays unmade with its consumers; `apply` reports the store and goes on to the next one, a reserved store's first creation included.
It prints each refusal on its own line and exits 1, unless the hold applies (below), under which it exits 0 after a refusal.

`apply` never makes a bucket a listener copies (a `Copied` row: `envoy_interests`, `envoy_roles`,
`envoy_sessions`, `envoy_known_sessions` and `envoy_ci_state`), since a bucket made again, empty,
loses each write a listener acknowledged.
It updates one the hub holds as any other store, and names a missing one with its repair, applies
every other row and exits 1 under every hold value.
`ENVOY_COPIED_BUCKET_REPAIR` selects the repair the line names: `create`, plain
`envoy-infra buckets create`; `restore`, the held `envoy-infra buckets restore` from a backup; unset,
the runbook's `buckets create` as a listener's NATS user, as the listener names it; any other value
is a usage error.
Under `create` or `restore`, a missing `envoy_roles` names the held
`envoy-infra buckets recreate envoy_roles` instead.

The rows of `ENVOY_NOTIFICATIONS` and `ENVOY_MAILBOXES` are reserved.
`ENVOY_TOPOLOGY_HOLD` unset or `reserved` holds them.
For a reserved stream the hub holds, `apply` prints `held stream <name>: ...`, sends no create or
update of the stream or its consumers, makes each declared consumer the stream lacks
(`clickhouse-notifications` among them), and refuses every other difference, a raise it would make
without the hold included; it reports a missing keyed lane as owed.
A reserved stream the hub lacks it makes only before the stack's cut, where the run expects the
pre-cut grant, and only once the deny read admits the protected families its create captures:
its first creation, one create of the complete row but its keyed lanes, which the hub refuses where
the stream exists, so `apply` holds a stream another client made and never updates it; then a read
back compared with the row, then its declared consumers.
Where the deny read does not admit it, `apply` makes nothing of the stream, prints the stream and
each declared consumer owed, and refuses the absent stream.
After the cut it refuses the missing stream and its declared consumers, naming held provisioning.
`off` holds nothing, makes no missing reserved stream and refuses it. Any other value is a usage
error.

The deny read judges each protected family a capture adds, the captures production does not
hold (`notifications.envoy.mailbox.>`, the private wake capture, each `notifications.envoy.`
family the table adds to `ENVOY_NOTIFICATIONS`, the old catch-up pair, `notifications.envoy.control.>`
and both hold barriers), before `apply` makes a stream whose create captures one; a create that
captures none, such as `ENVOY_CI_EVENTS` or a bucket, goes ahead whatever the inputs.
A family passes only where a row of the release's family table covers it, the auth service denies
that row's capture, and no builder of the release and no static user of the hub that the row does
not name a writer can publish on the family, compared as NATS subject wildcards; and the layout
gate passes.
A static user can publish on a subject where its publish allow minus deny reaches it, or reaches
the local subject of an import that carries the publish onto it: a service import of the user's
account, onto its subject in the exporting account and onto each subject that account's mappings
map it to; a stream import another account takes from the user's account, onto its local subject
there; and every chain of those.
A mapping of the user's own account adds nothing, since nats-server checks the allow against the
subject the mapping gives, and a token holding a placeholder (`$1`, `{{...}}`) widens its subject to
every subject from that token on.
A static user whose name `auth.conf` does not give is a writer of no row.
The release's family table is empty until `natsgrant` exports its rows, so every protected family
is refused until then.
Under `ENVOY_TOPOLOGY_DENIED_FAMILIES=wait` or `wait:cipherd`, `apply` makes no stream whose
captures need the deny read, owes it to the auth service and exits 0.
The latter state identifies the wait for cipherd's deny-read route; it is not a family name.
Every other refusal owes the stream as a deny read and exits 1.

`deny-check`, run before `apply` with the same pod input and credentials, reads the declared
stores without a write, as `apply` would find them, and judges each protected family a capture the
run would add covers, on a stream it would make or one whose subjects its update would set.
It prints `family <family> of stream <stream>: passed` or, under `wait` or `wait:cipherd`,
`...: not judged: ...` on stdout, and `family <family> of stream <stream> refused: <reasons>`
on stderr, and exits 1 where it refused any family.
A run that adds no such capture ignores an absent, empty or waiting deny input and needs no
`auth.conf` or layout read.
A run whose pod input makes `apply` exit without acting also passes.
Malformed or unsorted deny lists remain usage errors.

`StaticUserCensus` of `github.com/sjawhar/envoy/staticcensus`, a package of the Envoy module that
imports nothing of this one, so a caller needs no Pulumi, judges the static users of one
stack's rendered `auth.conf` by the same rule, over each row of a family table its caller gives
whose capture overlaps a subject the stack's streams capture, which the caller also gives, matched
as the deny read matches a capture with a family, so a wider capture such as `notifications.envoy.>`
judges a `notifications.envoy.mailbox.>` row.
It returns each judged row's capture with each static user that can publish on it, as
`static:<name>`, or `nkey:<public nkey>` where `auth.conf` gives no name, and an error naming each
one the row does not name a writer; where no row is captured, it returns no row and no error.
It refuses an empty table, no captured subject and an `auth.conf` it cannot read.
`ReleasedFamilies` of the same package returns the rows of the release's own family table, the one
the deny read judges with, to pass it as that table: no rows until `natsgrant` exports them, so the
census refuses it until then.

`apply` and `deny-check` read their pod input from the environment, and a malformed value is a
usage error:

| Variable | Values |
| --- | --- |
| `ENVOY_TOPOLOGY_AUTH_SWITCH` | `on`, `off`, `mixed`; empty or unset is no switch value |
| `ENVOY_TOPOLOGY_STAND_UP` | `1`, or unset |
| `ENVOY_TOPOLOGY_CUT_STATE` | `set` or `unset`; unset means the render predates the pod input |
| `ENVOY_TOPOLOGY_REPORT` | `<namespace>/<name>` of the record's ConfigMap, or unset; `envoy-deny-proofs` is read in its namespace |
| `ENVOY_TOPOLOGY_AUTH_GENERATIONS` | `<namespace>/<deployment>=<generation>`, comma-separated; read only with `ENVOY_TOPOLOGY_REPORT` |
| `ENVOY_TOPOLOGY_DENIED_FAMILIES` | the families every ready auth-service pod denies, sorted, comma-separated, each once; empty for none; `wait` while the render cannot read them; `wait:cipherd` while cipherd's deny-read route is unavailable; unset refuses captures needing the read |
| `ENVOY_TOPOLOGY_AUTH_CONF` | `<namespace>/<name>` of the ConfigMap whose key `auth.conf` holds the hub's static users, read by name; unset refuses every protected family |
| `ENVOY_TOPOLOGY_ACCOUNTS_BLOCK` | `none` where the render holds no accounts block, or the 64 lowercase hex digits of the applied block, which the key `layout` of `envoy-deny-proofs` must name; unset refuses every protected family |
| `ENVOY_LANES` | exactly `on`, or empty/unset; the render's effective lane input |
| `ENVOY_LANES_COMMITTED` | exactly `on`, or empty/unset; a differing recorded lane setting is owed to the held update |
| `ENVOY_SESSION_MAX_AGE` | positive Go duration, or blank/unset for `2h0m0s`; `check`'s age and the fallback committed age |
| `ENVOY_SESSION_MAX_AGE_COMMITTED` | positive Go duration, or blank for `2h0m0s`; used until a held run records `session-max-age`, then a differing value stays owed |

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
lowercase hex SHA-256 of the bytes `list --json` prints, removes `result`, `refused`, `owed`,
`failure` and `deny-input`, and keeps every other key, including `lanes` and `session-max-age`.
The same write sets `job-hold`, `{"hold":"reserved"|"off","runId":...,"generations":{"<namespace>/<deployment>":<generation>}}`,
from `ENVOY_TOPOLOGY_AUTH_GENERATIONS`.
Under the stand-up input and on a stack with no callout the run writes no `job-hold`; elsewhere,
empty or missing generations write no `job-hold`, record `failed` naming the input and exit 1.
Its end write sets `result`: `passed`; `refused`, where it refused a difference, found a copied
bucket missing, or left a reserved stream absent, a deny read's refusal and a wait included; or
`failed`, where another error ended it.
`refused` lists `{"store","consumer","field","hub","row"}` for each refused difference, the field
`room` for an update or a create the hub had no room for, whose `row` is `declared` for a create, and `{"missingBucket":"<bucket>"}` for each missing
copied bucket.
`owed` lists `{"store","consumer","field","reason"}` with the reason `unresolved` (a store whose
byte limit or `max_msg_size` waits), `lane key`, `held update`, `waiting for the auth service` or `deny read` (a
stream the deny read did not admit), or `topology job` (a declared consumer of such a stream).
`failure` holds the error, with `failed` alone.
The end write also sets `deny-input` to `wait`, `wait:cipherd` or `list` for the input used by
a protected capture's deny read, or `none` when no protected capture needed that read.
An empty or absent family list that refuses a capture is recorded as `list`.
The end write uses `infra/topologyrecord.Run.End`: it is conditional on the resource version
read with its own run id.
Where another run's id stands, it writes nothing, including no `deny-input`.
An overtaken update reads again and retries, up to five tries, while its own id still stands;
the first write retries regardless of the previous run's id.
An update overtaken on every try fails the run.
Job writes preserve the held run's `lanes` and `session-max-age`, including when a held write
overtakes a Job write.

The record's other writer is a held run, a `streams update` inside a writer hold, which records
through `StartHeld` and `Held.End` of `infra/topologyrecord`, the package `apply` records through.
It uses the held command's own Kubernetes client, from the pod's ServiceAccount or `KUBECONFIG`,
with the same get and update.
It writes `run-id`, `digest`, `result`, `refused`, `owed` and `failure` as `apply` does, and keeps
every other key, `job-hold` among them.
Its end write also sets two keys that `apply` keeps and never writes: `lanes`, `on` where the run
was given `--lanes`, and `session-max-age`, the session bucket's age the run applied, a Go duration
such as `2h0m0s`.
An end that failed sets neither, a run without `--lanes` leaves `lanes` as it is, and one that
applied no age leaves `session-max-age` as it is.
Each update of either writer names the resource version it read, so the API server refuses one that
another write overtook, and no write drops a key the other writer set since that read.
A held run then reads the record and writes again, within the same five tries as `apply`, at its
first write and at its end.
Where another run's id stands at its end, it writes `lanes` and `session-max-age` alone.
An end that did not fail is written only while the run's own hold stands, which each try reads from
the hold's row after it reads the record: held, under the run's hold id.
Under another hold, on a released row and on a row it cannot read, the run writes nothing and fails,
so a held run whose hold was ended for it puts no older age over a later run's.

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
Exit `0` means apply succeeded, leaving unmade only the stores whose byte limit or `max_msg_size` is owed or a stream whose deny read waits, or, under the hold, refusing differences; or check found no difference but owed ones; or deny-check refused no family.
Exit `1` means drift, a refused change outside the hold, a missing copied bucket, a deny read's refusal, a failed request, record write or admission, or a run that exits without acting.
Exit `2` means a usage error, including both credential flags or neither credential flag, and a malformed pod input.
