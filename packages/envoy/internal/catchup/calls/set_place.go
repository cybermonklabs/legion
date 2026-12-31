package calls

import (
	"context"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/catchup/chains"
	"github.com/sjawhar/envoy/internal/catchup/forms"
	"github.com/sjawhar/envoy/internal/catchup/lists"
	"github.com/sjawhar/envoy/internal/catchup/mailrules"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	placeSet   = "set"
	placeRight = "right"
	placeWaits = "unavailable"
)

// SetPlace puts a place that lies above every copy of its mailbox just below the first one that still stands, with a gap
// in the same write. It changes no other place, and none while fan-out names a copy that the mailboxes have lost. Where
// another session reads the mailbox, that one gets it back among its unfinished ones, also by a repeat.
func (c *Calls) SetPlace(ctx context.Context, conn *nats.Conn, session string) (PlaceSet, error) {
	store, err := stores.New(conn, c.settings.Places, stores.Tool)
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
	move := c.moves(ctx, store, at.Session)
	if move.state == moveUnread {
		return facts, &lists.TryAgain{Why: "the session's move was not read", Err: move.err}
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
	page := store.OpenMailboxPage(at.Mailboxes)
	_, found := c.settings.Walker.One(ctx, page, at.Session, facts.RowNewest)
	wrong, err := c.placeIsWrong(ctx, page, at, facts.Replaced)
	if err != nil {
		return facts, &lists.TryAgain{Why: "the copy at the place was not read", Err: err}
	}
	closed, err := page.Close(ctx)
	if err != nil {
		return facts, &lists.TryAgain{Why: "the mailboxes changed under the call", Err: err}
	}
	if facts.MailboxNewest = facts.RowNewest; !wrong {
		facts.MailboxNewest = max(facts.RowNewest, facts.Place.Seq, facts.OthersPlace.Seq)
	}
	facts.RowCopy, err = c.copyAt(facts.RowNewest, found, at, closed)
	return facts, err
}

func (c *Calls) copyAt(newest uint64, found chains.Found, at lists.State, closed stores.Identity) (string, error) {
	switch {
	case newest == 0:
		return "", nil
	case found == chains.NoAnswer:
		return "", &lists.TryAgain{Why: "the newest copy was not read"}
	case found == chains.Here:
		return "present", nil
	}
	ended, known := hasEnded(c.settings.Clock.Now().UnixMilli(), newest, chains.Index(at.Row, at.Mailboxes), at.Row, closed.Info)
	if found == chains.Below || ended && known {
		return "expired", nil
	}
	return "missing", nil
}
