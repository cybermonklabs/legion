package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/cireconcile"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/envconf"
	"github.com/sjawhar/envoy/internal/logging"
)

// verdictAppID is the verdict App's id as a reconcile pass takes it, from DISPATCH_VERDICT_APP_ID
// or, while that is unset or blank, its former name DISPATCH_REVIEWER_APP_ID (envconf.Renamed). The
// pass records a `tester` or `architect` check run only from that App and no `legion-verdict` run
// from any App (contracts.ReviewerVerdictDecision), and leaves that App's own check suites out of
// the record (contracts.VerdictAppsOwnSuite). Unset it is empty: the pass then records no verdict
// check run and every App's completed suite.
//
// A positive decimal number is read as the number GitHub's own objects carry under app.id, so a
// value written with a leading zero still matches that App, as DISPATCH_APP_ID's own reader reads
// one (auth.LoadAppFromEnv). The listener reads a leading zero as no App id, so that is the one
// value the two programs read apart. Any other value of DISPATCH_VERDICT_APP_ID refuses startup
// naming it. Any other value of DISPATCH_REVIEWER_APP_ID is named at WARN and kept as it was set,
// which matches no App: the Dispatch compose file fills that name from the listener's
// ENVOY_REVIEWER_APP_ID, a running deployment may hold a value there that is not a positive
// decimal number, and refusing it would stop Dispatch at the upgrade.
func verdictAppID(env settingValues) (string, error) {
	name := envconf.Renamed(env.lookup, "DISPATCH_VERDICT_APP_ID", "DISPATCH_REVIEWER_APP_ID")
	raw := strings.TrimSpace(env.get(name))
	if raw == "" {
		return "", nil
	}
	if id, err := strconv.ParseUint(raw, 10, 64); err == nil && id != 0 {
		return strconv.FormatUint(id, 10), nil
	}
	if name == "DISPATCH_REVIEWER_APP_ID" {
		slog.Warn("dispatch: DISPATCH_REVIEWER_APP_ID is not a positive decimal number: it matches no App, so the CI reconcile pass records no tester or architect check run and leaves no App's check suites out; set DISPATCH_VERDICT_APP_ID to the verdict App's id", "value", raw)
		return raw, nil
	}
	return "", fmt.Errorf("%s=%q (expected the verdict App's numeric ID)", name, raw)
}

// registeredInstance carries this process's row in the registry of live server processes from
// the registration to whatever runs before it. The CI reconcile loop is started before
// joinRegistry is called -- registration waits out a live peer whose signing keys do not match
// this process's, and the loops must not wait on that -- and each of its passes records its
// counts under that instance id (cireconcile.Reconciler.Instance), so the id reaches the pass
// through this rather than as a value nothing holds yet.
//
// A pass that runs before the registration reads "" and records no row, which is the honest
// answer: there is no process row for its record to be read against.
type registeredInstance struct{ id atomic.Pointer[string] }

// set records the id Register gave this process. It is called once, from the one goroutine that
// boots the server, after every loop that reads it has started.
func (r *registeredInstance) set(id string) { r.id.Store(&id) }

