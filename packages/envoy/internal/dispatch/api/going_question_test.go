package api

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/going/question"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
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

func TestAQuestionThatSaysMeIsAskedForThePersonWhoAsks(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	createTestIssue(t, w.alice, commandWitnessProject, "Ferry timetable for the winter")
	writer := &recordedWriter{answer: "Dispatch holds no answer to this."}
	startChangePlanner(t, w.server, &scriptedDecisions{}, "", func(a *AgentListener) { a.s.deps.ChangeWriter = writer })
	askAndWait(t, w.bob, goingRunInput{Words: "what is assigned to me", Line: "ask"})
	if input := writer.since(0); !strings.Contains(input, "The person asking is "+commandWitnessBob) {
		t.Fatalf("the writer was not told who asks:\n%s", input)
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

const commandBarLines = "/api/v2/going-lines"

func TestTheFirstLineIsWhatTheTypedDecisionsReadInTheWords(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	script := startChangePlanner(t, w.server, &scriptedDecisions{}, "")
	change, file := map[string]string{question.WritesID: question.WritesOther}, map[string]string{question.WritesID: question.WritesNewIssue}
	for _, row := range []struct {
		words string
		yes   []string
		picks map[string]string
		line  string
	}{
		{"csv export", nil, nil, question.LineSearch},
		{"how many open bugs are there", []string{question.AsksID}, nil, question.LineAsk},
		{"close FERRY-1", []string{question.InstructsID}, change, question.LineDo},
		{"close button sticks", nil, change, question.LineSearch},
		{"the ramp sticks in frost, make it a bug", []string{question.InstructsID}, file, question.LineFile},
		{"how many ramp bugs are open? file one for the frost", []string{question.InstructsID, question.AsksID}, file, question.LineDo},
		{"why is FERRY-1 late, and close it", []string{question.InstructsID, question.AsksID}, change, question.LineDo},
		{"FERRY-1", []string{question.InstructsID, question.AsksID}, change, question.LineSearch},
	} {
		script.Store(&scriptedDecisions{yes: row.yes, picks: row.picks})
		res := dispatchRequest(t, w.alice, http.MethodPost, commandBarLines, goingLineInput{Words: row.words,
			Context: &goingContextInput{Project: commandWitnessProject}}, "")
		requireCommandStatus(t, "read the first line", res, http.StatusOK)
		if got := decodeBody[goingLine](t, res); got.Line != row.line || !got.Decided {
			t.Errorf("%q gives the line %+v, want %s, decided", row.words, got, row.line)
		}
	}
}

func TestTheFirstLineAsksTheDecisionModelWithThePageTheBarSends(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	states := make(chan map[string]string, 1)
	provider := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		var asked struct {
			State     map[string]string             `json:"state"`
			Questions map[string]agentloop.Question `json:"questions"`
		}
		if err := json.NewDecoder(r.Body).Decode(&asked); err != nil {
			return
		}
		if _, reads := asked.Questions[question.WritesID]; reads {
			select {
			case states <- asked.State:
			default:
			}
		}
		_ = json.NewEncoder(rw).Encode(map[string]any{"model": "jev-test", "usage": map[string]int{"input_tokens": 1, "output_tokens": 1},
			"answers": map[string]agentloop.Decision{question.WritesID: {Type: "choice", Choice: question.WritesNothing, Confidence: 1},
				question.InstructsID: {Type: "noul"}, question.AsksID: {Type: "noul"}}})
	}))
	testcleanup.Add(t, provider.Close)
	w.server.deps.Decider = &Decider{timeout: time.Second, model: agentloop.Model{ID: "jev-test", Endpoint: agentloop.Endpoint{
		Kind: agentloop.SystemOne, BaseURL: provider.URL,
		Token: func(context.Context) (string, error) { return "dispatch-test-key", nil },
	}}}
	page := &goingContextInput{Path: "/issues/FERRY-1/artifacts/spec-md", Project: commandWitnessProject, Issue: "FERRY-1", Block: "b-r3"}
	res := dispatchRequest(t, w.alice, http.MethodPost, commandBarLines, goingLineInput{Words: "resolve this thread", Context: page}, "")
	requireCommandStatus(t, "read the first line", res, http.StatusOK)
	wanted := map[string]string{"request": "resolve this thread", "page": "the document spec-md of issue FERRY-1, with its block b-r3 selected"}
	select {
	case got := <-states:
		if !maps.Equal(got, wanted) {
			t.Fatalf("the decision model was asked with the state %v, want %v: the words and the page with its block", got, wanted)
		}
	default:
		t.Fatal("the line was named without asking the decision model")
	}
}

