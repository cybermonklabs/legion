package api

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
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
	testcleanup.Add(t, func() { listener.Close(clock.Real(), time.Now().Add(time.Second)) })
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
	t.Parallel()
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

func TestE4PlanAuthorityHidesAnExistingPrivateBlocker(t *testing.T) {
	t.Parallel()
	mux, db, deps, served := newRegisteredTestServer(t, testServerOptions{})
	issue := createTestIssue(t, mux, "OPEN", "Public dependent")
	kept := createProjectIssue(t, mux, "OPEN", "Visible existing blocker", "")
	added := createProjectIssue(t, mux, "OPEN", "Visible new blocker", "")
	hidden := createTestIssue(t, mux, "VAULT", "Blocker that will become private")
	seedMember(t, db, deps, "bob", "full", "")
	linked := dispatchRequest(t, mux, http.MethodPatch, "/api/v1/issues/"+issue,
		map[string][]string{"blocked_by": {kept, hidden}}, "alice")
	if linked.Code != http.StatusOK {
		t.Fatalf("link both existing blockers while public: %d %s", linked.Code, linked.Body)
	}
	id := e4StartRun(t, mux, db, "bob")
	client, req := e4Lease(t, served, id)
	args, err := json.Marshal(map[string]any{"issue": issue, "blocked_by": []string{added}})
	if err != nil {
		t.Fatal(err)
	}
	req.Proposal = &agentwire.PlanProposal{Summary: "Add the visible blocker", Changes: []agentwire.PlanChange{
		{Tool: "dispatch_issue_blocker_add", Arguments: args},
	}}
	read := func() agentwire.CallAnswer {
		t.Helper()
		reply, err := client.Call(t.Context(), req)
		if err != nil || reply.Status != http.StatusOK || reply.Cut {
			t.Fatalf("step %d did not store a visible blocker proposal: status=%d body=%s err=%v", req.Step, reply.Status, reply.Body, err)
		}
		return reply
	}
	var public agentwire.PlanAnswer
	first := read()
	if err := json.Unmarshal(first.Body, &public); err != nil || len(public.Rows) != 1 {
		t.Fatalf("public control must return one row: %s, %v", first.Body, err)
	}
	e4RequireBlockers(t, "socket before project became private", public.Rows[0].Now, kept, hidden)

	seedExec(t, db, "make the existing blocker private", `update projects set owner='alice', visibility='private' where key='VAULT'`)
	e4RequireProjectAccess(t, served, "bob", "VAULT", false)
	e4RequireProjectAccess(t, served, "bob", "OPEN", true)
	e4RequireProjectAccess(t, served, "alice", "VAULT", true)
	var stillLinked bool
	if err := db.Pool.QueryRow(t.Context(), `select exists (
		select from issue_links where issue_key=$1 and target_key=$2 and kind='blocked_by'
	)`, issue, hidden).Scan(&stillLinked); err != nil || !stillLinked {
		t.Fatalf("private blocker must still be linked: %t, %v", stillLinked, err)
	}

	var replay agentwire.PlanAnswer
	saved := read()
	if err := json.Unmarshal(saved.Body, &replay); err != nil || replay.Plan != 1 || len(replay.Rows) != 1 {
		t.Fatalf("socket did not replay plan 1: %s, %v", saved.Body, err)
	}
	e4RequireBlockers(t, "replayed socket before", replay.Rows[0].Now, kept)
	if strings.Contains(string(saved.Body), hidden) {
		t.Errorf("socket replay disclosed the existing private blocker %s: %s", hidden, saved.Body)
	}
	e4RequirePlanCounts(t, db, id, e4PlanCounts{1, 1, 1})
	reopened := dispatchRequest(t, mux, http.MethodGet, commandBarRuns+"/"+id+"/plan", nil, "bob")
	var savedPlan struct {
		Plan int
		Rows []struct{ Before, After json.RawMessage }
	}
	if reopened.Code != http.StatusOK || json.Unmarshal(reopened.Body.Bytes(), &savedPlan) != nil || savedPlan.Plan != 1 || len(savedPlan.Rows) != 1 {
		t.Fatalf("opening the saved plan after access changed: %d %s", reopened.Code, reopened.Body)
	}
	if strings.Contains(reopened.Body.String(), hidden) {
		t.Errorf("opening the saved plan disclosed the private blocker %s: %s", hidden, reopened.Body)
	}
	e4RequireBlockers(t, "reopened before", savedPlan.Rows[0].Before, kept)
	e4RequireBlockers(t, "reopened after", savedPlan.Rows[0].After, kept, added)

	req.Step++
	reply := read()
	var plan agentwire.PlanAnswer
	if err := json.Unmarshal(reply.Body, &plan); err != nil || plan.Plan != 2 || len(plan.Rows) != 1 {
		t.Fatalf("socket did not return the new plan's row: %s, %v", reply.Body, err)
	}
	if strings.Contains(string(reply.Body), hidden) {
		t.Errorf("socket disclosed the existing private blocker %s: %s", hidden, reply.Body)
	}
	e4RequireBlockers(t, "socket now", plan.Rows[0].Now, kept)

	path := commandBarRuns + "/" + id
	get := dispatchRequest(t, mux, http.MethodGet, path+"/plan", nil, "bob")
	if get.Code != http.StatusOK {
		t.Fatalf("owner plan GET: %d %s", get.Code, get.Body)
	}
	for _, response := range []struct {
		surface string
		body    []byte
	}{{"plan GET", get.Body.Bytes()}, {"run GET", e4RunView(t, mux, id, "bob")}} {
		var view struct {
			Plan int
			Rows []struct{ Before, After json.RawMessage }
		}
		if err := json.Unmarshal(response.body, &view); err != nil || view.Plan != 2 || len(view.Rows) != 1 {
			t.Errorf("%s must return one row of plan 2: %s, %v", response.surface, response.body, err)
			continue
		}
		if strings.Contains(string(response.body), hidden) {
			t.Errorf("%s disclosed the existing private blocker %s: %s", response.surface, hidden, response.body)
		}
		e4RequireBlockers(t, response.surface+" before", view.Rows[0].Before, kept)
		e4RequireBlockers(t, response.surface+" after", view.Rows[0].After, kept, added)
	}
	var before, after, arguments []byte
	if err := db.Pool.QueryRow(t.Context(), `select shown->'before', shown->'after', change->'arguments'
		from going_plan_rows where run_id=$1 and plan=2 and row=0`, id).Scan(&before, &after, &arguments); err != nil {
		t.Fatal(err)
	}
	e4RequireBlockers(t, "stored before", before, kept)
	e4RequireBlockers(t, "stored after", after, kept, added)
	e4RequireBlockers(t, "stored delta arguments, not the visible replacement list", arguments, added)
}

