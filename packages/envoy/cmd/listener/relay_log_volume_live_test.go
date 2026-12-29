package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The normal build at the merge base is supplied by the person running the comparison; the test
// builds both head children through cmdtest. It skips in CI, which supplies no merge-base binary.
// Two main runs first establish a stable baseline. Both the ordinary lifecycle and its rebind
// window count every message, including new messages, over the union of message names. Each restart
// of the lifecycle finds an unconfirmed message: the first keeps the consumer, and the others make it
// again, since another pull request waits on it (leavePullWaiting). The separate ownership row compares tagged head's coalesced loss and gain with unmodified main's
// ordered loss: a per-link gate holds main's first durable re-creation on its original socket
// until both empty-pull hand-overs finish. Head's rebind is never gated and finishes with its loop
// held. Neither build may fail or retry the rebuild, merge whole and failed hand-over lines, or
// write a relay log record with the setting off.
func TestTheRelayLifecycleLogsAsMainWithTheRelayLogOff(t *testing.T) {
	// Not parallel: each window counts every line inside one minute of the legacy-subjects
	mainBinary := os.Getenv("ENVOY_LOG_VOLUME_MAIN_LISTENER")
	if mainBinary == "" {
		t.Skip("ENVOY_LOG_VOLUME_MAIN_LISTENER is required: the normal listener built at the merge base")
	}
	head := listenertest.Binary(t, listenertest.Build{})
	var baseline [2]volumeLifecycle
	for i := range baseline {
		t.Run(fmt.Sprintf("main baseline %d", i+1), func(t *testing.T) {
			baseline[i] = runVolumeLifecycle(t, mainBinary)
		})
	}
	compareVolume(t, "main baseline stability: ordinary lifecycle", baseline[0].ordinary, baseline[1].ordinary)
	compareVolume(t, "main baseline stability: rebind", baseline[0].rebind, baseline[1].rebind)
	t.Run("normal head lifecycle and rebind", func(t *testing.T) {
		got := runVolumeLifecycle(t, head)
		compareVolume(t, "ordinary lifecycle", baseline[0].ordinary, got.ordinary)
		compareVolume(t, "rebind", baseline[0].rebind, got.rebind)
	})
	var ordered, coalesced volumeCounts
	t.Run("main ordered loss", func(t *testing.T) {
		ordered = runVolumeOwnership(t, mainBinary, false)
	})
	t.Run("head coalesced loss", func(t *testing.T) {
		coalesced = runVolumeOwnership(t, moveListenerBinary(t), true)
	})
	compareVolume(t, "coalesced loss versus main's ordered loss", ordered, coalesced)
}

type volumeLifecycle struct{ ordinary, rebind volumeCounts }

// volumeCounts holds each listener's lines by message, in the order of the window's listeners.
type volumeCounts []map[string]int

type volumeWindow struct {
	listeners []*listenertest.Listener
	starts    []int
	late      []int
}

func openVolumeWindow(listeners ...*listenertest.Listener) volumeWindow {
	w := volumeWindow{listeners: listeners}
	for _, l := range listeners {
		w.starts, w.late = append(w.starts, len(l.Output.String())), append(w.late, 0)
	}
	return w
}

// volumeRestartsAgain is the line that a restart which keeps its consumer writes for each second that
// the unconfirmed message it had put back does not come, so its count says how long the server took.
const volumeRestartsAgain = "session relay restarts again: none of the unconfirmed messages its restart had the server put back came"

// close counts the window's lines, but for late's of volumeRestartsAgain at each listener.
func (w volumeWindow) close(t *testing.T) volumeCounts {
	t.Helper()
	counts := make(volumeCounts, len(w.listeners))
	for i, l := range w.listeners {
		counts[i] = map[string]int{}
		window := l.Output.String()[w.starts[i]:]
		t.Logf("complete measured log window, port %d:\n%s", l.Port, window)
		for _, record := range linesIn(l.Output.String(), relayLogRecord, nil) {
			t.Errorf("relay logging off wrote a record: %v", record)
		}
		for line := range strings.SplitSeq(strings.TrimSpace(window), "\n") {
			if line == "" {
				continue
			}
			message := volumeMessage(t, line)
			if message == legacySubjectsLogLine {
				t.Error("volume fixture crossed the next one-minute legacy-subjects reading")
			}
			counts[i][message]++
		}
		if counts[i][volumeRestartsAgain] -= w.late[i]; w.late[i] > 0 {
			t.Logf("port %d: not compared: %d of %q", l.Port, w.late[i], volumeRestartsAgain)
		}
	}
	return counts
}

