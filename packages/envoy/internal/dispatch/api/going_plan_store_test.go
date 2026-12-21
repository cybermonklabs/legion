package api

import (
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	e4PlanWords = "Rename the ferry issues"
	e4PlanPath  = "/people/e4-raw-path-marker"
	e4PlanBlock = "e4-raw-selection-marker"
)

func e4StartRun(t *testing.T, mux http.Handler, db *store.Store, login string) string {
	t.Helper()
	res := dispatchRequest(t, mux, http.MethodPost, commandBarRuns, goingRunInput{
		Words: e4PlanWords, Context: &goingContextInput{Path: e4PlanPath, Block: e4PlanBlock},
	}, login)
	if res.Code != http.StatusCreated {
		t.Fatalf("create run as %s: %d %s", login, res.Code, res.Body)
	}
	id := decodeBody[struct{ ID string }](t, res).ID
	var path, block string
	if err := db.Pool.QueryRow(t.Context(), `select context->>'path', context->>'block' from going_runs where id = $1`, id).Scan(&path, &block); err != nil || path != e4PlanPath || block != e4PlanBlock {
		t.Fatalf("raw context fixture did not persist both markers: path=%q block=%q err=%v", path, block, err)
	}
	return id
}

func e4Lease(t *testing.T, served *server, id string) (agentwire.Client, agentwire.CallRequest) {
	t.Helper()
	listener, err := served.listenAgentAtItsDirectory("")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close(clock.Real(), time.Now().Add(time.Second)) })
	client := agentwire.Client{Path: listener.Path(), Secret: listener.Secret()}
	claim, err := client.Claim(t.Context(), agentwire.ClaimRequest{Instance: "e4-plan-store"})
	if err != nil || claim.Run == nil || claim.Run.ID != id {
		t.Fatalf("lease = %+v, %v; want run %s", claim.Run, err, id)
	}
	return client, agentwire.CallRequest{Run: id, LeaseToken: claim.Run.LeaseToken, Step: 1, Call: 1, Kind: agentwire.KindPlan}
}

func e4Rename(t *testing.T, issue, title string, needs ...int) agentwire.PlanChange {
	t.Helper()
	args, err := json.Marshal(map[string]string{"issue": issue, "title": title})
	if err != nil {
		t.Fatal(err)
	}
	return agentwire.PlanChange{Tool: "dispatch_issue_update", Arguments: args, Needs: needs}
}

func e4IssueTitle(t *testing.T, mux http.Handler, issue, login, want string) {
	t.Helper()
	res := dispatchRequest(t, mux, http.MethodGet, "/api/v2/issues/"+issue, nil, login)
	if res.Code != http.StatusOK || decodeBody[struct{ Title string }](t, res).Title != want {
		t.Fatalf("read %s as %s: %d %s; want title %q", issue, login, res.Code, res.Body, want)
	}
}

type e4PlanView struct {
	Run     string `json:"run"`
	Plan    int    `json:"plan"`
	State   string `json:"state"`
	Summary string `json:"summary"`
	Version string `json:"version"`
	Rows    []struct {
		Row   int    `json:"row"`
		Tool  string `json:"tool"`
		State string `json:"state"`
		Needs []int  `json:"needs"`
	} `json:"rows"`
}

func e4RunView(t *testing.T, mux http.Handler, id, login string) json.RawMessage {
	t.Helper()
	res := dispatchRequest(t, mux, http.MethodGet, commandBarRuns+"/"+id, nil, login)
	if res.Code != http.StatusOK {
		t.Fatalf("read run as %s: %d %s", login, res.Code, res.Body)
	}
	view := decodeBody[struct {
		ID, Words string
		Plan      json.RawMessage
	}](t, res)
	if view.ID != id || view.Words != e4PlanWords {
		t.Fatalf("read wrong run: %s", res.Body)
	}
	e4NoRawContext(t, res.Body.String())
	return view.Plan
}

