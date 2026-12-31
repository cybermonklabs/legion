package issues

import "time"

// CloseInput asks Dispatch to close an issue at the revision that the caller read.
type CloseInput struct {
	RequestID        string  `json:"request_id" required:"true" format:"uuid"`
	ExpectedRevision *int64  `json:"expected_revision" required:"true" minimum:"0"`
	Reason           *string `json:"reason,omitempty"`
}

// CloseActor is who asked for a close.
type CloseActor struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

// CloseRecord is Dispatch's record of one close request, the answer of the request and of each
// repeat of its ID.
type CloseRecord struct {
	Issue            string     `json:"issue"`
	RequestID        string     `json:"request_id" format:"uuid"`
	ExpectedRevision int64      `json:"expected_revision" minimum:"0"`
	Actor            CloseActor `json:"actor"`
	Outcome          string     `json:"outcome" enum:"closed,already_closed,refused"`
	Code             *string    `json:"code" enum:"CLOSE_REVISION_STALE,CLOSE_CHILD_OPEN,CLOSE_PULL_REQUEST_OPEN,CLOSE_DELIVERY_MISSING,CLOSE_CHECK_FAILED,CLOSE_CHECK_PENDING,CLOSE_DEFECT_OPEN,CLOSE_ASK_OPEN"`
	Reason           string     `json:"reason"`
	Revision         int64      `json:"revision" minimum:"0"`
	AnsweredAt       time.Time  `json:"answered_at"`
}

// CloseBlocker is one rule that holds a close back, and the rows that it names.
type CloseBlocker struct {
	Rule  string   `json:"rule" enum:"CLOSE_CHILD_OPEN,CLOSE_PULL_REQUEST_OPEN,CLOSE_DELIVERY_MISSING,CLOSE_CHECK_FAILED,CLOSE_CHECK_PENDING,CLOSE_DEFECT_OPEN,CLOSE_ASK_OPEN"`
	Keys  []string `json:"keys" nullable:"false"`
	Count int      `json:"count" minimum:"0"`
}

// CloseState says whether an issue is closed and how, and holds the record of its newest close
// request, if it has one.
type CloseState struct {
	Issue          string         `json:"issue"`
	Revision       int64          `json:"revision" minimum:"0"`
	State          string         `json:"state" enum:"open,closed"`
	Blockers       []CloseBlocker `json:"blockers" nullable:"false"`
	Disposition    *string        `json:"disposition" enum:"verified,ordinary,cancelled"`
	CloseRequestID *string        `json:"close_request_id" format:"uuid"`
	CloseSequence  int64          `json:"close_sequence,omitempty" minimum:"1"`
	FoldedInto     string         `json:"folded_into,omitempty"`
	Reason         string         `json:"reason,omitempty"`
	Request        *CloseRecord   `json:"request"`
}
