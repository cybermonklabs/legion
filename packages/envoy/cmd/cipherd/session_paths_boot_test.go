package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/sessionlist"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testpool"
)

func TestTheStartRefusesSessionPathSettingsThatDoNotGoTogether(t *testing.T) {
	t.Parallel()
	const profiles, named, first, install = "BROKER_NATS_SESSION_PROFILES", "BROKER_NATS_NATIVE_SESSIONS",
		"BROKER_NATS_NEW_SESSION_PATH", "BROKER_NATS_NATIVE_INSTALL"
	one := []string{"ses_a"}
	for _, row := range []struct {
		name    string
		rules   sessionpath.Rules
		install string
		names   []string
	}{
		{"nothing set", sessionpath.Rules{}, "", nil},
		{"offered to every session", sessionpath.Rules{Offer: sessionpath.Offered}, "x 1.2", nil},
		{"offered to one session", sessionpath.Rules{Offer: sessionpath.Offered, OfferedTo: one}, "x 1.2", nil},
		{"offered, and new sessions get it", sessionpath.Rules{Offer: sessionpath.Offered, NewSessions: sessionpath.Native}, "x 1.2", nil},
		{"new sessions get legacy by name", sessionpath.Rules{NewSessions: sessionpath.Legacy}, "", nil},
		{"offered with no install line", sessionpath.Rules{Offer: sessionpath.Offered}, "", []string{profiles, install}},
		{"new sessions get what is not offered", sessionpath.Rules{NewSessions: sessionpath.Native}, "", []string{first}},
		{"new sessions get what one session is offered", sessionpath.Rules{Offer: sessionpath.Offered, OfferedTo: one, NewSessions: sessionpath.Native}, "x 1.2", []string{first}},
		{"the same with no install line", sessionpath.Rules{Offer: sessionpath.Offered, OfferedTo: one, NewSessions: sessionpath.Native}, "", []string{profiles, install, first}},
		{"a named session and no offer", sessionpath.Rules{OfferedTo: one}, "", []string{named, profiles}},
		{"a restore, with the settings of afterwards", sessionpath.Rules{Offer: sessionpath.Restoring, OfferedTo: one, NewSessions: sessionpath.Native}, "", nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			err := refuseSessionPathSettings(config.NATSSessionPaths{Rules: row.rules, Install: row.install})
			if (err != nil) != (row.names != nil) {
				t.Fatalf("the settings gave %v, want refused %v", err, row.names != nil)
			}
			for _, name := range row.names {
				if !strings.Contains(err.Error(), name) {
					t.Errorf("the refusal %q does not name %q", err, name)
				}
			}
		})
	}
}

func TestThePathAndTheListOfASignInAreWrittenTogether(t *testing.T) {
	t.Parallel()
	paths := newSessionPaths(nil, "public", config.NATSSessionPaths{}, false, nil)
	if paths.store.Writes == nil || paths.store.Writes != paths.lists.Writes {
		t.Fatalf("the paths go out with the writes in %p and the lists with those in %p, want one place for both", paths.store.Writes, paths.lists.Writes)
	}
}

func TestAPoolWithNoFreeConnectionShowsInEachFailedReadAndInTheMetrics(t *testing.T) {
	t.Parallel()
	pool, err := testpool.NewPool(t.Context(), storetest.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	var held []*pgxpool.Conn
	for range testpool.PoolConns {
		conn, err := pool.Acquire(testwait.Context(t))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(conn.Release)
		held = append(held, conn)
	}
	paths := newSessionPaths(pool, "unread", config.NATSSessionPaths{Rules: sessionpath.Rules{Offer: sessionpath.Offered}}, false, nil)
	tokens := paths.inTokens()
	reads := map[string]func(context.Context) error{
		"a token's path":       func(ctx context.Context) error { _, err := tokens.Tell(ctx, sessionpath.TokenRequest{}); return err },
		"an introspected path": func(ctx context.Context) error { _, err := tokens.Stored(ctx, sessionpath.Login{}); return err },
		"a listener's path":    func(ctx context.Context) error { _, err := tokens.Serves(ctx, sessionpath.Login{}); return err },
		"a token's list": func(ctx context.Context) error {
			_, err := tokens.ListDiffers(ctx, "ses_a", sessionlist.List{})
			return err
		},
		"a sign-in's path": func(ctx context.Context) error { _, _, err := paths.atTheHub(ctx, sessionpath.Login{}); return err },
		"a sign-in's stored path": func(ctx context.Context) error {
			_, _, err := paths.storedAtTheHub(ctx, sessionpath.Login{})
			return err
		},
		"a sign-in's list": func(ctx context.Context) error {
			_, _, err := paths.holdList(ctx, "ses_a", sessionlist.List{}, time.Minute)
			return err
		},
	}
	for name, read := range reads {
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
		err := read(ctx)
		cancel()
		var unread *sessionpath.Unread
		if !errors.As(err, &unread) || !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("%s: a pool with no free connection gave %v, want a read that ran out of time as an Unread", name, err)
			continue
		}
		if fields := unread.Fields(time.Now()); !slices.Equal(fields[4:6], []any{"pool_busy", int32(testpool.PoolConns)}) {
			t.Errorf("%s: the failed read says %v, want every connection busy", name, fields)
		}
	}

	testwait.Eventually(t, "each wait for a connection to be counted, also that of a shared write whose caller has left", func() bool {
		return pool.Stat().CanceledAcquireCount() == int64(len(reads))
	})
	held[0].Release()
	again, err := pool.Acquire(testwait.Context(t))
	if err != nil {
		t.Fatal(err)
	}
	again.Release()
	for name, login := range map[string]*pgxpool.Pool{"paths": nil, "login": pool} {
		registry := metrics.New()
		watchPathPool(registry, pool, login)
		scraped := httptest.NewRecorder()
		registry.Handler().ServeHTTP(scraped, httptest.NewRequest(http.MethodGet, "/metrics", nil))
		for sample, value := range map[string]string{
			`connections{pool="` + name + `",state="busy"}`: "3", `connections{pool="` + name + `",state="idle"}`: "1", `connections{pool="` + name + `",state="opening"}`: "0",
			`waits_total{pool="` + name + `",result="served"}`: "4", `waits_total{pool="` + name + `",result="gave_up"}`: strconv.Itoa(len(reads)),
		} {
			if line := "broker_nats_path_pool_" + sample + " " + value + "\n"; !strings.Contains(scraped.Body.String(), line) {
				t.Errorf("the metrics of the pool %s lack %q:\n%s", name, line, scraped.Body)
			}
		}
	}
}
