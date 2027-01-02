package main

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/config"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/testnatsstream"
)

type windowSender interface {
	Connected() bool
	WindowUntil(deadline func() time.Time) envoybustest.Sender
}

// The boot's bus connections: a send through the outbox's reply path is answered under
// natsgrant.DispatchOutboxInbox of ENVOY_MACHINE_ID, and one through Dispatch's other publishing connection under nats.go's
// _INBOX., so the outbox's answers come where no session's grant publishes while the watches and
// the rest keep their inboxes. Each row reads the reply subject of its send as the server carries
// it, and its send is acknowledged. The exit's close ends both connections.
func TestOnlyTheOutboxsConnectionTakesDispatchsInbox(t *testing.T) {
	t.Parallel()
	srv, url := testnats.Start(t)
	envoybustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	admin := testnats.Connect(t, url)
	t.Cleanup(admin.Close)
	sends, err := admin.SubscribeSync(contracts.LegacyDispatchIssueSubject("T-1", ">"))
	if err != nil {
		t.Fatal(err)
	}
	if err := admin.Flush(); err != nil {
		t.Fatal(err)
	}
	state, exit := startWithOutbox(t, url)
	for _, row := range []struct {
		name   string
		sender windowSender
		prefix string
	}{
		{"the outbox's reply path", state.replyPath, natsgrant.DispatchOutboxInbox(testMachineID) + "."},
		{"Dispatch's publishing connection", state.natsClient, natsgo.InboxPrefix},
	} {
		testwait.Until(t, row.name+" connected", func() (bool, bool) { return true, row.sender.Connected() })
		item := contracts.Envelope{EventID: row.name, DedupeKey: row.name, Source: "dispatch", SourceEventID: row.name,
			Topic: contracts.LegacyDispatchIssueSubject("T-1", "message.created"), Payload: `{}`}
		if err := testwait.Receive(t, row.name+"'s acknowledged send", row.sender.WindowUntil(nil).PublishAsync(item)); err != nil {
			t.Fatalf("%s: send: %v", row.name, err)
		}
		msg, err := sends.NextMsgWithContext(testnats.Context(t))
		if err != nil {
			t.Fatalf("%s: read the send: %v", row.name, err)
		}
		if !strings.HasPrefix(msg.Reply, row.prefix) {
			t.Errorf("%s's send is answered on %q, want a reply subject under %q", row.name, msg.Reply, row.prefix)
		}
	}
	exit()
	closed := []string{"Client Closed"}
	testwait.Until(t, "the server to list one connection of dispatch and one of dispatch-outbox, each closed by its client", func() (map[string][]string, bool) {
		ends := map[string][]string{}
		for _, connection := range srv.Connections(t) {
			ends[connection.Name] = append(ends[connection.Name], connection.Reason)
		}
		return ends, slices.Equal(ends["dispatch"], closed) && slices.Equal(ends["dispatch-outbox"], closed)
	})
}

type laterConnection struct {
	name    string
	connect func() (closeConnection func(), err error)
}

func laterConnections(state *startupState) []laterConnection {
	return []laterConnection{
		{"dispatch-agent-stream", func() (func(), error) {
			_, closeConnection, _, err := state.openAgentStream(state.natsClient)
			return closeConnection, err
		}},
		{"dispatch-rooms", func() (func(), error) {
			state.connectRooms(auth.SingleSigningKey(multiprocessSigningKey))
			return state.closeRooms, nil
		}},
		{"dispatch-private-projects", func() (func(), error) {
			bucket, err := state.connectPrivateProjects()
			return closing(bucket, err)
		}},
		{"dispatch-intake", func() (func(), error) {
			client, err := state.connectIntake(envoybustest.WithWriteDeadline(delivery.IntakeWriteDeadline))("dispatch-intake")
			return closing(client, err)
		}},
	}
}

func closing(connection interface{ Close() }, err error) (closeConnection func(), _ error) {
	if err != nil {
		return nil, err
	}
	return connection.Close, nil
}

func (c laterConnection) open(t *testing.T) {
	t.Helper()
	closeConnection, err := c.connect()
	if err != nil {
		t.Fatalf("%s: connect: %v", c.name, err)
	}
	t.Cleanup(closeConnection)
}

func openAt(t *testing.T, servers ...*testnats.Server) map[string]bool {
	t.Helper()
	open := map[string]bool{}
	for _, srv := range servers {
		for _, connection := range srv.Connections(t) {
			if connection.Stop == nil {
				open[connection.Name] = true
			}
		}
	}
	return open
}

func testRoleCaller(t *testing.T, machineID string) dispatchenvoy.RoleCaller {
	t.Helper()
	caller, err := dispatchenvoy.NewRoleCaller(machineID)
	if err != nil {
		t.Fatal(err)
	}
	return caller
}

func startWithOutbox(t *testing.T, urls ...string) (state *startupState, exit func()) {
	t.Helper()
	return startWithOutboxOn(t, clock.Real(), urls...)
}

