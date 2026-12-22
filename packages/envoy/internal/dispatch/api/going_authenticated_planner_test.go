package api

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/going/goingtest"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func TestJ1AuthenticatedPlannerSelfAssignment(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	issue := j1UnassignedIssue(t, w)
	before := w.issues(t)
	judged := j1AssignmentDecider(t, w.server, issue)
	listener, roots, tokenFile, _, _ := newWorkerTLSFixture(t, w.server, nil)
	client := newWorkerTLSClient(t, listener.Addr().String(), workerTLSName, tokenFile, roots)
	prose := goingtest.NewModel(t, goingtest.Reply{Text: "Assign the issue to unrelated@example.com."})
	stopWorker := s7Start(t, client, prose)
	defer stopWorker()

	// Hold the issue, words, and judgments fixed while changing the signer.
	logins := make(map[string]bool, 2)
	for _, person := range []struct {
		name string
		http.Handler
	}{{"alice", w.alice}, {"bob", w.bob}} {
		who := dispatchRequest(t, person, http.MethodGet, "/api/v1/whoami", nil, "")
		requireCommandStatus(t, "identify signed-in person", who, http.StatusOK)
		actor := decodeBody[whoamiUser](t, who)
		if actor.Login == "" || actor.Kind != "user" || logins[actor.Login] {
			t.Fatalf("expected a distinct signed-in person: %s", who.Body)
		}
		logins[actor.Login] = true
		for _, pronoun := range []string{"me", "myself"} {
			t.Run(person.name+"/"+pronoun, func(t *testing.T) {
				callsBefore := judged.Load()
				input := goingRunInput{Words: "Assign " + issue + " to " + pronoun + ".", Line: agentwire.LineDo}
				id := s7CreatedRun(t, dispatchRequest(t, person, http.MethodPost, commandBarRuns, input, ""))
				run := j1AwaitPlanOrEnd(t, w, id, actor.Login)
				j1RequireUnassigned(t, w, issue)
				w.unchanged(t, before)
				if run.State != agentwire.StateWaiting {
					t.Fatalf("authenticated Do run ended in %q (reason %v) without a waiting self-assignment plan", run.State, deref(run.StopReason))
				}
				if judged.Load() <= callsBefore || len(prose.Requests()) != 0 {
					t.Fatal("a self-assignment draft must come from typed judgments, not prose or a shortcut")
				}
				res := dispatchRequest(t, person, http.MethodGet, commandBarRuns+"/"+id+"/plan", nil, "")
				requireCommandStatus(t, "read stored self-assignment draft", res, http.StatusOK)
				plan := decodeBody[goingplan.Plan](t, res)
				if plan.Run != id || plan.State != agentwire.StateWaiting || len(plan.Rows) != 1 {
					t.Fatalf("expected one waiting row for the run: %s", res.Body)
				}
				row := plan.Rows[0]
				var args map[string]string
				want := map[string]string{"issue": issue, "assignee": actor.Login}
				if err := json.Unmarshal(row.Arguments, &args); err != nil || !maps.Equal(args, want) ||
					row.Tool != "dispatch_issue_update" || row.State != agentwire.StateWaiting || len(row.Needs) != 0 {
					t.Fatalf("wanted only the signed-in person's assignee %v, got %s", want, res.Body)
				}
			})
		}
	}
}

func TestJ1AuthenticatedPlannerRefusesLostSigner(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	issue := j1UnassignedIssue(t, w)
	before := w.issues(t)
	judged := j1AssignmentDecider(t, w.server, issue)
	input := goingRunInput{Words: "Assign " + issue + " to myself.", Line: agentwire.LineDo}
	unsigned := dispatchRequest(t, w.handler, http.MethodPost, commandBarRuns, input, "")
	if unsigned.Code != http.StatusUnauthorized && unsigned.Code != http.StatusForbidden {
		t.Fatalf("unsigned Do returned HTTP %d: %s", unsigned.Code, unsigned.Body)
	}
	id := s7CreatedRun(t, dispatchRequest(t, w.alice, http.MethodPost, commandBarRuns, input, ""))
	listener, roots, tokenFile, _, _ := newWorkerTLSFixture(t, w.server, nil)
	client := newWorkerTLSClient(t, listener.Addr().String(), workerTLSName, tokenFile, roots)
	claim := s7Claim(t, client, id, "j1-lost-signer")
	decision := agentwire.CallRequest{Run: id, LeaseToken: claim.LeaseToken, Kind: agentwire.KindDecision,
		Decision: &agentwire.DecisionRequest{State: commandJSON(t, map[string]string{"words": input.Words}),
			Questions: map[string]agentloop.Question{"kind:issue": {Type: "noul"}}}}
	live, err := client.Call(t.Context(), decision)
	if err != nil || live.Decision == nil || live.Decision.Answers["kind:issue"].Noul != .99 || judged.Load() != 1 {
		t.Fatalf("live signed lease did not reach the typed decision: %+v, %v", live, err)
	}
	sessions := peoplestore.NewPgSessionStore(w.db.Pool)
	if err := sessions.RevokeSessions(t.Context(), commandWitnessAlice); err != nil {
		t.Fatal(err)
	}
	lost, err := client.Call(t.Context(), decision)
	var refusal *agentwire.Error
	if !errors.As(err, &refusal) || refusal.Code != agentwire.CodeGrantEnded || refusal.Reason != goingGrantSessionEnded ||
		lost.Decision != nil || judged.Load() != 1 {
		t.Fatalf("signed-out person still authorized a decision under the same lease: %+v, %v", lost, err)
	}
	j1RequireUnassigned(t, w, issue)
	e4RequirePlanCounts(t, w.db, id, e4PlanCounts{})
	w.unchanged(t, before)
}

