// Package apicode is the declared list of the codes Dispatch's API refuses a request with.
// Each code that needs more than its name carries a doc comment that defines its meaning.
//
// A Code is a struct with unexported fields, so no package but this one makes a code, and a string
// literal does not convert to one: the API's error writers take a Code.
// Each code carries the name and status it answers under /api/v2
// and the name and status it answers under /api/v1, which is the literal and the status that site
// wrote before this list existed, but for the four v1 pairs new with it: API_V1_ENDED,
// ORIGIN_REFUSED, QUERY_KEY_UNKNOWN and STATE_INVALID (TestV1CodesAreTheCodesOfC8a44f97 holds the
// v1 pairs to the codes of c8a44f97, to those later merges on main added, and to the exceptions it
// names, v1CodeExceptions). Most codes answer alike in both versions.
package apicode

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
)

// The codes both versions answer alike: the name and the status the /api/v1 sites wrote.
var (
	//carry:part posts_codes.go
	//carry:part identity_codes.go
	//carry:part issues_codes.go
	//carry:part agents_codes.go
	//carry:part identity_codes.go
	//carry:part posts_codes.go
	//carry:part issues_codes.go
	//carry:part documents_codes.go
	//carry:part asks_codes.go
	//carry:part documents_codes.go
	//carry:part identity_codes.go
	//carry:part documents_codes.go
	//carry:part asks_codes.go
	//carry:part issues_codes.go
	//carry:part asks_codes.go
	//carry:part graph_codes.go
	//carry:part issues_codes.go
	//carry:part posts_codes.go
	//carry:part identity_codes.go
	//carry:part checks_codes.go
	//carry:part issues_codes.go
	//carry:part posts_codes.go
	//carry:part issues_codes.go
	DatabaseUnavailable = both("DATABASE_UNAVAILABLE", http.StatusServiceUnavailable)
	//carry:part posts_codes.go
	//carry:part documents_codes.go
	//carry:part posts_codes.go
	//carry:part delivery_codes.go
	//carry:part deploys_codes.go
	//carry:part identity_codes.go
	//carry:part documents_codes.go
	//carry:part issues_codes.go
	//carry:part documents_codes.go
	EnvoyRefilling         = both("ENVOY_REFILLING", http.StatusServiceUnavailable)
	EnvoyUnavailable       = both("ENVOY_UNAVAILABLE", http.StatusServiceUnavailable)
	EnvoyUnsubscribeFailed = both("ENVOY_UNSUBSCRIBE_FAILED", http.StatusBadGateway)
	//carry:part asks_codes.go
	//carry:part issues_codes.go
	FeatureOff = both("FEATURE_OFF", http.StatusNotFound)
	//carry:part documents_codes.go
	//carry:part asks_codes.go
	//carry:part issues_codes.go
	//carry:part agents_codes.go
	//carry:part github_codes.go
	//carry:part going_codes.go
	//carry:part legion_codes.go
	//carry:part documents_codes.go
	// InternalError is INTERNAL. It is not named after the code alone: the leak guard's
	// private-host rule (.github/private-names.toml, private_host_rule) reads a selector of that
	// name followed by a method call as a host under the internal domain, and refuses the push.
	InternalError = both("INTERNAL", http.StatusInternalServerError)
	//carry:part issues_codes.go
	//carry:part documents_codes.go
	//carry:part asks_codes.go
	//carry:part documents_codes.go
	//carry:part asks_codes.go
	//carry:part search_codes.go
	InvalidBody = both("INVALID_BODY", http.StatusBadRequest)
	//carry:part checks_codes.go
	//carry:part issues_codes.go
	//carry:part posts_codes.go
	//carry:part identity_codes.go
	//carry:part issues_codes.go
	InvalidJSON = both("INVALID_JSON", http.StatusBadRequest)
	//carry:part agents_codes.go
	//carry:part documents_codes.go
	//carry:part search_codes.go
	// InvalidKind refuses a mark whose kind the route does not accept, listing the allowed
	// kinds. The decoder takes kind from the path when declared there, otherwise from
	// the body. See apiRoute.decoded.
	InvalidKind = both("INVALID_KIND", http.StatusBadRequest)
	// InvalidLimit refuses a query limit that is not one integer within the route's bounds
	// and names the bound (apiRoute.decoded).
	InvalidLimit = both("INVALID_LIMIT", http.StatusBadRequest)
	//carry:part documents_codes.go
	//carry:part posts_codes.go
	//carry:part search_codes.go
	// InvalidOffset refuses a query offset that is not one nonnegative integer (apiRoute.decoded).
	InvalidOffset = both("INVALID_OFFSET", http.StatusBadRequest)
	//carry:part documents_codes.go
	//carry:part issues_codes.go
	//carry:part projects_codes.go
	// InvalidQuery refuses an unreadable query or an inadmissible query value, naming the
	// key and what it accepts: an allowed enum member or sort field, true or false, an
	// RFC 3339 time, an integer in range, or one value for a key that may not repeat.
	// Decoded routes use [InvalidLimit] and [InvalidOffset] for their pagination bounds.
	// See apiRoute.decoded for which routes use the decoder. Delivery reads in both versions
	// can instead report this code in their handlers:
	// an invalid RFC 3339 from, to or at, or a window that is empty or exceeds
	// api.maxDeliveryWindow, gets this code.
	InvalidQuery = both("INVALID_QUERY", http.StatusBadRequest)
	//carry:part graph_codes.go
	//carry:part github_codes.go
	//carry:part asks_codes.go
	//carry:part documents_codes.go
	//carry:part legion_codes.go
	//carry:part issues_codes.go
	//carry:part agents_codes.go
	InvalidSince = both("INVALID_SINCE", http.StatusBadRequest)
	InvalidState = both("INVALID_STATE", http.StatusBadRequest)
	//carry:part issues_codes.go
	//carry:part posts_codes.go
	InvalidUpdatedSince = both("INVALID_UPDATED_SINCE", http.StatusBadRequest)
	//carry:part issues_codes.go
	// InvalidUTF8 refuses bytes PostgreSQL cannot store as text in a multipart upload's field,
	// Markdown file or binary file part's Content-Type ("file Content-Type"), or in an API
	// path or query parameter (for example %FF). JSON decoding replaces invalid UTF-8 with
	// U+FFFD rather than giving this code. As with [NULCharacter], the message names the
	// field and its one-based UTF-16 position; it also names the invalid byte. Nothing is written.
	InvalidUTF8 = both("INVALID_UTF8", http.StatusBadRequest)
	//carry:part documents_codes.go
	//carry:part issues_codes.go
	//carry:part checks_codes.go
	//carry:part issues_codes.go
	JSONContentType = both("JSON_CONTENT_TYPE", http.StatusUnsupportedMediaType)
	KeyNotReceiving = both("KEY_NOT_RECEIVING", http.StatusNotFound)
	//carry:part issues_codes.go
	//carry:part legion_codes.go
	//carry:part posts_codes.go
	//carry:part issues_codes.go
	//carry:part checks_codes.go
	//carry:part posts_codes.go
	//carry:part asks_codes.go
	// NotAuthor refuses an edit or deletion of a comment or issue message by anyone other than
	// its author. It also refuses rewording an ask by a caller who is neither its asking
	// session nor a credential with the person scope.
	NotAuthor = both("NOT_AUTHOR", http.StatusForbidden)
	//carry:part documents_codes.go
	// NotFound means the requested item was not found, or, in /api/v1, that no route serves
	// the method and path ("no route for …"). /api/v2 uses [NoRoute] for the latter.
	NotFound = both("NOT_FOUND", http.StatusNotFound)
	//carry:part documents_codes.go
	//carry:part agents_codes.go
	//carry:part documents_codes.go
	// NULCharacter refuses U+0000, which PostgreSQL cannot store in text or jsonb, in
	// a decoded API JSON body's strings (including member names), the fields or Markdown file
	// of a multipart upload, and API path and query parameters. The check does not depend on
	// whether the handler uses the field or member. The message names the location (for
	// example title, options[1].label, file, path parameter session_id or query parameter
	// label), escapes U+0000 in a supplied name as \u0000 and reports a one-based UTF-16
	// position. Nothing is written.
	// Browser edits to the live document use a different path: document reads and saved
	// versions replace U+0000 with U+FFFD, as CommonMark does, including in block IDs, anchor
	// quotes and ask questions and options. Plain quotes, # Title quotes and heading:
	// anchors match the normalized text.
	NULCharacter = both("NUL_CHARACTER", http.StatusBadRequest)
	//carry:part identity_codes.go
	OwnerInvalid = both("OWNER_INVALID", http.StatusBadRequest)
	//carry:part issues_codes.go
	//carry:part identity_codes.go
	PushOff                  = both("PUSH_OFF", http.StatusNotFound)
	PushEndpointRefused      = both("PUSH_ENDPOINT_REFUSED", http.StatusBadRequest)
	PushSubscriptionNotFound = both("PUSH_SUBSCRIPTION_NOT_FOUND", http.StatusNotFound)
	//carry:part documents_codes.go
	//carry:part legion_codes.go
	//carry:part issues_codes.go
	//carry:part posts_codes.go
	// PreconditionFailed means a write's precondition no longer holds. For
	// PUT /api/v2/comments/{id}/body, another save or block-index pass changed the body ETag
	// after the caller read it. Nothing is written; the message names the current ETag and
	// directs the caller to GET /api/v2/comments/{id}/body again (api.commentBodyMovedRefusal).
	PreconditionFailed = both("PRECONDITION_FAILED", http.StatusConflict)
	//carry:part issues_codes.go
	//carry:part priorities_codes.go
	//carry:part projects_codes.go
	//carry:part identity_codes.go
	//carry:part posts_codes.go
	//carry:part issues_codes.go
	//carry:part documents_codes.go
	//carry:part graph_codes.go
	//carry:part documents_codes.go
	//carry:part posts_codes.go
	RequestBodyUnreadable = both("REQUEST_BODY_UNREADABLE", http.StatusBadRequest)
	RequestTooLarge       = both("REQUEST_TOO_LARGE", http.StatusRequestEntityTooLarge)
	//carry:part issues_codes.go
	//carry:part documents_codes.go
	//carry:part checks_codes.go
	//carry:part identity_codes.go
	//carry:part checks_codes.go
	//carry:part documents_codes.go
	//carry:part legion_codes.go
	//carry:part posts_codes.go
	//carry:part issues_codes.go
	//carry:part search_codes.go
	//carry:part agents_codes.go
	//carry:part posts_codes.go
	//carry:part identity_codes.go
	ShuttingDown    = both("SHUTTING_DOWN", http.StatusServiceUnavailable)
	SlowWriteCutOff = both("SLOW_WRITE_CUT_OFF", http.StatusServiceUnavailable)
	//carry:part asks_codes.go
	//carry:part architecture_codes.go
	//carry:part documents_codes.go
	StateStale = both("STATE_STALE", http.StatusConflict)
	//carry:part agents_codes.go
	//carry:part documents_codes.go
	//carry:part github_codes.go
	//carry:part posts_codes.go
	ThreadIDInput = both("THREAD_ID_INPUT", http.StatusBadRequest)
	//carry:part identity_codes.go
	// TransactionOutcomeUnknown is a write whose bound of one server transaction ended while its
	// COMMIT ran, so it may stand: a read shows whether it does.
	TransactionOutcomeUnknown = both("TRANSACTION_OUTCOME_UNKNOWN", http.StatusServiceUnavailable)
	// TransactionTimeout is a write whose transaction was stopped at the bound of one server
	// transaction before its COMMIT, so it rolled back and wrote nothing.
	TransactionTimeout = both("TRANSACTION_TIMEOUT", http.StatusServiceUnavailable)
	//carry:part posts_codes.go
	//carry:part identity_codes.go
	//carry:part checks_codes.go
	//carry:part documents_codes.go
	WebBuildRequired = both("WEB_BUILD_REQUIRED", http.StatusBadRequest)
)

