package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/going/goingtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// answerStoppedCode is the stop's own code on the wire, the code the card reads to say "You
// stopped this answer." (contracts.GoingErrorAnswerStopped).
const answerStoppedCode = "ANSWER_STOPPED"

// answerSupersededCode is the code on the wire of a run that a newer question of its person ended,
// the code the card reads to say "A newer question replaced this answer."
// (contracts.GoingErrorAnswerSuperseded).
const answerSupersededCode = "ANSWER_SUPERSEDED"

// streamedGoingFrame is one frame a reader of the stream was written: its event name and its data.
type streamedGoingFrame struct {
	name string
	data string
}

// readGoingStreamWithin reads one run's stream as login, as a reader that gives up after within
// does, and answers the frames it was written and how long the stream took to end.
func readGoingStreamWithin(t *testing.T, rig goingRoutesRig, id, login string, within time.Duration) ([]streamedGoingFrame, time.Duration) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), within)
	defer cancel()
	request := httptest.NewRequestWithContext(ctx, http.MethodGet, "/api/v1/going/requests/"+id+"/stream", nil)
	request.Header.Set("X-Dispatch-User", login)
	response := httptest.NewRecorder()
	began := time.Now()
	rig.handler.ServeHTTP(response, request)
	took := time.Since(began)
	if response.Code != http.StatusOK {
		t.Fatalf("stream: status=%d body=%s", response.Code, response.Body.String())
	}
	var frames []streamedGoingFrame
	for block := range strings.SplitSeq(response.Body.String(), "\n\n") {
		var frame streamedGoingFrame
		for line := range strings.SplitSeq(block, "\n") {
			if name, ok := strings.CutPrefix(line, "event: "); ok {
				frame.name = name
			}
			if data, ok := strings.CutPrefix(line, "data: "); ok {
				frame.data = data
			}
		}
		if frame.name != "" {
			frames = append(frames, frame)
		}
	}
	return frames, took
}

// causeRecordingAnswerer wraps an Answerer so a stop test can observe the cause each question's
// context ended with, and whether a call is still held, while running the real going.Answerer.
type causeRecordingAnswerer struct {
	inner  Answerer
	mu     sync.Mutex
	active map[string]bool
	causes map[string]error
}

func newCauseRecordingAnswerer(inner Answerer) *causeRecordingAnswerer {
	return &causeRecordingAnswerer{
		inner:  inner,
		active: map[string]bool{},
		causes: map[string]error{},
	}
}

func (c *causeRecordingAnswerer) Run(ctx context.Context, request going.Request, emit func(going.Event) error) error {
	c.mu.Lock()
	c.active[request.Words] = true
	c.mu.Unlock()
	err := c.inner.Run(ctx, request, emit)
	cause := context.Cause(ctx)
	c.mu.Lock()
	delete(c.active, request.Words)
	c.causes[request.Words] = cause
	c.mu.Unlock()
	return err
}

func (c *causeRecordingAnswerer) Blocks() (blocks, known bool) { return c.inner.Blocks() }

func (c *causeRecordingAnswerer) causeOf(words string) (error, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	cause, ok := c.causes[words]
	return cause, ok
}

func (c *causeRecordingAnswerer) holding(words string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.active[words]
}

