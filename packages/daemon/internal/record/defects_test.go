package record_test

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	. "github.com/sjawhar/legion/daemon/internal/record"
)

// A defect of the change is recorded, read back while it is open, withdrawn by the owner with a
// reason, and carried by the change of a generation: the carry keeps it open until that change
// merges, and the merge ends it. A withdrawal needs a reason, ends only a reported defect, and ends
// it once. A check's reason cannot be withdrawn: only a new approved version of the Verification
// document changes a check. Another issue's defects are never read.
func TestADefectRoundTrips(t *testing.T) {
	t.Parallel()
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
		seedAt(t, tx, issue, issue.Phase)
		seedAt(t, tx, other, other.Phase)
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
		must(t, records.CarryDefects(ctx, tx, issue.Key, 4, "", []int64{failedID}))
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

// ClearWaitShown, given a shown wait that holds only withdrawals, takes out of the stored wait
// only the withdrawals a stored version already said, matched by id and time, and leaves the rest
// of the wait whole. A wait holds three withdrawals: one shown by its id and its time goes, one
// shown by its id at another time stays, and one named in no shown withdrawal stays; the wait's
// entry and its checks are untouched.
func TestClearWaitShownRemovesOnlyTheShownWithdrawals(t *testing.T) {
	t.Parallel()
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
		seedAt(t, tx, issue, issue.Phase)
		encoded, err := json.Marshal(stored)
		must(t, err)
		_, err = tx.Exec(ctx, "update issues set close_wait = $2 where key = $1", issue.Key, encoded)
		must(t, err)
	})
	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.ClearWaitShown(ctx, tx, issue.Key, StoredWait{Withdrawn: []WaitWithdrawal{{ID: 1, At: first}, {ID: 2, At: third}}}))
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
// The answer names the defects the done ended and the rows it left open, none here, so a second
// done ends none.
func TestAPersonsDoneEndsEachOpenDefectAsClosedByThatPerson(t *testing.T) {
	t.Parallel()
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
		seedAt(t, tx, issue, issue.Phase)
		seedAt(t, tx, other, other.Phase)
		for _, row := range []struct {
			name   string
			defect Defect
		}{
			{"reported", reported},
			{"failed", failed},
			{"withdrawn", withdrawn},
			{"merged", merged},
			{"others", others},
		} {
			id, err := records.PutDefect(ctx, tx, row.defect)
			must(t, err)
			ids[row.name] = id
		}
	})
	withdrawnAt, mergedAt, doneAt := at.Add(time.Hour), at.Add(2*time.Hour), at.Add(3*time.Hour)
	inTx(t, st, func(tx pgx.Tx) {
		if ok, err := records.WithdrawDefect(ctx, tx, issue.Key, ids["withdrawn"], "same as 9", withdrawnAt); err != nil || !ok {
			t.Fatalf("the owner's withdrawal = %t, %v, want it taken", ok, err)
		}
		must(t, records.CarryDefects(ctx, tx, issue.Key, 4, "", []int64{ids["merged"]}))
		must(t, records.MergeDefects(ctx, tx, issue.Key, 4, mergedAt))
	})

	inTx(t, st, func(tx pgx.Tx) {
		ended, left, err := records.CloseDefectsByPerson(ctx, tx, issue.Key, "alice", doneAt)
		if want := []int64{ids["reported"], ids["failed"]}; err != nil || !reflect.DeepEqual(ended, want) || len(left) != 0 {
			t.Fatalf("the person's done ended %v and left %+v open, %v, want the 2 still open ended, %v, and none left: the reported defect and the check's reason",
				ended, left, err, want)
		}
		if again, left, err := records.CloseDefectsByPerson(ctx, tx, issue.Key, "alice", doneAt.Add(time.Minute)); err != nil || len(again) != 0 || len(left) != 0 {
			t.Fatalf("a second done ended %v and left %+v open, %v, want none of either", again, left, err)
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

// A request of a person keeps who asked (Defect.Person), and a done ends it with no pull request
// only where the done's person is that asker, or any person where the request names nobody. A
// session's done the workflow takes as a person's move (person empty) ends neither, and another
// person's done leaves the named one open. A request of the controller ends on any done, a
// session's among them, as before. Only a request of a person may name a person. Each done
// answers the requests it ended and the requests of a person it left open.
func TestAPersonsDoneEndsARequestOfAPersonOnlyAsItsAsker(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	at := time.Date(2026, 11, 24, 10, 0, 0, 0, time.UTC)
	issue := issueFixture("ACME-1")
	request := func(role claim.Role, person, text string) Defect {
		return Defect{Issue: issue.Key, Generation: 3, Kind: DefectKindRequest, Text: text, Role: role, Person: person, ReportedAt: at}
	}
	ids := map[string]int64{}
	inTx(t, st, func(tx pgx.Tx) {
		seedAt(t, tx, issue, issue.Phase)
		for _, row := range []struct {
			name   string
			defect Defect
		}{
			{"named", request(RequesterPerson, "alice", "alice asked")},
			{"unnamed", request(RequesterPerson, "", "the listing asked")},
			{"controller", request(claim.RoleController, "", "the controller asked")},
		} {
			id, err := records.PutDefect(ctx, tx, row.defect)
			must(t, err)
			ids[row.name] = id
		}
		if _, err := records.PutDefect(ctx, tx, request(claim.RoleController, "alice", "the controller asked for alice")); err == nil {
			t.Fatalf("a request of the controller that names a person was recorded, want it refused")
		}
		open, err := records.OpenDefects(ctx, tx, issue.Key)
		must(t, err)
		if len(open) != 3 || open[0].ID != ids["named"] || open[0].Person != "alice" || open[1].Person != "" || open[2].Person != "" {
			t.Fatalf("the open requests = %+v, want the three with alice kept on the first alone", open)
		}
	})
	openOnes := func() []int64 {
		t.Helper()
		var ids []int64
		inTx(t, st, func(tx pgx.Tx) {
			open, err := records.OpenDefects(ctx, tx, issue.Key)
			must(t, err)
			for _, defect := range open {
				ids = append(ids, defect.ID)
			}
		})
		return ids
	}
	for _, step := range []struct {
		name, person string
		ends         []int64
		open         []int64
	}{
		{name: "a session's done", ends: []int64{ids["controller"]}, open: []int64{ids["named"], ids["unnamed"]}},
		{name: "another person's done", person: "bob", ends: []int64{ids["unnamed"]}, open: []int64{ids["named"]}},
		{name: "the asker's own done", person: "alice", ends: []int64{ids["named"]}},
	} {
		inTx(t, st, func(tx pgx.Tx) {
			ended, left, err := records.CloseDefectsByPerson(ctx, tx, issue.Key, step.person, at.Add(time.Hour))
			if err != nil || !reflect.DeepEqual(ended, step.ends) {
				t.Fatalf("%s ended the requests %v, %v, want %v", step.name, ended, err, step.ends)
			}
			var leftIDs []int64
			for _, request := range left {
				if request.Kind != DefectKindRequest || request.Role != RequesterPerson || !request.Open() {
					t.Fatalf("%s left %+v open, want only open requests of a person", step.name, request)
				}
				leftIDs = append(leftIDs, request.ID)
			}
			if !reflect.DeepEqual(leftIDs, step.open) {
				t.Fatalf("%s left the requests %v open, want %v", step.name, leftIDs, step.open)
			}
		})
		if got := openOnes(); !reflect.DeepEqual(got, step.open) {
			t.Fatalf("the open requests after %s = %v, want %v", step.name, got, step.open)
		}
	}
}

// A read of the checks' states is the issue's newest read: a later read replaces it, and a read
// that began before the stored one, which finished after it, does not. A read holds Dispatch's
// answer or says why it failed.
func TestTheNewestCheckReadStands(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	at := time.Date(2026, 11, 24, 10, 0, 0, 0, time.UTC)
	issue := issueFixture("ACME-1")
	answer := json.RawMessage(`{"checks": [{"id": "c-done", "answer": "yes"}]}`)
	newest := CheckRead{Issue: issue.Key, Generation: 3, ReadAt: at.Add(time.Minute), Answer: answer, RecordedAt: at.Add(2 * time.Minute)}
	inTx(t, st, func(tx pgx.Tx) {
		seedAt(t, tx, issue, issue.Phase)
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
