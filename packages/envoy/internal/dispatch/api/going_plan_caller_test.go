package api

import (
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

const plannerWitness = "planner-witness"

func goingClose(t *testing.T, issue string) agentwire.PlanChange {
	t.Helper()
	return agentwire.PlanChange{Tool: "dispatch_issue_update", Arguments: commandJSON(t, map[string]string{"issue": issue, "status": "done"})}
}

func (w commandWitness) approveClose(t *testing.T, issue string) string {
	t.Helper()
	path, _ := w.propose(t, "close "+issue, goingClose(t, issue))
	requireCommandStatus(t, "approve the close", w.review(t, path, w.readPlan(t, path), commandTick{Row: 0, Tick: true}), http.StatusOK)
	return path
}

func (w commandWitness) approveTokenClose(t *testing.T, issue string) string {
	t.Helper()
	token := mintPersonalToken(t, w.alice, "", "command starter", nil)
	created := agentRequest(t, w.handler, http.MethodPost, commandBarRuns, goingRunInput{Words: "close " + issue}, token.Token)
	requireCommandStatus(t, "start a run with a personal token", created, http.StatusCreated)
	id := decodeBody[struct{ ID string }](t, created).ID
	client, request := e4Lease(t, w.server, id)
	request.Proposal = &agentwire.PlanProposal{Summary: "close " + issue, Changes: []agentwire.PlanChange{goingClose(t, issue)}}
	if answer, err := client.Call(t.Context(), request); err != nil || answer.Status != http.StatusOK || answer.Cut {
		t.Fatalf("propose the close: HTTP %d %s, %v", answer.Status, answer.Body, err)
	}
	path := commandBarRuns + "/" + id
	requireCommandStatus(t, "approve the close in the browser", w.review(t, path, w.readPlan(t, path), commandTick{Row: 0, Tick: true}), http.StatusOK)
	return path
}

func (w commandWitness) plannerClaims(t *testing.T, rowTime time.Duration) (*AgentListener, agentwire.ClaimedRun) {
	t.Helper()
	planner := w.server.changePlanner(t.Context())
	planner.rowTime = rowTime
	claim, refusal := planner.claim(t.Context(), agentwire.ClaimRequest{Instance: plannerWitness})
	if refusal != nil || claim.Run == nil {
		t.Fatalf("the planner claims the approved run: %+v, %v", claim.Run, refusal)
	}
	return planner, *claim.Run
}

func (w commandWitness) plannerCarriesOut(t *testing.T, rowTime time.Duration) {
	t.Helper()
	planner, run := w.plannerClaims(t, rowTime)
	planner.workChange(t.Context(), plannerWitness, run)
}

func (w commandWitness) plannerCarriesOutAside(t *testing.T, rowTime time.Duration) <-chan struct{} {
	t.Helper()
	planner, run := w.plannerClaims(t, rowTime)
	done := make(chan struct{})
	go func() {
		defer close(done)
		planner.workChange(t.Context(), plannerWitness, run)
	}()
	return done
}

func (w commandWitness) requireStillApproved(t *testing.T, path string, before []commandIssue, refusal string) {
	t.Helper()
	if row := w.readPlan(t, path).Rows[0]; row.State != "approved" {
		t.Fatalf("after %s the change is %s %q, want it approved for another try", refusal, row.State, row.Reason)
	}
	w.unchanged(t, before)
}

func (w commandWitness) requireClosedOnce(t *testing.T, path, issue string) {
	t.Helper()
	w.requireRowsDone(t, w.reaches(t, path, "done"), 1)
	var writes, effects int
	var status string
	if err := w.db.Pool.QueryRow(t.Context(), `select
		(select count(*) from events where issue_key = $2 and type = 'issue.closed' and actor->'act'->>'run' = $1),
		(select count(*) from going_plan_landings where run_id = $1::uuid and effect is not null),
		(select status from issues where key = $2)`,
		strings.TrimPrefix(path, commandBarRuns+"/"), issue).Scan(&writes, &effects, &status); err != nil {
		t.Fatal(err)
	}
	if writes != 1 || effects != 1 || status != "done" {
		t.Fatalf("the run wrote %d issue changes and kept %d effects, and %s is %s; want one of each and the issue done", writes, effects, issue, status)
	}
}

func (w commandWitness) fileIssue(t *testing.T, title string) string {
	t.Helper()
	res := dispatchRequest(t, w.alice, http.MethodPost, "/api/v2/issues", map[string]string{"project": commandWitnessProject, "title": title}, "")
	requireCommandStatus(t, "file an issue", res, http.StatusCreated)
	return decodeBody[struct{ Key string }](t, res).Key
}

func (w commandWitness) answerFirstWrite(status int, body any) *atomic.Int32 {
	routes, writes := w.server.goingWrites, new(atomic.Int32)
	first := http.NewServeMux()
	first.HandleFunc("/", func(out http.ResponseWriter, r *http.Request) {
		if writes.Add(1) == 1 {
			WriteJSON(out, status, body)
			return
		}
		routes.ServeHTTP(out, r)
	})
	w.server.goingWrites = first
	return writes
}

func (w commandWitness) answerWritesTo(issue string, status int, body any) {
	routes, refusing := w.server.goingWrites, http.NewServeMux()
	refusing.HandleFunc("/", func(out http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v2/issues/"+issue {
			WriteJSON(out, status, body)
			return
		}
		routes.ServeHTTP(out, r)
	})
	w.server.goingWrites = refusing
}

