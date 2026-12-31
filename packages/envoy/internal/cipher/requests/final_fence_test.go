package requests

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/podperson"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/testwait"
)

const releaseFenceStart = "select set_config('lock_timeout', '10ms', true)"

const releaseLateText = "broker: a release committed its grant.used row after the moment its checks held to and hands nothing over"

type fenceTracer struct {
	next  pgx.QueryTracer
	start func(conn *pgx.Conn, sql string)
	end   func(conn *pgx.Conn, tag pgconn.CommandTag, err error)
}

func (f *fenceTracer) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if f.start != nil {
		f.start(conn, data.SQL)
	}
	if f.next != nil {
		return f.next.TraceQueryStart(ctx, conn, data)
	}
	return ctx
}

func (f *fenceTracer) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	if f.next != nil {
		f.next.TraceQueryEnd(ctx, conn, data)
	}
	if f.end != nil {
		f.end(conn, data.CommandTag, data.Err)
	}
}

func traceFence(t *testing.T, m *Machine, tracer *fenceTracer) *pgxpool.Pool {
	t.Helper()
	plain := m.Store.Pool
	config := plain.Config()
	tracer.next = config.ConnConfig.Tracer
	config.ConnConfig.Tracer = tracer
	traced, err := pgxpool.NewWithConfig(t.Context(), config)
	if err != nil {
		t.Fatalf("open the traced pool: %v", err)
	}
	m.Store.Pool = traced
	t.Cleanup(func() {
		m.Store.Pool = plain
		if traced.Stat().AcquiredConns() == 0 {
			traced.Close()
		}
	})
	return plain
}

func grantUsedIDs(ctx context.Context, q *pgxpool.Pool, grant string) ([]int64, error) {
	rows, err := q.Query(ctx, `select id from audit where kind='grant.used' and grant_id=$1 order by id`, grant)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[int64])
}

func requireGrantUsedIDs(t *testing.T, q *pgxpool.Pool, grant string) []int64 {
	t.Helper()
	used, err := grantUsedIDs(t.Context(), q, grant)
	if err != nil {
		t.Fatalf("read the grant.used rows: %v", err)
	}
	return used
}

func newFenceScene(t *testing.T) (*legacyTokenScene, *atomic.Bool) {
	t.Helper()
	minted := new(atomic.Bool)
	s := newLegacyTokenScene(t, func(n int32) {
		if n == 1 {
			minted.Store(true)
		}
	})
	return s, minted
}

func requireDelivered(t *testing.T, got legacyTokenAnswer, plain *pgxpool.Pool, grant string) {
	t.Helper()
	if got.err != nil || got.release.Values["GCP_FIRST"] != "minted-1" {
		t.Fatalf("the release answered %v with %d values; want the minted value", got.err, len(got.release.Values))
	}
	if used := requireGrantUsedIDs(t, plain, grant); len(used) != 1 {
		t.Fatalf("the release wrote %d grant.used rows; want one", len(used))
	}
}

func requireRefused(t *testing.T, s *legacyTokenScene, got legacyTokenAnswer, plain *pgxpool.Pool, want error) {
	t.Helper()
	s.m.WaitGiveBacks()
	if !errors.Is(got.err, want) || len(got.release.Values) != 0 {
		t.Fatalf("the release answered %v with %d values; want %v and no value", got.err, len(got.release.Values), want)
	}
	if used := requireGrantUsedIDs(t, plain, s.grant); len(used) != 0 {
		t.Fatalf("the refused release wrote %d grant.used rows; want none", len(used))
	}
	if s.givenBack.Load() != 1 || s.wrongGiveBack.Load() != 0 {
		t.Fatalf("the refused release gave back %d values (%d unexpected); want its one mint given back", s.givenBack.Load(), s.wrongGiveBack.Load())
	}
}

