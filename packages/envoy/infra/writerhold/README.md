# writerhold: the NATS writer hold

`writerhold` is `envoy-infra hold` and the held commands of `envoy-infra buckets`,
`envoy-infra streams update|lower|lanes|session-age|census` and `envoy-infra store held-delete`.
It works on the clustered hub only, the StatefulSet
`envoy-nats` in namespace `envoy`.

While a hold is set, three things are true:

- the auth service admits no client but the operator (`natscallout`'s `held` refusal);
- every server of the hub has been restarted since that refusal began, so no connection made before
  it is still open;
- the operator's own grant (`natsgrant.Operator`) holds exactly what the hold's command needs.

The hold row, its log and each hold's journal live in the broker's Postgres. The operator reads
and writes them only through the broker's signed routes, `/v1/nats-hold/*` (package
`internal/holdrecord`). Every row and record is signed with the operator's hold key, and the
broker and the auth service each keep a floor that refuses an older signed record put back.

## Reading the hold: `envoy-infra hold status`

`status` changes nothing. It needs three things:

- `--broker-url`: the secrets broker's base URL;
- `--token-file`: a file holding the operator's Kubernetes ServiceAccount token for
  `envoy-operator/envoy-operator`, minted for the broker's NATS audience
  (`BROKER_NATS_K8S_AUDIENCE`), for example with `kubectl create token envoy-operator -n
  envoy-operator --audience <audience>`;
- `--verify-keys`: the hold's public signing keys, the broker's `BROKER_NATS_HOLD_SIGNING_KEYS`
  value.

```sh
kubectl -n envoy-operator create token envoy-operator --audience "$BROKER_NATS_K8S_AUDIENCE" > /tmp/operator-token
envoy-infra hold status --broker-url "$BROKER_URL" --token-file /tmp/operator-token \
  --verify-keys "$BROKER_NATS_HOLD_SIGNING_KEYS" [--hold ID]
```

It prints the verified row, then the journal of the hold the row names, or of the hold `--hold`
names:

```text
row: gen 7, phase held, hold "J7Ge6lY74jslyOppV9afTV", signed at 2026-11-21T16:20:01.123456Z
hold J7Ge6lY74jslyOppV9afTV: workflow buckets-restore, record gen 3, complete false, hold_gen 7
  1. hold set intent inputs probe_audience=["envoy-nats"] probe_expiry=2026-11-21T17:15:42Z probe_issuer=https://container.googleapis.com/v1/projects/<project>/locations/<location>/clusters/<cluster> probe_subject=system:serviceaccount:envoy-operator:envoy-hold-probe probe_token_sha256=<sha256 of the token>
  2. hold set done outputs exit.envoy-nats-0=exit 0 (Completed), graceful exit.envoy-nats-1=exit 0 (Completed), graceful exit.envoy-nats-2=exit 0 (Completed), graceful server_id.envoy-nats-0=<server id> server_id.envoy-nats-1=<server id> server_id.envoy-nats-2=<server id>
```

Each entry is its command and its state, then the `inputs` its intent recorded or the `outputs`
its done or stop entry recorded, each `key=value`, in key order. `hold set`'s intent records the
probe it admitted (see "The probe's refusal" below), and its done entry each restarted server's
id and how its old container exited.

The row's phase is `released` (no hold), `prepare` (a hold being prepared, with its cohort
record) or `held`.

If the broker answers `no_row`, `status` prints UNKNOWN and exits 2.
It infers no phase, including `released`, and changes nothing.
A row below the broker's floor or one that does not verify also remains UNKNOWN.
Writing a row is a separate operation: `hold restore` writes a lost row back, and
`hold restore --bootstrap` writes the first one (see "Restore").

## The commands

| Command | What it does |
|---|---|
| `hold prepare --workflow W --reason R --nats URL...` | Refuses a row that is not `released` (a second hold is refused), reads the live sessions' builds, which can refuse the hold too (see "The live sessions' builds" below), and otherwise moves the row to `prepare` under a new hold id and starts the hold's journal. While the broker's retirement window holds the move off, it asks again once a minute, for up to 30 minutes ([The retirement window](../docs/writer-hold.md#the-retirement-window)). It prints the hold id alone on stdout, so `id=$(envoy-infra hold prepare …)` takes it, and what it reports of the sessions on stderr. |
| `hold set (--hold ID \| --workflow W) --reason R --broker-cluster C --broker-namespace N --broker-deployment D --broker-digest sha256:H` | Runs the steps listed below and moves the row to `held`. Last before its intent it reads the serving broker (see "The serving broker's read" below) and prints what it read on stdout. |
| `hold abort --hold ID --reason R --nats URL...` | The way out of a hold: see "Abort" below. It takes `--nats`, since from `held` it removes the barrier key from every bucket before its row move (see "The barrier key at a hold's end" below), and a hub-restore abort reconciles the daemon stores on the hub. |
| `hold release --hold ID --reason R --nats URL...` | Ends a hold whose stops all left nothing changed, or whose workflow is complete. In hub-restore, each claim must first be on its expected disk, and after its row move it reads the disks again: a disk that changed between its check and its move (a restore outside any hold) is named, and it exits 1 with the hold released; a read that fails is UNKNOWN and claims no change. Last before its row move it removes the barrier key from every bucket, which takes `--nats` (see "The barrier key at a hold's end" below). On a row restored `released` from `prepare`, whose hold has not ended, it is refused, naming `hold abort`. |
| `hold restore [--bootstrap \| --hold ID] --reason R` | Writes a lost row back. See "Restore" below. |
| `hold prove --hold ID --restored T=D...` | hub-restore's proof of the disks a restore landed on: a restart of the hub by eviction, with step 4's proof of each restored server. |
| `hold measure --reason R --nats URL...` | Prints the largest message `ENVOY_NOTIFICATIONS` holds, as the stream's `max_msg_size` counts one. It prepares a hold of its own, reads the stream in it and aborts it. See "Measuring the largest message" below. |
| `hold keygen --signing-key-secret projects/P/secrets/operator-only-envoy-hold-signing` | Makes the operator's hold signing key and prints its public half. |
| `hold broker-check --broker-cluster C --broker-namespace N --broker-deployment D --broker-digest sha256:H` | The readiness read before a window: the serving broker's read that `hold set`'s preflight makes, through the same function, alone. It takes no `--hold`, writes no hold row, record or journal entry, opens no client of the broker's hold routes and sends the broker no request, and writes no Kubernetes object. |

Every command but `keygen` and `broker-check` takes `--broker-url`, `--token-file` and
`--verify-keys`. Every command that writes the hold takes `--signing-key-secret`. `set` and `prove`
also need:

- `--nats URL` (repeat), the hub's client URLs;
- `--probe-token-file`;
- the hub's Kubernetes objects, through `--kube-namespace` (`envoy`), `--statefulset` (`envoy-nats`)
  and `--configmap` (`envoy-nats-config`), read with the in-cluster or KUBECONFIG configuration.

### The live sessions' builds

