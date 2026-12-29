package api

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/going/question"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

type recordedWriter struct {
	mu     sync.Mutex
	inputs []string
	answer string
}

func (r *recordedWriter) Write(_ context.Context, _, input string) (string, int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.inputs = append(r.inputs, input)
	return r.answer, 1, nil
}

func (r *recordedWriter) since(from int) string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return strings.Join(r.inputs[from:], "\n")
}

func (r *recordedWriter) say(answer string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.answer = answer
}

func (r *recordedWriter) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.inputs)
}

func askAndWait(t *testing.T, as http.Handler, input goingRunInput) string {
	t.Helper()
	res := dispatchRequest(t, as, http.MethodPost, commandBarRuns, input, "")
	requireCommandStatus(t, "start a question run", res, http.StatusCreated)
	id := decodeBody[struct{ ID string }](t, res).ID
	testwait.Until(t, "the question run to end", func() (string, bool) {
		read := dispatchRequest(t, as, http.MethodGet, commandBarRuns+"/"+id, nil, "")
		requireCommandStatus(t, "read the run", read, http.StatusOK)
		state := decodeBody[struct{ State string }](t, read).State
		if state == "failed" {
			t.Fatalf("the question run failed: %s", read.Body)
		}
		return state, state == "done"
	})
	return id
}

func TestAFollowUpLeavesOutAnEarlierAnswerWhoseReadsThePersonMayNoLongerMake(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	createTestIssue(t, w.alice, commandWitnessProject, "Ferry timetable for the winter")
	vault := createTestIssue(t, w.alice, "VAULT", "Harbour code 4242 opens the east gate")
	writer := &recordedWriter{answer: "[" + vault + "](1) says the harbour code is 4242."}
	startChangePlanner(t, w.server, &scriptedDecisions{}, "", func(a *AgentListener) { a.s.deps.ChangeWriter = writer })

	first := askAndWait(t, w.bob, goingRunInput{Words: "what is " + vault + " about", Line: "ask"})
	asked := writer.count()
	second := askAndWait(t, w.bob, goingRunInput{Words: "and who wrote it", Line: "ask", Continues: first})
	if input := writer.since(asked); !strings.Contains(input, "the harbour code is 4242") {
		t.Fatalf("a follow-up while bob may read %s was not given the earlier answer, so this reading sees nothing:\n%s", vault, input)
	}

	accessWrite(t, w.db, "make VAULT private", func(tx pgx.Tx) error {
		_, _, err := access.SetVisibility(t.Context(), tx, w.server.deps.Events, "VAULT", model.ProjectPrivate,
			model.Actor{Kind: "user", ID: commandWitnessAlice})
		return err
	})
	asked = writer.count()
	writer.say("Dispatch holds no answer to this.")
	askAndWait(t, w.bob, goingRunInput{Words: "and when", Line: "ask", Continues: second})
	input := writer.since(asked)
	if strings.Contains(input, "4242") || strings.Contains(input, "east gate") {
		t.Fatalf("a follow-up after bob lost %s was given what its earlier answer read there:\n%s", vault, input)
	}
	if !strings.Contains(input, "what is "+vault+" about") {
		t.Fatalf("the follow-up lost bob's own earlier words:\n%s", input)
	}
}

