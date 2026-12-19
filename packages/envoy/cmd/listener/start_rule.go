package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/config"
	"github.com/sjawhar/envoy/internal/dedupe"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/natsversion"
)

// start_rule.go runs the start rule: which failures of a start step that reaches NATS the
// listener waits out and which end the process. cmd/listener/README.md, "Start: what ends it and
// what it waits out", is the rule's one statement. Each step names what it opens and the lines it
// logs (startStep), and runStartStep tries it until it succeeds, sorting each failure into a class
// of the rule (startStep.classify). Two opens run past the start and are judged by the same
// classes and backoffs, each in a loop of its own that ends with its context and ends nothing
// else: the lease join of a pod that started without the listener state bucket's grant
// (joinDeliveryLease) and the last-seen bucket's open (startLastSeenBucket).

// startRetry is the wait before the next try of a start step NATS did not answer
// (classUnreachable), and of an open that runs past the start for every failure no other class of
// it names (startStep.logFailure).
const startRetry = 2 * time.Second

// The first and the longest wait of a refusedBackoff. 30 s writes at most two of a refusal's
// ERROR lines a minute once the cap is reached, and a grant fixed or a member back meanwhile is
// used within 30 s.
const (
	refusedRetryFirst = time.Second
	refusedRetryCap   = 30 * time.Second
)

// refusedBackoff is the wait between the tries of a request that something outside the listener
// refuses or answers from its own state: the NATS grant, the cluster, the account or the server.
// Each wait is twice the one before, up to refusedRetryCap, so a refusal that lasts is logged
// less often while one that lifts is tried again within the cap.
type refusedBackoff struct{ next time.Duration }

// newRefusedBackoff is a backoff whose first wait is first.
func newRefusedBackoff(first time.Duration) refusedBackoff { return refusedBackoff{next: first} }

// take returns the wait before the next try and doubles the one after it.
func (b *refusedBackoff) take() time.Duration {
	wait := b.next
	b.next = min(2*wait, refusedRetryCap)
	return wait
}

// startClass is the class of the start rule a failed try of a start step falls in.
type startClass int

const (
	// classCredentialRefused is a credential the server still refuses at the step's last try,
	// once its connect has waited the refusal out: it ends the start (startStep.ends).
	classCredentialRefused startClass = iota
	// classClusterState is an answer from the NATS cluster's state (bus.ClusterStateAnswer).
	classClusterState
	// classGrantRefused is a request the NATS grant refused (startStep.grantRefusal).
	classGrantRefused
	// classConnectionLimit is a connection a connection limit refused (connectionLimitRefusal).
	classConnectionLimit
	// classUnreachable is a NATS that did not answer (natsConnectionError).
	classUnreachable
	// classAccountState is a refusal by the account's JetStream limits or the server's state
	// (bus.AccountStateAnswer, bus.BucketAccountStateAnswer).
	classAccountState
	// classOther is every other failure: the listener's own configuration, which ends the start,
	// except at a later connection (startStep.other).
	classOther
	// The classes of the failures only one step meets (startHook).
	classEdgeStreamMissing
	classReleaseRefused
	classCredentialWait

	classCount
)

// startLine is a line a start step logs, with the attributes that name what failed.
type startLine struct {
	msg   string
	attrs []slog.Attr
}

// startHook names a failure only one start step meets. It is asked before the rule's classes, so
// it names a failure no class can also name: it answers hookPass for err it does not name,
// hookWaited once it has logged err and waited out its class's backoff, and hookStop when the step
// goes on without what it opens.
type startHook func(backoff *startBackoff, err error) hookAnswer

type hookAnswer int

const (
	hookPass hookAnswer = iota
	hookWaited
	hookStop
)

// startStep is one step of the start and the lines it logs by class. A class whose line it leaves
// empty is not one of its classes, and a failure of that class falls to a later one.
type startStep struct {
	logger *logging.Logger
	// what names what the step opens, on the cluster's and the account's lines.
	what []slog.Attr
	// clusterState reads an answer from the NATS cluster's state in a failure, with the answer's
	// code, and copies names the copies the step asks for, and what chose them, on the cluster's
	// line: bus.ClusterStateAnswer and the setting (replicasSetting) for a step whose copies
	// ENVOY_NATS_REPLICAS chooses. clusterState is nil for a step that opens nothing at copies,
	// whose failures are not read as the cluster's state.
	clusterState func(err error) (code int, ok bool)
	copies       slog.Attr
	// credentialRefused reports a credential refused at the step's last try; nil for a step whose
	// connect is already made.
	credentialRefused func(err error) bool
	// grantRefusal answers the server's violation a failure carries, and the attributes that name
	// what it refused, or nil for a failure the grant did not refuse.
	grantRefusal func(err error) (violation error, refused []slog.Attr)
	grantLine    string
	limit        startLine
	unreachable  startLine
	// accountState reads the account's or the server's state in a failure: bus.AccountStateAnswer
	// for the stream, whose byte limit a setting chooses, and bus.BucketAccountStateAnswer for a
	// bucket, whose byte limit is the listener's code; nil for a step that creates nothing.
	// accountLine is its line.
	accountState func(err error) (code int, ok bool)
	accountLine  string
	// other is the line a step logs for every other failure, which it tries again; empty, every
	// other failure ends the start.
	other startLine
	// answered is told of a refusal the server sent after the step's connect got in
	// (natsStart.admitted); nil for none.
	answered func()
	// ends logs the step's last line for err and exits. It never returns. It is nil for a step no
	// failure ends: one whose other line is set and whose connect is already made. It is nil too
	// for an open that runs past the start, which ends nothing: a failure that would end a start
	// is tried again there as a NATS that did not answer is (startStep.logFailure).
	ends  func(err error)
	hooks []startHook
}

