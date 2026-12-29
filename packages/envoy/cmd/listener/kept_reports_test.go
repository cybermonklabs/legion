package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unsafe"
	"weak"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dedupe"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/legionagents"
	"github.com/sjawhar/envoy/internal/legionclaim"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func newTestReportKeeper(t testing.TB, clk clock.Clock) *reportKeeper {
	t.Helper()
	keeper := newReportKeeper(clk, newReportsDroppedCounter(metrics.New()))
	t.Cleanup(keeper.end)
	return keeper
}

func newTestWakeReporter(t testing.TB, client *bus.Client) *wakeReporter {
	t.Helper()
	return newWakeReporter(newTestReportKeeper(t, clock.Real()), client)
}

func publishTestException(client *bus.Client, item contracts.Envelope, reason, recipientSession string) error {
	exception, err := deliveryExceptionEnvelope(item, reason, recipientSession, 0)
	if err != nil {
		return err
	}
	return client.Publish(exception)
}

func keptReports(keeper *reportKeeper) []*listenerReport {
	return keeper.inTurn(func(report *listenerReport) bool { return report.kept })
}

func awaitNothingUnsent(t testing.TB, keeper *reportKeeper) {
	t.Helper()
	testwait.Until(t, "every report to be sent or dropped", func() (int, bool) {
		unsent := len(keeper.inTurn(func(*listenerReport) bool { return true }))
		return unsent, unsent == 0
	})
}

func requireDropped(t testing.TB, keeper *reportKeeper, want map[string]int64) {
	t.Helper()
	got := map[string]int64{}
	for _, sample := range keeper.dropped.Samples() {
		if sample.Value != 0 {
			got[sample.Labels[0][1]+"/"+sample.Labels[1][1]] = sample.Value
		}
	}
	if !maps.Equal(got, want) {
		t.Fatalf("the counter of dropped reports reads %v by kind and cause, want %v", got, want)
	}
}

type pausingClock struct {
	*clocktest.Fake
	mu    sync.Mutex
	pause time.Time
}

func (c *pausingClock) NewTimer(d time.Duration) clock.Timer {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.pause = c.Now().Add(d)
	return c.NewTimerAt(c.pause)
}

func (c *pausingClock) pausing() (time.Time, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.pause, slices.ContainsFunc(c.Armed(), c.pause.Equal)
}

type keptRig struct {
	client *bus.Client
	clock  *pausingClock
	keeper *reportKeeper
	cfg    listenerDeliveryHandlerConfig
	deps   *listenerDeps
	logs   *lockedBuffer
}

func newKeptRig(t *testing.T, client *bus.Client) *keptRig {
	t.Helper()
	fake := &pausingClock{Fake: clocktest.New(time.Unix(0, 0))}
	keeper := newTestReportKeeper(t, fake)
	logs := &lockedBuffer{}
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("listener log:\n%s", logs.String())
		}
	})
	attempts := dedupe.New[bus.MsgKey](attemptCacheTTL)
	t.Cleanup(attempts.Stop)
	return &keptRig{
		client: client,
		clock:  fake,
		keeper: keeper,
		cfg:    listenerDeliveryHandlerConfig{client: client, logger: logging.NewWithWriter("test", logs), reports: keeper, attemptCache: attempts},
		deps:   &listenerDeps{client: client, wakes: newWakeReporter(keeper, client)},
		logs:   logs,
	}
}

func (r *keptRig) refuseFanout(item contracts.Envelope, sessionID string) {
	applyDeliveryOutcome(r.cfg, item, deliveryOutcome{
		sessionID: sessionID, exceptionReason: "delivery_failed", fanoutRefusal: true,
		recordAttempt: true,
	})
}

func (r *keptRig) attempted(item contracts.Envelope, sessionID string) bool {
	return r.cfg.attemptCache.Seen(bus.MsgIDKey(item), sessionID)
}

func (r *keptRig) runClockUntil(t testing.TB, what string, done func() bool) {
	t.Helper()
	testwait.Until(t, what, func() (string, bool) {
		if done() {
			return "", true
		}
		r.clock.AdvanceWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
			if len(armed) == 0 {
				return now, false
			}
			return armed[0], true
		})
		return fmt.Sprintf("%s on the test's clock, %d kept", r.clock.Now().Sub(time.Unix(0, 0)), len(keptReports(r.keeper))), false
	})
}

func (r *keptRig) awaitKept(t testing.TB, want int) {
	t.Helper()
	r.runClockUntil(t, fmt.Sprintf("%d reports to be kept", want), func() bool { return len(keptReports(r.keeper)) == want })
}

func (r *keptRig) unsent() []*listenerReport {
	return r.keeper.inTurn(func(*listenerReport) bool { return true })
}

const longStop = 11 * time.Minute

func (r *keptRig) outlast(t testing.TB) {
	t.Helper()
	began := r.clock.Now()
	r.runClockUntil(t, "the stop to have lasted longer than ten minutes", func() bool {
		_, pausing := r.clock.pausing()
		return len(r.unsent()) == 0 || pausing && r.clock.Now().Sub(began) > longStop
	})
	if len(r.unsent()) == 0 {
		t.Fatalf("no report is kept any more %s into the stop", r.clock.Now().Sub(began))
	}
}

