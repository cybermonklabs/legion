//go:build testhooks

package main

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type staleSessionReads struct {
	natsgo.KeyValue
	key     string
	older   natsgo.KeyValueEntry
	current atomic.Bool
}

func (s *staleSessionReads) Get(key string) (natsgo.KeyValueEntry, error) {
	switch {
	case key != s.key || s.current.Load():
		return s.KeyValue.Get(key)
	case s.older == nil:
		return nil, natsgo.ErrKeyNotFound
	}
	return s.older, nil
}

// TestAStaleCopyOfTheBucketShowsNoHiddenSession: a session moves to a private project, and the listener has
// seen it, and what became of the session there. A copy of the session bucket that is behind still answers
// the registration from before, or none. No route that reads the session names it, the two that find it as a
// role's holder too. Once the session is back, and the listener has not seen that, the bucket's newer
// registration shows it.
func TestAStaleCopyOfTheBucketShowsNoHiddenSession(t *testing.T) {
	t.Parallel()
	const moved, role = "ses_moved_to_priv", "INFRA.held-by-the-moved"
	for _, row := range []struct {
		name        string
		before, now session.State
		unanswered  bool
		recorded    bool
	}{
		{name: "it runs, and the copy holds its registration from before", before: session.Live, now: session.Live, recorded: true},
		{name: "it runs, and the copy holds none", before: session.Live, now: session.Live, unanswered: true, recorded: true},
		{name: "it runs, and the copy holds an unresponsive one", before: session.Unresponsive, now: session.Live},
		{name: "it stopped, and the copy holds its registration from before", before: session.Live, now: session.Gone},
		{name: "it stopped, and the copy holds none", before: session.Live, now: session.Gone, unanswered: true},
		{name: "it is unresponsive, and the copy holds its registration from before", before: session.Live, now: session.Unresponsive},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newPrivateRig(t)
			outsider, insider := rig.namedToken(privIntruder, "INFRA"), rig.personToken(privIntruder, "INFRA", "PRIV")
			requireStatus(t, rig.subscribe(t, outsider, privIntruder), http.StatusOK, "the INFRA session's registration")
			if row.recorded {
				registerScoped(t, rig.deps.known, "named:INFRA:fleet@example.com", []string{"INFRA"}, moved)
			}
			register := func(project string, state session.State) {
				if state == session.Unresponsive {
					heard := rig.harness.sessionClock.Now().Add(-(session.LiveWindow + time.Minute)).UnixMilli()
					rawPut(t, rig, bus.SessionBucket, moved, map[string]any{"session_id": moved, "machine_id": "shared-listener",
						"projects": []string{project}, "broker_token": true, "updated_at": heard, "credential_at": heard})
					return
				}
				rig.placeElsewhere(t, moved, project)
				if state == session.Gone {
					if err := rig.deps.sessions.Delete(t.Context(), moved); err != nil {
						t.Fatalf("stop %s: %v", moved, err)
					}
				}
			}
			register("INFRA", row.before)
			if _, _, err := rig.deps.registry.SetRole(moved, "shared-listener", role, false); err != nil {
				t.Fatalf("give %s the role %s: %v", moved, role, err)
			}
			bucket, err := rig.harness.client.JS().KeyValue(bus.SessionBucket)
			if err != nil {
				t.Fatalf("open the session bucket: %v", err)
			}
			older, err := bucket.Get(moved)
			if err != nil {
				t.Fatalf("read %s's entry: %v", moved, err)
			}
			register("PRIV", row.now)
			rig.makePrivate(t, "PRIV")

			stale := &staleSessionReads{key: moved}
			if !row.unanswered {
				stale.older = older
			}
			sessions := readACopyBehind(t, rig, stale, row.now, older.Revision())

			routes := map[string]func(token, id string) *httptest.ResponseRecorder{
				"the send": func(token, id string) *httptest.ResponseRecorder { return rig.sendTo(t, token, id) },
			}
			for _, include := range []string{"", "?include=unresponsive", "?include=unresponsive,stopped"} {
				routes["the lookup"+include] = func(token, id string) *httptest.ResponseRecorder {
					return rig.call(t, http.MethodGet, token, "/v1/registry/"+id+include, "")
				}
			}
			for name, ask := range routes {
				missing, got := ask(outsider, noTarget), ask(outsider, moved)
				if told := strings.ReplaceAll(missing.Body.String(), noTarget, moved); missing.Code != http.StatusNotFound || got.Code != missing.Code || got.Body.String() != told {
					t.Errorf("%s of a session that moved to PRIV answers %d %s, want the answer of a missing one, %d %s", name, got.Code, got.Body.String(), missing.Code, told)
				}
			}
			if storedOn(t, rig, moved) {
				t.Errorf("the stream holds a message to %s, want none", moved)
			}
			names := func(who, token string, want bool) {
				t.Helper()
				for name, answer := range roleAnswers(t, rig, token, role) {
					if strings.Contains(answer.Body.String(), moved) != want {
						t.Errorf("%s by %s answers %d %s, want its holder named: %t", name, who, answer.Code, answer.Body.String(), want)
					}
				}
			}
			names("a token that does not name PRIV", outsider, false)
			if row.now == session.Live {
				for name, ask := range routes {
					requireStatus(t, ask(insider, moved), http.StatusOK, name+" by a token naming PRIV")
				}
				names("a token naming PRIV", insider, true)
			}
			if row.before != session.Live {
				return
			}
			sessions.StopWatch()
			if _, err := bucket.Put(moved, older.Value()); err != nil {
				t.Fatalf("write %s's registration in INFRA again: %v", moved, err)
			}
			stale.current.Store(true)
			for name, ask := range routes {
				requireStatus(t, ask(outsider, moved), http.StatusOK, name+" of the session that is back in INFRA")
			}
			names("a token that does not name PRIV, once the session is back in INFRA,", outsider, true)
		})
	}
}

