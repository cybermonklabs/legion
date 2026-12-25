package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/going/agent"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	commandWitnessProject = "FERRY"
	commandWitnessAlice   = "alice@d.example"
	commandWitnessBob     = "bob@d.example"
)

type commandWitness struct {
	db          *store.Store
	alice, bob  http.Handler
	handler     http.Handler
	aliceCookie *http.Cookie
	server      *server
}

func newCommandWitness(t *testing.T) commandWitness {
	t.Helper()
	return newCookieCommandWitness(t, storetest.Open(t), false)
}

func newCookieCommandWitness(t *testing.T, db *store.Store, testHooks bool) commandWitness {
	t.Helper()
	return newCommandWitnessWithMembership(t, db, testHooks, nil)
}

func newCommandWitnessWithMembership(t *testing.T, db *store.Store, testHooks bool, wrap func(auth.PeopleStore) auth.PeopleStore) commandWitness {
	t.Helper()
	people := peoplestore.NewPgPeopleStore(db.Pool, testSigningKey, nil)
	sessions := peoplestore.NewPgSessionStore(db.Pool)
	var membership auth.PeopleStore = people
	if wrap != nil {
		membership = wrap(people)
	}
	mux, _, _, served := newRegisteredTestServer(t, testServerOptions{store: db, testHooks: testHooks, identity: identity.CookieIdentity{
		SigningKey: testSigningKey, Sessions: sessions,
		Membership: &identity.Membership{People: membership, Sessions: sessions},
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
		cookie, err := http.ParseSetCookie(auth.IssueSessionCookie(login, generation, testSigningKey, false))
		if err != nil {
			t.Fatal(err)
		}
		return cookie, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r.AddCookie(cookie)
			mux.ServeHTTP(w, r.WithContext(t.Context()))
		})
	}
	aliceCookie, alice := signIn(commandWitnessAlice)
	_, bob := signIn(commandWitnessBob)
	return commandWitness{db: db, alice: alice, bob: bob, handler: mux, aliceCookie: aliceCookie, server: served}
}

func newHeaderCommandWitness(t *testing.T) commandWitness {
	t.Helper()
	return newHeaderCommandWitnessWithOptions(t, testServerOptions{})
}

func newHeaderCommandWitnessWithOptions(t *testing.T, options testServerOptions) commandWitness {
	t.Helper()
	mux, db, _, served := newRegisteredTestServer(t, options)
	asPerson := func(login string) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			r.Header.Set(identity.UserHeader, login)
			mux.ServeHTTP(w, r.WithContext(t.Context()))
		})
	}
	return commandWitness{db: db, alice: asPerson(commandWitnessAlice), bob: asPerson(commandWitnessBob), server: served}
}

func requireCommandStatus(t *testing.T, name string, res *httptest.ResponseRecorder, want int) {
	t.Helper()
	if res.Code != want {
		t.Fatalf("%s: HTTP %d, want %d; body: %s", name, res.Code, want, res.Body)
	}
}

type commandIssue struct {
	key, title, parent, status string
	seq                        int
}