// replicasSetting names on the cluster's line the copies a step asks for when ENVOY_NATS_REPLICAS
// chose them (startStep.copies): the setting that an operator lowers where the hub cannot place
// them.
func replicasSetting(replicas int) slog.Attr {
	return slog.String("setting", fmt.Sprintf("%s=%d", bus.ReplicasEnvVar, replicas))
}

// startBackoff is a step's backoff, one doubling wait per class, and when its first "temporarily
// unavailable" answer came (clusterUnavailableWarnFor), zero until it has.
type startBackoff struct {
	waits            [classCount]refusedBackoff
	unavailableSince time.Time
}

func newStartBackoff() *startBackoff {
	b := &startBackoff{}
	for class := range b.waits {
		b.waits[class] = newRefusedBackoff(refusedRetryFirst)
	}
	return b
}

// take returns the wait before the next try of a failure of class and doubles the one after it.
func (b *startBackoff) take(class startClass) time.Duration { return b.waits[class].take() }

// sleep logs line at level with attrs, err and the class's wait as retry_in, and sleeps that wait.
func (b *startBackoff) sleep(logger *logging.Logger, class startClass, level slog.Level, line string, err error, attrs ...slog.Attr) {
	time.Sleep(b.log(logger, class, level, line, err, attrs...))
}

// log logs line at level with attrs, err and the class's wait as retry_in, and returns that wait.
func (b *startBackoff) log(logger *logging.Logger, class startClass, level slog.Level, line string, err error, attrs ...slog.Attr) time.Duration {
	wait := b.take(class)
	logger.LogEvent(level, line, slices.Concat(attrs, []slog.Attr{slog.String("error", err.Error()), slog.String("retry_in", wait.String())})...)
	return wait
}

// clusterLevel is the level of the cluster's line for an answer with code: an ERROR, but a WARN
// for a "temporarily unavailable" answer while the step's first such answer came less than
// clusterUnavailableWarnFor ago.
func (b *startBackoff) clusterLevel(code int) slog.Level {
	if code != int(nats.JSErrCodeJetStreamNotAvailable) && code != int(nats.JSErrCodeInsufficientResourcesErr) {
		return slog.LevelError
	}
	if b.unavailableSince.IsZero() {
		b.unavailableSince = time.Now()
	}
	if time.Since(b.unavailableSince) < clusterUnavailableWarnFor {
		return slog.LevelWarn
	}
	return slog.LevelError
}

// startFailure is a failed try's class, with the answer's code for the cluster's and the account's
// classes, and the server's violation and what it refused for the grant's.
type startFailure struct {
	class     startClass
	code      int
	violation error
	refused   []slog.Attr
}

// classify sorts err, a failed try of s, into the rule's class. A connect that waited out refusals
// of its credential and then failed by another error is judged by that error (bus.LastTryError).
// The classes are asked in one order for every step:
//   - the credential first, since an edge listener's read wraps a refusal beside a timeout or a
//     closed connection, which would read as a NATS that did not answer;
//   - the cluster's state before the grant, since a request the grant refuses gets no answer: an
//     answer from the cluster's state says the server took the request, and a refusal read from
//     the connection's last error was another request's (bucketRefusal);
//   - a connection limit, NATS that did not answer, the account's state, then every other.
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
	return startFailure{class: classOther}
}

// waitOut logs err, a failed try of s, by its class and waits before the next try, or ends the
// start. It answers whether the step goes on without what it opens (hookStop).
func (s *startStep) waitOut(backoff *startBackoff, err error) (stop bool) {
	for _, hook := range s.hooks {
		switch hook(backoff, err) {
		case hookWaited:
			return false
		case hookStop:
			return true
		}
	}
	time.Sleep(s.logFailure(backoff, err))
	return false
}

// logFailure logs err, a failed try of s, by its class and returns the wait before the next try,
// or ends the start. An open that runs past the start (joinDeliveryLease, startLastSeenBucket)
// asks it with no hooks and no ends, and waits the wait out itself until its context ends: a
// failure that would end a start (classCredentialRefused, and classOther with no other line) is
// logged there with the step's unreachable line and tried again after startRetry, as a NATS that
// did not answer is.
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

// admit tells the step's start that its connect got in (answered).
func (s *startStep) admit() {
	if s.answered != nil {
		s.answered()
	}
}

