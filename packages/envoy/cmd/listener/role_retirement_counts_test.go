package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// retirementCountsMessage is the message of the line a listener logs its role retirement counts
// on, the text the readers of a listener's pod log find it by.
const retirementCountsMessage = "listener role retirement counts"

// roleRetirementZeroSeries is every series of the role retirement counts as /metrics writes its
// sample, each of which a lifetime starts at 0.
var roleRetirementZeroSeries = []string{
	`envoy_role_lane_arrivals{family="other"}`,
	`envoy_role_lane_arrivals{family="role"}`,
	"envoy_role_takeover_reads",
	`envoy_role_publish_attempts{family="role"}`,
	`envoy_role_publish_attempts{family="takeover"}`,
	"envoy_role_exception_publish_attempts",
}

// publishAttemptSeries are the series of the role retirement counts that count publish attempts:
// the role family's, the takeover family's and the role exception lane's.
var publishAttemptSeries = []string{
	`envoy_role_publish_attempts{family="role"}`,
	`envoy_role_publish_attempts{family="takeover"}`,
	"envoy_role_exception_publish_attempts",
}

// A listener's role retirement counts are covered from its start: the first "listener role
// retirement counts" line comes before the listener serves /metrics ("envoy-listener listening")
// and before its role lane subscribes ("role lane subscribed"), and holds every series of the
// counts at 0, each a gauge, with the process's start, the start-time sample /metrics serves under
// the listener's machine. /metrics holds every series at 0 from its first answer as well. A reader
// takes a lifetime with no start line as uncovered, never as unused, so a listener that wrote no
// start line, or wrote it once its role lane could take a message, gives that reader nothing to
// hold the lifetime's first messages to.
func TestTheRoleRetirementCountsStartAtZeroBeforeTheRoleLaneSubscribes(t *testing.T) {
	t.Parallel()
	const machine = "retirement-counts-start"
	before := time.Now().Unix()
	listener := startListenerProcess(t, cmdtest.Build(t, "envoy-listener"), testnats.URL(t), machine)
	scrape := listenerMetrics(t, listener)
	requireEverySeriesAtZero(t, "/metrics' first answer", scrape)
	start, _ := oneStartTimeSample(t, scrape)
	listener.WaitForOutput(t, `"msg":"role lane subscribed"`)

	output := listener.Output.String()
	lines := retirementCountsLines(output)
	if len(lines) == 0 {
		t.Fatalf("the listener subscribed its role lane with no %q line:\n%s", retirementCountsMessage, output)
	}
	first := lines[0]
	listening, subscribed := firstRecordAt(output, "envoy-listener listening"), firstRecordAt(output, "role lane subscribed")
	if first.index > listening || first.index > subscribed {
		t.Fatalf("the first %q line is line %d of the output, after the listening line (%d) or the role lane's subscription (%d):\n%s",
			retirementCountsMessage, first.index, listening, subscribed, output)
	}
	if first.at < before || first.at > time.Now().Unix() {
		t.Fatalf("the first line's at = %d, want the moment it was logged, between %d and now", first.at, before)
	}
	requireLifetimeAtZero(t, "the first line", first.metrics, start, machine)
}

// The role lane counts each message its core subscription hands the listener before the listener
// decodes it (envoy_role_lane_arrivals, family role for a subject under notifications.role.): a
// valid role envelope and bytes no envelope decodes from, both on a role's subject, are two
// arrivals, while envoy_messages_received_total, which counts after the decode, moves by the valid
// envelope alone. A sender whose bytes no listener reads still uses the lane, and a count after the
// decode would leave that sender out.
func TestARoleLaneArrivalIsCountedBeforeItIsDecoded(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	listener := startListenerProcess(t, cmdtest.Build(t, "envoy-listener"), uri, "retirement-counts-arrivals")
	listener.WaitForOutput(t, `"msg":"role lane subscribed"`)
	before := metricSamples(t, listenerMetrics(t, listener))

	publishValidAndMalformedRoleMessages(t, listener, connectPublisher(t, uri), "retirement-arrivals-"+id.New())
	after := metricSamples(t, listenerMetrics(t, listener))
	arrived := sampleCount(t, after, `envoy_role_lane_arrivals{family="role"}`) - sampleCount(t, before, `envoy_role_lane_arrivals{family="role"}`)
	other := sampleCount(t, after, `envoy_role_lane_arrivals{family="other"}`) - sampleCount(t, before, `envoy_role_lane_arrivals{family="other"}`)
	received := receivedOnRoleTopics(t, after) - receivedOnRoleTopics(t, before)
	if arrived != 2 || other != 0 || received != 1 {
		t.Fatalf("a valid role envelope and malformed bytes on a role subject moved the role family's arrivals by %d, the other family's by %d and envoy_messages_received_total under notifications.role by %d; want 2, 0 and 1",
			arrived, other, received)
	}
}

