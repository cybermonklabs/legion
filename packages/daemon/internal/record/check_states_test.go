package record

import (
	"context"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	checkStatesRepo = "acme/widgets"
	checkStatesH1   = "1111111111111111111111111111111111111111"
	checkStatesH3   = "3333333333333333333333333333333333333333"
)

// Each test of this file holds the store as a Store, the interface a reader outside this package
// reads it through, so a check-state method Store does not carry fails the build of these tests.

// headStatesOf is what the store holds of issue's checks at head of checkStatesRepo.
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

// HeadStates reads each check of a head with its own roles and CI case: three checks of one head,
// each with roles of its own, one with none, come back each as it was put, so no read of one row
// carries into the state of another.
func TestHeadStatesReadsEachCheckAsItWasPut(t *testing.T) {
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

// The store keeps, for each check at each head of an issue, the state of the newest Dispatch event:
// a state at a lower sequence than the one it holds changes nothing, and one at a higher sequence
// replaces it. A state of the same check at another head, or of another issue at the same head,
// is a row of its own. A head's set of checks is kept behind the same guard, and a head with no
// set held reads as none, apart from a set of no checks.
func TestTheDaemonKeepsTheNewestStateOfEachCheckAtEachHead(t *testing.T) {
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
	if !putSet("ACME-1", checkStatesH1, []string{}, 9) {
		t.Fatal("the set of no checks at sequence 9 changed nothing, want it to replace sequence 7's")
	}
	if got := headStatesOf(t, st, "ACME-1", checkStatesH1).Checks; got == nil || len(got) != 0 {
		t.Fatalf("the set of H1 after sequence 9 = %#v, want a held set of no checks, not none", got)
	}
	if got := headStatesOf(t, st, "ACME-1", checkStatesH3).Checks; got != nil {
		t.Fatalf("the set of H3 = %#v, want none: no set of H3 was put", got)
	}
}

// A nil set is a set the event did not tell (intake.DispatchCheckState.Checks), and PutCheckSet
// writes nothing for it, whatever its sequence: a head with no set held still reads as none, not
// as a head with no check, and a held set, empty or not, stays as it was.
func TestANilSetIsNoSetOfTheHead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	var records Store = NewStore()
	putSet := func(head string, checks []string, seq int64) bool {
		t.Helper()
		var changed bool
		inTx(t, st, func(tx pgx.Tx) {
			var err error
			changed, err = records.PutCheckSet(ctx, tx, "ACME-1", checkStatesRepo, head, checks, seq)
			must(t, err)
		})
		return changed
	}

	if putSet(checkStatesH1, nil, 5) {
		t.Fatal("a nil set of H1 at sequence 5 changed the row, want nothing written")
	}
	if got := headStatesOf(t, st, "ACME-1", checkStatesH1).Checks; got != nil {
		t.Fatalf("the set of H1 after a nil set = %#v, want none held", got)
	}
	if !putSet(checkStatesH1, []string{}, 7) || putSet(checkStatesH1, nil, 9) {
		t.Fatal("the empty set of H1 at sequence 7 changed nothing, or a nil set at sequence 9 changed it")
	}
	if got := headStatesOf(t, st, "ACME-1", checkStatesH1).Checks; got == nil || len(got) != 0 {
		t.Fatalf("the set of H1 after a nil set over sequence 7's empty one = %#v, want the empty set kept", got)
	}
	if !putSet(checkStatesH3, []string{"k1"}, 3) || putSet(checkStatesH3, nil, 4) {
		t.Fatal("the set [k1] of H3 at sequence 3 changed nothing, or a nil set at sequence 4 changed it")
	}
	if got := headStatesOf(t, st, "ACME-1", checkStatesH3).Checks; !reflect.DeepEqual(got, []string{"k1"}) {
		t.Fatalf("the set of H3 after a nil set over sequence 3's [k1] = %#v, want [k1] kept", got)
	}
}

