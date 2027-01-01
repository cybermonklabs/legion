# writerhold: the NATS writer hold

`writerhold` is `envoy-infra hold` and the held commands of `envoy-infra buckets` and
`envoy-infra streams update|census`. It works on the clustered hub only, the StatefulSet
`envoy-nats` in namespace `envoy`.

While a hold is set, three things are true:

- the auth service admits no client but the operator (`natscallout`'s `held` refusal);
- every server of the hub has been restarted since that refusal began, so no connection made before
  it is still open;
- the operator's own grant (`natsgrant.Operator`) holds exactly what the hold's command needs.

The hold row, its log and each hold's journal live in the Postgres database that
`BROKER_NATS_LOGIN_DATABASE_URL` names, or in the broker's own where that is unset. The operator
reads and writes them only through the broker's signed routes, `/v1/nats-hold/*` (package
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
  1. hold set intent inputs probe_audience=["envoy-nats"] probe_expiry=2026-11-21T17:15:42Z probe_issuer=https://container.googleapis.com/v1/projects/<project>/locations/<location>/clusters/<cluster> probe_subject=system:serviceaccount:envoy-operator:envoy-operator probe_token_sha256=<sha256 of the token>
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
| `hold abort --hold ID --reason R --nats URL... [--missing-store S]...` | The way out of a hold: see "Abort" below. It takes `--nats`, since from `held` it compares the hub's stores with the table (see "The stores at a hold's end" below) and removes the barrier key from every bucket before its row move (see "The barrier key at a hold's end" below). |
| `hold release --hold ID --reason R --nats URL...` | Ends a hold whose stops all left nothing changed, or whose workflow is complete. Before it changes anything it compares the hub's stores with the table, and refuses while one is missing (see "The stores at a hold's end" below). In hub-restore, each claim must first be on its expected disk, and after its row move it reads the disks again: a disk that changed between its check and its move (a restore outside any hold) is named, and it exits 1 with the hold released; a read that fails is UNKNOWN and claims no change. Last before its row move it removes the barrier key from every bucket, which takes `--nats` (see "The barrier key at a hold's end" below). On a row restored `released` from `prepare`, whose hold has not ended, it is refused, naming `hold abort`. |
| `hold restore [--bootstrap \| --hold ID] --reason R` | Writes a lost row back. See "Restore" below. |
| `hold prove --hold ID --restored T=D...` | hub-restore's proof of the disks a restore landed on: a restart of the hub by eviction, with step 4's proof of each restored server. |
| `hold keygen --signing-key-secret projects/P/secrets/operator-only-envoy-hold-signing` | Makes the operator's hold signing key, records its public half on the secret and prints it. See "The signing key" below. |
| `hold broker-check --broker-cluster C --broker-namespace N --broker-deployment D --broker-digest sha256:H` | The readiness read before a window: the serving broker's read that `hold set`'s preflight makes, through the same function, alone. It takes no `--hold`, writes no hold row, record or journal entry, opens no client of the broker's hold routes and sends the broker no request, and writes no Kubernetes object. |

Every command but `keygen` and `broker-check` takes `--broker-url`, `--token-file` and
`--verify-keys`. Every command that writes the hold takes `--signing-key-secret`. `set` and `prove`
also need:

- `--nats URL` (repeat), the hub's client URLs;
- the hub's Kubernetes objects, through `--kube-namespace` (`envoy`), `--statefulset` (`envoy-nats`)
  and `--configmap` (`envoy-nats-config`), read with the in-cluster or KUBECONFIG configuration.

### The signing key

`hold keygen` records the key's public half as the secret's annotation `envoy-hold-public-key`, in the
form `BROKER_NATS_HOLD_SIGNING_KEYS` takes, and then adds the private half as the secret's version 1.
The hold signs with the version that the secret serves, the newest one, so keygen judges that version.
An identity that may read the secret but not its versions reads the public half there. The write
keeps every other annotation, and is refused when the secret changed since keygen read it.

Run it again after any stop:

| What the secret holds | What `hold keygen` does |
|---|---|
| no version | records a new public half, over any an earlier run left, and adds its key |
| a version 1 that it does not serve yet, which can take hours after the add | writes nothing and exits 1: run it again until the secret serves the version |
| a served version that is the recorded half's key | writes nothing, prints that half and exits 0 |
| a served version with no recorded half, or with another key's, or one it cannot read | writes nothing and exits 1 |

Commit a recorded half only after `hold keygen` has exited 0, and only where the secret's Admin
Activity audit log names the key's own signer as the writer of both the annotation and the version:
any identity that may update the secret can write the annotation.

The signer needs `secretmanager.secrets.get`, `secretmanager.secrets.update`,
`secretmanager.versions.add` and `secretmanager.versions.access` on that secret alone. A new IAM
grant can take minutes to apply, so while the first call is refused as not permitted, or the
platform gives the pod no token, keygen asks again every 15 seconds, for at most 10 minutes. It stops
at once on any other refusal, and at a refusal of any later call. From the call that is admitted, or
from one that gets no answer, it has 60 seconds, and then exits 1. So a Job that runs it needs an
`activeDeadlineSeconds` above 660 by the time its pod takes to start.

Two runs at once are not kept apart. Each can record its half or add its key after the other has
exited 0, so then no exit code of those two runs counts. A run that finds another's half recorded
after its own add, or whose key became version 2, exits 1. When both have ended, run `hold keygen`
again: only the exit 0 of a run that began after both ended says that the served key is the recorded
one. Where that run exits 1, nothing may be signed yet. As the key's own signer, record the half that
the run which added the served version printed, and run `hold keygen` again:

```sh
gcloud secrets update <secret> --project <project> --update-annotations=envoy-hold-public-key=<half>
```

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
An auth replica that has just reconnected holds a queue for each login level it offers until the hub settles its level, so one login can be decided several times, and the hub takes the first answer.
An admitted reconnect of a supplied operator whose window holds several decisions, each a service admission, is therefore judged by the replicas that made them.
Where the aware replica made them all, the reconnect is attributed to it.
Where the unaware replica made at least one, it is RETRY, when every other window is attributed and no other login of a supplied operator was refused.
Any other window of several decisions, a probe's and an initial connection's among them, and one decision that does not fit the login's answer, stay UNKNOWN.
The hub ends a login by itself when no auth service answers it in time, and a login also ends when its line breaks.
A supplied operator's reconnect that ended without a connection and without a decision of either replica gave the command nothing, so it counts for nothing.
With a held row, exit 1 and unchanged protected data, PASS requires every other window to be complete and attributed, at least one attributed probe window, and every supplied operator authorization attributed to the aware replica.
Either exact probe-admission refusal remains a valid detector: the held-row probe or the restarted server's own-address probe, including when that detector observed admission.
The physically bound report refusal is a separate accepted path.
Its command finding must identify exactly one server ID, CID, user, account and exact client name.
A live `/connz` read on that server while the row remains held must match every field.
Both endpoints of its ESTABLISHED TCP socket must belong to the unaware broker generation the case launched with `BROKER_NATS_HOLD_READ=false`.
The physical PID, starttime and generation must match around the read, and no socket of the aware broker may match.
The report path also requires every held-phase exclusion probe dial to end in a measured authorization refusal.
A missing, changed, ambiguous or unavailable binding is UNKNOWN, as is any unplaced probe phase.
Other observations are UNKNOWN.
Evidence records each window's kind, connection and dial identities, row phase, before and after counters, deltas, the server's text of a refusal, and attributed replica or missing-attribution reason.
The replica is `none` for a reconnect that ended without a connection and without a decision, and both replicas' counts of dropped requests stand beside it.
Each PASS names its deciding detection path, and report evidence includes the nonsecret connz, process and socket facts that bind its connection.
The case ends seven seconds before the test binary's own limit, so that its stack is stopped and its evidence printed.
The command ends after one minute, or two seconds before the case does, leaving time for the protected-state read and status.
New stack attempts and rejected candidates share one allowance of 20, and a spent allowance is UNKNOWN.
Evidence counts the stacks and gives each retry's reason, and one log line gives both beside the case's seconds.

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
whose intent is pending writes its stop, and so does one that found a store recorded as absent). The cluster is compared by its bare name, as the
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

