package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/config"
	"github.com/sjawhar/envoy/internal/logging"
	reconcile "github.com/sjawhar/envoy/internal/topology"
)

func TestTheStartRuleClassifiesEachFailureInOneOrder(t *testing.T) {
	t.Parallel()
	buckets := []string{bus.InterestBucket, bus.RoleClaimBucket}
	refusal := fmt.Errorf("%w: Permissions Violation for Publish to %q", natsgo.ErrPermissionViolation, "$JS.API.STREAM.UPDATE.KV_"+bus.InterestBucket)
	start := newNATSStart(time.Minute)
	store := startStoreStep(nil, listenerGrant, "interest registry", buckets, 1, &storeTry{})
	storeRefused := fmt.Errorf("bus: %w to %q: %w", bus.ErrPublishDenied, "$JS.API.STREAM.INFO.KV_"+bus.InterestBucket, refusal)
	connection := startConnectionStep(nil, start, "role lane connection failed; retrying", "core role subscription failed", roleLaneRefusedLine)
	connect := connectListenerStep(config.Service{NATSReplicas: 3}, nil, nil, start)
	spentProof := spentProofStep(nil, listenerGrant, 3, &stepConn{})
	deliveryLease := deliveryLeaseStep(3, nil, start, &stepConn{})
	ciLane := ciEventsStreamStep(nil, 3)
	serverTime := serverTimeStep(nil, listenerGrant)
	ciCopies := ciCopyEpochStep(nil)
	noPeers := &natsgo.APIError{Code: http.StatusInternalServerError, ErrorCode: 10005, Description: "no suitable peers for placement"}
	maxStreams := &natsgo.APIError{Code: http.StatusBadRequest, ErrorCode: 10027, Description: "maximum number of streams reached"}
	serverFailed := &natsgo.APIError{Code: http.StatusInternalServerError, ErrorCode: 10051, Description: "stream read failed"}
	readRefused := func(stream string) error {
		return fmt.Errorf("bus: %w to %q: %w", bus.ErrPublishDenied, "$JS.API.STREAM.INFO."+stream, natsgo.ErrPermissionViolation)
	}
	uncertain := func(subject string) error {
		return fmt.Errorf("bus: %w to %q: %w: nats: permissions violation: Permissions Violation for Publish to %q", bus.ErrPublishUncertain, subject, bus.ErrPublishUnconfirmed, subject)
	}
	ciAnswer := func(status int, code uint16, description string) error {
		return fmt.Errorf("read stream %s: %w", ciLaneStreamName, &reconcile.APIError{Code: status, ErrCode: code, Description: description})
	}
	for _, row := range []struct {
		name string
		step startStep
		err  error
		want startClass
	}{
		{name: "a store open answered from the cluster's state", step: store, err: noPeers, want: classClusterState},
		{name: "a store open the grant refused", step: store, err: storeRefused, want: classGrantRefused},
		{name: "a store open whose raw refusal any send on the connection could have drawn", step: store, err: fmt.Errorf("%w: %w", natsgo.ErrTimeout, refusal), want: classUnreachable},
		{name: "a store open whose refusal another send could have drawn", step: store, err: uncertain("$JS.API.STREAM.INFO.KV_" + bus.InterestBucket), want: classUnreachable},
		{name: "a store open the account's limit refused", step: store, err: maxStreams, want: classAccountState},
		{name: "a store open nothing answered", step: store, err: natsgo.ErrTimeout, want: classUnreachable},
		{name: "a store open the server refused as asked", step: store, err: &natsgo.APIError{Code: http.StatusBadRequest, ErrorCode: 10058, Description: "stream name already in use"}, want: classOther},
		{name: "a later connection refused at its last try beside a NATS that did not answer", step: connection, err: fmt.Errorf("%w: %w", natsgo.ErrAuthorization, natsgo.ErrNoServers), want: classCredentialRefused},
		{name: "a later connection whose last try failed after an earlier refusal", step: connection, err: fmt.Errorf("%w (last refusal of the credential: %w)", natsgo.ErrNoServers, natsgo.ErrAuthorization), want: classUnreachable},
		{name: "a later connection a connection limit refused", step: connection, err: natsgo.ErrMaxAccountConnectionsExceeded, want: classOther},
		{name: "a later connection the grant refused", step: connection, err: refusal, want: classGrantRefused},
		{name: "a later connection answered from the cluster's state", step: connection, err: noPeers, want: classOther},
		{name: "the main connect a connection limit refused", step: connect, err: natsgo.ErrMaxAccountConnectionsExceeded, want: classConnectionLimit},
		{name: "the main connect's stream refused by the grant", step: connect, err: fmt.Errorf("ensure stream: %w", bus.ErrPublishDenied), want: classGrantRefused},
		{name: "the main connect's stream answered from the cluster's state", step: connect, err: noPeers, want: classClusterState},
		{name: "the main connect refused at its last try", step: connect, err: natsgo.ErrAuthorization, want: classCredentialRefused},
		{name: "the main connect's stream refusal another send could have drawn", step: connect, err: fmt.Errorf("ensure stream: %w", uncertain("$JS.API.STREAM.CREATE."+bus.Stream)), want: classUnreachable},
		{name: "the main connect's stream read that ran out of time on a refusal another send could have drawn", step: connect, err: fmt.Errorf("ensure stream: %w: %w", uncertain("$JS.API.STREAM.INFO."+bus.Stream), natsgo.ErrTimeout), want: classUnreachable},
		{name: "the spent-proof bucket answered from the cluster's state", step: spentProof, err: noPeers, want: classClusterState},
		{name: "the spent-proof bucket refused by the grant", step: spentProof, err: fmt.Errorf("ensure bucket: %w", bus.ErrPublishDenied), want: classGrantRefused},
		{name: "the spent-proof bucket the account's limit refused", step: spentProof, err: maxStreams, want: classAccountState},
		{name: "the spent-proof bucket nothing answered", step: spentProof, err: natsgo.ErrTimeout, want: classUnreachable},
		{name: "the spent-proof bucket's refusal another send could have drawn", step: spentProof, err: fmt.Errorf("ensure bucket: %w", uncertain("$JS.API.STREAM.CREATE.KV_"+bus.DPoPProofBucket)), want: classUnreachable},
		{name: "the spent-proof bucket's read that ran out of time on a refusal another send could have drawn", step: spentProof, err: fmt.Errorf("ensure bucket: %w: %w", uncertain("$JS.API.STREAM.INFO.KV_"+bus.DPoPProofBucket), natsgo.ErrTimeout), want: classUnreachable},
		{name: "the listener state bucket answered from the cluster's state", step: deliveryLease, err: noPeers, want: classClusterState},
		{name: "the listener state bucket's connection a connection limit refused", step: deliveryLease, err: natsgo.ErrMaxAccountConnectionsExceeded, want: classConnectionLimit},
		{name: "the listener state bucket the account's limit refused", step: deliveryLease, err: maxStreams, want: classAccountState},
		{name: "the listener state bucket nothing answered", step: deliveryLease, err: natsgo.ErrTimeout, want: classUnreachable},
		{name: "the listener state bucket's refusal another send could have drawn", step: deliveryLease, err: uncertain("$JS.API.STREAM.INFO.KV_" + bus.ListenerStateBucket), want: classUnreachable},
		{name: "the CI events stream's read refused by the grant", step: ciLane, err: fmt.Errorf("read stream %s: bus: %w to %q", ciLaneStreamName, bus.ErrPublishDenied, "$JS.API.STREAM.INFO."+ciLaneStreamName), want: classGrantRefused},
		{name: "the CI events stream answered with no leader", step: ciLane, err: ciAnswer(http.StatusServiceUnavailable, reconcile.ErrCodeTemporarilyUnavailable, "JetStream system temporarily unavailable"), want: classClusterState},
		{name: "the CI events stream answered with no suitable peers", step: ciLane, err: ciAnswer(http.StatusBadRequest, reconcile.ErrCodeNoSuitablePeers, "no suitable peers for placement"), want: classClusterState},
		{name: "the CI events stream answered with insufficient resources", step: ciLane, err: ciAnswer(http.StatusServiceUnavailable, 10023, "insufficient resources"), want: classClusterState},
		{name: "the CI events stream's read nothing answered", step: ciLane, err: fmt.Errorf("read stream %s: %w", ciLaneStreamName, context.DeadlineExceeded), want: classUnreachable},
		{name: "the CI events stream's read the hub refused as asked", step: ciLane, err: ciAnswer(http.StatusBadRequest, 10039, "jetstream not enabled for account"), want: classOther},
		{name: "the read of the server's time nothing answered", step: serverTime, err: natsgo.ErrTimeout, want: classUnreachable},
		{name: "the read of the server's time answered from the cluster's state", step: serverTime, err: noPeers, want: classClusterState},
		{name: "the read of the server's time refused by the grant", step: serverTime, err: readRefused(bus.Stream), want: classGrantRefused},
		{name: "the read of the server's time the server failed", step: serverTime, err: serverFailed, want: classAccountState},
		{name: "the read of the server's time that found no stream", step: serverTime, err: natsgo.ErrStreamNotFound, want: classOther},
		{name: "the read of the server's time whose refusal another send could have drawn", step: serverTime, err: uncertain("$JS.API.STREAM.INFO." + bus.Stream), want: classUnreachable},
		{name: "the read of the server's time that ran out of time on a refusal another send could have drawn", step: serverTime, err: fmt.Errorf("%w: %w", uncertain("$JS.API.STREAM.INFO."+bus.Stream), natsgo.ErrTimeout), want: classUnreachable},
		{name: "the CI copies stream's identity nothing answered", step: ciCopies, err: fmt.Errorf("read ENVOY_CI_COPIES stream identity: %w", context.DeadlineExceeded), want: classUnreachable},
		{name: "the CI copies stream's identity answered from the cluster's state", step: ciCopies, err: noPeers, want: classClusterState},
		{name: "the CI copies stream's identity refused by the grant", step: ciCopies, err: readRefused("ENVOY_CI_COPIES"), want: classGrantRefused},
		{name: "the CI copies stream's identity the server failed", step: ciCopies, err: serverFailed, want: classAccountState},
		{name: "the CI copies stream's identity with no creation time", step: ciCopies, err: errors.New("ENVOY_CI_COPIES stream info has no valid creation time"), want: classOther},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := row.step.classify(row.err).class; got != row.want {
				t.Fatalf("classify(%v) = %d, want %d", row.err, got, row.want)
			}
		})
	}
}

