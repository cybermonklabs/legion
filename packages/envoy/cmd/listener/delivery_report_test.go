package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

type seenReport struct {
	listenerwire.DeliveryReport
	unacked int
}

type reportStandIn struct {
	mu      sync.Mutex
	answers []error
	seen    []seenReport
	unacked func(sessionID string) int
}

func (s *reportStandIn) report(_ context.Context, report listenerwire.DeliveryReport) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	seen := seenReport{DeliveryReport: report}
	if s.unacked != nil {
		seen.unacked = s.unacked(report.SessionID)
	}
	s.seen = append(s.seen, seen)
	if len(s.answers) == 0 {
		return nil
	}
	answer := s.answers[0]
	s.answers = s.answers[1:]
	return answer
}

func (s *reportStandIn) reports() []seenReport {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]seenReport(nil), s.seen...)
}

func (s *reportStandIn) watch(t *testing.T, consumers *bus.SessionConsumers) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	s.unacked = func(sessionID string) int {
		info, err := consumers.Info(testwait.Context(t), sessionID)
		if err != nil {
			t.Errorf("read the consumer of %s at its report: %v", sessionID, err)
			return -1
		}
		return info.NumAckPending
	}
}

func requireReports(t *testing.T, standIn *reportStandIn, want ...listenerwire.DeliveryReport) {
	t.Helper()
	got := standIn.reports()
	if len(got) != len(want) {
		t.Fatalf("Dispatch was sent %d reports %+v, want %d", len(got), got, len(want))
	}
	for i := range want {
		if got[i].DeliveryReport != want[i] || got[i].unacked != 1 {
			t.Errorf("report %d is %+v with %d frames unacknowledged, want %+v while its frame is", i, got[i].DeliveryReport, got[i].unacked, want[i])
		}
	}
}

type unreadAccount struct{}

func (unreadAccount) Read() (string, error) { return "", errors.New("the token file is empty") }

func markedReport(t *testing.T, sessionID string, send markedSend, reason string) listenerwire.DeliveryReport {
	t.Helper()
	send.target = "session:" + sessionID
	delivery := send.delivery(t)
	return listenerwire.DeliveryReport{SessionID: sessionID, Post: listenerwire.DispatchPost{Kind: listenerwire.DispatchPostComment, ID: markedComment},
		Target: send.target, Attempt: delivery.Attempt, Mode: delivery.Mode, EventID: delivery.EventID, Reason: reason}
}

