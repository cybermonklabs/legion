//go:build odatrace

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

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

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

//nolint:paralleltest // it installs the server's forced-order hook (testnats.Hook), a process-wide CompareAndSwap that refuses a second test hooking the server at once, and holds each row's first publish at every member's store of it (testnats.Cluster.HoldStores).
func TestForcedOrderAResendWhoseEarlierAttemptIsStillInProcessIsAnsweredOnceThatAttemptIsStored(t *testing.T) {
	rig := newInProcessRig(t, testnats.StartClusterOnMemoryFilesystem(t, 3))
	hooks := testnats.Hook(t)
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
			release := rig.cluster.HoldStores(t, hooks, bus.Stream, path.subject)
			answers := []<-chan *httptest.ResponseRecorder{
				rig.attempt(t.Context(), path.route, body),
				rig.attempt(t.Context(), path.route, body),
			}
			handed := awaitHanded(t, heard, 2)
			if first, second := handed[0].Header.Get(natsgo.MsgIdHdr), handed[1].Header.Get(natsgo.MsgIdHdr); first == "" || first != second {
				t.Errorf("the leader was handed the two attempts under Nats-Msg-Id %q and %q, want one id on both", first, second)
			}
			release()
			for _, answer := range answers {
				if answer := testwait.Receive(t, "the publish attempt to answer after the release", answer); answer.Code != http.StatusOK {
					t.Errorf("an attempt was answered %d %s; want 200: its earlier attempt was still in process, and is stored", answer.Code, strings.TrimSpace(answer.Body.String()))
				}
			}
			rig.requireOneCopy(t, ctx, path.subject, before)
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

//nolint:paralleltest // it installs the server's forced-order hook (testnats.Hook), a process-wide CompareAndSwap that refuses a second test hooking the server at once, and holds the earlier forward at every member's store of it (testnats.Cluster.HoldStores).
func TestForcedOrderARoleResendWhoseFirstForwardEndsInProcessIsAnsweredByItsNextForward(t *testing.T) {
	rig := newInProcessRig(t, testnats.StartClusterOnMemoryFilesystem(t, 3))
	hooks := testnats.Hook(t)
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
	firstForwardOnClock := startRoleForward(rig.d.client, clk)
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
	release := rig.cluster.HoldStores(t, hooks, bus.Stream, path.subject)
	earlier := rig.attempt(t.Context(), path.route, body)
	awaitHanded(t, heard, 1)
	resend := rig.attempt(t.Context(), path.route, body)
	awaitHanded(t, heard, 2)
	clk.AwaitArmedAt(t, "the resend's first forward window", deadline)
	clk.Set(deadline.Add(time.Nanosecond))
	firstForward := testwait.Receive(t, "the resend's first forward to end", first)
	release()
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

//nolint:paralleltest // it installs the server's forced-order hook (testnats.Hook), a process-wide CompareAndSwap that refuses a second test hooking the server at once, and holds each row's earlier attempt at every member's store of it (testnats.Cluster.HoldStores).
func TestForcedOrderAResendWhoseEarlierAttemptIsStillInProcessWhenItsBudgetEndsIsAnsweredMaybeStored(t *testing.T) {
	rig := newInProcessRig(t, testnats.StartClusterOnMemoryFilesystem(t, 3))
	hooks := testnats.Hook(t)
	const target, holder = "ses_in_process_budget_target", "ses_in_process_budget_holder"
	if err := rig.harness.sessions.Put(target, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true}); err != nil {
		t.Fatalf("register %s: %v", target, err)
	}
	role := "in-process-budget-" + id.New()[:8]
	claimRoleFor(t, rig.harness.registry, rig.harness.sessions, holder, role, nil)
	type row struct {
		path inProcessPath
		mode string
		cost string
	}
	const everyAnswered = "its every send answered"
	const lastUnanswered = "its last send unanswered"
	var rows []row
	// The two rows of a path share its subject. Each row's release returns only once every member's
	// store of its write has passed its hold (testnats.Cluster.HoldStores), so no store of one row
	// reaches the hold the next row arms on that subject.
	for _, path := range inProcessPaths(target) {
		rows = append(rows, row{path, everyAnswered, "free"}, row{path, lastUnanswered, "charged"})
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
				relay.arm(row.path.subject+" ", 2)
			}
			release := rig.cluster.HoldStores(t, hooks, bus.Stream, row.path.subject)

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
			if relay != nil {
				testwait.Receive(t, "the resend's second publish to leave the client and meet the relay", relay.swallowed)
				expireLater()
			}
			resend := testwait.Receive(t, "the resend to answer while the earlier publish is in process", later)
			expireEarlier()
			earlier := testwait.Receive(t, "the earlier attempt to answer without an acknowledgement", first)
			release()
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
		})
	}
}

//nolint:paralleltest // it installs the server's forced-order hook (testnats.Hook), a process-wide CompareAndSwap that refuses a second test hooking the server at once, and holds the earlier hand-off at every member's store of it (testnats.Cluster.HoldStores).
func TestForcedOrderAHandoffResendWhoseEarlierAttemptIsStillInProcessIsAnsweredDuplicate(t *testing.T) {
	rig := newInProcessRig(t, testnats.StartClusterOnMemoryFilesystem(t, 3))
	hooks := testnats.Hook(t)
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
	release := rig.cluster.HoldStores(t, hooks, bus.Stream, subject)
	earlier := attempt()
	awaitHanded(t, heard, 1)
	resend := attempt()
	awaitHanded(t, heard, 1)
	release()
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

//nolint:paralleltest // it installs the server's forced-order hook (testnats.Hook), a process-wide CompareAndSwap that refuses a second test hooking the server at once, and holds the earlier hand-off at every member's store of it (testnats.Cluster.HoldStores).
func TestForcedOrderTheAgentSubjectGiveUpStopsAtItsWindowWhileItsHandoffIsStillInProcess(t *testing.T) {
	rig := newInProcessRig(t, testnats.StartClusterOnMemoryFilesystem(t, 3))
	hooks := testnats.Hook(t)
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
	message := deliveryMessage{data: carried.Data, mode: durableDelivery, msg: carried}

	rig.requireLeader(t)
	heard := rig.hear(t, subject)
	release := rig.cluster.HoldStores(t, hooks, bus.Stream, subject)
	earlier := make(chan error, 1)
	go func() {
		_, err := cfg.handoff.handOffToLegion(t.Context(), legionHandoffTarget{envelope: item, session: handoffAgent})
		earlier <- err
	}()
	awaitHanded(t, heard, 1)

	deadline := fake.Now().Add(legionHandoffGiveUpWindow)
	answered := make(chan bool, 1)
	go func() {
		offered, _ := offerAgentDeliveryToLegion(cfg, message, item, handoffAgent)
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

	release()
	_ = testwait.Receive(t, "the earlier hand-off to return after the release", earlier)
}
