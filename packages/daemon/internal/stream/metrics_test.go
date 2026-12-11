package stream

import (
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/metrics"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

func TestWorkerStreamCountsBytesByClassAndDirection(t *testing.T) {
	t.Parallel()
	r := metrics.New("TEST", metrics.BuildInfo{}, metrics.Sets{FrameClasses: shimwire.FrameTypes()})
	h := startListener(t, harnessOptions{})
	h.listener.SetMetrics(r)
	p := h.connect(testToken)
	raw := `{"type":"unknown_frame"}` + "\n"
	p.writeRaw(raw)
	line := `{"type":"agent_start"}` + "\n"
	p.writeRaw(line)
	if _, ok := h.next().(TurnStart); !ok { t.Fatal("agent_start did not reach the listener") }
	if err := h.conn().write(shimwire.HelloAck{}); err != nil { t.Fatal(err) }
	p.expect(shimwire.TypeHelloAck)
	w := httptest.NewRecorder()
	r.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
	want := fmt.Sprintf(`legion_worker_stream_bytes_total{class="agent_start",direction="in",project="TEST"} %d`, len(line)-1)
	if !strings.Contains(w.Body.String(), want) { t.Fatalf("missing %q in scrape:\n%s", want, w.Body.String()) }
	want = fmt.Sprintf(`legion_worker_stream_bytes_total{class="raw",direction="in",project="TEST"} %d`, len(raw)-1)
	if !strings.Contains(w.Body.String(), want) { t.Fatalf("missing %q", want) }
	want = fmt.Sprintf(`legion_worker_stream_bytes_total{class="hello_ack",direction="out",project="TEST"} %d`, 2*len("{\"type\":\"hello_ack\"}\n"))
	if !strings.Contains(w.Body.String(), want) { t.Fatalf("missing %q", want) }
	want = `legion_worker_stream_connections{kind="shim",project="TEST"} 1`
	if !strings.Contains(w.Body.String(), want) { t.Fatalf("missing %q", want) }
}

func TestRefusedLiveDuplicateIsNotAReconnect(t *testing.T) {
	t.Parallel()
	r := metrics.New("TEST", metrics.BuildInfo{}, metrics.Sets{FrameClasses: shimwire.FrameTypes()})
	h := startListener(t, harnessOptions{})
	h.listener.SetMetrics(r)
	h.connect(testToken)
	second := dial(t, h.listener.Addr())
	second.hello(testToken)
	second.awaitClosed()
	w := httptest.NewRecorder()
	r.Handler().ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
	want := `legion_worker_stream_reconnects_total{kind="shim",project="TEST"} 0`
	if !strings.Contains(w.Body.String(), want) { t.Fatalf("missing %q in scrape:\n%s", want, w.Body.String()) }
}
