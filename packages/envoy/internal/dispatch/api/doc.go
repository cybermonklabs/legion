// Package api serves Dispatch's native workspace HTTP API.
//
// # API versions and route indexes
//
// The API uses one route table for v1 and v2.
//
// Use v2 for new clients.
//
// Existing v1 routes retain their v1 response contracts.
//
// GET /api/v2 returns its route index in the list envelope.
//
// GET /api/v1 lists each v1 route by path, then method. It gives the method, path, auth and
// description. It omits scopes when there are none.
//
// Run envoy-dispatch routes for the v1 index or envoy-dispatch routes --version 2 for the v2
// index. Neither command needs a database or listener. Neither prints test hooks. The served HTTP
// indexes do list hooks if the process mounts them.
//
// envoy-dispatch openapi writes each version’s OpenAPI 3.1 document. It uses the route table and
// the Go types that its rows declare. Each document marks its test hook operations with
// x-test-hook.
//
// The committed v1 entries are in packages/contracts/schemas/dispatch-openapi/. They use each
// route's declared Shape or the equivalent columns of a row that serves both versions.
//
// The committed v2 entries are in packages/contracts/schemas/dispatch-openapi-v2/. They use each
// row's declared query, body and response types.
//
// Each directory holds one file per path and component, with fixed metadata in a separate file.
// The command also writes the ignored aggregates dispatch-openapi.json and dispatch-openapi-v2.json.
// packages/contracts/scripts/gen-api.ts assembles these aggregates from the committed entries
// before generating TypeScript. A developer's root bun install with lifecycle scripts enabled runs
// it as the root postinstall, and bun run gen:api in packages/contracts runs it explicitly; CI's
// workspace installs pass --ignore-scripts, so they run no postinstall.
//
// The --check flag writes nothing. It compares the committed entries with a new render.
// It exits with status 1 for a changed, missing or extra entry and names that entry.
//
// Use --version 1 or --version 2 to select one document. With --version, use --out <path> to write
// or compare a different file. Use --out - to write to standard output.
//
// Each decoded v2 operation lists the refusal codes and statuses that can reach it in
// x-refusal-codes. The components.x-refusal-codes map lists the codes for the version once. Test
// hook operations list no refusal codes.
//
// The contracts package generates TypeScript types from the assembled OpenAPI documents. Import v1
// types from @legion/contracts and v2 types from @legion/contracts/dispatch-api-v2. Do not write a
// second set of types when you add a route.
//
// # Route files and the route adopter
//
// Use one route_<path>+<method>.go file per declaration. A v1 route uses declareRoute and sets
// Successor when it has one. A v2 row uses declareRow and names its facts in the row’s columns.
//
// The shared delivery and Legion rows declare both versions in their v2 route file. A test hook
// has one v1 declaration and no explicit Successor. The table makes its v2 path the successor.
//
// A v1 route added after the v2 freeze has no Successor until its v2 route exists.
// testdata/v1-awaiting-v2-routes.txt lists those routes.
//
// See the dispatch-route-adopt command documentation in cmd/dispatch-route-adopt/main.go.
//
// # Rules for API v2
//
// The shared delivery and Legion rows do not list operation refusal codes. They do not refuse
// unknown query keys or require an Idempotency-Key for PUT or DELETE.
//
// The v2 route rules apply to decoded routes. The shared delivery and Legion rows and the test
// hooks keep their v1 shape.
//
// A paged list without an explicit default or maximum uses defaultListLimit and maxListLimit.
//
// INVALID_LIMIT names the route’s page bound.
//
// Counting the entire event log can cost about ten times as much as reading a page near the oldest
// event. Counting dismissed threads would count all the caller’s dismissals.
//
// Use seq for issue and document events, id for global events and source_seq for references. Use a
// time and ID separated by a comma for dismissed threads and for comment and message corrections.
//
// A before position past the end returns the newest page.
//
// A cycle in the issue parent chain or in issue dependencies returns 409 ISSUE_CYCLE.
//
// The same refusal constants supply the names and statuses that v1 used before v2.
//
// The decoder reads the query and body using the Go types declared by the route row.
//
// Dispatch refuses an unknown query key before the route looks up or writes data.
//
// # Conditional reads
//
// Every /api/v2 GET whose answer is JSON, the delivery and Legion rows' and the test hooks' included, is a
// conditional read (conditional_reads.go, tagAnswers), and so is each /api/v1 GET whose row says why
// it is one too (routeShape.TaggedAtV1; TestTheTagLayerServesTheseV1Reads holds their list). Its 200
// carries a strong ETag, the quoted hex SHA-256 of the bytes sent, so a gzip answer and a plain one
// carry different tags, and Cache-Control: private, no-cache unless its route sets a Cache-Control of
// its own.
//
// On /api/v2 and on those /api/v1 reads, If-None-Match is read as RFC 9110 section 13.1.2 reads it:
// a list of tags compared weakly (W/"x" matches "x"), or *, and a field that does not parse matches
// nothing. A read whose If-None-Match matches is answered 304 with no body, carrying the ETag,
// Cache-Control and Vary of the 200 and no Content-Type, Content-Encoding or Content-Length.
//
// A route that sets its own ETag keeps it: the comment lists of an issue and of a document and
// an issue's events read their validators from metadata before they read their rows, an issue's
// references and GET /api/v2/reference-targets hash their own answer once they have read it, and
// GET /api/v2/comments/{id}/body tags its answer with the comment's revision and a hash of that
// answer, as its route's description gives it. These six routes answer their own 304.
//
// GET /api/v2/artifacts/{id}/versions/{number} tags a file's or an image's bytes, inline or with
// download=true, and a document's Markdown download with the quoted hex
// SHA-256 of the stored SHA-256, or of the Markdown, a newline, the file name that
// Content-Disposition names, another newline and the Content-Type the 200 sends. A rename or a
// type change, such as a JavaScript type answered as text/plain; charset=utf-8, moves the tag.
// Its own 304 carries the ETag and Cache-Control of its 200 and no Content-Type, Content-Length or
// Content-Disposition. A document version's JSON is tagged as every other answer is.
//
// A row whose answer carries no ETag names why in its shape (routeShape.NoETag).
//
// On a /api/v1 read whose row names TaggedAtV1, a request that sends no If-None-Match is answered
// the same 200 and the same bytes as before it was a conditional read, with the ETag and the
// Cache-Control beside them, so a client that keeps no tag reads it as it did.
//
// Every other /api/v1 answer carries none of this: the five list routes keep their own ETags and
// answer 304 only where the first If-None-Match field line is exactly the tag, and a file version
// keeps its bare stored hash and answers no 304.
//
// A version read with its blocks (include=blocks, and /api/v1's blocks=true) gives each block the
// same id on each read, the id its stored text names or one named from the stored text and the
// block's place (docs.VersionRenderingBlocks), so an unchanged version with include=blocks answers
// 304. For the same reason the /api/v1 blocks reads of an issue's and a project's artifact, read at
// a past time (as_of), give a typed block whose stored text names no id the same id on each read.
//
// # API v1 deprecation and successors
//
// A v1 response, including an unknown path, carries Deprecation: @<Unix seconds> (RFC 9745).
// routes.apiV1DeprecatedAt gives the day the v2 work finished. This date can precede the release.
//
// Dispatch fills the v2 successor path and query from the request. For example, GET
// /api/v1/issues/{key}/artifacts/{slug} links /api/v2/issues/{key}/artifacts?slug={slug}.
//
// The router sets the fallback Link to /api/v2 with rel="successor-version" before the handler
// runs. Unknown paths, cookie-origin refusals and 410 responses keep that fallback.
//
// If a successor needs a value absent from the request, such as an artifact ID or an issue key,
// the handler records the value it resolves.
//
// If the handler cannot resolve that value before the response, Link points to /api/v2 and its
// title names the successor method and pattern. A keyed replay retains the first response’s Link.
//
// GET /api/v1/settings/architecture-sources sends one Link to
// /api/v2/projects/{key}/architecture-sources for each project in the response. If it returns no
// project, it links to /api/v2/projects.
//
// A v1 route awaiting its v2 successor retains the index Link and the Deprecation header on
// successes and refusals. See testdata/v1-awaiting-v2-routes.txt.
//
// Read the v2 index or HTTP API reference for the successor. A refusal before the handler resolves
// a needed successor value links to the index and names the intended method and path pattern in
// its title.
//
// # Request identity
//
// Header identity is only for test and local harnesses.
//
// Browser identity can use a signed session cookie from a Cognito sign-in pool or direct Google
// sign-in. An IAP deployment can use the browser’s IAP identity.
//
// # WebSocket routes
//
// GET /ws/live admits browser identity, a trusted harness header or a bearer credential.
//
// GET /ws/doc/{room} is available when the document service provides a WebSocket handler. It uses
// the browser’s sign-in cookie or, with IAP, the assertion on the upgrade. It ignores
// Authorization for admission and rechecks only the browser credential during the connection.
//
// # Live socket: subscriptions and close codes
//
// The dashboard uses one live socket per tab for delivery, event and agent subscriptions.
//
// A legion_issue view takes kind: "legion_issue" and issue. Its snapshot and deltas carry the
// issue’s Legion state, as GET /api/v1/issues/{key}/legion does. A legion view carries its
// project’s board.
//
// A legion_issue frame without an issue, or with project, window, at or query, returns
// INVALID_FRAME.
//
// The view updates when the project daemon’s intake records a read or state events.
// PUT or DELETE /api/v1/projects/{key}/legion/daemon also updates the view when it sets or
// removes the daemon. The view also updates when a changed issue run commits.
//
// After the hub connects its Postgres listener, it rereads legion and legion_issue views to
// recover notifications missed while disconnected.
//
// If the project has no daemon configured, legion_issue responds with configured: false instead of
// refusing the view.
//
// A well-formed legion_issue view for an unknown issue returns an error frame with NOT_FOUND.
//
// Resume an event subscription with a decimal event ID.
//
// events_start reports replay_complete: true when the resume ID is no higher than the head and the
// replay fits both bounds: maxLiveReplay events and maxLiveReplayBytes of encoded event data.
// The server replays every later event before it sends live events.
// A complete replay needs no full refresh.
// If the resume ID is absent or above the head, or the replay exceeds a bound, replay_complete
// is false.
// A resume ID above the head means the event log was reset.
//
// The bounds limit the memory and the work of one replay, not a span of time: how many events
// commit in a minute varies.
//
// If an event subscription overflows the relay’s liveEventsBuffer, it tries to catch up from
// the stored log within the same replay bounds.
//
// If catch-up exceeds a bound or the log was reset, the subscription ends as behind. The dashboard
// subscribes again.
//
// Each drop of an events subscription, each catch-up after a drop, and each ended frame of an
// events subscription logs one line: "dispatch: the event relay dropped an events subscription
// that fell behind" at the drop, "dispatch: an events subscription caught up from the event log
// after a relay drop" once the events it caught up are queued for the socket, "dispatch: an events
// subscription stopped before it queued its catch-up" when the socket or the subscription ends
// first, and "dispatch: an events subscription ended as behind" at each ended frame. A read that
// fails before the feed starts also warns "dispatch: an events subscription could not …; it ends,
// and its page subscribes again" before the retry's wait that comes ahead of its ended frame; that
// warning carries only the read's error, and the ended line logged after it carries the rest.
//
// Each such line names the subscription (sub) and after, the id it holds every event through,
// which a subscription that named no since and has not started lacks. A line whose catch-up or
// replay read the relay's cursor also names that cursor as through, so the gap it counted is
// (after, through]. The group lag holds what the reads counted of that gap: lag.events, its
// events, and lag.bytes, the bytes of the frames' event members (encodeLiveEvent, display trees
// included). Beside each, lag.events_measure or lag.bytes_measure says how far it is known: exact
// is the whole count; at_least is a lower bound, where a read stopped just past a bound (an event
// count one past maxLiveReplay, whose bytes are unknown, or the bytes encoded through the first
// event past maxLiveReplayBytes, beside an exact event count); and unknown, with no number, is a
// count nothing took: at the drop, at a reset or a shutdown, or where a read failed before it
// counted. No read runs or goes on only to fill a line.
//
// An ended line's reason is "past the replay's event bound", "past the replay's byte bound", "the
// event log was reset", "the event relay ended its run: the event log was reset, or the server is
// shutting down", or "could not …" for a read or a relay subscription that failed, and then the
// line is a warning that carries the error. Its queued says whether the ended frame was queued for
// the socket, and is false when the socket or the subscription ended first.
//
// An agent view ends as behind when its queued frames exceed agentStreamBufferBytes.
//
// Every agent view that is open when Dispatch's agent-stream NATS connection drops or closes also
// ends as behind, because a frame that a session publishes before the reconnect reaches no view.
// The connection's own log line, envoy nats disconnected with a name that begins with
// dispatch-agent-stream, marks each outage.
//
// A session can listen on its control subject but answer no replay request within
// agentStreamReplayTimeout. Its view then sends none of the session's frames until the session
// answers the request of a later re-arm, every agentStreamWatchInterval. The page marks a gap
// before a frame that comes ahead of any replay, but it can load that gap only from the cursor
// that a replay gives, so the replay goes first. A session that nobody listens for gets its
// frames at once.
//
// Such a held view ends as behind when its queue passes agentStreamBufferBytes first, and the view
// that the page opens again asks the session for its replay once more. It also ends as behind
// when a re-arm finds nobody listening, and the view that the page opens again is told that the
// session is not answering.
//
// If a page stops reading, the socket writer reaches its own deadline. The agent view’s budget
// (agentStreamBufferBytes) applies while the socket writes more slowly than the agent produces
// frames, and to what a held view buffers until the session answers.
//
// The writer uses liveSocketWriteWait and separate queue bounds liveSocketQueue for hub frames and
// liveSocketStream for stream frames.
//
// The socket rotates with code 4001 at a random age from contracts.LiveSocketMinAge
// (inclusive) to contracts.LiveSocketMaxAge (exclusive).
// With DISPATCH_IDENTITY=iap it also uses 4001 and reason credential expired when the assertion
// on the upgrade expires.
//
// The socket closes with 1012 on restart, 1008 when the caller no longer resolves and 1013 when
// the hub queue fills.
//
// # Live socket: dashboard build retirement
//
// The dashboard passes web_build, the entry chunk named by its index.html.
//
// A signed-in caller (optionalActor's browser sign-in: a session cookie, an Identity-Aware Proxy
// assertion or a trusted identity header) must send a nonempty web_build. An absent or empty value
// is refused before the upgrade with 400 WEB_BUILD_REQUIRED (apicode.WebBuildRequired), after the
// authentication refusals (401 NO_IDENTITY, 401 UNAUTHORIZED). A token caller (the shared agent
// bearer, a personal dsp_ token, a broker-issued DPoP session token or a Kubernetes service token)
// needs no web_build and is served without one. Every nonempty value, dev and a build id that is no
// entry chunk included, passes that check.
//
// The server tests retirement only for a valid entry chunk within pageBuildMaxBytes. The fleet
// must have one live build with a different entry chunk.
// That build’s dashboard_builds.first_started_at must be more than buildRetiredAfter ago.
// No other build can have served within that interval.
//
// A process writes last_started_at at boot, before it serves.
// The retirement check counts the build as served before any page can load it from that process.
// A registry deletion during shutdown or pruning updates last_live_at.
// A stale row still in the registry contributes its last heartbeat.
// Pruning does not remove a dead process until its last heartbeat is older than processes.PruneAge
// (ten minutes by default).
//
// The retirement interval begins no earlier than the last time another build served. It applies
// after a rollout, rollback or partial rollout that was undone, regardless of how old the
// remaining build is.
//
// Dispatch accepts a retired build’s socket, then closes it with 4002 and reason build retired.
// The close log message is "dispatch: live socket closed: its page's build is retired".
// It reports the live build's entry in live_entry and the page's own build in web_build, the
// upgrade's parameter cut as the request line cuts it, so the line alone says which build's socket
// was closed.
//
// Completing the upgrade lets the browser see the close code. A rejected upgrade only exposes 1006
// to the page.
//
// The server keeps serving every other admitted socket: one naming the live build, a nonempty name
// that is no entry chunk or is over pageBuildMaxBytes, and a token caller naming no build. It keeps
// serving every socket during the retirement interval, while multiple builds are live, or if the
// retirement read fails.
//
// On 4002 the dashboard stops reconnecting and offers Reload. Existing and new delivery or agent
// views fail with BUILD_RETIRED.
//
// # Dashboard refresh after events
//
// If the page cannot read an event type or payload, it refreshes only the reads named by
// recognizable JSON identifiers. For an issue, it refreshes keyed reads and backlink panels, plus
// cached asks, ask threads, comments and documents from that issue. It refreshes question maps for
// documents already known to belong to that issue.
//
// If the event names a document, the page selects its asks, ask threads, comments, documents and
// question maps even when no cached result lists that document.
//
// If the event names only a project, the page selects reads keyed by that project alone or with
// the project key prefix. It does not refresh the project’s issue lists or document summaries.
// Without any known identifier, it refreshes nothing.
//
// Other data that an unknown event changed can stay stale until the reader reloads.
//
// A reconnect with incomplete replay triggers a full event-managed cache refresh. With complete
// replay, the dashboard refreshes each event’s targets.
//
// # Test hooks
//
// Test hooks keep the v1 query rules in both versions. They do not refuse unknown query keys or
// require an Idempotency-Key for PUT or DELETE.
//
// Dispatch mounts the test hooks only with DISPATCH_TEST_HOOKS=1. A test hook accepts browser
// identity, a trusted harness header or a bearer credential. Some hooks require a scope.
//
// The paths below use v1. For v2, remove the /_test segment from each v1 path and put the
// remainder after /api/v2/_test instead of /api/v1.
//
// The live disconnect, live rotate, agent-stream publish and document quiesce hooks act on all
// processes serving the database, regardless of which process receives the request.
//
// POST /api/v1/artifacts/_test/quiesce closes all live document rooms and waits for their active
// settlements. A 200 response means each called process that still holds its lock has quiesced.
//
// POST /api/v1/issues/_test/create creates an issue with an empty primary scaffold through the
// ordinary issue writer. Its strict body takes project, title and primary {id, created_by,
// created_at}: the copy map's target UUID and the source primary's creation provenance, recorded
// before the primary's first graph statement. An optional actor follows ordinary issue creation's
// credential-bound session attribution rule; primary.created_by grants no authority. The hook
// accepts no document text. The issue keeps the caller, ordinary clock, numbering and creation
// event. It returns the normal issue,
// including primary_artifact_id, for artifacts/_test/import to reconcile with matching provenance.
// An occupied primary identity or graph address, or a historical clock the store cannot order,
// is 400 ARTIFACT_INPUT and commits no issue. A document service without test hooks answers
// 404 TEST_HOOKS_OFF before decoding the body.
//
// POST /api/v1/artifacts/_test/import copies one artifact of another Dispatch into this database.
//
// The body names its owner (issue or project), the artifact as its source recorded it, every
// version the copy needs, the complete source-to-copy map of comments, asks, messages and results
// its selected texts cite, and the ask each ask block of the latest selected text has. The copy keeps
// the artifact's id, slug, name, kind, creator and creation time, and every version's number,
// authors, name, summary, type, size, file hash and creation time.
//
// A selected body is checked against its fixed digest before anything parses it, and a selected
// Markdown text is derived on the server from that source and the map, keeping its length. An
// unselected version keeps NULL Markdown and bytes. Current text/block reads refuse an absent
// document body with 409 DOCUMENT_BODY_ABSENT. Source MIME, including NULL, stays unchanged.
// Numbered reads and downloads return that refusal for a doc version with a retained size,
// NULL or text/markdown MIME, and no Markdown, bytes or hash, before conditional handling.
// File-era, unknown and hash-bearing rows keep their file-store refusals. Cut reads and change
// sets keep their existing refusals. Selected historical Markdown remains readable even where
// the latest body is unselected; the import indexes and windows the newest stored Markdown without
// seeding a current body. Each block ask names its source created_at. Its answer.source_text and
// resolution.source_reason require fixed source_sha256 digests and are mapped just like standalone
// decisions; their unmapped references are reported in the receipt. An open ask's optional author
// defaults to the seed's author. A copied ask block names no new ask: it keeps its source's state
// and copied_from, as ordinary settlement does.
//
// Every block ask is committed with its chosen id, source author and time before the request
// settles the document. A settlement failure after the commit answers 500 TEST_HOOK_FAILED, and
// the caller restores its database before importing again.
//
// It returns 201 with the receipt: allocated, created and allocated-not-created ids, the opened
// block asks, the references and pointers left as the source wrote them, and each version's source
// and stored digests. It returns 404 TEST_HOOKS_OFF where the document service carries no test
// hooks, and where the server holds a file store, since the import keeps every body in its
// version's row. It returns 400 ARTIFACT_INPUT for a request whose content it refuses.
//
// POST /api/v1/comments/_test/import creates one mapped comment on an issue or an unlinked
// project document. Its strict body names exactly one owner (issue or artifact), comment
// {source_id, id, author, created_at, source_body, source_sha256}, and the whole preassigned ids
// map. The chosen id must match that source comment's map entry. Optional reply_to, answers and
// ask_id name source identities in that map; the server checks the copied thread under the ordinary
// owner lock. Optional turn and anchor use ordinary creation rules. An anchor names the copied
// document and selects its quote or an existing mark; a new quote mark takes the chosen comment id.
// Optional handed_back requires ask_id and records this reply as that approval request's
// handed_back_reply_id in the same transaction, after inserting the comment. Import the ask first,
// then its thread replies; the ask hook cannot insert a foreign key to a reply that needs the ask.
// A quote or mark-id anchor on an omitted current body returns 409 DOCUMENT_BODY_ABSENT rather
// than treating the missing text as an empty or invalid Proof document.
//
// The source body is checked against its fixed digest before any reference is parsed or rewritten.
// The server derives the stored body from those bytes and the whole map, including targets not yet
// created, preserving and reporting unmapped references. Item bodies admit no ask cards and have
// no protected ask wording. The shared comment writer applies ordinary line-feed and block rules.
// The initial node, row, index, references and mark all take the mapped id and source author/time;
// there is no later identity, creation-time or body patch. An occupied row or graph address, an
// unorderable historical clock or a dependency mismatch commits nothing.
// Reference rows use that source creation time on their first insert, so a copied citation that
// predates a suggestion is not counted as a later action on it. Ordinary creation, edits, deletes
// and delivery replies retain their existing reference clocks.
//
// Both test-hook switches and authentication are required before body decoding. The hook returns
// 201 with the created comment, source/target identities, allocation/create lists, source and stored
// body digests and unresolved references. It retains the historical comment.created event for
// history, graph causality and later explicitly requested delivery, with published_at set in its
// insert. It keeps derived mention targets and their default mode, but resolves no current role,
// creates no pending attempt, fallback or recovery obligation, and enqueues no immediate send.
// Nested artifact/index/settlement events share that transaction's historical publication policy.
// Local event feeds and Inbox derivation remain enabled. Source resolution state, actor and time
// are imported atomically, including NULL metadata. Later explicit resolution keeps the ordinary
// operation and clock. Historical edit, deletion and suggestion metadata is not accepted.
//
// A comment or message reply that quotes a block carries the source read's reply_block and
// source_origins, the source's origins with its canonical first, and may carry copy_block_id. A
// copied parent's block ids are its own index's, so the source's id alone may name another block,
// and the ordinary writer accepts a quote-less reply for any current id. Under the parent's owner
// lock the hook reads the copied parent's indexed blocks (or the ask part copy_block_id, else the
// source's id, names) and keeps those whose excerpt under the source's origins is reply_block's
// text. One match is written under its copy id; several are written only against copy_block_id,
// the id the source's whole block list decided (envoy-dispatch fixture-reply-check), which must be
// one of them; and the chosen block's excerpt under the copy's origins must be the same text. A
// removed or deleted block, no match, an unnamed duplicate or a copy_block_id that is no match is
// 400 ARTIFACT_INPUT naming the reply and the stop, before any write. reply_block_mapping answers
// the source and copy block ids; the server keeps no mapping.
//
// POST /api/v1/messages/_test/import stores one mapped issue message as a historical record of its
// creation. Its strict body names issue, message {source_id, id, author, created_at, source_body,
// source_sha256}, and the whole preassigned ids map. The chosen id must match that source message's
// map entry. An optional in_reply_to names the source message a reply answers, through the map; the
// server checks under the issue's owner lock that its copy is a standing message of the same issue.
// An optional target names a root's recipient as the source row stores it (role:<name> or
// session:<id>); a reply names none. A person's reply stores its thread root's target, as an
// ordinary person's reply stores it, and every other reply stores none.
//
// The source body is checked against its fixed digest before any reference is parsed or rewritten.
// The server derives the stored body from those bytes and the whole map, including targets not yet
// created, preserving and reporting unmapped references, and holds it to an ordinary message's
// line-feed, emptiness and block rules. The node, the row, the block index and the references all
// take the mapped id and the source author and time at their first write; there is no later
// identity, creation-time or body patch. An occupied row or graph address, a retained node, an
// unorderable historical clock, or a parent of another issue or not yet created commits nothing.
// Its new reference rows retain the source creation time.
//
// The import never sends: it appends no event, opens no delivery attempt, keeps no recovery point
// for a keyed request and calls no listener, for a targeted root or a body that mentions a session
// too, so no publication, delivery sweep or repeat delivers the copy later. A targeted root keeps
// its target with no attempt. The source's delivery attempts, edits and deletion are not imported;
// a quoted reply block is checked and written as a comment reply's is. Both test-hook switches and
// authentication are required before body decoding. The hook returns 201 with the stored message,
// source and target identities, allocation and create lists, source and stored body digests,
// unresolved references and reply_block_mapping.
//
// POST /api/v1/asks/_test/import imports one mapped standalone question or approval request as a
// historical record. Its strict body names exactly one owner (issue or artifact), ask {source_id,
// id, kind, author, created_at, source_question, source_sha256, state} with optional options,
// multiple, urgency, anchor, edited_at, asked_of/asked_of_by/asked_of_at, answer, answer_history,
// resolution and approval metadata, and the whole preassigned ids map. Block asks (block_id != nil)
// are refused here and belong to POST /api/v1/artifacts/_test/import. A resolved ask names no
// current answer: a source resolved ask holds none, and its earlier answers are answer_history. A
// deleted first approval document is refused 410 ARTIFACT_DELETED; a deleted second document is
// kept, as in an ordinary approval request.
//
// Source question text and any supplied answer text, resolution reason or review reason are checked
// against their fixed SHA-256 digests before deriving mapped references from the whole map. The
// ask's node, row, author follow, parts, references (dated at historical source times, never now())
// and ask.opened event are written first; for answered or resolved asks, creation is flushed inside
// the same transaction before settling the source lifecycle state through asks.Recorded,
// Ledger.PlanSettle and asks.Settled.Queue, appending supplied answer history as ask.answered
// events and recording real artifact_reviews through QueueReview for answered approval requests.
// These historical events, including reviews, are inserted with published_at set, so they are
// never sent by the outbox. Event-log relays and live subscribers can still read committed events;
// published_at is not their filter. No artifact version is added. Both test-hook switches and
// authentication are required before body decoding.
//
// POST /api/v1/results/_test/import imports one historical check_results row after its document
// settles. The strict body names issue_key, check_artifact_id, check_block_id, optional
// check_issue_key (otherwise resolved from the document), source_id, id, source_observed and its
// source_sha256, check_version, check_sha256, actor, created_at, and the whole ids map. It keeps
// source surface, run, verdict, commit_sha, optional commit_repo, failed/skipped/excluded counts,
// role, screenshots and session. Optional source_negative_control has its own source_negative_control_sha256. An optional
// retraction names reason or source_reason, its source_sha256, actor, session and created_at.
//
// Every source text digest is verified over raw bytes before mapping references or normalizing
// result text to line feeds. Retraction reasons are also trimmed. Under both issue owner locks the
// import refuses an occupied result id, an unknown check and a check proved by CI
// (409 CHECK_PROVED_BY_CI), and validates verdict, role, commit and counts. Subject and program come from
// the target check, not the request. It inserts the historical result and optional retraction with
// their explicit source timestamps, appending result.recorded and result.retracted with published_at
// set so the outbox never delivers them. It never writes artifact_versions. Its 201 receipt reports
// source and target ids, the result, allocation/create lists, source and stored digests and unresolved references.
// Ordinary result recording and retraction keep their existing rules and clocks.
//
// POST /api/v1/fixtures/_test/complete accepts the whole ids map, with unique sources and unique
// targets, of kinds comment, ask, message and result. It reads every target in its kind's table in
// one snapshot. Any unconsumed identity is 409 FIXTURE_INCOMPLETE naming every missing kind,
// source and target; otherwise it returns 200 {complete: true, checked: len(ids), missing: []}.
// Both hooks require authentication and both test-hook switches before decoding. Artifact imports
// also refuse duplicate map targets and block-ask ids that collide with the artifact id or a non-ask mapped target.
//
// GET /api/v1/artifacts/_test/rooms reads the current process.
//
// It returns {"rooms": [artifact id, ...]} for the rooms this process holds.
//
// POST /api/v1/artifacts/{id}/_test/outside-schema writes the malformed tree used by the
// end-to-end test.
//
// POST /api/v1/artifacts/{id}/_test/newer-content appends an element the build cannot read for the
// cross-build browser test.
//
// GET /api/v1/artifacts/{id}/_test/room-counters reads this process’s document room.
//
// The response reports activity since the process started and the current room state.
//
// room_failures counts failures. lock_waiting_compactions counts failed-room compactions that wait
// for the lock. room_closes counts service closes for replaced history, close or reopen of an
// issue, failure eviction and shutdown. It excludes idle retirement by ygo.
//
// notified_head is the highest version the room held through after applying the cause of a remote
// notification, including retries that carry that cause. A room start or retry without that cause
// does not count. swept_head is the corresponding version after a listener sweep.
//
// listen_stands counts this process’s successful LISTENs, at startup and on each redial. It is the
// same for all documents.
//
// notified_issue_closes counts applied close or reopen notifications, not listener rechecks or
// refusals at the append gate. rechecked_issue_closes counts only room closes caused by a listener
// recheck that found a change.
//
// relayed_awareness contains states and removals applied from remote notifications per awareness
// client. It excludes stale entries and local changes. expired counts removal of a remote client
// without a notification, by expiry or a local peer’s removal frame.
//
// settlement_resumptions lists the times of passes that armed an owed settlement, in RFC 3339
// order from oldest to newest.
//
// awareness_clients counts current awareness entries, including tombstones. It is zero without a
// resident room. docs.maxAwarenessClientsPerRoom sets its limit.
//
// POST /api/v1/artifacts/{id}/_test/hold-persistence holds browser update appends on this process.
//
// The body is {"duration": "<Go duration>"}. Appends wait for that duration from the time of the
// request.
//
// The route returns 204 after setting the hold or 400 DURATION_INPUT if the duration is invalid or
// not positive.
//
// PUT /api/v1/artifacts/{id}/_test/live-write-pauses/{point} arms a pause for the next live write
// on this process.
//
// The after-first-append point pauses with the document lock held. The after-commit point pauses
// before publication.
//
// This PUT returns 204 if armed, 409 PAUSE_ARMED if already armed, or 400 PAUSE_POINT_INPUT for
// another point.
//
// GET /api/v1/artifacts/{id}/_test/live-write-pauses/{point} checks whether a write reached the
// pause.
//
// This GET waits up to the positive Go duration in wait, or liveWriteParkedWait by default. It
// returns {"parked": true} if a write reached the pause, or {"parked": false} on timeout.
//
// GET and DELETE return 404 PAUSE_NOT_ARMED if the pause was not armed.
//
// DELETE /api/v1/artifacts/{id}/_test/live-write-pauses/{point} disarms the pause.
//
// This DELETE releases any waiting write and returns {"parked": bool} to say whether a write had
// reached the pause.
//
// POST /api/v1/live/_test/disconnect closes each open live socket with code 1012 (restart).
//
// POST /api/v1/live/_test/rotate closes each open live socket with code 4001 (max age).
//
// POST /api/v1/agents/{session_id}/stream/_test/publish requires the person scope.
// It feeds the in-memory agent relay. With as=drop, it ends the viewer streams as dropped.
// The dashboard subscribes again and rebuilds from replay.
//
// POST /api/v1/writes/_test/slow controls a keyed write delay on the current process.
//
// The body {method, path, delay_ms} sets or replaces a delay for the exact method and path. A zero
// delay removes it.
//
// A keyed run for the exact method and path waits after claiming its key. If its context ends
// first, the hook returns 503 SLOW_WRITE_CUT_OFF and the handler does not run.
// An invalid body returns 400.
//
// POST /api/v1/settings/new-issue/_test overrides the new issue settings on this process.
//
// The body {label, session} replaces the environment settings returned by GET
// /api/v1/settings/new-issue. An empty value clears that setting. An invalid body returns 400.
//
// The browser test uses the hook to read a configured label and session, then clears the session
// without restarting the process.
//
// GET /api/v1/messages/_test/queued reads the current process’s in-memory queue.
//
// The queue contains targeted messages for sessions absent from the listener registry and the
// known-session store. It lists them oldest first as the envelopes for their own subjects.
//
// The response is {"queued": [{subject, dedupe_key, event_id, source, payload_summary, payload,
// urgency}]}.
//
// With DISPATCH_NATS_DISABLED=1, the process keeps queued messages in memory and the hook reads
// them there.
//
// With NATS enabled, the process publishes queued messages to the stream and this hook returns 404
// QUEUED_ON_BUS.
//
// # Event payloads and dashboard refresh
//
// Event payloads identify what changed so the dashboard can refresh the affected reads.
//
// issue.created, issue.updated and issue.closed include changed, the fields the write changed.
// closed_at indicates a close or reopen.
//
// changed can include title, status, closed_at, rank, priority, resolved_priority, priority_from,
// assignee, parent, labels, route, repo, due_date, components, advances, blocked_by and
// external_links.
//
// On creation, changed lists all fields with a value. ancestors lists the parent chain from the
// immediate parent to the root. It is empty on a root issue.
//
// issue.claimed and issue.released carry ancestors too, read in the transaction of the claim,
// release or close that releases the claim. A reader showing the issues above the claimed issue
// can refresh those ancestors after the claim changes.
//
// If a priority edit, reparent or detach changes a descendant’s inherited priority or source, the
// write appends issue.updated for that descendant regardless of status or project. It writes each
// descendant event in the same transaction after its own events, with the same actor.
//
// Each status-change step that unlinks a child can produce its own inherited-priority events.
//
// Each inherited-priority event contains the whole issue after the write. changed lists
// resolved_priority, priority_from or both, according to what changed.
//
// Setting or clearing priority zero beneath a priority-zero parent can change priority_from
// without changing the numeric priority of inheriting descendants.
//
// Inherited-priority events store notify: false and do not wake a route, claimant or author. Their
// issue topic carries quiet: true. The event log, feed and live socket still carry them.
//
// Only inherited-priority issue.updated events list resolved_priority, priority_from or both
// and no other field in changed. The Legion daemon uses that rule to recognize them.
//
// During a mixed-version rollout, a publisher without the inherited-priority quiet rule can send
// quiet: false. The stored notify: false still prevents wake notifications.
//
// A writer from before inherited-priority events does not append them. A consumer that follows
// inherited priority also reads it from the issue, including the Legion daemon and the delivery
// hub.
//
// thread_logins names the people whose Inbox the event can change. The ThreadLogins fields of the
// event payload types identify which events carry it.
//
// An issue event sorts and deduplicates the union of logins affected by a status change or
// assignee change.
//
// Closing or reopening an issue names people on its open asks, because those asks can move into or
// out of Replies. Another status change contributes an empty list.
//
// An assignee change names the previous and next assignee, using the project default for an
// unassigned side. This covers asks that still follow the issue rather than an explicit recipient.
//
// ask.asked_of names the previous and next recipient instead of thread readers. The hand-on moves
// the ask between the recipients’ lists.
//
// In user_state.updated, changed lists which of pinned, last_read_seq and dismissed moved.
// PUT or DELETE /api/v1/me/asks/{id}/snooze writes changed: ["snoozed"] only if the Inbox row
// changed.
//
// A snooze event contains only login and changed: ["snoozed"].
//
// Every signed-in event feed can replay that event, so it does not identify the ask or issue
// state. The affected user’s other tabs and devices refresh their Inbox.
//
// user_thread_state.updated reports an Inbox thread read change for one viewer.
// It includes thread_id only for a write that marks one thread, such as
// PUT /api/v1/me/threads/{id}/read.
//
// POST /api/v1/me/inbox/read and POST /api/v1/me/inbox/dismiss omit thread_id.
// Each emits one user_thread_state.updated event per affected project.
//
// POST /api/v1/priorities and PATCH or DELETE /api/v1/priorities/{id} append priority.updated
// after a successful write. The payload contains only id and change.
// The change is created, updated or deleted.
//
// The priority event has no issue or project owner. It has null issue_key, empty project and zero
// seq. It sends no wake or NATS subject. The dashboard refreshes its priorities. On deletion it
// also refreshes affected issue reads and listings, including work that had the priority or has
// none.
//
// references_changed lists targets that readers can refresh by name.
//
// An issue target has kind and id. An ask target can also name its issue_key or artifact_id. An
// artifact target names a document or file.
//
// An artifact target names the UUID that GET /api/v1/references returns. ref is the dispatch://
// address used by its Referenced by panel. If the owner has no address, the target omits ref.
//
// A block target gives its node ID <document ref_key>#<block id>, its reference and its
// artifact_id. The document’s panel lists the edges at its blocks.
//
// refs.CountedChangeLimit bounds each target kind separately.
//
// After a kind passes the cap, the event omits all targets of that kind and lists it in
// references_changed_truncated_kinds. It retains the other kinds and sets
// references_changed_truncated: true. A reader that does not read the kinds treats all kinds as
// truncated.
//
// A target also counts when the edge remains but its excerpt changes.
//
// An ask question or comment body edit can change an excerpt for a target the text still cites. A
// document version names changed stored excerpts and targets that its changed blocks still cite. A
// retitle names the issue’s parent and blockers, whose panels show the title.
//
// A document version names a changed or deleted block if any reference points to it. A comment or
// issue message edit also names a target when its link moves between blocks.
//
// An issue change names each blocker added or removed. Issue creation names all its blockers. The
// blockers’ referenced_by_count includes those edges.
//
// A changed target in issue content also adds its owning issue once, after the other targets,
// unless the event already names that issue. Comments, messages and their blocks do not appear as
// targets themselves.
//
// An owning issue counts toward the issue cap. That target lets a reader refresh GET
// /api/v1/issues/{key}/references, whose linked_from lists inbound references to the issue’s
// content.
//
// An older event can lack a field the writer did not yet record. The dashboard falls back when the
// field is absent.
package api