// The refusals of an opened hit, POST /api/v1/search-records/{id}/opened-hits and its /api/v2
// path, the hit a person opened from a search's answer in the command bar (the api package's
// search_opened_hits.go). One row serves both versions, so both answer each code alike.
var (
//carry:part search_codes.go

//carry:part graph_codes.go
)

// The codes the contracts package names for its clients, whose names are those constants, so a
// client's code and the server's cannot drift apart.
var (
	KeyReused    = both(contracts.IdempotencyKeyReused, http.StatusUnprocessableEntity)
	KeyInFlight  = both(contracts.IdempotencyKeyInFlight, http.StatusConflict)
	KeyCommitted = both(contracts.IdempotencyKeyCommitted, http.StatusConflict)
	KeyInvalid   = both(contracts.IdempotencyKeyInvalid, http.StatusBadRequest)
	// IDAmbiguous means an ID prefix has several matches and no exact match wins (refs.ResolvePrefix).
	// The caller can supply more of the ID. The response lists matches as refs.Candidate,
	// with first_line omitted for direct messages the caller cannot read (refs.Viewer).
	// See api.server.resolveIDPrefixes for path values and api.server.wholeID for reference queries.
	// Path resolution does not rewrite body IDs or artifact query filters.
	IDAmbiguous = both(contracts.IDAmbiguous, http.StatusConflict)
	//carry:part identity_codes.go
	// AsOfNotServed is an as_of sent to a row that holds no history (asOfGate): a /api/v1 route
	// that does not answer as_of, and a row marked OfINFRA979 at either path, whose query the
	// decoder does not read. Another /api/v2 row refuses as_of as it refuses any key it does
	// not declare (QueryKeyUnknown).
	AsOfNotServed = both(contracts.DispatchAsOfNotServed, http.StatusBadRequest)
	//carry:part legion_codes.go

	// AnswerNotKept answers a repeat of a keyed write whose first answer could not be kept, with
	// the status that first answer had (request_keys.go): its status is the call's, so
	// writeErrorAt writes it.
	AnswerNotKept = statusFromCall(contracts.IdempotencyAnswerNotKept)
)

