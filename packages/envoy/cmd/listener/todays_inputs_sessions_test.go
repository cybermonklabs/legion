package main

import (
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

const todaysStopped = "ses_corpus_stopped"

type todaysDurable struct {
	rig      todaysCopyRig
	acks     *ackWatch
	consumer string
}

func newTodaysDurable(t *testing.T, answering bool) todaysDurable {
	t.Helper()
	rig := newTodaysCopyRig(t)
	harness := rig.harness
	ctx := testwait.Context(t)
	agents, err := legionagents.Open(t.Context(), harness.client.Conn, legionagents.WithReplicas(1))
	if err != nil {
		t.Fatalf("open the Legion agent registry: %v", err)
	}
	if _, err := agents.Put(ctx, legionagents.Entry{
		SessionID: todaysStopped, LegionProject: "infra", Issue: "INFRA-204", Role: "implementer",
		RoleToken: "legion-infra-infra-204-implementer", Title: "Legion implementer · INFRA-204",
		Harness: "omp", StartedAt: "2026-11-08T18:35:44Z",
	}); err != nil {
		t.Fatalf("record the stopped agent: %v", err)
	}
	if _, err := agents.PutProject(ctx, "infra", legionagents.Project{Answering: answering, UpdatedAt: time.Now().UTC().Format(time.RFC3339)}); err != nil {
		t.Fatalf("state that the project answers: %v", err)
	}
	cfg := harness.config
	cfg.clock = heldToTheGiveUp(t)
	cfg.handoff = &legionHandoff{client: cfg.client, registry: cfg.registry, sessions: cfg.sessions,
		agents: newLegionAgentRegistry(agents), logger: logging.NewWithWriter("test", harness.logs)}
	if _, err := harness.registry.Upsert(store.Interest{SessionID: todaysStopped, MachineID: cfg.machineID, Dir: "/legion/workspaces/infra-204"}, nil); err != nil {
		t.Fatalf("record the interest row the stopped agent left: %v", err)
	}
	acks := watchAcks(t, rig.url)
	inbox := natsgo.NewInbox()
	subscription, err := harness.client.Conn.Subscribe(inbox, jetStreamDeliveryHandler(cfg))
	if err != nil {
		t.Fatalf("subscribe the durable path's handler: %v", err)
	}
	t.Cleanup(func() { _ = subscription.Unsubscribe() })
	if err := harness.client.Conn.FlushWithContext(ctx); err != nil {
		t.Fatalf("flush the durable path's subscription: %v", err)
	}
	const consumer = "listener-corpus-durable"
	config := natsgo.ConsumerConfig{Durable: consumer, DeliverSubject: inbox}
	applyListenerConsumerPolicy(&config, []string{contracts.LegacyAgentSubject(todaysStopped), contracts.AgentTopicPrefix + "*." + todaysStopped})
	config.AckWait = time.Hour
	if _, err := harness.client.JS().AddConsumer(bus.Stream, &config); err != nil {
		t.Fatalf("create the durable %s: %v", consumer, err)
	}
	t.Cleanup(func() { _ = harness.client.JS().DeleteConsumer(bus.Stream, consumer) })
	return todaysDurable{rig: rig, acks: acks, consumer: consumer}
}

func (d todaysDurable) answer(t *testing.T, in *todaysInput, what string, seq uint64) {
	t.Helper()
	in.add("the durable path answered %s %s", what, d.acks.answer(t, d.consumer, seq, 1).answer)
}

//nolint:paralleltest // the case cap counts its subtests' waits for parallel slots, so its inputs run beside no other test's
func TestTodaysInputsDurableWakeAndHandoff(t *testing.T) {
	small := func(answering bool, subject func() string) func(t *testing.T, in *todaysInput) {
		return func(t *testing.T, in *todaysInput) {
			d := newTodaysDurable(t, answering)
			topic := subject()
			seq := d.rig.store(t, topic, in.envelopeOn(topic, "the input"), "", bus.Keep{})
			d.answer(t, in, "the input", seq)
			d.rig.record(t, in)
		}
	}
	legacy := func() string { return contracts.LegacyAgentSubject(todaysStopped) }
	cases := []todaysCase{
		{"an agent message to a stopped Legion agent whose project answers", small(true, legacy)},
		{"an agent message on the stopped agent's agent subject of its project", small(true, func() string { return contracts.AgentSubject("INFRA", todaysStopped) })},
		{"an agent message to a stopped Legion agent whose project does not answer", small(false, legacy)},
	}
	for _, size := range todaysSizes {
		cases = append(cases, todaysCase{"an agent message to the stopped agent at " + size.name, func(t *testing.T, in *todaysInput) {
			d := newTodaysDurable(t, true)
			agent := legacy()
			calibration := in.envelopeOn(agent, "the calibration")
			calibration.Payload = strings.Repeat("x", todaysCalibration)
			d.answer(t, in, "the calibration", d.rig.store(t, agent, calibration, "", bus.Keep{}))
			handed, err := d.rig.harness.client.LastStoredMessage(testwait.Context(t), listenerwire.LegionHandoffSubject("infra", todaysStopped))
			if err != nil {
				t.Fatalf("read the calibration's hand-off: %v", err)
			}
			wrapper := todaysStoredBytes(handed) - len(todaysMarshal(t, calibration))
			input := sized(t, in.envelopeOn(agent, "the input"), size.target(todaysCap), func(item contracts.Envelope) int {
				if size.path {
					return len(todaysMarshal(t, item)) + wrapper
				}
				return len(todaysMarshal(t, item))
			})
			d.answer(t, in, "the input", d.rig.store(t, agent, input, "", bus.Keep{}))
			next := in.envelopeOn(agent, "the next message")
			d.answer(t, in, "the next message", d.rig.store(t, agent, next, "", bus.Keep{}))
			d.rig.record(t, in)
		}})
	}
	runTodaysInputs(t, "5", cases)
}

//nolint:paralleltest // the case cap counts its subtests' waits for parallel slots, so its inputs run beside no other test's
func TestTodaysInputsConsumerFilters(t *testing.T) {
	const session = "ses_corpus_follower"
	battery := []string{
		contracts.LegacyAgentSubject(session),
		contracts.AgentSubject("A", session),
		contracts.LegacyAgentSubject("ses_corpus_other"),
		contracts.AgentSubject("A", "ses_corpus_other"),
		"notifications.dispatch.issue.A.A-1.comment.created",
		"notifications.dispatch.issue.B.B-1.comment.created",
		"notifications.dispatch.issue.C.C-1.issue.updated",
		"notifications.dispatch.document.A.spec.artifact.updated",
		"notifications.team.deploy",
		"notifications.team.other",
		"notifications.github.acme.widgets.pull_request.opened",
		"notifications.github.acme.other.push",
	}
	follows := func(topics ...string) func(t *testing.T, in *todaysInput) {
		return func(t *testing.T, in *todaysInput) {
			rig := newRelayRig(t)
			standIn := startSessionStandIn(t, rig.url, session, answerDone)
			rig.subscribe(t, consumerRegistration(session, "epoch-1", topics...))
			(&outcomeRig{relayRig: rig}).awaitStarted(t, session)
			for _, subject := range battery {
				if _, err := rig.harness.client.JS().Publish(subject, todaysMarshal(t, in.envelopeOn(subject, "on "+subject))); err != nil {
					in.add("the stream refused a message on %s: %s", subject, in.text(err.Error()))
				}
			}
			own := contracts.LegacyAgentSubject(session)
			marker := in.envelopeOn(own, "the marker")
			ack, err := rig.harness.client.JS().Publish(own, todaysMarshal(t, marker))
			if err != nil {
				t.Fatalf("store the marker: %v", err)
			}
			end := todaysEnd(t)
			for {
				frame, ok := todaysFrame(t, in, standIn, session, end)
				if !ok {
					return
				}
				in.frame("frame", frame, true)
				if frame.item.EventID == marker.EventID {
					break
				}
			}
			awaitAcked(t, rig.consumers, session, ack.Sequence)
		}
	}
	runTodaysInputs(t, "16", []todaysCase{
		{"no follow", follows()},
		{"a follow of one project's issues and a team topic", follows("notifications.dispatch.issue.A.>", "notifications.team.deploy")},
		{"a follow pair of two projects' issues", follows("notifications.dispatch.issue.A.>", "notifications.dispatch.issue.B.>")},
		{"a follow of every Dispatch subject beside one project's issues", follows("notifications.dispatch.>", "notifications.dispatch.issue.A.>")},
		{"a follow of one repository and one project's issues", follows("notifications.github.acme.widgets.>", "notifications.dispatch.issue.A.>")},
		{"a follow of every project's issue comments", follows("notifications.dispatch.issue.*.*.comment.created")},
	})
}

//nolint:paralleltest // the case cap counts its subtests' waits for parallel slots, so its inputs run beside no other test's
func TestTodaysInputsFirstOwnMessage(t *testing.T) {
	pass := func(handover bool) func(t *testing.T, in *todaysInput) {
		return func(t *testing.T, in *todaysInput) {
			const role = "corpus-first"
			rig := newTodaysCopyRig(t)
			ctx := testwait.Context(t)
			cfg := rig.harness.config
			if handover {
				cfg.known = openKnownSessionsOn(t, rig.harness.client.Conn, time.Now)
				registerScoped(t, cfg.known, "person:ada@example.com", nil, todaysPrevious, todaysHolder)
			}
			if _, _, err := rig.harness.registry.SetRole(todaysHolder, cfg.machineID, role, false); err != nil {
				t.Fatalf("claim %s for its new holder: %v", role, err)
			}
			agent := contracts.LegacyAgentSubject(todaysPrevious)
			forward := func(label string) {
				item := in.copyOf("session", contracts.RoleTopicPrefix+role, label)
				handed := roleForward{item: item, sessionID: todaysPrevious, holderEpoch: 1}
				rig.store(t, agent, handed.forwarded(), handed.msgID(agent), bus.Keep{})
			}
			direct := func(subject, label string) {
				rig.store(t, subject, in.copyOf("session", subject, label), "", bus.Keep{})
			}
			first := rig.nextSeq(t)
			direct(contracts.AgentSubject("ACME", todaysPrevious), "a direct message on a project agent subject")
			direct(agent, "the first direct message")
			forward("the first role copy")
			forward("the second role copy")
			direct(agent, "the last direct message")
			record := bus.TakeoverRecord{Role: role, Previous: todaysPrevious, ClaimedAt: cfg.now().UnixMilli(), FloorMissed: true}
			if handover {
				if err := rig.harness.client.WriteHandoverRecord(ctx, bus.HandoverSubject(role, todaysPrevious, todaysHolder), record); err != nil {
					t.Fatalf("write the handover record: %v", err)
				}
			} else if err := rig.harness.client.WriteTakeoverRecord(ctx, bus.TakeoverSubject(role, todaysPrevious, in.id("attempt")), record); err != nil {
				t.Fatalf("write the takeover record: %v", err)
			}
			todaysPasses(t, in, rig, cfg, role, first, rig.nextSeq(t)-1)
			rig.record(t, in)
		}
	}
	runTodaysInputs(t, "17", []todaysCase{
		{"a takeover pass whose record missed the previous holder's floor", pass(false)},
		{"a handover pass whose record missed the replaced session's floor", pass(true)},
		{"a handover pass to a successor whose token lacks the previous session's private project", func(t *testing.T, in *todaysInput) {
			todaysPrivateHandover(t, in, "corpus-first")
		}},
	})
}

//nolint:paralleltest // the case cap counts its subtests' waits for parallel slots, so its inputs run beside no other test's
func TestTodaysInputsReaper(t *testing.T) {
	runTodaysInputs(t, "18", []todaysCase{
		{"a reaper pass over a gone, a stalled and a live session", func(t *testing.T, in *todaysInput) {
			rig := newSessionConsumerReapRig(t)
			rig.register(t, "ses_reaped")
			rig.now.advance(90 * time.Second)
			rig.register(t, "ses_stalled")
			rig.now.advance(61 * time.Second)
			rig.register(t, "ses_live")
			in.add("the pass reaped %d records", rig.reap(t))
			for _, sessionID := range []string{"ses_reaped", "ses_stalled", "ses_live"} {
				_, err := rig.consumers.Info(testwait.Context(t), sessionID)
				_, state := rig.sessions.Lookup(sessionID)
				in.add("%s: consumer standing %t, state %s", sessionID, err == nil, state)
			}
		}},
	})
}
