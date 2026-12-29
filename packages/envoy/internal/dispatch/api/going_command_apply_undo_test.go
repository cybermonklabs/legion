package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	commandWitnessProject = "FERRY"
	commandWitnessAlice   = "alice@d.example"
	commandWitnessBob     = "bob@d.example"
)

type commandWitness struct {
	db          *store.Store
	alice, bob  http.Handler
	person      func(login string) http.Handler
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
	people := peoplestore.NewPgPeopleStore(db.Pool, testSigningKey, nil)
	sessions := peoplestore.NewPgSessionStore(db.Pool)
	mux, _, _, served := newRegisteredTestServer(t, testServerOptions{store: db, testHooks: testHooks, identity: identity.CookieIdentity{
		SigningKey: testSigningKey, Sessions: sessions,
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
	return commandWitness{db: db, alice: asPerson(commandWitnessAlice), bob: asPerson(commandWitnessBob), person: asPerson, server: served}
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
	if err := client.End(t.Context(), agentwire.EndRequest{Run: run.ID, LeaseToken: run.LeaseToken, State: agentwire.StateDone}); err != nil {
		t.Fatal(err)
	}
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
		read := dispatchRequest(t, w.alice, http.MethodGet, path, nil, "")
		requireCommandStatus(t, "read the run", read, http.StatusOK)
		told := decodeBody[goingRunWithPlan](t, read).Plan
		if told == nil || told.Titles[child] != "Put the fare chart at the gangway" || told.Titles[destination] != "Passenger communications" ||
			!strings.HasPrefix(told.Rows[0].Reason, "possible duplicate of ") || told.Rows[1].Reason != "Change 1 was not made, and this one needs it." {
			t.Fatalf("the person is not told why the rows failed: %s", read.Body)
		}
	})
}

func (w commandWitness) approvedSuggestions(t *testing.T, documents ...commandDocumentFixture) (path string, client agentwire.Client, calls []agentwire.CallRequest) {
	t.Helper()
	var changes []agentwire.PlanChange
	var ticks []commandTick
	var want []int
	for index, document := range documents {
		changes = append(changes, document.suggestChange(t))
		ticks, want = append(ticks, commandTick{Row: index, Tick: true}), append(want, index)
	}
	path, client = w.propose(t, commandDocumentWords, changes...)
	plan := w.readPlan(t, path)
	requireCommandStatus(t, "approve the suggestions", w.review(t, path, plan, ticks...), http.StatusOK)
	run, step := claimCommandRows(t, client, plan.Run, want)
	for index, row := range run.Rows {
		calls = append(calls, agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken,
			Step: step + index, Call: 1, Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments})
	}
	if _, err := w.db.Pool.Exec(t.Context(), `update going_runs set lease_ends_at = statement_timestamp() + interval '1 hour' where id = $1::uuid`, run.ID); err != nil {
		t.Fatalf("keep the run's lease as its agent does by renewing it: %v", err)
	}
	return path, client, calls
}

