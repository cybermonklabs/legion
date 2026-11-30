package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/going/goingtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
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
// within that window ends SERVER_BUSY, its model asked nothing; and an answer longer than 30 s, a
// loop of two calls of 18 s, completes inside the run's own 20 minutes, which bound the whole
// loop of its model calls.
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

// TestAStoppedShortAnswerReadsCancelledAndEndsItsAnswerWithItsOwnStop: a short answer its author
// stops with the cancel route while its model holds the call - with no body, the reason stopped or
// the reason superseded - or that a newer question of its person replaces reads cancelled in the
// record, and the answer's context ends with a cause naming its ending, ANSWER_STOPPED or
// ANSWER_SUPERSEDED. How the stream of a stopped run ends is the table of
// TestAStoppedRunsStreamEndsAtOnceWithItsOwnEnding (going_stop_stream_test.go), which has no row of
// the cancel naming the stop: that row's stream is read here, and ends with ANSWER_STOPPED within
// goingStreamGrace of the stop and not at its ends_at, which the server's default window puts
// minutes away.
func TestAStoppedShortAnswerReadsCancelledAndEndsItsAnswerWithItsOwnStop(t *testing.T) {
	t.Parallel()
	cancel := func(body any) func(t *testing.T, rig goingRoutesRig, run string) {
		return func(t *testing.T, rig goingRoutesRig, run string) {
			if cancelled := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/going/requests/"+run+"/cancel", body, "alice"); cancelled.Code != http.StatusOK {
				t.Fatalf("cancel: status=%d body=%s", cancelled.Code, cancelled.Body.String())
			}
		}
	}
	for _, c := range []struct {
		name string
		code string
		stop func(t *testing.T, rig goingRoutesRig, run string)
		// stream is whether the row reads the run's stream: the tester's table reads the stream
		// of each of the other rows.
		stream bool
	}{
		{name: "its author's cancel", code: contracts.GoingErrorAnswerStopped, stop: cancel(nil)},
		{name: "its author's cancel naming the stop", code: contracts.GoingErrorAnswerStopped, stop: cancel(map[string]any{"reason": "stopped"}), stream: true},
		{name: "its author's cancel naming a newer question", code: contracts.GoingErrorAnswerSuperseded, stop: cancel(map[string]any{"reason": "superseded"})},
		{name: "a newer question of its person", code: contracts.GoingErrorAnswerSuperseded, stop: func(t *testing.T, rig goingRoutesRig, _ string) {
			askRun(t, rig, "alice", map[string]any{"words": "the words alice typed next"})
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			held := newHeldAnswerer()
			rig := newGoingRoutesRig(t, held)
			held.freeAfter(t)
			const words = "the words alice typed"
			run := askRun(t, rig, "alice", map[string]any{"words": words})
			waitUntil(t, "the question to reach the model", func() bool { asked, _, _, _ := held.state(); return len(asked) == 1 })
			if recorded, err := rig.server.readGoingRequest(context.Background(), run); err != nil || time.Until(recorded.EndsAt) < time.Minute {
				t.Fatalf("the run's record ends at %v (%v), want minutes away: a wait for ends_at must not pass this row", recorded.EndsAt, err)
			}
			stopped := time.Now()
			c.stop(t, rig, run)

			if c.stream {
				// A reader that gives up at goingStreamGrace: a stream that waited for ends_at
				// would end there with no ending written.
				reading, done := context.WithTimeout(context.Background(), goingStreamGrace)
				defer done()
				request := httptest.NewRequestWithContext(reading, http.MethodGet, "/api/v1/going/requests/"+run+"/stream", nil)
				request.Header.Set("X-Dispatch-User", "alice")
				response := httptest.NewRecorder()
				rig.handler.ServeHTTP(response, request)
				took := time.Since(stopped)
				ending := fmt.Sprintf("event: %s\ndata: {\"code\":\"%s\"}\n\n", contracts.GoingEventError, c.code)
				if response.Code != http.StatusOK || !strings.HasSuffix(response.Body.String(), ending) {
					t.Fatalf("the stream of the stopped run answered %d after %s:\n%s\nwant it to end with %q", response.Code, took, response.Body.String(), ending)
				}
				if took >= goingStreamGrace {
					t.Errorf("the stream ended %s after the stop, want within %s", took, goingStreamGrace)
				}
			}
			// The stop marks the record and stores the ending before it ends the answer's
			// context, so once that context has ended the record reads the stop.
			waitUntil(t, "the answer's context to end", func() bool { _, ended, _, _ := held.state(); return slices.Contains(ended, words) })
			_, ended, _, _ := held.state()
			if cause := held.endedWith()[slices.Index(ended, words)]; cause != (going.Stop{Code: c.code}) {
				t.Errorf("the answer's context ended with %v, want the stop that names %s", cause, c.code)
			}
			var cancelled bool
			if err := rig.database.Pool.QueryRow(context.Background(), `select cancelled_at is not null from going_requests where id = $1::uuid`, run).Scan(&cancelled); err != nil || !cancelled {
				t.Errorf("the run's record reads cancelled %t (%v), want it cancelled", cancelled, err)
			}
		})
	}
}

