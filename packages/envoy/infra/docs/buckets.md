# `envoy-infra buckets`

[Envoy infrastructure](../README.md)

`envoy-infra buckets` creates the operator-managed key-value buckets (`bus.CopiedBuckets`), recreates one, restores one from a backup, and backs them up.
A write such a bucket acknowledged is lost when the bucket is deleted and created again, so `recreate`, `restore` and `backup` run only inside the writer hold on the clustered hub (`envoy-infra hold`), each command its workflow's one command.
`create` makes only a bucket that is absent, which holds no write to lose, so it takes no hold and no writer proof, and runs while the listeners run:

```sh
envoy-infra buckets create   --nats URL [--inbox-prefix P] [--bucket B]... [--replicas N]
envoy-infra buckets recreate --hold ID --reason R --bucket B... <the hold's flags>
envoy-infra buckets restore  --reason R --bucket B... --from DIR <the hold's flags>
envoy-infra buckets backup   (--workflow recreate|restore | --hold ID) --reason R --to DIR [--bucket B]... <the hold's flags>
```

See [first deployment, replacement and restore](#first-deployment-replacement-and-restore) for
the operator steps and [missing buckets](#missing-buckets-and-replica-counts) for listener symptoms.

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
every apply run beside the listeners they provision. `create` takes no `--hold`, `--reason` or
other hold flag.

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

<a name="the-bucket-operators-grant"></a>

`create` reaches a hub on another machine: it sets `ENVOY_ALLOW_REMOTE_NATS=1` for its own connection, as `--nats` names the hub.
It connects as the NATS user its environment names (`NATS_NKEY_SEED_FILE` or `NATS_NKEY_SEED`), the bucket operator's or a listener's on a hub, or as the user the `--nats` URL's user info names, or with no credential, as the single-node compose file's `buckets` service does on its loopback server.
It takes its replies under `--inbox-prefix`, by default `_INBOX_envoy_buckets` (`buckets.InboxPrefix`), which the bucket operator subscribes.
A listener's user subscribes `_INBOX.>` and not that prefix, so a run as it passes `--inbox-prefix _INBOX.`, as a Job running as the clustered hub's `gke` user does.
Without that flag the hub refuses the run's reply subscription, the first read gets no answer, and the run exits 1 with nothing made.
The bucket operator is granted exactly what `create` sends (`buckets.Grant`):

- publish `$JS.API.INFO` (`create` reads the account's JetStream info before each create), `$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS` (every connection reads it), and, for each operator-managed bucket `<B>`, `$JS.API.STREAM.INFO.KV_<B>` and `$JS.API.STREAM.CREATE.KV_<B>`;

- subscribe `_INBOX_envoy_buckets.>` alone, since a user that subscribes `_INBOX.>` receives every other client's replies, sessions' push deliveries among them.

Another user needs the same publishes for each bucket that its run names, and the subscribe of its run's reply prefix.
`create` sends no stream update and no stream delete.
Since `create` refuses a platform token, it makes a missing operator-managed bucket outside a hold only as a static user or a `--nats` URL user the hub admits, so it cannot run on a hub whose only static user is the auth service's own, as `hold set` requires, nor once the hub's `streamsOperatorMade` input and the broker's `BROKER_NATS_STREAMS_OPERATOR_MADE` are both on; there only `buckets restore`, inside its hold, makes such a bucket again, from a backup, and the change that turns `BROKER_NATS_STREAMS_OPERATOR_MADE` on must make the missing copied buckets itself, as part of that same change.
Read a listener's seed from its secret, `<listener-seed-secret>`, for that run alone, through a pipe, and never write it to disk.
Use that hub's address for `<hub>` below:

```sh
NATS_NKEY_SEED_FILE=<(gcloud secrets versions access latest --secret=<listener-seed-secret> \
    --project=<the deployment's project>) \
  envoy-infra buckets create --nats nats://<hub>:4222 --inbox-prefix _INBOX. --replicas 3
```

With the bucket operator's seed, leave `--inbox-prefix` out.

`create` is refused with exit 1, before it connects, when it would present a service's credential: when its environment names a platform token (`NATS_SERVICE_TOKEN_FILE` or `NATS_SERVICE_GOOGLE_AUDIENCE`), or when the `--nats` URL's user info names a service's user, such as `service` or `stepdown` (`natscred.IsServiceUser`), beside a password, which nats.go sends in its CONNECT in place of the environment's credential (`bus.ServiceCredentialSources` reads both).
The refusal names the variable, or says the URL's user info names a service user and prints the URL without its user info.
Under a hold the auth service answers the operator's token with the held grant, which holds the operator-managed buckets' create, so a run with it would make a bucket outside the hold's journal and postcheck.
A run with a seed finds no user on a held hub: `hold set` refuses a hub with any static user but the auth service's, and the hold's next proof or report stops it on a reload that adds one; and a URL user that is no service's goes to the auth service, which refuses it as no credential.
The bucket operator is such a user: [`hold set`'s steps](../writerhold/README.md#hold-sets-steps) say how to take it out before a hold.

With no `--hold`, `restore` prepares and sets a hold of its workflow (`buckets-restore`) itself; with `--hold ID` it runs in that hold.
`recreate` runs only with `--hold`: it deletes each `--bucket` and creates it again, so the hold's table admits it only after a done `buckets backup` of its hold, and `buckets backup --workflow recreate --to DIR` sets that hold.
Without `--hold`, `recreate` refuses before it reads any other argument: it exits 1 with a refusal naming the writer hold, `envoy-infra hold`, connects to nothing and deletes nothing.
No reading of pods, processes or connections proves that no writer runs: a writer can connect, write and leave between two reads; the hub's `auth.conf` shows neither the grants each server has loaded nor the auth service's per-connection decisions; and a server-side writer (a stream source, a republish, a push consumer) needs no connection.
Before its first delete it takes what that backup covered from the backup's signed done entry, never from the manifest file alone: the manifest must hash to the sha256 the entry records, the entry must record each bucket's archive sha256, and each archive must be there, readable, and hash to it; anything less refuses, naming the bucket, and deletes nothing.
Each held command changes the buckets on the operator's one connection under the held grant, checks each protected stream against what it did (the postcheck) and writes its done entry.
A command that fails after its intent writes a stop entry recording what its runs left: `unchanged`, or every change they made and did not undo (a recreate that deleted a bucket, a restore that left its stream deleted, a census's barrier key in the selection bucket), and after an UNKNOWN `unknown: read …; unread …; <what changed>`, never `unchanged`; `hold release` then ends the hold when every stop left nothing changed, and `hold abort` when one changed something; each removes the barrier key from every bucket before the row leaves `held`.
`hold release` refuses while the hub lacks a store of the table that the hold did not find absent when it was set, and `hold abort` names such a store (infra/writerhold/README.md, "The stores at a hold's end").
Once `hold release` or `hold abort` is done, no command is admitted in that hold.
The hold stays set until then: `envoy-infra hold release --hold ID --reason R --nats URL...` ends it.

`backup` runs inside a hold, as the first command of a buckets-recreate or buckets-restore hold (`--workflow recreate|restore` sets one, or `--hold ID` runs in one): a snapshot names its own deliver subject, which the server publishes to without checking the requester's publish rights, so no snapshot runs under the released grant.
It snapshots each bucket's stream through jsm.go into `DIR/<bucket>`, writes `DIR/manifest.json`, each archive's sha256, last sequence and number of messages, and names each archive's sha256, the manifest's path and the manifest's sha256 in its done entry.
A directory that already holds a manifest is refused.
A backup writes no manifest when the hub sends nothing more for 30 s, when an archive does not read to its end, or when an archive holds fewer messages than its stream.
The one exception is a message that expired while the backup ran: the stream's oldest had passed the bucket's age, and no more are missing than lay before the first message in the archive.
An archive that holds fewer means that the server that leads the stream may not be able to read a message that another server still has.
Once every copy of the stream is current, delete the pod of the server that leads it, so that another server leads, then run the backup again into a new directory with `--hold <id>`.
The hold stays valid over that restart: the server asks the auth service for each new login.
A backup that fails leaves the hub unchanged.
`restore --from DIR` validates that manifest first, before any hold is set, and reads each archive to its end; `recreate` reads them the same way, before its first delete.
Then, for each bucket, `restore` deletes its stream and restores it; a restore cut part way runs once more from its first chunk after the cut's leftover stream is deleted, and a second cut stops the command, naming the bucket and both errors, with no partial stream left.
A restore whose first piece gets "no responders" has not started, since the operator's server had not learned yet which server takes the pieces: it starts again after the leftover is deleted, for up to 60 seconds, and that is no cut.
Each delete of a stream (before its restore, and of a cut run's leftover) is sent once and waited on for the restore's request bound, 30 s.
`recreate` sends its delete the same way.
If no answer comes in that time, or the connection closes first, the command reads the hub's stream names: when they do not list the stream, the delete landed and the command continues.
When they still list it, or are not read whole, the command stops UNKNOWN naming the stream, sends no further delete, and records the stream as perhaps left.
After a restore, the hub removes each message that has passed the bucket's age, so the command allows as many as have passed it to be missing, and no more.

A usage error exits 2 and echoes no word the command could not read, since an nkey seed may have
been pasted there: a stray argument is named by its position (`word 6 after "buckets"`), a value
its flag cannot parse by the flag, and an unknown flag not at all. A flag value that holds an nkey
seed is refused the same way, naming the flag, before anything reads it.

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

- **A first deployment with `aws:WebhookListener` or a `gcp:ClusteredNatsHub` that allows the static
  bucket operator:** configure the
  [bucket operator for the Pulumi update](../README.md#start-the-message-server-listener-and-dispatch-in-one-update).
  The update runs `envoy-infra buckets create` and waits for it to succeed before starting the listener.
- **A first deployment of a private-project or held hub:** such a hub leaves the bucket operator, a static user, no way to create the buckets, and `create` refuses a platform token, so `create` cannot run there.
  Deploy first without `privateProjects` and `authorization.heldRender`, as above, so that the update makes the buckets.
  Then, in the update that sets either of them, take out `bucketProvisioning`, or `bucketsSeedSecretArn` on `aws:WebhookListener`, and the bucket operator's entry in the hub's `users`.
- **Other first deployments:** run `envoy-infra buckets create` once the NATS server is up, with
  `--replicas` or `ENVOY_NATS_REPLICAS` set to the deployment's count.
  A listener that starts first waits for the buckets and serves once they exist.
- **A bucket goes missing while listeners run:** see [the symptoms above](#missing-buckets-and-replica-counts).
  The listeners do not recreate the bucket on their own.
  To empty a bucket, or to replace one, back it up first with `envoy-infra buckets backup --workflow recreate --reason <why> --to <new-dir> --bucket <name>`, which sets a buckets-recreate hold, then run `envoy-infra buckets recreate --hold <id> --reason <why> --bucket <name>` in it.
  Never delete one with `nats kv rm` or `nats stream rm`.
- **A hub whose storage is replaced** (`gcp:NatsHub` on a new disk, a new `hostname` or `zone`,
  see [Updating a hub](nats-hub.md#updating-a-hub)) comes up with no bucket.
  Run `envoy-infra buckets create` against it as a NATS user of that same hub whose grant holds the operator-managed buckets' create, such as the bucket operator's, or a listener's with `--inbox-prefix _INBOX.`.
  It needs no listener stopped: listeners wait for the required buckets and serve once they exist.
  A deployment that has moved its clients to a clustered hub does not run it against its former VM.
- **A bucket from a backup, while no operator-managed bucket is missing:** first `envoy-infra buckets backup --workflow restore --reason <why> --to <new-dir>`, which sets a buckets-restore hold and, as its first command, backs the buckets up as they are now; then `envoy-infra buckets restore --hold <id> --reason <why> --from <backup-dir> --bucket <name>` in the same hold.
  `<backup-dir>` is the earlier backup to restore, and `<new-dir>` a new directory, since a backup refuses one that already holds a manifest.
  Never restore one with `nats stream restore`, which nothing holds.
- **A bucket that is gone, from a backup:** `envoy-infra buckets restore --reason <why> --from <backup-dir> --bucket <name>`, with every missing bucket named in the one run.
  It sets its hold itself.
  Make no backup first: a backup stops while an operator-managed bucket is missing, and its hold then stands at `prepare` and refuses every new hold.
  If a backup with `--workflow restore` has already stopped so, give the restore that hold with `--hold <id>`, or end the hold with `envoy-infra hold abort`.
- **After a restore that brought `envoy_roles`,** by either of the two ways above: stop every listener of the hub before `envoy-infra hold release`, then [raise the role claims' epochs](#raise-the-role-claims-epochs-after-a-restore), and start the listeners once that command has exited 0.
- **A hub moving from a listener that created its buckets:** such a listener created
  `envoy_known_sessions` the first time it opened it once its NATS user held that bucket's grant,
  which `envoy-infra` 10.33.0 is the first release to render, and a hub without that grant holds
  no such bucket. A listener of this release serves without it, so the order is: first every
  listener of the hub runs this release, read from the running images, so no listener can create
  the bucket; then the users' render that carries the bucket's grant (`envoy-infra` 10.33.0 or
  later) is applied; then the bucket is created once, at the hub's copies (three on a clustered
  hub), and `nats stream info KV_envoy_known_sessions` reads every copy.
  `envoy-infra buckets create --inbox-prefix _INBOX. --bucket envoy_known_sessions` makes it with no listener stopped, as a listener's user of that same hub, so it needs that grant.
  Once the grant covers an existing bucket, the listener opens it without a restart, when the
  shared ten-minute no-grant backoff that the server's refusal started has passed.
  A NATS reconnect inside that backoff asks nothing, so a grant applied by a reload is read
  within ten minutes.
  When the grant covers the bucket but the bucket is missing, the store starts retrying after
  1 s and backs off to five minutes, and a NATS reconnect makes it try again at once.
  An open store's watcher moves to the new connection at once after a reconnect.
  The listener's 30-second self-health check wakes the store once a read finds the bucket.

### Raise the role claims' epochs after a restore

A restored `envoy_roles` holds each claim with the holder epoch that it had at the backup.
A role that changed its holder since then has already been answered with a higher one, and its restored claim stands below that.
So raise every claim after the restore and before any listener starts on the restored store.
A writer hold refuses a listener's credential, so after a restore in a hold (`envoy-infra buckets restore`, or the workflow `hub-restore`) stop every listener before `envoy-infra hold release`, and run this after the release:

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
For the claims that it left it gives the number alone: one that a write changed first means that something still writes to the bucket, and an unreadable one holds no claim that this release can decode.
