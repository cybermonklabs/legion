package store_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// endsRig is a database with the processes a-1 and b-1 registered, both with an exit lock and no head.
func endsRig(t *testing.T) (st *store.Store, a, b store.PolicyReplica) {
	t.Helper()
	st = storetest.Open(t)
	replica := func(process, pod, serves string) store.PolicyReplica {
		return locked(store.PolicyReplica{Process: process, Pod: pod, Serves: serves, ProfileGeneration: 1, ProfileFileDigest: "one",
			ConfigurationDigest: "configuration", SnapshotDigest: "first", Serving: true, LiveFor: time.Hour})
	}
	a, b = replica("a-1", "pod-a", "https://a"), replica("b-1", "pod-b", "https://b")
	beatReplicas(t, st, a, b)
	return st, a, b
}

func readInventory(t *testing.T, st *store.Store) store.PolicyInventory {
	t.Helper()
	inventory, err := st.PolicyInventory(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return inventory
}

// recordedEnd is one end without its times.
type recordedEnd struct {
	process string
	proved  bool
}

func endsOf(inventory store.PolicyInventory) []recordedEnd {
	ends := make([]recordedEnd, 0, len(inventory.Ended))
	for _, ended := range inventory.Ended {
		ends = append(ends, recordedEnd{ended.Process, ended.Proved})
	}
	return ends
}

// ageEnds puts the ends of process, and nothing else, past further back.
func ageEnds(t *testing.T, st *store.Store, process string, past time.Duration) {
	t.Helper()
	tag, err := st.Pool.Exec(t.Context(), `update policy_replica_ends set ended_at = ended_at - $2::interval where process = $1`, process, past)
	if err != nil || tag.RowsAffected() == 0 {
		t.Fatalf("age the ends of %s: %d rows, %v; want one or more", process, tag.RowsAffected(), err)
	}
}

// TestEveryRowThatLeavesTheInventoryIsRecordedAsAnEnd: whoever takes a process's row off, the end is
// recorded in the same transaction, and as proved only where that transaction holds the proof. A delete
// that does not happen records none, and an end that cannot be written keeps the row.
//
// Control: the last row, where the trigger is off, records nothing, and the inventory then says that it
// covers nothing.
func TestEveryRowThatLeavesTheInventoryIsRecordedAsAnEnd(t *testing.T) {
	t.Parallel()
	exec := func(statement string, args ...any) func(context.Context, *store.Store) error {
		return func(ctx context.Context, st *store.Store) error {
			_, err := st.Pool.Exec(ctx, statement, args...)
			return err
		}
	}
	for _, row := range []struct {
		name string
		// with prepares the database, and leaves takes the row of a-1 off.
		with   func(*testing.T, *store.Store)
		leaves func(context.Context, *store.Store) error
		// ends is what is recorded, stays whether the row is still there, fails whether leaves fails,
		// and uncovered whether the record then covers nothing.
		ends                    []recordedEnd
		stays, fails, uncovered bool
	}{
		{name: "its clean stop", leaves: func(ctx context.Context, st *store.Store) error { return st.EndPolicyReplica(ctx, "a-1") },
			ends: []recordedEnd{{"a-1", true}}},
		{name: "the proof that it has exited", with: func(t *testing.T, st *store.Store) { silenceReplica(t, st, "a-1") },
			leaves: func(ctx context.Context, st *store.Store) error {
				_, err := st.RetireExitedReplica(ctx, locked(store.PolicyReplica{Process: "a-1", Pod: "pod-a"}))
				return err
			}, ends: []recordedEnd{{"a-1", true}}},
		{name: "the clean stop of an older image", leaves: exec(olderStop, "a-1"), ends: []recordedEnd{{"a-1", false}}},
		{name: "a delete by hand of every row", leaves: exec(`delete from policy_replicas where serves = 'https://a'`), ends: []recordedEnd{{"a-1", false}}},
		{name: "a delete where triggers do not fire", leaves: exec(`begin; set local session_replication_role = replica; delete from policy_replicas where process = 'a-1'; commit`),
			ends: []recordedEnd{{"a-1", false}}},
		{name: "a delete that is rolled back", leaves: func(ctx context.Context, st *store.Store) error {
			tx, err := st.Pool.Begin(ctx)
			if err != nil {
				return err
			}
			defer tx.Rollback(ctx)
			_, err = tx.Exec(ctx, olderStop, "a-1")
			return err
		}, stays: true},
		{name: "an older image's delete for silence, which the table refuses", with: func(t *testing.T, st *store.Store) { silenceReplicaPast(t, st, "a-1", 61*time.Minute) },
			leaves: exec(olderStop, "a-1"), stays: true},
		{name: "a truncate", leaves: exec(`truncate policy_replicas`), stays: true, fails: true},
		{name: "a proof while the end cannot be written", with: func(t *testing.T, st *store.Store) {
			if err := exec(`alter table policy_replica_ends add constraint full_up check (process <> 'a-1')`)(t.Context(), st); err != nil {
				t.Fatal(err)
			}
		}, leaves: func(ctx context.Context, st *store.Store) error { return st.EndPolicyReplica(ctx, "a-1") }, stays: true, fails: true},
		{name: "control: the trigger is off", with: func(t *testing.T, st *store.Store) {
			if err := exec(`alter table policy_replicas disable trigger policy_replicas_record_end`)(t.Context(), st); err != nil {
				t.Fatal(err)
			}
		}, leaves: func(ctx context.Context, st *store.Store) error { return st.EndPolicyReplica(ctx, "a-1") }, uncovered: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			st, _, _ := endsRig(t)
			if row.with != nil {
				row.with(t, st)
			}
			if err := row.leaves(t.Context(), st); (err != nil) != row.fails {
				t.Fatalf("taking the row of a-1 off = %v; want it to fail: %t", err, row.fails)
			}
			inventory := readInventory(t, st)
			if got := endsOf(inventory); !slices.Equal(got, row.ends) {
				t.Errorf("the ends recorded = %+v; want %+v", got, row.ends)
			}
			if stays := isRegistered(t, st, "a-1"); stays != row.stays {
				t.Errorf("a-1 is still registered: %t; want %t", stays, row.stays)
			}
			if !isRegistered(t, st, "b-1") {
				t.Error("b-1 is not registered any more")
			}
			if inventory.CompleteFrom.IsZero() != row.uncovered {
				t.Errorf("the record covers from %s; want it to cover nothing: %t", inventory.CompleteFrom, row.uncovered)
			}
			for _, ended := range inventory.Ended {
				if ended.Serves != "https://a" || ended.Pod != "pod-a" || ended.RegisteredAt.IsZero() || !ended.EndedAt.After(ended.RegisteredAt) ||
					!ended.RegisteredAt.After(inventory.CompleteFrom) || ended.EndedAt.After(inventory.CompleteTo) {
					t.Errorf("the end %+v, read as covering %s to %s; want a's address and pod, and its times in that order", ended, inventory.CompleteFrom, inventory.CompleteTo)
				}
			}
		})
	}
}

