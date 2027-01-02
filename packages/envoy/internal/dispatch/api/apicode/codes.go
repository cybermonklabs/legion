// Package apicode is the declared list of the codes Dispatch's API refuses a request with.
//
// A Code is a struct with unexported fields, so no package but this one makes a code, and a string
// literal does not convert to one: the API's error writers take a Code.
// Each code carries the name and status it answers under /api/v2
// and the name and status it answers under /api/v1, which TestV1CodesAreTheCodesOfC8a44f97 holds to
// a pair c8a44f97 or a later merge on main wrote, a file of the api package's testdata/v1-codes/
// lists, or v1CodeExceptions or a file of its testdata/v1-code-exceptions/ names. Most codes answer
// alike in both versions.
//
// Three kinds of code belong to no API version, so InV1 and InV2 are false for each. A server code
// is answered off the API (the sign-in routes, the dashboard, the GitHub proxy, a test hook) under
// one name and one status whatever the version (ServerName, ServerStatus). A frame code is the name
// of a live-socket frame, which has no status (FrameName). A relayed code is the name and status
// another system answered and Dispatch passes on (Relayed): it is made at the call that relays it,
// from text this package never saw, so it is not in All, and a writer judges its shape
// (IsValidCodeShape) before it writes it.
//
// To add a code, declare it in a file of its own named for its name in lower case, as
// signin_failed_code.go declares SigninFailed, with its meaning where /api/v2 answers it and each
// condition the change adds for it. All sorts the codes and the BUILD file lists no file, so the
// code takes no line beside another's. A code /api/v1 answers lists its pair in a file of the api
// package's testdata/v1-codes/, or names it, with why, in one of testdata/v1-code-exceptions/ as
// v1CodeExceptions does; TestV1CodesAreTheCodesOfC8a44f97 names the file. Two changes that each
// add a code then share no line.
//
// A code that only a test hook answers goes in codes_testhooks.go instead, declared with hookBoth or
// hookServer. In a file without the tag testhooks it would be in the production build.
package apicode

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
)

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
	DatabaseUnavailable = both("DATABASE_UNAVAILABLE", http.StatusServiceUnavailable, "The server runs without its database, so it cannot serve a route that needs it; on a credential route, the secrets broker could not read its own store.")
	//carry:part posts_codes.go
	//carry:part documents_codes.go
	//carry:part posts_codes.go
	//carry:part delivery_codes.go
	//carry:part deploys_codes.go
	//carry:part identity_codes.go
	//carry:part documents_codes.go

	//carry:part issues_codes.go
	//carry:part documents_codes.go
	EnvoyRefilling   = both("ENVOY_REFILLING", http.StatusServiceUnavailable, "The agent list is refilling. Try again in a moment.")
	EnvoyUnavailable = both("ENVOY_UNAVAILABLE", http.StatusServiceUnavailable, "The Envoy listener is not configured on this server, could not be reached, or has not yet confirmed what the request needs, such as a role holder or a delivery handover, so the request is not served now.")
	//carry:part asks_codes.go
	//carry:part issues_codes.go
	FeatureOff = both("FEATURE_OFF", http.StatusNotFound, "The feature the route serves is not configured on this server, such as agent secrets or the merge bot's records.")
	//carry:part documents_codes.go
	//carry:part asks_codes.go
	//carry:part issues_codes.go
	//carry:part agents_codes.go
	//carry:part github_codes.go
	//carry:part going_codes.go
	//carry:part legion_codes.go
	//carry:part documents_codes.go
	// InternalError names INTERNAL without making a Go selector look like an internal hostname.
	InternalError = both("INTERNAL", http.StatusInternalServerError, "A failure of the server's own, not of the request: a store, a service it calls or its own code failed. Its message names no cause, and the server logs it.")
	//carry:part issues_codes.go
	//carry:part documents_codes.go
	//carry:part asks_codes.go
	//carry:part documents_codes.go
	//carry:part asks_codes.go
	//carry:part search_codes.go
	InvalidBody = both("INVALID_BODY", http.StatusBadRequest, "A member of the request body is missing or holds a value the route does not take.")

	//carry:part checks_codes.go
	//carry:part issues_codes.go
	//carry:part posts_codes.go
	//carry:part identity_codes.go
	//carry:part issues_codes.go
	InvalidJSON = both("INVALID_JSON", http.StatusBadRequest, "The request body, or a JSON part of a multipart upload, is not one valid JSON value of the form the route reads.")
	//carry:part agents_codes.go
	//carry:part documents_codes.go
	//carry:part search_codes.go

	InvalidKind = both("INVALID_KIND", http.StatusBadRequest, "The kind the request names, in its path, its query or its body, is not one the route takes; the error lists the kinds it takes.")

	InvalidLimit = both("INVALID_LIMIT", http.StatusBadRequest, "The limit query is not one integer within the route's bounds; the error names the bounds.")
	//carry:part documents_codes.go
	//carry:part posts_codes.go
	//carry:part search_codes.go

	InvalidOffset = both("INVALID_OFFSET", http.StatusBadRequest, "The offset query is not one integer of 0 or more.")

	//carry:part documents_codes.go
	//carry:part issues_codes.go
	//carry:part projects_codes.go

	InvalidQuery = both("INVALID_QUERY", http.StatusBadRequest, "A query parameter, or a member of some write bodies such as an inbox dismissal's threads or seen_replies or a marks write's items, filter or set, is missing, unreadable or holds a value the route does not take. The error says which value is refused and, where it can, what the key takes.")
	//carry:part graph_codes.go
	//carry:part github_codes.go
	//carry:part asks_codes.go
	//carry:part documents_codes.go
	//carry:part legion_codes.go
	//carry:part issues_codes.go
	//carry:part agents_codes.go
	InvalidSince = both("INVALID_SINCE", http.StatusBadRequest, "The since of the list of open asks is not one RFC 3339 time, or the since of a read of references is not an event id.")
	InvalidState = both("INVALID_STATE", http.StatusBadRequest, "A state the request writes is missing or invalid, such as a mark's state, a read_through or dismiss_through time, or a decision's version.")
	//carry:part issues_codes.go
	//carry:part posts_codes.go
	InvalidUpdatedSince = both("INVALID_UPDATED_SINCE", http.StatusBadRequest, "The updated_since of an issue list or a search is not an RFC 3339 time.")
	//carry:part issues_codes.go
	// InvalidUTF8 protects PostgreSQL text, which cannot store invalid UTF-8.
	// JSON decoding replaces invalid UTF-8 with U+FFFD instead.
	InvalidUTF8 = both("INVALID_UTF8", http.StatusBadRequest, "A field, path parameter or query parameter holds a byte that is not UTF-8, which Dispatch cannot store; the error names the field, the byte and its position. Invalid UTF-8 in a JSON body becomes U+FFFD instead.")
	//carry:part documents_codes.go
	//carry:part issues_codes.go

	//carry:part checks_codes.go

	//carry:part issues_codes.go
	JSONContentType = both("JSON_CONTENT_TYPE", http.StatusUnsupportedMediaType, "A JSON write's Content-Type is neither application/json nor a +json type.")
	KeyNotReceiving = both("KEY_NOT_RECEIVING", http.StatusNotFound, "This Dispatch process is reading no body of the caller's under that request key.")
	//carry:part issues_codes.go
	//carry:part legion_codes.go
	//carry:part posts_codes.go
	//carry:part issues_codes.go

	//carry:part checks_codes.go
	//carry:part posts_codes.go
	//carry:part asks_codes.go

	NotAuthor = both("NOT_AUTHOR", http.StatusForbidden, "The caller is not the author of what it would change: for example only a comment's or message's author edits or deletes it, and only the asking session or a credential with the person scope edits an ask or resolves an approval request. A session move is refused the same way, for example when the caller is not the session's own box sign-in token, the session is not live, the move does not match the session's recorded owner, registration or reservation, the session or its Sandbox already holds a reservation, or no move consumer is configured.")
	//carry:part documents_codes.go

	NotFound = both("NOT_FOUND", http.StatusNotFound, "The item the request names was not found, or the caller cannot see it. Under /api/v1 it also answers the few addresses that a released client calls before any build serves them.")
	//carry:part documents_codes.go
	//carry:part agents_codes.go
	//carry:part documents_codes.go
	// NULCharacter protects PostgreSQL text and jsonb, which cannot store U+0000.
	// In a live document's text, reads and saved versions replace it with U+FFFD, as CommonMark does.
	NULCharacter = both("NUL_CHARACTER", http.StatusBadRequest, "A string of the request holds U+0000, which PostgreSQL cannot store in text or jsonb; the error names where and at which character. Nothing is written.")
	//carry:part identity_codes.go
	OwnerInvalid = both("OWNER_INVALID", http.StatusBadRequest, "A read of comments, asks or anchors does not name exactly one issue or one document as their owner.")
	//carry:part issues_codes.go

	//carry:part identity_codes.go
	PushOff                  = v2Only("PUSH_OFF", http.StatusNotFound, "Push notifications are off on this deployment.")
	PushEndpointRefused      = v2Only("PUSH_ENDPOINT_REFUSED", http.StatusBadRequest, "The push subscription's endpoint does not name an allowed push service.")
	PushSubscriptionNotFound = v2Only("PUSH_SUBSCRIPTION_NOT_FOUND", http.StatusNotFound, "The caller holds no push subscription with that id.")
	//carry:part documents_codes.go

	//carry:part legion_codes.go
	//carry:part issues_codes.go
	//carry:part posts_codes.go
	// PreconditionFailed on a comment body requires a fresh GET /api/v2/comments/{id}/body
	// before saving again, so a stale editor does not overwrite another save.
	PreconditionFailed = both("PRECONDITION_FAILED", http.StatusConflict, "A write's precondition no longer holds: for example the comment body's ETag changed after the caller read it, or a document edit names blocks or a version that changed. Nothing is written; read again and retry.")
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
	RequestBodyUnreadable = both("REQUEST_BODY_UNREADABLE", http.StatusBadRequest, "The request body could not be read to its end.")
	RequestTooLarge       = both("REQUEST_TOO_LARGE", http.StatusRequestEntityTooLarge, "The request body is larger than the route's limit.")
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
	ShuttingDown = both("SHUTTING_DOWN", http.StatusServiceUnavailable, "The server process is shutting down, so it starts no new work and takes no new subscription to Dispatch's event stream.")
	//carry:part asks_codes.go
	//carry:part architecture_codes.go

	//carry:part documents_codes.go
	StateStale = both("STATE_STALE", http.StatusConflict, "The write conflicts with the state it needs: for example a mark or state moved after the caller read it. A stale-mark answer carries the current state.")
	//carry:part agents_codes.go
	//carry:part documents_codes.go
	//carry:part github_codes.go
	//carry:part posts_codes.go
	ThreadIDInput = both("THREAD_ID_INPUT", http.StatusBadRequest, "The thread id in the path is not a whole UUID.")
	//carry:part identity_codes.go
	// TransactionOutcomeUnknown is a write whose bound of one server transaction ended while its
	// COMMIT ran, so it may stand: a read shows whether it does.
	TransactionOutcomeUnknown = both("TRANSACTION_OUTCOME_UNKNOWN", http.StatusServiceUnavailable, "The write's bound of one server transaction ended while its commit ran, so it may stand: a read shows whether it does.")

	TransactionTimeout = both("TRANSACTION_TIMEOUT", http.StatusServiceUnavailable, "The write ran past the bound of one server transaction and was stopped before its commit, so nothing was written and sending it again is safe.")
	//carry:part posts_codes.go
	//carry:part identity_codes.go
	//carry:part checks_codes.go

	//carry:part documents_codes.go
	WebBuildRequired = both("WEB_BUILD_REQUIRED", http.StatusBadRequest, "A signed-in page's upgrade to the live socket names no build in web_build.")
)

