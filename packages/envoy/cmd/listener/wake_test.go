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

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The wake report's wire shape is what the Legion daemon's decoder reads
// (packages/daemon/internal/intake/decode.go, decodeListenerWake): a kind, the listener's own
// clock in epoch milliseconds, and any role token, session or followed topic the kind needs.
// A role report names no session and an agent or followed-topic report no role, so a daemon
// never matches one against the wrong claim.
func TestTheWakeReportsWireShape(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		report wakeReport
		want   map[string]any
	}{
		{
			name:   "a role message",
			report: wakeReport{Kind: wakeKindRole, Role: "legion-legion-legion-208-implementer", At: 1762070400000},
			want:   map[string]any{"kind": "role_message", "role": "legion-legion-legion-208-implementer", "at": float64(1762070400000)},
		},
		{
			name:   "an agent message",
			report: wakeReport{Kind: wakeKindAgent, Session: "session-1", At: 1762070400000},
			want:   map[string]any{"kind": "agent_message", "session": "session-1", "at": float64(1762070400000)},
		},
		{
			name:   "a followed topic",
			report: wakeReport{Kind: wakeKindFollowed, Session: "session-1", Topic: "notifications.team.example", At: 1762070400000},
			want:   map[string]any{"kind": "followed_topic", "session": "session-1", "topic": "notifications.team.example", "at": float64(1762070400000)},
		},
		{
			name:   "the liveness report",
			report: wakeReport{Kind: wakeKindReady, At: 1762070400000},
			want:   map[string]any{"kind": "listener_ready", "at": float64(1762070400000)},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			encoded, err := json.Marshal(tc.report)
			if err != nil {
				t.Fatalf("encode the report: %v", err)
			}
			var got map[string]any
			if err := json.Unmarshal(encoded, &got); err != nil {
				t.Fatalf("decode the report: %v", err)
			}
			if len(got) != len(tc.want) {
				t.Fatalf("report = %v, want exactly %v", got, tc.want)
			}
			for key, value := range tc.want {
				if got[key] != value {
					t.Fatalf("report[%s] = %v, want %v", key, got[key], value)
				}
			}
		})
	}
}

// A report with no bus to publish on is dropped, never a panic: a listener built without a
// client in a test answers its 404s as it always did.
func TestAWakeReportWithNoBusIsDropped(t *testing.T) {
	t.Parallel()
	publishWakeReport(context.Background(), clock.Real(), nil, logging.New("test"), wakeReport{Kind: wakeKindReady}, freshWakeID(), wakeProject{})
	reportAgentWake(nil, logging.New("test"), "", "", legionEntryRead{})
	if !bus.StreamCaptures(bus.LegionWakeTopic) {
		t.Fatalf("the stream does not capture the wake topic")
	}
}

// wakeLogged is the first line of logs, a wake report's log of one JSON object a line, whose
// message is msg, decoded. The row fails, printing the log, when no line is.
func wakeLogged(t *testing.T, logs *lockedBuffer, msg string) map[string]any {
	t.Helper()
	line, ok := logtest.LineWhere(logtest.JSONLines(t, logs.String()), func(line map[string]any) bool {
		return line["msg"] == msg
	})
	if !ok {
		t.Fatalf("the report logged no %q:\n%s", msg, logs.String())
	}
	return line
}

// Every wake report the listener publishes is an envelope the stream takes and a Legion daemon
// reads. The report's payload was proven above and the feature was still dead: an envelope
// missing one required field is dropped by publishWakeReport's own Validate, and a dropped
// listener_ready holds every daemon's release gate shut for ever (the daemon's
// workflowRuntime.listenerLive). So this reads what actually crossed the bus, for each of the
// four kinds, and checks every field contracts.Envelope.Validate requires — source_event_id,
// the one that was missing, among them.
func TestEveryWakeReportCrossesTheBusAsAValidEnvelope(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	requireEveryWakeReportCrossesTheBus(t, url, url, func(_ int, publish func()) { publish() })
}

// TestEveryWakeReportCrossesTheBusOnceThoughTheStreamAcknowledgesItLate is the row above, with the
// reports' client reaching the server through a proxy that holds the stream's acknowledgement of
// the first report for half as long again as a report's attempt (wakeReportAttempt), the latency
// of a stand-in that answers late on purpose (testwait.Pause). The row reads one message for each
// report, so a report the stream stored and acknowledged after its attempt had ended on the wall
// clock, which the report then publishes again, is read in the next report's place: no verdict of
// the row turns on how soon an acknowledgement comes.
func TestEveryWakeReportCrossesTheBusOnceThoughTheStreamAcknowledgesItLate(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	proxy := testnats.StartProxy(t, url)
	requireEveryWakeReportCrossesTheBus(t, proxy.URL(), url, func(report int, publish func()) {
		if report != 0 {
			publish()
			return
		}
		// The reader's own timers are held to the give-up (bus.WithClock(heldToTheGiveUp(t))), so
		// its connect's reads end when the server answers them.
		reader, err := bus.Connect([]string{url}, answeredRequests(t), bus.WithClock(heldToTheGiveUp(t)))
		if err != nil {
			t.Fatalf("connect the reader of what the stream holds: %v", err)
		}
		defer reader.Close()
		proxy.FreezeServerReplies()
		published := make(chan struct{})
		go func() {
			defer close(published)
			publish()
		}()
		testwait.Until(t, "the stream to hold the first report, whose acknowledgement the proxy holds", func() (int, bool) {
			stored := storedWakeCount(t, reader)
			return stored, stored >= 1
		})
		testwait.Pause(wakeReportAttempt + wakeReportAttempt/2)
		proxy.Restore()
		<-published
	})
}