// takeoverCountsSpan is the span from the start of TestEachTakeoverAndHandoverPathIsCounted's
// listener to its last read of the count, inside which no pass of that listener's kept-role sweep
// may fall: about three times the longest that span measured with the package's process rows
// running beside it (1.1 s), so that the row seldom waits for a pass before it starts.
const takeoverCountsSpan = 3500 * time.Millisecond

// Each read of the takeover lane counts every stored record it reached on
// envoy_role_takeover_reads, through the listener's own paths: the pass a landed claim runs over
// its role's records (passRecords), a record no read decodes among them, and the read of the
// sessions that replaced a session (handoverSuccessors), which lists every record naming that
// session. Session A claims role R over a record of R that no read decodes, B takes R from A, C
// takes R from B naming B as the session it replaces, and B's successors are read: the steps move
// the count by the records each reached, 1, 2, 4 and 2.
//
// Each write of the takeover lane is a publish attempt on its family,
// envoy_role_publish_attempts{family="takeover"}: a claim's takeover record (publishTakeover), a
// handover record (publishHandover) and a pass's write of the record it moved (writeTakeoverRecord).
// A's claim takes R from no one and its pass decodes no record, so it writes nothing; B's claim
// writes its record and its pass the record's start on A's subject (2); C's claim writes its
// takeover record and its handover record, and its pass the start of its own record on B's subject,
// while A's record, read to its end already, and the handover record, whose replaced session B is
// live, are not written again (3); the successors' read writes nothing. The stream holds one
// message on R's takeover lane for each counted write, beside the record the row stored itself.
//
// The listener's kept-role sweep reads every record at each of its passes (takenRoles), at the
// instants of its phase (sweepPhase), which the row reads from this host's name as the listener
// does. So the row starts the listener where no pass falls within takeoverCountsSpan, and fails
// if it ran past the next pass, whose reads and writes would be in the counts.
func TestEachTakeoverAndHandoverPathIsCounted(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	binary := cmdtest.Build(t, "envoy-listener")
	nextSweep := awaitNoKeptRoleSweepWithin(t, takeoverCountsSpan)
	listener := startListenerProcess(t, binary, uri, "retirement-counts-takeover")
	listener.waitHealthy(t)
	client := connectPublisher(t, uri)
	role := "retirement-takeover-" + id.New()

	unreadable := bus.TakeoverSubject(role, "ses_unreadable", "attempt")
	if _, err := client.JS().Publish(unreadable, []byte("no takeover record"), natsgo.Context(testwait.Context(t))); err != nil {
		t.Fatalf("store the record no read decodes on %s: %v", unreadable, err)
	}
	if reads := countedTakeoverReads(t, listener); reads != 0 {
		t.Fatalf("the listener counted %d takeover reads before any claim, want 0", reads)
	}
	awaitTakeoverWrites(t, listener, client, role, 0, "the listener's start")
	evidence := metricSamples(t, listenerMetrics(t, listener))

	claimRoleThrough(t, listener, role)
	awaitTakeoverReads(t, listener, 1, "A's claim of R, whose pass reads R's one record, which no read decodes")
	awaitTakeoverWrites(t, listener, client, role, 0, "A's claim of R, which takes R from no one")
	evidence = logRetirementEvidence(t, listener, evidence, "A claims the unheld role", http.StatusOK)
	replaced := claimRoleThrough(t, listener, role)
	awaitTakeoverReads(t, listener, 3, "B's claim, which takes R from A: its pass reads the record its claim wrote and the one no read decodes")
	awaitTakeoverWrites(t, listener, client, role, 2, "B's claim, which writes its takeover record, whose pass writes where it starts on A's subject")
	evidence = logRetirementEvidence(t, listener, evidence, "B takes the role from A", http.StatusOK)

	successor := "ses_role_lane_" + id.New()
	postListener(t, listener.port, "/v1/interests/subscribe", holderRegistration(successor))
	postListener(t, listener.port, "/v1/roles/set", `{"session_id":"`+successor+`","role":"`+role+`","previous_session_id":"`+replaced+`"}`)
	if stored := storedForwards(t, client, bus.HandoverSubject(role, replaced, successor)); stored != 1 {
		t.Fatalf("C's claim naming B stored %d handover records of B to C, want 1:\n%s", stored, listener.Output.String())
	}
	awaitTakeoverReads(t, listener, 7, "C's claim, which takes R from B naming B: its pass reads R's four records, the takeover record and the handover record it wrote among them")
	awaitTakeoverWrites(t, listener, client, role, 5, "C's claim, which writes its takeover record and its handover record, whose pass writes where its own record starts on B's subject")
	evidence = logRetirementEvidence(t, listener, evidence, "C takes the role from B and names B as replaced", http.StatusOK)

	status, body := callListener(t, listener.port, http.MethodGet, "/v1/sessions/"+replaced+"/successors", "")
	var answer listenerwire.SessionSuccessors
	if status != http.StatusOK || json.Unmarshal([]byte(body), &answer) != nil || !slices.Equal(answer.Successors, []string{successor}) {
		t.Fatalf("GET the successors of B: status %d, %s; want 200 naming C (%s)", status, body, successor)
	}
	if reads := countedTakeoverReads(t, listener); reads != 9 {
		t.Fatalf("the listener counted %d takeover reads once B's successors were answered, want 9: that read lists B's takeover record and its handover record, and C's none", reads)
	}
	awaitTakeoverWrites(t, listener, client, role, 5, "the read of B's successors, which writes nothing")
	logRetirementEvidence(t, listener, evidence, "read B's successors", status)
	if now := time.Now(); !now.Before(nextSweep) {
		t.Fatalf("the row read its last count at %s, at or past the listener's kept-role sweep pass at %s, whose reads and writes may be in it: it needs no more than %s from its listener's start",
			now.Format(time.RFC3339), nextSweep.Format(time.RFC3339), takeoverCountsSpan)
	}
}

