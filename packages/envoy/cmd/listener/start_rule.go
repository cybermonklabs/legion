package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/config"
	"github.com/sjawhar/envoy/internal/dedupe"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/natsversion"
)

const startRetry = 2 * time.Second

const (
	refusedRetryFirst = time.Second
	refusedRetryCap   = 30 * time.Second
)

type refusedBackoff struct{ next time.Duration }

func newRefusedBackoff(first time.Duration) refusedBackoff { return refusedBackoff{next: first} }

func (b *refusedBackoff) take() time.Duration {
	wait := b.next
	b.next = min(2*wait, refusedRetryCap)
	return wait
}

type startClass int

const (
	classCredentialRefused startClass = iota
	classClusterState
	classGrantRefused
	classConnectionLimit
	classUnreachable
	classAccountState
	classSubjectsOverlap
	classOther
	classEdgeStreamMissing
	classReleaseRefused
	classCredentialWait
	classStoreNotMade

	classCount
)

type startLine struct {
	msg   string
	attrs []slog.Attr
}

type startHook func(backoff *startBackoff, err error) hookAnswer

type hookAnswer int

const (
	hookPass hookAnswer = iota
	hookWaited
	hookStop
)

type startStep struct {
	logger            *logging.Logger
	what              []slog.Attr
	clusterState      func(err error) (code int, ok bool)
	copies            slog.Attr
	credentialRefused func(err error) bool
	grantRefusal      func(err error) (violation error, refused []slog.Attr)
	grantLine         string
	limit             startLine
	unreachable       startLine
	accountState      func(err error) (code int, ok bool)
	accountLine       string
	overlap           startLine
	other             startLine
	answered          func()
	ends              func(err error)
	hooks             []startHook
}

func replicasSetting(replicas int) slog.Attr {
	return slog.String("setting", fmt.Sprintf("%s=%d", bus.ReplicasEnvVar, replicas))
}

// startBackoff is a step's waits, one per class, and when the step's run of JetStream's
// "temporarily unavailable" answers began. Its clock times both: production's is the real one.
type startBackoff struct {
	waits            [classCount]refusedBackoff
	unavailableSince time.Time
	clock            clock.Clock
}

func newStartBackoff(c clock.Clock) *startBackoff {
	b := &startBackoff{clock: c}
	for class := range b.waits {
		b.waits[class] = newRefusedBackoff(refusedRetryFirst)
	}
	return b
}

func (b *startBackoff) take(class startClass) time.Duration { return b.waits[class].take() }

func (b *startBackoff) wait(d time.Duration) { _ = b.clock.Sleep(context.Background(), d) }

func (b *startBackoff) sleep(logger *logging.Logger, class startClass, level slog.Level, line string, err error, attrs ...slog.Attr) {
	b.wait(b.log(logger, class, level, line, err, attrs...))
}

func (b *startBackoff) log(logger *logging.Logger, class startClass, level slog.Level, line string, err error, attrs ...slog.Attr) time.Duration {
	wait := b.take(class)
	logger.LogEvent(level, line, slices.Concat(attrs, []slog.Attr{slog.String("error", err.Error()), slog.String("retry_in", wait.String())})...)
	return wait
}

func (b *startBackoff) clusterLevel(code int) slog.Level {
	if code != int(nats.JSErrCodeJetStreamNotAvailable) && code != int(nats.JSErrCodeInsufficientResourcesErr) {
		return slog.LevelError
	}
	now := b.clock.Now()
	if b.unavailableSince.IsZero() {
		b.unavailableSince = now
	}
	if now.Sub(b.unavailableSince) < clusterUnavailableWarnFor {
		return slog.LevelWarn
	}
	return slog.LevelError
}

type startFailure struct {
	class     startClass
	code      int
	violation error
	refused   []slog.Attr
}

