package activitytimeline

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/activity"
)

var errFakeReadLimit = errors.New("fake store: the read passed its memory limit")

type fakeStore struct {
	activity.CutViews
	ties      []activity.SessionTie
	limit     int
	refuse    error
	tieReads  []activity.SessionPage
	midpoints int
}

func (s *fakeStore) SessionPages(context.Context, activity.Scope, activity.Window, string) ([]activity.SessionPage, error) {
	return nil, errors.New("fake store: the session reader pages no sessions")
}

func (s *fakeStore) idsOf(window activity.Window, page activity.SessionPage, hostRef string) []string {
	var ids []string
	for _, tie := range s.ties {
		if tie.Host == hostRef && tie.SessionID >= page.FirstID && (page.EndID == "" || tie.SessionID < page.EndID) &&
			window.Touches(tie.StartedAt, tie.EndedAt) {
			ids = append(ids, tie.SessionID)
		}
	}
	slices.Sort(ids)
	return slices.Compact(ids)
}

func (s *fakeStore) SessionMidpoint(_ context.Context, _ activity.Scope, window activity.Window, page activity.SessionPage, hostRef string) (string, error) {
	s.midpoints++
	ids := s.idsOf(window, page, hostRef)
	if len(ids) < 2 {
		return page.FirstID, nil
	}
	return ids[len(ids)/2], nil
}

func (s *fakeStore) SessionTies(_ context.Context, _ activity.Scope, window activity.Window, page activity.SessionPage, hostRef string) ([]activity.SessionTie, error) {
	s.tieReads = append(s.tieReads, page)
	if s.refuse != nil {
		return nil, s.refuse
	}
	if s.limit > 0 && len(s.idsOf(window, page, hostRef)) > s.limit {
		return nil, errFakeReadLimit
	}
	var ties []activity.SessionTie
	for _, tie := range s.ties {
		if tie.Host == hostRef && tie.SessionID >= page.FirstID && (page.EndID == "" || tie.SessionID < page.EndID) &&
			window.Touches(tie.StartedAt, tie.EndedAt) {
			ties = append(ties, tie)
		}
	}
	return ties, nil
}

func (s *fakeStore) IsReadLimit(err error) bool { return errors.Is(err, errFakeReadLimit) }

type viewCall struct {
	view  string
	scope activity.Scope
	keys  []SessionKey
}

type fakeViews struct {
	Views
	sessions    []SessionRow
	compactions []SessionCompaction
	calls       []ToolCallRow
	sets        []StateSetRow
	entries     []TranscriptEntry
	facts       []MessageFactRow
	visits      []StageVisit
	loads       []LoadRow
	batches     []SessionBatchRow
	resets      []SessionResetRow
	invals      []SessionInvalidationRow
	cuts        []IntervalCutRow
	epochs      []IntervalEpochRow
	frontier    time.Time
	fail        map[string]error
	before      func(view string)
	log         []viewCall
}

func (v *fakeViews) enter(view string, scope activity.Scope, keys []SessionKey) error {
	v.log = append(v.log, viewCall{view: view, scope: scope, keys: slices.Clone(keys)})
	if v.before != nil {
		v.before(view)
	}
	return v.fail[view]
}

func asked(keys []SessionKey, host, id string) bool {
	return slices.Contains(keys, SessionKey{HostRef: host, SessionID: id})
}

func (v *fakeViews) Sessions(_ context.Context, scope activity.Scope, keys []SessionKey, children bool) ([]SessionRow, error) {
	if err := v.enter("sessions", scope, keys); err != nil {
		return nil, err
	}
	var rows []SessionRow
	for _, row := range v.sessions {
		parent := row.ParentSession != nil && asked(keys, row.HostRef, *row.ParentSession)
		if asked(keys, row.HostRef, row.SessionID) || (children && parent) {
			rows = append(rows, row)
		}
	}
	return rows, nil
}

func (v *fakeViews) Compactions(_ context.Context, scope activity.Scope, keys []SessionKey, window activity.Window) ([]SessionCompaction, error) {
	if err := v.enter("compactions", scope, keys); err != nil {
		return nil, err
	}
	var rows []SessionCompaction
	for _, row := range v.compactions {
		if asked(keys, row.HostRef, row.SessionID) && window.Holds(row.At) {
			rows = append(rows, row)
		}
	}
	return rows, nil
}

func (v *fakeViews) ToolCalls(_ context.Context, scope activity.Scope, keys []SessionKey, _ activity.Window) ([]ToolCallRow, error) {
	if err := v.enter("tool_calls", scope, keys); err != nil {
		return nil, err
	}
	var rows []ToolCallRow
	for _, row := range v.calls {
		if asked(keys, row.HostRef, row.SessionID) {
			rows = append(rows, row)
		}
	}
	return rows, nil
}

func (v *fakeViews) StateSets(_ context.Context, scope activity.Scope, keys []SessionKey) ([]StateSetRow, error) {
	if err := v.enter("state_sets", scope, keys); err != nil {
		return nil, err
	}
	var rows []StateSetRow
	for _, row := range v.sets {
		if asked(keys, row.HostRef, row.SessionID) {
			rows = append(rows, row)
		}
	}
	return rows, nil
}

