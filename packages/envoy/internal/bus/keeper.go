package bus

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/clock"
)

const defaultKeepInterval = 30 * time.Second

// WithKeepInterval sets the keeper's period in place of defaultKeepInterval, so a test sees a
// period pass without waiting one. The period is armed on the keeper's clock (WithKeepClock). It is
// exported for the tests of the programs that connect through this package, as
// WithReconnectErrClock is: no deployment sets it, and no caller outside a test may.
func WithKeepInterval(interval time.Duration) ConnectOption {
	return clientOption(func(o *connectOpts) { o.keepInterval = interval })
}

// WithKeepClock replaces the clock the keeper arms each period on, the process's (clock.Real),
// with c: each period, defaultKeepInterval or WithKeepInterval's, is one tick of a clock.Ticker on
// c (keep). A test of a program that connects through this package hands it a clocktest.Fake,
// which reports the period the keeper arms (AwaitArmedAt), so the test moves the keeper's time
// past that period and waits for what the pass keeps, without waiting out a period or shortening
// it. Only the period is on c: the hang guard of a pass's steps runs on the client's own clock
// (WithClock), and the limit of each read of a pass on the wall clock (keepPass). It is exported for
// those tests, as WithKeepInterval is: no deployment sets it, and no caller outside a test may.
func WithKeepClock(c clock.Clock) ConnectOption {
	return clientOption(func(o *connectOpts) { o.keepClock = c })
}

// WithPullClock replaces the clock each session consumer pull of a SessionConsumers over this
// client marks the server heard on, times its stall by (SessionPull.take) and measures how long
// ago it last heard the server on (SessionPull.HeardServer), the process's (clock.Real), with c.
// A pull that hears nothing from the server for twice its heartbeat on c ends with
// ErrSessionPullStalled, so a test of a program that connects through this package hands it a
// clocktest.Fake that nothing moves where the server stays live: no pull then calls itself stalled
// because a loaded machine delayed the server's heartbeats past the stall on the machine's clock.
// It is exported for those tests, as WithKeepClock is: no deployment sets it, and no caller
// outside a test may.
func WithPullClock(c clock.Clock) ConnectOption {
	return clientOption(func(o *connectOpts) { o.pullClock = c })
}

func withKeeperStepGuard(guard time.Duration) ConnectOption {
	return clientOption(func(o *connectOpts) { o.keeperStepGuard = guard })
}

// WithStartHangGuard sets the start's hang guard of the client in place of startHangGuard: the
// bound of each step of a start that waits on the cluster, which each open of a bucket on the
// client's connection (EnsureKeyValue), each update of such a bucket's age (SetKeyValueMaxAge) and
// the client's own ensure of the stream (ensureStreamWithConfig) arm, and which each step of its
// keeper's passes arms too, unless withKeeperStepGuard set that one. A d of zero or less keeps
// startHangGuard. It serves two kinds of caller: a test build of a program that connects through
// this package, whose process no clock or option of a test reaches (cmd/listener's main sets it
// only from its test-build variable, storeRequestWaitBuild, which is empty in every deployed
// build), and a client in a test's own process whose start the row needs answered, which sets the
// time left to the shared give-up. No deployment sets it, and production keeps startHangGuard's
// 36 s.
func WithStartHangGuard(d time.Duration) ConnectOption {
	return clientOption(func(o *connectOpts) { o.startGuard = d })
}

// startKeeper starts the keeper of a client whose start ensured the stream with cfg
// (ensureStreamWithConfig), which keeps the client's buckets (WithKeptBuckets, KeepBucket) at
// cfg's copies too: the constructor's start once install has returned, and the first connection's
// on a client that connects in the background (startKeeperOnce), which a Close or Drain can stop
// first. A client already stopped starts none. The client's stop ends it (Close and Drain wait for
// it: awaitKeeper). The check and keeperDone's write are one step under mu, and Close and Drain
// stop the client before awaitKeeper reads keeperDone under mu, so a keeper either sees the stop
// or is waited for.
func (c *Client) startKeeper(cfg nats.StreamConfig, interval time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stopped() {
		return
	}
	c.keeperDone = make(chan struct{})
	go c.keep(c.keeperDone, cfg, interval)
}