func TestAWithheldAttemptIsReportedBeforeItsFrameIsAcknowledged(t *testing.T) {
	t.Parallel()
	send := markedSend{mode: "steer"}
	for _, row := range []struct {
		name    string
		answers []error
		reports int
		logged  string
	}{
		{"taken", nil, 1, ""},
		{"unreached, then taken", []error{errors.New("503 from Dispatch"), errors.New("connection refused")}, 3, ""},
		{"refused", []error{deliveryReportRefused{status: http.StatusForbidden, answer: "ses_s is not registered here"}}, 1, "ses_s is not registered here"},
		{"no such route", []error{deliveryReportRefused{status: http.StatusNotFound, answer: "404 page not found"}}, 1, "404 page not found"},
	} {
		t.Run("at the edge, "+row.name, func(t *testing.T) {
			t.Parallel()
			const sessionID = "ses_edge_reported"
			dispatch := &reportStandIn{answers: row.answers}
			rig := newEdgeRigServing(t, []string{"PRIV"}, func(relays *sessionRelays) {
				relays.reports, relays.nakDelay = dispatch.report, time.Millisecond
			})
			dispatch.watch(t, rig.consumers)
			host := startSessionStandIn(t, rig.url, sessionID, answerDone)
			requireStatus(t, rig.subscribe(t, rig.personToken(sessionID, "PRIV"), sessionID), http.StatusOK, "the registration")
			item := markedFrameFor(t, sessionID, send)
			delivery := markedSend{target: "session:" + sessionID, mode: "steer"}.delivery(t)
			item.Payload = markedPayload(t, "PUB", delivery)
			seq := rig.storeMarked(t, item)
			awaitAcked(t, rig.consumers, sessionID, seq)
			rig.noneThroughMarker(t, host, sessionID)

			want := make([]listenerwire.DeliveryReport, row.reports)
			for i := range want {
				want[i] = markedReport(t, sessionID, send, listenerwire.ReportProjectNotHeld)
			}
			requireReports(t, dispatch, want...)
			if got := rig.withheld(t, withheldProjectNotHeld); got != 1 {
				t.Errorf("envoy_edge_github_withheld_total{reason=%q} = %d, want 1", withheldProjectNotHeld, got)
			}
			if row.logged != "" && !strings.Contains(rig.harness.logs.String(), row.logged) {
				t.Errorf("the log does not hold Dispatch's refusal %q", row.logged)
			}
		})
		t.Run("by the private rule, "+row.name, func(t *testing.T) {
			t.Parallel()
			dispatch := &reportStandIn{answers: row.answers}
			rig := newPrivateRigWith(t, privateRigOptions{nakDelay: time.Millisecond})
			rig.relays.reports = dispatch.report
			dispatch.watch(t, rig.consumers)
			host := startSessionStandIn(t, rig.url, privIntruder, answerDone)
			requireStatus(t, rig.subscribe(t, rig.namedToken(privIntruder, "INFRA"), privIntruder), http.StatusOK, "the registration")
			rig.makePrivate(t, "PRIV")
			seq := rig.storeMarked(t, markedFrameFor(t, privIntruder, send))
			awaitAcked(t, rig.consumers, privIntruder, seq)
			rig.noneThroughMarker(t, host, privIntruder)

			want := make([]listenerwire.DeliveryReport, row.reports)
			for i := range want {
				want[i] = markedReport(t, privIntruder, send, listenerwire.ReportPrivateProjectNotNamed)
			}
			requireReports(t, dispatch, want...)
			if got := rig.withheld(t, withheldPrivateProject); got != 1 {
				t.Errorf("envoy_private_frames_withheld_total{reason=%q} = %d, want 1", withheldPrivateProject, got)
			}
		})
	}
}

func TestAWithheldFrameThatNamesNoAttemptIsNotReported(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_edge_unreported"
	dispatch := &reportStandIn{}
	rig := newEdgeRigServing(t, []string{"PRIV"}, func(relays *sessionRelays) { relays.reports = dispatch.report })
	host := startSessionStandIn(t, rig.url, sessionID, answerDone)
	requireStatus(t, rig.subscribe(t, rig.personToken(sessionID, "PRIV"), sessionID), http.StatusOK, "the registration")
	subject := contracts.LegacyAgentSubject(sessionID)
	ack, err := rig.harness.client.JS().Publish(subject, routed(t, issueEvent("PUB", "comment.created", comment("PUB-1", "PUB's comment")), subject, ""))
	if err != nil {
		t.Fatalf("store a copy of PUB's comment: %v", err)
	}
	awaitAcked(t, rig.consumers, sessionID, ack.Sequence)
	rig.noneThroughMarker(t, host, sessionID)
	requireReports(t, dispatch)
	if got := rig.withheld(t, withheldProjectNotHeld); got != 1 {
		t.Errorf("envoy_edge_github_withheld_total{reason=%q} = %d, want 1", withheldProjectNotHeld, got)
	}
}

const unreportedAttemptLine = "listener could not report a delivery attempt to Dispatch: ENVOY_DISPATCH_URL is not set, so the attempt keeps the state it has there"

