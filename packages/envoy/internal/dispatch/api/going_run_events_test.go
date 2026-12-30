package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

type streamedRun struct {
	Name   string
	Plan   int
	Row    int
	State  string
	Reason string
}

func (w commandWitness) rowsAndEnd(t *testing.T, path string) []streamedRun {
	t.Helper()
	res := dispatchRequest(t, w.alice, http.MethodGet, path+"/events", nil, "")
	requireCommandStatus(t, "read the run's events", res, http.StatusOK)
	var told []streamedRun
	for frame := range strings.SplitSeq(res.Body.String(), "\n\n") {
		var name, data string
		for line := range strings.SplitSeq(frame, "\n") {
			if value, ok := strings.CutPrefix(line, "event: "); ok {
				name = value
			} else if value, ok := strings.CutPrefix(line, "data: "); ok {
				data = value
			}
		}
		if name != "row" && name != "end" {
			continue
		}
		event := streamedRun{Name: name}
		if err := json.Unmarshal([]byte(data), &event); err != nil {
			t.Fatalf("the %s event holds %q: %v", name, data, err)
		}
		event.Name = name
		if name == "end" {
			event.Reason = ""
		}
		told = append(told, event)
	}
	return told
}

func TestCommandBarTellsTheRunsReaderWhatBecameOfEachApprovedChange(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	made, closed, hidden, after := createTestIssue(t, w.alice, commandWitnessProject, "Ferry work"),
		w.fileIssue(t, "Harbour work"), w.fileIssue(t, "Pier work"), w.fileIssue(t, "Hull work")
	needing := goingClose(t, after)
	needing.Needs = []int{1}
	path, _ := w.propose(t, "close all four", goingClose(t, made), goingClose(t, closed), goingClose(t, hidden), needing)
	requireCommandStatus(t, "approve the four closes", w.review(t, path, w.readPlan(t, path),
		commandTick{Row: 0, Tick: true}, commandTick{Row: 1, Tick: true}, commandTick{Row: 2, Tick: true}, commandTick{Row: 3, Tick: true}), http.StatusOK)
	w.answerWritesTo(closed, apicode.IssueClosed.Status(), errorBody{Code: apicode.IssueClosed.Name(), Error: "the issue is closed"})
	w.answerWritesTo(hidden, apicode.IssueClosed.Status(), errorBody{Code: apicode.IssueClosed.Name(), Error: commandWitnessProject + "-9999 holds it"})
	w.plannerCarriesOut(t, lastTryAtOnce)
	run := w.reaches(t, path, "done")

	want := []streamedRun{
		{Name: "row", Plan: 1, Row: 0, State: "done"},
		{Name: "row", Plan: 1, Row: 1, State: "failed"},
		{Name: "row", Plan: 1, Row: 2, State: "failed"},
		{Name: "row", Plan: 1, Row: 3, State: "skipped"},
		{Name: "end", State: "done"},
	}
	if told := w.rowsAndEnd(t, path); !slices.Equal(told, want) {
		t.Fatalf("the run's events are\n%+v\nwant\n%+v", told, want)
	}
	reasons := []string{"", "the issue is closed", goingRowRefusedWords, "Change 2 was not made, and this one needs it."}
	for _, row := range run.Plan.Rows {
		if told := want[row.Number]; told.State != row.State || reasons[row.Number] != row.Reason {
			t.Fatalf("change %d reads %s %q, want %s %q", row.Number+1, row.State, row.Reason, told.State, reasons[row.Number])
		}
	}
}

func (w commandWitness) vaultIssue(t *testing.T) string {
	t.Helper()
	private := createTestIssue(t, w.bob, "VAULT", "Vault work")
	seedExec(t, w.db, "make VAULT private", `update projects set owner = $1, visibility = 'private' where key = 'VAULT'`, commandWitnessBob)
	seedMember(t, w.db, w.server.deps, commandWitnessAlice, "full", "VAULT")
	return private
}

func (w commandWitness) leaveVault(t *testing.T, private string) {
	t.Helper()
	tag, err := w.db.Pool.Exec(t.Context(), `delete from project_access where project_key = 'VAULT' and principal_kind = 'person' and principal = $1`, commandWitnessAlice)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("take VAULT from alice: %s %v", tag, err)
	}
	requireCommandStatus(t, "alice no longer reads "+private, dispatchRequest(t, w.alice, http.MethodGet, "/api/v2/issues/"+private, nil, ""), http.StatusNotFound)
}

