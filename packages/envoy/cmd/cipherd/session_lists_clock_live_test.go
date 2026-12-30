//go:build unix

package main

import (
	"context"
	"crypto/ecdsa"
	"errors"
	"net/url"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/accesswire"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/cipher/natscallout"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/sessionlist"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/login/people"
	"github.com/sjawhar/envoy/internal/login/people/rights"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/testpool"
)

type movedClock struct {
	clock.Clock
	ahead time.Duration
}

type movedTimer struct {
	clock.Timer
	ahead time.Duration
}

func (c movedClock) Now() time.Time { return c.Clock.Now().Add(c.ahead) }

func (c movedClock) NewTimer(d time.Duration) clock.Timer {
	return movedTimer{c.Clock.NewTimer(d), c.ahead}
}

func (c movedClock) NewTimerAt(at time.Time) clock.Timer {
	return movedTimer{c.Clock.NewTimerAt(at.Add(-c.ahead)), c.ahead}
}

func (c movedClock) AfterFunc(d time.Duration, f func()) clock.Timer {
	return movedTimer{c.Clock.AfterFunc(d, f), c.ahead}
}

func (c movedClock) WithDeadline(ctx context.Context, at time.Time) (context.Context, context.CancelFunc) {
	return c.Clock.WithDeadline(ctx, at.Add(-c.ahead))
}

func (c movedClock) WithDeadlineCause(ctx context.Context, at time.Time, cause error) (context.Context, context.CancelFunc) {
	return c.Clock.WithDeadlineCause(ctx, at.Add(-c.ahead), cause)
}

func (t movedTimer) ResetAt(at time.Time) bool { return t.Timer.ResetAt(at.Add(-t.ahead)) }

type movedStand struct {
	*pathStand
	clock  movedClock
	pool   *pgxpool.Pool
	schema string
	seeds  string
	paths  sessionPaths
	proof  *ecdsa.PrivateKey
	unread atomic.Int64
}

