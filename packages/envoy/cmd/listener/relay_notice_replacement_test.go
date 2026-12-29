package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/testcheckout"
)

func previousNoticeBinary(t *testing.T) string {
	t.Helper()
	if binary := os.Getenv("ENVOY_NOTICE_PREVIOUS_BINARY"); binary != "" {
		return testcheckout.Runfile(binary)
	}
	source := testcheckout.Dir(t)
	dir := t.TempDir()
	replace := map[string]string{}
	for _, name := range []string{"relay_socket_notice.go", "relay_too_large.go"} {
		original, err := filepath.Abs(filepath.Join(source, name))
		if err != nil {
			t.Fatal(err)
		}
		text, err := os.ReadFile(original)
		if err != nil {
			t.Fatal(err)
		}
		changed := filepath.Join(dir, name)
		if err := os.WriteFile(changed, text, 0o600); err != nil {
			t.Fatal(err)
		}
		replace[original] = changed
	}
	patch, err := os.ReadFile(filepath.Join(source, "testdata", "notice-before-projection.patch"))
	if err != nil {
		t.Fatal(err)
	}
	command := exec.Command("patch", "--batch", "--forward", "--fuzz=0", "-p1", "-d", dir)
	command.Stdin = bytes.NewReader(patch)
	if output, err := command.CombinedOutput(); err != nil {
		t.Fatalf("restore the previous notice implementation: %v: %s", err, output)
	}
	overlay, err := json.Marshal(map[string]any{"Replace": replace})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "overlay.json")
	if err := os.WriteFile(path, overlay, 0o600); err != nil {
		t.Fatal(err)
	}
	return cmdtest.BuildCommand(t, cmdtest.Command{Name: "envoy-listener", Flags: []string{"-overlay", path}})
}

func TestAPublicMetadataNoticeArrivesOnceAfterTheOldSocketStops(t *testing.T) {
	t.Parallel()
	const session = "ses_public_notice_rollout"
	const limit = 64 << 10
	_, url := testnats.StartConfig(t, "max_payload: 65536\njetstream {}\n", []string{"-js"}, true)
	window := newNoticeAckWindow(t)
	relay := relayRigOver(t, newSessionConsumerRigWithConnections(t, relayRigClient(t, url), url, url, nil,
		[]bus.ConnectOption{bus.WithMaxPayloadCap(limit)}), url, relayPauseFirst, relayPauseMax, nil)
	window.configure(relay.relays)
	shortenEdgeNakLadder(relay.relays)
	relay.relays.setOwned(true)
	current := newRelaySocketReplica(t, url, relaySocketRigConfig{checkEvery: relaySocketTestCheck,
		connectOptions: []bus.ConnectOption{bus.WithMaxPayloadCap(limit)}})
	broker := ciphertokentest.NewStubBroker(t)
	caller := ciphertokentest.NewCaller(t)
	const token = "public-notice-rollout-token"
	broker.Says(token, relaySocketAnswer(session, caller.JKT(), time.Hour, "PUB"))
	listenertest.Provision(t, url, nil)
	old := startEdgeListenerProcess(t, previousNoticeBinary(t), url, "old-notice-socket", "PUB", broker.Server.URL, edgeAccountToken)
	old.waitHealthy(t)
	path := relaySocketPath(session)
	origin := "http://127.0.0.1:" + strconv.Itoa(old.port)
	signed := caller.Signed(t, http.MethodGet, origin+path, token)
	dialer := websocket.Dialer{Subprotocols: []string{relaySubprotocol}, HandshakeTimeout: 5 * time.Second}
	connection, response, err := dialer.Dial("ws"+strings.TrimPrefix(origin, "http")+path,
		http.Header{"Authorization": {signed.Header.Get("Authorization")}, "DPoP": {signed.Header.Get("DPoP")}})
	if err != nil {
		t.Fatalf("open old socket: %v (%s): %s", err, describeUpgrade(response), old.Output.String())
	}
	oldClient := startRelaySocketClient(t, connection)
	oldClient.subscribeOwn(session)
	relay.subscribe(t, consumerRegistration(session, "epoch-1"))
	window.require(t, relay.consumers, session)
	var stored contracts.Envelope
	subject := contracts.LegacyAgentSubject(session)
	build := func(title string) []byte {
		return routed(t, issueEvent("PUB", "issue.updated", map[string]any{
			"title":              title,
			"references_changed": []map[string]string{{"kind": "issue", "id": "PUB-2", "project": "PUB"}},
		}), subject, "public-notice-rollout")
	}
	data := build(bandText(t, func(title string) int { return len(build(title)) }, limit-64))
	if err := json.Unmarshal(data, &stored); err != nil {
		t.Fatal(err)
	}
	ack, err := relay.harness.client.JS().Publish(contracts.LegacyAgentSubject(session), data)
	if err != nil {
		t.Fatal(err)
	}
	old.WaitForOutput(t, "listener: the relay socket held a frame", withheldNoticeNotCanonical)
	if floor := ackFloorOf(t, relay.consumers, session); floor >= ack.Sequence {
		t.Fatalf("the old socket acknowledged held message %d at floor %d", ack.Sequence, floor)
	}
	select {
	case got := <-oldClient.frames:
		t.Fatalf("the old socket exposed the held notice: %s", got.raw)
	default:
	}
	old.Terminate(t)
	old.WaitExit(t, "replacement of the old notice socket")
	current.broker.Says(token, relaySocketAnswer(session, current.caller.JKT(), time.Hour, "PUB"))
	client := current.openWith(t, session, token)
	client.subscribeOwn(session)
	frame := client.next(listenerWaitBound(t))
	_, detail := decodeNotice(t, frame.data(t))
	if detail.StreamSeq != ack.Sequence || detail.Size >= len(data) || detail.EventID != stored.EventID {
		t.Fatalf("replacement did not deliver the projected notice of %d: %+v, original=%d", ack.Sequence, detail, len(data))
	}
	answer(client, frame)
	marker, markerSeq := relay.storeEvent(t, contracts.LegacyAgentSubject(session))
	next := client.next(listenerWaitBound(t))
	if item := envelopeOf(t, next); item.EventID != marker.EventID {
		t.Fatalf("replacement delivered the old event twice before its fence: %+v, want %s", item, marker.EventID)
	}
	answer(client, next)
	requireSettledBefore(t, relay.consumers, session, ack.Sequence, markerSeq)
	t.Logf("the old socket held event %d; its replacement delivered it once and acknowledged fence %d", ack.Sequence, markerSeq)
}

