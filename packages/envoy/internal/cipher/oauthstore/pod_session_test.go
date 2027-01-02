package oauthstore_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/serviceends"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/testpool"
)

const (
	registrarA = "system:serviceaccount:legion-system:legion-daemon-a"
	registrarB = "system:serviceaccount:legion-system:legion-daemon-b"
)

var registeredAccount = oauthstore.PodEvidence{Account: "system:serviceaccount:example:worker", Issuer: "https://issuer.example"}

func TestAWriteWithoutAThumbprintKeepsTheBinding(t *testing.T) {
	ctx := context.Background()
	s, _ := newStore(t)
	const pod, session, kA, kB = "pod-uid-issue", "reviewer-g1", "thumbprint-of-role-a", "thumbprint-of-role-b"
	if stored, err := s.RegisterPodSession(ctx, registrarA, serviceends.Origin{}, registeredAccount, pod, session, kB, 0); err != nil || stored.JKT != kB {
		t.Fatalf("RegisterPodSession with %s = %+v, %v; want the registration bound to %s", kB, stored, err, kB)
	}
	if stored, err := s.RegisterPodSession(ctx, registrarA, serviceends.Origin{}, registeredAccount, pod, session, "", 0); err != nil || stored.JKT != kB {
		t.Fatalf("RegisterPodSession with no thumbprint = %+v, %v; want the binding to %s kept", stored, err, kB)
	}
	if registered, keyBound, err := s.PodSessionRegistered(ctx, pod, session, kA); registered != "" || keyBound || !errors.Is(err, oauthstore.ErrPodSessionBoundToAnotherKey) {
		t.Fatalf("PodSessionRegistered with %s after a write naming no key = %q, %v; want no registrar, ErrPodSessionBoundToAnotherKey: the write removed the binding to %s", kA, registered, err, kB)
	}
	if registered, keyBound, err := s.PodSessionRegistered(ctx, pod, session, kB); registered == "" || !keyBound || err != nil {
		t.Fatalf("PodSessionRegistered with %s = %q, key bound %t, %v; want a registrar and a matching key", kB, registered, keyBound, err)
	}
	if registered, keyBound, err := s.PodSessionRegistered(ctx, pod, "another-session", kB); registered != "" || keyBound || err != nil {
		t.Fatalf("PodSessionRegistered for a session never registered = %q, %v; want no registrar and no error", registered, err)
	}
}

func TestALateOlderGenerationLeavesTheNewerKey(t *testing.T) {
	ctx := context.Background()
	s, _ := newStore(t)
	const pod, session, kA, kB = "pod-uid-issue", "implementer-g1", "thumbprint-of-the-old-incarnation", "thumbprint-of-the-new-incarnation"
	newer, err := s.RegisterPodSession(ctx, registrarA, serviceends.Origin{}, registeredAccount, pod, session, kB, 2)
	if err != nil || newer.JKT != kB || newer.Generation != 2 {
		t.Fatalf("RegisterPodSession with %s at generation 2 = %+v, %v; want the registration bound to %s at generation 2", kB, newer, err, kB)
	}
	late, err := s.RegisterPodSession(ctx, registrarA, serviceends.Origin{}, registeredAccount, pod, session, kA, 1)
	if err != nil || late.JKT != kB || late.Generation != 2 || !late.ExpiresAt.Equal(newer.ExpiresAt) {
		t.Fatalf("a late write with %s at generation 1 after %s at generation 2 = %+v, %v; want it answered the unchanged row %+v: the old incarnation's write put its key back", kA, kB, late, err, newer)
	}
	if registered, keyBound, err := s.PodSessionRegistered(ctx, pod, session, kA); registered != "" || keyBound || !errors.Is(err, oauthstore.ErrPodSessionBoundToAnotherKey) {
		t.Fatalf("PodSessionRegistered with the old key %s = %q, %v; want no registrar, ErrPodSessionBoundToAnotherKey", kA, registered, err)
	}
	if registered, keyBound, err := s.PodSessionRegistered(ctx, pod, session, kB); registered == "" || !keyBound || err != nil {
		t.Fatalf("PodSessionRegistered with the new key %s = %q, key bound %t, %v; want a registrar and a matching key", kB, registered, keyBound, err)
	}
}

