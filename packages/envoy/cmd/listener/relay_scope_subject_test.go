package main

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	dispatchstore "github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/roleframe"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const scopeAckWait = 3 * time.Second

type relayScopeRig struct {
	*relaySocketRig
	cfg listenerDeliveryHandlerConfig
}

func newRelayScopeRig(t *testing.T, configure ...func(*sessionRelays)) *relayScopeRig {
	t.Helper()
	grant, err := newEdgeGrant("edge-a", []string{relaySocketProject}, metrics.New())
	if err != nil {
		t.Fatalf("the owner's edge grant: %v", err)
	}
	owner := newRelayRigUnownedAs(t, relayPauseFirst, relayPauseMax, grant)
	owner.relays.repositories = &edgeRepositories{withheld: newEdgeWithheldCounter(metrics.New())}
	for _, apply := range configure {
		apply(owner.relays)
	}
	addStreamSubject(t, owner.harness.client.JS(), native.NoticePrefix+">")
	owner.relays.setOwned(true)
	rig := newRelaySocketReplica(t, owner.url, relaySocketRigConfig{checkEvery: relaySocketTestCheck})
	rig.owner = owner
	return &relayScopeRig{relaySocketRig: rig, cfg: owner.harness.config}
}

func (rig *relayScopeRig) open(t *testing.T, sessionID string, relay, socket []string) (*relaySocketClient, *sessionStandIn) {
	t.Helper()
	token := "scope-token-of-" + sessionID
	rig.broker.Says(token, relaySocketAnswer(sessionID, rig.caller.JKT(), time.Hour, socket...))
	client := rig.openWith(t, sessionID, token)
	client.subscribeOwn(sessionID)
	tap := startSessionStandIn(t, rig.owner.url, sessionID, nil)
	rig.owner.deps.consumers.admissions.admit(sessionID, relay)
	rig.owner.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	return client, tap
}

func (rig *relayScopeRig) store(t *testing.T, subject string, item contracts.Envelope, header natsgo.Header) bus.StoredMessage {
	t.Helper()
	msg := &natsgo.Msg{Subject: subject, Header: header, Data: marshalListenerEnvelope(t, item)}
	if msg.Header == nil {
		msg.Header = natsgo.Header{}
	}
	if strings.HasPrefix(subject, native.NoticePrefix) {
		msg.Header.Set(natsgo.MsgIdHdr, writersID(t, native.NoticeKeptMessageID))
	}
	ack, err := rig.owner.harness.client.JS().PublishMsg(msg)
	if err != nil {
		t.Fatalf("store a message on %s: %v", subject, err)
	}
	stored, err := rig.owner.harness.client.NextStoredMessage(testwait.Context(t), subject, ack.Sequence)
	if err != nil {
		t.Fatalf("read back the message at %d: %v", ack.Sequence, err)
	}
	return stored
}

func (rig *relayScopeRig) handOver(t *testing.T, previous, successor, subject string, item contracts.Envelope) {
	t.Helper()
	message := rig.store(t, subject, item, nil)
	frame, err := roleframe.Read(message.Data)
	if err != nil {
		t.Fatalf("read the message's frame: %v", err)
	}
	if err := handOverDirectFrame(testwait.Context(t), rig.cfg, previous, successor, frame, message); err != nil {
		t.Fatalf("hand %s's message over to %s: %v", previous, successor, err)
	}
}

func keepAndDrain(t *testing.T, client *bus.Client, cfg listenerDeliveryHandlerConfig, role, origin string, item contracts.Envelope) {
	t.Helper()
	ctx := testwait.Context(t)
	if _, err := cfg.keepPublish(ctx, bus.KeptRoleSubject(role), item, bus.KeptMsgID(item.DedupeKey, role), bus.ForwardKeep(origin, bus.Keep{})); err != nil {
		t.Fatalf("keep the copy on role %s's lane: %v", role, err)
	}
	if err := drainKeptRole(ctx, cfg, role, time.Now); err != nil {
		t.Fatalf("drain role %s's kept lane: %v", role, err)
	}
}