func (w commandWitness) issues(t *testing.T) []commandIssue {
	t.Helper()
	rows, err := w.db.Pool.Query(t.Context(), `select key, title, coalesce(parent_key, ''), status, last_seq
		from issues where project_key = $1 order by key`, commandWitnessProject)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var issues []commandIssue
	for rows.Next() {
		var issue commandIssue
		if err := rows.Scan(&issue.key, &issue.title, &issue.parent, &issue.status, &issue.seq); err != nil {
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

func (w commandWitness) unchanged(t *testing.T, before []commandIssue) {
	t.Helper()
	if after := w.issues(t); !slices.Equal(after, before) {
		t.Fatalf("command unexpectedly wrote an issue or issue event:\nbefore %+v\nafter  %+v", before, after)
	}
}

func (w commandWitness) newChild(t *testing.T, title, parent string) string {
	t.Helper()
	res := dispatchRequest(t, w.alice, http.MethodPost, "/api/v2/issues", map[string]string{
		"project": commandWitnessProject, "title": title, "parent": parent,
	}, "")
	requireCommandStatus(t, "seed child issue", res, http.StatusCreated)
	return decodeBody[struct{ Key string }](t, res).Key
}

func commandJSON(t *testing.T, value any) json.RawMessage {
	t.Helper()
	body, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func (w commandWitness) readPlan(t *testing.T, path string) goingplan.Plan {
	t.Helper()
	res := dispatchRequest(t, w.alice, http.MethodGet, path+"/plan", nil, "")
	requireCommandStatus(t, "read stored plan", res, http.StatusOK)
	plan := decodeBody[goingplan.Plan](t, res)
	if plan.Version == "" || len(plan.Rows) == 0 {
		t.Fatalf("plan has no presented version or rows: %s", res.Body)
	}
	return plan
}

func (w commandWitness) propose(t *testing.T, words string, changes ...agentwire.PlanChange) (string, agentwire.Client) {
	t.Helper()
	created := dispatchRequest(t, w.alice, http.MethodPost, commandBarRuns, goingRunInput{Words: words}, "")
	requireCommandStatus(t, "start command run", created, http.StatusCreated)
	id := decodeBody[struct{ ID string }](t, created).ID
	client, request := e4Lease(t, w.server, id)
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
	requireAgentCode(t, err, agentwire.CodeWriteNotApproved)
	return commandBarRuns + "/" + id, client
}

type commandTick struct {
	Row    int               `json:"row"`
	Tick   bool              `json:"tick"`
	Values map[string]string `json:"values,omitempty"`
}

func (w commandWitness) review(t *testing.T, path string, plan goingplan.Plan, rows ...commandTick) *httptest.ResponseRecorder {
	t.Helper()
	return dispatchRequest(t, w.alice, http.MethodPut, path+"/plan-review", struct {
		Decision string        `json:"decision"`
		Plan     int           `json:"plan"`
		Version  string        `json:"version"`
		Rows     []commandTick `json:"rows,omitempty"`
	}{"approve", plan.Number, plan.Version, rows}, "")
}

func claimCommandRows(t *testing.T, client agentwire.Client, runID string, want []int) (*agentwire.ClaimedRun, int) {
	t.Helper()
	claim, err := client.Claim(t.Context(), agentwire.ClaimRequest{Instance: "command-apply-witness"})
	if err != nil || claim.Run == nil || claim.Run.ID != runID {
		t.Fatalf("approval did not resume the original run: %+v, %v", claim.Run, err)
	}
	run := claim.Run
	var rows []int
	for _, row := range run.Rows {
		rows = append(rows, row.Row)
	}
	if !slices.Equal(rows, want) {
		t.Fatalf("worker got rows %v, want only the approved rows in order %v", rows, want)
	}
	step := 1
	for _, record := range run.History {
		step = max(step, record.Step+1)
	}
	return run, step
}

func applyCommandRows(t *testing.T, client agentwire.Client, runID string, want []int, refused ...agentwire.PlanRun) {
	t.Helper()
	run, _ := recordCommandRows(t, client, runID, want, refused...)
	if err := client.End(t.Context(), agentwire.EndRequest{Run: run.ID, LeaseToken: run.LeaseToken, State: agentwire.StateDone}); err != nil {
		t.Fatal(err)
	}
}

func recordCommandRows(t *testing.T, client agentwire.Client, runID string, want []int, refused ...agentwire.PlanRun) (*agentwire.ClaimedRun, int) {
	t.Helper()
	run, step := claimCommandRows(t, client, runID, want)
	for i, row := range refused {
		_, err := client.Call(t.Context(), agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken,
			Step: step, Call: i + 2, Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments})
		requireAgentCode(t, err, agentwire.CodeWriteNotApproved)
	}
	for _, row := range run.Rows {
		result, err := client.Call(t.Context(), agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken,
			Step: step, Call: 1, Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments})
		if err != nil || result.Status < 200 || result.Status >= 300 || result.Cut {
			t.Fatalf("run approved row %d: HTTP %d %s, %v", row.Row, result.Status, result.Body, err)
		}
		body := commandJSON(t, map[string]any{
			"call":   map[string]any{"tool": row.Tool, "arguments": row.Arguments},
			"result": fmt.Sprintf("step %d, call 1: status %d\n%s", step, result.Status, result.Body),
		})
		if _, err := client.Step(t.Context(), agentwire.StepRequest{Run: run.ID, LeaseToken: run.LeaseToken,
			Step: step, Kind: agentwire.StepTool, Body: body}); err != nil {
			t.Fatalf("save the result of row %d: %v", row.Row, err)
		}
		step++
	}
	return run, step
}

func TestWorkerDraftAcceptsSavedCommittedWrite(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	issue := createTestIssue(t, w.alice, commandWitnessProject, "Draft timetable")
	const title = "Published timetable"
	path, client := w.propose(t, "Publish the ferry timetable", e4Rename(t, issue, title))
	plan := w.readPlan(t, path)
	requireCommandStatus(t, "approve the rename while signed in", w.review(t, path, plan, commandTick{Row: 0, Tick: true}), http.StatusOK)
	run, nextStep := recordCommandRows(t, client, plan.Run, []int{0})
	e4IssueTitle(t, w.alice, issue, "", title)
	applied := w.issues(t)

	requireCommittedWrite := func() {
		t.Helper()
		var signedApproval, savedLanding bool
		var landings, writes int
		err := w.db.Pool.QueryRow(t.Context(), `select
			exists(select from going_run_grants g join going_plans p on p.run_id = g.run_id
				where g.run_id = $1::uuid and p.plan = $2 and g.login = $6 and g.kind = 'sign_in'
					and p.approver_kind = 'sign_in' and p.approver_generation = g.generation),
			exists(select from going_plan_landings l join going_run_steps s
				on s.run_id = l.run_id and s.step = l.step
				where l.run_id = $1::uuid and l.plan = $2 and l.row = 0 and l.step = $3
					and l.call = 1 and l.effect is not null and s.kind = 'tool'
					and s.body#>>'{call,tool}' = 'dispatch_issue_update'
					and s.body#>>'{call,arguments,issue}' = $4 and s.body#>>'{call,arguments,title}' = $5),
			(select count(*) from going_plan_landings where run_id = $1::uuid),
			(select count(*) from events where issue_key = $4 and type = 'issue.updated'
				and actor->>'id' = $6 and actor->'act'->>'run' = $1::text)`,
			run.ID, plan.Number, nextStep-1, issue, title, commandWitnessAlice).
			Scan(&signedApproval, &savedLanding, &landings, &writes)
		if err != nil || !signedApproval || !savedLanding || landings != 1 || writes != 1 {
			t.Fatalf("want one saved, committed write from the signed-in approval: signed=%t saved=%t landings=%d writes=%d err=%v",
				signedApproval, savedLanding, landings, writes, err)
		}
	}
	requireCommittedWrite()

	draft, err := client.Frames(t.Context(), agentwire.FramesRequest{Run: run.ID, LeaseToken: run.LeaseToken,
		Frames: []agentwire.Frame{{Name: "call", Data: commandJSON(t, map[string]any{"step": nextStep, "kind": "model"})}},
	})
	if err != nil || draft.Sequence == 0 {
		t.Errorf("append draft after saved committed write: sequence=%d err=%v", draft.Sequence, err)
	}
	requireCommittedWrite()
	w.unchanged(t, applied)
}

func reverseCommand(handler http.Handler, path string) *httptest.ResponseRecorder {
	res := httptest.NewRecorder()
	handler.ServeHTTP(res, httptest.NewRequest(http.MethodPut, path+"/reversal", nil))
	return res
}

func TestSignedInCommandApprovalAndUndo(t *testing.T) {
	t.Parallel()
	t.Run("ordered_split_with_selective_approval_and_real_reversal", func(t *testing.T) {
		w := newCommandWitness(t)
		parent := createTestIssue(t, w.alice, commandWitnessProject, "Original ferry work")
		first := w.newChild(t, "Dock timetable", parent)
		second := w.newChild(t, "Crew rota", parent)
		omitted := w.newChild(t, "Maintenance schedule", parent)
		before := w.issues(t)
		create := func(title string) agentwire.PlanChange {
			return agentwire.PlanChange{Tool: "dispatch_issue", Arguments: commandJSON(t, map[string]string{
				"project": commandWitnessProject, "parent": parent, "title": title,
			})}
		}
		move := func(issue string, slot int) agentwire.PlanChange {
			return agentwire.PlanChange{Tool: "dispatch_issue_update", Needs: []int{slot}, Arguments: commandJSON(t, map[string]string{
				"issue": issue, "parent": fmt.Sprintf("$%d", slot),
			})}
		}
		path, client := w.propose(t, "Split the ferry work and update the schedule title",
			create("Dock work"), move(first, 0), create("Crew work"), move(second, 2),
			create("Maintenance work"), move(omitted, 4), e4Rename(t, first, "Published timetable"))
		plan := w.readPlan(t, path)
		if plan.State != "waiting" || len(plan.Rows) != 7 || !slices.Equal(plan.Rows[1].Needs, []int{0}) ||
			!slices.Equal(plan.Rows[3].Needs, []int{2}) || !slices.Equal(plan.Rows[5].Needs, []int{4}) {
			t.Fatalf("the plan did not show the three ordered create/move pairs: %+v", plan)
		}
		w.unchanged(t, before)

		res := w.review(t, path, plan,
			commandTick{Row: 0, Tick: true}, commandTick{Row: 1, Tick: true},
			commandTick{Row: 2, Tick: true}, commandTick{Row: 3, Tick: true},
			commandTick{Row: 4, Tick: false}, commandTick{Row: 5, Tick: true},
			commandTick{Row: 6, Tick: true, Values: map[string]string{"title": "Reviewed timetable"}})
		requireCommandStatus(t, "approve selected rows via PUT /api/v2/going-runs/{id}/plan-review", res, http.StatusOK)
		applyCommandRows(t, client, plan.Run, []int{0, 1, 2, 3, 6},
			agentwire.PlanRun{PlanRow: agentwire.PlanRow{Plan: plan.Number, Row: 4},
				Tool: "dispatch_issue", Arguments: create("Maintenance work").Arguments},
			agentwire.PlanRun{PlanRow: agentwire.PlanRow{Plan: plan.Number, Row: 5},
				Tool: "dispatch_issue_update", Arguments: move(omitted, 4).Arguments},
			agentwire.PlanRun{PlanRow: agentwire.PlanRow{Plan: plan.Number, Row: 6},
				Tool: "dispatch_issue_update", Arguments: e4Rename(t, first, "Unapproved replacement title").Arguments})

		applied := w.issues(t)
		if len(applied) != len(before)+2 {
			t.Fatalf("split must create only its two approved issues: %+v", applied)
		}
		find := func(issues []commandIssue, title string) commandIssue {
			t.Helper()
			at := slices.IndexFunc(issues, func(issue commandIssue) bool { return issue.title == title })
			if at < 0 {
				t.Fatalf("missing %q in %+v", title, issues)
			}
			return issues[at]
		}
		dock, crew := find(applied, "Dock work"), find(applied, "Crew work")
		if dock.parent != parent || crew.parent != parent || find(applied, "Reviewed timetable").parent != dock.key ||
			find(applied, "Crew rota").parent != crew.key || find(applied, "Maintenance schedule").parent != parent {
			t.Fatalf("child moves did not use their own approved create results: %+v", applied)
		}
		if dock.status == "done" || crew.status == "done" {
			t.Fatalf("new issues were not open before Undo: dock=%+v crew=%+v", dock, crew)
		}

		const later = "Bob's revised timetable"
		res = dispatchRequest(t, w.bob, http.MethodPatch, "/api/v2/issues/"+first, map[string]string{"title": later}, "")
		requireCommandStatus(t, "Bob edits after the run", res, http.StatusOK)
		var editor string
		if err := w.db.Pool.QueryRow(t.Context(), `select actor->>'id' from events where issue_key = $1
			and type = 'issue.updated' order by seq desc limit 1`, first).Scan(&editor); err != nil || editor != commandWitnessBob {
			t.Fatalf("the later edit was not recorded as Bob's: actor=%q err=%v", editor, err)
		}
		res = reverseCommand(w.alice, path)
		requireCommandStatus(t, "Undo via PUT /api/v2/going-runs/{id}/reversal", res, http.StatusOK)
		outcome := decodeBody[struct {
			Lines []struct {
				Row    int
				Fields []struct {
					Field string
					OK    bool
					By    *struct{ ID string }
				}
			}
		}](t, res)
		var reversed []int
		var keptBob bool
		for _, line := range outcome.Lines {
			reversed = append(reversed, line.Row)
			for _, field := range line.Fields {
				keptBob = keptBob || line.Row == 6 && field.Field == "title" && !field.OK && field.By != nil && field.By.ID == commandWitnessBob
			}
		}
		if !slices.Equal(reversed, []int{6, 3, 2, 1, 0}) || !keptBob {
			t.Fatalf("Undo did not handle the landed rows newest first and name Bob's retained edit: %s", res.Body)
		}
		undone := w.issues(t)
		if len(undone) != len(applied) || find(undone, later).parent != parent || find(undone, "Crew rota").parent != parent ||
			find(undone, "Maintenance schedule").parent != parent || find(undone, "Dock work").status != "done" ||
			find(undone, "Crew work").status != "done" {
			t.Fatalf("Undo must restore both moves, close both creates and keep Bob's title: %+v", undone)
		}
		var posts int
		if err := w.db.Pool.QueryRow(t.Context(), `select
			(select count(*) from messages where issue_key in ($1, $2)) +
			(select count(*) from comments where issue_key in ($1, $2))`, dock.key, crew.key).Scan(&posts); err != nil || posts != 0 {
			t.Fatalf("closing the two created issues must not post: count=%d err=%v", posts, err)
		}
	})

	t.Run("changed_item_requires_a_fresh_review_without_writing", func(t *testing.T) {
		w := newCommandWitness(t)
		issue := createTestIssue(t, w.alice, commandWitnessProject, "Original tide chart")
		before := w.issues(t)
		path, client := w.propose(t, "Rename the tide chart", e4Rename(t, issue, "Published tide chart"))
		shown := w.readPlan(t, path)
		w.unchanged(t, before)

		const later = "Bob's tide chart"
		res := dispatchRequest(t, w.bob, http.MethodPatch, "/api/v2/issues/"+issue, map[string]string{"title": later}, "")
		requireCommandStatus(t, "Bob edits the shown item", res, http.StatusOK)
		e4IssueTitle(t, w.alice, issue, "", later)
		afterBob := w.issues(t)
		res = w.review(t, path, shown, commandTick{Row: 0, Tick: true})
		if res.Code == http.StatusConflict {
			if code := decodeBody[struct{ Code string }](t, res).Code; code != "GOING_PLAN_CHANGED" {
				t.Fatalf("stale review refused for the wrong reason: %s", res.Body)
			}
		} else {
			requireCommandStatus(t, "re-review via PUT /api/v2/going-runs/{id}/plan-review", res, http.StatusOK)
		}
		w.unchanged(t, afterBob)
		claim, err := client.Claim(t.Context(), agentwire.ClaimRequest{Instance: "stale-review-witness"})
		if err != nil || claim.Run != nil {
			t.Fatalf("stale approval released work to a worker: %+v, %v", claim.Run, err)
		}
		fresh := w.readPlan(t, path)
		if fresh.Version == shown.Version || fresh.State != "waiting" || len(fresh.Rows) != 1 || fresh.Rows[0].State != "waiting" {
			t.Fatalf("stale approval did not produce a fresh waiting revision: shown=%+v fresh=%+v", shown, fresh)
		}
		var now struct{ Title string }
		if err := json.Unmarshal(fresh.Rows[0].Before, &now); err != nil || now.Title != later {
			t.Fatalf("the refreshed row must show Bob's title for review: %s, %v", fresh.Rows[0].Before, err)
		}
		res = w.review(t, path, fresh, commandTick{Row: 0, Tick: true})
		requireCommandStatus(t, "approve the refreshed version", res, http.StatusOK)
		applyCommandRows(t, client, fresh.Run, []int{0})
		e4IssueTitle(t, w.alice, issue, "", "Published tide chart")
	})

	t.Run("failed_create_blocks_a_dependent_move", func(t *testing.T) {
		w := newCommandWitness(t)
		parent := createTestIssue(t, w.alice, commandWitnessProject, "Summer ferry service")
		child := w.newChild(t, "Put the fare chart at the gangway", parent)
		destination := w.newChild(t, "Passenger communications", parent)
		const title = "Test the emergency navigation beacon"
		add := map[string]string{"project": commandWitnessProject, "parent": parent, "title": title}
		path, client := w.propose(t, "Create a beacon test, then move the fare chart",
			agentwire.PlanChange{Tool: "dispatch_issue", Arguments: commandJSON(t, add)},
			agentwire.PlanChange{
				Tool: "dispatch_issue_update", Needs: []int{0},
				Arguments: commandJSON(t, map[string]string{"issue": child, "parent": destination}),
			})
		plan := w.readPlan(t, path)
		review := w.review(t, path, plan, commandTick{Row: 0, Tick: true}, commandTick{Row: 1, Tick: true})
		requireCommandStatus(t, "approve the create and its dependent move via PUT /api/v2/going-runs/{id}/plan-review", review, http.StatusOK)

		bobCreated := dispatchRequest(t, w.bob, http.MethodPost, "/api/v2/issues", add, "")
		requireCommandStatus(t, "Bob creates the competing issue", bobCreated, http.StatusCreated)
		before := w.issues(t)
		run, step := claimCommandRows(t, client, plan.Run, []int{0, 1})
		create := run.Rows[0]
		res, err := client.Call(t.Context(), agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken,
			Step: step, Call: 1, Kind: agentwire.KindRoute, Row: &create.PlanRow, Tool: create.Tool, Arguments: create.Arguments})
		var failure struct{ Code string }
		if err != nil || res.Status != http.StatusConflict || json.Unmarshal(res.Body, &failure) != nil || failure.Code != "POSSIBLE_DUPLICATE" {
			t.Fatalf("the real issue-create route did not refuse the duplicate: HTTP %d %s, %v", res.Status, res.Body, err)
		}
		move := run.Rows[1]
		_, err = client.Call(t.Context(), agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken,
			Step: step + 1, Call: 1, Kind: agentwire.KindRoute, Row: &move.PlanRow, Tool: move.Tool, Arguments: move.Arguments})
		requireAgentCode(t, err, agentwire.CodeRowSkipped)
		w.unchanged(t, before)
	})
}