The channel servers of `@sjawhar/claude-envoy` and `@sjawhar/codex-envoy` from 4.7.0 to 4.15.2 exit
when a hold refuses their first dial, and nothing restarts one. So every hold begins with a read of
each entry of `envoy_sessions`, which names its session's plugin and version. The read runs in the
one start that `hold prepare`, `hold set --workflow` and each `buckets`, `streams` or `store` command
with no `--hold` share (`startHold`), under the operator's `released` grant and before the row's move to
`prepare`: a refusal leaves the row `released`, takes no hold id and needs no `hold abort`.

- The hold is refused (exit 1), naming each session and its build, while an entry names either
  plugin at 4.7.0 to 4.15.2, both included, or at a version that names no release, an absent one or
  a prerelease among them. An entry counts whatever the age of its last heartbeat. End or update
  each session, then run the command again.
- `source` is the version of a channel server that Claude Code did not load from its plugin cache,
  such as a worker image's or a checkout's. The hold's report lists each such session, and no hold is
  refused for one. It also lists an entry whose value does not decode.
- The read is one direct get for each entry, `next_by_subj` from one above the last sequence read,
  until the server answers 404. Any other answer, none within 10 s, or a read past 5 minutes leaves
  the hold UNKNOWN (exit 2). A hub with no `KV_envoy_sessions` answers so too: make the bucket first
  (`envoy-infra buckets create`, or `buckets restore`).
- A `hub-restore`, `selection-recovery` or `buckets-restore` hold recovers from a loss, and starts
  whatever the read finds, with clients already cut off. It reports each session that the hold ends,
  and a read that failed, and records them in its journal's step-1 map, which `hold status` prints.

### How the hold reaches the hub

The hold reaches the hub's servers through a `Host` (`hub.go`). `KubeHub`, the one `envoy-infra`
takes, reads the objects above, reaches each pod's monitoring and client ports through the API
server's port-forward, restarts each pod by eviction under the disruption budget, and reads each
claim's disk through the Compute API. A `Host` reads and acts and decides nothing: every check this
document names is the hold's own, and a fact a `Host` cannot read is UNKNOWN. hub-restore records
and compares each claim's disk id, so on a `Host` with no persistent disks (no `DiskHost`) a
hub-restore `hold prepare` or `hold set --workflow`, `hold prove`, and hub-restore's `hold release`
and `hold abort` are UNKNOWN before the row moves. `cmd/envoy-infra` routes `hold`, `streams` and
`buckets` through `writerhold/heldcmd`, and `NewDeps` and `NewOperator` compose the same commands
over another `Host`; `envoy-infra` has no flag that selects one.

### Harness authorization observations

The runtime-exclusion harness can give its own host an observer from `writerhold/internal/dialobserve`.
The production command cannot import that package or set an observer through a flag, exported field or setter.
`RealDeps()` leaves observation disabled.
With no observer, operator and probe connections keep their original nats.go options and credential checks.

The `unenforcing-replica` case enables observation only after two topology checks.
Its immutable server configuration must bind and advertise clients and routes only at declared literal-IP endpoints, with a fixed configured route list.
`cluster.no_advertise` must suppress advertising client connect URLs.
It does not disable implicit route discovery.
The harness also reads each server's `/varz` once and requires `server_name` and client `port` to match that declared server.
Every listed `connect_urls` entry must belong to the declared client endpoints.
Matching responses can omit `connect_urls` or return null or an empty list, as client URL advertising is disabled.
A failed check leaves the original, unobserved constructor path and makes the case UNKNOWN.
Every observed initial URL must be plain `nats://<literal-IP>:<port>` inside that set.
On the operator alone, a detection-only reconnect callback checks pool URLs before nats.go resolves a hostname.
It returns no server and no delay, so nats.go retains its selection and backoff; the operator's unlimited reconnect count prevents callback-driven pool filtering.
The no-reconnect probe gets no such callback.
A later dial outside the declared set is still dialled without filtering or rerouting, but makes the case UNKNOWN, never PASS or RETRY.
The observed dial uses the same timeout and default MPTCP choice as nats.go for those literal-IP TCP endpoints.

One semaphore per case serializes each initial operator dial, each transparent reconnect and each probe dial.
Each window reads both auth replicas' decision counters before the dial and after authorization completes.
A connection wrapper ends the window at the complete PONG or `-ERR` after CONNECT, a read or write error, close, the same connection's next dial, or its completion timer.
The timer allows the TCP timeout and handshake timeout plus one second; it changes no socket deadline.
Partial protocol reads are joined for observation without changing the bytes returned to nats.go.
An incomplete handshake, overlapping windows, failed counter read or attribution timeout cannot establish attribution.
No observer or window-lock holder calls a `*nats.Conn` method.
The observer reads the signed row immediately before each real probe dial and records that dial's row phase.
Prepare admission must succeed.
For the report detector, every held-phase exclusion dial must have a measured authorization refusal.
A probe phase that cannot be read remains unplaced and cannot prove the report path.

A rejected initial candidate attributed to the unaware replica is closed before the command can use it and consumes the shared allowance.
Supplied connections retain nats.go's real reconnect path.
Changed protected data or command exit 0 is FAIL.
An admitted held-phase probe followed by the command's report step is also FAIL, before any RETRY, even without physical report evidence.
An isolated initial or reconnect authorization of a supplied operator connection, attributed by exactly one service admission to the unaware replica, is RETRY.
With a held row, exit 1 and unchanged protected data, PASS requires complete attributed windows, at least one attributed probe window, and every supplied operator authorization attributed to the aware replica.
Either exact probe-admission refusal remains a valid detector: the held-row probe or the restarted server's own-address probe, including when that detector observed admission.
The physically bound report refusal is a separate accepted path.
Its command finding must identify exactly one server ID, CID, user, account and exact client name.
A live `/connz` read on that server while the row remains held must match every field.
Both endpoints of its ESTABLISHED TCP socket must belong to the unaware broker generation the case launched with `BROKER_NATS_HOLD_READ=false`.
The physical PID, starttime and generation must match around the read, and no socket of the aware broker may match.
The report path also requires every held-phase exclusion probe dial to end in a measured authorization refusal.
A missing, changed, ambiguous or unavailable binding is UNKNOWN, as is any unplaced probe phase.
Other observations are UNKNOWN.
Evidence records each window's kind, connection and dial identities, row phase, before and after counters, deltas, and attributed replica or missing-attribution reason.
Each PASS names its deciding detection path, and report evidence includes the nonsecret connz, process and socket facts that bind its connection.
The command has a one-minute child deadline inside the four-minute case deadline, leaving time for the protected-state read, status and a retry.
New stack attempts and rejected candidates share one allowance of 20.

### The serving broker's read

