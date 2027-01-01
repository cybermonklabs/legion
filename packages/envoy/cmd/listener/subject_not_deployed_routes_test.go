package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/id"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

type notDeployedRig struct {
	*senderLimitRig
	js       natsgo.JetStreamContext
	received *natsgo.Subscription
	conn     *natsgo.Conn
}

func newNotDeployedRig(t *testing.T, options ...bus.ConnectOption) *notDeployedRig {
	t.Helper()
	return newNotDeployedRigReading(t, 100*time.Millisecond, options...)
}

func newNotDeployedRigReading(t *testing.T, refresh time.Duration, options ...bus.ConnectOption) *notDeployedRig {
	t.Helper()
	url := testnats.URL(t)
	client, err := bus.ConnectOwningStream([]string{url}, append([]bus.ConnectOption{
		bus.WithReplicas(1), answeredRequests(t), startGuardAtGiveUp(t), bus.WithStreamSubjectsRefresh(refresh),
		bus.WithClock(heldToTheGiveUp(t)), bus.WithPublishAcknowledgementClock(heldToTheGiveUp(t)),
	}, options...)...)
	if err != nil {
		t.Fatalf("connect the listener: %v", err)
	}
	t.Cleanup(client.Close)
	rig := &notDeployedRig{senderLimitRig: newSenderLimitRigOn(t, client, url)}
	rig.deps.clock = heldToTheGiveUp(t)
	rig.limit(1, 1)
	rig.conn = testnats.Connect(t, url)
	t.Cleanup(rig.conn.Close)
	if rig.js, err = rig.conn.JetStream(testnats.MaxWait(t)); err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	return rig
}

func (rig *notDeployedRig) narrow(t *testing.T, topic string) natsgo.StreamConfig {
	t.Helper()
	original := bustest.NarrowStream(t, rig.js, nil)
	awaitDeployedCapture(t, rig.harness.client, topic, false)
	return original
}

func (rig *notDeployedRig) restore(t *testing.T, original natsgo.StreamConfig, topic string) {
	t.Helper()
	bustest.RestoreStream(t, rig.js, original)
	awaitDeployedCapture(t, rig.harness.client, topic, true)
}

func awaitDeployedCapture(t *testing.T, client *bus.Client, topic string, captures bool) {
	t.Helper()
	testwait.Eventually(t, fmt.Sprintf("the listener's client to read a deployed list where %s is captured=%t", topic, captures), func() bool {
		return client.DeployedStreamCaptures(topic) == captures
	})
}

func (rig *notDeployedRig) narrowKeptLane(t *testing.T, role string) (string, natsgo.StreamConfig) {
	t.Helper()
	kept := bus.KeptRoleSubject(role)
	original := bustest.NarrowStream(t, rig.js, func(subject string) bool { return !bus.SubjectContains(subject, kept) })
	awaitDeployedCapture(t, rig.harness.client, kept, false)
	if !rig.harness.client.DeployedStreamCaptures(bus.LegionWakeTopic) {
		t.Fatalf("the narrowed stream does not capture %s, so a wake the refused send raised would be refused too and the checks below could not see it", bus.LegionWakeTopic)
	}
	return kept, original
}

func (rig *notDeployedRig) narrowKeptLaneUnread(t *testing.T, role string) string {
	t.Helper()
	kept := bus.KeptRoleSubject(role)
	bustest.NarrowStream(t, rig.js, func(subject string) bool { return !bus.SubjectContains(subject, kept) })
	info, err := rig.js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("read the narrowed stream: %v", err)
	}
	if !slices.ContainsFunc(info.Config.Subjects, func(subject string) bool { return bus.SubjectContains(subject, bus.LegionWakeTopic) }) {
		t.Fatalf("the narrowed stream's subjects %v do not capture %s, so the wake the send raises would not be stored", info.Config.Subjects, bus.LegionWakeTopic)
	}
	if !rig.harness.client.DeployedStreamCaptures(kept) {
		t.Fatalf("UNKNOWN: the listener's client read the narrowed stream before the send, so a read made for the keep would confirm the narrowing")
	}
	return kept
}