// A listener that restarts starts a new lifetime of its role retirement counts: the second
// process's first line names its own start, later than the first process's, under the same
// machine, and holds every series at 0, though the first process's last line counted a role
// message. A reader holds each count to the lifetime its start names, so it never reads two
// processes' counts as one series.
func TestARestartedListenerStartsANewCountLifetime(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	binary := cmdtest.Build(t, "envoy-listener")
	const machine = "retirement-counts-restart"
	first := startListenerProcess(t, binary, uri, machine)
	first.waitHealthy(t)
	client := connectPublisher(t, uri)
	item := publishRoleMessage(t, client.Conn, "retirement-restart-"+id.New(), "counted in the first lifetime")
	if err := client.Conn.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("flush the role message: %v", err)
	}
	testwait.Until(t, "the first process to log the role message received", func() (int, bool) {
		received := countRecords(first, "listener received", func(record map[string]any) bool { return record["event_id"] == item.EventID })
		return received, received > 0
	})
	firstStart, _ := startTimeSample(t, first)
	first.Terminate(t)
	first.WaitExit(t, "SIGTERM")
	firstLines := retirementCountsLines(first.Output.String())
	if len(firstLines) == 0 {
		t.Fatalf("the first process logged no %q line:\n%s", retirementCountsMessage, first.Output.String())
	}
	firstLast := firstLines[len(firstLines)-1]
	if arrived := sampleCount(t, metricSamples(t, firstLast.metrics), `envoy_role_lane_arrivals{family="role"}`); arrived != 1 {
		t.Fatalf("the first process's last line counts %d role arrivals, want the 1 it took", arrived)
	}
	if firstLast.final == nil || !*firstLast.final {
		t.Fatalf("the first process's last line carries final %v, want true: a reader takes a lifetime with no final line as cut off", firstLast.final)
	}
	testwait.Until(t, "the clock to pass the second the first process started in", func() (int64, bool) {
		now := time.Now().Unix()
		return now, now > firstStart
	})

	second := startListenerProcess(t, binary, uri, machine)
	second.WaitForOutput(t, `"msg":"`+retirementCountsMessage+`"`)
	secondStart, _ := startTimeSample(t, second)
	lines := retirementCountsLines(second.Output.String())
	if secondStart <= firstStart {
		t.Fatalf("the second process started at %d, not after the first's %d", secondStart, firstStart)
	}
	requireLifetimeAtZero(t, "the second process's first line", lines[0].metrics, secondStart, machine)
	if lines[0].final != nil {
		t.Fatalf("the second process's first line carries final %v, want no final attribute", *lines[0].final)
	}
}