func (r *keptRig) nextPass(t testing.TB) {
	t.Helper()
	testwait.Until(t, "the client to be connected again", func() (bool, bool) {
		connected := r.client.Connected()
		return connected, connected
	})
	testwait.Until(t, "the keeper to wait for its next pass, or to have sent everything in the one that ran", func() (string, bool) {
		unsent := len(r.unsent())
		at, pausing := r.clock.pausing()
		if pausing {
			r.clock.Set(at)
		}
		return fmt.Sprintf("%d unsent, waiting %t", unsent, pausing), pausing || unsent == 0
	})
}

func exceptionsOf(t testing.TB, item contracts.Envelope, envelopes []contracts.Envelope) []contracts.Envelope {
	t.Helper()
	return slices.DeleteFunc(slices.Clone(envelopes), func(exception contracts.Envelope) bool { return exception.SourceEventID != item.EventID })
}

func storedExceptions(t testing.TB, client *bus.Client, topic string) []contracts.Envelope {
	t.Helper()
	messages, err := readStored(testwait.Context(t), client, bus.ExceptionTopicPrefix+topic)
	if err != nil {
		t.Fatalf("read the exceptions stored of %s: %v", topic, err)
	}
	exceptions := make([]contracts.Envelope, len(messages))
	for i, message := range messages {
		if err := json.Unmarshal(message.Data, &exceptions[i]); err != nil {
			t.Fatalf("decode the exception at %d: %v", message.Sequence, err)
		}
	}
	return exceptions
}

type raisedReports struct {
	team, twice, lane, refusal contracts.Envelope
	wake, agent                string
	tried                      <-chan struct{}
}

const reportsRaisedAtOnce = 7

func (r *keptRig) raiseEachKind(when string) raisedReports {
	raised := raisedReports{
		team:    listenerTestEnvelope("notifications.team.outlasts", "team-"+when),
		twice:   listenerTestEnvelope("notifications.team.outlasts-twice", "twice-"+when),
		lane:    listenerTestEnvelope(contracts.RoleTopicPrefix+"outlasts", "lane-"+when),
		refusal: listenerTestEnvelope(contracts.RoleTopicPrefix+"outlasts-refused", "refusal-"+when),
		wake:    "legion-" + wakeRowProject + "-" + wakeRowProject + "-1-" + when,
		agent:   "ses_outlasts_" + when,
	}
	var tries sync.WaitGroup
	tries.Go(func() { r.refuseFanout(raised.team, "ses_a") })
	tries.Go(func() { r.refuseFanout(raised.twice, "ses_a") })
	tries.Go(func() { r.refuseFanout(raised.twice, "ses_b") })
	tries.Go(func() { r.refuseFanout(raised.lane, "ses_a") })
	publishRefusalException(r.cfg, raised.refusal, roles.Resolution{State: roles.Unclaimed})
	reportRoleWake(r.deps, r.cfg.logger, raised.wake, false)
	reportAgentWake(r.deps, r.cfg.logger, raised.agent, bus.MsgIDKey(raised.team), legionEntryRead{made: true, entry: &legionagents.Entry{LegionProject: wakeRowProject}})
	tried := make(chan struct{})
	go func() {
		tries.Wait()
		close(tried)
	}()
	raised.tried = tried
	return raised
}

func reconnects(o *natsgo.Options) error {
	o.AllowReconnect, o.MaxReconnect, o.ReconnectWait = true, -1, 10*time.Millisecond
	return nil
}