// requireEveryWakeReportCrossesTheBus publishes a report of each kind through a client of the
// server at clientURL, each publish made inside around (around(i, publish) for the i-th report),
// and reads what crossed the bus on a core subscriber of readURL, one message for each report,
// each under its key as its stream message id and its dedupe key, with the event id made of it.
func requireEveryWakeReportCrossesTheBus(t *testing.T, clientURL, readURL string, around func(report int, publish func())) {
	t.Helper()
	// The client's own timers are held to the give-up (bus.WithClock(heldToTheGiveUp(t))), as its
	// acknowledgement wait is: the stream's ensure and the bucket opens of its start end when the
	// server answers them. The proxy of the late row holds the server's replies and cuts nothing, so
	// the client never reconnects.
	client, err := bus.ConnectOwningStream([]string{clientURL}, bus.WithReplicas(1), answeredRequests(t), startGuardAtGiveUp(t),
		bus.WithClock(heldToTheGiveUp(t)), bus.WithPublishAcknowledgementClock(heldToTheGiveUp(t)))
	if err != nil {
		t.Fatalf("connect the bus: %v", err)
	}
	t.Cleanup(client.Close)
	conn := testnats.Connect(t, readURL)
	t.Cleanup(conn.Close)
	subscription, err := conn.SubscribeSync(bus.LegionWakeTopic)
	if err != nil {
		t.Fatalf("subscribe to %s: %v", bus.LegionWakeTopic, err)
	}
	t.Cleanup(func() { _ = subscription.Unsubscribe() })
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the subscription: %v", err)
	}

	for i, report := range []wakeReport{
		{Kind: wakeKindRole, Role: "legion-legion-legion-208-implementer"},
		{Kind: wakeKindAgent, Session: "session-1"},
		{Kind: wakeKindFollowed, Session: "session-1", Topic: "notifications.team.example"},
		{Kind: wakeKindReady},
	} {
		// The report's attempt, budget and retry waits and the client's acknowledgement wait are held
		// to the give-up (heldToTheGiveUp), so each report is one attempt that ends when the stream
		// answers it, however late, and the row reads one message per report. Each goes under the
		// key its producer gives it: the route's role wake and listener_ready one of their own
		// (freshWakeID), the route's agent wake its message's (agentWakeID), and a followed-topic
		// report its interval's, stored once under it (storeKeyedWake), as the delivery stores it.
		// Each goes on the project its producer reads too: the role's token names one, whose copy the
		// row's subscriber of the shared subject does not hear, and the sessions have no registry
		// entry, so their reports are the shared subject's alone, as listener_ready is.
		reportClock := heldToTheGiveUp(t)
		logger := logging.New("test")
		var key string
		var stored error
		project := wakeProject{}
		switch report.Kind {
		case wakeKindRole:
			project = roleWakeProject(report.Role)
		case wakeKindAgent, wakeKindFollowed:
			project = wakeProject{cause: wakeCauseNoEntry}
		}
		testwait.Returns(t, "the "+report.Kind+" report to be published", func() {
			around(i, func() {
				switch report.Kind {
				case wakeKindFollowed:
					now := time.Now()
					report.At = now.UnixMilli()
					key = followedWakeID(report.Session, report.Topic, now)
					stored = storeKeyedWake(context.Background(), reportClock, client, logger, report, key, project)
					return
				case wakeKindAgent:
					key = agentWakeID(report.Session, id.New())
				default:
					key = freshWakeID()
				}
				publishWakeReport(context.Background(), reportClock, client, logger, report, key, project)
			})
		})
		if stored != nil {
			t.Fatalf("store the followed-topic wake: %v", stored)
		}
		message, err := subscription.NextMsgWithContext(testwait.Context(t))
		if err != nil {
			t.Fatalf("the %s report never reached %s: %v", report.Kind, bus.LegionWakeTopic, err)
		}
		var item contracts.Envelope
		if err := json.Unmarshal(message.Data, &item); err != nil {
			t.Fatalf("decode the %s report's envelope: %v", report.Kind, err)
		}
		if err := item.Validate(); err != nil {
			t.Fatalf("the %s report's envelope is not valid: %v", report.Kind, err)
		}
		for _, required := range []struct{ field, value string }{
			{"event_id", item.EventID},
			{"source", item.Source},
			{"source_event_id", item.SourceEventID},
			{"topic", item.Topic},
			{"dedupe_key", item.DedupeKey},
			{"payload_summary", item.PayloadSummary},
			{"trace_id", item.TraceID},
			{"payload", item.Payload},
		} {
			if strings.TrimSpace(required.value) == "" {
				t.Errorf("the %s report's envelope carries no %s", report.Kind, required.field)
			}
		}
		if item.IssuedAt == 0 {
			t.Errorf("the %s report's envelope carries no issued_at", report.Kind)
		}
		if item.Source != "envoy" || item.Topic != bus.LegionWakeTopic {
			t.Errorf("the %s report crossed as source %q on %q, want envoy on %s",
				report.Kind, item.Source, item.Topic, bus.LegionWakeTopic)
		}
		var payload map[string]any
		if err := json.Unmarshal([]byte(item.Payload), &payload); err != nil {
			t.Fatalf("decode the %s report's payload: %v", report.Kind, err)
		}
		if payload["kind"] != report.Kind {
			t.Errorf("the %s report's payload says kind %v", report.Kind, payload["kind"])
		}
		if item.EventID != keyedEventID(key) || item.DedupeKey != key || message.Header.Get(nats.MsgIdHdr) != key {
			t.Errorf("the %s report's event ID %q, dedupe key %q and message ID %q, want IDs derived from %q",
				report.Kind, item.EventID, item.DedupeKey, message.Header.Get(nats.MsgIdHdr), key)
		}
		if report.Kind == wakeKindFollowed && (payload["topic"] != report.Topic || payload["session"] != report.Session) {
			t.Errorf("followed-topic payload = %v, want topic %s and session %s", payload, report.Topic, report.Session)
		}
	}
}

