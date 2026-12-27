package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	windowBetweenListeners = "between-listeners"
	windowSessionEnd       = "session-end"
	windowTwoInOne         = "two-between-looks"
	windowTwoListeners     = "two-listeners"
	windowSameBinding      = "same-binding"
	windowFirstConsumer    = "first-consumer"
)

const (
	restartWindowsBegin = "<!-- restart-count-windows:begin -->"
	restartWindowsEnd   = "<!-- restart-count-windows:end -->"
)

type restartRow struct {
	name   string
	window string
	play   func(t *testing.T, r *restartRig)
	want   []countedRestart
}

type countedRestart struct {
	reason  string
	from    restartStep
	raises  bool
	noRelay bool
}

type restartStep int

const (
	byStart restartStep = iota
	byRegistration
	byRepair
	beforeRow
)

type restartRig struct {
	*landedCreateRig
	mode     consumernames.Mode
	counts   map[string]float64
	wrote    int
	boundary uint64
	relayID  string
	read     map[restartStep]uint64
}

func newRestartRig(t *testing.T, mode consumernames.Mode) *restartRig {
	t.Helper()
	landed, _ := newLandedCreateRig(t, mode)
	r := &restartRig{landedCreateRig: landed, mode: mode, read: map[restartStep]uint64{}}
	r.starts(t)
	r.counts, r.wrote, r.read[beforeRow] = r.reasons(t), len(r.recreatedRecords()), r.read[byStart]
	view, _ := r.relayOf(landedCreateSession)
	r.boundary, r.relayID = view.boundary, view.id
	return r
}

func (r *restartRig) reads(t *testing.T, step restartStep) {
	t.Helper()
	_, r.read[step] = storeAs(t, r.relayRig, "ses_restart_reading", "reading-")
}

func (r *restartRig) reasons(t *testing.T) map[string]float64 {
	t.Helper()
	return seriesOf(t, chainMetrics(r.met)(t), consumerRestartsMetric)
}

func (r *restartRig) since(t *testing.T) map[string]float64 {
	t.Helper()
	since := map[string]float64{}
	for labels, count := range r.reasons(t) {
		if counted := count - r.counts[labels]; counted != 0 {
			since[strings.TrimSuffix(strings.TrimPrefix(labels, `reason="`), `"`)] = counted
		}
	}
	return since
}

func (r *restartRig) recreatedRecords() []map[string]any {
	return relayRecordsIn(r.lines.String(), relayEventConsumerRecreated, map[string]any{"session_id": landedCreateSession})
}

func (r *restartRig) requireCounted(t *testing.T, what string, want []countedRestart, readings []uint64) {
	t.Helper()
	counts := map[string]float64{}
	for _, restart := range want {
		counts[restart.reason]++
	}
	if got := r.since(t); !maps.Equal(got, counts) {
		t.Errorf("%s: %s counted %v, want %v", what, consumerRestartsMetric, got, counts)
	}
	wrote := r.recreatedRecords()[r.wrote:]
	if len(wrote) != len(want) {
		t.Errorf("%s: the relay log holds %d new consumer_recreated records, want %d, one for each count: %v", what, len(wrote), len(want), wrote)
		return
	}
	for i, got := range wrote {
		relay, run, boundary := r.relayID, r.run.id, r.boundary
		switch {
		case want[i].raises:
			boundary = readings[i]
		case want[i].noRelay:
			relay, run, boundary = "", "", 0
		}
		if got["relay_id"] != relay || got["run_id"] != run || got["last_seq"] != float64(readings[i]) || got["boundary"] != float64(boundary) {
			t.Errorf("%s: record %d says relay %v, run %v, last_seq %v and boundary %v, want %s, %s, %d and %d", what, i+1,
				got["relay_id"], got["run_id"], got["last_seq"], got["boundary"], relay, run, readings[i], boundary)
		}
	}
}

func (r *restartRig) readings(want []countedRestart) []uint64 {
	readings := make([]uint64, len(want))
	for i, restart := range want {
		readings[i] = r.read[restart.from]
	}
	return readings
}

