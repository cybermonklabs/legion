package api

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/agentloop"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/going/goingtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

// heldAnswerer is a model that answers no question until its test releases it, one question for
// each release, or its run's context ends: it keeps the words of each question it was asked and of
// each whose context ended under it, with the cause that context ended with, how many it holds now
// and the most it ever held at once.
type heldAnswerer struct {
	release chan struct{}

	mu      sync.Mutex
	asked   []string
	ended   []string
	causes  []error
	holding int
	most    int
}

func newHeldAnswerer() *heldAnswerer {
	return &heldAnswerer{release: make(chan struct{})}
}

// freeAfter answers every question still held once the test ends, before the server's own
// cleanup, which the test registered earlier and which then waits on none of them.
func (h *heldAnswerer) freeAfter(t *testing.T) {
	t.Cleanup(func() { close(h.release) })
}

func (h *heldAnswerer) Run(ctx context.Context, request going.Request, emit func(going.Event) error) error {
	h.mu.Lock()
	h.asked = append(h.asked, request.Words)
	h.holding++
	h.most = max(h.most, h.holding)
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		h.holding--
		h.mu.Unlock()
	}()
	select {
	case <-h.release:
		return emit(going.End(0, 0))
	case <-ctx.Done():
		h.mu.Lock()
		h.ended = append(h.ended, request.Words)
		h.causes = append(h.causes, context.Cause(ctx))
		h.mu.Unlock()
		return ctx.Err()
	}
}

func (h *heldAnswerer) Blocks() (blocks, known bool) { return false, false }

// state is what the model was asked, what ended under it, and how many it holds now and held at
// most.
func (h *heldAnswerer) state() (asked, ended []string, holding, most int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.asked), slices.Clone(h.ended), h.holding, h.most
}

// endedWith is the cause each context that ended under the model ended with, in the order of
// state's ended.
func (h *heldAnswerer) endedWith() []error {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.causes)
}

// terminal waits for run's ending, bounded by the test binary's deadline (waitUntil), and answers
// its frames' names and the error code it ended with, "" for an end.
func (rig goingRoutesRig) terminal(t *testing.T, run string) ([]string, string) {
	t.Helper()
	var names []string
	var code string
	waitUntil(t, "the ending of run "+run, func() bool {
		stored, _, err := rig.server.readGoingStream(context.Background(), run, 0)
		if err != nil {
			t.Fatalf("read the run's frames: %v", err)
		}
		if len(stored) == 0 || !stored[len(stored)-1].Event.Terminal() {
			return false
		}
		names = frameNames(stored)
		if last := stored[len(stored)-1].Event; last.Name == contracts.GoingEventError {
			code = fmt.Sprintf("%s", last.Data)
		}
		return true
	})
	return names, code
}