func (rig *notDeployedRig) requireKeptOnce(t *testing.T, what string, a limitedAnswer, sender, role string) {
	t.Helper()
	a.requireStatus(t, what, http.StatusAccepted)
	if !a.Kept {
		t.Fatalf("%s: body %s, want kept", what, a.raw)
	}
	a.requireNamed(t, what, sender)
	rig.requireStoredOnce(t, bus.KeptRoleSubject(role))
	awaitWake(t, rig.wakes, wakeKindRole, role)
}

func (rig *notDeployedRig) subscribe(t *testing.T) uint64 {
	t.Helper()
	received, err := rig.conn.SubscribeSync(bus.NotificationTopicPrefix + ">")
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	t.Cleanup(func() { _ = received.Unsubscribe() })
	if err := rig.conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the subscription: %v", err)
	}
	rig.received = received
	return rig.lastSeq(t)
}

func (rig *notDeployedRig) lastSeq(t *testing.T) uint64 {
	t.Helper()
	info, err := rig.js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	return info.State.LastSeq
}

func (rig *notDeployedRig) requireNothingSent(t *testing.T, baseline uint64) {
	t.Helper()
	awaitNoWakeInFlight(t, rig.deps.wakes)
	markers := map[string]string{}
	for _, sender := range []struct {
		name string
		conn *natsgo.Conn
	}{
		{"the listener's connection", rig.harness.client.Connection()},
		{"the wake reporter's connection", rig.deps.wakes.client.Connection()},
	} {
		marker := bus.NotificationTopicPrefix + "not-deployed-marker." + id.New()
		if bus.StreamCaptures(marker) || rig.harness.client.DeployedStreamCaptures(marker) {
			t.Fatalf("a stream captures the marker %s, so its publish would move the stream's last sequence", marker)
		}
		if err := sender.conn.Publish(marker, nil); err != nil {
			t.Fatalf("publish the marker %s over %s: %v", marker, sender.name, err)
		}
		markers[marker] = sender.name
	}
	for len(markers) > 0 {
		msg, err := rig.received.NextMsgWithContext(testwait.Context(t))
		if err != nil {
			t.Fatalf("read the subscriber up to the markers %v: %v", markers, err)
		}
		if _, isMarker := markers[msg.Subject]; !isMarker {
			t.Fatalf("the subscriber was handed %s (reply %q) before the markers %v; a refused message sends nothing", msg.Subject, msg.Reply, markers)
		}
		delete(markers, msg.Subject)
	}
	if after := rig.lastSeq(t); after != baseline {
		t.Fatalf("the stream's last sequence moved from %d to %d; a refused message stores nothing", baseline, after)
	}
}

func (rig *notDeployedRig) requireStoredOnce(t *testing.T, topic string) {
	t.Helper()
	info, err := rig.js.StreamInfo(bus.Stream, &natsgo.StreamInfoRequest{SubjectsFilter: topic})
	if err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	if got := info.State.Subjects[topic]; got != 1 {
		t.Fatalf("the stream holds %d messages on %s, want 1", got, topic)
	}
}

func requireNotDeployedAnswer(t *testing.T, what string, a limitedAnswer, topic string) {
	t.Helper()
	a.requireStatus(t, what, http.StatusServiceUnavailable)
	if a.retryAfter != "1" {
		t.Fatalf("%s: Retry-After %q, want 1", what, a.retryAfter)
	}
	if !strings.HasPrefix(a.Error, contracts.MessageNotSentPrefix+": ") || !strings.Contains(a.Error, bus.ErrSubjectNotDeployed.Error()) || !strings.Contains(a.Error, topic) {
		t.Fatalf("%s: error %q, want it to open with %q and hold %q and %s", what, a.Error, contracts.MessageNotSentPrefix+": ", bus.ErrSubjectNotDeployed, topic)
	}
	var refusal listenerwire.APIError
	if err := json.Unmarshal([]byte(a.raw), &refusal); err != nil || refusal.Code != listenerwire.CodeNotSent {
		t.Fatalf("%s: answer %s (%v), want code %q: nothing stored it, so it is no %s answer", what, a.raw, err, listenerwire.CodeNotSent, listenerwire.CodeMaybeStored)
	}
	a.requireOutcome(t, what, outcomeSubjectNotDeployed)
	if a.line["status"] != float64(http.StatusServiceUnavailable) {
		t.Fatalf("%s: the line's status is %v, want 503; line %v", what, a.line["status"], a.line)
	}
}

