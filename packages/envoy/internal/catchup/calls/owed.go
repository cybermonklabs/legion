package calls

import (
	"context"
	"slices"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/copies"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/lists"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/mailrules"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
)

const hostHolds = 16

// Owed is the copy that has waited longest for a host that could take it. Behind is the last number of its mailbox that
// is handled or that a program has: it stays the same for as long as that copy waits, also where fan-out's row lists
// too few numbers to name it. StoredAt is when the log stored the message, or the mailboxes a gap of fan-out.
type Owed struct {
	Mailbox  string
	Behind   uint64
	Seq      uint64
	StoredAt time.Time
}

// OldestOwed is nil where nothing waits that no program has, and where each program is busy: a library gives its host 16
// copies at one time, so what comes behind them waits by nobody's fault. programs has, for each program that counts, the
// highest number that its host has of each mailbox. It writes nothing.
func (c *Calls) OldestOwed(ctx context.Context, conns stores.Conns, session string, programs []map[string]uint64) (*Owed, error) {
	store, err := stores.New(conns, c.settings.Places, stores.HeartbeatMail, new(bus.LeaderAsks))
	if err != nil {
		return nil, err
	}
	own, err := c.settings.Keeper.Finished(ctx, store, session, nil)
	if err != nil {
		return nil, err
	}
	read, err := c.follows(ctx, store, own.State, own.Record.Unfinished, c.asItStands)
	if err != nil {
		return nil, err
	}
	finished, err := looked(read, c.settings.Clock.Now().UnixMilli())
	if err != nil {
		return nil, err
	}
	var boxes []waitingBox
	if readsItsOwn(own.State) {
		boxes, err = withWaiting(boxes, own.State, true)
	}
	for _, each := range read {
		if err == nil && !finished[each.Session] {
			boxes, err = withWaiting(boxes, each.At.State, false)
		}
	}
	if err != nil || !slices.ContainsFunc(programs, func(has map[string]uint64) bool { return takesMore(boxes, has) }) {
		return nil, err
	}
	page := store.OpenMailboxPage(own.Mailboxes)
	var oldest *Owed
	for _, box := range boxes {
		first, err := box.first(ctx, page, programs)
		if err != nil {
			return nil, err
		}
		if first != nil && (oldest == nil || first.StoredAt.Before(oldest.StoredAt)) {
			oldest = first
		}
	}
	if oldest == nil {
		return nil, nil
	}
	if _, err := page.Close(ctx); err != nil {
		return nil, err
	}
	return oldest, nil
}

type waitingBox struct {
	session string
	facts   mailrules.WaitingFacts
}

func withWaiting(boxes []waitingBox, at lists.State, own bool) ([]waitingBox, error) {
	box, err := newMailbox(at, own)
	if err != nil {
		return nil, err
	}
	facts := mailrules.WaitingFacts{
		Known: true, MailboxCurrent: at.Record.MailboxID == "" || at.Record.MailboxID == at.Mailboxes.Name,
		Place: box.place().Seq, StoreFirst: at.Mailboxes.Info.State.FirstSeq, Index: box.index, Noted: box.numbers.NotedLost,
	}
	for _, refused := range box.numbers.Refused {
		facts.Refused = append(facts.Refused, refused.Seq)
	}
	return append(boxes, waitingBox{at.Session, facts}), nil
}

func takesMore(boxes []waitingBox, has map[string]uint64) bool {
	held := 0
	for _, box := range boxes {
		of := mailrules.HeldByProgram(box.facts, has[box.session])
		if held += of.Count; of.IsLeast || held >= hostHolds {
			return false
		}
	}
	return true
}

func (b waitingBox) first(ctx context.Context, page *stores.MailboxPage, programs []map[string]uint64) (*Owed, error) {
	behind := b.facts.Place
	for _, has := range programs {
		behind = max(behind, has[b.session])
	}
	for seq, waits := mailrules.FirstWaiting(b.facts, behind); waits; seq, waits = mailrules.FirstWaiting(b.facts, seq) {
		value, err := page.Read(ctx, seq)
		if stores.MissingNumber(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		entry, err := copies.Read(value)
		if err != nil || entry.Session != b.session {
			continue
		}
		at := value.StoredAt
		if entry.Header.LogTime != 0 {
			at = time.Unix(0, entry.Header.LogTime)
		}
		return &Owed{Mailbox: b.session, Behind: behind, Seq: seq, StoredAt: at}, nil
	}
	return nil, nil
}
