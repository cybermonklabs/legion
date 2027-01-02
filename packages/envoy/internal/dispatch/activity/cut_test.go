package activity

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var cutMoment = time.Date(2027, 1, 2, 3, 0, 0, 0, time.UTC)

func at(seconds int) time.Time { return cutMoment.Add(time.Duration(seconds) * time.Second) }

type cutViews struct {
	loads             []LoadRow
	starts            []LoadStartRow
	hostInvalidations []HostInvalidationRow
	batches           []SessionBatchRow
	resets            []SessionResetRow
	invalidations     []SessionInvalidationRow
	reads             []string
	scopes            []Scope
	fail              map[string]error
}

func (v *cutViews) read(name string, scope Scope) error {
	v.reads = append(v.reads, name)
	v.scopes = append(v.scopes, scope)
	return v.fail[name]
}

func (v *cutViews) Loads(_ context.Context, scope Scope, _ []string) ([]LoadRow, error) {
	return v.loads, v.read("loads", scope)
}

func (v *cutViews) LoadStarts(_ context.Context, scope Scope, _ []string) ([]LoadStartRow, error) {
	return v.starts, v.read("load_starts", scope)
}

func (v *cutViews) HostInvalidations(_ context.Context, scope Scope, _ []string) ([]HostInvalidationRow, error) {
	return v.hostInvalidations, v.read("host_invalidations", scope)
}

func (v *cutViews) SessionBatches(_ context.Context, scope Scope, _ []Pair) ([]SessionBatchRow, error) {
	return v.batches, v.read("session_batches", scope)
}

func (v *cutViews) SessionResets(_ context.Context, scope Scope, _ []Pair) ([]SessionResetRow, error) {
	return v.resets, v.read("session_resets", scope)
}

func (v *cutViews) SessionInvalidations(_ context.Context, scope Scope, _ []Pair) ([]SessionInvalidationRow, error) {
	return v.invalidations, v.read("session_invalidations", scope)
}

func (v *cutViews) SessionPages(context.Context, Scope, Window, string) ([]SessionPage, error) {
	return nil, nil
}

func (v *cutViews) SessionMidpoint(context.Context, Scope, Window, SessionPage, string) (string, error) {
	return "", nil
}

func (v *cutViews) SessionTies(context.Context, Scope, Window, SessionPage, string) ([]SessionTie, error) {
	return nil, nil
}

func (v *cutViews) IsReadLimit(error) bool { return false }

func readOf(views Store, rechecks *int) Read {
	scope := Scope{
		Project: "ACT", Issues: []string{"ACT-1"}, Visible: []string{"ACT"},
		Viewer: model.Viewer{Person: "olga@example.com", Sees: []string{"ACT"}},
	}
	return Read{
		Request: Request{Project: "ACT", By: ByIssue},
		Scope:   scope,
		Recheck: func(context.Context) (Scope, error) {
			if rechecks != nil {
				*rechecks++
			}
			return scope, nil
		},
		Store: views,
		Now:   cutMoment,
	}
}

func cutOf(t *testing.T, views *cutViews, pairs ...Pair) *Committed {
	t.Helper()
	committed, err := Cut(t.Context(), readOf(views, nil), pairs)
	if err != nil {
		t.Fatalf("the cut: %v", err)
	}
	return committed
}

