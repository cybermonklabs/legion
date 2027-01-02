package oauthstore_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"authelia.com/provider/oauth2"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/serviceends"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/storetest"
)

const (
	endedPod     = "ended-pod"
	endedAccount = "ended@example.iam.gserviceaccount.com"
)

func storeEnd(ctx context.Context, tx pgx.Tx, origin serviceends.Origin) error {
	end := serviceends.End{Kind: serviceends.KindPod, Record: origin.Pod, Reason: "a test ends it", By: "operator@example.com"}
	if origin.Pod == "" {
		end.Kind, end.Record = serviceends.KindAccount, origin.Account
	}
	if err := serviceends.LockEnd(ctx, tx, end.Kind, end.Record); err != nil {
		return err
	}
	_, err := serviceends.StoreEnd(ctx, tx, end)
	return err
}

func readRequest(t *testing.T, s *oauthstore.Store, signature string) *oauth2.Request {
	t.Helper()
	request := exchangeRequest(t, s, signature)
	request.SetRequestedScopes(oauth2.Arguments{oauthwire.ScopeRead})
	request.GrantScope(oauthwire.ScopeRead)
	return request
}

func TestAReadTokenEndsWithTheTokenThatItWasTradedFrom(t *testing.T) {
	t.Parallel()
	s, pool := newStore(t)
	ctx := pinIssuer(t, s, t.Context())
	for _, uid := range []string{endedPod, "other-pod"} {
		subject := exchangeRequest(t, s, "subject-"+uid)
		subject.Session.(*oauthstore.ExchangeSession).Origin = oauthstore.Origin{Pod: uid}
		if err := s.CreateAccessTokenSession(ctx, "subject-"+uid, subject); err != nil {
			t.Fatal(err)
		}
		read := readRequest(t, s, "read-"+uid)
		read.Session.(*oauthstore.ExchangeSession).SubjectSignature = "subject-" + uid
		if err := s.CreateAccessTokenSession(ctx, "read-"+uid, read); err != nil {
			t.Fatal(err)
		}
	}
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error { return storeEnd(ctx, tx, serviceends.Origin{Pod: endedPod}) }); err != nil {
		t.Fatalf("store the end of the pod: %v", err)
	}
	if _, err := s.GetAccessTokenSession(ctx, "read-"+endedPod, oauthstore.NewExchangeSession()); !errors.Is(err, oauth2.ErrInactiveToken) {
		t.Errorf("a read token traded from a token of the ended pod = %v, want it inactive", err)
	}
	if _, err := s.GetAccessTokenSession(ctx, "read-other-pod", oauthstore.NewExchangeSession()); err != nil {
		t.Errorf("a read token traded from a token of another pod = %v, want it live", err)
	}
}

type rightWriter struct {
	name    string
	from    serviceends.Origin
	table   string
	prepare func(t *testing.T, s *oauthstore.Store)
	write   func(ctx context.Context, s *oauthstore.Store) error
	refusal error
	written string
	after   func(t *testing.T, s *oauthstore.Store)
}

const mintedTokens = `select count(*) from oauth_access_tokens where signature = 'minted'`

func mintedBy(t *testing.T, s *oauthstore.Store) *oauth2.Request {
	t.Helper()
	minted := exchangeRequest(t, s, "minted")
	minted.Session.(*oauthstore.ExchangeSession).Origin = oauthstore.Origin{Pod: endedPod}
	return minted
}

func mintedIsInactive(t *testing.T, s *oauthstore.Store) {
	t.Helper()
	if _, err := s.GetAccessTokenSession(t.Context(), "minted", oauthstore.NewExchangeSession()); !errors.Is(err, oauth2.ErrInactiveToken) {
		t.Errorf("the token that was stored before its pod's end = %v, want it inactive", err)
	}
}

func inOneTransaction(ctx context.Context, s *oauthstore.Store, write func(ctx context.Context) error) error {
	ctx, err := s.BeginTX(ctx)
	if err != nil {
		return err
	}
	defer s.Rollback(ctx)
	if err := write(ctx); err != nil {
		return err
	}
	return s.Commit(ctx)
}