// A run its person stopped - with the card's Stop or Esc in the box, which is the cancel route,
// with no body or naming the stop - stores an ending of its own: the stop's code, which the card
// says as "You stopped this answer.". A run that a newer question of its person ended is no stop
// the person made, and it stores an ending of its own too: the code the card says as "A newer
// question replaced this answer.", whether the server ends it for that newer question or the bar's
// own cancel at the keystroke ends it, naming the newer question as its reason. Each row marks the
// run cancelled in its record, cancels the answer's context with a cause naming that ending
// (going.Stop), writes the frames the run stored and then that ending at once to any reader of its
// stream rather than waiting for ends_at (minutes away), and logs that ending's code without
// saying that the run's window ended or giving the code of a model that did not reply.
func TestAStoppedRunsStreamEndsAtOnceWithItsOwnEnding(t *testing.T) {
	// Not parallel: it swaps the default logger (captureLog, logtest.SetDefault).
	cancel := func(body any) func(t *testing.T, rig goingRoutesRig, id string) {
		return func(t *testing.T, rig goingRoutesRig, id string) {
			cancelled := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/going/requests/"+id+"/cancel", body, "alice")
			if cancelled.Code != http.StatusOK {
				t.Fatalf("cancel: status=%d body=%s", cancelled.Code, cancelled.Body.String())
			}
		}
	}
	for _, stopped := range []struct {
		how  string
		code string
		stop func(t *testing.T, rig goingRoutesRig, id string)
	}{
		{how: "the cancel route", code: answerStoppedCode, stop: cancel(nil)},
		{how: "the cancel route naming the stop", code: answerStoppedCode, stop: cancel(map[string]any{"reason": "stopped"})},
		{how: "the cancel route naming a newer question", code: answerSupersededCode, stop: cancel(map[string]any{"reason": "superseded"})},
		{how: "a newer question of its person", code: answerSupersededCode, stop: func(t *testing.T, rig goingRoutesRig, _ string) {
			askRun(t, rig, "alice", map[string]any{"words": "and when do they leave?"})
		}},
	} {
		t.Run(stopped.how, func(t *testing.T) {
			logged := captureLog(t)
			held := make(chan struct{})
			release := sync.OnceFunc(func() { close(held) })
			answer := strings.Repeat("The pelicans arrive in spring and leave in autumn. ", 12)
			answerer, _ := newGoingModelAnswerer(t,
				goingtest.Reply{Final: &goingtest.Final{Answer: answer}, Chunk: 6, Hold: held, HoldAfter: 5},
				goingtest.Reply{Final: &goingtest.Final{Answer: "They leave in autumn."}},
			)
			recorded := newCauseRecordingAnswerer(answerer)
			rig := newGoingRoutesRig(t, recorded)
			testcleanup.Add(t, release)
			const words = "when do the pelicans arrive?"
			id := askRun(t, rig, "alice", map[string]any{"words": words})
			awaitGoing(t, "the answer's first text frame", func() bool {
				frames, _, err := rig.server.readGoingStream(context.Background(), id, 0)
				if err != nil {
					return false
				}
				for _, frame := range frames {
					if frame.Event.Name == contracts.GoingEventText {
						return true
					}
				}
				return false
			})
			if row, err := rig.server.readGoingRequest(context.Background(), id); err != nil || time.Until(row.EndsAt) < time.Minute {
				t.Fatalf("the run's record ends at %v (%v), want minutes away: a wait for ends_at must not pass this row", row.EndsAt, err)
			}
			stopped.stop(t, rig, id)

			// The reader gives up after 10 s; the run's own window is minutes long, so a stream
			// that ends only at that window ends here at the reader's 10 s with no ending written.
			frames, took := readGoingStreamWithin(t, rig, id, "alice", 10*time.Second)
			if len(frames) == 0 {
				t.Fatal("the stream of the stopped run wrote no frame")
			}
			last := frames[len(frames)-1]
			var ending struct {
				Code string `json:"code"`
			}
			if last.name == contracts.GoingEventError {
				if err := json.Unmarshal([]byte(last.data), &ending); err != nil {
					t.Fatalf("decode the error frame %s: %v", last.data, err)
				}
			}
			if last.name != contracts.GoingEventError || ending.Code != stopped.code {
				names := make([]string, len(frames))
				for index, frame := range frames {
					names[index] = frame.name
				}
				t.Fatalf("the stopped run's stream wrote %v after %v and its last frame was %s %s, want it to end with the error frame of code %s",
					names, took.Round(time.Millisecond), last.name, last.data, stopped.code)
			}
			if took > 2*time.Second {
				t.Errorf("the stopped run's stream ended after %v, want it to end at once", took.Round(time.Millisecond))
			}

			// The stop marks the record and stores the ending before it ends the answer's
			// context, so once that context has ended its cause names the stop and the record
			// reads cancelled.
			awaitGoing(t, "the answer's context to end", func() bool {
				_, ok := recorded.causeOf(words)
				return ok
			})
			if cause, _ := recorded.causeOf(words); cause != (going.Stop{Code: stopped.code}) {
				t.Errorf("the answer's context ended with %v, want the stop that names %s", cause, stopped.code)
			}
			var cancelled bool
			if err := rig.database.Pool.QueryRow(context.Background(), `select cancelled_at is not null from going_requests where id = $1::uuid`, id).Scan(&cancelled); err != nil || !cancelled {
				t.Errorf("the run's record reads cancelled %t (%v), want it cancelled", cancelled, err)
			}

			// The stopped run's steps line is logged once its answer has stopped.
			awaitGoing(t, "the stopped run's steps line", func() bool {
				return strings.Contains(logged.String(), "code="+stopped.code)
			})
			for line := range strings.SplitSeq(logged.String(), "\n") {
				if strings.Contains(line, "the run's window ended") || strings.Contains(line, contracts.GoingErrorAnswerDidNotArrive) {
					t.Errorf("the server logged a stopped run as one with no reply: %s", line)
				}
			}
		})
	}
}