// TestACutHoldsTheBatchesThatLandedBeforeIt holds the committed set to the prototype's rule: a
// batch is in the cut when its load landed strictly before the cut's moment, the newest block of
// a batch loaded twice decides, and a batch with no load at all is outside it.
func TestACutHoldsTheBatchesThatLandedBeforeIt(t *testing.T) {
	t.Parallel()
	views := &cutViews{
		loads: []LoadRow{
			{HostRef: "h1", Batch: 1, LoadedAt: at(-60), LoadBlock: 10},
			{HostRef: "h1", Batch: 2, LoadedAt: at(0), LoadBlock: 11},
			{HostRef: "h1", Batch: 3, LoadedAt: at(60), LoadBlock: 12},
			{HostRef: "h1", Batch: 4, LoadedAt: at(-30), LoadBlock: 13},
			{HostRef: "h1", Batch: 4, LoadedAt: at(30), LoadBlock: 14},
		},
		batches: []SessionBatchRow{{HostRef: "h1", Batch: 1, SessionID: "s1"}},
	}
	committed := cutOf(t, views, Pair{HostRef: "h1", SessionID: "s1"})
	for _, c := range []struct {
		batch int32
		holds bool
		why   string
	}{
		{1, true, "a load before the cut"},
		{2, false, "a load at the cut, which the half-open rule leaves out"},
		{3, false, "a load after the cut"},
		{4, false, "the newest row of the batch loads it after the cut"},
		{5, false, "a batch with no load row"},
	} {
		if got := committed.Holds("h1", c.batch); got != c.holds {
			t.Errorf("batch %d (%s): holds = %v, want %v", c.batch, c.why, got, c.holds)
		}
	}
	if loaded, ok := committed.LoadedAt("h1", 1); !ok || !loaded.Equal(at(-60)) {
		t.Errorf("the time of batch 1: got %v %v, want %v", loaded, ok, at(-60))
	}
	if host := committed.Host("h1"); host.Committed != 1 || !host.NewestLoad.Equal(at(-60)) || host.NewestLoadBlock != 10 {
		t.Errorf("the host: got %+v, want one committed load of block 10 at %v", host, at(-60))
	}
}

// TestACutStatesWhatEachSessionsRowsProve ports the prototype's row states: a session whose newest
// present row is its newest committed batch is exact, one with a row outside the cut and an older
// committed row is approximate, one whose every present row is outside the cut while a committed
// batch names it is replaced, one a committed batch names with no row at all is rowless, and one
// no committed batch names is absent.
func TestACutStatesWhatEachSessionsRowsProve(t *testing.T) {
	t.Parallel()
	views := &cutViews{
		loads: []LoadRow{
			{HostRef: "h1", Batch: 1, LoadedAt: at(-90), LoadBlock: 10},
			{HostRef: "h1", Batch: 2, LoadedAt: at(-60), LoadBlock: 11},
			{HostRef: "h1", Batch: 9, LoadedAt: at(60), LoadBlock: 19},
		},
		batches: []SessionBatchRow{
			{HostRef: "h1", Batch: 1, SessionID: "exact"},
			{HostRef: "h1", Batch: 1, SessionID: "approximate"},
			{HostRef: "h1", Batch: 2, SessionID: "approximate"},
			{HostRef: "h1", Batch: 1, SessionID: "replaced"},
			{HostRef: "h1", Batch: 1, SessionID: "rowless"},
			{HostRef: "h1", Batch: 9, SessionID: "absent"},
		},
	}
	pairs := []Pair{
		{HostRef: "h1", SessionID: "exact"}, {HostRef: "h1", SessionID: "approximate"},
		{HostRef: "h1", SessionID: "replaced"}, {HostRef: "h1", SessionID: "rowless"},
		{HostRef: "h1", SessionID: "absent"},
	}
	committed := cutOf(t, views, pairs...)
	for _, c := range []struct {
		session string
		rows    []int32
		state   RowState
	}{
		{"exact", []int32{1}, RowExact},
		{"approximate", []int32{1, 9}, RowApproximate},
		{"replaced", []int32{9}, RowReplaced},
		{"rowless", nil, RowRowless},
		{"absent", []int32{9}, RowAbsent},
	} {
		if got := committed.RowState(Pair{HostRef: "h1", SessionID: c.session}, c.rows); got != c.state {
			t.Errorf("%s: got %q, want %q", c.session, got, c.state)
		}
	}
	if got := committed.RowState(Pair{HostRef: "h1", SessionID: "approximate"}, []int32{1, 2, 9}); got != RowExact {
		t.Errorf("a row of the newest committed batch beside a later row: got %q, want %q", got, RowExact)
	}
	if got := committed.Session(Pair{HostRef: "h1", SessionID: "absent"}).Named; got != nil {
		t.Errorf("a session named only outside the cut: Named = %v, want nil", got)
	}
}

