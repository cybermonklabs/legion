package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/topology"
)

func formArchitectReturns(t *testing.T, client *bus.Client) <-chan bus.ControllerArchitectReturnRequest {
	t.Helper()
	ctx := testwait.Context(t)
	returned := make(chan bus.ControllerArchitectReturnRequest, 4)
	sub, err := client.ServeControllerDelivery(ctx, func(_ context.Context, operation string, data []byte) bus.ControllerDeliveryAnswer {
		if operation != bus.ControllerDeliveryReturnArchitectOperation {
			return bus.ControllerDeliveryAnswer{Error: "unexpected operation " + operation}
		}
		return keptDeliveryTestReply(data, func(req bus.ControllerArchitectReturnRequest) (any, error) {
			returned <- req
			return bus.ControllerArchitectReturnAnswer{Recorded: true}, nil
		})
	})
	require.NoError(t, err)
	t.Cleanup(func() { _ = sub.Unsubscribe() })
	require.NoError(t, client.Conn.FlushWithContext(ctx))
	return returned
}

func formArchitectCopy(t *testing.T, subject, topic string) bus.SessionMessage {
	t.Helper()
	item := listenerTestEnvelope(topic, "dispatch-41")
	item.Source, item.SourceEventID, item.EventID = "dispatch", "41", "dispatch-41"
	item.ControllerDelivery = contracts.ControllerDeliveryArchitect
	return bus.SessionMessage{Subject: subject, Data: marshalListenerEnvelope(t, item), StreamSeq: 9}
}

type formArchitectRow struct {
	name, subject, topic string
	returns              bool
}

func formArchitectRows(t *testing.T, recipient string) []formArchitectRow {
	t.Helper()
	form, topic, err := contracts.DispatchSessionCopyNames("TT", recipient)
	require.NoError(t, err)
	other, _, err := contracts.DispatchSessionCopyNames("TT", recipient+"_other")
	require.NoError(t, err)
	agent := contracts.LegacyAgentSubject(recipient)
	return []formArchitectRow{
		{"the three-token agent subject", agent, agent, true},
		{"Dispatch's form for the recipient", form, topic, true},
		{"Dispatch's form for another session", other, topic, false},
	}
}

// TestAnArchitectCopyOnDispatchsSessionFormReturnsAtControllerIntake pins that controller intake
// returns an architect copy that Dispatch stored on its per-session form, as it returns one on the
// three-token agent subject, and leaves another session's copy alone.
func TestAnArchitectCopyOnDispatchsSessionFormReturnsAtControllerIntake(t *testing.T) {
	t.Parallel()
	const recipient = "ses_form_architect_intake"
	ctx := testwait.Context(t)
	client := relayRigClient(t, testnats.URL(t))
	returned := formArchitectReturns(t, client)
	relays := &sessionRelays{cfg: listenerDeliveryHandlerConfig{client: client}, logger: logging.New("test")}
	for _, row := range formArchitectRows(t, recipient) {
		verdict := relays.controllerDeliveryFrame(ctx, recipient, "stream-form", formArchitectCopy(t, row.subject, row.topic))
		if !row.returns {
			require.Equal(t, frameGivesBack(), verdict, row.name)
			require.Empty(t, returned, "%s was returned to Dispatch", row.name)
			continue
		}
		require.Equal(t, frameDrops("controller_architect_returned"), verdict, row.name)
		require.Equal(t, bus.ControllerArchitectReturnRequest{SessionID: recipient, StreamID: "stream-form", Sequence: 9},
			testwait.Receive(t, row.name+" returned to Dispatch", returned))
	}
}

// TestAWithheldArchitectCopyOnDispatchsSessionFormReturnsToDispatch pins that the relay returns an
// architect copy on Dispatch's per-session form that the project scope check withholds.
func TestAWithheldArchitectCopyOnDispatchsSessionFormReturnsToDispatch(t *testing.T) {
	t.Parallel()
	const recipient = "ses_form_architect_withheld"
	ctx := testwait.Context(t)
	client := relayRigClient(t, testnats.URL(t))
	returned := formArchitectReturns(t, client)
	relays := &sessionRelays{cfg: listenerDeliveryHandlerConfig{client: client}, logger: logging.New("test")}
	withheld := frameDrops(withheldPrivateProject)
	for _, row := range formArchitectRows(t, recipient) {
		verdict := relays.keepWithheldArchitect(ctx, recipient, "stream-form", formArchitectCopy(t, row.subject, row.topic), withheld)
		require.Equal(t, withheld, verdict, row.name)
		if !row.returns {
			require.Empty(t, returned, "%s was returned to Dispatch", row.name)
			continue
		}
		require.Equal(t, bus.ControllerArchitectReturnRequest{SessionID: recipient, StreamID: "stream-form", Sequence: 9, PrivacyDenied: true},
			testwait.Receive(t, row.name+" returned to Dispatch", returned))
	}
}