// runStartStep runs try, one try of step, until it succeeds, and returns what it opened; or the
// zero value once a hook of the step answers that it goes on without it.
func runStartStep[T any](step startStep, try func() (T, error)) T {
	backoff := newStartBackoff()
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

// clusterStateLine is the line a start step, the lease join (joinDeliveryLease) or the last-seen
// bucket's open (startLastSeenBucket) logs at each try the NATS server answered from its cluster's
// state, with what was refused, the setting that asked for its copies and the answer's code.
const clusterStateLine = "start refused by the NATS cluster's state; retrying"

// clusterUnavailableWarnFor is how long a start step logs clusterStateLine at WARN, not ERROR,
// for JetStream's two "temporarily unavailable" answers, the ones nats-server gives with HTTP
// status 503: the meta group with no leader (nats.JSErrCodeJetStreamNotAvailable, 10008) and
// insufficient resources (nats.JSErrCodeInsufficientResourcesErr, 10023). A routine JetStream
// leader change answers so until its election ends, and an alarm on that would call an operator
// for nothing.
const clusterUnavailableWarnFor = 30 * time.Second

// The ERRORs the start logs at each try of a step the NATS grant refused, each "<what the step
// opens> refused by the NATS grant; retrying", as a refused durable's (durableGrantRefusedLine) is.
const (
	// storeBucketRefusedLine is a store's bucket (openStartStore), with the bucket and the grant.
	storeBucketRefusedLine = "KV bucket refused by the NATS grant; retrying"
	// spentProofBucketRefusedLine is the spent-proof bucket (openSpentProofBucket), with the
	// bucket and the grant.
	spentProofBucketRefusedLine = "spent-proof bucket refused by the NATS grant; retrying"
	// roleLaneRefusedLine is the role lane's subscription, refused in both of its queue groups
	// (bus.ConnectRoleLane).
	roleLaneRefusedLine = "role lane refused by the NATS grant; retrying"
	// relayRepliesRefusedLine is the session relay's reply subscription
	// (bus.SessionConsumers.SubscribeReplies, startSessionRelays).
	relayRepliesRefusedLine = "session relay reply subscription refused by the NATS grant; retrying"
	// relaySocketsRefusedLine is an edge listener's relay socket connection (relaySockets).
	relaySocketsRefusedLine = "relay socket connection refused by the NATS grant; retrying"
	// streamRefusedLine is the notification stream's read or create (connectListener), with the
	// stream and the grant.
	streamRefusedLine = "notification stream refused by the NATS grant; retrying"
	// ciEventsStreamRefusedLine is the CI events stream's read or create (openCIEventsStream), with
	// the stream and the grant.
	ciEventsStreamRefusedLine = "CI events stream refused by the NATS grant; retrying"
)

// The ERRORs the start logs at each try of a step that the account's JetStream limits or the
// server's own failure refused, each "<what the step opens> refused by the NATS account's limits
// or the server's state; retrying".
const (
	// streamAccountStateLine is the notification stream's create or update (connectListener).
	streamAccountStateLine = "notification stream refused by the NATS account's limits or the server's state; retrying"
	// storeBucketAccountStateLine is a store's buckets (openStartStore).
	storeBucketAccountStateLine = "KV bucket refused by the NATS account's limits or the server's state; retrying"
	// spentProofBucketAccountStateLine is the spent-proof bucket (openSpentProofBucket).
	spentProofBucketAccountStateLine = "spent-proof bucket refused by the NATS account's limits or the server's state; retrying"
	// listenerStateAccountStateLine is the listener state bucket (openDeliveryLease).
	listenerStateAccountStateLine = "listener state bucket refused by the NATS account's limits or the server's state; retrying"
)

// connectionLimitLine is the line a main connect the server refused for a connection limit logs at
// each try (connectListener).
const connectionLimitLine = "NATS connect refused by a connection limit; retrying"

// The lines a listener logs as it opens the listener state bucket, each with the bucket and the
// error, and the tries' with the wait before the next try: at the start (openDeliveryLease) and in
// the lease join (joinDeliveryLease).
const (
	// listenerStateOpenFailedLine is a try that failed for want of NATS, at WARN, or that a
	// connection limit refused at the start, at ERROR.
	listenerStateOpenFailedLine = "listener state bucket open failed; retrying"
	// listenerStateCredentialRefusedLine is a dial at the start whose credential the server
	// refused while the start's wait out of a refused credential lasts, at WARN.
	listenerStateCredentialRefusedLine = "listener state bucket connection's credential refused at start; trying again"
	// listenerStateEndedLine is the ERROR that ends the start once a refusal of the credential has
	// outlasted that wait, naming the credential (natsStart.stepFailed).
	listenerStateEndedLine = "listener state bucket connection failed"
	// listenerStateRefusedLine is a try of a listener delivering without a lease that its NATS
	// grant refuses again (joinDeliveryLease), at ERROR, with the grant it lacks, the refused
	// subject, the server's text and the wait before the next try, as the start's refused steps
	// log theirs (startStep.logFailure).
	listenerStateRefusedLine = "listener state bucket refused by the NATS grant; delivering without a lease and retrying"
)

// natsReleaseRefusedLine is the ERROR the start logs at each try of the session consumers'
// connection whose server is a nats-server release below the listener's floor (natsversion, asked
// as bus.ConnectSessionConsumers opens the connection), with the server's release and the floor
// (natsversion.FixedReleases).
const natsReleaseRefusedLine = "nats-server release below the listener's floor; retrying"

// listenerGrant names the grant that gives the listener's NATS user its KV buckets and its
// notification stream, for the lines that report a bucket or the stream the grant refuses: the
// start's bucket and stream lines of every listener but an edge one (grantName), and the listener
// state bucket's lines, which an edge listener never logs, since it opens no lease.
const listenerGrant = "infra/core ListenerPermissions"

// edgeListenerGrant names an edge listener's grant (natsgrant.Edge) in the start's bucket and
// stream refusal lines (grantName): that grant creates and raises no bucket and creates no stream.
const edgeListenerGrant = "infra/core EdgePermissions"

// webhookListenerGrant names the grant of the listener that receives GitHub's webhook
// (natsgrant.WebhookListenerHost), which holds the CI events stream's read and create, in that
// stream's refusal line (ciEventsStreamStep).
const webhookListenerGrant = "infra/core WebhookListenerHostPermissions"

// grantName is the grant the bucket and stream refusal lines of the listener's start name:
// edgeListenerGrant for an edge listener (edge set), listenerGrant for every other.
func grantName(edge *edgeGrant) string {
	if edge != nil {
		return edgeListenerGrant
	}
	return listenerGrant
}

// natsConnectionError reports whether err is a failure to reach NATS, or to get an answer from it,
// that a later attempt can get past: no server answered the dial or closed it during the
// handshake, the server ended the handshake for a CONNECT it did not take within its auth_timeout
// (errAuthenticationTimeout), a request ran out of time, found no responder or was lost with its
// connection (bus.ErrRequestLostWithConnection), the connection closed or is reconnecting, nats.go's
// errors for those or the bus's name for a request sent while nats.go reconnects
// (bus.ErrReconnecting), whose own error can be nats.go's words that say nothing true, such as a KV
// lookup's that the server is too old for KV, or JetStream answered that it is not available yet.
// Any other error, a credential or configuration the connect refuses before it dials among them, is
// not one. The classifier asks bus.ClusterStateAnswer first, so JetStream's "temporarily
// unavailable" is waited out as the cluster's state it is (startStep.classify).
func natsConnectionError(err error) bool {
	for _, transient := range []error{
		io.EOF, io.ErrUnexpectedEOF, syscall.ECONNREFUSED, syscall.ECONNRESET, context.DeadlineExceeded,
		nats.ErrNoServers, nats.ErrTimeout, nats.ErrNoResponders, nats.ErrNoStreamResponse,
		nats.ErrConnectionClosed, nats.ErrDisconnected, nats.ErrConnectionReconnecting, nats.ErrStaleConnection,
		bus.ErrReconnecting, bus.ErrRequestLostWithConnection, errAuthenticationTimeout,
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

// errAuthenticationTimeout is the server ending a connect whose CONNECT it did not take within its
// auth_timeout, as the connect's handshake meets it: nats-server sends -ERR 'Authentication
// Timeout' and closes the connection (server/client.go authTimeout), and nats.go returns the
// protocol error it read in place of the handshake's PONG, "nats: Authentication Timeout", whose Is
// method matches a target by its own text lowered (natsProtoErr.Is in nats.go v1.55.0), so it
// matches this error, and nats.go names no error of its own for it. A slow link or a loaded server
// makes it, no setting of the listener's does, and the next dial gets past it.
var errAuthenticationTimeout = errors.New("nats: authentication timeout")

// connectionLimitRefusal reports whether err is a server refusing a connection for a connection
// limit: its own (errServerConnectionLimit, as the connect's handshake meets it, or
// nats.ErrMaxConnectionsExceeded, as nats.go names it when the refusal reaches a connection's read
// loop after its handshake) or the account's (nats.ErrMaxAccountConnectionsExceeded). Either is
// the server's state, which a connection that closes frees, and never the listener's
// configuration.
func connectionLimitRefusal(err error) bool {
	return errors.Is(err, errServerConnectionLimit) || errors.Is(err, nats.ErrMaxConnectionsExceeded) ||
		errors.Is(err, nats.ErrMaxAccountConnectionsExceeded)
}

// errServerConnectionLimit is the server's own connection limit as the connect's handshake meets
// it: nats-server sends -ERR 'maximum connections exceeded' (its ErrTooManyConnections,
// server/client.go maxConnExceeded) in place of the PONG the handshake waits for, and nats.go
// returns that as its protocol error, "nats: maximum connections exceeded", whose Is method matches
// a target by its own text lowered (natsProtoErr.Is in nats.go v1.55.0). So the refusal matches
// this error and never nats.ErrMaxConnectionsExceeded, whose text is "nats: server maximum
// connections exceeded" and which nats.go sets only when the refusal reaches a connection's read
// loop after its handshake (processErr). The account's limit reaches the handshake in
// nats.ErrMaxAccountConnectionsExceeded's own words, so that error matches it.
var errServerConnectionLimit = errors.New("nats: maximum connections exceeded")

// connectListener connects to NATS and reconciles the stream the listener owns
// (bus.ConnectOwningStream), as instance, at the deployment's replica count and byte limit and
// with the buckets it keeps (listenerStreamOptions), by the start rule. Each try's connect waits
// out a refusal of its credential under start's bound (connectListenerBus, natsStart.options), and
// a refusal still there at the try's end ends the start (startCredentialRefused), its last line
// naming the credential (startFailureLine). A grant's refusal and the account's state come after
// the connect got in (natsStart.admitted). An edge listener owns no stream: its start reads it in
// place of the reconcile, and a stream the server does not hold is tried again until a shared
// listener, whose grant may, creates it (errEdgeStreamMissing).
func connectListener(cfg config.Service, edge *edgeGrant, instance string, logger *logging.Logger, start *natsStart) *bus.Client {
	return runStartStep(connectListenerStep(cfg, edge, logger, start), func() (*bus.Client, error) {
		return connectListenerBus(cfg, edge, instance, start)
	})
}

// connectListenerStep is connectListener's step: the stream at the deployment's copies, the
// main connect's credential (startCredentialRefused), a grant's refusal of the stream read along
// the connect's last try, and an edge listener's missing stream, which a hook waits out.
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
		answered:     start.admitted,
		ends:         func(err error) { endStartOnNATS(err, start) },
		hooks:        []startHook{edgeStreamMissing},
	}
}

// stepConn is the NATS connection a step's try last opened on, which the step's end closes; nil
// until a try has opened one.
type stepConn struct{ conn *nats.Conn }

// close closes the connection, if a try opened one.
func (c *stepConn) close() {
	if c.conn != nil {
		c.conn.Close()
	}
}

// storeTry is what a try of openStartStore leaves for its step: the connection it opened on, and
// that connection's last error before and after the open (bucketRefusal).
type storeTry struct {
	stepConn
	before, after error
}

// startCredentialRefused reports whether err, the error a try of the main connect ended with
// (connectListenerBus), is the server refusing the listener's credential at that try, which ends
// the start (connectListener): the connect's last try refused (bus.FinalTryRefused), or an edge
// listener's read of the stream at that try ending on a connection whose last error is the
// refusal, which the read's error wraps beside the read's own (edgeStreamPresent,
// edgeStreamReadFailed). Both read err along the connect's last try's chain (bus.FinalTryChain),
// so a refusal an earlier try met, which a start that waited it out names after its last try's
// error (bus.WithCredentialWait), is not one, and that last error picks the class; a credential
// wait that ended on a refusal of the dial or of the read is one.
func startCredentialRefused(err error) bool {
	if bus.FinalTryRefused(err) {
		return true
	}
	for err := range bus.FinalTryChain(err) {
		if read, ok := err.(edgeStreamReadFailed); ok {
			return bus.AuthorizationRefused(read.err)
		}
	}
	return false
}

// endStartOnNATS ends a start whose main connect failed with err: it exits with
// startFailureLine's line. A connect begun once the start's bound had passed waits nothing and
// tells the start of no refusal (natsStart.options), so a refusal of the credential err carries
// (bus.AuthorizationRefused) is recorded first (natsStart.refused), and the line names the
// credential all the same.
func endStartOnNATS(err error, start *natsStart) {
	if bus.AuthorizationRefused(err) {
		start.refused(err)
	}
	log.Fatal(startFailureLine(err, start, os.LookupEnv))
}

// openStartStore opens one of the listener's stores on client's connection with open, which opens
// buckets at replicas copies, until it succeeds, by the start rule. what names the store on its
// lines, and grant the NATS user's grant (grantName). nats-server drops a refused request and
// reports the refusal only as the connection's last error, so a refused open runs out of time, and
// a last error that changed across the open to a refusal of one of buckets' subjects is that
// refusal (bucketRefusal). A bucket's byte limit is the listener's code and no setting
// (bus.BucketAccountStateAnswer). Any other failure ends the process after one ERROR naming it: the
// server's refusal of the open as it was asked, a configuration the server finds invalid
// (nats.JSStreamInvalidConfig, which an ENVOY_SESSION_MAX_AGE below the session bucket's two-minute
// duplicate window draws, at bus.SetKeyValueMaxAge), and an error the open makes before it asks.
func openStartStore[T any](client *bus.Client, logger *logging.Logger, grant, what string, buckets []string, replicas int, open func(*nats.Conn) (T, error)) T {
	try := &storeTry{}
	return runStartStep(startStoreStep(logger, grant, what, buckets, replicas, try), func() (T, error) {
		try.conn = client.Conn
		try.before = try.conn.LastError()
		store, err := open(try.conn)
		try.after = try.conn.LastError()
		return store, err
	})
}

// startStoreStep is openStartStore's step for the store what names, whose buckets open at
// replicas copies: a refusal of one of buckets' subjects, read from the try's error or the
// connection's last error (try, bucketRefusal), is the grant's.
func startStoreStep(logger *logging.Logger, grant, what string, buckets []string, replicas int, try *storeTry) startStep {
	named := slog.String("buckets", strings.Join(buckets, ","))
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
		unreachable:  startLine{msg: what + " open failed; retrying", attrs: []slog.Attr{named}},
		accountState: bus.BucketAccountStateAnswer,
		accountLine:  storeBucketAccountStateLine,
		ends: func(err error) {
			logger.Error(what+" open failed", named, slog.String("error", err.Error()))
			try.close()
			os.Exit(1)
		},
	}
}

