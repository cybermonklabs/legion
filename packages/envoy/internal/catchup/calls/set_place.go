package calls

import (
	"context"

	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/chains"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/forms"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/lists"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/mailrules"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

const (
	placeSet   = "set"
	placeRight = "right"
	placeWaits = "unavailable"
)

// SetPlace puts a place that lies above every copy of its mailbox just below the first one that still stands, with a gap
// in the same write. It changes no other place, and none while fan-out names a copy that the mailboxes have lost. Where
// another session reads the mailbox, that one gets it back among its unfinished ones, also by a repeat.
func (c *Calls) SetPlace(ctx context.Context, conns stores.Conns, session string) (PlaceSet, error) {
	store, err := stores.New(conns, c.settings.Places, stores.Tool, new(bus.LeaderAsks))
	if err != nil {
		return PlaceSet{}, err
	}
	return readAnew(func() (PlaceSet, error) { return c.setPlace(ctx, store, session) })
}

func (c *Calls) setPlace(ctx context.Context, store *stores.Store, session string) (PlaceSet, error) {
	at, err := c.settings.Keeper.Finished(ctx, store, session, nil)
	if err != nil {
		return PlaceSet{}, err
	}
	facts, err := c.placeFacts(ctx, store, at.State)
	if err != nil {
		return PlaceSet{}, err
	}
	ruled := mailrules.SetPlace(facts)
	switch ruled.Status {
	case placeWaits:
		return PlaceSet{}, &lists.TryAgain{Why: "the mailboxes or the log name no first message"}
	case placeSet:
		since, open := mailrules.LostGapStart(c.settings.Clock.Now().UnixMilli(), nil)
		gap := mailrules.Gap{Kind: native.SessionMailGapKindLost, Session: session, MailboxID: at.Mailboxes.Name, Since: since, OpenStart: open}
		if _, err := c.settings.Keeper.NoteGap(ctx, store, at.State, gap, func(record *stores.Session) error {
			return changeNumbers(session, record, func(numbers *mailrules.MailboxNumbers) {
				numbers.Place, numbers.OthersPlace, numbers.GivenAgain = ruled.Place, ruled.OthersPlace, nil
			})
		}); err != nil {
			return PlaceSet{}, err
		}
	case placeRight:
	default:
		return PlaceSet{Status: ruled.Status}, nil
	}
	if facts.Replaced {
		reader, err := c.chainEnd(ctx, store, at.State)
		if err != nil {
			return PlaceSet{}, err
		}
		if reader != "" {
			if err := c.settings.Keeper.ReopenAt(ctx, store, at.State, reader, []string{session}); err != nil {
				return PlaceSet{}, err
			}
		}
	}
	return PlaceSet{Status: ruled.Status, Place: reportPlace(ruled.Place, at.Log.Name)}, nil
}

func (c *Calls) placeFacts(ctx context.Context, store *stores.Store, at lists.State) (facts mailrules.SetPlaceFacts, err error) {
	move, err := knownMove(ctx, store, at.Session)
	if err != nil {
		return facts, err
	}
	known, err := c.knownHere(ctx, store, at, move)
	if err != nil || !known {
		return mailrules.SetPlaceFacts{Known: true, NotKnownHere: true}, err
	}
	numbers, err := forms.Numbers(at.Session, at.Record)
	if err != nil {
		return facts, err
	}
	facts = mailrules.SetPlaceFacts{
		Known: true, Place: numbers.Place, OthersPlace: numbers.OthersPlace, Replaced: !readsItsOwn(at), RowNewest: newestIn(at),
		MailboxFirst: at.Mailboxes.Info.State.FirstSeq, LogFirst: at.Log.Info.State.FirstSeq, LogID: at.Log.Name,
	}
	if facts.RowNewest != 0 {
		newest, err := c.copyAt(ctx, store, at, at, facts.RowNewest)
		if err != nil || newest.Found == chains.NoAnswer {
			return facts, &lists.TryAgain{Why: "the newest copy was not read", Err: err}
		}
		facts.RowCopy = newest.word()
	}
	page := store.OpenMailboxPage(at.Mailboxes)
	if facts.Wrong, err = c.placeIsWrong(ctx, page, at, facts.Replaced); err != nil {
		return facts, &lists.TryAgain{Why: "the copy at the place was not read", Err: err}
	}
	if _, err := page.Close(ctx); err != nil {
		return facts, &lists.TryAgain{Why: "the mailboxes changed under the call", Err: err}
	}
	return facts, nil
}

func (l copyLook) word() string {
	switch {
	case l.Found == chains.Here:
		return "present"
	case l.ended:
		return "expired"
	}
	return "missing"
}
