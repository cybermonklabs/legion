package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/internal/id"
	"github.com/cybermonklabs/legion/internal/logging"
	"github.com/cybermonklabs/legion/internal/testkit/cmdtest"
	"github.com/cybermonklabs/legion/internal/testkit/testnats"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dedupe"
	"github.com/cybermonklabs/legion/packages/envoy/internal/legionagents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

type sendHoldKey struct{}

type sendHold struct {
	clock *clocktest.Fake
	sends atomic.Int32
	ended func(n int32)
}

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

type inProcessRig struct {
	cluster *testnats.Cluster
	js      natsgo.JetStreamContext
	leader  int
	watch   *natsgo.Conn
	harness listenerDeliveryHarness
	d       *listenerDeps
	logs    *cmdtest.LockedBuffer
	logger  *logging.Logger
}

func newInProcessRig(t *testing.T, options ...bus.ConnectOption) *inProcessRig {
	t.Helper()
	return newInProcessRigOn(t, testnats.StartCluster(t, 3), options...)
}

func newInProcessRigOn(t *testing.T, cluster *testnats.Cluster, options ...bus.ConnectOption) *inProcessRig {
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
	delivery.forwardRole = startRoleForward(client, clock.Real(), servesEachRole)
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

type inProcessPath struct {
	name    string
	route   string
	subject string
	body    func(sender, key string) map[string]any
	role    bool
}

func (p inProcessPath) line() string {
	if p.route == "/v1/messages/send" {
		return "listener send"
	}
	return "listener publish"
}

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

func roleInProcessPath(role, holder string) inProcessPath {
	return inProcessPath{name: "send to a role's live holder", route: "/v1/messages/publish", subject: contracts.LegacyAgentSubject(holder), role: true,
		body: func(sender, key string) map[string]any {
			return map[string]any{"topic": contracts.RoleTopicPrefix + role, "source": "agent", "source_session": sender, "message": "role, resent while in process", "idempotency_key": key}
		}}
}

func (rig *inProcessRig) requireLeader(t *testing.T) {
	t.Helper()
	if now := testnats.AwaitStreamCopies(t, rig.js, bus.Stream, 3).Cluster.Leader; now != rig.cluster.Name(rig.leader) {
		t.Fatalf("the stream's leader moved from %s to %s, and the rig's listener is connected to %s alone", rig.cluster.Name(rig.leader), now, rig.cluster.Name(rig.leader))
	}
}

func (rig *inProcessRig) hear(t *testing.T, subject string) *natsgo.Subscription {
	t.Helper()
	heard, err := rig.watch.SubscribeSync(subject)
	if err != nil {
		t.Fatalf("subscribe to %s on the leader: %v", subject, err)
	}
	t.Cleanup(func() { _ = heard.Unsubscribe() })
	if err := rig.watch.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the subscription: %v", err)
	}
	return heard
}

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

func (rig *inProcessRig) attempt(ctx context.Context, route, body string) <-chan *httptest.ResponseRecorder {
	answer := make(chan *httptest.ResponseRecorder, 1)
	go func() { answer <- rig.serve(ctx, route, body) }()
	return answer
}

func (rig *inProcessRig) copies(t *testing.T, ctx context.Context, subject string) uint64 {
	t.Helper()
	info, err := rig.js.StreamInfo(bus.Stream, &natsgo.StreamInfoRequest{SubjectsFilter: subject}, natsgo.Context(ctx))
	if err != nil {
		t.Fatalf("read the stream's copies on %s: %v", subject, err)
	}
	return info.State.Subjects[subject]
}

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

func (rig *inProcessRig) requireOutcomes(t *testing.T, path inProcessPath, sender string, want ...string) {
	t.Helper()
	slices.Sort(want)
	if got := rig.outcomes(path, sender); !slices.Equal(got, want) {
		t.Errorf("the attempts' record lines read %q, want %q", got, want)
	}
}

func (rig *inProcessRig) forwardAttempts(key string) []float64 {
	var attempts []float64
	for _, line := range linesIn(rig.harness.logs.String(), "listener publish role send", map[string]any{"dedupe_key": bus.PublishDedupePrefix + key}) {
		n, _ := line["attempts"].(float64)
		attempts = append(attempts, n)
	}
	return attempts
}

func TestAResendWhoseEarlierAttemptIsStillInProcessIsAnsweredOnceThatAttemptIsStored(t *testing.T) {
	t.Parallel()
	rig := newInProcessRig(t)
	const target, holder = "ses_in_process_target", "ses_in_process_holder"
	if err := rig.harness.sessions.Put(target, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true}); err != nil {
		t.Fatalf("register %s: %v", target, err)
	}
	role := "in-process-" + id.New()[:8]
	claimRoleFor(t, rig.harness.registry, rig.harness.sessions, holder, role, nil)
	for _, path := range append(inProcessPaths(target), roleInProcessPath(role, holder)) {
		t.Run(path.name, func(t *testing.T) {
			rig.requireLeader(t)
			ctx, cancel := clock.WithShownDeadline(testwait.Context(t))
			defer cancel()
			heard, before := rig.hear(t, path.subject), rig.copies(t, ctx, path.subject)
			sender, key := "ses_in_process_"+id.New()[:8], id.New()
			body := messageJSON(t, path.body(sender, key), nil)
			thaw := rig.cluster.FreezeRoutes(t)
			t.Cleanup(thaw)
			var first, second <-chan *httptest.ResponseRecorder
			var handed []*natsgo.Msg
			if path.route == sendRoute {
				first = rig.attempt(t.Context(), path.route, body)
				handed = awaitHanded(t, heard, 1)
				lookup := rig.hear(t, bus.ExceptionTopicPrefix+path.subject)
				lookupAnswered := make(chan struct{}, 1)
				hold := &sendHold{clock: clocktest.New(time.Unix(0, 0)), ended: func(n int32) {
					if n == 1 {
						select {
						case lookupAnswered <- struct{}{}:
						default:
						}
					}
				}}
				secondCtx := context.WithValue(t.Context(), sendHoldKey{}, hold)
				second = rig.attempt(secondCtx, path.route, body)
				handed = append(handed, awaitHanded(t, lookup, 1)...)
				testwait.Receive(t, "the stream to answer the resend's lookup while the earlier send is still in process", lookupAnswered)
			} else {
				first = rig.attempt(t.Context(), path.route, body)
				second = rig.attempt(t.Context(), path.route, body)
				handed = awaitHanded(t, heard, 2)
			}
			if firstID, secondID := handed[0].Header.Get(natsgo.MsgIdHdr), handed[1].Header.Get(natsgo.MsgIdHdr); firstID == "" || firstID != secondID {
				t.Errorf("the leader was handed the two attempts under Nats-Msg-Id %q and %q, want one id on both", firstID, secondID)
			}
			thaw()
			for _, answer := range []<-chan *httptest.ResponseRecorder{first, second} {
				if answer := testwait.Receive(t, "the publish attempt to answer after thaw", answer); answer.Code != http.StatusOK {
					t.Errorf("an attempt was answered %d %s; want 200: its earlier attempt was still in process, and is stored", answer.Code, strings.TrimSpace(answer.Body.String()))
				}
			}
			rig.requireOneCopy(t, ctx, path.subject, before)
			if path.route == sendRoute {
				if count, _, err := heard.Pending(); err != nil || count != 0 {
					t.Errorf("the resend made %d additional message publishes (%v); want lookup-only retries", count, err)
				}
				if count := rig.copies(t, ctx, bus.ExceptionTopicPrefix+path.subject); count != 0 {
					t.Errorf("the lookups stored %d exception-lane messages; want none", count)
				}
			}
			if !path.role {
				rig.requireOutcomes(t, path, sender, "accepted charged", "accepted free")
				return
			}
			rig.requireOutcomes(t, path, sender, "accepted charged", "accepted charged")
			if got := rig.forwardAttempts(key); !slices.Equal(got, []float64{1, 1}) {
				t.Errorf("the role sends' delivery lines name attempts %v, want [1 1]: a forward refused as in process is sent again inside that forward, not counted as one that failed", got)
			}
		})
	}
}

