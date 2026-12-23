package api

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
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

	// Replay the original step after the visibility change, before replacing the latest plan.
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

	// Write the real worker packet, wait for its committed event out of band, then
	// close without reading the reply. Closing earlier cancels the server's call.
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

// A plan's claim of an issue a session holds is judged by the listener's answer about that
// session, which the call reads with no transaction open, before its first build. A live holder
// keeps the issue, so the plan is refused and nothing is stored; a holder the listener knows
// nothing of holds nothing, so the plan is stored. moves is the claim's holder after each read the
// listener answers, in turn: "session:<id>", "user:<login>", or "" for none. A holder that lets the
// issue go, or that moves to a person or to the caller, while the listener is asked is judged as
// it stands, with no read of a holder that is no session; a holder that moves to another session
// is read once more and judged on the second build, even where the read of the first holder failed,
// since that failure speaks for the first holder alone; one that moves again is refused as
// contended.
func TestE4PlanJudgesASessionHoldersClaimByTheListenersAnswer(t *testing.T) {
	t.Parallel()
	const (
		heldElsewhere = "the issue's claim is held by someone else"
		contended     = "the issue's claim changed while the plan was checked"
	)
	for _, tc := range []struct {
		name, holder string
		moves, asked []string
		refusal      string
	}{
		{"a live holder keeps the issue", "s-live", nil, []string{"s-live"}, heldElsewhere},
		{"a gone holder holds nothing", "s-gone", nil, []string{"s-gone"}, ""},
		{"a holder that lets the issue go while the listener is asked holds nothing", "s-live", []string{""}, []string{"s-live"}, ""},
		{"a holder that moves to another session once is judged on the second build", "s-live",
			[]string{"session:s-gone"}, []string{"s-live", "s-gone"}, ""},
		{"a holder that moves to another session twice is refused as contended", "s-live",
			[]string{"session:s-live-2", "session:s-live-3"}, []string{"s-live", "s-live-2"}, contended},
		{"a holder that moves to a person is refused as held by someone else", "s-live", []string{"user:carol"}, []string{"s-live"}, heldElsewhere},
		{"a holder that moves to the caller leaves the claim to the caller", "s-live", []string{"user:bob"}, []string{"s-live"}, ""},
		{"a holder whose read fails and that moves to another session is read again and judged", "s-failing",
			[]string{"session:s-gone"}, []string{"s-failing", "s-gone"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			asked := make(chan string, 8)
			var move atomic.Pointer[func(context.Context) error]
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				session, found := strings.CutPrefix(r.URL.Path, "/v1/registry/")
				if r.Method != http.MethodGet || !found {
					http.NotFound(w, r)
					return
				}
				asked <- session
				if hand := move.Load(); hand != nil {
					if err := (*hand)(r.Context()); err != nil {
						http.Error(w, err.Error(), http.StatusInternalServerError)
						return
					}
				}
				if session == "s-failing" {
					http.Error(w, "the registry cannot be read", http.StatusInternalServerError)
					return
				}
				writeSessionRecord(t, w, `[{"session_id":"s-live","title":"working"},{"session_id":"s-live-2","title":"working"},
					{"session_id":"s-live-3","title":"working"}]`, session)
			}))
			testcleanup.Add(t, listener.Close)
			mux, db, deps, served := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.URL})
			issue := createTestIssue(t, mux, "TAKE", "Held by a session")
			seedMember(t, db, deps, "bob", "full", "")
			seedExec(t, db, "give the issue's claim to a session", `update issues
				set claimed_by = jsonb_build_object('kind', 'session', 'id', $2::text), claimed_at = now() where key = $1`, issue, tc.holder)
			var moved atomic.Int32
			hand := func(ctx context.Context) error {
				next := int(moved.Add(1)) - 1
				if next >= len(tc.moves) {
					return nil
				}
				kind, id, held := strings.Cut(tc.moves[next], ":")
				if !held {
					_, err := db.Pool.Exec(ctx, `update issues set claimed_by = null, claimed_at = null where key = $1`, issue)
					return err
				}
				_, err := db.Pool.Exec(ctx, `update issues
					set claimed_by = jsonb_build_object('kind', $2::text, 'id', $3::text) where key = $1`, issue, kind, id)
				return err
			}
			move.Store(&hand)
			id := e4StartRun(t, mux, db, "bob")
			client, req := e4Lease(t, served, id)
			req.Proposal = &agentwire.PlanProposal{Summary: "Claim the held issue", Changes: []agentwire.PlanChange{e4Claim(t, issue)}}
			reply, err := client.Call(testwait.Context(t), req)
			var sessions []string
			for len(asked) > 0 {
				sessions = append(sessions, <-asked)
			}
			if !slices.Equal(sessions, tc.asked) {
				t.Errorf("the listener was asked about %v, want %v", sessions, tc.asked)
			}
			if tc.refusal != "" {
				e4RequirePlanRefusal(t, reply, err, agentwire.CodeCallRefused, "")
				var refused *agentwire.Error
				if !errors.As(err, &refused) || !strings.Contains(refused.Message, tc.refusal) {
					t.Errorf("refusal %v, want one that says %q", err, tc.refusal)
				}
				e4RequirePlanCounts(t, db, id, e4PlanCounts{})
				return
			}
			if err != nil || reply.Status != http.StatusOK {
				t.Fatalf("%s: status=%d body=%s err=%v, want the stored plan", tc.name, reply.Status, reply.Body, err)
			}
			e4RequirePlanCounts(t, db, id, e4PlanCounts{1, 1, 1})
		})
	}
}

