package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"
	"weak"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cmdtest"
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
	"github.com/sjawhar/envoy/listenerwire"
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
	if client.UsesCoreTransport(exception.Topic) {
		return client.Publish(exception)
	}
	ctx, cancel := context.WithTimeout(context.Background(), bus.PublishBound)
	defer cancel()
	return storeException(ctx, clock.Real(), client, exception)
}

func publishWakeReport(keeper *reportKeeper, client *bus.Client, logger *logging.Logger, report wakeReport, key string, project wakeProject) {
	if wake, ok := (wakeStore{}).newWakeReport(keeper, client, logger, report, key, func(context.Context) wakeProject { return project }); ok {
		keeper.send(keeper.lifetime, wake)
	}
}

func keptReports(keeper *reportKeeper) []*listenerReport {
	return keeper.inTurn(func(report *listenerReport) bool { return report.kept })
}

func awaitNothingUnsent(t testing.TB, keeper *reportKeeper) {
	t.Helper()
	testwait.Until(t, "every report to be sent or dropped", func() (int, bool) {
		return len(keeper.inTurn(func(*listenerReport) bool { return true })), keeper.unsent.none()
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
	client  *bus.Client
	clock   *pausingClock
	keeper  *reportKeeper
	cfg     listenerDeliveryHandlerConfig
	deps    *listenerDeps
	logs    *lockedBuffer
	server  *http.Server
	records *censusRecords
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
	return &keptRig{
		client: client,
		clock:  fake,
		keeper: keeper,
		cfg:    listenerDeliveryHandlerConfig{client: client, logger: logging.NewWithWriter("test", logs, logging.WithLevel(slog.LevelDebug)), reports: keeper, ledger: dedupe.NewMemory(deliveryHandlingLimit + ledgerTakeoverMargin)},
		deps:   &listenerDeps{client: client, wakes: newWakeReporter(keeper, client)},
		logs:   logs,
	}
}

func (r *keptRig) refuseFanout(item contracts.Envelope, sessionID string) dedupe.Attempt {
	attempt, err := r.cfg.ledger.Attempt(bus.MsgIDKey(item).String(), sessionID)
	if err != nil || attempt.Verdict != dedupe.Proceed {
		panic(fmt.Sprintf("the rig's delivery ledger answered %s (error %v) for %s to %s, want an attempt of the refusal's own", attempt.Verdict, err, item.EventID, sessionID))
	}
	refuseFanoutUnder(r.cfg, item, sessionID, attempt)
	return attempt
}

func refuseFanoutUnder(cfg listenerDeliveryHandlerConfig, item contracts.Envelope, sessionID string, attempt dedupe.Attempt) {
	applyDeliveryOutcome(cfg, item, deliveryOutcome{
		sessionID: sessionID, attempt: attempt, exceptionReason: "delivery_failed", fanoutRefusal: true,
		settle: settleKeep,
	})
}

func (r *keptRig) attempted(t *testing.T, item contracts.Envelope, sessionID string) bool {
	t.Helper()
	return ledgerAttempted(t, r.cfg, bus.MsgIDKey(item).String(), sessionID)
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

	startListenerReadyReports(ready, rig.deps.wakes, rig.cfg.logger, listenerReadyInterval)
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
	if !rig.attempted(t, during.team, "ses_a") {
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
				wakeRaised{kind: wakeKindRole, name: raised.wake}, wakeRowProjectSubject)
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
	item, github := logTextMessage("notifications.team.answer-lost"), logTextMessage("notifications.github.example.answer-lost.push")
	for _, row := range []struct {
		name, lane string
		added      string
		line       string
		raise      func(rig *keptRig)
		stored     func(t *testing.T, client *bus.Client) int
	}{
		{
			"a delivery exception", bus.ExceptionTopicPrefix + item.Topic, "", keptExceptionPublishedLine,
			func(rig *keptRig) { rig.refuseFanout(item, "ses_a") },
			func(t *testing.T, client *bus.Client) int { return len(storedExceptions(t, client, item.Topic)) },
		},
		{
			"a delivery exception whose subject a newer build's stream takes after the listener chose core NATS", bus.ExceptionTopicPrefix + github.Topic, bus.ExceptionTopicPrefix + "notifications.github.>", keptExceptionPublishedLine,
			func(rig *keptRig) { rig.refuseFanout(github, "ses_a") },
			func(t *testing.T, client *bus.Client) int { return len(storedExceptions(t, client, github.Topic)) },
		},
		{
			"a wake", bus.LegionWakeTopic, "", "legion wake report published",
			func(rig *keptRig) { reportRoleWake(rig.deps, rig.cfg.logger, role, false) },
			func(t *testing.T, client *bus.Client) int {
				return len(storedWakeCopies(t, client, wakeKindRole, role)[bus.LegionWakeTopic])
			},
		},
	} {
		for _, keyed := range []bool{false, true} {
			name := row.name
			if keyed {
				name += ", under a keyed message id"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				_, url := testnats.Start(t)
				owner := setupPublishTestClientOn(t, url)
				hold := testnats.StartReplyHold(t, url)
				rig := newKeptRig(t, retainedIdentityClient(t, hold.URL(), keyed))
				if row.added != "" {
					addStreamSubject(t, owner.JS(), row.added)
					if !rig.client.UsesCoreTransport(row.lane) {
						t.Fatalf("the listener has read the subject %s already; the row needs a report that starts on core NATS", row.added)
					}
				}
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
				if keyed {
					copied, err := owner.LastStoredMessage(t.Context(), row.lane)
					if err != nil {
						t.Fatal(err)
					}
					requireOpaqueProofID(t, copied)
				}
				requireDropped(t, rig.keeper, map[string]int64{})
				if lines := linesIn(rig.logs.String(), row.line, nil); len(lines) != 1 {
					t.Errorf("the log holds %d lines %q of the report that a later try stored, want 1", len(lines), row.line)
				}
				requireNoLogText(t, map[string]string{"own logger": rig.logs.String()})
			})
		}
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
				if !rig.attempted(t, item, "ses_a") {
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
			if rig.attempted(t, item, "ses_a") {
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
			testwait.Until(t, "the dropped report's attempt to be cleared", func() (bool, bool) { seen := rig.attempted(t, second, "ses_a"); return seen, !seen })
			if !rig.attempted(t, first, "ses_a") {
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

// A kept wake holds a hash for its key, so however long the sender's key is, the keeper has room for every wake.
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
	lost := func() int {
		return len(linesIn(rig.logs.String(), wakeReportLostLine, map[string]any{"cause": reportDroppedFull, "level": "ERROR"}))
	}
	rig.runClockUntil(t, "every wake to be kept, or named by the ERROR line of one for which there was no room", func() bool {
		return len(keptReports(rig.keeper))+lost() == wakes
	})
	held := 0
	for _, report := range keptReports(rig.keeper) {
		held += len(report.key)
	}
	if held == 0 || held > most {
		t.Errorf("the keeper holds keys of %d bytes, want some and at most the %d it may hold in all", held, most)
	}
	requireDropped(t, rig.keeper, map[string]int64{})
}

// A report that NATS refuses at a later try clears the delivery-ledger attempt it kept, and no other:
// clearLedgerAttempt clears at the revision that attempt wrote. Here a second pod of the machine,
// past the takeover age of the first pod's kept attempt, takes the pair over for a later message of
// the same key and keeps an attempt of its own for that message's refusal; the drop of the first
// pod's report leaves the second pod's attempt standing.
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
	state, err := openListenerState(t.Context(), owner.Conn, 1, listenerStateRequestWait)
	if err != nil {
		t.Fatalf("open the listener state bucket: %v", err)
	}
	pod := func(boot string, takeoverAfter time.Duration) *dedupe.KV {
		return dedupe.NewKV(func() bus.KeyValue { return state }, dedupe.KVConfig{Durable: bus.ListenerDurable("kept-drop"), Boot: boot, TakeoverAfter: takeoverAfter})
	}
	rig.cfg.ledger = pod("boot-pod-a", deliveryHandlingLimit+ledgerTakeoverMargin)
	taker := rig.cfg
	taker.ledger = pod("boot-pod-b", time.Millisecond)
	hold.Cut()
	go rig.refuseFanout(first, "ses_a")
	rig.awaitKept(t, 1)
	hold.Restore()
	testwait.Until(t, "the client to be connected again", func() (bool, bool) { return client.Connected(), client.Connected() })
	key := bus.MsgIDKey(second).String()
	taken := testwait.Until(t, "the second pod to take the first pod's kept attempt over", func() (dedupe.Attempt, bool) {
		attempt, err := taker.ledger.Attempt(key, "ses_a")
		if err != nil {
			t.Fatalf("the second pod's attempt of the pair: %v", err)
		}
		return attempt, attempt.Verdict == dedupe.Proceed
	})
	testwait.Returns(t, "the later report's try to end", func() { refuseFanoutUnder(taker, second, "ses_a", taken) })
	if stored := storedExceptions(t, owner, second.Topic); len(stored) != 1 || len(rig.unsent()) != 1 {
		t.Fatalf("%d later reports are stored and %d reports wait, want the later one stored and the first one waiting", len(stored), len(rig.unsent()))
	}
	rig.nextPass(t)
	awaitNothingUnsent(t, rig.keeper)
	requireDropped(t, rig.keeper, map[string]int64{reportKindDelivery + "/" + reportDroppedRefused: 1})
	if !ledgerAttempted(t, taker, key, "ses_a") {
		t.Error("the drop of a report cleared the attempt that another pod had taken the pair over with for a later message of the same key")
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
			keeper.await(context.Background(), newRoleForwarder(listenerDeliveryHandlerConfig{}))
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

func (r *keptRig) stopListener(forwards *roleForwarder, handovers *roleKeepGuards, atTheLastDrain func()) (stopped <-chan struct{}) {
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		stopListener(r.cfg.logger, r.parts(forwards, handovers, atTheLastDrain), listenerLoops{receiver: &durableReceiver{}})
	}()
	return ended
}

func (r *keptRig) parts(forwards *roleForwarder, handovers *roleKeepGuards, atTheLastDrain func()) listenerParts {
	return listenerParts{
		server: cmp.Or(r.server, &http.Server{}), client: r.client, lane: roleLane{forwards: forwards}, reports: r.keeper,
		handovers: handovers, caches: []listenerCache{{cache: reportsAtTheLastDrain{stop: atTheLastDrain}}},
		clock: r.clock, records: r.records,
	}
}

func (r *keptRig) requireStopWaits(t *testing.T, stopped <-chan struct{}, while string) {
	t.Helper()
	testwait.Until(t, "the listener's client to be closed", func() (bool, bool) { return r.client.Connection().IsClosed(), r.client.Connection().IsClosed() })
	select {
	case <-stopped:
		t.Errorf("the listener's stop ended while %s", while)
	case <-time.After(100 * time.Millisecond):
	}
}

func (r *keptRig) requireNamedAtTheStop(t *testing.T, items ...contracts.Envelope) {
	t.Helper()
	awaitNothingUnsent(t, r.keeper)
	for _, item := range items {
		if lines := linesIn(r.logs.String(), exceptionPublishFailedLine, map[string]any{"event_id": item.EventID, "cause": reportDroppedStopped}); len(lines) != 1 {
			t.Errorf("%d lines name the report of %s, want 1", len(lines), item.DedupeKey)
		}
	}
}

type reportsAtTheLastDrain struct {
	kvCache
	stop func()
}

func (c reportsAtTheLastDrain) StopWatch() { c.stop() }

type lineHook func()

func (hook lineHook) Write(line []byte) (int, error) {
	hook()
	return len(line), nil
}

type lineOf struct {
	text string
	hook func()
}

func (l lineOf) Write(line []byte) (int, error) {
	if bytes.Contains(line, []byte(l.text)) {
		l.hook()
	}
	return len(line), nil
}

func TestTheListenersStopWaitsForADeliveryItsDrainDidNot(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		kept, ends bool
	}{
		{name: "nothing is kept"},
		{name: "a report is kept, and trying it takes the stop's first 10 s", kept: true},
		{name: "a report is kept, and the delivery outlasts the drain's 13 s too", kept: true, ends: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			server, url := testnats.Start(t)
			rig := newKeptRig(t, setupPublishTestClientOn(t, url))
			began, first, between, second, over := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
			a, b := listenerTestEnvelope("notifications.team.late", "late-first"), listenerTestEnvelope("notifications.team.late", "late-second")
			cfg := rig.cfg
			cfg.deferredUnplaceable, cfg.roleKeepDrains, cfg.followedWakes = newUnplaceableDeferrals(0), newRoleKeepGuards(), &followedWakeMemo{}
			cfg.logger = logging.NewWithWriter("test", lineHook(func() {
				close(began)
				<-first
				rig.refuseFanout(a, "ses_a")
				close(between)
				<-second
				rig.refuseFanout(b, "ses_a")
				close(over)
			}))
			deliver := coreNATSDeliveryHandler(cfg)
			if _, err := rig.client.SubscribeCore("notifications.role.late", deliver); err != nil {
				t.Fatal(err)
			}
			if err := rig.client.Connection().Publish("notifications.role.late", []byte("no envelope")); err != nil {
				t.Fatal(err)
			}
			testwait.Receive(t, "the delivery to begin", began)
			server.Stop(t)
			testwait.Until(t, "the listener's client to reconnect", func() (bool, bool) {
				return rig.client.Connection().IsReconnecting(), rig.client.Connection().IsReconnecting()
			})
			named := []contracts.Envelope{a, b}
			if row.kept {
				kept := listenerTestEnvelope("notifications.team.kept", "kept")
				named = append(named, kept)
				go rig.refuseFanout(kept, "ses_a")
				rig.awaitKept(t, 1)
			}
			httpEnds := rig.clock.Now().Add(stopHTTPGrace)
			stopped := rig.stopListener(newRoleForwarder(rig.cfg), newRoleKeepGuards(), func() {})
			if row.kept {
				rig.clock.AwaitArmedAt(t, "the end of the stop's first 10 s", httpEnds)
				rig.clock.Set(httpEnds)
			}
			rig.requireStopWaits(t, stopped, "a delivery ran that had raised no report")
			if row.ends {
				rig.clock.AwaitArmedAt(t, "the end of the drain's 13 s", httpEnds.Add(stopClientDrain))
				rig.clock.Set(httpEnds.Add(stopClientDrain))
				testwait.Receive(t, "the listener's stop", stopped)
				if lines := linesIn(rig.logs.String(), "a delivery, a request or a report of one still running at shutdown", nil); len(lines) != 1 {
					t.Errorf("%d lines say that the stop left a delivery running, want 1", len(lines))
				}
			}
			close(first)
			testwait.Receive(t, "the delivery's first report to end", between)
			if !row.ends {
				rig.requireStopWaits(t, stopped, "a delivery ran between two reports")
			}
			close(second)
			testwait.Receive(t, "the delivery's second report to end", over)
			testwait.Receive(t, "the listener's stop", stopped)
			rig.requireNamedAtTheStop(t, named...)
			deliver(&natsgo.Msg{Subject: "notifications.role.late", Data: []byte("no envelope")})
		})
	}
}

func TestAPassHoldsNoReportThatItIsDoneWith(t *testing.T) {
	t.Parallel()
	fake := &pausingClock{Fake: clocktest.New(time.Unix(0, 0))}
	keeper := newTestReportKeeper(t, fake)
	unanswered, reached, release := errors.New("no answer"), make(chan struct{}), make(chan struct{})
	defer close(release)
	kept := func(retried func()) weak.Pointer[listenerReport] {
		tried := false
		report := &listenerReport{kind: reportKindDelivery, key: id.New(), logger: logging.NewWithWriter("test", io.Discard), send: func(context.Context) error {
			if !tried {
				tried = true
				return unanswered
			}
			retried()
			return nil
		}}
		keeper.send(t.Context(), report)
		return weak.Make(report)
	}
	first := kept(func() {})
	kept(func() { close(reached); <-release })
	at := testwait.Until(t, "the keeper to wait for its next pass", func() (time.Time, bool) { return fake.pausing() })
	fake.Set(at)
	testwait.Receive(t, "the pass to reach its second report", reached)
	runtime.GC()
	if first.Value() != nil {
		t.Error("the pass still holds the report that NATS has taken, which no longer counts against the keeper's bytes")
	}
}

func TestTheListenersStopWaitsForAReportMadeAfterItsKeeperStopped(t *testing.T) {
	t.Parallel()
	rig := newKeptRig(t, setupPublishTestClientOn(t, testnats.URL(t)))
	ending, release := make(chan struct{}), make(chan struct{})
	report := &listenerReport{
		kind: reportKindDelivery, key: id.New(), logger: rig.cfg.logger,
		send: func(context.Context) error { return bus.ErrPublishDenied },
		lost: func() { close(ending); <-release },
	}
	stopped := rig.stopListener(newRoleForwarder(rig.cfg), newRoleKeepGuards(), func() {
		go rig.keeper.send(context.Background(), report)
		<-ending
	})
	rig.requireStopWaits(t, stopped, "a report's end still ran")
	close(release)
	testwait.Receive(t, "the listener's stop", stopped)
}

func TestTheListenersStopWaitsForARoleForwardThatALateDeliveryStarted(t *testing.T) {
	t.Parallel()
	rig := newKeptRig(t, setupPublishTestClientOn(t, testnats.URL(t)))
	item, started, release := listenerTestEnvelope("notifications.role.late", "late-forward"), make(chan struct{}), make(chan struct{})
	cfg := rig.cfg
	cfg.now = time.Now
	cfg.forwardRole = func(context.Context, string, contracts.Envelope, string, time.Duration, bus.Keep) (func() (bus.StoredAck, error), error) {
		close(started)
		return func() (bus.StoredAck, error) { <-release; return bus.StoredAck{}, errors.New("no answer") }, nil
	}
	forwards := newRoleForwarder(cfg)
	stopped := rig.stopListener(forwards, newRoleKeepGuards(), func() {
		forwards.enqueue(roleForward{item: item, sessionID: "ses_a", resolvedAt: cfg.now()})
		<-started
	})
	rig.requireStopWaits(t, stopped, "a role forward had no answer yet")
	close(release)
	testwait.Receive(t, "the listener's stop", stopped)
	rig.requireNamedAtTheStop(t, item)
}

func TestTheListenersStopWaitsForTheReportsARoleHandoverStillOwes(t *testing.T) {
	t.Parallel()
	server, url := testnats.Start(t)
	rig := newKeptRig(t, setupPublishTestClientOn(t, url))
	began, first, between, second := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
	a, b := listenerTestEnvelope("notifications.team.owed", "owed-first"), listenerTestEnvelope("notifications.team.owed", "owed-second")
	handovers := newRoleKeepGuards()
	handovers.run(func(context.Context) {
		guard := &keptRoleGuard{}
		defer guard.letGo()
		guard.owe(func() {
			close(began)
			<-first
			rig.refuseFanout(a, "ses_a")
			close(between)
		})
		guard.owe(func() {
			<-second
			rig.refuseFanout(b, "ses_a")
		})
	})
	testwait.Receive(t, "the handover to owe its reports", began)
	server.Stop(t)
	testwait.Until(t, "the listener's client to reconnect", func() (bool, bool) {
		return rig.client.Connection().IsReconnecting(), rig.client.Connection().IsReconnecting()
	})
	httpEnds := rig.clock.Now().Add(stopHTTPGrace)
	stopped := rig.stopListener(newRoleForwarder(rig.cfg), handovers, func() {})
	rig.clock.AwaitArmedAt(t, "the end of the stop's first 10 s", httpEnds)
	rig.clock.Set(httpEnds)
	rig.requireStopWaits(t, stopped, "a handover owed two reports")
	close(first)
	testwait.Receive(t, "the handover's first report to end", between)
	rig.requireStopWaits(t, stopped, "a handover owed one more report")
	close(second)
	testwait.Receive(t, "the listener's stop", stopped)
	rig.requireNamedAtTheStop(t, a, b)
}

func TestTheListenersStopNamesALateReportThatOutlastsItsLastWait(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		answer error
	}{
		{"its try is answered later", nil},
		{"its try fails later", errors.New("no answer")},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newKeptRig(t, setupPublishTestClientOn(t, testnats.URL(t)))
			rig.records = newCensusRecords(rig.cfg.logger, "kept-reports", time.Now(), "kept-reports", time.Hour)
			item := listenerTestEnvelope(contracts.RoleTopicPrefix+"late-refusal", "late-refusal")
			report, ok := newExceptionReport(rig.cfg, reportKindRefusal, item, string(roles.Unclaimed), "", refusalExceptionBound, nil)
			if !ok {
				t.Fatal("the refusal gave no report")
			}
			answer, tried := make(chan struct{}), make(chan struct{})
			free := sync.OnceFunc(func() { close(answer) })
			t.Cleanup(free)
			report.send = func(context.Context) error { <-answer; return row.answer }
			ends := rig.clock.Now().Add(stopClientDrain)
			stopped := rig.stopListener(newRoleForwarder(rig.cfg), newRoleKeepGuards(), func() {
				rig.keeper.start(context.Background(), report, func() { close(tried) })
			})
			rig.requireStopWaits(t, stopped, "the late report's try had no answer yet")
			rig.clock.AwaitArmedAt(t, "the end of the drain's 13 s", ends)
			rig.clock.Set(ends)
			testwait.Receive(t, "the listener's stop", stopped)
			named := func(when string) {
				t.Helper()
				lines := linesIn(rig.logs.String(), exceptionPublishFailedLine, map[string]any{
					"kind": reportKindRefusal, "report_topic": bus.ExceptionTopicPrefix + item.Topic, "dedupe_key": report.key, "event_id": item.EventID,
					"cause": reportDroppedStopped, "attempts": float64(0), "error": firstTryUnended,
				})
				if len(lines) != 1 {
					t.Errorf("%s, %d lines name the late report, want 1", when, len(lines))
				}
				requireDropped(t, rig.keeper, map[string]int64{reportKindRefusal + "/" + reportDroppedStopped: 1})
				if !rig.keeper.unsent.none() {
					t.Errorf("%s, the keeper still counts a report that it has named", when)
				}
			}
			named("when the stop has ended")
			requireLineBeforeStoppingRecord(t, rig.logs.String(), exceptionPublishFailedLine)
			if lines := linesIn(rig.logs.String(), "a delivery, a request or a report of one still running at shutdown", nil); len(lines) != 1 {
				t.Errorf("%d lines say that the stop left something running, want 1", len(lines))
			}
			free()
			testwait.Receive(t, "the late report's try to end", tried)
			named("when its try has ended too")
		})
	}
}

