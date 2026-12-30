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

var (
//carry:part issues_conditions.go
//carry:part checks_conditions.go
//carry:part issues_conditions.go
)

// The objects a v2 path names, each missing: the path's {key}, {id}, {block_id}, {number} or
// {attempt} names a row Dispatch stores, and that row does not exist. VersionMissing is also the
// version a Define body names (POST /api/v2/definitions's version) that its document does not
// have, which the version routes answer the same way.
var (
	//carry:part issues_conditions.go
	//carry:part projects_conditions.go
	//carry:part documents_conditions.go
	//carry:part asks_conditions.go
	//carry:part posts_conditions.go
	//carry:part legion_conditions.go
	//carry:part posts_conditions.go
	//carry:part priorities_conditions.go
	//carry:part checks_conditions.go
	//carry:part identity_conditions.go
	//carry:part issues_conditions.go
	//carry:part going_conditions.go
	//carry:part documents_conditions.go
	//carry:part posts_conditions.go
	//carry:part identity_conditions.go
	PushSubscriptionMissing = Condition{"push subscription not held by the caller"}
	// ThreadMissing is the {id} of a thread mark (PATCH and GET /api/v2/me/marks/thread/{id})
	// that names no thread's root: no ask, no root comment and no root message.
	ThreadMissing = Condition{"thread missing"}
	//carry:part legion_conditions.go
	//carry:part architecture_conditions.go
	//carry:part search_conditions.go
	// SourceMapMissing is the {file} of GET /api/v2/source-maps/{file} that names no source map
	// a build stored: a name that is no chunk's map (`<chunk>.js.map`), or one no build stored.
	SourceMapMissing = Condition{"source map missing"}
	//carry:part agents_conditions.go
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
	//carry:part agents_conditions.go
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

//carry:part agents_conditions.go

//carry:part issues_conditions.go

//carry:part legion_conditions.go

// The conditions of what the object a request's path names is, where the route serves another.
var (
//carry:part documents_conditions.go
//carry:part posts_conditions.go
)

// The conditions of the state the object a request's path names stands in.
var (
<<<<<<< HEAD
	// MapWalkTooLarge is an issue map walk that reads more descendants than its bound.
	MapWalkTooLarge = Condition{"issue map walk too large"}
	// OwnerIssueClosed is a write a closed issue refuses, into the issue or a row it owns.
	OwnerIssueClosed = Condition{"issue closed"}
	// IssueChecksUnpassed means another kind of non-passing answer makes a close non-retryable.
	IssueChecksUnpassed = Condition{"the issue has a merged pull request and a check of its Verification document does not pass for a reason other than a failed read"}
	// IssueChecksUnread means every non-passing answer is missing because its read failed.
	IssueChecksUnread = Condition{"the issue has a merged pull request and each check of its Verification document that does not pass is one whose read failed"}
	// IssueCloseChecksChanged means no close attempt could confirm the check answers against stored state.
	IssueCloseChecksChanged = Condition{"the close could not confirm the issue's Verification check answers against stored state on any attempt"}
	// IssueCloseBasisMoves means the request would change which pull requests decide the checks.
	IssueCloseBasisMoves = Condition{"closing the issue and changing the pull requests that decide its Verification checks in the same write"}
	// PostWithdrawn is a write that would put text on a post its author deleted, or under it.
	PostWithdrawn = Condition{"post deleted"}
	// DocumentDeleted is a request that reads or writes a document an earlier build's delete
	// marked, or that writes under the name or the slug such a document holds.
	DocumentDeleted = Condition{"document deleted"}
	// ArtifactTouched is the removal of an issue document that holds writing, a later version, an
	// unsettled edit or anything that names it, or of the spec, a role document or an artifact that
	// is no document.
	ArtifactTouched = Condition{"document touched"}
	// ProjectDocumentRemoved is a project's document on the removal of an untouched issue document.
	ProjectDocumentRemoved = Condition{"removal of a project document"}
	// RestoreWithheld is a restore of a document, which this Dispatch refuses.
	RestoreWithheld = Condition{"restore withheld"}
	// EarlierPageWrite is a write of document text from an earlier page, one that names its build
	// and not the document-delete capability, to a document whose count of deletes is above 0: the
	// page cannot see the delete, so its text can predate it.
	EarlierPageWrite = Condition{"earlier page's text to a deleted document"}
	// DeletedSinceRead is a write of a document's content made at a count of deletes other than
	// the document's, from a caller that is no earlier page: the document was deleted after the
	// caller read it, so the write can carry text the delete took away.
	DeletedSinceRead = Condition{"document deleted since its read"}
	// NoSettledVersion is a review or an approval request of a document that has no settled
	// version yet.
	NoSettledVersion = Condition{"no settled version"}
	// VerificationDocumentMissing is an approval request with include_verification on an issue that
	// has no Verification document.
	VerificationDocumentMissing = Condition{"no verification document"}
	// ApprovalOfPlan is an approval request of an issue's plan, which a plan review approves.
	ApprovalOfPlan = Condition{"approval request of a plan"}
	// ApprovalWaitsOnPerson is a renewed approval request that would rewrite the card of a request
	// that waits on its person.
	ApprovalWaitsOnPerson = Condition{"approval request rewritten while it waits on its person"}
	// SpecFormBroken is an approval request, or an approval, of a document a root of The Spec
	// covers whose text breaks the form of The Spec (refuseSpecForm).
	SpecFormBroken = Condition{"text breaks the form of The Spec"}
	// PersonPodDecision is a person's own decision on an ask, an answer, an approval, a decline, a
	// hand-on to another person or the close of another session's approval request, made under a
	// person's pod's broker token: an agent in that person's pod, which acts for them but is not
	// the person deciding (recordAnswer, recordDecline, handAskOn, recordResolution).
	PersonPodDecision = Condition{"a person's decision on an ask made under a person's pod's token"}
	// DocumentOpenInRoom is the rebuild of a document a room holds open.
	DocumentOpenInRoom = Condition{"document open in a room"}
	// DocumentHistoryLoads is the rebuild of a document whose history loads.
	DocumentHistoryLoads = Condition{"document history loads"}
	// ReviewedVersionMoved is a review naming the version its caller read, where the review would
	// record another.
	ReviewedVersionMoved = Condition{"reviewed version moved"}
	// SessionNotSubscribed is the unsubscription of a session that holds no topic of the owner.
	SessionNotSubscribed = Condition{"session not subscribed"}
	// TopicNotRemovable is the unsubscription of a session that only a broader topic matches.
	TopicNotRemovable = Condition{"topic not removable"}
	// UnsubscribeUnproven is the unsubscription of a session by a credential that neither proves
	// that session nor holds the person scope.
	UnsubscribeUnproven = Condition{"unsubscription by a credential that neither proves the session nor holds the person scope"}
	// UnsubscribeFromEarlierPage is an unsubscription from a page that names its build and not the
	// unsubscribe-request capability: that page would say "unsubscribed" for a request.
	UnsubscribeFromEarlierPage = Condition{"unsubscription from a page that predates requests"}
=======
	//carry:part issues_conditions.go
	//carry:part checks_conditions.go
	//carry:part posts_conditions.go
	//carry:part documents_conditions.go
	//carry:part identity_conditions.go
	//carry:part documents_conditions.go
	//carry:part agents_conditions.go
>>>>>>> origin/main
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
	//carry:part issues_conditions.go
	//carry:part posts_conditions.go
	//carry:part documents_conditions.go
	//carry:part posts_conditions.go
	//carry:part asks_conditions.go
	//carry:part documents_conditions.go
	//carry:part posts_conditions.go
	//carry:part legion_conditions.go
	//carry:part identity_conditions.go
	// MarkKindUnknown is a mark's kind that is none a mark has.
	MarkKindUnknown = Condition{"mark kind unknown"}
	// MarkStateInvalid is a mark's set or a document mark's read_version the write refuses.
	MarkStateInvalid = Condition{"mark state invalid"}
	//carry:part asks_conditions.go
	//carry:part legion_conditions.go
)

// The conditions of who the caller is, where the route takes only some callers.
var (
//carry:part identity_conditions.go
//carry:part posts_conditions.go
//carry:part legion_conditions.go
//carry:part posts_conditions.go
//carry:part legion_conditions.go
//carry:part issues_conditions.go
//carry:part agents_conditions.go
//carry:part issues_conditions.go
//carry:part deploys_conditions.go
//carry:part posts_conditions.go
//carry:part agents_conditions.go
)

//carry:part posts_conditions.go

// The conditions of a write another write changed the ground under.
var (
	//carry:part documents_conditions.go
	//carry:part posts_conditions.go
	// MarkStateMoved is a mark write under a token or version the mark no longer stands at.
	MarkStateMoved = Condition{"mark state moved"}
	//carry:part posts_conditions.go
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
	//carry:part posts_conditions.go
	//carry:part graph_conditions.go
	// RefPrefixAmbiguous is a reference's id written short that two items or more carry.
	RefPrefixAmbiguous = Condition{"reference prefix ambiguous"}
	//carry:part asks_conditions.go
	//carry:part checks_conditions.go
	//carry:part issues_conditions.go
	//carry:part checks_conditions.go
	//carry:part github_conditions.go
	//carry:part asks_conditions.go
	//carry:part documents_conditions.go
	//carry:part asks_conditions.go
	//carry:part documents_conditions.go
	//carry:part posts_conditions.go
)

// The conditions of what a write puts into a document, or of the document it writes into.
var (
//carry:part documents_conditions.go
//carry:part asks_conditions.go
//carry:part checks_conditions.go
//carry:part documents_conditions.go
//carry:part asks_conditions.go
//carry:part posts_conditions.go
//carry:part documents_conditions.go
)

// The conditions of an issue's write and of the members of an issue's body.
var (
//carry:part issues_conditions.go
//carry:part going_conditions.go
//carry:part issues_conditions.go
//carry:part documents_conditions.go
//carry:part graph_conditions.go
)

// The conditions of a check result's record and retraction, and of a step's and a plan's write.
var (
//carry:part checks_conditions.go
//carry:part legion_conditions.go
)

//carry:part asks_conditions.go

// The conditions of what a search, a going request, a related search and an opened hit name.
var (
//carry:part search_conditions.go
//carry:part going_conditions.go
//carry:part projects_conditions.go
//carry:part asks_conditions.go
//carry:part search_conditions.go
)

// The conditions of what a project, an architecture source and a priority write
// refuses.
var (
//carry:part projects_conditions.go
//carry:part architecture_conditions.go
//carry:part priorities_conditions.go
)

// The conditions of the GitHub App's repository reads and of the secrets broker's relays.
var (
//carry:part github_conditions.go
//carry:part delivery_conditions.go
//carry:part checks_conditions.go
//carry:part identity_conditions.go
)

//carry:part identity_conditions.go

// The conditions of a service Dispatch relies on.
var (
	// EnvoyUnreachable is a route that needs the Envoy listener, on a Dispatch configured with
	// none or whose listener did not answer.
	EnvoyUnreachable = Condition{"envoy listener unavailable"}
	// EnvoyListRefilling is a route that needs the listener's agent list while the listener
	// refills it.
	EnvoyListRefilling = Condition{"envoy listener refilling"}
	//carry:part documents_conditions.go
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
	//carry:part issues_conditions.go
)

// The conditions of what a request names outside its path.
var (
//carry:part documents_conditions.go
//carry:part projects_conditions.go
//carry:part graph_conditions.go
//carry:part delivery_conditions.go
//carry:part legion_conditions.go
)

// The conditions of what the caller's credential covers.
var (
//carry:part projects_conditions.go
//carry:part identity_conditions.go
//carry:part projects_conditions.go
//carry:part identity_conditions.go
//carry:part legion_conditions.go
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
	//carry:part search_conditions.go
)

//carry:part graph_conditions.go

// The conditions of what a deployment configures.
var (
	//carry:part identity_conditions.go
	//carry:part delivery_conditions.go
	//carry:part asks_conditions.go
	//carry:part documents_conditions.go
	// TestModelUnserved is a request whose Dispatch-Test-Model header names a test model, on a
	// Dispatch that runs without its test hooks or that lists no test model of that name
	// (DISPATCH_TEST_MODELS).
	TestModelUnserved = Condition{"test model not served"}
)

//carry:part asks_conditions.go

// The conditions of a person's Define and of the words a person asked about.
var (
//carry:part documents_conditions.go
//carry:part search_conditions.go
//carry:part posts_conditions.go
)

// The conditions of who may see a project and who changes that: a project's access record, the
// deployment's members, the secrets broker's access answers, and the projects a personal token
// lists.
var (
//carry:part projects_conditions.go
//carry:part identity_conditions.go
//carry:part projects_conditions.go
)

//carry:part graph_conditions.go
