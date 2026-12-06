package apicode

import "net/http"

var (
	ClosingConfirmationInput     = both("CLOSING_CONFIRMATION_INPUT", http.StatusBadRequest)
	ClosingConfirmerRequired     = both("CLOSING_CONFIRMER_REQUIRED", http.StatusForbidden)
	ClosingStateChanged          = both("CLOSING_STATE_CHANGED", http.StatusConflict)
	ReturnStateChanged           = both("RETURN_STATE_CHANGED", http.StatusConflict)
	ClosingConfirmationsMissing  = both("CLOSING_CONFIRMATIONS_MISSING", http.StatusConflict)
	ConfirmedRepositoriesChanged = both("CONFIRMED_REPOSITORIES_CHANGED", http.StatusConflict)
	BrokerReadsNoProjectState    = both("BROKER_READS_NO_PROJECT_STATE", http.StatusConflict)
	RepositoryJoinNotReady       = both("REPOSITORY_JOIN_NOT_READY", http.StatusConflict)
	RepositoryIDUnavailable      = both("REPOSITORY_ID_UNAVAILABLE", http.StatusServiceUnavailable)
	// PrivacyReaderRoute refuses a DISPATCH_PRIVACY_READERS subject every route and method but
	// its project's two privacy GETs and its admitted-repositories GET, HEAD of those included.
	PrivacyReaderRoute        = both("PRIVACY_READER_ROUTE", http.StatusForbidden)
	RepositoryJoinInput       = v2Only("REPOSITORY_JOIN_INPUT", http.StatusBadRequest)
	RepositoryAlreadyAdmitted = v2Only("REPOSITORY_ALREADY_ADMITTED", http.StatusConflict)
	RepositoryJoinNotFound    = v2Only("REPOSITORY_JOIN_NOT_FOUND", http.StatusNotFound)
	RepositoryIDUnverified    = v2Only("REPOSITORY_ID_UNVERIFIED", http.StatusConflict)
	ProjectPublic             = v2Only("PROJECT_PUBLIC", http.StatusConflict)
)

var (
	ClosingProofInvalid           = Condition{"closing or return confirmation input is invalid"}
	ClosingConfirmerMissing       = Condition{"caller is not the stopper's authorized confirmer"}
	ClosingGenerationChanged      = Condition{"closing generation changed"}
	ReturnGenerationChanged       = Condition{"returned-public generation changed"}
	ClosingProofsMissing          = Condition{"required closing confirmations are missing"}
	ConfirmedRepositorySetChanged = Condition{"confirmed repository set changed"}
	BrokerProjectStateMissing     = Condition{"broker reads no project state"}
	OutsideTokensStillLive        = Condition{"outside tokens are live"}
	OutsideTokenCountMissing      = Condition{"broker fence or outside token count is unavailable"}
	RepositoryJoinProofMissing    = Condition{"repository has no ready matching admission proof"}
	RepositoryIdentityMissing     = Condition{"GitHub repository identity is unavailable"}
	RepositoryIdentityUnverified  = Condition{"GitHub did not verify the repository name and id"}
	RepositoryJoinInvalid         = Condition{"repository join input is invalid"}
	RepositoryAdmissionExists     = Condition{"repository name and id are already admitted"}
	RepositoryJoinMissing         = Condition{"open repository join is missing"}
	ProjectIsPublic               = Condition{"public project needs no repository join"}
)