// openSpentProofBucket opens the spent-proof bucket on client's connection at replicas copies, and
// on a listener that takes broker tokens builds the credential's verifier over it (tokens,
// brokerTokens.open), and returns once it is open, by the start rule. Every listener opens it, nil
// tokens, a listener that takes no broker token, among them, so an edge listener, whose grant
// creates no bucket (natsgrant.Edge), finds the one a full listener of this build made, and waits
// for one while the grant refuses the open (bus.ErrPublishDenied, which bus.EnsureKeyValue returns
// as the server's refusal arrives). The start waits here, so /v1 stays unopened and every
// broker-token presentation is answered 503 by the closed /v1 gate before its credential is read,
// and no token is accepted without the check that refuses a proof another replica already spent.
// givesBack is whether the listener gives a proof back on a 503 to a trusted proxy
// (withProofsGivenBack): true when ENVOY_TRUSTED_PROXY_RANGES names any range. Any other failure,
// an origin ciphertoken.New refuses or a JetStream answer to the request itself among them, ends
// the process after one ERROR naming it.
func openSpentProofBucket(ctx context.Context, client *bus.Client, logger *logging.Logger, grant string, tokens *brokerTokens, replicas int, givesBack bool) {
	opened := &stepConn{}
	runStartStep(spentProofStep(logger, grant, replicas, opened), func() (struct{}, error) {
		opened.conn = client.Conn
		return struct{}{}, tokens.open(ctx, opened.conn, replicas, withSpentProofRequestWait(storeRequestWait()), withProofsGivenBack(givesBack))
	})
}

