package store

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// idleIssueToken is the one claim of the running root the idle-release tests below release.
const idleIssueToken = claim.Token("legion-legion-legion-208-implementer")

// idleReleaseStore is a store over a running root (openRunningTree) whose one claim is idle.
func idleReleaseStore(t *testing.T) *Store {
	t.Helper()
	st := migratedStore(t)
	openRunningTree(t, st)
	putIdleClaim(t, st, supervise.StateIdle)
	return st
}

func putIdleClaim(t *testing.T, st *Store, state supervise.ClaimState) {
	t.Helper()
	if err := st.PutClaim(context.Background(), supervise.Claim{Token: idleIssueToken, Project: "legion", Tree: rootIssue, Issue: rootIssue,
		Role: claim.RoleImplementer, TreeEpoch: 1, Generation: 1, State: state}); err != nil {
		t.Fatal(err)
	}
}

// releaseRows is the unowned release's launcher check and teardown.
func releaseRows(view pods.IdleView) IdleReleaseMark {
	return IdleReleaseMark{Generation: view.Generation, Rows: []IdleReleaseRow{
		{Kind: "issue_bundle", Lane: "lifecycle", Payload: []byte(`{"tree":"LEGION-208","generation":1,"treeGeneration":1,"launcher":true}`)},
		{Kind: "issue_release", Lane: "lifecycle", Payload: []byte(`{"tree":"LEGION-208","generation":1,"treeGeneration":1}`), Boundary: true},
	}}
}

// holdTheFactLock takes the project barrier exclusive in a transaction of st's own and answers
// the function that commits it.
func holdTheFactLock(t *testing.T, st *Store) func() {
	t.Helper()
	ctx := context.Background()
	tx, err := st.pool.BeginTx(pg.InClass(ctx, pg.ClassFacts), pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := takeExclusiveForTest(ctx, tx); err != nil {
		t.Fatal(err)
	}
	var once sync.Once
	release := func() { once.Do(func() { _ = tx.Commit(ctx) }) }
	t.Cleanup(release)
	return release
}

// releaseWrites is the outbox rows and the release marks of the root.
func releaseWrites(t *testing.T, st *Store) (rows, marks int) {
	t.Helper()
	if err := st.pool.QueryRow(context.Background(), `select (select count(*) from outbox where issue = $1),
		(select count(*) from issue_releases where issue = $1)`, rootIssue).Scan(&rows, &marks); err != nil {
		t.Fatal(err)
	}
	return rows, marks
}

// A release whose decision writes no rows reads its view and ends while another transaction holds
// the fact lock: it never waits for the project barrier, decide runs once, and nothing is
// written.
func TestAReleaseThatWritesNothingNeverWaitsForTheFactLock(t *testing.T) {
	t.Parallel()
	st := idleReleaseStore(t)
	release := holdTheFactLock(t, st)
	defer release()
	decided := 0
	done := make(chan error, 1)
	go func() {
		marked, err := st.ReleaseIdleIssue(context.Background(), "legion", rootIssue, func(pods.IdleView) (IdleReleaseMark, error) {
			decided++
			return IdleReleaseMark{}, nil
		}, nil)
		if err == nil && marked {
			err = errors.New("a decision of no rows was marked")
		}
		done <- err
	}()
	if err := testwait.Receive(t, "the release of no rows while the fact lock is held", done); err != nil {
		t.Fatal(err)
	}
	if decided != 1 {
		t.Errorf("decide ran %d times, want once", decided)
	}
	if rows, marks := releaseWrites(t, st); rows != 0 || marks != 0 {
		t.Errorf("a release of no rows wrote %d outbox rows and %d marks, want none", rows, marks)
	}
}

// begins records each transaction a pool's connections begin: a BEGIN sent alone
// (pgx.QueryTracer), as a read-only transaction's is, and one a batch sends (pgx.BatchTracer), as
// a write's opening batch sends its own.
type begins struct {
	mu   sync.Mutex
	sent []string
}

func (b *begins) record(sql string) {
	if text := strings.ToLower(strings.TrimSpace(sql)); strings.HasPrefix(text, "begin") {
		b.mu.Lock()
		b.sent = append(b.sent, text)
		b.mu.Unlock()
	}
}

func (b *begins) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	b.record(data.SQL)
	return ctx
}

func (*begins) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (b *begins) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	for _, query := range data.Batch.QueuedQueries {
		b.record(query.SQL)
	}
	return ctx
}