func (f commandDocumentFixture) onAnotherIssue(t *testing.T) commandDocumentFixture {
	t.Helper()
	created := dispatchRequest(t, f.alice, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": commandWitnessProject, "title": "Harbour signs", "spec": commandDocumentBefore, "force": true}, "")
	requireCommandStatus(t, "create another issue", created, http.StatusCreated)
	issue := decodeBody[struct {
		Key               string `json:"key"`
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}](t, created)
	return commandDocumentFixture{commandWitness: f.commandWitness, issue: issue.Key, artifact: issue.PrimaryArtifactID}
}

func (f commandDocumentFixture) beside(t *testing.T, name string) commandDocumentFixture {
	t.Helper()
	created := dispatchRequest(t, f.alice, http.MethodPost, "/api/v1/issues/"+f.issue+"/artifacts", map[string]any{"name": name, "content": commandDocumentBefore}, "")
	requireCommandStatus(t, "create a document of the issue", created, http.StatusCreated)
	return commandDocumentFixture{commandWitness: f.commandWitness, issue: f.issue, artifact: decodeBody[struct {
		Artifact struct{ ID string }
	}](t, created).Artifact.ID}
}

type rowEnding struct {
	answer agentwire.CallAnswer
	err    error
}

func (e rowEnding) requireCarriedOut(t *testing.T) {
	t.Helper()
	if e.err != nil || e.answer.Status != http.StatusCreated {
		t.Fatalf("an approved row on a busy issue answered HTTP %d %s, %v; want it carried out", e.answer.Status, e.answer.Body, e.err)
	}
}

func refusedTurns(t *testing.T, registry *metrics.Registry, outcome string) int {
	t.Helper()
	const name = "envoy_dispatch_owner_turn_wait_seconds"
	for line := range strings.SplitSeq(string(registry.Text(name)), "\n") {
		if count, found := strings.CutPrefix(line, name+`_count{writer="request",outcome="`+outcome+`"} `); found {
			refused, err := strconv.Atoi(count)
			if err != nil {
				t.Fatalf("the value of %q: %v", line, err)
			}
			return refused
		}
	}
	return 0
}

// A busy issue refuses the write of an approved row by either limit, with nothing stored. The row
// stays approved, tries again without a connection of its own in between, and is carried out once
// when the issue is free.
func TestABusyIssueNeverEndsAnApprovedRow(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, outcome string
		waiting       int
		limit         func(w commandWitness, limits *store.TurnLimits)
	}{
		{"at the end of its own wait, where no request has a limit", "expired", 0, func(w commandWitness, _ *store.TurnLimits) {
			w.server.goingTurnLimit = 200 * time.Millisecond
		}},
		{"behind a full queue", "full", 2, func(_ commandWitness, limits *store.TurnLimits) { limits.Requests = 2 }},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			w := newHeaderCommandWitness(t)
			registry := metrics.New()
			w.db.Pool.RegisterTurnMetrics(registry)
			document := seedCommandDocument(t, w)
			issue := document.issue
			path, client, calls := w.approvedSuggestions(t, document)
			limits := w.db.Pool.TurnLimits()
			test.limit(w, &limits)
			w.db.Pool.SetTurnLimitsForTest(limits)

			awaitSettled(t, w.db, document.artifact)
			hold := holdIssueElsewhere(t, storetest.SecondProcess(t, w.db), issue)
			comments := make(chan int, test.waiting)
			for range test.waiting {
				go func() {
					comments <- dispatchRequest(t, w.alice, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "It waits."}, "").Code
				}()
			}
			inLine := int32(min(test.waiting, 1))
			if test.waiting > 0 {
				storetest.WaitForLockWaiters(t, hold.Tx, 1)
				testwait.Until(t, "the other comments to wait in memory", func() (int, bool) {
					waiting := w.db.Pool.WritersInMemoryForTest()
					return waiting, waiting == test.waiting-1
				})
			}
			ended := make(chan rowEnding, 1)
			go func() {
				answer, err := client.Call(t.Context(), calls[0])
				ended <- rowEnding{answer, err}
			}()
			still := func() {
				select {
				case early := <-ended:
					t.Fatalf("the row ended while its issue was busy: HTTP %d %s, %v", early.answer.Status, early.answer.Body, early.err)
				default:
				}
			}
			testwait.Until(t, "the busy issue to refuse the row twice", func() (int, bool) {
				still()
				refused := refusedTurns(t, registry, test.outcome)
				return refused, refused >= 2
			})
			testwait.Until(t, "the row to hold no connection between two tries", func() (int32, bool) {
				still()
				acquired := w.db.Pool.Stat().AcquiredConns()
				return acquired, acquired == inLine
			})
			if state := w.readPlan(t, path).Rows[0].State; state != "approved" {
				t.Fatalf("the refused row stands as %q, want approved", state)
			}
			hold.Release()
			testwait.Receive(t, "the approved row to end", ended).requireCarriedOut(t)
			for range test.waiting {
				if code := testwait.Receive(t, "a comment that waited", comments); code != http.StatusCreated {
					t.Errorf("a comment that waited answered HTTP %d, want 201", code)
				}
			}
			if state := w.readPlan(t, path).Rows[0].State; state != "done" {
				t.Fatalf("the row stands as %q once its issue was free, want done", state)
			}
			document.requireSuggestions(t, 1, 1)
		})
	}
}

