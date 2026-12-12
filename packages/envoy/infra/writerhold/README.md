# writerhold: the NATS writer hold

`writerhold` is `envoy-infra hold` and the held commands of `envoy-infra buckets` and
`envoy-infra streams update|census`. It works on the clustered hub only, the StatefulSet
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
hold J7Ge6lY74jslyOppV9afTV: workflow buckets-create, record gen 3, complete false, hold_gen 7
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
| `hold prepare --workflow W --reason R` | Refuses a row that is not `released` (a second hold is refused), and otherwise moves the row to `prepare` under a new hold id and starts the hold's journal. It prints the hold id alone on stdout, so `id=$(envoy-infra hold prepare …)` takes it. |
| `hold set (--hold ID \| --workflow W) --reason R --broker-cluster C --broker-namespace N --broker-deployment D --broker-digest sha256:H` | Runs the steps listed below and moves the row to `held`. Last before its intent it reads the serving broker (see "The serving broker's read" below) and prints what it read on stdout. |
| `hold abort --hold ID --reason R --nats URL...` | The way out of a hold: see "Abort" below. It takes `--nats`, since from `held` it removes the barrier key from every bucket before its row move (see "The barrier key at a hold's end" below), and a hub-restore abort reconciles the daemon stores on the hub. |
| `hold release --hold ID --reason R --nats URL...` | Ends a hold whose stops all left nothing changed, or whose workflow is complete. In hub-restore, each claim must first be on its expected disk, and after its row move it reads the disks again: a disk that changed between its check and its move (a restore outside any hold) is named, and it exits 1 with the hold released; a read that fails is UNKNOWN and claims no change. Last before its row move it removes the barrier key from every bucket, which takes `--nats` (see "The barrier key at a hold's end" below). On a row restored `released` from `prepare`, whose hold has not ended, it is refused, naming `hold abort`. |
| `hold restore [--bootstrap \| --hold ID] --reason R` | Writes a lost row back. See "Restore" below. |
| `hold prove --hold ID --restored T=D...` | hub-restore's proof of the disks a restore landed on: a restart of the hub by eviction, with step 4's proof of each restored server. |
| `hold keygen --signing-key-secret projects/P/secrets/operator-only-envoy-hold-signing` | Makes the operator's hold signing key and prints its public half. |
| `hold broker-check --broker-cluster C --broker-namespace N --broker-deployment D --broker-digest sha256:H` | The readiness read before a window: the serving broker's read that `hold set`'s preflight makes, through the same function, alone. It takes no `--hold`, writes no hold row, record or journal entry, opens no client of the broker's hold routes and sends the broker no request, and writes no Kubernetes object. |

Every command but `keygen` and `broker-check` takes `--broker-url`, `--token-file` and
`--verify-keys`. Every command that writes the hold takes `--signing-key-secret`. `set` and `prove`
also need:

- `--nats URL` (repeat), the hub's client URLs;
- `--probe-token-file`;
- the hub's Kubernetes objects, through `--kube-namespace` (`envoy`), `--statefulset` (`envoy-nats`)
  and `--configmap` (`envoy-nats-config`), read with the in-cluster or KUBECONFIG configuration.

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
The command has a one-minute child deadline inside the unchanged four-minute case deadline, leaving time for the protected-state read, status and a retry.
New stack attempts and rejected candidates still share one allowance of 20.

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
| `buckets-create` | `buckets create` |
| `buckets-recreate` | `buckets backup`, `buckets recreate`, which deletes only buckets the backup's signed done entry covers, each archive there and hashing to the sha256 it records |
| `buckets-restore` | `buckets backup`, `buckets restore --from` |
| `streams-update` | `streams update` |
| `streams-census` | `streams census` |
| `hub-restore` | `hold prove` (repeatable), `streams census`, `hold abort` |

Every command writes an `intent` entry before its first change, and then `done`, or `stop` with
what it left. Once `hold release` or `hold abort` is `done`, the hold has ended and no command is
admitted in it: "the hold has ended: hold release is done".

A held command's stop records every change its runs in the hold made and did not undo: each stream
it made or changed, each consumer or stream it removed, and this hold's barrier key in each bucket
the census put it in, which stays until `hold release` or `hold abort` removes it. It records
`unchanged` only when no run changed anything outside the journal and every reading was whole.
After an UNKNOWN it records `unknown: read <what the run read since its intent>; unread <what it
could not read>; <what the runs changed>`, never `unchanged`. `hold release` follows only stops
that record `unchanged`; over any other, `hold abort` is the way out. `hold set`'s own stops record
no such account: its restart and its meta barrier change no stored data, and release's rule reads
none of set's entries.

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
  held restore, its message names the hold's id too. No row is written.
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

## Creates after a restart