func TestWorkerAppliesApprovedRowsAndUndo(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	parent := createTestIssue(t, w.alice, commandWitnessProject, "Original ferry work")
	child := w.newChild(t, "Dock timetable", parent)
	path, client := w.propose(t, "Create dock work and move the timetable under it",
		agentwire.PlanChange{Tool: "dispatch_issue", Arguments: commandJSON(t, map[string]string{
			"project": commandWitnessProject, "parent": parent, "title": "Dock work",
		})},
		agentwire.PlanChange{Tool: "dispatch_issue_update", Needs: []int{0}, Arguments: commandJSON(t, map[string]string{
			"issue": child, "parent": "$0",
		})})
	plan := w.readPlan(t, path)
	requireCommandStatus(t, "approve both dependent rows", w.review(t, path, plan,
		commandTick{Row: 0, Tick: true}, commandTick{Row: 1, Tick: true}), http.StatusOK)
	defer s7StartWorker(t, client, agent.Config{})()
	if state := s7Wait(t, w.db, plan.Run); state != agentwire.StateDone {
		t.Fatalf("approved run ended %q, want done", state)
	}
	applied := w.readPlan(t, path)
	if applied.State != "done" || applied.Rows[0].State != "done" || applied.Rows[1].State != "done" {
		t.Fatalf("approved rows did not both land: %+v", applied)
	}
	landings, err := goingplan.Landings(t.Context(), w.db.Pool, plan.Run)
	if err != nil || len(landings) != 2 {
		t.Fatalf("want two recorded writes, got %+v, %v", landings, err)
	}
	for i, landing := range landings {
		if landing.Row != i || landing.Step != 3+i || landing.Call != 1 || landing.Effect == nil {
			t.Fatalf("row %d was not recorded at the next step after review: %+v", i, landing)
		}
	}
	dock := landings[0].Effect.Item
	find := func(key string) commandIssue {
		t.Helper()
		issues := w.issues(t)
		i := slices.IndexFunc(issues, func(issue commandIssue) bool { return issue.key == key })
		if i < 0 {
			t.Fatalf("issue %s is missing from %+v", key, issues)
		}
		return issues[i]
	}
	if got := find(dock); got.title != "Dock work" || got.parent != parent {
		t.Fatalf("unexpected created issue: %+v", got)
	}
	if got := find(child); got.parent != dock {
		t.Fatalf("the dependent move did not use the new issue: %+v", got)
	}
	res := reverseCommand(w.alice, path)
	requireCommandStatus(t, "Undo the worker's writes", res, http.StatusOK)
	if got := find(child); got.parent != parent {
		t.Fatalf("Undo did not restore the original parent: %+v", got)
	}
	if got := find(dock); got.status != "done" {
		t.Fatalf("Undo did not close the issue the run created: %+v", got)
	}
}

