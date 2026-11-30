package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

// goingV2StreamEvents are the events GET /api/v2/going-requests/{id}/stream writes, and the only
// ones.
var goingV2StreamEvents = []string{contracts.GoingEventText, contracts.GoingEventItem, contracts.GoingEventCut,
	contracts.GoingEventChanged, contracts.GoingEventNone, contracts.GoingEventEnd, contracts.GoingEventError}

// refusedThenCorrected is the frames, before its ending, of a run whose first answer the check
// refused after some of it streamed: the decision (sequence 1), the refused answer's two text
// frames and its item (2 to 4), the replace frame that voids them (5), the corrected answer's
// two text frames and its item (6 to 8), and its block and roster frames (9 and 10).
var refusedThenCorrected = []going.Event{
	{Name: contracts.GoingEventDecision, Data: goingDecision{Action: "none", Line: "ask", Context: "none"}},
	going.Text("For DEMO, "),
	going.Text("Dispatch holds no answer."),
	going.Item(going.Hit{Kind: "issue", ID: "DEMO-1", Title: "The refused answer's issue", Href: "/issues/DEMO-1"}),
	going.Replace(),
	going.Text("Two sessions "),
	going.Text("work on DEMO now."),
	going.Item(going.Hit{Kind: "issue", ID: "DEMO-2", Title: "The corrected answer's issue", Href: "/issues/DEMO-2"}),
	{Name: contracts.GoingEventBlock, Data: map[string]any{"kind": "table"}},
	{Name: contracts.GoingEventRoster, Data: map[string]any{"age_ms": 0, "source": "live"}},
}

// correctedAnswer is the text the corrected answer of refusedThenCorrected writes.
const correctedAnswer = "Two sessions work on DEMO now."

// recordRefusedThenCorrected records one of alice's runs and stores refusedThenCorrected as its
// frames, with no ending.
func recordRefusedThenCorrected(t *testing.T, rig goingRoutesRig) goingRequest {
	t.Helper()
	ctx := context.Background()
	run, err := rig.server.recordGoingRequest(ctx, goingAsker, "DEMO", "who is working on DEMO")
	if err != nil {
		t.Fatalf("record the run: %v", err)
	}
	for _, frame := range refusedThenCorrected {
		if _, err := rig.server.appendGoingEvent(ctx, run.ID, frame); err != nil {
			t.Fatalf("append %s: %v", frame.Name, err)
		}
	}
	return run
}

// streamV2 reads one run's stream through /api/v2 as login, resuming after lastEventID when it is
// not empty.
func (rig goingRoutesRig) streamV2(t *testing.T, id, login, lastEventID string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(http.MethodGet, "/api/v2/going-requests/"+id+"/stream", nil)
	request.Header.Set("X-Dispatch-User", login)
	if lastEventID != "" {
		request.Header.Set("Last-Event-ID", lastEventID)
	}
	response := httptest.NewRecorder()
	rig.handler.ServeHTTP(response, request)
	return response
}

// storedFramesText is the stream text of the run's stored frames of the sequences named, in that
// order, each as a stream writes a frame: its sequence as the id, its name as the event and the
// stored JSON as the data.
func storedFramesText(t *testing.T, rig goingRoutesRig, id string, sequences ...int) string {
	t.Helper()
	stored, _, err := rig.server.readGoingStream(context.Background(), id, 0)
	if err != nil {
		t.Fatalf("read the run's frames: %v", err)
	}
	var text strings.Builder
	for _, sequence := range sequences {
		at := slices.IndexFunc(stored, func(frame goingEvent) bool { return frame.Sequence == sequence })
		if at < 0 {
			t.Fatalf("the run stored no frame %d", sequence)
		}
		data, err := json.Marshal(stored[at].Event.Data)
		if err != nil {
			t.Fatalf("marshal frame %d: %v", sequence, err)
		}
		fmt.Fprintf(&text, "id: %d\nevent: %s\ndata: %s\n\n", sequence, stored[at].Event.Name, data)
	}
	return text.String()
}

// v2StreamFrame is one frame a /api/v2 stream wrote: its event name and its data.
type v2StreamFrame struct {
	name string
	data string
}