// TestAReleaseChecksItsRecipientAgainAfterItsGrantIsWrittenBeforeItsFence: a legacy Pod's release
// whose grant's row another transaction writes in place, changing no value, and commits as the
// release's fence transaction begins, after its last check of the recipient. The fence must see
// that the row moved and send the release back to check the recipient again before any grant.used
// row commits: some read of the Pod must follow the write while the grant has no grant.used row.
// The release then hands its value over with one grant.used row.
func TestAReleaseChecksItsRecipientAgainAfterItsGrantIsWrittenBeforeItsFence(t *testing.T) {
	t.Parallel()
	s, _ := newFenceScene(t)
	var armed, written, checkedAfter atomic.Bool
	var plain *pgxpool.Pool
	plain = traceFence(t, s.m, &fenceTracer{start: func(_ *pgx.Conn, sql string) {
		if !strings.HasPrefix(sql, releaseFenceStart) || !armed.CompareAndSwap(false, true) {
			return
		}
		if _, err := plain.Exec(context.Background(), `update grants set expires_at = expires_at where id=$1`, s.grant); err != nil {
			t.Errorf("write the grant's row in place: %v", err)
			return
		}
		written.Store(true)
	}})
	read := func() {
		if !written.Load() {
			return
		}
		used, err := grantUsedIDs(context.Background(), plain, s.grant)
		if err != nil {
			t.Errorf("read the grant.used rows at a read of the Pod: %v", err)
			return
		}
		if len(used) == 0 {
			checkedAfter.Store(true)
		}
	}
	s.afterRead.Store(&read)
	got := testwait.Receive(t, "the release whose grant was written as its fence began", s.release(t))
	if !written.Load() {
		t.Fatalf("the release answered %v without beginning a fence; want it to reach its fence", got.err)
	}
	if !checkedAfter.Load() {
		t.Fatal("no read of the Pod followed the write of the grant's row while the grant had no grant.used row; want the fence to send the release back to check its recipient again")
	}
	requireDelivered(t, got, plain, s.grant)
}

// TestARecipientCheckThatAgesPastItsBoundAtEveryFenceReleasesNothing: a legacy Pod's release whose
// broker clock moves 11 seconds forward as each of its fence transactions begins, so that each last
// check of the recipient is older than the 10 seconds a fence may rest on before the fence would
// commit. The release must check and fence three times, writing nothing each time, and then refuse
// with podperson.ErrClusterUnavailable, the refusal a caller sends again, giving back what it
// minted.
func TestARecipientCheckThatAgesPastItsBoundAtEveryFenceReleasesNothing(t *testing.T) {
	t.Parallel()
	s, _ := newFenceScene(t)
	s.m.Clock = s.fixed
	var fences atomic.Int32
	plain := traceFence(t, s.m, &fenceTracer{start: func(_ *pgx.Conn, sql string) {
		if strings.HasPrefix(sql, releaseFenceStart) {
			fences.Add(1)
			s.fixed.Advance(11 * time.Second)
		}
	}})
	got := testwait.Receive(t, "the release whose clock passed its bound at each fence", s.release(t))
	requireRefused(t, s, got, plain, podperson.ErrClusterUnavailable)
	if n := fences.Load(); n != 3 {
		t.Fatalf("the release began %d fences; want 3, one for each check", n)
	}
}

