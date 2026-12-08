---
title: Dispatch API handlers
parent: dispatch-server
depends_on: [contracts, envoy-listener, dispatch-lib, dispatch-platform, dispatch-projects, dispatch-identity, dispatch-github, dispatch-graph, dispatch-issues, dispatch-documents, dispatch-architecture, dispatch-priorities, dispatch-deploys, dispatch-legion, dispatch-asks, dispatch-posts, dispatch-checks, dispatch-agents, dispatch-search, dispatch-going, dispatch-usecases, dispatch-model]
paths: [packages/envoy/internal/dispatch/api]
---
Every route runs under its caller's viewer.
`withViewer`, which `routeHandler` mounts on every row inside `decideBrokerToken` and outside the prefix layer, resolves the request's own caller once, reads its viewer on the system store (`access.Resolve` on `Deps.System`), and puts the viewer on the request's context (`store.WithViewer`).
So every statement a handler sends on `Deps.Store`, the request store, runs as `dispatch_app` under that viewer (`dispatch-store`).
The credential's resolution, `access.Resolve` and the API's own work run on `Deps.System`.
`register` marks the server's lifetime as the server's own work (`store.WithSystemWork`), clears that mark on every request's context, and refuses a `Deps` whose `Store` is not a request store.
`TestEveryRouteResolvesItsViewer` holds every route to one resolution, and `TestTheAPIsSystemCallsAreTheListedOnes` holds each use of `Deps.System`, each goroutine and each context taken from a lifetime to its reviewed class.
A hidden object answers as a missing one: a read that finds no row takes the route's answer for a missing object, and so does a write whose row a policy refuses (`42501` naming a row-level security policy).
A field that names an issue the server checked or derived names no issue its reader does not see, in any answer (`issue_sight.go`): the reader sees an issue where a row of `issues` answers under its row security, the read `GET /api/v1/issues/{key}` makes.
An issue's `parent` reads `null` in the issue reads, the listings, the write answers (the PATCH, a claim, an import of an existing issue, every answer of a status change), the graph's issue nodes (`refs.loadIssueNodes`), the architecture tree and the near-copy checks; the listings' `?parent=` answers a parent the reader does not see as a key no issue holds.
The event feeds and live socket call `maskIssueEvents` after `maskDeliveryEvents`.
That wrapper and the outbox use one issue-payload mask, `eventmask.IssuePayload.Mask` (`internal/dispatch/eventmask`).
It masks `parent`, `ancestors`, `priority_from` with `resolved_priority`, `blocked_by`, `references_changed`, and a pull request's `from` and `to`.
Each field reads as for an issue that does not exist.
It leaves `components.inherited_from` and `forced.past` alone: each names an issue of the event's own project, which every reader of the event sees.
A child or result event whose issue the reader cannot see is absent.
API answers carry no `withheld`.
The same mask holds `advances` to the open-viewer rule of `priority_nodes`.
A viewer that is not open reads `advances` as `[]`, as in the issue read.
For an open viewer, an inherited entry also needs a live source on that reader's visible parent chain at the event's own time.
The mask uses the issue read's past-time shadows and advances terms, under the reader's present sight.
Only events with inherited entries and a chain that holds a hidden issue need that walk.
A feed page batches those event cuts in one statement (`eventmask.AdvancesAtEventsSQL`).
A viewer that sees every project keeps the stored bytes and adds no statement.
The stored payloads of `issue.created`, `issue.updated` and `issue.closed` record the owner's read, regardless of the writer.
The request's transaction reads its issue by key before and after the write (`ownerIssueRead`).
It also counts the changed edges and the new spec's reference changes as the owner (`issueEdgeChanges`, `docs.countVersionChanges`).
Priority changes read each affected descendant as the owner (`queueInheritedPriorityEvents`).
The record keeps hidden parents, blockers and priority sources, while the write's answer keeps the writer's read.
An open viewer with no private project reuses its existing reads and adds no statement.
A write that sends `parent` `null` on an issue whose parent its writer does not see leaves that parent (`keepsHiddenParent`), as a `blocked_by` write keeps each entry its writer does not see.
Any other `42501`, a grant `dispatch_app` lacks, is `500 INTERNAL`, with its table logged (`writeHandlerError`).
The rules that must read rows of every project read through `store.AsOwner` and answer only what the viewer sees: the project check of a write, the cycle walks, the open-children and parent-status refusals, the events a permitted write appends on an issue its caller does not see, the record of an issue write, and the citations of a document's removal (`TestOwnerReadsAreTheListedRules`).
A read whose index needs a function that is not leakproof keeps it through a leakproof rewrite or a function that runs as its owner (`TestEveryIndexSensitiveReadKeepsItsIndexUnderTheRequestRole`).
The live socket resolves its caller's viewer at the upgrade, on the system store, and its events and agent subscriptions read under it (`store.RequireViewer`).
A hedged search runs its meaning read and its keyword read on connections of their own beside the request that made it, each under that request's viewer, and refuses a context with no viewer (`store.RequireViewer`), so neither read runs as the server's own work.
Each keyword arm of a search, and the keyword table of a search at a past time, reads its candidate function's matches once per statement, in a materialized CTE (`matchedOnce`, `matchedOnceWith`), so no join order calls the function once for each row of the arm's table under row security.
A delivery or Legion view of the live socket is shared only by subscribers who see alike: its key holds its subscriber's sight (`deliverySightKey`), the delivery hub recomputes it under the viewer of the subscriber who opened it (`deliveryLiveSpec.sighted`) and sends every later subscriber of that key the same frames, and every viewer that sees every project shares one view, read as the server's own work.
An issue's comment list, a document's comment list and an issue's event feed answer a `304` under a validator of metadata, and write the answer kept under it (`list_answers.go`), only to a reader that sees every project.
Any other reader's list masks each delivery to a session it does not see and counts an ask's backlinks only from what it sees, and that sight moves with no write those validators read; so its list is read whole on every request, kept for nobody, and tagged with the hash of its bytes (`sightBound`, `writeSightBoundListAnswer`).
`GET /api/v2/source-maps/{file}` reads the dashboard builds' files on the request pool, as `dispatch_app` under the request's viewer (`Deps.DashboardAssets`, from `routes.AppContextOptions.RequestAssetStore`).
The reads of the event log's shape, the newest id, the cursor's row and the relay's start and reset, are the server's own work on `Deps.System`, since a position in the whole log is no row one viewer decides.
The architecture importer and the GitHub client's limits are built from `Deps.System`, and a sync route reads the project under the caller's viewer before the importer runs, so a project the caller does not see answers as one with no source.

