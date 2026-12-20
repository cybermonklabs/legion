package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
)

// errorLine matches an ERROR record in each format the listener's process writes: its own JSON
// handler, the default slog text handler and slog's default log.Logger bridge.
var errorLine = regexp.MustCompile(`"level":"ERROR"|level=ERROR|^\d{4}/\d{2}/\d{2} \d{2}:\d{2}:\d{2} ERROR `)

// A SIGTERM is an ordered shutdown, not a failure: the listener stops HTTP, drains NATS and exits,
// and nothing on that path is an error or a reconnect. The drain closes the session registry's KV
// watcher, which logs at ERROR if the registry still expects it, and looks like a lost connection
// to the bus client, whose recovery would re-dial NATS. Whether a goroutine logs before the exit is
// a race, so the test stops the real binary ten times, each run a subtest of its own beside the
// others, with its own machine id, roles and sessions.
//
// Each run starts a NATS server of its own, which its listener reaches through a proxy
// (testnats.Proxy) and the test's own clients reach directly. Every listener subscribes its role
// lane in the queue group all listeners share (bus.RoleLaneQueue), and NATS hands each role
// message to one member of the group: on a server the ten runs shared, any of ten listeners could
// take a run's role message, so whether one stood in this listener's hands at its signal was
// chance. Alone on its server, the listener takes every role message of its run.
//
// The listener is stopped with two role messages in flight, and the test's own events, not a
// span of time, put them there. Session A holds role sigterm-test-<run> and session B role
// sigterm-held-<run>, each a consumer-mode session, and a holder of A's on its own connection takes
// what the listener forwards to A's agent subject. Three role messages to A, which the holder
// takes, show the lane forwarding. Then:
//
//   - M2, a role message to B's role: the lane forwards it to B's agent subject, B's session relay
//     pulls it from B's consumer, and the relay's read of the role's claim from the role bucket's
//     stream leader (takeOverFrame, relayClaimHolder, readRoleClaimHolder) is held at the proxy,
//     which Held says. That read is the only one of B's role's claim from the leader here: the
//     lane reads claims by direct get (Registry.RoleClaim), and a handover reads one only for a
//     kept lane that holds copies, which B's does not. It is never released: only the shutdown
//     ends it, when it stops the relay.
//   - M1, a role message to A's role: the lane takes it, and its forward's publish leaves the
//     listener and is held at the proxy, which Held says, so the stream has neither stored nor
//     acknowledged it.
//
// The signal comes then. M1's forward is released once the run's server lists the listener's role
// lane connection closed, which the lane's drain does before the shutdown waits for the forwards
// the lane handed over, M1's among them, and only then drains the main client (roleLane.drain).
// That wait keeps the main connection open for final settlement. The stop cancels
// the original reply subscription and may forward M1 again under the same message
// id. Settlement must finish within production's 2-second stop budget, whose
// forward/keep share is about 875 ms, before the main client drains. That share runs on the
// listener's clock, the wall clock in this binary, and the run's proxy and server, in this test
// process, answer the read of A's session record and the forward once more that spend it: a loaded
// machine can answer them after the share has run out, and the stop then ends M1 under its rule
// (R8), stop_unknown with one ERROR line and no forward once more. Both ends of M1 are proven on a
// held clock by TestAPinnedMessageAtTheStopIsForwardedOrEndsUnderTheStopRuleByItsShare.
//
// M1's forward and M2's claim read each have a window of 2 s in a production build: the role
// lane's forward window (listenerLaneForwardTimeout) and the bound of a read of a role's claim
// (listenerClaimReadTimeout). heldWindowsListenerBinary extends only these ordinary
// forward and claim windows, so the shutdown ends them, not an ordinary timeout.
// It does not extend the stop budget or the final settlement share.
// Each verdict names its message:
//
//   - M1 reached the holder, and the listener logged its forward after its signal: the shutdown
//     kept the main connection open for final settlement, including a possible
//     re-forward under the same message id, before draining that connection. Or, where the
//     listener's log shows M1's share of the stop's budget ran out first, the stop rule ended M1:
//     one line that it was not kept, naming M1, stop_unknown and the share's deadline
//     (shareOfTheStopRanOut), and no forward of M1 after the signal. Any other stop_unknown, such as
//     one from a main connection drained before M1's end, is no such end. M1 both forwarded and
//     ended under the stop rule fails, and so does M1 stored twice on A's agent subject.
//   - B's session relay did not give M2 back before the signal, which it logs when its claim read
//     ends unanswered: the read stood at the proxy when the signal came, so the run held M2
//     across it. The read's window outlasts the test binary, so a give-back before the signal is
//     something other than that window giving M2 back.
//   - The shutdown did not acknowledge M2, and B's consumer delivers it again to its next owner:
//     the consumer's ack floor is below M2, and a pull as its next owner is handed M2 first. A
//     session consumer delivers a message again once its ack wait passes unacknowledged, so this
//     holds whether the relay gave M2 back or not.
//
// Each verdict is read before the listener's errors, so a lost message fails by its name, with the
// listener's output after its signal, which holds any error it logged.
//
// A forward in flight at the stop does not run out its own window: the stop cuts it, its message
// holds and parks, and it ends inside the drain's wait - forwarded once more to its holder under the
// same Nats-Msg-Id when it was published, kept on its role's kept lane otherwise
// (roleForwarder.stopCtx) - so neither a forward the stop cut nor one whose acknowledgement is late
// is an ERROR.
//
// One line is not counted: a role message held because its forward's window ended before the
// forward was published, which its line marks "window_ended_before_publish":true
// (roleForwarder.hold). The window runs on the listener's own wall clock, which a loaded machine
// spends without the listener running, so that hold says how the machine ran and not what the
// shutdown did. The lane's stop cannot cause it: the lane's drain cancels its stop context before
// it drains anything (roleLane.drain), and a hold after that cancel parks the message and logs no
// ERROR, so a forward the stop cut before its publish is never this line. Nor can a drain: a
// forward meets a connection before its publish only in ensureConnWithContext, which serves a
// draining connection and refuses a stopped client at once, in SubscribeSync, which refuses a
// draining connection with an error of its own, unmarked and counted here, and in
// publishConfirmed's read of the connection's state, which waits for nats.go's connection lock
// within the window. A drain takes that lock only for short steps, and never while it waits for
// the server's answer (nats.go's drainConnection, FlushTimeout and close). A reconnect's handshake
// holds it through its dial: a forward whose read has not answered when its window ends carries
// the mark, and its error names bus.ErrReconnecting. A drain that holds a forward after its
// publish fails its flush or its acknowledgement, with no mark, and is counted. What this cannot
// see is a shutdown path that holds such a forward before its publish, behind a lock say, until
// its window ends: that hold would carry the mark. A change to the shutdown path or to
// bus.Client.StartRequestStoredWithin is read against this test for that case.
//
// M1's stop rule line, where the M1 verdict takes it as the budget's end, is not counted either:
// it is the one ERROR line R8 gives a message the stop could neither forward nor keep in its share.
func TestListenerSIGTERMIsAnOrderedShutdown(t *testing.T) {
	t.Parallel()
	binary := heldWindowsListenerBinary(t)

	for run := 1; run <= 10; run++ {
		t.Run("run "+strconv.Itoa(run), func(t *testing.T) {
			t.Parallel()
			server, uri := testnats.Start(t)
			proxy := testnats.StartProxy(t, uri)
			publisher := testnats.Connect(t, uri)
			t.Cleanup(publisher.Close)
			listener := startListenerProcess(t, binary, proxy.URL(), "sigterm-test-"+strconv.Itoa(run))
			listener.waitHealthy(t)

			holderRole, holderSession := "sigterm-test-"+strconv.Itoa(run), "ses_sigterm_holder_"+strconv.Itoa(run)
			heldRole, heldSession := "sigterm-held-"+strconv.Itoa(run), "ses_sigterm_held_"+strconv.Itoa(run)
			for _, registration := range []struct{ session, role string }{{holderSession, holderRole}, {heldSession, heldRole}} {
				postListener(t, listener.port, "/v1/interests/subscribe", consumerRegistration(registration.session, "epoch-1"))
				postListener(t, listener.port, "/v1/roles/set", `{"session_id":"`+registration.session+`","role":"`+registration.role+`"}`)
			}
			holder := testnats.Connect(t, uri)
			t.Cleanup(holder.Close)
			// The holder's subscription delivers on its connection's read loop, so once a flush of
			// that connection is answered, every forward the server sent the holder before it is
			// on taken.
			taken := make(chan *natsgo.Msg, 16)
			if _, err := holder.ChanSubscribe(contracts.LegacyAgentSubject(holderSession), taken); err != nil {
				t.Fatalf("run %d: holder subscribe: %v", run, err)
			}
			ctx := testnats.Context(t)
			if err := holder.FlushWithContext(ctx); err != nil {
				t.Fatalf("run %d: holder flush: %v", run, err)
			}
			var holderTook []string
			runRoleMessage := func(role, name string) contracts.Envelope {
				return contracts.Envelope{
					EventID:        "evt-sigterm-" + strconv.Itoa(run) + "-" + name,
					Source:         "agent",
					SourceEventID:  "source-sigterm",
					Topic:          contracts.RoleTopicPrefix + role,
					DedupeKey:      "sigterm." + strconv.Itoa(run) + "." + name,
					IssuedAt:       contracts.NowMillis(),
					PayloadSummary: "sigterm role traffic",
					TraceID:        "trace-sigterm",
				}
			}
			send := func(item contracts.Envelope) {
				if err := publisher.Publish(item.Topic, marshalListenerEnvelope(t, item)); err != nil {
					t.Fatalf("run %d: publish %s: %v", run, item.EventID, err)
				}
			}
			for index := range 3 {
				send(runRoleMessage(holderRole, "warm-"+strconv.Itoa(index)))
			}
			for range 3 {
				holderTook = append(holderTook, eventIDOf(testwait.Receive(t, "the role holder to take a forward through the listener before the signal", taken).Data))
			}

			// M2's claim read held at the proxy, the request exactly as the relay's leader read
			// names the role's key (bus.KeyValue.NewestFromLeader).
			claim := proxy.Withhold("$JS.API.STREAM.MSG.GET.KV_"+bus.RoleClaimBucket, `"last_by_subj":"`+testnats.KVSubject(bus.RoleClaimBucket, heldRole)+`"`)
			m2 := runRoleMessage(heldRole, "m2")
			send(m2)
			testwait.Receive(t, "B's session relay to read the claim of M2's role from the role bucket's leader", claim.Held())
			js, err := publisher.JetStream()
			if err != nil {
				t.Fatalf("run %d: open JetStream: %v", run, err)
			}
			stored, err := js.GetLastMsg(bus.Stream, contracts.LegacyAgentSubject(heldSession), natsgo.Context(ctx))
			if err != nil || eventIDOf(stored.Data) != m2.EventID {
				t.Fatalf("run %d: B's agent subject does not hold M2 (%s) while B's relay reads its claim: %v", run, m2.EventID, err)
			}
			m2Seq := stored.Sequence
			// M1's forward held at the proxy, once it has left the listener.
			m1 := runRoleMessage(holderRole, "m1")
			forward := proxy.Withhold(contracts.LegacyAgentSubject(holderSession), m1.EventID)
			send(m1)
			testwait.Receive(t, "the listener's forward of M1 to its holder to leave the listener", forward.Held())
			var lane uint64
			for _, connection := range server.Connections(t) {
				if connection.Name == roleLaneConnection && connection.Stop == nil {
					lane = connection.Cid
				}
			}
			if lane == 0 {
				t.Fatalf("run %d: the server lists no open %s connection of the listener", run, roleLaneConnection)
			}

			listener.Terminate(t)
			listener.WaitForOutput(t, shutdownSignalLine)
			// A listener that exits closes the lane's connection too, and the verdicts then name
			// the message it lost.
			testwait.Until(t, "the run's server to list the listener's role lane connection closed", func() (string, bool) {
				for _, connection := range server.Connections(t) {
					if connection.Cid == lane {
						return "open", connection.Stop != nil
					}
				}
				return "not listed", false
			})
			forward.Release()
			listener.WaitExit(t, "SIGTERM")
			output := listener.Output.String()
			if !strings.Contains(output, "envoy-listener shutdown complete") {
				t.Fatalf("run %d: the listener did not finish its ordered shutdown:\n%s", run, output)
			}
			signal := strings.Index(output, shutdownSignalLine)
			_, afterSignal, _ := strings.Cut(output, shutdownSignalLine)

			if err := holder.FlushWithContext(ctx); err != nil {
				t.Fatalf("run %d: holder flush after the exit: %v", run, err)
			}
			// The test is taken's only reader, so each message its length counts is there to take.
			for len(taken) > 0 {
				holderTook = append(holderTook, eventIDOf((<-taken).Data))
			}
			forwarded := logRecords(afterSignal, "listener role forwarded", func(record map[string]any) bool { return record["event_id"] == m1.EventID })
			unkept := logRecords(afterSignal, roleHeldUnkeptLine, func(record map[string]any) bool { return record["event_id"] == m1.EventID })
			budgetEnded := forwarded == 0 && unkept == 1 && logRecords(afterSignal, roleHeldUnkeptLine, func(record map[string]any) bool {
				return shareOfTheStopRanOut(record, m1.EventID)
			}) == 1
			if !budgetEnded && (!slices.Contains(holderTook, m1.EventID) || forwarded == 0) {
				t.Fatalf("run %d: M1 (%s), a role forward in flight at the signal, did not reach its holder through the shutdown: the holder took %v, and the listener logged %d forwards of M1 after its signal:\n%s",
					run, m1.EventID, holderTook, forwarded, afterSignal)
			}
			if forwarded > 0 && unkept > 0 {
				t.Fatalf("run %d: M1 (%s) was both forwarded and ended under the stop rule after the signal: the listener logged %d forwards of M1 and %d lines that it was not kept:\n%s",
					run, m1.EventID, forwarded, unkept, afterSignal)
			}
			if copies := storedCopiesOf(t, js, contracts.LegacyAgentSubject(holderSession), m1.EventID); copies > 1 {
				t.Fatalf("run %d: A's agent subject holds %d copies of M1 (%s), want at most one: the shutdown delivered M1 more than once:\n%s",
					run, copies, m1.EventID, afterSignal)
			}
			if budgetEnded {
				t.Logf("run %d: M1 (%s) ended under the stop rule, its share of the stop's budget having run out before its forward once more was answered", run, m1.EventID)
			}
			gaveBack := logRecords(output[:signal], "listener session relay gave a role message back to the server: its role's claim could not be read", func(record map[string]any) bool {
				return record["event_id"] == m2.EventID
			})
			if gaveBack > 0 {
				t.Fatalf("run %d: B's session relay gave M2 (%s) back before the signal: its claim read, which the proxy held and whose window outlasts the test binary, ended before the shutdown, so something other than that window gave M2 back, and the run did not hold M2 across the signal:\n%s",
					run, m2.EventID, output)
			}
			consumers := observeConsumers(t, uri)
			info, err := consumers.Info(testwait.Context(t), heldSession)
			if err != nil {
				t.Fatalf("run %d: read B's consumer after the exit: %v", run, err)
			}
			if info.AckFloor.Stream >= m2Seq {
				t.Fatalf("run %d: the shutdown acknowledged M2 (%s, stream sequence %d), which B's session relay held at the signal, with neither a delivery nor a give-back: B's consumer's ack floor is %d:\n%s",
					run, m2.EventID, m2Seq, info.AckFloor.Stream, afterSignal)
			}
			pull, err := consumers.Pull(testwait.Context(t), heldSession, fixedConsumerName(t, heldSession))
			if err != nil {
				t.Fatalf("run %d: pull B's consumer as its next owner: %v", run, err)
			}
			defer pull.Stop()
			next, err := pull.Next(testwait.Context(t))
			if err != nil || eventIDOf(next.Data) != m2.EventID {
				t.Fatalf("run %d: B's consumer handed its next owner %q (stream sequence %d, %v), want M2 (%s, stream sequence %d):\n%s",
					run, eventIDOf(next.Data), next.StreamSeq, err, m2.EventID, m2Seq, afterSignal)
			}

			var counted []string
			start := 0
			for line := range strings.SplitSeq(output, "\n") {
				lineStart := start
				start += len(line) + 1
				if !errorLine.MatchString(line) {
					continue
				}
				side := "before the signal"
				if signal >= 0 && lineStart > signal {
					side = "after the signal"
				}
				if heldForAWindowEndedBeforePublish(line) || budgetEnded && budgetEndLine(line, m1.EventID) {
					t.Logf("run %d: not counted, %s: %s", run, side, line)
					continue
				}
				counted = append(counted, side+": "+line)
			}
			if len(counted) > 0 {
				t.Fatalf("run %d: a SIGTERM shutdown logged an error:\n%s\nthe listener's output from 2s before its signal on:\n%s",
					run, strings.Join(counted, "\n"), outputAroundSignal(output, signal))
			}
			if strings.Contains(afterSignal, "envoy nats recovery attempt") {
				t.Fatalf("run %d: the listener reconnected to NATS during its shutdown:\n%s", run, afterSignal)
			}
		})
	}
}