func TestTheFirstLineIsAskWhenTheDecisionsGiveNoAnswerIn500Milliseconds(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	ended := make(chan struct{})
	silent := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-ended:
		}
	}))
	testcleanup.Add(t, func() {
		close(ended)
		silent.Close()
	})
	w.server.deps.Decider = &Decider{timeout: time.Minute, model: agentloop.Model{ID: "jev-test", Endpoint: agentloop.Endpoint{
		Kind: agentloop.SystemOne, BaseURL: silent.URL,
		Token: func(context.Context) (string, error) { return "dispatch-test-key", nil },
	}}}
	started := time.Now()
	res := dispatchRequest(t, w.alice, http.MethodPost, commandBarLines, goingLineInput{Words: "close FERRY-1"}, "")
	requireCommandStatus(t, "read the first line", res, http.StatusOK)
	if got, took := decodeBody[goingLine](t, res), time.Since(started); got.Line != question.LineAsk || got.Decided || took < 500*time.Millisecond || took > 2*time.Second {
		t.Fatalf("a decision model that never answers gives %+v after %s, want ask, not decided, once 500 ms are over and well within 2s", got, took)
	}
}

func lineAndChoice(t *testing.T, w commandWitness, answer func(questions map[string]agentloop.Question) map[string]agentloop.Decision, hold func(map[string]agentloop.Question) bool) *sync.Map {
	t.Helper()
	ended := make(chan struct{})
	pages := &sync.Map{}
	provider := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		var asked struct {
			State     map[string]string             `json:"state"`
			Questions map[string]agentloop.Question `json:"questions"`
		}
		if err := json.NewDecoder(r.Body).Decode(&asked); err != nil {
			return
		}
		if _, chooses := asked.Questions["group"]; chooses {
			pages.Store("choice", asked.State["page"])
		}
		if hold != nil && hold(asked.Questions) {
			select {
			case <-r.Context().Done():
			case <-ended:
			}
			return
		}
		_ = json.NewEncoder(rw).Encode(map[string]any{"model": "jev-test", "usage": map[string]int{"input_tokens": 1, "output_tokens": 1},
			"answers": answer(asked.Questions)})
		if _, reads := asked.Questions[question.WritesID]; reads {
			pages.Store("read", time.Now())
		}
	}))
	testcleanup.Add(t, func() {
		close(ended)
		provider.Close()
	})
	w.server.deps.Decider = &Decider{timeout: time.Minute, model: agentloop.Model{ID: "jev-test", Endpoint: agentloop.Endpoint{
		Kind: agentloop.SystemOne, BaseURL: provider.URL,
		Token: func(context.Context) (string, error) { return "dispatch-test-key", nil },
	}}}
	return pages
}

func lineAnswers(writes string) map[string]agentloop.Decision {
	return map[string]agentloop.Decision{question.WritesID: {Type: "choice", Choice: writes, Confidence: 1},
		question.InstructsID: {Type: "noul", Noul: 1, Confidence: 1}, question.AsksID: {Type: "noul", Confidence: 1}}
}

func threeWritesChosenTwo(questions map[string]agentloop.Question) map[string]agentloop.Decision {
	return writesChosen("3", "PATCH /api/v2/issues/{key}")(questions)
}

func writesChosen(count, first string) func(map[string]agentloop.Question) map[string]agentloop.Decision {
	pick := func(choice string) agentloop.Decision {
		return agentloop.Decision{Type: "choice", Choice: choice, Confidence: 1, Probabilities: map[string]float64{choice: 0.9}}
	}
	yes, no := agentloop.Decision{Type: "noul", Noul: 1, Confidence: 1}, agentloop.Decision{Type: "noul", Confidence: 1}
	return func(questions map[string]agentloop.Question) map[string]agentloop.Decision {
		switch {
		case questions[question.WritesID].Type != "":
			return lineAnswers(question.WritesOther)
		case questions["group"].Type != "":
			answers := map[string]agentloop.Decision{}
			for id := range questions {
				answers[id] = no
			}
			answers["group"], answers["instructs"], answers["several"], answers["count"] = pick("issues"), yes, yes, pick(count)
			return answers
		case questions["next"].Type != "":
			return map[string]agentloop.Decision{"route": pick(first), "next": pick("asks")}
		case questions["more"].Type != "":
			return map[string]agentloop.Decision{"more": pick("none")}
		}
		return map[string]agentloop.Decision{"route": pick("PUT /api/v2/asks/{id}/state state=resolved")}
	}
}

