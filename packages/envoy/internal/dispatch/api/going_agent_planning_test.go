package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/goingagent"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

func (w commandWitness) plannerLease(t *testing.T, as http.Handler, words string) (*AgentListener, agentwire.ClaimedRun) {
	t.Helper()
	startBarRun(t, as, goingRunInput{Words: words, Line: "ask"})
	_, listener := w.server.agentOf(t.Context())
	t.Cleanup(func() { listener.stopInTest() })
	if _, refusal := listener.hello(t.Context(), agentwire.HelloRequest{Instance: "lease-witness"}); refusal != nil {
		t.Fatalf("say hello: %v", refusal)
	}
	claim, refusal := listener.claim(t.Context(), agentwire.ClaimRequest{Instance: "lease-witness"})
	if refusal != nil || claim.Run == nil {
		t.Fatalf("claim the run: %+v, %v", claim, refusal)
	}
	return listener, *claim.Run
}

func plannerRead(t *testing.T, listener *AgentListener, run agentwire.ClaimedRun, step int, path string) agentwire.CallAnswer {
	t.Helper()
	answer, refusal := listener.call(t.Context(), agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken, Step: step, Call: 1,
		Kind: agentwire.KindRoute, Read: path})
	if refusal != nil || answer.Status != http.StatusOK {
		t.Fatalf("read %s: status %d, %v", path, answer.Status, refusal)
	}
	return answer
}

func plannerModelStep(t *testing.T, listener *AgentListener, run agentwire.ClaimedRun, step int, body string) {
	t.Helper()
	if _, refusal := listener.step(t.Context(), agentwire.StepRequest{Run: run.ID, LeaseToken: run.LeaseToken, Step: step,
		Kind: agentwire.StepModel, Body: json.RawMessage(body), Note: "Noted what was read"}); refusal != nil {
		t.Fatalf("save model step %d: %v", step, refusal)
	}
}

func TestEveryEndCodeOfTheAgentIsOneTheServerHasWordsFor(t *testing.T) {
	t.Parallel()
	if len(goingagent.EndCodes) == 0 {
		t.Fatal("the agent names no end codes, so this test checks nothing")
	}
	for _, code := range goingagent.EndCodes {
		if words, known := goingEndReason(code, "standard"); !known || words == "" {
			t.Errorf("the agent may end a run with %s, but the server has no words for it (%q, known %t), so it refuses that end", code, words, known)
		}
	}
}

func TestAPlannerModelStepIsSavedWithTheSourcesTheRunReadAndNotTheAgentsBody(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	issue := createTestIssue(t, w.alice, commandWitnessProject, "Ferry timetable for the winter")
	listener, run := w.plannerLease(t, w.alice, "what is "+issue+" about")
	plannerRead(t, listener, run, 1, "/api/v2/issues/"+issue)
	plannerModelStep(t, listener, run, 1, `{"made_from":{"project":["SMUGGLED"]},"agent":"the agent's own words"}`)
	var body string
	if err := w.db.Pool.QueryRow(t.Context(), `select body::text from going_run_steps where run_id = $1::uuid and step = 1`, run.ID).Scan(&body); err != nil {
		t.Fatal(err)
	}
	var saved map[string]json.RawMessage
	if err := json.Unmarshal([]byte(body), &saved); err != nil {
		t.Fatalf("the saved step holds %s: %v", body, err)
	}
	var madeFrom map[string][]string
	if err := json.Unmarshal(saved["made_from"], &madeFrom); err != nil {
		t.Fatalf("the saved step's sources are %s: %v", saved["made_from"], err)
	}
	if _, kept := saved["agent"]; kept || strings.Contains(body, "SMUGGLED") || !slices.Contains(madeFrom["project"], commandWitnessProject) {
		t.Fatalf("the model step is saved as %s; want the sources the run read, project %s among them, and nothing of the agent's body", body, commandWitnessProject)
	}
}

