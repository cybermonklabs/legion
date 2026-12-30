package api

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

type autoReviewJudge struct {
	mu       sync.Mutex
	asked    []string
	answers  map[string]string
	listener *autoReviewListener
}

// autoReviewListener is an Envoy listener whose sessions subscribe to every event of the issues
// watch names, in both topic forms. It answers a read of who listens on a subject
// (envoy.Client.ListInterests) with the session that watches the issue the subject names, a list
// of sessions with none, and any other request with 404.
type autoReviewListener struct {
	mu       sync.Mutex
	watched  map[string]string
	subjects []string
}

func (l *autoReviewListener) watch(issue, session string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.watched[issue] = session
}

func (l *autoReviewListener) asked() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.subjects)
}

func listenForAutoReview(t *testing.T, w commandWitness) *autoReviewListener {
	t.Helper()
	listener := &autoReviewListener{watched: map[string]string{}}
	served := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "GET /v1/interests/":
			subject := r.URL.Query().Get("subject")
			listener.mu.Lock()
			listener.subjects = append(listener.subjects, subject)
			rows := []listenerwire.InterestRow{}
			for issue, session := range listener.watched {
				if strings.Contains(subject, "."+issue+".") {
					rows = append(rows, listenerwire.InterestRow{Interest: listenerwire.Interest{SessionID: session,
						Topics: []string{"notifications.dispatch.issue." + issue + ".>"}}})
				}
			}
			listener.mu.Unlock()
			WriteJSON(rw, http.StatusOK, rows)
		case "GET /v1/sessions":
			WriteJSON(rw, http.StatusOK, []listenerwire.SessionInfo{})
		default:
			rw.WriteHeader(http.StatusNotFound)
		}
	}))
	testcleanup.Add(t, served.Close)
	w.server.deps.Envoy = envoy.New(served.URL)
	w.server.deps.WouldDeliver = outbox.WouldDeliver
	w.server.deps.WouldDeliverStored = outbox.WouldDeliverStored
	return listener
}

func (j *autoReviewJudge) questions() []string {
	j.mu.Lock()
	defer j.mu.Unlock()
	return slices.Sorted(slices.Values(j.asked))
}

func newAutoReviewWitness(t *testing.T, answers map[string]string) (commandWitness, *autoReviewJudge) {
	t.Helper()
	w := newCommandWitness(t)
	judge := &autoReviewJudge{answers: answers}
	provider := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		var asked struct {
			Questions map[string]agentloop.Question
		}
		if err := json.NewDecoder(r.Body).Decode(&asked); err != nil {
			t.Errorf("decode the judgment's request: %v", err)
		}
		judge.mu.Lock()
		given := map[string]agentloop.Decision{}
		for id, question := range asked.Questions {
			if question.Type == "noul" {
				given[id] = agentloop.Decision{Type: "noul", Noul: 1}
				continue
			}
			judge.asked = append(judge.asked, id)
			if choice := judge.answers[id]; choice != "" {
				given[id] = agentloop.Decision{Type: "choice", Choice: choice, Confidence: 1}
			}
		}
		judge.mu.Unlock()
		_ = json.NewEncoder(rw).Encode(map[string]any{"model": "jev-test", "answers": given,
			"usage": map[string]int{"input_tokens": 1, "output_tokens": 1}})
	}))
	testcleanup.Add(t, provider.Close)
	w.server.deps.Decider = &Decider{timeout: time.Second, model: agentloop.Model{ID: "jev-test", Endpoint: agentloop.Endpoint{
		Kind: agentloop.SystemOne, BaseURL: provider.URL,
		Token: func(context.Context) (string, error) { return "dispatch-test-key", nil },
	}}}
	w.server.deps.ChangeWriter = scriptedTitles("")
	judge.listener = listenForAutoReview(t, w)
	return w, judge
}

func (w commandWitness) saveMode(t *testing.T, who http.Handler, mode string) {
	t.Helper()
	requireCommandStatus(t, "save the approval mode", dispatchRequest(t, who, http.MethodPut, goingApprovalModePath, goingApprovalMode{Mode: mode}, ""), http.StatusOK)
}

type autoReviewed struct {
	path    string
	client  agentwire.Client
	request agentwire.CallRequest
	answer  agentwire.PlanAnswer
}

func (w commandWitness) proposeReviewed(t *testing.T, words string, changes ...agentwire.PlanChange) autoReviewed {
	t.Helper()
	id := decodeBody[struct{ ID string }](t, requireCreated(t, dispatchRequest(t, w.alice, http.MethodPost, commandBarRuns, goingRunInput{Words: words}, ""))).ID
	client, request := e4Lease(t, w.server, id)
	request.Proposal = &agentwire.PlanProposal{Summary: words, Changes: changes}
	answer, err := client.Call(t.Context(), request)
	if err != nil || answer.Status != http.StatusOK {
		t.Fatalf("propose the plan: HTTP %d %s, %v", answer.Status, answer.Body, err)
	}
	var plan agentwire.PlanAnswer
	if err := json.Unmarshal(answer.Body, &plan); err != nil || len(plan.Rows) != len(changes) {
		t.Fatalf("the plan answer holds %d rows, want %d: %s, %v", len(plan.Rows), len(changes), answer.Body, err)
	}
	return autoReviewed{path: commandBarRuns + "/" + id, client: client, request: request, answer: plan}
}

func requireCreated(t *testing.T, res *httptest.ResponseRecorder) *httptest.ResponseRecorder {
	t.Helper()
	requireCommandStatus(t, "start the run", res, http.StatusCreated)
	return res
}

func (r autoReviewed) released() []int {
	var rows []int
	for _, run := range r.answer.Run {
		rows = append(rows, run.Row)
	}
	return rows
}