A stop of a session's turn (`POST /agents/{session_id}/interrupts`, `agent_interrupts.go`) for a session the caller does not see (`hiddenDeliverySessions`) returns the no-responder answer, `409 AGENT_NO_ANSWER`, before any stop request is sent.
The stop's late withdrawal write has the same write limit, but runs outside the request and its access log, on a copy of the request's context that keeps its viewer.
`recordWithdrawals` records the session's withdrawals of unread messages as owner bookkeeping in the stop's transaction, while readable messages use the caller's viewer.
The unread receipts' actor names no acting session, and the response returns only the message ids the caller reads.

`POST /api/v1/projects/{key}/delivery-rank` and its `/api/v2` mount read under their caller's row security, so an input of a project the caller does not see takes no part in the order and appears nowhere in the answer: a priority inherited only through such an issue is no priority for that caller, as its issue and priorities reads have it.

`GET /api/v1/issues/{key}/collaborators` and `GET /api/v2/issues/{key}/collaborators` (`issue_collaborators.go`) read the issue's `issue.role_holders_changed` events and its stored role-holder set in one transaction.
Row security passes those events and the stored set by the issue alone, whatever session they name, so the same transaction then takes out of both every session the reader does not see (`forgetHiddenSessions`, through `hiddenDeliverySessions`: the session rule `access.SessionClause` the agents list keeps): such a session has no row, no title and no `legion` entry, and each role's order, `replaced_by` and `replaced_at` are taken over the sessions the reader sees, so the answer reads as one where that session does not exist; a reader that sees every project reads no more than before.

A question map's sealed `qm3.` tag and its `304` are for a reader that sees every project (`model.Viewer.SeesEveryProject`): any other reader's map turns on its sight too, which moves with no write the kept revisions count (the person made a restricted member, a project a copy is read from made private, an access list changed), so such a reader (`sightBound`) checks no `qm3.` tag and is sealed none; its map is read fresh on every request and goes out under a tag of the answer's own bytes, which a later read holding that tag is answered `304` for (`writeSightBoundListAnswer`).