//carry:part identity_codes.go

// The router's codes, which it writes in front of the routes, /api/v2 and /api/v1 alike.
var (
	// OriginRefused is the cookie-origin guard's 403 for a write a session cookie carries from
	// another origin, which answered no code before /api/v2 (R3.2).
	OriginRefused = both("ORIGIN_REFUSED", http.StatusForbidden)
	//carry:part identity_codes.go
	// ForwardedForInvalid is the 400 the router answers a
	// request from a trusted proxy (DISPATCH_TRUSTED_PROXY_RANGES) whose X-Forwarded-For that proxy
	// could not have written (routes' resolveClientAddress).
	ForwardedForInvalid = both("FORWARDED_FOR_INVALID", http.StatusBadRequest)
)

// The codes of a person's Rewrite and Define (the api package's ask_rewrite.go, definitions.go and
// reader_words.go) and of the test model hook (test_model.go). Each of their routes is a row served
// at /api/v1 and /api/v2 by one declaration, so each code answers alike in both versions.
var (
	//carry:part asks_codes.go
	//carry:part documents_codes.go
	//carry:part asks_codes.go
	//carry:part documents_codes.go
	//carry:part search_codes.go
	// TestModelRefused refuses a request whose Dispatch-Test-Model header names a test model, on
	// a server without its test hooks or naming one DISPATCH_TEST_MODELS does not list.
	TestModelRefused = both("TEST_MODEL_REFUSED", http.StatusBadRequest)
)

