package oauthstore_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"authelia.com/provider/oauth2"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/serviceends"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	endedPod     = "ended-pod"
	endedAccount = "ended@example.iam.gserviceaccount.com"
)

func storeEnd(ctx context.Context, tx pgx.Tx, origin serviceends.Origin, at time.Time) error {
	end := serviceends.End{Kind: serviceends.KindPod, Record: origin.Pod, Reason: "a test ends it", By: "operator@example.com", At: at}
	if origin.Pod == "" {
		end.Kind, end.Record = serviceends.KindAccount, origin.Account
	}
	_, err := serviceends.StoreEnd(ctx, tx, end)
	return err
}

func endAt(t *testing.T, pool *pgxpool.Pool, origin serviceends.Origin, at time.Time) {
	t.Helper()
	if err := pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error { return storeEnd(t.Context(), tx, origin, at) }); err != nil {
		t.Fatalf("store the end of %+v: %v", origin, err)
	}
}

func readRequest(t *testing.T, s *oauthstore.Store, signature string) *oauth2.Request {
	t.Helper()
	request := exchangeRequest(t, s, signature)
	request.SetRequestedScopes(oauth2.Arguments{oauthwire.ScopeRead})
	request.GrantScope(oauthwire.ScopeRead)
	return request
}

func TestAStoredOriginDecidesWhetherATokenIsLive(t *testing.T) {
	t.Parallel()
	s, pool := newStore(t)
	ctx := pinIssuer(t, s, t.Context())
	cutoff := time.Now().Truncate(time.Second).Add(-10 * time.Minute)
	endAt(t, pool, serviceends.Origin{Pod: endedPod}, cutoff)
	endAt(t, pool, serviceends.Origin{Account: endedAccount}, cutoff)
	before, after := cutoff.Unix()-1, cutoff.Unix()+1
	pod := func(uid string) string { return `{"kubernetes.io":{"pod":{"uid":"` + uid + `"}}}` }
	google := func(email string, issued any) string { return fmt.Sprintf(`{"email":%q,"iat":%v}`, email, issued) }

	const none = ""
	cases := []struct {
		name          string
		origin        string
		shown         string
		signIn        bool
		live          bool
		read          oauthstore.Origin
		beforeOrigins bool
	}{
		{name: "another pod", origin: `{"pod":"other-pod"}`, live: true, read: oauthstore.Origin{Pod: "other-pod"}},
		{name: "the ended pod", origin: `{"pod":"ended-pod"}`, read: oauthstore.Origin{Pod: endedPod}},
		{name: "another account", origin: fmt.Sprintf(`{"account":"other@example.com","issued":%d}`, before), live: true, read: oauthstore.Origin{Account: "other@example.com", Issued: before}},
		{name: "the ended account before the end", origin: fmt.Sprintf(`{"account":%q,"issued":%d}`, endedAccount, before), read: oauthstore.Origin{Account: endedAccount, Issued: before}},
		{name: "the ended account at the end", origin: fmt.Sprintf(`{"account":%q,"issued":%d}`, endedAccount, cutoff.Unix()), read: oauthstore.Origin{Account: endedAccount, Issued: cutoff.Unix()}},
		{name: "the ended account after the end", origin: fmt.Sprintf(`{"account":%q,"issued":%d}`, endedAccount, after), live: true, read: oauthstore.Origin{Account: endedAccount, Issued: after}},
		{name: "an authority of its own beside the ended pod's claims", origin: `{"own":"actor_renewal"}`, shown: pod(endedPod), live: true, read: oauthstore.Origin{Own: oauthstore.OwnActorRenewal}},
		{name: "the origin and not the claims beside it", origin: `{"pod":"ended-pod"}`, shown: pod("other-pod"), read: oauthstore.Origin{Pod: endedPod}},

		{name: "an origin of null", origin: `null`},
		{name: "an origin that is a text", origin: `"other-pod"`},
		{name: "an origin that is a list", origin: `[{"pod":"other-pod"}]`},
		{name: "an empty origin", origin: `{}`},
		{name: "a pod with no uid", origin: `{"pod":""}`},
		{name: "a pod that is a number", origin: `{"pod":5}`},
		{name: "an account with no issue time", origin: `{"account":"other@example.com"}`},
		{name: "an issue time that is a text", origin: `{"account":"other@example.com","issued":"5"}`},
		{name: "an issue time that is no whole second", origin: `{"account":"other@example.com","issued":1700000000.5}`},
		{name: "an issue time that no clock holds", origin: `{"account":"other@example.com","issued":1e300}`},
		{name: "two origins", origin: `{"pod":"other-pod","own":"pane"}`},
		{name: "a pod with an issue time", origin: `{"pod":"other-pod","issued":1700000000}`},

		{name: "an older token of the ended pod", beforeOrigins: true, shown: pod(endedPod), read: oauthstore.Origin{Pod: endedPod}},
		{name: "an older token of another pod", beforeOrigins: true, shown: pod("other-pod"), live: true, read: oauthstore.Origin{Pod: "other-pod"}},
		{name: "an older token of the ended account", beforeOrigins: true, shown: google(endedAccount, before), read: oauthstore.Origin{Account: endedAccount, Issued: before}},
		{name: "an older token of the account from after the end", beforeOrigins: true, shown: google(endedAccount, after), live: true, read: oauthstore.Origin{Account: endedAccount, Issued: after}},
		{name: "an older token of the ended account with no issue time", beforeOrigins: true, shown: `{"email":"` + endedAccount + `"}`, read: oauthstore.Origin{Account: endedAccount}},
		{name: "an older token of the ended account with an issue time that does not read", beforeOrigins: true, shown: google(endedAccount, `"soon"`), read: oauthstore.Origin{Account: endedAccount}},
		{name: "an older token of another account with no issue time", beforeOrigins: true, shown: `{"email":"other@example.com"}`, live: true, read: oauthstore.Origin{Account: "other@example.com"}},
		{name: "an older sign-in of the person whose account ended", beforeOrigins: true, shown: google(endedAccount, before), signIn: true, live: true, read: oauthstore.Origin{Own: "unrecorded"}},
		{name: "an older token that names neither", beforeOrigins: true, shown: `{"sub":"the-session"}`, live: true, read: oauthstore.Origin{Own: "unrecorded"}},
	}
	for _, table := range []string{accessTokens, narrowedTokens} {
		t.Run(table, func(t *testing.T) {
			signatures := make([]string, len(cases))
			for i, c := range cases {
				signatures[i] = fmt.Sprintf("%s-%d", table, i)
				request := exchangeRequest(t, s, signatures[i])
				if table == narrowedTokens {
					request = readRequest(t, s, signatures[i])
				}
				session := request.Session.(*oauthstore.ExchangeSession)
				session.SetActorToken(map[string]any{"kubernetes.io": map[string]any{"pod": map[string]any{"uid": endedPod}}, "email": endedAccount})
				if c.shown != none {
					if err := json.Unmarshal([]byte(c.shown), &session.SubjectToken); err != nil {
						t.Fatal(err)
					}
				}
				if c.signIn {
					session.Extra[oauthwire.ClaimMachine] = "box@example.com"
				}
				if err := s.CreateAccessTokenSession(ctx, signatures[i], request); err != nil {
					t.Fatalf("%s: store the token: %v", c.name, err)
				}
				rewrite, args := `request #- '{session,origin}'`, []any{signatures[i]}
				if !c.beforeOrigins {
					rewrite, args = `jsonb_set(request, '{session,origin}', $2)`, append(args, c.origin)
				}
				if tag, err := pool.Exec(ctx, `update `+table+` set request = `+rewrite+` where signature = $1`, args...); err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("%s: rewrite the stored origin: %v, %v", c.name, tag, err)
				}
			}
			batch, err := s.GetAccessTokenSessions(ctx, signatures, func() oauth2.Session { return oauthstore.NewExchangeSession() })
			if err != nil {
				t.Fatalf("read the tokens in one batch: %v", err)
			}
			for i, c := range cases {
				t.Run(c.name, func(t *testing.T) {
					single, err := s.GetAccessTokenSession(ctx, signatures[i], oauthstore.NewExchangeSession())
					for how, got := range map[string]oauthstore.TokenSession{"alone": {Request: single, Err: err}, "in a batch": batch[i]} {
						if c.live && got.Err != nil || !c.live && !errors.Is(got.Err, oauth2.ErrInactiveToken) {
							t.Errorf("the token read %s = %v; want it live: %t", how, got.Err, c.live)
							continue
						}
						if read := got.Request.GetSession().(*oauthstore.ExchangeSession).Origin; read != c.read {
							t.Errorf("the token read %s comes from %+v, want %+v", how, read, c.read)
						}
					}
				})
			}
		})
	}
}

