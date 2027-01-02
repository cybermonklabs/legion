package stream

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/daemon/internal/stream/transport"
	"github.com/cybermonklabs/legion/packages/envoy/clock"
)

func (l *Listener) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if l.isClosed() {
		http.Error(w, "worker stream is closed", http.StatusServiceUnavailable)
		return
	}
	nc, err := transport.Upgrade(w, r, clock.Real())
	if err == nil && l.trackOrClose(nc) {
		l.serve(nc)
	}
}
