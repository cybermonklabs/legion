package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"github.com/sjawhar/envoy/internal/testwait"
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
	earlier := createTestIssue(t, w.alice, commandWitnessProject, newIssueTitle)
	before := w.issues(t)
	startChangePlanner(t, w.server, &scriptedDecisions{}, newIssueWriter)

	path := w.ask(t, fileIssueInput(newIssueWords, &goingContextInput{Project: commandWitnessProject}))
	run := w.reaches(t, path, "failed")
	want := goingNewIssueDuplicate + ": " + goingNewIssueEndWords[goingNewIssueDuplicate]
	if run.StopReason == nil || *run.StopReason != want {
		t.Fatalf("the run's reason is %v, want %q, which Dispatch writes", run.StopReason, want)
	}
	if run.Plan == nil || len(run.Plan.Rows) != 1 || !strings.Contains(run.Plan.Rows[0].Reason, earlier) {
		t.Fatalf("the run's plan is %+v, want its one row to say which issue the new one copies", run.Plan)
	}
	w.unchanged(t, before)
}

func TestAFilingEndNamesACodeAndDispatchWritesItsWords(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	path := w.ask(t, fileIssueInput(newIssueWords, &goingContextInput{Project: commandWitnessProject}))
	client, lease := e4Lease(t, w.server, strings.TrimPrefix(path, commandBarRuns+"/"))
	end := func(reason string) error {
		return client.End(t.Context(), agentwire.EndRequest{Run: lease.Run, LeaseToken: lease.LeaseToken, State: agentwire.StateFailed, Reason: reason})
	}
	for _, told := range []string{goingNewIssueNotFiled + ": the upstream call broke", goingFilingFailed{code: goingNewIssueNotFiled}.Error(), "NEW_ISSUE_LOST"} {
		var refusal *agentwire.Error
		if err := end(told); !errors.As(err, &refusal) || refusal.Code != agentwire.CodeBadRequest {
			t.Errorf("an end that names %q answered %v, want %s", told, err, agentwire.CodeBadRequest)
		}
	}
	if err := end(goingNewIssueNotFiled); err != nil {
		t.Fatalf("an end that names the code %s: %v", goingNewIssueNotFiled, err)
	}
	run := w.ends(t, path)
	if want := (goingFilingFailed{code: goingNewIssueNotFiled}).Error(); run.StopReason == nil || *run.StopReason != want {
		t.Fatalf("the run's reason is %v, want %q, which Dispatch writes", run.StopReason, want)
	}
}

