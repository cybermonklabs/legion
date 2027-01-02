package main

import (
	"context"
	"errors"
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
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/config"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/testnatsstream"
	"github.com/sjawhar/envoy/topology"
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
		{"the outbox's reply path", state.replyPath, natsgrant.DispatchOutboxInbox("host.example") + "."},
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

// The outbox publishes and reads its kept lanes on a connection of its own. A stored message that the
// stream's leader cannot read and a publish that the full stream refuses there count on the counters
// Dispatch exports, as they do on its first connection.
func TestTheOutboxsConnectionCountsOnDispatchsCounters(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	envoybustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	reads := envoybustest.StartUnreadableReads(t, url)
	admin := testnats.Connect(t, url)
	t.Cleanup(admin.Close)
	registry := metrics.New()
	ctx, cancel := context.WithCancel(t.Context())
	state := &startupState{ctx: ctx, cancel: cancel, runner: jobRunner{roles: workerRole}, env: envGetter(nil), boot: bootConfig{MachineID: "counted.example"}, met: registry,
		envoyConfig: &config.EnvoyConfig{Envoy: config.EnvoySection{NatsURLs: []string{reads.URL()}}}}
	closeNATS := state.connectMessageBus()
	t.Cleanup(func() {
		cancel()
		closeNATS()
	})
	testwait.Until(t, "the outbox's reply path confirmed", func() (bool, bool) { return true, state.replyPath.Connected() })
	topic := contracts.LegacyDispatchIssueSubject("T-1", "message.created")
	send := func(id string) error {
		return testwait.Receive(t, "the outbox's send "+id, state.replyPath.WindowUntil(nil).PublishAsync(
			contracts.Envelope{EventID: id, DedupeKey: id, Source: "dispatch", SourceEventID: id, Topic: topic, Payload: `{}`}))
	}
	if err := send("counted-stored"); err != nil {
		t.Fatalf("the send that the stream has room for: %v", err)
	}
	reads.Fail(envoybustest.NextRead, topic, -1)
	if _, err := state.replyPath.NextStoredMessage(testwait.Context(t), topic, 1); !errors.Is(err, envoybustest.ErrUnreadableSubject) {
		t.Fatalf("the outbox's read of a message that the leader cannot read = %v, want envoybustest.ErrUnreadableSubject", err)
	}
	envoybustest.SetStreamMaxMsgs(t, admin, 1)
	if err := send("counted-refused"); !errors.Is(err, envoybustest.ErrStoreFull) {
		t.Fatalf("the outbox's send into the full stream = %v, want envoybustest.ErrStoreFull", err)
	}
	for _, want := range []string{
		`envoy_unreadable_subject_total{stream="ENVOY_NOTIFICATIONS",writer="dispatch"} 1`,
		`envoy_store_full_refusals_total{store="ENVOY_NOTIFICATIONS",method="window_publish"} 1`,
	} {
		name, _, _ := strings.Cut(want, "{")
		if text := string(registry.Text(name)); !slices.Contains(strings.Split(text, "\n"), want) {
			t.Errorf("Dispatch's counter holds no line %s, only:\n%s", want, text)
		}
	}
}

// Every envoy_unreadable_subject_total series of a writer Dispatch's settings open reads 0 from the
// counter's registration when Dispatch connects to NATS, before any writer opens, and no other
// series is there; envoy_unreadable_subjects serves each of them at 0 from then too. Managed
// Prometheus drops the first sample it scrapes of each counter series, so a series that first
// appeared when its writer opened could lose that writer's first counts.
func TestDispatchExportsEachUnreadableSeriesOfItsWritersFromItsStart(t *testing.T) {
	t.Parallel()
	client := []string{
		`stream="ENVOY_NOTIFICATIONS",writer="dispatch"`,
		`stream="ENVOY_NOTIFICATIONS",writer="handover_record"`,
		`stream="ENVOY_NOTIFICATIONS",writer="takeover_record"`,
		`stream="ENVOY_NOTIFICATIONS",writer="direct_send_receipt"`,
		`stream="KV_envoy_session_consumers",writer="consumer_name"`,
	}
	projects := []string{`stream="KV_envoy_private_projects",writer="private_projects"`}
	appKey := []string{
		`stream="KV_envoy_webhook_redelivery",writer="webhook_redelivery"`,
		`stream="KV_envoy_merge_state",writer="merge_state"`,
		`stream="KV_envoy_ci_state",writer="ci_record"`,
		`stream="KV_envoy_ci_state",writer="ci_pending_jobs"`,
	}
	for _, row := range []struct {
		name     string
		app      *auth.AppConfig
		projects bool
		want     []string
	}{
		{"Dispatch with no GitHub App", nil, true, slices.Concat(client, projects)},
		{"Dispatch as a static NATS user, which writes no private project's key", nil, false, client},
		{"Dispatch with a GitHub App and no private key", &auth.AppConfig{ClientID: "Iv1.unreadable"}, true, slices.Concat(client, projects)},
		{"Dispatch with a GitHub App's private key", &auth.AppConfig{ClientID: "Iv1.unreadable", PEM: "a private key"}, true, slices.Concat(client, projects, appKey)},
	} {
		registry := metrics.New()
		envoybustest.RegisterUnreadableSubjects(registry, dispatchUnreadableSeries(row.app, row.projects)...)
		var exported []string
		for line := range strings.Lines(string(registry.Text("envoy_unreadable_subject_total"))) {
			if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") {
				exported = append(exported, line)
			}
		}
		var missing, unopened []string
		for _, labels := range row.want {
			if line := "envoy_unreadable_subject_total{" + labels + "} 0"; !slices.Contains(exported, line) {
				missing = append(missing, line)
			}
		}
		for _, line := range exported {
			if !slices.ContainsFunc(row.want, func(labels string) bool { return line == "envoy_unreadable_subject_total{"+labels+"} 0" }) {
				unopened = append(unopened, line)
			}
		}
		if len(missing) > 0 || len(unopened) > 0 {
			t.Errorf("%s exports at its start, before any writer opens:\n%s\nmissing, so first exported when its writer opens:\n%s\nexported for no writer its settings open:\n%s",
				row.name, strings.Join(exported, "\n"), strings.Join(missing, "\n"), strings.Join(unopened, "\n"))
		}
		gauge := strings.Split(string(registry.Text("envoy_unreadable_subjects")), "\n")
		for _, labels := range row.want {
			if line := "envoy_unreadable_subjects{" + labels + "} 0"; !slices.Contains(gauge, line) {
				t.Errorf("%s serves at its start no line %s, only:\n%s", row.name, line, strings.Join(gauge, "\n"))
			}
		}
	}
}