`hold set` and `hold broker-check` take the serving broker as the window's selection names it:
`--broker-cluster` (the cluster's name as its GKE metadata server gives it), `--broker-namespace`
and `--broker-deployment`, and `--broker-digest`, the image digest (`sha256:<hex>`) whose build was
checked before the window. Both read it through one function (`Deps.ServingBroker`, a real run's
`InClusterRoute().Read`):

1. The route. The read goes through the operator's in-cluster Kubernetes client alone, never
   KUBECONFIG's, and only when `--broker-cluster` is the cluster the operator's Job runs in, the
   GKE metadata server's `cluster-name` attribute
   (`http://metadata.google.internal/computeMetadata/v1/instance/attributes/cluster-name`, with
   `Metadata-Flavor: Google`). A selection on another cluster, a metadata read that fails, or an
   in-cluster configuration that does not load leaves the read no route: UNKNOWN, naming the route
   it lacks. The namespace must be one where the operator's Role there gets Deployments and
   ReplicaSets and lists pods; a read the API server refuses (401, 403) is UNKNOWN, naming the
   missing authorization. A person's own login is evidence of the person's, never this read.
2. The pods. It gets the Deployment (absent is UNKNOWN), lists the pods its selector names, and
   keeps each running pod whose controller is a ReplicaSet, read by name with `get` and matched by
   UID, whose own controller is the Deployment, by UID. A pod of another Deployment, whatever its
   labels, and a pod no ReplicaSet controls are not read as the selection's. No running pod is
   UNKNOWN.
3. The digest. Every container of every pod kept must report `--broker-digest` in its
   `status.containerStatuses[].imageID` (`<repository>@sha256:<hex>`). A container at another
   digest is refused (exit 1), naming the pod, the container, its digest and the checked one; an
   `imageID` that names no sha256 repository digest is UNKNOWN.

It writes nothing. `hold set` makes the read last in its step 1, before its intent; a refusal or
UNKNOWN there stops the set as any step-1 reading does, with no intent written (a rerun of a set
whose intent is pending writes its stop). The cluster is compared by its bare name, as the
metadata server gives it, and init containers (`status.initContainerStatuses`) are not read. A
buckets or streams command that sets its own hold takes no selection, and its set makes no such
read.

### Rotating the hold signing key

Every signature names its key by id: it is `<key id>.<signature>` (`signedrecord.KeyID`, which
holds no key material). A retired signing key stays in `BROKER_NATS_HOLD_SIGNING_KEYS`, and in
every command's `--verify-keys`, verify-only, while anything it signed is stored: the hold row, a
log entry, a record, a record delete or a cutover row. It leaves the list only once the read in
infra/README.md ("Rotating the hold signing key") finds no stored row it signed; that section gives
the order of a rotation, and the exception for a key that leaked. A restore refused 409
`below_floor` whose message names a key id is the sign that a key left the list too early: list it
again, verify-only, and run the restore again.

### `hold set`'s steps

1. The preflight: the render from ConfigMap `envoy-nats-config` and StatefulSet `envoy-nats`, each
   server's `/varz`, `/routez`, `/leafz` and `/gatewayz`, and each protected stream. While the row
   is still `prepare`, the probe runs once and must be admitted, so its
   refusal in that hold cannot come from its own credential; a probe the hub refuses here stops
   `hold set`, naming the probe's error, before its intent and its move of the row. The probe's
   token is verified first as the auth service verifies it, against the published keys of the
   issuer it names, and the intent records the identity it proved (the admitted-probe record): the
   token's issuer, the subject the verifier answers, its audiences, and the sha256 of the whole
   token as read from the probe's credential file (never the token) with its expiry. Last, before
   the intent, the serving broker's read (above): every running pod of the selected Deployment at
   `--broker-digest`.
2. The row moves to `held`; the probe is refused.
3. The writer census: complete listings, literal destinations, push consumers, sources and message
   schedules. A listing that is not whole is UNKNOWN, with one exception: in a `selection-recovery`
   hold, a `STREAM.LIST` that answers `KV_envoy_session_consumers` missing while no reply to its
   STREAM.INFO, within the request's 10 s window, finds it (a leaderless group's members each
   answer, and only one with a local copy finds it). That is the stream assignment a
   `create-bucket --after-loss` that died during its restore leaves, which the server keeps for
   explicit cleanup and that command's rerun deletes. Any other `missing` entry, in any workflow,
   stays UNKNOWN.
4. The restart of every declared server, one eviction at a time under the disruption budget. Each
   restarted server is proved by its new server id, the pinned image's digest and tag version, its
   revision, and the claim on its recorded disk. The next eviction waits until each present
   protected stream's group has a leader with every copy current.
5. The meta barrier through `HoldBarrierStream`.
6. The report: every connection left is the caller's or the auth service's, read through `/connz`
   paged past 1,024.

`hold set` writes its intent before the row moves, and a step that refuses after it writes a stop.
Its rerun, `hold set --hold ID`, goes through the hold's admission like every command: it takes
the one-command lock and writes a new intent before it restarts anything, then runs the steps
again, and its done entry follows that intent. A buckets or streams command given `--hold` of a
hold whose `hold set` is not done (one `hold prepare` made, or one whose set stopped) runs that set
first, as `hold set` does.

### Every exit after an intent writes its stop

Every command's exit after its intent, an UNKNOWN included, writes the command's stop, which ends
the pending intent, so `hold abort` (or `hold release`, where the record allows it) is admitted
after it. That holds for an intent a killed run left too: its rerun's exits before its own
admission write that stop (`hold set`'s rerun and a held command's set rerun on the probe check,
`hold prove`'s on the probe check, a held command's on its hub connect). The exception is
`hold abort`'s and `hold release`'s exits after their row move: there the intent stays pending on
purpose, since their own rerun is admitted on it, reads the row released, and writes the done
entry the move left; a stop there would leave a released row whose journal no command ends, since
a released row admits `hold abort` only while the journal shows prepare
(TestHoldEveryExitAfterAnIntentWritesItsStop,
TestHoldAbortAndReleaseCutAfterTheirMoveLeaveTheirIntentForTheirRerun).

### The probe's refusal

Each dial of the probe, at `hold set`'s step 2 and at the proof of each restarted server in
`hold set`, `hold prove` and `RestartProveAndBarrier`, reads the probe's credential file again,
presents the token it read, and counts the server's refusal as the hold's only when this hold's
signed journal holds the admitted-probe record (a); the token is the admitted one by its sha256,
or one that proves the recorded identity (b); and it lapses after now plus the probe's 10 s timeout
(c). A token proves the recorded identity when internal/oidc's Verifier, the one the auth
service's NATS verifiers wrap (natscallout.PlatformTokens hands each token to the verifier of its
issuer among its `Verifiers []identity.CallerVerifier`, the identity registry's NATS verifiers: the
Kubernetes provider's for a projected Kubernetes token, the Google provider's for a Google
identity token), accepts it for the recorded issuer and audience: the same issuer, audience,
signature and expiry checks the auth service makes, against the issuer's published keys read as
the auth service reads them (oidc.NewKeys); and it names the recorded subject and audiences. The
providers themselves are not called: they live in the broker's packages
(`internal/cipher/identity/kubernetes` and `internal/cipher/identity/google`), which envoy-infra
does not link. A token the kubelet rewrote in place, for the same projected identity, passes.
Otherwise the dial is UNKNOWN, naming which check failed, and the command writes
its stop and ends. `hold set`'s rerun on a `held` row, `hold prove` and `RestartProveAndBarrier`
make the same check before they write or restart anything; set's rerun and prove's write the stop
of their own pending intent there too, so `hold abort` is admitted after any of them.

