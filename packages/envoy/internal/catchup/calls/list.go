package calls

import (
	"context"
	"errors"
	"reflect"
	"slices"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/catchup/forms"
	"github.com/sjawhar/envoy/internal/catchup/listentry"
	"github.com/sjawhar/envoy/internal/catchup/lists"
	"github.com/sjawhar/envoy/internal/catchup/mailrules"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/internal/catchup/topics"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// List answers one request. writePresence stores the presence of a sign-in, and is called at most once, right before
// the first write that this request makes for its list.
func (c *Calls) List(ctx context.Context, conn *nats.Conn, caller Caller, request native.SessionListRequest, writePresence func(context.Context) error) (native.SessionListResult, error) {
	store, err := stores.New(conn, c.settings.Places, stores.List)
	if err != nil {
		return native.SessionListResult{}, err
	}
	call := &listCall{Calls: c, store: store, conn: conn, caller: caller, request: request, change: changeOf(request), listID: newID(), writePresence: writePresence}
	if code := mailrules.CheckListRequestSize(call.change); code != "" {
		return native.SessionListResult{}, &Refused{Code: code}
	}
	call.record = c.moves(ctx, store, caller.Session)
	if call.record.tellsAlone() {
		if err := c.admit(caller.Session, call.record, request, listentry.List{}); err != nil {
			return native.SessionListResult{}, err
		}
	}
	if request.Start {
		if err := c.queue(ctx, store, caller.Session); err != nil {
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
		return result, err
	}
}

// queue waits until it is this sign-in's turn: for a place, and until both ends of the group of its last list are read.
func (c *Calls) queue(ctx context.Context, store *stores.Store, session string) error {
	waiting, cancel := c.settings.Clock.WithTimeout(ctx, lists.SignInWait)
	defer cancel()
	for {
		_, copied, err := store.ReadListCopy(waiting, session)
		switch {
		case err == nil && copied.Newest == nil:
			return nil
		case err == nil:
			return c.settings.Keeper.AwaitGroup(waiting, store, copied.Newest.Seq)
		case waiting.Err() != nil:
			return &lists.TryAgain{Why: "the sign-in waited behind others", Err: err, Crowded: true}
		case !errors.Is(err, stores.ErrNoPlace):
			return &lists.TryAgain{Why: "the copy of the list is unread", Err: err}
		}
	}
}

type listCall struct {
	*Calls
	store   *stores.Store
	conn    *nats.Conn
	caller  Caller
	request native.SessionListRequest
	change  mailrules.ListChange
	record  moveRecord
	listID  string

	writePresence func(context.Context) error
	present       bool
}

// settle reads the session anew, and refuses one whose move forbids the call.
func (c *listCall) settle(ctx context.Context, ask lists.Ask) (lists.State, error) {
	at, err := c.settings.Keeper.Settle(ctx, c.store, c.caller.Session, ask)
	if err != nil {
		return at, err
	}
	return at, c.admit(c.caller.Session, c.record, c.request, at.NewestList)
}

// try answers by what stands now. It returns lists.ErrChanged where another writer was first.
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
	case native.SessionListStatusChanged, native.SessionListStatusNoList:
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
		private := c.settings.Private.List(ctx, c.conn, c.store)
		verdicts = topics.Judge(at.Session, c.caller.Scope, c.settings.MayFollow, private, named)
	}
	return mailrules.ChangeList(mailrules.ListFacts{
		Current: lastEntry(at, stated), LastWrite: mailrules.LastListWrite(at.Newest), LogID: at.Log.Name, NewListID: c.listID,
		AllSlicesPlaced: true, NewSession: unknownSession(at, numbers), At: c.settings.Clock.Now().UnixMilli(), OldTopics: came.old,
		ContextID: c.caller.ContextID, WholeWanted: at.Mark, Rights: topics.Rights(at.Session, c.caller.Scope),
		FirstAfterMove: came.First, CameBy: came.move, BaseLost: at.BaseLost, Gap: at.Gap,
	}, change, verdicts), nil
}

// unknownSession goes by an open gap too: a store that was lost since the program began has left one.
func unknownSession(at lists.State, numbers mailrules.MailboxNumbers) bool {
	return at.Newest == nil && (!at.RowStands || at.Row.List == nil) && numbers.Place.Seq == 0 && len(numbers.Gaps) == 0
}

// take stores what the decision says: the presence, the record, and then the list.
func (c *listCall) take(ctx context.Context, at lists.State, came stay, decision mailrules.ListDecision) (native.SessionListResult, error) {
	if at.Newest != nil && at.Newest.Kind == kindHandover {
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
	noted, err := c.note(ctx, at, came, decision)
	if err != nil {
		return native.SessionListResult{}, err
	}
	next := *decision.List
	if came.First {
		next.From = came.From
	}
	by := forms.Author{Scope: scope, Owner: c.caller.Scope.Owner, SignIn: c.request.Start}
	if !c.request.Whole {
		by.RestsOn = mailrules.HeartbeatListSequence(lastEntry(at, mailrules.ListRights{}))
	}
	written, err := c.settings.Keeper.Write(ctx, c.store, noted, lists.Next{
		List: forms.Body(before(at), next, by), Kind: kindList, Why: lists.Change, Base: at.Base,
	})
	if err != nil {
		return native.SessionListResult{}, err
	}
	endsMark := noted.Mark != nil && written.Mark == nil
	decision.Gap = mailrules.ListAnswerGap(decision.Status, at.BaseLost, endsMark, written.Gap)
	return resultOf(decision, written, told{Scope: c.caller.Scope, Replaces: c.request.Replaces, Saved: came.saved}), nil
}

func before(at lists.State) *listentry.List {
	if at.Newest == nil {
		return nil
	}
	return &at.NewestList
}

// note writes in one write what has to stand in the record before the list does.
func (c *listCall) note(ctx context.Context, at lists.State, came stay, decision mailrules.ListDecision) (lists.State, error) {
	edit := func(record *stores.Session) error {
		record.ContextID = c.caller.ContextID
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
		for _, name := range c.request.Replaces {
			if !slices.Contains(record.Unfinished, name) {
				record.Unfinished = append(record.Unfinished, name)
			}
		}
		return nil
	}
	if gap := c.owedGap(at, came, decision); gap != nil {
		return c.settings.Keeper.NoteGap(ctx, c.store, at, *gap, edit)
	}
	next := at.Record
	next.Unfinished = slices.Clone(at.Record.Unfinished)
	if err := edit(&next); err != nil {
		return at, err
	}
	if reflect.DeepEqual(next, at.Record) {
		return at, nil
	}
	return c.settings.Keeper.Note(ctx, c.store, at, edit)
}

// owedGap is the gap that this list has to bring besides those that the reading has noted.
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
