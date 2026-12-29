package api

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/httpanswer"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func answerSocketServer(t *testing.T, handler http.Handler, options httpanswer.Options) (*httptest.Server, <-chan time.Time) {
	t.Helper()
	server := httptest.NewUnstartedServer(httpanswer.Wrap(handler, options))
	server.Config.ConnContext = func(ctx context.Context, conn net.Conn) context.Context {
		if tcp, ok := conn.(*net.TCPConn); ok {
			_ = tcp.SetWriteBuffer(4096)
		}
		return ctx
	}
	closed := make(chan time.Time, 8)
	server.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateClosed {
			select {
			case closed <- time.Now():
			default:
			}
		}
	}
	server.Start()
	testcleanup.Add(t, server.Close)
	return server, closed
}

func sendAnswerRequest(t *testing.T, server *httptest.Server, path string) *net.TCPConn {
	t.Helper()
	conn, err := net.DialTCP("tcp", nil, server.Listener.Addr().(*net.TCPAddr))
	if err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { _ = conn.Close() })
	if err := conn.SetReadBuffer(4096); err != nil {
		t.Fatal(err)
	}
	if err := conn.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := fmt.Fprintf(conn, "GET %s HTTP/1.1\r\nHost: localhost\r\nX-Dispatch-User: alice\r\n\r\n", path); err != nil {
		t.Fatal(err)
	}
	return conn
}

func openAnswerStream(t *testing.T, handler http.Handler, bounds httpanswer.Bounds, logger *slog.Logger, path string) (*bufio.Reader, *http.Response, <-chan time.Time) {
	t.Helper()
	server, closed := answerSocketServer(t, handler, httpanswer.Options{Bounds: bounds, Logger: logger})
	response, err := http.ReadResponse(bufio.NewReader(sendAnswerRequest(t, server, path)), nil)
	if err != nil || response.StatusCode != 200 {
		t.Fatalf("stream %s = %v %v", path, response, err)
	}
	return bufio.NewReader(response.Body), response, closed
}

type frameFlushRecorder struct {
	*httptest.ResponseRecorder
	flushedAfter []int
}

func (w *frameFlushRecorder) Flush() {
	w.flushedAfter = append(w.flushedAfter, strings.Count(w.Body.String(), "\n\n"))
	w.ResponseRecorder.Flush()
}

// TestHTTPAnswerGoingRunStreamFlushesEachFrame proves that the going-run stream flushes each
// frame before it writes the next, so the client gets each frame without waiting for the rest of
// its batch.
func TestHTTPAnswerGoingRunStreamFlushesEachFrame(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	run := startCommandBarRun(t, handler, "alice")
	lease, err := goingrun.Claim(t.Context(), database.Pool, "worker", 1)
	if err != nil || lease == nil || lease.ID != run {
		t.Fatalf("claim run: %+v, %v", lease, err)
	}
	if _, err := goingrun.Append(t.Context(), database.Pool, run, lease.LeaseToken, []goingrun.Frame{
		{Name: "text", Data: []byte(`{"text":"first"}`)},
		{Name: "text", Data: []byte(`{"text":"second"}`)},
	}); err != nil {
		t.Fatal(err)
	}
	if res := dispatchRequest(t, handler, http.MethodPut, commandBarRuns+"/"+run+"/state", map[string]string{"state": "stopped"}, "alice"); res.Code != http.StatusOK {
		t.Fatalf("stop run: status=%d body=%s", res.Code, res.Body)
	}
	recorder := &frameFlushRecorder{ResponseRecorder: httptest.NewRecorder()}
	handler.ServeHTTP(recorder, newDispatchRequest(t, http.MethodGet, commandBarRuns+"/"+run+"/events", nil, "alice"))
	frames := strings.Count(recorder.Body.String(), "\n\n")
	if recorder.Code != http.StatusOK || frames != 3 {
		t.Fatalf("the stopped run's stream = %d with %d frames, want 200 with its two text frames and its end: %s", recorder.Code, frames, recorder.Body)
	}
	for frame := 1; frame <= frames; frame++ {
		if !slices.Contains(recorder.flushedAfter, frame) {
			t.Fatalf("the going-run stream flushed after %v frames, never right after frame %d of %d", recorder.flushedAfter, frame, frames)
		}
	}
}

