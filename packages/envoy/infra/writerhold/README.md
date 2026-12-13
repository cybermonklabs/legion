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
id and how its old container exited. In the recovery mode its intent records the recovery id
(`recovery_id`) instead, and its done entry also each gated server's gate and release (see "The
recovery mode" below).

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
| `hold set --recovery RID [--hold ID] --reason R --broker-cluster C --broker-namespace N --broker-deployment D --broker-digest sha256:H` | The recovery mode, the set of a hub that lost its quorum, its store or its region, in a `store-recovery` hold: see "The recovery mode" below. |
| `hold abort --hold ID --reason R --nats URL...` | The way out of a hold: see "Abort" below. It takes `--nats`, since from `held` it removes the barrier key from every bucket before its row move (see "The barrier key at a hold's end" below), and a hub-restore abort reconciles the daemon stores on the hub. |
| `hold release --hold ID --reason R --nats URL...` | Ends a hold whose stops all left nothing changed, or whose workflow is complete. In hub-restore, each claim must first be on its expected disk, and after its row move it reads the disks again: a disk that changed between its check and its move (a restore outside any hold) is named, and it exits 1 with the hold released; a read that fails is UNKNOWN and claims no change. Last before its row move it removes the barrier key from every bucket, which takes `--nats` (see "The barrier key at a hold's end" below). On a row restored `released` from `prepare`, whose hold has not ended, it is refused, naming `hold abort`. |
| `hold restore [--bootstrap \| --hold ID] --reason R` | Writes a lost row back. See "Restore" below. |
| `hold prove --hold ID --restored T=D...` | hub-restore's proof of the disks a restore landed on: a restart of the hub by eviction, with step 4's proof of each restored server. |
| `hold keygen --signing-key-secret projects/P/secrets/operator-only-envoy-hold-signing` | Makes the operator's hold signing key and prints its public half. |
| `hold broker-check --broker-cluster C --broker-namespace N --broker-deployment D --broker-digest sha256:H` | The readiness read before a window: the serving broker's read that `hold set`'s preflight makes, through the same function, alone. It takes no `--hold`, writes no hold row, record or journal entry, opens no client of the broker's hold routes and sends the broker no request, and writes no Kubernetes object. |
| `hold selection-ttl-audit --token-file F --nats URL...` | Reads every key of `KV_envoy_session_consumers` as the operator, outside any hold, and names each session's or listener durable's record that carries no `Nats-TTL`. It writes nothing, takes no `--hold` and opens no route of the broker. See "The selection bucket's TTL audit" below. |
| `hold selection-ttl-rewrite [--hold ID] --reason R --cutoff-read F --cutoff-switched-at T` | Writes each such record again with the record TTL, inside a `selection-ttl` hold, given the passing final cutoff read. See "The selection bucket's TTL audit" below. |

Every command but `keygen`, `broker-check` and `selection-ttl-audit` takes `--broker-url`,
`--token-file` and `--verify-keys`. Every command that writes the hold takes
`--signing-key-secret`. `set`, `prove` and `selection-ttl-rewrite` also need the three below
(`selection-ttl-rewrite` needs `--probe-token-file` only without `--hold`), and
`selection-ttl-audit` needs `--token-file` and the first and last of them:

- `--nats URL` (repeat), the hub's client URLs;
- `--probe-token-file`;
- the hub's Kubernetes objects, through `--kube-namespace` (`envoy`), `--statefulset` (`envoy-nats`)
  and `--configmap` (`envoy-nats-config`), read with the in-cluster or KUBECONFIG configuration.

### How the hold reaches the hub

The hold reaches the hub's servers through a `Host` (`hub.go`). `KubeHub`, the one `envoy-infra`
takes, reads the objects above, reaches each pod's monitoring and client ports through the API
server's port-forward, restarts each pod by eviction under the disruption budget, and reads each
claim's disk through the Compute API. For the recovery mode it also reads each pod's start gate,
deletes a pod and annotates one (`RecoveryHost`). A `Host` reads and acts and decides nothing:
every check this document names is the hold's own, and a fact a `Host` cannot read is UNKNOWN.
hub-restore records and compares each claim's disk id, so on a `Host` with no persistent disks (no
`DiskHost`) a hub-restore `hold prepare` or `hold set --workflow`, `hold prove`, and hub-restore's
`hold release` and `hold abort` are UNKNOWN before the row moves; on a `Host` that is no
`RecoveryHost`, `hold set --recovery` is UNKNOWN before it writes an entry. `cmd/envoy-infra`
routes `hold`, `streams` and `buckets` through `writerhold/heldcmd`, and `NewDeps` and
`NewOperator` compose the same commands over another `Host`; `envoy-infra` has no flag that selects
one.

