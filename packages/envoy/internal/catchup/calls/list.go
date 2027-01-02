package calls

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/forms"
	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/catchup/lists"
	"github.com/sjawhar/envoy/internal/catchup/mailrules"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/internal/catchup/topics"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// List answers one request. writePresence stores the presence of a sign-in, and is called at most once, right before
// the first write that this request makes for its list. A sign-in asks Queue first, and reads on a share of its own, so
// that sign-ins leave the reads of a change and of an end alone.
//
// A failed call whose reads met a silent store may come again after Wait's shortest time, whatever its error says. One
// that found no place may not: the wait for that place alone is long enough to look like a silence.
//
// The record of a move names the log by its own id alone, so the first list after the move takes the rest of the log's
// name from the time of the move: the earlier of its opening and its change. A restore of the sign-in service renews the
// time of a change, and a later move that was given up has an opening of its own.
func (c *Calls) List(ctx context.Context, conns stores.Conns, caller Caller, request native.SessionListRequest, writePresence func(context.Context) error) (native.SessionListResult, error) {
	share := stores.Change
	if request.Start {
		share = stores.SignIn
	}
	store, err := stores.New(conns, c.settings.Places, share, new(bus.LeaderAsks))
	if err != nil {
		return native.SessionListResult{}, err
	}
	call := &listCall{
		Calls: c, store: store, conns: conns, caller: caller, request: request, change: changeOf(request), listID: newID(),
		names: slices.DeleteFunc(slices.Clone(request.Replaces), func(name string) bool { return name == caller.Session || tooLongForAKey(name) }),
		began: c.settings.Clock.Now(), writePresence: writePresence,
	}
	if code := mailrules.CheckListRequestSize(call.change); code != "" {
		return native.SessionListResult{}, &Refused{Code: code}
	}
	ctx, end := inTimeToSayWhy(ctx)
	defer end()
	call.record = readMove(ctx, store, caller.Session)
	if call.record.tellsAlone() {
		if err := c.admit(caller.Session, call.record, request, listentry.List{}); err != nil {
			return native.SessionListResult{}, err
		}
	}
	answer := call.try
	if request.End != "" {
		answer = call.end
	}
	for {
		result, err := answer(ctx)
		if overtaken(err) {
			continue
		}
		if !request.Start {
			err = notCrowded(err)
		}
		return result, againSoon(err, store.MetSilence() && !errors.Is(err, stores.ErrNoPlace))
	}
}

// Queue comes before the List of a sign-in. It finds the group of the log's numbers in which the session's list lies, and
// returns the wait for it, or nil where the server has those numbers in memory. The wait can be long and reads nothing for
// this session alone, so the caller gives its place back meanwhile. ctx ends when the sign-in may wait no longer.
//
// A session whose copy is not found has no group to wait for. Whether it has no list is for List to settle.
func (c *Calls) Queue(ctx context.Context, conns stores.Conns, session string) (awaitGroup func(context.Context) error, err error) {
	store, err := stores.New(conns, c.settings.Places, stores.SignIn, new(bus.LeaderAsks))
	if err != nil {
		return nil, err
	}
	for {
		copied, err := store.FindListCopy(ctx, session)
		switch {
		case errors.Is(err, bus.ErrNoMessage), err == nil && (copied.Newest == nil || c.settings.Keeper.GroupIsRead(copied.Newest.Seq)):
			return nil, nil
		case err == nil:
			return func(ctx context.Context) error { return c.settings.Keeper.AwaitGroup(ctx, store, copied.Newest.Seq) }, nil
		case ctx.Err() != nil:
			return nil, &lists.TryAgain{Why: "the sign-in waited behind others", Err: err, Crowded: true}
		case !errors.Is(err, stores.ErrNoPlace):
			return nil, c.settings.Keeper.Failed(session, "the copy of the list is unread", err)
		}
	}
}

type listCall struct {
	*Calls
	store   *stores.Store
	conns   stores.Conns
	caller  Caller
	request native.SessionListRequest
	change  mailrules.ListChange
	record  moveRecord
	listID  string
	names   []string
	leftOut []string
	began   time.Time

	writePresence func(context.Context) error
	present       bool
}

func (c *listCall) settle(ctx context.Context, ask lists.Ask) (lists.State, error) {
	at, err := c.settings.Keeper.Settle(ctx, c.store, c.caller.Session, ask)
	if err != nil {
		return at, err
	}
	return at, c.admit(c.caller.Session, c.record, c.request, at.NewestList)
}

