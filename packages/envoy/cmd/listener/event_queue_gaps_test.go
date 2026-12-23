package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/linequery"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// queueGapsBinary is the build TestTheGapFilesNameEveryNumberTheFullQueueDropped runs: an event
// Log whose queue holds one entry and whose writer a signal holds (heldLinesOnSignal), with no mark
// and no process record due within the run, so the queue takes only what the run makes.
func queueGapsBinary(t *testing.T) string {
	t.Helper()
	return listenertest.Binary(t, listenertest.Build{X: []string{
		"main.eventQueueLengthBuild=1",
		"main.eventLinesHeldBuild=" + heldLinesOnSignal,
		"main.eventMarkIntervalBuild=1h",
		"main.censusProcessRecordIntervalBuild=1h",
	}})
}

// queueGapsWithin bounds each wait of the run for what the listener writes within milliseconds of
// the step before it, so a line or record the run's own step lost fails the run at once.
const queueGapsWithin = time.Minute

// Each line and census record takes its number before the queue, so one the full queue drops is a
// gap that the docs' two gap files name by its number. A listener whose event Log's queue holds
// one entry writes a registration's lines and record, then has its writer held: the next three
// registrations make three start lines and three records, besides the JetStream API error lines
// their consumer calls make, and the queue keeps only the first entry made in the hold. Once the
// writer is released, one more registration makes its lines and record. Read over what the
// listener wrote, line_gaps.sql names every line dropped and record_gaps_tails.sql every record
// dropped, each by the numbers between the kept entries around them.
func TestTheGapFilesNameEveryNumberTheFullQueueDropped(t *testing.T) {
	t.Parallel()
	start := time.Now()
	const replica = "queue-gaps"
	started := listenertest.Start(t, listenertest.Options{Binary: queueGapsBinary(t), NATSURL: testnats.URL(t), MachineID: replica, Token: listenerTestToken,
		Env: []string{"ENVOY_INSTANCE_ID=" + replica}})
	l := startRecordsListener(t, started, replica, replica)
	session := func(i int) string { return fmt.Sprintf("ses_queue_gaps_%d", i) }
	register := func(i int) {
		t.Helper()
		if status, answer := postRegistration(t, l.URL, http.MethodPost, recordsRegistration(session(i), "instance-queue-gaps", nil), bearer(listenerTestToken)); status != http.StatusOK {
			t.Fatalf("the registration of %s answered %d %s, want 200", session(i), status, answer)
		}
	}
	startOf := func(i int) func(keptLine) bool {
		return func(k keptLine) bool { return isSessionStart(k) && k.keys["session"] == session(i) }
	}
	recordOf := func(i int) func(keptLine) bool {
		return func(k keptLine) bool { return isRegistrationRecord(k) && k.keys["session_id"] == session(i) }
	}
	kept := func(what string, match func(keptLine) bool) {
		t.Helper()
		l.awaitKept(t, what, start, queueGapsWithin, match)
	}

	register(0)
	kept("the record of the registration before the hold", recordOf(0))
	l.Signal(t, syscall.SIGUSR2)
	testwait.WithinPolling(t, queueGapsWithin, 20*time.Millisecond, l.name+" to say its event Log's writer is held", func() bool {
		return strings.Contains(l.Output.String(), eventLinesHeldLine)
	})
	for i := 1; i <= 3; i++ {
		register(i)
	}
	l.Signal(t, syscall.SIGUSR2)
	register(4)
	kept("the record of the registration after the hold", recordOf(4))

	lines := l.keptLines(t)
	var keptInHold []string
	for i := 1; i <= 3; i++ {
		if slices.ContainsFunc(lines, startOf(i)) {
			keptInHold = append(keptInHold, "the start line of "+session(i))
		}
		if slices.ContainsFunc(lines, recordOf(i)) {
			keptInHold = append(keptInHold, "the record of "+session(i))
		}
	}
	if len(keptInHold) > 1 {
		t.Fatalf("%s wrote %q of what the registrations made in the hold, want one at most: the queue holds one entry", l.name, keptInHold)
	}
	in := copyOf(t, start, lines)
	t.Run("line_gaps.sql names the lines the queue dropped", func(t *testing.T) {
		requireGapsNameTheDropped(t, "line_gaps.sql", in, lines, isEventLine, keptLine.number, 2)
	})
	t.Run("record_gaps_tails.sql names the records the queue dropped", func(t *testing.T) {
		requireGapsNameTheDropped(t, "record_gaps_tails.sql", in, lines, keptLine.record, keptLine.seq, 2)
	})
}

func isEventLine(k keptLine) bool { return !k.record() }

// requireGapsNameTheDropped fails unless the gap file name, read over in, names as gaps exactly the
// numbers of the sequence that lines of kind leave out between their first and their last, of
// which there are at least dropped, and nothing else by a number.
func requireGapsNameTheDropped(t *testing.T, name string, in linequery.Input, lines []keptLine, kind func(keptLine) bool, number func(keptLine) uint64, dropped int) {
	t.Helper()
	var numbers []uint64
	for _, k := range lines {
		if kind(k) {
			numbers = append(numbers, number(k))
		}
	}
	slices.Sort(numbers)
	var want []uint64
	for i := 1; i < len(numbers); i++ {
		for n := numbers[i-1] + 1; n < numbers[i]; n++ {
			want = append(want, n)
		}
	}
	if len(want) < dropped {
		t.Fatalf("the kept numbers %v leave out %v, want the %d numbers of what the queue dropped", numbers, want, dropped)
	}
	var named []uint64
	for _, row := range linequery.Run(t, name, in) {
		var gap struct {
			Kind         string  `json:"kind"`
			FirstMissing *uint64 `json:"first_missing"`
			LastMissing  *uint64 `json:"last_missing"`
		}
		if err := json.Unmarshal([]byte(row), &gap); err != nil {
			t.Fatalf("%s's row %s is no JSON object: %v", name, row, err)
		}
		if gap.FirstMissing == nil {
			continue
		}
		if gap.Kind != "" && gap.Kind != "gap" || gap.LastMissing == nil {
			t.Fatalf("%s's row %s names a number but is no gap", name, row)
		}
		for n := *gap.FirstMissing; n <= *gap.LastMissing; n++ {
			named = append(named, n)
		}
	}
	if !slices.Equal(named, want) {
		t.Fatalf("%s names the numbers %v as gaps, want %v, the numbers the kept %v leave out", name, named, want, numbers)
	}
}
