# Architecture

## Transport

```text
GitHub and Slack webhook ──> intake receiver ──> cloud queues ──> listener webhook handlers ──> NATS (JetStream)
Scripts and agents, HTTP ──> listener ──> NATS (JetStream) for a session or a topic, role service for a role
NATS (JetStream) ──> fan-out ──> mailbox of each session ──> the session, over its own login at the NATS servers
```

The standalone `cmd/intake-receiver` is the public storage boundary for GitHub and Slack webhooks.
It verifies signatures and stores the original body, selected headers and arrival time in the cloud queue before it acknowledges delivery.
The listener reads CI events and other events independently, then signs each stored delivery with its current secret before passing it to the existing webhook handler.
Both the queued and direct HTTP routes share handled delivery IDs when queue reading is enabled.
The receiver's settings, health policy, metrics and shutdown order are in `cmd/intake-receiver/README.md`.

## Core pieces

- `packages/contracts`
  - envelope schema
  - env parsing
  - subject helpers
  - signing / verification helpers where envoy owns them
- `cmd/listener`
  - webhook routes, and the reader of the cloud queues
  - the CI record of each commit, its settlement and the news of merge conflicts
  - the `/v1` calls of scripts and agents, and the registry of Legion's agents
- `cmd/fanout`
  - one copy of each message in the mailbox of every session that it is for
- `cmd/catchup`
  - the presence, the topics and the mail of each session
- `cmd/role-service`
  - who holds a role, and the messages to a role
- `internal/webhook`
  - GitHub and Slack signature verification, Slack challenge handling, event normalization and NATS publishing for the listener's webhook routes

## Runtime shape

- Listener pods serve `/v1` and the configured GitHub and Slack webhook routes.
  Several of them can run side by side, since the state that they share is in NATS.
- a NATS cluster with JetStream, which the components of `packages/envoy/infra` deploy
- JetStream stream `ENVOY_NOTIFICATIONS`, whose retention is `bus.streamDuplicateWindow`, and an optional byte limit (`ENVOY_STREAM_MAX_BYTES`) past which it refuses new publishes (`DiscardNew`; the sender gets the retryable `bus.ErrStreamFull`, which the webhook answers 503) and drops no stored message to make room, so the limit is sized above the stream's volume over that retention. It runs limits retention unless `ENVOY_NOTIFICATIONS_RETENTION=interest` on the listener; under interest retention a GitHub CI copy (`notifications.github.*.*.ci.>`) is stored only while a consumer covers it and leaves once every consumer that covers it acknowledged it, or with the last deleted consumer that wanted it, and every other message stays for `bus.streamDuplicateWindow` because the listener keeps `keep-to-max-age-g<stream generation>`, a durable nothing reads over every other subject
- Role subjects, and the exception subjects of role topics, have no durable consumer, retention or replay: the stream's reconciliation excludes them, and purges any role message captured while that configuration is updated.

- The lanes' readers' rule: a message stored on the broker's wake lane (`notifications.envoy.brokerwake.<session id>`) or the notice lane (`notifications.envoy.notice.<project>.<session id>`) is applied only under its writer's id form, `brokerwake.<nonce>` on the first and `notice.kept.<nonce>` or `notice.catchup.<nonce>` on the second, each nonce 32 lower-case hex digits (`native.LaneMessageIDAllowed`), and never as a direct get's answer (`copyrules.LaneMessageRefusal`, in `internal/copyrules`, which imports no NATS package).
  The rule judges the stored subject and the raw header block as the stream stored it (`bus.StoredMessage.HeaderBlock`, read by `STREAM.MSG.GET`), never as nats.go decodes it: a line that does not end in CRLF or holds a bare CR, a status line other than `NATS/1.0`, a header line with no colon, no empty CRLF line or bytes past the first one, or the bytes of `Nats-Msg-Id` anywhere but as the name of one line (JetStream's search for a header's name can stop at such bytes and miss the field) are refused `lane_header_block`; `Nats-Stream`, `Nats-Subject`, `Nats-Sequence` or `Nats-Time-Stamp` are refused `lane_direct_get`; a missing or non-writer id for that lane is refused `lane_message_id`.
  Fan-out applies it to each such message before it makes a copy, and makes none of a message that it refuses (`internal/fanout/route`).

- Stored topics: a message on a subject that a session or a program may publish itself must have an envelope `topic` that names the same destination, and no `role` mark; `copyrules.ReadStoredFrame` refuses any other as `forged_topic`, and fan-out and the read service give it to no session.
  Role subjects agree only when both successful `RoleClaimOf` calls name the same claim; an error never agrees.
  Agent subjects agree by session, and by project when both name one; every other pair must be equal word for word.
  The stored subject alone chooses the role there, never an envelope's `role` mark.

- Publisher sources: `ENVOY_LISTENER_SOURCE_CHECK=true` has the listener check the source that a request states; empty, unset and `false` leave the check off, and every other value refuses startup naming the variable.
  With the switch on, the send and publish routes answer `400` before storing any message whose `source` may not publish on its subject (`native.PublisherSourceAllowed`).
  The answer names `source` or `source_session`, its value and what to send instead: source `agent` or none, and a session's id or no `source_session`.
  The send route judges the subject it would store on; the publish route judges its requested topic.
  A delivery exception and a `notifications.legion.` topic other than a project's controller notice lane keep the route's existing source restriction, and source `envoy` is refused there too.
  On a topic under `notifications.team.program.` the publish route gives its own refusal, not the rule's: the rule's answer advises source `agent`, which may not publish there either.
  Under any source, or none, a `source_session` that is one of the envelope's source names, in any letter case and with white space at its ends, is refused; any other value stays the sender's own claim.
  White space is what Go or JavaScript calls so, U+0085 and U+FEFF included, and the hosts read the name the same way (`packages/contracts/fixtures/envoy-native/source-session.json`).

- The broker's wakes (`internal/cipher/wake`): the sweep that expires a request, or denies it on a broker that signs nobody in, writes a row of `session_wakes` in the same transaction (`requests.Machine.endPending`, `Wakes.Record`), and the last sweep of each tick sends the rows that are due (`Wakes.SendOwed`).
  A row holds the nonce of the wake's `Nats-Msg-Id`, its event id and its dedupe key, each random.
  With `BROKER_ENVOY_WAKE_LANE=brokerwake` the broker records and sends its wakes: `Lane.send` publishes on `notifications.envoy.brokerwake.<session id>` as `brokerwake.<nonce>` with the stream named in `Nats-Expected-Stream`, and waits for the stream's acknowledgement on an inbox under `_INBOX_envoy._broker_wake`.
  The broker opens the lane's connection after its NATS auth service has started: that service can be the one that admits the connection, and the first try waits up to 5 seconds on a hub that does not answer.
  The envelope's topic is the session's agent subject.
  With the setting empty the broker records no wake.
  A tick claims one due row at a time and moves its `send_after` on before it sends, so two brokers do not send one row together, and a broker that dies mid-send leaves the row due again.
  A broker with no login for the lane leaves each row as it is for a broker that has one.
  A stored wake's row is deleted; so is one whose session the lane's subject cannot hold, and one a minute short of the stream's duplicate window (`contracts.DeliveryDuplicateWindow`), past which a repeat could be stored twice.
  A tick that sends nothing answers the failure of the last send, so the sweep's failure line is followed by its recovery line only once a wake is stored.

- Session replies: Dispatch's agent stream replay (`agentstream.NATS.Replay`) asks a session on a reply subject that is the asker's reply inbox, then the session's id, then a random token (`bus.SessionReplySubject`, `crypto/rand.Text`), so no session can work out the token of a request to another from its own.
- Session trust: a session the NATS auth service admits holds a grant of its own, `natsgrant.Session`, or `natsgrant.NativeSession` on the mail path `native`. It answers the viewers of its own session on the ACP relay (package `acprelay`, `envoy.acp.<session>.*`); only Dispatch's grant opens a viewer, and no machine's grant reaches those subjects.
- Each listener creates and reconciles `ENVOY_NOTIFICATIONS` and sets the replica count of its KV buckets (`ENVOY_NATS_REPLICAS`, read by `bus.ParseNATSReplicas`, which holds its default and bounds; more than one copy needs a clustered NATS).
  Its start uses `ENVOY_STREAM_MAX_BYTES` for the notification stream when set.
  It creates the stream at that count and limit, and the buckets it manages at that count, including `envoy_merge_state` on a listener with the GitHub route.
  A listener with `ENVOY_STREAMS_OPERATOR_MADE=1` makes, raises and reconciles none of them and runs no keeper.
  The operator's `envoy-infra buckets create` makes the buckets in `bus.CopiedBuckets`, with that count when `ENVOY_NATS_REPLICAS` is set for it or `--replicas` says so.
  A listener's start waits for missing required copied buckets, with `/healthz` answering 503 `waiting`.
  When a successful self-health rebuild leaves only missing required copied buckets, the monitor resets its terminal-repair count and keeps reporting those buckets.
  A restart cannot provision those buckets, so this state stays degraded without ending the listener.
  Three consecutive unrepaired terminal faults still terminate it for restart.
  A lost NATS connection is no such fault, however long it lasts: `nats.go` reconnects without a limit, and `bus.Client` replaces a connection that was closed for good.
  At each `defaultKeepInterval` (`internal/bus/keeper.go`) the keeper of any other listener restores the replica count, byte limit, discard policy and `envoy_stream_id` where needed, and raises the listener's own buckets to their replica count.
  The keeper never lowers the replica count or the byte limit.
  A concurrent start can write back earlier settings because JetStream's update has no compare-and-swap, so use the same values on each listener.
  Dispatch does not create or reconcile the notification stream.
  Dispatch uses `ENVOY_NATS_REPLICAS` only for its webhook redelivery bucket and reads no `ENVOY_STREAM_MAX_BYTES`.
  A start that moves the role lanes off a stream that captures them (`migrateRoleLanesOffStream`) lists the stream's consumers with a paginated request of this repository's own, `$JS.API.CONSUMER.NAMES` with its offset (`bus.StreamConsumerNamesSubject`), on the connection that ensures the stream, which at a start is the one the client is installing, before it is the client's, under the ensure's context and the client's request wait.
  nats.go's listing methods (`ConsumerNames` and the like) end their list at a page that fails, with nothing to say so; a coded, denied or unanswered page, and an answer that holds less than the page its count says it holds, returns its failure to the migration instead, which never reads a failed list as an empty one.
  The listener's and Dispatch's grants hold the read of the names (`natsgrant.Listener`, `natsgrant.Dispatch`); of the programs that start a stream, no other's grant does.
  The measurement grants (`natsgrant.Measure`, `natsgrant.JSRead`) and the operator hold's release hold it too, for reads of their own.
- JetStream KV bucket `legion_agents`, no TTL and never deleted, for the Legion agent registry: one entry per Legion session the daemon ran, under `session.<id>`, the same entry under `role.<role_token>.<id>`, and, for an agent of an issue, under `issue.<ISSUE>.<id>`; a project controller's entry names no issue and has no issue key, and `project.*` holds each project's answering record
- A listener with the GitHub route serves the CI bucket, `envoy_ci_state`, from an in-memory copy its watcher keeps (`internal/kvwatch`).

## Listener API