// A process carries out at most goingCallSlots rows at once. Behind one busy issue each holds one
// connection while its write waits, one more stands in line for the lock, and none is held once
// every row waits for its next try.
func TestApprovedRowsBehindABusyIssueKeepToTheirConnections(t *testing.T) {
	t.Parallel()
	const rows, runsPerPerson = goingCallSlots + 4, 3
	database := storetest.Reopened(t, storetest.Open(t), func(config *pgxpool.Config) { config.MaxConns = 3 * goingCallSlots })
	w := newHeaderCommandWitnessWithOptions(t, testServerOptions{store: database})
	registry := metrics.New()
	w.db.Pool.RegisterTurnMetrics(registry)
	first := seedCommandDocument(t, w)
	var client agentwire.Client
	var plans []func() string
	var artifacts []string
	var calls []agentwire.CallRequest
	for index := range rows {
		author := w
		author.alice = w.person(fmt.Sprintf("author-%d@d.example", index/runsPerPerson))
		document := first
		if index > 0 {
			document = first.beside(t, fmt.Sprintf("harbour-%d.md", index))
		}
		path, agent, row := author.approvedSuggestions(t, document)
		client, calls, artifacts = agent, append(calls, row...), append(artifacts, document.artifact)
		plans = append(plans, func() string { return author.readPlan(t, path).Rows[0].State })
	}
	limits := w.db.Pool.TurnLimits()
	limits.Wait = 3 * time.Second
	w.db.Pool.SetTurnLimitsForTest(limits)

	awaitSettled(t, w.db, artifacts...)
	hold := holdIssueElsewhere(t, storetest.SecondProcess(t, w.db), first.issue)
	ended := make(chan rowEnding, rows)
	for _, call := range calls {
		go func() {
			answer, err := client.Call(t.Context(), call)
			ended <- rowEnding{answer, err}
		}()
	}
	type waitingRows struct {
		InMemory    int
		Connections int32
	}
	testwait.Until(t, "each row that runs to wait with the one connection that guards its run, and one of them in Postgres with a second", func() (waitingRows, bool) {
		now := waitingRows{w.db.Pool.WritersInMemoryForTest(), w.db.Pool.Stat().AcquiredConns()}
		return now, now == waitingRows{goingCallSlots - 1, goingCallSlots + 1}
	})
	limits.Wait = 50 * time.Millisecond
	w.db.Pool.SetTurnLimitsForTest(limits)
	testwait.Until(t, "the busy issue to refuse each row that runs", func() (int, bool) {
		refused := refusedTurns(t, registry, "expired")
		return refused, refused >= goingCallSlots
	})
	testwait.Until(t, "no row to hold a connection between two tries", func() (int32, bool) {
		acquired := w.db.Pool.Stat().AcquiredConns()
		return acquired, acquired == 0
	})
	hold.Release()
	for range rows {
		testwait.Receive(t, "an approved row to end", ended).requireCarriedOut(t)
	}
	for index, plan := range plans {
		if state := plan(); state != "done" {
			t.Errorf("row %d stands as %q, want done", index, state)
		}
	}
	first.requireSuggestions(t, rows, rows)
}