// TestTheShortAnswerAndJevAreBoundedInTheServer: the short answer of R3 and Jev's choice of R2,
// which stay in the server, each keep their bounds there (R15, R16): one question in flight for
// each person, a newer one ending the one before; 32 at once in the server, the 33rd waiting, its
// Jev call too, until one is answered; a stream past 4 MiB fails the answer; an answer whose model
// never replies fails at the run's window (goingQuickTime) with ANSWER_DID_NOT_ARRIVE, shortened
// here to 3 s, which every write of the record and the run itself read; a run that gets no slot
// within that window, or gets one too late for the pacer to fit a model call into the time left,
// ends SERVER_BUSY, its model asked nothing; and an answer longer than 30 s, a loop of two calls
// of 18 s, completes inside the run's own 20 minutes, which bound the whole loop of its model calls.
func TestTheShortAnswerAndJevAreBoundedInTheServer(t *testing.T) {
	t.Parallel()
	t.Run("one in flight for each person", func(t *testing.T) {
		held := newHeldAnswerer()
		rig := newGoingRoutesRig(t, held)
		held.freeAfter(t)
		first := askRun(t, rig, "alice", map[string]any{"words": "the words alice typed"})
		waitUntil(t, "alice's first question to reach the model", func() bool { asked, _, _, _ := held.state(); return len(asked) == 1 })
		askRun(t, rig, "bob", map[string]any{"words": "the words bob typed"})
		askRun(t, rig, "alice", map[string]any{"words": "the words alice typed next"})
		waitUntil(t, "alice's first question to end", func() bool { _, ended, _, _ := held.state(); return len(ended) == 1 })
		waitUntil(t, "the two newer questions to reach the model", func() bool { asked, _, _, _ := held.state(); return len(asked) == 3 })
		asked, ended, holding, _ := held.state()
		if ended[0] != "the words alice typed" || holding != 2 {
			t.Fatalf("the model was asked %q, ended %q and holds %d, want alice's first question ended and bob's and alice's next held", asked, ended, holding)
		}
		var cancelled bool
		if err := rig.database.Pool.QueryRow(context.Background(), `select cancelled_at is not null from going_requests where id = $1::uuid`, first).Scan(&cancelled); err != nil || !cancelled {
			t.Errorf("alice's first question's record reads cancelled %t (%v), want cancelled, as its author's cancel leaves it", cancelled, err)
		}
		time.Sleep(200 * time.Millisecond)
		if _, ended, _, _ := held.state(); len(ended) != 1 {
			t.Errorf("questions %q ended, want only alice's first", ended)
		}
	})

	t.Run("the 33rd waits", func(t *testing.T) {
		held := newHeldAnswerer()
		jev := newDecisionStandIn(t)
		jev.answer(t, decidedAnswer{action: going.ActionNone, confidence: 0.9, probabilities: map[string]float64{going.ActionNone: 0.95},
			about: going.ContextNone, display: going.DisplayProse, displayConfidence: 0.9})
		handler, database, deps, _ := newRegisteredTestServer(t, testServerOptions{answerer: held, decider: jev.decider(t, staticToken)})
		rig := goingRoutesRig{handler: handler, server: directServer(deps), database: database}
		held.freeAfter(t)
		for asker := range goingQuickSlots + 1 {
			askRun(t, rig, fmt.Sprintf("asker-%02d", asker), map[string]any{"words": fmt.Sprintf("the question of asker %02d", asker)})
		}
		waitUntil(t, "32 questions to reach the model", func() bool { _, _, holding, _ := held.state(); return holding == goingQuickSlots })
		// The 33rd question waits: the count of questions the model was asked holds still at 32
		// for a second (awaitStill) before the check reads it.
		awaitStill(t, "the questions that reach the model", time.Second, func() int64 { asked, _, _, _ := held.state(); return int64(len(asked)) })
		if asked, _, _, _ := held.state(); len(asked) != goingQuickSlots || jev.calls.Load() != goingQuickSlots {
			t.Fatalf("with 32 questions held the model was asked %d and Jev %d, want 32 each: the 33rd waits, its Jev call too", len(asked), jev.calls.Load())
		}
		held.release <- struct{}{}
		waitUntil(t, "the 33rd question to reach the model once one was answered", func() bool { asked, _, _, _ := held.state(); return len(asked) == goingQuickSlots+1 })
		if _, _, _, most := held.state(); most != goingQuickSlots || jev.calls.Load() != goingQuickSlots+1 {
			t.Errorf("the model held %d questions at most and Jev was asked %d times, want 32 at most and 33", most, jev.calls.Load())
		}
	})

	t.Run("a 4 MiB stream fails", func(t *testing.T) {
		words := strings.Repeat("word ", (answerStreamBytes+64<<10)/5)
		answerer, model := newGoingModelAnswerer(t, goingtest.Reply{Text: words, Chunk: 32 << 10})
		rig := newGoingRoutesRig(t, answerer)
		names, code := rig.terminal(t, askRun(t, rig, "alice", map[string]any{"words": "stream past the limit"}))
		if !strings.Contains(code, contracts.GoingErrorAnswerFailed) || model.Calls() != 1 {
			t.Fatalf("a stream past 4 MiB ended %v (%s) after %d model calls, want %s after the one", names, code, model.Calls(), contracts.GoingErrorAnswerFailed)
		}

		within := strings.Repeat("word ", (answerStreamBytes-512<<10)/5)
		answerer, model = newGoingModelAnswerer(t, goingtest.Reply{Text: within, Chunk: 32 << 10}, goingtest.Reply{Final: &goingtest.Final{Answer: "A short answer."}})
		rig = newGoingRoutesRig(t, answerer)
		if names, code := rig.terminal(t, askRun(t, rig, "alice", map[string]any{"words": "stream within the limit"})); code != "" {
			t.Errorf("a stream within 4 MiB ended %v (%s) after %d model calls, want it answered", names, code, model.Calls())
		}
	})

	t.Run("a model that never replies ends at the run's window", func(t *testing.T) {
		// contracts.GoingRunWindow's 20 minutes are no wait a test can make, so this server's
		// window is short (testServerOptions.goingRunWindow), the one Deps.GoingRunWindow sets.
		const window = 3 * time.Second
		answerer, _ := newGoingModelAnswerer(t, goingtest.Reply{Silent: true})
		handler, database, deps, _ := newRegisteredTestServer(t, testServerOptions{answerer: answerer, goingRunWindow: window})
		rig := goingRoutesRig{handler: handler, server: directServer(deps), database: database}
		asked := time.Now()
		run := askRun(t, rig, "alice", map[string]any{"words": "never answered"})
		recorded, err := rig.server.readGoingRequest(context.Background(), run)
		if err != nil {
			t.Fatalf("read the run's record: %v", err)
		}
		if got := recorded.EndsAt.Sub(recorded.CreatedAt); got != window {
			t.Errorf("the run's record keeps a window of %v, want the server's %v", got, window)
		}
		names, code := rig.terminal(t, run)
		took := time.Since(asked)
		if !strings.Contains(code, contracts.GoingErrorAnswerDidNotArrive) {
			t.Fatalf("an answer the model never wrote ended %v (%s), want %s", names, code, contracts.GoingErrorAnswerDidNotArrive)
		}
		if took < window-time.Second || took > window+goingStreamGrace {
			t.Errorf("the answer failed %s after it was asked, want at its window of %s", took, window)
		}
	})

	t.Run("a run that gets no slot within its window ends SERVER_BUSY", func(t *testing.T) {
		// Every slot of the server is taken, by the test rather than by answers, which would end
		// at their own windows and free their slots: the run waits out its whole window for one.
		const window = 3 * time.Second
		held := newHeldAnswerer()
		handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{answerer: held, goingRunWindow: window})
		rig := goingRoutesRig{handler: handler, server: directServer(deps), database: database}
		held.freeAfter(t)
		for range goingQuickSlots {
			release, _ := served.quick.slot(context.Background())
			t.Cleanup(release)
		}
		names, code := rig.terminal(t, askRun(t, rig, "alice", map[string]any{"words": "asked of a busy server"}))
		if !strings.Contains(code, contracts.GoingErrorServerBusy) {
			t.Fatalf("a run that got no slot within its window ended %v (%s), want %s", names, code, contracts.GoingErrorServerBusy)
		}
		if asked, _, _, _ := held.state(); len(asked) != 0 {
			t.Errorf("the model was asked %q, want nothing: the run got no slot", asked)
		}
	})

	t.Run("a run whose slot comes too late for the pacer to fit a call ends SERVER_BUSY", func(t *testing.T) {
		const window = 5 * time.Second
		frozen := time.Now()
		model := goingtest.NewModel(t, goingtest.Reply{Final: &goingtest.Final{Answer: "The first run's answer."}})
		answerer, err := going.NewAnswerer(going.AnswererConfig{
			Model: agentloop.Model{
				Endpoint: agentloop.Endpoint{
					Kind:    agentloop.OpenAIChat,
					BaseURL: model.URL + "/openai/v1",
					Token:   func(context.Context) (string, error) { return goingModelBearer, nil },
				},
				ID: "going-test-deployment",
			},
			TokensPerMinute: 1,
			Now:             func() time.Time { return frozen },
		})
		if err != nil {
			t.Fatalf("build the paced answerer: %v", err)
		}
		handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{answerer: answerer, goingRunWindow: window})
		rig := goingRoutesRig{handler: handler, server: directServer(deps), database: database}
		// Spend the pacer's share on a first run so the next call needs a minute's wait, past the
		// time left after the late slot opens.
		if names, code := rig.terminal(t, askRun(t, rig, "bob", map[string]any{"words": "first question"})); code != "" {
			t.Fatalf("the first run ended %v (%s), want it answered", names, code)
		}
		before := model.Calls()
		if before != 1 {
			t.Fatalf("first run served %d model calls, want 1", before)
		}
		// Hold every slot, then free one after a short wait so the second run acquires a slot
		// inside its window but with too little time left for the pacer to fit a call.
		var releaseOne func()
		for i := range goingQuickSlots {
			release, _ := served.quick.slot(context.Background())
			once := sync.OnceFunc(release)
			t.Cleanup(once)
			if i == 0 {
				releaseOne = once
			}
		}
		asked := time.Now()
		run := askRun(t, rig, "alice", map[string]any{"words": "asked of a busy server whose slot opens late"})
		time.Sleep(200 * time.Millisecond)
		releaseOne()
		names, code := rig.terminal(t, run)
		took := time.Since(asked)
		if !strings.Contains(code, contracts.GoingErrorServerBusy) {
			t.Fatalf("a run whose slot opened with too little window left ended %v (%s), want %s", names, code, contracts.GoingErrorServerBusy)
		}
		if took >= window-time.Second {
			t.Errorf("the run ended after %s (window %s), want it to end promptly once its slot opened rather than waiting out the window", took, window)
		}
		if got := model.Calls() - before; got != 0 {
			t.Errorf("the model was asked %d calls for the late-slot run, want 0", got)
		}
	})

	t.Run("a short answer longer than 30 s completes", func(t *testing.T) {
		// Each call streams for 18 s, two pauses of 9 s between its frames: the search call ends
		// 18 s in, and the answer call 36 s in, inside the run's window.
		const pause = 9 * time.Second
		const answer = "An answer written after 30 s."
		answerer, model := newGoingModelAnswerer(t,
			goingtest.Reply{ToolCalls: []goingtest.ToolCall{{ID: "call_1", Name: contracts.GoingSearchTool, Arguments: `{"q":"pelicans"}`}}, Chunk: 1 << 10, Pause: pause},
			goingtest.Reply{Final: &goingtest.Final{Answer: answer}, Chunk: 1 << 10, Pause: pause},
		)
		rig := newGoingRoutesRig(t, answerer)
		asked := time.Now()
		names, code := rig.terminal(t, askRun(t, rig, "alice", map[string]any{"words": "search, then answer slowly"}))
		took := time.Since(asked)
		if code != "" || !slices.Contains(names, contracts.GoingEventEnd) || model.Calls() != 2 {
			t.Fatalf("a loop of two 18 s calls ended %v (%s) after %d model calls, want its answer and the end after the second", names, code, model.Calls())
		}
		if took <= 30*time.Second {
			t.Errorf("the loop ended %s after it was asked, want past 30 s: its two calls take 36 s", took)
		}
	})
}