// A listener writes its role retirement counts' last line at shutdown: after its signal, once its
// role lane and main client have drained, before it says its shutdown is complete, holding the
// lifetime's counts, the two messages its role lane took, under the start /metrics served. A
// reader takes a lifetime with no last line as unknown from its newest line on, so a listener that
// wrote none would leave the end of every lifetime uncovered.
func TestTheListenerLogsItsLastCountsAtShutdown(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	const machine = "retirement-counts-shutdown"
	listener := startListenerProcess(t, cmdtest.Build(t, "envoy-listener"), uri, machine)
	listener.waitHealthy(t)
	publishValidAndMalformedRoleMessages(t, listener, connectPublisher(t, uri), "retirement-shutdown-"+id.New())
	start, _ := startTimeSample(t, listener)
	listener.Terminate(t)
	listener.WaitExit(t, "SIGTERM")

	output := listener.Output.String()
	if code := listener.Cmd.ProcessState.ExitCode(); code != 1 {
		t.Fatalf("exit code = %d, want 1 (-1 is a death by the signal, with no ordered shutdown):\n%s", code, output)
	}
	lines := retirementCountsLines(output)
	signal, complete := firstRecordAt(output, shutdownSignalLine), firstRecordAt(output, "envoy-listener shutdown complete")
	if len(lines) == 0 || signal < 0 || complete < 0 {
		t.Fatalf("the output holds %d %q lines, the signal line at %d and the complete line at %d; want lines and both:\n%s",
			len(lines), retirementCountsMessage, signal, complete, output)
	}
	last := lines[len(lines)-1]
	if last.index < signal || last.index > complete {
		t.Fatalf("the last %q line is line %d of the output, not between the signal (%d) and the shutdown's end (%d):\n%s",
			retirementCountsMessage, last.index, signal, complete, output)
	}
	samples := metricSamples(t, last.metrics)
	if fromLine, lineMachine := oneStartTimeSample(t, last.metrics); fromLine != start || lineMachine != machine {
		t.Fatalf("the last line names the start %d under %q, want /metrics' %d under %q", fromLine, lineMachine, start, machine)
	}
	if arrived := sampleCount(t, samples, `envoy_role_lane_arrivals{family="role"}`); arrived != 2 {
		t.Fatalf("the last line counts %d role arrivals, want the 2 the role lane took:\n%s", arrived, last.metrics)
	}
	if last.final == nil || !*last.final {
		t.Fatalf("the last line carries final %v, want true", last.final)
	}
	for _, line := range lines[:len(lines)-1] {
		if line.final != nil {
			t.Fatalf("line %d, before the last, carries final %v, want no final attribute", line.index, *line.final)
		}
	}
}

// The role lane's delivery refuses a role message it can hand no holder, here one on the lane of a
// project its Legion role does not work for (roleLaneProjectError), and publishes the message's
// delivery exception on the role's exception lane (publishDeliveryException): one bus publish
// attempt there, envoy_role_exception_publish_attempts +1, and none on the role or takeover family.
// The lane's handler publishes the exception before it takes its next message, so once the
// listener has logged the malformed bytes sent after the message undecodable, the attempt is in the
// count. A listener that counted no attempt of this caller would leave the exceptions its role lane
// raises out of the evidence of the exception lane's use.
func TestADeliveryExceptionPublishCountsOneAttempt(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	listener := startListenerProcess(t, cmdtest.Build(t, "envoy-listener"), uri, "retirement-counts-delivery-exception")
	listener.WaitForOutput(t, `"msg":"role lane subscribed"`)
	client := connectPublisher(t, uri)
	role := "ZETA.legion-infra-" + id.New() + "-tester"
	exceptions := subscribeRoleExceptions(t, client, role)
	before := metricSamples(t, listenerMetrics(t, listener))

	item := publishRoleMessage(t, client.Conn, role, "a role message on a project its role does not work for")
	if err := client.Conn.Publish(contracts.RoleTopicPrefix+"retirement-marker-"+id.New(), []byte("no envelope")); err != nil {
		t.Fatalf("publish the malformed marker: %v", err)
	}
	if err := client.Conn.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("flush the role messages: %v", err)
	}
	testwait.Until(t, "the listener to log the marker after the refused role message undecodable", func() (int, bool) {
		undecodable := countRecords(listener, "listener decode failed", func(map[string]any) bool { return true })
		return undecodable, undecodable > 0
	})
	if refused := countRecords(listener, "listener role lane refused a role named under a project it does not work for; no holder is sent it", func(record map[string]any) bool {
		return record["event_id"] == item.EventID
	}); refused != 1 {
		t.Fatalf("the listener logged %d refusals of event %s on %s, want 1:\n%s", refused, item.EventID, item.Topic, listener.Output.String())
	}
	if moved := publishAttemptsMoved(t, listener, before); !maps.Equal(moved, oneExceptionAttempt) {
		t.Fatalf("the role lane's delivery exception moved the publish attempt counts by %v, want %v", moved, oneExceptionAttempt)
	}
	requireRoleException(t, exceptions, item, "no_holder")
	logRetirementEvidence(t, listener, before, "delivery exception on "+exceptions.Subject, 0)
}

