package main

// API barriers share the listener's existing control registry. A parked event is
// emitted only after reach returned a closed gate, never on callback arrival alone.
// api-answer-accounted is reached once the bank has counted an answer and before the
// operation that asked for it counts its outcome, so a hold there keeps that outcome uncounted.
const (
	barrierAPIAttemptRecorded            = "api-attempt-recorded"
	barrierAPIAnswerBeforeAccounting     = "api-answer-before-accounting"
	barrierAPIAnswerAccounted            = "api-answer-accounted"
	barrierAPIRawRefusalBeforeAccounting = "api-raw-refusal-before-accounting"
	barrierAPICutCopied                  = "api-cut-copied"
	barrierAPIStartupComplete            = "api-startup-requests-complete"
	barrierAPIPeriodicBeforeWork         = "api-periodic-before-work"
	barrierAPIOperationSettled           = "api-operation-settled"
	barrierAPIResetRequestParked         = "api-reset-request-parked"
	barrierAPIResetBeforeAccounting      = "api-reset-before-accounting"
	barrierConsumerNamesBeforePage       = "consumer-names-before-page"
	barrierConsumerNamesAfterFailure     = "consumer-names-after-failure"
)

// observedAPI is what a JetStream API boundary of the bus reports (bus.APIObservation): its labels,
// a reset request's owner (Source, its connection's inbox prefix) and Subject, and an
// api-cut-copied report's cut timestamp (CutAt) and owner ledger (Owned).
type observedAPI struct {
	Family         string             `json:"family,omitempty"`
	Origin         string             `json:"origin,omitempty"`
	Caller         string             `json:"caller,omitempty"`
	Code           string             `json:"code,omitempty"`
	Kind           string             `json:"kind,omitempty"`
	Outcome        string             `json:"outcome,omitempty"`
	Offset         *int               `json:"offset,omitempty"`
	Error          string             `json:"error,omitempty"`
	CallbackID     uint64             `json:"callback_id,omitempty"`
	DeliverSubject string             `json:"deliver_subject,omitempty"`
	Source         string             `json:"source,omitempty"`
	Subject        string             `json:"subject,omitempty"`
	CutAt          float64            `json:"cut_at,omitempty"`
	Owned          []observedAPIOwned `json:"owned,omitempty"`
	Epoch          uint64             `json:"epoch,omitempty"`
	AnsweredEpoch  *uint64            `json:"answered_epoch,omitempty"`
}

// observedAPIOwned is one count of the bank's owner ledger as an api-cut-copied report names it
// (bus.APIOwnedCount): the attempts (Kind "A") or answers (Kind "R") on Subject that the trace of
// the connection with inbox prefix Source counted, an answer by its own Code and Status header.
type observedAPIOwned struct {
	Source  string `json:"source"`
	Subject string `json:"subject"`
	Kind    string `json:"kind"`
	Code    string `json:"code,omitempty"`
	Status  string `json:"status,omitempty"`
	N       uint64 `json:"n"`
}