// The cursor of the boot's catch-up of check states reads 0 for an issue whose cursor was never
// set, and for one that holds no value, which the migration's nullable column lets a release that
// names no cursor leave. A raise lifts it from no value, a raise to a lower sequence leaves it where
// it stands, and a negative sequence is refused.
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
	inTx(t, st, func(tx pgx.Tx) { must(t, records.SetCheckStatesSeq(ctx, tx, issue.Key, 7)) })
	if got := cursor(); got != 7 {
		t.Fatalf("the cursor raised from no value = %d, want 7", got)
	}
	inTx(t, st, func(tx pgx.Tx) { must(t, records.SetCheckStatesSeq(ctx, tx, issue.Key, 3)) })
	if got := cursor(); got != 7 {
		t.Fatalf("the cursor after a raise to 3 = %d, want 7: it is never lowered", got)
	}
	if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return records.SetCheckStatesSeq(ctx, tx, issue.Key, -1)
	}); err == nil {
		t.Fatal("SetCheckStatesSeq took -1, want a negative sequence refused")
	}
}

// The boot's catch-up of check states reads only the issues the store records, so the cursor is
// kept on the issue's row alone: a raise of a key the store records no row of is no error and writes
// nothing, the read names no cursor of that key, and once the store records the issue its cursor is
// 0, so the next boot reads its log from the start. Control: with SetCheckStatesSeq refusing a key
// it matches no row of, the first raise fails.
func TestTheCheckStatesCursorOfAnIssueWithNoRowIsNotKept(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	var records Store = NewStore()
	issue := issueFixture("LEGION-287")
	cursors := func() map[string]int64 {
		t.Helper()
		var cursors map[string]int64
		inTx(t, st, func(tx pgx.Tx) {
			var err error
			cursors, err = records.CheckStatesSeqs(ctx, tx, []string{issue.Key})
			must(t, err)
		})
		return cursors
	}
	inTx(t, st, func(tx pgx.Tx) { must(t, records.SetCheckStatesSeq(ctx, tx, issue.Key, 30)) })
	if got := cursors(); len(got) != 0 {
		t.Fatalf("the cursors of %s, which the store records no row of, after a raise to 30 = %v, want none", issue.Key, got)
	}
	inTx(t, st, func(tx pgx.Tx) { must(t, writeIssue(ctx, tx, records, issue)) })
	if got, ok := cursors()[issue.Key]; !ok || got != 0 {
		t.Fatalf("the cursor once the store records the issue = %d (held %t), want 0: the raise before its row kept nothing", got, ok)
	}
}

// heldSerials is what the store holds of issue's serials: through, the highest serial with every
// serial from 1 to it held, and each serial held above it, in order.
func heldSerials(t *testing.T, st *store.Store, issue string) (int64, []string) {
	t.Helper()
	var through int64
	var above []string
	inTx(t, st, func(tx pgx.Tx) {
		must(t, tx.QueryRow(context.Background(), `select coalesce((select through from check_state_through where issue = $1), 0)`, issue).Scan(&through))
		above = rowsText(t, tx, `select serial::text from check_state_serials where issue = $1 order by serial`, issue)
	})
	return through, above
}

// The store keeps an issue's serials as through, the highest serial with every serial from 1 to it
// held, and a row for each serial held above it. Serials put in order leave no row, and a serial at
// or below through writes nothing, not even a new version of the issue's row. A serial above a gap
// waits as a row, and so does the next one above another gap; the serial that fills the lower gap
// raises through to the next gap and no further, keeping the row above it, and the serial that
// fills that gap raises through past it. One put can join a run, and a serial put twice above
// through is one row. Controls: with the put taking every serial above through as the next one,
// without the gap check, through passes the missing 4 at the put of 5 and the test fails at its
// read after 5 and 7; with the raise joining every row above serial, or raising through to the
// highest row, the put of 4 walks past the missing 6 and the test fails at its read after 4.
func TestInOrderSerialsLeaveNoRowAndAGapKeepsTheRowsAboveIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	var records Store = NewStore()
	hold := func(serials ...int64) {
		t.Helper()
		for _, serial := range serials {
			inTx(t, st, func(tx pgx.Tx) { must(t, records.PutCheckStateSerial(ctx, tx, "ACME-1", serial)) })
		}
	}
	holds := func(when string, through int64, above ...string) {
		t.Helper()
		gotThrough, gotAbove := heldSerials(t, st, "ACME-1")
		if gotThrough != through || !slices.Equal(gotAbove, above) {
			t.Fatalf("%s, ACME-1 holds through %d and the rows %v, want through %d and the rows %v", when, gotThrough, gotAbove, through, above)
		}
	}
	version := func() string {
		t.Helper()
		var xmin string
		inTx(t, st, func(tx pgx.Tx) {
			must(t, tx.QueryRow(ctx, `select xmin::text from check_state_through where issue = 'ACME-1'`).Scan(&xmin))
		})
		return xmin
	}

	hold(1, 2, 3)
	holds("after 1, 2 and 3", 3)
	before := version()
	hold(3, 2, 1)
	holds("after 3, 2 and 1 again", 3)
	if after := version(); after != before {
		t.Fatalf("a put at or below through wrote ACME-1's row of check_state_through (xmin %s, then %s), want it untouched", before, after)
	}
	hold(5, 7)
	holds("after 5 and 7", 3, "5", "7")
	hold(4)
	holds("after 4 fills the gap below 5", 5, "7")
	hold(6)
	holds("after 6 fills the gap below 7", 7)
	hold(9)
	holds("after 9", 7, "9")
	hold(8)
	holds("after 8 fills the gap", 9)
	hold(11, 12, 11)
	holds("after 11, 12 and 11 again", 9, "11", "12")
	hold(10)
	holds("after 10 joins the run of 11 and 12", 12)
}

