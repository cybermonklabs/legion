package main

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/envoy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

// GET /v1/sessions lists every live session the session bucket holds, even one whose id the
// interest bucket refuses as a key (bus.ErrRefused): the listing joins the interest copy
// (store.Registry.Cached) and reads no key of the bucket, so there is no read to refuse, and a
// session the copy holds no record for, as each one here, is listed with no roles and its topics
// as the empty list, never null, which a client iterating the row's topics would have to check
// for. A null decodes into a nil []string and an empty list into a non-nil one, so the rows'
// topics are held non-nil as well as empty. An
// earlier listener stored session ids past this one's write bound (testnats.LegacyKeys); the
// unreadable one, 3,987 bytes in envoy_sessions, is past envoy_interests' 3,974-byte get bound,
// so a read of its interest record would be bus.ErrTooLarge, while the readable one, 3,969 bytes,
// still fits it and reads as no record. A direct bucket write can also store an id outside
// nats.go's key alphabet, `ses:bad`, whose interest read would be bus.ErrInvalidKey. The listing
// logs nothing for any of them, because it makes none of those reads: a line here would mean the
// list had gone back to one bucket read per row, which over a slow KV leader holds the answer for
// seconds per row (TestTheListsMakeNoNATSReadWhileNATSStalls). GET /v1/registry/<session_id>,
// which does read the one record, answers such a live session 200 with no roles and its topics
// the empty list, held non-nil the same way, and logs it at WARN once, and Dispatch's envoy
// client finds it through that route rather than reading a 413 or 400 as a session that cannot
// exist. GET /v1/interests/<session_id>, which asks for the interest record by that key, still
// answers the refused key as the caller's own input: 413 for the too-long id and 400 for the
// invalid one, with no Retry-After, since a retry sends the same key.
func TestTheSessionListKeepsASessionWhoseIDTheInterestBucketRefuses(t *testing.T) {
	t.Parallel()
	const (
		ordinary   = "ses_refused_list_ordinary"
		invalidKey = "ses:bad"
		topic      = "notifications.role.reviewer"
	)
	readableLegacy, unreadableLegacy := testnats.LegacyKeys(bus.SessionBucket, "q")
	client, err := bus.ConnectOwningStream([]string{testnats.URL(t)}, bus.WithReplicas(1))
	if err != nil {
		t.Fatalf("connect the bus: %v", err)
	}
	t.Cleanup(client.Close)
	ctx := testwait.Context(t)
	logs := &lockedBuffer{}
	registry, err := store.Open(ctx, client.Conn, store.WithReplicas(1),
		store.WithLogger(slog.New(slog.NewJSONHandler(logs, nil))))
	if err != nil {
		t.Fatalf("open the interest registry: %v", err)
	}
	t.Cleanup(registry.StopWatch)
	// All four registrations are fresh at the same instant on the registry's clock.
	fresh := clocktest.New(time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC))
	sessions, err := session.OpenSessionRegistry(ctx, client.Conn, session.WithSessionReplicas(1), session.WithSessionClock(fresh.Now))
	if err != nil {
		t.Fatalf("open the session registry: %v", err)
	}
	t.Cleanup(sessions.StopWatch)
	if err := sessions.PutWithin(ctx, ordinary, session.SessionEntry{SelfSubscribed: true, MachineID: "test-machine", Dir: "/test/ordinary", Title: ordinary}); err != nil {
		t.Fatalf("register %s: %v", ordinary, err)
	}
	if _, err := registry.UpsertWithin(ctx, store.Interest{SessionID: ordinary, MachineID: "test-machine", Dir: "/test/ordinary"},
		[]string{contracts.LegacyAgentSubject(ordinary), topic}); err != nil {
		t.Fatalf("write %s's interest record: %v", ordinary, err)
	}
	if _, err := registry.SetRoleWithPrevious(ctx, store.RoleClaimRequest{SessionID: ordinary, MachineID: "test-machine", Role: "reviewer"}); err != nil {
		t.Fatalf("claim reviewer for %s: %v", ordinary, err)
	}
	if err := registry.WaitForCacheReady(ctx); err != nil {
		t.Fatalf("wait for the interest and role claim caches: %v", err)
	}

	// The keys this listener refuses to write go in as an earlier listener or another writer put
	// them: the legacy ids through nats.go's own KV put, and `ses:bad`, which nats.go refuses as a
	// key, as a publish to the bucket's subject.
	raw, err := client.JS().KeyValue(bus.SessionBucket)
	if err != nil {
		t.Fatalf("open the session bucket: %v", err)
	}
	stored := func(id string) []byte {
		value, err := json.Marshal(session.SessionEntry{SelfSubscribed: true, MachineID: "earlier", Dir: "/test/refused", Title: "refused", UpdatedAt: fresh.Now().UnixMilli()})
		if err != nil {
			t.Fatalf("encode %d-byte session %.16s's entry: %v", len(id), id, err)
		}
		return value
	}
	for _, id := range []string{readableLegacy, unreadableLegacy} {
		if _, err := raw.Put(id, stored(id)); err != nil {
			t.Fatalf("store the %d-byte session as an earlier listener did: %v", len(id), err)
		}
	}
	if _, err := client.JS().Publish("$KV."+bus.SessionBucket+"."+invalidKey, stored(invalidKey), nats.Context(ctx)); err != nil {
		t.Fatalf("store session %s by a direct bucket write: %v", invalidKey, err)
	}
	listed := []string{ordinary, readableLegacy, unreadableLegacy, invalidKey}
	for _, id := range listed {
		_ = testwait.Until(t, fmt.Sprintf("the session cache to hold the %d-byte session %.16s", len(id), id), func() (error, bool) {
			_, err := sessions.Get(id)
			return err, err == nil
		})
	}
	// The listing answers the refilling 503 until the session copy has completed a read of its
	// bucket, whatever the copy already holds.
	if err := sessions.WaitForCacheReady(ctx); err != nil {
		t.Fatalf("wait for the session cache: %v", err)
	}

	state := &listenerDeps{client: client, registry: registry, sessions: sessions}
	get := func(handler http.HandlerFunc, path string) *httptest.ResponseRecorder {
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, httptest.NewRequestWithContext(ctx, http.MethodGet, path, nil))
		return recorder
	}

	before := len(logs.String())
	recorder := get(sessionsHandler(registry, sessions, nil), "/v1/sessions")
	if recorder.Code != http.StatusOK {
		t.Fatalf("GET /v1/sessions: status %d, body %.300s; want 200 listing every session", recorder.Code, recorder.Body.String())
	}
	var rows []listenerwire.SessionInfo
	if err := json.Unmarshal(recorder.Body.Bytes(), &rows); err != nil {
		t.Fatalf("decode GET /v1/sessions %.300s: %v", recorder.Body.String(), err)
	}
	byID := map[string]listenerwire.SessionInfo{}
	for _, row := range rows {
		byID[row.SessionID] = row
	}
	if len(rows) != len(listed) {
		t.Fatalf("GET /v1/sessions listed %d rows, want %d", len(rows), len(listed))
	}
	if row := byID[ordinary]; !slices.Equal(row.Topics, []string{contracts.LegacyAgentSubject(ordinary), topic}) || !slices.Equal(row.Roles, []string{"reviewer"}) {
		t.Fatalf("GET /v1/sessions row for %s = %+v, want its topics and the role reviewer", ordinary, row)
	}
	for _, id := range []string{readableLegacy, unreadableLegacy, invalidKey} {
		row, ok := byID[id]
		if !ok || row.Title != "refused" || row.Topics == nil || len(row.Topics) != 0 || len(row.Roles) != 0 {
			t.Fatalf("GET /v1/sessions row for the %d-byte session %.16s = %+v (listed %v), want it listed by title with no roles and topics the empty list", len(id), id, row, ok)
		}
	}

	var warned []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(logs.String()[before:]), "\n") {
		var record map[string]any
		if json.Unmarshal([]byte(line), &record) == nil && record["level"] == "WARN" {
			warned = append(warned, record)
		}
	}
	if len(warned) != 0 {
		t.Fatalf("GET /v1/sessions logged %d WARN lines %v, want none: the listing joins the interest copy and reads no key of the bucket, so a refused id gives it nothing to report", len(warned), warned)
	}

	// GET /v1/registry/<session_id> answers each live session the interest bucket refuses as the list
	// shows it, and logs it once.
	for _, id := range []string{unreadableLegacy, invalidKey} {
		t.Run("registry/"+id[:min(len(id), 8)], func(t *testing.T) {
			before := len(logs.String())
			recorder := get(sessionEntryHandler(state), "/v1/registry/"+id)
			if recorder.Code != http.StatusOK {
				t.Fatalf("GET /v1/registry/<the %d-byte id %.16s>: status %d, body %.300s; want 200 with topics the empty list", len(id), id, recorder.Code, recorder.Body.String())
			}
			info := decodeSessionInfo(t, recorder)
			if info.SessionID != id || info.Title != "refused" || info.Topics == nil || len(info.Topics) != 0 || len(info.Roles) != 0 {
				t.Fatalf("GET /v1/registry/<the %d-byte id %.16s> = %+v, want it by title with no roles and topics the empty list", len(id), id, info)
			}
			var warned int
			for _, line := range strings.Split(strings.TrimSpace(logs.String()[before:]), "\n") {
				var record map[string]any
				if json.Unmarshal([]byte(line), &record) == nil && record["level"] == "WARN" && record["session_id"] == id {
					warned++
				}
			}
			if warned != 1 {
				t.Fatalf("GET /v1/registry/<the %d-byte id %.16s> logged %d WARN lines naming it, want 1", len(id), id, warned)
			}
		})
	}

	// Dispatch's envoy client reads a 413 or 400 from that route as a session that cannot exist
	// (envoy.ErrNotFound), so it is asked through the real route too: it must find each session.
	mux := http.NewServeMux()
	registerV1Routes(mux, state, "test-machine", logging.New("test"))
	server := httptest.NewServer(mux)
	t.Cleanup(server.Close)
	dispatch := envoy.New(server.URL, envoy.WithCallDeadline(clock.DeadlineAt(testwait.GiveUpAt(t))))
	for _, id := range []string{unreadableLegacy, invalidKey} {
		t.Run("dispatch/"+id[:min(len(id), 8)], func(t *testing.T) {
			found, err := dispatch.Session(testwait.Context(t), id)
			if err != nil {
				t.Fatalf("Dispatch's envoy client asked for the live %d-byte session %.16s: %v; want it found", len(id), id, err)
			}
			if found.SessionID != id || found.Title != "refused" || len(found.Roles) != 0 {
				t.Fatalf("Dispatch's envoy client found %+v for the %d-byte session %.16s, want it by title with no roles", found, len(id), id)
			}
		})
	}

	for _, refused := range []struct {
		id   string
		want int
	}{
		{unreadableLegacy, http.StatusRequestEntityTooLarge},
		{invalidKey, http.StatusBadRequest},
	} {
		t.Run("interests/"+refused.id[:min(len(refused.id), 8)], func(t *testing.T) {
			recorder := get(adminInterestsHandler(clock.Real(), registry, sessions, nil, nil, logging.New("test")), "/v1/interests/"+refused.id)
			if recorder.Code != refused.want {
				t.Fatalf("GET /v1/interests/<the %d-byte id %.16s>: status %d, body %.300s; want %d", len(refused.id), refused.id, recorder.Code, recorder.Body.String(), refused.want)
			}
			if got := recorder.Header().Get("Retry-After"); got != "" {
				t.Fatalf("Retry-After = %q, want none: a retry sends the same key", got)
			}
		})
	}
}