func TestARoleResendWhoseFirstForwardEndsInProcessIsAnsweredByItsNextForward(t *testing.T) {
	t.Parallel()
	rig := newInProcessRig(t)
	const holder = "ses_in_process_next_holder"
	role := "in-process-next-" + id.New()[:8]
	claimRoleFor(t, rig.harness.registry, rig.harness.sessions, holder, role, nil)
	path := roleInProcessPath(role, holder)
	first := make(chan error, 1)
	var forwards atomic.Int32
	forward := rig.d.delivery.forwardRole
	clk := clocktest.New(time.Unix(0, 0))
	const window = time.Hour
	deadline := clk.Now().Add(window)
	firstForwardOnClock := startRoleForward(rig.d.client, clk, servesEachRole)
	rig.d.delivery.forwardRole = func(ctx context.Context, subject string, item contracts.Envelope, msgID string, timeout time.Duration, keep bus.Keep) (func() (bus.StoredAck, error), error) {
		n := forwards.Add(1)
		if n != 2 {
			return forward(ctx, subject, item, msgID, timeout, keep)
		}
		wait, err := firstForwardOnClock(ctx, subject, item, msgID, window, keep)
		if err != nil {
			first <- err
			return nil, err
		}
		return func() (bus.StoredAck, error) {
			ack, err := wait()
			first <- err
			return ack, err
		}, nil
	}
	rig.requireLeader(t)
	ctx, cancel := clock.WithShownDeadline(testwait.Context(t))
	defer cancel()
	heard, before := rig.hear(t, path.subject), rig.copies(t, ctx, path.subject)
	sender, key := "ses_in_process_next_"+id.New()[:8], id.New()
	body := messageJSON(t, path.body(sender, key), nil)
	thaw := rig.cluster.FreezeRoutes(t)
	t.Cleanup(thaw)
	earlier := rig.attempt(t.Context(), path.route, body)
	awaitHanded(t, heard, 1)
	resend := rig.attempt(t.Context(), path.route, body)
	awaitHanded(t, heard, 2)
	clk.AwaitArmedAt(t, "the resend's first forward window", deadline)
	clk.Set(deadline.Add(time.Nanosecond))
	firstForward := testwait.Receive(t, "the resend's first forward to end", first)
	thaw()
	for name, answer := range map[string]<-chan *httptest.ResponseRecorder{"the earlier send": earlier, "the resend": resend} {
		if answer := testwait.Receive(t, name+" to answer", answer); answer.Code != http.StatusOK {
			t.Errorf("%s was answered %d %s; want 200", name, answer.Code, strings.TrimSpace(answer.Body.String()))
		}
	}
	if !earlierAttemptInProcess(firstForward) || !errors.Is(firstForward, context.DeadlineExceeded) {
		t.Errorf("the resend's first forward ended with %v; want the forward deadline to end it while its earlier forward was still in process",
			firstForward)
	}
	if n := forwards.Load(); n != 3 {
		t.Errorf("the two sends made %d forwards, want 3: the earlier send's, and the resend's first and next", n)
	}
	rig.requireOneCopy(t, ctx, path.subject, before)
	rig.requireOutcomes(t, path, sender, "accepted charged", "accepted charged")
	if got := rig.forwardAttempts(key); !slices.Contains(got, 2) {
		t.Errorf("the role sends' delivery lines name attempts %v, want the resend's 2", got)
	}
}

const inProcessBudget = time.Second

