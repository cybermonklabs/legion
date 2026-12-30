package api

import (
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (w commandWitness) sessionAsk(t *testing.T, issue, question string) model.Ask {
	t.Helper()
	created := sessionRequest(t, w.handler, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{
		"question": question,
		"options":  []map[string]string{{"label": "Ship"}, {"label": "Hold"}},
		"actor":    sessionActor(),
	})
	requireCommandStatus(t, "an agent session asks", created, http.StatusCreated)
	return decodeBody[model.Ask](t, created)
}

func (w commandWitness) readAsk(t *testing.T, id string) model.Ask {
	t.Helper()
	res := dispatchRequest(t, w.alice, http.MethodGet, "/api/v1/asks/"+id, nil, "")
	requireCommandStatus(t, "read the ask", res, http.StatusOK)
	return decodeBody[answerHistoryRead](t, res).Ask
}

func (w commandWitness) reviews(t *testing.T, document string) []model.ArtifactReview {
	t.Helper()
	res := dispatchRequest(t, w.alice, http.MethodGet, "/api/v2/artifacts/"+document+"/reviews", nil, "")
	requireCommandStatus(t, "read the document's reviews", res, http.StatusOK)
	return decodeBody[page[model.ArtifactReview]](t, res).Items
}

func (w commandWitness) blockers(t *testing.T, issue string) []string {
	t.Helper()
	rows, err := w.db.Pool.Query(t.Context(), `select target_key from issue_links
		where issue_key = $1 and kind = 'blocked_by' order by target_key`, issue)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var keys []string
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			t.Fatal(err)
		}
		keys = append(keys, key)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return keys
}

