package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// The size of the largest deployed project's records at a boot whose catch-up of check states
// read every issue not done one after another, about a second a read: its issues, those not done,
// and the 13 issues whose logs held its 126 state events. A third of the issues not done moved since
// the boot before (scaleMoved), which is the share of that project's open issues Dispatch showed
// updated across the same hours. The stand-in answers each read after scaleReadLatency, a fiftieth
// of that second, so the serial catch-up's time here is at least scaleNotDone reads of it
// (scaleSerialFloor).
const (
	scaleIssues      = 6131
	scaleNotDone     = 891
	scaleMoved       = 297
	scaleStateIssues = 13
	scaleStateEvents = 126
	scaleReadLatency = 20 * time.Millisecond
	scaleSerialFloor = scaleNotDone * scaleReadLatency
)

// scaleEvent is one event of a scaleLogs log: its sequence and the event as Dispatch serves it.
type scaleEvent struct {
	seq int64
	raw json.RawMessage
}

// scaleLogs is the stand-in Dispatch of the scale test (awaitingDispatch): each issue's event log,
// served past the sequence asked for as Dispatch's events route serves a log shorter than a page,
// after latency, as a read's round trip takes; it records, under mu, each sequence it was asked to
// read each issue's log after, and the most reads it answered at once.
type scaleLogs struct {
	awaitingDispatch
	logs     map[string][]scaleEvent
	latency  time.Duration
	mu       sync.Mutex
	reads    map[string][]int64
	inFlight int
	peak     int
}

func (d *scaleLogs) EventsPage(ctx context.Context, key string, after int64) (dispatch.EventPage, error) {
	d.mu.Lock()
	d.reads[key] = append(d.reads[key], after)
	d.inFlight++
	d.peak = max(d.peak, d.inFlight)
	d.mu.Unlock()
	defer func() {
		d.mu.Lock()
		d.inFlight--
		d.mu.Unlock()
	}()
	answer := time.NewTimer(d.latency)
	defer answer.Stop()
	select {
	case <-ctx.Done():
		return dispatch.EventPage{}, ctx.Err()
	case <-answer.C:
	}
	page := dispatch.EventPage{Last: after}
	for _, event := range d.logs[key] {
		if event.seq > after {
			page.Events, page.Last = append(page.Events, event.raw), event.seq
		}
	}
	return page, nil
}

// readsAndPeak is every read the stand-in answered, by issue, and the most it answered at once.
func (d *scaleLogs) readsAndPeak() (map[string][]int64, int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return maps.Clone(d.reads), d.peak
}