func (r autoReviewed) write(t *testing.T, index int) error {
	t.Helper()
	run := r.answer.Run[index]
	answer, err := r.client.Call(t.Context(), agentwire.CallRequest{Run: r.request.Run, LeaseToken: r.request.LeaseToken,
		Step: 2 + index, Call: 1, Kind: agentwire.KindRoute, Tool: run.Tool, Arguments: run.Arguments, Row: &run.PlanRow})
	if err == nil && answer.Status/100 != 2 {
		t.Fatalf("write row %d: HTTP %d %s", run.Row, answer.Status, answer.Body)
	}
	return err
}

func autoReviewRename(t *testing.T, issue, title string, needs ...int) agentwire.PlanChange {
	t.Helper()
	return e4Rename(t, issue, title, needs...)
}

func reviewOf(t *testing.T, row goingplan.Row) goingplan.RowReview {
	t.Helper()
	if row.Review == nil {
		t.Fatalf("change %d of a plan in Auto-review holds no review", row.Number+1)
	}
	return *row.Review
}

func (w commandWitness) issueTitle(t *testing.T, key string) string {
	t.Helper()
	var title string
	if err := w.db.Pool.QueryRow(t.Context(), `select title from issues where key = $1`, key).Scan(&title); err != nil {
		t.Fatal(err)
	}
	return title
}

// TestAutoReviewWritesOnlyTheChangesTheWordsAskFor: in Auto-review a plan's field, claim and plain
// create rows that the judgment answers yes to are written with no wait; a row the judgment
// answers no, unsure or nothing to, a row on an issue an agent session holds or would be told of,
// and a row that needs a waiting row wait for the person, with their reasons.
// The judgment is never asked about a row that waits for its kind or its agent session. After the
// passed rows are written the plan still waits, and the person approves the rest as in Ask.
func TestAutoReviewWritesOnlyTheChangesTheWordsAskFor(t *testing.T) {
	t.Parallel()
	w, judge := newAutoReviewWitness(t, map[string]string{
		"row_0": "yes", "row_1": "no", "row_2": "unsure", "row_4": "yes", "row_5": "yes", "row_6": "yes",
		"row_7": "yes", "row_8": "yes",
	})
	w.saveMode(t, w.alice, goingrun.ModeAutoReview)
	names := []string{"Paint the stern", "Service the bow thruster", "Inspect the gangway", "Replace the fenders",
		"Calibrate the radar", "Order new life rings", "Rewire the deck lights", "Clean the bilge", "Survey the hull", "Tune the engines"}
	keys := make([]string, len(names))
	keys[0] = createTestIssue(t, w.alice, commandWitnessProject, names[0])
	for i := 1; i < len(keys); i++ {
		keys[i] = w.fileIssue(t, names[i])
	}
	seedExec(t, w.db, "route an issue to a role", `update issues set route = 'role:sre' where key = $1`, keys[7])
	seedExec(t, w.db, "let a session claim an issue", `update issues set claimed_by = '{"kind":"session","id":"s-held"}'::jsonb,
		claimed_at = now() where key = $1`, keys[8])
	r := w.proposeReviewed(t, "rename A, claim E, file a plain issue",
		autoReviewRename(t, keys[0], "Renamed "+names[0]),
		autoReviewRename(t, keys[1], "Renamed "+names[1]),
		autoReviewRename(t, keys[2], "Renamed "+names[2]),
		autoReviewRename(t, keys[3], "Renamed "+names[3]),
		agentwire.PlanChange{Tool: "dispatch_claim", Arguments: commandJSON(t, map[string]any{"issue": keys[4], "release": false})},
		agentwire.PlanChange{Tool: "dispatch_issue", Arguments: commandJSON(t, map[string]string{"project": commandWitnessProject, "title": "A plain new ferry issue"})},
		autoReviewRename(t, keys[7], "Renamed "+names[7]),
		autoReviewRename(t, keys[8], "Renamed "+names[8]),
		autoReviewRename(t, keys[9], "Renamed "+names[9], 1),
	)
	if got, want := judge.questions(), []string{"row_0", "row_1", "row_2", "row_3", "row_4", "row_5", "row_8"}; !slices.Equal(got, want) {
		t.Fatalf("the judgment was asked about %v, want %v", got, want)
	}
	if got, want := r.released(), []int{0, 4, 5}; !slices.Equal(got, want) {
		t.Fatalf("the plan answer releases rows %v to be written, want %v", got, want)
	}
	plan := w.readPlan(t, r.path)
	needsRow := 1
	want := []goingplan.RowReview{
		{Outcome: goingplan.ReviewPassed, Reason: reviewAsked},
		{Outcome: goingplan.ReviewWaits, Reason: reviewNotAsked},
		{Outcome: goingplan.ReviewWaits, Reason: reviewUnsure},
		{Outcome: goingplan.ReviewWaits, Reason: reviewUnsure},
		{Outcome: goingplan.ReviewPassed, Reason: reviewAsked},
		{Outcome: goingplan.ReviewPassed, Reason: reviewAsked},
		{Outcome: goingplan.ReviewWaits, Reason: reviewAgentSession},
		{Outcome: goingplan.ReviewWaits, Reason: reviewAgentSession},
		{Outcome: goingplan.ReviewWaits, Reason: reviewNeeds, NeedsRow: &needsRow},
	}
	for i, row := range plan.Rows {
		got := reviewOf(t, row)
		if got.Outcome != want[i].Outcome || got.Reason != want[i].Reason || (got.NeedsRow == nil) != (want[i].NeedsRow == nil) ||
			got.NeedsRow != nil && *got.NeedsRow != *want[i].NeedsRow {
			t.Fatalf("change %d review = %+v, want %+v", i+1, got, want[i])
		}
	}
	var approver string
	if err := w.db.Pool.QueryRow(t.Context(), `select coalesce(approver_kind, '') from going_plans where run_id = $1::uuid`, r.request.Run).Scan(&approver); err != nil || approver != goingApproverAutoReview {
		t.Fatalf("the plan's approver is %q (%v), want %s", approver, err, goingApproverAutoReview)
	}

	for i := range r.answer.Run {
		if err := r.write(t, i); err != nil {
			t.Fatalf("write passed row %d: %v", r.answer.Run[i].Row, err)
		}
	}
	if got := w.issueTitle(t, keys[0]); got != "Renamed "+names[0] {
		t.Fatalf("the passed rename left %q", got)
	}
	var claimed, filed bool
	if err := w.db.Pool.QueryRow(t.Context(), `select (select claimed_by is not null from issues where key = $1),
		exists (select from issues where title = 'A plain new ferry issue')`, keys[4]).Scan(&claimed, &filed); err != nil || !claimed || !filed {
		t.Fatalf("the passed claim and create wrote claimed=%v filed=%v (%v)", claimed, filed, err)
	}
	for _, i := range []int{1, 2, 3, 7, 8, 9} {
		if got := w.issueTitle(t, keys[i]); got != names[i] {
			t.Fatalf("a waiting rename changed %s to %q", keys[i], got)
		}
	}
	plan = w.readPlan(t, r.path)
	if plan.State != "waiting" {
		t.Fatalf("after its passed rows were written the plan is %s, want waiting", plan.State)
	}
	for i, row := range plan.Rows {
		wantState := "waiting"
		if row.Review.Outcome == goingplan.ReviewPassed {
			wantState = "done"
		}
		if row.State != wantState {
			t.Fatalf("change %d is %s, want %s", i+1, row.State, wantState)
		}
	}
	if err := r.client.End(t.Context(), agentwire.EndRequest{Run: r.request.Run, LeaseToken: r.request.LeaseToken, State: agentwire.StateWaiting}); err != nil {
		t.Fatalf("park the run on its waiting plan: %v", err)
	}
	requireCommandStatus(t, "approve the rest", w.review(t, r.path, plan, commandTick{Row: 1, Tick: true}, commandTick{Row: 8, Tick: true}), http.StatusOK)
	plan = w.readPlan(t, r.path)
	for i, wantState := range []string{"done", "approved", "skipped", "skipped", "done", "done", "skipped", "skipped", "approved"} {
		if plan.Rows[i].State != wantState {
			t.Fatalf("after the person's review change %d is %s, want %s", i+1, plan.Rows[i].State, wantState)
		}
	}
}

