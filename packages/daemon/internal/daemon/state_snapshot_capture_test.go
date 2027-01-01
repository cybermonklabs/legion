package daemon

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestDispatchSnapshotWaitsForMatchingPublication(t *testing.T) {
	t.Parallel()
	r := newObservedRig(t)
	before := commitDispatchSnapshotPhase(t, r, phase.Implementing)
	r.drain(t)
	target := commitDispatchSnapshotPhase(t, r, phase.Testing)

	readsBeforePublication := 0
	r.src.records = dispatchSnapshotPublicationProbe{Store: r.records, read: func(seq int64) {
		if seq != before {
			return
		}
		if acquired := r.claims.PG().Stat().AcquiredConns(); acquired != 1 {
			t.Fatalf("publication query holds %d connections, want only the polling transaction's connection", acquired)
		}
		readsBeforePublication++
		if readsBeforePublication == 2 {
			r.drain(t)
		}
	}}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	snapshot, err := r.src.snapshotForDispatch(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if readsBeforePublication != 2 {
		t.Fatalf("read the lower watermark %d times, want two reads before the outbox could publish %d", readsBeforePublication, target)
	}
	messages := statesPublished(t, r.publisher, 0)
	if len(messages) < 2 {
		t.Fatalf("outbox attempted %d publications, want the lower sequence %d and target %d", len(messages), before, target)
	}
	last := messages[len(messages)-1].message
	if last.Seq != target || last.StateID != snapshot.Daemon.StateID || last.Run != snapshot.Daemon.StateRun {
		t.Fatalf("last published message %v does not match captured daemon %+v at sequence %d", last, snapshot.Daemon, target)
	}
	if snapshot.Daemon.StateSeq == nil || *snapshot.Daemon.StateSeq != target || snapshot.Issues["LEGION-301"].Phase != phase.Testing {
		t.Fatalf("capture has daemon %+v and issue phase %s, want sequence %d and testing", snapshot.Daemon, snapshot.Issues["LEGION-301"].Phase, target)
	}
	r.readOnly(t, func(ctx context.Context, tx pgx.Tx) {
		observed, err := r.src.ObservedState(ctx, tx)
		if err != nil {
			t.Fatal(err)
		}
		sameJSON(t, "snapshot and HTTP source's observed projection", observed, snapshot)
	})
}

func TestDispatchSnapshotRecapturesAfterARefusedSequence(t *testing.T) {
	t.Parallel()
	r := newObservedRig(t)
	dropped := commitDispatchSnapshotPhase(t, r, phase.Testing)
	var target int64
	r.src.records = dispatchSnapshotPublicationProbe{Store: r.records, read: func(seq int64) {
		if target != 0 {
			return
		}
		if seq != 0 {
			t.Fatalf("publication starts at %d, want zero with sequence %d still due", seq, dropped)
		}
		r.publisher.refuseWith(notify.ErrMessageRefused{Status: http.StatusRequestEntityTooLarge, Message: "test refusal"})
		r.drain(t)
		r.publisher.refuseWith(nil)
		target = commitDispatchSnapshotPhase(t, r, phase.Reviewing)
		r.drain(t)
	}}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	snapshot, err := r.src.snapshotForDispatch(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if dropped >= target {
		t.Fatalf("fixture committed %d after refusing %d, want a higher sequence", target, dropped)
	}
	refusals := loggedLines(t, r.logged.String(), "outbox state event refused by the listener and dropped")
	if !slices.ContainsFunc(refusals, func(line map[string]any) bool { return line["seq"] == float64(dropped) }) {
		t.Fatalf("outbox refusals %v omit the captured sequence %d", refusals, dropped)
	}
	if snapshot.Daemon.StateSeq == nil || *snapshot.Daemon.StateSeq != target || snapshot.Issues["LEGION-301"].Phase != phase.Reviewing {
		t.Fatalf("capture has daemon %+v and issue phase %s, want sequence %d and reviewing after refusing %d", snapshot.Daemon, snapshot.Issues["LEGION-301"].Phase, target, dropped)
	}
}

func TestDispatchSnapshotConfirmsAFreshSequenceWhenTheLastPublicationWasRefused(t *testing.T) {
	t.Parallel()
	r := newObservedRig(t)
	before := commitDispatchSnapshotPhase(t, r, phase.Implementing)
	r.drain(t)
	refused := commitDispatchSnapshotPhase(t, r, phase.Testing)
	r.publisher.refuseWith(notify.ErrMessageRefused{Status: http.StatusRequestEntityTooLarge, Message: "test refusal"})
	r.drain(t)
	r.publisher.refuseWith(nil)
	previous := statesPublished(t, r.publisher, 0)
	if rows := r.stateRows(t); len(rows) != 0 {
		t.Fatalf("there is still queued ordinary publication work: %v", rows)
	}
	var confirmed int64
	if err := r.pool.QueryRow(t.Context(), `select seq from state_published where project = 'LEGION'`).Scan(&confirmed); err != nil || confirmed != before || refused <= before {
		t.Fatalf("confirmed sequence %d, previous %d, refused %d, error %v", confirmed, before, refused, err)
	}

	wake := make(chan struct{}, 1)
	r.src.records = projectRecords{Store: r.records, project: "LEGION", wake: func(project string, kind record.OutboxKind) {
		if project == "LEGION" && record.LaneOf(kind) == record.LaneState {
			wake <- struct{}{}
		}
	}}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	type result struct {
		snapshot api.State
		err      error
	}
	captured := make(chan result, 1)
	go func() {
		snapshot, err := r.src.snapshotForDispatch(ctx)
		captured <- result{snapshot, err}
	}()
	for {
		select {
		case <-wake:
			r.drain(t)
		case got := <-captured:
			if got.err != nil {
				t.Fatalf("snapshot stalled at committed but refused sequence %d (last confirmed %d): %v", refused, before, got.err)
			}
			snapshot := got.snapshot
			if snapshot.Daemon.StateSeq == nil || *snapshot.Daemon.StateSeq <= refused || snapshot.Issues["LEGION-301"].Phase != phase.Testing {
				t.Fatalf("snapshot has daemon %+v and phase %s, want the testing phase at a fresh sequence above %d", snapshot.Daemon, snapshot.Issues["LEGION-301"].Phase, refused)
			}
			published := statesPublished(t, r.publisher, len(previous))
			if len(published) != 1 || published[0].message.Seq != *snapshot.Daemon.StateSeq || published[0].message.More ||
				published[0].message.StateID != snapshot.Daemon.StateID || published[0].message.Run != snapshot.Daemon.StateRun {
				t.Fatalf("fresh publications %v do not confirm snapshot %+v", published, snapshot.Daemon)
			}
			if err := r.pool.QueryRow(t.Context(), `select seq from state_published where project = 'LEGION'`).Scan(&confirmed); err != nil || confirmed != *snapshot.Daemon.StateSeq {
				t.Fatalf("outbox confirmed sequence %d, error %v, want %d", confirmed, err, *snapshot.Daemon.StateSeq)
			}
			return
		}
	}
}

func TestDispatchSnapshotRetriesChangedProjection(t *testing.T) {
	t.Parallel()
	r := newObservedRig(t)
	commitDispatchSnapshotPhase(t, r, phase.Testing)
	r.drain(t)

	var version uint64
	r.src.flowVersion = func() [2]uint64 { return [2]uint64{version} }
	r.src.flowReasons = func(ctx context.Context, tx pgx.Tx, _ time.Time) (map[string][]string, error) {
		var isolation, readOnly string
		if err := tx.QueryRow(ctx, `select current_setting('transaction_isolation'), current_setting('transaction_read_only')`).Scan(&isolation, &readOnly); err != nil {
			return nil, err
		}
		if isolation != "repeatable read" || readOnly != "on" {
			return nil, fmt.Errorf("projection transaction was %s, read-only %s", isolation, readOnly)
		}
		if version == 0 {
			version++
			return map[string][]string{"acme/widgets": {"earlier reading"}}, nil
		}
		return map[string][]string{"acme/widgets": {"current reading"}}, nil
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	snapshot, err := r.src.snapshotForDispatch(ctx)
	if err != nil {
		t.Fatal(err)
	}
	flow := snapshot.Admission.Flow
	if flow == nil || !slices.ContainsFunc(flow.Repositories, func(repo record.FlowReading) bool {
		return repo.Repo == "acme/widgets" && slices.Equal(repo.Reasons, []string{"current reading"})
	}) {
		t.Fatalf("capture projects %+v, want acme/widgets with the current reading", flow)
	}
}

func TestDispatchSnapshotRejectsUnavailableState(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"unavailable projection", "zero sequence", "zero store ID", "unknown store ID", "unknown run"} {
		t.Run(name, func(t *testing.T) {
			r := newObservedRig(t)
			if name != "zero sequence" {
				commitDispatchSnapshotPhase(t, r, phase.Testing)
				r.drain(t)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			mutate := func(sql string) {
				t.Helper()
				if _, err := r.pool.Exec(ctx, sql); err != nil {
					t.Fatal(err)
				}
			}
			switch name {
			case "unavailable projection":
				mutate(`update state_publication set claims_visible_at = null where project = 'LEGION'`)
			case "zero store ID":
				mutate(`update state_publication set store_id = '00000000-0000-0000-0000-000000000000' where project = 'LEGION'`)
			case "unknown store ID":
				r.src.standalone = true
				mutate(`delete from state_publication where project = 'LEGION'`)
			case "unknown run":
				r.src.stateRun = ""
			}
			snapshot, err := r.src.snapshotForDispatch(ctx)
			if err == nil || !reflect.DeepEqual(snapshot, api.State{}) {
				t.Fatalf("capture returned daemon %+v and error %v, want no state and an error", snapshot.Daemon, err)
			}
			if ctx.Err() != nil {
				t.Fatalf("capture waited for the request deadline with %s", name)
			}
		})
	}
}

func TestDispatchSnapshotRejectsAChangedStore(t *testing.T) {
	t.Parallel()
	r := newObservedRig(t)
	commitDispatchSnapshotPhase(t, r, phase.Testing)
	r.drain(t)

	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	replaced := false
	r.src.flowReasons = func(context.Context, pgx.Tx, time.Time) (map[string][]string, error) {
		_, err := r.pool.Exec(ctx, `update state_publication set store_id = gen_random_uuid() where project = 'LEGION'`)
		replaced = err == nil
		return map[string][]string{}, err
	}
	snapshot, err := r.src.snapshotForDispatch(ctx)
	if !replaced || err == nil || !reflect.DeepEqual(snapshot, api.State{}) {
		t.Fatalf("store replaced %t, capture returned daemon %+v and error %v, want no state and an error", replaced, snapshot.Daemon, err)
	}
}

func TestDispatchSnapshotStopsOnCancellation(t *testing.T) {
	t.Parallel()
	r := newObservedRig(t)
	commitDispatchSnapshotPhase(t, r, phase.Testing)
	ctx, deadline := context.WithTimeout(t.Context(), 10*time.Second)
	defer deadline()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	r.src.records = dispatchSnapshotPublicationProbe{Store: r.records, read: func(seq int64) {
		if seq != 0 {
			t.Fatalf("published sequence is %d, want zero before canceling the wait", seq)
		}
		cancel()
	}}
	snapshot, err := r.src.snapshotForDispatch(ctx)
	if !errors.Is(err, context.Canceled) || !reflect.DeepEqual(snapshot, api.State{}) {
		t.Fatalf("capture returned daemon %+v and error %v, want no state and context cancellation", snapshot.Daemon, err)
	}
}

type dispatchSnapshotPublicationProbe struct {
	record.Store
	read func(int64)
}

func (p dispatchSnapshotPublicationProbe) PublishedStateSeq(ctx context.Context, tx pgx.Tx, project string) (int64, error) {
	seq, err := p.Store.PublishedStateSeq(ctx, tx, project)
	if err == nil {
		p.read(seq)
	}
	return seq, err
}

func commitDispatchSnapshotPhase(t *testing.T, r *observedRig, at phase.Phase) int64 {
	t.Helper()
	r.commit(t, r.scoped, func(ctx context.Context, tx pgx.Tx, records record.Store) error {
		issue, err := records.Issue(ctx, tx, "LEGION-301")
		if err != nil {
			return err
		}
		if issue == nil {
			return errors.New("the fixture has no issue LEGION-301")
		}
		_, err = seedIssueAt(ctx, tx, records, *issue, at)
		return err
	})
	var seq int64
	if err := r.pool.QueryRow(t.Context(), `select last_seq from state_publication where project = 'LEGION'`).Scan(&seq); err != nil || seq <= 0 {
		t.Fatalf("read committed phase %s: sequence %d, error %v", at, seq, err)
	}
	return seq
}