func TestAListenerWithNoReportSettingsLogsAndCountsTheWithholdsOwnReason(t *testing.T) {
	t.Parallel()
	rig := newPrivateRig(t)
	host := startSessionStandIn(t, rig.url, privIntruder, answerDone)
	requireStatus(t, rig.subscribe(t, rig.namedToken(privIntruder, "INFRA"), privIntruder), http.StatusOK, "the registration")
	rig.makePrivate(t, "PRIV")
	attempt := markedFrameFor(t, privIntruder, markedSend{mode: "steer"})
	aside := markedSend{target: "session:" + privIntruder, mode: "aside"}
	unplaced, disagreeing := markedFrameFor(t, privIntruder, aside), markedCommentEvent("PRIV")
	disagreeing.IssueKey = new("INFRA-1")
	unplaced.Payload = payloadJSON(t, map[string]any{"event": disagreeing, "delivery": aside.delivery(t)})
	for _, item := range []contracts.Envelope{attempt, unplaced} {
		awaitAcked(t, rig.consumers, privIntruder, rig.storeMarked(t, item))
	}
	subject := contracts.LegacyAgentSubject(privIntruder)
	ack, err := rig.harness.client.JS().Publish(subject, routed(t, issueEvent("PRIV", "comment.created", comment("PRIV-1", "PRIV's comment")), subject, ""))
	if err != nil {
		t.Fatalf("store a copy of PRIV's comment: %v", err)
	}
	awaitAcked(t, rig.consumers, privIntruder, ack.Sequence)
	rig.noneThroughMarker(t, host, privIntruder)
	if got := rig.withheld(t, withheldPrivateProject); got != 2 {
		t.Errorf("envoy_private_frames_withheld_total{reason=%q} = %d, want 2: the attempt and the copy both count under the withhold's own reason", withheldPrivateProject, got)
	}
	if got := rig.withheld(t, withheldDispatchProjectUnread); got != 1 {
		t.Errorf("envoy_private_frames_withheld_total{reason=%q} = %d, want 1: the attempt whose project and issue disagree", withheldDispatchProjectUnread, got)
	}
	if got := max(rig.withheld(t, "report_not_configured"), 0); got != 0 {
		t.Errorf("envoy_private_frames_withheld_total{reason=\"report_not_configured\"} = %d, want 0: report_not_configured is logged alone", got)
	}
	want := []struct{ reason, event string }{{withheldPrivateProject, attempt.EventID}, {withheldDispatchProjectUnread, unplaced.EventID}}
	lines := edgeLogLines(rig.harness.logs.String(), "WARN", unreportedAttemptLine)
	if len(lines) != len(want) {
		t.Fatalf("the listener logged %d lines %q, want %d: the copy names no attempt", len(lines), unreportedAttemptLine, len(want))
	}
	for i, line := range lines {
		if line["report"] != "report_not_configured" || line["reason"] != want[i].reason || line["event_id"] != want[i].event {
			t.Errorf("line %d names report %v, reason %v, event %v; want report_not_configured, %s, %s",
				i, line["report"], line["reason"], line["event_id"], want[i].reason, want[i].event)
		}
	}
}

func TestAListenerWithNoReportSettingsCountsNoCard(t *testing.T) {
	t.Parallel()
	const reader = "ses_card_unreported"
	rig := newPrivateRig(t)
	host := startSessionStandIn(t, rig.url, reader, answerDone)
	requireStatus(t, rig.subscribe(t, rig.namedToken(reader, "PRIV"), reader), http.StatusOK, "the registration")
	seq := rig.storeMarked(t, markedFrameFor(t, reader, markedSend{mode: "btw"}))
	host.receive(t, 1)
	awaitAcked(t, rig.consumers, reader, seq)
	rig.noneThroughMarker(t, host, reader)
	for _, reason := range []string{"report_not_configured", listenerwire.ReportBtwShownAsComment} {
		if got := max(rig.withheld(t, reason), 0); got != 0 {
			t.Errorf("envoy_private_frames_withheld_total{reason=%q} = %d, want 0: no frame was withheld", reason, got)
		}
	}
	if lines := edgeLogLines(rig.harness.logs.String(), "WARN", unreportedAttemptLine); len(lines) != 1 || lines[0]["report"] != "report_not_configured" {
		t.Errorf("the listener logged %v for the card, want one line %q with report_not_configured", lines, unreportedAttemptLine)
	}
}