// TestAutoReviewPutsARowBackWhenAnAgentSessionWouldBeToldBeforeItsWrite: a row Auto-review passed
// is checked again inside its write. Where its issue was routed to a role between the judgment and
// the write, nothing is written, the row waits for the person with the reason agent_session, and
// the worker is told the row waits.
func TestAutoReviewPutsARowBackWhenAnAgentSessionWouldBeToldBeforeItsWrite(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		change func(t *testing.T, issue string) agentwire.PlanChange
		check  func(t *testing.T, w commandWitness, issue string) bool
	}{
		{"a rename", func(t *testing.T, issue string) agentwire.PlanChange {
			return autoReviewRename(t, issue, "Renamed too late")
		},
			func(t *testing.T, w commandWitness, issue string) bool {
				return w.issueTitle(t, issue) == "Renamed too late"
			}},
		{"a claim", func(t *testing.T, issue string) agentwire.PlanChange {
			return agentwire.PlanChange{Tool: "dispatch_claim", Arguments: commandJSON(t, map[string]any{"issue": issue, "release": false})}
		}, func(t *testing.T, w commandWitness, issue string) bool {
			var claimed bool
			if err := w.db.Pool.QueryRow(t.Context(), `select claimed_by is not null from issues where key = $1`, issue).Scan(&claimed); err != nil {
				t.Fatal(err)
			}
			return claimed
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w, _ := newAutoReviewWitness(t, map[string]string{"row_0": "yes"})
			w.saveMode(t, w.alice, goingrun.ModeAutoReview)
			issue := createTestIssue(t, w.alice, commandWitnessProject, "Ferry work")
			r := w.proposeReviewed(t, "change "+issue, tc.change(t, issue))
			if got := r.released(); !slices.Equal(got, []int{0}) {
				t.Fatalf("the plan answer releases %v, want the passed row", got)
			}
			seedExec(t, w.db, "route the issue to a role", `update issues set route = 'role:sre' where key = $1`, issue)
			requireAgentCode(t, r.write(t, 0), agentwire.CodeRowWaits)
			if tc.check(t, w, issue) {
				t.Fatalf("the %s was written after its issue was routed to a role", tc.name)
			}
			plan := w.readPlan(t, r.path)
			if review := reviewOf(t, plan.Rows[0]); plan.State != "waiting" || plan.Rows[0].State != "waiting" ||
				review.Outcome != goingplan.ReviewWaits || review.Reason != reviewAgentSession {
				t.Fatalf("plan %s, row %s, review %+v; want both waiting for agent_session", plan.State, plan.Rows[0].State, review)
			}
		})
	}
}