Before a hold, run `envoy-infra topology check`, and set the hold only when it is clean.
A store that the table declares and that nobody has made yet is missing at the hold's end too, and `hold release` then refuses, except for a store that only the topology Job makes (see "The stores at a hold's end").

1. The preflight: the render from ConfigMap `envoy-nats-config` and StatefulSet `envoy-nats`, each
   server's `/varz`, `/routez`, `/leafz` and `/gatewayz`, and each protected stream. The prepare
   grant holds no `STREAM.NAMES`, so a stream that answers `stream not found` here, where the
   workflow expects it absent, is only taken as absent until step 3. The render may
   hold one static user, the auth service's.
   The bucket operator that `bucketProvisioning` runs as is another: take `bucketProvisioning` and that operator's entry in the hub's `users` out, deploy, and only then set the hold.
   Put both back only after the release, since a hub that loads that user during the hold stops it.
   A user that you take out of the hub by hand is back after the next deploy.
   On a hub with a `loginLevel`, `auth_users` holds the
   level's name after that user's key, which admits no client. The preflight takes it only where
   `core.LoginLevelOf` finds the level's name, queue and number equal in the configuration that the
   servers read, with `nats.conf` around `auth.conf`, and this release has a record of the level.
   While the row is still `prepare`, the probe runs once and must be admitted, so its
   refusal in that hold cannot come from its own credential; a probe the hub refuses here stops
   `hold set`, naming the probe's error, before its intent and its move of the row. The probe
   connects as the user `hold-probe` with the operator's own token (`--token-file`), so a broker
   release that does not know that user is refused here too. The token is verified first as the auth
   service verifies it, against the published keys of the issuer it names, and the intent records
   the identity it proved (the admitted-probe record): the token's issuer, the subject the verifier
   answers, its audiences, and the sha256 of the whole token as read from the operator's token file
   (never the token) with its expiry. The intent also records each store that the preflight found
   absent (`expected_absent.<stream>`): a protected stream that the hold's workflow allows to be
   absent, or a store that only the topology Job makes (`streamset.Stream.OptIn`): one that is made
   on request, or one that waits for the hub's accounts. A broker older than
   this rule does not grant the operator the read of such a store before the hold: `hold set` is
   then UNKNOWN and says to deploy the broker first. The end of the hold takes no other store as
   absent, and none that a later run of `hold set` found, whose intent does not name it. The rerun
   of a killed `hold set` writes a new intent only where it finds such a store. A rerun that finds
   one and stops before its intent writes an intent and a stop, which records the store. Last,
   before the intent, the serving broker's read (above):
   every running pod of the selected Deployment at `--broker-digest`.