func startWithOutboxOn(t *testing.T, startClock clock.Clock, urls ...string) (state *startupState, exit func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	state = &startupState{ctx: ctx, cancel: cancel, runner: jobRunner{roles: workerRole}, env: envGetter(nil), boot: bootConfig{MachineID: testMachineID, RoleCaller: testRoleCaller(t, testMachineID)}, met: metrics.New(),
		natsTries: envoybustest.StartTries{Clock: startClock}, natsLog: envoybustest.Logger(t),
		envoyConfig: &config.EnvoyConfig{Envoy: config.EnvoySection{NatsURLs: urls}}}
	closeNATS := state.connectMessageBus()
	exit = sync.OnceFunc(func() {
		cancel()
		closeNATS()
	})
	t.Cleanup(exit)
	return state, exit
}

func TestEachConnectionOfTheStartIsUpWhenItReturnsWhileNATSAnswers(t *testing.T) {
	t.Parallel()
	srv, url := testnats.Start(t)
	envoybustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	state, _ := startWithOutbox(t, url)
	if open := openAt(t, srv); !open["dispatch"] || !open["dispatch-outbox"] {
		t.Errorf("once the message bus is connected, the server holds %v open, want dispatch and dispatch-outbox among them", slices.Sorted(maps.Keys(open)))
	}
	for _, connection := range laterConnections(state) {
		connection.open(t)
		if open := openAt(t, srv); !open[connection.name] {
			t.Errorf("once the connect of %s returned, the server holds %v open, want it among them", connection.name, slices.Sorted(maps.Keys(open)))
		}
	}
}

//nolint:paralleltest // it holds the later connections to 5 s of the wall clock.
func TestALaterConnectionOfTheStartGoesToTheServerThatTheFirstIsOn(t *testing.T) {
	const try = 5 * time.Second
	silent, silentURL := testnats.Start(t)
	thaw := silent.Freeze(t)
	t.Cleanup(thaw)
	answering, url := testnats.Start(t)
	envoybustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	state, _ := startWithOutbox(t, silentURL, url)
	later := laterConnections(state)
	began := time.Now()
	for _, connection := range later {
		connection.open(t)
	}
	if took := time.Since(began); took >= try {
		t.Errorf("the start's %d later connections returned %s after the first of them began, want less than %s: a first try against the silent server lasts %s", len(later), took.Round(time.Millisecond), try, try)
	}
	open := openAt(t, answering)
	for _, connection := range later {
		if !open[connection.name] {
			t.Errorf("once each connect returned, the server that answers holds %v open, want %s among them", slices.Sorted(maps.Keys(open)), connection.name)
		}
	}
}

//nolint:paralleltest // each row holds the later connections to 5 s or 10 s of the wall clock.
func TestASilentNATSHoldsNoLaterConnectionOfTheStart(t *testing.T) {
	const try = 5 * time.Second
	for _, row := range []struct {
		name        string
		servers     int
		beforeStart bool
		sinceStart  time.Duration
		within      time.Duration
	}{
		{"silent from the start", 1, true, 0, try},
		{"silent from the start at two addresses", 2, true, 0, try},
		{"silent after the first connection", 1, false, 0, 2 * try},
		{"silent after the first connection, 12 s into the start", 1, false, 12 * time.Second, try},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			servers, urls := make([]*testnats.Server, row.servers), make([]string, row.servers)
			for index := range servers {
				servers[index], urls[index] = testnats.Start(t)
				envoybustest.ProvisionStream(t, urls[index:index+1], testnatsstream.Settings{})
			}
			var thaws []func()
			freeze := func() {
				for _, srv := range servers {
					thaw := srv.Freeze(t)
					t.Cleanup(thaw)
					thaws = append(thaws, thaw)
				}
			}
			if row.beforeStart {
				freeze()
			}
			startClock := clocktest.New(time.Now())
			starting := time.Now()
			state, _ := startWithOutboxOn(t, startClock, urls...)
			if took, waits := time.Since(starting), time.Duration(row.servers)*try+startStreamCheck+natsAccessStartWait; took >= waits+try {
				t.Errorf("the start's own connections returned %s after it began, want less than %s and one more try: a first try at each address, the wait for the stream and the one for the rights", took.Round(time.Millisecond), waits)
			}
			if !row.beforeStart {
				freeze()
			}
			startClock.Advance(row.sinceStart)
			later := laterConnections(state)
			began := time.Now()
			for _, connection := range later {
				connection.open(t)
			}
			if took := time.Since(began); took >= row.within {
				t.Errorf("the start's %d later connections returned %s after the first of them began, want less than %s: a first try against a silent server lasts %s", len(later), took.Round(time.Millisecond), row.within, try)
			}
			for _, thaw := range thaws {
				thaw()
			}
			testwait.Until(t, "the first connection and the outbox's to be up once the server answers", func() (string, bool) {
				publisher, outbox := state.natsClient.Connection().IsConnected(), state.replyPath.Status().Up
				return fmt.Sprintf("dispatch %t, dispatch-outbox %t", publisher, outbox), publisher && outbox
			})
			for _, connection := range later {
				testwait.Until(t, connection.name+" to be open at the server once it answers", func() ([]string, bool) {
					open := openAt(t, servers...)
					return slices.Sorted(maps.Keys(open)), open[connection.name]
				})
			}
		})
	}
}