var (
//carry:part search_codes.go

//carry:part graph_codes.go
)

var (
	KeyReused    = both(contracts.IdempotencyKeyReused, http.StatusUnprocessableEntity, "The Idempotency-Key, or a Legion outage write's item and effect, was already used for a request with different content, so this request was not run; a changed request needs a new key or a new effect.")
	KeyInFlight  = both(contracts.IdempotencyKeyInFlight, http.StatusConflict, "The first request under this Idempotency-Key is still running, ended while this one's body arrived, or was taken over by another attempt. This one was not run: ask again under the same key.")
	KeyCommitted = both(contracts.IdempotencyKeyCommitted, http.StatusConflict, "The first request under this Idempotency-Key wrote its change, but Dispatch lost its answer, so it does not run the request again and has no answer to replay.")
	KeyInvalid   = both(contracts.IdempotencyKeyInvalid, http.StatusBadRequest, "The request key is missing where required or malformed: for example Idempotency-Key was sent more than once, or its value or a key in the path is not 1 to its limit of letters, digits, '.', '_', ':' or '-'. A header value may be bare or in double quotes.")
	// IDAmbiguous is no answer for an ID in a request body, because its producer holds the complete ID.
	IDAmbiguous = both(contracts.IDAmbiguous, http.StatusConflict, "An id prefix the request names matches several items and none exactly. The answer lists the candidates, and more of the id picks one.")
	//carry:part identity_codes.go

	// AsOfNotServed refuses an as_of sent to a row that holds no history (asOfGate), or a
	// parameter that a read at a cut cannot answer (apiform.RefuseFormAtCut). A row whose query the
	// decoder reads and that answers no past time refuses as_of as it refuses any key it does not
	// declare (QueryKeyUnknown).
	AsOfNotServed = both(contracts.DispatchAsOfNotServed, http.StatusBadRequest, "The read does not answer as_of, or it was sent with a parameter that a read at a cut cannot answer; send it without that parameter.")
	//carry:part legion_codes.go

	AnswerNotKept = statusFromCall(contracts.IdempotencyAnswerNotKept, "Answer Not Kept", "A repeat of a keyed write whose first answer is not replayed, for example because it was too large to keep or a delete has since ended what it names. It answers with the status that first answer had.")
)