// v2StreamFramesOf is each frame of a stream's body, its event name and its data, in order.
func v2StreamFramesOf(body string) []v2StreamFrame {
	var frames []v2StreamFrame
	for block := range strings.SplitSeq(body, "\n\n") {
		var frame v2StreamFrame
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
	return frames
}

// GET /api/v2/going-requests/{id}/stream writes an answer once it is final, in /api/v2's events
// alone: of a run whose first answer the check refused after some of it streamed, the frames
// after the replace frame and then the ending, each under its stored sequence, and no replace,
// decision, block or roster frame, so the text it writes is the corrected answer alone. GET
// /api/v1/going/requests/{id}/stream writes every stored frame, the replace among them. A /api/v2
// reader that resumes inside the refused answer is written the same final frames, one that
// resumes inside them the rest of them, and one that holds the ending nothing.
func TestTheV2StreamWritesTheFinalAnswerAloneInItsOwnEvents(t *testing.T) {
	t.Parallel()
	rig := newGoingRoutesRig(t, nil)
	run := recordRefusedThenCorrected(t, rig)
	ending, err := rig.server.endGoingRun(context.Background(), run.ID, going.End(5, 1))
	if err != nil {
		t.Fatalf("end the run: %v", err)
	}
	if ending.Sequence != len(refusedThenCorrected)+1 {
		t.Fatalf("the ending took sequence %d, want %d", ending.Sequence, len(refusedThenCorrected)+1)
	}

	v2 := rig.streamV2(t, run.ID, "alice", "")
	if v2.Code != http.StatusOK {
		t.Fatalf("GET /api/v2/going-requests/{id}/stream: status=%d body=%s", v2.Code, v2.Body.String())
	}
	if kind := v2.Header().Get("Content-Type"); kind != "text/event-stream" {
		t.Errorf("Content-Type = %q, want text/event-stream", kind)
	}
	var text strings.Builder
	for _, frame := range v2StreamFramesOf(v2.Body.String()) {
		if !slices.Contains(goingV2StreamEvents, frame.name) {
			t.Errorf("the /api/v2 stream wrote a %s frame, want only %v", frame.name, goingV2StreamEvents)
		}
		if frame.name != contracts.GoingEventText {
			continue
		}
		var data struct {
			Text string `json:"text"`
		}
		if err := json.Unmarshal([]byte(frame.data), &data); err != nil {
			t.Fatalf("decode the text frame %s: %v", frame.data, err)
		}
		text.WriteString(data.Text)
	}
	if got := text.String(); got != correctedAnswer {
		t.Errorf("the /api/v2 stream's text frames joined are %q, want the corrected answer alone, %q", got, correctedAnswer)
	}
	if want := storedFramesText(t, rig, run.ID, 6, 7, 8, ending.Sequence); v2.Body.String() != want {
		t.Fatalf("the /api/v2 stream wrote\n%q\nwant the frames after the replace and the ending\n%q", v2.Body.String(), want)
	}

	v1 := rig.stream(t, run.ID, "alice", "")
	if want := storedFramesText(t, rig, run.ID, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, ending.Sequence); v1.Body.String() != want {
		t.Fatalf("the /api/v1 stream wrote\n%q\nwant every stored frame, the replace among them\n%q", v1.Body.String(), want)
	}

	for _, resumed := range []struct {
		from string
		want []int
	}{
		{"2", []int{6, 7, 8, ending.Sequence}},
		{"6", []int{7, 8, ending.Sequence}},
		{fmt.Sprint(ending.Sequence), nil},
	} {
		response := rig.streamV2(t, run.ID, "alice", resumed.from)
		if want := storedFramesText(t, rig, run.ID, resumed.want...); response.Code != http.StatusOK || response.Body.String() != want {
			t.Errorf("the /api/v2 stream resumed after %s wrote %q (status %d), want %q",
				resumed.from, response.Body.String(), response.Code, want)
		}
	}
}

// A /api/v2 reader that opens while the run is still answering is written nothing until the
// run's ending is stored: it has read every frame stored before it opened, the refused answer and
// its correction among them, and written none of them. Once the ending is stored it is written
// the corrected answer's frames and the ending, and its stream ends.
func TestTheV2StreamWritesNothingBeforeTheRunsEnding(t *testing.T) {
	t.Parallel()
	rig := newGoingRoutesRig(t, nil)
	run := recordRefusedThenCorrected(t, rig)

	sink := &goingStreamSink{header: http.Header{}, flushed: make(chan struct{}, 4)}
	request := httptest.NewRequest(http.MethodGet, "/api/v2/going-requests/"+run.ID+"/stream", nil)
	request.Header.Set("X-Dispatch-User", "alice")
	served := make(chan struct{})
	go func() {
		defer close(served)
		rig.handler.ServeHTTP(sink, request)
	}()
	testwait.Receive(t, "the stream's headers (its first flush)", sink.flushed)
	// The second poll the reader is seen in begins only once the one before it was handled, and
	// that one read every frame the run holds.
	awaitGoingStatePoll(t, rig, "a poll")
	awaitGoingStatePoll(t, rig, "the poll after it")
	if got := sink.text(); got != "" {
		t.Fatalf("before the run's ending the /api/v2 stream wrote %q, want nothing", got)
	}

	ending, err := rig.server.endGoingRun(context.Background(), run.ID, going.End(5, 1))
	if err != nil {
		t.Fatalf("end the run: %v", err)
	}
	testwait.Receive(t, "the stream's end once its run's ending was stored", served)
	if want := storedFramesText(t, rig, run.ID, 6, 7, 8, ending.Sequence); sink.text() != want {
		t.Fatalf("once the run ended the /api/v2 stream wrote\n%q\nwant the frames after the replace and the ending\n%q", sink.text(), want)
	}
}

// awaitGoingStatePoll holds going_requests until an open stream's state read waits on it, and
// then lets that read go: the stream is then in one of its polls, and has handled every frame of
// the polls before it.
func awaitGoingStatePoll(t *testing.T, rig goingRoutesRig, what string) {
	t.Helper()
	ctx := context.Background()
	lock, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("open the transaction that holds going_requests: %v", err)
	}
	defer lock.Rollback(ctx)
	if _, err := lock.Exec(ctx, `lock table going_requests in access exclusive mode`); err != nil {
		t.Fatalf("lock going_requests: %v", err)
	}
	waitUntil(t, "the stream's state read waiting on going_requests ("+what+")", func() bool {
		var waiting int
		if err := rig.database.Pool.QueryRow(ctx, `
			select count(*) from pg_locks where relation = 'going_requests'::regclass and not granted
			  and database = (select oid from pg_database where datname = current_database())
		`).Scan(&waiting); err != nil {
			t.Fatalf("read what is waiting on going_requests: %v", err)
		}
		return waiting > 0
	})
}
