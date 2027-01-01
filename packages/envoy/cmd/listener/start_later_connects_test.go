package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cmdtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/config"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/listenertest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testport"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const laterStepWatchdog = time.Minute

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

func TestALaterStepThatFailsAfterItsConnectGotInNamesNoCredential(t *testing.T) {
	t.Parallel()
	seed, public := testnats.User(t)
	_, fallback := testnats.User(t)
	server, uri := testnats.StartConfig(t, nkeyAuthorization(t, fallback), []string{"-js"}, true)
	cfg := config.Service{MachineID: "start-later-step", NATSURLs: []string{uri}, NATSReplicas: 1}
	start, clock := heldStart(t, seed)
	base := serveStartRoutes(t, start)
	var logs logtest.Buffer
	returned := make(chan roleLane, 1)
	clock.goStart(func() {
		returned <- startRoleLane(cfg, nil, func(*nats.Msg) {}, nil, metrics.New(), logging.NewWithWriter("test", &logs), start)
	})
	w, early, first := heldNext(t, clock, returned, "the role lane's step")
	if first {
		early.stopWatch()
		early.client.Close()
		t.Fatalf("the role lane's step returned before the server admitted its nkey")
	}
	if status, fields := probe(t, base, "/healthz"); status != http.StatusServiceUnavailable || fields["status"] != "unhealthy" {
		t.Fatalf("/healthz answered %d %v while the role lane's connect waited out a refusal of its nkey, want 503 unhealthy", status, fields)
	}
	refusesRoleLane := fmt.Sprintf("{nkey: %q, permissions: {subscribe: {deny: [%q]}}}", public, contracts.RoleTopicPrefix+">")
	if err := server.Reload(t, nkeyAuthorization(t, fallback, refusesRoleLane)); err != nil {
		t.Fatalf("reload the server with the nkey admitted and its role-lane subscription refused: %v", err)
	}
	w.end()
	var refused []map[string]any
	if !testwait.Holds(laterStepWatchdog, 100*time.Millisecond, func() bool {
		if refused = linesIn(logs.String(), roleLaneRefusedLine, map[string]any{"level": "ERROR"}); len(refused) > 0 {
			return true
		}
		if held := clock.armed(); held != nil {
			t.Fatalf("the role lane's step asked for a wait of %s at %s on its clock after the server admitted its nkey, want its connect to get in and the grant to refuse its subscription", held.wait, held.at)
		}
		return false
	}) {
		t.Fatalf("watchdog: the role lane's step logged no %q within %s of the server admitting its nkey:\n%s", roleLaneRefusedLine, laterStepWatchdog, logs.String())
	}
	t.Logf("the role lane's try failed after its connect got in: %v", refused[0])
	if status, fields := probe(t, base, "/healthz"); status != http.StatusServiceUnavailable || fields["status"] != "starting" {
		t.Errorf("/healthz after the role lane's connect got in and its subscription failed = %d %v, want 503 starting", status, fields)
	}
	if _, named := refused[0]["nats_credential"]; named || strings.Contains(logs.String(), public) {
		t.Errorf("the line of the refused subscription, %v, names the credential, though its connect got in and the step failed afterwards", refused[0])
	}
	if err := server.Reload(t, nkeyAuthorization(t, fallback, nkeyUser(public))); err != nil {
		t.Fatalf("reload the server with the nkey admitted and its role-lane subscription granted: %v", err)
	}
	lane, _ := heldFinish(t, clock, returned, "the role lane's step", w.at+laterStepWatchdog)
	lane.stopWatch()
	lane.client.Close()
}

const laterConnectRefusedFor = 15 * time.Second

