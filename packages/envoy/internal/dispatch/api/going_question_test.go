package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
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
	"github.com/sjawhar/envoy/internal/dispatch/changeplan"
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
	for _, row := range []struct {
		words string
		yes   []string
		line  string
	}{
		{"csv export", nil, question.LineSearch},
		{"how many open bugs are there", []string{"asks"}, question.LineAsk},
		{"close FERRY-1", []string{"op:status"}, question.LineDo},
		{"post a comment that the ramp is fixed", []string{"beyond"}, question.LineDo},
		{"the ramp sticks in frost, make it a bug", []string{"op:create"}, question.LineFile},
		{"why is FERRY-1 late, and close it", []string{"asks", "op:status"}, question.LineDo},
		{"FERRY-1", []string{"asks"}, question.LineSearch},
	} {
		script.Store(&scriptedDecisions{yes: row.yes})
		res := dispatchRequest(t, w.alice, http.MethodPost, commandBarLines, goingLineInput{Words: row.words,
			Context: &goingContextInput{Project: commandWitnessProject}}, "")
		requireCommandStatus(t, "read the first line", res, http.StatusOK)
		if got := decodeBody[goingLine](t, res); got.Line != row.line || !got.Decided {
			t.Errorf("%q gives the line %+v, want %s, decided", row.words, got, row.line)
		}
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
	if got, took := decodeBody[goingLine](t, res), time.Since(started); got.Line != question.LineAsk || got.Decided || took > 5*time.Second {
		t.Fatalf("a decision model that never answers gives %+v after %s, want ask, not decided, soon after 500 ms", got, took)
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

func TestAQuestionThatAsksForNoChangeEndsOnItsAnswer(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	issue := createTestIssue(t, w.alice, commandWitnessProject, "Ferry ramp sticks in frost")
	writer := &recordedWriter{answer: "[" + issue + "](1) waits for a spare part."}
	script := startChangePlanner(t, w.server, &scriptedDecisions{yes: []string{"asks"}}, "",
		func(a *AgentListener) { a.s.deps.ChangeWriter = writer })
	answered := w.ask(t, goingRunInput{Words: "why is " + issue + " still open", Line: "do"})
	if run := w.reaches(t, answered, "done"); run.Plan != nil {
		t.Fatalf("a question that asks for no change made a plan: %+v", run.Plan)
	}
	if got, want := w.replies(t, answered), "["+issue+"](dispatch://"+issue+") waits for a spare part."; got != want {
		t.Fatalf("a question that asks for no change replied %q, want its answer alone, %q", got, want)
	}
	script.Store(&scriptedDecisions{})
	unasked := w.ask(t, goingRunInput{Words: "the ferry ramp", Line: "do"})
	w.reaches(t, unasked, "done")
	if got := w.replies(t, unasked); !strings.HasPrefix(got, "I can create or split issues") {
		t.Fatalf("words that ask nothing and change nothing replied %q, want the planner's offer of what it can change", got)
	}
}

type streamedDrafts struct {
	mu     sync.Mutex
	drafts []string
	calls  int
}

func (s *streamedDrafts) Run(context.Context, going.Request, func(going.Event) error) error {
	return nil
}

func (s *streamedDrafts) Prose(_ context.Context, _, _ string, onText func(string) error) (string, int, error) {
	s.mu.Lock()
	draft := s.drafts[min(s.calls, len(s.drafts)-1)]
	s.calls++
	s.mu.Unlock()
	if err := onText(draft); err != nil {
		return "", 0, err
	}
	return draft, 1, nil
}

func TestAStreamedDraftTheCheckRefusesIsReplacedByTheNextDraft(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	issue := createTestIssue(t, w.alice, commandWitnessProject, "Ferry ramp sticks in frost")
	second := "[" + issue + "](1) waits for a spare part."
	writer := &streamedDrafts{drafts: []string{"[" + issue + "](1) waits for 9 spare parts.", second}}
	startChangePlanner(t, w.server, &scriptedDecisions{yes: []string{"asks"}}, "",
		func(a *AgentListener) { a.s.deps.Answerer = writer })
	path := w.ask(t, goingRunInput{Words: "why is " + issue + " still open", Line: "ask"})
	w.reaches(t, path, "done")
	if got, want := w.replies(t, path), "["+issue+"](dispatch://"+issue+") waits for a spare part."; got != want {
		t.Fatalf("the run replied %q, want the second draft, %q", got, want)
	}
	var replaced int
	if err := w.db.Pool.QueryRow(t.Context(), `select count(*) from going_run_events where run_id = $1::uuid and name = $2`,
		strings.TrimPrefix(path, commandBarRuns+"/"), question.FrameReplace).Scan(&replaced); err != nil {
		t.Fatal(err)
	}
	writer.mu.Lock()
	defer writer.mu.Unlock()
	if replaced != 1 || writer.calls != 2 {
		t.Fatalf("replace frames = %d, drafts written = %d; want the refused draft replaced once and a second draft", replaced, writer.calls)
	}
}

func TestAQuestionAndAnUnclearChangeKeepTheAnswerAndThenThePlannersQuestion(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	unknown := commandWitnessProject + "-999"
	answer := "Dispatch holds no answer to this."
	writer := &recordedWriter{answer: answer}
	startChangePlanner(t, w.server, &scriptedDecisions{yes: []string{"asks", "op:status", "key:" + unknown}}, "",
		func(a *AgentListener) { a.s.deps.ChangeWriter = writer })
	path := w.ask(t, goingRunInput{Words: "is " + unknown + " still open, and close it", Line: "do"})
	run := w.reaches(t, path, "done")
	rows, err := w.db.Pool.Query(t.Context(), `select coalesce(data->>'then', '') || ': ' || (data->>'text') from going_run_events
		where run_id = $1::uuid and name = 'reply' order by sequence`, strings.TrimPrefix(path, commandBarRuns+"/"))
	if err != nil {
		t.Fatal(err)
	}
	parts, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	asked := changeplan.Unfound(unknown)
	if got, want := strings.Join(parts, "\n"), question.ThenPlan+": "+answer+"\n: "+asked; got != want {
		t.Fatalf("the run's replies are\n%s\nwant the answer, then the planner's question:\n%s", got, want)
	}
	if want := answer + "\n\n" + asked; run.Reply != want {
		t.Fatalf("the run's read gives %q, want both parts in order, %q", run.Reply, want)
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

func TestTheFirstLineIsAskWhenAReadingOfTheWordsPanics(t *testing.T) {
	t.Parallel()
	for name, breaks := range map[string]func(questions map[string]agentloop.Question) bool{
		"what the words change":  func(questions map[string]agentloop.Question) bool { _, asks := questions["asks"]; return !asks },
		"whether the words ask":  func(questions map[string]agentloop.Question) bool { _, asks := questions["asks"]; return asks },
		"both readings together": func(map[string]agentloop.Question) bool { return true },
	} {
		decide := func(_ context.Context, _ json.RawMessage, questions map[string]agentloop.Question) (map[string]agentloop.Decision, error) {
			if breaks(questions) {
				panic("the reading of " + name + " broke")
			}
			return map[string]agentloop.Decision{}, nil
		}
		got := (&server{}).readFirstLine(t.Context(), decide, changeplan.Request{Words: "is the gate shut"})
		if want := (goingLine{Line: question.LineAsk}); got != want {
			t.Errorf("when the reading of %s panics the first line is %+v, want %+v", name, got, want)
		}
	}
}
