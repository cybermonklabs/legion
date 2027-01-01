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

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/listenertest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/testcheckout"
	"github.com/gorilla/websocket"
)

func previousNoticeBinary(t *testing.T) string {
	t.Helper()
	if root := os.Getenv("TEST_SRCDIR"); root != "" {
		binary := os.Getenv("ENVOY_NOTICE_PREVIOUS_BINARY")
		if binary == "" {
			t.Fatal("ENVOY_NOTICE_PREVIOUS_BINARY is unset; Bazel must supply the listener with the previous notice code")
		}
		return filepath.Join(root, filepath.FromSlash(binary))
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

func openPreviousNoticeSocket(t *testing.T, url, session, token string) (*listenerProcess, *relaySocketClient) {
	t.Helper()
	broker := ciphertokentest.NewStubBroker(t)
	caller := ciphertokentest.NewCaller(t)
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
	client := startRelaySocketClient(t, connection)
	client.subscribeOwn(session)
	return old, client
}

func requireHeldByTheOldSocket(t *testing.T, old *listenerProcess, client *relaySocketClient, consumers *bus.SessionConsumers, session string, seq uint64) {
	t.Helper()
	old.WaitForOutput(t, "listener: the relay socket held a frame", withheldNoticeNotCanonical)
	if floor := ackFloorOf(t, consumers, session); floor >= seq {
		t.Fatalf("the old socket acknowledged held message %d at floor %d", seq, floor)
	}
	select {
	case got := <-client.frames:
		t.Fatalf("the old socket exposed the held notice: %s", got.raw)
	default:
	}
}

func requireFenceNext(t *testing.T, relay *relayRig, client *relaySocketClient, session string, seq uint64) {
	t.Helper()
	marker, markerSeq := relay.storeEvent(t, contracts.LegacyAgentSubject(session))
	next := client.next(listenerWaitBound(t))
	if item := envelopeOf(t, next); item.EventID != marker.EventID {
		t.Fatalf("the socket sent %+v before the fence %s, want nothing before it", item, marker.EventID)
	}
	answer(client, next)
	requireSettledBefore(t, relay.consumers, session, seq, markerSeq)
}

func TestAnEdgeRelaysNoticeArrivesOnceAcrossTheOldSocketsReplacement(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name                  string
		registered, blockedBy []string
		held                  bool
	}{
		{"an event that the old socket's token sees whole", []string{"MID", "PUB"}, []string{"PUB-3"}, false},
		{"an event that the relay cuts as the old socket's token does", []string{"PUB"}, []string{"PUB-3", "MID-4"}, false},
		{"an event that only the old socket's token cuts", []string{"MID", "PUB"}, []string{"PUB-3", "MID-4"}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const session, token = "ses_edge_notice_rollout", "edge-notice-rollout-token"
			const limit = 64 << 10
			_, url := testnats.StartConfig(t, "max_payload: 65536\njetstream {}\n", []string{"-js"}, true)
			window := newNoticeAckWindow(t)
			projects := []string{"MID", "PUB"}
			grant, err := newEdgeGrant("test-machine", projects, metrics.New())
			if err != nil {
				t.Fatal(err)
			}
			capped := []bus.ConnectOption{bus.WithMaxPayloadCap(limit)}
			relay := relayRigOver(t, newSessionConsumerRigWithConnections(t, relayRigClient(t, url), url, url, nil, capped),
				url, relayPauseFirst, relayPauseMax, grant)
			rig := newEdgeRigServingOn(t, projects, relay, window.configure, shortenEdgeNakLadder)
			current := newRelaySocketReplica(t, url, relaySocketRigConfig{checkEvery: relaySocketTestCheck, connectOptions: capped})
			old, oldClient := openPreviousNoticeSocket(t, url, session, token)
			requireStatus(t, rig.subscribe(t, rig.personToken(session, row.registered...), session), http.StatusOK, "register the row's projects with the edge relay")
			window.require(t, relay.consumers, session)
			subject := contracts.LegacyAgentSubject(session)
			build := func(title string) []byte {
				return dispatchEventFrame(t, "PUB", "issue.updated", map[string]any{
					"title": title, "blocked_by": row.blockedBy,
					"references_changed": []map[string]string{{"kind": "issue", "id": "PUB-2", "project": "PUB"}},
				}, subject, "edge-notice-rollout")
			}
			data := build(bandText(t, func(title string) int { return len(build(title)) }, limit-64))
			ack, err := relay.harness.client.JS().Publish(subject, data)
			if err != nil {
				t.Fatal(err)
			}
			if row.held {
				requireHeldByTheOldSocket(t, old, oldClient, relay.consumers, session, ack.Sequence)
			} else {
				frame := oldClient.next(listenerWaitBound(t))
				relayed := crossedCut(t, session, subject, data, row.registered...)
				if _, detail := decodeNotice(t, frame.data(t)); detail.StreamSeq != ack.Sequence || detail.Size != len(relayed) {
					t.Fatalf("the old socket sent %+v, want the edge relay's own notice of the %d bytes that the registration sees at %d", detail, len(relayed), ack.Sequence)
				}
				answer(oldClient, frame)
				requireFenceNext(t, relay, oldClient, session, ack.Sequence)
			}
			old.Terminate(t)
			old.WaitExit(t, "replacement of the old notice socket")
			current.broker.Says(token, relaySocketAnswer(session, current.caller.JKT(), time.Hour, "PUB"))
			client := current.openWith(t, session, token)
			client.subscribeOwn(session)
			if row.held {
				frame := client.next(listenerWaitBound(t))
				if _, detail := decodeNotice(t, frame.data(t)); detail.StreamSeq != ack.Sequence || detail.Size >= len(data) {
					t.Fatalf("the replacement sent %+v, want the notice of %d with a size below the %d stored bytes", detail, ack.Sequence, len(data))
				}
				client.pub(frame.Reply, bus.RelayReplyDone)
			}
			requireFenceNext(t, relay, client, session, ack.Sequence)
		})
	}
}