2. The row moves to `held`; the probe is refused.
3. Each stream that step 1 took as absent is confirmed ("When a stream is absent"); one that is not
   absent is UNKNOWN, and `hold set` is run again. Then the writer census: complete listings,
   literal destinations, push consumers, sources and message schedules. A listing that is not whole is UNKNOWN, with one exception: in a `selection-recovery`
   hold, a `STREAM.LIST` that answers `KV_envoy_session_consumers` missing while no reply to its
   STREAM.INFO, within the request's 10 s window, finds it (a leaderless group's members each
   answer, and only one with a local copy finds it). That is the stream assignment a
   `create-bucket --after-loss` that died during its restore leaves, which the server keeps for
   explicit cleanup and that command's rerun deletes. Any other `missing` entry, in any workflow,
   stays UNKNOWN.
4. The restart of every declared server, one eviction at a time under the disruption budget. Each
   restarted server is proved by its new server id, the pinned image's digest and tag version, its
   revision, and the claim on its recorded disk. The next eviction waits until each present
   protected stream's group has a leader with every copy current. "When a stream is absent" says
   which are present. A read the hub refuses the operator's login ends the restart at once as
   UNKNOWN, with the row held: a broker copy that does not know the hold may have decided that
   login.
5. The meta barrier through `HoldBarrierStream`.
6. The report: every connection left is the caller's or the auth service's, read through `/connz`
   paged past 1,024. It refuses each other connection that two readings list, by its server, cid,
   name and user. The user `connection-cut/<account>` in `$SYS` is the broker's own login that ends
   connections: the auth service refuses it while the row reads `held`, and lets it in while the row
   is missing, does not verify or cannot be read. Such a connection can stand for up to 15 minutes
   after that, and can write nothing. Wait for its end, or restart that server, and then run the
   command again.

