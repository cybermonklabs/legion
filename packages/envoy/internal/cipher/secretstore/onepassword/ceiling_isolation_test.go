package onepassword_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/secretstore/onepassword"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
)

// Two spends start behind the same advisory lock before either can commit.
// Across the hour boundary they update different rows but must share the ceiling.
// If this test fails because it is brittle, delete it.
func TestOneDayStaysInTheBudgetAcrossIsolationDefaults(t *testing.T) {
	for _, repeatable := range []bool{false, true} {
		for _, boundary := range []bool{false, true} {
			t.Run(fmt.Sprintf("repeatable_default_%t/hour_boundary_%t", repeatable, boundary), func(t *testing.T) {
				ctx := context.Background()
				st := storetest.Open(t)
				pool := st.Pool
				if repeatable {
					pool = storetest.RepeatableReadByDefault(t, st)
				}
				db := (&store.Store{Pool: pool}).SecretStoreDatabase()
				at := time.Date(2026, 12, 6, 10, 59, 59, 0, time.UTC)
				later := at
				if boundary {
					later = at.Add(2 * time.Second)
				}
				a := onepassword.NewBudget(db, 300, func() time.Time { return at }, nil)
				b := onepassword.NewBudget(db, 300, func() time.Time { return later }, nil)
				if _, err := st.Pool.Exec(ctx, `insert into onepassword_requests (hour, requests) values ($1, 299)`, at.Truncate(time.Hour)); err != nil {
					t.Fatal(err)
				}
				holder, err := st.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = holder.Rollback(ctx) }()
				if _, err := holder.Exec(ctx, `select pg_advisory_xact_lock(8330042)`); err != nil {
					t.Fatal(err)
				}
				type result struct {
					paid bool
					err  error
				}
				results := make(chan result, 2)
				for _, budget := range []onepassword.Budget{a, b} {
					go func() {
						paid, err := budget.Spend(ctx, onepassword.SpendRead, 1)
						results <- result{paid, err}
					}()
				}
				storetest.AwaitLockWaiters(t, st.Pool, holder, 2)
				if err := holder.Rollback(ctx); err != nil {
					t.Fatal(err)
				}
				spent, refused := 0, 0
				for range 2 {
					got := <-results
					switch {
					case got.paid && got.err == nil:
						spent++
					case !got.paid && errors.Is(got.err, onepassword.ErrBudgetSpent):
						refused++
					default:
						t.Errorf("spend=%t, error=%v; want one spend and one budget error, never a serialization error", got.paid, got.err)
					}
				}
				var total int
				if err := st.Pool.QueryRow(ctx, `select coalesce(sum(requests), 0)::bigint from onepassword_requests`).Scan(&total); err != nil {
					t.Fatal(err)
				}
				if spent != 1 || refused != 1 || total != 300 {
					t.Fatalf("spent=%d refused=%d total=%d, want 1, 1, 300", spent, refused, total)
				}
				t.Logf("spent=%d refused=%d total=%d, no serialization error", spent, refused, total)
			})
		}
	}
}