func (*begins) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (*begins) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func (b *begins) take() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	sent := b.sent
	b.sent = nil
	return sent
}

// Where the decision writes no rows, the release sends one read-only, repeatable-read begin and no
// other: for each shape the tick's rules hand it with no rows to write — a release that keeps the
// pod, a left pod's close that keeps it, and rows a pause or a release already marked holds back —
// it opens no write transaction.
func TestAReleaseThatWritesNothingOpensOnlyItsReadOnlySnapshot(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, c := range []struct {
		name   string
		before func(t *testing.T, st *Store)
		decide IdleReleaseDecide
	}{
		{name: "a release that keeps the pod", decide: func(pods.IdleView) (IdleReleaseMark, error) { return IdleReleaseMark{}, nil }},
		{name: "a left pod's close that keeps it", decide: func(pods.IdleView) (IdleReleaseMark, error) { return IdleReleaseMark{Close: true}, nil }},
		{name: "rows a pause holds back", decide: func(view pods.IdleView) (IdleReleaseMark, error) { return releaseRows(view), nil },
			before: func(t *testing.T, st *Store) {
				if _, err := st.pool.Exec(ctx, `insert into project_pauses (project, began_at, by_kind, reason) values ('LEGION', now(), 'operator', 'held')`); err != nil {
					t.Fatal(err)
				}
			}},
		{name: "rows a release already marked holds back", decide: func(view pods.IdleView) (IdleReleaseMark, error) { return releaseRows(view), nil },
			before: func(t *testing.T, st *Store) { markRelease(t, st, 1, 2, 3, 0) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			st := idleReleaseStore(t)
			if c.before != nil {
				c.before(t, st)
			}
			sent := &begins{}
			traced, err := OpenGated(ctx, st.pool.Config().ConnString(), pg.Gate{}, sent)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(traced.Close)
			marked, err := traced.ReleaseIdleIssue(ctx, "legion", rootIssue, c.decide, nil)
			if err != nil || marked {
				t.Fatalf("ReleaseIdleIssue = %t, %v; want nothing marked", marked, err)
			}
			if got := sent.take(); !slices.Equal(got, []string{"begin isolation level repeatable read read only"}) {
				t.Errorf("the release sent the begins %q, want its one read-only repeatable-read snapshot", got)
			}
		})
	}
}

// A release asked for inside an open transaction is refused before it reads anything: it opens its
// own transactions, so a tick that wrapped it in a write transaction fails at once.
func TestAReleaseRefusesACallerThatHoldsATransaction(t *testing.T) {
	t.Parallel()
	st := idleReleaseStore(t)
	decided := false
	err := Transact(context.Background(), st.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := st.ReleaseIdleIssue(ctx, "legion", rootIssue, func(pods.IdleView) (IdleReleaseMark, error) {
			decided = true
			return IdleReleaseMark{}, nil
		}, nil)
		return err
	})
	if !errors.Is(err, errReleaseInOpenTransaction) || decided {
		t.Fatalf("a release inside a transaction = %v (decided %t), want the refusal before any read", err, decided)
	}
}

// snapshotInterleave commits a role stop just after the first view query has established its
// snapshot, through a separate connection.
type snapshotInterleave struct {
	begins
	connConfig *pgx.ConnConfig
	once       sync.Once
	err        error
	fired      bool
}

type snapshotQueryKey struct{}

func (s *snapshotInterleave) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	ctx = s.begins.TraceQueryStart(ctx, conn, data)
	if strings.Contains(data.SQL, "with claims as materialized") {
		return context.WithValue(ctx, snapshotQueryKey{}, true)
	}
	return ctx
}

func (s *snapshotInterleave) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if ctx.Value(snapshotQueryKey{}) == nil {
		return
	}
	s.once.Do(func() {
		s.fired = true
		other, err := pgx.ConnectConfig(context.Background(), s.connConfig.Copy())
		if err != nil {
			s.err = err
			return
		}
		defer other.Close(context.Background())
		_, s.err = other.Exec(context.Background(), `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ('supervise', $1, '{"op":"end_session", "role": "implementer"}', 0, now(), '')`, rootIssue)
	})
}