// TestAReleaseWhoseCommitAnswersPastItsBoundHandsNothingOver: a legacy Pod's release whose broker
// clock moves 11 seconds forward while the COMMIT of its grant.used row is on its way, as a stalled
// disk or standby would hold it, so the COMMIT answers after the 10 seconds its last check of the
// recipient may be trusted for. The committed row stands, but the release must hand nothing over:
// it refuses with podperson.ErrClusterUnavailable, gives back what it minted, logs no released
// line, and logs the late line at ERROR naming the committed row's id.
func TestAReleaseWhoseCommitAnswersPastItsBoundHandsNothingOver(t *testing.T) {
	t.Parallel()
	s, _ := newFenceScene(t)
	s.m.Clock = s.fixed
	var writer atomic.Uint32
	var stalled atomic.Bool
	plain := traceFence(t, s.m, &fenceTracer{start: func(conn *pgx.Conn, sql string) {
		pid := conn.PgConn().PID()
		switch {
		case strings.HasPrefix(sql, "insert into audit") && strings.Contains(sql, "'grant.used'"):
			writer.Store(pid)
		case sql == "commit" && pid == writer.Load() && stalled.CompareAndSwap(false, true):
			s.fixed.Advance(11 * time.Second)
		}
	}})
	got := testwait.Receive(t, "the release whose commit answered past its bound", s.release(t))
	s.m.WaitGiveBacks()
	if !errors.Is(got.err, podperson.ErrClusterUnavailable) || len(got.release.Values) != 0 {
		t.Fatalf("the release answered %v with %d values; want podperson.ErrClusterUnavailable and no value", got.err, len(got.release.Values))
	}
	used := requireGrantUsedIDs(t, plain, s.grant)
	if len(used) != 1 {
		t.Fatalf("the release left %d grant.used rows; want the one its commit wrote", len(used))
	}
	if s.givenBack.Load() != 1 || s.wrongGiveBack.Load() != 0 {
		t.Fatalf("the release gave back %d values (%d unexpected); want its one mint given back", s.givenBack.Load(), s.wrongGiveBack.Load())
	}
	if released := releasedRecords(t, s.capture); len(released) != 0 {
		t.Fatalf("the release logged %d released lines; want none", len(released))
	}
	late := loggedLines(t, s.capture, releaseLateText)
	if len(late) != 1 || late[0].level != slog.LevelError || late[0].attrs["audit_id"] != used[0] {
		t.Fatalf("the log holds %d late lines %+v; want one at ERROR naming grant.used row %d", len(late), late, used[0])
	}
}

// TestAReleaseReadsItsRecipientOnlyBeforeItsGrantUsedRowCommits: a legacy Pod's release that hands
// its value over. Every read of the Pod it makes, its last check of the recipient included, must
// come before its grant.used row commits: that commit is the moment the release is authorised, and
// a check after it cannot take back what the row already says was handed over.
func TestAReleaseReadsItsRecipientOnlyBeforeItsGrantUsedRowCommits(t *testing.T) {
	t.Parallel()
	s, _ := newFenceScene(t)
	plain := s.m.Store.Pool
	var after atomic.Int32
	read := func() {
		used, err := grantUsedIDs(context.Background(), plain, s.grant)
		if err != nil {
			t.Errorf("read the grant.used rows at a read of the Pod: %v", err)
			return
		}
		if len(used) != 0 {
			after.Add(1)
		}
	}
	s.afterRead.Store(&read)
	got := testwait.Receive(t, "the release", s.release(t))
	if n := after.Load(); n != 0 {
		t.Fatalf("the release read the Pod %d times once its grant.used row had committed; want every read before that commit", n)
	}
	requireDelivered(t, got, plain, s.grant)
}

// TestAReleaseWhoseGrantIsRevokedDuringItsLastRecipientCheckReleasesNothing: a legacy Pod's
// release whose grant a person revokes, and commits, while the release's last check of its
// recipient reads the Pod after the mint. The release must refuse with ErrGrantNotLive, write no
// grant.used row and give back what it minted.
func TestAReleaseWhoseGrantIsRevokedDuringItsLastRecipientCheckReleasesNothing(t *testing.T) {
	t.Parallel()
	s, minted := newFenceScene(t)
	plain := s.m.Store.Pool
	var revoked atomic.Bool
	read := func() {
		if !minted.Load() || !revoked.CompareAndSwap(false, true) {
			return
		}
		if _, err := plain.Exec(context.Background(), `update grants set revoked_at=now(), revoked_by='human:`+fixtureOperator+`' where id=$1`, s.grant); err != nil {
			t.Errorf("revoke the grant during the recipient check: %v", err)
		}
	}
	s.afterRead.Store(&read)
	got := testwait.Receive(t, "the release whose grant was revoked during its check", s.release(t))
	if !revoked.Load() {
		t.Fatalf("the release answered %v without reading the Pod after its mint", got.err)
	}
	requireRefused(t, s, got, plain, ErrGrantNotLive)
}

