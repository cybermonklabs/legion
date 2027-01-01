package calls

import (
	"context"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/forms"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/lists"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/mailrules"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/topics"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

// MailStands answers the mail part of a heartbeat.
func (c *Calls) MailStands(ctx context.Context, conn *nats.Conn, session string) (native.HeartbeatMail, error) {
	store, err := stores.New(conn, c.settings.Places, stores.HeartbeatMail, new(bus.LeaderAsks))
	if err != nil {
		return native.HeartbeatMail{}, err
	}
	at, err := c.takeOff(ctx, conn, store, session)
	if err != nil {
		return native.HeartbeatMail{}, notCrowded(err)
	}
	numbers, err := forms.Numbers(session, at.Record)
	if err != nil {
		return native.HeartbeatMail{}, &lists.TryAgain{Why: "the session's record is unread", Err: err}
	}
	behind, err := c.inherited(ctx, store, at)
	if err != nil {
		c.settings.Found(ReplacedUnread, session)
		return native.HeartbeatMail{}, &lists.TryAgain{Why: "a replaced session is unread", Err: err}
	}
	entry := lastEntry(at, mailrules.ListRights{})
	mail := native.HeartbeatMail{
		State: native.HeartbeatMailStateKnown, MailboxID: at.Mailboxes.Name, LogID: at.Log.Name,
		ListSeq: mailrules.HeartbeatListSequence(entry), ListWrite: mailrules.HeartbeatListWrite(entry),
		Newest: behind.newest, TakenOff: map[string][]string{},
		Gaps: len(numbers.Gaps) != 0 || behind.gaps, GivenAgain: numbers.GivenAgain != nil || behind.givenAgain,
		ReplacesWanted: at.Record.StatedRecordsID != at.RecordAt.StoreID || (entry != nil && entry.Kind == kindHandover),
	}
	mail.Newest[session] = 0
	if at.RowStands {
		mail.Newest[session] = newestCopy(at.Row, at.Mailboxes)
	}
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

// newestCopy is the number of the newest copy that the mailbox can still hold. A row that fan-out wrote before the
// mailbox was recovered can name a higher one.
func newestCopy(row native.FanoutRow, mailboxes stores.Identity) uint64 {
	if row.Copy == 0 || row.MailboxID == mailboxes.Name {
		return row.Copy
	}
	if name, through, known := mailboxes.Previous(); known && row.MailboxID == name {
		return min(row.Copy, through)
	}
	return min(row.Copy, mailboxes.Info.State.LastSeq)
}
