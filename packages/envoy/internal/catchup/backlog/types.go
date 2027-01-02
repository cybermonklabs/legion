// Package backlog keeps the reader's chain and scheduling rules separate from its clock and storage.
// Callers supply all times, serialize operations and complete each Work before asking for another.
// Reading uses separate near and far session orders, two-request reach and one-minute served-session decisions.
package backlog

import "time"

const (
	RetryLeast = 5 * time.Second
	RetryMost  = 30 * time.Second
	// QuestionHold is how long a question waits for its copies. One call that a replica hands on to another can ask two in
	// a row, and 4 of its 5 seconds are for reading. So the first ends by itself, up to 0.1 seconds late, and the second
	// ends with the reading: its session then hears when to ask again, and its copies stay with the reader.
	QuestionHold = 2250 * time.Millisecond
	PageMinimum  = 20
	PageMaximum  = 100
	PageKeep     = 15 * time.Second
	SessionKeep  = 45 * time.Second
	RowAge       = time.Minute
	LookupPause  = 50 * time.Millisecond
	LookupSilent = 2 * time.Minute
	LookupTries  = 20
	Batch        = 1000
	Rush         = 100
	RushHold     = 15 * time.Second
	FarWait      = 10 * time.Minute
	FarShare     = 15 * time.Second
)

const (
	Reading  = "reading"
	Nothing  = "nothing to serve"
	WrongRow = "the row's newest number is wrong"
)

// Copy supplies the mailbox number and the predecessor that proves its session chain.
// Its predecessor must be below its own number; a first copy names zero.
type Copy interface {
	BacklogNumber() uint64
	BacklogBefore() uint64
	// BacklogBytes is what the copy takes of the memory while the reader holds it. It never changes.
	BacklogBytes() int
}

// Request carries a row's descending list above After, not proof of the chain.
// Whole says that the list reaches After; Old divides ordinary old numbers from the caller's newer ones.
type Request struct {
	SID     string   `json:"sid"`
	After   uint64   `json:"after"`
	Listed  []uint64 `json:"listed"`
	Whole   bool     `json:"whole,omitempty"`
	Old     uint64   `json:"old"`
	Last    uint64   `json:"last"`
	Mailbox string   `json:"mailbox"`
	Rowed   int64    `json:"rowed"`
	Misfit  bool     `json:"misfit,omitempty"`
}

// Answer contains a page or a retry delay in milliseconds.
// First is the lowest mailbox number observed for the original page, including on a resend.
// Behind is the newest taken entry named by a later copy before Gone, or zero if none is above After.
// It is never an entry that the list lacks though it reaches that far, since a listed one below it can be missing.
// Beside holds each number at which a copy stands that the chain passes by, also one that nobody can read.
// A number above the last one of the page waits for a later page, since the chain can still need it.
// The last page ends at the highest number that the reader serves, so it names all that are left.
type Answer[T Copy] struct {
	Texts      []T      `json:"texts,omitempty"`
	Gone       uint64   `json:"gone,omitempty"`
	Behind     uint64   `json:"behind,omitempty"`
	First      uint64   `json:"first,omitempty"`
	Beside     []uint64 `json:"beside,omitempty"`
	RetryAfter int64    `json:"retry_after_ms,omitempty"`
	Why        string   `json:"why,omitempty"`
}

// Finding distinguishes an unanswered lookup from an answered absence or a damaged copy.
type Finding int

const (
	FoundNothing Finding = iota
	FoundAbsent
	FoundCopy
	FoundUnread
	FoundGone
	FoundBeyond
	FoundOther
)

// Work is an opaque reading token returned by Mail.Work.
// From and Until are inclusive; Count limits the copies accepted from that range.
// Reach permits a second open request through that number without accepting more than Count copies.
type Work[T Copy] struct {
	way         *sweep[T]
	Mailbox     string
	From, Until uint64
	Reach       uint64
	Count       int
}

// Read pairs a delivered copy with the session identified by its stored subject.
type Read[T Copy] struct {
	Session int
	Text    T
}

// Lookup is an opaque token for one requested number; return it unchanged to Mail.LookedUp.
// Last says that one more FoundAbsent makes the number lost, so the caller asks every server before it says that.
type Lookup[T Copy] struct {
	Session int
	SID     string
	Number  uint64
	Last    bool
	waiting *session[T]
}

// Stats reports the bytes of the copies and the sessions still held by the reader, and its near reading position.
type Stats struct {
	Ways, Held, Waiting int
	Position            uint64
}

// GoesOut releases a nonempty final page, a full-enough page, or a page whose oldest copy has waited.
func GoesOut(ready int, waits time.Duration, last bool) bool {
	return ready != 0 && (last || ready >= PageMinimum || waits >= RetryLeast)
}