// TestAProcessThatRegistersAgainEndsEachTime: a process whose row was deleted while it ran registers
// again and stops. Both ends are recorded, and a beat does not move the time it registered.
func TestAProcessThatRegistersAgainEndsEachTime(t *testing.T) {
	t.Parallel()
	st, a, _ := endsRig(t)
	registeredAt := func() time.Time {
		t.Helper()
		for _, address := range readInventory(t, st).Addresses {
			for _, process := range address.Processes {
				if process.Process == a.Process {
					return process.RegisteredAt
				}
			}
		}
		t.Fatal("a-1 is not registered")
		return time.Time{}
	}
	first := registeredAt()
	beatReplicas(t, st, a)
	if _, err := st.Pool.Exec(t.Context(), olderBeat, olderBeatArgs(a)...); err != nil {
		t.Fatalf("a beat of the older image: %v", err)
	}
	if again := registeredAt(); !again.Equal(first) {
		t.Fatalf("after two beats a-1 is registered at %s; want %s still", again, first)
	}
	if _, err := st.Pool.Exec(t.Context(), olderStop, a.Process); err != nil {
		t.Fatal(err)
	}
	beatReplicas(t, st, a)
	second := registeredAt()
	if !second.After(first) {
		t.Fatalf("registered again, a-1 has the time %s; want one after %s", second, first)
	}
	if err := st.EndPolicyReplica(t.Context(), a.Process); err != nil {
		t.Fatal(err)
	}
	ends := readInventory(t, st).Ended
	if len(ends) != 2 || ends[0].Proved || !ends[1].Proved || !ends[0].RegisteredAt.Equal(first) || !ends[1].RegisteredAt.Equal(second) {
		t.Fatalf("the ends = %+v; want the deleted row's, not proved, and then the clean stop's, proved", ends)
	}
}

