package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/going"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func answerTreeOf(paragraphs ...[]string) map[string]any {
	var content []any
	for _, lines := range paragraphs {
		var children []any
		for index, line := range lines {
			if index > 0 {
				children = append(children, map[string]any{"type": "hardbreak"})
			}
			children = append(children, map[string]any{"type": "text", "text": line})
		}
		content = append(content, map[string]any{"type": "paragraph", "content": children})
	}
	return map[string]any{"type": "doc", "content": content}
}

func (rig goingRoutesRig) recordAnswer(t *testing.T, frames ...going.Event) string {
	t.Helper()
	ctx := context.Background()
	run, err := rig.server.recordGoingRequest(ctx, goingAsker, "", "who closed it?")
	if err != nil {
		t.Fatalf("record the run: %v", err)
	}
	for _, frame := range frames {
		if frame.Terminal() {
			_, err = endGoingRun(ctx, rig.database.Pool, run.ID, frame)
		} else {
			_, err = appendGoingEvent(ctx, rig.database.Pool, run.ID, frame)
		}
		if err != nil {
			t.Fatalf("store the %s frame: %v", frame.Name, err)
		}
	}
	return run.ID
}

func (rig goingRoutesRig) answerFrames(t *testing.T, target, lastEventID string, trees bool) []model.GraphFrame {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, target, nil)
	request.Header.Set("X-Dispatch-User", "alice")
	if lastEventID != "" {
		request.Header.Set("Last-Event-ID", lastEventID)
	}
	if trees {
		request.Header.Set("Dispatch-Trees", "1")
	}
	response := httptest.NewRecorder()
	rig.handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("%s with trees=%t: %d %s", target, trees, response.Code, response.Body.String())
	}
	if strings.HasSuffix(target, "/stream") {
		return streamedFrames(t, response.Body.String())
	}
	return decodeBody[model.GraphReferences](t, response).Node.Frames
}

func requireAnswerTree(t *testing.T, read string, plain, frames []model.GraphFrame, want map[string]any) {
	t.Helper()
	if len(frames) == 0 || len(frames) != len(plain) {
		t.Fatalf("%s gives %d frames with trees and %d without", read, len(frames), len(plain))
	}
	last := len(frames) - 1
	got, held := frames[last].Data["text_tree"]
	delete(frames[last].Data, "text_tree")
	if !reflect.DeepEqual(frames, plain) {
		t.Errorf("%s with trees gives, beside the tree, the frames\n%+v\nwant\n%+v", read, frames, plain)
	}
	if want == nil {
		if held {
			t.Errorf("%s ends with the tree %v, want none", read, got)
		}
		return
	}
	gotJSON, _ := json.Marshal(got)
	wantJSON, _ := json.Marshal(want)
	if string(gotJSON) != string(wantJSON) {
		t.Errorf("%s ends with the tree\n%s\nwant\n%s", read, gotJSON, wantJSON)
	}
}