func TestAResendWhoseEarlierAttemptIsStillInProcessWhenItsBudgetEndsIsAnsweredMaybeStored(t *testing.T) {
	t.Parallel()
	const target, holder = "ses_in_process_budget_target", "ses_in_process_budget_holder"
	role := "in-process-budget-" + id.New()[:8]
	rig := newInProcessRig(t)
	if err := rig.harness.sessions.Put(target, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true}); err != nil {
		t.Fatalf("register %s: %v", target, err)
	}
	claimRoleFor(t, rig.harness.registry, rig.harness.sessions, holder, role, nil)
	type row struct {
		path inProcessPath
		mode string
		cost string
	}
	const everyAnswered = "its every send answered"
	const lastUnanswered = "its last send unanswered"
	var rows []row
	for _, path := range inProcessPaths(target) {
		cost := "charged"
		if path.route == sendRoute {
			cost = "free"
		}
		rows = append(rows, row{path, everyAnswered, "free"}, row{path, lastUnanswered, cost})
	}
	rows = append(rows, row{roleInProcessPath(role, holder), "its window ends with its forward in process", "charged"})
	for _, row := range rows {
		t.Run(row.path.name+"/"+row.mode, func(t *testing.T) {
			rig.requireLeader(t)
			ctx, cancel := clock.WithShownDeadline(testwait.Context(t))
			defer cancel()
			heard, before := rig.hear(t, row.path.subject), rig.copies(t, ctx, row.path.subject)
			sender := "ses_in_process_budget_" + id.New()[:8]
			body := messageJSON(t, row.path.body(sender, id.New()), nil)
			var relay *listenerRelay
			resender := *rig
			resendDeps := *rig.d
			resender.d = &resendDeps
			if row.mode == lastUnanswered {
				relay = startListenerRelay(t, rig.cluster.Servers[rig.leader].URL())
				client, err := bus.ConnectOwningStream([]string{relay.relayed}, bus.WithReplicas(3),
					bus.WithPublishAcknowledgementClock(heldSendClock{}))
				if err != nil {
					t.Fatalf("connect the resend's publisher through the relay: %v", err)
				}
				t.Cleanup(client.Close)
				resendDeps.client = client
				subject := row.path.subject
				if row.path.route == sendRoute {
					subject = bus.ExceptionTopicPrefix + subject
				}
				relay.arm(" "+subject+" ", 2)
			}
			thaw := rig.cluster.FreezeRoutes(t)
			t.Cleanup(thaw)

			newAttemptClock := func(hold *sendHold) (context.Context, context.CancelFunc, func()) {
				if row.path.role {
					ctx, cancel := context.WithTimeout(t.Context(), inProcessBudget)
					return ctx, cancel, func() {}
				}
				hold.clock = clocktest.New(time.Unix(0, 0))
				ctx, cancel := hold.clock.WithTimeout(t.Context(), inProcessBudget)
				return context.WithValue(ctx, sendHoldKey{}, hold), cancel, func() { hold.clock.Advance(inProcessBudget) }
			}
			earlierCtx, cancelEarlier, expireEarlier := newAttemptClock(&sendHold{})
			defer cancelEarlier()
			first := rig.attempt(earlierCtx, row.path.route, body)
			awaitHanded(t, heard, 1)
			hold := &sendHold{}
			laterCtx, cancelLater, expireLater := newAttemptClock(hold)
			defer cancelLater()
			if row.mode == everyAnswered {
				hold.ended = func(n int32) {
					if n == 2 {
						expireLater()
					}
				}
			}
			later := resender.attempt(laterCtx, row.path.route, body)
			var resend *httptest.ResponseRecorder
			if relay != nil {
				select {
				case <-relay.swallowed:
					expireLater()
				case resend = <-later:
					t.Errorf("the resend returned before retrying its in-process operation: %d %s", resend.Code, resend.Body.String())
					expireLater()
				case <-testwait.Context(t).Done():
					t.Fatal("the resend neither retried its in-process operation nor answered")
				}
			}
			if resend == nil {
				resend = testwait.Receive(t, "the resend to answer while the earlier publish is in process", later)
			}
			expireEarlier()
			earlier := testwait.Receive(t, "the earlier attempt to answer without an acknowledgement", first)
			thaw()
			earlierStatus, earlierOutcome := http.StatusServiceUnavailable, outcomeBusUnavailable
			if earlier.Code != earlierStatus {
				t.Errorf("the earlier attempt was answered %d %s, want %d", earlier.Code, strings.TrimSpace(earlier.Body.String()), earlierStatus)
			} else {
				var refusal listenerwire.APIError
				if err := json.Unmarshal(earlier.Body.Bytes(), &refusal); err != nil || refusal.Code != listenerwire.CodeMaybeStored {
					t.Errorf("the earlier attempt answered %s, want code %q: it was sent but never acknowledged", earlier.Body.String(), listenerwire.CodeMaybeStored)
				}
			}
			var body503 listenerwire.APIError
			if err := json.Unmarshal(resend.Body.Bytes(), &body503); err != nil {
				t.Fatalf("the resend: decode %q: %v", resend.Body.String(), err)
			}
			if resend.Code != http.StatusServiceUnavailable || body503.Code != listenerwire.CodeMaybeStored || resend.Header().Get("Retry-After") != "1" {
				t.Errorf("the resend was answered %d, Retry-After %q, %s; want 503, Retry-After 1 and code %s: the stream may hold the message",
					resend.Code, resend.Header().Get("Retry-After"), strings.TrimSpace(resend.Body.String()), listenerwire.CodeMaybeStored)
			}
			if !strings.HasPrefix(body503.Error, earlierAttemptInProcessPrefix+": ") {
				t.Errorf("the resend's error is %q, want it to open with %q", body503.Error, earlierAttemptInProcessPrefix)
			}
			rig.requireOneCopy(t, ctx, row.path.subject, before)
			rig.requireOutcomes(t, row.path, sender, string(earlierOutcome)+" charged", string(outcomeEarlierAttemptInProcess)+" "+row.cost)
			if row.mode == everyAnswered && !row.path.role && hold.sends.Load() < 2 {
				t.Errorf("the resend made %d bus attempts, want at least 2: an in-process refusal must be retried before the budget ends", hold.sends.Load())
			}
			if row.path.route == sendRoute {
				if count, _, err := heard.Pending(); err != nil || count != 0 {
					t.Errorf("the resend made %d additional message publishes (%v); want lookup-only retries", count, err)
				}
				if count := rig.copies(t, ctx, bus.ExceptionTopicPrefix+row.path.subject); count != 0 {
					t.Errorf("the lookups stored %d exception-lane messages; want none", count)
				}
			}
		})
	}
}

