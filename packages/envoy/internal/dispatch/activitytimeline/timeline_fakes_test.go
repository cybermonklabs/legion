package activitytimeline

import (
	"context"
	"errors"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/activity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestMain opens one database for the package's Postgres tests. The session detail's own files
// hold the package's TestMain once both branches are one; until then this is the rows reader's
// private copy, and the join removes one of them.
func TestMain(m *testing.M) { os.Exit(storetest.MainEager(m)) }

// errReadLimit is the error a fake store answers when a read is too large for it, which
// IsReadLimit reports and the reader answers by splitting the read.
var errReadLimit = errors.New("the read is over the store's memory limit")

// fakeStore answers the session ties of a fixture. It refuses a page whose session count is over
// limit, as the store refuses a read over its memory limit, so that a test can hold the reader to
// splitting the page and reading each half.
type fakeStore struct {
	ties     []activity.SessionTie
	pages    []activity.SessionPage
	limit    int
	fail     error
	reads    int
	tieReads []activity.SessionPage
}

func (s *fakeStore) SessionPages(context.Context, activity.Scope, activity.Window, string) ([]activity.SessionPage, error) {
	if s.fail != nil {
		return nil, s.fail
	}
	if len(s.pages) > 0 {
		return s.pages, nil
	}
	return []activity.SessionPage{{}}, nil
}

func (s *fakeStore) SessionMidpoint(_ context.Context, _ activity.Scope, _ activity.Window, page activity.SessionPage, _ string) (string, error) {
	ids := s.idsOf(page)
	if len(ids) < 2 {
		return "", nil
	}
	return ids[len(ids)/2], nil
}

func (s *fakeStore) SessionTies(_ context.Context, scope activity.Scope, window activity.Window, page activity.SessionPage, _ string) ([]activity.SessionTie, error) {
	s.reads++
	s.tieReads = append(s.tieReads, page)
	if s.fail != nil {
		return nil, s.fail
	}
	if s.limit > 0 && len(s.idsOf(page)) > s.limit {
		return nil, errReadLimit
	}
	var out []activity.SessionTie
	for _, tie := range s.ties {
		if !inPage(tie.SessionID, page) || !slices.Contains(scope.Issues, tie.IssueKey) {
			continue
		}
		if !window.Touches(tie.StartedAt, tie.EndedAt) {
			continue
		}
		out = append(out, tie)
	}
	return out, nil
}

func (s *fakeStore) IsReadLimit(err error) bool { return errors.Is(err, errReadLimit) }

func (s *fakeStore) idsOf(page activity.SessionPage) []string {
	var ids []string
	for _, tie := range s.ties {
		if inPage(tie.SessionID, page) && !slices.Contains(ids, tie.SessionID) {
			ids = append(ids, tie.SessionID)
		}
	}
	slices.Sort(ids)
	return ids
}

func inPage(id string, page activity.SessionPage) bool {
	return (page.FirstID == "" || id >= page.FirstID) && (page.EndID == "" || id < page.EndID)
}

// fakeViews answers the store views of a fixture. It embeds Views, so a case writes only the
// reads it uses and any other read panics rather than answering a number nobody stated.
type fakeViews struct {
	Views
	hours         []SessionHour
	minutes       []SessionMinute
	compactions   []SessionCompaction
	visits        []StageVisit
	visitsErr     error
	loads         []LoadRow
	loadStarts    []LoadStartRow
	batches       []SessionBatchRow
	resets        []SessionResetRow
	invalidations []SessionInvalidationRow
	sets          []StateSetRow
	cuts          []IntervalCutRow
	epochs        []IntervalEpochRow
	fail          error
}

func (v *fakeViews) SessionHours(_ context.Context, _ activity.Scope, window activity.Window, page activity.SessionPage, _ string) ([]SessionHour, error) {
	if v.fail != nil {
		return nil, v.fail
	}
	var out []SessionHour
	for _, hour := range v.hours {
		if inPage(hour.SessionID, page) && window.Touches(hour.HourUTC, new(hour.HourUTC.Add(time.Hour))) {
			out = append(out, hour)
		}
	}
	return out, nil
}

func (v *fakeViews) ActivityMinutes(_ context.Context, _ activity.Scope, sessions []SessionKey, window activity.Window) ([]SessionMinute, error) {
	if v.fail != nil {
		return nil, v.fail
	}
	var out []SessionMinute
	for _, row := range v.minutes {
		if slices.Contains(sessions, SessionKey{HostRef: row.HostRef, SessionID: row.SessionID}) &&
			window.Touches(row.FirstEventAt, new(row.LastEventAt.Add(time.Nanosecond))) {
			out = append(out, row)
		}
	}
	return out, nil
}

func (v *fakeViews) Compactions(_ context.Context, _ activity.Scope, sessions []SessionKey, window activity.Window) ([]SessionCompaction, error) {
	if v.fail != nil {
		return nil, v.fail
	}
	var out []SessionCompaction
	for _, row := range v.compactions {
		if slices.Contains(sessions, SessionKey{HostRef: row.HostRef, SessionID: row.SessionID}) && window.Holds(row.At) {
			out = append(out, row)
		}
	}
	return out, nil
}

func (v *fakeViews) StageVisits(context.Context, activity.Scope, activity.Window) ([]StageVisit, error) {
	if v.visitsErr != nil {
		return nil, v.visitsErr
	}
	return v.visits, nil
}

func (v *fakeViews) Loads(context.Context, activity.Scope, []string) ([]LoadRow, error) {
	return v.loads, v.fail
}

func (v *fakeViews) LoadStarts(context.Context, activity.Scope, []string) ([]LoadStartRow, error) {
	return v.loadStarts, v.fail
}

func (v *fakeViews) SessionBatches(_ context.Context, _ activity.Scope, sessions []SessionKey) ([]SessionBatchRow, error) {
	var out []SessionBatchRow
	for _, row := range v.batches {
		if slices.Contains(sessions, SessionKey{HostRef: row.HostRef, SessionID: row.SessionID}) {
			out = append(out, row)
		}
	}
	return out, v.fail
}

func (v *fakeViews) SessionResets(_ context.Context, _ activity.Scope, sessions []SessionKey) ([]SessionResetRow, error) {
	var out []SessionResetRow
	for _, row := range v.resets {
		if slices.Contains(sessions, SessionKey{HostRef: row.HostRef, SessionID: row.SessionID}) {
			out = append(out, row)
		}
	}
	return out, v.fail
}

func (v *fakeViews) SessionInvalidations(_ context.Context, _ activity.Scope, sessions []SessionKey) ([]SessionInvalidationRow, error) {
	var out []SessionInvalidationRow
	for _, row := range v.invalidations {
		if slices.Contains(sessions, SessionKey{HostRef: row.HostRef, SessionID: row.SessionID}) {
			out = append(out, row)
		}
	}
	return out, v.fail
}

func (v *fakeViews) StateSets(_ context.Context, _ activity.Scope, sessions []SessionKey) ([]StateSetRow, error) {
	var out []StateSetRow
	for _, row := range v.sets {
		if slices.Contains(sessions, SessionKey{HostRef: row.HostRef, SessionID: row.SessionID}) {
			out = append(out, row)
		}
	}
	return out, v.fail
}

func (v *fakeViews) IntervalCuts(context.Context) ([]IntervalCutRow, error) { return v.cuts, v.fail }

func (v *fakeViews) IntervalEpochs(context.Context) ([]IntervalEpochRow, error) {
	return v.epochs, v.fail
}

// certify gives every named session a committed load of its records, a committed batch and a
// certified classifier result through the cut, so that a case states only what it is about.
func (v *fakeViews) certify(sessions []SessionKey, at time.Time) *fakeViews {
	hostRefs := hostRefsOf(sessions)
	for i, hostRef := range hostRefs {
		v.loads = append(v.loads, LoadRow{HostRef: hostRef, Batch: 1, LoadedAt: at, LoadBlock: int64(i + 1)})
	}
	for _, key := range sessions {
		v.batches = append(v.batches, SessionBatchRow{HostRef: key.HostRef, SessionID: key.SessionID, Batch: 1})
		v.sets = append(v.sets, StateSetRow{HostRef: key.HostRef, SessionID: key.SessionID, Outcome: "ok", Version: 1,
			Epoch: 1, CutLoads: int64(len(hostRefs)), CutInval: 1})
	}
	v.cuts = append(v.cuts, IntervalCutRow{TakenAt: at, CutLoads: int64(len(hostRefs)), CutInval: 1})
	v.epochs = append(v.epochs, IntervalEpochRow{Epoch: 1, At: at})
	return v
}

// readFor is the Read of a request over the seeded database, with the viewer's scope resolved.
func readFor(t *testing.T, database *store.Store, viewer model.Viewer, request activity.Request,
	st activity.Store, now time.Time) activity.Read {
	t.Helper()
	scope, err := activity.Resolve(t.Context(), database.Pool, viewer, request.Project, activity.Selector{Root: request.Root})
	if err != nil {
		t.Fatalf("resolve the scope: %v", err)
	}
	return activity.Read{
		Request: request, Scope: scope, DB: database.Pool, Store: st, Now: now,
		Recheck: func(ctx context.Context) (activity.Scope, error) {
			return activity.Resolve(ctx, database.Pool, viewer, request.Project, activity.Selector{Root: request.Root})
		},
	}
}