func (s *startStep) classify(err error) startFailure {
	if s.credentialRefused != nil && s.credentialRefused(err) {
		return startFailure{class: classCredentialRefused}
	}
	last := bus.LastTryError(err)
	if s.clusterState != nil {
		if code, ok := s.clusterState(last); ok {
			return startFailure{class: classClusterState, code: code}
		}
	}
	if s.grantRefusal != nil {
		if violation, refused := s.grantRefusal(err); violation != nil {
			return startFailure{class: classGrantRefused, violation: violation, refused: refused}
		}
	}
	if s.limit.msg != "" && connectionLimitRefusal(last) {
		return startFailure{class: classConnectionLimit}
	}
	if natsConnectionError(last) {
		return startFailure{class: classUnreachable}
	}
	if s.accountState != nil {
		if code, ok := s.accountState(last); ok {
			return startFailure{class: classAccountState, code: code}
		}
	}
	if s.overlap.msg != "" && overlapRefusal(last) {
		return startFailure{class: classSubjectsOverlap}
	}
	return startFailure{class: classOther}
}

func (s *startStep) waitOut(backoff *startBackoff, err error) (stop bool) {
	for _, hook := range s.hooks {
		switch hook(backoff, err) {
		case hookWaited:
			return false
		case hookStop:
			return true
		}
	}
	backoff.wait(s.logFailure(backoff, err))
	return false
}

func (s *startStep) logFailure(backoff *startBackoff, err error) time.Duration {
	failure := s.classify(err)
	switch failure.class {
	case classClusterState:
		attrs := slices.Concat(s.what, []slog.Attr{s.copies, slog.Int("code", failure.code)})
		return backoff.log(s.logger, classClusterState, backoff.clusterLevel(failure.code), clusterStateLine, err, attrs...)
	case classGrantRefused:
		s.admit()
		attrs := slices.Concat(failure.refused, []slog.Attr{slog.String("subject", refusedSubject(failure.violation))})
		return backoff.log(s.logger, classGrantRefused, slog.LevelError, s.grantLine, failure.violation, attrs...)
	case classConnectionLimit:
		return backoff.log(s.logger, classConnectionLimit, slog.LevelError, s.limit.msg, err, s.limit.attrs...)
	case classAccountState:
		s.admit()
		attrs := slices.Concat(s.what, []slog.Attr{slog.Int("code", failure.code)})
		return backoff.log(s.logger, classAccountState, slog.LevelError, s.accountLine, err, attrs...)
	case classSubjectsOverlap:
		s.admit()
		return backoff.log(s.logger, classSubjectsOverlap, slog.LevelError, s.overlap.msg, err, s.overlap.attrs...)
	case classOther:
		if s.other.msg != "" {
			return backoff.log(s.logger, classOther, slog.LevelError, s.other.msg, err, s.other.attrs...)
		}
		fallthrough
	case classCredentialRefused:
		if s.ends != nil {
			s.ends(err)
		}
	}
	s.logger.Warn(s.unreachable.msg, slices.Concat(s.unreachable.attrs,
		[]slog.Attr{slog.String("error", err.Error()), slog.String("retry_in", startRetry.String())})...)
	return startRetry
}

func (s *startStep) admit() {
	if s.answered != nil {
		s.answered()
	}
}

func runStartStep[T any](step startStep, try func() (T, error)) T {
	return runStartStepOn(clock.Real(), step, try)
}

// runStartStepOn is runStartStep with its waits and its cluster window on c.
func runStartStepOn[T any](c clock.Clock, step startStep, try func() (T, error)) T {
	backoff := newStartBackoff(c)
	for {
		opened, err := try()
		if err == nil {
			return opened
		}
		if step.waitOut(backoff, err) {
			var none T
			return none
		}
	}
}

const clusterStateLine = "start refused by the NATS cluster's state; retrying"

const clusterUnavailableWarnFor = 30 * time.Second

const (
	storeBucketRefusedLine      = "KV bucket refused by the NATS grant; retrying"
	spentProofBucketRefusedLine = "spent-proof bucket refused by the NATS grant; retrying"
	roleLaneRefusedLine         = "role lane refused by the NATS grant; retrying"
	relayRepliesRefusedLine     = "session relay reply subscription refused by the NATS grant; retrying"
	relaySocketsRefusedLine     = "relay socket connection refused by the NATS grant; retrying"
	streamRefusedLine           = "notification stream refused by the NATS grant; retrying"
	ciEventsStreamRefusedLine   = "CI events stream refused by the NATS grant; retrying"
)