func (w commandWitness) recordWrites() func() []string {
	routes, recording := w.server.goingWrites, http.NewServeMux()
	var held sync.Mutex
	var told []string
	recording.HandleFunc("/", func(out http.ResponseWriter, r *http.Request) {
		answer := httptest.NewRecorder()
		routes.ServeHTTP(answer, r)
		held.Lock()
		told = append(told, fmt.Sprintf("%d %s", answer.Code, goingAnswerCode(agentwire.CallAnswer{Body: answer.Body.Bytes()})))
		held.Unlock()
		maps.Copy(out.Header(), answer.Header())
		out.WriteHeader(answer.Code)
		_, _ = out.Write(answer.Body.Bytes())
	})
	w.server.goingWrites = recording
	return func() []string {
		held.Lock()
		defer held.Unlock()
		return slices.Clone(told)
	}
}

func TestCommandBarClosesAnIssueOnceTheNewerElementOfItsDocumentIsGone(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	issue := createTestIssue(t, w.alice, commandWitnessProject, "Original ferry work")
	created := dispatchRequest(t, w.alice, http.MethodPost, "/api/v1/issues/"+issue+"/artifacts", map[string]string{"name": "newer.md", "content": "before\n"}, "")
	requireCommandStatus(t, "attach a document", created, http.StatusCreated)
	document := decodeBody[struct {
		Artifact model.Artifact `json:"artifact"`
	}](t, created).Artifact.ID
	requireCommandStatus(t, "ask on the issue", dispatchRequest(t, w.alice, http.MethodPost, "/api/v2/issues/"+issue+"/asks", map[string]any{
		"question": "Ship it?", "options": []map[string]string{{"label": "Yes"}, {"label": "No"}},
	}, ""), http.StatusCreated)
	service := w.server.deps.Docs.(contentWriteRecorder).Service
	if err := service.InjectUnknownElementForTest(t.Context(), document); err != nil {
		t.Fatalf("write an element a newer build knows: %v", err)
	}
	path := w.approveClose(t, issue)
	before := w.issues(t)
	w.plannerCarriesOut(t, 0)
	w.requireStillApproved(t, path, before, "DOC_NEWER_CONTENT")

	if err := service.Evict(t.Context(), document); err != nil {
		t.Fatal(err)
	}
	if err := docs.AppendStoredChangeForTest(t.Context(), w.db, document, func(tx *crdt.Transaction, fragment *crdt.YXmlFragment) error {
		fragment.Delete(tx, fragment.Len()-1, 1)
		return nil
	}); err != nil {
		t.Fatalf("remove the newer element: %v", err)
	}
	w.plannerCarriesOut(t, 0)
	w.requireClosedOnce(t, path, issue)
}

