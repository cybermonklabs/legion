package main

// ci_evidence.go opens what a listener with the GitHub webhook route records checks in: the CI
// store, the CI evidence bucket it hands the store, and the revision loop over that bucket
// (openCIWebhookStore). While the bucket is not ready the GitHub route refuses the events that
// record checks (ciWebhookStore.routes), main starts no CI summary loop, /healthz names why
// (listenerHealth), and the listener looks at the bucket again each minute until it is ready
// (ciWebhookStore.recheck).

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/webhook"
	"github.com/sjawhar/envoy/natsgrant"
)

// ciEvidenceNotReadyLine is the ERROR a listener with the GitHub webhook route logs, with the
// reason, when it finds the CI evidence bucket not ready: at its start, and at each later look
// whose reason differs from the one it last logged. Until a look finds the bucket ready, its GitHub
// route refuses the events that record checks, and it runs no CI summary loop.
const ciEvidenceNotReadyLine = "github webhook route closed: the CI evidence bucket is not ready"

// ciEvidenceReadyLine is the INFO a listener logs when a look finds the CI evidence bucket ready
// after its start found it not ready: from then on the GitHub route takes the events that record
// checks, and the CI summary loop runs.
const ciEvidenceReadyLine = "github webhook route open: the CI evidence bucket is ready"

// ciEvidenceRecheck is how long a listener whose CI evidence bucket is not ready waits between its
// looks at the bucket: the wait of Dispatch's CI writer (cmd/dispatch's ciEvidenceRetry), since an
// operator provisions the bucket and the server logs each lookup a grant refuses.
const ciEvidenceRecheck = time.Minute

// ciEvidenceRecheckBuild is a test build's wait between looks at the CI evidence bucket, as
// time.ParseDuration reads it, which a test that runs the listener's binary sets with -ldflags
// "-X main.ciEvidenceRecheckBuild=100ms" (every test build takes it, promptListenerBuildFlags), so a
// bucket a row makes after the start is taken up within it; no verdict reads the value. It is empty
// in every other build, which keeps ciEvidenceRecheck.
var ciEvidenceRecheckBuild string

// listenerCIEvidenceRecheck is ciEvidenceRecheckBuild when a build set it, and ciEvidenceRecheck
// otherwise.
var listenerCIEvidenceRecheck = listenerBuildDuration("ciEvidenceRecheckBuild", ciEvidenceRecheckBuild, ciEvidenceRecheck)

// githubDeliveryRecordsChecks says the GitHub route records a delivery in the CI store
// (webhook.GitHubHandler), app being the App whose webhook the route serves
// (webhook.GitHubWebhook.MergeWindowAppID): a workflow_run, whose suite event it records, a
// check_run or a check_suite, which contracts.GithubCIObservations maps, and a commit status that
// App's webhook delivered (webhook.GitHubAppWebhook). It records nothing of any other delivery. It
// reads the delivery's headers alone, as the route decides by them.
func githubDeliveryRecordsChecks(header http.Header, app string) bool {
	switch header.Get("X-GitHub-Event") {
	case "check_run", "check_suite", "workflow_run":
		return true
	case "status":
		return webhook.GitHubAppWebhook(header.Get("X-GitHub-Hook-Installation-Target-Type"), header.Get("X-GitHub-Hook-Installation-Target-ID"), app)
	}
	return false
}