func (r *restartRig) starts(t *testing.T) landedRestart {
	t.Helper()
	r.reads(t, byStart)
	next := r.restart(t)
	if next.pull == nil {
		next = r.restart(t)
	}
	if next.pull == nil {
		t.Fatalf("the relay's start = %+v, want a pull", next)
	}
	testwait.Until(t, "the relay to have each message acknowledged", func() (string, bool) {
		info := r.info(t)
		if info.NumPending == 0 && info.NumAckPending == 0 {
			return "none left", true
		}
		msg, err := next.pull.Next(testwait.Context(t))
		if err != nil || msg.Ack() != nil {
			t.Fatalf("acknowledge a message of the start: %v", err)
		}
		return fmt.Sprintf("%d pending, %d awaiting", info.NumPending, info.NumAckPending), false
	})
	next.pull.Stop()
	testwait.Until(t, "the start's pull request to end", func() (int, bool) { waiting := r.info(t).NumWaiting; return waiting, waiting == 0 })
	return next
}

func (r *restartRig) holdsMessage(t *testing.T) {
	t.Helper()
	storeAs(t, r.relayRig, landedCreateSession, "held-")
	pull := r.pullNow(t)
	if _, err := pull.Next(testwait.Context(t)); err != nil {
		t.Fatalf("take a message with no answer: %v", err)
	}
	pull.Stop()
	testwait.Until(t, "the consumer to hold a message with no answer and no pull request", func() (string, bool) {
		info := r.info(t)
		return fmt.Sprintf("%d messages, %d requests", info.NumAckPending, info.NumWaiting), info.NumAckPending > 0 && info.NumWaiting == 0
	})
}

func (r *restartRig) registers(t *testing.T) {
	t.Helper()
	r.reads(t, byRegistration)
	r.subscribe(t, consumerRegistration(landedCreateSession, "epoch-1"))
}

func (r *restartRig) replacedElsewhere(t *testing.T) {
	t.Helper()
	r.holdsMessage(t)
	r.replaceElsewhere(t, r.mode)
}

func (r *restartRig) vanishes(t *testing.T) {
	t.Helper()
	if err := r.harness.client.JS().DeleteConsumer(bus.Stream, r.info(t).Name); err != nil {
		t.Fatalf("delete the session's consumer: %v", err)
	}
}

func (r *restartRig) findsNone(t *testing.T) {
	t.Helper()
	if found := r.restart(t); found.pull != nil || found.outcome != relayEnded {
		t.Fatalf("the plant did not take: the relay's start on no consumer = %+v, want it paused", found)
	}
}

func (r *restartRig) takesOver() { r.relays.looks.forget(landedCreateSession) }

func (r *restartRig) recordNow(t *testing.T) session.SessionEntry {
	t.Helper()
	entry, err := r.harness.sessions.Get(landedCreateSession)
	if err != nil {
		t.Fatalf("read the session's record: %v", err)
	}
	return entry
}

func (r *restartRig) ends(t *testing.T) {
	t.Helper()
	if err := r.harness.sessions.Delete(testwait.Context(t), landedCreateSession); err != nil {
		t.Fatalf("delete the session's record: %v", err)
	}
}

func (r *restartRig) deletes(t *testing.T) {
	t.Helper()
	if done := r.deps.consumers.tryDelete(testwait.Context(t), r.deps, landedCreateSession, nil); done != consumerDeleted {
		t.Fatalf("the delete ended %v, want the consumer deleted", done)
	}
}

func (r *restartRig) returnsElsewhere(t *testing.T, entry session.SessionEntry) {
	t.Helper()
	if err := r.harness.sessions.Put(landedCreateSession, entry); err != nil {
		t.Fatalf("register the session through another process of the machine: %v", err)
	}
}

func (r *restartRig) sweeps(t *testing.T, sweep *sessionConsumerSweep) {
	t.Helper()
	r.vanishes(t)
	interval := time.Minute
	ctx, cancel := context.WithCancel(context.Background())
	done := startSessionConsumerSweep(ctx, r.fake, r.deps.consumers, r.deps, sweep, r.harness.sessions, interval, 0)
	defer func() {
		cancel()
		testwait.Receive(t, "the sweep's timer to stop", done)
	}()
	loop := &sweepLoop{clock: r.fake}
	loop.intervals(t, 2)
	if !r.relays.looks.remembers(landedCreateSession) {
		t.Fatal("the listener forgot the session before the second retry of its delete")
	}
	loop.intervals(t, 1)
}