// R3: a wake report is retried until the bus takes it. Losing one is not "one wake late": the
// daemon arms a backstop for a phase worker of an open phase alone, so a released architect, and
// a worker whose phase is closed, have nothing else that brings their pod back, and the daemon's
// stranded report passes over a released claim no wake ever touched. A report dropped while the
// stream is out of reach — a reconnect, a stream not yet reconciled — would leave such a tree
// stalled with nothing saying so.
//
// The bus here is out of reach exactly that way: a client of an account whose stream does not
// exist yet cannot publish to it at all, and the stream arrives while the report is retrying. The
// report runs on a fake clock, so its wait before the next attempt ends where the row moves it,
// once the stream is there.
func TestAWakeReportIsRetriedUntilTheBusTakesIt(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	requireAWakeReportIsRetriedUntilTheBusTakesIt(t, url, url, nil, func(*bus.Client) {})
}

// TestAWakeReportIsRetriedUntilTheBusTakesItThoughTheStreamAcknowledgesTheRetryLate is the row
// above, with the report's client reaching the server through a proxy that holds the stream's
// acknowledgement of the retried attempt for three times a report's attempt (wakeReportAttempt),
// past the bus's own five-second bound on an acknowledgement. The row moves the report's clock
// once, so a retried attempt that the client's acknowledgement bound ended on the wall clock waits
// for a third attempt that never comes: no verdict of the row turns on how soon an acknowledgement
// comes.
func TestAWakeReportIsRetriedUntilTheBusTakesItThoughTheStreamAcknowledgesTheRetryLate(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	proxy := testnats.StartProxy(t, url)
	requireAWakeReportIsRetriedUntilTheBusTakesIt(t, proxy.URL(), url, proxy.FreezeServerReplies, func(owner *bus.Client) {
		testwait.Until(t, "the stream to hold the retried report, whose acknowledgement the proxy holds", func() (int, bool) {
			stored := storedWakeCount(t, owner)
			return stored, stored >= 1
		})
		testwait.Pause(3 * wakeReportAttempt)
		proxy.Restore()
	})
}

// requireAWakeReportIsRetriedUntilTheBusTakesIt is the retry row over a report client of the
// server at clientURL, on url's stream: beforeRetry, when it is not nil, runs once the stream
// exists and before the report's clock moves to the retry, and afterRetry once it has moved, with
// the stream's owner. The retried attempt's outcome is read off the report's log before the row
// waits for its goroutine, so an attempt that failed fails the row by name. The report client's
// acknowledgement wait and its own timers (bus.WithClock), and the stream owner's own timers, are
// held to the give-up (heldToTheGiveUp), while the first attempt finds no stream and is answered
// at once (no responders) so it still fails and retries. The proxy of the late row holds the
// server's replies and cuts nothing, so no client reconnects.
func requireAWakeReportIsRetriedUntilTheBusTakesIt(t *testing.T, clientURL, url string, beforeRetry func(), afterRetry func(owner *bus.Client)) {
	t.Helper()
	client, err := bus.Connect([]string{clientURL}, answeredRequests(t), bus.WithClock(heldToTheGiveUp(t)), bus.WithPublishAcknowledgementClock(heldToTheGiveUp(t)))
	if err != nil {
		t.Fatalf("connect the bus: %v", err)
	}
	t.Cleanup(client.Close)
	start := time.Unix(0, 0)
	reportClock := clocktest.New(start)
	logs := &lockedBuffer{}
	lifetime, stopListener := context.WithCancel(context.Background())
	t.Cleanup(stopListener)
	reported := make(chan struct{})
	go func() {
		defer close(reported)
		publishWakeReport(lifetime, reportClock, client, logging.NewWithWriter("test", logs),
			wakeReport{Kind: wakeKindAgent, Session: "session-released"}, agentWakeID("session-released", id.New()), wakeProject{})
	}()

	// The first attempt finds no stream and ends: the report says it will try again and waits
	// for its next attempt on its own clock.
	testwait.Next(t, "the report's first attempt to fail and say it is retried", logs.Stream(), func(line string) bool {
		return strings.Contains(line, "retrying until the bus takes it")
	})
	if retrying := wakeLogged(t, logs, "legion wake report not published; retrying until the bus takes it"); retrying["attempts"] != float64(1) {
		t.Fatalf("the report's first failure was logged as attempt %v, want 1: %v", retrying["attempts"], retrying)
	}
	reportClock.AwaitArmedAt(t, "the report's wait before its second attempt", start.Add(wakeReportRetry))

	// The stream arrives only once the first attempt has ended, as a reconnect or a deployment's
	// first reconcile brings it back: a report published once, however long its own bound, is gone
	// by then, and only a retry still has it to send.
	owner, err := bus.ConnectOwningStream([]string{url}, bus.WithReplicas(1), answeredRequests(t), startGuardAtGiveUp(t), bus.WithClock(heldToTheGiveUp(t)))
	if err != nil {
		t.Fatalf("create the stream: %v", err)
	}
	t.Cleanup(owner.Close)
	if beforeRetry != nil {
		beforeRetry()
	}
	reportClock.Advance(wakeReportRetry)
	afterRetry(owner)
	if retried := testwait.Next(t, "the retried attempt's outcome in the report's log", logs.Stream(), func(line string) bool {
		return strings.Contains(line, "legion wake report") && strings.Contains(line, `"attempts":2`)
	}); !strings.Contains(retried, "legion wake report published") {
		t.Fatalf("the retried attempt was not published: %s", retried)
	}
	testwait.Receive(t, "the retried report to be published and its goroutine to end", reported)

	if published := wakeLogged(t, logs, "legion wake report published"); published["attempts"] != float64(2) {
		t.Fatalf("the report was published at attempt %v, want its second, the retry: %v", published["attempts"], published)
	}

	// What the report is read from is the stream, not the subject: a publish the stream never
	// acknowledged still reaches a core subscriber of that subject, and a wake the stream does
	// not hold reaches no daemon's durable and survives no daemon restart (R3).
	message, err := owner.JS().GetLastMsg(bus.Stream, bus.LegionWakeTopic)
	if err != nil {
		t.Fatalf("the stream never stored the agent_message report: %v", err)
	}
	var item contracts.Envelope
	if err := json.Unmarshal(message.Data, &item); err != nil {
		t.Fatalf("decode the report's envelope: %v", err)
	}
	if err := item.Validate(); err != nil {
		t.Fatalf("the retried report's envelope is not valid: %v", err)
	}
	if !strings.Contains(item.Payload, `"session":"session-released"`) {
		t.Fatalf("the stream holds %q, not the retried report of session-released", item.Payload)
	}
}

