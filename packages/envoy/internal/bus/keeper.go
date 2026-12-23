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

// defaultKeepInterval is the keeper's period (keep): how long, at most, a stream or bucket a
// concurrent start or an operator lowered stays below the deployment's settings.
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

// WithPullExpires replaces L, the expiry of each pull request a SessionConsumers over this client
// sends and the MaxRequestExpires every session consumer it creates or updates carries
// (sessionPullExpires, 30 s), with d; zero or less keeps sessionPullExpires. L bounds the pause a
// fence sets (SessionConsumers.Fence), so a test of a program that connects through this package
// shortens it to fit a fence inside the bound of a wait it has. It is exported for those tests:
// cmd/listener's main sets it only from its test-build variable (sessionPullExpiresBuild), empty in
// every deployed build, and reads no environment for it, since an L one deployment could set would
// make its consumers refuse the longer pulls of another listener through MaxRequestExpires.
func WithPullExpires(d time.Duration) ConnectOption {
	return clientOption(func(o *connectOpts) { o.pullExpires = d })
}

// withKeeperStepGuard sets the hang guard of each step of the keeper's passes in place of the
// start's hang guard (startHangGuard, unless WithStartHangGuard set another). It is a seam for this
// package's tests whose own work runs inside a step: a test that holds the keeper's update until
// its own read of the stream has come back (holdKeeperUpdates) gives the step what is left of its
// deadline, so the guard does not count the test's hold. No program sets it.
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

// startKeeper starts the keeper of a client whose start reconciled the stream with cfg
// (ensureStreamWithConfig), which keeps buckets (WithKeptBuckets) at cfg's copies too: the
// constructor's start once install has returned, and the first connection's on a client that
// connects in the background (ensureStreamOnce), which a Close or Drain can stop first. A client
// already stopped starts none. The client's stop ends it (Close and Drain wait for it:
// awaitKeeper). The check and keeperDone's write are one step under mu, and Close and Drain stop
// the client before awaitKeeper reads keeperDone under mu, so a keeper either sees the stop or is
// waited for.
func (c *Client) startKeeper(cfg nats.StreamConfig, buckets []string, interval time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.stopped() {
		return
	}
	c.keeperDone = make(chan struct{})
	go c.keep(c.keeperDone, cfg, buckets, interval)
}

// keep is the keeper: every interval on the keeper's clock (WithKeepClock) it puts back what the
// deployment's settings and this binary ask of the stream (keepStream) and raises each of buckets,
// the program's own (WithKeptBuckets), back to the deployment's copies (keepBuckets), until the
// client stops. A start's reconcile can lose to a concurrent start with other settings or
// subjects, since JetStream's stream update has no compare-and-swap (ensureStreamWithConfig), and
// an operator can lower either by hand; the keeper ends both within one period. A pass waits for a
// live connection: a pass while the client is not connected is skipped, and none starts once the
// client has stopped, though a tick and the stop came together. A pass that fails is logged and the
// next period tries again: the keeper never stops the client or the process. A failure once the
// client has stopped is the stop's, and is not logged. Each pass that ran is counted once it has
// ended (keepPasses); a tick skipped while the client is not connected counts nothing. The ticks
// are a clock.Ticker's, which on clock.Real come as a time.Ticker's do, and the tick after each is
// armed only once that tick's pass has been counted or skipped, so a test that sees the next period
// armed on a clocktest.Fake knows the pass before it has ended.
func (c *Client) keep(done chan struct{}, cfg nats.StreamConfig, buckets []string, interval time.Duration) {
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
			c.keepPass(&cfg, buckets)
			c.keepPasses.Add(1)
		}
		ticks.Next()
	}
}

// keepPass is one pass of the keeper, through the client's current JetStream context: the stream
// (keepStream), then each of buckets (keepBuckets). Each pass reads the live connection's server
// version for itself, once the connection reports one (connectedDefaultsAnUnsetCap), so a stream
// with no consumer cap, which an older server leaves unlimited and this binary therefore leaves
// alone, is raised at the first pass after the server it is connected to has been upgraded to one
// that caps such a stream at a default of its own. A pass whose connection reports no version
// until the client stops or natsversion.VersionWait passes keeps nothing of the stream that pass
// and logs why, since an empty version is no reading of the server; a pass runs only while the
// client is connected (keep). Its requests go through the client's JetStream context (Client.JS),
// so a pass the connection dropped under logs `bus: NATS is reconnecting`, not nats.go's own
// refusal.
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