const (
	streamAccountStateLine           = "notification stream refused by the NATS account's limits or the server's state; retrying"
	storeBucketAccountStateLine      = "KV bucket refused by the NATS account's limits or the server's state; retrying"
	spentProofBucketAccountStateLine = "spent-proof bucket refused by the NATS account's limits or the server's state; retrying"
	listenerStateAccountStateLine    = "listener state bucket refused by the NATS account's limits or the server's state; retrying"
)

const connectionLimitLine = "NATS connect refused by a connection limit; retrying"

const streamOverlapLine = "notification stream refused because another stream holds its subjects; retrying"

const (
	listenerStateOpenFailedLine        = "listener state bucket open failed; retrying"
	listenerStateCredentialRefusedLine = "listener state bucket connection's credential refused at start; trying again"
	listenerStateEndedLine             = "listener state bucket connection failed"
	listenerStateNotMadeLine           = "listener state bucket missing, and this process makes no store; retrying until it exists"
	listenerStateRefusedLine           = "listener state bucket refused by the NATS grant; delivering without a lease and retrying"
)

const natsReleaseRefusedLine = "nats-server release below the listener's floor; retrying"

const listenerGrant = "infra/core ListenerPermissions"

const edgeListenerGrant = "infra/core EdgePermissions"

const webhookListenerGrant = "infra/core WebhookListenerHostPermissions"

func grantName(edge *edgeGrant) string {
	if edge != nil {
		return edgeListenerGrant
	}
	return listenerGrant
}

func natsConnectionError(err error) bool {
	for _, transient := range []error{
		io.EOF, io.ErrUnexpectedEOF, syscall.ECONNREFUSED, syscall.ECONNRESET, context.DeadlineExceeded,
		nats.ErrNoServers, nats.ErrTimeout, nats.ErrNoResponders, nats.ErrNoStreamResponse,
		nats.ErrConnectionClosed, nats.ErrDisconnected, nats.ErrConnectionReconnecting, nats.ErrStaleConnection,
		bus.ErrReconnecting, bus.ErrRequestLostWithConnection, bus.ErrNotFromLeader, bus.ErrOtherAnswer, errAuthenticationTimeout,
	} {
		if errors.Is(err, transient) {
			return true
		}
	}
	if netErr := net.Error(nil); errors.As(err, &netErr) {
		return true
	}
	var jsErr nats.JetStreamError
	if errors.As(err, &jsErr) {
		api := jsErr.APIError()
		return api != nil && api.Code == http.StatusServiceUnavailable
	}
	return false
}

var errAuthenticationTimeout = errors.New("nats: authentication timeout")

func connectionLimitRefusal(err error) bool {
	return errors.Is(err, errServerConnectionLimit) || errors.Is(err, nats.ErrMaxConnectionsExceeded) ||
		errors.Is(err, nats.ErrMaxAccountConnectionsExceeded)
}

var errServerConnectionLimit = errors.New("nats: maximum connections exceeded")

const streamSubjectsOverlapCode nats.ErrorCode = 10065

func overlapRefusal(err error) bool {
	var answer *nats.APIError
	return errors.As(err, &answer) && answer.ErrorCode == streamSubjectsOverlapCode
}

func connectListener(cfg config.Service, edge *edgeGrant, instance string, logger *logging.Logger, start *natsStart) *bus.Client {
	return runStartStep(connectListenerStep(cfg, edge, logger, start), func() (*bus.Client, error) {
		return connectListenerBus(cfg, edge, instance, start)
	})
}