func restartRows() []restartRow {
	const redeliver, lost, repair, other = consumerRestartRedeliver, consumerRestartLost, consumerRestartRepair, metrics.Other
	return []restartRow{
		{name: "the relay starts again and keeps the consumer", play: func(t *testing.T, r *restartRig) { r.starts(t); r.starts(t) }},
		{name: "the relay's restart replaces the consumer", want: []countedRestart{{reason: redeliver, raises: true}}, play: func(t *testing.T, r *restartRig) { r.holdsMessage(t); r.starts(t) }},
		{name: "the relay's first start replaces the consumer it reads", want: []countedRestart{{reason: redeliver, raises: true}}, play: func(t *testing.T, r *restartRig) {
			r.takesOver()
			r.holdsMessage(t)
			r.starts(t)
		}},
		{name: "a registration makes the consumer that vanished", want: []countedRestart{{reason: lost, from: byRegistration}}, play: func(t *testing.T, r *restartRig) { r.vanishes(t); r.registers(t) }},
		{name: "the relay finds none, and a registration makes one", want: []countedRestart{{reason: lost, from: byRegistration}}, play: func(t *testing.T, r *restartRig) { r.vanishes(t); r.findsNone(t); r.registers(t) }},
		{name: "the relay's first look finds none, and a registration makes one", want: []countedRestart{{reason: lost, from: byRegistration}}, play: func(t *testing.T, r *restartRig) {
			r.takesOver()
			r.vanishes(t)
			r.findsNone(t)
			r.registers(t)
		}},
		{name: "the relay is told of none, and then finds the same consumer", play: func(t *testing.T, r *restartRig) {
			r.deps.consumers.consumers.SetInfoFault(func(string) error { return bus.ErrSessionConsumerNotFound })
			r.findsNone(t)
			r.deps.consumers.consumers.SetInfoFault(nil)
			r.starts(t)
		}},
		{name: "another process replaces the consumer, and the relay finds it", want: []countedRestart{{reason: other}}, play: func(t *testing.T, r *restartRig) { r.replacedElsewhere(t); r.starts(t) }},
		{name: "another process replaces the consumer, and a registration finds it", want: []countedRestart{{reason: other}}, play: func(t *testing.T, r *restartRig) { r.replacedElsewhere(t); r.registers(t) }},
		{name: "a repair makes the consumer that vanished during a registration", want: []countedRestart{{reason: repair, from: byRepair}}, play: func(t *testing.T, r *restartRig) {
			r.deps.consumers.afterRepairPlan = func() { r.deps.consumers.afterRepairPlan = nil; r.vanishes(t); r.reads(t, byRepair) }
			r.registers(t)
		}},
		{name: "a repair makes the consumer, and the session ends before any relay of it ran", want: []countedRestart{{reason: repair, from: byRepair, noRelay: true}}, play: func(t *testing.T, r *restartRig) {
			r.takesOver()
			r.registers(t)
			r.vanishes(t)
			r.reads(t, byRepair)
			r.deps.consumers.repairRegistered(testwait.Context(t), r.deps, landedCreateSession, 0, repairAfterRegistration)
			r.ends(t)
			r.deletes(t)
		}},
		{name: "a repair after a delete makes the consumer", want: []countedRestart{{reason: repair, from: byRepair}}, play: func(t *testing.T, r *restartRig) {
			entry := r.recordNow(t)
			r.ends(t)
			r.deps.consumers.beforeDeleteRepair = func(string) {
				r.deps.consumers.beforeDeleteRepair = nil
				r.returnsElsewhere(t, entry)
				r.reads(t, byRepair)
			}
			r.deletes(t)
		}},
		{name: "a delete finds the consumer that another process made", want: []countedRestart{{reason: other, from: beforeRow}}, play: func(t *testing.T, r *restartRig) { r.replacedElsewhere(t); r.ends(t); r.deletes(t) }},
		{name: "a delete reads the consumer and fails, and its retry finds none", want: []countedRestart{{reason: other, from: beforeRow}}, play: func(t *testing.T, r *restartRig) {
			r.replacedElsewhere(t)
			made := r.info(t).Name
			r.ends(t)
			r.deps.consumers.consumers.SetDeleteSendFault(func(string) error { return errors.New("the delete was not sent") })
			if done := r.deps.consumers.tryDelete(testwait.Context(t), r.deps, landedCreateSession, nil); done != consumerFailed {
				t.Fatalf("the plant did not take: the first delete ended %v, want a failure", done)
			}
			r.deps.consumers.consumers.SetDeleteSendFault(nil)
			if err := r.harness.client.JS().DeleteConsumer(bus.Stream, made); err != nil {
				t.Fatalf("delete the consumer before the retry: %v", err)
			}
			r.deletes(t)
		}},
		{name: "a registration and then a repair make the consumer before the relay's next start", want: []countedRestart{{reason: lost, from: byRegistration}, {reason: repair, from: byRepair}}, play: func(t *testing.T, r *restartRig) {
			r.vanishes(t)
			r.registers(t)
			r.vanishes(t)
			r.reads(t, byRepair)
			r.deps.consumers.repairRegistered(testwait.Context(t), r.deps, landedCreateSession, 0, repairAfterRegistration)
		}},
		{name: "a registration makes the consumer, the session ends, and another listener deletes it", want: []countedRestart{{reason: lost, from: byRegistration}}, play: func(t *testing.T, r *restartRig) {
			r.vanishes(t)
			r.registers(t)
			r.ends(t)
			r.sweeps(t, nil)
		}},
		{name: "a registration makes the consumer, and the session ends once the hub refuses this listener its consumers", want: []countedRestart{{reason: lost, from: byRegistration}}, play: func(t *testing.T, r *restartRig) {
			r.vanishes(t)
			r.registers(t)
			r.ends(t)
			r.deps.consumers.grantMu.Lock()
			r.deps.consumers.noGrantUntil = r.fake.Now().Add(24 * time.Hour)
			r.deps.consumers.grantMu.Unlock()
			r.sweeps(t, newSessionConsumerSweep(nil, r.deps.consumers, r.harness.sessions, r.deps, r.relays, r.harness.config.logger))
		}},
		{name: "the session moves away and back", play: func(t *testing.T, r *restartRig) {
			registeredElsewhere(t, r.outcomeRig, landedCreateSession)
			r.replacedElsewhere(t)
			r.registers(t)
		}},
		{name: "the session moves away and back, and this listener hears neither change", play: func(t *testing.T, r *restartRig) {
			r.relays.stopChange()
			registeredElsewhere(t, r.outcomeRig, landedCreateSession)
			r.replacedElsewhere(t)
			r.registers(t)
		}},
		{name: "a move heard only after the return keeps what the return found", want: []countedRestart{{reason: other}}, play: func(t *testing.T, r *restartRig) {
			r.relays.stopChange()
			moves := make(chan session.Change, 8)
			t.Cleanup(r.harness.sessions.OnChange(func(change session.Change) {
				if change.Entry != nil && change.Entry.MachineID == elsewhereMachine {
					moves <- change
				}
			}))
			registeredElsewhere(t, r.outcomeRig, landedCreateSession)
			r.registers(t)
			r.relays.onChange(testwait.Receive(t, "the change of the move", moves))
			r.replacedElsewhere(t)
			r.starts(t)
		}},
		{name: "the session ends, its consumer is deleted, and it registers again", play: func(t *testing.T, r *restartRig) { r.ends(t); r.deletes(t); r.registers(t) }},
		{name: "the session ends, another listener deletes its consumer, and it registers again", play: func(t *testing.T, r *restartRig) { r.vanishes(t); r.ends(t); r.registers(t) }},
		{name: "the session ends and comes back through another process of the machine", play: func(t *testing.T, r *restartRig) {
			entry := r.recordNow(t)
			r.ends(t)
			r.replacedElsewhere(t)
			r.returnsElsewhere(t, entry)
			r.starts(t)
		}},
		{name: "a replacement between two listeners' looks is missed", window: windowBetweenListeners, play: func(t *testing.T, r *restartRig) {
			r.replacedElsewhere(t)
			r.takesOver()
			r.starts(t)
		}},
		{name: "a replacement before the session's end is missed once its consumer is gone", window: windowSessionEnd, play: func(t *testing.T, r *restartRig) {
			r.replacedElsewhere(t)
			r.ends(t)
			r.vanishes(t)
			r.deletes(t)
		}},
		{name: "a replacement across the session's end and return is missed", window: windowSessionEnd, play: func(t *testing.T, r *restartRig) {
			r.replacedElsewhere(t)
			r.ends(t)
			r.registers(t)
		}},
		{name: "two replacements between two looks count as one", window: windowTwoInOne, want: []countedRestart{{reason: other}}, play: func(t *testing.T, r *restartRig) {
			r.replacedElsewhere(t)
			r.replacedElsewhere(t)
			r.starts(t)
		}},
		{name: "a replacement that the listener of an unheard move counted counts again", window: windowTwoListeners, want: []countedRestart{{reason: other}}, play: func(t *testing.T, r *restartRig) {
			entry := r.recordNow(t)
			r.relays.stopChange()
			registeredElsewhere(t, r.outcomeRig, landedCreateSession)
			r.replacedElsewhere(t)
			r.returnsElsewhere(t, entry)
			r.starts(t)
		}},
		{name: "a session's first consumer counts where the relay looked before it was made", window: windowFirstConsumer, want: []countedRestart{{reason: lost, from: byRegistration}}, play: func(t *testing.T, r *restartRig) {
			entry := r.recordNow(t)
			r.ends(t)
			r.deletes(t)
			r.returnsElsewhere(t, entry)
			r.findsNone(t)
			r.registers(t)
		}},
	}
}

