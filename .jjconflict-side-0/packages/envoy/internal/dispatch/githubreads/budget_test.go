package githubreads

import (
	"context"
	"errors"
	"sync"
	"testing"
)

// A budget of n lets n requests go and refuses every one after, whatever goroutine sends it; a
// context with no budget is never refused. Mutant: Spend with no count (the 4th request goes;
// fails).
func TestABudgetLetsItsRequestsGoAndRefusesTheRest(t *testing.T) {
	t.Parallel()
	if err := Spend(context.Background()); err != nil {
		t.Fatalf("a context with no budget refused a request: %v", err)
	}
	ctx := WithBudget(context.Background(), 3)
	var wg sync.WaitGroup
	results := make(chan error, 8)
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results <- Spend(ctx)
		}()
	}
	wg.Wait()
	close(results)
	sent, refused := 0, 0
	for err := range results {
		switch {
		case err == nil:
			sent++
		case errors.Is(err, ErrBudgetSpent):
			refused++
		default:
			t.Fatalf("Spend answered %v, want nil or ErrBudgetSpent", err)
		}
	}
	if sent != 3 || refused != 5 {
		t.Fatalf("8 requests against a budget of 3: %d sent and %d refused, want 3 and 5", sent, refused)
	}
	if err := Spend(WithBudget(ctx, 1)); err != nil {
		t.Errorf("a new budget under a spent one refused its first request: %v", err)
	}
}