// TestACutCountsTheWritesItCannotProve holds the unproven counts of the prototype's certification
// reads: a batch that wrote the session and did not land, a reset that changes rows and did not
// land, an invalidation at or after the cut, and a load of the host that began and has not landed.
// A session with none of those is settled and carries no Unknown.
func TestACutCountsTheWritesItCannotProve(t *testing.T) {
	t.Parallel()
	usage := ResetScopeUsage
	whole := "messages"
	views := &cutViews{
		loads: []LoadRow{
			{HostRef: "h1", Batch: 1, LoadedAt: at(-90), LoadBlock: 10},
			{HostRef: "h1", Batch: 2, LoadedAt: at(-60), LoadBlock: 11},
			{HostRef: "h1", Batch: 8, LoadedAt: at(120), LoadBlock: 18},
			{HostRef: "h2", Batch: 1, LoadedAt: at(-90), LoadBlock: 20},
		},
		starts: []LoadStartRow{
			{HostRef: "h1", Batch: 1, StartedAt: at(-120)},
			{HostRef: "h2", Batch: 7, StartedAt: at(-10)},
		},
		hostInvalidations: []HostInvalidationRow{
			{HostRef: "h1", At: at(-30), InvalBlock: 5},
			{HostRef: "h1", At: at(30), InvalBlock: 6},
		},
		batches: []SessionBatchRow{
			{HostRef: "h1", Batch: 1, SessionID: "settled"},
			{HostRef: "h1", Batch: 2, SessionID: "settled"},
			{HostRef: "h1", Batch: 1, SessionID: "unproven"},
			{HostRef: "h1", Batch: 8, SessionID: "unproven"},
			{HostRef: "h1", Batch: 1, SessionID: "reset"},
			{HostRef: "h1", Batch: 1, SessionID: "invalidated"},
			{HostRef: "h2", Batch: 1, SessionID: "landing"},
			{HostRef: "h2", Batch: 7, SessionID: "landing"},
		},
		resets: []SessionResetRow{
			{HostRef: "h1", Batch: 2, SessionID: "settled", Scope: &usage},
			{HostRef: "h1", Batch: 2, SessionID: "settled", RawFileHash: 7, Scope: nil},
			{HostRef: "h1", Batch: 8, SessionID: "reset", Scope: &whole},
			{HostRef: "h1", Batch: 8, SessionID: "settled", Scope: &usage},
		},
		invalidations: []SessionInvalidationRow{
			{HostRef: "h1", SessionID: "settled", At: at(-45), InvalBlock: 3},
			{HostRef: "h1", SessionID: "invalidated", At: at(15), InvalBlock: 4},
		},
	}
	committed := cutOf(t, views,
		Pair{HostRef: "h1", SessionID: "settled"}, Pair{HostRef: "h1", SessionID: "unproven"},
		Pair{HostRef: "h1", SessionID: "reset"}, Pair{HostRef: "h1", SessionID: "invalidated"},
		Pair{HostRef: "h2", SessionID: "landing"})

	settled := committed.Session(Pair{HostRef: "h1", SessionID: "settled"})
	if !settled.Settled() || settled.Unknown() != nil {
		t.Errorf("the settled session: %+v, unknown %v", settled, settled.Unknown())
	}
	if settled.Batches != 2 || settled.Named == nil || *settled.Named != 2 || settled.ResetFloor != 11 {
		t.Errorf("the settled session: got %+v, want 2 batches, named 2 and a reset floor of 11", settled)
	}
	if settled.NewestInvalidation != 3 || settled.FutureInvalidations != 0 {
		t.Errorf("an invalidation before the cut: got %+v, want it counted in no future invalidation", settled)
	}
	for _, c := range []struct {
		session string
		hostRef string
		want    string
	}{
		{"unproven", "h1", "a batch that wrote the session did not land before the cut"},
		{"reset", "h1", "a reset of the session did not land before the cut"},
		{"invalidated", "h1", "the session was invalidated at or after the cut"},
		{"landing", "h2", "a load of one of the session's own batches is still landing at the cut"},
	} {
		cut := committed.Session(Pair{HostRef: c.hostRef, SessionID: c.session})
		if cut.Settled() {
			t.Errorf("%s: settled, want the cut to state what it cannot prove (%+v)", c.session, cut)
			continue
		}
		unknown := cut.Unknown()
		if unknown == nil || unknown.Reason != ReasonSourceBehind || unknown.Detail != c.want {
			t.Errorf("%s: got %+v, want %q", c.session, unknown, c.want)
		}
	}
	if host := committed.Host("h1"); host.FutureInvalidations != 1 || host.NewestInvalidation != 6 || !host.Behind() {
		t.Errorf("the host's own invalidations: got %+v, want one at or after the cut and the block 6", host)
	}
	if host := committed.Host("h2"); host.Landing != 1 || !host.Behind() {
		t.Errorf("a host whose load is still landing: got %+v", host)
	}
	if host := committed.Host("h3"); host.HostRef != "h3" || host.Behind() {
		t.Errorf("a host the cut read nothing of: got %+v", host)
	}
}