`hold set` writes its intent before the row moves, and a step that refuses after it writes a stop.
Its rerun, `hold set --hold ID`, goes through the hold's admission like every command: it takes
the one-command lock and writes a new intent before it restarts anything, then runs the steps
again, and its done entry follows that intent. A buckets or streams command given `--hold` of a
hold whose `hold set` is not done (one `hold prepare` made, or one whose set stopped) runs that set
first, as `hold set` does.
It does not set a hold that would then refuse it: it exits 1 and leaves the hold as it is.
That is a hold whose workflow does not have the command, or one in which a command that it needs first is not done, such as `convert` before the census of a `cutover` hold.
`streams census` also checks the broker's cutover rows before that set.

### When a stream is absent

The hub's stream names decide (`AbsentStreams`): a stream that `STREAM.NAMES`, read whole, does not
list is absent. One `stream not found` never decides, since a member without a copy answers it for a
stream that is there while the stream's group has no leader. In a `selection-recovery` hold the dead
restore's assignment of step 3 is listed too, and counts as absent when every reply to its
STREAM.INFO in 10 s is `stream not found`. A read that draws no answer is made again within the
step's bound, whose end is UNKNOWN.

A command that runs in a hold reads the protected streams again before its change, and confirms
each one that it takes as absent in the same way. After the change, its postcheck asks the names, and
asks them again for up to 60 s while they leave out a stream that must be there, since a listing right
after a create can still lack it. A stream that they still leave out is absent, which stops the
command. It reads a stream that they list again while it answers `stream not found`, for up to 60 s,
and is then UNKNOWN. The removal of the barrier key asks for more: a bucket is absent there only when
the names leave it out and every reply to its STREAM.INFO in 10 s is `stream not found`.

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

### A run whose hold another run moved writes no record

Each write of a hold's records names the gen of the hold row that its run is at, and the broker
compares that gen with the stored row in the write's own transaction. A run is at the gen of the
row that its command reads first, before the hold's journal, and after a move of its own at the gen
of that move. After another run moves that hold's row, the earlier run stores no record any more: the
broker refuses the write (409 `hold_gen_mismatch`), or the client does before it sends one, and the
command ends with that refusal. Two other requests of a run name no gen. A cutover row is signed over
the gen, so the broker refuses one that a takeover overtakes with 400 `bad_signature`. The delete of
the cohort's records still succeeds.

The route also moves a `held` row to `held` for the same hold id, one gen up, which is how a run
takes a hold over from a run whose process may still be alive. No `envoy-infra` command makes that
move: `hold set`'s rerun on a `held` row leaves the gen as it is, so between two such runs the
pending intent decides.

### The probe's refusal

Each dial of the probe, at `hold set`'s step 2 and at the proof of each restarted server in
`hold set`, `hold prove` and `RestartProveAndBarrier`, reads the operator's token file again,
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

