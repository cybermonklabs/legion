package calls

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/catchup/chains"
	"github.com/sjawhar/envoy/internal/catchup/forms"
	"github.com/sjawhar/envoy/internal/catchup/lists"
	"github.com/sjawhar/envoy/internal/catchup/mailrules"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const readingsAtMost = 3

const placeCheckWithin = 2 * time.Second

// ErrPlaceTooHigh is why a receipt above the newest number of fan-out's row has to come again. An honest one can come a
// moment before that row.
var ErrPlaceTooHigh = errors.New("calls: fan-out's row does not name the place of the receipt yet")

func readAnew[T any](try func() (T, error)) (T, error) {
	for range readingsAtMost {
		if got, err := try(); !overtaken(err) {
			return got, notCrowded(err)
		}
	}
	var none T
	return none, &lists.TryAgain{Why: "another writer was first each time", Err: lists.ErrChanged}
}

// Receipt notes how far a session has handled its mailbox and those of the sessions that it replaced, and answers with
// the places that stand then. It goes by the last finished list, so it waits for none. For a replaced session's mailbox
// whose place it does not name, it begins no place of others: that place says that somebody has heard of what the
// session itself passed unseen.
func (c *Calls) Receipt(ctx context.Context, conn *nats.Conn, caller Caller, request native.SessionReceiptRequest) (native.SessionPlaces, error) {
	store, err := stores.New(conn, c.settings.Places, stores.Receipt)
	if err != nil {
		return native.SessionPlaces{}, err
	}
	call := &receiptCall{Calls: c, store: store, session: caller.Session, said: saidBy(caller, request)}
	return readAnew(func() (native.SessionPlaces, error) { return call.try(ctx) })
}

func saidBy(caller Caller, request native.SessionReceiptRequest) mailrules.Receipt {
	said := mailrules.Receipt{MailboxID: request.MailboxID, ContextID: caller.ContextID, Handled: (*mailrules.Handled)(request.Handled)}
	for session, place := range request.Places {
		said.Places = append(said.Places, mailrules.MailboxPlace{Session: session, Position: mailrules.Position(place)})
	}
	for _, gap := range request.Gaps {
		said.Gaps = append(said.Gaps, mailrules.GapReceipt{Session: gap.Session, ID: gap.GapID})
	}
	for _, given := range request.GivenAgain {
		said.GivenAgain = append(said.GivenAgain, mailrules.ReplayReceipt{GivenAt: int64(given.GivenAt), Session: given.Session, Seq: given.Seq})
	}
	return said
}

type receiptCall struct {
	*Calls
	store   *stores.Store
	session string
	said    mailrules.Receipt
}

func (c *receiptCall) try(ctx context.Context) (native.SessionPlaces, error) {
	own, err := c.settings.Keeper.Finished(ctx, c.store, c.session, nil)
	if err != nil {
		return native.SessionPlaces{}, err
	}
	if c.said.MailboxID != own.Mailboxes.Name {
		return native.SessionPlaces{}, &Refused{Code: native.SessionCallRefusalOtherMailbox, MailboxID: own.Mailboxes.Name}
	}
	behind, err := gather(ctx, own.Record.Unfinished, func(ctx context.Context, name string) (replaced, error) {
		return c.readReplaced(ctx, c.store, own.State, name)
	})
	if err != nil {
		return native.SessionPlaces{}, err
	}
	c.checkPlaces(ctx, own.State, behind)
	facts := mailrules.ReceiptFacts{MailboxID: own.Mailboxes.Name, LogID: own.Log.Name, ContextID: own.Record.ContextID}
	facts.Mailboxes = []mailrules.ReceiptMailbox{{Session: c.session, Newest: newestIn(own.State), Read: readsItsOwn(own.State)}}
	for _, each := range behind {
		facts.Mailboxes = append(facts.Mailboxes, mailrules.ReceiptMailbox{
			Session: each.Session, Newest: newestIn(each.At.State), Read: each.Here, Replaced: true,
		})
	}
	if mailrules.ApplyReceipt(facts, c.said).Status != "stored" {
		return native.SessionPlaces{}, &lists.TryAgain{Why: "the receipt has to come again", Err: ErrPlaceTooHigh}
	}

	places := map[string]native.SessionPlace{}
	for i, mailbox := range facts.Mailboxes[1:] {
		if !mailbox.Read {
			continue
		}
		at, place, err := c.write(ctx, behind[i].At.State, mailbox, own.Record.ContextID, nil)
		if err != nil {
			return native.SessionPlaces{}, err
		}
		behind[i].At.State, places[mailbox.Session] = at, place
	}
	look, err := looked(behind)
	if err != nil {
		return native.SessionPlaces{}, err
	}
	now := c.settings.Clock.Now().UnixMilli()
	at, place, err := c.write(ctx, own.State, facts.Mailboxes[0], own.Record.ContextID, func(record *stores.Session) {
		forms.LeaveUnfinished(record, says(own.Newest, behind, look), now)
	})
	if err != nil {
		return native.SessionPlaces{}, err
	}
	for session, finished := range look {
		if finished {
			delete(places, session)
		}
	}
	if facts.Mailboxes[0].Read {
		places[c.session] = place
	}
	return native.SessionPlaces{MailboxID: at.Mailboxes.Name, LogID: at.Log.Name, Places: places}, nil
}