func TestTheListenersReportsOutlastAStopOfNATS(t *testing.T) {
	t.Parallel()
	server, url := testnats.Start(t)
	rig := newKeptRig(t, setupPublishTestClientOn(t, url))
	subscriber := testnats.Connect(t, url, reconnects)
	frames := make(chan *natsgo.Msg, 64)
	const lanes = bus.ExceptionTopicPrefix + contracts.RoleTopicPrefix
	if _, err := subscriber.ChanSubscribe(lanes+">", frames); err != nil {
		t.Fatalf("subscribe to the exceptions of role lanes: %v", err)
	}
	if err := subscriber.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the subscription: %v", err)
	}
	ready, stopReady := context.WithCancel(t.Context())
	defer stopReady()

	startListenerReadyReports(ready, rig.keeper, rig.client, rig.cfg.logger, listenerReadyInterval)
	before := rig.raiseEachKind("before")
	testwait.Receive(t, "every first try made before the stop to end", before.tried)
	testwait.Until(t, "the listener_ready of the start to be stored and the exceptions of role lanes to be heard", func() (string, bool) {
		stored := len(storedWakeCopies(t, rig.client, wakeKindReady, "")[bus.LegionWakeTopic])
		return fmt.Sprintf("%d stored, %d heard", stored, len(frames)), stored == 1 && len(frames) == 2
	})
	awaitNothingUnsent(t, rig.keeper)

	server.Stop(t)
	during := rig.raiseEachKind("during")
	rig.runClockUntil(t, "every first try made during the stop to end", func() bool {
		select {
		case <-during.tried:
			return len(keptReports(rig.keeper)) == len(rig.unsent())
		default:
			return false
		}
	})
	rig.outlast(t)
	if kept := len(keptReports(rig.keeper)); kept != reportsRaisedAtOnce+1 {
		t.Errorf("%d reports are kept after a stop of %s, want the %d made during it and one listener_ready", kept, longStop, reportsRaisedAtOnce)
	}
	if !rig.attempted(during.team, "ses_a") {
		t.Error("the attempt of a report that is kept was cleared")
	}
	server.Start(t)
	testwait.Until(t, "the subscriber to be connected again", func() (bool, bool) { return subscriber.IsConnected(), subscriber.IsConnected() })
	if err := subscriber.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the subscription after the stop: %v", err)
	}
	rig.nextPass(t)
	awaitNothingUnsent(t, rig.keeper)

	marker := lanes + "marker"
	if err := rig.client.Conn.Publish(marker, nil); err != nil {
		t.Fatalf("publish the marker: %v", err)
	}
	var heard []contracts.Envelope
	for {
		frame := testwait.Receive(t, "the exceptions of role lanes through the marker", frames)
		if frame.Subject == marker {
			break
		}
		var exception contracts.Envelope
		if err := json.Unmarshal(frame.Data, &exception); err != nil {
			t.Fatalf("decode an exception on %s: %v", frame.Subject, err)
		}
		heard = append(heard, exception)
	}

	requireDropped(t, rig.keeper, map[string]int64{})
	for when, raised := range map[string]raisedReports{"before": before, "during": during} {
		for _, row := range []struct {
			name string
			got  []contracts.Envelope
			want int
		}{
			{"a delivery exception of a team topic is stored", exceptionsOf(t, raised.team, storedExceptions(t, rig.client, raised.team.Topic)), 1},
			{"two reports of one message are stored as two", exceptionsOf(t, raised.twice, storedExceptions(t, rig.client, raised.twice.Topic)), 2},
			{"a delivery exception of a role lane reaches its subscriber", exceptionsOf(t, raised.lane, heard), 1},
			{"a refusal exception reaches its subscriber", exceptionsOf(t, raised.refusal, heard), 1},
		} {
			t.Run(row.name+", made "+when+" the stop", func(t *testing.T) {
				if len(row.got) != row.want {
					t.Fatalf("%d exceptions of the message are there, want %d: %v", len(row.got), row.want, row.got)
				}
			})
		}
		t.Run("a wake is stored, made "+when+" the stop", func(t *testing.T) {
			requireOneWakeOnEachSubject(t, "the wake", storedWakeCopies(t, rig.client, wakeKindRole, raised.wake),
				wakeRaised{kind: wakeKindRole, name: raised.wake, key: "legion.wake.", keyPrefix: true}, wakeRowProjectSubject)
		})
		t.Run("an agent's wake is stored, made "+when+" the stop", func(t *testing.T) {
			requireOneWakeOnEachSubject(t, "the agent's wake", storedWakeCopies(t, rig.client, wakeKindAgent, raised.agent),
				wakeRaised{kind: wakeKindAgent, name: raised.agent, key: agentWakeID(raised.agent, bus.MsgIDKey(raised.team))}, wakeRowProjectSubject)
		})
	}
	t.Run("one listener_ready waits through the stop", func(t *testing.T) {
		if stored := storedWakeCopies(t, rig.client, wakeKindReady, "")[bus.LegionWakeTopic]; len(stored) != 2 {
			t.Fatalf("%d listener_ready reports are stored, want the one of the start and one of the stop: %v", len(stored), stored)
		}
	})
}