// A wake report the server refuses under the listener's grant is given up at its first attempt,
// naming the refusal, rather than published again until its five-minute budget runs out with one
// of the reports in flight held all that time: the grant refuses it again however often it is
// sent.
//
// The report runs on a fake clock the row never moves, and the client's acknowledgement wait is
// held to the give-up (heldToTheGiveUp): its attempt's bound, its budget, its wait before a retry
// and the client's acknowledgement wait end at no moment before the give-up, so the refusal is what
// answers the publish (bus.ErrPublishDenied), and a report that waited for any of them instead
// would not return before the shared wait fails it. The admin's client that creates the stream,
// and the listener's client, hold their own timers to the give-up (bus.WithClock), the admin's
// start's hang guard (startGuardAtGiveUp) among them, so the stream's creation and each client's
// start end when the server answers them.
func TestAWakeReportTheGrantRefusesIsGivenUpAtOnce(t *testing.T) {
	t.Parallel()
	client := deniedGrantClientOwnedWith(t, []bus.ConnectOption{startGuardAtGiveUp(t), bus.WithClock(heldToTheGiveUp(t))},
		[]bus.ConnectOption{bus.WithClock(heldToTheGiveUp(t)), bus.WithPublishAcknowledgementClock(heldToTheGiveUp(t))}, bus.LegionWakeTopic)
	logs := &lockedBuffer{}
	lifetime, stopListener := context.WithCancel(context.Background())
	t.Cleanup(stopListener)
	started := time.Now()
	testwait.Returns(t, "the refused report to be given up", func() {
		publishWakeReport(lifetime, clocktest.New(time.Unix(0, 0)), client, logging.NewWithWriter("test", logs),
			wakeReport{Kind: wakeKindAgent, Session: "session-denied"}, agentWakeID("session-denied", id.New()), wakeProject{})
	})
	elapsed := time.Since(started)
	output := logs.String()
	// A wall-time verdict, kept on the machine's clock on purpose.
	if strings.Contains(output, "retrying until the bus takes it") || elapsed > wakeReportAttempt+3*time.Second {
		t.Fatalf("the refused report was retried, or ended after %s, want one attempt within %s:\n%s",
			elapsed.Round(time.Millisecond), wakeReportAttempt+3*time.Second, output)
	}
	refused := wakeLogged(t, logs, "legion wake report not published")
	if errText, _ := refused["error"].(string); !strings.Contains(errText, `bus: NATS denied the publish to "`+bus.LegionWakeTopic) {
		t.Fatalf("the refused report's log names no refusal:\n%s", output)
	}
	if refused["attempts"] != float64(1) {
		t.Fatalf("the refused report was given up after %v attempts, want 1:\n%s", refused["attempts"], output)
	}
}

// One report retries for up to wakeReportBudget, and during a bus outage one is raised per role
// send with no holder and per message nothing can place. So the reports run under the
// listener's own lifetime, which the shutdown ends, and no more than wakeReportsInFlight run at
// once: without both, an outage piles up a goroutine and a report per such request for minutes,
// and the shutdown leaves every one of them running.
func TestWakeReportsEndWithTheListenerAndAreCappedInFlight(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	// The client's own timers are held to the give-up (bus.WithClock(heldToTheGiveUp(t))), so its
	// start ends when the server answers it. The close that follows is the outage the row needs.
	client, err := bus.ConnectOwningStream([]string{url}, bus.WithReplicas(1), answeredRequests(t), startGuardAtGiveUp(t), bus.WithClock(heldToTheGiveUp(t)))
	if err != nil {
		t.Fatalf("connect the bus: %v", err)
	}
	// A closed connection is the outage: every publish from here fails and every report retries.
	client.Close()
	lifetime, stopListener := context.WithCancel(context.Background())
	t.Cleanup(stopListener)
	reporter := newWakeReporter(lifetime, client)
	// The reports' clock never moves, so each one, its first attempt failed, waits for a second
	// that never comes: every one is still retrying when the listener stops, however long the
	// raising took.
	start := time.Unix(0, 0)
	reportClock := clocktest.New(start)
	reporter.clock = reportClock
	deps := &listenerDeps{wakes: reporter}
	logs := &lockedBuffer{}
	logger := logging.NewWithWriter("test", logs)

	for i := range wakeReportsInFlight {
		reportAgentWake(deps, logger, fmt.Sprintf("session-%d", i), id.New(), legionEntryRead{})
	}
	if got := len(reporter.slots); got != wakeReportsInFlight {
		t.Fatalf("%d reports are in flight after %d were raised, want every slot taken", got, wakeReportsInFlight)
	}
	reportAgentWake(deps, logger, "one-too-many", id.New(), legionEntryRead{})
	if got := len(reporter.slots); got != wakeReportsInFlight {
		t.Fatalf("a report past the cap left %d in flight, want it dropped at %d", got, wakeReportsInFlight)
	}
	if dropped := logs.Lines("legion wake report dropped: too many are already retrying"); !strings.Contains(dropped, `"session":"one-too-many"`) {
		t.Fatalf("the report past the cap was not dropped by name; the drops logged:\n%s", dropped)
	}
	reportClock.AwaitArmedCountAt(t, "every report in flight to wait for its second attempt", start.Add(wakeReportRetry), wakeReportsInFlight)

	// The listener stops: every report still retrying ends with it, rather than holding its
	// goroutine for the rest of its budget.
	stopListener()
	awaitNoWakeInFlight(t, reporter)
}