func tapNext(t *testing.T, tap *sessionStandIn) relayedFrame {
	t.Helper()
	return tap.receive(t, 1)[0]
}

func requireHosted(t *testing.T, client *relaySocketClient, eventID string) relayFrameRead {
	t.Helper()
	frame := nextMsgFrame(t, client)
	if got := envelopeOf(t, frame); got.EventID != eventID {
		t.Fatalf("the host's next frame carries %s, want %s", got.EventID, eventID)
	}
	client.pub(frame.Reply, bus.RelayReplyDone)
	return frame
}

func (rig *relayScopeRig) requireWithheldAtTheSocket(t *testing.T, client *relaySocketClient, tap *sessionStandIn, sessionID, eventID, scope string) {
	t.Helper()
	marker, _ := rig.owner.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	sent := tapNext(t, tap)
	if sent.item.EventID != eventID {
		t.Fatalf("the relay's next frame carries %s, want the copy %s, before the marker %s", sent.item.EventID, eventID, marker.EventID)
	}
	if got := sent.msg.Header.Values(scopeSubjectHeader); len(got) != 1 || got[0] != scope {
		t.Errorf("the relay's frame of %s names %s %q, want %s", eventID, scopeSubjectHeader, got, scope)
	}
	requireHosted(t, client, marker.EventID)
	tapNext(t, tap)
}

func (rig *relayScopeRig) requireWithheldAtTheRelay(t *testing.T, client *relaySocketClient, tap *sessionStandIn, sessionID, eventID string) {
	t.Helper()
	marker, _ := rig.owner.storeEvent(t, contracts.LegacyAgentSubject(sessionID))
	if sent := tapNext(t, tap); sent.item.EventID != marker.EventID {
		t.Fatalf("the relay sent %s before the marker %s, want the copy %s withheld", sent.item.EventID, marker.EventID, eventID)
	}
	requireHosted(t, client, marker.EventID)
}

