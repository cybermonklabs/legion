package api

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/roleservicetest"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const rosterMachine = "example-dispatch"

type toldHolderPages struct {
	mu    sync.Mutex
	after map[string]native.RoleHoldersAnswer
}

func (p *toldHolderPages) tell(after string, page native.RoleHoldersAnswer) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.after == nil {
		p.after = map[string]native.RoleHoldersAnswer{}
	}
	p.after[after] = page
}

func (p *toldHolderPages) withhold(after string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.after, after)
}

func (p *toldHolderPages) Read(context.Context, string, []byte) (envoybus.RoleServiceAnswer, error) {
	return envoybus.RoleServiceAnswer{}, errors.New("a list asks who holds one role")
}

func (p *toldHolderPages) Holders(_ context.Context, authority string, body []byte) (envoybus.RoleServiceAnswer, error) {
	if err := roleservicetest.CallRefusal(rosterMachine, authority); err != nil {
		return envoybus.RoleServiceAnswer{}, err
	}
	request, err := native.DecodeRoleHoldersRequest(body)
	if err != nil {
		return envoybus.RoleServiceAnswer{}, err
	}
	p.mu.Lock()
	page, told := p.after[request.After]
	p.mu.Unlock()
	if !told {
		return envoybus.RoleServiceAnswer{}, context.DeadlineExceeded
	}
	answer, err := native.EncodeRoleHoldersAnswer(page)
	return envoybus.RoleServiceAnswer{Body: answer}, err
}

func holdersPage(next string, holders ...native.RoleHeldBy) native.RoleHoldersAnswer {
	return native.RoleHoldersAnswer{Result: native.RoleHoldersResultPage, Next: next, Holders: holders}
}

func heldBy(role, session string) native.RoleHeldBy {
	return native.RoleHeldBy{
		HeldRole: native.HeldRole{Role: role, Project: contracts.NoProject, HolderEpoch: 1}, Session: session, ClientInstanceID: "process-of-" + session,
	}
}

func rolesOfAgents(t *testing.T, handler http.Handler, version string) map[string][]string {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, "/api/"+version+"/agents", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read the %s list of agents: status=%d body=%s", version, response.Code, response.Body.String())
	}
	var agents []agentResponse
	if version == "v1" {
		agents = decodeBody[[]agentResponse](t, response)
	} else {
		agents = decodeBody[page[agentResponse]](t, response).Items
	}
	roles := map[string][]string{}
	for _, agent := range agents {
		roles[agent.SessionID] = agent.Roles
	}
	return roles
}

func TestTheRosterJoinsBothSides(t *testing.T) {
	t.Parallel()
	const (
		bothSides, listAlone       = "both-sides", "list-alone"
		serviceAlone, stoppedHolds = "service-alone", "stopped-holds"
		former, present            = "ses-former", "ses-present"
	)
	roster := &fakeRoster{}
	roster.set(former, bothSides, listAlone)
	roster.set(present)
	pages := &toldHolderPages{}
	first := holdersPage(bothSides, heldBy(bothSides, present))
	second := holdersPage("", heldBy(serviceAlone, present), heldBy(stoppedHolds, "ses-stopped"))
	pages.tell("", first)
	pages.tell(bothSides, second)

	caller, err := envoy.NewRoleCaller(rosterMachine)
	if err != nil {
		t.Fatal(err)
	}
	held := clocktest.Held()
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{
		envoyURL: rosterListenerURL(t, roster), clock: held,
		roleHolders: envoy.NewRoleReader(caller, pages, held, slog.New(slog.DiscardHandler)),
	})
	served.rosters.ttl, served.rosters.silenceTTL = 0, 0
	issues := map[string]string{}
	for _, role := range []string{bothSides, listAlone, serviceAlone, stoppedHolds} {
		issues[role] = routedIssueKey(t, handler, "role:"+role)
	}
	requireJoined := func(t *testing.T) {
		t.Helper()
		requireReach(t, handler, issues[bothSides], "live", present, "")
		requireReach(t, handler, issues[listAlone], "live", former, "")
		requireReach(t, handler, issues[serviceAlone], "live", present, "")
		requireReach(t, handler, issues[stoppedHolds], "no_holder", "", "")
		for _, version := range []string{"v1", "v2"} {
			got := rolesOfAgents(t, handler, version)
			want := map[string][]string{former: {listAlone}, present: {bothSides, serviceAlone}}
			if !maps.EqualFunc(got, want, slices.Equal) {
				t.Errorf("the %s list gives the agents the roles %v, want %v", version, got, want)
			}
		}
	}
	requireUnread := func(t *testing.T) {
		t.Helper()
		for role, issue := range issues {
			t.Log(role)
			requireReach(t, handler, issue, "unknown", "", "unreachable")
		}
		for _, version := range []string{"v1", "v2"} {
			if response := dispatchRequest(t, handler, http.MethodGet, "/api/"+version+"/agents", nil, "alice"); response.Code != http.StatusServiceUnavailable ||
				!strings.Contains(response.Body.String(), `"code":"ENVOY_UNAVAILABLE"`) {
				t.Errorf("the %s list of agents answers %d %s, want 503 ENVOY_UNAVAILABLE", version, response.Code, response.Body.String())
			}
		}
	}

	t.Run("both sides answer", requireJoined)
	t.Run("the second page gets no answer", func(t *testing.T) {
		pages.withhold(bothSides)
		requireUnread(t)
		pages.tell(bothSides, second)
		requireJoined(t)
	})
	t.Run("the role service cannot say", func(t *testing.T) {
		pages.tell("", native.RoleHoldersAnswer{Result: native.RoleHoldersResultUnavailable, RetryAfterMs: 1000})
		requireUnread(t)
		pages.tell("", first)
		requireJoined(t)
	})
	t.Run("the listener does not answer", func(t *testing.T) {
		roster.down.Store(true)
		requireUnread(t)
		roster.down.Store(false)
		requireJoined(t)
	})
}
