package record

import (
	"context"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
)

const (
	checkStatesRepo = "acme/widgets"
	checkStatesH1   = "1111111111111111111111111111111111111111"
	checkStatesH3   = "3333333333333333333333333333333333333333"
)

func headStatesOf(t *testing.T, st *store.Store, issue, head string) HeadStates {
	t.Helper()
	var records Store = NewStore()
	var held HeadStates
	inTx(t, st, func(tx pgx.Tx) {
		var err error
		held, err = records.HeadStates(context.Background(), tx, issue, checkStatesRepo, head)
		must(t, err)
	})
	return held
}

func TestHeadStatesReadsEachCheckAsItWasPut(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	var records Store = NewStore()
	put := []HeldCheckState{
		{Issue: "ACME-1", Repo: checkStatesRepo, Head: checkStatesH1, Check: "k1", State: "yes", Roles: []string{"implementer", "tester"}, Seq: 3},
		{Issue: "ACME-1", Repo: checkStatesRepo, Head: checkStatesH1, Check: "k2", State: "yes", Roles: []string{"ci"}, CICase: "success", Seq: 4},
		{Issue: "ACME-1", Repo: checkStatesRepo, Head: checkStatesH1, Check: "k3", State: "no", Reason: "no_result", Roles: []string{}, CICase: "not_completed", Seq: 5},
	}
	want := HeadStates{Checks: []string{"k1", "k2", "k3"}, States: map[string]HeldCheckState{}}
	inTx(t, st, func(tx pgx.Tx) {
		for _, state := range put {
			_, err := records.PutCheckState(ctx, tx, state)
			must(t, err)
			want.States[state.Check] = state
		}
		_, err := records.PutCheckSet(ctx, tx, "ACME-1", checkStatesRepo, checkStatesH1, want.Checks, 5)
		must(t, err)
	})
	if held := headStatesOf(t, st, "ACME-1", checkStatesH1); !reflect.DeepEqual(held, want) {
		t.Fatalf("ACME-1 at H1 = %#v, want %#v", held, want)
	}
}

func TestTheHeldCheckStatesCarryAnEventOnlyWhenNoRowWouldTakeIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	var records Store = NewStore()
	var held HeldCheckStateSeqs
	inTx(t, st, func(tx pgx.Tx) {
		_, err := records.PutCheckSet(ctx, tx, "ACME-1", checkStatesRepo, checkStatesH1, []string{"k1", "k2"}, 9)
		must(t, err)
		_, err = records.PutCheckState(ctx, tx, HeldCheckState{Issue: "ACME-1", Repo: checkStatesRepo, Head: checkStatesH1, Check: "k1", State: "yes", Seq: 7})
		must(t, err)
		_, err = records.PutCheckState(ctx, tx, HeldCheckState{Issue: "ACME-2", Repo: checkStatesRepo, Head: checkStatesH3, Check: "k1", State: "yes", Seq: 20})
		must(t, err)
		held, err = records.HeldCheckStateSeqs(ctx, tx, "ACME-1")
		must(t, err)
	})
	for _, event := range []struct {
		what, head, check string
		seq               int64
		carried           bool
	}{
		{"a state of k1 at the held state's own sequence", checkStatesH1, "k1", 7, true},
		{"a state of k1 below the held state", checkStatesH1, "k1", 5, true},
		{"a state of k1 above the held state and below the held set", checkStatesH1, "k1", 8, false},
		{"a state of k2, which holds no state", checkStatesH1, "k2", 5, false},
		{"a set alone at the held set's sequence", checkStatesH1, "", 9, true},
		{"a set alone above the held set", checkStatesH1, "", 10, false},
		{"a state at a head ACME-1 holds no set of, which another issue holds", checkStatesH3, "k1", 1, false},
	} {
		if got := held.Carries(checkStatesRepo, event.head, event.check, event.seq); got != event.carried {
			t.Errorf("%s at %d: carried = %t, want %t", event.what, event.seq, got, event.carried)
		}
	}
}

