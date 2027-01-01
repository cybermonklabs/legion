package main

import (
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/pprof"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/config"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
)

const profileListeningLine = "envoy-listener profile listening"

const profileReadHeaderTimeout = 10 * time.Second

const profileBodyLimit = 1 << 10

func profileHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/debug/pprof/", pprof.Index)
	mux.HandleFunc("/debug/pprof/cmdline", pprof.Cmdline)
	mux.HandleFunc("/debug/pprof/profile", pprof.Profile)
	mux.HandleFunc("/debug/pprof/trace", pprof.Trace)
	return http.MaxBytesHandler(mux, profileBodyLimit)
}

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