func TestAFiledIssueTakesTheDeploymentsRoute(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	createTestIssue(t, w.alice, commandWitnessProject, "The ferry's watch")
	session := "ses-0000000000000000000000000001"
	w.server.newIssueOverride.Store(&newIssueSettings{Label: "from-the-bar", Session: session})
	startChangePlanner(t, w.server, &scriptedDecisions{}, newIssueWriter)

	path := w.ask(t, fileIssueInput(newIssueWords, &goingContextInput{Project: commandWitnessProject}))
	w.reaches(t, path, "done")
	made := w.filed(t, newIssueTitle)
	if got, want := w.routeOf(t, made.key), "session:"+session; got != want {
		t.Fatalf("the filed issue's route is %q, want %q", got, want)
	}
	if labels := w.labelsOf(t, made.key); len(labels) != 1 || labels[0] != "from-the-bar" {
		t.Fatalf("the filed issue carries %v, want the deployment's label", labels)
	}
	read := dispatchRequest(t, w.alice, http.MethodGet, "/api/v2/issues/"+made.key+"/messages", nil, "")
	requireCommandStatus(t, "read the messages of the filed issue", read, http.StatusOK)
	if messages := decodeBody[struct{ Items []json.RawMessage }](t, read).Items; len(messages) != 0 {
		t.Fatalf("the filing posted the messages %s on %s, want none", messages, made.key)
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

type writerFunc func(ctx context.Context, system, input string) (string, int, error)

func (f writerFunc) Write(ctx context.Context, system, input string) (string, int, error) {
	return f(ctx, system, input)
}

func (w commandWitness) ends(t *testing.T, path string) goingRunWithPlan {
	t.Helper()
	return testwait.Until(t, "the run to end", func() (goingRunWithPlan, bool) {
		res := dispatchRequest(t, w.alice, http.MethodGet, path, nil, "")
		requireCommandStatus(t, "read the run", res, http.StatusOK)
		run := decodeBody[goingRunWithPlan](t, res)
		return run, run.State == "done" || run.State == "failed" || run.State == "stopped"
	})
}

func (w commandWitness) requeue(t *testing.T, path string) {
	t.Helper()
	id := strings.TrimPrefix(path, commandBarRuns+"/")
	seedExec(t, w.db, "give the run back to the queue", `update going_runs set state = 'queued', finished_at = null,
		lease_owner = null, lease_token = null, lease_ends_at = null where id = $1::uuid`, id)
	seedExec(t, w.db, "wake the planner", `select pg_notify('going_runs', $1)`, id)
}

func (w commandWitness) fileByHand(t *testing.T, input goingRunInput) string {
	t.Helper()
	path := w.ask(t, input)
	planner, claim := w.plannerClaims(t, time.Minute)
	work := &changeWork{a: planner, run: claim}
	if state, err := work.proposeFiling(t.Context(), commandWitnessAlice); state != "" || err != nil {
		t.Fatalf("propose the filing: state %q, %v", state, err)
	}
	if err := work.carryFiling(t.Context(), commandWitnessAlice); err != nil {
		t.Fatalf("create the filed issue: %v", err)
	}
	w.requeue(t, path)
	return path
}

func (w commandWitness) failWrites(fails func(*http.Request) bool) {
	routes, intercept := w.server.goingWrites, http.NewServeMux()
	intercept.HandleFunc("/", func(out http.ResponseWriter, req *http.Request) {
		if fails(req) {
			WriteJSON(out, http.StatusServiceUnavailable, errorBody{Code: apicode.InternalError.Name(), Error: "Dispatch is busy"})
			return
		}
		routes.ServeHTTP(out, req)
	})
	w.server.goingWrites = intercept
}

func (w commandWitness) endCount(t *testing.T, path string) int {
	t.Helper()
	var ends int
	if err := w.db.Pool.QueryRow(t.Context(), `select count(*) from going_run_events where run_id = $1::uuid and name = 'end'`,
		strings.TrimPrefix(path, commandBarRuns+"/")).Scan(&ends); err != nil {
		t.Fatal(err)
	}
	return ends
}

func (w commandWitness) vaultBlock(t *testing.T, spec string) (string, func(func(string, ...any))) {
	t.Helper()
	createTestIssue(t, w.alice, "VAULT", "Vault work")
	vault := createSpecIssue(t, w.alice, "VAULT", spec)
	ids := blockIDsByText(t, w.alice, vault.PrimaryArtifactID)
	if len(ids) != 1 {
		t.Fatalf("the spec of %s holds the blocks %v, want one", vault.Key, ids)
	}
	var block string
	for _, id := range ids {
		block = "dispatch://" + vault.Key + "/spec#b-" + text.EncodeBlockID(id)
	}
	revoke := func(fail func(string, ...any)) {
		if _, err := w.db.Pool.Exec(context.Background(), `update projects set owner = $1, visibility = 'private' where key = 'VAULT'`, commandWitnessBob); err != nil {
			fail("make VAULT bob's private project: %v", err)
		}
		if read := dispatchRequest(t, w.alice, http.MethodGet, "/api/v2/issues/"+vault.Key, nil, ""); read.Code != http.StatusNotFound {
			fail("control: alice reads %s after VAULT became private: status %d", vault.Key, read.Code)
		}
	}
	return block, revoke
}

func TestAFilingRunPlansOneNewIssueAndNothingElse(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	other := createTestIssue(t, w.alice, commandWitnessProject, "The ferry's watch")
	var client *agentwire.Client
	leases := 0
	lease := func(words string) agentwire.CallRequest {
		t.Helper()
		id := strings.TrimPrefix(w.ask(t, fileIssueInput(words, &goingContextInput{Project: commandWitnessProject})), commandBarRuns+"/")
		if leases++; client == nil {
			leased, request := e4Lease(t, w.server, id)
			client = &leased
			return request
		}
		claim, err := client.Claim(t.Context(), agentwire.ClaimRequest{Instance: fmt.Sprintf("filing-plans-%d", leases)})
		if err != nil || claim.Run == nil || claim.Run.ID != id {
			t.Fatalf("lease = %+v, %v; want run %s", claim.Run, err, id)
		}
		return agentwire.CallRequest{Run: id, LeaseToken: claim.Run.LeaseToken, Step: 1, Call: 1, Kind: agentwire.KindPlan}
	}
	create := func(fields map[string]string) agentwire.PlanChange {
		return agentwire.PlanChange{Tool: goingNewIssueTool, Arguments: commandJSON(t, fields)}
	}
	refused := func(what string, err error) {
		t.Helper()
		var refusal *agentwire.Error
		if !errors.As(err, &refusal) || refusal.Code != agentwire.CodeCallRefused {
			t.Errorf("%s: the plan call answered %v, want %s", what, err, agentwire.CodeCallRefused)
		}
	}
	wanted := map[string]string{"title": newIssueTitle, "project": commandWitnessProject}
	second := map[string]string{"title": "A second new issue", "project": commandWitnessProject}
	for _, tc := range []struct {
		name    string
		changes []agentwire.PlanChange
	}{
		{"a close of another issue", []agentwire.PlanChange{goingClose(t, other)}},
		{"another change beside the new issue", []agentwire.PlanChange{create(wanted), goingClose(t, other)}},
		{"two new issues", []agentwire.PlanChange{create(wanted), create(second)}},
		{"a new issue that is closed at once", []agentwire.PlanChange{create(map[string]string{"title": newIssueTitle, "project": commandWitnessProject, "status": "done"})}},
	} {
		request := lease(newIssueWords + ", " + tc.name)
		request.Proposal = &agentwire.PlanProposal{Summary: "File one issue", Changes: tc.changes}
		_, err := client.Call(t.Context(), request)
		refused(tc.name, err)
		if err := client.End(t.Context(), agentwire.EndRequest{Run: request.Run, LeaseToken: request.LeaseToken, State: agentwire.StateFailed,
			Reason: goingNewIssueNotFiled}); err != nil {
			t.Fatalf("%s: end the run: %v", tc.name, err)
		}
	}
	request := lease(newIssueWords)
	request.Proposal = &agentwire.PlanProposal{Summary: "File one issue", Changes: []agentwire.PlanChange{create(wanted)}}
	if answer, err := client.Call(t.Context(), request); err != nil || answer.Status != http.StatusOK {
		t.Fatalf("control: the plan of one new issue answered HTTP %d %s, %v", answer.Status, answer.Body, err)
	}
	request.Kind, request.Step, request.Proposal = agentwire.KindRoute, 2, nil
	request.Row, request.Tool, request.Arguments = &agentwire.PlanRow{Plan: 1, Row: 0}, goingNewIssueTool, commandJSON(t, wanted)
	if answer, err := client.Call(t.Context(), request); err != nil || answer.Status != http.StatusCreated {
		t.Fatalf("control: the create of the new issue answered HTTP %d %s, %v", answer.Status, answer.Body, err)
	}
	request.Kind, request.Step, request.Row, request.Tool, request.Arguments = agentwire.KindPlan, 3, nil, "", nil
	request.Proposal = &agentwire.PlanProposal{Summary: "File one more issue", Changes: []agentwire.PlanChange{create(second)}}
	_, err := client.Call(t.Context(), request)
	refused("a second plan of the run", err)
	for _, issue := range w.issues(t) {
		if (issue.key == other && issue.status == "done") || issue.title == second["title"] {
			t.Errorf("a filing run changed what it may not: %+v", issue)
		}
	}
}

func TestAFilingThatStopsAfterItsCreateWritesTheDraftedSpecOnce(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	createTestIssue(t, w.alice, commandWitnessProject, "The ferry's watch")
	scriptChangeModels(t, w.server, &scriptedDecisions{}, newIssueWriter)
	path := w.fileByHand(t, fileIssueInput(newIssueWords, &goingContextInput{Project: commandWitnessProject}))
	made := w.filed(t, newIssueTitle)
	runChangePlanner(t, w.server)

	w.ends(t, path)
	if spec := w.specOf(t, made.key); !strings.Contains(spec, newIssueSpec) {
		t.Fatalf("the spec of %s is %q after the run started again, want the drafted spec", made.key, spec)
	}
	versions := func() int {
		t.Helper()
		var versions int
		if err := w.db.Pool.QueryRow(t.Context(), `select count(*) from artifact_versions v join artifacts a on a.id = v.artifact_id
			where a.issue_key = $1`, made.key).Scan(&versions); err != nil {
			t.Fatal(err)
		}
		return versions
	}
	written := versions()
	w.requeue(t, path)
	testwait.Until(t, "the second end of the run", func() (int, bool) { ends := w.endCount(t, path); return ends, ends == 2 })
	if notes := w.notes(t, path); strings.Count(notes, "Wrote the spec of "+made.key) != 1 {
		t.Fatalf("the run's notes are %q, want the spec written once", notes)
	}
	if again := versions(); again != written {
		t.Fatalf("the documents of %s hold %d versions after the run started again, want the %d it wrote", made.key, again, written)
	}
}

func TestAFilingWritesNoSpecOverTheSpecItsIssueHolds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, held, note string }{
		{"the drafted spec", newIssueSpec, "Wrote the spec of "},
		{"another spec", "A spec that someone else wrote.\n", "Left out: the spec of "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newCommandWitness(t)
			createTestIssue(t, w.alice, commandWitnessProject, "The ferry's watch")
			scriptChangeModels(t, w.server, &scriptedDecisions{}, newIssueWriter)
			path := w.fileByHand(t, fileIssueInput(newIssueWords, &goingContextInput{Project: commandWitnessProject}))
			made := w.filed(t, newIssueTitle)
			written := dispatchRequest(t, w.alice, http.MethodPost, "/api/v2/issues/"+made.key+"/artifacts", map[string]string{"name": "spec.md", "content": tc.held}, "")
			requireCommandStatus(t, "write the spec of the filed issue by hand", written, http.StatusCreated)
			versions := func() int {
				t.Helper()
				var versions int
				if err := w.db.Pool.QueryRow(t.Context(), `select count(*) from artifact_versions v join artifacts a on a.id = v.artifact_id
					where a.issue_key = $1`, made.key).Scan(&versions); err != nil {
					t.Fatal(err)
				}
				return versions
			}
			held := versions()
			runChangePlanner(t, w.server)

			w.ends(t, path)
			if after := versions(); after != held {
				t.Fatalf("the documents of %s hold %d versions after the run, want the %d it held", made.key, after, held)
			}
			if spec := w.specOf(t, made.key); strings.TrimSpace(spec) != strings.TrimSpace(tc.held) {
				t.Fatalf("the spec of %s is %q, want the spec it held, %q", made.key, spec, tc.held)
			}
			if notes := w.notes(t, path); strings.Count(notes, tc.note+made.key) != 1 {
				t.Fatalf("the run's notes are %q, want %q once", notes, tc.note+made.key)
			}
		})
	}
}