Each view of `GET /ws/live` sends a caller only what its viewer sees.
The socket keeps its caller and the viewer `withViewer` resolved at the upgrade, and resolves the viewer again on the system store (`resolveViewer`) on every heartbeat and every access notification (`watchSight`, fed by `Background.AccessChanged`, which `cmd/dispatch` calls from one handler of `dispatch_access_changed` and `dispatch_session_access_changed` on the process's shared listener hub), at every relayed `project.access_changed`, `access_group.changed` or `project.created` event, and as each subscription starts (`refreshSight`, `live_socket.go`).
A viewer that sees otherwise (`sightMoved`: open, person, the projects it sees, whether any project is private; a full member's sight of a public project as it is made does not move it) ends every subscription of the socket with `ended` (`behind`), events, agent and delivery views alike, and a failed read closes the socket (1011).
An events subscription sends a viewer that sees every project the relay's frames with no read, and checks each other viewer's batch on the request store (`select id from events where id = any($1)`, `sendReadable`); its replay reads under the viewer, and its reads of the log's shape (`eventSubscriptionCheck`, `eventLogUnbrokenThrough`) run on the system store, since a hidden newest event or cursor row would read as a reset.
A subscription the relay dropped waits until its page has been written every frame it queued before it subscribes again (`liveSubscriptionStream.Taken`).
The agent view asks `dispatch_session_content_visible` (the session content rule, since the view relays a transcript that holds what the session read) under the viewer before it subscribes, before the replay, before each batch and before each re-arm (`agentSessionHidden`), and a hidden session answers as one nobody holds.
A page of the same conversation's earlier turns (`GET /agents/{session_id}/stream/history`, `agent_stream_history.go`) asks that rule under the request's viewer before it asks the session and again before it writes the page, so a hidden session answers `409 AGENT_HISTORY_NO_ANSWER`, as a session that gives no answer does, and is sent no history request.
A delivery view's key holds its subscriber's sight (`deliverySightKey`), and its body reads under that viewer (`deliveryLiveSpec.sighted`); a viewer that sees every project shares the one view every such viewer shares, read as system work, as before a project could be private.

A write that would give a session work of a project or send it one of the project's items is judged by the session's sight before anything is written (`session_sight.go`): a session route on an issue, a session added to an ask's followers, a claim in a session's name, a comment's mention of a session or of a role whose holder the listener names, and a targeted issue message, a reply that inherits its thread root's session included, on `/api/v1` and `/api/v2`.
The sight is `access.SessionSeesProjectClause`, read as the server (on `Deps.System` before the write's transaction, or through `store.AsOwner` inside it where only the transaction names the session), and a session that does not see the issue's or document's project is refused `403 SESSION_OUTSIDE_PROJECT` where the writer sees that session (`access.SessionClause`, read under the writer's viewer: `refusalOfSeenSession`).
A session the writer cannot see is refused nothing, since a refusal names it and would show the writer that it exists: the write is made, and its copies are judged when they are sent.
Where the verdict rests on a listener list and the stored record has expired, the record is refreshed before the transaction opens (`refreshSightRecord`, on the server's lifetime context), and a verdict that still rests on an expired list is `503 ENVOY_UNAVAILABLE`, for a session the writer sees.
A mention's or a message's later send (its lane, a Retry, the delivery sweep, a renewed role resolution, and the copy Dispatch queues for a session no listener knows) goes only to a session that sees the project; any other attempt settles failed under `withheld: `.
A send whose sight Dispatch could not judge sends nothing on that read and is tried again: a try on the take-over pacing, and the queued copy on a take-over window of its own (`deliverMessageWith`).
The graph node of a session the caller's own write names is written as the owner, since the caller may not see that session while a project is private (`asks.Follow`, `appendCausingEvent`, `appendSettleReceipt`).
With no private project and no limited member every session sees every project, so nothing is refused and the listener is not asked.
A reader reads a delivery to a session it does not see (`access.SessionClause`) as one to a session id that does not exist (`delivery_sight.go`, with the forms in `internal/dispatch/deliverymask`) on every read route of a mention's or a message's delivery, in the event reads and the live events view, on the answers route and on the stop route, and a broadcast lists such a session under `excluded` with `no live session` and no title and sends it nothing (`resolveBroadcastTargets`), while the send and the stored attempt keep the true state.
No `message.accepted` or `message.withdrawn` of such a session is read, nor the `withdrawn_at` of its attempt, since nothing accepts or withdraws a message to a session id that does not exist.
A frame the API sends itself, a mention's or a message's through the listener and the copy of a message it queues for a session no store of the listener's holds, carries another session as the outbox's copy to the same destination carries it, by the one rule both call (`delivery_frames.go`, `deliverymask.Readers`): the session's own subject, or, for a role route, the role's kept lane.
On a role route that lane's reader is the role's next holder, so a holder can be sent its own role mention with no pin, as a copy kept on the lane is.
A reader reads an actor of a session it does not see as one of a session id that does not exist (`session_actor_sight.go`): exactly its kind and id, and an act that names such a session exactly its session (`deliverymask.ReduceActor`, `deliverymask.ReduceAct`), with the object, event or claim readable and every field of a seen session's actor kept.
The sight is the delivery mask's (`hiddenDeliverySessions`), one statement per answer through the request store, and none for a viewer that sees every project or an answer whose session actors carry nothing beyond kind and id.
`routeHandler` mounts `sightedAnswers` just inside `withViewer`, so `WriteJSON` reduces a copy of every typed answer along the `model.Actor` and `model.ActorAct` values its exported fields reach, a keyed replay's and a refusal's included; a GET whose sight cannot be read is refused, and a write's answer is reduced for every session it names.
A route that encodes its answer itself reduces it first (`maskedRead`): a restricted reader's reference targets, which then go out under a tag of their bytes (`writeSightBoundAnswer`), an issue's references before their byte hash, and the delivery population's session groups, so the live timeline view's body is reduced under the viewer its key holds.
Comments and messages are reduced where their deliveries are masked (`maskCommentDeliveryReads`, `maskMessageDeliveryReads`), events in `maskDeliveryEvents` (the header actor, and each payload site `deliverymask.EventActorSites` names, which the contracts' `fixtures/dispatch-event-actors.json` holds to every written payload schema), and a frame the API sends itself in `frameEvent`.
Each try of an API delivery reads the global private-project and limited-member facts in its existing claim statement, through the read-only owner-run `dispatch_delivery_frame_limits` function with `search_path` pinned.
The complete pair goes only to that try's `deliverymask.NewReadersWithLimits`, including the renewed claim of a queued unknown-session copy; the next try reads it again.
A failed fact read sends nothing and takes the existing `frameUnreadFailure` retry, without treating the claim as lost.
With no private project and no limited member, masking a session-authored frame adds no statement and changes no frame bytes.
For a keyed write, hydration leaves actors whole and `WriteJSON` encodes a second, reduced answer only if the reader's sight changes it.
`keyedAnswer.writeReduced` sends the unreduced encoding only to `keyedRetentionWriter`, which discards its buffer past 1 MiB and never writes to the client.
The second encoding goes to `keyedDeliveryWriter`, which holds only a bounded safe prefix and then writes reduced bytes straight through; no extra whole oversized encoding is copied into a response buffer.
The key keeps the unreduced bytes within the limit and only the status above it.
Replays reduce kept bytes along the types their route declares for the kept status (`maskStoredAnswer`); rereads reduce the fresh resource and the kept advice before combining their encoded members (`writeRefreshed`).
`getIssueRoleHolders` leaves such a session out of both versions' holder list (`forgetHiddenHolders`), and an `issue.role_holders_changed` event leaves it out of `holders` and `previous_holders`; the stored set that publications compare and every role-holder write stay whole.
A claim refusal still blocks on a hidden holder, but fresh wording comes from typed `holderWords` and kept wording is rebuilt by `unseenKeptRefusal`, never cut out of a title-bearing string.
A fresh or replayed hidden `ISSUE_CLAIMED` names the session by kind and id, the claim time and the caller's available action, with no listener liveness, last-seen time or takeable-at time.
An unconfigured-listener `ENVOY_UNAVAILABLE` and a `CLAIM_CONTENDED` refusal also omit a hidden holder's title; visible and all-public wording and every stored claim and kept answer stay unchanged.
The subscriber lists in both API versions keep every matching persisted interest (`subscribersOf`).
They read session visibility once through `hiddenSubscriberSessions`, and not at all for a viewer that sees every project.
A hidden session receives no registry or cache enrichment.
Its `last_seen` is the interest's `updated_at`, used before sorting, its title is empty, `live` is false and `state` is absent.
Its topics, removability and `via` remain unchanged.

Before the request does anything else, a broker-issued token records what it says of its session (`recordSessionToken` in `broker_token.go`, on `Deps.System`): a token that names a person ties its session to that person (`session_owners`, through `access.TieSession`), and every broker-issued token, one that names a service and no person included, records its project list for its session beside the token's expiry (`session_token_projects`, through `access.RecordTokenProjects`, `[]` for a token that lists none).
The token that expires last decides the list: a token that expires later replaces it, and one that expires at the same time or earlier changes nothing, so every process leaves the newest token's list whatever order the requests arrive in.
An approve-only token, whose grant drops its session's list, records no reach and no list and changes none, and still writes its tie.
A token whose introspection answer names no expiry (`ciphertoken.Verifier.VerifyUntil` answers the zero time) records no list and changes none, and still writes its tie and records each private project of its list as reached.
Every broker-issued token except an approve-only one records each private project of its list as one the session reached (`session_reached_projects`, through `access.RecordListedReach`), whether or not it names an expiry and whether or not its list is the one recorded, so the session's transcript is relayed to no viewer that does not see it, also after a later token drops it or after an older token arrives behind its renewal.
The tie is what bounds a session's sight (`access.SessionSeesProjectClause`) by what its person sees: a session tied to nobody is shown every public project, and a limited member sees only the projects whose lists name them.
The listener answers each session's list of projects (`envoy.Session.Projects`: the list of the broker token it registered with, `[]` for a registration with no broker token), which the route roster stores; a list decides which private projects a session is shown, within its person's sight for a tied session.
Where the stored listener answer lists no projects for a session, as for one stopped or gone, the token list Dispatch recorded for it decides the same, tied or not and whether or not its token has expired since, and a session with neither list is shown the public projects alone.
Each process remembers, for each session, the person of the last tie it wrote, the projects it has passed to `access.RecordListedReach`, and the expiry of the latest-expiring token whose list it recorded, only after its writes returned, and writes the tie where a token names another person, reach for each project of a non-approve-only token not yet remembered for the session, and the list where a dated non-approve-only token expires later, in that order, so each process writes each fact at most once, a read as a write (`read_classes.go` lists all three among the writes a read may make).
Each process forgets every session's remembered reached set on each `dispatch_access_changed` notification and after each `LISTEN` of its shared listener (`Background.ForgetSessionReach`), keeping each session's person and expiry, so a project that was public when first seen in a token list and later became private is recorded as reached from the session's next token.
A switch to private sends that notification however it is made: `access.SetVisibility` announces it, and the projects table's trigger `record_project_made_private` sends it too, so a switch by an SQL statement alone is heard (migration `20261201053000_project_private_announced`).
A token that names a service and no person ties its session to nobody.
A tie, reach or list that cannot be written refuses the request `500 INTERNAL`, and the session's next request writes it.
Each append of an event whose actor is a session a broker-issued token proved (`model.Actor.Proven`), or whose actor's act names a session a broker-issued token proved (`model.ActorAct.SessionProven`, a person's act through that token, `actingPerson`), records the project that session acted in, the event owner's project read in SQL, as the owner in the append's own batch and round trip (`events.Broker.QueueAppend`, `session_projects`): one statement more, or up to three with the switch to the owner and back that `store.QueueAsOwner` queues around it, which `store.WriteBatch.Send` sends only where the transaction's policies do not pass every row. It writes only where no committed row holds the pair, announcing `dispatch_session_access_changed` where it writes one, with no memory in the process; an act whose session a shared or personal token names in the body or in `?session=` records nothing.
At start `cmd/dispatch` fills the pairs from the stored events in one transaction under a lock of its own, beside the serving, and writes `session_projects_filled`'s row in that transaction (`access.FillSessionProjects`, tried again each minute until it commits): a session actor or an act's session with its `proven` or `session_proven` mark records its pair, and one without it only where it was stored before the first event whose actor carries `proven` plus 24 hours (`access.SessionActsMarkMargin`, the margin a release's rollout needs), and until it commits a viewer of a deployment that holds a private project reads no session but its own.
The agents list of both versions (`agentRows`) keeps only the sessions `access.SessionClause` passes for the caller's viewer, so with no private project it lists every session as before.

`GET /api/v1/search-records` and `GET /api/v2/search-records` (`search_records_read.go`) bind the request's viewer (`store.ViewerFrom`, encoded by `access.VisibilityArgument`) into the page's one statement, whose predicate holds each record to the rules that hold every other record (`searchRecordSeenSQL`: the project rule over the projects its filters name, and over every project of the deployment where its search named more than it keeps; the open rule for a record of no project; and the person rule for a caller that names a person, kinds `user`, `token` and a `broker-token` whose writer has neither `serviceLoginPrefix` nor `brokerResultsWriterPrefix`, or the session rule for a session), so a record the reader may not see is neither listed nor counted.
That statement and the check of `after` run as the owner (`store.AsOwnerIn`), with `searchRecordSeenSQL` as their rule: it reads the projects the reader does not see, which the row security of `projects` hides from the request role.
It resolves each listed record's results and opened hits in one batch per kind for the reader (`refs.TargetNodes`) and holds them to the projects the reader sees (`access`), so an item the reader may not see, or one gone since the search, is listed by its rank alone.

`GET /api/v1/whoami` (`whoami` in `issue_assignee.go`) and `GET /api/v2/me` (`getMeV2`) answer every credential but a browser session `token_id`, the id of the personal token it presents (`model.Credential.TokenID`, null for every other credential), and `projects`, the key of each project it sees at the moment of the request, sorted and never null (`seenProjects`).
`seenProjects` reads the request's viewer (`model.Viewer.Sees`), and for a viewer that sees every project (`model.Viewer.SeesEveryProject`) the projects table under that viewer, as `GET /api/v1/projects` reads it.
`internal/agenttoken`, Envoy's one admission of a Dispatch agent token, reads the two fields in a new ask at each call: the edge listener calls it for each request, a shared listener for each request the edge forwards, and the NATS auth service for each edge session's connection, so none of them keeps a project list of its own.
It reads an answer with no `projects` field as a Dispatch that did not answer, never as no project.
`GET /api/v2/me` has one shape for every caller, so it answers a browser `token_id` null and the projects its person sees; whoami's browser body names neither field.

A personal or broker token can carry a project list (`model.Credential.Projects`).
`withViewer` resolves the caller once through `access.Resolve` on the system pool and binds that viewer to the request pool.
Row security hides projects the caller cannot see.
A token reaches a private project only if it lists the project and, if it acts for a person, that person can see the project.

A broker token carries a list of projects (`ciphertoken.Caller.Projects`).
`brokerTokenActor` sets `Actor.Project` for a named token listing one project or a results token.
An operator entry or a single-project job entry can mint a named token.
A limited member's machine-login token uses `person`, so its actor names no project even if its token lists one.
Dispatch uses the token's list and the person's visibility to decide which private projects it can reach.
`withinProjectScope` calls `access.CredentialCovers` for the object that a `scopeProject` write addresses (`project_scope.go`).
Some handlers make the check themselves for a project that the path does not name, such as an issue's parent or a `blocked_by` target (`issue_create.go`, `foreignDependencyTargets`).
It does not run for a `scopeSession` write such as a session's reply to a message (`replyMessage`).
A results token covers only its own project.
A `read-named` token sets the same `Actor.Project` as the token it narrows and writes nothing.

The project access routes (`project_access.go`) read a visible project's owner, visibility and access list from the request pool.
Project access writes check ownership before taking the lock and again under it.
The `/api/v1` PATCH and its `/api/v2` PUT successor refuse `private` until the private-project switch ships.
Group writes run `access.PutGroup` or `access.DeleteGroup` under `store.AsOwner` after the group owner checks, so the write also reaches projects the group owner cannot see.
`members.go` lists or changes members after the admin check, including people who have not signed in.
It uses `store.AsOwner` for the write, which can record access losses on projects the admin cannot see.

`agent_tokens.go` mints and edits personal token lists against the viewer's visible projects.
`project_agent_tokens.go` lets a project owner inspect or revoke a live personal token that lists their project.
The answers omit project keys the requester cannot see.
The service-account access-answer routes are different: `access_answer.go` checks the configured account, then reads the system pool to answer for the requested person, not for the caller.

A switch of a project to `private` first puts it in its closing state (`projects.closing_since`, set from the database's clock by `access.StartClosing` in the caller's transaction), and that state commits on its own whatever the switch answers.
The membership answer (`access.Answer`) carries `closed_to_developer_boxes` while the project is closing or private (`access.ClosedToDeveloperBoxesSQL`), and from at most the broker's `projectaccess.CacheTTL` (30 seconds, its answer cache) after the closing state is visible, that is after its transaction commits, the secrets broker mints and renews no developer-box token that lists such a project.
The switch path (`project_closing.go`'s `switchToPrivate`, answered by `answerSwitchToPrivate`) checks the owner under the project's lock, and, in a transaction that starts after the closing state committed, stamps when it became visible (`projects.closing_seen_at`, `access.StampClosingSeen`, written only where it is unset).
Only once that stamp is at least 60 seconds old on the database's clock (`developerBoxSettle`) does it ask the broker how many live developer-box tokens list the project (`cipher.Client.DeveloperBoxTokens`, `GET /v1/admin/machine-tokens`), outside any transaction.
It completes the switch in a last transaction only when the count is 0 and the closing state is still the one the first transaction read: before that it answers `409 DEVELOPER_BOX_TOKENS_LIVE`, and `503 DEVELOPER_BOX_TOKENS_UNAVAILABLE` while the broker does not answer or this Dispatch names none, carrying as `Retry-After` the wait the broker's own `503` to the count named, as it names one while it cannot read the key set of the issuer of Dispatch's account token (`countUnansweredWait`).
`access.SetVisibility` ends the closing state, whether the switch completes or the owner sets the project `public`.
No route mounts the path yet: the project access write (`putProjectAccessFrom`, behind `PATCH /api/v1/projects/{key}/access` and its successor `PUT /api/v2/projects/{key}/access`) calls it once that write takes `private`.

Each access write of the project access, group and member routes, and the first and the last of `switchToPrivate`'s three transactions, ends through `access.WriteWithBucket` (`dispatch-auth`), so a write that changes what the bucket `envoy_private_projects` holds writes it before it commits and fails when that write fails.
`writeAccessError` answers the bucket's refusals, and the switch path answers them the same way: `503 PRIVATE_BUCKET_UNAVAILABLE` (`access.ErrBucketUnavailable`) while Dispatch cannot write the bucket, `422 PRIVATE_BUCKET_VALUE_TOO_LARGE` (`privatebucket.ErrValueTooLarge`) for a value past the hub's max payload, and `409 SLACK_CHANNEL_SHARED` (`access.ErrSlackChannelShared`) for a Slack channel another closing or private project lists, naming that project only to a viewer who sees it.
The first two answer a fixed sentence that names no project, and log the whole error at WARN: the error names the key the write reached and, for a value too large, its size, and a group write reaches the key of a private project its caller may not see, since `writeAccessGroup` runs as the owner so that a group's owner can change a group another owner's private project lists.
A PATCH of a project's access that names both the visibility and the owner takes the new owner's `people` row (`access.OwnerAllowed`) before `access.SetVisibility` takes the bucket's lock, so the bucket's lock stays after every row lock of the write, as `dispatch-auth` orders them, and a member-kind change of that person, which takes the row and then the bucket's lock, waits for the PATCH rather than deadlocking with it.
The server writes through `Deps.PrivateBucket`, which `cmd/dispatch` builds from its bus client, and a server built with none, as every test server of this package is unless a test gives one, writes through `access.NoBucket`, which writes nothing.
A send of a comment or a message on a closing or private project's issue or document names that project (`privateProjectOf`, read on the system store at each send), and a copy the API queues itself for an unknown session (`queueForUnknownSession`) is published on `private.<P>.notifications.agent.<session>` under `bus.EnvelopeMsgID` of its envelope and that subject, the rule of a publish on the envelope's own topic, with the envelope's topic left the session's subject.

The access groups, members, person access answer, project access read, project group grants and project token routes use one row per operation at both versions.
The groups, members and project token lists return `{items,total,limit,offset}` at both paths.
The project access PATCH, the two project `people/{email}` writes and the project access answer keep their v1 paths.
Their v2 successors are `PUT /api/v2/projects/{key}/access`, `PUT` and `DELETE /api/v2/projects/{key}/access/persons/{email}`, and `GET /api/v2/access-answers/{key}`.
The web app continues to call v1 and reads all pages of the three lists.