func readACopyBehind(t *testing.T, rig *privateRig, stale *staleSessionReads, now session.State, older uint64) *session.SessionRegistry {
	t.Helper()
	sessions, err := session.OpenSessionRegistry(t.Context(), bustest.Fixture(rig.harness.client.Conn), session.WithSessionReplicas(1), session.WithSessionClock(rig.harness.sessionClock.Now),
		session.WithSessionBucketWrap(func(kv bus.KeyValue) bus.KeyValue {
			stale.KeyValue = kv.Legacy()
			return bus.NewKeyValue(stale, kv.WatchHandle(), kv.Streams())
		}))
	if err != nil {
		t.Fatalf("open a session registry over the copy that is behind: %v", err)
	}
	t.Cleanup(sessions.StopWatch)
	testwait.Eventually(t, "that registry's own copy of "+stale.key, func() bool {
		_, state := sessions.Lookup(stale.key)
		_, revision, _ := sessions.GetRevision(stale.key)
		return state == now && revision > older
	})
	rig.deps.sessions = sessions
	return sessions
}

// TestARoleShowsNothingOfItsHoldersPrivateRegistration: the holder ran in PRIV, then in INFRA, and stopped,
// which the listener has seen. A copy of the bucket that is behind still answers the registration in PRIV, and
// the answer would carry it.
func TestARoleShowsNothingOfItsHoldersPrivateRegistration(t *testing.T) {
	t.Parallel()
	const moved, role = "ses_left_priv_and_stopped", "INFRA.held-by-the-moved"
	rig := newPrivateRig(t)
	outsider := rig.namedToken(privIntruder, "INFRA")
	requireStatus(t, rig.subscribe(t, outsider, privIntruder), http.StatusOK, "the INFRA session's registration")
	if _, _, err := rig.deps.registry.SetRole(moved, "shared-listener", role, false); err != nil {
		t.Fatalf("give %s the role %s: %v", moved, role, err)
	}
	rig.placeElsewhere(t, moved, "PRIV")
	bucket, err := rig.harness.client.JS().KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatalf("open the session bucket: %v", err)
	}
	older, err := bucket.Get(moved)
	if err != nil {
		t.Fatalf("read %s's entry: %v", moved, err)
	}
	registerScoped(t, rig.deps.known, "named:INFRA:fleet@example.com", []string{"INFRA"}, moved)
	rig.placeElsewhere(t, moved, "INFRA")
	if err := rig.deps.sessions.Delete(t.Context(), moved); err != nil {
		t.Fatalf("stop %s: %v", moved, err)
	}
	rig.makePrivate(t, "PRIV")
	readACopyBehind(t, rig, &staleSessionReads{key: moved, older: older}, session.Gone, older.Revision())
	if hidden, err := (&privateHold{allowed: []string{"INFRA"}, source: rig.deps.privateProjects}).hidesSession(rig.deps.sessions, rig.deps.known, moved); hidden || err != nil {
		t.Fatalf("the listener's own copy hides %s: %t (%v), want it shown, so that the registration read decides", moved, hidden, err)
	}
	for name, answer := range roleAnswers(t, rig, outsider, role) {
		if strings.Contains(answer.Body.String(), moved) {
			t.Errorf("%s answers %d %s, want nothing of the registration in PRIV", name, answer.Code, answer.Body.String())
		}
	}
}