func (w commandWitness) ferryToken(t *testing.T) string {
	t.Helper()
	minted := dispatchRequest(t, w.alice, http.MethodPost, "/api/v1/me/agent-tokens", map[string]any{"name": "ferry only", "projects": []string{commandWitnessProject}}, "")
	requireCommandStatus(t, "mint a token for one project", minted, http.StatusCreated)
	return decodeBody[agentTokenResponse](t, minted).Token
}

func TestARowEventNamesNoIssueThatAReaderOfTheRunMayNotSee(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	child, grandchild, private := createTestIssue(t, w.alice, commandWitnessProject, "Ferry work"), w.fileIssue(t, "Pier work"), w.vaultIssue(t)
	seedExec(t, w.db, "put the vault issue under the ferry issue", `update issues set parent_key = $1 where key = $2`, child, private)
	seedExec(t, w.db, "put the pier issue under the vault issue", `update issues set parent_key = $1 where key = $2`, private, grandchild)
	path, _ := w.propose(t, "move it", agentwire.PlanChange{Tool: "dispatch_issue_update", Arguments: commandJSON(t, map[string]string{"issue": child, "parent": grandchild})})
	requireCommandStatus(t, "approve the move", w.review(t, path, w.readPlan(t, path), commandTick{Row: 0, Tick: true}), http.StatusOK)
	w.plannerCarriesOut(t, lastTryAtOnce)
	w.reaches(t, path, "done")
	if row := w.readPlan(t, path).Rows[0]; row.State != "failed" || !strings.Contains(row.Reason, private) {
		t.Fatalf("control: the plan read gives %s %q, want the refusal that names %s", row.State, row.Reason, private)
	}
	token := w.ferryToken(t)
	requireCommandStatus(t, "control: the token cannot read "+private, agentRequest(t, w.handler, http.MethodGet, "/api/v2/issues/"+private, nil, token), http.StatusNotFound)
	if events := agentRequest(t, w.handler, http.MethodGet, path+"/events", nil, token); events.Code != http.StatusOK || strings.Contains(events.Body.String(), private) {
		t.Errorf("a token for %s alone reads the events with %d, and they name %s:\n%s", commandWitnessProject, events.Code, private, events.Body)
	}
	w.leaveVault(t, private)
	if events := dispatchRequest(t, w.alice, http.MethodGet, path+"/events", nil, ""); strings.Contains(events.Body.String(), private) {
		t.Errorf("after alice lost VAULT the events still name %s:\n%s", private, events.Body)
	}
}

func TestTheReplyInTheReadOfARunNamesNoKeyThatItsReaderMayNotSee(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, hidden string
		madeFrom     map[string]string
	}{
		{name: "a run that does not say what it read"},
		{name: "a run that says what it read", hidden: goingWordsHidden, madeFrom: map[string]string{
			"an issue": `{"made_from":{"project":["VAULT"]}}`, "a project": `{"made_from":{"project":["FERRY","VAULT"]}}`,
			"the issue it was asked of": `{"made_from":{}}`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newCommandWitness(t)
			createTestIssue(t, w.alice, commandWitnessProject, "Ferry work")
			private := w.vaultIssue(t)
			token := w.ferryToken(t)
			replies := map[string]string{
				"an issue":                  "I found nothing to change on " + private + ". What should be different?",
				"a project":                 "I found no issue in VAULT that fits. Which issues do you mean?",
				"the issue it was asked of": "I cannot find " + private + ". Which issue do you mean?",
			}
			words := map[string]string{"an issue": "change this", "a project": "close the login bugs", "the issue it was asked of": "close " + strings.ToLower(private)}
			paths := map[string]string{}
			for name, reply := range replies {
				paths[name] = w.ask(t, goingRunInput{Words: words[name], Line: "do"})
				data, err := json.Marshal(map[string]string{"text": reply})
				if err != nil {
					t.Fatal(err)
				}
				seedExec(t, w.db, "give the run its reply", `insert into going_run_events (run_id, sequence, name, data, created_at)
					select $1::uuid, coalesce(max(sequence), 0) + 1, 'reply', $2::jsonb, now() from going_run_events where run_id = $1::uuid`,
					strings.TrimPrefix(paths[name], commandBarRuns+"/"), string(data))
				if tc.madeFrom != nil {
					seedExec(t, w.db, "save what the reply was made from", `insert into going_run_steps (run_id, step, kind, body, note)
						values ($1::uuid, 1, 'model', $2::jsonb, 'Replied')`, strings.TrimPrefix(paths[name], commandBarRuns+"/"), tc.madeFrom[name])
				}
			}
			read := func(name string, res *httptest.ResponseRecorder) string {
				t.Helper()
				requireCommandStatus(t, "read the run "+name, res, http.StatusOK)
				return decodeBody[struct {
					Reply string `json:"reply"`
				}](t, res).Reply
			}
			for name, reply := range replies {
				if got := read(name, dispatchRequest(t, w.alice, http.MethodGet, paths[name], nil, "")); got != reply {
					t.Errorf("control, %s: alice reads the reply %q, want %q", name, got, reply)
				}
				want := tc.hidden
				if name == "the issue it was asked of" {
					want = reply
				}
				if got := read(name, agentRequest(t, w.handler, http.MethodGet, paths[name], nil, token)); got != want {
					t.Errorf("%s: a token for %s alone reads the reply %q, want %q", name, commandWitnessProject, got, want)
				}
			}
			w.leaveVault(t, private)
			for name, reply := range replies {
				want := tc.hidden
				if name == "the issue it was asked of" {
					want = reply
				}
				if got := read(name, dispatchRequest(t, w.alice, http.MethodGet, paths[name], nil, "")); got != want {
					t.Errorf("%s: after alice lost VAULT she reads the reply %q, want %q", name, got, want)
				}
			}
		})
	}
}