func TestAKeyedHandoffLookupRetainsAnEarlierBuildsInProcessUncertainty(t *testing.T) {
	rig := newInProcessRig(t)
	rig.d.handoff = rig.stoppedAgentHandoff(t)
	useDispatchPrincipal(rig.d, rigDispatchPrincipal)
	for _, route := range []string{"session_route", "marked_role_route"} {
		for _, mode := range []string{"earlier_handoff_stores", "lookup_budget_ends", "lookup_retry_unanswered"} {
			t.Run(route+"/"+mode, func(t *testing.T) {
				const role = "legion-infra-infra-204-implementer"
				target := handoffAgent
				if route == "marked_role_route" {
					target = "ses_compatibility_addressed_target"
				}
				sender, key := "ses_compatibility_sender_"+id.New()[:8], id.New()
				item := contracts.AgentSendEnvelope(target, key, contracts.Message{
					Source: "agent", SourceSession: sender, Text: "the earlier build's pending handoff",
				})
				fields := map[string]any{
					"target_session": target, "source": "agent", "source_session": sender,
					"message": "retry the earlier build's handoff", "idempotency_key": key,
				}
				if route == "marked_role_route" {
					item.Role, fields["role"] = role, role
				}
				subject := listenerwire.LegionHandoffSubject("infra", handoffAgent)
				lane := bus.ExceptionTopicPrefix + item.Topic
				oldID := "legion.handoff." + bus.MsgIDKey(item).String() + ":" + subject
				ctx, cancel := clock.WithShownDeadline(testwait.Context(t))
				defer cancel()
				heard, before := rig.hear(t, subject), rig.copies(t, ctx, subject)
				lookups := rig.hear(t, lane)
				resender := *rig
				resendDeps := *rig.d
				resender.d = &resendDeps
				compatibilityAnswered := make(chan struct{}, 1)
				hold := &sendHold{clock: clocktest.New(time.Unix(0, 0))}
				hold.ended = func(n int32) {
					if n == 2 {
						select {
						case compatibilityAnswered <- struct{}{}:
						default:
						}
					}
					if mode == "lookup_budget_ends" && n == 3 {
						hold.clock.Advance(inProcessBudget)
					}
				}
				var relay *listenerRelay
				if mode == "lookup_retry_unanswered" {
					relay = startListenerRelay(t, rig.cluster.Servers[rig.leader].URL())
					client, err := bus.ConnectOwningStream([]string{relay.relayed}, bus.WithReplicas(3),
						bus.WithPublishAcknowledgementClock(heldSendClock{}))
					if err != nil {
						t.Fatalf("connect the compatibility lookup through the relay: %v", err)
					}
					t.Cleanup(client.Close)
					resendDeps.client = client
					handoff := *rig.d.handoff
					handoff.client = client
					resendDeps.handoff = &handoff
					relay.arm(" "+lane+" ", 3)
				}
				rig.requireLeader(t)
				thaw := rig.cluster.FreezeRoutes(t)
				defer thaw()
				earlier := make(chan error, 1)
				go func() {
					_, err := rig.d.handoff.handOffToLegion(t.Context(), legionHandoffTarget{session: handoffAgent, envelope: item})
					earlier <- err
				}()
				first := awaitHanded(t, heard, 1)[0]
				if got := first.Header.Get(natsgo.MsgIdHdr); got != oldID {
					t.Fatalf("the earlier handoff used id %q; want the subject-specific compatibility id %q", got, oldID)
				}
				laterCtx, cancelLater := hold.clock.WithTimeout(t.Context(), inProcessBudget)
				defer cancelLater()
				laterCtx = context.WithValue(laterCtx, sendHoldKey{}, hold)
				request := readingKeyTaken(postJSON(sendRoute, sendBody(fields))).WithContext(withVerifiedPrincipal(laterCtx, rigDispatchPrincipal))
				answers := make(chan *httptest.ResponseRecorder, 1)
				go func() { answers <- keyedBoundaryServe(sendHandler(resender.d, resender.logger), request) }()
				current := awaitHanded(t, lookups, 1)[0]
				pending := awaitHanded(t, lookups, 1)[0]
				if current.Header.Get(natsgo.MsgIdHdr) != bus.KeyedMsgID(item, item.Topic) || pending.Header.Get(natsgo.MsgIdHdr) != oldID {
					t.Fatalf("lookup ids = %q then %q; want the current keyed id then %q", current.Header.Get(natsgo.MsgIdHdr), pending.Header.Get(natsgo.MsgIdHdr), oldID)
				}
				if len(current.Data) != 0 || len(pending.Data) != 0 || current.Header.Get(natsgo.MsgRollup) == "" || pending.Header.Get(natsgo.MsgRollup) == "" {
					t.Fatal("the current and compatibility requests must be body-free lookup operations")
				}
				testwait.Receive(t, "the stream to answer the compatibility lookup while the earlier handoff is still pending", compatibilityAnswered)
				var response *httptest.ResponseRecorder
				if mode == "earlier_handoff_stores" {
					thaw()
				} else if relay != nil {
					select {
					case <-relay.swallowed:
						hold.clock.Advance(inProcessBudget)
					case response = <-answers:
						t.Errorf("the compatibility lookup returned before retrying: %d %s", response.Code, response.Body.String())
						hold.clock.Advance(inProcessBudget)
					case <-testwait.Context(t).Done():
						t.Fatal("the compatibility lookup neither retried nor answered")
					}
				}
				if response == nil {
					response = testwait.Receive(t, "the keyed resend to answer its compatibility lookup", answers)
				}
				if mode == "earlier_handoff_stores" {
					answer := keyedBoundaryAnswer(t, response)
					if response.Code != http.StatusOK || !answer.Duplicate || answer.EventID != item.EventID || answer.Recipient != handoffAgent {
						t.Errorf("compatibility lookup = %d %s; want the earlier event %s as a duplicate for %s", response.Code, response.Body.String(), item.EventID, handoffAgent)
					}
					rig.requireOutcomes(t, inProcessPath{route: sendRoute}, sender, "accepted free")
				} else {
					var refusal listenerwire.APIError
					if err := json.Unmarshal(response.Body.Bytes(), &refusal); err != nil {
						t.Fatal(err)
					}
					if response.Code != http.StatusServiceUnavailable || response.Header().Get("Retry-After") != "1" || refusal.Code != listenerwire.CodeMaybeStored || !strings.HasPrefix(refusal.Error, earlierAttemptInProcessPrefix+": ") {
						t.Errorf("compatibility lookup = %d %s, Retry-After %q; want earlier-attempt uncertainty with maybe_stored and Retry-After 1", response.Code, response.Body.String(), response.Header().Get("Retry-After"))
					}
					rig.requireOutcomes(t, inProcessPath{route: sendRoute}, sender, "earlier_attempt_in_process free")
					if mode == "lookup_budget_ends" && hold.sends.Load() < 3 {
						t.Errorf("the compatibility resend made %d bus attempts, want at least 3: one current lookup and two compatibility lookups", hold.sends.Load())
					}
					thaw()
				}
				if err := testwait.Receive(t, "the earlier build's handoff to finish storing", earlier); err != nil {
					t.Fatalf("the earlier handoff failed after thaw: %v", err)
				}
				rig.requireOneCopy(t, ctx, subject, before)
				if copies := rig.copies(t, ctx, item.Topic); copies != 0 {
					t.Errorf("the resend stored %d session copies beside the earlier handoff; want none", copies)
				}
				if copies := rig.copies(t, ctx, lane); copies != 0 {
					t.Errorf("the lookups stored %d exception-lane messages; want none", copies)
				}
				if count, _, err := heard.Pending(); err != nil || count != 0 {
					t.Errorf("the resend made %d additional handoff publishes (%v); want none", count, err)
				}
			})
		}
	}
}