// The codes of who may see a project and who changes that: a project's access (the api package's
// project_access.go), the members (members.go), the secrets broker's access answers
// (access_answer.go), and the list of projects a personal token's mint gives it (tokenProjects).
// Each of their routes is a row served at /api/v1 and /api/v2 by one declaration, and the
// token's mint answers alike at both, so each code answers alike in both versions.
var (
//carry:part projects_codes.go
//carry:part identity_codes.go
//carry:part projects_codes.go
)

// The codes /api/v1 wrote at two statuses, or for two conditions /api/v2 tells apart: a
// constant with the v1 name and status its sites wrote, and a v2 name of its own.
var (
	// CapExceeded is a field, a block or a count past its cap (capExceededError,
	// countExceededError, blockBoundError).
	CapExceeded = both("CAP_EXCEEDED", http.StatusBadRequest)
	// CapExceededTooLarge is a body, an upload or a document past its size bound, which /api/v1
	// answered with the field cap's code at 413. /api/v2 answers it as it answers a JSON body past
	// its bound (RequestTooLarge).
	CapExceededTooLarge = renamed("CAP_EXCEEDED", http.StatusRequestEntityTooLarge, "REQUEST_TOO_LARGE")

	//carry:part documents_codes.go

	//carry:part issues_codes.go

	//carry:part documents_codes.go

	//carry:part asks_codes.go
)

