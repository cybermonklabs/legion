package calls

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/forms"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/lists"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/mailrules"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
)

// GiveAgainRequest asks for handled mail of Session once more. Mailbox names the replaced session whose mailbox it is,
// and is empty for the own one. Since is a time of the log in milliseconds.
type GiveAgainRequest struct {
	RequestID string
	Session   string
	Mailbox   string
	Since     int64
}

type lastGiven struct {
	RequestID string `json:"request_id"`
	Result    Given  `json:"result"`
}

// GiveAgain marks the handled copies of a mailbox to go out once more, and reads none of them. The answer stands in the
// same write as the mark, so a repeat of the request gets it and begins nothing. The mailbox of a replaced session is
// opened again after that, also by a repeat.
func (c *Calls) GiveAgain(ctx context.Context, conns stores.Conns, request GiveAgainRequest) (Given, error) {
	store, err := stores.New(conns, c.settings.Places, stores.Tool, new(bus.LeaderAsks))
	if err != nil {
		return Given{}, err
	}
	return readAnew(func() (Given, error) { return c.giveAgain(ctx, store, request) })
}

func (c *Calls) giveAgain(ctx context.Context, store *stores.Store, request GiveAgainRequest) (Given, error) {
	own, err := c.settings.Keeper.Settle(ctx, store, request.Session, lists.Ask{})
	if err != nil {
		return Given{}, err
	}
	facts, err := c.whoseMail(ctx, store, own)
	if err != nil {
		return Given{}, err
	}
	at, refused := own, mailrules.RefuseGiveAgain(facts)
	if other := request.Mailbox; other != "" && other != request.Session && refused.Status == "" {
		read, err := c.readReplaced(ctx, store, own, other)
		if err != nil {
			return Given{}, err
		}
		if read.turning {
			return Given{}, &lists.TryAgain{Why: "a list on the way of the replaced session is being written"}
		}
		facts.ReplacedMailbox, facts.NotReplaced, at = true, !read.Here, read.At.State
		refused = mailrules.RefuseGiveAgain(facts)
	}
	if refused.Status != "" {
		return Given{Status: refused.Status, By: refused.By}, nil
	}
	last, err := lastGivenIn(at.Record)
	if err != nil {
		return Given{}, c.failed(at.Session, "the last request to give again is not readable", err)
	}
	if last.RequestID != request.RequestID {
		if last.Result, err = c.marks(ctx, store, at, facts, request); err != nil || last.Result.GivenAt == 0 {
			return last.Result, err
		}
	}
	if facts.ReplacedMailbox {
		if _, err := c.settings.Keeper.Reopen(ctx, store, own, []string{at.Session}); err != nil {
			return Given{}, err
		}
	}
	return last.Result, nil
}

func (c *Calls) whoseMail(ctx context.Context, store *stores.Store, own lists.State) (facts mailrules.GiveAgainFacts, err error) {
	move, err := knownMove(ctx, store, own.Session)
	if err != nil {
		return facts, err
	}
	known, err := c.knownHere(ctx, store, own, move)
	if err != nil {
		return facts, err
	}
	facts = mailrules.GiveAgainFacts{Known: true, NotKnownHere: !known, OldPath: endedByMove(move, own.NewestList) || move.leadsAway()}
	if !readsItsOwn(own) {
		facts.ReplacedBy, err = c.chainEnd(ctx, store, own)
	}
	return facts, err
}

func (c *Calls) chainEnd(ctx context.Context, store *stores.Store, at lists.State) (string, error) {
	_, end, err := c.settings.Keeper.Way(ctx, store, at)
	switch {
	case err != nil:
		return "", err
	case !end.Known:
		return "", &lists.TryAgain{Why: "the way of a replaced session is not known"}
	}
	return end.End, nil
}

func tracesOf(at lists.State, move moveRecord) mailrules.SessionTraces {
	return mailrules.SessionTraces{
		Entry: at.Newest != nil, Copy: at.CopyAt.Value.Data != nil, Record: at.RecordAt.Value.Data != nil, Row: at.RowStands, Moved: move.state != moveMissing,
	}
}

func (c *Calls) knownHere(ctx context.Context, store *stores.Store, at lists.State, move moveRecord) (bool, error) {
	traces := tracesOf(at, move)
	if mailrules.KnownHere(traces) {
		return true, nil
	}
	behind, _, err := store.ReadFanoutBehind(ctx, at.Session)
	if err != nil {
		return false, c.failed(at.Session, "fan-out's mark was not read", err)
	}
	facts, last := c.settings.Seen(ctx, at.Session)
	traces.Behind, traces.Heard = behind.Value.Data != nil, !last.IsZero()
	if known := mailrules.KnownHere(traces); known || !facts.Unread {
		return known, nil
	}
	return false, &lists.TryAgain{Why: "the session's presence was not read"}
}

func (c *Calls) marks(ctx context.Context, store *stores.Store, at lists.State, facts mailrules.GiveAgainFacts, request GiveAgainRequest) (given Given, err error) {
	if at.RecordAt.Value.Data == nil {
		return Given{Status: mailrules.SelectGiveAgain(facts, mailrules.GiveAgainRequest{}).Status}, nil
	}
	facts.Now, facts.Session, facts.MailboxID = c.settings.Clock.Now().UnixMilli(), at.Session, at.Mailboxes.Name
	_, err = c.settings.Keeper.Cut(ctx, store, at, func(record *stores.Session) error {
		numbers, err := forms.Numbers(at.Session, *record)
		last, unread := lastGivenIn(*record)
		if err := errors.Join(err, unread); err != nil {
			return err
		}
		facts.Open, facts.Place, facts.LastGivenAt = numbers.GivenAgain, numbers.Place.Seq, last.Result.GivenAt
		if facts.ReplacedMailbox {
			facts.Place, facts.OwnPlace = numbers.OthersPlace.Seq, numbers.Place.Seq
		}
		for _, late := range numbers.Late {
			facts.LastGivenAt = max(facts.LastGivenAt, late.GivenAt)
		}
		ruled := mailrules.SelectGiveAgain(facts, mailrules.GiveAgainRequest{Since: request.Since})
		given.Status = ruled.Status
		if ruled.Stretch == nil {
			return nil
		}
		given.GivenAt, given.From, given.To, given.EndsOpen = ruled.Stretch.GivenAt, ruled.Stretch.Next, ruled.Stretch.To, &ruled.EndsOpen
		numbers.GivenAgain = ruled.Stretch
		if err := forms.PutNumbers(record, numbers); err != nil {
			return err
		}
		record.LastGivenAgain, err = json.Marshal(lastGiven{RequestID: request.RequestID, Result: given})
		return err
	})
	return given, err
}

func lastGivenIn(record stores.Session) (last lastGiven, err error) {
	if record.LastGivenAgain != nil {
		err = json.Unmarshal(record.LastGivenAgain, &last)
	}
	return last, err
}