func TestASendWhileTheDeployedStreamLacksTheAgentSubjectAnswers503AndStoresNothing(t *testing.T) {
	t.Parallel()
	const (
		target = "ses_not_deployed_target"
		sender = "ses_not_deployed_sender"
	)
	agent := contracts.LegacyAgentSubject(target)
	rig := newNotDeployedRig(t)
	rig.live(t, target, nil)
	original := rig.narrow(t, agent)
	baseline := rig.subscribe(t)

	requireNotDeployedAnswer(t, "a send while the stream lacks the agent subject", rig.sendFrom(t, sender, target, nil), agent)

	rig.requireNothingSent(t, baseline)

	rig.restore(t, original, agent)
	rig.sendFrom(t, sender, target, nil).requireStatus(t, "the same send after the restore", http.StatusOK)
	rig.requireStoredOnce(t, agent)
}

func TestASendToAStoppedSessionWhileTheDeployedStreamLacksItsSubjectCostsNothing(t *testing.T) {
	t.Parallel()
	const (
		target = "ses_not_deployed_stopped"
		sender = "ses_not_deployed_stopped_sender"
	)
	agent := contracts.LegacyAgentSubject(target)
	rig := newNotDeployedRig(t)
	rig.recorded(t, target, nil)
	original := bustest.NarrowStream(t, rig.js, func(subject string) bool { return bus.SubjectContains(subject, bus.LegionWakeTopic) })
	awaitDeployedCapture(t, rig.harness.client, agent, false)
	if !rig.harness.client.DeployedStreamCaptures(bus.LegionWakeTopic) {
		t.Fatalf("the narrowed stream does not capture %s, so a wake would be refused and the check below could not see one", bus.LegionWakeTopic)
	}

	requireNotDeployedAnswer(t, "a send to a stopped session while the stream lacks its agent subject", rig.sendFrom(t, sender, target, nil), agent)
	requireNoWake(t, rig.deps.wakes, rig.wakes, wakeKindAgent, target)

	rig.restore(t, original, agent)
	rig.sendFrom(t, sender, target, nil).requireStatus(t, "the same send after the restore", http.StatusOK)
	rig.requireStoredOnce(t, agent)
	awaitWake(t, rig.wakes, wakeKindAgent, target)
}

func TestASendToAStoppedLegionAgentWhileTheDeployedStreamLacksTheHandoffSubjectAnswers503AndStoresNothing(t *testing.T) {
	t.Parallel()
	const (
		agent  = "ses_not_deployed_handoff"
		sender = "ses_not_deployed_handoff_sender"
		what   = "a send to a stopped Legion agent while the stream lacks the hand-off subject"
	)
	handoff := listenerwire.LegionHandoffSubject("infra", agent)
	rig := newNotDeployedRig(t)
	withLegionAgent(t, rig.deps, legionAgentEntry(agent, "INFRA-204", "implementer"), handoffRegistryOptions(t)...)
	rig.deps.handoff.clock = heldToTheGiveUp(t)
	original := bustest.NarrowStream(t, rig.js, func(subject string) bool { return !bus.SubjectContains(subject, handoff) })
	awaitDeployedCapture(t, rig.harness.client, handoff, false)
	if own := contracts.LegacyAgentSubject(agent); !rig.harness.client.DeployedStreamCaptures(own) {
		t.Fatalf("the narrowed stream does not capture %s, so the refusal below could be the send's own subject's and not the hand-off's", own)
	}
	baseline := rig.subscribe(t)

	refused := rig.sendFrom(t, sender, agent, nil)
	requireNotDeployedAnswer(t, what, refused, handoff)
	refused.requireUnnamed(t, what)
	rig.requireNothingSent(t, baseline)
	if count, data := handoffs(t, rig.harness.client, agent); count != 0 {
		t.Fatalf("%s: the stream holds %d hand-offs for %s, want none; the last: %s", what, count, agent, data)
	}

	rig.restore(t, original, handoff)
	const again = "the same send after the restore"
	handed := rig.sendFrom(t, sender, agent, nil)
	handed.requireStatus(t, again, http.StatusOK)
	var answer listenerwire.SendResponse
	if err := json.Unmarshal([]byte(handed.raw), &answer); err != nil || answer.Recipient != agent || answer.RecipientState != session.Gone {
		t.Fatalf("%s: body %s (%v), want it handed off to %s with recipient_state %s", again, handed.raw, err, agent, session.Gone)
	}
	handed.requireNamed(t, again, sender)
	if count, data := handoffs(t, rig.harness.client, agent); count != 1 {
		t.Fatalf("%s: the stream holds %d hand-offs for %s, want 1; the last: %s", again, count, agent, data)
	}
}

