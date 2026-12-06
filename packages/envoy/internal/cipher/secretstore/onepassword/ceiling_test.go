package onepassword_test

import (
	"context"
	"errors"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/onepassword"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/onepassword/onepasswordtest"
)

func TestOneDayStaysInTheBudgetAtTheCeilingAcrossReplicas(t *testing.T) {
	r := newBudgetRig(t, 300)
	ctx := context.Background()
	replicas := [2]*onepassword.Store{r.replica(), r.replica()}
	for _, s := range replicas {
		list(t, s, secretstore.ReadOptions{})
	}
	r.setCount(t, 299)
	r.clock.Advance(onepassword.ReadLag)
	before := r.fake.Requests()
	source := onepassword.Source(testVault, r.ids[0])
	type result struct {
		replica int
		value   string
		err     error
	}
	results := make(chan result, len(replicas))
	start := make(chan struct{})
	for i, s := range replicas {
		go func() {
			<-start
			value, err := s.Read(ctx, source, secretstore.ReadOptions{})
			results <- result{i, value, err}
		}()
	}
	close(start)
	allowed, refused, winner := 0, 0, -1
	for range replicas {
		got := <-results
		switch {
		case got.err == nil && got.value == "a-key-value":
			allowed++
			winner = got.replica
		case errors.Is(got.err, onepassword.ErrBudgetSpent) && got.value == "":
			refused++
		default:
			t.Errorf("replica %d: value=%q error=%v", got.replica, got.value, got.err)
		}
	}
	if allowed != 1 || refused != 1 || r.count(t) != 300 || r.fake.Requests()-before != 1 {
		t.Fatalf("last shared request: allowed=%d refused=%d count=%d service calls=%d; want 1, 1, 300, 1", allowed, refused, r.count(t), r.fake.Requests()-before)
	}
	before = r.fake.Requests()
	if got, err := replicas[winner].Read(ctx, source, secretstore.ReadOptions{}); err != nil || got != "a-key-value" {
		t.Fatalf("fresh cache at the ceiling: %q, %v", got, err)
	}
	if r.fake.Requests() != before || r.count(t) != 300 {
		t.Fatal("a cached read spent a request at the ceiling")
	}
	r.clock.Advance(onepassword.ReadLag)
	for _, s := range replicas {
		if got, err := s.Read(ctx, source, secretstore.ReadOptions{}); got != "" || !errors.Is(err, onepassword.ErrBudgetSpent) {
			t.Errorf("expired cache at the ceiling: %q, %v; want the budget error", got, err)
		}
	}
	if r.fake.Requests() != before || r.count(t) != 300 {
		t.Fatal("refused reads called 1Password or changed the count")
	}
}

func TestOneDayStaysInTheBudgetWhenAChangedItemsGetMeetsTheCeiling(t *testing.T) {
	r := newBudgetRig(t, 300)
	ctx := context.Background()
	s := r.replica()
	list(t, s, secretstore.ReadOptions{})
	r.setCount(t, 299)
	r.clock.Advance(onepassword.ReadLag)
	item, _ := r.fake.Item(r.ids[0])
	item.Credential = "new-value"
	r.fake.Hold(item)
	before := r.fake.Calls()
	if got, err := s.Read(ctx, onepassword.Source(testVault, r.ids[0]), secretstore.ReadOptions{}); got != "" || !errors.Is(err, onepassword.ErrBudgetSpent) {
		t.Fatalf("changed value at the ceiling: %q, %v; want the budget error", got, err)
	}
	after := r.fake.Calls()
	if after[onepasswordtest.CallList] != before[onepasswordtest.CallList]+1 || after[onepasswordtest.CallGet] != before[onepasswordtest.CallGet] || r.count(t) != 300 {
		t.Fatalf("last List followed by refused Get: before=%v after=%v count=%d", before, after, r.count(t))
	}
}
