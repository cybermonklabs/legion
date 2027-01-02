package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/topology"
)

// edgeReceiptStore is the state of ENVOY_CONTROLLER_FEED_RECEIPTS that an edge intake row runs against.
type edgeReceiptStore int

const (
	edgeReceiptStoreReady edgeReceiptStore = iota
	edgeReceiptStoreFull
	edgeReceiptStoreMissing
)

func TestEdgeControllerFeedIntakeRequiresTheReceivingSessionsProof(t *testing.T) {
	t.Parallel()
	checkEdgeControllerFeedIntake(t, edgeReceiptStoreReady)
}

// An edge holder takes a controller feed while the receipt store is full. The shared listener
// verifies the session's proof and cannot store the receipt. The edge acknowledges the feed rather
// than sending it again, and the holder's next message reaches the socket.
func TestAnEdgeHolderIsNotSentAFeedAgainWhoseReceiptAFullStoreRefused(t *testing.T) {
	t.Parallel()
	checkEdgeControllerFeedIntake(t, edgeReceiptStoreFull)
}

// An edge holder takes a controller feed where no receipt store exists, as before
// ENVOY_CONTROLLER_FEED_RECEIPTS is provisioned. The shared listener verifies the session's proof and
// answers that it holds no receipt store. The edge acknowledges the feed as a listener without
// receipts does, rather than sending it again, and the holder's next message reaches the socket.
func TestAnEdgeHolderIsNotSentAFeedAgainWithNoReceiptStore(t *testing.T) {
	t.Parallel()
	checkEdgeControllerFeedIntake(t, edgeReceiptStoreMissing)
}