- It proves the same probe identity signed by its issuer, not that the hub would admit it now. An
  operator entry dropped from the services the auth service lists between the admission and a later
  dial keeps the identity, so the probe's refusal reads as the hold's. So does each refusal that the
  auth service makes before it reads the hold row: of a rewritten token that lives longer than an
  hour (`token_too_long`), of a token whose pod the operator has ended (`service_ended`), and of
  every user but the operator's while it cannot read that (`login_database_unread`).
- The issuer's discovery document and key set must be readable at every `hold set`'s first run,
  which verifies the probe's token against them before it dials, and at each later command that
  dials with a rewritten token. With either unreachable (or silent past its 10 s bound), the first
  run stops `hold set` UNKNOWN before the hold is set, which is safe, and a later dial is UNKNOWN
  and the command stops, as with any other UNKNOWN.
- A token of another issuer, subject or audience, or with a signature the issuer's keys do not
  verify, is refused, whatever its other claims say.
- The hub also ends a login with `Authorization Violation` when the auth service does not answer it
  in time (nats-server `auth_callout.go:621`), so the probe reads such a login as the hold's
  refusal. The check of the broker and the report's hold-aware names stand beside the probe.

## Workflows and their commands

A hold has one workflow. Its journal admits only that workflow's commands, in order
(`holdrecord.Admit`):

| Workflow | Commands |
|---|---|
| `cutover` | `create-bucket`, `replay` (repeatable), `convert`, `streams census` |
| `rollback` | `restore --prepare`, `restore --key` (repeatable), `restore --finish` |
| `selection-recovery` | `create-bucket --after-loss`, `replay` (repeatable), `replay --final` |
| `buckets-recreate` | `buckets backup`, `buckets recreate`, which deletes only buckets the backup's signed done entry covers, each archive there, hashing to the sha256 it records, and read to its end |
| `buckets-restore` | `buckets backup`, `buckets restore --from`, which reads each archive to its end before it deletes a bucket. From a backup older than a bucket's age, the hub removes the messages that have passed it, and the command allows as many as have passed it to be missing |
| `streams-update` | `streams update` |
| `streams-census` | `streams census` |
| `hub-restore` | `hold prove` (repeatable), `streams census`, `hold abort` |

Every command writes an `intent` entry before its first change, and then `done`, or `stop` with
what it left. Once `hold release` or `hold abort` is `done`, the hold has ended and no command is
admitted in it: "the hold has ended: hold release is done".

Once a workflow is complete, its record is `hold release`'s to end.
Every workflow then admits `hold abort` only after a stop of `hold release`, while no later command is `done`.
The intents and stops of `hold release` and `hold abort` leave the record complete, so the release that stopped is admitted again.

A held command's stop records every change its runs in the hold made and did not undo: each stream
it made or changed, and this hold's barrier key in each bucket
the census put it in, which stays until `hold release` or `hold abort` removes it. It records
`unchanged` only when no run changed anything outside the journal and every reading was whole.
After an UNKNOWN it records `unknown: read <what the run read since its intent>; unread <what it
could not read>; <what the runs changed>`, never `unchanged`. `hold release` follows only stops
that record `unchanged`; over any other, `hold abort` is the way out. `hold set`'s own stops record
no such account: its restart and its meta barrier change no stored data, and release's rule reads
none of set's entries.

`streams census` reads the broker's cutover rows first:

| Row | What the census does |
|---|---|
| `session`, the one family a hold converts | It refuses to run (exit 1) until the row is `done` |
| `dispatch` or `daemon/<P>`, which an older release converted | It prints the row `LEFT`. The exit is the same as without the row |
| Any other family | UNKNOWN (exit 2), naming the row. A newer build can have written it for something that this build cannot judge, so run the census with a newer `envoy-infra` |

While the row of `session` is not `done`, or over a row of an unknown family, a census sets no hold: neither its own, nor the one that `--hold` names when its `hold set` is not done.
In a hold whose `hold set` is done it writes its stop, which `hold abort` needs.

`--family session` is optional, and says that you expect that row. When it is given and the row is
missing, the census ends UNKNOWN before it writes anything.

