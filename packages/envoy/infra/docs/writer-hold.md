# NATS writer hold

[Envoy infrastructure](../README.md) · [Operator grant](nats-permissions.md#operator-grant) · [Restore a lost hold row](../README.md#restoring-a-lost-hold-row) · [Rotate a hold signing key](../README.md#rotating-the-hold-signing-key)

## `envoy-infra hold`

`envoy-infra hold` is the NATS writer hold (package `writerhold`): while a hold is set, no client but one operator process and the auth service is connected to any server of the clustered hub, no other client can connect, and every declared server has restarted since the hold began.
The hold row and its journal live in the secrets broker's Postgres, signed by the operator's key, behind the broker's `/v1/nats-hold` routes (`internal/holdrecord`); the auth service reads the row at every decision and, while it holds `held`, refuses every client but the operator with the label `held`.
[`writerhold/README.md`](../writerhold/README.md) describes the hold, each command and its flags, `hold set`'s steps, the workflows and their commands, the report, abort, restore, and the refusals and exit codes, and how to read a hold with `envoy-infra hold status`.

```text
envoy-infra hold status        [--hold ID]
envoy-infra hold prepare       --workflow W --reason R --nats URL...
envoy-infra hold set           (--hold ID | --workflow W) --reason R
                               --broker-cluster C --broker-namespace N --broker-deployment D --broker-digest sha256:H
                               [--restored T=D]... [--snapshot T=S]...
envoy-infra hold abort         --hold ID --reason R --nats URL...
envoy-infra hold release       --hold ID --reason R --nats URL...
envoy-infra hold restore       [--bootstrap | --hold ID] --reason R
envoy-infra hold prove         --hold ID --restored T=D...
envoy-infra hold keygen        --signing-key-secret projects/P/secrets/operator-only-envoy-hold-signing
envoy-infra hold broker-check  --broker-cluster C --broker-namespace N --broker-deployment D --broker-digest sha256:H
```

Every command that begins a hold, `hold prepare`, `hold set --workflow` and a `buckets`, `streams` or `store` command with no `--hold`, first reads which plugin and version each live session runs.
It is refused, with the row still `released`, while a session runs a `claude-envoy` or `codex-envoy` channel server that a refused dial ends for good, but for the workflows that recover from a loss ([The live sessions' builds](../writerhold/README.md#the-live-sessions-builds)).
Deploy the broker of the same release first: the read is a row of the operator's `released` grant, which the broker's auth service answers, and without that row each hold but a recovery is UNKNOWN.


## `envoy-infra streams`

Behind the NATS auth service whose broker's `BROKER_NATS_STREAMS_OPERATOR_MADE` is `true`, no client but the operator may make or change a stream: the service answers every other connection without a stream create, update, delete or restore (`natsgrant.ForCallout`), and a create or an update would carry a configuration of the caller's choosing, whose source or republish reads every stream of the account.
With the setting `false`, its default, the service answers every client its kind's grant whole, as it did before the narrowing existed.
Every stream Envoy declares is therefore made at deploy time, by the operator, and every program beside the auth service starts with `ENVOY_STREAMS_OPERATOR_MADE=1`, reads its streams and makes none.
A missing stream is named, with `envoy-infra streams update`: a listener's start stops there; Dispatch's bounded start check refuses a confirmed missing `ENVOY_NOTIFICATIONS` before Dispatch binds a port; each webhook sweep fails its open when the redelivery bucket is missing, and the next sweep tries again ([Running Dispatch](../../../../docs/site/src/content/docs/dispatch/running-dispatch.md)).
A missing copied bucket is `envoy-infra buckets create`'s to make, and a listener waits for it.

The declared set is the topology table, each store of `topology.Declared()` with the table's settings and copies, the merge-state bucket, which the table does not declare, and the writer hold's barrier stream.
Every stream but `ENVOY_MEASURE` is protected: only the operator, under a hold, makes or changes one.
`ENVOY_MEASURE` too is the operator's alone, made and updated by `update` inside a hold: no grant outside a hold, the measurement user's and the operator's `released` one included, holds a stream create or update, since either carries a configuration of the caller's choosing, whose republish could write any subject.
The held operator holds the info, create and update of each stream of the topology table, so once `BROKER_NATS_STREAMS_OPERATOR_MADE` is `true` and the topology service can make no stream, `streams update` makes and updates them by the topology service's own rules (`internal/topology`'s `Apply`).
The census deletes no consumer that a declaration names, but one: it names each whose configuration differs from its declared shape on a `LEFT` line, which is neither a change nor a failure.
Such a consumer's way back is its owner's recovery procedure, since no command deletes and makes again a declared consumer on a stream that stays.
Beside the consumers the table declares, the census's own code declares the durables of `ENVOY_NOTIFICATIONS`, each in the shape its maker creates it:

- the listeners', Dispatch's and the retention durable;
- ClickHouse's `clickhouse-notifications` (`bus.ClickHouseDurableConfig`);
- the durables of Dispatch's CI repair answers, `dispatch-ci-notifications` and the webhook listener's `listener-ci-repairs` (`bus.ListenerCIRepairsDurableConfig`);
- the merge bot's, the consumer drill's and the OSS Verify runner's `ossv-find-builder`, pull consumers with explicit acknowledgement, whatever filters their maker gave them;
- each `proof-frontier-dispatch-<PROJECT>`, a pull consumer with explicit acknowledgement and the one filter `notifications.dispatch.issue.<PROJECT>.>`, the name and rule `natsgrant` builds its grant from.

The one exception is an `ossv-find-builder` with a filter that reads a private family: a keyed lane, `notifications.envoy.brokerwake.>` or `notifications.envoy.notice.>`, or an owner capture, `notifications.envoy.mark.owner.>` or `notifications.envoy.ownerwake.>` (`topology.PrivateFamilies`).
No grant holds its filters back, so at limits retention the census prints the consumer's info, deletes it and names its filters and the families on standard error.

```text
envoy-infra streams check --nats-url <urls> (--token-file <file> | --nkey-seed-file <file>) [settings]
```

`streams update`, `streams lower`, `streams lanes`, `streams session-age` and `streams census` are the writer hold's held commands.
The hold runs each under its own name inside a hold of its workflow (`streams-update` for all but the census; `streams-census`, the cutover and `hub-restore`), around the `Update`, `CaptureBarrier`, `Lower` and `Census` functions of this package, and writes the hold journal's intent, done and stop entries.
The census is the final command of its workflows, so its done entry completes the record that `hold release` needs.
They parse their flags as `envoy-infra hold` and `envoy-infra buckets` do: a usage error echoes no word they could not read, a flag value that holds an nkey seed is refused naming the flag, and each line they write is headed `envoy-infra streams <word>`.

- `check`, run by each deploy, unattended, as the measurement job: it reads each declared stream and
  prints `FAIL` for one that is missing and for each setting that differs from the build's, a row of
  the topology table compared by the topology service's own rules, and `LEFT` for what a row leaves
  owed, but a missing stream that the hold protects is always a `FAIL`. It sends no create and no
  update. A missing stream is read from the account's stream names, not asked for its info, so it is
  a fast, named result even while a cluster elects its meta leader; a missing copied bucket's line
  names `envoy-infra buckets create`. Its reads ask for no stored subjects, and it reads no
  consumer.
- `update` (the writer hold's, inside a `streams-update` hold): it applies each store of the
  topology table by the topology service's own rules (`internal/topology`'s `Apply`): it makes a
  missing one with the table's configuration, raises a limit or a copy count below the table's, sets
  the table's subjects, metadata and fixed settings, and removes a source, mirror or subject
  transform, and a republish the table does not
  declare. A difference `Apply` leaves as the hub holds it, such as a limit above the table's, which
  a lower value would cut, or another retention, stops `update` with `Apply`'s own line, after the
  changes `Apply` made. What the table leaves owed, such as a limit that waits for its owner's
  number, is a `LEFT` line and no failure; a missing stream that the hold protects is a `FAIL`
  whatever its row waits for, as a missing `ENVOY_NOTIFICATIONS` is while its `max_msg_size` waits,
  and `update` does not make it. It makes each declared consumer the hub lacks, from its declared
  start, and changes one it holds, by the same rules. A setting of a consumer that cannot change in
  place is a `LEFT` line and stops nothing. `clickhouse-notifications` it only reads: the topology
  Job alone makes and changes that consumer. It changes a store's retention in two cases, each by
  one update that it reads back: `ENVOY_NOTIFICATIONS` goes back to its row's limits before anything
  else on that stream, with a line on standard error that names the listener's setting; and
  `--retention-row NAME` names one other row, whose declared consumers are made first. It adds no
  capture of a protected family (the subjects `envoy-infra topology apply` adds only once it has
  read their deny back): `update` reads no deny of them, so when a row would add one it names the
  stream and the families, exits 1 and sends no create or update. The two keyed lanes it captures
  only with `--lanes`, and else keeps as the hub holds them. The merge-state bucket, which the
  table does not declare, it makes with the build's configuration and raises to the table's copies,
  and it stops, naming the setting, at any other difference of it. It
  lowers no limit: before it writes any store it refuses a row below the last limit the hold
  journals record of the store, or any finite limit of a store they record none of. A copied bucket
  (the interest, role-claim, session, known-session and CI state buckets, each of which a listener
  keeps a watcher-fed copy of) it raises but never makes: a missing one is reported, naming
  `envoy-infra buckets create`, which alone makes one, with no hold. The Legion task bucket is no
  copied bucket, so a missing one is made here, and the hold's postcheck, which reads only the
  hold's own protected streams, does not count it.
- `update --barrier-capture` and `lower` (the writer hold's, inside a `streams-update` hold): the
  route that takes a store down to its row, in
  [writerhold's README](../writerhold/README.md#lowering-a-limit-envoy-infra-streams-lower).
- `lanes` and `session-age` (the writer hold's): one `update` in a hold of its own, and then the
  `envoy-cluster/` apply that renders what it recorded, in
  [writerhold's README](../writerhold/README.md#an-update-that-an-apply-follows-streams-lanes-and-streams-session-age).
- `census` (the writer hold's, inside a hold whose workflow names it), once every family has a
  cutover row in state `done`: it lists every stream and consumer inside the hold's meta barrier,
  removes a stream outside the declared set, a `FAIL`, and a consumer that no declaration names, a
  `CHANGED` line and no failure, and updates each declared stream that `hold set`'s preflight does
  not read back to the build's configuration when it has a source, mirror or subject transform, or a
  republish its row does not declare.
  It deletes a consumer only where the stream's live retention, read under the hold, is limits: at
  interest retention the delete takes each message that no other consumer wants. There, and on any
  retention of `KV_envoy_context_records`, it leaves the consumer, a `LEFT` line with why. So its
  first write to `ENVOY_NOTIFICATIONS`, after a complete listing and before any consumer delete,
  sets that stream to its row's limits retention where a session listener's
  `ENVOY_NOTIFICATIONS_RETENTION` has moved it to interest, and it names that setting on standard
  error. After that change it lists streams and consumers again inside a second meta barrier and
  judges only that fresh listing. If the second listing is incomplete, it is `UNKNOWN` and deletes
  nothing, while still reporting the retention change. Where the hub refuses the retention change,
  as while it moves the stream, the census deletes no consumer of it, judges every other stream and
  exits 1, and its rerun tries again. A stream of the topology table's retired list it leaves alone.
  It updates no other setting of a stream the preflight reads: one the server writes so is a `FAIL`
  that changes nothing, and `hold set`'s preflight refuses it already, naming how to remove the
  setting before the hold. A sealed stream, one that allows message schedules, or one that allows per-message TTLs its row does not
  declare (`ENVOY_NOTIFICATIONS` allows them under `--notifications-allow-msg-ttl`) stops it.
  When `STREAM.LIST` names a missing stream, the census lists again from offset zero every second
  for at most 30 seconds, inside the same meta barrier. It changes nothing until the first barrier
  returns a complete listing. A stream still missing at the bound is `UNKNOWN`, naming the stream.
  An offline stream or any other listing error is `UNKNOWN` at once.
  The hold's preflight and postcheck keep their existing listing rules and do not use this retry.
  It reads the session consumers the hold records, and the recorded fresh
  names with the gone stores, only after the hold's barrier on their bucket, so a record committed
  just before a restart is read. A consumer in a family's fresh form, `<base>~<nuid>`, is kept only
  when a selection record names it: under a hold no creator runs, so an unrecorded one is a crashed
  create's orphan, which no declaration names. A consumer of a family whose store is
  gone (its database no longer exists), in its own name or its fresh form, is left as it is,
  whatever its configuration, and printed `LEFT` with why: the
  records that alone tell an orphan from a selected name went with the store, which is no evidence
  to delete anything. A `LEFT` line is neither a change nor a failure. The census writes, so it runs
  only while the row is `held`; `check` is the read-only word. The writer hold's census reads and
  reconciles every family of the broker's cutover rows, `session`, `dispatch` and each
  `daemon/<P>`, as hub-restore's abort reads the daemon ones, and its convert check refuses one
  whose row is not `done`. `--family` is optional: when any is given, the values must be exactly
  the rows' families, or the census is `UNKNOWN`, naming each family a row holds that they leave out
  and each value no row holds, before it reads or removes anything.

The physical stream `KV_legion_tasks` is also explicitly retained outside the active declared set.
While its declaration exists, the normal declared-stream checks and repairs above take precedence.
If a later build removes that declaration, `census` never sends `STREAM.DELETE` for this stream merely because it is undeclared.
It still checks settings the server cannot turn off, removes server writes it can turn off and reconciles consumers.
On a stream with no such changes to make, its configuration, creation time, state and stored messages remain unchanged.
This exemption does not declare or create a stream, and other undeclared streams are still deleted.

In this build no census runs to its end.
Its three readers (the recorded session consumers, the recorded fresh names and the daemon stores' stream-id writer) are `envoy-infra consumer-names`', which this build does not carry, and `cmd/envoy-infra` passes none.
So every `streams census` ends `UNKNOWN` (exit 2), naming the reader it lacks, before it sets or takes a hold; a hub-restore `hold abort` with daemon stores to reconcile ends `UNKNOWN` too, and writes its stop.
Both stay so until a build passes those readers.

`check`'s token file holds the measurement job's platform token, presented as user `service`.
Its settings are `--session-max-age` and `--notifications-allow-msg-ttl`, which default to `ENVOY_SESSION_MAX_AGE` and `ENVOY_NOTIFICATIONS_ALLOW_MSG_TTL`.
The writer hold's words take the same two and read neither variable; copies and limits are the topology table's on every word.
It prints one line per failure and unknown read, then `CLEAN`, `FAIL` or `UNKNOWN`, and exits 0, 1 or 2.

**The ordering this needs.** No hub sets `streamsOperatorMade` beside its callout before its static listener and Dispatch users start with `ENVOY_STREAMS_OPERATOR_MADE=1`, their streams made by `envoy-infra streams update`, or are removed: beside a callout, once that input is true, those users are rendered without their stream creates (see [NATS authorization](nats-authorization.md)), so a start that would make a stream is refused.
In the same way no program that makes its own streams moves to a token beside the auth service before it starts with `ENVOY_STREAMS_OPERATOR_MADE=1`, and the broker's `BROKER_NATS_STREAMS_OPERATOR_MADE` is set `true` only after every program beside the auth service starts so: from then the auth service answers every client but the operator without a stream create, update, delete or restore, so a start that would make a stream is refused there too.
With the input unset a hub beside a callout renders every static user with the rules it holds, and with the broker's setting `false` the auth service answers every client its kind's grant whole, each as before the narrowing existed, so with both off a release that carries the narrowing changes no hub's users and no decision of the auth service.
`gcp:ClusteredNatsHub` and `gcp:Dispatch` render `ENVOY_STREAMS_OPERATOR_MADE=1` with `streamsOperatorMade`, and only `gcp:ClusteredNatsHub`'s narrows a hub's static users.


## `envoy-infra store`

`envoy-infra store held-delete` is the writer hold's held command that replaces ClickHouse's consumer `clickhouse-notifications` where it differs from its topology row.
[Replacing ClickHouse's consumer](../writerhold/README.md#replacing-clickhouses-consumer-envoy-infra-store-held-delete) says when it deletes, who makes the apply after it, and how a cut run is run again.

```text
envoy-infra store held-delete --inputs F --program-dir D --stack S --applier-credentials C [--hold ID]
envoy-infra store held-delete --inputs F --apply-by-caller --stack S --commit C --preview F --preview-commit C [--hold ID]
envoy-infra store held-delete --list-inputs
```

In this build every run is refused before its hold, since the build has no inventory of the protected consumers.

## The consumer-name mode and the writer hold's update rule

Two optional inputs prepare a deployment for a replacement under the writer hold, which refuses
every NATS client but the operator's. `gcp:ClusteredNatsHub` takes them under `listener` or
`tailnet.listener`, and `gcp:Dispatch` takes them as its own inputs. With neither set, creators use
fixed consumer names, each Deployment keeps its default update strategy, and the provider waits
for each Deployment.

`consumerNames` is how each consumer creator names the JetStream consumers it creates: `fixed`,
one name for each consumer, or `fresh`, a new physical name at each creation behind a selection
record. The component renders it as `ENVOY_CONSUMER_NAMES` on each creator: the hub's listener
container, and Dispatch's `envoy-dispatch` and `envoy-listener` containers. Dispatch's front door
creates no consumer and gets nothing. Unset, the component renders nothing, and a creator runs
`fixed`. A creator reads the setting only at its start, so a change rolls its pod; a creator built
before the setting existed reads no such variable and runs as it always did. The component refuses
any other value before it registers anything, with an error that names the input and quotes the
value, as `tailnet.listener.consumerNames "Fresh" must be "fixed" or "fresh"
(ENVOY_CONSUMER_NAMES); leave it unset for fixed`. Case and surrounding whitespace count. With
`fresh` the listener's durable is a fresh name, `listener-<machineId>~` and 22 characters, so the
component holds the listener's `machineId` to that name within NATS's 255 bytes: a plain id fits
up to 223 bytes rather than 246, and the listener's start refuses the same id, naming the mode.

`replaceUnderHold`, `false` by default, is the update rule of each creator's Deployment for that
replacement. Under the hold a new pod cannot connect to NATS, so it does not become ready: the hub
listener's startup probe passes only once its `/v1` serves, and a rolling update keeps the old pod
beside a new pod that never becomes ready. With `true`:

- each creator's Deployment uses `strategy: {type: Recreate}`, with no `rollingUpdate` block, at
  any replica count, so every old pod stops before a new one starts;
- each creator's Deployment carries the annotation `pulumi.com/skipAwait: "true"` on its own
  metadata, so the apply does not wait for its rollout. A check of the running pods, not the
  apply, shows the replacement.

The creators are the hub's listener, `<n>-listener`, and Dispatch's app, `<hostname>`, and
listener, `<hostname>-listener`. The pod template does not change, so the rule by itself rolls no
pod. Dispatch's front door keeps the strategy its replica count gives it. With `false`, each
Deployment uses its default strategy, and the provider waits for it: the hub's listener rolls
with `maxSurge: 1` and `maxUnavailable: 0`, and each Dispatch Deployment is recreated at one
replica and rolls with those bounds above one. Each of those rolling strategies writes its bounds
itself, so the component's field manager owns `rollingUpdate`, and server-side apply removes it
when `true` stops rendering it. Set `replaceUnderHold` back to `false` once the hold is released:
under Recreate every later release stops every pod before its replacement serves.

## Operator clocks

Every `envoy-infra hold` command signs the row it writes with its own
machine's clock, and the broker refuses a row signed more than five minutes
(`signedrecord.SignedAtSkew`) before or after its own clock, or more than five minutes before the
latest signing time it has taken or the log's verified entries hold, which both replicas share:
409 `clock_skew`, naming both times and the gen compared with, with nothing stored. So the clocks
of every machine that runs these commands must agree with each other, and with the broker's,
within five minutes; two clocks each within five minutes of true time can be ten apart, so keep
them synchronized (NTP), not merely close. A signing time more than five minutes ahead of the
broker's clock (a row stored before this check, or read after the broker's clock jumped back) is
no genuine row's: the broker judges later rows against its own clock instead, so such a time holds
no correct clock back, and a refusal judged that way names that clock. A restart does not clear
such a time, since the log keeps it, and needs not. Each replica decides with its own clock, as
it reads, whether a time is that far ahead, so while one is in the log a row the writing replica
stores can read as unknown on the other, whose floor took the far time and whose clock does not
put it that far ahead, until the next move or until that replica starts again. Only clocks
outside this requirement reach that state (a broker clock that jumped back, or replicas or
operator machines more than five minutes apart), and it fails closed, on that replica alone.

## Ending a hold after a failed command

The hold's journal (`internal/holdrecord`) admits every
command of a hold through the broker's records, one command at a time: while one command's intent
is pending every other is refused, but its own pending intent admits it again, its rerun after a
crash, so the operator runs one command of a hold at a time (assumption A2), and the journal cannot
tell a rerun from a second process. A command whose own check refuses after its intent
writes a `stop` entry naming what it left, and `hold abort` ends the hold once a command has
stopped and no other command's intent is pending; `hold release` follows only a complete record or
one whose stops all left nothing changed. In `hub-restore`, before a done `hold prove`, `hold abort`
passes its disk check only with each target's disk its step-1 one. After a done prove, `hold abort`
is admitted only once the pending command's latest entry is a `stop` (a census that cannot read a
stream, say), or once its own latest entry is a stop, and is refused otherwise; it then releases
the row, its entry carrying the stop's record of what was left, after `envoy-infra hold abort`
compares each disk with the done prove's record. After a failed re-prove on a disk that moved,
restore that target back onto the done prove's disk, then run `hold abort`. If the proven disk is
gone (a 404 by name, or that name now has another numeric id), `hold abort` writes a stop naming
it: restore that target onto another disk, run `hold prove` there, and run `hold abort` again,
which reruns the reconcile for the stores its stop named and releases over the new prove's disks.
A `hold abort` whose process was killed before its release is run again: its own pending intent
admits it, and the rerun repeats the whole abort from its start, the disk check against the newest
done prove and then the reconcile over every store, trusting nothing the killed run wrote.
The residual: on this path clients reach the restored and proven hub before its census, until a
`streams-census` hold runs clean.

## The barrier key at a hold's end

Last before the row leaves `held`, `hold release` and `hold abort` remove `$KV.<bucket>.hold.barrier` from `KV_envoy_session_consumers` and each copied bucket with subject-filtered stream purges.
The purge, read-back and absence rules are described in [The barrier key at a hold's end](../writerhold/README.md#the-barrier-key-at-a-holds-end).

## Paused consumers a hold resumes

A `held` row may list paused consumers, each one consumer of one stream, for its hold to resume.
While the row stands, the operator's grant adds the literal `CONSUMER.PAUSE` of each listed consumer and of no other.
No other phase's row lists any, and no `envoy-infra` command writes a list yet.

The row's signature covers the list.
A row that lists none has the five signed lines of `nats-hold-v1`, as every row signed before the list existed does.
A row that lists any is signed under `nats-hold-v2`, and a build from before the list refuses it:

- its broker routes answer 400 `bad_request` to a write that carries a list;

- its operator's client reads the row as unknown;

- its auth service reads the row as unknown, so it refuses every client but the operator and answers the operator with the `released` grant.

So a mixed deployment keeps working while no row lists a consumer, and a resume fails closed in it.
The operator's client signs a row that lists any only after a gate passes (`holdrecord.Config.PausedConsumersGate`), and signs none where it has no gate.
`authreplicas.FloorGate` is that gate.
It takes the paused-consumer floor, the full id of the commit from which every build reads a list, and refuses without one.
`streams update` and `streams lower` take that floor as `--paused-consumer-floor`, and hold their client of the broker's routes to it.
It lists every ReplicaSet of each auth Deployment twice, waiting the longest termination grace period among their templates and 30 seconds between the two reads.
It refuses where the two reads differ in a ReplicaSet or in one's `metadata.generation`.
It passes only where GitHub compares every image revision of each ReplicaSet with a running or terminating pod at either read as the floor or ahead of it, and otherwise names each ReplicaSet it refuses.

The Deployments of that gate are `--auth-placement-members`, a comma-separated list given apart from the routing rows.
A deployment whose cipherd runs before it answers the hub's callout names it there.
The ordinary `--auth-floor` reads `--auth-deployment <namespace>/<name>` alone, and the deny's read takes `ENVOY_AUTH_SERVICES`, the auth services that the hub's callout lists.
No list is rebuilt from the rows or from what a read finds.

Each `--auth-target` is one row, a JSON object of nonempty `deployment`, `namespace` and `context` strings, and an `--inputs` file repeats the line `auth-target=`.
Each member of a list matches exactly one row by its name, and `--auth-deployment` matches exactly one by namespace and name.
The command refuses, before any auth request and before a hold, a malformed or repeated row, a member with no row or two, a context the kubeconfig cannot use, and a row that the operation's lists do not name.
Every client is of its row's own context, with no fallback to the current context, the hub's client or the in-cluster configuration.

The reader keeps the sets with no pod in both reads, and refuses a termination grace period above 240 seconds before it waits.
While `ENVOY_AUTH_SERVICES` names cipherd, the deny's read is `wait:cipherd`, which allows no capture and reads no cipherd pod.

Before you roll the broker or the auth service back below that floor while the row lists a consumer, end the hold while a replica of the current build serves: its move to `released` clears the list.
A move by an older replica keeps the list beside a signature that does not cover it.
Current replicas read that row as unknown until one of them moves it again.

## The retirement window

The retirement window is a row of its own beside the hold's row in the secrets broker's database.
While it is open, one connection of the operator may write the key `legacy-relay` of the bucket `envoy_retirements`, which records that the legacy relay is retired ([Operator grant](nats-permissions.md#operator-grant)).
The step that retires the relay opens it just before that write and closes it just after, through `PUT /v1/nats-hold/retirement-window`, with the operator's token and a signature by the hold signing key.
`GET` on the same path reads it.
No `envoy-infra` command of this release opens or closes it.

- Each open and each close raises the window's gen by one and signs the gen it stores, so an old signature opens nothing.

- The window opens only while the hold's row is `released`.
  After a close or a lapse it opens again only once a hold has moved that row out of `released`, so a hold always gets in between two windows.

- The window lapses two minutes after its open, by the database's clock, which no signature covers.
  A close after the lapse is answered with the window as it stands, `lapsed` true, and stores nothing.

- While the window is open no hold starts, and none starts for 11 minutes after a lapse or after a close to `closed`: the longest that the operator's user lives, ten minutes, and the proof's one minute of clock skew.
  A close to `disconnected` says that the writer closed its connection first, and a hold starts right after it.

The broker answers a hold's start that the window holds off 409 `retirement_window`, names the window, and sends `Retry-After: 60`.
Every command that begins a hold prints that answer and asks again after each such wait, for up to 30 minutes, and then stops with the window named and the row still `released`.
So the window delays a hold by at most 14 minutes.

## Broker replica floors

Each broker replica keeps a floor of the
hold row (`holdRowFloor`, a `signedrecord.Floor`, in `internal/cipher/api`): the highest verified
gen it has served or written, with the digest of that row's signed lines and the latest time the
operator signed a row it took. A row put back below that gen, or another row at it, reads as
unknown, and so does a row at a higher gen signed more than five minutes before that time
(`signedrecord.SignedAtSkew`, the clock-skew allowance between operator processes): a row of an
earlier history of the tables, put back after a database restore or a log emptied or cut back,
whose gens started again below the old ones. A move or restore is judged by the same time before
it is written, so the broker never stores a row it would read as unknown. No move is made
from such a row, no route's 409 carries it as the row it refused against (it answers `below_floor`
instead), and a row a write's statement answers changed (a trigger, say) raises no floor, so the
operator never signs a move from a row a hold has moved past (a prepare row put back mid-hold, say).
It keeps the same floor of the retirement window, shared with the auth service's read of it.
It keeps a floor of each hold record it has written or served too (`recordFloors`): an older signed
record put back, or a record gone that no route deleted, reads as unknown, and the command that
reads it stops. The one record the routes delete, the cohort that `hold abort` from `prepare`
deletes, goes with the operator's signed delete kept beside the records in the same statement
(`nats_hold_record_deletes`), so every replica reads it as deleted, refuses a write of its key
again, and the abort's rerun passes on whichever replica serves it. A cohort gone with no delete
that verifies, or with one signed over an earlier gen than a replica saw, reads as unknown on each
replica that saw it, and so does a hold's journal gone or older: the cohort delete on a released
row reads a missing journal as no journal only on a replica whose floor never saw that hold's done
record, and refuses a journal older than one its floor saw. The residual: every floor is per
replica and lasts as long as its process, so a replica that starts again, or one that has not
served the row or a record since its newer gen, serves an older signed one put back as it would
the genuine one; production runs two replicas. Records carry no signed history of their own, but
a journal is bound to the row's signed log: each of its entries names the hold row it was written
under, so the restore reads a journal as unknown when an entry names a row this log does not hold
as a verified entry, as another history's journal put back alone does once that history wrote an
entry under a row it moved to (its release's done entry, written under its `released` row). It
does not refuse a journal from a fork taken while the row was `held` when the writer also puts
back that history's later log entries: every row its entries name is then the `held` row both
histories share or a row of that history's the writer put back, so it binds (one of the cases
that [still store](../README.md#restoring-a-lost-hold-row)). The other records (a
cohort, a conversion's saved set, the selection inputs) carry no such binding: after a database
restore, a replica that starts again reads them as the restore left them, an older signed version
or one gone included. A floor both replicas share, kept outside the database, is the fix if that
acceptance changes.

## Audit access to the operator identity

Run [`operator-token-minters.sh`](../scripts/operator-token-minters.sh) before applying the broker's
`operator` entry in `BROKER_NATS_SERVICES` and again before go-live. It reads declared and live
Kubernetes and Google Cloud grants to find non-human principals that can act as the operator,
reach the broker's credentials, or write the hold records. Use the shell's existing `kubectl`,
`gcloud` and `agent-secrets` sign-ins. The audit requests no new credential, does not impersonate
anyone, and writes only its working files and the requested report. It needs Bash 4.4 or later,
`jq` and `curl`.

From the repository root, pass the operator's project, cluster and Google service account, the
guarded broker workload and its storage, and the inputs from each program that declares grants:

```sh
bash packages/envoy/infra/scripts/operator-token-minters.sh \
  --project <project> --cluster <cluster> --gsa <operator-service-account> \
  --agent-namespace <agent-namespace> \
  --broker-account <broker-service-account> --broker-workload <namespace>/<service-account> \
  --sql-instance <instance> --db-secret <namespace>/<name> \
  --broker-state gs://<bucket>/<path> --signing-secret <secret-name> \
  --rbac-render <rbac-json> --iam-preview <pulumi-json> --report <report-json>
```

`--rbac-render` takes the JSON render of role-based access control (RBAC) objects;
`--iam-preview` takes `pulumi preview --json --show-sames` output. Give each flag once per input
file. Specify `--location` when the project has two clusters with the same name and
`--pool-project` when the workload identity pool is in another project. Add `--guarded` for each
additional namespace and Kubernetes ServiceAccount pair. Pass `--fleet none` only when the
pool project has no fleet, and `--rbac-only-member` only for a non-GKE member whose cloud grants
no access beyond Kubernetes RBAC.

| Exit | What the audit found |
| --- | --- |
| `0` | No finding and no unread evidence. Inspect `credited`, `residuals` and `allowances` in the report; they are not findings. |
| `1` | At least one finding naming a principal and right. `UNKNOWN` lines may also be present. |
| `2` | No finding, but at least one unknown, an incomplete run or a usage error. This is not a clean audit. |

The script removes an old report at the start of a run. A finding does not authorize a change;
read the indicated grant or the scope the audit could not read before using the result. The audit
credits the [broker pod fence](../scripts/operator-token-minters/broker-fence.json) only when both
the declared and live policies and bindings match and the surrounding workload checks pass.
That credit covers access to the broker's pods alone. Access through other pods in the namespace
can still reach the hold tables and appears in `residuals`. Use the
[audit script](../scripts/operator-token-minters.sh) for its checks and flags and the
[test script](../scripts/operator-token-minters.test.sh) for local test invocation.