func TestAWriteOfTheSameGenerationIsApplied(t *testing.T) {
	ctx := context.Background()
	s, _ := newStore(t)
	const pod, kA, kB = "pod-uid-issue", "thumbprint-of-role-a", "thumbprint-of-role-b"
	for _, generation := range []int64{0, 3} {
		session := fmt.Sprintf("session-at-generation-%d", generation)
		first, err := s.RegisterPodSession(ctx, registrarA, serviceends.Origin{}, registeredAccount, pod, session, kA, generation)
		if err != nil {
			t.Fatalf("RegisterPodSession at generation %d: %v", generation, err)
		}
		again, err := s.RegisterPodSession(ctx, registrarA, serviceends.Origin{}, registeredAccount, pod, session, kB, generation)
		if err != nil || again.JKT != kB || again.Generation != generation || again.ExpiresAt.Before(first.ExpiresAt) {
			t.Fatalf("a second write at generation %d with %s after %+v = %+v, %v; want it applied: bound to %s at generation %d", generation, kB, first, again, err, kB, generation)
		}
	}
}

func TestAWriteSaysWhetherItWasAppliedAndWhatItReplaced(t *testing.T) {
	ctx := context.Background()
	s, _ := newStore(t)
	const pod, kA, kB = "pod-uid-issue", "thumbprint-of-role-a", "thumbprint-of-role-b"
	for _, w := range []struct {
		what, session, jkt string
		generation         int64
		applied            bool
		replaced           string
	}{
		{"a first write with kA", "implementer-g1", kA, 1, true, ""},
		{"a renewal with kA", "implementer-g1", kA, 1, true, ""},
		{"a write naming no key", "implementer-g1", "", 1, true, ""},
		{"a write with kB", "implementer-g1", kB, 2, true, kA},
		{"a late write with kA at a lower generation", "implementer-g1", kA, 1, false, ""},
		{"a first write naming no key", "watched-session", "", 0, true, ""},
		{"a write binding the pod's row to kA", "watched-session", kA, 0, true, ""},
	} {
		stored, err := s.RegisterPodSession(ctx, registrarA, serviceends.Origin{}, registeredAccount, pod, w.session, w.jkt, w.generation)
		if err != nil || stored.Applied != w.applied || stored.Replaced != w.replaced {
			t.Fatalf("%s of %s at generation %d = %+v, %v; want applied %t, replacing %q", w.what, w.session, w.generation, stored, err, w.applied, w.replaced)
		}
	}
}

type writeAnswer struct {
	stored oauthstore.PodSessionRegistration
	err    error
}

func whileHeld(t *testing.T, pool *pgxpool.Pool, other string, args []any, write func() (oauthstore.PodSessionRegistration, error)) writeAnswer {
	t.Helper()
	ctx := context.Background()
	holder, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the other writer's transaction: %v", err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if _, err := holder.Exec(ctx, other, args...); err != nil {
		t.Fatalf("the other writer's %q: %v", other, err)
	}
	answered := make(chan writeAnswer, 1)
	go func() {
		stored, err := write()
		answered <- writeAnswer{stored, err}
	}()
	storetest.AwaitLockWaiters(t, pool, holder, 1)
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("commit the other writer's transaction: %v", err)
	}
	return <-answered
}

const insertedBy = `insert into oauth_pod_sessions (pod_uid, session, expires_at, jkt, generation, registrar)
	values ($1, $2, now() + interval '1 day', $3, $4, $5)`

func TestAWriteNamesTheKeyTheRowHeldWhenItWrote(t *testing.T) {
	ctx := context.Background()
	s, pool := newStore(t)
	const pod, kA, kB, kC = "pod-uid-issue", "thumbprint-a", "thumbprint-b", "thumbprint-c"
	writeC := func(session string) func() (oauthstore.PodSessionRegistration, error) {
		return func() (oauthstore.PodSessionRegistration, error) {
			return s.RegisterPodSession(ctx, registrarA, serviceends.Origin{}, registeredAccount, pod, session, kC, 1)
		}
	}

	if _, err := s.RegisterPodSession(ctx, registrarA, serviceends.Origin{}, registeredAccount, pod, "changed", kA, 1); err != nil {
		t.Fatalf("register %s with %s: %v", "changed", kA, err)
	}
	changed := whileHeld(t, pool, `update oauth_pod_sessions set jkt = $3 where pod_uid = $1 and session = $2`,
		[]any{pod, "changed", kB}, writeC("changed"))
	if changed.err != nil || !changed.stored.Applied || changed.stored.JKT != kC || changed.stored.Replaced != kB {
		t.Errorf("a write with %s waiting on another writer's change of %s to %s = %+v, %v; want it applied, bound to %s, replacing %s, the key the other writer committed",
			kC, kA, kB, changed.stored, changed.err, kC, kB)
	}

	inserted := whileHeld(t, pool, insertedBy, []any{pod, "inserted", kB, 1, registrarA}, writeC("inserted"))
	if inserted.err != nil || !inserted.stored.Applied || inserted.stored.JKT != kC || inserted.stored.Replaced != kB {
		t.Errorf("a write with %s waiting on another writer's insert of the row with %s = %+v, %v; want it applied, bound to %s, replacing %s, the key the other writer inserted",
			kC, kB, inserted.stored, inserted.err, kC, kB)
	}
}