// keeperStep is one step of a keeper pass. Each step's first read of the stream or a bucket, and
// the read after an update that drew no answer, is sent again while the server leaves it
// unanswered (readAgain, updateStream), and those reads end when the client stops (ctx) or the
// step's hang guard passes, the one a start's step takes (startHangGuard, unless
// WithStartHangGuard set another), or a test's (withKeeperStepGuard), armed on the client's clock
// (WithClock). Each read's own limit stays on the wall clock (readLimitOf). The step's update is
// one send under the JetStream context's own wait, which the connection's close at a stop ends too
// (awaitKeeper). The next pass makes the step again unless a bucket's grant backoff is still
// active (keepBuckets).
func (c *Client) keeperStep(ctx context.Context, run func(ctx context.Context) error) error {
	guard := c.ownStartGuard()
	if c.keeperStepGuard > 0 {
		guard = c.keeperStepGuard
	}
	ctx, cancel := hangGuard(withWaitClock(ctx, c.ownClock()), guard)
	defer cancel()
	return run(ctx)
}

// keepBuckets raises each of buckets back to replicas copies, one keeper step each: the read of
// the bucket's stream (readBucketStream), then the update that raises it when the read found
// fewer copies (raiseStream); and logs what each raise came to. One copy needs no read, since every
// stream has at least one, so a keeper of one copy asks nothing. An absent bucket is skipped
// without a line. The keeper never creates it.
//
// A refused read or update holds the bucket's next pass for the client's grant backoff. The
// keeper shares that record with other callers and logs a refusal only when it starts the
// episode, not when an earlier caller's refusal already holds the read in backoff. A server
// answer, including an API error, ends the episode for that request kind. The keeper logs
// when an episode it started ends, along with the result of the raise.
//
// An unanswered request leaves the episode open but does not extend the wait. A read that
// finds the bucket at its copies or missing sends no update, so it leaves an update's
// episode open. The backoff is timed on the client's clock (WithReconnectErrClock).
//
// The read runs in the bucket's probe slot (probeCopiedBucket), which every other probe of the
// bucket waits on, so it holds no wait for the connection: a read lost with its connection, or
// refused while nats.go reconnects it, and one made while a reconnect's handshake holds nats.go's
// connection lock, which the client's admission answers as the loss (readBucketStream), answers at
// once (WithLockHeld, sentAgain), the slot is let go, and the read is made again in a slot of its
// own once the connection is back (Reconnected, reconnectedAfterRefusal).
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
			for {
				info, err = probeCopiedBucket(ctx, c, read, func() (*nats.StreamInfo, error) {
					readBefore = c.bucketRefusalDeadline(read)
					return readBucketStream(WithLockHeld(ctx), c.log(), c, js, bucket)
				})
				if !Reconnected(ctx, err) && !c.reconnectedAfterRefusal(ctx, err) {
					break
				}
			}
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
			// A raise can read again after an unanswered update; the error names which
			// request was refused.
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

func (c *Client) reconnectedAfterRefusal(ctx context.Context, err error) bool {
	return errors.Is(err, ErrReconnecting) && ctx.Err() == nil && c.ensureConnWithContext(ctx) == nil
}

// answeredRequests identifies the bucket requests the server answered during a raise.
// A stream info result or API error answers a read. After a successful read, an update answers
// if raiseStream raised the stream (from > 0) or the server returned an API error.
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

// serverAnswered reports whether err is the server's own answer to a JetStream request: an API
// error, a stream that is not there among them (nats.ErrStreamNotFound unwraps to its
// *nats.APIError). A wait that ran out (unanswered) is no answer, and neither is any other error a
// client makes up for itself.
func serverAnswered(err error) bool {
	var apiErr *nats.APIError
	return !unanswered(err) && errors.As(err, &apiErr)
}

// grantRefused reports whether err is the server's refusal of a keeper request under the
// connection's grant: the server's permissions violation. A client names a refusal it recorded
// under the request's own subject ErrPublishDenied (deniedPublish, readAgain's one send of a
// refused read), and deniedPublishError, the one spelling of that error, wraps the violation it is
// given, which both of its callers take only as a nats.ErrPermissionViolation (publishDenial, and
// deniedPublish through onAsyncError's record), so the one test covers both.
func grantRefused(err error) bool {
	return errors.Is(err, nats.ErrPermissionViolation)
}

// awaitKeeper waits for the keeper of a stopped client to end, so it never outlives the client.
// The caller has closed the connection, or is about to have nats.go close it, which ends a
// request a pass has in flight at once. A client that never started one, as a client connecting
// in the background that stopped before its first reconcile, has none to wait for.
func (c *Client) awaitKeeper() {
	c.mu.Lock()
	done := c.keeperDone
	c.mu.Unlock()
	if done != nil {
		<-done
	}
}