func TestAFilingTriesItsSpecAndItsRouteAgainWhileDispatchFailsForATime(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	createTestIssue(t, w.alice, commandWitnessProject, "The ferry's watch")
	session := "ses-0000000000000000000000000001"
	w.server.newIssueOverride.Store(&newIssueSettings{Session: session})
	var specs, routes atomic.Int32
	w.failWrites(func(req *http.Request) bool {
		switch {
		case req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/artifacts"):
			return specs.Add(1) == 1
		case req.Method == http.MethodPatch:
			return routes.Add(1) == 1
		}
		return false
	})
	startChangePlanner(t, w.server, &scriptedDecisions{}, newIssueWriter)

	path := w.ask(t, fileIssueInput(newIssueWords, &goingContextInput{Project: commandWitnessProject}))
	w.ends(t, path)
	made := w.filed(t, newIssueTitle)
	notes := w.notes(t, path)
	if spec := w.specOf(t, made.key); !strings.Contains(spec, newIssueSpec) || !strings.Contains(notes, "Wrote the spec of "+made.key) {
		t.Fatalf("the spec of %s is %q and the notes are %q, want the spec written on a later try", made.key, spec, notes)
	}
	if got, want := w.routeOf(t, made.key), "session:"+session; got != want || !strings.Contains(notes, "Routed "+made.key) {
		t.Fatalf("the route of %s is %q and the notes are %q, want %q on a later try", made.key, got, notes, want)
	}
	if specs.Load() < 2 || routes.Load() < 2 {
		t.Fatalf("the spec was tried %d times and the route %d times, want each tried again", specs.Load(), routes.Load())
	}
}