func newMovedStand(t *testing.T, ahead time.Duration, observers ...testnats.StaticUser) *movedStand {
	t.Helper()
	databaseURL := storetest.URL(t)
	address, err := url.Parse(databaseURL)
	if err != nil {
		t.Fatal("the test database's URL does not parse")
	}
	pool, err := testpool.NewPool(t.Context(), databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	keys, seeds := testnats.NewCalloutKeys(t), t.TempDir()
	if err := keys.WriteSeeds(seeds); err != nil {
		t.Fatal(err)
	}
	server, hub := testnats.StartWithCalloutServer(t, keys, observers...)
	schema := address.Query().Get("search_path")
	return &movedStand{
		pathStand: &pathStand{server: server, hub: hub, databaseURL: databaseURL, keys: keys},
		clock:     movedClock{clock.Real(), ahead}, pool: pool, schema: schema, seeds: seeds, proof: proofKey(t),
		paths: newSessionPaths(pool, schema, config.NATSSessionPaths{
			Rules: sessionpath.Rules{Offer: sessionpath.Offered, NewSessions: sessionpath.Native}, Install: pathInstall}, false, nil),
	}
}

func (s *movedStand) answer(t *testing.T, session, project string, lasts time.Duration) oauthwire.Introspection {
	t.Helper()
	thumbprint, err := proof.Thumbprint(&s.proof.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	return oauthwire.Introspection{Active: true, Session: session, Person: person, ClientID: oauthwire.ExchangeClientID,
		ProjectScope: oauthwire.ProjectScopeNamed, Projects: []string{project}, Thumbprint: thumbprint,
		ExpiresAt: s.clock.Now().Add(lasts).Unix(), ValidFor: new(int64(8)),
		Path: oauthwire.SessionPath{Path: "native", Programs: []string{"legacy", "native"}}}
}

func (s *movedStand) serve(t *testing.T, answers map[string]oauthwire.Introspection, deps natscallout.Deps, services ...config.NATSService) {
	t.Helper()
	protected, err := natsgrant.NewProtectedConsumers([]string{"FIXTURE"}, []string{"example-hub"})
	if err != nil {
		t.Fatal(err)
	}
	deps.Now, deps.NativeGrant = s.clock.Now, natsgrant.Session
	deps.Introspect = func(_ context.Context, token string) (oauthwire.Introspection, error) { return answers[token], nil }
	deps.Paths = func(ctx context.Context, login sessionpath.Login) (sessionpath.Admission, *sessionpath.Refused, error) {
		admission, refused, err := s.paths.atTheHub(ctx, login)
		if err != nil {
			s.unread.Add(1)
		}
		return admission, refused, err
	}
	deps.Lists = func(ctx context.Context, session string, list sessionlist.List, lasts time.Duration) (string, []string, error) {
		id, differs, err := s.paths.lists.Hold(ctx, session, list, lasts)
		if err != nil {
			s.unread.Add(1)
		}
		return id, differs, err
	}
	service, err := natscallout.Start(t.Context(), natscallout.Settings{
		URLs: []string{s.hub}, SeedFile: filepath.Join(s.seeds, "service.seed"), IssuerSeedFile: filepath.Join(s.seeds, "issuer.seed"),
		XKeySeedFile: filepath.Join(s.seeds, "xkey.seed"), Protected: protected, Services: services,
	}, deps)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(service.Close)
	if err := service.Ready(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
}

func (s *movedStand) signIn(t *testing.T, token string) (*nats.Conn, error) {
	t.Helper()
	sign := func(nonce []byte) ([]byte, error) {
		signed, err := cipherclient.ConnectionProofAt(s.proof, token, string(nonce), s.clock.Now())
		return []byte(signed), err
	}
	var conn *nats.Conn
	var err error
	testwait.WithinPolling(t, time.Minute, pathAskEvery, "a sign-in whose path and list are in time", func() bool {
		before, began := s.unread.Load(), time.Now()
		conn, err = nats.Connect(s.hub, nats.UserJWT(func() (string, error) { return "-", nil }, sign), nats.Token(token),
			nats.Timeout(10*time.Second), nats.NoReconnect())
		return err == nil || s.unread.Load() == before || time.Since(began) < hubPathLimit
	})
	if err == nil {
		t.Cleanup(conn.Close)
	}
	return conn, err
}

func TestAListEndsWithItsLoginWhateverTheAuthServicesClockSays(t *testing.T) {
	t.Parallel()
	const (
		session             = "ses_with_a_moved_clock"
		tokenLasts, reserve = 3 * time.Minute, 2 * time.Minute
	)
	for name, ahead := range map[string]time.Duration{"5 minutes ahead": 5 * time.Minute, "5 minutes behind": -5 * time.Minute} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := newMovedStand(t, ahead)
			s.serve(t, map[string]oauthwire.Introspection{
				"first": s.answer(t, session, project, tokenLasts), "other": s.answer(t, session, otherProject, tokenLasts),
			}, natscallout.Deps{})

			db := connectTo(t, s.databaseURL)
			if _, err := s.signIn(t, "first"); err != nil {
				t.Fatalf("the first login was refused: %v", err)
			}
			moveListsEnd(t, db, session, -tokenLasts)
			if _, err := s.signIn(t, "other"); !errors.Is(err, nats.ErrAuthorization) {
				t.Errorf("another list in the reserve after the first login ended with %v, want the hub's refusal", err)
			}
			moveListsEnd(t, db, session, -reserve)
			if _, err := s.signIn(t, "other"); err != nil {
				t.Errorf("another list after the first login and the reserve was refused: %v", err)
			}
		})
	}
}

func ageContact(t *testing.T, pool *pgxpool.Pool, left time.Duration) (ends time.Time) {
	t.Helper()
	if err := pool.QueryRow(t.Context(), `update dispatch_access_state
		set contact_at = clock_timestamp() - interval '600 seconds' + $1::interval
		returning contact_at + interval '600 seconds'`, left).Scan(&ends); err != nil {
		t.Fatal(err)
	}
	return ends
}