// TestAnArchitectCopyOnDispatchsSessionFormIsAcceptedOnItsStoredSubject pins that the relay records
// the session's acceptance of an architect copy on Dispatch's per-session form before the broker
// acknowledgement, under the subject the copy is stored on.
func TestAnArchitectCopyOnDispatchsSessionFormIsAcceptedOnItsStoredSubject(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	const recipient = "ses_form_architect_accepted"
	database, _, rig, proxy := newArchitectReturnRelayFixture(t)
	client := rig.harness.client
	receiver := startSessionStandIn(t, rig.url, recipient, nil)
	registration := rig.subscribe(t, consumerRegistration(recipient, "epoch-1"))
	require.NotNil(t, registration.Delivery)
	streamID := registration.Delivery.StreamID

	subject, topic, err := contracts.DispatchSessionCopyNames("TT", recipient)
	require.NoError(t, err)
	fact, item := appendArchitectReturnFact(t, database, recipient, "Work for the architect on Dispatch's form")
	item.Topic = topic
	stored, err := client.PublishAutomaticEnvelope(ctx, recipient, subject, item, item.EventID, bus.Keep{})
	require.NoError(t, err)
	markArchitectFixturePublished(t, database, fact, subject)
	rig.relays.setOwned(true)
	frame := receiver.receive(t, 1)[0]
	require.Equal(t, stored.Sequence, frame.seq)
	ack := proxy.Withhold("", "+ACK")
	t.Cleanup(ack.Release)
	receiver.reply(frame, bus.RelayReplyDone)
	testwait.Receive(t, "the accepted copy's acknowledgement", ack.Held())
	retained, err := client.LastStoredMessage(ctx, subject)
	require.NoError(t, err)
	require.Equal(t, stored.Sequence, retained.Sequence)
	var witnessed int
	require.NoError(t, database.Pool.QueryRow(ctx, `
		select count(*) from outbox_architect_returns
		where stream_id = $1 and stream_sequence = $2 and event_id = $3 and subject = $4 and message_id = $5 and accepted_at is not null
	`, streamID, stored.Sequence, fact, subject, retained.MsgID).Scan(&witnessed))
	require.Equal(t, 1, witnessed, "the acceptance on Dispatch's form must be durable before the broker acknowledgement")
	ack.Release()
	awaitAcked(t, rig.consumers, recipient, stored.Sequence)
}