The listener opens its port before it connects to NATS, and opens `/v1` once it has connected, opened its stores and, with the GitHub route, found the CI bucket.
Before it opens `/v1`, it also waits until it has read the sessions' lists, their presence and the list of private projects once (`awaitFirstReads`), because the routes that answer from them refuse until then.
That wait lasts at most 30 s, and ends at once where the hub holds no stream to read or the listener's grant denies the read: one WARN line says so, and each route that needs the missing read refuses until it succeeds.
Until then every `/v1` route but the refusal of an old program (below) answers `503 service starting` with code `service_starting`.
Each webhook route opens on its own, as soon as the stores that it writes are open.
With the GitHub route, `/readyz` answers 503 until the copy of the CI bucket has been read once in full.
See [readiness](../cmd/listener/README.md#readiness-healthz) for the health answers and [listener startup](../cmd/listener/README.md#start-what-ends-it-and-what-it-waits-out) for which failures the process waits out.

The listener delivers to no session, so it takes no registration.
`POST /v1/interests/subscribe` answers `409` with code `path_too_old` and a text that names the release to install, before the starting gate and the sign-in, so an old program is told what to install whatever its credential and whatever state the listener is in.
Each such answer is one WARN line and one on the counter `envoy_listener_old_programs_total`.
A listener given `ENVOY_EDGE_PROJECTS` or `ENVOY_LISTENER_ROLE`, which would ask for a listener limited to some projects or to one host, refuses to start.

A listener that mounts the GitHub webhook route keeps a copy of the CI bucket, which follows its
bucket through a watcher (`internal/kvwatch`). A start reads the bucket in full, and so does a rewatch after a NATS reconnect or a
self-health rebuild (`kvwatch.Watcher.Rewatch`), which resumes from no revision: the copy keeps
every row while the new read runs, each delivered record replaces its row as it arrives, and only a
completed read removes the rows it did not find, so an incomplete read removes nothing and the
listener reads again itself. A completed read removes no row whose key the bucket held throughout
the read. Except for a key whose delivered record left no row (below), its copy holds each key that
the bucket held from the making of the read's consumer until the read completed. After its scan the
read waits for the newest record of its keys, as the stream's leader names it. A bucket keeps one
record a key, so a key written again before its earlier record was delivered shows only as a gap in
the delivered revisions. After a gap past its scan's end, or at its scan's end when that newest
record is older than the last one in the leader's stream state, or when that state came from another
server, the read lists the keys that the leader holds
(`bus.KeyValue.StoredKeys`). It then also waits until its consumer has delivered each one it had not
delivered yet, at any revision, or until that key has left the bucket. A list takes nothing off the
wait for the newest record, since an older record of a key pays for that key in the list. The read
waits for no key first written after its first list, so only a key that is replaced before each of
its deliveries can keep a read waiting, and `/healthz` reports a read that has waited too long
(below). A read is incomplete when the leader does not answer it, when its consumer delivers nothing
for the scan idle timeout while it waits for the newest record, or while the bucket still holds a
key it waits for, and when a read that lost the copy's revision fences had to list its keys. The
first read of a recreated bucket drops them, for itself and for each read whose watch had begun by
then, so an older record can remove a newer row, and the next read puts it back.
A key whose delivered record left no row can be missing from a completed read's copy when it is
written again and that record is replaced before its delivery. That is a key that was deleted when
the read's consumer was made, or after it, or one with a value that the cache refuses. Its next
record brings it, as in a copy that only follows its bucket. The leader's stream state is taken as
current. A server that is behind and wrongly calls itself the leader can end a read early.
A rewatch that cannot be created is logged at WARN.
`GET /v1/sessions` reads which topics each session follows from the sessions' lists in the log. Until the listener has read all of them, it answers `503` with `Retry-After: 5` and `{"error":"envoy: the agent list is refilling; try again in a moment","code":"refilling"}`, since a list without them could be missing topics.
Every `/v1` request with a body must set `Content-Type: application/json` (parameters such as
`charset=utf-8` are accepted). The listener returns a JSON 415 error otherwise. Webhook routes
retain their signature and content handling. Every route that reads a body reads it to a limit,
and a longer body is a 413 (see “Request body limits” below).
A listener with no bearer configured serves `/v1` only to a `Host` that names it: loopback, or a
name in `ENVOY_ALLOWED_HOSTS` (port stripped, case folded, one trailing dot dropped). Any other
`Host` gets a JSON 421, so a DNS-rebinding page cannot reach the bearer-free API. A listener that
requires a bearer checks no `Host`.

A request on `/v1` that the sign-in does not admit is answered before its route runs:

| Request | Answer |
| --- | --- |
| From a forwarding proxy (`ENVOY_TRUSTED_PROXY_RANGES`) without the client address that the proxy forwards | `400` |
| Through a trusted proxy with no broker token | `401` |
| With no credential that the listener takes | `401` |
| With a broker token that is not live, whose person Dispatch holds, or whose proof or key does not match | `401`, with a code for the first two ("Refusal codes", below) |
| With more broker tokens checked from one address than the listener allows | `429` with `Retry-After` |
| With a credential that cannot be checked now | `503` with `Retry-After` and the code of the cause |

| Endpoint | Method | Description |
|----------|--------|-------------|
| `/v1/sessions` | GET | Lists the `live` sessions, and the `unresponsive` ones too with `include=unresponsive` ("Session state", below), sorted by id. Each row joins the session's presence (host, directory, title, capabilities, plugin) with the topics of its list and the roles that the role service says it holds. `ids`, `exclude_ids`, `dir`, `title`, `machine`, `subagents` and `untitled` select rows; `limit` cuts the list, and then the header `Envoy-Total` holds the number of rows before the cut. Dispatch's principal gets no roles here, since it asks the role service itself. A session whose list cannot be decoded is left out for a caller from whom a private project can be hidden. While the service that reads the presences was away too lately to know who stopped, the whole list is a `503` with code `bus_unanswered`, and a request with `ids` is answered where each session that it names is found. |
| `/v1/registry/{session_id}` | GET | One running session, in the form of a row of `/v1/sessions`. `include=unresponsive` also answers a session that reads `unresponsive`, and `include=stopped` one that runs nowhere and has a list in the log (`state` `stopped`, `from_record` true). `view=registration` answers only its state, its process and when its presence was last stored. Any other session is the `404` `no live session <id>`, with its `state` and its `last_seen` where one is known. A session whose absence cannot be told from an absence of the read service is a `503`. |
| `/v1/roles/{role}` | GET | Who holds a role, as the role service answers it: `200` with the holder, its process, its holder epoch and its presence, or `404` with `reason` `unclaimed` or `holder_lapsed`. While the role service does not answer, `503` with `Retry-After` and nothing about the holder. Dispatch's principal always gets that `503`, since it asks the role service itself. A token that the role service does not let read the role gets `403`. |
| `/v1/legion/agents/sessions/{session_id}` | PUT | The daemon's registry entry for one Legion session. A write moving a recorded session to another issue or role is a 409, concurrent writes included: a write claims `session.<id>` by compare-and-swap before it writes the index keys. A session's secrets-broker access token is refused the PUT with the 403 the project route below names, written out there, and a Legion daemon's own broker token an entry of another project than its own. All three registry routes answer `503` with code `legion_registry_unavailable`, naming the cause, while the listener holds no open `legion_agents` bucket; every other route serves. A write the bucket did not answer is a 503 with `Retry-After: 1`. A stored entry that does not decode (`legionagents.ErrMalformedRecord`) is a 500 (`listenerwire.FaultStatus`) with no `Retry-After` and `code: "malformed_record"` (`listenerwire.CodeMalformedRecord`), `envoy: the legion agent registry holds a record it cannot decode: …` naming the session or the key, since asking again reads the same record: both entry PUTs read the session's stored entry before they write. The project PUT reads nothing first, so the next PUT of the project replaces an answering record that does not decode |
| `/v1/legion/agents` | PUT | A batch of at most 256 entries and 4 MiB, the `/v1` body limit, every entry validated before the first write (400 naming the bad entry's index); a batch that fails after that names how many were written (`written`) with the failed entry's own status, a 503 to retry for a write the bucket did not answer, a 500 with no `Retry-After` and `code: "malformed_record"` for a session whose stored entry does not decode; a session's secrets-broker access token is refused the PUT with the 403 the project route below names, before its body is read, and a Legion daemon's own broker token a batch holding an entry of another project than its own, before any is written |
| `/v1/legion/projects/{legion_project}` | PUT | A Legion project's answering record, `{"answering":<bool>,"updated_at":"<RFC 3339 UTC>"}`, stored as `project.<legion_project>` in the `legion_agents` bucket and answered as stored. Each Legion daemon with an `envoy_url` writes the record at boot and every minute, and the record says it does not answer, as no daemon runs an answer loop. A session's secrets-broker access token is refused `403 {"error":"this access token acts as session <id>, and a secrets-broker access token may not write the Legion agent registry"}`, as on the two PUTs above. A Legion daemon's own broker token (`daemonCaller`: the session `legion-daemon:<P>`, the one project P and the broker's Legion status), which a daemon with no `envoy_token_file` presents, writes the entries and the answering record of P's Legion project token (`legionclaim.ProjectToken`, P lower-cased with every character but a letter or a digit dropped) alone, and any other project's is refused `403 {"error":"this access token is the Legion daemon of project <p>, and may not write the Legion agent registry of project <q>"}`. A credential that names no session, such as the shared token or an identity token, is refused `403` with `ENVOY_LEGION_KEY_POLICY=enforce`, here and on the two PUTs above, and is not refused with `observe`. A path that is no Legion project token, a body without `answering` and an `updated_at` that is no RFC 3339 UTC time are a 400, and no refusal writes anything |
| `/v1/messages/send` | POST | Send a direct message to one session. The listener finds the session by the last entry of its list in the log and by its presence. `200` with `state` `connected` or `stopped` stores the message on the session's own subject, from which the session reads it when it runs; `409 {"error":"the session is stopped"}` refuses a stopped target when the request sets `connected_only` (see “Send and publish answers”). The source `dispatch`, which every Dispatch send carries, is taken only from the principal `ENVOY_DISPATCH_PRINCIPAL` names, as `apiAuth` verified it, and refused `403` naming `source` from every other caller and from every caller of a listener that names no principal; the sources `github`, `legion-daemon` and `program` are refused `400` naming `source` from every caller (`publisherSourceRefusal`). Each is refused before the sender limit or any read, and nothing is stored. Only `ENVOY_DISPATCH_PRINCIPAL` may send the optional `role` field, and a send with it is answered `503`, try again, since a message for a role goes to the role service. `keep_for` needs a role. A task subagent's address is taken as sender or target of a plain agent message alone, and only while its parent session's list names that address's own topic; one that its parent does not name is refused `403` as a sender and answered `404` as a target. |
| `/v1/messages/publish` | POST | Publish an event. Required `message` becomes the human `payload_summary`; optional `payload` is distinct machine data in `payload`. A body whose `source` is `dispatch`, `github`, `legion-daemon` or `program` is refused `400` naming `source`, on every topic (`publisherSourceRefusal`), since a session reads a message under one of them as that publisher's own; nothing is published. Of the refusals of the topic, only those of a field that needs a role topic (`keep_for`, `connected_only`, `dispatch_post`) answer first. A topic the stream captures is answered once JetStream stored it; `notifications.team.<name>` is such a topic, and fan-out gives a copy to each session that follows it. That answer carries `recipients`, the sessions other than the sender whose lists name the topic, and `recipients_connected`, how many of those run; absent counts mean the listener does not know them. A publish under a Legion daemon's own secrets-broker token (`daemonCaller`) carries neither count. A role topic goes to the role service, whose answer the route gives ("A publish to a role", below). Any other `notifications.` topic that neither the deployed stream nor this build captures is refused `400` by name, since no session would receive it. A topic this build stores that the deployed stream does not capture, as during a hub move's quiesce, is sent nowhere and answered the 503 below that says the message was not sent, with `Retry-After: 1` (`bus.ErrSubjectNotDeployed`): the caller may send it again later. A topic under `notifications.dispatch.`, `notifications.github.` or `notifications.ci.` is refused `400` with an error that names the lane, under any other source, and nothing is published: those publishers write their lanes straight to NATS, and no grant refuses a caller of this route on the listener whose own user holds the lane. An agent topic (`notifications.agent.`) is refused `400` too, since a direct message goes through `/v1/messages/send`; so is a topic with a part between two dots that is empty or holds a `*`, a `>`, white space or a control character (`native.RefusedSubjectPart`), with an error that names the part; so is every Legion wake subject, `notifications.legion.wake` and `notifications.legion.<token>.wake` for any one token, a wildcard included, in each of its forms (`contracts.TopicForms`, `bus.IsLegionWakeSubject`), with an error naming the subject, since only Envoy's own programs publish a wake ("Wake subjects" below), and so is every subject of a report to a Legion daemon (`bus.IsLegionReportSubject`); and so are every topic under `notifications.envoy.`, where Envoy's own programs write (`listenerLanePrefix`), the topics kept for programs (`notifications.team.program.`, `native.ProgramTopicPrefix`) and each project's agent input (`notifications.legion.<token>.input.` in every version, a wildcard for the token included, `native.ParseAgentInputSubject`), each whatever the deployed stream captures, so no caller stores a lane message under an id of its choosing. |
| `/v1/github/checks/wait` | GET | Returns check settlement JSON for `repo`, pull request number `pr` and full head `sha` from retained or live events. The listener checks the caller's authorization again and then reads the current CI record before it returns a settlement. It waits for newer work to settle and returns `503` with code `check_wait_unavailable` if it cannot set its write deadline, cannot check the caller's authorization, cannot establish the current attempt, including when the head also has a record under another spelling of the repository name, or cannot make, read or keep its check subscription; a wait that the listener's stop ends returns `503` with code `listener_stopping`. Before it makes its consumer, the listener refuses a wait past 125 open waits of one caller (a broker token's person or service, an identity token's principal counting as that service) with `429` and code `check_waits_caller_full`, and a wait past its own 500 with `503` and code `check_waits_full`, each with `Retry-After: 10`, which `legion gh wait-ci` waits out before it asks again (`internal/listener/checkwait/ci_wait_limit.go` derives both limits from the stream's consumer cap). A wait gives its place back when it ends, after it deletes its consumer, also when its client goes away; one whose consumer the listener could not delete keeps its place until the listener, asking every 10 seconds, deletes the consumer or reads that the server has removed it, and one whose create got no answer, or a server error answer such as no meta leader, keeps it so for at least a minute after the create, since the create can still make the consumer; a create that NATS denied, that was never sent, or that the stream's consumer cap refused gives the place back at once, and one that the server refused otherwise gives it back once a delete succeeds or finds nothing. A wait that sends a request body is refused `400` before it takes a place, since the server would not notice its client go away. Each check keeps its newest run. A response that combines evidence has `merged: true` and puts the selected base event's `generation` and `snapshot` under `base_settlement`. It leaves out `check_run_details`, `run_counts` and `superseded_run_ids`, which describe the runs of one settlement alone, so its run-level result is unknown. The wait ends by `timeout` or an earlier `deadline` in RFC 3339. |
| `/healthz` | GET | `503 starting` until the listener is ready, and `503 waiting` with the names of the buckets in `missing_buckets` while its start waits for a copied bucket. A ready listener answers `200 healthy`, `200 degraded` for a fault that leaves it serving, or `503 unhealthy` where NATS or the copy of a bucket cannot serve ("Webhook and health check bounds", below). Every answer says in `oidc` and `google` whether those issuers' keys have been read. A missing copied bucket gives `200 degraded` with `status`, `error` and `missing_buckets`; the listener creates no copied bucket and serves routes that need none. |
| `/livez` | GET | `204` while the process runs. |
| `/readyz` | GET | `200 serving` once `/v1` is open and, with the GitHub route, the copy of the CI bucket has been read once; `503` before that and whenever NATS does not answer. |

Every other path under `/v1` is `404 {"error":"not found"}`.

The publish route refuses `dedupe_key` values beginning with `agent.takeover.` or the prefix of a role forward with `400` naming `dedupe_key`, and every `dedupe_key` of a message whose source is `dispatch`.
The send route refuses the target session `takeover`, including surrounding whitespace, with `400` naming `target_session`.
The send route also refuses `400` a `target_session` that is no session id, one that holds a dot, a `*`, a `>`, whitespace or a control character.

The send route takes the optional `project`, the key of the project that a message's event belongs to or `_` for none, from Dispatch's principal alone and for the source `dispatch` alone.
It refuses `400` naming `project` any other caller, any other source, and a value that is neither `_` nor a project key (`projectRefusal`).
With `project`, the copy is stored on Dispatch's form for the session, `notifications.dispatch.agent.<project>.<session>`, and its envelope names the topic `notifications.agent.<project>.<session>`.
Without it, the copy is stored on the session's three-token agent subject, which its envelope names too.
Either way the message id and the dedupe key are those of the three-token agent subject, so a send repeated on another subject is a duplicate.
A session id that Dispatch's form cannot name (`native.ValidNativeSessionID`) keeps its copy on the agent subject, with one WARN line that names the session and the event.
When the send stores a copy for its target session on Dispatch's lane, a listener whose NATS user may not publish that lane answers the `publish_denied` row of “Send and publish answers” and stores no copy on an agent subject instead.
`ENVOY_LEGION_KEY_POLICY` decides a publish whose `dedupe_key` begins `legion-`, the Legion daemon's key family (`contracts.IsLegionDaemonKey`), and, with `enforce`, each PUT on `/v1/legion/`.
Its decision allows such a request only when the request's broker token proves the daemon (`daemonCaller`: broker Legion status, one named project and that project's daemon session); every other credential, the shared bearer and no identity included, is refused.
`observe`, the mode when the variable is empty or unset, publishes and writes the decision on the request's `listener publish` record line as `legion_key_policy` and `legion_key_verdict` (`allow` or `refuse`).
`enforce` answers a refused PUT `403` before it writes anything, or `401` where the listener asks for a credential and gets none, and a refused publish `403` with the retryable `APIError` naming `dedupe_key`, which the daemon's outbox retries under the same key, before any message exists.
Any other value stops the listener at startup.
Of a publish, the check reads only `dedupe_key`: one by `idempotency_key` is stored under `publish.<key>` and is never in the family.
Enable enforcement only after accepted publishes from every deployed daemon's actual credential path record `allow`.
Bind each observation to the running listener's build and configuration revision through the workload inventory.
Inventory every listener that writes the stream, including listeners with shared credentials or no identity.
Observation alone closes no suppression path: every writer must enforce, and ids already stored by permissive writers can suppress publishes until a bound after the last such writer leaves.
The bound is the largest age limit plus the largest duplicate window that the stream held after that departure, plus one hour.
A permissive writer that returns restarts that bound at its later departure.