func connectListenerStep(cfg config.Service, edge *edgeGrant, logger *logging.Logger, start *natsStart) startStep {
	stream := slog.String("stream", bus.Stream)
	edgeStreamMissing := func(backoff *startBackoff, err error) hookAnswer {
		if !errors.Is(bus.LastTryError(err), errEdgeStreamMissing) {
			return hookPass
		}
		start.admitted()
		backoff.sleep(logger, classEdgeStreamMissing, slog.LevelError, edgeStreamMissingLine, err, stream)
		return hookWaited
	}
	return startStep{
		logger:            logger,
		what:              []slog.Attr{stream},
		clusterState:      bus.ClusterStateAnswer,
		copies:            replicasSetting(cfg.NATSReplicas),
		credentialRefused: startCredentialRefused,
		grantRefusal: func(err error) (error, []slog.Attr) {
			last := bus.LastTryError(err)
			if !errors.Is(last, bus.ErrPublishDenied) && !errors.Is(last, nats.ErrPermissionViolation) {
				return nil, nil
			}
			return err, []slog.Attr{stream, slog.String("grant", grantName(edge))}
		},
		grantLine:    streamRefusedLine,
		limit:        startLine{msg: connectionLimitLine},
		unreachable:  startLine{msg: "NATS connect failed; retrying"},
		accountState: bus.AccountStateAnswer,
		accountLine:  streamAccountStateLine,
		overlap:      startLine{msg: streamOverlapLine, attrs: []slog.Attr{stream}},
		answered:     start.admitted,
		ends:         func(err error) { endStartOnNATS(err, start) },
		hooks:        []startHook{edgeStreamMissing},
	}
}

type stepConn struct{ conn *nats.Conn }

func (c *stepConn) close() {
	if c.conn != nil {
		c.conn.Close()
	}
}

type storeTry struct {
	stepConn
	before, after error
}

func startCredentialRefused(err error) bool {
	if bus.FinalTryRefused(err) {
		return true
	}
	for err := range bus.FinalTryChain(err) {
		if read, ok := err.(streamReadFailed); ok {
			return bus.AuthorizationRefused(read.err)
		}
	}
	return false
}

func endStartOnNATS(err error, start *natsStart) {
	if bus.AuthorizationRefused(err) {
		start.refused(err)
	}
	fatalListener(startFailureLine(err, start, os.LookupEnv))
}

func openStartStore[T any](client *bus.Client, logger *logging.Logger, grant, what string, buckets []string, replicas int, open func(*nats.Conn) (T, error)) T {
	try := &storeTry{}
	return runStartStep(startStoreStep(logger, grant, what, buckets, replicas, try), func() (T, error) {
		try.conn = client.Connection()
		try.before = try.conn.LastError()
		store, err := open(try.conn)
		try.after = try.conn.LastError()
		return store, err
	})
}

func startStoreStep(logger *logging.Logger, grant, what string, buckets []string, replicas int, try *storeTry) startStep {
	named := slog.String("buckets", strings.Join(buckets, ","))
	failed := startLine{msg: what + " open failed; retrying", attrs: []slog.Attr{named}}
	return startStep{
		logger:       logger,
		what:         []slog.Attr{named},
		clusterState: bus.ClusterStateAnswer,
		copies:       replicasSetting(replicas),
		grantRefusal: func(err error) (error, []slog.Attr) {
			bucket, violation := bucketRefusal(buckets, err, try.before, try.after)
			if violation == nil {
				return nil, nil
			}
			return violation, []slog.Attr{slog.String("bucket", bucket), slog.String("grant", grant)}
		},
		grantLine:    storeBucketRefusedLine,
		unreachable:  failed,
		accountState: bus.BucketAccountStateAnswer,
		accountLine:  storeBucketAccountStateLine,
		overlap:      failed,
		ends: func(err error) {
			logger.Error(what+" open failed", named, slog.String("error", err.Error()))
			try.close()
			exitListener(1)
		},
	}
}

func openSpentProofBucket(ctx context.Context, client *bus.Client, logger *logging.Logger, grant string, tokens *brokerTokens, replicas int, givesBack bool) {
	opened := &stepConn{}
	runStartStep(spentProofStep(logger, grant, replicas, opened), func() (struct{}, error) {
		opened.conn = client.Connection()
		return struct{}{}, tokens.open(ctx, opened.conn, replicas, withSpentProofRequestWait(storeRequestWait()), withProofsGivenBack(givesBack))
	})
}

