package record

import (
	"context"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
)

// The store keeps one write for each issue and reading (RecordOwnWriteAsker), and a row that stands
// is answered as it stands and never written over, whatever asks after it: a second write of
// another status or another asker, the same write under another operation, and the daemon's own
// write of the same status under another writer all leave it, and the call answers it and that it
// recorded nothing. The row holds no time, so nothing it holds can expire. Two writes are the same
// write (OwnWriteAsker.SameWrite) where a caller asked both for the same status at the same reading
// whatever their operations, and, for the daemon's own write, which no caller asked for, only under
// one operation. TakeOwnWriteAsker, a real event of the issue at a sequence, deletes every row of the
// issue below that sequence and answers the one of the highest reading, and leaves the issue's rows
// at or above it and every row of another issue; taken again it answers none. DropOwnWriteAsker
// deletes the one row of its reading and operation, and leaves a row of the reading under another
// operation. A write at no reading, or with no operation, is refused.
func TestOwnWriteAskersAreTakenByTheFirstFactPastTheirReading(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	const askers = `select row(issue, reading_seq, status, requester, person, operation)::text from own_write_askers order by issue, reading_seq`
	record := func(tx pgx.Tx, asker OwnWriteAsker) (OwnWriteAsker, bool) {
		t.Helper()
		held, recorded, err := records.RecordOwnWriteAsker(ctx, tx, asker)
		must(t, err)
		return held, recorded
	}
	first := OwnWriteAsker{Issue: "ACME-1", ReadingSeq: 3, Status: "todo", Requester: claim.RoleController, Operation: "legion:set_status:ACME-1:k1"}
	inTx(t, st, func(tx pgx.Tx) {
		if held, recorded := record(tx, first); !recorded || held != first {
			t.Fatalf("the first write of ACME-1 at sequence 3 answered %+v, recorded %t; want it recorded as given", held, recorded)
		}
		for _, second := range []OwnWriteAsker{
			{Issue: "ACME-1", ReadingSeq: 3, Status: "backlog", Requester: claim.RoleArchitect, Operation: "legion:rerun_child:ACME-1:k2"},
			{Issue: "ACME-1", ReadingSeq: 3, Status: "todo", Requester: RequesterPerson, Person: "operator", Operation: "legion:set_status:ACME-1:k3"},
			{Issue: "ACME-1", ReadingSeq: 3, Status: "todo", Requester: claim.RoleController, Operation: "legion:set_status:ACME-1:k4"},
			{Issue: "ACME-1", ReadingSeq: 3, Status: "todo", Operation: "legion:outbox:9"},
		} {
			if held, recorded := record(tx, second); recorded || held != first {
				t.Fatalf("the write %+v at a reading where one stands answered %+v, recorded %t; want the standing one, nothing recorded", second, held, recorded)
			}
		}
		if got, want := rowsText(t, tx, askers), []string{`(ACME-1,3,todo,controller,"",legion:set_status:ACME-1:k1)`}; !reflect.DeepEqual(got, want) {
			t.Fatalf("the rows after the later writes = %q, want the first as it stood, %q", got, want)
		}
		for _, tc := range []struct {
			other OwnWriteAsker
			same  bool
		}{
			{OwnWriteAsker{Issue: "ACME-1", ReadingSeq: 3, Status: "todo", Requester: claim.RoleController, Operation: "legion:set_status:ACME-1:k4"}, true},
			{OwnWriteAsker{Issue: "ACME-1", ReadingSeq: 3, Status: "backlog", Requester: claim.RoleController, Operation: "legion:set_status:ACME-1:k1"}, false},
			{OwnWriteAsker{Issue: "ACME-1", ReadingSeq: 3, Status: "todo", Requester: RequesterPerson, Person: "operator", Operation: "legion:set_status:ACME-1:k1"}, false},
			{OwnWriteAsker{Issue: "ACME-1", ReadingSeq: 4, Status: "todo", Requester: claim.RoleController, Operation: "legion:set_status:ACME-1:k1"}, false},
		} {
			if got := first.SameWrite(tc.other); got != tc.same {
				t.Fatalf("SameWrite(%+v) of %+v = %t, want %t", tc.other, first, got, tc.same)
			}
		}
		daemon := OwnWriteAsker{Issue: "ACME-9", ReadingSeq: 2, Status: "in_progress", Operation: "legion:outbox:7"}
		if !daemon.SameWrite(daemon) || daemon.SameWrite(OwnWriteAsker{Issue: "ACME-9", ReadingSeq: 2, Status: "in_progress", Operation: "legion:outbox:8"}) {
			t.Fatal("the daemon's own write is the same write only under its own operation")
		}
		for _, asker := range []OwnWriteAsker{
			{Issue: "ACME-1", ReadingSeq: 5, Status: "todo", Requester: RequesterPerson, Person: "operator", Operation: "legion:set_status:ACME-1:k5"},
			{Issue: "ACME-1", ReadingSeq: 7, Status: "todo", Requester: claim.RoleArchitect, Operation: "legion:rerun_child:ACME-1:k6"},
			{Issue: "ACME-2", ReadingSeq: 4, Status: "icebox", Operation: "legion:outbox:3"},
		} {
			if _, recorded := record(tx, asker); !recorded {
				t.Fatalf("the write %+v was not recorded", asker)
			}
		}
		taken, err := records.TakeOwnWriteAsker(ctx, tx, "ACME-1", 6)
		must(t, err)
		if want := (OwnWriteAsker{Issue: "ACME-1", ReadingSeq: 5, Status: "todo", Requester: RequesterPerson, Person: "operator", Operation: "legion:set_status:ACME-1:k5"}); taken == nil || *taken != want {
			t.Fatalf("the event of ACME-1 at sequence 6 took %+v, want %+v, the row of the highest reading below it", taken, want)
		}
		if got, want := rowsText(t, tx, askers), []string{`(ACME-1,7,todo,architect,"",legion:rerun_child:ACME-1:k6)`, `(ACME-2,4,icebox,"","",legion:outbox:3)`}; !reflect.DeepEqual(got, want) {
			t.Fatalf("the rows after the take = %q, want %q: every row of ACME-1 below 6 goes, and no other", got, want)
		}
		if again, err := records.TakeOwnWriteAsker(ctx, tx, "ACME-1", 6); err != nil || again != nil {
			t.Fatalf("a second event of ACME-1 at sequence 6 took %+v, %v, want none", again, err)
		}
		must(t, records.DropOwnWriteAsker(ctx, tx, OwnWriteAsker{Issue: "ACME-1", ReadingSeq: 7, Operation: "legion:rerun_child:ACME-1:another"}))
		if got := rowsText(t, tx, askers); len(got) != 2 {
			t.Fatalf("the rows after a drop under another operation = %q, want both left", got)
		}
		must(t, records.DropOwnWriteAsker(ctx, tx, OwnWriteAsker{Issue: "ACME-1", ReadingSeq: 7, Operation: "legion:rerun_child:ACME-1:k6"}))
		if got, want := rowsText(t, tx, askers), []string{`(ACME-2,4,icebox,"","",legion:outbox:3)`}; !reflect.DeepEqual(got, want) {
			t.Fatalf("the rows after the drop = %q, want %q", got, want)
		}
		for _, refused := range []OwnWriteAsker{
			{Issue: "ACME-3", Status: "todo", Requester: claim.RoleController, Operation: "legion:set_status:ACME-3:k7"},
			{Issue: "ACME-3", ReadingSeq: 2, Status: "todo", Requester: claim.RoleController},
		} {
			if _, _, err := records.RecordOwnWriteAsker(ctx, tx, refused); err == nil {
				t.Fatalf("the write %+v was recorded, want it refused", refused)
			}
		}
	})
}