func TestCommandTokenReviewKeepsItsRelationshipView(t *testing.T) {
	t.Parallel()
	for _, field := range []string{"needs_add", "parent"} {
		for _, concurrent := range []bool{false, true} {
			name := field
			if concurrent {
				name += "/changed_after_approval"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				w := newCommandWitness(t)
				privateParent := createTestIssue(t, w.bob, "VAULT", "Private parent")
				privateBlocker := createProjectIssue(t, w.bob, "VAULT", "Private blocker", "")
				later := createProjectIssue(t, w.bob, "VAULT", "Later private relationship", "")
				target := createTestIssue(t, w.alice, commandWitnessProject, "Original ferry timetable")
				added := createProjectIssue(t, w.alice, commandWitnessProject, "Another ferry timetable", "")
				patch := func(body map[string]any) {
					t.Helper()
					requireCommandStatus(t, "change target relationship", dispatchRequest(t, w.alice,
						http.MethodPatch, "/api/v2/issues/"+target, body, ""), http.StatusOK)
				}
				patch(map[string]any{"parent": privateParent, "blocked_by": []string{privateBlocker}, "priority": 2})
				s7Exec(t, w.db, `update projects set owner=$1, visibility='private' where key='VAULT'`, commandWitnessBob)
				seedMember(t, w.db, w.server.deps, commandWitnessAlice, "full", "VAULT")
				token := mintPersonalToken(t, w.alice, "", "restricted planner", []string{model.ScopePerson})
				hidden := privateBlocker
				if field == "parent" {
					hidden = privateParent
				}
				source := "/api/v2/issues/" + hidden
				requireCommandStatus(t, "approver can read the previous relationship", dispatchRequest(t, w.alice,
					http.MethodGet, source, nil, ""), http.StatusOK)
				requireCommandStatus(t, "original token cannot read it", agentRequest(t, w.handler,
					http.MethodGet, source, nil, token.Token), http.StatusNotFound)
				change := agentwire.PlanChange{Tool: "dispatch_issue_blocker_add", Arguments: commandJSON(t, map[string]any{
					"issue": target, "blocked_by": []string{added},
				})}
				if field == "parent" {
					change = agentwire.PlanChange{Tool: "dispatch_issue_update", Arguments: commandJSON(t, map[string]any{
						"issue": target, "parent": added,
					})}
				}
				path, client := proposeCommandWithToken(t, w, token, change)
				plan := w.readPlan(t, path)
				reviewed := w.review(t, path, plan, commandTick{Row: 0, Tick: true})
				requireCommandStatus(t, "approve under the original view", reviewed, http.StatusOK)
				approved := decodeBody[goingplan.Plan](t, reviewed)
				if approved.State != "approved" {
					t.Fatalf("unchanged reviewed values did not approve: %s", reviewed.Body)
				}
				checkNoHiddenKey := func() {
					t.Helper()
					var shown string
					if err := w.db.Pool.QueryRow(t.Context(), `select shown::text from going_plan_rows
						where run_id=$1 and plan=$2 and row=0`, plan.Run, plan.Number).Scan(&shown); err != nil {
						t.Fatal(err)
					}
					for _, key := range []string{privateParent, privateBlocker} {
						if strings.Contains(shown, key) || strings.Contains(reviewed.Body.String(), key) {
							t.Fatalf("plan stored or returned the original token's hidden relationship: %s / %s", shown, reviewed.Body)
						}
					}
				}
				checkNoHiddenKey()
				if concurrent {
					if field == "parent" {
						patch(map[string]any{"parent": later})
					} else {
						patch(map[string]any{"blocked_by": []string{later}})
					}
					before := w.issues(t)
					_, err := client.Call(t.Context(), firstApprovedCommandCall(t, client, plan.Run))
					requireAgentCode(t, err, agentwire.CodeRowWaits)
					w.unchanged(t, before)
					waiting := w.readPlan(t, path)
					if waiting.Number != plan.Number || waiting.Version == approved.Version || waiting.State != "waiting" {
						t.Fatalf("changed relationship did not return the same numbered plan for review: %+v", waiting)
					}
					return
				}
				applyCommandRows(t, client, plan.Run, []int{0})
				requireRelationship := func(parent string, blockers ...string) {
					t.Helper()
					res := dispatchRequest(t, w.alice, http.MethodGet, "/api/v2/issues/"+target, nil, "")
					requireCommandStatus(t, "read the relationship", res, http.StatusOK)
					issue := decodeBody[model.Issue](t, res)
					if issue.Parent == nil || *issue.Parent != parent {
						t.Fatalf("parent did not match %s: %s", parent, res.Body)
					}
					slices.Sort(blockers)
					if !slices.Equal(issue.BlockedBy, blockers) {
						t.Fatalf("blockers did not match %v: %s", blockers, res.Body)
					}
				}
				if field == "parent" {
					requireRelationship(added, privateBlocker)
				} else {
					requireRelationship(privateParent, privateBlocker, added)
				}
				done := w.readPlan(t, path)
				if done.Number != plan.Number || done.State != "done" || done.Rows[0].State != "done" {
					t.Fatalf("real write did not complete the numbered row: %+v", done)
				}
				checkNoHiddenKey()
				requireCommandStatus(t, "undo the approved relationship change", reverseCommand(w.alice, path), http.StatusOK)
				requireRelationship(privateParent, privateBlocker)
			})
		}
	}
}