func TestTheKeepersLastStepWaitsForTheLineOfAReportThatEnds(t *testing.T) {
	t.Parallel()
	keeper := newTestReportKeeper(t, clock.Real())
	writing, written, sent, left := make(chan struct{}), make(chan struct{}), make(chan struct{}), make(chan struct{})
	free := sync.OnceFunc(func() { close(written) })
	t.Cleanup(free)
	report := &listenerReport{
		kind: reportKindRefusal, key: id.New(), lostLine: exceptionPublishFailedLine,
		logger: logging.NewWithWriter("test", lineHook(func() { close(writing); <-written })),
		send:   func(context.Context) error { return bus.ErrPublishDenied },
	}
	go func() {
		defer close(sent)
		keeper.send(context.Background(), report)
	}()
	testwait.Receive(t, "the refused report's line to be written", writing)
	go func() {
		defer close(left)
		keeper.terminate()
	}()
	select {
	case <-left:
		t.Error("the keeper's last step ended before the line of a report that it no longer lists was written, so an exit loses it")
	case <-time.After(100 * time.Millisecond):
	}
	free()
	testwait.Receive(t, "the keeper's last step", left)
	testwait.Receive(t, "the refused report's end", sent)
	requireDropped(t, keeper, map[string]int64{reportKindRefusal + "/" + reportDroppedRefused: 1})
	if !keeper.unsent.none() {
		t.Error("the keeper still counts a report that has ended")
	}
}

