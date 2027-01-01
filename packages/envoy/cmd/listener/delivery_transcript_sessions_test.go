package main

import (
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/legionagents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/legionclaim"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

const transcriptStopped = "ses_corpus_stopped"

type transcriptDurable struct {
	rig      transcriptCopyRig
	acks     *ackWatch
	consumer string
}

func newTranscriptDurable(t *testing.T, answering bool) transcriptDurable {
	t.Helper()
	rig := newTranscriptCopyRig(t)
	harness := rig.harness
	ctx := testwait.Context(t)
	agents, err := legionagents.Open(t.Context(), harness.client.Conn, legionagents.WithReplicas(1))
	if err != nil {
		t.Fatalf("open the Legion agent registry: %v", err)
	}
	if _, err := agents.Put(ctx, legionagents.Entry{
		SessionID: transcriptStopped, LegionProject: "infra", Issue: "INFRA-204", Role: "implementer",
		RoleToken: legionclaim.RoleToken("infra", "INFRA-204", "implementer"), Title: "Legion implementer · INFRA-204",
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
	if _, err := harness.registry.Upsert(store.Interest{SessionID: transcriptStopped, MachineID: cfg.machineID, Dir: "/legion/workspaces/infra-204"}, nil); err != nil {
		t.Fatalf("record the interest row the stopped agent left: %v", err)
	}
	acks := watchAcks(t, rig.url)
	inbox := natsgo.NewInbox()
	subscription, err := harness.client.Conn.Subscribe(inbox, uncancelled(jetStreamDeliveryHandler(cfg)))
	if err != nil {
		t.Fatalf("subscribe the durable path's handler: %v", err)
	}
	t.Cleanup(func() { _ = subscription.Unsubscribe() })
	if err := harness.client.Conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the durable path's subscription: %v", err)
	}
	const consumer = "listener-corpus-durable"
	config := natsgo.ConsumerConfig{Durable: consumer, DeliverSubject: inbox}
	applyListenerConsumerPolicy(&config)
	config.FilterSubject, config.FilterSubjects = "", []string{contracts.LegacyAgentSubject(transcriptStopped), contracts.AgentTopicPrefix + "*." + transcriptStopped}
	config.AckWait = time.Hour
	if _, err := harness.client.JS().AddConsumer(bus.Stream, &config); err != nil {
		t.Fatalf("create the durable %s: %v", consumer, err)
	}
	t.Cleanup(func() { _ = harness.client.JS().DeleteConsumer(bus.Stream, consumer) })
	return transcriptDurable{rig: rig, acks: acks, consumer: consumer}
}

func (d transcriptDurable) answer(t *testing.T, in *transcriptInput, what string, seq uint64) {
	t.Helper()
	in.add("the durable path answered %s %s", what, d.acks.answer(t, d.consumer, seq, 1).answer)
}

//nolint:paralleltest // the case cap counts its subtests' waits for parallel slots, so its inputs run beside no other test's
func TestDeliveryTranscriptDurableWakeAndHandoff(t *testing.T) {
	small := func(answering bool, subject func() string) func(t *testing.T, in *transcriptInput) {
		return func(t *testing.T, in *transcriptInput) {
			d := newTranscriptDurable(t, answering)
			topic := subject()
			seq := d.rig.store(t, topic, in.envelopeOn(topic, "the input"), "", bus.Keep{})
			d.answer(t, in, "the input", seq)
			d.rig.record(t, in)
		}
	}
	legacy := func() string { return contracts.LegacyAgentSubject(transcriptStopped) }
	cases := []transcriptCase{
		{"an agent message to a stopped Legion agent whose project answers", small(true, legacy)},
		{"an agent message on the stopped agent's agent subject of its project", small(true, func() string { return contracts.AgentSubject("INFRA", transcriptStopped) })},
		{"an agent message to a stopped Legion agent whose project does not answer", small(false, legacy)},
	}
	for _, size := range transcriptSizes {
		cases = append(cases, transcriptCase{"an agent message to the stopped agent at " + size.name, func(t *testing.T, in *transcriptInput) {
			d := newTranscriptDurable(t, true)
			agent := legacy()
			calibration := in.envelopeOn(agent, "the calibration")
			calibration.Payload = strings.Repeat("x", transcriptCalibration)
			d.answer(t, in, "the calibration", d.rig.store(t, agent, calibration, "", bus.Keep{}))
			handed, err := d.rig.harness.client.LastStoredMessage(testwait.Context(t), listenerwire.LegionHandoffSubject("infra", transcriptStopped))
			if err != nil {
				t.Fatalf("read the calibration's hand-off: %v", err)
			}
			wrapper := transcriptStoredBytes(handed) - len(transcriptMarshal(t, calibration))
			input := sized(t, in.envelopeOn(agent, "the input"), size.target(transcriptCap), func(item contracts.Envelope) int {
				if size.path {
					return len(transcriptMarshal(t, item)) + wrapper
				}
				return len(transcriptMarshal(t, item))
			})
			d.answer(t, in, "the input", d.rig.store(t, agent, input, "", bus.Keep{}))
			next := in.envelopeOn(agent, "the next message")
			d.answer(t, in, "the next message", d.rig.store(t, agent, next, "", bus.Keep{}))
			d.rig.record(t, in)
		}})
	}
	runTranscriptInputs(t, "5", cases)
}

//nolint:paralleltest // the case cap counts its subtests' waits for parallel slots, so its inputs run beside no other test's
func TestDeliveryTranscriptConsumerFilters(t *testing.T) {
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
	follows := func(topics ...string) func(t *testing.T, in *transcriptInput) {
		return func(t *testing.T, in *transcriptInput) {
			rig := newRelayRig(t)
			standIn := startSessionStandIn(t, rig.url, session, answerDone)
			rig.subscribe(t, consumerRegistration(session, "epoch-1", topics...))
			(&outcomeRig{relayRig: rig}).awaitStarted(t, session)
			for _, subject := range battery {
				if _, err := rig.harness.client.JS().Publish(subject, transcriptMarshal(t, in.envelopeOn(subject, "on "+subject))); err != nil {
					in.add("the stream refused a message on %s: %s", subject, in.text(err.Error()))
				}
			}
			own := contracts.LegacyAgentSubject(session)
			marker := in.envelopeOn(own, "the marker")
			ack, err := rig.harness.client.JS().Publish(own, transcriptMarshal(t, marker))
			if err != nil {
				t.Fatalf("store the marker: %v", err)
			}
			end := transcriptEnd(t)
			for {
				frame, ok := transcriptFrame(t, in, standIn, session, end)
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
	runTranscriptInputs(t, "16", []transcriptCase{
		{"no follow", follows()},
		{"a follow of one project's issues and a team topic", follows("notifications.dispatch.issue.A.>", "notifications.team.deploy")},
		{"a follow pair of two projects' issues", follows("notifications.dispatch.issue.A.>", "notifications.dispatch.issue.B.>")},
		{"a follow of every Dispatch subject beside one project's issues", follows("notifications.dispatch.>", "notifications.dispatch.issue.A.>")},
		{"a follow of one repository and one project's issues", follows("notifications.github.acme.widgets.>", "notifications.dispatch.issue.A.>")},
		{"a follow of every project's issue comments", follows("notifications.dispatch.issue.*.*.comment.created")},
	})
}

//nolint:paralleltest // the case cap counts its subtests' waits for parallel slots, so its inputs run beside no other test's
func TestDeliveryTranscriptFirstOwnMessage(t *testing.T) {
	pass := func(handover bool) func(t *testing.T, in *transcriptInput) {
		return func(t *testing.T, in *transcriptInput) {
			const role = "corpus-first"
			rig := newTranscriptCopyRig(t)
			ctx := testwait.Context(t)
			cfg := rig.harness.config
			if handover {
				cfg.known = openKnownSessionsOn(t, rig.harness.client.Conn, time.Now)
				registerScoped(t, cfg.known, "person:ada@example.com", nil, transcriptPrevious, transcriptHolder)
			}
			if _, _, err := rig.harness.registry.SetRole(transcriptHolder, cfg.machineID, role, false); err != nil {
				t.Fatalf("claim %s for its new holder: %v", role, err)
			}
			agent := contracts.LegacyAgentSubject(transcriptPrevious)
			forward := func(label string) {
				item := in.copyOf("session", contracts.RoleTopicPrefix+role, label)
				handed := roleForward{item: item, sessionID: transcriptPrevious, holderEpoch: 1}
				rig.store(t, agent, handed.forwarded(), handed.msgID(agent), bus.Keep{})
			}
			direct := func(subject, label string) {
				rig.store(t, subject, in.copyOf("session", subject, label), "", bus.Keep{})
			}
			first := rig.nextSeq(t)
			direct(contracts.AgentSubject("ACME", transcriptPrevious), "a direct message on a project agent subject")
			direct(agent, "the first direct message")
			forward("the first role copy")
			forward("the second role copy")
			direct(agent, "the last direct message")
			record := bus.TakeoverRecord{Role: role, Previous: transcriptPrevious, ClaimedAt: cfg.now().UnixMilli(), FloorMissed: true}
			if handover {
				if err := rig.harness.client.WriteHandoverRecord(ctx, bus.HandoverSubject(role, transcriptPrevious, transcriptHolder), record); err != nil {
					t.Fatalf("write the handover record: %v", err)
				}
			} else if err := rig.harness.client.WriteTakeoverRecord(ctx, bus.TakeoverSubject(role, transcriptPrevious, in.id("attempt")), record); err != nil {
				t.Fatalf("write the takeover record: %v", err)
			}
			transcriptPasses(t, in, rig, cfg, role, first, rig.nextSeq(t)-1)
			rig.record(t, in)
		}
	}
	runTranscriptInputs(t, "17", []transcriptCase{
		{"a takeover pass whose record missed the previous holder's floor", pass(false)},
		{"a handover pass whose record missed the replaced session's floor", pass(true)},
		{"a handover pass to a successor whose token lacks the previous session's private project", func(t *testing.T, in *transcriptInput) {
			transcriptPrivateHandover(t, in, "corpus-first")
		}},
	})
}

//nolint:paralleltest // the case cap counts its subtests' waits for parallel slots, so its inputs run beside no other test's
func TestDeliveryTranscriptReaper(t *testing.T) {
	runTranscriptInputs(t, "18", []transcriptCase{
		{"a reaper pass over a gone, a stalled and a live session", func(t *testing.T, in *transcriptInput) {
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