func spentProofStep(logger *logging.Logger, grant string, replicas int, opened *stepConn) startStep {
	bucket := slog.String("bucket", bus.DPoPProofBucket)
	failed := startLine{msg: "spent-proof bucket open failed; retrying", attrs: []slog.Attr{bucket}}
	return startStep{
		logger:       logger,
		what:         []slog.Attr{bucket},
		clusterState: bus.ClusterStateAnswer,
		copies:       replicasSetting(replicas),
		grantRefusal: func(err error) (error, []slog.Attr) {
			if !errors.Is(err, bus.ErrPublishDenied) {
				return nil, nil
			}
			return err, []slog.Attr{bucket, slog.String("grant", grant)}
		},
		grantLine:    spentProofBucketRefusedLine,
		unreachable:  failed,
		accountState: bus.BucketAccountStateAnswer,
		accountLine:  spentProofBucketAccountStateLine,
		overlap:      failed,
		ends: func(err error) {
			logger.Error("spent-proof bucket open failed", bucket, slog.String("error", err.Error()))
			opened.close()
			exitListener(1)
		},
	}
}

type leaseConn struct {
	stepConn
	mu    sync.Mutex
	ended bool
}

func (c *leaseConn) reconnected(dial func() (*nats.Conn, error)) (*nats.Conn, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ended {
		return nil, nats.ErrConnectionClosed
	}
	if c.conn.IsClosed() {
		dialled, err := dial()
		if err != nil {
			return nil, err
		}
		c.conn = dialled
	}
	return c.conn, nil
}

func (c *leaseConn) end() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ended = true
	c.conn.Close()
}

func openDeliveryLease(ctx context.Context, urls []string, replicas int, machineID, instance string, logger *logging.Logger, start *natsStart, unreadable, storeFull *metrics.Counter) (*lease, *leaseBucketOpen) {
	open := &leaseBucketOpen{conn: &leaseConn{}, urls: urls, replicas: replicas, instance: instance, unreadable: unreadable, storeFull: storeFull}
	opened := open.conn
	l := runStartStep(deliveryLeaseStep(replicas, logger, start, &opened.stepConn), func() (*lease, error) {
		if opened.conn != nil && opened.conn.IsClosed() {
			opened.conn = nil
		}
		if opened.conn == nil {
			dialled, err := dialLease(ctx, urls, instance, os.LookupEnv)
			if err != nil {
				return nil, err
			}
			opened.conn = dialled
		}
		kv, err := openListenerState(ctx, opened.conn, replicas, listenerStateRequestWait)
		switch last := opened.conn.LastError(); {
		case err == nil || opened.conn.IsConnected():
			start.admitted()
		case bus.AuthorizationRefused(last):
			err = fmt.Errorf("%w (the connection's last error: %w)", err, last)
		}
		if err != nil {
			return nil, err
		}
		l := newLease(kv, machineID, instance, productionLeaseConfig(), time.Now, logger, open.open)
		l.disconnect = opened.end
		l.unreadable, l.storeFull = unreadable, storeFull
		return l, nil
	})
	return l, open
}

func deliveryLeaseStep(replicas int, logger *logging.Logger, start *natsStart, opened *stepConn) startStep {
	bucket := slog.String("bucket", bus.ListenerStateBucket)
	notMade := func(backoff *startBackoff, err error) hookAnswer {
		if !errors.Is(err, bus.ErrStreamNotMade) {
			return hookPass
		}
		backoff.sleep(logger, classStoreNotMade, slog.LevelError, listenerStateNotMadeLine, err, bucket)
		return hookWaited
	}
	withoutLease := func(_ *startBackoff, err error) hookAnswer {
		if !errors.Is(err, errListenerStateRefused) {
			return hookPass
		}
		logger.Error("listener lease unavailable: the NATS user lacks the grant for KV bucket "+bus.ListenerStateBucket+"; delivering without a lease",
			bucket, slog.String("grant", listenerGrant), slog.String("error", err.Error()))
		return hookStop
	}
	credentialWait := func(backoff *startBackoff, err error) hookAnswer {
		if !bus.AuthorizationRefused(err) {
			return hookPass
		}
		start.refused(err)
		left := start.waitLeft()
		if left <= 0 {
			start.stepFailed(logger, listenerStateEndedLine, err, os.LookupEnv)
			start.exit(1)
		}
		wait := min(backoff.take(classCredentialWait), left)
		logger.Warn(listenerStateCredentialRefusedLine, bucket, slog.String("error", err.Error()), slog.String("retry_in", wait.String()))
		backoff.wait(wait)
		return hookWaited
	}
	failed := startLine{msg: listenerStateOpenFailedLine, attrs: []slog.Attr{bucket}}
	return startStep{
		logger:       logger,
		what:         []slog.Attr{bucket},
		clusterState: bus.ClusterStateAnswer,
		copies:       replicasSetting(replicas),
		limit:        failed,
		unreachable:  failed,
		accountState: bus.BucketAccountStateAnswer,
		accountLine:  listenerStateAccountStateLine,
		overlap:      failed,
		ends: func(err error) {
			logger.Error("listener state bucket open failed", bucket, slog.String("error", err.Error()))
			opened.close()
			start.exit(1)
		},
		hooks: []startHook{notMade, withoutLease, credentialWait},
	}
}

