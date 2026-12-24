package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

func outboxInboxServer(t *testing.T, machine string, withRow bool) (*testnats.Granted, string, func(withRow bool)) {
	t.Helper()
	seed, public := testnats.User(t)
	grant := func(withRow bool) testnats.GrantedUser {
		dispatch := natsgrant.Dispatch(machine)
		if !withRow {
			dispatch.Subscribe = slices.DeleteFunc(slices.Clone(dispatch.Subscribe), func(entry string) bool {
				return strings.HasPrefix(entry, natsgrant.ReplyRoot+".dispatch.")
			})
		}
		return testnats.GrantedUser{Public: public, Grant: testnats.Grant{
			Publish:   testnats.GrantRules{Allow: dispatch.Publish, Deny: dispatch.PublishDeny},
			Subscribe: testnats.GrantRules{Allow: dispatch.Subscribe, Deny: dispatch.SubscribeDeny},
		}}
	}
	server := testnats.StartGranted(t, grant(withRow))
	admin := testnats.Connect(t, server.AdminURL)
	t.Cleanup(admin.Close)
	js, err := admin.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.AddStream(&natsgo.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.>"}, Storage: natsgo.MemoryStorage}); err != nil {
		t.Fatal(err)
	}
	bustest.SetStreamAllowsBatches(t, admin, true)
	return server, seed, func(withRow bool) { server.Regrant(t, grant(withRow)) }
}

func seedLookup(seed string) func(string) (string, bool) {
	return func(key string) (string, bool) {
		if key == bus.NkeySeedEnvVar {
			return seed, true
		}
		return "", false
	}
}

func dialOutboxAs(t *testing.T, url, seed, machine string) *outboxConnection {
	t.Helper()
	conn, err := dialOutbox([]string{url}, seedLookup(seed), machine)
	if err != nil {
		t.Fatalf("dial the outbox's connection: %v", err)
	}
	t.Cleanup(conn.Close)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go conn.watch(ctx, clock.Real())
	return conn
}

func serverRefusal(t *testing.T, url, seed, subject string) <-chan error {
	t.Helper()
	refused := make(chan error, 1)
	observer, err := testnats.AwaitConnectSeed(t, url, seed, natsgo.Name(t.Name()+"/refusal-observer"),
		natsgo.ErrorHandler(func(_ *natsgo.Conn, _ *natsgo.Subscription, err error) {
			if errors.Is(err, natsgo.ErrPermissionViolation) {
				select {
				case refused <- err:
				default:
				}
			}
		}))
	if err != nil {
		t.Fatalf("connect the refusal observer: %v", err)
	}
	t.Cleanup(observer.Close)
	if _, err := observer.Subscribe(subject, func(*natsgo.Msg) {}); err != nil {
		t.Fatalf("the refusal observer subscribes %s: %v", subject, err)
	}
	if err := observer.Flush(); err != nil {
		t.Fatalf("flush the refusal observer: %v", err)
	}
	return refused
}

func awaitServerRefusal(t *testing.T, url, seed, subject string) {
	t.Helper()
	testwait.Receive(t, "the server's refusal of "+subject+" to a second connection under the same grant", serverRefusal(t, url, seed, subject))
}

func serveReadyz(database *store.Store, conn *outboxConnection) (int, readyzResponse, error) {
	response := httptest.NewRecorder()
	readyzHandler(database, nil, conn).ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	var body readyzResponse
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		return 0, body, fmt.Errorf("decode /readyz %s: %w", response.Body, err)
	}
	return response.Code, body, nil
}

func readyzOf(t *testing.T, database *store.Store, conn *outboxConnection) (int, readyzResponse) {
	t.Helper()
	code, body, err := serveReadyz(database, conn)
	if err != nil {
		t.Fatal(err)
	}
	return code, body
}

func serveHealth(database *store.Store, conn *outboxConnection, deadline clock.Deadline) (int, map[string]any, error) {
	response := httptest.NewRecorder()
	dispatchHandler(http.NewServeMux(), metrics.New(), database, nil, deadline, natsHealth{outbox: conn}, nil, nil, "", nil, nil, issuers{}, nil).
		ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	var health map[string]any
	if err := json.Unmarshal(response.Body.Bytes(), &health); err != nil {
		return 0, nil, fmt.Errorf("decode /healthz %s: %w", response.Body, err)
	}
	return response.Code, health, nil
}