func (c *listCall) try(ctx context.Context) (native.SessionListResult, error) {
	at, err := c.settle(ctx, lists.Ask{
		Base: c.change.Base, BaseWrite: c.change.BaseWrite, Start: c.change.Start, Whole: c.change.Whole, AllSlices: true, Move: c.record.change,
	})
	if err != nil {
		return native.SessionListResult{}, err
	}
	var stated native.CanonicalScope
	if at.Newest != nil {
		if stated, err = scopeOf(at); err != nil {
			return native.SessionListResult{}, &lists.TryAgain{Why: "the rights of the last list are unread", Err: err}
		}
	}
	came := stayOf(c.record, c.request, at)
	decision, err := c.decide(ctx, at, came, topics.Rights(c.caller.Session, stated))
	if err != nil {
		return native.SessionListResult{}, err
	}
	switch decision.Status {
	case native.SessionListStatusStored:
		return c.take(ctx, at, came, decision)
	case native.SessionListStatusChanged:
		kept, _ := c.namesOf(ctx, c.store, at.Session)
		countLeftOut(&at.NewestList, kept)
		return resultOf(decision, at, told{Scope: stated}), nil
	case native.SessionListStatusNoList:
		return resultOf(decision, at, told{Scope: stated}), nil
	case native.SessionCallRefusalListTooLarge:
		return native.SessionListResult{}, &Refused{Code: decision.Status}
	}
	return native.SessionListResult{}, &lists.TryAgain{Why: "the list can take no change now"}
}

func (c *listCall) decide(ctx context.Context, at lists.State, came stay, stated mailrules.ListRights) (mailrules.ListDecision, error) {
	numbers, err := forms.Numbers(at.Session, at.Record)
	if err != nil {
		return mailrules.ListDecision{}, &lists.TryAgain{Why: "the session's record is unread", Err: err}
	}
	change := c.change
	change.Base, change.BaseWrite = at.Base, at.BaseWrite
	var verdicts []mailrules.TopicVerdict
	if named := slices.Concat(change.Add, came.old); len(named) != 0 {
		private := c.settings.Private.List(ctx, c.conns)
		verdicts = topics.Judge(at.Session, c.caller.Scope, c.settings.MayFollow, at.Log.Info.Config.Subjects, private, named)
	}
	return mailrules.ChangeList(mailrules.ListFacts{
		Current: lastEntry(at, stated), LastWrite: mailrules.LastListWrite(at.Newest), LogID: at.Log.Name, NewListID: c.listID,
		AllSlicesPlaced: true, NewSession: unknownSession(at, numbers), At: c.settings.Clock.Now().UnixMilli(), OldTopics: came.old,
		ContextID: c.caller.ContextID, WholeWanted: at.Mark, Rights: topics.Rights(at.Session, c.caller.Scope),
		FirstAfterMove: came.First, CameBy: came.move, BaseLost: at.BaseLost, Gap: at.Gap,
	}, change, verdicts), nil
}

func unknownSession(at lists.State, numbers mailrules.MailboxNumbers) bool {
	return at.Newest == nil && (!at.RowStands || at.Row.List == nil) && numbers.Place.Seq == 0 && len(numbers.Gaps) == 0
}

func (c *listCall) take(ctx context.Context, at lists.State, came stay, decision mailrules.ListDecision) (native.SessionListResult, error) {
	covers := at.Newest != nil && at.Newest.Kind == kindHandover
	if covers && !c.request.Start {
		return native.SessionListResult{}, &lists.TryAgain{Why: "another session reads the mail of this one"}
	}
	scope, err := native.EncodeTokenAnswer(c.caller.Scope)
	if err != nil {
		return native.SessionListResult{}, err
	}
	if c.request.Start && !c.present {
		if err := c.writePresence(ctx); err != nil {
			return native.SessionListResult{}, &lists.TryAgain{Why: "the presence is not stored", Err: err}
		}
		c.present = true
	}
	kept, err := c.stateNames(ctx, at)
	if err != nil && (c.request.Start || len(c.names) != 0) {
		return native.SessionListResult{}, err
	}
	behind := c.names
	if c.request.Start {
		behind = append(namesIn(kept), c.names...)
	}
	if covers {
		if at, err = c.wakes(ctx, at, behind); err != nil {
			return native.SessionListResult{}, err
		}
	}
	noted, err := c.note(ctx, at, came, decision, behind)
	if err != nil {
		return native.SessionListResult{}, err
	}
	next := *decision.List
	if came.First {
		next.From = came.From
	}
	by := forms.Author{Scope: scope, SignIn: c.request.Start}
	if !c.request.Whole {
		by.RestsOn = mailrules.HeartbeatListSequence(lastEntry(at, mailrules.ListRights{}))
	}
	list := forms.Body(before(at), next, by)
	countLeftOut(&list, kept)
	written, err := c.settings.Keeper.Write(ctx, c.store, noted, lists.Next{List: list, Kind: kindList, Why: lists.Change, Base: at.Base})
	if err != nil {
		return native.SessionListResult{}, err
	}
	endsMark := noted.Mark != nil && written.Mark == nil
	decision.Gap = mailrules.ListAnswerGap(decision.Status, at.BaseLost, endsMark, written.Gap)
	beside := told{Scope: c.caller.Scope, Saved: came.saved}
	switch {
	case c.request.Replaces != nil:
		beside.Replaced, kept = c.takeOver(ctx, c.store, asker{at: written, scope: c.caller.Scope, began: c.began}, c.request.Replaces)
	case c.request.Start:
		kept, _ = c.openNames(ctx, c.store, written, nil)
	}
	c.endLeftOut(ctx, c.store, written, at.Session, mailrules.LeftOutOf(kept, slices.Concat(c.leftOut, written.Record.Unfinished)))
	countLeftOut(&written.NewestList, kept)
	return resultOf(decision, written, beside), nil
}

