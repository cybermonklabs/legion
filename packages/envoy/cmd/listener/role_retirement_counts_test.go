package main

import (
	"encoding/json"
	"fmt"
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
// The listener's kept-role sweep reads every record at each of its passes (takenRoles), at the
// instants of its phase (sweepPhase), which the row reads from this host's name as the listener
// does. So the row starts the listener where no pass falls within takeoverCountsSpan, and fails
// if it ran past the next pass, whose reads would be in the count.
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

	claimRoleThrough(t, listener, role)
	awaitTakeoverReads(t, listener, 1, "A's claim of R, whose pass reads R's one record, which no read decodes")
	replaced := claimRoleThrough(t, listener, role)
	awaitTakeoverReads(t, listener, 3, "B's claim, which takes R from A: its pass reads the record its claim wrote and the one no read decodes")

	successor := "ses_role_lane_" + id.New()
	postListener(t, listener.port, "/v1/interests/subscribe", holderRegistration(successor))
	postListener(t, listener.port, "/v1/roles/set", `{"session_id":"`+successor+`","role":"`+role+`","previous_session_id":"`+replaced+`"}`)
	if stored := storedForwards(t, client, bus.HandoverSubject(role, replaced, successor)); stored != 1 {
		t.Fatalf("C's claim naming B stored %d handover records of B to C, want 1:\n%s", stored, listener.Output.String())
	}
	awaitTakeoverReads(t, listener, 7, "C's claim, which takes R from B naming B: its pass reads R's four records, the takeover record and the handover record it wrote among them")

	status, body := callListener(t, listener.port, http.MethodGet, "/v1/sessions/"+replaced+"/successors", "")
	var answer listenerwire.SessionSuccessors
	if status != http.StatusOK || json.Unmarshal([]byte(body), &answer) != nil || !slices.Equal(answer.Successors, []string{successor}) {
		t.Fatalf("GET the successors of B: status %d, %s; want 200 naming C (%s)", status, body, successor)
	}
	if reads := countedTakeoverReads(t, listener); reads != 9 {
		t.Fatalf("the listener counted %d takeover reads once B's successors were answered, want 9: that read lists B's takeover record and its handover record, and C's none", reads)
	}
	if now := time.Now(); !now.Before(nextSweep) {
		t.Fatalf("the row read its last count at %s, at or past the listener's kept-role sweep pass at %s, whose reads may be in it: it needs no more than %s from its listener's start",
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