func rightWriters() []rightWriter {
	issued := time.Now().Add(-time.Minute)
	pane := func(from serviceends.Origin) func(ctx context.Context, s *oauthstore.Store) error {
		return func(ctx context.Context, s *oauthstore.Store) error {
			_, err := s.RegisterPaneSession(ctx, oauthstore.PaneRegistrant{Origin: from, Machine: "google:box@example.com", Person: "ada@example.com"}, "a-pane", "key", 1)
			return err
		}
	}
	registration := func(from serviceends.Origin, pod string) func(ctx context.Context, s *oauthstore.Store) error {
		return func(ctx context.Context, s *oauthstore.Store) error {
			_, err := s.RegisterPodSession(ctx, registrarA, from, registeredAccount, pod, "a-session", "key", 1)
			return err
		}
	}
	const daemonToken = "daemon-token"
	var minted *oauth2.Request
	return []rightWriter{
		{name: "a pane's registration by an account", from: serviceends.Origin{Account: endedAccount}, table: "pane_session_registrars",
			write: pane(serviceends.Origin{Account: endedAccount, Issued: issued}), refusal: serviceends.ErrEnded, written: `select count(*) from oauth_pane_sessions`},
		{name: "a registration of the pod", from: serviceends.Origin{Pod: endedPod}, table: "pod_session_registrars",
			write: registration(serviceends.Origin{Pod: "registrars-pod"}, endedPod), refusal: serviceends.ErrEnded, written: `select count(*) from oauth_pod_sessions`},
		{name: "a trade's token", from: serviceends.Origin{Pod: endedPod}, table: "oauth_access_tokens",
			prepare: func(t *testing.T, s *oauthstore.Store) { minted = mintedBy(t, s) },
			write: func(ctx context.Context, s *oauthstore.Store) error {
				return inOneTransaction(ctx, s, func(ctx context.Context) error {
					if err := s.Admit(ctx, serviceends.Origin{Pod: endedPod}); err != nil {
						return err
					}
					return s.CreateAccessTokenSession(ctx, "minted", minted)
				})
			}, refusal: serviceends.ErrEnded, written: mintedTokens, after: mintedIsInactive},
		{name: "a daemon's mint", from: serviceends.Origin{Pod: endedPod}, table: "oauth_access_tokens",
			prepare: func(t *testing.T, s *oauthstore.Store) {
				daemon := exchangeRequest(t, s, daemonToken)
				daemon.Session.(*oauthstore.ExchangeSession).Origin = oauthstore.Origin{Pod: endedPod}
				if err := s.CreateAccessTokenSession(pinIssuer(t, s, t.Context()), daemonToken, daemon); err != nil {
					t.Fatal(err)
				}
				minted = mintedBy(t, s)
			},
			write: func(ctx context.Context, s *oauthstore.Store) error {
				return inOneTransaction(ctx, s, func(ctx context.Context) error {
					if err := s.LockDelegationActor(ctx, daemonToken); err != nil {
						return err
					}
					return s.CreateAccessTokenSession(ctx, "minted", minted)
				})
			}, refusal: oauth2.ErrNotFound, written: mintedTokens, after: mintedIsInactive},
	}
}

func awaitBehind(t *testing.T, pool *pgxpool.Pool, holder pgx.Tx, waiters int, call string, answered <-chan error) {
	t.Helper()
	pid := holder.Conn().PgConn().PID()
	testwait.UntilBeforeAnswer(t, "it waits for the lock of the transaction before it", call, answered, func() ([]int32, bool) {
		waiting := storetest.LockWaitersBehind(t, pool, pid)
		return waiting, len(waiting) >= waiters
	})
}

