package main

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/copyrules"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/roleframe"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func handOverOne(t *testing.T, cfg listenerDeliveryHandlerConfig, client *bus.Client, previous, successor string, item contracts.Envelope) {
	t.Helper()
	handOverOneFrom(t, cfg, client, contracts.LegacyAgentSubject(previous), previous, successor, item)
}

func handOverOneFrom(t *testing.T, cfg listenerDeliveryHandlerConfig, client *bus.Client, from, previous, successor string, item contracts.Envelope) {
	t.Helper()
	ack, err := client.JS().Publish(from, marshalListenerEnvelope(t, item))
	if err != nil {
		t.Fatalf("store a message on %s: %v", from, err)
	}
	message, err := client.NextStoredMessage(testwait.Context(t), from, ack.Sequence)
	if err != nil {
		t.Fatalf("read the message at %d: %v", ack.Sequence, err)
	}
	frame, err := roleframe.Read(message.Data)
	if err != nil {
		t.Fatalf("read the message's frame: %v", err)
	}
	if err := handOverDirectFrame(testwait.Context(t), cfg, previous, successor, frame, message); err != nil {
		t.Fatalf("hand the message over: %v", err)
	}
}

func personsLongMessage(t *testing.T, target, text string) contracts.Envelope {
	t.Helper()
	return formsEnvelope(t, edgeDispatchPayloadTo(t, target, apiEvent("", "message.created", message("", text, "session:"+target)),
		map[string]any{"attempt": 1, "mode": "steer"}, id.New()+":steer", ""))
}

func TestAFrameTooLargeOnlyForItsScopeSubjectReachesTheHostWholeUnlessTheScopeDecides(t *testing.T) {
	t.Parallel()
	const holder, previous = "ses_scope_frame_holder", "ses_scope_frame_previous"
	type send func(t *testing.T, rig *relayRig, text string) contracts.Envelope
	onLane := func(subject, role, mark string) send {
		return func(t *testing.T, rig *relayRig, text string) contracts.Envelope {
			t.Helper()
			cfg := wireTestRoleForwarder(t, rig.harness.config)
			item := listenerCopy(role, "ses_scope_frame_sender", "a role message")
			item.Role, item.Payload = mark, text
			coreNATSDeliveryHandler(cfg)(&natsgo.Msg{Subject: contracts.RoleTopicPrefix + subject, Data: marshalListenerEnvelope(t, item)})
			cfg.roleForwards.settled(t)
			return item
		}
	}
	handedOver := func(from string, body func(text string) contracts.Envelope) send {
		return func(t *testing.T, rig *relayRig, text string) contracts.Envelope {
			t.Helper()
			item := body(text)
			handOverOneFrom(t, rig.harness.config, rig.harness.client, from, previous, holder, item)
			return item
		}
	}
	sessionsMessage := func(text string) contracts.Envelope {
		item := listenerTestEnvelope(contracts.LegacyAgentSubject(previous), "scope-frame-"+text[:8])
		item.Payload = text
		return item
	}
	for _, row := range []struct {
		name, role, scope string
		send              send
		whole, forged     bool
	}{
		{"a role message whose topic names the project too", "ACME.scope-frame", contracts.RoleTopicPrefix + "ACME.scope-frame", onLane("ACME.scope-frame", "ACME.scope-frame", ""), true, false},
		{"a session's message handed over", "", contracts.LegacyAgentSubject(previous), handedOver(contracts.LegacyAgentSubject(previous), sessionsMessage), true, false},
		{"a session's message handed over from its project agent subject, which alone names the project", "", contracts.AgentSubject("PRIV", previous),
			handedOver(contracts.AgentSubject("PRIV", previous), sessionsMessage), false, false},
		{"refused: a role message whose subject alone names the project", "scope-frame", "", onLane("PRIV.scope-frame", "scope-frame", ""), false, true},
		{"refused: a role message with a role mark whose project no reader finds", "scope-frame", "", onLane("PRIV.scope-frame", "scope-frame", "PRIV.scope-frame.x"), false, true},
		{"a person's message handed over", "", contracts.LegacyAgentSubject(previous), handedOver(contracts.LegacyAgentSubject(previous), func(text string) contracts.Envelope {
			return personsLongMessage(t, previous, text)
		}), true, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig, _ := newRelayRigOnFakeClock(t)
			standIn := startSessionStandIn(t, rig.url, holder, answerDone)
			rig.subscribe(t, consumerRegistration(holder, "epoch-1"))
			if row.role != "" {
				rig.post(t, "/v1/roles/set", `{"session_id":"`+holder+`","role":"`+row.role+`"}`)
			}
			if row.forged {
				item := row.send(t, rig, "first---"+strings.Repeat("m", 512))
				if lines := linesIn(rig.harness.logs.String(), forgedTopicRefusedLine, map[string]any{"event_id": item.EventID, "reason": copyrules.ForgedTopic}); len(lines) != 1 {
					t.Errorf("the role lane logged %v for the message on PRIV's subject with topic %s, want one refusal", lines, item.Topic)
				}
				for _, on := range []string{contracts.LegacyAgentSubject(holder), bus.KeptRoleSubject(row.role)} {
					if copies := copiesOf(storedEnvelopes(t, rig.harness.client, on), item.EventID); copies != 0 {
						t.Errorf("%s holds %d copies of the refused message, want none", on, copies)
					}
				}
				return
			}
			row.send(t, rig, "first---"+strings.Repeat("m", 512))
			first := standIn.receive(t, 1)[0]
			if got := first.msg.Header.Get(scopeSubjectHeader); got != row.scope {
				t.Fatalf("the first frame names scope %q, want %q", got, row.scope)
			}
			header := bus.MessageBytes(first.msg) - len(first.msg.Data)
			scopeLine := len(scopeSubjectHeader + ": " + row.scope + "\r\n")
			maxPayload := int(rig.harness.client.Conn.MaxPayload())
			large := maxPayload - header + scopeLine/2 - (len(first.msg.Data) - 520)
			text := "second--" + strings.Repeat("m", large-8)
			sent := row.send(t, rig, text)
			second := standIn.receive(t, 1)[0]
			var notice relayTooLargePayload
			isNotice := json.Unmarshal([]byte(second.item.Payload), &notice) == nil && notice.Reason == relayTooLargeReason
			if isNotice == row.whole {
				t.Fatalf("the frame of a message that only its scope line takes past %d bytes is a notice: %t, want %t", maxPayload, isNotice, !row.whole)
			}
			if !row.whole {
				if notice.FrameSize <= int64(maxPayload) || notice.FrameSize-int64(scopeLine) > int64(maxPayload) {
					t.Fatalf("UNKNOWN: the frame took %d bytes with a scope line of %d against %d: the message is not in the gap", notice.FrameSize, scopeLine, maxPayload)
				}
				return
			}
			requireRelayedWhole(t, rig.harness.client, second, sent.Payload)
			if got := second.msg.Header.Values(scopeSubjectHeader); len(got) != 0 {
				t.Errorf("the frame names scope %q, want none", got)
			}
			if frame := bus.MessageBytes(second.msg); frame > maxPayload || frame+scopeLine <= maxPayload {
				t.Fatalf("UNKNOWN: the frame takes %d bytes with a scope line of %d against %d: the message is not in the gap", frame, scopeLine, maxPayload)
			}
		})
	}
}

