// Package apicode is the declared list of the codes Dispatch's API refuses a request with.
// The docs site's page of problem types, whose entry the type of a /api/v2 refusal names, gives
// each code /api/v2 answers its meaning (ProblemTypes): its doc comment, from the sentence that
// begins with its Go identifier to the end of that paragraph, then the conditions the /api/v2 rows
// declare for it. The api package's TestEachV2CodeHasAMeaning refuses a code with neither.
//
// A Code is a struct with unexported fields, so no package but this one makes a code, and a string
// literal does not convert to one: the API's error writers take a Code.
// Each code carries the name and status it answers under /api/v2
// and the name and status it answers under /api/v1, which is the literal and the status that site
// wrote before this list existed, but for the four v1 pairs new with it: API_V1_ENDED,
// ORIGIN_REFUSED, QUERY_KEY_UNKNOWN and STATE_INVALID (TestV1CodesAreTheCodesOfC8a44f97 holds the
// v1 pairs to the codes of c8a44f97, to those later merges on main added, and to the exceptions it
// names, v1CodeExceptions). Most codes answer alike in both versions.
//
// Three kinds of code belong to no API version, so InV1 and InV2 are false for each. A server code
// is answered off the API (the sign-in routes, the dashboard, the GitHub proxy, a test hook) under
// one name and one status whatever the version (ServerName, ServerStatus). A frame code is the name
// of a socket frame, the live socket's or the agent socket's, which has no status (FrameName). A
// relayed code is the name and status another system answered and Dispatch passes on (Relayed):
// it is made at the call that relays it, from text this package never saw, so it is not in All,
// and a writer judges its shape (IsValidCodeShape) before it writes it.
//
// To add a code, declare it in a file of its own named for its name in lower case, as
// signin_failed_code.go declares SigninFailed, with its doc comment and each condition the change
// adds for it. All sorts the codes and the BUILD file lists no file, so the code takes no line
// beside another's. A code /api/v1 answers lists its pair in a file of the api package's
// testdata/v1-codes/, or names it, with why, in one of testdata/v1-code-exceptions/ as
// v1CodeExceptions does; TestV1CodesAreTheCodesOfC8a44f97 names the file. Each code an API version
// answers keeps its rendered bytes in a file of testdata/code-renderings/, which
// TestEachCodeKeepsItsRenderedBytes writes under -updateRefusalGoldens. Two changes that each add a
// code then share no line.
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
	// DatabaseUnavailable is a request to a server that runs without its database, which answers
	// every route that needs it so.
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
	// InternalError is a failure of the server's own, not of the request: a store, a service it
	// calls or its own code failed, or it wrote a refusal its API version does not answer. Its
	// message names no cause, which the server logs.
	//
	// It avoids a selector named Internal: the leak guard's private-host rule
	// (.github/private-names.toml, private_host_rule) reads that selector followed by a method
	// call as a host under the internal domain and refuses the push.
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

	InvalidKind = both("INVALID_KIND", http.StatusBadRequest)

	InvalidLimit = both("INVALID_LIMIT", http.StatusBadRequest)
	//carry:part documents_codes.go
	//carry:part posts_codes.go
	//carry:part search_codes.go

	InvalidOffset = both("INVALID_OFFSET", http.StatusBadRequest)

	//carry:part documents_codes.go
	//carry:part issues_codes.go
	//carry:part projects_codes.go

	InvalidQuery = both("INVALID_QUERY", http.StatusBadRequest)
	//carry:part graph_codes.go
	//carry:part github_codes.go
	//carry:part asks_codes.go
	//carry:part documents_codes.go
	//carry:part legion_codes.go
	//carry:part issues_codes.go
	//carry:part agents_codes.go
	// InvalidSince refuses a since that is not one RFC 3339 time on the list of open asks, or no
	// event id on a read of references.
	InvalidSince = both("INVALID_SINCE", http.StatusBadRequest)
	InvalidState = both("INVALID_STATE", http.StatusBadRequest)
	//carry:part issues_codes.go
	//carry:part posts_codes.go
	// InvalidUpdatedSince refuses an issue list's or a search's updated_since that is no RFC 3339
	// time.
	InvalidUpdatedSince = both("INVALID_UPDATED_SINCE", http.StatusBadRequest)
	//carry:part issues_codes.go
	// InvalidUTF8 protects PostgreSQL text, which cannot store invalid UTF-8.
	// JSON decoding replaces invalid UTF-8 with U+FFFD instead.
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

	NotAuthor = both("NOT_AUTHOR", http.StatusForbidden)
	//carry:part documents_codes.go

	NotFound = both("NOT_FOUND", http.StatusNotFound)
	//carry:part documents_codes.go
	//carry:part agents_codes.go
	//carry:part documents_codes.go
	// NULCharacter protects PostgreSQL text and jsonb, which cannot store U+0000.
	// In a live document's text, reads and saved versions replace it with U+FFFD, as CommonMark does.
	NULCharacter = both("NUL_CHARACTER", http.StatusBadRequest)
	//carry:part identity_codes.go
	// OwnerInvalid refuses a read of comments, asks or anchors that does not name exactly one
	// issue or one document as their owner.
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
	// PreconditionFailed on a comment body requires a fresh GET /api/v2/comments/{id}/body
	// before saving again, so a stale editor does not overwrite another save.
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
	// RequestBodyUnreadable refuses a request whose body could not be read to its end.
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
	// ShuttingDown refuses a new subscription to Dispatch's event stream on a process that is
	// shutting down.
	ShuttingDown = both("SHUTTING_DOWN", http.StatusServiceUnavailable)
	// SlowWriteCutOff is a write the slow-write test hook delayed whose request ended before the
	// delay did: the handler never ran, nothing is written, and the Idempotency-Key is released.
	SlowWriteCutOff = both("SLOW_WRITE_CUT_OFF", http.StatusServiceUnavailable)
	//carry:part asks_codes.go
	//carry:part architecture_codes.go

	//carry:part documents_codes.go
	StateStale = both("STATE_STALE", http.StatusConflict)
	//carry:part agents_codes.go
	//carry:part documents_codes.go
	//carry:part github_codes.go
	//carry:part posts_codes.go
	// ThreadIDInput refuses a thread's {id} in a path that is no whole uuid.
	ThreadIDInput = both("THREAD_ID_INPUT", http.StatusBadRequest)
	//carry:part identity_codes.go
	// TransactionOutcomeUnknown is a write whose bound of one server transaction ended while its
	// COMMIT ran, so it may stand: a read shows whether it does.
	TransactionOutcomeUnknown = both("TRANSACTION_OUTCOME_UNKNOWN", http.StatusServiceUnavailable)

	TransactionTimeout = both("TRANSACTION_TIMEOUT", http.StatusServiceUnavailable)
	//carry:part posts_codes.go
	//carry:part identity_codes.go
	//carry:part checks_codes.go

	//carry:part documents_codes.go
	// WebBuildRequired refuses a signed-in page's upgrade to the live socket that names no build
	// in web_build.
	WebBuildRequired = both("WEB_BUILD_REQUIRED", http.StatusBadRequest)
)