// Each class of a step's failures doubles a wait of its own from refusedRetryFirst up to
// refusedRetryCap, so a refusal of one kind that follows another's waits from the first wait
// again: the main connect's grant refusal and its connection limit, which once shared one wait,
// and a later connection's grant refusal, release floor and other failures, which did too.
func TestEachStartClassBacksOffOnItsOwnWait(t *testing.T) {
	t.Parallel()
	backoff := newStartBackoff(clock.Real())
	for i, step := range []struct {
		class startClass
		want  time.Duration
	}{
		{classGrantRefused, time.Second},
		{classGrantRefused, 2 * time.Second},
		{classConnectionLimit, time.Second},
		{classGrantRefused, 4 * time.Second},
		{classOther, time.Second},
		{classReleaseRefused, time.Second},
	} {
		if got := backoff.take(step.class); got != step.want {
			t.Fatalf("wait %d, class %d = %s, want %s", i+1, step.class, got, step.want)
		}
	}
	capped := newRefusedBackoff(16 * time.Second)
	for _, want := range []time.Duration{16 * time.Second, refusedRetryCap, refusedRetryCap} {
		if got := capped.take(); got != want {
			t.Fatalf("a backoff from 16 s waits %s, want %s", got, want)
		}
	}
}

// JetStream's "temporarily unavailable" (JSClusterNotAvailErr, 10008), what a routine JetStream
// leader change answers until its election ends, is logged at WARN for its first 30 s
// (clusterUnavailableWarnFor) and at ERROR at each try after, on the backoff of every answer of
// the cluster's state. The main connect here meets eight such answers on a fake clock that moves
// to each wait the start arms, so the row waits no wall time: five WARN lines with waits of 1 s,
// 2 s, 4 s, 8 s and 16 s, each under 30 s after the first answer, then three ERROR lines with a
// wait of 30 s, each 30 s or more after it, and the start returns what its ninth try opened.
// TestAListenerWhoseJetStreamIsTemporarilyUnavailableWarnsAndStaysUnready shows a real member
// answering 10008 to a listener process.
func TestAStartAnsweredTemporarilyUnavailableWarnsForThirtySecondsThenErrsAtEachTry(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC))
	fake.MoveAtEachArm(t)
	logs := &cmdtest.LockedBuffer{}
	step := connectListenerStep(config.Service{NATSReplicas: 3}, nil, logging.NewWithWriter("test", logs), newNATSStart(time.Minute))
	unavailable := &natsgo.APIError{Code: http.StatusServiceUnavailable, ErrorCode: natsgo.JSErrCodeJetStreamNotAvailable, Description: "JetStream system temporarily unavailable"}
	var tried []time.Time
	opened := runStartStepOn(fake, step, func() (string, error) {
		tried = append(tried, fake.Now())
		if len(tried) <= 8 {
			return "", unavailable
		}
		return "opened", nil
	})
	if opened != "opened" || len(tried) != 9 {
		t.Fatalf("the start returned %q after %d tries, want what its ninth try opened", opened, len(tried))
	}
	answers := linesIn(logs.String(), clusterStateLine, map[string]any{"stream": bus.Stream, "code": float64(natsgo.JSErrCodeJetStreamNotAvailable)})
	if len(answers) != 8 {
		t.Fatalf("the start logged %d %q lines for eight answers of 10008, want one each:\n%s", len(answers), clusterStateLine, logs.String())
	}
	for index, record := range answers {
		since := tried[index].Sub(tried[0])
		level, wait := "WARN", []string{"1s", "2s", "4s", "8s", "16s", "30s", "30s", "30s"}[index]
		if index >= 5 {
			level = "ERROR"
		}
		if record["level"] != level || record["retry_in"] != wait || (level == "WARN") != (since < clusterUnavailableWarnFor) {
			t.Fatalf("answer %d, %s after the first = %v, want %s with retry_in %s", index+1, since, record, level, wait)
		}
	}
}