func TestAnOlderRelaysNoticeShowsNothingThatEitherSideHides(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		ids  []string
		held bool
	}{
		{"a notice as long as that of the token's cut comes as it is", []string{"MID-1", "ALT-1"}, false},
		{"any other waits until a newer relay has the session", []string{"MID-1", "ALT-1", "ALT-2"}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			const session, limit = "ses_older_relay_rollout", 64 << 10
			_, url := testnats.StartConfig(t, "max_payload: 65536\njetstream {}\n", []string{"-js"}, true)
			rig := newCrossedNoticeRig(t, url, limit, session, []string{"ALT", "PUB"}, []string{"MID", "PUB"})
			listenertest.Provision(t, url, nil)
			old := startEdgeListenerProcess(t, previousNoticeBinary(t), url, "old-notice-relay", strings.Join(rig.registered, ","), rig.edge.broker.Server.URL, edgeAccountToken)
			old.waitHealthy(t)
			if status, body := edgeProcessCall(t, rig.edge.caller, old, rig.edge.personToken(session, rig.registered...), http.MethodPost, "/v1/interests/subscribe", consumerRegistration(session, "epoch-1")); status != http.StatusOK {
				t.Fatalf("register the session with the old relay: status %d %s", status, body)
			}
			subject, streamID := contracts.LegacyAgentSubject(session), rig.relay.streamID(t)
			title := bandText(t, func(title string) int {
				return headerSize(crossedHeader(subject, streamID, 1)) + len(crossedCut(t, session, subject, crossedEvent(t, subject, title, row.ids...), rig.registered...))
			}, limit+crossedNoticeMargin)
			seq := rig.store(t, crossedEvent(t, subject, title, row.ids...))
			relayed := nextRelayed(t, rig.relayed)
			if _, named := relayed.Header[bus.RelayHeaderProjects]; named || !relayNoticeClaimed(relayed.Data) {
				t.Fatalf("UNKNOWN: the old relay sent %.300s under %v, want its notice without %s", relayed.Data, relayed.Header, bus.RelayHeaderProjects)
			}
			want := relayed.Data
			if row.held {
				testwait.Eventually(t, "the newer socket to hold the old relay's notice", func() bool {
					return len(edgeSessionLogLines(rig.socket.logs.String(), "WARN", "listener: the relay socket held a frame", session)) > 0
				})
				if floor := ackFloorOf(t, rig.relay.consumers, session); floor >= seq {
					t.Fatalf("the newer socket acknowledged held message %d at floor %d", seq, floor)
				}
				old.Terminate(t)
				old.WaitExit(t, "replacement of the old notice relay")
				rig.register(t)
				want = crossedEvent(t, subject, title)
			}
			frame := rig.client.next(listenerWaitBound(t))
			shown := frame.data(t)
			requireNothingHidden(t, shown, row.ids...)
			if !bytes.Equal(shown, want) {
				t.Fatalf("the newer socket sent %.600s, want %.600s", shown, want)
			}
			answer(rig.client, frame)
			requireFenceNext(t, rig.relay, rig.client, session, seq)
		})
	}
}

func TestANewRelayNoticeReachesANewerSocketWithThreeProjectScopes(t *testing.T) {
	t.Parallel()
	const session = "ses_three_scope_notice"
	const limit = 4 << 10
	url := testnats.URL(t)
	window := newNoticeAckWindow(t)
	projects := []string{"MID", "PUB"}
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
	requireStatus(t, rig.subscribe(t, rig.personToken(session, projects...), session), http.StatusOK, "register the intermediate relay scope")
	window.require(t, relay.consumers, session)
	subject := contracts.LegacyAgentSubject(session)
	data := dispatchEventFrame(t, "PUB", "issue.updated", map[string]any{
		"title": strings.Repeat("t", 2*limit), "blocked_by": []string{"PUB-2", "MID-3", "PRIV-4"},
	}, subject, "three-scope-notice")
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
	requireFenceNext(t, relay, client, session, ack.Sequence)
}