// shutdownSignalLine is the message the listener logs when a signal begins its shutdown.
const shutdownSignalLine = "received signal, shutting down"

// roleLaneConnection is the name of the listener's role lane connection (bus.ConnectRoleLane),
// which the role lane's drain closes (roleLane.drain).
const roleLaneConnection = "envoy-role-lane"

// heldForAWindowEndedBeforePublish reports whether line is the listener's JSON record of a role
// message held because its forward's window ended before the forward was published
// (roleForwarder.hold).
func heldForAWindowEndedBeforePublish(line string) bool {
	var record struct {
		Msg                      string `json:"msg"`
		WindowEndedBeforePublish bool   `json:"window_ended_before_publish"`
	}
	return json.Unmarshal([]byte(line), &record) == nil && record.Msg == roleHeldLine && record.WindowEndedBeforePublish
}

// shareOfTheStopRanOut reports whether record, a stop rule line (roleHeldUnkeptLine), ends eventID
// at the stop at ERROR as stop_unknown because its share of the stop's budget ran out: its error is
// that share's deadline, or the share was too short for a forward once more (errStopLeftNoForward).
func shareOfTheStopRanOut(record map[string]any, eventID string) bool {
	cause, _ := record["error"].(string)
	return record["event_id"] == eventID && record["level"] == "ERROR" && record["delivery_status"] == roleStopUnknownStatus &&
		record["reason"] == string(roleKeptAtShutdown) &&
		(strings.Contains(cause, context.DeadlineExceeded.Error()) || record["no_forward"] == errStopLeftNoForward.Error())
}

