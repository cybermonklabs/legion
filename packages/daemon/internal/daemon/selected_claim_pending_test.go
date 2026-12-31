package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record/recordtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/stateevent"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/lockwaittest"
)

const (
	staleStateRun    = "0d7b6c1e-94f3-4a25-8e6b-3f1c5a2d9b70"
	unboundStateLane = "SPARE"
)

type stateRowsWrite func(context.Context, pgx.Tx, []record.OutboxRow) error

var stateRowsWriters = []struct {
	name  string
	write stateRowsWrite
}{
	{"Enqueue", enqueueStateRows},
	{"raw SQL", insertStateRows},
}

func enqueueStateRows(ctx context.Context, tx pgx.Tx, rows []record.OutboxRow) error {
	records := record.NewStore()
	for _, row := range rows {
		if err := records.Enqueue(ctx, tx, row); err != nil {
			return err
		}
	}
	return nil
}

func insertStateRows(ctx context.Context, tx pgx.Tx, rows []record.OutboxRow) error {
	kinds, lanes, payloads := make([]string, len(rows)), make([]string, len(rows)), make([]string, len(rows))
	for i, row := range rows {
		kinds[i], lanes[i], payloads[i] = string(row.Kind), row.Issue, string(row.Payload)
	}
	_, err := tx.Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		select kind, lane, payload::jsonb, 0, $4::timestamptz, ''
		from unnest($1::text[], $2::text[], $3::text[]) with ordinality as queued(kind, lane, payload, place)
		order by place`, kinds, lanes, payloads, observedAt)
	return err
}

func staleStateRow(t *testing.T, lane string, kind record.OutboxKind) record.OutboxRow {
	t.Helper()
	var payload record.OutboxPayload
	switch kind {
	case record.OutboxKindStateChange:
		payload = record.StateChange{Project: lane, Run: staleStateRun, Issue: lane + "-71",
			Changes: []record.StateFieldChange{{Field: stateevent.FieldSlot, Old: stateevent.Null, New: json.RawMessage("4")}}}
	case record.OutboxKindStateAdmission:
		payload = record.StateAdmission{Project: lane, Run: staleStateRun, Admission: json.RawMessage(`{"cap":1}`)}
	case record.OutboxKindStateBoot:
		payload = record.StateBoot{Project: lane, Run: staleStateRun, Settings: json.RawMessage(`{}`), SchemaVersion: 1}
	default:
		t.Fatalf("the state lane carries %s, and this file has no payload of that kind", kind)
	}
	return mustOutboxRow(t, lane, payload, observedAt)
}

func queueOnlyStates(peer *shownWorkerRig, write stateRowsWrite, rows ...record.OutboxRow) workerUpdate {
	return func(ctx context.Context) error {
		return store.Transact(ctx, peer.workflow.pool, func(ctx context.Context, tx pgx.Tx) error {
			if err := write(ctx, tx, rows); err != nil {
				return err
			}
			var otherWork bool
			if err := tx.QueryRow(ctx, `select coalesce(current_setting('legion.selected_claims_dirty', true), '') <> ''
				or coalesce(current_setting('legion.selected_claims_boot', true), '') <> ''
				or coalesce(current_setting('legion.selected_claims_disable', true), '') <> ''`).Scan(&otherWork); err != nil {
				return err
			}
			if otherWork {
				return errors.New("the write marked a claim, a boot or a mode change, so its state rows are not its only work")
			}
			return nil
		})
	}
}

func newPendingStateRig(t *testing.T) (r, peer *shownWorkerRig) {
	t.Helper()
	r = newShownWorkerRig(t, taskImplementer)
	r.publish(t)
	peer = startClaimPeer(t, r)
	r.write(t, "the peer's lingering root", peer.writeRecords(func(ctx context.Context, tx pgx.Tx, records record.Store) error {
		root := observedIssue(peerClaimIssue, peerClaimIssue, "", "done", phase.Done)
		root.Project, root.LingerUntil = "OTHER", lingerEnd(time.Hour)
		_, err := recordtest.SeedAt(ctx, tx, records, root, phase.Done)
		return err
	}))
	r.receive(t)
	if timers := readStateLanes(t, r).timers; len(timers) != 1 {
		t.Fatalf("the peer's lingering root has the refresh timers %q, want one that a state-only write could repeat", timers)
	}
	return r, peer
}

type queuedState struct {
	lane string
	kind record.OutboxKind
	run  string
	seq  int64
}

type stateLanes struct {
	last   map[string]int64
	timers []string
}

func readStateLanes(t *testing.T, r *shownWorkerRig) stateLanes {
	t.Helper()
	lanes := stateLanes{last: map[string]int64{}}
	counters, err := r.pool.Query(t.Context(), `select project, last_seq from state_publication`)
	if err != nil {
		t.Fatalf("read the state counters: %v", err)
	}
	var lane string
	var seq int64
	if _, err := pgx.ForEachRow(counters, []any{&lane, &seq}, func() error {
		lanes.last[lane] = seq
		return nil
	}); err != nil {
		t.Fatalf("read the state counters: %v", err)
	}
	timers, err := r.pool.Query(t.Context(), `select format('%s %s %s', id, issue, payload) from outbox where kind = $1 order by id`,
		string(record.OutboxKindSelectedClaimRefresh))
	if err != nil {
		t.Fatalf("read the refresh timers: %v", err)
	}
	if lanes.timers, err = pgx.CollectRows(timers, pgx.RowTo[string]); err != nil {
		t.Fatalf("read the refresh timers: %v", err)
	}
	return lanes
}

func (before stateLanes) expectQueued(t *testing.T, r *shownWorkerRig, want ...queuedState) {
	t.Helper()
	rows, err := r.pool.Query(t.Context(), `select issue, kind, payload->>'run', state_seq from outbox
		where kind = any($1) and state_seq is not null order by issue, state_seq`, stateKindNames())
	if err != nil {
		t.Fatalf("read the queued states: %v", err)
	}
	var got []queuedState
	var row queuedState
	if _, err := pgx.ForEachRow(rows, []any{&row.lane, &row.kind, &row.run, &row.seq}, func() error {
		if row.seq -= before.last[row.lane]; row.seq > 0 {
			got = append(got, row)
		}
		return nil
	}); err != nil {
		t.Fatalf("read the queued states: %v", err)
	}
	if !slices.Equal(got, want) {
		t.Errorf("the state-only write queued %v past each lane's last sequence, want %v", got, want)
	}
	if after := readStateLanes(t, r).timers; !slices.Equal(after, before.timers) {
		t.Errorf("the state-only write left the refresh timers %q, want %q", after, before.timers)
	}
}

func TestAStateOnlyWriteCarriesTheRunOfEachLaneItQueuesOn(t *testing.T) {
	t.Parallel()
	r, peer := newPendingStateRig(t)
	for _, kind := range stateKinds {
		for _, writer := range stateRowsWriters {
			t.Run(fmt.Sprintf("%s by %s", kind, writer.name), func(t *testing.T) {
				before := readStateLanes(t, r)
				r.write(t, "the state-only write", queueOnlyStates(peer, writer.write,
					staleStateRow(t, "LEGION", kind), staleStateRow(t, "OTHER", kind)))
				before.expectQueued(t, r,
					queuedState{"LEGION", kind, stateTestRun, 1},
					queuedState{"OTHER", kind, peerClaimRun, 1})
			})
		}
	}
}

func TestAStateOnlyWriteKeepsTheOrderItQueuedOnEachLane(t *testing.T) {
	t.Parallel()
	const (
		change    = record.OutboxKindStateChange
		admission = record.OutboxKindStateAdmission
		boot      = record.OutboxKindStateBoot
	)
	r, peer := newPendingStateRig(t)
	for _, writer := range stateRowsWriters {
		t.Run(writer.name, func(t *testing.T) {
			before := readStateLanes(t, r)
			r.write(t, "the state-only write", queueOnlyStates(peer, writer.write,
				staleStateRow(t, "OTHER", boot),
				staleStateRow(t, "LEGION", boot),
				staleStateRow(t, unboundStateLane, change),
				staleStateRow(t, "LEGION", change),
				staleStateRow(t, "OTHER", admission),
				staleStateRow(t, "LEGION", admission),
				staleStateRow(t, "OTHER", change)))
			before.expectQueued(t, r,
				queuedState{"LEGION", boot, stateTestRun, 1},
				queuedState{"LEGION", change, stateTestRun, 2},
				queuedState{"LEGION", admission, stateTestRun, 3},
				queuedState{"OTHER", boot, peerClaimRun, 1},
				queuedState{"OTHER", admission, peerClaimRun, 2},
				queuedState{"OTHER", change, peerClaimRun, 3},
				queuedState{unboundStateLane, change, staleStateRun, 1})

			r.drain(t)
			published := statesPublished(t, r.publisher, r.read)
			r.read += len(published)
			var sent []string
			for _, state := range published {
				for _, event := range state.events {
					sent = append(sent, state.message.Run+" "+event.Kind)
				}
			}
			if want := []string{stateTestRun + " boot", stateTestRun + " change", stateTestRun + " admission"}; !slices.Equal(sent, want) {
				t.Errorf("LEGION's lane sent %q, want %q", sent, want)
			}
		})
	}
}

func TestAStateOnlyWriteTakesItsLanesTokensBeforeACounter(t *testing.T) {
	t.Parallel()
	r, peer := newPendingStateRig(t)
	before := readStateLanes(t, r)
	counterEnds, freeCounter := r.hold(t, func(ctx context.Context) error {
		return store.Transact(ctx, r.workflow.pool, func(ctx context.Context, tx pgx.Tx) error {
			var seq int64
			return tx.QueryRow(ctx, `select last_seq from state_publication where project = 'LEGION' for update`).Scan(&seq)
		})
	})
	backends := make(chan uint32, 1)
	firstEnds := startWorkerUpdate(t.Context(), queueOnlyStates(r, func(ctx context.Context, tx pgx.Tx, rows []record.OutboxRow) error {
		backends <- tx.Conn().PgConn().PID()
		return enqueueStateRows(ctx, tx, rows)
	}, staleStateRow(t, "LEGION", record.OutboxKindStateChange), staleStateRow(t, "OTHER", record.OutboxKindStateChange)))
	r.awaitEndsOrLockWaits(t, 1, firstEnds)
	var holdsForeignToken bool
	if err := r.pool.QueryRow(t.Context(), `select hashtext($2) <> hashtext($3) and exists (
		select from pg_locks where pid = $1 and locktype = 'advisory' and mode = 'ExclusiveLock' and granted
			and database = (select oid from pg_database where datname = current_database())
			and classid = hashtext('legion.selected_claims.owner')::oid and objid = hashtext($2)::oid and objsubid = 2)`,
		testwait.Receive(t, "the first write's backend", backends), peer.workflow.projectID, r.workflow.projectID).Scan(&holdsForeignToken); err != nil {
		t.Fatalf("read whether the first write holds OTHER's token: %v", err)
	}
	if !holdsForeignToken {
		t.Error("while the LEGION write waits for LEGION's counter, it does not hold OTHER's distinct token")
	}

	second := queueOnlyStates(peer, insertStateRows,
		staleStateRow(t, "OTHER", record.OutboxKindStateAdmission), staleStateRow(t, "LEGION", record.OutboxKindStateAdmission))
	secondEnds := startWorkerUpdate(t.Context(), func(ctx context.Context) error {
		return store.Transact(ctx, peer.workflow.pool, func(ctx context.Context, tx pgx.Tx) error {
			backends <- tx.Conn().PgConn().PID()
			return second(ctx)
		})
	})
	r.awaitEndsOrLockWaits(t, 2, firstEnds, secondEnds)
	var waitsForToken bool
	if err := r.pool.QueryRow(t.Context(), `select exists (select from pg_stat_activity where pid = $1 and `+lockwaittest.WaitingOn("advisory")+`)`,
		testwait.Receive(t, "the second write's backend", backends)).Scan(&waitsForToken); err != nil {
		t.Fatalf("read what the second write waits for: %v", err)
	}
	free, err := r.pool.Query(t.Context(), `select project from state_publication where project = 'OTHER' for update skip locked`)
	if err != nil {
		t.Fatalf("read whether OTHER's counter is free: %v", err)
	}
	freeCounters, err := pgx.CollectRows(free, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read whether OTHER's counter is free: %v", err)
	}
	if !waitsForToken || len(freeCounters) != 1 {
		t.Errorf("while the first write waits for LEGION's counter, the second waits for a token: %t, and OTHER's counter is free: %t; want both",
			waitsForToken, len(freeCounters) == 1)
	}

	freeCounter()
	finishWorkerUpdates(t, counterEnds, firstEnds, secondEnds)
	before.expectQueued(t, r,
		queuedState{"LEGION", record.OutboxKindStateChange, stateTestRun, 1},
		queuedState{"LEGION", record.OutboxKindStateAdmission, stateTestRun, 2},
		queuedState{"OTHER", record.OutboxKindStateChange, peerClaimRun, 1},
		queuedState{"OTHER", record.OutboxKindStateAdmission, peerClaimRun, 2})
}