// TestACutReadsTheViewersAccessAgainBeforeEachFurtherRead holds the access rule of the contract:
// the cut reads the store six times, reads the viewer's access again before each further read and
// once after the last, reads each of those with the scope that check gave, and answers
// ErrOutOfReach when the viewer loses the project.
func TestACutReadsTheViewersAccessAgainBeforeEachFurtherRead(t *testing.T) {
	t.Parallel()
	views := &cutViews{batches: []SessionBatchRow{{HostRef: "h1", Batch: 1, SessionID: "s1"}}}
	rechecks := 0
	read := readOf(views, &rechecks)
	narrowed := Scope{Project: "ACT", Issues: []string{}, Visible: []string{"ACT"}}
	read.Recheck = func(context.Context) (Scope, error) {
		rechecks++
		return narrowed, nil
	}
	committed, err := Cut(t.Context(), read, []Pair{{HostRef: "h1", SessionID: "s1"}})
	if err != nil {
		t.Fatalf("the cut: %v", err)
	}
	if len(views.reads) != 6 {
		t.Errorf("the store reads: got %v, want the six views of the cut", views.reads)
	}
	if rechecks != len(views.reads)+1 {
		t.Errorf("the access checks: got %d for %d reads, want one before each read and one after the last",
			rechecks, len(views.reads))
	}
	for i, scope := range views.scopes {
		if len(scope.Issues) != len(narrowed.Issues) {
			t.Errorf("read %d (%s) bound the scope %+v, want the one its own access check gave, %+v",
				i, views.reads[i], scope, narrowed)
		}
	}
	if len(committed.Scope.Issues) != 0 {
		t.Errorf("the cut keeps the scope of its last check: got %+v", committed.Scope)
	}

	for _, checks := range []int{1, 3} {
		stopped := &cutViews{batches: []SessionBatchRow{{HostRef: "h1", Batch: 1, SessionID: "s1"}}}
		lost := readOf(stopped, nil)
		left := checks
		lost.Recheck = func(context.Context) (Scope, error) {
			left--
			if left <= 0 {
				return Scope{}, ErrOutOfReach
			}
			return lost.Scope, nil
		}
		if _, err := Cut(t.Context(), lost, []Pair{{HostRef: "h1", SessionID: "s1"}}); !errors.Is(err, ErrOutOfReach) {
			t.Errorf("a viewer who loses the project at check %d: got %v, want ErrOutOfReach", checks, err)
		}
		if len(stopped.reads) != checks-1 {
			t.Errorf("a viewer who loses the project at check %d: the cut read %v after it, want nothing",
				checks, stopped.reads[checks-1:])
		}
	}
}