func TestCommandInheritedPriorityApprovalTransfersTokenAuthority(t *testing.T) {
	t.Parallel()
	for _, stage := range []string{"review", "call", "approver_signed_out"} {
		for _, ended := range []string{"revoked", "expired"} {
			t.Run(stage+"/"+ended, func(t *testing.T) {
				t.Parallel()
				w := newCommandWitness(t)
				source := createTestIssue(t, w.bob, "VAULT", "Private priority source")
				requireCommandStatus(t, "set inherited priority", dispatchRequest(t, w.bob, http.MethodPatch,
					"/api/v2/issues/"+source, map[string]int{"priority": 1}, ""), http.StatusOK)
				requireCommandStatus(t, "create the child's project", dispatchRequest(t, w.alice, http.MethodPost,
					"/api/v1/projects", map[string]string{"key": commandWitnessProject, "name": commandWitnessProject}, ""), http.StatusCreated)
				child := w.newChild(t, "Original ferry timetable", source)
				s7Exec(t, w.db, `update projects set owner=$1, visibility='private' where key='VAULT'`, commandWitnessBob)
				requireCommandStatus(t, "the browser cannot read the priority source", dispatchRequest(t, w.alice,
					http.MethodGet, "/api/v2/issues/"+source, nil, ""), http.StatusNotFound)
				token := mintPersonalToken(t, w.alice, "", "priority planner", []string{model.ScopePerson})
				const revised = "Approved ferry timetable"
				change := agentwire.PlanChange{Tool: "dispatch_issue_update", Arguments: commandJSON(t, map[string]any{
					"issue": child, "priority": nil, "title": revised,
				})}
				path, client := proposeCommandWithToken(t, w, token, change)
				plan := w.readPlan(t, path)
				selfReview := agentRequest(t, w.handler, http.MethodPut, path+"/plan-review", map[string]any{
					"decision": "approve", "plan": plan.Number, "version": plan.Version, "rows": []commandTick{{Row: 0, Tick: true}},
				}, token.Token)
				requireRefused(t, selfReview, http.StatusForbidden, apicode.OAuthScopeRequired.Name())
				requireInheritedPriority := func(before json.RawMessage) {
					t.Helper()
					var priority struct {
						Resolved *int    `json:"resolved_priority"`
						From     *string `json:"priority_from"`
					}
					if err := json.Unmarshal(before, &priority); err != nil || priority.Resolved == nil || *priority.Resolved != 1 ||
						priority.From != nil || strings.Contains(string(before), source) {
						t.Fatalf("want numeric inherited priority and a hidden source: %s (%v)", before, err)
					}
				}
				endToken := func() {
					t.Helper()
					if ended == "revoked" {
						s7Exec(t, w.db, `update agent_tokens set revoked_at=clock_timestamp() where id=$1`, token.ID)
					} else {
						s7Exec(t, w.db, `update agent_tokens set expires_at=clock_timestamp() where id=$1`, token.ID)
					}
				}
				before := w.issues(t)
				if stage == "review" {
					endToken()
					requireRefused(t, w.review(t, path, plan, commandTick{Row: 0, Tick: true}), http.StatusConflict, apicode.GoingPlanChanged.Name())
					w.unchanged(t, before)
					kept := w.readPlan(t, path)
					if kept.Number != plan.Number || kept.Version != plan.Version || kept.Rows[0].State != "waiting" {
						t.Fatalf("ended starting token changed the plan: %+v", kept)
					}
					return
				}
				requireInheritedPriority(plan.Rows[0].Before)
				approval := w.review(t, path, plan, commandTick{Row: 0, Tick: true})
				requireCommandStatus(t, "approve before ending the starting token", approval, http.StatusOK)
				requireInheritedPriority(decodeBody[goingplan.Plan](t, approval).Rows[0].Before)
				endToken()
				if stage == "approver_signed_out" {
					call := firstApprovedCommandCall(t, client, plan.Run)
					s7Exec(t, w.db, `update user_sessions set generation=generation+1 where login=$1`, commandWitnessAlice)
					_, err := client.Call(t.Context(), call)
					var refused *agentwire.Error
					if !errors.As(err, &refused) || (refused.Code != agentwire.CodeWriteNotApproved &&
						(refused.Code != agentwire.CodeGrantEnded || refused.Reason != goingGrantSessionEnded)) {
						t.Fatalf("the write did not refuse the approving sign-in after sign-out: %v", err)
					}
					w.unchanged(t, before)
					return
				}
				applyCommandRows(t, client, plan.Run, []int{0})
				e4IssueTitle(t, w.alice, child, "", revised)
				requireInheritedPriority(w.readPlan(t, path).Rows[0].Before)
				requireCommandStatus(t, "undo the approved priority plan", reverseCommand(w.alice, path), http.StatusOK)
				e4IssueTitle(t, w.alice, child, "", "Original ferry timetable")
			})
		}
	}
}

func proposeCommandWithToken(t *testing.T, w commandWitness, token agentTokenResponse, change agentwire.PlanChange) (string, agentwire.Client) {
	t.Helper()
	id := s7CreatedRun(t, agentRequest(t, w.handler, http.MethodPost, commandBarRuns,
		goingRunInput{Words: "Review the ferry timetable", Line: agentwire.LineDo}, token.Token))
	client, request := e4Lease(t, w.server, id)
	request.Proposal = &agentwire.PlanProposal{Summary: "Review the ferry timetable", Changes: []agentwire.PlanChange{change}}
	answer, err := client.Call(t.Context(), request)
	if err != nil || answer.Status != http.StatusOK || answer.Cut {
		t.Fatalf("token could not propose the change: HTTP %d %s, %v", answer.Status, answer.Body, err)
	}
	return commandBarRuns + "/" + id, client
}

func firstApprovedCommandCall(t *testing.T, client agentwire.Client, id string) agentwire.CallRequest {
	t.Helper()
	run, step := claimCommandRows(t, client, id, []int{0})
	row := run.Rows[0]
	return agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken, Step: step, Call: 1,
		Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments}
}