// TestAReleaseWhoseGrantMovesAtEveryFenceReleasesNothing: a legacy Pod's release whose grant's
// row another transaction writes in place, changing no value, as each of its fence transactions
// begins. Each fence must find the row moved and write nothing, and after its third check the
// release refuses with podperson.ErrClusterUnavailable, giving back what it minted.
func TestAReleaseWhoseGrantMovesAtEveryFenceReleasesNothing(t *testing.T) {
	t.Parallel()
	s, _ := newFenceScene(t)
	var fences atomic.Int32
	var plain *pgxpool.Pool
	plain = traceFence(t, s.m, &fenceTracer{start: func(_ *pgx.Conn, sql string) {
		if !strings.HasPrefix(sql, releaseFenceStart) {
			return
		}
		fences.Add(1)
		if _, err := plain.Exec(context.Background(), `update grants set expires_at = expires_at where id=$1`, s.grant); err != nil {
			t.Errorf("write the grant's row in place: %v", err)
		}
	}})
	got := testwait.Receive(t, "the release whose grant moved at each fence", s.release(t))
	requireRefused(t, s, got, plain, podperson.ErrClusterUnavailable)
	if n := fences.Load(); n != 3 {
		t.Fatalf("the release began %d fences; want 3, one for each check", n)
	}
}

// TestAReleaseIsHeldToEachEndItsCommitCanPass: a legacy Pod's release whose COMMIT of its
// grant.used row answers after an end the fence read: the grant's expiry or the session's lease's
// end, each set 8 seconds ahead before the release while the broker's clock moves 9 seconds
// during that COMMIT, or the legacy owner's hard deadline, which the broker's clock reaches during
// it. The committed row stands, but the release hands nothing over: it refuses with
// podperson.ErrClusterUnavailable past the grant's or the lease's end and with ErrGrantNotLive past
// the legacy owner's deadline, gives back what it minted, logs no released line and logs the late
// line at ERROR naming the row.
func TestAReleaseIsHeldToEachEndItsCommitCanPass(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, end string
		legacy    bool
		want      error
	}{
		{"grant expiry", `update grants set expires_at = clock_timestamp() + interval '8 seconds' where id=$1`, false, podperson.ErrClusterUnavailable},
		{"lease end", `update enrollments set lease_expires_at = clock_timestamp() + interval '8 seconds' where id=$1`, false, podperson.ErrClusterUnavailable},
		{"legacy owner's hard deadline", "", true, ErrGrantNotLive},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s, _ := newFenceScene(t)
			s.m.Clock = s.fixed
			if c.end != "" {
				row := s.grant
				if strings.Contains(c.end, "enrollments") {
					row = s.enrollment
				}
				if _, err := s.m.Store.Pool.Exec(t.Context(), c.end, row); err != nil {
					t.Fatalf("set the %s: %v", c.name, err)
				}
			}
			var writer atomic.Uint32
			var passed atomic.Bool
			plain := traceFence(t, s.m, &fenceTracer{start: func(conn *pgx.Conn, sql string) {
				pid := conn.PgConn().PID()
				switch {
				case strings.HasPrefix(sql, "insert into audit") && strings.Contains(sql, "'grant.used'"):
					writer.Store(pid)
				case sql == "commit" && pid == writer.Load() && passed.CompareAndSwap(false, true):
					if c.legacy {
						s.fixed.Set(s.hardEnd)
					} else {
						s.fixed.Advance(9 * time.Second)
					}
				}
			}})
			got := testwait.Receive(t, "the release whose commit answered past the "+c.name, s.release(t))
			s.m.WaitGiveBacks()
			if !errors.Is(got.err, c.want) || len(got.release.Values) != 0 {
				t.Fatalf("the release answered %v with %d values; want %v and no value", got.err, len(got.release.Values), c.want)
			}
			used := requireGrantUsedIDs(t, plain, s.grant)
			if len(used) != 1 {
				t.Fatalf("the release left %d grant.used rows; want the one its commit wrote", len(used))
			}
			if s.givenBack.Load() != 1 || s.wrongGiveBack.Load() != 0 {
				t.Fatalf("the release gave back %d values (%d unexpected); want its one mint given back", s.givenBack.Load(), s.wrongGiveBack.Load())
			}
			if released := releasedRecords(t, s.capture); len(released) != 0 {
				t.Fatalf("the release logged %d released lines; want none", len(released))
			}
			late := loggedLines(t, s.capture, releaseLateText)
			if len(late) != 1 || late[0].level != slog.LevelError || late[0].attrs["audit_id"] != used[0] {
				t.Fatalf("the log holds %d late lines %+v; want one at ERROR naming grant.used row %d", len(late), late, used[0])
			}
		})
	}
}