func TestAFrameThatMayNotLoseItsScopeSubjectReachesTheEdgeAsItsNotice(t *testing.T) {
	t.Parallel()
	const session, previous = "ses_scope_frame_edge", "ses_scope_frame_edge_old"
	for _, row := range []struct {
		name, scope string
		send        func(t *testing.T, rig *relayScopeRig, scope, text string)
	}{
		{"a copy stored on a form", formSubject(t, contracts.NoProject, session), func(t *testing.T, rig *relayScopeRig, scope, text string) {
			item := personsLongMessage(t, session, text)
			item.Topic = contracts.AgentSubject(contracts.NoProject, session)
			rig.store(t, scope, item, nil)
		}},
		{"a private project's copy handed over", formSubject(t, relaySocketProject, previous), func(t *testing.T, rig *relayScopeRig, scope, text string) {
			const issue = relaySocketProject + "-1"
			item := formsEnvelope(t, edgeDispatchPayloadTo(t, previous, apiEvent(issue, "message.created", message(issue, text, "session:"+previous)),
				map[string]any{"attempt": 1, "mode": "steer"}, id.New()+":steer", ""))
			item.Topic = contracts.AgentSubject(relaySocketProject, previous)
			stored := rig.store(t, scope, item, nil)
			frame, err := roleframe.Read(stored.Data)
			if err != nil {
				t.Fatalf("read the message's frame: %v", err)
			}
			if err := handOverDirectFrame(testwait.Context(t), rig.cfg, previous, session, frame, stored); err != nil {
				t.Fatalf("hand the message over: %v", err)
			}
		}},
		{"a merge-state copy of no repository handed over", native.GithubMergeStatePrefix + previous + "._._.7", func(t *testing.T, rig *relayScopeRig, scope, text string) {
			item := listenerTestEnvelope(scope, "scope-merge-state."+id.New())
			item.Source, item.Payload = "github", `{"kind":"merge_state","repo":"acme/pub","note":"`+text+`"}`
			rig.handOver(t, previous, session, scope, item)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			at := time.Now()
			repositories := &edgeRepositories{now: func() time.Time { return at }, withheld: newEdgeWithheldCounter(metrics.New()), answers: map[string]repositoryAnswer{
				relaySocketProject: {repositories: []string{"acme/pub"}, readAt: at},
			}}
			rig := newRelayScopeRig(t, func(relays *sessionRelays) { relays.repositories = repositories })
			rig.sockets.repositories = repositories
			client, tap := rig.open(t, session, []string{relaySocketProject}, []string{relaySocketProject})
			const calibration = 512
			row.send(t, rig, row.scope, strings.Repeat("m", calibration))
			sent := tapNext(t, tap)
			if got := sent.msg.Header.Get(scopeSubjectHeader); got != row.scope {
				t.Fatalf("the relay's frame names scope %q, want %s", got, row.scope)
			}
			requireHosted(t, client, sent.item.EventID)

			header, scopeLine := bus.MessageBytes(sent.msg)-len(sent.msg.Data), len(scopeSubjectHeader+": "+row.scope+"\r\n")
			maxPayload := int(rig.owner.harness.client.Conn.MaxPayload())
			row.send(t, rig, row.scope, strings.Repeat("m", maxPayload-header+scopeLine/2-(len(sent.msg.Data)-calibration)))
			var notice relayTooLargePayload
			if out := tapNext(t, tap); json.Unmarshal([]byte(out.item.Payload), &notice) != nil || notice.Reason != relayTooLargeReason {
				t.Fatalf("the relay's next frame, with scope %q, is %.300s, want no frame but the message's too_large notice", out.msg.Header.Get(scopeSubjectHeader), out.item.Payload)
			}
			frame := nextMsgFrame(t, client)
			client.pub(frame.Reply, bus.RelayReplyDone)
			if err := json.Unmarshal([]byte(envelopeOf(t, frame).Payload), &notice); err != nil || notice.Reason != relayTooLargeReason {
				t.Fatalf("the host's next frame is %.300s (%v), want the message's too_large notice", envelopeOf(t, frame).Payload, err)
			}
			if notice.FrameSize <= int64(maxPayload) || notice.FrameSize-int64(scopeLine) > int64(maxPayload) {
				t.Fatalf("UNKNOWN: the frame took %d bytes with a scope line of %d against %d: the message is not in the gap", notice.FrameSize, scopeLine, maxPayload)
			}
		})
	}
}