func e4NoRawContext(t *testing.T, body string) {
	t.Helper()
	if strings.Contains(body, `"context":`) || strings.Contains(body, e4PlanPath) || strings.Contains(body, e4PlanBlock) {
		t.Errorf("run response exposed raw saved context: %s", body)
	}
}

func TestE4AgentStoresOrderedPendingPlanAndOwnerReadsIt(t *testing.T) {
	t.Parallel()
	mux, db, _, served := newRegisteredTestServer(t, testServerOptions{})
	const firstTitle, secondTitle = "First ferry issue", "Second ferry issue"
	const firstNew, secondNew = "Z first proposed title", "A second proposed title"
	const summary = "E4 Alice-only pending plan"
	first := createTestIssue(t, mux, "FERRY", firstTitle)
	second := createProjectIssue(t, mux, "FERRY", secondTitle, "")
	e4IssueTitle(t, mux, first, "alice", firstTitle)
	e4IssueTitle(t, mux, second, "alice", secondTitle)
	id := e4StartRun(t, mux, db, "alice")
	client, request := e4Lease(t, served, id)
	request.Proposal = &agentwire.PlanProposal{Summary: summary, Changes: []agentwire.PlanChange{
		e4Rename(t, first, firstNew), e4Rename(t, second, secondNew, 0),
	}}
	var initial agentwire.PlanAnswer
	for attempt := range 2 {
		got, err := client.Call(t.Context(), request)
		var answer agentwire.PlanAnswer
		if err != nil || got.Status != http.StatusOK || got.Cut || json.Unmarshal(got.Body, &answer) != nil {
			t.Fatalf("authorized plan call %d: status=%d body=%s err=%v; want a stored pending plan", attempt+1, got.Status, got.Body, err)
		}
		if answer.Plan != 1 || len(answer.Rows) != 2 || len(answer.Run) != 0 ||
			answer.Rows[0].Row != 0 || answer.Rows[1].Row != 1 {
			t.Fatalf("plan call returned wrong row order or offered rows to execute: %s", got.Body)
		}
		if attempt == 0 {
			initial = answer
		} else if !reflect.DeepEqual(initial, answer) {
			t.Fatalf("same leased step did not return the original plan: first=%+v replay=%+v", initial, answer)
		}
	}
	different := request
	different.Proposal = &agentwire.PlanProposal{Summary: "A different proposal for the same step", Changes: request.Proposal.Changes}
	_, err := client.Call(t.Context(), different)
	requireAgentCode(t, err, agentwire.CodeCallRefused)
	var plans, frames int
	if err := db.Pool.QueryRow(t.Context(), `select
		(select count(*) from going_plans where run_id = $1),
		(select count(*) from going_run_events where run_id = $1 and name = 'plan')`, id).Scan(&plans, &frames); err != nil || plans != 1 || frames != 1 {
		t.Fatalf("plan replay persisted %d plans and %d plan frames: %v; want one of each", plans, frames, err)
	}
	var numbers []int32
	var titles, states []string
	if err := db.Pool.QueryRow(t.Context(), `select array_agg(row order by row),
		array_agg(change->'arguments'->>'title' order by row), array_agg(state order by row)
		from going_plan_rows where run_id = $1 and plan = 1`, id).Scan(&numbers, &titles, &states); err != nil ||
		!slices.Equal(numbers, []int32{0, 1}) || !slices.Equal(titles, []string{firstNew, secondNew}) || !slices.Equal(states, []string{"waiting", "waiting"}) {
		t.Fatalf("stored rows: numbers=%v titles=%v states=%v err=%v", numbers, titles, states, err)
	}

	path := commandBarRuns + "/" + id
	res := dispatchRequest(t, mux, http.MethodGet, path+"/plan", nil, "alice")
	if res.Code != http.StatusOK {
		t.Fatalf("owner plan GET: %d %s", res.Code, res.Body)
	}
	e4NoRawContext(t, res.Body.String())
	view := decodeBody[e4PlanView](t, res)
	if view.Run != id || view.Plan != 1 || view.Summary != summary || view.State != "waiting" || len(view.Rows) != 2 ||
		view.Rows[0].Row != 0 || view.Rows[1].Row != 1 || len(view.Rows[0].Needs) != 0 || !slices.Equal(view.Rows[1].Needs, []int{0}) {
		t.Fatalf("owner plan GET lost the plan, its order, or its dependency: %s", res.Body)
	}
	if view.Version == "" {
		t.Errorf("owner plan GET has no version: %s", res.Body)
	}
	for _, row := range view.Rows {
		if row.Tool != "dispatch_issue_update" || row.State != "waiting" {
			t.Errorf("owner plan GET returned wrong tool or non-pending row: %s", res.Body)
		}
	}
	var embedded e4PlanView
	if raw := e4RunView(t, mux, id, "alice"); json.Unmarshal(raw, &embedded) != nil || embedded.Plan != 1 || embedded.State != "waiting" {
		t.Errorf("owner run GET missed the pending plan: %s", raw)
	}
	if embedded.Version != view.Version {
		t.Errorf("the run and plan GET returned different versions: %q and %q", embedded.Version, view.Version)
	}
	for _, route := range []string{path, path + "/plan"} {
		res := dispatchRequest(t, mux, http.MethodGet, route, nil, "bob")
		if res.Code != http.StatusNotFound || !strings.Contains(res.Body.String(), `"GOING_RUN_NOT_FOUND"`) || strings.Contains(res.Body.String(), summary) {
			t.Errorf("foreign GET %s: %d %s; want only the run not found error", route, res.Code, res.Body)
		}
		e4NoRawContext(t, res.Body.String())
	}
	bob := e4StartRun(t, mux, db, "bob")
	if raw := e4RunView(t, mux, bob, "bob"); len(raw) != 0 && string(raw) != "null" {
		t.Errorf("Bob's own run picked up Alice's plan: %s", raw)
	}
	e4IssueTitle(t, mux, first, "alice", firstTitle)
	e4IssueTitle(t, mux, second, "alice", secondTitle)
}