// ciWebhookStore is what a listener with the GitHub webhook route records checks in
// (openCIWebhookStore). A listener without the route has none, and every method here is safe on a
// nil one.
type ciWebhookStore struct {
	// client is the main client, on whose connection the CI store reads and writes the CI state
	// bucket; evidence is the dedicated connection whose private inboxes carry every evidence reply.
	client   *bus.Client
	evidence *bus.Client
	logger   *logging.Logger
	// options open the CI store without the evidence bucket; send is ENVOY_CI_REVISIONS.
	options []cistore.Option
	send    bool
	// app is the App whose webhook the GitHub route serves (openCIWebhookStore's mergeWindowApp),
	// whose commit statuses the route records.
	app string
	// loops is where a started revision loop is published for the legacy guard gauges
	// (registerCILegacyGuardGauges).
	loops *atomic.Pointer[cistore.RevisionLoop]

	mu sync.Mutex
	// store is the CI store, and evidenced says it holds the evidence bucket.
	store     *cistore.Store
	evidenced bool
	// refused is why the CI evidence bucket is not ready, nil once it is, and logged the reason last
	// logged at ERROR. ready closes when refused turns nil.
	refused error
	logged  string
	ready   chan struct{}
	// disconnects counts the losses of the main connection the CI cache was told of
	// (ciStoreCache.Disconnected).
	disconnects uint64
	// loop is the revision loop over the bucket, and stopLoop ends it; both are nil while the
	// bucket is not ready.
	loop     *cistore.RevisionLoop
	stopLoop context.CancelFunc

	// stopRecheck ends the looks at the bucket (startRecheck), and rechecked closes once they end;
	// both are nil where none run.
	stopRecheck context.CancelFunc
	rechecked   chan struct{}
	// swapping, when set, runs with the store a look opened over the evidence bucket, before that
	// store takes the place of the one ci holds: a test loses the connection there. Nil in every
	// listener but a test's.
	swapping func(opened *cistore.Store)
}

// registerCILegacyGuardGauges exposes the revision loop's durable guard counts only while its
// watcher can serve them. The CI store publishes the loop once it starts it over the evidence
// bucket (ciWebhookStore.startLoop).
func registerCILegacyGuardGauges(met *metrics.Registry, loop *atomic.Pointer[cistore.RevisionLoop]) {
	register := func(name, help string, value func(cistore.LegacyGuardStats) int64) {
		met.NewOptionalGaugeFunc(name, help, func() (int64, bool) {
			l := loop.Load()
			if l == nil {
				return 0, false
			}
			stats, ok := l.LegacyGuardStats()
			return value(stats), ok
		})
	}
	register("envoy_ci_legacy_guard_heads", "Heads waiting for a read to clear a legacy CI guard", func(s cistore.LegacyGuardStats) int64 { return s.Heads })
	register("envoy_ci_legacy_guard_oldest_age_seconds", "Whole seconds since the oldest actionable legacy CI guard began, or zero when none remain", func(s cistore.LegacyGuardStats) int64 { return s.OldestAgeSeconds })
	register("envoy_ci_legacy_guard_unreadable_heads", "Unreadable heads whose legacy CI guards remain until evidence expiry", func(s cistore.LegacyGuardStats) int64 { return s.UnreadableHeads })
}