// spentProofStep is openSpentProofBucket's step: the bucket at replicas copies, whose open the
// grant refuses as bus.ErrPublishDenied.
func spentProofStep(logger *logging.Logger, grant string, replicas int, opened *stepConn) startStep {
	bucket := slog.String("bucket", bus.DPoPProofBucket)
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
		unreachable:  startLine{msg: "spent-proof bucket open failed; retrying", attrs: []slog.Attr{bucket}},
		accountState: bus.BucketAccountStateAnswer,
		accountLine:  spentProofBucketAccountStateLine,
		ends: func(err error) {
			logger.Error("spent-proof bucket open failed", bucket, slog.String("error", err.Error()))
			opened.close()
			os.Exit(1)
		},
	}
}

// openDeliveryLease opens the listener state bucket and makes machineID's delivery lease over it
// for this process, instance, and returns it with the way to open that bucket again on the
// lease's connection (leaseBucketOpener), by the start rule. When the NATS user's grant refuses
// the bucket (errListenerStateRefused) it returns no lease and that way to open the bucket: the
// listener then delivers without a lease, as the machine's one deliverer receiving only while no
// other subscriber holds the durable, says so in /healthz, and tries the bucket again that way,
// the first time refusedRetryFirst after its lease join starts (durableReceiver.startJoin), until a
// grant lets it open it (joinDeliveryLease).
//
// The bucket is opened on a NATS connection of the lease's own (dialLease), which nats.go
// reconnects in place, a link gone silent included. A bus client would replace its connection
// after a close, and a handle on the replaced one would never renew the lease again; this
// connection is the lease's to dial again instead, once nats.go has closed it for good or the
// bucket's stream is gone (the lease's reopen, lease.bucketLost). The start dials it again too: a
// connection nats.go closes for good while a try fails, as it closes one whose nkey the server
// refused twice in a row, answers no open again. bus.DialContext takes no credential wait of its
// own, so a refused credential is waited out here between its tries, under what is left of the
// start's wait (natsStart.waitLeft), and one that outlasts it ends the start naming the
// credential (natsStart.stepFailed). ctx is the start's (openListenerState, dialLease).
func openDeliveryLease(ctx context.Context, urls []string, replicas int, machineID, instance string, logger *logging.Logger, start *natsStart) (*lease, leaseBucketOpen) {
	opened := &stepConn{}
	var open leaseBucketOpen
	l := runStartStep(deliveryLeaseStep(replicas, logger, start, opened), func() (*lease, error) {
		if opened.conn != nil && opened.conn.IsClosed() {
			opened.conn = nil
		}
		if opened.conn == nil {
			dialled, err := dialLease(ctx, urls, instance)
			if err != nil {
				return nil, err
			}
			opened.conn = dialled
			start.admitted()
		}
		kv, err := openListenerState(ctx, opened.conn, replicas, listenerStateRequestWait)
		if err != nil {
			return nil, err
		}
		open = leaseBucketOpener(opened.conn, urls, replicas, instance)
		return newLease(kv, machineID, instance, productionLeaseConfig(), time.Now, logger, open), nil
	})
	if l == nil {
		open = leaseBucketOpener(opened.conn, urls, replicas, instance)
	}
	return l, open
}