// TestACutWithoutAStoreOrARecheckIsRefused holds the two refusals of the contract: a deployment
// with no telemetry reader answers ErrNotConfigured, so its reader states the figure as unknown
// and never as 0, and a read with no Recheck is refused rather than made with the access of an
// earlier moment.
func TestACutWithoutAStoreOrARecheckIsRefused(t *testing.T) {
	t.Parallel()
	read := readOf(nil, nil)
	read.Store = nil
	if _, err := Cut(t.Context(), read, []Pair{{HostRef: "h1", SessionID: "s1"}}); !errors.Is(err, ErrNotConfigured) {
		t.Errorf("no telemetry reader: got %v, want ErrNotConfigured", err)
	}
	noRecheck := readOf(&cutViews{}, nil)
	noRecheck.Recheck = nil
	if _, err := Cut(t.Context(), noRecheck, []Pair{{HostRef: "h1", SessionID: "s1"}}); !errors.Is(err, ErrNoRecheck) {
		t.Errorf("no recheck: got %v, want ErrNoRecheck", err)
	}
}

// TestACutOfNoPairsReadsNothingAndProvesNothing holds the empty case: the cut makes no store read
// for an empty pair list, and every session it is then asked about is absent, which a reader
// states as unknown and never as a proved zero.
func TestACutOfNoPairsReadsNothingAndProvesNothing(t *testing.T) {
	t.Parallel()
	views := &cutViews{loads: []LoadRow{{HostRef: "h1", Batch: 1, LoadedAt: at(-60), LoadBlock: 10}}}
	rechecks := 0
	committed, err := Cut(t.Context(), readOf(views, &rechecks), nil)
	if err != nil {
		t.Fatalf("the cut: %v", err)
	}
	if len(views.reads) != 0 || rechecks != 0 {
		t.Errorf("an empty pair list: reads %v and %d access checks, want none of either", views.reads, rechecks)
	}
	if committed.Holds("h1", 1) {
		t.Errorf("a cut that read nothing holds a batch")
	}
	pair := Pair{HostRef: "h1", SessionID: "s1"}
	if got := committed.RowState(pair, []int32{1}); got != RowAbsent {
		t.Errorf("a session of a cut that read nothing: got %q, want %q", got, RowAbsent)
	}
	cut := committed.Session(pair)
	if cut.Settled() || cut.Named != nil {
		t.Errorf("a session the cut read nothing of is settled: %+v", cut)
	}
	unknown := cut.Unknown()
	if unknown == nil || unknown.Detail != "no batch that landed before the cut names the session" {
		t.Errorf("a session the cut read nothing of: got %+v, want the reason it proves nothing", unknown)
	}
}

// TestACutAsksForEachPairOnceInKeyOrder holds the read's shape: the pairs the cut binds are the
// distinct ones in host and session order, and its hosts are theirs, each once.
func TestACutAsksForEachPairOnceInKeyOrder(t *testing.T) {
	t.Parallel()
	views := &cutViews{}
	committed := cutOf(t, views,
		Pair{HostRef: "h2", SessionID: "b"}, Pair{HostRef: "h1", SessionID: "b"},
		Pair{HostRef: "h1", SessionID: "a"}, Pair{HostRef: "h2", SessionID: "b"})
	want := []Pair{{HostRef: "h1", SessionID: "a"}, {HostRef: "h1", SessionID: "b"}, {HostRef: "h2", SessionID: "b"}}
	if len(committed.Pairs) != len(want) {
		t.Fatalf("the pairs: got %v, want %v", committed.Pairs, want)
	}
	for i, pair := range want {
		if committed.Pairs[i] != pair {
			t.Errorf("pair %d: got %v, want %v", i, committed.Pairs[i], pair)
		}
	}
	if len(committed.HostRefs) != 2 || committed.HostRefs[0] != "h1" || committed.HostRefs[1] != "h2" {
		t.Errorf("the hosts: got %v, want h1 and h2 once each", committed.HostRefs)
	}
}

// TestACutAnswersTheStoresOwnFailure holds a refused view read to the contract: the cut answers
// the store's error, so its reader states the figures as unknown with the store's reason and
// never as 0.
func TestACutAnswersTheStoresOwnFailure(t *testing.T) {
	t.Parallel()
	refused := errors.New("the store refused the read")
	for _, view := range []string{"loads", "load_starts", "host_invalidations", "session_batches",
		"session_resets", "session_invalidations"} {
		views := &cutViews{fail: map[string]error{view: refused}}
		_, err := Cut(t.Context(), readOf(views, nil), []Pair{{HostRef: "h1", SessionID: "s1"}})
		if !errors.Is(err, refused) {
			t.Errorf("a refused read of %s: got %v, want the store's error", view, err)
		}
	}
}

