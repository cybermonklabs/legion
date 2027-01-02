package store

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

func TestWorkerPromptReasonSurvivesDeliveryPersistence(t *testing.T) {
	t.Parallel()
	s := migratedStore(t)
	c := tmuxClaim("legion-LEGION-209-implementer")
	if _, err := s.PutClaim(context.Background(), c); err != nil {
		t.Fatal(err)
	}
	d := supervise.Delivery{ID: "delivery-1", Task: "continue", QueuedAt: at(1), Reason: "wake role_message: role-1"}
	if err := s.PutDelivery(context.Background(), c.Token, d); err != nil {
		t.Fatal(err)
	}
	got := onlyClaim(t, s).Pending
	if got == nil {
		t.Fatal("pending delivery not found")
	}
	if got.Reason != "wake role_message: role-1" {
		t.Fatalf("reason = %q, want wake cause", got.Reason)
	}
}