func TestAPlannerReadSaysWhetherItsSourcesWaitToBeSaved(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	ferry := createTestIssue(t, w.alice, commandWitnessProject, "Ferry timetable for the winter")
	harbour := createTestIssue(t, w.alice, "HARBOUR", "Repaint the pier")
	listener, run := w.plannerLease(t, w.alice, "what is "+ferry+" about")
	for at, read := range []struct {
		path, before string
		unsaved      bool
	}{
		{"/api/v2/issues/" + ferry, "", true},
		{"/api/v2/issues/" + ferry, "a model step", false},
		{"/api/v2/issues/" + harbour, "", true},
		{"/api/v2/issues/" + harbour, "", true},
		{"/api/v2/issues/" + ferry, "a model step", false},
	} {
		if read.before != "" {
			plannerModelStep(t, listener, run, at+1, `{}`)
		}
		if got := plannerRead(t, listener, run, at+2, read.path).Unsaved; got != read.unsaved {
			t.Fatalf("read %d of %s, after %q, answers unsaved %t; want %t", at+1, read.path, read.before, got, read.unsaved)
		}
	}
}

func TestTheServerHonoursANamedRefusalOnlyOnTheRunsFinalTry(t *testing.T) {
	t.Parallel()
	named := &agentwire.Error{Code: agentwire.CodeCallFailed, Message: "the edit queue is full", Reason: apicode.EditQueueFull.Name()}
	for _, tc := range []struct {
		name        string
		kills       int
		last        bool
		named       *agentwire.Error
		state, told string
	}{
		{"a try marked last on a run another stop would not end", 0, true, named, "approved", ""},
		{"a try not marked last on the run's last stop", 2, false, named, "approved", ""},
		{"a try marked last on the run's last stop", 2, true, named, "failed", "the edit queue is full"},
		{"a try marked last on the run's last stop, with no refusal named before", 2, true, nil, "failed", goingRowUnwrittenWords},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newCommandWitness(t)
			issue := createTestIssue(t, w.alice, commandWitnessProject, "Original ferry work")
			path := w.approveClose(t, issue)
			before := w.issues(t)
			seedExec(t, w.db, "count the run's stops", `update going_runs set kills = $2 where id = $1::uuid`, strings.TrimPrefix(path, commandBarRuns+"/"), tc.kills)
			faulty := http.NewServeMux()
			faulty.HandleFunc("/", func(out http.ResponseWriter, _ *http.Request) {
				WriteJSON(out, http.StatusInternalServerError, errorBody{Code: apicode.InternalError.Name(), Error: "internal server error"})
			})
			w.server.goingWrites = faulty
			_, listener := w.server.agentOf(t.Context())
			claim, refusal := listener.claim(t.Context(), agentwire.ClaimRequest{Instance: plannerWitness})
			if refusal != nil || claim.Run == nil || len(claim.Run.Rows) != 1 {
				t.Fatalf("claim the approved run: %+v, %v", claim.Run, refusal)
			}
			run, row := claim.Run, claim.Run.Rows[0]
			first := 1
			for _, saved := range run.History {
				first = max(first, saved.Step+1)
			}
			_, refusal = listener.call(t.Context(), agentwire.CallRequest{Run: run.ID, LeaseToken: run.LeaseToken, Step: first + row.Row, Call: 1,
				Kind: agentwire.KindRoute, Row: &row.PlanRow, Tool: row.Tool, Arguments: row.Arguments, Last: tc.last, Named: tc.named})
			got := w.readPlan(t, path).Rows[0]
			if got.State != tc.state || got.Reason != tc.told {
				t.Fatalf("after %s the change is %s %q (refusal %v), want %s %q", tc.name, got.State, got.Reason, refusal, tc.state, tc.told)
			}
			if wantRefused := tc.state == "approved"; (refusal != nil && refusal.Code == agentwire.CodeCallFailed) != wantRefused {
				t.Fatalf("after %s the write answers %v; want a refusal the agent may try again: %t", tc.name, refusal, wantRefused)
			}
			w.unchanged(t, before)
		})
	}
}