func TestCommandBarClosesAnIssueOnceItsParentHoldsStill(t *testing.T) {
	t.Parallel()
	ctx, w := t.Context(), newCommandWitness(t)
	keys := []string{createTestIssue(t, w.alice, commandWitnessProject, "Ferry work"), w.fileIssue(t, "Harbour work"),
		w.fileIssue(t, "Pier work"), w.fileIssue(t, "Hull work")}
	rows, err := w.db.Pool.Query(ctx, `select key from unnest($1::text[]) as key order by hashtext('issue:' || key)`, keys)
	if err != nil {
		t.Fatal(err)
	}
	ordered, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	first, second, third, child := ordered[0], ordered[1], ordered[2], ordered[3]
	seedExec(t, w.db, "give the child a parent", `update issues set parent_key = $1 where key = $2`, first, child)
	path := w.approveClose(t, child)

	childGate, err := w.db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer childGate.Rollback(ctx)
	if err := store.LockOwner(ctx, childGate, store.IssueOwner(child)); err != nil {
		t.Fatal(err)
	}
	done := w.plannerCarriesOutAside(t, time.Hour)
	waitForDatabaseLocks(t, childGate, 1)
	parentGate, err := w.db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer parentGate.Rollback(ctx)
	if err := store.LockOwner(ctx, parentGate, store.IssueOwner(second)); err != nil {
		t.Fatal(err)
	}
	if _, err := childGate.Exec(ctx, `update issues set parent_key = $1 where key = $2`, second, child); err != nil {
		t.Fatal(err)
	}
	if err := childGate.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	waitForDatabaseLocks(t, parentGate, 1)
	if _, err := parentGate.Exec(ctx, `update issues set parent_key = $1 where key = $2`, third, child); err != nil {
		t.Fatal(err)
	}
	if err := parentGate.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the planner to carry out the close", done)
	w.requireClosedOnce(t, path, child)
}

var approverStarts = []struct {
	name    string
	approve func(w commandWitness, t *testing.T, issue string) string
}{
	{"a run started with a personal token", commandWitness.approveTokenClose},
	{"a run started in the browser", commandWitness.approveClose},
}

func (w commandWitness) lapseMembershipInWrites(t *testing.T, writes int) {
	t.Helper()
	seedExec(t, w.db, "count the lapses", `create sequence lapsed_confirmations`)
	seedExec(t, w.db, "make the lapse", fmt.Sprintf(`create function lapse_confirmation() returns trigger language plpgsql as $$
		begin
			if nextval('lapsed_confirmations') <= %d then
				update people set confirmed_at = now() - interval '2 hours' where email = '%s';
			end if;
			return new;
		end $$`, writes, commandWitnessAlice))
	seedExec(t, w.db, "lapse the approver's membership inside the writes", `create trigger lapse_confirmation after update of status on issues
		for each row execute function lapse_confirmation()`)
}

func TestCommandBarWritesAnApprovedChangeOnceTheApproversMembershipIsConfirmedAgain(t *testing.T) {
	t.Parallel()
	for _, tc := range approverStarts {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newCommandWitness(t)
			issue := createTestIssue(t, w.alice, commandWitnessProject, "Original ferry work")
			path := tc.approve(w, t, issue)
			w.lapseMembershipInWrites(t, 1)
			answers := w.recordWrites()
			w.plannerCarriesOut(t, time.Hour)
			w.requireClosedOnce(t, path, issue)
			if told := answers(); len(told) != 2 || told[0] != "503 "+apicode.SigninUnavailable.Name() || told[1] != "200 " {
				t.Fatalf("the route answered %q, want 503 %s and then 200", told, apicode.SigninUnavailable.Name())
			}
		})
	}
}

func TestCommandBarLeavesAChangeApprovedWhenTheApproversMembershipCannotBeConfirmedInsideItsLastTry(t *testing.T) {
	t.Parallel()
	for _, tc := range approverStarts {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newCommandWitness(t)
			issue := createTestIssue(t, w.alice, commandWitnessProject, "Original ferry work")
			path := tc.approve(w, t, issue)
			before := w.issues(t)
			seedExec(t, w.db, "make this the run's last try", `update going_runs set kills = 2 where id = $1::uuid`, strings.TrimPrefix(path, commandBarRuns+"/"))
			w.lapseMembershipInWrites(t, 2)
			answers := w.recordWrites()
			w.plannerCarriesOut(t, 0)
			refused := "503 " + apicode.SigninUnavailable.Name()
			w.requireStillApproved(t, path, before, refused)
			if told := answers(); len(told) != 2 || told[0] != refused || told[1] != refused {
				t.Fatalf("the route answered %q, want %s on both tries", told, refused)
			}
		})
	}
}

