package main

// ci_evidence.go opens what a listener with the GitHub webhook route records checks in: the CI
// store, the CI evidence bucket it hands the store, and the revision loop over that bucket
// (openCIWebhookStore). While the bucket is not ready the GitHub route stays closed
// (ciWebhookStore.routes), main starts no CI summary loop, and /healthz names why (listenerHealth).

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sync/atomic"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/webhook"
	"github.com/sjawhar/envoy/natsgrant"
)

// ciEvidenceNotReadyLine is the ERROR a listener with the GitHub webhook route logs at its start,
// with the reason, when the CI evidence bucket is not ready: its GitHub route stays closed, and it
// runs no CI summary loop.
const ciEvidenceNotReadyLine = "github webhook route closed: the CI evidence bucket is not ready"

// ciWebhookStore is what a listener with the GitHub webhook route records checks in, as its start
// opened it (openCIWebhookStore). A listener without the route has none, and every method here is
// safe on a nil one.
type ciWebhookStore struct {
	// store is the CI store, which holds the evidence bucket when the start found it ready.
	store *cistore.Store
	// evidence is the dedicated connection whose private inboxes carry every evidence reply.
	evidence *bus.Client
	// refused is why the CI evidence bucket is not ready, and nil when it is.
	refused error
	// loop is the revision loop over the bucket, and stopLoop ends it; both are nil while the
	// bucket is not ready.
	loop     *cistore.RevisionLoop
	stopLoop context.CancelFunc
}

// registerCILegacyGuardGauges exposes the revision loop's durable guard counts only while its
// watcher can serve them. The start publishes the loop after opening the evidence bucket.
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
// (cistore.WithMergeWindowApp), and empty where none is set.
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
// which the start logs at ERROR (ciEvidenceNotReadyLine). That refusal keeps the GitHub route closed
// (routes), so no delivery is taken in before the bucket is ready; keeps main from starting the CI
// summary loop over that store (its Phase 6b2), so the listener publishes no CI settlement, where
// the build before settled each head from its record alone; and /healthz reports it
// (listenerDeps.ciEvidence). A revision loop whose first write the grant refuses is not ready for
// the same reason. The start decides this once: a bucket provisioned or granted after it is taken
// up by the next start. A lookup or a start of the loop that fails otherwise, a request left
// unanswered or a reconnect, ends the start with its error, as the store's own open does, so the
// restart asks again.
func openCIWebhookStore(ctx context.Context, client *bus.Client, logger *logging.Logger, env func(string) string, mergeWindowApp string, replicas int, urls []string, connectOptions ...bus.ConnectOption) (*ciWebhookStore, error) {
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

	options := []cistore.Option{cistore.WithReplicas(replicas), cistore.WithTTL(bus.CIStateBucketMaxAge), cistore.WithVerify(verify), cistore.WithMergeWindowApp(mergeWindowApp)}
	evidence, refused := cistore.OpenEvidenceBucket(ctx, evidenceClient.Conn, evidenceClient.JS())
	switch {
	case refused == nil:
		options = append(options, cistore.WithEvidenceBucket(evidence))
	case !evidenceNotReady(refused):
		return nil, fmt.Errorf("open the CI evidence bucket: %w", refused)
	}
	store, err := cistore.Open(ctx, client.Conn, logger, options...)
	if err != nil {
		return nil, fmt.Errorf("open the CI store: %w", err)
	}
	ci := &ciWebhookStore{store: store, evidence: evidenceClient, refused: refused}
	if refused == nil {
		if err := ci.startLoop(ctx, send); err != nil {
			store.StopWatch()
			return nil, err
		}
	}
	if ci.refused != nil {
		logger.Error(ciEvidenceNotReadyLine, slog.String("error", ci.refused.Error()))
	}
	opened = true
	return ci, nil
}

// startLoop starts the revision loop over ci's store, sending as send says, and keeps it in ci. A
// start whose write of the publishing state the connection's grant refuses leaves ci not ready,
// with that refusal; any other failure is the answer.
func (ci *ciWebhookStore) startLoop(ctx context.Context, send bool) error {
	revisions, err := jetstream.New(ci.evidence.Conn)
	if err != nil {
		return fmt.Errorf("open the JetStream handle of the CI revision loop: %w", err)
	}
	loopCtx, stop := context.WithCancel(context.WithoutCancel(ctx))
	loop, err := cistore.StartRevisionLoop(loopCtx, ci.store, cistore.RevisionLoopConfig{Revisions: revisions, Send: send})
	if err != nil {
		stop()
		if errors.Is(err, bus.ErrPublishDenied) {
			ci.refused = fmt.Errorf("NATS refused the CI revision loop's write to the CI evidence bucket: %w", err)
			return nil
		}
		return fmt.Errorf("start the CI revision loop: %w", err)
	}
	ci.loop, ci.stopLoop = loop, stop
	return nil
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
	return ci.store
}

// refusal is why ci's CI evidence bucket is not ready: nil where it is ready, and on a listener
// without the GitHub route.
func (ci *ciWebhookStore) refusal() error {
	if ci == nil {
		return nil
	}
	return ci.refused
}

// routes is hooks with each route that records checks in the CI store (webhookRoute.recordsChecks,
// the GitHub route) behind a gate of its own that never opens while ci's evidence bucket is not
// ready: it answers each delivery 503 "service starting", as the webhook gate answers one before
// the start opens it, and logs each one it refuses under the gate "github webhook". GitHub records
// such a delivery failed, and Dispatch's redelivery sweep asks GitHub for it again within its 72
// hours. Every other route, the Slack route, is left as it is: it records nothing in the store.
func (ci *ciWebhookStore) routes(hooks []webhookRoute, logger *logging.Logger) []webhookRoute {
	if ci.refusal() == nil {
		return hooks
	}
	routes := make([]webhookRoute, len(hooks))
	for i, hook := range hooks {
		routes[i] = hook
		if hook.recordsChecks {
			closed := newStartingGate("github webhook", logger)
			routes[i].handler = func(webhook.Publisher, *cistore.Store) http.Handler { return closed }
		}
	}
	return routes
}

// stop ends the revision loop, waits within ctx for its lease release and watch's end, then closes
// the dedicated evidence client. Closing it also ends outstanding reads when the loop times out.
func (ci *ciWebhookStore) stop(ctx context.Context) bool {
	if ci == nil {
		return true
	}
	if ci.evidence != nil {
		defer ci.evidence.Close()
	}
	if ci.loop == nil {
		return true
	}
	ci.stopLoop()
	return closedWithin(ctx, ci.loop.Done())
}
