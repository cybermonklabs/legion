package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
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

func TestTheStartRefusesToEndTheOldPathWithoutNativeForNewSessions(t *testing.T) {
	t.Parallel()
	const profiles, first, named = "BROKER_NATS_SESSION_PROFILES", "BROKER_NATS_NEW_SESSION_PATH", "BROKER_NATS_NATIVE_SESSIONS"
	settings := config.NATSSessionPaths{Rules: sessionpath.Rules{Offer: sessionpath.Offered, NewSessions: sessionpath.Native}, Install: "x 1.2", EndsOldPath: true}
	if err := refuseSessionPathSettings(settings); err != nil {
		t.Errorf("the settings that end the old path are refused: %v", err)
	}
	for _, path := range []sessionpath.Path{"", sessionpath.Legacy} {
		settings.Rules.NewSessions = path
		if err := refuseSessionPathSettings(settings); err == nil || !strings.Contains(err.Error(), profiles) || !strings.Contains(err.Error(), first) {
			t.Errorf("with new sessions on %q the start says %v, want it refused with both settings", path, err)
		}
	}
	settings.Rules.NewSessions, settings.Rules.OfferedTo = sessionpath.Native, []string{"ses_a"}
	if err := refuseSessionPathSettings(settings); err == nil || !strings.Contains(err.Error(), first) {
		t.Errorf("with %s the start says %v, want it refused", named, err)
	}
}

func TestTheStartEndsTheOldPathOrNamesWhoIsLeftOnIt(t *testing.T) {
	t.Parallel()
	dsn := storetest.URL(t)
	parsed, err := url.Parse(dsn)
	if err != nil {
		t.Fatal("the test database's URL does not parse")
	}
	pool, err := testpool.NewPool(t.Context(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	settings := config.NATSSessionPaths{Rules: sessionpath.Rules{Offer: sessionpath.Offered, NewSessions: sessionpath.Native}, Install: "x 1.2"}
	start := func(ends bool) (string, error) {
		settings.EndsOldPath = ends
		var log bytes.Buffer
		err := newSessionPaths(pool, parsed.Query().Get("search_path"), settings, false, nil).endOldPath(t.Context(), "the start of example-pod", slog.New(slog.NewJSONHandler(&log, nil)))
		return log.String(), err
	}
	hasEnded := func() (ended bool) {
		if err := pool.QueryRow(t.Context(), `select ended from old_path`).Scan(&ended); err != nil {
			t.Fatal(err)
		}
		return ended
	}
	if _, err := pool.Exec(t.Context(), `insert into session_paths (session, path, link, set_at, used_at, holder, programs) values
		('ses_old', 'legacy', repeat('a', 64), now(), now(), 'person:example-owner', '{legacy}'),
		('ses_can', 'legacy', repeat('b', 64), now(), now(), 'service:example', '{legacy,native}'),
		('ses_unseen', 'legacy', repeat('c', 64), now(), now(), null, null),
		('ses.named', 'legacy', repeat('e', 64), now(), now(), 'person:example-owner', '{legacy,native}'),
		('ses_later', 'example-later', repeat('f', 64), now(), now(), 'person:example-owner', '{legacy,native}'),
		('ses_away', 'legacy', repeat('d', 64), now(), now() - interval '97 hours', null, null)`); err != nil {
		t.Fatal(err)
	}
	if log, err := start(false); err != nil || log != "" || hasEnded() {
		t.Errorf("a copy with the older setting said %v and logged %s; want it to start and to end nothing", err, log)
	}
	log, err := start(true)
	if err == nil || !strings.Contains(err.Error(), "BROKER_NATS_SESSION_PROFILES") || !strings.Contains(err.Error(), "5 sessions") || hasEnded() {
		t.Errorf("the start said %v, and the old path has ended: %t; want it refused for 5 sessions", err, hasEnded())
	}
	lines := strings.Split(strings.TrimSpace(log), "\n")
	for i, want := range []map[string]any{
		{"session": "ses.named", "behind_it": "person:example-owner", "program": "can run native", "to_do": "end it: native cannot name it"},
		{"session": "ses_can", "behind_it": "service:example", "program": "can run native", "to_do": "move it"},
		{"session": "ses_later", "path": "example-later", "program": "can run native", "to_do": "start a release that knows its path: this one can neither move nor end it"},
		{"session": "ses_old", "behind_it": "person:example-owner", "program": "can run only legacy", "to_do": "update its program, then move it"},
		{"session": "ses_unseen", "behind_it": "", "program": "has not said what it can run", "to_do": "start or update its program, then move it"},
	} {
		var line map[string]any
		if len(lines) != 5 || json.Unmarshal([]byte(lines[i]), &line) != nil {
			t.Fatalf("the log is\n%s\nwant one line for each of 5 sessions", log)
		}
		if at, err := time.Parse(time.RFC3339, line["last_connected"].(string)); err != nil || time.Since(at) > time.Hour {
			t.Errorf("line %d says that the session last connected at %v", i, line["last_connected"])
		}
		for field, value := range want {
			if line[field] != value {
				t.Errorf("line %d has %s %q, want %q", i, field, line[field], value)
			}
		}
	}
	if _, err := pool.Exec(t.Context(), `delete from session_paths where session <> 'ses_away'`); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if log, err := start(true); err != nil || !hasEnded() || !strings.Contains(log, "the old path has ended") {
			t.Errorf("with nobody left the start said %v and logged %s, and the old path has ended: %t", err, log, hasEnded())
		}
	}
	if _, err := pool.Exec(t.Context(), `update old_path set ended = false; alter table session_paths rename to session_paths_away`); err != nil {
		t.Fatal(err)
	}
	if _, err := start(true); err == nil || hasEnded() {
		t.Errorf("where nobody can read the paths the start said %v, want it refused", err)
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
