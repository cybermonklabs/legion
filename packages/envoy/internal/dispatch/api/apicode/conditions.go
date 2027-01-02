package apicode

// Condition names one condition a request can be refused for. A v2 route, but a test hook,
// declares each refusal it answers as a Refusal, a (condition, code) pair.
//
// Some conditions are cases that many routes meet: what the request names is missing, its body is too
// large, its revision is old. Each such case is one condition, which its declaration (shared) binds to
// its one code. A route that meets the case declares that condition with that code, and none of its
// own, so a caller reads one answer for one case whatever route it called, and a code of its own
// always means another next step. A new kind's missing condition, or any other new case, is declared
// with shared too.
//
// Like a Code it is a struct with an unexported field, so a string does not convert to one.
type Condition struct {
	name string
}

// String is the condition's name, for a test's or a log's message.
func (c Condition) String() string { return c.name }

// Refusal is one refusal a v2 route declares: when Condition holds, the route answers Code.
type Refusal struct {
	Condition Condition
	Code      Code
}

// The things a request names by their kind, in its path, its query or its body, each missing: no row
// holds it, or the caller may not see it. ThingMissing is one that the request names by no kind.
var (
	PushSubscriptionMissing = shared("push subscription not held by the caller", PushSubscriptionNotFound)
	// ThreadMissing is the {id} of a thread mark (PATCH and GET /api/v2/me/marks/thread/{id})
	// that names no visible thread root: no ask, root comment or root message.
	ThreadMissing = shared("thread missing", ThreadNotFound)
	// SourceMapMissing is the {chunk} of GET /assets/{chunk}.js.map that names no source map a
	// build stored: a name that no chunk can have, or one whose map no build stored.
	SourceMapMissing = Condition{"source map missing"}
	// SourceMapNameHoldsNUL is a name in GET /assets/{chunk}.js.map that holds U+0000.
	SourceMapNameHoldsNUL = Condition{"source map name holds a nul character"}
	// SourceMapNameNotUTF8 is a name in GET /assets/{chunk}.js.map that holds a byte that is not
	// UTF-8, answered INVALID_UTF8.
	SourceMapNameNotUTF8 = Condition{"source map name not utf-8"}
)

var (
	PushOriginMissing      = Condition{"push registration has no Origin"}
	PushDisabled           = Condition{"push is off"}
	PushDestinationRefused = Condition{"endpoint does not name an allowed push service"}
	PushDeviceLabelTooLong = Condition{"push device label exceeds its character limit"}
	PushBodyInput          = Condition{"push registration is missing an endpoint or has missing or invalid device keys"}
)

// The conditions of a path value written in no form the object it names takes.
var (
	// RequestKeyMalformed is the {key} of GET /api/v2/request-keys/{key}/received that is no
	// Idempotency-Key: not 1 to IdempotencyKeyMax letters, digits, '.', '_', ':' or '-'.
	RequestKeyMalformed = Condition{"request key malformed"}
	// InvocationKeyMalformed is an invocation id or queried step_key outside the logical key grammar.
	InvocationKeyMalformed = Condition{"invocation id or step key malformed"}
	// InvocationQueryTooLarge is an invocation read naming more step_key values than its query bound.
	InvocationQueryTooLarge = Condition{"invocation step query past its bound"}
)

// The conditions of the revision a write is made over.
var (
	// RevisionMissing is a write that takes effect only over the state its caller read, sent without
	// the revision of that state: an If-Match left out, empty or `*`, an answer to an ask with no
	// expected_edited_at, an upload with no precondition that replaces a document Dispatch can read, or
	// an edit that names no token and removes text that it does not quote.
	RevisionMissing = shared("revision missing", PreconditionRequired)
	// RevisionMoved is such a write with a revision that what it changes no longer stands at, or a
	// revision of what does not exist yet.
	RevisionMoved = shared("revision moved", PreconditionFailed)
)

// The conditions of the state the object a request's path names stands in.
var (
	// RequestKeyNotReceiving is the caller's key under which this process reads no body
	// (receivingBodies).
	RequestKeyNotReceiving = Condition{"request key receiving no body"}
)

// The conditions of a request body's members.
var (
	// ValuePastBound is a request value longer, or holding more items, than its bound.
	ValuePastBound = shared("value past its bound", CapExceeded)
	// SettingValueInvalid is a settings write with a missing or invalid value.
	SettingValueInvalid = Condition{"setting value invalid"}
	// MarkKindUnknown is a mark's kind that is none a mark has.
	MarkKindUnknown = Condition{"mark kind unknown"}
	// MarkStateInvalid is a mark's set or a document mark's read_version the write refuses.
	MarkStateInvalid = Condition{"mark state invalid"}
	// InboxMuteInvalid is a mute request without named rows and their displayed replies, or with restore or filters.
	InboxMuteInvalid = Condition{"inbox mute invalid"}
	// InboxMuteDisabled refuses to create a mute while Inbox mute creation is held.
	InboxMuteDisabled = Condition{"inbox mute creation disabled"}
	// InboxMuteOfAgent is a mute request that names an Agent thread, which has no mute.
	InboxMuteOfAgent = Condition{"inbox mute of an agent thread"}
)

