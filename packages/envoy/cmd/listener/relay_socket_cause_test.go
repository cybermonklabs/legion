package main

import (
	"context"
	"io/fs"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/gorilla/websocket"
)

func requireRelaySocketEndLine(t *testing.T, rig *relaySocketRig, client *relaySocketClient, session, reason, want string) map[string]any {
	t.Helper()
	if code, got := client.closeCode(testwait.UntilGiveUp(t)); code != websocket.CloseTryAgainLater || got != reason {
		t.Fatalf("the socket closed %d %q, want %d %q", code, got, websocket.CloseTryAgainLater, reason)
	}
	var said []string
	var line map[string]any
	written := 0
	for _, record := range warnLinesNaming(rig.logs.String(), session) {
		message, _ := record["msg"].(string)
		said = append(said, message)
		if message == want {
			line = record
			written++
		}
	}
	if written != 1 {
		t.Fatalf("the socket logged %q as it closed, want %q once", said, want)
	}
	return line
}

func TestARelaySocketWhoseNATSClientIsClosedNamesTheClosedClient(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	rig := newRelaySocketReplica(t, url, relaySocketRigConfig{checkEvery: time.Hour})
	const session = "ses_edge_closed_client"
	client, _ := rig.open(t, session)
	rig.client.Close()
	client.sub(1, bus.DeliverSubject(session))
	line := requireRelaySocketEndLine(t, rig, client, session, relaySocketReasonNATSUnavailable,
		"listener: the relay socket found the listener's NATS client draining or closed; it is closed")
	if line["step"] != "subscribe" {
		t.Errorf("the socket named the step %v, want %q", line["step"], "subscribe")
	}
}

func TestARelaySocketWhosePayloadNATSRefusesNamesThePayload(t *testing.T) {
	t.Parallel()
	const maxPayload = 40
	_, url := testnats.StartConfig(t, "max_payload: 40\n", []string{"-js"}, true)
	rig := newRelaySocketReplica(t, url, relaySocketRigConfig{checkEvery: time.Hour})
	const session = "ses_edge_payload_refused"
	client, _ := rig.open(t, session)
	proof := bus.RelayReplyPrefix + "edge-a.run." + session + ".first.ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	claim := relayFirstHandlingPrefix + "09cfdc3a-615f-4751-b4b8-0a4a6ac331c8"
	if !relayProofOf(proof, session) || len(claim) <= maxPayload {
		t.Fatalf("the claim of %d bytes on %s is no first-handling proof of %s past the server's max payload of %d bytes", len(claim), proof, session, maxPayload)
	}
	client.pub(proof, claim)
	line := requireRelaySocketEndLine(t, rig, client, session, relaySocketReasonNATSUnavailable,
		"listener: the relay socket could not publish a payload larger than NATS allows; it is closed")
	if line["step"] != "publish a receipt" {
		t.Errorf("the socket named the step %v, want %q", line["step"], "publish a receipt")
	}
}

type unreadableAccount struct {
	unreadable atomic.Bool
}

func (a *unreadableAccount) Read() (string, error) {
	if a.unreadable.Load() {
		return "", &ciphertoken.AccountTokenError{Setting: EnvBrokerAccountTokenFile, Path: "/var/run/secrets/broker/token", Err: fs.ErrNotExist}
	}
	return "listener-account-token", nil
}

func TestARelaySocketThatCannotReadItsAccountTokenNamesTheRead(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	account := &unreadableAccount{}
	rig := newRelaySocketReplica(t, url, relaySocketRigConfig{checkEvery: relaySocketTestCheck, account: account})
	const session = "ses_edge_account_unread"
	client, _ := rig.open(t, session)
	account.unreadable.Store(true)
	rig.clock.advance(oauthwire.MaxValidFor + time.Second)
	requireRelaySocketEndLine(t, rig, client, session, relaySocketReasonBrokerUnavailable,
		"listener: the relay socket could not read the listener's account token, so it could not ask the broker about its token; it is closed")
}

func TestARelaySocketWhoseBrokerWaitRanOutNamesTheWait(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	rig := newRelaySocketReplica(t, url, relaySocketRigConfig{checkEvery: relaySocketTestCheck, checkContext: func() (context.Context, context.CancelFunc) {
		return context.WithDeadline(context.Background(), time.Now())
	}})
	const session = "ses_edge_broker_wait_ran_out"
	client, _ := rig.open(t, session)
	rig.clock.advance(oauthwire.MaxValidFor + time.Second)
	requireRelaySocketEndLine(t, rig, client, session, relaySocketReasonBrokerUnavailable,
		"listener: the relay socket's wait for the broker's answer about its token ran out; it is closed")
}