// A daemon's clean stop that fails at the bus answers 503 with Retry-After 1 and one fixed body, so that the
// answer does not tell the daemon whether the key exists or whose it is. The bus's own error, which can say
// that the leader lists the key, goes only to the log. Rows: a listed INFRA registration the leader cannot
// read, a listed PRIV registration the leader cannot read, and a key with no registration whose leader read
// fails. Controls: with no fault the stop of the key with no registration answers 403, and both
// registrations stand once the fault heals.
func TestADaemonsFailedStopAnswersAlikeWhetherOrNotTheKeyExists(t *testing.T) {
	t.Parallel()
	const daemon = "access-token-of-the-failed-stop-daemon"
	const own, foreign, missing = "ses_failed_stop_own", "ses_failed_stop_foreign", "ses_failed_stop_missing"
	unread := bustest.StartUnreadableKeys(t, testnats.URL(t), bus.SessionBucket)
	rig := newPrivateRigWith(t, privateRigOptions{url: unread.URL()})
	rig.makePrivate(t, "PRIV")
	rig.broker.Says(daemon, daemonAnswer("INFRA", "ada@example.com", rig.caller.JKT()))
	requireStatus(t, rig.call(t, http.MethodDelete, daemon, cleanStopPath(missing), ""), http.StatusForbidden,
		"control: the clean stop of a key with no registration, with no fault")
	requireStatus(t, rig.subscribe(t, rig.namedToken(own, "INFRA"), own), http.StatusOK, "register an INFRA session")
	requireStatus(t, rig.subscribe(t, rig.namedToken(foreign, "PRIV"), foreign), http.StatusOK, "register a PRIV session")
	bodies := map[string]string{}
	stop := func(row, target string) {
		t.Helper()
		answer := rig.call(t, http.MethodDelete, daemon, cleanStopPath(target), "")
		body := strings.TrimSpace(answer.Body.String())
		if answer.Code != http.StatusServiceUnavailable || answer.Header().Get("Retry-After") != "1" {
			t.Fatalf("the clean stop of %s answered %d, Retry-After %q (%s); want 503 with Retry-After 1",
				row, answer.Code, answer.Header().Get("Retry-After"), body)
		}
		if strings.Contains(body, target) || strings.Contains(body, "list") {
			t.Errorf("the clean stop of %s answered %s, which names the key or its listing", row, body)
		}
		bodies[row] = body
	}
	for row, target := range map[string]string{"a listed INFRA registration the leader cannot read": own, "a listed PRIV registration the leader cannot read": foreign} {
		unread.Fail(bustest.LastRead, testnats.KVSubject(bus.SessionBucket, target), -1)
		stop(row, target)
		unread.Heal()
	}
	restore := rig.deps.sessions.SetStoredByWriterSeamForTest(missing, session.SessionEntry{}, false, leaderReadUnanswered(missing))
	stop("a key with no registration whose leader read fails", missing)
	restore()
	want := bodies["a key with no registration whose leader read fails"]
	for row, body := range bodies {
		if body != want {
			t.Errorf("the clean stop of %s answered %s, and that of a key with no registration %s; want one body", row, body, want)
		}
	}
	for target, project := range map[string]string{own: "INFRA", foreign: "PRIV"} {
		if entry := leaderEntry(t, rig, target); !slices.Equal(entry.Projects, []string{project}) {
			t.Fatalf("control: after the fault healed, %s reads projects %v, want its %s registration standing", target, entry.Projects, project)
		}
	}
}