func TestAKeyedLookupKeepsEarlierInProcessEvidenceAfterItsGrantIsRevoked(t *testing.T) {
	for _, path := range []string{"current_keyed_lookup", "compatibility_handoff_lookup"} {
		for _, positive := range []bool{false, true} {
			mode := "initial_denial_control"
			if positive {
				mode = "positive_then_denied"
			}
			t.Run(path+"/"+mode, func(t *testing.T) {
				const target = handoffAgent
				const sender = "ses_keyed_grant_resender"
				const key = "keyed-grant-revoked"
				const inbox = "_INBOX.keyed_grant_resender"
				subject := contracts.LegacyAgentSubject(target)
				lane := bus.ExceptionTopicPrefix + subject
				seed, user := testnats.User(t)
				_, admin := testnats.User(t)
				config := func(denied bool) string {
					permissions := ""
					if denied {
						permissions = fmt.Sprintf(", permissions: {publish: {deny: [%q]}}", lane)
					}
					return "trace: true\n" + nkeyAuthorization(t, admin, fmt.Sprintf("{nkey: %q%s}", user, permissions))
				}
				cluster := testnats.StartClusterConfig(t, 3, config(false))
				rig := newInProcessRigOn(t, cluster)
				client, err := bus.ConnectOwningStream([]string{cluster.Servers[rig.leader].URL()},
					bus.WithReplicas(3), bus.WithEnvironment(testnats.SeedOnly(seed)),
					bus.WithInboxPrefix(inbox), bus.WithPublishAcknowledgementClock(heldSendClock{}))
				if err != nil {
					t.Fatalf("connect the resender under its standing grant: %v", err)
				}
				t.Cleanup(client.Close)
				cid, err := client.Conn.GetClientID()
				if err != nil {
					t.Fatalf("read the standing connection's id: %v", err)
				}
				resender := *rig
				deps := *rig.d
				deps.client = client
				resender.d = &deps
				useDispatchPrincipal(resender.d, rigDispatchPrincipal)
				resender.d.senderLimit = newSenderLimit(1, 1, func() time.Time { return senderLimitStart })
				item := contracts.AgentSendEnvelope(target, key, contracts.Message{
					Source: "agent", SourceSession: sender, Text: "the earlier pending proposal",
				})
				pendingSubject, pendingID := subject, bus.KeyedMsgID(item, item.Topic)
				pendingData, err := json.Marshal(item)
				if err != nil {
					t.Fatalf("encode the earlier proposal: %v", err)
				}
				lookupNumber := int32(1)
				if path == "compatibility_handoff_lookup" {
					handoff := rig.stoppedAgentHandoff(t)
					handoff.client = client
					resender.d.handoff = handoff
					pendingSubject = listenerwire.LegionHandoffSubject("infra", target)
					pendingID = "legion.handoff." + bus.MsgIDKey(item).String() + ":" + pendingSubject
					lookupNumber = 2
					handoffData, err := json.Marshal(listenerwire.LegionHandoff{
						OriginalTopic: item.Topic, TargetSession: target, RoleToken: "legion-infra-infra-204-implementer",
						Project: "infra", Envelope: item,
					})
					if err != nil {
						t.Fatalf("encode the earlier build's handoff: %v", err)
					}
					pendingData = handoffData
				} else if err := rig.harness.sessions.Put(target, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true}); err != nil {
					t.Fatalf("register the current lookup's target: %v", err)
				}
				revoke := func() {
					t.Helper()
					if err := cluster.ReloadMember(t, rig.leader, config(true)); err != nil {
						t.Fatalf("revoke the standing connection's lookup grant: %v", err)
					}
				}
				hold := &sendHold{clock: clocktest.New(time.Now())}
				lookupAnswered := make(chan struct{}, 1)
				resume := make(chan struct{}, 1)
				defer close(resume)
				gateCtx := testwait.Context(t)
				hold.ended = func(n int32) {
					if positive && n == lookupNumber {
						lookupAnswered <- struct{}{}
					}
					if !positive && path == "compatibility_handoff_lookup" && n == 1 {
						lookupAnswered <- struct{}{}
						select {
						case <-resume:
						case <-gateCtx.Done():
						}
					}
				}
				if !positive && path == "current_keyed_lookup" {
					revoke()
				}
				heard := rig.hear(t, pendingSubject)
				lookups := rig.hear(t, lane)
				replies := rig.hear(t, inbox+".>")
				var earlier <-chan error
				thaw := func() {}
				if positive {
					rig.requireLeader(t)
					thaw = cluster.FreezeRoutes(t)
					defer thaw()
					finished := make(chan error, 1)
					earlier = finished
					earlierCtx := context.WithValue(testwait.Context(t), sendHoldKey{}, &sendHold{clock: clocktest.New(time.Now())})
					go func() {
						_, err := rig.d.client.PublishRetained(earlierCtx, pendingSubject, pendingData, pendingID)
						finished <- err
					}()
					first := awaitHanded(t, heard, 1)[0]
					if first.Header.Get(natsgo.MsgIdHdr) != pendingID {
						t.Fatalf("earlier proposal id = %q; want %q", first.Header.Get(natsgo.MsgIdHdr), pendingID)
					}
				}
				ctx, cancel := hold.clock.WithTimeout(testwait.Context(t), listenerSendRequestBudget)
				defer cancel()
				ctx = context.WithValue(ctx, sendHoldKey{}, hold)
				request := readingKeyTaken(postJSON(sendRoute, sendBody(map[string]any{
					"target_session": target, "source": "agent", "source_session": sender,
					"message": "retry the pending key without publishing again", "idempotency_key": key,
				}))).WithContext(withVerifiedPrincipal(ctx, rigDispatchPrincipal))
				answers := make(chan *httptest.ResponseRecorder, 1)
				go func() { answers <- keyedBoundaryServe(sendHandler(resender.d, resender.logger), request) }()
				if !positive && path == "compatibility_handoff_lookup" {
					testwait.Receive(t, "the current-id lookup to answer before the first compatibility lookup", lookupAnswered)
					revoke()
					resume <- struct{}{}
				}
				if positive {
					for n := int32(1); n <= lookupNumber; n++ {
						lookup := awaitHanded(t, lookups, 1)[0]
						wantID := bus.KeyedMsgID(item, item.Topic)
						if n == lookupNumber {
							wantID = pendingID
						}
						if lookup.Header.Get(natsgo.MsgIdHdr) != wantID || len(lookup.Data) != 0 || lookup.Header.Get(natsgo.MsgRollup) == "" {
							t.Fatalf("lookup %d = id %q, body %q, rollup %q; want body-free lookup of %q", n, lookup.Header.Get(natsgo.MsgIdHdr), lookup.Data, lookup.Header.Get(natsgo.MsgRollup), wantID)
						}
						reply := nextInProcessMessage(t, replies, "the stream's lookup verdict")
						for reply.Subject != lookup.Reply {
							reply = nextInProcessMessage(t, replies, "the verdict on the lookup's exact reply subject "+lookup.Reply)
						}
						var verdict struct {
							Error *natsgo.APIError `json:"error"`
						}
						if err := json.Unmarshal(reply.Data, &verdict); err != nil {
							t.Fatalf("decode lookup %d verdict %q: %v", n, reply.Data, err)
						}
						if n == lookupNumber && (verdict.Error == nil || verdict.Error.ErrorCode != 10158) {
							t.Fatalf("the pending lookup verdict = %s; want the stream's duplicate-in-process error 10158", reply.Data)
						}
						if n < lookupNumber && (verdict.Error == nil || verdict.Error.ErrorCode != 10111) {
							t.Fatalf("the current-id lookup verdict = %s; want absent-id rollup refusal 10111 before the compatibility lookup", reply.Data)
						}
					}
					testwait.Receive(t, "the resender to consume the positive in-process verdict", lookupAnswered)
					revoke()
				}
				response := testwait.Receive(t, "the keyed resend to answer after its grant is denied", answers)
				newCID, err := client.Conn.GetClientID()
				if err != nil || newCID != cid {
					t.Errorf("connection after revocation = %d (%v); want the original standing connection %d", newCID, err, cid)
				}
				var refusal listenerwire.APIError
				if err := json.Unmarshal(response.Body.Bytes(), &refusal); err != nil {
					t.Fatalf("decode the keyed lookup refusal %q: %v", response.Body.String(), err)
				}
				wantStatus, wantOutcome := http.StatusForbidden, "publish_denied free"
				if positive {
					wantStatus, wantOutcome = http.StatusServiceUnavailable, "earlier_attempt_in_process free"
					if response.Header().Get("Retry-After") != "1" || refusal.Code != listenerwire.CodeMaybeStored || !strings.HasPrefix(refusal.Error, earlierAttemptInProcessPrefix+": ") {
						t.Errorf("positive-then-denied lookup = %d %s, Retry-After %q; want earlier-attempt uncertainty, maybe_stored and Retry-After 1", response.Code, response.Body.String(), response.Header().Get("Retry-After"))
					}
				} else if response.Header().Get("Retry-After") != "" || refusal.Code != "" || !strings.HasPrefix(refusal.Error, listenerwire.PublishDeniedPrefix+": ") {
					t.Errorf("initial denial = %d %s, Retry-After %q; want the unchanged publish-denied refusal without uncertainty or a retry header", response.Code, response.Body.String(), response.Header().Get("Retry-After"))
				}
				if response.Code != wantStatus {
					t.Errorf("keyed lookup status = %d %s; want %d", response.Code, response.Body.String(), wantStatus)
				}
				rig.requireOutcomes(t, inProcessPath{route: sendRoute}, sender, wantOutcome)
				refund, limited := resender.d.senderLimit.take(httptest.NewRequest(http.MethodPost, sendRoute, nil), item)
				if limited != nil {
					t.Errorf("the lookup consumed its sender's one publication charge: %+v", limited)
				} else {
					refund.settle()
				}
				if !strings.Contains(refusal.Error, bus.ErrPublishDenied.Error()) {
					t.Errorf("the terminal lookup did not retain its actual publish denial: %s", response.Body.String())
				}
				connection := fmt.Sprintf(" cid:%d ", cid)
				violation := fmt.Sprintf(`->> [-ERR Permissions Violation for Publish to %q]`, lane)
				refused := false
				for raw := range strings.SplitSeq(cluster.Servers[rig.leader].Log(), "\n") {
					refused = refused || strings.Contains(raw, connection) && strings.Contains(raw, violation)
				}
				if !refused {
					t.Errorf("the server trace has no denial of %s on standing connection %d", lane, cid)
				}
				thaw()
				wantCopies := uint64(0)
				if positive {
					if err := testwait.Receive(t, "the earlier proposal to store after thaw", earlier); err != nil {
						t.Fatalf("the earlier proposal failed after thaw: %v", err)
					}
					wantCopies = 1
				}
				if count := rig.copies(t, testwait.Context(t), pendingSubject); count != wantCopies {
					t.Errorf("the stream holds %d copies on %s; want %d", count, pendingSubject, wantCopies)
				}
				if path == "compatibility_handoff_lookup" {
					if count := rig.copies(t, testwait.Context(t), subject); count != 0 {
						t.Errorf("the resend stored %d session copies beside its compatibility lookup; want none", count)
					}
				}
				if count := rig.copies(t, testwait.Context(t), lane); count != 0 {
					t.Errorf("the lookups stored %d exception-lane copies; want none", count)
				}
				if err := rig.watch.FlushWithContext(testwait.Context(t)); err != nil {
					t.Fatalf("flush the publish observer: %v", err)
				}
				if count, _, err := heard.Pending(); err != nil || count != 0 {
					t.Errorf("the resend made %d additional message publishes (%v); want none", count, err)
				}
			})
		}
	}
}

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
	if _, err := keepTakenRoleFrame(testwait.Context(t), cfg, originCopyTakeover, role, item, seq, bus.Keep{}); err != nil {
		t.Fatalf("a takeover copy whose first two publishes were refused as in process: %v; want it copied by the third", err)
	}
	msgID := bus.TakenFrameMsgID(strings.TrimPrefix(item.DedupeKey, contracts.RoleForwardDedupePrefix), role, seq)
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