// The decoder's codes that no route of c8a44f97 answered (decode_v2.go). /api/v1 answers them
// at the /api/v1 path of a row served in both versions that the decoder reads
// (apiRoute.decoded), which it reads as it reads the row's /api/v2 path, since a new row is
// served in both versions by one declaration; another /api/v1 route ignores a key it does not read, as it always did.
var (
	// QueryKeyUnknown refuses a query key a decoded route does not declare, before its
	// handler reads or writes anything. The body has code, error, key (the offending key)
	// and declared (every accepted key, including session, sorted). See apiRoute.decoded.
	QueryKeyUnknown = both("QUERY_KEY_UNKNOWN", http.StatusBadRequest)
	// StateInvalid refuses an absent or unrecognized state in a body keyed by state,
	// such as PUT to a /state route. The decoder lists the accepted states. See apiRoute.decoded.
	StateInvalid = both("STATE_INVALID", http.StatusBadRequest)
)

// The refusals of a row served in both versions that no route of c8a44f97 answered. /api/v1
// answers each at that row's /api/v1 path as /api/v2 answers it at the row's /api/v2 path (a new
// row is served in both versions by one declaration), while every route of the /api/v1 table
// keeps the answer it gave.
var (
//carry:part issues_codes.go
//carry:part legion_codes.go
//carry:part identity_codes.go
)