func outboxRefusalProbes(t *testing.T, database *store.Store, conn *outboxConnection) []func() error {
	t.Helper()
	deadline := clock.DeadlineAt(testwait.GiveUpAt(t))
	return []func() error{
		func() error {
			code, body, err := serveReadyz(database, conn)
			if err == nil && (code != http.StatusServiceUnavailable || !slices.Equal(body.Missing, []string{"outbox_inbox"})) {
				err = fmt.Errorf("/readyz with the outbox's inbox refused = %d %+v, want 503 missing outbox_inbox", code, body)
			}
			return err
		},
		func() error {
			code, health, err := serveHealth(database, conn, deadline)
			if err != nil {
				return err
			}
			if refused, _ := health["outbox_inbox_refused"].(string); code != http.StatusServiceUnavailable || health["ok"] != false || !strings.Contains(refused, conn.probe) {
				return fmt.Errorf("/healthz with the outbox's inbox refused = %d %v, want 503 with ok false and outbox_inbox_refused naming %s", code, health, conn.probe)
			}
			return nil
		},
	}
}

func requireOutboxRefused(t *testing.T, database *store.Store, conn *outboxConnection) {
	t.Helper()
	for _, probe := range outboxRefusalProbes(t, database, conn) {
		if err := probe(); err != nil {
			t.Fatal(err)
		}
	}
	if conn.Connected() {
		t.Fatal("the outbox's connection reads connected while its inbox is refused")
	}
}