func TestTheFrameThatEndsAnAnswerCarriesTheTreeOfTheWholeAnswer(t *testing.T) {
	t.Parallel()
	rig := newGoingRoutesRig(t, nil)
	for _, row := range []struct {
		name   string
		frames []going.Event
		tree   map[string]any
	}{
		{"an answer that ended",
			[]going.Event{going.Text("Nobody "), going.Text("has\\."), going.End(2, 0)},
			answerTreeOf([]string{"Nobody has."})},
		{"an answer with a single line break inside a paragraph",
			[]going.Event{going.Text("First line\nsecond "), going.Text("line\n\nNext"), going.End(5, 0)},
			answerTreeOf([]string{"First line", "second line"}, []string{"Next"})},
		{"an answer whose text was replaced part-way",
			[]going.Event{going.Text("Four children "), going.Replace(), going.Text("Three "), going.Text("children"), going.End(2, 0)},
			answerTreeOf([]string{"Three children"})},
		{"an answer that failed after it showed text",
			[]going.Event{going.Text("It is the "), going.Text("second"), going.Fault(contracts.GoingErrorAnswerFailed)},
			answerTreeOf([]string{"It is the second"})},
		{"an answer that a person stopped after it showed text",
			[]going.Event{going.Text("It is"), going.Fault(going.AnswerStopped)},
			answerTreeOf([]string{"It is"})},
		{"an answer that failed with no text",
			[]going.Event{going.Wait(time.Time{}), going.Fault(contracts.GoingErrorAnswerFailed)}, nil},
		{"an answer whose replacement had no text",
			[]going.Event{going.Text("Four children"), going.Replace(), going.None(), going.End(0, 0)}, nil},
		{"a last frame that withdraws an answer that had shown text",
			[]going.Event{going.Text("The note says so"), graphstore.RunWithdrawal}, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			id := rig.recordAnswer(t, row.frames...)
			stored := rig.storedFrames(t, id)
			stream := "/api/v2/going-requests/" + id + "/stream"
			reads := []string{stream}
			for _, version := range []string{"v1", "v2"} {
				reads = append(reads, "/api/"+version+"/references?"+url.Values{"to": {"dispatch://interaction/" + id}}.Encode())
			}
			for _, read := range reads {
				plain := rig.answerFrames(t, read, "", false)
				if !reflect.DeepEqual(plain, stored) {
					t.Errorf("%s without trees gives\n%+v\nwant the stored frames\n%+v", read, plain, stored)
				}
				requireAnswerTree(t, read, plain, rig.answerFrames(t, read, "", true), row.tree)
			}
			beforeTheEnding := strconv.Itoa(stored[len(stored)-2].Sequence)
			requireAnswerTree(t, "the stream resumed before its ending",
				rig.answerFrames(t, stream, beforeTheEnding, false), rig.answerFrames(t, stream, beforeTheEnding, true), row.tree)
			if again := rig.storedFrames(t, id); !reflect.DeepEqual(again, stored) {
				t.Errorf("after the reads the run stores\n%+v\nwant\n%+v", again, stored)
			}
		})
	}
}

func TestAReaderThatConnectsBeforeTheFirstPieceGetsTheTreeOfTheWholeAnswer(t *testing.T) {
	t.Parallel()
	polls := clocktest.New(time.Now())
	handler, database, deps, _ := newRegisteredTestServer(t, testServerOptions{clock: clocktest.Held(), goingStreamPollClock: polls})
	rig := goingRoutesRig{handler: handler, server: directServer(deps), database: database}
	id := rig.recordAnswer(t)

	sink := &goingStreamSink{header: http.Header{}, flushed: make(chan struct{}, 8)}
	request := httptest.NewRequest(http.MethodGet, "/api/v2/going-requests/"+id+"/stream", nil)
	request.Header.Set("X-Dispatch-User", "alice")
	request.Header.Set("Dispatch-Trees", "1")
	served := make(chan struct{})
	go func() {
		defer close(served)
		handler.ServeHTTP(sink, request)
	}()
	for _, frame := range []going.Event{going.Text("Three "), going.Text("open "), going.Text("children")} {
		polls.AwaitArmedAt(t, "the stream's wait after a poll that read nothing new", polls.Now().Add(goingStreamPoll))
		if _, err := appendGoingEvent(context.Background(), database.Pool, id, frame); err != nil {
			t.Fatal(err)
		}
		polls.Advance(goingStreamPoll)
	}
	polls.AwaitArmedAt(t, "the stream's wait after the last piece", polls.Now().Add(goingStreamPoll))
	if _, err := endGoingRun(context.Background(), database.Pool, id, going.End(3, 0)); err != nil {
		t.Fatal(err)
	}
	polls.Advance(goingStreamPoll)
	testwait.Receive(t, "the stream's end after the answer's ending", served)

	frames := streamedFrames(t, sink.text())
	requireAnswerTree(t, "the stream of a reader that came first", rig.storedFrames(t, id), frames,
		answerTreeOf([]string{"Three open children"}))
}