func TestAListenerProcessKeepsItsReportsThroughALongStopOfNATS(t *testing.T) {
	t.Parallel()
	url := testnats.URL(t)
	reader := setupPublishTestClientOn(t, url)
	hold := testnats.StartReplyHold(t, url)
	listener := startListenerProcess(t, fastHealthHeldWindowsListenerBinary(t), hold.URL(), "reports-long-stop")
	listener.waitHealthy(t)
	output := func() string {
		text := listener.Output.String()
		select {
		case <-listener.Exited:
			t.Fatalf("the listener ended during the stop of NATS; its log:\n%s", text)
		default:
		}
		return text
	}
	recorded := func(kind, attr, value string) func() (string, bool) {
		return func() (string, bool) { text := output(); return text, storedWakeRecorded(text, kind, attr, value) }
	}
	testwait.Until(t, "the listener's first report to be stored", recorded(wakeKindReady, "role", ""))

	role := legionclaim.RoleToken(wakeRowProject, "ACME-1", "reviewer")
	held := hold.Hold(bus.LegionWakeTopic)
	status, body := callListener(t, listener.port, http.MethodPost, "/v1/messages/publish", fmt.Sprintf(`{"topic":%q,"message":"is anyone there?"}`, contracts.RoleTopicPrefix+role))
	if status != http.StatusNotFound {
		t.Fatalf("the publish to %s, which no session holds: status %d, body %s; want 404", role, status, body)
	}
	testwait.Receive(t, "the answer to the wake's first copy to be withheld", held.Withheld())
	hold.Cut()
	const outageProbes = 30
	testwait.Until(t, "the stop to have lasted for thirty probes", func() (int, bool) {
		probes := strings.Count(output(), `"msg":"self-health probe failed"`)
		return probes, probes >= outageProbes
	})
	if copies := storedWakeCopies(t, reader, wakeKindRole, role); len(copies[wakeRowProjectSubject]) != 0 {
		t.Fatalf("the stream holds %v during the stop, want no copy on %s", copies, wakeRowProjectSubject)
	}
	hold.Restore()
	testwait.Until(t, "the kept wake to be stored by the same process", recorded(wakeKindRole, "role", role))
	if copies := storedWakeCopies(t, reader, wakeKindRole, role); len(copies[bus.LegionWakeTopic]) != 1 || len(copies[wakeRowProjectSubject]) != 1 {
		t.Fatalf("the stream holds the role wake %v after the stop, want one copy on each of its two subjects", copies)
	}
	listener.Terminate(t)
	listener.WaitExit(t, "its stop after the outage")
	if text := listener.Output.String(); strings.Contains(text, wakeReportLostLine) || strings.Contains(text, exceptionPublishFailedLine) {
		t.Fatalf("the listener gave up a report, although NATS was back; its log:\n%s", text)
	}
}

func TestAReportStoredWhileItsAnswerWasLostIsStoredOnce(t *testing.T) {
	t.Parallel()
	const role = "legion-" + wakeRowProject + "-" + wakeRowProject + "-1-answered"
	item := listenerTestEnvelope("notifications.team.answer-lost", "answer-lost")
	for _, row := range []struct {
		name, lane string
		raise      func(rig *keptRig)
		stored     func(t *testing.T, client *bus.Client) int
	}{
		{
			"a delivery exception", bus.ExceptionTopicPrefix + item.Topic,
			func(rig *keptRig) { rig.refuseFanout(item, "ses_a") },
			func(t *testing.T, client *bus.Client) int { return len(storedExceptions(t, client, item.Topic)) },
		},
		{
			"a wake", bus.LegionWakeTopic,
			func(rig *keptRig) { reportRoleWake(rig.deps, rig.cfg.logger, role, false) },
			func(t *testing.T, client *bus.Client) int {
				return len(storedWakeCopies(t, client, wakeKindRole, role)[bus.LegionWakeTopic])
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			_, url := testnats.Start(t)
			owner := setupPublishTestClientOn(t, url)
			hold := testnats.StartReplyHold(t, url)
			rig := newKeptRig(t, setupPublishTestClientOn(t, hold.URL()))
			held := hold.Hold(row.lane)
			go row.raise(rig)
			testwait.Receive(t, "the report's answer to be withheld", held.Withheld())
			hold.Cut()
			rig.awaitKept(t, 1)
			if stored := row.stored(t, owner); stored != 1 {
				t.Fatalf("the stream holds %d copies of the report whose answer was lost, want 1", stored)
			}
			rig.outlast(t)
			hold.Restore()
			rig.nextPass(t)
			awaitNothingUnsent(t, rig.keeper)
			if stored := row.stored(t, owner); stored != 1 {
				t.Fatalf("the stream holds %d copies of the report after it was sent again, want 1", stored)
			}
			requireDropped(t, rig.keeper, map[string]int64{})
		})
	}
}

func TestAReportNATSRefusesIsDroppedWithALineThatNamesIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		kept     bool
		attempts float64
	}{
		{"at its first try", false, 1},
		{"at the try after a loss of NATS", true, 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			item := listenerTestEnvelope("notifications.team.refused", "refused")
			lane := bus.ExceptionTopicPrefix + item.Topic
			seed, public := testnats.User(t)
			url := testnats.StartNkeyDenied(t, public, lane)
			owner := setupPublishTestClientOn(t, url)
			hold := testnats.StartReplyHold(t, url)
			client, err := bus.Connect([]string{hold.URL()}, heldClient(t, bus.WithEnvironment(testnats.SeedOnly(seed)))...)
			if err != nil {
				t.Fatalf("connect the listener's client: %v", err)
			}
			t.Cleanup(func() { bustest.Close(t, client) })
			rig := newKeptRig(t, client)
			if row.kept {
				hold.Cut()
				go rig.refuseFanout(item, "ses_a")
				rig.awaitKept(t, 1)
				if !rig.attempted(item, "ses_a") {
					t.Error("the attempt of a report that is kept was cleared")
				}
				hold.Restore()
				rig.nextPass(t)
			} else {
				testwait.Returns(t, "the refused report's try to end", func() { rig.refuseFanout(item, "ses_a") })
			}
			awaitNothingUnsent(t, rig.keeper)
			lines := linesIn(rig.logs.String(), exceptionPublishFailedLine, nil)
			if len(lines) != 1 {
				t.Fatalf("%d lines name the refused report, want 1", len(lines))
			}
			if line := lines[0]; line["level"] != "ERROR" || line["cause"] != reportDroppedRefused || line["attempts"] != row.attempts || line["report_topic"] != lane ||
				line["event_id"] != item.EventID || !strings.HasPrefix(fmt.Sprint(line["dedupe_key"]), "envoy.exception.") {
				t.Errorf("the refused report's line is %v, want an ERROR that names %s and its key, refused after %v attempts", line, lane, row.attempts)
			}
			if rig.attempted(item, "ses_a") {
				t.Error("the attempt of the dropped report was not cleared")
			}
			if stored := storedExceptions(t, owner, item.Topic); len(stored) != 0 {
				t.Errorf("the stream holds %v, want nothing of the refused report", stored)
			}
			requireDropped(t, rig.keeper, map[string]int64{reportKindDelivery + "/" + reportDroppedRefused: 1})
		})
	}
}