func TestWorkerParksApprovedRowsWhenTargetChanges(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	first := createTestIssue(t, w.alice, commandWitnessProject, "Original tide chart")
	second := createTestIssue(t, w.alice, commandWitnessProject, "Original timetable")
	path, client := w.propose(t, "Publish the tide chart and the timetable",
		e4Rename(t, first, "Published tide chart"), e4Rename(t, second, "Published timetable"))
	plan := w.readPlan(t, path)
	res := w.review(t, path, plan, commandTick{Row: 0, Tick: true}, commandTick{Row: 1, Tick: true})
	requireCommandStatus(t, "approve both rows", res, http.StatusOK)
	approved := decodeBody[goingplan.Plan](t, res)
	if approved.State != "approved" {
		t.Fatalf("the review did not approve the rows: %s", res.Body)
	}
	const later = "Bob's tide chart"
	res = dispatchRequest(t, w.bob, http.MethodPatch, "/api/v2/issues/"+first, map[string]string{"title": later}, "")
	requireCommandStatus(t, "edit the target after approval", res, http.StatusOK)
	before := w.issues(t)

	defer s7StartWorker(t, client, agent.Config{})()
	run := j1AwaitPlanOrEnd(t, w, plan.Run, commandWitnessAlice)
	if run.State != agentwire.StateWaiting {
		t.Fatalf("changed target left the run %q, want waiting", run.State)
	}
	fresh := w.readPlan(t, path)
	if fresh.State != "waiting" || fresh.Version == approved.Version || fresh.Rows[0].State != "waiting" {
		t.Fatalf("the server did not refresh the changed row for review: %+v", fresh)
	}
	var observed struct{ Title string }
	if err := json.Unmarshal(fresh.Rows[0].Before, &observed); err != nil || observed.Title != later {
		t.Fatalf("the refreshed row did not show the new title: %s, %v", fresh.Rows[0].Before, err)
	}
	var released bool
	if err := w.db.Pool.QueryRow(t.Context(), `select lease_token is null from going_runs where id = $1`, plan.Run).
		Scan(&released); err != nil || !released {
		t.Fatalf("the waiting run still has a lease: released=%t, err=%v", released, err)
	}
	w.unchanged(t, before)

	requireCommandStatus(t, "approve the refreshed plan", w.review(t, path, fresh,
		commandTick{Row: 0, Tick: true}, commandTick{Row: 1, Tick: true}), http.StatusOK)
	if state := s7Wait(t, w.db, plan.Run); state != agentwire.StateDone {
		t.Fatalf("reapproved run ended %q, want done", state)
	}
	e4IssueTitle(t, w.alice, first, "", "Published tide chart")
	e4IssueTitle(t, w.alice, second, "", "Published timetable")
}