// openCIWebhookStore opens the CI state store on client's connection and the evidence bucket on
// a dedicated connection to urls, with options and the webhook listener's private reply prefix.
// It reads ENVOY_CI_VERIFY (ciVerifySetting) and ENVOY_CI_REVISIONS
// (cistore.CIRevisionsSetting) from env, logging each; a refused value ends the start.
// mergeWindowApp is the merge window's App as the webhook config read it
// (webhook.GitHubWebhook.MergeWindowAppID), which the store marks window runs by
// (cistore.WithMergeWindowApp), and empty where none is set. The revision loop, once it runs, is
// published to loops.
//
// It opens the CI evidence bucket by name and never creates or updates it
// (cistore.OpenEvidenceBucket): a lookup of the existing bucket, compared with its row
// (cistore.EvidenceBucketReady). A bucket found ready is handed to the store
// (cistore.WithEvidenceBucket), and the revision loop starts over it, sending as ENVOY_CI_REVISIONS
// says (cistore.StartRevisionLoop). Its revision publishes use the evidence connection too, so the
// loop has one connection lifetime; a PubAck carries no evidence payload. It makes no stream.
//
// A bucket that is absent, whose lookup the connection's grant refuses, or whose settings differ
// from its row is not ready: the start goes on, it does not exit, the store opens without the
// bucket as the build before opened it, no revision loop runs, and the answer's refusal says why,
// which the start logs at ERROR (ciEvidenceNotReadyLine). That refusal keeps the GitHub route
// refusing the events that record checks (routes), so none is taken in before the bucket is ready;
// keeps main from starting the CI summary loop over that store (its Phase 6b2), so the listener
// publishes no CI settlement, where the build before settled each head from its record alone; and
// /healthz reports it (listenerDeps.ci). A revision loop whose first write the grant refuses is not
// ready for the same reason. The listener looks at the bucket again until it is ready
// (startRecheck). A lookup or a start of the loop that fails otherwise, a request left unanswered
// or a reconnect, ends the start with its error, as the store's own open does, so the restart asks
// again.
func openCIWebhookStore(ctx context.Context, client *bus.Client, logger *logging.Logger, env func(string) string, mergeWindowApp string, replicas int, loops *atomic.Pointer[cistore.RevisionLoop], urls []string, connectOptions ...bus.ConnectOption) (*ciWebhookStore, error) {
	verify, err := ciVerifySetting(env(ciVerifyEnv))
	if err != nil {
		return nil, err
	}
	if verify {
		logger.Info(ciVerifyEnv + "=on: a CI settlement is published only after Dispatch's CI reconcile has read the head from GitHub after the listener asked")
	} else {
		logger.Info(ciVerifyEnv + "=off: a CI settlement is published from the webhooks alone, with no GitHub read before it")
	}
	if mergeWindowApp != "" {
		logger.Info(webhook.MergeWindowAppEnvVar+" set: a merge-window check run of this App is the merge window's own, and takes no claim away from a head that waits on its verify answer", slog.String("app_id", mergeWindowApp))
	} else {
		logger.Info(webhook.MergeWindowAppEnvVar + " unset: a merge-window check run re-arms a head's CI record as any other run does")
	}
	send, err := cistore.CIRevisionsSetting(env(cistore.CIRevisionsEnv))
	if err != nil {
		return nil, err
	}
	cistore.LogCIRevisionsSetting(logger, send)

	evidenceClient, err := bus.Connect(urls, append(connectOptions, bus.WithInboxPrefix(natsgrant.ListenerCIEvidenceInbox))...)
	if err != nil {
		return nil, fmt.Errorf("connect the CI evidence client: %w", err)
	}
	opened := false
	defer func() {
		if !opened {
			evidenceClient.Close()
		}
	}()

	ci := &ciWebhookStore{
		client:   client,
		evidence: evidenceClient,
		logger:   logger,
		options:  []cistore.Option{cistore.WithReplicas(replicas), cistore.WithTTL(bus.CIStateBucketMaxAge), cistore.WithVerify(verify), cistore.WithMergeWindowApp(mergeWindowApp)},
		send:     send,
		app:      mergeWindowApp,
		loops:    loops,
		ready:    make(chan struct{}),
	}
	options := ci.options
	evidence, refused := cistore.OpenEvidenceBucket(ctx, evidenceClient.Conn, evidenceClient.JS())
	switch {
	case refused == nil:
		options = append(slices.Clip(options), cistore.WithEvidenceBucket(evidence))
	case !evidenceNotReady(refused):
		return nil, fmt.Errorf("open the CI evidence bucket: %w", refused)
	}
	store, err := cistore.Open(ctx, client.Conn, logger, options...)
	if err != nil {
		return nil, fmt.Errorf("open the CI store: %w", err)
	}
	ci.store, ci.evidenced = store, refused == nil
	if refused == nil {
		if refused, err = ci.startLoop(ctx); err != nil {
			store.StopWatch()
			return nil, err
		}
	}
	if refused != nil {
		ci.refuse(refused)
	} else {
		close(ci.ready)
	}
	opened = true
	return ci, nil
}