func TestAWakePastTheFirstTriesAtOnceIsStoredOnceNATSAnswers(t *testing.T) {
	t.Parallel()
	server, url := testnats.Start(t)
	client := setupPublishTestClientOn(t, url)
	rig := newKeptRig(t, client)
	server.Stop(t)
	const raised = wakeReportsInFlight + 1
	for i := range raised {
		reportRoleWake(rig.deps, rig.cfg.logger, fmt.Sprintf("legion-%s-%s-%d-tester", wakeRowProject, wakeRowProject, i+1), false)
	}
	if tries, kept := len(rig.deps.wakes.slots), len(keptReports(rig.keeper)); tries != wakeReportsInFlight || kept != 1 {
		t.Fatalf("%d first tries run and %d reports are kept, want %d and the one past them", tries, kept, wakeReportsInFlight)
	}
	server.Start(t)
	rig.runClockUntil(t, "every wake to be stored or dropped", func() bool { return len(rig.unsent()) == 0 })
	stored := map[string]int{}
	for _, copy := range storedWakeReports(t, client) {
		if copy.subject == bus.LegionWakeTopic {
			stored[copy.report.Role]++
		}
	}
	if len(stored) != raised || slices.Max(slices.Collect(maps.Values(stored))) != 1 {
		t.Fatalf("the stream holds the wakes of %d roles, %v, want one of each of the %d", len(stored), stored, raised)
	}
	requireDropped(t, rig.keeper, map[string]int64{})
}

func TestAFullKeeperNamesWhatItDropsAndClearsItsAttempt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		bound func(keeper *reportKeeper)
	}{
		{"full in number", func(keeper *reportKeeper) { keeper.most = 1 }},
		{"full in bytes", func(keeper *reportKeeper) { keeper.mostBytes = keeper.bytes + keeper.bytes/2 }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			server, url := testnats.Start(t)
			rig := newKeptRig(t, setupPublishTestClientOn(t, url))
			first, second := listenerTestEnvelope("notifications.team.full", "full-first"), listenerTestEnvelope("notifications.team.full", "full-second")
			first.Payload, second.Payload = strings.Repeat("p", 1<<10), strings.Repeat("p", 1<<10)
			server.Stop(t)
			go rig.refuseFanout(first, "ses_a")
			rig.awaitKept(t, 1)
			rig.keeper.mu.Lock()
			row.bound(rig.keeper)
			rig.keeper.mu.Unlock()
			go rig.refuseFanout(second, "ses_a")
			rig.runClockUntil(t, "the second report to be dropped", func() bool {
				return len(linesIn(rig.logs.String(), exceptionPublishFailedLine, map[string]any{"cause": reportDroppedFull})) == 1
			})
			if line := linesIn(rig.logs.String(), exceptionPublishFailedLine, nil)[0]; line["event_id"] != second.EventID || line["report_topic"] != bus.ExceptionTopicPrefix+second.Topic {
				t.Errorf("the line of the dropped report is %v, want one that names the second, of event %s", line, second.EventID)
			}
			testwait.Until(t, "the dropped report's attempt to be cleared", func() (bool, bool) { seen := rig.attempted(second, "ses_a"); return seen, !seen })
			if !rig.attempted(first, "ses_a") {
				t.Error("the attempt of the report that is kept was cleared")
			}
			requireDropped(t, rig.keeper, map[string]int64{reportKindDelivery + "/" + reportDroppedFull: 1})

			server.Start(t)
			rig.nextPass(t)
			awaitNothingUnsent(t, rig.keeper)
			if stored := storedExceptions(t, rig.client, first.Topic); len(stored) != 1 || stored[0].SourceEventID != first.EventID {
				t.Errorf("the stream holds %v, want the first report alone", stored)
			}
			rig.keeper.mu.Lock()
			defer rig.keeper.mu.Unlock()
			if rig.keeper.kept != 0 || rig.keeper.bytes != 0 {
				t.Errorf("the empty keeper counts %d reports of %d bytes", rig.keeper.kept, rig.keeper.bytes)
			}
		})
	}
}