func TestCommandBarWritesNothingForAnApproverWhoseSignInEnded(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		inside  bool
		browser bool
	}{
		{"before the write", false, false},
		{"inside the write's transaction", true, false},
		{"before the write of a run started in the browser", false, true},
		{"inside the write's transaction of a run started in the browser", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, w := t.Context(), newCommandWitness(t)
			issue := createTestIssue(t, w.alice, commandWitnessProject, "Original ferry work")
			path := ""
			if tc.browser {
				path = w.approveClose(t, issue)
			} else {
				path = w.approveTokenClose(t, issue)
			}
			before := w.issues(t)
			answers := w.recordWrites()
			end := func() {
				t.Helper()
				if err := w.server.deps.Identity.(identity.CookieIdentity).Sessions.RevokeSessions(ctx, commandWitnessAlice); err != nil {
					t.Fatalf("sign the approver out: %v", err)
				}
			}
			if tc.inside {
				gate, err := w.db.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer gate.Rollback(ctx)
				if err := store.LockOwner(ctx, gate, store.IssueOwner(issue)); err != nil {
					t.Fatal(err)
				}
				done := w.plannerCarriesOutAside(t, time.Hour)
				waitForDatabaseLocks(t, gate, 1)
				end()
				if err := gate.Rollback(ctx); err != nil {
					t.Fatal(err)
				}
				testwait.Receive(t, "the planner to stop", done)
			} else {
				planner, run := w.plannerClaims(t, time.Hour)
				end()
				planner.workChange(ctx, plannerWitness, run)
			}
			w.unchanged(t, before)
			var state, reason, row string
			var landings int
			if err := w.db.Pool.QueryRow(ctx, `select r.state, coalesce(r.stop_reason, ''),
				(select state from going_plan_rows where run_id = r.id and plan = 1 and row = 0),
				(select count(*) from going_plan_landings where run_id = r.id)
				from going_runs r where r.id = $1::uuid`, strings.TrimPrefix(path, commandBarRuns+"/")).Scan(&state, &reason, &row, &landings); err != nil {
				t.Fatal(err)
			}
			wantState, wantReason := "failed", agentwire.CodeWriteNotApproved
			if tc.browser {
				wantState, wantReason = "stopped", goingGrantSessionEnded
			}
			if state != wantState || !strings.HasPrefix(reason, wantReason) || row != "approved" || landings != 0 {
				t.Fatalf("the run is %s %q, its change %s with %d landings; want it %s %s, the change unwritten",
					state, reason, row, landings, wantState, wantReason)
			}
			if told := answers(); slices.Contains(told, "503 "+apicode.SigninUnavailable.Name()) {
				t.Fatalf("the route answered %q; an ended sign-in is no sign-in that could not be confirmed", told)
			}
		})
	}
}

func TestARowCheckTellsAnApprovalTheIssuerCannotConfirmFromAnEndedSignIn(t *testing.T) {
	t.Parallel()
	ctx, w := t.Context(), newCommandWitness(t)
	issue := createTestIssue(t, w.alice, commandWitnessProject, "Original ferry work")
	run := strings.TrimPrefix(w.approveClose(t, issue), commandBarRuns+"/")
	check := func() *agentwire.Error {
		if err := w.server.confirmGoingApproval(ctx, w.db.Pool, run, 1, commandWitnessAlice); err != nil {
			return goingRowCheckRefusal(run, "the reviewer's sign-in is no longer current", err)
		}
		return nil
	}
	if refusal := check(); refusal != nil {
		t.Fatalf("a standing approval answers %v", refusal)
	}
	seedExec(t, w.db, "lapse the approver's membership", `update people set confirmed_at = now() - interval '2 hours' where email = $1`, commandWitnessAlice)
	if refusal := check(); refusal == nil || refusal.Code != agentwire.CodeSignInUnavailable {
		t.Fatalf("an approval the issuer cannot confirm now answers %v, want %s", refusal, agentwire.CodeSignInUnavailable)
	}
	if err := w.server.deps.Identity.(identity.CookieIdentity).Sessions.RevokeSessions(ctx, commandWitnessAlice); err != nil {
		t.Fatal(err)
	}
	if refusal := check(); refusal == nil || refusal.Code != agentwire.CodeWriteNotApproved {
		t.Fatalf("an approval whose sign-in ended answers %v, want %s", refusal, agentwire.CodeWriteNotApproved)
	}
}