The census changes and deletes none of the streams and consumers that it reads: one that nobody declares can hold a reader's only position or the only copy of a message.
It writes on the hub only what is the hold's own:

- The barrier key `hold.barrier`, in the bucket of the session consumers.

- The stream `ENVOY_HOLD_BARRIER`, which its meta barrier makes and deletes.
  When another hold left one, the census deletes it first.

| It finds | It prints | Who acts, and when |
|---|---|---|
| An undeclared stream older than the hold | `LEFT`, with its creation time, its subjects and what it holds, and a `LEFT` line for each of its consumers, with its configuration and its position. No failure | Its owner declares it, or an administrator deletes it in a later hold, after a reading outside the hold that shows that nobody uses it |
| An undeclared stream made since the hold began | A failure: a program that the hold should have stopped still makes streams. Its consumers are `LEFT` lines | The operator finds and stops that program. Then the stream's owner declares it, or an administrator deletes it in this hold |
| A declared stream with a source, a mirror, a republish or a subject transform that its declaration does not have | A failure, naming the setting. The census sends no update | The operator takes the setting out by hand |
| A declared stream that is sealed, or that allows message schedules or a per-message TTL that its declaration does not | A failure: nats-server cannot turn the setting off | The operator restores the stream from its backup under the hold |
| A consumer that is undeclared, or whose configuration differs from its declaration | `LEFT`, with its configuration, its position and its owner. No failure | Its owner puts it right. Where no owner is known, an administrator deletes it in a later hold, and only once the declaration names it as retired and nobody uses it |

An administrator can delete such a stream or consumer only in a hold: the operator's login has these deletes only while the hold row is `held`, and a person has no other login that can.
On a hub at a layout step, use the operator user of the account that stores the stream.
Sign in after the hold is set, since the phase counts when the login signs in.
Send `$JS.API.STREAM.DELETE.<stream>` or `$JS.API.CONSUMER.DELETE.<stream>.<consumer>` with the `nats req` command of [the role service's nine stores](../docs/nats-hub.md#deleting-the-role-services-nine-stores), and judge it by its answer.

`LEFT` on an undeclared stream says that it was made before the hold, unless the server that wrote its creation time was then more than 5 minutes behind the broker.
Two clocks write the times that the census compares:

- The hold's time, when its row was signed `held`, is the clock of the machine that set the hold.
  The broker takes the row only when that time is within 5 minutes of its own clock.

- A stream's creation time is the clock of the server that led the hub's meta group when the stream was made.
  The census allows that clock to be 5 minutes behind the broker's.

So a stream counts as older only when it was made more than 10 minutes before the hold's time.
Over a stream whose creation time is nearer, or later, the census fails and says why, and that does not change in this hold.

No answer of the hub says which server wrote a creation time, or what its clock read.
The census reads the clock of the server that answers for the stream now, and fails when that is more than 5 minutes behind the clock of the machine that runs the census.
That can be another server than the one that wrote the time.
So where a server's clock was wrong, ask the stream's owner when it was made.
A server whose clock was fast only makes the census fail over an older stream.

A failed census writes a stop, so `hold release` waits for a census that passes. Put right what the
failure names and run the census again with `--hold`, or end the hold with `hold abort`, which the
stop admits.
The command prints every line.
The stop's entry holds the first few failures and the count of the others, and at most 4 KiB of what the earlier runs in the hold left, whose own entries hold it whole.
Without that limit a hub with many such streams could make a journal over the broker's limit of 1 MiB, and then neither `hold release` nor `hold abort` would be admitted.

The census's two readers (the recorded session consumers and the recorded fresh names) are
`envoy-infra consumer-names`', which this build does not carry: `cmd/envoy-infra` sets neither (no
`Deps.Readers` on the `RealDeps()` it passes). So in this build every `streams census` ends UNKNOWN
(exit 2), naming the reader it lacks, before it sets or takes a hold.

## Abort

`hold abort` ends a hold:

- From `prepare`, it deletes the hold's cohort record and moves the row to `released`. It refuses
  when the journal holds `hold set`'s `done` entry, because such a row was put back by a database
  writer. A prepared hold with no journal at all, where `hold prepare` moved the row and its
  journal insert did not land, takes the same path: with no journal there is no `hold set` entry.
- In a set hold, it is admitted once a command has stopped and no intent is pending.
  It prints what each stop left.
  Last before its row move it removes the barrier key from every bucket (see "The barrier key at a hold's end").
- On a complete record, after `hold release` stopped, it ends the hold only without the stores that the hub lacks, each named with `--missing-store` (see "The stores at a hold's end").
- In hub-restore, after a done `hold prove`, it is admitted only after a stop. It then checks each
  claim against the newest done prove's disk, and names a proven disk that is gone (a 404, or
  another id under the name).
- It reads no cutover row, so no row that a census names or refuses keeps a hold from its end.
- On a row restored `released` with its hold id while its journal shows `prepare` (no done
  `hold set`, not ended), it is admitted, deletes the cohort record and writes its `done` entry,
  which ends the hold. With no journal at all (a row lost in `prepare` before its journal was
  written), it deletes the cohort record alone and writes no entry, since there is no journal.
- A crashed abort's rerun runs the whole abort again. An abort killed after its row move writes its
  `done` entry when rerun.

## The stores at a hold's end

Ordinary clients write again once the row leaves `held`, so a store that the hold lost must be back by then, or its loss must be on record.
`hold release` and `hold abort` each compare the hub with the table before they change anything.
The table here is every store that the build declares (`streamset.Declared`) and every protected stream of the preflight (`streamset.HoldStreams`).

- A store of the table that is absent by the rule of "When a stream is absent" is missing.
  The hub's names are read again until they are whole, for 60 s in all, and then they are UNKNOWN (exit 2).

- A store that the names list must also answer its `STREAM.INFO`.
  One that does not within 60 s is UNKNOWN too, since the hub may have lost its copies.

- A store that every run of the hold's `hold set` recorded as absent (`expected_absent.<stream>`) is not missing, until a `done` or `stop` entry of the hold records that it is there (`made.<stream>`).
  `hold set`, `hold release` and `hold abort` write it in their `stop` entry for each such store that they found.
  A `streams` or `buckets` command that runs in the hold writes it in its `done` or `stop` entry, but only for a protected stream: its readings before and after the change cover no other store.
  `hold prove` writes none.
  A hold with no such record, such as one that an older build set, excepts nothing.

- A store that only the topology Job makes (`streamset.Stream.OptIn`) is excepted in the same way: one that is made on request, or one that waits for the hub's accounts.
  Where the hub had it at `hold set` and has lost it since, it is missing.

- The operator's login reads the stores of its own account only.
  So before a store is called missing, the command reads the hub's configuration, and one that declares accounts, or that cannot be read, is UNKNOWN.
  At the containment step of the hub's accounts, `hold set` ends with exit 2 before it stops a writer, since the operator's login has no route there to the stores that wait for accounts.

`hold release` refuses (exit 1) while a store is missing, and names each one.
No flag skips this.
The row and the barrier keys stay as they were, and the same command ends the hold once each store is back, also after a `hold abort` that was refused for its names.

For a store that cannot come back, the refusal prints the `hold abort` command that ends the hold without it:

```sh
envoy-infra hold abort --hold ID --reason R --nats URL... --missing-store ENVOY_MEASURE --missing-store KV_envoy_roles
```

- The names must be exactly the stores that are missing when the abort runs.
  A name that is not in the table is a usage error.
  With no names, or with others, the abort refuses and prints the list: a store that came back after the release's refusal makes the earlier list wrong.

- When no store is missing, the abort refuses, and `hold release` ends the hold.

- The abort's intent records each name as `missing_store.<stream>`.