The verification reads the issuer's discovery document and key set over HTTPS, with no
credential: for the dispatch cluster's projected tokens,
`https://container.googleapis.com/v1/projects/<project>/locations/<location>/clusters/<cluster>`
and its `/jwks`, both of which answer 200 with no credential. The operator's Job reaches
them: the `envoy-operator` namespace has no egress policy, and the Job already reaches Google's
APIs. When either cannot be read, the dial is UNKNOWN (b), never a pass, and the command stops.

The residuals of this check:

- It proves the same probe identity signed by its issuer, not that the hub would admit it now. A
  probe entry dropped from the services the auth service lists between the admission and a later
  dial keeps the identity, so its refusal reads as the hold's.
- The issuer's discovery document and key set must be readable at every `hold set`'s first run,
  which verifies the probe's token against them before it dials, and at each later command that
  dials with a rewritten token. With either unreachable (or silent past its 10 s bound), the first
  run stops `hold set` UNKNOWN before the hold is set, which is safe, and a later dial is UNKNOWN
  and the command stops, as with any other UNKNOWN.
- A token of another issuer, subject or audience, or with a signature the issuer's keys do not
  verify, is refused, whatever its other claims say.

## Workflows and their commands

A hold has one workflow. Its journal admits only that workflow's commands, in order
(`holdrecord.Admit`):

| Workflow | Commands |
|---|---|
| `cutover` | `create-bucket`, `replay` (repeatable), `convert`, `streams census` |
| `rollback` | `restore --prepare`, `restore --key` (repeatable), `restore --finish` |
| `selection-recovery` | `create-bucket --after-loss`, `replay` (repeatable), `replay --final` |
| `buckets-recreate` | `buckets backup`, `buckets recreate`, which deletes only buckets the backup's signed done entry covers, each archive there and hashing to the sha256 it records |
| `buckets-restore` | `buckets backup`, `buckets restore --from` |
| `streams-update` | `streams update --barrier-capture` (repeatable), `streams lower`, which runs only after it, then `streams update`, which runs with or without the two |
| `streams-census` | `streams census` |
| `held-delete` | `store held-delete` |
| `hub-restore` | `hold prove` (repeatable), `streams census`, `hold abort` |
| `measure` | `hold measure`, which prepares the hold and aborts it. `hold set` is refused in it, so it never reaches `held`. |

Every command writes an `intent` entry before its first change, and then `done`, or `stop` with
what it left. A signal ends the command and not its entries. Once `hold release` or `hold abort`
is `done`, the hold has ended and no command is admitted in it: "the hold has ended: hold release
is done".

A held command's stop records every change its runs in the hold made and did not undo: each stream
it made or changed, each consumer or stream it removed, a retired stream among them, and this hold's
barrier key in each bucket the census put it in, which stays until `hold release` or `hold abort`
removes it. It records `unchanged` only when no run changed anything outside the journal and every
reading was whole. After an UNKNOWN it records `unknown: read <what the run read since its intent>; unread <what it
could not read>; <what the runs changed>`, never `unchanged`. `hold release` follows only stops
that record `unchanged`; over any other, `hold abort` is the way out. `hold set`'s own stops record
no such account: its restart and its meta barrier change no stored data, and release's rule reads
none of set's entries.

### Retired streams

Every held command begins with the topology table's retired list (`topology.Retired()`, today
`ENVOY_CI_REVISIONS`): the streams that no row declares now and a hub can still hold. It deletes each
one the hub holds, its consumers and messages with it, before it reads or changes anything else on the
hub, so no census, move or snapshot of that run meets one. The command's `intent` entry names the
delete first, under `retired.<stream>`, with the messages, bytes and consumers that go, and its `done`
entry records it under the same key. It prints `DELETED the retired stream ...`.

It deletes nothing where the table declares a stream of that name, or one with a subject that overlaps
a subject of the stream the hub holds, and prints `KEPT the retired stream ...` with that row. The
census then leaves the stream alone, a `LEFT` line.

A run cut between the `intent` entry and the delete, or after the delete, ends right when the command
runs again: it deletes what it still finds, and its `done` entry records the delete either way. A
command that fails after the delete names it in its stop, so `hold abort` ends that hold. `hold set`
and `hold measure` delete nothing: the first command run in the hold does. The held grant already
holds every request this takes (`STREAM.NAMES`, `STREAM.LIST`, `CONSUMER.LIST.*` and
`STREAM.DELETE.*`).

`streams census` reads and reconciles every family the broker's cutover rows hold (`session`,
`dispatch` and each `daemon/<P>`), as hub-restore's abort reads the daemon ones, and its convert
check refuses one whose row is not `done`. `--family` is optional; when any is given, the values
must be exactly the rows' families, or the census is UNKNOWN, naming each one missing or extra,
before it reads or removes anything.

The census's three readers (the recorded session consumers, the recorded fresh names and the daemon
stores' stream-id writer) are `envoy-infra consumer-names`', which this build does not carry:
`cmd/envoy-infra` sets none (no `Deps.Readers` on the `RealDeps()` it passes). So in this build
every `streams census` ends UNKNOWN (exit 2), naming the reader it lacks, before it sets or takes a
hold, and a hub-restore abort with daemon stores to reconcile ends UNKNOWN (see "Abort"). Both stay
UNKNOWN until a build sets those readers.

## Lowering a limit: `envoy-infra streams lower`

`streams update` makes and raises, and lowers no limit. `streams lower` takes each store that is
there down to its topology row's byte, message-count and per-message size limits and copies, and a
declared consumer down to its row's `max_ack_pending` where the held grant holds that consumer's
create, never `clickhouse-notifications`. It changes no other setting, writes no topology stamp, and
decides on every store before it lowers any: a refusal of one lowers none.

With no `--hold`, one process runs the whole route in one `streams-update` hold and ends it:
`streams update --barrier-capture`, `streams lower`, the final `streams update`, then `hold
release`, or `hold abort` when one of them fails or a signal interrupts the run. The signal ends
the running command and no write of the hold's record, and the release or the abort after it has
five minutes. When the abort fails too, the hold stays set and the command names it. With `--hold
ID` each word runs alone, for a person's rerun, and the hold stays set. The final update applies
the table version and inputs that the lower's done entry records, or refuses.

It refuses, naming the store:

- a lower age, unlimited to finite included, and a lower per-subject limit, since the server deletes
  stored messages by them;
- a byte or message limit that does not hold what the store stores with a reserve for later hold
  barriers: three barrier records on a store of more than one copy, two on a store of one;
- a byte or message limit of a store on which the hold puts no barrier (any but a barrier bucket,
  `ENVOY_NOTIFICATIONS` and `ENVOY_MAILBOXES`), and of one the server itself writes: a source other
  than the context source below, a mirror, a message schedule or a delete marker. No reading says
  what such a store stores;
- every run while a row's `max_msg_size` waits for its owner's input, before it sets a hold. In this
  build `ENVOY_NOTIFICATIONS`' row does, so every `streams lower` is refused.

It reads what a store stores behind the hold's own barrier on it, and an answer whose last sequence
is below the acknowledged barrier is no answer: the command ends UNKNOWN and lowers nothing. The held
grant holds no publish of the barrier subjects on `ENVOY_NOTIFICATIONS` and `ENVOY_MAILBOXES`, so a
byte or message lowering of either ends there.

