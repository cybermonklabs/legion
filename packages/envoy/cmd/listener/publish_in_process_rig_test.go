package main

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// sendHoldKey is the request context key of a sendHold.
type sendHoldKey struct{}

// sendHold is what a test does at each send of one request's stored publish: the request's context
// carries it, and the rig listener's acknowledgement clock (heldSendClock) calls ended once
// that send has returned its answer, with the send's number from 1.
type sendHold struct {
	clock *clocktest.Fake
	sends atomic.Int32
	ended func(n int32)
}

// heldSendClock uses each timed request's fake for its acknowledgement bounds. It also
// marks when each send has returned, before the caller can retry.
type heldSendClock struct{}

func (heldSendClock) WithTimeout(parent context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	hold, _ := parent.Value(sendHoldKey{}).(*sendHold)
	if hold == nil {
		return clock.Real().WithTimeout(parent, timeout)
	}
	ctx, cancel := hold.clock.WithTimeout(parent, timeout)
	n := hold.sends.Add(1)
	return ctx, func() {
		cancel()
		if hold.ended != nil {
			hold.ended(n)
		}
	}
}

// inProcessRig is the listener's send and publish routes over a three-copy stream of a real
// cluster, with the listener connected to the stream's leader alone. A test that holds every
// member's store of a publish (testnats.Cluster.HoldStores) has the leader take that publish and
// store none until the release: a second publish under the same message id meanwhile is refused as
// still in process (nats-server's 10158, bus.ErrDuplicateInProcess), as a hub failover leaves a
// sender's resend. The sessions, the role claims and the role send's delivery configuration are on
// the package's shared server, so a held store holds the stream's publishes and nothing the routes
// read; the role send forwards through startRoleForward over the cluster's listener. Every
// message the rig sends is counted under its sender (senderLimit), and the routes' record lines
// are kept in logs.
type inProcessRig struct {
	cluster *testnats.Cluster
	js      natsgo.JetStreamContext
	leader  int
	// watch is a connection to the leader alone, on which a test hears every publish the leader
	// is handed.
	watch   *natsgo.Conn
	harness listenerDeliveryHarness
	d       *listenerDeps
	logs    *cmdtest.LockedBuffer
	logger  *logging.Logger
}

// newInProcessRig is a rig over cluster, a cluster of three members: the stream, made with three
// copies, a listener connected to the stream's leader alone, and a watch on that leader. options
// apply after the rig's own on both of its bus clients, the stream's owner and the leader's
// listener.
func newInProcessRig(t *testing.T, cluster *testnats.Cluster, options ...bus.ConnectOption) *inProcessRig {
	t.Helper()
	owner, err := bus.ConnectOwningStream(cluster.URLs(), append([]bus.ConnectOption{bus.WithReplicas(3)}, options...)...)
	if err != nil {
		t.Fatalf("connect the listener that creates the three-copy stream: %v", err)
	}
	t.Cleanup(owner.Close)
	js := cluster.JetStream(t)
	leaderName := testnats.AwaitStreamCopies(t, js, bus.Stream, 3).Cluster.Leader
	leader := cluster.Member(leaderName)
	if leader < 0 {
		t.Fatalf("the stream's leader %q is no member of the cluster", leaderName)
	}
	client, err := bus.ConnectOwningStream([]string{cluster.Servers[leader].URL()}, append([]bus.ConnectOption{bus.WithReplicas(3),
		bus.WithPublishAcknowledgementClock(heldSendClock{})}, options...)...)
	if err != nil {
		t.Fatalf("connect the listener to the stream's leader %s: %v", leaderName, err)
	}
	t.Cleanup(client.Close)
	harness := newListenerDeliveryHarness(t)
	delivery := harness.config
	delivery.forwardRole = startRoleForward(client, clock.Real())
	logs := &cmdtest.LockedBuffer{}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("route log:\n%s", logs.String())
		}
	})
	watch := testnats.Connect(t, cluster.Servers[leader].URL())
	t.Cleanup(watch.Close)
	return &inProcessRig{
		cluster: cluster,
		js:      js,
		leader:  leader,
		watch:   watch,
		harness: harness,
		d: holdRouteBounds(&listenerDeps{
			client:      client,
			registry:    harness.registry,
			sessions:    harness.sessions,
			delivery:    &delivery,
			confirmed:   newConfirmedRecord(t),
			senderLimit: newSenderLimit(60, 8, func() time.Time { return senderLimitStart }),
		}),
		logs:   logs,
		logger: logging.NewWithWriter("test", logs),
	}
}

// hear subscribes to subject on the leader, so the test hears each publish the leader is handed.
func (rig *inProcessRig) hear(t *testing.T, subject string) *natsgo.Subscription {
	t.Helper()
	heard, err := rig.watch.SubscribeSync(subject)
	if err != nil {
		t.Fatalf("subscribe to %s on the leader: %v", subject, err)
	}
	t.Cleanup(func() { _ = heard.Unsubscribe() })
	ctx, cancel := clock.WithShownDeadline(testwait.Context(t))
	defer cancel()
	if err := rig.watch.FlushWithContext(ctx); err != nil {
		t.Fatalf("flush the subscription: %v", err)
	}
	return heard
}

