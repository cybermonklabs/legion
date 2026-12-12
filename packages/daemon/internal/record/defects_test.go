package record

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// A defect of the change is recorded, read back while it is open, withdrawn by the owner with a
// reason, and carried by the change of a generation: the carry keeps it open until that change
// merges, and the merge ends it. A withdrawal needs a reason, ends only a reported defect, and ends
// it once. A check's reason cannot be withdrawn: only a new approved version of the Verification
// document changes a check. Another issue's defects are never read.
func TestADefectRoundTrips(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	at := time.Date(2026, 11, 24, 10, 0, 0, 0, time.UTC)
	issue := issueFixture("ACME-1")
	other := issueFixture("ACME-2")
	head := strings.Repeat("a", 40)
	reported := Defect{Issue: issue.Key, Generation: 3, Kind: DefectKindDefect, Text: "the retry never stops", Role: claim.RoleMerger,
		Head: head, Check: "c-retry", ReportedAt: at}
	failed := Defect{Issue: issue.Key, Generation: 3, Kind: DefectKindCheck, Text: "c-done failed at its merge", Check: "c-done",
		Result: "result-7", ReportedAt: at.Add(time.Minute)}
	var reportedID, failedID int64
	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.PutIssue(ctx, tx, issue))
		must(t, records.PutIssue(ctx, tx, other))
		var err error
		reportedID, err = records.PutDefect(ctx, tx, reported)
		must(t, err)
		failedID, err = records.PutDefect(ctx, tx, failed)
		must(t, err)
		_, err = records.PutDefect(ctx, tx, Defect{Issue: other.Key, Generation: 3, Kind: DefectKindDefect, Text: "another issue's",
			Role: claim.RoleImplementer, Head: head, ReportedAt: at})
		must(t, err)
	})
	reported.ID, failed.ID = reportedID, failedID
	open := func() []Defect {
		t.Helper()
		var got []Defect
		inTx(t, st, func(tx pgx.Tx) {
			var err error
			got, err = records.OpenDefects(ctx, tx, issue.Key)
			must(t, err)
		})
		return got
	}
	if got := open(); !reflect.DeepEqual(got, []Defect{reported, failed}) {
		t.Fatalf("the open defects = %+v, want the reported defect and the check's reason as they were put: %+v", got, []Defect{reported, failed})
	}

	inTx(t, st, func(tx pgx.Tx) {
		if _, err := records.WithdrawDefect(ctx, tx, issue.Key, reportedID, "  ", at); err == nil {
			t.Fatal("a withdrawal with no reason was taken, want it refused")
		}
		if withdrawn, err := records.WithdrawDefect(ctx, tx, issue.Key, failedID, "it is wrong", at); err != nil || withdrawn {
			t.Fatalf("the withdrawal of a check's reason = %t, %v, want it refused: only an approved version changes a check", withdrawn, err)
		}
		if withdrawn, err := records.WithdrawDefect(ctx, tx, other.Key, reportedID, "same as 9", at); err != nil || withdrawn {
			t.Fatalf("the withdrawal of %d named under %s = %t, %v, want nothing withdrawn: it is another issue's", reportedID, other.Key, withdrawn, err)
		}
	})
	withdrawnAt := at.Add(time.Hour)
	inTx(t, st, func(tx pgx.Tx) {
		withdrawn, err := records.WithdrawDefect(ctx, tx, issue.Key, reportedID, "same as 9", withdrawnAt)
		if err != nil || !withdrawn {
			t.Fatalf("the owner's withdrawal of %d = %t, %v, want it taken", reportedID, withdrawn, err)
		}
		if again, err := records.WithdrawDefect(ctx, tx, issue.Key, reportedID, "same as 9", withdrawnAt); err != nil || again {
			t.Fatalf("a second withdrawal of %d = %t, %v, want nothing: it ended already", reportedID, again, err)
		}
	})
	if got := open(); !reflect.DeepEqual(got, []Defect{failed}) {
		t.Fatalf("the open defects after the withdrawal = %+v, want the check's reason alone", got)
	}
	var row struct {
		at     time.Time
		reason string
	}
	inTx(t, st, func(tx pgx.Tx) {
		must(t, tx.QueryRow(ctx, "select withdrawn_at, withdraw_reason from defects where id = $1", reportedID).Scan(&row.at, &row.reason))
	})
	if !row.at.Equal(withdrawnAt) || row.reason != "same as 9" {
		t.Fatalf("the withdrawn defect holds %v and %q, want the withdrawal's time and reason", row.at, row.reason)
	}

	// The change of generation 4 carries the check's reason: it stays open until that change
	// merges, and an end of another generation's change ends nothing of it.
	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.CarryDefects(ctx, tx, issue.Key, 4, []int64{failedID}))
		must(t, records.MergeDefects(ctx, tx, issue.Key, 5, at.Add(2*time.Hour)))
	})
	failed.CarriedBy = 4
	if got := open(); !reflect.DeepEqual(got, []Defect{failed}) {
		t.Fatalf("the open defects once generation 4 carries the reason = %+v, want it still open, carried by 4", got)
	}
	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.MergeDefects(ctx, tx, issue.Key, 4, at.Add(3*time.Hour)))
	})
	if got := open(); len(got) != 0 {
		t.Fatalf("the open defects once the change that carries the reason merged = %+v, want none", got)
	}
}