func TestTheNoticeOfARoleFrameWithAProjectsOriginReachesTheEdgeWithItsHolderEpoch(t *testing.T) {
	t.Parallel()
	const project = relaySocketProject + ".scope-epoch"
	for _, row := range []struct{ name, session, role, scope string }{
		{"the role names the project too", "ses_scope_epoch_role", project, ""},
		{"the origin alone names the project", "ses_scope_epoch_origin", relaySocketOtherProject + ".scope-epoch", contracts.RoleTopicPrefix + project},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newRelayScopeRig(t)
			registry := rig.owner.harness.registry
			claimRoleFor(t, registry, rig.owner.harness.sessions, row.session, row.role, nil)
			both := []string{relaySocketOtherProject, relaySocketProject}
			client, tap := rig.open(t, row.session, both, both)
			claim := epochLeaderClaim(t, registry, row.role)
			requireClaimEpoch(t, claim, row.session)
			storeSizedFrom(t, rig.owner, contracts.LegacyAgentSubject(row.session), contracts.RoleTopicPrefix+project, int(rig.owner.harness.client.Conn.MaxPayload()), func(item *contracts.Envelope) {
				item.Topic, item.Role, item.HolderEpoch = contracts.RoleTopicPrefix+row.role, row.role, envelopeHolderEpoch(claim.HolderEpoch())
			})
			sent := tapNext(t, tap)
			if scope, delivered := sent.msg.Header.Get(scopeSubjectHeader), sent.msg.Header.Get(bus.RelayHeaderDelivered); sent.item.Source != "envoy" || scope != row.scope || delivered != "1" {
				t.Fatalf("UNKNOWN: the relay's first frame is %s's, names scope %q and is delivery %s, want its notice with scope %q at delivery 1, so the row tests nothing", sent.item.Source, scope, delivered, row.scope)
			}
			frame := requireHosted(t, client, sent.item.EventID)
			if delivered := frame.Headers[bus.RelayHeaderDelivered]; !slices.Equal(delivered, []string{"1"}) {
				t.Errorf("the host got the notice at delivery %q, want the first: the edge refused it before", delivered)
			}
			requireFrameEpoch(t, "the notice that the host got", frame.data(t), claim.HolderEpoch())
		})
	}
}