// TestACutTakesTheRowOfTheGreatestBlockWhateverTheOrder holds the rule for a batch the store
// loaded more than once: the row of the greatest block stands, whether it comes first or last and
// whether its time is earlier or later than the other's.
func TestACutTakesTheRowOfTheGreatestBlockWhateverTheOrder(t *testing.T) {
	t.Parallel()
	views := &cutViews{
		loads: []LoadRow{
			{HostRef: "h1", Batch: 1, LoadedAt: at(60), LoadBlock: 21},
			{HostRef: "h1", Batch: 1, LoadedAt: at(-60), LoadBlock: 20},
			{HostRef: "h1", Batch: 2, LoadedAt: at(-60), LoadBlock: 31},
			{HostRef: "h1", Batch: 2, LoadedAt: at(60), LoadBlock: 30},
		},
		batches: []SessionBatchRow{
			{HostRef: "h1", Batch: 1, SessionID: "s1"},
			{HostRef: "h1", Batch: 2, SessionID: "s1"},
		},
	}
	committed := cutOf(t, views, Pair{HostRef: "h1", SessionID: "s1"})
	if committed.Holds("h1", 1) {
		t.Errorf("the greater block of batch 1 loads it after the cut, so the cut must not hold it")
	}
	if !committed.Holds("h1", 2) {
		t.Errorf("the greater block of batch 2 loads it before the cut, so the cut must hold it")
	}
}

// TestACutAnswersHowFarAProofsBlockIsCovered holds the frontier of the prototype's kept work: the
// newest committed load at or below the block a kept proof was taken at, which a reader of kept
// figures uses instead of reading the load rows itself.
func TestACutAnswersHowFarAProofsBlockIsCovered(t *testing.T) {
	t.Parallel()
	views := &cutViews{
		loads: []LoadRow{
			{HostRef: "h1", Batch: 1, LoadedAt: at(-180), LoadBlock: 10},
			{HostRef: "h1", Batch: 2, LoadedAt: at(-120), LoadBlock: 12},
			{HostRef: "h1", Batch: 3, LoadedAt: at(-60), LoadBlock: 14},
			{HostRef: "h1", Batch: 4, LoadedAt: at(60), LoadBlock: 16},
			{HostRef: "h2", Batch: 1, LoadedAt: at(-30), LoadBlock: 11},
		},
		batches: []SessionBatchRow{{HostRef: "h1", Batch: 1, SessionID: "s1"}},
	}
	committed := cutOf(t, views, Pair{HostRef: "h1", SessionID: "s1"}, Pair{HostRef: "h2", SessionID: "s2"})
	for _, c := range []struct {
		hostRef string
		block   int64
		want    time.Time
	}{
		{"h1", 14, at(-60)},
		{"h1", 13, at(-120)},
		{"h1", 20, at(-60)},
		{"h1", 9, time.Time{}},
		{"h3", 20, time.Time{}},
	} {
		if got := committed.Frontier(c.hostRef, c.block); !got.Equal(c.want) {
			t.Errorf("the frontier of %s at block %d: got %v, want %v", c.hostRef, c.block, got, c.want)
		}
	}
}