// budgetEndLine reports whether line is the listener's JSON record of the stop rule's end of
// eventID once its share of the stop's budget ran out (shareOfTheStopRanOut).
func budgetEndLine(line, eventID string) bool {
	var record map[string]any
	return json.Unmarshal([]byte(line), &record) == nil && record["msg"] == roleHeldUnkeptLine && shareOfTheStopRanOut(record, eventID)
}

// storedCopiesOf is how many of the messages the stream holds on subject carry eventID's envelope:
// the copies a session consumer filtered on subject hands its session.
func storedCopiesOf(t *testing.T, js natsgo.JetStreamContext, subject, eventID string) int {
	t.Helper()
	info, err := js.StreamInfo(bus.Stream, &natsgo.StreamInfoRequest{SubjectsFilter: subject})
	if err != nil {
		t.Fatalf("read how many messages the stream holds on %s: %v", subject, err)
	}
	reader, err := js.SubscribeSync(subject, natsgo.OrderedConsumer(), natsgo.DeliverAll())
	if err != nil {
		t.Fatalf("read the messages the stream holds on %s: %v", subject, err)
	}
	defer func() { _ = reader.Unsubscribe() }()
	copies := 0
	for range info.State.Subjects[subject] {
		msg, err := reader.NextMsgWithContext(testwait.Context(t))
		if err != nil {
			t.Fatalf("read the messages the stream holds on %s: %v", subject, err)
		}
		if eventIDOf(msg.Data) == eventID {
			copies++
		}
	}
	return copies
}