const (
	exitBesideLateEnv     = "ENVOY_TEST_EXIT_BESIDE_A_LATE_REPORT"
	exitBesideLateNATSEnv = "ENVOY_TEST_EXIT_BESIDE_A_LATE_REPORT_NATS_URL"
	lateLineBegins        = "the late report's line begins"
)

var exitsBesideALateReport = []struct {
	name string
	exit func(rig *keptRig, open, late *listenerReport, begun <-chan struct{})
	want map[string]int
}{
	{"while its line is written", func(rig *keptRig, _, late *listenerReport, begun <-chan struct{}) {
		go rig.keeper.send(context.Background(), late)
		<-begun
		rig.keeper.leave(1)
	}, map[string]int{"late": 1}},
	{"without the cleanup that would raise it", func(rig *keptRig, open, late *listenerReport, begun <-chan struct{}) {
		open.lost = func() {
			go rig.keeper.open(late, firstTryUnended)
			<-begun
		}
		rig.keeper.open(open, firstTryUnended)
		rig.keeper.leave(1)
	}, map[string]int{"open": 1}},
	{"after the last step of the stop", func(rig *keptRig, _, late *listenerReport, begun <-chan struct{}) {
		logger := logging.NewWithWriter("test", lineOf{"envoy-listener shutdown complete", func() {
			go rig.keeper.open(late, firstTryUnended)
			<-begun
		}})
		shutdownListener(logger, rig.parts(newRoleForwarder(rig.cfg), newRoleKeepGuards(), func() {}), listenerLoops{receiver: &durableReceiver{}})
	}, map[string]int{"late": 1}},
}

