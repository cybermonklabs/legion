package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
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
// cluster, with the listener connected to the stream's leader alone, so a test that holds every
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

// newInProcessRig is a three-member cluster whose stream has three copies, a listener connected to
// the stream's leader alone, and a watch on that leader. options apply after the rig's own on both
// of its bus clients, the stream's owner and the leader's listener.
func newInProcessRig(t *testing.T, options ...bus.ConnectOption) *inProcessRig {
	t.Helper()
	cluster := testnats.StartClusterOnMemoryFilesystem(t, 3)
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

// inProcessPath is one listener path that publishes under a message id its request's
// idempotency_key names: the route it is sent through, the subject its one copy is stored on, the
// request's body for the key, and whether it is a role send, whose forward carries the id.
type inProcessPath struct {
	name    string
	route   string
	subject string
	body    func(sender, key string) map[string]any
	role    bool
}

// line is the name of the route's record line.
func (p inProcessPath) line() string {
	if p.route == "/v1/messages/send" {
		return "listener send"
	}
	return "listener publish"
}

// inProcessPaths are the publish route to a team topic and to a topic the stream captures for a
// source, and the send route to target, a session the rig registers live. The captured topic is
// Slack's: the route refuses Dispatch's lane and GitHub's lane (publisherLanes).
func inProcessPaths(target string) []inProcessPath {
	const team, captured = "notifications.team.in-process", "notifications.slack.legion-test.in_process.message"
	return []inProcessPath{
		{name: "publish to a team topic", route: "/v1/messages/publish", subject: team, body: func(sender, key string) map[string]any {
			return map[string]any{"topic": team, "source": "agent", "source_session": sender, "message": "team, resent while in process", "idempotency_key": key}
		}},
		{name: "publish to a captured topic", route: "/v1/messages/publish", subject: captured, body: func(sender, key string) map[string]any {
			return map[string]any{"topic": captured, "source": "agent", "source_session": sender, "message": "captured, resent while in process", "idempotency_key": key}
		}},
		{name: "send to a session", route: "/v1/messages/send", subject: contracts.LegacyAgentSubject(target), body: func(sender, key string) map[string]any {
			return map[string]any{"target_session": target, "source": "agent", "source_session": sender, "message": "send, resent while in process", "idempotency_key": key}
		}},
	}
}

// roleInProcessPath is the publish route's send to role, whose live holder is holder: its forward
// is stored on the holder's agent subject.
func roleInProcessPath(role, holder string) inProcessPath {
	return inProcessPath{name: "send to a role's live holder", route: "/v1/messages/publish", subject: contracts.LegacyAgentSubject(holder), role: true,
		body: func(sender, key string) map[string]any {
			return map[string]any{"topic": contracts.RoleTopicPrefix + role, "source": "agent", "source_session": sender, "message": "role, resent while in process", "idempotency_key": key}
		}}
}

// requireLeader fails unless the stream's leader is still the member the rig's listener is
// connected to.
func (rig *inProcessRig) requireLeader(t *testing.T) {
	t.Helper()
	if now := testnats.AwaitStreamCopies(t, rig.js, bus.Stream, 3).Cluster.Leader; now != rig.cluster.Name(rig.leader) {
		t.Fatalf("the stream's leader moved from %s to %s, and the rig's listener is connected to %s alone", rig.cluster.Name(rig.leader), now, rig.cluster.Name(rig.leader))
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

// serve sends body to route, the publish route or the send route, under ctx, and returns its
// answer.
func (rig *inProcessRig) serve(ctx context.Context, route, body string) *httptest.ResponseRecorder {
	handler := publishHandler(rig.d, rig.logger)
	if route == "/v1/messages/send" {
		handler = sendHandler(rig.d, rig.logger)
	}
	recorder := httptest.NewRecorder()
	request := httptest.NewRequestWithContext(ctx, http.MethodPost, route, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	handler.ServeHTTP(recorder, request)
	return recorder
}

// attempt serves body to route under ctx on a goroutine of its own, and returns where its answer
// arrives.
func (rig *inProcessRig) attempt(ctx context.Context, route, body string) <-chan *httptest.ResponseRecorder {
	answer := make(chan *httptest.ResponseRecorder, 1)
	go func() { answer <- rig.serve(ctx, route, body) }()
	return answer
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

// requireOneCopy waits until the stream holds one copy on subject more than before, the count
// the row read before it sent anything, and fails on any other count.
func (rig *inProcessRig) requireOneCopy(t *testing.T, ctx context.Context, subject string, before uint64) {
	t.Helper()
	testwait.Until(t, "the stream to store the message on "+subject, func() (uint64, bool) {
		got := rig.copies(t, ctx, subject)
		return got, got > before
	})
	if got := rig.copies(t, ctx, subject) - before; got != 1 {
		t.Fatalf("the stream stored %d copies on %s, want 1: both attempts carry one message id", got, subject)
	}
}

// outcomes is each record line route wrote for a request from sender, as "<outcome> charged" or
// "<outcome> free": charged where the line names the sender, which is a message that cost it one.
func (rig *inProcessRig) outcomes(path inProcessPath, sender string) []string {
	var got []string
	for _, line := range linesIn(rig.logs.String(), path.line(), map[string]any{"source_session": sender}) {
		cost := "free"
		if line["sender"] == sender {
			cost = "charged"
		}
		got = append(got, fmt.Sprintf("%v %s", line["outcome"], cost))
	}
	slices.Sort(got)
	return got
}

// requireOutcomes fails unless the record lines of sender's requests are want, in any order.
func (rig *inProcessRig) requireOutcomes(t *testing.T, path inProcessPath, sender string, want ...string) {
	t.Helper()
	slices.Sort(want)
	if got := rig.outcomes(path, sender); !slices.Equal(got, want) {
		t.Errorf("the attempts' record lines read %q, want %q", got, want)
	}
}

// forwardAttempts is the attempts of each role send delivery line for the dedupe key key.
func (rig *inProcessRig) forwardAttempts(key string) []float64 {
	var attempts []float64
	for _, line := range linesIn(rig.harness.logs.String(), "listener publish role send", map[string]any{"dedupe_key": bus.PublishDedupePrefix + key}) {
		n, _ := line["attempts"].(float64)
		attempts = append(attempts, n)
	}
	return attempts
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
	rig := newInProcessRig(t, answeredClient(t)...)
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
