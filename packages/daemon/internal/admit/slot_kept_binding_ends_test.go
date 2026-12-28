package admit

import (
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

func assertLiveApproval(t *testing.T, pool *pgxpool.Pool, key string, want record.SlotBinding) {
	t.Helper()
	got := issue(t, pool, key)
	live := got.LiveSlotBinding()
	if live == nil || live.Tree != want.Tree || live.Generation != want.Generation || live.Task != want.Task ||
		live.PullRequest != want.PullRequest || live.Head != want.Head || live.ReviewEntry != want.ReviewEntry ||
		!live.ApprovedAt.Equal(want.ApprovedAt) || live.Owed != want.Owed {
		t.Fatalf("%s has binding %+v (live %t), want live approval %+v", key, got.SlotBinding, live != nil, want)
	}
}

func assertEndedApproval(t *testing.T, pool *pgxpool.Pool, key, moved string) {
	t.Helper()
	if got := issue(t, pool, key); got.SlotBinding != nil {
		t.Fatalf("%s kept binding %+v after %s, want no stored approval", key, got.SlotBinding, moved)
	}
}

func assertBindingEndsStartHeld(t *testing.T, pool *pgxpool.Pool, key string) {
	t.Helper()
	heldWithNoSlot(t, pool, key)
	id, marked := keptWorkerStart(t, pool, key, claim.RoleImplementer)
	due := keptDue(t, pool, key, id)
	_, claimed := keptClaim(t, pool, id)
	if !marked || due || claimed {
		t.Fatalf("waiting start of %s: marked %t, due %t, claimed %t; want marked but not due or claimed", key, marked, due, claimed)
	}
}

func assertBindingEndsStart(t *testing.T, pool *pgxpool.Pool, key string, at phase.Phase, needsSlot bool) {
	t.Helper()
	role := recordtest.LineRole(at)
	id, marked := keptWorkerStart(t, pool, key, role)
	if marked != needsSlot || !keptDue(t, pool, key, id) {
		t.Fatalf("start %d of %s in %s: marked %t, want due with needsSlot=%t", id, key, at, marked, needsSlot)
	}
	if needsSlot {
		keptClaimsStartOf(t, pool, id, role, at)
		return
	}
	row, claimed := keptClaim(t, pool, id)
	if !claimed {
		t.Fatalf("unmarked start %d of %s in %s was not claimable without a slot", id, key, at)
	}
	payload, err := record.DecodeOutboxPayload(row)
	if start, ok := payload.(record.SuperviseRequest); err != nil || !ok || start.Role != role || start.Phase != at || start.NeedsSlot {
		t.Fatalf("claimed row %d = %+v, %v; want the unmarked %s start of %s", id, payload, err, role, at)
	}
	inTx(t, pool, func(tx pgx.Tx) {
		if err := record.NewStore().FinishOutbox(t.Context(), tx, id, row.LeaseToken); err != nil {
			t.Fatalf("finish start %d: %v", id, err)
		}
	})
}

func bindingEndsPullRequest(t *testing.T, pool *pgxpool.Pool, number int) record.PullRequest {
	t.Helper()
	var pr *record.PullRequest
	inTx(t, pool, func(tx pgx.Tx) {
		var err error
		if pr, err = record.NewStore().PullRequestByNumber(t.Context(), tx, "acme/widgets", number); err != nil || pr == nil {
			t.Fatalf("read pull request acme/widgets#%d: %v, %v", number, pr, err)
		}
	})
	return *pr
}
