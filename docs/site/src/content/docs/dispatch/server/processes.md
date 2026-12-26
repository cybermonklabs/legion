---
title: Running more than one process
---
## Running more than one process

More than one `envoy-dispatch` process can serve one Postgres and one NATS, so a release can roll instead of taking Dispatch away from everyone while it deploys.
A rolling update is supported, under two preconditions; the server checks the first itself.

**Every process is given the same `DISPATCH_SIGNING_KEY`.**
A session cookie, or the sign-in's state cookie, minted by one process is presented to whichever process the next request reaches.
Each refresh token Dispatch stores is [sealed under a key derived from the signing key that was current when it was sealed](/legion/dispatch/server/identity/), and any process whose `DISPATCH_SIGNING_KEY` still holds that key opens it.

**Every release keeps the build before it working** (see [Two builds at once](#two-builds-at-once)):
a rolling update runs the old build and the new build against one database and one NATS at once, and the page and the `dispatch` command of either build reach either process.
A release is an exception to it only where this document says so, and each exception is named here or in the section that owns it.
A deployment crosses each of these with no server of the earlier release running:
the migrations the [Dispatch store's rolling-release rules](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/README.md) mark as deployed with no server of the earlier release running, which a deployment still on a release before them crosses with Dispatch stopped.
An exception still to come rather than past is named under Stored documents in [Two builds at once](#two-builds-at-once): an upgrade of ygo that changes its update encoding, which no build can roll through because the build that cannot read the new encoding is already serving when it arrives.

**A build keeps the earlier build's requests answerable while both serve** (see [Two builds at once](#two-builds-at-once) for each surface).
A route either build serves answers a body either build sends: a member one build does not declare is ignored rather than refused, so a request still does what it asks for, and a member whose loss would change what a request does ships as a route of its own instead, but for the exceptions that [Two builds at once](#two-builds-at-once), Request bodies, names.
A route is added freely and removed only in the release after the one that stops calling it, and a page or command that reaches a build without a route it wants is answered `404 NOT_FOUND`, or `404 NO_ROUTE` under `/api/v2`, with `no route for <METHOD> <path>` (`writeNoRoute`, `internal/dispatch/routes/router.go`), which the page retries on either code and the `dispatch` command on `404 NOT_FOUND` alone, so that the next attempt can reach the other build.
So the two surfaces a client crosses a roll on, the body it sends and the route it sends it to, are the earlier build's as much as this one's for the length of the roll.

A rollback to a build whose keyed layer passes a caller it cannot resolve on to the handler, rather than answering that caller itself, risks a double write for every `dispatch` client that sends a failed write again with no `/healthz` read (`packages/envoy-client/README.md`), for as long as that build serves:
that build can run a keyed write with no key, so a write whose answer was lost, sent again under its key, can land twice.
Do not roll Dispatch back past `91be99d7ce57` (the first build with `/api/v2`, cybermonklabs/legion#4274, and the deployment's rollback floor): it includes `b1c42d1d7d`, whose keyed layer answers an unresolved caller itself (cybermonklabs/legion#4350), `dca0357eb`, the first build with the owner lock protocol, and `c9af8be14`, which takes the dependency lock on priority writes; builds from `dca0357eb` to before `c9af8be14` pass the protocol check but take no such dependency lock, so only the floor keeps them out; fix forward instead.

**A rollout that adds a project to `DISPATCH_PARENT_STATUS_RULE_PROJECTS` leaves a window until the last process of the previous configuration stops.**
An older build, or any build that does not list the project, can still accept writes that break the rule there after the new process repairs its trees.
The next start repairs them, and with `DISPATCH_MIGRATE_STEP=on` so do the next `envoy-dispatch migrate` run and each new server once it is ready ([The parent status repair](#parent-status-repair)).

A model or thinking switch is the live view's one-line `/model <value>` or `/effort <value>` message.
It must be a person's own Send or Aside, not one an agent wrote for them, on no issue and no broadcast's copy.
Dispatch sends that shape with `connected_only`, whatever the request says (`internal/dispatch/api/message_delivery.go`).
A stopped session refuses it and its attempt records `the session is stopped`:
stored for a stopped session, the line would change that session's model at an unknown later time.

What the two processes share, and what each keeps to itself:

- Each event reaches each receiver once, delivered at least once.
  A holder that dies between NATS's acknowledgement and the write that records it leaves the batch to be sent again by the next holder:
  JetStream drops the repeat by its MsgId inside its 72-hour duplicate window, and a role's holder, to which the outbox forwards a role-routed event itself, drops a repeat forward by its dedupe key.
  Dispatch publishes nothing on `notifications.role.*`.
  A session can claim a role after the outbox resolved the role and before the outbox's keep of an event's copy lands on the role's kept lane.
  That claim's drain can read the lane before the copy is on it, and a claim made at an edge listener starts no drain, so no listener walks the lane again until a shared listener's sweep, while the owner's next event goes to the new holder at once.
  So once the stream acknowledges a keep, the outbox resolves the role again, and where a live session other than the event's actor holds it and the copy is the next one a drain of the lane would hand over, the outbox forwards the copy to that holder itself, under the message id that the listener's drain gives such a forward.
  The stream's duplicate window and the holder's dedupe key collapse that forward and a drain's forward of the same copy into one.
  A handover whose read or forward fails is followed by a probe of the outbox's NATS connection, because a connection that has gone silent fails a read only at the read's bound and raises no connection event.

- Times that one process writes and another compares come from the database's clock, never a host's:
  an issue's `claimed_at`, an ask's answer time (the answer route's and a carried approval's, the `created_at` of the `ask.answered` event beside it) and the moment the "snoozed_until must be in the future" check compares a snooze with (`snoozeAskIn`).
  The delivery claims' lease, the route roster's age and the GitHub rate limits are read on that clock too.

- GitHub's rate limits hold every process.
  GitHub budgets the App and each installation, not a process, and may ban an integration that keeps sending requests while limited.
  GitHub budgets each installation's GraphQL points apart from its REST calls and from every other installation's points, so a GraphQL query's primary limit is held under `graphql:installation:<id>`, the installation whose token met it, and holds that installation's queries alone.
  A GraphQL secondary limit is held under `installation:<id>`, as GitHub shares it with that installation's REST calls.
  Installation tokens stay in each process:
  GitHub budgets the installation, not the token, and storing tokens would put live credentials in Postgres and its backups.
  A repository's installation is remembered for ten minutes, so every process finds an App moved to another installation within that.

- <a id="github-proxy-memory"></a>Each process keeps the GitHub proxy's memory to itself, so two processes can answer one read differently for a while.
  [`responseCache.fetchResponse`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/githubapi/cache.go) decides which kept answer that process can serve.

- The keyword fill (`textversions.Run`) is a held duty: one process holds `search-text-versions-fill` for as long as it serves, and every other process stands by for it.
  Before each batch, the fill pauses while the answer reads that its own process serves are slow (`sessionanswers.Pause`), so the fill must stay on that process rather than move between processes from pass to pass, as a lease taken for each pass would let it.

- <a id="parent-status-repair"></a>A read or reopen that fails in the parent status repair ends the migrate run or the step-off boot with exit 1 and writes no new receipt: a failed migrate run stops the rollout (on Kubernetes, the migrate Job's failure stops the Deployment's update), and a failed step-off boot keeps that process from serving.
  Fix the failure and run it again.
  To restore serving with the rule disabled for the affected project, remove its key from `DISPATCH_PARENT_STATUS_RULE_PROJECTS` and run it again.
  If the open descendant of an issue that the repair could not reopen should be closed, or no longer belongs below that issue, close it or change its parent before retrying the repair.

- A sign-in started on one process completes on the other:
  its state travels in the browser's [signed `dispatch_oauth_state` cookie](/legion/dispatch/server/identity/), not in a process, given the same `DISPATCH_SERVER_URL` and `DISPATCH_SERVED_ORIGINS` on every process.

- A build's row in `server_build_announcements` is the record a reader holds a build to, since a bus message can expire: a build whose row lists no `emits`, one of an earlier release or a later build without the events such as a revert, publishes neither event, and one whose row lists no `emits_fields` adds no field, so a reader that copies step and plan records reads from the table which announced builds publish the events, and with which fields, and opens and closes each window at the build's `announced_at`.
  No step or plan record names the build that wrote it.
  A build is announced only when every process the registry counts as live at that read reports it (`processes.Live`, `startup.servedByEvery`).
  A process whose heartbeat ages out can still be serving.
  During a roll, a build without the events can write before its announcement, or have no announcement if the registry never reaches agreement on it.

- If NATS confirms `ENVOY_NOTIFICATIONS` is missing, Dispatch logs the stream's name and exits `1` before binding a port.
  Provision the stream before starting Dispatch, normally by starting a shared listener on that bus.

**Two processes share a live document session through Postgres.**
Durable convergence does not depend on it:
every admitted edit is appended under the document's advisory lock, Yjs updates commute, and the stored history is the union of them, so no admitted edit is lost whichever process took it.
Each append is subject to the refusals described by `gateAppend` in the [append gate](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/docs/append_gate.go).
Each process holds its own room for a document.
Postgres is the only channel between the rooms (`docs/room_sync.go`), so the message bus can be down and the rooms still sync.

A document socket may hold at most four awareness clients at once (`maxAwarenessClientsPerSocket`).
A tab sends its own client first, and then echoes the room's other readers back on the same socket, so the other three places hold echoes:
`@hocuspocus/provider` 2.15.3 sends every client that an awareness change touched, and applying the room's other readers makes such a change.
The clients a frame names past the four are taken out of it before ygo applies it (`awareness_limit.go`), and a dropped echo tells the room nothing it does not hold already.
So a tab claiming thousands of client ids neither fills a room's memory, nor shows the room's other readers thousands of cursors, nor becomes thousands of notifications.

**Each process holds its own database connections.**
The [operating limits](https://cybermonklabs.github.io/legion/dispatch/reference/limits/) give the pool sizes and maximum connections per process.

Before scaling or rolling, size `max_connections` for every process that can hold connections at the same time.
Include surge pods, terminating pods, PostgreSQL's reserved slots and other database clients.
The [deployment component](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/infra/README.md#gcpdispatch) defines the rollout and shutdown controls.
Increase database capacity before starting processes whose combined connection demand would exceed it.

**A connection is closed after its next response once it is 60 seconds old** (`maxConnAge`, `cmd/dispatch/conn_age.go`):
the server stamps each connection's accept time and answers the first request it reads at that age or later with `Connection: close`, whatever the request's headers, and only a request whose handler hijacks the connection before it writes, as a websocket upgrade does, keeps its connection (`TestMaxConnAgeClosesAnAgedConnectionAfterARejectedUpgrade`).
kube-proxy and the front door spread load per connection, not per request, so while callers reuse their keep-alive connections a process that has just rolled in gets little traffic;
a closed connection makes the client open a new one, which kube-proxy spreads across every ready process.
Shutdown needs none of this: once `Server.Shutdown` begins, Go's server already writes every response with `Connection: close` and closes the connection after it.
One race remains: a client can write a request onto an idle pooled connection at the instant the server closes it.
Clients retry an idempotent request on a new connection, but a proxied `POST` can come back as a `502`.

**The server keeps an idle client connection open for 650 seconds** (`idleTimeout`, `cmd/dispatch/startup_http.go`, which `newHTTPServer` in `cmd/dispatch/conn_age.go` sets as the server's `IdleTimeout`).
An internal Application Load Balancer keeps an idle connection to a backend for 600 seconds, a value Google fixes, and Google asks for a backend idle timeout above it ("Backend HTTP keepalive timeout" on Google's internal Application Load Balancer page).
A server that closes an idle connection first can close it at the instant the balancer sends a request on it, and that request fails with a `502`.
`TestTheServerKeepsAnIdleConnectionOpenPastTheLoadBalancersBackendKeepalive` fails when the timeout is 600 seconds or less.
`maxConnAge` does not change: it closes a connection that is 60 seconds old after its next response, and it never closes an idle one.

**A stopping process has 30 seconds from its SIGTERM** (`stopGrace`, `cmd/dispatch/shutdown.go`).
It closes its listener when the signal arrives, so it accepts no new connection after the signal, and it then answers the requests in flight and stops.
Under `envoy-infra`'s `gcp:Dispatch` the app pod also waits before the signal, and two inputs set that drain:

- `preStopSeconds`, 5 by default and at least 1, is the sleep of the `envoy-dispatch` container's `preStop` hook.
  The kubelet sends the signal only once the hook returns, so the process still answers while the pod's removal from its Service's endpoints reaches every node's proxy, the front door and any load balancer that sends to it.

- `terminationGracePeriodSeconds`, 35 by default, is the pod's grace period.
  The kubelet spends the wait and then the process's 30 seconds inside it, so the component refuses one under `preStopSeconds` plus 30, set or defaulted, naming `terminationGracePeriodSeconds`.

A load balancer that takes longer than 5 seconds to stop sending requests to a stopping pod needs a longer wait, and a grace period raised with it (`packages/envoy/infra/docs/gcp-dispatch-inputs.md`).

### Two builds at once

A release rolls: while build N serves, build N+1 starts beside it on the same Postgres and NATS, and a page or a `dispatch` command of either build can reach a process of either build.
So for each surface the two builds share, this is what build N+1 may change while build N serves:

- **Request bodies.**
  A new member is additive and ignorable.
  For a body that passes body-wide validation, a route that decodes it with `decodeJSON` (`api/server.go`), and the JSON upload, which decodes its own (`jsonArtifactUpload`), take the top-level members they declare, ignore other top-level members and log undeclared top-level names at debug with the route.
  A nested value decoded separately can still refuse unknown members.
  The standard `readJSONBody` path rejects a U+0000 in an extra member's name or string value.
  Routes that use `readJSONBodyAllowingNUL` are exceptions: they leave declared fields to route-specific checks and can ignore U+0000 in undeclared members.
  So a member whose loss changes what a request does (a precondition, a guard, a member that makes the request do something else) ships as a new route unless one of the exceptions below applies:
  build N would otherwise ignore it and do the request without it.
  A task attestation naming a pull request uses `PUT /issues/{key}/pull-request-attestations/{generation}/{task}/{attester}/{place}/{owner}/{repo}/{number}` on either API version, so a build without that route refuses it instead of storing it under no pull request.
  Once a writer uses the named route, do not roll Dispatch back to a build without it: that build cannot read named evidence or keep the runs that revoke earlier passes.

- An existing route may take such a member when the caller requests no other change and a server that ignores the member changes nothing.
  The caller must require an explicit acknowledgement of that member before reporting success, even when the requested change is a no-op.
  The blocker commands (`dispatch issue blocker add` and `dispatch issue blocker remove`) use this exception: their issue PATCH sends `needs_add` or `needs_remove` without other issue changes, and they require `needs_change` in the answer.
  Block IDs (`block_id`, `task_block_id`, `attester_block_id`) rest on deploying Dispatch before the daemon and gate the check (`docs/rollbacks/20261222161400_attestation_block_identity.md`): an older Dispatch keeps verdicts under the slug; a newer one fills only plan-task IDs and hides verdicts whose IDs differ from the plan's.
  A member a route stops taking stays declared and is refused by name, so a page or command that still sends it is told rather than silently served without it:
  `primary` on the JSON upload, `idempotency_key` on a broadcast, whose key is the `Idempotency-Key` header.
  Two routes, `POST /asks/{id}/rewrites` and `POST /asks/{id}/instructed-rewrites`, refuse every member they do not declare, by name, rather than ignore it, because a person's Rewrite that dropped what the body said would be applied with nothing to say so (`api/ask_rewrite_request.go`).
  So a member either route takes later ships as a new route, whatever its loss would change.

- **Routes.**
  A route is added freely.
  Build N answers a route that only build N+1 serves with the JSON `404 NOT_FOUND` `no route for <METHOD> <path>`, or `404 NO_ROUTE` with the same message under `/api/v2` (`writeNoRoute`).
  The page (`web/src/api/client.ts`), on either code, and the `dispatch` command (`packages/envoy-client/src/dispatch-http.ts`), on `404 NOT_FOUND` alone (`isNoRoute` in each), send that request again, with the same body, after 1, 2 and 4 seconds, each wait jittered by a quarter:
  no handler ran, and the next attempt can reach the other build.
  After the last attempt, the shared retry path reports that the action is not offered yet because a release is in progress.
  Some `dispatch` commands replace that message with an operation-specific refusal explaining that the server lacks the route.
  A route is removed only in the release after the one that stops calling it, so no page or command still serving calls a route that is gone.

- **Query values and opaque tokens** (a cursor, a `kind`, an enum value in a query): reader-first.
  The release that reads a new value or token shape ships before the release that sends or mints it.
  A reader that meets a value it does not know answers without it where it can:
  `GET /api/v1/references?kind=` answers no edges of a kind this build does not emit and lists that kind in `unknown_kinds`.

- **Socket frames.**
  A new member is additive: the live socket (`GET /ws/live`) ignores a member a frame does not declare (`decodeSocketClientFrame`).
  A new frame type or view kind degrades on build N, which answers it `INVALID_FRAME`:
  the page then closes the socket and reconnects with the backoff of a lost socket (`packages/dispatch/web/src/api/live-socket.ts`), until it reaches a process that serves the frame.
  A subscribe frame's `resume` is the exception to the ignoring:
  it is the point the view restarts from, so a member the view's resume does not take is refused by name (`decodeLiveResume`) rather than dropped, which would restart the view somewhere else.

- **Response members.**
  A new member is optional to every reader: a page or command of build N+1 works when build N answers without it.
  A member is removed only once no page or command still serving reads it.
  Keyed array and bodiless answers retain their unnegotiated status, headers and exact body bytes in `request_keys`, so an older server that replays those columns verbatim still answers a bare array or an empty `204`.
  Recipient negotiation belongs to the server answering the request, not to the key's identity ([Keyed writes](/legion/dispatch/server/keyed-writes/)).

- **Stored documents.**

  - Reader-first, by the schema manifest (`internal/dispatch/pmdoc/schema/blocks.json`).
    Every node, mark, typed block, attribute and enum value carries `since`, the schema version from which a build reads it, and `creatable_since`, the version from which a build creates it;
    both are 1 where the manifest names neither.
    A server-side write (an agent's edit, a settlement, an import) is bound by this build's manifest alone, so one can still add a new element during a roll; a build of this manifest at an earlier version then answers `409 DOC_NEWER_CONTENT` for that document.
    Every write path refuses an element this build reads but may not create yet (`pmdoc`, `refuseUncreatable`), unless the document already holds it, and the editor offers only the elements it may create.

  - Versions 20 to 22 preserve a task's `pull_request` and `attests` on an edit and refuse to introduce them; creation of `pull_request` is staged for version 23, and of `attests` for version 24, provisionally, until the daemon release that reads it.

  - Version 22 keeps a task's `workspace` that a document holds on every edit, and refuses a write that introduces it into a document that holds none; creation is staged for version 24, provisionally: it moves to the writer raise that lands with the daemon release that places a task by it.
    No build creates it before every Legion daemon that reads plans from this Dispatch places a task by it: an older daemon reads no `workspace`, so it would put a task that asks for a working copy or a pod of its own in the copy it chooses itself.

  - The roll from 19 to 20 leaves the creation version at 18.
    Both builds can edit existing documents that do not carry `pull_request` or `attests`.
    The three staged at 24 (`attests`, `workspace` and an issue-tree need) are provisional: each moves to the writer raise that lands with the daemon release that reads it, and a later unrelated raise moves each still-staged element's creation to its own version plus one.
    The way back is the down file of migration `20261222142100`, which leaves the schema a reader reads as `20261222135742` left it, appending tuples and deleting no node or tuple, run with a delete of version `20261222142100` from `schema_migrations` in one transaction.
    A rollback of the image alone also serves: a build of 19, 20 or 21 installs the store's schema at its own version, without what it does not read, reads and writes every document that holds none of that, and answers `409 DOC_NEWER_CONTENT` for a document that holds it; no build before 23 creates `pull_request`, and none before 24 creates `attests`, `workspace` or an issue-tree need, outside a test process, so no document a deployment serves holds one before then.
    The roll from 21 to 22 makes no page read-only: a process of 22 registers 22/18, since it creates no element that 21 does not, and a process of 21 registers 21/18.

  - An element stays readable while stored documents may hold it: no release removes a readable element from the manifest.
    A build that still meets an element it does not know answers `409 DOC_NEWER_CONTENT` for that document, and its document socket closes with `4425` (`contracts.DocumentNewerContentCloseCode`; `DocNewerContent` in the [API error codes](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/api/apicode/codes.go)).
    No route repairs, replaces or rebuilds such a document, since each of those would delete the element;
    settlement writes no version of it and leaves an approval to carry over to a build that reads it; and the excerpt reconciliation leaves its mentions owed.

- **Stored documents: renderings.**
  A renderer change (the markdown a tree renders as) and a reference-grammar change (what a body's references parse as) are reader-first too:
  a build whose renderer writes an unchanged document differently writes no new version of it, and a rewrite of a body keeps the reference edges to node kinds this build does not know.

- The document socket's bound on the highest creation version among the live processes makes a page of a newer build read-only after a rollback: no live process creates what that page creates.
  The revoke of a socket that the live processes no longer admit ends it by cancelling its context with a cause whose `CloseCode` names `4412` and `DOC_ADMISSION_REVOKED`; ygo reads that code off the cause and sends it as the close frame before it closes the connection.
  A socket whose stored tree is outside the Proof schema closes with `4409` before any sync, because the browser editor would normalize such a tree and write the normalized tree back.
  After a `4425` close (above), the dashboard's Hocuspocus provider reconnects with its backoff, so a later connection can reach a build that reads the element.

- **Stored documents: the test of a revoked slow page.**
  The test (`TestARevokedSlowPageEndsOnACodeItReconnectsOnAndSyncsWhole`) reads the bytes that the server wrote to the socket, not the page's reads of them.
  After the closing handshake runs out, the server's kernel goes on sending what it had queued, into the receive window that the page's small receive buffer fixed when it connected, a few kilobytes for each zero-window probe.
  So the time that the page takes to read to the end measures the host's TCP pacing, not the revoke.
  TCP delivers the server's bytes in order and then its FIN, so the bytes that the server wrote are the bytes that the page reads.

- **Stored documents: ygo's encoding.**
  A change of ygo's own update encoding is the one stored-document change no build can answer and no test here proves: a build that meets history written with an encoding it does not know cannot decode it, and the build that cannot is already serving when the new encoding arrives, so the reader-first rule above has nothing to act on.
  An upgrade of that dependency that changes the encoding is therefore a release deployed with no server of the earlier release running, like the migrations that took that exception, rather than a roll.
  What this build does answer is an element it does not know (`DOC_NEWER_CONTENT`, above) and the encodings two deployed builds already speak, which the two-build documents test drives; neither is the upgrade.
  This is the one statement of that rule; the other documents point here for it.

- Once any build has written a version as a delta row, the lowest build a rollback can go to is the first release that carries migration `20261222010750_server_processes_version_forms`: a build before it reads a delta row as a file version, since a row with no `markdown` is a file version to it (`internal/dispatch/files/backfill.go`, `nextVersion`).

- **NATS.**
  Dispatch does not create, reconcile or keep `ENVOY_NOTIFICATIONS` across a roll.
  Shared listeners alone own the stream and its configuration generation (`dispatch.stream-generation`, `streamConfigGeneration` in `internal/bus/stream.go`).
  Retiring a subject remains an operator step once no deployed build needs it (`streamReconciliation`).

- **Messages.**
  Envelope and payload members are additive:
  the members of the Dispatch events the outbox publishes (`internal/dispatch/outbox/publisher.go`, `envelope`), of `server.started` (`internal/dispatch/startup`), of the GitHub envelopes the delivery intakes read (`internal/contracts/normalize.go`) and of the checks settlement they route beside them (`internal/cistore/loop.go`, `settlementEnvelope`).
  A consumer can ignore or merely display a member it does not know.
  So a member whose loss changes what a message means ships as a new type or kind, never as a new member:
  a consumer that does not know the member would act on the message without it.
  A member or a kind is removed only after no running build reads it.
  A new envelope `source`, `urgency` or `expects_reply` value is reader-first:
  the listener's durable delivery path drops an envelope that holds a value it does not know (`cmd/listener/delivery.go`, `listenerDeliveryHandler`; `Envelope.Validate` in `listenerwire/envelope_generated.go`), while the session relay forwards a stored message's bytes unchanged unless edge or private-project projection, the resolution of a GitHub CI copy reference, or a too-large notice replaces them, and a role lane's copy keeps each value its envelope's fields can hold and leaves out an `expects_reply` word it does not know (`cmd/listener/role_frame.go`, `roleFrame.envelope`), so the session's own reader judges the value.

- **Settings.**
  A loop interval may change: a periodic loop records its passes per lease and period (`duty_passes`, the row `<lease>/<period_ns>`;
  `duty/exclusive.go`), so two builds with different intervals for one loop each run it once per their own period, and two builds at one interval share it as one build does.

- **SQL.**
  [Expand and then contract across two releases](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/README.md).

- Before a rollback to a build that predates migration `20261202072449_search_text_versions_spec`, first start a process of the target build, whose registration at 0 holds the keyword fill's narrowing pass, or stop every process.
  Then run `envoy-dispatch keyword-versions-restore`, which writes every narrowed version whole again and deletes every mark, and roll back only once it reports none left: exit 0 and `failed=0`.
  The [spec-vector migration header](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/migrations/20261202072449_search_text_versions_spec.up.sql) owns the full rollback procedure.

- **Owner locks.**
  Both builds take the same advisory owner lock (`store.LockOwner`) before reading what a write of one issue, document or project decides on, so a writer of either build sees what the other committed.

- **Retiring the owner lock gate.**
  The rollback floor above keeps protocol-0 builds out of the fleet; the three windows of migration `20261221082654_owner_lock_gate_retired` are a best-effort guard for a protocol-0 process already serving or booting, since a refused heartbeat can leave that process serving.
  Stop the processes that the migration's refusal names and boot again after the latest window end it names.
  The guard can miss a process cut off from the database for more than about 70 minutes once its windows have passed; a boot that takes more than an hour from its dashboard publish to its registration, once that hour has passed (every step between the two is bounded at 30 to 60 seconds, but the seed of the repository projects is not); the writes a build with no web files makes before it registers, since it publishes nothing; a process with no web files once its registry window has passed; or one whose build row the dashboard prune deleted.
  A rollback below the floor voids the guard.

- While an earlier build counts in the fleet, the Legion state intake takes no starting point, because a build of that kind still samples daemons and can write over the events applied after a starting snapshot.

- **Operator commands.**
  A subcommand that an operator runs beside the serving builds does not register, and `migrate` is the one that publishes the dashboard assets, in its last release pass (`runReleaseDashboard`).
  Run each from an image at or above the rollback floor.
  An image older than a subcommand refuses it with exit 2 and serves nothing, so a deployment step that names a subcommand needs an image that has it.
  No component in this repository runs `census`.
  With no flag it runs no migration census and exits 2, so a deployment stack that runs it that way as a step, as the deployment that `packages/envoy/infra/aws/testdata/oracle` records does, fails that step.
  `census --store` is the [graph-store census](/legion/dispatch/server/store-census/).
  The deployment stack, outside this repository, runs `backfill-files` (`backfillFiles` in `cmd/dispatch/subcommands.go`) as a Job of its own.
  The stack starts that Job once the server has rolled out, and only when a file move or restore is set.
  That stack refuses the Job when the `gcp:Dispatch` input `replaceUnderHold` is set, since that input lets the apply finish without waiting for the rollout (`packages/envoy/infra/docs/gcp-dispatch-operations.md`).
  No component in this repository starts that Job.
  The Job carries `pulumi.com/skipAwait=true`, so the apply does not wait for the Job to finish.

The tag of the two-build test's first-rollout build, `legion-envoy-v30.20.2`, is lightweight and can move, so its commit is the pin: the test fails a first-rollout build of another commit (`firstRolloutRelease` in `twobuild_harness_test.go`), and `packages/envoy/scripts/dispatch-build-prepare.sh` fails when the tag names another commit (`FIRST_ROLLOUT_COMMIT` of `dispatch-build-pins.txt`).
See [Testing Dispatch across builds](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/cmd/dispatch/compatibility-testing.md) for commands to compare builds and collect restore evidence.

Each protection that this section describes binds from the release after the one that introduces it, and that release would ideally change no request member, stream or consumer setting, or loop interval.

## Native GitHub cost receipts

Keep opening-through-closing coverage of Dispatch's `github-native-cost-receipt/v1` receipts for the approved interval, including boundary-spanning attempts and their later prices.
The [native-cost contract](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/githubrate/native-cost.md) owns the receipt fields, separate REST-request and GraphQL-price units, independent population evidence, manifest, behavioral fixtures and shared reader command.
Run the reader command's binary directly to preserve the exits the contract defines; sampled installation usage is not a caller's charge, and reading-only historical inputs stay unknown.
