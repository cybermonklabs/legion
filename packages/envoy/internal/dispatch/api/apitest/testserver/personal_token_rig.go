//go:build testhooks

package testserver

import (
	"net/http"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

var personalTokenPatterns = []string{
	"/api/v1/me/agent-tokens", "/api/v1/me/agent-tokens/{id}",
	"/api/v2/me/agent-tokens", "/api/v2/me/agent-tokens/{id}",
	"/api/v1/me/answers", "/api/v2/me/answers",
	"/api/v1/me/agreements", "/api/v1/asks/{id}/agreement",
}

type PersonalTokenRig struct {
	AccessFixture
	Served *api.ServerForTest
}

func NewPersonalTokenRig(t *testing.T) PersonalTokenRig {
	t.Helper()
	handler, database, deps, served := NewRegisteredTestServer(t, TestServerOptions{})
	for _, person := range []string{apitest.AccessOwner, apitest.AccessFull} {
		SeedMember(t, database, deps, person, "full", "")
	}
	apitest.SeedExec(t, database, "close the token tables to requests",
		`revoke all on agent_tokens, agent_read_tokens from dispatch_app`)
	return PersonalTokenRig{AccessFixture: AccessFixture{Handler: handler, Database: database, Deps: deps}, Served: served}
}

func (rig PersonalTokenRig) On(t *testing.T, database *store.Store) http.Handler {
	t.Helper()
	deps := rig.Deps
	deps.Store = database
	requests := map[string]core.ApiRoute{}
	for _, route := range api.ServerRoutesForTest(DirectServer(deps)) {
		requests[route.Method+" "+route.Pattern] = route
	}
	seeing := func(name string, r *http.Request) *http.Request {
		viewer, err := rig.Served.CallerViewer(r)
		if err != nil {
			t.Errorf("read what the caller of %s sees: %v", name, err)
			return r
		}
		return r.WithContext(store.WithViewer(r.Context(), store.Viewer{
			Sees: viewer.Sees, Person: viewer.Person, Session: viewer.Session, Open: viewer.Open,
		}))
	}
	mux := http.NewServeMux()
	mux.Handle("/", rig.Handler)
	for _, route := range api.ServerRoutesForTest(rig.Served) {
		if !slices.Contains(personalTokenPatterns, route.Pattern) {
			continue
		}
		name := route.Method + " " + route.Pattern
		request := requests[name]
		route.Handler = func(w http.ResponseWriter, r *http.Request) { request.Handler(w, seeing(name, r)) }
		if authorize := request.AuthorizeStoredSuccess; authorize != nil {
			route.AuthorizeStoredSuccess = func(w http.ResponseWriter, r *http.Request, stored []byte) bool {
				return authorize(w, seeing(name, r), stored)
			}
		}
		mux.HandleFunc(name, api.ServerRouteHandlerForTest(rig.Served, route))
	}
	return mux
}

func (rig PersonalTokenRig) OnRequests(t *testing.T) http.Handler {
	t.Helper()
	return rig.On(t, storetest.Request(t, rig.Database))
}

func (rig PersonalTokenRig) HideContentOfUnseenIssues(t *testing.T) {
	t.Helper()
	apitest.SeedExec(t, rig.Database, "hide the asks of unseen issues, and the marks and answers on them", `
		alter table asks enable row level security;
		create policy asks_of_seen_issues on asks to dispatch_app
			using (issue_key is null or exists (select from issues where issues.key = asks.issue_key));
		alter table answer_agreements enable row level security;
		create policy marks_on_seen_asks on answer_agreements to dispatch_app
			using (exists (select from asks where asks.id = answer_agreements.ask_id));
		alter table person_answers enable row level security;
		create policy answers_to_seen_asks on person_answers to dispatch_app
			using (exists (select from asks where asks.id = person_answers.ask_id));
	`)
}

func (rig PersonalTokenRig) AskOf(t *testing.T, issue, person string) string {
	t.Helper()
	ask := OpenAskAs(t, rig.Handler, issue, "session-asking", "Which transport?")
	apitest.HandAskOn(t, rig.Handler, ask, person, apitest.AccessOwner)
	return ask
}

func (rig PersonalTokenRig) Admit(t *testing.T, project, person string) {
	t.Helper()
	apitest.AccessWrite(t, rig.Database, "name "+person+" on "+project+"'s access list", func(tx pgx.Tx) error {
		_, _, err := access.AddPrincipal(t.Context(), tx, rig.Deps.Events, project, access.PrincipalPerson, person, model.Actor{Kind: "user", ID: apitest.AccessOwner})
		return err
	})
}