// The publish route answers a role publish that keeps nothing (keep false) to a role no session
// holds 404, and raises the refusal's exception on the role's exception lane on a goroutine of its
// own once the 404 is written (publishRefusalException): one bus publish attempt there,
// envoy_role_exception_publish_attempts +1, and none on the role or takeover family. Nothing the
// listener answers or logs follows that publish, so the row waits for the count. A core role-lane
// message raises no such exception (a lane that cannot deliver keeps the message), so the route is
// this caller's one path to the bus. A listener that counted no attempt of this caller would leave
// the refusals' exceptions out of the evidence of the exception lane's use.
func TestARefusalExceptionPublishCountsOneAttempt(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	listener := startListenerProcess(t, cmdtest.Build(t, "envoy-listener"), uri, "retirement-counts-refusal-exception")
	listener.waitHealthy(t)
	role := "retirement-refusal-" + id.New()
	exceptions := subscribeRoleExceptions(t, connectPublisher(t, uri), role)
	before := metricSamples(t, listenerMetrics(t, listener))

	status, body := callListener(t, listener.port, http.MethodPost, "/v1/messages/publish", unkeptRolePublish(role))
	if status != http.StatusNotFound {
		t.Fatalf("a publish with keep false to role %s, which no session holds: status %d, %s; want 404", role, status, body)
	}
	moved := testwait.Until(t, "the refusal exception's publish attempt to be counted", func() (map[string]int64, bool) {
		moved := publishAttemptsMoved(t, listener, before)
		return moved, moved["envoy_role_exception_publish_attempts"] > 0
	})
	if !maps.Equal(moved, oneExceptionAttempt) {
		t.Fatalf("the route's refusal exception moved the publish attempt counts by %v, want %v", moved, oneExceptionAttempt)
	}
	message, err := exceptions.NextMsgWithContext(testwait.Context(t))
	if err != nil {
		t.Fatalf("read the refusal's exception on %s: %v", exceptions.Subject, err)
	}
	var exception contracts.Envelope
	if err := json.Unmarshal(message.Data, &exception); err != nil || exception.Topic != bus.ExceptionTopicPrefix+contracts.RoleTopicPrefix+role {
		t.Fatalf("the exception on %s = %s (%v), want an envelope of that lane", exceptions.Subject, message.Data, err)
	}
	logRetirementEvidence(t, listener, before, "refusal exception on "+exceptions.Subject, status)
}

// A publish the server refuses is an attempt all the same: with the listener's NATS user denied
// every role's exception lane (testnats.StartNkeyDenied), the refusal exception of a role publish
// that keeps nothing to a role no session holds is denied, the listener logs the denial
// (exceptionPublishFailedLine), and envoy_role_exception_publish_attempts still moves by 1. A
// listener that counted only the publishes the server took would read a lane its grant refuses as
// unused, while senders still raise exceptions on it.
func TestARefusedExceptionPublishCountsOneAttempt(t *testing.T) {
	t.Parallel()
	seed, public := testnats.User(t)
	uri := testnats.StartNkeyDenied(t, public, bus.ExceptionTopicPrefix+contracts.RoleTopicPrefix+">")
	listener := startListenerProcess(t, cmdtest.Build(t, "envoy-listener"), uri, "retirement-counts-refused-exception", "NATS_NKEY_SEED="+seed)
	listener.waitHealthy(t)
	role := "retirement-refused-" + id.New()
	before := metricSamples(t, listenerMetrics(t, listener))

	status, body := callListener(t, listener.port, http.MethodPost, "/v1/messages/publish", unkeptRolePublish(role))
	if status != http.StatusNotFound {
		t.Fatalf("a publish with keep false to role %s, which no session holds: status %d, %s; want 404", role, status, body)
	}
	failure := testwait.Until(t, "the listener to log the refusal exception's denied publish", func() (string, bool) {
		var failure string
		failed := countRecords(listener, exceptionPublishFailedLine, func(record map[string]any) bool {
			if record["topic"] != contracts.RoleTopicPrefix+role {
				return false
			}
			failure = fmt.Sprint(record["error"])
			return true
		})
		return failure, failed > 0
	})
	if !strings.Contains(failure, bus.ErrPublishDenied.Error()) {
		t.Fatalf("the listener logged the exception's publish failed with %q, want NATS's denial (%q)", failure, bus.ErrPublishDenied)
	}
	if moved := publishAttemptsMoved(t, listener, before); !maps.Equal(moved, oneExceptionAttempt) {
		t.Fatalf("the denied refusal exception moved the publish attempt counts by %v, want %v", moved, oneExceptionAttempt)
	}
	t.Logf("denied exception publish: %s", failure)
	logRetirementEvidence(t, listener, before, "refused exception on "+bus.ExceptionTopicPrefix+contracts.RoleTopicPrefix+role, status)
}

