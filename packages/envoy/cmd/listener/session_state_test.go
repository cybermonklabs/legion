package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

type stateClock struct {
	mu     sync.Mutex
	at     time.Time
	offset time.Duration
}

func (c *stateClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.at.IsZero() {
		return c.at
	}
	return time.Now().Add(c.offset)
}

func (c *stateClock) advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.at.IsZero() {
		c.at = c.at.Add(d)
		return
	}
	c.offset += d
}

func (c *stateClock) hold() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.at.IsZero() {
		c.at = time.Now().Add(c.offset)
	}
}

func streamCreatedClock(t *testing.T, client *bus.Client) *stateClock {
	t.Helper()
	stream, err := client.JS().StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("read JetStream's creation time for the stream: %v", err)
	}
	return &stateClock{at: stream.Created.Truncate(time.Millisecond)}
}

func stalledSessionsRig(t *testing.T) (*listenerDeps, *stateClock) {
	t.Helper()
	return stalledSessionsRigOn(t, testnats.URL(t))
}

func stalledSessionsRigOn(t *testing.T, uri string, options ...bus.ConnectOption) (*listenerDeps, *stateClock) {
	t.Helper()
	client, err := bus.ConnectOwningStream([]string{uri}, heldClient(t, append([]bus.ConnectOption{bus.WithReplicas(1)}, options...)...)...)
	if err != nil {
		t.Fatalf("connect the bus: %v", err)
	}
	bustest.Fixture(client.Conn)
	t.Cleanup(client.Close)
	registry, err := store.Open(t.Context(), client.Conn, store.WithReplicas(1), store.WithRequestWait(client.RequestWait()))
	if err != nil {
		t.Fatalf("open the interest registry: %v", err)
	}
	waitForRegistry(t, registry)
	now := streamCreatedClock(t, client)
	sessions, err := session.OpenSessionRegistry(t.Context(), client.Conn,
		session.WithSessionReplicas(1),
		session.WithSessionTTL(time.Hour),
		session.WithSessionClock(now.Now),
		session.WithSessionLiveWindow(time.Minute),
		session.WithSessionGoneHorizon(2*time.Minute),
		session.WithSessionRequestWait(client.RequestWait()))
	if err != nil {
		t.Fatalf("open the session registry: %v", err)
	}
	t.Cleanup(sessions.StopWatch)
	waitForSessions(t, sessions)
	return holdRouteBounds(&listenerDeps{client: client, registry: registry, sessions: sessions}), now
}

func register(t *testing.T, d *listenerDeps, sessionID string, entry session.SessionEntry) int64 {
	t.Helper()
	if err := d.sessions.Put(sessionID, entry); err != nil {
		t.Fatalf("register %s: %v", sessionID, err)
	}
	stored, state := d.sessions.Lookup(sessionID)
	if state != session.Live {
		t.Fatalf("%s just registered reads %s, want live", sessionID, state)
	}
	return stored.UpdatedAt
}

func TestAStalledSessionIsListedOnlyWhenTheCallerAsksForTheUnresponsiveOnes(t *testing.T) {
	t.Parallel()
	d, now := stalledSessionsRig(t)
	stalledAt := register(t, d, "ses_stalled", session.SessionEntry{MachineID: "test-machine", Dir: "/test/stalled", SelfSubscribed: true})
	now.advance(90 * time.Second)
	register(t, d, "ses_live", session.SessionEntry{MachineID: "test-machine", Dir: "/test/live", SelfSubscribed: true})

	listed := func(query string) []listenerwire.SessionInfo {
		t.Helper()
		recorder := httptest.NewRecorder()
		sessionsHandler(clock.Real(), d.registry, d.sessions, nil, nil).ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/v1/sessions"+query, nil))
		if recorder.Code != http.StatusOK {
			t.Fatalf("GET /v1/sessions%s: status %d, body %s", query, recorder.Code, recorder.Body.String())
		}
		var rows []listenerwire.SessionInfo
		if err := json.Unmarshal(recorder.Body.Bytes(), &rows); err != nil {
			t.Fatalf("decode GET /v1/sessions%s: %v", query, err)
		}
		return rows
	}

	live := listed("")
	if len(live) != 1 || live[0].SessionID != "ses_live" || live[0].State != session.Live {
		t.Fatalf("the default listing = %+v, want only ses_live, live", live)
	}
	both := listed("?include=unresponsive")
	if len(both) != 2 {
		t.Fatalf("the listing with the unresponsive rows = %+v, want both sessions", both)
	}
	stalled := both[1]
	if both[0].SessionID == "ses_stalled" {
		stalled = both[0]
	}
	if stalled.SessionID != "ses_stalled" || stalled.State != session.Unresponsive || stalled.LastSeen != stalledAt {
		t.Fatalf("the stalled row = %+v, want ses_stalled unresponsive, last seen %d", stalled, stalledAt)
	}
}