For a while after a hold's restart, JetStream's meta leader can still hold a restarted peer
offline, and it refuses to place a three-copy stream then (error code 10005, "no suitable peers
for placement"). The operator holds no `$SYS` user, so nothing it can read says every peer is back:
the create's own refusal is the only signal. `buckets create`, `recreate` and `restore` make each
create again while JetStream answers that code (`RetryPlacement`), every 250 ms and up to the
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

## CI proof groups and shards

The job `envoy-infra-hold` owns two configured groups: `envoy-infra-hold/writer-hold` and `envoy-infra-hold/runtime-exclusion`.
It uses the same Bazel plan as the other CI jobs, with no label, path filter or separate selector.
`.github/ci/configurations.json` declares their populations, race flags, disabled test-result cache and 900-second test timeout.
The job runs a literal matrix of seven coordinates: writer-hold legs `1` to `5`, `runtime-exclusion` and `forced-order`.
The planner divides the sorted writer-hold population into five contiguous shares before graph reach, and the `runtime-exclusion` coordinate runs that group's leg 1.
Each producer job is named `envoy-infra-hold / envoy-infra-hold (leg <coordinate>)`.
A coordinate with no planned work sets up no Go, cache, service read-back or Bazel and runs no proof step.
Each coordinate is a runner of its own, with its own Postgres service and the unchanged 32-minute job timeout.
That limit is not a measured timing or capacity result.
`envoy-infra-build` retains its other tests, vets and component-input proof, excluding the hold-owned subtrees.
`envoy-infra-go` retains its live-test group.

The writer-hold group covers the `writerhold` and `buckets` subtrees, except `holddriver_test`.
It runs `writerhold_test` and `writerhold_buckets_2153_race_test` in four shards each.
`writerhold_test` uses the rules_go shard runner, which assigns each top-level test to one shard.
`run_2153_race.sh` lists the top-level tests of `./writerhold/` and `./buckets/` with the same temporary module, server version, replacement and race flags that it runs.
It sorts the names, assigns each one to one shard and acknowledges Bazel's shard status file.
A skipped test in the run fails the target.
The runtime-exclusion group contains `holddriver_test` alone.
Its runtime proof has one parent and 26 bounded parallel cases, with at most four cases active, not runtime Bazel shards.
It covers each of these 13 cases on both deployed releases, 2.15.1 and 2.15.3:

- `existing-client`, `new-client`, `reconnect`, `new-ordinary-credential`;
- `operator-auth-only`, `queued-work`, `server-originated-write`, `unknown-row`;
- `unenforcing-replica`, `incomplete-restart`, `unsupported-topology`, `release`, `abort`.

When the writer-hold group is planned, the `forced-order` leg runs the existing forced-order commands concurrently in one step.
The profiles are linked (no `-server` flag), 2.15.3 and 2.10.29, each over `./writerhold/ ./streams/` in `packages/envoy/infra`.
Each command passes `-noskip`, so one skipped forced-order test fails the leg, as a skipped test fails each Bazel leg.
Each child has private temporary work and event directories.
The commands retain every forced row and its control:

- `TestForcedOrderHoldACreateAcrossTheRestart`;
- `TestForcedOrderHoldTheMetaBarrierListsOnceItsStreamIsGone`;
- `TestForcedOrderHoldAKVWriteAcrossTheRestart`;
- `TestForcedOrderHoldBucketBarrierWithinOneTerm`;
- `TestForcedOrderHoldBucketBarrierAcrossTheRestart`;
- `TestForcedOrderHoldBucketBarrierLeaderChange`;
- `TestForcedOrderCensusBarrier`.

A head whose change reaches none of the required targets has no result for these proofs.
Each proof leg refuses its planned share with missing or empty action labels or target lists.
It also refuses missing test logs and skipped selected tests.

## Reading the CI proofs

The `gh` CLI must already have read access to this repository's Actions runs and artifacts.

Run these commands from the repository root with the pull request's full head SHA:

```sh
python3 .github/scripts/writer_hold_proofs.py writer-hold --head <head>
python3 .github/scripts/writer_hold_proofs.py runtime-exclusion --head <head>
python3 .github/scripts/writer_hold_proofs.py streams-operator-made --head <head>
```

| CLI mode | Check ID |
|---|---|
| `writer-hold` | `c-writer-hold-ci` |
| `runtime-exclusion` | `c-runtime-exclusion` |
| `streams-operator-made` | `c-streams-operator-made-ci` |

Each command finds that head's newest `ci.yaml` pull-request run and retains its downloaded evidence.
Use `--run <id>` to select another pull-request run at that same head.

Use `--evidence <directory>` to choose a new or empty evidence directory.
Without it, online mode creates a `writer-hold-proofs-*` directory under nonempty `$TMPDIR`, or under `/legion/scratch/tmp` otherwise.
On other hosts, use `--evidence` to select a suitable storage path.

Online proof requires the run's `configured-plan` artifact, which `ci.yaml` retains for seven days.
Once that plan expires, Go-event artifacts alone cannot establish proof, even if they remain available.
Retain the complete evidence directory before expiry for parser-only offline reads.

The reader requires the named targets and rows, complete writer shard coverage, and executed race results with no skipped test.
It reads `configured-plan/configured-plan.json` and its digest-bound label files.
On a pull-request run, `GITHUB_SHA` is GitHub's test merge of the pull request's head into its base, not the head, and CI stamps that merge commit on the configured plan (its `head`, beside `ci_base_sha`) and on each leg's `invocation.json`.
The reader binds the plan and each invocation to that merge commit once it proves the commit.
Online mode keeps GitHub's record of the commit (`repos/<repo>/commits/<sha>`) in `merge-commit.json`, and that record must name the plan's `head` with exactly two parents: the plan's `ci_base_sha`, then the run's `head_sha`.
The run, its jobs, its artifacts and the forced-order manifest bind to the run's `head_sha`.
The reader reads only pull-request runs; on any other event `GITHUB_SHA` is the head itself.
It binds each selected leg to its own successful producer job, that job's attempt and interval, and the leg's artifact and native Bazel invocation times.
Every producer job of a proof belongs to the run's current attempt; only `changes`, whose configured plan a later attempt of the same run reuses, may belong to an earlier one.
A rerun of failed jobs alone leaves the legs that passed at their earlier attempt, so the proof then needs those producer jobs rerun with the failed ones, or the whole run rerun.
The runner records each forced-order invocation in `writer-hold-forced-order.json` of the forced-order leg's own `go-test-events-<check-run-id>/` artifact.
That manifest binds the pull request's head, the run and the attempt to the actual argv, child exit code, UTC start and completion times, and event-file SHA256.
Each invocation owns exactly one flat `forced-order-XXXXXX.jsonl` file, with its original basename.
The reader checks each invocation against the forced-order leg's step and every Go event against its invocation's time window.
A missing, duplicate, mixed, failed, skipped or cached result exits nonzero.
In online mode, exit 0 reports `state: "proven"` and `live_ci_proof: true`.
Each command prints its verdict as one JSON object on standard output and a one-line summary on standard error.

A job's success is insufficient when Bazel reaches only some required targets.
`writer-hold` needs all four targets: `writerhold_test`, `writerhold_buckets_2153_race_test`, `buckets_test` and `holdnative_test`.
The native writer and 2.15.3 wrapper each need all four shards.
Both must pass the five error-path controls:

- `TestHoldStopsWhenAnOrdinaryClientIsAdmittedDuringTheHold`;
- `TestHoldStopsWhenAServerRestartIsSkipped`;
- `TestHoldStopsWhenAStreamBarrierIsSkipped`;
- `TestHoldRunsNoCallbackAfterAFailedProof`;
- `TestHoldStopsOnAnAllowedServerOriginatedWrite`.

`writer-hold` also requires the create, KV-write and three bucket-barrier forced rows on all three profiles.
The meta-barrier row still runs in each profile.
`runtime-exclusion` needs its parent and all 26 version/case rows exactly once, plus the five native error-path controls.
A driver-only run is insufficient.
`streams-operator-made` reads the writer-hold group's Bazel record and the linked census-barrier row.
It adds no fixed target population and does not replace the owning packages' mandatory suite checks.
Both forced-order modes require all three invocations of the forced-order leg's step.

`--offline <directory>` judges retained evidence without a GitHub read.
An offline exit 0 reports `mode: "parser-only"`, `state: "parser-passed"` and `live_ci_proof: false`.
It does not establish live CI proof.
Offline mode expects the layout written by online mode:

- `run.json`, the run's latest jobs in `jobs.json`, `artifacts.json`, and `merge-commit.json`, GitHub's record of the run's test merge commit;
- `configured-plan/`, containing `configured-plan.json` and its digest-bound label files;
- each selected leg's `bazel-bep-envoy-infra-hold-<unit>-<leg>/` artifact;
- the forced-order leg's `go-test-events-<check-run-id>/` artifact, with its forced-order manifest, when the mode requires it.

An altered or synthetic evidence directory is a parser test, not CI proof.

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
  "the hold has ended".
- 2: a usage error, or UNKNOWN, a reading that is not whole, which is never a pass. Examples: a
  record the broker answers below its floor; no hold row for `hold status` to verify; a daemon
  store left unreconciled; a monitoring page missing.

The operator's grant per phase is `natsgrant.Operator(phase)`. Only the clustered hub is built: no
VM hub path, no `compute.instances.*` read, and no IAP forwarding.
