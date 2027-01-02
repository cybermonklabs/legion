//go:build multiprocess && testhooks

package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/natscred"
	"github.com/cybermonklabs/legion/packages/envoy/testnatscallout"
)

const (
	renewalAccount   = "system:serviceaccount:dispatch:dispatch"
	renewalTokenLife = natscred.ServiceLoginRenewBefore*10/7 + 9*time.Second
	renewalsEach     = 2
	renewalRoundTrip = 20 * time.Millisecond
)

func startRenewingHub(t *testing.T) (hub *testnatscallout.Hub, tokenFile string) {
	t.Helper()
	tokenFile = filepath.Join(t.TempDir(), "dispatch.token")
	encode := base64.RawURLEncoding
	issue := func() error {
		now := time.Now()
		payload, err := json.Marshal(map[string]any{"sub": renewalAccount, "iat": now.Unix(), "exp": now.Add(renewalTokenLife).Unix()})
		if err != nil {
			return err
		}
		raw := encode.EncodeToString([]byte(`{"alg":"none"}`)) + "." + encode.EncodeToString(payload) + ".unsigned"
		if err := os.WriteFile(tokenFile+".next", []byte(raw), 0o600); err != nil {
			return err
		}
		return os.Rename(tokenFile+".next", tokenFile)
	}
	if err := issue(); err != nil {
		t.Fatalf("issue the servers' first token: %v", err)
	}
	ctx, stop := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		for {
			select {
			case <-ctx.Done():
				return
			case <-time.After(time.Second):
			}
			if err := issue(); err != nil {
				t.Errorf("issue the servers' next token: %v", err)
				return
			}
		}
	}()
	t.Cleanup(func() {
		stop()
		<-stopped
	})
	hub = testnatscallout.Start(t, "dispatch/example-dispatch/*="+renewalAccount,
		func(_ context.Context, raw string) (string, bool, time.Time, time.Time, error) {
			expiry, err := natscred.ExpiryOf(raw)
			if err != nil {
				return "", false, time.Time{}, time.Time{}, err
			}
			return renewalAccount, false, expiry.Add(-renewalTokenLife), expiry, nil
		})
	provisionCalloutHub(t, hub)
	return hub, tokenFile
}

func openedPostgresAwareness(t *testing.T, notification string) (members map[string]any) {
	t.Helper()
	openPostgresAwareness(t, notification, &members)
	return members
}

func TestServersThatRenewTheirBusLoginSendNoCursorOnPostgres(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	hub, tokenFile := startRenewingHub(t)
	pair := &dispatchPair{database: storetest.Open(t), nats: hub.URL(), proxies: map[*dispatchProcess]*testnats.Proxy{}}
	listener := observePostgresAwareness(t, pair)
	start := func() *dispatchProcess {
		proxy := testnats.StartProxy(t, hub.URL())
		proxy.SetLatency(renewalRoundTrip)
		return startDispatchProcessWith(t, pair.databaseURL(t), dispatchOptions{
			NATSURL: proxy.URL(), SkipProvision: true, SigningKey: multiprocessSigningKey, SettleDelay: time.Hour,
			Env: map[string]string{natscred.ServiceTokenFileEnvVar: tokenFile},
		})
	}
	pair.a, pair.b = start(), start()
	renewals := func(process *dispatchProcess) int {
		return len(process.linesMatching(logLine("envoy nats reconnected", "name", "dispatch-rooms")))
	}
	project := uniqueProjectKey(t, "RNEW")
	pair.a.createProject(t, project, "A bus login that renews")
	_, artifactID := pair.a.createIssueIn(t, project, "Cursors over a renewal", outageText)
	alice := openOutageBrowser(t, pair.a, "alice", aliceAwarenessClient, artifactID)
	bob := openOutageBrowser(t, pair.b, "bob", bobAwarenessClient, artifactID)
	requireCursorCrosses(t, alice, bob, 1)
	requireCursorCrosses(t, bob, alice, 1)
	for _, sent := range postgresAwarenessBefore(t, pair, listener, `{"renewal_test_barrier":"started"}`) {
		t.Logf("as the servers started, one sent on Postgres: %v", openedPostgresAwareness(t, sent))
	}

	renewedA, renewedB := renewals(pair.a), renewals(pair.b)
	moves, longest := 0, time.Duration(0)
	testwait.Until(t, fmt.Sprintf("each server to renew its bus login %d times", renewalsEach), func() (string, bool) {
		moves++
		for _, crossing := range [][2]*outageBrowser{{alice, bob}, {bob, alice}} {
			moved := time.Now()
			requireCursorCrosses(t, crossing[0], crossing[1], moves+1)
			longest = max(longest, time.Since(moved))
		}
		a, b := renewals(pair.a)-renewedA, renewals(pair.b)-renewedB
		return fmt.Sprintf("A renewed %d times, B %d", a, b), a >= renewalsEach && b >= renewalsEach
	})
	t.Logf("each cursor moved %d times over the renewals, and the longest way to the other server took %s", moves, longest.Round(time.Millisecond))
	if sent := postgresAwarenessBefore(t, pair, listener, `{"renewal_test_barrier":"renewed"}`); len(sent) != 0 {
		t.Fatalf("over %d renewals of each server's bus login, the servers sent %d messages on Postgres, want none; the first: %v", renewalsEach, len(sent), openedPostgresAwareness(t, sent[0]))
	}
}