func TestCommandTokenReviewRefusesAHiddenPriorityZeroSource(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	requireCommandStatus(t, "create the child's project", dispatchRequest(t, w.alice, http.MethodPost,
		"/api/v1/projects", map[string]string{"key": commandWitnessProject, "name": commandWitnessProject}, ""), http.StatusCreated)
	source := createTestIssue(t, w.bob, "VAULT", "Private priority source")
	setPriority := func(n int) {
		t.Helper()
		requireCommandStatus(t, "set source priority", dispatchRequest(t, w.bob, http.MethodPatch,
			"/api/v2/issues/"+source, map[string]int{"priority": n}, ""), http.StatusOK)
	}
	setPriority(1)
	child := w.newChild(t, "Original ferry timetable", source)
	requireCommandStatus(t, "give the child an explicit priority", dispatchRequest(t, w.alice, http.MethodPatch,
		"/api/v2/issues/"+child, map[string]int{"priority": 2}, ""), http.StatusOK)
	s7Exec(t, w.db, `update projects set owner=$1, visibility='private' where key='VAULT'`, commandWitnessBob)
	seedMember(t, w.db, w.server.deps, commandWitnessAlice, "full", "VAULT")
	token := mintPersonalToken(t, w.alice, "", "priority planner without p0", []string{model.ScopePerson})
	requireCommandStatus(t, "browser can read the priority source", dispatchRequest(t, w.alice, http.MethodGet,
		"/api/v2/issues/"+source, nil, ""), http.StatusOK)
	requireCommandStatus(t, "starting token cannot read the source", agentRequest(t, w.handler, http.MethodGet,
		"/api/v2/issues/"+source, nil, token.Token), http.StatusNotFound)
	change := agentwire.PlanChange{Tool: "dispatch_issue_update", Arguments: commandJSON(t, map[string]any{
		"issue": child, "priority": nil, "title": "Approved ferry timetable",
	})}
	path, _ := proposeCommandWithToken(t, w, token, change)
	plan := w.readPlan(t, path)
	setPriority(0)
	before := w.issues(t)
	review := w.review(t, path, plan, commandTick{Row: 0, Tick: true})
	requireRefused(t, review, http.StatusBadRequest, apicode.GoingPlanReviewInput.Name())
	if strings.Contains(review.Body.String(), source) {
		t.Fatalf("priority refusal did not preserve the original token's view: %s", review.Body)
	}
	w.unchanged(t, before)
	kept := w.readPlan(t, path)
	if kept.Number != plan.Number || kept.Version != plan.Version || kept.Rows[0].State != "waiting" {
		t.Fatalf("the refused approval replaced the waiting row: %+v", kept)
	}
	setPriority(1)
	requireCommandStatus(t, "approve the same row with an inherited priority of one",
		w.review(t, path, plan, commandTick{Row: 0, Tick: true}), http.StatusOK)
}

func e4RequireBlockers(t *testing.T, surface string, value json.RawMessage, want ...string) {
	t.Helper()
	var fields struct {
		Blockers []string `json:"blocked_by"`
	}
	if err := json.Unmarshal(value, &fields); err != nil {
		t.Errorf("%s did not return a blocker observation: %s, %v", surface, value, err)
		return
	}
	slices.Sort(fields.Blockers)
	slices.Sort(want)
	if !slices.Equal(fields.Blockers, want) {
		t.Errorf("%s blockers = %v, want %v", surface, fields.Blockers, want)
	}
}

func e4RequireProjectAccess(t *testing.T, served *server, login, project string, want bool) {
	t.Helper()
	caller, human, err := served.optionalActor(newDispatchRequest(t, http.MethodGet, "/api/v1/people", nil, login))
	if err != nil || !human {
		t.Fatalf("resolve %s: human=%t err=%v", login, human, err)
	}
	viewer, err := served.viewerOf(t.Context(), caller)
	if err != nil || viewerReads(viewer, project) != want {
		t.Fatalf("%s access to %s: viewer=%+v err=%v, want readable=%t", login, project, viewer, err, want)
	}
}

type e4PlanCounts struct {
	plans, rows, events int
}

func e4RequirePlanCounts(t *testing.T, db *store.Store, run string, want e4PlanCounts) {
	t.Helper()
	var got e4PlanCounts
	err := db.Pool.QueryRow(t.Context(), `select
		(select count(*) from going_plans where run_id=$1),
		(select count(*) from going_plan_rows where run_id=$1),
		(select count(*) from going_run_events where run_id=$1 and name='plan')`, run).Scan(&got.plans, &got.rows, &got.events)
	if err != nil || got != want {
		t.Errorf("run %s: plans/rows/plan events = %+v, %v; want %+v", run, got, err, want)
	}
}

func TestE4PlanAuthorityReplaysSavedClaimOnlyWhileVisible(t *testing.T) {
	t.Parallel()
	mux, db, deps, served := newRegisteredTestServer(t, testServerOptions{})
	issue := createTestIssue(t, mux, "TAKE", "Initially claimable")
	seedMember(t, db, deps, "bob", "full", "")
	id := e4StartRun(t, mux, db, "bob")
	client, req := e4Lease(t, served, id)
	args, err := json.Marshal(map[string]string{"issue": issue})
	if err != nil {
		t.Fatal(err)
	}
	req.Proposal = &agentwire.PlanProposal{Summary: "Claim the visible issue", Changes: []agentwire.PlanChange{
		{Tool: "dispatch_claim", Arguments: args},
	}}

	packet, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	envelope, err := json.Marshal(agentwire.Request{Version: agentwire.Version, Secret: client.Secret, Call: agentwire.CallCall, Body: packet})
	if err != nil {
		t.Fatal(err)
	}
	ctx := testwait.Context(t)
	var dial net.Dialer
	conn, err := dial.DialContext(ctx, "unix", client.Path)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if deadline, ok := ctx.Deadline(); ok {
		if err := conn.SetWriteDeadline(deadline); err != nil {
			t.Fatal(err)
		}
	}
	if err := agentwire.WriteFrame(conn, envelope, agentwire.RequestLimit(agentwire.CallCall)); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the unread claim proposal's committed plan event", func() (bool, bool) {
		var stored bool
		err := db.Pool.QueryRow(ctx, `select exists (
			select from going_run_events where run_id=$1 and name='plan'
		)`, id).Scan(&stored)
		if err != nil {
			t.Fatal(err)
		}
		return stored, stored
	})
	if err := conn.Close(); err != nil {
		t.Fatal(err)
	}
	e4RequirePlanCounts(t, db, id, e4PlanCounts{1, 1, 1})
	closed := dispatchRequest(t, mux, http.MethodPatch, "/api/v1/issues/"+issue, map[string]string{"status": "done"}, "alice")
	if closed.Code != http.StatusOK || !strings.Contains(closed.Body.String(), `"status":"done"`) {
		t.Fatalf("close without changing Bob's visibility: %d %s", closed.Code, closed.Body)
	}
	e4RequireProjectAccess(t, served, "bob", "TAKE", true)
	fresh := req
	fresh.Step++
	freshReply, err := client.Call(ctx, fresh)
	e4RequirePlanRefusal(t, freshReply, err, agentwire.CodeCallRefused, "")

	replay, err := client.Call(ctx, req)
	var answer agentwire.PlanAnswer
	if err != nil || replay.Status != http.StatusOK || replay.Cut || json.Unmarshal(replay.Body, &answer) != nil ||
		answer.Plan != 1 || len(answer.Rows) != 1 || len(answer.Run) != 0 {
		t.Errorf("visible closed issue did not replay the saved claim: status=%d body=%s err=%v", replay.Status, replay.Body, err)
	} else {
		row := answer.Rows[0]
		var replayArgs map[string]string
		if row.Row != 0 || row.Tool != "dispatch_claim" || row.Item != issue || !slices.Equal(row.Fields, []string{"claim"}) ||
			string(row.Now) != "null" || len(row.Waits) != 0 ||
			json.Unmarshal(row.Arguments, &replayArgs) != nil || !reflect.DeepEqual(replayArgs, map[string]string{"issue": issue}) {
			t.Errorf("retry returned a different claim from the unread proposal: %s", replay.Body)
		}
	}
	e4RequirePlanCounts(t, db, id, e4PlanCounts{1, 1, 1})

	seedExec(t, db, "remove Bob's access to the closed claim target", `update projects set owner='alice', visibility='private' where key='TAKE'`)
	e4RequireProjectAccess(t, served, "bob", "TAKE", false)
	e4RequireProjectAccess(t, served, "alice", "TAKE", true)
	replay, err = client.Call(ctx, req)
	e4RequirePlanRefusal(t, replay, err, agentwire.CodeCallRefused, "")
	e4RequirePlanCounts(t, db, id, e4PlanCounts{1, 1, 1})
	path := commandBarRuns + "/" + id
	hiddenPlan := dispatchRequest(t, mux, http.MethodGet, path+"/plan", nil, "bob")
	if hiddenPlan.Code != http.StatusNotFound || strings.Contains(hiddenPlan.Body.String(), issue) {
		t.Errorf("owner read disclosed the saved plan's inaccessible target: %d %s", hiddenPlan.Code, hiddenPlan.Body)
	}
	if raw := e4RunView(t, mux, id, "bob"); len(raw) != 0 && string(raw) != "null" {
		t.Errorf("owner run disclosed a plan with an inaccessible target: %s", raw)
	}
}