func TestTheRestartCountInEachOrderOfTheLooks(t *testing.T) {
	t.Parallel()
	for _, mode := range []consumernames.Mode{consumernames.ModeFixed, consumernames.ModeFresh} {
		for _, row := range restartRows() {
			t.Run(fmt.Sprintf("names %s, %s", mode, row.name), func(t *testing.T) {
				t.Parallel()
				r := newRestartRig(t, mode)
				row.play(t, r)
				readings := r.readings(row.want)
				if _, err := r.harness.sessions.Get(landedCreateSession); err == nil {
					owed := len(r.recreatedRecords()) == r.wrote
					r.starts(t)
					if owed {
						readings = r.readings(row.want)
					}
					r.requireCounted(t, "after the relay's start", row.want, readings)
					r.ends(t)
					r.relays.runExited(r.run, relayCancelSessionGone)
					r.deletes(t)
				}
				if r.relays.looks.remembers(landedCreateSession) {
					t.Error("the listener still remembers the session once it ended and its consumer was deleted")
				}
				r.requireCounted(t, "after the session's end and its consumer's delete", row.want, readings)
			})
		}
	}
}

func docsRestartWindows(t *testing.T) []string {
	t.Helper()
	raw, err := os.ReadFile(architectureDoc)
	if err != nil {
		t.Fatalf("read %s: %v", architectureDoc, err)
	}
	_, rest, begun := strings.Cut(string(raw), restartWindowsBegin)
	list, _, ended := strings.Cut(rest, restartWindowsEnd)
	if !begun || !ended {
		t.Fatalf("%s holds no list between %s and %s", architectureDoc, restartWindowsBegin, restartWindowsEnd)
	}
	var windows []string
	for line := range strings.Lines(list) {
		if item, isItem := strings.CutPrefix(line, "- `"); isItem {
			name, _, _ := strings.Cut(item, "`")
			windows = append(windows, name)
		}
	}
	return windows
}

// The cases in which docs/architecture.md says the restart count is wrong are the ones a row
// plays. Control: the docs list with one left out fails, naming it.
func TestTheRestartCountsWrongCasesAreTheDocsList(t *testing.T) {
	t.Parallel()
	played := []string{windowSameBinding}
	for _, row := range restartRows() {
		if row.window != "" && !slices.Contains(played, row.window) {
			played = append(played, row.window)
		}
	}
	listed := docsRestartWindows(t)
	for _, window := range played {
		if !slices.Contains(listed, window) {
			t.Errorf("a row plays the wrong case %s, which the docs list of %s does not name", window, architectureDoc)
		}
	}
	for _, window := range listed {
		if !slices.Contains(played, window) {
			t.Errorf("the docs list of %s names the wrong case %s, which no row plays", architectureDoc, window)
		}
	}
}