func (v *fakeViews) TranscriptEntries(_ context.Context, scope activity.Scope, keys []SessionKey, window activity.Window, after TranscriptCursor, limit int) ([]TranscriptEntry, error) {
	if err := v.enter("transcript", scope, keys); err != nil {
		return nil, err
	}
	var rows []TranscriptEntry
	for _, row := range v.entries {
		if !asked(keys, row.HostRef, row.SessionID) || !window.Holds(row.At) {
			continue
		}
		if cmp.Or(row.At.Compare(after.At), cmp.Compare(row.EntryID, after.EntryID)) <= 0 {
			continue
		}
		rows = append(rows, row)
	}
	slices.SortFunc(rows, func(a, b TranscriptEntry) int {
		return cmp.Or(a.At.Compare(b.At), cmp.Compare(a.EntryID, b.EntryID))
	})
	if len(rows) > limit {
		rows = rows[:limit]
	}
	return rows, nil
}

func (v *fakeViews) reads(view string) int {
	n := 0
	for _, call := range v.log {
		if call.view == view {
			n++
		}
	}
	return n
}

func (v *fakeViews) frontierAt() time.Time {
	if v.frontier.IsZero() {
		return t0.Add(9 * time.Minute)
	}
	return v.frontier
}

func (v *fakeViews) batchKeys() map[hostBatch]bool {
	seen := map[hostBatch]bool{}
	for _, row := range v.sessions {
		seen[hostBatch{row.HostRef, row.Batch}] = true
	}
	for _, row := range v.compactions {
		seen[hostBatch{row.HostRef, row.Batch}] = true
	}
	for _, row := range v.calls {
		seen[hostBatch{row.HostRef, row.Batch}] = true
	}
	for _, row := range v.entries {
		seen[hostBatch{row.HostRef, row.Batch}] = true
	}
	for _, row := range v.facts {
		seen[hostBatch{row.HostRef, row.Batch}] = true
	}
	return seen
}

func (v *fakeViews) Loads(_ context.Context, scope activity.Scope, hostRefs []string) ([]LoadRow, error) {
	if err := v.enter("loads", scope, nil); err != nil {
		return nil, err
	}
	if v.loads != nil {
		return v.loads, nil
	}
	var rows []LoadRow
	for key := range v.batchKeys() {
		if slices.Contains(hostRefs, key.hostRef) {
			rows = append(rows, LoadRow{HostRef: key.hostRef, Batch: key.batch, LoadedAt: v.frontierAt(), LoadBlock: 0})
		}
	}
	return rows, nil
}

func (v *fakeViews) SessionBatches(_ context.Context, scope activity.Scope, keys []SessionKey) ([]SessionBatchRow, error) {
	if err := v.enter("batches", scope, keys); err != nil {
		return nil, err
	}
	if v.batches != nil {
		return v.batches, nil
	}
	var rows []SessionBatchRow
	for _, row := range v.sessions {
		if asked(keys, row.HostRef, row.SessionID) {
			rows = append(rows, SessionBatchRow{HostRef: row.HostRef, SessionID: row.SessionID, Batch: row.Batch})
		}
	}
	return rows, nil
}

func (v *fakeViews) SessionResets(_ context.Context, scope activity.Scope, keys []SessionKey) ([]SessionResetRow, error) {
	if err := v.enter("resets", scope, keys); err != nil {
		return nil, err
	}
	var rows []SessionResetRow
	for _, row := range v.resets {
		if asked(keys, row.HostRef, row.SessionID) {
			rows = append(rows, row)
		}
	}
	return rows, nil
}

func (v *fakeViews) SessionInvalidations(_ context.Context, scope activity.Scope, keys []SessionKey) ([]SessionInvalidationRow, error) {
	if err := v.enter("invalidations", scope, keys); err != nil {
		return nil, err
	}
	var rows []SessionInvalidationRow
	for _, row := range v.invals {
		if asked(keys, row.HostRef, row.SessionID) {
			rows = append(rows, row)
		}
	}
	return rows, nil
}

func (v *fakeViews) IntervalCuts(_ context.Context) ([]IntervalCutRow, error) {
	if err := v.enter("interval_cuts", activity.Scope{}, nil); err != nil {
		return nil, err
	}
	if v.cuts != nil {
		return v.cuts, nil
	}
	return []IntervalCutRow{{TakenAt: t0, CutLoads: 1 << 40, CutInval: 1 << 40}}, nil
}

func (v *fakeViews) IntervalEpochs(_ context.Context) ([]IntervalEpochRow, error) {
	if err := v.enter("interval_epochs", activity.Scope{}, nil); err != nil {
		return nil, err
	}
	if v.epochs != nil {
		return v.epochs, nil
	}
	return []IntervalEpochRow{{Epoch: 0, At: t0}}, nil
}

func (v *fakeViews) MessageFacts(_ context.Context, scope activity.Scope, keys []SessionKey, _ time.Time) ([]MessageFactRow, error) {
	if err := v.enter("message_facts", scope, keys); err != nil {
		return nil, err
	}
	var rows []MessageFactRow
	for _, row := range v.facts {
		if asked(keys, row.HostRef, row.SessionID) {
			rows = append(rows, row)
		}
	}
	return rows, nil
}

func (v *fakeViews) StageVisits(_ context.Context, scope activity.Scope, window activity.Window) ([]StageVisit, error) {
	if err := v.enter("stage_visits", scope, nil); err != nil {
		return nil, err
	}
	return v.visits, nil
}
