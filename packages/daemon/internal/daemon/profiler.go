package daemon

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/pprof"
)

// startProfiler serves profiling endpoints only on IPv4 loopback. A bind failure does not stop the daemon.
func startProfiler(ctx context.Context, port int, log *slog.Logger, listen func(string, string) (net.Listener, error)) (addr string, stop func()) {
	address := fmt.Sprintf("127.0.0.1:%d", port)
	if listen == nil {
		listen = net.Listen
	}
	listener, err := listen("tcp4", address)
	if err != nil {
		log.Error("profiler: cannot listen", "address", address, "error", err)
		return "", func() {}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/debug/pprof/", pprof.Index)
	mux.HandleFunc("/debug/pprof/cmdline", pprof.Cmdline)
	mux.HandleFunc("/debug/pprof/profile", pprof.Profile)
	mux.HandleFunc("/debug/pprof/symbol", pprof.Symbol)
	mux.HandleFunc("/debug/pprof/trace", pprof.Trace)
	server := &http.Server{Handler: mux}
	closeServer := func() {
		_ = server.Close()
		_ = listener.Close()
	}
	stopOnCancel := context.AfterFunc(ctx, closeServer)
	go func() {
		if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) && !errors.Is(err, net.ErrClosed) {
			log.Error("profiler: serve failed", "address", listener.Addr().String(), "error", err)
		}
	}()
	return listener.Addr().String(), func() {
		stopOnCancel()
		closeServer()
	}
}

func startConfiguredProfiler(ctx context.Context, port, worker int, log *slog.Logger, listen func(string, string) (net.Listener, error)) (string, func()) {
	if port == 0 {
		return "", func() {}
	}
	if port > 0 && port == worker {
		log.Error("profiler: cannot listen", "address", fmt.Sprintf("127.0.0.1:%d", port), "error", "profiler port matches worker stream port")
		return "", func() {}
	}
	return startProfiler(ctx, port, log, listen)
}
