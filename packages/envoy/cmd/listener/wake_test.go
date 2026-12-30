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

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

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

func TestEveryWakeReportCrossesTheBusAsAValidEnvelope(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	client, err := bus.ConnectOwningStream([]string{url}, bus.WithReplicas(1), answeredRequests(t), startGuardAtGiveUp(t),
		bus.WithClock(heldToTheGiveUp(t)), bus.WithPublishAcknowledgementClock(heldToTheGiveUp(t)))
	if err != nil {
		t.Fatalf("connect the bus: %v", err)
	}
	t.Cleanup(client.Close)
	conn := testnats.Connect(t, url)
	t.Cleanup(conn.Close)
	subscription, err := conn.SubscribeSync(bus.LegionWakeTopic)
	if err != nil {
		t.Fatalf("subscribe to %s: %v", bus.LegionWakeTopic, err)
	}
	t.Cleanup(func() { _ = subscription.Unsubscribe() })
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the subscription: %v", err)
	}

	for _, report := range []wakeReport{
		{Kind: wakeKindRole, Role: "legion-legion-legion-208-implementer"},
		{Kind: wakeKindAgent, Session: "session-1"},
		{Kind: wakeKindFollowed, Session: "session-1", Topic: "notifications.team.example"},
		{Kind: wakeKindReady},
	} {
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
			switch report.Kind {
			case wakeKindFollowed:
				now := time.Now()
				report.At = now.UnixMilli()
				key = followedWakeID(report.Session, report.Topic, now)
				stored = wakeStore{}.storeKeyedWake(context.Background(), reportClock, client, logger, report, key, project)
				return
			case wakeKindAgent:
				key = agentWakeID(report.Session, bus.MsgIDKey(contracts.Envelope{DedupeKey: id.New()}))
			default:
				key = freshWakeID()
			}
			publishWakeReport(newTestReportKeeper(t, reportClock), client, logger, report, key, project)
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
		if item.EventID != id.Keyed(key) || item.DedupeKey != key || message.Header.Get(nats.MsgIdHdr) != key {
			t.Errorf("the %s report's event ID %q, dedupe key %q and message ID %q, want IDs derived from %q",
				report.Kind, item.EventID, item.DedupeKey, message.Header.Get(nats.MsgIdHdr), key)
		}
		if report.Kind == wakeKindFollowed && (payload["topic"] != report.Topic || payload["session"] != report.Session) {
			t.Errorf("followed-topic payload = %v, want topic %s and session %s", payload, report.Topic, report.Session)
		}
	}
}