func TestWorkerContinuesAfterDependentRowIsSkipped(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	parent := createTestIssue(t, w.alice, commandWitnessProject, "Summer ferry service")
	child := w.newChild(t, "Original timetable", parent)
	other := w.newChild(t, "Original tide chart", parent)
	add := map[string]string{
		"project": commandWitnessProject, "parent": parent, "title": "Test the navigation beacon",
	}
	path, client := w.propose(t, "Create a beacon test, prepare the timetable, and publish the tide chart",
		agentwire.PlanChange{Tool: "dispatch_issue", Arguments: commandJSON(t, add)},
		e4Rename(t, child, "Prepared timetable", 0), e4Rename(t, other, "Published tide chart"))
	plan := w.readPlan(t, path)
	requireCommandStatus(t, "approve the create and both renames", w.review(t, path, plan,
		commandTick{Row: 0, Tick: true}, commandTick{Row: 1, Tick: true}, commandTick{Row: 2, Tick: true}), http.StatusOK)
	res := dispatchRequest(t, w.bob, http.MethodPost, "/api/v2/issues", add, "")
	requireCommandStatus(t, "create a duplicate after approval", res, http.StatusCreated)

	defer s7StartWorker(t, client, agent.Config{})()
	if state := s7Wait(t, w.db, plan.Run); state != agentwire.StateDone {
		t.Fatalf("run stopped before the independent row: %q", state)
	}
	applied := w.readPlan(t, path)
	if applied.Rows[0].State != "failed" || applied.Rows[1].State != "skipped" || applied.Rows[2].State != "done" {
		t.Fatalf("want a failed create, skipped dependent row and completed independent row: %+v", applied)
	}
	e4IssueTitle(t, w.alice, child, "", "Original timetable")
	e4IssueTitle(t, w.alice, other, "", "Published tide chart")
}

