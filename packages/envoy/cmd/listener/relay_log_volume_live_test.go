package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The normal build at the merge base is supplied by the person running the comparison; the test
// builds both head children through cmdtest. It skips in CI, which supplies no merge-base binary.
// Two main runs establish a stable baseline. Main has held a receive lease since #2404, so every
// binary here holds one, and its rebind keeps its term. The ordinary lifecycle does not change,
// except that the head's hand-over of a session that moved says whether the consumer it pulled
// from still stands, in one of two lines where main writes one; the head's counts fold both into
// main's line. Once the durable is rebuilt, the normal and observed core builds must also have the
// same log volume.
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
			baseline[i] = runVolumeLifecycle(t, mainBinary, false, false)
		})
	}
	compareVolume(t, "main baseline stability: ordinary lifecycle", baseline[0].ordinary, baseline[1].ordinary)
	compareVolume(t, "main baseline stability: rebind", baseline[0].rebind, baseline[1].rebind)
	t.Run("normal head lifecycle and rebind", func(t *testing.T) {
		got := runVolumeLifecycle(t, head, false, true)
		compareVolume(t, "ordinary lifecycle with a receive lease", baseline[0].ordinary, got.ordinary)
		t.Run("observed core", func(t *testing.T) {
			observed := runVolumeLifecycle(t, moveListenerBinary(t), true, true)
			compareVolume(t, "ordinary lifecycle with observation", got.ordinary, observed.ordinary)
			compareVolume(t, "same-term rebind with observation", got.rebind, observed.rebind)
		})
	})
	t.Run("head coalesced loss", func(t *testing.T) {
		t.Logf("complete coalesced receive-term loss counts: %v", runVolumeOwnership(t, moveListenerBinary(t)))
	})
}

type volumeLifecycle struct{ ordinary, rebind map[string]int }

type volumeWindow struct {
	listeners []*listenertest.Listener
	starts    []int
}

func openVolumeWindow(listeners ...*listenertest.Listener) volumeWindow {
	w := volumeWindow{listeners: listeners}
	for _, l := range listeners {
		w.starts = append(w.starts, len(l.Output.String()))
	}
	return w
}

func (w volumeWindow) close(t *testing.T) map[string]int {
	t.Helper()
	counts := map[string]int{}
	for i, l := range w.listeners {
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
			if message == "" {
				continue
			}
			if message == legacySubjectsLogLine {
				t.Error("volume fixture crossed the next one-minute legacy-subjects reading")
			}
			counts[message]++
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
			if message == censusRecordMessage {
				return ""
			}
			return message
		}
		if event, ok := record["event"].(string); ok && record["message"] == event {
			return ""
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

func compareVolume(t *testing.T, row string, main, head map[string]int) {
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
	awaitVolumeLinesOf(t, l, []string{message}, where, n)
}

func awaitVolumeLinesOf(t *testing.T, l *listenertest.Listener, messages []string, where map[string]any, n int) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("%d line(s) of %q on port %d matching %v", n, messages, l.Port, where), func() (int, bool) {
		count := 0
		for _, message := range messages {
			count += len(linesIn(l.Output.String(), message, where))
		}
		return count, count >= n
	})
}

func movedLines(head bool) []string {
	if !head {
		whole, _ := relayHandOverLines(relayCancelNewEpoch)
		return []string{whole}
	}
	madeAgain, _ := relayHandOverLines(relayCancelNotOurs)
	return []string{relayMovedGiveBackLine, madeAgain}
}

func asMainsMovedLine(counts map[string]int) map[string]int {
	whole, _ := relayHandOverLines(relayCancelNewEpoch)
	folded := maps.Clone(counts)
	for _, line := range movedLines(true) {
		if n, ok := folded[line]; ok {
			folded[whole] += n
			delete(folded, line)
		}
	}
	return folded
}