// outputAroundSignal is the listener's output from the first JSON line whose time is no more than
// 2 s before that of its signal line, which starts at or before offset signal, to the end: what a
// failure of the shutdown shows of how the listener ran into its signal. Output with no signal
// line, or none whose time can be read, is given whole.
func outputAroundSignal(output string, signal int) string {
	type timed struct {
		Time time.Time `json:"time"`
	}
	if signal < 0 {
		return output
	}
	lineStart := strings.LastIndexByte(output[:signal], '\n') + 1
	signalLine, _, _ := strings.Cut(output[lineStart:], "\n")
	var signalled timed
	if json.Unmarshal([]byte(signalLine), &signalled) != nil || signalled.Time.IsZero() {
		return output
	}
	from := signalled.Time.Add(-2 * time.Second)
	start := 0
	for line := range strings.SplitSeq(output, "\n") {
		var record timed
		if json.Unmarshal([]byte(line), &record) == nil && !record.Time.IsZero() && !record.Time.Before(from) {
			return output[start:]
		}
		start += len(line) + 1
	}
	return output
}

// A replacement that waits out the old task's durable serves /v1 while it waits, so a SIGTERM there
// (a circuit-breaker rollback, a second deploy) is an ordered shutdown like any other: HTTP drains,
// NATS drains, nothing on the path is an error, and the durable the old task holds is left alone.
func TestASIGTERMWhileAnotherTaskHoldsTheDurableIsAnOrderedShutdown(t *testing.T) {
	t.Parallel()
	const machineID = "sigterm-during-bind"
	old, holder := durableHeldElsewhere(t, testnats.URL(t), "listener-"+machineID)

	listener := startListenerProcess(t, cmdtest.Build(t, "envoy-listener"), old.Conn.ConnectedUrl(), machineID)
	listener.WaitForOutput(t, "subscribe failed, retrying")
	listener.Terminate(t)
	listener.WaitExit(t, "SIGTERM")
	output := listener.Output.String()
	if code := listener.Cmd.ProcessState.ExitCode(); code != 1 {
		t.Fatalf("exit code = %d, want 1 (-1 is a death by the signal, with no ordered shutdown):\n%s", code, output)
	}
	for _, line := range []string{"received signal, shutting down", "envoy-listener shutdown complete"} {
		if !strings.Contains(output, line) {
			t.Fatalf("the listener's output has no %q:\n%s", line, output)
		}
	}
	for line := range strings.SplitSeq(output, "\n") {
		if errorLine.MatchString(line) {
			t.Fatalf("a SIGTERM during the durable's bind wait logged an error: %s", line)
		}
	}
	if !holder.IsValid() {
		t.Fatal("the old task's subscription to the durable is gone after the replacement's shutdown")
	}
}