// TestAnOldEndGoesOnlyWithTheTimeItCovered: a proved end older than 48 hours goes at the next end, with
// the earlier ends of its process, and the record then begins only after it. An end that is not proved
// stays however old it is, and so does a proved one of less than 48 hours. The beginning never moves back.
func TestAnOldEndGoesOnlyWithTheTimeItCovered(t *testing.T) {
	t.Parallel()
	st, a, b := endsRig(t)
	ctx := t.Context()
	run := func(statement string, args ...any) {
		t.Helper()
		if _, err := st.Pool.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	end := func(process string) {
		t.Helper()
		if err := st.EndPolicyReplica(ctx, process); err != nil {
			t.Fatal(err)
		}
	}
	named := func(process string) store.PolicyReplica {
		r := a
		r.Process = process
		return r
	}
	// The record began four days ago, so what moves it up is an end.
	run(`update policy_replica_record set complete_from = complete_from - interval '96 hours'`)
	begun := readInventory(t, st).CompleteFrom

	run(olderStop, a.Process) // a-1, not proved
	beatReplicas(t, st, a, named("a-young"), named("a-last"), named("a-later"))
	end(a.Process)            // a-1, proved
	run(olderStop, b.Process) // b-1, not proved
	end("a-young")
	// They are aged only now, since each end prunes.
	ageEnds(t, st, a.Process, 49*time.Hour)
	ageEnds(t, st, b.Process, 72*time.Hour)
	ageEnds(t, st, "a-young", 47*time.Hour)
	aged := readInventory(t, st)
	if want := []recordedEnd{{"b-1", false}, {"a-1", false}, {"a-1", true}, {"a-young", true}}; !slices.Equal(endsOf(aged), want) || !aged.CompleteFrom.Equal(begun) {
		t.Fatalf("before the next end the record holds %+v from %s; want %+v from %s", endsOf(aged), aged.CompleteFrom, want, begun)
	}
	proved := aged.Ended[2].EndedAt

	// While another end's transaction prunes, an end waits for nobody and leaves the pruning to a later one.
	pruning, err := st.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer pruning.Rollback(context.WithoutCancel(ctx))
	if _, err := pruning.Exec(ctx, `select from policy_replica_record where singleton for update`); err != nil {
		t.Fatal(err)
	}
	testwait.Returns(t, "an end while another one prunes", func() {
		if err := st.EndPolicyReplica(ctx, "a-last"); err != nil {
			t.Errorf("EndPolicyReplica(a-last) = %v", err)
		}
	})
	if got := readInventory(t, st); len(got.Ended) != 5 || !got.CompleteFrom.Equal(begun) {
		t.Fatalf("an end beside another one's pruning left %+v from %s; want all four and its own, from %s", endsOf(got), got.CompleteFrom, begun)
	}
	if err := pruning.Rollback(ctx); err != nil {
		t.Fatal(err)
	}

	end("a-later")
	pruned := readInventory(t, st)
	if want := []recordedEnd{{"b-1", false}, {"a-young", true}, {"a-last", true}, {"a-later", true}}; !slices.Equal(endsOf(pruned), want) {
		t.Fatalf("after the next end the record holds %+v; want %+v", endsOf(pruned), want)
	}
	if !pruned.CompleteFrom.Equal(proved) {
		t.Fatalf("the record begins at %s; want the end that went, %s", pruned.CompleteFrom, proved)
	}

	// An end older than the beginning goes without moving it back.
	ageEnds(t, st, "a-later", 80*time.Hour)
	beatReplicas(t, st, named("a-final"))
	end("a-final")
	if got := readInventory(t, st); !got.CompleteFrom.Equal(proved) || slices.Contains(endsOf(got), recordedEnd{"a-later", true}) {
		t.Fatalf("after an older end went the record holds %+v from %s; want a-later gone and the beginning still %s", endsOf(got), got.CompleteFrom, proved)
	}
}

// TestARecordThatCanMissAnEndCoversNothing: the inventory answers a beginning only while both triggers
// fire in every session.
func TestARecordThatCanMissAnEndCoversNothing(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, change string
		covers       bool
	}{
		{"both triggers fire always", `select 1`, true},
		{"the end's fires in some sessions only", `alter table policy_replicas enable trigger policy_replicas_record_end`, false},
		{"the end's is gone", `drop trigger policy_replicas_record_end on policy_replicas`, false},
		{"the truncate's is off", `alter table policy_replicas disable trigger policy_replicas_not_truncated`, false},
		{"the beginning is gone", `delete from policy_replica_record`, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			st, _, _ := endsRig(t)
			if _, err := st.Pool.Exec(t.Context(), row.change); err != nil {
				t.Fatalf("%s: %v", row.change, err)
			}
			inventory := readInventory(t, st)
			if covers := !inventory.CompleteFrom.IsZero(); covers != row.covers || inventory.CompleteTo.IsZero() {
				t.Errorf("the record covers %s to %s; want a beginning: %t, and always an end", inventory.CompleteFrom, inventory.CompleteTo, row.covers)
			}
			if len(inventory.Addresses) != 2 {
				t.Errorf("the inventory lists %d addresses; want both", len(inventory.Addresses))
			}
		})
	}
}

