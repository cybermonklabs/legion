package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/going/goingtest"
	"github.com/sjawhar/envoy/internal/contracts"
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

// A run its person stopped - with the card's Stop or Esc in the box, which is the cancel route -
// stores an ending of its own: the stop's code, which the card says as "You stopped this
// answer.". A run that a newer question of its person ended is no stop the person made, and it
// stores an ending of its own too: the code the card says as "A newer question replaced this
// answer.", whether the server ends it for that newer question or the bar's own cancel at the
// keystroke ends it, naming the newer question as its reason. So a reader of either run's stream
// is written the frames the run stored and then that ending at once, rather than held open, its
// record polled, until the run's window ends and then told that the model did not reply. The
// server's log names that ending's code: it neither says that the run ran out of time nor gives
// the code of a model that did not reply.
func TestAStoppedRunsStreamEndsAtOnceWithItsOwnEnding(t *testing.T) {
	// Not parallel: it swaps the default logger (captureLog, logtest.SetDefault).
	for _, stopped := range []struct {
		how  string
		code string
		stop func(t *testing.T, rig goingRoutesRig, id string)
	}{
		{how: "the cancel route", code: answerStoppedCode, stop: func(t *testing.T, rig goingRoutesRig, id string) {
			cancelled := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/going/requests/"+id+"/cancel", nil, "alice")
			if cancelled.Code != http.StatusOK {
				t.Fatalf("cancel: status=%d body=%s", cancelled.Code, cancelled.Body.String())
			}
		}},
		{how: "the cancel route naming a newer question", code: answerSupersededCode, stop: func(t *testing.T, rig goingRoutesRig, id string) {
			cancelled := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/going/requests/"+id+"/cancel", map[string]any{"reason": "superseded"}, "alice")
			if cancelled.Code != http.StatusOK {
				t.Fatalf("cancel: status=%d body=%s", cancelled.Code, cancelled.Body.String())
			}
		}},
		{how: "a newer question of its person", code: answerSupersededCode, stop: func(t *testing.T, rig goingRoutesRig, _ string) {
			askRun(t, rig, "alice", map[string]any{"words": "and when do they leave?"})
		}},
	} {
		t.Run(stopped.how, func(t *testing.T) {
			logged := captureLog(t)
			answer := strings.Repeat("The pelicans arrive in spring and leave in autumn. ", 12)
			answerer, _ := newGoingModelAnswerer(t,
				goingtest.Reply{Final: &goingtest.Final{Answer: answer}, Chunk: 4, Pause: 100 * time.Millisecond},
				goingtest.Reply{Final: &goingtest.Final{Answer: "They leave in autumn."}},
			)
			rig := newGoingRoutesRig(t, answerer)
			id := askRun(t, rig, "alice", map[string]any{"words": "when do the pelicans arrive?"})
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

			// The stopped run's steps line is logged once its answer has stopped.
			awaitGoing(t, "the stopped run's steps line", func() bool {
				return strings.Contains(logged.String(), "code="+stopped.code)
			})
			for line := range strings.SplitSeq(logged.String(), "\n") {
				if strings.Contains(line, "ran out of time") || strings.Contains(line, contracts.GoingErrorAnswerDidNotArrive) {
					t.Errorf("the server logged a stopped run as one with no reply: %s", line)
				}
			}
		})
	}
}

// A cancel whose reason is neither of the two is refused, 400 INVALID_BODY, and stops nothing: the
// run answers to its end, so a client's mistyped reason never reads as the person's stop.
func TestACancelWithAnUnknownReasonIsRefusedAndTheRunAnswers(t *testing.T) {
	t.Parallel()
	answerer, _ := newGoingModelAnswerer(t, goingtest.Reply{
		Final: &goingtest.Final{Answer: strings.Repeat("The pelicans arrive in spring. ", 6)}, Chunk: 4, Pause: 50 * time.Millisecond,
	})
	rig := newGoingRoutesRig(t, answerer)
	id := askRun(t, rig, "alice", map[string]any{"words": "when do the pelicans arrive?"})
	refused := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/going/requests/"+id+"/cancel", map[string]any{"reason": "later"}, "alice")
	if code, text := refusalOf(t, refused); refused.Code != http.StatusBadRequest || code != "INVALID_BODY" {
		t.Fatalf("a cancel with the reason \"later\" answered %d %s %q, want 400 INVALID_BODY", refused.Code, code, text)
	}
	stored := rig.awaitTerminal(t, id)
	if last := stored[len(stored)-1]; !strings.Contains(last, " "+contracts.GoingEventEnd+" ") {
		t.Fatalf("after the refused cancel the run stored %v, want it to answer to its end", stored)
	}
}