// keepStream puts back what cfg, this binary's stream with the deployment's settings, asks of the
// stream and a concurrent start or an operator took away. It writes keptStream: the stream as it
// read it, with copies below cfg's count raised to it, a byte limit below cfg's, or none, raised to
// cfg's when cfg sets one, a positive consumer cap below cfg's raised to cfg's
// (streamMaxConsumers), a deployed -1 or 0 raised to it as well where the connected server caps
// such a stream at a default of its own and left exactly as it is on every server before that
// (serverDefaultsAnUnsetCap), a missing StreamIDMetadataKey added, the age, the duplicate window
// and discard set to cfg's (the same in every release, ownedStream), and each of cfg's subjects the
// stream lacks added unless it overlaps a deployed subject (keptSubjects). It does not check cfg's
// subjects for one that captures a role lane, because no subject this binary compiles captures
// one, which TestStreamConfigExcludesRoleLanes in stream_config_test.go guarantees. It never
// lowers the copies, the byte limit or the consumer cap, so an operator's raise of any of them
// stands, and never removes or replaces a subject: only a start does, since two releases with
// different subject lists would otherwise switch the stream back and forth every period. Its write
// still carries every other field as it read it, the other subjects included, so a concurrent
// write that lands between its read and its write is lost again; the keeper of the program whose
// write it was puts its part back a period later. One part never comes back that way: the keeper
// skips a subject this binary's start put in place of an overlapping one while that overlapping
// subject is back (keptSubjects), so a stale write that put the replaced subject back stands until
// this binary's next start. It returns each field it restored, old and new value, none when the
// stream already held them, in which case it sends nothing. A stream whose subjects capture the
// role lanes it leaves to a start, sending nothing and returning an error when it needs anything:
// only a start moves the role lanes off the stream, their consumers' filters first
// (migrateRoleLanesOffStream), and a write of the list the keeper read could put them back after a
// start removed them. A stream stamped with a generation higher than streamConfigGeneration
// belongs to a newer build and is left exactly as it is, as a start leaves it
// (ensureStreamWithConfig), so the two builds a release runs at once never put their own settings
// back in turn. Its first read is sent again while the server leaves it unanswered, each send up
// to its read limit (readAgain), so a cluster slow to answer one read is not logged as a stream the
// keeper could not restore. An update whose answer never came succeeds when the stream, read
// again, needs nothing more, and one the server refused as overlapping the stream itself is sent
// again until the stream needs nothing more or its sends run out (updateStream). Each update sent
// again is kept from the read before it, and none is sent when that read finds the stream a newer
// build's, carrying the role lanes, or one that runs interest retention at a lower generation
// before this client confirmed its retention durable (leftToTheRetentionDurable), the three streams
// a first read leaves alone; the fields it returns are those of the last update against the read it
// was made from, so a field another writer set between two sends is not reported as one this pass
// restored. The lines of its reads sent again go to logger.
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

// roleLanesLeftToAStart is the keeper's refusal of a stream whose subjects capture the role lanes,
// which only a start moves off it (keepStream), naming those subjects; nil when none does.
func roleLanesLeftToAStart(info *nats.StreamInfo) error {
	roleLanes := slices.DeleteFunc(slices.Clone(info.Config.Subjects), func(subject string) bool { return !subjectCapturesRoleLanes(subject) })
	if len(roleLanes) == 0 {
		return nil
	}
	return fmt.Errorf("the stream carries subjects that capture the role lanes, which only a start moves off it: %s", strings.Join(roleLanes, ", "))
}

// restoredFields names each field kept differs in from deployed, with its old and new value:
// `replicas 1 -> 3`, `max_bytes -1 -> 2000000` or `max_bytes 1000000 -> 2000000`,
// `max_consumers -1 -> 24000` or `max_consumers 1000 -> 24000`,
// `max_age 73h0m0s -> 72h0m0s`, `duplicate_window 1m0s -> 72h0m0s`,
// `discard DiscardOld -> DiscardNew`, `envoy_stream_id added as <id>`,
// `subjects added notifications.x.>`. The copies, the byte limit and the consumer cap only ever
// rise (ownedStream), and kept's subjects are deployed's with the keeper's additions after them
// (keptSubjects). Without the cap's line an operator who lowered the cap would see it back within
// a keeper period with nothing saying so.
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