// A keyed send to a stopped Legion agent whose project answers, while a narrowing has taken the
// agent's own subject from the deployed stream and left the hand-off subject, is handed off, as an
// unkeyed one is: the hand-off takes precedence over the not-sent 503 of the agent subject, and the
// key's lookup, published on the agent subject's exception lane, which the narrowing left, answers
// whatever subject the narrowing took. A second send under the same key, from a second sender since
// this rig lets each sender one message a minute, is answered that hand-off as a duplicate, with
// the stream still holding the one hand-off.
func TestAKeyedSendToAStoppedLegionAgentWhileTheDeployedStreamLacksItsAgentSubjectIsHandedOff(t *testing.T) {
	t.Parallel()
	const agent = "ses_not_deployed_keyed_handoff"
	own := contracts.LegacyAgentSubject(agent)
	rig := newNotDeployedRig(t)
	withLegionAgent(t, rig.deps, legionAgentEntry(agent, "INFRA-209", "implementer"), handoffRegistryOptions(t)...)
	rig.deps.handoff.clock = heldToTheGiveUp(t)
	bustest.NarrowStream(t, rig.js, func(subject string) bool { return !bus.SubjectContains(subject, own) })
	awaitDeployedCapture(t, rig.harness.client, own, false)
	if handoff := listenerwire.LegionHandoffSubject("infra", agent); !rig.harness.client.DeployedStreamCaptures(handoff) {
		t.Fatalf("the narrowed stream does not capture %s, so the hand-off would be refused too", handoff)
	}
	key := map[string]any{"idempotency_key": "keyed-handoff-while-narrowed"}
	for i, sender := range []string{"ses_not_deployed_keyed_handoff_sender", "ses_not_deployed_keyed_handoff_repeater"} {
		attempt := []string{"the first send", "the second send under the key"}[i]
		handed := rig.sendFrom(t, sender, agent, key)
		handed.requireStatus(t, attempt, http.StatusOK)
		var answer listenerwire.SendResponse
		if err := json.Unmarshal([]byte(handed.raw), &answer); err != nil || answer.Recipient != agent || answer.RecipientState != session.Gone {
			t.Fatalf("%s: body %s (%v), want it handed off to %s with recipient_state %s", attempt, handed.raw, err, agent, session.Gone)
		}
		if i == 1 && !answer.Duplicate {
			t.Errorf("%s answers %s, want the first hand-off as a duplicate", attempt, handed.raw)
		}
		if count, data := handoffs(t, rig.harness.client, agent); count != 1 {
			t.Fatalf("%s: the stream holds %d hand-offs for %s, want 1; the last: %s", attempt, count, agent, data)
		}
	}
}

func TestARoleSendKeptWhileTheDeployedStreamLacksTheKeptLaneAnswers503AndStoresNothing(t *testing.T) {
	t.Parallel()
	const (
		sender = "ses_not_deployed_kept_sender"
		role   = "not-deployed-kept"
		what   = "a role send kept while the stream lacks the role's kept lane"
	)
	rig := newNotDeployedRig(t)
	rig.deps.delivery.clock = heldToTheGiveUp(t)
	kept, original := rig.narrowKeptLane(t, role)
	baseline := rig.subscribe(t)

	refused := rig.publishFrom(t, sender, contracts.RoleTopicPrefix+role, nil)
	requireNotDeployedAnswer(t, what, refused, kept)
	refused.requireUnnamed(t, what)
	rig.requireNothingSent(t, baseline)

	rig.restore(t, original, kept)
	rig.requireKeptOnce(t, "the same send after the restore", rig.publishFrom(t, sender, contracts.RoleTopicPrefix+role, nil), sender, role)
}