// OwnWriteAskersBelow is every row of one issue at a reading below a sequence, lowest reading
// first, each with the sequence its write landed at where it is known, and none of another issue
// or at or above the sequence. OwnWriteAskerIssues is each issue that holds a row of a write a
// caller asked for: an issue whose rows are all the daemon's own is not one.
func TestOwnWriteAskersBelowASequenceAndTheIssuesThatHoldThem(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	inTx(t, st, func(tx pgx.Tx) {
		operator := OwnWriteAsker{Issue: "ACME-1", ReadingSeq: 3, Status: "todo", Requester: RequesterPerson, Person: "operator", Operation: "legion:set_status:ACME-1:k3"}
		controller := OwnWriteAsker{Issue: "ACME-1", ReadingSeq: 5, Status: "todo", Requester: claim.RoleController, Operation: "legion:set_status:ACME-1:k5"}
		for _, asker := range []OwnWriteAsker{
			controller, operator,
			{Issue: "ACME-1", ReadingSeq: 8, Status: "todo", Requester: claim.RoleArchitect, Operation: "legion:rerun_child:ACME-1:k8"},
			{Issue: "ACME-2", ReadingSeq: 4, Status: "icebox", Operation: "legion:outbox:3"},
			{Issue: "ACME-3", ReadingSeq: 2, Status: "backlog", Requester: claim.RoleController, Operation: "legion:set_status:ACME-3:k2"},
		} {
			if _, recorded, err := records.RecordOwnWriteAsker(ctx, tx, asker); err != nil || !recorded {
				t.Fatalf("record %+v = %t, %v; want it recorded", asker, recorded, err)
			}
		}
		must(t, records.LandOwnWriteAsker(ctx, tx, controller, 6))
		below, err := records.OwnWriteAskersBelow(ctx, tx, "ACME-1", 8)
		must(t, err)
		controller.LandedSeq = 6
		if want := []OwnWriteAsker{operator, controller}; !reflect.DeepEqual(below, want) {
			t.Fatalf("the rows of ACME-1 below 8 = %+v, want %+v", below, want)
		}
		issues, err := records.OwnWriteAskerIssues(ctx, tx)
		must(t, err)
		if want := []string{"ACME-1", "ACME-3"}; !reflect.DeepEqual(issues, want) {
			t.Fatalf("the issues that hold a caller's write = %q, want %q", issues, want)
		}
	})
}
