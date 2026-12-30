package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/testnatsstream"
)

func outboxInboxServer(t *testing.T, machine string, withRow bool) (*testnats.Granted, string, func(withRow bool)) {
	t.Helper()
	seed, public := testnats.User(t)
	grant := func(withRow bool) testnats.GrantedUser {
		dispatch := natsgrant.FamilyDeny(natsgrant.Dispatch(machine), natsgrant.FamilyGrantListener)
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
	path, err := dialOutbox([]string{url}, testnats.SeedOnly(seed), natsgrant.DispatchOutboxInbox(machine), nil, extra...)
	if err != nil {
		t.Fatalf("dial the outbox's reply path: %v", err)
	}
	t.Cleanup(path.Close)
	return path
}

func sharedClientAs(t *testing.T, url, seed string) *envoybustest.Client {
	t.Helper()
	client, err := envoybustest.Connect([]string{url}, serverClient(envoybustest.WithEnvironment(testnats.SeedOnly(seed)), envoybustest.WithName(t.Name()+"/dispatch"))...)
	if err != nil {
		t.Fatalf("connect Dispatch's shared client: %v", err)
	}
	t.Cleanup(client.Close)
	return client
}

type probeStarts chan struct{}

func countedProbes(hooks envoybustest.ReplyPathHooks) (probeStarts, envoybustest.ConnectOption) {
	started := make(probeStarts, 16)
	hooks.ConfirmationStarts = func() {
		select {
		case started <- struct{}{}:
		default:
		}
	}
	return started, envoybustest.WithReplyPathHooks(hooks)
}

func (p probeStarts) await(t *testing.T, n int, what string) {
	t.Helper()
	for range len(p) {
		<-p
	}
	for i := range n {
		testwait.Receive(t, fmt.Sprintf("%s: probe %d of %d", what, i+1, n), p)
	}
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
			Payload: model.Message{ID: fmt.Sprintf("%s-%s-%02d", issue, label, i), IssueKey: new(issue), Body: fmt.Sprintf("%s-%s-event-%02d", issue, label, i)}}
	}
	return written
}