// get is that id, and "" until the process is registered.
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
// for one interval ends on it, logs its line and leaves the next pass the cursor it reached, so
// the loop's lease is never held past the pass that is due next. It is also what the pass spreads
// its requests over: the gap it leaves between two of them is a share of this interval divided by
// the requests the work it knows of will take (cireconcile.RequestPace is the slowest it will
// read, cireconcile.FastestRequestPace the fastest).
//
// instance is the holder the registration fills in (registeredInstance), which each pass records
// its row under: the loop starts before the process is registered, so a pass has to ask for the
// id rather than be handed it.
//
// renames is the rename pairs the boot read, which each pass names its repositories by
// (cireconcile.Reconciler.Renames). counted is the process's one count of its calls to GitHub,
// which the pass's client counts on for the rate reading (nil counts none).
//
// requests is the process's one watch of the CI verify requests (newCIVerifyWatch), which every
// writer a pass binds lists them from: the caller keeps it for the process's life and ends it at
// the shutdown (endCIVerifyWatch).
func ciReconciler(natsClient *bus.Client, database *store.Store, app *auth.AppConfig, apiBase, verdict string,
	interval time.Duration, instance *registeredInstance, renames refs.Renames, counted *githubrate.Counter, requests *cistore.VerifyWatch) (*cireconcile.Reconciler, error) {
	if natsClient == nil {
		return nil, nil
	}
	limits := ratelimit.New(database.Pool)
	github, err := githubapp.New(app, apiBase, githubapp.WithLimits(limits), githubapp.WithRateCounter(counted))
	if err != nil || github == nil {
		return nil, err
	}
	// cistore's writer logs its KV calls through this logger; the pass's own lines go to the
	// server's default logger, as every other loop's do.
	logger := logging.New("ci-reconcile")
	open := func() (cireconcile.Writer, error) {
		if !natsClient.Connected() {
			return nil, errors.New("NATS is not connected, so the CI record writer cannot be bound yet")
		}
		// The client's own connection and JetStream context, both read under its lock as
		// redeliver.OpenState's caller reads the context: the client replaces the connection and
		// the context together when it reconnects a closed connection, which reading either field
		// here would race. Every pass binds through this, so a pass after such a reconnect writes
		// through the connection the client now holds.
		writer, err := cistore.OpenWriter(natsClient.Connection(), natsClient.JS(), logger, requests)
		if err != nil {
			return nil, err
		}
		return writer, nil
	}
	return &cireconcile.Reconciler{
		Pool:         database.Pool,
		Renames:      renames,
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

// windowCIRecords is the merge window reconcile's read of the listener's CI record bucket
// (delivery.CIRecords), bound as ciReconciler's writer is: through the client's own connection
// and JetStream context, so a read after a reconnect binds the connection the client now holds.
// It binds once per connection rather than once per read. A bus that is down answers an error,
// which marks the head's checks unread, and does not stop the boot.
type windowCIRecords struct {
	client *bus.Client
	mu     sync.Mutex
	conn   *nats.Conn
	reader *cistore.Reader
}

func (r *windowCIRecords) Head(ctx context.Context, owner, repo, number, sha string) (cistore.State, bool, error) {
	reader, err := r.bind()
	if err != nil {
		return cistore.State{}, false, err
	}
	return reader.Head(ctx, owner, repo, number, sha)
}

// bind is the reader of the client's current connection.
func (r *windowCIRecords) bind() (*cistore.Reader, error) {
	if !r.client.Connected() {
		return nil, errors.New("NATS is not connected, so the CI record reader cannot be bound yet")
	}
	conn, js := r.client.Connection(), r.client.JS()
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.reader == nil || r.conn != conn {
		reader, err := cistore.OpenReader(conn, js)
		if err != nil {
			return nil, err
		}
		r.conn, r.reader = conn, reader
	}
	return r.reader, nil
}

// ciVerifyWatchEnd bounds the shutdown's end of the watch of the verify requests
// (endCIVerifyWatch): one consumer delete, which a server that answers at all answers in
// milliseconds.
const ciVerifyWatchEnd = 5 * time.Second

// newCIVerifyWatch is the process's one watch of the CI verify requests (cistore.VerifyWatch),
// which the first verify pass that lists them makes and which follows the bucket from then on. Its
// watcher logs as the reconcile's writers do.
func newCIVerifyWatch() *cistore.VerifyWatch {
	return cistore.NewVerifyWatch(logging.New("ci-reconcile"))
}

// endCIVerifyWatch ends requests at the shutdown, before the NATS client closes, so the consumer
// its watcher reads through is deleted while the connection still carries the delete, rather than
// left for the server to delete once its interest is gone (cistore.VerifyWatch.End).
func endCIVerifyWatch(requests *cistore.VerifyWatch) {
	ctx, cancel := context.WithTimeout(context.Background(), ciVerifyWatchEnd)
	defer cancel()
	requests.End(ctx)
}