func TestHTTPAnswerBothGoingStreamsOutliveWholeAndCutBlockedFrames(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"request", "run"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			const whole = 50 * time.Millisecond
			const frameBound = 150 * time.Millisecond
			logged := &logtest.Buffer{}
			logger := slog.New(slog.NewTextHandler(logged, nil))
			handler, database, _, served := newRegisteredTestServer(t, testServerOptions{clock: clocktest.Held(), logger: logger})
			var path, id string
			if name == "request" {
				run, err := served.recordGoingRequest(t.Context(), goingAsker, "", "a transport answer")
				if err != nil {
					t.Fatal(err)
				}
				id, path = run.ID, "/api/v2/going-requests/"+run.ID+"/stream"
			} else {
				id = startCommandBarRun(t, handler, "alice")
				path = commandBarRuns + "/" + id + "/events"
			}
			appendFrame := func(text string) {
				t.Helper()
				if name == "request" {
					if _, err := appendGoingEvent(t.Context(), database.Pool, id, going.Text(text)); err != nil {
						t.Fatal(err)
					}
					return
				}
				data, err := json.Marshal(map[string]string{"text": text})
				if err != nil {
					t.Fatal(err)
				}
				if _, err := database.Pool.Exec(t.Context(), `insert into going_run_events(run_id, sequence, name, data) values ($1, coalesce((select max(sequence)+1 from going_run_events where run_id=$1),1), 'reply', $2::jsonb)`, id, data); err != nil {
					t.Fatal(err)
				}
				served.goingRunEvents.Notify(id)
			}
			appendFrame("healthy frame")
			reader, response, closed := openAnswerStream(t, handler, httpanswer.Bounds{Whole: whole, EventFrame: frameBound}, logger, path)
			until := time.Now().Add(3 * whole)
			for time.Now().Before(until) {
				for {
					line, err := reader.ReadString('\n')
					if err != nil {
						t.Fatalf("healthy stream cut: %v", err)
					}
					if strings.HasPrefix(line, "data: ") {
						break
					}
				}
				appendFrame("healthy frame")
			}
			appendFrame(strings.Repeat("x", 8<<20))
			expired := time.NewTimer(frameBound + time.Second)
			defer expired.Stop()
			select {
			case <-closed:
			case <-expired.C:
				t.Fatal("going stream did not cut its blocked frame")
			}
			if _, err := io.Copy(io.Discard, response.Body); err == nil {
				t.Fatal("blocked stream unexpectedly completed")
			}
			if !strings.Contains(logged.String(), "cut=write_deadline") || !strings.Contains(logged.String(), "aborted=true") {
				t.Fatalf("going stream deadline row = %s", logged.String())
			}
		})
	}
}

type draftFrameWriteObserver struct {
	http.ResponseWriter
	started chan<- time.Time
}

func (w *draftFrameWriteObserver) Write(body []byte) (int, error) {
	if len(body) >= 8<<20 {
		w.started <- time.Now()
	}
	return w.ResponseWriter.Write(body)
}

func (w *draftFrameWriteObserver) FlushError() error {
	return http.NewResponseController(w.ResponseWriter).Flush()
}

func (w *draftFrameWriteObserver) Flush() { _ = w.FlushError() }