// startLoop starts the revision loop over ci's store, sending as ENVOY_CI_REVISIONS says, keeps it
// in ci and publishes it to ci's loops. It answers the refusal of a start whose write of the
// publishing state the connection's grant refuses, which leaves ci not ready; any other failure is
// its error.
func (ci *ciWebhookStore) startLoop(ctx context.Context) (refused, err error) {
	revisions, err := jetstream.New(ci.evidence.Connection())
	if err != nil {
		return nil, fmt.Errorf("open the JetStream handle of the CI revision loop: %w", err)
	}
	loopCtx, stop := context.WithCancel(context.WithoutCancel(ctx))
	loop, err := cistore.StartRevisionLoop(loopCtx, ci.ciStore(), cistore.RevisionLoopConfig{Revisions: revisions, Send: ci.send})
	if err != nil {
		stop()
		if errors.Is(err, bus.ErrPublishDenied) {
			return fmt.Errorf("NATS refused the CI revision loop's write to the CI evidence bucket: %w", err), nil
		}
		return nil, fmt.Errorf("start the CI revision loop: %w", err)
	}
	ci.mu.Lock()
	ci.loop, ci.stopLoop = loop, stop
	ci.mu.Unlock()
	ci.loops.Store(loop)
	return nil, nil
}

// refuse keeps err as why ci's CI evidence bucket is not ready, and logs it at ERROR
// (ciEvidenceNotReadyLine) where its reason differs from the one last logged.
func (ci *ciWebhookStore) refuse(err error) {
	reason := err.Error()
	ci.mu.Lock()
	changed := reason != ci.logged
	ci.refused, ci.logged = err, reason
	ci.mu.Unlock()
	if changed {
		ci.logger.Error(ciEvidenceNotReadyLine, slog.String("error", reason))
	}
}

// startRecheck looks at ci's CI evidence bucket again every interval until a look finds it ready
// (recheck) or stop ends the looks. A ci that is ready needs none.
func (ci *ciWebhookStore) startRecheck(every time.Duration) {
	if ci.refusal() == nil {
		return
	}
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan struct{})
	ci.stopRecheck, ci.rechecked = stop, done
	go func() {
		defer close(done)
		timer := time.NewTimer(every)
		defer timer.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-timer.C:
			}
			if ci.recheck(ctx) {
				return
			}
			timer.Reset(every)
		}
	}()
}

// recheck looks at ci's CI evidence bucket again, and answers whether ci is ready after it. Where
// ci's store does not hold the bucket, a lookup that finds it ready opens a store over it, since a
// store takes the bucket only at its open (cistore.WithEvidenceBucket); that store takes the place
// of the one the start opened, which is ended. The revision loop then starts over it. Any failure
// is the new reason the bucket is not ready (refuse), and the next look goes on from the step that
// failed. A look that finds the bucket ready logs ciEvidenceReadyLine and closes ready, which opens
// the events that record checks on the GitHub route (routes) and starts the CI summary loop
// (whenReady).
func (ci *ciWebhookStore) recheck(ctx context.Context) bool {
	ci.mu.Lock()
	ready, evidenced, disconnects := ci.refused == nil, ci.evidenced, ci.disconnects
	ci.mu.Unlock()
	if ready {
		return true
	}
	if !evidenced {
		lookup, cancel := context.WithTimeout(ctx, bus.RequestTimeout)
		defer cancel()
		evidence, err := cistore.OpenEvidenceBucket(lookup, ci.evidence.Connection(), ci.evidence.JS())
		if err != nil {
			ci.refuse(err)
			return false
		}
		store, err := cistore.Open(ctx, ci.client.Connection(), ci.logger, append(slices.Clip(ci.options), cistore.WithEvidenceBucket(evidence))...)
		if err != nil {
			ci.refuse(fmt.Errorf("open the CI store over the CI evidence bucket: %w", err))
			return false
		}
		if ci.swapping != nil {
			ci.swapping(store)
		}
		ci.mu.Lock()
		replaced := ci.store
		ci.store, ci.evidenced = store, true
		// A loss of the connection while the store opened was told to the store it replaces.
		missed := ci.disconnects != disconnects
		ci.mu.Unlock()
		if missed {
			store.Disconnected()
		}
		replaced.StopWatch()
		end, ended := context.WithTimeout(ctx, bus.RequestTimeout)
		replaced.EndWatch(end)
		ended()
	}
	refused, err := ci.startLoop(ctx)
	if err == nil {
		err = refused
	}
	if err != nil {
		ci.refuse(err)
		return false
	}
	ci.mu.Lock()
	ci.refused, ci.logged = nil, ""
	close(ci.ready)
	ci.mu.Unlock()
	ci.logger.Info(ciEvidenceReadyLine)
	return true
}