// KeepBucket adds bucket to the ones this client's keeper raises back to the deployment's replica
// count every period (WithKeptBuckets), from the next pass on: a program that opens a bucket only
// once something else succeeded - the listener opens the listener state bucket only when its NATS
// user may (openListenerState) - names it here rather than at its connect, where a pod without
// the grant would have the keeper refused on it every period. A bucket the client already keeps
// is not added twice. A client that runs no keeper (it does not own the stream) keeps the name
// and raises nothing.
func (c *Client) KeepBucket(bucket string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if slices.Contains(c.keptBuckets, bucket) {
		return
	}
	c.keptBuckets = append(slices.Clone(c.keptBuckets), bucket)
}

// buckets is the list the keeper's next pass raises (KeepBucket).
func (c *Client) buckets() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.keptBuckets
}

// deployment's settings and this binary ask of the stream (keepStream) and raises each of the
// client's buckets (WithKeptBuckets, KeepBucket) back to the deployment's copies (keepBuckets),
// until the client stops. A start's reconcile can lose to a concurrent start with other settings
// or subjects, since JetStream's stream update has no compare-and-swap (ensureStreamWithConfig),
// and an operator can lower either by hand; the keeper ends both within one period. A pass waits
// for a live connection: a pass while the client is not connected is skipped, and none starts once
// the client has stopped, though a tick and the stop came together. A pass that fails is logged and
// the next period tries again: the keeper never stops the client or the process. A failure once
// the client has stopped is the stop's, and is not logged. Each pass that ran is counted once it
// has ended (keepPasses); a tick skipped while the client is not connected counts nothing. The
// ticks are a clock.Ticker's, which on clock.Real come as a time.Ticker's do, and the tick after
// each is armed only once that tick's pass has been counted or skipped, so a test that sees the
// next period armed on a clocktest.Fake knows the pass before it has ended.
func (c *Client) keep(done chan struct{}, cfg nats.StreamConfig, interval time.Duration) {
	defer close(done)
	ticks := clock.NewTicker(c.keepClock, interval, false)
	defer ticks.Stop()
	for {
		select {
		case <-c.stopCh:
			return
		case <-ticks.C():
			ticks.Took()
		}
		if c.stopped() {
			return
		}
		if c.Connected() {
			c.keepPass(&cfg, c.buckets())
			c.keepPasses.Add(1)
		}
		ticks.Next()
	}
}

func (c *Client) keepPass(cfg *nats.StreamConfig, buckets []string) {
	ctx, cancel := c.untilStopped()
	defer cancel()
	defaultsAnUnsetCap, err := c.connectedDefaultsAnUnsetCap(ctx, c.Connection())
	js := c.JS()
	var restored []string
	if err == nil {
		if err := c.keeperStep(ctx, func(ctx context.Context) error {
			return c.createRetentionDurableFirst(ctx, js)
		}); err != nil && !c.stopped() {
			c.warnRetentionStep("envoy nats retention durable not created before the keeper's stream pass", err)
		}
		err = c.keeperStep(ctx, func(ctx context.Context) (err error) {
			restored, err = keepStream(c.withRetentionConfirmed(ctx), c.log(), js, cfg, defaultsAnUnsetCap)
			return err
		})
	}
	switch {
	case err != nil && c.stopped():
		return
	case err != nil:
		c.log().Warn("envoy nats keeper could not restore the stream", slog.String("name", c.name), slog.String("stream", Stream), slog.String("error", err.Error()))
	case len(restored) > 0:
		c.log().Warn("envoy nats keeper restored the stream", slog.String("name", c.name), slog.String("stream", Stream), slog.String("restored", strings.Join(restored, ", ")))
	}
	if err == nil {
		if err := c.keeperStep(ctx, func(ctx context.Context) error {
			return c.switchRetention(ctx, js, false)
		}); err != nil && !c.stopped() {
			c.warnRetentionStep("envoy nats stream retention not switched; the keeper tries again", err)
		}
	}
	c.keepBuckets(ctx, js, buckets, cfg.Replicas)
}