//carry:part identity_codes.go

var (
	OriginRefused = both("ORIGIN_REFUSED", http.StatusForbidden, "A write that a session cookie carries comes from another origin than this server's, or a push subscription names no Origin.")

	//carry:part identity_codes.go

	ForwardedForInvalid = both("FORWARDED_FOR_INVALID", http.StatusBadRequest, "The request came from a trusted proxy, and its X-Forwarded-For is one that proxy could not have written.")
)

var (
	//carry:part asks_codes.go
	//carry:part documents_codes.go

	//carry:part asks_codes.go

	//carry:part documents_codes.go
	//carry:part search_codes.go

	TestModelRefused = both("TEST_MODEL_REFUSED", http.StatusBadRequest, "The Dispatch-Test-Model header names a test model, and the server runs without its test hooks or DISPATCH_TEST_MODELS does not list that model.")
)

var (
//carry:part projects_codes.go

//carry:part identity_codes.go

//carry:part projects_codes.go
)

var (
	CapExceeded = both("CAP_EXCEEDED", http.StatusBadRequest, "A field, a block or a count of the request is past its cap; the error names it and the cap.")

	CapExceededTooLarge = renamed("CAP_EXCEEDED", http.StatusRequestEntityTooLarge, "REQUEST_TOO_LARGE", "A body or document is larger than its size limit: for example an upload, a document, a handoff, a multipart body or a Markdown round-trip body.")

	//carry:part documents_codes.go

	//carry:part issues_codes.go

	//carry:part documents_codes.go

	//carry:part asks_codes.go
)

