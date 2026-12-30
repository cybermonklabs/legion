package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

const (
	newIssueWords  = "the sextant rota is nowhere written down"
	newIssueTitle  = "Write down the sextant rota"
	newIssueSpec   = "The rota for the sextant is nowhere written down."
	newIssueWriter = `{"title":"` + newIssueTitle + `","spec":"` + newIssueSpec + `"}`
)

func fileIssueInput(words string, chip *goingContextInput) goingRunInput {
	return goingRunInput{Words: words, Line: "file", Kind: "new_issue", Context: chip}
}

func (w commandWitness) filed(t *testing.T, title string) commandIssue {
	t.Helper()
	for _, issue := range w.issues(t) {
		if issue.title == title {
			return issue
		}
	}
	t.Fatalf("no issue titled %q was filed: %+v", title, w.issues(t))
	return commandIssue{}
}

func (w commandWitness) endFrame(t *testing.T, path string) string {
	t.Helper()
	var frame string
	if err := w.db.Pool.QueryRow(t.Context(), `select coalesce(data::text, '')
		from going_run_events where run_id = $1::uuid and name = 'end' order by sequence desc limit 1`,
		strings.TrimPrefix(path, commandBarRuns+"/")).Scan(&frame); err != nil {
		t.Fatal(err)
	}
	var tight bytes.Buffer
	if err := json.Compact(&tight, []byte(frame)); err != nil {
		t.Fatalf("the end of the run is no JSON: %s", frame)
	}
	return tight.String()
}

func (w commandWitness) notes(t *testing.T, path string) string {
	t.Helper()
	var notes string
	if err := w.db.Pool.QueryRow(t.Context(), `select coalesce(string_agg(data->>'label', ' | ' order by sequence), '')
		from going_run_events where run_id = $1::uuid and name = 'call'`,
		strings.TrimPrefix(path, commandBarRuns+"/")).Scan(&notes); err != nil {
		t.Fatal(err)
	}
	return notes
}

func (w commandWitness) specOf(t *testing.T, key string) string {
	t.Helper()
	read := dispatchRequest(t, w.alice, http.MethodGet, "/api/v1/issues/"+key+"/artifacts/spec/text", nil, "")
	if read.Code == http.StatusNotFound {
		return ""
	}
	if read.Code != http.StatusOK {
		t.Fatalf("read the spec of %s: status=%d body=%s", key, read.Code, read.Body.String())
	}
	return decodeBody[struct {
		Markdown string `json:"markdown"`
	}](t, read).Markdown
}

func (w commandWitness) labelsOf(t *testing.T, key string) []string {
	t.Helper()
	var labels []string
	if err := w.db.Pool.QueryRow(t.Context(), `select coalesce(labels, '{}') from issues where key = $1`, key).Scan(&labels); err != nil {
		t.Fatal(err)
	}
	return labels
}

func (w commandWitness) routeOf(t *testing.T, key string) string {
	t.Helper()
	var route string
	if err := w.db.Pool.QueryRow(t.Context(), `select coalesce(route, '') from issues where key = $1`, key).Scan(&route); err != nil {
		t.Fatal(err)
	}
	return route
}

func TestTheBarFilesANewIssueAtOnceAndOffersUndo(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	page := createTestIssue(t, w.alice, commandWitnessProject, "The ferry's watch")
	w.server.newIssueOverride.Store(&newIssueSettings{Label: "from-the-bar"})
	startChangePlanner(t, w.server, &scriptedDecisions{picks: map[string]string{"parent:$0": page}}, newIssueWriter)

	path := w.ask(t, fileIssueInput(newIssueWords, &goingContextInput{Issue: page, Project: commandWitnessProject}))
	run := w.reaches(t, path, "done")
	made := w.filed(t, newIssueTitle)
	if run.Plan == nil || run.Plan.State != "done" || len(run.Plan.Rows) != 1 || run.Plan.Rows[0].State != "done" {
		t.Fatalf("the run's plan is not one carried-out row: %+v", run.Plan)
	}
	if made.parent != page {
		t.Fatalf("the filed issue's parent is %q, want the page's issue %s", made.parent, page)
	}
	spec := w.specOf(t, made.key)
	if !strings.Contains(spec, newIssueSpec) {
		t.Fatalf("the spec of %s is %q, want the written spec", made.key, spec)
	}
	if labels := w.labelsOf(t, made.key); len(labels) != 1 || labels[0] != "from-the-bar" {
		t.Fatalf("the filed issue carries %v, want the deployment's label", labels)
	}
	frame := w.endFrame(t, path)
	if !strings.Contains(frame, `"issue":"`+made.key+`"`) || !strings.Contains(frame, `"undo"`) {
		t.Fatalf("the end of the run is %s, want the issue it filed and the undo offer", frame)
	}
	if !run.Undoable {
		t.Fatalf("the run that filed %s is not undoable", made.key)
	}
	requireCommandStatus(t, "undo", reverseCommand(w.alice, path), http.StatusOK)
	if undone := w.filed(t, newIssueTitle); undone.status != "done" {
		t.Fatalf("Undo left the filed issue %s open: %+v", made.key, undone)
	}
}

