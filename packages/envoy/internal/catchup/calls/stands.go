package calls

import (
	"context"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/chains"
	"github.com/sjawhar/envoy/internal/catchup/forms"
	"github.com/sjawhar/envoy/internal/catchup/lists"
	"github.com/sjawhar/envoy/internal/catchup/mailrules"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/internal/catchup/topics"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// MailStands answers the mail part of a heartbeat. It notes which names it has found finished, and takes out those that
// an earlier look had found so too. One that leads to the session leaves only once the session's names say so, or where
// they are full of newer ones; where that is not written it stays. The answer is right without these writes, and the next
// heartbeat repeats them.
func (c *Calls) MailStands(ctx context.Context, conn *nats.Conn, session string) (native.HeartbeatMail, error) {
	store, err := stores.New(conn, c.settings.Places, stores.HeartbeatMail, new(bus.LeaderAsks))
	if err != nil {
		return native.HeartbeatMail{}, err
	}
	var at lists.State
	unread := false
	behind, err := readAnew(func() (got inheritance, err error) {
		unread = false
		if at, err = c.takeOff(ctx, conn, store, session); err != nil {
			return got, err
		}
		got, err = c.inherited(ctx, store, at)
		unread = err != nil
		return got, err
	})
	if unread {
		c.settings.Found(ReplacedUnread, session)
		return native.HeartbeatMail{}, &lists.TryAgain{Why: "a replaced session is unread", Err: err}
	}
	if err != nil {
		return native.HeartbeatMail{}, err
	}
	numbers, err := forms.Numbers(session, at.Record)
	if err != nil {
		return native.HeartbeatMail{}, &lists.TryAgain{Why: "the session's record is unread", Err: err}
	}
	if next := at.Record; forms.LeaveUnfinished(&next, behind.leaves, c.settings.Clock.Now().UnixMilli()) {
		_, _ = c.settings.Keeper.Note(ctx, store, at, func(record *stores.Session) error {
			record.Unfinished, record.Leaving = next.Unfinished, next.Leaving
			return nil
		})
	}
	entry := lastEntry(at, mailrules.ListRights{})
	mail := native.HeartbeatMail{
		State: native.HeartbeatMailStateKnown, MailboxID: at.Mailboxes.Name, LogID: at.Log.Name,
		ListSeq: mailrules.HeartbeatListSequence(entry), ListWrite: mailrules.HeartbeatListWrite(entry),
		Newest: behind.newest, TakenOff: map[string][]string{},
		Gaps: len(numbers.Gaps) != 0 || behind.gaps, GivenAgain: givesSomeAgain(numbers) || behind.givenAgain,
		ReplacesWanted: at.Record.StatedRecordsID != at.RecordAt.StoreID || (entry != nil && entry.Kind == kindHandover),
	}
	mail.Newest[session] = chains.Index(at.Row, at.Mailboxes).Newest
	if mail.ListSeq != nil {
		row, id := forms.Row(at.Row)
		mail.ListRead = at.RowStands && row.LogID == at.Log.Name && row.LogSeq == at.Newest.Number && id == at.Newest.WriteID
		mail.TakenOff = at.NewestList.TakenOff
	}
	return mail, nil
}

func (c *Calls) takeOff(ctx context.Context, conn *nats.Conn, store *stores.Store, session string) (lists.State, error) {
	for {
		at, err := c.settings.Keeper.Settle(ctx, store, session, lists.Ask{})
		if err != nil || at.Newest == nil || at.Newest.Kind != kindList || len(at.NewestList.Topics) == 0 {
			return at, err
		}
		list := at.NewestList
		scope, err := scopeOf(at)
		if err != nil {
			return at, nil
		}
		verdicts := topics.Judge(session, scope, c.settings.MayFollow, c.settings.Private.List(ctx, conn, store), list.Topics)
		next := *lastEntry(at, topics.Rights(session, scope))
		standing := len(next.Topics)
		next.TopicList = mailrules.TakeOff(next.TopicList, verdicts)
		if len(next.Topics) == standing {
			return at, nil
		}
		restsOn := mailrules.HeartbeatListSequence(&next)
		next.WriteID, next.FirstWrite = "", ""
		at, err = c.settings.Keeper.Write(ctx, store, at, lists.Next{
			List: forms.Body(&list, next, forms.Author{Scope: list.Scope, RestsOn: restsOn}), Kind: kindList, Why: lists.Closed,
		})
		if !overtaken(err) {
			return at, err
		}
	}
}
