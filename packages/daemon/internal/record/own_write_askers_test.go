package record

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// The store keeps one asker for each issue and reading (RecordOwnWriteAsker): a second at a reading
// where one stands is not recorded and leaves the standing one, unless the standing one was
// recorded longer ago than finished, and then the second is written over it. TakeOwnWriteAsker, a
// fact of the issue at a sequence, deletes every asker of the issue below that sequence and answers
// the one of the highest reading, and leaves the issue's askers at or above it and every asker of
// another issue; taken again it answers none. DropOwnWriteAsker deletes the one asker of its
// reading. An asker at no reading is refused.
func TestOwnWriteAskersAreTakenByTheFirstFactPastTheirReading(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	const askers = `select row(issue, reading_seq, status, requester, person)::text from own_write_askers order by issue, reading_seq`
	record := func(tx pgx.Tx, asker OwnWriteAsker, finished time.Duration) bool {
		t.Helper()
		recorded, err := records.RecordOwnWriteAsker(ctx, tx, asker, finished)
		must(t, err)
		return recorded
	}
	inTx(t, st, func(tx pgx.Tx) {
		if !record(tx, OwnWriteAsker{Issue: "ACME-1", ReadingSeq: 3, Status: "todo", Requester: claim.RoleController}, time.Hour) {
			t.Fatal("the first asker of ACME-1 at sequence 3 was not recorded")
		}
		if record(tx, OwnWriteAsker{Issue: "ACME-1", ReadingSeq: 3, Status: "backlog", Requester: claim.RoleArchitect}, time.Hour) {
			t.Fatal("a second asker of ACME-1 at sequence 3 was recorded over one recorded within the bound, want it refused")
		}
		if got, want := rowsText(t, tx, askers), []string{`(ACME-1,3,todo,controller,"")`}; !reflect.DeepEqual(got, want) {
			t.Fatalf("the askers after the refused second = %q, want the first as it stood, %q", got, want)
		}
		_, err := tx.Exec(ctx, `update own_write_askers set recorded_at = now() - interval '1 minute' where issue = 'ACME-1' and reading_seq = 3`)
		must(t, err)
		if !record(tx, OwnWriteAsker{Issue: "ACME-1", ReadingSeq: 3, Status: "backlog", Requester: claim.RoleArchitect}, 30*time.Second) {
			t.Fatal("a second asker of ACME-1 at sequence 3 was not recorded over one recorded longer ago than the bound")
		}
		for _, asker := range []OwnWriteAsker{
			{Issue: "ACME-1", ReadingSeq: 5, Status: "todo", Requester: RequesterPerson, Person: "operator"},
			{Issue: "ACME-1", ReadingSeq: 7, Status: "todo", Requester: claim.RoleArchitect},
			{Issue: "ACME-2", ReadingSeq: 4, Status: "icebox", Requester: claim.RoleController},
		} {
			if !record(tx, asker, time.Hour) {
				t.Fatalf("the asker %+v was not recorded", asker)
			}
		}
		taken, err := records.TakeOwnWriteAsker(ctx, tx, "ACME-1", 6)
		must(t, err)
		if want := (OwnWriteAsker{Issue: "ACME-1", ReadingSeq: 5, Status: "todo", Requester: RequesterPerson, Person: "operator"}); taken == nil || *taken != want {
			t.Fatalf("the fact of ACME-1 at sequence 6 took %+v, want %+v, the asker of the highest reading below it", taken, want)
		}
		if got, want := rowsText(t, tx, askers), []string{`(ACME-1,7,todo,architect,"")`, `(ACME-2,4,icebox,controller,"")`}; !reflect.DeepEqual(got, want) {
			t.Fatalf("the askers after the take = %q, want %q: every asker of ACME-1 below 6 goes, and no other", got, want)
		}
		if again, err := records.TakeOwnWriteAsker(ctx, tx, "ACME-1", 6); err != nil || again != nil {
			t.Fatalf("a second fact of ACME-1 at sequence 6 took %+v, %v, want none", again, err)
		}
		must(t, records.DropOwnWriteAsker(ctx, tx, "ACME-1", 7))
		if got, want := rowsText(t, tx, askers), []string{`(ACME-2,4,icebox,controller,"")`}; !reflect.DeepEqual(got, want) {
			t.Fatalf("the askers after the drop = %q, want %q", got, want)
		}
		if _, err := records.RecordOwnWriteAsker(ctx, tx, OwnWriteAsker{Issue: "ACME-3", Status: "todo", Requester: claim.RoleController}, time.Hour); err == nil {
			t.Fatal("an asker at no reading was recorded, want it refused")
		}
	})
}