### The context source

`ENVOY_NOTIFICATIONS` can take the context heads of `KV_envoy_context_records` through one source,
which nats-server runs with no client, so the hold stops none of its copies. Before `streams lower`
sets a lower byte, message or message size limit on the stream it drains that source: it puts a sync
record on `$KV.envoy_context_records.h.sync` and waits, at most two minutes, until the stream holds
the record's copy and the source's consumer, `envoy_context_heads_<epoch>`, acknowledges the record.
Only then does it put the hold's barrier and read what the stream stores. The done entry records the
drain under `context_drain`, or why there was none, as on a hub whose stream has no source.

A drain that fails or does not end in time leaves the command UNKNOWN, with no store changed; its
stop names the sync record. The held grant holds neither the put of the sync record nor the read of
that consumer yet, so with the source in place the command ends there. A source of any other shape is
refused as above. `hold set`'s preflight and the postcheck of every held command still refuse a
protected stream with any source, this one included, so no hold reaches the drain on such a hub until
they admit it.

### The auth floor

`streams update`, `streams lower`, `streams lanes` and `streams session-age` require `--auth-floor`,
the full id of a commit of `main`.
It identifies the first auth-service build whose grants deny the relevant captured subjects to
clients other than their declared publishers.
A missing or malformed one is a usage error before the command takes a hold.

`streams update --barrier-capture` adds the capture of `notifications.envoy.hold.barrier` to
`ENVOY_NOTIFICATIONS`, and nothing else, behind two reads:

- the ordinary floor's builds (`Deps.AuthBuilds`, `authreplicas.FloorGate`): every ReplicaSet with a
  running or terminating pod of `--auth-deployment <namespace>/<name>` runs only images whose
  revision GitHub compares as the floor or ahead of it;
- then the deny itself (`Deps.BarrierDeny`), right before the capture: the hub's static users and the
  auth service refuse the subject to every other client.

Where either does not pass, the stream stays as it was and `streams lower` does not start.
The deny's read takes two sources: the newest denied-families record of each ready pod of the deny
inventory, then the hub's static users and rollout, which `barrierread` reads through the context of
the `--auth-deployment` row.
Where the deny inventory or `--auth-deployment` names cipherd, the read is `wait:cipherd`: it shows
no deny, adds no capture and reads no cipherd pod.