// A build whose change fails answers that failure, though a claim before it has a holder the call
// holds no listener answer for: of a plan's three claims, the first one's session holder moves to
// another session each time the listener is asked about it, and the read of the second one's holder
// fails, so the call answers the failed read, CALL_FAILED, and not the contended refusal. The
// failed read already decides the call, so the listener is asked about no later holder.
func TestE4PlanAnswersAFailedHolderReadOverAClaimThatMoved(t *testing.T) {
	t.Parallel()
	next := map[string]string{"s-moving-1": "s-moving-2", "s-moving-2": "s-moving-3", "s-moving-3": "s-moving-4"}
	asked := make(chan string, 8)
	var move atomic.Pointer[func(context.Context, string) error]
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		session, found := strings.CutPrefix(r.URL.Path, "/v1/registry/")
		if r.Method != http.MethodGet || !found {
			http.NotFound(w, r)
			return
		}
		asked <- session
		if session == "s-failing" {
			http.Error(w, "the registry cannot be read", http.StatusInternalServerError)
			return
		}
		if hand := move.Load(); hand != nil && next[session] != "" {
			if err := (*hand)(r.Context(), next[session]); err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
		}
		writeSessionRecord(t, w, `[{"session_id":"`+session+`","title":"working"}]`, session)
	}))
	testcleanup.Add(t, listener.Close)
	mux, db, deps, served := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.URL})
	moving := createTestIssue(t, mux, "TAKE", "Its holder moves while the listener is asked")
	failing := createProjectIssue(t, mux, "TAKE", "Its holder cannot be read", "")
	later := createProjectIssue(t, mux, "TAKE", "Its holder is never asked about", "")
	seedMember(t, db, deps, "bob", "full", "")
	for issue, holder := range map[string]string{moving: "s-moving-1", failing: "s-failing", later: "s-later"} {
		seedExec(t, db, "give the issue's claim to a session", `update issues
			set claimed_by = jsonb_build_object('kind', 'session', 'id', $2::text), claimed_at = now() where key = $1`, issue, holder)
	}
	hand := func(ctx context.Context, holder string) error {
		_, err := db.Pool.Exec(ctx, `update issues set claimed_by = jsonb_build_object('kind', 'session', 'id', $2::text) where key = $1`, moving, holder)
		return err
	}
	move.Store(&hand)
	id := e4StartRun(t, mux, db, "bob")
	client, req := e4Lease(t, served, id)
	req.Proposal = &agentwire.PlanProposal{Summary: "Claim the three held issues", Changes: []agentwire.PlanChange{
		e4Claim(t, moving), e4Claim(t, failing), e4Claim(t, later),
	}}
	reply, err := client.Call(testwait.Context(t), req)
	e4RequirePlanRefusal(t, reply, err, agentwire.CodeCallFailed, "")
	e4RequirePlanCounts(t, db, id, e4PlanCounts{})
	var sessions []string
	for len(asked) > 0 {
		sessions = append(sessions, <-asked)
	}
	if want := []string{"s-moving-1", "s-failing"}; !slices.Equal(sessions, want) {
		t.Errorf("the listener was asked about %v, want %v", sessions, want)
	}
}