func TestTheRegistryRouteAnswersAStalledSessionOnlyWhenAsked(t *testing.T) {
	t.Parallel()
	d, now := stalledSessionsRig(t)
	stalledAt := register(t, d, "ses_stalled", session.SessionEntry{MachineID: "test-machine", Dir: "/test/stalled", SelfSubscribed: true})
	now.advance(90 * time.Second)

	refused := httptest.NewRecorder()
	sessionEntryHandler(d).ServeHTTP(refused, httptest.NewRequest(http.MethodGet, "/v1/registry/ses_stalled", nil))
	if refused.Code != http.StatusNotFound {
		t.Fatalf("GET /v1/registry/ses_stalled: status %d, body %s; want 404", refused.Code, refused.Body.String())
	}
	var refusal listenerwire.NoLiveSessionRefusal
	if err := json.Unmarshal(refused.Body.Bytes(), &refusal); err != nil {
		t.Fatalf("decode the refusal %s: %v", refused.Body.String(), err)
	}
	if refusal.Error != contracts.NoLiveSession+" ses_stalled" {
		t.Fatalf("the refusal reads %q, want the kept prefix and nothing after it", refusal.Error)
	}
	if refusal.State != session.Unresponsive || refusal.LastSeen != stalledAt {
		t.Fatalf("the refusal = %+v, want state unresponsive and last seen %d", refusal, stalledAt)
	}

	asked := httptest.NewRecorder()
	sessionEntryHandler(d).ServeHTTP(asked, httptest.NewRequest(http.MethodGet, "/v1/registry/ses_stalled?include=unresponsive", nil))
	if asked.Code != http.StatusOK {
		t.Fatalf("GET /v1/registry/ses_stalled?include=unresponsive: status %d, body %s; want 200", asked.Code, asked.Body.String())
	}
	var info listenerwire.SessionInfo
	if err := json.Unmarshal(asked.Body.Bytes(), &info); err != nil {
		t.Fatalf("decode the answer %s: %v", asked.Body.String(), err)
	}
	if info.SessionID != "ses_stalled" || info.State != session.Unresponsive || info.LastSeen != stalledAt {
		t.Fatalf("the answer = %+v, want ses_stalled unresponsive, last seen %d", info, stalledAt)
	}
}