// A SIGTERM that comes while the start's bind waits for a lookup the server has not answered stops
// the listener at once, not when the lookup's own wait ends: the bind is ended by the stop, the
// listener logs the signal at INFO, with the phase "durable bind", and nothing of the ended attempt
// (no ERROR, and no "subscribe failed, retrying" after the signal).
//
// The relay holds the bind's lookup of the durable (holdNextBind) and then drops the links, so the
// client reconnects through the relay and serves as before while that lookup stays unanswered:
// the restore leaves it to the bind in flight. The listener's request wait is held
// (heldWindowsListenerBinary, whose route budget scales it), so the lookup never ends by itself,
// and a stop that waited for the bind would not exit and fail the row at its give-up. Built with
// the production 10 s wait, such a stop exited once that wait had passed.
func TestASIGTERMDuringAStartBindTheServerDoesNotAnswerStopsTheListener(t *testing.T) {
	t.Parallel()
	const machineID = "sigterm-unanswered-bind"
	consumer := "listener-" + machineID
	uri := testnats.URL(t)
	relay := startListenerRelay(t, uri)
	_, holder := durableHeldElsewhere(t, uri, consumer)
	relay.watchDurable(consumer)
	listener := startListenerProcess(t, heldWindowsListenerBinary(t), relay.relayed, machineID)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the listener's output:\n%s", listener.Output.String())
		}
	})
	listener.WaitForOutput(t, "subscribe failed, retrying")
	relay.holdNextBind(t)
	testwait.Receive(t, "the start's bind to send its lookup of the durable to the relay", relay.swallowed)
	testwait.Until(t, "the relay to hold the bind's whole lookup", func() (string, bool) {
		_, ok := relay.heldRequest()
		return "incomplete NATS PUB request", ok
	})
	relay.drop()
	listener.WaitForOutput(t, `envoy nats reconnected name="envoy-listener `, `envoy nats resubscribe left to the bind in flight name="envoy-listener `)

	signalled := len(listener.Output.String())
	listener.Terminate(t)
	listener.WaitExit(t, "SIGTERM while the start's bind waits for its lookup")
	output := listener.Output.String()
	var signals int
	for line := range strings.SplitSeq(output, "\n") {
		var record struct {
			Msg   string `json:"msg"`
			Level string `json:"level"`
			Phase string `json:"phase"`
		}
		if json.Unmarshal([]byte(line), &record) != nil || record.Msg != "received signal, shutting down" {
			continue
		}
		signals++
		if record.Level != "INFO" || record.Phase != "durable bind" {
			t.Fatalf("the signal line has level %q and phase %q, want INFO and durable bind: %s", record.Level, record.Phase, line)
		}
	}
	if signals != 1 || !strings.Contains(output, "envoy-listener shutdown complete") {
		t.Fatalf("the listener logged %d signal lines or did not complete shutdown:\n%s", signals, output)
	}
	if line := firstErrorLine(output); line != "" {
		t.Fatalf("a SIGTERM during the start's bind logged ERROR: %s", line)
	}
	if strings.Contains(output[signalled:], "subscribe failed, retrying") {
		t.Fatalf("the bind the signal ended was logged as a failure to retry:\n%s", output[signalled:])
	}
	if !holder.IsValid() {
		t.Fatal("the old task's subscription to the durable is gone after the replacement's shutdown")
	}
}

// listenerTestToken is the shared /v1 bearer every test-started listener is given.
const listenerTestToken = "listener-test-token"

// listenerProcess is a listener binary a test started, serving on the loopback port port.
type listenerProcess struct {
	*cmdtest.Process
	port int
}

// startListenerProcess starts binary as machine machineID against the NATS at uri, with env added
// to its environment, and kills it when the test ends if it is still running. It provisions the
// server first (provisionListenerServer), since no listener creates a bucket it copies. It serves
// on a loopback port the kernel chose and the test holds from that moment, which the process
// inherits as ENVOY_LISTEN_FD and serves on, so no other program can take the port before it
// serves. PORT names the same port, which the listener checks against the socket.
func startListenerProcess(t *testing.T, binary, uri, machineID string, env ...string) *listenerProcess {
	t.Helper()
	provisionListenerServer(t, uri, env)
	return startListenerProcessAsIs(t, binary, uri, machineID, env...)
}