func unsentEvents(t *testing.T, database *store.Store) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from events where published_at is null`).Scan(&count); err != nil {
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
	readyzHandler(database, nil, outbox).ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/readyz", nil))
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
	dispatchHandler(http.NewServeMux(), metrics.New(), database, nil, deadline, natsHealth{outbox: outbox}, nil, nil, "", nil, nil, issuers{}, nil).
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

// Dispatch fails closed when the server refuses its outbox's inbox. On a server that enforces a
// Dispatch grant without its reply prefix, the reply path's subscription on the inbox is refused:
// /readyz, in the migrate step's mode, is not ready and names outbox_inbox, /healthz answers 503
// naming the refusal, both also while the refused connection is lost, the outbox takes no hold and
// sends nothing while the reply path probes the inbox again, and every event stays unsent. Once the
// grant holds the row, the reply path is
// confirmed, /readyz and /healthz answer 200, and the events committed meanwhile reach the stream
// once, in order. A reply path whose machine id is not the grant's is refused the same way and
// stays refused. /readyz and /healthz answer from the reply path's status, so both answer while a
// reconnect holds nats.go's connection lock, within that reconnect's handshake timeout, before the
// handshake could time out and let the lock go.
func TestTheOutboxSendsNothingWhileItsInboxIsRefused(t *testing.T) {
	t.Parallel()
	const machine = "outbox-fail-closed"
	t.Run("another machine id", func(t *testing.T) {
		t.Parallel()
		server, seed, _ := outboxInboxServer(t, machine, true)
		probes, counted := countedProbes(envoybustest.ReplyPathHooks{})
		path := dialOutboxAs(t, server.URL(), seed, "another-machine", counted)
		inbox, database := natsgrant.DispatchOutboxInbox("another-machine"), storetest.Open(t)
		requireOutboxRefused(t, database, path, inbox)
		probes.await(t, 2, "the reply path probing its refused inbox again")
		requireOutboxRefused(t, database, path, inbox)
	})
	t.Run("a reconnect holding nats.go's connection lock", func(t *testing.T) {
		t.Parallel()
		server, seed, _ := outboxInboxServer(t, machine, false)
		hold := testnats.StartHandshakeHold(t, server.URL())
		credential, _, err := natscred.FromEnvironment(testnats.SeedOnly(seed))
		if err != nil {
			t.Fatal(err)
		}
		connections := make(chan *natsgo.Conn, 1)
		path := dialOutboxAs(t, hold.URL(), seed, machine, envoybustest.WithCredential(handingOver(credential, connections), nil))
		handshake := testwait.Receive(t, "the outbox's connection", connections).Opts.Timeout
		t.Cleanup(hold.Release)
		inbox, database := natsgrant.DispatchOutboxInbox(machine), storetest.Open(t)
		requireOutboxRefused(t, database, path, inbox)
		before, holding := hold.Attempts(), time.Now()
		hold.Hold()
		testwait.Until(t, "the reply path's reconnect held in its handshake, which nats.go runs under its connection lock", func() (int64, bool) {
			attempts := hold.Attempts()
			return attempts, attempts > before
		})
		within := handshake - time.Since(holding)
		for _, err := range testnats.AnswersWithin(t, within, "a probe of the outbox's refused inbox", outboxRefusalProbes(t, database, path, inbox)...) {
			if err != nil {
				t.Error(err)
			}
		}
	})

	server, seed, regrant := outboxInboxServer(t, machine, false)
	proxy := testnats.StartProxy(t, server.URL())
	probes, counted := countedProbes(envoybustest.ReplyPathHooks{})
	path := dialOutboxAs(t, proxy.URL(), seed, machine, counted)
	inbox := natsgrant.DispatchOutboxInbox(machine)
	database, broker := storetest.Open(t), events.NewBroker()
	requireOutboxRefused(t, database, path, inbox)
	proxy.Cut()
	awaitReplyPath(t, path, "the refused connection lost", func(status envoybustest.ReplyPathStatus, _ bool) bool { return !status.Up })
	requireOutboxRefused(t, database, path, inbox)
	proxy.Restore()

	seedIssues(t, database,
		`insert into projects (key, name, default_assignee) values ('TT', 'Test', 'alice')`,
		`insert into issues (key, project_key, number, title, created_by, rank) values ('T-1', 'TT', 1, 'Test issue', '{"kind":"user","id":"alice"}', 'U')`,
	)
	startup := runOutboxOn(t, path, sharedClientAs(t, server.URL(), seed), database, broker, 200)
	written := laneEvents("T-1", "refused", 20)
	appendEvents(t, database, broker, written)
	probes.await(t, 2, "the reply path probing its refused inbox while the outbox runs")
	stored := streamBySubject(t, server.AdminURL)
	if left := unsentEvents(t, database); len(stored) != 0 || left != len(written) || startup.outboxPublisher.Publishing() {
		t.Fatalf("with the outbox's inbox refused the stream holds %v, %d of %d events are unsent, publishing %t; want nothing sent and every event kept",
			stored, left, len(written), startup.outboxPublisher.Publishing())
	}
	requireOutboxRefused(t, database, path, inbox)

	regrant(true)
	awaitReplyPath(t, path, "the outbox's inbox confirmed under the row", confirmedAndOpen)
	if health := requireOutboxReady(t, database, path, "with the row granted"); health["outbox_inbox"] != "confirmed" {
		t.Fatalf("/healthz with the row granted = %v, want outbox_inbox confirmed", health)
	}
	testwait.Until(t, "every event sent", func() (int, bool) { left := unsentEvents(t, database); return left, left == 0 })
	requireStoredOnceInOrder(t, server.AdminURL, "T-1", written)
}

// A NATS outage is no grant fault. With the row granted, a cut of the reply path's connection leaves
// /healthz 200 with ok true and outbox_inbox_refused null while it reports outbox_nats false, and
// /readyz 200. When the connection comes back, the new life's first probe goes unanswered while the
// proxy holds the server's replies: /healthz reads outbox_nats true and outbox_inbox pending and both
// probes still answer 200, since the subscription was confirmed once, and no event committed
// meanwhile reaches the stream, since the fence waits for this life's confirmation. Once the replies
// flow again, the probe confirms the life and the outbox stores each event once, in order.
func TestALostOutboxConnectionLeavesDispatchReady(t *testing.T) {
	t.Parallel()
	const machine = "outbox-lost-connection"
	server, seed, _ := outboxInboxServer(t, machine, true)
	proxy := testnats.StartProxy(t, server.URL())
	armed := make(chan func(), 1)
	path := dialOutboxAs(t, proxy.URL(), seed, machine, envoybustest.WithReplyPathHooks(envoybustest.ReplyPathHooks{ConfirmationStarts: func() {
		select {
		case freeze := <-armed:
			freeze()
		default:
		}
	}}))
	database, broker := storetest.Open(t), events.NewBroker()
	seedIssues(t, database,
		`insert into projects (key, name, default_assignee) values ('TT', 'Test', 'alice')`,
		`insert into issues (key, project_key, number, title, created_by, rank) values ('T-1', 'TT', 1, 'Test issue', '{"kind":"user","id":"alice"}', 'U')`,
	)
	awaitReplyPath(t, path, "the reply path confirmed once dialOutbox returned", confirmedAndOpen)
	requireOutboxReady(t, database, path, "once the reply path is confirmed")
	runOutboxOn(t, path, sharedClientAs(t, server.URL(), seed), database, broker, 200)

	proxy.Cut()
	awaitReplyPath(t, path, "the reply path's connection lost", func(status envoybustest.ReplyPathStatus, _ bool) bool { return !status.Up })
	if health := requireOutboxReady(t, database, path, "after a cut of the reply path's connection"); health["outbox_nats"] != false {
		t.Fatalf("/healthz after a cut of the reply path's connection = %v, want outbox_nats false", health)
	}
	written := laneEvents("T-1", "lost", 10)
	appendEvents(t, database, broker, written)

	frozen := make(chan struct{})
	armed <- func() {
		proxy.FreezeServerReplies()
		close(frozen)
	}
	proxy.Restore()
	testwait.Receive(t, "the new life's first probe, the server's replies frozen as it starts", frozen)
	awaitReplyPath(t, path, "the new life's probe sent and unanswered", func(status envoybustest.ReplyPathStatus, _ bool) bool {
		return status.Up && status.State == envoybustest.ReplyPending
	})
	health := requireOutboxReady(t, database, path, "while the new life's probe is unanswered")
	if health["outbox_nats"] != true || health["outbox_inbox"] != "pending" {
		t.Fatalf("/healthz while the new life's probe is unanswered = %v, want outbox_nats true and outbox_inbox pending", health)
	}
	if stored := streamBySubject(t, server.AdminURL); len(stored) != 0 {
		t.Fatalf("the stream holds %v before the new life is confirmed, want no event of the lane", stored)
	}
	proxy.Restore()

	awaitReplyPath(t, path, "the new life confirmed", confirmedAndOpen)
	testwait.Until(t, "every event sent", func() (int, bool) { left := unsentEvents(t, database); return left, left == 0 })
	requireStoredOnceInOrder(t, server.AdminURL, "T-1", written)
	requireOutboxReady(t, database, path, "once the new life is confirmed")
}

// A grant withdrawn from a running Dispatch stops its outbox alone. Once the reply path has been
// confirmed, a refusal in the connection's same life or in the life after a reconnect leaves /healthz
// and /readyz at 200, so the web app stays in service; /healthz names the refusal, one ERROR line
// names it for the operator however often the reply path probes the refused inbox, and nothing is
// sent. Once the row is given back, the events committed meanwhile reach the stream once, in order.
func TestAGrantWithdrawnFromARunningDispatchStopsItsOutboxAlone(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, machine string
		withdraw      func(t *testing.T, proxy *testnats.Proxy, path *envoybustest.ReplyPath, regrant func(withRow bool))
	}{
		{"the connection kept", "outbox-withdrawn-kept", func(_ *testing.T, _ *testnats.Proxy, _ *envoybustest.ReplyPath, regrant func(withRow bool)) {
			regrant(false)
		}},
		{"a reconnect", "outbox-withdrawn-reconnect", func(t *testing.T, proxy *testnats.Proxy, path *envoybustest.ReplyPath, regrant func(withRow bool)) {
			t.Helper()
			proxy.Cut()
			awaitReplyPath(t, path, "the reply path's connection lost", func(status envoybustest.ReplyPathStatus, _ bool) bool { return !status.Up })
			regrant(false)
			proxy.Restore()
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			server, seed, regrant := outboxInboxServer(t, row.machine, true)
			proxy := testnats.StartProxy(t, server.URL())
			var lines logtest.Buffer
			probes, counted := countedProbes(envoybustest.ReplyPathHooks{})
			path := dialOutboxAs(t, proxy.URL(), seed, row.machine, counted, envoybustest.WithLogger(slog.New(slog.NewTextHandler(&lines, nil))))
			database, broker := storetest.Open(t), events.NewBroker()
			seedIssues(t, database,
				`insert into projects (key, name, default_assignee) values ('TT', 'Test', 'alice')`,
				`insert into issues (key, project_key, number, title, created_by, rank) values ('T-1', 'TT', 1, 'Test issue', '{"kind":"user","id":"alice"}', 'U')`,
			)
			awaitReplyPath(t, path, "the reply path confirmed", confirmedAndOpen)
			runOutboxOn(t, path, sharedClientAs(t, server.URL(), seed), database, broker, 200)
			before := laneEvents("T-1", "before", 5)
			appendEvents(t, database, broker, before)
			testwait.Until(t, "every event sent before the withdrawal", func() (int, bool) { left := unsentEvents(t, database); return left, left == 0 })

			row.withdraw(t, proxy, path, regrant)
			awaitReplyPath(t, path, "the reply path refused", func(status envoybustest.ReplyPathStatus, fence bool) bool {
				return status.State == envoybustest.ReplyRefused && !fence
			})
			meanwhile := laneEvents("T-1", "meanwhile", 5)
			appendEvents(t, database, broker, meanwhile)
			probes.await(t, 2, "the reply path probing its refused inbox while the outbox runs")
			inbox := natsgrant.DispatchOutboxInbox(row.machine)
			code, health := healthOf(t, database, path)
			if refused, _ := health["outbox_inbox_refused"].(string); code != http.StatusOK || health["ok"] != true || health["outbox_inbox"] != "refused" || !strings.Contains(refused, inbox) {
				t.Errorf("/healthz of a running Dispatch whose grant was withdrawn = %d %v, want 200 with ok true, outbox_inbox refused and outbox_inbox_refused naming %s", code, health, inbox)
			}
			if code, body := readyzOf(t, database, path); code != http.StatusOK || !body.Ready {
				t.Errorf("/readyz of a running Dispatch whose grant was withdrawn = %d %+v, want 200 ready", code, body)
			}
			requireStoredOnceInOrder(t, server.AdminURL, "T-1", before)
			if left := unsentEvents(t, database); left != len(meanwhile) {
				t.Errorf("%d events are unsent while the inbox is refused, want all %d committed since", left, len(meanwhile))
			}

			regrant(true)
			awaitReplyPath(t, path, "the reply path confirmed under the row given back", confirmedAndOpen)
			testwait.Until(t, "every event sent", func() (int, bool) { left := unsentEvents(t, database); return left, left == 0 })
			requireStoredOnceInOrder(t, server.AdminURL, "T-1", append(before, meanwhile...))
			requireOutboxReady(t, database, path, "once the row is given back")
			testwait.Until(t, "the line of the refusal", func() (string, bool) {
				written := lines.String()
				return written, strings.Contains(written, `msg="dispatch outbox: the server refused the outbox's inbox"`)
			})
			for line := range strings.Lines(lines.String()) {
				if strings.Contains(line, "refused the outbox's inbox") && !(strings.Contains(line, "level=ERROR") && strings.Contains(line, " inbox="+inbox) && strings.Contains(line, "reason=")) {
					t.Errorf("the line of the refusal is %q, want it at ERROR with the inbox and the reason", line)
				}
			}
			if written := strings.Count(lines.String(), "refused the outbox's inbox"); written != 1 {
				t.Errorf("%d lines name the one refusal, want 1:\n%s", written, lines.String())
			}
		})
	}
}

// A starting Dispatch whose inbox the server refuses never answers ready, even while the refusal's
// callback has not been delivered: with every refusal callback held, the reply path's first probe
// reads the server's refusal from its own subscription before dialOutbox returns, so /readyz and
// /healthz answer 503 from then on and a window send is refused by the fence, nothing sent. The
// reply path keeps probing while the callbacks are held, and once they are delivered it still reads
// refused. A machine id holding a quote, which nats.go cannot match to the server's refusal of its
// inbox, is refused before any dial: dialOutbox answers an error, and Dispatch's boot config refuses
// the id, naming ENVOY_MACHINE_ID, so Dispatch exits with status 1 before it dials or listens.
func TestAStartingDispatchWhoseInboxIsRefusedNeverAnswersReady(t *testing.T) {
	t.Parallel()
	const machine = "outbox-refused-start"
	t.Run("negative log checks read each form", func(t *testing.T) {
		t.Parallel()
		for _, row := range []struct {
			name, message, attributes string
			want                      lineWant
		}{
			{"outbox dial", "dispatch: connect the outbox's reply path", "", logLine("dispatch: connect the outbox's reply path")},
			{"listening", "dispatch: listening", ` addr=127.0.0.1:1234`, logLine("dispatch: listening", "addr", "127.0.0.1:1234")},
		} {
			attributes := ""
			if row.attributes != "" {
				attributes = `,"addr":"127.0.0.1:1234"`
			}
			for _, form := range []struct{ name, line string }{
				{"text", fmt.Sprintf("time=2026-12-18T17:50:20.860Z level=INFO msg=%q%s\n", row.message, row.attributes)},
				{"slog_json", fmt.Sprintf("{\"time\":\"2026-12-18T17:50:20.860Z\",\"level\":\"INFO\",\"msg\":%q%s}\n", row.message, attributes)},
				{"cloud_json", fmt.Sprintf("{\"time\":\"2026-12-18T17:50:20.860Z\",\"severity\":\"INFO\",\"message\":%q%s}\n", row.message, attributes)},
			} {
				t.Run(row.name+"/"+form.name, func(t *testing.T) {
					t.Parallel()
					process := &dispatchProcess{Process: &cmdtest.Process{Output: &cmdtest.LockedBuffer{}}, port: 1234}
					if process.loggedLine(row.want) {
						t.Fatal("the negative assertion refused a start before its forbidden line was logged")
					}
					if _, err := process.Output.Write([]byte(form.line)); err != nil {
						t.Fatal(err)
					}
					if !process.loggedLine(row.want) {
						t.Fatalf("the negative assertion would accept a start after its forbidden %s line:\n%s", form.name, form.line)
					}
				})
			}
		}
	})
	t.Run("a machine id holding a quote", func(t *testing.T) {
		t.Parallel()
		const quoted = `outbox"refused-start`
		server, seed, _ := outboxInboxServer(t, machine, false)
		if path, err := dialOutbox([]string{server.URL()}, testnats.SeedOnly(seed), natsgrant.DispatchOutboxInbox(quoted), nil); err == nil {
			status := path.Status()
			path.Close()
			t.Fatalf("dialOutbox under the machine id %q = a reply path reading %+v, want an error refusing its inbox %q before any dial", quoted, status, natsgrant.DispatchOutboxInbox(quoted))
		}
		process := startDispatchProcessWith(t, storetest.Open(t).Pool.Config().ConnString(), dispatchOptions{
			NATSURL: server.URL(), SkipProvision: true,
			Env: map[string]string{machineIDSetting: quoted, natscred.NkeySeedEnvVar: seed},
		})
		process.WaitExit(t, "its boot under a machine id holding a quote")
		if code := process.Cmd.ProcessState.ExitCode(); code != 1 || !process.loggedLine(logLine("dispatch: resolve boot config").holding("error", machineIDSetting)) ||
			process.loggedLine(logLine("dispatch: connect the outbox's reply path")) || process.loggedLine(process.listeningWant()) {
			t.Fatalf("Dispatch under the machine id %q exited %d; want 1 at its boot config, naming %s, before it dials the outbox or listens:\n%s",
				quoted, code, machineIDSetting, process.Output.String())
		}
	})

	server, seed, _ := outboxInboxServer(t, machine, false)
	database := storetest.Open(t)
	held := make(chan struct{})
	release := sync.OnceFunc(func() { close(held) })
	t.Cleanup(release)
	probes, counted := countedProbes(envoybustest.ReplyPathHooks{RefusalsHeld: held})
	path := dialOutboxAs(t, server.URL(), seed, machine, counted)
	inbox := natsgrant.DispatchOutboxInbox(machine)
	requireOutboxRefused(t, database, path, inbox)
	item := contracts.Envelope{EventID: "refused-start", DedupeKey: "refused-start", Source: "dispatch", SourceEventID: "refused-start",
		Topic: contracts.LegacyDispatchIssueSubject("T-1", "message.created"), Payload: `{}`}
	if err := testwait.Receive(t, "a window send while the inbox is refused", path.WindowUntil(nil).PublishAsync(item)); !errors.Is(err, envoybustest.ErrReplyPathShut) {
		t.Fatalf("a window send while the inbox is refused = %v, want %v", err, envoybustest.ErrReplyPathShut)
	}
	if stored := streamBySubject(t, server.AdminURL); len(stored) != 0 {
		t.Fatalf("the stream holds %v after the fence refused the send, want nothing", stored)
	}
	probes.await(t, 1, "the reply path probing while the refusal callbacks are held")
	requireOutboxRefused(t, database, path, inbox)

	release()
	probes.await(t, 2, "the reply path probing once the held refusal callbacks are delivered")
	requireOutboxRefused(t, database, path, inbox)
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
	dispatchHandler(router, metrics.New(), database, nil, clock.DeadlineAt(testwait.GiveUpAt(t)), natsHealth{outbox: path}, nil, nil, "", nil, nil, issuers{}, nil).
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