func TestLookupsAndAReaperPassLeaveAStalledHoldersRoleClaimExactlyAsItWas(t *testing.T) {
	t.Parallel()
	d, now := stalledSessionsRig(t)
	const (
		role   = "reviewer"
		holder = "ses_stalled_holder"
	)
	stalledAt := register(t, d, holder, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true})
	claimRoles(t, d.registry, holder, role)
	claimed, err := d.registry.RoleClaim(context.Background(), role)
	if err != nil {
		t.Fatalf("read the seeded claim: %v", err)
	}
	now.advance(90 * time.Second)

	for attempt := range 5 {
		recorder := httptest.NewRecorder()
		roleGetHandler(d, logging.New("test")).ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/v1/roles/"+role, nil))
		if recorder.Code != http.StatusNotFound {
			t.Fatalf("lookup %d: status %d, body %s; want 404", attempt, recorder.Code, recorder.Body.String())
		}
		var answer listenerwire.RoleRefusal
		if err := json.Unmarshal(recorder.Body.Bytes(), &answer); err != nil {
			t.Fatalf("decode lookup %d's answer %s: %v", attempt, recorder.Body.String(), err)
		}
		if answer.Reason != roles.Lapsed || answer.Holder != holder || answer.HolderState != session.Unresponsive {
			t.Fatalf("lookup %d answered %+v, want holder_lapsed naming %s as unresponsive", attempt, answer, holder)
		}
		if answer.ClaimReleased == nil || *answer.ClaimReleased {
			t.Fatalf("lookup %d answered claim_released %v, want false: a lookup releases nothing", attempt, answer.ClaimReleased)
		}
		if answer.LastSeen == nil || *answer.LastSeen != stalledAt {
			t.Fatalf("lookup %d answered last_seen %v, want the holder's last registration %d", attempt, answer.LastSeen, stalledAt)
		}
	}

	live, _ := d.sessions.Windows()
	logger := logging.New("test")
	reap := func() (store.RoleClaimSweep, error) {
		return d.registry.ReapRoleClaims(context.Background(), func(sessionID string) bool {
			return roleHolderMayBeLive(logger, clock.Real(), d.sessions, sessionID)
		}, live, 0)
	}
	now.advance(30 * time.Second)
	sweep, err := reap()
	if err != nil || sweep.Reaped != 0 {
		t.Fatalf("the role reaper released %+v, %v; want none while the holder is only unresponsive", sweep, err)
	}
	after, err := d.registry.RoleClaim(context.Background(), role)
	if err != nil {
		t.Fatalf("read the claim after the lookups and the pass: %v", err)
	}
	if after.HolderSessionID != holder || after.ClaimedAt != claimed.ClaimedAt {
		t.Fatalf("the claim at the gone horizon = %+v, want %+v, untouched", after, claimed)
	}
	now.advance(time.Millisecond)
	if sweep, err := reap(); err != nil || sweep.Reaped != 1 {
		t.Fatalf("the pass 1 ms past the gone horizon released %+v, %v; want one claim freed", sweep, err)
	}
	if claim, err := d.registry.RoleClaim(context.Background(), role); err != nil || claim.HolderSessionID != "" {
		t.Fatalf("the claim past the gone horizon = %+v, %v; want no holder", claim, err)
	}
}

func TestASendIsStoredForAStalledSessionAndRefusedForAGoneOne(t *testing.T) {
	t.Parallel()
	d, now := stalledSessionsRig(t)
	const sessionID = "ses_stalled_recipient"
	registeredAt := register(t, d, sessionID, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true})
	now.advance(90 * time.Second)

	send := func() *httptest.ResponseRecorder {
		t.Helper()
		recorder := httptest.NewRecorder()
		body := fmt.Sprintf(`{"target_session":%q,"source":"agent","source_session":"ses_sender","message":"are you there?"}`, sessionID)
		sendHandler(d, logging.New("test")).ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/messages/send", strings.NewReader(body)))
		return recorder
	}

	accepted := send()
	if accepted.Code != http.StatusOK {
		t.Fatalf("send to a stalled self-subscribed session: status %d, body %s; want 200", accepted.Code, accepted.Body.String())
	}
	var answer listenerwire.SendResponse
	if err := json.Unmarshal(accepted.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode the send answer %s: %v", accepted.Body.String(), err)
	}
	if answer.RecipientState != session.Unresponsive || answer.LastSeen != registeredAt {
		t.Fatalf("the send answer = %+v, want recipient_state unresponsive and last_seen %d", answer, registeredAt)
	}

	now.advance(2 * time.Minute)
	refused := send()
	if refused.Code != http.StatusNotFound {
		t.Fatalf("send to a gone session: status %d, body %s; want 404", refused.Code, refused.Body.String())
	}
	var refusal listenerwire.NoLiveSessionRefusal
	if err := json.Unmarshal(refused.Body.Bytes(), &refusal); err != nil {
		t.Fatalf("decode the refusal %s: %v", refused.Body.String(), err)
	}
	if refusal.Error != contracts.NoLiveSession+" "+sessionID {
		t.Fatalf("the refusal reads %q, want the kept prefix naming the session", refusal.Error)
	}
	if refusal.State != session.Gone || refusal.LastSeen != registeredAt {
		t.Fatalf("the refusal = %+v, want state gone and the session's last registration %d", refusal, registeredAt)
	}
}

