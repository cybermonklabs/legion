package launcher

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/agentrun"
)

const (
	ProbeAddressVariable = "LEGION_LAUNCHER_PROBE_ADDRESS"
	ProbePath            = "/readyz"
	ProbePort            = 8170

	probeOrderBound = 5 * time.Second
)

type probeHandler struct {
	managers atomic.Pointer[[]*manager]
	bound    time.Duration
}

func (h *probeHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), h.bound)
	defer cancel()
	if managers := h.managers.Load(); managers != nil {
		for _, m := range *managers {
			if !m.takesOrders(ctx) {
				http.Error(w, fmt.Sprintf("role %s takes no order of the daemon", m.role), http.StatusServiceUnavailable)
				return
			}
		}
	}
	_, _ = io.WriteString(w, "ok\n")
}

func (m *manager) takesOrders(ctx context.Context) bool {
	if !agentrun.ComesFree(ctx, &m.mu) {
		return false
	}
	var orders agentrun.Orders
	if m.child != nil {
		orders = m.child.orders
	}
	m.mu.Unlock()
	return orders == nil || orders.Taken(ctx)
}

func serveProbe(cfg Config) (handler *probeHandler, stop func()) {
	handler = &probeHandler{bound: probeOrderBound}
	if cfg.ProbeAddress == "" {
		return handler, func() {}
	}
	listener, err := net.Listen("tcp", cfg.ProbeAddress)
	if err != nil {
		_, _ = fmt.Fprintf(cfg.Stderr, "launcher: readiness probe: off reason=%v\n", err)
		return handler, func() {}
	}
	if cfg.probeServed != nil {
		cfg.probeServed(listener.Addr().String())
	}
	server := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: metadataReadTimeout,
		ReadTimeout:       metadataReadTimeout,
		IdleTimeout:       metadataIdleTimeout,
	}
	served := make(chan struct{})
	go func() {
		defer close(served)
		_ = server.Serve(listener)
	}()
	return handler, func() {
		_ = server.Close()
		<-served
	}
}
