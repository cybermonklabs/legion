package onepassword_test

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/policy"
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
			results <- result{i, value.Text, err}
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
	if got, err := replicas[winner].Read(ctx, source, secretstore.ReadOptions{}); err != nil || got.Text != "a-key-value" {
		t.Fatalf("fresh cache at the ceiling: %q, %v", got, err)
	}
	if r.fake.Requests() != before || r.count(t) != 300 {
		t.Fatal("a cached read spent a request at the ceiling")
	}
	r.clock.Advance(onepassword.ReadLag)
	for _, s := range replicas {
		if got, err := s.Read(ctx, source, secretstore.ReadOptions{}); got.Text != "" || !errors.Is(err, onepassword.ErrBudgetSpent) {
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
	if got, err := s.Read(ctx, onepassword.Source(testVault, r.ids[0]), secretstore.ReadOptions{}); got.Text != "" || !errors.Is(err, onepassword.ErrBudgetSpent) {
		t.Fatalf("changed value at the ceiling: %q, %v; want the budget error", got, err)
	}
	after := r.fake.Calls()
	if after[onepasswordtest.CallList] != before[onepasswordtest.CallList]+1 || after[onepasswordtest.CallGet] != before[onepasswordtest.CallGet] || r.count(t) != 300 {
		t.Fatalf("last List followed by refused Get: before=%v after=%v count=%d", before, after, r.count(t))
	}
}

func TestOneDayStaysInTheBudgetWithDescribeRequestsFromALargerLimit(t *testing.T) {
	for _, call := range []onepassword.Spending{onepassword.SpendRead, onepassword.SpendFirst, onepassword.SpendDescribe, onepassword.SpendList} {
		t.Run(call.String(), func(t *testing.T) {
			r := newBudgetRig(t, 300)
			r.setCount(t, 300)
			if _, err := r.pool.Exec(context.Background(), `update onepassword_requests set describe_requests = 90`); err != nil {
				t.Fatal(err)
			}
			budget := onepassword.NewBudget(r.db, 300, r.clock.Now, nil)
			paid, err := budget.Spend(context.Background(), call, 1)
			if paid {
				t.Errorf("%s spent past the ceiling", call)
			}
			if call == onepassword.SpendDescribe {
				if err != nil {
					t.Errorf("Describe hold: %v", err)
				}
			} else if !errors.Is(err, onepassword.ErrBudgetSpent) {
				t.Errorf("%s error = %v, want ErrBudgetSpent", call, err)
			}
			if got := r.count(t); got != 300 {
				t.Errorf("shared count = %d, want 300", got)
			}
		})
	}
}

func TestOneDayStaysInTheBudgetWithDifferentReplicaLimits(t *testing.T) {
	r := newBudgetRig(t, 900)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	logger := slog.New(slog.NewTextHandler(r.log, nil))
	larger := onepassword.NewBudget(r.db, 900, r.clock.Now, logger)
	smaller := onepassword.NewBudget(r.db, 300, r.clock.Now, logger)
	store := onepassword.New(r.fake, testVault, smaller, r.clock.Now)
	current, err := policy.NewCurrentOn(ctx, policy.Loader{Store: store, Configuration: policy.Configuration{Prefix: testPrefix}}, time.Hour, r.clock)
	if err != nil {
		t.Fatal(err)
	}
	previous := current.Get()
	if len(previous.Secrets) != len(r.titles) {
		t.Fatalf("initial policy serves %d secrets, want %d", len(previous.Secrets), len(r.titles))
	}
	// Another replica's larger allowance leaves Describe history above the
	// smaller replica's cap. Every request still belongs to their shared total.
	for _, spend := range []struct {
		call onepassword.Spending
		n    int
	}{{onepassword.SpendDescribe, 90}, {onepassword.SpendRead, 300 - r.count(t) - 90}} {
		if paid, err := larger.Spend(ctx, spend.call, spend.n); !paid || err != nil {
			t.Fatalf("larger replica's %s spend: paid=%t, err=%v", spend.call, paid, err)
		}
	}
	r.clock.Advance(5 * time.Minute)
	before := r.fake.Requests()
	if err := current.Refresh(ctx); !errors.Is(err, onepassword.ErrBudgetSpent) {
		t.Errorf("reload at the smaller ceiling: %v, want ErrBudgetSpent", err)
	}
	if current.Get() != previous {
		t.Error("a refused reload replaced the last good policy")
	}
	if r.fake.Requests() != before || r.count(t) != 300 {
		t.Errorf("refused reload: provider requests added=%d, shared count=%d; want 0, 300", r.fake.Requests()-before, r.count(t))
	}
}
