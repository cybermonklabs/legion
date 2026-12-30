package api

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/going/question"
	"github.com/sjawhar/envoy/internal/dispatch/goingagent"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/testwait"
)

type claimedQuestion struct {
	question.Run
	run   agentwire.ClaimedRun
	a     *AgentListener
	agent *goingagent.Agent
	work  *goingagent.Work
}

func (w commandWitness) claimed(t *testing.T, as http.Handler, words string) claimedQuestion {
	t.Helper()
	startBarRun(t, as, goingRunInput{Words: words, Line: "ask"})
	agent, listener := w.server.agentOf(t.Context())
	claim, refusal := listener.claim(t.Context(), agentwire.ClaimRequest{Instance: "claimed-witness"})
	if refusal != nil || claim.Run == nil {
		t.Fatalf("claim the run: %+v, %v", claim, refusal)
	}
	work := goingagent.NewWork(agent, *claim.Run)
	return claimedQuestion{Run: work.Question(), run: *claim.Run, a: listener, agent: agent, work: work}
}

func TestAQuestionReadsThroughAnyHandlerOfTheReads(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	createTestIssue(t, w.alice, commandWitnessProject, "Ferry timetable for the winter")
	run := w.claimed(t, w.bob, "what is FERRY-1 about")
	reads, served := w.server.agentReads, 0
	w.server.agentReads = http.HandlerFunc(func(res http.ResponseWriter, r *http.Request) {
		served++
		reads.ServeHTTP(res, r)
	})
	read, err := run.Get(t.Context(), "Read FERRY-1", "/api/v2/issues/FERRY-1")
	if err != nil || read.Status != http.StatusOK || served != 1 {
		t.Errorf("a read through a wrapped handler answers %d, %v after %d calls, want 200 after 1", read.Status, err, served)
	}
	if _, err := run.Get(t.Context(), "Read nothing", "/api/v2/no-such-route"); err == nil || served != 1 {
		t.Errorf("a read of no route answers %v after %d calls, want a refusal and no call", err, served)
	}
}

func TestARunWhosePersonSignedOutReadsAndSaysNothingMore(t *testing.T) {
	t.Parallel()
	ctx, w := t.Context(), newCommandWitness(t)
	createTestIssue(t, w.alice, commandWitnessProject, "Ferry timetable for the winter")
	run := w.claimed(t, w.bob, "what is FERRY-1 about")
	if _, err := run.Get(ctx, "Read FERRY-1", "/api/v2/issues/FERRY-1"); err != nil {
		t.Fatalf("read while bob is signed in: %v", err)
	}
	if err := run.Show(ctx, question.FrameText, map[string]string{"text": "The winter"}); err != nil {
		t.Fatalf("say while bob is signed in: %v", err)
	}
	kept := func() (steps, events int) {
		t.Helper()
		if err := w.db.Pool.QueryRow(ctx, `select (select count(*) from going_run_steps where run_id = $1::uuid),
			(select count(*) from going_run_events where run_id = $1::uuid)`, run.run.ID).Scan(&steps, &events); err != nil {
			t.Fatal(err)
		}
		return steps, events
	}
	steps, events := kept()
	if err := peoplestore.NewPgSessionStore(w.db.Pool).RevokeSessions(ctx, commandWitnessBob); err != nil {
		t.Fatal(err)
	}
	for name, use := range map[string]func() error{
		"a read":    func() error { _, err := run.Get(ctx, "Read FERRY-1", "/api/v2/issues/FERRY-1"); return err },
		"more text": func() error { return run.Show(ctx, question.FrameText, map[string]string{"text": " timetable"}) },
	} {
		var refusal *agentwire.Error
		if err := use(); !errors.As(err, &refusal) || refusal.Code != agentwire.CodeGrantEnded {
			t.Errorf("%s after bob signed out answers %v, want %s", name, err, agentwire.CodeGrantEnded)
		}
	}
	if s, e := kept(); s != steps || e != events {
		t.Errorf("after bob signed out the run keeps %d steps and %d events, want the %d and %d of before", s, e, steps, events)
	}
}