const notDeployedDispatchPrincipal = "system:serviceaccount:dispatch:dispatch"

func markedSendFrom(t *testing.T, rig *senderLimitRig, sender, target, role string) limitedAnswer {
	t.Helper()
	request := postJSON("/v1/messages/send", messageJSON(t, map[string]any{
		"target_session": target, "source_session": sender, "message": countedMessage, "role": role,
	}, nil))
	request = request.WithContext(withVerifiedPrincipal(request.Context(), notDeployedDispatchPrincipal))
	return serveLimited(t, rig.mux, rig.harness.logs.String, request)
}

func TestARoleMarkedSendKeptWhileTheDeployedStreamLacksTheKeptLaneAnswers503AndStoresNothing(t *testing.T) {
	t.Parallel()
	const (
		sender = "ses_not_deployed_marked_sender"
		target = "ses_not_deployed_marked_target"
		role   = "not-deployed-marked"
		what   = "a role-marked send kept while the stream lacks the role's kept lane"
	)
	rig := newNotDeployedRig(t)
	rig.deps.delivery.clock = heldToTheGiveUp(t)
	useDispatchPrincipal(rig.deps, notDeployedDispatchPrincipal)
	rig.live(t, target, nil)
	kept, original := rig.narrowKeptLane(t, role)
	baseline := rig.subscribe(t)

	refused := markedSendFrom(t, rig.senderLimitRig, sender, target, role)
	requireNotDeployedAnswer(t, what, refused, kept)
	refused.requireUnnamed(t, what)
	rig.requireNothingSent(t, baseline)

	rig.restore(t, original, kept)
	rig.requireKeptOnce(t, "the same send after the restore", markedSendFrom(t, rig.senderLimitRig, sender, target, role), sender, role)
}

func TestAKeepTheBusRefusesAfterTheWakeAnswers503AndCostsNothing(t *testing.T) {
	t.Parallel()
	for _, path := range []struct {
		name string
		send func(t *testing.T, rig *senderLimitRig, sender, role string) limitedAnswer
	}{
		{"the role publish's keep", func(t *testing.T, rig *senderLimitRig, sender, role string) limitedAnswer {
			return rig.publishFrom(t, sender, contracts.RoleTopicPrefix+role, nil)
		}},
		{"a role-marked send's keep", func(t *testing.T, rig *senderLimitRig, sender, role string) limitedAnswer {
			const target = "ses_not_deployed_late_target"
			useDispatchPrincipal(rig.deps, notDeployedDispatchPrincipal)
			rig.live(t, target, nil)
			return markedSendFrom(t, rig, sender, target, role)
		}},
	} {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			const (
				sender = "ses_not_deployed_late_sender"
				role   = "not-deployed-late"
			)
			kept := bus.KeptRoleSubject(role)
			rig := newSenderLimitRig(t, startGuardAtGiveUp(t), bus.WithClock(heldToTheGiveUp(t)), bus.WithPublishAcknowledgementClock(heldToTheGiveUp(t)))
			rig.deps.clock = heldToTheGiveUp(t)
			rig.deps.delivery.clock = heldToTheGiveUp(t)
			rig.limit(1, 1)
			delivery := *rig.deps.delivery
			publishes := 0
			delivery.keepPublish = func(context.Context, string, contracts.Envelope, string, bus.Keep) (bus.StoredAck, error) {
				publishes++
				return bus.StoredAck{}, fmt.Errorf("%w (stream %s, topic %s)", bus.ErrSubjectNotDeployed, bus.Stream, kept)
			}
			rig.deps.delivery = &delivery
			what := path.name + " that the bus refused after the wake"

			refused := path.send(t, rig, sender, role)
			requireNotDeployedAnswer(t, what, refused, kept)
			refused.requireUnnamed(t, what)
			if publishes != 1 {
				t.Fatalf("%s: the keep published %d times, want once", what, publishes)
			}
			awaitWake(t, rig.wakes, wakeKindRole, role)
			assertNothingKept(t, rig.harness.client, role)
			rig.requireCount(t, sender, true)
		})
	}
}

