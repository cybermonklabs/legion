//go:build testhooks

package main

import (
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/natscred"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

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
		credential, _, err := natscred.EnvironmentCredential(testnats.SeedOnly(seed)).Option()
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
// probes still answer 200, since the subscription was confirmed once. Once the replies flow again,
// the probe confirms the life and the outbox stores each event committed meanwhile once, in order.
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
	proxy.Restore()

	awaitReplyPath(t, path, "the new life confirmed", confirmedAndOpen)
	testwait.Until(t, "every event sent", func() (int, bool) { left := unsentEvents(t, database); return left, left == 0 })
	requireStoredOnceInOrder(t, server.AdminURL, "T-1", written)
	requireOutboxReady(t, database, path, "once the new life is confirmed")
}

// A grant withdrawn from a running Dispatch stops its outbox alone. Once the reply path has been
// confirmed, a refusal in the connection's same life or in the life after a reconnect leaves /healthz
// and /readyz at 200, so the web app stays in service; /healthz names the refusal, one ERROR line
// names it for the operator however often the reply path probes the refused inbox in one life, and
// nothing is sent. Once the row is given back, the events committed meanwhile reach the stream once,
// in order. The reply path's clock moves 6 seconds in all, so no refusal here lasts the 30 seconds
// after which the reply path reconnects and a second line can come.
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
			fake := clocktest.New(time.Now())
			path := dialOutboxAs(t, proxy.URL(), seed, row.machine, counted, envoybustest.WithClock(fake), envoybustest.WithLogger(slog.New(slog.NewTextHandler(&lines, nil))))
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
			probes.next(t, fake, "the reply path probing its refused inbox while the outbox runs")
			probes.next(t, fake, "the reply path probing its refused inbox a second time while the outbox runs")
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
			probes.next(t, fake, "the reply path probing its inbox under the row given back")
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

var outboxDialFailedLine = logLine(outboxDialFailedMessage)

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
	t.Run("a machine id holding a quote", func(t *testing.T) {
		t.Parallel()
		const quoted = `outbox"refused-start`
		server, seed, _ := outboxInboxServer(t, machine, false)
		if path, err := dialOutbox([]string{server.URL()}, testnats.SeedOnly(seed), natscred.EnvironmentCredential(testnats.SeedOnly(seed)), natsgrant.DispatchOutboxInbox(quoted), nil, envoybustest.WithLogger(envoybustest.Logger(t))); err == nil {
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
			process.loggedLine(outboxDialFailedLine) || process.loggedLine(process.listeningWant()) {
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