func TestTheDaemonKeepsTheNewestStateOfEachCheckAtEachHead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	var records Store = NewStore()
	k1 := func(issue, head, state, reason string, seq int64) HeldCheckState {
		return HeldCheckState{Issue: issue, Repo: checkStatesRepo, Head: head, Check: "k1", State: state, Reason: reason,
			Roles: []string{"tester"}, CICase: "", Seq: seq}
	}
	put := func(state HeldCheckState) bool {
		t.Helper()
		var changed bool
		inTx(t, st, func(tx pgx.Tx) {
			var err error
			changed, err = records.PutCheckState(ctx, tx, state)
			must(t, err)
		})
		return changed
	}
	putSet := func(issue, head string, checks []string, seq int64) bool {
		t.Helper()
		var changed bool
		inTx(t, st, func(tx pgx.Tx) {
			var err error
			changed, err = records.PutCheckSet(ctx, tx, issue, checkStatesRepo, head, checks, seq)
			must(t, err)
		})
		return changed
	}
	stateAt := func(issue, head string) HeldCheckState {
		t.Helper()
		held := headStatesOf(t, st, issue, head)
		if len(held.States) != 1 {
			t.Fatalf("the states of %s at %s = %#v, want k1's alone", issue, head, held.States)
		}
		return held.States["k1"]
	}

	if held := headStatesOf(t, st, "ACME-1", checkStatesH1); held.Checks != nil || len(held.States) != 0 {
		t.Fatalf("the store before any event holds %#v at H1, want no set and no state", held)
	}
	yes7 := k1("ACME-1", checkStatesH1, "yes", "", 7)
	if !put(yes7) {
		t.Fatal("the state of k1 at H1 at sequence 7 changed nothing, want it kept")
	}
	if got := stateAt("ACME-1", checkStatesH1); !reflect.DeepEqual(got, yes7) {
		t.Fatalf("k1 at H1 after sequence 7 = %#v, want %#v", got, yes7)
	}
	if put(k1("ACME-1", checkStatesH1, "no", "fail", 5)) {
		t.Fatal("the late state of k1 at H1 at sequence 5 changed the row, want the state of sequence 7 kept")
	}
	if got := stateAt("ACME-1", checkStatesH1); !reflect.DeepEqual(got, yes7) {
		t.Fatalf("k1 at H1 after the late sequence 5 = %#v, want the state of sequence 7 kept: %#v", got, yes7)
	}
	no9 := k1("ACME-1", checkStatesH1, "no", "no_result", 9)
	no9.CICase = "not_completed"
	if !put(no9) {
		t.Fatal("the state of k1 at H1 at sequence 9 changed nothing, want it to replace sequence 7's")
	}
	if got := stateAt("ACME-1", checkStatesH1); !reflect.DeepEqual(got, no9) {
		t.Fatalf("k1 at H1 after sequence 9 = %#v, want %#v", got, no9)
	}
	if put(no9) {
		t.Fatal("the state of sequence 9 put again changed the row, want nothing changed")
	}

	yes3 := k1("ACME-1", checkStatesH3, "yes", "", 3)
	other := k1("ACME-2", checkStatesH1, "unknown", "pass_and_fail", 12)
	if !put(yes3) || !put(other) {
		t.Fatal("a state of k1 at H3, or of another issue at H1, changed nothing, want each kept as a row of its own")
	}
	if got := stateAt("ACME-1", checkStatesH1); !reflect.DeepEqual(got, no9) {
		t.Fatalf("k1 at H1 after the states at H3 and of ACME-2 = %#v, want sequence 9's untouched: %#v", got, no9)
	}
	if got := stateAt("ACME-1", checkStatesH3); !reflect.DeepEqual(got, yes3) {
		t.Fatalf("k1 at H3 = %#v, want %#v", got, yes3)
	}
	if got := stateAt("ACME-2", checkStatesH1); !reflect.DeepEqual(got, other) {
		t.Fatalf("ACME-2's k1 at H1 = %#v, want %#v", got, other)
	}

	if !putSet("ACME-1", checkStatesH1, []string{"k1", "k2"}, 7) {
		t.Fatal("the set of H1 at sequence 7 changed nothing, want it kept")
	}
	if putSet("ACME-1", checkStatesH1, []string{"k1"}, 5) {
		t.Fatal("the late set of H1 at sequence 5 changed the row, want the set of sequence 7 kept")
	}
	if got := headStatesOf(t, st, "ACME-1", checkStatesH1).Checks; !reflect.DeepEqual(got, []string{"k1", "k2"}) {
		t.Fatalf("the set of H1 after the late sequence 5 = %#v, want sequence 7's [k1 k2]", got)
	}
	if !putSet("ACME-1", checkStatesH1, nil, 9) {
		t.Fatal("the set of no checks at sequence 9 changed nothing, want it to replace sequence 7's")
	}
	if got := headStatesOf(t, st, "ACME-1", checkStatesH1).Checks; got == nil || len(got) != 0 {
		t.Fatalf("the set of H1 after sequence 9 = %#v, want a held set of no checks, not none", got)
	}
	if got := headStatesOf(t, st, "ACME-1", checkStatesH3).Checks; got != nil {
		t.Fatalf("the set of H3 = %#v, want none: no set of H3 was put", got)
	}
}