var volumeTextStamp = regexp.MustCompile(`^\d{4}/\d{2}/\d{2} \d{2}:\d{2}:\d{2}(?:\.\d+)? `)
var volumeTextAttr = regexp.MustCompile(` [a-zA-Z_][a-zA-Z_0-9]*=`)

func volumeMessage(t *testing.T, line string) string {
	t.Helper()
	var record map[string]any
	if json.Unmarshal([]byte(line), &record) == nil {
		if message, ok := record["msg"].(string); ok {
			return message
		}
		t.Fatalf("a structured log line has no message: %s", line)
	}
	plain := volumeTextStamp.ReplaceAllString(line, "")
	if plain == line {
		t.Fatalf("unrecognized log line in the complete volume window: %s", line)
	}
	if attr := volumeTextAttr.FindStringIndex(plain); attr != nil {
		plain = plain[:attr[0]]
	}
	return plain
}

func compareVolume(t *testing.T, row string, main, head volumeCounts) {
	t.Helper()
	if len(main) != len(head) {
		t.Fatalf("%s: main's window holds %d listeners and head's %d", row, len(main), len(head))
	}
	for i := range main {
		compareListenerVolume(t, fmt.Sprintf("%s, listener %c", row, 'A'+i), main[i], head[i])
	}
}

func compareListenerVolume(t *testing.T, row string, main, head map[string]int) {
	t.Helper()
	union := map[string]struct{}{}
	for name := range main {
		union[name] = struct{}{}
	}
	for name := range head {
		union[name] = struct{}{}
	}
	for _, name := range slices.Sorted(func(yield func(string) bool) {
		for name := range union {
			if !yield(name) {
				return
			}
		}
	}) {
		if head[name] != main[name] {
			t.Errorf("%s: message %q: head=%d main=%d", row, name, head[name], main[name])
		}
	}
	t.Logf("%s complete counts: main=%v head=%v", row, main, head)
}

func startVolumeListener(t *testing.T, binary, uri, machine string, observe bool) *listenertest.Listener {
	t.Helper()
	interval := time.Hour
	for untilPhase(time.Now(), interval, sweepPhase(sweepPhaseSeed("session consumer sweep"), interval)) < 2*time.Minute {
		interval += time.Hour
	}
	l := listenertest.Start(t, listenertest.Options{Binary: binary, NATSURL: uri, MachineID: machine, Token: listenerTestToken, Observe: observe,
		Env: []string{"ENVOY_SESSION_CONSUMER_SWEEP_INTERVAL=" + interval.String()}})
	l.WaitForOutput(t, readyLine, `"msg":"`+legacySubjectsLogLine+`"`, `"msg":"legion wake report published"`)
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("complete volume listener log on port %d:\n%s", l.Port, l.Output.String())
		}
	})
	return l
}

func awaitVolumeLines(t *testing.T, l *listenertest.Listener, message string, where map[string]any, n int) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("%d %q line(s) on port %d matching %v", n, message, l.Port, where), func() (int, bool) {
		count := len(linesIn(l.Output.String(), message, where))
		return count, count >= n
	})
}