// Dispatch fails closed when the server refuses its outbox connection's inbox. On a server that
// enforces a Dispatch grant without its reply prefix, the outbox connection's subscription is
// refused: /readyz is not ready and names outbox_inbox, /healthz answers 503 naming the refused
// subject, the outbox takes no hold and sends nothing, and every event stays unsent. Once the
// grant holds the row, the connection is accepted again, /readyz and /healthz answer 200, and the
// window reaches the stream once, in order. A connection whose machine id is not the grant's is
// refused the same way and stays refused.
// /readyz and /healthz answer the refusal from the state the connection's watch keeps, so both
// answer while a reconnect holds nats.go's connection lock.
func TestTheOutboxSendsNothingWhileItsInboxIsRefused(t *testing.T) {
	t.Parallel()
	const machine = "outbox-fail-closed"
	t.Run("another machine id", func(t *testing.T) {
		t.Parallel()
		server, seed, _ := outboxInboxServer(t, machine, true)
		conn := dialOutboxAs(t, server.URL(), seed, "another-machine")
		awaitServerRefusal(t, server.URL(), seed, conn.probe)
		requireOutboxRefused(t, storetest.Open(t), conn)
		testwait.Pause(2 * outboxInboxCheckEvery)
		requireOutboxRefused(t, storetest.Open(t), conn)
	})
	t.Run("a reconnect holding nats.go's connection lock", func(t *testing.T) {
		t.Parallel()
		server, seed, _ := outboxInboxServer(t, machine, false)
		hold := testnats.StartHandshakeHold(t, server.URL())
		conn := dialOutboxAs(t, hold.URL(), seed, machine)
		t.Cleanup(hold.Release)
		database := storetest.Open(t)
		awaitServerRefusal(t, server.URL(), seed, conn.probe)
		requireOutboxRefused(t, database, conn)
		held := conn.Connection()
		hold.HoldReconnect(t, held)
		for _, err := range hold.AnswersWithinAttempt(t, held, "a probe of the outbox's refused inbox", outboxRefusalProbes(t, database, conn)...) {
			if err != nil {
				t.Error(err)
			}
		}
	})

	server, seed, regrant := outboxInboxServer(t, machine, false)
	conn := dialOutboxAs(t, server.URL(), seed, machine)
	database, broker := storetest.Open(t), events.NewBroker()
	awaitServerRefusal(t, server.URL(), seed, conn.probe)
	requireOutboxRefused(t, database, conn)

	for _, statement := range []string{
		`insert into projects (key, name, default_assignee) values ('TT', 'Test', 'alice')`,
		`insert into issues (key, project_key, number, title, created_by, rank) values ('T-1', 'TT', 1, 'Test issue', '{"kind":"user","id":"alice"}', 'U')`,
	} {
		if _, err := database.Pool.Exec(t.Context(), statement); err != nil {
			t.Fatalf("seed the issue: %v", err)
		}
	}
	written := make([]model.Event, 20)
	for i := range written {
		written[i] = model.Event{IssueKey: new("T-1"), Type: "message.created", Actor: model.Actor{Kind: "session", ID: "outbox-writer"},
			Payload: model.Message{ID: fmt.Sprintf("outbox-message-%02d", i), IssueKey: new("T-1"), Body: fmt.Sprintf("outbox-event-%02d", i)}}
	}
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if err := store.RunWrite(t.Context(), tx, func(batch *store.WriteBatch) error {
		for i, event := range written {
			if err := broker.QueueAppend(batch, event, func(event model.Event) { written[i] = event }); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("append the window's events: %v", err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(t.Context())
	serving := make(chan struct{})
	close(serving)
	startup := startupState{ctx: ctx, boot: bootConfig{OutboxLaneWindow: 200}, outboxClient: conn,
		database: database, broker: broker, met: metrics.New(), serving: serving}
	startup.startOutbox(startup.openOutboxPools())
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "the outbox stopped", startup.outboxStopped)
	})
	for _, event := range written {
		broker.Publish(event)
	}
	unsent := func() int {
		var count int
		if err := database.Pool.QueryRow(context.Background(), `select count(*) from events where published_at is null`).Scan(&count); err != nil {
			t.Fatalf("count the unsent events: %v", err)
		}
		return count
	}
	testwait.Pause(3 * time.Second)
	stored := streamBySubject(t, server.AdminURL)
	if len(stored) != 0 || unsent() != len(written) || startup.outboxPublisher.Publishing() {
		t.Fatalf("with the outbox's inbox refused the stream holds %v, %d of %d events are unsent, publishing %t; want nothing sent and every event kept",
			stored, unsent(), len(written), startup.outboxPublisher.Publishing())
	}
	requireOutboxRefused(t, database, conn)

	regrant(true)
	testwait.Until(t, "the outbox's inbox accepted under the row", func() (bool, bool) { return true, conn.refusal() == nil && conn.Connected() })
	if code, body := readyzOf(t, database, conn); code != http.StatusOK || !body.Ready {
		t.Fatalf("/readyz with the row granted = %d %+v, want ready", code, body)
	}
	if code, health, err := serveHealth(database, conn, clock.DeadlineAt(testwait.GiveUpAt(t))); err != nil || code != http.StatusOK || health["outbox_inbox_refused"] != nil {
		t.Fatalf("/healthz with the row granted = %d %v (%v), want 200 with outbox_inbox_refused null", code, health, err)
	}
	testwait.Until(t, "every event sent", func() (int, bool) { left := unsent(); return left, left == 0 })
	want := make([]string, len(written))
	for i, event := range written {
		want[i] = fmt.Sprint(event.ID)
	}
	stored = streamBySubject(t, server.AdminURL)
	for _, subject := range []string{contracts.LegacyDispatchIssueSubject("T-1", "message.created"), contracts.DispatchIssueSubject("TT", "T-1", "message.created")} {
		if !slices.Equal(stored[subject], want) {
			t.Fatalf("%s holds events %v, want each once in order %v", subject, stored[subject], want)
		}
	}
}

// A NATS outage is no grant fault. With the row granted, a cut of the outbox's connection, and then
// nats.go's connection closed while the server stays out of reach, leave /healthz 200 with ok
// true and outbox_inbox_refused null while it reports outbox_nats false, and /readyz 200: the
// status and readiness take only the server's refusal of the inbox, so an outage does not take
// every replica out at once.
func TestALostOutboxConnectionLeavesDispatchReady(t *testing.T) {
	t.Parallel()
	const machine = "outbox-lost-connection"
	server, seed, _ := outboxInboxServer(t, machine, true)
	proxy := testnats.StartProxy(t, server.URL())
	conn := dialOutboxAs(t, proxy.URL(), seed, machine)
	database := storetest.Open(t)
	deadline := clock.DeadlineAt(testwait.GiveUpAt(t))
	testwait.Until(t, "/healthz to answer 200 once the server takes the outbox's inbox", func() (int, bool) {
		code, _, err := serveHealth(database, conn, deadline)
		if err != nil {
			t.Fatal(err)
		}
		return code, code == http.StatusOK
	})
	requireReadyWhileLost := func(lost string) {
		t.Helper()
		type answer struct {
			code   int
			health map[string]any
		}
		got := testwait.Until(t, "/healthz to report outbox_nats false "+lost, func() (answer, bool) {
			code, health, err := serveHealth(database, conn, deadline)
			if err != nil {
				t.Fatal(err)
			}
			return answer{code, health}, health["outbox_nats"] == false
		})
		if got.code != http.StatusOK || got.health["ok"] != true || got.health["outbox_inbox_refused"] != nil {
			t.Fatalf("/healthz %s = %d %v, want 200 with ok true and outbox_inbox_refused null", lost, got.code, got.health)
		}
		if code, body := readyzOf(t, database, conn); code != http.StatusOK || !body.Ready {
			t.Fatalf("/readyz %s = %d %+v, want 200 ready", lost, code, body)
		}
	}
	proxy.Cut()
	requireReadyWhileLost("after a cut of the outbox's connection")
	conn.Connection().Close()
	requireReadyWhileLost("with nats.go's connection closed and the server out of reach")
}

// A starting Dispatch whose inbox the server refuses never answers ready: /readyz and /healthz
// answer 503 from the moment the outbox's connection exists, before its watch has read the
// subscription's state once, and on through the server's refusal, which a second connection under
// the same grant sees, and two of the watch's periods after it.
func TestAStartingDispatchWhoseInboxIsRefusedNeverAnswersReady(t *testing.T) {
	t.Parallel()
	const machine = "outbox-refused-start"
	server, seed, _ := outboxInboxServer(t, machine, false)
	database := storetest.Open(t)
	conn, err := dialOutbox([]string{server.URL()}, seedLookup(seed), machine)
	if err != nil {
		t.Fatalf("dial the outbox's connection: %v", err)
	}
	t.Cleanup(conn.Close)
	probes := outboxRefusalProbes(t, database, conn)
	requireRefused := func(when string) {
		t.Helper()
		for _, probe := range probes {
			if err := probe(); err != nil {
				t.Fatalf("%s: %v", when, err)
			}
		}
	}
	requireRefused("before the connection's watch starts")
	refused := serverRefusal(t, server.URL(), seed, conn.probe)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go conn.watch(ctx, clock.Real())
	giveUp, bounded := testwait.GiveUpAt(t)
	var end time.Time
	for end.IsZero() || time.Now().Before(end) {
		requireRefused("while the connection starts")
		if end.IsZero() {
			select {
			case <-refused:
				end = time.Now().Add(2 * outboxInboxCheckEvery)
			default:
				if bounded && time.Now().After(giveUp) {
					t.Fatal("the second connection saw no refusal of the outbox's inbox by the shared give-up")
				}
			}
		}
		testwait.Span(t, testwait.Poll, "the watch reads the subscription's state in a goroutine of its own, which no state of the test reaches, and a read that stays refused shows no effect to wait on, so a span between reads holds that no read answers ready")
	}
}

func streamBySubject(t *testing.T, adminURL string) map[string][]string {
	t.Helper()
	admin := testnats.Connect(t, adminURL)
	defer admin.Close()
	js, err := admin.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	info, err := js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	bySubject := map[string][]string{}
	for seq := info.State.FirstSeq; info.State.Msgs > 0 && seq <= info.State.LastSeq; seq++ {
		msg, err := js.GetMsg(bus.Stream, seq)
		if err != nil {
			t.Fatalf("read stored message %d: %v", seq, err)
		}
		var envelope contracts.Envelope
		if err := json.Unmarshal(msg.Data, &envelope); err != nil {
			t.Fatalf("decode stored message %d: %v", seq, err)
		}
		bySubject[msg.Subject] = append(bySubject[msg.Subject], envelope.SourceEventID)
	}
	return bySubject
}