// The publish route's role publish is no attempt on the role lane: the route forwards the message
// to its holder's agent subject (sendToRole), stored there for the holder's consumer, and no
// listener publishes on notifications.role.>. So a role publish to a role a live session holds is
// answered 200 with its forward stored on the holder's agent subject, and moves
// envoy_role_publish_attempts by 0 in both families and envoy_role_exception_publish_attempts by 0:
// the count is of the subject a publish goes out on, not of the topic its envelope names. A listener
// that counted the forward as a role-lane attempt would read the lane as used by every role send.
func TestARolePublishThroughTheRouteIsNoRoleLaneAttempt(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	listener := startListenerProcess(t, cmdtest.Build(t, "envoy-listener"), uri, "retirement-counts-role-route")
	listener.waitHealthy(t)
	client := connectPublisher(t, uri)
	role := "retirement-route-" + id.New()
	holder := claimRoleThrough(t, listener, role)
	keepRegistered(t, listener, holder)
	before := metricSamples(t, listenerMetrics(t, listener))

	status, body := callListener(t, listener.port, http.MethodPost, "/v1/messages/publish",
		`{"topic":"`+contracts.RoleTopicPrefix+role+`","source":"agent","message":"a role message for its holder"}`)
	if status != http.StatusOK {
		t.Fatalf("a publish to role %s, which %s holds: status %d, %s; want 200", role, holder, status, body)
	}
	if stored := storedForwards(t, client, contracts.LegacyAgentSubject(holder)); stored != 1 {
		t.Fatalf("the stream holds %d forwards on %s's agent subject, want the route's 1", stored, holder)
	}
	if moved := publishAttemptsMoved(t, listener, before); !maps.Equal(moved, noPublishAttempt) {
		t.Fatalf("a role publish through the route moved the publish attempt counts by %v, want %v", moved, noPublishAttempt)
	}
	logRetirementEvidence(t, listener, before, "role forward stored on "+contracts.LegacyAgentSubject(holder), status)
}

// oneExceptionAttempt is how far one publish attempt on a role's exception lane moves each series
// of publishAttemptSeries, and noPublishAttempt how far a call that makes no attempt on any of them
// does.
var (
	oneExceptionAttempt = map[string]int64{
		`envoy_role_publish_attempts{family="role"}`:     0,
		`envoy_role_publish_attempts{family="takeover"}`: 0,
		"envoy_role_exception_publish_attempts":          1,
	}
	noPublishAttempt = map[string]int64{
		`envoy_role_publish_attempts{family="role"}`:     0,
		`envoy_role_publish_attempts{family="takeover"}`: 0,
		"envoy_role_exception_publish_attempts":          0,
	}
)

// publishAttemptsMoved is how far each series of publishAttemptSeries moved on listener's /metrics
// since before, samples read from it earlier (metricSamples).
func publishAttemptsMoved(t *testing.T, listener *listenerProcess, before map[string]string) map[string]int64 {
	t.Helper()
	after := metricSamples(t, listenerMetrics(t, listener))
	moved := make(map[string]int64, len(publishAttemptSeries))
	for _, series := range publishAttemptSeries {
		moved[series] = sampleCount(t, after, series) - sampleCount(t, before, series)
	}
	return moved
}

func logRetirementEvidence(t *testing.T, listener *listenerProcess, before map[string]string, scenario string, status int) map[string]string {
	t.Helper()
	text := listenerMetrics(t, listener)
	start, machine := oneStartTimeSample(t, text)
	after := metricSamples(t, text)
	t.Logf("scenario=%q binary=%q machine=%q start_time_seconds=%d http_status=%d (0 means core NATS, no HTTP request)", scenario, listener.Cmd.Path, machine, start, status)
	for _, series := range append(slices.Clone(publishAttemptSeries), "envoy_role_takeover_reads", `envoy_role_lane_arrivals{family="role"}`) {
		t.Logf("physical counter %s before=%d after=%d", series, sampleCount(t, before, series), sampleCount(t, after, series))
	}
	return after
}

// unkeptRolePublish is the body of a publish to role that asks the route to keep nothing (keep
// false), which a role no session holds answers 404 with its refusal exception.
func unkeptRolePublish(role string) string {
	return `{"topic":"` + contracts.RoleTopicPrefix + role + `","source":"agent","message":"the sender queues this itself","keep":false}`
}

// subscribeRoleExceptions subscribes, through client, to role's exception lane, and returns once
// the server has the subscription.
func subscribeRoleExceptions(t *testing.T, client *bus.Client, role string) *natsgo.Subscription {
	t.Helper()
	exceptions, err := client.Conn.SubscribeSync(bus.ExceptionTopicPrefix + contracts.RoleTopicPrefix + role)
	if err != nil {
		t.Fatalf("subscribe to role %s's exceptions: %v", role, err)
	}
	if err := client.Conn.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("flush the exception subscription: %v", err)
	}
	return exceptions
}

// requireRoleException fails unless exceptions holds the delivery exception of item for reason.
func requireRoleException(t *testing.T, exceptions *natsgo.Subscription, item contracts.Envelope, reason string) {
	t.Helper()
	message, err := exceptions.NextMsgWithContext(testwait.Context(t))
	if err != nil {
		t.Fatalf("read the delivery exception of event %s: %v", item.EventID, err)
	}
	var exception contracts.Envelope
	if err := json.Unmarshal(message.Data, &exception); err != nil {
		t.Fatalf("decode the exception %s: %v", message.Data, err)
	}
	if exception.SourceEventID != item.EventID || exception.PayloadSummary != "delivery exception: "+reason {
		t.Fatalf("the exception on %s names event %s for %q, want event %s for %q", message.Subject, exception.SourceEventID, exception.PayloadSummary, item.EventID, "delivery exception: "+reason)
	}
}