func e4RequirePlanRefusal(t *testing.T, reply agentwire.CallAnswer, err error, code, reason string) {
	t.Helper()
	var refusal *agentwire.Error
	if !errors.As(err, &refusal) || refusal.Code != code || (reason != "" && refusal.Reason != reason) ||
		reply.Status != 0 || len(reply.Body) != 0 {
		t.Errorf("socket status=%d body=%s err=%v; want %s %s with no answer", reply.Status, reply.Body, err, code, reason)
	}
}

func TestE4PlanAuthorityRejectsGenericPlanFrames(t *testing.T) {
	t.Parallel()
	mux, db, _, served := newRegisteredTestServer(t, testServerOptions{})
	issue := createTestIssue(t, mux, "OPEN", "A real plan's issue")
	id := e4StartRun(t, mux, db, "alice")
	client, req := e4Lease(t, served, id)
	ctx := testwait.Context(t)
	frames := agentwire.FramesRequest{Run: id, LeaseToken: req.LeaseToken,
		Frames: []agentwire.Frame{{Name: "call", Data: json.RawMessage(`{"step":1}`)}}}
	if reply, err := client.Frames(ctx, frames); err != nil || reply.Sequence != 1 {
		t.Fatalf("ordinary frame control rejected: %+v, %v", reply, err)
	}
	frames.Frames = []agentwire.Frame{
		{Name: "call", Data: json.RawMessage(`{"step":987654}`)},
		{Name: "plan", Data: json.RawMessage(`{"plan":987654,"state":"waiting"}`)},
	}
	var before, after int
	readEvents := func(dst *int) {
		t.Helper()
		if err := db.Pool.QueryRow(ctx, `select count(*) from going_run_events where run_id=$1`, id).Scan(dst); err != nil {
			t.Fatal(err)
		}
	}
	readEvents(&before)
	reply, err := client.Frames(ctx, frames)
	var refusal *agentwire.Error
	if !errors.As(err, &refusal) || reply.Sequence != 0 {
		t.Errorf("mixed worker batch with a reserved plan frame was not refused: %+v, %v", reply, err)
	}
	readEvents(&after)
	if before != 1 || after != before {
		t.Errorf("generic batch changed the event table: before=%d after=%d, want 1 and 1", before, after)
	}
	step := agentwire.StepRequest{Run: id, LeaseToken: req.LeaseToken, Step: 987654,
		Kind: "model", Body: json.RawMessage(`{}`), Frames: frames.Frames}
	savedStep, err := client.Step(ctx, step)
	if !errors.As(err, &refusal) || savedStep.Sequence != 0 {
		t.Errorf("mixed worker step with a reserved plan frame was not refused: %+v, %v", savedStep, err)
	}
	readEvents(&after)
	var steps int
	if err := db.Pool.QueryRow(ctx, `select count(*) from going_run_steps where run_id=$1`, id).Scan(&steps); err != nil || steps != 0 || after != before {
		t.Errorf("generic step changed stored steps or events: steps=%d, events=%d (was %d), err=%v", steps, after, before, err)
	}
	e4RequirePlanCounts(t, db, id, e4PlanCounts{})

	req.Proposal = &agentwire.PlanProposal{Summary: "A stored plan", Changes: []agentwire.PlanChange{e4Rename(t, issue, "Reviewed title")}}
	stored, err := client.Call(ctx, req)
	if err != nil || stored.Status != http.StatusOK || stored.Cut {
		t.Fatalf("real proposal must still store its plan event: %d %s, %v", stored.Status, stored.Body, err)
	}
	e4RequirePlanCounts(t, db, id, e4PlanCounts{1, 1, 1})
	if err := client.End(ctx, agentwire.EndRequest{Run: id, LeaseToken: req.LeaseToken, State: agentwire.StateDone}); err != nil {
		t.Fatal(err)
	}
	stream := dispatchRequest(t, mux, http.MethodGet, commandBarRuns+"/"+id+"/events", nil, "alice")
	text := stream.Body.String()
	_, planData, _ := strings.Cut(text, "event: plan\ndata: ")
	planData, _, _ = strings.Cut(planData, "\n")
	var event struct {
		Plan  int
		State string
	}
	if stream.Code != http.StatusOK || stream.Header().Get("Content-Type") != "text/event-stream" ||
		!strings.Contains(text, "event: call\n") || !strings.Contains(text, "event: end\n") ||
		strings.Count(text, "event: plan\n") != 1 || json.Unmarshal([]byte(planData), &event) != nil ||
		event.Plan != 1 || event.State != "waiting" ||
		strings.Contains(text, "987654") {
		t.Errorf("owner stream must contain the ordinary frame and only the stored plan, then end: %d %s", stream.Code, text)
	}
}

type e4HeldMembership struct {
	auth.PeopleStore
	remaining atomic.Int32
	entered   chan string
	released  <-chan struct{}
}