// olderSession is a token's session as a release that knows no origin declares it.
type olderSession struct {
	*oauth2.DefaultSession

	SubjectToken map[string]any `json:"subject_token,omitempty"`
	ActorToken   map[string]any `json:"actor_token,omitempty"`
}

func TestAnOlderReleaseReadsATokenOfThisOne(t *testing.T) {
	t.Parallel()
	s, pool := newStore(t)
	ctx := pinIssuer(t, s, t.Context())
	for table, request := range map[string]*oauth2.Request{
		accessTokens: exchangeRequest(t, s, accessTokens), narrowedTokens: readRequest(t, s, narrowedTokens),
	} {
		session := request.Session.(*oauthstore.ExchangeSession)
		session.Origin = oauthstore.Origin{Account: endedAccount, Issued: time.Now().Unix()}
		session.SubjectToken = map[string]any{"email": endedAccount, "iat": time.Now().Unix()}
		session.SetActorToken(map[string]any{"email": "other@example.com"})
		if err := s.CreateAccessTokenSession(ctx, table, request); err != nil {
			t.Fatalf("%s: store the token: %v", table, err)
		}
		var raw []byte
		var named bool
		if err := pool.QueryRow(ctx, `select request, jsonb_path_exists(request, '$.**.origin') from `+table+` where signature = $1`, table).Scan(&raw, &named); err != nil || !named {
			t.Fatalf("%s: the stored token names an origin: %t, %v", table, named, err)
		}
		read := oauth2.Request{Session: &olderSession{}}
		if err := json.Unmarshal(raw, &read); err != nil {
			t.Fatalf("%s: an older release reads the token: %v", table, err)
		}
		got, err := json.Marshal(read.Session)
		if err != nil {
			t.Fatal(err)
		}
		want, err := json.Marshal(olderSession{session.DefaultSession, session.SubjectToken, session.ActorToken})
		if err != nil {
			t.Fatal(err)
		}
		if string(got) != string(want) {
			t.Errorf("%s: an older release reads the session %s, want %s", table, got, want)
		}
	}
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
	endAt(t, pool, serviceends.Origin{Pod: endedPod}, time.Time{})
	if _, err := s.GetAccessTokenSession(ctx, "read-"+endedPod, oauthstore.NewExchangeSession()); !errors.Is(err, oauth2.ErrInactiveToken) {
		t.Errorf("a read token traded from a token of the ended pod = %v, want it inactive", err)
	}
	if _, err := s.GetAccessTokenSession(ctx, "read-other-pod", oauthstore.NewExchangeSession()); err != nil {
		t.Errorf("a read token traded from a token of another pod = %v, want it live", err)
	}
}