func newCardRig(t *testing.T, dispatch *reportStandIn) *relayRig {
	t.Helper()
	rig := newRelayRigUnowned(t, relayPauseFirst, relayPauseMax)
	rig.relays.reports, rig.relays.nakDelay = dispatch.report, time.Millisecond
	rig.relays.setOwned(true)
	dispatch.watch(t, rig.consumers)
	return rig
}

func TestACardIsReportedAfterItsHostTookItAndBeforeItIsAcknowledged(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_card"
	dispatch := &reportStandIn{answers: []error{errors.New("503 from Dispatch")}}
	rig := newCardRig(t, dispatch)
	host := startSessionStandIn(t, rig.url, sessionID, nil)
	rig.subscribe(t, registrationWithRules(t, sessionID, "epoch-1", nil))
	send := markedSend{mode: "btw"}
	seq := rig.storeMarked(t, markedFrameFor(t, sessionID, send))

	card := host.receive(t, 1)[0]
	host.reply(card, bus.RelayReplyReceived)
	host.reply(card, bus.RelayReplyNak)
	card = host.receive(t, 1)[0]
	requireReports(t, dispatch)
	host.reply(card, bus.RelayReplyDone)
	card = host.receive(t, 1)[0]
	if card.seq != seq || card.item.EventID != "dispatch-41" {
		t.Fatalf("after a report that did not land the host is handed event %q at %d, want the same card at %d", card.item.EventID, card.seq, seq)
	}
	host.reply(card, bus.RelayReplyDone)
	awaitAcked(t, rig.consumers, sessionID, seq)
	want := markedReport(t, sessionID, send, listenerwire.ReportBtwShownAsComment)
	requireReports(t, dispatch, want, want)
}

func TestACardWhoseReportIsRefusedIsAcknowledgedOnce(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_card_refused"
	dispatch := &reportStandIn{answers: []error{deliveryReportRefused{status: http.StatusNotFound, answer: "404 page not found"}}}
	rig := newCardRig(t, dispatch)
	host := startSessionStandIn(t, rig.url, sessionID, answerDone)
	rig.subscribe(t, registrationWithRules(t, sessionID, "epoch-1", nil))
	send := markedSend{mode: "btw"}
	seq := rig.storeMarked(t, markedFrameFor(t, sessionID, send))
	host.receive(t, 1)
	awaitAcked(t, rig.consumers, sessionID, seq)
	rig.noneThroughMarker(t, host, sessionID)
	requireReports(t, dispatch, markedReport(t, sessionID, send, listenerwire.ReportBtwShownAsComment))
	if !strings.Contains(rig.harness.logs.String(), "404 page not found") {
		t.Error("the log does not hold Dispatch's refusal")
	}
}

func TestOnlyAFirstBtwOnAnOlderHostIsReportedAsACard(t *testing.T) {
	t.Parallel()
	dispatch := &reportStandIn{}
	rig := newCardRig(t, dispatch)
	number := 2
	for _, row := range []struct {
		name, sessionID string
		rules           []string
		send            markedSend
	}{
		{"a first btw on a host with comment-once", "ses_card_current", []string{"comment-once"}, markedSend{mode: "btw"}},
		{"a first steer", "ses_card_steer", nil, markedSend{mode: "steer"}},
		{"a Retry in btw", "ses_card_retry", nil, markedSend{mode: "btw", attempt: 2, retry: true, number: &number}},
	} {
		host := startSessionStandIn(t, rig.url, row.sessionID, answerDone)
		rig.subscribe(t, registrationWithRules(t, row.sessionID, "epoch-1", row.rules))
		seq := rig.storeMarked(t, markedFrameFor(t, row.sessionID, row.send))
		host.receive(t, 1)
		awaitAcked(t, rig.consumers, row.sessionID, seq)
		if got := dispatch.reports(); len(got) != 0 {
			t.Errorf("%s: Dispatch was sent %+v, want no report", row.name, got)
		}
	}
}

