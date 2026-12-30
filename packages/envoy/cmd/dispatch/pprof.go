package main

import (
	"context"
	"expvar"
	"fmt"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/http/pprof"
	"runtime/metrics"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

func pprofAddress(env settingValues) (string, error) {
	raw := strings.TrimSpace(env.get("DISPATCH_PPROF_PORT"))
	if raw == "" {
		return "", nil
	}
	if raw == "0" {
		return net.JoinHostPort("127.0.0.1", "0"), nil
	}
	port, err := parsePort("DISPATCH_PPROF_PORT", raw)
	if err != nil {
		return "", err
	}
	return net.JoinHostPort("127.0.0.1", strconv.Itoa(port)), nil
}

func pprofHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/debug/pprof/", pprof.Index)
	mux.HandleFunc("/debug/pprof/cmdline", pprof.Cmdline)
	mux.HandleFunc("/debug/pprof/profile", pprof.Profile)
	mux.HandleFunc("/debug/pprof/symbol", pprof.Symbol)
	mux.HandleFunc("/debug/pprof/trace", pprof.Trace)
	mux.Handle("/debug/vars", expvar.Handler())
	return mux
}

// goRuntimeFigures are the counts of the Go runtime that /debug/vars publishes as go_runtime: how
// long goroutines waited to run once they could, what the collector took of the CPU and of the
// program's time, and what the program allocated and kept.
var goRuntimeFigures = []string{
	"/cpu/classes/gc/mark/assist:cpu-seconds",
	"/cpu/classes/gc/mark/dedicated:cpu-seconds",
	"/cpu/classes/gc/mark/idle:cpu-seconds",
	"/cpu/classes/gc/pause:cpu-seconds",
	"/cpu/classes/user:cpu-seconds",
	"/gc/cycles/total:gc-cycles",
	"/gc/heap/allocs:bytes",
	"/gc/heap/live:bytes",
	"/sched/latencies:seconds",
	"/sched/pauses/total/gc:seconds",
}

func init() {
	expvar.Publish("go_runtime", expvar.Func(readGoRuntimeFigures))
}

// goRuntimeFigure is one of goRuntimeFigures: a value, or a histogram's counts with the upper
// bound of each bucket, the largest finite float for the bucket that has none.
type goRuntimeFigure struct {
	Value  float64   `json:"value"`
	Counts []uint64  `json:"counts,omitempty"`
	Upper  []float64 `json:"upper,omitempty"`
}

func readGoRuntimeFigures() any {
	samples := make([]metrics.Sample, len(goRuntimeFigures))
	for i, name := range goRuntimeFigures {
		samples[i].Name = name
	}
	metrics.Read(samples)
	figures := make(map[string]goRuntimeFigure, len(samples))
	for _, sample := range samples {
		switch sample.Value.Kind() {
		case metrics.KindUint64:
			figures[sample.Name] = goRuntimeFigure{Value: float64(sample.Value.Uint64())}
		case metrics.KindFloat64:
			figures[sample.Name] = goRuntimeFigure{Value: sample.Value.Float64()}
		case metrics.KindFloat64Histogram:
			histogram := sample.Value.Float64Histogram()
			upper := make([]float64, len(histogram.Counts))
			for i := range upper {
				upper[i] = min(histogram.Buckets[i+1], math.MaxFloat64)
			}
			figures[sample.Name] = goRuntimeFigure{Counts: histogram.Counts, Upper: upper}
		}
	}
	return figures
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