// deliveryLeaseStep is openDeliveryLease's step: the listener state bucket at replicas copies,
// with two hooks asked before the rule's classes, a grant that refuses the bucket, after which the
// listener delivers without a lease and keeps the connection for its lease join, and a refused
// credential, waited out under what is left of the start's wait.
func deliveryLeaseStep(replicas int, logger *logging.Logger, start *natsStart, opened *stepConn) startStep {
	bucket := slog.String("bucket", bus.ListenerStateBucket)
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
			os.Exit(1)
		}
		wait := min(backoff.take(classCredentialWait), left)
		logger.Warn(listenerStateCredentialRefusedLine, bucket, slog.String("error", err.Error()), slog.String("retry_in", wait.String()))
		time.Sleep(wait)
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
		ends: func(err error) {
			logger.Error("listener state bucket open failed", bucket, slog.String("error", err.Error()))
			opened.close()
			os.Exit(1)
		},
		hooks: []startHook{withoutLease, credentialWait},
	}
}

// dialLease dials the delivery lease's own NATS connection for instance (openDeliveryLease), as
// the user and through the proxy the environment names, with the rules of every other NATS
// connection of the listener: silent-cut detection (bus.WithSilentCutDetection), without which a
// link whose packets stop reads connected for four to six minutes while every renewal of the lease
// times out (listenerStreamOptions), and the test build's switches (listenerBuildDialOptions). The
// dial runs under ctx (bus.DialContext): one still trying when ctx ends returns ctx's error, and a
// connection it makes after that is closed, so a reopen's dial, under the lease's run, ends with
// the lease's Release rather than run its ten tries out past it.
func dialLease(ctx context.Context, urls []string, instance string) (*nats.Conn, error) {
	options := append([]bus.DialOption{bus.WithSilentCutDetection()}, listenerBuildDialOptions()...)
	return bus.DialContext(ctx, "envoy-listener-lease "+instance, urls, os.LookupEnv, options...)
}

