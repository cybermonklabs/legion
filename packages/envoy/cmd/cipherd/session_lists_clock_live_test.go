//go:build unix

package main

import (
	"context"
	"errors"
	"net/url"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/config"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/natscallout"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/sessionlist"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/sessionpath"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipherclient"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
	"github.com/cybermonklabs/legion/packages/envoy/testpool"
)

func TestAListEndsWithItsLoginWhateverTheAuthServicesClockSays(t *testing.T) {
	t.Parallel()
	const (
		session             = "ses_with_a_moved_clock"
		tokenLasts, reserve = 3 * time.Minute, 2 * time.Minute
	)
	for name, ahead := range map[string]time.Duration{"5 minutes ahead": 5 * time.Minute, "5 minutes behind": -5 * time.Minute} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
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
			paths := newSessionPaths(pool, address.Query().Get("search_path"), config.NATSSessionPaths{
				Rules: sessionpath.Rules{Offer: sessionpath.Offered, NewSessions: sessionpath.Native}, Install: pathInstall}, false, nil)

			keys, seeds := testnats.NewCalloutKeys(t), t.TempDir()
			if err := keys.WriteSeeds(seeds); err != nil {
				t.Fatal(err)
			}
			hub := testnats.StartWithCallout(t, keys)
			protected, err := natsgrant.NewProtectedConsumers([]string{"FIXTURE"}, []string{"example-hub"})
			if err != nil {
				t.Fatal(err)
			}
			key := proofKey(t)
			thumbprint, err := proof.Thumbprint(&key.PublicKey)
			if err != nil {
				t.Fatal(err)
			}
			moved := func() time.Time { return time.Now().Add(ahead) }
			answers := map[string]oauthwire.Introspection{}
			for token, key := range map[string]string{"first": project, "other": otherProject} {
				authority, err := native.EncodeTokenAnswer(native.TokenAnswer{Scope: oauthwire.ProjectScopeNamed, Projects: []string{key}, OnBehalfOf: "person:" + person})
				if err != nil {
					t.Fatal(err)
				}
				answers[token] = oauthwire.Introspection{Active: true, Session: session, Person: person, ClientID: oauthwire.ExchangeClientID,
					ProjectScope: oauthwire.ProjectScopeNamed, Projects: []string{key}, Thumbprint: thumbprint,
					ExpiresAt: moved().Add(tokenLasts).Unix(), ValidFor: new(int64(8)), Authority: authority,
					Path: oauthwire.SessionPath{Path: "native", Programs: []string{"legacy", "native"}}}
			}
			var unread atomic.Int64
			service, err := natscallout.Start(t.Context(), natscallout.Settings{
				URLs: []string{hub}, SeedFile: filepath.Join(seeds, "service.seed"), IssuerSeedFile: filepath.Join(seeds, "issuer.seed"),
				XKeySeedFile: filepath.Join(seeds, "xkey.seed"), Protected: protected,
			}, natscallout.Deps{
				Introspect: func(_ context.Context, token string) (oauthwire.Introspection, error) { return answers[token], nil },
				Paths: func(ctx context.Context, login sessionpath.Login) (sessionpath.Admission, *sessionpath.Refused, error) {
					admission, refused, err := paths.atTheHub(ctx, login)
					if err != nil {
						unread.Add(1)
					}
					return admission, refused, err
				},
				Lists: func(ctx context.Context, session string, list sessionlist.List, lasts time.Duration) (string, []string, error) {
					id, differs, err := paths.lists.Hold(ctx, session, list, lasts)
					if err != nil {
						unread.Add(1)
					}
					return id, differs, err
				},
				NativeGrant: natsgrant.NativeSession, Now: moved,
			})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(service.Close)
			if err := service.Ready(testwait.Context(t)); err != nil {
				t.Fatal(err)
			}
			signInOnce := func(token string) error {
				sign := func(nonce []byte) ([]byte, error) {
					signed, err := cipherclient.ConnectionProofAt(key, token, string(nonce), moved())
					return []byte(signed), err
				}
				conn, err := nats.Connect(hub, nats.UserJWT(func() (string, error) { return "-", nil }, sign), nats.Token(token),
					nats.Timeout(10*time.Second), nats.NoReconnect())
				if err == nil {
					t.Cleanup(conn.Close)
				}
				return err
			}
			signIn := func(token string) error {
				var err error
				testwait.WithinPolling(t, time.Minute, pathAskEvery, "a sign-in whose path and list are in time", func() bool {
					before, began := unread.Load(), time.Now()
					err = signInOnce(token)
					return unread.Load() == before || time.Since(began) < hubPathLimit
				})
				return err
			}

			db := connectTo(t, databaseURL)
			if err := signIn("first"); err != nil {
				t.Fatalf("the first login was refused: %v", err)
			}
			moveListsEnd(t, db, session, -tokenLasts)
			if err := signIn("other"); !errors.Is(err, nats.ErrAuthorization) {
				t.Errorf("another list in the reserve after the first login ended with %v, want the hub's refusal", err)
			}
			moveListsEnd(t, db, session, -reserve)
			if err := signIn("other"); err != nil {
				t.Errorf("another list after the first login and the reserve was refused: %v", err)
			}
		})
	}
}