// claimPermitted asks the taking rule before it uses what the call read about a claim's holder: a
// release by a credential that holds the person scope acts over any holder, so a failed read of
// that holder does not refuse it.
func TestClaimPermittedAsksTheTakingRuleBeforeItUsesAHolderRead(t *testing.T) {
	t.Parallel()
	claim := model.IssueClaim{Actor: model.Actor{Kind: "session", ID: "s-unread"}, At: time.Now()}
	b := &planBackend{
		writer:  issueWriter{actor: model.Actor{Kind: "user", ID: "bob"}, credential: personCredential},
		holders: map[string]planHolder{"TAKE-1": {judged: judgement{holder: &claim}, err: errors.New("the listener did not answer")}},
	}
	if err := b.claimPermitted(model.Issue{Key: "TAKE-1", Claim: &claim}, true); err != nil {
		t.Errorf("a person-scope release of a session's claim whose holder read failed: %v, want it permitted", err)
	}
}

// The holders a plan call reads before its first build are those of issues the person can see,
// once an issue, and only for a proposal Build's count and argument checks accept: a private,
// session-held issue, a proposal of more changes than a plan holds, and one with an argument Build
// refuses make no request of the listener, and two changes naming one issue make one.
func TestE4PlanReadsAHolderOnlyOfAVisibleIssueOnceAndForAnAcceptedProposal(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, refusal string
		asked         []string
		changes       func(t *testing.T, visible, private string) []agentwire.PlanChange
	}{
		{"a private issue", planTargetRefusal().Reason, nil,
			func(t *testing.T, _, private string) []agentwire.PlanChange {
				return []agentwire.PlanChange{e4Claim(t, private)}
			}},
		{"more changes than a plan holds", "a plan needs 1 to 50 changes; got 51", nil,
			func(t *testing.T, visible, _ string) []agentwire.PlanChange {
				changes := make([]agentwire.PlanChange, 51)
				for index := range changes {
					changes[index] = e4Claim(t, visible)
				}
				return changes
			}},
		{"an argument Build refuses", `unknown argument "bogus"`, nil,
			func(t *testing.T, visible, _ string) []agentwire.PlanChange {
				args, err := json.Marshal(map[string]any{"issue": visible, "bogus": true})
				if err != nil {
					t.Fatal(err)
				}
				return []agentwire.PlanChange{e4Claim(t, visible), {Tool: "dispatch_claim", Arguments: args}}
			}},
		{"two changes naming one issue", "the issue's claim is held by someone else", []string{"/v1/registry/s-live"},
			func(t *testing.T, visible, _ string) []agentwire.PlanChange {
				return []agentwire.PlanChange{e4Claim(t, visible), e4Claim(t, visible)}
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			asked := make(chan string, 64)
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				asked <- r.URL.Path
				session, _ := strings.CutPrefix(r.URL.Path, "/v1/registry/")
				writeSessionRecord(t, w, `[{"session_id":"s-live","title":"working"}]`, session)
			}))
			testcleanup.Add(t, listener.Close)
			mux, db, deps, served := newRegisteredTestServer(t, testServerOptions{envoyURL: listener.URL})
			visible := createTestIssue(t, mux, "TAKE", "Held by a session")
			private := createTestIssue(t, mux, "VAULT", "Private and held by a session")
			seedExec(t, db, "make VAULT private", `update projects set owner='alice', visibility='private' where key='VAULT'`)
			seedMember(t, db, deps, "bob", "full", "")
			for _, issue := range []string{visible, private} {
				seedExec(t, db, "give the issue's claim to a session", `update issues
					set claimed_by = jsonb_build_object('kind', 'session', 'id', 's-live'), claimed_at = now() where key = $1`, issue)
			}
			id := e4StartRun(t, mux, db, "bob")
			client, req := e4Lease(t, served, id)
			req.Proposal = &agentwire.PlanProposal{Summary: "Claim held issues", Changes: tc.changes(t, visible, private)}
			reply, err := client.Call(testwait.Context(t), req)
			e4RequirePlanRefusal(t, reply, err, agentwire.CodeCallRefused, "")
			var refused *agentwire.Error
			if !errors.As(err, &refused) || !strings.Contains(refused.Message, tc.refusal) {
				t.Errorf("refusal %v, want one that says %q", err, tc.refusal)
			}
			e4RequirePlanCounts(t, db, id, e4PlanCounts{})
			var requests []string
			for len(asked) > 0 {
				requests = append(requests, <-asked)
			}
			if !slices.Equal(requests, tc.asked) {
				t.Errorf("the listener was asked %v, want %v", requests, tc.asked)
			}
		})
	}
}