// ClearWaitWithdrawals takes out of the stored wait only the withdrawals a stored version already
// said, matched by id and time, and leaves the rest of the wait whole. A wait holds three
// withdrawals: one shown by its id and its time goes, one shown by its id at another time stays,
// and one named in no shown withdrawal stays; the wait's entry and its checks are untouched.
func TestClearWaitWithdrawalsRemovesOnlyTheShownWithdrawals(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	issue := issueFixture("ACME-1")
	entered := time.Date(2026, 11, 24, 9, 0, 0, 0, time.UTC)
	first, second, third := entered.Add(time.Hour), entered.Add(2*time.Hour), entered.Add(3*time.Hour)
	stored := StoredWait{
		Entered: entered,
		Checks:  []WaitCheck{{ID: "c-done", When: "merge", Answer: "no", Reason: "it failed", Since: entered}},
		Withdrawn: []WaitWithdrawal{
			{ID: 1, Text: "shown by id and time", Reason: "the architect withdrew it", At: first},
			{ID: 2, Text: "shown by id at another time", Reason: "the architect withdrew it", At: second},
			{ID: 3, Text: "named in no shown withdrawal", Reason: "the architect withdrew it", At: third},
		},
	}
	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.PutIssue(ctx, tx, issue))
		encoded, err := json.Marshal(stored)
		must(t, err)
		_, err = tx.Exec(ctx, "update issues set close_wait = $2 where key = $1", issue.Key, encoded)
		must(t, err)
	})
	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.ClearWaitWithdrawals(ctx, tx, issue.Key, []WaitWithdrawal{{ID: 1, At: first}, {ID: 2, At: third}}))
	})
	var got StoredWait
	inTx(t, st, func(tx pgx.Tx) {
		var encoded []byte
		must(t, tx.QueryRow(ctx, "select close_wait from issues where key = $1", issue.Key).Scan(&encoded))
		must(t, json.Unmarshal(encoded, &got))
	})
	want := []WaitWithdrawal{stored.Withdrawn[1], stored.Withdrawn[2]}
	if len(got.Withdrawn) != len(want) {
		t.Fatalf("the withdrawals left = %+v, want the two the clear did not match: %+v", got.Withdrawn, want)
	}
	for i, w := range want {
		g := got.Withdrawn[i]
		if g.ID != w.ID || g.Text != w.Text || g.Reason != w.Reason || !g.At.Equal(w.At) {
			t.Fatalf("the withdrawal left at %d = %+v, want %+v: its id, text, reason and time stay", i, g, w)
		}
	}
	if !got.Entered.Equal(entered) || !reflect.DeepEqual(got.Checks, stored.Checks) {
		t.Fatalf("the wait's entry and checks = %v and %+v, want them unchanged: %v and %+v", got.Entered, got.Checks, entered, stored.Checks)
	}
}