func TestARefusalThatCannotNameTheLastRegistrationSaysSo(t *testing.T) {
	t.Parallel()
	d, _ := stalledSessionsRig(t)
	const sessionID = "ses_reaped_before_the_restart"

	recorder := httptest.NewRecorder()
	body := fmt.Sprintf(`{"target_session":%q,"source":"agent","source_session":"ses_sender","message":"are you there?"}`, sessionID)
	sendHandler(d, logging.New("test")).ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/v1/messages/send", strings.NewReader(body)))
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("send to a session the listener holds nothing for: status %d, body %s; want 404", recorder.Code, recorder.Body.String())
	}
	var refusal listenerwire.NoLiveSessionRefusal
	if err := json.Unmarshal(recorder.Body.Bytes(), &refusal); err != nil {
		t.Fatalf("decode the refusal %s: %v", recorder.Body.String(), err)
	}
	if !strings.HasPrefix(refusal.Error, contracts.NoLiveSession+" "+sessionID) {
		t.Fatalf("the refusal reads %q, want the kept prefix naming the session", refusal.Error)
	}
	if refusal.LastSeen != 0 {
		t.Fatalf("the refusal names last_seen %d, so this listener can name the time; this test is about the refusal that cannot", refusal.LastSeen)
	}
	said := strings.ToLower(refusal.Error)
	names := strings.Contains(said, "last seen") || strings.Contains(said, "last registration") || strings.Contains(said, "last registered")
	unknown := strings.Contains(said, "unknown") || strings.Contains(said, "not know") || strings.Contains(said, "no record")
	if !names || !unknown {
		t.Fatalf("the refusal reads %q and says nothing about this listener not knowing when %s last registered", refusal.Error, sessionID)
	}
}

func TestHealthzReportsTheSessionMaxAgeInUseAndFollowsAChangeWithinOnePass(t *testing.T) {
	t.Parallel()
	d, _ := stalledSessionsRig(t)
	maxAge := func() string {
		t.Helper()
		value := sessionHealthFields(d.sessions).SessionMaxAge
		if value == "" {
			t.Fatalf("/healthz carries no session_max_age: %+v", sessionHealthFields(d.sessions))
		}
		return value
	}
	if got := maxAge(); got != time.Hour.String() {
		t.Fatalf("session_max_age = %s, want the %s the bucket was opened with", got, time.Hour)
	}

	js, err := d.client.Conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("jetstream: %v", err)
	}
	if _, err := bus.SetKeyValueMaxAge(t.Context(), d.client.Conn, js, bus.SessionBucket, 90*time.Minute); err != nil {
		t.Fatalf("another process raising the bucket's maximum age: %v", err)
	}
	d.sessions.ReapSessions(testwait.Context(t), session.SessionReaper{})
	if got, want := maxAge(), (90 * time.Minute).String(); got != want {
		t.Fatalf("session_max_age after one pass = %s, want the %s another process set", got, want)
	}
}

