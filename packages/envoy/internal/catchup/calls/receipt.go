package calls

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/chains"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/forms"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/lists"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/mailrules"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

const readingsAtMost = 3

const placeCheckWithin = 2 * time.Second

// ErrPlaceTooHigh is why a receipt or a refusal above the newest number of fan-out's row has to come again. An honest one
// can come a moment before that row.
var ErrPlaceTooHigh = errors.New("calls: fan-out's row does not name that number yet")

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
// the places that stand then. It first ends the gaps that it names, each where it stands and by a write that needs no
// list. So a full record gets room also where the rest of the receipt has to come again.
//
// The rest goes by the last finished list, so it waits for none. A replaced session's mailbox whose place it does not
// name keeps the places that stand.
func (c *Calls) Receipt(ctx context.Context, conns stores.Conns, caller Caller, request native.SessionReceiptRequest) (native.SessionPlaces, error) {
	store, err := stores.New(conns, c.settings.Places, stores.Receipt, new(bus.LeaderAsks))
	if err != nil {
		return native.SessionPlaces{}, err
	}
	call := &receiptCall{Calls: c, store: store, session: caller.Session, said: saidBy(caller, request)}
	if len(call.said.Gaps) != 0 {
		if _, err := readAnew(func() (struct{}, error) { return struct{}{}, call.endGaps(ctx) }); err != nil {
			return native.SessionPlaces{}, err
		}
	}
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

func (c *receiptCall) endGaps(ctx context.Context) error {
	mailboxes, err := c.store.ReadMailboxIdentity(ctx)
	if err != nil {
		return c.settings.Keeper.Failed(c.session, "the mailboxes' identity was not read", err)
	}
	if err := c.checkMailbox(mailboxes); err != nil {
		return err
	}
	own, err := c.settings.Keeper.EndGaps(ctx, c.store, c.session, c.said.Gaps)
	if err != nil {
		return err
	}
	failed, _ := gather(ctx, own.Unfinished, func(ctx context.Context, name string) (failed, _ error) {
		_, failed = c.settings.Keeper.EndGaps(ctx, c.store, name, c.said.Gaps)
		return failed, nil
	})
	return errors.Join(failed...)
}

func (c *receiptCall) checkMailbox(mailboxes stores.Identity) error {
	if c.said.MailboxID != mailboxes.Name {
		return &Refused{Code: native.SessionCallRefusalOtherMailbox, MailboxID: mailboxes.Name}
	}
	return nil
}

func (c *receiptCall) try(ctx context.Context) (native.SessionPlaces, error) {
	own, err := c.settings.Keeper.Finished(ctx, c.store, c.session, nil)
	if err != nil {
		return native.SessionPlaces{}, err
	}
	if err := c.checkMailbox(own.Mailboxes); err != nil {
		return native.SessionPlaces{}, err
	}
	behind, err := gather(ctx, own.Record.Unfinished, func(ctx context.Context, name string) (replaced, error) {
		return c.readReplaced(ctx, c.store, own.State, name)
	})
	if err != nil {
		return native.SessionPlaces{}, err
	}
	c.checkPlaces(ctx, own.State, behind)
	facts := mailrules.ReceiptFacts{MailboxID: own.Mailboxes.Name, ContextID: own.Record.ContextID}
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
	now := c.settings.Clock.Now().UnixMilli()
	look, err := looked(behind, now)
	if err != nil {
		return native.SessionPlaces{}, err
	}
	leaves := c.mayLeave(ctx, c.store, c.session, behind, look)
	at, place, err := c.write(ctx, own.State, facts.Mailboxes[0], own.Record.ContextID, func(record *stores.Session) {
		forms.LeaveUnfinished(record, says(own.Newest, behind, leaves), now)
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
		place := numbers.PlaceFor(i != 0).Seq
		if err != nil || numbers.MailboxID != own.Mailboxes.Name || place <= newestIn(each) || place < own.Mailboxes.Info.State.FirstSeq {
			continue
		}
		if _, found := c.settings.Walker.One(ctx, page, each.Session, place); found == chains.Foreign || found == chains.Absent || found == chains.Nowhere {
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
	place := native.SessionPlace(numbers.PlaceFor(mailbox.Replaced))
	place.LogID = cmp.Or(place.LogID, at.Log.Name)
	return written, place, nil
}

func (c *receiptCall) confirm(numbers *mailrules.MailboxNumbers, at lists.State, mailbox mailrules.ReceiptMailbox, contextID string) int {
	mailbox.Place, mailbox.OthersPlace = numbers.Place, numbers.OthersPlace
	facts := mailrules.ReceiptFacts{
		MailboxID: at.Mailboxes.Name, ContextID: contextID, Mailboxes: []mailrules.ReceiptMailbox{mailbox}, GivenAgain: numbers.GivenAgain,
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
	before, now := numbers.PlaceFor(true).Seq, decision.Places[0].Position
	refused, by := numbers.Refused, ""
	if mailbox.Replaced {
		by = c.session
	}
	*numbers = mailrules.MovePlace(*numbers, now, by)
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