// TestACutMarksLandingOnlyWhatIsLanding holds the three rules a review found no test could fail
// for: a session of a host that has a load still landing is not itself landing while its own
// batches landed, a load that began at or after the cut is no landing load, and a reset counts
// once for each batch it stands in, however many of its rows the view answers.
func TestACutMarksLandingOnlyWhatIsLanding(t *testing.T) {
	t.Parallel()
	whole := "messages"
	views := &cutViews{
		loads: []LoadRow{{HostRef: "h1", Batch: 1, LoadedAt: at(-90), LoadBlock: 10}},
		starts: []LoadStartRow{
			{HostRef: "h1", Batch: 5, StartedAt: at(-10)},
			{HostRef: "h1", Batch: 6, StartedAt: at(30)},
		},
		batches: []SessionBatchRow{
			{HostRef: "h1", Batch: 1, SessionID: "landed"},
			{HostRef: "h1", Batch: 1, SessionID: "later"},
			{HostRef: "h1", Batch: 6, SessionID: "later"},
			{HostRef: "h1", Batch: 1, SessionID: "reset"},
			{HostRef: "h1", Batch: 9, SessionID: "reset"},
		},
		resets: []SessionResetRow{
			{HostRef: "h1", Batch: 9, SessionID: "reset", RawFileHash: 1, Scope: &whole},
			{HostRef: "h1", Batch: 9, SessionID: "reset", RawFileHash: 2, Scope: &whole},
		},
	}
	committed := cutOf(t, views, Pair{HostRef: "h1", SessionID: "landed"},
		Pair{HostRef: "h1", SessionID: "later"}, Pair{HostRef: "h1", SessionID: "reset"})
	if landed := committed.Session(Pair{HostRef: "h1", SessionID: "landed"}); landed.Landing || !landed.Settled() {
		t.Errorf("a session of a landing host whose own batches landed: got %+v, want it settled", landed)
	}
	if host := committed.Host("h1"); host.Landing != 1 {
		t.Errorf("the host: got %d landing loads, want the one that began before the cut", host.Landing)
	}
	if later := committed.Session(Pair{HostRef: "h1", SessionID: "later"}); later.Landing {
		t.Errorf("a batch whose load began at or after the cut is landing: %+v", later)
	}
	if reset := committed.Session(Pair{HostRef: "h1", SessionID: "reset"}); reset.UnprovenResets != 1 {
		t.Errorf("two reset rows of one batch: got %d unproven resets, want 1 (%+v)", reset.UnprovenResets, reset)
	}
}

// TestACutAnswersWhatAKeptResultStillStandsOn holds the two reads of kept work to the prototype:
// the frontier takes every load row that landed before the cut, not the newest of each batch
// alone, and a kept result stands only when a load at or below its block landed before the cut
// and none at or below it lands at or after the cut.
func TestACutAnswersWhatAKeptResultStillStandsOn(t *testing.T) {
	t.Parallel()
	views := &cutViews{
		loads: []LoadRow{
			{HostRef: "h1", Batch: 1, LoadedAt: at(-180), LoadBlock: 10},
			{HostRef: "h1", Batch: 1, LoadedAt: at(-60), LoadBlock: 14},
			{HostRef: "h1", Batch: 2, LoadedAt: at(-120), LoadBlock: 11},
			{HostRef: "h1", Batch: 2, LoadedAt: at(60), LoadBlock: 15},
		},
		batches: []SessionBatchRow{
			{HostRef: "h1", Batch: 1, SessionID: "kept"},
			{HostRef: "h1", Batch: 2, SessionID: "later"},
		},
	}
	kept := Pair{HostRef: "h1", SessionID: "kept"}
	later := Pair{HostRef: "h1", SessionID: "later"}
	committed := cutOf(t, views, kept, later)
	for _, c := range []struct {
		block int64
		want  time.Time
	}{
		{12, at(-120)},
		{10, at(-180)},
		{15, at(-60)},
		{9, time.Time{}},
	} {
		if got := committed.Frontier("h1", c.block); !got.Equal(c.want) {
			t.Errorf("the frontier at block %d: got %v, want %v", c.block, got, c.want)
		}
	}
	if !committed.Recoverable(kept, 14) {
		t.Errorf("a result kept at a block every load of which landed before the cut does not stand")
	}
	if committed.Recoverable(later, 15) {
		t.Errorf("a result kept at a block one load of which lands at or after the cut still stands")
	}
	if committed.Recoverable(later, 11) != true {
		t.Errorf("a result kept below the load that lands after the cut does not stand")
	}
	if committed.Recoverable(Pair{HostRef: "h1", SessionID: "none"}, 20) {
		t.Errorf("a result of a session the cut read nothing of stands")
	}
}