func checkEdgeControllerFeedIntake(t *testing.T, store edgeReceiptStore) {
	const holder, role, project = "ses_edge_feed_controller", "legion-priv-controller", "PRIV"
	const machine = "test-machine"
	projects := []string{project}
	edge, err := newEdgeGrant(machine, projects, metrics.New())
	if err != nil {
		t.Fatalf("configure the edge's project grant: %v", err)
	}
	rig := newEdgeRigServingOn(t, projects, newRelayRigUnownedAs(t, relayPauseFirst, relayPauseMax, edge))
	client := rig.harness.client
	ctx := testwait.Context(t)
	switch store {
	case edgeReceiptStoreFull:
		provisionFullControllerFeedReceipts(t, client)
	case edgeReceiptStoreMissing:
		if _, err := client.JS().StreamInfo(topology.ControllerFeedReceiptsStream, natsgo.Context(ctx)); !errors.Is(err, natsgo.ErrStreamNotFound) {
			t.Fatalf("the receipt store %s answered %v, want no such stream", topology.ControllerFeedReceiptsStream, err)
		}
	default:
		if _, err := client.JS().AddStream(&natsgo.StreamConfig{
			Name: topology.ControllerFeedReceiptsStream, Subjects: []string{topology.ControllerFeedReceiptSubjects},
			MaxMsgsPerSubject: 1, Storage: natsgo.FileStorage, Replicas: 1,
		}); err != nil {
			t.Fatalf("provision durable receipt stream: %v", err)
		}
	}
	proofs := listenerBrokerTokensOver(t, rig.broker.Server.URL, &spentProofsInMemory{}, func(options *ciphertoken.Options) {
		options.Origins = []string{controllerFeedProofOrigin}
	})
	queue, err := serveControllerFeedIntake(ctx, client, proofs.verifier.Load(), rig.deps.registry, rig.deps.sessions)
	if err != nil {
		t.Fatalf("subscribe as the shared intake authority: %v", err)
	}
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
	if err != nil {
		t.Fatalf("open the controller's edge relay socket: %v (%s)", err, describeUpgrade(upgraded))
	}
	socket.sub(1, bus.DeliverSubject(holder))
	socket.ping()
	testwait.Receive(t, "the edge socket's pong after subscribing", socket.pongs)
	requireStatus(t, rig.subscribe(t, token, holder), http.StatusOK, "the controller's registration on the edge")
	requireStatus(t, rig.call(t, http.MethodPost, token, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q}`, holder, role)),
		http.StatusOK, "the controller's claim on the edge")

	subject := contracts.LegacyAgentSubject(holder)
	feed := listenerTestEnvelope(contracts.RoleTopicPrefix+role, "edge-controller-feed")
	feed.EventID, feed.SourceEventID, feed.Source, feed.SourceSession = "dispatch-41", "41", "dispatch", ""
	body := []byte(dispatchEventJSON(t, "a controller feed of PRIV"))
	feed.Payload = string(body)
	if !contracts.DispatchPayloadIsEvent(body) {
		t.Fatalf("the fixture cannot pass the edge's Dispatch event check: %s", body)
	}
	feedID, ok := bus.ControllerFeedOf(feed)
	if !ok {
		t.Fatalf("the fixture envelope is not a controller feed: %+v", feed)
	}
	original := marshalListenerEnvelope(t, feed)
	unrecorded := func() error {
		got, accepted, err := client.ReadControllerFeedReceipt(ctx, feedID)
		if store == edgeReceiptStoreMissing {
			if errors.Is(err, natsgo.ErrStreamNotFound) {
				return nil
			}
		} else if err == nil && accepted.IsZero() {
			return nil
		}
		return fmt.Errorf("receipt %+v at %s (%v)", got, accepted, err)
	}
	stored, err := client.JS().Publish(subject, original)
	if err != nil {
		t.Fatalf("store the controller's notification: %v", err)
	}
	wire := socket.next(15 * time.Second)
	if wire.Op != "msg" || !strings.HasPrefix(wire.Reply, rig.relays.replyPrefix+holder+".") {
		t.Fatalf("the edge socket sent %s, want its own relay's reply address for %s", wire.raw, holder)
	}
	header := natsgo.Header(wire.Headers)
	shown := wire.data(t)
	if sequence := header.Get(bus.RelayHeaderStreamSeq); sequence != strconv.FormatUint(stored.Sequence, 10) ||
		!bytes.Equal(shown, original) {
		t.Fatalf("the edge socket relayed different bytes or sequence %s, want the original feed at %d", sequence, stored.Sequence)
	}
	if got := header.Get(bus.ControllerFeedReceiptHeader); got != "2:"+machine {
		t.Fatalf("the edge-owned frame advertises controller acceptance %q, want 2:%s", got, machine)
	}
	socket.pub(wire.Reply, bus.RelayReplyReceived)
	streamID := header.Get(bus.RelayHeaderStreamID)
	if streamID == "" {
		t.Fatal("the frame did not identify its notification stream")
	}
	intake := controllerFeedIntake{ControllerFeedReceipt: bus.ControllerFeedReceipt{
		Recipient: holder, StreamID: streamID, Sequence: stored.Sequence,
	}}
	digest := fmt.Sprintf("%x", sha256.Sum256(shown))
	signed := func(data controllerFeedIntake, token, digest string) controllerFeedIntake {
		data.FrameDigest = digest
		proved := rig.caller.Signed(t, http.MethodPost, data.proofTarget(machine), token)
		data.Authorization, data.DPoP = proved.Header.Get("Authorization"), proved.Header.Get("DPoP")
		return data
	}
	otherToken := rig.namedToken("ses_edge_feed_other", project)
	otherProjectToken := rig.namedToken("ses_edge_feed_other_project", "INFRA")
	differentBytes := strings.Replace(string(shown), "Issue created", "Different content", 1)
	if differentBytes == string(shown) {
		t.Fatal("the payload mutation did not change the delivered bytes")
	}
	changedDigest := fmt.Sprintf("%x", sha256.Sum256([]byte(differentBytes)))
	altered := signed(intake, token, digest)
	altered.FrameDigest = changedDigest
	for _, row := range []struct {
		name, route string
		input       controllerFeedIntake
	}{
		{"unsigned edge request", project, intake},
		{"proof made by a different session", project, signed(intake, otherToken, digest)},
		{"proof made by a session of another project", project, signed(intake, otherProjectToken, digest)},
		{"correct proof sent on another project route", "INFRA", signed(intake, token, digest)},
		{"digest substituted after signing", project, altered},
		{"signed different bytes at the exact notification sequence", project, signed(intake, token, changedDigest)},
	} {
		request, cancel := context.WithTimeout(ctx, relayReceiptPublishBound)
		err := sendControllerFeedIntake(request, client, row.route, machine, row.input)
		cancel()
		if !errors.Is(err, errControllerFeedIntakeRefused) {
			t.Fatalf("%s answered %v, want an explicit refusal from the intake service", row.name, err)
		}
		if err := unrecorded(); err != nil {
			t.Fatalf("%s recorded a receipt or found no store it should: %v", row.name, err)
		}
	}
	withHeldRelayFrame(t, rig.relayRig, relayedFrame{seq: stored.Sequence, msg: &natsgo.Msg{Reply: wire.Reply}}, func(held *relayFrame) {
		held.acker = controllerFeedAckCheck{SessionAcker: held.acker, check: func() {
			if store != edgeReceiptStoreReady {
				if err := unrecorded(); err != nil {
					t.Errorf("the edge acked a feed whose receipt the store holds, or found no store it should: %v", err)
				}
				return
			}
			got, accepted, err := client.ReadControllerFeedReceipt(ctx, feedID)
			if err != nil || accepted.IsZero() || got != intake.ControllerFeedReceipt {
				t.Errorf("edge acked before the receipt was readable: %+v at %s (%v)", got, accepted, err)
			}
		}}
	})
	socket.pub(wire.Reply, bus.ControllerFeedAcceptedReply)
	proof := signed(intake, token, digest).controllerFeedProof
	encoded, err := json.Marshal(proof)
	if err != nil {
		t.Fatal(err)
	}
	socket.pub(wire.Reply, bus.ControllerFeedSignedReplyPrefix+string(encoded))
	if store != edgeReceiptStoreReady {
		settled := testwait.Until(t, "the edge to acknowledge the feed its session took, or to send the socket another frame", func() (string, bool) {
			if len(socket.frames) > 0 {
				return "another frame", true
			}
			info, err := rig.consumers.Info(ctx, holder)
			if err != nil {
				return err.Error(), false
			}
			return "acknowledged", info.NumAckPending == 0 && info.AckFloor.Stream >= stored.Sequence
		})
		if settled != "acknowledged" {
			t.Fatalf("after its session took feed %s at %d and the store kept no receipt, the edge sent %s, want the feed acknowledged and not sent again",
				feed.EventID, stored.Sequence, socket.next(time.Second).raw)
		}
		if err := unrecorded(); err != nil {
			t.Fatalf("after the edge acknowledged feed %s: %v, want no receipt", feed.EventID, err)
		}
		counted := 0
		if store == edgeReceiptStoreFull {
			counted = 1
		}
		requireFullReceiptsCounted(t, rig.harness, counted)
		later, laterSeq := rig.storeEvent(t, subject)
		next := socket.next(15 * time.Second)
		if sequence := natsgo.Header(next.Headers).Get(bus.RelayHeaderStreamSeq); sequence != strconv.FormatUint(laterSeq, 10) {
			t.Fatalf("after the refused receipt the edge sent %s, want the next message %s at %d", next.raw, later.EventID, laterSeq)
		}
		answer(socket, next)
		awaitAcked(t, rig.consumers, holder, laterSeq)
		return
	}
	awaitAcked(t, rig.consumers, holder, stored.Sequence)
	got, accepted, err := client.ReadControllerFeedReceipt(ctx, feedID)
	if err != nil || accepted.IsZero() || got != intake.ControllerFeedReceipt {
		t.Fatalf("edge receipt = %+v at %s (%v), want %+v", got, accepted, err, intake.ControllerFeedReceipt)
	}
}
