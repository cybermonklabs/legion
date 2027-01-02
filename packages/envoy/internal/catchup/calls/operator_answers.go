package calls

import "encoding/json"

// The statuses of a report.
const (
	StatusReport       = "report"
	StatusNotKnownHere = "not_known_here"
)

// Report is the answer to the operator's question how a session's mail stands. It has no field for a text, a topic or a
// sender. What could not be read is absent, and Unread names what it rests on. Each list that can grow long has at most 256
// entries and the number of the others beside it, so the longest report fits into one NATS message. ReasonsLeftOut counts
// reasons that speak of other sessions, and of more gaps than fit the losses stand first. While the loss of a move cannot
// be judged, Gaps stands without it, and Unread names what it waits for.
type Report struct {
	Status            string          `json:"status"`
	Session           string          `json:"session,omitzero"`
	At                int64           `json:"at,omitzero"`
	MailboxID         string          `json:"mailbox_id,omitzero"`
	LogID             string          `json:"log_id,omitzero"`
	Reasons           []ReportReason  `json:"reasons,omitzero"`
	ReasonsLeftOut    uint64          `json:"reasons_left_out,omitzero"`
	Mailboxes         []ReportMailbox `json:"mailboxes,omitzero"`
	MailboxesLeftOut  *uint64         `json:"mailboxes_left_out,omitzero"`
	AtHost            []ReportCopy    `json:"at_host,omitzero"`
	AtHostLeftOut     *uint64         `json:"at_host_left_out,omitzero"`
	RefusedAbovePlace []ReportRefused `json:"refused_above_place,omitzero"`
	RefusedLeftOut    *uint64         `json:"refused_left_out,omitzero"`
	Gaps              []ReportGap     `json:"gaps,omitzero"`
	GapsLeftOut       *uint64         `json:"gaps_left_out,omitzero"`
	GivenAgain        []ReportStretch `json:"given_again,omitzero"`
	Late              *uint64         `json:"late,omitzero"`
	Fanout            []ReportFanout  `json:"fanout,omitzero"`
	Unread            []string        `json:"unread,omitzero"`
}

// ReportReason is one thing that holds mail back now. Session is the replaced session whose mailbox Code speaks of.
type ReportReason struct {
	Code       string  `json:"code"`
	Since      *int64  `json:"since,omitzero"`
	By         string  `json:"by,omitzero"`
	Change     *uint64 `json:"change,omitzero"`
	Seq        *uint64 `json:"seq,omitzero"`
	LogSeq     *uint64 `json:"log_seq,omitzero"`
	LagMS      *int64  `json:"lag_ms,omitzero"`
	LogBehind  *uint64 `json:"log_behind,omitzero"`
	Session    string  `json:"session,omitzero"`
	Why        string  `json:"why,omitzero"`
	DirectMail *bool   `json:"direct_mail,omitzero"`
}

// ReportMailbox is the session's own mailbox, or one that it reads for a session that it replaced.
type ReportMailbox struct {
	Session        string            `json:"session"`
	Place          *ReportPlace      `json:"place,omitzero"`
	Newest         *uint64           `json:"newest,omitzero"`
	Waiting        *uint64           `json:"waiting,omitzero"`
	WaitingIsLeast *bool             `json:"waiting_is_least,omitzero"`
	LogMayHoldMore *bool             `json:"log_may_hold_more,omitzero"`
	Oldest         Known[ReportCopy] `json:"oldest,omitzero"`
	WithheldNewest Known[uint64]     `json:"withheld_newest,omitzero"`
	PassedUnseen   Known[uint64]     `json:"passed_unseen,omitzero"`
}

// Known is a fact that was read. A Value of nil says that there is none. The zero Known was not read and is left out.
type Known[T any] struct {
	Read  bool
	Value *T
}

// IsZero leaves a fact that was not read out of the answer.
func (k Known[T]) IsZero() bool { return !k.Read }

// MarshalJSON writes null where there is none.
func (k Known[T]) MarshalJSON() ([]byte, error) { return json.Marshal(k.Value) }

// ReportPlace is how far a mailbox is handled. LogID stands only where LogSeq counts under another log than the present
// one.
type ReportPlace struct {
	Seq    uint64 `json:"seq"`
	LogSeq uint64 `json:"log_seq"`
	LogID  string `json:"log_id,omitzero"`
}

// ReportCopy is one copy. Where it could not be read it has its number alone.
type ReportCopy struct {
	Session   string `json:"session,omitzero"`
	Seq       uint64 `json:"seq"`
	LogSeq    uint64 `json:"log_seq,omitzero"`
	LogID     string `json:"log_id,omitzero"`
	MessageID string `json:"message_id,omitzero"`
	FirstAt   int64  `json:"first_at,omitzero"`
}

// ReportRefused is a number above the place that a library refused.
type ReportRefused struct {
	Seq    uint64 `json:"seq"`
	Notice string `json:"notice"`
}

// ReportGap is a gap that no host has confirmed. One that is not Noted has no GapID yet: the session's next question
// notes it.
type ReportGap struct {
	GapID     string `json:"gap_id,omitzero"`
	Kind      string `json:"kind"`
	Session   string `json:"session"`
	MailboxID string `json:"mailbox_id"`
	LastLost  uint64 `json:"last_lost,omitzero"`
	Since     int64  `json:"since"`
	To        string `json:"to,omitzero"`
	OpenStart bool   `json:"open_start,omitzero"`
	Reason    string `json:"reason,omitzero"`
	Noted     bool   `json:"noted"`
}

// ReportStretch is a stretch that an operator gave again, as far as no host has confirmed it.
type ReportStretch struct {
	Session string `json:"session"`
	Since   int64  `json:"since"`
	GivenAt int64  `json:"given_at"`
	Next    uint64 `json:"next"`
	To      uint64 `json:"to"`
}

// ReportFanout is how far fan-out is in one slice. Passed is 0 while its place counts under another log than the present
// one, and WrittenAt is 0 where it has none.
type ReportFanout struct {
	Slice     int      `json:"slice"`
	Sessions  []string `json:"sessions"`
	Passed    uint64   `json:"passed"`
	LogLast   uint64   `json:"log_last"`
	WrittenAt int64    `json:"written_at"`
	LagMS     *int64   `json:"lag_ms,omitzero"`
}

// Given is the answer to the operator's wish to give handled mail again.
type Given struct {
	Status   string `json:"status"`
	GivenAt  int64  `json:"given_at,omitzero"`
	From     uint64 `json:"from,omitzero"`
	To       uint64 `json:"to,omitzero"`
	EndsOpen *bool  `json:"ends_open,omitzero"`
	By       string `json:"by,omitzero"`
}

// PlaceSet is the answer to the operator's wish to set a wrong place back.
type PlaceSet struct {
	Status string       `json:"status"`
	Place  *ReportPlace `json:"place,omitzero"`
}
