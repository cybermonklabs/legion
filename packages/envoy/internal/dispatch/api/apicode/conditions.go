package apicode

// Condition names one condition a request can be refused for. A v2 route but a row of the
// INFRA-979 tree, which keeps its /api/v1 answers, and a test hook,
// declares a refusal it answers as a Refusal, a (condition, code) pair, so one condition gets
// one code on every route that declares it (dispatch://INFRA-4071/spec R7). Like a Code it is a
// struct with an unexported field, so a string does
// not convert to one.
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

// The objects a v2 path names, each missing: the path's {key}, {id}, {block_id}, {number} or
// {attempt} names a row Dispatch stores, and that row does not exist. VersionMissing is also the
// version a Define body names (POST /api/v2/definitions's version) that its document does not
// have, which the version routes answer the same way.
var (
	PushSubscriptionMissing = Condition{"push subscription not held by the caller"}
	// ThreadMissing is the {id} of a thread mark (PATCH and GET /api/v2/me/marks/thread/{id})
	// that names no thread's root: no ask, no root comment and no root message.
	ThreadMissing = Condition{"thread missing"}
	// SourceMapMissing is the {file} of GET /api/v2/source-maps/{file} that names no source map
	// a build stored: a name that is no chunk's map (`<chunk>.js.map`), or one no build stored.
	SourceMapMissing = Condition{"source map missing"}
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
)

// The conditions of a request's headers.
var (
	// IfMatchMissing is a write that takes effect only over the state its caller read, sent with
	// no If-Match naming an ETag of that state: none at all, an empty one, or `*`.
	IfMatchMissing = Condition{"If-Match missing"}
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
	ValuePastBound = Condition{"value past its bound"}
	// SettingValueInvalid is a settings write with a missing or invalid value.
	SettingValueInvalid = Condition{"setting value invalid"}
	// MarkKindUnknown is a mark's kind that is none a mark has.
	MarkKindUnknown = Condition{"mark kind unknown"}
	// MarkStateInvalid is a mark's set or a document mark's read_version the write refuses.
	MarkStateInvalid = Condition{"mark state invalid"}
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
	RefPrefixAmbiguous = Condition{"reference prefix ambiguous"}
)

// The conditions of a service Dispatch relies on.
var (
	// EnvoyUnreachable is a route that needs the Envoy listener, on a Dispatch configured with
	// none or whose listener did not answer.
	EnvoyUnreachable = Condition{"envoy listener unavailable"}
	// EnvoyListRefilling is a route that needs the listener's agent list while the listener
	// refills it.
	EnvoyListRefilling = Condition{"envoy listener refilling"}
	// SourceMapReadsAtCapacity is a source map read (GET /api/v2/source-maps/{file}) that took none
	// of the slots of the reads one process runs at once within its wait, or whose read of the
	// store, in a slot, did not end within its bound while its caller still waited.
	SourceMapReadsAtCapacity = Condition{"source map reads at capacity"}
)

// The conditions many v2 routes share (R4, R5 and R7 of dispatch://INFRA-4071/spec).
var (
	// PathUnknown is a path under /api/v2 that no route serves.
	PathUnknown = Condition{"path unknown"}
	// QueryKeyUndeclared is a query key the route does not declare.
	QueryKeyUndeclared = Condition{"query key undeclared"}
	// AsOfUnreadable is an as_of the gate cannot read, one sent more than once, or a cut later than
	// the database's present time (asOfGate), on the one /api/v2 row that answers as_of, GET
	// /api/v2/me/inbox (dispatch://INFRA-1152/artifact/plan-md, decision 18).
	AsOfUnreadable = Condition{"as_of unreadable"}
	// QueryOwnersConflict is a query that names two owners, an issue and a document, where the
	// route reads one (GET /api/v2/me/inbox's issue and artifact).
	QueryOwnersConflict = Condition{"query owners conflict"}
	// LimitOutOfBounds is a limit that is no integer within the route's bound.
	LimitOutOfBounds = Condition{"limit out of bounds"}
	// OffsetOutOfBounds is an offset that is no integer within the route's bound.
	OffsetOutOfBounds = Condition{"offset out of bounds"}
	// PositionMalformed is a position parameter that is not one of the route's position field.
	PositionMalformed = Condition{"position malformed"}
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
