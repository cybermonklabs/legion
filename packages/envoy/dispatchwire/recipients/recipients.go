// Package recipients holds the write_recipients member of a write's answer: whom the write's events
// reached, as the Dispatch server sends it and the dispatch command reads it.
package recipients

// WriteRecipients is the audience of one write's events. Known is false when Dispatch could not
// learn the whole audience. EventIDs are the events that the write appended.
type WriteRecipients struct {
	Known    bool             `json:"known"`
	Items    []WriteRecipient `json:"items"`
	EventIDs []int64          `json:"event_ids"`
}

// WriteRecipient is one receiver of a write's events: a person, a session or a role, with the
// state of its delivery and the delivery attempts made for it.
type WriteRecipient struct {
	Kind      string                  `json:"kind"`
	ID        string                  `json:"id"`
	State     string                  `json:"state"`
	SessionID *string                 `json:"session_id,omitempty"`
	Attempts  []WriteRecipientAttempt `json:"attempts,omitempty" nullable:"false"`
}

// WriteRecipientAttempt is one attempt to deliver a write's event to a receiver.
type WriteRecipientAttempt struct {
	ItemID    string  `json:"item_id"`
	Target    string  `json:"target"`
	SessionID *string `json:"session_id,omitempty"`
	State     string  `json:"state"`
	Kept      bool    `json:"kept"`
	Attempt   int     `json:"attempt"`
	Delivery  string  `json:"delivery"`
}