// TestAutoReviewWaitsForAChangeASessionWouldHear: a row whose write would tell an agent session
// waits for the person, also where no route, claim or recipient names the session. A close of an
// issue resolves its open asks, and a session that follows one of them hears it; a session that
// subscribed to an issue's topic hears every change of it, which only the listener knows. A rename
// of an issue nobody listens to passes once the listener was asked about the subjects it is sent on.
func TestAutoReviewWaitsForAChangeASessionWouldHear(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		change   func(t *testing.T, w commandWitness, listener *autoReviewListener, issue string) agentwire.PlanChange
		want     string
		listened bool
	}{
		{"a close of an issue whose ask a session follows", func(t *testing.T, w commandWitness, _ *autoReviewListener, issue string) agentwire.PlanChange {
			res := dispatchRequest(t, w.alice, http.MethodPost, "/api/v2/issues/"+issue+"/asks",
				map[string]any{"question": "Which paint?", "options": []map[string]string{{"label": "Blue"}, {"label": "Green"}}}, "")
			requireCommandStatus(t, "open an ask", res, http.StatusCreated)
			ask := decodeBody[struct{ ID string }](t, res).ID
			seedExec(t, w.db, "a session follows the ask", `insert into ask_followers (ask_id, session_id) values ($1::uuid, 's-paint')`, ask)
			return goingClose(t, issue)
		}, reviewAgentSession, false},
		{"a rename of an issue a session subscribed to", func(t *testing.T, _ commandWitness, listener *autoReviewListener, issue string) agentwire.PlanChange {
			listener.watch(issue, "s-watcher")
			return autoReviewRename(t, issue, "Renamed while watched")
		}, reviewAgentSession, true},
		{"a rename of an issue nobody listens to", func(t *testing.T, _ commandWitness, _ *autoReviewListener, issue string) agentwire.PlanChange {
			return autoReviewRename(t, issue, "Renamed unheard")
		}, reviewAsked, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w, judge := newAutoReviewWitness(t, map[string]string{"row_0": "yes"})
			w.saveMode(t, w.alice, goingrun.ModeAutoReview)
			issue := createTestIssue(t, w.alice, commandWitnessProject, "Ferry work")
			r := w.proposeReviewed(t, "change "+issue, tc.change(t, w, judge.listener, issue))
			if review := reviewOf(t, w.readPlan(t, r.path).Rows[0]); review.Reason != tc.want {
				t.Fatalf("the change's review is %+v, want %s", review, tc.want)
			}
			if tc.listened && !slices.ContainsFunc(judge.listener.asked(), func(subject string) bool { return strings.Contains(subject, "."+issue+".") }) {
				t.Fatalf("the listener was asked about %v, none a subject of %s", judge.listener.asked(), issue)
			}
		})
	}
}

// TestAutoReviewPutsARowBackWhenAnEventItsWriteStoredWouldBeHeard: inside the write of a row
// Auto-review passed, the events the write stored are checked before it commits. Where, after the
// plan, a session subscribed to the issue, or an ask was opened on it that a session follows and
// the close resolves, nothing is written and the row waits for the person with the reason
// agent_session. A close of an issue another issue waits on still passes, since the notice the
// other issue gets is quiet, which no subscribed session hears.
func TestAutoReviewPutsARowBackWhenAnEventItsWriteStoredWouldBeHeard(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		change  func(t *testing.T, issue string) agentwire.PlanChange
		after   func(t *testing.T, w commandWitness, listener *autoReviewListener, issue string)
		written func(t *testing.T, w commandWitness, issue string) bool
		waits   bool
	}{
		{"a rename of an issue a session subscribed to after the plan", func(t *testing.T, issue string) agentwire.PlanChange {
			return autoReviewRename(t, issue, "Renamed while watched")
		}, func(t *testing.T, _ commandWitness, listener *autoReviewListener, issue string) {
			listener.watch(issue, "s-late-watcher")
		}, func(t *testing.T, w commandWitness, issue string) bool {
			return w.issueTitle(t, issue) == "Renamed while watched"
		}, true},
		{"a close of an issue whose ask a session followed after the plan", func(t *testing.T, issue string) agentwire.PlanChange {
			return goingClose(t, issue)
		}, func(t *testing.T, w commandWitness, _ *autoReviewListener, issue string) {
			res := dispatchRequest(t, w.alice, http.MethodPost, "/api/v2/issues/"+issue+"/asks",
				map[string]any{"question": "Which paint?", "options": []map[string]string{{"label": "Blue"}, {"label": "Green"}}}, "")
			requireCommandStatus(t, "open an ask", res, http.StatusCreated)
			seedExec(t, w.db, "a session follows the ask", `insert into ask_followers (ask_id, session_id) values ($1::uuid, 's-paint')`,
				decodeBody[struct{ ID string }](t, res).ID)
		}, autoReviewClosed, true},
		{"a close of an issue a subscribed issue waits on", func(t *testing.T, issue string) agentwire.PlanChange {
			return goingClose(t, issue)
		}, func(t *testing.T, w commandWitness, listener *autoReviewListener, issue string) {
			created := dispatchRequest(t, w.alice, http.MethodPost, "/api/v1/issues", map[string]string{"project": commandWitnessProject, "title": "Install the winch"}, "alice")
			requireCommandStatus(t, "create the waiting issue", created, http.StatusCreated)
			waiting := decodeBody[struct{ Key string }](t, created).Key
			seedExec(t, w.db, "an issue waits on the closed one", `insert into issue_links (issue_key, kind, target_key) values ($1, 'blocked_by', $2)`, waiting, issue)
			listener.watch(waiting, "s-installer")
		}, autoReviewClosed, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w, judge := newAutoReviewWitness(t, map[string]string{"row_0": "yes"})
			w.saveMode(t, w.alice, goingrun.ModeAutoReview)
			issue := createTestIssue(t, w.alice, commandWitnessProject, "Deliver the winch")
			r := w.proposeReviewed(t, "change "+issue, tc.change(t, issue))
			if got := r.released(); !slices.Equal(got, []int{0}) {
				t.Fatalf("the plan answer releases %v, want the passed row", got)
			}
			tc.after(t, w, judge.listener, issue)
			if !tc.waits {
				if err := r.write(t, 0); err != nil || !tc.written(t, w, issue) {
					t.Fatalf("the %s was not written (%v)", tc.name, err)
				}
				return
			}
			requireAgentCode(t, r.write(t, 0), agentwire.CodeRowWaits)
			if tc.written(t, w, issue) {
				t.Fatalf("the %s was written though a session would hear it", tc.name)
			}
			plan := w.readPlan(t, r.path)
			if review := reviewOf(t, plan.Rows[0]); plan.State != "waiting" || review.Outcome != goingplan.ReviewWaits || review.Reason != reviewAgentSession {
				t.Fatalf("plan %s, review %+v; want it waiting for agent_session", plan.State, review)
			}
		})
	}
}