// TestAReleaseCommittedBeforeItsGrantIsRevokedHandsItsValueOver: a legacy Pod's release whose
// grant a person revokes, and commits, once the COMMIT of the release's grant.used row has
// answered. That COMMIT is the moment the release is authorised, so the release hands its value
// over with its one grant.used row and its released line, and the grant stays revoked.
func TestAReleaseCommittedBeforeItsGrantIsRevokedHandsItsValueOver(t *testing.T) {
	t.Parallel()
	s, _ := newFenceScene(t)
	var writer atomic.Uint32
	var revoked atomic.Bool
	var plain *pgxpool.Pool
	plain = traceFence(t, s.m, &fenceTracer{
		start: func(conn *pgx.Conn, sql string) {
			if strings.HasPrefix(sql, "insert into audit") && strings.Contains(sql, "'grant.used'") {
				writer.Store(conn.PgConn().PID())
			}
		},
		end: func(conn *pgx.Conn, tag pgconn.CommandTag, err error) {
			if err != nil || tag.String() != "COMMIT" || conn.PgConn().PID() != writer.Load() || !revoked.CompareAndSwap(false, true) {
				return
			}
			if _, err := plain.Exec(context.Background(), `update grants set revoked_at=now(), revoked_by='human:`+fixtureOperator+`' where id=$1`, s.grant); err != nil {
				t.Errorf("revoke the grant once the release committed: %v", err)
			}
		},
	})
	got := testwait.Receive(t, "the release whose grant was revoked after its commit", s.release(t))
	if !revoked.Load() {
		t.Fatalf("the release answered %v without committing a grant.used row", got.err)
	}
	requireDelivered(t, got, plain, s.grant)
	if released := releasedRecords(t, s.capture); len(released) != 1 {
		t.Fatalf("the release logged %d released lines; want one", len(released))
	}
	var ended bool
	if err := plain.QueryRow(t.Context(), `select revoked_at is not null from grants where id=$1`, s.grant).Scan(&ended); err != nil || !ended {
		t.Fatalf("the grant's revoke = %t, %v; want it revoked", ended, err)
	}
}