func TestNoExitCutsOffTheLineOfALateReport(t *testing.T) {
	t.Parallel()
	if name, isChild := os.LookupEnv(exitBesideLateEnv); isChild {
		exitBesideALateReport(t, name)
	}
	for _, row := range exitsBesideALateReport {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			stdout, stderr, err := testwait.RunChild(t, os.Args[0], time.Minute, "^TestNoExitCutsOffTheLineOfALateReport$",
				exitBesideLateEnv+"="+row.name, exitBesideLateNATSEnv+"="+testnats.URL(t))
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != 1 || strings.Contains(stdout, "--- FAIL") {
				t.Fatalf("the child ended with %v, want the listener's exit with 1:\n%s\n%s", err, stdout, stderr)
			}
			if counted := strings.Count(stdout, "reports counted as lost: 1\n"); counted != 1 {
				t.Errorf("%d lines were written with one report counted as lost, want 1:\n%s", counted, stdout)
			}
			if begun := strings.Count(stdout, lateLineBegins); begun != row.want["late"] {
				t.Errorf("the late report's line began %d times before the exit, want %d", begun, row.want["late"])
			}
			for _, key := range []string{"open", "late"} {
				if lines := linesIn(stdout, exceptionPublishFailedLine, map[string]any{"report_topic": key + "-topic", "dedupe_key": key}); len(lines) != row.want[key] {
					t.Errorf("%d whole lines name the %s report, want %d:\n%s", len(lines), key, row.want[key], stdout)
				}
			}
		})
	}
}

func exitBesideALateReport(t *testing.T, name string) {
	t.Helper()
	rig := newKeptRig(t, setupPublishTestClientOn(t, os.Getenv(exitBesideLateNATSEnv)))
	begun := make(chan struct{})
	report := func(key string, writing func()) *listenerReport {
		return &listenerReport{
			kind: reportKindDelivery, topic: key + "-topic", key: key, lostLine: exceptionPublishFailedLine,
			send: func(context.Context) error { return bus.ErrPublishDenied },
			logger: logging.NewWithWriter("test", lineBehind(func() {
				writing()
				fmt.Printf("reports counted as lost: %d\n", droppedReports(rig.keeper))
			})),
		}
	}
	open := report("open", func() {})
	late := report("late", func() {
		fmt.Println(lateLineBegins)
		close(begun)
		time.Sleep(200 * time.Millisecond)
	})
	for _, row := range exitsBesideALateReport {
		if row.name == name {
			row.exit(rig, open, late, begun)
		}
	}
	t.Fatalf("the listener did not exit %q", name)
}