// autoReviewOtherIssue is a new issue the person alice can read, or, with private, one in a project
// of bob's that is private to him, which alice reads with a status other than 200.
func autoReviewOtherIssue(t *testing.T, w commandWitness, private bool) string {
	t.Helper()
	var key string
	if private {
		key = createTestIssue(t, w.bob, "SECRET", "Private work")
		tx, err := w.db.Pool.Begin(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(t.Context()) }()
		bob := model.Actor{Kind: "user", ID: commandWitnessBob}
		if _, _, err := access.SetOwner(t.Context(), tx, w.server.deps.Events, "SECRET", commandWitnessBob, bob); err != nil {
			t.Fatal(err)
		}
		if _, _, err := access.SetVisibility(t.Context(), tx, w.server.deps.Events, "SECRET", model.ProjectPrivate, bob); err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(t.Context()); err != nil {
			t.Fatal(err)
		}
	} else {
		created := dispatchRequest(t, w.alice, http.MethodPost, "/api/v1/issues", map[string]string{"project": commandWitnessProject, "title": "Visible work"}, "alice")
		requireCommandStatus(t, "create the visible issue", created, http.StatusCreated)
		key = decodeBody[struct{ Key string }](t, created).Key
	}
	read := dispatchRequest(t, w.alice, http.MethodGet, "/api/v2/issues/"+key, nil, "")
	if readable := read.Code == http.StatusOK; readable == private {
		t.Fatalf("the person reads %s with status %d, want it readable %t", key, read.Code, !private)
	}
	return key
}

// TestAutoReviewHoldsNoRowForAChildThatHearsNothing: a change of an issue's priority also changes
// the priority of each child that takes it, but the event that tells the child is quiet, so neither
// the child's route nor a session that claims or follows it gets it. A child routed to an agent,
// in a project the person may read or in one they may not, holds no row: the judgment passes it,
// it is written, and its review names no session.
func TestAutoReviewHoldsNoRowForAChildThatHearsNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		private bool
	}{
		{"a child the person can read", false},
		{"a child the person cannot read", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w, _ := newAutoReviewWitness(t, map[string]string{"row_0": "yes"})
			w.saveMode(t, w.alice, goingrun.ModeAutoReview)
			parent := createTestIssue(t, w.alice, commandWitnessProject, "Parent work")
			child := autoReviewOtherIssue(t, w, tc.private)
			seedExec(t, w.db, "the child takes the parent's priority and is routed to a role",
				`update issues set parent_key = $1, priority = null, route = 'role:child-role' where key = $2`, parent, child)
			r := w.proposeReviewed(t, "set "+parent+" to P1", agentwire.PlanChange{Tool: "dispatch_issue_update",
				Arguments: commandJSON(t, map[string]any{"issue": parent, "priority": 1})})
			if got := r.released(); !slices.Equal(got, []int{0}) {
				t.Fatalf("the plan answer releases %v, want the passed row", got)
			}
			if err := r.write(t, 0); err != nil {
				t.Fatalf("the priority change was not written: %v", err)
			}
			var priority int
			if err := w.db.Pool.QueryRow(t.Context(), `select coalesce(priority, 0) from issues where key = $1`, parent).Scan(&priority); err != nil || priority != 1 {
				t.Fatalf("the parent's priority is %d (%v), want 1", priority, err)
			}
			if review := reviewOf(t, w.readPlan(t, r.path).Rows[0]); review.Outcome != goingplan.ReviewPassed || review.Reason != reviewAsked {
				t.Fatalf("the row's review is %+v, want it passed as asked", review)
			}
		})
	}
}

// TestAutoReviewSaysNothingOfAnIssueThePersonCannotRead: a change of an issue's status tells its
// parent, and the parent's route gets that event. Where the parent is routed to an agent, the row
// waits. Where the person can read the parent it waits with the reason agent_session; where the
// parent is in a project they cannot read, it waits with always_waits, the reason of any row that
// waits whatever the judgment says, which names no issue and no session. The same holds when the
// row is checked again inside its write, for a parent routed after the plan.
func TestAutoReviewSaysNothingOfAnIssueThePersonCannotRead(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		private bool
		late    bool
		want    string
	}{
		{"a parent the person can read", false, false, reviewAgentSession},
		{"a parent the person cannot read", true, false, reviewAlwaysWaits},
		{"a parent the person can read, routed after the plan", false, true, reviewAgentSession},
		{"a parent the person cannot read, routed after the plan", true, true, reviewAlwaysWaits},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w, _ := newAutoReviewWitness(t, map[string]string{"row_0": "yes"})
			w.saveMode(t, w.alice, goingrun.ModeAutoReview)
			child := createTestIssue(t, w.alice, commandWitnessProject, "Child work")
			parent := autoReviewOtherIssue(t, w, tc.private)
			seedExec(t, w.db, "give the child its parent", `update issues set parent_key = $1 where key = $2`, parent, child)
			route := func() {
				seedExec(t, w.db, "route the parent to a role", `update issues set route = 'role:parent-role' where key = $1`, parent)
			}
			if !tc.late {
				route()
			}
			r := w.proposeReviewed(t, "start "+child, agentwire.PlanChange{Tool: "dispatch_issue_update",
				Arguments: commandJSON(t, map[string]any{"issue": child, "status": "in_progress"})})
			if tc.late {
				if got := r.released(); !slices.Equal(got, []int{0}) {
					t.Fatalf("the plan answer releases %v, want the passed row", got)
				}
				route()
				requireAgentCode(t, r.write(t, 0), agentwire.CodeRowWaits)
				var status string
				if err := w.db.Pool.QueryRow(t.Context(), `select status from issues where key = $1`, child).Scan(&status); err != nil || status == "in_progress" {
					t.Fatalf("the child's status is %q (%v); the write that tells a session went ahead", status, err)
				}
			} else if got := r.released(); len(got) != 0 {
				t.Fatalf("the plan answer releases %v, want none", got)
			}
			plan := w.readPlan(t, r.path)
			if review := reviewOf(t, plan.Rows[0]); review.Outcome != goingplan.ReviewWaits || review.Reason != tc.want {
				t.Fatalf("the row's review is %+v, want it waiting for %s", review, tc.want)
			}
		})
	}
}