// The fence of a tester's handoff at serial S passes only where the daemon holds every state event
// of the issue from serial 1 through S, which is where S is at or below the issue's through. With 3
// and 4 held, no fence above 0 passes, the fence of 4 among them: 1 and 2 are missing, as they are
// for an issue whose first events the daemon never applied, and 4, held above them, is no fence of
// its own. With 1, 2, 3, 4 and 6 held, the fence of 4 passes and the fence of 6 waits for 5, though
// 6 is held. A fence of 0 is a handoff written while the issue had no state event, which passes at
// once. A daemon that holds no serial of the issue waits for any fence above 0, and another issue's
// serials count for nothing. A serial is held once however often it is put, and a serial below 1
// is refused. Control: with the fence comparing S to the highest serial held rather than to
// through, the fence of 4 passes with 3 and 4 held, and the test fails there.
func TestTheStatesFenceNeedsEverySerialThroughTheHandoffs(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	var records Store = NewStore()
	hold := func(issue string, serials ...int64) {
		t.Helper()
		inTx(t, st, func(tx pgx.Tx) {
			for _, serial := range serials {
				must(t, records.PutCheckStateSerial(ctx, tx, issue, serial))
			}
		})
	}
	reached := func(issue string, serial int64) bool {
		t.Helper()
		var passes bool
		inTx(t, st, func(tx pgx.Tx) {
			var err error
			passes, err = records.StatesFenceReached(ctx, tx, issue, serial)
			must(t, err)
		})
		return passes
	}

	hold("ACME-2", 1, 2, 3, 4, 5, 6, 7)
	if !reached("ACME-1", 0) || reached("ACME-1", 1) {
		t.Fatal("with no serial of ACME-1 held, the fence of 0 must pass and the fence of 1 must wait, whatever ACME-2 holds")
	}
	hold("ACME-1", 3, 4, 4)
	for _, tc := range []struct {
		serial int64
		passes bool
	}{{0, true}, {1, false}, {2, false}, {3, false}, {4, false}, {5, false}} {
		if got := reached("ACME-1", tc.serial); got != tc.passes {
			t.Errorf("with 3 and 4 held, the fence of %d passes = %t, want %t", tc.serial, got, tc.passes)
		}
	}
	hold("ACME-1", 1, 2, 6)
	for _, tc := range []struct {
		serial int64
		passes bool
	}{{1, true}, {2, true}, {3, true}, {4, true}, {5, false}, {6, false}, {7, false}} {
		if got := reached("ACME-1", tc.serial); got != tc.passes {
			t.Errorf("with 1, 2, 3, 4 and 6 held, the fence of %d passes = %t, want %t", tc.serial, got, tc.passes)
		}
	}
	hold("ACME-1", 5)
	for _, tc := range []struct {
		serial int64
		passes bool
	}{{5, true}, {6, true}, {7, false}} {
		if got := reached("ACME-1", tc.serial); got != tc.passes {
			t.Errorf("with 1 to 6 held, the fence of %d passes = %t, want %t", tc.serial, got, tc.passes)
		}
	}

	if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return records.PutCheckStateSerial(ctx, tx, "ACME-1", 0)
	}); err == nil || !strings.Contains(err.Error(), "serial 0") {
		t.Fatalf("putting serial 0 answered %v, want an error naming it: a serial counts from 1", err)
	}
}

