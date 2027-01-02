package calls

import (
	"context"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/chains"
	"github.com/sjawhar/envoy/internal/catchup/forms"
	"github.com/sjawhar/envoy/internal/catchup/lists"
	"github.com/sjawhar/envoy/internal/catchup/mailrules"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/internal/catchup/topics"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// MailStands answers the mail part of a heartbeat, and gives FollowUp what it has read of the replaced sessions: nil
// where no name can go. Its answer is right without FollowUp, and the next heartbeat reads the same again.
func (c *Calls) MailStands(ctx context.Context, conns stores.Conns, session string) (native.HeartbeatMail, *Followed, error) {
	store, err := stores.New(conns, c.settings.Places, stores.HeartbeatMail, new(bus.LeaderAsks))
	if err != nil {
		return native.HeartbeatMail{}, nil, err
	}
	var at lists.State
	unread := false
	behind, err := readAnew(func() (got inheritance, err error) {
		unread = false
		if at, _, err = c.takeOff(ctx, conns, store, session); err != nil {
			return got, err
		}
		got, err = c.inherited(ctx, store, at)
		unread = err != nil
		return got, err
	})
	if unread {
		c.settings.Found(ReplacedUnread, session)
		return native.HeartbeatMail{}, nil, &lists.TryAgain{Why: "a replaced session is unread", Err: err}
	}
	if err != nil {
		return native.HeartbeatMail{}, nil, err
	}
	numbers, err := forms.Numbers(session, at.Record)
	if err != nil {
		return native.HeartbeatMail{}, nil, &lists.TryAgain{Why: "the session's record is unread", Err: err}
	}
	var read *Followed
	if len(behind.read) != 0 && !mailrules.KeepsNames(at.Newest) {
		read = &Followed{at: at, read: behind.read, finished: behind.look}
	}
	now := c.settings.Clock.Now().UnixMilli()
	behind.givenAgain = behind.givenAgain || inTurn(session, now) && canBringMore(numbers, false, now)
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
	return mail, read, nil
}

// TakeOff takes each topic that the session may not follow now off its list, as MailStands does. Pages, fan-out and the
// session's live subject go by the list, and the session decides what its heartbeat asks for, so a right that was taken
// back must not wait for a heartbeat with a mail part. took says that the log took an entry for it. Where a store failed
// after that, took is false.
func (c *Calls) TakeOff(ctx context.Context, conns stores.Conns, session string) (took bool, err error) {
	store, err := stores.New(conns, c.settings.Places, stores.HeartbeatMail, new(bus.LeaderAsks))
	if err != nil {
		return false, err
	}
	return readAnew(func() (took bool, err error) {
		_, took, err = c.takeOff(ctx, conns, store, session)
		return took, err
	})
}

func (c *Calls) takeOff(ctx context.Context, conns stores.Conns, store *stores.Store, session string) (at lists.State, took bool, err error) {
	for {
		at, err := c.settings.Keeper.Settle(ctx, store, session, lists.Ask{})
		if err != nil || at.Newest == nil || at.Newest.Kind != kindList || len(at.NewestList.Topics) == 0 {
			return at, false, err
		}
		list := at.NewestList
		scope, err := scopeOf(at)
		if err != nil {
			return at, false, nil
		}
		verdicts := topics.Judge(session, scope, c.mayFollow(session), at.Log.Info.Config.Subjects, c.settings.Private.List(ctx, conns), list.Topics)
		next := *lastEntry(at, topics.Rights(session, scope))
		standing := len(next.Topics)
		next.TopicList = mailrules.TakeOff(next.TopicList, verdicts)
		if len(next.Topics) == standing {
			return at, false, nil
		}
		restsOn := mailrules.HeartbeatListSequence(&next)
		next.WriteID, next.FirstWrite = "", ""
		at, err = c.settings.Keeper.Write(ctx, store, at, lists.Next{
			List: forms.Body(&list, next, forms.Author{Scope: list.Scope, RestsOn: restsOn}), Kind: kindList, Why: lists.Closed,
		})
		if !overtaken(err) {
			return at, err == nil, err
		}
	}
}