// A person's done closes the issue whatever holds it (D16, door 6), and each defect still open
// then is ended as closed by that person, with the moment of the done: a reported defect and a
// check's reason alike. A defect a withdrawal already ended keeps its own reason and time, one a
// merged change carried stays merged and not withdrawn, and another issue's defects stay open.
// The answer counts the defects the done ended, so a second done ends none.
func TestAPersonsDoneEndsEachOpenDefectAsClosedByThatPerson(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	at := time.Date(2026, 11, 24, 10, 0, 0, 0, time.UTC)
	issue := issueFixture("ACME-1")
	other := issueFixture("ACME-2")
	head := strings.Repeat("a", 40)
	reported := Defect{Issue: issue.Key, Generation: 3, Kind: DefectKindDefect, Text: "the retry never stops", Role: claim.RoleMerger,
		Head: head, ReportedAt: at}
	failed := Defect{Issue: issue.Key, Generation: 3, Kind: DefectKindCheck, Text: "c-done failed at its merge", Check: "c-done",
		Result: "result-7", ReportedAt: at}
	withdrawn := Defect{Issue: issue.Key, Generation: 3, Kind: DefectKindDefect, Text: "same as the first", Role: claim.RoleTester,
		Head: head, ReportedAt: at}
	merged := Defect{Issue: issue.Key, Generation: 3, Kind: DefectKindProduction, Text: "the deploy failed", ReportedAt: at}
	others := Defect{Issue: other.Key, Generation: 3, Kind: DefectKindDefect, Text: "another issue's", Role: claim.RoleImplementer,
		Head: head, ReportedAt: at}
	ids := map[string]int64{}
	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.PutIssue(ctx, tx, issue))
		must(t, records.PutIssue(ctx, tx, other))
		for name, defect := range map[string]Defect{"reported": reported, "failed": failed, "withdrawn": withdrawn, "merged": merged, "others": others} {
			id, err := records.PutDefect(ctx, tx, defect)
			must(t, err)
			ids[name] = id
		}
	})
	withdrawnAt, mergedAt, doneAt := at.Add(time.Hour), at.Add(2*time.Hour), at.Add(3*time.Hour)
	inTx(t, st, func(tx pgx.Tx) {
		if ok, err := records.WithdrawDefect(ctx, tx, issue.Key, ids["withdrawn"], "same as 9", withdrawnAt); err != nil || !ok {
			t.Fatalf("the owner's withdrawal = %t, %v, want it taken", ok, err)
		}
		must(t, records.CarryDefects(ctx, tx, issue.Key, 4, []int64{ids["merged"]}))
		must(t, records.MergeDefects(ctx, tx, issue.Key, 4, mergedAt))
	})

	inTx(t, st, func(tx pgx.Tx) {
		closed, err := records.CloseDefectsByPerson(ctx, tx, issue.Key, doneAt)
		if err != nil || closed != 2 {
			t.Fatalf("the person's done ended %d defects, %v, want the 2 still open: the reported defect and the check's reason", closed, err)
		}
		if again, err := records.CloseDefectsByPerson(ctx, tx, issue.Key, doneAt.Add(time.Minute)); err != nil || again != 0 {
			t.Fatalf("a second done ended %d defects, %v, want none", again, err)
		}
	})

	type ended struct {
		withdrawnAt *time.Time
		reason      string
		mergedAt    *time.Time
	}
	read := func(id int64) ended {
		t.Helper()
		var row ended
		inTx(t, st, func(tx pgx.Tx) {
			must(t, tx.QueryRow(ctx, "select withdrawn_at, withdraw_reason, merged_at from defects where id = $1", id).Scan(
				&row.withdrawnAt, &row.reason, &row.mergedAt))
		})
		return row
	}
	for _, name := range []string{"reported", "failed"} {
		if row := read(ids[name]); row.withdrawnAt == nil || !row.withdrawnAt.Equal(doneAt) || row.reason != DefectClosedByPerson || row.mergedAt != nil {
			t.Fatalf("the %s defect holds %+v, want it withdrawn at the done's moment %s as %s", name, row, doneAt, DefectClosedByPerson)
		}
	}
	if row := read(ids["withdrawn"]); row.withdrawnAt == nil || !row.withdrawnAt.Equal(withdrawnAt) || row.reason != "same as 9" {
		t.Fatalf("the defect the owner withdrew holds %+v, want its own withdrawal kept", row)
	}
	if row := read(ids["merged"]); row.withdrawnAt != nil || row.reason != "" || row.mergedAt == nil || !row.mergedAt.Equal(mergedAt) {
		t.Fatalf("the defect a merged change carried holds %+v, want it merged and not withdrawn", row)
	}
	inTx(t, st, func(tx pgx.Tx) {
		open, err := records.OpenDefects(ctx, tx, other.Key)
		must(t, err)
		if len(open) != 1 || open[0].ID != ids["others"] {
			t.Fatalf("the open defects of %s = %+v, want its one defect still open", other.Key, open)
		}
	})
}