// The codes only /api/v2 answers.
var (
	// NoRoute means no /api/v2 route serves the method and path. The response hints
	// "GET /api/v2 lists every route". /api/v1 answers [NotFound] in this case.
	NoRoute = v2Only("NO_ROUTE", http.StatusNotFound)
	// PositionInvalid refuses a log's after beyond its last written position, or an after or
	// before that does not match the format of the log's position field. /api/v2 alone uses
	// this code and the message names the parameter and position field.
	PositionInvalid = v2Only("POSITION_INVALID", http.StatusBadRequest)
	//carry:part legion_codes.go
	// PreconditionRequired is a write that takes effect only over the state its caller read, and
	// whose If-Match names no ETag of that state: PUT /api/v2/comments/{id}/body sent with none, or
	// with `*` (the api package's ifMatchMissingRefusal).
	PreconditionRequired = v2Only("PRECONDITION_REQUIRED", http.StatusBadRequest)
	//carry:part projects_codes.go
	//carry:part identity_codes.go

	//carry:part legion_codes.go

	//carry:part going_codes.go

	//carry:part asks_codes.go
	//carry:part identity_codes.go
	//carry:part posts_codes.go
	//carry:part identity_codes.go
	// ThreadNotFound is a thread mark's {id} that names no ask, root comment or root message
	// (ThreadMissing): /api/v1 wrote nothing for such an id and answered 204. It also answers the
	// thread of an ask its caller cannot see ([IssueNotFound]).
	ThreadNotFound = v2Only("THREAD_NOT_FOUND", http.StatusNotFound)
	// SourceMapNotFound is a {file} of GET /api/v2/source-maps/{file} that names no source map a
	// build stored: a name that is no chunk's map (`<chunk>.js.map`), or one no build stored.
	SourceMapNotFound = v2Only("SOURCE_MAP_NOT_FOUND", http.StatusNotFound)
	// SourceMapsBusy is a source map read (GET /api/v2/source-maps/{file}) that took none of the
	// slots of the reads one process runs at once within its wait, or whose read of the store, in a
	// slot, did not end within its bound while its caller still waited. It carries Retry-After.
	SourceMapsBusy = v2Only("SOURCE_MAPS_BUSY", http.StatusServiceUnavailable)

	// The refusals of the lists of issues' continuations (GET /api/v2/issues and GET
	// /api/v2/projects/{key}/issues): a later page read by its
	// page_token, and an offset beside it or beside a first page's continuation=true.
	//
	// PageTokenInvalid is a page_token that does not decode, names no continuation, names another
	// route or project path, or names a place outside its list.
	PageTokenInvalid = v2Only("PAGE_TOKEN_INVALID", http.StatusBadRequest)
	// PageTokenFilters is a page_token another filter set made: the request's filters or its
	// options moved and include are not those its first page read the list with.
	PageTokenFilters = v2Only("PAGE_TOKEN_FILTERS", http.StatusBadRequest)
	// PageTokenCaller is a page_token another caller made: another key owner's continuation.
	PageTokenCaller = v2Only("PAGE_TOKEN_CALLER", http.StatusBadRequest)
	// PageTokenOffset is a query that holds the key offset, whatever its value, beside page_token
	// or beside continuation=true: the token's place is the page's offset.
	PageTokenOffset = v2Only("PAGE_TOKEN_OFFSET", http.StatusBadRequest)
	// PageTokenExpired is a page_token whose list is past its expiry, 15 minutes after its first
	// page, whether or not the server still holds it, whose first page's reader saw a project the
	// caller does not see now, or whose list holds an issue the caller may no longer read: the list
	// is gone for the caller, as a 410 says, and the reader starts again from the first page.
	PageTokenExpired = v2Only("PAGE_TOKEN_EXPIRED", http.StatusGone)

	//carry:part legion_codes.go
)

//carry:part identity_codes.go

// The codes only /api/v1 answers.
var (
	// APIV1Ended refuses a path under /api/v1 once DISPATCH_API_V1_END takes effect (R3.4).
	// The response's hint is "GET /api/v2".
	APIV1Ended = v1Only("API_V1_ENDED", http.StatusGone)

	//carry:part documents_codes.go

	// The refusals of a read at a past time that answers as_of: every such /api/v1 route, and the
	// one /api/v2 row that answers it, GET /api/v2/me/inbox; the rest of /api/v2 stands at main's
	// freeze. InvalidAsOf is an as_of the gate cannot read, one sent more than once, or a cut
	// later than the database's present time (asOfGate); AsOfSearchNotFilled is a search at a cut
	// that the keyword table's fill has not reached (writeSearchNotFilled).
	InvalidAsOf = both(contracts.DispatchInvalidAsOf, http.StatusBadRequest)
	//carry:part search_codes.go

	//carry:part checks_codes.go

	//carry:part posts_codes.go

	//carry:part documents_codes.go

	//carry:part graph_codes.go

	//carry:part asks_codes.go

	//carry:part agents_codes.go
)
