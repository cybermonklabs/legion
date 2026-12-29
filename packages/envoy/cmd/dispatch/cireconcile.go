//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7179
//envoyboundary:allow import github.com/sjawhar/envoy/internal/cistore dispatch://INFRA-7179
//envoyboundary:allow handle bus.Client.Connection dispatch://INFRA-7179
//envoyboundary:allow handle bus.Client.JS dispatch://INFRA-7179
package main

import (
	"context"
	"errors"
	"log/slog"
	"strconv"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/cireconcile"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/logging"
)

type registeredInstance struct{ id atomic.Pointer[string] }

func (r *registeredInstance) set(id string) { r.id.Store(&id) }

func (r *registeredInstance) get() string {
	if id := r.id.Load(); id != nil {
		return *id
	}
	return ""
}

func ciReconciler(natsClient *bus.Client, database *store.Store, app *auth.AppConfig, apiBase, verdict string,
	interval time.Duration, instance *registeredInstance, counted *githubrate.Counter, conditional *githubapp.ConditionalReads,
	requests *cistore.VerifyWatch, recordClock clock.Clock) (*cireconcile.Reconciler, error) {
	if natsClient == nil {
		return nil, nil
	}
	limits := ratelimit.New(database.Pool)
	github, err := githubapp.New(app, apiBase, githubapp.WithLimits(limits), githubapp.WithRateCounter(counted),
		githubapp.WithConditionalReads(conditional))
	if err != nil || github == nil {
		return nil, err
	}
	logger := ciReconcileLogger()
	windowApp := ""
	if app.ID > 0 {
		windowApp = strconv.FormatInt(app.ID, 10)
	}
	opts := []cistore.WriterOption{
		cistore.WithWriterMergeApps(windowApp, strconv.FormatInt(mergewindow.MergeBotApp, 10)),
		cistore.WithWriterClock(recordClock),
	}
	open := func() (cireconcile.Writer, error) {
		if !natsClient.Connected() {
			return nil, errors.New("NATS is not connected, so the CI record writer cannot be bound yet")
		}
		writer, err := cistore.OpenWriter(natsClient.Connection(), natsClient.JS(), logger, requests, opts...)
		if err != nil {
			return nil, err
		}
		return writer, nil
	}
	return &cireconcile.Reconciler{
		Pool:         database.Pool,
		GitHub:       github,
		Limits:       limits,
		Open:         open,
		VerdictAppID: verdict,
		Logger:       slog.Default(),
		Pace:         cireconcile.RequestPace,
		PassTimeout:  interval,
		Instance:     instance.get,
	}, nil
}

func ciRecordReaders(client *bus.Client, settlerOpts ...cistore.ReaderOption) (window, settler *cistore.ClientReader) {
	return cistore.NewClientReader(client), cistore.NewClientReader(client, append([]cistore.ReaderOption{cistore.WithSettlerLookup()}, settlerOpts...)...)
}

func startCIRecordRevisions(ctx context.Context, client *bus.Client) *cistore.RecordRevisions {
	revisions := cistore.NewRecordRevisions(client, clock.Real())
	go revisions.Run(ctx)
	return revisions
}

type ciRecordStamps struct{ records *cistore.ClientReader }

func (s ciRecordStamps) Stamp(ctx context.Context, owner, repo, number, sha string) (api.CIStamp, bool, error) {
	state, found, err := s.records.Head(ctx, owner, repo, number, sha)
	if err != nil || !found {
		return api.CIStamp{}, false, err
	}
	return api.CIStamp{VerifiedRev: state.VerifiedRev, VerifiedStream: state.VerifiedStream}, true, nil
}

const ciVerifyWatchEnd = 5 * time.Second

func newCIVerifyWatch() *cistore.VerifyWatch {
	return cistore.NewVerifyWatch(ciReconcileLogger())
}

// ciReconcileLogger is the logger the CI reconcile's record writers and its verify watch log
// through, which cistore takes as a *logging.Logger: built over the default logger's handler, so
// its lines are the process's one form with machine_id ci-reconcile beside each.
func ciReconcileLogger() *logging.Logger {
	return logging.NewWithHandler("ci-reconcile", slog.Default().Handler())
}

func endCIVerifyWatch(clk clock.Clock, end func(context.Context), exitDeadline time.Time) {
	now := clk.Now()
	if !exitDeadline.IsZero() && !now.Before(exitDeadline) {
		slog.Warn("dispatch: CI verify watch end skipped at exit", "deadline", exitDeadline)
		return
	}
	deadline := now.Add(ciVerifyWatchEnd)
	if !exitDeadline.IsZero() && exitDeadline.Before(deadline) {
		deadline = exitDeadline
	}
	ctx, cancel := clk.WithDeadline(context.Background(), deadline)
	defer cancel()
	_, answered, err := bus.Bounded(ctx, nil, func() (struct{}, error) {
		end(ctx)
		return struct{}{}, nil
	})
	if !answered {
		slog.Warn("dispatch: CI verify watch end timed out at exit", "error", err)
	}
}