var (
//carry:part search_codes.go

//carry:part graph_codes.go
)

var (
	KeyReused = both(contracts.IdempotencyKeyReused, http.StatusUnprocessableEntity)
	// KeyInFlight refuses a repeat under an Idempotency-Key whose first request is still running,
	// ended while the repeat's body arrived, or was taken over by another attempt: this one was not
	// run, and the client asks again under the same key.
	KeyInFlight = both(contracts.IdempotencyKeyInFlight, http.StatusConflict)
	// KeyCommitted refuses a repeat under an Idempotency-Key whose first request's write landed and
	// whose answer was lost: Dispatch does not run it again and has no answer to replay.
	KeyCommitted = both(contracts.IdempotencyKeyCommitted, http.StatusConflict)
	KeyInvalid   = both(contracts.IdempotencyKeyInvalid, http.StatusBadRequest)
	// IDAmbiguous is no answer for an ID in a request body, because its producer holds the complete ID.
	IDAmbiguous = both(contracts.IDAmbiguous, http.StatusConflict)
	//carry:part identity_codes.go

	// AsOfNotServed refuses an as_of sent to a row that holds no history (asOfGate), or a
	// parameter that a read at a cut cannot answer (refuseParameterAtCut). A row whose query the decoder reads refuses as_of, unless it declares it,
	// as it refuses any key it does not declare (QueryKeyUnknown).
	AsOfNotServed = both(contracts.DispatchAsOfNotServed, http.StatusBadRequest)
	//carry:part legion_codes.go

	AnswerNotKept = statusFromCall(contracts.IdempotencyAnswerNotKept, "Answer Not Kept")
)