// A cancel whose reason is neither stopped nor superseded is refused 400 INVALID_BODY in words
// naming the two, and a body that is no JSON is refused 400 INVALID_JSON; neither marks the run
// cancelled or stores an ending, so the model keeps holding the call and the run answers to its
// end once released.
func TestACancelWithAnUnknownReasonIsRefusedAndTheRunAnswers(t *testing.T) {
	t.Parallel()
	held := make(chan struct{})
	release := sync.OnceFunc(func() { close(held) })
	answerer, _ := newGoingModelAnswerer(t, goingtest.Reply{
		Final: &goingtest.Final{Answer: strings.Repeat("The pelicans arrive in spring. ", 6)}, Chunk: 6, Hold: held, HoldAfter: 5,
	})
	recorded := newCauseRecordingAnswerer(answerer)
	rig := newGoingRoutesRig(t, recorded)
	testcleanup.Add(t, release)
	const words = "when do the pelicans arrive?"
	id := askRun(t, rig, "alice", map[string]any{"words": words})
	awaitGoing(t, "the answer's first text frame", func() bool {
		frames, _, err := rig.server.readGoingStream(context.Background(), id, 0)
		if err != nil {
			return false
		}
		for _, frame := range frames {
			if frame.Event.Name == contracts.GoingEventText {
				return true
			}
		}
		return false
	})
	refused := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/going/requests/"+id+"/cancel", map[string]any{"reason": "later"}, "alice")
	if code, text := refusalOf(t, refused); refused.Code != http.StatusBadRequest || code != apicode.InvalidBody.V1Name() {
		t.Fatalf("a cancel with the reason \"later\" answered %d %s %q, want 400 %s", refused.Code, code, text, apicode.InvalidBody.V1Name())
	} else if !strings.Contains(text, "stopped") || !strings.Contains(text, "superseded") {
		t.Errorf("a cancel with the reason \"later\" was refused in the words %q, want them to name stopped and superseded", text)
	}
	request := httptest.NewRequest(http.MethodPost, "/api/v1/going/requests/"+id+"/cancel", strings.NewReader("not json"))
	request.Header.Set("X-Dispatch-User", "alice")
	request.Header.Set("Content-Type", "application/json")
	malformed := httptest.NewRecorder()
	rig.handler.ServeHTTP(malformed, request)
	if code, text := refusalOf(t, malformed); malformed.Code != http.StatusBadRequest || code != apicode.InvalidJSON.V1Name() {
		t.Errorf("a cancel whose body is no JSON answered %d %s %q, want 400 %s", malformed.Code, code, text, apicode.InvalidJSON.V1Name())
	}
	var cancelled bool
	if err := rig.database.Pool.QueryRow(context.Background(), `select cancelled_at is not null from going_requests where id = $1::uuid`, id).Scan(&cancelled); err != nil || cancelled {
		t.Errorf("the run's record reads cancelled %t (%v), want it not cancelled", cancelled, err)
	}
	if _, err := readGoingTerminalEvent(context.Background(), rig.server.deps.Store.Pool, id); !errors.Is(err, pgx.ErrNoRows) {
		t.Errorf("the run's ending reads %v, want none stored", err)
	}
	if !recorded.holding(words) {
		t.Errorf("the model is no longer holding the call after refused cancels")
	}
	release()
	stored := rig.awaitTerminal(t, id)
	if last := stored[len(stored)-1]; !strings.Contains(last, " "+contracts.GoingEventEnd+" ") {
		t.Fatalf("after the refused cancel the run stored %v, want it to answer to its end", stored)
	}
}