func TestAWakeReportIsRetriedUntilTheBusTakesIt(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	client, err := bus.Connect([]string{url}, answeredRequests(t), bus.WithClock(heldToTheGiveUp(t)), bus.WithPublishAcknowledgementClock(heldToTheGiveUp(t)))
	if err != nil {
		t.Fatalf("connect the bus: %v", err)
	}
	t.Cleanup(client.Close)
	start := time.Unix(0, 0)
	reportClock := clocktest.New(start)
	logs := &lockedBuffer{}
	testwait.Returns(t, "the report's first try to end", func() {
		publishWakeReport(newTestReportKeeper(t, reportClock), client, logging.NewWithWriter("test", logs),
			wakeReport{Kind: wakeKindAgent, Session: "session-released"},
			agentWakeID("session-released", bus.MsgIDKey(contracts.Envelope{DedupeKey: id.New()})), wakeProject{})
	})
	if kept := wakeLogged(t, logs, reportKeptLine); kept["session"] != "session-released" {
		t.Fatalf("the line of the kept report names %v, want session-released: %v", kept["session"], kept)
	}
	reportClock.AwaitArmedAt(t, "the report's wait before its second attempt", start.Add(reportRetry))

	owner, err := bus.ConnectOwningStream([]string{url}, bus.WithReplicas(1), answeredRequests(t), startGuardAtGiveUp(t), bus.WithClock(heldToTheGiveUp(t)))
	if err != nil {
		t.Fatalf("create the stream: %v", err)
	}
	t.Cleanup(owner.Close)
	reportClock.Advance(reportRetry)
	if retried := testwait.Next(t, "the retried attempt's outcome in the report's log", logs.Stream(), func(line string) bool {
		return strings.Contains(line, "legion wake report") && strings.Contains(line, `"attempts":2`)
	}); !strings.Contains(retried, "legion wake report published") {
		t.Fatalf("the retried attempt was not published: %s", retried)
	}
	if published := wakeLogged(t, logs, "legion wake report published"); published["attempts"] != float64(2) {
		t.Fatalf("the report was published at attempt %v, want its second, the retry: %v", published["attempts"], published)
	}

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

// If this test fails because it is brittle, delete it.
func TestAWakeReportTheGrantRefusesIsGivenUpAtOnce(t *testing.T) {
	t.Parallel()
	client := deniedGrantClientOwnedWith(t, []bus.ConnectOption{startGuardAtGiveUp(t), bus.WithClock(heldToTheGiveUp(t))},
		[]bus.ConnectOption{bus.WithClock(heldToTheGiveUp(t)), bus.WithPublishAcknowledgementClock(heldToTheGiveUp(t))}, bus.LegionWakeTopic)
	logs := &lockedBuffer{}
	keeper := newTestReportKeeper(t, clocktest.New(time.Unix(0, 0)))
	started := time.Now()
	testwait.Returns(t, "the refused report to be given up", func() {
		publishWakeReport(keeper, client, logging.NewWithWriter("test", logs),
			wakeReport{Kind: wakeKindAgent, Session: "session-denied"},
			agentWakeID("session-denied", bus.MsgIDKey(contracts.Envelope{DedupeKey: id.New()})), wakeProject{})
	})
	elapsed := time.Since(started)
	output := logs.String()
	if strings.Contains(output, reportKeptLine) || elapsed > wakeReportAttempt+3*time.Second {
		t.Fatalf("the refused report was retried, or ended after %s, want one attempt within %s:\n%s",
			elapsed.Round(time.Millisecond), wakeReportAttempt+3*time.Second, output)
	}
	refused := wakeLogged(t, logs, wakeReportLostLine)
	if errText, _ := refused["error"].(string); !strings.Contains(errText, `bus: NATS denied the publish to "`+bus.LegionWakeTopic) {
		t.Fatalf("the refused report's log names no refusal:\n%s", output)
	}
	if refused["level"] != "ERROR" || refused["attempts"] != float64(1) || refused["cause"] != reportDroppedRefused || refused["session"] != "session-denied" {
		t.Fatalf("the refused report's line is %v, want an ERROR that names it, refused after 1 attempt:\n%s", refused, output)
	}
}

func TestWakeReportsEndWithTheListenerAndAreCappedInFlight(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	client, err := bus.ConnectOwningStream([]string{url}, bus.WithReplicas(1), answeredRequests(t), startGuardAtGiveUp(t), bus.WithClock(heldToTheGiveUp(t)))
	if err != nil {
		t.Fatalf("connect the bus: %v", err)
	}
	client.Close()
	keeper := newTestReportKeeper(t, clocktest.New(time.Unix(0, 0)))
	reporter := newWakeReporter(keeper, client)
	logs := &lockedBuffer{}
	logger := logging.NewWithWriter("test", logs)
	decide := make(chan struct{})
	raise := func(session string) {
		reporter.report(logger, wakeReport{Kind: wakeKindAgent, Session: session}, agentWakeID(session, bus.MsgIDKey(contracts.Envelope{DedupeKey: id.New()})),
			func(context.Context, clock.Clock) wakeProject {
				<-decide
				return wakeProject{}
			}, nil)
	}

	for i := range wakeReportsInFlight {
		raise(fmt.Sprintf("session-%d", i))
	}
	if got := len(reporter.slots); got != wakeReportsInFlight {
		t.Fatalf("%d first tries run after %d reports were raised, want every slot taken", got, wakeReportsInFlight)
	}
	keeper.mu.Lock()
	most := keeper.most
	keeper.most = 1
	keeper.mu.Unlock()
	raise("past-the-cap")
	if kept := keptReports(keeper); len(kept) != 1 || kept[0].tries != 0 {
		t.Fatalf("%d reports are kept once one more was raised than first tries may run, want that one, untried:\n%s", len(kept), logs.String())
	}
	raise("past-the-room")
	if dropped := linesIn(logs.String(), wakeReportLostLine, map[string]any{"session": "past-the-room", "cause": reportDroppedFull}); len(dropped) != 1 {
		t.Fatalf("the report that found no first try and no room has %d lines that name it as dropped, want one:\n%s", len(dropped), logs.String())
	}
	keeper.mu.Lock()
	keeper.most = most
	keeper.mu.Unlock()
	close(decide)
	awaitKept := func(want int) {
		t.Helper()
		testwait.Until(t, fmt.Sprintf("%d reports to be kept with every slot free", want), func() (string, bool) {
			kept, slots := len(keptReports(keeper)), len(reporter.slots)
			return fmt.Sprintf("%d kept, %d slots taken", kept, slots), kept == want && slots == 0
		})
	}
	awaitKept(wakeReportsInFlight + 1)
	raise("after-the-kept-ones")
	awaitKept(wakeReportsInFlight + 2)

	keeper.stop(endedContext())
	if left := linesIn(logs.String(), wakeReportLostLine, map[string]any{"cause": reportDroppedStopped}); len(left) != wakeReportsInFlight+2 {
		t.Fatalf("the listener's end named %d of the %d reports left:\n%s", len(left), wakeReportsInFlight+2, logs.String())
	}
	requireDropped(t, keeper, map[string]int64{wakeKindAgent + "/" + reportDroppedFull: 1, wakeKindAgent + "/" + reportDroppedStopped: wakeReportsInFlight + 2})
}

var (
	listedWakeSubjects = []string{
		"notifications.legion.wake",
		"notifications.legion.acme.wake",
		"notifications.legion.other.wake",
		"notifications.legion.INFRA.wake",
		"notifications.legion.*.wake",
		"notifications.legion.>.wake",
	}
	listedPrivateWakeSubjects = []string{
		"private.ACME.notifications.legion.wake",
	}
	listedOtherSubjects = []string{
		"notifications.legion.acme.state",
		"notifications.legion.acme.controller",
		"notifications.legion.acme.wake.more",
		"notifications.legion.wake.more",
		"notifications.team.acme.wake",
		"private.ACME.notifications.legion.acme.state",
		"private.ACME.notifications.legion.acme.wake",
		"private.acme.notifications.legion.wake",
	}
)

func TestIsLegionWakeSubjectNamesEveryWakeSubjectAndNoOther(t *testing.T) {
	t.Parallel()
	for _, subject := range slices.Concat(listedWakeSubjects, listedPrivateWakeSubjects) {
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

func TestThePublishRouteRefusesEveryWakeSubject(t *testing.T) {
	t.Parallel()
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
					awaitNoWakeInFlight(t, d.wakes)
					if held := heldUnderLegion(t, client); len(held) != 0 {
						t.Fatalf("after %s the stream holds messages on %v, want nothing stored and no wake", what, held)
					}
				}
			}
		}
		for _, subject := range listedPrivateWakeSubjects {
			for _, source := range []string{"envoy", ""} {
				what := fmt.Sprintf("a publish to %q under source %q", subject, source)
				refused := publish(subject, source)
				requireRefusalNaming(t, what, refused.Code, refused.Body.String(), http.StatusBadRequest, "topic")
				if held, err := readStored(testwait.Context(t), client, contracts.PrivatePrefix+">"); err != nil || len(held) != 0 {
					t.Fatalf("after %s the stream holds %d private messages (%v), want none", what, len(held), err)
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

func TestEachWakeIsStoredOnItsProjectsSubjectAndTheSharedOne(t *testing.T) {
	t.Parallel()
	rig := newWakeCopiesRig(t)
	client := rig.harness.client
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
				reportRoleWake(rig.deps, rig.deps.delivery.logger, role, false)
				awaitNoWakeInFlight(t, rig.deps.wakes)
				requireOneWakeOnEachSubject(t, role, storedWakeCopies(t, client, wakeKindRole, role),
					wakeRaised{kind: wakeKindRole, name: role, key: "legion.wake.", keyPrefix: true}, wakeRowProjectSubject)
			})
		}
	})

	t.Run("wake.go startListenerReadyReports: the report at the start and each at its interval on the shared subject alone", func(t *testing.T) {
		ctx, stop := context.WithCancel(t.Context())
		defer stop()
		startListenerReadyReports(ctx, newWakeReporter(newTestReportKeeper(t, clock.Real()), client), logging.New("test"), 10*time.Millisecond)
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
		held, withheld := rig.projectCopyHeld(t, role)
		reportClock := clocktest.New(time.Unix(0, 0))
		reporter := newWakeReporter(newTestReportKeeper(t, reportClock), held)
		routeWakes := rig.deps.wakes
		rig.deps.wakes = reporter
		t.Cleanup(func() { rig.deps.wakes = routeWakes })
		if status, body := rig.publishToRole(t, role); status != http.StatusNotFound {
			t.Fatalf("the publish to %s, which no session holds: status %d, body %s; want 404", role, status, body)
		}
		endHeldAttempt(t, reportClock, withheld, func() bool { return len(reporter.slots) == 0 })
		retry := reportClock.Now().Add(reportRetry)
		reportClock.AwaitArmedAt(t, "the report's wait before its second attempt", retry)
		if copies := storedWakeCopies(t, client, wakeKindRole, role); len(keptReports(reporter.keeper)) != 1 ||
			len(copies[bus.LegionWakeTopic]) != 1 || len(copies[wakeRowProjectSubject]) != 0 {
			t.Fatalf("with its project copy unanswered, %d reports are kept and the stream holds %v; want the report waiting for its second attempt with its shared copy alone stored",
				len(keptReports(reporter.keeper)), copies)
		}
		withheld.Release()
		reportClock.Set(retry)
		awaitNoWakeInFlight(t, reporter)
		requireOneWakeOnEachSubject(t, "the retried route report", storedWakeCopies(t, client, wakeKindRole, role),
			wakeRaised{kind: wakeKindRole, name: role, key: "legion.wake.", keyPrefix: true}, wakeRowProjectSubject)
	})

	sentBackUntilStored := func(t *testing.T, cfg listenerDeliveryHandlerConfig, consumerOf string, item contracts.Envelope, kind, name string) {
		t.Helper()
		acks := watchAcks(t, rig.url)
		held, withheld := rig.projectCopyHeld(t, name)
		attemptClock := clocktest.New(time.Unix(0, 0))
		cfg.client, cfg.clock = held, attemptClock
		handler := jetStreamDeliveryHandler(cfg)
		released := make(chan struct{})
		delivered := make(chan uint64, consumerMaxDeliver)
		run := startEnvelopeDeliveryThrough(t, rig.harness, func(ctx context.Context, msg *nats.Msg) {
			meta, err := msg.Metadata()
			if err != nil {
				t.Errorf("read the delivery's metadata: %v", err)
				return
			}
			if meta.NumDelivered > 1 {
				select {
				case <-released:
				case <-ctx.Done():
					return
				}
			}
			handler(ctx, msg)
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
			wakeRaised{kind: wakeKindAgent, name: target, key: agentWakeKeyOf(target, bus.MsgIDKey(item))}, wakeRowProjectSubject)
	})

	t.Run("followed_wake.go reportFollowedWakes: the durable sends its message back until its project copy is stored", func(t *testing.T) {
		follower := "ses_wake_row_refused_follower_" + id.New()
		topic := "notifications.team.wake-row-refused-" + strings.ToLower(id.New())
		rig.agentOf(t, follower, wakeRowProject)
		putWakeFollower(t, rig.harness, follower, topic, true)
		item := listenerTestEnvelope(topic, "wake-row-refused-"+topic)
		sentBackUntilStored(t, rig.cfg(), follower, item, wakeKindFollowed, follower)
		stored, err := client.JS().GetLastMsg(bus.Stream, topic)
		if err != nil {
			t.Fatalf("read the followed message: %v", err)
		}
		requireOneWakeOnEachSubject(t, "the followed-topic wake sent back once", storedWakeCopies(t, client, wakeKindFollowed, follower),
			wakeRaised{kind: wakeKindFollowed, name: follower, key: followedWakeID(follower, topic, stored.Time)}, wakeRowProjectSubject)
	})

	t.Run("role_keep_sweep.go raiseKeptRoleWake: the sweep raises its report again at its next pass until its project copy is stored", func(t *testing.T) {
		role := rig.role(wakeRowProject)
		cfg := rig.cfg()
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

// If this test fails because it is brittle, delete it.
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