func TestAnUndoTellsTheRunsReaderWhichChangesWentBackAndWhichStayed(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	back, kept := createTestIssue(t, w.alice, commandWitnessProject, "Ferry work"), w.fileIssue(t, "Harbour work")
	path, _ := w.propose(t, "close both", goingClose(t, back), goingClose(t, kept))
	requireCommandStatus(t, "approve both closes", w.review(t, path, w.readPlan(t, path),
		commandTick{Row: 0, Tick: true}, commandTick{Row: 1, Tick: true}), http.StatusOK)
	w.plannerCarriesOut(t, lastTryAtOnce)
	w.requireRowsDone(t, w.reaches(t, path, "done"), 2)
	requireCommandStatus(t, "Bob opens one again", dispatchRequest(t, w.bob, http.MethodPatch, "/api/v2/issues/"+kept,
		map[string]string{"status": "in_progress"}, ""), http.StatusOK)
	requireCommandStatus(t, "undo", reverseCommand(w.alice, path), http.StatusOK)

	want := []streamedRun{
		{Name: "row", Plan: 1, Row: 0, State: "done"},
		{Name: "row", Plan: 1, Row: 1, State: "done"},
		{Name: "end", State: "done"},
		{Name: "row", Plan: 1, Row: 1, State: "kept", Reason: "kept; the field is no longer the run's change"},
		{Name: "row", Plan: 1, Row: 0, State: "reversed"},
	}
	if told := w.rowsAndEnd(t, path); !slices.Equal(told, want) {
		t.Fatalf("the run's events are\n%+v\nwant\n%+v", told, want)
	}
}