func (m *e4HeldMembership) Membership(ctx context.Context, login string) (auth.PersonMembership, bool, error) {
	if m.remaining.Add(-1) == 0 {
		select {
		case m.entered <- login:
		case <-ctx.Done():
			return auth.PersonMembership{}, false, ctx.Err()
		}
		select {
		case <-m.released:
		case <-ctx.Done():
			return auth.PersonMembership{}, false, ctx.Err()
		}
	}
	return m.PeopleStore.Membership(ctx, login)
}

type e4PlanCallResult struct {
	answer agentwire.CallAnswer
	err    error
}

func e4CallPlanAsynchronously(ctx context.Context, client agentwire.Client, req agentwire.CallRequest) <-chan e4PlanCallResult {
	result := make(chan e4PlanCallResult, 1)
	go func() {
		answer, err := client.Call(ctx, req)
		result <- e4PlanCallResult{answer: answer, err: err}
	}()
	return result
}

func TestE4PlanAuthorityRollsBackWhenTheSignInEndsDuringConfirmation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, reason string }{
		{"live control", ""},
		{"generation revoked", goingGrantSessionEnded},
		{"cookie grant expired", goingGrantSignInExpired},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := testwait.Context(t)
			db := storetest.Open(t)
			sessions := peoplestore.NewPgSessionStore(db.Pool)
			people := peoplestore.NewPgPeopleStore(db.Pool, testSigningKey, nil)
			released, release := heldUntilReleased(t)
			defer release()
			membership := &e4HeldMembership{PeopleStore: people, entered: make(chan string, 1), released: released}
			cookieIdentity := identity.CookieIdentity{
				SigningKey: testSigningKey, Sessions: sessions,
				Membership: &identity.Membership{People: membership, Sessions: sessions},
			}
			mux, _, _, served := newRegisteredTestServer(t, testServerOptions{store: db, identity: cookieIdentity})
			const login = "alice@d.example"
			if err := people.SignIn(ctx, login, "fixture-refresh-token", "Alice"); err != nil {
				t.Fatal(err)
			}
			generation, err := sessions.EnsureSession(ctx, login)
			if err != nil {
				t.Fatal(err)
			}
			cookie, err := http.ParseSetCookie(auth.IssueSessionCookie(login, generation, testSigningKey, false))
			if err != nil {
				t.Fatal(err)
			}
			asAlice := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				r.AddCookie(cookie)
				mux.ServeHTTP(w, r)
			})
			first := createTestIssue(t, asAlice, "OPEN", "First public issue")
			second := createProjectIssue(t, asAlice, "OPEN", "Second public issue", "")
			created := dispatchRequest(t, asAlice, http.MethodPost, commandBarRuns, goingRunInput{Words: e4PlanWords}, "")
			if created.Code != http.StatusCreated {
				t.Fatalf("create run with Alice's sign-in: %d %s", created.Code, created.Body)
			}
			id := decodeBody[struct{ ID string }](t, created).ID
			client, req := e4Lease(t, served, id)
			req.Proposal = &agentwire.PlanProposal{Summary: "Rename both issues", Changes: []agentwire.PlanChange{
				e4Rename(t, first, "First proposed title"), e4Rename(t, second, "Second proposed title", 0),
			}}

			seedExec(t, db, "keep the lease live throughout the sign-in case",
				`update going_runs set lease_ends_at=clock_timestamp()+interval '5 minutes' where id=$1`, id)
			var expiry time.Time
			if tc.reason == goingGrantSignInExpired {
				err := db.Pool.QueryRow(ctx, `update going_run_grants set expires_at=$2
					where run_id=$1 and kind='sign_in' returning expires_at`, id, time.Now().Add(15*time.Second)).Scan(&expiry)
				if err != nil {
					t.Fatal(err)
				}
			}
			membership.remaining.Store(3)
			result := e4CallPlanAsynchronously(ctx, client, req)
			select {
			case person := <-membership.entered:
				if person != login {
					t.Fatalf("held the wrong person's membership read: %s", person)
				}
			case early := <-result:
				t.Fatalf("proposal answered before its final membership check: %d %s, %v", early.answer.Status, early.answer.Body, early.err)
			case <-ctx.Done():
				t.Fatal("proposal never reached its final membership check")
			}
			var appended bool
			if err := db.Pool.QueryRow(ctx, `select exists (
				select from pg_locks where locktype='relation' and granted and mode='RowExclusiveLock'
					and database=(select oid from pg_database where datname=current_database())
					and relation='going_run_events'::regclass
			)`).Scan(&appended); err != nil || !appended {
				t.Fatalf("final confirmation did not hold the transaction after event append: %t, %v", appended, err)
			}
			e4RequirePlanCounts(t, db, id, e4PlanCounts{})
			switch tc.reason {
			case goingGrantSessionEnded:
				if err := sessions.RevokeSessions(ctx, login); err != nil {
					t.Fatal(err)
				}
				current, found, err := sessions.CurrentSessionGeneration(ctx, login)
				if err != nil || !found || current == generation {
					t.Fatalf("session generation did not change: before=%d after=%d found=%t err=%v", generation, current, found, err)
				}
			case goingGrantSignInExpired:
				if !time.Now().Before(expiry) {
					t.Fatal("cookie grant already expired when the membership hold was observed")
				}
				testwait.Until(t, "the held sign-in grant's stored expiry to pass", func() (time.Time, bool) {
					now := time.Now()
					return now, !now.Before(expiry)
				})
			}
			release()
			got := testwait.Receive(t, "the proposal after membership resumes", result)
			if tc.reason == "" {
				if got.err != nil || got.answer.Status != http.StatusOK || got.answer.Cut {
					t.Fatalf("same hold with an unchanged grant did not store the proposal: %d %s, %v", got.answer.Status, got.answer.Body, got.err)
				}
				e4RequirePlanCounts(t, db, id, e4PlanCounts{1, 2, 1})
				return
			}
			e4RequirePlanRefusal(t, got.answer, got.err, agentwire.CodeGrantEnded, tc.reason)
			e4RequirePlanCounts(t, db, id, e4PlanCounts{})
		})
	}
}