type lineBehind func()

func (before lineBehind) Write(line []byte) (int, error) {
	before()
	return os.Stdout.Write(line)
}

func TestEachReportEndsOnceWhileTheKeeperEnds(t *testing.T) {
	t.Parallel()
	const reports = 192
	logs := &lockedBuffer{}
	keeper := newTestReportKeeper(t, clock.Real())
	var sent, forgotten atomic.Int64
	begin := make(chan struct{})
	var tries sync.WaitGroup
	for i := range reports {
		answer := []error{nil, bus.ErrPublishDenied, errors.New("no answer")}[i%3]
		report := &listenerReport{
			kind: reportKindDelivery, key: "ends-once-" + strconv.Itoa(i), lostLine: exceptionPublishFailedLine, logger: logging.NewWithWriter("test", logs),
			send: func(context.Context) error { <-begin; return answer },
			sent: func(int) { sent.Add(1) },
			lost: func() { forgotten.Add(1) },
		}
		tries.Go(func() { keeper.send(context.Background(), report) })
	}
	testwait.Until(t, "every report to be open", func() (int, bool) {
		open := len(keeper.inTurn(func(*listenerReport) bool { return true }))
		return open, open == reports
	})
	close(begin)
	keeper.terminate()
	counted := droppedReports(keeper)
	named := linesIn(logs.String(), exceptionPublishFailedLine, nil)
	keys := map[any]int{}
	for _, line := range named {
		keys[line["dedupe_key"]]++
	}
	tries.Wait()
	keeper.terminate()
	if after := linesIn(logs.String(), exceptionPublishFailedLine, nil); len(after) != len(named) || len(keys) != len(named) {
		t.Errorf("%d lines name %d reports when the keeper has ended, and %d lines once their tries have too, want one for each and none later", len(named), len(keys), len(after))
	}
	if after := droppedReports(keeper); after != counted {
		t.Errorf("%d reports are counted as lost when the keeper has ended, and %d once their tries have too, want none counted later", counted, after)
	}
	if counted != int64(len(named)) || forgotten.Load() != counted || sent.Load()+counted != reports {
		t.Errorf("of %d reports %d were sent, %d counted as lost, %d named and %d forgotten, want each of them sent, or counted, named and forgotten once", reports, sent.Load(), counted, len(named), forgotten.Load())
	}
	if !keeper.unsent.none() {
		t.Error("the keeper still counts a report after every one has ended")
	}
}

func droppedReports(keeper *reportKeeper) (total int64) {
	for _, sample := range keeper.dropped.Samples() {
		total += sample.Value
	}
	return total
}

func TestAReportOfAnEndedKeeperIsNamedAndNotTried(t *testing.T) {
	t.Parallel()
	const role = "legion-" + wakeRowProject + "-" + wakeRowProject + "-1-after-the-end"
	rig := newKeptRig(t, setupPublishTestClientOn(t, testnats.URL(t)))
	rig.keeper.terminate()
	reportRoleWake(rig.deps, rig.cfg.logger, role, false)
	if taken := len(rig.deps.wakes.slots); taken != 0 {
		t.Fatalf("%d first tries are taken by a wake that is not tried", taken)
	}
	for range wakeReportsInFlight {
		rig.deps.wakes.slots <- struct{}{}
	}
	reportRoleWake(rig.deps, rig.cfg.logger, role, false)
	item := listenerTestEnvelope("notifications.team.after-the-end", "after-the-end")
	rig.refuseFanout(item, "ses_a")
	for _, row := range []struct {
		line  string
		where map[string]any
	}{
		{wakeReportLostLine, map[string]any{"role": role, "error": firstTryUnended}},
		{wakeReportLostLine, map[string]any{"role": role, "error": errFirstTriesFull.Error()}},
		{exceptionPublishFailedLine, map[string]any{"event_id": item.EventID, "error": firstTryUnended}},
	} {
		row.where["cause"], row.where["attempts"] = reportDroppedStopped, float64(0)
		if lines := linesIn(rig.logs.String(), row.line, row.where); len(lines) != 1 {
			t.Errorf("%d lines hold %v, want 1", len(lines), row.where)
		}
	}
	requireDropped(t, rig.keeper, map[string]int64{wakeKindRole + "/" + reportDroppedStopped: 2, reportKindDelivery + "/" + reportDroppedStopped: 1})
	if !rig.keeper.unsent.none() || rig.attempted(t, item, "ses_a") {
		t.Error("the ended keeper counts a report as unsent, or the attempt of its lost exception still stands")
	}
	if stored := storedWakeCopies(t, rig.client, wakeKindRole, role)[bus.LegionWakeTopic]; len(stored) != 0 {
		t.Errorf("the stream holds %v, want no copy of a wake that is not tried", stored)
	}
}

func TestAListenerThatEndsItselfNamesTheReportsItKeeps(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	admin := testnats.Connect(t, url)
	t.Cleanup(admin.Close)
	if _, err := consumernames.CreateSessionBucket(testwait.Context(t), admin, bustest.ConnRequester{Conn: admin}, 1, consumernames.StoreState{Boundary: 1}); err != nil {
		t.Fatalf("create the selection bucket of a store that is not converted: %v", err)
	}
	hold := testnats.StartReplyHold(t, url)
	listener := startListenerProcess(t, fastHealthHeldWindowsListenerBinary(t), hold.URL(), "reports-converted")
	listener.waitHealthy(t)
	role := legionclaim.RoleToken(wakeRowProject, "ACME-2", "reviewer")
	held := hold.Hold(bus.LegionWakeTopic)
	status, body := callListener(t, listener.port, http.MethodPost, "/v1/messages/publish", fmt.Sprintf(`{"topic":%q,"message":"is anyone there?"}`, contracts.RoleTopicPrefix+role))
	if status != http.StatusNotFound {
		t.Fatalf("the publish to %s, which no session holds: status %d, body %s; want 404", role, status, body)
	}
	testwait.Receive(t, "the answer to the wake's first copy to be withheld", held.Withheld())
	hold.Cut()
	testwait.Until(t, "the wake to be kept", func() (string, bool) {
		text := listener.Output.String()
		return text, len(linesIn(text, reportKeptLine, map[string]any{"role": role})) == 1
	})
	markTheCutoverDone(t, admin)
	hold.Hold(bus.LegionWakeTopic)
	hold.Restore()
	listener.WaitExit(t, "the reconnect that reads the done marker")
	text := listener.Output.String()
	if code := listener.Cmd.ProcessState.ExitCode(); code != 1 || !strings.Contains(text, "session consumer naming stops the listener") {
		t.Fatalf("the listener ended with %d, want 1 and the line of the naming's stop; its log:\n%s", code, text)
	}
	lines := linesIn(text, wakeReportLostLine, map[string]any{"role": role, "report_topic": bus.LegionWakeTopic, "cause": reportDroppedStopped})
	if len(lines) != 1 || len(fmt.Sprint(lines[0]["dedupe_key"])) != len(id.New()) {
		t.Errorf("the lines that name the kept wake at the listener's end are %v, want one with its topic and its key; its log:\n%s", lines, text)
	}
}

