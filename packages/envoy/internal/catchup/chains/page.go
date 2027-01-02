// Package chains reads what a session lacks of one mailbox. It gives out only copies that fit without a doubt, and asks
// the reader of old copies for everything else.
package chains

import (
	"context"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/catchup/copies"
	"github.com/sjawhar/envoy/internal/catchup/mailrules"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// OldBehind is how many newer entries make a copy old.
const OldBehind = 100_000

// RowWithin is how old a copy can be while only fan-out's own note of it is behind, since fan-out writes that
// up to a second later.
const RowWithin = 3 * time.Second

const walkFor = 6 * time.Second

// Start is where one mailbox is read from. Began is when the call began: six seconds later the walk ends with what is
// there. Reach is 0 but for the session's own mailbox. Copies and Bytes are the room that is left in the page. Copies is
// at least 1. Bytes only ends the reading, so a run can be larger than it. The walk reads one copy more than Copies,
// and a second one whatever Bytes is, since only the next copy shows that the one before it belongs to the chain.
type Start struct {
	Session string
	Began   time.Time
	After   uint64
	Row     native.FanoutRow
	Reach   uint64
	Copies  int
	Bytes   int
}

// Stop is why a run ends. Complete says that it has all that the row lists and Reach, and More that the mailbox goes on
// behind its entries and losses, of which it then has at least one.
type Stop string

const (
	Complete Stop = "complete"
	More     Stop = "more"
	Waits    Stop = "waits"
)

// Why is what a run waits for: the row of fan-out, the answer for a copy, the reader of old copies, a copy at the row's
// newest number, or nothing but more time. A run waits for the row only at a copy that is younger than three seconds,
// since fan-out writes the row up to a second after the copy. ForTime says that the walk had to end before a server had
// two seconds for the copy, or the reader was asked, so it says nothing of either. ForReader says that the reader was asked
// and the walk had to end before the three seconds that it has for a question: the copy is the reader's to bring, and it
// reads on for the next question.
type Why string

const (
	ForRow    Why = "row"
	ForCopy   Why = "copy"
	ForOld    Why = "old"
	ForNewest Why = "newest"
	ForTime   Why = "time"
	ForReader Why = "reader"
)

// Run is what follows Start.After, the lowest number first. Lost is empty unless Old has answered. A run of Old can have
// more copies than Start has room for.
//
// Why and At, the number at which the walk ended, stand beside More too where a copy behind Entries got no answer: the
// next walk would only wait for it again.
type Run struct {
	Entries []copies.Entry
	Stop    Stop
	Why     Why
	At      uint64
	Lost
}

// Walker reads the mailboxes for the calls of one replica. It holds nothing between two of them.
type Walker struct {
	Clock clock.Clock
	// Old may be nil. Then all that the replica does not give out by itself waits.
	Old Old
	// Timed hears how long each read of one number took, and may be nil.
	Timed func(time.Duration)
	// Took may be nil. It gets each entry that was read, also one for which the run then has no room, and several at once.
	Took func(copies.Entry)
	// Elsewhere may be nil. It hears each ErrElsewhere of Old, several at once too.
	Elsewhere func()
}

func (w *Walker) took(entries ...copies.Entry) {
	if w.Took == nil {
		return
	}
	for _, entry := range entries {
		w.Took(entry)
	}
}

// Walk reads on from s.After. What it returns counts only once page.Close has agreed.
func (w *Walker) Walk(ctx context.Context, page *stores.MailboxPage, s Start) Run {
	return w.walk(ctx, leader{at: page.Identity(), read: page.Read}, s)
}

func (w *Walker) walk(ctx context.Context, from leader, s Start) Run {
	ctx, cancel := w.Clock.WithDeadline(ctx, s.Began.Add(walkFor))
	defer cancel()
	index := Index(s.Row, from.at)
	missing := mailrules.MissingAfter(index, s.After)
	listed, whole := missing.Numbers, missing.Complete && index.Newest != 0
	if len(listed) == 0 && !missing.Complete {
		listed = []uint64{index.Newest}
	}
	behind := s.Reach > max(index.Newest, s.After)
	if behind {
		listed = append(listed, s.Reach)
	}
	if len(listed) == 0 {
		return Run{Stop: Complete}
	}
	q := from.question(s, listed, whole)
	if from.old(listed[0]) {
		return w.ask(ctx, q, listed[0])
	}

	c := newChain(s, listed)
	if !whole {
		lowest, _ := c.take()
		c.put(lowest, w.get(ctx, from, s.Session, listed[lowest]))
		whole = c.fit == 1
	}
	w.readsOn(ctx, from, c)
	why, at := c.unanswered()
	out := c.fit
	if out != 0 {
		if last := listed[out-1]; last != index.Newest && (!behind || last != s.Reach) {
			out--
		}
		out = min(out, s.Copies)
	}
	if out != 0 {
		run := Run{Stop: More, Why: why, At: at, Entries: make([]copies.Entry, out)}
		for i := range run.Entries {
			run.Entries[i] = c.reads[i].entry
		}
		if out == len(listed) {
			run.Stop = Complete
		}
		return run
	}
	ended := c.reads[c.fit]
	switch {
	case why != "":
		return Run{Stop: Waits, Why: why, At: at}
	case behind && (whole || listed[c.fit] == s.Reach) && !ended.storedAt.IsZero() && w.Clock.Now().Sub(ended.storedAt) < RowWithin:
		return Run{Stop: Waits, Why: ForRow, At: listed[c.fit]}
	}
	q.Whole, q.Misfit = whole, whole || ended.found != Here
	return w.ask(ctx, q, listed[c.fit])
}