// While a busy issue refuses a row, a call for the next row of its run waits until the row has
// ended, also between two tries, and is then carried out.
func TestTheNextRowWaitsForARowThatABusyIssueRefuses(t *testing.T) {
	t.Parallel()
	w := newHeaderCommandWitness(t)
	registry := metrics.New()
	w.db.Pool.RegisterTurnMetrics(registry)
	first := seedCommandDocument(t, w)
	documents := []commandDocumentFixture{first, first.onAnotherIssue(t)}
	path, client, calls := w.approvedSuggestions(t, documents...)
	limits := w.db.Pool.TurnLimits()
	limits.Wait = 200 * time.Millisecond
	w.db.Pool.SetTurnLimitsForTest(limits)
	hold := holdIssueElsewhere(t, storetest.SecondProcess(t, w.db), documents[0].issue)
	ended := []chan rowEnding{make(chan rowEnding, 1), make(chan rowEnding, 1)}
	refusedAgain := func(more int) {
		t.Helper()
		before := refusedTurns(t, registry, "expired")
		testwait.Until(t, "the busy issue to refuse the first row", func() (int, bool) {
			for index, row := range ended {
				select {
				case early := <-row:
					t.Fatalf("row %d ended while the first row's issue was busy: HTTP %d %s, %v", index, early.answer.Status, early.answer.Body, early.err)
				default:
				}
			}
			refused := refusedTurns(t, registry, "expired") - before
			return refused, refused >= more
		})
	}
	for index, call := range calls {
		go func() {
			answer, err := client.Call(t.Context(), call)
			ended[index] <- rowEnding{answer, err}
		}()
		refusedAgain(index + 1)
	}
	hold.Release()
	for _, row := range ended {
		testwait.Receive(t, "a row to end", row).requireCarriedOut(t)
	}
	for index, row := range w.readPlan(t, path).Rows {
		if row.State != "done" {
			t.Errorf("row %d stands as %q, want done", index, row.State)
		}
		documents[index].requireSuggestions(t, 1, 1)
	}
}

// The undo of a row is refused by a busy issue as the row is, and is sent again the same way for as
// long as its caller waits.
func TestABusyIssueNeverEndsTheUndoOfARow(t *testing.T) {
	t.Parallel()
	pauses := clocktest.New(time.Now())
	f := seedCommandDocument(t, newHeaderCommandWitnessWithOptions(t, testServerOptions{clock: pauses}))
	registry := metrics.New()
	f.db.Pool.RegisterTurnMetrics(registry)
	plan := f.approveDocument(t, commandDocumentWords, f.suggestChange(t), 0)
	f.server.goingTurnLimit = 200 * time.Millisecond
	awaitSettled(t, f.db, f.artifact)
	hold := holdIssueElsewhere(t, storetest.SecondProcess(t, f.db), f.issue)
	undone := make(chan *httptest.ResponseRecorder, 1)
	go func() { undone <- reverseCommand(f.alice, commandBarRuns+"/"+plan.Run) }()
	still := func() {
		select {
		case early := <-undone:
			t.Fatalf("the undo ended while its issue was busy: HTTP %d %s", early.Code, early.Body)
		default:
		}
	}
	for try := 1; try <= 3; try++ {
		testwait.Until(t, fmt.Sprintf("the busy issue to refuse try %d of the undo", try), func() (int, bool) {
			still()
			refused := refusedTurns(t, registry, "expired")
			return refused, refused >= try
		})
		now := pauses.Now()
		testwait.Until(t, "the undo to pause before its next try", func() ([]time.Time, bool) {
			still()
			armed := pauses.Armed()
			return armed, slices.ContainsFunc(armed, func(at time.Time) bool { return at.After(now) && !at.After(now.Add(3*time.Second)) })
		})
		testwait.Until(t, "the undo to hold no connection between two tries", func() (int32, bool) {
			acquired := f.db.Pool.Stat().AcquiredConns()
			return acquired, acquired == 0
		})
		if try == 3 {
			hold.Release()
		}
		pauses.Advance(goingCallTime)
	}
	requireCommandStatus(t, "undo the run once its issue is free", testwait.Receive(t, "the undo to end", undone), http.StatusOK)
	f.requireSuggestions(t, 1, 0)
}