// listedWakeSubjects are the wake subjects the publish route refuses, the topics
// bus.IsLegionWakeSubject names as the publish route hands it a topic it has trimmed, and
// listedOtherSubjects topics it does not name. A token no daemon names (INFRA) is still of the
// form, and so is a wildcard token, whose stored copy a consumer filtering that place with a
// wildcard reads. Each is spelled out, so a listener that builds a wake subject another way fails
// the rows.
var (
	listedWakeSubjects = []string{
		"notifications.legion.wake",
		"notifications.legion.acme.wake",
		"notifications.legion.other.wake",
		"notifications.legion.INFRA.wake",
		"notifications.legion.*.wake",
		"notifications.legion.>.wake",
	}
	listedOtherSubjects = []string{
		"notifications.legion.acme.state",
		"notifications.legion.acme.controller",
		"notifications.legion.acme.wake.more",
		"notifications.legion.wake.more",
		"notifications.team.acme.wake",
	}
)

// The publish route's test of a wake subject (bus.IsLegionWakeSubject) names each subject of
// listedWakeSubjects and none of listedOtherSubjects. A subject whose token is empty is none
// either.
func TestIsLegionWakeSubjectNamesEveryWakeSubjectAndNoOther(t *testing.T) {
	t.Parallel()
	for _, subject := range listedWakeSubjects {
		if !bus.IsLegionWakeSubject(subject) {
			t.Errorf("IsLegionWakeSubject(%q) = false, want true: a Legion daemon acts on a wake it reads there", subject)
		}
	}
	for _, subject := range append(slices.Clone(listedOtherSubjects), "notifications.legion..wake") {
		if bus.IsLegionWakeSubject(subject) {
			t.Errorf("IsLegionWakeSubject(%q) = true, want false: it is no wake subject", subject)
		}
	}
}

// Security[untrusted-input]: the publish route refuses every subject of listedWakeSubjects, the
// shared one and each project's, to every caller. A Legion daemon acts on what it reads there - it
// wakes the pod a role token or a session names, and holds its whole release gate open on a
// `listener_ready` report - and a caller of this route chooses every field of the envelope and the
// payload, source "envoy" included, so a session that could publish there could wake pods at will
// and keep that gate open with a report dated in the future.
//
// A shared listener answers each 400 naming the subject, and each with a space after it too; with a
// space before it as well, the topic does not begin notifications., and the route's earlier rule
// answers that 400. The stream then holds nothing under notifications.legion., so neither the
// publish nor a wake it raised was stored. The daemon's state lane, notifications.legion.acme.state,
// is still taken. Each row sends source envoy or none, since the route refuses sources dispatch
// and github before any rule of the topic (publisherSourceRefusal).
//
// An edge listener refuses each 403 topic_not_published by its own rule, which answers first
// (edgePublishRefusal), its own project's wake subject among them, and stores nothing. Each row
// is sent as the token's own session under source agent or none, which the edge's sender rule,
// asked before it, takes (edgeSenderRefusal).
func TestThePublishRouteRefusesEveryWakeSubject(t *testing.T) {
	t.Parallel()
	// heldUnderLegion is every message the stream on client's server holds under
	// notifications.legion., in stream order.
	heldUnderLegion := func(t *testing.T, client *bus.Client) []string {
		t.Helper()
		held, err := readStored(testwait.Context(t), client, contracts.LegionNoticeTopicPrefix+">")
		if err != nil {
			t.Fatalf("read what the stream holds under %s: %v", contracts.LegionNoticeTopicPrefix, err)
		}
		subjects := make([]string, 0, len(held))
		for _, message := range held {
			subjects = append(subjects, message.Subject)
		}
		return subjects
	}

	t.Run("a shared listener", func(t *testing.T) {
		t.Parallel()
		d, client := keptRoleDeps(t)
		reportWakes(t, d)
		publish := func(topic, source string) *httptest.ResponseRecorder {
			fields := map[string]any{"topic": topic, "message": "a forged wake"}
			if source != "" {
				fields["source"] = source
			}
			recorder, _ := publishThrough(d, messageJSON(t, fields, nil))
			return recorder
		}
		for _, subject := range listedWakeSubjects {
			for _, topic := range []string{subject, subject + " ", " " + subject + " "} {
				for _, source := range []string{"envoy", ""} {
					what := fmt.Sprintf("a publish to %q under source %q", topic, source)
					refused := publish(topic, source)
					refusal := requireRefusalNaming(t, what, refused.Code, refused.Body.String(), http.StatusBadRequest, "topic")
					notNotifications := strings.HasPrefix(topic, " ") && refusal.Error == "topic must begin with "+bus.NotificationTopicPrefix
					if !notNotifications && !strings.Contains(refusal.Error, "cannot publish to "+subject+";") {
						t.Errorf("%s was refused %q, want the refusal to name %s", what, refusal.Error, subject)
					}
					// A wake the route raised takes a slot of the reporter before the route
					// answers, so once none is in flight every one has been stored.
					awaitNoWakeInFlight(t, d.wakes)
					if held := heldUnderLegion(t, client); len(held) != 0 {
						t.Fatalf("after %s the stream holds messages on %v, want nothing stored and no wake", what, held)
					}
				}
			}
		}
		const stateLane = "notifications.legion.acme.state"
		for _, source := range []string{"envoy", ""} {
			taken := publish(stateLane, source)
			var item contracts.Envelope
			if err := json.Unmarshal(taken.Body.Bytes(), &item); taken.Code != http.StatusOK || err != nil || item.Topic != stateLane {
				t.Fatalf("a publish to %s under source %q: status %d body %s (%v); want 200 with its envelope", stateLane, source, taken.Code, taken.Body.String(), err)
			}
		}
		awaitNoWakeInFlight(t, d.wakes)
		if held := heldUnderLegion(t, client); !slices.Equal(held, []string{stateLane, stateLane}) {
			t.Fatalf("the stream holds messages on %v under %s, want the two publishes to %s alone and no wake", held, contracts.LegionNoticeTopicPrefix, stateLane)
		}
	})

	t.Run("an edge listener", func(t *testing.T) {
		t.Parallel()
		rig := newEdgeRigServing(t, []string{"PRIV"})
		const sender = "ses_wake_refusal_edge_sender"
		token := rig.personToken(sender, "PRIV")
		for _, topic := range []string{
			"notifications.legion.wake",
			"notifications.legion.acme.wake",
			"notifications.legion.other.wake",
			"notifications.legion.priv.wake",
		} {
			for _, source := range []string{"agent", ""} {
				fields := map[string]any{"topic": topic, "message": "a forged wake", "source_session": sender}
				if source != "" {
					fields["source"] = source
				}
				requireEdgeRefusal(t, rig.call(t, http.MethodPost, token, "/v1/messages/publish", messageJSON(t, fields, nil)),
					http.StatusForbidden, "topic_not_published", fmt.Sprintf("an edge publish to %s under source %q", topic, source))
			}
		}
		if held := heldUnderLegion(t, rig.harness.client); len(held) != 0 {
			t.Fatalf("after the edge's refusals the stream holds messages on %v, want nothing stored", held)
		}
	})
}