// TestAnInventoryHoldsAnEndingProcessOnce: a process whose end has not committed is read as registered,
// and once it has committed as ended: never as both, and never as neither.
func TestAnInventoryHoldsAnEndingProcessOnce(t *testing.T) {
	t.Parallel()
	st, a, _ := endsRig(t)
	ctx := t.Context()
	ending, err := st.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		t.Fatal(err)
	}
	defer ending.Rollback(context.WithoutCancel(ctx))
	if _, err := ending.Exec(ctx, olderStop, a.Process); err != nil {
		t.Fatal(err)
	}
	listed := func() (registered, ended bool) {
		t.Helper()
		inventory := readInventory(t, st)
		for _, address := range inventory.Addresses {
			registered = registered || slices.ContainsFunc(address.Processes, func(r store.PolicyReplica) bool { return r.Process == a.Process })
		}
		return registered, slices.ContainsFunc(inventory.Ended, func(e store.EndedReplica) bool { return e.Process == a.Process })
	}
	if registered, ended := listed(); !registered || ended {
		t.Fatalf("before its end commits a-1 is registered: %t, ended: %t; want it registered alone", registered, ended)
	}
	if err := ending.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if registered, ended := listed(); registered || !ended {
		t.Fatalf("after its end committed a-1 is registered: %t, ended: %t; want it ended alone", registered, ended)
	}
}
