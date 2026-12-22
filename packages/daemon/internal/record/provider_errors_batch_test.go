package record

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// providerErrorNotices is every provider-errors controller notice row of the outbox, oldest first,
// each decoded by the outbox's own strict decode, so a row that would fail at its publish fails here.
func providerErrorNotices(t *testing.T, st *store.Store) []intakeNotice {
	t.Helper()
	ctx := context.Background()
	var notices []intakeNotice
	inTx(t, st, func(tx pgx.Tx) {
		rows, err := tx.Query(ctx, `select `+outboxColumns+` from outbox
			where kind = 'controller_notice' and payload->>'kind' = $1 order by id`, string(ProviderErrorsNotice))
		must(t, err)
		defer rows.Close()
		for rows.Next() {
			row, err := scanOutbox(rows)
			must(t, err)
			payload, err := DecodeOutboxPayload(row)
			if err != nil {
				t.Fatalf("decode the provider-errors notice %d: %v", row.ID, err)
			}
			notices = append(notices, intakeNotice{row: row, notice: payload.(ControllerNotice)})
		}
		must(t, rows.Err())
	})
	return notices
}

// The claims whose runs of provider errors reach the threshold within one window are one notice
// of the controller's. The first claim opens the notice on its own issue, due a window after it,
// as that claim's own notice: its role and its reason. A second claim joins it: the batch names
// both claims in claim order with each one's reason, the notice names no claim and no role, and
// its reason is the batch's; it stays due when the first claim made it. A claim the batch already
// names adds nothing. Once a run has had the notice, it is closed: the next claim opens a notice
// of its own.
func TestProviderErrorsCollectIntoOneNoticeUntilARunHasIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	const (
		project     = "LEGION"
		implementer = claim.Token("legion-legion-legion-208-implementer")
		tester      = claim.Token("legion-legion-legion-209-tester")
		reviewer    = claim.Token("legion-legion-legion-210-reviewer")
		overloaded  = "three turns in a row ended in the provider's 529 overloaded"
		serverError = "three turns in a row ended in the provider's 500"
		window      = 30 * time.Second
	)
	now := time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)
	collect := func(issue string, role claim.Role, token claim.Token, reason string, at time.Time) bool {
		t.Helper()
		first := ControllerNotice{Kind: ProviderErrorsNotice, Role: role, Reason: reason,
			ProviderErrors: []ProviderErrorMember{{Claim: token, Reason: reason}}}
		var opened bool
		inTx(t, st, func(tx pgx.Tx) {
			var err error
			opened, err = records.CollectProviderError(ctx, tx, project, issue, first, at, window)
			must(t, err)
		})
		return opened
	}

	if !collect("LEGION-209", claim.RoleTester, tester, serverError, now) {
		t.Fatal("the first claim's provider errors opened no notice")
	}
	if collect("LEGION-208", claim.RoleImplementer, implementer, overloaded, now.Add(5*time.Second)) {
		t.Fatal("a second claim within the window opened a notice of its own, want it to join the first")
	}
	if collect("LEGION-209", claim.RoleTester, tester, serverError, now.Add(6*time.Second)) {
		t.Fatal("a claim the batch names already opened a notice of its own")
	}
	notices := providerErrorNotices(t, st)
	if len(notices) != 1 {
		t.Fatalf("the outbox holds %d provider-errors notices after three reports within the window, want one: %#v", len(notices), notices)
	}
	got := notices[0]
	if got.row.Issue != "LEGION-209" || !got.row.NextAt.Equal(now.Add(window)) {
		t.Errorf("the notice is queued on %s due at %s, want the first claim's issue LEGION-209 due at %s", got.row.Issue, got.row.NextAt.UTC(), now.Add(window))
	}
	want := ControllerNotice{Kind: ProviderErrorsNotice, Reason: providerErrorsBatchReason,
		ProviderErrors: []ProviderErrorMember{{Claim: implementer, Reason: overloaded}, {Claim: tester, Reason: serverError}}}
	if !reflect.DeepEqual(got.notice, want) {
		t.Fatalf("the notice = %+v, want %+v: both claims in claim order, no claim or role of its own, and the batch's reason", got.notice, want)
	}

	inTx(t, st, func(tx pgx.Tx) {
		_, err := tx.Exec(ctx, `update outbox set attempts = 1 where id = $1`, got.row.ID)
		must(t, err)
	})
	if !collect("LEGION-210", claim.RoleReviewer, reviewer, overloaded, now.Add(7*time.Second)) {
		t.Fatal("a claim after a run had the notice joined it, want a notice of its own")
	}
	notices = providerErrorNotices(t, st)
	if len(notices) != 2 {
		t.Fatalf("the outbox holds %d provider-errors notices once a run had the first, want two: %#v", len(notices), notices)
	}
	if !reflect.DeepEqual(notices[0].notice, want) {
		t.Errorf("the notice a run had = %+v, want it as it was: %+v", notices[0].notice, want)
	}
	opened := ControllerNotice{Kind: ProviderErrorsNotice, Role: claim.RoleReviewer, Reason: overloaded,
		ProviderErrors: []ProviderErrorMember{{Claim: reviewer, Reason: overloaded}}}
	if next := notices[1]; next.row.Issue != "LEGION-210" || !reflect.DeepEqual(next.notice, opened) {
		t.Fatalf("the next notice on %s = %+v, want the reviewer's own on LEGION-210: %+v", next.row.Issue, next.notice, opened)
	}
}