// The conditions of a write another write changed the ground under.
var (
	// MarkStateMoved is a mark write under a token or version the mark no longer stands at.
	MarkStateMoved = Condition{"mark state moved"}
	// TransactionPastBound is a write whose transaction was stopped at the bound of one server
	// transaction before its COMMIT, waiting on a lock another writer held or on its own
	// statements, so it rolled back and wrote nothing.
	TransactionPastBound = Condition{"transaction past its bound"}
	// CommitPastBound is a write whose bound of one server transaction ended while its COMMIT ran,
	// so it may stand.
	CommitPastBound = Condition{"commit past its bound"}
)

// The conditions of what a request names that nothing holds, or that names more than one thing.
var (
	// RefPrefixAmbiguous is a reference's id written short that two items or more carry.
	RefPrefixAmbiguous = shared("reference prefix ambiguous", IDAmbiguous)
)

// The conditions of a service Dispatch relies on.
var (
	// EnvoyUnreachable is a route that needs the Envoy listener, on a Dispatch configured with
	// none or whose listener did not answer.
	EnvoyUnreachable = Condition{"envoy listener unavailable"}
	// EnvoyListRefilling is a route that needs the listener's agent list while the listener
	// refills it.
	EnvoyListRefilling = Condition{"envoy listener refilling"}
	// SourceMapReadsAtCapacity is a source map read (GET /assets/{chunk}.js.map) that took none
	// of the slots of the reads one process runs at once within its wait, or whose read of the
	// store, in a slot, did not end within its bound while its caller still waited.
	SourceMapReadsAtCapacity = Condition{"source map reads at capacity"}
)

// The conditions of a request's path and query that any v2 route can meet.
var (
	// PathUnknown is a path under /api/v2 that no route serves.
	PathUnknown = shared("path unknown", NoRoute)
	// RouteEnded is a method and path that /api/v2 served once and serves no longer.
	RouteEnded = shared("route ended", APIRouteEnded)
	// QueryKeyUndeclared is a query key the route does not declare.
	QueryKeyUndeclared = shared("query key undeclared", QueryKeyUnknown)
	// FormNotServedAtACut is a parameter or a value of one that a read of the present answers and
	// the row does not answer at a past time (apiform.RefuseFormAtCut).
	FormNotServedAtACut = shared("form not served at a cut", AsOfNotServed)
	// QueryOwnersConflict is a query that names two owners, an issue and a document, where the
	// route reads one (GET /api/v2/me/inbox's issue and artifact).
	QueryOwnersConflict = Condition{"query owners conflict"}
	// LimitOutOfBounds is a limit that is no integer within the route's bound.
	LimitOutOfBounds = Condition{"limit out of bounds"}
	// OffsetOutOfBounds is an offset that is no integer within the route's bound.
	OffsetOutOfBounds = Condition{"offset out of bounds"}
	// PositionMalformed is a position parameter that is not one of the route's position field.
	PositionMalformed = shared("position malformed", PositionInvalid)
)

// The conditions of the lists of issues' continuations (GET /api/v2/issues and GET
// /api/v2/projects/{key}/issues).
var (
	// OffsetBesideContinuation is a query that holds the key offset, whatever its value, beside
	// page_token or beside continuation=true.
	OffsetBesideContinuation = Condition{"offset beside a continuation"}
	// PageTokenUnreadable is a page_token that does not decode or whose version is not this
	// server's, that names no continuation, or whose continuation is of another expiry, another
	// route or another project path, or a place that is not above 0 and below the list's total.
	PageTokenUnreadable = shared("page token unreadable", PageTokenInvalid)
	// ContinuationExpired is a page_token whose expiry, or whose continuation's expires_at, is at
	// or before the database's now(), whose continuation names a project the caller does not see
	// now, or whose continuation keeps an issue the caller may no longer read.
	ContinuationExpired = Condition{"continuation expired"}
	// ContinuationOfAnotherCaller is a page_token whose continuation another key owner made
	// (requestKeyLogin).
	ContinuationOfAnotherCaller = Condition{"continuation of another caller"}
	// ContinuationOfOtherFilters is a page_token whose continuation's filter digest is not the
	// request's: another filter value, another option moved or include, or one key's values in
	// another order.
	ContinuationOfOtherFilters = shared("continuation of other filters", PageTokenFilters)
)

// The conditions of who wrote what a request's path names.
var (
	// NotTheAuthor is a write only the author of the post or the ask the path names may make,
	// from a caller that is not that author: the edit and the delete of a comment and of an issue
	// message (PATCH and DELETE /api/v2/comments/{id} and /api/v2/messages/{id}), another
	// session's reword of an ask (PATCH /api/v2/asks/{id}), and another session's resolve or
	// retraction of an approval request, from a credential without the person scope (POST
	// /api/v1/asks/{id}/resolve, and PUT /api/v2/asks/{id}/state with resolved or retracted).
	// Whether the caller wrote the post or the ask is read from its row, so the handler decides
	// it, after the row is found.
	NotTheAuthor = Condition{"caller not the author"}
)

// The conditions of what a deployment configures.
var (
	// TestModelUnserved is a request whose Dispatch-Test-Model header names a test model, on a
	// Dispatch that runs without its test hooks or that lists no test model of that name
	// (DISPATCH_TEST_MODELS).
	TestModelUnserved = Condition{"test model not served"}
)