func TestAnEdgeSocketReturnsTheArchitectCopyOutsideItsOwnScope(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		probe  bool
		refuse bool
	}{
		{name: "ordinary reply"},
		{name: "ordinary reply with an unavailable return", refuse: true},
		{name: "pause probe", probe: true},
		{name: "pause probe with an unavailable return", probe: true, refuse: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			const recipient, project = "ses_edge_socket_architect", "TT"
			database := migratedDispatchDatabase(t)
			_, err := database.Pool.Exec(ctx, `
				insert into projects (key, name, default_assignee) values ('TT', 'Test', 'alice');
				insert into issues (key, project_key, number, title, created_by, rank)
				values ('TT-1', 'TT', 1, 'An issue with an architect', '{"kind":"user","id":"alice"}', 'U');
			`)
			require.NoError(t, err)
			gate := dispatchstore.NewControllerDeliveryGate(database.Pool)
			require.NoError(t, gate.Initialize(ctx, nil))
			url := testnats.URL(t)
			client := relayRigClient(t, url, bus.WithEnvironment(func(key string) (string, bool) {
				if key == bus.ControllerDeliveryGateEnvVar {
					return "on", true
				}
				return "", false
			}))
			var returns testwait.Stream[bus.ControllerArchitectReturnRequest]
			serveArchitectReturnControllerDelivery(t, client, gate, func(ctx context.Context, request bus.ControllerArchitectReturnRequest) error {
				returns.Add(request)
				if row.refuse {
					return errors.New("the fixture return authority refused the socket's return")
				}
				return gate.ReturnArchitectDelivery(ctx, client, request)
			})

			harness := newListenerDeliveryHarnessOn(t, client)
			harness.config.controllerDeliveryGate = true
			edgeAuthority, err := bus.Connect([]string{url})
			require.NoError(t, err)
			t.Cleanup(edgeAuthority.Close)
			claimService, err := serveEdgeControllerClaims(ctx, edgeAuthority, harness.registry, harness.sessions, harness.config.logger.Slog())
			require.NoError(t, err)
			t.Cleanup(func() { _ = claimService.Unsubscribe() })
			require.NoError(t, edgeAuthority.Conn.FlushWithContext(ctx))
			edge, err := newEdgeGrant(harness.config.machineID, []string{relaySocketOtherProject, project}, metrics.New())
			require.NoError(t, err)
			proxy := testnats.StartProxy(t, url)
			owner := relayRigOver(t, newSessionConsumerRigOnHarness(t, harness, url, proxy.URL(), nil, nil), url, relayPauseFirst, relayPauseMax, edge)
			owner.relays.repositories = &edgeRepositories{withheld: newEdgeWithheldCounter(metrics.New())}
			owner.relays.delivery.consumers.SetAckWait(time.Hour)
			var fake *clocktest.Fake
			if row.probe {
				fake = clocktest.New(time.Unix(0, 0))
				owner.relays.clock = fake
			} else {
				owner.relays.receiptWait = time.Hour
			}
			replica := newRelaySocketReplica(t, url, relaySocketRigConfig{checkEvery: relaySocketTestCheck})
			replica.owner = owner
			openSocket := func() *relaySocketClient {
				t.Helper()
				const token = "narrow-architect-socket"
				replica.broker.Says(token, relaySocketAnswer(recipient, replica.caller.JKT(), time.Hour, relaySocketOtherProject))
				socket := replica.openWith(t, recipient, token)
				socket.subscribeOwn(recipient)
				return socket
			}
			var socket *relaySocketClient
			if !row.probe {
				socket = openSocket()
			}
			tap := startSessionStandIn(t, url, recipient, nil)
			owner.deps.consumers.admissions.admit(recipient, []string{project, relaySocketOtherProject})
			registered := owner.subscribe(t, consumerRegistration(recipient, "epoch-1"))
			require.NotNil(t, registered.Delivery)
			answers, err := client.Conn.SubscribeSync(owner.relays.replyPrefix + recipient + ".>")
			require.NoError(t, err)
			t.Cleanup(func() { _ = answers.Unsubscribe() })
			require.NoError(t, client.Conn.FlushWithContext(ctx))
			ack, nak := proxy.Withhold("", "+ACK"), proxy.Withhold("", "-NAK")
			t.Cleanup(ack.Release)
			t.Cleanup(nak.Release)
			owner.relays.setOwned(true)

			fact, item := appendArchitectReturnFact(t, database, recipient, "Scope belongs to the architect's project")
			stored, err := client.PublishAutomaticEnvelope(ctx, recipient, item.Topic, item, item.EventID, bus.Keep{})
			require.NoError(t, err)
			markArchitectFixturePublished(t, database, fact, item.Topic)
			original, err := client.LastStoredMessage(ctx, item.Topic)
			require.NoError(t, err)
			require.Equal(t, stored.Sequence, original.Sequence)
			require.NotEmpty(t, original.MsgID)
			sent := tapNext(t, tap)
			require.Equal(t, stored.Sequence, sent.seq)
			require.Equal(t, item.EventID, sent.item.EventID)
			require.Equal(t, registered.Delivery.StreamID, sent.msg.Header.Get(bus.RelayHeaderStreamID))
			if row.probe {
				awaitSessionConsumerStored(t, client.Conn, recipient)
				backoff := expireReceiptWaitIntoPause(t, fake, relayPauseFirst)
				socket = openSocket()
				fake.Set(backoff)
				probe := tapNext(t, tap)
				require.Equal(t, sent.seq, probe.seq)
				require.Equal(t, sent.msg.Reply, probe.msg.Reply, "the pause probe must repeat the original outstanding token")
			}
			answer, err := answers.NextMsgWithContext(ctx)
			require.NoError(t, err)
			require.Equal(t, sent.msg.Reply, answer.Subject)
			require.Equal(t, bus.RelayReplyDone, string(answer.Data))
			require.Equal(t, relayAnswerWithheld, answer.Header.Get(relayHeaderAnswer))
			require.Equal(t, withheldProjectNotHeld, answer.Header.Get(relayHeaderAnswerReason))
			require.Equal(t, "true", answer.Header.Get(relayHeaderWithheld))

			testwait.Eventually(t, "the relay's terminal broker response to the socket", func() bool {
				return ack.Requests() > 0 || nak.Requests() > 0
			})
			if row.refuse {
				require.Zero(t, ack.Requests(), "a failed custody return must not acknowledge the source")
				require.Equal(t, 1, nak.Requests())
			} else {
				require.Equal(t, 1, ack.Requests())
				require.Zero(t, nak.Requests())
			}
			var returned, accepted int
			require.NoError(t, database.Pool.QueryRow(ctx, `
				select
					(select count(*) from outbox_architect_returns where stream_id = $1 and stream_sequence = $2 and event_id = $3 and subject = $4),
					(select count(*) from outbox_architect_acceptances where stream_id = $1 and stream_sequence = $2 and event_id = $3 and subject = $4)
			`, registered.Delivery.StreamID, stored.Sequence, fact, item.Topic).Scan(&returned, &accepted))
			require.Zero(t, accepted, "a socket privacy refusal does not establish host acceptance")
			if row.refuse {
				require.Zero(t, returned)
			} else {
				require.Equal(t, 1, returned, "the exact return must be durable before the relay sends its ACK")
			}
			request := testwait.Next(t, "the socket's exact architect return", &returns, func(bus.ControllerArchitectReturnRequest) bool { return true })
			require.Equal(t, recipient, request.SessionID)
			require.Equal(t, registered.Delivery.StreamID, request.StreamID)
			require.Equal(t, stored.Sequence, request.Sequence)
			require.Equal(t, original.MsgID, request.MessageID)
			require.True(t, request.PrivacyDenied)
			require.False(t, request.Handover)
			info, err := owner.consumers.Info(ctx, recipient)
			require.NoError(t, err)
			require.Equal(t, 1, info.NumAckPending)
			require.Less(t, info.AckFloor.Stream, stored.Sequence)
			if row.refuse {
				return
			}
			ack.Release()
			awaitAcked(t, owner.consumers, recipient, stored.Sequence)
			marker, markerSeq := owner.storeEvent(t, item.Topic)
			requireHosted(t, socket, marker.EventID)
			awaitAcked(t, owner.consumers, recipient, markerSeq)
		})
	}
}