On a record that is not complete, `hold abort` without `--missing-store` prints the missing stores and ends the hold.
It then also goes on when the stores cannot be read, and says that it compared nothing.
With `--missing-store` it compares there too, by the same rules.
A row that is in `prepare`, or already `released`, is not compared, and `--missing-store` has no effect on it.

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
  that has ended, or with no `--hold`. After a `prepare` entry the broker stores `released` only
  with that entry's hold id (409 `hold_mismatch` otherwise), and the refusal names the hold the
  route's 409 names, with the `--hold` that restores it.
- An id with neither a journal nor a cohort record is a hold whose journal was never written
  (`hold prepare` moved the row, and its journal write did not land) or a mistyped id, and the log
  tells them apart. `hold restore` sends `released` with no hold id first, and again with the id
  only when the broker's 409 names it. A mistyped id is refused after a `prepare` entry, naming the
  prepared hold; after an entry that takes `released` the row comes back with no hold id, and the
  output says that no hold of that id is left to end.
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
`-test.run`, and `writerhold_test` runs the rest, a subtest of such a test that no part names
included. `streams_test` and `buckets_test` split the same
way (`test_parts.bzl` beside each). Each part's required-cases check fails it when a test or
subtest it names did not run and pass, so a renamed case cannot drop out unnoticed.
That check also fails a part that skips any subtest. `writerhold_test`, `streams_test`,
`buckets_test`, `holdnative_test`, `holddriver_test` and `holddriver_census_test` each carry a check
that fails them on any skipped test or subtest (`refuse_skips` in `bazel/go/required_cases.bzl`).

`//packages/envoy/infra/writerhold/race2153` runs `./writerhold/` and `./buckets/` under `-race` on
2.15.3, the hub's earlier release: one cached action (`race_2153_binaries`) builds both race test
binaries with nats-server replaced in a copy of the module file, offline from `@go_module_proxy`;
`race2153_<part>` runs each part of `writerhold_test` and `buckets_test` with the same selection,
and `race2153_writerhold_test` and `race2153_buckets_test` run the rest. The one part with no run
there is `writerhold_listener_test`, which also needs the listener's binary.
Each part takes its required cases from the same `REQUIRED` table as the linked-version part.
The shared `selected_cases_check` checks the native Go converter's XML report.
Every declared top-level test and exact nested leaf must pass; a passing parent or sibling is not enough.
A skipped test fails its target.
The sandboxed `//packages/envoy/infra/writerhold/race2153:run_test` checks the wrapper with a minimal Go binary whose subtests have two nested `t.Run` levels.
No hub runs 2.15.3, so the runtime targets and the driver's 2.15.3 parts below are tagged `manual`:
CI runs none of those runtime targets, and `bazel test` runs the ones it names.

`holddriver_test`'s `TestRuntimeExclusion` runs one subtest per part, each part in a port window of
its own (`HOLDDRIVER_PORTS`), on 2.15.4, the nats-server that Bazel takes out of
`testnats.HubImage`, the clustered hub's image, and on 2.15.3: each of these 13 cases, but for
`server-originated-write` and `unsupported-topology`, whose forms each start a stack of their own,
each form (`<release>/<case>/<form>`):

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
The runtime log and `caseReport.driver_revision` use `TESTED_SHA`, the CI checkout's revision, before `GITHUB_SHA`, the remote runner's checkout revision.
Without either nonblank value, they retain the executable's build-version and VCS fallback.
The runtime parts and census inherit both variables from `holddriver_test`.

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

## Refusals and exit codes

- 0: done.
- 1: refused, naming what. Examples: "no command has stopped"; a claim not on its expected disk;
  "the hub lacks KV_envoy_roles"; "the hold has ended".
- 2: a usage error, or UNKNOWN, a reading that is not whole, which is never a pass. Examples: a
  record the broker answers below its floor; no hold row for `hold status` to verify; a cutover row
  of a family that the build does not know; a monitoring page missing.

The operator's grant per phase is `natsgrant.Operator(phase)`. Only the clustered hub is built: no
VM hub path, no `compute.instances.*` read, and no IAP forwarding.