func requireLineBeforeStoppingRecord(t *testing.T, text, message string) {
	t.Helper()
	named, record := -1, -1
	for i, line := range strings.Split(text, "\n") {
		switch {
		case strings.Contains(line, fmt.Sprintf(`"msg":%q`, message)):
			named = i
		case strings.Contains(line, fmt.Sprintf(`"msg":%q`, censusRecordMessage)) && strings.Contains(line, fmt.Sprintf(`"kind":%q`, censusRecordStopping)):
			record = i
		}
	}
	if named < 0 || record < named {
		t.Errorf("the line %q is line %d of the log and the stopping record is line %d, want both and the record behind the line; the log:\n%s", message, named, record, text)
	}
}

func TestAListenersStopNamesItsReportsBeforeItsStoppingRecord(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	hold := testnats.StartReplyHold(t, url)
	listener := startListenerProcess(t, fastHealthHeldWindowsListenerBinary(t), hold.URL(), "reports-stopping-record")
	listener.waitHealthy(t)
	role := legionclaim.RoleToken(wakeRowProject, "ACME-4", "reviewer")
	held := hold.Hold(bus.LegionWakeTopic)
	status, body := callListener(t, listener.port, http.MethodPost, "/v1/messages/publish", fmt.Sprintf(`{"topic":%q,"message":"is anyone there?"}`, contracts.RoleTopicPrefix+role))
	if status != http.StatusNotFound {
		t.Fatalf("the publish to %s, which no session holds: status %d, body %s; want 404", role, status, body)
	}
	testwait.Receive(t, "the answer to the wake's first copy to be withheld", held.Withheld())
	hold.Cut()
	testwait.Until(t, "the wake to be kept", func() (string, bool) {
		text := listener.Output.String()
		return text, len(linesIn(text, reportKeptLine, map[string]any{"role": role})) == 1
	})
	listener.Terminate(t)
	listener.WaitExit(t, "SIGTERM while NATS is away")
	text := listener.Output.String()
	if code := listener.Cmd.ProcessState.ExitCode(); code != 1 {
		t.Errorf("exit code = %d, want 1 (-1 is a death by the signal)", code)
	}
	if lines := linesIn(text, wakeReportLostLine, map[string]any{"role": role, "report_topic": bus.LegionWakeTopic, "cause": reportDroppedStopped}); len(lines) != 1 {
		t.Errorf("%d lines name the kept wake at the listener's stop, want 1; its log:\n%s", len(lines), text)
	}
	requireLineBeforeStoppingRecord(t, text, wakeReportLostLine)
}

func TestAListenerStoppedWhileItStartsNamesTheReportsItOwes(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	admin := testnats.Connect(t, url)
	t.Cleanup(admin.Close)
	hold := testnats.StartReplyHold(t, url)
	privateRead := hold.Hold("$JS.API.STREAM.INFO.KV_" + bus.PrivateProjectsBucket)
	exceptionSent := hold.HoldFlush(bus.ExceptionTopicPrefix)
	listener := startListenerProcess(t, cmdtest.Build(t, "envoy-listener"), hold.URL(), "reports-startup")
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the listener's log:\n%s", listener.Output.String())
		}
	})
	listener.WaitForOutput(t, `"msg":"role lane subscribed"`)
	testwait.Receive(t, "the start's read of the private projects to be withheld", privateRead.Withheld())
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+"OTHER."+legionclaim.RoleToken(wakeRowProject, "ACME-3", "reviewer"), "refused-while-starting")
	data, err := json.Marshal(item)
	if err != nil {
		t.Fatal(err)
	}
	exceptions, err := admin.SubscribeSync(bus.ExceptionTopicPrefix + item.Topic)
	if err != nil {
		t.Fatal(err)
	}
	if err := admin.Publish(item.Topic, data); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the answer to the flush after the refusal's exception to be withheld", exceptionSent.Withheld())
	sent, err := exceptions.NextMsgWithContext(testwait.Context(t))
	if err != nil {
		t.Fatalf("read the exception that the listener sent: %v", err)
	}
	var exception contracts.Envelope
	if err := json.Unmarshal(sent.Data, &exception); err != nil {
		t.Fatal(err)
	}
	listener.Terminate(t)
	listener.WaitExit(t, "SIGTERM while its start waits for the private projects")
	text := listener.Output.String()
	if code := listener.Cmd.ProcessState.ExitCode(); code != 1 {
		t.Errorf("exit code = %d, want 1 (-1 is a death by the signal)", code)
	}
	if lines := linesIn(text, shutdownSignalLine, map[string]any{"phase": "startup"}); len(lines) != 1 {
		t.Errorf("%d lines say that the signal came during the start, want 1", len(lines))
	}
	lines := linesIn(text, exceptionPublishFailedLine, map[string]any{
		"kind": reportKindDelivery, "report_topic": bus.ExceptionTopicPrefix + item.Topic, "event_id": item.EventID, "cause": reportDroppedStopped,
		"dedupe_key": exception.DedupeKey,
	})
	if len(lines) != 1 {
		t.Errorf("%d lines name the exception %s at the listener's end, want 1", len(lines), exception.DedupeKey)
	}
}

func asDispatch(d *listenerDeps, route http.HandlerFunc) http.Handler {
	useDispatchPrincipal(d, rigDispatchPrincipal)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		route(w, r.WithContext(withVerifiedPrincipal(r.Context(), rigDispatchPrincipal)))
	})
}