func newStoreDefaulting(t *testing.T, isolation string) (*oauthstore.Store, *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	dsn := storetest.URL(t)
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatalf("connect to the test database: %v", err)
	}
	var name string
	err = conn.QueryRow(ctx, `select current_database()`).Scan(&name)
	if err == nil {
		_, err = conn.Exec(ctx, `alter database `+pgx.Identifier{name}.Sanitize()+` set default_transaction_isolation = '`+isolation+`'`)
	}
	_ = conn.Close(ctx)
	if err != nil {
		t.Fatalf("set the test database's default_transaction_isolation to %s: %v", isolation, err)
	}
	pool, err := testpool.NewPool(ctx, dsn)
	if err != nil {
		t.Fatalf("open pool: %v", err)
	}
	t.Cleanup(pool.Close)
	var level string
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		return tx.QueryRow(ctx, `show transaction_isolation`).Scan(&level)
	}); err != nil || level != isolation {
		t.Fatalf("a transaction that names no level runs at %q, %v; want %q, the database's default", level, err, isolation)
	}
	return oauthstore.New(pool), pool
}

func rowOf(t *testing.T, pool *pgxpool.Pool, pod, session string) (jkt string, generation int64) {
	t.Helper()
	if err := pool.QueryRow(context.Background(), `select coalesce(jkt, ''), generation from oauth_pod_sessions
		where pod_uid = $1 and session = $2`, pod, session).Scan(&jkt, &generation); err != nil {
		t.Fatalf("read the registration of %s: %v", session, err)
	}
	return jkt, generation
}

func TestConcurrentFirstRegistrationsKeepTheHigherGeneration(t *testing.T) {
	const pod, k1, k2 = "pod-uid-issue", "thumbprint-of-generation-1", "thumbprint-of-generation-2"
	for _, isolation := range []string{"read committed", "repeatable read"} {
		t.Run("database default "+isolation, func(t *testing.T) {
			ctx := context.Background()
			s, pool := newStoreDefaulting(t, isolation)
			write := func(session, jkt string, generation int64) func() (oauthstore.PodSessionRegistration, error) {
				return func() (oauthstore.PodSessionRegistration, error) {
					return s.RegisterPodSession(ctx, registrarA, serviceends.Origin{}, registeredAccount, pod, session, jkt, generation)
				}
			}
			keptGeneration2 := func(t *testing.T, what, session string) {
				t.Helper()
				if jkt, generation := rowOf(t, pool, pod, session); jkt != k2 || generation != 2 {
					t.Fatalf("%s: the row holds %s at generation %d, want %s at generation 2", what, jkt, generation, k2)
				}
			}

			t.Run("the other write held open", func(t *testing.T) {
				second := whileHeld(t, pool, insertedBy, []any{pod, "first-1", k1, 1, registrarA}, write("first-1", k2, 2))
				if got := second.stored; second.err != nil || !got.Applied || got.JKT != k2 || got.Generation != 2 || got.Replaced != k1 {
					t.Fatalf("the write of generation 2 waiting on generation 1's insert = %+v, %v; want it applied, bound to %s at generation 2, replacing %s", got, second.err, k2, k1)
				}
				keptGeneration2(t, "generation 2 after generation 1", "first-1")

				second = whileHeld(t, pool, insertedBy, []any{pod, "first-2", k2, 2, registrarA}, write("first-2", k1, 1))
				if got := second.stored; second.err != nil || got.Applied || got.JKT != k2 || got.Generation != 2 || got.Replaced != "" {
					t.Fatalf("the write of generation 1 waiting on generation 2's insert = %+v, %v; want it not applied, answered %s at generation 2", got, second.err, k2)
				}
				keptGeneration2(t, "generation 1 after generation 2", "first-2")
			})
		})
	}
}

