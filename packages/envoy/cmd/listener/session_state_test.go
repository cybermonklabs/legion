package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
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
	now := streamCreatedClock(t, client)
	return stalledSessionsReplica(t, client, now), now
}

func stalledSessionsReplica(t *testing.T, client *bus.Client, now *stateClock) *listenerDeps {
	t.Helper()
	registry, err := store.Open(t.Context(), client.Conn, store.WithReplicas(1), store.WithRequestWait(client.RequestWait()))
	if err != nil {
		t.Fatalf("open the interest registry: %v", err)
	}
	waitForRegistry(t, registry)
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
	return holdRouteBounds(&listenerDeps{client: client, registry: registry, sessions: sessions})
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

	t.Run("legacyBytesProbe", probeLegacySessionBytes)
	t.Run("pagingHTTPProbe", probeSessionPagingHTTP)
}

func probeSessionListHTTP(t *testing.T, server *httptest.Server, target string) (int, http.Header, []byte) {
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+target, nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := server.Client().Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response.StatusCode, response.Header, raw
}

func probeLegacySessionBytes(t *testing.T) {
	d, now := stalledSessionsRig(t)
	now.advance(time.Unix(1798000000, 0).Sub(now.Now()))
	register(t, d, "probe-b", session.SessionEntry{MachineID: "box", Host: "host<&", Title: "review <&", Dir: "/tree/b", SelfSubscribed: true})
	register(t, d, "probe-a", session.SessionEntry{MachineID: "box", Dir: "/tree/a"})
	server := httptest.NewServer(v1Routes(t, d))
	t.Cleanup(server.Close)
	for _, target := range []string{"/v1/sessions", "/v1/sessions?dir=%2Ftree%2Fb", "/v1/sessions?ids="} {
		status, header, raw := probeSessionListHTTP(t, server, target)
		if status != http.StatusOK || len(header.Values("Link")) != 0 || len(header.Values("Envoy-Total")) != 0 {
			t.Errorf("GET %s returned HTTP %d with Link %q and Envoy-Total %q", target, status, header.Values("Link"), header.Values("Envoy-Total"))
		}
		t.Logf("legacy body %s %q", target, raw)
	}
}

func probeSessionPagingHTTP(t *testing.T) {
	d, now := stalledSessionsRig(t)
	register(t, d, "g-stalled", session.SessionEntry{MachineID: "box", Dir: "/repo/tree", Title: "worker & review", SelfSubscribed: true})
	now.advance(90 * time.Second)
	for id, entry := range map[string]session.SessionEntry{
		"a-wrong-dir":   {MachineID: "box", Dir: "/other/tree", Title: "worker & review"},
		"b-wrong-title": {MachineID: "box", Dir: "/repo/tree", Title: "worker"},
		"c-not-in-ids":  {MachineID: "box", Dir: "/repo/tree", Title: "worker & review"},
		"e-live":        {MachineID: "box", Dir: "/repo/tree", Title: "worker & review"},
	} {
		register(t, d, id, entry)
	}
	server := httptest.NewServer(v1Routes(t, d))
	t.Cleanup(server.Close)
	const first = "/v1/sessions?limit=1&ids=g-stalled,e-live,b-wrong-title,a-wrong-dir&dir=%2Frepo&title=%26+review"
	for _, tc := range []struct {
		name, target  string
		ids           []string
		total         string
		expectedNext  bool
		expectedState string
	}{
		{"live", first, []string{"e-live"}, "1", false, "live"},
		{"include", first + "&include=unresponsive", []string{"e-live"}, "2", true, "live"},
		{"none", "/v1/sessions?ids=&limit=1", []string{}, "0", false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			target := tc.target
			assertPage := func(wantIDs []string, wantState string, next bool) string {
				t.Helper()
				status, header, raw := probeSessionListHTTP(t, server, target)
				var rows []struct {
					ID    string `json:"session_id"`
					State string `json:"state"`
				}
				if err := json.Unmarshal(raw, &rows); err != nil || rows == nil || status != http.StatusOK {
					t.Fatalf("GET %s returned HTTP %d body %q, decode error %v", target, status, raw, err)
				}
				var ids []string
				for _, row := range rows {
					ids = append(ids, row.ID)
					if row.State != wantState {
						t.Errorf("GET %s row %s has state %q, want %q", target, row.ID, row.State, wantState)
					}
				}
				if !slices.Equal(ids, wantIDs) || !slices.Equal(header.Values("Envoy-Total"), []string{tc.total}) {
					t.Errorf("GET %s returned IDs %v and Envoy-Total %q, want %v and %s", target, ids, header.Values("Envoy-Total"), wantIDs, tc.total)
				}
				link := header.Values("Link")
				if !next && len(link) == 0 {
					return ""
				}
				if !next || len(link) != 1 || !strings.HasPrefix(link[0], "</v1/sessions?") || !strings.HasSuffix(link[0], `>; rel="next"`) {
					t.Fatalf("GET %s returned Link %q, expected continuation %v", target, link, next)
				}
				path := strings.TrimSuffix(link[0][1:], `>; rel="next"`)
				gotURL, err := url.Parse(path)
				if err != nil || gotURL.Query().Get("page_token") == "" {
					t.Fatalf("next target %q lacks an opaque page_token", path)
				}
				got := gotURL.Query()
				got.Del("page_token")
				wantURL, err := url.Parse(target)
				if err != nil || got.Encode() != wantURL.Query().Encode() {
					t.Fatalf("next target %q does not preserve request %q", path, target)
				}
				return path
			}
			if target = assertPage(tc.ids, tc.expectedState, tc.expectedNext); tc.expectedNext {
				assertPage([]string{"g-stalled"}, "unresponsive", false)
			}
		})
	}
	for _, tc := range []struct{ query, key, code string }{
		{"limit=0", "limit", ""},
		{"limit=1001", "limit", ""},
		{"limit=", "limit", ""},
		{"page_token=bad%21", "page_token", "page_token_invalid"},
		{"page_token=", "page_token", "page_token_invalid"},
		{"page_token=%ZZ", "page_token", "page_token_invalid"},
		{"untitled=perhaps", "untitled", ""},
		{"subagents=perhaps", "subagents", ""},
		{"exclude_ids=a&exclude_ids=b", "exclude_ids", ""},
	} {
		t.Run(tc.query, func(t *testing.T) {
			status, _, raw := probeSessionListHTTP(t, server, "/v1/sessions?"+tc.query)
			if status != http.StatusBadRequest {
				t.Fatalf("GET query %s returned HTTP %d, want 400", tc.query, status)
			}
			var answer struct {
				Code     string   `json:"code"`
				Expected []string `json:"expected"`
			}
			err := json.Unmarshal(raw, &answer)
			if err != nil || answer.Code != tc.code || !slices.Equal(answer.Expected, []string{tc.key}) {
				t.Fatalf("GET query %s returned %q, decode error %v, want code %q and expected [%s]", tc.query, raw, err, tc.code, tc.key)
			}
		})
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