func TestCommandBarKeepsOnlyARefusalThatAnotherTryCannotChange(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("x", 2*agentwire.CallBodyLimit)
	for _, tc := range []struct {
		name, words string
		code        apicode.Code
		state, told string
	}{
		{"DOC_NEWER_CONTENT", "a newer build wrote an element of the document", apicode.DocNewerContent, "approved", ""},
		{"DOC_NEWER_CONTENT with a cut body", long, apicode.DocNewerContent, "approved", ""},
		{"PARENT_CONTENDED", "the parent moved at each attempt", apicode.ParentContended, "approved", ""},
		{"PARENT_CONTENDED with a cut body", long, apicode.ParentContended, "approved", ""},
		{"RANK_CONTENDED", "the neighbours moved", apicode.RankContended, "approved", ""},
		{"CLAIM_CONTENDED", "the claim moved twice", apicode.ClaimContended, "approved", ""},
		{"ROUTE_CHANGED", "the delivery route moved", apicode.RouteChanged, "approved", ""},
		{"ISSUE_CHANGED with a cut body", long, apicode.IssueChanged, "waiting", ""},
		{"ISSUE_CLOSED", "the issue is closed", apicode.IssueClosed, "failed", "the issue is closed"},
		{"PARENT_STATUS_CONFLICT with a cut body", long, apicode.ParentStatusConflict, "failed", goingRowRefusedWords},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newCommandWitness(t)
			issue := createTestIssue(t, w.alice, commandWitnessProject, "Original ferry work")
			path := w.approveClose(t, issue)
			before := w.issues(t)
			writes := w.answerFirstWrite(tc.code.Status(), errorBody{Code: tc.code.Name(), Error: tc.words})
			w.plannerCarriesOut(t, 0)
			if row := w.readPlan(t, path).Rows[0]; row.State != tc.state || row.Reason != tc.told || writes.Load() != 1 {
				t.Fatalf("after %s the change is %s %q after %d writes, want %s %q after one", tc.code.Name(), row.State, row.Reason, writes.Load(), tc.state, tc.told)
			}
			w.unchanged(t, before)
			if tc.state == "approved" {
				w.plannerCarriesOut(t, 0)
				w.requireClosedOnce(t, path, issue)
			}
		})
	}
}

func TestCommandBarFailsAChangeWhoseRefusalNeverPassesAndGoesOn(t *testing.T) {
	t.Parallel()
	for _, refusal := range []struct {
		name   string
		code   apicode.Code
		reason string
	}{
		{"a refusal that passes by itself", apicode.DocNewerContent, "a newer build wrote an element of the document"},
		{"a fault of the server", apicode.InternalError, "internal server error"},
	} {
		for _, behind := range []struct {
			name, state, reason string
			needs               []int
			closed              int
		}{
			{"before an unrelated change", "done", "", nil, 1},
			{"before a change that needs it", "skipped", "Change 1 was not made, and this one needs it.", []int{0}, 0},
		} {
			t.Run(refusal.name+" "+behind.name, func(t *testing.T) {
				t.Parallel()
				w := newCommandWitness(t)
				first, second := createTestIssue(t, w.alice, commandWitnessProject, "Ferry work"), w.fileIssue(t, "Harbour work")
				later := goingClose(t, second)
				later.Needs = behind.needs
				path, _ := w.propose(t, "close both", goingClose(t, first), later)
				requireCommandStatus(t, "approve both closes", w.review(t, path, w.readPlan(t, path),
					commandTick{Row: 0, Tick: true}, commandTick{Row: 1, Tick: true}), http.StatusOK)
				before := w.issues(t)
				w.answerWritesTo(first, refusal.code.Status(), errorBody{Code: refusal.code.Name(), Error: refusal.reason})
				for range 2 {
					w.plannerCarriesOut(t, 0)
					if rows := w.readPlan(t, path).Rows; rows[0].State != "approved" || rows[1].State != "approved" {
						t.Fatalf("before the last try the changes are %s and %s, want both approved", rows[0].State, rows[1].State)
					}
					w.unchanged(t, before)
				}
				w.plannerCarriesOut(t, 0)
				rows := w.reaches(t, path, "done").Plan.Rows
				if rows[0].State != "failed" || rows[0].Reason != refusal.reason || rows[1].State != behind.state || rows[1].Reason != behind.reason {
					t.Fatalf("after the last try the changes are %s %q and %s %q, want failed %q and %s %q",
						rows[0].State, rows[0].Reason, rows[1].State, rows[1].Reason, refusal.reason, behind.state, behind.reason)
				}
				var closedFirst, closedSecond int
				if err := w.db.Pool.QueryRow(t.Context(), `select
					count(*) filter (where issue_key = $2), count(*) filter (where issue_key = $3)
					from events where type = 'issue.closed' and actor->'act'->>'run' = $1`,
					strings.TrimPrefix(path, commandBarRuns+"/"), first, second).Scan(&closedFirst, &closedSecond); err != nil {
					t.Fatal(err)
				}
				if closedFirst != 0 || closedSecond != behind.closed {
					t.Fatalf("the run closed %s %d times and %s %d times, want 0 and %d", first, closedFirst, second, closedSecond, behind.closed)
				}
			})
		}
	}
}