func TestAnAnswerBeingWrittenEndsSoonAfterItsPersonMayNotHaveIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, ends string
		lose       func(*testing.T, commandWitness)
	}{
		{"the person signs out", "stopped SESSION_ENDED", func(t *testing.T, w commandWitness) {
			if err := peoplestore.NewPgSessionStore(w.db.Pool).RevokeSessions(t.Context(), commandWitnessBob); err != nil {
				t.Fatal(err)
			}
		}},
		{"the person loses a project it read", "stopped " + goingGrantSourceLost, func(t *testing.T, w commandWitness) {
			w.setVisibility(t, "VAULT", model.ProjectPrivate, commandWitnessAlice)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			w := newCommandWitness(t)
			createTestIssue(t, w.alice, commandWitnessProject, "Ferry timetable for the winter")
			createTestIssue(t, w.alice, "VAULT", "Harbour code "+harbourCode+" opens the east gate")
			writer := writerThatWaits{entered: make(chan struct{}, 1), left: make(chan error, 1)}
			startChangePlanner(t, w.server, &scriptedDecisions{}, "", agentWrites(writer))
			run := startBarRun(t, w.bob, goingRunInput{Words: "what is VAULT-1 about", Line: "ask"})
			testwait.Receive(t, "the answer to be asked for", writer.entered)
			closed := w.follow(t, w.bob, run)
			lost := time.Now()
			tc.lose(t, w)
			testwait.Receive(t, "the model call to be given up", writer.left)
			calls := time.Since(lost)
			var ends string
			testwait.Until(t, "the run to end", func() (string, bool) {
				if err := w.db.Pool.QueryRow(t.Context(), `select state || ' ' || coalesce(split_part(stop_reason, ':', 1), '') from going_runs where id = $1::uuid`, run).Scan(&ends); err != nil {
					t.Fatal(err)
				}
				return ends, strings.HasPrefix(ends, "stopped")
			})
			took := time.Since(lost)
			w.server.goingRunEvents.NotifyRunChanged(run)
			requireCommandStatus(t, "follow the run", testwait.Receive(t, "the stream to end", closed), http.StatusOK)
			t.Logf("the model call ended after %s, the run after %s, the stream after %s", calls, took, time.Since(lost))
			if ends != tc.ends {
				t.Errorf("the run ends %q, want %q", ends, tc.ends)
			}
			if took > 10*time.Second {
				t.Errorf("the run ended %s after its person might not have it, want at most 10 s", took)
			}
		})
	}
}

func TestAStreamEndsSoonAfterItsReaderSignsOut(t *testing.T) {
	t.Parallel()
	w := newCommandWitness(t)
	run := startBarRun(t, w.bob, goingRunInput{Words: "what is FERRY-1 about", Line: "ask"})
	closed := w.follow(t, w.bob, run)
	lost := time.Now()
	if err := peoplestore.NewPgSessionStore(w.db.Pool).RevokeSessions(t.Context(), commandWitnessBob); err != nil {
		t.Fatal(err)
	}
	requireCommandStatus(t, "follow the run", testwait.Receive(t, "the stream to end", closed), http.StatusOK)
	if took := time.Since(lost); took > 10*time.Second {
		t.Errorf("the stream ended %s after its reader signed out, want at most 10 s", took)
	}
}

func (w commandWitness) follow(t *testing.T, as http.Handler, run string) <-chan *httptest.ResponseRecorder {
	t.Helper()
	closed := make(chan *httptest.ResponseRecorder, 1)
	go func() { closed <- dispatchRequest(t, as, http.MethodGet, commandBarRuns+"/"+run+"/events", nil, "") }()
	testwait.Until(t, "the stream to open", func() (int, bool) {
		w.server.goingReaders.mu.Lock()
		defer w.server.goingReaders.mu.Unlock()
		return w.server.goingReaders.byRun[run], w.server.goingReaders.byRun[run] == 1
	})
	return closed
}