func runVolumeLifecycle(t *testing.T, binary string, observe, head bool) volumeLifecycle {
	uri := testnats.URL(t)
	publisher := connectPublisher(t, uri)
	const machineA, machineB = "volume-a", "volume-b"
	a := startVolumeListener(t, binary, uri, machineA, observe)
	b := startVolumeListener(t, binary, uri, machineB, observe)
	a.WaitForOutput(t, `"msg":"durable receiving"`)
	b.WaitForOutput(t, `"msg":"durable receiving"`)
	window := openVolumeWindow(a, b)
	sessions := []*splitSession{{id: "ses_volume_one"}, {id: "ses_volume_two"}}
	for _, s := range sessions {
		s.first, s.second = "first of "+s.id, "second of "+s.id
		s.standIn = listenertest.StartStandIn(t, testnats.Connect(t, uri), s.id, s.rule)
		registerAsTheClientDoes(t, a.Port, consumerRegistration(s.id, "epoch-1"))
	}
	for _, s := range sessions {
		publishSeq(t, publisher, s.id, s.first)
		s.nextOf(t, s.first)
	}
	whole, _ := relayHandOverLines(relayCancelNewEpoch)
	for _, s := range sessions {
		awaitSessionConsumerStored(t, publisher.Conn, s.id)
		registerAsTheClientDoes(t, a.Port, consumerRegistration(s.id, "epoch-2"))
		awaitVolumeLines(t, a, whole, map[string]any{"session_id": s.id, "reason": relayCancelNewEpoch.String()}, 1)
		s.nextOf(t, s.first)
	}
	for _, s := range sessions {
		publishSeq(t, publisher, s.id, s.second)
		s.nextOf(t, s.second)
	}
	const paused = "session relay paused: the session answered no frame within the receipt wait; it sends again after the pause backoff, or at once at a registration of the session, or at the edge a role claim, heard after the frame it paused on went out"
	const rewound = "session relay ends its pause probe and restarts at the ack floor"
	for _, s := range sessions {
		awaitVolumeLines(t, a, paused, map[string]any{"session_id": s.id}, 1)
		registerAsTheClientDoes(t, a.Port, consumerRegistration(s.id, "epoch-2", pauseFollowedTopic))
		s.nextOf(t, s.first)
		s.nextOf(t, s.second)
		awaitVolumeLines(t, a, rewound, map[string]any{"session_id": s.id, "cause": relayRewindWakeFilterChanged.String()}, 1)
	}
	for _, s := range sessions {
		awaitSessionConsumerStored(t, publisher.Conn, s.id)
		registerAsTheClientDoes(t, b.Port, consumerRegistration(s.id, "epoch-2"))
		awaitVolumeLinesOf(t, a, movedLines(head), map[string]any{"session_id": s.id, "reason": relayCancelNotOurs.String()}, 1)
		s.nextOf(t, s.first)
	}
	ordinary := window.close(t)
	if head {
		ordinary = asMainsMovedLine(ordinary)
	}
	window = openVolumeWindow(a, b)
	if err := publisher.JS().DeleteConsumer(bus.Stream, bus.ListenerDurable(machineA), natsgo.Context(testwait.Context(t))); err != nil {
		t.Fatal(err)
	}
	awaitRelaying(t, a, []bool{true})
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

func runVolumeOwnership(t *testing.T, binary string) map[string]int {
	uri := testnats.URL(t)
	publisher := connectPublisher(t, uri)
	const machine = "volume-ownership"
	l := startVolumeListener(t, binary, uri, machine, true)
	sessionIDs := []string{"ses_volume_empty_one", "ses_volume_empty_two"}
	standIns := map[string]*listenertest.StandIn{}
	for _, sessionID := range sessionIDs {
		standIns[sessionID] = listenertest.StartStandIn(t, testnats.Connect(t, uri), sessionID, listenertest.Done)
		registerAsTheClientDoes(t, l.Port, consumerRegistration(sessionID, "epoch-1"))
		requireFrameOf(t, standIns[sessionID], publisher, sessionID, "completed work before the binding is lost")
		awaitVolumeSettled(t, publisher, sessionID)
	}
	window := openVolumeWindow(l)
	drain := l.Control.Arm(t, barrierListenerBeforeOwnershipDrain, listenertest.Selector{})
	registerAsTheClientDoes(t, l.Port, consumerRegistration(sessionIDs[0], "epoch-1"))
	l.Control.AwaitReached(t, 0, drain)
	reason := relayCancelTermEnded.String()
	state, err := publisher.JS().KeyValue(bus.ListenerStateBucket)
	if err != nil {
		t.Fatal(err)
	}
	if err := state.Delete(bus.ListenerLeaseKey(machine)); err != nil {
		t.Fatalf("end the old receive term: %v", err)
	}
	whole, failed := relayHandOverLines(relayCancelTermEnded)
	awaitRelaying(t, l, []bool{true, false, true})
	awaitVolumeLines(t, l, "durable receiving", nil, 2)
	l.Control.Release(t, drain.ID)
	for _, sessionID := range sessionIDs {
		awaitVolumeLines(t, l, whole, map[string]any{"session_id": sessionID, "reason": reason}, 1)
	}
	for _, sessionID := range sessionIDs {
		requireFrameOf(t, standIns[sessionID], publisher, sessionID, "completed work after the rebind")
		awaitVolumeSettled(t, publisher, sessionID)
	}
	output := l.Output.String()[window.starts[0]:]
	if bad := linesIn(output, failed, nil); len(bad) != 0 {
		t.Errorf("empty-pull retirement wrote failed rather than whole hand-over lines: %v", bad)
	}
	if wholeLines := linesIn(output, whole, map[string]any{"reason": reason}); len(wholeLines) != len(sessionIDs) {
		t.Errorf("empty-pull retirement wrote %d whole hand-over lines, want %d: %v", len(wholeLines), len(sessionIDs), wholeLines)
	}
	if started := linesIn(output, "self-health rebuild started", nil); len(started) != 0 {
		t.Errorf("the hand-over wrote %d rebuild-started events, want none: %v", len(started), started)
	}
	for _, line := range []string{"self-health rebuild failed", "subscribe failed, retrying"} {
		if strings.Contains(output, line) {
			t.Errorf("the gate introduced a rebuild failure or retry: %s", output)
		}
	}
	return window.close(t)
}