func runVolumeLifecycle(t *testing.T, binary string) volumeLifecycle {
	uri := testnats.URL(t)
	publisher := connectPublisher(t, uri)
	const machineA, machineB = "volume-a", "volume-b"
	a := startVolumeListener(t, binary, uri, machineA, false)
	b := startVolumeListener(t, binary, uri, machineB, false)
	window := openVolumeWindow(a, b)
	sessions := []*splitSession{{id: "ses_volume_one"}, {id: "ses_volume_two"}}
	for _, s := range sessions {
		s.first, s.second = "first of "+s.id, "second of "+s.id
		s.standIn = listenertest.StartStandIn(t, testnats.Connect(t, uri), s.id, s.rule)
		registerAsTheClientDoes(t, a.Port, consumerRegistration(s.id, "epoch-1"))
	}
	for _, s := range sessions {
		storeFor(t, publisher, contracts.LegacyAgentSubject(s.id), s.first)
		s.nextOf(t, s.first)
	}
	whole, _ := relayHandOverLines(relayCancelNewEpoch)
	restarts := func(s *splitSession, restart string, again bool, does func()) {
		before := sessionConsumerInfo(t, publisher, s.id).Created
		if again {
			leavePullWaiting(t, publisher.Conn, s.id)
		}
		does()
		requireMadeAgain(t, publisher, s.id, restart, before, again)
	}
	for earlier, again := range []bool{false, true} {
		for _, s := range sessions {
			awaitSessionConsumerStored(t, publisher.Conn, s.id)
			restartsAgain := func() int {
				return len(linesIn(a.Output.String(), volumeRestartsAgain, map[string]any{"session_id": s.id}))
			}
			before := restartsAgain()
			restarts(s, "a new epoch's restart", again, func() {
				registerAsTheClientDoes(t, a.Port, consumerRegistration(s.id, fmt.Sprintf("epoch-%d", earlier+2)))
				awaitVolumeLines(t, a, whole, map[string]any{"session_id": s.id, "reason": relayCancelNewEpoch.String()}, earlier+1)
				s.nextOf(t, s.first)
			})
			if !again {
				window.late[0] += restartsAgain() - before
			}
		}
	}
	for _, s := range sessions {
		storeFor(t, publisher, contracts.LegacyAgentSubject(s.id), s.second)
		s.nextOf(t, s.second)
	}
	const paused = "session relay paused: the session answered no frame within the receipt wait; it sends again after the pause backoff, or at once at a registration of the session, or at the edge a role claim, heard after the frame it paused on went out"
	const rewound = "session relay ends its pause probe and restarts at the ack floor"
	for _, s := range sessions {
		awaitVolumeLines(t, a, paused, map[string]any{"session_id": s.id}, 1)
		restarts(s, "the pause's restart", true, func() {
			registerAsTheClientDoes(t, a.Port, consumerRegistration(s.id, "epoch-3", pauseFollowedTopic))
			s.nextOf(t, s.first)
			s.nextOf(t, s.second)
		})
		awaitVolumeLines(t, a, rewound, map[string]any{"session_id": s.id, "cause": relayRewindWakeFilterChanged.String()}, 1)
	}
	for _, s := range sessions {
		awaitSessionConsumerStored(t, publisher.Conn, s.id)
		restarts(s, "the next listener's start", true, func() {
			registerAsTheClientDoes(t, b.Port, consumerRegistration(s.id, "epoch-3"))
			awaitVolumeLines(t, a, whole, map[string]any{"session_id": s.id, "reason": relayCancelNotOurs.String()}, 1)
			s.nextOf(t, s.first)
		})
	}
	ordinary := window.close(t)
	window = openVolumeWindow(a, b)
	if err := publisher.JS().DeleteConsumer(bus.Stream, bus.ListenerDurable(machineA), natsgo.Context(testwait.Context(t))); err != nil {
		t.Fatal(err)
	}
	awaitRelaying(t, a, []bool{true, false, true})
	a.WaitForOutput(t, `"msg":"self-health recovered"`)
	const after = "ses_volume_after_rebind"
	standIn := listenertest.StartStandIn(t, testnats.Connect(t, uri), after, listenertest.Done)
	registerAsTheClientDoes(t, a.Port, consumerRegistration(after, "epoch-1"))
	requireFrameOf(t, standIn, publisher, after, "a frame after the rebind")
	awaitVolumeSettled(t, publisher, after)
	return volumeLifecycle{ordinary: ordinary, rebind: window.close(t)}
}

func awaitVolumeSettled(t *testing.T, publisher *bus.Client, sessionID string) {
	t.Helper()
	testwait.Until(t, sessionID+" to have completed its frames and hold an empty pull", func() (string, bool) {
		info := sessionConsumerInfo(t, publisher, sessionID)
		return fmt.Sprintf("pending=%d ack_pending=%d waiting=%d", info.NumPending, info.NumAckPending, info.NumWaiting), info.NumPending == 0 && info.NumAckPending == 0 && info.NumWaiting > 0
	})
}

