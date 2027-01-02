package calls

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/forms"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/listentry"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/lists"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/mailrules"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

const kindMoveEnd = "move_end"

// EndByMove ends the list of session for the tool that moves it back to the old path, over whatever the last entry is,
// and says what of its mail stays here. With CountOnly it writes no end.
//
// Over a handover the session that reads this one's mail hears first that the mail goes back, so a stop in between
// leaves an end that the same request still writes. A repeat after the end writes nothing and counts again. What cannot
// be counted now never fails the call: Left is not Known then. Nor is it where the way of the mail over a handover
// cannot be read, and WentTo is nil beside it.
//
// The session's record of its move is not asked, since the tool calls while it is open.
func (c *Calls) EndByMove(ctx context.Context, conns stores.Conns, session string, request native.MoveEndRequest) (native.MoveEndResult, error) {
	store, err := stores.New(conns, c.settings.Places, stores.Tool, new(bus.LeaderAsks))
	if err != nil {
		return native.MoveEndResult{}, err
	}
	call := &moveEndCall{Calls: c, store: store, conns: conns, session: session, request: request, began: c.settings.Clock.Now()}
	return readAnew(func() (native.MoveEndResult, error) { return call.try(ctx) })
}

type moveEndCall struct {
	*Calls
	store   *stores.Store
	conns   stores.Conns
	session string
	request native.MoveEndRequest
	began   time.Time
}

func (m *moveEndCall) try(ctx context.Context) (native.MoveEndResult, error) {
	at, err := m.settings.Keeper.Settle(ctx, m.store, m.session, lists.Ask{AllSlices: !m.request.CountOnly})
	if err != nil {
		return native.MoveEndResult{}, err
	}
	if ofAnotherLog(at) {
		return native.MoveEndResult{}, &lists.TryAgain{Why: "the session's last entry counts in another log"}
	}
	facts := mailrules.MoveEndFacts{
		Last: at.Newest, LastCameBy: valueOf(at.NewestList.CameBy), LastLeftBy: valueOf(at.NewestList.LeftBy),
		Entry: (*mailrules.LogPosition)(m.request.Entry), Move: m.request.Move, CountOnly: m.request.CountOnly,
	}
	decision := mailrules.EndByMove(facts)
	result := native.MoveEndResult{Status: decision.Status}
	switch decision.Status {
	case native.MoveEndStatusChanged:
		result.Newer = &native.LogPlace{LogID: at.Newest.LogID, LogSeq: at.Newest.Number}
		return result, nil
	case native.MoveEndStatusLaterStay:
		return result, nil
	}
	if decision.Write {
		if at, err = m.end(ctx, at); err != nil {
			return native.MoveEndResult{}, err
		}
	}
	ended := decision.Status == native.MoveEndStatusEnded
	if ended && at.Newest != nil {
		result.End = &native.LogPlace{LogID: at.Newest.LogID, LogSeq: at.Newest.Number}
	}
	within, cancel := m.settings.Clock.WithDeadline(ctx, m.began.Add(readsFor))
	defer cancel()
	over, handedOver := overHandover(at)
	wentTo, known := m.wentTo(within, over, handedOver)
	stays := m.stays(within, at, handedOver)
	if !known {
		stays.left = native.MoveEndLeft{}
	}
	result.WentTo = wentTo
	result.Left = &stays.left
	if ended {
		result.Lost = stays.lost
	}
	return result, nil
}

func (m *moveEndCall) end(ctx context.Context, at lists.State) (lists.State, error) {
	if at.NewestList.Handover != nil {
		if err := m.tellsReader(ctx, at); err != nil {
			return lists.State{}, err
		}
	}
	return m.settings.Keeper.Write(ctx, m.store, at, lists.Next{
		List: forms.MoveEnd(at.NewestList, m.request.Move), Kind: kindMoveEnd, Why: lists.Change,
	})
}

func (m *moveEndCall) tellsReader(ctx context.Context, at lists.State) error {
	_, end, err := m.settings.Keeper.Way(ctx, m.store, at)
	if err != nil || end.End == "" {
		return err
	}
	reader := end.End
	kept, err := m.namesOf(ctx, m.store, reader)
	if err != nil {
		return err
	}
	if slices.ContainsFunc(kept.Sessions, func(name mailrules.Name) bool { return name.Session == m.session && name.BackBy >= m.request.Move }) {
		return nil
	}
	look, gap := mailrules.Look{Since: m.settings.Clock.Now().UnixMilli()}, mailrules.WayGap{Session: reader, Kind: native.SessionMailGapKindWentBack}
	if err := m.noteWay(ctx, m.store, look, at, gap); err != nil {
		return err
	}
	behind, err := m.leadThrough(ctx, at)
	if err != nil {
		return err
	}
	return m.changeNames(ctx, m.store, reader, func(names mailrules.Names) (mailrules.Names, bool) {
		return mailrules.NamesWentBack(names, m.request.Move, append(behind, m.session))
	})
}

func (m *moveEndCall) leadThrough(ctx context.Context, at lists.State) ([]string, error) {
	kept, err := m.namesOf(ctx, m.store, m.session)
	if err != nil {
		return nil, err
	}
	own, names := asEnd(at), namesIn(kept)
	links := map[string]lists.Link{own.Session: lists.LinkOf(own)}
	if err := m.readLinks(ctx, m.store, own, links, names, m.putRight); err != nil {
		return nil, err
	}
	return slices.DeleteFunc(names, func(name string) bool {
		each := replaced{Session: name}
		return each.leads(own, links) != nil || !each.Here
	}), nil
}

func asEnd(at lists.State) lists.State {
	at.NewestList.Handover, at.NewestList.Ended = nil, ""
	return at
}

func overHandover(at lists.State) (over lists.State, handedOver bool) {
	if at.NewestList.Handover != nil {
		return at, true
	}
	before := at.Copy.Before
	if before == nil || at.Newest == nil || at.Newest.Kind != kindMoveEnd {
		return at, false
	}
	list, unread := listentry.DecodeList(before.List)
	entry, err := forms.Finished(before, at.Copy.LogID)
	if unread != nil || err != nil || list.Handover == nil {
		return at, false
	}
	at.Newest, at.NewestList = entry, list
	return at, true
}

func (m *moveEndCall) wentTo(ctx context.Context, over lists.State, handedOver bool) (went *native.MoveEndWentTo, known bool) {
	if handedOver {
		_, end, err := m.settings.Keeper.Way(ctx, m.store, over)
		if err != nil || !end.Known {
			return nil, false
		}
		to := over.NewestList.Handover
		return &native.MoveEndWentTo{Session: cmp.Or(end.End, to.To), Since: uint64(to.Since)}, true
	}
	numbers, err := forms.Numbers(m.session, over.Record)
	if err != nil {
		return nil, false
	}
	for _, gap := range numbers.Gaps {
		if gap.Kind == native.SessionMailGapKindWentTo && gap.Session == m.session && (went == nil || uint64(gap.Since) > went.Since) {
			went = &native.MoveEndWentTo{Session: gap.To, Since: uint64(gap.Since)}
		}
	}
	return went, true
}