func TestTheKeepersBytesHoldTheKeysOfItsWakes(t *testing.T) {
	t.Parallel()
	server, url := testnats.Start(t)
	rig := newKeptRig(t, setupPublishTestClientOn(t, url))
	const wakes, keyBytes, most = 12, 8 << 10, 64 << 10
	rig.keeper.mostBytes = most
	server.Stop(t)
	for n := range wakes {
		item := listenerTestEnvelope("notifications.team.long-key", "long-key")
		item.DedupeKey = strings.Repeat("k", keyBytes) + strconv.Itoa(n)
		reportAgentWake(rig.deps, rig.cfg.logger, "ses_long_key", bus.MsgIDKey(item), legionEntryRead{})
	}
	rig.runClockUntil(t, "every wake to be kept or dropped", func() bool {
		return len(keptReports(rig.keeper)) == len(rig.unsent())
	})
	held := 0
	for _, report := range keptReports(rig.keeper) {
		held += len(report.key)
	}
	if held == 0 || held > most {
		t.Errorf("the keeper holds keys of %d bytes, want some and at most the %d it may hold in all", held, most)
	}
	dropped := wakes - len(keptReports(rig.keeper))
	if lines := linesIn(rig.logs.String(), wakeReportLostLine, map[string]any{"cause": reportDroppedFull, "level": "ERROR"}); len(lines) != dropped {
		t.Errorf("%d ERROR lines name a wake for which there was no room, want %d", len(lines), dropped)
	}
	requireDropped(t, rig.keeper, map[string]int64{wakeKindAgent + "/" + reportDroppedFull: int64(dropped)})
}

func TestADropClearsTheAttemptOfItsOwnReportAlone(t *testing.T) {
	t.Parallel()
	first, second := listenerTestEnvelope("notifications.team.refused", "clears-first"), listenerTestEnvelope("notifications.team.taken", "clears-second")
	second.DedupeKey = first.DedupeKey
	seed, public := testnats.User(t)
	url := testnats.StartNkeyDenied(t, public, bus.ExceptionTopicPrefix+first.Topic)
	owner := setupPublishTestClientOn(t, url)
	hold := testnats.StartReplyHold(t, url)
	client, err := bus.Connect([]string{hold.URL()}, heldClient(t, bus.WithEnvironment(testnats.SeedOnly(seed)))...)
	if err != nil {
		t.Fatalf("connect the listener's client: %v", err)
	}
	t.Cleanup(func() { bustest.Close(t, client) })
	rig := newKeptRig(t, client)
	hold.Cut()
	go rig.refuseFanout(first, "ses_a")
	rig.awaitKept(t, 1)
	hold.Restore()
	testwait.Until(t, "the client to be connected again", func() (bool, bool) { return client.Connected(), client.Connected() })
	testwait.Returns(t, "the later report's try to end", func() { rig.refuseFanout(second, "ses_a") })
	if stored := storedExceptions(t, owner, second.Topic); len(stored) != 1 || len(rig.unsent()) != 1 {
		t.Fatalf("%d later reports are stored and %d reports wait, want the later one stored and the first one waiting", len(stored), len(rig.unsent()))
	}
	rig.nextPass(t)
	awaitNothingUnsent(t, rig.keeper)
	requireDropped(t, rig.keeper, map[string]int64{reportKindDelivery + "/" + reportDroppedRefused: 1})
	if !rig.attempted(second, "ses_a") {
		t.Error("the drop of a report cleared the attempt that a later message of the same key had recorded")
	}
}

func TestTheKeepersEndWaitsForTheEndOfEachReport(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		end  func(keeper *reportKeeper, report *listenerReport, ending <-chan struct{})
	}{
		{"kept before the stop", func(keeper *reportKeeper, report *listenerReport, _ <-chan struct{}) {
			keeper.keep(report, errors.New("no answer"))
			keeper.stop(context.Background())
		}},
		{"made while the stop closes the keeper", func(keeper *reportKeeper, report *listenerReport, ending <-chan struct{}) {
			keeper.beforeEnd = func() {
				go keeper.send(context.Background(), report)
				<-ending
			}
			keeper.stop(context.Background())
		}},
		{"made after the stop", func(keeper *reportKeeper, report *listenerReport, ending <-chan struct{}) {
			keeper.stop(context.Background())
			go keeper.send(context.Background(), report)
			<-ending
			keeper.await(context.Background())
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			testwait.Bubble(t, func(t testing.TB) {
				keeper := newTestReportKeeper(t, clock.Real())
				ending, release, ended := make(chan struct{}), make(chan struct{}), make(chan struct{})
				report := &listenerReport{
					kind: reportKindDelivery, key: id.New(), logger: logging.NewWithWriter("test", io.Discard),
					send: func(context.Context) error { return bus.ErrPublishDenied },
					lost: func() { close(ending); <-release },
				}
				go func() {
					defer close(ended)
					row.end(keeper, report, ending)
				}()
				testwait.Receive(t, "the refused report's end to begin", ending)
				testwait.Idle(t, time.Second, "the keeper's end, which waits for the report's")
				select {
				case <-ended:
					t.Fatal("the keeper ended while a report's end still ran, so the listener could exit before its line was written")
				default:
				}
				close(release)
				testwait.Receive(t, "the keeper's end", ended)
			})
		})
	}
}