func TestE4PlanAuthorityRechecksProjectAccessAfterConfirmation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		replay, revoke bool
	}{
		{"fresh retains access", false, false},
		{"replay retains access", true, false},
		{"fresh loses access", false, true},
		{"replay loses access", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(testwait.Context(t), time.Minute)
			defer cancel()
			db := storetest.Open(t)
			sessions := peoplestore.NewPgSessionStore(db.Pool)
			people := peoplestore.NewPgPeopleStore(db.Pool, testSigningKey, nil)
			released, release := heldUntilReleased(t)
			defer release()
			membership := &e4HeldMembership{PeopleStore: people, entered: make(chan string, 1), released: released}
			cookieIdentity := identity.CookieIdentity{
				SigningKey: testSigningKey, Sessions: sessions,
				Membership: &identity.Membership{People: membership, Sessions: sessions},
			}
			mux, _, deps, served := newRegisteredTestServer(t, testServerOptions{store: db, identity: cookieIdentity})
			const (
				owner   = "alice@d.example"
				member  = "bob@d.example"
				project = "VAULT"
				title   = "Private ferry schedule"
			)
			signIn := func(login, name string) (*http.Cookie, int64) {
				t.Helper()
				if err := people.SignIn(ctx, login, "fixture-refresh-token", name); err != nil {
					t.Fatal(err)
				}
				generation, err := sessions.EnsureSession(ctx, login)
				if err != nil {
					t.Fatal(err)
				}
				cookie, err := http.ParseSetCookie(auth.IssueSessionCookie(login, generation, testSigningKey, false))
				if err != nil {
					t.Fatal(err)
				}
				return cookie, generation
			}
			browser := func(cookie *http.Cookie) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					r.AddCookie(cookie)
					mux.ServeHTTP(w, r.WithContext(ctx))
				})
			}
			requireAccess := func(cookie *http.Cookie, login string, want bool) {
				t.Helper()
				request := newDispatchRequest(t, http.MethodGet, "/api/v1/people", nil, "").WithContext(ctx)
				request.AddCookie(cookie)
				caller, human, err := served.optionalActor(request)
				if err != nil || !human || caller.ID != login {
					t.Fatalf("resolve %s's sign-in: actor=%s human=%t err=%v", login, caller.ID, human, err)
				}
				viewer, err := served.viewerOf(ctx, caller)
				if err != nil || !viewer.AnyPrivate || viewerReads(viewer, project) != want {
					t.Fatalf("%s can read private project %s = %t, want %t (viewer=%+v, err=%v)", login, project, viewerReads(viewer, project), want, viewer, err)
				}
			}
			ownerCookie, _ := signIn(owner, "Alice")
			memberCookie, generation := signIn(member, "Bob")
			asOwner, asMember := browser(ownerCookie), browser(memberCookie)
			issue := createTestIssue(t, asOwner, project, title)
			if _, err := db.Pool.Exec(ctx, `update projects set owner=$1, visibility='private' where key=$2`, owner, project); err != nil {
				t.Fatal(err)
			}
			seedMember(t, db, deps, member, "full", project)
			requireAccess(memberCookie, member, true)

			id := e4StartRun(t, asMember, db, "")
			client, req := e4Lease(t, served, id)
			req.Proposal = &agentwire.PlanProposal{Summary: "Rename the private issue", Changes: []agentwire.PlanChange{
				e4Rename(t, issue, "Proposed ferry schedule"),
			}}
			if _, err := db.Pool.Exec(ctx, `update going_runs set lease_ends_at=clock_timestamp()+interval '5 minutes' where id=$1`, id); err != nil {
				t.Fatal(err)
			}
			requireObservation := func(reply agentwire.CallAnswer, err error) {
				t.Helper()
				var answer agentwire.PlanAnswer
				var now struct{ Title string }
				if err != nil || reply.Status != http.StatusOK || reply.Cut ||
					json.Unmarshal(reply.Body, &answer) != nil || answer.Plan != 1 || len(answer.Rows) != 1 ||
					answer.Rows[0].Item != issue || json.Unmarshal(answer.Rows[0].Now, &now) != nil || now.Title != title {
					t.Fatalf("socket did not return the private issue's saved original title: %d %s, %v", reply.Status, reply.Body, err)
				}
			}
			snapshot := func() string {
				t.Helper()
				var saved string
				err := db.Pool.QueryRow(ctx, `select json_build_array(
					(select json_agg(p order by p.plan) from going_plans p where p.run_id=$1),
					(select json_agg(r order by r.plan, r.row) from going_plan_rows r where r.run_id=$1),
					(select json_agg(e order by e.sequence) from going_run_events e where e.run_id=$1 and e.name='plan')
				)::text`, id).Scan(&saved)
				if err != nil {
					t.Fatal(err)
				}
				return saved
			}
			var original agentwire.CallAnswer
			if tc.replay {
				var err error
				original, err = client.Call(ctx, req)
				requireObservation(original, err)
				e4RequirePlanCounts(t, db, id, e4PlanCounts{1, 1, 1})
			}
			before := snapshot()
			if tc.replay && !strings.Contains(before, title) {
				t.Fatalf("saved replay fixture does not contain the private observation: %s", before)
			}

			membership.remaining.Store(3)
			result := e4CallPlanAsynchronously(ctx, client, req)
			select {
			case person := <-membership.entered:
				if person != member {
					t.Fatalf("held the wrong person's membership read: %s", person)
				}
			case early := <-result:
				t.Fatalf("call answered before its final membership check: %d %s, %v", early.answer.Status, early.answer.Body, early.err)
			case <-ctx.Done():
				t.Fatal("call never reached its final membership check")
			}
			var appended bool
			if err := db.Pool.QueryRow(ctx, `select exists (
				select from pg_locks where locktype='relation' and granted and mode='RowExclusiveLock'
					and database=(select oid from pg_database where datname=current_database())
					and relation='going_run_events'::regclass
			)`).Scan(&appended); err != nil || appended == tc.replay {
				t.Fatalf("plan event append while held = %t, replay=%t, err=%v", appended, tc.replay, err)
			}
			if held := snapshot(); held != before {
				t.Fatalf("plan transaction became visible before final confirmation: before=%s held=%s", before, held)
			}
			if tc.revoke {
				tag, err := db.Pool.Exec(ctx, `delete from project_access
					where project_key=$1 and principal_kind='person' and principal=$2`, project, member)
				if err != nil || tag.RowsAffected() != 1 {
					t.Fatalf("remove only the run author's named project access: %s, %v", tag, err)
				}
			}
			requireAccess(memberCookie, member, !tc.revoke)
			requireAccess(ownerCookie, owner, true)
			e4IssueTitle(t, asOwner, issue, "", title)
			current, found, err := sessions.CurrentSessionGeneration(ctx, member)
			if err != nil || !found || current != generation {
				t.Fatalf("the member's sign-in did not stay live: before=%d after=%d found=%t err=%v", generation, current, found, err)
			}
			var live bool
			if err := db.Pool.QueryRow(ctx, `select r.state='working' and r.lease_token=$2::uuid
					and r.lease_ends_at>clock_timestamp() and g.kind='sign_in' and g.expires_at>clock_timestamp()
				from going_runs r join going_run_grants g on g.run_id=r.id where r.id=$1`, id, req.LeaseToken).Scan(&live); err != nil || !live {
				t.Fatalf("the lease and sign-in grant did not stay live: %t, %v", live, err)
			}

			release()
			var got e4PlanCallResult
			select {
			case got = <-result:
			case <-ctx.Done():
				t.Fatal("call did not answer after final membership resumed")
			}
			if tc.revoke {
				e4RequirePlanRefusal(t, got.answer, got.err, agentwire.CodeCallRefused, "")
				if got.err != nil && strings.Contains(got.err.Error(), title) {
					t.Errorf("the refusal disclosed the private observation: %v", got.err)
				}
			} else {
				requireObservation(got.answer, got.err)
				if tc.replay && string(got.answer.Body) != string(original.Body) {
					t.Errorf("replay changed the socket response: first=%s replay=%s", original.Body, got.answer.Body)
				}
			}
			if tc.revoke || tc.replay {
				if after := snapshot(); after != before {
					t.Errorf("call changed persisted plans, rows, or plan events: before=%s after=%s", before, after)
				}
			}
			if tc.revoke && !tc.replay {
				e4RequirePlanCounts(t, db, id, e4PlanCounts{})
			} else {
				e4RequirePlanCounts(t, db, id, e4PlanCounts{1, 1, 1})
			}
			e4IssueTitle(t, asOwner, issue, "", title)
		})
	}
}