func TestRound3LegacySessionResponseBytes(t *testing.T) {
	t.Parallel()
	d, now := stalledSessionsRig(t)
	now.mu.Lock()
	now.at = time.Unix(1700000000, 0)
	now.mu.Unlock()
	register(t, d, "ses_b", session.SessionEntry{MachineID: "machine", Host: "host", Title: "review", Dir: "/tree/b", SelfSubscribed: true})
	now.advance(90 * time.Second)
	register(t, d, "ses_a", session.SessionEntry{MachineID: "machine", Title: "build", Dir: "/tree/a", Capabilities: []string{"probe"}})
	server := httptest.NewServer(v1Routes(t, d))
	defer server.Close()
	for _, tc := range []struct {
		name, query string
		ids         []string
	}{
		{"default", "", []string{"ses_a"}},
		{"include", "?include=unresponsive", []string{"ses_a", "ses_b"}},
		{"legacy_selectors", "?ids=ses_b,ses_a,ses_a&title=rev&dir=%2Ftree&include=unresponsive", []string{"ses_b"}},
		{"empty_ids", "?ids=", []string{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			response, err := server.Client().Get(server.URL + "/v1/sessions" + tc.query)
			if err != nil {
				t.Fatal(err)
			}
			defer response.Body.Close()
			body, err := io.ReadAll(response.Body)
			if err != nil {
				t.Fatal(err)
			}
			if response.StatusCode != 200 || response.Header.Values("Envoy-Total") != nil || response.Header.Values("Link") != nil {
				t.Fatalf("status %d, headers %v, body %s", response.StatusCode, response.Header, body)
			}
			var rows []struct {
				ID string `json:"session_id"`
			}
			if err := json.Unmarshal(body, &rows); err != nil || rows == nil {
				t.Fatalf("expected JSON array, received %s (%v)", body, err)
			}
			var got []string
			for _, row := range rows {
				got = append(got, row.ID)
			}
			if !slices.Equal(got, tc.ids) {
				t.Fatalf("got sessions %v, want %v", got, tc.ids)
			}
			t.Logf("legacy-body %s %q", tc.name, body)
		})
	}
	for _, check := range []struct {
		query string
		id    string
		total int
	}{
		{"limit=1", "ses_a", 1},
		{"limit=1&include=unresponsive", "ses_a", 2},
		{"limit=1&include=unresponsive&ids=ses_b", "ses_b", 1},
	} {
		page := readSessionPage(t, server, "/v1/sessions?"+check.query)
		if !slices.Equal(page.ids, []string{check.id}) || page.total != check.total {
			t.Errorf("GET /v1/sessions?%s = %+v, want %s and total %d", check.query, page, check.id, check.total)
		}
		t.Logf("query %q returned rows=%v, total=%d", check.query, page.ids, page.total)
	}
}

func TestRound3SessionListAboveBoundAndIgnoredTokens(t *testing.T) {
	t.Parallel()
	d, _ := stalledSessionsRig(t)
	for i := 1001; i > 0; i-- {
		register(t, d, fmt.Sprintf("ses_%04d", i), session.SessionEntry{MachineID: "box"})
	}
	server := httptest.NewServer(v1Routes(t, d))
	defer server.Close()
	for _, tc := range []struct {
		name, query string
		count       int
		total       string
	}{
		{"unlimited", "?page_token=%ZZ&page_token=something&unknown=%ZZ", 1001, ""},
		{"limit_1000", "?limit=1000&page_token=%ZZ&page_token=something", 1000, "1001"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			response, err := server.Client().Get(server.URL + "/v1/sessions" + tc.query)
			if err != nil {
				t.Fatal(err)
			}
			defer response.Body.Close()
			var rows []struct {
				ID string `json:"session_id"`
			}
			if response.StatusCode != 200 {
				body, _ := io.ReadAll(response.Body)
				t.Fatalf("GET %s returned %d: %s", tc.query, response.StatusCode, body)
			}
			if err := json.NewDecoder(response.Body).Decode(&rows); err != nil {
				t.Fatal(err)
			}
			wantTotals := []string{tc.total}
			if tc.total == "" {
				wantTotals = nil
			}
			if len(rows) != tc.count || !slices.Equal(response.Header.Values("Envoy-Total"), wantTotals) || response.Header.Values("Link") != nil {
				t.Fatalf("rows=%d, Envoy-Total=%q, Link=%q; want %d rows, totals %q and no Link",
					len(rows), response.Header.Values("Envoy-Total"), response.Header.Values("Link"), tc.count, wantTotals)
			}
			for i, row := range rows {
				if want := fmt.Sprintf("ses_%04d", i+1); row.ID != want {
					t.Fatalf("row %d = %q, want %q", i, row.ID, want)
				}
			}
			t.Logf("rows=%d, Envoy-Total=%q, no Link", len(rows), response.Header.Values("Envoy-Total"))
		})
	}
}