func TestACardThatComesAgainToAHostWithTheRulesIsNotReported(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_card_updated"
	dispatch := &reportStandIn{}
	rig := newCardRig(t, dispatch)
	host := startSessionStandIn(t, rig.url, sessionID, nil)
	rig.subscribe(t, registrationWithRules(t, sessionID, "epoch-1", nil))
	item := markedFrameFor(t, sessionID, markedSend{mode: "btw"})
	seq := rig.storeMarked(t, item)
	card := host.receive(t, 1)[0]
	rig.subscribe(t, registrationWithRules(t, sessionID, "epoch-1", []string{"comment-once"}))
	host.reply(card, bus.RelayReplyNak)
	question := host.receive(t, 1)[0]
	if question.item.EventID != item.EventID || question.item.Payload != item.Payload {
		t.Fatalf("the updated host is handed event %q, want the stored btw %q", question.item.EventID, item.EventID)
	}
	host.reply(question, bus.RelayReplyDone)
	awaitAcked(t, rig.consumers, sessionID, seq)
	requireReports(t, dispatch)
}

func TestADoneForAPausedCardIsReportedBeforeItIsAcknowledged(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_card_paused"
	dispatch := &reportStandIn{answers: []error{errors.New("503 from Dispatch")}}
	rig, fake := newRelayRigUnownedOnFakeClock(t)
	rig.relays.reports = dispatch.report
	rig.relays.setOwned(true)
	dispatch.watch(t, rig.consumers)
	host := startSessionStandIn(t, rig.url, sessionID, nil)
	rig.subscribe(t, registrationWithRules(t, sessionID, "epoch-1", nil))
	send := markedSend{mode: "btw"}
	seq := rig.storeMarked(t, markedFrameFor(t, sessionID, send))
	host.receive(t, 1)
	awaitSessionConsumerStored(t, rig.harness.client.Conn, sessionID)
	expireReceiptWait(t, fake)
	backoff := fake.Now().Add(relayPauseFirst)
	fake.AwaitArmedAt(t, "the paused relay's first probe", backoff)
	fake.Set(backoff)
	probe := host.receive(t, 1)[0]
	if probe.item.EventID != "dispatch-41" {
		t.Fatalf("the paused relay sends event %q again, want the card dispatch-41", probe.item.EventID)
	}
	requireReports(t, dispatch)
	host.reply(probe, bus.RelayReplyDone)
	retry := fake.Now().Add(relayNakDelayFor(relayNakDelay, 1))
	fake.AwaitArmedAt(t, "the wait before the card comes again", retry)
	fake.Set(retry)
	again := host.receive(t, 1)[0]
	if again.seq != seq || again.item.EventID != "dispatch-41" {
		t.Fatalf("after a report that did not land the host is handed event %q at %d, want the card at %d", again.item.EventID, again.seq, seq)
	}
	host.reply(again, bus.RelayReplyDone)
	awaitAcked(t, rig.consumers, sessionID, seq)
	want := markedReport(t, sessionID, send, listenerwire.ReportBtwShownAsComment)
	requireReports(t, dispatch, want, want)
}

func TestAFrameThatTheSocketWithheldIsReportedUnderItsReason(t *testing.T) {
	t.Parallel()
	const sessionID = "ses_socket_withheld"
	dispatch := &reportStandIn{}
	rig := newCardRig(t, dispatch)
	host := startSessionStandIn(t, rig.url, sessionID, nil)
	rig.subscribe(t, registrationWithRules(t, sessionID, "epoch-1", nil))
	send := markedSend{mode: "btw"}
	seq := rig.storeMarked(t, markedFrameFor(t, sessionID, send))
	done := natsgo.NewMsg(host.receive(t, 1)[0].msg.Reply)
	done.Data = []byte(bus.RelayReplyDone)
	done.Header.Set(relayHeaderAnswer, relayAnswerWithheld)
	done.Header.Set(relayHeaderAnswerReason, withheldProjectNotHeld)
	done.Header.Set(relayHeaderWithheld, "true")
	if err := host.conn.PublishMsg(done); err != nil {
		t.Fatalf("answer as the relay socket does: %v", err)
	}
	awaitAcked(t, rig.consumers, sessionID, seq)
	requireReports(t, dispatch, markedReport(t, sessionID, send, listenerwire.ReportProjectNotHeld))
}