// startListenerProcessAsIs is startListenerProcess without the provisioning: the listener starts
// on the server as the test left it, for a test that provisions the server itself
// (provisionListenerServer) because the listener's own grant does not let the harness do it, or
// that means the listener to start on a server holding no bucket.
func startListenerProcessAsIs(t *testing.T, binary, uri, machineID string, env ...string) *listenerProcess {
	t.Helper()
	held := cmdtest.HoldPort(t)
	cmd := exec.Command(binary)
	cmd.Env = append([]string{
		"PORT=" + strconv.Itoa(held.Port),
		"ENVOY_LISTEN_HOST=127.0.0.1",
		"ENVOY_MACHINE_ID=" + machineID,
		"NATS_URLS=" + uri,
		"ENVOY_API_TOKEN=" + listenerTestToken,
	}, env...)
	held.Pass(cmd, "ENVOY_LISTEN_FD")
	return &listenerProcess{Process: cmdtest.Start(t, "the listener "+machineID, cmd), port: held.Port}
}

// provisionListenerServer creates, on the test's own server at uri, every bucket a listener copies
// and the marker that says the server is a fixture's (bustest.Provision), at the copies the
// listener's environment env asks for (ENVOY_NATS_REPLICAS, else one), as the operator's
// `envoy-infra buckets` does before a deployment's first listener starts: no listener creates one,
// and a listener started without them waits at its start. It acts once per server, so a test that
// deletes a bucket and starts a listener again on the same server finds the bucket still missing.
// It connects as the listener does, with the nkey seed env names (NATS_NKEY_SEED) when it names
// one, and closes that connection before it returns, so the listener finds the server's
// connections as the test left them.
func provisionListenerServer(t *testing.T, uri string, env []string) {
	t.Helper()
	replicas := 1
	var seed string
	for _, setting := range env {
		name, value, _ := strings.Cut(setting, "=")
		switch name {
		case bus.ReplicasEnvVar:
			n, err := bus.ParseNATSReplicas(value)
			if err != nil {
				t.Fatalf("%s: %v", setting, err)
			}
			replicas = n
		case bus.NkeySeedEnvVar:
			seed = value
		}
	}
	if seed == "" {
		bustest.ProvisionURL(t, uri, replicas)
		return
	}
	conn, err := testnats.ConnectSeed(t, uri, seed)
	if err != nil {
		t.Fatalf("connect to %s with the listener's seed: %v", uri, err)
	}
	defer conn.Close()
	if err := bustest.Provision(conn, replicas); err != nil {
		t.Fatalf("provision the listener's NATS server %s with the buckets it copies: %v", uri, err)
	}
}

// A harness that holds the port hands the listener the listening socket and sets neither
// ENVOY_LISTEN_HOST nor PORT: the listener serves on the socket, at the address the kernel chose
// for it, and says that address in its listening line. Without the socket it would bind
// 127.0.0.1:9020.
func TestListenerServesOnTheListenSocketItInheritsWithNoAddressSet(t *testing.T) {
	t.Parallel()
	held := cmdtest.HoldPort(t)
	uri := testnats.URL(t)
	provisionListenerServer(t, uri, nil)
	cmd := exec.Command(cmdtest.Build(t, "envoy-listener"))
	cmd.Env = []string{
		"ENVOY_MACHINE_ID=listen-fd-unset-address",
		"NATS_URLS=" + uri,
		"ENVOY_API_TOKEN=" + listenerTestToken,
	}
	held.Pass(cmd, "ENVOY_LISTEN_FD")
	listener := &listenerProcess{Process: cmdtest.Start(t, "the listener", cmd), port: held.Port}
	// waitHealthy takes the listening line only when its addr is the held socket's, 127.0.0.1 on
	// held.Port, then waits for /healthz there to report healthy.
	listener.waitHealthy(t)
}

// PORT=0 with no inherited socket still binds a port the kernel chooses, and the listening line
// names the port it got, so a harness that starts the listener this way reads its port there.
func TestListenerOnPortZeroLogsThePortTheKernelChose(t *testing.T) {
	t.Parallel()
	uri := testnats.URL(t)
	provisionListenerServer(t, uri, nil)
	cmd := exec.Command(cmdtest.Build(t, "envoy-listener"))
	cmd.Env = []string{
		"PORT=0",
		"ENVOY_LISTEN_HOST=127.0.0.1",
		"ENVOY_MACHINE_ID=listen-port-zero",
		"NATS_URLS=" + uri,
		"ENVOY_API_TOKEN=" + listenerTestToken,
	}
	process := cmdtest.Start(t, "the listener", cmd)
	addr := listeningAddr(t, process)
	host, portText, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatalf("the listener logged that it listens on %q, which is no address: %v", addr, err)
	}
	port, err := strconv.Atoi(portText)
	if host != "127.0.0.1" || err != nil || port == 0 {
		t.Fatalf("the listener logged that it listens on %q, want 127.0.0.1 and the port the kernel chose:\n%s", addr, process.Output.String())
	}
	(&listenerProcess{Process: process, port: port}).waitHealthy(t)
}