// leaseBucketOpen opens the listener state bucket on the delivery lease's own connection
// (leaseBucketOpener) under ctx, and returns the bucket's handle.
type leaseBucketOpen func(ctx context.Context) (bus.KeyValue, error)

// leaseBucketOpener is the leaseBucketOpen over conn, the delivery lease's own connection to urls
// for instance, which the start dialled (openDeliveryLease): each open dials the connection again
// first when nats.go has closed it for good (dialLease), as it closes one whose nkey the server
// refused twice in a row, and opens the bucket at replicas on the connection it holds then
// (openListenerState). A lease join's tries take it (joinDeliveryLease), and so do the reopens of
// the bucket of a lease the start or the join opened (newLease's reopen). One open runs at a time
// - the join's tries one after another, and a lease's reopens each after the last has returned
// (lease.reopenBucket), the join having returned before its lease starts - so conn needs no lock
// of its own.
func leaseBucketOpener(conn *nats.Conn, urls []string, replicas int, instance string) leaseBucketOpen {
	return func(ctx context.Context) (bus.KeyValue, error) {
		if conn.IsClosed() {
			redialled, err := dialLease(ctx, urls, instance)
			if err != nil {
				return bus.KeyValue{}, err
			}
			conn = redialled
		}
		return openListenerState(ctx, conn, replicas, listenerStateRequestWait)
	}
}

// joinDeliveryLease opens the listener state bucket through open, the way to open it on the lease
// connection of a listener whose start the NATS grant refused that bucket (openDeliveryLease),
// which dials that connection again first once nats.go has closed it for good (leaseBucketOpener),
// and returns machineID's delivery lease over it once it opens, a lease that reopens its bucket
// the same way (newLease's reopen): a grant applied after the pod started is picked up without a
// restart, as the start rule has it for every dependency that answers late
// (cmd/listener/README.md, "Start"). It tries first refusedRetryFirst after it starts, and each
// failed try is judged by the start rule's classes and backoffs (leaseJoinStep,
// startStep.logFailure): a refusal of the grant logs listenerStateRefusedLine with the wait before
// the next try, twice refusedRetryFirst after the first refusal, since the join waited
// refusedRetryFirst before its first try, doubling up to refusedRetryCap; an open the cluster's
// state answers waits as the start's open does; and any other failure waits startRetry. The pod
// delivers without a lease meanwhile.
//
// Every wait between two tries ends when ctx ends, and the open itself runs under ctx
// (openListenerState, dialLease), so the join returns nil as soon as ctx has ended, wherever it
// is. The shutdown ends ctx and waits for the try the join runs in, within stopHTTPGrace
// (durableReceiver.startJoin, durableReceiver.Stop): a join that slept its retry_in out, up to
// refusedRetryCap, would spend that budget, and a lease it made after waking would take the record
// and renew it until the process exits. A try the stop cut ends with nothing logged by the join
// and no lease: the join reads ctx as soon as the open returns, before it reads the open's result,
// so an open that ctx's end failed logs none of listenerStateRefusedLine, clusterStateLine and
// listenerStateOpenFailedLine, and an open that succeeded once ctx had ended makes no lease.
func joinDeliveryLease(ctx context.Context, open leaseBucketOpen, replicas int, machineID, instance string, logger *logging.Logger) *lease {
	step := leaseJoinStep(replicas, logger)
	backoff := newStartBackoff()
	backoff.waits[classGrantRefused] = newRefusedBackoff(2 * refusedRetryFirst)
	wait := refusedRetryFirst
	for clock.Real().Sleep(ctx, wait) == nil {
		kv, err := open(ctx)
		if ctx.Err() != nil {
			return nil
		}
		if err == nil {
			logger.Info("listener state bucket opened: joining the machine's delivery lease", slog.String("bucket", bus.ListenerStateBucket))
			return newLease(kv, machineID, instance, productionLeaseConfig(), time.Now, logger, open)
		}
		wait = step.logFailure(backoff, err)
	}
	return nil
}