func TestADependentLoginEndsWithTheContactWhateverTheAuthServicesClockSays(t *testing.T) {
	t.Parallel()
	const tokenLasts, contactLeft = time.Minute, 10 * time.Second
	for name, ahead := range map[string]time.Duration{"2-minutes-behind": -2 * time.Minute, "in-time": 0, "2-minutes-ahead": 2 * time.Minute} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			wire := newLoginWire(t)
			s := newMovedStand(t, ahead, wire.user)
			wire.listen(t, s.hub)
			source := newDispatchSource(t, s.pool, s.schema)
			source.applyProjects(t, 10, []accesswire.Project{
				{Key: project, State: accesswire.Private, Named: []string{person}}, {Key: otherProject, State: accesswire.Public},
			})
			access := &people.Access{Keys: source.keys}
			s.paths.store.Access, s.paths.lists.Access = access, access
			platform := identity.Account{Kind: kubernetes.Kind, Address: cutReader}
			s.serve(t, map[string]oauthwire.Introspection{
				"private": s.answer(t, "ses_private", project, tokenLasts), "public": s.answer(t, "ses_public", otherProject, tokenLasts),
			}, natscallout.Deps{
				Clock: s.clock, EachMember: true,
				Member: func(context.Context, string) (rights.Member, error) { return rights.MemberFull, nil },
				ServiceToken: func(context.Context, string) (identity.Caller, error) {
					return identity.Caller{Account: platform, IssuedAt: s.clock.Now(), Expiry: s.clock.Now().Add(tokenLasts)}, nil
				},
			}, config.NATSService{Kind: config.NATSJSRead, Account: platform, AllProjects: true})

			ends := ageContact(t, s.pool, contactLeft)
			private, err := s.signIn(t, "private")
			if err != nil {
				t.Fatalf("a private project was refused %s before the contact's end: %v", contactLeft, err)
			}
			public, err := s.signIn(t, "public")
			if err != nil {
				t.Fatalf("a public project was refused %s before the contact's end: %v", contactLeft, err)
			}
			service := requireServiceIn(t, s.hub, "a-platform-token", "a platform service")
			if signed := wire.login(t, s.pathStand, "ses_private", 1); signed.ends.After(ends.Add(-time.Second)) {
				t.Fatalf("the login with a private project is signed until %s, want a second before the contact's end, %s", signed.ends, ends)
			}
			if signed := wire.login(t, s.pathStand, "ses_public", 1); signed.ends.Sub(signed.asked) < tokenLasts/2 {
				t.Errorf("the login with a public project is signed for %s, want what is left of its token's %s", signed.ends.Sub(signed.asked), tokenLasts)
			}
			ended := s.ended(t, clientID(t, private))
			if early := ends.Sub(*ended.Stop); ended.Reason != "Authentication Expired" || early < 0 || early > 5*time.Second {
				t.Errorf("the hub ended the login with a private project %s before the contact's end for %q, want its expiry in the last 5 seconds", early, ended.Reason)
			} else {
				t.Logf("the hub ended the login with a private project %s before the contact's end", early)
			}

			awaitTime(t, ends)
			if _, err := s.signIn(t, "private"); !errors.Is(err, nats.ErrAuthorization) {
				t.Errorf("a private project after the contact's end ended with %v, want the hub's refusal", err)
			}
			if _, err := s.signIn(t, "public"); err != nil {
				t.Errorf("a public project after the contact's end was refused: %v", err)
			}
			for whose, conn := range map[string]*nats.Conn{"a public project": public, "a platform service": service} {
				if err := conn.FlushTimeout(5 * time.Second); err != nil {
					t.Errorf("the login of %s ended with the contact: %v", whose, err)
				}
			}
		})
	}
}