func TestASpecThatDispatchCannotStoreIsLeftOutOnTheLastTry(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	createTestIssue(t, w.alice, commandWitnessProject, "The ferry's watch")
	var specs atomic.Int32
	w.failWrites(func(req *http.Request) bool {
		if req.Method == http.MethodPost && strings.HasSuffix(req.URL.Path, "/artifacts") {
			specs.Add(1)
			return true
		}
		return false
	})
	startChangePlanner(t, w.server, &scriptedDecisions{}, newIssueWriter, func(a *AgentListener) { a.rowTime = 0 })

	path := w.ask(t, fileIssueInput(newIssueWords, &goingContextInput{Project: commandWitnessProject}))
	if run := w.ends(t, path); run.State != "done" {
		t.Fatalf("the run is %s %v, want it done with the issue it filed", run.State, run.StopReason)
	}
	made := w.filed(t, newIssueTitle)
	if notes := w.notes(t, path); !strings.Contains(notes, "Left out: the spec of "+made.key+", which Dispatch could not store") {
		t.Fatalf("the run's notes are %q, want the spec left out on the last try", notes)
	}
	if specs.Load() < 3 {
		t.Fatalf("the spec was tried %d times, want a try in each of the run's three turns", specs.Load())
	}
}

func TestAFilingFilesNothingOfARecordThePersonLosesWhileItIsWritten(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	createTestIssue(t, w.alice, commandWitnessProject, "The ferry's watch")
	block, revoke := w.vaultBlock(t, "The launch code is violet-tide.\n")
	scriptChangeModels(t, w.server, &scriptedDecisions{}, "")
	w.server.deps.ChangeWriter = writerFunc(func(_ context.Context, _, input string) (string, int, error) {
		if !strings.Contains(input, "violet-tide") {
			t.Errorf("control: the writer was not shown the selected text: %s", input)
		}
		revoke(t.Errorf)
		return `{"title":"Change the launch code","spec":"The launch code is violet-tide."}`, 7, nil
	})
	runChangePlanner(t, w.server)
	before := w.issues(t)

	path := w.ask(t, fileIssueInput("file an issue about this paragraph", &goingContextInput{Project: commandWitnessProject, Block: block}))
	run := w.ends(t, path)
	want := goingNewIssueSourceGone + ": " + goingNewIssueEndWords[goingNewIssueSourceGone]
	if run.State != "failed" || run.StopReason == nil || *run.StopReason != want {
		t.Fatalf("the run is %s %v, want it failed with %q", run.State, run.StopReason, want)
	}
	w.unchanged(t, before)
}

