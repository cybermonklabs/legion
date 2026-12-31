package main

import (
	"context"
	"expvar"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/pprof"
	"strconv"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
)

const pprofBodyLimit = 1 << 10

func pprofAddress(env settingValues) (string, error) {
	port, set, err := integerSetting(env, "DISPATCH_PPROF_PORT")
	if err != nil || !set {
		return "", err
	}
	return net.JoinHostPort("127.0.0.1", strconv.FormatInt(port, 10)), nil
}

func pprofHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/debug/pprof/", pprof.Index)
	mux.HandleFunc("/debug/pprof/cmdline", pprof.Cmdline)
	mux.HandleFunc("/debug/pprof/profile", pprof.Profile)
	mux.HandleFunc("/debug/pprof/trace", pprof.Trace)
	mux.Handle("/debug/vars", expvar.Handler())
	return http.MaxBytesHandler(mux, pprofBodyLimit)
}

func publishRoomFigures(service *docs.Service) {
	expvar.Publish("dispatch_rooms", expvar.Func(func() any { return service.RoomFigures() }))
}

func startPprof(ctx context.Context, addr string) (net.Addr, error) {
	if addr == "" {
		return nil, nil
	}
	listener, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("DISPATCH_PPROF_PORT: listen on %s: %w", addr, err)
	}
	server := &http.Server{Handler: pprofHandler(), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		_ = server.Close()
	}()
	go func() {
		if err := server.Serve(listener); err != nil && err != http.ErrServerClosed {
			slog.Error("dispatch: pprof listener stopped", "addr", addr, "error", err)
		}
	}()
	slog.Info("dispatch: pprof listening", "addr", listener.Addr().String())
	return listener.Addr(), nil
}