Each also takes `--paused-consumer-floor`, the commit from which every build reads a hold row that
lists paused consumers ([Paused consumers](../docs/writer-hold.md#paused-consumers-a-hold-resumes)).
A malformed one is refused as the auth floor is.
No command of this release writes such a row.

The auth reads use three separate inputs.
`--auth-deployment <namespace>/<name>` selects exactly one routing row for the ordinary floor.
`--auth-placement-members` is the independently supplied comma-separated expected Deployment list
for placement and the paused-consumer floor; it is required with `--paused-consumer-floor`.
`ENVOY_AUTH_SERVICES` names the deny and hold-lift members from the hub's actual callout render.
A deployment whose cipherd runs before it answers the hub's callout names it in the placement list
and not in the deny list, and neither list is rebuilt from the rows or from what a read finds.

`--auth-target` is repeated, each value one compact JSON object:
`{"deployment":"<name>","namespace":"<namespace>","context":"<named-context>"}`.
Every field is a nonempty string.
Each expected placement or deny member matches exactly one row by Deployment name; the ordinary
selector matches exactly one by namespace and Deployment name.
Duplicate full triples, malformed rows, missing or ambiguous members, and rows outside the
operation's applicable union are refused.
An unknown or unusable named context is refused before auth requests or a hold begins.
The command uses neither the ambient current context nor an in-cluster or hub-client fallback.
The invocation supplies the kubeconfig and the rows.

The ReplicaSet reader lists the same complete sets twice, zero-count sets included, with unchanged
generations, and waits the largest observed template grace plus 30 seconds between them.
It refuses a grace above the 240 seconds counted by precheck, before waiting.
It reads no auth pod.

### The limits the journals record

A hold's journal records, per store, the limits a held command last confirmed on it and any it
intended after them (`holdrecord.StoreLimits`). Each command records its intent before its first
store update and the confirmed limits after, so a run cut between the two leaves the record no lower.
Each new hold copies the record from the hold that the released row names. When that journal is
missing or does not verify, the new hold records no limit of any store.

Beside the limits it records `max_msg_size_since`: the broker's time once the first `streams lower`
that left the store under a message size limit had completed. Every message larger than that limit was
stored before it. It is written once, and later holds and lowers keep it. A program that copies from
`ENVOY_NOTIFICATIONS` into a stream sized for that limit starts only when the first message that
`ENVOY_NOTIFICATIONS` stores is newer than that time plus 15 minutes.

`streams update` compares each row with the larger of the two, never with the hub's answer, which a
server that has not applied the newest update gives from an older configuration. It refuses a run
with a row below that, or with any finite limit of a store that has no confirmed one, before it
writes any store. Only `streams lower` records a store for the first time on a hub that has it.

## What an update records

Each `streams update`, `--barrier-capture` apart, writes its run to the ConfigMap that the input
`ENVOY_TOPOLOGY_REPORT` names as `<namespace>/<name>`, and writes none where the input is empty. The
start is written inside the hold before the first change to the hub, and a start that cannot be
written ends the run with nothing changed. The end is written before the hold ends: `passed`,
`refused` or `failed`, with what the run refused and left owed. A run that ends passed or refused also
records `session-max-age`, where it applied the age, and `lanes`, where it was given `--lanes`. An
update without `--lanes` never writes `lanes`. [The record](../docs/topology.md) states each key.

## An update that an apply follows: `streams lanes` and `streams session-age`

A deployment's program renders the lane key and the session age that the record holds. So each of
the two words runs one `streams update` in a `streams-update` hold of its own, records its end, ends
the hold by `hold release` or `hold abort`, and only then is the `envoy-cluster/` apply made, since the
topology Job that it starts cannot connect under a hold.

- `streams lanes --lanes` captures `notifications.envoy.brokerwake.>` and `notifications.envoy.notice.>`
  on `ENVOY_NOTIFICATIONS`. Without `--lanes` it is a usage error.
- `streams session-age --session-max-age D` applies a longer age of `KV_envoy_sessions`. No command
  shortens the age: the run changes no store, makes no apply and exits 1.

Both take exactly one of two forms, and refuse neither and both before they set a hold:

| Form | Who makes the apply |
|---|---|
| `--program-dir D --stack S --applier-credentials F` | The command. Before the hold it checks the Pulumi CLI's version and that the checkout is clean. After the hold it previews the program, applies that plan, and runs the plain `envoy-topology-check` CronJob as its read-back. |
| `--apply-by-caller --stack S --commit C` | The caller. The command runs no Pulumi and prints one line, `OWED apply commit=C stack=S`. |

The apply also follows an update that ended refused, since that run recorded its keys. With
`--program-dir` the refusal is then the command's exit code. With `--apply-by-caller` the command names
it on standard error and exits 0, so that its caller goes on to the apply. No apply follows an update
that failed, whose keys the record does not hold.

`--lanes`, on any of the words that take it, captures both lanes in one stream update or neither. It
captures neither while a consumer that no declaration names reads one of them, or while their deny is
not read back (`Deps.LaneDeny`). It then prints why, with the command to run again, on standard error,
leaves the lanes owed in the record and exits 0. A listener's durable and a session's consumer of its
own session's subjects are the lanes' readers; one in a fresh name counts only while a selection record
names it. This build has no read of the deny, so it captures no lane.

## The inputs of a held job: `--inputs` and `--list-inputs`

`streams update`, `lower`, `lanes` and `session-age` read their inputs from the file that `--inputs`
names, one `name=value` per line, where a name is a flag without its dashes. `--list-inputs` prints
each name with `required`, `optional` or `repeated`, and does nothing else. A name that the word does
not list is refused, and so is one given on the command line too. These come from the command line
alone: the credentials files, `--reason`, `--hold`, `--barrier-capture`, `--retention-row`, the
apply's form and the census's flags.

`ENVOY_TOPOLOGY_REPORT` is an input with no flag. A run with `--inputs` takes it from the file, and
any other run from the environment. A run with `--inputs` and no `--reason` records its word and
`GITHUB_RUN_ID` as the reason.

`auth-target` is a repeated input of the four streams words.
`auth-deployment` and `auth-placement-members` are their scalar selection inputs.
`ENVOY_AUTH_SERVICES`, like the report name, comes from the file alone with `--inputs`, and from the
environment without it.
The producer selects the routing rows for the operation's applicable inventories; a deny-only
selection carries no placement-only row.

## Replacing ClickHouse's consumer: `envoy-infra store held-delete`

`clickhouse-notifications` on `ENVOY_NOTIFICATIONS` is made by the topology Job alone, which changes
no consumer in place. So a change of its row reaches the hub in three steps, which one run of
`store held-delete` makes in this order: it deletes the consumer in a `held-delete` hold of its own
and ends the hold, the deployment's `envoy-cluster/` apply replaces the topology Job, which makes the
consumer again, and the read-back checks it against its row.

The run deletes the consumer only where all of this holds:

- the consumer is on the hub and differs from its row;
- the live Job's pod template label `envoy.theorem.dev/topology-job-key` is absent or is another
  string than the run's key, `held-delete-key` of the `--inputs` file. The label is read from the Job,
  never from a pod;
- a preview of the program with `ENVOY_RUN_HELD_DELETE=1` replaces or creates the Job. A replace alone
  is not enough: each rollout of the auth service replaces the Job too.

Otherwise it deletes nothing and prints `KEPT` with the reason, or `MISSING` for a consumer that is
owed to the Job. It then sets no hold, and goes on to the apply and the read-back.

Before the delete it reads the stream's retention. At interest retention a deleted consumer takes the
messages that it alone still wants, so the run first sets the stream to its row's limits retention.
Where the hub refuses that, the run deletes nothing and exits 1. It prints the consumer's settings,
floors and pending counts on a `BEFORE` line, and records them in the hold's done entry.

Exactly one of two forms says who makes the apply. The run refuses neither and both before its hold.

- `--program-dir D --stack S --applier-credentials C`: the command runs the pinned Pulumi CLI itself.
  Where the consumer is to be made again, it applies the previewed plan, whose run input raises the
  key. Where it was kept, it applies the program without the run input, so the key stays as last
  rendered. Then it makes a Job from the CronJob `envoy-topology-check` and judges the lines of
  `clickhouse-notifications` alone: a missing or differing consumer, or a check that did not complete,
  exits 1, and another row's difference does not.
- `--apply-by-caller --stack S --commit C --preview F --preview-commit C`: the command runs no Pulumi
  and no read-back. It judges the caller's `pulumi preview --json` output, which names no commit, so
  the caller states it. It prints `OWED apply commit=C stack=S`, with `ENVOY_RUN_HELD_DELETE=1` at the
  end of the line only where the consumer is to be made again. The caller's apply sets the variable
  exactly then.

A run that was cut is run again:

- while its hold stands, a run with no `--hold` is refused and names the hold. Run the command again
  with `--hold ID`: it goes on from what that hold's journal records, and ends the hold;
- after its hold has ended, run the command again as before. A consumer that is missing is owed to the
  Job, so the apply still raises the key.

This build has no inventory of the protected consumers (`Deps.HeldGrant`), by which the command knows
that the hub takes its delete. So every run is refused before it opens the broker or the hub.

## Abort

`hold abort` ends a hold:

- From `prepare`, it deletes the hold's cohort record and moves the row to `released`. It refuses
  when the journal holds `hold set`'s `done` entry, because such a row was put back by a database
  writer. A prepared hold with no journal at all, where `hold prepare` moved the row and its
  journal insert did not land, takes the same path: with no journal there is no `hold set` entry.
- In a set hold, it is admitted once a command has stopped and no intent is pending.
  It prints what each stop left.
  Last before its row move it removes the barrier key from every bucket (see "The barrier key at a hold's end").
- In hub-restore, after a done `hold prove`, it is admitted only after a stop. It then checks each
  claim against the newest done prove's disk, and names a proven disk that is gone (a 404, or
  another id under the name). Before it releases, it reconciles each daemon store of the
  `daemon/<P>` cutover rows (`--daemon-database P=<file>`, repeat), each at the address exactly
  one source names: the daemon's Deployment, or, for a project retired after the cutover, its entry
  of ConfigMap `envoy-operator/envoy-operator-retired-stores`. It releases only when every store is
  changed, gone or already consistent at such an address; a store both sources name, or neither,
  is left unreconciled, naming each source, and it stops, naming each store. Each store found gone
  (the server's SQLSTATE 3D000 answer, at the database and instance its source and the operator's
  file both name) is recorded in the journal: in the stop's reason beside the stores left
  unreconciled, and in the done entry as `gone.daemon/<P>`, beside `stream_id.daemon/<P>` for each
  store it rewrote. This build passes no writer of the stores (see the census above), so with any
  `daemon/<P>` cutover row this abort ends UNKNOWN (exit 2) and writes its stop.
- On a row restored `released` with its hold id while its journal shows `prepare` (no done
  `hold set`, not ended), it is admitted, deletes the cohort record and writes its `done` entry,
  which ends the hold. With no journal at all (a row lost in `prepare` before its journal was
  written), it deletes the cohort record alone and writes no entry, since there is no journal.
- A crashed abort's rerun runs the whole abort again. An abort killed after its row move writes its
  `done` entry when rerun.

## The barrier key at a hold's end

A held command's bucket barrier (`ReadBucket`, and the census's on `KV_envoy_session_consumers`) puts `$KV.<bucket>.hold.barrier`, with the hold id as its value, in the bucket it reads.
A command that stops leaves the key, and its stop names it.
Last before the row leaves `held`, `hold release` and `hold abort` remove it from every bucket it can be in, `KV_envoy_session_consumers` and each copied bucket (`removeBarriers`).
No reader, including an older one that does not skip the key, meets it once ordinary clients are admitted again.

- `STREAM.NAMES` is read once, and must be whole.