// Two puts of one issue in transactions of their own hold every serial and leave through at the
// end of the run they make between them, since the second waits on the first's lock of the issue's
// row of check_state_through and reads what the first committed. In each case serial 1 is held
// first; then one transaction puts one of 2 and 3 and stays open, a second puts the other, and the
// first commits once the second waits on it. Where the first puts 3 above the gap and the second
// fills it with 2, the second reads the row 3 after the first commits and raises through past it;
// where the first puts 2 and the second 3, the second reads through at 2 and raises it to 3. Each
// case ends at through 3 with no row. Control: with the put reading through without taking the
// row's lock, the second put does not wait, reads past the first's uncommitted write, and each case
// ends at through 2 with the row 3 above it.
func TestParallelPutsOfOneIssueHoldEverySerial(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	st := migratedStore(t)
	var records Store = NewStore()
	for _, tc := range []struct {
		issue         string
		first, second int64
	}{{"ACME-1", 3, 2}, {"ACME-2", 2, 3}} {
		inTx(t, st, func(tx pgx.Tx) { must(t, records.PutCheckStateSerial(ctx, tx, tc.issue, 1)) })
		first, err := st.Pool().BeginTx(ctx, pgx.TxOptions{})
		must(t, err)
		t.Cleanup(func() { _ = first.Rollback(context.Background()) })
		var holder int32
		must(t, first.QueryRow(ctx, "select pg_backend_pid()").Scan(&holder))
		must(t, records.PutCheckStateSerial(ctx, first, tc.issue, tc.first))
		second := make(chan error, 1)
		go func() {
			second <- store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				return records.PutCheckStateSerial(ctx, tx, tc.issue, tc.second)
			})
		}()
		testwait.Eventually(t, "the second put to wait on the first, or to end", func() bool {
			if len(second) == 1 {
				return true
			}
			var waiting bool
			err := st.Pool().QueryRow(ctx, `select exists (select 1 from pg_stat_activity where $1::int = any(pg_blocking_pids(pid)))`, holder).Scan(&waiting)
			return err == nil && waiting
		})
		must(t, first.Commit(ctx))
		must(t, testwait.Receive(t, "the second put", second))
		if through, above := heldSerials(t, st, tc.issue); through != 3 || len(above) != 0 {
			t.Errorf("after the put of %d and the put of %d beside it, %s holds through %d and the rows %v, want through 3 and no row",
				tc.first, tc.second, tc.issue, through, above)
		}
	}
}

// Every phase row reads back the verdict it was written with, whatever its check states serial: the
// workflow writes none on a tester's row that holds a serial, and the store only round-trips what
// it was given. Control: with phaseColumns masking a tester's verdict on a row with a serial, the
// rows with serial 3 and 0 read "".
func TestEveryPhaseRowReadsBackItsVerdict(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	var records Store = NewStore()
	issue := issueFixture("LEGION-288")
	inTx(t, st, func(tx pgx.Tx) { must(t, writeIssue(ctx, tx, records, issue)) })
	verdictOf := func(role claim.Role, serial *int64, verdict string) string {
		t.Helper()
		var read string
		inTx(t, st, func(tx pgx.Tx) {
			must(t, records.PutPhase(ctx, tx, PhaseRow{Issue: issue.Key, Role: role, Claim: claim.Token("legion-288-" + string(role)),
				HandoffCommit: checkStatesH1, StatesSerial: serial, Verdict: verdict, Summary: "done"}))
			rows, err := records.Phases(ctx, tx, issue.Key)
			must(t, err)
			for _, row := range rows {
				if row.Role == role {
					read = row.Verdict
				}
			}
		})
		return read
	}
	for _, tc := range []struct {
		name    string
		role    claim.Role
		serial  *int64
		verdict string
		want    string
	}{
		{"a tester's row with no serial", claim.RoleTester, nil, "pass", "pass"},
		{"the tester's row with serial 3", claim.RoleTester, new(int64(3)), "pass", "pass"},
		{"the tester's row with serial 0", claim.RoleTester, new(int64(0)), "fail", "fail"},
		{"the tester's row with no serial again", claim.RoleTester, nil, "fail", "fail"},
		{"a plan role's row with a serial", "checker", new(int64(3)), "fail", "fail"},
	} {
		if got := verdictOf(tc.role, tc.serial, tc.verdict); got != tc.want {
			t.Errorf("%s written with verdict %q reads %q, want %q", tc.name, tc.verdict, got, tc.want)
		}
	}
}