func TestCommandBarLeavesAChangeApprovedWhileTheApproversSignInCannotBeConfirmed(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	issue := createTestIssue(t, w.alice, commandWitnessProject, "Original ferry work")
	path := w.approveClose(t, issue)
	before := w.issues(t)
	seedExec(t, w.db, "make this the run's last try", `update going_runs set kills = 2 where id = $1::uuid`, strings.TrimPrefix(path, commandBarRuns+"/"))
	w.answerWritesTo(issue, apicode.SigninUnavailable.Status(), errorBody{Code: apicode.SigninUnavailable.Name(), Error: "the sign-in could not be confirmed"})
	w.plannerCarriesOut(t, 0)
	w.requireStillApproved(t, path, before, apicode.SigninUnavailable.Name())
}

func TestCommandBarFailsAChangeWhoseLastTryMeetsAFullEditQueue(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	issue := createTestIssue(t, w.alice, commandWitnessProject, "Original ferry work")
	path := w.approveClose(t, issue)
	before := w.issues(t)
	seedExec(t, w.db, "make this the run's last try", `update going_runs set kills = 2 where id = $1::uuid`, strings.TrimPrefix(path, commandBarRuns+"/"))
	const words = "the document's queue of edits is full"
	full, writes := http.NewServeMux(), new(atomic.Int32)
	full.HandleFunc("/", func(out http.ResponseWriter, r *http.Request) {
		if writes.Add(1) == 1 {
			WriteJSON(out, http.StatusInternalServerError, errorBody{Code: apicode.InternalError.Name(), Error: "internal server error"})
			return
		}
		out.Header().Set("Retry-After", "1")
		WriteJSON(out, apicode.EditQueueFull.Status(), errorBody{Code: apicode.EditQueueFull.Name(), Error: words})
	})
	w.server.goingWrites = full
	w.plannerCarriesOut(t, 0)
	row := w.readPlan(t, path).Rows[0]
	if row.State != "failed" || row.Reason != words {
		t.Fatalf("a last try that met a full edit queue leaves the change %s %q after %d writes, want failed %q",
			row.State, row.Reason, writes.Load(), words)
	}
	if writes.Load() != 2 {
		t.Fatalf("the planner sent %d writes, want a refused one and the last", writes.Load())
	}
	w.unchanged(t, before)
}

func TestCommandBarKeepsAChangeItWroteThoughTheAnswerOfItsLastTryWasLost(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	issue := createTestIssue(t, w.alice, commandWitnessProject, "Original ferry work")
	path := w.approveClose(t, issue)
	seedExec(t, w.db, "make this the run's last try", `update going_runs set kills = 2 where id = $1::uuid`, strings.TrimPrefix(path, commandBarRuns+"/"))
	routes, losing, writes := w.server.goingWrites, http.NewServeMux(), new(atomic.Int32)
	losing.HandleFunc("/", func(out http.ResponseWriter, r *http.Request) {
		if writes.Add(1) > 1 {
			routes.ServeHTTP(httptest.NewRecorder(), r)
		}
		WriteJSON(out, http.StatusInternalServerError, errorBody{Code: apicode.InternalError.Name(), Error: "internal server error"})
	})
	w.server.goingWrites = losing
	w.plannerCarriesOut(t, 0)
	w.requireClosedOnce(t, path, issue)
	if writes.Load() != 2 {
		t.Fatalf("the planner sent %d writes, want a refused one and the last", writes.Load())
	}
}