func TestARegistrationThatAnEndOvertakesStoresNoKey(t *testing.T) {
	t.Parallel()
	byPod, byAccount := serviceends.Origin{Pod: endedPod}, serviceends.Origin{Account: endedAccount, Issued: time.Now().Add(-time.Minute)}
	for _, row := range []struct {
		name, table string
		end         serviceends.End
		register    func(ctx context.Context, s *oauthstore.Store, jkt string, generation int64) error
	}{
		{"of a pane, by an account", "oauth_pane_sessions", serviceends.End{Kind: serviceends.KindAccount, Record: endedAccount},
			func(ctx context.Context, s *oauthstore.Store, jkt string, generation int64) error {
				_, err := s.RegisterPaneSession(ctx, oauthstore.PaneRegistrant{Origin: byAccount, Machine: "google:box@example.com", Person: "ada@example.com"}, "a-pane", jkt, generation)
				return err
			}},
		{"of a pod, by another pod", "oauth_pod_sessions", serviceends.End{Kind: serviceends.KindPod, Record: endedPod},
			func(ctx context.Context, s *oauthstore.Store, jkt string, generation int64) error {
				_, err := s.RegisterPodSession(ctx, registrarA, byPod, registeredAccount, "a-pod-that-goes-on", "a-session", jkt, generation)
				return err
			}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s, pool := newStore(t)
			ctx := t.Context()
			if err := row.register(ctx, s, "key-before-the-end", 1); err != nil {
				t.Fatal(err)
			}
			holder, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = holder.Rollback(context.WithoutCancel(ctx)) }()
			if _, err := holder.Exec(ctx, `lock table `+row.table+` in exclusive mode`); err != nil {
				t.Fatal(err)
			}
			wrote := make(chan error, 1)
			go func() { wrote <- row.register(ctx, s, "key-after-the-end", 2) }()
			awaitBehind(t, pool, holder, 1, "the registration", wrote)
			row.end.Reason, row.end.By = "a test ends it", "operator@example.com"
			if _, err := serviceends.StoreEnd(ctx, pool, row.end); err != nil {
				t.Fatal(err)
			}
			if err := holder.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "the registration", wrote); !errors.Is(err, serviceends.ErrEnded) {
				t.Errorf("the registration that waited while the end was stored = %v, want %v", err, serviceends.ErrEnded)
			}
			var jkt string
			if err := pool.QueryRow(ctx, `select jkt from `+row.table).Scan(&jkt); err != nil || jkt != "key-before-the-end" {
				t.Errorf("the session answers to %q, %v; want the key from before the end", jkt, err)
			}
		})
	}
}

func TestNoRightEscapesAnEnd(t *testing.T) {
	t.Parallel()
	each := func(t *testing.T, run func(t *testing.T, s *oauthstore.Store, pool *pgxpool.Pool, w rightWriter)) {
		for i, w := range rightWriters() {
			t.Run(strings.ReplaceAll(w.name, "'", ""), func(t *testing.T) {
				t.Parallel()
				s, pool := newStore(t)
				w := rightWriters()[i]
				if w.prepare != nil {
					w.prepare(t, s)
				}
				run(t, s, pool, w)
			})
		}
	}
	count := func(t *testing.T, pool *pgxpool.Pool, w rightWriter) (rows int) {
		t.Helper()
		if err := pool.QueryRow(t.Context(), w.written).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		return rows
	}
	t.Run("the end waits for", func(t *testing.T) {
		t.Parallel()
		each(t, func(t *testing.T, s *oauthstore.Store, pool *pgxpool.Pool, w rightWriter) {
			ctx := t.Context()
			holder, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = holder.Rollback(context.WithoutCancel(ctx)) }()
			if _, err := holder.Exec(ctx, `lock table `+w.table+` in exclusive mode`); err != nil {
				t.Fatal(err)
			}
			wrote, ended := make(chan error, 1), make(chan error, 1)
			writing := pinIssuer(t, s, ctx)
			go func() { wrote <- w.write(writing, s) }()
			awaitBehind(t, pool, holder, 1, "the write", wrote)
			go func() {
				ended <- pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error { return storeEnd(ctx, tx, w.from) })
			}()
			awaitBehind(t, pool, holder, 2, "the end", ended)
			if err := holder.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "the write", wrote); err != nil {
				t.Fatalf("the write that came before the end = %v", err)
			}
			if err := testwait.Receive(t, "the end", ended); err != nil {
				t.Fatalf("the end that came after the write = %v", err)
			}
			if rows := count(t, pool, w); rows != 1 {
				t.Errorf("the write that came before the end left %d rows, want 1", rows)
			}
			if w.after != nil {
				w.after(t, s)
			}
		})
	})
	t.Run("the end refuses", func(t *testing.T) {
		t.Parallel()
		each(t, func(t *testing.T, s *oauthstore.Store, pool *pgxpool.Pool, w rightWriter) {
			ctx := t.Context()
			end, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = end.Rollback(context.WithoutCancel(ctx)) }()
			if err := storeEnd(ctx, end, w.from); err != nil {
				t.Fatal(err)
			}
			other := oauthstore.New(storetest.RepeatableReadByDefault(t, &store.Store{Pool: pool}))
			wrote := make(chan error, 1)
			writing := pinIssuer(t, other, ctx)
			go func() { wrote <- w.write(writing, other) }()
			awaitBehind(t, pool, end, 1, "the write", wrote)
			if err := end.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "the write", wrote); !errors.Is(err, w.refusal) {
				t.Errorf("the write that waited for the end = %v, want %v", err, w.refusal)
			}
			if rows := count(t, pool, w); rows != 0 {
				t.Errorf("the write that the end refused left %d rows, want none", rows)
			}
		})
	})
}