- Each bucket it lists takes `$JS.API.STREAM.PURGE.KV_<bucket>` filtered to exactly the key's subject, whatever its `STREAM.INFO` would answer.
  Then the key read back with `STREAM.MSG.GET` (`last_by_subj`) must answer `message not found` (10037).
  A stream purge by subject leaves no marker, where a KV delete or purge leaves one that the bucket's history of 1 keeps and an older reader reads.

- A bucket it does not list holds no key, and takes no purge, only by the census's absence rule: every reply to its `STREAM.INFO` within the window is `stream not found` (10059), with at least one.
  A leaderless group's member without a copy answers `stream not found` too, so one such reply proves nothing.
  The cutover and selection-recovery workflows can stand `held` with `KV_envoy_session_consumers` absent, and a stopped recreate can leave a copied bucket absent.

- Any other answer is UNKNOWN (exit 2): a listing that is not whole, a purge refused or unanswered, the key read back, a member that answers the stream present, a reply of another error, or none.
  The command writes its stop, the row stays `held`, and its rerun purges again: the purge removes the key whichever hold left it.

## Restore

`hold restore` writes a lost row back at the log's next gen. It sends `released` first, and `held`
only when the broker refuses `released` with 400 `bad_transition`: the broker's signed row log
decides, not the journal.

