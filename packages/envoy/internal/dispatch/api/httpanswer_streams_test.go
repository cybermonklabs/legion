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
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/dispatch/httpanswer"
	"github.com/sjawhar/envoy/internal/logtest"
)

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
			server := httptest.NewUnstartedServer(httpanswer.Wrap(handler, httpanswer.Options{Bounds: httpanswer.Bounds{Whole: whole, EventFrame: frameBound}, Logger: logger}))
			server.Config.ConnContext = func(ctx context.Context, conn net.Conn) context.Context {
				if tcp, ok := conn.(*net.TCPConn); ok {
					_ = tcp.SetWriteBuffer(4096)
				}
				return ctx
			}
			closed := make(chan struct{})
			server.Config.ConnState = func(_ net.Conn, state http.ConnState) {
				if state == http.StateClosed {
					select {
					case <-closed:
					default:
						close(closed)
					}
				}
			}
			server.Start()
			defer server.Close()
			conn, err := net.DialTCP("tcp", nil, server.Listener.Addr().(*net.TCPAddr))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = conn.Close() }()
			_ = conn.SetReadBuffer(4096)
			_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
			_, _ = fmt.Fprintf(conn, "GET %s HTTP/1.1\r\nHost: localhost\r\nX-Dispatch-User: alice\r\n\r\n", path)
			response, err := http.ReadResponse(bufio.NewReader(conn), nil)
			if err != nil || response.StatusCode != 200 {
				t.Fatalf("stream = %v %v", response, err)
			}
			reader := bufio.NewReader(response.Body)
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
