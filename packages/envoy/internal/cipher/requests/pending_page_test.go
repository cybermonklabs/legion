package requests

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// pendingPage is one page of login's list.
func pendingPage(t *testing.T, m *Machine, login string, states PendingStates, limit int, after *PendingCursor) ([]PendingSummary, *PendingCursor) {
	t.Helper()
	rows, next, err := m.PendingPageForApprover(context.Background(), login, states, limit, after)
	if err != nil {
		t.Fatalf("PendingPageForApprover(%s, %+v, %d, %+v): %v", login, states, limit, after, err)
	}
	if len(rows) > limit {
		t.Fatalf("a page of %d holds %d rows", limit, len(rows))
	}
	return rows, next
}

// walkPending is every page of login's list from after on, one after another.
func walkPending(t *testing.T, m *Machine, login string, states PendingStates, limit int, after *PendingCursor) []string {
	t.Helper()
	var all []string
	for range 100 {
		rows, next := pendingPage(t, m, login, states, limit, after)
		all = append(all, listings(rows)...)
		if next == nil {
			return all
		}
		after = next
	}
	t.Fatalf("the pages of %d never end", limit)
	return nil
}

func TestThePagesOfAPendingListHoldEachRecordOnceInTheListsOrder(t *testing.T) {
	t.Parallel()
	m, _, _, _ := newFixture(t)
	for i := range 3 {
		newSecretRequest(t, m, fmt.Sprintf("waiting-%d", i))
		pastDeadline(t, m, newSecretRequest(t, m, fmt.Sprintf("late-%d", i)).ID)
		insertMachineLogin(t, m, fixtureOperator, fmt.Sprintf("laptop-%d", i), fmt.Sprintf("AAAA-000%d", i), time.Now().Add(time.Hour))
		insertLoginRecord(t, m, record.AnyoneApprover, fixtureOperator, record.AuthorizationDetail{Type: record.KindLauncherCredential, Identifier: "fleet"},
			fmt.Sprintf("DDDD-000%d", i), time.Now().Add(time.Hour))
	}
	insertMachineLogin(t, m, "someone.else@example.com", "theirs", "BBBB-0000", time.Now().Add(time.Hour))
	dismissed := newSecretRequest(t, m, "dismissed")
	pastDeadline(t, m, dismissed.ID)
	if _, err := m.Dismiss(t.Context(), *dismissed.RecordID, fixtureOperator); err != nil {
		t.Fatal(err)
	}
	for _, states := range []PendingStates{bothStates, {Pending: true}, {Expired: true}} {
		want := listedStates(t, m, fixtureOperator, states)
		if len(want) < 3 {
			t.Fatalf("%+v lists %v", states, want)
		}
		for _, limit := range []int{1, 2, 4, len(want), len(want) + 1} {
			if got := walkPending(t, m, fixtureOperator, states, limit, nil); !slices.Equal(got, want) {
				t.Errorf("%+v, pages of %d: %v, want %v", states, limit, got, want)
			}
		}
	}
}