// TestABenignWriteDuringTheLastRecipientCheckLetsTheReleaseThrough: a legacy Pod's release whose
// last check of its recipient runs while the session renews its lease, or while the policy head
// records a full validation of its revision. Neither moves a fact the fence compares, so the
// release hands its value over on that check, reading the Pod no more after it.
func TestABenignWriteDuringTheLastRecipientCheckLetsTheReleaseThrough(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name, write string
		enrollment  bool
	}{
		{"a renewal of the lease", `update enrollments set lease_expires_at = lease_expires_at + interval '1 minute' where id=$1`, true},
		{"a full validation of the head", `update policy_head set validated_revision = revision, validated_at = clock_timestamp() where singleton`, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s, minted := newFenceScene(t)
			plain := s.m.Store.Pool
			var wrote atomic.Bool
			var at atomic.Int32
			read := func() {
				if !minted.Load() || !wrote.CompareAndSwap(false, true) {
					return
				}
				at.Store(s.reads.Load())
				var args []any
				if c.enrollment {
					args = append(args, s.enrollment)
				}
				if _, err := plain.Exec(context.Background(), c.write, args...); err != nil {
					t.Errorf("write %s during the recipient check: %v", c.name, err)
				}
			}
			s.afterRead.Store(&read)
			got := testwait.Receive(t, "the release beside "+c.name, s.release(t))
			if !wrote.Load() {
				t.Fatalf("the release answered %v without reading the Pod after its mint", got.err)
			}
			requireDelivered(t, got, plain, s.grant)
			if more := s.reads.Load() - at.Load(); more != 0 {
				t.Fatalf("the release read the Pod %d more times after %s; want the check it ran beside to be its last", more, c.name)
			}
		})
	}
}

// TestAPolicyRevisionThatCommitsAsAReleaseFenceBeginsMovesTheReleaseToIt: a session's release of
// a stored value while a policy revision that changes nothing it releases commits as the
// release's fence transaction begins, after its last check. The fence must compare the head with
// the set the release captured, so the release takes the new head and runs under it, and its one
// grant.used row records that head's revision.
func TestAPolicyRevisionThatCommitsAsAReleaseFenceBeginsMovesTheReleaseToIt(t *testing.T) {
	t.Parallel()
	m, enr, key, _ := newFixture(t)
	s := newBehindScene(t, m, "")
	_, grantID := grantOf(t, m, enr, key, "read it", "AUTO_TOKEN")
	var armed atomic.Bool
	var head policyrev.Head
	var moved error
	traceFence(t, m, &fenceTracer{start: func(_ *pgx.Conn, sql string) {
		if strings.HasPrefix(sql, releaseFenceStart) && armed.CompareAndSwap(false, true) {
			head, moved = policytest.CommitThrough(context.Background(), m.Store, s.ahead, func() { unrelated(s.local, "FENCE_UNRELATED") })
		}
	}})
	release, err := m.Values(t.Context(), grantID, enr, ReleaseCall{})
	if !armed.Load() || moved != nil {
		t.Fatalf("the commit as the fence began: reached %t, %v; want it committed", armed.Load(), moved)
	}
	if err != nil || release.Values["AUTO_TOKEN"] != "auto-v1" {
		t.Fatalf("Values = %+v, %v; want AUTO_TOKEN released", release, err)
	}
	requireReleasedUnder(t, m, grantID, head)
}

// TestOverlappingHandOversLetARevokeOfTheirGrantThrough: eight hand-overs of one grant run over and
// over, each with a recipient check of 20 milliseconds, so that at nearly every moment one of them
// is in its check. A revoke of the grant must still take the grant's row and commit within 2
// seconds, since no hand-over holds that row during its check, and a hand-over after it answers
// ErrGrantNotLive.
func TestOverlappingHandOversLetARevokeOfTheirGrantThrough(t *testing.T) {
	// Not parallel: it holds RevokeGrant to a bound on the wall clock.
	m, enr, key, _ := newFixture(t)
	_, grant := grantOf(t, m, enr, key, "read it", "AUTO_TOKEN")
	grants := map[string]string{grant: enr}
	verify := func(context.Context) error {
		testwait.Pause(20 * time.Millisecond)
		return nil
	}
	stop := make(chan struct{})
	var handedOver atomic.Int32
	var handOvers sync.WaitGroup
	for range 8 {
		handOvers.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				switch err := m.AirlockHandoffLive(context.Background(), grants, verify); {
				case err == nil:
					handedOver.Add(1)
				case errors.Is(err, ErrGrantNotLive), errors.Is(err, podperson.ErrClusterUnavailable):
				default:
					t.Errorf("a hand-over answered %v", err)
					return
				}
			}
		})
	}
	stopOnce := sync.OnceFunc(func() {
		close(stop)
		handOvers.Wait()
	})
	t.Cleanup(stopOnce)
	testwait.Until(t, "eight hand-overs to pass", func() (int32, bool) {
		n := handedOver.Load()
		return n, n >= 8
	})
	revoked := make(chan error, 1)
	go func() { revoked <- m.RevokeGrant(context.Background(), grant, enr, nil) }()
	err, done := testwait.Within(revoked, 2*time.Second)
	stopOnce()
	if !done {
		t.Fatal("RevokeGrant did not commit within 2 seconds while hand-overs of its grant overlapped; want no hand-over to hold the grant's row during its recipient check")
	}
	if err != nil {
		t.Fatalf("revoke the grant: %v", err)
	}
	if err := m.AirlockHandoffLive(t.Context(), grants, verify); !errors.Is(err, ErrGrantNotLive) {
		t.Fatalf("a hand-over after the revoke answered %v; want ErrGrantNotLive", err)
	}
}