func TestRound3UnknownPrivateProjectsWithPrivateTopicOnVisibleRow(t *testing.T) {
	t.Parallel()
	now := &stateClock{}
	rig := newPrivateRigWith(t, privateRigOptions{now: now.Now})
	rig.makePrivate(t, "PRIV")
	for i, id := range []string{"ses_a", "ses_b"} {
		register(t, rig.deps, id, session.SessionEntry{
			MachineID: fmt.Sprintf("box-%d", i+1), Dir: "/tree/" + id, Title: "fixture " + id, Projects: []string{"INFRA"},
		})
	}
	if _, err := rig.deps.registry.Upsert(store.Interest{SessionID: "ses_b", MachineID: "box-2"}, []string{privTopic}); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the session with the private topic to appear in the interest copy", func() bool {
		interest, found := rig.deps.registry.Cached("ses_b")
		return found && slices.Contains(interest.Topics, privTopic)
	})
	allowed := rig.personToken("ses_priv_reader", "INFRA", "PRIV")
	control := rig.call(t, http.MethodGet, allowed, "/v1/sessions?ids=ses_a,ses_b", "")
	if rows := listed(t, control); len(rows) != 2 || !slices.Contains(rows["ses_b"].Topics, privTopic) {
		t.Fatalf("control must see both sessions and ses_b's private topic: %s", control.Body.String())
	}
	reader := rig.personToken("ses_reader", "INFRA")
	control = rig.call(t, http.MethodGet, reader, "/v1/sessions?ids=ses_a,ses_b", "")
	if rows := listed(t, control); len(rows) != 2 || slices.Contains(rows["ses_b"].Topics, privTopic) {
		t.Fatalf("reader should see both sessions and have ses_b's private topic withheld: %s", control.Body.String())
	}
	now.advance(time.Hour)
	if _, readable := rig.private.current(); readable {
		t.Fatal("control failed to expire the private-project list")
	}
	for _, query := range []string{"", "?limit=1", "?limit=2", "?machine=box-1", "?exclude_ids=ses_b"} {
		response := rig.call(t, http.MethodGet, reader, "/v1/sessions"+query, "")
		var problem struct {
			Code   string `json:"code"`
			Reason string `json:"reason"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &problem); err != nil {
			t.Fatalf("GET /v1/sessions%s returned invalid error JSON: %s (%v)", query, response.Body.String(), err)
		}
		header := response.Header()
		retry := header.Values("Retry-After")
		t.Logf("query %q returned %d, code=%q, reason=%q, Retry-After=%q", query, response.Code, problem.Code, problem.Reason, retry)
		if response.Code != 503 || problem.Code != "private_projects_unknown" || problem.Reason != "private_projects_unknown" ||
			!slices.Equal(retry, []string{"1"}) || header.Values("Envoy-Total") != nil || header.Values("Link") != nil {
			t.Errorf("GET /v1/sessions%s = %d %v %s, want 503 private_projects_unknown with Retry-After: 1 and no total or link",
				query, response.Code, header, response.Body.String())
		}
	}
	for _, check := range []struct {
		query string
		total int
	}{
		{"?ids=ses_a", noTotal},
		{"?dir=ses_a", noTotal},
		{"?title=ses_a", noTotal},
		{"?dir=ses_a&limit=1", 1},
		{"?title=ses_a&limit=1", 1},
	} {
		target := "/v1/sessions" + check.query
		response := rig.call(t, http.MethodGet, reader, target, "")
		page := sessionPageOf(t, response.Result(), target)
		if !slices.Equal(page.ids, []string{"ses_a"}) || page.total != check.total {
			t.Errorf("GET %s = %+v, want ses_a and total %d", target, page, check.total)
		}
		t.Logf("query %q returned %d, rows=%v, total=%d", check.query, response.Code, page.ids, page.total)
	}
}

type round3ListClock struct {
	clock.Timeouts
	entered chan struct{}
	release <-chan struct{}
	once    sync.Once
}

func (c *round3ListClock) WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	c.once.Do(func() {
		close(c.entered)
		<-c.release
	})
	return c.Timeouts.WithTimeout(ctx, d)
}

func TestRound3SessionListSnapshotSurvivesRegistrationAndDeparture(t *testing.T) {
	t.Parallel()
	d, _ := stalledSessionsRig(t)
	for _, id := range []string{"ses_leaving", "ses_staying"} {
		register(t, d, id, session.SessionEntry{MachineID: "box"})
	}
	awaitSessionCopy(t, d, "ses_leaving", "ses_staying")
	resume, release := newRelease(t)
	pause := &round3ListClock{Timeouts: clock.Real(), entered: make(chan struct{}), release: resume}
	mux := http.NewServeMux()
	mux.Handle("/v1/sessions", sessionsHandler(pause, d.registry, d.sessions, nil, nil))
	server := httptest.NewServer(mux)
	defer server.Close()
	defer release()
	request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, server.URL+"/v1/sessions", nil)
	if err != nil {
		t.Fatal(err)
	}
	type readResult struct {
		response *http.Response
		err      error
	}
	answered := make(chan readResult, 1)
	go func() {
		response, err := server.Client().Do(request)
		answered <- readResult{response, err}
	}()
	testwait.Receive(t, "the list request to reach the visibility timeout after reading the session copy", pause.entered)
	if err := d.sessions.Delete(testwait.Context(t), "ses_leaving"); err != nil {
		t.Fatal(err)
	}
	register(t, d, "ses_new", session.SessionEntry{MachineID: "box"})
	awaitSessionCopy(t, d, "ses_new", "ses_staying")
	release()
	before := testwait.Receive(t, "the original list request to answer", answered)
	if before.err != nil {
		t.Fatal(before.err)
	}
	check := func(response *http.Response, want []string) {
		t.Helper()
		rows := readFilteredQuery[[]listenerwire.SessionInfo](t, response, "/v1/sessions", http.StatusOK)
		ids := make([]string, 0, len(rows))
		for _, row := range rows {
			ids = append(ids, row.SessionID)
		}
		if !slices.Equal(ids, want) || response.Header.Values("Envoy-Total") != nil || response.Header.Values("Link") != nil {
			t.Fatalf("rows=%v, headers=%v, want %v and neither Envoy-Total nor Link", ids, response.Header, want)
		}
		t.Logf("rows=%v, no Envoy-Total or Link", ids)
	}
	check(before.response, []string{"ses_leaving", "ses_staying"})
	check(getSessions(t, server, "/v1/sessions"), []string{"ses_new", "ses_staying"})
}

func TestRound3SessionListQueryBoundaryAtHTTP(t *testing.T) {
	t.Parallel()
	d, _ := stalledSessionsRig(t)
	register(t, d, "ses_a", session.SessionEntry{MachineID: "box", Title: "work;limit=1"})
	register(t, d, "ses_b", session.SessionEntry{MachineID: "box", Title: "other"})
	server := httptest.NewServer(v1Routes(t, d))
	defer server.Close()
	for _, tc := range []struct {
		name, query string
		wantStatus  int
		wantKey     string
		wantTotal   string
	}{
		{"at_10000", strings.Repeat("ignored=1&", 9999) + "limit=1", 200, "", "2"},
		{"at_10000_with_empty_segments", "limit=1" + strings.Repeat("&", 9999), 200, "", "2"},
		{"over_10000_with_limit", "limit=1&" + strings.Repeat("ignored=1&", 9999) + "ignored=1", 400, "", ""},
		{"over_10000_with_only_unknown_keys", strings.Repeat("ignored=1&", 10000) + "ignored=1", 400, "", ""},
		{"strict_key_after_raw_semicolon", "dir=x;limit=1", 400, "limit", ""},
		{"machine_after_raw_semicolon", "title=x;mach%69ne=box", 400, "machine", ""},
		{"subagents_before_raw_semicolon", "subagents=false;title=x", 400, "subagents", ""},
		{"untitled_after_raw_semicolon", "ignored=x;untitled=false&limit=1", 400, "untitled", ""},
		{"exclude_ids_before_raw_semicolon", "exclude_ids=ses_a;title=x", 400, "exclude_ids", ""},
		{"machine_malformed_value", "machine=%ZZ", 400, "machine", ""},
		{"exclude_ids_malformed_element", "exclude_ids=ses_a,%ZZ", 400, "exclude_ids", ""},
		{"duplicate_decoded_exclude_ids", "exclude_ids=ses_a&exclude%5Fids=ses_b", 400, "exclude_ids", ""},
		{"encoded_semicolon_in_legacy_value", "title=work%3Blimit%3D1&limit=1", 200, "", "1"},
		{"legacy_malformed_value", "dir=%ZZ&limit=1", 200, "", "2"},
		{"negative_limit_from_values", (listenerwire.SessionsQuery{Limit: -1}).Values().Encode(), 400, "limit", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request, err := http.NewRequestWithContext(testwait.Context(t), http.MethodGet, server.URL+"/v1/sessions?"+tc.query, nil)
			if err != nil {
				t.Fatal(err)
			}
			response, err := server.Client().Do(request)
			if err != nil {
				t.Fatal(err)
			}
			defer response.Body.Close()
			body, err := io.ReadAll(response.Body)
			if err != nil {
				t.Fatal(err)
			}
			if response.StatusCode != tc.wantStatus {
				t.Fatalf("status=%d, body=%s, want status=%d", response.StatusCode, body, tc.wantStatus)
			}
			if response.Header.Values("Link") != nil || response.Header.Get("Envoy-Total") != tc.wantTotal {
				t.Fatalf("headers=%v, want total=%q and no Link", response.Header, tc.wantTotal)
			}
			if tc.wantStatus == 400 {
				var refusal listenerwire.APIError
				if err := json.Unmarshal(body, &refusal); err != nil || refusal.Error == "" {
					t.Fatalf("refusal=%s (%v), want a JSON error", body, err)
				}
				if tc.wantKey == "" {
					var fields map[string]json.RawMessage
					if err := json.Unmarshal(body, &fields); err != nil || fields["expected"] != nil {
						t.Fatalf("refusal=%s (%v), want no expected field", body, err)
					}
				} else if !slices.Equal(refusal.Expected, []string{tc.wantKey}) {
					t.Fatalf("refusal=%s, want expected=%q", body, tc.wantKey)
				}
				t.Logf("status=%d, error=%q, expected=%q", response.StatusCode, refusal.Error, refusal.Expected)
				return
			}
			var rows []listenerwire.SessionInfo
			if err := json.Unmarshal(body, &rows); err != nil || len(rows) != 1 || rows[0].SessionID != "ses_a" {
				t.Fatalf("rows=%s (%v), want ses_a only", body, err)
			}
			t.Logf("status=%d, session=%s, total=%q", response.StatusCode, rows[0].SessionID, tc.wantTotal)
		})
	}
}

func TestRound4BoundedSessionListFollowsTheCopyReadiness(t *testing.T) {
	t.Parallel()
	held, release := newRelease(t)
	rig := newListRig(t, listRigOptions{release: map[string]<-chan struct{}{"session": held}})
	server := httptest.NewServer(rig.handler)
	defer server.Close()
	defer release()
	testwait.Until(t, "the interest copy to finish reading", func() (error, bool) {
		err := rig.registry.Servable()
		return err, err == nil
	})

	for _, target := range []string{"/v1/sessions", "/v1/sessions?limit=1"} {
		response := getSessions(t, server, target)
		refusal := readFilteredQuery[listenerwire.APIError](t, response, target, http.StatusServiceUnavailable)
		retry := response.Header.Values("Retry-After")
		if refusal.Code != "refilling" || !slices.Equal(retry, []string{"5"}) ||
			response.Header.Values("Envoy-Total") != nil || response.Header.Values("Link") != nil {
			t.Fatalf("GET %s during refill = %+v %v, want refilling with Retry-After: 5 and no total or link",
				target, refusal, response.Header)
		}
		t.Logf("GET %s during refill: status=%d, code=%q, Retry-After=%q", target, response.StatusCode, refusal.Code, retry)
	}
	release()
	if err := rig.sessions.WaitForCacheReady(testwait.Context(t)); err != nil {
		t.Fatal(err)
	}
	for _, check := range []struct {
		target string
		total  int
	}{
		{"/v1/sessions", noTotal},
		{"/v1/sessions?limit=1", 0},
	} {
		page := readSessionPage(t, server, check.target)
		if len(page.ids) != 0 || page.total != check.total {
			t.Fatalf("GET %s after refill: %+v, want an empty array with total %d", check.target, page, check.total)
		}
		t.Logf("GET %s after refill: zero rows, total=%d", check.target, page.total)
	}
}