func TestTheScopeSubjectCarriesACopysProjectsAcrossTheRelayToItsSocket(t *testing.T) {
	t.Parallel()
	const previous = "ses_scope_previous"
	pubRole := "PUB.scope-drained"

	t.Run("a projected Dispatch event on Dispatch's form, delivered and redelivered", func(t *testing.T) {
		t.Parallel()
		rig := newRelayScopeRig(t, func(relays *sessionRelays) {
			relays.receiptWait = 1<<63 - 1
			relays.delivery.consumers.SetAckWait(scopeAckWait)
		})
		const session = "ses_scope_projected"
		client, tap := rig.open(t, session, []string{relaySocketProject}, []string{relaySocketProject})
		hidden := relaySocketOtherProject + "-2"
		form := formSubject(t, relaySocketProject, session)
		// A Dispatch copy on a session subject carries a class, and a copy stored by hand has no delivery
		// epoch, so it is a deliberate one in the broker form; a classless one the relay keeps owed.
		data := deliberateFrame(t, routed(t, issueEvent(relaySocketProject, "issue.updated", model.IssueEventPayload{Issue: model.Issue{
			Key: relaySocketProject + "-1", Title: "The session's issue", Status: "todo", Parent: &hidden,
		}}), contracts.AgentSubject(relaySocketProject, session), ""))
		if _, err := rig.owner.harness.client.JS().Publish(form, data); err != nil {
			t.Fatalf("store the event on %s: %v", form, err)
		}
		first := nextMsgFrame(t, client)
		got := first.data(t)
		if bytes.Equal(got, data) || bytes.Contains(got, []byte(hidden)) || !bytes.Contains(got, []byte("issue.updated")) {
			t.Fatalf("the host got %.400s, want the event projected without %s", got, hidden)
		}
		sent := tapNext(t, tap)
		if scope := sent.msg.Header.Values(scopeSubjectHeader); len(scope) != 1 || scope[0] != form {
			t.Errorf("the relay's first frame names %s %q, want %s", scopeSubjectHeader, scope, form)
		}
		again := tapNext(t, tap)
		if again.msg.Header.Get(bus.RelayHeaderDelivered) != "2" || again.item.EventID != sent.item.EventID {
			t.Fatalf("the relay's next frame is %s delivered %s, want the server's redelivery of %s", again.item.EventID, again.msg.Header.Get(bus.RelayHeaderDelivered), sent.item.EventID)
		}
		if scope := again.msg.Header.Values(scopeSubjectHeader); len(scope) != 1 || scope[0] != form {
			t.Errorf("the redelivered frame names %s %q, want %s", scopeSubjectHeader, scope, form)
		}
		redelivered := nextMsgFrame(t, client)
		if envelopeOf(t, redelivered).EventID != envelopeOf(t, first).EventID {
			t.Fatalf("the host's redelivered frame carries %s, want %s", envelopeOf(t, redelivered).EventID, envelopeOf(t, first).EventID)
		}
		client.pub(redelivered.Reply, bus.RelayReplyDone)
		marker, _ := rig.owner.storeEvent(t, contracts.LegacyAgentSubject(session))
		requireHosted(t, client, marker.EventID)
	})

	t.Run("a hand-over copy whose origin is a predecessor's notice form", func(t *testing.T) {
		t.Parallel()
		rig := newRelayScopeRig(t)
		origin := native.NoticePrefix + relaySocketProject + "." + previous
		for _, socket := range []string{relaySocketOtherProject, relaySocketProject} {
			session := "ses_scope_notice_handed_" + strings.ToLower(socket)
			client, tap := rig.open(t, session, []string{relaySocketProject, relaySocketOtherProject}, []string{socket})
			item := listenerTestEnvelope(contracts.LegacyAgentSubject(previous), "scope-notice-"+id.New())
			item.Source = "envoy"
			rig.handOver(t, previous, session, origin, item)
			if socket == relaySocketProject {
				requireHosted(t, client, item.EventID)
				continue
			}
			rig.requireWithheldAtTheSocket(t, client, tap, session, item.EventID, origin)
		}
	})

	t.Run("a role message's copy whose origin is a project's role subject or kept lane", func(t *testing.T) {
		t.Parallel()
		rig := newRelayScopeRig(t)
		role := relaySocketProject + ".reviewer"
		for _, row := range []struct{ name, origin, socket string }{
			{"subject_apart", contracts.RoleTopicPrefix + role, relaySocketOtherProject},
			{"subject_held", contracts.RoleTopicPrefix + role, relaySocketProject},
			{"lane_apart", bus.KeptRoleSubject(role), relaySocketOtherProject},
			{"lane_held", bus.KeptRoleSubject(role), relaySocketProject},
		} {
			session := "ses_scope_role_" + row.name
			client, tap := rig.open(t, session, []string{relaySocketProject, relaySocketOtherProject}, []string{row.socket})
			own := contracts.LegacyAgentSubject(session)
			item := listenerTestEnvelope(own, "scope-role-"+id.New())
			rig.store(t, own, item, natsgo.Header{native.HeaderOriginSubject: {row.origin}})
			if row.socket == relaySocketProject {
				requireHosted(t, client, item.EventID)
				continue
			}
			rig.requireWithheldAtTheSocket(t, client, tap, session, item.EventID, row.origin)
		}
	})

	t.Run("a hand-over copy of a direct message on the predecessor's Dispatch form", func(t *testing.T) {
		t.Parallel()
		rig := newRelayScopeRig(t)
		origin := formSubject(t, relaySocketProject, previous)
		for _, row := range []struct {
			name          string
			relay, socket []string
		}{
			{"a relay whose token lacks the project", []string{relaySocketOtherProject}, []string{relaySocketOtherProject}},
			{"a socket whose token lacks it under a relay that holds it", []string{relaySocketProject, relaySocketOtherProject}, []string{relaySocketOtherProject}},
			{"a socket that holds it", []string{relaySocketProject}, []string{relaySocketProject}},
		} {
			t.Run(row.name, func(t *testing.T) {
				session := "ses_scope_direct_" + id.New()
				client, tap := rig.open(t, session, row.relay, row.socket)
				item := listenerTestEnvelope(origin, contracts.AgentSendDedupeKey(previous, id.New()))
				item.SourceSession = "ses_scope_sender"
				rig.handOver(t, previous, session, origin, item)
				switch row.socket[0] {
				case relaySocketProject:
					requireHosted(t, client, item.EventID)
				default:
					if row.relay[0] == relaySocketOtherProject {
						rig.requireWithheldAtTheRelay(t, client, tap, session, item.EventID)
						return
					}
					rig.requireWithheldAtTheSocket(t, client, tap, session, item.EventID, origin)
				}
			})
		}
	})

	t.Run("the drained kept copy of a role-marked frame on the predecessor's Dispatch form", func(t *testing.T) {
		t.Parallel()
		rig := newRelayScopeRig(t)
		const holder = "ses_scope_drained_holder"
		origin := formSubject(t, relaySocketProject, previous)
		claimRoleFor(t, rig.owner.harness.registry, rig.owner.harness.sessions, holder, pubRole, nil)
		client, tap := rig.open(t, holder, []string{"PUB", relaySocketProject}, []string{"PUB"})
		item := listenerTestEnvelope(contracts.RoleTopicPrefix+pubRole, "scope-drained-"+id.New())
		item.Role = pubRole
		rig.store(t, origin, item, nil)
		keepAndDrain(t, rig.owner.harness.client, rig.cfg, pubRole, origin, item)
		rig.requireWithheldAtTheSocket(t, client, tap, holder, item.EventID, origin)
	})

	t.Run("a direct message on a session's private project agent subject carrying a forged scope subject", func(t *testing.T) {
		t.Parallel()
		rig := newRelayScopeRig(t)
		for _, socket := range []string{relaySocketOtherProject, relaySocketProject} {
			session := "ses_scope_forged_" + strings.ToLower(socket)
			client, tap := rig.open(t, session, []string{relaySocketProject, relaySocketOtherProject}, []string{socket})
			stored := contracts.AgentSubject(relaySocketProject, session)
			item := listenerTestEnvelope(stored, contracts.AgentSendDedupeKey(session, id.New()))
			rig.store(t, stored, item, natsgo.Header{scopeSubjectHeader: {contracts.AgentSubject(relaySocketOtherProject, session)}})
			if socket == relaySocketProject {
				requireHosted(t, client, item.EventID)
				continue
			}
			sent := tapNext(t, tap)
			if sent.item.EventID != item.EventID {
				t.Fatalf("the relay's next frame carries %s, want the copy %s", sent.item.EventID, item.EventID)
			}
			if named := sent.msg.Header.Values(scopeSubjectHeader); len(named) != 0 {
				t.Errorf("the relay's frame of a message stored on %s names %s %q, want none", stored, scopeSubjectHeader, named)
			}
			marker, _ := rig.owner.storeEvent(t, contracts.LegacyAgentSubject(session))
			requireHosted(t, client, marker.EventID)
		}
	})

	t.Run("a generated status comment reaches a socket of its parent project with the private issue redacted", func(t *testing.T) {
		t.Parallel()
		rig := newRelayScopeRig(t)
		const session = "ses_scope_status_comment"
		const alpha, hidden = "ALPHA", "PRIV-2"
		subject := contracts.DispatchIssueSubject(alpha, alpha+"-1", "comment.created")
		token := "scope-token-of-" + session
		rig.broker.Says(token, relaySocketAnswer(session, rig.caller.JKT(), time.Hour, alpha))
		client := rig.openWith(t, session, token)
		client.subscribeOwn(session)
		rig.owner.deps.consumers.admissions.admit(session, []string{alpha, relaySocketProject})
		rig.owner.subscribe(t, consumerRegistration(session, "epoch-1", contracts.DispatchIssueTopicPrefix+alpha+".>"))
		author := model.Actor{Kind: "system", ID: contracts.DispatchStatusCommentActor}
		event := issueEvent(alpha, "comment.created", map[string]any{
			"id": commentID, "author": author, "body": "Dispatch reopened this issue because " + hidden + " is open.",
		})
		event.Actor = author
		item, _, err := outbox.Envelope(event, "")
		if err != nil {
			t.Fatal(err)
		}
		item.Topic = subject
		if _, err := rig.owner.harness.client.JS().Publish(subject, marshalListenerEnvelope(t, item)); err != nil {
			t.Fatalf("store the comment on %s: %v", subject, err)
		}
		frame := nextMsgFrame(t, client)
		shown := envelopeOf(t, frame)
		if shown.EventID != item.EventID || strings.Contains(shown.PayloadSummary, hidden) || strings.Contains(shown.Payload, hidden) {
			t.Errorf("the %s-only host got %s with summary %q and payload %.300s, want %s with %s redacted", alpha, shown.EventID, shown.PayloadSummary, shown.Payload, item.EventID, hidden)
		}
		client.pub(frame.Reply, bus.RelayReplyDone)
	})

	t.Run("a plain successor's hand-over copy and a send route's keep drained to a new holder", func(t *testing.T) {
		t.Parallel()
		rig := newRelayScopeRig(t)
		const successor, holder, target = "ses_scope_plain_successor", "ses_scope_send_holder", "ses_scope_send_target"
		sendRole := relaySocketProject + ".scope-send"
		claimRoleFor(t, rig.owner.harness.registry, rig.owner.harness.sessions, holder, sendRole, nil)
		successorClient, _ := rig.open(t, successor, []string{relaySocketProject}, []string{relaySocketProject})
		holderClient, _ := rig.open(t, holder, []string{relaySocketProject}, []string{relaySocketProject})

		agent := contracts.LegacyAgentSubject(previous)
		direct := listenerTestEnvelope(agent, contracts.AgentSendDedupeKey(previous, id.New()))
		direct.SourceSession = "ses_scope_sender"
		rig.handOver(t, previous, successor, agent, direct)
		requireHosted(t, successorClient, direct.EventID)

		send := listenerTestEnvelope(contracts.LegacyAgentSubject(target), contracts.AgentSendDedupeKey(target, id.New()))
		send.SourceSession, send.Role = "ses_scope_sender", sendRole
		keepAndDrain(t, rig.owner.harness.client, rig.cfg, sendRole, send.Topic, send)
		requireHosted(t, holderClient, send.EventID)
	})
}