// TestAReleaseFenceComparesEveryEnrollmentColumnButTheLeaseEnd: the enrollment facts a release's
// fence compares (enrollmentFacts) hold every column of enrollments but lease_expires_at, which
// each renewal moves, so a renewal leaves them as they were and a revoke or a change of the legacy
// Pod's creation moves them.
func TestAReleaseFenceComparesEveryEnrollmentColumnButTheLeaseEnd(t *testing.T) {
	t.Parallel()
	m, enr, _, _ := newFixture(t)
	ctx := t.Context()
	rows, err := m.Store.Pool.Query(ctx, `select column_name::text from information_schema.columns
		where table_schema = current_schema() and table_name = 'enrollments' and column_name <> 'lease_expires_at' order by 1`)
	if err != nil {
		t.Fatalf("read the columns of enrollments: %v", err)
	}
	columns, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the columns of enrollments: %v", err)
	}
	var keys []string
	if err := m.Store.Pool.QueryRow(ctx, `select array(select k from jsonb_object_keys((select (`+enrollmentFacts+`)::jsonb from enrollments e where e.id=$1)) k order by 1)`, enr).Scan(&keys); err != nil {
		t.Fatalf("read the keys of the enrollment's facts: %v", err)
	}
	if len(columns) == 0 || !slices.Equal(keys, columns) {
		t.Fatalf("the enrollment's facts hold %q; want every column but lease_expires_at, %q", keys, columns)
	}
	facts := func(q rowQuerier) string {
		t.Helper()
		var held string
		if err := q.QueryRow(ctx, `select `+enrollmentFacts+` from enrollments e where e.id=$1`, enr).Scan(&held); err != nil {
			t.Fatalf("read the enrollment's facts: %v", err)
		}
		return held
	}
	before := facts(m.Store.Pool)
	for _, c := range []struct {
		name, write string
		moves       bool
	}{
		{"a renewal", `update enrollments set lease_expires_at = lease_expires_at + interval '1 minute' where id=$1`, false},
		{"a revoke", `update enrollments set revoked_at = clock_timestamp() where id=$1`, true},
		{"a legacy Pod's creation", `update enrollments set legacy_pod_created_at = clock_timestamp() where id=$1`, true},
	} {
		tx, err := m.Store.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin %s: %v", c.name, err)
		}
		if _, err := tx.Exec(ctx, c.write, enr); err != nil {
			_ = tx.Rollback(ctx)
			t.Fatalf("write %s: %v", c.name, err)
		}
		moved := facts(tx) != before
		if err := tx.Rollback(ctx); err != nil {
			t.Fatalf("roll back %s: %v", c.name, err)
		}
		if moved != c.moves {
			t.Errorf("%s moved the enrollment's facts: %t; want %t", c.name, moved, c.moves)
		}
	}
}