func (c *receiptCall) checkPlaces(ctx context.Context, own lists.State, behind []replaced) {
	ctx, cancel := c.settings.Clock.WithTimeout(ctx, placeCheckWithin)
	defer cancel()
	at := []lists.State{own}
	for _, each := range behind {
		if each.Here {
			at = append(at, each.At.State)
		}
	}
	page := c.store.OpenMailboxPage(own.Mailboxes)
	var wrong []string
	for i, each := range at {
		numbers, err := forms.Numbers(each.Session, each.Record)
		place := numbers.Place.Seq
		if i != 0 {
			place = max(place, numbers.OthersPlace.Seq)
		}
		if err != nil || numbers.MailboxID != own.Mailboxes.Name || place <= newestIn(each) || place < own.Mailboxes.Info.State.FirstSeq {
			continue
		}
		if _, found := c.settings.Walker.One(ctx, page, each.Session, place); found == chains.Foreign || found == chains.Absent {
			wrong = append(wrong, each.Session)
		}
	}
	if len(wrong) == 0 {
		return
	}
	if _, err := page.Close(ctx); err != nil {
		return
	}
	for _, session := range wrong {
		c.settings.Found(PlaceWrong, session)
	}
}

func (c *receiptCall) write(ctx context.Context, at lists.State, mailbox mailrules.ReceiptMailbox, contextID string, beside func(*stores.Session)) (lists.State, native.SessionPlace, error) {
	var confirmed int
	written, err := c.settings.Keeper.Cut(ctx, c.store, at, func(record *stores.Session) error {
		return changeNumbers(at.Session, record, func(numbers *mailrules.MailboxNumbers) {
			numbers.Gaps = mailrules.ConfirmGaps(numbers.Gaps, c.said.Gaps)
		})
	}, func(record *stores.Session) error {
		if !mailbox.Replaced {
			contextID = record.ContextID
			handled, err := forms.Handled(*record)
			if err != nil {
				return err
			}
			if err := forms.PutHandled(record, mailrules.AdvanceHandled(handled, c.said.Handled, at.Log.Name)); err != nil {
				return err
			}
		}
		if beside != nil {
			beside(record)
		}
		return changeNumbers(at.Session, record, func(numbers *mailrules.MailboxNumbers) {
			confirmed = c.confirm(numbers, at, mailbox, contextID)
		})
	})
	if err != nil {
		return at, native.SessionPlace{}, err
	}
	if confirmed != 0 && written.Wrote {
		c.settings.Copies(Confirmed, confirmed)
	}
	numbers, err := forms.Numbers(at.Session, written.Record)
	if err != nil {
		return at, native.SessionPlace{}, err
	}
	place := native.SessionPlace(numbers.Place)
	if others := numbers.OthersPlace; mailbox.Replaced && others.Seq > place.Seq {
		place = native.SessionPlace(others)
	}
	place.LogID = cmp.Or(place.LogID, at.Log.Name)
	return written, place, nil
}

func (c *receiptCall) confirm(numbers *mailrules.MailboxNumbers, at lists.State, mailbox mailrules.ReceiptMailbox, contextID string) int {
	mailbox.Place, mailbox.OthersPlace = numbers.Place, numbers.OthersPlace
	facts := mailrules.ReceiptFacts{
		MailboxID: at.Mailboxes.Name, LogID: at.Log.Name, ContextID: contextID, Mailboxes: []mailrules.ReceiptMailbox{mailbox}, GivenAgain: numbers.GivenAgain,
	}
	shown := func(late mailrules.LateCopy) mailrules.ReplayReceipt {
		return mailrules.ReplayReceipt{GivenAt: late.GivenAt, Session: at.Session, Seq: late.Position.Seq}
	}
	for _, late := range numbers.Late {
		facts.Late = append(facts.Late, shown(late))
	}
	decision := mailrules.ApplyReceipt(facts, c.said)
	numbers.GivenAgain = decision.GivenAgain
	numbers.Late = slices.DeleteFunc(slices.Clone(numbers.Late), func(late mailrules.LateCopy) bool { return !slices.Contains(decision.Late, shown(late)) })

	named := slices.ContainsFunc(c.said.Places, func(place mailrules.MailboxPlace) bool { return place.Session == at.Session })
	if !named || !mailbox.Read || c.said.ContextID != contextID {
		return 0
	}
	before, now := max(numbers.Place.Seq, numbers.OthersPlace.Seq), decision.Places[0].Position
	refused := numbers.Refused
	*numbers = mailrules.MovePlace(*numbers, now, mailbox.Replaced)
	passed := 0
	for _, seq := range chains.Index(at.Row, at.Mailboxes).Numbers {
		told := slices.ContainsFunc(refused, func(number mailrules.RefusalReservation) bool { return number.Seq == seq && number.Told })
		if seq > before && seq <= now.Seq && !told {
			passed++
		}
	}
	return passed
}

func changeNumbers(session string, record *stores.Session, change func(*mailrules.MailboxNumbers)) error {
	numbers, err := forms.Numbers(session, *record)
	if err != nil {
		return err
	}
	change(&numbers)
	return forms.PutNumbers(record, numbers)
}

func readsItsOwn(at lists.State) bool {
	return at.Newest == nil || at.Newest.Kind != kindHandover
}

func newestIn(at lists.State) uint64 {
	return chains.Index(at.Row, at.Mailboxes).Newest
}