func TestAKeepNoJetStreamAnswersDuringANarrowingNoFreshReadConfirmsAnswers503AndCostsNothing(t *testing.T) {
	t.Parallel()
	for _, path := range []struct {
		name string
		send func(t *testing.T, rig *senderLimitRig, sender, role string) limitedAnswer
	}{
		{"the role publish's keep", func(t *testing.T, rig *senderLimitRig, sender, role string) limitedAnswer {
			return rig.publishFrom(t, sender, contracts.RoleTopicPrefix+role, nil)
		}},
		{"a role-marked send's keep", func(t *testing.T, rig *senderLimitRig, sender, role string) limitedAnswer {
			const target = "ses_kept_unanswered_target"
			useDispatchPrincipal(rig.deps, notDeployedDispatchPrincipal)
			rig.live(t, target, nil)
			return markedSendFrom(t, rig, sender, target, role)
		}},
	} {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			const (
				sender = "ses_kept_unanswered_sender"
				role   = "kept-unanswered"
			)
			what := path.name + " that no JetStream answered"
			rig := newNotDeployedRigReading(t, time.Hour)
			rig.deps.delivery.clock = heldToTheGiveUp(t)
			kept := rig.narrowKeptLaneUnread(t, role)
			exceptions := exceptionProbe(t, rig.harness.client)

			answer := path.send(t, rig.senderLimitRig, sender, role)
			if !rig.harness.client.DeployedStreamCaptures(kept) {
				t.Fatalf("UNKNOWN: the listener's client read the narrowed stream during the send (answer %d %s), so a read may have confirmed the narrowing", answer.status, answer.raw)
			}
			answer.requireStatus(t, what, http.StatusServiceUnavailable)
			if answer.retryAfter != "1" {
				t.Fatalf("%s: Retry-After %q, want 1", what, answer.retryAfter)
			}
			if !strings.HasPrefix(answer.Error, busUnansweredPrefix+": ") || !strings.Contains(answer.Error, natsgo.ErrNoStreamResponse.Error()) || strings.Contains(answer.Error, bus.ErrSubjectNotDeployed.Error()) {
				t.Fatalf("%s: error %q, want it to open with %q and hold %q, and not %q: no read confirmed that the stream does not capture %s",
					what, answer.Error, busUnansweredPrefix+": ", natsgo.ErrNoStreamResponse, bus.ErrSubjectNotDeployed, kept)
			}
			var refusal listenerwire.APIError
			if err := json.Unmarshal([]byte(answer.raw), &refusal); err != nil || refusal.Code != listenerwire.CodeBusUnanswered {
				t.Fatalf("%s: answer %s (%v), want code %q: a keep no JetStream answered stored nothing, so it is no %s answer",
					what, answer.raw, err, listenerwire.CodeBusUnanswered, listenerwire.CodeMaybeStored)
			}
			answer.requireOutcome(t, what, outcomeBusUnavailable)
			answer.requireUnnamed(t, what)
			awaitWake(t, rig.wakes, wakeKindRole, role)
			assertNothingKept(t, rig.harness.client, role)
			noException(t, exceptions)
			rig.requireCount(t, sender, true)
		})
	}
}

func TestAPublishWhileTheDeployedStreamLacksATeamTopicAnswers503AndStoresNothing(t *testing.T) {
	t.Parallel()
	const (
		topic  = "notifications.team.t"
		adhoc  = "notifications.lxspec.probe"
		sender = "ses_not_deployed_publisher"
	)
	rig := newNotDeployedRig(t)
	original := rig.narrow(t, topic)
	baseline := rig.subscribe(t)

	requireNotDeployedAnswer(t, "a publish while the stream lacks the team topic", rig.publishFrom(t, sender, topic, nil), topic)
	rig.requireNothingSent(t, baseline)

	adhocAnswer := rig.publishFrom(t, sender, adhoc, nil)
	adhocAnswer.requireStatus(t, "a publish to a topic no stream captures", http.StatusBadRequest)
	if !strings.HasPrefix(adhocAnswer.Error, "no stream subject captures "+adhoc) {
		t.Fatalf("a publish to a topic no stream captures: error %q, want it to open with %q", adhocAnswer.Error, "no stream subject captures "+adhoc)
	}
	if adhocAnswer.retryAfter != "" {
		t.Fatalf("a publish to a topic no stream captures: Retry-After %q, want none", adhocAnswer.retryAfter)
	}

	rig.restore(t, original, topic)
	rig.publishFrom(t, sender, topic, nil).requireStatus(t, "the same publish after the restore", http.StatusOK)
	rig.requireStoredOnce(t, topic)
}