// awaitHanded waits until the leader has been handed n publishes on heard's subject, and returns
// them in the order the leader was handed them.
func awaitHanded(t *testing.T, heard *natsgo.Subscription, n int) []*natsgo.Msg {
	t.Helper()
	handed := make([]*natsgo.Msg, 0, n)
	for i := range n {
		msg := nextInProcessMessage(t, heard, fmt.Sprintf("the leader's publish %d of %d on %s", i+1, n, heard.Subject))
		handed = append(handed, msg)
	}
	return handed
}

func nextInProcessMessage(t *testing.T, sub *natsgo.Subscription, what string) *natsgo.Msg {
	t.Helper()
	msg, err := sub.NextMsgWithContext(testwait.Context(t))
	if err != nil {
		t.Fatalf("receive %s: %v", what, err)
	}
	return msg
}

// copies is how many copies the stream holds on subject, failing the test on a read that did not
// answer.
func (rig *inProcessRig) copies(t *testing.T, ctx context.Context, subject string) uint64 {
	t.Helper()
	info, err := rig.js.StreamInfo(bus.Stream, &natsgo.StreamInfoRequest{SubjectsFilter: subject}, natsgo.Context(ctx))
	if err != nil {
		t.Fatalf("read the stream's copies on %s: %v", subject, err)
	}
	return info.State.Subjects[subject]
}

// A takeover's copy of a frame onto the role's kept lane publishes again while its message id is
// still in process under another publish (bus.ErrDuplicateInProcess), under the id it refused,
// until an answer names the copy, as the keep's own does (publishPastInProcess): a copy refused
// twice and then stored is a copy made, under takenFrameMsgID each time.
func TestATakeoverCopyPublishesAgainWhileItsMessageIDIsStillInProcess(t *testing.T) {
	t.Parallel()
	harness := newListenerDeliveryHarness(t)
	role := "taken-in-process-" + id.New()[:8]
	inProcess := fmt.Errorf("%w: %w", bus.ErrDuplicateInProcess,
		&natsgo.APIError{Code: 409, ErrorCode: 10158, Description: "duplicate message id is in process"})
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+role, contracts.RoleForwardDedupePrefix+"taken-in-process-"+id.New())
	const seq = 7
	cfg := harness.config
	var ids []string
	cfg.keepPublish = func(ctx context.Context, subject string, envelope contracts.Envelope, msgID string, _ bus.Keep) (bus.StoredAck, error) {
		ids = append(ids, msgID)
		if len(ids) <= 2 {
			return bus.StoredAck{}, inProcess
		}
		return harness.client.PublishStoredAck(ctx, subject, envelope, msgID)
	}
	if _, err := keepTakenRoleFrame(testwait.Context(t), cfg, role, item, seq, bus.Keep{}); err != nil {
		t.Fatalf("a takeover copy whose first two publishes were refused as in process: %v; want it copied by the third", err)
	}
	msgID := takenFrameMsgID(strings.TrimPrefix(item.DedupeKey, contracts.RoleForwardDedupePrefix), role, seq)
	if !slices.Equal(ids, []string{msgID, msgID, msgID}) {
		t.Fatalf("the copy was published under %v, want %s three times: the in-process refusal is retried under the id it refused", ids, msgID)
	}
	stored, err := harness.client.LastStoredMessage(testwait.Context(t), bus.KeptRoleSubject(role))
	if err != nil {
		t.Fatalf("read the kept copy of role %s: %v", role, err)
	}
	var kept contracts.Envelope
	if err := json.Unmarshal(stored.Data, &kept); err != nil || kept.EventID != item.EventID {
		t.Fatalf("the lane holds %s (%v), want event %s", stored.Data, err, item.EventID)
	}
}

