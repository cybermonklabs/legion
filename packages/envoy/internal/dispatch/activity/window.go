package activity

import (
	"fmt"
	"time"
)

// MaxWindow is the longest window GET /api/v2/activity reads.
const MaxWindow = 7 * 24 * time.Hour

// MaxWindowText is MaxWindow in the words of a refusal.
const MaxWindowText = "7 days"

// Window is the half-open window [From, To) of a read, in UTC and exact to a nanosecond. An
// instant t is in it when From <= t and t < To. A span [start, end) touches it when start < To and
// end > From; a span with no end yet touches it when start < To.
type Window struct {
	From time.Time `json:"from"`
	To   time.Time `json:"to"`
}

// Refusal is a query member that the route refuses with 400 INVALID_INPUT: Member names the query
// key and Text says the rule in the words the refusal gives.
type Refusal struct {
	Member string
	Text   string
}

func (r *Refusal) Error() string { return r.Member + ": " + r.Text }

// NewWindow checks the window a request names: both bounds given, From before To, and at most
// MaxWindow between them. It answers the window in UTC, or a *Refusal that names the member.
func NewWindow(from, to *time.Time) (Window, error) {
	switch {
	case from == nil:
		return Window{}, &Refusal{Member: "from", Text: "from is required: the window's start, an RFC3339 time, included"}
	case to == nil:
		return Window{}, &Refusal{Member: "to", Text: "to is required: the window's end, an RFC3339 time, excluded"}
	case !from.Before(*to):
		return Window{}, &Refusal{Member: "to", Text: "to must be after from"}
	case to.Sub(*from) > MaxWindow:
		return Window{}, &Refusal{Member: "to", Text: fmt.Sprintf("to must be at most %s after from, and this window is %s",
			MaxWindowText, to.Sub(*from))}
	}
	return Window{From: from.UTC(), To: to.UTC()}, nil
}

// Holds says that the instant at is in the window.
func (w Window) Holds(at time.Time) bool { return !at.Before(w.From) && at.Before(w.To) }

// Touches says that the span from start to end touches the window; a nil end is a span with no
// end yet.
func (w Window) Touches(start time.Time, end *time.Time) bool {
	return start.Before(w.To) && (end == nil || end.After(w.From))
}
