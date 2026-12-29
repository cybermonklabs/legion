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
	EnvoyRefilling   = both("ENVOY_REFILLING", http.StatusServiceUnavailable)
	EnvoyUnavailable = both("ENVOY_UNAVAILABLE", http.StatusServiceUnavailable)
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
	// InternalError avoids a selector named Internal: the leak guard's private-host rule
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
	InvalidSince = both("INVALID_SINCE", http.StatusBadRequest)
	InvalidState = both("INVALID_STATE", http.StatusBadRequest)
	//carry:part issues_codes.go
	//carry:part posts_codes.go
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
	RequestBodyUnreadable = both("REQUEST_BODY_UNREADABLE", http.StatusBadRequest)
	// RequestTimeout is a GET or HEAD whose read ran past its bound before its answer's header went
	// out (httpanswer's read deadline). The answer boundary sends it with Retry-After: 1, and the
	// same read sent again can succeed.
	RequestTimeout  = both("REQUEST_TIMEOUT", http.StatusServiceUnavailable)
	RequestTooLarge = both("REQUEST_TOO_LARGE", http.StatusRequestEntityTooLarge)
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

	TransactionTimeout = both("TRANSACTION_TIMEOUT", http.StatusServiceUnavailable)
	//carry:part posts_codes.go
	//carry:part identity_codes.go
	//carry:part checks_codes.go

	//carry:part documents_codes.go
	WebBuildRequired = both("WEB_BUILD_REQUIRED", http.StatusBadRequest)
)

var (
//carry:part search_codes.go

//carry:part graph_codes.go
)

var (
	KeyReused    = both(contracts.IdempotencyKeyReused, http.StatusUnprocessableEntity)
	KeyInFlight  = both(contracts.IdempotencyKeyInFlight, http.StatusConflict)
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

	AnswerNotKept = statusFromCall(contracts.IdempotencyAnswerNotKept)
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
