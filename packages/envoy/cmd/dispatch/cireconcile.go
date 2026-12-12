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
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/envconf"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/natsgrant"
)

// verdictAppID reads DISPATCH_VERDICT_APP_ID or, when it is blank, the former
// DISPATCH_REVIEWER_APP_ID. Dispatch normalizes positive decimal IDs, including
// leading zeros, which the listener rejects. A malformed current value refuses
// startup. A malformed former value warns and matches no App, so deployments
// with that value can still start during an upgrade. Set or empty, the pass records
// only the completed suites whose App can hold a head, GitHub Actions' or one naming
// no App (contracts.GithubSuiteCanHold).
func verdictAppID(env settingValues) (string, error) {
	name := envconf.Renamed(env.lookup, "DISPATCH_VERDICT_APP_ID", "DISPATCH_REVIEWER_APP_ID")
	raw := strings.TrimSpace(env.get(name))
	if raw == "" {
		return "", nil
	}
	if id, err := strconv.ParseUint(raw, 10, 64); err == nil && id > 0 {
		return strconv.FormatUint(id, 10), nil
	}
	if name == "DISPATCH_REVIEWER_APP_ID" {
		slog.Warn("dispatch: DISPATCH_REVIEWER_APP_ID is not a positive decimal number; CI reconcile trusts no tester or architect runs and leaves out no verdict App's suites; set DISPATCH_VERDICT_APP_ID to the listener's ENVOY_VERDICT_APP_ID", "value", raw)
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
// Each writer a pass binds holds the CI evidence bucket too where it is ready (ciEvidenceBucket),
// so a read answer writes the head's evidence record and the read requests of the contract are
// answered. Where the bucket is absent, refused by the grant or differs from its row, the writer
// holds none: it answers no read request of the contract (cistore.Writer.Asks lists none), and the
// reconcile and the verify go on as before.
//
// interval is the period the loop runs the pass on, which is the pass's own bound: a pass too big
// for one interval ends on it, logs its line and leaves the heads it did not reach unread for the
// next, so the loop's lease is never held past the pass that is due next, unless a test process
// sets DISPATCH_TEST_CI_RECONCILE_PASS_DEADLINE (Reconciler.PassDeadline, set by the caller). The
// pass leaves cireconcile.RequestPace between two of its requests.
//
// instance is the holder the registration fills in (registeredInstance), which each pass records
// its row under: the loop starts before the process is registered, so a pass has to ask for the
// id rather than be handed it. counted is the process's one count of its calls to GitHub, which
// the pass's client counts on for the rate reading (nil counts none).
//
// requests is the process's one watch of the CI verify requests (newCIVerifyWatch), which every
// writer a pass binds lists them from: the caller keeps it for the process's life and ends it at
// the shutdown (endCIVerifyWatch).
//
// renames is the rename pairs the boot read. After its heads, each pass reads the CI-results runs
// an event missed with a reader of CI-results runs (delivery.NewCIResults) built here on the
// pass's own App client, which reads each project's default repository under those pairs; the
// pass lists the runs under the same pairs, which it reads from that reader.
func ciReconciler(natsClient, evidenceClient *bus.Client, database *store.Store, app *auth.AppConfig, apiBase, verdict string,
	interval time.Duration, instance *registeredInstance, counted *githubrate.Counter, requests *cistore.VerifyWatch, renames refs.Renames) (*cireconcile.Reconciler, error) {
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
	evidence := &ciEvidenceBucket{client: evidenceClient}
	open := func() (cireconcile.Writer, error) {
		if !natsClient.Connected() {
			return nil, errors.New("NATS is not connected, so the CI record writer cannot be bound yet")
		}
		// The client's own connection and JetStream context, both read under its lock as
		// redeliver.OpenState's caller reads the context: the client replaces the connection and
		// the context together when it reconnects a closed connection, which reading either field
		// here would race. Every pass binds through this, so a pass after such a reconnect writes
		// through the connection the client now holds.
		conn, js := natsClient.Connection(), natsClient.JS()
		var options []cistore.WriterOption
		if kv := evidence.bind(time.Now()); kv.Opened() {
			options = append(options, cistore.WithWriterEvidenceBucket(kv))
		}
		writer, err := cistore.OpenWriter(conn, js, logger, requests, options...)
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
		CIResults:    delivery.NewCIResults(database.Pool, github, renames),
	}, nil
}

// fallbackOpen is the CI record writer a replica under DISPATCH_CI_LOOPS=intake binds for each
// pass and verify pass (cireconcile.Reconciler.Open): ciReconciler's, on a handle of the CI bucket
// marked bus.DispatchFallbackMark, so every write and request delete it makes for a repository the
// intake processor does not cover is one publish carrying `Envoy-Writer: dispatch-fallback` and,
// where the call names a revision, the expected-revision header (bus.KeyValue.MarkedBy), which the
// processor's hand-over reader counts as no conflict. It binds through the client's connection and
// JetStream context of the moment, as ciReconciler's writer does, and creates no bucket.
func fallbackOpen(natsClient *bus.Client, requests *cistore.VerifyWatch) func() (cireconcile.Writer, error) {
	logger := logging.New("ci-reconcile")
	return func() (cireconcile.Writer, error) {
		if !natsClient.Connected() {
			return nil, errors.New("NATS is not connected, so the CI record writer cannot be bound yet")
		}
		conn, js := natsClient.Connection(), natsClient.JS()
		kv, err := bus.OpenKeyValue(context.Background(), conn, js, bus.CIStateBucket)
		if err != nil {
			return nil, err
		}
		writer, err := cistore.OpenWriter(conn, js, logger, requests, cistore.WithWriterKeyValue(kv.MarkedBy(bus.DispatchFallbackMark)))
		if err != nil {
			return nil, err
		}
		return writer, nil
	}
}

// coverageAsks is the coverage view of a replica under DISPATCH_CI_LOOPS=intake whose NATS user is
// granted under machineID (ENVOY_MACHINE_ID): asks on bus.IntakeCoverageAskSubject, answers on
// bus.IntakeCoverageReplyPrefix(machineID), through the client's connection of the moment. nil
// without NATS, which covers nothing.
func coverageAsks(natsClient *bus.Client, machineID string) *coverageView {
	if natsClient == nil {
		return nil
	}
	return newCoverageView(natsClient.Connection, bus.IntakeCoverageAskSubject, bus.IntakeCoverageReplyPrefix(machineID), nil, slog.Default())
}

// ciEvidenceRetry is how long Dispatch's CI writer waits after a lookup that found the CI evidence
// bucket not ready before it looks it up again (ciEvidenceBucket.bind): the bucket is provisioned
// by an operator, not in a pass, and a lookup a grant refuses is a refusal the server logs.
const ciEvidenceRetry = time.Minute

// connectCIEvidence opens the writer's dedicated connection with the main client's URLs,
// credential and options, but private reply inboxes. The caller closes it after stopping its work.
func connectCIEvidence(urls []string, options ...bus.ConnectOption) (*bus.Client, error) {
	return bus.Connect(urls, append(options, bus.WithInboxPrefix(natsgrant.DispatchCIEvidenceInbox))...)
}

// ciEvidenceClient connects the CI writer's evidence client (connectCIEvidence) with the main
// client's URLs and options when the process has NATS and the GitHub App, and is nil otherwise.
func (startup *startupState) ciEvidenceClient() (*bus.Client, error) {
	if startup.natsClient == nil || startup.appCfg == nil {
		return nil, nil
	}
	return connectCIEvidence(startup.envoyConfig.Envoy.NatsURLs, serverClient(dispatchStreamOptions(startup.boot, startup.env)...)...)
}

// ciEvidenceBucket is the CI evidence bucket as Dispatch's CI writer binds it (ciReconciler):
// opened by name, never made or updated, and compared with its row (cistore.OpenEvidenceBucket),
// once for each connection the client holds while it is ready. One that is not ready is looked up
// again at the first bind ciEvidenceRetry after the lookup that found it so, and one whose lookup
// failed for another reason, a request left unanswered say, at the next bind. Each refusal is
// logged at WARN where its reason differs from the last one logged. The first successful bind and
// recovery after a refusal are logged at INFO, through log, the server's default logger when nil.
type ciEvidenceBucket struct {
	client *bus.Client
	log    *slog.Logger
	mu     sync.Mutex
	// conn is the connection kv was opened on, and kv the bucket, unopened while it is not ready.
	conn *nats.Conn
	kv   bus.KeyValue
	// retryAt is when a bucket found not ready is looked up again, and refused the reason last
	// logged, empty while the bucket is ready or before the first lookup.
	retryAt time.Time
	refused string
	ready   bool
}

// bind is the bucket on the dedicated client's current connection at now, or an unopened handle
// while that connection or the bucket is not ready. envoy_ci_state stays on the main client.
func (e *ciEvidenceBucket) bind(now time.Time) bus.KeyValue {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.client.Connected() {
		return bus.KeyValue{}
	}
	conn, js := e.client.Connection(), e.client.JS()
	if e.kv.Opened() && e.conn == conn {
		return e.kv
	}
	if e.conn == conn && now.Before(e.retryAt) {
		return bus.KeyValue{}
	}
	ctx, cancel := context.WithTimeout(context.Background(), bus.RequestTimeout)
	defer cancel()
	kv, err := cistore.OpenEvidenceBucket(ctx, conn, js)
	e.conn, e.kv, e.retryAt = conn, kv, time.Time{}
	log := e.log
	if log == nil {
		log = slog.Default()
	}
	if err == nil {
		if !e.ready {
			log.Info("dispatch: CI evidence bucket ready")
			e.ready = true
		}
		if e.refused != "" {
			log.Info("dispatch: CI evidence bucket ready: the CI writer answers the read requests of the contract again")
		}
		e.refused = ""
		return kv
	}
	if errors.Is(err, cistore.ErrEvidenceBucketAbsent) || errors.Is(err, cistore.ErrEvidenceBucketRefused) || errors.Is(err, cistore.ErrEvidenceBucketDiffers) {
		e.retryAt = now.Add(ciEvidenceRetry)
	}
	if reason := err.Error(); reason != e.refused {
		log.Warn("dispatch: CI evidence bucket not ready: the CI writer answers no read request of the contract, and the CI reconcile and verify go on", "error", reason)
		e.refused = reason
	}
	return bus.KeyValue{}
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

// endCIVerifyWatch waits for the watch's consumer delete before the publisher closes.
// Bound the whole wait: even taking the watch's lock can wait behind a stalled publisher.
// A boot exit has no shared exit deadline and keeps the 5 s cap.
func endCIVerifyWatch(end func(context.Context), exitDeadline time.Time) {
	now := time.Now()
	if !exitDeadline.IsZero() && !now.Before(exitDeadline) {
		slog.Warn("dispatch: CI verify watch end skipped at exit", "deadline", exitDeadline)
		return
	}
	deadline := now.Add(ciVerifyWatchEnd)
	if !exitDeadline.IsZero() && exitDeadline.Before(deadline) {
		deadline = exitDeadline
	}
	ctx, cancel := context.WithDeadline(context.Background(), deadline)
	defer cancel()
	_, answered, err := bus.Bounded(ctx, nil, func() (struct{}, error) {
		end(ctx)
		return struct{}{}, nil
	})
	if !answered {
		slog.Warn("dispatch: CI verify watch end timed out at exit", "error", err)
	}
}