func TestARenewalRefusesARunWhosePersonLostSightOfASourceItRead(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	createTestIssue(t, w.alice, commandWitnessProject, "Ferry timetable for the winter")
	vault := createTestIssue(t, w.alice, "VAULT", "Harbour code "+harbourCode+" opens the east gate")
	listener, run := w.plannerLease(t, w.bob, "what is "+vault+" about")
	plannerRead(t, listener, run, 1, "/api/v2/issues/"+vault)
	renew := func(wait time.Duration) agentwire.RenewAnswer {
		t.Helper()
		waiting, cancel := context.WithTimeout(t.Context(), wait)
		defer cancel()
		answer, refusal := listener.renew(waiting, agentwire.RenewRequest{Instance: "lease-witness",
			Leases: []agentwire.Lease{{Run: run.ID, LeaseToken: run.LeaseToken}}})
		if refusal != nil && waiting.Err() == nil {
			t.Fatalf("renew the lease: %v", refusal)
		}
		return answer
	}
	if answer := renew(time.Second); len(answer.Refused) != 0 || len(answer.Renewed) != 1 {
		t.Fatalf("while bob sees %s the renewal answers %+v, want the lease renewed", vault, answer)
	}
	w.setVisibility(t, "VAULT", model.ProjectPrivate, commandWitnessAlice)
	refused := testwait.Until(t, "the renewal to refuse the run", func() ([]agentwire.RefusedRun, bool) {
		answer := renew(goingRenewWait)
		return answer.Refused, len(answer.Refused) != 0
	})
	if len(refused) != 1 || refused[0].Run != run.ID || refused[0].Error == nil ||
		refused[0].Error.Code != agentwire.CodeGrantEnded || refused[0].Error.Reason != goingGrantSourceLost {
		t.Fatalf("after bob lost VAULT the renewal refuses %+v, want run %s refused %s for %s", refused, run.ID, agentwire.CodeGrantEnded, goingGrantSourceLost)
	}
}

func TestTheStopsOfARunAgreeThatTheThirdEndsIt(t *testing.T) {
	t.Parallel()
	for _, stop := range []struct {
		name string
		make func(*testing.T, commandWitness, *AgentListener, agentwire.ClaimedRun)
	}{
		{"its turn given back unfinished", func(t *testing.T, _ commandWitness, listener *AgentListener, run agentwire.ClaimedRun) {
			if _, refusal := listener.end(t.Context(), agentwire.EndRequest{Run: run.ID, LeaseToken: run.LeaseToken, State: agentwire.StateUnfinished}); refusal != nil {
				t.Fatalf("give the turn back: %v", refusal)
			}
		}},
		{"a claim after its lease ran out", func(t *testing.T, w commandWitness, listener *AgentListener, run agentwire.ClaimedRun) {
			w.expireLease(t, run.ID)
			claiming, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			if _, refusal := listener.claim(claiming, agentwire.ClaimRequest{Instance: "lease-witness-again"}); refusal != nil {
				t.Fatalf("claim again: %v", refusal)
			}
		}},
		{"its agent crashed", func(t *testing.T, _ commandWitness, listener *AgentListener, _ agentwire.ClaimedRun) {
			if _, err := listener.AgentExited(t.Context(), false); err != nil {
				t.Fatalf("the agent exits: %v", err)
			}
		}},
	} {
		for kills := range 3 {
			t.Run(fmt.Sprintf("%s after %d stops", stop.name, kills), func(t *testing.T) {
				t.Parallel()
				w := newCommandWitness(t)
				listener, run := w.plannerLease(t, w.alice, "what changed this week")
				seedExec(t, w.db, "count the run's stops", `update going_runs set kills = $2 where id = $1::uuid`, run.ID, kills)
				ends, err := goingrun.ReleaseUnfinishedEnds(t.Context(), w.db.Pool, run.ID)
				if err != nil {
					t.Fatal(err)
				}
				stop.make(t, w, listener, run)
				var state string
				if err := w.db.Pool.QueryRow(t.Context(), `select state from going_runs where id = $1::uuid`, run.ID).Scan(&state); err != nil {
					t.Fatal(err)
				}
				if ended := goingrun.Ended(state); ended != ends || ends != (kills == 2) {
					t.Fatalf("after %d stops, %s leaves the run %s, and giving it back says it ends the run: %t; want the run ended on the third stop alone",
						kills, stop.name, state, ends)
				}
			})
		}
	}
}
