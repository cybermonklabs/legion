//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7179
//envoyboundary:allow import github.com/sjawhar/envoy/internal/cistore dispatch://INFRA-7179
//envoyboundary:allow import github.com/sjawhar/envoy/internal/envconf dispatch://INFRA-7179
//envoyboundary:allow handle bus.Client.Connection dispatch://INFRA-7179
//envoyboundary:allow handle bus.Client.JS dispatch://INFRA-7179
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/cireconcile"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/envconf"
	"github.com/sjawhar/envoy/internal/logging"
)

func verdictAppID(env settingValues, logger *slog.Logger) (string, error) {
	name := envconf.Renamed(env.lookup, "DISPATCH_VERDICT_APP_ID", "DISPATCH_REVIEWER_APP_ID")
	raw := strings.TrimSpace(env.get(name))
	if raw == "" {
		return "", nil
	}
	if id, err := strconv.ParseUint(raw, 10, 64); err == nil && id > 0 {
		return strconv.FormatUint(id, 10), nil
	}
	if name == "DISPATCH_REVIEWER_APP_ID" {
		logger.Warn("dispatch: DISPATCH_REVIEWER_APP_ID is not a positive decimal number; CI reconcile trusts no tester or architect runs and leaves out no verdict App's suites; set DISPATCH_VERDICT_APP_ID to the listener's ENVOY_VERDICT_APP_ID", "value", raw)
		return raw, nil
	}
	return "", fmt.Errorf("%s=%q (expected the verdict App's numeric ID)", name, raw)
}

type registeredInstance struct{ id atomic.Pointer[string] }

func (r *registeredInstance) set(id string) { r.id.Store(&id) }

func (r *registeredInstance) get() string {
	if id := r.id.Load(); id != nil {
		return *id
	}
	return ""
}

// ciReconciler builds the CI reconcile pass for the App whose key Dispatch holds, writing through
// the listener's own CI record bucket. It returns nil when the pass cannot run: no NATS to write
// its records to, or no App private key to sign the reads with. The bucket is bound by each pass
// that finds the client connected, not here, exactly as the webhook redelivery sweep's state is
// (webhookSweeper): the client connects in the background (serverBus), and a bus that is down
// at boot must not stop the boot; a pass before then reads GitHub nothing and says so. Its App
// client obeys the GitHub rate limits every process shares, in the database's github_rate_limits,
// since GitHub budgets the App rather than a process.
//
// interval is the period the loop runs the pass on, which is the pass's own bound: a pass too big
// for one interval ends on it, logs its line and leaves the heads it did not reach unread for the
// next, so the loop's lease is never held past the pass that is due next, unless a test process
// sets DISPATCH_TEST_CI_RECONCILE_PASS_DEADLINE (Reconciler.PassDeadline, set by the caller). The
// pass leaves cireconcile.RequestPace between two of its requests.
//
// instance is the holder serve fills after registration (registeredInstance). Each pass reads
// its current id to record its row, or records no row while the holder is empty.
// counted is the process's one count of its calls to GitHub, which the pass's client counts on
// for the rate reading (nil counts none), and lanes are the process's GitHub GraphQL lanes, which
// the pass's client takes its slots through (ratelimit.New).
//
// requests is the process's one watch of the CI verify requests (newCIVerifyWatch), which every
// writer a pass binds lists them from: the caller keeps it for the process's life and ends it at
// the shutdown (endCIVerifyWatch).
//
// After its heads, each pass reads the CI-results runs an event missed with a reader of CI-results
// runs (delivery.NewCIResults) built here on the pass's own App client.
func ciReconciler(natsClient *bus.Client, database *store.Store, app *auth.AppConfig, apiBase, verdict string,
	interval time.Duration, instance *registeredInstance, counted *githubrate.Counter, lanes *ratelimit.GraphQLLanes,
	requests *cistore.VerifyWatch) (*cireconcile.Reconciler, error) {
	if natsClient == nil {
		return nil, nil
	}
	limits := ratelimit.New(database.Pool, lanes)
	github, err := githubapp.New(app, apiBase, githubapp.WithLimits(limits), githubapp.WithRateCounter(counted))
	if err != nil || github == nil {
		return nil, err
	}
	logger := logging.New("ci-reconcile")
	open := func() (cireconcile.Writer, error) {
		if !natsClient.Connected() {
			return nil, errors.New("NATS is not connected, so the CI record writer cannot be bound yet")
		}
		writer, err := cistore.OpenWriter(natsClient.Connection(), natsClient.JS(), logger, requests)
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
		CIResults:    delivery.NewCIResults(database.Pool, github),
	}, nil
}

func ciRecordReaders(client *bus.Client) (window, settler *cistore.ClientReader) {
	return cistore.NewClientReader(client), cistore.NewClientReader(client, cistore.WithSettlerLookup())
}

type ciRecordStamps struct{ records *cistore.ClientReader }

// Stamp is the verification stamp of the head's record: the API's own type, so Dispatch's API
// reaches the listener's record through this composition alone.
func (s ciRecordStamps) Stamp(ctx context.Context, owner, repo, number, sha string) (api.CIStamp, bool, error) {
	state, found, err := s.records.Head(ctx, owner, repo, number, sha)
	if err != nil || !found {
		return api.CIStamp{}, false, err
	}
	return api.CIStamp{VerifiedRev: state.VerifiedRev, VerifiedStream: state.VerifiedStream}, true, nil
}

const ciVerifyWatchEnd = 5 * time.Second

func newCIVerifyWatch() *cistore.VerifyWatch {
	return cistore.NewVerifyWatch(logging.New("ci-reconcile"))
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
