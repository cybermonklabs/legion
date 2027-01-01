package store

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/pods"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

const idleIssueToken = claim.Token("legion-legion-legion-208-implementer")

func idleReleaseStore(t *testing.T) *Store {
	t.Helper()
	st := migratedStore(t)
	openRunningTree(t, st)
	putIdleClaim(t, st, supervise.StateIdle)
	return st
}

func putIdleClaim(t *testing.T, st *Store, state supervise.ClaimState) {
	t.Helper()
	if _, err := st.PutClaim(context.Background(), supervise.Claim{Token: idleIssueToken, Project: "legion", Tree: rootIssue, Issue: rootIssue,
		Role: claim.RoleImplementer, Generation: 1, State: state}); err != nil {
		t.Fatal(err)
	}
}

func releaseRows() IdleReleaseMark {
	return IdleReleaseMark{Rows: []IdleReleaseRow{
		{Kind: "supervise", Payload: []byte(`{"op":"end_session","tree":"LEGION-208","role":"implementer","generation":1}`)},
		{Kind: "issue_suspend", Payload: []byte(`{"tree":"LEGION-208","generation":1,"treeGeneration":1}`)},
	}}
}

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

func releaseWrites(t *testing.T, st *Store) (rows int) {
	t.Helper()
	if err := st.pool.QueryRow(context.Background(), `select count(*) from outbox where issue = $1`, rootIssue).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	return rows
}

func TestAReleaseThatWritesNothingNeverWaitsForTheFactLock(t *testing.T) {
	t.Parallel()
	st := idleReleaseStore(t)
	release := holdTheFactLock(t, st)
	defer release()
	decided := 0
	done := make(chan error, 1)
	go func() {
		marked, err := st.ReleaseIdleIssue(context.Background(), "legion", rootIssue, time.Now(), func(pods.IdleView) (IdleReleaseMark, error) {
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
	if rows := releaseWrites(t, st); rows != 0 {
		t.Errorf("a release of no rows wrote %d outbox rows, want none", rows)
	}
}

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

func TestAReleaseThatWritesNothingOpensOnlyItsReadOnlySnapshot(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, c := range []struct {
		name   string
		before func(t *testing.T, st *Store)
		decide IdleReleaseDecide
	}{
		{name: "a left pod's close that keeps it", decide: func(pods.IdleView) (IdleReleaseMark, error) { return IdleReleaseMark{}, nil }},
		{name: "rows a pause holds back", decide: func(pods.IdleView) (IdleReleaseMark, error) { return releaseRows(), nil },
			before: func(t *testing.T, st *Store) {
				if _, err := st.pool.Exec(ctx, `insert into project_pauses (project, began_at, by_kind, reason) values ('LEGION', now(), 'operator', 'held')`); err != nil {
					t.Fatal(err)
				}
			}},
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
			marked, err := traced.ReleaseIdleIssue(ctx, "legion", rootIssue, time.Now(), c.decide, nil)
			if err != nil || marked {
				t.Fatalf("ReleaseIdleIssue = %t, %v; want nothing marked", marked, err)
			}
			if got := sent.take(); !slices.Equal(got, []string{"begin isolation level repeatable read read only"}) {
				t.Errorf("the release sent the begins %q, want its one read-only repeatable-read snapshot", got)
			}
		})
	}
}

func TestAReleaseRefusesACallerThatHoldsATransaction(t *testing.T) {
	t.Parallel()
	st := idleReleaseStore(t)
	decided := false
	err := Transact(context.Background(), st.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := st.ReleaseIdleIssue(ctx, "legion", rootIssue, time.Now(), func(pods.IdleView) (IdleReleaseMark, error) {
			decided = true
			return IdleReleaseMark{}, nil
		}, nil)
		return err
	})
	if !errors.Is(err, errReleaseInOpenTransaction) || decided {
		t.Fatalf("a release inside a transaction = %v (decided %t), want the refusal before any read", err, decided)
	}
}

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

func TestTheFirstViewOfAReleaseIsOneReadOnlySnapshot(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := idleReleaseStore(t)
	trace := &snapshotInterleave{connConfig: st.pool.Config().ConnConfig.Copy()}
	traced, err := OpenGated(ctx, st.pool.Config().ConnString(), pg.Gate{}, trace)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(traced.Close)
	var seen pods.IdleView
	if _, err := traced.ReleaseIdleIssue(ctx, "legion", rootIssue, time.Now(), func(view pods.IdleView) (IdleReleaseMark, error) {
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

func TestAReleaseReadsTheViewAgainUnderTheFactLock(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, c := range []struct {
		name             string
		change           func(t *testing.T, st *Store)
		secondDropsFirst bool
		wantRows         int
		wantMarked       bool
	}{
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
		{name: "the rows of the decision under the lock", change: func(*testing.T, *Store) {}, secondDropsFirst: true, wantRows: 1, wantMarked: true},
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
				mark := releaseRows()
				if calls > 1 && c.secondDropsFirst {
					mark.Rows = mark.Rows[1:]
				}
				return mark, nil
			}
			done := make(chan error, 1)
			var marked bool
			go func() {
				var err error
				marked, err = st.ReleaseIdleIssue(ctx, "legion", rootIssue, time.Now(), decide, nil)
				done <- err
			}()
			testwait.Eventually(t, "the release to wait for the fact lock", func() bool { return waitingOnTheSerializer(t, st) })
			c.change(t, st)
			release()
			if err := testwait.Receive(t, "the release after the fact lock", done); err != nil {
				t.Fatal(err)
			}
			rows := releaseWrites(t, st)
			if marked != c.wantMarked || rows != c.wantRows {
				t.Errorf("after %s: marked %t with %d outbox rows, want %t with %d", c.name, marked, rows, c.wantMarked, c.wantRows)
			}
			if calls != 2 {
				t.Errorf("decide ran %d times, want twice: once on the snapshot and once under the lock", calls)
			}
		})
	}
}