type reportsAtTheLastDrain struct {
	kvCache
	stop func()
}

func (c reportsAtTheLastDrain) StopWatch() { c.stop() }

func TestTheListenersStopWaitsForAReportMadeAfterItsKeeperStopped(t *testing.T) {
	t.Parallel()
	rig := newKeptRig(t, setupPublishTestClientOn(t, testnats.URL(t)))
	ending, release, stopped := make(chan struct{}), make(chan struct{}), make(chan struct{})
	report := &listenerReport{
		kind: reportKindDelivery, key: id.New(), logger: rig.cfg.logger,
		send: func(context.Context) error { return bus.ErrPublishDenied },
		lost: func() { close(ending); <-release },
	}
	late := reportsAtTheLastDrain{stop: func() {
		go rig.keeper.send(context.Background(), report)
		<-ending
	}}
	go func() {
		defer close(stopped)
		stopListener(rig.cfg.logger, listenerParts{
			server: &http.Server{}, client: rig.client, lane: roleLane{forwards: newRoleForwarder(rig.cfg)}, reports: rig.keeper,
			handovers: newRoleKeepGuards(), caches: []listenerCache{{cache: late}},
		}, listenerLoops{})
	}()
	testwait.Receive(t, "the late report's end to begin", ending)
	testwait.Until(t, "the listener's client to be drained", func() (bool, bool) { return rig.client.Connection().IsClosed(), rig.client.Connection().IsClosed() })
	select {
	case <-stopped:
		t.Fatal("the listener's stop ended while a report's end still ran")
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	testwait.Receive(t, "the listener's stop", stopped)
}

func TestAKeptReportHoldsOnlyItsOwnText(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		untried bool
		kept    int
	}{
		{"after a first try that failed", false, 4},
		{"queued with no try, since each first try is taken", true, 3},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			server, url := testnats.Start(t)
			rig := newKeptRig(t, setupPublishTestClientOn(t, url))
			server.Stop(t)
			originals := map[string]weak.Pointer[byte]{}
			cut := func(what, text string) string {
				original := strings.Repeat(" ", 1<<20) + text
				originals[what] = weak.Make(unsafe.StringData(original))
				return strings.TrimSpace(original)
			}
			entry := &legionagents.Entry{LegionProject: cut("an agent entry's project", wakeRowProject)}
			read := weak.Make(entry)
			key := bus.MsgIDKey(listenerTestEnvelope("notifications.team.cut", "cut"))
			for range wakeReportsInFlight {
				if row.untried {
					rig.deps.wakes.slots <- struct{}{}
				}
			}
			reportAgentWake(rig.deps, rig.cfg.logger, cut("an agent wake's session", "ses_cut"), key, legionEntryRead{made: true, entry: entry})
			reportAgentWake(rig.deps, rig.cfg.logger, cut("the session of an agent wake whose entry is not read", "ses_cut_unread"), key, legionEntryRead{})
			reportRoleWake(rig.deps, rig.cfg.logger, cut("a role wake's role", "legion-"+wakeRowProject+"-"+wakeRowProject+"-1-tester"), false)
			entry = nil
			if !row.untried {
				item := listenerTestEnvelope(cut("an exception's topic", "notifications.team.cut"), "cut")
				item.EventID = cut("an exception's event id", item.EventID)
				publishRefusalException(rig.cfg, item, roles.Resolution{State: roles.Unclaimed})
				rig.runClockUntil(t, "each report to be kept", func() bool { return len(keptReports(rig.keeper)) == row.kept })
			}
			runtime.GC()
			for what, original := range originals {
				if original.Value() != nil {
					t.Errorf("a kept report holds the whole text that %s was cut from", what)
				}
			}
			if read.Value() != nil {
				t.Error("a kept report holds the agent entry whose project it already took")
			}
			kept := keptReports(rig.keeper)
			if len(kept) != row.kept || slices.ContainsFunc(kept, func(report *listenerReport) bool { return (report.tries == 0) != row.untried }) {
				t.Errorf("%d reports are kept, want %d, each with no try: %t", len(kept), row.kept, row.untried)
			}
		})
	}
}

