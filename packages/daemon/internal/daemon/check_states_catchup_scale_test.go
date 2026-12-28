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

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
)

const (
	scaleIssues      = 6131
	scaleNotDone     = 891
	scaleMoved       = 297
	scaleStateIssues = 13
	scaleStateEvents = 126
	scaleReadLatency = 20 * time.Millisecond
	scaleSerialFloor = scaleNotDone * scaleReadLatency
)

type scaleEvent struct {
	seq int64
	raw json.RawMessage
}

type scaleLogs struct {
	awaitingDispatch
	logs     map[string][]scaleEvent
	latency  time.Duration
	mu       sync.Mutex
	reads    map[string][]int64
	inFlight int
	peak     int
	served   int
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
	d.mu.Lock()
	d.served += len(page.Events)
	d.mu.Unlock()
	return page, nil
}

func (d *scaleLogs) readsAndPeak() (map[string][]int64, int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return maps.Clone(d.reads), d.peak
}

func (d *scaleLogs) servedEvents() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.served
}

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
			if err := records.SetCheckStatesSeq(ctx, tx, key, cursor, 0); err != nil {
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
					client.logs[key] = append(client.logs[key], scaleEvent{seq: seq, raw: passedAt(t, key, seq, int64(offset)+1, issue.head, check, issue.checks...)})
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

const (
	supersededIssues = 48
	supersededEvents = 200
	supersededChecks = 5
	supersededNewer  = 2
)

func TestTheCheckStatesCatchUpPassesTheStateEventsTheHeldStatesCarryAtScale(t *testing.T) {
	t.Parallel()
	client := &scaleLogs{logs: map[string][]scaleEvent{}, latency: scaleReadLatency, reads: map[string][]int64{}}
	pool, w := checkStatesRig(t, client)
	checks := make([]string, supersededChecks)
	for index := range checks {
		checks[index] = fmt.Sprintf("k%d", index+1)
	}
	keys := make([]string, 0, supersededIssues)
	seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		for index := range supersededIssues {
			key, head := fmt.Sprintf("ACME-%d", index+1), fmt.Sprintf("%040x", index+1)
			if err := seedCheckStateIssue(ctx, tx, records, acmeIssue(key, phase.Implementing, "in_progress")); err != nil {
				return err
			}
			held := map[string]int64{}
			for seq := int64(1); seq <= supersededEvents; seq++ {
				check := checks[(seq-1)%supersededChecks]
				client.logs[key] = append(client.logs[key], scaleEvent{seq: seq, raw: passedAt(t, key, seq, seq, head, check, checks...)})
				if seq <= supersededEvents-supersededNewer {
					held[check] = seq
				}
			}
			if _, err := records.PutCheckSet(ctx, tx, key, "acme/widgets", head, checks, supersededEvents-supersededNewer); err != nil {
				return err
			}
			for check, seq := range held {
				state := record.HeldCheckState{Issue: key, Repo: "acme/widgets", Head: head, Check: check, State: "yes", Roles: []string{"tester"}, Seq: seq}
				if _, err := records.PutCheckState(ctx, tx, state); err != nil {
					return err
				}
			}
			keys = append(keys, key)
		}
		return nil
	})

	started := time.Now()
	if err := w.catchUpCheckStates(context.Background()); err != nil {
		t.Fatalf("the catch-up of check states: %v", err)
	}
	took := time.Since(started)
	read, applied := client.servedEvents(), 0
	newer := make([]int64, 0, supersededNewer)
	for seq := int64(supersededEvents - supersededNewer + 1); seq <= supersededEvents; seq++ {
		newer = append(newer, seq)
	}
	for _, key := range keys {
		seqs := catchUpSeqs(t, pool, key)
		applied += len(seqs)
		if !slices.Equal(seqs, newer) {
			t.Errorf("the catch-up applied the state events of %s at %v, want %v, the ones newer than its held states", key, seqs, newer)
		}
		if got := statesCursor(t, pool, key); got != supersededEvents {
			t.Errorf("%s's cursor after the catch-up = %d, want %d, the end of its log", key, got, supersededEvents)
		}
	}
	t.Logf("the catch-up of check states over %d issues read %d state events, applied %d and passed %d its held states carry, in %s, at %s a read of a log",
		supersededIssues, read, applied, read-applied, took, scaleReadLatency)
	if want := supersededIssues * supersededEvents; read != want {
		t.Errorf("the catch-up read %d state events, want %d, each issue's log once", read, want)
	}
}