// If this test fails because it is brittle, delete it.
func TestARoleSendWhileTheDeployedStreamLacksItsHoldersAgentSubjectAnswers504AndCostsOne(t *testing.T) {
	t.Parallel()
	const (
		sender       = "ses_not_deployed_role_sender"
		windowSender = "ses_not_deployed_role_window_sender"
		holder       = "ses_not_deployed_role_holder"
		role         = "not-deployed-role"
		what         = "a role send while the stream lacks its holder's agent subject"
	)
	agent := contracts.LegacyAgentSubject(holder)
	rig := newNotDeployedRig(t)
	claimRoleFor(t, rig.deps.registry, rig.deps.sessions, holder, role, nil)
	original := rig.narrow(t, agent)
	baseline := rig.lastSeq(t)
	endsWithTheRow := func(request *http.Request) *http.Request {
		ctx, cancel := context.WithCancel(request.Context())
		t.Cleanup(cancel)
		return request.WithContext(ctx)
	}

	routes := clocktest.New(time.Unix(0, 0))
	rig.deps.clock = routes
	var answered atomic.Int64
	rig.interceptForwards(func(_ int, forward func() (func() (bus.StoredAck, error), error)) (func() (bus.StoredAck, error), error) {
		wait, err := forward()
		if err != nil {
			answered.Add(1)
			return nil, err
		}
		return func() (bus.StoredAck, error) {
			ack, err := wait()
			answered.Add(1)
			return ack, err
		}, nil
	})
	pending := rig.start(endsWithTheRow(rig.publishRequestFrom(t, sender, contracts.RoleTopicPrefix+role, nil)))
	awaitAnswered := func(condition string, want int64) {
		t.Helper()
		testwait.Until(t, condition, func() (int64, bool) {
			pending.requireUnanswered(t, "its window ended")
			n := answered.Load()
			return n, n >= want
		})
	}
	awaitAnswered("the send's first forward to be answered", 1)
	routes.Advance(publishDeliveryWindow - time.Nanosecond)
	more := int64(publishDeliveryWindow / publishRetryPause)
	awaitAnswered(fmt.Sprintf("%d more forwards to be answered a nanosecond before the window's end", more), answered.Load()+more)
	routes.Advance(time.Nanosecond)
	answer := pending.answer(t)
	answer.requireStatus(t, what, http.StatusGatewayTimeout)
	if answer.Reason != string(sendDeliveryFailed) || answer.Holder != holder {
		t.Fatalf("%s: body %s, want reason %s naming holder %s", what, answer.raw, sendDeliveryFailed, holder)
	}
	answer.requireOutcome(t, what, outcomeDeliveryFailed)
	if answer.line["status"] != float64(http.StatusGatewayTimeout) {
		t.Fatalf("%s: the line's status is %v, want 504; line %v", what, answer.line["status"], answer.line)
	}
	answer.requireNamed(t, what, sender)

	rig.deps.clock = clock.Real()
	started := time.Now()
	ended := rig.start(endsWithTheRow(rig.publishRequestFrom(t, windowSender, contracts.RoleTopicPrefix+role, nil))).answer(t)
	if elapsed := time.Since(started); elapsed < publishDeliveryWindow {
		t.Fatalf("%s, on the real clock: answered after %s, want the %s window to have ended first; status %d, body %s", what, elapsed, publishDeliveryWindow, ended.status, ended.raw)
	}
	var refusal struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal([]byte(ended.raw), &refusal)
	deliveryFailed := ended.status == http.StatusGatewayTimeout && ended.Reason == string(sendDeliveryFailed)
	maybeStored := ended.status == http.StatusServiceUnavailable && refusal.Code == listenerwire.CodeMaybeStored
	if !deliveryFailed && !maybeStored {
		t.Fatalf("%s, on the real clock: status %d, body %s, want the 504 %s or the 503 %s", what, ended.status, ended.raw, sendDeliveryFailed, listenerwire.CodeMaybeStored)
	}

	if got := rig.storedOn(t, agent); got != 0 {
		t.Fatalf("%s: the stream holds %d messages on %s, want none", what, got, agent)
	}
	if after := rig.lastSeq(t); after != baseline {
		t.Fatalf("%s: the stream's last sequence moved from %d to %d, want no message stored", what, baseline, after)
	}

	rig.restore(t, original, agent)
	if got := rig.storedOn(t, agent); got != 0 {
		t.Fatalf("after the restore the stream holds %d messages on %s, want none", got, agent)
	}
	rig.requireCount(t, sender, false)
}