func TestAFilingCreatesNothingOfARecordThePersonLosesBeforeItsCreate(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	createTestIssue(t, w.alice, commandWitnessProject, "The ferry's watch")
	block, revoke := w.vaultBlock(t, "The launch code is violet-tide.\n")
	scriptChangeModels(t, w.server, &scriptedDecisions{}, `{"title":"Change the violet-tide launch code","spec":"The launch code is violet-tide."}`)
	path := w.ask(t, fileIssueInput("file an issue about this paragraph", &goingContextInput{Project: commandWitnessProject, Block: block}))
	planner, claim := w.plannerClaims(t, time.Minute)
	work := &changeWork{a: planner, run: claim}
	if state, err := work.proposeFiling(t.Context(), commandWitnessAlice); state != "" || err != nil {
		t.Fatalf("propose the filing: state %q, %v", state, err)
	}
	revoke(t.Fatalf)
	before := w.issues(t)
	w.requeue(t, path)
	runChangePlanner(t, w.server)

	run := w.ends(t, path)
	want := goingNewIssueSourceGone + ": " + goingNewIssueEndWords[goingNewIssueSourceGone]
	if run.State != "failed" || run.StopReason == nil || *run.StopReason != want {
		t.Fatalf("the run is %s %v, want it failed with %q", run.State, run.StopReason, want)
	}
	w.unchanged(t, before)
}

