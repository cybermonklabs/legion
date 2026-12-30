//go:build testhooks

package testserver

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type CommandWitness struct {
	Db          *store.Store
	Alice, Bob  http.Handler
	Handler     http.Handler
	AliceCookie *http.Cookie
	Server      *api.ServerForTest
}

func NewCommandWitness(t *testing.T) CommandWitness {
	t.Helper()
	return NewCookieCommandWitness(t, storetest.Open(t), false)
}

func NewCookieCommandWitness(t *testing.T, db *store.Store, testHooks bool) CommandWitness {
	t.Helper()
	people := peoplestore.NewPgPeopleStore(db.Pool, apitest.TestSigningKey, nil)
	sessions := peoplestore.NewPgSessionStore(db.Pool)
	mux, _, _, served := NewRegisteredTestServer(t, TestServerOptions{Store: db, TestHooks: testHooks, Identity: identity.CookieIdentity{
		SigningKey: apitest.TestSigningKey, Sessions: sessions,
		Membership: &identity.Membership{People: people},
	}})
	signIn := func(login string) (*http.Cookie, http.Handler) {
		t.Helper()
		if err := people.SignIn(t.Context(), login, "fixture-refresh-token", login); err != nil {
			t.Fatal(err)
		}
		generation, err := sessions.EnsureSession(t.Context(), login)
		if err != nil {
			t.Fatal(err)
		}
		cookie, err := http.ParseSetCookie(auth.IssueSessionCookie(login, generation, apitest.TestSigningKey, false))
		if err != nil {
			t.Fatal(err)
		}
		return cookie, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r.AddCookie(cookie)
			mux.ServeHTTP(w, r.WithContext(t.Context()))
		})
	}
	aliceCookie, alice := signIn(apitest.CommandWitnessAlice)
	_, bob := signIn(apitest.CommandWitnessBob)
	return CommandWitness{Db: db, Alice: alice, Bob: bob, Handler: mux, AliceCookie: aliceCookie, Server: served}
}

func (w CommandWitness) Issues(t *testing.T) []apitest.CommandIssue {
	t.Helper()
	rows, err := w.Db.Pool.Query(t.Context(), `select key, title, coalesce(parent_key, ''), status, last_seq
		from issues where project_key = $1 order by key`, apitest.CommandWitnessProject)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var issues []apitest.CommandIssue
	for rows.Next() {
		var issue apitest.CommandIssue
		if err := rows.Scan(&issue.Key, &issue.Title, &issue.Parent, &issue.Status, &issue.Seq); err != nil {
			t.Fatal(err)
		}
		issues = append(issues, issue)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(issues) == 0 {
		t.Fatal("the PostgreSQL witness found no issue fixtures")
	}
	return issues
}

func (w CommandWitness) Unchanged(t *testing.T, before []apitest.CommandIssue) {
	t.Helper()
	if after := w.Issues(t); !slices.Equal(after, before) {
		t.Fatalf("command unexpectedly wrote an issue or issue event:\nbefore %+v\nafter  %+v", before, after)
	}
}

func (w CommandWitness) NewChild(t *testing.T, title, parent string) string {
	t.Helper()
	res := apitest.DispatchRequest(t, w.Alice, http.MethodPost, "/api/v2/issues", map[string]string{
		"project": apitest.CommandWitnessProject, "title": title, "parent": parent,
	}, "")
	apitest.RequireCommandStatus(t, "seed child issue", res, http.StatusCreated)
	return apitest.DecodeBody[struct{ Key string }](t, res).Key
}

func (w CommandWitness) ReadPlan(t *testing.T, path string) goingplan.Plan {
	t.Helper()
	res := apitest.DispatchRequest(t, w.Alice, http.MethodGet, path+"/plan", nil, "")
	apitest.RequireCommandStatus(t, "read stored plan", res, http.StatusOK)
	plan := apitest.DecodeBody[goingplan.Plan](t, res)
	if plan.Version == "" || len(plan.Rows) == 0 {
		t.Fatalf("plan has no presented version or rows: %s", res.Body)
	}
	return plan
}

func (w CommandWitness) Propose(t *testing.T, words string, changes ...agentwire.PlanChange) (string, agentwire.Client) {
	t.Helper()
	created := apitest.DispatchRequest(t, w.Alice, http.MethodPost, apitest.CommandBarRuns, api.GoingRunInputForTest{Words: words}, "")
	apitest.RequireCommandStatus(t, "start command run", created, http.StatusCreated)
	id := apitest.DecodeBody[struct{ ID string }](t, created).ID
	client, request := E4Lease(t, w.Server, id)
	request.Proposal = &agentwire.PlanProposal{Summary: words, Changes: changes}
	answer, err := client.Call(t.Context(), request)
	if err != nil || answer.Status != http.StatusOK || answer.Cut {
		t.Fatalf("store real E4 proposal: HTTP %d %s, %v", answer.Status, answer.Body, err)
	}
	var plan agentwire.PlanAnswer
	if err := json.Unmarshal(answer.Body, &plan); err != nil || len(plan.Rows) != len(changes) || len(plan.Run) != 0 {
		t.Fatalf("Ask proposal must store all rows and release none for execution: %s, %v", answer.Body, err)
	}
	_, err = client.Call(t.Context(), agentwire.CallRequest{Run: id, LeaseToken: request.LeaseToken,
		Step: 2, Call: 1, Kind: agentwire.KindRoute, Tool: changes[0].Tool, Arguments: changes[0].Arguments,
		Row: &agentwire.PlanRow{Plan: plan.Plan, Row: 0}})
	apitest.RequireAgentCode(t, err, agentwire.CodeWriteNotApproved)
	return apitest.CommandBarRuns + "/" + id, client
}

func (w CommandWitness) Review(t *testing.T, path string, plan goingplan.Plan, rows ...apitest.CommandTick) *httptest.ResponseRecorder {
	t.Helper()
	return apitest.DispatchRequest(t, w.Alice, http.MethodPut, path+"/plan-review", struct {
		Decision string                `json:"decision"`
		Plan     int                   `json:"plan"`
		Version  string                `json:"version"`
		Rows     []apitest.CommandTick `json:"rows,omitempty"`
	}{"approve", plan.Number, plan.Version, rows}, "")
}