// publishValidAndMalformedRoleMessages publishes, through client over core NATS, a valid role
// envelope and then bytes no envelope decodes from on role's subject, and waits until listener has
// logged the first received and the second undecodable: its role lane handed it both.
func publishValidAndMalformedRoleMessages(t *testing.T, listener *listenerProcess, client *bus.Client, role string) {
	t.Helper()
	item := publishRoleMessage(t, client.Conn, role, "a role message the listener decodes")
	if err := client.Conn.Publish(contracts.RoleTopicPrefix+role, []byte("no envelope")); err != nil {
		t.Fatalf("publish the malformed bytes on %s: %v", contracts.RoleTopicPrefix+role, err)
	}
	if err := client.Conn.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("flush the role messages: %v", err)
	}
	testwait.Until(t, "the listener to log the valid role message received and the malformed one undecodable", func() (string, bool) {
		received := countRecords(listener, "listener received", func(record map[string]any) bool { return record["event_id"] == item.EventID })
		undecodable := countRecords(listener, "listener decode failed", func(map[string]any) bool { return true })
		return fmt.Sprintf("%d received, %d undecodable", received, undecodable), received > 0 && undecodable > 0
	})
}

// retirementCountsLine is one role retirement counts line of a listener's output: which line of the
// output it is, counted from 0, the Unix second it was read at, the metrics text it carries, and
// its final attribute, nil where the line carries none.
type retirementCountsLine struct {
	index   int
	at      int64
	metrics string
	final   *bool
}

// retirementCountsLines is every role retirement counts line of output, in order.
func retirementCountsLines(output string) []retirementCountsLine {
	var lines []retirementCountsLine
	for index, line := range strings.Split(output, "\n") {
		var record struct {
			Msg     string `json:"msg"`
			At      int64  `json:"at"`
			Metrics string `json:"metrics"`
			Final   *bool  `json:"final"`
		}
		if json.Unmarshal([]byte(line), &record) == nil && record.Msg == retirementCountsMessage {
			lines = append(lines, retirementCountsLine{index: index, at: record.At, metrics: record.Metrics, final: record.Final})
		}
	}
	return lines
}

// firstRecordAt is which line of output, counted from 0, holds the first JSON record whose msg is
// msg, or -1 for none.
func firstRecordAt(output, msg string) int {
	for index, line := range strings.Split(output, "\n") {
		var record struct {
			Msg string `json:"msg"`
		}
		if json.Unmarshal([]byte(line), &record) == nil && record.Msg == msg {
			return index
		}
	}
	return -1
}

// metricSamples is each sample of text, exposition text as /metrics serves it, by its series (the
// metric's name with its label set as written), its value as written.
func metricSamples(t *testing.T, text string) map[string]string {
	t.Helper()
	samples := map[string]string{}
	for line := range strings.SplitSeq(strings.TrimSpace(text), "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		cut := strings.LastIndexByte(line, ' ')
		if cut < 0 {
			t.Fatalf("the metrics line %q carries no value", line)
		}
		samples[line[:cut]] = line[cut+1:]
	}
	return samples
}

// sampleCount is the whole-number value samples hold for series, 0 for a series they do not hold,
// as a counter not yet incremented writes none.
func sampleCount(t *testing.T, samples map[string]string, series string) int64 {
	t.Helper()
	value, ok := samples[series]
	if !ok {
		return 0
	}
	count, err := strconv.ParseInt(value, 10, 64)
	if err != nil {
		t.Fatalf("%s = %q, want a whole number: %v", series, value, err)
	}
	return count
}

// receivedOnRoleTopics is envoy_messages_received_total summed over every series of samples whose
// topic_prefix is notifications.role.
func receivedOnRoleTopics(t *testing.T, samples map[string]string) int64 {
	t.Helper()
	var total int64
	for series := range samples {
		if strings.HasPrefix(series, "envoy_messages_received_total{") && strings.Contains(series, `topic_prefix="notifications.role"`) {
			total += sampleCount(t, samples, series)
		}
	}
	return total
}

// requireEverySeriesAtZero fails unless text, exposition text, holds each series of the role
// retirement counts (roleRetirementZeroSeries) at 0, under a TYPE line that names its metric a
// gauge.
func requireEverySeriesAtZero(t *testing.T, what, text string) {
	t.Helper()
	samples := metricSamples(t, text)
	for _, series := range roleRetirementZeroSeries {
		name, _, _ := strings.Cut(series, "{")
		if !strings.Contains(text, "# TYPE "+name+" gauge\n") {
			t.Fatalf("%s carries no TYPE line naming %s a gauge:\n%s", what, name, text)
		}
		if value, ok := samples[series]; !ok || value != "0" {
			t.Fatalf("%s holds %s = %q (written: %t), want 0:\n%s", what, series, value, ok, text)
		}
	}
}