The listener holds each request to the private projects that its broker token names.
A caller with no broker token of its own, the shared token included, names none.
Dispatch's verified `ENVOY_DISPATCH_PRINCIPAL` sees every project.
The list of private projects is the bucket `envoy_private_projects`; while the listener has no whole copy of it, a request that needs it is answered `503` with code `private_projects_unknown` and `Retry-After: 1`.
A session's projects are those that the last entry of its list in the log names, and a caller sees the session where one of them is public or is named by the caller's token.
A session that the caller may not see is answered as one that does not exist, by a send, by both session reads and by a role read.
A session's own token sees that session.
The rows that a caller gets leave out the topics and roles of a private project that its token does not name.
A publish on a topic of such a project, and a read of such a role, is refused `403` naming the topic or the role.
The sender that a stored answer names is shown with its session id alone where the caller may not see that session, and no older text is returned on that source's authority alone.
The [invariants](../ARCHITECTURE.md#invariants) say how the private-project rule holds for each reader.

### Refusal codes

Every `503` refusal of a `/v1` route or a webhook route names its cause in its `code`,
so a client tells the causes apart without reading the answer's words.
`listenerwire` owns each code (`listenerwire.Code…`),
and the listener writes them from there.
A `503` with no code, with a code `listenerwire` does not export (`listenerwire.IsCode`), or with a body that is no JSON object is a fault of its route.
`answer.CheckRefusalCodes` serves each `/v1` route (`registerV1Routes`), the whole `/v1` handler with its starting gate and API auth (`v1API`), and each webhook route and its gate (`openWebhooks`) through a writer that judges every `503` written through it, by whatever call: `writeJSON`, `http.Error`, or `WriteHeader` and `Write`.
Where no such writer serves the request, as when a test calls a handler itself, `writeJSON` judges the `503` it writes (`requireRefusalCode`),
and a `503` written another way is not judged.
A running listener logs a fault as an error,
and a run of the listener's own tests fails on any fault a test drove the listener to, whether or not that test read the answer.
A listener a test starts as a separate process only logs it,
so such a test catches a wrong or missing code only where it asserts the code itself.
A refusal of what the caller sent, which the caller must change before it asks again, names no code.
`/readyz` and `/healthz` are probes, not refusals: their `503` says the listener is not ready or not healthy, names no code, and is served outside the check.

A webhook route's `503` is the same JSON refusal, its `error` keeping the words it had (`service unavailable`, `webhook body budget full`).
Its code is `body_budget_full` when the delivery's body found no room,
and otherwise names the bus's answer as a `/v1` route names it (`webhook.failureCode`):
`maybe_stored`, `stream_full`, `not_sent`, `store_conflict` or `bus_unanswered`.

| Code | Status | Cause |
| --- | --- | --- |
| `DELEGATION_ONLY_TOKEN` | 403 | A Legion daemon's token for one session asked for more than a direct message of that session (`DelegationOnly`) |
| `service_starting` | 503 | The `/v1` gate is still closed, or the broker token check is still opening |
| `refilling` | 503 | The listener has not read the topics of all sessions from the log yet |
| `broker_unreachable` | 503 | The secrets broker gave no usable answer to a token's introspection: none, a status other than `200` (its own `503` among them), or a `200` the listener cannot use |
| `token_unchecked` | 503 | The token's check failed, and neither the token nor the broker is known to be at fault (a spent-proof store that did not answer, for one) |
| `identity_unchecked` | 503 | An identity token whose issuer's discovery or key set could not be read |
| `BROKER_UNAVAILABLE` | 503 | The broker's answer that the token's person is not held has lapsed |
| `BROKER_TOKEN_NOT_ACTIVE` | 401 | The broker says the token is not live |
| `MEMBERSHIP_HELD` | 401 | Dispatch holds the token's person |
| `bus_unanswered` | 503 | The message bus or a bucket did not answer; nothing says the message is stored |
| `stream_full` | 503 | A webhook route's answer: the stream refused the delivery because it holds its byte limit; nothing was stored |
| `not_sent` | 503 | Nothing was stored: a send or a publish failed before its message went out, or the stream was full until the request's time ended |
| `maybe_stored` | 503 | An earlier attempt went out unanswered or is still in process, so the stream may hold the message |
| `stored_copy_unread` | 503 | The stream already knew the message's id, and the listener could not read the copy that it holds. The sender sends again under the same key |
| `store_conflict` | 503 | A record changed under every attempt of a write that then gave up: of the Legion registry, or one that a webhook route writes |
| `malformed_record` | 503 | The last list of a session in the log cannot be decoded (also the `500` of a Legion registry record) |
| `private_projects_unknown` | 503 | The listener holds no list of private projects that a broker token's request needs |
| `legion_registry_unavailable` | 503 | The listener holds no usable open handle on the `legion_agents` bucket: it has not opened it, or it opened it and then could not move it to a new NATS connection |
| `listener_stopping` | 503 | A check wait that the listener's stop ended |
| `body_budget_full` | 503 | A webhook delivery whose body found no room in the webhook body budget within the route's wait for room |
| `check_wait_unavailable` | 503 | `GET /v1/github/checks/wait` could not set its write deadline, check the caller's authorization, establish the current CI attempt, or make, read or keep its check subscription, and returned no settlement |
| `check_waits_caller_full` | 429 | A `GET /v1/github/checks/wait` whose caller already holds the most open check waits the listener serves one caller; it carries `Retry-After` |
| `check_waits_full` | 503 | A `GET /v1/github/checks/wait` to a listener that already holds the most open check waits it serves; it carries `Retry-After` |

The `recipient_state` values of a send (`listenerwire.SessionLive`, `SessionUnresponsive`, `SessionGone`)
and its `state` values (`SendConnected`, `SendStopped`)
are `listenerwire`'s too.

## Session state

A session is `live`, `unresponsive` or `gone`, computed from the age of the newest presence record that the read service stored for it (`presence.SessionPresence.StateAt`):

| State | Rule |
| --- | --- |
| `live` | Its newest presence is at most 5 minutes old |
| `unresponsive` | Its newest presence is older than that and at most 1 hour old. It is not dead: a message sent to it is stored and reaches it when it answers again |
| `gone` | Its newest presence is older than 1 hour, or it has none |

An old or missing presence says that a session is away only while the read service's own record shows that the service was there to hear it (`presence.ServiceRecord.AbsenceKnown`).
Otherwise nobody knows whether the session runs.
The listener reads the service's record first and the session's presence after it, so that it judges no old presence by a newer record.

## Send and publish answers

`POST /v1/messages/send` finds its target by the last entry of the target's list in the log and by its presence.
Those reads and the publish share 4 s from the request's start (`messageBudget`), so a store or a bus that this listener cannot reach is answered inside the caller's attempt.
The routes that only read have 3.5 s (`requestBudget`).

| Outcome of the attempt | Answer |
| --- | --- |
| The target's presence reads `live` | `200`, `state` `connected`, `recipient_state` `live` and its `last_seen`; the message is stored on the session's own subject |
| The target does not read `live` and has a list in the log, or a presence that is not yet `gone` | `200`, `state` `stopped`, `recipient_state` `gone` and its `last_seen`; the message is stored, and the session reads it when it runs again |
| The target has no list in the log and reads `gone`, and the login service's record of its moves (`KV_envoy_transfers`) says that the log serves it: the log drops a list three days after its last renewal | `200`, `state` `stopped`; the message is stored, and the session reads it when it runs again |
| The target reads `gone`, and Legion's registry (`KV_legion_agents`) names it: an agent that Legion has stopped, which can have no list in the log | `200`, `state` `stopped`; the message is stored, and the agent reads it when it runs again. Where it has no list, its entry's project decides which callers may see it |
| The target has no list in the log, reads `gone` and has neither such a record nor an entry, its list or its record says that the session moved away and the registry does not name it, or the caller may not see it | `404` with an `error` that begins `no live session <id>`, and nothing is stored |
| The target is not `live`, and the request set `connected_only` or names a task subagent's address | `409 {"error":"the session is stopped"}`, recorded `session_stopped`, and nothing is stored |
| Nobody can say whether the target runs (its presence cannot be read, or the read service was away) which path serves it (its record cannot be read) or whether it is an agent of Legion's (its entry cannot be read), and it has no list in the log, or the row above would need to know it | `503` with code `not_sent` and `Retry-After: 1` |
| The target's list cannot be read, or cannot be decoded | `503` with `Retry-After: 1`, with code `not_sent` or `malformed_record` |
| The target's presence lists capabilities without the message's `delivery.mode`, or that mode cannot be read unambiguously | `403`, recorded `capability_refused`. A session with no known capabilities takes any mode |
| The message is a post of Dispatch's that no login of the target may read | `403`, recorded `capability_refused` |
| The request body is longer than 4 MiB, the `/v1` body limit | `413 {"error":"body too large: the limit is 4194304 bytes (4 MiB)"}`, recorded `too_large`, with nothing read past the limit and nothing stored (see “Request body limits”) |
| The message is past the server's max payload, its headers included | `413`, recorded `too_large`, before the sender limit, any read and any publish (`bus.Client.FirstCopyTooLarge`); one that only the sender stamp takes past the limit is refused by the publish itself |
| The publish is refused for its subject or key (`bus.ErrRefused`) | `400` naming the refusal, with no `Retry-After` |
| The stream refuses the publish because it holds its byte limit (`bus.ErrStreamFull`) | The listener publishes again every 300 ms until the stream takes the message (`onceTaken`); a request whose time ends first gets `503` with code `not_sent` and `Retry-After: 1`, recorded `stream_full` |
| The stream already holds a message under the request's id, and the listener reads that one back | `200` as above, with `duplicate: true` and an answer read from the stored message. Only the sender of the stored message gets its text. Another caller hears at most that the key is taken |
| The stream already holds a message under the request's id, and that one cannot be read back | `503` with code `stored_copy_unread` and `Retry-After: 1`, recorded `stored_copy_unreadable`; the code is `maybe_stored` where the message can be this request's own |
| The server denies the publish under this listener's own grant (`bus.ErrPublishDenied`) | `403 {"error":"envoy: the message bus denied the publish under this listener's own permissions: <reason>"}` with no `Retry-After`, recorded `publish_denied` (below) |
| NATS was reconnecting and the publish waited for the connection until the budget ended (`bus.ErrReconnecting`) before it sent anything | `503` with code `not_sent` and `Retry-After: 1`, whose reason says `bus: NATS is reconnecting`; nothing was sent, and nothing is sent later |
| The publish was sent and no acknowledgement arrived (`bus.ErrUnacknowledged`) | `503` with code `maybe_stored` and `Retry-After: 1`. The sender sends again under the same key, which stores no second message |
| A clustered stream refuses the publish because an earlier publish under the same message id is still in process (`bus.ErrDuplicateInProcess`) | The listener publishes again every 50 ms until the stream names the earlier message, and answers it as the duplicate rows above do (`onceTaken`); a request whose budget ends first gets `503` with code `maybe_stored` and `Retry-After: 1`, recorded `earlier_attempt_in_process` |
| The deployed stream does not capture the subject the message is published on, as during a hub move's quiesce (`bus.ErrSubjectNotDeployed`; a read of its subjects that cannot be made refuses nothing) | `503` with code `not_sent` and `Retry-After: 1`, recorded `subject_not_deployed`; nothing was sent |
| Any other publish failure | `503` with code `bus_unanswered` and `Retry-After: 1`, carrying the bus's own reason |
| The sending agent session's count under the operator's sender limit holds no message (below) | `429` with `Retry-After`, recorded `sender_rate_limited`, with nothing read or stored |

`POST /v1/messages/publish` on a topic that the stream captures answers a failed publish exactly the same way.

A send that names its `idempotency_key` asks the stream for that key's message before it judges the target (`repeatOf`), so a repeat gets the answer of its first try although the session ended since.
The question is a publish of the message's id, with a `Nats-Rollup` value that no server takes, on the exception lane of the send's topic.
The server answers it as a duplicate, naming the stored message's sequence, or refuses it, storing nothing and recording no id.
The id is that of the target's three-token agent subject, whichever subject the message is stored on, so a repeat that names another `project`, or none, finds the message that an earlier attempt stored.
A lookup with no answer is the `503` with code `not_sent`, since no message was published.
One that does not settle after the stream called an earlier attempt in process is the `503` with code `maybe_stored`.
While the deployed stream does not capture that lane, the send makes no lookup, and the process logs one WARN.
The stream's duplicate window is its retention (`streamDuplicateWindow`, 72 hours, which the listener reconciles onto the deployed stream), so a repeat finds what its key stored for as long as the message can be read.

Both routes hold the message to the max payload every send of their bus client is held to (`bus.Client.FirstCopyTooLarge`, then `measured` and `payloadLimit` in `internal/bus/payload_size.go`): the installed connection's own answer, read within `ConnLockWait` (100 ms) under `context.Background()` rather than the route's deadline, or the last limit that connection reported where a reconnect or a write holds nats.go's connection lock past that wait.
So a message past that limit is the `413` above whatever is left of the route's deadline and while the lock is held, and a last reported limit left below the connection's own refuses nothing while the connection answers its read.
Only a client that knows no max payload yet (0, before its first connection) refuses nothing there, and the route goes on to its usual answers.
The check sends nothing, and a message it refuses is refused before the sender limit or any bus request.
On the publish route it follows the role-lane project check and precedes the read of the deployed stream's subjects.

With `ENVOY_LISTENER_FINISHED_BODY_LIMIT=1` (off by default) both routes also judge a message by its finished body: the envelope as the stream stores it but without `github_body`, which no copy carries, encoded again as one JSON string, the form in which a copy's body and the read service's answer carry it to a reader, where a quotation mark of the text counts four times (`copyrules.FinishedBody`).
A message over 1,000,000 bytes in that form is refused `413`, recorded `too_large` and counted once in `envoy_listener_finished_body_refused_total`, separately from a refusal of the server's payload limit.
The initial check precedes sender admission and bus requests; a later one follows the sender-stamp read.
The server's max-payload checks remain alongside this check (`checkSend`).

### A publish to a role

The role service stores and delivers a message to a role, and decides what becomes of it.
The listener gives it the message within the same 4 s (`messageBudget`) and answers what the service says:

| What the role service says | Answer |
| --- | --- |
| A live session holds the role, and the message is stored for it | `200` with `holder` and `holder_state` |
| The message is kept for the role's next holder | `202` with `kept: true`; `200` without `kept` for a Legion daemon's message with `keep: false` |
| Nobody holds the role, or its holder no longer runs, and the message is not kept | `404` with `reason` `unclaimed` or `holder_lapsed`. For an unclaimed bare name, the error names the same name held for a project, where the caller may know of it |
| The message names no `source_session`, and no live session holds the role | `404` as above, with an `error` that says that nothing was kept, recorded `role_no_source_session` |
| `connected_only` is set, and no live session holds the role | `409`, recorded `session_stopped` |
| The key names another message to the role | `409`, recorded `forward_key_conflict` |
| The message under this key has ended unread | `410`, recorded `role_message_ended`; a repeat stores nothing |
| The holder cannot take the message's `delivery.mode` | `403` with `reason` `capability` |
| The role works for a project that the caller's credential does not name | `403` naming `topic`, recorded `not_in_project` |
| The role service refuses this sender | `403` |
| The message is larger than the role service keeps | `413`, counted in `envoy_listener_role_sends_too_large_for_service_total` |
| The sender is past the role service's own rate limit | `429` with `Retry-After`, recorded `sender_rate_limited` |
| It took no message now, or did not answer | `503` with `Retry-After`, with code `not_sent` where nothing was stored and `maybe_stored` where the message may be |

The role service keeps each message by its own rule, so `keep_for`, and `keep: false` from a session, are refused `400`.
A publish of Dispatch's to a role is answered the `503` with code `not_sent`, since Dispatch has to ask the role service itself.
`envoy_listener_role_try_again_total` counts each answer that tells a caller to ask for a role again later, by `cause`: `service_silent`, or `dispatch_through_listener` for a request of Dispatch's.

`envoy_listener_durable_outcomes_total` counts the outcome of each publish to a role that came by HTTP, by `delivery_status`:

| `delivery_status` | Outcome it counts |
| --- | --- |
| `delivered` | The role service stored the message for a live holder |
| `kept` | The role service kept the message for the role's next holder |
| `skipped` | Nobody holds the role, and nothing was kept |
| `failed` | Every other outcome |

Each publish to a role that reached this step writes one `listener publish role send` line, whose `reason` names the outcome more closely.

### Denied publishes

A publish the server denies under this listener's own grant (`bus.ErrPublishDenied`) is the
table's `403` on either route, unless an earlier attempt of it may be stored or is
still being stored (below). A keyed send whose lookup of its stored message is denied stored nothing, so
its denial is the `403`. A later denied lookup does not settle an earlier proposal the stream
reported in process: that lookup keeps the `503` with `maybe_stored` and outcome
`earlier_attempt_in_process`. A publish on either transport can be denied this way: a core
publish reads the denial from the connection's last error across its flush (`confirmPublished`,
`internal/bus/confirm.go`), and a JetStream publish, which the stream acknowledges with nothing
when the server refuses it, reads the violation the server reported under its own subject
(`deniedPublish`, `internal/bus/denials.go`). A connection keeps only its last error, so a request
that finds another subject's refusal there, while it waits for its answer, takes its own from the
order in which the connection read them (`refusalOrder`, `internal/bus/refusal_order.go`): one that
names its subject and came after its publish, never an older one. So a topic the stream captures is answered that 403
too, and so is `POST /v1/messages/send`, which publishes `notifications.agent.<id>` over
JetStream. `packages/envoy-client/src/transport.ts` does not retry a `403` (it retries every status at or past 500 and
none below it).

A denial that follows an attempt the stream may hold is no such `403`, which would say that nothing
was stored. It is the table's `503` with `code: "maybe_stored"` (`mayHaveStored`), on both
routes: the grant can be taken away between the two sends of one
publish whose connection was lost (`bus.sendStored`, whose error then says both), and while an
earlier attempt under the same message id is still in process (`onceTaken`).

### The sender limit

Both routes also hold each agent session to the operator's sender limit
(`internal/programcalls/senderlimit.go`). `ENVOY_SENDER_MESSAGES_PER_MINUTE` is how many messages one
session may send in a minute, a whole number from 0 to 60000, and an unset rate or 0 sets no
limit. `ENVOY_SENDER_MESSAGE_BURST` is how many it may send at once, a whole number of 1 or more,
and unset it equals the rate. A burst with no rate, or any other value, stops the start with an
error that names the variable (`parseSenderLimit`). The start logs one line,
`listener sender limit: <rate> messages a minute, <burst> at once, for each agent session in this
process`, or `listener sender limit: none`. Where the rate is 1, the line reads
`1 message a minute`.

The listener keeps one count for each sending session, for both routes together
(`ratelimit.Keyed`). The count starts at the burst and gains one message every 60 seconds divided
by the rate, up to the burst. The limit is each listener pod's own: what that lets a session send
with more than one pod, and when a pod's counts are full again, is stated on the docs site's Envoy
page ("The sender limit"). The sender is the session a secrets-broker token proves, else the
request's `source_session`. Only a message whose `source` is `agent` or absent
and that has a sender is counted. So a message of Dispatch (`dispatch`) or of Envoy itself
(`envoy`) is not counted, and neither is the Legion daemon's notice, which names no sender. The
check comes after the request's own checks, the publish route's `ReachesNoSession` 400 included,
and after the route's size check, so a
sender at its limit is told that the message is too large, not to wait; it comes before the route
reads a session or stores anything (`senderLimit.admit`).

A message that finds its count at 0 is answered `429`, recorded `sender_rate_limited`, and the
listener stores it nowhere. `Retry-After` gives the whole seconds, rounded up and
at least 1, until the count holds one message again (`ratelimit.Keyed.WaitAt`). The JSON body
holds `reason: "sender_rate_limited"`, `retry_after_seconds` (the same seconds),
`messages_per_minute`, `burst`, and an `error` that is the sentence `Your sending is rate limited.
This message was not sent. This listener lets one session send <rate> messages a minute and
<burst> at once. You can send it again after <seconds> seconds.` with the values filled in. Where
a value in the sentence is 1 its noun is singular: `1 message a minute`, `after 1 second`.
The Envoy client transport does not retry this response. A broker token check has
its own `429` response with `too many access tokens checked from this address` and a log
reason of `rate_limited`.

A counted message costs its sender one where the route stores it or may have stored it, whatever it answers (`senderCharge`).
So a `503` after the listener sent the message to the stream costs one, and so does a publish to a role that the role service took or gave no answer to.
A refusal before the listener sent anything costs nothing, and neither does a repeat whose first message the stream already holds.
A `duplicate` that answers a resend (`bus.StoredAck.Resent`) is no such repeat, since the first send may have stored the message it names, so it costs one: the bus's own resend after
the connection's loss took its first send's answer, and a publish the listener makes again after an
unanswered send was refused as still in process (`onceTaken`).
A repeat that finds the count at 0 is refused as a new message is, because the check comes first.

### The sender's stamp

A message's `sender` names the session that sent it, with the title, machine and directory of that session's presence and the roles that it holds.
It holds those only where the message's readers may see that session and the role by the private-project rule.
A project topic or role allows its project, a direct message the projects that the target's list names, and a public or team topic none.
Otherwise, and where the listener cannot read the sender's list within one second, the stamp is the session id alone.
Each later copy of the message carries the stored stamp.

A publish whose caller's context has already ended puts nothing on the wire; on these two routes it
is answered the 503 above. A message past the max payload is the exception:
the size check reads that limit before any context check, within `ConnLockWait`, and falls back to the last limit the connection reported when
that read does not answer, so such a message is answered the 413 above (`bus.ErrTooLarge`)
whatever its context holds.
It matters because a route's reads run before its publish under the
same deadline, and one that answers just as the deadline ends leaves the publish none: a core
subject has no duplicate window, and the client retries every 5xx
(`packages/envoy-client/src/transport.ts`), so a message emitted behind a failure answer would
reach its subscriber twice.

### The caller record

Each send or publish that reached its route has one caller record, at INFO when accepted and WARN when refused.
The `listener send` record names its `target_session`.
The `listener publish` record names its `topic`.
Both record a request ID, the route, the credential class, the verified principal, the peer address, the source and source session, and the answer's outcome and status.
A send that names a role also records that role.
The principal is the broker session, Kubernetes service-account subject, or Google service-account address that authentication verified.
There is no verified principal for a shared token or an unauthenticated request.
The peer is the socket peer, except on `ENVOY_PROXY_PORT`, where the required PROXY header supplies the peer, and from a forwarding proxy (`ENVOY_TRUSTED_PROXY_RANGES`), where it is the client address the proxy appended to `X-Forwarded-For`.
The record adds no credential or envelope body fields.
For `stored_copy_unreadable`, the server log retains the complete stored-read cause, which can name stored subjects and keys.
The `event_id` of an accepted repeat is the stored copy's, whatever its answer carries.
The `holder` field names a holder where the role topic resolved one that the caller may see.
The `outcome` is one of `accepted`, `invalid_request`, `too_large`,
`bus_unavailable`, `stream_full`, `stored_copy_unreadable`, `earlier_attempt_in_process`,
`subject_not_deployed`, `publish_denied`, `capability_refused` and `sender_rate_limited`, plus `no_live_session` for send,
`session_stopped` for a send or a publish with `connected_only` that no live session takes,
and `role_unclaimed`, `role_lapsed`, `role_no_source_session`, `forward_key_conflict`, `not_in_project` and `role_message_ended` for publish.
A kept role message records `accepted` because the listener answers 202.

Only requests for the send and publish routes get caller records.
A request that the starting gate or the sign-in refuses gets one too (`RecordRefusals`), with the outcome `auth_unavailable` for a `503`, `auth_refused` for a `401` or a `403`, `auth_rate_limited` for a `429`, `invalid_request` for a `400`, a `415` or a `421`, and `pre_handler_response` for any other status.

The line of a message the sender limit refused, and of each message that cost its sender one, also carries `sender`, the session the limit counted.
No other line of the listener carries that field.

