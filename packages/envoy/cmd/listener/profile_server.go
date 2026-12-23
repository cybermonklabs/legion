package main

import (
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/pprof"
	"time"

	"github.com/sjawhar/envoy/internal/config"
	"github.com/sjawhar/envoy/internal/logging"
)

// profileListeningLine is the message of the line that names the profile server's bound address
// in its addr field, the port a kernel chose for ENVOY_PROFILE_PORT=0 among them.
const profileListeningLine = "envoy-listener profile listening"

// profileReadHeaderTimeout bounds the wait for a profile request's header, as the API server's
// own ReadHeaderTimeout bounds its routes', so a connection that sends none holds nothing open.
// The server sets no write timeout: a CPU profile or a trace answers only after the seconds it
// asked for.
const profileReadHeaderTimeout = 10 * time.Second

// profileHandler serves net/http/pprof's index (/debug/pprof/, which also serves heap and the
// other named profiles), cmdline, profile (a CPU profile), symbol and trace, on a mux of its own.
// Importing net/http/pprof registers the same handlers on http.DefaultServeMux too, which nothing
// in the listener serves: the API port and ENVOY_PROXY_PORT serve main's own mux, which answers
// 404 to every /debug/pprof path.
func profileHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/debug/pprof/", pprof.Index)
	mux.HandleFunc("/debug/pprof/cmdline", pprof.Cmdline)
	mux.HandleFunc("/debug/pprof/profile", pprof.Profile)
	mux.HandleFunc("/debug/pprof/symbol", pprof.Symbol)
	mux.HandleFunc("/debug/pprof/trace", pprof.Trace)
	return mux
}

// startProfileServer binds addr (config.Service.ProfileAddress) and serves profileHandler on it,
// logging the address it bound, and returns the server, which shutdownListener closes. An empty
// addr starts nothing and returns nil. A bind that fails is an error naming ENVOY_PROFILE_PORT, so
// a port another program holds refuses the start.
func startProfileServer(addr string, logger *logging.Logger) (*http.Server, error) {
	if addr == "" {
		return nil, nil
	}
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("bind %s: %w", config.ProfilePortEnvVar, err)
	}
	bound := listener.Addr().String()
	server := &http.Server{Handler: profileHandler(), ReadHeaderTimeout: profileReadHeaderTimeout}
	go func() {
		if err := server.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
			logger.Error("envoy-listener profile server stopped", slog.String("addr", bound), slog.String("error", err.Error()))
		}
	}()
	logger.Info(profileListeningLine, slog.String("addr", bound))
	return server, nil
}
