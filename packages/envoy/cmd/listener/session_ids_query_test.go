package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func filteredQueryAtEdge(t *testing.T, handler http.Handler, path, sessionID, project string) *httptest.ResponseRecorder {
	t.Helper()
	caller := ciphertoken.Caller{Session: sessionID, ProjectScope: ciphertoken.ProjectScopeNamed, Projects: []string{project}}
	ctx := withEdgeHold(withBrokerCaller(testwait.Context(t), caller), logging.New("test"))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, httptest.NewRequestWithContext(ctx, http.MethodGet, path, nil))
	return response
}

func readFilteredQuery[T any](t *testing.T, response *http.Response, path string, status int) T {
	t.Helper()
	defer response.Body.Close()
	var answer T
	if response.StatusCode != status {
		t.Fatalf("GET %s: status %d, want %d", path, response.StatusCode, status)
	}
	if err := json.NewDecoder(response.Body).Decode(&answer); err != nil {
		t.Fatalf("decode GET %s: %v", path, err)
	}
	return answer
}

func TestTheSessionsQueryAnswersOnlyTheNamedSessions(t *testing.T) {
	t.Parallel()
	const route = "/v1/sessions"
	path := route + "?ids=" + url.QueryEscape(" z_live, , gone, a_live, a_live, m_stalled, unknown, ")
	for _, test := range []struct {
		held  string
		ready string
	}{
		{held: "interest", ready: "session"},
		{held: "session", ready: "interest"},
	} {
		t.Run(test.held+" refilling", func(t *testing.T) {
			held, release := newRelease(t)
			rig := newListRig(t, listRigOptions{release: map[string]<-chan struct{}{test.held: held}})
			defer release()
			servable := rig.registry.Servable
			if test.ready == "session" {
				servable = rig.sessions.Servable
			}
			testwait.Until(t, "the "+test.ready+" copy to finish reading", func() (error, bool) {
				err := servable()
				return err, err == nil
			})
			assertListRefilling(t, rig.get(path))
		})
	}

	d, clock := stalledSessionsRig(t)
	register(t, d, "gone", session.SessionEntry{MachineID: "test-machine"})
	clock.advance(90 * time.Second)
	stalledAt := register(t, d, "m_stalled", session.SessionEntry{MachineID: "test-machine"})
	clock.advance(90 * time.Second)
	register(t, d, "a_live", session.SessionEntry{MachineID: "test-machine", Title: "writer", Dir: "/test/work", Projects: []string{"OUT"}})
	register(t, d, "z_live", session.SessionEntry{MachineID: "test-machine", Title: "reviewer", Dir: "/test/work", Projects: []string{"OTHER"}})
	register(t, d, "not_named", session.SessionEntry{MachineID: "test-machine", Title: "writer", Dir: "/elsewhere", Projects: []string{"OUT"}})

	handler := sessionsHandler(d)
	check := func(requestPath string, want ...string) []listenerwire.SessionInfo {
		t.Helper()
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequestWithContext(testwait.Context(t), http.MethodGet, requestPath, nil))
		rows := readFilteredQuery[[]listenerwire.SessionInfo](t, response.Result(), requestPath, http.StatusOK)
		got := make([]string, 0, len(rows))
		for _, row := range rows {
			got = append(got, row.SessionID)
		}
		if rows == nil || !slices.Equal(got, want) {
			t.Fatalf("GET %s: %s, want an array with ids %v", requestPath, response.Body.String(), want)
		}
		return rows
	}
	check(route, "a_live", "not_named", "z_live")
	check(path, "a_live", "z_live")
	rows := check(path+"&include=unresponsive", "a_live", "m_stalled", "z_live")
	if stalled := rows[1]; stalled.State != session.Unresponsive || stalled.LastSeen != stalledAt {
		t.Errorf("stalled row = %+v, want unresponsive with last_seen %d", stalled, stalledAt)
	}
	check(path+"&dir=work", "a_live", "z_live")
	check(path + "&dir=elsewhere")
	check(path+"&title=review", "z_live")
	check(route + "?ids=")
	check(route + "?ids=+%2C+")

	response := filteredQueryAtEdge(t, handler, path, "a_live", "OUT")
	edgeRows := readFilteredQuery[[]listenerwire.SessionInfo](t, response.Result(), path, http.StatusOK)
	if len(edgeRows) != 1 || edgeRows[0].SessionID != "a_live" {
		t.Errorf("GET %s at the edge = %+v, want only a_live", path, edgeRows)
	}
}