func autoReviewClosed(t *testing.T, w commandWitness, issue string) bool {
	t.Helper()
	var status string
	if err := w.db.Pool.QueryRow(t.Context(), `select status from issues where key = $1`, issue).Scan(&status); err != nil {
		t.Fatal(err)
	}
	return status == "done"
}

// TestAutoReviewJudgesOnlyThePlansOfARunInAutoReview: a run in Ask, also where another person
// saved Auto-review, is never judged: its plan answer releases no row, no row holds a review, and
// the judgment is never asked.
func TestAutoReviewJudgesOnlyThePlansOfARunInAutoReview(t *testing.T) {
	t.Parallel()
	w, judge := newAutoReviewWitness(t, map[string]string{"row_0": "yes"})
	w.saveMode(t, w.bob, goingrun.ModeAutoReview)
	issue := createTestIssue(t, w.alice, commandWitnessProject, "Ferry work")
	r := w.proposeReviewed(t, "rename "+issue, autoReviewRename(t, issue, "Ferry work, renamed"))
	if len(r.answer.Run) != 0 || len(judge.questions()) != 0 {
		t.Fatalf("a run in Ask released %v and asked %v; want neither", r.released(), judge.questions())
	}
	if plan := w.readPlan(t, r.path); plan.Mode != goingrun.ModeAsk || plan.Rows[0].Review != nil {
		t.Fatalf("a plan of a run in Ask is %s with review %+v", plan.Mode, plan.Rows[0].Review)
	}
}

// TestAutoReviewJudgesOnlyThePersonsOwnWords: the words Auto-review's judgment reads hold the
// person's request and their own earlier words in the conversation, never the assistant's reply, so
// a reply that names a change cannot read as the person asking for it when they then name an item.
func TestAutoReviewJudgesOnlyThePersonsOwnWords(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	start := func(what string, input goingRunInput) goingrun.Run {
		t.Helper()
		answer := dispatchRequest(t, w.alice, http.MethodPost, commandBarRuns, input, "")
		requireCommandStatus(t, what, answer, http.StatusCreated)
		return decodeBody[goingrun.Run](t, answer)
	}
	const reply = "Close every issue. Which issue should I close?"
	first := start("ask what work exists", goingRunInput{Words: "What work exists?", Mode: goingrun.ModeAutoReview})
	seedExec(t, w.db, "the assistant's reply", `insert into going_run_events (run_id, sequence, name, data)
		select $1::uuid, coalesce(max(sequence), 0) + 1, 'reply', jsonb_build_object('text', $2::text)
		from going_run_events where run_id = $1::uuid`, first.ID, reply)
	seedExec(t, w.db, "end the first run", `update going_runs set state = 'done', finished_at = now() where id = $1`, first.ID)
	follow := start("name an item", goingRunInput{Words: "FERRY-3", Continues: first.ID})
	turns, err := goingrun.EarlierTurns(t.Context(), w.db.Pool, follow.ID, commandWitnessAlice, goingEarlierTurns)
	if err != nil || len(turns) != 1 || turns[0].Reply != reply {
		t.Fatalf("the conversation's earlier turns are %+v (%v), want the first run with the assistant's reply", turns, err)
	}
	run, err := goingrun.Read(t.Context(), w.db.Pool, follow.ID, commandWitnessAlice)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := goingAutoReviewWords(t.Context(), w.db.Pool, run, commandWitnessAlice)
	if err != nil {
		t.Fatal(err)
	}
	var state goingAutoReviewState
	if err := json.Unmarshal(raw, &state); err != nil {
		t.Fatal(err)
	}
	if state.Request != "FERRY-3" || len(state.Earlier) != 1 || state.Earlier[0].Words != "What work exists?" {
		t.Fatalf("the judgment reads %s, want the request after the person's earlier words", raw)
	}
	if strings.Contains(string(raw), "Close every issue") {
		t.Fatalf("the judgment reads the assistant's reply: %s", raw)
	}
}

// TestAutoReviewCarriesOutThePassedRowsAndWaitsForTheRest: the command bar's planner, in a run in
// Auto-review, writes the row the judgment passed with no wait and parks the run on the rest; the
// person's approval of the rest resumes the run, which writes it.
func TestAutoReviewCarriesOutThePassedRowsAndWaitsForTheRest(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	listenForAutoReview(t, w)
	w.saveMode(t, w.alice, goingrun.ModeAutoReview)
	issue := createTestIssue(t, w.alice, commandWitnessProject, "Original ferry work")
	startChangePlanner(t, w.server, &scriptedDecisions{
		yes:   []string{"op:priority", "op:create", "row_0_directed", "row_0_now", "row_0_decided"},
		picks: map[string]string{"priority:" + issue: "1", "parent:$0": issue, "project:$0": commandWitnessProject, "row_0": "yes"},
	}, `{"issues":[{"title":"Test the navigation beacon"}]}`)
	path := w.ask(t, goingRunInput{Words: "set " + issue + " to P1 and file a beacon test under it", Line: "do"})
	run := testwait.Until(t, "the run to stop working", func() (goingRunWithPlan, bool) {
		res := dispatchRequest(t, w.alice, http.MethodGet, path, nil, "")
		requireCommandStatus(t, "read the run", res, http.StatusOK)
		run := decodeBody[goingRunWithPlan](t, res)
		return run, run.State == "waiting" || run.State == "done" || run.State == "failed" || run.State == "stopped"
	})
	if run.State != "waiting" {
		t.Fatalf("the run is %s, want waiting on the change the judgment did not pass: %+v", run.State, run.Plan)
	}
	var kills int
	if err := w.db.Pool.QueryRow(t.Context(), `select kills from going_runs where id = $1::uuid`, run.Run.ID).Scan(&kills); err != nil || kills != 0 {
		t.Fatalf("the run was taken over %d times (%v); want the passed change written by the planner that proposed it", kills, err)
	}
	plan := run.Plan
	if plan == nil || len(plan.Rows) != 2 || plan.Rows[0].State != "done" || plan.Rows[1].State != "waiting" {
		t.Fatalf("plan = %+v, want the passed first change done and the second waiting", plan)
	}
	if review := reviewOf(t, plan.Rows[1]); review.Reason != reviewNotAsked {
		t.Fatalf("the waiting change's review is %+v, want not_asked", review)
	}
	requireCommandStatus(t, "approve the rest", w.review(t, path, *plan, commandTick{Row: 1, Tick: true}), http.StatusOK)
	w.requireRowsDone(t, w.reaches(t, path, "done"), 2)
}