func e4Claim(t *testing.T, issue string) agentwire.PlanChange {
	t.Helper()
	args, err := json.Marshal(map[string]string{"issue": issue})
	if err != nil {
		t.Fatal(err)
	}
	return agentwire.PlanChange{Tool: "dispatch_claim", Arguments: args}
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

// e4HeldRecheck holds the plan call's nth recheck of its person's membership inside its leased
// transaction (server.beforeGoingMembershipRecheck) until released, before the recheck reads
// anything: the live PostgreSQL rows still decide the person's membership.
type e4HeldRecheck struct {
	remaining atomic.Int32
	entered   chan string
	released  <-chan struct{}
}

func (m *e4HeldRecheck) recheck(ctx context.Context, login string) {
	if m.remaining.Add(-1) != 0 {
		return
	}
	select {
	case m.entered <- login:
	case <-ctx.Done():
		return
	}
	select {
	case <-m.released:
	case <-ctx.Done():
	}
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
	// held is the transaction's recheck of the membership that a case holds while it ends the
	// sign-in: 1 is the first, as the transaction begins to build, so a membership the person lost
	// after the call confirmed it, before its transaction, is refused inside it; 2 is the one after
	// the plan event's append; 0 holds no recheck but the append itself.
	for _, tc := range []struct {
		name, end, code, reason string
		held                    int32
	}{
		{"live control", "", "", "", 2},
		{"generation revoked", "revoke the generation", agentwire.CodeGrantEnded, goingGrantSessionEnded, 2},
		{"cookie grant expired", "expire the cookie", agentwire.CodeGrantEnded, goingGrantSignInExpired, 2},
		{"membership ended after the confirmation", "end the membership", agentwire.CodeGrantEnded, goingGrantMembershipEnded, 1},
		{"membership ended after the append", "end the membership", agentwire.CodeGrantEnded, goingGrantMembershipEnded, 2},
		{"refresh token that does not open", "sign in under another key", agentwire.CodeGrantEnded, goingGrantMembershipEnded, 2},
		{"confirmation an hour old before the transaction", "age the confirmation", agentwire.CodeSignInUnavailable, "", 1},
		{"confirmation turns an hour old during the transaction", "age the confirmation since the transaction began", agentwire.CodeSignInUnavailable, "", 2},
		{"sign-out while the append waits", "sign out", agentwire.CodeGrantEnded, goingGrantSessionEnded, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := testwait.Context(t)
			db := storetest.Open(t)
			sessions := peoplestore.NewPgSessionStore(db.Pool)
			people := peoplestore.NewPgPeopleStore(db.Pool, testSigningKey, nil)
			released, release := heldUntilReleased(t)
			defer release()
			held := &e4HeldRecheck{entered: make(chan string, 1), released: released}
			cookieIdentity := identity.CookieIdentity{
				SigningKey: testSigningKey, Sessions: sessions,
				Membership: &identity.Membership{People: people, Sessions: sessions},
			}
			mux, _, _, served := newRegisteredTestServer(t, testServerOptions{store: db, identity: cookieIdentity})
			served.beforeGoingMembershipRecheck = held.recheck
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
			if tc.end == "expire the cookie" {
				// Only shorten the saved cookie-derived deadline, before the transaction
				// locks the grant. The real grant guard reads this deadline on wall time.
				err := db.Pool.QueryRow(ctx, `update going_run_grants set expires_at=$2
					where run_id=$1 and kind='sign_in' returning expires_at`, id, time.Now().Add(15*time.Second)).Scan(&expiry)
				if err != nil {
					t.Fatal(err)
				}
			}
			// The call confirms the membership before its transaction; the transaction rechecks it
			// as it begins to build, and once more after appending the plan event.
			held.remaining.Store(tc.held)
			var appendHolder pgx.Tx
			if tc.held == 0 {
				appendHolder = e4HoldPlanEvents(t, ctx, db)
			}
			result := e4CallPlanAsynchronously(ctx, client, req)
			if tc.held == 0 {
				e4AwaitHeldPlanEvent(t, ctx, db, appendHolder, result)
			} else {
				select {
				case person := <-held.entered:
					if person != login {
						t.Fatalf("held the wrong person's membership recheck: %s", person)
					}
				case early := <-result:
					t.Fatalf("proposal answered before its held membership recheck: %d %s, %v", early.answer.Status, early.answer.Body, early.err)
				case <-ctx.Done():
					t.Fatal("proposal never reached its held membership recheck")
				}
				var appended bool
				if err := db.Pool.QueryRow(ctx, `select exists (
					select from pg_locks where locktype='relation' and granted and mode='RowExclusiveLock'
						and database=(select oid from pg_database where datname=current_database())
						and relation='going_run_events'::regclass
				)`).Scan(&appended); err != nil || appended != (tc.held == 2) {
					t.Fatalf("plan event appended at the held recheck = %t, want %t (%v)", appended, tc.held == 2, err)
				}
			}
			e4RequirePlanCounts(t, db, id, e4PlanCounts{})
			switch tc.end {
			case "revoke the generation":
				if err := sessions.RevokeSessions(ctx, login); err != nil {
					t.Fatal(err)
				}
				current, found, err := sessions.CurrentSessionGeneration(ctx, login)
				if err != nil || !found || current == generation {
					t.Fatalf("session generation did not change: before=%d after=%d found=%t err=%v", generation, current, found, err)
				}
			case "end the membership":
				// As the end of a sign-in leaves the person's row (identity.Membership.end).
				seedExec(t, db, "end the person's membership after the call confirmed it",
					`update people set refresh_token = null, confirmed_at = null where email = $1`, login)
			case "sign in under another key":
				// A sign-in through a server that seals refresh tokens under a key this one does not
				// hold renews the confirmation and leaves the generation as it was.
				other := peoplestore.NewPgPeopleStore(db.Pool, auth.SingleSigningKey("another-signing-key"), nil)
				if err := other.SignIn(ctx, login, "another-refresh-token", "Alice"); err != nil {
					t.Fatal(err)
				}
				current, found, err := sessions.CurrentSessionGeneration(ctx, login)
				if err != nil || !found || current != generation {
					t.Fatalf("the sign-in under another key moved the generation: before=%d after=%d found=%t err=%v", generation, current, found, err)
				}
			case "age the confirmation":
				// An hour and a second old at the plan transaction's start.
				e4AgeConfirmation(t, ctx, db, login, `plan.xact_start - make_interval(secs => $2) - interval '1 second'`)
			case "age the confirmation since the transaction began":
				// Halfway between the plan transaction's start and now, less the bound: older than
				// the bound at any later read, younger than it at the transaction's start.
				e4AgeConfirmation(t, ctx, db, login, `plan.xact_start + (clock_timestamp() - plan.xact_start) / 2 - make_interval(secs => $2)`)
			case "sign out":
				ended, err := people.EndSubject(ctx, login, "")
				if err != nil || !ended {
					t.Fatalf("sign out while the append waits: ended=%t (%v)", ended, err)
				}
			case "expire the cookie":
				if !time.Now().Before(expiry) {
					t.Fatal("cookie grant already expired when the membership hold was observed")
				}
				testwait.Until(t, "the held sign-in grant's stored expiry to pass", func() (time.Time, bool) {
					now := time.Now()
					return now, !now.Before(expiry)
				})
			}
			if tc.held == 0 {
				if err := appendHolder.Rollback(ctx); err != nil {
					t.Fatalf("release the plan event insert: %v", err)
				}
			}
			release()
			got := testwait.Receive(t, "the proposal after membership resumes", result)
			if remaining := held.remaining.Load(); tc.held != 0 && remaining != 0 {
				t.Errorf("the transaction rechecked the membership %d more times after the held recheck; want none", -remaining)
			}
			if tc.code == "" {
				if got.err != nil || got.answer.Status != http.StatusOK || got.answer.Cut {
					t.Fatalf("same hold with an unchanged grant did not store the proposal: %d %s, %v", got.answer.Status, got.answer.Body, got.err)
				}
				e4RequirePlanCounts(t, db, id, e4PlanCounts{1, 2, 1})
				return
			}
			e4RequirePlanRefusal(t, got.answer, got.err, tc.code, tc.reason)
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
			held := &e4HeldRecheck{entered: make(chan string, 1), released: released}
			cookieIdentity := identity.CookieIdentity{
				SigningKey: testSigningKey, Sessions: sessions,
				Membership: &identity.Membership{People: people, Sessions: sessions},
			}
			mux, _, deps, served := newRegisteredTestServer(t, testServerOptions{store: db, identity: cookieIdentity})
			served.beforeGoingMembershipRecheck = held.recheck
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
			// Serialize whole records with JSON, not JSONB, to preserve the exact
			// saved change and observation text in the row columns.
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

			// Pause the transaction's second membership recheck, after the append on the fresh
			// path. No other request can consume this hold before its entry is observed.
			held.remaining.Store(2)
			result := e4CallPlanAsynchronously(ctx, client, req)
			select {
			case person := <-held.entered:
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
			// The issue detail route on this base does not enforce project access.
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
			mux, db, _, served := newRegisteredTestServer(t, testServerOptions{})
			first := createTestIssue(t, mux, "OPEN", "First issue in the held proposal")
			second := createProjectIssue(t, mux, "OPEN", "Second issue in the held proposal", "")
			id := e4StartRun(t, mux, db, "alice")
			holder := e4HoldPlanEvents(t, ctx, db)
			client, req := e4Lease(t, served, id)
			req.Proposal = &agentwire.PlanProposal{Summary: "Store two pending rows", Changes: []agentwire.PlanChange{
				e4Rename(t, first, "First reviewed title"), e4Rename(t, second, "Second reviewed title", 0),
			}}
			result := e4CallPlanAsynchronously(ctx, client, req)
			e4AwaitHeldPlanEvent(t, ctx, db, holder, result)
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
				testwait.Until(t, "the held worker lease's PostgreSQL deadline to pass", func() (bool, bool) {
					expired := readExpired()
					return expired, expired
				})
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

// e4AgeConfirmation dates login's confirmation at, an expression of plan.xact_start, the start of
// the plan call's transaction (the one that holds the run's grant for share), and of $2, the
// bound in seconds, and requires that it found that transaction.
func e4AgeConfirmation(t *testing.T, ctx context.Context, db *store.Store, login, at string) {
	t.Helper()
	tag, err := db.Pool.Exec(ctx, `update people p set confirmed_at = `+at+`
		from (select a.xact_start from pg_stat_activity a join pg_locks l on l.pid = a.pid
			where l.locktype='relation' and l.granted and l.mode='RowShareLock'
				and l.database=(select oid from pg_database where datname=current_database())
				and l.relation='going_run_grants'::regclass) plan
		where p.email = $1`, login, identity.MembershipMaxAge.Seconds())
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("date the confirmation from the plan transaction's start: %s, %v", tag, err)
	}
}

// e4HoldPlanEvents holds the insert of every plan event in db behind the transaction it answers,
// whose rollback lets the insert go on. The insert holds after its transaction wrote both rows of a
// two-row proposal, and errors instead of holding at any other step.
func e4HoldPlanEvents(t *testing.T, ctx context.Context, db *store.Store) pgx.Tx {
	t.Helper()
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
	testcleanup.Add(t, func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(ctx, `select pg_advisory_xact_lock(158804)`); err != nil {
		t.Fatal(err)
	}
	return holder
}

// e4AwaitHeldPlanEvent waits until the plan call that answers on result waits behind holder
// (e4HoldPlanEvents) to insert its plan event.
func e4AwaitHeldPlanEvent(t *testing.T, ctx context.Context, db *store.Store, holder pgx.Tx, result <-chan e4PlanCallResult) {
	t.Helper()
	holderPID := store.BackendPID(holder)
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
}