- The broker refuses `released` after a `held` row of a hold that has not ended, a row lost
  mid-hold. With `--hold ID` the row then comes back `held` with its id, and the hold's way out
  works as before: set's rerun, `hold abort` after a stop, or `hold release` with nothing changed.
  With no `--hold` the refusal says the broker refused a released restore while a hold is held,
  names the route's answer, and says the hold's id is the one `hold prepare` and `hold set` printed:
  no route lists the log, and `hold status` reads the lost row first. When the route admits the
  held restore, its message names the hold's id too. No row is written. A lost `held` row that
  listed paused consumers is not restored: the command holds no gate for a list
  ([Paused consumers a hold resumes](../docs/writer-hold.md#paused-consumers-a-hold-resumes)).
- After any other entry the row comes back `released`: with the hold's id when `--hold` names a hold
  that has not ended (a row lost in `prepare`, before `hold set`'s move, after an abort from
  `prepare`, or before the hold's journal was written), and the output says whether the hold's
  cohort record is still there, and names the next step, `hold abort`; with no hold id for a hold
  that has ended, or with no `--hold`. An id with neither a journal nor a cohort record is refused
  before anything is written, since the broker would take it after a `released` entry and no hold
  of it is left to end: restore with no `--hold`. After a `prepare` entry the broker stores
  `released` only with that entry's hold id (409 `hold_mismatch` otherwise), and the refusal names
  the hold the route's 409 names, with the `--hold` that restores it.
- `--bootstrap` writes the first row, and only into an empty log.
- A restore the broker refuses 409 `clock_skew` (this machine's clock and the broker's differ by
  more than the allowance, or the row would be signed before the latest row the broker accepted)
  or 409 `below_floor` (a log entry or journal it judges by does not verify, was signed by a key it
  no longer lists, or is below its floor) stores nothing, and the command is UNKNOWN, naming the
  code. Neither is a reason to send `held`.
- Each refusal prints the broker's message beside its code, quoted, since part of it (a record's
  hold id) is a database writer's choice. It names what was refused: the hold whose journal holds
  the restore and whether a held restore is admitted, the key id of a signature no listed key
  verifies, or the rows a database admin deletes or restores by hand when no route can clear them.

## Measuring the largest message

`hold measure` reads the headers of every message `ENVOY_NOTIFICATIONS` holds and prints the
largest size in bytes, as the stream's `max_msg_size` counts one: the stored header block and the
body.

```sh
envoy-infra hold measure --reason "size the message limit" --nats "$NATS_URL" \
  --broker-url "$BROKER_URL" --token-file /tmp/operator-token \
  --verify-keys "$BROKER_NATS_HOLD_SIGNING_KEYS" \
  --signing-key-secret projects/<project>/secrets/operator-only-envoy-hold-signing
```

Its stdout is one line, printed only for a read of every message. On an empty stream it prints
`messages=0`, and every value after it is `none`.

```text
stream=ENVOY_NOTIFICATIONS messages=48214 first_seq=90417 last_seq=138630 largest_bytes=60321 largest_seq=101222
```

- The hold. The run prepares a hold of the `measure` workflow and prints its id on stderr. A
  prepared row refuses no client, and the workflow admits no `hold set`, so no writer is stopped.
  The run aborts the hold on every exit: a whole read, a refused one, SIGINT and SIGTERM. A run
  that is killed, or that cannot reach the broker to end its hold, leaves the row `prepare`:
  writers go on, and no other hold begins until `hold abort --hold ID` ends that one.
- The read. It goes through one ephemeral push consumer, `hold-measure-<hold id>`: headers only, no
  acknowledgement, no filter, one copy in memory, delivering to the operator's own inbox. The
  `prepare` grant holds that create, and the `released` grant refuses it. The server sends at most
  8 MB of headers a second, since it closes a connection it gets too far ahead of, so the five
  minutes a read may take cover 2.4 GB of headers. No grant before `held` holds a consumer delete,
  so the server removes the consumer, within 6 seconds of the read's connection closing.
- A whole read. The deliveries carry no acknowledgement and no flow control, so one can be lost.
  The read is whole only when their sequences run from 1 to the message count the stream held when
  the server made the consumer. A message stored later is not part of it. A lost or repeated
  delivery, a delivery with no size, a lost connection, a signal and a read longer than five
  minutes are each UNKNOWN (exit 2): stdout is empty, and stderr says why, with how many messages
  were read and how many are missing once the read has begun. Run it again.
- The journal. It holds `hold measure`'s intent, then its done entry with the line's numbers, or its
  stop with the reason. `hold status --hold ID` prints them.
- The subject. Neither the line nor the journal names it, since a subject can hold a private issue's
  key. `largest_seq` finds the message.

The server delivers a message stored with an empty header block (`NATS/1.0` and no header) exactly
as one stored with none, so such a message measures 12 bytes small. Neither nats.go nor nats.js
sends an empty block.

## Creates after a restart

For a while after a hold's restart, JetStream's meta leader can still hold a restarted peer
offline, and it refuses to place a three-copy stream then (error code 10005, "no suitable peers
for placement"). The operator holds no `$SYS` user, so nothing it can read says every peer is back:
the create's own refusal is the only signal. `buckets recreate` and `restore` make each create
again while JetStream answers that code (`RetryPlacement`), every 250 ms and up to the
restart's limit, printing each retry; a restore's two runs share one limit, and the limit passing
is no cut restore, so no run follows and no leftover stream is searched for. `streams update` sends
its whole run again when a create or raise of its report failed with that code
(`streams.Finding.Err`), and the run's changes are those of every attempt. Any other error returns
at once. JetStream answers the same code for a stream no
retry can place, such as more copies than the cluster has members, so past the limit the command
is UNKNOWN naming the create, the code and the last refusal's text: a peer still held offline
reads "no suitable peers for placement, peer offline", and five copies asked of three members
reads "no suitable peers for placement" alone.

## Forced-order meta barrier setup

`TestForcedOrderHoldTheMetaBarrierListsOnceItsStreamIsGone` creates the barrier's identical one-copy memory stream before each schedule.
If its member leads meta, the fixture stops it until the other two elect a leader, then restarts it and waits for the cluster and stream to be ready.
The row verifies both leaders before arming holds; its production half still runs `MetaBarrier.Run`, including the real create request.
The setup depends on neither stream placement order nor a system-account stepdown grant.

## The proofs in CI

The proofs are Bazel test targets. `.github/workflows/ci.yaml` runs each one in a test leg whenever
the build graph says a change reaches it, as it runs every other test; no job, label or selector of
their own holds them. Every target below but `holdnative_test` is tagged `no-sandbox` and
`requires-network`, so Bazel runs it each time it is selected and reuses no cached result; the Go
ones among them run against the leg's Postgres (`BROKER_TEST_DATABASE_URL`) and fail, rather than
skip, without it.

| Check | Targets |
|---|---|
| `c-writer-hold-ci` | `//packages/envoy/infra/writerhold:writerhold_test` and its parts, every target of `//packages/envoy/infra/writerhold/race2153`, `//packages/envoy/infra/buckets:buckets_test` and its parts, `//packages/envoy/infra/writerhold/holdnative:holdnative_test`, and the two forced-order targets below |
| `c-runtime-exclusion` | `//packages/envoy/infra/writerhold/holdnative/holddriver`'s 54 parts, `holddriver_<release>_<case>_test` and `holddriver_<release>_<case>_<form>_test`, and `holddriver_census_test`, with the five error-path tests of `writerhold_test` as its controls |
| `c-streams-operator-made-ci` | `TestForcedOrderCensusBarrier` in the two forced-order targets, with `natsgrant`, `internal/bus`, `internal/streamset`, `internal/cipher/natscallout`, `infra/core` and `infra/streams` run whole by their own targets |

Every target is small, with a short timeout, a 60 s deadline and one shard. The Go targets build
with the race detector (`race = "on"`). `writerhold_test` links the nats-server the infra module
requires, 2.15.4, the release the clustered hub runs. Its cases run in parts
(`writerhold_cases.bzl`): each part names its top-level tests, or one subtest of a long test, by
`-test.run`, and `writerhold_test` runs the rest. `streams_test` and `buckets_test` split the same
way (`test_parts.bzl` beside each). Each part's required-cases check fails it when a test or
subtest it names did not run and pass, so a renamed case cannot drop out unnoticed.

`//packages/envoy/infra/writerhold/race2153` runs `./writerhold/` and `./buckets/` under `-race` on
2.15.3, the hub's earlier release: one cached action (`race_2153_binaries`) builds both race test
binaries with nats-server replaced in a copy of the module file, offline from `@go_module_proxy`;
`race2153_<part>` runs each part of `writerhold_test` and `buckets_test` with the same selection,
and `race2153_writerhold_test` and `race2153_buckets_test` run the rest. A skipped test fails its
target. No hub runs 2.15.3, so these targets and the driver's 2.15.3 parts below are tagged `manual`:
CI runs none of them, and `bazel test` runs the ones it names.

`holddriver_test`'s `TestRuntimeExclusion` runs one subtest per part, each part in a port window of
its own (`HOLDDRIVER_PORTS`), on 2.15.4, the release `testnats.HubImage` pins as the clustered
hub's image, and on 2.15.3: each of these 13 cases, but for `server-originated-write` and
`unsupported-topology`, whose forms each start a stack of their own, each form
(`<release>/<case>/<form>`):

- `existing-client`, `new-client`, `reconnect`, `new-ordinary-credential`;
- `operator-auth-only`, `queued-work`, `server-originated-write`, `unknown-row`;
- `unenforcing-replica`, `incomplete-restart`, `unsupported-topology`, `release`, `abort`.

`server-originated-write`'s forms are `sources`, `mirror`, `republish`, `subject-transform`,
`schedules` and `push-consumer`; `unsupported-topology`'s are `static-user`, `websocket`, `mqtt`,
`no-auth-user`, `accounts`, `imports`, `leafnodes`, `gateways`, `cluster-no-route-auth` and
`undeclared-route`. Each form writes a case report of its own that names its case and its form.
Each part's required-cases check (`holddriver_parts_check`) fails it when its case or form did not
run and pass. `holddriver_census_test` fails when a case without forms, or a form of a case with
them, has no part under either release, or a part names a case or form the table lacks.

`//packages/envoy/scripts:forced_order_writer_hold_linked_test` and
`:forced_order_writer_hold_v2_10_29_test` run the `TestForcedOrder` tests of `./writerhold` and
`./streams` with `forced-order-run.sh`, from race binaries that one cached action per server
(`forced_order_writer_hold_*_binaries`) builds on the hooked linked server and on v2.10.29, the two
servers `internal/testnats/testdata/hooked` holds hooks for. One skipped forced-order test fails the
target. They run every forced row and its control:

- `TestForcedOrderHoldACreateAcrossTheRestart`;
- `TestForcedOrderHoldTheMetaBarrierListsOnceItsStreamIsGone`;
- `TestForcedOrderHoldAKVWriteAcrossTheRestart`;
- `TestForcedOrderHoldBucketBarrierWithinOneTerm`;
- `TestForcedOrderHoldBucketBarrierAcrossTheRestart`;
- `TestForcedOrderHoldBucketBarrierLeaderChange`;
- `TestForcedOrderCensusBarrier`.

To read which of them a run executed, and each test's result, use the run's `ci-targets` and
`bazel-bep-<job>-<leg>` artifacts as `docs/testing/which-tests-a-ci-job-ran.md` says. A head whose
change reaches none of these targets runs none of them.

## Stated residuals

- The command bounds no restore gen of its own. `holdrecord.RestoreRow` and `Bootstrap` restore at
  one above the highest row gen their client has verified, and a new `hold restore` process has
  verified none. After a row loss the broker's per-replica floor of the row and its signature check
  are the guards.
- A prepared hold with no journal takes abort's `prepare` path. After a broker restart, whose floor
  of the records starts empty, a database admin who deletes a set hold's journal and puts back its
  signed `prepare` row makes the abort release it. The hold accepts this residual, which only a
  database admin can cause.
- The census and hub-restore's abort read ConfigMap `envoy-operator/envoy-operator-retired-stores`
  (`KubeDaemonDeployments`) with the operator's own Kubernetes identity, which needs `get` on it.
  That grant is the deployment's. Until it applies, the read is refused, so a census or an abort
  with any `daemon/<P>` cutover row ends UNKNOWN and changes no store: it fails closed.

## Refusals and exit codes

- 0: done.
- 1: refused, naming what. Examples: "no command has stopped"; a claim not on its expected disk;
  "the hold has ended"; a live session whose build a refused dial ends.
- 2: a usage error, or UNKNOWN, a reading that is not whole, which is never a pass. Examples: a
  record the broker answers below its floor; no hold row for `hold status` to verify; a daemon
  store left unreconciled; a monitoring page missing; a read of the live sessions' builds that did
  not reach its end.

The operator's grant per phase is `natsgrant.Operator`. Only the clustered hub is built: no
VM hub path, no `compute.instances.*` read, and no IAP forwarding.