// Each wake producer (wakeProducerSites) stores its wake of project A on A's wake subject and on
// the shared one: one copy on each, one envelope but for its topic, each copy's topic the subject
// that stores it, the shared copy under the report's key and the project copy under that key with
// its subject appended (bus.ForwardMsgID). The rows are an inventory of the producers, one for each
// call site (wakeProducers), and listener_ready's row reads both its reports on the shared subject
// alone. Before any row runs, the test holds the package's sources to that inventory
// (requireWakeProducerInventory), so a producer with no row fails it.
//
// A report counts as stored only once both copies are. A row of each producer's retry rule holds
// the project copy's first publish past its attempt bound on a fake clock (projectCopyHeld), and
// reads that the report is not done until the project copy is stored: the route's report retries,
// the durable's agent wake and the followed-topic wake send their message back, and the sweep's
// report is raised again at its next pass. Each later attempt meets its shared copy as a duplicate
// and stores no second one.
func TestEachWakeIsStoredOnItsProjectsSubjectAndTheSharedOne(t *testing.T) {
	t.Parallel()
	requireWakeProducerInventory(t)
	rig := newWakeCopiesRig(t)
	client := rig.harness.client
	// The rows run one after the other on the rig: they share its stream and its routes.
	for _, producer := range wakeProducers() {
		t.Run(producer.site, func(t *testing.T) {
			raised := producer.raise(t, rig, wakeRowProject)
			requireOneWakeOnEachSubject(t, producer.site, storedWakeCopies(t, client, raised.kind, raised.name), raised, wakeRowProjectSubject)
		})
	}

	t.Run("the issue role and the controller role name their project in either role-name form", func(t *testing.T) {
		for _, role := range []string{
			"legion-acme-acme-901-reviewer",
			"ACME.legion-acme-acme-902-reviewer",
			"legion-acme-controller",
			"ACME.legion-acme-controller",
		} {
			t.Run(role, func(t *testing.T) {
				// The routes canonicalize their role names before reporting. Give the reporter each
				// form directly so its project lookup must also accept the project-qualified form.
				reportRoleWake(rig.deps, rig.deps.delivery.logger, role)
				awaitNoWakeInFlight(t, rig.deps.wakes)
				requireOneWakeOnEachSubject(t, role, storedWakeCopies(t, client, wakeKindRole, role),
					wakeRaised{kind: wakeKindRole, name: role, key: "legion.wake.", keyPrefix: true}, wakeRowProjectSubject)
			})
		}
	})

	t.Run("wake.go startListenerReadyReports: the report at the start and each at its interval on the shared subject alone", func(t *testing.T) {
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		// The interval is the reports' real one, a ticker of the loop's own, so the row waits a few
		// of its milliseconds for the loop's second report.
		startListenerReadyReports(ctx, client, logging.New("test"), 10*time.Millisecond)
		testwait.Until(t, "the report at the start and one at the interval to be stored", func() (int, bool) {
			stored := len(storedWakeCopies(t, client, wakeKindReady, "")[bus.LegionWakeTopic])
			return stored, stored >= 2
		})
		stop()
		for subject, held := range storedWakeCopies(t, client, wakeKindReady, "") {
			if subject != bus.LegionWakeTopic {
				t.Errorf("the stream holds the listener_ready reports %v on %s, want them on %s alone", held, subject, bus.LegionWakeTopic)
			}
		}
	})

	t.Run("confirmed.go roleSend.noHolder: the route's report is retried until its project copy is stored", func(t *testing.T) {
		role := rig.role(wakeRowProject)
		// The route's reports run on a reporter of the row's own, over the held client, whose clock
		// the row moves past the held attempt's bound and the wait before the report's next attempt.
		held, withheld := rig.projectCopyHeld(t, role)
		lifetime, stop := context.WithCancel(context.Background())
		t.Cleanup(stop)
		reporter := newWakeReporter(lifetime, held)
		reportClock := clocktest.New(time.Unix(0, 0))
		reporter.clock = reportClock
		routeWakes := rig.deps.wakes
		rig.deps.wakes = reporter
		t.Cleanup(func() { rig.deps.wakes = routeWakes })
		if status, body := rig.publishToRole(t, role); status != http.StatusNotFound {
			t.Fatalf("the publish to %s, which no session holds: status %d, body %s; want 404", role, status, body)
		}
		endHeldAttempt(t, reportClock, withheld, func() bool { return len(reporter.slots) == 0 })
		retry := reportClock.Now().Add(wakeReportRetry)
		reportClock.AwaitArmedAt(t, "the report's wait before its second attempt", retry)
		if copies := storedWakeCopies(t, client, wakeKindRole, role); len(reporter.slots) != 1 ||
			len(copies[bus.LegionWakeTopic]) != 1 || len(copies[wakeRowProjectSubject]) != 0 {
			t.Fatalf("with its project copy unanswered, %d reports are in flight and the stream holds %v; want the report waiting for its second attempt with its shared copy alone stored",
				len(reporter.slots), copies)
		}
		withheld.Release()
		reportClock.Set(retry)
		awaitNoWakeInFlight(t, reporter)
		requireOneWakeOnEachSubject(t, "the retried route report", storedWakeCopies(t, client, wakeKindRole, role),
			wakeRaised{kind: wakeKindRole, name: role, key: "legion.wake.", keyPrefix: true}, wakeRowProjectSubject)
	})

	// sentBackUntilStored delivers item through a durable of its own over its one subject to the
	// listener's handler of cfg, over a client whose project copy of the wake naming name is held
	// back (projectCopyHeld) and on a clock of the row's own: it moves that clock past the held
	// attempt's bound and requires the first delivery to store the wake's shared copy alone and to
	// be answered with a NAK, which sends the message back. It then lets the held copy on, asks the
	// server for the redelivery at once (ackWatch.redeliverNow) where the NAK asked it to wait, as
	// the followed-topic wake's does (durableRetryDelay), and requires that delivery to meet both
	// copies stored and the message to be acknowledged. kind is the wake's.
	sentBackUntilStored := func(t *testing.T, cfg listenerDeliveryHandlerConfig, consumerOf string, item contracts.Envelope, kind, name string) {
		t.Helper()
		acks := watchAcks(t, rig.url)
		held, withheld := rig.projectCopyHeld(t, name)
		attemptClock := clocktest.New(time.Unix(0, 0))
		cfg.client, cfg.clock = held, attemptClock
		handler := jetStreamDeliveryHandler(cfg)
		released := make(chan struct{})
		delivered := make(chan uint64, consumerMaxDeliver)
		run := startEnvelopeDeliveryThrough(t, rig.harness, func(msg *nats.Msg) {
			meta, err := msg.Metadata()
			if err != nil {
				t.Errorf("read the delivery's metadata: %v", err)
				return
			}
			if meta.NumDelivered > 1 {
				select {
				case <-released:
				case <-t.Context().Done():
					return
				}
			}
			handler(msg)
			delivered <- meta.NumDelivered
		}, consumerOf, item)
		endHeldAttempt(t, attemptClock, withheld, func() bool { return len(delivered) > 0 })
		if first := testwait.Receive(t, "the first delivery to be handled", delivered); first != 1 {
			t.Fatalf("the first delivery handled was delivery %d", first)
		}
		answer := acks.answer(t, run.consumer, run.seq, 1)
		if answer.acknowledged() {
			t.Fatalf("the first delivery was answered %s, with the stream holding %v of its wake; want it sent back until its project copy is stored",
				answer, storedWakeCopies(t, client, kind, name))
		}
		if copies := storedWakeCopies(t, client, kind, name); len(copies[bus.LegionWakeTopic]) != 1 || len(copies[wakeRowProjectSubject]) != 0 {
			t.Fatalf("the message was sent back with the stream holding %v of its wake, want the shared copy alone", copies)
		}
		withheld.Release()
		close(released)
		if answer.delay > 0 {
			acks.redeliverNow(t, answer)
		}
		if second := testwait.Receive(t, "the redelivery to be handled", delivered); second != 2 {
			t.Fatalf("the delivery handled after the first was delivery %d", second)
		}
		awaitDurableState(t, client, run.consumer, 0, run.seq)
	}

	t.Run("unplaceable_delivery.go reportNoRecordWake: the durable sends its message back until its project copy is stored", func(t *testing.T) {
		target := "ses_wake_row_refused_durable_" + id.New()
		rig.agentOf(t, target, wakeRowProject)
		item := listenerTestEnvelope(contracts.LegacyAgentSubject(target), "wake-row-refused-"+target)
		sentBackUntilStored(t, rig.cfg(), target, item, wakeKindAgent, target)
		requireOneWakeOnEachSubject(t, "the durable's agent wake sent back once", storedWakeCopies(t, client, wakeKindAgent, target),
			wakeRaised{kind: wakeKindAgent, name: target, key: agentWakeKeyOf(target, item.DedupeKey)}, wakeRowProjectSubject)
	})

	t.Run("followed_wake.go reportFollowedWakes: the durable sends its message back until its project copy is stored", func(t *testing.T) {
		follower := "ses_wake_row_refused_follower_" + id.New()
		topic := "notifications.team.wake-row-refused-" + strings.ToLower(id.New())
		rig.agentOf(t, follower, wakeRowProject)
		putWakeFollower(t, rig.harness, follower, topic, true)
		// Both deliveries fall in one interval of the followed-topic wake (followedWakeInterval),
		// so both name one report.
		cfg := rig.cfg()
		at := time.Now()
		cfg.now = func() time.Time { return at }
		item := listenerTestEnvelope(topic, "wake-row-refused-"+topic)
		sentBackUntilStored(t, cfg, follower, item, wakeKindFollowed, follower)
		requireOneWakeOnEachSubject(t, "the followed-topic wake sent back once", storedWakeCopies(t, client, wakeKindFollowed, follower),
			wakeRaised{kind: wakeKindFollowed, name: follower, key: followedWakeID(follower, topic, at)}, wakeRowProjectSubject)
	})

	t.Run("role_keep_sweep.go raiseKeptRoleWake: the sweep raises its report again at its next pass until its project copy is stored", func(t *testing.T) {
		role := rig.role(wakeRowProject)
		cfg := rig.cfg()
		// Both passes fall in one interval of the sweep (roleWakeInterval), so both name one
		// report.
		at := time.Now()
		cfg.now = func() time.Time { return at }
		logs := &lockedBuffer{}
		cfg.logger = logging.NewWithWriter("sweep", logs)
		keepWakingCopy(t, cfg, role)
		waiting := []keptLaneWait{{lane: keptLane{role: role}, from: 1}}
		held, withheld := rig.projectCopyHeld(t, role)
		attemptClock := clocktest.New(time.Unix(0, 0))
		first := cfg
		first.client, first.clock = held, attemptClock
		passed := make(chan struct{})
		go func() {
			defer close(passed)
			raiseKeptRoleWake(testwait.Context(t), first, role, waiting)
		}()
		endHeldAttempt(t, attemptClock, withheld, func() bool {
			select {
			case <-passed:
				return true
			default:
				return false
			}
		})
		testwait.Receive(t, "the first pass to end", passed)
		if copies := storedWakeCopies(t, client, wakeKindRole, role); len(copies[bus.LegionWakeTopic]) != 1 || len(copies[wakeRowProjectSubject]) != 0 {
			t.Fatalf("the first pass left %v of the wake, want its shared copy alone", copies)
		}
		if notStored := logs.Lines("legion wake report not published"); !strings.Contains(notStored, role) {
			t.Fatalf("the first pass did not log its report as not published; its log:\n%s", logs.String())
		}
		withheld.Release()
		raiseKeptRoleWake(testwait.Context(t), cfg, role, waiting)
		requireOneWakeOnEachSubject(t, "the sweep's wake raised again", storedWakeCopies(t, client, wakeKindRole, role),
			wakeRaised{kind: wakeKindRole, name: role, key: sweptRoleWakeID(role, at)}, wakeRowProjectSubject)
	})
}