func TestADoLineNamesEveryWriteChosenInTheOrderChosen(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	pages := lineAndChoice(t, w, threeWritesChosenTwo, nil)
	res := dispatchRequest(t, w.alice, http.MethodPost, commandBarLines, goingLineInput{Words: "set FERRY-1 to P1, resolve its ask and claim it",
		Context: &goingContextInput{Project: commandWitnessProject, Issue: "FERRY-1", Path: "/issues/FERRY-1"}}, "")
	if page, _ := pages.Load("choice"); page != (going.Page{Path: "/issues/FERRY-1", Project: commandWitnessProject, Issue: "FERRY-1"}).Words() {
		t.Errorf("the choice was asked on the page %v, want the page the bar sent", page)
	}
	requireCommandStatus(t, "read the first line", res, http.StatusOK)
	got := decodeBody[goingLine](t, res)
	want := []goingLineChange{{Operation: "PATCH /api/v2/issues/{key}", Says: "Change an issue"},
		{Operation: "PUT /api/v2/asks/{id}/state state=resolved", Says: "Move an ask to a state, state resolved"}}
	if got.Line != question.LineDo || !got.Decided || !slices.Equal(got.Changes, want) || !got.Planner || got.More != 1 {
		t.Fatalf("three writes of which two were chosen give %+v; want a do line that names the two, in the order chosen, and goes to the planner", got)
	}
	if body := res.Body.String(); !strings.Contains(body, `"changes":[{"operation":"PATCH /api/v2/issues/{key}","says":"Change an issue"}`) || !strings.Contains(body, `"planner":true,"more":1`) {
		t.Errorf("the body is %s; want changes and planner as the page reads them", body)
	}
}

func TestADoLineCountsMoreChangesOnlyWhenItGoesToThePlanner(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, count, first string
		changes            int
	}{
		{"two writes chosen where one was counted", "1", "PATCH /api/v2/issues/{key}", 2},
		{"three writes counted and none chosen", "3", "none", 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newCommandWitness(t)
			lineAndChoice(t, w, writesChosen(row.count, row.first), nil)
			res := dispatchRequest(t, w.alice, http.MethodPost, commandBarLines, goingLineInput{Words: "set FERRY-1 to P1 and resolve its ask",
				Context: &goingContextInput{Project: commandWitnessProject, Issue: "FERRY-1", Path: "/issues/FERRY-1"}}, "")
			requireCommandStatus(t, "read the first line", res, http.StatusOK)
			got := decodeBody[goingLine](t, res)
			if got.Line != question.LineDo || len(got.Changes) != row.changes || got.Planner || got.More != 0 || strings.Contains(res.Body.String(), `"more"`) {
				t.Fatalf("%s gives %+v (%s); want a do line that names %d changes, with no planner and no more", row.name, got, res.Body, row.changes)
			}
		})
	}
}

func TestALineThatNamesNoChangeDoesNotWaitForTheChoice(t *testing.T) {
	t.Parallel()
	choosing := func(questions map[string]agentloop.Question) bool { return questions[question.WritesID].Type == "" }
	for _, row := range []struct {
		writes, line string
		waits        bool
	}{{question.WritesNothing, question.LineSearch, false}, {question.WritesOther, question.LineDo, true}} {
		w := newCommandWitness(t)
		pages := lineAndChoice(t, w, func(map[string]agentloop.Question) map[string]agentloop.Decision { return lineAnswers(row.writes) }, choosing)
		started := time.Now()
		res := dispatchRequest(t, w.alice, http.MethodPost, commandBarLines, goingLineInput{Words: "close FERRY-1"}, "")
		done := time.Now()
		requireCommandStatus(t, "read the first line", res, http.StatusOK)
		got := decodeBody[goingLine](t, res)
		if got.Line != row.line || len(got.Changes) != 0 || got.Planner {
			t.Errorf("a choice that never comes gives %+v; want the line %s with no change named", got, row.line)
		}
		read, ok := pages.Load("read")
		if !ok {
			t.Fatalf("the %s line was answered without its reading", row.line)
		}
		took, after := done.Sub(started), done.Sub(read.(time.Time))
		if row.waits && (took < goingChangesTime || took > goingLineTime+time.Second) || !row.waits && after >= goingChangesTime/2 {
			t.Errorf("the %s line answered after %s, %s after its reading; want a do line to wait for the choice's 450 ms and another line to answer once it is read",
				row.line, took, after)
		}
	}
}

func TestOperationSaysTheFirstClauseOfItsDescriptionAndItsArm(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		operation goingapi.Operation
		says      string
	}{
		{goingapi.Operation{Description: "Change an issue, a bearer naming its session in actor: title."}, "Change an issue"},
		{goingapi.Operation{Description: "Release the issue's claim (the caller's own). It answers 204."}, "Release the issue's claim"},
		{goingapi.Operation{Description: "Move an ask to a state; its body by state.", Picks: map[string]any{"state": "resolved"}}, "Move an ask to a state, state resolved"},
		{goingapi.Operation{Description: "Sync v1.2 of a project: now"}, "Sync v1.2 of a project"},
	} {
		if got := operationSays(row.operation); got != row.says {
			t.Errorf("operationSays(%q) = %q; want %q", row.operation.Description, got, row.says)
		}
	}
}