func TestAFiledIssueIsTopLevelWhenTheWordsSaySo(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	page := createTestIssue(t, w.alice, commandWitnessProject, "The ferry's watch")
	startChangePlanner(t, w.server, &scriptedDecisions{picks: map[string]string{"parent:$0": "none"}}, newIssueWriter)

	path := w.ask(t, fileIssueInput(newIssueWords+", as its own issue",
		&goingContextInput{Issue: page, Project: commandWitnessProject}))
	w.reaches(t, path, "done")
	if made := w.filed(t, newIssueTitle); made.parent != "" {
		t.Fatalf("the filed issue hangs under %q, want no parent", made.parent)
	}
}

func TestFilingAsksWhichProjectWhenNothingNamesOne(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	createTestIssue(t, w.alice, commandWitnessProject, "The ferry's watch")
	before := w.issues(t)
	startChangePlanner(t, w.server, &scriptedDecisions{}, newIssueWriter)

	path := w.ask(t, fileIssueInput(newIssueWords, nil))
	run := w.reaches(t, path, "done")
	if got, want := w.replies(t, path), "Which project should hold the new issue?"; got != want {
		t.Fatalf("reply = %q, want %q", got, want)
	}
	if run.Plan != nil {
		t.Fatalf("a filing with no project made a plan: %+v", run.Plan)
	}
	w.unchanged(t, before)
}

func TestTheSpecOfAFiledIssueIsLeftOutWhenItRunsLong(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	createTestIssue(t, w.alice, commandWitnessProject, "The ferry's watch")
	long := strings.Repeat("a rota line. ", 120)
	startChangePlanner(t, w.server, &scriptedDecisions{}, `{"title":"`+newIssueTitle+`","spec":"`+long+`"}`)

	path := w.ask(t, fileIssueInput(newIssueWords, &goingContextInput{Project: commandWitnessProject}))
	w.reaches(t, path, "done")
	made := w.filed(t, newIssueTitle)
	spec := w.specOf(t, made.key)
	if strings.Contains(spec, "a rota line") {
		t.Fatalf("the long spec was filed on %s: %q", made.key, spec)
	}
	if notes := w.notes(t, path); !strings.Contains(notes, "Left out: the spec") {
		t.Fatalf("the run's notes are %q, want the spec said to be left out", notes)
	}
}

func TestARefusedCreateFilesNothingAndTheRunSaysWhy(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	createTestIssue(t, w.alice, commandWitnessProject, newIssueTitle)
	before := w.issues(t)
	startChangePlanner(t, w.server, &scriptedDecisions{}, newIssueWriter)

	path := w.ask(t, fileIssueInput(newIssueWords, &goingContextInput{Project: commandWitnessProject}))
	run := w.reaches(t, path, "failed")
	if run.StopReason == nil || !strings.HasPrefix(*run.StopReason, goingNewIssueNotFiled+": the issue was not filed: ") {
		t.Fatalf("the run's reason is %v, want the refusal of its create", run.StopReason)
	}
	w.unchanged(t, before)
}

func TestAFiledIssueTakesTheDeploymentsRoute(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	createTestIssue(t, w.alice, commandWitnessProject, "The ferry's watch")
	session := "ses-0000000000000000000000000001"
	w.server.newIssueOverride.Store(&newIssueSettings{Session: session})
	startChangePlanner(t, w.server, &scriptedDecisions{}, newIssueWriter)

	path := w.ask(t, fileIssueInput(newIssueWords, &goingContextInput{Project: commandWitnessProject}))
	w.reaches(t, path, "done")
	made := w.filed(t, newIssueTitle)
	if got, want := w.routeOf(t, made.key), "session:"+session; got != want {
		t.Fatalf("the filed issue's route is %q, want %q", got, want)
	}
	if notes := w.notes(t, path); !strings.Contains(notes, "Routed "+made.key) {
		t.Fatalf("the run's notes are %q, want the route it set", notes)
	}
}