// startLeaseJoin has receiver join its machine's delivery lease, for a pod whose grant refused the
// listener state bucket at its start: it delivers without a lease, and joins the lease once a
// grant lets it open the bucket through open, with no restart (joinDeliveryLease). What the start
// built without the lease follows the join here: the keeper keeps the bucket, the role claim's
// grace and the relays' wait for a former holder read the lease (podLease), the delivery ledger
// becomes the machine's shared one (joining), and the lease judges this pod's receiving by the
// receive loop's signal. The last-seen records are no part of the join: their bucket opens in a
// loop of its own, which the join waits on no try of (startLastSeenBucket). The lease's first
// rounds then take the record, or see another pod write it (lease.Contend), before anything this
// pod delivers is given up: a dead holder's record, which nobody renews, they take once it has
// stood unchanged for the ttl, and a live holder's they leave once its next renewal lands, within
// leaseRenewEvery and one standby poll. Its loop starts, and the receive loop hands the term it
// receives on to it, which takes that term as it stands or, when another pod holds the lease, ends
// it (durableReceiver.join). The join runs under a context of the receiver's own, which the
// shutdown ends and waits out before it stops receiving (durableReceiver.startJoin,
// durableReceiver.Stop), so a join that completes as the pod stops is handed over or released by
// that stop rather than left renewing until the exit; the joined lease's own loop runs under a
// context nothing cancels, as a lease opened at the start does.
func startLeaseJoin(receiver *durableReceiver, open leaseBucketOpen, client *bus.Client, podLease *atomic.Pointer[lease], joining *dedupe.Joining, replicas int, machineID, instance string, logger *logging.Logger) {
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

// leaseJoinStep is joinDeliveryLease's step: the listener state bucket at replicas copies, whose
// refusal by the grant (errListenerStateRefused) the join waits out with listenerStateRefusedLine,
// where the start went on without a lease. Every failure no other class of it names, the ones that
// would end a start among them, is tried again after startRetry with listenerStateOpenFailedLine:
// the join runs in a pod that serves, and nothing it meets ends the pod.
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

// openStartConnection runs open, a step that opens a NATS connection of its own once the stores
// are open (the session consumers' with its relay's reply subscription, an edge listener's relay
// sockets', the role lane's), until it succeeds, by the start rule. Each such connection takes the
// settings the start's own connect (connectListener) has already taken, its servers, its
// credential, its proxy and the remote-NATS rule, so no failure of its own is the listener's
// configuration: every failure is tried again, failedLine naming it, but a credential still
// refused at the connect's last try once the connect has waited it out under start's bound
// (natsStart.options), which ends the start with endedLine naming the credential
// (natsStart.stepFailed). refusedLine is its grant's refusal, and a server below the listener's
// nats-server release floor (natsversion.RefusedRelease) is waited out with
// natsReleaseRefusedLine.
func openStartConnection[T any](logger *logging.Logger, start *natsStart, failedLine, endedLine, refusedLine string, open func() (T, error)) T {
	return runStartStep(startConnectionStep(logger, start, failedLine, endedLine, refusedLine), open)
}

// startConnectionStep is openStartConnection's step: a connection with no copies to ask for, its
// last try's refused credential (bus.FinalTryRefused), a refused subscription
// (nats.ErrPermissionViolation), and a server below the release floor, which a hook waits out.
// Every other failure is tried again with failedLine.
func startConnectionStep(logger *logging.Logger, start *natsStart, failedLine, endedLine, refusedLine string) startStep {
	release := func(backoff *startBackoff, err error) hookAnswer {
		var refused *natsversion.RefusedRelease
		if !errors.As(err, &refused) {
			return hookPass
		}
		backoff.sleep(logger, classReleaseRefused, slog.LevelError, natsReleaseRefusedLine, err,
			slog.String("release", refused.Release), slog.String("floor", natsversion.FixedReleases))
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
			// A connect begun once the start's bound had passed waits nothing, and names no
			// refusal to the start on its own: the line names the credential all the same.
			start.refused(err)
			start.stepFailed(logger, endedLine, err, os.LookupEnv)
			os.Exit(1)
		},
		hooks: []startHook{release},
	}
}

// grantViolation captures the kind and the subject of the server's refusal of a publish or of a
// subscription.
var grantViolation = regexp.MustCompile(`(Publish|Subscription) to "([^"]*)"`)

// refusedSubject is the subject err, a request or a subscription the NATS grant refused
// (bus.ErrPublishDenied, nats.ErrPermissionViolation), was refused on, read from the server's
// violation it carries (grantViolation), and empty when it carries none.
func refusedSubject(err error) string {
	if match := grantViolation.FindStringSubmatch(err.Error()); match != nil {
		return match[2]
	}
	return ""
}

// bucketRefusal returns the bucket of buckets whose subjects the server refused a failed open, and
// the refusal: err when it is itself such a refusal, else after, the connection's last error once
// the open failed, when it differs from before, the last error before it. nats.go keeps one last
// error per connection, so a refusal another goroutine causes in between hides this one, and the
// open reads as a connection error that is retried and refused again.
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

// refusesBucket reports whether err is the server's refusal of a publish to a subject of KV bucket
// bucket (bucketSubject).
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

// bucketSubject reports whether subject is one of KV bucket bucket's: a JetStream API call on its
// stream KV_<bucket>, or a write to one of its keys, $KV.<bucket>.<key>.
func bucketSubject(subject, bucket string) bool {
	stream := ".KV_" + bucket
	return strings.HasSuffix(subject, stream) || strings.Contains(subject, stream+".") ||
		strings.HasPrefix(subject, "$KV."+bucket+".")
}