func TestWordsThatAskAndChangeAreAnsweredBeforeThePlan(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	issue := createTestIssue(t, w.alice, commandWitnessProject, "Ferry ramp sticks in frost")
	writer := &recordedWriter{answer: "[" + issue + "](1) waits for a spare part."}
	startChangePlanner(t, w.server, &scriptedDecisions{yes: []string{"asks", "op:status"}, picks: map[string]string{"status:" + issue: "done"}},
		"", func(a *AgentListener) { a.s.deps.ChangeWriter = writer })
	path := w.ask(t, goingRunInput{Words: "why is " + issue + " still open, and close it", Line: "do"})
	if run := w.reaches(t, path, "waiting"); run.Plan == nil || len(run.Plan.Rows) != 1 {
		t.Fatalf("the run waits with %+v, want a plan of one row", run.Plan)
	}
	if got, want := w.replies(t, path), "["+issue+"](dispatch://"+issue+") waits for a spare part."; got != want {
		t.Fatalf("the run replied %q before its plan, want the answer %q", got, want)
	}
	var then string
	if err := w.db.Pool.QueryRow(t.Context(), `select coalesce(data->>'then', '') from going_run_events
		where run_id = $1::uuid and name = 'reply'`, strings.TrimPrefix(path, commandBarRuns+"/")).Scan(&then); err != nil || then != question.ThenPlan {
		t.Fatalf("the reply says then %q (%v), want %q", then, err, question.ThenPlan)
	}
}

func TestAnAnswerBeforeAPlanIsNotWrittenAgainAfterARestart(t *testing.T) {
	t.Parallel()
	ctx, w := t.Context(), newCommandWitness(t)
	issue := createTestIssue(t, w.alice, commandWitnessProject, "Ferry ramp sticks in frost")
	path := w.ask(t, goingRunInput{Words: "why is " + issue + " still open, and close it", Line: "do"})
	planner := w.server.changePlanner(ctx)
	claim, refusal := planner.claim(ctx, agentwire.ClaimRequest{Instance: "before-restart"})
	if refusal != nil || claim.Run == nil {
		t.Fatalf("claim the run: %+v, %v", claim, refusal)
	}
	if err := (&changeWork{a: planner, run: *claim.Run}).show(ctx, "Replied", goingReplyFrame,
		map[string]string{"text": "Answered before the restart.", "then": question.ThenPlan}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.db.Pool.Exec(ctx, `update going_runs set lease_ends_at = now() - interval '1 second' where id = $1`, claim.Run.ID); err != nil {
		t.Fatal(err)
	}
	writer := &recordedWriter{answer: "Answered again."}
	startChangePlanner(t, w.server, &scriptedDecisions{yes: []string{"asks", "op:status"}, picks: map[string]string{"status:" + issue: "done"}},
		"", func(a *AgentListener) { a.s.deps.ChangeWriter = writer })
	if run := w.reaches(t, path, "waiting"); run.Plan == nil {
		t.Fatal("the run after the restart waits with no plan")
	}
	if got := w.replies(t, path); got != "Answered before the restart." {
		t.Fatalf("replies = %q, want only the answer from before the restart", got)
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

func TestTheFirstLineTakesWordsUpToTheirLimit(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	for _, tc := range []struct{ length, status int }{{contracts.GoingWordsMax, http.StatusOK}, {contracts.GoingWordsMax + 1, http.StatusBadRequest}} {
		res := dispatchRequest(t, w.alice, http.MethodPost, commandBarLines, goingLineInput{Words: strings.Repeat("w", tc.length)}, "")
		if res.Code != tc.status || (tc.status != http.StatusOK) != strings.Contains(res.Body.String(), `"CAP_EXCEEDED"`) {
			t.Errorf("%d characters answer %d %s, want %d", tc.length, res.Code, res.Body, tc.status)
		}
	}
}

func TestTheFirstLineIsAskWhenTheReadingOfTheWordsPanicsOrFails(t *testing.T) {
	t.Parallel()
	for name, decide := range map[string]lineDecide{
		"panics": func(context.Context, json.RawMessage, map[string]agentloop.Question) (map[string]agentloop.Decision, error) {
			panic("the reading of the words broke")
		},
		"fails": func(context.Context, json.RawMessage, map[string]agentloop.Question) (map[string]agentloop.Decision, error) {
			return map[string]agentloop.Decision{question.WritesID: {Type: "choice", Choice: question.WritesOther, Confidence: 1},
				question.InstructsID: {Type: "noul", Noul: 1}, question.AsksID: {Type: "noul"}}, errors.New("the decision model is down")
		},
	} {
		if line, decided := question.FirstLine((&server{}).readLine(t.Context(), decide, "is the gate shut", going.Page{})); line != question.LineAsk || decided {
			t.Errorf("when the reading of the words %s the first line is %s, decided %t; want ask, not decided", name, line, decided)
		}
	}
}
