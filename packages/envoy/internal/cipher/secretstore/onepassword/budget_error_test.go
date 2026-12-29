package onepassword_test

import (
	"context"
	"errors"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/onepassword"
)

type failOnceBudget struct {
	onepassword.Budget
	failed bool
}

func (b *failOnceBudget) Spend(ctx context.Context, s onepassword.Spending, n int) (bool, error) {
	if !b.failed {
		b.failed = true
		return false, errors.New("Postgres unavailable")
	}
	return b.Budget.Spend(ctx, s, n)
}

func TestBudgetErrorsDoNotBackOffVaultLists(t *testing.T) {
	r := newBudgetRig(t, 900)
	budget := &failOnceBudget{Budget: onepassword.NewBudget(r.db, 900, r.clock.Now, nil)}
	s := onepassword.New(r.fake, testVault, budget, r.clock.Now)
	if _, err := s.List(context.Background(), testPrefix, secretstore.ReadOptions{}); err == nil {
		t.Fatal("budget failure answered success")
	}
	ls, err := s.List(context.Background(), testPrefix, secretstore.ReadOptions{})
	if err != nil || len(ls) != len(r.titles) {
		t.Fatalf("healthy budget was still backed off: %d items, %v", len(ls), err)
	}
	if count := r.count(t); count != 2 {
		t.Fatalf("retry count=%d, want List + Get", count)
	}
}