// requireLifetimeAtZero fails unless text, the metrics a role retirement counts line carries, holds
// every series of the counts at 0 (requireEverySeriesAtZero) and the start-time sample start under
// machine, and nothing else.
func requireLifetimeAtZero(t *testing.T, what, text string, start int64, machine string) {
	t.Helper()
	requireEverySeriesAtZero(t, what, text)
	if fromLine, lineMachine := oneStartTimeSample(t, text); fromLine != start || lineMachine != machine {
		t.Fatalf("%s names the start %d under %q, want %d under %q", what, fromLine, lineMachine, start, machine)
	}
	for series := range metricSamples(t, text) {
		if !slices.Contains(roleRetirementZeroSeries, series) && !strings.HasPrefix(series, "envoy_listener_start_time_seconds{") {
			t.Fatalf("%s carries %s, which is no series of the role retirement counts:\n%s", what, series, text)
		}
	}
}

// countedTakeoverReads is envoy_role_takeover_reads as listener's /metrics serves it now.
func countedTakeoverReads(t *testing.T, listener *listenerProcess) int64 {
	t.Helper()
	samples := metricSamples(t, listenerMetrics(t, listener))
	if _, ok := samples["envoy_role_takeover_reads"]; !ok {
		t.Fatal("/metrics carries no envoy_role_takeover_reads")
	}
	return sampleCount(t, samples, "envoy_role_takeover_reads")
}

// awaitTakeoverReads waits, through the shared wait, until listener has counted at least want
// takeover reads after the step what, which runs its reads off the route that started it, and
// fails unless it counted exactly want.
func awaitTakeoverReads(t *testing.T, listener *listenerProcess, want int64, what string) {
	t.Helper()
	reads := testwait.Until(t, fmt.Sprintf("%d takeover reads counted after %s", want, what), func() (int64, bool) {
		reads := countedTakeoverReads(t, listener)
		return reads, reads >= want
	})
	if reads != want {
		t.Fatalf("the listener counted %d takeover reads after %s, want %d", reads, what, want)
	}
}

// awaitTakeoverWrites waits, through the shared wait, until listener has counted at least want
// publish attempts on the takeover family after the step what, and the stream holds at least one
// message on role's takeover lane for each beside the record the row stored itself, and fails
// unless both are exactly that: every attempt counted is a write the stream stored, and every
// write the stream stored was counted.
func awaitTakeoverWrites(t *testing.T, listener *listenerProcess, client *bus.Client, role string, want int64, what string) {
	t.Helper()
	lane := bus.TakeoverSubjectPrefix + role + ".>"
	storedWrites := func() int64 {
		info, err := client.JS().StreamInfo(bus.Stream, &natsgo.StreamInfoRequest{SubjectsFilter: lane}, natsgo.Context(testwait.Context(t)))
		if err != nil {
			t.Fatalf("read the takeover lane %s: %v", lane, err)
		}
		var total uint64
		for _, count := range info.State.Subjects {
			total += count
		}
		return int64(total) - 1
	}
	type counts struct{ attempts, stored int64 }
	got := testwait.Until(t, fmt.Sprintf("%d takeover writes counted and stored after %s", want, what), func() (counts, bool) {
		got := counts{
			attempts: sampleCount(t, metricSamples(t, listenerMetrics(t, listener)), `envoy_role_publish_attempts{family="takeover"}`),
			stored:   storedWrites(),
		}
		return got, got.attempts >= want && got.stored >= want
	})
	if got.attempts != want || got.stored != want {
		t.Fatalf("after %s the listener counted %d takeover write attempts and the stream holds %d writes on %s, want %d of each",
			what, got.attempts, got.stored, lane, want)
	}
}

// awaitNoKeptRoleSweepWithin returns the instant of the next pass of the kept-role sweep that a
// listener started on return runs (startKeptRoleSweep), waiting first, while no listener runs, for
// a pass that would fall within span of now to be past. The sweep passes at the instants of its
// phase in roleWakeInterval, which the listener reads from its host's name (sweepPhaseSeed), the
// name of the host this test runs on too.
func awaitNoKeptRoleSweepWithin(t *testing.T, span time.Duration) time.Time {
	t.Helper()
	now := time.Now()
	next := now.Add(untilPhase(now, roleWakeInterval, sweepPhase(sweepPhaseSeed("kept role sweep"), roleWakeInterval)))
	if next.Sub(now) >= span {
		return next
	}
	testwait.Until(t, "the kept role sweep's pass at "+next.Format(time.RFC3339)+" to be past", func() (time.Duration, bool) {
		left := time.Until(next)
		return left, left < 0
	})
	return next.Add(roleWakeInterval)
}