// The boot's catch-up of check states over a store the size of the largest deployed project's
// records (scaleIssues, scaleNotDone): of the issues not done, scaleMoved have a log the listing
// shows past their cursor, scaleStateIssues of those holding scaleStateEvents state events between
// them and the others one comment each, and two of them the listing does not name; every other
// issue not done stands at the sequence the listing shows. The catch-up reads each moved issue's
// log once, from its cursor, and no other log, holds every state event and moves each moved
// issue's cursor to the last sequence of its log; it reads more than one log at a time and never
// more than checkStatesReaders; and it ends within a quarter of scaleSerialFloor, the least time
// the catch-up that reads every issue not done one after another takes at the stand-in's latency.
// The test logs the catch-up's time beside that floor. Controls: with the catch-up reading every
// issue whatever the listing shows, the test fails at its reads of the issues that did not move;
// with one reader, at its time.
//
//nolint:paralleltest // it holds the catch-up to a quarter of scaleSerialFloor's wall-clock time, which the parallel tests' load could make it miss.
func TestTheCheckStatesCatchUpAtTheLargestProjectsScale(t *testing.T) {
	ctx := context.Background()
	client := &scaleLogs{logs: map[string][]scaleEvent{}, latency: scaleReadLatency, reads: map[string][]int64{}}
	pool, w := checkStatesRig(t, client)
	w.listedSeqs = map[string]int64{}

	type moved struct {
		key    string
		cursor int64
		last   int64
		head   string
		checks []string
	}
	var movedIssues []moved
	cursors := map[string]int64{}
	phases := []phase.Phase{phase.Planning, phase.Implementing, phase.Testing}
	seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		for index := range scaleIssues {
			key := fmt.Sprintf("ACME-%d", index+1)
			if index >= scaleNotDone {
				done := acmeIssue(key, phase.Done, record.DoneStatus)
				done.OwnState = record.IssueDone
				if err := records.PutStanding(ctx, tx, done, record.PhaseCopy{Phase: phase.Done}); err != nil {
					return err
				}
				continue
			}
			at := phases[index%len(phases)]
			if err := seedCheckStateIssue(ctx, tx, records, acmeIssue(key, at, workflow.PhaseStatus(at))); err != nil {
				return err
			}
			cursor := int64(100 + index)
			if err := records.SetCheckStatesSeq(ctx, tx, key, cursor); err != nil {
				return err
			}
			cursors[key] = cursor
			if index >= scaleMoved {
				w.listedSeqs[key] = cursor
				continue
			}
			issue := moved{key: key, cursor: cursor, head: fmt.Sprintf("%040x", index+1)}
			if index < scaleStateIssues {
				count := scaleStateEvents / scaleStateIssues
				if index < scaleStateEvents%scaleStateIssues {
					count++
				}
				for check := range count {
					issue.checks = append(issue.checks, fmt.Sprintf("k%d", check+1))
				}
				for offset, check := range issue.checks {
					seq := cursor + int64(offset) + 1
					client.logs[key] = append(client.logs[key], scaleEvent{seq: seq, raw: passedAt(t, key, seq, issue.head, check, issue.checks...)})
				}
			} else {
				seq := cursor + 1
				client.logs[key] = append(client.logs[key],
					scaleEvent{seq: seq, raw: issueEvent(key, seq, "comment.created", alice, map[string]any{"id": "comment-" + key})})
			}
			issue.last = client.logs[key][len(client.logs[key])-1].seq
			if index < scaleMoved-2 {
				w.listedSeqs[key] = issue.last
			}
			movedIssues = append(movedIssues, issue)
		}
		return nil
	})

	started := time.Now()
	if err := w.catchUpCheckStates(ctx); err != nil {
		t.Fatalf("the catch-up of check states: %v", err)
	}
	took := time.Since(started)
	reads, peak := client.readsAndPeak()
	t.Logf("the catch-up of check states over %d issues, %d not done and %d moved, read %d logs in %s, at most %d at once; "+
		"reading every issue not done one after another takes at least %s at %s a read",
		scaleIssues, scaleNotDone, scaleMoved, len(reads), took, peak, scaleSerialFloor, scaleReadLatency)

	want := map[string][]int64{}
	for _, issue := range movedIssues {
		want[issue.key] = []int64{issue.cursor}
	}
	var wrong []string
	for _, key := range slices.Sorted(maps.Keys(reads)) {
		if !slices.Equal(reads[key], want[key]) {
			wrong = append(wrong, fmt.Sprintf("%s after %v, want %v", key, reads[key], want[key]))
		}
	}
	for _, key := range slices.Sorted(maps.Keys(want)) {
		if _, read := reads[key]; !read {
			wrong = append(wrong, fmt.Sprintf("%s not read, want after %v", key, want[key]))
		}
	}
	if len(wrong) > 0 {
		t.Errorf("the catch-up's reads differ from one read of each moved issue's log, from its cursor, at %d issues; the first: %v", len(wrong), wrong[:min(len(wrong), 5)])
	}
	if peak < 2 || peak > checkStatesReaders {
		t.Errorf("the catch-up read at most %d logs at once, want more than one and at most %d", peak, checkStatesReaders)
	}
	held := 0
	for _, issue := range movedIssues {
		states := make([]string, 0, len(issue.checks))
		for _, check := range issue.checks {
			states = append(states, check+"=yes")
		}
		slices.Sort(states)
		got := slices.Sorted(slices.Values(heldStates(t, pool, issue.key, issue.head)))
		if !slices.Equal(got, states) {
			t.Errorf("%s holds %v at its head after the catch-up, want %v", issue.key, got, states)
		}
		held += len(got)
		if cursor := statesCursor(t, pool, issue.key); cursor != issue.last {
			t.Errorf("%s's cursor after the catch-up = %d, want %d, the last sequence of its log", issue.key, cursor, issue.last)
		}
		delete(cursors, issue.key)
	}
	if held != scaleStateEvents {
		t.Errorf("the catch-up held %d states, want %d", held, scaleStateEvents)
	}
	for key, cursor := range cursors {
		if got := statesCursor(t, pool, key); got != cursor {
			t.Errorf("%s's cursor after the catch-up = %d, want %d, where it stood", key, got, cursor)
		}
	}
	if w.listedSeqs != nil {
		t.Errorf("the catch-up kept the listing's sequences after it finished: %d of them", len(w.listedSeqs))
	}
	if took > scaleSerialFloor/4 {
		t.Errorf("the catch-up took %s, want at most %s, a quarter of the %s the serial catch-up takes at least", took, scaleSerialFloor/4, scaleSerialFloor)
	}
}
