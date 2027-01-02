# `envoy-infra buckets`

[Envoy infrastructure](../README.md)

`envoy-infra buckets` manages the operator-provisioned key-value buckets listed in `bus.CopiedBuckets`.
For a replacement, the writer hold covers every `envoy-listener` in the deployment and every `envoy-dispatch` when the replacement includes `envoy_ci_state`.
The `check` command looks for the same writers before a restore.
`create` can run while writers serve because it makes only absent buckets.

See [first deployment, replacement and restore](#first-deployment-replacement-and-restore) for
the operator steps and [missing buckets](#missing-buckets-and-replica-counts) for listener symptoms.

`recreate` refuses before it reads any argument. It exits 1 with a refusal naming the writer hold,
`envoy-infra hold`. It connects to nothing, runs no kubectl, ssh or sh, and deletes nothing.
No reading of pods, processes or connections proves that no writer runs: a writer can connect,
write and leave between two reads; the hub's `auth.conf` shows neither the grants each server
has loaded nor the auth service's per-connection decisions; and a server-side writer (a stream
source, a republish, a push consumer) needs no connection. Do not substitute `nats kv rm` or
`nats stream rm` for a verified writer hold.

**The check is best effort.** Every `check` prints so first, on standard error. A writer gets past
it three ways: a host or dev box you do not name, a binary renamed to a name the check does not
know, and a restore after `check` that nothing holds. So before every `check`, stop every listener
of the deployment (and every envoy-dispatch, for `envoy_ci_state`) and confirm on each host that it
has ended; the check confirms what you did, and does not replace it. `create` needs no listener
stopped and prints no warning.

```sh
NATS_NKEY_SEED_FILE=buckets.seed envoy-infra buckets create --nats nats://<hub>:4222 --replicas 3
NATS_NKEY_SEED_FILE=buckets.seed envoy-infra buckets check --nats nats://<hub>:4222 --host <machine>
```

<a name="the-bucket-operators-grant"></a>

The command reaches a hub on another machine: it sets `ENVOY_ALLOW_REMOTE_NATS=1` for its own
connection, as `--nats` names the hub. It takes its replies under `--inbox-prefix`, by default
`_INBOX_envoy_buckets`, the buckets user's. A listener's user subscribes `_INBOX.>` and not that
prefix, so it runs the command with `--inbox-prefix _INBOX.`, as a Job running as the
clustered hub's `gke` user does, or with `create --break-glass`
([Until the cutover](#until-the-cutover-create---break-glass)). The buckets user is granted exactly
what the command and the restore after `check` send, and nothing more (`buckets.Grant`):

- publish `$JS.API.INFO` (`create` reads the account's JetStream info before each create),
  `$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS` (every connection reads it, and `--first-deployment`
  again), and for each operator-managed bucket `<B>`: `$JS.API.STREAM.INFO.KV_<B>` and
  `$JS.API.STREAM.CREATE.KV_<B>`, and for the restore after `check`, run as the same user
  (`nats stream restore --inbox-prefix=_INBOX_envoy_buckets`), `$JS.API.STREAM.RESTORE.KV_<B>`
  and `$JS.SNAPSHOT.RESTORE.KV_<B>.*`. No stream update and no stream delete: `create` raises and
  changes no bucket, and `recreate` refuses before it connects;
- subscribe `_INBOX_envoy_buckets.>` alone, the prefix its replies take: a user that subscribes
  `_INBOX.>` receives every other client's replies, sessions' push deliveries among them.

This static user lasts until the cutover to the auth service's callout, which replaces it.

Under the callout, the command signs in as the buckets service and holds no seed.
`--token-file FILE` presents the token that the file holds, as user `service`, and reads the file again at each login,
so a sidecar that renames a renewed token into place, such as an AWS role token writer, keeps it signed in.
`--google-audience AUDIENCE` presents this machine's Google identity token for that audience instead.
The auth service decides the grant from the token's account.
It admits the buckets service only where `BROKER_NATS_SERVICES` lists a `buckets/-/*=<account>` entry for that account,
which needs a broker release that has the `buckets` service kind;
an older broker refuses the token, and the command then exits 1 with the server's authorization refusal.
Give one of the two flags, with no NATS credential variable in the environment
(`NATS_NKEY_SEED_FILE`, `NATS_NKEY_SEED`, `NATS_SERVICE_TOKEN_FILE` or `NATS_SERVICE_GOOGLE_AUDIENCE`), no `--break-glass`
and no user name or password in the `--nats` URL, which the NATS client would present in place of the token:
the command refuses a second identity with exit 2 and reads no token.
It also refuses with exit 2 a `--token-file` that names no regular file, such as a named pipe, whose read can wait without end,
and it checks the form of the `--nats` URL before it reads a token.
The first login presents the token that this check read.
A later login reads the token again; where that read fails, or the file is then no regular file,
the command sends the hub no login at all, not one with an empty password, and tries again at the next reconnect.
The token goes to the hub as the NATS password.
Over `nats://` it crosses the network in clear text,
so give a `tls://` URL where the hub serves TLS,
or keep the path on a network that no one else reads, such as the pod network of one cluster or a tailnet.
Whoever reads the token can sign in as the buckets service until the token expires.

```sh
envoy-infra buckets create --nats nats://<hub>:4222 --replicas 3 --token-file /run/envoy/nats-token
```

`create` makes every absent operator-managed bucket (or each `--bucket`), at `--replicas` copies or
else `ENVOY_NATS_REPLICAS` (each 1 to 5, and refused with exit 2 outside it), with the bucket's
own configuration: `bus.CopiedBucketConfig` (`packages/envoy/internal/bus/stream.go`), the
configuration the listeners' bus declares for it - file storage, one value a key, and the session
bucket's 2 hours, the known sessions' 30 days and the CI state's 7 days of age. It reads each
named bucket first, and changes no bucket that is there, so it can run again:

- a bucket there at those copies with that configuration is present: the run prints
  `<bucket> present at <n> copies with its own configuration: left as it is` and exits 0;
- a bucket there at other copies, or with any other field of its stream than its create makes
  (another history, age, storage, size limit or discard policy, rollups refused, deletes allowed,
  a cap on its messages or consumers, a sealed stream, writes persisted asynchronously, a mirror,
  a source or a republish, among others), refuses the run with exit 1, naming each difference
  (`differs: KV_<bucket>: replicas 1, want 3`), and nothing is created, the absent buckets
  included. It is compared with the stream nats.go's create makes of the bucket's configuration
  (`bus.CopiedBucketStreamConfig`), field by field, both read as the server answers a stream's
  configuration (`bus.ServedStreamConfig`): every field nats-server 2.15 answers, `persist_mode`,
  `allow_atomic` and the other fields nats.go's legacy configuration drops among them. A field
  this build's nats.go does not hold, as a newer server can answer, fails the read naming it. Two
  values are not compared: the session bucket's age, which the listeners set from
  `ENVOY_SESSION_MAX_AGE` on the running bucket, and the metadata nats-server writes on every
  stream itself (its `_nats.` keys);
- a read the server does not answer fails the run with exit 1, and nothing is created;
- a connection that reports no server version, as one that is not connected does, refuses the run
  with exit 1 before any read (`refused: the connection reports no server version`), and nothing
  is created: each bucket is judged against the stream its create makes on the hub's version, and
  nats.go reads no version as a server too old for a bucket. A connection that drops during a
  create, and is reconnecting when the create reads the version again (before it sends anything,
  and after the account's JetStream info, where nats.go reads it for the stream's discard policy),
  refuses the run the same way. Each of those reads is before every
  send of that call, so the line names the bucket it did not create. It says the bucket **may have
  been created** instead when a `STREAM.CREATE` of this create did go out and its answer was never
  read: a create the server leaves unanswered is sent again, and the send after it can end at its
  first version read while the first send lands. Run `create` again either way: it reads what the
  hub holds.

For each absent bucket, the run sends a create with no writer proof
(`bus.CreateMissingCopiedBucket`). Where a JetStream cluster answers it with `did_create`, the run
prints `created <bucket> (<n> copies)`. A successful cluster reply without `did_create` includes
the existing stream's configuration. The run compares that configuration without another request.
If it matches, the run exits 0; if it differs, it exits 1 and names each difference. With no lost
create answer, the present line is `<bucket>
present at <n> copies with its own configuration, made by another client after the read: left as
it is`. After a lost create answer, the run does not say who made the bucket: its own create may
have made it. The run reads the configuration separately when the create's own lookup finds it,
or when the server answers "stream name already in use". A standalone server answers two equal
creates the same, so there the run prints
`created <bucket> (<n> copies), unless another client created it at the same moment`.

The create never raises or changes a bucket. It sends no stream update even when the server
answers "stream name already in use", where nats.go's own create updates a stream that differs
only in its discard policy and direct get. That is what lets a provisioning step that runs on
every start, such as the single-node compose file's `buckets` service, and a Job that runs on
every apply run beside the listeners they provision. `create` takes none of the proof's flags
below, and refuses each with exit 2: it would check nothing with them.

A read or a create the server refuses under the run's grant (`Permissions Violation for Publish`)
is sent again every 5 seconds, for up to 180 seconds from the run's start, and only then fails the
run with exit 1, naming the request and the refusal. A grant just applied reaches a hub when its
configuration reloader reloads `auth.conf`, which the apply that made it cannot see, so a run
right after that apply can be refused for a while; a refused request changes nothing. The run
says so once, on standard error, at the first refusal of each request, and its connection logs
no line for each refused send.

An interrupt or SIGTERM stops `create` where it is, its wait included: it exits 1 with
`envoy-infra buckets create: stopped: <the signal>; it starts no create after this, but one it had
sent may still land: run create again to see what the hub holds`, and starts no create after it. A
`STREAM.CREATE` it had already sent when the signal came is not called back: the hub still
applies it, so the bucket the run was on may be there although no `created` line names it. Run
`create` again to see what the hub holds: that bucket is then present, or absent and made. A bucket
a `created` line above names stays.

## Check that writers have stopped

`check` takes the check and changes nothing, for a step another tool makes, such as a `nats stream
restore`. It needs an inventory of every place a writer runs, and refuses with exit 2 without one:

- `--kube-context <ctx>`, once for each cluster (an empty value is kubectl's current context): no
  pod the API lists, in any namespace, runs a container named `listener` or `envoy-listener` (or
  `envoy-dispatch`) that has not terminated, and no node's kubelet runtime list
  (`/api/v1/nodes/<node>/proxy/runningpods/`) holds one, since a pod deleted with `--force` keeps
  its containers running after the API forgets it. A node whose runtime list does not answer
  blocks, and so does an empty node list.
- `--host <target>`, once for each machine, through `ssh -o BatchMode=yes` (`--ssh <program>`
  names another program taking ssh's arguments, such as a wrapper over SSM): no process on the
  machine runs under a name this repository runs a writer as - `envoy-listener`, `listener`, the
  held-port wrapper's `envoy-listener-heldport` (or, for `envoy_ci_state`, `envoy-dispatch`,
  `dispatch` and `dispatch-<build>`) - read from each `/proc/<pid>/comm`. An unreachable machine
  blocks, and so does a query that did not run to its end or read no process. A dev box whose
  listener connects to the hub is such a machine.
- `--this-machine`, the machine the command runs on: the same query as `--host`, run here through
  `sh -c` with no ssh, judged as a host's, and its blockers name `this machine`. In a container it
  reads only the processes of the container's PID namespace, so give the container the machine's
  (`docker run --pid host`, compose's `pid: host`); without it the query reads the container's own
  processes, finds no listener among them and passes, proving nothing.
- `--connz <url>`, a hub server's monitoring URL, adds to the check: each page of its
  `/connz?auth=true` is read, and an open connection named `envoy-role-lane` (every listener opens
  one) or `envoy-session-consumers` (or `dispatch`) blocks. An empty census proves nothing absent: a
  frozen process holds no connection.
- `--first-deployment` adds that the server holds no `ENVOY_NOTIFICATIONS` stream and none of the
  buckets. It replaces none of the inventory: an empty server is no proof that no writer runs.

Each kubectl and ssh call has a one-minute bound (kubectl's own `--request-timeout=45s` within
it where the call names a context), and a call that does not finish blocks. Each blocker is printed with what it found and the
command exits 1. A refusal changes nothing. A check that holds prints what it read: the nodes and
machines it checked and how many processes it read.

A usage error exits 2 and echoes no word the command could not read, since an nkey seed may have
been pasted there: a stray argument is named by its position (`word 6 after "buckets"`), a value
its flag cannot parse by the flag, and an unknown flag not at all. A flag value that holds an nkey
seed is refused the same way, naming the flag, before anything reads it.

### Until the cutover: `create --break-glass`

Until the auth service's cutover admits an operator identity, an operator without a buckets-user
credential can create a missing copied bucket with `--break-glass`.
It needs the NATS credential of a listener of that same hub, with the bucket's create grant.
Read the seed of that hub's listener `<listener>` from its secret, `<listener-seed-secret>`, for
that run alone, through a pipe, and never write it to disk.
Use that hub's address for `<hub>` below:

```sh
NATS_NKEY_SEED_FILE=<(gcloud secrets versions access latest --secret=<listener-seed-secret> \
    --project=<the deployment's project>) \
  envoy-infra buckets create --break-glass --operator <you> --bucket envoy_sessions \
  --nats nats://<hub>:4222
```

It is `create` with another credential: each `--bucket` is judged and made as `create` does, at
`--replicas` or `ENVOY_NATS_REPLICAS` copies (set it to the deployment's count, 3 on a clustered
hub), present when it is there with its own configuration and refused naming each difference when
it is there with another, and nothing is updated or deleted. Besides:

- it takes its replies on the default `_INBOX.` prefix, which a listener's user may receive on;
- it logs one line to standard error before each create, naming the operator (`--operator`,
  required), the hub, the bucket and `break-glass`;
- it is refused with `check`, beside `--inbox-prefix` (it takes `_INBOX.` already), and without a
  `--bucket`.

## Missing buckets and replica counts

The shared listener creates the `ENVOY_NOTIFICATIONS` stream when it starts.
It creates it at the deployment's replica count, `ENVOY_NATS_REPLICAS` (1 to 5, default 1).
It raises the stream and each bucket it finds with fewer copies, at start and every 30 seconds after.
A listener with `ENVOY_STREAMS_OPERATOR_MADE=1` creates and raises none of them: the hub's session listener, which runs without it, makes the stream.
Give every shared listener the same count.
JetStream's stream update has no compare-and-swap, so a concurrent start can write back the count it read before another listener raised it.
Dispatch requires the notification stream to be provisioned and uses `ENVOY_NATS_REPLICAS` only for its webhook redelivery bucket.
More than one replica requires clustered NATS.
Use `aws:NatsService` with three members or `gcp:ClusteredNatsHub`.
On a single server, the listener stays unready and logs `start refused by the NATS cluster's state; retrying` with the requested replica count.

The operator-managed key-value buckets are `envoy_interests`, `envoy_roles`, `envoy_sessions`, `envoy_known_sessions`, and `envoy_ci_state`.
Deployments with automatic provisioning run `envoy-infra buckets create` before starting the listener.
For other deployments, run the command as described under [first deployment](#first-deployment-replacement-and-restore).
Deleting a bucket loses the writes it acknowledged.
A listener can serve without `envoy_known_sessions`.
Missing required buckets affect startup, writes, and health checks.

- a start waits for each missing required bucket with every route answering 503.
  A read the grant refuses waits out the shared backoff before the listener asks again.
  A read that fails for another reason holds that turn and is made again on the next;
- a running listener answers 503 to every write that needs a missing bucket, and serves reads from
  its last copy for at most the copy's stale bound, two minutes for these buckets
  (`internal/kvwatch/serving.go`), after which they answer 503 too;
- `/healthz` answers 503 `"waiting"` naming the buckets under `"missing_buckets"` while a start
  waits for them, so every probe that reads its status takes the listener out of service: a Docker
  or compose health check reads it unhealthy, `docker compose up --wait` and the docker provider's
  wait fail, and a readiness probe takes it out of rotation. A running listener whose bucket goes
  missing answers 200 `"degraded"` naming it under `"missing_buckets"` while every other check
  passes, and 503 when any other check fails. Every check, every 30 seconds, logs the ERROR
  `listener KV bucket is missing` with the bucket's name, until a read confirms the bucket is back.
  The AWS listener's `bucket-missing` alarm pages on that line, and the listener's
  `envoy_kv_buckets_missing` gauge counts the buckets missing;
- `envoy_known_sessions` missing, at the start or later, holds no start and fails no request: no
  delivery depends on its store. `/healthz` answers 200 `"degraded"` naming it under
  `"missing_buckets"` (the gauge counts it), the listener logs it once at WARN and never the ERROR
  above (the AWS listener's `bucket-missing` alarm also raises on that WARN), and the known-session
  store answers no 30-day record and writes none, so a registration is answered, a publish carries
  no recipient count, and a send to a session with no registry entry answers 404. The store opens
  the bucket within a check of the operator creating it, with no restart.

## First deployment, replacement and restore

- **A first deployment with `aws:WebhookListener`, or with a `gcp:ClusteredNatsHub` whose bucket Job
  signs in as the buckets service:** configure the
  [bucket operator for the Pulumi update](../README.md#start-the-message-server-listener-and-dispatch-in-one-update).
  The update runs `envoy-infra buckets create` and waits for it to succeed before starting the listener.
- **A private-project or held hub:** omit the static bucket job. Once NATS is ready, run
  `envoy-infra buckets create` with an operator credential that the hub admits. Follow the
  [cutover procedure](#until-the-cutover-create---break-glass)
  if the hub does not yet admit an operator identity. Start the listener after the buckets exist.
- **Other first deployments:** run `envoy-infra buckets create` once the NATS server is up, with
  `--replicas` or `ENVOY_NATS_REPLICAS` set to the deployment's count.
  A listener that starts first waits for the buckets and serves once they exist.
- **A bucket goes missing while listeners run:** see [the symptoms above](#missing-buckets-and-replica-counts).
  The listeners do not recreate the bucket on their own.
- **A hub whose storage is replaced** (`gcp:NatsHub` on a new disk, a new `hostname` or `zone`,
  see [Updating a hub](nats-hub.md#updating-a-hub)) comes up with no bucket. Run
  `envoy-infra buckets create` against it as a user with `buckets.Grant` or, without such a user's
  seed, use [break-glass create](#until-the-cutover-create---break-glass). Neither needs a listener
  stopped: listeners wait for the required buckets and serve once they exist.
- **A clustered hub restored from a backup** (`nats stream restore` of its copied buckets'
  `KV_<bucket>` streams) recreates each of them from its snapshot. This procedure
  requires a valid credential the destination hub accepts with `buckets.Grant` permissions, and a
  complete inventory of every place a writer runs (see [Check that writers have stopped](#check-that-writers-have-stopped)).
  Do not start without both.
  That grant restores only the copied buckets' streams: a restore of another stream, such as
  `ENVOY_NOTIFICATIONS`, needs a credential granted that stream's restore subjects
  (see [The same users](nats-hub.md#the-same-users)).
  Scale every listener and envoy-dispatch to zero.
  Run `envoy-infra buckets check` against that hub with that credential and the complete inventory.
  Continue only if the check passes.
  Restore each copied bucket's stream as the same user, with `--inbox-prefix=_INBOX_envoy_buckets`.
  While every writer is still at zero, run `envoy-infra buckets create` with the same credential for
  any bucket the restore did not bring.
  A restored bucket at other copies than `create` asks for, or with another configuration than its
  own, stops that `create` with exit 1, a `differs:` line naming each difference, and nothing is
  created, the missing buckets included: run it again with a `--bucket` for each bucket the restore
  did not bring, which leaves the restored ones as they are.
  If the restore brought `envoy_roles`, run `envoy-listener raise-holder-epochs` next, while every
  listener is still at zero ([Raise the role claims' epochs](#raise-the-role-claims-epochs-after-a-restore)).
  Start the writers after both commands succeed.
  Break-glass creates only missing buckets and cannot replace `check` or authorize a restore.
  Nothing holds the checked state through the restore.
  That is the "unheld restore" the command warns of.
- **A hub moving from a listener that created its buckets:** such a listener created
  `envoy_known_sessions` the first time it opened it once its NATS user held that bucket's grant,
  which `envoy-infra` 10.33.0 is the first release to render, and a hub without that grant holds
  no such bucket. A listener of this release serves without it, so the order is: first every
  listener of the hub runs this release, read from the running images, so no listener can create
  the bucket; then the users' render that carries the bucket's grant (`envoy-infra` 10.33.0 or
  later) is applied; then the bucket is created once, at the hub's copies (three on a clustered
  hub), as the deployment settles it (the break-glass create below creates only a missing bucket,
  with no listener stopped, and runs as a listener's user, so it needs that grant), and `nats
  stream info KV_envoy_known_sessions` reads every copy.
  Once the grant covers an existing bucket, the listener opens it without a restart, when the
  shared ten-minute no-grant backoff that the server's refusal started has passed.
  A NATS reconnect inside that backoff asks nothing, so a grant applied by a reload is read
  within ten minutes.
  When the grant covers the bucket but the bucket is missing, the store starts retrying after
  1 s and backs off to five minutes, and a NATS reconnect makes it try again at once.
  An open store's watcher moves to the new connection at once after a reconnect.
  The listener's 30-second self-health check wakes the store once a read finds the bucket.
- **A running `gcp:ClusteredNatsHub` whose listener signs in with a seed:** move the listener to
  its token before the bucket Job runs, in the updates that
  [A seeded listener moves before the bucket Job](#a-seeded-listener-moves-before-the-bucket-job) gives.

### A seeded listener moves before the bucket Job

`bucketProvisioning` needs a listener with `natsAudience`, and the update that moves a seeded listener to `natsAudience` takes the listener's key out of the hub's `auth.conf` and restarts the hub's servers.
In the same update, the listener's new pod waits for the bucket Job, so if the auth service refused the Job's login, the hub would have no listener.
So `gcp:ClusteredNatsHub` refuses that update, in a preview too: the hub's ConfigMap `<name>-config` fails its update where Pulumi's record of its old `auth.conf` holds the listener's seeded user, or holds no `auth.conf` that the component can read.
The error starts `bucketProvisioning: Pulumi's record of the ConfigMap <namespace>/<name>-config`.
Do the move in three steps:

1. Add the broker entries `listener/<machine id>/*=system:serviceaccount:<namespace>:<name>-listener` for the listener and `buckets/-/*=system:serviceaccount:<namespace>:<name>-buckets` for the Job, and let the broker roll out with them.
2. In one update, set the listener's `natsAudience`, unset its `nkey`, `seedSecretName` and `seedSecretKey`, and leave `bucketProvisioning` unset.
   The copied buckets that the hub already holds stay.
   This update moves the listener to its token, as [the auth service](nats-hub.md#the-auth-service) describes.
   Go on when the listener serves again.
3. In the next update, set `bucketProvisioning: {}`.
   If the auth service refuses the Job, that update fails when the Job ends, and the listener that signs in with its token keeps running.

### Raise the role claims' epochs after a restore

A restored `envoy_roles` holds each claim with the holder epoch that it had at the backup.
A role that changed its holder since then has already been answered with a higher one, and its restored claim stands below that.
So raise every claim after the restore and before any listener starts on the restored store:

```sh
NATS_URLS=<the restored hub> ENVOY_MACHINE_ID=<a listener's machine id> envoy-listener raise-holder-epochs
```

Run it with the settings and the NATS credential of a listener of that hub, and for an edge listener with its `ENVOY_EDGE_PROJECTS`.
It opens the role bucket alone, and creates no bucket and no stream.
It prints `raised <n>; left <m> that a write changed first; left <k> unreadable; failed <f>`, and exits 0 only when every claim was raised.
Each claim gets an epoch above its restored one, read from the clock of the machine that runs the command.
So run it where the clock is right: behind the last holder change before the restore, it raises every claim, exits 0, and still leaves a claim below an epoch that a listener has answered.
At any other exit keep the listeners at zero and run it again: a second run raises every claim once more, which is safe.
For a failed claim it names the role and the cause, which you remove first.
Where the server lists a claim and cannot read its record, the command raises no claim, prints no count, and names that claim's key on standard error; so does each later run until the record is readable or gone.
For the claims that it left it gives the number alone: one that a write changed first means that something still writes to the bucket, and an unreadable one holds no claim that this release can decode.