func TestRecordsMadeInOneInstantAreEachOnOnePage(t *testing.T) {
	t.Parallel()
	m, _, _, _ := newFixture(t)
	var made []string
	for i := range 5 {
		made = append(made, listing(insertMachineLogin(t, m, fixtureOperator, fmt.Sprintf("laptop-%d", i), fmt.Sprintf("AAAA-000%d", i), time.Now().Add(time.Hour)), "pending"))
	}
	ctx := t.Context()
	tx, err := m.Store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	for _, statement := range []string{
		"alter table credential_requests disable trigger credential_requests_no_update",
		"update credential_requests set created_at = date_trunc('second', now())",
		"alter table credential_requests enable trigger credential_requests_no_update",
	} {
		if _, err := tx.Exec(ctx, statement); err != nil {
			t.Fatalf("%s: %v", statement, err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	got := walkPending(t, m, fixtureOperator, bothStates, 2, nil)
	slices.Sort(got)
	slices.Sort(made)
	if !slices.Equal(got, made) {
		t.Errorf("the pages hold %v, want each of %v once", got, made)
	}
}

func TestARecordThatChangesBetweenTwoPagesIsListedAtMostOnce(t *testing.T) {
	t.Parallel()
	m, _, _, _ := newFixture(t)
	var made []Request
	for i := range 6 {
		made = append(made, newSecretRequest(t, m, fmt.Sprintf("box-%d", i)))
	}
	// Newest first: the first page holds 5 and 4.
	first, next := pendingPage(t, m, fixtureOperator, bothStates, 2, nil)
	if next == nil {
		t.Fatal("the first page of three names no next one")
	}
	expireNow := func(r Request) {
		if _, err := m.Store.Pool.Exec(t.Context(), `update requests set pending_expires_at = now() where id = $1`, r.ID); err != nil {
			t.Fatal(err)
		}
	}
	expireNow(made[5])
	expireNow(made[2])
	newSecretRequest(t, m, "box-later")
	want := []string{
		listing(*made[5].RecordID, "pending"), listing(*made[4].RecordID, "pending"),
		listing(*made[3].RecordID, "pending"), listing(*made[2].RecordID, "expired"),
		listing(*made[1].RecordID, "pending"), listing(*made[0].RecordID, "pending"),
	}
	if got := append(listings(first), walkPending(t, m, fixtureOperator, bothStates, 2, next)...); !slices.Equal(got, want) {
		t.Errorf("the pages hold %v, want %v", got, want)
	}
}

func TestAMachineLoginThatExpiresBetweenTwoPagesIsListedOnce(t *testing.T) {
	t.Parallel()
	m, _, _, _ := newFixture(t)
	login := insertMachineLogin(t, m, fixtureOperator, "laptop", "CCCC-0000", time.Now().Add(-time.Minute))
	newSecretRequest(t, m, "box")
	_, next := pendingPage(t, m, fixtureOperator, bothStates, 1, nil)
	if next == nil {
		t.Fatal("the first page of two records names no next one")
	}
	// A stored login's deadline cannot be moved, so the first page is dated before it instead.
	next.AsOf = next.AsOf.Add(-time.Hour)
	want := []string{listing(login, "expired")}
	if got := walkPending(t, m, fixtureOperator, bothStates, 1, next); !slices.Equal(got, want) {
		t.Errorf("the pages after the first hold %v, want %v", got, want)
	}
}

// A page reads its own rows and no more, so the rules that hide a row can leave it short, or empty,
// with more pages behind it.
func TestAPageOfHiddenRowsNamesTheNextPage(t *testing.T) {
	t.Parallel()
	m, _, _, _ := newFixture(t)
	shown := newSecretRequest(t, m, "box-0")
	here := m.Audience
	m.Audience = "https://another-broker.example"
	for i := range 2 {
		insertMachineLogin(t, m, fixtureOperator, fmt.Sprintf("laptop-%d", i), fmt.Sprintf("CCCC-000%d", i), time.Now().Add(time.Hour))
	}
	m.Audience = here
	hidden, next := pendingPage(t, m, fixtureOperator, bothStates, 2, nil)
	if len(hidden) != 0 || next == nil {
		t.Fatalf("a page of records signed for another broker = %v, next %v; want no row and a next page", listings(hidden), next)
	}
	if got, want := walkPending(t, m, fixtureOperator, bothStates, 2, next), []string{listing(*shown.RecordID, "pending")}; !slices.Equal(got, want) {
		t.Errorf("the pages after it hold %v, want %v", got, want)
	}
}

func TestAPageOfAThousandWaitingRecordsReadsWhatOneOfTwentyDoes(t *testing.T) {
	t.Parallel()
	m, _, _, _ := newFixture(t)
	ctx := t.Context()
	recordsRead := func(login string, waiting int) float64 {
		for i := range waiting {
			insertMachineLogin(t, m, login, "laptop", fmt.Sprintf("%s-%d", login[:4], i), time.Now().Add(time.Hour))
		}
		if _, err := m.Store.Pool.Exec(ctx, "analyze credential_requests"); err != nil {
			t.Fatal(err)
		}
		plan := explaintest.AnalyzedPlanUnder(t, ctx, m.Store.Pool, pendingPageQuery, nil, []string{login}, true, true, 10, time.Now(), false, nil, nil)
		read := 0.0
		for _, scan := range explaintest.ScanReads(t, plan) {
			if scan.Relation == "credential_requests" {
				read += scan.RowsRead
			}
		}
		return read
	}
	few, many := recordsRead("few@example.com", 20), recordsRead("many@example.com", 1000)
	if few == 0 || many != few {
		t.Errorf("a page of 10 reads %.0f records where 20 wait and %.0f where 1,000 do, want the same", few, many)
	}
	want := listedStates(t, m, "many@example.com", bothStates)
	if got := walkPending(t, m, "many@example.com", bothStates, 50, nil); len(want) != 1000 || !slices.Equal(got, want) {
		t.Errorf("the pages of 50 hold %d records and not the list's %d in its order", len(got), len(want))
	}
}