func TestANewRelayNoticeReachesANewerSocketWithThreeProjectScopes(t *testing.T) {
	t.Parallel()
	const session = "ses_three_scope_notice"
	const limit = 4 << 10
	url := testnats.URL(t)
	window := newNoticeAckWindow(t)
	projects := []string{"PUB", "MID"}
	grant, err := newEdgeGrant("test-machine", projects, metrics.New())
	if err != nil {
		t.Fatal(err)
	}
	relay := relayRigOver(t, newSessionConsumerRigWithConnections(t, relayRigClient(t, url), url, url, nil,
		[]bus.ConnectOption{bus.WithMaxPayloadCap(limit)}), url, relayPauseFirst, relayPauseMax, grant)
	rig := newEdgeRigServingOn(t, projects, relay, window.configure, shortenEdgeNakLadder)
	current := newRelaySocketReplica(t, url, relaySocketRigConfig{checkEvery: relaySocketTestCheck,
		connectOptions: []bus.ConnectOption{bus.WithMaxPayloadCap(limit)}})
	const token = "three-scope-token"
	current.broker.Says(token, relaySocketAnswer(session, current.caller.JKT(), time.Hour, "PUB"))
	client := current.openWith(t, session, token)
	client.subscribeOwn(session)
	requireStatus(t, rig.subscribe(t, rig.personToken(session, "PUB", "MID"), session), http.StatusOK, "register the intermediate relay scope")
	window.require(t, relay.consumers, session)
	subject := contracts.LegacyAgentSubject(session)
	data := routed(t, issueEvent("PUB", "issue.updated", map[string]any{
		"title": strings.Repeat("t", 2*limit), "blocked_by": []string{"PUB-2", "MID-3", "PRIV-4"},
	}), subject, "three-scope-notice")
	ack, err := relay.harness.client.JS().Publish(subject, data)
	if err != nil {
		t.Fatal(err)
	}
	frame := client.next(listenerWaitBound(t))
	_, detail := decodeNotice(t, frame.data(t))
	if detail.StreamSeq != ack.Sequence || detail.Size >= len(data) {
		t.Fatalf("the intermediate relay lost the original basis: %+v, original=%d", detail, len(data))
	}
	answer(client, frame)
	marker, markerSeq := relay.storeEvent(t, subject)
	next := client.next(listenerWaitBound(t))
	if envelopeOf(t, next).EventID != marker.EventID {
		t.Fatalf("the notice was delivered twice: %s", next.raw)
	}
	answer(client, next)
	requireSettledBefore(t, relay.consumers, session, ack.Sequence, markerSeq)
}
