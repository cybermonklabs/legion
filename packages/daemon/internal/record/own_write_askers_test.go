package record

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func TestOwnWriteAskersAreTakenByTheFirstFactPastTheirReading(t *testing.T) {
	t.Parallel()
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

func TestOwnWriteAskersBelowASequenceAndTheIssuesThatHoldThem(t *testing.T) {
	t.Parallel()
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

func TestARecordOfAnOwnWriteAnswersTheRowThatReplacedTheOneItWaitedOn(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	st := migratedStore(t)
	records := NewStore()
	deleted := OwnWriteAsker{Issue: "ACME-1", ReadingSeq: 3, Status: "todo", Requester: claim.RoleController, Operation: "legion:set_status:ACME-1:deleted"}
	replacement := OwnWriteAsker{Issue: "ACME-1", ReadingSeq: 3, Status: "backlog", Requester: claim.RoleArchitect, Operation: "legion:rerun_child:ACME-1:replacement"}
	asking := OwnWriteAsker{Issue: "ACME-1", ReadingSeq: 3, Status: "todo", Requester: claim.RoleController, Operation: "legion:set_status:ACME-1:asking"}
	inTx(t, st, func(tx pgx.Tx) {
		if _, recorded, err := records.RecordOwnWriteAsker(ctx, tx, deleted); err != nil || !recorded {
			t.Fatalf("record %+v = %t, %v; want it recorded", deleted, recorded, err)
		}
	})
	replacer, err := st.Pool().BeginTx(ctx, pgx.TxOptions{})
	must(t, err)
	t.Cleanup(func() { _ = replacer.Rollback(context.Background()) })
	var holder int32
	must(t, replacer.QueryRow(ctx, "select pg_backend_pid()").Scan(&holder))
	must(t, records.DropOwnWriteAsker(ctx, replacer, deleted))
	if _, recorded, err := records.RecordOwnWriteAsker(ctx, replacer, replacement); err != nil || !recorded {
		t.Fatalf("record the replacement %+v = %t, %v; want it recorded", replacement, recorded, err)
	}

	type answer struct {
		held     OwnWriteAsker
		recorded bool
		err      error
	}
	answered := make(chan answer, 1)
	go func() {
		var got answer
		got.err = store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			var err error
			got.held, got.recorded, err = records.RecordOwnWriteAsker(ctx, tx, asking)
			return err
		})
		answered <- got
	}()
	testwait.Eventually(t, "the third write's record to wait on the replacing transaction", func() bool {
		var waiting bool
		err := st.Pool().QueryRow(ctx, `select exists (select 1 from pg_stat_activity where $1::int = any(pg_blocking_pids(pid)))`, holder).Scan(&waiting)
		return err == nil && waiting
	})
	must(t, replacer.Commit(ctx))
	if got := testwait.Receive(t, "the third write's record", answered); got.err != nil || got.recorded || !reflect.DeepEqual(got.held, replacement) {
		t.Fatalf("the record of %+v = %+v, %t, %v; want the replacement %+v, and nothing recorded", asking, got.held, got.recorded, got.err, replacement)
	}
}

type dropBeforeRead struct {
	pgx.Tx
	drop    func()
	dropped bool
}

func (tx *dropBeforeRead) QueryRow(ctx context.Context, sql string, args ...any) pgx.Row {
	if !tx.dropped && strings.HasPrefix(strings.TrimSpace(sql), "select") {
		tx.dropped = true
		tx.drop()
	}
	return tx.Tx.QueryRow(ctx, sql, args...)
}

func TestARecordWhoseRowIsDeletedBeforeItsReadRecordsItsOwn(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	deleted := OwnWriteAsker{Issue: "ACME-1", ReadingSeq: 3, Status: "backlog", Requester: claim.RoleArchitect, Operation: "legion:rerun_child:ACME-1:deleted"}
	asking := OwnWriteAsker{Issue: "ACME-1", ReadingSeq: 3, Status: "todo", Requester: claim.RoleController, Operation: "legion:set_status:ACME-1:asking"}
	inTx(t, st, func(tx pgx.Tx) {
		if _, recorded, err := records.RecordOwnWriteAsker(ctx, tx, deleted); err != nil || !recorded {
			t.Fatalf("record %+v = %t, %v; want it recorded", deleted, recorded, err)
		}
	})
	var reading *dropBeforeRead
	inTx(t, st, func(tx pgx.Tx) {
		reading = &dropBeforeRead{Tx: tx, drop: func() {
			inTx(t, st, func(other pgx.Tx) { must(t, records.DropOwnWriteAsker(ctx, other, deleted)) })
		}}
		held, recorded, err := records.RecordOwnWriteAsker(ctx, reading, asking)
		if err != nil || !recorded || !reflect.DeepEqual(held, asking) {
			t.Fatalf("the record of %+v = %+v, %t, %v; want it recorded: the row its insert yielded to was deleted before its read", asking, held, recorded, err)
		}
	})
	if !reading.dropped {
		t.Fatal("the record never read the row its insert yielded to, so the test deleted nothing")
	}
	const rows = `select row(status, requester, operation)::text from own_write_askers where issue = 'ACME-1' order by reading_seq`
	var held []string
	inTx(t, st, func(tx pgx.Tx) {
		read, err := tx.Query(ctx, rows)
		must(t, err)
		held, err = pgx.CollectRows(read, pgx.RowTo[string])
		must(t, err)
	})
	if want := []string{"(todo,controller,legion:set_status:ACME-1:asking)"}; !reflect.DeepEqual(held, want) {
		t.Fatalf("the rows of ACME-1 = %q, want the asking write's alone, %q", held, want)
	}
}