## Dispatch's requests over NATS

With `ENVOY_DISPATCH_ENDPOINTS=on` (off by default), the listener beside Dispatch answers five NATS request subjects (`internal/listener/dispatchendpoints`, `programcalls.Front.AnswerDispatch`).
It answers for every session and project, because only Dispatch's login may send on them.
It reads the same lists, presences and roles as the `/v1` routes:

| Request | Answer |
| --- | --- |
| `interests_list` | Each session whose newest list follows the subject, with the topics that match, the time of the list and the last sign of life |
| `interests_unfollow` | `removed` with no topic: only the read service writes a session's list, and Dispatch asks the session itself to unfollow |
| `sends_resolve`, to send | Where a message goes that Dispatch then stores itself: `connected`, `stopped`, `unknown`, `outside_projects` or `refused`. What `POST /v1/messages/send` refuses before it reads the target is `bad_request` in the same words |
| `sends_resolve`, to read | What is known of a session, or of the move of its id to another sandbox. No store holds the key with which a session registered, so `live_move` and `stopped_move_registration` answer `not_found` |
| `sessions_successors` | The sessions that replaced this one in turn, as long as each acts for the same principal |
| `sessions_roles` | Each live and each unresponsive session, in `unregistered`, with the roles that the role service names for it: Dispatch lists the unresponsive ones too, and without a row it would show them with no role. `registered` is empty |

While the lists or the role service are not read yet, the answer is `unavailable` with the reason `refilling`, and where nobody can say whether a session runs it is `unavailable` with the reason `failed`.
A request to send whose message an earlier try may have stored is `unavailable` with the reason `maybe_stored`, before any other refusal, because Dispatch takes each other one as the last word on the message.
A read of who may move a stopped session names its owner only for a service, or for a person whose token carries all their rights; for each other token it says that a move does not support it.
The listener takes at most 256 requests at once and answers each further one `busy`.
It drops a request whose reply subject is not under Dispatch's own prefix.

## Delivery and traffic series

These series count what became of the messages that the listener takes by HTTP, and how long a message of the delivery probe takes to reach a session.
No label holds a session id, a role name or a topic: each label below, except `envoy_listener_durable_outcomes_total`'s `delivery_status`, takes its values from a fixed list in code, which holds `other` for a value outside it, and a counter with such a label serves each value of its list at 0 from the program's start.
A fleet reading adds the listeners' counters, and takes the largest of each gauge it reads by "maximum".

| Series | Program | Type | Labels and values | What it counts | Fleet reading |
| --- | --- | --- | --- | --- | --- |
| `envoy_listener_durable_outcomes_total` | listener | counter | `delivery_status`: `delivered`, `kept`, `skipped`, `failed` ("A publish to a role", above) | the outcome of each publish to a role, not a receipt | sum |
| `envoy_listener_role_sends_too_large_for_service_total` | listener | counter | `caller_kind`: the kind of the caller, as the role service reads it; `side`: `service` | publishes to a role that are too large for the role service, each refused | sum |
| `envoy_listener_role_try_again_total` | listener | counter | `cause`: `service_silent`, `dispatch_through_listener` | answers that tell a caller to ask for a role again later | sum |
| `envoy_listener_old_programs_total` | listener | counter | none | requests to register a session, each refused with the release to install | sum |
| `envoy_listener_finished_body_refused_total` | listener | counter | none | send and publish requests refused by the opt-in finished-body limit, once per refusal; excludes server payload refusals | sum |
| `envoy_probe_last_send_timestamp_seconds` | probe | gauge | `path`: `native_session` | the time of the last send the listener accepted; before the first, the time at which the probe started | maximum |
| `envoy_probe_oldest_unreceived_send_timestamp_seconds` | probe | gauge | `path` | the send time of the path's oldest message with no receipt, 0 when none | per path: the probe runs as one process |
| `envoy_probe_overdue_messages_total` | probe | counter | `path` | each message with no receipt 60 s after its send, by the probe's own clock, once; served at 0 for each path from the start | sum |
| `envoy_probe_overdue_messages` | probe | gauge | `path` | the messages overdue now: a late receipt lowers it, and not the counter | sum |
| `envoy_probe_send_to_receipt_seconds` | probe | histogram | `path` | the time from a message's send to its receipt; for `native_session` of the receipts over the native path alone | sum of the buckets |
| `envoy_probe_send_to_receipt_seconds_max` | probe | gauge | `path` | the largest send-to-receipt time of the last 2 minutes, 0 for a window with none ("Maximum gauges", below) | maximum |
| `envoy_probe_sends_total` | probe | counter | `path`; `result`: `accepted`, `refused`, `failed` | each send of the probe, by its result | sum |
| `envoy_probe_duplicate_receipts_total` | probe | counter | `path` | each later copy of a message the probe already received, which records no second receipt | sum |
| `envoy_probe_native_heartbeat_missing_since_timestamp_seconds` | probe | gauge | none | since when the probe's session on the native path has no standing heartbeat, 0 while the last one stands; no sample while the session is not offered the path | the smallest above 0 |
| `envoy_probe_native_heartbeats_total` | probe | counter | `result`: `stands`, `refused`, `unanswered`, `other` | each heartbeat of that session, by what became of it | sum |
| `envoy_probe_native_changes_total` | probe | counter | `state`: `stands`, `lost`, `refused`, `not_offered`, `other` | each change of what the probe says of that session | sum |

The probe holds one session of its own on the native path, and sends that session a direct message every 15 seconds as a second session of its own; `cmd/envoy-probe/README.md` has its settings.
The rules of the alerts on these series are in `alerts/README.md`.

### Maximum gauges

A histogram registered with a maximum also serves `<name>_max`: for each label set, the largest observation of the last 2 minutes, exact over a sliding window on the caller's clock, and 0 for a window with no observation.
The probe's `envoy_probe_send_to_receipt_seconds` has one, and the listener's histograms keep their series and serve no maximum.
The window is `maxWindowBuild` of `internal/metrics`, 2 minutes unless a test build sets `-X github.com/sjawhar/envoy/internal/metrics.maxWindowBuild=<d>`.

## Dispatch's CI receipt recovery

Dispatch's receipt recovery takes nothing from a receipt alone: a retained receipt authorizes no credentials, object request, claim, answer, or recovery-checked mark.
Once a lost prefix of the copy stream authorizes a canonical object read, its claim may include matching debts through the read-start boundary.
Only a matching usable answer applied by the CI intake covers those debts.
Repository, head, kind, object, context, attempt, raw stream, epoch, and boundary still limit coverage; another object or a debt above the boundary receives none.
A claim, sent request, failed read, unusable answer, or unpublished answer is not success.
Canonical recovery does not reconstruct every historical webhook field or promise event-history equivalence.

## Event lines

The listener, Dispatch, the webhook intake receiver, the role service and the daemon write one structured line on standard error for each event that the traffic measurement counts, at the place in the code where the event occurs (`eventline`).
The events are each answer a program sends on a service durable, each webhook delivery, each publish to a role and each JetStream API error answer.
A program writes the line on each path that ends with the event, and only there.
No line changes how a program delivers, answers or acknowledges, and no program serves a metric series, keeps a census, reads the stream or holds a bucket or a grant for the measurement.
The measurement reads the lines with the query files of "The measurement's numbers", below.

### The form of a line

Every line goes through `internal/logging`'s `NewCloudHandler`: one JSON object a line, at INFO, in the form Cloud Logging reads, whatever handler the program writes its other logs with.
The listener, the intake receiver, the role service and the daemon write their other logs with `level` and `msg`, so the lines do not go through the handlers of those logs.
Each kind of line has one event name and a fixed set of keys, held by one Go type whose constructors build only the states its keys allow, and a test pins each set.

Every line, a mark among them, carries these keys:

| Key | What it holds |
| --- | --- |
| `time` | the time at which the program made the line, in RFC 3339 with nanoseconds, UTC |
| `severity` | `INFO` |
| `message`, `event` | the event name |
| `program` | `listener`, `dispatch`, `intake-receiver`, `role-service` or `daemon` |
| `replica` | the replica the program names itself by: the listener's instance (`listenerInstance`), the host name of Dispatch, the receiver and the role service, the daemon's project |
| `lifetime_id` | the id of the process's lifetime, 32 lower-case hexadecimal digits, made when the program starts its `Log`, so a container restart that keeps the replica's name gives a new id |
| `lifetime_start` | when that lifetime started, in RFC 3339, UTC, to the second |
| `line` | the line's number in its lifetime's line sequence |

`stream_seq`, `delivery_count`, `line`, `last_line`, `body_bytes` and `code` are JSON numbers, and every other value is a JSON string.
A line holds no message body, message header, full subject, credential or hook URL: a line about a stored message names its subject family (`eventline.SubjectFamily`), never its subject.

A program starts its `Log` once (`eventline.Start`), before its first NATS connection, so that no answer of its start goes unwritten: the listener and Dispatch in `main`, the intake receiver and the role service in `run` once their settings are read, and the daemon in its command's `start` right before `daemon.Run`.
Each Dispatch subcommand that connects to NATS, `ci-purge`, `ci-backfill`, `ci-lane` and `redeliver-webhooks`, sets `writesLines` in its row of the subcommand table (`cmd/dispatch/subcommands.go`), and `subcommandMain` starts the `Log` before it runs such a subcommand and stops it before the process exits with the subcommand's code; no other subcommand starts a `Log` or writes a line.
A second start in one process panics, since a process has one lifetime.
Before the start, and in a program that never starts one (`envoy-infra`, `envoy-mcp`, `natstail`), every write does nothing.