func (c *listCall) stateNames(ctx context.Context, at lists.State) (mailrules.Names, error) {
	if len(c.names) == 0 {
		return c.namesOf(ctx, c.store, at.Session)
	}
	now := c.settings.Clock.Now().UnixMilli()
	var stated mailrules.NamesTaken
	err := c.changeNames(ctx, c.store, at.Session, func(held mailrules.Names) (mailrules.Names, bool) {
		stated = mailrules.TakeNames(at.Session, held, mailrules.StatedNames(held, c.names, now), at.Record.Unfinished)
		return stated.Names, stated.Write
	})
	c.leftOut = append(c.leftOut, stated.Out...)
	return stated.Names, err
}

func countLeftOut(list *listentry.List, names mailrules.Names) {
	if names.LeftOut != 0 {
		list.LeftOut, list.LeftOutSince = names.LeftOut, &names.LeftOutSince
	}
}

func before(at lists.State) *listentry.List {
	if at.Newest == nil {
		return nil
	}
	return &at.NewestList
}

func (c *listCall) note(ctx context.Context, at lists.State, came stay, decision mailrules.ListDecision, behind []string) (lists.State, error) {
	edit := func(record *stores.Session) error {
		record.ContextID = c.caller.ContextID
		if came.Gap || came.SetPlace {
			record.MoveLost = came.moveLost
		}
		if came.SetPlace {
			record.Place.Seq, record.Place.LogSeq, record.Place.LogID = came.Place.Seq, came.Place.LogSeq, ""
			if came.Place.Seq != 0 && came.Place.LogID != at.Log.Name {
				record.Place.LogID = came.Place.LogID
			}
			record.PlaceSetFor = came.move
		}
		record.FirstListOpen = came.First
		if c.request.Start && (c.request.Replaces != nil || decision.NewSession) {
			record.StatedRecordsID = at.RecordAt.StoreID
		}
		forms.PutUnfinished(record, behind)
		return nil
	}
	if gap := c.owedGap(at, came, decision); gap != nil {
		return c.settings.Keeper.NoteGap(ctx, c.store, at, *gap, edit)
	}
	if len(c.names) != 0 {
		return c.settings.Keeper.NoteAnew(ctx, c.store, at, edit)
	}
	next := at.Record
	if err := edit(&next); err != nil {
		return at, err
	}
	if reflect.DeepEqual(next, at.Record) {
		return at, nil
	}
	return c.settings.Keeper.Note(ctx, c.store, at, edit)
}

func (c *listCall) owedGap(at lists.State, came stay, decision mailrules.ListDecision) *mailrules.Gap {
	gap := mailrules.Gap{Kind: native.SessionMailGapKindLost, Session: at.Session, MailboxID: at.Mailboxes.Name, Since: decision.GapSince}
	if mailrules.GapOwed(mailrules.LossFacts{
		NoList: at.Newest == nil && at.Gap == nil, NewSession: decision.NewSession, FirstMove: came.First, MoveGap: came.Gap,
	}) {
		since, open := mailrules.LostGapStart(c.settings.Clock.Now().UnixMilli(), nil)
		if gap.Since == 0 || since < gap.Since {
			gap.Since = since
		}
		gap.OpenStart = open
	}
	if gap.Since == 0 {
		return nil
	}
	return &gap
}