func TestTheListenersStopWaitsForARequestThatOwesAReport(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		route func(*listenerDeps, *logging.Logger) http.HandlerFunc
		body  func(role string) string
	}{
		{"publish", publishHandler, func(role string) string {
			return `{"topic":"` + contracts.RoleTopicPrefix + role + `","source":"agent","source_session":"ses_sender","message":"late"}`
		}},
		{"send", sendHandler, func(role string) string {
			return `{"target_session":"ses_gone","role":"` + role + `","source":"agent","source_session":"ses_sender","message":"late"}`
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			start := func() (*keptRig, *listenerDeps) {
				deps, client := keptRoleDeps(t)
				rig := newKeptRig(t, client)
				deps.wakes, deps.delivery.reports, deps.delivery.logger = rig.deps.wakes, rig.keeper, rig.cfg.logger
				return rig, deps
			}
			role := "owes-a-wake-" + row.name
			rig, deps := start()
			stored, release := make(chan struct{}), make(chan struct{})
			keep := deps.delivery.keepPublish
			deps.delivery.keepPublish = func(ctx context.Context, subject string, item contracts.Envelope, msgID string, kept bus.Keep) (bus.StoredAck, error) {
				ack, err := keep(ctx, subject, item, msgID, kept)
				if err == nil {
					close(stored)
					<-release
				}
				return ack, err
			}
			server := httptest.NewServer(asDispatch(deps, row.route(deps, rig.cfg.logger)))
			t.Cleanup(server.Close)
			goOn := sync.OnceFunc(func() { close(release) })
			t.Cleanup(goOn)
			rig.server = server.Config
			ended := make(chan string, 1)
			go func() {
				response, err := server.Client().Post(server.URL, "application/json", strings.NewReader(row.body(role)))
				if err != nil {
					ended <- err.Error()
					return
				}
				defer func() { _ = response.Body.Close() }()
				body, err := io.ReadAll(response.Body)
				ended <- fmt.Sprintf("%s %s %v", response.Status, body, err)
			}()
			select {
			case <-stored:
			case answer := <-ended:
				t.Fatalf("the request ended before it had stored its message: %s", answer)
			case <-testwait.Context(t).Done():
				t.Fatal("the request neither stored its message nor ended")
			}
			httpEnds := rig.clock.Now().Add(stopHTTPGrace)
			stopped := rig.stopListener(newRoleForwarder(rig.cfg), deps.delivery.roleKeepDrains, func() {})
			rig.clock.AwaitArmedAt(t, "the end of the stop's first 10 s", httpEnds)
			rig.clock.Set(httpEnds)
			rig.requireStopWaits(t, stopped, "a request had stored its message and not yet raised its wake")
			goOn()
			testwait.Receive(t, "the listener's stop", stopped)
			lines := linesIn(rig.logs.String(), wakeReportLostLine, map[string]any{"role": role, "report_topic": bus.LegionWakeTopic, "cause": reportDroppedStopped})
			if len(lines) != 1 || len(fmt.Sprint(lines[0]["dedupe_key"])) != len(id.New()) {
				t.Errorf("the lines that name the wake which the request owed are %v, want one with its topic and its key", lines)
			}
			requireDropped(t, rig.keeper, map[string]int64{wakeKindRole + "/" + reportDroppedStopped: 1})

			late, deps := start()
			deps.senderLimit = newSenderLimit(4, 1, func() time.Time { return senderLimitStart })
			if _, taken := deps.senderLimit.counts.TakeAt("ses_sender", senderLimitStart); !taken {
				t.Fatal("the sender had no message left before the late request")
			}
			late.keeper.raising.CloseAdmission()
			answer := httptest.NewRecorder()
			asDispatch(deps, row.route(deps, late.cfg.logger)).ServeHTTP(answer, postJSON("/v1/messages/"+row.name, row.body(role+"-late")))
			var refusal listenerwire.APIError
			if err := json.Unmarshal(answer.Body.Bytes(), &refusal); err != nil {
				t.Fatalf("decode the answer %s: %v", answer.Body.String(), err)
			}
			want := contracts.MessageNotSentPrefix + ": " + errListenerStopping.Error()
			if retry := answer.Header().Get("Retry-After"); answer.Code != http.StatusServiceUnavailable || refusal.Error != want || refusal.Code != listenerwire.CodeListenerStopping || retry != "1" {
				t.Errorf("a request after the stop's last wait began, of a sender with no message left, is answered %d %+v, Retry-After %q; want 503 %q with the code %s before its charge, Retry-After 1", answer.Code, refusal, retry, want, listenerwire.CodeListenerStopping)
			}
			if records := linesIn(late.logs.String(), "listener "+row.name, map[string]any{"outcome": string(outcomeListenerStopping)}); len(records) != 1 {
				t.Errorf("the request log holds %d records of the late %s with the outcome %s, want one:\n%s", len(records), row.name, outcomeListenerStopping, late.logs.String())
			}
			assertNothingKept(t, late.client, role+"-late")
			requireDropped(t, late.keeper, map[string]int64{})
		})
	}
}

func TestAKeptFailureHoldsNoMoreThanItsBound(t *testing.T) {
	t.Parallel()
	for name, text := range map[string]string{
		"a short one":                "envoy: refused",
		"one at the bound":           strings.Repeat("a", keptFailureBytes),
		"a long one":                 "opens " + strings.Repeat("m", 4<<10) + " ends",
		"a long one of wide letters": "opens " + strings.Repeat("ä", 4<<10) + " ends",
	} {
		kept := keptFailure(errors.New(text))
		if len(text) <= keptFailureBytes && kept != text {
			t.Errorf("%s is kept as %q, want it whole", name, kept)
		}
		if len(kept) > keptFailureBytes || !utf8.ValidString(kept) || kept[:5] != text[:5] || kept[len(kept)-4:] != text[len(text)-4:] {
			t.Errorf("%s is kept in %d bytes as %q, want at most %d with its beginning and its end", name, len(kept), kept, keptFailureBytes)
		}
	}
}

func TestListenerReadyWaitsUntriedWhileEveryFirstTryIsTaken(t *testing.T) {
	t.Parallel()
	const interval, ticks = 60 * time.Millisecond, int(reportRetry / (60 * time.Millisecond))
	rig := newKeptRig(t, setupPublishTestClientOn(t, testnats.URL(t)))
	for range wakeReportsInFlight {
		rig.deps.wakes.slots <- struct{}{}
	}
	next := rig.clock.Now().Add(interval)
	startListenerReadyReports(t.Context(), rig.deps.wakes, rig.cfg.logger, interval)
	key := ""
	for tick := range ticks {
		rig.clock.AwaitArmedAt(t, fmt.Sprintf("the loop's wait after tick %d", tick), next)
		kept := keptReports(rig.keeper)
		if len(kept) != 1 || kept[0].kind != wakeKindReady || kept[0].tries != 0 || key != "" && kept[0].key != key {
			t.Fatalf("after tick %d, with every first try taken, %d reports are kept, want one listener_ready, untried, the same at each tick", tick, len(kept))
		}
		key = kept[0].key
		rig.clock.Set(next)
		next = next.Add(interval)
	}
	rig.nextPass(t)
	awaitNothingUnsent(t, rig.keeper)
	if stored := storedWakeCopies(t, rig.client, wakeKindReady, "")[bus.LegionWakeTopic]; len(stored) == 0 || stored[0].msgID != key {
		t.Errorf("the keeper's next pass stored %v, want the listener_ready that waited, %s", stored, key)
	}
}

func TestTheReadyLoopRaisesNothingAfterTheListenersStop(t *testing.T) {
	t.Parallel()
	rig := newKeptRig(t, setupPublishTestClientOn(t, testnats.URL(t)))
	startListenerReadyReports(t.Context(), rig.deps.wakes, rig.cfg.logger, listenerReadyInterval)
	next := rig.clock.Now().Add(listenerReadyInterval)
	testwait.Until(t, "the loop to wait for its next report", func() ([]time.Time, bool) {
		armed := rig.clock.Armed()
		return armed, slices.ContainsFunc(armed, next.Equal)
	})
	testwait.Receive(t, "the listener's stop", rig.stopListener(newRoleForwarder(rig.cfg), newRoleKeepGuards(), func() {}))
	rig.clock.Set(next)
	select {
	case <-time.After(100 * time.Millisecond):
	case <-t.Context().Done():
	}
	requireDropped(t, rig.keeper, map[string]int64{})
}