// whenReady calls start with ci's CI store once its CI evidence bucket is ready: at once where it
// is, else when a look finds it so, unless ctx ends first.
func (ci *ciWebhookStore) whenReady(ctx context.Context, start func(*cistore.Store)) {
	ci.mu.Lock()
	ready, store, wait := ci.refused == nil, ci.store, ci.ready
	ci.mu.Unlock()
	if ready {
		start(store)
		return
	}
	go func() {
		select {
		case <-wait:
			start(ci.ciStore())
		case <-ctx.Done():
		}
	}()
}

// evidenceNotReady says err is one of the reasons the CI evidence bucket is not ready
// (cistore.OpenEvidenceBucket): absent, refused by the grant, or differing from its row.
func evidenceNotReady(err error) bool {
	return errors.Is(err, cistore.ErrEvidenceBucketAbsent) || errors.Is(err, cistore.ErrEvidenceBucketRefused) ||
		errors.Is(err, cistore.ErrEvidenceBucketDiffers)
}

// ciStore is ci's CI store, nil on a listener without the GitHub route.
func (ci *ciWebhookStore) ciStore() *cistore.Store {
	if ci == nil {
		return nil
	}
	ci.mu.Lock()
	defer ci.mu.Unlock()
	return ci.store
}

// refusal is why ci's CI evidence bucket is not ready: nil where it is ready, and on a listener
// without the GitHub route.
func (ci *ciWebhookStore) refusal() error {
	if ci == nil {
		return nil
	}
	ci.mu.Lock()
	defer ci.mu.Unlock()
	return ci.refused
}

// revisionLoop is the revision loop over ci's CI evidence bucket, nil while the bucket is not ready.
func (ci *ciWebhookStore) revisionLoop() *cistore.RevisionLoop {
	ci.mu.Lock()
	defer ci.mu.Unlock()
	return ci.loop
}

// Record, RecordSuite and RecordStatus record in ci's CI store (webhook.CIRecorder). The GitHub
// route records through ci rather than through a store, so the store a look opens over the evidence
// bucket takes its records from then on.
func (ci *ciWebhookStore) Record(ctx context.Context, observation contracts.CIObservation) error {
	return ci.ciStore().Record(ctx, observation)
}

func (ci *ciWebhookStore) RecordSuite(ctx context.Context, observation contracts.CIObservation) error {
	return ci.ciStore().RecordSuite(ctx, observation)
}

func (ci *ciWebhookStore) RecordStatus(ctx context.Context, observation contracts.StatusObservation) error {
	return ci.ciStore().RecordStatus(ctx, observation)
}

// recorder is what the GitHub route records checks through: ci, and none on a listener without
// the route.
func (ci *ciWebhookStore) recorder() webhook.CIRecorder {
	if ci == nil {
		return nil
	}
	return ci
}