func TestAHandoffResendWhoseEarlierAttemptIsStillInProcessIsAnsweredDuplicate(t *testing.T) {
	t.Parallel()
	rig := newInProcessRig(t)
	handoff := rig.stoppedAgentHandoff(t)
	subject := listenerwire.LegionHandoffSubject("infra", handoffAgent)
	item := envelopeFor(contracts.LegacyAgentSubject(handoffAgent), "agent."+handoffAgent+"."+id.New(), "agent")
	type handedOff struct {
		handed *legionHandedOff
		err    error
	}
	attempt := func() <-chan handedOff {
		answer := make(chan handedOff, 1)
		go func() {
			handed, err := handoff.handOffToLegion(t.Context(), legionHandoffTarget{envelope: item, session: handoffAgent})
			answer <- handedOff{handed, err}
		}()
		return answer
	}
	rig.requireLeader(t)
	ctx, cancel := clock.WithShownDeadline(testwait.Context(t))
	defer cancel()
	heard, before := rig.hear(t, subject), rig.copies(t, ctx, subject)
	thaw := rig.cluster.FreezeRoutes(t)
	t.Cleanup(thaw)
	earlier := attempt()
	awaitHanded(t, heard, 1)
	resend := attempt()
	awaitHanded(t, heard, 1)
	thaw()
	if got := testwait.Receive(t, "the earlier hand-off to answer", earlier); got.err != nil || got.handed == nil || got.handed.ack.Duplicate {
		t.Errorf("the earlier hand-off = %+v, %v; want it handed off, no duplicate", got.handed, got.err)
	}
	if got := testwait.Receive(t, "the hand-off resend to answer", resend); got.err != nil || got.handed == nil || !got.handed.ack.Duplicate {
		t.Errorf("the resend's hand-off = %+v, %v; want the earlier attempt's copy, answered duplicate: its first publish was refused as in process, and that attempt is stored",
			got.handed, got.err)
	}
	rig.requireOneCopy(t, ctx, subject, before)
}