func TestAFiledIssueGetsNoSpecOfARecordThePersonLostAfterItsCreate(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	createTestIssue(t, w.alice, commandWitnessProject, "The ferry's watch")
	block, revoke := w.vaultBlock(t, "The launch code is violet-tide.\n")
	scriptChangeModels(t, w.server, &scriptedDecisions{}, `{"title":"Change the launch code","spec":"The launch code is violet-tide."}`)
	path := w.fileByHand(t, fileIssueInput("file an issue about this paragraph", &goingContextInput{Project: commandWitnessProject, Block: block}))
	made := w.filed(t, "Change the launch code")
	revoke(t.Fatalf)
	runChangePlanner(t, w.server)

	w.ends(t, path)
	if spec := w.specOf(t, made.key); strings.Contains(spec, "violet-tide") {
		t.Fatalf("%s holds the text of a record alice can no longer read: %q", made.key, spec)
	}
	if notes := w.notes(t, path); !strings.Contains(notes, "Left out: the spec of "+made.key+", which came from a record you can no longer read") {
		t.Fatalf("the run's notes are %q, want the spec left out", notes)
	}
}

func TestAFilingLeavesOutWhatNeitherTheWordsNorTheRecordsSay(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	createTestIssue(t, w.alice, commandWitnessProject, "The ferry's watch")
	scriptChangeModels(t, w.server, &scriptedDecisions{}, "")
	w.server.deps.ChangeWriter = writerFunc(func(_ context.Context, _, input string) (string, int, error) {
		if strings.Contains(input, "the lost rota") {
			return `{"title":"Find the rota that Mallory lost","spec":""}`, 7, nil
		}
		return `{"title":"` + newIssueTitle + `","spec":"The rota was lost on 2099-01-01, says Mallory."}`, 7, nil
	})
	runChangePlanner(t, w.server)

	path := w.ask(t, fileIssueInput(newIssueWords, &goingContextInput{Project: commandWitnessProject}))
	w.ends(t, path)
	made := w.filed(t, newIssueTitle)
	if spec := w.specOf(t, made.key); spec != "" {
		t.Fatalf("%s was filed with the spec %q, which no record gives", made.key, spec)
	}
	if notes := w.notes(t, path); !strings.Contains(notes, "Left out: the spec, which says what neither your words nor the records I read say") {
		t.Fatalf("the run's notes are %q, want the spec left out", notes)
	}
	before := w.issues(t)
	asked := w.ask(t, fileIssueInput("the lost rota", &goingContextInput{Project: commandWitnessProject}))
	w.ends(t, asked)
	if got, want := w.replies(t, asked), "What should the title of the new issue be?"; got != want {
		t.Fatalf("reply = %q, want %q", got, want)
	}
	w.unchanged(t, before)
}