// cache is ci's CI store as one of the listener's caches (listenerCaches), and none on a listener
// without the GitHub route.
func (ci *ciWebhookStore) cache() kvCache {
	if ci == nil {
		return nil
	}
	return ciStoreCache{ci}
}

// ciStoreCache is the CI store a ciWebhookStore holds, as one of the listener's caches: each call
// reaches the store it holds then, so the rewatch, self-health, /healthz and shutdown of the cache
// follow the store a look opens over the evidence bucket (ciWebhookStore.recheck).
type ciStoreCache struct{ ci *ciWebhookStore }

func (c ciStoreCache) Rewatch(ctx context.Context, conn *nats.Conn) error {
	return c.ci.ciStore().Rewatch(ctx, conn)
}

func (c ciStoreCache) WatchErr() error { return c.ci.ciStore().WatchErr() }

func (c ciStoreCache) NeedsRead() bool { return c.ci.ciStore().NeedsRead() }

// Disconnected tells the store of the loss, and counts it, so a look that opened a store while the
// loss was told to the store it replaces tells the new store too (ciWebhookStore.recheck).
func (c ciStoreCache) Disconnected() {
	c.ci.mu.Lock()
	c.ci.disconnects++
	store := c.ci.store
	c.ci.mu.Unlock()
	store.Disconnected()
}

func (c ciStoreCache) Ping() error { return c.ci.ciStore().Ping() }

func (c ciStoreCache) StopWatch() { c.ci.ciStore().StopWatch() }

func (c ciStoreCache) EndWatch(ctx context.Context) { c.ci.ciStore().EndWatch(ctx) }

// routes is hooks with each route that records checks in the CI store (webhookRoute.recordsChecks,
// the GitHub route) behind a gate of its own, which, while ci's evidence bucket is not ready,
// answers each delivery the route records in the CI store (githubDeliveryRecordsChecks) 503
// "service starting", as the webhook gate answers one before the start opens it, and logs each one
// it refuses under the gate "github webhook". It reads the event and the hook target from the
// delivery's headers, which is what the route decides by, so it answers before the body is read.
// GitHub records such a delivery failed, and Dispatch's redelivery sweep asks GitHub for it again
// within its 72 hours. A delivery the route records nothing of, a commit status another webhook
// delivered among them, is served as it is with the bucket ready, and every other route, the Slack
// route, is left as it is.
func (ci *ciWebhookStore) routes(hooks []webhookRoute, logger *logging.Logger) []webhookRoute {
	if ci == nil {
		return hooks
	}
	routes := make([]webhookRoute, len(hooks))
	for i, hook := range hooks {
		routes[i] = hook
		if !hook.recordsChecks {
			continue
		}
		closed := newStartingGate("github webhook", logger)
		routes[i].handler = func(publisher webhook.Publisher, recorder webhook.CIRecorder) http.Handler {
			served := hook.handler(publisher, recorder)
			return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if githubDeliveryRecordsChecks(r.Header, ci.app) && ci.refusal() != nil {
					closed.ServeHTTP(w, r)
					return
				}
				served.ServeHTTP(w, r)
			})
		}
	}
	return routes
}

// stop ends the looks at the bucket and the revision loop, waits within ctx for their end, the
// loop's lease release and its watch's end among it, then closes the dedicated evidence client.
// Closing it also ends outstanding reads when the wait times out.
func (ci *ciWebhookStore) stop(ctx context.Context) bool {
	if ci == nil {
		return true
	}
	if ci.evidence != nil {
		defer ci.evidence.Close()
	}
	stopped := true
	if ci.stopRecheck != nil {
		ci.stopRecheck()
		stopped = closedWithin(ctx, ci.rechecked)
	}
	ci.mu.Lock()
	loop, stopLoop := ci.loop, ci.stopLoop
	ci.mu.Unlock()
	if loop == nil {
		return stopped
	}
	stopLoop()
	return closedWithin(ctx, loop.Done()) && stopped
}