// A read of the checks' states is the issue's newest read: a later read replaces it, and a read
// that began before the stored one, which finished after it, does not. A read holds Dispatch's
// answer or says why it failed.
func TestTheNewestCheckReadStands(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	at := time.Date(2026, 11, 24, 10, 0, 0, 0, time.UTC)
	issue := issueFixture("ACME-1")
	answer := json.RawMessage(`{"checks": [{"id": "c-done", "answer": "yes"}]}`)
	newest := CheckRead{Issue: issue.Key, Generation: 3, ReadAt: at.Add(time.Minute), Answer: answer, RecordedAt: at.Add(2 * time.Minute)}
	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.PutIssue(ctx, tx, issue))
		if read, err := records.NewestCheckRead(ctx, tx, issue.Key); err != nil || read != nil {
			t.Fatalf("the newest read before any = %+v, %v, want none", read, err)
		}
		if stored, err := records.PutCheckRead(ctx, tx, newest); err != nil || !stored {
			t.Fatalf("store the read = %t, %v, want it stored", stored, err)
		}
		late := CheckRead{Issue: issue.Key, Generation: 3, ReadAt: at, Failure: "502 BAD_GATEWAY", RecordedAt: at.Add(3 * time.Minute)}
		if stored, err := records.PutCheckRead(ctx, tx, late); err != nil || stored {
			t.Fatalf("store a read that began before the stored one = %t, %v, want it left out", stored, err)
		}
		if _, err := records.PutCheckRead(ctx, tx, CheckRead{Issue: issue.Key, ReadAt: at, RecordedAt: at}); err == nil {
			t.Fatal("a read with neither an answer nor a failure was stored, want it refused")
		}
	})
	inTx(t, st, func(tx pgx.Tx) {
		read, err := records.NewestCheckRead(ctx, tx, issue.Key)
		must(t, err)
		var got, want map[string]any
		must(t, json.Unmarshal(read.Answer, &got))
		must(t, json.Unmarshal(answer, &want))
		read.Answer = nil
		stored := newest
		stored.Answer = nil
		if !reflect.DeepEqual(*read, stored) || !reflect.DeepEqual(got, want) {
			t.Fatalf("the newest read = %+v with %v, want %+v with %v", *read, got, stored, want)
		}
	})
}

// CheckReadReplaces restates PutCheckRead's fence (close_reads.read_at <= the incoming read's) in
// Go for the close projection, which decides by it whether the read it projects would be stored
// (checkRead). This test ties the two together. Each case stores its read on an issue of its own,
// where it names one, reads back the issue's newest read as a caller holds it (NewestCheckRead),
// and requires CheckReadReplaces to answer what PutCheckRead returns for the incoming read.
// PostgreSQL keeps a time to the microsecond, so the predicate compares a stored time with a Go
// time that can carry nanoseconds, where the statement compares two stored times: the cases below
// a microsecond hold the two to one answer there.
func TestCheckReadReplacesAnswersAsPutCheckReadStores(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	at := time.Date(2026, 11, 24, 10, 0, 0, 0, time.UTC)
	answer := json.RawMessage(`{"checks": [{"id": "c-done", "answer": "yes"}]}`)
	for i, tc := range []struct {
		name   string
		stored time.Time // when the stored read began, zero for no stored read
		readAt time.Time // when the incoming read began
	}{
		{name: "no stored read", readAt: at},
		{name: "a stored read that began when the incoming one did", stored: at, readAt: at},
		{name: "a stored read that began after the incoming one", stored: at.Add(time.Minute), readAt: at},
		{name: "a stored read that began before the incoming one", stored: at.Add(-time.Minute), readAt: at},
		{name: "an incoming read less than a microsecond after the stored one", stored: at, readAt: at.Add(400 * time.Nanosecond)},
		{name: "an incoming read less than a microsecond before the stored one", stored: at, readAt: at.Add(-400 * time.Nanosecond)},
		{name: "an incoming read before the stored read's Go time, within the microsecond the store kept of it",
			stored: at.Add(700 * time.Nanosecond), readAt: at.Add(300 * time.Nanosecond)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			issue := issueFixture(fmt.Sprintf("ACME-%d", i+1))
			inTx(t, st, func(tx pgx.Tx) {
				must(t, records.PutIssue(ctx, tx, issue))
				if tc.stored.IsZero() {
					return
				}
				seed := CheckRead{Issue: issue.Key, Generation: 3, ReadAt: tc.stored, Failure: "502 BAD_GATEWAY", RecordedAt: tc.stored.Add(time.Minute)}
				if stored, err := records.PutCheckRead(ctx, tx, seed); err != nil || !stored {
					t.Fatalf("%s: seed the stored read = %t, %v, want it stored on an issue with none", tc.name, stored, err)
				}
			})
			inTx(t, st, func(tx pgx.Tx) {
				newest, err := records.NewestCheckRead(ctx, tx, issue.Key)
				must(t, err)
				storedAt := "none"
				if newest != nil {
					storedAt = newest.ReadAt.String()
				}
				read := CheckRead{Issue: issue.Key, Generation: 3, ReadAt: tc.readAt, Answer: answer, RecordedAt: tc.readAt.Add(2 * time.Minute)}
				replaces := CheckReadReplaces(newest, read)
				stored, err := records.PutCheckRead(ctx, tx, read)
				must(t, err)
				if replaces != stored {
					t.Errorf("%s: CheckReadReplaces answers %t and PutCheckRead answers %t, for a read that began at %s over the stored read that began at %s",
						tc.name, replaces, stored, tc.readAt, storedAt)
				}
			})
		})
	}
}