// The view reads one read-only, repeatable-read snapshot, so a role stop committed after its first
// query does not appear in the view. A read-committed transaction would see the intervening write.
func TestTheFirstViewOfAReleaseIsOneReadOnlySnapshot(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := idleReleaseStore(t)
	trace := &snapshotInterleave{connConfig: st.pool.Config().ConnConfig.Copy()}
	traced, err := OpenGated(ctx, st.pool.Config().ConnString(), pg.Gate{}, trace)
	if err != nil {
		t.Fatal(err)
	}
	traced.Pool().UseProject(st.Pool().Project())
	t.Cleanup(traced.Close)
	var seen pods.IdleView
	if _, err := traced.ReleaseIdleIssue(ctx, "legion", rootIssue, func(view pods.IdleView) (IdleReleaseMark, error) {
		seen = view
		return IdleReleaseMark{}, nil
	}, nil); err != nil {
		t.Fatal(err)
	}
	if !trace.fired || trace.err != nil {
		t.Fatalf("intervening write fired %t, error %v", trace.fired, trace.err)
	}
	if got := trace.take(); !slices.Equal(got, []string{"begin isolation level repeatable read read only"}) {
		t.Errorf("the view began with %q, want a read-only repeatable-read transaction", got)
	}
	if seen.RoleStopQueued {
		t.Error("the view carries a role stop committed after its snapshot began, want the snapshot's view")
	}
}

// Where the first decision writes rows, the release takes the fact lock, reads the view again under
// it and writes what the second decision answers: each change committed while it waits for the lock
// decides the rows, and none are written where the second decision writes none.
func TestAReleaseReadsTheViewAgainUnderTheFactLock(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, c := range []struct {
		name   string
		change func(t *testing.T, st *Store)
		close  bool
		// secondDropsBundle is whether the decision under the lock answers the release without
		// its issue_bundle row, which the first decision's rows hold.
		secondDropsBundle bool
		wantRows          int
		wantMarked        bool
		wantMarks         int
	}{
		// A raw write: the store's own claim write takes the fact lock this test holds.
		{name: "a new turn", change: func(t *testing.T, st *Store) {
			if _, err := st.pool.Exec(ctx, "update claims set state = 'working' where token = $1", string(idleIssueToken)); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "a pause", change: func(t *testing.T, st *Store) {
			if _, err := st.pool.Exec(ctx, `insert into project_pauses (project, began_at, by_kind, reason) values ('LEGION', now(), 'operator', 'held')`); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "a release already marked", change: func(t *testing.T, st *Store) { markRelease(t, st, 900, 901, 902, 0) }, wantMarks: 1},
		{name: "a new boundary row", change: func(*testing.T, *Store) {}, secondDropsBundle: true, wantRows: 1, wantMarked: true, wantMarks: 1},
		{name: "a left pod's close", change: func(*testing.T, *Store) {}, close: true, wantRows: 1, wantMarked: true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			st := idleReleaseStore(t)
			release := holdTheFactLock(t, st)
			calls := 0
			decide := func(view pods.IdleView) (IdleReleaseMark, error) {
				calls++
				for _, held := range view.Claims {
					if held.State == supervise.StateWorking {
						return IdleReleaseMark{}, nil
					}
				}
				if c.close {
					return IdleReleaseMark{Close: true, Rows: []IdleReleaseRow{
						{Kind: "issue_suspend", Lane: "lifecycle", Payload: []byte(`{"tree":"LEGION-208","generation":1,"treeGeneration":1}`)},
					}}, nil
				}
				mark := releaseRows(view)
				if calls > 1 && c.secondDropsBundle {
					mark.Rows = mark.Rows[1:]
				}
				return mark, nil
			}
			done := make(chan error, 1)
			var marked bool
			go func() {
				var err error
				marked, err = st.ReleaseIdleIssue(ctx, "legion", rootIssue, decide, nil)
				done <- err
			}()
			testwait.Eventually(t, "the release to wait for the fact lock", func() bool { return waitingOnTheSerializer(t, st) })
			c.change(t, st)
			release()
			if err := testwait.Receive(t, "the release after the fact lock", done); err != nil {
				t.Fatal(err)
			}
			rows, marks := releaseWrites(t, st)
			if marked != c.wantMarked || rows != c.wantRows {
				t.Errorf("after %s: marked %t with %d outbox rows, want %t with %d", c.name, marked, rows, c.wantMarked, c.wantRows)
			}
			if marks != c.wantMarks {
				t.Errorf("after %s: %d release marks, want %d", c.name, marks, c.wantMarks)
			}
			if calls != 2 {
				t.Errorf("decide ran %d times, want twice: once on the snapshot and once under the lock", calls)
			}
		})
	}
}
