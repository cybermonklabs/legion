# envoy-listener

The listener takes webhooks in, records and settles the checks of pull request commits, reports when a pull request starts or stops conflicting, and serves the `/v1` API.
It gives no message to a session: each session reads its own mail at the message servers.
Any number of listener processes may run for one machine id (`ENVOY_MACHINE_ID`), in Kubernetes as pods of one Deployment.
Each does the same work, and none leads.
This file holds what the processes share, how one starts, answers its probes and stops, and how to test it.

This file uses semantic line breaks: one sentence per line, and a long sentence may break after a clause.
A blank line separates list items.
Add a new item next to the item it belongs with, never at the end of a list unless it belongs there, so two pull requests that add items or change different sentences do not conflict.
`bun scripts/semantic-line-breaks.ts packages/envoy/cmd/listener/README.md` checks the layout, and `--write` fixes it.

## Cloud webhook intake

`ENVOY_INTAKE_FAILURE_LIMIT` sets how long the listener retries a failing delivery while other deliveries in its lane succeed.
It defaults to `12h` and accepts a positive duration such as `90m`.
An invalid value stops listener startup.
A delivery that keeps failing warns once at one hour if it is still being retried.
See the [deployment guide](../../deploy/README.md#cloud-webhook-intake) for the work and failed queues.

## Run model

Each listener serves every route, so any of them may take a webhook delivery or a `/v1` request.
A lost listener costs the requests that it had open: no other waits for it or takes anything over.
What they share is at the message servers:

- `envoy_ci_state` holds the record of each pull request commit's checks.
  A listener claims a settlement in that record before it publishes it, so two listeners publish one result.

- Dispatch's answers to the questions on those checks come through one durable consumer, `listener-ci-repairs`, which every listener reads (`internal/listener/cirun/ci_repairs.go`).
  Each answer reaches one of them.

- `envoy_merge_state` holds what the listeners know of each followed pull request.
  Two listeners renew a follow no more often than one.

- `envoy_dpop_proofs` holds each proof that a broker token was used with, so no listener takes a proof that another has taken.

- `legion_agents` holds what a Legion daemon puts at `/v1/legion/`.

What a session is, whether it runs and which topics it follows, the listener reads from the sessions' lists and presences at each request or from a copy that is seconds old.
Who holds a role, it asks the role service.
It keeps no store of its own for either (`internal/programcalls`).

Dispatch's requests over NATS reach one of the listeners that have `ENVOY_DISPATCH_ENDPOINTS=on`, through a queue group (`internal/listener/dispatchendpoints`).

### Graceful stop order

A SIGTERM, a SIGINT, or an HTTP server that fails stops a listener that serves (`shutdownListener`):

1. Each open wait for checks ends, and the intake reader, the self-health monitor and the periodic passes are told to stop.

2. The HTTP server takes no new request and answers those that it has, for at most 10 s.

3. The listener takes no new request of Dispatch and answers those that it has, inside the same 10 s.
   It logs a WARN where some still run then.

4. The copies of the sessions' lists and presences stop.

5. The listener waits for the monitor and the intake's deliveries in hand, then ends the publishing of merge-state news and waits for the background loops, all inside the same 10 s.
   It logs a WARN for each that still runs then.

6. The copies of the KV buckets stop, and the NATS connection drains for at most 13 s.

The process exits 1.
A stop takes at most 23 s, so give the pod a `terminationGracePeriodSeconds` of 30 or more.

## Start: what ends it and what it waits out

From `main` until `/v1` serves, each failure of the start falls in one of three groups, by what decides it (`internal/listener/startup/start_rule.go`).
This section is the one statement of that rule; the code and the other guides point here.
A failure that fits more than one group is judged in one order at every step: a credential still refused at the connect's last try, an answer from the cluster's state, the grant's refusal, a connection limit, a NATS that does not answer, the account's or the server's state, another stream holding the subjects of a bucket or the notification stream, then anything else (`startStep.classify`).
One check is asked before that order, at the CI events stream's step alone (`startup.Hook`): a missing stream with `ENVOY_STREAMS_OPERATOR_MADE=1`.
Each kind of refusal backs off on a wait of its own, so a refusal of one kind that follows another's waits from 1 s again.

### The listener's own configuration ends the start

  An error that the listener's settings alone decide ends the process, exit 1, with one line that names it:
  no retry gets past it, and a crash loop that carries its name is the signal an operator needs.
  These are `config.Load`'s refusals, the instance name (`listenerInstance`), a value for `ENVOY_EDGE_PROJECTS` or `ENVOY_LISTENER_ROLE`, each of which asks for a kind of listener that does not exist (`refuseRetiredSettings`), a missing, malformed or out-of-range setting (the API auth, OIDC, Google, broker-token and sender-limit settings and the webhook and intake settings), the listening socket, an origin `ciphertoken.New` refuses, and the NATS credential: a seed the connect cannot read, or a credential the server refuses.
  A credential the server refuses ends the start only once the start has waited it out: a hub's servers refuse a new nkey until each has reloaded a configuration that names it, so the connect (`Start.ConnectStep`) tries again after 1 s, each wait doubling up to 10 s, for up to 180 s counted from the start's first try (`listenerCredentialWait`, `bus.WithCredentialWait`).
  Each refusal is logged at WARN with the wait that follows it (`envoy nats credential refused at start; trying again`), `/healthz` answers `503` `unhealthy` with the error `nats credential refused: <refusal>` meanwhile, and `/livez` `204`; `/healthz` stops naming the refusal once that whole connect step has passed, the stream's reconcile included.
  A refusal that outlasts the 180 s ends the process, exit 1, its last line naming the credential (`nkey user <public key>`) and the refusal: `connect to NATS and reconcile the ENVOY_NOTIFICATIONS stream: ...; the NATS credential: ...` (`Start.failureLine`).
  So does a connect begun once the 180 s have passed, which waits no refusal out, when the last of its ten dials, a second apart, is refused: its last line names the credential the same way (`Start.CredentialRefusal`).
  A connect's last try decides: one that got past a refusal and then failed ten dials in a row for another reason ends with the last of those errors, naming the earlier refusal beside it, and the start judges it by that last error (`bus.FinalTryRefused`, `bus.LastTryError`).
  A grant that refuses the stream's reconcile after the connect got in is no refusal of the credential: it is the grant's, below.
  A restarted pod reads its credential again, so a fixed seed is taken at its next start.
  The NATS connect ends it too on a refusal that a setting of the listener answers: a server that takes no nkey (`nats: nkeys not supported by the server`), and a stream whose byte limit or copies the account has no room or tier for, `ENVOY_STREAM_MAX_BYTES` above the account's limit (JetStream error code 10122) or unset where the account requires one (10113), and no tiered limit for the copies `ENVOY_NATS_REPLICAS` asks (10120).
  With `ENVOY_CI_LANE=on`, a topology table that declares no `ENVOY_CI_EVENTS` row ends it too, before the webhooks open, with one ERROR naming the stream (`cirun.LaneRow`): the table is the listener's code, and only another build gets past it.
  An unclassified answer to the CI copies stream's identity read also ends the start, exit 1, as an unclassified store-open answer does.
  So does a hub that refuses the listener the role service's answers: the listener's entry at the auth service then names another machine id than `ENVOY_MACHINE_ID` (`programcalls.New`).

### An answer from the NATS cluster's state, or a refusal only the grant, the account, the server or another program can lift, keeps the pod up, and the start tries again

  A server answers some requests from its cluster's state and not from the request, even where the answer reads like a refused setting:
  no member can place the copies `ENVOY_NATS_REPLICAS` asks for (`no suitable peers for placement`, JetStream error code 10005; `replicas > 1 not supported in non-clustered mode`, 10074), JetStream is temporarily unavailable (the meta group has no leader, `JetStream system temporarily unavailable`, 10008; `insufficient resources`, 10023), or the member asked leads no longer (10009).
  A NATS rolling restart and a cluster that is still forming answer so, and the same start succeeds once the members are back, with no setting changed; the start reads the code, never the text (`bus.ClusterStateAnswer`).
  The start's opens of the stream (the NATS connect, `Start.ConnectStep`), the spent-proof bucket (`Start.OpenSpentProofs`), the CI store's bucket (`startup.OpenStore`) and, with `ENVOY_CI_LANE=on`, the CI events stream's read or create (`cirun.OpenEventsStream`) each log `start refused by the NATS cluster's state; retrying` at every such try, with what was refused (`stream`, `bucket` or `buckets`), the `setting` it asked (`ENVOY_NATS_REPLICAS=<n>`), the answer's `code`, the server's text in `error` and `retry_in`, and try again after a wait that starts at 1 s and doubles up to 30 s (`refusedBackoff`).
  The CI events stream's copies are its topology row's, which no setting chooses, so its line names them as `declared_replicas` in place of the `setting`; the topology package returns the hub's answer, and the start reads the same codes from it (`ciLaneClusterState`).
  The read of the CI copies stream's identity (`cirun.OpenCopyEpoch`), with `ENVOY_GITHUB_CI_COPIES=on`, uses the same rule, naming the stream but no replica setting because it asks for no copies.
  The line is an ERROR from the first try, except for 10008 and 10023, what a routine JetStream leader change answers until its election ends: those are a WARN until the step's first of them came 30 s before, and an ERROR at each try after (`clusterUnavailableWarnFor`).
  A NATS grant that refuses the stream's read or create at the reconcile (`notification stream refused by the NATS grant; retrying`, with the `stream` and the `grant` it lacks), the spent-proof bucket (`spent-proof bucket refused by the NATS grant; retrying`), the CI store's bucket after the copied-bucket preflight has passed (`KV bucket refused by the NATS grant; retrying`, with the `bucket` and the `grant` it lacks), the CI copies stream's identity read (`CI copies stream refused by the NATS grant; retrying`) or the CI events stream's read or create with `ENVOY_CI_LANE=on` (`CI events stream refused by the NATS grant; retrying`, with the `stream` and the `grant` it lacks, `infra/core WebhookListenerPermissions`) keeps the pod up and backs off the same way, each try logging its line at ERROR with the refused `subject`, the server's text in `error` and `retry_in`:
  every pod of the machine connects as the same NATS user and would be refused alike, and an exit would only send each pod into a crash loop whose backoff delays the recovery by minutes once the grant is fixed.
  A copied bucket's grant refusal found by the preflight (`health.AwaitCopiedBuckets`) instead shares the keeper's refusal record: one WARN names the refused subject, and no further read is sent during the ten-minute backoff.
  The pod stays live and unready; once a later read succeeds, the same process continues its start.
  The NATS connect itself that a connection limit refuses, the server's own or the account's (`nats: maximum connections exceeded`, as the server's own limit answers the connect's handshake, or `nats: server maximum connections exceeded` on a connection already connected; `nats: maximum account active connections exceeded`), is backed off the same way too, `NATS connect refused by a connection limit; retrying` at ERROR at each try (`Start.ConnectStep`, `connectionLimitRefusal`): the limit is the account's or the server's state, which other connections change, and every pod of the machine connects as one NATS user.
  The server's own limit sends its `-ERR` and closes before it reads the connect's `CONNECT`, so the close can refuse the `PING` nats.go writes after it ("broken pipe"); a bus socket reports such a write of the handshake written, and nats.go reads on to the server's words (`severableConn.Write` in `internal/bus`), so each try names the limit.
  An account at one of its JetStream limits is backed off the same way at the stream's create or update (`notification stream refused by the NATS account's limits or the server's state; retrying`, with the `stream`), the spent-proof bucket (`spent-proof bucket refused by the NATS account's limits or the server's state; retrying`, with the `bucket`) and the CI store's bucket (`KV bucket refused by the NATS account's limits or the server's state; retrying`, with the `buckets`), each try logging its line at ERROR with the answer's `code`, the server's text in `error` and `retry_in` (`bus.AccountStateAnswer`, `bus.BucketAccountStateAnswer`).
  Those limits are the account's resources (JetStream error code 10002), its consumers (10026, which the stream's compiled consumer cap of 24000 meets in an account whose `max_consumers` is lower), its streams (10027), its memory or storage (10028, 10047), and, at a bucket, whose byte limit is the listener's code and no setting, an account that requires every stream to set one (10113).
  Any other answer whose HTTP status is 500 or more, the server failing a request it took, is backed off the same way, a 503 that the third group below reads first waited out there instead, but for a configuration the server finds invalid (10052), which ends the start.
  An operator who raises the account's limit or frees what it counts, or the server's recovery, lifts each with no change to the listener, and every pod of the machine shares the account.
  The CI copies stream's identity read backs off on account or server-state answers under the same rule.
  A bucket or stream whose subjects another stream holds (JetStream error code 10065) retries at ERROR on the 1 to 30 s backoff.
  The line names the bucket or stream and `retry_in`.
  This applies to every bucket-open start step, the notification stream's connect, and the CI events stream.
  The other program can remove its stream, so the listener stays live and unready rather than exiting.
  Any other failure of the CI events stream's read or create is backed off the same way, `CI events stream read or create failed; retrying` at ERROR at each try with the `stream`, the `error` and `retry_in` (`cirun.OpenEventsStream`): an answer the hub gives to the request itself, as a stream of another program that holds the lane's subjects or an account with no room for the row's copies or bytes draws, and a member that still lags behind the stream's create among them.
  The stream and its consumer are the topology row's, which no setting of the listener's changes, so another program, the operator or the hub itself lifts each.
  With `ENVOY_STREAMS_OPERATOR_MADE=1` the start makes no CI events stream, and a missing one ends it with an error that names the topology Job, the stream's maker (`operatorMadeStreams`).

### A NATS that does not answer keeps the pod up, and the start waits for it

  A dial no server answers, a server that ends the handshake because the connect's CONNECT came after its `auth_timeout` (`nats: Authentication Timeout`), a request no server answers, a connection that closed under a step (the stream's ensure finding it closed as it reads the server's version among them), a request sent while nats.go reconnects the connection (`bus: NATS is reconnecting`, `bus.ErrReconnecting`), and a step the start's hang guard ends (36 s for one open of the stream or of a bucket, `bus.EnsureKeyValue`) are tried again every 2 s (`startRetry`, `natsConnectionError`) with a WARN, for as long as NATS takes:
  `NATS connect failed; retrying`, `CI store open failed; retrying`, `spent-proof bucket open failed; retrying`, `CI copies stream read failed; retrying` and `CI events stream read or create failed; retrying`.

An answer to the CI copies stream's identity read from a copy that is not the stream's leader (`bus.ErrNotFromLeader`) follows the same WARN and retry rule.
That answer supplies no epoch; the start waits for the leader's answer.

Meanwhile the pod is live (`/livez` 204) and not ready (`/healthz` `503 starting`, or `503 unhealthy` naming the refusal while a connect waits out a refused credential), `/v1` stays closed, and a SIGTERM or SIGINT ends it at once.
`host:Listener` waits at most 90 s for its health check unless `waitForHealthy: false`, so `pulumi up` fails when the listener takes longer to become ready.
ECS replaces an `aws:WebhookListener` task whose health check keeps failing: that check reads `/healthz` until it has passed once with a status other than `starting`, and `/livez` from then on.

## Readiness: `/healthz`

`/healthz` takes no credential and answers within 5 s (`healthzDeadline`): a check that has not answered by then makes the answer `503 {"status":"unhealthy"}`.

- `503 {"status":"starting"}`:
  Until the listener can serve: NATS connected, the spent-proof bucket open, the webhook routes open, the first reads of what the `/v1` routes answer from done or given up after 30 s at most (`awaitFirstReads`), and the `/v1` routes open.

- `503 {"status":"waiting","missing_buckets":["envoy_ci_state"]}`:
  While the start of a listener with the GitHub route waits for `envoy_ci_state`, which a read found missing.
  The pod stays up until the operator creates the bucket with `envoy-infra buckets create`, as named in `error`.
  The same process then continues its start.
  Every `/v1` route and every webhook route answers `503` meanwhile.
  On ECS the container health check reads `/healthz` and replaces the task meanwhile; its replacement waits the same way.

- `200 {"status":"healthy"}`:
  The body of a listener without the GitHub route carries `"ci_cache":"not_applicable"`.

- `200 {"status":"degraded",…}`:
  The listener serves, and one of its checks reports a failure in `error`: a read of `envoy_ci_state` that failed while its watcher stands (`CI KV unavailable`), a copy of it whose reads do not complete (`CI KV read unavailable`), or a repair of the copy after a reconnect that has not succeeded for a while (`KV watch rebuild unavailable`).

- `200 {"status":"degraded","missing_buckets":["envoy_ci_state"]}`:
  A listener that serves found the bucket missing.
  The body carries the repair in `error`.
  The pod stays in service for the routes that do not need the bucket.

- `503 {"status":"unhealthy",…}`:
  While the start waits out a refused credential (`nats credential refused: …`); and once the listener serves, when a NATS flush fails (`nats unavailable`) or the watcher of `envoy_ci_state` has stopped (`CI KV watcher unavailable: …`).

Every answer carries `oidc` and `google`: `false` until the listener has read that token issuer, `true` after, `null` for a pair not configured.
They never decide the status (`internal/listener/callers/issuer_health.go`).
With `ENVOY_DISPATCH_ENDPOINTS=on` it also carries `dispatch_endpoints`: whether the server holds the listener's subscriptions to Dispatch's requests, which does not decide the status either.
A listener that has not read an issuer yet answers that issuer's tokens `503` with `Retry-After: 1` and the code `identity_unchecked` (`refuseIdentityToken`), a check made in `callers.Admit` before any route runs.

`/readyz` answers 503 until `/v1` is open and the copy of `envoy_ci_state` is usable, and after that 200 while NATS answers and 503 while it does not.

The self-health monitor checks the copy of `envoy_ci_state` every 30 s and starts its watcher again when it has stopped.
At the third check in a row that fails so while NATS is connected, it ends the process, and the pod starts anew.
It does not end a process for a bucket that is missing.

A probe contract that fits these answers:

- readiness: an exec of `curl -fsS http://127.0.0.1:<port>/healthz`, `timeoutSeconds` 6 or more, above the handler's 5 s deadline;

- liveness: the same request without `-f`, with `--max-time 8`, so a `503` (starting, or a dependency down) is no liveness failure and only a process that does not answer is restarted;

- `terminationGracePeriodSeconds` 30 or more, for the graceful stop above.

## Environment

The settings every listener reads are listed on the docs site's Envoy page ("Running the listener").
These concern the processes of one machine id:

- `ENVOY_MACHINE_ID`:
  The machine id.
  It names the listener in its requests to the role service, and labels `envoy_listener_start_time_seconds`.
  Every pod with the same id connects as the same NATS user.

- `ENVOY_INSTANCE_ID`:
  The process's instance name: the `instance` field of every JSON log line, and the NATS client name (`envoy-listener <instance>`).
  Default: the host name, the pod's name in Kubernetes.
  Go's text log lines carry no instance prefix, since the deployed text metric filters match by position.

- `ENVOY_NATS_REPLICAS`:
  Replicas of `ENVOY_NOTIFICATIONS` and of every bucket the listener creates.

- `ENVOY_DISPATCH_ENDPOINTS`:
  `on` makes the listener answer the requests of the Dispatch with the same machine id ([what it answers](../../docs/architecture.md#dispatchs-requests-over-nats)).
  The default is `off`.
  A listener that connects with a static nkey seed refuses to start with `on`, because such a user cannot read which projects are private.

## Tests

The process tests start real listener binaries against an in-process NATS server.

The JetStream-unavailable process test keeps its default observation short.
To watch the process until 60 seconds after its first unavailable answer, run:

```bash
cd packages/envoy
go test $(scripts/nats-server-stamp.sh) -count=1 -timeout 15m -run '^TestAListenerWhoseJetStreamIsTemporarilyUnavailableWarnsAndStaysUnready$' ./cmd/listener -args -startwatch=60s
```

The process must stay alive, `/healthz` must answer 503 `starting` and `/livez` 204, and the line must change from WARN to ERROR after 30 seconds.
The flag defaults to `0`, which leaves the extended observation off.

## What proves each fact

| Fact or job | Proof and owner now | Behavior test |
| --- | --- | --- |
| `/v1` has its dependencies | The start opens `/v1` only after it has made what the routes need. | `TestHealthzReadyzOfTheListenerBinaryAnswers200OnlyOnceV1Serves` |
| Broker tokens use the current connection without losing cached answers | A reconnect hook replaces only the spent-proof bucket handle. | `TestBrokerTokensAreCheckedOnAReplacedConnection`, `TestBrokerTokensAreServedAfterTheServerClosedTheListenersConnection` |
| A store follows a replacement before hook registration | The hook checks the current connection after registration and repairs a missed replacement. | `TestAStoreWhoseConnectionIsReplacedBeforeItsHookMovesToTheNewOne` |
| A repair answer changes only a record that the listener holds | Each listener takes its share of the answers of one durable, and folds an answer onto held records alone. | `TestARepairAnswerFoldsOnlyOntoHeldRecords` |
| The gauge of the held CI records is a last observation | The pass of each listener with the GitHub route writes its own `envoy_ci_legacy_records_held`, the CI records that its last pass held back unsettled. Do not add the values of two listeners. | `TestTheHeldBacklogIsCountedAndLoggedOnce` |

`natsgrant.TestTheTestGrantFixturesAreTheRenderedGrants` compares both static test grants with their rendered grants at the machine placeholder, including every publish and subscribe allow and deny list.