func TestTheListenersEndNamesTheReportsItHasNotSent(t *testing.T) {
	t.Parallel()
	server, url := testnats.Start(t)
	rig := newKeptRig(t, setupPublishTestClientOn(t, url))
	kept, late := listenerTestEnvelope("notifications.team.ended", "ended-kept"), listenerTestEnvelope("notifications.team.ended", "ended-late")
	server.Stop(t)
	go rig.refuseFanout(kept, "ses_a")
	rig.awaitKept(t, 1)
	const role = "legion-" + wakeRowProject + "-" + wakeRowProject + "-1-ended"
	reportRoleWake(rig.deps, rig.cfg.logger, role, false)

	rig.keeper.stop(endedContext())
	for _, row := range []struct {
		name, line string
		where      map[string]any
	}{
		{"the kept exception", exceptionPublishFailedLine, map[string]any{"event_id": kept.EventID, "report_topic": bus.ExceptionTopicPrefix + kept.Topic}},
		{"the wake whose first try had no answer", wakeReportLostLine, map[string]any{"role": role, "report_topic": bus.LegionWakeTopic, "error": errFirstTryUnended.Error()}},
	} {
		row.where["cause"] = reportDroppedStopped
		if lines := linesIn(rig.logs.String(), row.line, row.where); len(lines) != 1 || lines[0]["dedupe_key"] == "" {
			t.Errorf("%s has %d lines that name it at the end, want 1", row.name, len(lines))
		}
	}
	if rig.attempted(kept, "ses_a") {
		t.Error("the attempt of a report left at the end was not cleared")
	}

	go rig.refuseFanout(late, "ses_a")
	rig.runClockUntil(t, "a report made after the end to be named", func() bool {
		return len(linesIn(rig.logs.String(), exceptionPublishFailedLine, map[string]any{"event_id": late.EventID, "cause": reportDroppedStopped})) == 1
	})
	requireDropped(t, rig.keeper, map[string]int64{reportKindDelivery + "/" + reportDroppedStopped: 2, wakeKindRole + "/" + reportDroppedStopped: 1})
}

func TestTheListenersStopSendsWhatIsKeptBeforeItsClientDrains(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	owner := setupPublishTestClientOn(t, url)
	hold := testnats.StartReplyHold(t, url)
	rig := newKeptRig(t, setupPublishTestClientOn(t, hold.URL()))
	item := listenerTestEnvelope("notifications.team.stopped", "stopped")
	hold.Cut()
	go rig.refuseFanout(item, "ses_a")
	rig.awaitKept(t, 1)
	hold.Restore()
	testwait.Until(t, "the client to be connected again", func() (bool, bool) { return rig.client.Connected(), rig.client.Connected() })

	stopListener(rig.cfg.logger, listenerParts{
		server: &http.Server{}, client: rig.client, lane: roleLane{forwards: newRoleForwarder(rig.cfg)}, reports: rig.keeper, handovers: newRoleKeepGuards(),
	}, listenerLoops{})
	if stored := exceptionsOf(t, item, storedExceptions(t, owner, item.Topic)); len(stored) != 1 {
		t.Errorf("the stream holds %d copies of the kept report after the stop, want 1", len(stored))
	}
	requireDropped(t, rig.keeper, map[string]int64{})
}

func TestAReportThatKeepsFailingHoldsBackNoOther(t *testing.T) {
	t.Parallel()
	fake := &pausingClock{Fake: clocktest.New(time.Unix(0, 0))}
	keeper := newTestReportKeeper(t, fake)
	var mu sync.Mutex
	var tried []string
	up := false
	keep := func(name string, core, broken bool) {
		report := &listenerReport{kind: reportKindDelivery, key: name, core: core, logger: logging.NewWithWriter("test", io.Discard), send: func(context.Context) error {
			mu.Lock()
			defer mu.Unlock()
			if !up || broken {
				tried = append(tried, name+" failed")
				return errors.New("no answer")
			}
			tried = append(tried, name)
			return nil
		}}
		if !keeper.send(t.Context(), report) {
			t.Fatalf("the report %s is not kept", name)
		}
	}
	keep("broken", false, true)
	keep("stored", false, false)
	keep("role", true, false)
	mu.Lock()
	up, tried = true, nil
	mu.Unlock()
	for _, want := range []string{"broken failed, role", "stored, broken failed"} {
		fake.Set(testwait.Until(t, "the keeper to wait for its next pass", fake.pausing))
		testwait.Until(t, "the pass to try "+want, func() (string, bool) {
			mu.Lock()
			defer mu.Unlock()
			got := strings.Join(tried, ", ")
			return got, got == want
		})
		testwait.Until(t, "the pass to end", fake.pausing)
		mu.Lock()
		tried = nil
		mu.Unlock()
	}
}

func TestTheKeeperWaitsLongerAfterEachPassUpToItsCap(t *testing.T) {
	t.Parallel()
	fake := &pausingClock{Fake: clocktest.New(time.Unix(0, 0))}
	keeper := newTestReportKeeper(t, fake)
	report := &listenerReport{kind: reportKindDelivery, key: id.New(), logger: logging.NewWithWriter("test", io.Discard), send: func(context.Context) error { return errors.New("no answer") }}
	keeper.send(t.Context(), report)
	for _, want := range []time.Duration{250 * time.Millisecond, 500 * time.Millisecond, time.Second, 2 * time.Second, 4 * time.Second, 8 * time.Second, 15 * time.Second, 15 * time.Second} {
		at := testwait.Until(t, "the keeper to wait for its next pass", func() (time.Time, bool) {
			at, pausing := fake.pausing()
			return at, pausing && at.After(fake.Now())
		})
		if wait := at.Sub(fake.Now()); wait != want {
			t.Fatalf("the keeper waits %s before its next pass, want %s", wait, want)
		}
		fake.Set(at)
	}
}