func TestTheSessionListEndsAnEdgeCallersConfirmingReadsAfterTwoSecondsInAll(t *testing.T) {
	t.Parallel()
	relay := testnats.StartUnansweredRelayOn(t, testnats.URL(t), "$JS.API.STREAM.MSG.GET.KV_"+bus.SessionBucket)
	d, _ := stalledSessionsRigOn(t, relay.URL())
	for _, sessionID := range []string{"a_live", "b_live"} {
		register(t, d, sessionID, session.SessionEntry{MachineID: "test-machine", Projects: []string{"OUT"}})
	}
	fake := clocktest.New(time.Unix(0, 0))
	d.clock = fake
	routes := v1Routes(t, d)

	const asked = "GET /v1/sessions at the edge"
	held, release := newRelease(t)
	relay.HoldNext(held)
	limit := fake.Now().Add(2 * time.Second)
	caller := ciphertoken.Caller{Session: "a_live", ProjectScope: ciphertoken.ProjectScopeNamed, Projects: []string{"OUT"}}
	request := httptest.NewRequestWithContext(withEdgeHold(withBrokerCaller(t.Context(), caller), logging.New("test")), http.MethodGet, "/v1/sessions", nil)
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		routes.ServeHTTP(response, request)
		answered <- response
	}()
	testnats.AwaitSent(t, relay, 1, asked, answered)
	fake.AwaitArmedAt(t, "the limit of the reads that confirm both sessions", limit)
	fake.Advance(time.Second)
	relay.Arm(1)
	release()
	testnats.AwaitSent(t, relay, 1, asked, answered)
	if armed := fake.Armed(); !slices.EqualFunc(armed, []time.Time{limit}, time.Time.Equal) {
		t.Fatalf("during the second read, 1 s after the first began, the limits armed end at %v, want %v alone", armed, limit)
	}
	fake.Advance(time.Second)
	wantWriteBusUnanswered(t, asked, testwait.Receive(t, asked+" to answer 2 s after its first read began", answered))
}

func TestTheSessionsQueryRefusesMoreIdsThanItsBound(t *testing.T) {
	t.Parallel()
	d, _ := stalledSessionsRig(t)
	handler := sessionsHandler(d)
	get := func(path string) *http.Response {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, path, nil))
		return response.Result()
	}

	ids := make([]string, 201)
	for i := range ids {
		ids[i] = fmt.Sprintf("unknown-%d", i)
	}
	const route = "/v1/sessions?ids="
	atBound := route + strings.Join(ids[:200], ",")
	for _, path := range []string{atBound, atBound + ",,unknown-0"} {
		rows := readFilteredQuery[[]listenerwire.SessionInfo](t, get(path), path, http.StatusOK)
		if rows == nil || len(rows) != 0 {
			t.Errorf("GET at the bound = %+v, want an empty array for unknown ids", rows)
		}
	}
	pastBound := route + strings.Join(ids, ",")
	answer := readFilteredQuery[listenerwire.APIError](t, get(pastBound), pastBound, http.StatusBadRequest)
	if !strings.Contains(answer.Error, "200") || !strings.Contains(answer.Error, "ids") || !slices.Equal(answer.Expected, []string{"ids"}) {
		t.Errorf("GET past the bound = %+v, want an error naming 200 and expecting ids", answer)
	}

	t.Run("repeated ids parameter", func(t *testing.T) {
		path := route + "a&ids=b"
		answer := readFilteredQuery[listenerwire.APIError](t, get(path), path, http.StatusBadRequest)
		if !strings.Contains(answer.Error, "ids") || !slices.Equal(answer.Expected, []string{"ids"}) {
			t.Errorf("GET %s = %+v, want an error naming and expecting ids", path, answer)
		}
	})
}

func TestTheSessionListGivesDispatchThePrincipalsVerifiedProjectsOfABrokerRegistration(t *testing.T) {
	t.Parallel()
	d, _ := stalledSessionsRig(t)
	d.dispatchPrincipal = testDispatchPrincipal
	register(t, d, "ses_broker", session.SessionEntry{MachineID: "test-machine", BrokerToken: true, Projects: []string{"PRIV"}})
	register(t, d, "ses_shared", session.SessionEntry{MachineID: "test-machine", Projects: []string{"PRIV"}})
	register(t, d, "ses_unscoped", session.SessionEntry{MachineID: "test-machine", BrokerToken: true})

	listed := func(principal string) map[string]*[]string {
		t.Helper()
		ctx := testwait.Context(t)
		if principal != "" {
			ctx = withVerifiedPrincipal(ctx, principal)
		}
		response := httptest.NewRecorder()
		sessionsHandler(d).ServeHTTP(response, httptest.NewRequestWithContext(ctx, http.MethodGet, "/v1/sessions", nil))
		rows := readFilteredQuery[[]listenerwire.SessionInfo](t, response.Result(), "/v1/sessions", http.StatusOK)
		projects := make(map[string]*[]string, len(rows))
		for _, row := range rows {
			projects[row.SessionID] = row.Projects
		}
		if len(projects) != 3 {
			t.Fatalf("GET /v1/sessions as %q listed %v, want the three registrations", principal, rows)
		}
		return projects
	}

	byDispatch := listed(testDispatchPrincipal)
	if got := byDispatch["ses_broker"]; got == nil || !slices.Equal(*got, []string{"PRIV"}) {
		t.Errorf("Dispatch reads the broker registration's projects as %v, want [PRIV]", got)
	}
	for _, id := range []string{"ses_shared", "ses_unscoped"} {
		if got := byDispatch[id]; got != nil {
			t.Errorf("Dispatch reads projects %v on %s, whose projects the listener did not verify; want none", *got, id)
		}
	}
	for _, principal := range []string{"", "system:serviceaccount:example-ns:someone-else"} {
		for id, got := range listed(principal) {
			if got != nil {
				t.Errorf("caller %q reads projects %v on %s; only Dispatch's principal reads them", principal, *got, id)
			}
		}
	}
}