func TestARefusedRouteLeavesTheIssueFiledWithANote(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	createTestIssue(t, w.alice, commandWitnessProject, "The ferry's watch")
	w.server.newIssueOverride.Store(&newIssueSettings{Session: "the watch office"})
	startChangePlanner(t, w.server, &scriptedDecisions{}, newIssueWriter)

	path := w.ask(t, fileIssueInput(newIssueWords, &goingContextInput{Project: commandWitnessProject}))
	w.reaches(t, path, "done")
	made := w.filed(t, newIssueTitle)
	if route := w.routeOf(t, made.key); route != "" {
		t.Fatalf("the filed issue's route is %q, want none after Dispatch refused it", route)
	}
	if notes := w.notes(t, path); !strings.Contains(notes, "Left out: the route of "+made.key) {
		t.Fatalf("the run's notes are %q, want the route said to be left out", notes)
	}
}

func TestTwoEntersFileOneIssue(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	createTestIssue(t, w.alice, commandWitnessProject, "The ferry's watch")
	startChangePlanner(t, w.server, &scriptedDecisions{}, newIssueWriter)
	input := fileIssueInput(newIssueWords, &goingContextInput{Project: commandWitnessProject})

	first := dispatchRequest(t, w.alice, http.MethodPost, commandBarRuns, input, "")
	requireCommandStatus(t, "the first Enter", first, http.StatusCreated)
	again := dispatchRequest(t, w.alice, http.MethodPost, commandBarRuns, input, "")
	requireCommandStatus(t, "the second Enter", again, http.StatusOK)
	one, two := decodeBody[struct{ ID string }](t, first).ID, decodeBody[struct{ ID string }](t, again).ID
	if one != two {
		t.Fatalf("two Enters started the runs %s and %s, want one run", one, two)
	}
	w.reaches(t, commandBarRuns+"/"+one, "done")
	filed := 0
	for _, issue := range w.issues(t) {
		if issue.title == newIssueTitle {
			filed++
		}
	}
	if filed != 1 {
		t.Fatalf("two Enters filed %d issues, want 1", filed)
	}
}

func TestAFiledRunWhoseAnswerWasLostFilesNoSecondIssue(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	createTestIssue(t, w.alice, commandWitnessProject, "The ferry's watch")
	startChangePlanner(t, w.server, &scriptedDecisions{}, newIssueWriter)

	path := w.ask(t, fileIssueInput(newIssueWords, &goingContextInput{Project: commandWitnessProject}))
	w.reaches(t, path, "done")
	made := w.filed(t, newIssueTitle)
	id := strings.TrimPrefix(path, commandBarRuns+"/")
	if _, err := w.db.Pool.Exec(t.Context(), `update going_runs set state = 'queued', finished_at = null,
		lease_owner = null, lease_token = null, lease_ends_at = null where id = $1::uuid`, id); err != nil {
		t.Fatal(err)
	}
	if _, err := w.db.Pool.Exec(t.Context(), `select pg_notify('going_runs', $1)`, id); err != nil {
		t.Fatal(err)
	}
	w.reaches(t, path, "done")
	filed := 0
	for _, issue := range w.issues(t) {
		if issue.title == newIssueTitle {
			filed++
		}
	}
	if filed != 1 {
		t.Fatalf("the run filed %d issues after its answer was lost, want 1", filed)
	}
	if frame := w.endFrame(t, path); !strings.Contains(frame, `"issue":"`+made.key+`"`) {
		t.Fatalf("the second end is %s, want the issue the first one filed", frame)
	}
}

func TestAFilingPlanIsApprovedAtStartWithNoReview(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	createTestIssue(t, w.alice, commandWitnessProject, "The ferry's watch")
	startChangePlanner(t, w.server, &scriptedDecisions{}, newIssueWriter)

	path := w.ask(t, fileIssueInput(newIssueWords, &goingContextInput{Project: commandWitnessProject}))
	w.reaches(t, path, "done")
	id := strings.TrimPrefix(path, commandBarRuns+"/")
	var kind string
	if err := w.db.Pool.QueryRow(t.Context(), `select coalesce(approver_kind, '') from going_plans
		where run_id = $1::uuid order by plan desc limit 1`, id).Scan(&kind); err != nil {
		t.Fatal(err)
	}
	if kind != "sign_in" {
		t.Fatalf("the filed plan's approver is %q, want the sign-in the run carries", kind)
	}
	var decisions string
	if err := w.db.Pool.QueryRow(t.Context(), `select coalesce(string_agg(body->>'decision', ','), '')
		from going_run_steps where run_id = $1::uuid and kind = 'person'`, id).Scan(&decisions); err != nil {
		t.Fatal(err)
	}
	if decisions != "approve" {
		t.Fatalf("the run holds the person steps %q, want one approval at its start", decisions)
	}
	plan := w.readPlan(t, path)
	if plan.State != "done" || len(plan.Rows) != 1 || plan.Rows[0].Tool != goingNewIssueTool {
		t.Fatalf("the stored plan is %+v, want one create carried out", plan)
	}
}