// The stream the listener declares captures each project's wake subject beside the shared one,
// under notifications.legion.>, so a project copy is retained with no stream change, and none of
// them travels over core NATS.
func TestEveryProjectsWakeSubjectIsRetainedByTheStream(t *testing.T) {
	t.Parallel()
	for _, subject := range []string{bus.LegionWakeTopic, wakeRowProjectSubject, wakeRowOtherSubject} {
		if !slices.ContainsFunc(bus.StreamSubjects(), func(captured string) bool { return bus.SubjectContains(captured, subject) }) {
			t.Errorf("no subject of %v captures %s, so a daemon's durable would never read a wake there", bus.StreamSubjects(), subject)
		}
		if !bus.StreamCaptures(subject) {
			t.Errorf("the stream does not retain %s", subject)
		}
		if (&bus.Client{}).UsesCoreTransport(subject) {
			t.Errorf("%s travels over core NATS; a wake must be retained", subject)
		}
	}
}

// A known project's role, agent and followed-topic reports keep main's two public
// copies while public, and put both copies under the private prefix once private.
func TestKnownProjectWakesKeepBothCopiesInTheirProjectsForm(t *testing.T) {
	t.Parallel()
	for _, private := range []bool{false, true} {
		t.Run(fmt.Sprintf("private=%t", private), func(t *testing.T) {
			t.Parallel()
			rig := newUnsureRig(t, privateRigOptions{}, private)
			reportWakes(t, rig.deps)
			entry := legionagents.Entry{
				SessionID: "ses_wake_form_agent", LegionProject: "unsure", Issue: "UNSURE-91",
				Role: "tester", RoleToken: "legion-unsure-unsure-91-tester",
				Title: "A stopped tester", Harness: "omp", StartedAt: "2026-12-07T00:00:00Z",
			}
			rig.withLegionAgent(t, entry)
			before := rig.lastSeq(t)
			role := "legion-unsure-unsure-92-reviewer"
			reportRoleWake(rig.deps, rig.harness.config.logger, role)
			read := legionEntryRead{made: true, entry: &entry}
			reportAgentWake(rig.deps, rig.harness.config.logger, entry.SessionID, "wake-form-agent", read)
			awaitNoWakeInFlight(t, rig.deps.wakes)
			const topic = "notifications.team.wake-form"
			putWakeFollower(t, rig.harness, entry.SessionID, topic, true)
			item := listenerTestEnvelope(topic, "wake-form-followed")
			if reportFollowedWakes(rig.harness.config, deliveryMessage{}, item, nil) {
				t.Fatal("the followed-topic wake requested redelivery after a successful store")
			}
			shared, project := "notifications.legion.wake", "notifications.legion.unsure.wake"
			if private {
				shared, project = "private.UNSURE."+shared, "private.UNSURE."+project
			}
			for _, payload := range []string{
				`"kind":"role_message","role":"` + role + `"`,
				`"kind":"agent_message","session":"` + entry.SessionID + `"`,
				`"kind":"followed_topic","session":"` + entry.SessionID + `"`,
			} {
				requireWakeStoredOnce(t, rig, before, "the project's wake copies", payload, shared, project)
				var first *privateRigStored
				for _, message := range rig.storedSince(t, before) {
					if !strings.Contains(message.item.Payload, payload) {
						continue
					}
					if message.item.Topic != contracts.PublicForm(message.subject) {
						t.Errorf("wake on %s carries topic %s; want its public form", message.subject, message.item.Topic)
					}
					if first == nil {
						copy := message
						first = &copy
					} else if message.item.Payload != first.item.Payload || message.item.EventID != first.item.EventID ||
						message.msgID != bus.ForwardMsgID(first.msgID, project) {
						t.Errorf("the project copy does not preserve the shared envelope and keyed identity: %+v, %+v", *first, message)
					}
				}
			}
		})
	}
}
