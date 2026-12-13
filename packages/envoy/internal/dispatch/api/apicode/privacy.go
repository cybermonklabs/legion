package apicode

import "net/http"

var (
	ClosingConfirmationInput    = both("CLOSING_CONFIRMATION_INPUT", http.StatusBadRequest)
	ClosingConfirmerRequired    = both("CLOSING_CONFIRMER_REQUIRED", http.StatusForbidden)
	ClosingStateChanged         = both("CLOSING_STATE_CHANGED", http.StatusConflict)
	ReturnStateChanged          = both("RETURN_STATE_CHANGED", http.StatusConflict)
	ClosingConfirmationsMissing = both("CLOSING_CONFIRMATIONS_MISSING", http.StatusConflict)
	BrokerReadsNoProjectState   = both("BROKER_READS_NO_PROJECT_STATE", http.StatusConflict)
)

var (
	ClosingProofInvalid       = Condition{"closing or return confirmation input is invalid"}
	ClosingConfirmerMissing   = Condition{"caller is not the stopper's authorized confirmer"}
	ClosingGenerationChanged  = Condition{"closing generation changed"}
	ReturnGenerationChanged   = Condition{"returned-public generation changed"}
	ClosingProofsMissing      = Condition{"required closing confirmations are missing"}
	BrokerProjectStateMissing = Condition{"broker reads no project state"}
	OutsideTokensStillLive    = Condition{"outside tokens are live"}
	OutsideTokenCountMissing  = Condition{"broker fence or outside token count is unavailable"}
)