// The listener logs its consumer naming mode before its first NATS connect, so a reader of its log
// learns the mode of a listener whose every connect is refused, as a writer hold refuses it: here
// nothing listens at NATS_URLS. Each mode is logged as it was set, and the same line carries
// ENVOY_STREAMS_OPERATOR_MADE as it was set, null when unset, which the cutover's mode check reads.
func TestTheListenerLogsItsNamingModeBeforeItsFirstNATSConnect(t *testing.T) {
	t.Parallel()
	binary := cmdtest.Build(t, "envoy-listener")
	for _, row := range []struct {
		mode, streams string
		set           bool
		want          string
	}{
		{mode: "fixed", streams: "1", set: true, want: `"streams_operator_made":"1"`},
		{mode: "fresh", want: `"streams_operator_made":null`},
		{mode: "fixed", streams: "no", set: true, want: `"streams_operator_made":"no"`},
	} {
		t.Run(row.mode+" "+row.want, func(t *testing.T) {
			cmd := exec.Command(binary)
			cmd.Env = []string{
				"PORT=0",
				"ENVOY_LISTEN_HOST=127.0.0.1",
				"ENVOY_MACHINE_ID=naming-mode-" + row.mode,
				"NATS_URLS=nats://127.0.0.1:1",
				"ENVOY_API_TOKEN=" + listenerTestToken,
				"ENVOY_CONSUMER_NAMES=" + row.mode,
			}
			if row.set {
				cmd.Env = append(cmd.Env, "ENVOY_STREAMS_OPERATOR_MADE="+row.streams)
			}
			process := cmdtest.Start(t, "the listener", cmd)
			process.WaitForOutput(t, `"msg":"session consumer naming mode"`, `"consumer_names":"`+row.mode+`"`, row.want)
		})
	}
}

// An inherited socket on every interface is judged by the API auth fence as ENVOY_LISTEN_HOST=0.0.0.0
// is, though ENVOY_LISTEN_HOST is unset and would mean loopback: with no bearer, no OIDC pair and
// no ENVOY_API_ALLOW_UNAUTHENTICATED, the listener refuses to start and serves nothing.
func TestListenerRefusesAnInheritedSocketOnEveryInterfaceWithoutCredentials(t *testing.T) {
	t.Parallel()
	wildcard, err := net.Listen("tcp4", "0.0.0.0:0")
	if err != nil {
		t.Fatalf("listen on every interface: %v", err)
	}
	socket, err := wildcard.(*net.TCPListener).File()
	_ = wildcard.Close()
	if err != nil {
		t.Fatalf("take the listening socket's descriptor: %v", err)
	}
	t.Cleanup(func() { _ = socket.Close() })
	cmd := exec.Command(cmdtest.Build(t, "envoy-listener"))
	cmd.Env = []string{
		"ENVOY_MACHINE_ID=listen-fd-wildcard",
		"NATS_URLS=nats://" + testport.Refused(t),
		"ENVOY_LISTEN_FD=3",
	}
	cmd.ExtraFiles = []*os.File{socket}
	process := refusedStart(t, cmd)
	refusal := "ENVOY_LISTEN_FD=3, a socket listening on " + wildcard.Addr().String() + ", is not on loopback"
	if output := process.Output.String(); !strings.Contains(output, refusal) || !strings.Contains(output, "ENVOY_API_TOKEN") {
		t.Errorf("the listener did not refuse its start with %q, naming the credentials it needs:\n%s", refusal, output)
	}
}

// PORT, when set beside an inherited socket, must name the socket's port, and PORT=0 names none:
// the listener refuses to start, naming PORT and ENVOY_LISTEN_FD, and serves nothing.
func TestListenerRefusesAPortThatIsNotItsInheritedSocketsPort(t *testing.T) {
	t.Parallel()
	binary := cmdtest.Build(t, "envoy-listener")
	for name, port := range map[string]func(held *cmdtest.HeldPort) string{
		"another port": func(held *cmdtest.HeldPort) string { return strconv.Itoa(held.Port%65535 + 1) },
		"port zero":    func(*cmdtest.HeldPort) string { return "0" },
	} {
		t.Run(name, func(t *testing.T) {
			held := cmdtest.HoldPort(t)
			cmd := exec.Command(binary)
			cmd.Env = []string{
				"PORT=" + port(held),
				"ENVOY_LISTEN_HOST=127.0.0.1",
				"ENVOY_MACHINE_ID=listen-fd-port-mismatch",
				"NATS_URLS=nats://" + testport.Refused(t),
				"ENVOY_API_TOKEN=" + listenerTestToken,
			}
			held.Pass(cmd, "ENVOY_LISTEN_FD")
			process := refusedStart(t, cmd)
			setting, socket := "PORT="+port(held)+" ", "ENVOY_LISTEN_FD=3, a socket listening on "+held.Addr
			if output := process.Output.String(); !strings.Contains(output, setting) || !strings.Contains(output, socket) {
				t.Errorf("the listener did not refuse its start naming %q and %q:\n%s", setting, socket, output)
			}
		})
	}
}

// An ENVOY_LISTEN_FD that names something other than a listening socket refuses the start, naming
// the variable, and the listener binds nothing in its place: not PORT, which here names a port the
// test holds, so a bind would fail on it.
func TestListenerRefusesAListenFDThatIsNotASocketAndBindsNothing(t *testing.T) {
	t.Parallel()
	occupied, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("hold the port PORT names: %v", err)
	}
	t.Cleanup(func() { _ = occupied.Close() })
	notASocket, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(cmdtest.Build(t, "envoy-listener"))
	cmd.Env = []string{
		"PORT=" + strconv.Itoa(occupied.Addr().(*net.TCPAddr).Port),
		"ENVOY_LISTEN_HOST=127.0.0.1",
		"ENVOY_MACHINE_ID=listen-fd-not-a-socket",
		"NATS_URLS=nats://" + testport.Refused(t),
		"ENVOY_API_TOKEN=" + listenerTestToken,
		"ENVOY_LISTEN_FD=3",
	}
	cmd.ExtraFiles = []*os.File{notASocket}
	process := refusedStart(t, cmd)
	output := process.Output.String()
	if !strings.Contains(output, "ENVOY_LISTEN_FD=3 is not a socket") {
		t.Errorf("the listener did not refuse its start naming ENVOY_LISTEN_FD=3 and what is wrong with it:\n%s", output)
	}
	if strings.Contains(output, "address already in use") {
		t.Errorf("the listener bound PORT in the descriptor's place:\n%s", output)
	}
}

