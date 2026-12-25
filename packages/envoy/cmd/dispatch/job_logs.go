package main

import (
	"context"
	"log/slog"
	"os"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/joblogrefusals"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/metrics"
)

func jobLogLoop(database *store.Store, gitHub *githubapp.Client, met *metrics.Registry, calls *githubrate.Counter, wake <-chan struct{}) duty.WokenLoop {
	reader := &joblogrefusals.Reader{DB: database.Pool, GitHub: gitHub, Log: slog.New(slog.NewJSONHandler(os.Stderr, nil)),
		Reads: joblogrefusals.ReadsCounter(met)}
	if calls != nil {
		reader.Quota = calls.EnableQuotaObservation()
	}
	return duty.WokenLoop{Wake: wake, MinGap: joblogrefusals.PassGap, Pass: func(ctx context.Context) time.Time {
		return reader.Pass(githubrate.WithCaller(ctx, joblogrefusals.Caller))
	}}
}
