package launcher

import (
	"fmt"
	"io"
	"net"
	"net/http"
)

const (
	ProbeAddressVariable = "LEGION_LAUNCHER_PROBE_ADDRESS"
	ProbePath            = "/readyz"
	ProbePort            = 8170
)

func serveProbe(cfg Config) (stop func()) {
	listener, err := net.Listen("tcp", cfg.ProbeAddress)
	if err != nil {
		_, _ = fmt.Fprintf(cfg.Stderr, "launcher: readiness probe: off reason=%v\n", err)
		return func() {}
	}
	if cfg.probeServed != nil {
		cfg.probeServed(listener.Addr().String())
	}
	server := &http.Server{
		Handler:           http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok\n") }),
		ReadHeaderTimeout: metadataReadTimeout,
		ReadTimeout:       metadataReadTimeout,
		IdleTimeout:       metadataIdleTimeout,
	}
	served := make(chan struct{})
	go func() {
		defer close(served)
		_ = server.Serve(listener)
	}()
	return func() {
		_ = server.Close()
		<-served
	}
}