//carry:part identity_codes.go

var (
	OriginRefused = both("ORIGIN_REFUSED", http.StatusForbidden)

	//carry:part identity_codes.go

	ForwardedForInvalid = both("FORWARDED_FOR_INVALID", http.StatusBadRequest)
)

var (
	//carry:part asks_codes.go
	//carry:part documents_codes.go

	//carry:part asks_codes.go

	//carry:part documents_codes.go
	//carry:part search_codes.go

	TestModelRefused = both("TEST_MODEL_REFUSED", http.StatusBadRequest)
)

var (
//carry:part projects_codes.go

//carry:part identity_codes.go

//carry:part projects_codes.go
)

var (
	CapExceeded = both("CAP_EXCEEDED", http.StatusBadRequest)

	CapExceededTooLarge = renamed("CAP_EXCEEDED", http.StatusRequestEntityTooLarge, "REQUEST_TOO_LARGE")

	//carry:part documents_codes.go

	//carry:part issues_codes.go

	//carry:part documents_codes.go

	//carry:part asks_codes.go
)

var (
	QueryKeyUnknown = both("QUERY_KEY_UNKNOWN", http.StatusBadRequest)

	StateInvalid = both("STATE_INVALID", http.StatusBadRequest)
)

var (
//carry:part issues_codes.go

//carry:part legion_codes.go

//carry:part identity_codes.go
)

var (
	NoRoute = v2Only("NO_ROUTE", http.StatusNotFound)

	PositionInvalid = v2Only("POSITION_INVALID", http.StatusBadRequest)
	//carry:part legion_codes.go

	PreconditionRequired = v2Only("PRECONDITION_REQUIRED", http.StatusBadRequest)

	//carry:part projects_codes.go

	//carry:part identity_codes.go

	//carry:part legion_codes.go

	//carry:part going_codes.go

	//carry:part asks_codes.go
	//carry:part identity_codes.go
	//carry:part posts_codes.go
	//carry:part identity_codes.go

	ThreadNotFound = v2Only("THREAD_NOT_FOUND", http.StatusNotFound)

	SourceMapNotFound = v2Only("SOURCE_MAP_NOT_FOUND", http.StatusNotFound)

	SourceMapsBusy = v2Only("SOURCE_MAPS_BUSY", http.StatusServiceUnavailable)
	//carry:part legion_codes.go
)

//carry:part identity_codes.go

var (
	APIV1Ended = v1Only("API_V1_ENDED", http.StatusGone)

	//carry:part documents_codes.go

	InvalidAsOf = both(contracts.DispatchInvalidAsOf, http.StatusBadRequest)
	//carry:part search_codes.go

	//carry:part checks_codes.go

	//carry:part posts_codes.go

	//carry:part documents_codes.go

	//carry:part graph_codes.go

	//carry:part asks_codes.go

	//carry:part agents_codes.go
)
