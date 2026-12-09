package store

import (
	"context"
	"testing"
)

func TestTheCopyPolicyReachesThePool(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	databaseURL := testDatabaseURL(t)
	t.Run("ordinary opener", func(t *testing.T) {
		database, err := Open(ctx, databaseURL)
		if err != nil {
			t.Fatal(err)
		}
		defer database.Close()
		if database.Pool.Config().ShouldPing != nil {
			t.Fatal("without a policy ShouldPing is not nil")
		}
	})
}