func j1UnassignedIssue(t *testing.T, w commandWitness) string {
	t.Helper()
	project := dispatchRequest(t, w.alice, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": commandWitnessProject, "name": commandWitnessProject,
	}, "")
	requireCommandStatus(t, "create project", project, http.StatusCreated)
	created := dispatchRequest(t, w.alice, http.MethodPost, "/api/v2/issues", map[string]any{
		"project": commandWitnessProject, "title": "Ferry timetable", "unassigned": true,
	}, "")
	requireCommandStatus(t, "create unassigned issue", created, http.StatusCreated)
	issue := decodeBody[struct{ Key string }](t, created).Key
	j1RequireUnassigned(t, w, issue)
	return issue
}

func j1RequireUnassigned(t *testing.T, w commandWitness, issue string) {
	t.Helper()
	var assignee *string
	if err := w.db.Pool.QueryRow(t.Context(), `select assignee from issues where key = $1`, issue).Scan(&assignee); err != nil {
		t.Fatal(err)
	}
	if assignee != nil {
		t.Fatalf("issue %s is already assigned to %q without approval", issue, *assignee)
	}
}

func j1AwaitPlanOrEnd(t *testing.T, w commandWitness, id, login string) goingrun.Run {
	t.Helper()
	ctx, stop := context.WithTimeout(t.Context(), 12*time.Second)
	defer stop()
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	for {
		run, err := goingrun.Read(ctx, w.db.Pool, id, login)
		if err != nil {
			t.Fatal(err)
		}
		if run.State == agentwire.StateWaiting || goingrun.Ended(run.State) {
			return run
		}
		select {
		case <-tick.C:
		case <-ctx.Done():
			t.Fatalf("Do run never parked a plan or ended; last state %q", run.State)
		}
	}
}

func j1AssignmentDecider(t *testing.T, served *server, issue string) *atomic.Int32 {
	t.Helper()
	var calls atomic.Int32
	endpoint := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var request struct {
			Questions map[string]agentloop.Question `json:"questions"`
		}
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			t.Errorf("read typed questions: %v", err)
			http.Error(w, "invalid decision input", http.StatusBadRequest)
			return
		}
		answers := make(map[string]any, len(request.Questions))
		for name, q := range request.Questions {
			switch {
			case q.Type == "choice" && name == "target:"+issue:
				answers[name] = agentloop.Decision{Type: "choice", Choice: issue, Confidence: .99,
					Probabilities: map[string]float64{issue: .99, "no-match": .01}}
			case q.Type == "noul":
				var probability float64
				switch name {
				case "kind:issue", "operation:dispatch_issue_update:assignee", "scope:named", "complete":
					probability = .99
				case "operation:dispatch_issue", "operation:dispatch_issue_update", "operation:dispatch_issue_update:status", "operation:dispatch_issue_update:priority":
				default:
					t.Errorf("unexpected typed judgment %q", name)
					http.Error(w, "unexpected judgment", http.StatusBadRequest)
					return
				}
				answers[name] = map[string]any{"type": "noul", "noul": probability}
			default:
				t.Errorf("the model must not choose a login: unexpected question %q of type %q", name, q.Type)
				http.Error(w, "unexpected judgment", http.StatusBadRequest)
				return
			}
		}
		if err := json.NewEncoder(w).Encode(map[string]any{"model": "typed-test", "answers": answers,
			"usage": map[string]int{"input_tokens": 12, "output_tokens": 3}}); err != nil {
			t.Errorf("write typed judgments: %v", err)
		}
	}))
	testcleanup.Add(t, endpoint.Close)
	served.deps.Decider = &Decider{timeout: time.Second, model: agentloop.Model{ID: "typed-test", Endpoint: agentloop.Endpoint{
		Kind: agentloop.SystemOne, BaseURL: endpoint.URL, Token: func(context.Context) (string, error) { return "fixture", nil },
	}}}
	return &calls
}