func dialLease(ctx context.Context, urls []string, instance string, environment func(string) (string, bool), extra ...bus.DialOption) (*nats.Conn, error) {
	options := append([]bus.DialOption{bus.WithSilentCutDetection()}, listenerRedialOptions()...)
	options = append(options, extra...)
	if listenerSilentCutPingInterval > 0 {
		options = append(options, bus.WithSilentCutPingInterval(listenerSilentCutPingInterval))
	}
	return bus.DialContext(ctx, "envoy-listener-lease "+instance, urls, environment, options...)
}

type leaseBucketOpen struct {
	conn     *leaseConn
	urls     []string
	replicas int
	instance string
	// unreadable and storeFull are the counters of each lease that is opened here.
	unreadable, storeFull *metrics.Counter
}

func leaseBucketOpener(conn *nats.Conn, urls []string, replicas int, instance string) *leaseBucketOpen {
	return &leaseBucketOpen{conn: &leaseConn{stepConn: stepConn{conn: conn}}, urls: urls, replicas: replicas, instance: instance}
}

func (o *leaseBucketOpen) open(ctx context.Context) (bus.KeyValue, error) {
	conn, err := o.conn.reconnected(func() (*nats.Conn, error) { return dialLease(ctx, o.urls, o.instance, os.LookupEnv) })
	if err != nil {
		return bus.KeyValue{}, err
	}
	return openListenerState(ctx, conn, o.replicas, listenerStateRequestWait)
}

func joinDeliveryLease(ctx context.Context, open *leaseBucketOpen, replicas int, machineID, instance string, logger *logging.Logger) *lease {
	step := leaseJoinStep(replicas, logger)
	backoff := newStartBackoff(clock.Real())
	backoff.waits[classGrantRefused] = newRefusedBackoff(2 * refusedRetryFirst)
	wait := refusedRetryFirst
	for clock.Real().Sleep(ctx, wait) == nil {
		kv, err := open.open(ctx)
		if ctx.Err() != nil {
			return nil
		}
		if err == nil {
			logger.Info("listener state bucket opened: joining the machine's delivery lease", slog.String("bucket", bus.ListenerStateBucket))
			joined := newLease(kv, machineID, instance, productionLeaseConfig(), time.Now, logger, open.open)
			joined.disconnect = open.conn.end
			joined.unreadable, joined.storeFull = open.unreadable, open.storeFull
			return joined
		}
		wait = step.logFailure(backoff, err)
	}
	return nil
}

func startLeaseJoin(receiver *durableReceiver, open *leaseBucketOpen, client *bus.Client, podLease *atomic.Pointer[lease], joining *dedupe.Joining, replicas int, machineID, instance string, logger *logging.Logger) {
	receiver.startJoin(func(ctx context.Context) *lease {
		joined := joinDeliveryLease(ctx, open, replicas, machineID, instance, logger)
		if joined == nil {
			return nil
		}
		podLease.Store(joined)
		client.KeepBucket(bus.ListenerStateBucket)
		joining.Join(leaseLedger(joined, machineID, deliveryHandlingLimit))
		joined.Contend(ctx, receiver.receiveUp)
		joined.Start(context.Background(), receiver.receiveUp)
		return joined
	})
}

