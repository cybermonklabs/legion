---
title: Dispatch API handlers
parent: dispatch-server
depends_on: [contracts, envoy-listener, dispatch-architecture, dispatch-auth, dispatch-delivery, dispatch-docs, dispatch-duty, dispatch-embedqueue, dispatch-events, dispatch-legion, dispatch-model, dispatch-pmdoc, dispatch-refs, dispatch-store, dispatch-text]
paths: [packages/envoy/internal/dispatch/api, packages/envoy/internal/dispatch/sessionanswers]
---
The body of every route in the API route table (`api.Register`), among them the routes of issues, artifacts, asks, comments, messages, projects and search, the assignee, rank, label and component-attachment writes, and the per-session list of what people wrote to an agent (`GET /api/v1/agents/{session_id}/answers`, which every agent host still reads, and its `/api/v2` route `GET /api/v2/agents/{session_id}/answers`; `session_answers.go`, `v2_misc.go`).
The Oh My Pi host (`pi-envoy`) runs its read of that list on most model requests (`withSessionAnswers`).
The Claude Code host runs its read at each `SessionStart` and `SubagentStart` hook, and the Codex host at each `SessionStart` hook.
Search reads each ask hit's answer state from its row, and a resolved ask's last answer from its `ask.answered` events, before it answers.
The per-session list's read model is the small package `sessionanswers` (`List`), which travels with its routes:
a person's events of the five types that carry a person's words (`model.PersonWordsEventTypesSQL`:
`ask.answered`, `comment.created`, `message.created`, `message.answered` and `ask.resolved`, of which it keeps the declines alone) whose `published_destinations` hold the session's own topic (`contracts.LegacyAgentSubject`), which the planner can find in its window through the partial GIN index of their destinations and time (`events_person_words_destinations`), or, where the window holds far fewer of a person's events, by reading them all through their index by time (`events_person_words_with_declines`) and keeping the session's;
the message and comment deliveries that the listener took for the session (state `sent` or `queued`, `model.DeliveryTakenStatesSQL`);
each item at its current words as a `model.SessionAnswer` with its relation to the session and its deep link, and with its `dispatch://` address where the item is on an issue or a document (a direct message has none, and its link is `/agents/<session>/live`).
An outbox test reads back through it (`TestSessionAnswersReadsWhatThePublisherRecorded`), so each route reads what the publisher records.
The same package holds `sessionanswers.Latency`, the begin of each running answers read this process serves and the end of the latest one that took longer than 800 ms (`SlowRead`), which `routeHandler` records for the answers routes through `timedAnswersReads` (`Deps.AnswersLatency`, `session_answers.go`), timed from the moment the read enters the route's handler chain, as the access log times it, and which the keyword fill's pause reads (`textversions`, `dispatch-textversions`).
The largest package in the server and the one every Dispatch feature touches.
It resolves an agent's actor through the listener's OIDC package (`oidc`), matches a session's topics through the listener's `routing` package (`routing.Match`, `subscribers.go`), and uses the listener's `metrics` package, hence the edge to `envoy-listener`.
The edge to `contracts` is the wire contract:
`envoy-dispatch openapi` emits one OpenAPI document per API version from the route table and the Go types its rows declare (`packages/contracts/schemas/dispatch-openapi.json` for `/api/v1`, `dispatch-openapi-v2.json` for `/api/v2`), and `packages/contracts` renders each into the TypeScript shapes the table declares;
what the table does not carry is written by hand in `packages/contracts`.
It also runs the related-item check (a search by the text's rarest words and by meaning, waited on for at most 5 s and recorded in `related_checks`), the no-write routes and the records routes over it, and the term-statistics refresh its keyword picker reads.
Every issue create, and every ask that the ask routes create, gets the check once its write commits.
The ask that an approval request opens gets no check.
A document edit through the edits routes gets one check for each decision block it adds, up to five, and each block past the fifth is answered that its check was not made.

The related-item check of a write that asks a person a question offers more than one project's items.
An ask create, a new decision block, the POST form of `/api/v1/projects/{key}/related`, which `dispatch related` calls, and `POST /api/v2/projects/{key}/related-searches` with `include=other_projects` also carry up to two answered questions of other projects (`other_projects`, read by `related_other_projects.go`).
That leg searches by meaning alone, because the keyword leg weighs each word against the term statistics of one project.
It starts as soon as the check holds its embedding, on a second connection mark the check takes before it opens the one-project read, and it reuses that embedding.
Once the meaning stage answers, the check waits at most 300 ms for the leg (`crossProjectGrace`, `awaitCrossProject`), and the wait also ends at the meaning stage's deadline.
A leg that fails, that overruns that wait, or that got no connection leaves the one-project answer whole, records no reason and offers no item.
A check that fell back to keywords offers none either.
An issue create and the GET form of that route ask for none, so the dashboard's new-issue dialog draws the asking project's items alone.
Each offer of an ask create is one `write_suggestions` row of role `other_project`, beside that check's `related` rows, and the outcome sweep resolves it like any other row.
A new decision block's offers reach no row, because such a row is keyed by the ask the offer was made on and a block has none.
`GET /api/v1/related-checks` answers `other_project_offers` beside the counts it reads from `related_checks`:
the ask creates of the window that made such an offer, counted once each.
The check answers no `decision` any more, and `persistSuggestions` writes no row of that role.

`GET /api/v1/issues/{key}/map` and `GET /api/v2/issues/{key}/map` (`issue_map.go`) answer the map of one issue tree:
its children and grandchildren as lane heads and cards, the blocked-by arrows lifted from their whole subtrees, and the outside issues those cards wait on.
The walk reads through the request's pool and `issues_parent_key`, at most 10,000 distinct descendants plus one to detect overflow;
overflow answers `422 MAP_TOO_LARGE` with `found` and `limit`.
The walk never revisits the root or a key on its path, so a stored parent cycle cannot spend the bound on repeated issues.
At most 200 children and grandchildren are drawn; more answer `too_many.cards` and empty `lanes`, `arrows` and `outside`.
The cards' counts and `active_at` match the issue read's children;
their resolved priority and source issue (`priority_from`) come from the shared SQL terms in `refs`.
`layoutIssueMap` groups loops of lifted dependencies without dropping or reversing arrows.
This read serves no history.

`GET /api/v1/issues/{key}/legion` (`legion_issue.go`) answers one issue's Legion state from what the Legion intake recorded, and the revision of the issue's runs from the workflow store:
`{issue, project, configured, state, read, runs_revision}`.
`GET /api/v2/issues/{key}` answers the same body as its `legion` member with `include=legion` (`getIssueV2`, `v2_issues.go`, through `readLegionIssue`), the `/api/v2` successor the deprecated route names, and refuses an issue that does not exist with its own `404 ISSUE_NOT_FOUND` before that body is read.
`configured` is `false` when the issue's project names no daemon, and the answer then holds `state` `null` and `read` `null`, and still the runs' revision (`workflowstore.IssueRunsRevision`).
The route refuses no project, because the daemons of other projects write runs to this Dispatch too, and an issue's runs are its own whatever daemon its project names.
Beside authentication and the gates in front of every route's handler (`routeHandler`), the route's one refusal is `404 NOT_FOUND`, for a key Dispatch holds no issue of.
Its row holds no history (`asOfNoHistory`), so those gates refuse an `as_of` with `400 AS_OF_NOT_SERVED` (`asOfGate`), and a read-only token that carries a cut with `403 AS_OF_TOKEN_NOT_SERVED` (`refuseLimitedToken`).
The board, by contrast, answers a project with no daemon `404 LEGION_NOT_CONFIGURED`.
`readLegionIssue` reads the issue's project, the project's setting (`legion.GetSettings`), the newest read of its daemon (`readDaemonRead`, the board's header read), the issue's state (`legion.ReadIssue`) and the runs' revision in one read-only, repeatable-read transaction, so `configured` and the state answer one moment.
The board and the route take an issue's observations through one rule (`legion.IssueState`), so a card and the route agree on the phase, the roles in a turn and the slot.
The `/ws/live` kind `legion_issue` (`live_frames.go`, and `parseLegionIssueLiveView` in `delivery_live_hub_view.go`) names one issue and nothing else.
Its snapshot carries the route's body, and each delta carries the fields of that body that changed.
The hub reads that body through `readLegionIssue` too (`readLegionIssueView`).
No project without a daemon refuses the view: its body says `configured` `false`, and a write of the project's daemon setting moves it to `true`.
A frame that names no issue, or that names a project, a window, an at or a query, is refused `INVALID_FRAME` (`parseLegionIssueLiveView`).
A key that Dispatch holds no issue of is refused `NOT_FOUND`, with the code and the message of the route's `404` (`viewReads.refusal`).
Each refusal is sent once as an `error` frame.
The state's `waiting_on` is Dispatch's own type, `legionIssueWaitingOn`:
`{kind, ask, artifact_id, gate_version, since, answered_at, answered_by}`, each but `kind` absent where the daemon wrote none.
`legionIssueWaitOf` decodes the daemon's stored `waitingOn` through the daemon's own names, so a member the daemon writes that Dispatch does not name is not passed on.
A stored object where any of those seven members does not decode, or that names no `kind`, answers `null` and logs one warning that names the issue and holds no value of the object:
the daemon chooses those values, and the page checks each id before it links one.
The board's card reads three of the members (`legion.ParseWait`), so such an object can still give a card its wait.

`GET /api/v2/issues/{key}?exclude=artifacts` answers the issue's own row alone, the fields `PATCH /api/v1/issues/{key}` answers, with no `artifacts` member: `readIssueParts` then queues only the row statement and the external links' statement (`issueReadParts.artifacts` unset), so the read runs no statement on the issue's documents and their versions.
Beside them it reads only what every `/api/v2` read of an issue reads: for a request with `Dispatch-Trees: 1`, on an issue whose components attachment gives a reason for touching none, the stored display tree of that reason (`components_reason_tree`).
The Legion daemon reads one issue this way (`IssueRow`, `packages/daemon/internal/dispatch`), and a Dispatch from before the `exclude` key refuses the read with `400 QUERY_KEY_UNKNOWN`, which the daemon reads as a read not served.

`GET /api/v1/issues/{key}/handoffs/bodies?ids=<id>,<id>` (`handoff_bodies.go`) answers the bodies of up to `contracts.HandoffBodiesMaxIDs` (20) handoffs of one issue, `{bodies: [{id, body}], left: [id]}`, so the new issue page reads the bodies of the history's entries near the view in one request rather than one `GET /api/v1/handoffs/{id}` each.
It adds the size of each entry's body as the encoder sends it, HTML escaping included, to a count, and that of the entry's `field_trees` too under `Dispatch-Trees: 1`, and stops before the entry that would take the count past `contracts.HandoffBodiesMaxBytes` (1 MiB): that id and each id after it are `left`.
The first id is always answered; a first entry whose body and trees together pass the limit is sent without its trees.
An id that is no handoff of the issue is answered `null` in its place, so another issue's body is never sent.
After it checks that the request proves an identity (`requireAuthenticated`), its refusals come in this order: `ids` given more than once, absent or empty, an empty id or an id named twice, then more than 20 ids, each `400 INVALID_QUERY`; an id that is no UUID, `400 HANDOFF_ID_INPUT`; a key that no issue has, `404 NOT_FOUND`.
Its read class is of kind no history (`asOfNoHistory`), as the other handoff reads are, so before its handler runs it refuses a read-only token that carries a cut with `403 AS_OF_TOKEN_NOT_SERVED` and `as_of` with `400 AS_OF_NOT_SERVED`.
It reads the issue and the bodies in one read-only transaction and writes nothing.

The author of a comment or an issue message corrects or withdraws it through `editCommentAs` (`comment_actions.go`), `deleteCommentAs` (`comment_delete.go`), `editMessageAs` and `deleteMessageAs` (`message_corrections.go`), behind `PATCH` and `DELETE /api/v1/comments/{id}` and `/api/v1/messages/{id}` and their `/api/v2` successors at the same paths under `/api/v2`.
The routes resolve their caller through `correctionActor` and refuse a caller that is not the post's author `403 NOT_AUTHOR`; the `/api/v2` rows declare that refusal (`notAuthorRefusal`, condition `NotTheAuthor`), as `PATCH /api/v2/asks/{id}` does, and answer a missing post its own `404 COMMENT_NOT_FOUND` or `404 MESSAGE_NOT_FOUND`.
The bodies a correction replaced are `postHistory` (`post_history.go`), which `GET /api/v1/comments/{id}/history` and `GET /api/v1/messages/{id}/history` answer as a page of 200 below `?before=`, and `GET /api/v2/comments/{id}/corrections` and `GET /api/v2/messages/{id}/corrections` as a log by `edited_at,id`, its bounds `<RFC3339 time>,<id>` because `post_body_history.edited_at` is unique per post in no constraint, with the post's own `deleted_at` and `deleted_by` beside the envelope.
A keyed repeat of a `/api/v2` correction or of a comment's state is answered with the post read again (`routeRow.Reread`), as `/api/v1`'s keyed rereads answer theirs (`keyedRereads`).

The live paths hold bounded state per reader.
The event stream relay (`event_stream_relay.go`) is the live paths' one listener on `dispatch_events`:
its first subscriber starts a generation that listens on that channel and reads each commit once, encoding each event once for every subscriber, and the cancel of its last subscriber stops it at once, so a process nobody subscribes to holds no LISTEN connection of the relay's and the relay reads nothing.
The events view of `GET /ws/live` (`live_events.go`) subscribes to it.
A resume at or below the relay's head is replayed at most 256 events whose encodings total at most 1 MiB, counted by rows;
past either bound it is replayed nothing.
Its `events_start` says `replay_complete: true` only when the replay is everything the page lacks, which includes a resume ahead of this process's relay but within the log;
a page whose subscription starts again after a gap without it refreshes what it shows.
A subscription whose 64-slot relay subscription overflows catches up from the log within the same bounds and goes on.
Past those bounds, or when the relay ends its generation because the event log was reset, the subscription ends as `behind` and the page subscribes again.
A shutdown ends the generation too, but it closes the socket with code 1012, so no `ended` frame reaches the page.
The relay, the events view and the keyword fill share one test of a reset, which lives in `events` beside the log it reads:
`events.EventLogWasReset` says whether the log was reset under a reader's cursor, from the newest event's id and the `created_at` of the event at that cursor.
The relay and the keyword fill read those two values with `events.EventCursorCheck`.
The events view reads them in a statement of its own, which also counts how far a resume is behind (`eventSubscriptionCheck`).
The delivery hub takes its events from the relay's feed (1,024 slots) and itself listens only on `delivery_changes`, `delivery_freshness`, `dispatch_legion_state` (`legion.StateChannel`, the announcement of the Legion intake's record of one project's batch of state events or whole read of its daemon, sent when that record commits, and of a write of that project's daemon setting, which marks that project's Legion views, its board's and its issues', `dirtyLegionProject`) and `dispatch_workflow_runs` (`workflowstore.RunsChannel`, the signal a write of one issue's run that stores something new sends at its commit, which marks that issue's `legion_issue` views, `dirtyLegionIssue`);
it also stops with its last view, a closed feed makes it reload the open P0 issues and recompute every view, and an event that arrives during a view's read and touches the answer that read gives recomputes that view again.
At each connection of the hub's listener, the first one included, the hub catches up the change log and then marks every Legion view, the boards and the `legion_issue` views alike (`dirtyLegionViews` in `delivery_live_hub.go`, called from `delivery_live_hub_intake.go`).
Postgres sends a notification only to a connection that listens, so one sent while the listener was down, or before its first `LISTEN`, is lost.
The catch-up of the change log marks no Legion view, except when it finds the change log reset: then it marks every view.
So each Legion view is read again at each connection, and a read that finds nothing moved sends nothing.
A comment's mentions are resolved in its request:
one lookup for each mention (at most 10), and one for the issue's route when no mention names that route, all at the same time, each try bounded at 250 ms (`mentionLookupTimeout`).
A comment that has no route on its issue or ask, replies to no thread and is on no document makes one try per lookup (`resolveCommentDeliveries`), so a listener that does not answer delays it by one 250 ms timeout, however many mentions it carries.
Any other comment tries a lookup again after a failure that a listener take-over can explain, such as a listener that cannot be reached or that holds no live session of the target (`retryableDeliveryFailure`), for up to about 12 s from the first try (`listenerTakeoverWindow`), so such a comment can wait about that long.
A lookup that gets no answer within 250 ms is not tried again.
The attempts commit pending with the comment, and the response returns them pending.
The mention sender (`comment_mention_sender.go`) sends them once the comment commits, beside the response, on one FIFO lane per recipient (the pinned session, else the target as written:
`role:X` shares its holder's lane only when its lookup found the holder, and an unanswered `role:X` is keyed by its string, so two comments to one recipient can then arrive in either order), 8 lanes at once and at most 4,096 sends queued.
A send that waits for an earlier event of its comment's owner moves to a held lane of that owner beside the recipient's lane, so the recipient's sends of other owners pass it (`heldLane`).
Once shutdown starts the sender queues nothing more (a refused send is logged at WARN), starts no queued send and gives the sends in flight 10 s.
An attempt that no sender finishes becomes the delivery sweep's once it is owed (below) (`delivery_sweep.go`, `resumeOwedDeliveries`).
Each pass of the maintenance loop (`RunMaintenanceSweep`), which one process at a time runs under the sweep's lease, sends at most 100 owed mention attempts (`deliverySweepBatch`) through the same claim, whichever process left them, and a later pass sends the rest.
An attempt is owed when it is pending, no later attempt of its mention stands in its place (there is none, or each later one failed), nobody claims it or its claim lapsed, and it was created between a claim lease (one minute) and the duplicate window ago (`owedCommentAttempt`:
`state = 'pending'` and `model.OwedMentionAttemptSQL`).
Before it sends, the pass tries to settle as failed the owed attempts whose mention is gone (`settleUndeliverable`).
It reads these attempts, and the attempts whose document is gone, in batches of 100, oldest first, and it stops after a batch in which it settles no attempt.
So it does not settle an attempt that comes after 100 or more attempts that it cannot settle.
Where the attempt's document is gone, no owner is left for the lock and the receipt of that settle: the settle fails and the pass logs the failure.
The pass sends nothing for that attempt, and the attempt stays pending.
An attempt younger than the lease is left to the process that queued it.
A queued send also keeps its attempt's claim: its sender writes the claim again every `mentionClaimRefresh` while the send waits on its lane.
So the sweep sends no attempt that a live process still holds in its queue under a live claim.
So a later pass sends the attempts that a stopping process refused, left queued or could not queue for the bound, once they have waited a lease and while they are owed.
A later pass also sends a killed process's send in flight, once its claim lapses and while the attempt is owed.
A pass sends no attempt whose mention or document is gone.
It sends under the mention's one idempotency key, so the listener drops a send that had already landed as a repeat.
The code puts a pass's worst case at about 21 minutes: 300 attempts, sent 4 at a time, each of which meets a listener take-over (`deliverySweepBatch`).
No other process runs a pass while one runs.
So an owed send can wait that long after its claim lapses.
The same pass tries to settle, superseded, the pending attempts that no sender holds and that a later attempt of their mention has already delivered the comment in the place of (`settleSupersededMentions`).
It reads them in batches of 100 too, oldest first, and it stops after a batch in which it settles none.
So it does not settle such an attempt that comes after 100 or more of them that it does not settle.
The sweep sends no such attempt, because such an attempt is not owed.
But a Retry of the mention (`POST /api/v1/comments/{id}/deliveries`) can send one (`claimCommentDeliveryAttempt`).
A Retry takes the lowest pending attempt of its target when no sender holds that attempt, and it does not test whether a later attempt delivered the comment.
A delivery sweep that finds nothing owed and no superseded attempt makes five reads and sends nothing:
four read pending rows, which the partial indexes `message_deliveries_pending` and `comment_deliveries_pending` hold by `created_at`, and one reads the keyed sends that `request_keys_owed_sends` holds.
A delivery sweep with owed or superseded attempts makes more reads.
The other sweeps of the same maintenance pass make statements of their own.
No event can drive the delivery sweep, since a killed process sends no signal and a stopping one refuses its sends after its lifetime ends.
Order is kept only among the sends that one process queued:
an attempt the sweep resumes, after a crash, a handoff or a full queue, can arrive after later comments.
A session a mention may reach also gets the new comment's own copy on its own topic, as the session route, the claimant, an author or a follower, only by one rule the outbox applies when it publishes (`destinations.leftTo` in `internal/dispatch/outbox/mentions.go`, which the session route and the claimant ask through `destinations.workingSessionHold`, and an author and a follower through `destinations.leftToMention`).
A role route's copy meets that rule only through `suppressesCurrentRoute`.
The forward of a role route's copy to the holder's own topic is decided apart from that rule (`resolveRoleHolders`, `roleCopyWaitsForAMention`, `holdsTheForwardAsARow`).
The rule is keyed by the one session each attempt counts under (`model.MentionSession`:
the session the attempt is pinned to, else the `<id>` of a `session:<id>` target), and a route equal to the target of a mention whose lookup went unanswered follows that target's attempts, keyed by the target (`suppressesCurrentRoute`).
What the attempt came to decides the copy: sent, live, resumed past the claim lease, abandoned or failed.
While an attempt is resumed, the claim on it decides whether its sender or the sweep acts on it.
`DeliveryTakenStatesSQL` in `internal/dispatch/model` lists the two states in which the listener took the attempt (`sent`, `queued`), which an `in` test on the attempt's state reads.
A predicate over the attempt's row in the same package reads each of the next three (`MentionLiveSQL`, `MentionResumedSQL`, `MentionAbandonedSQL`).
Failed is the state when none of those four holds: each attempt failed, or the key has no attempt (`mentionStateOf`).
Live, resumed and abandoned use the lease the sweep waits before it sends (`DeliveryClaimLapse`).
A copy held back for a resumed mention is a `comment_fallback_copies` row, except a role route's forward that no one key stands for:
that forward waits in the event's list while the attempt is younger than two claim leases (`unnamedForwardBound`), and it is a row only past that bound.
The outbox's fallback pass publishes a row to its one destination only once every attempt of its key failed or its key has no attempt, and never writes the event's own row.
It forwards a row on a role's topic to the role's holder instead.
It keeps the row's copy on the role's kept lane when the role has no claim or its holder is gone, where a claim can name the role.
When the holder is unresponsive, nothing dates the holder, or the read of the role fails, the row stays pending, counts an attempt and backs off.
It settles the row unsent where there is nothing to send:
the holder is the event's own actor, or no claim can name the role (`fallbackRoleForward`, `forwardOf`).
`publishFallbackCopies` in `internal/dispatch/outbox/mentions.go` is the protocol's one description.
The copy on the own topic of a session with a failed (or abandoned) attempt carries that attempt's mention dedupe key, `agent.<session>.<comment>:<target>:<the mention's mode>`, in place of `dispatch-<event id>`, which stays its event id.
The key is `contracts.AgentSendDedupeKey` of `model.CommentMentionIdempotencyKey`, the lowest failed target's when the session has several.
A row the fallback pass publishes to its own topic carries the key of a failed (or abandoned) attempt of the row's key that names a session (`fallbackKeys`, `targetFallbackKeys`), and `dispatch-<event id>` where its key has no such attempt.
For a row keyed by a target, that is the attempt of the lowest session whose attempt of that target failed.
The mode in the key is the one the comment recorded on the mention, so every attempt of one mention sends under that one key, and the outbox reads an attempt's own mode only where no mention row exists.
Every other destination on a session's own topic carries `dispatch-<event id>`, and a role route's forward carries the key that the rule at the end of this paragraph chooses.
So a send the killed process had handed the listener before it died, whose resend then fails for good (the listener down after the restart), is not shown twice while the host still holds its key:
the host drops a frame whose named dedupe key it claimed within 72 hours and still holds, and the stream, whose MsgId is the dedupe key and the subject, also drops a second message with that key on that subject within its 72-hour duplicate window.
The host holds at most 250,000 keys and forgets the oldest first (`DELIVERY_DEDUPE_KEY_LIMIT` in `packages/envoy-client/src/delivery.ts`).
A session no mention reached never claimed the key and is shown the copy.
An unanswered `role:X` mention names no session until its sender pins one.
A `role:X` route names a session in the event (`suppressed_route_session_id`) only when its lookup found the holder and a mention names that session (`routeSuppression`).
Otherwise it names no session.
The outbox reads the role's holder itself (`resolveUnpinnedRoleMentions`), and it holds that session's copies while the mention is live.
A session can still get both copies where the outbox and the sender read different holders, or where the outbox names no holder and the session is an author, a follower or a document's author of the comment's thread.
A role route's forward to the holder carries the key of the holder's own settled mention of the comment where one exists (`roleFallbackKey`).
Else, where the comment's unpinned attempts that still owe a send target one role, it carries the key that mention carries at the holder (`unpinnedRoleMentions.keyFor`).
Else it carries the copy's own key with `envoy.role.forward.` before it, unless that key is already the holder's own agent send key (`contracts.RoleForwardDedupeKey`).
Where the unpinned attempts that still owe a send target two or more roles, one key cannot stand for them, and the forward can first wait for those mentions (`roleCopyWaitsForAMention`, `unnamedForwardBound`).
An agent view (`live_agent.go`, `agent_stream.go`) queues at most 8 MiB of frames (`agentStreamBufferBytes`).
When a frame would take the queue past that, the queue drops the frames that wait in it and takes no more frames (`push`).
At its next end check (`endedBy`), the view finds the reason `behind`, and it sends an `ended` frame with that reason unless the socket or the subscription ends first.
A page that stops reading also meets the socket's own bounds.
The writer's 10 s write deadline (`liveSocketWriteWait`) ends the socket.
The socket's queue holds at most 16 frames, the hub's frames and the socket's own refusals (`liveSocketQueue`), and its stream holds at most 64 frames (`liveSocketStream`).
The writer also holds the frame that it writes, and it can keep one stream frame aside while a hub frame waits (`taken`).
The agent view's 8 MiB counts each frame from the moment that the queue takes it.
The view takes all the waiting frames as one batch (`take`), and it stops counting that batch (`release`) only after its loop finishes every frame of the batch:
it hands each valid JSON frame to the stream (`SendWait`) and skips any frame that is not valid JSON.
So a session that produces fast enough can fill the 8 MiB before the write deadline ends the socket.
While the page reads nothing, the stream can stay full, and the view can then wait in `SendWait` with part of a batch, or its `ended` frame, not sent.
If the write deadline ends the socket first, the view ends with no `ended` frame (`errLiveSocketClosed`).

It also runs the suggestion outcome sweep (`RunSuggestionOutcomeSweep`), which judges whether a write's `advice.suggestions` were acted on or overridden:
a woken loop (`duty.RunWoken`, with no lease:
each page holds the `suggestion_outcome_cursor` row `for update`, which serialises two processes) on `dispatch_events`, passes at least a minute apart.
The first pass on a database judges every pending suggestion.
Each later pass pages the events after its cursor (`suggestion_outcome_cursor`) and at or below the safe horizon of the server's one `events.Horizon`, which the server hands it (`Background.EventHorizon`) and which the live event feed reads through too, and the suggestions not yet swept (`write_suggestions.swept`).
From that page, `readSuggestionPage` keeps the events before the first one younger than the settle time (one minute, `suggestionOutcomeSchedule.settle`) and the unswept suggestions at least that old.
The pass judges the pending ones among those unswept suggestions and the pending suggestions at least that old that those kept events touch (`touchedSuggestions`) against every event committed when it runs, so its work follows what changed rather than how many suggestions are still pending, and its cursor never passes an event that could still commit.
The maintenance sweep (`RunMaintenanceSweep`) deletes the Idempotency-Keys and the spent DPoP proofs past their windows, ends the answer runs past their window and deletes the runs past their TTL (`sweepGoingRequests`), and then runs the delivery sweep it is given (`resumeDeliveries`;
`delivery_sweep.go` holds what that sweep settles and sends).
It is a timer of its own, once a minute across the processes under lease `suggestion-outcomes`, because no commit announces any of that work.

A write route's transaction runs in two phases.
Its read phase holds no transaction id while no earlier build is in the fleet (`dispatch-store` says what such a build adds):
it takes the owner's advisory lock before it reads what the write decides on (`requireOpenOwner[Status]` and `lockIssueOwners`, through `store.LockOwnerAndRead` and `LockOwnersAndRead`, or `store.LockOwner` and `LockOwners`, after which a writer such as `claimWrite` sends the read that the lock guards in a round trip of its own), reads that in the statements after that lock - never in the lock's own statement, whose READ COMMITTED snapshot is taken before the wait and would miss a close committed meanwhile - and does all its document work through `Docs.Join` and its write advice (`writeAdvice`, which counts the counted event the write is about to append).
Under the lock order, `dispatch-store` names routes that read or take another lock before their owner lock, or lock a row before their first write, among them the delivery-attempt routes and the reads of which owner to lock.
A joined route queues most of its writes on the ledger in the order it makes them (`docs.Ledger.Queue`, which `api/write_queue.go`'s `queueExec`, `queueEvent`, `queueStampedEvent`, `queueLoggedEvent`, `queueNewAskReferences`, `queueEditedReferences`, `queueItemReferences`, `queueEditedItemReferences` and `queueReplacement` queue on).
Its inline writes include the ones this paragraph names and, in a rebuild of a closed issue's document, the row that records that the document owes a settlement (`doc_settlements_pending`, `docs.Service.RebuildDocument`).
`ledger.Commit` sends the queued writes as one pipelined batch, the write phase (`store.WriteBatch`), when their arguments come to 16 MiB or less, as `argumentBytes` counts them (`sendBound`):
Postgres runs every statement back to back and the route waits on the batch once.
A larger write phase of two or more statements goes as several batches, one after the other, and a statement whose own arguments pass that bound is a batch of its own.
Within one batch, no statement's result is read in Go before a later statement is sent.
A value that a later statement of the write phase needs is read in that statement's own SQL.
For example, an event's stamp names the event's id as the events id sequence's `currval` (`store.LatestEventID`), and an event's insert takes its sequence from its owner row's `last_seq` and, for `issue.closed`, the `closed_at` that the close stamped earlier in the write phase (`events.Broker.QueueAppend`).
What the response needs (the appended event) is filled by the statement's callback after the batch has run.
After the write phase, `Commit` runs each step registered with `docs.Ledger.AfterWrites` as a batch of its own, which uses what the write phase's callbacks read:
the keyed status-change step is one (`queueStatusChangeStep`).
The first failing statement or refusing callback (a guarded update's `ALREADY_ACTIONED`) stops the write phase.
`Commit` adds nothing to that error.
A refusing callback's error comes back as the callback gave it.
A failing statement's error comes back with the name it was queued under in front of it, where it was queued under one (`store.WriteBatch.Queue`).
A caller still tells a typed error apart with `errors.Is` and `errors.As` (`docs.Ledger.runQueue`).
The issue create and the issue patch join a ledger for their document work (the create's spec;
a close's withdrawal of the issue's open asks, or a reopen's restoration of asks that a close withdrew) but make most of their own row writes inline, before the ledger's batch, because their results steer the route:
the create's `update projects`, whose number it checks, its issue insert, which goes in one batch with the graph nodes of the issue and its spec (`store.RunWrite`), its blocker, component and spec-artifact inserts, the external-link insert whose conflict answers with the issue already linked, its advances (`writeIssueAdvances`), and the `near_copy_checks` row of a near copy let in because its refusal's row could not be confirmed (`writeNearCopyCheck`), which admits no create when it cannot land;
the patch's issue update, claim release, components, blockers, advances and design gates (`writeDesignGates`), whose refusals (among them a component or blocker refusal, a priority that is gone) it answers.
The patch's read phase also reads the owners of every external link the patch names, in one statement (`refuseTakenExternalLinks`), and refuses there, in request order, a URL that is not an absolute HTTP(S) URL (`400 INVALID_URL`) and a URL that another issue holds or that the patch names twice (`409 EXTERNAL_LINK_TAKEN`), before any check its write phase makes.
Its write phase then writes the links in one batch of their own (`writeExternalLinks`):
the delete of the links the issue held and one insert of every link the patch names, whose unique violation answers a URL that another issue took since the read;
the insert takes the links in the order of their URLs, so two patches naming the same new URLs wait on each other in no cycle, and the later one is answered `409 EXTERNAL_LINK_TAKEN` rather than ended with a deadlock.
They stay off the ledger's batch because the issue the patch reads back before `Commit` holds them.
Some of their row writes go on the ledger instead.
Among them are a close's second stamp of `closed_at`, right before its status event, and the create's statement that names `issue.created` as the cause of its issue's and spec's graph rows (`graphstore.QueueCaused`).
Each reads, does its document work and advises before that first inline write (`writeAdviceBefore`), reads the row back after it for its event, and queues every event, with its documents' writes, on the ledger, which `Commit` sends after the inline writes.
The create's other `near_copy_checks` rows are written in no transaction of the create's:
a refusal's is a statement of its own before the create's transaction opens (`recordNearCopyRefusal`), and a create's is written after its commit (`recordNearCopyCheck`).
The claim (`claimWrite`, `api/issue_claim.go`) has no document work and joins no ledger:
it reads before its first write and sends its update and its event as one batch of its own (`store.RunWrite`).
Where a status change's finish (`statusChangeRun.finish`) leaves a comment, it joins a ledger for that comment, and it writes the finished mark of the request's key, where the request has one, inline before `Commit` (`markStatusChangeFinished`).
Message create sends these writes as one batch of its own (`store.RunWrite`):
the lock of a parent whose block its reply names, that parent's owed block index, the message's graph node (`graphstore.QueueNodes`), its insert, its request-key recovery point where the request has a key, its own index, its event, the statement that names the event as the node's cause (`graphstore.QueueCaused`), and a targeted message's first delivery attempt.
An issue message's batch also carries its references and its event's stamp, which a direct message does not write.
An issue message's edit and delete (`editMessage`, `deleteMessage`, `api/message_corrections.go`) have no document work either and send theirs the same way, as one batch of their own:
the edit the body it replaces (`post_body_history`), its update, its index and references and its event with its stamp;
the delete the body it clears, the update that clears it, the index of its empty body and the tombstone of its blocks' excerpts and windows (`clearDeletedPostBody`, `refs.TombstoneItem`), the settle of its pending sends, their receipts, and its event with its stamp.
A comment's delete (`deleteComment`, `api/comment_delete.go`) is a joined route and queues the same clear and settle on its ledger, beside its document's writes.
Each delete reads its answer, the post's delivery attempts among it, in the read phase, and sets in it the attempts its settle leaves failed:
the settle's callback refuses a count other than the one that read found (`queueDeletedPostSettlement`).
The results write (`POST /api/v1/issues/{key}/results`, `api/results.go`) sends its transaction's two writes one after the other, each in a round trip of its own:
first the batch that appends `result.recorded` (`appendEvent`), then the `check_results` insert.
Its read phase is bounded as well as xid-free:
it resolves the check and reads the block's attributes out of the live Verification document before its transaction opens, takes the two issues' owner locks, and under them judges those attributes by the version and digest `document_blocks` holds for the block rather than reading a document while it holds a lock (`recordResultWithFreshWords`, this route's `resolveThenLock` cycle, and `indexedCheckBlock`);
either of that pair moving gives the locks back, reads the attributes again with nothing held and takes the locks once more over the pair that read was made against, and a check reworded at every attempt (`resolutionAttempts`, two) is `409 CHECK_CONTENDED` with nothing written, carrying `Retry-After: 1`, the shortest whole second that HTTP can ask for (`checkContendedRetryAfter`).
A comment's or an issue message's write indexes its blocks and the mentions each holds beside its own references:
the index is planned in the read phase against what the item's block index holds and queued with that reconciliation (`queueItemReferences`, `queueEditedItemReferences`, `refs.ReadItemIndex`, `refs.PlanItemIndex`), and a block a reply names is read there too, with the index its parent owes (`planReplyBlock`, `refs.PlanItemIfOwed`).
The same write phase carries those statements, except in the two delivery replies:
each of them writes the parent's owed index at once (`refs.ItemRepair.Write`) and sends the reply's own index as a batch of its own.
`putThreadRead` takes the thread owner's lock exclusively (`store.LockOwnerAndRead`), so a thread mark waits for a writer in its read phase rather than race that writer's trigger;
a mark that moves the caller's row then takes the lock of the project its event names before its update, so it waits for that lock holding no transaction id too.
The Inbox's Mark all read and its dismissal take their owners in shared mode, and the thread mark is ordered against them by that owner alone (`markInboxReadThreads`, `api/inbox_read.go`).
The read phase still holds its pooled connection, idle in transaction.

An access token the secrets broker issued is the one credential that proves a session of its own (`broker_token.go`), and it names either the person it acts for or a service:
the fleet of a machine nobody has signed in on, the service of a read entry, the account of an exchange account entry that names no person, or a job's identity as its job entry lists it (a pod's service account, a workflow as `<repository>/<workflow path>@<ref>`, or a Google account).
`brokerTokenActor` carries the token's project scope and list on the credential (`model.Credential.ProjectScope`, `Projects`).
`writeNeedsASignedInPerson` (`project_scope.go`) lets a broker credential that names a service and no person write only under the project scope `named` or `public`:
the two shapes of a job's token, and under `named` an account entry's token that names no person (`<service account>==`), whose service is the account.
Dispatch records such a write under its session and its service and no person (`model.Actor.Service`).
The check refuses each other such write that reaches it `403 SIGN_IN_REQUIRED` naming `agent-secrets login`.
A gate further out can refuse such a write first:
`refuseLimitedToken` answers a read entry's token `403 READ_ONLY_TOKEN`, and the scope gate (`gateRouteScopes`) answers `403 OAUTH_SCOPE_REQUIRED` on a route that needs a scope the token does not hold.
The rule names the scopes that write, so it fails closed: the one other scope that reaches it today is `person`, a machine's token that names no person.
Such a token is refused on every route that is not a GET, since nobody signed in on that machine and no job entry lists it.
The check's decision is one function, `signInRequired`, which `whoami` answers as `sign_in_required`, so a client reads the decision rather than guessing it from the owner and the service.
Among the checks that `Register` puts around every route that is not a GET are three of `project_scope.go`, the project scope check, the session scope check and the sign-in check, and `refuseChangedLogin` outside them.
`writeNeedsASignedInPerson` is the outermost of those three, so a machine's caller is told it may write nothing at all rather than which session the write it tried belongs to.
The project check has nothing to tell it, since such a token names no project.
`refuseChangedLogin` answers `409 LOGIN_CHANGED` to a write whose caller resolves to someone other than the person its `Dispatch-Login` header names.
A job's token and an account entry's token naming no person hold no OAuth scope.
So a row whose declaration gives `person` or `approve` refuses them at the scope gate.
Where a call needs `person` but its row declares no scope, its handler refuses them.
Such calls include `GET /api/v1/issues?pinned=true` (`actingPerson`), a reword of another session's ask (`editAsk`, `403 NOT_AUTHOR`) and a follow for another session (`followerActor`, `403 FOLLOWER_FORBIDDEN`).
The agent view of `GET /ws/live`, a socket that `register` mounts beside the route table, refuses them too (`startAgentView`).
`GET /api/v1/whoami` answers a job's token with no owner, its service, its project for `named` and null for `public`, and `project_scope` `named` or `public`.
Whoami answers a machine's token `project_scope` `person`, and leaves the field out for every credential the broker did not issue.
The credential-relay rows (`credential_requests.go`) carry the person's own sign-ins beside their machine logins
— `GET /api/v1/signins` and `POST /api/v1/signins/{id}/revoke`, each naming the person from Dispatch's own session, so nobody reaches another's
— and `GET /api/v1/credentials/capabilities`, which answers `{"machine_code_page": <bool>, "dispatch_sign_in": <bool>}` out of the broker's RFC 8414 metadata.
For a Dispatch with no broker it answers both fields `false` rather than 404, since a 404 would leave the page unable to tell a deployment without a broker from a route it failed to reach.
The pending list `GET /api/v1/credential-requests` also answers such a Dispatch, with `null`, and every other `/api/v1` credential-relay row answers it `404 FEATURE_OFF`.

A read-only token is any credential that holds `read`.
The broker mints one from a read entry (a service and fixed session, no person or project), or narrows a trade that asks for `read` and that it does not refuse.
A narrowed token keeps its identity under `read-named`, `read-person` or `read-none`, and can carry a cut (`as_of`).
`brokerTokenActor` marks `model.Credential.ReadOnly` and `Cut`, and gives the token `person` when it acts for a person under `read-person`.
A read trade drops `approve` even when it narrows a confirmed box sign-in's token.
Personal tokens minted with `read`, alone or beside `person`, go in `agent_read_tokens` so older builds cannot mistake them for writers.
`personalTokenActor` reads the token tables.
Neither token PATCH changes a token to or from `read` (`agent_tokens.go`).

Every GET in both versions has a class, which its own declaration states:
a route file's `routeDecl.Read`, or a routeRow's `routeRow.Read`, in the row's own file (`read_classes.go` says what a class is).
For a read-only caller, a read only records credential use or makes the other writes listed there, a search's record among them (below).
A GET that writes state has a `WriteNote` explaining the write.
`register` refuses a missing or invalid class, and a class on a route that is no GET.
The limited-token gate `refuseLimitedToken` runs ahead of scope, sign-in, idempotency and handler checks on every route of both versions and on `/ws/live`.
It takes the broker's `decideBrokerToken` result or resolves the personal token once (`resolvePersonalToken`).
It answers a read-only token `403 READ_ONLY_TOKEN` on non-reads and `/ws/live`.
It answers one that carries a cut `403 AS_OF_TOKEN_NOT_SERVED` instead on `/ws/live`, and on every read but the two identity reads, `GET /api/v1/whoami` and `GET /api/v2/me`, which name the cut, and the `/api/v1` reads that answer `as_of`, which answer the token as of its cut (below).
It answers a CI run's results token (`model.Credential.ResultsOnly`) `403 RESULTS_ONLY_TOKEN` on every route but the route files that state `ResultsScope`, today `POST /api/v1/projects/{key}/results` alone, so on every `/api/v2` route;
and an approve-only token `403 APPROVE_ONLY_TOKEN` off the approve list, its message naming both versions' routes (`server.approveRefusal`).
`/ws/doc/{room}` accepts only the browser identity that `DISPATCH_IDENTITY` sets, the sign-in cookie, the IAP assertion or a test harness's identity header (`docs.Service.requestActor`), and refuses a read-only broker token with `401`.

The results read, `GET /api/v1/issues/{key}/results` and `GET /api/v2/issues/{key}/checks`, uses the same GitHub reads as a writer at the same moment but writes no `pull_request_heads`, `branch_commits` or event row for the read-only caller.
It reads the writer's claims and settles (`server.commitPulls`), unseen holds and default-branch cache, and overlays the request's own answers on the stored rows (`results_comparison.go`).
The GitHub client's token caches fill, lapsed unseen holds are deleted, and GitHub rate limits are recorded in `github_rate_limits`.

Each results poll can use the installation's GitHub rate limit.
A read that makes R requests every N seconds uses R × 3600 / N per hour against the installation's limit, which `cmd/dispatch/README.md` gives as at least 5,000 REST requests an hour.
While a rate limit is recorded under the installation's own scope and the client can read it, `githubapp.Client.send` sends no request with the installation's token except the rate reading's (`githubapp.Client.ReadPastHold`);
a writer's claim, where it took one, then holds off the commit for five minutes (`delivery.CommitPullReadStaleAfter`), a CI-proved check answers `unread` where it has a head to read, the CI reconcile ends its pass, and the delivery reconcile's reads with the installation's token are refused.
Stop polling or revoke the token or its source sign-in or machine login.
For a read entry or a pod, workflow or Google identity's token, remove the broker entry and wait for expiry.
Dispatch stops serving a read-only broker token at most ten seconds after the broker ends it (`ciphertoken.AffirmativeCacheTTL` after an introspection bounded by `introspectTimeout`; `cmd/dispatch/README.md`).

The original reads—project architecture, issue steps and project plans—keep their class in `/api/v2`.
`GET /api/v2/me`, the successor to `GET /api/v1/whoami`, accepts and reports a cut, as `whoami` does.

Some `/api/v1` read routes answer as of a past time, the cut.
Each GET row's read class also names its `as_of` kind (`readEntry.AsOf`):
`asOfAnswers` for a route that answers what existed at the cut, `asOfCaller` for `GET /api/v1/whoami` and `GET /api/v2/me` alone, and `asOfNoHistory` for every other GET row.
No `/api/v2` row answers `as_of`: `/api/v2` stands at main's freeze, which answered no read at a past time (#4274), so a row that copies a `/api/v1` route's class (`declaredRead`) takes `asOfNoHistory` in place of `asOfAnswers` (`v2AsOf`).
`register` refuses a GET row whose kind is unset.
`asOfGate` (`server.go`), just inside `refuseLimitedToken` and outside the scope gate, the prefix layer and the keyed layer, is the one reader of the query parameter `as_of`, and it wraps the rows of the route table alone, so `GET /ws/live` and `/ws/doc/{room}` read no `as_of`.
A read-only token that carries a cut passes `refuseLimitedToken` only on the two identity reads and on the rows of kind answers, and `asOfGate` reads no `as_of` of it:
a row of kind answers runs under the token's cut, which Dispatch does not compare with `now()`, and an identity read runs as it is.
On a row whose query the decoder reads (`apiRoute.decoded`), `asOfGate` reads no `as_of`.
There the decoder refuses a query that does not parse `400 INVALID_QUERY`, and in a query that parses it refuses an `as_of` `400 QUERY_KEY_UNKNOWN`, as it refuses every key the row does not declare but `session` (`v2Decoder.readQuery`).
For every other caller that sends `as_of` on a row of kind answers, `asOfGate` refuses with `400 INVALID_AS_OF` a query that does not decode, an `as_of` sent more than once, a value `asof.ParseCut` cannot parse, and a cut later than the database's `now()`;
it runs the handler under a cut that is not later than that `now()` (`serveAtCut`, `asof.WithCut`).
On every other row, a write row included, it answers `as_of` with `400 AS_OF_NOT_SERVED`.
When the gate runs the handler at a cut, it records where the cut came from on the request's line (`serveAtCut`, `accesslog.NoteCut`):
`cut=token` for a read-only token's cut and `cut=as_of` for the query's `as_of`, with no `cut` on requests served at no cut, including the token's identity reads.
The handler runs its present statements, or a statement made for a read at a cut (`issueRowStatementAtCut`, `searchAsOfQuery`), and the store binds each of them to the shadows of `internal/dispatch/asof` (`dispatch-store`).
A read made on a context with no cut is not bound: a search at a cut reads the fill's reach that way (`TextVersionsAt`, `asof.WithoutCut`).
A route reads the live document room, the Envoy listener and GitHub at a cut only through a branch of its own.
The route roster is a table, `route_roster`, which keeps only the listener's latest answer, so an issue read at a cut leaves out a route's reach rather than read it (`leaveOutRouteReach`).
Much of the code that answers a route at a cut is in `issue_as_of.go`, `post_as_of.go`, `ask_as_of.go`, `document_as_of.go`, `events_as_of.go`, `results_as_of.go`, `search_as_of.go` and the past-time legs of `search.go`, which the `/api/v1` search handler reaches.
The embedder needs no such branch: a search at a cut embeds its query as a search of the present does (`runSearch`).
The writer of `serveAtCut` (`pastAnswer`, `as_of_answer.go`) puts `Dispatch-As-Of` on each answer, a `2xx` or a `304`, and on no refusal.
It takes each member that a handler names with `leaveOut` out of the encoded body, and names it in `Dispatch-As-Of-Absent`, which an answer that leaves out no member does not carry.
A member that `asof.AbsentFields` does not hold for the route is a programming error (`misnamedAbsent`): it panics in a test.
In a server it is logged, and the writer refuses the answer.
Where the answer's status has not gone out, the writer sends `500 INTERNAL` with none of the handler's body and with no `Dispatch-As-Of` or `Dispatch-As-Of-Absent` header.
Where the handler names the member after the status went out, the writer drops the connection (`pastAnswer.finish`).
A list at a cut (the comment lists, the issue log) reads no kept answer and no validator of metadata, and the issue log reads the page the request names, as at the present.
Its answer is kept under no key and goes out under an ETag (`writePastListAnswer`, `listETag`) that hashes the cut, the bytes that the handler encoded, the `trees` flag, the display-tree parser version (`pmdoc.DisplayTreeVersionNow`) and the build commit (`Deps.BuildCommit`).
A search at a cut that the fill of the keyword index of past text has not reached answers `409 AS_OF_SEARCH_NOT_FILLED` (`writeSearchNotFilled`), with `Dispatch-As-Of-Filled-Through` naming the fill's reach where the fill has reached a time.
`routes()` writes each GET row's sentences about `as_of` into its description from its kind (`asOfDescription`, with the row's `readEntry.AtACut` and `asof.AbsentFields`), but on a row the decoder reads, and each route of kind answers declares `as_of` on its query struct (`routes_shapes.go`) but `GET /api/v1/search`, whose search at a cut a client sends to `GET /api/v1/search/results`.

Each search `runSearch` handles stores one record in `search_records` (`search_record.go`): each search of `GET /api/v1/search` and `GET /api/v1/search/results` (`(*server).search`) and of `GET /api/v2/search-results` (`searchResultsV2`), under its route's path, and each search the answerer makes for an answer run (`goingSearch`), under `answerer`.
`runSearch(ctx, origin, parameters)` takes the search's origin as a parameter of its own (`searchorigin.Origin`: the source, the caller as `accesslog.Caller` reads it off the request's line, and the `User-Agent`, each with every run of bytes that are not UTF-8, and every U+0000, replaced by U+FFFD (`text.StorableReplacement`) and then cut by `accesslog.Clip`, as the trace makes the words storable in `take`, so text a caller sent that a text column cannot store fails no record's insert), so a call that names none does not build, and it refuses the zero origin before any statement and stores no record.
`createGoingRequestFrom` makes the answerer's origin (`searchorigin.ForAnswerRun`) while the asking request is served, before the run leaves for `goDetached`, whose context masks the request's line.
A route makes the record's trace at its handler's entry (`startSearchRecord`), so the record's id exists before the search runs and each of the three answers carries it as the optional `search_id`; `runSearch`, `embedQuery` and the reads after it add to the trace on the context their steps, the statement's shape, the fallback reason and the vector set, and an answerer search's `runSearch` makes a trace of its own.
A meaning statement its bound ended, after which `runMeaningSearchWithFallback` ran its one keyword read, ends its own step `timed_out` there and times that read as the step `keyword_fallback`, and the trace then names the fallback reason `meaning_timeout` and no vector set, whether the read's hits answer `200` or `503 SEARCH_TIMEOUT` follows.
A request refused before `runSearch` takes it, a `400` of its parameters or `409 AS_OF_SEARCH_NOT_FILLED`, stores none.
The record is stored once the handler has written its answer, with the status it wrote (`searchStatusWriter`, and 499 where the request's line names it, `accesslog.MarkedClosedByClient`), or when `runSearch` returns for the answerer, on `s.detached.goDetached`, under a context detached from the request and from its cut (`asof.WithoutCut`), a hold mark of its own (`store.ForConcurrentWorker`) and `searchRecordStoreTimeout`: no answer waits for it, a cancelled search still stores its record, and a deploy's drain waits for the store.
A store that fails is logged and counted in `envoy_dispatch_search_record_failures_total` (`registerSearchRecordFailures`), and the search answers as it would have.
The three search routes stay reads (`readWritesNothing`, each with `searchRecordWriteNote`), so a read-only token still searches: the record's insert is the ninth of the closed list of writes a read may make (`read_classes.go`), which `readMayWrite` in the read drives admits too.
Each record names the version of its server's search pipeline (`searchPipelineVersion` over `searchPipelineInputs`: the build's commit, the embedder's identity and `refs.EmbeddedTextVersion`), which `register` computes once.

`POST /api/v1/search-records/{id}/opened-hits` and its `/api/v2` path (`search_opened_hits.go`) are one `routeRow` in both versions, auth `authAny`, keyed as every POST is, of write scope `session`:
an opened hit belongs to the caller's own search, which may span every project and whose record names none.
It stores one row of `search_opened_hits` for each request it takes, `{kind, id, rank}` with `rank` the hit's 1-based place in the answer's `results` plus its offset, reading the record `for key share` and inserting in one transaction of `s.begin`, so the keyed layer marks the key committed with the row and the sweep cannot delete the record between the two.
It refuses a search no record has `404 SEARCH_RECORD_NOT_FOUND`, one whose record names another caller kind or id than the caller's, compared as the record clipped them, `403 SEARCH_RECORD_NOT_YOURS`, and a hit the record does not hold at that rank `409 OPENED_HIT_NOT_AT_RANK`, each a condition and a code of its own (`apicode`).
The keyed layer keeps a `4xx` under its key, so the command bar's retry of a hit opened before its search's record was stored sends a new key.
`GET /api/v1/search-records` and `GET /api/v2/search-records` (`search_records_read.go`) are one `routeRow` in both versions with no older `/api/v1` answer, auth `authAny`, a read (`readWritesNothing`) of kind no history (`asOfNoHistory`), `Kind: kindLog` with the position `searched_at,id` (`positionTimeAndID`) read by `after` and `before`, a required window of `from` and `to` on `searched_at` at most 24 hours wide (`searchRecordsWindowFits`, else `400 SEARCH_RECORDS_WINDOW_OVER_24_HOURS`), `limit` 1 to 500 (100 by default) and an exact `total`, which so counts at most one day of records.
Its filters read the record's own columns (`caller_kind`, `client_prefix`, `source`, `keywords_only`, `fallback_reason`, `status`), and `real_callers=true` keeps the real callers' searches by `realCallerSQL`, the one statement of that rule over `realCallerClientPrefixes`, which each item's `real_caller` reads too, so the rule is decided at the read and not at the store.
It binds the reader's viewer (`access.Resolve`, encoded by `access.VisibilityArgument`) into the page's one statement, whose predicate holds each record to the rules that hold every other record (`searchRecordSeenSQL`:
the project rule over the projects its filters name, and over every project of the deployment where its search named more than it keeps;
the open rule for a record of no project;
and the person rule for a caller that names a person, kinds `user`, `token` and a `broker-token` whose writer has neither `serviceLoginPrefix` nor `brokerResultsWriterPrefix`, or the session rule for a session), so a record the reader may not see is neither listed nor counted.
It resolves each listed record's results and opened hits in one batch per kind for the reader (`refs.TargetNodes`) and holds them to the projects the reader sees (`access`), so an item the reader may not see, or one gone since the search, is listed by its rank alone.
`RunMaintenanceSweep` runs `sweepSearchRecords` in each pass beside `sweepGoingRequests`:
one statement deletes the 1,000 oldest records more than 90 days old, their opened hits by cascade.

A person's `agent-secrets login` sign-in trades for a broker token that names its person under the `person` project scope.
Dispatch gives it `person`, plus `approve` if its person confirmed the scope for that box sign-in (`brokerTokenActor`).
Only the person, as Dispatch's human caller, decides whether to give a box sign-in `approve`.
On a broker that serves no approve capability, a box sign-in approves only after its person confirms it as Dispatch's human caller.

On a broker that serves the approve capability, every person's box sign-in can approve, whatever its `approve` column holds.
A sign-in whose person confirmed `approve` sends its reviews and answers straight to Dispatch.
Every other sign-in approves through Cipher's proxy (`grantApprove`), as before.
A broker serves the capability when its profiles file holds a `dpop` block named `DISPATCH_APPROVE_TOKEN` (`approveCapabilityOf` in `packages/envoy/cmd/cipherd/approve.go`).

A process that copies a sign-in's file holds that sign-in's `approve` where the person granted it.
With it, the process reviews documents, answers approval asks, settles decision blocks, and keeps blocks.
It also revokes the person's credential grants, machine logins, sign-ins and personal tokens.
On a broker that serves no approve capability, such a process creates or approves no credential, since such a credential would outlive the sign-in's revoke.

The exception: on a broker that serves the approve capability, `grantApprove`'s approve-only token reaches the machine-login and `dispatch login` decision routes, as before.
There, such a process can approve a machine login or a `dispatch login` sign-in.

The secrets broker spends the approve-only token through its proxy and never releases it to the box (`model.Credential.ApproveOnly`).
Dispatch gives the token `person` and `approve`, not `p0`.
`approve_policy.go` holds the token to the approve list (`approveList`): the `/api/v1` routes whose declarations state `ApproveOnly` and their `/api/v2` successors.
On a successor that takes several operations by `state`, the list names which states the token may set.
`applyApprovePolicy` compiles the list once as `routes` builds the table.
It refuses a table the list does not map onto.
The rows carry the result (`ApproveOnly`, `ApproveStates`, `ApproveApprovalAsks`).
The approve-only token cannot answer an ask that is not an approval request (`approveOnlyAnswerRefusal`).
For a keyed request, `gateApproveOnlyAskAnswer` refuses it before the keyed layer looks the key up, claims it or replays its answer.
A trade narrowed to reading retains `person` for its person, but not `approve`, and records no review.

`POST /api/v1/artifacts/{id}/reviews` takes `{state, reason?, actor?}` and records the version the open approval request names, or the latest settled version if no request is open.
The web app calls that route.
`POST /api/v1/artifacts/{id}/versions/{number}/reviews` takes the same body, and `{number}` is the version the caller read.
If the review would record another version, the route answers `409 REVIEW_VERSION_MOVED` and names that version before it answers the request or writes anything.
A `{number}` that is not an integer from 1 is `400 INVALID_REVIEW`.
The guard is a route rather than a body member because both routes read their body through `decodeJSON`, which ignores a member that the body's type does not declare.
A build without the route answers no route rather than recording a version it chooses.
Of the two, `dispatch review` sends only the versioned route.
The going catalogue (`going_catalogue.go`) gives `dispatch_review` no row, so the loop that proposes operations on the graph never proposes an approval in a person's name.
Both `/api/v1` review routes stay in `goingMutatingRoutesWithNoTool`.
The browser and a personal token whose owner gave it `approve` can also record a person's review.

An issue with no priority of its own takes the priority of the nearest issue above it that has one, in any project and within `refs.IssueDepthCap` links.
Each issue row that the handlers answer with the issue's own `priority`, the issue read among them, also carries the priority that the issue works at as `resolved_priority`, with the key of the issue above it that this priority comes from as `priority_from`.
`issueRowStatement` splices in `refs.IssuePriorityTerms`, the listing's page (`issueListingQuery`) reads the priority off its shared `refs.IssueChainTerm` walk through `refs.IssuePriorityTermsOn`, and the listing's `priority` filter climbs from `priority_candidates` through `refs.IssuePriorityTermsOver` (`issuePriorityFilterTermsOver`, over the project arm of each version's listing:
`issuePriorityFilterTerms` for `/api/v1`'s and `issuePriorityFilterTermsV2` for `/api/v2`'s), so the rows a filter keeps and what they read agree.
Both fields are always written, null where there is none, because the Legion daemon reads an absent `resolved_priority` as a Dispatch that resolves none.
The Inbox's order and its Mark all read, the replies' rows, the open asks' order, the Legion board and the architecture tree read the resolved priority.
On the delivery timeline, a pull request's priority label and facet read it through `refs.IssuePriorityTerms` (`deliveryIssueFacts`).
The unowned P0 list and the live marks read the open P0 issues through `dispatch-delivery`'s descent from the issues whose own priority is 0 (`delivery.ListUnownedP0`, `delivery.OpenP0Keys`).
A write of an issue's own priority or of its parent that moves what the issue passes down appends one quiet `issue.updated` on each issue under it that takes its priority from it, in the write's transaction and with the writer as its actor (`queueInheritedPriorityEvents`, `issue_patch.go`).
Its `changed` names `resolved_priority`, `priority_from` or both, and nothing else, which is what `events.Quiet` reads.
Every `PATCH` that names a priority or a parent, each step of a status change that unlinks a child, and every create under a parent take the deployment's dependency lock before any owner lock (`lockIssueDependencyWrite`), so two such writes run one after the other.
Under that lock the write reads the issues under it that take their priority from it (`refs.IssueInheritingDescendantRows`), and it takes their owner locks in its one lock call, so the transaction holds the owner of every event it appends before its first append.
A write that moves nothing the issue passes down reads and locks none of them:
under that lock it reads what it moves once (`readPriorityMove`, `p0_scope.go`), and the descendants it reads, the `changed` of their events and the check of its move or clear all follow from that one read.
A close from a credential without `p0` that names priority 0, clears the own priority or names a parent also reads the move once before that lock, on the pool (`refuseP0BeforeSettlement`).

The OAuth scope `p0` opens no route: it lets a write make work P0.
A priority of 0 on `POST /api/v2/issues` and `PATCH /api/v2/issues/{key}`, and on the same routes under `/api/v1`, needs it when the write makes the issue's own priority 0, from none or from another value.
A move under another parent and a clear of the issue's own priority need it where the issue, or an issue under it that takes its priority from it, goes from a resolved priority of 1 to 3, or none, to 0.
A new issue with no priority of its own under a parent that reads P0 needs it too, unless the writer's session is the session of that parent's own `architect` row of `issue_role_holders`.
While the parent's project's proven-sessions setting is on, that session counts only on a credential that proves it (`model.Actor.Proven`).
A move that sets no parent and the `unlink_children` of a status change need no `p0`, since a detach makes no issue P0.
A write that keeps the issue's own priority at 0, a write that lowers it, a priority from 1 to 3, and a move that leaves each resolved priority as it was need no `p0`.
`p0_scope.go` holds the rules: `refuseP0WithoutScope` and `refuseNewChildP0WithoutScope` for create, and `decidePatchP0` for patch.
The rule of a move or a clear decides on the written issue alone and reads no issue under it:
each issue under it that takes its priority from it resolves to what the issue passes down, so it goes to P0 exactly when the issue does.
The rule of a move or a clear reads the chain above the written issue whole, and the rule of a new issue reads the chain from its parent up whole, with no filter of what the writer can see.
Where a credential that names one project does not cover the parent (`access.CredentialCovers`), the rule of a new issue refuses nothing.
The create's reads of the parent refuse the write with the answer of a parent that does not exist:
first on the pool, before the rule and the near-copy gate (`foreignDependencyTargets`), then in its transaction at the lock step (`lockIssueDependencyWrite`), and last under the locks (`readCreateParent`).
The create asks `refuseP0WithoutScope` after it parses the priority and before the near-copy gate.
It asks `refuseNewChildP0WithoutScope` on the pool before the near-copy gate, and again in its transaction after the dependency lock, where the rule decides.
`writeIssue` calls `decidePatchP0` after it reads the issue under the owner's lock, before the other refusals that read the loaded issue.
A close that names priority 0, clears the own priority or names a parent first checks the same rules on the pool (`refuseP0BeforeSettlement`).
A refusal there leaves the issue's documents and asks unchanged.
A close whose priorities move between that read and the owner's lock can settle the documents and is then refused under the lock, as a close `judgeSpecWriter` refuses can be.
If no exception applies, Dispatch refuses a credential without `p0` with `403 OAUTH_SCOPE_REQUIRED` and `WWW-Authenticate: Bearer error="insufficient_scope", scope="p0"` (`missingScopeError`).
The refused write's transaction changes no issue field or event.
The controller of the written issue's project can make work P0 without the `p0` scope.
Dispatch checks that the broker credential proves the registered controller session, independent of `proven_sessions`.
An issue create reads the binding under the project owner lock, which also orders publications.
An issue patch reads it without a row lock and locks it again at the start of the write phase if it used the controller exception.
If the binding no longer matches, the write returns the same `403 OAUTH_SCOPE_REQUIRED` as a caller without the exception.
The primary issue event (`issue.created`, `issue.updated`, or `issue.closed`) includes `p0_role: "controller"` only when the write used that authority.
The controller registration is separate from the issue's role holders.
Only a broker credential for the project's own Legion daemon with `legion-status` can publish its controller.
The `PUT /api/v1/projects/{key}/controller` body carries `session` and a non-negative integer `revision`.
Dispatch keeps the highest accepted revision under the project lock.
A delayed lower revision returns the current record and changes neither the session nor its audit record.
A project writer can clear the session without a revision or a daemon credential.
A clear keeps the highest accepted revision.
Both `GET` and `PUT` return the stored session, time and revision.
A browser sign-in holds `p0` with `person` and `approve` (`model.Scopes`), and a personal token holds it only where its maker gave it, at the mint or at a later change of its scopes, and may hold it alone.
A mint whose body has `"scopes": []` gives a token that holds no scope.
A mint whose body names no `scopes` member, or `null`, gives every scope its maker holds but `p0` (`callerScopes`).
A server of the release before copies its caller's whole set into such a mint, so while the release rolls a token that holds `p0` can mint another holding `p0` without naming it;
no credential gets a scope its maker does not hold, and the window ends with the last server of the release before.
`tokenScopes` refuses a `p0` that the caller does not hold as `403 OAUTH_SCOPE_REQUIRED`, also in a set that changes a token that holds `p0` already.
From a caller that holds `p0`, it refuses `read` beside `p0` as `400 TOKEN_SCOPES_INPUT`.
A Dispatch sign-in's broker-issued token holds `p0` only where its person ticked it for that sign-in (`brokerTokenActor` reads the consented set, `ciphertoken.Caller.Consented`);
no other broker-issued token, and no shared token or service-account token, holds `p0`.

A whole-document upload can say which version it replaces.
`artifacts.go` reads `precondition` from the JSON body and from the multipart form field of that name, holds it to the document token alone (`docs.ValidateUploadPrecondition`) before anything is written, and hands it to `docs.WriteDocumentText`, which gives it to `docs.Service.ReplaceText`, which checks it under the write's own locks;
a token behind the live document is refused `409 PRECONDITION_FAILED` carrying the live token, `current.version` — the version this route has already counted, the next number less one
— and the sentence naming `dispatch doc-read` and the field the token goes in (no flag of a command, since a caller may have sent its token straight to the route from a client whose `dispatch artifact` has no flag for one), and nothing is written.
A replacement that names no token at all is taken unchecked, because a `dispatch` client built before `dispatch artifact` took its `precondition` argument has no way to name one:
`ReplaceText` checks a token only where one is named, and `artifacts.go` counts each such replacement it commits on `/metrics` (`envoy_dispatch_document_replacements_unguarded_total`, no label) and logs it at INFO with the artifact and the document, and no caller or request header, since the access log's line for the same request names the caller and its User-Agent (`noteUnguardedReplacement`).
The refusal of a missing token comes back in a later change, once every deployed client sends the token.
A document whose live tree is outside the Proof schema names no token by design, since it renders no markdown and has no token for anybody to name, and the upload is the only way to repair it; one that names a token is refused.
A file's or an image's version has a token too, `sha256:` and the SHA-256 of its bytes (`model.FileVersionToken`), which every read that lists version rows states as each version's `token` (`versions[].token` in `/api/v1`, `items[].token` in `/api/v2`'s list of versions) where the artifact is a file or an image (`model.StateFileTokens`, from the row's `sha256`, called where each read knows the artifact's kind, so a document's version never carries one whatever its row holds) and `dispatch doc-read` prints;
a version stored with no hash carries none, and two versions stored with a hash of the same bytes carry the same token, as two documents whose live trees are the same have the same document token.
A first upload under a name whose precondition names a document token is refused `409 PRECONDITION_FAILED` by one statement in `storeArtifact` for both kinds (`uploadNoTokenRefusal`), and for a file before its object too (`refuseUploadBeforeItsObject`).
An upload replacing a file or an image can name its token in the same `precondition`, and `refuseFileBase` refuses any other token with the same `409 PRECONDITION_FAILED` in words naming the artifact's kind (`file`, or `picture` for an image), the standing version's token and number in `current`;
a token for a version stored with no hash is refused as a first upload's is.
Where a file store holds the files, it checks the token twice:
from the pool before the upload's object is written to the file store (`putUploadedFile`, the version read by `newestFileVersion`), so an upload refused there writes no object, and in the upload's transaction against the versions that transaction loaded with the artifact, which decides and reads nothing more.
That transaction holds the owner's lock, except for an upload to an agent's conversation, which is no owner and takes the conversation's own advisory lock instead (`lockAgentArtifacts`).
With no file store, only the check in the transaction runs.
An upload the first check passed and the second refuses, because another upload replaced the version between the two, leaves its object in the file store, as the transaction's other refusals of an upload that `putUploadedFile` passed can.
No row names that object unless another version holds the same bytes, since the file store keys an object by the bytes' hash and nothing deletes an object.
A file replaced naming no token is taken unchecked and counted on its own counter (`envoy_dispatch_file_replacements_unguarded_total`, `noteUnguardedFileReplacement`), so the refusal of a missing token can cover files too once every client, the dashboard's upload included, sends one.
While a fleet rolls onto this build, or rolls back past it, a token one process stated can reach a process of the build before it, which refuses any token on a file `400 INVALID_PRECONDITION` and writes nothing;
the same upload sent again, with no Idempotency-Key or under a new one, is taken once it reaches a process of this build.

An upload creates a new document's row through `docs.QueueNewArtifact`, under `docs.LockProjectArtifacts` for a project's own document, and writes its whole text through `docs.WriteDocumentText`, the same write `docs.CreateDocument` makes without a request.
`docs.QueueNewArtifact` also writes the new document's graph node, except where the document's reference key is longer than the graph store's address bound (`graphstore.MaxAddressBytes`, 1,024 bytes), which a new artifact's key may pass (`maxNewArtifactKeyBytes`, 2,692 bytes).

Both JSON fields a multipart upload carries, its `actor` and its `precondition`, are read as the JSON body is read (`api.multipartJSONField`): a member no field of the object names is ignored and logged at debug with the route (`logUndeclaredMembers`), so one build of a fleet takes an upload another build's member rides in.
What a misspelled key cannot do is pass as the key it misspells: a precondition left naming nothing is refused `400 INVALID_PRECONDITION` by its own shape check, in a form field as in a body, and that upload writes nothing.

A question opened on an issue through the ask route (`createAskFor`) carries the review that the issue's specification holds as the question's own write leaves it (`standing_review_advice.go`'s `standingReview`), read in a savepoint of its own under a 500 ms statement timeout and reported beside the related-item check the same write answers with.
An ask block that a document edit adds carries no such review.
Each bounded document report — this one, the superseded approval and the moved approval request
— reads the table in a savepoint of its own through one helper (`adviceSavepoint`), which sets that timeout.
The superseded approval opens none where its write's ledger holds a queued review, which it reports with no read.
A failed read of one of these document reports costs at most that report and never another document report, and it is logged where it happens (`logAdviceError`).
A failed read of the write advice costs the standing review too, since the ask route reads the standing review only where it has the advice to report it in (`openAsk`).
A failed read of the design gates costs only the superseded approval's `design_gates` list.
The standing review is reported only where it is a person's own review
— an actor of kind `user` with no agent named beside them
— pinned to the version the document is at now, so a review of an older version, a plan review and a review an agent wrote under a person's scope each report nothing, as do a question on a project document and a read that failed: the question is written either way.
A review `dispatch review` records is one of those.
The command uses a personal token with `approve`, a confirmed box sign-in's token, or the approve-only token the secrets broker spends through its proxy.
`actingPerson` records the personal token or the session the broker token proved in the review's `act`.
`standingSpecReview` drops that review, whoever typed the command.
The advice says the person reviewed that version, and Dispatch cannot tell a person's own command from an agent's under the same scope.
A false line is worse than none, and the advice refuses nothing either way.
A review Dispatch carried forward to that version carries `carried_from_version`, the version its carry reason gives, so it tells a carried review from one the person gave;
the sentence is parsed where it is written (`docs.CarriedFromVersion`).
A person's own review carries the field too if its reason starts with Dispatch's carry sentence (`docs.CarriedReviewReasonPrefix`), a version number and a colon, since no route refuses such a reason.
Its stored reason, which is Dispatch's own carry sentence, is left out: a reader printing it would quote Dispatch back to the sender as the reviewer's words.
The review is about the document rather than the words of the question, so it holds for a question worded in any way;
the suggestions beside it are the ones that depend on the words.

A broker token carries a list of projects (`ciphertoken.Caller.Projects`).
A token sets `Actor.Project`, the project the credential names, when it names one project under the named project scope, or when it is a results token that names one project (`brokerTokenActor`).
A named token names one project when it comes from an operator's entry that names a person and a project, from a restricted member's machine login, or from a job's entry that names one project;
the project check judges a job's named token as it judges a person's named token for that project.
A results token names the one project whose results it writes.
For a token that names a project, `access.CredentialCovers` is asked about the project of the object that a write of the class `scopeProject` addresses.
`project_scope.go` asks it about the object that the write's path names, before the handler runs (`withinProjectScope`).
Some handlers ask it themselves about a project that the path does not name, such as the issue create's project and a parent or a `blocked_by` target (`issue_create.go`, `foreignDependencyTargets`).
A write of the class `scopeSession` belongs to the calling session, and `withinProjectScope` does not ask `access.CredentialCovers` about it.
One such write is a session's reply to a message (`POST /api/v1/messages/{id}/reply`).
The reply takes the issue of the message that it answers, where that message has one, and its handler (`replyMessage`) does not ask `access.CredentialCovers` about the project of that issue.
For a named token that test covers every project but a private one the credential does not name, and no project is private yet, so such a token writes each object of another project that a credential naming no project writes.
For a results token the test covers its own project alone.
A person token's list, the projects its trade named and Dispatch said its person sees, limits no write at this release, so such a token writes wherever its person may, as one naming no project does (`broker_token.go`), and so does a job's `public` token, whose list of private projects the credential carries for a later check and no write check reads yet.
A `read-named` token sets the same `Actor.Project` as the token it narrows, and writes nothing.

The route table (`routes_table.go`, `routes()`, its row types in `routes_versions.go`) declares both versions of the API:
`/api/v2`, from the first `legion-envoy` release that carries pull request #4274, and the deprecated `/api/v1`.
A `routeRow` (in its own row file `route_api_v2_<path>+<method>.go` holding one `declareRow`) names the facts a wrapper reads as a column and is served at `/api/v2` and, unless it says `onlyV2`, at `/api/v1` too, so a later row is served in both by one declaration;
a `/api/v1` route other than a test hook and the rows marked `OfINFRA979`, as it stood when `/api/v2` began, or one another pull request merged into main before `/api/v2`'s change merged (`testdata/v1-only-routes.txt` lists each), is a `routeDecl` in its own route file `route_api_v1_<path>+<method>.go` holding one `declareRoute` (`routes_table.go`), served there alone, and names the `/api/v2` route that answers for it (`Successor`);
a test hook (`TestHook`) is a route file too, on neither list, which names no `Successor` and is served, with `DISPATCH_TEST_HOOKS=1`, at its `/api/v1` path and at `/api/v2/_test/…` (`testHookRoutes`).
A post-freeze `/api/v1` route, one a pull request merged into main after `/api/v2`'s freeze (`67bcd7c7`), is such a route file too, but names no `Successor` until its `/api/v2` route lands:
`testdata/v1-awaiting-v2-routes.txt` lists it beside its line in `testdata/v1-only-routes.txt`, and `TestAwaitingV2RoutesMatchTheAwaitingList` holds that list to exactly the route files, test hooks aside, that name none.
`GET /api/v2` (`route_api_v2+get.go`, `v2_index.go`) lists every `/api/v2` route in the envelope `{items, total, limit, offset}` with what a client reads to call it.
Every `/api/v2` route but the rows marked `OfINFRA979` and the test hooks' reads its query and body through one decoder (`decode_v2.go`), which, in a query that parses, refuses a query key the row does not declare `400 QUERY_KEY_UNKNOWN` before any lookup or write but those that resolve the caller (`readV2Query`).
Such a route answers a list as `page[T]` within the row's bounds;
refuses a log's `after` or `before` that is not of its one position field `400 POSITION_INVALID`;
answers every refusal with a code of the typed list in `api/apicode`, which a string literal does not convert to, one condition taking one code across the table;
answers `404` with an object's own code when its path names an object Dispatch stores that does not exist;
is keyed on every write method, `PUT` and `DELETE` included (`keyedMethod`);
and answers an equal `PUT` from the setter `200` with no write (`putChangesNothing`).
A row served in both versions that is not marked `OfINFRA979` reads its query and body through that decoder at its `/api/v1` path too, and the authority gate holds that path to the row's authorities, so the row answers there as at `/api/v2`, the decoder's refusals included (`apiRoute.decoded`), but each refusal under its `/api/v1` name and status, and `500 INTERNAL` for a code `/api/v1` does not answer (`renderCode`);
only its `PUT` and `DELETE` take no key there, as on every `/api/v1` route.
A `/api/v1` answer that `endAPIV1` (`routes/router.go`) reaches carries `Deprecation` and a `Link`.
The router sets `Link` to `GET /api/v2` before any route runs, which an unknown path's answer, the answer to a method its path's route does not serve, the cookie-origin guard's refusal and the `410` after the end keep.
A mounted route replaces `Link` (`linkSuccessor`, `v1_successor.go`) with one or more `/api/v2` route links:
a post-freeze route links `GET /api/v2` on every answer (`newSuccessorLink`), and a handler whose successor path needs a value not in the request records that value with `successorValue` once resolved.
Some answers are written before `endAPIV1` runs and carry neither `Deprecation` nor `Link`, among them dev sign-in's `421 HOST_MISMATCH` (`requireHost`), the `400 FORWARDED_FOR_INVALID` (`resolveClientAddress`), and the `307` that the mux of `dispatchHandler` (`cmd/dispatch`) gives a path that is not clean, such as `/api/v1//issues`.
`/api/v1` keeps every code it had (`testdata/v1-codes.txt`) but for these changes:
the `Deprecation` and `Link` headers; a `code` on the cookie-origin guard's refusal, `403 ORIGIN_REFUSED`;
`Sunset`, and `410 API_V1_ENDED` once `DISPATCH_API_V1_END` has passed;
the `unsettled` member a document's text read adds (the read names the newest version whose stored markdown equals the markdown it answers, chosen by that markdown once the text is rendered, `versionOfText`, and says `unsettled: true` when no stored version holds it, in both versions of the route);
the handling of an issue's own `repo:` label on `PATCH /api/v1/issues/{key}` and `GET /api/v1/issues`;
the upload and plan-review answers (`400 ARTIFACT_ROLE_NAME`, a Markdown upload onto a file or an image at a role's slug answered `201` where it was `400 ARTIFACT_KIND_MISMATCH`, and `409 NOT_PLAN_DOCUMENT`);
and the changes merged into main since the freeze, `503 SEARCH_COVERAGE_TIMEOUT` among them.

The successor to `POST /api/v1/issues/{key}/status-change` is `PATCH /api/v2/issues/{key}`.
A PATCH that sets `include_children`, `unlink_children`, `include_parent` or `dry_run` to `true` uses the shared status-change planner and the same keyed recovery as the POST;
an option sent as `false` asks for nothing, as the tool's rule reads it (`issueStatusOptionsOf`).
An ordinary PATCH still writes the issue in one transaction.
The status-change form reports committed steps in refusals.

A version read with its blocks (`GET /api/v1/artifacts/{id}/versions/{number}?blocks=true`, `artifactVersionText` in `artifacts.go`) lists each typed block of that version with each attribute that the block holds:
its name, its value and the kind that its type declares (`docs.VersionBlocks`, `pmdoc`'s `typedAttributeValues`).
So it serves a task block's `owner` with its value and the kind `string` (`TestAVersionsBlocksCarryTheOwnerOfATaskBlock`).
`GET /api/v1/schema/blocks` serves the block schema that the process installed, or the embedded manifest where the process installed none (`getBlockSchema` in `schema.go`, `pmdoc.SchemaJSON`).
The embedded manifest is version 13, declares both `owner` and `merges` on `plan_task`, and declares the `plan_role` block, read from version 13 and created from 14 (`TestBlockSchemaRouteServesEmbeddedSchema`).
The store builds the same schema after migrations `20261128205540`, `20261129030553`, `20261129151022` and `20261201075933` (`cmd/dispatch`'s `TestEveryBlockTypeIsASupertagNodeAndValidationReadsIt`).

An issue holds an optional calendar day `due_date` (`YYYY-MM-DD`, `0001-01-01` to `9999-12-31`, or `null`).
`createIssueInput` and `updateIssueInput` hold it as `json.RawMessage`, parsed before any transaction by `parseIssueDueDate` (`issue_due_date.go`) with Go layout `2006-01-02`, requiring the parsed time to format back to the same string with no trimming and year at least 1.
An absent member leaves the value as it stands, JSON `null` clears it, a day in the past is taken, and any other value is refused `400 DUE_DATE_INPUT` (`apicode.DueDateInput`, listed on `/api/v1` and `/api/v2` via `issueFieldRefusals`) with nothing written and no event appended.
On a closed issue, `due_date` joins the closed-issue gate's `others` list (`issue_patch.go`), so setting or clearing it alone or beside `rank`, `components` or `external_links` is refused `409 ISSUE_CLOSED` until a reopen.
On `PATCH /api/v2/issues/{key}`, `statusChangeInput` (`v2_issues.go`) refuses `due_date` beside a status-change option with `400 STATUS_CHANGE_INPUT`.
`issueChangedFields` (`issue_event_fields.go`) names `due_date` in `changed` only when the value moved, so resending the held day does not name it.
Every issue read and listing statement (`issueRowSelect`, `issueSummaryColumns` in `issue_queries.go`, over the listing's `issueListRowColumns`, which carry `i.due_date`) selects `to_char(i.due_date, 'YYYY-MM-DD')` and scans it into `DueDate`.
`rawFieldSchemas` (`openapi_tables.go`) describes `due_date` on the create and PATCH bodies of `/api/v1` and `/api/v2` with the nullable `openAPIDay` fragment (`type: string`, `format: date`, `pattern: ^[0-9]{4}-[0-9]{2}-[0-9]{2}$`).
A row of `rawFieldSchemas` is keyed by the struct that declares the field, and serves every body that embeds that struct, as `patchIssueV2Input` embeds `updateIssueInput` and `answerAskStateInput` embeds `answerAskInput`.