// A delivery exception is published under no Nats-Msg-Id (publishDeliveryException). A stream
// dedupes a publish, and refuses one as still in process (bus.ErrDuplicateInProcess), only by its
// Nats-Msg-Id, so a publish that carries none is never refused as in process. Two listeners that
// raise an exception for one message each store a copy, and neither logs a line. A failure of the
// same publish, an exception past the server's max payload, is still logged once at ERROR as
// exceptionPublishFailedLine, which the deployed publish-failure filter counts:
// `{ $.level = "ERROR" && $.msg = "listener exception publish failed" }`
// (packages/envoy/infra/aws/rendering/metricfilters.go).
//
// The first row proves the absence of a message id by the two copies: the two listeners publish
// their exceptions for one original event at once, on the rig's three-copy stream, one through a
// client of the row's own, whose publish bound and acknowledgement wait heldClient holds, and one
// through applyDeliveryOutcome on that client, and the stream stores both. A window in which a
// publish is in process is the companion row's,
// TestForcedOrderAResendWhoseEarlierAttemptIsStillInProcessIsAnsweredOnceThatAttemptIsStored. The
// row waits until both publishes have returned, which is the fact that the server answered each;
// then it reads the stream's copies once, since an answered publish is stored when it is answered,
// so a lost copy fails the count. The headers it checks are those of the two publishes the leader's
// server was handed (heard). A leader change between the stream receiving a publish and putting
// it in its log drops that publish, which nothing answers, so the row notes the length of each
// member's log when it starts, and on a failure logs what each member logged after that mark,
// where nats-server's "JetStream cluster new stream leader" line names that cause. The rig's two
// bus clients wait for each request the test needs answered, their stream ensure at each connect
// among them, until the test's give-up (answeredClient), so no loaded machine ends the rig's setup.
func TestADeliveryExceptionIsNeverRefusedAsInProcessAndItsFailureIsLoggedOnce(t *testing.T) {
	t.Parallel()
	rig := newInProcessRig(t, testnats.StartCluster(t, 3), answeredClient(t)...)
	const topic, recipient, reason = "notifications.team.exception-in-process", "ses_exception_in_process", "delivery_failed"
	lane := bus.ExceptionTopicPrefix + topic
	for _, row := range []struct {
		name     string
		tooLarge bool
	}{
		{"raised by two listeners at once", false},
		{"past the server's max payload", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			logs := &cmdtest.LockedBuffer{}
			cfg := *rig.d.delivery
			cfg.client = rig.d.client
			cfg.logger = logging.NewWithWriter("test", logs)
			item := listenerTestEnvelope(topic, "exception-in-process-"+id.New())
			outcome := deliveryOutcome{sessionID: recipient, exceptionReason: reason, fanoutRefusal: true}
			if row.tooLarge {
				item.Payload = strings.Repeat("p", int(rig.d.client.Conn.MaxPayload()))
				applyDeliveryOutcome(cfg, item, outcome)
				var counted, refusals []string
				for line := range strings.SplitSeq(strings.TrimSpace(logs.String()), "\n") {
					var record map[string]any
					if json.Unmarshal([]byte(line), &record) != nil || record["topic"] != topic {
						continue
					}
					if record["level"] == "ERROR" && record["msg"] == exceptionPublishFailedLine {
						counted = append(counted, line)
					}
					if text, _ := record["error"].(string); strings.Contains(text, bus.ErrTooLarge.Error()) {
						refusals = append(refusals, line)
					}
				}
				if len(refusals) != 1 || len(counted) != 1 || counted[0] != refusals[0] {
					t.Fatalf("an exception the server refused as too large logged %d lines naming %q and %d lines the publish-failure filter counts, want one line that is both:\n%s",
						len(refusals), bus.ErrTooLarge, len(counted), logs.String())
				}
				return
			}
			marks := make([]int, len(rig.cluster.Servers))
			for i, server := range rig.cluster.Servers {
				marks[i] = len(server.Log())
			}
			t.Cleanup(func() {
				if !t.Failed() {
					return
				}
				for i, server := range rig.cluster.Servers {
					t.Logf("member %s logged after the row began:\n%s", server.Name(), server.Log()[marks[i]:])
				}
			})
			client, err := bus.ConnectOwningStream([]string{rig.cluster.Servers[rig.leader].URL()},
				heldClient(t, bus.WithReplicas(3))...)
			if err != nil {
				t.Fatalf("connect the row's listener to the stream's leader: %v", err)
			}
			t.Cleanup(client.Close)
			cfg.client = client
			ctx, cancel := clock.WithShownDeadline(testwait.Context(t))
			defer cancel()
			heard, before := rig.hear(t, lane), rig.copies(t, ctx, lane)
			other := make(chan error, 1)
			go func() { other <- publishDeliveryException(client, item, reason, recipient) }()
			applied := make(chan struct{})
			go func() {
				defer close(applied)
				applyDeliveryOutcome(cfg, item, outcome)
			}()
			if err := testwait.Receive(t, "the other listener's publish of the exception", other); err != nil {
				t.Fatalf("the other listener's publish of the exception: %v; want it stored", err)
			}
			testwait.Receive(t, "the delivery outcome to finish applying", applied)
			for _, msg := range awaitHanded(t, heard, 2) {
				if msgID := msg.Header.Get(natsgo.MsgIdHdr); msgID != "" {
					t.Errorf("an exception was published under Nats-Msg-Id %q, want none", msgID)
				}
			}
			if got := rig.copies(t, ctx, lane) - before; got != 2 {
				t.Fatalf("the stream stored %d copies on %s, want 2: each exception is an event of its own", got, lane)
			}
			if text := strings.TrimSpace(logs.String()); text != "" {
				t.Fatalf("the exception the stream stored logged lines, want none:\n%s", text)
			}
		})
	}
}