func (rig *inProcessRig) stoppedAgentHandoff(t *testing.T) *legionHandoff {
	t.Helper()
	agents, err := legionagents.Open(t.Context(), rig.harness.client.Conn, legionagents.WithReplicas(1))
	if err != nil {
		t.Fatalf("open the legion agent registry: %v", err)
	}
	ctx := testwait.Context(t)
	if _, err := agents.Put(ctx, legionagents.Entry{
		SessionID: handoffAgent, LegionProject: "infra", Issue: "INFRA-204", Role: "implementer",
		RoleToken: "legion-infra-infra-204-implementer", Title: "Legion implementer · INFRA-204", Harness: "omp",
		StartedAt: "2026-10-26T03:00:00Z",
	}); err != nil {
		t.Fatalf("record the stopped implementer: %v", err)
	}
	if _, err := agents.PutProject(ctx, "infra", legionagents.Project{
		Answering: true, UpdatedAt: "2026-10-26T05:00:00Z",
	}); err != nil {
		t.Fatalf("state that the project answers: %v", err)
	}
	return &legionHandoff{client: rig.d.client, registry: rig.harness.registry, sessions: rig.harness.sessions,
		agents: newLegionAgentRegistry(agents), logger: rig.logger}
}

func TestTheAgentSubjectGiveUpStopsAtItsWindowWhileItsHandoffIsStillInProcess(t *testing.T) {
	t.Parallel()
	rig := newInProcessRig(t)
	cfg := rig.harness.config
	cfg.handoff = rig.stoppedAgentHandoff(t)
	fake := clocktest.New(time.Unix(0, 0))
	cfg.handoffGiveUpClock = fake
	subject := listenerwire.LegionHandoffSubject("infra", handoffAgent)
	item := envelopeFor(contracts.LegacyAgentSubject(handoffAgent), "agent."+handoffAgent+"."+id.New(), "agent")

	conn := rig.harness.client.Conn
	nakInbox := natsgo.NewInbox()
	naks, err := conn.SubscribeSync(nakInbox)
	if err != nil {
		t.Fatalf("subscribe the message's reply subject: %v", err)
	}
	t.Cleanup(func() { _ = naks.Unsubscribe() })
	carrierSubject := "test.handoff-give-up." + id.New()
	carrier, err := conn.SubscribeSync(carrierSubject)
	if err != nil {
		t.Fatalf("subscribe %s: %v", carrierSubject, err)
	}
	t.Cleanup(func() { _ = carrier.Unsubscribe() })
	if err := conn.PublishMsg(&natsgo.Msg{Subject: carrierSubject, Reply: nakInbox, Data: marshalListenerEnvelope(t, item)}); err != nil {
		t.Fatalf("publish the message: %v", err)
	}
	carried := nextInProcessMessage(t, carrier, "the carrier for the durable message")
	message := deliveryMessage{frame: checkedStoredFrame(t, carried.Subject, carried.Data), mode: durableDelivery, msg: carried}

	rig.requireLeader(t)
	heard := rig.hear(t, subject)
	thaw := rig.cluster.FreezeRoutes(t)
	t.Cleanup(thaw)
	earlier := make(chan error, 1)
	go func() {
		_, err := cfg.handoff.handOffToLegion(t.Context(), legionHandoffTarget{envelope: item, session: handoffAgent})
		earlier <- err
	}()
	awaitHanded(t, heard, 1)

	deadline := fake.Now().Add(legionHandoffGiveUpWindow)
	answered := make(chan bool, 1)
	go func() {
		offered, _ := offerAgentDeliveryToLegion(cfg, message, item, handoffAgent, dedupe.Attempt{})
		answered <- offered
	}()
	defer fake.Set(deadline)
	testwait.Until(t, fmt.Sprintf("the give-up window armed for %v and the leader to receive its first publish and retry", deadline), func() (string, bool) {
		select {
		case <-answered:
			t.Fatalf("the give-up returned before its window ended:\n%s", rig.harness.logs.String())
		default:
		}
		pending, _, err := heard.Pending()
		if err != nil {
			t.Fatalf("read the leader's pending hand-off publishes: %v", err)
		}
		armed := fake.Armed()
		return fmt.Sprintf("armed %v, publishes %d", armed, pending), slices.ContainsFunc(armed, deadline.Equal) && pending >= 2
	})
	fake.Set(deadline)
	if owned := testwait.Receive(t, "the give-up to stop retrying the in-process hand-off", answered); !owned {
		t.Fatalf("the give-up answered that the hand-off was not the message's outcome; want it to own the failed hand-off:\n%s", rig.harness.logs.String())
	}
	if !strings.Contains(rig.harness.logs.String(), context.DeadlineExceeded.Error()) {
		t.Errorf("the give-up did not fail because its window ended:\n%s", rig.harness.logs.String())
	}
	failed := deliveryRecords(t, rig.harness.logs.String(), "listener legion hand-off failed")
	if len(failed) != 1 || failed[0].SessionID != handoffAgent || failed[0].DeliveryStatus != "failed" {
		t.Errorf("the give-up wrote %+v, want one failed hand-off line for %s:\n%s", failed, handoffAgent, rig.harness.logs.String())
	}
	if !strings.Contains(rig.harness.logs.String(), errEarlierAttemptInProcess.Error()) {
		t.Errorf("the failed hand-off does not say it ended while the earlier attempt was in process (%q):\n%s", errEarlierAttemptInProcess, rig.harness.logs.String())
	}
	if nak := nextInProcessMessage(t, naks, "the give-up's reply"); !strings.HasPrefix(string(nak.Data), "-NAK") {
		t.Errorf("the message's reply subject read %q; want the give-up's NAK", nak.Data)
	}
	body := metricsBody(t, rig.harness)
	for _, series := range []string{`test_messages_naked 1`, `test_messages_delivered{delivery_status="failed"} 1`} {
		if !strings.Contains(body, series) {
			t.Errorf("the listener's metrics lack %s:\n%s", series, body)
		}
	}

	thaw()
	_ = testwait.Receive(t, "the earlier hand-off to return after the thaw", earlier)
}