func (w *draftFrameWriteObserver) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// A model-draft stream is an event stream: a reader that keeps reading is not cut at the
// whole-answer bound, nor by a pause between frames longer than the frame bound, and gets the end
// frame, and a reader that stops is cut within the frame bound.
func TestHTTPAnswerModelDraftStreamOutlivesWholeAndCutsABlockedFrame(t *testing.T) {
	t.Parallel()
	const whole = 300 * time.Millisecond
	const frameBound = 500 * time.Millisecond
	bounds := httpanswer.Bounds{Whole: whole, EventFrame: frameBound}
	logged := &logtest.Buffer{}
	logger := slog.New(slog.NewTextHandler(logged, nil))
	rig := newRewriteRigWith(t, []string{"steer"}, rewriteRigOptions{logger: logger})
	steady, blocked := rig.ask(rewriteQuestion), rig.ask(rewriteQuestion)
	rig.pressStopped(steady)
	rig.pressStopped(blocked)
	setDraft := func(id, text string) {
		t.Helper()
		if _, err := rig.database.Pool.Exec(t.Context(), `update ask_rewrites set draft = $2 where ask_id = $1::uuid`, id, text); err != nil {
			t.Fatal(err)
		}
	}
	readFrame := func(reader *bufio.Reader) string {
		t.Helper()
		var block strings.Builder
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				t.Fatalf("the draft stream was cut before its next frame: %v", err)
			}
			if line == "\n" {
				return streamFrames(block.String())[0]
			}
			block.WriteString(line)
		}
	}
	path := func(id string) string { return "/api/v2/asks/" + id + "/rewrites/stream" }

	setDraft(steady, "draft 0")
	reader, _, _ := openAnswerStream(t, rig.handler, bounds, logger, path(steady))
	until := time.Now().Add(3 * whole)
	for n := 1; ; n++ {
		if frame := readFrame(reader); !strings.HasPrefix(frame, "draft ") {
			t.Fatalf("frame %d of the steady stream = %q, want a draft", n, frame)
		}
		if !time.Now().Before(until) {
			break
		}
		setDraft(steady, fmt.Sprintf("draft %d", n))
	}
	paused := time.NewTimer(frameBound + draftStreamPoll)
	defer paused.Stop()
	<-paused.C
	setDraft(steady, "the draft after a pause")
	if frame := readFrame(reader); frame != `draft {"body":"the draft after a pause"}` {
		t.Fatalf("the steady stream's frame after a pause longer than its frame bound = %q, want the new draft", frame)
	}
	rig.ageHeartbeat(steady, runHeartbeatLapse+time.Second)
	if frame := readFrame(reader); frame != "end {}" {
		t.Fatalf("the steady stream's frame after its run stopped = %q, want the end frame", frame)
	}

	setDraft(blocked, "draft 0")
	frameWriteStarted := make(chan time.Time, 1)
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rig.handler.ServeHTTP(&draftFrameWriteObserver{ResponseWriter: w, started: frameWriteStarted}, r)
	})
	reader, response, closed := openAnswerStream(t, handler, bounds, logger, path(blocked))
	if frame := readFrame(reader); !strings.HasPrefix(frame, "draft ") {
		t.Fatalf("the blocked stream's first frame = %q, want a draft", frame)
	}
	setDraft(blocked, strings.Repeat("x", 8<<20))
	started := testwait.Receive(t, "the large draft frame to reach its response write", frameWriteStarted)
	const cutWithin = frameBound + time.Second
	expired := time.NewTimer(time.Until(started.Add(cutWithin)))
	defer expired.Stop()
	var ended time.Time
	select {
	case ended = <-closed:
	case <-expired.C:
		select {
		case ended = <-closed:
		default:
			t.Fatal("the draft stream did not cut its blocked frame")
		}
	}
	if elapsed := ended.Sub(started); elapsed > cutWithin {
		t.Fatalf("the draft stream cut its blocked frame after %s, want within %s of its write", elapsed, cutWithin)
	}
	if _, err := io.Copy(io.Discard, response.Body); err == nil {
		t.Fatal("the blocked draft stream unexpectedly completed")
	}
	rows := 0
	for _, line := range strings.Split(logged.String(), "\n") {
		if !strings.Contains(line, `msg="dispatch: request"`) || !strings.Contains(line, " path="+path(blocked)+" ") {
			continue
		}
		rows++
		if !strings.Contains(line, "status=200") || !strings.Contains(line, "cut=write_deadline") || !strings.Contains(line, "aborted=true") {
			t.Fatalf("the draft stream's deadline row = %s", line)
		}
	}
	if rows != 1 {
		t.Fatalf("the blocked draft stream has %d access rows, want one: %s", rows, logged.String())
	}
}