func TestTheCheckStatesCursorIsRaisedAndNeverLowered(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	var records Store = NewStore()
	issue := issueFixture("LEGION-286")
	cursor := func() int64 {
		t.Helper()
		var cursors map[string]int64
		inTx(t, st, func(tx pgx.Tx) {
			var err error
			cursors, err = records.CheckStatesSeqs(ctx, tx, []string{issue.Key})
			must(t, err)
		})
		seq, ok := cursors[issue.Key]
		if !ok {
			t.Fatalf("the cursors %v hold no row of %s, which the store records", cursors, issue.Key)
		}
		return seq
	}
	inTx(t, st, func(tx pgx.Tx) { seedAt(t, tx, issue, issue.Phase) })
	if got := cursor(); got != 0 {
		t.Fatalf("the cursor of an issue never read = %d, want 0", got)
	}
	if _, err := st.Pool().Exec(ctx, `update issues set check_states_seq = null where key = $1`, issue.Key); err != nil {
		t.Fatalf("clear the issue's cursor: %v", err)
	}
	if got := cursor(); got != 0 {
		t.Fatalf("the cursor with no value = %d, want 0", got)
	}
	inTx(t, st, func(tx pgx.Tx) { must(t, records.SetCheckStatesSeq(ctx, tx, issue.Key, 7, 0)) })
	if got := cursor(); got != 7 {
		t.Fatalf("the cursor raised from no value = %d, want 7", got)
	}
	inTx(t, st, func(tx pgx.Tx) { must(t, records.SetCheckStatesSeq(ctx, tx, issue.Key, 3, 0)) })
	if got := cursor(); got != 7 {
		t.Fatalf("the cursor after a raise to 3 = %d, want 7: it is never lowered", got)
	}
	if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return records.SetCheckStatesSeq(ctx, tx, issue.Key, -1, 0)
	}); err == nil {
		t.Fatal("SetCheckStatesSeq took -1, want a negative sequence refused")
	}

	heldSerial := func() int64 {
		t.Helper()
		var held int64
		if err := st.Pool().QueryRow(ctx, `select check_states_serial from issues where key = $1`, issue.Key).Scan(&held); err != nil {
			t.Fatalf("read the issue's serial: %v", err)
		}
		return held
	}
	for _, step := range []struct {
		what                   string
		seq, serial            int64
		raise                  bool
		wantCursor, wantSerial int64
	}{
		{"a live state event of serial 2 at 9, with serial 1 unapplied, raises nothing", 9, 2, true, 7, 0},
		{"a live state event of serial 1 at 8 raises both", 8, 1, true, 8, 1},
		{"the live state event of serial 2 at 9 then raises both", 9, 2, true, 9, 2},
		{"a live state event with no serial raises nothing", 12, 0, true, 9, 2},
		{"a live state event of a lower serial at a lower sequence lowers nothing", 5, 1, true, 9, 2},
		{"the catch-up's write of serial 6 at 20 raises both", 20, 6, false, 20, 6},
		{"the catch-up's write of no serial at 15 lowers nothing", 15, 0, false, 20, 6},
		{"a live state event of a serial already held raises nothing", 25, 1, true, 20, 6},
	} {
		inTx(t, st, func(tx pgx.Tx) {
			if step.raise {
				must(t, records.RaiseCheckStatesSerial(ctx, tx, issue.Key, step.seq, step.serial))
				return
			}
			must(t, records.SetCheckStatesSeq(ctx, tx, issue.Key, step.seq, step.serial))
		})
		if got, held := cursor(), heldSerial(); got != step.wantCursor || held != step.wantSerial {
			t.Fatalf("%s: the cursor and serial = %d, %d; want %d, %d", step.what, got, held, step.wantCursor, step.wantSerial)
		}
	}
}