func TestTheReportClientTellsARefusalFromAReportThatDidNotLand(t *testing.T) {
	t.Parallel()
	report := markedReport(t, "ses_client", markedSend{mode: "btw"}, listenerwire.ReportBtwShownAsComment)
	for _, row := range []struct {
		name    string
		status  int
		body    string
		landed  bool
		refused bool
	}{
		{"recorded", http.StatusOK, `{"recorded":1}`, true, false},
		{"a repeat", http.StatusOK, `{"recorded":0}`, true, false},
		{"a page that is no answer", http.StatusOK, `<html>sign in</html>`, false, false},
		{"a redirect to a sign-in", http.StatusFound, ``, false, false},
		{"an unknown reason", http.StatusBadRequest, `{"error":"unknown reason"}`, false, true},
		{"no listener's credential", http.StatusUnauthorized, `{"error":"no credential"}`, false, true},
		{"another listener's session", http.StatusForbidden, `{"error":"not registered here"}`, false, true},
		{"no route or no attempt", http.StatusNotFound, `404 page not found`, false, true},
		{"a timeout", http.StatusRequestTimeout, `{"error":"slow"}`, false, false},
		{"too early", http.StatusTooEarly, ``, false, false},
		{"too many", http.StatusTooManyRequests, `{"error":"slow down"}`, false, false},
		{"a fault", http.StatusInternalServerError, `{"error":"fault"}`, false, false},
		{"unavailable", http.StatusServiceUnavailable, `{"error":"starting"}`, false, false},
	} {
		var got listenerwire.DeliveryReport
		var method, path, bearer string
		dispatch := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			method, path, bearer = r.Method, r.URL.Path, r.Header.Get("Authorization")
			if err := json.NewDecoder(r.Body).Decode(&got); err != nil {
				t.Errorf("%s: decode the report: %v", row.name, err)
			}
			if row.status == http.StatusFound {
				w.Header().Set("Location", "/sign-in")
			}
			w.WriteHeader(row.status)
			_, _ = w.Write([]byte(row.body))
		}))
		client := newDeliveryReportClient(dispatch.URL+"/", listenerBrokerAccount("listener-token"))
		err := client.report(testwait.Context(t), report)
		dispatch.Close()
		var refusal deliveryReportRefused
		if (err == nil) != row.landed || errors.As(err, &refusal) != row.refused {
			t.Errorf("%s: report = %v, want landed %t, refused %t", row.name, err, row.landed, row.refused)
		}
		if row.refused && (refusal.status != row.status || !strings.Contains(err.Error(), strings.TrimSpace(row.body))) {
			t.Errorf("%s: the refusal reads %q, want Dispatch's status and words", row.name, err)
		}
		if method != http.MethodPost || path != "/api/v2/delivery-reports" || bearer != "Bearer listener-token" || got != report {
			t.Errorf("%s: Dispatch was sent %s %s as %q with %+v, want the report by POST", row.name, method, path, bearer, got)
		}
	}

	reached := false
	unread := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true }))
	defer unread.Close()
	var refusal deliveryReportRefused
	if err := newDeliveryReportClient(unread.URL, unreadAccount{}).report(testwait.Context(t), report); err == nil || errors.As(err, &refusal) || reached {
		t.Errorf("a report whose identity cannot be read = %v (Dispatch reached %t), want an error that is no refusal and no request", err, reached)
	}
	closed := httptest.NewServer(http.NotFoundHandler())
	closed.Close()
	if err := newDeliveryReportClient(closed.URL, listenerBrokerAccount("listener-token")).report(testwait.Context(t), report); err == nil || errors.As(err, &refusal) {
		t.Errorf("a report to a Dispatch that is down = %v, want an error that is no refusal", err)
	}
}