func TestATokenIsStoredOnlyWithTheOneAuthorityThatItComesFrom(t *testing.T) {
	t.Parallel()
	s, _ := newStore(t)
	ctx := pinIssuer(t, s, t.Context())
	for name, origin := range map[string]oauthstore.Origin{
		"none":                          {},
		"a pod and one of its own":      {Pod: "a-pod", Own: oauthstore.OwnPane},
		"a pod with an issue time":      {Pod: "a-pod", Issued: 1700000000},
		"an account and one of its own": {Account: "a@example.com", Issued: 1700000000, Own: oauthstore.OwnPane},
		"an account, no issue time":     {Account: "a@example.com"},
	} {
		for kind, request := range map[string]*oauth2.Request{"access": exchangeRequest(t, s, "access"), "read": readRequest(t, s, "read")} {
			request.Session.(*oauthstore.ExchangeSession).Origin = origin
			if err := s.CreateAccessTokenSession(ctx, kind, request); !errors.Is(err, oauthstore.ErrNoOrigin) {
				t.Errorf("store an %s token that names %s = %v, want ErrNoOrigin", kind, name, err)
			}
		}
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
		{name: "a pane's registration by a pod", from: serviceends.Origin{Pod: endedPod}, table: "pane_session_registrars",
			write: pane(serviceends.Origin{Pod: endedPod}), refusal: serviceends.ErrEnded, written: `select count(*) from oauth_pane_sessions`},
		{name: "a pane's registration by an account", from: serviceends.Origin{Account: endedAccount}, table: "pane_session_registrars",
			write: pane(serviceends.Origin{Account: endedAccount, Issued: issued}), refusal: serviceends.ErrEnded, written: `select count(*) from oauth_pane_sessions`},
		{name: "a registration by a registrar's pod", from: serviceends.Origin{Pod: endedPod}, table: "pod_session_registrars",
			write: registration(serviceends.Origin{Pod: endedPod}, "other-pod"), refusal: serviceends.ErrEnded, written: `select count(*) from oauth_pod_sessions`},
		{name: "a registration of the pod", from: serviceends.Origin{Pod: endedPod}, table: "pod_session_registrars",
			write: registration(serviceends.Origin{Pod: "registrars-pod"}, endedPod), refusal: serviceends.ErrEnded, written: `select count(*) from oauth_pod_sessions`},
		{name: "an actor's binding", from: serviceends.Origin{Pod: endedPod}, table: "oauth_actor_bindings",
			write: func(ctx context.Context, s *oauthstore.Store) error {
				_, _, err := s.RegisterActorBinding(ctx, serviceends.Origin{Pod: endedPod}, oauthstore.ActorBinding{
					Session: "pilot-session", ActorUID: "actor-uid", Generation: 1, Registrar: registrarA, Owner: "example-session",
					Thumbprint: "key-thumbprint", Person: "ada@example.com", ProjectScope: "named", Projects: []string{"ACME"},
				}, "google:pilot@example.com")
				return err
			}, refusal: serviceends.ErrEnded, written: `select count(*) from oauth_actor_bindings where ended_at is null`},
		{name: "a daemon's mint", from: serviceends.Origin{Pod: endedPod}, table: "oauth_access_tokens",
			prepare: func(t *testing.T, s *oauthstore.Store) {
				daemon := exchangeRequest(t, s, daemonToken)
				daemon.Session.(*oauthstore.ExchangeSession).Origin = oauthstore.Origin{Pod: endedPod}
				if err := s.CreateAccessTokenSession(pinIssuer(t, s, t.Context()), daemonToken, daemon); err != nil {
					t.Fatal(err)
				}
				minted = exchangeRequest(t, s, "minted")
				minted.Session.(*oauthstore.ExchangeSession).Origin = oauthstore.Origin{Pod: endedPod}
			},
			write: func(ctx context.Context, s *oauthstore.Store) error {
				ctx, err := s.BeginTX(ctx)
				if err != nil {
					return err
				}
				defer s.Rollback(ctx)
				if err := s.LockDelegationActor(ctx, daemonToken); err != nil {
					return err
				}
				if err := s.CreateAccessTokenSession(ctx, "minted", minted); err != nil {
					return err
				}
				return s.Commit(ctx)
			}, refusal: oauth2.ErrNotFound, written: `select count(*) from oauth_access_tokens where signature = 'minted'`,
			after: func(t *testing.T, s *oauthstore.Store) {
				if _, err := s.GetAccessTokenSession(t.Context(), "minted", oauthstore.NewExchangeSession()); !errors.Is(err, oauth2.ErrInactiveToken) {
					t.Errorf("the token that the daemon minted before its pod's end = %v, want it inactive", err)
				}
			}},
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
				ended <- pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error { return storeEnd(ctx, tx, w.from, time.Time{}) })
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
	t.Run("the end refuses at each level that the database gives a transaction", func(t *testing.T) {
		t.Parallel()
		each(t, func(t *testing.T, s *oauthstore.Store, pool *pgxpool.Pool, w rightWriter) {
			ctx := t.Context()
			end, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = end.Rollback(context.WithoutCancel(ctx)) }()
			if err := storeEnd(ctx, end, w.from, time.Time{}); err != nil {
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

func TestATableOfARightThatCannotBeReadIsNotAbsent(t *testing.T) {
	t.Parallel()
	_, pool := newStore(t)
	ctx := t.Context()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(ctx, `do $$ begin
		execute format('create role rights_ender_%s', pg_backend_pid());
		execute format('grant usage on schema %I to rights_ender_%s', current_schema(), pg_backend_pid());
		execute format('grant rights_ender_%s to current_user', pg_backend_pid());
		execute format('set local role rights_ender_%s', pg_backend_pid()); end $$`); err != nil {
		t.Fatal(err)
	}
	absent, err := oauthstore.AbsentRights(ctx, tx)
	if err != nil || len(absent) != 0 {
		t.Errorf("a role that may read no table is told that %q are absent (%v), want none: the command would leave their rights live", absent, err)
	}
	var pgErr *pgconn.PgError
	if _, err := tx.Exec(ctx, `lock table oauth_pane_sessions in exclusive mode`); !errors.As(err, &pgErr) || pgErr.Code != "42501" {
		t.Errorf("the lock of a table that the role may not read = %v, want a refusal for its privilege, or this test measures nothing", err)
	}
}