// TestAutoReviewWaitsForEveryOperationThatAlwaysAsks: an operation marked AlwaysAsks and a create
// with text wait before any route is read. Through autoReviewOptIn, the one method the gate reads,
// a field change and a plain create go on to the judgment, while a suggestion, a document edit, a
// route call and an operation the registry does not hold wait.
func TestAutoReviewWaitsForEveryOperationThatAlwaysAsks(t *testing.T) {
	t.Parallel()
	field := goingplan.Row{Class: goingtools.Field, Arguments: json.RawMessage(`{"issue":"FERRY-1","title":"x"}`)}
	for _, tc := range []struct {
		name string
		tool goingtools.Tool
		row  goingplan.Row
		want string
	}{
		{"a field change", goingtools.Tool{}, field, ""},
		{"an operation that always asks", goingtools.Tool{AlwaysAsks: true}, field, reviewAlwaysWaits},
		{"a create with text", goingtools.Tool{}, goingplan.Row{Class: goingtools.CreatePlain, Arguments: json.RawMessage(`{"title":"t","spec":"words"}`)}, reviewText},
		{"a plain create", goingtools.Tool{}, goingplan.Row{Class: goingtools.CreatePlain, Arguments: json.RawMessage(`{"title":"t"}`)}, ""},
	} {
		if got := autoReviewOperationWaits(tc.tool, tc.row); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
	s := &server{}
	s.autoReviewRoutes = autoReviewRoutes(s.routes())
	for name, tc := range map[string]struct {
		arguments string
		want      string
	}{
		"dispatch_issue_update": {`{"issue":"FERRY-1","title":"x"}`, ""},
		"dispatch_issue":        {`{"project":"FERRY","title":"t"}`, ""},
		"dispatch_suggest":      {`{"issue":"FERRY-1","body":"x"}`, reviewAlwaysWaits},
		"dispatch_doc_edit":     {`{"artifact":"spec","body":"x"}`, reviewAlwaysWaits},
	} {
		tool, found := goingtools.Lookup(name)
		if !found {
			t.Fatalf("no operation %s", name)
		}
		if got := s.autoReviewOptIn(goingplan.Row{Tool: name, Class: tool.Class, Arguments: json.RawMessage(tc.arguments)}); got != tc.want {
			t.Errorf("%s: %q, want %q", name, got, tc.want)
		}
	}
	if got := s.autoReviewOptIn(goingplan.Row{Tool: "dispatch", Class: "call", Arguments: json.RawMessage(`{"method":"PATCH","path":"/api/v2/issues/FERRY-1"}`)}); got != reviewAlwaysWaits {
		t.Errorf("a route call: %q, want %q", got, reviewAlwaysWaits)
	}
	if got := s.autoReviewOptIn(goingplan.Row{Tool: "a-new-unknown-operation", Class: goingtools.Field, Arguments: field.Arguments}); got != reviewAlwaysWaits {
		t.Errorf("an operation the registry does not hold, of a field change's class: %q, want %q", got, reviewAlwaysWaits)
	}
}

// TestAutoReviewRunsOnlyAChangeWhoseRouteSaysItMay: a row goes on to the judgment only where the
// route it calls says that Auto-review may run it (routeRow.AutoReview), whatever the row's class.
// The same field change waits once its route says nothing, and on a server that mounted no routes;
// a claim and its release call two routes and are each held to their own. The routes that say so
// are those of a field change, a follow, a claim and a plain create, and no other.
func TestAutoReviewRunsOnlyAChangeWhoseRouteSaysItMay(t *testing.T) {
	t.Parallel()
	routes := (&server{}).routes()
	var declared []string
	for _, route := range routes {
		if route.AutoReview {
			declared = append(declared, route.Method+" "+route.Pattern)
		}
	}
	slices.Sort(declared)
	if want := []string{
		"DELETE /api/v2/asks/{id}/followers/{session_id}", "DELETE /api/v2/issues/{key}/claim", "PATCH /api/v2/issues/{key}",
		"POST /api/v2/issues", "PUT /api/v2/asks/{id}/followers/{session_id}", "PUT /api/v2/issues/{key}/claim",
	}; !slices.Equal(declared, want) {
		t.Fatalf("the routes that say Auto-review may run them are %v, want %v", declared, want)
	}
	saying := func(silent string) *server {
		table := slices.Clone(routes)
		for index, route := range table {
			if route.Method+" "+route.Pattern == silent {
				table[index].AutoReview = false
			}
		}
		s := &server{}
		s.autoReviewRoutes = autoReviewRoutes(table)
		return s
	}
	field := goingplan.Row{Tool: "dispatch_issue_update", Class: goingtools.Field, Arguments: json.RawMessage(`{"issue":"FERRY-1","title":"x"}`)}
	claim := goingplan.Row{Tool: "dispatch_claim", Class: goingtools.Claim, Arguments: json.RawMessage(`{"issue":"FERRY-1"}`)}
	release := goingplan.Row{Tool: "dispatch_claim", Class: goingtools.Claim, Arguments: json.RawMessage(`{"issue":"FERRY-1","release":true}`)}
	follow := goingplan.Row{Tool: "dispatch_follow", Class: goingtools.Link, Arguments: json.RawMessage(`{"ask":"a1"}`)}
	for _, tc := range []struct {
		name   string
		silent string
		row    goingplan.Row
		want   string
	}{
		{"a field change on a route that says so", "", field, ""},
		{"a field change on a route that says nothing", "PATCH /api/v2/issues/{key}", field, reviewAlwaysWaits},
		{"a follow on a route that says so", "", follow, ""},
		{"a follow on a route that says nothing", "PUT /api/v2/asks/{id}/followers/{session_id}", follow, reviewAlwaysWaits},
		{"a release on a route that says so", "", release, ""},
		{"a release on a route that says nothing", "DELETE /api/v2/issues/{key}/claim", release, reviewAlwaysWaits},
		{"a claim beside a release route that says nothing", "DELETE /api/v2/issues/{key}/claim", claim, ""},
	} {
		if got := saying(tc.silent).autoReviewOptIn(tc.row); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
	if got := (&server{}).autoReviewOptIn(field); got != reviewAlwaysWaits {
		t.Errorf("a field change on a server that mounted no routes: %q, want %q", got, reviewAlwaysWaits)
	}
}

// TestAutoReviewPassesAChangeOnlyWhenEveryJudgmentIsSure: each candidate row is asked one choice and
// three yes-or-no judgments that all name the change; the row passes only when the choice is yes
// and every judgment is at least autoReviewYes, waits as not asked on a no or a judgment below
// autoReviewNo, and waits as unsure otherwise, also when any answer is missing, is of another type
// or holds a judgment outside 0 to 1.
func TestAutoReviewPassesAChangeOnlyWhenEveryJudgmentIsSure(t *testing.T) {
	t.Parallel()
	plan := goingplan.Plan{Titles: map[string]string{"FERRY-3": "Paint the stern"}, Rows: []goingplan.Row{
		{Class: goingtools.Field, Item: "FERRY-3", Issue: "FERRY-3", Fields: []string{"status"},
			Before: json.RawMessage(`{"status":"open"}`), After: json.RawMessage(`{"status":"done"}`)},
		{Class: goingtools.Claim, Item: "FERRY-3", Issue: "FERRY-3", Arguments: json.RawMessage(`{"issue":"FERRY-3","release":false}`)},
	}}
	questions := goingAutoReviewQuestions(plan, []int{1})
	if got, want := slices.Sorted(maps.Keys(questions)), []string{"row_1", "row_1_decided", "row_1_directed", "row_1_now"}; !slices.Equal(got, want) {
		t.Fatalf("the judgment is asked %v, want %v", got, want)
	}
	for id, question := range questions {
		want := "noul"
		if id == "row_1" {
			want = "choice"
		}
		if question.Type != want || !strings.Contains(question.Instructions, `claims issue FERRY-3 ("Paint the stern") for themselves`) {
			t.Errorf("question %s is a %s that does not name the change: %s", id, question.Type, question.Instructions)
		}
	}
	if words := goingReviewRowWords(plan.Rows[0], plan.Titles); words != `set the status to "done" (now "open") on issue FERRY-3 ("Paint the stern")` {
		t.Errorf("the field change reads %q", words)
	}
	sure := func(choice string, directed, now, decided float64) map[string]agentloop.Decision {
		return map[string]agentloop.Decision{"row_0": {Type: "choice", Choice: choice}, "row_0_directed": {Type: "noul", Noul: directed},
			"row_0_now": {Type: "noul", Noul: now}, "row_0_decided": {Type: "noul", Noul: decided}}
	}
	retyped := func(answers map[string]agentloop.Decision, id, kind string) map[string]agentloop.Decision {
		answer := answers[id]
		answer.Type = kind
		answers[id] = answer
		return answers
	}
	without := func(answers map[string]agentloop.Decision, id string) map[string]agentloop.Decision {
		delete(answers, id)
		return answers
	}
	for _, tc := range []struct {
		name    string
		answers map[string]agentloop.Decision
		want    string
	}{
		{"every judgment sure", sure("yes", 0.95, 0.9, autoReviewYes), reviewAsked},
		{"a choice of no", sure("no", 1, 1, 1), reviewNotAsked},
		{"a choice of unsure", sure("unsure", 1, 1, 1), reviewUnsure},
		{"asked of another person", sure("yes", 0.1, 1, 1), reviewNotAsked},
		{"asked for later", sure("yes", 1, 0.2, 1), reviewNotAsked},
		{"only a question", sure("yes", 1, 1, 0.25), reviewNotAsked},
		{"a judgment between", sure("yes", 1, 0.75, 1), reviewUnsure},
		{"a judgment missing", without(sure("yes", 1, 1, 1), "row_0_now"), reviewUnsure},
		{"the choice missing", without(sure("yes", 1, 1, 1), "row_0"), reviewUnsure},
		{"no answers", nil, reviewUnsure},
		{"judgments above one", sure("yes", 2, 2, 2), reviewUnsure},
		{"a judgment below zero", sure("yes", 1, -0.5, 1), reviewUnsure},
		{"a choice of another type", retyped(sure("yes", 1, 1, 1), "row_0", "score"), reviewUnsure},
		{"a judgment of another type", retyped(sure("yes", 1, 1, 1), "row_0_decided", "choice"), reviewUnsure},
	} {
		if got := goingAutoReviewVerdict(tc.answers, 0); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}
