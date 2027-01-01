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

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/routes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/natscred"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
	"github.com/cybermonklabs/legion/packages/envoy/natslayout"
	"github.com/cybermonklabs/legion/packages/envoy/testnatsstream"
)

func outboxInboxServer(t *testing.T, machine string, withRow bool) (*testnats.Granted, string, func(withRow bool)) {
	t.Helper()
	seed, public := testnats.User(t)
	grant := func(withRow bool) testnats.GrantedUser {
		dispatch := natsgrant.FamilyDeny(natsgrant.Dispatch(machine, natslayout.StoreAccountWords()), natsgrant.FamilyGrantDispatch)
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
	if _, err := js.AddStream(&natsgo.StreamConfig{Name: testnatsstream.NotificationsStream, Subjects: []string{"notifications.>"}, Storage: natsgo.MemoryStorage}); err != nil {
		t.Fatal(err)
	}
	envoybustest.SetStreamAllowsBatches(t, admin, true)
	return server, seed, func(withRow bool) { server.Regrant(t, grant(withRow)) }
}

func dialOutboxAs(t *testing.T, url, seed, machine string, extra ...envoybustest.ConnectOption) *envoybustest.ReplyPath {
	t.Helper()
	path, err := dialOutbox([]string{url}, testnats.SeedOnly(seed), natscred.EnvironmentCredential(testnats.SeedOnly(seed)), natsgrant.DispatchOutboxInbox(machine), nil,
		append([]envoybustest.ConnectOption{envoybustest.WithLogger(envoybustest.Logger(t))}, extra...)...)
	if err != nil {
		t.Fatalf("dial the outbox's reply path: %v", err)
	}
	t.Cleanup(path.Close)
	return path
}

func sharedClientAs(t *testing.T, url, seed string) *envoybustest.Client {
	t.Helper()
	options, err := serverClient(t.Name()+"/dispatch", testnats.SeedOnly(seed), natscred.EnvironmentCredential(testnats.SeedOnly(seed)), envoybustest.WithLogger(envoybustest.Logger(t)))
	if err != nil {
		t.Fatal(err)
	}
	client, err := envoybustest.Connect([]string{url}, options...)
	if err != nil {
		t.Fatalf("connect Dispatch's shared client: %v", err)
	}
	t.Cleanup(client.Close)
	return client
}

type probeStarts chan struct{}

func (p probeStarts) await(t *testing.T, n int, what string) {
	t.Helper()
	for range len(p) {
		<-p
	}
	for i := range n {
		testwait.Receive(t, fmt.Sprintf("%s: probe %d of %d", what, i+1, n), p)
	}
}

func (p probeStarts) next(t *testing.T, fake *clocktest.Fake, what string) {
	t.Helper()
	for range len(p) {
		<-p
	}
	fake.Advance(2 * time.Second)
	testwait.Receive(t, what, p)
}

func awaitReplyPath(t *testing.T, path *envoybustest.ReplyPath, what string, holds func(status envoybustest.ReplyPathStatus, fence bool) bool) envoybustest.ReplyPathStatus {
	t.Helper()
	return testwait.UntilChanged(t, what, func() (envoybustest.ReplyPathStatus, bool, <-chan struct{}) {
		changed := path.ConnectionChanged()
		status := path.Status()
		return status, holds(status, path.Connected()), changed
	})
}

func confirmedAndOpen(status envoybustest.ReplyPathStatus, fence bool) bool {
	_, confirmed := status.Settled.(envoybustest.ConfirmedOutcome)
	return confirmed && status.State == envoybustest.ReplyConfirmed && fence
}

func seedIssues(t *testing.T, database *store.Store, statements ...string) {
	t.Helper()
	for _, statement := range statements {
		if _, err := database.Pool.Exec(t.Context(), statement); err != nil {
			t.Fatalf("seed the issues: %v", err)
		}
	}
}

func appendEvents(t *testing.T, database *store.Store, broker *events.Broker, written []model.Event) {
	t.Helper()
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
		t.Fatalf("append the events: %v", err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, event := range written {
		broker.Publish(event)
	}
}

func laneEvents(issue, label string, count int) []model.Event {
	written := make([]model.Event, count)
	for i := range written {
		written[i] = model.Event{IssueKey: new(issue), Type: "message.created", Actor: model.Actor{Kind: "session", ID: "outbox-writer"},
			Payload: model.MessageEventPayload{Message: model.Message{ID: fmt.Sprintf("%s-%s-%02d", issue, label, i), IssueKey: new(issue), Body: fmt.Sprintf("%s-%s-event-%02d", issue, label, i)}}}
	}
	return written
}

func unsentEvents(t *testing.T, database *store.Store) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from event_delivery where published_at is null`).Scan(&count); err != nil {
		t.Fatalf("count the unsent events: %v", err)
	}
	return count
}

func requireStoredOnceInOrder(t *testing.T, adminURL, issue string, written []model.Event) {
	t.Helper()
	want := make([]string, len(written))
	for i, event := range written {
		want[i] = fmt.Sprint(event.ID)
	}
	stored := streamBySubject(t, adminURL)
	for _, subject := range issueSubjectsOf(issue) {
		if !slices.Equal(stored[subject], want) {
			t.Fatalf("%s holds events %v, want each once in order %v", subject, stored[subject], want)
		}
	}
}

func serveReadyz(database *store.Store, outbox outboxStatus) (int, readyzResponse, error) {
	response := httptest.NewRecorder()
	readyzHandler(database, nil, outbox, nil).ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	var body readyzResponse
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		return 0, body, fmt.Errorf("decode /readyz %s: %w", response.Body, err)
	}
	return response.Code, body, nil
}

func readyzOf(t *testing.T, database *store.Store, outbox outboxStatus) (int, readyzResponse) {
	t.Helper()
	code, body, err := serveReadyz(database, outbox)
	if err != nil {
		t.Fatal(err)
	}
	return code, body
}

func serveHealth(database *store.Store, outbox outboxStatus, deadline clock.Deadline) (int, map[string]any, error) {
	response := httptest.NewRecorder()
	dispatchHandler(http.NewServeMux(), metrics.New(), database, nil, deadline, natsHealth{outbox: outbox}, nil, nil, "", nil, issuers{}, nil).
		ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/healthz", nil))
	var health map[string]any
	if err := json.Unmarshal(response.Body.Bytes(), &health); err != nil {
		return 0, nil, fmt.Errorf("decode /healthz %s: %w", response.Body, err)
	}
	return response.Code, health, nil
}

func healthOf(t *testing.T, database *store.Store, outbox outboxStatus) (int, map[string]any) {
	t.Helper()
	code, health, err := serveHealth(database, outbox, clock.DeadlineAt(testwait.GiveUpAt(t)))
	if err != nil {
		t.Fatal(err)
	}
	return code, health
}

func outboxRefusalProbes(t *testing.T, database *store.Store, path *envoybustest.ReplyPath, inbox string) []func() error {
	t.Helper()
	deadline := clock.DeadlineAt(testwait.GiveUpAt(t))
	return []func() error{
		func() error {
			code, body, err := serveReadyz(database, path)
			if err == nil && (code != http.StatusServiceUnavailable || !slices.Equal(body.Missing, []string{"outbox_inbox"})) {
				err = fmt.Errorf("/readyz with the outbox's inbox refused = %d %+v, want 503 missing outbox_inbox", code, body)
			}
			return err
		},
		func() error {
			code, health, err := serveHealth(database, path, deadline)
			if err != nil {
				return err
			}
			if refused, _ := health["outbox_inbox_refused"].(string); code != http.StatusServiceUnavailable || health["ok"] != false || !strings.Contains(refused, inbox) {
				return fmt.Errorf("/healthz with the outbox's inbox refused = %d %v, want 503 with ok false and outbox_inbox_refused naming %s", code, health, inbox)
			}
			return nil
		},
	}
}

func requireOutboxRefused(t *testing.T, database *store.Store, path *envoybustest.ReplyPath, inbox string) {
	t.Helper()
	for _, probe := range outboxRefusalProbes(t, database, path, inbox) {
		if err := probe(); err != nil {
			t.Fatal(err)
		}
	}
	if _, refused := path.Status().Settled.(envoybustest.RefusedOutcome); !refused || path.Connected() {
		t.Fatalf("the outbox's reply path reads %+v with its fence open %t while its inbox is refused, want RefusedOutcome and the fence shut", path.Status(), path.Connected())
	}
}

func requireOutboxReady(t *testing.T, database *store.Store, path *envoybustest.ReplyPath, when string) map[string]any {
	t.Helper()
	code, health := healthOf(t, database, path)
	if code != http.StatusOK || health["ok"] != true || health["outbox_inbox_refused"] != nil {
		t.Fatalf("/healthz %s = %d %v, want 200 with ok true and outbox_inbox_refused null", when, code, health)
	}
	if code, body := readyzOf(t, database, path); code != http.StatusOK || !body.Ready {
		t.Fatalf("/readyz %s = %d %+v, want 200 ready", when, code, body)
	}
	return health
}

func handingOver(credential natsgo.Option, connections chan<- *natsgo.Conn) natsgo.Option {
	return func(o *natsgo.Options) error {
		connected := o.ConnectedCB
		o.ConnectedCB = func(nc *natsgo.Conn) {
			select {
			case connections <- nc:
			default:
			}
			if connected != nil {
				connected(nc)
			}
		}
		return credential(o)
	}
}

// A Dispatch started while NATS is down serves: its reply path has sent no subscription and settled
// nothing, so /healthz answers 200 with ok true, outbox_nats false and outbox_inbox not_subscribed,
// /readyz answers 200, and the API answers. Once NATS is up, the reply path's subscription is
// confirmed and the outbox stores the events committed meanwhile once, in order.
func TestADispatchStartedWhileNATSIsDownServesAndItsOutboxSendsOnceConfirmed(t *testing.T) {
	t.Parallel()
	const machine = "outbox-started-down"
	server, seed, _ := outboxInboxServer(t, machine, true)
	proxy := testnats.StartProxy(t, server.URL())
	proxy.Cut()
	path := dialOutboxAs(t, proxy.URL(), seed, machine)
	shared := sharedClientAs(t, proxy.URL(), seed)
	database, broker := storetest.Open(t), events.NewBroker()
	seedIssues(t, database,
		`insert into projects (key, name, default_assignee) values ('TT', 'Test', 'alice')`,
		`insert into issues (key, project_key, number, title, created_by, rank) values ('T-1', 'TT', 1, 'Test issue', '{"kind":"user","id":"alice"}', 'U')`,
	)

	health := requireOutboxReady(t, database, path, "while NATS is down")
	if health["outbox_nats"] != false || health["outbox_inbox"] != "not_subscribed" {
		t.Fatalf("/healthz while NATS is down = %v, want outbox_nats false and outbox_inbox not_subscribed", health)
	}
	router := routerFor(t, resolveWith(t, nil), routes.AppContextOptions{Store: database})
	api := httptest.NewRecorder()
	dispatchHandler(router, metrics.New(), database, nil, clock.DeadlineAt(testwait.GiveUpAt(t)), natsHealth{outbox: path}, nil, nil, "", nil, issuers{}, nil).
		ServeHTTP(api, signedIn(t, httptest.NewRequest(http.MethodGet, "http://dispatch.test/api/v1/whoami", nil), "alice@example.com"))
	if api.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/whoami while NATS is down = %d %s, want 200", api.Code, api.Body.String())
	}
	runOutboxOn(t, path, shared, database, broker, 200)
	written := laneEvents("T-1", "down", 10)
	appendEvents(t, database, broker, written)

	proxy.Restore()
	awaitReplyPath(t, path, "the reply path confirmed once NATS is up", confirmedAndOpen)
	testwait.Until(t, "every event sent", func() (int, bool) { left := unsentEvents(t, database); return left, left == 0 })
	requireStoredOnceInOrder(t, server.AdminURL, "T-1", written)
	if health := requireOutboxReady(t, database, path, "once NATS is up"); health["outbox_nats"] != true || health["outbox_inbox"] != "confirmed" {
		t.Fatalf("/healthz once NATS is up = %v, want outbox_nats true and outbox_inbox confirmed", health)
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
	info, err := js.StreamInfo(testnatsstream.NotificationsStream)
	if err != nil {
		t.Fatal(err)
	}
	bySubject := map[string][]string{}
	for seq := info.State.FirstSeq; info.State.Msgs > 0 && seq <= info.State.LastSeq; seq++ {
		msg, err := js.GetMsg(testnatsstream.NotificationsStream, seq)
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