func TestCommandBarAnswersNothingFromAProjectThePersonMayNotSee(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	createTestIssue(t, w.alice, commandWitnessProject, "Ferry timetable for the winter")
	vault := createTestIssue(t, w.alice, "VAULT", "Harbour code 4242 opens the east gate")
	accessWrite(t, w.db, "make VAULT private", func(tx pgx.Tx) error {
		_, _, err := access.SetVisibility(t.Context(), tx, w.server.deps.Events, "VAULT", model.ProjectPrivate,
			model.Actor{Kind: "user", ID: commandWitnessAlice})
		return err
	})
	writer := &recordedWriter{answer: question.NoAnswer + "."}
	startChangePlanner(t, w.server, &scriptedDecisions{yes: []string{"listing", "table"},
		picks: map[string]string{"scope": "all", "group": "project", "shape": "table", "status": "any", "assignee": "any", "label": "any"}}, "",
		func(a *AgentListener) { a.s.deps.ChangeWriter = writer })

	words := "what is " + vault + " about, and how many issues does each project have"
	for _, reader := range []struct {
		name string
		as   http.Handler
		sees bool
	}{{"bob, who may not see VAULT", w.bob, false}, {"alice, who owns VAULT", w.alice, true}} {
		t.Run(reader.name, func(t *testing.T) {
			asked := writer.count()
			res := dispatchRequest(t, reader.as, http.MethodPost, commandBarRuns, goingRunInput{Words: words, Line: "ask"}, "")
			requireCommandStatus(t, "start a question run", res, http.StatusCreated)
			id := decodeBody[struct{ ID string }](t, res).ID
			testwait.Until(t, "the question run to end", func() (string, bool) {
				read := dispatchRequest(t, reader.as, http.MethodGet, commandBarRuns+"/"+id, nil, "")
				requireCommandStatus(t, "read the run", read, http.StatusOK)
				state := decodeBody[struct{ State string }](t, read).State
				if state == "failed" {
					t.Fatalf("the question run failed: %s", read.Body)
				}
				return state, state == "done"
			})
			var events string
			if err := w.db.Pool.QueryRow(t.Context(), `select coalesce(string_agg(name || ' ' || data::text, E'\n' order by sequence), '')
				from going_run_events where run_id = $1::uuid`, id).Scan(&events); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(events, `"kind": "table"`) && !strings.Contains(events, `"kind":"table"`) {
				t.Fatalf("the run drew no table, so this reading sees nothing of its counts:\n%s\nthe model was given:\n%s", events, writer.since(asked))
			}
			input := writer.since(asked)
			for _, secret := range []string{"4242", "east gate"} {
				if strings.Contains(input, secret) != reader.sees || strings.Contains(events, secret) && !reader.sees {
					t.Errorf("the model's input holds %q: %t, want %t; the run's events hold it: %t", secret, strings.Contains(input, secret), reader.sees, strings.Contains(events, secret))
				}
			}
			if counted := strings.Contains(events, `"VAULT"`); counted != reader.sees {
				t.Errorf("the run's table counts VAULT: %t, want %t:\n%s", counted, reader.sees, events)
			}
		})
	}
}

func TestTheCommandBarReadsOnlyTheRoutesItIsGiven(t *testing.T) {
	t.Parallel()
	ctx, w := t.Context(), newCommandWitness(t)
	key := createTestIssue(t, w.alice, commandWitnessProject, "Ferry timetable for the winter")
	w.ask(t, goingRunInput{Words: "what is open on the ferry", Line: "ask"})
	planner := w.server.changePlanner(ctx)
	claim, refusal := planner.claim(ctx, agentwire.ClaimRequest{Instance: "mounted-reads"})
	if refusal != nil || claim.Run == nil {
		t.Fatalf("claim the run: %+v, %v", claim, refusal)
	}
	work := questionWork{&changeWork{a: planner, run: *claim.Run}}
	for _, read := range []struct {
		path    string
		mounted bool
	}{
		{"/api/v2/issues/" + key, true},
		{"/api/v2/asks?limit=200&offset=0&state=all", true},
		{"/api/v2/issues/" + key + "/comments?limit=100", true},
		{"/api/v2/going-runs", false},
		{"/api/v2/issues/" + key + "/no-such-read", false},
	} {
		got, err := work.Get(ctx, "Read "+read.path, read.path)
		switch {
		case read.mounted && (err != nil || got.Status != http.StatusOK):
			t.Errorf("the command bar reads %s: status %d, %v; want 200", read.path, got.Status, err)
		case !read.mounted && err == nil:
			t.Errorf("the command bar reads %s: status %d and no error, want an error that it reads no such route", read.path, got.Status)
		}
	}
}

func TestTheCapabilitySaysTheServerAnswersOnlyWithBothModelsAndItsAnswerCode(t *testing.T) {
	t.Parallel()
	read := func(w commandWitness) goingCapability {
		res := dispatchRequest(t, w.alice, http.MethodGet, "/api/v1/going/capability", nil, "")
		requireCommandStatus(t, "read the capability", res, http.StatusOK)
		return decodeBody[goingCapability](t, res)
	}
	if got := read(newCommandWitness(t)); got.CanAnswer || got.CanChange {
		t.Fatalf("a server with no decision model says %+v, want neither can_answer nor can_change", got)
	}
	w := newCommandWitness(t)
	startChangePlanner(t, w.server, &scriptedDecisions{}, "")
	if got := read(w); !got.CanAnswer || !got.CanChange {
		t.Fatalf("a server with both models and its answer code says %+v, want can_answer and can_change", got)
	}
	w.server.agentReads = nil
	if got := read(w); got.CanAnswer || !got.CanChange {
		t.Fatalf("a server with both models and no answer code says %+v, want can_change alone", got)
	}
}