The listener, Dispatch, the daemon, the intake receiver and the role service each write their lines through one queue, so a slow standard error never holds a delivery or an acknowledgement.
A write waits for no output, so a line written under a lock or in an ordered or timed step holds none of them up: the `Log` gives each line its number and its time in one step when the program makes it, before the queue; the `Log` puts each, with a copy of the first 4 KiB of each of its strings, masked before the cut, in a queue of at most 4096 entries and 4 MiB of their messages, keys and string values, and one goroutine writes the queue to standard error in the order the entries came.
An entry that finds the queue full, by its count of entries or by their bytes, because standard error takes nothing, is lost, and its number is a gap in its sequence.
Dispatch, the intake receiver, the role service and the daemon stop their `Log` right before each exit after its start but those listed below (`eventline.StopWindow.StopLog`), and the listener right before the exit of its ordered stop (`eventline.StopBy`): the stop ends the marks and writes what is queued until a deadline, and returns by that deadline, so a clean stop loses no line unless standard error takes nothing until then.
The listener has one more exception: its stop does not wait for a handler of a subscription that it has replaced (`registerSubscription`, `internal/bus/nats.go`), so a line that such a handler has yet to write can be lost.
A line written after the stop is still numbered, queued and written in its turn.
A stop's first cause sets its deadline (`eventline.StopWindow`): a stop that no signal of a runtime's kill began, a failure or another exit, ends the write 5 seconds after that stop began (`Begin`), and a signal that a runtime's kill follows ends it half a second before that kill (`Watch`).
A stop that begins after such a signal waits for the signal's kill to be in the window before it opens it (`Begin`), so the signal stays the first cause however near the two came.
A signal that arrives during a stop another cause began can only bring the deadline earlier, to half a second before its own kill, and never later, so a SIGTERM during a drain a failure began does not give that drain the signal's window; a stop a signal began keeps its window.
Dispatch's server stops it through one exit (`exit`, and the deferred `StopLog` of `serveDispatch`): its kill after a signal is its 30-second stop budget (`stopGrace`) after the signal, taken as the signal arrives (`killAfter`); every cancel of its process context begins the window before it ends that context (`Begin`, then the cancel), so a stop that ends that context without a signal, a Serve failure, a refusal by the registry of live servers or a boot exit, ends the write 5 seconds after it began, and a signal that lands right after such a cancel only brings that end earlier; its subcommands stop it with `eventline.Stop`.
The intake receiver stops it in `run`: its kill after a signal is Cloud Run's, 10 seconds after the signal, stamped as the signal arrives (`stopWindowOf`, `stopGrace`), so a signal during its settings read, its start or a drain that a failure began counts from its arrival, whether its drain ended in time or with `serviceboot.Run`'s deadline error, since writing the queue is no wait for the drain; each failure begins the window, so a later signal only shortens it.
The role service stops it in `run`: its kill after a signal is the 15 seconds that `cmd/role-service/README.md` asks a deployment to give its stop (`stopGrace`), stamped as the signal arrives, and a run that fails ends the write 5 seconds after its failure.
The daemon stops it in `legiond start` (`internal/app`'s `start`, where `legion start` hands over): its kill after a SIGTERM is its pod's 30-second grace after the SIGTERM, stamped as the SIGTERM arrives, since `app.Main` watches its signal context before any command runs (`killAfterSIGTERM`, `stopGrace`); `daemon.Run` begins the window first as it halts (`Begin`), which a SIGTERM's kill then keeps, so its stop that no SIGTERM began, a SIGINT, a failed serve or another exit, ends the write 5 seconds after its stop starts.
No program writes the queue past its runtime's kill.
The listener stops it on its ordered shutdown (`shutdownListener`) with `eventline.StopBy` at the stop's own deadline, `stopBudget` after the stop began, so the drain takes only what the stop's steps leave of that budget; every exit without that ordered stop, a failed start among them, goes through `exitListener` (and `fatalListener`), which exits at once and writes nothing still queued, so those lines are lost, as for a killed process.
Beside the listener's exits without its ordered stop, these skip the stop and can lose the lines still queued: a kill, an unrecovered panic, a listener's SIGTERM or SIGINT before it installs its signal handler, a SIGTERM or SIGINT to one of Dispatch's subcommands, which handles neither, and the daemon's exit once it finds that another daemon took its project's hold or a newer leader epoch (`projectHold.check` and `deposed`, `packages/daemon/internal/daemon/project_lock.go`), which exits at once so that two daemons never run one project.

The listener also writes an operator line of its own for a publish to a role, `listener publish role send`, which names the holder, not the caller.
It has no stamp and no line sequence, and no count reads it.

### The line sequence and the marks

The line sequence starts at 1 in each lifetime and counts every line of every kind, the marks included.
Every 60 seconds the `Log` writes an `envoy.mark` line, which takes the next number and names the number issued before it in `last_line`, so a lost line, a lost mark among them, shows as a gap in one lifetime's sequence (`docs/queries/line_gaps.sql`); a test build of Dispatch or of the intake receiver sets the interval with `-X main.eventMarkIntervalBuild=<d>`.
Each program writes its first mark at its start.

The gaps do not show three losses: one after a lifetime's last kept mark, which also holds the lines that a stop that waited out its bound, or an exit that skipped the stop, did not write; one before its first kept line or mark in the copy, where none of the lifetime is kept in the 5 minutes before the day; and a lifetime of any program with no kept line at all.

### The kinds of line

| `event` | Program | Keys besides the stamp |
| --- | --- | --- |
| `envoy.durable_ack` | listener, Dispatch, daemon | `durable` (the durable's logical name), `stream_seq` (the sequence in the durable's own stream), `subject_family`, `outcome` (`ack`, `nak` or `give_up`), `delivery_count` |
| `envoy.mark` | every program | `last_line` |
| `envoy.webhook` | listener, intake receiver | `route` (`github` or `slack`), `webhook_event`, `action`, `hook`, `result` (`stored`, `duplicate`, `refused` or `ignored`), `body_bytes`; `observation` (`new`, `change` or `redelivery`) only for a check run the listener records |
| `envoy.role_send` | listener, Dispatch | `path` (`publish` or `outbox`), `role`, `caller_class`, `caller`; for `outbox` also `event_id`, `role_route` and `actor` |
| `envoy.jetstream_api_error` | listener, Dispatch, role service, daemon | `family`, `code`, `caller` |

### Answers on service durables

The listener, Dispatch and the daemon write `envoy.durable_ack` for the answers on the service durables listed below.
The line's `stream_seq` is the message's sequence in the durable's own stream: `ENVOY_NOTIFICATIONS` for every durable but Dispatch's CI lanes `dispatch-ci` and `dispatch-ci-receipts`, which read the CI copies and receipts streams.
A give-up writes one `give_up` line and no `ack` line, whether the program acknowledges the message to the server, as Dispatch and the listener do, or terms it, as the daemon does.
Each program builds the line with `eventline.NewDurableAck` from the delivery's metadata, in nats.go's form or in jetstream's: its stream sequence and delivery count, both 0 where the metadata did not parse.

- The listener, on `listener-ci-repairs` (`bus.ListenerCIRepairsDurable`), whose messages are Dispatch's repair answers: it writes one line for each answer the client sent, by what it made of the message.
  A failed write of the CI record writes `nak`.
  An acknowledgement of a message the listener should fold and never will writes `give_up` and no `ack`: one that is no envelope, an envelope with no repair message, a body that does not decode, or an answer a record's bounds refused (`bus.ErrTooLarge`).
  Every other acknowledgement writes `ack`: of an answer folded, and of a message that holds nothing for the listener to fold, which is a lane control, a replay, an answer with no body, one that names nothing the record keeps, or one of a kind the listener does not fold.

- Dispatch, on `delivery-events` and `delivery-pull-requests`, the delivery intake's durables (`internal/dispatch/delivery`), and on `legion-state-events`, the legion intake's (`internal/dispatch/legion`), each line only once NATS took the answer.
  Every acknowledgement writes `ack` (`intakeDelivery.acknowledge`), and every hand-back, with a delay or without, writes `nak` (`publishHandBack`).
  The event intake writes `give_up` and no `ack` for a message of which it gives a part up (`fateOf`, `Intake.settle`).
  It also writes `give_up` for an event that the merge window could not apply and that it parked, because no later pass applies that event: the repair pass reads from GitHub what it names.
  The message has one answer, so either writes `give_up` even where the rest of the event is kept.
  An event that is kept in `delivery_owed_envelopes`, with nothing given up or parked, writes `ack`, because the reconcile's replay applies it.
  A window record that an earlier delivery stored is not lost, though the last delivery had no time left to read its claim: the park finds the claim (`parkPastCap`), and the line is `ack`.
  Where a park committed and its answer was lost, the next delivery finds the claim too, and writes `ack` although the repair is still owed; a malformed event writes `give_up` then as well.
  The event intake also acknowledges, without decoding it, each message its durable's filters deliver that it does not handle, GitHub's job messages among them.
  The legion intake (`legion.Intake.deliver`) answers through `HeldMessage`: a message released after `stateMaxHolds` hand-backs with its read still owed is acknowledged with `HeldMessage.GiveUp`, which writes `give_up`, and a message whose hold a write of the project's Legion setting ended, superseded by that write, with `HeldMessage.Ack`, which writes `ack`.
  The CI intake (`CIIntake`), on each of its lanes' durables (`dispatch-ci` on `ENVOY_CI_COPIES`, `dispatch-ci-receipts` on `ENVOY_CI_RECEIPTS` and `dispatch-ci-notifications` on `ENVOY_NOTIFICATIONS`), writes each line only where the client sent the answer.
  Each of its hand-backs, with a delay or without, writes `nak`.
  An acknowledgement of a message the intake will never apply, one parked `poison` or `undecodable`, refused for its subject or refused as a receipt it cannot place, writes `give_up` and no `ack`, since no replay takes it (`ciAckOutcome`).
  Every other acknowledgement writes `ack`: of a message applied, of one parked `no_handler`, which a later build's handler replays, or `lock_conflict`, which the intake's replay applies later, and of a copy refused as a duplicate of one applied or so parked.
  Each copy in a fetched batch that the intake hands back whole, at the stop, a watch failure or an epoch change, writes `nak` (`handBack`).
  A message whose metadata does not parse gets no answer and so no line.

- The daemon, on its `legion-go-<project>-*` durables (`internal/intake`), naming each by the consumer that the message's metadata gives: `ackMessage` writes `ack`, `nakResolve` writes `nak`, and `terminate`, whose every caller is a give-up, writes `give_up`, each only where the client sent the answer.

ClickHouse's reader writes every message it takes into ClickHouse and no line, so `clickhouse-notifications`' count is a query of ClickHouse ("The ClickHouse count", below).
A durable that no program of this repository answers writes no line, and a program outside this repository that writes the same line with these keys into a store the measurement copies is a source of these counts there.

### Webhooks

Each webhook delivery whose signature checks writes one `envoy.webhook` line: the listener's in `internal/webhook` (`GitHubHandler`, `SlackHandler`, through `webhookLine`), as the handler returns, and the intake receiver's in `internal/intake/receiver` (`answer`).
A delivery whose signature fails writes none.
`webhook_event` is GitHub's event or a Slack delivery's kind (`eventline.SlackKind`), and `action` is the payload's action and `hook` the hook's id, each empty where the delivery has none.
GitHub's event and the hook's id come from headers the signature does not cover, so a signed body sent again with other headers chooses them, and the action is whatever the body says.
The line writes each in a fixed form (`eventline.NewWebhook`): an event or an action of lower-case letters, digits and `_` of at most 64 bytes, and a hook empty, `none` or of at most 20 digits; any other value is written `other`.
A listener delivery takes one result, however many topics it publishes to: `refused` where the route's first answer after its signature checked has a status of 400 or more, as it has where its CI record or a publish failed (`webhookLine`, which keeps that status as the route commits it); otherwise `stored` where any publish stored a message or the CI record took an observation as new or changed; otherwise `duplicate` where a publish or the record found a copy it held already; and `ignored` where it published and recorded nothing.
The result includes each CI copy, Dispatch receipt, session reference and session receipt acknowledgement, even when an earlier publication of the delivery was a duplicate.
Suite facts, commit statuses and CI head notes (`NoteJobAttempt`, `NoteDroppedRun`) contribute their semantic outcome: accepted new or changed facts are `stored`, applicable unchanged facts are `duplicate`, and an observation skipped by the record's admission rules, given way at its bounds, or finding no applicable head contributes nothing.
Staging a pending job attempt with no applicable CI head contributes nothing, and a write of only the webhook mark or repository identity does not turn repeated facts into `stored`.
Workflow suite facts, commit statuses and CI head notes add no `observation`.
A check run that the listener records also carries `observation`, what its CI record made of the delivery: `new`, `change` or `redelivery` (`cistore.DecisionNew`, `DecisionTransition`, `DecisionRepeat`).
A delivery that names one or more pull requests takes one observation from the returned decisions of their records: new where any record took it as new, otherwise change where any took it as a change, and otherwise redelivery, independent of the order GitHub lists the pull requests.
A delivery that names no pull request, which the listener folds into each record it holds of the commit (`cistore.Store.RecordHeld`), follows the same precedence (`heldDecision`).
A separate publication (such as a CI copy or a readiness envelope) never raises or removes `observation`.
A check run new to or changed for any record is `stored` with observation `new` or `change`.
When every record held it already, its observation is `redelivery`: the result is `stored` if a separate publication stored a message (including a resend), and `duplicate` otherwise.
A commit with no record adds nothing to the result, and neither does a record past its bounds that refused the delivery, which the delivery goes on past.
A record write (attributed or held) that fails after some records were written is `refused`, and a check run's line carries the observation of only the decisions returned before or with that failure.
The receiver records no check run, and its line for Slack's `url_verification` has the result `ignored`.
A reading takes the lines of the program that serves the public route, never the listener's and the receiver's added together.

### Role sends

The listener writes one `envoy.role_send` line for each publish to a role, where it enters, whatever happens to it next: delivered, kept, unclaimed or refused.
Dispatch's outbox writes one on each pass that settles a role route.
Each line's `path` names its place:

- `publish`: the publish route, for a publish to a role's topic, one that the route refuses before it asks the role service included.

- `outbox`: Dispatch's outbox (`internal/dispatch/outbox`), for each role route it works out for an event.

The line names the role, the caller class and the caller.
On the publish route, the role is the one that the message's topic names; a topic that is malformed or holds a wildcard names none, and the line holds the claim key of the topic's text after `notifications.role.`.
That key leaves out the default project's `_.` before a single token, as a role's own name does, so `_.*` is `*`, and keeps it before more than one, as in `_.foo.bar`.
The listener takes the class from the credential: a Legion daemon's broker token is `daemon` and any other broker token `session`, each naming its session; Dispatch's verified principal is `dispatch` and any other verified principal `service`, each naming itself; the shared token is `shared_token`; and any other credential is `other`.
Where the class is `shared_token` or `other`, the caller is the envelope's unverified source session.
A request that the route refuses before it reads a topic, such as an unreadable body or a wrong method, is no publish to a role.

The outbox's line has the class and caller `dispatch`, and names the event's id, the role route as `role:<role>` and the event's actor (`writeRoleSend`, `eventline.NewOutboxRoleSend`).
The outbox writes it in `settleEvent`, on each pass that settles the route itself, whatever the event comes to.
A forward or a keep that NATS took, and a forward it refused for good, are final, since the batch's record keeps them and no later pass sends them again, so their lines are written even on a pass that releases the event for another send lost with its connection; the echo skip of the holder's own event and the skip of a role name that no claim can name count as such a send.
A forward backed off, and a route that a mention of the comment already served (`sendState` `skipped`), have their lines only on a pass that does not release the event, since the next pass decides them again.
A mention has served the route when it delivered the comment to the session that holds the role or, for a role that no session holds, when a mention of that role was delivered or is kept (`decideRoleIntentCopy`).
A route that waits for a mention still being sent, or that an earlier send of the same issue or document holds back, has no line until the pass that settles it.
The notice of an expired copy and a copy that Dispatch keeps again for its role (`role_expiry.go`) write none.
A route can have lines from more than one pass, so a count counts each pair of event id and role route once (`docs/queries/role_sends.sql`), and the outbox keeps no state for it.

### JetStream API errors

Each site in the listener, Dispatch, the role service or the daemon that handles a JetStream API answer writes one `envoy.jetstream_api_error` line for an answer that carries an error code a server sent.
It writes it through `eventline.APIError`, which takes the caller's name, the API family and the answer, or through `eventline.APIErrorCode`, with the code the caller decoded from a raw request's answer.
`family` is the request's subject after `$JS.API.` up to its stream or consumer name (`CONSUMER.INFO`, `STREAM.MSG.GET`), `code` the error code (10014 for a missing consumer) and `caller` the function that handled the answer, as `census -jsapi` names it ("The tools that check the lines", below).
A request helper or a wrapper of the bus whose own body handles an answer, rather than handing it to its caller, writes that answer's line in the body, under the body's name: `refusalReads.AddConsumer`'s consumer read before its create, `KeyValue.tooLarge`'s read of the bucket's limit and `KeyValue.StreamGone`'s reads.
A raw request whose subject the census cannot read writes its line in its own function too: `KeyValue.subjectsPageAt`, `leaderInfo`, `storedValue`, `streamInfo`, the mailboxes' `stream.send` and, for an answer of a server that does not lead the stream, `LeaderAsks.Request`.
`Client.Subscribe` in the bus reads a push consumer itself where the caller gives no address, and writes the line of that read as `CONSUMER.INFO` (`deliveryAddress`).
After its read finds the consumer, `refusalReads.AddConsumer` calls nats.go's `AddConsumer`, which reads the consumer again and, where that read finds no consumer or no stream, sends the create and returns the create's answer.
The error does not say which of the two requests it answers, so `refusalReads.AddConsumer` makes that call on a copy of its JetStream context, built again with the options the bus built it with and a trace of the requests the copy sends: it leaves an answer that follows a create to its caller's `CONSUMER.CREATE` line, and writes any other as `CONSUMER.INFO`.
These answers write no line:

- an answer with no error, and a transport error, which carries no code;

- an answer of the `DIRECT.GET` family: nats.go answers a direct get that found no message with `ErrMsgNotFound`, whose code, 10037, nats.go made itself from the server's 404;

- nats.go's `ErrJetStreamNotEnabled` value (10076), which nats.go returns in place of a request that no server answered; jetstream's `AccountInfo` returns that value for a 10076 that a server sent, so that answer writes none either;

- the answer to a key-value write, which is a publish acknowledgement, not an API answer;

- an answer that nats.go handles inside itself and does not return, which reaches no call site: the answer of no such consumer or no such stream to the read inside nats.go's `AddConsumer`, on which it sends the create, and the answer of no such stream (10059) to the read inside its `KeyValue`, in place of which it returns its own `ErrBucketNotFound`, a value with no code, so `openExisting` and `openKeyValue` write no line for a bucket that does not exist;

- the answer to a call of one of this module's own interfaces whose implementation writes the line itself: the caller writes none, since that would be a second line for one answer.

The other programs that call JetStream write no such line: `envoy-infra` as the topology Job, `envoy-mcp` and `natstail`.
Each server's `/jsz` totals (`api.total`, `api.errors`) hold every answer the server sent, the answers that nats.go handles inside itself among them, so the lines explain a part of `api.errors` and the rest is a remainder that no line explains.

### Where the lines are kept

Each program writes its lines to standard error.
In production the listener, Dispatch and the daemon run in the project that runs the envoy cluster, and that project's `_Default` Cloud Logging bucket keeps their standard error for 30 days, with no exclusion or sink that drops it, as read from the deployment's configuration on 2026-12-21.
The bucket is not locked, so a later change of its configuration can change that retention.
A query that filters on `logs/stdout` finds none of these lines.
Log Analytics is not enabled on that bucket, as read on 2026-12-21, so the measurement copies the day's lines to Cloud Storage with `gcloud logging copy`, within the retention, from 5 minutes before the day's start to 5 minutes after the day's end.
That is more than one mark interval on each side, so a kept mark after the day bounds each lifetime's tail at the day's end, and the last one before the day shows a loss at its start.
The measurement runs the query files over the copy, and does not page the entries out through `entries.list`, which allows 60 requests a minute for a project and is not meant for reads of this size.
The measurement reads the production deployment alone.

### Volume

At production's rates as read in December 2026, the lines are at most about 6 million a day: 23 to 33 acknowledgements on service durables a second, 24 webhook deliveries a second and 16 JetStream API errors a second.
At about 1 KiB that Cloud Logging bills for each entry, that is about 6 GiB a day, about $3 a day at $0.50 for each GiB after the free 50 GiB each month ([pricing](https://cloud.google.com/products/observability/pricing)); at ten times the load, it is about $30 a day.
The lines of `dispatch-ci`, one for each answer of Dispatch's CI intake, come to at most about 2 million a day, about 2 GiB and about $1 a day, by GitHub's webhook rate on 2026-12-01.
No line is sampled.
A line for each JetStream API call, not only each error, would double the volume, so the totals of calls come from the servers.
Envoy's log handler has no level setting (`internal/logging`, `slog.LevelInfo`), so a deployment that does not want the lines drops them with an exclusion filter on their event names in its log router, which keeps them out of storage and billing ([exclusion filters](https://cloud.google.com/logging/docs/routing/overview#exclusions)).
The GKE logging agent keeps up with 100 KiB a second on each node ([GKE](https://cloud.google.com/kubernetes-engine/docs/how-to/adjust-log-throughput)).
At ten times the load, one node's listeners can pass that rate, and the agent can then drop lines; the line sequence shows each such loss.

## The measurement's numbers

The traffic measurement runs each read and query outside the programs.
This section names the source of each of its numbers: a query file over the lines or the measurement's reads, or a query of another store where no file reads it.

### The query files

`docs/queries/` holds one DuckDB file for each number below that reads the lines, the read of one day of the stream or the consumer-list reads.
It also holds the file that reads the gaps over the lines and marks, `line_gaps.sql`.
The measurement runs each file unchanged over its copy of the day, and the tests of the lines run them over their own kept lines.
`docs/queries/queries.go` fixes each file's inputs: the copy's entries, one Cloud Logging entry for each line, with its keys under `jsonPayload` and its time and severity on the entry; and the JSON-lines schema of the stream read and of the consumer-list reads, which the measurement writes its reads in.
Each file takes the window's bounds and its inputs as parameters, and applies the window to each entry's own timestamp, the time the program wrote in the line, never the time Logging received it; a file that counts the messages of the stream read applies it to each message's stored time.
Each file counts each pair of lifetime id and line number once, since a copy run again over the same hours repeats entries, as a cancelled copy keeps what it wrote.
A file reads only the keys this document fixes for each line, and no file reads a key a program adds of its own.
Each gap qualifies only the numbers that read its source: those of `line_gaps.sql` sit beside the numbers that read that program's lines.

### The tools that check the lines

`linequery` runs a query file as the measurement does: it writes a test's kept lines as Cloud Logging entries in the form of an entry read from the store (`linequery/testdata/copied-entry.json`, every value a placeholder), writes the reads in the schema that `docs/queries/queries.go` gives, and runs the file with DuckDB.
The tests pin the DuckDB command-line release, 2.0.1, by version and sha256 for each CI platform in `bazel/tools/pins.yaml`, as a declared Bazel input (`//bazel/tools:duckdb`, which `DUCKDB` names), since Bazel's sandbox denies the network; a test without it fails and never skips, and the measurement fetches the same version with the same checksum.
The `TestTheQueryFiles` tests (`linequery`) hold each file's counting and window rules over hand-made entries and reads, and the live tests of Dispatch run the files that read its lines over the lines they kept.

`census -jsapi` (`internal/measurebounds/census`) checks that each site that handles a JetStream API answer writes its line.
It type-checks the non-test files of every package the listener, Dispatch, the intake receiver, the role service and the daemon build, and takes as a site each call, outside a request helper's, a wrapper's or a forwarder's own body, of a JetStream method of nats.go that sends a `$JS.API.` request (publishes, pulls and a subscription's `Unsubscribe` left out, but a key-value watcher's `Stop` in, since it deletes the consumer nats.go made for the watch), of a bus request helper or wrapper method, of a function that sends a request and hands its answer back unread (`forwarders`), of one of the module's own interface methods whose implementation makes such a request, or of a request handed a `$JS.API.` subject.
A site passes where a call of `eventline.APIError` or `eventline.APIErrorCode` in its own function, with a constant caller spelled as the census names that function (`Recv.Method` for a method, the function's name otherwise), covers it, or where `jsapi-exceptions.txt` beside the command names the site with the reason its answer gets no line there: the answer is a publish acknowledgement (a key-value write), or the function forwards the answer unread to a caller whose site writes it.
The census prints `MISSING` for any other site.
A line helper call covers the nearest site that starts before the call ends and that no other call covers, so a function with two sites needs two calls, and a site inside the call's own arguments is covered by it; walking back, it also covers each earlier such site that lies, beside each site the call already covers, in another arm of one `if` or `switch`, and passes over each that does not, since only one arm's request is sent.
It covers no site after which a `return` or a `panic` in the site's own block, or in a block around it within the same function or function literal, leaves before the call, unless a jump that can pass over the exit comes between them: a `goto`, a labeled `break` or `continue`, a `break` that no `for`, `switch` or `select` between them takes, or a `continue` that no `for` between them takes.
The census reads no family from a line helper call, so a reader of the census holds each site to its own family.
A program the census names whose package its module does not hold prints `UNKNOWN`, and the census exits 2.
It prints `INNER` for a line helper call in a request helper's, a wrapper's or a forwarder's own body whose caller is that body's function, a body that handles an answer itself, which no call of it hands its caller; and `UNTRACED` for one in a function with no site that hands a request a subject the census cannot read, such as a parameter or a prefix its caller gives, whose request can be a JetStream API request no site names.
Any other line helper call whose caller is not the function of a site in its own function is `STRAY`.
`go -C packages/envoy run ./internal/measurebounds/census -programs "$PWD"`, from the repository's root, runs it over this module and the daemon's and exits non-zero on each `MISSING`, `STRAY` and `UNKNOWN` line, while `INNER` and `UNTRACED` lines fail nothing.
It runs before a merge as a program, so a later change that adds a JetStream API call site with no line is caught only by a run of the census or by a larger `/jsz` remainder in the measurement.
To add a site, call `eventline.APIError("<function>", "<family>", err)` in the function that handles the answer, or `eventline.APIErrorCode` with the code it decoded from a raw answer, and run `go -C packages/envoy run ./internal/measurebounds/census -jsapi "$PWD/packages/envoy" ./<package>/...` from the repository's root (`"$PWD/packages/daemon"` for a daemon package); where the answer gets no line there, add the line `<import path> <function> <callee> <reason>` to `jsapi-exceptions.txt` instead.

### Where each number comes from

- Stored messages a second, and their size, by subject family: `stored_messages.sql`, over the read of one day of the stream, which holds for each message its sequence, time, full subject, subject family and data size, and no part of its body.
  The read lies within the stream's 72 hours; it starts earlier where the ClickHouse count's subject list needs it, and runs within 72 hours of the message at the lowest floor that the list needs ("The ClickHouse count", below).
  Messages before the day serve only that list.
  A day is measured only where every read of the stream's information through the window, under the JetStream reader grant (`natsgrant.JSRead`), from the second-to-last consumer-list read before the day's start through the day's stream read, names the retention `limits`, and the day's stream read misses no sequence apart from age at the stream's front; otherwise the day is not measured.
  The full subject, which can name a private project, serves only the join of eligible recipients and the ClickHouse count: it stays inside the production project and is dropped after them.

- Eligible recipients for each stored message, by family: `recipients.sql`, over the stream read, the consumer-list reads and the `envoy.durable_ack` lines ("Eligible recipients", below).

- Deliveries a second on the service durables, counted on the acknowledgement: `durable_acks.sql` counts the `ack` lines of `envoy.durable_ack`, without the `give_up` lines, once for each durable and stream sequence.
  `clickhouse-notifications`' count is a query of ClickHouse ("The ClickHouse count", below).

- Webhook deliveries by route, event and hook, body sizes and check observations: `webhooks.sql`, whose rows name the program, since a reading takes the program that serves the public route.

- Role sends by caller: `role_sends.sql`, where a listener line is one send, and the outbox's sends are its pairs of event id and role route, each counted once.

- JetStream API calls and errors by code, and the caller of each error: the totals come from each server's `/jsz` (`api.total`, `api.errors`), which hold a remainder that no line explains ("JetStream API errors", above), and the code and the caller from `jetstream_api_errors.sql`.

- Messages stored each minute: no file reads it.
  It is the rise of the stream's last sequence, `nats_stream_last_seq` for `ENVOY_NOTIFICATIONS`, which the hub's prometheus-nats-exporter gives from each server's `/jsz` every 30 seconds.
  Each copy's series carries its leader and server as labels, so a leader move or a restart starts a new series.
  A reading takes, at each minute's end, `max by (stream_name)(nats_stream_last_seq{namespace="envoy",stream_name="ENVOY_NOTIFICATIONS"})`, and takes the minute's rise as that value less the highest value of every earlier minute, never below 0: never a rate or an increase of one series, and never a sum across copies.
  A copy behind the others can make the highest value fall for a while, as when the server that held the highest copy restarts, and that fall counts nothing.
  A minute with no fresh sample is unread; the next read minute's rise covers both, and the window's first minute takes the minute before the window as its baseline.
  The count misses a stream made again or restored, and a purge past the stream's end.

- Writes a second to each key-value bucket: no file reads it.
  It is the rise of the last sequence of each bucket's stream, from the stream information that the JetStream reader grant reads, read through the window.

- NATS connections and reconnects an hour: no file reads it.
  It is the rise of each server's `nats_varz_total_connections`, which the hub's prometheus-nats-exporter serves from `/varz`, with `nats_varz_connections` for those open.
  A reconnect is a new connection there, so the count holds connections and reconnects together.

### Eligible recipients

`recipients.sql` takes a message's recipients as the distinct recipients of its lines: the durable of each `envoy.durable_ack` line, by its logical name, leaving out `dispatch-ci` and `dispatch-ci-receipts`, whose sequences are another stream's.
To these it adds each consumer whose filters match the message's full subject, in the consumer-list read of the message's minute, and that has no line for that sequence.
A consumer matches only where its creation time (`created`) is at or before the message's time, so a consumer made later in the minute does not count for it.
This covers each durable that writes no line.

A durable that writes no line, ClickHouse's reader among them, counts its eligible messages from the stream read and its filters in the consumer list: it is a recipient of a message its filters match only where some consumer-list read of the window shows its delivered stream sequence at or above that message's sequence.
So a durable that nothing reads is left out: the retention durable, `keep-to-max-age-g<gen>`, by its name, and any other durable whose reads never show that sequence, as one whose reader runs at no replica.
The file reports each consumer left out for a message on a `left_out` row of its own, with its reason (`retention_durable` or `never_delivered`) and the number of messages it is left out for.

It counts no session: a session reads the copies in its mailbox and has no consumer on this stream.
The listener makes ClickHouse's durable with `bus.ClickHouseFilters` but never updates one that exists, so the report names any difference between those filters and the ones the reads show.

### The ClickHouse count

ClickHouse's reader acknowledges `clickhouse-notifications` and writes no line, so its deliveries are a count of ClickHouse's `events.bus` for the day, within its retention, as `legion_dispatch_reader`, within that grant's limits: 5 seconds, 2 GB of memory, 200 MB read and 100,000 result rows a query (`internal/dispatch/telemetry/REFERENCE.md`).
`events.bus` holds no stream sequence and keeps a redelivered message as a second row, so the count counts each pair of subject and body MD5 once in the day: two different messages with the same subject and body count once.
It runs one query, or one set of slices, for each subject in its list, with `stream`, `subject` and `written_at` in its filter, so that the table's key, `(stream, subject, written_at)`, narrows what it reads:

```sql
SELECT DISTINCT MD5(body)
FROM events.bus
WHERE stream = 'ENVOY_NOTIFICATIONS'
  AND subject = {subject:String}
  AND written_at >= {from:DateTime64(3, 'UTC')}
  AND written_at < {to:DateTime64(3, 'UTC')}
```

The list is the subjects that match the filters the consumer-list reads show for `clickhouse-notifications`, among the messages that the stream read holds from the lowest acknowledgement floor of that durable in the consumer-list reads, from the second-to-last one before the day's start through the second one after the day's end.
`written_at` is when the reader wrote a row, and a message stored before the day that the reader wrote, or wrote again, in the day lies above that floor.
A query of `DISTINCT subject` over the day is not used: the table is partitioned by month, so a query with no subject in its filter reads every part whose times meet the day, which after merges can hold most of the month, and can pass 200 MB.

The stream read gives each subject's messages and bytes.
A subject whose day passes 50 MB or 25,000 messages, a quarter of each limit, is read in slices of `written_at`, each answering its distinct body MD5s, and the repeats across slices are removed.
A whole-day query or a slice that fails a limit is read again in halves, down to one minute of `written_at`.
A one-minute slice that still fails a limit is counted by `count()` of its rows, which counts each copy and each repeated body.
Where `count()` also fails a limit, the minute's count is the number of the subject's messages in the stream read whose sequence is above the durable's acknowledgement floor at the consumer-list read one before the last read before the minute, and at or below its delivered stream sequence at the read one after the first read after the minute.
The report flags each minute counted by `count()` or by the stream read, and a day with a flagged minute has a count that is an upper bound.

A day is flagged, and not measured, where the durable's creation time in any of those reads is later than the second-to-last read before the day's start, since a listener then made it again and it writes the stream again from its first message; or where the stream's first sequence at the stream read is above the lowest floor that the list needs plus 1.
The whole count, exact or an upper bound, has these limits, which the report states beside it: a pair whose earlier copy was written before the day can be missed; and the count holds only where the clocks of the reads and of ClickHouse differ by less than one read, and where the durable's floor does not fall, as it can where the server lowers it after the stream loses data.

## Profile server

`ENVOY_PROFILE_PORT` starts a profile server on a port and a mux of its own, bound on `ENVOY_LISTEN_HOST` (`cmd/listener/profile_server.go`).
It serves `net/http/pprof`'s index (`/debug/pprof/`, which serves `heap` and the other named profiles), `cmdline`, `profile` (a CPU profile) and `trace`, in a server with its own read-header timeout.
It answers 404 to `/debug/pprof/symbol`, which the index page still names: that handler reads a request of any size and holds its whole answer in memory.
Without that route, `go tool pprof` reads each profile in its default format, which carries the function names, and fails on the text format (`?debug=1`) where it has no copy of the program.
The server reads at most 1 KiB of a request's body, which no route needs: the other handlers read a request's form, and without the limit they hold tens of megabytes of it in memory, and a larger file in the temporary directory, for as long as the profile runs.
Unset, no profile server starts; `0` binds a port the kernel chooses and logs the address it bound, for a test; a value outside 0 to 65535 refuses the start, naming the setting.
Neither the API port nor `ENVOY_PROXY_PORT` serves any of these routes: the API mux answers 404 to them.
The in-cluster listener's profile port is `6060`: a deployment that serves the listener's profiles sets `ENVOY_PROFILE_PORT=6060`; the listener's Deployment in `infra/gcp` (`dispatch_kube.go`) sets no profile port.
The profile server checks no credential: before enabling it, a deployment must fence its port to trusted callers, with a NetworkPolicy or an equivalent network rule.

## Write route answers

Each PUT on `/v1/legion/` bounds each of its reads and writes of the `legion_agents` bucket by 2 s (`legionagents.ReadTimeout`), and answers one that did not end `503` with `Retry-After: 1`.
A write that the bound abandoned after it was sent may still land after the `503`.
The caller's retry writes the same record again.

A bucket call of the bus waits through `bus.BoundedOn` (`internal/bus/kv.go`), which stops waiting when the context ends, and ends the call at the drop of the connection it went out on, with `bus.ErrRequestLostWithConnection`.
A call through nats.go's legacy KV handle takes no context, so that wait is all that bounds it; a call sent under the context (`CreateWithin`, `UpdateWithin`, `DeleteWithin`) is also not sent once the context has ended.
A call through a bucket's jetstream handle under a context with no deadline waits the owning bus client's request wait, 10 s (`bus.RequestTimeout`, unless the client set `bus.WithRequestWait`; a connection no client owns waits 10 s too), since the bus opens that handle with it as its default timeout (`wrapKeyValue`); the jetstream package's own default would end such a call at 5 s. In production that is the 10 s every store's legacy handle waits.
Two callers that hold something while they wait have shorter bounds: a broker token's spent-proof create waits up to 3.5 s (`spentProofCreateBound`), and each write under Dispatch's `ci-verify` lease waits up to 4 s (`cistore.RecordWait`), and up to 4 s more where it may have created the head's record, to take in the job attempts that waited for it (`takePendingJobs`).
The CI verify loop starts no new request after its 30-second admission window, which begins after the read-request listing and verify-placement refresh under its lease; each of those batches has one `cistore.RecordWait` bound. An admitted request has a separate 25 s deadline; a write that may have created the head's record can end up to 4 s after it, since that second wait does not end with the request. A request that hits its own deadline backs off; one the pass did not start stays queued without backoff.
Verify passes are at least five seconds apart by their start times; a pass that reaches its admission deadline releases the lease and is due again without another cooldown, and one whose attempts mostly failed leaves the lease free for five seconds after its end.
The `elapsed` field on `ci verify reached its pass deadline` measures work and cleanup, including lease release.
While NATS reconnects, `bus.BoundedOn` normally waits for the bucket's connection within the same context, since with the reconnect buffer off nats.go refuses every send at once then.
A legacy JetStream request begun while reconnecting answers `bus.ErrReconnecting` immediately.
A context that ends while waiting for the connection keeps its own error beneath `bus.ErrReconnecting`.
A request whose reply the drop lost answers `bus.ErrRequestLostWithConnection`, not the refusal of an unsent request.

## Request body limits

Every route that reads a request body reads it to a limit above the largest real request of that
route: a `/v1` route through `http.MaxBytesReader`, and a webhook route through the webhook body
budget's read (`bodybudget.BodyBudget`, below). A body past the limit is answered `413` with an error
that names the limit in bytes and in MiB, whatever the body holds. The route then does nothing
else: it writes to no store and publishes nothing. A `/v1` route refuses a
request whose `Content-Length` is past the limit before it reads the body. A `/v1` body that is not
JSON stops the decode early, so the route reads the rest of it to the limit: a body past the limit
is a `413`, and any other is a `400 invalid json`.
An oversized chunked `/v1` request receives its `413` without completing the upload.
Response wrappers still account for the reply, but the limiter receives the underlying server writer because Go's body-limit connection signal does not follow `Unwrap`.

| Routes | Limit | Largest real request |
| --- | --- | --- |
| Every `/v1` route that reads a body (`apiBodyLimit`) | 4 MiB (4,194,304 bytes) | A send or a publish whose message and payload each come near the NATS max payload, the server's default of 1 MiB, which no deployment changes: about 2 MB. The envelope must fit that payload, and it carries the payload and only a one-line summary of the message. |
| `/webhook/github` (`githubMaxBody`) | 25 MiB (26,214,400 bytes) | GitHub's documented cap, 25 MB. With `ENVOY_GITHUB_BODIES=on`, the listener projects pull requests, reviews and pushes: on the delivery's own envelopes the fields their readers take (Dispatch's merge window and the delivery's identity), and on its `body` copy the whole projection, the fields Dispatch decodes and those ctx-memory reads. It projects issues, issue comments, review comments and sub-issue changes too: each of their own envelopes carries the fields ctx-memory reads and no others, with no `body` copy. A body that lacks a field ctx requires goes as `github_body_omitted`. Each uses `github_body_omitted` if its envelope is within 8 KiB of the NATS limit or the server refuses it as too large. The omission is shared across the delivery's own envelopes: once one goes as the marker, each one after it, and the copy, take the same marker. An attempt whose copy the server refuses even as the marker adds no copy; a copy an earlier attempt stored stays. CI copies have their own size marker and keep the whole delivery when it fits. |
| `/webhook/slack` (`slackMaxBody`) | 1 MiB (1,048,576 bytes) | Slack documents no cap on an event. It cuts a message's text at 40,000 characters, and the text and the blocks that repeat it come to 480,000 bytes at six bytes a character |

A `/v1` route answers `413 {"error":"body too large: the limit is 4194304 bytes (4 MiB)"}`, and
the send and publish routes record it `too_large`. A webhook route answers the same words as text,
`body too large: the limit is <bytes> bytes (<n> MiB)`, and does not check the signature of a body
it did not read whole.

## Webhook bodies

Every webhook route reads its body, checks the sender's signature on the bytes it read, and only
then parses them: an event whose signature does not check is a `401` whatever its body holds,
Slack's `url_verification` handshake included, which Slack signs as it signs every request. The
two routes read against one byte budget the listener holds, `ENVOY_WEBHOOK_BODY_BUDGET` bytes
(64 MiB when unset), which the start logs as `listener webhook body budget: <bytes> bytes (<MiB>
MiB) held at once across every webhook route` (`bodybudget.BodyBudget`). Each pod serves the webhook
routes and holds its own budget. A body is charged as its
bytes arrive, never past its route's cap (GitHub 25 MiB, Slack 1 MiB) or its
declared length, and stays charged until its handler returns, a refusal included, so a sender
that sends only headers holds nothing. One read at a time may take the total past the budget, by
at most its own body. A delivery whose next bytes do not fit waits for room at most its route's
room wait, in all: Slack 1 s, GitHub 5 s. It is then answered `503` with
`Retry-After: 1`, the listener logs `webhook body refused path=<route> ...`, and
`envoy_webhook_body_refused_total{path}` counts it. Slack retries a failed event nearly at once,
then after one minute and after five. GitHub does not redeliver: the redelivery sweep
(`internal/dispatch/redeliver`) asks again only for the GitHub App webhook's failed deliveries, so
a delivery from any other GitHub webhook is lost.

Anonymous senders can keep the budget full. One read that holds the total past the limit stops
every other read from charging a byte, and a stalled GitHub read keeps its charge for 60 s at a
25 MiB cap, so several senders taking turns, at about 32 MiB of body every 60 s (4.5 Mbit/s),
keep every signed delivery at a `503` for as long as they send. The listener has no cheap bound
for that; the bound is a limit per source in front of it, such as a relay that refuses unsigned
requests.

## Webhook and health check bounds

The webhook routes and `/healthz` do their bus work within the request; the last two rows below
are checks that `/healthz` makes with no call of its own: one from a stall the bus already recorded,
and one from how long the copy of the CI bucket has gone without a read that completed.

| Path | Bus work | Bound | A call that did not answer |
| --- | --- | --- | --- |
| `/webhook/github`, a check_suite or check_run | CI record writes (`cistore.Store.Record`, `RecordSuite`) | each record 4 s (`cistore.RecordWait`: the wait for a write it queues behind, the gap of at most 1 s after a write of the same record that won, which leaves the oldest delivery that waits its write budget, and that budget of 2 s), every KV call included, and up to 4 s more where the write may have created the record, to take in the job attempts that waited for it; the request's work stops at least 500 ms before the socket's write deadline, but for that second wait | `503 service unavailable` with code `bus_unanswered`, as a failed record, for the delivery that leads the write; the others that it carried go into the next write while their own 4 s last |
| `/webhook/github`, any other event | publishes | the request and its work deadline, at least 500 ms before the socket's write deadline; each publish also has the bus's own limit (2 s for the CI lane, 5 s for the other publishes) | `503 service unavailable` with the code of the bus's answer, `bus_unanswered` or `maybe_stored` |
| `/webhook/slack` | publishes | 2.5 s from the handler's start (`webhook.SlackAnswerBudget`), inside the 3 s Slack waits | `503 service unavailable` with the code of the bus's answer, `bus_unanswered` or `maybe_stored` |
| `/healthz` | flush, and with the GitHub route a ping of the CI bucket | 3 s from the request's start, shared (`healthzBudget`), inside the answer's own 5 s (`healthzDeadline`) | `503 unhealthy` naming the dependency and `context deadline exceeded`, except that the flush answers `nats unavailable` alone; a check that answered with a failure keeps its answer (`200 degraded` or `503 unhealthy`) |
| `/healthz`, the KV watch rebuild | none: the stall the bus client recorded for its reconnect hooks (`bus.Client.HookStall`) | a minute of hooks due with no run that succeeded (`bus.RepairGrace`) | `200 degraded`, `KV watch rebuild unavailable: <last rewatch error> (no rebuild has succeeded for 1m0s)`, the stall alone when no run has failed behind it. The stall is read last, so every refusal above stands. It is deliberately not a refusal, since GKE's readiness probe reads `/healthz`, so refusing would unroute a pod whose copy still holds what it warmed up with. The state pages through the `<N>-reconnect-hooks-stalled` alarm on the bus's ERROR `envoy nats reconnect hooks have not succeeded` instead. A shorter stall keeps the answer the checks above gave, since the bus runs the failed hooks again within seconds. |
| `/healthz`, the CI copy's reads | none: how long the watcher of the CI bucket has gone without a read of its bucket that completed, since a read that could not read the newest record of its keys, or list the keys the bucket holds, from the stream's leader, or whose consumer did not deliver what the read waited for within the scan idle timeout, or that lost the copy's revision fences and had to list its keys, or how long one read has waited (`kvCache.ReadErr`, `kvwatch.Watcher.ReadErr`). Only those reads count. A read whose scan timed out does not, nor does one that could not read its stream's state when a record it waited for arrived. | the copy's stale bound: 2 minutes, or half the bucket's maximum age when that is shorter | `200 degraded`, `CI KV read unavailable: <watcher> (KV bucket <bucket>): kvwatch: no read of the bucket completed for <age> ...`, with every field of the healthy answer kept, and judged after every check that can answer `503`; deliberately not a refusal, since a read that completes repairs the copy and the watcher reads its bucket again by itself, so a `503` would take a serving listener out of service for a state that repairs itself |

A call through nats.go's legacy KV handle takes no context and waits out the JetStream MaxWait
(10 s), so a CI write's KV calls and `/healthz`'s pings are waited for through a context
(`kvCall`, `bus.Bounded`) that stops waiting when the bound ends; a CI write's create or update
is also sent under that context (`bus.KeyValue.CreateWithin`, `UpdateWithin`), whose sends end
100 ms before its deadline. A CI write given up on may still land after the 503: it is a
compare-and-swap at the revision it read (a create when it read none), so it never overwrites a
write since, and a redelivery of its observations writes nothing. A ping given up on runs on to its
own end and changes nothing a later ping would not.

## Role delivery and exceptions

The role service holds the holder of each role and each message to a role, and `cmd/role-service/README.md` describes it.
What the publish route answers for a topic of a role is in "A publish to a role", above.

Every other `notifications.` topic that the publish route takes is published to the stream and answered `200` once the stream stored it.
The fan-out service then puts a copy into the mailbox of each session whose list names the topic, whether the session runs at the publish or comes back later.
A topic that neither the deployed stream nor this build captures is refused `400` by name (`bus.Client.ReachesNoSession`), once a read of the stream's subjects made for the request agrees, since no retry turns that into a delivery.
`notifications.team.<name>`, the one namespace that an agent names itself, is captured and stored.

A topic that this build stores is never sent over core NATS.
While the deployed stream does not capture it, as a read of its subjects made for the publish confirms, the bus sends nothing and refuses the publish (`bus.ErrSubjectNotDeployed`).
The route then answers the `503` that says that the message was not sent, with `Retry-After: 1`.
That holds during a hub move's quiesce and after an operator's edit of the subjects.
The refusal ends with the first publish whose read finds the stream capturing the topic again.
A read that cannot be made refuses nothing, and the publish goes to JetStream.
The caller may send the message again later: `envoy-client` sends it once more after a uniform random wait of 125–250 ms, and then hands the caller the error.

### Notices that a message to a role ended

A message to a role ends without a reader when nobody confirmed it for 72 hours (`expired`), or when its holder refused it (`recipient_refused`).
The role service then stores one notice for the sender, under the notice id that it chose when it took the message (`internal/roleservice/end.go`).
A session's notice goes on `notifications.envoy.notice.<project>.<session>`, with `_` as the project for a role that every session may see.
A Legion daemon's goes on its stored notices, and Dispatch's on `notifications.envoy.kept.expired.<role>` (both below).

`internal/rolenotice` renders the notice of a session, its dead letter (`rolenotice.DeadLetter`).
It has no store, no clock and no network.
The letter is from source `envoy` and names the message, the role, when Envoy kept and dropped the message, and why (`rolenotice.Notice.Refused`).
Its event id and dedupe key are the ones that the role service chose at the send, and its trace id is `id.Keyed` of the event id, so one notice builds the same bytes every time.

No dead letter gives the id of a session other than its reader, because the session that holds the role can be in a private project that the reader may not see.
It points to `envoy_role_get`, which hides what its caller may not see and names only the present holder.
Where the holder took the message and refused it, the letter says that a session may have received it, and asks the sender to say in a repeat that it may repeat an earlier message.

The builder refuses no field for its length, because a letter that the bus refuses would end a message in silence.
The body is at most 4,096 bytes as `json.Marshal` writes it, plus the sender's escaped bytes past 128.
Each field renders unchanged within its cap, measured on its escaped JSON bytes: 128 bytes for the role and for the source event id, 192 for each id that the role service chose, and 256 for the key in the text.
Past its cap a field renders as its longest rune-whole prefix that leaves room, then `…~sha256:` and the first 32 hexadecimal digits of the SHA-256 of the whole value.
The line that names the message cuts the message's first line at 160 runes.
It names a comment or a message of Dispatch by its id and its reference, and quotes none of it.
It does so only while the post id, counted at each place where the line copies it, and the reference's owner come to at most 160 runes and 960 escaped bytes.
Past that it names the message by its event id alone, since a cut reference would point nowhere.
The sender is never cut, since the readers of a letter take the session from its `topic`.

### Dispatch's messages to a role

`DISPATCH_ROLE_DELIVERY` says how Dispatch sends to a role.
At `service`, which the deployments set, its comments, messages and event copies for a role go to the role service (below).
At `listener`, the default, the outbox forwards its own role-routed events to the holder itself.
It resolves the holder from the role and session buckets (`roles.ResolveHolder`, `internal/roles`), and that resolution writes nothing there.
It sends the envelope, its role topic kept, to the holder's agent subject, or, with `DISPATCH_SESSION_COPY_FORM=on`, to Dispatch's own form for the event's project and that holder (`notifications.dispatch.agent.<project>.<session>`).
A role with no claim, and one whose holder is `gone`, gets its copy on the role's kept lane, and the `gone` holder's claim is left where it is.

When the role service ends a message of Dispatch's unread, it stores an expiry notice on `notifications.envoy.kept.expired.<role>`, which the outbox reads as `bus.KeptCopyExpiry`.
The notice gives the event id, the source event id, the role, the attempt, the dedupe key, the copy's stream sequence, when it was kept and dropped, and why it ended (`final_reason`).
The outbox reads every end alike: it keeps the event again, or ends it when its three tries are used up and says so in a comment.
The notice of a comment or a message has the source event id `dispatch-post:<kind>:<id>`, which names the post and not an outbox event, and it ends the post's attempt (below).

No session's own set (`Session`, `SessionPattern`) can read a notice: those sets hold no stream read, and the publish route refuses the subject.
Dispatch's outbox reads the notices from the stream every
30 seconds, and after every scan (`readKeptExpiries`). Its cursor in `outbox_kept_expiry_cursor` names the stream it counts in by
the stream's identity (`bus.StreamIDMetadataKey`), which the outbox reads at most every 30
seconds: a stream created again numbers its notices below a cursor of the one before it, so the
outbox sets such a cursor back to the new stream's start, with one Error line, and reads its
notices from the first. It passes over a notice whose role is no valid role name or is longer than
2,600 bytes, that was stored on another role's expiry subject, whose event was never routed to that
role, or that does not name that event's copy: the notice's sequence is not below its own; the stream
holds a message there on none of the role's kept lanes, one that no read can decode, or another copy
than Dispatch's copy of that event under the notice's dedupe key; or the stream holds nothing there,
and the sequence is at or past the first message that the server can read, so the stream's retention
did not remove a copy there: the
stream removes kept-lane messages oldest first by their age alone, since it discards new messages at
its byte limit and, under interest retention, the retention durable (`keep-to-max-age-g<stream
generation>`) covers `notifications.envoy.kept.>`, so no acknowledgement removes one mid-stream; and
this assumes it has no per-subject limit, which would remove older messages mid-stream. A
passed-over notice writes no row, so nothing is kept again and no comment is written.
The outbox reads the copy by its sequence alone (`bus.Client.StoredMessageAt`), so it finds a copy
on the default lane and on every keep-time lane. A search by a lane's subject from that sequence
would hold every publish back until it met the lane's next copy. nats-server 2.15.4 gives one answer
for a message it removed and for one it holds and cannot read, and a newer one can answer the second
with 500 and `err_code` 10051. Both answers are a miss, and the stream leader's state judges a miss
between the stream's first and last sequence. With `num_deleted` at 0 the message is there and
unreadable. Above 0, it is absent only if the leader lists its sequence among the removed ones
(`deleted_details`). nats-server lists all of them, however many, so the outbox asks for no list above
100,000. Then it takes a sequence below the first message that the server can read as absent, and
every other miss counts as unreadable. The stream's first message counts as unreadable too. The other
damaged messages at the start of the stream count as absent, though the server still holds them.

nats-server's removal by age passes over a message that it cannot read. That message stays the
stream's first, and every later one that leaves by age counts as removed from inside the stream. So
before the outbox refuses a notice or fails on its copy, it asks for the first message that the server
can read. Where that one lies past the copy, the outbox takes the notice: the copy left, or it is part
of a damaged start of the stream, which never leaves by age and would hold back every notice for good.
Any other unreadable copy fails the pass: its notice, and every later one behind it, waits for a next
pass that can read the copy or finds the first readable message past it. Where another server holds the
copy whole, that is the first pass after that server leads the stream.
It records each other notice in `outbox_role_copy_expiries`, keyed by the event, the role and
the attempt, which is the outbox's own next attempt for that pair (the notice's own attempt is
logged), so a repeated notice reopens the event's delivery to that role once. A notice writes no row
either where an earlier expiry of the event under the same dedupe key is settled `forwarded` or
`skipped`: the role is owed the event no more, and the notice is of a keep that the stream stored while
its answer to the outbox was lost. It then sends the
event to the role again under the next attempt (`bus.KeptAttemptMsgID`, `keepExpiredCopiesAgain`): to the role service at `service`, and to the session that holds the role by then, or to the kept lane, at `listener`.
Nothing else of the event is sent again. It
builds that copy from the event's own row, as the first copy was built, under the dedupe key and
the role topic of the copy that expired, so what the lane still holds of that copy decides nothing.
A comment's copy carries the keys of the comment's mentions as they stand by then, and where a
mention of the role itself was taken meanwhile, nothing is kept and the row is settled `skipped`.
While a send is still coming for a mention of the comment, nothing is kept, no attempt is counted, and
the row is looked at again after `mentionPendingDelay`: without that mention's key, its session would
see the comment twice if it claimed the role later. A first copy that is kept for a role nobody holds
waits in the same way. Neither waits for an attempt that is sent only after this copy, nor for one that
a later release sends (`decideRoleIntentCopy`).
A pass sends its copies in the order in which their notices were recorded. A copy that NATS refuses
goes once more with its payload left out ("Dispatch's stand-in", below), as a first copy does. The bus client
refuses a copy over the size limit before it sends anything, so what goes in its stead goes in its
place, before the next event (`refusedAtOnce`).
When the three-try bound (`maxRoleKeeps`) is used up, the outbox stops and writes one comment that names the event, the role, when the event was first tried, when the outbox stopped, why, and what to do (`rolesend.UndeliveredSend`).
The sender's explanation says that the message was kept for the role until its three tries were used up.
Where any try may have arrived, the comment does not say that the event was not delivered: it says that Dispatch does not know (`rolesend.MayHaveArrived`).
The comment is on the event's issue, on the issue of the document the event is about, or on the project document.
Its author is a system actor, so it wakes no route and reaches no role.
The outbox stops the same way, with fewer keeps, when NATS refused the stand-in of a keep or a forward for good too, and the comment then points to the server's log, which has the refusal.
Where the bound is reached or no other copy carries its delivery on, every expiry of the event still owed a keep is settled, and its one comment is written, so nothing keeps it again.
A copy that cannot be kept again ends nothing while another copy of the event carries its delivery on, that is, while another expiry of it is still owed a keep or was kept, forwarded or skipped after this one was recorded; its row is settled `carried`, and nothing else is written.
An event whose project document is deleted, an event of a project alone and an event whose row is gone have nowhere to take a comment: each ends with one Error line.
Only the publisher hold's holder records a notice or claims an expiry.
Each write that may end an event's copy - a notice's record, and a record of a copy that cannot be
kept again - is one holder transaction (`inHolderTransaction`), and the comment is part of it, so
the end and its comment are stored together or not at all. It reads the hold's row first with
no lock, and locks it for share only as its last statement before the commit, rolling back when
the hold is no longer its own. So a takeover of the hold either lands before that lock and makes
the record roll back, or waits for its commit, and the new holder reads every write it made. The
API's comment writer queues the comment's statements and sends them only as it commits
(`api.Background.Undelivered`), and they can wait there for the issue's row. The lock of the
hold comes after them, so the hold's renewal never waits behind a record that is itself waiting on
an issue's lock. The pass's other writes to `outbox_role_copy_expiries` are single statements that
check the hold themselves.

Dispatch's stand-in: a message past its size bound goes out once more with its payload left out
(`model.StandInFrame`), under the same message id, dedupe key and project, and one WARN line names it.
Each copy that Dispatch addresses to one session or keeps for a role leaves 8 KiB of the max payload
free (`native.OriginHeaderRoomBytes`), so that a later copy of it has room for the subject it was first
published on (`Envoy-Origin-Subject`). The outbox's bus client holds each send to that by the subject it
goes on (`leavesOriginRoom`, `internal/bus/payload_size.go`), as does the copy of a message that Dispatch stores
for one session itself (`bus.Client.PublishSessionCopy`). The listener's send
route holds Dispatch's messages to it, and Dispatch's client answers their 413 with the stand-in, once
(`envoy.Client.Send`, `envoy.Client.PublishToRole`): a caller that gets `envoy.ErrTooLarge` knows that the
stand-in was refused too. An event on an owner's topic is held to the max payload alone, and so is the
forward that hands over a copy the stream holds already (`bus.RequestOptions.LaterCopy`). The stand-in of
a delivery stays one that each host reads: its body stands there empty and marked cut
(`body_truncated`), and the first of its deliveries stays.
The stand-in of a comment on an issue or a document names in `left_out` the comment's own parts that are missing beside its body, its anchor and its suggestion, and the read that answers the comment whole.
A host that reads the body shows the card without `payload_omitted`, and `left_out` stays on it.
The event's actor and the post's author stand in it without their `origin` (session title, host and directory), and with what else they hold.
The frame rules read there the actor's project and the session it acts through, and a host shows on whose behalf it acted.
Each name or list that it keeps whole is held to 32 KiB (`model.StandInWholeFieldBytes`): past that a name is cut, ending in `…`, and a list is left out.
An actor or an author past that size stays, with each of its long texts cut the same way.

An event's copy for a role ends `model.RoleMaxTryAge` after its first try, whichever way Dispatch sends to roles.
That is the stream's duplicate window of 72 hours less `model.RoleSendMargin`, the longest time from a sender's check of the limit to the moment when the stream holds what it sent.
Each sender proves at compile time that its own waits fit in that margin, and the words of a comment still say 72 hours.
The outbox judges that before each send, in the batch and in the keep-again, and ends the copy in its place (`errPastRoleLimit`, `pastRoleLimit`).
A later send could show the event twice, since the stream drops a repeat for its window only.
The event's other destinations go on, and an event of the controller feed has no retry limit.
The role service's own mailbox keeps an unread copy for up to 72 hours from its first store.
Dispatch's retry limit is separate: it prevents another send after the copy's first try is too old, even when Envoy has not answered.
Before its first send, a batch writes in one statement when its try of each role begins (`openRoleTries`), on the role's row of `event_recipients`: as the copy's first try (`first_tried_at`) where it has none, and as its open try (`open_try_at`).
A batch that tries no role writes nothing there.
`recordBatch` closes those tries, and writes the reason of each that ended with no outcome (`roleForward.failedTry`): a publish that failed, a role service that was unavailable, or a holder that could not be read.
A send that the batch never made is no try, such as one that the hold's deadline or a lost connection kept back, and neither is a wait for a silent holder, a mention or a controller, so the event's count of attempts says nothing about it, and the record takes its first try back.
A try that is still open at a later read is one whose process stopped between its send and its record, so it counts as `maybe_stored`.
A batch that lost the publisher hold records nothing of its events, and closes only those of its tries that certainly gave the role nothing (`closeMissedRoleTries`).
A copy that the role service keeps is recorded only under the publisher hold, since a later holder passes over the notice of a kept copy whose event is still open.
Where the hold is gone by then, the event and the copy's try stay open, and the next holder sends the copy again under the same publication id.
A reason of `maybe_stored` stays whatever a later try hears, since a session that has gone may have the copy.
At `listener` only a forward leaves that reason, a kept copy's handover among them: no session reads the outbox's own keep.
The first expiry notice takes the first try and the doubt over into `outbox_role_copy_expiries`, and each keep-again leaves its reason on its own row there.
The statement that claims a row to keep its copy again opens that try (`expiryClaimQuery`), and `recordExpiredCopies` closes it.
The deletion pass keeps each row of a comment for good, and a role's row of any other event for the 72 hours that the role service keeps a copy, and a day more, after the event was published, so that the first notice finds it (`store.DeleteUnlistedRecipients`).
The comment gives the first try, or the first keep where none is recorded before it, and says that the time is not known where an older build may have tried the copy (`first_try_unknown`).
Such a try can have lost its answer, which no column tells, so the comment then says that Dispatch does not know whether the copy arrived.
The commit's recipient writer sets `first_try_unknown` to false.
With recipient recording at commit off, the outbox sets it when it inserts the role's row, from the event as its batch read it: a counted attempt or any reached or refused destination means an older build may have tried.
The event's `owed_keys` is no such sign, since a record writes it for an event that its batch only read too.
It inserts that row at the event's first record for each role that the batch lists, tried or not, since its own wait for a silent holder or behind an earlier event leaves the same traces.
So a role's row says that a batch listed the role, its `first_tried_at` that a try of the copy began, and neither that it arrived.
Nothing changes that value later.

A comment or a message to a role that ends undelivered gets such a comment too, in the transaction
that ends its attempt. Three ends count: the relay's limit with no final answer
(`model.DeliveryIntent.RetryDeadline`), an expiry notice of the copy that was kept for it, and a
refusal of the role service. A refusal of the listener stays on the delivery line alone, except where an
earlier answer of the role service was lost (`rolesend.UnconfirmedCause`): the session that is refused now, or another
one, may have the post, so the comment says that Dispatch does not know. The comment gives the time of the post's first try
(`delivery_intents.first_tried_at`), or says that it was never tried or that the time is not known.
An expiry notice ends each attempt without a reply that holds the envelope of the kept copy, also one that reads `sent`.
There a session that held the role can have the post, and no read was recorded, so the comment says just that (`rolesend.KeptEnd`).
The relay does the same where it records the send only after the notice was read (`keptDeliveryExpired`).
At `DISPATCH_ROLE_DELIVERY=listener` the listener gives no such notice for a post that was sent to a holder, because that send names the role and not the post: the attempt stays `sent`.
Where one of its tries may have arrived (`rolesend.PossiblyDeliveredCauses`), the comment says that
Dispatch does not know, whatever the last answer was.
So the intent of a role's post
that Envoy took still holds the cause of a lost answer, whether a session has the post or Envoy keeps it,
and a first try with no
recorded outcome, which a stopped process leaves, counts as one that may have arrived.
That is asked of every attempt of the post for the role, also one that a Retry took the place of: each text that leaves it open holds `rolesend.PossiblyDeliveredWords` (`readUndeliveredPost`).
No comment is written where the post, its
mention or its document is gone, or where another attempt of it for the role is on its way or
arrived, nor about an event's copy while a later release still sends the role the comment or the
message that the event tells of. An attempt that nobody sends any more (`model.MentionAbandonedSQL`)
is not on its way, which is judged by the limit that the relay itself sends it by. One function of the API writes the comment for the relay and for the outbox
(`QueueUndelivered`), and the words are in `rolesend.UndeliveredSend`.

The comment is stored once for everybody who reads its issue or document, so it tells nothing of
another project. A role whose name holds one is not named, nor is an event about an issue of one. The
reason of any role stands only where it is Dispatch's own sentence (`rolesend.Account.Own`), since a
text of Envoy, of the listener or of a failed try can name the agent that holds the role, or another
role. Without one the comment points to the server's log, whose line for it has the role, the id of the
event or the post, and the whole reason. While somebody who wrote what was sent, or who
asked for an ended attempt of it, may not see a project of the role, no comment is written and the log
alone tells of it (`roleHiddenFromASender`): the comment would tell them whether anybody holds the role.

A Retry of a mention stores a key of its own, so the session can receive it even after an earlier
attempt reached that same session.
Both send paths recheck release ownership in their last database write before sending, then check the delivery's limit again.
That write also asks for an attempt that is still pending, so a post that its author deletes while the try waits for its turn does not go out.
The claim's current first-try time decides the retry window, since an unsent send may have cleared the time that an earlier read found.
For both the listener and the role sender, the send limit is the earlier of the current publisher hold and the post's retry limit, converted from the database clock to the remaining process time.
A send that never leaves clears only the first-try time it wrote, and only while its process still has the publisher hold; it then recomputes that limit.
A process that lost the hold leaves the time, since the next holder may have sent under it.
An untried post that crosses its first day keeps its 72-hour window, except a message meant only for a running session, which ends at 24 hours.
While the publisher hold remains valid, a send stopped by its earlier limit waits only its lane.
The role sender asks for that limit once the send has its place, and again right before the request leaves.
The listener client asks the relay whether that limit has passed after obtaining its identity token before every HTTP try, including a retry after an identity refusal or an `identity_unchecked` wait.
The relay judges the limit on its process clock; the client's own clock governs only its request window and retry waits.
It leaves an already-started request its answer window, since ending it at the send limit would make delivery uncertain.

At `DISPATCH_ROLE_DELIVERY=service`, comments, messages and event copies for a role go to Envoy's role service, and never to the outbox's own forwards and keeps.
Each process knows it by the setting (`RolesAtService` in the API's `Deps`), and the one that relays alone has the sender (`RoleSender`).
A message with a check tied to its resolved session is the exception.
It keeps the listener's send route; after its turn comes, the relay checks that the check still names that session before it records the first try.
The role service chooses the holder, so what Dispatch reads before a send decides nothing there, and the attempt keeps none of it.
An attempt names a session from an answer alone: the holder that the role service names, or else the holder that Dispatch had read.
The second is so after a lost answer, since that session may have the post and may reply to it, and after a refusal that ends the attempt, such as `key_taken`.
So a stop, or a turn of the setting, never leaves a session named that nobody sent to: the listener's way asks a named session and no other.
Until the answer is recorded, the role's present holder replies as the role's holder (`roleReply`), and the statement that records its first reply or report names it on the attempt (`answeredBy`).
A call that records nothing names nobody, since a session that an attempt names may answer it for good.
After a lost answer a session can have a mention that its attempt does not name in the end, since the retry can reach another holder.
The mention's intent keeps that cause in `last_error` however it ends, beside what its attempt says of the end (`lastingError`), unless the role service itself says how the post ended (`ended`).
The cause also stays in the row while a later try is on its way, since a batch can decide another copy of the comment meanwhile (`stampTry`).
A try at the role service puts that service's own cause (`rolesend.UnconfirmedCause`) in the place of one of the listener's, and a try that sent nothing puts the listener's back.
Where no earlier answer was lost, a try that is on its way has no cause in its row, and neither has one that Dispatch stopped before its record: `loadEventIntents` tells them apart, since it reads the row before the batch's own tries.
A tried row without a cause means that a send may have begun and that nothing was recorded after it, and nothing else (`rolesend.EarlierCause`).
So a try that sends nothing, since nobody holds the role or its holder lacks the mode, writes its cause together with its time (`stampTry`).
After a lost answer another copy of that comment goes under the mention's key to a session that can have the mention, which then drops the copy, and under its own key to every other session (`decideRoleIntentCopy`, `decidePostIntentCopy`, `decideUndecidedCopy`, `mayHaveReached`).
A session can have it where the attempt names it, or where it held the role at the send.
`delivery_intents.holder_at_send` says who that was, by Dispatch's own read right before the send: a session, the empty text where the read found nobody, or null where it had no answer or an older build sent.
`delivery_intents.holder_epoch_at_send` is the epoch of that session's claim, or null where the read told none.
A try whose answer was lost keeps both values through the later ones (`stampTry`).
The two columns decide copies alone: they give nobody the right to reply, and no delivery line shows them.
Where `holder_at_send` is null, any session can have the mention.
A copy takes the mention's key only once nothing of that mention can still come (`mayStillCome`), since a session that got such a copy first would drop the mention when it comes, and have the text alone.
So while the next try is pending and goes out before the copy, the copy for each session that can have the mention waits.
Where that try goes out only after the copy, because a later attempt stands in its place, the copy goes under its own key, since a wait would hold both back.
Where the role service keeps the mention, for the role's next holder, the copy goes under its own key too, and a session that has the mention after all sees the comment twice.
That holds for a mention of the copy's own event alone, since an edit's copy has another text.
At `service` the copy for the session that holds the role waits while an attempt of the role is pending, whomever that attempt names, since the role service takes the next try to that session (`copyWaitsForIntentAttempt`).
While the role service keeps a mention, the session that held the role at the send gets no copy of its own while it still holds the role under the same epoch and takes the mention's mode, since the mention comes to it (`keptMentionComesTo`).
A session that took the role later gets its copy, and may see the comment twice: the holder before it can have read the kept mention, which nothing tells Dispatch.
So does a session that gave the role up and has it again, and one whose epoch Dispatch did not learn.
While a Retry is on its way, no copy goes to any session, since the session that it reaches can give the role up before the attempt names it (`retryUnderWay`).
The copy for the issue's role still goes, under its own key: that session may never be back, and kept mail has an order within one role alone.
`internal/dispatch/rolesend` holds the rules that both sides follow.
Each try of one attempt has the
same key, so the stream drops a repeat: `publish.<dedupe id>` for a post, by the id that the attempt's
intent holds, and the event's own dedupe key for an event's copy. A copy that is kept again has a
publication id of its own (`bus.KeptAttemptMsgID`).
An event's copy uses the publisher hold's deadline.
The answer decides:

| Answer | What Dispatch does |
| --- | --- |
| `delivered`, `stored` | The send is settled. |
| `refused` | The send ends with a comment. `forbidden_caller` and `topic_not_in_project` are faults of the deployment, so they end nothing, and the send is tried again. A first `too_large` ends nothing either: the message goes once more in its small form (below). |
| `ended` | An earlier try was stored and has ended since. The send ends with a comment, and nothing of it is sent again. |
| `unavailable` | The send is tried again: a post on the relay's back-off, and an event's copy on the outbox's, counted under `role_service`, each until its limit. |
| A post's send limit passes before its request starts | Nothing is sent. The post's window is decided again, counted under `send_window`, with the INFO line `dispatch outbox: event waits for its post's send window`, not as a wait for the role service. |

An event's role-recipient row records when its first try began, the reason of the last one that ended nothing, and a try that is still open.
Once `last_try_reason` is `maybe_stored`, no later try clears it, so a comment after a lost answer says that Dispatch does not know whether the copy arrived.
Expiry records keep the first try after recipient retention ends, and every end except an `ended` answer reads any row's doubt, that of an open try included.
An `ended` answer keeps Envoy's own account of how the copy ended.

Envoy keeps a copy for a silent holder too, so only a holder that could not be read holds an event back.
The role sender measures each send before it leaves, with 8 KiB free for the origin header (`RoleSender.encode`), and answers `too_large` for one that does not fit, as the role service does for one that is too large for it.
No message of that send was stored.
The role service keeps its own `too_large` under the message's id for a role that it serves itself, and answers a repeat under that id with it.
So a post or an event's copy goes once more with its payload left out, under the same id, and only the answer to that copy counts.
An event of the controller feed goes to a running session alone (`connected_only`): while none holds the role it waits, with no attempt counted.

At `DISPATCH_SESSION_DELIVERY=envoy`, `dispatchenvoy.Direct` stands where the listener's `Client` stands at `listener`, and no other code of Dispatch asks for the setting but the outbox's question about a private copy.
`Direct` sends a message to a session in two steps: it asks the endpoint `sends_resolve`, which judges the message and acts on nothing, and then stores the message itself.
It stores the envelope that the listener's route would build, under the same publication id, so a message that is tried at each value has one copy for its session (`envoybus.SessionSendMsgID`).
A message that the endpoint refuses as a request goes once more with its payload left out, and the refusal of that copy ends it: the endpoint gives a message that is too large no code of its own.
A send for a role goes to the role service, or at `DISPATCH_ROLE_DELIVERY=listener` to the listener's route, which answers it with 503.

The stream gives a session whatever lies on its subject, so an item of a private project is judged before it is stored.
A direct message names its project to `sends_resolve`, which answers `outside_projects` for a session without it.
The outbox's own copies to a claimant, an author and a follower need no wake, so the outbox asks about them alone, and only where the event's project is private when the batch reads it (`PrivateCopyRefusal`).
It asks on a goroutine of its own for each copy, so a slow answer holds back that copy's chain and no other.
A session that may not have the copy, or that Envoy does not know, stands in `refused_destinations`; an ask without an answer fails the copy, and the event is tried again.
A private message to a session that Envoy does not know is the exception: it is queued on the stream.

A build before the comment noted such an event in `outbox_role_undelivered_notes` for one message per
role, issue and hour. Nothing writes that table now. The outbox still posts the notes that such a
build left once their hour has ended (`postUndeliveredNotes`), through the issue message route's own
writer (`api.Background.PostSystemMessage`), under an id derived from the issue, the role, the
moment the hour began and the events it names, so a post made again writes no second message.

At `listener` an `unresponsive` holder's event stays pending and is retried, as a read that failed is, until that
session answers or its record passes the gone horizon: a copy kept for it would spend one of
those three keeps on a session that is still alive.
Within either storage form, that forward is stored only: one copy on the holder's subject under the logical id `bus.ForwardMsgID` makes from the forward's dedupe key and the holder's agent subject, whichever of the two subjects the copy is stored on.
The bus derives its physical `Nats-Msg-Id` at the header boundary.
It is counted reached on the stream's acknowledgement of the copy and on nothing else, with no receipt from any holder, since the holder reads the copy from its own mailbox.
A forward the stream did not acknowledge stays pending in the outbox and is retried.

### Message ids

The readable names above are logical publication ids, not necessarily the stored `Nats-Msg-Id`.
At the physical header boundary, each bus client with `ENVOY_MESSAGE_ID_KEY_FILE` uses the deployment's shared key and Go's established HMAC-SHA256 implementation over JSON `[kind,logical]`.
The actual subject is not another input, so aliases that share a logical publication id share a storage id.
The physical id has its own Go type, separate from logical ids and protocol values.
The stored id has a fixed version prefix and lowercase digest, with no clear suffix.
Without the setting, the client writes the existing clear form.
Retries on one connection and after reconnect keep the already constructed header bytes; a later publication derives its own storage id from its own logical inputs.
`StoredMessage.MsgID` remains the actual stored header, with validated logical metadata exposed separately.
Envelope `event_id`, `source_event_id` and `dedupe_key`, mention keys, receipt coordinates and the role service's `publication_id` remain clear protocol values.

The stream compares message ids over all its subjects, so the message that a duplicate names can be one that no holder of the role gets, and the outbox does not take such a message for its own copy.
A copy that left the stream, or that has less than `bus.KeptCopyMargin` of its keep left, is no copy of its own either: the notice of that copy's end could come before the event's record, and the outbox passes over a notice of an event with no record.
The margin covers every send of a chain as long as a batch, each answered at the end of its wait, and then the record, and the outbox's package does not compile with a shorter one.
`bus.ReadKeptCopy` judges the copy's frame, its place on one of the role's kept lanes and its coordinates.

General stored sends, async windows and accepted-mail delivery check actual complete headers and body against `max_payload`, and headers against JetStream's 65,535-byte header-block bound.
An async window or a fast batch also leaves 8 KiB free (`native.OriginHeaderRoomBytes`) in a first copy on a session's subject or a role's kept lane, for the headers of a later copy (`windowSendTooLarge`).
Predictable repair, backfill and lane-control ids use the normal storage codec.
Independent random lane ids, independently keyed CI copies and nonce-backed publication protocols retain their own forms.
Within either storage form, the stream stores one copy of a message per recipient however often it is forwarded, and two messages under one key as two.

### Stored notices to a project's daemon

A stored notice tells a project's Legion daemon that a message that it sent to a role ended unread.
The role service alone writes it, on `notifications.envoy.kept.daemon.<PROJECT>.<role>`, with the notice's own id in the stored message's `Nats-Msg-Id` header (`internal/roleservice/message.go`).
Its body is `listenerwire.RoleLaneException`, one declaration that the writer and the reader share, so a tag that drifts on one side cannot decode as a zero value on the other.
It names the original message: its topic, event id, summary, payload, dedupe key, source and source session, with the payload whole.
Its reason is `expired` or `recipient_refused`, and the reader takes it as an open string.

The family lies under the stream's reserved kept prefix (`bus.KeptTopicPrefix`), so the publish route refuses a topic under it, and `bus.ParseKeptRoleSubject` names no role copy in it.
`contracts.SubjectProject`, in Go and in `packages/contracts/src/subject-project.ts`, takes the project from the token after `daemon.` alone, never from the role, and a subject without both tokens names no project.
The daemon of project `<P>` reads its own notices through a durable consumer that it creates on the stream itself, `legion-go-<P>-kept`, filtered on `notifications.envoy.kept.daemon.<P>.>`.
It applies each id once (`KeptNotice`, `packages/daemon/internal/intake`, and `packages/daemon/internal/daemon/stored_notices.go`).

### Wake subjects

A wake tells Legion's daemons that mail waits for a role or a session that does not run.
Two services write wakes, and no other login may (`natsgrant/families.go`):

- The role service stores the wake of a role that has mail and no running holder (`rolelease.NudgeFor`, `internal/roleservice/nudge.go`).
  Its logical id is `legion.wake.role.` and a digest under the service's own key, which changes with the hour, with the first message that waits and with the time at which the agent was last seen.
  So a wake that led to nothing is repeated each hour, and an agent that woke and crashed is woken again.
- The fan-out service stores the wake of a mailbox with unread mail whose session runs nowhere, one for each mailbox and absence (`internal/fanout/notice/README.md`).
  Its logical id is `legion.wake.fanout.<session>.<id>.<subject>`.

A wake for a public project goes first on the shared subject `notifications.legion.wake` (`bus.LegionWakeTopic`), and then on the project's own, `notifications.legion.<project token>.wake`.
The role service's second copy has the logical id `<id>:<subject>`, since the stream would drop it as a repeat of the first under one id.
A wake for a private project goes on `private.<KEY>.notifications.legion.wake` alone (`bus.PrivateLegionWakeSubjects`), and a wake for no project on the shared subject alone.

Each Legion daemon reads the shared subject, its project's public subject and its project's private one, each through a durable of its own.
It applies a wake once by its event id, whichever of them it reads the wake on.
No session may follow a wake subject (`native.FollowRefusal`).
The publish route refuses every wake subject to its callers (`bus.IsLegionWakeSubject`, "Listener API" above).
