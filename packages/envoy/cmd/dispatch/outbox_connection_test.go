package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/clock"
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

func dialOutboxAs(t *testing.T, url, seed, machine string) *outboxConnection {
	t.Helper()
	conn, err := dialOutbox([]string{url}, func(key string) (string, bool) {
		if key == bus.NkeySeedEnvVar {
			return seed, true
		}
		return "", false
	}, machine)
	if err != nil {
		t.Fatalf("dial the outbox's connection: %v", err)
	}
	t.Cleanup(conn.Close)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go conn.watch(ctx, clock.Real())
	return conn
}

func readyzOf(t *testing.T, database *store.Store, conn *outboxConnection) (int, readyzResponse) {
	t.Helper()
	response := httptest.NewRecorder()
	readyzHandler(database, nil, conn).ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	var body readyzResponse
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode /readyz %s: %v", response.Body, err)
	}
	return response.Code, body
}

func healthOf(t *testing.T, database *store.Store, conn *outboxConnection) map[string]any {
	t.Helper()
	response := httptest.NewRecorder()
	dispatchHandler(http.NewServeMux(), metrics.New(), database, nil, clock.DeadlineAt(testwait.GiveUpAt(t)), natsHealth{outbox: conn}, nil, nil, "", nil, nil, issuers{}, nil).
		ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	var health map[string]any
	if err := json.Unmarshal(response.Body.Bytes(), &health); err != nil {
		t.Fatalf("decode /healthz %s: %v", response.Body, err)
	}
	return health
}

func requireOutboxRefused(t *testing.T, database *store.Store, conn *outboxConnection) {
	t.Helper()
	testwait.Until(t, "the server's refusal of the outbox's inbox", func() (bool, bool) { return true, conn.refusal() != nil })
	if code, body := readyzOf(t, database, conn); code != http.StatusServiceUnavailable || !slices.Equal(body.Missing, []string{"outbox_inbox"}) {
		t.Fatalf("/readyz with the outbox's inbox refused = %d %+v, want 503 missing outbox_inbox", code, body)
	}
	if refused, _ := healthOf(t, database, conn)["outbox_inbox_refused"].(string); !strings.Contains(refused, conn.probe) {
		t.Fatalf("/healthz outbox_inbox_refused = %q, want the refusal naming %s", refused, conn.probe)
	}
	if conn.Connected() {
		t.Fatal("the outbox's connection reads connected while its inbox is refused")
	}
}

// Dispatch fails closed when the server refuses its outbox connection's inbox. On a server that
// enforces a Dispatch grant without its reply prefix, the outbox connection's subscription is
// refused: /readyz is not ready and names outbox_inbox, /healthz names the refused subject, the
// outbox takes no hold and sends nothing, and every event stays unsent. Once the grant holds the
// row, the connection is accepted again and the window reaches the stream once, in order. A
// connection whose machine id is not the grant's is refused the same way and stays refused.
func TestTheOutboxSendsNothingWhileItsInboxIsRefused(t *testing.T) {
	t.Parallel()
	const machine = "outbox-fail-closed"
	t.Run("another machine id", func(t *testing.T) {
		t.Parallel()
		server, seed, _ := outboxInboxServer(t, machine, true)
		conn := dialOutboxAs(t, server.URL(), seed, "another-machine")
		requireOutboxRefused(t, storetest.Open(t), conn)
		testwait.Pause(2 * outboxInboxCheckEvery)
		requireOutboxRefused(t, storetest.Open(t), conn)
	})

	server, seed, regrant := outboxInboxServer(t, machine, false)
	conn := dialOutboxAs(t, server.URL(), seed, machine)
	database, broker := storetest.Open(t), events.NewBroker()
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
