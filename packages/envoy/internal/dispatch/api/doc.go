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
// Authorization for admission and rechecks only the browser credential during the connection. A
// room of a document of a project that person cannot see answers 404 as a room no document has,
// and an open socket closes at its next heartbeat once that person can no longer see the project.
//
// # Live socket: subscriptions and close codes
//
// The dashboard uses one live socket per tab for delivery, list, event and agent subscriptions.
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
// # Live socket: list views
//
// The list views are one reader's lists, each sent in the delivery views' frames by a hub of its
// own beside the delivery hub (live_list_hub.go): {kind: "agents", query} and
// {kind: "agents", all: true}, the agent states of the sessions and roles a page draws or of
// every session (live_list_agents.go); {kind: "credential_requests"}, the reader's own
// credential requests as GET /api/v1/credential-requests?approver=me answers them; and
// {kind: "inbox"}, the Inbox as GET /api/v1/inbox answers it to the browser.
//
// A credential_requests or inbox view names its kind and nothing else, and an agents view its
// scope, query or all, and may name seen. A view that names window, at, project, issue or
// session_id, or a member its kind does not take (query, all or seen beside a kind but agents),
// is INVALID_FRAME, naming the member, even when its value is false or null. An agents view that
// names both query and all, or neither, is also INVALID_FRAME.
//
// The credential_requests and inbox kinds need the person scope, as their routes do, and answer
// any other credential an error frame OAUTH_SCOPE_REQUIRED. The agents kind, as the agents
// reads, needs none.
//
// A snapshot holds the first rows of the list in its order, up to the kind's bound, total, the
// count of every row including those past the bound, and a revision of each row keyed by its id
// field. Its changed_at is null, since a list view reads no change log. A delta holds the rows
// that changed, whole, the ids of the rows that left, each map entry that moved (null for one that
// left), and the fields set replaces.
//
// The tabs of one reader on a process share one view of each kind and scope, held under its kind,
// scope, reader and the fingerprint of what that reader may see (listViewKey), so one person's
// cookie and a narrower token of theirs hold a view each.
//
// An agents view's body is {agents, total, complete, listener, last_seen, last_activity,
// open_asks, tmux_place}. Its agents are the state rows of GET /api/v1/agents/states, keyed by
// session_id, in that read's order (by session id). A scoped view's query is the states read's
// own: id and role, each repeated, 1 to 100 values in all, parsed and refused as that read parses
// and refuses it, with its code and message (INVALID_QUERY, INVALID_LIMIT, INVALID_OFFSET or
// QUERY_KEY_UNKNOWN, naming the parameter). It answers each session the query names and each
// holder of a role it names, once, and the page its limit and offset name. A view of every
// session holds every row, at most 5,000 (listAgentsBound). total counts them, including those
// past the page or bound.
//
// Each row passes access.SessionClause for the reader, judged in one statement over a list of
// session ids, and only for a session new to the view, a session whose listener record moved, a
// session an event marked, and every session once the reader's access changed or the mark feed
// was taken again. A refresh that moved only heartbeats judges nothing, and a viewer the clause
// passes every session for (the server's own, or an open one while no project is private) runs
// no statement.
//
// complete is false when the clause withheld a session of the view's own scope that the
// listener's answer lists. listener is answered, or refilling or unreachable when the listener
// gave no list, whose rows then stay.
//
// With seen, the four maps hold, by session id and for the sessions of its rows alone, what a
// full row of GET /api/v1/agents adds to a state row: last_seen, the listener's epoch
// milliseconds, for every one; last_activity, for a session that wrote an event; open_asks, for
// every one; and tmux_place, for a session in a pane. Without seen each map is empty.
//
// The process's roster refresher builds the state rows of each listener answer once and marks
// the views a change moves: a view of every session for any join, leave or record move, a scoped
// view for one of a session it names or of a holder, before or after, of a role it names, a seen
// view for a heartbeat of a session of its rows, and every view when the listener's word moved.
// So a heartbeat sends a seen view one last_seen entry and no row, and a view without seen
// nothing.
//
// An event whose actor is a session marks that session's last_activity, an ask event its author's
// open_asks, and an issue's close or reopen the open_asks of each session with an open ask on it,
// which one statement finds. A seen view reads those values again (agentOpenAskCounts,
// agentLastActivity) only for the sessions of its rows a mark named, a session new to its rows,
// and every session once the mark feed was taken again.
//
// A page that moves a scoped view to a new set subscribes a new sub with a resume of what it holds,
// and is answered one delta: the rows that came or changed, with their seen entries, and the ids
// of the rows that left.
//
// A list view's cursor is its seq and the revisions of the rows the tab holds. It reads no event
// id, no owner's sequence and no change log, and moves no delivery change position. seq counts
// the frames of one subscription: 1 at a snapshot, the resume's seq plus 1 at the delta that
// answers a resume, and 1 more at each later delta. Each delta follows the frame before it, and
// tabs that share a view keep their own counts.
//
// A resume, {seq, revs}, is answered on any process with exactly one delta against the revisions
// it holds, sent even when nothing differs. A member the resume does not declare is ignored
// (readListResume). A resume whose seq is no decimal of at least 1, or whose revisions are not
// each 16 lowercase hex digits, is answered with a snapshot at seq 1: it costs the page that one
// view, and the socket's other views go on.
//
// A credential_requests view's body is {pending, total, broker}. pending is the reader's own
// rows as the route answers them, keyed by record_id, at most 200 (credentialRequestsBound):
// pending rows, and the rows with no state that a broker from before states sends, before
// expired ones, each newest requested_at first, then by record_id.
//
// total counts every row the broker listed. broker is answered, unavailable, or none for a
// Dispatch with no broker, whose pending is null, as the route answers null, and which reads
// nothing.
//
// A process keeps one broker reader for each login that holds a view on it
// (live_list_credentials.go). It reads the broker's list as the login's first view starts, again
// 15 s after each read began, and again at once after the login approves, denies or dismisses a
// request through Dispatch on any process. That decision reaches every other process as a
// notification on dispatch_credentials_decided, which each process with a broker hears on its
// shared listener hub (CredentialDecisions). A LISTEN on a new connection of that hub reads every
// login's list again, since a decision announced while the hub had no connection reached nobody.
//
// A read that fails keeps the rows of the read before, says broker unavailable, and logs one WARN
// as the broker turns unavailable. A read whose rows or answer moved marks every view of its
// login, and the kind has no floor between two reads. A request's arrival, expiry or decision on
// the broker's own page reaches the tab within 20 s, and a decision or dismissal through Dispatch
// within 3 s.
//
// An inbox view's body is {asks, total}. asks is the Inbox's rows as GET /api/v1/inbox answers
// them with Dispatch-Trees: 1, as the browser asks, keyed by id, in the route's order, at most
// 500: the priority each ask's issue resolves to, none last, a person's turn before an agent's,
// the newest of the last reply and the ask itself first, then id descending.
//
// total counts every row, and each row passes access.ItemOwnerClause over its ask's issue and
// document for the reader, whether or not the route applies that clause yet. The view's read
// retains lightweight keys and document dependencies for every listed row, including rows past
// 500, without reading those overflow rows' details, threads or trees. It also keeps each listed
// issue's selected gate documents and effective gate roles, so a write that moves a row into the
// first page still marks the view.
//
// An event marks a view only where it can move a row for its reader: an event of a listed ask,
// an ask opened or an issue reopened in a project the reader sees, a comment or follow of a listed
// ask, or a change of an issue field or document dependency that row reads.
//
// Issue updates whose changed fields are all absent from the row, its priority, reach and gate
// make no read. Title, assignee, route, parent and effective-priority changes still mark it,
// including the quiet issue.updated a priority above the issue writes.
//
// Document versions and reviews mark only listed approval-request documents or selected gate
// documents; versions change no displayed own-document metadata. Renames mark documents whose
// names a row reads live: its own document, anchor or lead approval-request document. Secondary
// approval-document names remain the request's stored snapshot.
//
// Removal and retirement match any retained row or gate dependency, using the event's payload
// target independently of its envelope owner; an unreadable target keeps the owner match for
// older events. A create marks only a primary or Verification role the listed issue's effective
// steps select. Verification creation with no criteria step and ordinary document creation make
// no read.
//
// Delayed human-edit notices and block invalid/repair notices make no read: their covering version
// and ask events carry any Inbox field changes. A move of the project's default assignee or
// gated steps marks its listed asks. Project updates carry a flat project row plus changed:
// default_repo and proven_sessions updates make no read, while gated_steps updates can change
// the gate. An absent, malformed or unknown change list is kept conservatively.
//
// The reader's own snooze and any event whose reference change names a listed ask or cut asks
// past its limit also mark the view, since a row shows its ask's backlink count. A
// references.published event marks every inbox view, since a mention it publishes can move any
// listed ask's backlink count, and so does an event of a type this build's rules do not name, one
// a newer build writes. Every other event reads nothing.
//
// A change of what readers may see (project.access_changed, access_group.changed,
// project.created) marks no view. Dispatch resolves each subscription's reader again, moves
// each whose viewer moved to the view of its new viewer, which reads at once where it is new, and
// ends with ended dropped each whose viewer it cannot read.
//
// While a process holds an agents or inbox view, one roster refresher on that process reads the
// stored listener answer each time that answer is 5 s old by its sent_at (routeRosterTTL), and
// every 5 s on its own clock where the process reads no stored answer. It marks each inbox view
// one of whose rows names a route whose state moved. Each of its reads while an agents view
// stands counts as one listener read of the agents kind.
//
// An inbox view reads no sooner than 2 s after its last read began (listInboxFloor), so a
// committed write that moves a row reaches the tab within 5 s, also while another owner's event
// write stays open.
//
// A list view reads as its first subscription comes, and again once something marks it: when no
// mark has come for 250 ms, or 2 s after its first mark, whichever is sooner (viewQuiet,
// viewMaxWait), and no sooner than its kind's floor after its last read began (listView.dueAt).
// The reads run on a pool of at most four at once, apart from the delivery hub's one worker, each
// on a connection of its own, so the reads of the views one event marks run beside each other.
// A read that fails is tried again 5 s later.
//
// A kind an event can move takes the event stream relay's marks at commit, whatever older event
// write is still open. After each dispatch_events notification the relay reads, ahead of the safe
// horizon and without moving its cursor, the events above the highest id it read ahead, at most
// 1,000, and the open gaps below that id, the ids it did not find, in one statement, and hands the
// list hub each event's mark at once (relayReadAhead).
//
// A full page of 1,000 events above the previous high mark wakes another bounded read, until a
// short page drains the commit; filled gaps do not count toward that page size. Each relay turn
// serves the ordered feed first and then reads ahead once. The queued turn takes the usual 2 ms
// coalescing window unless an eager gap re-read takes its wake.
//
// With one notification and a held horizon, N new events cost floor(N/1,000) + 1 read-ahead turns
// and statements, including the short or empty final page. This needs no further commit
// notification, since Postgres folds one transaction's empty-payload notifications into one.
// The ordered feed marks only the events the read ahead did not, so each event marks each view
// at most once.
//
// Past 1,000 open gaps the relay drops the oldest, and that event's mark comes when the safe
// horizon passes it, which adds no read. A lost notification delays a mark until the next
// notification or the horizon, and loses none.
//
// The hub takes the marks while a view of such a kind stands, and marks each such view every time
// it takes the feed again, since a view read before the feed stood may have missed an event. It
// keeps an overflowed subscription until its replacement stands, so replacing the sole mark feed
// does not restart the relay and wait on a held horizon.
//
// /metrics counts the list views:
//
//   - envoy_dispatch_list_view_reads_total{kind,source}: each read of a view's list by what it
//     read, listener, broker or database.
//   - envoy_dispatch_list_view_frames_total{kind,frame} and
//     envoy_dispatch_list_view_frame_bytes_total{kind,frame}: the frames sent and their bytes as
//     JSON, by snapshot or delta.
//   - envoy_dispatch_list_read_ahead_turns_total: the relay turns that read ahead.
//   - envoy_dispatch_list_read_ahead_statements_total: their bounded queries.
//   - envoy_dispatch_list_marks_ahead_total: the events marked ahead of the safe horizon.
//   - envoy_dispatch_list_marks_ordered_total: the events the ordered feed marked rather than
//     the read ahead.
//   - envoy_dispatch_list_rows_read_ahead_total: the rows the read ahead read.
//   - envoy_dispatch_list_gaps_dropped_total: the open gaps dropped past the limit.
//   - envoy_dispatch_list_read_ahead_held_total: the relay turns in which the read ahead's bound
//     cut its page of new rows short or left it empty. While the safe horizon is held, the read
//     ahead reads no more new rows than keep the ids it marked ahead and the open gaps at 10,000
//     together. An event no read ahead read is marked once, when the horizon passes it.
//
// Under DISPATCH_TEST_HOOKS=1 it also counts
// envoy_dispatch_list_view_reader_reads_total{kind,source,reader}, each read by its reader
// (person:<login>, <kind>:<id>, service:<subject>, owner:<login> or shared), since its series
// grow with the readers a process serves, and envoy_dispatch_list_roster_reads_total{age},
// each roster refresher read by the age of the stored listener answer it found: fresh (under
// 1 s), due (at least 4.5 s), between, none for a read that found no stored answer, or snapshot
// for a read a view's start made.
//
// Four test hooks serve the list views' checks, each mounted only under DISPATCH_TEST_HOOKS=1:
//
// PUT /api/v1/live/_test/list-settings takes {inbox_bound, open_gap_limit, roster_stored} and
// sets each value it names on every process: the inbox bound (500 by default), the limit of
// open gaps (1,000 by default), and whether a read of the listener's session list reads and
// stores the answer every process shares, whatever DISPATCH_TEST_ROSTER_UNCACHED set at boot.
// DELETE sets each back on every process and clears the mark log below.
//
// GET /api/v1/live/_test/list-marks?reader=<listReader>&kind=inbox answers {events: string[]},
// the decimal event ids handed to that reader's logical views of the kind on this process, in
// delivery order, before matching their row sets. Shared tabs add no copy, and repeated
// deliveries remain visible. Production keeps no such log.
//
// PUT /api/v1/live/_test/event-holds/{name} arms a hold with {type, issue} on the process it
// reaches (409 PAUSE_ARMED when it is armed already). The next event write there whose appended
// event has that type and names that issue parks in its transaction just after its event row is
// inserted, holding the event horizon back, until DELETE of that hold,
// DELETE /api/v1/live/_test/event-holds, which releases every hold, or shutdown.
// GET answers {armed, parked} at once.
//
// POST /api/v1/live/_test/access takes
// {op, project, visibility, kind, principal, session, group, members} and runs the access write
// its op names (visibility, add, remove, session_project, session_projects_filled, group_put
// or group_delete) on the process it reaches, writing only where the store differs, so a second
// copy of the request appends no second event. A project or group op appends its event, and a
// session op appends none and notifies events.SessionAccessChannel, as the store's own session
// writes do.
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
// POST /api/v1/artifacts/_test/schema-recheck runs one pass of the current process's
// schema-admission re-check now, the pass its ticker runs every live window of the registry. It
// returns {"closed": n}, the writable document sockets the pass closed; each is still closing when
// the response is written.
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
// delay removes it, and each run still waiting on it goes on to its handler at once.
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
// POST /api/v1/github/_test/age changes only a durable GitHub timestamp, relative to PostgreSQL's
// now(), and changes no process's hot cache.
//
// The body names kind and that kind's fields. visibility takes repository and age_ms and ages the
// repository's visibility decision. proof takes repository, github_user_id and age_ms and ages
// that reader's allowed proofs of the repository. denial takes repository and age_ms and ages the
// repository's visibility decision if that decision named no visibility; with github_user_id it
// ages that reader's denied proofs instead.
//
// token takes github_user_id and expires_in_ms, which can be negative, and sets the access token
// expiry of that GitHub user's connected connections. pending_link takes person and age_ms and
// ages that person's pending link flows. read_claim takes repository and ends the leases of its
// read claims now.
//
// The hook returns 204, or 404 NOTHING_TO_AGE if no row matches. A member the hook does not
// declare, or one of the wrong JSON type (github_user_id is a string, age_ms and expires_in_ms
// are integers), returns 400 INVALID_JSON. Another kind, or a field its kind needs that is missing
// or empty, returns 400 INVALID_BODY, as does a negative age_ms for any kind but token and
// read_claim, and a github_user_id that is not a positive decimal for proof, for token, or for
// denial when it names one. The hook ignores the value of a field its kind does not take.
//
// GET /api/v1/github/_test/authority reads durable GitHub authority without changing it and reads
// no hot cache.
//
// The query names kind and repository. kind=visibility returns {"validated_at_ms": n}, the epoch
// milliseconds of the repository's visibility decision. kind=proof also takes github_user_id and
// returns the same field for that reader's newest allowed proof whose connection and token
// generations are still the connection's. kind=generation returns {"generation": "<decimal>"},
// "0" before any invalidation of the repository.
//
// A missing visibility or proof returns 404 NOT_FOUND. A missing repository, another kind, or for
// a proof a github_user_id that is not a positive decimal returns 400 INVALID_QUERY. The answer
// carries no ETag.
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
// github_repository.invalidated carries repository_ids and every_repository. The delivery intake
// appends it as the system actor github-events, in the transaction that applies a verified GitHub
// authority event naming repositories by numeric id or naming every repository. A delivery applied
// before appends nothing, and an authorization revocation appends no such event.
//
// repository_ids lists the numeric GitHub repository ids as decimal strings, the ids the snippet
// route sends in X-Dispatch-Snippet-Repository-ID. With every_repository: true the event names
// every repository and repository_ids is empty.
//
// The event has no issue or project owner. It has null issue_key, empty project and zero seq. It
// sends no wake or NATS subject. The live socket's event feed carries it once the transaction
// commits. The dashboard deletes the GitHub snippet answers it keeps for those repositories, and
// every kept answer without lines, which names no repository. It withdraws those repositories'
// drawn snippets and discards a read of them still in flight, whose answer it neither keeps nor
// draws. It asks for none of them again on a body already open. The event grants no access and
// changes no document node.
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
