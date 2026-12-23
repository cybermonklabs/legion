package stream

import (
	"net/http"

	"github.com/sjawhar/legion/daemon/internal/clock"
	"github.com/sjawhar/legion/daemon/internal/stream/transport"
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
