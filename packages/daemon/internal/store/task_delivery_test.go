package store

import (
	"testing"
)

func TestPendingTaskDeliveryRetainsTheExactLaunchProof(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := migratedStore(t)
	worker := tmuxClaim("legion-LEGION-209-implementer")
	if _, err := st.PutClaim(ctx, worker); err != nil {
		t.Fatal(err)
	}
	_ = onlyClaim(t, st)
}