// TestAShortAnswerInFlightAtShutdownEndsWithServerRestarted: the server's shutdown wait
// (waitBackground, which cmd/dispatch's shutdown runs once the HTTP drain is over) ends a short
// answer in flight rather than wait out its window: the run's stream ends with the error frame
// SERVER_RESTARTED, the answer's context ends with a cause naming that ending, and the wait
// returns. The record is not marked cancelled, so no reader reads the run as its person's cancel.
func TestAShortAnswerInFlightAtShutdownEndsWithServerRestarted(t *testing.T) {
	t.Parallel()
	held := newHeldAnswerer()
	lifetime, stop := context.WithCancel(t.Context())
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{answerer: held, lifetime: lifetime})
	rig := goingRoutesRig{handler: handler, server: directServer(deps), database: database}
	held.freeAfter(t)
	const words = "a question the model holds while the server stops"
	run := askRun(t, rig, "alice", map[string]any{"words": words})
	waitUntil(t, "the question to reach the model", func() bool { asked, _, _, _ := held.state(); return len(asked) == 1 })
	// As cmd/dispatch's shutdown does: the process's lifetime ends at the signal, and the wait for
	// the server's background work runs after the HTTP drain.
	stop()
	waited := make(chan struct{})
	go func() {
		served.waitBackground()
		close(waited)
	}()
	testwait.Receive(t, "the server's background work to end, a short answer in flight among it", waited)
	names, code := rig.terminal(t, run)
	if !strings.Contains(code, contracts.GoingErrorServerRestarted) {
		t.Errorf("a run in flight at shutdown ended %v (%s), want %s", names, code, contracts.GoingErrorServerRestarted)
	}
	if _, ended, _, _ := held.state(); !slices.Equal(ended, []string{words}) {
		t.Errorf("the answers whose context ended are %q, want the run's own", ended)
	}
	if causes := held.endedWith(); len(causes) != 1 || causes[0] != (going.Stop{Code: contracts.GoingErrorServerRestarted}) {
		t.Errorf("the answer's context ended with %v, want the stop that names %s", causes, contracts.GoingErrorServerRestarted)
	}
	var cancelled bool
	if err := database.Pool.QueryRow(context.Background(), `select cancelled_at is not null from going_requests where id = $1::uuid`, run).Scan(&cancelled); err != nil || cancelled {
		t.Errorf("the run's record reads cancelled %t (%v), want it not cancelled: shutdown is no cancel of its person's", cancelled, err)
	}
}

// answerStreamBytes is going's answerStreamLimit, 4 MiB, which the stream rows cross and keep
// within.
const answerStreamBytes = 4 << 20