func leaseJoinStep(replicas int, logger *logging.Logger) startStep {
	bucket := slog.String("bucket", bus.ListenerStateBucket)
	return startStep{
		logger:       logger,
		what:         []slog.Attr{bucket},
		clusterState: bus.ClusterStateAnswer,
		copies:       replicasSetting(replicas),
		grantRefusal: func(err error) (error, []slog.Attr) {
			if !errors.Is(err, errListenerStateRefused) {
				return nil, nil
			}
			return err, []slog.Attr{bucket, slog.String("grant", listenerGrant)}
		},
		grantLine:   listenerStateRefusedLine,
		unreachable: startLine{msg: listenerStateOpenFailedLine, attrs: []slog.Attr{bucket}},
	}
}

func openStartConnection[T any](logger *logging.Logger, start *natsStart, failedLine, endedLine, refusedLine string, open func() (T, error)) T {
	return runStartStep(startConnectionStep(logger, start, failedLine, endedLine, refusedLine), open)
}

func startConnectionStep(logger *logging.Logger, start *natsStart, failedLine, endedLine, refusedLine string) startStep {
	release := func(backoff *startBackoff, err error) hookAnswer {
		var refused *natsversion.RefusedRelease
		if !errors.As(err, &refused) {
			return hookPass
		}
		backoff.sleep(logger, classReleaseRefused, slog.LevelError, natsReleaseRefusedLine, err,
			slog.String("release", refused.Release), slog.String("floor", refused.Floor))
		return hookWaited
	}
	failed := startLine{msg: failedLine}
	return startStep{
		logger:            logger,
		credentialRefused: bus.FinalTryRefused,
		grantRefusal: func(err error) (error, []slog.Attr) {
			if !errors.Is(err, nats.ErrPermissionViolation) {
				return nil, nil
			}
			return err, nil
		},
		grantLine:   refusedLine,
		unreachable: failed,
		other:       failed,
		ends: func(err error) {
			start.refused(err)
			start.stepFailed(logger, endedLine, err, os.LookupEnv)
			start.exit(1)
		},
		hooks: []startHook{release},
	}
}

func startReadStep(logger *logging.Logger, grant, what, stream, endedLine string) startStep {
	named := slog.String("stream", stream)
	return startStep{
		logger:       logger,
		what:         []slog.Attr{named},
		clusterState: bus.ClusterStateAnswer,
		grantRefusal: func(err error) (error, []slog.Attr) {
			if !errors.Is(err, bus.ErrPublishDenied) {
				return nil, nil
			}
			return err, []slog.Attr{named, slog.String("grant", grant)}
		},
		grantLine:    what + " refused by the NATS grant; retrying",
		unreachable:  startLine{msg: what + " read failed; retrying", attrs: []slog.Attr{named}},
		accountState: bus.AccountStateAnswer,
		accountLine:  what + " refused by the NATS account's limits or the server's state; retrying",
		ends:         func(err error) { fatalListener(fmt.Sprintf("%s: %v", endedLine, err)) },
	}
}

func serverTimeStep(logger *logging.Logger, grant string) startStep {
	return startReadStep(logger, grant, "notification stream", bus.Stream, "read the server's time at the listener's start")
}

var grantViolation = regexp.MustCompile(`(Publish|Subscription) to "([^"]*)"`)

func refusedSubject(err error) string {
	if match := grantViolation.FindStringSubmatch(err.Error()); match != nil {
		return match[2]
	}
	return ""
}

func bucketRefusal(buckets []string, err, before, after error) (string, error) {
	for _, bucket := range buckets {
		if refusesBucket(err, bucket) {
			return bucket, err
		}
		if !bus.SameError(before, after) && refusesBucket(after, bucket) {
			return bucket, after
		}
	}
	return "", nil
}

func refusesBucket(err error, bucket string) bool {
	if err == nil || !errors.Is(err, nats.ErrPermissionViolation) {
		return false
	}
	for _, match := range grantViolation.FindAllStringSubmatch(err.Error(), -1) {
		if match[1] == "Publish" {
			return bucketSubject(match[2], bucket)
		}
	}
	return false
}

func bucketSubject(subject, bucket string) bool {
	stream := ".KV_" + bucket
	return strings.HasSuffix(subject, stream) || strings.Contains(subject, stream+".") ||
		strings.HasPrefix(subject, "$KV."+bucket+".")
}