func (w commandWitness) runEvents(t *testing.T, run, kind string) []string {
	t.Helper()
	rows, err := w.db.Pool.Query(t.Context(), `select actor->>'id' from events
		where type = $1 and actor->'act'->>'run' = $2 order by seq`, kind, run)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var actors []string
	for rows.Next() {
		var actor string
		if err := rows.Scan(&actor); err != nil {
			t.Fatal(err)
		}
		actors = append(actors, actor)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return actors
}

func carryOutCommandRows(t *testing.T, client agentwire.Client, runID string, want []int) map[int]int {
	t.Helper()
	run, step := claimCommandRows(t, client, runID, want)
	answered := make(map[int]int)
	for _, row := range run.Rows {
		result, err := client.Call(t.Context(), agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken,
			Step: step, Call: 1, Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments})
		if err != nil {
			t.Fatalf("carry out row %d: %v", row.Row, err)
		}
		answered[row.Row] = result.Status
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
	return answered
}

func TestGoingCatalogueUsesNodeAndDomainOperations(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	issue := createTestIssue(t, w.alice, commandWitnessProject, "Ferry schedule")
	blocker := w.fileIssue(t, "Dock repairs")
	hull := w.fileIssue(t, "Hull work")
	paint := w.fileIssue(t, "Paint the hull")
	open := w.sessionAsk(t, issue, "Should we ship the timetable?")
	taken := w.sessionAsk(t, issue, "Should we ship the rota?")
	bobs := dispatchRequest(t, w.bob, http.MethodPost, "/api/v1/asks/"+taken.ID+"/answer", map[string]any{"selected": []string{"Ship"}}, "")
	requireCommandStatus(t, "bob answers the rota ask first", bobs, http.StatusOK)
	bobAnswer := decodeBody[model.Ask](t, bobs).Answer
	notes := uploadDocument(t, w.alice, "/api/v1/issues/"+issue, "notes.md", "# Notes\n\nThe ferry leaves at nine.\n").Artifact.ID
	moving := uploadDocument(t, w.alice, "/api/v1/issues/"+issue, "moving.md", "# Moving\n\nThe dock opens at eight.\n").Artifact.ID

	answer := func(selected string, replaces *time.Time) map[string]any {
		body := map[string]any{"state": "answered", "selected": []string{selected}, "expected_edited_at": nil}
		if replaces != nil {
			body["expected_answer_at"] = replaces.Format(time.RFC3339Nano)
		}
		return body
	}
	review := map[string]any{"state": "approved", "version": 1}
	create := commandCall(t, http.MethodPost, "/api/v2/issues", map[string]any{
		"project": commandWitnessProject, "parent": hull, "title": "Hull survey",
	})
	moveUnder := func(child string) agentwire.PlanChange {
		change := commandCall(t, http.MethodPatch, "/api/v2/issues/"+child, map[string]any{"parent": "$5"})
		change.Needs = []int{5}
		return change
	}
	path, client := w.propose(t, "Answer the asks, approve the documents, block the schedule and survey the hull",
		commandCall(t, http.MethodPut, "/api/v2/asks/"+open.ID+"/state", answer("Ship", nil)),
		commandCall(t, http.MethodPut, "/api/v2/asks/"+taken.ID+"/state", answer("Hold", &bobAnswer.At)),
		commandCall(t, http.MethodPost, "/api/v2/artifacts/"+notes+"/reviews", review),
		commandCall(t, http.MethodPost, "/api/v2/artifacts/"+moving+"/reviews", review),
		commandCall(t, http.MethodPatch, "/api/v2/issues/"+issue, map[string]any{"needs_add": []string{blocker}}),
		create, moveUnder(paint), moveUnder(hull))
	plan := w.readPlan(t, path)
	if len(plan.Rows) != 8 || plan.State != "waiting" {
		t.Fatalf("the plan holds %d rows in %s, want 8 waiting", len(plan.Rows), plan.State)
	}
	uploadDocument(t, w.alice, "/api/v1/issues/"+issue, "moving.md", "# Moving\n\nThe dock opens at seven.\n")

	ticks := make([]commandTick, len(plan.Rows))
	for row := range ticks {
		ticks[row] = commandTick{Row: row, Tick: true}
	}
	requireCommandStatus(t, "approve every row", w.review(t, path, plan, ticks...), http.StatusOK)
	answered := carryOutCommandRows(t, client, plan.Run, []int{0, 1, 2, 3, 4, 5, 6, 7})

	want := map[int]int{
		0: http.StatusOK, 1: http.StatusForbidden, 2: http.StatusCreated, 3: http.StatusConflict,
		4: http.StatusOK, 5: http.StatusCreated, 6: http.StatusOK,
	}
	for row, status := range want {
		if answered[row] != status {
			t.Errorf("row %d answered %d, want %d", row, answered[row], status)
		}
	}
	if answered[7] < http.StatusBadRequest {
		t.Errorf("row 7, the move of the hull under its own new child, answered %d, want a refusal", answered[7])
	}
	states := make([]string, len(plan.Rows))
	for at, row := range w.readPlan(t, path).Rows {
		states[at] = row.State
	}
	if wantStates := []string{"done", "failed", "done", "failed", "done", "done", "done", "failed"}; !slices.Equal(states, wantStates) {
		t.Errorf("the rows ended %v, want %v", states, wantStates)
	}

	if got := w.readAsk(t, open.ID); got.State != "answered" || got.Answer == nil ||
		model.CanonicalLogin(got.Answer.User) != commandWitnessAlice || !slices.Equal(got.Answer.Selected, []string{"Ship"}) {
		t.Errorf("the ask alice may answer reads %+v, want her Ship answer", got.Answer)
	}
	if got := w.readAsk(t, taken.ID); got.Answer == nil || model.CanonicalLogin(got.Answer.User) != commandWitnessBob ||
		!slices.Equal(got.Answer.Selected, []string{"Ship"}) {
		t.Errorf("the ask bob answered reads %+v, want bob's Ship answer kept", got.Answer)
	}
	if actors := w.runEvents(t, plan.Run, "ask.answered"); !slices.Equal(actors, []string{commandWitnessAlice}) {
		t.Errorf("the run stored ask.answered events by %v, want one by alice", actors)
	}
	if got := w.reviews(t, notes); len(got) != 1 || got[0].State != "approved" || got[0].Version != 1 ||
		model.CanonicalLogin(got[0].Actor.ID) != commandWitnessAlice {
		t.Errorf("the reviews of the unchanged document are %+v, want alice's approval of version 1", got)
	}
	if got := w.reviews(t, moving); len(got) != 0 {
		t.Errorf("the document that moved past the shown version holds reviews %+v, want none", got)
	}
	if got := w.blockers(t, issue); !slices.Equal(got, []string{blocker}) {
		t.Errorf("the schedule is blocked by %v, want %s", got, blocker)
	}

	issues := w.issues(t)
	find := func(key, title string) commandIssue {
		t.Helper()
		at := slices.IndexFunc(issues, func(issue commandIssue) bool { return key != "" && issue.key == key || issue.title == title })
		if at < 0 {
			t.Fatalf("no issue %s %q in %+v", key, title, issues)
		}
		return issues[at]
	}
	survey := find("", "Hull survey")
	if survey.parent != hull || find(paint, "").parent != survey.key || find(hull, "").parent != "" {
		t.Errorf("after the moves the survey is under %q, the paint issue under %q and the hull under %q; want %s, %s and none",
			survey.parent, find(paint, "").parent, find(hull, "").parent, hull, survey.key)
	}

	path, client = w.propose(t, "Unblock the schedule",
		commandCall(t, http.MethodPatch, "/api/v2/issues/"+issue, map[string]any{"needs_remove": []string{blocker}}))
	plan = w.readPlan(t, path)
	requireCommandStatus(t, "approve the removal", w.review(t, path, plan, commandTick{Row: 0, Tick: true}), http.StatusOK)
	if answered := carryOutCommandRows(t, client, plan.Run, []int{0}); answered[0] != http.StatusOK {
		t.Errorf("the removal of the blocker answered %d, want 200", answered[0])
	}
	if got := w.blockers(t, issue); len(got) != 0 {
		t.Errorf("after the removal the schedule is blocked by %v, want nothing", got)
	}
}