Every command that connects to the hub (`--nats`), `envoy-infra store restore|new-epoch --as
operator` among them, connects as the operator, named `envoy-infra hold legion@<commit>
selection-ttl` (`ConnectOperator`, with the name `infra/internal/operatorname` writes, which every
test that connects as the operator presents too): its build, then the word
`selection-ttl`, in the order every bus client names itself. The held grant writes the keys of
`envoy_session_consumers`, so once the broker's `BROKER_NATS_REQUIRE_SELECTION_TTL` is on the auth
service refuses a held operator whose name lacks the word (`cmd/cipherd/README.md`, "The NATS auth
service's client-name words"). A build that holds no commit names the word alone after
`envoy-infra hold`.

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

### The session mailbox's exact republish

Only a build that declares `ENVOY_MAILBOXES` with republish from `notifications.envoy.mailbox.session.>` to `envoy.live.session.>` can admit that republish.
No broader wildcard, other prefix, placeholder, function or headers-only republish is admitted.
The mailbox stays protected: sources, mirrors, subject transforms, schedules, subject delete-marker TTL and a sealed mailbox remain refused, and `allow_msg_ttl` needs its declaration.
A stream named `ENVOY_MAILBOXES` that the build does not declare stops the census; the census does not delete it as an undeclared stream.
`topology.MailboxFixedSettings` declares the production mailbox settings, and `topology.TransfersFixedSettings` declares the transfer bucket's fixed settings.
Neither supplies capacity or appears in `topology.Declared` or `DeclaredFor`, so production provisioning creates neither store.
Their owner must supply capacity in table rows derived from these declarations.

The declaration is not the safety proof.
The preflight, the census, a held command's reading before its change and its postcheck compare the whole destination language against every protected subject, every declared subject and every subject of every listed stream, including the mailbox itself.
They use the complete `STREAM.LIST` reading checked against `STREAM.NAMES`; a missing stream's configuration, an unreadable list or a list that is not whole supplies no proof.
A proof that fails before a held command's change stops the command before its callback runs.
A proof that fails at the postcheck fails the command, which writes its stop, and the hold stays held.
The streams census reuses the same complete inventory inside its existing meta barrier and decides nothing until that barrier succeeds.
The make, raise and lower paths also require the complete inventory before changing any row when their rows include the mailbox.
They keep the exact republish, declared message TTL, atomic publishes, 72-hour duplicate window, purge denial and disabled direct reads.
Every create of a declared store carries its row's `allow_atomic` and every update keeps the deployed one (`topology.WireConfig`), which the legacy client configuration does not represent.
Every other stream keeps its existing repair and refusal rules.

An operator's mailbox write can emit a live frame during a hold.
Disjointness prevents that frame becoming a second stored write; it does not promise silence on the live subjects.
Kept streams gain no expiry tolerance: their identity, sequence and written-message accounting stays exact, and only a declared consumer source's verified copies (below) add to a kept destination's writes.
Restored streams keep the existing archive verifier and its terminal failure rules.

`TestMailboxRepublishHoldContract` runs in `writerhold_test` linked to nats-server 2.15.3 and in `run_2151_race.sh` linked to 2.15.1.
It uses `topology.MailboxFixedSettings` with only a fixture byte capacity and one replica, and per-fixture permissions; it declares no production capacity or account layout, and a different linked version fails rather than skips.
It publishes session and role mail, checks the live frame, and proves an admin purge is refused without losing either stored message.
The streams make, raise, lower and census tests read the same fixed declaration and check that its settings survive each command.
The production prepare grant still lacks the mailbox's info and the complete listings that its preflight needs; it cannot prove this exception.
Owner-supplied capacity, a provisionable topology row derived from the fixed declaration and the corresponding grants remain prerequisites for the full command route.
Account blocks remain refused.

### A row's exact consumer source

A row may declare one `topology.ConsumerSource`.
The writer hold admits only that source at the epoch its durable names, with the origin's consumer in the declared shape, its declared filters and an explicit positive start sequence.
Another origin, consumer, filter, transform, start setting, second source, mirror or schedule remains refused.
A leftover consumer of an earlier epoch on the origin must deliver to its own epoch's deliver subject, or the source is refused: delivering to the current epoch's subject, it would write into the destination through the source, a writer the stream-subject checks below do not see.
That is the hold's one rule of a leftover; the streams commands judge the rest of its configuration (`infra/README.md`, "`envoy-infra streams`").
Both the destination and origin enter the protected inventory, including the stream reads before and after a held change.
The census still refuses every other push consumer delivering onto a protected subject.

The preflight, census and postcheck compare the source's destination languages with `$KV.>`, every other declared stream and every other listed stream.
Each language must fit inside its destination row's declared subjects.
Only that route into its own destination is exempt; the destination's complete subject inventory stays protected against every other writer.
The epoch consumer's delivery subjects may be captured by no stream.
These checks require the complete `STREAM.LIST` inventory checked against `STREAM.NAMES`; an unreadable configuration or incomplete inventory supplies no proof.

Immediately before the held change callback, `readBeforeChange` requires the destination's leader to report zero lag, no source error and source activity within nats-server's 10 s stale bound.
It then captures the origin's `envoy_stream_id`, creation time and last sequence.
For each declared filter, it reads every stored origin record from the epoch consumer's explicit start through that captured sequence with `STREAM.MSG.GET` and `next_by_subj`.
The largest eligible sequence is the filtered-origin boundary; an excluded tail does not extend it.
For each eligible origin record, the proof finds its copy among the destination's messages on the transformed subject, read with `STREAM.MSG.GET`, which the stream's leader answers: the subject's last message where one record maps to the subject, else every message on it.
The copy must hold the record's payload, its other headers and the exact `Nats-Stream-Source` nats-server writes.
That header binds the copy to its origin sequence, the origin's server incarnation, this epoch's consumer and the declared filters and transforms.
A lag reading or a last copied sequence alone cannot conceal a missing earlier copy.
Closing reads require the origin's identity and state, and the destination's leader, incarnation, state and source epoch, to stay unchanged.
An unproved boundary stops the command before its callback, and an unreadable answer stops it UNKNOWN.
The proof changes no consumer or stream.
Its baseline is the epoch, the origin's `envoy_stream_id`, creation time and last sequence, and its own reading of the destination.
`readBeforeChange` then requires step 1's reading of the destination to hold the proof's creation time, `last_seq` and message count; any other is an unproved boundary before the callback, since a copy may have landed between the two readings.
That step-1 reading carries the baseline to the postcheck.
The preflight's reading carries none, and from it the postcheck counts no copy.

`TestMailboxRepublishHoldContract` exercises the same path with `testnats.SourceRows`, a stamped test origin and fixture-only read permissions.
No production row or grant declares this source here.
A production row needs the origin's identity and the operator's reads: both streams' info, the origin's consumer list and epoch consumer info, and `STREAM.MSG.GET` on both streams for the drain proof and the postcheck's copy count.
The prepare phase also needs the complete stream inventory and source admission reads.

The postcheck of a kept destination whose step-1 reading carries a baseline first requires its source to still name the baseline's epoch.
The origin's `STREAM.INFO`, which the source's admission reads, must still show the baseline's `envoy_stream_id` and creation time; that one reading serves both checks.
Another epoch, another origin incarnation or a destination with no source is refused, whether or not a new record arrived.
Only when the destination's `last_seq` exceeds step 1's plus the command's writes does the postcheck read each destination record above step 1's `last_seq` through its own reading's, with `STREAM.MSG.GET` and `next_by_subj`, which the stream's leader answers; otherwise it sends no further request.
A record with no `Nats-Stream-Source` is no copy: only the command's own account can explain it.
A record with one counts once, by its own destination sequence, even when another copy names the same origin sequence.
Its header must name the declared origin with the baseline epoch's consumer, a positive origin sequence, the exact filters and transforms, an original subject that the first declared transform taking it maps to the record's subject, and the baseline origin's identity.
The origin must still store a record at that sequence on that subject, with the copy's payload and other headers.
Any other record that carries the header is refused.
The kept checks become `last_seq` equal to step 1's plus the command's writes plus the verified copies, and, when either is positive, the message count step 1's plus both less the replaced keys.
No count comes from the sequence difference, lag or the source's last copied sequence, and no other tolerance is added.

This rule proves that the server stored each counted copy on the declared route at the proved epoch from the proved origin incarnation, and counts it.
It compares a copy with the origin record only because that same incarnation still stores it.
For a copy of an earlier origin incarnation it would prove no byte equality, so such a copy is not counted.
This adds no epoch-transition, origin-restore, restored-destination mutation or loss-mark replacement account, and no prior-epoch completion proof; those routes get no exception to the existing refusal rules.

### The source-closure proof

`proveSourceClosed` (`sourceclose.go`) proves, after a step has removed a kept destination's source and the hub answered the removal, that no original member of the destination's Raft group still runs a source handler for it.
No command calls it: it is the check a source-transition step makes between removing a source and attaching the next one.
It changes nothing.
It takes the destination's row and the step's record from before the removal: the stream's Raft group and every original member of that group, each by its pod and `server_name`.

It reads each member's HTTP monitoring port through the hold's `Host`: `KubeHub` reaches it through the API server's port-forward, as every other monitoring read of the hold does.
It reads only under the operator's own Kubernetes identity, a `KubeHub` made with the in-cluster configuration of the operator's Job.
Outside a cluster `openOperator` falls back to KUBECONFIG's configuration; a `KubeHub` made with it leaves the proof no route, UNKNOWN before any read, as the serving broker's read (above) has none.
A person's own login is evidence of the person's, never the operator's.

Each reading below is made on every original member before the next one starts:

1. `/varz`: `server_id`, `server_name`, `version` and `start`, the `server_name` the recorded member's; and the member's incarnation, for `KubeHub` its pod's UID and its `nats` container's id and restart count, read with the get on the hub's pods the operator already holds.
   They open a bracket the last reading closes.

2. `/raftz?group=_meta_`'s `committed`; the greatest is the boundary.
   The meta leader committed the removal before the hub answered it; on the clustered hub, whose three servers each hold every three-copy stream, that leader is a member, so the boundary is at or past the removal.
   On any hub, each member's `/jsz` below is what shows the removal installed.
   No `applied` index read before the boundary serves: nats-server answers an update before its `applied` index moves past it.

3. `/raftz?group=_meta_`'s `applied`, which must reach the boundary.
   Then `/healthz?js-meta-only=true`, which must answer `ok`: nats-server answers it only once the meta layer has left recovery, has a leader and is current with it.
   While it recovers, the meta layer stages each update and still moves `applied`; it installs what it staged before recovery ends, so this read after `applied` shows the boundary installed, not only staged.
   Then `/jsz?acc=$G&streams=true&config=true&raft=true`, which must show the destination with no source in the configuration the member runs (`config.sources`) and in the recorded group (`stream_raft_group`).
   Then `/raftz?acc=$G&group=<group>`, whose members, the server and its `peers`, must be the recorded ones exactly, with no membership change pending (`known`).
   Last, the members must agree which server each node of the group is.

4. `/ipqueuesz?all=true`, one unfiltered answer, which must not hold `[ACC:$G] stream sources '<stream>' msgs`, looked up by that exact name.
   That is the one queue the stream's leader holds for every source's messages while it runs any source; the leader drops what it holds and unregisters it at its next 10 s source check once it runs none, and as it stops leading.
   The same answer must hold the stream's own queues, `[ACC:$G] stream '<stream>' messages` and `[ACC:$G] RAFT '<group>' committedEntry`, which every member holding the stream registers: without them the answer shows nothing of the stream.
   Without `all=true` nats-server leaves out every idle queue, and its `queues` filter keeps only the names holding its text, so the proof sends neither.
   A missing, filtered, idle, partial or error answer is UNKNOWN, never absence.

5. The group's `/raftz` and the meta group's again, each with the same node and peers, the meta group's indexes no lower; then `/varz`, with the same `server_id`, `server_name`, `version` and `start`, and the same incarnation.
   A changed process, incarnation, group, peer set or metadata history refuses.

A finding refuses and an answer that is not whole is UNKNOWN, each naming the member and what failed.
A pass returns a certificate of every reading: the boundary, the queues looked up, and each member's `/varz`, incarnation, meta `committed` and `applied`, and both groups' node and peers.
A destination of one copy has no Raft group, so its proof is UNKNOWN.

The queue's absence shows that no member's handler can take another message from the source.
It does not cover a message the handler had already handed to the destination's group as a proposal, which can still commit after the queue is gone.
So the attach step's check that the next source's copy landed at the destination's leader, and the final enumeration of every copy through the final boundary, stay required.

The queue names and their lifecycle are nats-server internals, read from 2.15.1 and 2.15.3 (`stream.go`'s `newStream`, `setupSourceConsumer` and `processAllSourceMsgs`, `raft.go`'s `startRaftNode`); a pin upgrade reads them again.
`TestSourceClosureProof` runs the proof on the real answers of a three-member hub, in `writerhold_test` linked to 2.15.3 and through `run_2151_race.sh` linked to 2.15.1: it refuses while the destination runs its source and on the leader's real source queue, and passes once the source is removed.
Its other rows each plant one fault in one member's real answers and must refuse or be UNKNOWN.
The KUBECONFIG identity's refusal is `TestSourceClosureReadsOnlyThroughTheInClusterIdentity`'s, on a fake API server.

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

### The recovery mode: `hold set --recovery`

`hold set` cannot run on a hub that lost its quorum, its store or its region: its preflight reads
every server's `/varz`, its restart evicts through the disruption budget and waits for led
groups, and its census and meta barrier need a meta leader. Such a hub's servers that lost their
stores wait at the start gate, the init container `start-gate` (`docs/nats-hub.md`, "The start
gate"), and must not start before no connection but the auth service's remains. `hold set
--recovery <recovery id>` is the one way into the mode that sets such a hub's hold, in a
`store-recovery` hold: with no `--hold` it prepares one, with `--hold` it sets that prepared hold,
and any other workflow is refused (exit 1) before anything reaches the hub; `--recovery` beside
another `--workflow`, or with an id that is empty or holds white space, is a usage error. It takes
the hold's flags as `hold set` does, and dials neither `--nats` nor the probe: it reaches the hub
through each server's monitoring port alone, since a hub whose servers are gated, or whose
survivor is not Ready, has no pod behind its Service. Its steps:

1. The preflight, which writes nothing: the render, then each declared server. A server runs when
   its nats-server answers `/varz` through the port-forward, whatever its pod's Ready condition
   says: a survivor restarted with no meta leader fails the chart's `/healthz` startup probe until
   the release. A server that does not run is gated when its start gate's state proves it: its
   init container `start-gate` runs, its pod holds no `envoy-start-gate-release` annotation, and
   the hub's ConfigMap holds no `bootstrap-release` key. A server that neither runs nor is gated
   is UNKNOWN, naming it. Then each running server's `/jsz?accounts=true&streams=true`: a hub with
   a meta leader whose every protected stream exists and has a leader is refused (exit 1), naming
   `hold set` without `--recovery`, whose evictions a healthy hub always takes; an absent protected
   stream reads as one with no leader, so a new hub or one whose stores are all lost is held. Last,
   the serving broker's read, as `hold set`'s.
2. Its intent, recording `recovery_id`, then the row moved to `held`, so the auth service refuses
   every client but the operator, then one authorization timeout.
3. Each declared server in order. A running one is restarted by a pod delete, never an eviction,
   and read until its new nats-server answers `/varz` with a new `server_id` and every running
   server's routes, leafnodes and gateways pass step 1's checks of `hold set`; the new pod is not
   awaited Ready. A gated one is recorded `gated`, its gate's state read again in place of the
   restart; one whose gate no longer holds it (released by anyone else since the preflight) may
   have started before the row was held, so the mode stops UNKNOWN, and its rerun restarts it if it
   runs. It skips the probe, the led groups, the writer census and the meta barrier, which need a
   meta leader.
4. The connection list of every running server, read as `hold set`'s report reads it (`/connz`
   paged past 1,024, read again an authorization timeout and a second later while a connection is
   unresolved), with each server's routes, leafnodes and gateways. The mode holds no connection,
   so every connection must be the auth service's; another one listed at two readings is refused
   (exit 1), naming it, and no gated server is released. With no running server the list is empty.
5. Each gated server released with the recovery id: its pod annotated
   `envoy-start-gate-release=<recovery id>`, as `kubectl annotate` does. Then its done entry:
   `server_id.<pod>` and `exit.<pod>` for each restarted server, `gated.<pod>` (its gate's state)
   and `released.<pod>` (the recovery id) for each gated one.

A refusal before its intent writes nothing; every exit after it writes `hold set`'s stop, so its
rerun (`hold set --recovery <recovery id> --hold <hold id>`) or `hold abort` is admitted. A rerun
whose set intent is pending must name the recovery id that intent recorded. The store's recovery
then runs in the hold as the operator: `envoy-infra store new-epoch` or `store restore`, then
`hold release`. The mode deletes and annotates the hub's pods, which the operator's Role must
grant: `delete` and `patch` on the hub's pods, beside the gets it already holds.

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
| `store-recovery` | `store restore` (repeatable), `store new-epoch`: each is final; one restore completes the record only after every store of its chosen complete run succeeds |
| `selection-ttl` | `hold selection-ttl-rewrite` |

`store-recovery` is the hold of `envoy-infra store restore` and `envoy-infra store new-epoch` run
`--as operator` (package `infra/store`). Its hold set expects every protected stream possibly
absent, since a lost store or region loses them all. One `store restore` takes every store the
topology table marks for backup from one complete manifest, selected with `--bucket`,
`--manifest-prefix` and `--lost-at`. It checks the whole run before setting a hold, and every target
before clearing any target. A store outside the
streams the preflight reads, such as the CI events stream `ENVOY_CI_EVENTS`, is the restore's
extra stream (`HeldCommand.ExtraStreams`): its info is the held operator's grant's alone, so the
preflight, under the prepare grant, never reads it. The restore reads it under the held grant
right before its change, as expected absence when the store is lost.
After each data restore returns, the restore verifies the physical records against its authenticated archive.
Postcheck requires that same verifier for every restored stream and uses its exact closing `STREAM.INFO`, taken after the last snapshot chunk, for its reading and server-writer checks.
The verifier keeps the first server-time/leader-tenure baseline and the original 60-second expiry-settle deadline across both calls.
It compares records with individual expiry, never a message-count shortfall budget; kept/recreated write and replaced-key invariants remain exact.
On a hub that lost its quorum, its store or its region, its
set is the recovery mode (`hold set --recovery`, above), which prepares this workflow's hold. A
command client or a broker built before the workflow refuses its commands ("the workflow does not
admit this command"), so the broker that serves the hold routes must carry this table before a
held restore runs in production.

The restore intent records the fault time, every capture cutoff, recovery-point age and exact chosen references.
Its one done entry records every restored store/id.
A partial failure records all restored or possibly created ids and all unstarted stores through `Left`; the hold stays set and release remains refused.
Keep serving stopped after verification failure; do not dismiss it with a new baseline or continue at the next archive.
The failed verifier remains failed without more I/O.
Verification adds no empty-store restart command and changes no workflow admission, abort or release policy.
`HeldCommand.Left` supplements the ordinary change account with those ids if the later postcheck or done write fails; callers without it keep their existing stop records.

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

## The selection bucket's TTL audit

A record of `envoy_session_consumers` written before the build that writes each record with a
`Nats-TTL` (`consumernames.RecordTTL`, 30 days) carries none and never leaves, so the bucket's
30-day bound stands only once no session's or listener durable's record without one is left.
An older build keeps writing such records until the writer cutoff, so an audit made before the
cutoff admits no bound: the order is the cutoff's (`cmd/cipherd/README.md`, "The writer cutoff of
`envoy_session_consumers`"), then the audit, then, where it finds any, the rewrite and a further
audit after the hold's release.

`hold selection-ttl-audit --token-file F --nats URL...` connects as the operator outside any hold,
under the released grant, whose every phase holds `STREAM.MSG.GET` of
`KV_envoy_session_consumers` (`natsgrant.Operator`); `topology check` keeps the topology's
metadata grant (`natsgrant.Topology`), which holds no stored-message get and cannot read a header.
It reads the stream's info, then every message on the bucket's keys up to that info's last
sequence (`STREAM.MSG.GET` with `next_by_subj`, each answered by the stream's leader), one per key
since the bucket keeps one (History 1), and reads each record it finds untimed once more by its
last message (`last_by_subj`). It classes each key by its name (`consumernames.KindOf`): the
sentinel `envoy.bucket` and the barrier `hold.barrier`, system keys that carry no TTL by design;
a session's record, a key holding no `.`; a listener durable's record, a key under `durable.`; and
any other dotted key, which it names and does not count. A record is kept for good when its last
message carries no `Nats-TTL`, or one the server reads as no expiry (`never`, or 0), a delete
marker included. It prints one line per system key, other key and untimed record, each by its key
and revision and never its value, then a count, then its verdict:

```text
SENTINEL "envoy.bucket": revision 1, no Nats-TTL (a system key, which carries no Nats-TTL by design)
BARRIER "hold.barrier": revision 2, no Nats-TTL (a system key, which carries no Nats-TTL by design)
UNTIMED session record "ses-old": revision 5, no Nats-TTL
read 2 session records and 1 durable records of KV_envoy_session_consumers through sequence 7: 1 kept for good
selection-ttl-audit: UNTIMED
```

It exits 0 (`selection-ttl-audit: CLEAN`) when the bucket keeps no such record or is absent
(`ABSENT KV_envoy_session_consumers`), 1 (`UNTIMED`) when it keeps any, and 2 (UNKNOWN, on
stderr) when it cannot read: a connect that fails, a read the server refuses under the
connection's grant (its permissions violation ends the read at once, naming the subject), or one
it does not answer.

`hold selection-ttl-rewrite [--hold ID] --reason R --cutoff-read F --cutoff-switched-at T` takes
the writer cutoff's evidence: `F`, the standard output of `selection-ttl-cutoff.sh final`, saved
whole, and `T`, the `--switched-at` that read was given (`YYYY-MM-DDTHH:MM:SSZ`). The operator's
grant reads no hub server's monitoring port, so the command cannot make the cutoff read itself; it
takes the read's own text and refuses, before anything connects, a file that does not end with
`selection-ttl-cutoff: PASS`, one holding a `FAIL`, `UNKNOWN` or `STATIC WRITER` line, and one
whose one `PASS` line is not the final read's after the switch at `T` (a pre-switch read, or a
read of another switch), began less than an hour after it, or began after now. Its intent records
the file's SHA-256 (`cutoff_read_sha256`), `T` (`cutoff_switched_at`) and when the read began by
its own account (`cutoff_read_began`), so the signed journal names the read that admitted it.
With no `--hold` it first makes the audit outside a hold, and when that finds nothing to rewrite it
says so and sets no hold; otherwise it runs in the hold `--hold` names, or prepares and sets a
`selection-ttl` hold of its own. Inside the hold it makes the audit again on the held connection
and writes each untimed record again, its value and any marker's `KV-Operation` as they were, with
`Nats-TTL: 720h0m0s`, conditional on the revision the audit read
(`consumernames.KVStore.RewriteWithTTL`): a record written again since is left as that newer
write and printed `NEWER`, and one gone since is printed `GONE`, each counted. It leaves the
sentinel, the barrier and every other key as they are, and never deletes or makes the bucket.
Each rewrite replaces its key's one message, so the postcheck reads the bucket's `last_seq` up by
the rewrites and its message count unchanged. It prints `REWRITTEN <kind> <key>: revision <read>,
now revision <new> with Nats-TTL 720h0m0s` for each, and its done entry records `untimed_read`,
`rewritten`, `newer`, `gone`, `read_through_seq` and the SHA-256 of the `REWRITTEN` lines
(`rewritten_sha256`). A rewrite it cannot read or whose answer does not come stops it UNKNOWN, its
stop naming what it rewrote before, since that write may have landed. The workflow needs a broker
that carries the `selection-ttl` row of the hold's table (`holdrecord`'s `SelectionTTL`): a broker
built before it refuses the rewrite's intent. Release the hold with `hold release`, then run the
audit: the bound stands once it reads CLEAN.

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

The writer-hold group covers the `writerhold`, `buckets` and `internal/restoreverify` subtrees, except `holddriver_test`.
It runs `writerhold_test` (linked to nats-server 2.15.3) and `writerhold_buckets_2151_race_test` (2.15.1) in four shards each.
`writerhold_test` uses the rules_go shard runner, which assigns each top-level test to one shard.
`run_2151_race.sh` lists the top-level tests of `./writerhold/`, `./buckets/`, `./internal/restoreverify/` and `./streams/` with the same temporary module, server version, replacement and race flags that it runs.
It sorts the names, assigns each one to one shard and acknowledges Bazel's shard status file.
Each shard also runs the two heldstore verification-failure controls and refuses a missing run.
A skipped test in the run fails the target.
The runtime-exclusion group contains `holddriver_test` alone.
Its runtime proof has one parent and 26 bounded parallel cases, with at most four cases active, not runtime Bazel shards.
It covers each of these 13 cases on both deployed releases, 2.15.1 and 2.15.3:

- `existing-client`, `new-client`, `reconnect`, `new-ordinary-credential`;
- `operator-auth-only`, `queued-work`, `server-originated-write`, `unknown-row`;
- `unenforcing-replica`, `incomplete-restart`, `unsupported-topology`, `release`, `abort`.

When the writer-hold group is planned, the `forced-order` leg runs the existing forced-order commands concurrently in one step.
The profiles are linked 2.15.3 (no `-server` flag), 2.15.1 and 2.10.29, each over `./writerhold/ ./streams/` in `packages/envoy/infra`.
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
`writer-hold` needs all four targets: `writerhold_test`, `writerhold_buckets_2151_race_test`, `buckets_test` and `holdnative_test`.
The native writer and 2.15.1 wrapper each need all four shards.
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

## Reading storage's held-route proofs

Two commands read the held-route proofs of the storage topology at one pull-request head.
Run them from the repository root, in a checkout that holds that head:

```sh
python3 .github/scripts/storage_hold_proofs.py topology --head <head>
python3 .github/scripts/storage_hold_proofs.py lower --head <head>
```

Use `--checkout <repository>` to read the requested head from another local repository.
That repository must contain the requested head and its `.github/go-legs.yaml` blob.
The default is the current directory.

| CLI mode | Check ID |
|---|---|
| `topology` | `storage-v-held-topology` |
| `lower` | `storage-v-held-lower` |

Each command reads each test from the record of the job that runs it at that head:

- `heldroute_test`, `writerhold_test` and `writerhold_buckets_2151_race_test` from the Bazel record of `envoy-infra-hold`'s `writer-hold` group;
- `streams_test`, `core_test` and `store_test` from the Bazel record of `envoy-infra-build/envoy-infra-build`;
- the untagged `natsgrant_test`, `topology_test` and `holdrecord_test` rows from the Go test events of the `envoy-go` leg that `.github/go-legs.yaml` gives each package at that head.

Each named test must read one pass, with no failure and no skip.
An absent, skipped or failed test, or a missing run, record or events file, exits nonzero.
A cached Bazel result counts for the tests of `envoy-infra-build/envoy-infra-build`: Bazel serves a cached test result only for an identical action key.
A test of `envoy-infra-hold`'s `writer-hold` group counts only when it executed, and a Go events package summary marked `(cached)` gives no pass.
Native file counts include the events parsed before any refusal.
The reader binds the configured plan and each Bazel leg's `invocation.json`, which CI stamps with the pull-request run's test merge commit, to that commit once it proves it from `merge-commit.json` as `writer_hold_proofs.py` does above.
Online mode keeps that record right after it downloads the configured plan.
The run, its jobs and its artifacts bind to the run's `head_sha`, and the native Go events, which carry no commit, bind to it through their job and artifact.
`go-legs-source.json`, the reader's own record of the `.github/go-legs.yaml` it reads from `--checkout` at the requested head, binds to the run's `head_sha` too.
No record stands for another.
The `--run`, `--evidence` and `--offline` options work as they do for `writer_hold_proofs.py` above.
Offline exit 0 reports `evidence_kind: "offline-parser-check"`, `state: "parser-passed"` and `ci_proof: false`.
It is a parser check, not CI proof.
The reader refuses a nonempty `--evidence` directory with a JSON verdict and changes none of its contents.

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