func TestTheListenerStartWaitsOutACredentialRefusalAtItsLaterConnects(t *testing.T) {
	t.Parallel()
	logger := logging.NewWithWriter("test", io.Discard)
	for _, row := range []struct {
		name    string
		connect func(cfg config.Service, client *bus.Client, start *natsStart) (func(), error)
	}{
		{
			name: "the role lane",
			connect: func(cfg config.Service, _ *bus.Client, start *natsStart) (func(), error) {
				lane := startRoleLane(cfg, nil, func(*nats.Msg) {}, nil, metrics.New(), logger, start)
				return func() { lane.stopWatch(); lane.client.Close() }, nil
			},
		},
		{
			name: "the session-consumer connection",
			connect: func(cfg config.Service, client *bus.Client, start *natsStart) (func(), error) {
				delivery, err := startSessionDelivery(cfg, bus.SessionConsumerInactiveThreshold, client, logger, nil, start)
				if err != nil {
					return nil, err
				}
				return delivery.close, nil
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			type connected struct {
				client *bus.Client
				err    error
			}
			mainClient := make(chan connected, 1)
			var mainBegun, mainSettled bool
			t.Cleanup(func() {
				if !mainBegun || mainSettled {
					return
				}
				if late := testwait.Receive(t, "the start's main client to return once the test's server stopped", mainClient); late.client != nil {
					late.client.Close()
				}
			})
			seed, public := testnats.User(t)
			_, fallback := testnats.User(t)
			server, uri := testnats.StartConfig(t, nkeyAuthorization(t, fallback, nkeyUser(public)), []string{"-js"}, true)
			cfg := config.Service{MachineID: "start-later-connects", NATSURLs: []string{uri}, NATSReplicas: 1}
			start, clock := heldStart(t, seed)
			base := serveStartRoutes(t, start)
			mainBegun = true
			clock.goStart(func() {
				client, err := connectListenerBus(cfg, nil, listenerTryInstance, start)
				mainClient <- connected{client, err}
			})
			held, opened, connectedFirst := heldNext(t, clock, mainClient, "the start's main client")
			if !connectedFirst {
				t.Fatalf("the start's main client asked for a wait of %s at %s on its clock while the server admitted its nkey, want it to connect at its first try", held.wait, held.at)
			}
			mainSettled = true
			if opened.err != nil {
				t.Fatalf("the start's main client did not connect while the server admitted its nkey: %v", opened.err)
			}
			client := opened.client
			t.Cleanup(client.Close)

			if err := server.Reload(t, nkeyAuthorization(t, fallback)); err != nil {
				t.Fatalf("reload the server without the listener's nkey: %v", err)
			}
			type outcome struct {
				closer func()
				err    error
			}
			began := clock.since()
			returned := make(chan outcome, 1)
			clock.goStart(func() {
				closer, err := row.connect(cfg, client, start)
				returned <- outcome{closer, err}
			})
			what := row.name + "'s connect"
			for {
				w, got, first := heldNext(t, clock, returned, what)
				if first {
					if got.closer != nil {
						got.closer()
					}
					t.Fatalf("%s returned %s after it began on the start's clock, while the server refused the nkey and before it admitted it again: %v", what, clock.since()-began, got.err)
				}
				if !w.endsPast(began + laterConnectRefusedFor) {
					w.end()
					continue
				}
				if status, fields := probe(t, base, "/healthz"); status != http.StatusServiceUnavailable || !strings.Contains(fmt.Sprint(fields["error"]), authorizationViolation) {
					t.Fatalf("/healthz answered %d %v while %s waited out a refusal, want 503 naming %q", status, fields, what, authorizationViolation)
				}
				if err := server.Reload(t, nkeyAuthorization(t, fallback, nkeyUser(public))); err != nil {
					t.Fatalf("reload the server with the listener's nkey: %v", err)
				}
				w.end()
				break
			}
			got, _ := heldFinish(t, clock, returned, what, began+laterConnectRefusedFor+laterStepWatchdog)
			if got.err != nil {
				t.Fatalf("%s returned %v %s after it began on the start's clock, want it to connect once the server admits the nkey again", what, got.err, clock.since()-began)
			}
			t.Cleanup(got.closer)
			requireStarting(t, base, "after "+what)
		})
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

func TestTheStartsLastLineNamesTheCredentialOnlyAfterARefusal(t *testing.T) {
	t.Parallel()
	seed, public := testnats.User(t)
	environment := testnats.SeedOnly(seed)
	start := newNATSStart(listenerCredentialWait)
	failed := errors.New("ensure stream ENVOY_NOTIFICATIONS: ENVOY_NATS_REPLICAS=3: replicas > 1 not supported in non-clustered mode")
	line := startFailureLine(failed, start, environment)
	if want := "connect to NATS and reconcile the " + bus.Stream + " stream: " + failed.Error(); !strings.HasPrefix(line, want) {
		t.Fatalf("the start's last line is %q, want it to begin %q", line, want)
	}
	if strings.Contains(line, public) || strings.Contains(line, "credential") {
		t.Fatalf("the start's last line %q names the credential, though nothing refused it", line)
	}
	if attrs := start.refusedCredential(environment); len(attrs) != 0 {
		t.Fatalf("a start that met no refusal adds %v to the line that ends it, want nothing", attrs)
	}

	start.refused(errors.New("nats: Authorization Violation"))
	line = startFailureLine(errors.New("bus: the NATS server still refused the credential when the start's 3m0s wait ran out: nats: Authorization Violation"), start, environment)
	if !strings.Contains(line, "the NATS credential: nkey user "+public) {
		t.Fatalf("the start's last line %q does not name the credential the server refused, nkey user %s", line, public)
	}
	if attrs := start.refusedCredential(environment); len(attrs) != 1 || attrs[0].Key != "nats_credential" || attrs[0].Value.String() != "nkey user "+public {
		t.Fatalf("a start that met a refusal adds %v to the line that ends it, want nats_credential=nkey user %s", attrs, public)
	}
}
