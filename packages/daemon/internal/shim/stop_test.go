package shim_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestTheShimsStopCancelsTheTaskDeliveryCheck(t *testing.T) {
	t.Parallel()
	requested, cancelled := make(chan struct{}), make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/legion/v1/claims/task" {
			http.NotFound(w, r)
			return
		}
		if _, err := io.Copy(io.Discard, r.Body); err != nil {
			t.Error(err)
			return
		}
		close(requested)
		<-r.Context().Done()
		close(cancelled)
	}))
	t.Cleanup(server.Close)

	path := socketPath(t)
	daemon := listen(t, path)
	child := newOMP(t, "FAKE_OMP_IGNORE_SIGTERM=1")
	cfg := config(t, path, child)
	cfg.Env = append(cfg.Env, "LEGION_GENERATION=1", "LEGION_DAEMON_URL="+server.URL)
	clock := newClock()
	r := run(t, cfg, clock)
	t.Cleanup(server.CloseClientConnections)
	p := daemon.accept(t)
	p.open(t)

	p.sendLine(t, `{"type":"prompt","id":"stopping","deliveryId":"delivery-1","message":"work","taskLaunch":{"issue":"INFRA-945","task":"implementation","attempt":"attempt-1","launch":1}}`)
	testwait.Eventually(t, "the shim's task delivery check to reach the daemon", func() bool {
		return channelClosed(requested)
	})
	r.cancel()
	testwait.Eventually(t, "the shim to cancel the task delivery check while the child is in its stop grace", func() bool {
		return channelClosed(cancelled)
	})
	if r.exited() {
		t.Fatal("the shim exited before the child's stop grace elapsed")
	}
	clock.next(t, grace).elapse()
	r.awaitExit(t)
	if got := child.received(t); len(got) != 0 {
		t.Fatalf("the stopped agent received %#v, want no task prompt", got)
	}
}

func channelClosed(done <-chan struct{}) bool {
	select {
	case <-done:
		return true
	default:
		return false
	}
}