func TestE4PlanAuthorityRollsBackWhenTheLeaseExpiresDuringEventAppend(t *testing.T) {
	t.Parallel()
	for _, expire := range []bool{false, true} {
		name := "live control"
		if expire {
			name = "lease expired"
		}
		t.Run(name, func(t *testing.T) {
			ctx := testwait.Context(t)
			base := storetest.Open(t)
			// Waiting for the wall clock can time out the blocked insert before it reaches the lease recheck.
			seedExec(t, base, "install the plan lease clock", `
				create schema e4_plan_clock;
				create table e4_plan_clock.moment (stamp timestamptz not null);
				insert into e4_plan_clock.moment values (pg_catalog.clock_timestamp());
				create function e4_plan_clock.clock_timestamp() returns timestamptz language sql stable
					as $$ select stamp from e4_plan_clock.moment $$;
			`)
			timed := storetest.Reopened(t, base, func(config *pgxpool.Config) {
				config.ConnConfig.RuntimeParams["search_path"] = "e4_plan_clock, pg_catalog, public"
			})
			mux, db, _, served := newRegisteredTestServer(t, testServerOptions{store: timed})
			first := createTestIssue(t, mux, "OPEN", "First issue in the held proposal")
			second := createProjectIssue(t, mux, "OPEN", "Second issue in the held proposal", "")
			id := e4StartRun(t, mux, db, "alice")
			seedExec(t, db, "install the plan append fault fixture", `create function e4_hold_plan_event()
				returns trigger language plpgsql as $$
				begin
					if (select count(*) from going_plan_rows where run_id=new.run_id) <> 2 then
						raise exception 'plan event append did not see both proposal rows';
					end if;
					perform pg_advisory_xact_lock(158804);
					return new;
				end $$`)
			seedExec(t, db, "hold only plan events", `create trigger e4_hold_plan_event
				before insert on going_run_events for each row when (new.name='plan')
				execute function e4_hold_plan_event()`)
			holder, err := db.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer holder.Rollback(context.Background())
			if _, err := holder.Exec(ctx, `select pg_advisory_xact_lock(158804)`); err != nil {
				t.Fatal(err)
			}
			holderPID := holder.Conn().PgConn().PID()

			client, req := e4Lease(t, served, id)
			req.Proposal = &agentwire.PlanProposal{Summary: "Store two pending rows", Changes: []agentwire.PlanChange{
				e4Rename(t, first, "First reviewed title"), e4Rename(t, second, "Second reviewed title", 0),
			}}
			result := e4CallPlanAsynchronously(ctx, client, req)
			testwait.Until(t, "the plan append waiting behind the fixture transaction", func() (bool, bool) {
				select {
				case early := <-result:
					t.Fatalf("proposal answered before reaching the append lock: %d %s, %v", early.answer.Status, early.answer.Body, early.err)
				default:
				}
				var blocked bool
				err := db.Pool.QueryRow(ctx, `select exists (
					select from pg_stat_activity
					where datname=current_database() and $1::int=any(pg_blocking_pids(pid))
						and query like '%insert into going_run_events%'
				)`, int64(holderPID)).Scan(&blocked)
				if err != nil {
					t.Fatal(err)
				}
				return blocked, blocked
			})
			readExpired := func() bool {
				t.Helper()
				var expired bool
				if err := db.Pool.QueryRow(ctx, `select lease_ends_at <= clock_timestamp()
					from going_runs where id=$1 and lease_token=$2 and state='working'`, id, req.LeaseToken).Scan(&expired); err != nil {
					t.Fatal(err)
				}
				return expired
			}
			if readExpired() {
				t.Fatal("lease was not live when the event append hold was observed")
			}
			e4RequirePlanCounts(t, db, id, e4PlanCounts{})
			if expire {
				if _, err := db.Pool.Exec(ctx, `update e4_plan_clock.moment set stamp = (
					select lease_ends_at from going_runs where id=$1 and lease_token=$2 and state='working'
				)`, id, req.LeaseToken); err != nil {
					t.Fatalf("advance the clock to the held lease's deadline: %v", err)
				}
				if !readExpired() {
					t.Fatal("lease was still live after the clock reached its deadline")
				}
			}
			if err := holder.Rollback(ctx); err != nil {
				t.Fatalf("release the plan event insert: %v", err)
			}
			got := testwait.Receive(t, "the proposal after the append resumes", result)
			if !expire {
				if got.err != nil || got.answer.Status != http.StatusOK || got.answer.Cut {
					t.Fatalf("same append hold with a live lease did not store the proposal: %d %s, %v", got.answer.Status, got.answer.Body, got.err)
				}
				e4RequirePlanCounts(t, db, id, e4PlanCounts{1, 2, 1})
				return
			}
			e4RequirePlanRefusal(t, got.answer, got.err, agentwire.CodeStaleLease, "")
			e4RequirePlanCounts(t, db, id, e4PlanCounts{})
		})
	}
}
