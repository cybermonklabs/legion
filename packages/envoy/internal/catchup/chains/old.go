package chains

import (
	"context"
	"errors"
	"slices"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/copies"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
)

const oldWithin = 3 * time.Second

// ErrElsewhere is what each function of Old returns where another replica reads the old copies now.
var ErrElsewhere = errors.New("chains: another replica reads the old mail")

// Old is the reader of old copies. Each function ends with its context, which leaves it three seconds: the reader holds a
// question for up to 2.35, and the rest is for the two ways. Entry and Entries say Nowhere only where all three servers
// have answered one question, and NoAnswer while one of them is silent. Entries asks for all of wanted in one question
// and answers in their order.
type Old interface {
	Run(ctx context.Context, q Question) (OldRun, error)
	Entry(ctx context.Context, mailbox stores.Identity, session string, seq uint64) (copies.Entry, Found, error)
	Entries(ctx context.Context, mailbox stores.Identity, wanted []Wanted) ([]Reading, error)
}

// Wanted is the number of one entry in the mailbox of a session.
type Wanted struct {
	Session string
	Seq     uint64
}

// Reading is what a question has shown of one Wanted. Entry is set for Here alone.
type Reading struct {
	Entry copies.Entry
	Found Found
}

// Entries asks Old for each of wanted, whatever the leader has of it. Without an answer it returns nil.
func (w *Walker) Entries(ctx context.Context, mailbox stores.Identity, wanted []Wanted) []Reading {
	if w.Old == nil || len(wanted) == 0 || ctx.Err() != nil {
		return nil
	}
	ctx, cancel := w.Clock.WithTimeout(ctx, oldWithin)
	defer cancel()
	read, err := w.Old.Entries(ctx, mailbox, wanted)
	if w.unanswered(err) {
		return nil
	}
	return read
}

func (w *Walker) unanswered(err error) bool {
	if w.Elsewhere != nil && errors.Is(err, ErrElsewhere) {
		w.Elsewhere()
	}
	return err != nil
}

// Question is what the reader has to know of one mailbox. Listed has the numbers above After, the newest first, and is a
// hint. Whole says that it reaches down to After, and Misfit that the copies do not bear it out. The reader has the copies
// below Old by itself. Old is not the replica's own border, since with the same one the two could send a session back
// and forth. Last is the last number of the mailboxes, and RowAt the time of the row's newest copy, in nanoseconds
// since 1970 as in the row.
type Question struct {
	Session string
	Mailbox string
	After   uint64
	Listed  []uint64
	Whole   bool
	Misfit  bool
	Old     uint64
	Last    uint64
	RowAt   int64
}

// Lost is what only the reader can say of a chain, in the words of backlog.Answer: all up to Gone is lost, Behind is the
// newest entry before it that a later one names, First is the mailbox's first number, and the chain passes Beside by.
type Lost struct {
	Gone   uint64
	Behind uint64
	First  uint64
	Beside []uint64
}

// OldRun is an answer of the reader. WrongRow says that the row's newest number is no copy of the session.
type OldRun struct {
	Entries []copies.Entry
	Lost
	Waits    bool
	WrongRow bool
}

func (l leader) question(s Start, listed []uint64, whole bool) Question {
	last := l.at.Info.State.LastSeq
	q := Question{
		Session: s.Session, Mailbox: l.at.Name, After: s.After, Listed: slices.Clone(listed), Whole: whole,
		Old: last - min(last, OldBehind/2), Last: last, RowAt: s.Row.StoredAt,
	}
	slices.Reverse(q.Listed)
	return q
}

func (w *Walker) ask(ctx context.Context, q Question, at uint64) Run {
	waits := Run{Stop: Waits, Why: ForOld, At: at}
	if w.Old == nil {
		return waits
	}
	began := w.Clock.Now()
	if w.cutShort(ctx, began, oldWithin) {
		waits.Why = ForTime
		return waits
	}
	within, cancel := w.Clock.WithTimeout(ctx, oldWithin)
	defer cancel()
	answer, err := w.Old.Run(within, q)
	if w.unanswered(err) {
		if w.cutShort(ctx, began, oldWithin) {
			waits.Why = ForTime
		}
		return waits
	}
	w.took(answer.Entries...)
	if answer.WrongRow {
		waits.Why = ForNewest
		return waits
	}
	reached := answer.Gone
	if n := len(answer.Entries); n != 0 {
		reached = max(reached, answer.Entries[n-1].Seq)
	}
	for _, number := range answer.Beside {
		reached = max(reached, number)
	}
	if answer.Waits || reached == 0 {
		return waits
	}
	run := Run{Entries: answer.Entries, Stop: More, Lost: answer.Lost}
	if reached >= q.Listed[0] {
		run.Stop = Complete
	}
	return run
}