// Two delivery exceptions of distinct events, to one recipient for one reason, are two reports.
// Each is published under the Nats-Msg-Id of its own dedupe key, which deliveryExceptionID derives
// from its event, the recipient and the reason (deliveryExceptionEnvelope, storeException), and a
// stream dedupes a publish, and refuses one as still in process (bus.ErrDuplicateInProcess), only
// by its Nats-Msg-Id, so neither is refused under the other's: the stream stores both, and neither
// listener logs a line. One report raised twice carries one id and is stored once
// (TestARepeatedDeliveryExceptionCarriesOneIDAndIsStoredOnce). A failure of the same publish, an
// exception past the server's max payload, is still logged once at ERROR as
// exceptionPublishFailedLine.
// The first row has two listeners publish their exceptions, one for each event, at once, on the
// rig's three-copy stream, one through a client of the row's own, whose publish bound and
// acknowledgement wait heldClient holds, and one through applyDeliveryOutcome on that client, and
// the stream stores both, under two ids. A window in which a publish is in process is the
// companion row's, TestAResendWhoseEarlierAttemptIsStillInProcessIsAnsweredOnceThatAttemptIsStored.
// The row waits until both publishes have returned, which is the fact that the server answered
// each; then it reads the stream's copies once, since an answered publish is stored when it is
// answered, so a lost copy fails the count. The headers it checks are those of the two publishes
// the leader's server was handed (heard). A leader change between the stream receiving a publish
// and putting it in its log drops that publish, which nothing answers, so the row notes the length
// of each member's log when it starts, and on a failure logs what each member logged after that
// mark, where nats-server's "JetStream cluster new stream leader" line names that cause. The rig's
// two bus clients wait for each request the test needs answered, their stream ensure at each
// connect among them, until the test's give-up (answeredClient), so no loaded machine ends the
// rig's setup.
func TestTwoDistinctDeliveryExceptionsAreBothStoredAndAnOversizedOneLogsOneError(t *testing.T) {
	t.Parallel()
	rig := newInProcessRig(t, answeredClient(t)...)
	const topic, recipient, reason = "notifications.team.exception-in-process", "ses_exception_in_process", "delivery_failed"
	lane := bus.ExceptionTopicPrefix + topic
	for _, row := range []struct {
		name     string
		tooLarge bool
	}{
		{"two events reported by two listeners at once", false},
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
			reported := listenerTestEnvelope(topic, "exception-in-process-"+id.New())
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
			go func() { other <- publishTestException(client, reported, reason, recipient) }()
			applied := make(chan struct{})
			go func() {
				defer close(applied)
				applyDeliveryOutcome(cfg, item, outcome)
			}()
			if err := testwait.Receive(t, "the other listener's publish of the exception", other); err != nil {
				t.Fatalf("the other listener's publish of the exception of %s: %v; want it stored", reported.EventID, err)
			}
			testwait.Receive(t, "the delivery outcome to finish applying", applied)
			msgIDs := make([]string, 0, 2)
			for _, msg := range awaitHanded(t, heard, 2) {
				var exception contracts.Envelope
				if err := json.Unmarshal(msg.Data, &exception); err != nil {
					t.Fatalf("decode the exception on %s: %v", msg.Subject, err)
				}
				if msgID, want := msg.Header.Get(natsgo.MsgIdHdr), bus.KeyedMsgID(exception, lane); msgID != want {
					t.Errorf("an exception was published under Nats-Msg-Id %q, want its own, %q", msgID, want)
				}
				msgIDs = append(msgIDs, msg.Header.Get(natsgo.MsgIdHdr))
			}
			if msgIDs[0] == "" || msgIDs[1] == "" || msgIDs[0] == msgIDs[1] {
				t.Errorf("the leader was handed the exceptions of %s and %s under Nats-Msg-Id %q and %q, want two ids, one of each event", item.EventID, reported.EventID, msgIDs[0], msgIDs[1])
			}
			if got := rig.copies(t, ctx, lane) - before; got != 2 {
				t.Fatalf("the stream stored %d copies on %s, want 2: each exception reports an event of its own", got, lane)
			}
			if text := strings.TrimSpace(logs.String()); text != "" {
				t.Fatalf("the exceptions the stream stored logged lines, want none:\n%s", text)
			}
		})
	}
}