func TestTheRelaysPauseProbeResendsAFormCopyWithItsScopeSubject(t *testing.T) {
	t.Parallel()
	rig := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
	fake := clocktest.New(time.Unix(0, 0))
	rig.relays.clock = fake
	sessionID := "ses_scope_probe_" + id.New()
	standIn := startSessionStandIn(t, rig.url, sessionID, nil)
	rig.subscribe(t, consumerRegistration(sessionID, "epoch-1"))
	form := formSubject(t, "INFRA", sessionID)
	stored, _ := rig.storeEvent(t, form)
	rig.relays.setOwned(true)
	frame := standIn.receive(t, 1)[0]
	requireFrames(t, []relayedFrame{frame}, stored)
	expireReceiptWait(t, fake)
	backoff := fake.Now().Add(relayPauseFirst)
	fake.AwaitArmedAt(t, "the pause on the unanswered frame", backoff)
	awaitSessionConsumerStored(t, rig.harness.client.Conn, sessionID)
	fake.Set(backoff)
	resend := standIn.receive(t, 1)[0]
	if resend.seq != frame.seq || resend.msg.Reply != frame.msg.Reply {
		t.Fatalf("after the backoff the session got %d on reply subject %s, want the probe's resend of %d on %s", resend.seq, resend.msg.Reply, frame.seq, frame.msg.Reply)
	}
	for _, sent := range []relayedFrame{frame, resend} {
		if scope := sent.msg.Header.Values(scopeSubjectHeader); len(scope) != 1 || scope[0] != form {
			t.Errorf("the relay's frame of the form copy (delivered %s) names %s %q, want %s", sent.msg.Header.Get(bus.RelayHeaderDelivered), scopeSubjectHeader, scope, form)
		}
	}
}