func runVolumeOwnership(t *testing.T, binary string, coalesced bool) volumeCounts {
	uri := testnats.URL(t)
	publisher := connectPublisher(t, uri)
	const machine = "volume-ownership"
	durable := bus.ListenerDurable(machine)
	listenerURI := uri
	var gate *volumeGate
	if !coalesced {
		gate = startVolumeGate(t, uri, durable)
		listenerURI = gate.url
	}
	l := startVolumeListener(t, binary, listenerURI, machine, coalesced)
	sessionIDs := []string{"ses_volume_empty_one", "ses_volume_empty_two"}
	standIns := map[string]*listenertest.StandIn{}
	for _, sessionID := range sessionIDs {
		standIns[sessionID] = listenertest.StartStandIn(t, testnats.Connect(t, uri), sessionID, listenertest.Done)
		registerAsTheClientDoes(t, l.Port, consumerRegistration(sessionID, "epoch-1"))
		requireFrameOf(t, standIns[sessionID], publisher, sessionID, "completed work before the binding is lost")
		awaitVolumeSettled(t, publisher, sessionID)
	}
	window := openVolumeWindow(l)
	var drain listenertest.Hold
	if coalesced {
		drain = l.Control.Arm(t, barrierListenerBeforeOwnershipDrain, listenertest.Selector{})
	}
	registerAsTheClientDoes(t, l.Port, consumerRegistration(sessionIDs[0], "epoch-1"))
	if coalesced {
		l.Control.AwaitReached(t, 0, drain)
	} else {
		gate.arm()
	}
	if err := publisher.JS().DeleteConsumer(bus.Stream, durable, natsgo.Context(testwait.Context(t))); err != nil {
		t.Fatal(err)
	}
	whole, failed := relayHandOverLines(relayCancelBindingLost)
	if coalesced {
		awaitRelaying(t, l, []bool{true, false, true})
		l.WaitForOutput(t, `"msg":"self-health recovered"`)
		l.Control.Release(t, drain.ID)
	} else {
		testwait.Receive(t, "main's first durable re-creation to be held on its original link", gate.reached)
		ctx, cancel := context.WithTimeout(testwait.Context(t), 5*time.Second)
		settled := false
		for !settled && ctx.Err() == nil {
			settled = len(linesIn(l.Output.String(), "session relays follow the durable binding", map[string]any{"relaying": false})) == 1 &&
				len(linesIn(l.Output.String(), whole, map[string]any{"reason": relayCancelBindingLost.String()})) == len(sessionIDs)
			if !settled {
				select {
				case <-ctx.Done():
				case <-time.After(10 * time.Millisecond):
				}
			}
		}
		cancel()
		gate.release()
		if !settled {
			t.Fatal("main's loss and both whole hand-overs did not finish within the original create request's budget; released its original bytes without replay")
		}
		awaitRelaying(t, l, []bool{true, false, true})
		l.WaitForOutput(t, `"msg":"self-health recovered"`)
	}
	for _, sessionID := range sessionIDs {
		awaitVolumeLines(t, l, whole, map[string]any{"session_id": sessionID, "reason": relayCancelBindingLost.String()}, 1)
	}
	for _, sessionID := range sessionIDs {
		requireFrameOf(t, standIns[sessionID], publisher, sessionID, "completed work after the rebind")
		awaitVolumeSettled(t, publisher, sessionID)
	}
	output := l.Output.String()[window.starts[0]:]
	if bad := linesIn(output, failed, nil); len(bad) != 0 {
		t.Errorf("empty-pull retirement wrote failed rather than whole hand-over lines: %v", bad)
	}
	if wholeLines := linesIn(output, whole, map[string]any{"reason": relayCancelBindingLost.String()}); len(wholeLines) != len(sessionIDs) {
		t.Errorf("empty-pull retirement wrote %d whole hand-over lines, want %d: %v", len(wholeLines), len(sessionIDs), wholeLines)
	}
	if started := linesIn(output, "self-health rebuild started", nil); len(started) != 1 {
		t.Errorf("the rebind wrote %d rebuild-started events, want one with no retry: %v", len(started), started)
	}
	for _, line := range []string{"self-health rebuild failed", "subscribe failed, retrying"} {
		if strings.Contains(output, line) {
			t.Errorf("the gate introduced a rebuild failure or retry: %s", output)
		}
	}
	return window.close(t)
}