func TestE4OwnerReadsRunWithoutPlanOrRawContext(t *testing.T) {
	t.Parallel()
	mux, db, _, _ := newRegisteredTestServer(t, testServerOptions{})
	id := e4StartRun(t, mux, db, "alice")
	if raw := e4RunView(t, mux, id, "alice"); len(raw) != 0 && string(raw) != "null" {
		t.Errorf("run without a plan returned one: %s", raw)
	}
	res := dispatchRequest(t, mux, http.MethodGet, commandBarRuns+"/"+id+"/plan", nil, "alice")
	if res.Code != http.StatusNotFound || !strings.Contains(res.Body.String(), `"GOING_PLAN_NOT_FOUND"`) {
		t.Errorf("owner plan GET on a run with no proposal: %d %s; want GOING_PLAN_NOT_FOUND", res.Code, res.Body)
	}
	e4NoRawContext(t, res.Body.String())
	stopped := dispatchRequest(t, mux, http.MethodPut, commandBarRuns+"/"+id+"/state", map[string]string{"state": "stopped"}, "alice")
	if stopped.Code != http.StatusOK {
		t.Fatalf("stop run: %d %s", stopped.Code, stopped.Body)
	}
	e4NoRawContext(t, stopped.Body.String())
}

func TestE4RefusedAgentPlanDoesNotPersistOrWrite(t *testing.T) {
	for _, tc := range []struct{ name, code string }{
		{"revoked grant", agentwire.CodeGrantEnded},
		{"other person's run", agentwire.CodeStaleLease},
		{"other person's grant", agentwire.CodeGrantEnded},
		{"forbidden target", agentwire.CodeCallRefused},
		{"invalid plan route", agentwire.CodeCallRefused},
		{"unapproved route call", agentwire.CodeWriteNotApproved},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mux, db, deps, served := newRegisteredTestServer(t, testServerOptions{})
			const publicTitle, privateTitle = "Public issue before refusal", "Private issue before refusal"
			public := createTestIssue(t, mux, "OPEN", publicTitle)
			seedMember(t, db, deps, "bob", "full", "")
			e4IssueTitle(t, mux, public, "bob", publicTitle)
			var private string
			if tc.name == "forbidden target" {
				private = createTestIssue(t, mux, "VAULT", privateTitle)
				seedExec(t, db, "make VAULT private", `update projects set owner='alice', visibility='private' where key='VAULT'`)
				e4IssueTitle(t, mux, private, "alice", privateTitle)
				// The issue detail handler reads known keys without checking project access.
				// Check this fixture against the same person/project authority as candidate reads.
				for _, login := range []string{"alice", "bob"} {
					caller, human, err := served.optionalActor(newDispatchRequest(t, http.MethodGet, "/api/v1/people", nil, login))
					if err != nil || !human {
						t.Fatalf("resolve %s: human=%t err=%v", login, human, err)
					}
					viewer, err := served.viewerOf(t.Context(), caller)
					if err != nil || !viewerReads(viewer, "OPEN") || viewerReads(viewer, "VAULT") != (login == "alice") {
						t.Fatalf("project access fixture for %s: %+v, %v; only Alice should see VAULT", login, viewer, err)
					}
				}
			}
			id := startCommandBarRun(t, mux, "bob")
			client, request := e4Lease(t, served, id)
			first := e4Rename(t, public, "Must not write the first row")
			request.Proposal = &agentwire.PlanProposal{Summary: "Must not save any row", Changes: []agentwire.PlanChange{first}}
			switch tc.name {
			case "revoked grant":
				seedExec(t, db, "revoke Bob's run grant", `delete from going_run_grants where run_id = $1`, id)
			case "other person's run":
				request.Run = startCommandBarRun(t, mux, "alice")
			case "other person's grant":
				seedExec(t, db, "replace the run grant with Alice's", `update going_run_grants set login = 'alice' where run_id = $1`, id)
			case "forbidden target":
				request.Proposal.Changes = append(request.Proposal.Changes, e4Rename(t, private, "Must not write hidden target"))
			case "invalid plan route":
				request.Proposal.Changes = append(request.Proposal.Changes, agentwire.PlanChange{Tool: "dispatch_whoami", Arguments: json.RawMessage(`{}`)})
			case "unapproved route call":
				request.Kind, request.Tool, request.Arguments, request.Proposal = agentwire.KindRoute, first.Tool, first.Arguments, nil
				request.Row = &agentwire.PlanRow{Plan: 1, Row: 0}
			}
			got, err := client.Call(t.Context(), request)
			if got.Status != 0 || len(got.Body) != 0 {
				t.Errorf("refused call returned a result: %+v", got)
			}
			e4NoPlanWrites(t, db)
			e4IssueTitle(t, mux, public, "bob", publicTitle)
			if private != "" {
				e4IssueTitle(t, mux, private, "alice", privateTitle)
			}
			requireAgentCode(t, err, tc.code)
		})
	}
}

func e4NoPlanWrites(t *testing.T, db *store.Store) {
	t.Helper()
	ctx := t.Context()
	for _, table := range []string{"going_plans", "going_plan_rows"} {
		var exists bool
		if err := db.Pool.QueryRow(ctx, `select to_regclass($1) is not null`, table).Scan(&exists); err != nil {
			t.Fatal(err)
		}
		// Before the migration there can be no rows. After it, check both tables directly.
		if exists {
			var count int
			if err := db.Pool.QueryRow(ctx, `select count(*) from `+table).Scan(&count); err != nil || count != 0 {
				t.Errorf("refusal left %d rows in %s: %v", count, table, err)
			}
		}
	}
	var frames int
	if err := db.Pool.QueryRow(ctx, `select count(*) from going_run_events where name = 'plan'`).Scan(&frames); err != nil || frames != 0 {
		t.Errorf("refusal left %d plan events: %v", frames, err)
	}
}