func (c *Client) keeperStep(ctx context.Context, run func(ctx context.Context) error) error {
	guard := c.ownStartGuard()
	if c.keeperStepGuard > 0 {
		guard = c.keeperStepGuard
	}
	ctx, cancel := hangGuard(withWaitClock(ctx, c.ownClock()), guard)
	defer cancel()
	return run(ctx)
}

func (c *Client) keepBuckets(ctx context.Context, js nats.JetStreamContext, buckets []string, replicas int) {
	if replicas <= 1 {
		return
	}
	for _, bucket := range buckets {
		if c.stopped() {
			return
		}
		read := bucketRequestKey{bucket, bucketStreamInfo}
		update := bucketRequestKey{bucket, bucketStreamUpdate}
		updateBefore := c.bucketRefusalDeadline(update)
		if c.now().Before(updateBefore) {
			continue
		}
		var info *nats.StreamInfo
		var from int
		var readBefore time.Time
		err := c.keeperStep(ctx, func(ctx context.Context) (err error) {
			info, err = probeCopiedBucket(ctx, c, read, func() (*nats.StreamInfo, error) {
				readBefore = c.bucketRefusalDeadline(read)
				return readBucketStream(ctx, c.log(), js, bucket)
			})
			if err != nil {
				return err
			}
			from, err = raiseStream(ctx, c.log(), js, info, replicas)
			return err
		})
		if err != nil && c.stopped() {
			return
		}
		if errors.Is(err, ErrCopiedBucketGrantBackoff) {
			continue
		}
		refused := grantRefused(err)
		var deniedKey bucketRequestKey
		if refused {
			deniedKey = read
			if info != nil {
				deniedKey = update
			}
			if subject, ok := RefusedPublishSubject(err); ok {
				if key, tracked := c.bucketSubjectKey(subject); tracked && key.scheduled() {
					deniedKey = key
				}
			}
		}
		if c.clearKeeperRefusals(answeredRequests(bucket, info, from, err), deniedKey) {
			c.log().Info("envoy nats keeper's grant now covers a bucket the server refused it", slog.String("name", c.name), slog.String("bucket", bucket))
		}
		if refused {
			before := readBefore
			if deniedKey.kind == bucketStreamUpdate {
				before = updateBefore
			}
			if c.recordKeeperBucketRefusal(deniedKey, before) {
				c.log().Warn("envoy nats keeper may not raise a bucket under its grant; it asks again after the backoff",
					slog.String("name", c.name), slog.String("bucket", bucket), slog.String("error", err.Error()),
					slog.String("probe_again_in", c.copiedBucketBackoff().String()))
			}
			continue
		}
		switch {
		case errors.Is(err, nats.ErrStreamNotFound):
		case err != nil:
			c.log().Warn("envoy nats keeper could not raise a bucket", slog.String("name", c.name), slog.String("bucket", bucket), slog.String("error", err.Error()))
		case from > 0:
			c.log().Warn("envoy nats keeper raised a bucket", slog.String("name", c.name), slog.String("bucket", bucket), slog.String("replicas", fmt.Sprintf("%d -> %d", from, replicas)))
		}
	}
}

func answeredRequests(bucket string, info *nats.StreamInfo, from int, err error) [2]bucketRequestKey {
	var answered [2]bucketRequestKey
	apiAnswer := serverAnswered(err)
	if info != nil || apiAnswer {
		answered[0] = bucketRequestKey{bucket, bucketStreamInfo}
	}
	if info != nil && (from > 0 || apiAnswer) {
		answered[1] = bucketRequestKey{bucket, bucketStreamUpdate}
	}
	return answered
}

func serverAnswered(err error) bool {
	var apiErr *nats.APIError
	return !unanswered(err) && errors.As(err, &apiErr)
}

func grantRefused(err error) bool {
	return errors.Is(err, nats.ErrPermissionViolation)
}