func TestAPrivateProjectKeyThatNATSCannotReadCountsOnDispatchsOwnCounter(t *testing.T) {
	t.Parallel()
	registry := metrics.New()
	state := &startupState{unreadableSubjects: envoybustest.RegisterUnreadableSubjects(registry, dispatchUnreadableSeries(nil, true)...)}
	state.countUnreadablePrivateProjects(2)
	const want = `envoy_unreadable_subject_total{stream="KV_envoy_private_projects",writer="private_projects"} 2`
	if text := string(registry.Text("envoy_unreadable_subject_total")); !slices.Contains(strings.Split(text, "\n"), want) {
		t.Fatalf("after two unreadable keys Dispatch's counter holds no line %s, only:\n%s", want, text)
	}
}

func TestAWriteThatAFullPrivateProjectsBucketRefusesCountsOnDispatchsOwnCounter(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	envoybustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	_, js := streamCheckBus(t, url)
	if err := envoybustest.ProvisionPrivateProjects(js, 1); err != nil {
		t.Fatalf("provision the private-projects bucket: %v", err)
	}
	stream := "KV_" + topology.PrivateProjectsBucket
	info, err := js.StreamInfo(stream)
	if err != nil {
		t.Fatalf("read %s: %v", stream, err)
	}
	full := info.Config
	full.MaxBytes = int64(info.State.Bytes) + 1
	if _, err := js.UpdateStream(&full); err != nil {
		t.Fatalf("leave %s no room: %v", stream, err)
	}
	state, _ := startWithOutbox(t, url)
	refused := func() (count string) {
		for line := range strings.Lines(string(state.met.Text("envoy_store_full_refusals_total"))) {
			if strings.Contains(line, fmt.Sprintf("store=%q", stream)) && strings.Contains(line, `method="update"`) {
				return strings.TrimSpace(line[strings.LastIndex(line, " "):])
			}
		}
		return "no series"
	}
	if count := refused(); count != "0" {
		t.Fatalf("before the first write the refusals of %s are %s, want 0", stream, count)
	}
	bucket, err := state.connectPrivateProjects()
	if err != nil {
		t.Fatalf("connect the writer: %v", err)
	}
	t.Cleanup(bucket.Close)
	testwait.Eventually(t, "the writer to connect", bucket.Connected)
	_, err = bucket.Sync(testwait.Context(t), func(context.Context, map[string]int64) (map[string]envoybus.ProjectPrivacy, error) {
		return map[string]envoybus.ProjectPrivacy{"ONE": {Explained: true, Newest: 1, NewestState: "committed"}}, nil
	})
	if count := refused(); err == nil || count != "1" {
		t.Fatalf("after one write into the full bucket (%v) the refusals of %s are %s, want an error and 1", err, stream, count)
	}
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

func startWithOutbox(t *testing.T, urls ...string) (state *startupState, exit func()) {
	t.Helper()
	return startWithOutboxOn(t, clock.Real(), urls...)
}

func startWithOutboxOn(t *testing.T, startClock clock.Clock, urls ...string) (state *startupState, exit func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	state = &startupState{ctx: ctx, cancel: cancel, runner: jobRunner{roles: workerRole}, env: envGetter(nil), boot: bootConfig{MachineID: "host.example"}, met: metrics.New(),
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
			state, _ := startWithOutboxOn(t, startClock, urls...)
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
