package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/config"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

const mainsTenTries = 10 * time.Second

func TestALaterConnectBegunNearTheCredentialBoundKeepsMainsTenTries(t *testing.T) {
	t.Parallel()
	seed, _ := testnats.User(t)
	start, clock := heldStart(t, seed)
	start.once.Do(func() { start.began = clock.fake.Now().Add(-listenerCredentialWait + 500*time.Millisecond) })
	cfg := config.Service{MachineID: "start-near-the-bound", NATSURLs: []string{"nats://" + testport.Refused(t)}, NATSReplicas: 1}
	type outcome struct {
		client *bus.Client
		err    error
	}
	returned := make(chan outcome, 1)
	clock.goStart(func() {
		client, _, err := bus.ConnectRoleLane(cfg.NATSURLs, cfg.MachineID, func(*nats.Msg) {}, start.options()...)
		returned <- outcome{client, err}
	})
	got, waits := heldFinish(t, clock, returned, "the role lane's connect", mainsTenTries)
	if got.err == nil {
		got.client.Close()
		t.Fatalf("the role lane connected to a port where nothing listens, %s after it began on the start's clock", clock.since())
	}
	t.Logf("the role lane's connect ended: %v", got.err)
	if want := slices.Repeat([]time.Duration{time.Second}, 10); !slices.Equal(waits, want) || clock.since() != mainsTenTries {
		t.Fatalf("the role lane's connect, begun with half a second of the start's bound left, waited %v and ended %s after it began on the start's clock, want main's ten waits %v, ending at %s: error %v", waits, clock.since(), want, mainsTenTries, got.err)
	}
	if refusal := start.refusal.Load(); refusal != nil {
		t.Fatalf("the start reported a refused dial as a refusal of its credential: %s", *refusal)
	}
}

func relayHolding(t *testing.T, uri, name string) (relayed string, reached <-chan struct{}, release func()) {
	t.Helper()
	server, err := url.Parse(uri)
	if err != nil {
		t.Fatalf("read the NATS URL %q the relay forwards to: %v", uri, err)
	}
	listener, err := testport.ListenLoopback()
	if err != nil {
		t.Fatalf("listen for the relay: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	held, released := make(chan struct{}), make(chan struct{})
	reach, release := sync.OnceFunc(func() { close(held) }), sync.OnceFunc(func() { close(released) })
	t.Cleanup(release)
	forward := func(client net.Conn) {
		defer func() { _ = client.Close() }()
		upstream, err := net.Dial("tcp", server.Host)
		if err != nil {
			return
		}
		defer func() { _ = upstream.Close() }()
		go func() {
			_, _ = io.Copy(client, upstream)
			_ = client.Close()
		}()
		sent := bufio.NewReader(client)
		connect, err := sent.ReadString('\n')
		if err != nil {
			return
		}
		if strings.Contains(connect, `"name":"`+name) {
			reach()
			<-released
		}
		if _, err := io.WriteString(upstream, connect); err != nil {
			return
		}
		_, _ = io.Copy(upstream, sent)
	}
	go func() {
		for {
			client, err := listener.Accept()
			if err != nil {
				return
			}
			go forward(client)
		}
	}()
	through := *server
	through.Host = listener.Addr().String()
	return through.String(), held, release
}

func TestAStartingListenerTakesNoRoleMessageBeforeItCanDecideIt(t *testing.T) {
	t.Parallel()
	_, uri := testnats.Start(t)
	listenertest.Provision(t, uri, nil)
	conn := testnats.Connect(t, uri)
	const unheld = "start-moment"
	role := contracts.RoleTopicPrefix + unheld
	item := contracts.MessageEnvelope(contracts.Message{Text: "approved, go ahead"}, role, "start-moment")
	message := marshalListenerEnvelope(t, item)
	keeps, err := conn.SubscribeSync(bus.KeptRoleSubject(unheld))
	if err != nil {
		t.Fatalf("subscribe to the copies kept for %s: %v", role, err)
	}
	relayed, reached, release := relayHolding(t, uri, "envoy-session-consumers")
	listener := startListenerProcessAsIs(t, cmdtest.Build(t, "envoy-listener"), relayed, "start-moment")
	select {
	case <-reached:
	case <-listener.Exited:
		t.Fatalf("the listener exited before it opened its session-consumer connection:\n%s", listener.Output.String())
	case <-testwait.Context(t).Done():
		t.Fatalf("the listener never opened its session-consumer connection:\n%s", listener.Output.String())
	}

	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	go func() {
		select {
		case <-listener.Exited:
			cancel()
		case <-ctx.Done():
		}
	}()
	if _, err := conn.RequestWithContext(ctx, role, message); !errors.Is(err, nats.ErrNoResponders) {
		t.Fatalf("a role message sent before the listener had opened its session-consumer connection got %v, want %v: the listener took it, and its state is %v\n%s",
			err, nats.ErrNoResponders, listener.Cmd.ProcessState, listener.Output.String())
	}

	release()
	listener.waitHealthy(t)
	if err := conn.Publish(role, message); err != nil {
		t.Fatalf("publish the role message to the started listener: %v", err)
	}
	kept, err := keeps.NextMsgWithContext(ctx)
	if err != nil {
		t.Fatalf("the started listener kept no copy of the message to a role that nobody holds: %v\n%s", err, listener.Output.String())
	}
	var copied contracts.Envelope
	if err := json.Unmarshal(kept.Data, &copied); err != nil || copied.EventID != item.EventID {
		t.Fatalf("the started listener kept %s (%v), want the message of the event %s", kept.Data, err, item.EventID)
	}
}
