package apicode

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/contracts"
)

var (
	DatabaseUnavailable = both("DATABASE_UNAVAILABLE", http.StatusServiceUnavailable)
	EnvoyRefilling      = both("ENVOY_REFILLING", http.StatusServiceUnavailable)
	EnvoyUnavailable    = both("ENVOY_UNAVAILABLE", http.StatusServiceUnavailable)
	FeatureOff          = both("FEATURE_OFF", http.StatusNotFound)
	// InternalError avoids a selector named Internal: the leak guard's private-host rule
	// (.github/private-names.toml, private_host_rule) reads that selector followed by a method
	// call as a host under the internal domain and refuses the push.
	InternalError = both("INTERNAL", http.StatusInternalServerError)
	InvalidBody   = both("INVALID_BODY", http.StatusBadRequest)
	InvalidJSON   = both("INVALID_JSON", http.StatusBadRequest)
	InvalidKind   = both("INVALID_KIND", http.StatusBadRequest)

	InvalidLimit        = both("INVALID_LIMIT", http.StatusBadRequest)
	InvalidOffset       = both("INVALID_OFFSET", http.StatusBadRequest)
	InvalidQuery        = both("INVALID_QUERY", http.StatusBadRequest)
	InvalidSince        = both("INVALID_SINCE", http.StatusBadRequest)
	InvalidState        = both("INVALID_STATE", http.StatusBadRequest)
	InvalidUpdatedSince = both("INVALID_UPDATED_SINCE", http.StatusBadRequest)
	// InvalidUTF8 protects PostgreSQL text, which cannot store invalid UTF-8.
	// JSON decoding replaces invalid UTF-8 with U+FFFD instead.
	InvalidUTF8     = both("INVALID_UTF8", http.StatusBadRequest)
	JSONContentType = both("JSON_CONTENT_TYPE", http.StatusUnsupportedMediaType)
	KeyNotReceiving = both("KEY_NOT_RECEIVING", http.StatusNotFound)
	NotAuthor       = both("NOT_AUTHOR", http.StatusForbidden)
	NotFound        = both("NOT_FOUND", http.StatusNotFound)
	// NULCharacter protects PostgreSQL text and jsonb, which cannot store U+0000.
	// In a live document's text, reads and saved versions replace it with U+FFFD, as CommonMark does.
	NULCharacter             = both("NUL_CHARACTER", http.StatusBadRequest)
	OwnerInvalid             = both("OWNER_INVALID", http.StatusBadRequest)
	PushOff                  = both("PUSH_OFF", http.StatusNotFound)
	PushEndpointRefused      = both("PUSH_ENDPOINT_REFUSED", http.StatusBadRequest)
	PushSubscriptionNotFound = both("PUSH_SUBSCRIPTION_NOT_FOUND", http.StatusNotFound)
	// PreconditionFailed on a comment body requires a fresh GET /api/v2/comments/{id}/body
	// before saving again, so a stale editor does not overwrite another save.
	PreconditionFailed    = both("PRECONDITION_FAILED", http.StatusConflict)
	RequestBodyUnreadable = both("REQUEST_BODY_UNREADABLE", http.StatusBadRequest)
	RequestTooLarge       = both("REQUEST_TOO_LARGE", http.StatusRequestEntityTooLarge)
	ShuttingDown          = both("SHUTTING_DOWN", http.StatusServiceUnavailable)
	SlowWriteCutOff       = both("SLOW_WRITE_CUT_OFF", http.StatusServiceUnavailable)
	StateStale            = both("STATE_STALE", http.StatusConflict)
	ThreadIDInput         = both("THREAD_ID_INPUT", http.StatusBadRequest)
	// TransactionOutcomeUnknown is a write whose bound of one server transaction ended while its
	// COMMIT ran, so it may stand: a read shows whether it does.
	TransactionOutcomeUnknown = both("TRANSACTION_OUTCOME_UNKNOWN", http.StatusServiceUnavailable)

	TransactionTimeout = both("TRANSACTION_TIMEOUT", http.StatusServiceUnavailable)
	WebBuildRequired   = both("WEB_BUILD_REQUIRED", http.StatusBadRequest)
)

var (
	KeyReused    = both(contracts.IdempotencyKeyReused, http.StatusUnprocessableEntity)
	KeyInFlight  = both(contracts.IdempotencyKeyInFlight, http.StatusConflict)
	KeyCommitted = both(contracts.IdempotencyKeyCommitted, http.StatusConflict)
	KeyInvalid   = both(contracts.IdempotencyKeyInvalid, http.StatusBadRequest)
	// IDAmbiguous is no answer for an ID in a request body, because its producer holds the complete ID.
	IDAmbiguous = both(contracts.IDAmbiguous, http.StatusConflict)
	// AsOfNotServed refuses an as_of sent to a row that holds no history (asOfGate), or a
	// parameter that a read at a cut cannot answer (refuseParameterAtCut). A row whose query the decoder reads refuses as_of, unless it declares it,
	// as it refuses any key it does not declare (QueryKeyUnknown).
	AsOfNotServed = both(contracts.DispatchAsOfNotServed, http.StatusBadRequest)
	AnswerNotKept = statusFromCall(contracts.IdempotencyAnswerNotKept)
)

var (
	OriginRefused       = both("ORIGIN_REFUSED", http.StatusForbidden)
	ForwardedForInvalid = both("FORWARDED_FOR_INVALID", http.StatusBadRequest)
)

var (
	TestModelRefused = both("TEST_MODEL_REFUSED", http.StatusBadRequest)
)

var (
	CapExceeded = both("CAP_EXCEEDED", http.StatusBadRequest)

	CapExceededTooLarge = renamed("CAP_EXCEEDED", http.StatusRequestEntityTooLarge, "REQUEST_TOO_LARGE")
)

var (
	QueryKeyUnknown = both("QUERY_KEY_UNKNOWN", http.StatusBadRequest)

	StateInvalid = both("STATE_INVALID", http.StatusBadRequest)
)

var (
	NoRoute = v2Only("NO_ROUTE", http.StatusNotFound)

	PositionInvalid      = v2Only("POSITION_INVALID", http.StatusBadRequest)
	PreconditionRequired = v2Only("PRECONDITION_REQUIRED", http.StatusBadRequest)
	ThreadNotFound       = v2Only("THREAD_NOT_FOUND", http.StatusNotFound)

	SourceMapNotFound = v2Only("SOURCE_MAP_NOT_FOUND", http.StatusNotFound)

	SourceMapsBusy = v2Only("SOURCE_MAPS_BUSY", http.StatusServiceUnavailable)
)

var (
	APIV1Ended  = v1Only("API_V1_ENDED", http.StatusGone)
	InvalidAsOf = both(contracts.DispatchInvalidAsOf, http.StatusBadRequest)
)