func TestAWorkerCannotTellTheRunsReaderWhatBecameOfAChange(t *testing.T) {
	t.Parallel()
	mux, db, _, served := newRegisteredTestServer(t, testServerOptions{})
	id := e4StartRun(t, mux, db, "alice")
	client, req := e4Lease(t, served, id)
	ctx := testwait.Context(t)
	forged := []agentwire.Frame{
		{Name: "call", Data: json.RawMessage(`{"step":1}`)},
		{Name: "row", Data: json.RawMessage(`{"plan":1,"row":0,"state":"done"}`)},
	}
	stored := func() int {
		t.Helper()
		var count int
		if err := db.Pool.QueryRow(ctx, `select count(*) from going_run_events where run_id = $1::uuid`, id).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	var refusal *agentwire.Error
	if _, err := client.Frames(ctx, agentwire.FramesRequest{Run: id, LeaseToken: req.LeaseToken, Frames: forged}); !errors.As(err, &refusal) {
		t.Errorf("a worker's batch with a row event was taken: %v", err)
	}
	if _, err := client.Step(ctx, agentwire.StepRequest{Run: id, LeaseToken: req.LeaseToken, Step: 1,
		Kind: "model", Body: json.RawMessage(`{}`), Frames: forged}); !errors.As(err, &refusal) {
		t.Errorf("a worker's step with a row event was taken: %v", err)
	}
	if count := stored(); count != 0 {
		t.Fatalf("the run holds %d events after the worker's row events, want none", count)
	}
}

func TestTheReadOfARunHoldsTheRepliesDispatchGaveInIt(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	issue := createTestIssue(t, w.alice, commandWitnessProject, "Original ferry work")
	startChangePlanner(t, w.server, &scriptedDecisions{yes: []string{"op:status", "key:" + commandWitnessProject + "-999"},
		picks: map[string]string{"status:" + issue: "done"}}, "")
	path := w.ask(t, goingRunInput{Words: "close " + commandWitnessProject + "-999", Line: "do"})
	w.reaches(t, path, "done")
	read := func() string {
		t.Helper()
		res := dispatchRequest(t, w.alice, http.MethodGet, path, nil, "")
		requireCommandStatus(t, "read the run", res, http.StatusOK)
		return decodeBody[struct {
			Reply string `json:"reply"`
		}](t, res).Reply
	}
	question := "I cannot find " + commandWitnessProject + "-999. Which issue do you mean?"
	if got := read(); got != question {
		t.Fatalf("the read holds the reply %q, want the question %q", got, question)
	}
	for _, data := range []string{`{"text":"Later words."}`, `{"text":""}`, `{"label":"Looked it up"}`} {
		name := "reply"
		if strings.Contains(data, "label") {
			name = "call"
		}
		seedExec(t, w.db, "give the run more events", `insert into going_run_events (run_id, sequence, name, data, created_at)
			select $1::uuid, max(sequence) + 1, $2, $3::jsonb, now() from going_run_events where run_id = $1::uuid`,
			strings.TrimPrefix(path, commandBarRuns+"/"), name, data)
	}
	if got, want := read(), question+"\n\nLater words."; got != want {
		t.Fatalf("the read holds the reply %q, want both replies %q", got, want)
	}
}

func TestAPersonStopsARunWhileItMakesTheApprovedChanges(t *testing.T) {
	t.Parallel()
	ctx, w := t.Context(), newCommandWitness(t)
	made, held, left := createTestIssue(t, w.alice, commandWitnessProject, "Ferry work"), w.fileIssue(t, "Harbour work"), w.fileIssue(t, "Pier work")
	path, _ := w.propose(t, "close all three", goingClose(t, made), goingClose(t, held), goingClose(t, left))
	requireCommandStatus(t, "approve the three closes", w.review(t, path, w.readPlan(t, path),
		commandTick{Row: 0, Tick: true}, commandTick{Row: 1, Tick: true}, commandTick{Row: 2, Tick: true}), http.StatusOK)
	before := w.issues(t)

	gate, err := w.db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer gate.Rollback(ctx)
	if err := store.LockOwner(ctx, gate, store.IssueOwner(held)); err != nil {
		t.Fatal(err)
	}
	done := w.plannerCarriesOutAside(t, time.Hour)
	waitForDatabaseLocks(t, gate, 1)
	requireCommandStatus(t, "stop the run while the second change is being made",
		dispatchRequest(t, w.alice, http.MethodPut, path+"/state", map[string]string{"state": "stopped"}, ""), http.StatusOK)
	if err := gate.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the planner to leave the stopped run", done)

	read := dispatchRequest(t, w.alice, http.MethodGet, path, nil, "")
	requireCommandStatus(t, "read the stopped run", read, http.StatusOK)
	run := decodeBody[goingRunWithPlan](t, read)
	if run.Plan == nil {
		t.Fatalf("the stopped run holds no plan: %s", read.Body)
	}
	var states []string
	for _, row := range run.Plan.Rows {
		states = append(states, row.State)
	}
	if run.State != "stopped" || !slices.Equal(states, []string{"done", "approved", "approved"}) ||
		run.StopReason == nil || *run.StopReason != goingStoppedByPerson {
		t.Fatalf("the run is %s with changes %v and reason %v, want it stopped with the first change done, the rest approved, and %q",
			run.State, states, run.StopReason, goingStoppedByPerson)
	}
	others := func(issues []commandIssue) []commandIssue {
		return slices.DeleteFunc(slices.Clone(issues), func(i commandIssue) bool { return i.key == made })
	}
	if now := w.issues(t); !slices.Equal(others(now), others(before)) {
		t.Fatalf("the stopped run changed an issue after the first:\nbefore %+v\nafter  %+v", before, now)
	}
	var closes, landings int
	if err := w.db.Pool.QueryRow(ctx, `select
		(select count(*) from events where type = 'issue.closed' and actor->'act'->>'run' = $1),
		(select count(*) from going_plan_landings where run_id = $1::uuid)`,
		strings.TrimPrefix(path, commandBarRuns+"/")).Scan(&closes, &landings); err != nil {
		t.Fatal(err)
	}
	if closes != 1 || landings != 1 {
		t.Fatalf("the stopped run closed %d issues and kept %d changes, want the first one only", closes, landings)
	}
	want := []streamedRun{{Name: "row", Plan: 1, Row: 0, State: "done"}, {Name: "end", State: "stopped"}}
	if told := w.rowsAndEnd(t, path); !slices.Equal(told, want) {
		t.Fatalf("the stopped run's events are %+v, want %+v", told, want)
	}
}