// refusedStart starts the listener cmd and waits for it to exit, and fails the test unless it
// exited 1 without ever saying it listens.
func refusedStart(t *testing.T, cmd *exec.Cmd) *cmdtest.Process {
	t.Helper()
	process := cmdtest.Start(t, "the listener", cmd)
	process.WaitExit(t, "its start")
	output := process.Output.String()
	if code := cmd.ProcessState.ExitCode(); code != 1 {
		t.Errorf("the listener exited %d, want 1:\n%s", code, output)
	}
	if strings.Contains(output, "envoy-listener listening") {
		t.Errorf("the listener served despite refusing its start:\n%s", output)
	}
	return process
}

// listeningAddr waits for the listener's "envoy-listener listening" line and returns its addr.
func listeningAddr(t *testing.T, process *cmdtest.Process) string {
	t.Helper()
	process.WaitForOutput(t, `"msg":"envoy-listener listening"`)
	for line := range strings.SplitSeq(process.Output.String(), "\n") {
		var record struct {
			Msg  string `json:"msg"`
			Addr string `json:"addr"`
		}
		if json.Unmarshal([]byte(line), &record) == nil && record.Msg == "envoy-listener listening" {
			return record.Addr
		}
	}
	t.Fatalf("the listener's output has no JSON listening line:\n%s", process.Output.String())
	return ""
}

// postListener calls a listener /v1 route as the test's shared-token caller and requires a 200.
func postListener(t *testing.T, port int, path, body string) {
	t.Helper()
	if status, answer := callListener(t, port, http.MethodPost, path, body); status != http.StatusOK {
		t.Fatalf("%s: status %d: %s", path, status, answer)
	}
}

// waitHealthy waits through the shared wait for the listener to log that it listens on its own
// loopback port, then for /healthz there to report "healthy", and fails the test when it never
// does. The socket the listener inherited is not readiness: the kernel queues connections on it
// from before the process starts, so a request there waits rather than fails until the process
// serves, and only its listening line says it does. Each request carries the shared wait's context
// (testwait.Context), so one that waits on a process that does not answer ends where the wait
// does, and no request has a bound of its own. /healthz answers 200 with "starting" from the
// moment the listener serves, before NATS connects and before the listener installs its SIGTERM
// handler, and a SIGTERM in that window kills the process without an ordered shutdown.
//
// A listener that exits during its start-up fails this wait at once, naming its exit status and
// its last output line, rather than being waited for until the test binary's own deadline: a
// process that has exited answers nothing, so every further poll reads the same closed port, and
// the wait's own give-up names neither the exit nor its reason. Either failure also names the
// last /healthz answer, so a listener still binding ("starting") reads differently from one
// whose dependency is down ("unhealthy", with the error that endpoint reports).
func (p *listenerProcess) waitHealthy(t *testing.T) {
	t.Helper()
	if addr, own := listeningAddr(t, p.Process), "127.0.0.1:"+strconv.Itoa(p.port); addr != own {
		_ = p.Cmd.Process.Kill()
		t.Fatalf("the listener logged that it listens on %s, not on its own %s:\n%s", addr, own, p.Output.String())
	}
	ctx := testwait.Context(t)
	url := "http://127.0.0.1:" + strconv.Itoa(p.port) + "/healthz"
	answer := "none: no request to /healthz was answered"
	// failIfExited ends the wait the moment the process is gone, which is the misreading this
	// helper exists to remove: without it a listener that died would be waited for until the
	// test binary's deadline and then reported as still running.
	failIfExited := func() {
		t.Helper()
		select {
		case <-p.Exited:
			// Exited closes only once the output is whole, so this read is final.
			output := p.Output.String()
			t.Fatalf("the listener exited during its start-up with %s; its last line was %q, and the last /healthz answer was %s:\n%s",
				p.Cmd.ProcessState, lastOutputLine(output), answer, output)
		default:
		}
	}
	testwait.Until(t, "the listener to answer /healthz healthy", func() (string, bool) {
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			t.Fatalf("build the /healthz request: %v", err)
		}
		response, err := http.DefaultClient.Do(request)
		if err == nil {
			var health struct {
				Status string `json:"status"`
				Error  string `json:"error"`
			}
			decodeErr := json.NewDecoder(response.Body).Decode(&health)
			_ = response.Body.Close()
			if decodeErr == nil && health.Status == "healthy" {
				return answer, true
			}
			if decodeErr == nil {
				answer = fmt.Sprintf("%d %q", response.StatusCode, health.Status)
				if health.Error != "" {
					answer += fmt.Sprintf(", error %q", health.Error)
				}
			} else {
				answer = fmt.Sprintf("%d, which is no health report: %v", response.StatusCode, decodeErr)
			}
		}
		failIfExited()
		return fmt.Sprintf("%s; the listener's last line was %q", answer, lastOutputLine(p.Output.String())), false
	})
}

// lastOutputLine is the final non-empty line of a process's output, the one a start-up that ended
// in log.Fatal wrote.
func lastOutputLine(output string) string {
	trimmed := strings.TrimRight(output, "\n")
	return trimmed[strings.LastIndexByte(trimmed, '\n')+1:]
}