var (
	QueryKeyUnknown = both("QUERY_KEY_UNKNOWN", http.StatusBadRequest, "The query names a key the route does not declare; the answer names the key and every key the route declares. Nothing is read or written.")

	PreconditionRequired = restatused("PRECONDITION_REQUIRED", http.StatusBadRequest, http.StatusPreconditionRequired, "The write takes effect only over the state its caller read, and the request names no revision of that state: for example an edit of a comment's body with no ETag in If-Match, or with *, or an upload that replaces a document and names no token of the version it replaces. The error names the operation and the revision it needs. Nothing is written.")

	StateInvalid = both("STATE_INVALID", http.StatusBadRequest, "A body keyed by its state names no state, or one the route does not take; the error lists the states it takes.")
)

var (
//carry:part issues_codes.go

//carry:part legion_codes.go

//carry:part identity_codes.go
)

var (
	NoRoute = v2Only("NO_ROUTE", http.StatusNotFound, "No /api/v2 route serves the method and path; GET /api/v2 lists every route.")

	APIRouteEnded = v2Only("API_ROUTE_ENDED", http.StatusGone, "/api/v2 had a route for the method and path and has it no longer; the answer names the route that took its place, if one did.")

	PositionInvalid = v2Only("POSITION_INVALID", http.StatusBadRequest, "A log's after or before does not have the form of the log's position, or after is beyond the last position written; the error names the parameter and the position.")
	//carry:part legion_codes.go

	//carry:part projects_codes.go

	//carry:part identity_codes.go

	//carry:part legion_codes.go

	//carry:part going_codes.go

	//carry:part asks_codes.go
	//carry:part identity_codes.go
	//carry:part posts_codes.go
	//carry:part identity_codes.go

	ThreadNotFound = v2Only("THREAD_NOT_FOUND", http.StatusNotFound, "No ask, root comment or root message that the caller can see has the id of the thread the request names.")

	SourceMapNotFound = v2Only("SOURCE_MAP_NOT_FOUND", http.StatusNotFound, "The file names no source map a dashboard build stored: it is no chunk's map, named <chunk>.js.map, no build stored it, or this server holds no dashboard build's files.")

	SourceMapsBusy = v2Only("SOURCE_MAPS_BUSY", http.StatusServiceUnavailable, "The process's source map reads are at capacity, or the store's read did not end in time. Retry after the seconds Retry-After gives.")

	InboxMuteHeld = v2Only("INBOX_MUTE_HELD", http.StatusServiceUnavailable, "This server creates no new Inbox mute while its setting for them is off, so nothing was muted. A mute that exists stays, and restoring its thread still ends it.")
	//carry:part legion_codes.go
)

//carry:part identity_codes.go

var (
	APIV1Ended = v1Only("API_V1_ENDED", http.StatusGone)

	//carry:part documents_codes.go

	InvalidAsOf = both(contracts.DispatchInvalidAsOf, http.StatusBadRequest, "The as_of cannot be read, is sent more than once, or names a time later than the database's present.")
	//carry:part search_codes.go

	//carry:part checks_codes.go

	//carry:part posts_codes.go

	//carry:part documents_codes.go

	//carry:part graph_codes.go

	//carry:part asks_codes.go

	//carry:part agents_codes.go
)