// TestACancelOfAnUnknownReasonStopsNothing: a cancel whose reason is neither stopped nor
// superseded is refused in words naming the two (its 400 INVALID_BODY, and the run answering to its
// end, are TestACancelWithAnUnknownReasonIsRefusedAndTheRunAnswers's, going_stop_stream_test.go),
// and a body that is no JSON 400 INVALID_JSON; neither marks the run cancelled or ends it, so its
// model still holds the call and the run has stored no ending.
func TestACancelOfAnUnknownReasonStopsNothing(t *testing.T) {
	t.Parallel()
	held := newHeldAnswerer()
	rig := newGoingRoutesRig(t, held)
	held.freeAfter(t)
	run := askRun(t, rig, "alice", map[string]any{"words": "the words alice typed"})
	waitUntil(t, "the question to reach the model", func() bool { asked, _, _, _ := held.state(); return len(asked) == 1 })
	refused := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/going/requests/"+run+"/cancel", map[string]any{"reason": "later"}, "alice")
	if _, text := refusalOf(t, refused); !strings.Contains(text, "stopped") || !strings.Contains(text, "superseded") {
		t.Errorf("a cancel with the reason \"later\" was refused in the words %q, want them to name stopped and superseded", text)
	}
	request := httptest.NewRequest(http.MethodPost, "/api/v1/going/requests/"+run+"/cancel", strings.NewReader("not json"))
	request.Header.Set("X-Dispatch-User", "alice")
	request.Header.Set("Content-Type", "application/json")
	malformed := httptest.NewRecorder()
	rig.handler.ServeHTTP(malformed, request)
	if code, text := refusalOf(t, malformed); malformed.Code != http.StatusBadRequest || code != apicode.InvalidJSON.V1Name() {
		t.Errorf("a cancel whose body is no JSON answered %d %s %q, want 400 %s", malformed.Code, code, text, apicode.InvalidJSON.V1Name())
	}
	var cancelled bool
	if err := rig.database.Pool.QueryRow(context.Background(), `select cancelled_at is not null from going_requests where id = $1::uuid`, run).Scan(&cancelled); err != nil || cancelled {
		t.Errorf("the run's record reads cancelled %t (%v), want it not cancelled", cancelled, err)
	}
	if _, err := rig.server.readGoingTerminalEvent(context.Background(), run); !errors.Is(err, pgx.ErrNoRows) {
		t.Errorf("the run's ending reads %v, want none stored", err)
	}
	if _, ended, holding, _ := held.state(); len(ended) != 0 || holding != 1 {
		t.Errorf("the model holds %d calls and %q ended, want the run's call still held", holding, ended)
	}
}

// answerStreamBytes is going's answerStreamLimit, 4 MiB, which the stream rows cross and keep
// within.
const answerStreamBytes = 4 << 20