func TestAPublishTheHeldSubjectsWouldRefuseIsStoredOnceAFreshReadCapturesItsTopic(t *testing.T) {
	t.Parallel()
	const (
		topic  = "notifications.team.fresh"
		adhoc  = "notifications.lxspec.fresh-read"
		sender = "ses_fresh_read_publisher"
	)
	rig := newNotDeployedRigReading(t, time.Hour)
	client := rig.harness.client
	original := bustest.NarrowStream(t, rig.js, nil)
	if !client.AskDeployedSubjects().Uncaptured(t.Context(), adhoc) {
		t.Fatalf("UNKNOWN: the read made for %s found it captured; the client must hold the narrowed list", adhoc)
	}
	if client.DeployedStreamCaptures(topic) {
		t.Fatalf("UNKNOWN: the client's list captures %s after the read of the narrowed stream", topic)
	}
	bustest.RestoreStream(t, rig.js, original)
	if client.DeployedStreamCaptures(topic) {
		t.Fatalf("UNKNOWN: the client read the restored stream before the publish, so the publish judges nothing stale")
	}

	rig.publishFrom(t, sender, topic, nil).requireStatus(t, "a publish the client's held list does not capture", http.StatusOK)
	rig.requireStoredOnce(t, topic)
}

func TestAKeyedSendWhoseLookupLaneIsUncapturedFallsBackAndWarnsOncePerLane(t *testing.T) {
	t.Parallel()
	const agent = "ses_keyed_lookup_lane_uncaptured"
	rig := newNotDeployedRig(t)
	rig.limit(4, 2)
	withLegionAgent(t, rig.deps, legionAgentEntry(agent, "INFRA-210", "implementer"), handoffRegistryOptions(t)...)
	rig.deps.handoff.clock = heldToTheGiveUp(t)
	rig.deps.lookupLaneWarnings = &lookupLaneWarnings{}
	lane := narrowAwayLookupLane(t, rig.harness.client, contracts.LegacyAgentSubject(agent))
	key := map[string]any{"idempotency_key": "keyed-uncaptured-lookup-lane"}
	for i, attempt := range []string{"the first send", "its repeat"} {
		handed := rig.sendFrom(t, "ses_keyed_lookup_lane_sender", agent, key)
		handed.requireStatus(t, attempt, http.StatusOK)
		var answer listenerwire.SendResponse
		if err := json.Unmarshal([]byte(handed.raw), &answer); err != nil || answer.Recipient != agent || answer.RecipientState != session.Gone {
			t.Fatalf("%s: body %s (%v), want the hand-off to %s", attempt, handed.raw, err, agent)
		}
		if answer.Duplicate != (i == 1) {
			t.Errorf("%s: duplicate %t, want %t", attempt, answer.Duplicate, i == 1)
		}
		if count, data := handoffs(t, rig.harness.client, agent); count != 1 {
			t.Fatalf("%s: the stream holds %d hand-offs, want one; the last: %s", attempt, count, data)
		}
	}
	if held := rig.storedOn(t, contracts.LegacyAgentSubject(agent)); held != 0 {
		t.Errorf("the stream holds %d session copies, want none", held)
	}
	logs := rig.harness.logs.String()
	warnings := linesIn(logs, "listener skipped a keyed send lookup because the deployed stream does not capture its lane",
		map[string]any{"lane": lane, "level": "WARN"})
	if len(warnings) != 1 {
		t.Fatalf("two sends on uncaptured lookup lane %s logged %d warnings, want exactly one:\n%s", lane, len(warnings), logs)
	}
}