func TestTheKeepersBytesCoverWhatItsReportsHold(t *testing.T) {
	// Not parallel: it reads how much of the whole process's heap is in use.
	const reports, long, session, padding, rounding = 256, 2 << 10, 16 << 10, 64 << 10, 8
	padded := func(text string) string { return strings.TrimSpace(strings.Repeat(" ", padding) + text) }
	raised := func() contracts.Envelope {
		item := listenerTestEnvelope(padded("notifications.team."+strings.Repeat("t", long)), "")
		item.EventID, item.DedupeKey = padded(item.EventID), padded("legion-"+strings.Repeat("k", long)+id.New())
		return item
	}
	heap := func(t *testing.T) int64 {
		last := int64(0)
		return testwait.Until(t, "the heap in use to settle", func() (int64, bool) {
			runtime.GC()
			var stats runtime.MemStats
			runtime.ReadMemStats(&stats)
			now := int64(stats.HeapAlloc)
			settled := max(now-last, last-now) < 8<<10
			last = now
			return now, settled
		})
	}
	for _, row := range []struct {
		name  string
		raise func(rig *keptRig)
	}{
		{"a failed fan-out", func(rig *keptRig) {
			item, sessionID := raised(), padded(strings.Repeat("s", session))
			_ = rig.cfg.ledger.Clear(rig.refuseFanout(item, sessionID))
		}},
		{"a refused send to a role", func(rig *keptRig) {
			publishRefusalException(rig.cfg, raised(), roles.Resolution{State: roles.Unclaimed, Holder: padded(strings.Repeat("s", session))})
		}},
		{"a role's wake", func(rig *keptRig) {
			reportRoleWake(rig.deps, rig.cfg.logger, padded("legion-"+wakeRowProject+"-"+wakeRowProject+"-1-tester"), false)
		}},
		{"an agent's wake with its registry entry", func(rig *keptRig) {
			entry := &legionagents.Entry{LegionProject: padded(wakeRowProject)}
			reportAgentWake(rig.deps, rig.cfg.logger, padded(strings.Repeat("s", session)), bus.MsgIDKey(raised()), legionEntryRead{made: true, entry: entry})
		}},
		{"an agent's wake without it", func(rig *keptRig) {
			reportAgentWake(rig.deps, rig.cfg.logger, padded(strings.Repeat("s", session)), bus.MsgIDKey(raised()), legionEntryRead{})
		}},
		{"a report whose try failed with a long error", func(rig *keptRig) {
			rig.keeper.keep(&listenerReport{logger: rig.cfg.logger, bytes: keptReportOverhead}, fmt.Errorf("publish: %w", fmt.Errorf("no answer on %q", strings.Repeat("t", padding))))
		}},
	} {
		for _, tried := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, tried %t", row.name, tried), func(t *testing.T) {
				rig := newKeptRig(t, setupPublishTestClientOn(t, testnats.URL(t)))
				rig.cfg.logger = logging.NewWithWriter("test", io.Discard)
				rig.client.Close()
				if !tried {
					for range wakeReportsInFlight {
						rig.deps.wakes.slots <- struct{}{}
					}
				}
				before := heap(t)
				for range reports {
					row.raise(rig)
				}
				testwait.Until(t, "every report to be kept", func() (int, bool) { kept := len(keptReports(rig.keeper)); return kept, kept == reports })
				held := heap(t) - before
				rig.keeper.mu.Lock()
				defer rig.keeper.mu.Unlock()
				t.Logf("%d reports hold %d bytes and count %d", reports, held, rig.keeper.bytes)
				if counted := int64(rig.keeper.bytes); held > counted+counted/rounding {
					t.Errorf("%d kept reports hold %d bytes of the heap, and the keeper counts %d; the allocator rounds a text up by an eighth at most", reports, held, counted)
				}
			})
		}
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
		{"the wake whose first try had no answer", wakeReportLostLine, map[string]any{"role": role, "report_topic": bus.LegionWakeTopic, "error": firstTryUnended}},
	} {
		row.where["cause"] = reportDroppedStopped
		if lines := linesIn(rig.logs.String(), row.line, row.where); len(lines) != 1 || lines[0]["dedupe_key"] == "" {
			t.Errorf("%s has %d lines that name it at the end, want 1", row.name, len(lines))
		}
	}
	if rig.attempted(t, kept, "ses_a") {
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

	testwait.Receive(t, "the listener's stop", rig.stopListener(newRoleForwarder(rig.cfg), newRoleKeepGuards(), func() {}))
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
	keep := func(name string, core bool, broken error) {
		report := &listenerReport{kind: reportKindDelivery, key: name, core: core, logger: logging.NewWithWriter("test", io.Discard), send: func(context.Context) error {
			mu.Lock()
			defer mu.Unlock()
			if !up || broken != nil {
				tried = append(tried, name+" failed")
				return cmp.Or(broken, errors.New("no answer"))
			}
			tried = append(tried, name)
			return nil
		}}
		if !keeper.send(t.Context(), report) {
			t.Fatalf("the report %s is not kept", name)
		}
	}
	keep("listless", false, errPrivateProjectsUnknown)
	keep("broken", false, errors.New("no answer"))
	keep("stored", false, nil)
	keep("role", true, nil)
	mu.Lock()
	up, tried = true, nil
	mu.Unlock()
	for _, want := range []string{"listless failed, broken failed, role", "stored, listless failed, broken failed"} {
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

func TestAReportRefusedWhereAnotherSendCouldHaveDrawnTheRefusalIsKeptAndNotDropped(t *testing.T) {
	t.Parallel()
	const subject = "notifications.envoy.exception.ses_uncertain_report"
	uncertain := fmt.Errorf("bus: %w to %q: %w: nats: permissions violation: Permissions Violation for Publish to %q",
		bus.ErrPublishUncertain, subject, bus.ErrPublishUnconfirmed, subject)
	for _, row := range []struct {
		name    string
		err     error
		waits   bool
		dropped map[string]int64
	}{
		{"a stored send refused where another send could have drawn the refusal", fmt.Errorf("publish delivery exception: %w", fmt.Errorf("bus: publish to %q: %w: %w", subject, bus.ErrUnacknowledged, uncertain)), true, map[string]int64{}},
		{"control: a publish the grant denies", fmt.Errorf("publish delivery exception: %w", fmt.Errorf("bus: %w to %q: %w", bus.ErrPublishDenied, subject, natsgo.ErrPermissionViolation)), false, map[string]int64{reportKindDelivery + "/" + reportDroppedRefused: 1}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			keeper := newTestReportKeeper(t, clocktest.New(time.Unix(0, 0)))
			report := &listenerReport{kind: reportKindDelivery, key: id.New(), logger: logging.NewWithWriter("test", io.Discard), send: func(context.Context) error { return row.err }}
			if waits := keeper.send(t.Context(), report); waits != row.waits {
				t.Fatalf("the first try of a report that failed with %v waits %t, want %t", row.err, waits, row.waits)
			}
			if kept := len(keptReports(keeper)) == 1; kept != row.waits {
				t.Fatalf("the keeper keeps the report that failed with %v: %t, want %t", row.err, kept, row.waits)
			}
			requireDropped(t, keeper, row.dropped)
		})
	}
}