func TestWorkerEndsAppliedPlanAfterLeaseExpires(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	issue := createTestIssue(t, w.alice, commandWitnessProject, "Draft timetable")
	path, client := w.propose(t, "Publish the timetable", e4Rename(t, issue, "Published timetable"))
	plan := w.readPlan(t, path)
	requireCommandStatus(t, "approve the rename", w.review(t, path, plan, commandTick{Row: 0, Tick: true}), http.StatusOK)
	run, step := claimCommandRows(t, client, plan.Run, []int{0})
	row := run.Rows[0]
	res, err := client.Call(t.Context(), agentwire.CallRequest{
		Run: run.ID, LeaseToken: run.LeaseToken, Kind: agentwire.KindRoute,
		Tool: row.Tool, Arguments: row.Arguments, Row: &row.PlanRow, Step: step, Call: 1,
	})
	if err != nil || res.Status != http.StatusOK {
		t.Fatalf("apply the row before losing the lease: HTTP %d, %s, %v", res.Status, res.Body, err)
	}
	before := w.issues(t)
	s7Exec(t, w.db, `update going_runs set lease_ends_at = now() - interval '1 second' where id = $1`, plan.Run)

	defer s7StartWorker(t, client, agent.Config{})()
	if state := s7Wait(t, w.db, plan.Run); state != agentwire.StateDone {
		t.Fatalf("the replacement worker ended the applied plan %q, want done", state)
	}
	w.unchanged(t, before)
}