func TestARegistrationInsideAnotherTransactionIsRefused(t *testing.T) {
	ctx := context.Background()
	s, pool := newStore(t)
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	_, err = s.RegisterPodSession(oauthstore.WithTx(ctx, tx), registrarA, serviceends.Origin{}, registeredAccount, "pod-uid-issue", "implementer-g1", "thumbprint-a", 1)
	var rows int
	if scanErr := tx.QueryRow(ctx, `select count(*) from oauth_pod_sessions`).Scan(&rows); scanErr != nil {
		t.Fatalf("count the registrations in the transaction: %v", scanErr)
	}
	if err == nil || rows != 0 {
		t.Fatalf("RegisterPodSession inside another transaction = %v, and that transaction holds %d registrations; want it refused, writing none", err, rows)
	}
}

func registrationsOf(t *testing.T, pool *pgxpool.Pool, session string) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select pod_uid || ' of ' || coalesce(registrar, 'no registrar') from oauth_pod_sessions
		where session = $1 order by pod_uid`, session)
	if err != nil {
		t.Fatalf("read the registrations of %s: %v", session, err)
	}
	registrations, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the registrations of %s: %v", session, err)
	}
	return registrations
}

func TestTwoDaemonsFirstWritesOfOneNameAdmitOne(t *testing.T) {
	ctx := testwait.Context(t)
	_, pool := newStore(t)
	first, second := oauthstore.New(pool), oauthstore.New(pool)
	const session, podA, podB, kA, kB = "implementer-g1", "pod-uid-of-a", "pod-uid-of-b", "thumbprint-of-a", "thumbprint-of-b"
	heldBy := make(chan uint32, 1)
	resume := make(chan struct{})
	letGo := sync.OnceFunc(func() { close(resume) })
	defer letGo()
	oauthstore.SetPodSessionWriteHook(first, func(ctx context.Context) {
		tx, _ := oauthstore.TxFrom(ctx)
		heldBy <- tx.Conn().PgConn().PID()
		<-resume
	})

	firstDone, secondDone := make(chan writeAnswer, 1), make(chan writeAnswer, 1)
	go func() {
		stored, err := first.RegisterPodSession(ctx, registrarA, serviceends.Origin{}, registeredAccount, podA, session, kA, 1)
		firstDone <- writeAnswer{stored, err}
	}()
	pid := testwait.Until(t, registrarA+"'s first write of "+session+" to be held open after its insert", func() (uint32, bool) {
		select {
		case pid := <-heldBy:
			return pid, true
		case a := <-firstDone:
			t.Fatalf("%s's first write of %s = %+v, %v before it was held open, want it held after its insert", registrarA, session, a.stored, a.err)
		default:
		}
		return 0, false
	})

	go func() {
		stored, err := second.RegisterPodSession(ctx, registrarB, serviceends.Origin{}, registeredAccount, podB, session, kB, 1)
		secondDone <- writeAnswer{stored, err}
	}()
	testwait.UntilBeforeAnswer(t, "the second write to wait on the name's binding", "the second write", secondDone, func() ([]int32, bool) {
		waiting := storetest.LockWaitersBehind(t, pool, pid)
		return waiting, len(waiting) > 0
	})
	letGo()
	held := testwait.Receive(t, "the first write to commit", firstDone)
	answer := testwait.Receive(t, "the second write to finish", secondDone)

	if held.err != nil || !held.stored.Applied || held.stored.JKT != kA {
		t.Errorf("%s's first write of %s for %s = %+v, %v; want it applied, bound to %s", registrarA, session, podA, held.stored, held.err, kA)
	}
	var refused *oauthstore.PodSessionHeldError
	if !errors.As(answer.err, &refused) || !errors.Is(answer.err, oauthstore.ErrPodSessionHeld) || refused.Session != session || refused.Holder != registrarA {
		t.Errorf("%s's first write of %s for %s, racing %s's = %+v, %v; want it refused ErrPodSessionHeld naming %s as the holder of %s",
			registrarB, session, podB, registrarA, answer.stored, answer.err, registrarA, session)
	}
	if got, want := registrationsOf(t, pool, session), []string{podA + " of " + registrarA}; !slices.Equal(got, want) {
		t.Errorf("oauth_pod_sessions holds %v for %s, want %v alone: both registrars' first writes of the name were applied", got, session, want)
	}
}

func TestAWriteTakesARowNoLiveRegistrationOfItsOwnHolds(t *testing.T) {
	ctx := context.Background()
	s, pool := newStore(t)
	const kOld, kNew, high = "thumbprint-of-the-ended-registration", "thumbprint-of-the-next-one", 9
	for _, c := range []struct {
		what, pod, session string
		registrar          string
		released, lapsed   bool
		jkt                string
		taken              bool
	}{
		{"a released row of A's", "pod-uid-released", "released-session", registrarA, true, false, kNew, true},
		{"a released row of A's, written again naming no key", "pod-uid-released-unbound", "released-unbound-session", registrarA, true, false, "", true},
		{"a lapsed row of B's", "pod-uid-lapsed-of-b", "lapsed-of-b-session", registrarB, false, true, kNew, true},
		{"a live row no registrar wrote", "pod-uid-unnamed", "unnamed-session", "", false, false, kNew, true},
		{"a lapsed row of A's own", "pod-uid-lapsed-of-a", "lapsed-of-a-session", registrarA, false, true, kNew, false},
	} {
		t.Run(c.what, func(t *testing.T) {
			if _, err := pool.Exec(ctx, `insert into oauth_pod_sessions (pod_uid, session, expires_at, jkt, generation, registrar, released_at)
				values ($1, $2, case when $3 then now() - interval '1 minute' else now() + interval '1 day' end, $4, $5, nullif($6, ''), case when $7 then now() end)`,
				c.pod, c.session, c.lapsed, kOld, high, c.registrar, c.released); err != nil {
				t.Fatalf("insert %s: %v", c.what, err)
			}
			registered, keyBound, err := s.PodSessionRegistered(ctx, c.pod, c.session, kOld)
			var released *oauthstore.PodSessionReleasedError
			switch {
			case c.released && (registered != "" || keyBound || !errors.As(err, &released) || !errors.Is(err, oauthstore.ErrPodSessionReleased) || released.Registrar != registrarA):
				t.Fatalf("PodSessionRegistered of %s with its own key = %q, %v; want no registrar, ErrPodSessionReleased naming %s", c.what, registered, err, registrarA)
			case !c.released && (registered != "" || keyBound || err != nil):
				t.Fatalf("PodSessionRegistered of %s with its own key = %q, %v; want no registrar and no error, as for no registration", c.what, registered, err)
			}

			stored, err := s.RegisterPodSession(ctx, registrarA, serviceends.Origin{}, registeredAccount, c.pod, c.session, c.jkt, 1)
			row := registrationRow(t, pool, c.pod, c.session)
			if holder, _ := bindingOf(t, pool, c.session); holder != registrarA {
				t.Fatalf("%s's write to %s = %+v, %v, leaving %s bound to %q; want it bound to %s: a write of a name bound to none binds it", registrarA, c.what, stored, err, c.session, holder, registrarA)
			}
			if !c.taken {
				want := fmt.Sprintf("registrar %s, key %q, generation %d, released false, live false", registrarA, kOld, high)
				if err != nil || stored.Applied || stored.JKT != kOld || stored.Generation != high || row != want {
					t.Fatalf("%s's write of generation 1 with %s to %s = %+v, %v, leaving the row %s; want it not applied, answered %s at generation %d, and the row %s: a lapsed row of the registrar's own keeps the generation rule",
						registrarA, c.jkt, c.what, stored, err, row, kOld, high, want)
				}
				return
			}
			want := fmt.Sprintf("registrar %s, key %q, generation 1, released false, live true", registrarA, c.jkt)
			fresh := time.Now().Add(oauthstore.PodSessionRetention - time.Hour)
			if err != nil || !stored.Applied || stored.JKT != c.jkt || stored.Generation != 1 || stored.ExpiresAt.Before(fresh) || stored.Replaced != kOld || row != want {
				t.Fatalf("%s's write of generation 1 with %q to %s = %+v, %v, leaving the row %s; want it applied, bound to %q at generation 1, expiring a retention from now, replacing %s, and the row %s: the row is taken whole",
					registrarA, c.jkt, c.what, stored, err, row, c.jkt, kOld, want)
			}
			if registered, keyBound, err := s.PodSessionRegistered(ctx, c.pod, c.session, kNew); registered != registrarA || keyBound != (c.jkt != "") || err != nil {
				t.Fatalf("PodSessionRegistered of %s with %s after %s's write took it = %q, key bound %t, %v; want %s with key bound %t", c.what, kNew, registrarA, registered, keyBound, err, registrarA, c.jkt != "")
			}
		})
	}
}

func TestARegistrationNamesTheBindingOnce(t *testing.T) {
	ctx := context.Background()
	s, pool := newStore(t)
	const session, pod, relaunched, podB = "implementer-g1", "pod-uid-first", "pod-uid-relaunched", "pod-uid-of-b"

	if _, err := s.RegisterPodSession(ctx, registrarA, serviceends.Origin{}, registeredAccount, pod, session, "", 0); err != nil {
		t.Fatalf("%s's first write of %s for %s: %v", registrarA, session, pod, err)
	}
	holder, since := bindingOf(t, pool, session)
	if holder != registrarA || since.IsZero() {
		t.Fatalf("after %s's first write of %s, pod_session_registrars binds it to %q since %v; want %s", registrarA, session, holder, since, registrarA)
	}
	if stored, err := s.RegisterPodSession(ctx, registrarA, serviceends.Origin{}, registeredAccount, relaunched, session, "", 0); err != nil || !stored.Applied {
		t.Fatalf("%s's write of %s for a second pod, %s = %+v, %v; want it applied", registrarA, session, relaunched, stored, err)
	}
	if got, at := bindingOf(t, pool, session); got != registrarA || !at.Equal(since) {
		t.Fatalf("after %s's write of %s for a second pod, %s is bound to %q since %v; want %s since %v, as its first write bound it", registrarA, session, session, got, at, registrarA, since)
	}

	if _, err := pool.Exec(ctx, `update oauth_pod_sessions set expires_at = now() - interval '1 minute' where session = $1`, session); err != nil {
		t.Fatalf("lapse the registrations of %s: %v", session, err)
	}
	if err := s.Sweep(ctx); err != nil {
		t.Fatalf("sweep: %v", err)
	}
	if got := registrationsOf(t, pool, session); len(got) != 0 {
		t.Fatalf("the sweep left the registrations %v of %s, want none", got, session)
	}

	_, err := s.RegisterPodSession(ctx, registrarB, serviceends.Origin{}, registeredAccount, podB, session, "", 0)
	var refused *oauthstore.PodSessionHeldError
	if !errors.As(err, &refused) || !errors.Is(err, oauthstore.ErrPodSessionHeld) || refused.Session != session || refused.Holder != registrarA {
		t.Errorf("%s's write of %s once the sweep deleted every row of it = %v; want it refused ErrPodSessionHeld naming %s as the holder of %s", registrarB, session, err, registrarA, session)
	}
	if got := registrationsOf(t, pool, session); len(got) != 0 {
		t.Errorf("oauth_pod_sessions holds %v for %s after %s's refused write, want none", got, session, registrarB)
	}
	if got, at := bindingOf(t, pool, session); got != registrarA || !at.Equal(since) {
		t.Errorf("after %s's refused write of %s, %s is bound to %q since %v; want %s since %v", registrarB, session, session, got, at, registrarA, since)
	}
}

func bindingOf(t *testing.T, pool *pgxpool.Pool, session string) (registrar string, since time.Time) {
	t.Helper()
	err := pool.QueryRow(context.Background(), `select registrar, registered_at from pod_session_registrars where session_name = $1`, session).Scan(&registrar, &since)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return "", time.Time{}
	case err != nil:
		t.Fatalf("read the binding of %s: %v", session, err)
	}
	return registrar, since
}

func registrationRow(t *testing.T, pool *pgxpool.Pool, pod, session string) string {
	t.Helper()
	var registrar, jkt string
	var generation int64
	var released, live bool
	if err := pool.QueryRow(context.Background(), `select coalesce(registrar, ''), coalesce(jkt, ''), generation, released_at is not null, expires_at > now()
		from oauth_pod_sessions where pod_uid = $1 and session = $2`, pod, session).Scan(&registrar, &jkt, &generation, &released, &live); err != nil {
		t.Fatalf("read the registration of %s for %s: %v", pod, session, err)
	}
	return fmt.Sprintf("registrar %s, key %q, generation %d, released %t, live %t", registrar, jkt, generation, released, live)
}