func (c *Client) awaitKeeper() {
	c.mu.Lock()
	done := c.keeperDone
	c.mu.Unlock()
	if done != nil {
		<-done
	}
}

func keepStream(ctx context.Context, logger *slog.Logger, js nats.JetStreamContext, cfg *nats.StreamConfig, defaultsAnUnsetCap bool) ([]string, error) {
	info, err := readAgain(ctx, logger, Stream+" STREAM.INFO", readLimitOf(ctx), func() (*nats.StreamInfo, error) { return js.StreamInfo(Stream) })
	if err != nil {
		return nil, err
	}
	if leavesStreamAsItIs(ctx, info) {
		return nil, nil
	}
	kept := keptStream(info, cfg, defaultsAnUnsetCap)
	if reflect.DeepEqual(kept, info.Config) {
		return nil, nil
	}
	if err := roleLanesLeftToAStart(info); err != nil {
		return nil, err
	}
	keep := func(current *nats.StreamInfo) (nats.StreamConfig, bool) {
		if leavesStreamAsItIs(ctx, current) || roleLanesLeftToAStart(current) != nil {
			return nats.StreamConfig{}, false
		}
		return keptStream(current, cfg, defaultsAnUnsetCap), true
	}
	update, err := updateStream(ctx, logger, js, info, keep, func(again *nats.StreamInfo) bool {
		kept, write := keep(again)
		return write && reflect.DeepEqual(kept, again.Config)
	})
	switch {
	case err != nil:
		return nil, refusedSettings(err, &update.from.Config, &update.sent)
	case update.declined && !leavesStreamAsItIs(ctx, update.from):
		return nil, roleLanesLeftToAStart(update.from)
	case update.declined:
		return nil, nil
	}
	return restoredFields(&update.from.Config, &update.sent), nil
}

func roleLanesLeftToAStart(info *nats.StreamInfo) error {
	roleLanes := slices.DeleteFunc(slices.Clone(info.Config.Subjects), func(subject string) bool { return !subjectCapturesRoleLanes(subject) })
	if len(roleLanes) == 0 {
		return nil
	}
	return fmt.Errorf("the stream carries subjects that capture the role lanes, which only a start moves off it: %s", strings.Join(roleLanes, ", "))
}

func restoredFields(deployed, kept *nats.StreamConfig) []string {
	var restored []string
	if kept.Replicas != deployed.Replicas {
		restored = append(restored, fmt.Sprintf("replicas %d -> %d", deployed.Replicas, kept.Replicas))
	}
	if kept.MaxBytes != deployed.MaxBytes {
		restored = append(restored, fmt.Sprintf("max_bytes %d -> %d", deployed.MaxBytes, kept.MaxBytes))
	}
	if kept.MaxConsumers != deployed.MaxConsumers {
		restored = append(restored, fmt.Sprintf("max_consumers %d -> %d", deployed.MaxConsumers, kept.MaxConsumers))
	}
	if kept.AllowMsgTTL != deployed.AllowMsgTTL {
		restored = append(restored, "allow_msg_ttl enabled")
	}
	if kept.MaxAge != deployed.MaxAge {
		restored = append(restored, fmt.Sprintf("max_age %s -> %s", deployed.MaxAge, kept.MaxAge))
	}
	if kept.Duplicates != deployed.Duplicates {
		restored = append(restored, fmt.Sprintf("duplicate_window %s -> %s", deployed.Duplicates, kept.Duplicates))
	}
	if kept.Discard != deployed.Discard {
		restored = append(restored, fmt.Sprintf("discard %s -> %s", deployed.Discard, kept.Discard))
	}
	if id := kept.Metadata[StreamIDMetadataKey]; id != deployed.Metadata[StreamIDMetadataKey] {
		restored = append(restored, fmt.Sprintf("%s added as %s", StreamIDMetadataKey, id))
	}
	if added := kept.Subjects[len(deployed.Subjects):]; len(added) > 0 {
		restored = append(restored, "subjects added "+strings.Join(added, " "))
	}
	return restored
}