// TestAControllerFeedOnDispatchsSessionFormTakesTheEdgeReceipt pins that an edge relay offers the
// controller feed receipt for a feed that Dispatch stored on the holder's per-session form, and that
// the shared intake records it, while it refuses a proof that names another session's copy.
func TestAControllerFeedOnDispatchsSessionFormTakesTheEdgeReceipt(t *testing.T) {
	t.Parallel()
	const holder, role, project = "ses_form_feed_controller", "legion-priv-controller", "PRIV"
	const machine = "test-machine"
	projects := []string{project}
	edge, err := newEdgeGrant(machine, projects, metrics.New())
	require.NoError(t, err)
	rig := newEdgeRigServingOn(t, projects, newRelayRigUnownedAs(t, relayPauseFirst, relayPauseMax, edge))
	client := rig.harness.client
	ctx := testwait.Context(t)
	_, err = client.JS().AddStream(&natsgo.StreamConfig{
		Name: topology.ControllerFeedReceiptsStream, Subjects: []string{topology.ControllerFeedReceiptSubjects},
		MaxMsgsPerSubject: 1, Storage: natsgo.FileStorage, Replicas: 1,
	})
	require.NoError(t, err)
	proofs := listenerBrokerTokensOver(t, rig.broker.Server.URL, &spentProofsInMemory{}, func(options *ciphertoken.Options) {
		options.Origins = []string{controllerFeedProofOrigin}
	})
	queue, err := serveControllerFeedIntake(ctx, client, proofs.verifier.Load(), rig.deps.registry, rig.deps.sessions)
	require.NoError(t, err)
	t.Cleanup(func() { _ = queue.Unsubscribe() })
	token := rig.namedToken(holder, project)
	logger := rig.harness.config.logger
	socketTokens := listenerBrokerTokens(t, rig.broker)
	sockets := newRelaySockets(client, socketTokens, logger)
	sockets.repositories = rig.reader
	routes := http.NewServeMux()
	registerV1Routes(routes, &listenerDeps{client: client, relaySockets: sockets, repositories: rig.reader}, machine, logger)
	server := httptest.NewServer(apiAuth(listenerAPIAuth{brokers: socketTokens, edgeProjects: projects, logger: logger}, routes))
	t.Cleanup(server.Close)
	t.Cleanup(sockets.stop)
	socketRig := &relaySocketRig{server: server, caller: rig.caller}
	socket, upgraded, err := socketRig.dialAs(t, holder, socketRig.upgradeHeader(t, holder, token), relaySubprotocol)
	require.NoError(t, err, "open the controller's edge relay socket: %s", describeUpgrade(upgraded))
	socket.sub(1, bus.DeliverSubject(holder))
	socket.ping()
	testwait.Receive(t, "the edge socket's pong after subscribing", socket.pongs)
	requireStatus(t, rig.subscribe(t, token, holder), http.StatusOK, "the controller's registration on the edge")
	requireStatus(t, rig.call(t, http.MethodPost, token, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q}`, holder, role)),
		http.StatusOK, "the controller's claim on the edge")

	subject, _, err := contracts.DispatchSessionCopyNames(project, holder)
	require.NoError(t, err)
	other, _, err := contracts.DispatchSessionCopyNames(project, holder+"_other")
	require.NoError(t, err)
	feed := listenerTestEnvelope(contracts.RoleTopicPrefix+role, "edge-form-controller-feed")
	feed.EventID, feed.SourceEventID, feed.Source, feed.SourceSession = "dispatch-41", "41", "dispatch", ""
	body, err := json.Marshal(model.Event{
		ID: 41, Project: project, Seq: 1, Type: model.ControllerFeedEventType, Actor: model.ControllerFeedActor,
		Notify: true, CreatedAt: time.UnixMilli(feed.IssuedAt).UTC(),
		Payload: model.ControllerFeedEventPayload{
			Project: project,
			Write:   model.ControllerFeedWrite{EventType: "issue.created", EventID: 40, Actor: model.Actor{Kind: "user", ID: "alice"}},
			Changes: []model.ControllerFeedChange{{Kind: "created", Issue: "PRIV-41", Title: "Issue created"}},
			Text:    "Issue created",
		},
	})
	require.NoError(t, err)
	feed.Payload = string(body)
	feedID, ok := bus.ControllerFeedOf(feed)
	require.True(t, ok, "the fixture envelope is not a controller feed: %+v", feed)
	original := marshalListenerEnvelope(t, feed)
	stored, err := client.JS().Publish(subject, original)
	require.NoError(t, err)
	wire := socket.next(15 * time.Second)
	require.True(t, wire.Op == "msg" && strings.HasPrefix(wire.Reply, rig.relays.replyPrefix+holder+"."),
		"the edge socket sent %s, want its own relay's reply address for %s", wire.raw, holder)
	header := natsgo.Header(wire.Headers)
	shown := wire.data(t)
	require.Equal(t, strconv.FormatUint(stored.Sequence, 10), header.Get(bus.RelayHeaderStreamSeq))
	require.True(t, bytes.Equal(shown, original), "the edge socket relayed different bytes than the stored feed")
	require.Equal(t, "2:"+machine, header.Get(bus.ControllerFeedReceiptHeader), "the edge-owned frame must ask for the controller's acceptance")
	streamID := header.Get(bus.RelayHeaderStreamID)
	require.NotEmpty(t, streamID)
	socket.pub(wire.Reply, bus.RelayReplyReceived)
	digest := fmt.Sprintf("%x", sha256.Sum256(shown))
	signed := func(sequence uint64) controllerFeedIntake {
		data := controllerFeedIntake{ControllerFeedReceipt: bus.ControllerFeedReceipt{Recipient: holder, StreamID: streamID, Sequence: sequence}}
		data.FrameDigest = digest
		proved := rig.caller.Signed(t, http.MethodPost, data.proofTarget(machine), token)
		data.Authorization, data.DPoP = proved.Header.Get("Authorization"), proved.Header.Get("DPoP")
		return data
	}

	elsewhere, err := client.JS().Publish(other, original)
	require.NoError(t, err)
	request, cancel := context.WithTimeout(ctx, relayReceiptPublishBound)
	err = sendControllerFeedIntake(request, client, project, machine, signed(elsewhere.Sequence))
	cancel()
	require.ErrorIs(t, err, errControllerFeedIntakeRefused, "a proof naming another session's copy must be refused")
	_, accepted, err := client.ReadControllerFeedReceipt(ctx, feedID)
	require.NoError(t, err)
	require.True(t, accepted.IsZero(), "a proof naming another session's copy recorded a receipt at %s", accepted)

	socket.pub(wire.Reply, bus.ControllerFeedAcceptedReply)
	intake := signed(stored.Sequence)
	encoded, err := json.Marshal(intake.controllerFeedProof)
	require.NoError(t, err)
	socket.pub(wire.Reply, bus.ControllerFeedSignedReplyPrefix+string(encoded))
	awaitAcked(t, rig.consumers, holder, stored.Sequence)
	got, accepted, err := client.ReadControllerFeedReceipt(ctx, feedID)
	require.NoError(t, err)
	require.False(t, accepted.IsZero(), "the edge relay acknowledged the feed without its receipt")
	require.Equal(t, intake.ControllerFeedReceipt, got)
}
